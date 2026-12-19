# 196 · JavLibrary 人工验证恢复后仍显示「首屏快照 20 条」+「上次完整榜单/失败」旧态

基线 `origin/main` = `def11568`（半 Go）。分支 `cruz0407/196-snapshot`。

## 1. 结论与数字

| 项 | 修复前（NAS 8092 GO） | 修复后语义 |
| --- | --- | --- |
| `/api/discovery/rankings/first-page?source=javlibrary_top&period=monthly` snapshot | 20 条（`import_scope=first_page`, `import_origin=verification`, 05:00:35Z） | 验证拿到完整榜 → 写入 full 并删除快照（`snapshot=None`） |
| complete | 40 条（`full`, `verification`, `stale=true`, `error_code=challenge`, 04:57:42Z, `failed_at` 05:00:54Z） | 验证成功 → 完整榜 fresh（`stale=false`，早于验证的 challenge 失败被清除） |
| 前端默认视图 | `effectiveSnapshotPreference(null)=true` → 首屏快照 20 条 | complete 整榜 40 条；快照仅显式选择或整榜不完整时展示 |
| 切换 tab / 旧态文案 | 常驻「首页快照·20 条 / 上次完整榜单·40 条」+「当前显示首页快照…」+ 红条「本次更新失败…当前显示上次成功榜单」+「旧缓存」chip | 快照无新增信息（旧于整榜）→ 不出 tab；整榜由验证恢复 → 不出旧态文案 |

PY 8090 对照：`snapshot=None`，`complete=40 条, stale=false, import_scope=full, import_origin=verification`（记录 `8KxGw23VSNbN0OEh`）。

## 2. NAS 取证（8092 GO / 8090 PY，均为 2026-12-19 UTC）

`GET /api/discovery/rankings/first-page?source=javlibrary_top&period=monthly`（8092）修复前：

- `snapshot`: `import_scope=first_page, import_origin=verification, is_complete=false, total_items=20, imported_at=05:00:35Z, error=""`
- `complete`: `import_scope=full, import_origin=verification, is_complete=true, total_items=40, imported_at=04:57:42Z, stale=true, error_code=challenge, failed_at=05:00:54Z`

人工验证记录（`GET /api/discovery/rankings/verification/{id}`，8092）：

| id | 开始 | 完成 | import_scope | 结果 |
| --- | --- | --- | --- | --- |
| `72kljIqvb9ZzKI96` | 04:52:49Z | 04:57:42Z（293s） | `full` | 40 条完整榜，`error=""` |
| `VZDbrROwouGSHnfI` | 05:00:07Z | 05:00:35Z（28s） | `first_page` | `error="仅恢复首页，第 2 页续取未完成"`, `error_code=partial` |

8090 PY 对照记录 `8KxGw23VSNbN0OEh`：04:57:45Z 开始 → 04:58:00Z 完成（15s，两页同浏览器）→ `import_scope=full`。

因此三件事被证明：

1. **首屏快照 20 条**来自 05:00:35Z 那轮验证的 *续取失败* 分支：GO/PY 的导入语义本身一致（`complete && PagedSources` → `ImportVerifiedBoard`，否则 `ImportVerified` 写独立 first_page 快照、不覆盖完整榜），只是 GO 那轮第 2 页在同一浏览器里没取到（公开记录只有冻结文案「第 2 页续取未完成」，真实原因既不落盘也不落日志）。
2. **`complete` 的 `stale/challenge` 不是验证导入造成的**：`failed_at=05:00:54Z` 比验证完成晚 19s，是一次普通刷新（`refresh=true`）撞到 Cloudflare 403 后写上的；PY 侧正常抓取成功所以 `stale=false`。
3. **UI 旧态**是前端把「存在首屏快照」当成默认视图（`effectiveSnapshotPreference(stored)=stored??true` → `snapshotView(prefer,hasSnapshot)` → `first_page`），于是整榜 40 条明明在缓存里，页面却展示 20 条快照 + 「上次完整榜单 · 40 条」+ 红条 + 「旧缓存」chip。

