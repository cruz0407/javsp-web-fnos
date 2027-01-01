# 340 · 简化无损修复确认框（一屏关键信息 + 单个确认）

> 基线：`origin/main` `69508c80`（开工前已 fetch 核对；含 333 修复中心与 337 403 修复）。独立 worktree `repair-dialog-simple`，仅本地提交，**未 push、未部署、未改生产原视频/凭据**。本次只改修复确认框前端、相关辅助/样式/测试与文案，未改任何 Go 代码、后端接口字段或修复引擎。

## 1. 改动前 / 改动后

| 区域 | 改动前（用户反馈：“搞太复杂了 好吗”） | 改动后（默认视图） |
| --- | --- | --- |
| 统计 | 5 张独立统计卡套在摘要卡内（`.repair-dialog-stat`，可修/跳过/可用/峰值/已保留），桌面与手机都占大片高度 | **一行紧凑摘要**：`可修复 6 个 · 源 35.9 GiB · 峰值 35.9 GiB · 可用 14.9 GiB`（仅在数值 `>0` 时追加 `跳过 N 个` / `已保留 X`）；无卡片套卡片 |
| 空间不足 | 与统计卡并列的告警段 | 保留一行简洁告警（`可用空间低于峰值估算，执行前会再次预检；空间不足时暂停批次。`），仍为 `role="alert"` |
| 帧率 | 大号 chip 直接显示内部 rational（如 `帧率 258993600000/8641839451`、`帧率 2997/100`），每组占一行卡片 | 转为人类可读 fps：`29.97 fps` / 派生近恒帧率显示 `≈29.97 fps`；按显示值合并（`≈29.97 fps · 6 个`，常见情况 1 行、最多两行），精确 rational 仅放 `title` 提示与后端分组；未知/非法/`0/0` 显示「未确认」 |
| 说明 | 整块「执行与备份策略」面板：调度长句、备份目录 `.javsp-repair/<任务ID>/`、`0700/0600`、不对外下载、整段告知，加可选实播说明 | 页头 1 行短句「无损重建时间戳，不重新编码、不改音频载荷；低优先级后台执行。」+ 1 行结果短句（自动删除模式说明成功后全片验证才删除、失败保留；保留模式说明成功或失败均保留原片备份）；备份位置/权限/调度细节收进默认折叠的 `<details>`「备份与调度细节」；`require_playback` 时保留一行可见提示 |
| 确认 | 2–3 个长勾选项（停播、备份策略、自动删除额外同意），分别控制按钮；自动删除模式 3 个框 | **1 个清晰勾选项**覆盖全部语义（停播/停下载/停整理 + 修复失败保留原片备份 + 成功后全片验证通过才自动删除临时备份且无法恢复；保留模式改用保留策略文案）；勾选前主按钮禁用，取消/关闭保留；提交错误提示保留 |
| 跳过项 | 每项套用 `.repair-job` 卡片样式（卡中有卡） | 紧凑行：片名/ID + 原因 + 「跳过」chip，无边框卡片 |
| 已有问题 | 无 | 顺手修正批量选择条提示「按精确帧率核对」→「核对帧率分组与磁盘峰值」，避免与展示口径冲突 |

相关文件：

- `frontend/src/features/repair/RepairDialog.tsx`：全新紧凑确认框结构（摘要行、fps 分组、短说明、折叠细节、单勾选）。
- `frontend/src/video-repair.ts`：
  - `rateFpsInfo` / `rateFpsLabel` / `groupPreviewRatesByDisplay`：仅显示层转 fps 并按显示值合并；保留原 `groupPreviewByRate` 精确分组。
  - `eligibleBytes` 计算可修项源大小。
  - `repairConfirmationFields(confirmed, autoDelete)`：单勾选 → 后端三布尔映射。
  - `repairConsentText(autoDelete)` 与精简后的 `repairDefaultNotice` / `repairRetainNotice` / `repairAutoDeleteConsent` / `repairRetainConsent`。
