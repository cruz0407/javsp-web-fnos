# 171-F：发现页验证恢复与共享桌面（v2 计划）

基线 `bc9cce4e81a14e62c819506005b4dae2c289ab7b`，分支 `feat/171-F-ui`。只推候选，未合 main/latest，未部署，未触碰 NAS/生产数据。

## 提交

| 提交 | 内容 |
|---|---|
| `8b641b4d2083cac321ca022caa00275ce07d253c` | 测试先行：操作关联/分页等待/重复提交/阶段与终态单测，发现页与桌面浏览器场景 |
| `8d7f9ec26c566e467d22e2fb352e531539b22706` | 实现：操作 ID + 来源/周期/页码关联、取消过时请求并只刷新正确查询、渲染后成功、切榜/取消/迟到保护、共享 viewer、真实首帧、阶段与后端终态 |
| 本文件所在提交 | 证据、截图与未验记录 |

## 改动范围

- `frontend/src/features/discovery/recovery.ts`：`VerificationOperation`（`id`、`operation_id`、来源、周期、页码、起始时间、可选版本/导入范围）；等待按 `${source}:${period}:${page}` 存储并兼容旧 `{id}` 记录；`recordMatchesOperation`、`boardMatchesOperation`（只接受无错误、来源/周期/页码一致、操作 ID 或验证后新导入时间、且有有效条目的新版本）、`startRankingVerificationOnce`（同标签单飞 + 跨标签 `navigator.locks`/本地锁 + 存储复用，杜绝重复 POST）、跨标签 `BroadcastChannel` 的等待/完成/取消通知、`settleRankingVerification` 只清理对应页码一次。
- `frontend/src/features/discovery/VerificationNotice.tsx`：轮询按记录与当前操作核对；终态按后端 `state`/`terminal_reason`/`error` 展示具体原因（停滞、连接、登录、空页、启动失败、超时、取消等）；404 记录清理显示“未知，请确认榜单”，不伪造成功或失败；取消先本地抑制迟到 done，再 DELETE 并通知其他标签；重复点击/双标签复用同一操作；状态文案区分排队、启动、打开/连接、站点等待、恢复榜单、完成与失败；自动/显式入口只在后端 `viewable` 时给“在验证中心打开”。
- `frontend/src/pages/Explore.tsx`：`recoverBoard` 先取消该榜单两条查询与旧刷新请求，再按当前视图与 `import_scope` 只刷新正确查询一次；只有 `active` 匹配本轮操作、DOM 中已渲染 `.poster-card` 且首条目代码出现在渲染容器内，且经过一次 `requestAnimationFrame` 后才显示 `.rank-verification-success`；失败/不匹配时保留旧榜、标“旧缓存”并提供手动“重试刷新”；完整榜查看期间若本轮只写入首页快照，显示“查看本轮首页快照”入口，不强行改快照开关；刷新 mutation 用代次校验阻止旧响应覆盖新视图；保留 JavLibrary 快照关闭与 DMM 月份选择。
- `frontend/src/features/manual-verification/model.ts`：解析 v2 会话字段 `phase/viewable/needs_interaction/stage_started_at/phase_deadline/total_deadline/terminal_reason/terminal_at/operation_id/source/period/page`；`auto_prompt` 只由后端显式 `needs_interaction=true` 触发；`sessionViewable` 管显式查看；`hasActionableSessions` 只看 `needs_interaction`；终态事件来自后端 `phase/terminal_reason`，普通行消失不再推断 `ended`（截止时间到期仍按显式 `expires_at` 记 `expired`）。
- `frontend/src/features/manual-verification/viewer.ts` + `ManualDesktopFrame.tsx`：窗口内单 viewer 槽位 + 跨标签 localStorage/BroadcastChannel 单连接抢占；被抢占标签页卸载 iframe 并提示，可在本标签重新接管；同源校验会话 ID；HEAD 探测 noVNC 资源；真实首帧通过轮询同源 iframe 内 canvas 像素（`drawImage` + `getImageData` 非全零），`iframe onLoad` 只进入“连接”，canvas 尚未绘制时保持“已连接，等待首帧”，不可读取像素时不宣布就绪；检测 noVNC 失败/断开文案；默认慢提示 20s。
- `frontend/src/features/manual-verification/ManualVerificationCenter.tsx` / `ManualSessionList.tsx` / `ManualVerificationButton.tsx`：显式后端 `needs_interaction=true` 才自动弹窗（每个会话一次，已最小化不重复弹）；显式查看只按 `viewable` 挂载 viewer；排队/启动/打开等阶段只显示占位，不给假桌面；短期终态行与事件按后端原因显示，失败/过期保留原因；事件/终态在无活动会话时仍可由角标打开查看。
- `frontend/src/features/task/ManualVerification.tsx` / `manual-verification.ts`：任务面板改用共享 `ManualDesktopFrame`（不再裸 iframe），显式打开只在 `viewable` 时；终态原因来自后端；终态出现或会话消失各只刷新一次任务；跳过仍保留。

## 红测与验收测试

先写并运行测试。实现前 `frontend/tests/171-f-discovery.test.ts` 因 `recovery.ts` 缺少 `boardMatchesOperation` 等新导出直接失败；新增发现页/桌面浏览器场景在旧 Explore、旧中心与旧任务面板上均无法通过新断言。

最终验证命令与结果（均在最后一次编辑后重跑）：

