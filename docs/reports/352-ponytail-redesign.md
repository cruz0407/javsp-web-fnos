# 352 · 转换与修复单列工作台

**目标与实施计划**：在独立工作区以 b42061e0 为基线，先跑 Chromium 基线和队列分流反例，再改 React 工作台与共用清单，最后用真实浏览器、单测、类型检查和构建复验。保留 React Query、路由、Lumen 变量与 Go 契约；不引入依赖，不操作生产数据。

| 原功能 / 动作 | 新位置与约束 |
| --- | --- |
| 管理员、旧接口、加载、失败重试、强制禁用、恢复告警 | Repairs 权限分支和 RepairCenter 页首；不可用原因仍直接显示，兼容清单独立可用 |
| 启用、暂停/恢复领取、刷新、等待与让出原因 | 顶部同一工具行，等待和让步不藏进策略 |
| 当前片、阶段、总进度、速度、ETA、暂停/取消、实播确认 | 顶部任务行，一条总进度；阶段百分比保留；服务端 allowed_actions 与二次确认不变 |
| 调度、低峰窗口、线程、CPU/IO/RSS、磁盘、硬解/硬编、PSI、自动删除及实播策略 | 同一区域原生折叠；版本化保存及失败反馈保留 |
| 高危数量、检测数、重扫进度/错误、搜索、排序、视图、封面、单选/全选、影片深链 | 清单标题、工具栏和影片项；继续只列缺 ctts 且有 B 帧的风险片，保留文件名及路径详情 |
| 340 预检、帧率分组、跳过、峰值不足、停播/备份/删除同意 | 原 RepairDialog（影片页也调用），只提交合格项，沿用请求 ID 与策略版本 |
| 队列、历史、备份、批次过滤/暂停/恢复/取消、任务详情、检查和事件 | 分段列表，队列不再混入终态；批次与任务使用分隔线而非嵌套卡片 |
| 失败重试、清理或恢复、刷新待定、删除结果待核 | 历史/备份行按授权展示，保留错误、身份检查及永久删除提示；不从状态推断授权 |
| 343 清除列表 | 分段栏旁，仍为全局终态清除，保留确认、保护计数、错误、失效筛选清理 |

## 为什么这样改

- **先删**：实跑基线 390 宽清除列表夹具，页面高 3871 px；队列显示 2 项却还渲染 3 条失败和其他终态，当前片重复两套进度与操作。删正常状态横幅、页头长说明、四项统计、清单两项统计卡、重复风险标签和无操作占位。状态写在开关旁；剩余空间和保留量在折叠行；任务总进度只画一次，队列内当前片跳转到顶部操作。异常数可直接跳到历史，不必翻完整个封面墙。禁用原因、资源让步、恢复告警、待实播、清理后果不是装饰，继续直接显示。
- **再复用**：`frontend/src/pages/Repairs.tsx`、`features/repair/{RepairCenter,RepairPolicy,RepairDialog}.tsx`、`features/compatibility/VideoCompatibility.tsx` 和各自 CSS 复用 Button、Modal、FilmCover、segments、Lumen 颜色和触控变量。普通用户仍走只读兼容清单；`FilmDetail` 仍调同一个确认框。详细检测参数收进原生 details；文件名仍可核对。`video-repair.ts` 统一队列与历史判定，备份仍可与历史交叉。批次筛选时数字随当前范围，清除确认明确说明影响所有批次。
- **平台能力优先**：原确认框的全局 Escape 回调捕获初始 submitting，提交中仍可关闭。换现有原生 dialog 封装，阻止提交中退出并把焦点还给触发按钮；保留唯一未预勾选的确认框。分段可用左右键、按钮可用 Enter。没有引入依赖、状态管理、额外 API 或新的设置。

## 351 · 失败任务清理备份

第二次 fetch 仍为 `b42061e0`。按追加要求只读参考相邻工作区的 351 草稿，没有修改该工作区。最初 Go 反例：failed/interrupted/cancelled + ready 只给 retry，rolled_back 给了 cleanup 但详情 `can_cleanup=false`。现在 `manager.go` 同一份 allowed_actions 驱动列表及详情，四种状态有 ready 才追加清理，保留重试；没有给 needs_attention 或待实播添加清理权限。

