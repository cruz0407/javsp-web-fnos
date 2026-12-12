# 飞牛 JavSP Intel 核显透传与 40 帧软硬解实测（#146）

日期：2026-12-12　环境：飞牛 NAS `192.168.5.250`，i5-6400 / Intel HD Graphics 530（Skylake，Gen9），
容器 `javsp-web-fnos`（8090 HTTP、8091 HTTPS）。

## 结论

1. 宿主的 i915 核显正常，`/dev/dri/card0`、`/dev/dri/renderD128` 都在；只是容器没透传。
2. 原镜像 `sha-1be2261` **缺少 VAAPI 驱动**，即使透传设备也只能报
   `Failed to initialise VAAPI connection`，所以此前硬解不可能成功。
3. 最小补齐 `intel-media-va-driver`（iHD，Debian trixie main 源，25.2.3）后，
   容器内 `-hwaccel vaapi -hwaccel_device /dev/dri/renderD128` 真实硬解 H.264 成功。
4. 生产容器已重建为「原配置 + `/dev/dri/renderD128`」，服务健康，剩余 40 帧预览实测：
   硬件解码 CPU 时间下降约 40%，总耗时增加约 5%~10%（每帧一次 VAAPI 初始化开销）。

## 宿主只读核查（未改动宿主）

```
uname -a          6.18.18.c1274-trim #1274 SMP PREEMPT_DYNAMIC ... x86_64
/proc/modules     i915 4571136 55 - Live
/sys/module/i915  存在
/dev/dri          card0(226:0)、renderD128(226:128)，root:video 0660
/sys/class/drm    card0 -> 0000:00:02.0, renderD128
gt_max_freq_mhz   950
```

容器内访问情况：

| 访问方式 | `open(/dev/dri/renderD128)` | 说明 |
| --- | --- | --- |
| 仅 bind mount `/dev/dri` | `EPERM` | device cgroup 未放行（不是文件权限问题） |
| `--device /dev/dri/renderD128` | `ok` | 需要真正的设备透传 |

## 原镜像缺 VAAPI 驱动（实测）

`libva 1.22.0` 运行时在，但 DRI 目录只有 Mesa 的 `i915_dri.so` 等，没有 `iHD_drv_video.so` /
`i965_drv_video.so`：

```
libva: Trying to open /usr/lib/x86_64-linux-gnu/dri/iHD_drv_video.so
libva: va_openDriver() returns -1
libva: Trying to open /usr/lib/x86_64-linux-gnu/dri/i965_drv_video.so
libva: va_openDriver() returns -1
Failed to initialise VAAPI connection: -1 (unknown libva error).
```

另外 `i965-va-driver`（legacy）在 ffmpeg 7.1 下解 Skylake 会报
`Failed to read image from surface 0x...: 20 (the function is not implemented)`，
即使成功也无法取回画面，因此**不要**选 i965，选 iHD。

## 代码改动

`Dockerfile`：apt 依赖追加 `intel-media-va-driver`（只加硬解依赖，无其他更新）：

```dockerfile
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates chromium chromium-driver ffmpeg \
       fonts-noto-cjk intel-media-va-driver libseccomp2 x11vnc xvfb \
```

分支：`feat/vaapi-driver-146`（提交 `b3725bc`），同时更新 README 中关于「镜像内驱动」的说明。

飞牛 NAS 的 docker daemon 无法访问 `registry-1.docker.io`（`docker build` 拉
`node:22-bookworm-slim` 时报 `EOF`），本机也没有 Docker，所以生产先使用**基于当前
`sha-1be2261` 的最小派生镜像**：

```
FROM ghcr.io/cruz0407/javsp-web-fnos:sha-1be2261
RUN apt-get update && apt-get install -y --no-install-recommends intel-media-va-driver \
    && rm -rf /var/lib/apt/lists/* \
    && test -s /usr/lib/x86_64-linux-gnu/dri/iHD_drv_video.so
```

标签 `ghcr.io/cruz0407/javsp-web-fnos:sha-1be2261-vaapi146`
（镜像 ID `sha256:47505827c302`，父镜像即 `1be2261` 的 `sha256:ba8a1f2d8ede`）。
正式发布仍走仓库 CI：分支合入 main 后由 `docker-fnos.yml` 产出官方 `sha-<commit>` 镜像。