| 命令 | 结果 |
|---|---|
| `cd frontend && npm run typecheck` | 通过 |
| `cd frontend && npm test` | 168 项全部通过（`171-f-discovery.test.ts` 8 项 + 既有手动验证/快照等） |
| `cd frontend && npm run build` | 通过（写入被 gitignore 的 `javsp_web/web/assets/next/`） |
| `cd frontend && node tests/171-f-desktop.browser.cjs` | 通过：阶段/自动弹窗/显式 viewable/真实首帧/移动端/双标签单 viewer/共享任务面板/重连/终态原因 |
| `cd frontend && PYTHON=python node tests/171-f-discovery.browser.cjs` | 通过：桌面与手机成功渲染、迟到旧响应、旧缓存不假成功、切榜迟到、取消后迟到 done、双标签只提交一次 |
| `cd frontend && PYTHON=python node tests/discovery-verification.browser.cjs` | 通过（当前后端兼容路径） |
| `cd frontend && node tests/manual-verification.browser.cjs` | 6 组通过 |
| `cd frontend && PYTHON=python node tests/ranking-snapshot-toggle.browser.cjs` | 桌面/手机通过（JavLibrary 快照关闭保留） |
| `cd frontend && PYTHON=python node tests/monthly-ranking.browser.cjs` | 桌面/手机通过（DMM 月份选择保留） |
| `cd frontend && PYTHON=python node tests/javlibrary-fallback.browser.cjs` | 桌面/手机通过（旧缓存标记与重试保留） |
| `cd frontend && PYTHON=python node tests/discovery-tabs.browser.cjs` | 桌面/手机通过 |

注：本机环境变量 `PYTHON` 指向不存在的旧解释器路径，浏览器测试通过 `PYTHON=python` 使用系统 Python 3.12。

## 六步前端证据

发现页浏览器测试在 HTTP API 边界使用隔离 mock，驱动真实 React 页面；`docs/previews/171-F/six-steps.json` 记录时间戳（毫秒）与断言：

1. **人工完成**：mock 状态切到 `state=done`，前端状态轮询观察到该终态（`1-backend-terminal-done`）。
2. **同浏览器后续请求带有效会话**：测试上下文预置 HttpOnly 测试 Cookie；恢复请求头携带该 Cookie 才计入 `cookieSeen`（`2-same-browser-cookie-on-recovery=true`）。
3. **原榜响应有效**：恢复请求返回 `source/period/page/operation_id` 一致、无错误、有新条目的新版本（`3-board-response-valid`）。
4. **解析写入本轮**：由 mock 后端在响应前写入本轮版本（`4-round-version-written`）；真实解析/写入链路由 B2/C 的真实隔离 Docker 用例验证。
5. **发现 API 返回对应版本**：前端只接受与本轮操作 ID、来源、周期、页码一致且 `imported_at` 新于操作的榜单（`5-api-version-matched`）。
6. **前端渲染本轮标记**：先确认 `ROUND-171` 条目出现在 DOM，再出现 `.rank-verification-success`；桌面时间戳 渲染 `...723` → 成功 `...725`，手机 渲染 `...874` → 成功 `...876`；恢复查询计数 `recoveryRequests=1`、提交计数 `posts=1`（`docs/previews/171-F/six-steps.json`）。

截图（1440×900 与 390×844）：

- `docs/previews/171-F/desktop-rendered.png`、`mobile-rendered.png`：本轮新条目渲染后成功态。
- `docs/previews/171-F/desktop-phase-first-frame.png`：阶段列表与真实首帧。
- `docs/previews/171-F/mobile-first-frame.png`：手机首帧与共享桌面。
- `docs/previews/171-F/desktop-two-tabs.png`：双标签抢占后仅一个连接。
- `docs/previews/171-F/desktop-shared-viewer.png`：任务面板共享 viewer 与重连。

## 无 E 接线 diff

沿用 `Layout` 已挂载的 `ManualVerificationCenter` 与现有 `ManualVerificationButton`/`ManualVerificationPanel` 挂载点；未修改 `main.tsx`、`server.py`、全局 CSS。共享 viewer 已在 `ManualVerificationCenter` 与任务面板内部完成切换，不需要 `server.py`/`main.tsx` 额外接线。

## 未验证 / 边界

- **真实 NAS 容器与真实站点**：未部署、未在真实 f101w/JavDB 页面做人工点击与真实 noVNC 首帧测量；首帧检测在隔离 fixture（同源 canvas）与浏览器场景验证，真实 noVNC 若改用 WebGL 或不同状态 DOM，需要按实际页面再核对 `canvasPainted`/状态文本选择器。
- **真实后端 v2 字段联调**：当前工作区后端仍为基线 `bc9cce4e`。F 代码对 v2 字段（`operation_id`/`page`/`import_scope`/`phase`/`viewable`/`needs_interaction`/`terminal_reason`）已按冻结接口实现并做旧字段兼容，但未与 B1/B2 实际提交联调；真实 B2 必须返回可区分的本轮版本标识或新于操作起始的 `imported_at`/`import_scope`，否则前端会按“未确认”保留旧榜而不假成功。
- **JavLibrary 快照关闭下的验证写入**：保留关闭行为并由既有快照测试覆盖；当验证只写首页快照且当前关闭快照时，代码走“查看本轮首页快照”手动入口，但未新增专门浏览器场景断言该分支。
- **跨浏览器/跨进程双标签**：在 Chromium 同浏览器上下文双页面验证 localStorage + BroadcastChannel 抢占；未验证不同浏览器/隐私模式或网络分区下的租约过期恢复。
- **真实解析写入与同浏览器 Cookie 生效**：属 B2/C 的六步真实链路；本路证据明确为前端边界 mock 的步骤 1–5 与真实渲染步骤 6。
