# 发现页验证提示修复（MissAV / JavDB 自动挑战与人工入口）

- 工作区：`turban`（分支 `cruz0407/turban`，基线 `bd5d7eb7`，与生产半 Go 基线一致）
- 范围：只改发现页榜单挑战后的状态呈现与验证轮次错误清理（Go `discovery`/`verif` + Python 对等 + 前端 `discovery` 视图）。未改站点请求头/传输/Cookie 链路，未新增验证规避，未访问外站/NAS/凭据，未部署。
- 生产事实（协调者在生产 8090 亲查，作为本修复的输入）：MissAV 与 JavDB 首次「更新榜单」后台均报告 403 且 `auto=true`；JavDB 自动验证完成；MissAV 单次刷新最终 `expired/timeout`；MissAV `phase=opening, viewable=true, needs_interaction=false` 时线上错误出现人工入口。
- 诚实边界：本任务没有捕获两站上游原始响应，因此不把 403 归因于代理、Cookie 或站点策略；只依据代码分类逻辑与本机脱敏夹具复现。下述「刷新进行中再次刷新」与「旧快照取消本轮」两个竞态仅是本机复现，**不归因**于本次生产的单次刷新超时。

## 1. 挑战分类核对（未发现误判，未改判定）

- 生产路由链：`go/internal/wire/discovery.go:121-142` `Rankings()` → `RankingCache.Get` → 仅 `error_code=="challenge"` 才 `Attach`，仅 `refresh=true && admin` 才 `MaybeAutoVerify`。普通读取不会触发会话。
- 挑战只来自 `go/internal/discovery/challenge.go:148-187`（`ResponseProblem`：HTTP 403 + `cf-mitigated: challenge` 或 403 页面命中标记）与 `go/internal/discovery/client.go:374-389`（200 页面命中标记）。
- 标记表（`challenge.go:19`）刻意不含 `/cdn-cgi/challenge-platform/`：用本机录制页 `tests/fixtures/site-adapt/javdb-detail-ION-020.html`、`javdb-search-ION-020.html` 验证 `IsChallengePage=false`（新增单测 `TestRecordedJavDBPagesAreNotMisjudgedAsChallenges`）。普通页不会被误判为挑战。
- 两站首次刷新 403 属于真实站点挑战分类（`auto=true` 是后端对「管理员刷新遇到 challenge」的正常回应）；未按站点硬编码忽略挑战。

## 2. 根因

### 2.1 同轮旧挑战错误残留（分页源 MissAV/JavLibrary；JavDB 非分页不受影响）

- 位置（修复前）：`go/internal/discovery/verification.go:468` `notBefore := rec.StartedClock` → `go/internal/discovery/ranking.go:619-652` `ImportVerified` 分页分支 → `ranking.go:822-843` `clearSupersededFailure` 仅在 `last_attempt <= StartedClock` 时清错误。
- 条件：自动验证仍在 `opening` 时用户再次点击「更新榜单」，`Get(refresh=true)` 加入同一会话并把 `last_attempt` 写到验证开始之后；浏览器随后成功回读并导入时，因 `last_attempt > StartedClock` 而保留旧 `error_code=challenge`。之后 `Get` 的非刷新读取（`ranking.go:301-334`）在快照有效期内持续返回 `error_code=challenge/stale=true`，`Attach` 又挂上 `verification.available`，下一次刷新再 `Begin` 出新会话。
- 修复前本地复现（Go，`fake` 后端 + 脱敏页面，无网络/浏览器/凭据）：
  - `refresh#1 error_code=challenge auto=true registers=1`
  - `record state=verifying phase=opening viewable=true needs_interaction=false`
  - `refresh#2` 加入同一会话 `registers=1`；自动完成后 `state=done import_scope=first_page error_code=partial error=仅恢复首页，第 2 页续取未完成`
  - 非刷新读取仍为 `error_code=challenge error=MissAV 返回 HTTP 403（Cloudflare 人机验证，未自动绕过） stale=true verification={available:true,...}`
  - 再刷新：`registers=2`（新会话）
  - 同流程 JavDB（非分页）`import_scope=full` 后 `error_code=''` —— 与生产「JavDB 自动完成、MissAV 反复」一致。