## 3. GO 修复（对齐 PY 导入/续取语义）

1. `go/internal/verif/adapter.go`：**同一 token 的续取页复用首页解析出的 Cookie 载荷**。
   PY 在 `_begin_ranking_verification` 里只解析一次 `_cookiecloud_cookies(url)` 并把同一个 dict 传给每个 `_verification_page`；`browser_manager.fetch` 的司机复用键 `owner=(token, scope, host, proxy, _cookie_key(cookies))` 含 cookie 摘要，GO 原先每个 job 重新解析，一旦 CookieCloud 快照在续取间变化就会换掉已过验证的浏览器、下一页面重新被 challenge。`CloseScope` 时清理该 scope 的载荷（上限 64 个 token，避免无界）。
2. `go/internal/discovery/verification.go`：`continuationPage` —— 续取页在剩余预算内**最多 2 次尝试**（一次重试），并在每次失败时打有界日志 `[人工验证续取失败] source=… period=… page=… attempt=… err=…`；预算耗尽的文案仍是「续取超出时间预算」，取消仍是「人工验证已取消」，其余仍是「续取未完成」（与 PY 冻结文案一致）。
3. `go/internal/discovery/ranking.go`：`ImportVerified`（partial）成功后调用 `clearSupersededFailure` —— 若完整榜上记录的刷新失败 `last_attempt` **早于本轮验证开始**（`notBefore=rec.StartedClock`），清除 `error/error_code/last_attempt`；验证开始之后发生的失败保持原样（诚实不掩盖新失败）。

## 4. 前端修复

- `frontend/src/features/discovery/snapshot-toggle.ts`
  - 新增 `completeIsWhole(complete)`：`is_complete !== false && import_scope !== 'first_page'`。
  - 新增 `snapshotSwitchNeeded(snapshot, complete)`：无快照 → false；整榜不完整/缺失 → true；快照比整榜旧 → false（无需切换），更新 → true。
  - `snapshotView/snapshotChoice` 新签名（`{stored, hasSnapshot, completeWhole, firstPageLoading}`）：未存偏好 + 整榜完整 → `complete`；只有 `stored===true`（用户显式选择）或整榜不完整/缺失时才 `first_page`。`fetchComplete` 仅当可能被快照抢走视图（探测中且无显式选择）时等待。
  - 移除 `effectiveSnapshotPreference`（默认不再是「偏好快照」）。
- `frontend/src/features/discovery/ranking-view.ts`（新增，纯函数，供单测）
  - `verificationRestored(ranking)`：`import_origin==='verification' && import_scope!=='first_page' && is_complete!==false`。
  - `rankInfoView(ranking)`：验证恢复的整榜 → `stale=false`、`timeLabel='更新时间'`、`showCode=false`、`showNotice=false`（不显示「旧缓存」chip、错误码 chip、红条「本次更新失败…当前显示上次成功榜单」）；其它来源的旧缓存仍全部保留。
  - `snapshotTabLabel / completeTabLabel / boardHeading / importScopeLabel`：整榜 fresh/验证恢复 →「完整榜单 · N 条」，只有真正旧缓存才叫「上次完整榜单」；快照视图文案去掉「上次完整榜单独立保存」。
- `frontend/src/pages/Explore.tsx`：默认视图改用新规则；`switchNeeded` 为 false 时不渲染切换 tab；恢复流程（`recoverBoard`/`recoveryTarget`）不变。

## 5. 测试

GO（`cd go && go test ./internal/discovery/... ./internal/verif/...` 绿）：

- `TestVerificationContinuationRetriesOnceAndImportsCompleteBoard`：第 2 页首次失败 → 重试成功 → `import_scope=full`、40 条、`stale=false`、无 first_page 快照、续取尝试次数 = 2。
- `TestImportVerifiedClearsOnlySupersededCompleteFailure`：验证前记录的 challenge 被清除（`stale=false`）；验证开始后的失败保留。
- `TestAdapterReusesFirstJobCookiesForContinuationPages`：同一 token 两张页拿到同一 cookie 载荷（CookieCloud 中途换值也不影响）；新 token 重新解析；显式 cookies 会被记住；`CloseScope` 后缓存清空。
- 既有 `TestVerificationPagedPartialKeepsCompleteBoard` 仍绿（partial 保留完整榜 + 独立快照）。

