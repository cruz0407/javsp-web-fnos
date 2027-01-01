# 333 · 转换与修复中心前端重设计（合并兼容性清单 + 修复台 + 封面展示）

> 基线：`origin/main` `c232f502`（开工前已 fetch 核对；含 319/322/324/327/329/331）。独立 worktree `/repair-redesign`，仅本地提交，未 push、未部署、未改生产原视频/凭据。并行 332 正在改 Go `stsc` 上限，本次**未触碰任何 timing/probe/Go 文件**，合并时仅前端 chunk 需重建。所有浏览器测试与截图均使用隔离临时根、中性合成标题/封面夹具（无真实番号/标题/路径/凭据）。

## 1. 问题与需求（含业主动态收窄）

用户反馈截图红框「播放兼容性清单」按钮：清单与「转换与修复台」被拆成两页/两个入口，页面由资源卡片、按钮、空态堆叠而成，层级弱、空旷，影片只显示标题不便确认是哪一个影片。

本单目标：
- 管理员「转换与修复」改成**一个整合页面**：页头简短、紧凑资源/能力摘要、**高风险影片封面墙**为首要视觉区域、同页下方整合修复队列/历史/备份；移除单独「播放兼容性清单」跳转按钮。
- 每条影片显示**真实封面海报 + 片名 + 番号 + 风险/状态 + 选择框 + 修复/查看入口**；队列任务行/卡片同样显示封面 + 片名。无封面时使用 JavSP 占位图形。
- 保留 319/324/327/329 的全部检测/修复/确认/备份/恢复/清理/硬解/权限/CSRF/删除门禁/低优先级/路径保护行为；普通用户仍可看只读清单，无修复/路径/队列。
- **业主动态收窄（本次已按最新口径执行）**：清单/封面网格/筛选只展示「缺 ctts + B 帧」的高风险影片（`risk=true` / `missing_ctts && has_b_frames`）；不再展示「仅缺 ctts」「跳过与异常」「全部」条目或筛选 tab。管理员整合页与普通用户只读清单同样只展示高风险类型；列表计数、摘要、空态文案都围绕高风险影片；后端检测统计字段保留不改。
- 旧路由 `/next#/compatibility`：管理员重定向到整合页 `/next#/repairs`（保留 `?film=` 等查询参数）；普通用户仍停留只读清单页。库入口、影片详情入口、导航同步到整合页。
- 视觉沿用 Lumen Glass 浅/深 token；无旧下划线；保留键盘焦点/aria/44px 触控；移动端 320/390 竖排且无横向滚动。

## 2. 设计与改动

### 2.1 信息架构（管理员 `/repairs`）

1. **页头**：`转换与修复` + 一行说明（短）。
2. **修复状态与控制台**（`.repair-console` 一张紧凑表面）：
   - 状态横幅（`data-repair-state="disabled|enabled|unavailable|deployment-disabled"`，保留原提示文案/属性）。
   - 队列总开关、暂停/恢复领取、刷新、功能开关/根目录/低优先级/让出资源 chips。
   - 4 项紧凑资源摘要（剩余空间、保留备份、活动任务、调度能力；调度能力改为短标签，完整硬解说明在 tooltip 与策略面板）。
   - 当前活动任务（仅有活动任务时显示，带封面+片名+双进度）。
3. **高风险影片清单（首要区域）**：
   - 标题「高风险影片清单」+ 简短说明；管理员右侧「重新扫描」。
   - 2 项摘要：`高风险` 与 `已检测视频`（只列高风险）。
   - 批量操作条：全选高风险、已选 N 个、`预检并无损修复所选 (N)`；未启用修复时隐藏选择框与修复按钮。
   - 搜索（片名/番号）、排序（默认顺序/按标题/最近检测）、封面/列表视图切换。
   - 封面卡片网格（桌面 5 列节奏、平板 3 列、390 两列、320 单列竖排）：封面海报 + 选择浮层 + 高风险 badge + 番号 + 片名 + 简短风险原因 + 风险/编码/容器 chips + 检测方式/时间 + 管理员文件名/路径详情 + 查看影片/无损修复。
   - 空态围绕高风险：扫描中进度、未发现高风险、暂无视频、搜索无结果；紧凑不占巨型空框。
