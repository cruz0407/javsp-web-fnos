# Go 版 FFmpeg 硬解排查与最小修复（2026-12-23）

- 工作区：`javsp-web-fnos` 隔离工作区（基线 `main@725d5cc5`，生产 `sha-c9a5e1d`）
- 范围：仅本地代码调查 + 假 ffmpeg/真实 ffmpeg(d3d11va) 合成测试；未访问 NAS/生产/真实媒体/凭据，未推送/合并/部署。
- Python 侧 `javsp_web/ffmpeg_hwaccel.py` 未改动，保留为对照。

## 1. 结论

Go 的探测、`/api/ffmpeg/settings`、`/api/ffmpeg/verify` 与抽帧单帧命令都与 Python 一致（默认 `auto`、`/dev/dri/renderD*` 权限判定、`-hwaccels`、`-init_hw_device vaapi=javsp_probe:/dev/dri/renderD128` 探测、verify 的 `because of requested hwaccel method` 标记、30s 缓存、`task-config` 环境透传均逐项一致；`Dockerfile.go` 与 `Dockerfile` 的 runtime 基镜像 `python:3.12-slim`、`ffmpeg`/`intel-media-va-driver`/`libva2` 依赖一致）。

差异在 Go 独有的 B10 “任务级批量”：`ExtractFramesBatch` 把预览最多 40 帧 / 剧照最多 24 帧一次性塞进 **一个** ffmpeg 进程（多个 `-i` 输入），而：

1. `FramesCommand` 对每个输入重复 `-hwaccel vaapi -hwaccel_device /dev/dri/renderD128`，FFmpeg 会为每个输入各建一个硬件 decoder/AVHWDevice（不是一次 VAAPI 初始化）；40 输入即 40 个并发 VAAPI 上下文。
2. 该批次的超时预算固定 `max(10s, 0.25s × 帧数)` = 40 帧仅 10s；生产 3.47GB 1080p 实测 40 帧总耗时约 13–17s（`docs/reports/vaapi-intel-fnos-146.md`，即便含拼图，也远超 10s 的余量）。
3. `attemptMany` 只要批次失败/超时/任一输出不可用，就调用 `degrade()` **永久**把进程缓存 decoder 置为 `none`（`vaapi 硬件解码失败，已回退软件解码`）；随后所有分块都走软解，`/api/ffmpeg/settings` 的 `effective.name` 变成 `none`，而 `backends.vaapi.ready` 仍是 `true`（探针本身仍能成功）。这就是“探测/验证成功但实际软解/被降级/状态显示 none”。

本地无 Linux VAAPI 设备，无法直接实测生产 VAAPI；但用真实 FFmpeg 8.1.2 + Windows 硬件后端 `d3d11va` 复现了多输入硬解行为：

| 命令形态 | 实测（FFmpeg 8.1.2，8s 1280x720 本地文件） |
| --- | --- |
| 2 输入各自 `-hwaccel d3d11va` | verbose 日志出现两次独立输入 `Selecting decoder ... d3d11va`，两个独立 hw decoder 上下文 |
| 8 输入（Python 分块/修复后 Go 分块） | 0.72s，8/8 输出 |
| 一个进程 40 输入，逐输入重复 device | 8.41s，40/40 输出 |
| 一个进程 40 输入，`-init_hw_device` 共享命名设备 | 6.79s，40/40 输出（仍远慢于 5×8 分块 ≈3.6s） |
| 修复后多输入命令（VAAPI 形态） | `-init_hw_device vaapi=javsp_hw:/dev/dri/renderD128` 一次，每个输入 `-hwaccel vaapi -hwaccel_device javsp_hw` |

说明：该实验只证明 FFmpeg 的多输入硬件上下文行为与命令有效性，不等价于生产 VAAPI 硬件验收。

## 2. 最小修复

提交（候选 SHA 见 `git log -1`）：

- `go/internal/artwork/ffmpeg.go`
  - `FramesCommand`：多输入 VAAPI 命令改为进程级一次 `-init_hw_device vaapi=javsp_hw:<node>`，每个输入引用 `-hwaccel_device javsp_hw`；单帧 `FrameCommand` / `Verify` 保持与 Python 完全相同的 `-hwaccel_device <node>` 参数。
  - 删除 Go 独有的 `ExtractFramesBatch` 与 `ffmpegHWBatchPerFrame`。
- `go/internal/artwork/preview.go`、`go/internal/artwork/local_stills.go`
  - 恢复与 Python `_FRAME_BATCH=8` 一致的分块抽帧：每块最多 8 个输入，沿用 Python 的硬件预算 `max(0.5s, min(remaining×0.5, 10s))` 与失败即降级/软解回退语义。