前端单测（`cd frontend && npm test`：194 项全绿；`npm run typecheck` 无输出）：

- `tests/ranking-snapshot-toggle.test.ts`（改写）：整榜判定、默认视图 = 整榜、显式选择才出快照、tab 冗余隐藏、`fetchComplete` 时机、存储键隔离等 11 组。
- `tests/ranking-restored-view.test.ts`（新增，7 组）：直接喂 NAS 实测形状的 payload，断言验证恢复的 40 条整榜不出旧态 chip/红条/`上次` 文案，真旧缓存仍全部告警。

真浏览器 e2e（Playwright + `scripts/next_preview.py` 真 API 夹具，桌面 1440×900 与手机 390×844 各跑一遍）：

- `frontend/tests/ranking-snapshot-toggle.browser.cjs`（按新默认改写）：默认整榜、显式切快照、每板块独立持久化、reload 后迟到探测不回抢视图 → **2/2 视口通过**。
- `frontend/tests/ranking-restored-board.browser.cjs`（新增，业主验收场景）：
  1. 验证完成：40 张卡、0 个切换 tab、无「上次完整榜单/旧缓存/本次更新失败/当前显示首页快照/快照导入时间」、「人工验证恢复（40 条）」「更新时间」；
  2. 复现 8092 现场（20 条快照更新于 40 条整榜、整榜 challenge）：默认 40 张卡、tab 两枚（「首页快照 · 20 条」「完整榜单 · 40 条」）、无旧态文案；
  3. 点快照才显示 20 张 + 「当前显示首页快照；完整榜单独立保存…」+「人工验证恢复 · 首页快照（20 条）」；
  4. 切回整榜 40 张、仍旧无旧态；
  5. 真旧缓存（非验证来源）仍出「旧缓存」+「本次更新失败」+「重试榜单」→ **2/2 视口通过**。
- CI 门同款浏览器回归：`node tests/next_preview_browser.cjs`（本机用 preview 服务直跑，桌面 + 手机全部通过）；`tests/discovery-verification.browser.cjs`、`tests/manual-verification.browser.cjs` 亦通过。

产物截图：`docs/previews/next-restored-board/`（新）、`docs/previews/next-snapshot-toggle/`（更新，旧「snapshot-on/off、reopen-snapshot」已随默认语义删除）。

## 6. 门禁与遗留

- 本机门禁：`go build ./internal/...` ✓、`go vet ./internal/discovery/... ./internal/verif/... ./internal/sidecar/...` ✓、`go test ./...` 仅 `internal/httpsrv/TestDirOfAndDirSignatureBasics` 一项 flaky（Windows 目录 mtime 粒度；与本改动无关，单跑 5 次 4 过 1 挂，stash 掉本改动也可能过/挂）、`npm ci && npm run typecheck && npm test && npm run build` ✓。
- 新增 `npm run test:browser:snapshot` 便于复跑两条快照/恢复 e2e。
- 待协调者部署 8092 后复验：`first-page` → `snapshot=None`、`complete=40 条 stale=false`；真浏览器展示 40 条且无旧态文案；PY 8090 对照。
- 已知未修（记录在此，供后续条目）：`scripts/go_browser_bridge.py` 文档中记的 scope 契约缺口 —— Go 只把 token 转发给桥，桥给 Python scope 打 `go-<hash>` 标签，而 `VerificationRegistry.scopeSession` 用自己的 `discovery:<random>` 比对，因此 GO 侧拿不到实时 session 的 `phase/viewable/needs_interaction/expires_at`，`CloseScope` 只能靠桥的 30s 探针回收浏览器。修它需要给 `sidecar.BrowserBackend.Start` 传 scope（接口变更），不在本条目范围。