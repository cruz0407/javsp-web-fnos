# 209 半 Go 内存：Go 堆、缓存保留与可复用测量脚本

- 生成时间（UTC）：`2026-12-19T16:11:25Z`
- 基线：`origin/main` = `6d84604dce9b45226d434b1a9f84daaf1e5c90b7`，`origin/py-final` = `f68dc76c9af53253aa907a08f66b0e68d73dbb57`，本分支 HEAD = `6d84604dce9b45226d434b1a9f84daaf1e5c90b7`，分支 `cruz0407/halfgo-209`
- 平台：`Windows 11 (AMD64)` · CPU 逻辑核 12 · Python `3.12.10` · Go 二进制 sha256 `fe5e2bdcf5f8caef23273eca78be2eea5ba1ce71abca74edb0ce535a7d61b451`
- 采集能力：`cgroup=no PSS=no (Windows: Working Set + Private Bytes + Peak Working Set only)`

## 0. 摘要

- 全量：12 次实例运行（mixed 3 轮 + browse/preview/repeat 各 1 轮，66.6 分钟，0 错误）；每轮 Go/Python 各自新进程 + 独立 data 副本 + 同一媒体树/环境开关/请求序列；mixed 每轮 101 请求（overview×3 + 8 部详情爆发 + 两路预览排队/轮询/取图），两栈两路预览都实际重新生成（frames_done=1，非命中对方产物）。夹具 24 片、2 个 6s 测试视频（每部预览 1 帧）。
- mixed 3 轮中位（Windows 代理口径，无 cgroup/PSS）：稳态（空闲 15 分钟）树 Working Set Go **68.6** vs Python **93.3** MiB（Go −24.7 MiB / −26.5%）；峰值回落 Go 111.6 vs Python 117.4 MiB；同负载稳态与回落均低于 Python，目标达成。负载刚结束（t+0）时 Go 103.7 反而高于 Python 90.2（暂留页），1→5 分钟由 Go scavenger 释放约 33 MiB。
- 空闲曲线（mixed 中位，MiB）：Go 60s 102.8 → 300s 70.0 → 900s 68.6；Python 93.2 → 93.3 → 93.3（不回落）。Go 300→900s 仅 −1.4 MiB，无持续增长；Python 空闲 15 分钟不回落、`gc.collect()` 后不变、`msvcrt.heapmin()` 返回 None（Windows CRT 限制，Linux `malloc_trim` 未测）。
- Go 堆（mixed 中位）：基线 HeapAlloc 13.1 → after_load 39.2 → post_gc 29.9 MiB；HeapIdle/HeapReleased 在 idle_900s 为 158.6/157.7 MiB（scavenger 已归还 ~99% idle 页）；`/debug/free` 后 HeapReleased 160.9 ≈ HeapIdle 161.1。运行时 `gogc=100`、`memory_limit=MaxInt64`（未设 128MiB、未改 GOGC、无逐请求 GC）。
- post-GC 活对象增长（~+17–19 MiB）由 pprof 归因：`os.ReadFile` 19248kB = 预览 CJK 字体一次性缓存（19.25MB，三轮一致）；`encoding/json` 6.7–9.2MB + `reflect.growslice` 2.28MB = 库/详情 JSON 缓存；其余 <1MB；无随轮次或空闲持续推进的持有者（重复同批 5× 后 post_gc HeapAlloc 11.8MB，与仅浏览一次相同）。
- 峰值必须与稳态同时报告：采样树 Working Set 峰值中位 Go 181.5 vs Python 210.7 MiB（含 ffmpeg 子进程）；主进程高水位（Peak Working Set）中位 Go **215.9** vs Python **165.1** MiB。Go 高水位来自启动图搜索引的瞬态垃圾（gctrace：@44.9s 238→240→18 MB、heap_sys 峰值 ~243MB、post-GC live 仅 13MB），不是稳态/泄漏；作为后续优化项记录，不改扫描/详情算法。
- 启动与 CPU：/health 中位 Go 0.51s vs Python 5.33s；图搜就绪 Go 75.3s vs Python 14.1s（Go 为已知节流扫描）。负载阶段树 CPU 中位 Go 3.95s vs Python 6.52s（Go −39%）；空闲 15 分钟树 CPU Go 0.45s vs Python 3.92s。
- 延迟（mixed，剔除 r1 的 CPU 饥饿轮，r2+r3 合并，ms p50/p95）：Go detail 147/382、fanart_0 118/368、backdrop 171/419、cover_thumb 126/419、preview_queue 10/13、preview_image 6/17；Python detail 266/419、fanart_0 278/372、backdrop 127/366、cover_thumb 101/315、preview_queue 110/194、preview_image 35/57。mixed r1 Go 出现 detail p50 909ms / max 16.3s、backdrop max 17.5s 的尖峰：同段 gctrace gc125 mark 7.1s wall 仅 1.3s CPU，负载期 Go 平均只拿到 0.21 核（10.23 CPU/47.84s）；与本机其他工作组并发导致的 CPU 饥饿一致，r2/r3 未复现，不作为 Go 回归证据但如实保留。
- 分组对照（各 1 轮、空闲 60s，MiB）：仅浏览 Go 82.1 vs Python 89.4（采样峰值 107.4 vs 101.6，负载 CPU 3.95 vs 4.59s）；仅两路预览 Go 77.5 vs Python 88.3（采样峰值 145.5 vs 173.8，负载 CPU 0.38 vs 1.05s；Go post_gc live 29.7 含字体 19.25MB）；混合见上；重复同批 5× Go 88.1 vs Python 89.8（Go baseline 139MB 是启动垃圾未 GC，load 后 GC 到 11.8MB live；负载 CPU 2.53 vs 6.70s）。
- 改动（按证据）：① 新增默认关闭的回环诊断监听 `JAVSP_GO_DIAG_ADDR`（`/debug/memstats`、`/debug/gc`、`/debug/free`、`/debug/pprof/*`），用于同刻对齐 Go 堆与堆剖析；默认不创建监听、路由表不变。② 修复两路预览并发暴露的 `font.Face` 共享竞态（`x/image/vector.fixedLineTo` panic 使 Go 进程退出）：只缓存不可变 `*opentype.Font`，每次 `faceForSize` 返回新 Face，并新增并发回归测试。③ 新增可复用测量脚本 `scripts/bench_halfgo_memory.py`（Linux cgroup/PSS/anon-file 路径 + Windows 代理 + `--snapshot-pid` 同刻对账 + 4 组计划 + 3 轮 + 1/5/15 分钟 + 自然回落/GC 后/强制归还诊断 + `--self-test`）。未按证据新增内存上限或 GC 配置调整。
- 36.36 MB：截图 169.77 vs 133.41 不是同负载基线；本轮无法获取 8090/8092 同刻 cgroup/PSS（不碰 NAS），只给出对账等式、可归因项与保留残差（见 §9）；本机同类对照表明 Go 稳态/回落低于 Python 但主进程高水位高于 Python，证明不能用单次截图、峰值或相加 RSS 推断泄漏。
- 210 预读（只读脱敏，详见 §11）：7 部影片×9 资源在两个 `v` 下各请求一次（63 条重复，占 426 的 14.8%，重复批次 4.51MB）；63 对中 56 对 `content.size` 完全一致，仅 `cover/0?thumbnail=true` 7 对不同（派生缩略图字节/ETag）；1b170a1e3d04 详情 TTFB 933.7ms / total 948.3ms；39223f1fbeb6 详情 status 0 是客户端排队 1181.8ms 后中止（不计服务端耗时）；六连接 fanart blocked 最高 611ms、wait 781ms；概览 304 等待 965ms 为单例离群。
- 验证：`go vet ./...` 0 问题；`go test ./... -count=1` 全部包 ok（含 `internal/imaging` 并发回归与 `internal/wire` memdiag 测试）；`bench_halfgo_memory.py --self-test` OK；测量 12/12 次 0 错误。未验证项见 §12（Linux cgroup/PSS 与 NAS 同刻对账、10k 大库缓存、`-race`、长视频多帧预览、全量 Python 栈行为）。

## 0.1 本轮改动清单

- `go/internal/wire/memdiag.go`（新增，默认关闭）：仅当环境变量 `JAVSP_GO_DIAG_ADDR` 为非空回环地址时，在回环上启动诊断监听，提供 `GET /debug/memstats`（HeapAlloc/HeapInuse/HeapIdle/HeapReleased/HeapSys/NumGC/Goroutines/GOGC/MemoryLimit）、`POST /debug/gc`（runtime.GC）、`POST /debug/free`（debug.FreeOSMemory）与 `/debug/pprof/{heap,goroutine,profile}`。未设置时不创建监听/处理器/路由，231 路由表不变；只接受回环地址（0.0.0.0/非回环直接报错）。`go/internal/wire/app.go` 在 `New` 末尾启动并在 `Close` 关闭；`go/internal/wire/memdiag_test.go` 覆盖回环校验、默认不启用、memstats/gc/free/pprof 与关闭后端口消失。
- `go/internal/imaging/collage.go`（修复）：`opentype.Face` 内含可复用的 rasterizer/mask/sfnt buffer，不是并发安全的；原 `fontCache` 按字号共享同一个 Face，本轮“两路预览”并发生成时在 `x/image/vector.fixedLineTo` 触发 `slice bounds out of range [143:140]` panic 导致 Go 进程退出（已由崩溃日志与栈确认，位于 `drawTimestamp → drawTextStroke → drawText → font.Drawer.DrawString → opentype.Face.Glyph`）。改为只缓存不可变的 `*opentype.Font`，`faceForSize` 每次返回新 Face；`go/internal/imaging/collage_test.go` 新增 `TestComposeConcurrentFacesAreIsolated`（8 goroutine × 3 轮并发 Compose，且断言两次 `faceForSize` 不是同一实例）。
- `scripts/bench_halfgo_memory.py`（新增，可复用测量脚本）：两栈各一份独立 `data/` 副本、同一媒体树/同一环境开关/同一请求序列；同轮内两栈负载串行（避免相互 CPU/解码干扰），空闲检查点按各自负载结束时刻取 1/5/15 分钟；支持 `mixed/browse/preview/repeat` 四组、`--plans` 轮次与空闲计划、每轮 Go 堆 pprof、诊断 GC/强制归还、`--snapshot-pid` 对运行中进程取同刻快照（供容器内 cgroup/PSS 对账）、`--render-from` 重渲染报告、`--self-test`（解析/汇总/渲染纯函数自测）。Linux 下采集 cgroup v2/v1 `memory.current`+`memory.stat` 与 `/proc/<pid>/smaps_rollup` PSS/Private_Dirty、`/proc/<pid>/status` RssAnon/RssFile；Windows 下自动退化为 Working Set/Private/Peak Working Set。Python 侧通过 harness 自建 `sitecustomize.py`（临时目录，不改仓库 Python 代码）提供 `/debug/mem`、`/debug/gc`、`/debug/trim` 诊断端点。
- `docs/reports/209-halfgo.md`（本报告）与 `docs/reports/209-evidence/har-stats.json`（只读 HAR 脱敏统计聚合）。未改 Python 栈、未改进程管理/详情算法、未改 go-full、未碰 NAS。

