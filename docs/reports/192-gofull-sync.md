# 192 · go-full 同步半 Go 修复（P5–P19 + 生产 PY 线）

- 分支：`cruz0407/192-gofull-sync`（基线 `origin/go-full` = `b7e5a65e`）
- 方法：以 go 分支（`origin/go`，go=976f42bf）的提交时间序为序列，`git cherry-pick -x` 逐项同步到 go-full；冲突处保 go-full 结构。
- 未做 merge（go 与 go-full 双向悬殊：go-only 55 commits / go-full-only 44 commits / 686 files，直接 merge 会把 191 的 crawler/sites/provider/nfo/organize/browser 引擎回退）。

## 1. 分歧评估（同步前）

```
git diff --stat origin/go-full origin/go   686 files changed, 25955 insertions(+), 70346 deletions(-)
git rev-list --count origin/go-full..origin/go   55
git rev-list --count origin/go..origin/go-full   44
```

- go-full 独有：191 全 Go 化（provider/crawlkit/crawler/crawl-one/sites 16 站/NFO/organize/txn/browser Manager/P3c 接线）+ master list 文档。
- go 独有：189 半 Go 修复链（B10/B11 + P5/P6/P7/P8/P9/P10/P12/P13/P14/P15/P16/P17/P19）+ 生产 PY 线（P18、a4a182ad 在 main）。
- 关键发现：go-full **缺 B10（016799fe 目录级 stat 快照缓存）和 B11 env parity（a891a0f6）**，而 P14 的 diff 建立在 B10 的 `statPass/missingRange` 结构上 —— 先补 B10+B11，再走 P14，P14 即可零冲突落地。

## 2. 逐项同步对照（go 源 → go-full 落点）

| 批次 | go 源 | go-full 落点 | 冲突处理 / 说明 |
|---|---|---|---|
| B10 | 016799fe + 6a1e0524 | 634ee1ee + 0aadd0b8 | 零冲突 |
| B11 env | a891a0f6（+ e872e26d tree-memory） | 8f7e45ad + 3ecf9a83 | `scripts/bench_tree_memory.py` 冲突取 go 侧（CI 脚本） |
| P5 artwork | 84d08a03 | 5556ca59 | 零冲突（artwork/mediafallback + imaging/fastscale + MAE 夹具） |
| P6 noVNC | f6f749d4 + b1727111 | 388fdc9d + 610ba6c7 | 零冲突（entrypoint-go + sidecar novnc + 5 e2e + 4 POSIX） |
| P7 基镜像 | ff143541 | 35be462e（+17541b6c docs） | 零冲突（Dockerfile.go trixie + verify_preview_vaapi.py + CI 断言） |
| P8 P3c 移植 | 9850e1cb | 1adaecd6（仅 REPORT-P8.md） | go-full 已有 191-P3c：browser 28 文件与 wire/app.go 接线**内容一致**；go.mod（goquery）与 workflow 冲突取 go-full 侧 |
| P9 审计 | d98bcafe | 4ea936c8 | 文档：231 路由 full205/minimal26/stub0 |
| P10 7必修+parity | 30db19ca | b11baa74 | 自动合并零冲突（yamldump/pyvalidation/ordered_task/gap/health 等 36 文件） |
| P12 304 暖缓存 | 263c7157 | ad8076b3 | 零冲突（revalcache/stillcache/detail ctime/detail_gate.py） |
| P13 DMM+LANCZOS | 493f6fea | 48806d7c | 零冲突（pillow_resample.go + dmm_placeholder.jpg） |
| P14 空挂载 guard | 41abf75c | 62c9f1ef | B10 先入后零冲突（library.go/library_cache_test.go/scan_test.py/detail_gate.py） |
| P15 PY/GO 缓存互读 | 006782cc | 2c47f8e9 | 零冲突 |
| P16 trim ro WAL | 95dd7a39 | 33131947 | 零冲突（trimdb.go + 2 个测试 776 行） |
| P17 预览二击+FC2+租约 | f5877aa9, ab470a26, c1db96d5, c8551ad7, 00793257 | e8a03a70, de34e705, 90bfaccd, 2f5739f1, 23994007 | workflow branches 行与 tests/test_desktop_lease.py（add/add，2 处 env patch）取 go-full 侧；browser_manager.py/tasks.py 的租约协议 go-full 已含（P3b）故无需改 |
| P17 PY 线 | a4a182ad（main） | 空补丁 | 内容（FilmPreview.tsx/preview.ts/browser_manager/discovery/tasks）go-full 已在 e8a03a70 与基线中一致 |
| P18 PY entrypoint | 5bf32c78（main） | a025e595 | workflow 冲突：保留 go job + 追加 desktop-entrypoint job；docker-entrypoint.sh/tests/test_py_desktop_entrypoint.py 零冲突 |
| P19 uTLS 指纹 | 65f96e55 | 2c75e5c6（+6f9dd9db docs） | go.mod/go.sum 合并：go-full 的 goquery/cascadia + utls v1.6.7/brotli/circl/klauspost/x-crypto；workflow 冲突把本分支加进 push+go-preview |
| 文档回填 | 423b8d6c,1363fbdc,bbf1967e,0e2a9f7e,9ad6107e,e6c3c62b,143cffd1,0da64832 | cf5a2f4d,15626c3d,c3d60cb2,a437a05d,17541b6c,f65792a4,6f9dd9db,ff0d5fcd | 零冲突 |
| CI 接线 | — | 本分支提交 | `.github/workflows/docker-fnos.yml`：push 分支 + `cruz0407/192-gofull-sync`；go-preview `if` 含本分支；生产 Python `build` job 对本分支跳过 |