- `frontend/src/features/repair/repair.css`：删除统计卡/策略面板样式；新增摘要行、fps 行、折叠细节、紧凑跳过行；保留 Lumen 深浅色/珊瑚色 token、对比度、焦点、44px 触控（含移动端折叠 summary 44px）与减弱透明/高对比规则。
- `frontend/src/features/compatibility/VideoCompatibility.tsx`：仅 1 行提示文案更新。
- `frontend/tests/video-repair.test.ts`、`tests/next_repair_browser.cjs`：新增/更新 340 单测与真实浏览器断言。

## 2. 保留的安全与后端语义（逐项核对）

1. **后端契约字段完全等价**：`POST /api/library/video-repairs/batches` 仍发送 `request_id`、`preview_id`、`film_ids`、`order`、`schedule`、`policy_version` 与三个确认布尔：
   - `confirm_backup = confirmed`
   - `confirm_stopped = confirmed`
   - `confirm_auto_delete = autoDelete ? confirmed : false`
   - 自动删除模式（`preview.auto_delete_verified_backup === true`）：单勾选前三个布尔均不通过且按钮禁用；勾选后三个均为 `true`。
   - 保留模式：`confirm_backup`/`confirm_stopped` 为 `true`，`confirm_auto_delete` 为 `false`，与后端 `req.ConfirmAutoDelete != preview.AutoDelete` 校验一致（不会为 `false` 策略送 `true`，也不会绕过校验）。
   - 未勾选时按钮禁用，`submit()` 内再次检查 `canSubmit`；后端仍独立拒绝缺失/不匹配确认（Go wire 测试覆盖）。
2. **门禁/行为未变**：无损重建时间戳不重编码、不改音频载荷；失败/不确定保留原片备份；成功后全片验证通过才自动删除临时备份；`require_playback` 时删除仍需管理员实播确认；低优先级/单并发/权限/CSRF/幂等/版本冲突/预检过期/空间不足暂停批次/跳过项全部保持（未改后端与请求字段）。
3. **精确帧率不变**：后端仍按精确 rational 分组、按计划精确帧率重建；前端只改变显示，不参与任何修复参数。`groupPreviewByRate` 仍保留并单测验证 3 个 rational 不合并；`groupPreviewRatesByDisplay` 仅合并显示值并在 `title` 保留精确 rational 列表。
4. **无生产改动**：未改 Go、Docker、部署脚本、生产 NAS/原视频；未 push/部署。

## 3. 截图

目录：`docs/reports/340-repair-dialog-simplify/`（Chromium + 真实 Go 后端真实工具 + 隔离临时根与中性合成夹具；共 40 张，含既有修复中心回归截图与 340 新确认框截图）。

关键新图（确认框，1440×900 与 390×844，light/dark）：

| 场景 | 文件 |
| --- | --- |
| 真实预检（单条自动删除模式，默认未勾选、按钮禁用） | `redesign-dialog-light-1440.png`、`redesign-dialog-dark-1440.png`、`redesign-dialog-light-390.png`、`redesign-dialog-dark-390.png`、`redesign-dialog-light-320.png` |
| 340 压力场景（6 个可修：exact `2997/100`、`30000/1001` 与派生 `258993600000/8641839451`、`326919600000/10908326293` 合并为 `≈29.97 fps · 6 个`；源/峰值 35.9 GiB、可用 14.9 GiB、已保留 5.0 GiB；跳过 1 个；空间不足一行提示；需实播确认；单勾选） | `dialog-rich-light-1440.png`、`dialog-rich-dark-1440.png`、`dialog-rich-light-390.png`、`dialog-rich-dark-390.png` |

截图断言/实测结果：