## 1. 口径与复用方式

测量脚本 `scripts/bench_halfgo_memory.py`：每个实例一份独立数据副本（`data/` 复制、同一媒体树、同一组环境开关），按相同请求序列驱动；同一轮内 Go 与 Python 的负载阶段**串行**执行（避免一方解码/ffmpeg 污染另一方的延迟与 CPU），空闲检查点按各自负载结束后 1/5/15 分钟取点；每轮至少 3 轮。

| 维度 | Linux / 容器口径（CI/生产） | 本机 Windows 口径 |
| --- | --- | --- |
| 整组工作集 | cgroup v2 `memory.current` + `memory.stat`（anon/file/kernel/slab/sock/shmem） | 无 cgroup；以进程树 Working Set 合计近似 |
| 单进程 | `/proc/<pid>/smaps_rollup` PSS、Private_Dirty；`/proc/<pid>/status` RssAnon/RssFile/VmHWM | psutil `wset`(≈RSS)、`private`、`peak_wset`；无 PSS/anon/file 拆分 |
| Go 堆 | `JAVSP_GO_DIAG_ADDR` 回环端口 `/debug/memstats`（HeapAlloc/HeapIdle/HeapReleased/NumGC）+ `GODEBUG=gctrace,scavtrace` 日志 | 同左（本机回环可用） |
| 诊断控制 | Go: `POST /debug/gc`、`/debug/free`；Python: harness 自建 `sitecustomize` 的 `/debug/gc`、`/debug/trim` | 同左（仅诊断，不进入请求路径） |
| 峰值/CPU/延迟 | 采样树 RSS 最大值；树 CPU 秒（/proc stat）；请求 p50/p95/max | 采样树 Working Set/Private 最大值；psutil CPU 秒；请求 p50/p95/max |

复用命令（Linux CI / 容器内同样可用；`--snapshot-pid` 可对 8090/8092 容器内主进程取同刻 cgroup/PSS 快照）：

```bash
python scripts/bench_halfgo_memory.py --seed --films 24 \
  --go-binary go/javsp-go --python python \
  --plans 'mixed=3@60,300,900;browse=1@60;preview=1@60;repeat=1@60' \
  --report out/memory.md --json out/memory.json
python scripts/bench_halfgo_memory.py --snapshot-pid <pid> --snapshot-seconds 30
python scripts/bench_halfgo_memory.py --self-test
```

## 2. 环境与限制

- 本机为 Windows 11（无 Docker、无 WSL、无 cgroup）：无法采集 cgroup v2 `memory.current`/`memory.stat`（working set、anon/file/kernel/slab/sock）、`/proc/<pid>/smaps_rollup` 的 PSS/Private_Dirty、RssAnon/RssFile 与容器 page cache；JSON 中这些字段为 `null`，以进程树 Working Set（≈RSS）+ Private Bytes + 每进程 Peak Working Set（`peak_wset`）作为代理指标。Linux 采集路径已在同一脚本实现（`sample_cgroup`、`_proc_pid_metrics_linux`、`/proc/<pid>/stat` CPU），但本机未执行。
- 本机同时存在其他工作组的隔离进程（210/211/212 的服务器与浏览器实例），CPU 与延迟受共享机器噪声影响；每轮 p50/p95 仅作同轮相对比较，不作绝对门槛。内存按进程计量，不受他进程占用影响（系统级工作集裁剪除外）。
- 截图 169.77/133.41 MB 的原口径（是否同一挂钟时刻的 `docker stats`/cgroup working set、是否同负载）本机无法复现，本轮不碰 NAS；36.36 MB 差额只给出对账公式、可归因项与未解释残差，不作实测结论。
- 夹具为 `scripts/detail_gate.py` 的媒体库形态（24 部影片、每片 4–12 张 extrafanart 剧照 + poster/fanart/preview + trim 库），并用 ffmpeg 生成 2 部真实 mp4 作为“两路预览”目标（每栈负载前都删除这两部的 preview.jpg，确保两栈各自重新执行 ffmpeg 抽帧 + 拼图，而不是命中对方产物）。不是 NAS 全库（305 部/10k 规模）；大库 `collection` LRU 未在大规模下实测。
- Windows 上 Python 侧 `msvcrt.heapmin()` 返回 None 且工作集基本不变（`gc.collect()` 后同样），属 Windows CRT/obmalloc 行为；Linux 的 `malloc_trim(0)` 诊断路径已实现但本机未跑。
- Go 二进制为本分支 HEAD + 本轮改动（`go/internal/wire/memdiag.go`、`go/internal/imaging/collage.go` 并发修复）用 Go 1.22.10 windows/amd64 本地构建；非 CI 交叉编译。`go test -race` 本机无 gcc 未跑（同 207 报告限制）。
- Go 侧 `GODEBUG=gctrace=1,scavtrace=1` 仅用于采集堆/回收事件；`JAVSP_GO_DIAG_ADDR` 默认空、仅回环、仅诊断端点，不影响默认路由表与线上行为。GC/强制归还仅由测量脚本在空闲检查点显式调用，服务本身没有任何逐请求 GC。
- pprof `inuse_space` 在未强制 GC 的采样点可能包含尚未清扫的垃圾；持有者归因只用 `post_gc` 点（脚本先 POST /debug/gc 再取堆画像）。

## 3. 分轮原始结果

| 组 | 轮 | 栈 | 启动 /health | 图搜就绪 | 请求 | 错误 | 负载 s | 负载峰值树 RSS | 负载后树 RSS | 稳态(最后空闲) | 峰值回落 | 空闲增长/min | 负载 CPU s |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| browse | 1 | go | 2399.4 ms | 116.75 s | 97 | 0 | 6.65 | 107.4 MiB | 89.8 MiB | 82.1 MiB | 25.2 MiB | — | 3.95 |
| browse | 1 | python | 8940.2 ms | 16.46 s | 97 | 0 | 7.91 | 101.6 MiB | 86.7 MiB | 89.4 MiB | 12.2 MiB | — | 4.59 |
| mixed | 1 | go | 507.9 ms | 75.31 s | 101 | 0 | 47.84 | 160.8 MiB | 94.4 MiB | 68.6 MiB | 92.2 MiB | -1.84 | 10.23 |
| mixed | 1 | python | 5334.3 ms | 15.32 s | 101 | 0 | 10.23 | 210.7 MiB | 93.3 MiB | 93.3 MiB | 117.4 MiB | 0.0 | 7.58 |
| mixed | 2 | go | 512.6 ms | 58.2 s | 101 | 0 | 3.28 | 181.5 MiB | 130.5 MiB | 69.9 MiB | 111.6 MiB | -2.35 | 3.69 |
| mixed | 2 | python | 2126.9 ms | 12.23 s | 101 | 0 | 5.07 | 157.9 MiB | 90.2 MiB | 93.7 MiB | 64.3 MiB | 0.03 | 5.69 |
| mixed | 3 | go | 1545.8 ms | 177.86 s | 101 | 0 | 9.61 | 217.8 MiB | 103.7 MiB | 64.8 MiB | 152.9 MiB | -2.78 | 3.95 |
| mixed | 3 | python | 5779.2 ms | 14.06 s | 101 | 0 | 5.84 | 212.1 MiB | 89.0 MiB | 92.5 MiB | 119.5 MiB | 0.03 | 6.52 |
| preview | 1 | go | 6164.0 ms | 89.63 s | 4 | 0 | 7.05 | 145.5 MiB | 77.5 MiB | 77.5 MiB | 68.0 MiB | — | 0.38 |
| preview | 1 | python | 2105.6 ms | 12.9 s | 4 | 0 | 6.0 | 173.8 MiB | 82.7 MiB | 88.3 MiB | 85.5 MiB | — | 1.05 |
| repeat | 1 | go | 1602.0 ms | 295.84 s | 240 | 0 | 7.66 | 186.0 MiB | 88.1 MiB | 88.1 MiB | 98.0 MiB | — | 2.53 |
| repeat | 1 | python | 4229.0 ms | 16.28 s | 240 | 0 | 7.03 | 102.2 MiB | 87.4 MiB | 89.8 MiB | 12.4 MiB | — | 6.7 |

## 4. 同组对齐：Python vs Go（各轮中位）

| 组 | 指标 | Python | Go | 差值（Go−Py） |
| --- | --- | ---: | ---: | ---: |
| browse | 稳态树 RSS (MiB) | 89.43 | 82.12 | -7.31 |
| browse | 负载峰值树 RSS (MiB) | 101.6 | 107.36 | 5.76 |
| browse | 主进程高水位 (MiB) | 123.84 | 109.77 | -14.07 |
| browse | 负载后树 RSS (MiB) | 86.68 | 89.8 | 3.12 |
| browse | 峰值回落 (MiB) | 12.17 | 25.24 | 13.07 |
| browse | 空闲增长/分 (MiB) | — | — | — |
| browse | 负载 CPU s | 4.59 | 3.95 | -0.64 |
| browse | 启动 /health ms | 8940.2 | 2399.4 | -6540.8 |
| mixed | 稳态树 RSS (MiB) | 93.31 | 68.57 | -24.74 |
| mixed | 负载峰值树 RSS (MiB) | 210.71 | 181.52 | -29.19 |
| mixed | 主进程高水位 (MiB) | 165.06 | 215.89 | 50.83 |
| mixed | 负载后树 RSS (MiB) | 90.16 | 103.72 | 13.56 |
| mixed | 峰值回落 (MiB) | 117.4 | 111.59 | -5.81 |
| mixed | 空闲增长/分 (MiB) | 0.031 | -2.345 | -2.376 |
| mixed | 负载 CPU s | 6.52 | 3.95 | -2.57 |
| mixed | 启动 /health ms | 5334.3 | 512.6 | -4821.7 |
| preview | 稳态树 RSS (MiB) | 88.28 | 77.48 | -10.8 |
| preview | 负载峰值树 RSS (MiB) | 173.8 | 145.49 | -28.31 |
| preview | 主进程高水位 (MiB) | 92.71 | 98.64 | 5.93 |
| preview | 负载后树 RSS (MiB) | 82.68 | 77.47 | -5.21 |
| preview | 峰值回落 (MiB) | 85.52 | 68.0 | -17.52 |
| preview | 空闲增长/分 (MiB) | — | — | — |
| preview | 负载 CPU s | 1.05 | 0.38 | -0.67 |
| preview | 启动 /health ms | 2105.6 | 6164.0 | 4058.4 |
| repeat | 稳态树 RSS (MiB) | 89.83 | 88.06 | -1.77 |
| repeat | 负载峰值树 RSS (MiB) | 102.23 | 186.04 | 83.81 |
| repeat | 主进程高水位 (MiB) | 129.51 | 186.36 | 56.85 |
| repeat | 负载后树 RSS (MiB) | 87.4 | 88.06 | 0.66 |
| repeat | 峰值回落 (MiB) | 12.4 | 97.98 | 85.58 |
| repeat | 空闲增长/分 (MiB) | — | — | — |
| repeat | 负载 CPU s | 6.7 | 2.53 | -4.17 |
| repeat | 启动 /health ms | 4229.0 | 1602.0 | -2627.0 |

