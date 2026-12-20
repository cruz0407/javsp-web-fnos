# 230 · 返工记录：完成下载后不因重启静默漏刮（稳定作业 ID + 持久任务对账）

- 初版基线：JavSP `cruz0407/conger @ 30cf4447`；光鸭 `cruz0407/guangyapan-integration-jobs @ 1fd1a3f`（本返工**未改光鸭**，仅本地 JavSP 修复）。首批合入 `a003826a` 后已在 conger 重放，当前 SHA 见 `231-batch2-premerge-reverify.md`。
- 初版修复提交：`51759c4a`（重放后的当前 SHA 见 231 记录）。未推送、未合并、未部署、未接触 NAS/真实账号；未混入首批。
- 根因（229 §6.5）：旧实现启动加载时把持久化的 `scrape.status=submitting` 直接改成 `submitted`，因此“标记已写、扫描任务未落库”的崩溃窗口会永久漏刮且无提示；同时旧 `SubmitExternalScan` 只按作用域复用**活动**任务，无法识别已完成/部分接受/冲突的持久任务。

## 1. 修复设计

### 1.1 持久任务对账（taskscan + tasks.db）
- 新增 `tasks.FindByExternalRef(ctx, ref)`：按 `payload.external_ref` 查询**所有状态**（queued/running/succeeded/failed/cancelled）的持久任务，不依赖活动路径。
- `tasks` 表新增部分唯一索引：`tasks_external_ref ON tasks(json_extract(payload,'$.external_ref')) WHERE external_ref 非空`，从数据库层阻止同源重复任务（跨进程竞争时第二个写入失败后改走对账）。
- 重写 `taskscan.External` API：
  - `LookupExternalScan(ctx, externalRef, files)`：只对账不创建，返回 `missing | reused | conflict`，`reused` 需文件集合完全一致；不一致或同源多任务/非扫描任务返回 `conflict` 并带已有任务 ID/状态/原因。
  - `SubmitExternalScan(ctx, externalRef, files, presetID)`：同一 `queueMu` 临界区内先对账；`reused` 直接返回原任务 ID（跨重启/已完成均可接续）；`conflict` 不重复创建；仅 `missing` 时才持久化一个新扫描任务（带 `external_ref`、`input_files`、`skip_scraped=true`、`preset_id`），写入失败（含唯一索引竞争）后再对账分类。
- 稳定标识：`external_ref = 下载作业 job_id`；文件清单为映射后、门禁校验通过的真实文件绝对路径集合（与顺序无关比较）。

### 1.2 JavSP 调度侧（dlmgr）
- 不再在加载时清掉/改写 `submitting`；保留 `submitting` 标记（含 `external_ref` 与已校验文件清单），重启/轮询/手动恢复统一走 `reconcileScrape`：
  1. 先 `LookupExternalScan`：`reused`（清单一致）→ 接续为 `submitted`；`conflict` → 置 `needs_review`（带已有任务 ID 与原因）；`missing` → 重新跑本机安全门禁（路径白名单/符号链接/大小/无 `.aria2`/稳定窗）。
  2. 门禁 pending（短暂未稳定/半成品）→ 保持 `submitting` 或 `none`，不提交也不报错；门禁 invalid → `failed` 并给出原因。
  3. 门禁通过 → 持久化 `submitting` 后调用幂等的 `SubmitExternalScan`；仍返回 `conflict`/错误时置 `needs_review`（“提交结果不确定，需核对后恢复”），绝不静默丢失也不盲目重复。
- 新状态：`needs_review`（待核对，公开 `scrape.error`/`task_id`，`can_scrape=true` 提供“核对并恢复刮削”入口）、`cancelled`（取消后确认无持久任务时记录未提交）。
- 自动关闭/取消/未稳定守卫：
  - `auto_scrape=false` 且无标记：轮询/刷新/重启都不会创建扫描任务；仅手动 `POST .../scrape` 可启动。
  - 取消/下载失败作业：只对账已有标记；确认 `missing` 时记录 `cancelled`/`failed`，绝不补交；若 `reused` 则保留已有任务记录。
  - `submitting` 标记恢复不受 `auto_scrape` 开关影响（它在接续一次已开始的提交，不新建自动刮削）。
- 路由与鉴权保持不变：新接口仍经管理员会话 `RequireAdmin`，冻结 231 路由表未改。
- 前端磁链页：显示 `needs_review`/`submitting`/`cancelled` 文案、已有任务入口“查看刮削任务”，并在待核对/失败/提交中提供“核对并恢复刮削/恢复刮削”按钮。

## 2. 故障注入与验证（全部本地隔离实跑）

测试断言均读取**真实 `tasks.db`**（`SELECT COUNT(*) FROM tasks` / `FindByExternalRef`）与真实 `taskscan` 服务，不再使用 mock 计数；重启测试关闭并重新打开 SQLite 与 dlmgr 持久文件，并有**真实子进程**（`os/exec` 启动独立 `go test` 进程）执行对账。