同步后核对：`git diff --stat origin/go HEAD -- <共享代码>` 只剩 go-full 独有项：
`.github/workflows/browser-linux.yml`(191 真机 A/B)、`wire/providerengine.go(+test)`、`wire/options.go`、`scripts/browser_ab.py`、`tests/test_idle_desktop.py` 差异，
以及 191 的 `crawler/ sites/ nfo/ organize/ provider/ browser/` 全套 —— **无回退**。

## 3. 构建/测试（本机 Windows + go1.22.12，CGO_ENABLED=0）

| 检查 | 结果 |
|---|---|
| `CGO_ENABLED=0 go build ./...` | ✅ 0 error |
| `CGO_ENABLED=0 go vet ./...` | ✅ 0 finding |
| `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...` | ✅ 0 error |
| `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go vet ./...` | ✅ 0 finding |
| `CGO_ENABLED=0 go test ./...` | ✅ 31 包 ok / 0 fail（artwork 33.5s、fnos 26.9s、wire 13.5s、taskscan 7.5s、tasks 7.6s、browser 10.1s…） |
| `pytest tests/test_desktop_lease.py tests/test_discovery_subscriptions.py tests/test_idle_desktop.py` | ✅ 43 passed / 7 skipped |
| `pytest tests/test_py_desktop_entrypoint.py tests/test_go_desktop_entrypoint.py` | ⏭ 8 skipped（POSIX-only，CI Linux 跑） |
| `npm --prefix frontend test` | ✅ 184/184 pass |

> 本机无 gcc/msvc，libwebp 的 cgo 路径未在本机编译；CI 的 `go` job 走 `CGO_ENABLED=1` + libwebp-dev（P7 断言 libwebp 1.6.0），本轮请在 CI 上复跑确认。

## 4. master list 状态更新（docs/reports/189-half-go-issues.md）

- A1 ✅(P5 5556ca59)、A2 ✅(P6 388fdc9d)、A3 ✅(P8 1adaecd6 / P3c 已含)、A4 ✅(P7 35be462e) → 全 Go 同修列已标 commit。
- A5 🔧（B10 目录 stat 缓存 634ee1ee 入 go-full；inotify/首屏预热仍 ⏳）。
- B1/B2 ✅（B11 env parity 8f7e45ad；原先 master list 标「已含」有误，go-full 实际缺）。
- B8 ✅（go-full 已含 P3c；go 已 P8）；B9 ⏳（**三线均未修**，本次核对 `javsp_web/browser_stealth.py` 无 userAgentMetadata）。
- C1 🌐 不变；新增 §F 全量对照表 + §E 逐项 ✅/⏳。

## 5. 剩余清单（honest）

1. **B9** Python `browser_stealth.install` 缺 `userAgentMetadata`（生产/半 Go/全 Go 共用）— 本次无对应提交，未修。
2. **A5** inotify/事件驱动失效、首屏预热 — 只同步到 B10 目录 stat 快照。
3. **C1** NAS 家宽 A/B + 48h soak。
4. NAS 真机复验：P7 `--require-hardware`、P6 supervisor runbook、A3 `JAVSP_BROWSER_ENGINE=go` 四红框板。
5. CI（cgo+libwebp）在 GitHub 上实跑一次 / P9 全路由审计门禁后的统一镜像验收。
6. 仓库另有 `.github/workflows/docker-fnos.yml` 的 yamllint 行宽告警（P17/P19 引入的长 run 行），属既有风格，未改。