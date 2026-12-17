# 189·P7-imgbase 预览镜像基镜像对齐生产（修复 VAAPI 验证失败）

- 候选分支：`cruz0407/189-p7-imgbase`（从基线 `origin/go` @ `8d4cdc5f` 建）
- 范围：只改 `Dockerfile.go`、`.github/workflows/docker-fnos.yml`、新增验证脚本 `scripts/verify_preview_vaapi.py` 与本报告；**不改 Go 应用逻辑、不改生产 `Dockerfile`**，预览镜像 tag 仍只发布 `go-preview-<shortsha>`。
- 目标：让 Go 预览镜像的 runtime/apt/FFmpeg/libva 与生产镜像完全同基，修复系统设置 FFmpeg 页「硬件解码验证失败: FFmpeg 未实际启用 vaapi（可能已静默回退软解）」，并在 CI 中固化基镜像、FFmpeg 版本、VAAPI 探针与 `/api/ffmpeg/verify` 语义一致性检查。

## 1. 根因

NAS 实测：

| 镜像 | 构建文件 | runtime stage 基镜像 | Debian | FFmpeg |
| --- | --- | --- | --- | --- |
| 生产 | `./Dockerfile` | `python:3.12-slim` | trixie (13) | `7.1.6-0+deb13u1` |
| 预览（修复前） | `Dockerfile.go` | `python:3.12-slim-bookworm` | bookworm (12) | `5.1.9-0+deb12u1` |

`javsp_web/ffmpeg_hwaccel.verify()` 与 Go `artwork.FFmpeg.Verify()` 在真实解码验证时用
`-loglevel verbose` 读取 stderr 中的标记：

```text
Selecting decoder 'h264' because of requested hwaccel method vaapi
```

该行来自 FFmpeg 的 `fftools/ffmpeg_demux.c`（引入于 FFmpeg 6.0，提交
`ad67ea9eeed2cc8edab8662b7503ce4a49247b1d`，ffmpeg_opt/ffmpeg_demux 的 hwaccel 选解码器逻辑）。
核对上游源码：

- FFmpeg `n6.0` / `n7.1.6` 的 `fftools/ffmpeg_demux.c`：存在该 `AV_LOG_VERBOSE` 行。
- FFmpeg `n5.1.9`：`fftools/ffmpeg_demux.c` 尚不存在，`fftools/ffmpeg_opt.c`/`ffmpeg.c` 也没有该行
  （5.1 分支早于该提交）。

因此 Debian bookworm 的 ffmpeg 5.1.9 即使 `-init_hw_device vaapi=...` 与 `-hwaccels`
都正常（所以前端「设备/VAAPI」显示可用，`/api/ffmpeg/settings` 的 backend ready 也为真），
真实解码也走 VAAPI，verbose 日志却永远没有这个标记，verify 固定返回：

```text
FFmpeg 未实际启用 vaapi 硬件解码（可能已静默回退软解）
```

bookworm 与 trixie 的依赖栈差异（Debian madison，amd64）：

| 包 | bookworm | trixie |
| --- | --- | --- |
| ffmpeg | `7:5.1.9-0+deb12u1` | `7:7.1.5-0+deb13u1`（NAS 已更新到 `7.1.6-0+deb13u1`） |
| libva2 | `2.17.0-1` | `2.22.0-3` |
| intel-media-va-driver | `23.1.1+dfsg1-1` | `25.2.3+dfsg1-1` |
| libwebp7 | `1.2.4-0.2+deb12u1` | `1.5.0-0.1` |
| libc6 | `2.36-9+deb12u14` | `2.41-12+deb13u5` |

另外 `Dockerfile.go` 的 `go-build` 原为 `golang:1.22-bookworm`：cgo 的
`webp_cgo.go` 动态链接构建容器的 `libwebp.so.7` 与 glibc，与 bookworm runtime 匹配、
但与 trixie runtime 是 ABI 错配，因此必须一起换到 trixie。

## 2. 修改内容

### 2.1 `Dockerfile.go`

- `runtime`：`python:3.12-slim-bookworm` → **`python:3.12-slim`**，与生产 `./Dockerfile` 的
  `javsp` stage 使用完全相同的未固定 tag（当前解析到 trixie），apt 层
  （`ca-certificates ffmpeg fonts-noto-cjk intel-media-va-driver libseccomp2`、
  Chromium/X 栈、noVNC、Dpkg 路径排除、字体/驱动）保持与生产逐层一致。
- `go-build`：`golang:1.22-bookworm` → **`golang:1.24-trixie`**。
  `golang:1.23-trixie` 在 Docker Hub 官方 library 未发布（`1.23` 只有 bookworm/bullseye/alpine；
  trixie 变体从 1.24 起发布，`1.24-trixie`/`1.25-trixie` 可用），故取最近的 trixie 构建镜像；
  `go/go.mod` 为 `go 1.22`，Go 1.24 直接编译，cgo 链接的 `libwebp-dev`（trixie 1.5.0）
  与 runtime 的 `libwebp7` 同发行版。
