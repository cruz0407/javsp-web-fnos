# 213 采用核查：按需剧照决策持久化 + 流式图片响应（terrapin 工作区）

- 基线：`3911c8dc483a27d1342624ab1fb07f7cd0da03fc`（任务给定 main 基线，本工作区 `cruz0407/terrapin` 起点即此）。
- 复用提交：`4fe168a8860539b7ba385fa7cdb33eeab432814b`（父提交正是 `3911c8dc`，已 `--ff-only` 直接落到本分支，未重写）。
- 候选 SHA：本分支 HEAD（`4fe168a8` + 下方最小修复提交）。未带入 `c67b5680`（索引预计算/主动回填）；`92854f84` 中 4 个不依赖预计算的测试已选择性复用。
- 范围：仅本地候选提交与合成测试；未推送、未合并、未跑 CI、未部署、未访问 NAS/真实库。

## 1. 复用与审查

`4fe168a8` 直接适用（单父提交、无无关功能）；复核签名键、失效、并发、损坏/只读回退、禁用、容量、流式与 gzip 旁路后，确认 3 个真实缺陷（均已先用回归测试在 `4fe168a8` 上复现失败，再最小修复）和 1 个跨升级失效缺口：

1. **`/assets/` 丢失 Cache-Control（回归）**：`gzipMiddleware` 的流式旁通在内层提前 `WriteHeader` 后，外层 `assetCacheMiddleware` 的 `Cache-Control`（immutable/no-cache）写入已太晚。gzip 压缩响应、图片等排除类型、304 都受影响。修复：`newBufferedStatusRecorder()` 让 `assetCacheMiddleware` 保持基线缓冲语义（`gzipMiddleware` 本身仍直通）。
2. **流式写错误后追加第二份响应（回归）**：`serveArtworkFile` 在 `io.Copy` 出错（断连/读错误）后仍返回 error，调用方再走 `serveFile` 原图或 404 JSON 回退，会往已开始的响应追加字节。修复：`serveArtworkFile` 返回 `(started, err)`，头已发出后不再回退；头发出前的 Stat/Open 失败仍按基线回退原图/404。
3. **HEAD 请求泄漏整张图片字节到连接（回归）**：`io.Copy(w, *os.File)` 在无 `Accept-Encoding: gzip` 时直连 `net/http` 的 `*response`，命中其 `ReadFrom` sendfile 快路径，绕过 net/http 对 HEAD 的写丢弃；实测 HEAD 产生 14484 字节未请求响应体。修复：`head := r.Method == http.MethodHead` 传入 `serveFile`/`serveArtworkFile`，HEAD 只发头（Content-Length/ETag 不变）不读文件体。
4. **持久化决策无算法版本**：`decisionKey` 只哈希 stat 向量，算法变更后旧决策会在升级后继续生效。修复：`stillDecisionKeyVersion = "still-decisions-v1"` 混入键哈希，并加版本变更失效测试。

其余复核结论（未改）：签名键严格沿用内存 LRU 的 `(resolved path, size, mtime_ns, ctime_ns)`，替换文件即 miss；写入仅发生在真实解码后的 `computeStillShared`；`ensure()` 失败/异常即永久禁用本进程并回退内存路径；SQLite `MaxOpenConns(1)` + 互斥锁，无嵌套锁；损坏缩略图/错误 digest 视为 miss；容量上限 20000 行（`92854f84` 的 10000 行实测磁盘 39.95 MiB，约 80 MiB @ 20000）。`/debug/readstats` 仅在显式 `JAVSP_GO_DIAG_ADDR` 回环监听下存在；`readtrace` 在 `JAVSP_READ_TRACE` 未设时不计数。

## 2. 与 `4fe168a8` 的运行代码差异

仅以下运行路径文件变化（其余 `4fe168a8` 文件原样保留）：
- `go/internal/httpsrv/response.go`：新增 `newBufferedStatusRecorder()` 并用于 `assetCacheMiddleware`（修复 1）。
- `go/internal/artwork/derive.go`：`serveArtworkFile` 返回 `(started, err)`、HEAD 不写 body、流中断不回退（修复 2、3）。
- `go/internal/artwork/stillstore.go`：`stillDecisionKeyVersion` 混入 `decisionKey`（修复 4）。

