# 飞牛同步 `/next` 顶部子标签（2026-12-05）

## 范围与执行关联

- 协调任务：`task_f0d51030e9b7`，dispatch `ctx_591cff582d9f`。
- 基线：`origin/main` `c5adfdf`；工作树 `javsp-fnos-sync-redo`，分支 `feat/fnos-subtabs`。
- 只改 `/next` 飞牛同步页面、`features/fnos/fnos.css` 和 FNOS 浏览器验收；未改后端 API、权限、路由语义，未改整理与刮削的 `ScrapeChrome` 或共享 `style.css`。
- 未启动对外本地预览；浏览器验收使用隔离 FastAPI、临时 SQLite 和临时 Vite。

## 布局与内容

- 沿用整理与刮削顶部子标签的布局：`Header` 保持稳定标题、说明和右侧同步操作按钮（立即同步/试运行）；标题下是 `role="tablist"` 的「同步设置」「工具」子标签。切换只替换标签下方内容，标题、操作按钮和页脚不重建。
- 同步操作消息固定在标签上方：启动失败、数据库/媒体目录阻断、未保存设置、同步中、保存成功都在切换标签时保持可见，并解释操作按钮为什么禁用。
- 「同步设置」包含同步状态、当前进度、同步记录/诊断日志，以及原同步设置表单；路径配置与就地检查、自动同步开关和 cron 仍在表单内，顺序保持「路径配置与检查 → 自动同步 → 写入与图片」。
- 「工具」只按现有用途放管理员影视数据库编辑/删除；非管理员不渲染工具标签。诊断日志仍属于同步记录，不重复放到工具。
- 同步操作、保存、诊断、失败重试、数据库权限和旧行为保持不变。

## 链接兼容与键盘

| 地址 | 结果 |
| --- | --- |
| 无 `tab` / `?tab=settings` | 同步设置标签 |
| `?tab=tools` | 工具标签（管理员） |
| `?tab=database` | 工具标签（管理员）；非管理员回退同步设置 |
| `?tab=logs` | 同步设置标签，并自动展开同步记录中的诊断日志 |

- 标签使用 roving tabindex：当前标签 `tabIndex=0`，另一项 `-1`；`ArrowLeft`/`ArrowRight` 循环切换并把焦点移到新标签，`Home`/`End` 跳到首尾；点击也保留焦点。
- 标签通过 `?tab=settings|tools` 更新地址，保留其他查询参数；权限判断仍在路由层传入的 `canManage`。

## 验证

| 命令 | 结果 |
| --- | --- |
| `npm --prefix frontend run typecheck` | 通过 |
| `npm --prefix frontend test` | 29 通过 |
| `npm --prefix frontend run build` | 通过；`app.css` gzip 9.37 kB，`FnosBridge` chunk gzip 11.29 kB |
| `python -m pytest -q tests/test_fnos_bridge_api.py tests/test_fnos_bridge.py tests/test_fnos_path_map.py tests/test_fnos_database.py tests/test_daily_workflow.py tests/test_fnos_automation.py` | 73 passed |
| `PYTHON=python NEXT_FNOS_SCRAPE_SCREENSHOTS=docs/previews/next-fnos-subtabs node tests/next_fnos_scrape_browser.cjs` | 桌面/窄屏通过：标签切换、键盘、旧 `database`/`logs`/`settings` 链接、非管理员无工具标签、保存与同步操作、数据库、诊断、重复提交 |
| `PYTHON=python node tests/next_preview_browser.cjs` | 桌面/窄屏全流程通过 |
| `PYTHON=python node tests/next_switch_browser.cjs` | 桌面/窄屏深链、数据库、定时入口通过 |

浏览器用例每次截图前断言 `scrollWidth` 等于 1440 或 390；桌面和窄屏均无页面横向溢出。窄屏标签和标题操作栏换行，标签内容单列。

## 截图

目录 `docs/previews/next-fnos-subtabs/`，桌面 1440×900、窄屏 390×844：

- 同步设置标签与稳定标题/操作栏：`desktop-fnos-bridge.png`、`mobile-fnos-bridge.png`
- 工具标签（影视数据库）：`desktop-fnos-tools.png`、`mobile-fnos-tools.png`
- 同步设置表单：`desktop-fnos-settings-tab.png`、`mobile-fnos-settings-tab.png`、`desktop-fnos-settings.png`、`mobile-fnos-settings.png`
- 数据库缺失与就地检查：`desktop-fnos-db-missing.png`、`mobile-fnos-db-missing.png`、`desktop-fnos-db-missing-settings.png`、`mobile-fnos-db-missing-settings.png`
- 进行中、成功、失败恢复、诊断日志：`desktop-fnos-progress.png`、`mobile-fnos-progress.png`、`desktop-fnos-success.png`、`desktop-fnos-success-state.png`、`mobile-fnos-success-state.png`、`desktop-fnos-failure.png`、`mobile-fnos-failure.png`、`desktop-fnos-diagnostics.png`、`mobile-fnos-diagnostics.png`

## 提交与 CI

- 代码提交：本分支提交（最终 SHA 见交付消息）。
- 同 SHA Docker：通过 `docker-fnos.yml` 的 `workflow_dispatch` 在 `feat/fnos-subtabs` 上构建验证；本机无 Docker CLI，未本地构建。
- 未推送 `main` 或标签，生产不部署；工作流在非 main/tag 分支不推送镜像，因此不产生 GHCR digest。

## 未验证 / 风险

- 未连接真实飞牛 NAS，未触发生产全库同步、生产数据库编辑或部署。
- 窄屏仅用本地 Chromium 390×844 视口和隔离数据验证，未代替真实飞牛设备浏览器。
- 工具标签仅管理员可见是沿用现有权限边界；若操作员需要只读数据库视图，需要另行确认，不在本轮扩大权限。