> 说明：§4 的“空闲增长/min”是各栈 `idle_60s → idle_900s` 的 Working Set 斜率（MiB/min）：Go 为负值表示 1–5 分钟内 scavenger 仍在释放（继续回落），不是增长；Python 近似 0 表示不回落。§4 的“负载峰值树 RSS”是负载窗口内采样最大值（含 ffmpeg 子进程），“主进程高水位”是进程生命周期 Peak Working Set（含启动与图搜扫描阶段，Windows 下以 psutil `peak_wset` 读取；Linux 对应 VmHWM）。仅有 60s 空闲的分组“峰值回落”按最后一次（60s）空闲点计算。

## 5. 延迟（同组各轮合并的请求样本）

| 组 | 栈 | 端点 | 次数 | p50 ms | p95 ms | max ms | 错误 |
| --- | --- | --- | ---: | ---: | ---: | ---: | ---: |
| browse | python | backdrop | 8 | 461.5 | 800.11 | 800.11 | 0 |
| browse | python | cover_thumb | 8 | 504.39 | 799.27 | 799.27 | 0 |
| browse | python | detail | 8 | 626.43 | 859.77 | 859.77 | 0 |
| browse | python | fanart_0 | 8 | 582.48 | 722.18 | 722.18 | 0 |
| browse | python | fanart_1 | 8 | 479.64 | 889.7 | 889.7 | 0 |
| browse | python | fanart_2 | 8 | 492.91 | 818.06 | 818.06 | 0 |
| browse | python | fanart_3 | 8 | 581.63 | 795.05 | 795.05 | 0 |
| browse | python | fanart_4 | 7 | 271.5 | 456.54 | 456.54 | 0 |
| browse | python | fanart_5 | 7 | 241.36 | 350.23 | 350.23 | 0 |
| browse | python | overview | 3 | 158.03 | 550.19 | 550.19 | 0 |
| browse | python | playback | 8 | 617.98 | 1089.79 | 1089.79 | 0 |
| browse | python | preview | 8 | 682.16 | 1413.93 | 1413.93 | 0 |
| browse | python | preview_status | 8 | 614.2 | 903.64 | 903.64 | 0 |
| browse | go | backdrop | 8 | 340.73 | 777.59 | 777.59 | 0 |
| browse | go | cover_thumb | 8 | 282.82 | 679.39 | 679.39 | 0 |
| browse | go | detail | 8 | 298.13 | 457.89 | 457.89 | 0 |
| browse | go | fanart_0 | 8 | 399.73 | 748.95 | 748.95 | 0 |
| browse | go | fanart_1 | 8 | 510.38 | 809.7 | 809.7 | 0 |
| browse | go | fanart_2 | 8 | 461.02 | 1815.12 | 1815.12 | 0 |
| browse | go | fanart_3 | 8 | 426.31 | 2009.51 | 2009.51 | 0 |
| browse | go | fanart_4 | 7 | 505.69 | 1851.05 | 1851.05 | 0 |
| browse | go | fanart_5 | 7 | 446.15 | 1841.21 | 1841.21 | 0 |
| browse | go | overview | 3 | 105.35 | 132.49 | 132.49 | 0 |
| browse | go | playback | 8 | 78.33 | 132.22 | 132.22 | 0 |
| browse | go | preview | 8 | 196.23 | 614.17 | 614.17 | 0 |
| browse | go | preview_status | 8 | 45.36 | 98.93 | 98.93 | 0 |
| mixed | python | backdrop | 24 | 126.57 | 284.09 | 365.97 | 0 |
| mixed | python | cover_thumb | 24 | 101.44 | 293.93 | 314.91 | 0 |
| mixed | python | detail | 24 | 277.86 | 419.07 | 419.99 | 0 |
| mixed | python | fanart_0 | 24 | 259.57 | 368.64 | 371.51 | 0 |
| mixed | python | fanart_1 | 24 | 248.39 | 402.6 | 411.59 | 0 |
| mixed | python | fanart_2 | 24 | 236.91 | 371.95 | 383.74 | 0 |
| mixed | python | fanart_3 | 24 | 225.58 | 375.62 | 457.01 | 0 |
| mixed | python | fanart_4 | 21 | 167.78 | 318.03 | 457.31 | 0 |
| mixed | python | fanart_5 | 21 | 150.81 | 271.47 | 457.21 | 0 |
| mixed | python | overview | 9 | 17.94 | 64.45 | 64.45 | 0 |
| mixed | python | playback | 24 | 302.54 | 417.5 | 423.61 | 0 |
| mixed | python | preview | 24 | 305.22 | 504.36 | 665.86 | 0 |
| mixed | python | preview_image | 6 | 45.98 | 113.2 | 113.2 | 0 |
| mixed | python | preview_queue | 6 | 118.73 | 222.48 | 222.48 | 0 |
| mixed | python | preview_status | 24 | 254.97 | 386.02 | 401.06 | 0 |
| mixed | go | backdrop | 24 | 220.13 | 6903.64 | 17470.46 | 0 |
| mixed | go | cover_thumb | 24 | 203.82 | 6902.84 | 17622.47 | 0 |
| mixed | go | detail | 24 | 211.94 | 4486.4 | 16343.14 | 0 |
| mixed | go | fanart_0 | 24 | 205.07 | 6901.66 | 9584.35 | 0 |
| mixed | go | fanart_1 | 24 | 236.06 | 6759.11 | 17615.7 | 0 |
| mixed | go | fanart_2 | 24 | 271.21 | 6620.23 | 17637.09 | 0 |
| mixed | go | fanart_3 | 24 | 249.67 | 8214.96 | 17617.98 | 0 |
| mixed | go | fanart_4 | 21 | 309.63 | 6194.87 | 17563.31 | 0 |
| mixed | go | fanart_5 | 21 | 308.4 | 3574.99 | 17578.35 | 0 |
| mixed | go | overview | 9 | 67.2 | 189.14 | 189.14 | 0 |
| mixed | go | playback | 24 | 10.54 | 1019.84 | 1596.13 | 0 |
| mixed | go | preview | 24 | 53.72 | 1193.28 | 4327.13 | 0 |
| mixed | go | preview_image | 6 | 6.01 | 16.69 | 16.69 | 0 |
| mixed | go | preview_queue | 6 | 10.89 | 58.3 | 58.3 | 0 |
| mixed | go | preview_status | 24 | 16.29 | 996.91 | 1877.75 | 0 |
| preview | python | preview_image | 2 | 134.91 | 384.21 | 384.21 | 0 |
| preview | python | preview_queue | 2 | 394.76 | 526.43 | 526.43 | 0 |
| preview | go | preview_image | 2 | 4.43 | 5.54 | 5.54 | 0 |
| preview | go | preview_queue | 2 | 158.79 | 306.73 | 306.73 | 0 |
| repeat | python | backdrop | 20 | 85.3 | 231.34 | 299.73 | 0 |
| repeat | python | cover_thumb | 20 | 61.41 | 123.22 | 157.56 | 0 |
| repeat | python | detail | 20 | 95.62 | 251.35 | 303.88 | 0 |
| repeat | python | fanart_0 | 20 | 98.37 | 162.3 | 171.23 | 0 |
| repeat | python | fanart_1 | 20 | 79.6 | 139.96 | 289.02 | 0 |
| repeat | python | fanart_2 | 20 | 84.32 | 229.39 | 283.51 | 0 |
| repeat | python | fanart_3 | 20 | 85.83 | 160.75 | 309.32 | 0 |
| repeat | python | fanart_4 | 20 | 91.21 | 161.22 | 290.98 | 0 |
| repeat | python | fanart_5 | 20 | 78.13 | 161.66 | 288.43 | 0 |
| repeat | python | playback | 20 | 90.45 | 265.02 | 303.85 | 0 |
| repeat | python | preview | 20 | 130.69 | 272.37 | 519.37 | 0 |
| repeat | python | preview_status | 20 | 123.29 | 229.3 | 237.8 | 0 |
| repeat | go | backdrop | 20 | 9.79 | 696.14 | 2490.84 | 0 |
| repeat | go | cover_thumb | 20 | 10.84 | 452.64 | 1322.94 | 0 |
| repeat | go | detail | 20 | 13.19 | 292.05 | 320.57 | 0 |
| repeat | go | fanart_0 | 20 | 13.69 | 662.84 | 2345.96 | 0 |
| repeat | go | fanart_1 | 20 | 17.61 | 593.8 | 2449.19 | 0 |
| repeat | go | fanart_2 | 20 | 29.82 | 658.72 | 2311.25 | 0 |
| repeat | go | fanart_3 | 20 | 36.95 | 649.39 | 2223.27 | 0 |
| repeat | go | fanart_4 | 20 | 22.27 | 632.69 | 2397.38 | 0 |
| repeat | go | fanart_5 | 20 | 24.94 | 489.2 | 2310.65 | 0 |
| repeat | go | playback | 20 | 12.43 | 40.89 | 41.16 | 0 |
| repeat | go | preview | 20 | 13.38 | 66.74 | 201.7 | 0 |
| repeat | go | preview_status | 20 | 9.75 | 45.69 | 106.62 | 0 |

