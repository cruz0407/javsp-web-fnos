# 262 — 261 审计后端修复报告（M-2 / M-4 / L-4 / L-6）

- 基线：`324c02cd506458e27a7d8ad095d1e6bfd400b6d8`（main）
- 范围：只修改本工作区后端 Go 代码；未 push / 合并 / 部署；未触碰其他工作区、生产 NAS、真实库或凭据。
- 未与预览生命周期 worker 重叠：未修改预览生命周期相关文件；`go/internal/tasks/store.go` 仅新增与 record memo 直接相关的 `BumpStoreRevision`（并在报告中注明）。
- 前端未修改（含 `frontend/src/organize/workflow.ts` 的降级推导与下载管理提示）；见各节“未验证/后续”。

## M-2 workflow：`artwork_repair + copy_gap` 失败误导

### 修复

文件：`go/internal/tasks/workflow.go`

- `workflowCopyNode(ev, taskType)` 区分任务类型：
  - `artwork_repair` 且 `progress.copy.status` 为空/`disabled` 时表示补抓简介尚未执行：
    - 任务运行中（补图阶段）→ `pending`：“等待补齐图片完成后补抓简介”；
    - 任务失败（补图阶段失败）→ `skipped`：“任务在补齐图片阶段失败，未执行补抓简介”，**不设置 error，不再复制补图错误**；
    - 任务取消 → `skipped`：“任务已取消，未执行补抓简介”；
    - 仅当 `progress.copy.status == "failed"` 时才标 `failed`，且 error 只取 `progress.copy.error`（缺省为“补抓简介失败”）。
  - 纯 `copy` 任务保持原有语义（任务失败即简介失败），避免影响 258 既有映射。
  - `progress.copy.status == "running"` 且任务取消时，copy 节点映射为 `cancelled`（“任务已取消，补抓简介已停止”）。
- `workflowPreviewNode`：任务失败且无真实预览状态时 detail 改为“未执行预览”（不再写“任务失败，未执行预览”）；若本地 `preview_status` 为 `done/failed/running/...` 或 `preview_error` 有值，仍优先按真实预览状态/预览自身错误映射，不借用补图/任务错误。

### 测试

`go/internal/tasks/workflow_test.go` 新增：

- `TestWorkflowArtworkRepairCopyGapRepairFailureDoesNotBlameCopy`：repair 失败 + `copy_gap=true`、`progress.copy` 为空/`disabled` → artwork failed（补图错误）、copy skipped 且无 error/detail 含“未执行”、preview skipped 无 error 且不出现“任务失败”。
- `TestWorkflowArtworkRepairCopyGapRepairRunningWaitsForCopy`：补图阶段 copy 为 pending 而非 running。
- `TestWorkflowArtworkRepairCopyGapCopyFailureKeepsOwnErrorAndPreviewState`：copy 阶段失败时 artwork done、copy 使用自身错误、preview 使用自身失败状态/错误（即使任务 error 是 copy 错误）。
- `TestWorkflowArtworkRepairCopyGapSuccessAndCancel`：repair+copy 成功全 done；补图阶段取消 copy/preview 均 skipped 无 error；copy 运行中取消映射 cancelled。

### 证据 / 未验证

- `go test ./internal/tasks -count=1` 通过（含 258 既有 workflow 测试）。
- 未运行浏览器 workflow 断言；前端 `frontend/src/organize/workflow.ts` 中无 `workflow` 字段时的降级推导仍为旧逻辑。当前 Go detail 始终携带 `workflow`（`wire/app.go:681`），故正常路径使用后端投影；仅旧 fixture/无 workflow 字段客户端会走前端旧降级，建议后续由协调者决定是否同步前端降级。

## M-4 availability TTL 手动刷新与 metrics/ETag 一致

### 接口/参数约定

文件：`go/internal/httpsrv/read_handlers.go`、`go/internal/httpsrv/library.go`、`go/internal/httpsrv/server.go`

- 显式刷新参数：`refresh`（布尔查询参数，沿用 `parseBoolQuery`：`1/true/on/yes/y/t` 为真，`0/false/off/no/n/f` 为假，其他值返回 422 `请求参数无效：refresh`）。
  - `GET /api/tasks?view=overview&refresh=1`（含 `limit=1` 探针）→ 清除本次 availability TTL 缓存后重新检测；
  - `GET /api/tasks/overview-groups?...&refresh=1` → 同上；
  - 普通轮询 / 未带 `refresh` / `refresh=0` 行为不变，继续共享 30s TTL；
  - `view=all/manual` 不解析/不触发 availability 刷新。
