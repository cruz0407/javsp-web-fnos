# 214 半 Go 第二阶段续查：P0–P4 最小验证

- 基线分支：`cruz0407/halfgo-2-filepages`；起点 `4fe168a8`（main 3911c8dc 派生）；生产对照 `bd5d7eb7`。本报告对应新增提交：`c67b5680`（P1 索引扫描写决策）、`92854f84`（P4 缓存预算/损坏/并发回归），本报告与证据随后提交。未推送、未合并、未部署、未访问 NAS/真实媒体/生产库。
- 证据：`docs/reports/214-evidence/summary.json`（脱敏聚合）；脚本沿用 `scripts/bench_halfgo_filepages.py`、`scripts/check_halfgo_filepages_parity.py`（213 报告 §7）。
- 基线/候选二进制：4fe168a8 重建 sha256 `c85d15df…`；P1 候选 sha256 `7c46de3c…`（P4 仅测试改动，生产代码与 `c67b5680` 相同）。

## 0. 结论摘要（每个提升点是否值得继续）

| 工作包 | 结论 | 关键数据 | 建议 |
| --- | --- | --- | --- |
| **P0 口径/环境** | 复核完成；Linux 文件页仍未验 | 本机 Windows 无 Linux/WSL/Docker/cgroup v2；4fe168a8 工作区干净，P1 parity 0 diff | 文件页/10 分钟回落继续标未验，需 Linux 隔离容器按 213 §7 复测；不搭建未授权远端 |
| **P1 冷首次原图读取** | 已定位重复点并做最小候选，**有显著读盘/首屏收益，但首次全量索引成本 +45%** | 读盘轨迹：detail 12 ops/2.98 MiB + fanart 0..5 再读 6 ops/1.51 MiB（同一批原图重复 50%）；候选把索引解码复用写入决策库 → 冷首次浏览 `original_still` 540→180 ops、127→42 MiB，总读盘 144.2→62.8 MiB（−56%），detail p50 204→26.8 ms；**首次索引 86.3→125.4 s（+45%）**（scanDelay=2 放大 CPU） | **有条件值得继续**：全新/重建索引场景收益大；已有生产索引的未变行不会自动回填；是否默认开启/改为回填或 env 开关由协调者定（见 §1.4） |
| **P2 图片索引成本** | 增量复用已成立，本轮不再叠改 | 已有索引启动/扫描：读盘 0 ops、0 bytes（index ready 420 images/30 films）；索引行摘要与基线一致；候选只对变更行追加签名计算 | 停止该方向（不另加并发/增量改动）；后台扫描并发对浏览延迟影响未测，留待 Linux/负载环境 |
| **P3 预览字体与空闲 Python/Xvfb** | 无新改动证据 | 预览 19.83–19.88 MiB 中字体一次性 18.79 MiB；视频子进程 6s 夹具 <1.1 MiB；字体短空闲释放 TTL=30s 为 209 既有；parity 预览字节一致 | 本机无法验证空转 Python/Xvfb（无 Linux/Xvfb/浏览器）；停止本机方向，待 Linux 复测 |
| **P4 持久缓存预算** | 测试补齐，预算可控 | 10000 行 = **39.94 MiB**（含 WAL）；20000 行上限约 **80 MiB**；305 部×12 张≈3660 行≈14.6 MiB；损坏/删除重建/8 协程并发/裁剪测试全过 | 保留默认上限；**更正 213 报告估计**（原写 20000 行≈60 MB，实测折算约 80 MiB）；如需更紧可后续加 env 上限 |

## 1. P1：冷首次读取重复点与最小候选

### 1.1 读盘轨迹（4fe168a8，单部 FP-001，12 张 1920×1080）

| 请求序列 | original_still | thumbnail_cache | 说明 |
| --- | ---: | ---: | --- |
| 首次 detail（独立进程） | 12 ops / 2.98 MiB | 0 | 整库占位+去重签名 pass 读取/解码全部 12 张 |
| 随后 fanart/0..5?width=320 | 6 ops / 1.51 MiB | 6 ops / 0.12 MiB | 派生缩略图再次读取同一批 6 张原图（占 detail 读取的 50%） |
| 同进程再次 detail（热） | 0 | 0 | 内存 LRU 命中 |