`pipeline.go` 对未替换目标核对原始身份和 SHA-256；回滚后 inode 可不同，仍核摘要。备份检查身份、私有性及摘要，删除意图前再检查正式路径；已安装成品仍走原全片验证。请求须版本匹配并明确确认，删除只针对本任务 original.bak。删除/同步错误后无法证实原备份仍在则记待核。成功记账为 cleaned/deleted，原片在位不会被误报为修复成功，重试保留。发布备份之后、替换之前取消不再绕过账本直接 unlink，改为保留待手动确认清理，可能继续占空间。未新增端点、未改变管理权限和同源校验。

## 验证与证据

Windows；浏览器使用 Playwright Chromium、Vite 实际产物、临时本机 Go 服务和中性合成视频，真实工具为 FFmpeg/ffprobe、mkvmerge 104。未连接生产。

| 检查 | 结果 |
| --- | --- |
| `cd frontend` 后 `npm run typecheck`、`npm test`、`npm run build` | 通过，313/313；含 ready 四态分组、保护和删除后消失 |
| `cd go` 后 `go test -count=1 ./internal/videorepair`、`go test -count=1 ./internal/wire -run 'Repair\|Cleanup\|Clear'`、`go vet ./internal/videorepair`、`GOOS=linux go test -c -o <临时路径> ./internal/videorepair` | 通过。351 用临时文件、SQLite、真实 Action 与 worker 验证四态清理、缺确认、摘要/身份变化、复核期间目标变化、删除结果不明及清表保护。Linux 仅交叉编译。 |
| `node tests/next_repair_browser.cjs` | 通过。真实启用、刷新、暂停/恢复领取、影片入口、预检确认、保留、恢复、手动清理、失败重试、权限、旧接口；路由夹具覆盖 PSI、硬解、预检加载/失败重试、混合跳过、空间提示和提交中 Escape 防护。 |
| `node tests/next_repair_clear_browser.cjs` | 通过。真实 clear 空库、缺确认和跨站拒绝；隔离快照覆盖队列分流、当前进度/ETA、暂停入口及取消确认、批次取消确认、异常跳转、方向键、351 失败清理取消/409/重试/载荷/处理中/删除后状态、343 清除及筛选清理。 |
| `node tests/next_compat_browser.cjs` | 通过。高危限定、搜索、封面加载、视图、重扫、普通用户只读与加载/空/错误状态。并发测试曾在图片解码前读取宽度，改为等待该封面 naturalWidth > 0 后验证。 |

[截图目录（24 张）](352-ponytail-redesign/)：桌面 [浅](352-ponytail-redesign/repairs-light-1440.png) / [深](352-ponytail-redesign/repairs-dark-1440.png)，平板 [浅](352-ponytail-redesign/repairs-tablet-light-768.png) / [深](352-ponytail-redesign/repairs-tablet-dark-768.png)，手机 [浅](352-ponytail-redesign/repairs-mobile-light-390.png) / [深](352-ponytail-redesign/repairs-mobile-dark-390.png)，[选择](352-ponytail-redesign/redesign-selected-light-1440.png)、[当前任务](352-ponytail-redesign/current-dark-390.png)、[清理确认](352-ponytail-redesign/failed-cleanup-dark-390.png)、[预检确认](352-ponytail-redesign/redesign-dialog-dark-390.png)、[加载](352-ponytail-redesign/preview-loading-light-1440.png)、[错误](352-ponytail-redesign/preview-error-light-1440.png)、[空态](352-ponytail-redesign/clear-empty-light-390.png)。另测 320 宽；脚本检查横向溢出、抽样文字对比度、键盘焦点与 44px 触控高度。全页截图中固定底栏位于首屏底部，不代表内容不可滚动。

**跳过 / 风险**：未部署、未推送、未用真实原片或 NAS；Windows 沙盒不证明 Linux/flock、fnOS 专有 ACL、断电恢复、VAAPI 或真实 PSI 效果。未做屏幕阅读器或实体手机测试。351 浏览器走模拟授权，真实文件清理由 Go 测试覆盖。仓库未找到独立命名的“460 清理”分支，保留现有 cleanup/clear 契约，不推断额外删除权限。现有快照分页上限、混合预检提交不一致、`retry_refresh` 后端执行分支缺口等见 [353 设计审计](353-repair-flow-ponytail.md)，本轮未按设计重写后端流程。