## 生产切换

原始容器：`f64a176aca8a`，镜像 `sha-1be2261`（RepoDigest `sha256:a22389ff3f31`），
仅透传 `/dev/fuse`，重启策略 `always`，5 个 bind 挂载、8090/8091、bridge 网络。

飞牛的容器创建接口不暴露 `--device`（`appcgi.dockermgr.containerCreate` 只接受
image/name/restart/memory/cpu/env/cmd/port/mount，未知字段被忽略），因此通过 Docker API
按原 inspect 逐字段重建（未用 privileged，未改宿主驱动）：

- 镜像：`sha-1be2261-vaapi146`
- 设备：`/dev/fuse` + `/dev/dri/renderD128`
- 其余（Env 29 项、5 个 bind、8090/8091、`always`、bridge、json-file 100m×5、Cmd、WorkingDir）逐项保留
- 原容器停止后改名为 `javsp-web-fnos-beforevaapi146` 留作回滚，未删除

回滚容器已改为 `restart=no`，避免宿主重启时与应用抢占 8090/8091。回滚：

```sh
docker stop javsp-web-fnos
docker rename javsp-web-fnos javsp-web-fnos-broken
docker rename javsp-web-fnos-beforevaapi146 javsp-web-fnos
docker start javsp-web-fnos
```

## 真实硬解证据（生产容器内）

```
libva: VA-API version 1.22.0
libva: Found init function __vaDriverInit_1_22
libva: va_openDriver() returns 0
Initialised VAAPI connection: version 1.22
VAAPI driver: Intel iHD driver for Intel(R) Gen Graphics - 25.2.3 ()
Selecting decoder 'h264' because of requested hwaccel method vaapi
```

应用自身「验证硬解」同一入口（`javsp_web.ffmpeg_hwaccel.verify`，即 `POST /api/ffmpeg/verify`
调用的函数）：

```
verify("auto")  -> ok=true  backend=vaapi device=/dev/dri/renderD128  elapsed 748.9 ms
verify("vaapi") -> ok=true  backend=vaapi device=/dev/dri/renderD128  elapsed 667.0 ms
status(): mode=auto source=default effective=vaapi(/dev/dri/renderD128) hardware=true
```

`verify()` 只有在 ffmpeg 日志出现
`because of requested hwaccel method vaapi` 时才判通过，因此不是「列出 hwaccels」式的假通过。

GPU 侧：`-hwaccel_output_format vaapi` + `hwdownload` 可正常出图（只有真 GPU surface 才能产出
`AV_PIX_FMT_VAAPI` 帧），i915 的 RC6 驻留与 GT 频率同步变化：

```
空闲 3s：rc6 增量 3024 ms / 3000 ms，gt_cur_freq 350 MHz
硬解 3s：rc6 增量  579 ms / 3000 ms，gt_cur_freq 433 MHz
```

生产容器内抓到的抽帧命令（同一批 40 帧流程中的实时进程）：

```
/usr/bin/ffmpeg -nostdin -hide_banner -loglevel error -ss 1126.342 \
  -hwaccel vaapi -hwaccel_device /dev/dri/renderD128 \
  -i /video/300MIUM-1436/4k688.com@300MIUM-1436.mp4 -frames:v 1 -an -sn \
  -vf scale=320:180:force_original_aspect_ratio=decrease,pad=320:180:... -q:v 3 -y .../009-0.jpg
```

## 40 帧软硬实测

输入（只读挂载，未写影片目录）：`/video/300MIUM-1436/4k688.com@300MIUM-1436.mp4`
（H.264 1920×1080，3.47 GB）；输出写临时目录 `/tmp/javsp-data`、`/tmp/prod-vaapi-test`，
不写正式缓存/影片/NFO。流程为项目真实入口 `local_preview.generate()`（40 帧抽样、
黑帧/重复帧过滤、5×8 拼图），CPU 秒由 `getrusage(SELF+CHILDREN)` 统计。

