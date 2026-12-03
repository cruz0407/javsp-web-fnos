# `/next` 飞牛同步与刮削迁移对照

旧版入口 `/#fnos-bridge`（`/fnos-bridge` 重定向）和 `/#scrape` 继续可用。表内 API 对管理员与操作员开放，影视数据库工具和标为管理员的经典入口除外。未登录 API 返回 401。

| 旧版行为 | `/next` 入口 | 现有 API 与结果 |
| --- | --- | --- |
| 飞牛同步状态、最近执行、待合并、下次调度与时区 | `#/fnos-bridge` 概览 | `GET /api/fnos-bridge/status`。分开显示运行中、等待合并、空闲以及上次失败。 |
| 媒体目录、数据库、图片目录预检与容器→NAS 路径映射 | 同步概览的路径检查 | `GET /api/fnos-bridge/status` 的 `preflight` 和 `settings.path_map`。未找到的路径明确标注，预检仅报告存在性。 |
| 试运行与正式同步 | 同步页顶部 | `POST /api/fnos-bridge/run`，`dry_run: true/false`。正式操作经确认，运行期间防重复提交，409 显示已有同步。试运行保留执行记录，不写媒体库。 |
| 同步设置、字幕、覆盖、备份、图片下载及代理 | `#/fnos-bridge?tab=settings` | 从 `GET /api/fnos-bridge/status` 读取已保存设置，使用 `PUT /api/fnos-bridge/config`（`{settings}`）写入。保存失败保留草稿和服务端原因。 |
| 刮削后 30 秒合并、cron 定时及快捷时间 | 同步设置与概览 | 同步配置的 `auto_sync_after_scrape`、`enabled`、`cron`，状态提供下次运行时间。cron 按 `Asia/Shanghai` 执行。 |
| 同步历史、失败/跳过筛选、导出 | 同步概览的执行记录 | `GET /api/fnos-bridge/history` 和状态的 `last_run`。空历史、运行失败和无匹配分别显示，导出当前记录 JSON。 |
| 运行日志 | `#/fnos-bridge?tab=logs` | `GET /api/fnos-bridge/logs?limit=200`。加载、错误重试、空日志、滚动位置和尾部跟随。 |
| 影视数据库浏览、编辑、删除 | 同步页的管理员经典版入口 | 经典版使用 `/api/fnos-bridge/database/{tables,rows,record,delete-preview}`，编辑为 `PATCH record`、删除为 `DELETE record`，两者仍由后台要求管理员权限。 |
| 输入目录、单文件或指定文件清单 | `#/scrape` 复用整理表单和路径选择器 | `GET /api/runtime`、`GET /api/path/browse`（容器）或 `POST /api/path/select`（服务端本机）。批量范围可用表单的绝对路径清单。 |
| 刮削预设、检查 NFO 和增量范围 | 刮削表单的预设和「检查路径」 | `GET /api/presets`、`POST /api/scrape-status`（`path`、`preset_id`、可选 `input_files`）。逐项显示处理原因，空范围禁提交，失败可重试。预设编辑使用经典版。 |
| 新建、增量补齐或重新刮削 | 刮削表单的现有确认框 | `POST /api/tasks`（`input_directory`、`preset_id`、`skip_scraped`、可选 `input_files`）。沿用服务端查重和扫描；成功打开现有任务页。 |
| 手动、定时、下载联动任务列表 | `#/scrape` 的任务与进度 | `GET /api/tasks?view=all`，状态筛选、分页和刷新。来源与失败原因显示在行内。 |
| 逐张封面/剧照进度、失败原因、任务日志、图片补试 | 现有 `#/task/:id` | `GET /api/tasks/:id` 和 `POST /api/tasks/:id/images/retry`。复用任务详情、自动刷新与失败后的路径复查。 |
| 人工资料保留 | 刮削表单说明 + 任务详情 + 现有重试入口 | 增量使用 `skip_scraped: true` 保留有效 NFO；关闭后可能改写资料。详情读取 `metadata_override` / `backfill`。经典版人工编辑继续使用 `PATCH /api/tasks/:id/metadata`。 |
| 旧版批量重试、清理、取消，自动化规则和资料来源 | 刮削页的经典版入口 | 经典版继续提供 `POST /api/tasks/{retry-batch,completed/clear,failed/clear,:id/cancel}`。自动化与资料来源的经典入口仅对管理员展示。 |

## 整合步骤

1. 在认证后的 React 路由内懒加载 `pages/FnosBridge.tsx` 和 `pages/Scrape.tsx` 的默认导出，添加 `fnos-bridge` 与 `scrape`。向两页传入 `canManage={session.data.role === 'admin'}`。
2. 增加两个主导航入口，移动端完整导航包含两项。现有整理及任务路由保留。若从整理页同步卡切换至新工作台，将 `SyncPanel` 的经典链接改为 React `Link`，目标 `/fnos-bridge`。
3. 运行 `npm --prefix frontend run typecheck`、`npm --prefix frontend test`、`npm --prefix frontend run build` 和专用浏览器检查 `node tests/next_fnos_scrape_browser.cjs`。整合后用正式 `/next` 入口复测导航和深链接。

## 预览与验证

| 页面 | 1440×900 | 390×844 |
| --- | --- | --- |
| 飞牛同步 | [桌面](desktop-fnos-bridge.png) | [窄屏](mobile-fnos-bridge.png) |
| 同步设置 | [桌面](desktop-fnos-settings.png) | [窄屏](mobile-fnos-settings.png) |
| 刮削 | [桌面](desktop-scrape.png) | [窄屏](mobile-scrape.png) |

浏览器检查用测试入口挂载两页，后端使用临时目录、虚构影片和 SQLite。通过 `NEXT_FNOS_SCRAPE_SCREENSHOTS=docs/previews/next-migrate/fnos-scrape` 重新生成截图。`PYTHON` 可指定已安装项目依赖的解释器。

最终导航、正式入口和 Docker 由整合阶段验证。实际 NAS、定时任务触发和外部资料源需在有对应服务的环境验证。