- 管理/API 可调用的清除方法：
  - `(*httpsrv.LibraryService).ClearAvailabilityCache()`：只清 availability verdict 缓存并递增 `availabilityEpoch`（以隔离刷新前已启动的 in-flight 检查），不丢弃 collection/response 缓存；下一次请求重新检测，发现删除时自动重建新的 collection entry/generation；
  - `(*httpsrv.Server).ClearAvailabilityCache()` 包装方法；
  - 既有 `ClearLibraryCaches()` / `ClearAvailabilityCache` 保留。
- 未新增 HTTP 路由（保持冻结路由表 239 条不变）。

### metrics 与 ETag 一致性

- `localCatalog` 返回是否删除了 availability 失效的 catalog 条目；`buildCollection` 将 `catalogDeleted` 记录在 entry 上。
- `collectionEntry` 在本次请求因 availability 检测触发重建（`rebuilt`）或构建中删除了条目（`catalogDeleted`）时，在返回前重新读取 `CatalogMetrics()`（`catalogMetrics()`），使同一次响应中的 `metrics`/`total` 来自同一重建后状态，响应缓存键（含 metrics/entry generation）与 ETag 一次稳定，下一次请求不再变化。
- 保留空根保护（`available` 根无任何存活影片不删除）、原响应字段、分页/排序、ETag/304 语义及删除首次响应之外的缓存行为。
- 生产适配器 `TaskStore.DeleteCatalogEntries` 会 `bumpGeneration` 清 0.5s metrics 缓存，重新读取得到最新快照；in-memory fixture 的 `CatalogMetrics` 也改为随条目数变化以覆盖此回归。

### 测试

- `go/internal/httpsrv/library_availability_ttl_test.go`：
  - 强化 `TestAvailabilityTTLDelaysExternalDeletion`：TTL 到期首次删除响应中 `metrics.total == 2 == total`；紧接着下一次请求 ETag 不变且 metrics 一致。
  - 新增 `TestAvailabilityRefreshQueryBypassesTTL`：TTL 内普通轮询/`refresh=0` 不探测且保持旧结果；`refresh=1` 立即发现外部删除（overview 与 overview-groups 均验证）；响应 ETag 稳定、If-None-Match 返回 304；非法 `refresh=bogus` 返回 422。
- `go/internal/httpsrv/library_cache_test.go`：`statSources.CatalogMetrics` 改为返回当前条目数（使现有“删除后 ETag 稳定”断言同时覆盖 metrics 一致性）。

### 未验证

- 未在生产 NAS / 真实 10k 影片规模实测；未运行前端调用方（前端需在用户显式刷新操作时附加 `refresh=1`，普通轮询不附加；本次未改前端）。
- 未验证真实多进程外部写入并发；in-flight 刷新隔离通过 `availabilityEpoch` 设计保证，未做压力测试。

## L-4 record memo 并发窗口

### 修复

文件：`go/internal/artwork/recordcache.go`、`go/internal/artwork/metadata.go`、`go/internal/tasks/store.go`

- `recordMemoCache` 增加 `generation`：
  - `memoizeRecord` 在 `load()` 前捕获 generation，加载完成后通过 `putIfGeneration` 在缓存锁内校验 generation 再写入；
  - `removeID`（`invalidateRecordMemo`）在缓存锁内递增 generation 并删除对应条目；`clear` 同样递增。这样提交前已开始的旧读/失效竞态无法在失效后把旧值写回 memo。
- `updateCatalogCopySQL` 在事务提交后：
  - 调用 `s.bumpStoreRevision()` → `TaskStore.BumpStoreRevision()`（`go/internal/tasks/store.go` 仅新增该导出方法，内部调用既有 `bumpGeneration`，递增进程内写 revision 并清 metrics 缓存），使按旧 revision 缓存的 memo 条目立即失效；
  - 随后 `invalidateRecordMemo(filmID)` 递增 generation 并删除该 film 的所有 memo kind。
- 其他直写路径/普通写入路径不变；`TaskStore.BumpStoreRevision` 为最小 store.go 改动，供 record memo 使用。

### 测试

- `go/internal/artwork/recordcache_race_test.go`：
  - `TestRecordMemoRejectsStaleWriteAfterInvalidate`：并发 load 在 `invalidateRecordMemo` 后返回旧值，验证旧值不会写入 memo，下一次查找必须重新 load 新值。
  - `TestUpdateCatalogCopySQLBumpsRevisionAndRejectsStaleMemo`：真实临时 SQLite `library_films`，并发旧读阻塞 → `updateCatalogCopySQL` 提交并 bump revision/invalidate → 释放旧读，验证 memo 不返回旧简介；第二次更新也立即失效（不依赖 5s TTL）。
- `fakeRepo` 新增 `BumpStoreRevision()` 供测试镜像 TaskStore。

### 未验证