- 默认视图 `.repair-dialog-stat` / `.repair-dialog-policy` 数量为 0；无旧统计卡/策略面板。
- 默认 `innerText` 不含 `2997/100`、`258993600000`、`326919600000` 等 raw rational；不含 `0700/0600`、`原片同卷受保护目录`（折叠细节展开后才出现）。
- 恰好 1 个确认 checkbox，且初始未勾选、主按钮禁用；勾选后启用、取消勾选后再次禁用。
- 1440/390/320 通过根文档与对话框横向溢出断言（含对话框内所有可见子元素边界必须落在对话框内），390 触控目标 ≥44px（checkbox 行、折叠 summary、按钮、关闭按钮）。
- light/dark 桌面与 390 通过对比度断言（标题说明、摘要行、告知行、勾选文字 ≥4.5）。
- PNG 尺寸核对：`dialog-rich-light/dark-1440.png` = 1440×900；`dialog-rich-light/dark-390.png` = 390×844。

> 目视复核限制：尝试用 `modlens` 读取新截图做视觉复核，但本机唯一已配置 provider 返回 429 配额耗尽；未擅自更改 modlens 配置/复用授权。因此本轮截图由 Chromium 渲染 + 上述 DOM/几何/对比度/触控断言核验，PNG 已保存供人工复核（见 §5 未验证项）。

## 4. 测试命令与结果（本机 Windows，Go 1.22.12 / Node 24.16.0 / ffmpeg 8.1.2 / mkvmerge v104 / Playwright Chromium）

| 命令 | 结果 |
| --- | --- |
| `cd frontend && npm test` | PASS（310 tests，含 340 新增：fps 显示/合并/未知态、精确分组保留、单勾选三布尔映射、同意文案语义） |
| `cd frontend && npm run typecheck` | PASS |
| `cd frontend && npm run build` | PASS（vite build；`javsp_web/web/assets/next/` 为 ignored 构建产物，仅本地重建） |
| `cd go && go test ./internal/wire -count=1` | PASS（39.991s；含 `TestVideoRepairAPIPermissionsCSRFAndClosedDefault`、`TestVideoRepairDefaultNoEnvUsesAdminPolicyAndAutoRoot`；确认权限/CSRF/缺失或错配 `confirm_*` 仍被后端拒绝、幂等重放等契约未变） |
| `JAVSP_GO_BIN=... PYTHON=python JAVSP_FFMPEG=... JAVSP_FFPROBE=... JAVSP_MKVMERGE=... NEXT_REPAIR_SCREENSHOTS=docs/reports/340-repair-dialog-simplify node tests/next_repair_browser.cjs` | PASS：真实 Go + 真实工具 + Chromium。覆盖真实预检确认框新布局、单勾选→请求字段（`waitForRequest` 断言 `confirm_backup/confirm_stopped/confirm_auto_delete`）、自动删除/保留模式真实批次提交成功、保留模式无自动删除文案、折叠技术细节默认隐藏/展开可见、失败重试、空间不足/跳过/6 条批量预览与批量请求载荷（隔离 route override，不改后端）、普通用户/旧 API/状态/焦点/触控/溢出/对比度/深浅色/平板/390/320 截图回归 |

## 5. 未验证项与边界

1. **目视截图复核**：本机 `modlens` 已配置 provider 配额耗尽（429），且按技能规则未擅自启用 pi 视觉复用；截图已生成并通过自动化布局/对比度/触控/溢出断言，但未做人工目视逐图复核。
2. **真实生产 NAS/Linux**：本机 Windows，无 Docker/WSL/VAAPI；真实 Linux 容器内备份目录/原子替换/低优先级/实播确认与 2h 长片仍按既有 324/333/337 报告在部署端/CI 验证。本次未改这些路径或 Go 代码。
3. **批量真实修复**：真实 Go 流程本轮执行的是单条自动删除/保留批次；6 条（多帧率）批量提交在浏览器测试中用隔离 preview/batch override 验证了确认框展示与请求载荷（6 个 `film_ids`、三布尔、`preview_id`、`request_id`），未在真实引擎上再跑一批 6 条完整修复（修复引擎/门禁未改，原有 `wire`/`videorepair` 契约测试覆盖单批次创建与幂等）。
4. **旧版本/其它浏览器**：仅 Chromium（Playwright）桌面/平板/手机视口；未在真实 iOS/Android、Firefox、Safari 实机验证。
5. **未推送/未部署**：仅本地 commit；未触碰生产 NAS/原视频/凭据。