## 6. Go 堆存活 / 释放量（同轮点）

| 组 | 轮 | 点 | HeapAlloc (MiB) | HeapIdle (MiB) | HeapReleased (MiB) | HeapSys (MiB) | NumGC | Goroutines |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| mixed | 1 | start | 13.06 | 228.09 | 206.66 | 243.38 | 123 | 17 |
| mixed | 1 | baseline | 13.11 | 228.06 | 206.66 | 243.38 | 123 | 17 |
| mixed | 1 | before_load | 14.78 | 226.33 | 206.59 | 243.35 | 123 | 17 |
| mixed | 1 | after_load | 38.6 | 199.91 | 179.61 | 241.72 | 141 | 17 |
| mixed | 1 | idle_60s | 38.69 | 199.9 | 179.61 | 241.72 | 141 | 17 |
| mixed | 1 | idle_300s | 30.08 | 208.75 | 202.73 | 241.72 | 143 | 17 |
| mixed | 1 | idle_900s | 30.07 | 208.76 | 205.57 | 241.72 | 148 | 17 |
| mixed | 1 | post_gc | 29.89 | 208.94 | 205.57 | 241.72 | 149 | 17 |
| mixed | 1 | post_free | 29.91 | 208.89 | 208.87 | 241.72 | 150 | 17 |
| mixed | 2 | start | 20.15 | 56.72 | 38.43 | 79.19 | 132 | 17 |
| mixed | 2 | baseline | 21.15 | 55.66 | 38.43 | 79.16 | 132 | 20 |
| mixed | 2 | before_load | 22.78 | 54.0 | 38.43 | 79.13 | 132 | 20 |
| mixed | 2 | after_load | 39.83 | 98.61 | 43.01 | 141.72 | 151 | 20 |
| mixed | 2 | idle_60s | 39.93 | 98.59 | 69.93 | 141.72 | 151 | 17 |
| mixed | 2 | idle_300s | 32.86 | 106.34 | 102.84 | 141.69 | 153 | 17 |
| mixed | 2 | idle_900s | 32.85 | 106.42 | 102.92 | 141.69 | 158 | 17 |
| mixed | 2 | post_gc | 30.04 | 108.57 | 102.84 | 141.69 | 159 | 17 |
| mixed | 2 | post_free | 29.91 | 108.73 | 105.2 | 141.72 | 160 | 17 |
| mixed | 3 | start | 11.73 | 180.92 | 130.18 | 195.25 | 104 | 17 |
| mixed | 3 | baseline | 11.79 | 180.86 | 168.37 | 195.25 | 104 | 17 |
| mixed | 3 | before_load | 13.44 | 179.16 | 168.37 | 195.23 | 104 | 17 |
| mixed | 3 | after_load | 39.17 | 151.33 | 118.63 | 193.62 | 127 | 17 |
| mixed | 3 | idle_60s | 39.26 | 151.32 | 118.63 | 193.62 | 127 | 17 |
| mixed | 3 | idle_300s | 32.62 | 158.58 | 157.7 | 193.59 | 129 | 17 |
| mixed | 3 | idle_900s | 32.61 | 158.59 | 157.7 | 193.59 | 134 | 17 |
| mixed | 3 | post_gc | 29.79 | 160.84 | 157.7 | 193.62 | 135 | 17 |
| mixed | 3 | post_free | 29.61 | 161.07 | 160.89 | 193.66 | 136 | 17 |
| browse | 1 | start | 20.58 | 52.12 | 34.98 | 75.12 | 135 | 18 |
| browse | 1 | baseline | 20.65 | 52.11 | 34.98 | 75.12 | 135 | 18 |
| browse | 1 | before_load | 22.29 | 50.4 | 34.98 | 75.1 | 135 | 18 |
| browse | 1 | after_load | 30.44 | 48.05 | 23.04 | 81.97 | 160 | 18 |
| browse | 1 | idle_60s | 30.54 | 48.05 | 30.26 | 81.97 | 160 | 17 |
| browse | 1 | post_gc | 11.32 | 67.35 | 55.69 | 81.97 | 161 | 17 |
| browse | 1 | post_free | 10.96 | 67.89 | 62.34 | 81.97 | 162 | 17 |
| preview | 1 | start | 14.38 | 58.66 | 47.59 | 75.28 | 127 | 20 |
| preview | 1 | baseline | 14.43 | 58.61 | 47.59 | 75.28 | 127 | 17 |
| preview | 1 | before_load | 16.01 | 56.96 | 47.59 | 75.23 | 127 | 17 |
| preview | 1 | after_load | 38.84 | 33.32 | 25.69 | 74.91 | 128 | 17 |
| preview | 1 | idle_60s | 38.93 | 33.31 | 25.69 | 74.91 | 128 | 17 |
| preview | 1 | post_gc | 29.71 | 42.62 | 31.66 | 74.97 | 129 | 17 |
| preview | 1 | post_free | 29.5 | 42.91 | 42.83 | 74.97 | 130 | 17 |
| repeat | 1 | start | 94.05 | 17.42 | 2.63 | 115.06 | 120 | 17 |
| repeat | 1 | baseline | 94.11 | 17.42 | 2.63 | 115.06 | 120 | 17 |
| repeat | 1 | before_load | 95.77 | 15.91 | 2.59 | 115.07 | 120 | 17 |
| repeat | 1 | after_load | 41.55 | 114.86 | 104.64 | 161.09 | 129 | 18 |
| repeat | 1 | idle_60s | 41.64 | 114.86 | 104.64 | 161.09 | 129 | 17 |
| repeat | 1 | post_gc | 11.82 | 145.59 | 123.55 | 161.12 | 130 | 17 |
| repeat | 1 | post_free | 10.77 | 147.36 | 147.32 | 161.12 | 131 | 17 |

## 7. 诊断状态：自然回落 / GC 后存活 / 强制归还后驻留

| 组 | 轮 | 栈 | 最后空闲树 RSS | GC 后树 RSS | 强制归还后树 RSS | Go HeapAlloc(GC后) | Go HeapReleased(强制归还后) |
| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: |
| mixed | 1 | go | 68.6 MiB | 68.6 MiB | 65.3 MiB | 29.9 MiB | 208.9 MiB |
| mixed | 1 | python | 93.3 MiB | 88.0 MiB | 88.0 MiB | — | — |
| mixed | 2 | go | 69.9 MiB | 70.0 MiB | 67.8 MiB | 30.0 MiB | 105.2 MiB |
| mixed | 2 | python | 93.7 MiB | 91.8 MiB | 91.8 MiB | — | — |
| mixed | 3 | go | 64.8 MiB | 64.8 MiB | 61.7 MiB | 29.8 MiB | 160.9 MiB |
| mixed | 3 | python | 92.5 MiB | 90.8 MiB | 90.8 MiB | — | — |
| browse | 1 | go | 82.1 MiB | 56.7 MiB | 50.1 MiB | 11.3 MiB | 62.3 MiB |
| browse | 1 | python | 89.4 MiB | 87.2 MiB | 87.2 MiB | — | — |
| preview | 1 | go | 77.5 MiB | 71.5 MiB | 60.7 MiB | 29.7 MiB | 42.8 MiB |
| preview | 1 | python | 88.3 MiB | 88.3 MiB | 88.3 MiB | — | — |
| repeat | 1 | go | 88.1 MiB | 69.2 MiB | 45.5 MiB | 11.8 MiB | 147.3 MiB |
| repeat | 1 | python | 89.8 MiB | 86.0 MiB | 86.0 MiB | — | — |

> 注：cgroup 表（脚本中的 §8）仅在 Linux cgroup v1/v2 环境可用时输出；本机 Windows 无 cgroup（JSON 中 `cgroup` 为 `null`），故无 §8 表。

## 9. 36.36 MB 差额对账（第二轮）

- 截图数字 169.77 − 133.41 = 36.36 MB，原方案已注明“不是同负载基线”；第二轮进一步给出：两边主进程 RSS 差仅约 14.7 MiB，辅助进程 RSS 合计反而 Python 更大——因此不能用“相加 RSS”推断 fork 共享或堆泄漏。
- 同一挂钟时刻的对账等式：`cgroup.working_set = anon + file + kernel(含 slab/sock/stack 等已计入项)`；`ΣRSS = ΣPSS + 共享页被重复计入的部分`；共享页在 PSS 中按共享进程数分摊。可归因差 = Δanon(进程私有/匿名) + Δfile(page cache，含未映射到进程的媒体/派生图/字体读放大) + Δkernel + Δshmem；残差 = working_set − 上述四项之和，必须保留。
- 36.36 MB 不能落在“主进程 RSS 差”之外由辅助进程 RSS 补齐：Python 辅助进程（桥接/桌面/Chromium 等）共享页重复计数更大，其 RSS 合计更大不代表 PSS 更大；Go 侧更大的可能项是 file page cache（含 19.25MB 字体文件读取与预览/剧照读放大）与 kernel 侧（连接、页表、slab），以及两实例不同请求序列的瞬时 anon。
- 本机可复算的同类账（Windows 代理，见 §3/§4）：同轮空闲时 Go 主进程 Working Set 与 Peak、Python 主进程 Working Set 与 Peak、以及两侧 Private Bytes 的对照见 §4；峰值排序与稳态排序常相反，证明截图的瞬时差不能代表稳态或泄漏。
- 36.36 MB 的实测归因需要 8090/8092 容器同一时刻的 cgroup `memory.stat` + 各进程 `smaps_rollup`：用 `python scripts/bench_halfgo_memory.py --snapshot-pid <pid> --snapshot-seconds 30 --json <out>` 在两个容器内同一挂钟时刻执行；本轮不碰 NAS，故该项保持未解释残差（不写成堆泄漏结论）。

## 10. 静态缓存/保留审计