- `go/internal/artwork/ffmpeg_batch_test.go`、`ffmpeg_fake_test.go`
  - 假 ffmpeg 支持 `maxHardwareInputs`，复现“批次数超过上限 → 失败 → degrade → status effective=none 但 backend ready=true”分支。
  - 锁定 27 帧预览 = 4 个 ≤8 输入硬件分块；多输入命令只注册一次 VAAPI 设备；软解不发 `-hwaccel`；真实 ffmpeg 软解下 8 帧单进程与 8 次单帧输出逐字节一致。

## 3. 状态/命令输出（脱敏）

修复后 Go 预览 27 帧的硬件分块命令形态（由单元测试断言）：

```
ffmpeg -nostdin -hide_banner -loglevel error \
  -init_hw_device vaapi=javsp_hw:/dev/dri/renderD128 \
  -ss 12.500 -hwaccel vaapi -hwaccel_device javsp_hw -i /movies/ABC-123.mp4 \
  ...（共 8 个输入）
  -map 0:v:0 -frames:v 1 -an -sn -vf scale=320:180:... -q:v 3 /tmp/.../001-0.jpg \
  ... -y
```

单帧/verify 保持 Python 一致：

```
ffmpeg -nostdin -hide_banner -loglevel error -ss 12.500 \
  -hwaccel vaapi -hwaccel_device /dev/dri/renderD128 \
  -i /movies/ABC-123.mp4 -frames:v 1 -an -sn -vf scale=320:180:... -q:v 3 -y out.jpg
```

已复现的降级分支（单元测试）：

```
Detect() -> {Requested: auto, Name: vaapi, Device: /dev/dri/renderD128, Reason: 硬件解码可用}
ExtractFrames() 硬件失败 -> degrade()
Detect() -> {Requested: auto, Name: none, Reason: vaapi 硬件解码失败，已回退软件解码}
Status().effective = {requested: auto, name: none, device: "", reason: "vaapi 硬件解码失败，已回退软件解码", hardware: false}
Status().backends[vaapi] = {listed: true, ready: true, device: /dev/dri/renderD128, reason: ""}
后续分块命令不含 -hwaccel（软解）
```

## 4. 测试与验证

- `go test ./... -count=1`：全部通过（27 包）。
- `go vet ./...`：无输出（通过）。
- `python -m pytest tests/test_ffmpeg_hwaccel.py tests/test_ffmpeg_settings_api.py -q`：24 passed（Python 未改，作为对照）。
- Go 相关用例：`TestPreviewJobChunksHardwareDecodeAtMostEightInputs`、`TestStillsJobHardwareBatchStaysWithinChunk`、`TestExtractFramesDegradesOnHardwareFailureAndStatusShowsNone`、`TestPreviewJobFallsBackToChunkedSoftwareWhenHardwareFails`、`TestFramesCommandHardwareUsesOneNamedVAAPIDevice`、`TestExtractFramesSoftwareSendsNoHwaccel`、`TestFramesCommandMatchesSingleFrameCommandsWithRealFFmpeg`，以及既有 `TestFFmpeg*`/`TestFFmpegSettingsAndVerifyRoutes`。

## 5. 无法本地验证与生产所需最小只读字段

本地无法验证真实 VAAPI（无 `/dev/dri/renderD128`、无 Linux iHD/ffmpeg 7.1）。如需在生产确认根因与修复效果，只需协调者/用户提供：

1. `GET /api/ffmpeg/settings` 一次完整 JSON（脱敏即可，重点字段：`mode`、`source`、`env_mode`、`effective.name/device/reason/hardware`、`backends[vaapi].ready/reason`、`ffmpeg_version`、`platform`）。
2. 一次 `POST /api/ffmpeg/verify` 结果 JSON（`ok`、`backend`、`device`、`error`、`message`）。
3. 一次真实预览抽帧期间的 `ps` 命令行（确认是一个进程 40 输入还是 8 输入分块，以及是否含 `-hwaccel vaapi -hwaccel_device ...`）。
4. 若方便，预览前后各取一次 `GET /api/ffmpeg/settings`，确认 `effective.name` 是否从 `vaapi` 变成 `none`。

生产容器内只读核验（不修改）：`ffmpeg -version | head -1`、`ls -l /dev/dri/renderD128`、`ffmpeg -nostdin -hide_banner -loglevel verbose -init_hw_device vaapi=javsp_probe:/dev/dri/renderD128 -f lavfi -i nullsrc=s=64x64:d=0.04 -frames:v 1 -f null -` 的 stderr。
