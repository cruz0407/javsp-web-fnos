# Docker 更新下载量与首次体积优化（#129，2026-12-09）

## 结论

- 基线为 `main c691047621fb8a5b7193f1a84a98c4316d4f9107`，已包含 #127 FC2 本地抽帧与 #128 榜单扩展下载。镜像 `sha-c691047` / `latest` 的 OCI manifest digest 为 `sha256:d5a2ce69c00f3e43760da1a510934ff862cdee731b01cbfe6460772309be65f8`，16 层合计 `487,704,059` 字节，`docker image inspect .Size` 为 `487,719,234` 字节。
- 依赖层已与源码/发布标识分离；apt 系统层、pip 依赖层分别独立。跨应用提交验证中，`RootFS.Layers` 的依赖层 diffID 完全一致：P2 与 P3 共享第 0–8、11 层，其中第 6 层为 apt/Chromium/FFmpeg，第 7 层为 pip。
- 普通应用更新只需重新下载应用层。按 P2→P3 实测，仅 `javsp_web`、前端产物、脚本等变化时约 **2.4 MiB**；`vendor/JavSP` 同时变化时约 **9.9 MiB**。优化前同一基线更新约 **347.9 MiB**（364,776,484 字节，含最大依赖层）。
- 默认完整镜像首次体积从 `487,719,234` 降至 `462,216,442` 字节，减少 `25,502,792` 字节（**24.32 MiB，-5.23%**）。Sakura 兼容目标同步从 `507,658,321` 降至 `482,154,921` 字节。
- 删除内容均为确认不参与默认运行路径的产物：Chromium Vulkan 校验层、pip 生成的 `.pyc`、Selenium Manager 的非 linux-x86_64 二进制。默认镜像功能范围不变，未新增轻量标签。

## 基线与逐层核算

基线 manifest 层（按 manifest 顺序）：

| 层 | 字节 | 内容 |
| --- | ---: | --- |
| 0 | 29,842,182 | Debian trixie 基础层 |
| 1 | 1,290,225 | 基础 apt（ca-certificates/netbase/tzdata） |
| 2 | 12,122,319 | CPython 构建 |
| 3 | 248 | python3 符号链接 |
| 4 | 93 | `WORKDIR /app` |
| 5 | 511 | `requirements.txt` |
| 6 | 7,857,269 | `vendor/JavSP` |
| 7 | 434,050,623 | apt：Chromium/驱动/FFmpeg/noVNC/x11vnc/xvfb + pip |
| 8 | 2,254,805 | `javsp_web` |
| 9 | 11,494 | `extension` |
| 10 | 32 | 扩展 manifest 校验 |
| 11 | 216,196 | 前端 `next` 产物 |
| 12 | 47,692 | `scripts` |
| 13 | 9,791 | launcher/README/entrypoint |
| 14 | 468 | chmod |
| 15 | 111 | `/app/data` |

注：上表为按 manifest 顺序的 16 条记录；合计与 `487,704,059` 一致。基线旧版对比（`sha-b9f568b` → `sha-1c3e7bb`，未含 FFmpeg）共 14 层、`408,031,458` 字节，最大依赖层 `354,399,277` 字节；该次更新除可复用的基础层外新增 `364,776,484` 字节。旧版最大层在两次构建中不同，更新实际上仍会下载约 347.9 MiB。

依赖层解包体积（`sha-1c3e7bb` 最大层，882.2 MiB，压缩 338.0 MiB）：

| 组件 | 解包 |
| --- | ---: |
| Chromium 主程序 | 316.3 MiB |
| libLLVM19 | 123.7 MiB |
| chromium-common | 65.1 MiB |
| Mesa libgallium | 40.6 MiB |
| Chromium 驱动 | 24.0 MiB |
| Python site-packages | 156.7 MiB |

## 实现

分支 `cruz0407/javsp-docker-size`（基于 `c691047`）：

- `1906ccbb45a4e2d83f6eb3c58a25a42f5fe072cb`：依赖层前只保留 `requirements.txt`；`JAVSP_WEB_RELEASE_*` ARG/ENV 与源码复制移到依赖 RUN 之后；apt 与 pip 拆成两层；工作流增加 GHA Buildx 缓存（`scope=javsp` / `scope=sakura`）并输出 `RootFS.Layers` 与 `docker history`。
- `7950bcd30b9a2bd5dcee75fb86639d5183169716`：安装层内删除 `/usr/lib/chromium/libVkLayer_khronos_validation.so`；pip 使用 `--no-compile`；删除 Selenium Manager 的 `macos`、`windows`、`linux-arm64` 目录，保留 `linux-x86_64`。
- `e5ecdfefe587ca828d6f98be8dd0590c795757d1`：工作流增加容器内 Chromium/ChromeDriver/FFmpeg 冒烟步骤。该提交仅改工作流，镜像内容与 `7950bcd` 相同。

代码验证 SHA 为 `e5ecdfe`；报告提交只新增本文件，不进入镜像。