测试变化：`response_passthrough_test.go` 追加 `/assets/` 3 例；新增 `derive_stream_test.go`、`image_http_parity_test.go`；`stillstore_test.go` 追加 `92854f84` 的 4 例（损坏 DB 回退、删除重建、8 协程并发、10000 行预算）+ 版本失效、不可打开回退、占位/去重跨重启 3 例。

## 3. 与原版/基线行为差异（明确列出）

- 图片响应：`4fe168a8` 起改为流式并跳过 gzip；本候选额外让 HEAD 不再读取文件体（基线/`4fe168a8` 会读整文件再由 net/http 丢弃或经 ReadFrom 泄漏）。GET 字节、Content-Length、ETag、Last-Modified、Accept-Ranges、304、Cache-Control 与基线一致。
- Range：仍不解析 `Range`（返回 200 全量 + `Accept-Ranges: bytes`），与 `3911c8dc` 基线一致（非本次引入）。
- `/assets/` 缓存头恢复为基线行为；`gzipMiddleware` 对排除类型/304/已有 Content-Encoding/206 直通，JSON <1024 或 ≥1024 压缩判定未变。
- 持久化决策：新进程重启后同 stat 向量命中，不再读原图；旧进程内 LRU 语义、去重与占位判定结果一致。`JAVSP_STILL_DECISIONS=0` 完全恢复基线（每进程重新解码）。
- `readtrace` 仅逻辑读计数（包含 page cache 命中），**不能**当 cgroup 文件页；`213` 报告中的 Windows 读盘/Working Set 数值与 parity 结论是针对 `4fe168a8` 代码，**不能直接沿用**，本候选的 Linux/cgroup 对照需重新采集。

## 4. 开关与回退

- `JAVSP_STILL_DECISIONS=0`（或 `false/off/no`）：关闭持久化决策库，回到内存 LRU。
- 删除 `<data>/still-decisions.sqlite3`（含 `-wal/-shm`）或让 data 目录不可写/损坏：自动回退内存路径。
- `JAVSP_READ_TRACE=1`：仅开启逻辑读诊断计数；`JAVSP_GO_DIAG_ADDR=127.0.0.1:<port>`：仅开启回环诊断端点（含 `/debug/readstats`）。两者默认关闭。
- 回退代码：本工作区分支回到 `3911c8dc` 即完整回退；仅关闭持久化用 `JAVSP_STILL_DECISIONS=0`。

## 5. 验证结果（本机 Windows 11，Go 1.22.12 windows/amd64）

- `go vet ./...`：干净（无输出）。
- `go test ./...`：24 个含测试包全部 `ok`（含 `artwork`、`httpsrv`、`readtrace`、`wire`、`imaging`、`imagesearch`）。
- 合成夹具核对（同一夹具，测试内断言）：冷/热/替换文件/占位与去重跨“重启”、字节与 Content-Length、ETag、304、Range、HEAD（含无 Accept-Encoding 的原始 TCP 断言无泄漏）、gzip 旁路与 JSON 压缩、`/assets/` Cache-Control、断连/写失败不回退第二份响应、404 JSON 错误路径。
- `-race`：本机无 cgo/gcc，无法运行（未验证项）。

## 6. 未验证项

- Linux 下真实/隔离 cgroup 的 `file` 文件页对照、Linux 容器运行、NAS 与真实媒体库（本机无 Linux/cgroup，仅逻辑读计数）。
- Linux 只读 data 目录下的 SQLite 回退行为（仅以“data 目录不可创建”在 Windows 覆盖了失败回退路径）。
- `scripts/bench_halfgo_filepages.py` / `check_halfgo_filepages_parity.py` 未运行（需两套构建产物与 Linux 夹具；`4fe168a8` 报告数值不适用于本候选）。
- 浏览器端到端与前端构建、Python 栈对照（未涉及本次运行代码）。
- 真实大库容量（20000 行上限只在 10000 行预算测试中间接验证，约 80 MiB @ 20000 行）。