- Go 二进制、Python sidecar、browser bridge、`docker-entrypoint-go.sh`、HEALTHCHECK、
  `VERSION`、`--device /dev/dri` 相关环境与卷全部保持不变（P6 修复后的入口未动）。
- 注释记录该约束，防止后续把 runtime 重新钉回 `-bookworm`。

### 2.2 `.github/workflows/docker-fnos.yml`

`go-preview` job 变更（`build` 完整 Python 流程仍对 dev/预览分支跳过）：

1. 新步骤 **Assert preview runtime base matches production Dockerfile**：
   - 用 `awk` 取出 `Dockerfile` 的 `AS javsp` 基镜像与 `Dockerfile.go` 的 `AS runtime`
     基镜像，硬断言两者字符串相等（当前均为 `python:3.12-slim`）；
   - 真正 `docker run` 生产基镜像与 `Dockerfile.go` 的 `go-build` 基镜像（`golang:` 开头）
     读取 `/etc/os-release` 的 `VERSION_CODENAME`，断言两者相同，并把生产 codename 写入
     `PROD_CODENAME`，传给验证脚本做发行版对齐断言。
2. 镜像内容烟测补充：打印 `ffmpeg -version | head -1`；`ffmpeg -hide_banner -hwaccels`
   必须含 `vaapi`；`ldd /app/javsp-go` 不得有 `not found`（确认 cgo libwebp/glibc 在
   trixie runtime 可解析）。
3. 新步骤 **Verify preview VAAPI probe and /api/ffmpeg/verify parity**：
   - 运行 `docker run --rm --entrypoint python3 <preview> /app/scripts/verify_preview_vaapi.py
     --expected-codename "$PROD_CODENAME"`；
   - 若 runner 上存在 `/dev/dri/renderD128`，则加 `--device /dev/dri/renderD128` 与
     `--require-hardware`，要求真实硬件路径全部通过；
   - 输出（`#VAAPI ...`）写入 `$GITHUB_STEP_SUMMARY`。
4. `on.push.branches` 与 `go-preview`/`build` 的 ref 条件加入候选分支
   `cruz0407/189-p7-imgbase`（与既有 `cruz0407/189-go-dev` 约定一致），使本候选分支
   推送即触发 Go 测试 + 预览镜像构建/烟测。

### 2.3 `scripts/verify_preview_vaapi.py`（新验证脚本，镜像内运行）

机器可读 `#VAAPI check <name> ok|fail|info <detail>` 输出，任何 fail 退出码非 0：

1. **基镜像 / FFmpeg 对齐**
   - `/etc/os-release` codename 与 `--expected-codename`（生产基镜像实测 codename）一致；
   - 记录 `dpkg-query` 的 `ffmpeg`、`libva2`、`intel-media-va-driver`、`libwebp7`、`libc6`、
     `python3` 版本；
   - 解析 `ffmpeg -version`，要求 **major >= 6**（verbose hwaccel 标记引入版本）；
   - `ffmpeg -hwaccels` 必须列出 `vaapi`；`ldd /usr/bin/ffmpeg` 必须链接 `libva.so`；
     `/usr/lib/x86_64-linux-gnu/dri/iHD_drv_video.so` 存在；
   - `ldd /app/javsp-go` 无 `not found`（cgo 依赖闭环）。
2. **真实硬件路径**（存在可读写 `/dev/dri/renderD*`）
   - 直接运行 init 探针：
     `ffmpeg -nostdin -hide_banner -loglevel verbose -init_hw_device vaapi=javsp_probe:<node> -f lavfi -i nullsrc=s=64x64:d=0.04 -frames:v 1 -f null -`
     要求 rc=0 且 stderr 含 libva/VA-API/`Using device` 初始化证据；
   - 生成 1 秒 H.264 测试片后用
     `-loglevel verbose -hwaccel vaapi -hwaccel_device <node> -ss 0.5 -i ... -vf scale=320:180 -q:v 3`
     解一帧：要求 rc=0、JPEG 可解码、stderr 必须含
     `because of requested hwaccel method vaapi`（无静默回退），并记录 libva/VA-API 行；
   - 启动一次性 Go 服务（全新 temp data dir，`--no-scheduler --no-task-workers`），
     admin/admin 登录后 `POST /api/ffmpeg/verify {"mode":"vaapi"}`，与同环境 Python
     `ffmpeg_hwaccel.verify("vaapi")` 逐字段对比（忽略 `elapsed_ms`），要求双方
     `ok=true`、`backend=vaapi`、`device=<node>`、`error=""`、
     `message="硬件解码验证通过：vaapi"`。
