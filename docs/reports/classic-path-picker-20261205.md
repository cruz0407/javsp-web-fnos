# 经典路径选择器迁移到 /next 整理与刮削

- 日期：2026-12-05
- 关联：GPTBot item 79；经典前端移除评估 GPTBot item 77（不涉及已取消的重复项）
- 基线：`origin/main` `fb36c8f6fb65cf80fa47c77d960a5260c03cfdb4`
- 工作树：`javsp-path-picker`，分支 `cruz0407/javsp-path-picker`
- 实现提交：`4a6ff30df6fa1b6cc8d85d036d284231c32d6409`（中文提交）
- 生产部署：未部署

## 结论

经典容器路径选择器已以 React 组件形式迁入 /next「整理与刮削」的现有「选择路径」入口，并同时服务定时同步规则。文件浏览继续只调用 `/api/path/browse`、`/api/path-history`、`/api/path/select` 与 `/api/runtime`，未新增或放宽访问边界；经典 `/classic` 页面保留，但新入口不读取其 DOM、不加载其脚本。

## 调查

经典实现：

- 页面入口：`javsp_web/web/index.html` 的 `#path-browser-dialog`。
- 交互脚本：`javsp_web/web/assets/app.js`（`openDockerPathBrowser`、`loadDockerPathBrowser`、`renderPathBrowserRows`、`pathBrowserVisibleEntries`、选择/键盘/历史处理）。
- 后端枚举：`javsp_web/path_browse.py` 的 `browse_directory`，`javsp_web/server.py` 的 `/api/path/browse`、`/api/path/select`、`/api/path/options`。
- 账号路径历史：`javsp_web/path_history.py`、`javsp_web/path_history_api.py`（`scrape`、`schedule`、`preset-output`，last + 最近 5 条）。

关键提交（`git log --follow` / `git blame`）：

| 提交 | 内容 | 对本次迁移的影响 |
| --- | --- | --- |
| `139e402` | 手动刮削面板路径浏览与账号级位置记忆设计 | 确认浏览、根目录、回填、历史的旧交互范围 |
| `4907071` | 账号级路径历史存储，0600 原子写入 | 复用 `/api/path-history`，不新建存储 |
| `b796d37` | 路径浏览对话框重做：面包屑、搜索、最近访问、键盘；抽出 `browse_directory` | 面包屑、搜索、最近、键盘、逐级浏览的来源 |
| `552782c` | 修复「进入」按钮可点击、选中文件夹可直接选择 | 目录行操作按钮与文件夹回填规则 |
| `2e225bc` | 已刮削标记、路径浏览器标记与筛选 | 文件/目录状态标签、「只看未刮削」保留目录 |
| `4eaee3b` | 恢复容器路径浏览；加载/失败时禁止确认；丢弃过期回复；固定选择摘要；双击不被重渲染破坏 | 错误态、请求序号、选择摘要、双击进入的回归来源 |
| `4d4b82f` | 手动刮削路径跨刷新记忆 | 本次仅通过路径历史恢复浏览起点，未迁移表单输入的 localStorage 记忆 |
| `2cbbf73` | React 成为默认入口，统一整理与刮削工作台 | /next 入口与权限布局基线 |
| `512c149` | /next 首版 `PathBrowser`（仅根目录、上一级、目录回填） | 本次替换的最小 React 基线 |

## 旧行为与 /next 实现对照

| 旧行为 | /next 实现 | 差异 |
| --- | --- | --- |
| 根目录、父目录、逐级进入 | 面包屑「根目录」、上一级、目录行双击/「进入」 | 无 |
| 地址栏输入绝对路径并回车/前往 | 同一交互，仅接受 `/` 开头路径 | 无 |
| 请求进行中禁止确认、失败后不能提交旧路径 | `loading` / `error` 时确认按钮禁用；旧请求序号丢弃 | 无 |
| 目录读取失败可返回上一级重试 | 失败提示 + 「返回根目录」恢复 | 文案与入口更明确 |
| 选择文件或当前/选中文件夹回填 | `any` 模式可选文件或文件夹；无选择时回填当前目录 | 无 |
| 目录模式不提交视频 | 定时同步 `kind="directory"`；视频行无选择动作，确认只回填目录 | 无 |
| 文件模式必须有视频 | `kind="file"` 逻辑已实现并由单测覆盖 | 当前 /next 无仅文件入口；经典 Docker 入口也未使用 |
| 已刮削/含 NFO 标记、只看未刮削 | 相同标签；筛选保留目录、隐藏已刮削视频 | 无 |
| 搜索、最近访问、键盘上下/回车/退格 | 已实现；最近访问来自账号路径历史 | 无 |
| 账号级历史（每个用途 last + 最近 5 条） | 浏览成功与回填后写 `/api/path-history`（`scrape` / `schedule`） | 无 |
| 跨刷新记住手动输入路径 | 未迁移表单输入的 localStorage；浏览起点仍按“当前输入 → 历史 last → 根目录” | 有意不纳入本次选择器范围 |
| 非 Docker 打开系统选择窗口 | 保留 `/api/path/select`，按类型显示目录/视频文件按钮 | 无 |
| 路径越界、缺失、权限失败 | 后端 `PathBrowseError` / 400 原样展示；越界与缺失均禁止回填 | 无 |

## 实现

