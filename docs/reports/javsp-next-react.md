# `/next` React 视觉交付

## 调查与设计

SakuraMedia 客户端 `v0.16.4`（2026-12-01），标签和调查时的 `main` 同为 `f0de97e6aaac8e0eec712845084b6fcd4ab1308b`。该标签包含 Windows、macOS、Linux、Android、iOS 安装包。README 说明客户端和服务端分别部署，发布工作流固定 Flutter 3.47.2。客户端、后端、插件市场均采用 PolyForm Noncommercial 1.0.0。独立实现使用公开画面作为视觉观察来源。仓库内的对照页仅以外链展示上游画面。[发布页](https://github.com/tinypinglite/sakuramedia/releases/tag/v0.16.4) · [客户端许可](https://github.com/tinypinglite/sakuramedia/blob/v0.16.4/LICENSE) · [后端许可](https://github.com/tinypinglite/sakuramediabe/blob/main/LICENSE) · [插件市场许可](https://github.com/tinypinglite/sakuramedia-plugin-market/blob/main/LICENSE)

服务端参考仓库 `sakuramediabe` 发布 `v0.16.5`，标签 `c167a45ce589ced3a7161533d5305c6a34d069c6`，调查时 `main` 为 `fa09aebd293add6e75f014c9935fd8d8970894dc`。公开 SDK 的 Host API 18 将 `discovery.ranking_source` 与实际榜单同步、存储及宿主对外接口分开。JavSP 前端直接消费 [JavSP 发现和订阅契约](../discovery-subscriptions-api.md)，以来源、周期、抓取时间和错误状态表达这一边界。[服务端发行版](https://github.com/tinypinglite/sakuramediabe/releases/tag/v0.16.5) · [榜单插件契约](https://github.com/tinypinglite/sakuramediabe/tree/v0.16.5/plugin-sdk/examples/example_ranking_source)

公开桌面图是 1440×900，约 220 px 深色固定侧栏，内容内边距约 24 px。发现页由横向海报行组成，卡片约 166×236 px，番号和标题放在图片渐变遮罩上。详情在通栏封面背景下部放主操作和元数据，剧照横向排列。390×844 的窄屏图有固定底部导航和紧凑可横滑的海报行。截图界面自报 `0.11.1`，图像文件以 `v0.16.4` 提交固定引用。代码文档记录深浅主题和四种品牌色、Windows 使用微软雅黑、统一字号阶梯（正文 14），以及短时 hover、显隐、抽屉动效。移动列表的筛选与排序由底部抽屉承载，桌面使用弹层。[截图索引](https://github.com/tinypinglite/sakuramedia/blob/v0.16.4/README.zh-CN.md) · [导航规范](https://github.com/tinypinglite/sakuramedia/blob/v0.16.4/docs/widgets/navigation.md) · [主题源码目录](https://github.com/tinypinglite/sakuramedia/tree/v0.16.4/lib/theme)

| 路线 | 集成与开销 |
| --- | --- |
| Flutter Web 直接移植 | 未发布 Web 版本。项目依赖 `window_manager`、`media_kit` 原生分发、`flutter_secure_storage`、内嵌 WebView 和文件选择器，需要核对或替换浏览器不可用能力。需重接客户端现有路由和 API 到 JavSP 同源 cookie，并维护 Flutter SDK、浏览器渲染器和插件分支。浏览器冷启动还会下载引擎及编译后的程序。本次未构建，因此不报告它的体积和耗时。非商业许可与当前独立实现约束也限制直接复用。 |
| React + TypeScript + Vite | DOM、CSS 和浏览器同源 `fetch` 可直接使用现有 FastAPI。客户端路由在片段中，刷新无须服务器重写。模块分开维护，浏览器下载应用 JS/CSS 和按需页面块，最终 Docker 镜像仅运行 Python。 |

选择 React。用 `HashRouter` 兼容历史 `/next#film/<id>` 和 `/next#task/<id>`，新链接使用 `/next#/…`。同源 API client 区分未登录和权限不足，TanStack Query 统一缓存、取消过时读取和任务轮询。布局、海报卡、状态、对话框复用，主题由自建 CSS 变量定义。响应式布局使用桌面侧栏、窄屏底部导航和筛选抽屉。

## 实施检查点

1. 在现有隔离工作区复用真实服务的 Playwright 用例，增加深链刷新、退出、移动筛选和失败任务边界。
2. Vite 构建发布到 `/assets/next/`，沿用 `next.html` 和 FastAPI 静态路径。先接通登录、导航和馆藏筛选，再接详情、整理和任务。
3. 使用真实发现、排行榜、订阅接口，区分请求失败、过期缓存与空列表。图搜显示未接通。
4. Docker 用 Node 构建，PyInstaller 使用提前构建的静态文件。容器冒烟验证旧首页、新入口、深链、静态资源及同源会话。
5. 用合成影片、隔离 SQLite 和真实后端运行两个视口。提交实拍 PNG 和外链并排对照，记录参考缺口。

## 本地预览

```sh
python -m pip install -r requirements.txt
npm --prefix frontend ci
npm --prefix frontend run build
python scripts/next_preview.py --port 8098
```

打开 `http://127.0.0.1:8098/next`，用 `preview` / `javsp-local-preview` 登录。测试通过真实 FastAPI 和隔离 SQLite 读取合成影片，外部元数据的 HTTP 边界使用本地样本，飞牛同步与更新检查关闭。Playwright 启动的空库实例用于验证空状态。

## 双视口同屏对照

在浏览器打开 [同屏对照 HTML](../previews/next-react/index.html)，左侧为固定提交的上游公开 PNG 外链，右侧为本地 Chromium 实拍 PNG。桌面 1440×900，窄屏 390×844。参考画面缺失时，左侧明确显示缺口并链接相关上游文档。上游的独立影片列表、筛选、NFO 整理、榜单、订阅以及空库和失败状态缺少相应公开图。影片墙和榜单采用上游发现海报作为相邻参考。原生窗口按钮、液态玻璃主题和媒体流播放的效果与浏览器不同。

```sh
npm --prefix frontend exec -- playwright install chromium
PYTHON="$(python -c 'import sys;sys.stdout.write(sys.executable)')" PYTHONUTF8=1 \
  NEXT_SCREENSHOTS=docs/previews/next-react npm --prefix frontend run test:browser
```

Windows 如果 `%TEMP%` 的文件系统不支持硬链接，可设 `NEXT_FIXTURE_PARENT=C:/Users/Public`。Docker 工作流使用同一组浏览器验收实测容器内 `/next`，通过后发布镜像。

## 验证记录

| 命令 | 本地结果 |
| --- | --- |
| `npm --prefix frontend run typecheck`、`npm --prefix frontend test`、`npm --prefix frontend run build` | 通过，Node 单元测试 3 项。Vite 入口 JS gzip 101.10 kB，CSS gzip 4.30 kB，各页面块单独加载。 |
| `npm --prefix frontend run test:browser` | 桌面与窄屏通过。覆盖原有及新深链、刷新、HttpOnly 登录与退出、会话失效、筛选、排序、图片展示、路径检查、NFO 冲突、扫描确认、逐张进度、发现、榜单周期及失败、旧缓存重试、单片和同名演员订阅，以及空库和重试。 |
| `node --test tests/test_web_client.cjs tests/test_workflow_tools.cjs tests/test_theme_client.cjs tests/test_library_playback.cjs` | 15 项通过。 |
| `python -m pytest -q tests/test_auth_sessions.py tests/test_scrape_status_api.py tests/test_task_scans.py tests/test_cover_progress.py tests/test_daily_workflow.py tests/test_media.py tests/test_library_catalog.py tests/test_discovery_subscriptions.py` | 108 项通过，12 项子测试通过。`test_artwork_add_replace_remove_updates_counts_and_keeps_backups` 仍复现第一阶段所记录的 Windows 失败，替换图片后的计数为 0，预期为 1。 |
| `docker build -t javsp-next-check .` | 本机无 Docker CLI。GitHub Actions 使用 Docker 构建并运行容器浏览器验收。 |

首次 [Docker 运行](https://github.com/cruz0407/javsp-web-fnos/actions/runs/46935121022) 完成构建，运行镜像检查发现 Debian noVNC 包会安装 Node。镜像现从该包提取浏览器客户端静态文件及许可，由原 FastAPI WebSocket 和 x11vnc 提供连接。容器冒烟检查同时覆盖 noVNC 页面及脚本。