4. **修复策略与资源能力**（`<details class="repair-policy">` 折叠，放在清单下方）：一行摘要含低优先级/硬解/PSI 状态 chips，展开见策略表单、7 项能力读回、硬解/硬编说明（保留 329 文本）。
5. **修复队列与备份**（`#repair-queue` 同页下方）：队列/历史/备份 tabs（保留 324 全部状态、进度、确认、重试、恢复、清理、实播确认、批次暂停/取消、批次 URL 刷新恢复）；任务行改版为小封面 + 片名 + 状态 chips + 进度/详情/确认。`?batch=` 存在时自动滚动到队列区。
6. **预检确认框**（`RepairDialog`）：保留全部确认项与必要告知（停播、备份、自动删除额外知情同意、帧率分组、备份位置、保留/自动删除文案、实播要求），重排为紧凑头部 + 摘要数字条 + 策略/告知块 + 高亮确认区；长文只出现一次。

### 2.2 只读清单与旧入口

- `/compatibility`（普通用户）：`播放兼容性` 页头 + 同一套**高风险封面墙**（无选择框、无修复、无重新扫描、无路径/文件名，只显示「查看影片」）；仍可搜索/排序/切换视图；只读说明「重新扫描与修复仅管理员可操作」。
- `/compatibility`（管理员）：`<Navigate replace to="/repairs" + location.search>`，兼容旧书签；旧 404 修复 API 时整合页仍显示清单并给「当前后端不支持转换与修复」降级。
- 库入口：管理员 `直放兼容性` -> `/repairs`；普通用户 -> `/compatibility`。
- 影片详情：管理员「在转换与修复中查看」-> `/repairs?film=<id>` 并自动预选该高风险影片（已浏览器验证）；普通用户仍 -> `/compatibility`。
- 导航：左侧「转换与修复」仅管理员；`/compatibility` 普通用户页标题为「播放兼容性」。

### 2.3 封面实现（复用现有接口，无新增后端字段）

- 新增 `frontend/src/film-cover.tsx` / `film-cover.css`：`FilmCover` 复用现有认证接口 `/api/tasks/{filmId}/cover/0?v=compat&thumbnail=true&width=320|480`（`artworkUrl`，与影片库/详情同一 API、同一权限、`private, no-cache` + ETag），提供 320/480 srcset。
- 无 `filmId` 或图片 404/失败时显示 **JavSP 徽标 + 暂无封面** 占位（不使用无关图）；隐私模式仍会模糊封面（新增 `.film-cover img` 规则）。
- 未修改 Go/兼容性 API 响应（不新增字段，319/322/324/327/329 接口与普通用户路径保护零变更）。中文案与帮助说明保持简洁。

### 2.4 改动文件

| 文件 | 内容 |
| --- | --- |
| `frontend/src/film-cover.tsx`、`frontend/src/film-cover.css`（新增） | 现有封面 API URL/srcset + JavSP 占位 + 隐私模糊 |
| `frontend/src/features/compatibility/VideoCompatibility.tsx` | 仅高风险封面墙/列表、搜索/排序/视图、全选/已选/批量预检、空态/扫描/错误、只读模式、`focusFilmId` 预选、预览框接入 |
| `frontend/src/features/compatibility/compatibility.css` | 清单/卡片/封面/选择态/视图切换/响应式/对比度与 44px 触控样式 |
| `frontend/src/features/repair/RepairCenter.tsx` | 接纳 `compatSlot` 合并页面、控制台/摘要/策略/队列布局、任务行封面+片名映射、`?batch=` 自动定位、稳定 child 位置避免 remount 循环 |
| `frontend/src/features/repair/RepairDialog.tsx` | 紧凑重设计（保留全部确认项/告知/帧率/备份策略） |
| `frontend/src/features/repair/RepairPolicy.tsx` | 折叠摘要增加低优先级/硬解/PSI chips，完整能力仍展开可见 |
| `frontend/src/features/repair/repair.css` | 重写 Lumen Glass 样式、响应式、44px 触控、焦点/对比度/减弱透明 |
| `frontend/src/pages/Repairs.tsx` | 管理员整合页（Header + RepairCenter + 兼容性槽）；普通用户管理员提示 |
| `frontend/src/pages/Compatibility.tsx` | 管理员重定向 `/repairs` 保留 query；普通用户只读清单页 |
| `frontend/src/features/film/FilmDetail.tsx` | 管理员详情链接到整合页并带 `?film=`；普通用户保持只读清单 |
| `frontend/src/pages/Library.tsx`、`frontend/src/main.tsx` | 库入口按角色指向 `/repairs`/`/compatibility`；兼容性页标题 |
| `frontend/src/video-compat.ts` | `compatItemFilmId` / `riskyCompatItems` / `filterRiskyCompatItems` / `sortCompatItems` / `compatRiskSummary` 纯函数 |
| `frontend/src/video-repair.ts` | 修正 `resume` 标签笔误「回复」→「恢复」 |
| `frontend/tests/video-compat.test.ts`、`video-repair.test.ts` | 新增高风险过滤/搜索/排序与标签单测 |
| `tests/next_compat_browser.cjs`、`tests/next_repair_browser.cjs` | 更新为 333 合并页/仅高风险/封面/只读/选择/对话框/队列封面/焦点/触控/768&320 截图回归 |
| `docs/reports/333-repair-redesign/` | 64 张中性夹具最终截图（17MB） |