- 未运行 `-race`（本机 Go 需 cgo，当前环境 `CGO_ENABLED=0` 且无 C 编译器）；并发测试为确定性通道同步，已通过常规 `go test`。
- 跨进程（Python 遗留进程直接写同一 DB）仍由 5s TTL 约束，属审计已知项。

## L-6 同名文件夹名称安全校验

### 修复

文件：`go/internal/dlmgr/types.go`、`go/internal/dlmgr/service.go`

- 新增 `validateWrapFolderName(raw)`（返回 trim 后名称）：
  - 拒绝 `/`、`\`；
  - 拒绝 NUL 及其他控制字符（`unicode.IsControl`，含换行/制表/DEL/C1）；
  - 拒绝 `.`、`..` 及包含 `..` 的名称；
  - 拒绝空/纯空白；
  - 拒绝超过 200 个 Unicode 字符（rune）的名称；
  - 保留中文/Unicode 合法字符、内部空格。
- `CreateJob` 将显示名与文件夹名校验分开处理：
  - `name` 仍按原逻辑 trim/空值回退（magnet `dn` → “磁链任务”），显示名仅做 rune 安全的 200 字符截断（避免截断 UTF-8）；非同名文件夹（`wrap_folder=false`）不校验显示名，标题可含 `/` 等展示字符；
  - 仅在 `wrap_folder=true` 时对将要发送的 `wrap_folder_name` 做上述校验；非法名称在本地返回 `400`（明确中文提示），**不调用远端 `createJob`**；空 `req.Name` 沿用既有 magnet `dn`/“磁链任务”回退后再校验；
  - `idempotencyKey` 继续使用校验后的 `wrap_folder_name`。
- 未修改配对、作业轮询、重试、取消等其他 dlmgr 语义。

### 测试

`go/internal/dlmgr/wrap_folder_test.go`：

- `TestValidateWrapFolderName`：合法中文/空格/日文/200 中文边界通过；空、纯空格、`/`、`\`、`.`、`..`、`../evil`、`a..b`、NUL/换行/制表/DEL/C1 控制字符、201 字符（中/英）全部拒绝。
- `TestCreateJobWrapFolderRejectsUnsafeNameWithoutRemoteCall`：危险名称均 400 且 `createCalls` 不增加。
- `TestCreateJobWrapFolderForwardsSafeUnicodeAndKeepsDisplayNameSeparate`：`"  中文 合集  "` → `wrap_folder_name/name == "中文 合集"`；`wrap_folder=false` 时 `"A/B 标题"` 作为显示名保留且不发送 `wrap_folder_name`。

### 未验证 / 前端说明

- 未验证真实光鸭服务对 `wrap_folder_name` 的进一步清洗/创建行为（本次仅 JavSP 后端兜底）。
- 前端 `frontend/src/features/downloads/resolve.ts` 仍直接提交 `title.trim()`；后端现在会以明确 400 拒绝非法同名文件夹。若需在提交前前端提示，需由协调者/前端 worker 最小同步（本次未改前端文件）。

## 验证结果

在 `go/` 下使用 Go 1.22.12：

```text
go test ./internal/httpsrv ./internal/tasks ./internal/wire ./internal/artwork ./internal/dlmgr -count=1
ok  javsp-go/internal/httpsrv  9.412s
ok  javsp-go/internal/tasks   31.083s
ok  javsp-go/internal/wire    29.910s
ok  javsp-go/internal/artwork 64.849s
ok  javsp-go/internal/dlmgr    8.363s

go vet ./internal/httpsrv ./internal/tasks ./internal/wire ./internal/artwork ./internal/dlmgr
exit=0
```

- 新增/相关测试定向运行均通过（workflow repair/copy_gap、availability refresh/deletion、wrap folder validation、record memo race）。
- `-race` 未能运行：环境 `CGO_ENABLED=0` 且无 cgo 工具链（错误：`go: -race requires cgo`）。

## 改动文件

- `go/internal/tasks/workflow.go`
- `go/internal/tasks/workflow_test.go`
- `go/internal/httpsrv/library.go`
- `go/internal/httpsrv/library_availability_ttl_test.go`
- `go/internal/httpsrv/library_cache_test.go`
- `go/internal/httpsrv/read_handlers.go`
- `go/internal/httpsrv/server.go`
- `go/internal/artwork/recordcache.go`
- `go/internal/artwork/metadata.go`
- `go/internal/artwork/testutil_test.go`
- `go/internal/artwork/recordcache_race_test.go`（新增）
- `go/internal/tasks/store.go`（仅 `BumpStoreRevision`）
- `go/internal/dlmgr/types.go`
- `go/internal/dlmgr/service.go`
- `go/internal/dlmgr/wrap_folder_test.go`（新增）
- `docs/reports/262-other-backend-fixes.md`（本报告）
