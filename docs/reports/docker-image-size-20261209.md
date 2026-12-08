# Docker 更新下载量与首次体积优化（#129，2026-12-09）

## 结论

- 基线为 `main c691047621fb8a5b7193f1a84a98c4316d4f9107`，已包含 #127 FC2 本地抽帧与 #128 榜单扩展下载。基线镜像 `sha-c691047`（当时 `latest`）的 OCI manifest digest 为 `sha256:d5a2ce69c00f3e43760da1a510934ff862cdee731b01cbfe6460772309be65f8`，16 层合计 `487,704,059` 字节，`docker image inspect .Size` 为 `487,719,234` 字节。
- 合并后 `main 928474c61e73b9b0c099f789e9f605f1ea1882ce` 的 `sha-928474c` / `latest` OCI manifest digest 为 `sha256:efa94ddd65ad801354f9b79618e043c04fe7008755bca397e6980adcd0928a7e`，17 层合计 `462,200,470` 字节，`.Size` 为 `462,216,394` 字节。
- 依赖层已与源码/发布标识分离；apt 系统层、pip 依赖层分别独立。分支 P2/P3 与合并后 A/B 探针中，`RootFS.Layers` 的依赖层均复用；其中第 6 层为 apt/Chromium/FFmpeg，第 7 层为 pip。
- 普通应用更新只需重新下载应用层。合并后 main manifest 第 9–16 层实际压缩字节合计 `2,540,940` 字节；同一 runner 连续构建的 A/B manifest 层差实测新增 `2,540,981` 字节（7 层），apt/pip/vendor 层复用，证明 **2.4 MiB 来自真实 manifest 层差，不是估算**。`vendor/JavSP` 同时变化时再加 `7,857,271` 字节，合计 `10,398,211` 字节（**9.92 MiB**）。优化前同一基线更新约 **347.9 MiB**（364,776,484 字节，含最大依赖层）。
- 默认完整镜像 `.Size` 从 `487,719,234` 降至 `462,216,394` 字节，减少 `25,502,840` 字节（**24.32 MiB，-5.23%**）。Sakura 兼容目标同步从 `507,658,321` 降至 `482,154,926` 字节。
- 删除内容均为确认不参与默认运行路径的产物：Chromium Vulkan 校验层、pip 生成的 `.pyc`、Selenium Manager 的非 linux-x86_64 二进制。默认镜像功能范围不变，未新增轻量标签。

## 基线与逐层核算

基线 manifest 层（按 manifest 顺序）：

| 层 | digest | 字节 | 内容 |
| --- | --- | ---: | --- |
| 0 | `sha256:40748add9f4f6f944f334cbfc286590d6e93f60fb06f6ee7ffa1b894080ad861` | 29,842,182 | Debian trixie 基础层 |
| 1 | `sha256:30cf67d7101c07c55eef20970bc403fbde5f8600c2c4c38b4881a2da4fffb0b6` | 1,290,225 | 基础 apt（ca-certificates/netbase/tzdata） |
| 2 | `sha256:e3e428093f5e80791498526d73a46eabf0e69575dc10897cf47aa99120e41712` | 12,122,319 | CPython 构建 |
| 3 | `sha256:286d8c291daa64125703b22c3d009462bcae0b630eaa16ad5b934502c4917233` | 248 | python3 符号链接 |
| 4 | `sha256:6c261aa9ab96776d76f042a692423dddc475b384aed8385a75f6ac81d80a5fc2` | 93 | `WORKDIR /app` |
| 5 | `sha256:50ed81b069139d938386a0aae114ede33113c3360003acaff37d619061677ba8` | 511 | `requirements.txt` |
| 6 | `sha256:e3693710a48b8994e6a8ac1d0d27f579f71e208c33bbc74dd143a1654263103b` | 7,857,269 | `vendor/JavSP` |
| 7 | `sha256:7c19cf570a79ae55723d11046a337e0c04b93e0ca2631be2ef9583faad0818c1` | 434,050,623 | apt：Chromium/驱动/FFmpeg/noVNC/x11vnc/xvfb + pip |
| 8 | `sha256:89eb97c7e6fee18cd9da280ace5011063420e7e16259686d16886c9000efda0d` | 2,254,805 | `javsp_web` |
| 9 | `sha256:009288eef029b1154d07e948306ad7c995615cde61fdcda852f10774e38370bf` | 11,494 | `extension` |
| 10 | `sha256:4f4fb700ef54461cfa02571ae0db9a0dc1e0cdb5577484a6d75e68dc38e8acc1` | 32 | 扩展 manifest 校验 |
| 11 | `sha256:f7b848c63d71134e119d04bf504b074fdcd63807beac8b5b04a9fd1a4b6e679b` | 216,196 | 前端 `next` 产物 |
| 12 | `sha256:e5520f0ead769d5fae3219dbaa4ce470614196405e62c7db09574bc42000a408` | 47,692 | `scripts` |
| 13 | `sha256:3e60258f460eff37a072cb2b32b1dd64a9c3e1ee107de8b0595e9cc6a446f245` | 9,791 | launcher/README/entrypoint |
| 14 | `sha256:52a4a913cc861958559afbef8b392bc71d26bd3a044393943d571b866ea1ec4b` | 468 | chmod |
| 15 | `sha256:e4c654c00de5bc92d345505875df4accb288a8b4e8580fd6de3657a43a7542d3` | 111 | `/app/data` |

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
- 合并提交 `928474c61e73b9b0c099f789e9f605f1ea1882ce`：分支基于 `c691047`，合并无冲突，保留 `--no-ff` 合并提交；main Docker CI `48140274302` 成功并推送 GHCR。