| 持有者 | 位置 | 值类型/上界 | 结论 |
| --- | --- | --- | --- |
| placeholderCache | `go/internal/artwork/stillcache.go:133` | LRU 2048 × bool | 有界（<0.1MB）；占位判定缓存 |
| signatureCache | `go/internal/artwork/stillcache.go:133` | LRU 512 × stillSignature（32B digest+aspect+32×32×3 thumb ≈3.2KB） | 有界 ≤~1.6MB；冷详情解码后常驻；实测相关 ~0.5MB |
| stillFlights | `go/internal/artwork/stillcache.go:260` | in-flight map，按 stillStatKey 合并，完成即删 | 瞬态；无累积 |
| galleryOrders | `go/internal/artwork/revalcache.go:153` | LRU 256 个 gallery 路径列表 | 有界（几十 KB 级） |
| resolvedDirs / resolvedCacheKeyDirs | `go/internal/artwork/stillcache.go:44; go/internal/imaging/cachekey.go:38` | sync.Map，每已见目录 1 条（key/value 为路径字符串） | 按已见目录数线性（10k 库约数 MB 上限），非逐请求泄漏；无大库证据，本轮未改，列为观察项 |
| preview 字体字节+解析表 | `go/internal/imaging/collage.go:127-165` | 1 份字体（本机 19.25MB，`os.ReadFile`）+ 解析表；首次生成预览后常驻 | pprof post_gc 实测 19248kB flat；一次性、有界、为 CJK 预览文本与 PY 布局一致所需。去掉缓存可再降 ~19MB 稳态但每次预览 +读盘/解析，本轮保留并记录 |
| font.Face | `go/internal/imaging/collage.go faceForSize` | 修复前：每 size 共享 1 个 opentype.Face（内含可复用 rasterizer/mask/sfnt buffer）；修复后：每次调用返回新 Face，只缓存不可变 *opentype.Font | 已按本轮证据修复：两路预览并发时共享 Face 竞态导致 x/image/vector panic（slice bounds out of range）而进程崩溃；已加并发回归测试 TestComposeConcurrentFacesAreIsolated |
| collection LRU | `go/internal/httpsrv/library.go:1309` | LRU 8 × collectionEntry（每个含全库影片 *OrderedMap + orders/keys 变体索引） | 无字节预算、条目数固定 8；24 片夹具 post_gc 中 JSON 解码常驻 ~6.9MB；NAS 305 片/10k 规模未在本机验证 → 大库验证项 |
| responseCache | `go/internal/httpsrv/library.go:1312` | LRU 64 × cacheResponse（OrderedMap+payload 字节） | 有界 64 条；大 limit 响应单条可到 MB 级；本轮未改 |
| statDirCache | `go/internal/httpsrv/library_statcache.go:117` | dirs ≤16384、paths ≤400000，越界整表清空；目录签名失效 | 有界；只存 bool 可用性判定 |
| MetricsCache | `go/internal/httpsrv/metrics_cache.go` | 单条 OrderedMap，0.5s TTL | 有界 |
| SessionStore | `go/internal/httpsrv/auth.go:138` | map[token]SessionRecord，登录插入，过期只在 Lookup 时删除 | 每登录 ~100B，无定时清扫但量级极小；观察项 |
| downloader snapshot Cache | `go/internal/downloaders/download_cache.go:39` | map[configHash]snapshotEntry，5s TTL，不淘汰 | 按不同下载器配置数（很小）；观察项 |
| Task Manager maps / recoveredOnce | `go/internal/tasks/queue.go` | logs/processes/cancelled/deleted 按 taskID、完成即 delete；日志行数上限 MaxLogLines；recoveredOnce 每 (db,task) 一次 | 有界 |
| gzipMiddleware | `go/internal/httpsrv/response.go:151` | 每请求 bytes.Buffer 全量缓冲 + gzip.BestCompression（image 等 content-type 排除） | 瞬态，按并发×响应体大小；不计常驻 |
| imagesearch index | `go/internal/imagesearch/index.go:748` | 189·B9 起按 128 行流式扫描，索引落 sqlite；内存仅计数/状态 | 无全库常驻；启动后 GC 存活低 |
| Go 运行时配置 | `基线读取 gogc=100、memory_limit=MaxInt64` | 未设 GOMEMLIMIT/GOGC，未设 128MiB 限制；无逐请求 GC | 本轮无证据要求调整；峰值后 scavenger 持续释放（见 HeapReleased 时间序列） |
| post_gc 活对象持有者 | `pprof post_gc（本机 24 片夹具，3 轮）：os.ReadFile 19.25MB=字体；encoding/json 6.7–9.2MB + reflect.growslice 2.28MB；其余 <1MB` | 活对象 ≈30MB（含基线启动后常驻） | 增长由一次性字体缓存 + 库/详情 JSON 缓存解释；没有随轮次/空闲持续推进的活对象增长证据 |

## 11. 210 预读：卡顿 HAR 脱敏统计（只读）

- 只读统计对象：`卡顿.har`（40.8MB，未提交、未复制原文；以下均为脱敏聚合，无 URL 查询串、标题或凭据）。时间跨度 84.51s（本地 19:08:03–19:09:27），426 条请求，全部 GET。
- 主机分布：应用源 408 条；外部图片 CDN（jdbstatic）18 条（全部 200，p50 12.1ms，合计 3.15MB）。资源类型：fetch 162、image 252、script 12。
- 状态码：200×345、304×75、0×5、404×1。304 中 73 条是 `/api/tasks` 概览：概览 75 条请求为 304×73 + 200×2，dur p50 24.3 / p95 65.7 / max 978.4ms，wait p50 13.9 / p95 34.6 / max 965.0ms——即“概览 304 等待 965ms”单例（t=14.165s，view=overview&limit=12）是离群点，其余 304 均正常。
- 状态 0（中止，不计服务端耗时）：5 条全部 wait=0 且 blocked≥431ms，表示客户端在排队阶段取消：3 条详情（blocked 1181.8/1153.9/760.0ms）与 2 条 discovery rankings（431.4/430.6ms）。404：1 条 playback（84ms）。
- 详情族（`/api/tasks/{h}`）：21 条（200×18、0×3），dur p50 475.3 / p95 1153.9ms，wait p50 392.2 / p95 680.4 / max 933.7ms。1b170a1e3d04 的详情 200、dur 948.3ms、wait/TTFB 933.7ms、blocked 12.8ms；39223f1fbeb6 的详情为被中止(status 0, blocked 1181.8ms, wait 0)，不能算服务端耗时。
- fanart（全部 width=320）：156 条全部 200，dur p50 228.9 / p95 465.1 / max 1215.8ms，wait p50 144.2 / p95 325.5 / max 781.3ms，blocked p50 32.4 / p95 291.6 / max 611.2ms；26 个唯一内容键。六连接同批（如 t=11.547s 一组 6 个 fanart）排队 blocked 7–611ms、TTFB 最高 781ms、dur 291–1216ms。
- backdrop 26 条（200×26，dur p50 182.8/p95 356.0ms）、cover 26 条（200×24+304×2，dur p50 68.4/p95 204.7ms）、preview 26 条（200×26，dur p50 147.8/p95 364.9ms）与 preview/status 19 条（dur p50 71.3/p95 300.1ms）。
- **重复取图**：19 部影片中有 7 部出现同一组 9 个资源（6 fanart + backdrop + cover/0?thumbnail + preview）在两个不同 `v` 下各请求一次：前一批 v=2026-12-12（详情返回前/瞬时），后一批 v 为更旧时间（2026-11-29/12-01/12-07/12-09 等，详情返回后）。7×9=63 条重复请求（占 426 的 14.8%），重复批次 62×200 + 1×304，内容体积合计 4.51MB。
- 重复版本对中 63 对里 56 对 `content.size` 完全一致（6 fanart + backdrop + preview 各 8 对全部一致）；仅 `cover/0?thumbnail=true` 7 对 size 不同（如 10c9d5673353：旧 v 200/32199B，新 v 304/30770B；其余 6 部旧 v 200 字节比新 v 大 3–6%）——即派生缩略图在两个版本键下由不同编码器/缓存产物提供（同一像素、不同字节/ETag）。10c9d5673353 的具体顺序：t=0.973s 先请求 v=12-12 的 9 资源，t=1.429s（详情返回后）再请求 v=12-09 的同 9 资源。
- 预览时间线核对：HAR 仅能看到 preview 200（缓存文件直出，dur p50 147.8ms），无法证明 19:08 时 ffmpeg 正在运行；按业主提供的文件时间（19:06:40 写出）推算 HAR 开始时预览已落盘，不能把此时延迟归因 ffmpeg 争用。
- 字节：fetch 内容 5.49MB（body 0.11MB，主要 304）、image 内容 20.52MB（body 17.29MB）、script 0.18MB。fanart 内容合计 2.25MB；重复版本批次 4.51MB 是最大的可消除浪费。
- 结论（供 210 使用，非本组改动）：优先消除 7×9 的重复版本请求（统一概览/详情的素材版本来源、替换后失效），再拆详情首字节与排队；6 连接 fanart 的 blocked 与 wait 均显著，说明浏览器连接池排队与串行解码并存；status 0 的 5 条是客户端中止，不是服务端耗时。

## 12. 未验证项 / 交接

- Linux/容器 cgroup v2 working_set + memory.stat（anon/file/kernel/slab/sock）、smaps_rollup PSS/Private_Dirty、RssAnon/RssFile 拆分：脚本已实现但本机（Windows，无 Docker/WSL）未执行 → 未验收，需在 Linux CI 或容器内用同一脚本复测。
- 36.36MB 同刻对账：需在 8090/8092 容器同一挂钟时刻运行 `--snapshot-pid`；本轮不碰 NAS → 未验收，残差保持未解释。
- 10k 规模大库的 collection LRU（8×全库 map）与 responseCache 常驻：24 片夹具不足；需在 10k/305 片夹具上复测后再决定是否加字节预算。
- Python 侧 Linux `malloc_trim(0)` 后驻留与 PSS：本机 Windows 上 `heapmin` 无效，Linux 未测。
- `go test ./...`：全量 `go vet ./...` 干净、`go test ./... -count=1` 22 个含测试包全部 `ok`（含新增回归，见 §13.4）；`-race` 本机无 gcc 未跑。
- HAR 只读统计不构成 210 的实现或验收；本组未改 210 的详情/剧照/前端代码。

## 13. 复现、验证与交付记录

### 13.1 基线与分支

- 启动时 `origin/main` = `6d84604dce9b45226d434b1a9f84daaf1e5c90b7`；对照 `origin/py-final` = `f68dc76c9af53253aa907a08f66b0e68d73dbb57`；工作分支 `cruz0407/halfgo-209`（基于上述 `origin/main`）。
- 本轮 Go 测试二进制：本地 Go 1.22.10 `windows/amd64` 构建（`go build -o javsp-go-209.exe .`，sha256 `fe5e2bdcf5f8caef23273eca78be2eea5ba1ce71abca74edb0ce535a7d61b451`，含本轮改动）。测量所用时间区间 2026-12-19 15:04–16:11 UTC（本地 23:04–次日 00:11）。

