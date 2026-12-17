# 189·P14 库空根因：空挂载的可用性判定把 durable library_films 全删了

## 1. 根因（NAS 真机证据）

`/api/tasks/overview-groups` 空、`/api/tasks/{id}` 404、四图 404 的直接原因是数据目录
`go-preview-data/tasks.db` 的 `library_films` 从 305 行变成 0 行（主文件 mtime 未变，删除提交在
`tasks.db-wal`，`library_revision_v1` 12→14 两次删除事务）：

| 目录 | library_films | 说明 |
|---|---|---|
| `/vol1/1000/javsp/data`（PY 生产） | 305 | 完好 |
| `go-coldtest-data`（PY 冷实例数据副本） | 305 | 完好，overview=91 |
| `go-preview-data`（Go 预览容器 rw） | **0** | overview 0，detail/四图 404 |

触发链（可复现）：

1. 03:33 `runpart3u.sh` 起 `javsp-go-preview` 时挂载源 `M=$(ls -d /vol1/1000/*/11)` 没有
   `tr -d '\r'`，容器内 `/video` 是**空的但存在的目录**（P13 报告已记录该 CR 尾随问题）。
2. `httpsrv/library.go::localCatalog()` 的可用性判定：`mediaRootsNow()` 看到 `/video` 是目录 →
   root 非空；`judgedPaths()` 把 305 部片归到 `/video` 下；每个路径 `stat` 都是 ENOENT →
   305 部全部判为「已删除」→ 一次 `DeleteCatalogEntries(305)` 写进 `tasks.db-wal`。
3. 之后无论 `/video` 是否恢复，`library_films` 已是 0，`POST /api/library/repair`
   只做**去重**（`repair_catalog`），不会重建，所以 60s 轮询仍为 0，overview/detail/四图全空。

读路径本身没有问题：同一份 305 行数据、正常 `/video` 挂载下，Go 与 PY 的
`overview-groups` 逐字节一致（`all.count=91`、`by=actress total=50/groups=24`），
detail 与 fanart/backdrop/cover/preview 全部 200 且字节数相同（10171/74515/169026/47346/399582）。

`scan_cache` 也不是这次空库的原因：`media_index.db` 的 97 行是旧版本签名
（88 行 `[3, true, [...]]` + 9 行 `[true, [...]]`），当前 PY(`[4, true, …]`) 与 Go
(`[4,true,…]`) 都会 miss 并重算；这只影响扫描缓存命中率，不参与库加载。

## 2. 修复

`go/internal/httpsrv/library.go`（保留 P12 的 stat-keyed 暖缓存与 P13 的派生图管线不变）：

* 新增 `rootOfPath()`：把每条 judged 路径归到所属 media root。
* `localCatalog()`：先对全部影片出判定，记录**每个 root 是否有至少一部片仍存在**；只有
  该 root 至少有 1 部片 present 时，才删除该 root 下判为 gone 的记录。整个 root 全 gone =
  挂载不可用（空 bind 源 / 共享掉线 / 父目录不可读），保留 durable 记录、不删任何行。
* `missingFilms()/missingRange()`：同一个 guard 用在缓存集合的增量可用性检查上，整 root
  清空时 `missingShared` 返回空 → 不触发重建/删除，挂载恢复后照常服务同一批影片。
* 判定粒度仍是 per-root 的：一个 root 里真有单片消失（同 root 还有其它片 present）依旧
  按 PY 语义删除；多 root 时坏掉的那个 root 保留自己的片，另一个 root 的删除照常。

Python 未改动（`javsp_web/*` 零改动），P12/P13 的缓存收益与字节 parity 不变。

## 3. NAS 复验（192.168.5.250）

数据恢复：`go-preview-data` 主库已被 checkpoint 无法回滚 WAL，改为从生产数据重拷
（`library_films` 305 行），`javsp-go-preview`(8092) 重启后恢复正常。固定版二进制
`javsp-go-p14`（CGO off，md5 `a70e0103ba956e25546e2810b605f1fd`）跑在 `p14-go2`(8102)，
数据是新拷的生产副本。

| 栈 | all.count | actress total/groups | detail | fanart/0 | backdrop | cover/0 | preview |
|---|---|---|---|---|---|---|---|
| GO fixed 8102 | 91 | 50 / 24 | 200 10171 | 200 74515 | 200 169026 | 200 47346 | 200 399582 |
| GO preview 8092 | 91 | 50 / 24 | 200 10171 | 200 74515 | 200 169026 | 200 47346 | 200 399582 |
| PY cold 8094 | 91 | 50 / 24 | 200 10171 | 200 74515 | 200 169026 | 200 47346 | 200 399582 |
| PY prod 8090 | 91 | 50 / 24 | 200 10171 | 200 74515 | 200 169026 | 200 47346 | 200 399582 |

真机空挂载对照（`/video` = 空目录，数据各一份生产副本，一次性请求 overview-groups）：

| 容器 | library_films 前 | all.count | library_films 后 | detail |
|---|---|---|---|---|
| `go-preview-8d260db`（修复前） | 305 | **0** | **0** | **404** |
| `javsp-go-p14`（修复后） | 305 | **91** | **305** | **200** |

## 4. CI 门（新增真机形态断言）

1. `go test ./internal/taskscan`：`TestRescanAfterScanCacheInvalidationKeepsLibrary`
   NAS 形态夹具（media root 下每片一目录 + NFO/poster/fanart/preview/extrafanart），
   `POST /api/tasks` 重扫 → `scan_cache` 1 行、`library_films` 1 行；
   目录内写入并删除探针文件 + `os.Chtimes` 触碰 NFO（目录 ctime/mtime 变化）→
   再扫：缓存签名必须已刷新（旧签名失效）、`library_films` 仍为 1 行、
   `CatalogDetail` 仍可读；第三次同目录重扫命中刷新后的行且不再改写（缓存收益保留）。
2. `go test ./internal/httpsrv`：`TestAvailabilityKeepsCatalogWhenMediaRootEmpties`
   冷构建遇空 root 不删任何行（3/3 保留）；暖集合遇空 root 不重建不删除、挂载恢复后
   仍服务同一批片；per-root 语义（root A 单片消失仍删、root B 整 root 空保留）。
   基线 `0ce51aa4` 上该测试失败（`empty-root cold total = 0`），修复后通过。
3. `scripts/detail_gate.py` 扩 NAS 形态夹具（`media_index.scan_cache` 预置 1 行 complete
   verdict/片）并新增两道 gating 门：
   * `P14 library survives a media-root ctime/mtime change`：触碰 2 个片目录 + NFO →
     断言 scan_cache 行签名已失效、两栈 `all.count` 仍为片数且相等、detail+四图 200；
   * `P14 empty media root (bad /video mount) keeps the library`：把数据副本的
     `library_films` 路径前缀改写到**空目录**并按该空目录作 media root 起 Go 进程 →
     断言 overview 与 durable 行数都等于片数。
   基线二进制：`pass 115 / fail 1`（空挂载门：served 0、durable 0/4）；
   修复二进制：`pass 116 / fail 0`；`--films 10` 全量：`pass 284 / fail 0`。

## 5. 构建/测试

* `go build ./...`、`go vet ./...` 绿；`go test -count=1 ./...` 全绿。
* 注：`internal/httpsrv TestDirOfAndDirSignatureBasics` 在 Windows 上偶发失败
  （`go/internal/httpsrv/library_dirsig_other.go` 用 mtime+size，Windows 目录 mtime 精度/目录 size
  不变），基线 `0ce51aa4` 上同样偶发，Linux CI 不受影响，与本轮改动无关。