代码验证 SHA 为 `e5ecdfe`，合并后 main 为 `928474c`；本报告提交只修改文档，不进入镜像。

## 合并后 main 实际 manifest

main `928474c` CI `48140274302` 构建并推送的镜像（`sha-928474c` / `latest`，OCI manifest `sha256:efa94ddd65ad801354f9b79618e043c04fe7008755bca397e6980adcd0928a7e`，17 层，合计 `462,200,470` 字节）：

| 层 | digest | 字节 | 内容 |
| --- | --- | ---: | --- |
| 0 | `sha256:40748add9f4f6f944f334cbfc286590d6e93f60fb06f6ee7ffa1b894080ad861` | 29,842,182 | Debian trixie 基础层 |
| 1 | `sha256:30cf67d7101c07c55eef20970bc403fbde5f8600c2c4c38b4881a2da4fffb0b6` | 1,290,225 | 基础 apt |
| 2 | `sha256:e3e428093f5e80791498526d73a46eabf0e69575dc10897cf47aa99120e41712` | 12,122,319 | CPython 构建 |
| 3 | `sha256:286d8c291daa64125703b22c3d009462bcae0b630eaa16ad5b934502c4917233` | 248 | python3 符号链接 |
| 4 | `sha256:cb6d33c6a1ee0372b6ec7734080f8210413217f584768a1e1a34f1037fe59d07` | 93 | `WORKDIR /app` |
| 5 | `sha256:6771a1a16004d8070da3c4c05cd9409f18579c7846acecd559b49ebf8526fff8` | 509 | `requirements.txt` |
| 6 | `sha256:945e46fa6c4d815c48235c1f6786afcd18ee9eb13946f78c2955c1778e061530` | 370,679,315 | apt：Chromium/驱动/FFmpeg/noVNC/x11vnc/xvfb（已删 Vulkan 校验层） |
| 7 | `sha256:34e027f32b1ee97a212fd205fa979dc0f57e877a8758a412b5b1d5dd43636bec` | 37,867,368 | pip 依赖（`--no-compile`，已删非本平台 Selenium Manager） |
| 8 | `sha256:425ba51e9145224e6f2e736c221088396029efdbacb7624fb07ff1917df3ec2b` | 7,857,271 | `vendor/JavSP` |
| 9 | `sha256:0ced18e631378584237ed0b9d48feb5cc88c77555aa78377b46124ba7c412197` | 2,254,783 | `javsp_web` |
| 10 | `sha256:7c7107c03aee003694ee41fc4c2ee0dbf6aa17d3b0eea0e811959ae3cd09de2d` | 11,498 | `extension` |
| 11 | `sha256:4f4fb700ef54461cfa02571ae0db9a0dc1e0cdb5577484a6d75e68dc38e8acc1` | 32 | 扩展 manifest 校验（空层） |
| 12 | `sha256:93536b7e046542c831c2d9d286883ff0261b37c2214d1e82a5bfda41284e5b3a` | 216,198 | 前端 `next` 产物 |
| 13 | `sha256:4959f4a6141c8feac10970acb79331170bd5fec5b1ac792e7a943e5ad8b029db` | 47,695 | `scripts` |
| 14 | `sha256:c8a747f22580cb57cd3368c2ba50263fdbf2d044bd60d49c6bdd8fb1253ef7fe` | 10,153 | launcher/README/Dockerfile/entrypoint |
| 15 | `sha256:2c6facef5e23ceaec23cb005ccfb9b83ccbf2bece99c5284018ca0814994dace` | 469 | chmod |
| 16 | `sha256:b9ca0ecf11ca95d50e97f3a625bbff550393a41eac680dae11960fd955605edb` | 112 | `/app/data` |