## 更新下载量验证

在分支 CI 上连续构建两个应用提交，保持依赖输入相同：

- P2 `7950bcd`：`RootFS.Layers` 17 层，镜像 `462,216,447` 字节。
- P3 `342c4b6`（临时探针，仅给 `javsp_web/__init__.py` 增加一行注释；验证后已重置）：镜像 `462,216,488` 字节（+41 字节）。
- 两次构建共享第 0–8、11 层；第 6 层 apt 与第 7 层 pip 的 diffID 完全一致。第 9 层 `javsp_web`、第 10 层 `extension`、第 12–16 层（next/scripts/launcher/chmod/mkdir）因内容或拷贝时间变化重新生成。

按基线 manifest 对应层压缩体积估算更新新增字节：

| 更新范围 | 新增字节 | 约 |
| --- | ---: | ---: |
| 仅应用层（P2→P3 实测 diffID 变化层） | 2,540,557 | 2.42 MiB |
| 应用层 + `vendor/JavSP` 同时变化 | 10,397,826 | 9.92 MiB |
| 优化前（`b9f568b`→`1c3e7bb`，未复用最大层） | 364,776,484 | 347.9 MiB |

缓存未命中时的冷构建仍会重新执行 apt/pip，文件 mtime 不同导致依赖层 diffID 变化；此时更新会退回接近全量下载。GHA 缓存按分支隔离，合并后的第一次 main 构建为冷构建，第二次起复用。这是本次未消除的边界。

## 首次体积与 FFmpeg 增量

- 完整镜像：`487,719,234` → `462,216,442` 字节；阶段二净减 `25,502,792` 字节（24.32 MiB）。
- 删除项实测/估算：`.pyc` 27.5 MiB 解包（2,017 文件，gzip 约 10.9 MiB）；Selenium Manager 非本平台 15.6 MiB（约 8.1 MiB）；Vulkan 校验层 22.6 MiB（约 5.7 MiB）。
- FFmpeg：`c691047` 相比前一 main `8f546cb` 镜像增加 `79,673,173` 字节（75.98 MiB，含 #127/#128 应用改动）。apt 解析显示 ffmpeg 新增 93 个包、下载合计 `63.6 MiB`；其中 `libflite1` 12.8 MiB、`libcodec2` 8.0 MiB、`libavcodec61` 5.7 MiB、`libavfilter10` 4.1 MiB、`libplacebo349` 2.5 MiB、`libsvtav1enc2` 2.4 MiB 等。未删除 FFmpeg 组件，抽帧功能保持。

## 功能回归

- `c691047` main CI `48130701378`：成功；容器内 `216 passed, 1 skipped`，包含 `tests/test_extension_download.py` 的登录校验、ZIP 内容与文件逐字节比对，以及 `tests/test_local_stills.py`；`/next` 桌面/手机、升级回滚通过。
- P2 `48134380268`：成功；Sakura `105 passed`，容器内 API `216 passed, 1 skipped`，`/next` 桌面/手机全部通过，升级/重启/回滚 `upgrade/restart/rollback passed`。
- P4 `48138212648`：成功；同一镜像内 `Chromium 156.0.8078.129`、`ChromeDriver 156.0.8078.129`、`ffmpeg`/`ffprobe` 可执行，headless Chromium 成功渲染 `about:blank`。
- 扩展下载在 c691047 镜像内验证：`/api/discovery/ranking-extension.zip` 经认证后返回 ZIP，内容与 `/app/extension` 中显式清单文件逐字节一致；未登录返回 401。

## 未验证与边界

- 未在 NAS 上实测真实拉取/升级带宽；更新字节为 OCI 层字节与 diffID 复用证据。
- 分支镜像未推 GHCR；最终发布 digest 需合并 main 后由 main CI 生成。本次未推 main、未升级生产。
- 未实际操作容器内非 headless Chromium + noVNC 人工验证路径；现有 Playwright `/next` 使用宿主机浏览器。冒烟仅验证容器内 headless Chromium 启动与渲染。
- 未构建可选轻量镜像；默认完整镜像保留 Chromium/驱动/noVNC/FFmpeg。未移除 LLVM/Mesa 等高风险图形依赖。
- GHA 缓存失效或首次 main 构建时依赖层会重新生成，更新下载量不再保持 2.4–9.9 MiB。

## 证据索引

| 项目 | 值 |
| --- | --- |
| 基线 main | `c691047621fb8a5b7193f1a84a98c4316d4f9107` |
| 基线镜像 | `sha256:d5a2ce69c00f3e43760da1a510934ff862cdee731b01cbfe6460772309be65f8` |
| 分支最终代码 | `e5ecdfefe587ca828d6f98be8dd0590c795757d1` |
| 分支 CI | `48138212648`（成功） |
| 对照 CI | `48130701378`（main）、`48132494063`（P1）、`48134380268`（P2）、`48136436502`（P3 探针） |
