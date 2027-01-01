<div align="center">

<img src="./javsp_web/web/assets/javsp-logo.png" alt="JavSP WEB Logo" width="120" height="120">

# JavSP WEB

**影片信息刮削与媒体库管理**

[![Release](https://img.shields.io/github/v/release/APecme/JavSP-Web?label=Release&color=ff5c35&style=flat-square)](https://github.com/APecme/JavSP-Web/releases/latest)
[![Docker](https://img.shields.io/badge/Docker-apecme%2Fjavsp--web-2496ED?logo=docker&logoColor=white&style=flat-square)](https://hub.docker.com/r/apecme/javsp-web)
[![Windows](https://img.shields.io/badge/Windows-EXE-0078D4?style=flat-square)](https://github.com/APecme/JavSP-Web/releases/latest/download/JavSP-Web.exe)
[![License](https://img.shields.io/badge/License-GPL--3.0-263146?style=flat-square)](./vendor/JavSP/LICENSE)

**[使用文档](https://apecme.github.io/JavSP-Web/docs.html) · [下载正式版](https://github.com/APecme/JavSP-Web/releases/latest) · [反馈问题](https://github.com/APecme/JavSP-Web/issues)**

</div>

<div align="center">

> **把影片文件，变成漂亮的媒体库。**
>
> 识别番号、刮削资料、生成 NFO 与图片，再按你的规则整理文件。<br>
> 在封面墙浏览收藏，用 AI 辅助刮削与翻译。
>
> **Windows EXE · Docker / NAS · WEB · 18+**

</div>

---

JavSP WEB 基于 [JavSP](https://github.com/Yuukiy/JavSP) 构建，将影片刮削、文件整理和媒体库浏览集中到一个 Web 界面。无论是整理单部影片，还是管理 NAS 上的收藏，都可以在浏览器中完成。

## 飞牛同步（fnos-nfo-bridge 集成）

**一键升级（飞牛个人自用默认）**：在现有 `javsp-web-fnos` 的 Compose `volumes:` 加一行 `- /var/run/docker.sock:/var/run/docker.sock` 并重启一次（可在飞牛 UI 编辑，无需命令行）；之后 JavSP 管理员在「系统设置 → 系统更新」点「一键升级到最新版」，由容器内直连 Docker socket 拉取最新 GHCR 镜像并由一次性助手重建当前容器。不再需要 Watchtower、override、install.sh 或环境变量；保留原挂载/设备/端口/网络，升级期间短暂重启、失败回滚、不做自动备份；步骤、安全边界与排查见[一键升级](docs/oneclick-update.md)。**以下为旧方案（非默认）**：[独立宿主管理服务安装与验收](docs/inapp-update.md)。**飞牛单机个人自用**可走个人版：在 fnOS 宿主 root 执行一次 `sh deploy/fnos-personal/install.sh`，自动识别现有唯一 JavSP 容器并启动仅局域网的独立 HTTPS 更新页（自签证书、一次性显示管理员密码），上传固定版本发布包后按「备份并更新」；复用 `fnos-upgrade` 切换、备份与回滚保护，业务容器不持有 Docker socket 或宿主权限。个人版媒体目录不整盘备份、需要自行停外部写入，且**当前仅为仓库实现与自动化测试，未在真实 NAS 实装或验证真实切换**；步骤、手工 `site.json`、备份范围、恢复/停用和安全边界见[安装手册个人版](docs/inapp-update.md)。企业/严格模式仍需管理员批准签名离线包、冻结/快照/恢复钩子和管理网 HTTPS 后从独立管理页更新。未安装时仍可离线演练：在本地打开 [演练页](examples/inapp-update/index.html)（保留同目录脚本），选择正常或故障场景，点「一键演练更新」。这不会操作 NAS。旧的在线检查、自动下载和源码覆盖已移除；[方案、验证与上线条件](docs/reports/295-inapp-update.md)。

**已有 fnOS 部署升级**：不要重新创建项目或覆盖本机清单。[升级和回滚指南](docs/upgrade-rollback.md) 说明如何在旧服务运行期间按摘要多源预拉、用可信 Release 包断网导入，以及在停写窗口维护验证后再放行。`scripts/fnos-upgrade` 在 Linux 宿主执行；切换需管理员配置本地快照和验收钩子。

可选浏览器备用请求：部署 FlareSolverr 配套容器后，在刮削预设的“网络”中启用、配置服务地址并测试连接。详见 [FlareSolverr 部署与使用](docs/flaresolverr.md)。

镜像内嵌了 [fnos-nfo-bridge](https://github.com/xiaotian89/fnos-nfo-bridge)（MIT）：刮削完成后把 NFO 元数据直接写进
飞牛影视（fnOS trim.media）数据库，补齐标题、简介、时长、演员、标签和演员头像。登录后从左侧栏
「**飞牛同步**」进入统一操作面板，可查看状态/结果、试运行、立即增量同步或明确的**全库同步**，并修改路径与自动化设置。

### 日常使用流程

1. **刮削工作区**：左侧选择容器内路径和预设；默认跳过已有 NFO 的影片。输入路径按账号在当前浏览器记忆，刷新恢复，提交后保留。同目录多部影片按各自 NFO 判断，避免一部已完成导致新片被跳过。
2. **同页任务与日志**：右侧统一查看手动、定时和下载联动任务；点击「日志」在页内检查进度和失败原因。失败或取消的影片可点「重新刮削…」，回填左侧表单核对后提交。提交后在任务列表高亮本次扫描，筛选或分页隐藏时临时置顶；点「日志」或「详细结果」展开，无需跳页。
3. **飞牛同步**：默认开启刮削成功后自动同步；连续完成的任务等待 30 秒合并执行，变更路径先持久化入队。手动「立即同步」默认增量，只处理新入库、资料/图片/字幕变更和上次失败条目；首次没有基线会自动全库一次并记录。**全库同步**保留用于重建，首次使用先检查路径并试运行，结果中的「预计更新」不会写库。飞牛影视需要先扫描到视频条目，本程序才会更新其资料。

飞牛同步的「状态与结果 / 同步设置 / 运行日志」分开显示；定时同步与刮削后同步可分别开关，定时范围可选增量（默认）或全库。同步记录注明模式、更新、跳过、失败与检查/无变化数量。

同步时还会巡检飞牛 400px 展示缩略图：解码比对源图、目标 WebP 与缓存展示图，只对确证旧图按现有版本化 URL 定向刷新；正常压缩不写、无变化零写，失败最多重试 3 次，同片并发只刷新一次。巡检识别飞牛真实缓存命名 `<basename>.webp.400.0.-1`（如 `poster-<guid>.webp.400.0.-1`、`poster-<guid>-v1.webp.400.0.-1`），只把当前版本 rel 的 400px 缓存当作判定依据；旧固定名或旧版本缓存仅记为历史残留，不触发刷新，也不在换版后重复升版。刷新结果区分「地址已更换（address_changed）」与「新展示图已验证（display_verified）」：未读取到新版本 400px 缓存前只显示待生成/未验证，不报成功。检测需要容器可读缩略图缓存，推荐只读挂载 `/vol2/trim.media/cache/img -> /trim/cache:ro`（或设置 `JAVSP_FNOS_TRIM_CACHE_DIR`）；未挂载时界面明确显示「当前环境无法检测旧缩略图」并提示配置，不会显示刷新成功。详见 [170 缩略图巡检整合报告](docs/superpowers/reports/2026-12-15-170/README.md)。
工作区下方显示飞牛联动状态，可直接进入同步结果或设置；刮削模块上方提供「自动化规则 / 刮削预设 / 资料来源」二级导航。原 `#tasks`、`#dashboard` 地址统一进入 `#scrape`。
「刮削预设 → 图片与字幕」可控制 AVMOO 图片回退。所选来源缺失封面、剧照或下载失败时，按番号查找补图并保留已有有效图片。[回退顺序与 SakuraMedia 来源说明](docs/reports/sakuramedia-artwork-fallback.md)
定时刮削和下载完成联动也只处理未刮削影片；手动选择的文件全部已有 NFO 时显示正常跳过，不误报失败。
同步设置未保存时禁用试运行与正式同步，轮询保留编辑内容。旧 `/fnos-bridge` 收藏地址自动跳到统一面板。

### 本地构建 Go 生产镜像（仅隔离验证）

在仓库根目录用 Docker Buildx 构建，加载到本地，不启动或替换现有服务：

```sh
docker buildx build --platform linux/amd64 -f Dockerfile.go -t javsp-web-fnos:workbench --load .
```

试运行请用独立端口、临时目录和合成数据，不挂载现有媒体或飞牛库。`docker-compose.build.yml` 指向旧 Python `Dockerfile`，不用于 Go 生产构建。`docker-compose.fnos.yml` 仅作新装参考，详见[飞牛同步](docs/飞牛同步.md)。

升级保留原 Compose 和环境文件，先用 [scripts/fnos-upgrade](scripts/fnos-upgrade) 准备可信镜像，再停写、备份并验证恢复点；按[升级和回滚指南](docs/upgrade-rollback.md)切换。

## 功能介绍

### 🎬 影片刮削与文件整理

- 自动识别番号，从多个资料源补全片名、女优、发行日期和简介，下载封面、剧照并生成 NFO。
- 在「刮削预设 → 影片简介」按需启用 DMM/FANZA 日文简介抓取，并按预设的翻译引擎梯队（默认 Google → MyMemory）只翻译简介；标题始终由正常刮削获取，不被文案入口覆盖。手动与定时任务统一按预设执行，失败只记录原因并继续，译文和日文原文写入 NFO。NFO 已有但缺简介时，智能刮削会按预设补抓简介而不是跳过；预设关闭、智能跳过和抓取失败会在扫描判断与任务详情分别说明。人工改过的标题或简介按字段保留，重刮、重启和旧任务都不丢；originaltitle/originalplot 仍由刮削写入日文原文。
- 支持单部与批量整理、多 P 影片归档，可自定义目录和命名规则，让媒体库保持统一。

### 🖼️ 概览与影片详情

- 以封面墙展示收藏，按女优、片商、媒体库或年份浏览，支持搜索、排序与批量管理。
- 整合 Gfriends 女优资料，方便查看已有收藏、浏览更多女优。
- 在详情页查看和编辑影片资料、封面与剧照。支持明亮／黑暗主题，隐私模式可模糊封面与剧照。
- 详情页可按番号只抓取 DMM/FANZA 日文简介，按预设翻译梯队或默认 Google → MyMemory 可选中译，先预览、确认后才保存；标题保持正常刮削值，已有手工简介不会被自动覆盖。
- 内置合集影片判定：按上游 `sakuramedia_judge_collecttion_movie` 0.2.9 的时长/番号前缀规则自动标记，影片库可筛选，详情可查看命中原因并人工标记或恢复自动；管理员可在「系统设置 → 合集判定」调整时长阈值、番号前缀和标签。人工判定优先，重算、重新索引、重启和重刮都不覆盖。[规则与实现](docs/reports/collection-judge-20261206.md)
- 在 `/next#/image-search` 上传、拖入或粘贴 JPEG、PNG、WebP，查找相同或近似的本地封面、剧照并打开影片详情。[索引范围、API 与 NAS 预算](docs/image-search.md)

### ✨ AI 助手与翻译

- 接入自己的模型服务，辅助查找影片资料、刮削信息，翻译标题与简介。
- 翻译失败时保留原标题和简介，继续刮削，并在任务日志中记录提示。
- Web 刮削任务并行下载字幕和图片、翻译资料，收尾时写入正式 NFO。影片发布后使用最终视频文件名保存字幕并登记到飞牛影视。
- 刮削和手动补图按文件内容和缩略图特征去重，可识别部分重新压缩或转换格式的副本。已有重复剧照在详情和计数中合并，保留磁盘原件。
- 翻译预设可增删、排序引擎梯队，按顺序在超时、报错、空或无效译文时降级；默认 Google → MyMemory，均可免密钥使用，长文本按 MyMemory API 的 500 字节限制分段。旧预设保留原来明确选择的引擎与开关。
- 通过对话查询任务、分析失败原因，处理媒体库整理中的问题。

### ⚙️ 自动化与任务管理

- 联动 qBittorrent，下载完成后自动刮削；也可定时扫描目录，持续整理新影片。
- 为不同整理需求保存预设，常用规则无需重复设置。
- 随时查看任务进度和日志，重试失败图片，追踪每次整理的结果。

## 快速开始

### Docker

将 `/your/videos` 替换为你的影片目录，执行：

```sh
docker run -d --name javsp-web --restart unless-stopped -p 8090:8090 -v "./data:/app/data" -v "/your/videos:/video" apecme/javsp-web:latest
```

打开 `http://服务器地址:8090`。配置与任务保存在 `./data`，程序内的影片路径使用 `/video`。

预览图与本地剧照的 FFmpeg 抽帧默认 `JAVSP_FFMPEG_HWACCEL=auto`：首次抽帧时探测 `ffmpeg -hwaccels`、设备节点和 `-init_hw_device`，只有探测成功才启用硬件解码，否则保持软件解码；硬解失败会自动重试一次软解，不会产生坏图或中断刮削。管理员也可在「系统设置 → FFmpeg 视频处理」中查看检测到的后端/设备、保存 `none`/`auto`/指定后端，并用「重新探测并验证硬解」按钮做一次真实首帧解码验证；保存后下一次预览/抽帧生效，无需重启。验证失败只报告，不再把已保存策略切回关闭。启动时优先读取持久数据根的 `ffmpeg-settings.json`，其次是合法环境变量，默认 auto；旧 none 需手动改选并保存。Docker 需要透传设备且镜像内驱动可用：VAAPI/QSV 挂载 `/dev/dri`（`--device /dev/dri`），NVIDIA 使用 `--gpus all`；镜像已内置 Intel iHD VAAPI 驱动（`intel-media-va-driver`，Gen8 及以上），透传设备即可直接硬解，未透传时自动回退软件解码。

需要 HTTPS 时，推荐由 Nginx/Caddy 等反向代理终止 TLS，并只信任指定代理来源；也可设置 `JAVSP_WEB_TLS_PORT` 让同一进程同时监听 HTTP 与 HTTPS，或只挂载证书走单端口直连 TLS。登录 Cookie、`X-Forwarded-Proto`/`For`、WebSocket 与端口配置见 [HTTPS 入口配置](docs/https.md)。

### Windows

从 **[Releases 下载 JavSP-Web.exe](https://github.com/APecme/JavSP-Web/releases/latest/download/JavSP-Web.exe)**，放入独立文件夹后双击运行，浏览器访问 `http://127.0.0.1:8090`。升级时替换 EXE，并保留旁边的 `data` 文件夹。

首次登录账号与密码均为 `admin`，登录后请在“系统设置 → 用户管理”中修改密码。更多配置请查看 **[完整使用文档](https://apecme.github.io/JavSP-Web/docs.html)**。

同一服务的 `/` 与 `/next` 都进入 React 新版，使用现有账号浏览影片库、发现、排行榜、订阅和整理刮削工作台；经典前端已退役，`/classic`、旧 hash 与旧书签会跳转到对应新版页面。源码运行或用 PyInstaller 打包前，使用 Node 22.12+ 执行 `npm --prefix frontend ci` 和 `npm --prefix frontend run build`。Docker 会在构建阶段生成前端资源。[预览方法和截图](docs/reports/javsp-next-react.md)。

Linux 版可按需接入 SakuraMedia Host API 18 插件，为刮削、排行榜和演员订阅补充来源。安装步骤、权限与逐插件支持清单见 [SakuraMedia 插件兼容层](docs/sakuramedia-plugins.md)。

### 转换与修复中心（无损 ctts 修复，默认关闭）

播放兼容性页与影片详情可对“缺 ctts + B 帧”的高风险视频发起**无损显示时间戳重建**：只重建容器时间戳（Annex B 裸流 → mkvmerge v104.0 按 AVC 图片顺序重建 → 以原音频回封 MP4），不重新编码视频、不改动音频载荷，也不自动转码或重新下载。实施说明、验收结果与未验证项见 [docs/reports/324-ctts-repair-impl.md](docs/reports/324-ctts-repair-impl.md)。

**默认关闭，由管理员在「转换与修复」中心 UI 开启（无需修改 compose/环境变量）**：

- 升级镜像后无需改动部署参数：功能开关由管理员在 UI 控制，默认策略 `policy.enabled=false`（不会自动开始修复）。管理员登录后，在左侧导航「转换与修复」打开**修复队列总开关**，再回到「播放兼容性」或影片详情选择高风险视频「无损修复」。普通用户没有入口、直访被拒、不能修改开关且不会请求任务数据。容器内自带经官方签名/哈希校验构建的 `mkvmerge v104.0`，运行时不联网下载。
- 修复根目录自动从服务端可信来源推导（`JAVSP_FNOS_MEDIA_DIRS` / 飞牛媒体目录配置 / 存在且可写的 `/video` 挂载 / 已索引本地视频的共同目录），Web 请求不能指定或修改根目录；无法推导、不可写或平台不支持时 UI 会显示准确原因（`ROOT_UNAVAILABLE` / `PLATFORM_UNSUPPORTED`）而不是假装可用。若当前部署的媒体路径与 `/video` 不一致，可在 compose 保持现有媒体卷挂载/`JAVSP_FNOS_MEDIA_DIRS` 即可自动匹配。
- 可选部署覆盖（通常不需要）：`JAVSP_REPAIR_ENABLED=0` 是部署端强制 kill switch（显式设置时 UI 显示 `DEPLOYMENT_DISABLED`，管理员无法在 UI 绕过，需移除该变量）；`JAVSP_REPAIR_ENABLED=1` 显式允许部署端（仍不会自动开启队列，仍需管理员 UI 打开）；`JAVSP_REPAIR_ROOT=/绝对路径` 可显式指定可信可写媒体根目录（必须绝对路径，不接受 Web 输入）。
- 每次提交需在确认框逐项勾选停播确认与备份策略确认；默认自动删除模式还须勾选“了解复验通过后将永久移除本次原片备份”。预检会展示可修复/跳过原因、精确帧率分组与磁盘峰值；空间不足会拒绝或暂停批次。
- 默认策略（326）：**全天低优先级**（nice 19 + ionice idle，可选委派 cgroup v2 低权重与 PSI 自适应让步）、单并发、单解码线程；不固定 CPU/I/O 上限；可选低峰窗口与软上限默认关闭；无损重建不需要硬解，全片验证解码可优先用 VAAPI（失败自动回退 CPU，验证阈值不变）。管理员可在策略面板调整；实际生效/降级状态在 `resources` 与界面显示，不假装生效。
- 全流程：预检 → 抽流 → 重建 → 回封 → 替换前全片验证（两次全片解码/载荷/音频/音画同步）→ 同卷独立备份 → 原子替换 → 正式路径复验（第三次全片解码 + 缓存刷新 + 回读）→ 按 325 策略决定清理或保留。**任何验证失败/不确定/删除失败都保留备份**；回滚与手动清理/恢复走同一串行队列并二次确认。
- 备份位于媒体父目录 `.javsp-repair/<任务ID>/original.bak`（目录 0700、文件 0600，不在媒体库接口中暴露）。请让飞牛/整理器忽略 `.javsp-repair`；目录清理只按任务白名单与目录 fd，不对用户路径递归删除。成功后飞牛可能需要刷新该片或重开播放；删除备份后 JavSP 内无法恢复，重要媒体请另做独立备份。

**运维与恢复**：修复任务与提交意图保存在 `<数据目录>/video-repair.sqlite3`（0600，WAL，`synchronous=FULL`，独立实例锁；损坏时停止写入并要求人工恢复，不会像兼容性缓存一样自动重建）。进程重启先做对账再允许领取：未到替换意图且原片未变 → `interrupted` 可重试；替换后正式复验未完成 → 保留备份并标 `needs_attention`；删除意图中断且备份仍在 → 冻结为 `success_retained`；仅当删除意图、完整通过证据与成品摘要均匹配时才补记 `deleted_reconciled`；其它缺失/第三摘要/备份不符一律人工处理。回滚副本、备份清理与恢复都必须通过身份/摘要/备份可验证检查。不要手工删除 `.javsp-repair` 中仍在 `ready`/`cleanup_failed`/`cleanup_unknown` 的备份。

## 反馈与贡献

### 本体维护与中断恢复

本仓库 Docker 与 Web 的运行依赖以根目录 `requirements.txt` 为准；`vendor/JavSP/pyproject.toml` 和 `poetry.lock` 保留上游本体独立开发信息。修改镜像运行依赖时请更新根依赖文件并验证，不要只改 vendor 中的声明。本轮修复没有升级依赖版本。

JavSP 整理时将新图片、NFO 和跨盘视频副本先放到输出目录的 `.javsp-txn-*`，发布完成后才清理源视频；失败会尽力恢复已有文件。目标文件系统需要支持硬链接才能独占发布，不支持时会安全失败并保留源文件。不要手动把事务目录当作媒体扫描或同步。

若断电或强制停止后提示遗留锁/恢复日志，先停止所有可能写入这个输出目录的任务和程序。使用安装相同版本代码的 Python 环境，在 `vendor/JavSP` 下查看：

```sh
python -m javsp.transaction_recovery inspect "/video/具体影片目录"
```

核对目录与日志、确认工作进程已停止后，可以执行：

```sh
python -m javsp.transaction_recovery recover "/video/具体影片目录" --confirm-stopped
```

未提交的事务恢复旧文件；已提交事务验证输出后完成源文件清理。检测到外部改动或备份缺失会保留证据并报告失败，恢复可在问题解决后重试。不要只删除锁文件或 `.javsp-txn-*`；其中可能包含唯一的旧版本备份。Docker 部署应先停止应用容器，再用同版本镜像、相同媒体挂载启动独立维护容器执行该命令，避免与运行中的应用同时写目录。

欢迎通过 [Issues](https://github.com/APecme/JavSP-Web/issues) 反馈问题或建议，也欢迎提交 Pull Request。反馈时请附上版本、部署方式、复现步骤和脱敏日志。

## 致谢与许可

感谢 [Yuukiy / JavSP](https://github.com/Yuukiy/JavSP) 提供刮削核心，以及 [Gfriends](https://github.com/gfriends/gfriends) 项目提供的女优资料与头像资源。

项目包含 JavSP 核心，遵循 [GPL-3.0](./vendor/JavSP/LICENSE) 与 [Anti 996 License](https://github.com/996icu/996.ICU/blob/master/LICENSE_CN) 的相关条款。