与基线 `sha-c691047` manifest 对比：

- 共享第 0–3 层和空层（第 11 层），合计 `43,255,006` 字节。
- 其余 12 层为新层。持有旧镜像层时，从 `c691047` 首次切换到 `928474c` 需下载 `418,945,464` 字节（**399.54 MiB**）；旧镜像独有层 `444,449,053` 字节不会在新拉取中重复下载。
- 首次拉取（无本地层）为全部 17 层，合计 `462,200,470` 字节（440.79 MiB）。

## 更新下载量验证

合并后 main manifest 的层差（真实压缩字节，非估算）：

- 应用相关层为第 9–16 层（`javsp_web`、`extension`、清单校验空层、next、scripts、launcher、chmod、data），合计 `2,540,940` 字节。
- 探针 CI `48141797682` 在同一 runner、同一构建缓存下连续构建两次：A manifest `sha256:fea881d0678a1d8083e2fb0a0eba6bdb579a940f7074fe34f3b215af25090d97`（17 层，`462,200,672` 字节）；B 仅给 `javsp_web/__init__.py` 追加一行注释，manifest `sha256:b2e367cb76a9befd8490fa14e2acfa52632a12a585d85d8d3b361415bfb885f6`（17 层，`462,200,730` 字节）。
- B 相对 A 新增 7 层、合计 `2,540,981` 字节（`javsp_web` 2,254,854、next 216,202、scripts 47,692、extension 11,496、launcher 10,154、chmod 472、data 111）；apt、pip、vendor 与空层共 10 层复用。`javsp_web` 变化后其后的 COPY 层按构建链重新生成，因此普通源码更新新增约 2.42 MiB，与第 9–16 层求和一致。
- `vendor/JavSP` 是第 8 层（`7,857,271` 字节），仅在 vendor 内容变化时重新下载；apt/pip 依赖层不随应用更新变化。
- 探针使用临时分支 `probe/129-layers`，验证后删除，未合并；其镜像只在 runner 内导出 OCI 清单，未推 GHCR。

| 更新范围 | 新增字节 | 约 |
| --- | ---: | ---: |
| 应用层（main manifest 第 9–16 层求和） | 2,540,940 | 2.42 MiB |
| 实测 A→B（仅 `javsp_web` 一行注释） | 2,540,981 | 2.42 MiB |
| 应用层 + `vendor/JavSP` 同时变化 | 10,398,211 | 9.92 MiB |
| 优化前（`b9f568b`→`1c3e7bb`，未复用最大层） | 364,776,484 | 347.9 MiB |

缓存未命中时的冷构建仍会重新执行 apt/pip，文件 mtime 不同导致依赖层 diffID 变化；此时更新会退回接近全量下载。GHA 缓存按分支隔离，合并后的第一次 main 构建为冷构建，第二次起复用。这是本次未消除的边界。

## 首次体积与 FFmpeg 增量

