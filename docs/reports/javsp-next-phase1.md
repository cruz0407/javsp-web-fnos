# JavSP WEB `/next` 第一阶段交付

冻结实施起点 `18067ab0700a662c260776bbb62308482d36888c`，实施前本地 HEAD 与远端 `main` 一致。

## 盘点与接口冻结

旧页面由 `javsp_web/web/index.html`、`login.html`、`partials/fnos-bridge.html` 和 `/assets/` 下的原生 JS/CSS 组成。新版使用同进程内的独立静态资源和现有主题变量。Dockerfile 和 PyInstaller 已打包整个 `javsp_web/web` 目录。

| 旧功能 / 入口 | 新入口 | 现有接口 / 行为 | 第一阶段 |
| --- | --- | --- | --- |
| `/`、`/login`、用户会话 | `/next` 内登录 | `POST /api/auth/login`、`GET /api/auth/me`、`POST /api/auth/logout` | 共用会话，`/` 继续提供旧控制台 |
| `/#overview` 媒体库 | `/next#library` | `GET /api/tasks?view=overview`、`GET /api/tasks/overview-groups` | 海报墙、搜索、排序、演员/厂商/年份分组、分页 |
| 媒体库详情与资料编辑 | `/next#film/<id>` | `GET /api/tasks/{id}` 及 `/cover/{index}`、`/fanart/{index}`、`/playback`、`POST …/images/retry` | 查看资料和图片、准备重刮；封面替换、资料编辑仍走旧控制台 |
| `/#scrape` 工作区与任务 | `/next#organize` | `GET /api/runtime`、`GET /api/presets`、`POST /api/scrape-status`、`POST /api/tasks`、`GET /api/tasks?view=manual`、`GET /api/tasks/{id}` | 浏览或填写源路径、核对预设和原资料、确认扫描、查看逐张图片进度和失败原因 |
| 系统路径浏览 | 整理页 | `GET /api/path/browse`（Docker）或 `POST /api/path/select`（本机窗口） | 共用原部署判断与浏览方式 |
| `/#presets`、`/#crawler-config`、`/#settings` | 新版内链接至旧控制台 | `/api/presets`、`/api/config`、`/api/crawler-config`、`/api/media-servers`、`/api/users` | 预设编辑、爬虫、媒体服务、账号、维护留在旧版 |
| `/fnos-bridge` → `/#fnos-bridge` | 整理和详情 | `GET /api/fnos-bridge/status`、`POST /api/fnos-bridge/run` | 读取全局同步结果，打开旧版同步台操作；接口没有单片同步状态 |
| `/#downloads`、`/#auto-scrape`、`/#ai-scrape` | 旧控制台 | `/api/downloads`、`/api/downloaders`、`/api/downloads/settings`、`/api/path-mappings`、`/api/auto-scrape-schedules`、AI router | 入口及权限维持原状 |
| Chromium 扩展、批量脚本 | 旧回填/任务入口 | 扩展 `/api/extension/owned`、`/api/extension/drafts`、`/#scrape?draft=…` | 原草稿、会话和浏览器权限不变 |
| 无发现、榜单、订阅或图搜页面 | `/next#discover`、`#rankings`、`#subscriptions`、`#image-search` | 无对应服务端 API | 显示未接通，区分单片/演员及待入库/已入库；不提供虚构结果 |

- 鉴权使用 HttpOnly、SameSite=Lax 的 `javsp_web_session` cookie，有效期 12 小时，TLS 时为 Secure。会话失效返回 401，管理员限制返回 403。FastAPI 业务错误为 `{detail: string}`，请求校验失败为 422 和 `{detail: [{loc, msg, …}]}`。`scrape-status` 也可能返回 200 和非空 `error`。
- 媒体库返回 `items,total,limit,offset,metrics,warnings`，默认 24 条，`limit` 最大 500，越界偏移由后端夹到最后一页。`query` 搜索路径、标题及可用元数据。`sort=added_at|updated_at|publish_date`（`created_at` 兼容别名，等同 `added_at`）、`direction=asc|desc`。`group_by` 每次仅能取一个分组，演员、厂商、年份、库支持服务端筛选。旧任务的元数据不保证有 `tags`，不存在独立标签过滤 API。
- 详情由 `id`,`progress.metadata`,`progress.output`,`cover_count`,`fanart_count`,`file_organizer`,`image_retry_available` 等字段构成，媒体服务器记录用相同路由。NFO 来自索引可用性或任务报告的生成文件。播放只读取绑定媒体服务返回的外部链接，API 未匹配时返回 404。没有服务端打开本地文件夹 API，已报告路径可供复制。
- 整理检查返回 `items[].{path,name,state,reason,nfo,identity,availability}` 和 `counts`。预设响应的 `form_values.summarizer.path` 提供命名配置，最终目录依赖抓到的元数据和实际冲突策略。`POST /api/tasks` 返回 202，带 `tasks,count,scan,reused,stopping`。后台扫描可产生子任务。图片进度包含 `cover_status,fanart_done,fanart_total,fanart_results,errors`，同步接口只有全局结果。

## 实施检查点