- Python 对等缺陷：`javsp_web/discovery.py` `import_verified` 对分页源写 first_page 快照时从不清理 complete entry 的旧 `error/error_code`。

### 2.2 自动处理中错误暴露人工入口

- 位置：`frontend/src/features/discovery/VerificationNotice.tsx:367-368`（修复前）「在验证中心打开」只看 `viewable && session_id && !terminal`，未看 `needs_interaction`。
- 后端语义（未改）：`go/internal/browser/manager.go:489-505` `viewable` 含 `opening`（远程窗口可观看），`manager.go:516` `needs_interaction` 仅 `phase=waiting`；Python `javsp_web/browser_manager.py:595-600/626` 同义。因此 MissAV `opening/viewable=true/needs_interaction=false` 是正常自动状态，线上却出现了人工入口。
- 自动弹窗本身未误触发：`frontend/src/features/manual-verification/model.ts:287-298` 的 `autoPromptSession` 只在 `needs_interaction=true` 时弹；自动 `opening` 不会打开验证中心。

### 2.3 修复前另一处本地复现（不归因于本次超时）：旧快照会取消新一轮自动验证

- 位置：`frontend/src/features/discovery/recovery.ts` `settleRankingVerification` 只看「当前显示的板没有 error」，不核对轮次时间；`frontend/src/pages/Explore.tsx:221-228` 在快照视图（旧的 `import_origin=verification` 首页快照）会对本轮刚记住的 wait 发 `DELETE /verification/{id}`。
- 修复前本地断言：wait `started_at=12:00:10`、屏幕快照 `imported_at=11:50:00` → `{"settled":true,"removed":["op-current"],"stored":""}`（自动验证被立即取消）。

### 2.4 超时终态呈现（对应生产 MissAV 单次超时）

- 生产终态 `expired/timeout` 时后端保留旧榜与真实 challenge（见新回归）；修复前前端在 `outcome` 已为超时后，blocking/inline 提示头仍以 `auto=true` 宣称「正在自动尝试通过」/「正在等待浏览器自动通过」，与实际终态不符。

## 3. 修复

### Go（`go/internal/discovery`）

- `verification.go`：`VerificationRecord.LastReadAt` + `noteRead`/`lastRead` 记录本轮最后一次成功取回页面的时刻（首页 payload、空壳重读、每个续取页）；`completeWithImporter` 用 `lastRead` 作为 `pageReadAt` 传入导入；`import_scope` 采用缓存返回的实际写入范围。
- `ranking.go`：`ImportVerified` / `ImportVerifiedBoard` 增加 `pageReadAt` 参数：
  - 同轮失败（`last_attempt <= pageReadAt`）在分页快照导入时清除（`clearSupersededFailure`，并改为 `fileLock` 下读写）；
  - 真正更新轮次的失败（`last_attempt > pageReadAt`）不被覆盖：分页完整板降级写独立首页快照、完整板保留新失败；非分页恢复板把新失败带回归属条目（`carryNewerFailure`）。
- 挑战判定、请求/传输/Cookie 链路未改。

### Python 对等（`javsp_web/discovery.py`、`discovery_api.py`）

- 同一 `page_read_at` 语义：`_complete_verification` 在收到本轮页面与每个续取页时记 `last_read_at`；`import_verified`/`import_verified_board` 新增 `page_read_at`，实现 `_stored_failure/_failure_outranks_read/_clear_superseded_failure`；`import_scope` 取缓存返回的写入范围。

### 前端