### 13.2 本轮改动文件

| 文件 | 类型 | 说明 |
| --- | --- | --- |
| `go/internal/wire/memdiag.go` | 新增 | `JAVSP_GO_DIAG_ADDR` 默认关闭的仅回环诊断监听：`/debug/memstats`、`/debug/gc`、`/debug/free`、`/debug/pprof/{heap,goroutine,profile}` |
| `go/internal/wire/memdiag_test.go` | 新增 | 回环地址校验、默认不启用（0 closers）、memstats/gc/free/pprof、405、Close 后端口关闭 |
| `go/internal/wire/app.go` | 修改 | `New` 末尾 `startMemDiag()`（默认 no-op），`Close` 关闭监听 |
| `go/internal/imaging/collage.go` | 修改 | 只缓存不可变 `*opentype.Font`，`faceForSize` 每次返回新 `font.Face`（修复并发预览 `x/image/vector` panic）；`loadFontDataLocked/loadParsedFont` 重构；不改渲染输出 |
| `go/internal/imaging/collage_test.go` | 修改 | 新增 `TestComposeConcurrentFacesAreIsolated`（8 goroutine × 3 轮并发 Compose + 独立 Face 断言） |
| `scripts/bench_halfgo_memory.py` | 新增 | 可复用两栈内存/堆/CPU/延迟测量脚本（含 Linux cgroup+PSS 采集路径、Windows 代理、`--snapshot-pid` 同刻对账、`--render-from`、`--self-test`） |
| `docs/reports/209-halfgo.md` | 新增 | 本报告 |
| `docs/reports/209-evidence/har-stats.json` | 新增 | 210 只读 HAR 脱敏聚合统计 |
| `docs/reports/209-evidence/memory-summary.json` | 新增 | 本轮 12 次运行的裁剪证据（Working Set/Private/Peak、Go memstats、Python diag、延迟、gctrace 摘要；无 raw_ms/原始采样流） |

未改：Python 栈（`javsp_web/`）、详情/剧照算法（`WarmStillKeys`/`recompute` 等）、进程管理（桥接/桌面/入口脚本）、go-full、CI workflow、线上环境与 NAS。`JAVSP_GO_DIAG_ADDR` 未设置时行为与本轮改动前一致（无监听、无路由变化）。

### 13.3 复现命令

本机（Windows，使用本地下载的 Go 1.22.10 与 Python 3.12.10；夹具由 `scripts/detail_gate.py::seed_fixture` 生成 24 部影片的媒体库形态，2 个 6s 测试视频用于两路预览）：

```bash
export GOROOT="<go1.22.10>" PATH="<go1.22.10>/bin:$PATH"
(cd go && go build -o ../javsp-go.exe . )
python scripts/bench_halfgo_memory.py --seed --films 24 --films-per-round 8 \
  --go-binary ../javsp-go.exe --python python \
  --work-dir <work> \
  --plans "mixed=3@60,300,900;browse=1@60;preview=1@60;repeat=1@60" \
  --pprof-dir <work>/pprof \
  --json <work>/report.json --report <work>/report.md \
  --summary-json <work>/narrative.json
python scripts/bench_halfgo_memory.py --render-from <work>/report.json \
  --summary-json <work>/narrative.json --report <work>/final.md
python scripts/bench_halfgo_memory.py --self-test
```

Linux / 容器（CI 或 NAS 侧同刻对账；采集 cgroup v2 `memory.current`/`memory.stat` 与 `smaps_rollup` PSS/Private_Dirty，无需改代码）：

```bash
python scripts/bench_halfgo_memory.py --seed --films 24 --go-binary go/javsp-go --python python \
  --work-dir /tmp/halfgo209 --plans "mixed=3@60,300,900;browse=1@60;preview=1@60;repeat=1@60" \
  --json /tmp/halfgo209/report.json --report /tmp/halfgo209/report.md
# 8090/8092 容器同一挂钟时刻（各容器内执行一次；输出 cgroup working_set / memory.stat / 逐进程 PSS/Private_Dirty）
python scripts/bench_halfgo_memory.py --snapshot-pid <server pid> --snapshot-seconds 30 --json /tmp/snap-<stack>.json
# pprof 归因（本机同构命令）
go tool pprof -top -inuse_space <work>/pprof/go-mixed-r1-post_gc.pprof
go tool pprof -top -inuse_space -diff_base=<work>/pprof/go-mixed-r1-baseline.pprof <work>/pprof/go-mixed-r1-post_gc.pprof
```

### 13.4 验证记录（证据在命令输出中）

| 检查 | 命令 | 结果 |
| --- | --- | --- |
| Go vet 全包 | `cd go && go vet ./...` | 0 输出，退出码 0 |
| Go 单测全包 | `cd go && go test ./... -count=1` | 22 个含测试的包全部 `ok`（含 `javsp-go/internal/imaging` 8.16s、`internal/wire` 19.58s）；无失败 |
| 定向回归 | `go test ./internal/imaging/ -run 'TestCompose\|TestDuration\|TestCollage...' -count=1`；`go test ./internal/wire/ -run 'TestLoopbackDiagAddr\|TestMemDiagListenerOptIn' -count=1` | 通过（见 13.2） |
| `-race` | （未跑）本机无 gcc，与 207 同限制 | 未验证 |
| 脚本自测 | `python scripts/bench_halfgo_memory.py --self-test` | `SELF-TEST OK`（/proc 与 cgroup 解析、gctrace 两种格式、计划解析、汇总与渲染） |
| 测量完整性 | 12 次运行 | `errors=0`；mixed 3 轮两栈 `preview generated={P12-000:True,P12-001:True}`；browse/preview/repeat 也全部生成（Go/Python 各自 ffmpeg+拼图） |
| 崩溃复现与修复验证 | 修复前 mixed 两路预览并发：Go 进程 `panic: slice bounds out of range [143:140]`（`x/image/vector.fixedLineTo`，栈见 §0.1）；修复后 3 轮 mixed + preview 组两路并发均无 panic/无错误 | 已修复并加回归测试 |
| 堆剖析 | `go tool pprof -top -inuse_space go-mixed-r1/r2/r3-post_gc.pprof` | r1：`os.ReadFile` 19248kB(55.9%)、`encoding/json.literalStore` 9217kB、`reflect.growslice` 2284kB；r2：19248kB(57.7%)、6657kB、2284kB；其余 <1MB；结构一致 |

### 13.5 未验证项与交接（与 §12 对应）

- Linux/cgroup v2 working_set 与 memory.stat 拆分、`smaps_rollup` PSS/Private_Dirty、RssAnon/RssFile：脚本已实现，Windows 本机未执行 → 需在 Linux CI 或容器内按 13.3 复测后验收。
- 8090/8092 同刻 36.36MB 对账：本轮不碰 NAS，未执行 `--snapshot-pid` → 残差保持未解释；建议协调者在合并后于两容器同一挂钟时刻各跑一次，按 §9 等式对账。
- 10k/305 片大库：`collection` LRU（8×全库 map）与 `responseCache`（64 条）未在大规模下实测；若 10k 夹具下常驻显著增高，再按本脚本的 pprof 归因决定是否引入字节预算。
- 长视频预览：夹具视频 6s → 每部预览 1 帧；数小时影片（上限 40 帧，画布 1280×~1932 RGBA ≈ 9.9MB）的瞬态峰值未在本机测量。
- Python 栈 Linux `malloc_trim(0)` 后驻留、PSS 未测（Windows `heapmin` 无效）。
- 210：本报告 §11 只是只读统计与交接线索，不构成 210 的实现与验收；本组未修改详情、剧照或前端调度代码。
- 合并提示：`go/internal/imaging/collage.go` 的并发 Face 修复与 207/210 无文件重叠（207 改 `preview.go/service.go/taskops.go`）；若后续有人升级 `golang.org/x/image`，仍需保留“Face 不可跨 goroutine 共享”的约束与该回归测试。

---

# 后续轮（原分支继续）

> 本节接第二轮任务：① 验证预览字体按短空闲期安全释放（并发租约/复用、不逐次强制 GC），对比原候选与释放方案的自然回落、重开代价、并发压力与拼图像素一致性；② 定位图搜启动瞬态分配热点并给最低风险有界化方案（不动详情/扫描逻辑）；③ 核实稳态/回落采样定义与 Windows 进程树覆盖；④ 补 Linux 两容器同时只读采样命令；⑤ 有 race 环境时跑字体并发用例。

## 14. 预览字体短空闲释放：实现、单测与 A/B 结果

### 14.1 方案（`go/internal/imaging/collage.go`）

- **租约 + 引用计数**：`acquirePreviewFont()` 在 `fontMu` 下加载/复用不可变 `*opentype.Font` 并 `fontRefs++`；`previewFontLease.face(size)` 从租约字体新建 `font.Face`（延续上一轮“Face 不可共享”修复）；`Compose` 持有**一个**租约覆盖整个拼图（header + timestamps），`defer lease.release()`。
- **最后一个拼图结束后才短空闲释放**：`release()` 仅在 `fontRefs` 归零时按 `previewFontIdleTTL`（默认 **30s**；env `JAVSP_PREVIEW_FONT_IDLE_SECONDS` 可覆盖，`0` = 关闭释放恢复原“永久缓存”候选）启动 `time.AfterFunc`。定时器回调持 `fontMu`，仅当 `epoch == fontEpoch && fontRefs == 0` 才 `dropPreviewFontLocked()`（同时清 `fontData` 与 `parsedFont`/解析状态，二者共享同一底层字体字节数组）。`acquire` 会递增 `epoch` 并 `Stop` 旧定时器：**旧定时器不能杀新租约/新加载**（与 212 的租约/代际不变量一致；有专门测试覆盖）。
- **不逐次强制 GC**：释放只是让字体对象不可达；由 Go 常规 GC/scavenger（含运行时 2 分钟 `forcegcperiod`）回收，无 `runtime.GC()`、无逐请求 GC、未设 `GOGC`/`GOMEMLIMIT`。
- 并发安全：首次加载在 `fontMu` 下串行化，并发 `acquire` 复用同一解析结果；`-race` 下通过（见 14.2）。

### 14.2 单测与 race

新增/更新的测试（`go/internal/imaging/collage_test.go`）：