| 运行 | 策略 | 帧数 | 墙钟 | CPU 秒 | 子进程 CPU | 输出 |
| --- | --- | --- | --- | --- | --- | --- |
| 隔离容器 rep1 | none（软解） | 40/40 | 13.04 s | 22.51 | 21.88 | 1280×1932 JPEG 364 KB |
| 隔离容器 rep2 | none（软解） | 40/40 | 14.39 s | 23.65 | 23.15 | 372 KB |
| 隔离容器 rep1 | vaapi（硬解） | 40/40 | 14.75 s | 13.83 | 13.31 | 377 KB |
| 隔离容器 rep2 | vaapi（硬解） | 40/40 | 14.81 s | 14.05 | 13.49 | 362 KB |
| **生产容器** | vaapi（auto→vaapi） | 40/40 | 13.24 s | 13.03 | 12.35 | 377 KB |

- CPU 时间：软解 ≈ 22.5~23.6 s → 硬解 ≈ 13.0~14.1 s，**下降约 40%**。
- 墙钟：硬解略慢 5%~10%。原因是每帧独立启动 ffmpeg，`-ss` 定位后每一帧都要重新初始化
  VAAPI（约 0.3 s），40 帧累计约 12 s，与解码节省的时间接近。
  也就是说：单帧抽图场景硬解不省时间，省的是 CPU（同机并发刮削/预览时更明显）。
- 所有运行都没有出现 `已回退软件解码` 提示，输出 JPEG 均通过 PIL 校验。

另外单独验证解码吞吐（同一文件、`-f null`、300 帧）：软解 1.53 s / 2.84 CPU 秒，
硬解 1.65 s / 1.39 CPU 秒，同样表现为 CPU 减半、墙钟持平。

## 回退路径验证

| 场景 | 结果 |
| --- | --- |
| 未透传设备 | `status()` 报「未发现 /dev/dri/renderD* 设备（Docker 需要 --device /dev/dri）」，抽帧走软解 |
| bind 了 `/dev/dri` 但无 device 权限 | `verify()` 报「/dev/dri/renderD128 不可读写，容器缺少设备权限；已回退软件解码」 |
| 有设备、缺驱动 | `verify()` 报 `Failed to initialise VAAPI connection`，策略 `auto` 回退软解 |
| `JAVSP_FFMPEG_HWACCEL=none` | 40 帧软解正常出图（见上表） |
| 保存了显式 `vaapi` 但验证失败 | 端点会把策略切回 `none`（现行为，未改动） |

## 持久性与服务验证

- 8090 `/health`、8091（HTTPS）`/health` 均 `{"status":"ok","version":"1.1.43"}`。
- `/` 登录页 200，`/api/tasks` 仍 401（鉴权未被绕过）。
- 挂载全部就位：`/video` 84 个条目、`/trim/db`、`/trim/img`、`/certs`（只读）、`/app/data`。
- `docker restart` 后设备仍在（`/dev/dri/renderD128` 可 `open`），`status()` 依旧
  `auto → vaapi`（verify 500.9 ms、真实抽帧成功），重启策略 `always`；容器配置已持久化在
  Docker，宿主重启后自动带设备启动。
- 注意（镜像既有行为，与本次改动无关）：`docker restart` 若把 Xvfb 强杀而留下
  `/tmp/.X99-lock`，重启后的 Xvfb 会报 `Server is already active for display 99` 并退出，
  noVNC/x11vnc 随之不可用。本次遇到并已处理：`rm -f /tmp/.X99-lock /tmp/.X11-unix/X99` 后再
  restart，Xvfb（pid 768）与 x11vnc 已正常运行。
- FNOS 侧（`trim-cli docker container ls`）可见
  `javsp-web-fnos  ghcr.io/...:sha-1be2261-vaapi146  running`。

## 备份与清理

- 备份（本机受限目录 `%LOCALAPPDATA%\javsp-vaapi-146-backup`）：容器完整 inspect、
  原镜像 ID/RepoDigest、挂载/端口/网络/env/重启策略、飞牛桥接配置、宿主硬件报告、
  实测原始 JSON。未保存证书、密码等秘密。
- 保留：`javsp-web-fnos-beforevaapi146`（原容器，exited，可一键回滚）、
  原镜像 `sha-1be2261`、新镜像 `sha-1be2261-vaapi146`。
