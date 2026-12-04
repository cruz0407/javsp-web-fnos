# `/next` 飞牛同步前端重做（2026-12-05）

## 范围与执行关联

- 协调任务：`task_e1810364648a`，dispatch `ctx_d74fe2907a6b`。
- 基线：`origin/main` `fb36c8f`；独立工作树 `javsp-fnos-sync-redo`，分支 `feat/fnos-sync-redo`。
- 只改 `/next` 飞牛同步 React 页面、`features/fnos` 的局部样式/状态模型和对应测试；未改后端 API、权限、路由、经典入口或 `frontend/src/style.css`。
- 共享文件只更新了 FNOS 专用浏览器用例 `tests/next_fnos_scrape_browser.cjs`。在途设置维护 lane 的文件未触碰。

## 功能对照

| 现有入口/能力 | 重做后位置 | 行为 |
| --- | --- | --- |
| 同步状态、上次执行、下次定时 | 首屏“同步状态” | 状态徽标、三项指标、自动同步摘要；数据库/媒体目录阻断项直接给出实际路径与检查点。 |
| 全库同步、试运行 | 状态后的“同步操作” | 保留原 `POST /api/fnos-bridge/run`；正式同步确认框写明全库范围、数据库、写入规则、定时规则；试运行不写库。 |
| 当前进度 | “同步操作”后的“当前进度” | 仅显示服务端 `syncing`、实际 `logs_tail` 和等待合并时间；不生成百分比或虚构条目进度。 |
| 最近结果、失败、历史、筛选、导出 | 状态后的“最近结果” | 保留最近 20 次、每次 200 条、筛选、导出；失败显示实际错误、重试/检查设置/打开日志；计数在未产生结果时不展示。 |
| 同步设置 | “设置与工具”按需展开 | 保留全部字段、常用 cron、路径映射校验、保存确认、未保存修改拦截；明确本页定时只触发飞牛入库。 |
| 运行日志 | “设置与工具”按需展开 | 保留最近 200 行、刷新、跟随滚动；进行中从状态页直接打开。 |
| 影视数据库 | 管理员“设置与工具”按需展开 | 保留原表格读取/编辑/删除、备份和权限边界；非管理员无入口。 |
| 刮削任务、工作台定时同步 | 页脚链接 | 保留“查看刮削任务”；管理员增加“刮削定时同步”直达 `/scrape?tab=automation`，不接管该入口。 |
| 空、加载、失败、数据库缺失 | 各面板内 | 空结果、初始读取、状态读取失败重试、数据库阻断、进行中、成功、失败重试均有独立呈现。 |

## 交互与边界

- 读状态轮询：同步中/等待合并 1 秒，空闲 10 秒；运行启动后等待服务端 `syncing` 或新的 `last_run` 再解除本地锁，避免同一轮重复 POST。
- 正式同步确认、试运行、保存设置分别有独立 pending 状态；同步中、未保存设置、数据库/媒体目录阻断、状态读取失败时禁用启动。
- 路径检查保留媒体目录、数据库、图片目录的“已找到/未找到”；部分媒体目录缺失和图片目录缺失为警告，数据库缺失和全部媒体目录缺失为阻断。
- 桌面 1440×900：状态与路径并排，进度和结果纵向排列；窄屏 390×844：全部单列、按钮全宽、结果列表不限制内部高度，无横向溢出。
- 不改经典版 `/classic`；`/#/fnos-bridge?tab=settings|logs|database` 深链继续按工具面板展开。

## 验证

| 命令 | 结果 |
| --- | --- |
| `npm --prefix frontend run typecheck` | 通过 |
| `npm --prefix frontend test` | 19 通过（新增数据库/媒体阻断、警告、状态优先级、历史回退用例） |
| `npm --prefix frontend run build` | 通过；`app.css` gzip 8.53 kB，`FnosBridge` chunk gzip 11.01 kB |
| `python -m pytest -q tests/test_fnos_bridge_api.py tests/test_fnos_bridge.py tests/test_fnos_path_map.py tests/test_fnos_database.py tests/test_daily_workflow.py tests/test_fnos_automation.py` | 73 passed |
| `PYTHON=python NEXT_FNOS_SCRAPE_SCREENSHOTS=docs/previews/next-fnos-sync-redo node tests/next_fnos_scrape_browser.cjs` | 桌面/窄屏真实 FastAPI + 隔离 SQLite 通过；含空、加载失败重试、数据库缺失、进行中、成功、失败恢复、设置展开、重复提交禁用 |
| `PYTHON=python node tests/next_preview_browser.cjs` | 桌面/窄屏全流程通过 |
| `PYTHON=python node tests/next_switch_browser.cjs` | 桌面/窄屏深链、数据库、定时入口通过 |

浏览器用例用路由模拟状态，真实同步/试运行/保存仍走隔离 FastAPI 和临时 SQLite；每次截图前断言 `scrollWidth === viewport width`。

## 截图

目录 `docs/previews/next-fnos-sync-redo/`，桌面 1440×900、窄屏 390×844：

- 空结果：`desktop-fnos-bridge.png`、`mobile-fnos-bridge.png`
- 数据库缺失：`desktop-fnos-db-missing.png`、`mobile-fnos-db-missing.png`
- 进行中：`desktop-fnos-progress.png`、`mobile-fnos-progress.png`
- 成功：`desktop-fnos-success.png`、`desktop-fnos-success-state.png`、`mobile-fnos-success-state.png`
- 失败恢复：`desktop-fnos-failure.png`、`mobile-fnos-failure.png`
- 设置展开：`desktop-fnos-settings.png`、`mobile-fnos-settings.png`

## 提交与 CI

- 代码提交：`8f69cc9f816d3807e38f9744f9f0a2637a45b1e0`（重做 /next 飞牛同步前端）；本报告随后续提交更新。
- 同 SHA Docker：通过 `docker-fnos.yml` 的 `workflow_dispatch` 在分支上构建验证（运行记录见本次交付消息）；本机无 Docker CLI，未本地构建。
- 未推送 `main` 或标签，生产部署由协调者执行；工作流在非 main/tag 分支不推送镜像，因此不产生 GHCR digest。

## 未验证 / 风险

- 未连接真实飞牛 NAS，未触发生产全库同步，未写生产数据库；真实挂载、飞牛扫描延迟和数据库锁竞争仍需 NAS 验收。
- 未在真实 NAS 的 390px Chromium 设备上验收；窄屏仅用本地 Chromium 视口和隔离数据验证。
- 本页不展示单片同步进度，因为现有 API 只有全局 `syncing`、日志和结果，没有逐条进度字段；页面明确以实际日志代替。