- 完整镜像：`487,719,234` → `462,216,394` 字节；净减 `25,502,840` 字节（24.32 MiB）。OCI 压缩层合计由 `487,704,059` 降至 `462,200,470` 字节。
- 删除项实测/估算：`.pyc` 27.5 MiB 解包（2,017 文件，gzip 约 10.9 MiB）；Selenium Manager 非本平台 15.6 MiB（约 8.1 MiB）；Vulkan 校验层 22.6 MiB（约 5.7 MiB）。
- FFmpeg：`c691047` 相比前一 main `8f546cb` 镜像增加 `79,673,173` 字节（75.98 MiB，含 #127/#128 应用改动）。apt 解析显示 ffmpeg 新增 93 个包、下载合计 `63.6 MiB`；其中 `libflite1` 12.8 MiB、`libcodec2` 8.0 MiB、`libavcodec61` 5.7 MiB、`libavfilter10` 4.1 MiB、`libplacebo349` 2.5 MiB、`libsvtav1enc2` 2.4 MiB 等。未删除 FFmpeg 组件，抽帧功能保持。

## 功能回归

- `c691047` main CI `48130701378`：成功；容器内 `216 passed, 1 skipped`，包含 `tests/test_extension_download.py` 的登录校验、ZIP 内容与文件逐字节比对，以及 `tests/test_local_stills.py`；`/next` 桌面/手机、升级回滚通过。
- P2 `48134380268`：成功；Sakura `105 passed`，容器内 API `216 passed, 1 skipped`，`/next` 桌面/手机全部通过，升级/重启/回滚 `upgrade/restart/rollback passed`。
- P4 `48138212648`：成功；同一镜像内 `Chromium 156.0.8078.129`、`ChromeDriver 156.0.8078.129`、`ffmpeg`/`ffprobe` 可执行，headless Chromium 成功渲染 `about:blank`。
- 合并后 main `928474c` CI `48140274302`：成功；容器内 `216 passed, 1 skipped`，Chromium/ChromeDriver/FFmpeg 冒烟、Sakura 插件、`/next` 桌面/手机、升级/重启/回滚全部通过，并完成 GHCR 推送。
- 探针 CI `48141797682`：成功；容器内 noVNC 静态资源 `vnc.html` 与 `app/ui.js` 存在，x11vnc 0.9.17 返回 `RFB 003.008` 握手，非 headless Chromium 在 Xvfb `:98` 下启动并持续运行 6 秒。未通过人工浏览器操作 noVNC 桌面。
- 扩展下载在 c691047 镜像内验证：`/api/discovery/ranking-extension.zip` 经认证后返回 ZIP，内容与 `/app/extension` 中显式清单文件逐字节一致；未登录返回 401。

## 未验证与边界

- 未在 NAS 上实测真实拉取/升级带宽；更新字节为 OCI 层字节与真实 manifest 层差证据。
- 合并后 main CI 已推送 `sha-928474c` / `latest`；本报告只记录合并提交的镜像 digest。报告提交会再次触发 main 构建，其 digest 由后续 CI 产生。生产未部署、未升级。
- 已自动验证容器内 noVNC 静态资源、x11vnc RFB 握手和非 headless Chromium 启动；未由人工通过浏览器操作 noVNC 桌面，也未在真实 NAS 上验证该路径。
- 未构建可选轻量镜像；默认完整镜像保留 Chromium/驱动/noVNC/FFmpeg。未移除 LLVM/Mesa 等高风险图形依赖。
- GHA 缓存失效或首次 main 构建时依赖层会重新生成，更新下载量不再保持 2.4–9.9 MiB。

## 证据索引

| 项目 | 值 |
| --- | --- |
| 基线 main | `c691047621fb8a5b7193f1a84a98c4316d4f9107` |
| 基线镜像 | `sha256:d5a2ce69c00f3e43760da1a510934ff862cdee731b01cbfe6460772309be65f8` |
| 合并后 main | `928474c61e73b9b0c099f789e9f605f1ea1882ce` |
| 合并后镜像 | `sha256:efa94ddd65ad801354f9b79618e043c04fe7008755bca397e6980adcd0928a7e`（`sha-928474c` / `latest`） |
| 首次拉取 / 首次切换 | `462,200,470` / `418,945,464` 字节 |
| 普通源码更新 | `2,540,981` 字节（A/B manifest 层差） |
| 分支最终代码 | `e5ecdfefe587ca828d6f98be8dd0590c795757d1` |
| 分支 CI | `48138212648`（成功） |
| main CI | `48140274302`（成功） |
| 层差探针 | `48141797682`（成功，A `fea881d0...`，B `b2e367cb...`） |
| 对照 CI | `48130701378`（main）、`48132494063`（P1）、`48134380268`（P2）、`48136436502`（P3 探针） |