- 已删除：临时容器（`vaapi-test146`、`vaapi-bench146`、`vaapi-imgcheck`、`vb9`~`vb13`、
  探针容器）及其匿名卷、临时输出、宿主临时目录 `/vol1/1000/javsp/vaapi-probe`。
  `/flaresolverr` 等其他容器未改动。

## 未验项与限制

- 官方镜像仍待仓库 CI 产出：`Dockerfile` 改动在分支 `feat/vaapi-driver-146`，
  合入 main 后由 CI 构建并推送 `sha-<commit>`；生产当前跑的是本地最小派生镜像（同 SHA + 驱动层）。
- 「验证硬解」按钮走 HTTP 端点需要管理员登录，本任务无可用口令，因此直接调用同一函数
  （`ffmpeg_hwaccel.verify`）在生产容器内验证；HTTP 端点本身的鉴权未被改动。
- 飞牛容器管理界面没有「设备透传」入口，本次通过 Docker API 重建实现；若之后在飞牛界面里
  重建该容器，需要重新加上 `/dev/dri/renderD128`。仓库 `docker-compose.fnos.yml` 已给出注释形式的
  `devices:/dev/dri/renderD128` 示例（用 compose 项目部署时取消注释即可）。

## 返工：生产切到官方 `sha-490c340`（2026-12-12 17:45 CST）

官方 CI 镜像已可在 NAS 使用：`ghcr.io/cruz0407/javsp-web-fnos:sha-490c340`，
镜像 ID `sha256:9a56d1c83cd4…`，RepoDigest
`sha256:7b116a923a291525dcdfe031a13718448626054a47c0b89597d14f8ecd7fa89e`，
标签 revision 为 `490c340291a86c5151ed9bca0b7320b4570aa818`。镜像已包含
`intel-media-va-driver 25.2.3`（`iHD_drv_video.so`）。没有走 `docker save/load`，
也没有伪造镜像摘要。`imagePull` 端点对已存在标签快速返回 errno `52428822`，
因此本次以本地已存在的官方 digest 为准。

### 隔离验证（未写生产数据）

用官方镜像新建临时容器，透传 `/dev/fuse` 与 `/dev/dri/renderD128`，只读挂载
`/video` 与 `/certs`，数据目录指向容器内 `/tmp`，宿主端口 `18090/18091`：

| 项目 | 结果 |
| --- | --- |
| `open(/dev/dri/renderD128)` | rw/ro 均 `ok` |
| `open(/dev/fuse)` | rw/ro 均 `ok` |
| `iHD_drv_video.so` | 存在，`intel-media-va-driver 25.2.3` |
| `/video` 只读挂载 | 84 个条目，输入文件未变 |
| `/health` 8090/8091 | 均 `{"status":"ok","version":"1.1.43"}` |
| `verify("auto")` / `verify("vaapi")` | `ok=true`，`vaapi`，`/dev/dri/renderD128`，490.3 / 438.3 ms |
| 40 帧 auto（硬解） | 40/40，墙钟 17.09 / 14.65 s，CPU 14.59 / 13.76 s |
| 40 帧 none（软解） | 40/40，墙钟 14.53 s，CPU 22.76 s |
| 输出 JPEG | 1280×1932，PIL 校验通过 |

### 生产切换

生产原容器已带 `/dev/dri/renderD128`，但为消除中间状态并保留完整回滚，按以下方式
重建：先确认 `tasks` 无 `running/queued/pending`、无 `ffmpeg` 抽帧进程，停止并改名
当前容器为 `javsp-web-fnos-before-official146r`（exited，`restart=no`），再用官方镜像
创建 `javsp-web-fnos`。逐项保留：

- 设备：`/dev/fuse` + `/dev/dri/renderD128`，`CgroupPermissions=rwm`
- Env 29 项（仅 `JAVSP_WEB_RELEASE_COMMIT` 随镜像变为 `490c340…`）
- 5 个 bind（`/app/data`、`/video`、`/trim/db`、`/trim/img`、`/certs:ro`）
- `8090:8090`、`8091:8091`、bridge、`restart=always`、json-file 100m×5
- `Cmd=/app/docker-entrypoint.sh`、`WorkingDir=/app`、原 labels
- `Privileged=false`，未挂 Docker socket，未开放新管理端口，未改宿主驱动/权限

