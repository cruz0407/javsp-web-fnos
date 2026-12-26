# 271 · 下载管理 / 光鸭联动修复报告（270 审计回补）

基线 `b7ea49b4`，独立 worktree `cruz0407/fix271-downloads`。只修改 JavSP 本地代码与测试，未访问 NAS、真实库、凭据或光鸭服务，未 push/部署。

## 修复清单（问题 → 改动文件:行号 → 测试/证据）

### H1 / UI P1 #1 · 解析 A 提交 B（选择与磁链错配）
- 改动：`frontend/src/features/downloads/MagnetManager.tsx:266-431`（解析请求序号、`magnetRef` 校验、`resolvedMagnet` 快照、解析中锁定输入、提交使用绑定磁链；未支持解析的直提回退也用原请求磁链）；`frontend/src/features/downloads/resolve.ts:183-187`（`resolutionStillCurrent`）。
- 测试：`frontend/tests/magnet-resolve.test.ts` 新增绑定/失配断言；`npm run typecheck`；`tests/next_magnet_downloads_browser.cjs` 通过。未新增 A→B 时序浏览器自动化，逻辑由请求序号+快照+锁定输入三层约束。

### H2 · 账本读取失败当空库覆盖历史
- 改动：`go/internal/dlmgr/service.go:376-473`（仅 `os.ErrNotExist` 初始化空账本；读取/解码/空文件进入只读故障态且不改内存/磁盘；`ensureJobsReadableLocked` 重读成功后恢复写；`saveJobsErrLocked` 返回错误）；`service.go:389`、`Settings()` 暴露 `ledger_error`；`types.go:101`/`frontend/src/features/downloads/pairing.ts:17`/`MagnetManager.tsx:200` 展示；`service.go:625-640`、`ClearJob/ClearJobs`、`RefreshJob/Retry/Cancel/Scrape` 故障期间拒绝写操作。
- 测试：`go/internal/dlmgr/audit270_test.go` 的 `TestAudit270LedgerReadFailureIsReadOnlyAndRecovers`、`TestAudit270LedgerDecodeFailurePreservesFile`（故障期间账本字节不变、远端 create 为 0、恢复后保留历史）。

### H3 · 保存失败报成功 / 刮削标记未落盘仍提交
- 改动：`go/internal/dlmgr/service.go:625-874`（创建前先落盘 `creating` 意图；意图写失败直接返回 503 且不调用远端；最终落盘失败不报成功，返回「同步待恢复」+ 对账标识并回滚到意图；`reconcileCreatingJob` 在轮询/刷新时用同一幂等键对账，避免重复远端作业）；`service.go:799-874` 最终 ID 冲突隔离（`RemoteID`）；`scrape.go:469-475`、`scrape.go:532-538` 提交标记落盘失败时回滚并停止 `SubmitScan`；`applyScrapeResult` 保存失败返回错误并保留已提交标记；`types.go:38`/`332` 增加 `creating` 中文阶段。
- 测试：`audit270_test.go` `TestAudit270CreatePersistsIntentBeforeRemoteAndReportsSaveFailure` 三个子例（意图写失败不触达远端；最终写失败返回同步待恢复且重启后同幂等键对账仅 1 个远端作业；刮削标记写失败 scanCount=0，恢复后只提交一次）。

### H4 · 重试在途可清除 / 空成功
- 改动：`go/internal/dlmgr/service.go:1077-1201`（重试/取消发请求前登记 `inflight` 并递增代次；响应校验记录实例、代次、服务身份，变更/丢失返回 409，不返回空作业）；`service.go:1351-1482`（单清/批清跳过在途并给中文原因；清档递增代次）；`service.go:985-1070`、`1250-1335`、`1489-1620`（刷新/轮询代次与在途校验）；前端 `MagnetManager.tsx:575-611` 改为每作业独立 `busyRef` 集合，防止跨卡片提前解锁。
- 测试：`audit270_test.go` `TestAudit270RetryInflightBlocksClear`（远端重试暂停时单清 409、批清跳过且记录未删，放行后返回完整作业且状态 downloading）。