1. 用真实后端和隔离 SQLite 编写浏览器验收，先验证 `/next` 未注册时的失败。
2. 添加独立入口。复用登录会话并实现六个导航入口、响应式折叠和共享状态。
3. 接入媒体库、影片详情和整理检查/确认。对无对应接口的页面展示边界，复用旧版入口承接管理能力。
4. 在 Chromium 走完两个视口、参数、错误/重试及扫描提交流程，生成截图。运行相关 Node/Python 用例，通过后提交及快进推送。

## 可点击本地预览

在仓库根目录使用 Python 3.12 执行：

```sh
python -m pip install -r requirements.txt
python scripts/next_preview.py --port 8098
```

打开 [新版 `/next`](http://127.0.0.1:8098/next) 或 [经典版 `/`](http://127.0.0.1:8098/)。预览账号 `preview`，密码 `javsp-local-preview`。Uvicorn 仅绑定回环地址，数据目录使用独立临时 SQLite，飞牛自动同步和更新检查已关闭。样本库有 14 部虚构影片和程序生成的几何海报，影片文件只用于本地整理检查。控制台打印 `Fixture root`，将其下的 `incoming` 路径填入整理页可复现 NFO 番号冲突。使用 `--empty` 启动空库。

## Chromium 截图

| 页面 | 桌面 1440×900 | 窄屏 390×844 |
| --- | --- | --- |
| 影片库 | [海报墙](../previews/next/desktop-library.png) | [海报墙](../previews/next/mobile-library.png) |
| 筛选 | [年份筛选](../previews/next/desktop-filter.png) | [年份筛选](../previews/next/mobile-filter.png) |
| 详情 | [元数据与剧照](../previews/next/desktop-detail.png) | [元数据](../previews/next/mobile-detail.png) · [剧照](../previews/next/mobile-gallery.png) |
| 整理 | [预设与 NFO 冲突](../previews/next/desktop-organize.png) · [扫描](../previews/next/desktop-scan.png) | [预设与 NFO 冲突](../previews/next/mobile-organize.png) |
| 任务 | [逐张图片状态](../previews/next/desktop-task.png) | [逐张图片状态](../previews/next/mobile-task.png) |
| 发现 | [桌面](../previews/next/desktop-discover.png) | [窄屏](../previews/next/mobile-discover.png) |
| 排行榜 | [桌面](../previews/next/desktop-rankings.png) | [窄屏](../previews/next/mobile-rankings.png) |
| 订阅 | [桌面](../previews/next/desktop-subscriptions.png) | [窄屏](../previews/next/mobile-subscriptions.png) |
| 图搜 | [桌面](../previews/next/desktop-image-search.png) | [窄屏](../previews/next/mobile-image-search.png) |
| 空库与失败 | [空库](../previews/next/desktop-empty.png) · [失败](../previews/next/desktop-error.png) | [空库](../previews/next/mobile-empty.png) · [失败](../previews/next/mobile-error.png) |

脚本同时启动有样本和空库两个真实服务。失败截图由 Chromium 中断一次影片库请求触发，随后点击重试读取真实数据。用以下命令重生成截图（Bash，Windows 可在 Git Bash 中运行）：

```sh
npm install --prefix data/next-preview-tools playwright
data/next-preview-tools/node_modules/.bin/playwright install chromium
PYTHON="$(python -c 'import sys;sys.stdout.write(sys.executable)')" \
  PLAYWRIGHT_MODULE=../data/next-preview-tools/node_modules/playwright \
  NEXT_FIXTURE_PARENT="${PUBLIC:-/tmp}" NEXT_SCREENSHOTS=docs/previews/next \
  node tests/next_preview_browser.cjs
```

## 验证

- `node --test tests/test_web_client.cjs tests/test_workflow_tools.cjs tests/test_theme_client.cjs` 通过 14 项。新版 `.mjs` 全部通过 `node --check`。
- `node tests/next_preview_browser.cjs` 通过两个视口。验证登录、导航、分页、排序、年份筛选、搜索、详情、剧照键盘关闭、空库、加载失败后重试、路径冲突和扫描确认。扫描使用带 NFO 的合成影片，后台跳过已完成项。
- `python -m unittest discover -s tests -p '<文件名>'` 分别运行 `test_auth_sessions.py`、`test_scrape_status_api.py`、`test_task_scans.py`、`test_cover_progress.py`、`test_daily_workflow.py`、`test_media.py`，共 78 项通过。
- `test_library_catalog.py` 共 23 项，22 项通过。`test_artwork_add_replace_remove_updates_counts_and_keeps_backups` 在本地 Windows 环境报图片替换后计数 `0 != 1`。用冻结提交的服务器模块和同一测试单独重跑，复现相同失败。

## 接口限制

一级分组包括演员、发行年份、厂商和媒体库。标签只在响应含标签时显示。整理页展示预设目录模板和覆盖策略，最终路径及实际文件由任务记录确认。媒体服务器直达依赖既有绑定和唯一匹配。同步工作台负责全库操作，详情页显示全库状态。发现、排行榜、订阅、图搜均标记为未接通。