| 测试 | 验证点 |
| --- | --- |
| `TestComposeConcurrentFacesAreIsolated`（保留并适配租约） | 8 goroutine × 3 轮并发 Compose；两次 `faceForSize(19)` 非同一实例 |
| `TestPreviewFontLeaseSharedReuseAndIdleRelease` | 两个并发租约共享同一 `parsed`、`fontRefs==2`、只有一个加载；释放其一时不启定时器、超过 TTL 仍不释放；最后一个释放后按 TTL 释放（`fontData` 也置空）并可重载；持有租约跨过旧定时器不会字体被丢 |
| `TestPreviewFontIdleTimerCancelledByNewLease` | 空闲定时器挂起期间新租约到达：取消旧定时器、复用同一字体、无重载、租约期间不释放 |
| `TestPreviewFontReleaseDisabledByEnv` | `JAVSP_PREVIEW_FONT_IDLE_SECONDS=0` 时不释放（回退原候选） |
| `TestComposeCollageBytesStableAcrossFontRelease` | 释放→重载前后同一输入生成的 collage **JPEG 字节完全相同**（像素/文本一致性） |

- `go test ./internal/imaging/ -run 'TestCompose|TestPreviewFont' -count=1`：全部 PASS。
- **race（可用环境）**：本机 `C:/Users/CRUZ/.cache/w64/w64devkit/bin/gcc.exe`（GCC 16.2.0）作 `CC`、`CGO_ENABLED=1`，执行 `go test -race ./internal/imaging/ -run 'TestCompose|TestPreviewFont' -count=1`：**PASS**（17.386s；`TestComposeConcurrentFacesAreIsolated` 11.08s、`TestComposeCollageBytesStableAcrossFontRelease` 2.29s），无 data race 报告。
- 冷重开字体代价（进程内实测，6 次迭代）：冷 `acquirePreviewFont()`（读 ~19MB 字体 + 解析）= **4.3–10.8 ms**（中位 ~6.6 ms）；`Compose` 冷−热差 1.2–22.5 ms（中位 ~8 ms）；对照预览生成整体 0.65–0.9 s。

### 14.3 A/B 实验（`scripts/bench_preview_font.py`，证据 `209-evidence/font-ab.md|json`）

同一夹具（24 部、10 部真实 6s mp4 作预览目标）、各自全新进程与 data 副本；登录后暂停图搜扫描（避免扫描干扰）；请求序列：`P1` 两路冷预览 → 空闲 10/30/60/120/300s（无强制 GC）→ `R1` 两路重开 → `R2` 两路热态 → `C1` 四路并发 → 诊断 GC/free。release 变体 `JAVSP_PREVIEW_FONT_IDLE_SECONDS=15`；baseline = 上一轮候选（1381d74c，同源构建 sha256 `2d48fddf…`，release `c41a89a7…`）。

| 指标（同一请求序列） | baseline（原候选） | release（短空闲释放） | 结论 |
| --- | ---: | ---: | --- |
| 空闲 10/30/60/120s HeapAlloc | 38.7–39.9 MiB | 37.3–38.5 MiB | 释放后未发生 GC 前仍计入活堆（不可达但未清扫），两栈差 1–2 MiB |
| 空闲 10/30/60/120s 树 Working Set | 79.2–85.1 MiB | 68.3–74.2 MiB | release 已略低（分布器/清扫噪声，非主证据） |
| **空闲 300s HeapAlloc** | **29.57 MiB** | **10.64 MiB** | **release 少 18.93 MiB**（≈19.25MB 字体被 2 分钟 `forcegc` 回收） |
| **空闲 300s 树 Working Set** | **62.72 MiB** | **41.42 MiB** | **release 少 21.30 MiB（−34%）** |
| 空闲 300s HeapIdle / HeapReleased | 38.80 / 35.38 MiB | 53.80 / 52.26 MiB | 回收后空闲页被 scavenger 归还（释放页更多） |
| 重开代价（端到端 R1−R2） | wall +0.099s / CPU −0.047s | wall −0.070s / CPU +0.140s | 端到端噪声主导；进程内冷加载仅 ~7–15ms，远小于预览阶段 0.65–0.9s |
| 四路并发 `C1` | 4/4 done，wall 0.834s，CPU 0.688s | 4/4 done，wall 1.616s，CPU 0.891s | 单次 wall 有噪声（quick 预跑 release 1.632 vs baseline 1.876），全部成功、无竞态 |
| 拼图字节/像素一致性 | 10 部预览图 sha256 | 同左 | **10/10 部影片跨变体、跨阶段 sha256 全部一致（0 不一致）** |

**取舍结论：保留释放方案。** 理由：稳态收益明确（300s 空闲活堆 −18.93 MiB、Working Set −21.30 MiB ≈ −34%），代价仅为每个空闲窗口后首次拼图一次 ~7–15 ms 的字体重读/重解析（相对预览生成 ~0.7–0.9s 可忽略），并发/像素一致性/race 全部通过；默认 TTL=30s（远小于 2 分钟强制 GC 窗口，正常连续预览批次内不会抖动；30–120s 内已释放的字体要等下一次自然 GC 才体现为堆下降，这是“不逐次强制 GC”的必然结果，文档已明确）。`JAVSP_PREVIEW_FONT_IDLE_SECONDS=0` 可一键回退原候选。

## 15. 图搜启动瞬态分配热点与最低风险有界化方案

证据：`209-evidence/startup-alloc-hotspot.json`（pprof alloc_space + 独立启动探针 + 全量测量 gctrace + GC 环境变量探针）。**未改详情、扫描逻辑或图搜代码。**

### 15.1 现象与证伪

- 全量测量中看到的启动期堆尖峰（`heap_end ≥100MB` 或 `live_after ≥60MB`）只出现在 GC mark 被共享机器其他负载饿死的轮次（`mixed r1 @22.8s/44.9s`、`mixed r3 @47.6–160.9s`、`repeat r1 @291.2s`）：例如 `gc37 @47.63s` mark 620ms+2275ms 收尾（CPU 27.3s）、`gc87 @131.72s` mark 6482ms 且 heap `30→127→107MB`；下一次 GC 立刻回落到 18–20MB 活对象 → 属**短命垃圾 + 慢 mark 期间的分配堆积**，不是常驻增长或泄漏。
- 同夹具独立探针（无 CPU 饥饿，24 部/218 图）：`ready` 44.85s / 62.68s，启动扫描 `max heap_alloc` 36.4 / 53.8 MB、`max heap_sys` 51.5 / 67.5 MB；没有 100MB+ 尖峰。进一步复跑 GO-only harness（mixed 1 轮）同样只有 load 阶段尖峰（105MB），扫描期无尖峰。
- 因此：**热点不是某个无界缓存或全库物化**（189·B9 已流式），而是扫描期每张图 `ExtractFeatures` 的短命分配叠加默认 GOGC=100 的 2× 堆目标，在慢 mark 条件下被放大。

### 15.2 分配热点（`go tool pprof -top -alloc_space`，ready 时抓取，24 部/218 图）

总分配 1867.21 MB，其中 `imagesearch.(*ImageIndex).scanFilm` 累计 **1825.31 MB（97.76%）≈ 8.37 MB/图**；扫描本身是顺序的（一次一图）。Top：

| 分配点 | flat | 占比 | 路径 |
| --- | ---: | ---: | --- |
| `image.NewNRGBA` | 787.62 MB | 42.18% | 缩略图/缩放目标缓冲（`Thumbnail`/`fastScaleNRGBA`/`Resize`） |
| `imaging.fastScaleNRGBA` | 443.36 MB（cum 552.70MB） | 23.74% | 绘图缩放 |
| `image.NewYCbCr` + `image/jpeg.Decode` | 178.77 MB / 182.31 MB cum | 9.57% | JPEG 解码（640 缩略前） |
| `image.(*NRGBA).At` | 162.00 MB | 8.68% | 逐像素 color 接口装箱 |
| `io.ReadAll` | 72.98 MB | 3.91% | `readPicture` 读入图片字节 |
| `image.(*YCbCr).At` | 69.00 MB | 3.70% | 逐像素 color 接口装箱 |
| `x/image/draw` Kernel/临时缓冲/权重 | 41.0+35.58+11.10 MB | ~4.7% | 缩放核 |
| `image/color.nrgbaModel` | 11.00 MB | 0.59% | 同上装箱 |

结论：热点是 `imaging.ExtractFeatures → OpenFeatureImage`（`DecodeBytes` → `Thumbnail(640)` → `FlattenAlpha`）的每图解码/缩放/逐像素装箱分配（~8.4MB/图），属“瞬态垃圾大”，不是持有者增长。

### 15.3 最低风险有界化方案（建议，未落地）

1. **主方案（仅运行时配置、不碰扫描/详情逻辑）**：只在图搜**启动扫描进行中**把 `debug.SetGCPercent(50)`（原 100），在扫描进入 ready/paused/stopped（及启动失败）时恢复原值。同负载（14 部/135 图；4 变体并行同条件）实测：默认 `max heap_alloc 37.3MB / heap_sys 59.5MB / GC 85 次 / CPU 5.97s` → **GOGC=50：25.3MB（−32%）/ 43.5MB（−27%）/ 161 次 / 6.13s（+2.6%）**；ready 时间 21.8→22.8s（并行争用下）。直接降低慢 mark 前的堆目标，从而压低尖峰。
2. **次选护栏（同窗口软上限，需再验证）**：仅扫描构建期 `debug.SetMemoryLimit(128–192MiB)`，结束后恢复；可阻止 GOGC=100 的堆目标在慢 mark 后 ratchet 到 278MB（本次观测到的最大 goal）。常规扫描堆仅 ≤54MB，不会触发，无常规代价。**不采用全局 128MiB 常驻限制**（与第二轮要求一致）。本机常态探针里 96/160MiB 软上限未触发（`max heap_alloc 33.7–34.3MB`），故其收益仅在饥饿场景才有意义，**该场景未在本机复现验证**。
3. 不在本轮范围：削减 ~8.4MB/图 的分配本身（缓冲复用/去掉 `At()` 装箱等）会改成像/扫描逻辑，交后续责任组；可参考 §15.2 的精确占比。

## 16. 稳态/回落采样定义核验与 Windows 进程树覆盖

### 16.1 定义（已固化进 `scripts/bench_halfgo_memory.py` 的 `meta.sampling` 与 `docs/reports/209-evidence/memory-summary.json`）