### H5 · 换服务后误复用旧服务作业
- 改动：`go/internal/dlmgr/types.go:82,229-248,311-315`（配置/作业持久化 `service_identity`、作业 `remote_id`、公开 `service_mismatch`/`unowned`）；`service.go:239-265`（稳定服务身份、归属判断）；`pair.go:311-319` + `client.go:191-197`（配对批准保存服务身份，优先服务返回 ID，否则规范化 URL）；`service.go:688-703`（幂等键含服务身份且跳过非本服务/未确认归属记录）；`service.go:985-1201,1268-1335,1489-1620`（轮询/刷新/重试/取消/刮削隔离）；`service.go:1351-1371` 允许显式归档外来/未确认归属记录；`types.go`/`service.go:803-874` 处理两个服务复用相同远端 job id 的本地记录隔离；`frontend/src/features/downloads/jobs.ts:12-36`、`MagnetManager.tsx:551` 展示并允许清除归档。
- 测试：`audit270_test.go` `TestAudit270ServiceSwitchIsolatesOldJobs`（B 创建计数=1、旧作业刷新/重试 409、B 不轮询旧 ID、可归档）、`TestAudit270ServiceSwitchHandlesReusedRemoteJobID`、`TestAudit270SameServiceReconnectReusesJobs`（同服务重连继续去重/对账）。

### M1 · 文件集合换序幂等键不同
- 改动：`go/internal/dlmgr/types.go:657-690`（`canonicalSelection` 在副本上排序 indexes/names；`serviceIdempotencyKey` 绑定服务身份并排序；保留旧 `idempotencyKey` 算法并在 `CreateJob` 同时匹配已存旧键）。
- 测试：`audit270_test.go` `TestAudit270IdempotencyKeySortsSelectionSet`（`[2,1]`/`[1,2]` 与 names 换序均本地复用，远端 create=2）。

### M2 · 手动刮削遇稳定窗返回成功但未排队
- 改动：`go/internal/dlmgr/types.go:214-217,281`（`ScrapeState.ManualPending`）；`scrape.go:17,167,435-475,498-538`（手动稳定窗/aria2 门禁持久化 `manual_pending` 与「尚未提交刮削…」提示；即使 auto_scrape 关闭也由后续轮询接续提交；硬错误/提交成功清除）；`frontend/src/features/downloads/MagnetManager.tsx:44-47,590-602` 展示真实提示。
- 测试：`audit270_test.go` `TestAudit270ManualScrapePendingAcrossStabilityWindow`（重启后意图仍在，稳定窗过后自动提交一次）。

### M3 · 失败作业对账先报错后确认缺失仍无法清除
- 改动：`go/internal/dlmgr/scrape.go:360-376`（`failed` 作业确认 `missing` 后结束为 `scrape_failed`，不再停留 `needs_review`；真实 `conflict` 分支仍保持待核对）。
- 测试：`audit270_test.go` `TestAudit270FailedJobMissingLookupEndsReconciliation`（首次 lookup 报错→`needs_review`，第二次 missing→`scrape_failed` 且可清除）。

### M4 · 超过 1000 条批量清除失败
- 改动：`frontend/src/features/downloads/jobs.ts:8,53-66`（`MAX_CLEAR_BATCH=1000`、`chunkIds`）；`MagnetManager.tsx:615-661`（按确认时 ID 快照分批请求，汇总成功/跳过/失败及原因，不使用省略 IDs）；后端既有 1000 上限保留。
- 测试：`frontend/tests/jobs.test.ts` `bulk clear id snapshots...`（2001 条拆 1000/1000/1，集合完整）。

### M5 · 已连接但停用仍展示提交入口
- 改动：`frontend/src/features/downloads/pairing.ts:23-34`（`magnetEntryState` 区分 `disconnected/disabled/ready`，`canSubmitMagnet` 同时要求 connected+enabled）；`MagnetManager.tsx:266,435,531-534` 停用态入口显示「下载管理已关闭」及恢复说明；`MagnetManager.tsx:234,143-151,196-200` 设置表单增加启用开关并随 PUT 发送 `enabled`，收起态/状态行提示已停用。
- 测试：`frontend/tests/magnet-pairing.test.ts` 增加 connected+enabled=false 与状态枚举断言；后端原有禁用拒绝不变。