- `frontend/src/organize/PathBrowser.tsx`：React 路径浏览器；根/父/面包屑、地址跳转、历史、搜索、未刮削筛选、类型约束、加载/错误/恢复、键盘与双击；`AbortController` + 请求序号丢弃过期回复；地址编辑不会被旧回复覆盖。
- `frontend/src/organize/path-browser.ts`：无 DOM 的纯逻辑（面包屑、绝对路径、可见条目、类型选择、格式化）。
- `frontend/src/organize/OrganizeForm.tsx`：整理源路径入口使用 `kind="any"`、`historyKey="scrape"`，回填后清空文件清单并重新检查。
- `frontend/src/features/presets/ScheduleSync.tsx`：定时同步使用 `kind="directory"`、`historyKey="schedule"`。
- `frontend/src/style.css`：浏览器布局与 700px 以下窄屏适配；移除旧 `.browse-list` 死样式。
- `frontend/src/types.ts`：补齐浏览接口已有的 `size` / `mtime`。
- `frontend/tests/path-browser.test.ts`：面包屑、绝对路径、类型/回填、筛选、格式化。
- `tests/next_path_picker_browser.cjs`：临时隔离目录夹具，真实登录 + FastAPI + 构建产物验收。
- `scripts/next_preview.py`：仅测试参数 `--browse-root`，把预览的浏览根限制到夹具目录；不改变生产默认值。

共享文件说明：`PathBrowser.tsx` 同时被整理与刮削和定时同步使用；未改后端语义、Docker 配置、生产入口。未触碰飞牛同步、维护、下载、AI lane 文件。

## 选择器依赖与兼容结论（GPTBot item 77）

- 新路径选择器只依赖后端路径接口与共享 UI/API 模块，不依赖 `javsp_web/web/index.html` 的 `#path-browser-dialog`、`app.js` 的路径浏览函数或经典 CSS。
- `/classic` 仍可独立运行；即使移除经典前端，/next 的浏览、历史、回填、权限/异常行为不受影响。
- 移除经典前端时需保留的服务端能力：`browse_directory` 与 `/api/path/browse`、`/api/path-history`、非 Docker 的 `/api/path/select`、`/api/runtime` 的 `docker` 字段。
- 结论供整合后在 GPTBot item 77 给出最终移除判断；路径选择器本身不再构成经典前端移除阻塞项。

## 验证

在提交 `4a6ff30d` 上执行：

1. `cd frontend && npm run typecheck`：通过。
2. `cd frontend && npm test`：23 项通过，0 失败（含新增 6 项路径逻辑测试）。
3. `python -m unittest tests.test_path_browse tests.test_path_history tests.test_path_history_api`：19 项执行，通过，1 项跳过。
4. `cd frontend && npm run build`：通过。
5. `PYTHON=python node tests/next_path_picker_browser.cjs`：通过。覆盖 1440×900 与 390×844、正常入口、根/父/面包屑、地址跳转、文件与目录回填、只读类型约束、筛选、过期回复、缺失/越界错误与根目录恢复、窄屏无横向溢出。
6. `PYTHON=python node tests/next_preview_browser.cjs`：既有桌面/窄屏工作台回归通过（含整理检查、扫描、权限与路由）。

浏览器验收使用 Node 临时目录夹具，服务端只把该目录作为容器浏览根；未使用真实 NAS。Windows 下无法可靠模拟 Unix 目录权限拒绝，故“权限”以后端 400 错误态与登录态覆盖，真实挂载权限未验证。

## 哈希/差异与镜像

- 经典来源 `javsp_web/web/assets/app.js`（`fb36c8f`）：SHA-256 `9cf855251cba938034c03c6d1b7fd3d8031b3b7cab4174fd31bbcacfa9b47f1d`。
- 交付源码 SHA-256：
  - `frontend/src/organize/PathBrowser.tsx`：`466de1f2a73ef651f04f1f8c0a18854b28c7620370c9db12c05bd3c40d64edae`
  - `frontend/src/organize/path-browser.ts`：`7ac980ed4305da953ed56b0e65605731c66293946464006b7342d6c2edcdde06`
  - `frontend/tests/path-browser.test.ts`：`200036c4e83d2558fa864d7c2bc38ca13b873b0a57a76b88049c8f6bed64541e`
  - `tests/next_path_picker_browser.cjs`：`e2d185b7691be8d26450334977079e36dd7b9cfa59a5af4bb1d8f788dc2a598e`
- 构建产物（同源码）SHA-256：
  - `javsp_web/web/assets/next/app.js`：`b19127f207450995cab113e6536770b3c52eb94f6331cbfe03e63c168ee723dd`
  - `javsp_web/web/assets/next/app.css`：`ec0a439221907968aed6b0d6e35a6da82141c21d0cb3f3bf55d29449d4035de1`
- 复用差异：未复制经典 JavaScript/DOM；按行为重写为 React + 纯逻辑模块，沿用既有 API 与后端约束。
- Docker：本机 `docker` 命令不可用，未构建同 SHA 镜像；Dockerfile 未改，镜像构建与部署仍需在具备 Docker 的环境执行。

## 未验证项

- 真实飞牛 NAS 的挂载目录与 Unix 权限拒绝场景。
- 真实浏览器会话下账号路径历史与生产数据目录的并发写入（后端既有测试覆盖，未连生产）。
- 同 SHA Docker 镜像未构建、未部署。
- 经典前端其他页面能力是否可移除，留给 GPTBot item 77 的整体评估。