30 部汇总与轨迹一致：`original_still` 540 ops/127 MiB = 360（30×12 详情签名）+ 180（30×6 派生重复读）；`thumbnail_cache` 6.26 MiB。Linux 上第二次读命中 page cache（不新增文件页），但逻辑读/解码与纯 Go JPEG 开销重复；Windows 之外文件页成本主要是首次 360 张（约 85 MiB）。

### 1.2 候选（提交 `c67b5680`）

- `imaging.ExtractFeaturesWithRaw`：与既有 `ExtractFeatures` 共用同一次验证+解码，返回特征及**原始解码帧**（未旋转，与 `placeholderFromImage` 语义一致）；既有 `ExtractFeatures` 行为/输出不变。
- `artwork.SeedStillDecisionFromImage`：仅当持久决策库启用且文件位于 `extrafanart/` 时，用与 `computeStill` 相同的 `placeholderFromImage` / `signatureFromImage`（sha256 + EXIF 方向 + PillowLanczosRGB32 32×32）计算并写入 stat 向量键控的 `still-decisions.sqlite3`；**不保存原图/内容字节**，不填充内存 LRU。
- `imagesearch/index.go`：首次/变更扫描（`!unchanged`）在 store 启用时调用 `ExtractFeaturesWithRaw`，成功后调用 `SeedStillDecisionFromImage`；未变行继续保持增量跳过（不读、不算）。
- 图片字节、占位判定、去重签名与 `computeStill` 使用同一函数；`JAVSP_STILL_DECISIONS=0` 时索引退回原路径（不计算签名）。

### 1.3 对照结果（同一夹具 30 部×12 张 1080p、同访问顺序、独立 data 副本）

| 阶段 | 基线 4fe168a8 | P1 候选 | 变化 |
| --- | ---: | ---: | ---: |
| 首次全量索引（30 部/420 图） | 86.32 s，读 97.59 MiB，12531 ops | 125.37 s，读 99.09 MiB，14312 ops | **时长 +45%**，读盘基本不变（+1.5 MiB 为 SQLite 决策写入/残差） |
| 索引 DB 摘要 | 420 行 `b7adc16c…` | 420 行 `b7adc16c…` | 一致 |
| 决策库 | — | 360 行（30×12），DB 1.01 MiB | 仅 extrafanart |
| 冷首次浏览 30 部（已有索引/决策） | 26.0 s，**144.24 MiB**，`original_still` 540/127.0 MiB | **16.33 s，62.80 MiB**，`original_still` 180/41.96 MiB | **读盘 −81.4 MiB（−56%）**，时长 −37% |
| 冷首次 detail p50 / p95 | 204.3 / 447.1 ms（内存轮 203.1 / 265.5） | **26.8 / 42.2 ms** | −87% / 更大 |
| 冷首次 fanart_0 p50 / p95 | 64.9 / 122.9 ms | 55.4 / 74.2 ms | 不慢（派生仍读 6 张原图） |
| 冷首次进程 Working Set 峰值 / 20s 稳态 | 182.3 / 78.9 MiB | **80.0 / 77.9 MiB** | 峰值大幅下降（不再整库并发解码 12 张 1080p） |
| 新进程二开（browse30_warm） | 95.48 MiB，detail p50 193 ms | 14.03 MiB，detail p50 8.1 ms | 与 4fe168a8 二开一致（持久决策已命中的结果） |

生命周期口径（首次索引 + 首次浏览 30 部）：基线 86.3+26.0=112.3 s；候选 125.4+16.3=141.7 s（+29.4 s / +26%）；读盘 241.8→161.9 MiB（−80 MiB）。即**成本转移到首次全量索引**，不是消失；若索引只跑一次、之后反复浏览或重启，收益随浏览影片数增加（每部省约 2.7 MiB 原图逻辑读、冷详情约 −177 ms，30 部 −81 MiB）。

### 1.4 重要边界与建议