## 3. 截图索引与实看修正

目录：`docs/reports/333-repair-redesign/`（全部为 Chromium + 真实 Go 后端 + 中性合成夹具；无真实影片信息）。

| 主题 | 关键截图 |
| --- | --- |
| 整合页（管理员，浅色/深色/平板/手机） | `redesign-merged-light-1440.png`、`repairs-default-disabled-light-1440.png`、`repairs-light-1440.png`、`repairs-dark-1440.png`、`repairs-tablet-light-768.png`、`repairs-tablet-dark-768.png`、`repairs-mobile-light-390.png`、`repairs-mobile-dark-390.png`、`repairs-mobile-light-320.png`、`repairs-mobile-dark-320.png` |
| 选择/对话框/队列/备份/状态 | `redesign-selected-light-1440.png`、`redesign-dialog-light-1440.png`、`redesign-dialog-light-390.png`、`redesign-dialog-light-320.png`、`redesign-queue-light-1440.png`、`redesign-backups-light-1440.png`、`repairs-success-light-1440.png`、`repairs-states-light-1440.png`、`repairs-policy-light-1440.png`、`capabilities-light-1440.png`、`capabilities-dark-1440.png`、`capabilities-light-320.png`、`capabilities-dark-390.png` |
| 列表视图/降级/禁用 | `compatibility-list-light-1440.png`、`repairs-deployment-disabled-light-1440.png`、`compat-old-api-light-1440.png`、`repairs-operator-denied-1440.png` |
| 普通用户只读 | `compatibility-operator-light-1440.png`、`compatibility-operator-dark-1440.png`、`compatibility-light-1440.png`、`compatibility-dark-1440.png`、`compatibility-tablet-light-768.png`、`compatibility-tablet-dark-768.png`、`compatibility-mobile-light-320/390.png`、`compatibility-mobile-dark-320/390.png`、`compatibility-placeholder-light-1440.png`、`compatibility-scanning-light-1440.png`、`compatibility-error-light-1440.png` |
| 库/详情入口 | `library-light-1440.png`、`library-dark-1440.png`、`library-tablet-light-768.png`、`library-tablet-dark-768.png`、`library-mobile-light-320/390.png`、`library-mobile-dark-320/390.png`、`film-risky-light-1440.png`、`film-risky-dark-1440.png`、`film-risky-tablet-*`、`film-risky-mobile-*` |

**实际查看后修正的问题（不是只跑 DOM 断言）：**
1. 首轮截图固定侧栏偏移、且焦点测试留下「跳到内容」高亮：截图前统一滚回顶部并 blur 活动元素；复拍后侧栏/页头正常。
2. 默认未启用时页内出现两套“未启用”横幅（控制台 + 清单上方）：删除清单重复横幅，只保留控制台单一紧凑横幅与控制台开关；同时更新 324 回归断言到同义文案。
3. 首轮 1440 截图海报墙被页头/两个横幅/控制台/策略折叠撑到首屏以下：策略折叠移到清单下方、横幅改单行弹性布局、缩短页头与卡片提示、去掉每卡重复的“先预检…”提示与重复“缺少 ctts”chip、缩短“调度能力”摘要；复拍后 1440×900 首屏可见完整高风险网格与选择主操作。
4. 摘要“调度能力”直接塞入整段硬解说明导致卡片畸高：改为短状态标签（如「硬解回退 CPU」）+ tooltip + 策略面板完整说明。
5. 确认框首轮长段落堆叠：重排为数字摘要条 + 两行策略事实 + 单次告知 + 高亮确认盒；320×568 确认框可滚动无横向溢出。
6. 无封面条目实际查看确认显示 JavSP 徽标 + 「暂无封面」占位（`compatibility-placeholder-light-1440.png`）。
7. 列表视图/深色/平板/390/320 逐张检查：无横向滚动、无文字溢出、对比度与 44px 触控断言通过；390 为两列封面（单条时占左列），320 为单列竖排。