生产验证：

- 8090/8091 `/health` 均 ok（1.1.43）；`/` 登录页 200；`/api/tasks` 仍 401；HTTPS 同样 200/401。
- `/dev/dri/renderD128`、`/dev/fuse` rw/ro 均可 open；`/video` 84 项，四个数据/证书挂载就位。
- `verify("auto")` 与 `verify("vaapi")` 均 `ok=true`、backend `vaapi`、device
  `/dev/dri/renderD128`（468.7 / 454.1 ms）。
- 真实 VAAPI 日志：

```
Selecting decoder 'h264' because of requested hwaccel method vaapi
libva: Trying to open /usr/lib/x86_64-linux-gnu/dri/iHD_drv_video.so
libva: va_openDriver() returns 0
Initialised VAAPI connection: version 1.22
VAAPI driver: Intel iHD driver for Intel(R) Gen Graphics - 25.2.3 ().
```

- 40 帧真实预览（只读输入，输出写容器 `/tmp/prod-vaapi-test`）：auto→vaapi 40/40，
  墙钟 17.27 s，CPU 14.76 s；同一入口 `none` 40/40，墙钟 15.22 s，CPU 23.45 s。
  硬解 CPU 约降 37%，墙钟仍略慢（每帧重建 VAAPI 的开销），与上一轮结论一致。
- `docker restart` 后设备仍在，`verify("auto")` 仍通过（692.2 ms），`restart=always` 与
  设备配置已持久化。已知镜像行为：重启会留下 `/tmp/.X99-lock` 使 Xvfb/x11vnc 退出；
  本次已清理 lock 并重启 Xvfb/x11vnc，5900 恢复监听。核心 8090/8091 与硬解不受影响。

### 设备丢失预检

独立无设备容器（无 `/dev/dri`，保留 `/dev/fuse`）验证：

- 服务正常启动，8090 `/health` ok。
- `status()` 明确报告 `未发现 /dev/dri/renderD* 设备（Docker 需要 --device /dev/dri）`。
- 显式 `vaapi`：`verify("vaapi")` 返回 `ok=false`，错误为上述设备提示；40 帧预览仍
  40/40 成功，自动软解，CPU 22.89 s，日志含「已回退软件解码」。
- `auto` 模式在官方 490c340 镜像内的最终提示仍会被后续 cuda 候选覆盖成
  「未发现 NVIDIA 设备」；`status().backends` 仍保留 renderD 提示。仓库已修复该聚合
  逻辑（保留每个后端的不同失败原因，新增回归测试），随下一版官方镜像生效；本次不替换
  生产镜像。生产有设备，不受该文案缺陷影响。

### 备份与回滚

- 备份目录（NAS）：`/vol1/1000/javsp/backup-146r-20261212`，含
  `data-before-official146r.tar.gz`（22 MB）、切换前后 inspect、镜像 inspect、本报告证据。
- 回滚容器：`javsp-web-fnos-before-official146r`（exited，`restart=no`，带 fuse+renderD128），
  另有 `javsp-web-fnos-beforevaapi146`（原 `sha-1be2261`，`restart=no`）。
- 回滚命令：

```sh
docker stop javsp-web-fnos
docker rename javsp-web-fnos javsp-web-fnos-broken-146r
docker rename javsp-web-fnos-before-official146r javsp-web-fnos
docker update --restart=always javsp-web-fnos
docker start javsp-web-fnos
```

### 未验项

- 「验证硬解」HTTP 端点需要管理员口令，本次仍直接调用同一函数 `ffmpeg_hwaccel.verify`；
  端点鉴权未改动。
- 未重启宿主验证开机自启；容器 `restart=always`、设备与端口配置已持久化在 Docker。
- 未验证官方 registry 拉取通道（镜像已存在且 digest 匹配）；未执行生产库迁移脚本，未改
  `/video` 文件（测试输入 mtime 仍为 2026-12-07）、未改 NFO/图片/飞牛媒体库。