| 名称 | 定义 |
| --- | --- |
| 采样网格 | 默认 0.5s（`--sample-interval`），基线前 0.8s 起采样；空闲期持续 0.5s 采样（只读进程树；堆 memstats 只在显式检查点取，避免扰动） |
| 稳态 `steady_*` | 最后一个显式空闲检查点（有 `idle_900s` 用 900s，否则最后一档，如单轮分组的 `idle_60s`）；同时给出树 RSS、`steady_cgroup_ws`（Linux cgroup working_set）、`steady_pss`（Linux ΣPSS） |
| 采样峰值 `peak_*` | 负载窗口 `[before_load, after_load]` 内采样最大值（树 RSS/Private/PSS、cgroup working_set）；0.5s 网格，可能漏 <0.5s 瞬时峰，故同时报告主进程生命周期高水位 |
| 主进程高水位 `main_peak_rss` | 进程生命周期高水位（Windows `peak_wset`；Linux `VmHWM`），**包含启动/图搜扫描阶段**，不是负载窗口峰值 |
| 回落 `drop_from_peak` | `peak_sampled − steady`（同一指标）；`drop_cgroup_ws`/`drop_pss` 为 Linux 对应项（缺失为 null） |
| 空闲增长 `idle_growth(_per_min)` | 首个→最后一个空闲检查点的差值/分钟；**负值表示仍在回落**（Go 1→15 分钟为负，不是增长） |
| 空闲检查点 | 每栈从**各自 `load_end`** 起算配置秒数，实际耗时记录在 `idle_elapsed_s` |
| 负载后 `after_load` | `execute_group` 返回后立即取点（含 `/debug/memstats` 与 `/debug/pprof/heap`） |

核验结果（上一轮全量 `report.json`）：mixed 3 轮两栈实际空闲耗时 `idle_60s` 60.0–60.1s、`idle_300s` 300.0–300.2s、`idle_900s` 900.0–900.2s；`load_window` 起止与请求计时一致（Go r1 `[26.239s, 74.074s]` 相对 sampler 启动，等于 47.84s 负载）；`peak` 仅在窗口内取样。**发现并修复的缺口**：原 summary 只有树 RSS（Windows 代理），Linux 上 cgroup working_set/PSS 未进入稳态/回落字段——已补 `baseline/after_load/idle/steady/peak/drop` 的 cgroup working_set 与 PSS 字段、报告行与 `sampling` 定义元数据，并重算了 `209-evidence/memory-summary.json`（本机 Windows cgroup/PSS 仍为 null）。脚本 `--self-test` 通过。

### 16.2 Windows 进程树覆盖

- 口径：`tree_pids(root)` = 服务器主进程 + `psutil.Process.children(recursive=True)`（Linux 下无 psutil 时用 `/proc/*/stat` ppid 走查）；每 0.5s 对树内全部进程分别取 `wset/private/peak_wset/cpu/threads` 后求和；`peak_wset` 为各进程生命周期高水位（不求和，`tree_sum_proc_peak_rss` 另存）。
- 实测验证（合成父子孙进程，不依赖服务器）：父 python 派生孙 python，`sample_tree(parent)` 返回 **2 个进程（main + child，含孙）**，合计 rss/private/threads 均含孙 → 递归后代覆盖成立；没有额外混入 conhost 等无关进程。
- 预览阶段的 ffmpeg/ffprobe 是服务器进程的直接子进程 → 在树内（故 `preview` 组采样峰值含子进程；主进程 `peak_wset` 与树峰值分别报告）。
- 不覆盖（已在定义中声明）：仅同 PGID 非后代、已退出后被重新挂父的孤儿、其他服务/容器进程；本 harness **不启动**桌面 supervisor/Xvfb/browser bridge/Chromium（那是 212 的整树口径，209 只测服务器主进程树，与规划“209 不改进程管理”一致）。
- 限制：<0.5s 的瞬时子进程（如极短 ffmpeg）可能落在采样缝隙，靠每进程高水位补齐主进程视角；Windows 无 cgroup/PSS/anonymous-file 拆分。

## 17. Linux 两容器同时只读采样命令（未在 NAS 实跑）

新增（均不向容器/仓库写数据、不发布）：

| 文件 | 作用 |
| --- | --- |
| `scripts/container_cgroup_snapshot.sh` | **容器内** POSIX sh+awk 只读采样：`/sys/fs/cgroup`（v2 `memory.current/peak/stat/events`，v1 回退）与 root pid 递归后代 `/proc/<pid>/{stat,status,smaps_rollup}`：Rss/VmHWM/RssAnon/RssFile/Pss/Pss_Anon/Pss_File/Private_Dirty/Private_Clean/Shared_Dirty/Threads/CPU ticks，输出 key=value + `tree` 汇总。不依赖 python。 |
| `scripts/snapshot_two_containers.sh` | **宿主机** 包装：并行 `docker exec -i <container> sh -s` 把同一采样器同时送进 Python/Go 两个容器（同刻起跑），只把 stdout 写入宿主机输出目录；自动按 cmdline 模式找主进程 pid（`PY_PROC_PATTERN` 默认 `javsp_web.server`，`GO_PROC_PATTERN` 默认 `javsp-go`；也可传 `PY_PID/GO_PID`）；可多轮 `samples`/`interval`。 |
| `scripts/reconcile_container_snapshots.py` | 解析两份快照并打印同刻对账：`working_set = anon + file + kernel + sock + 残差`、`ΣRSS = ΣPSS + 共享页重复计数`、`ΣPrivate_Dirty`、Δ(Go−Py)，保留未解释残差；`--json` 输出；`--self-test` 通过。 |

示例（在运行 Docker 的 Linux 宿主机、仓库根目录；容器名按现场替换；只读、无发布）：

```sh
# 一次并行同刻采样（3 个样本，间隔 10s），自动输出对账表并保存 JSON
sh scripts/snapshot_two_containers.sh javsp-web javsp-go /tmp/halfgo209-snap 3 10

# 等价的手工命令（同刻起跑；采样器经 stdin 传入，容器内不落盘）
docker exec -i javsp-web env ROOT_PID=1 sh -s -- 1 python:javsp-web < scripts/container_cgroup_snapshot.sh > /tmp/py-1.txt &
docker exec -i javsp-go  env ROOT_PID=1 sh -s -- 1 go:javsp-go       < scripts/container_cgroup_snapshot.sh > /tmp/go-1.txt &
wait
python3 scripts/reconcile_container_snapshots.py /tmp/py-1.txt /tmp/go-1.txt --json /tmp/reconcile.json

# 备选（仅当容器内已有 python3 且仓库脚本可见时；一条命令直接出含 cgroup+PSS 的 JSON）
docker exec javsp-go python3 /app/scripts/bench_halfgo_memory.py --snapshot-pid <pid> --snapshot-seconds 30 --json /dev/stdout
```

本机已做：`sh -n` 两个 shell 脚本通过；采样器在无 `/proc` 的 git-bash 下优雅输出 `error=root_pid_not_found`（不崩溃）；reconciler `--self-test` 通过（含缺字段降级）。**未对真实容器/NAS 执行** → 36.36MB 对账仍属未验收（不碰 NAS），残差保留。

## 18. 本轮验证、文件变更与未验证

### 18.1 验证记录

| 检查 | 命令 | 结果 |
| --- | --- | --- |
| Go vet 全包 | `cd go && go vet ./...` | 无输出，退出码 0 |
| Go 全量单测 | `cd go && go test ./... -count=1` | 22 个含测试包全部 `ok`（含 `internal/imaging` 4.65s、`internal/wire` 23.81s） |
| **race（字体并发/租约/字节一致性）** | `CC=<w64devkit>/gcc.exe CGO_ENABLED=1 go test -race ./internal/imaging/ -run 'TestCompose\|TestPreviewFont' -count=1` | **PASS**（17.386s，无 race 报告） |
| 字体 A/B 实验 | `python scripts/bench_preview_font.py --fixture-manifest … --variants baseline=…,release=… --font-idle 15 --idle 10,30,60,120,300` | 完成（611.6s）：300s 稳态 release 少 18.93 MiB 活堆 / 21.30 MiB WS；10/10 图 sha256 一致；4 路并发全 done |
| 图搜分配热点探针 | `startup_scan_probe` / `spike_probe` / `gcprobe`（4 变体并行）+ pprof alloc_space | 见 §15 与 `209-evidence/startup-alloc-hotspot.json` |
| 脚本自测 | `bench_halfgo_memory.py --self-test`、`bench_preview_font.py --self-test`、`reconcile_container_snapshots.py --self-test` | 全部 `SELF-TEST OK` |
| Shell 语法 | `sh -n scripts/container_cgroup_snapshot.sh`、`sh -n scripts/snapshot_two_containers.sh` | 通过 |

### 18.2 本轮文件变更

- 改：`go/internal/imaging/collage.go`（字体租约/空闲释放；默认 TTL 30s；env 覆盖；不逐次 GC）、`go/internal/imaging/collage_test.go`（4 个新测试 + 并发测试适配）、`scripts/bench_halfgo_memory.py`（采样定义字段、cgroup/PSS 稳态/回落字段、cgroup 峰值、`meta.sampling`）、`docs/reports/209-halfgo.md`、`docs/reports/209-evidence/memory-summary.json`（补新字段）。
- 新增：`scripts/bench_preview_font.py`、`scripts/container_cgroup_snapshot.sh`、`scripts/snapshot_two_containers.sh`、`scripts/reconcile_container_snapshots.py`、`docs/reports/209-evidence/font-ab.md`、`docs/reports/209-evidence/font-ab.json`、`docs/reports/209-evidence/startup-alloc-hotspot.json`。
- 未改：Python 栈、详情/剧照算法、图搜扫描逻辑、进程管理、go-full、CI workflow、线上环境与 NAS。

### 18.3 未验证 / 交接

- Linux cgroup working_set/memory.stat 拆分、PSS/Private_Dirty：本轮仍只在 Windows 代理口径实测；cgroup/PSS 字段与 Linux 采集路径已补进 summary/脚本但未在 Linux 跑 → 未验收。
- 两容器同时只读采样脚本未在真实 8090/8092 容器运行（不碰 NAS）；36.36MB 残差仍未解释。
- 图搜启动有界化方案仅给方案与常态探针证据；**CPU 饥饿下 GOGC=50/软上限的实际峰值上限未复现验证**（需 Linux 负载或 CI 复测）；本轮未落地任何图搜/详情代码改动。
- 10k 大库 collection/response 缓存、长视频多帧预览（本夹具 6s→1 帧）、全仓库 `-race`（仅 imaging 包跑了 race）、Python 侧 Linux `malloc_trim` 仍未测。