## 4. 测试证据（本机 Windows，Go 1.24.5 / Node 24.16.0 / ffmpeg 8.1.2 / mkvmerge v104.0 / Chromium Playwright）

| 命令 | 结果 |
| --- | --- |
| `cd frontend && npm test` | PASS（308 单测；含新增高风险过滤/搜索/排序与 `resume` 标签用例） |
| `cd frontend && npm run typecheck` | PASS |
| `cd frontend && npm run build` | PASS（vite build，6s 级） |
| `go test ./internal/videocompat ./internal/wire -count=1` | PASS（videocompat 1.433s / wire 31.976s；后端零改动，验证 319/324/327 API 回归） |
| `python -m pytest -q tests/test_repair_capabilities.py tests/test_docker_image_contract.py` | PASS（30 passed, 146 subtests） |
| `JAVSP_GO_BIN=... PYTHON=python JAVSP_FFMPEG=... JAVSP_FFPROBE=... JAVSP_MKVMERGE=... NEXT_REPAIR_SCREENSHOTS=docs/reports/333-repair-redesign node tests/next_repair_browser.cjs` | PASS：真实 Go + 真实工具 + Chromium。管理员 `/compatibility` 进入整合页、封面加载、仅高风险清单、搜索/列表视图、选择态与已选计数、详情 `?film=` 预选、预检确认框（3 项同意/保留模式 2 项）、自动删除/保留/恢复/清理、失败重试、暂停领取、刷新批次 URL 恢复、任务行封面+片名、普通用户无入口/无请求/无修复按钮、旧 API 404 降级、部署禁用、325/326 状态覆盖、焦点可见、移动端 44px 触控、无溢出/对比度≥4.5、浅/深/平板 768×1024/390×844/320×568 截图 |
| `JAVSP_GO_BIN=... PYTHON=python JAVSP_REPAIR_TEST_SANDBOX=1 JAVSP_FFMPEG=... JAVSP_FFPROBE=... JAVSP_MKVMERGE=... NEXT_COMPAT_SCREENSHOTS=docs/reports/333-repair-redesign node tests/next_compat_browser.cjs` | PASS：库入口风险 badge、管理员进入整合页（仅 2 条高风险，无其它类型/筛选 tab）、搜索/列表视图、库/详情入口、重扫后仅剩 1 条高风险、普通用户 `/compatibility` 只读（只 1 条高风险、无 `.mp4`/路径/选择/修复/重扫）、无封面占位、扫描中/空/错误/零风险/延迟加载、浅/深/平板/320/390 截图与对比度/溢出检查 |
| `git diff --check` | PASS（仅 CRLF 提示，无空白错误） |

## 5. 未验证项与边界

1. **真实生产 NAS/Linux**：本机为 Windows，无 Docker/WSL/VAAPI；真实 Linux 容器内的文件系统白名单、原子替换、nice/ionice/PSI/cgroup、VAAPI 硬解、2h/5GB 长片仍需按 324/327/329 报告在部署端/CI 验证。本次未改这些路径或 Go 代码。
2. **真实设备与其它浏览器**：浏览器回归在 Chromium（Playwright，桌面/平板/手机视口模拟）完成；未在真实 iOS/Android 设备、Firefox、Safari 上实机验证。
3. **332 并行改动**：332 正在修改 Go `stsc` 上限（timing/probe 相关），本次未合并、未触碰其文件；若其改动影响兼容性检测字段，前端只消费现有 `risk/missing_ctts/has_b_frames/...` 字段，合并后需重跑 319/333 浏览器回归确认。
4. **旧后端兼容性 API 字段**：未新增接口字段；封面依赖现有 `/api/tasks/{id}/cover/0` 的认证与权限（与库/详情一致）。若极端旧后端无该封面响应，会落到 JavSP 占位。
5. **未改动/未触碰**：未 push、未部署、未改生产 NAS/原视频/凭据；截图与浏览器测试均使用隔离临时目录和中性合成夹具（合成渐变封面、演示标题）。