| 场景 | 测试 | 断言（真实落库） |
|---|---|---|
| 标记已写未提交（0 个持久任务） | `dlmgr.TestRestartMarkerWrittenBeforeSubmitRecovers`；`TestCrossProcessRestartSingleAndMulti/single file marker without task` | 重启/子进程后 `tasks` 行数 0→1；`scrape=submitted` 且 TaskID 等于持久任务；重复轮询/手动/第二个子进程仍为 1 |
| 已接受但未落回执（任务已持久化，甚至已 succeeded） | `dlmgr.TestRestartAcceptedTaskWithoutAckAdoptsExisting` | 不新建任务；接续原 TaskID，`reused=true`，`tasks` 仍为 1；手动核对仍为 1 |
| 部分多文件已接受（同源任务仅含 1/2 文件） | `dlmgr.TestPartialMultiFileAcceptedNeedsReviewAndSafeRecovery`；`TestCrossProcessRestartSingleAndMulti/multi file partial accept ...` | 不采纳也不重复；`scrape=needs_review`，原因含“文件清单不一致”，`tasks=1`；删除冲突任务后手动恢复创建含 2 文件的唯一新任务 |
| 提交结果不确定（DB/写入错误） | `dlmgr.TestUncertainSubmitShowsNeedsReviewAndManualRecovery` | 不落任务、不静默丢失；显示 `needs_review`+“提交结果不确定”；手动恢复后精确补交一次（2 文件） |
| 自动刮削关闭 | `TestAutoOffCancelAndTransientInstabilityDoNotScrape/auto off never starts a scan`；既有 `TestAutoScrapeOffSkipsUntilManual` | 多轮轮询/刷新/重启 0 个任务；`needs_review` 自动开关关闭时也不自动补交 |
| 取消后不补刮 | 同上 `cancelled job never补交 missing marker`、`cancelled job still records already accepted task` | 无任务时 `tasks=0`、`scrape=cancelled`，手动刮削返回 409；已接受任务则接续记录、仍 1 个任务 |
| 短暂文件未稳定 | 同上 `transient instability delays then submits once`、`submitting marker with unstable file stays pending` | 稳定窗内不创建任务、不置失败；稳定后恰好 1 个任务；标记保持 `submitting` 等待 |
| 并发提交与唯一索引 | `taskscan.TestExternalScanConcurrentSubmitAndUniqueIndex` | 4 并发只产生 1 个 `created` 与 1 行；直接插入第二个同 `external_ref` 任务被唯一索引拒绝 |
| 真实任务内容/落库 | `taskscan.TestExternalScanLookupSubmitReuseAndPersistence`、`...ConflictRecoveryAfterManualDelete` | 落库字段 `external_ref/input_files/skip_scraped`；不同顺序复用；子集冲突不建；删除后恢复 |
| 两服务 E2E（真实光鸭联动 HTTP + 真实 tasks.db） | `python tests/e2e_dlmgr_guangyapan.py --files 1|2` | 单/双文件均 `E2E OK`：`FindByExternalRef` 仅 1 条持久任务，重复提交去重，手动核对不新增 |
| 鉴权路径 | `dlmgr.TestRoutesRemainAdminGuardedForRecoveryEndpoints`、`TestCreateDisabledAndAuthGuard`、`TestSettingsDefaultDisabledAndTokenHidden` | `scrape/refresh/retry/cancel/jobs/{id}` 无管理员会话一律 403；光鸭侧既有 401/403 负例保持通过 |

### 实跑命令与结果
- `cd go && go test ./internal/dlmgr/... ./internal/taskscan/... -count=1` → ok
- `cd go && go test ./internal/tasks/... ./internal/wire/... ./internal/httpsrv/... -count=1` → ok（含 231 冻结路由回归）
- `cd go && go build ./...` → 通过（首次改动后已执行，gofmt 后由测试编译覆盖）
- `cd frontend && npm run typecheck && npm test` → typecheck 通过；208 tests pass
- `python tests/e2e_dlmgr_guangyapan.py --files 1`、`--files 2` → 均 `E2E OK`
- 光鸭侧未改动；229 交付记录中的光鸭测试（`tests.test_integration_jobs` 14 项、discover 33 项）保持为基线证据。

## 3. 仍未覆盖窗口（明确列出）

1. **崩溃发生在 `submitting` 标记落盘之前**：此时尚未发起任何扫描提交，不存在“已接受”的任务；重启后若 `auto_scrape=true` 会按正常流程开始，若关闭则等待手动操作，不会静默丢失已提交任务。本返工只保证“标记已写之后”的崩溃不漏不重。
2. **标记 `submitting` 且 `LookupScan` 本身持续报错（DB 不可用）**：作业显示 `submitting` 并带“暂时无法核对持久任务”错误，不提交；DB 恢复后下次轮询/手动恢复继续。真实 SQLite 损坏/迁移失败不在本批自动修复范围。
3. **极端跨进程同时首次提交**：同进程由 `queueMu` 串行；跨进程依赖 `tasks_external_ref` 唯一索引 + 写入失败后回读对账（已用直接插入测试验证索引拒绝），但未做多进程同时挂起再同时写入的精确时序注入。
4. **已确认 `submitted` 后用户手工删除该扫描任务**：不会自动重建（保持“仅一次”语义），需新建作业或既有任务页人工处理。
5. 真实光鸭云多文件形状、真实 NAS 文件系统/整理回环、已装实例版本、跨容器路径等仍为 229 §6 未验证项；未做远程/部署/真实账户操作。
6. 首批 226/227/228 已合入主线 `a003826a`；重放后的联合复验见 231 记录。