- **已有索引不回填**：生产/已有 `image-search.sqlite3` 的未变行被增量跳过，不会执行种子；升级后需要一次全量重建（`POST /api/image-search/rebuild` 或新装首次索引）才获得冷首次收益，否则仍走原有详情懒填充（首次打开该片时读一次并写入决策库，供后续重启复用）。
- 首次索引耗时 +45%（Windows 12 核、scanDelay=2；4 核 NAS 上 CPU 比例相同、噪声更大），属于后台任务与磁盘/CPU 成本；是否可接受需协调者决定。
- 建议后续三选一（本轮未做，避免超范围）：① 保持默认开启（新装/重建收益）；② 用 env 开关默认关闭，仅推荐重建索引时开启；③ 单独做有界后台回填（会再读一次现有索引对应的剧照，需评估 FUSE 读盘/文件页代价）。对**热路径**：冷详情 p50/p95 明显下降，无 P95 回退。

## 2. P2：索引成本

- 增量复用已存在：在含预置 `image-search.sqlite3` 的 data 副本上 `startup` 阶段读盘 **0 ops / 0 bytes**，`/api/image-search/status` ready（images=420, films=30, skipped=0, scanned_films=30）；未变文件不重读原图、不重算特征/签名。
- 索引行摘要（`images` 420 行 + `video_bindings` 30 行）基线与 P1 候选一致（`b7adc16c…`）；查询响应 parity 一致。
- 首次索引耗时受 `scanDelay=2`（CPU 时间×2 节流）放大：基线 86–104 s 有主机噪声；P1 候选新增签名 32×32 LANCZOS 约 9–10 s CPU 被放大为 +39 s wall。本轮**未**额外改并发/节流/索引算法；后台扫描并发对浏览延迟的影响未测。
- 结论：P2 不再加改动，停止该方向；若未来要降低首次索引耗时，应先评估关闭/调整 scanDelay 与共享解码，而非再加签名成本。

## 3. P3：预览字体与空闲 Python/Xvfb

- 预览阶段读盘 19.83–19.88 MiB：字体文件一次性 **18.79 MiB**（8 次 open 中仅 1 次成功读入，其余为候选路径失败 0 字节），6s 真实测试视频子进程读盘 <1.1 MiB；2 部预览图字节 parity 一致。
- 字体短空闲释放（默认 TTL=30s，`JAVSP_PREVIEW_FONT_IDLE_SECONDS` 可调/置 0）与 7–15 ms 冷重载代价已在 209 §14 验证，本轮无新改动。
- 空闲 Python/Xvfb（`JAVSP_BRIDGE_LAZY=1` 下 57.8 MiB Python / 16 MiB Xvfb 是否必要）需要 Linux + Xvfb + 浏览器环境；本机 Windows 无 AF_UNIX/Xvfb/Docker，**未验证**，不声称改善。
- 结论：本机停止 P3 方向，保留 209/212 既有实现；待 Linux 环境验证空闲进程与长视频读盘。

## 4. P4：持久决策缓存预算与健壮性（提交 `92854f84`）

新增回归（`go/internal/artwork/stillstore_test.go`，全部 PASS）：

| 用例 | 验证 |
| --- | --- |
| `TestStillDecisionStoreCorruptFileFallsBack` | `still-decisions.sqlite3` 写入垃圾字节：打开失败后自动回退内存路径，仍能正确解码/返回一致的 placeholder/签名，不阻断详情/浏览 |
| `TestStillDecisionStoreReopenAfterDelete` | 关闭并删除 DB/WAL/SHM 后重新配置：视为冷缓存，重新解码一次并重建记录 |
| `TestStillDecisionStoreConcurrentAccess` | 8 协程×20 轮并发 lookup/store 不崩溃、无数据竞争症状（`-race` 未跑：本机无 gcc），最终行数正确 |
| `TestStillDecisionStoreScaleBudget` | 10000 条决策写入（含 3072B 缩略图签名）磁盘占用 **39.94 MiB**；20000 行上限折算约 **80 MiB**；305 部×12 张≈3660 行≈14.6 MiB（估算） |

- 键仍为 `sha256(path,size,mtime_ns,ctime_ns)`：文件内容/元数据变化即 miss（既有测试覆盖）；路径迁移到新 dataDir 使用新库、不会误用旧路径键。
- **更正**：213 报告写「20000 行最大约 60 MB」偏低；按实测 10000 行 39.94 MiB 折算，20k 上限约 80 MiB（含 WAL 时刻）。是否下调上限可后续加 env（本轮未加，避免超范围）。
- 清理/备份：SQLite 单文件，删除 `still-decisions.sqlite3*` 即清空，无需迁移；损坏自动回退已验证。

## 5. 验证记录