3. **无 GPU 路径**（GitHub-hosted runner 无 `/dev/dri`）
   - `--require-hardware` 时直接 fail（用于 NAS / 带 `--device /dev/dri/renderD128` 的自托管 runner）；
   - 否则显式记录 `real_direct_probe skipped: no /dev/dri/renderD*`，断言 Go 端点与 Python
     `verify("vaapi")` 在不可用设备路径下语义一致（`ok=false`、`backend=none`、`device=""`、
     相同的 `error`/`message`）；
   - 再用**明确标注为 stub 的 ffmpeg**（模拟 ffmpeg 7.1.x 工作态 VAAPI：`-hwaccels`、
     `-init_hw_device` 的 libva 初始化行、解码 verbose 的 hwaccel 标记；真实编码/解码委托
     `/usr/bin/ffmpeg` 产出有效 JPEG）+ 临时普通文件 `/dev/dri/renderD128` 跑成功路径，
     断言 Go `/api/ffmpeg/verify` 与 Python `verify("vaapi")` 均 `ok=true`、字段完全一致。
     该路径只覆盖契约/成功语义，不等价于硬件实测，真实硬件必须用 `--require-hardware`。

NAS / 自托管带核显 runner 的真实硬解验收命令：

```sh
docker run --rm --device /dev/dri/renderD128 --entrypoint python3 \
  ghcr.io/cruz0407/javsp-web-fnos:go-preview-<shortsha> \
  /app/scripts/verify_preview_vaapi.py --require-hardware --expected-codename trixie
```

期望关键行：

```text
#VAAPI hardware_mode hardware
#VAAPI check real_direct_probe ok node=/dev/dri/renderD128 init_rc=0 decode_rc=0 marker=yes frame_usable=True silent_fallback=False
#VAAPI check go_endpoint_hardware ok {... "ok": true, "mode": "vaapi", "backend": "vaapi", "device": "/dev/dri/renderD128", "error": "", "message": "硬件解码验证通过：vaapi", "switched_to": "" ...}
#VAAPI check python_verify_hardware ok {...}
#VAAPI check semantic_parity_hardware ok fields identical (ignoring elapsed_ms)
#VAAPI result ok
```

## 3. FFmpeg 版本 / 探针对照

### 3.1 版本与能力

| 检查点 | 预览（修复前 bookworm） | 预览（修复后 = 生产 trixie） |
| --- | --- | --- |
| `/etc/os-release` | `VERSION_CODENAME=bookworm` | `VERSION_CODENAME=trixie` |
| `ffmpeg -version` | `5.1.9-0+deb12u1` | `7.1.6-0+deb13u1`（CI 构建预览镜像实测，与 NAS 生产一致） |
| `ffmpeg -hwaccels` | 含 `vaapi` | 含 `vaapi` |
| `-init_hw_device vaapi=...` | 通过（设备/VAAPI 显示可用） | 通过 |
| verbose 解码标记 `because of requested hwaccel method vaapi` | **不存在**（5.1 无此行） | **存在**（7.1 有） |
| Go/Python `verify("vaapi")` | 误报「未实际启用 vaapi（可能已静默回退软解）」 | `ok=true`「硬件解码验证通过：vaapi」 |
| libva2 / iHD | 2.17.0-1 / 23.1.1 | 2.22.0-3 / 25.2.3（随 trixie） |
| cgo libwebp / glibc | 1.2.4 / 2.36（go-build bookworm） | 1.5.0 / 2.41（go-build trixie） |

### 3.2 探针对照（应用侧命令）

| 步骤 | 命令要点 | bookworm 5.1.9 | trixie 7.1.6 |
| --- | --- | --- | --- |
| 能力探测 | `ffmpeg -nostdin -hide_banner -hwaccels` | 列表含 vaapi | 列表含 vaapi |
| 设备初始化 | `ffmpeg -loglevel error -init_hw_device vaapi=javsp_probe:/dev/dri/renderD128 -f lavfi -i nullsrc=s=64x64:d=0.04 -frames:v 1 -f null -` | rc=0 | rc=0 |
| 真实解码 | `ffmpeg -loglevel verbose -hwaccel vaapi -hwaccel_device /dev/dri/renderD128 -ss 0.5 -i verify.mp4 -frames:v 1 -an -sn -vf scale=320:180 -q:v 3 -y frame.jpg` | rc=0、JPEG 正常、stderr **无** hwaccel 选择标记 → verify 失败 | rc=0、JPEG 正常、stderr **有** `Selecting decoder 'h264' because of requested hwaccel method vaapi` → verify 通过 |
| Go `/api/ffmpeg/verify` | POST `{"mode":"vaapi"}` | `ok=false`, error=`FFmpeg 未实际启用 vaapi 硬件解码（可能已静默回退软解）` | `ok=true`, message=`硬件解码验证通过：vaapi` |
| Python `ffmpeg_hwaccel.verify('vaapi')` | 与 Go 同 `marker` 判断 | 同 Go 误报 | 同 Go 通过 |