- `VerificationNotice.tsx`：人工入口改为 `needs_interaction && session_id && !terminalNow`；自动进度文案仅在自动尝试仍进行时显示（`autoRunning`），超时/失败/取消后改由终态结果文案如实展示；保留「重新验证」与显式「人工接管验证」路径。
- `recovery.ts`：新增 `boardOutdatesWait`——只有时间戳不早于 wait 开始的板才能结清 wait；`settleRankingVerification` 支持 `keepId`，当前响应仍引用的自动操作不会被结清。
- `Explore.tsx`：结清 wait 时传入完整查询中仍引用的自动操作 `id`。

## 4. 回归与证据（全部本机，脱敏夹具，无外站/凭据）

- Go：`go test ./...` 全绿。新增/更新：
  - `go/internal/discovery/verification_test.go`：`TestImportVerifiedClearsSameRoundFailureAndKeepsNewerRoundFailure`、`TestImportVerifiedBoardKeepsNewerRoundFailure`、`TestImportVerifiedBoardClearsSameRoundFailure`
  - `go/internal/discovery/challenge_markers_test.go`：`TestRecordedJavDBPagesAreNotMisjudgedAsChallenges`
  - `go/internal/wire/discover_verify_flow_test.go`（`fake` 后端，全部 Read/Fetch/FetchMore 均打桩，无网络）：
    - `TestMissavAutoChallengeRestoreClearsSameRoundFailure`（首刷 challenge+auto、opening 时 `viewable=true/needs_interaction=false`、重复刷新同会话、完成后旧错误清除、首页快照存在、partial 提示保留）
    - `TestJavdbAutoChallengeRestoreReplacesBoard`
    - `TestMissavAutoChallengeTimeoutKeepsOldBoardHonestly`（`expired/timeout`、旧榜保留、challenge 如实保留、无快照、普通读取不开会话、重试新会话）
    - `TestNonChallengeFailuresNeverOfferVerification`（rate_limit/login/offline/parse/forbidden/unavailable 不挂 verification、不启动会话）
- Python：`pytest tests/test_discovery_verification.py -q` → `27 passed, 15 subtests passed`；连带 `test_discovery_priority/test_discovery_subscriptions/test_ranking_snapshot_toggle/test_manual_browser_session/test_page_problem` → `124 passed, 51 subtests passed`。新增：同轮/新轮失败清理、分页完整板新失败降级快照、MissAV 自动首个首页恢复清错、MissAV 自动超时保留旧榜与重试路径。
- 前端：`npm run typecheck` 通过；`npm test` → `205 passed`（新增/更新 `manual-verification-recovery.test.ts` 旧快照不得取消本轮、`keepId`；`171-f-discovery.test.ts` 补齐轮次时间戳）。
- 真实浏览器（Playwright Chromium，本机 Python FastAPI + 真实前端构建产物 + 脱敏夹具 `tests/discovery_verify_prompt_fixture.py`）：
  - 新增 `frontend/tests/discovery-verify-prompt.browser.cjs`，对 MissAV、JavDB、JavLibrary 三站分别回归：自动 opening（仅进度+取消、无人工入口、无弹窗、重复刷新同会话、取消后旧榜保留）、自动 timeout（如实展示超时、无自动进行中文案、重新验证入口、旧榜保留）、自动恢复（JavDB 换整板；分页源写入首页快照并保留 partial 提示）、JavLibrary 人工等待（`needs_interaction=true` 才出人工入口并弹验证中心）、普通网络失败（不触发验证、不开会话、保留旧榜）、正常刷新与三站切榜（无提示残留、零会话）。断言 `scopes.length` 为会话创建次数。截图见 `docs/previews/discovery-verify-prompt/`。
  - 既有 `node tests/discovery-verification.browser.cjs` 通过。

## 5. 未做/待生产复验

- 未部署、未访问 NAS/外站/凭据：生产 8090 的 MissAV 单次超时与两站自动链需部署后复验（本机无法复现生产的真实上游时序）。
- 生产超时后仍保留旧榜与 challenge 状态（本修复保证如实展示、旧错不残留于已恢复轮次）；若需缩短 300s 验证等待或调整自动兜底预算，属于后续产品决策，本次未改时间常量。