| 检查 | 结果 |
| --- | --- |
| 基线工作区 | `4fe168a8` clean；P1 前 4fe168a8 二进制重建 sha256 `c85d15df…` |
| Go vet | `go vet ./...` 无输出（exit 0） |
| Go 全量单测 | `go test ./... -count=1`：22 个包 ok；`internal/httpsrv` 的既有 `TestDirOfAndDirSignatureBasics` 在并发/负载下偶发失败（210/211 已记录的 Windows mtime 粒度 flake），单独复跑 **ok**；聚焦包 `artwork/imagesearch/imaging/readtrace/wire` 全部 ok |
| P1 parity | `check_halfgo_filepages_parity.py`：**PARITY OK，0 diff**（30 部冷热两遍请求/字节/ETag/304、图搜查询、预览字节、索引 DB 行摘要一致；detail 仅归一化 data 目录与运行期 `collection.updated_at`） |
| 新增单测 | `TestSeedStillDecisionFromImageMatchesCompute`（种子与 computeStill 逐字段一致，detail 0 解码命中）、`TestSeedStillDecisionRejectsNonGalleryPathAndDisabledStore`、`TestExtractFeaturesWithRawMatchesExtractFeatures` + P4 4 例，全过 |
| 前端/Python | 本轮未改前端/Python，未跑前端/Python 套件 |

## 6. 未验证 / 残留风险

1. Linux cgroup v2 文件页、10 分钟空闲回落、CPU/IO 分阶段（P0）：本机无 Linux/Docker/WSL；仍只能提供脚本（213 §7），不声称现场 554 MiB active_file 下降。
2. P1 只在全新/重建索引首次扫描写入决策；已有生产索引不回填；首次全量索引变慢 +45%；305/10k 影片的真实索引耗时未测（30 部合成夹具）。
3. P1 未减少 fanart 首次派生对原图的 180 次读取（41.96 MiB 逻辑读；Linux 上多数命中 page cache）；若要继续，需在「签名解码帧复用给派生」与堆峰值（210 移除 SharedDecode 的原因）之间做有界设计，本轮未做。
4. 本机 Windows 读盘为逻辑读计数，不是文件页；`-race` 未跑；P3 空闲 Python/Xvfb 与真实浏览器未验证；长视频/305 部/10k 库未跑。
5. P4 的 10k 规模为单测直接写 key，不是真实 10k 影片索引；磁盘 80 MiB 上限是否可接受需协调者确认。

## 7. 复验命令

```bash
export PATH="<go1.22.12>/bin:$PATH" GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-mod=mod
(cd go && go vet ./... && go test ./... -count=1)
python scripts/bench_halfgo_filepages.py --self-test
# P1 索引成本（同一 work，独立 data 副本，index 阶段删除索引重扫）
python scripts/bench_halfgo_filepages.py --work /tmp/halfgo2 --films 30 --stills 12 \
  --width 1920 --height 1080 --go-binary /tmp/javsp-go-4fe168a8.exe \
  --stages index --idle-seconds 0 --skip-prepare-index --json /tmp/halfgo2/index-base.json
python scripts/bench_halfgo_filepages.py --work /tmp/halfgo2 --films 30 --stills 12 \
  --width 1920 --height 1080 --go-binary /tmp/javsp-go-p1.exe \
  --stages index --idle-seconds 0 --skip-prepare-index --json /tmp/halfgo2/index-p1.json
# 用候选索引 data（含 still-decisions.sqlite3）作为 fixture/data 后测冷首次浏览
python scripts/bench_halfgo_filepages.py --work /tmp/halfgo2 --films 30 --stills 12 \
  --width 1920 --height 1080 --go-binary /tmp/javsp-go-p1.exe \
  --stages browse30,browse30_warm --idle-seconds 20 --skip-prepare-index \
  --json /tmp/halfgo2/browse-p1.json
# parity（基线 vs P1）
python scripts/check_halfgo_filepages_parity.py --fixture-work /tmp/halfgo2 \
  --base /tmp/javsp-go-4fe168a8.exe --opt /tmp/javsp-go-p1.exe \
  --work /tmp/p1-parity --json /tmp/p1-parity/parity.json
# 注意：P1 的 browse 收益需要 fixture/data/image-search.sqlite3 由 P1 候选索引生成（含决策库），否则走未回填路径
```