说明：上表 bookworm/trixie 行为来自 NAS 实测版本与 FFmpeg 上游源码对照（标记行在
`n6.0`/`n7.1.6` 存在、`n5.1.9` 不存在）；实际构建镜像的精确版本与探针输出由 CI 的
**Verify preview VAAPI probe and /api/ffmpeg/verify parity** 步骤以 `#VAAPI` 行记录到
Actions Step Summary（下方 §4 为本次真实 CI 记录）。

## 4. 验证结果（真实 CI）

本机（Windows，无 Docker/Go）已验证：`python -m py_compile scripts/verify_preview_vaapi.py`
通过、脚本内嵌 stub ffmpeg 可编译、workflow YAML `yaml.safe_load` 解析通过。

推送 `cruz0407/189-p7-imgbase` @ `ff143541` 后，工作流 **Docker (fnos bridge)**
run `50079779569` 全绿：

- `go` job（ID `154397057899`）：`go vet ./...`、`go test ./...`（含 `TestWebPGoldenDigest`）、
  `GOOS=linux` cgo 构建全部通过（Go 包零改动）。
- `go-preview` job（ID `154397058781`，7m8s）：通过。
  - 基镜像断言：production `python:3.12-slim` == preview runtime `python:3.12-slim`；
    preview go-build `golang:1.24-trixie`；生产 codename `trixie` == go-build codename `trixie`。
  - 镜像内实测：`ffmpeg version 7.1.6-0+deb13u1`、`pkg_ffmpeg 7:7.1.6-0+deb13u1`、
    `libva2 2.22.0-3`、`intel-media-va-driver 25.2.3+dfsg1-1`、`libwebp7 1.5.0-0.1`、
    `libc6 2.41-12+deb13u5`；`ffmpeg -hwaccels` = `vaapi,qsv,cuda`；
    `ffmpeg` 链接 `libva.so.2`；`iHD_drv_video.so` 存在（18,157,784 bytes）；
    `/app/javsp-go` ldd 6 个库、`unresolved=0`。
  - `#VAAPI` 结果（GitHub-hosted runner 无 `/dev/dri`，`hardware_mode=unavailable-simulated`）：
    - 真实 ffmpeg 不可用设备路径：Go `/api/ffmpeg/verify` 与 Python `verify('vaapi')` 均
      `ok=false, backend=none, device="", error=未发现 /dev/dri/renderD* 设备（Docker 需要 --device /dev/dri）；已回退软件解码`，
      `semantic_parity_unavailable ok fields identical (ignoring elapsed_ms)`；
    - 明确标注 stub 的成功语义路径（临时 stub ffmpeg + 临时 `/dev/dri/renderD128` 普通文件）：
      `simulated_direct_probe ok marker=yes frame_usable=True`；Go 端点与 Python verify 均返回
      `ok=true, mode=vaapi, backend=vaapi, device=/dev/dri/renderD128, error="", message=硬件解码验证通过：vaapi, switched_to=""`，
      `semantic_parity_simulated_success ok fields identical`；
    - `#VAAPI result ok`。
  - 镜像内容/启动/桥接/Xvfb 烟测通过；发布
    `ghcr.io/cruz0407/javsp-web-fnos:go-preview-ff14354`，digest
    `sha256:d12327ff31214caff930fe3cabb95ebf7823096bd8343788d189d00764de8da0`，
    linux/amd64 大小 `493123756` bytes；artifact `go-preview-image` 上传成功。
- 真实 VAAPI 硬解验收（尚需硬件宿主）：GitHub-hosted runner 无 `/dev/dri`，CI 已显式标记
  `skipped: no /dev/dri/renderD*` 并以语义/stub 路径覆盖；真实硬解请在带
  `/dev/dri/renderD128` 的 NAS/自托管 runner 执行 §2.3 的 `--require-hardware` 命令，
  期望 `hardware_mode=hardware`、`real_direct_probe ok`（`marker=yes silent_fallback=False`）、
  `go_endpoint_hardware ok`、`python_verify_hardware ok`、`semantic_parity_hardware ok`。

## 5. 回滚 / 安全

- 生产 `./Dockerfile`、`latest`/`v*`/`sha-*` tag 一律未触碰；预览镜像仍只允许
  `ghcr.io/*:go-preview-*` 推送（CI 中 `case` 硬断言保留）。
- 若需回退：预览实例回滚到上一个 `go-preview-<shortsha>` 或生产 Python 镜像
  `ghcr.io/cruz0407/javsp-web-fnos:sha-04fade5`（见 `docs/reports/189-rollback-drill.md`）。