### 逻辑 05 · 下载列表慢响应把已取消作业写回 downloading
- 改动：`go/internal/dlmgr/service.go:985-1070`（单刷捕获实例/代次/身份并在应用前校验）、`1250-1335`（列表 active 刷新同形）、`1489-1620`（后台轮询同形）；取消/重试在发请求前递增代次；清除递增代次；在途操作期间丢弃旧 GET；过期错误响应也不写回 `PollError`。
- 测试：`audit270_test.go` `TestAudit270LateGetCannotRollbackCancel` 三个子例（active-list / single-refresh / poll-once）均断言取消后内存与重启后均为 `cancelled`。

### UI P2 #4 · 跨卡片操作提前解锁
- 改动：`frontend/src/features/downloads/MagnetManager.tsx:575-611,678`（`busyRef` + `busyIds` 每作业独立 pending；同一作业未返回前重复点击直接忽略；仅对应 finally 释放自己的 ID；批量清除按钮在任一作业在途时禁用）。
- 测试：`npm run typecheck`；现有下载浏览器回归通过。未新增跨卡片延迟浏览器自动化。

### UI P3 · 无权限刷新请求 `/null`
- 改动：`frontend/src/pages/Downloads.tsx:95`（`forbidden` 与 settings/magnet 同样显示「返回下载任务」，不再绑定禁用的 `downloads.refetch`）。
- 测试：`npm run typecheck`；现有下载浏览器回归通过。未新增 operator 路由浏览器自动化。

## 共享文件 / 协调项
- 未修改 `go/internal/wire/**`、`go/internal/tasks/jsonstore.go`、`javsp_web/**`、`taskscan`、预设编辑页。
- 全部 Go 改动位于 `go/internal/dlmgr/{types,service,scrape,pair,client}.go` 与 `dlmgr_test.go`、新增 `audit270_test.go`。
- 前端改动位于 `frontend/src/features/downloads/{MagnetManager,resolve,pairing,jobs}.ts(x)`、`frontend/src/pages/Downloads.tsx` 及三个前端测试文件；`Downloads.tsx` 属公共下载页，仅 1 行 hunk（P3），便于协调者合并。

## 验证记录
- `go test ./internal/dlmgr/... ./internal/wire/...`（Go 1.24.5，`GOPROXY=off GOTOOLCHAIN=local`）：`ok javsp-go/internal/dlmgr`、`ok javsp-go/internal/wire`（包含新增 11 组 `TestAudit270*` 行为测试与原有回归）。
- 前端 `npm ci --offline --no-audit --no-fund`（本 worktree，80 包）；`npm run typecheck` 通过；`npm test` 272/272 通过（新增 3 个测试）。
- `npm run build`（产物在忽略目录 `javsp_web/web/assets/next/`）后运行 `node tests/next_magnet_downloads_browser.cjs`：desktop/mobile 均通过既有下载管理浏览器回归（配对/断开/解析选择/提交/轮询/清除确认等）。
- 未运行：新增 A→B 解析时序、跨卡片延迟按钮、operator 无权限页的专门浏览器自动化（本轮以单元/源码约束和现有浏览器回归覆盖）；未运行真实光鸭服务/真实 NAS/真实凭据/生产数据测试；未执行 go race（环境无 CGO/gcc，与审计记录一致）。

## 剩余未验证 / 缺口
- 上述 P1/P2#4/P3/M5 的新增前端交互没有独立 Playwright 脚本，仍建议在合并后补一轮针对 @390 的浏览器断言或由 UI worker 统一补。
- H3 的「同一幂等键对账」依赖远端 `/api/integration/jobs` 对同一 `idempotency_key` 返回 `deduplicated=true` 且返回同一 job_id（既有契约与 mock 测试已覆盖；真实光鸭未访问验证）。
- 未验证高并发下真实跨进程锁/断电场景；逻辑 05 覆盖进程内代次竞争。
