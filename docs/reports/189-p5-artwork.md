# 189·P5-artwork 图片/预览/剧照端点 parity 修复报告

- 分支：`cruz0407/189-p5-artwork`（自 `origin/go@8d4cdc5f` 建，基线即最新半 Go）
- 范围：只改 `go/`（artwork/imaging/wire）+ 测试 + 本报告；**未改 Python 业务**，未触碰生产镜像/tag/NAS。
- 模型：pi + ali/qwen4-max。

---

## 1. 基线核实：任务书前提已过期，真实根因另有其二

任务书称「preview/stills/cover/backdrop/fanart 端点仍 501 stub」。核实：**B3 批（`241fa362`）已把 51 条 artwork 路由全部移植并经 wire 挂载**（`wire/app.go` `app.Artwork.RegisterRoutes(outer)`，`wire/REPORT.md` 231 条冻结路由 0×501）。任务书列举的全部端点（preview GET/POST/status、stills/generate、cover/{i}、candidates/thumbnail、cover/edit*、fanart/{i}、fanart/edit*、backdrop?width=、artwork PUT/DELETE、images/retry、google-candidates/search/select、metadata PATCH、playback*）在基线上均已实现并有测试。

因此本批工作 = **对照 Python 逐段审计读路径+生成路径，修复导致业主 NAS 两个症状的真实缺陷，并补 parity 锁定测试**。找到并修复：

| # | 症状 | 根因 | 修复 |
| --- | --- | --- | --- |
| 1 | 40 帧预览拼图不显示 | `previewTaskFingerprint` 取 sha256 **[:16]**，Python `local_preview.task_fingerprint` 是 **[:32]**。NAS 从 Python 镜像切到 Go 预览镜像后，Python 写的 `data/preview-cache/state/*.json` 指纹全部判失配 → `_state_current` false → 已生成的 `preview.jpg`（owner=generated、digest 匹配）既不算 manual 也不算 current → `public_status=missing`、`GET /preview` 404「预览图尚未生成」 | `preview.go` 指纹改 [:32]（与 Python 逐字节同公式：`json.dumps(ensure_ascii=False, sort_keys=True)` 六键 payload）。Go 写的状态回滚 Python 同样有效 |
| 2 | 详情图慢 | 派生缩略图重采样用泛型 `x/image/draw.CatmullRom`（float64 核 + color.Color 接口逐 tap 转换），实测比 Pillow 慢 3–5×（Ryzen 5600：cover 66ms / fanart480 74ms / backdrop1280 134ms，Python 同机 20/15/33ms）；NAS 弱 CPU 上放大为每图数百 ms | `imaging/fastscale.go`：Pillow `thumbnail(reducing_gap=2.0)` 同构的整数 box 预降 + **定点可分离 Catmull-Rom**（同核 B=0/C=0.5/support 2、收缩时展宽 support、边缘归一化，与泛型核 ≤1 LSB）+ YCbCr→NRGBA 直转（BT.601 同 `color.YCbCrToRGB`）+ `ToRGB` NRGBA 快拷贝。仅作用于 `Thumbnail`（派生路径）；`Resize`/特征/拼图语义不动 |
| 3 | （审计发现的读路径缺口）本地封面/背景缺失时不回落绑定媒体服务器；media-* 封面读取失败不回落本地刮削封面 | B3 未移植 `server._media_cover_for_task` / `_media_backdrop_for_task` / `_local_cover_for_media` | `artwork/mediafallback.go`：`MediaCatalog` 可选协作者（Movies/CatalogTask）+ `_folder_key/_task_folder/_folder_aliases/_unique_media_movie` 同构（含共享目录 dvdid 唯一性消歧、路径映射双向别名）；wire 以 `artworkMediaCatalog` 适配 B4a `mediaservers.Service`。nil 时行为与 Python 无媒体服务器配置一致（404 不变） |

症状 1 的一次性副作用：旧 Go（16 位指纹）自己写的状态会被新 Go 判失配并**重新生成一次**预览；此后与 Python 双向兼容。

## 2. 性能实测（同机 Windows / Ryzen 5 5600 / Go 1.22.12，`go test -bench`）

| 派生档 | 源 | B3 基线 | 本批 | Python Pillow 12.3.0 同机 |
| --- | --- | ---: | ---: | ---: |
| cover 360×540 | 1000×1500 | ~66ms | **~37ms** | ~20ms |
| fanart 480×480 | 1920×1080 | ~74ms | **~48ms** | ~15ms |
| backdrop 1280×1280 | 1920×1080 | ~134ms | **~97ms** | ~33ms |

- 基准：`go/internal/imaging/derivative_bench_test.go`（`BenchmarkWriteDerivative{Cover,Fanart480,Backdrop1280}`）。
- 剩余差距来自 Go 标准库 jpeg 解码/编码 vs libjpeg-turbo（decode ~12ms、encode1280 ~27ms，无法在不引入 cgo libjpeg 的前提下消除；本批不新增 cgo 依赖）。**热缓存命中路径无重采样**，详情图二次加载只读 `data/thumbnails/<key>.jpg`（新增缓存命中/失效锁定测试）。
- 视觉 parity 门（plan §10 派生 MAE≤3）：对 **提交的 Pillow 12.3.0 golden**（`imaging/testdata/mae/`，含平滑渐变+锐利矩形+2px 条纹+种子噪声的对抗性夹具）实测 **cover 1.43 / fanart480 1.12 / backdrop1280 1.19**，全部 ≤3；定点核 vs 泛型核 ≤1 LSB（`TestFastScaleMatchesGenericKernel`）。
- 被否决的更快方案（留档）：纯 area-average 直降 cover MAE 9.26、无预降 bilinear backdrop MAE 13.9、固定 support（不展宽）MAE 19.9——均超门，未采用。Pillow 的 bicubic 收缩时同样展宽 support，本批实现与其同构。

## 3. Parity 证据（全部零外网 httptest/fixture）

| 项 | Python 事实来源 | Go 测试（新增/既有） |
| --- | --- | --- |
| 预览指纹公式（32 位、CJK、空值过滤、save_dir 回退） | `local_preview.task_fingerprint` | **新** `TestPreviewTaskFingerprintGolden`（3 个 Python 3.12 计算的金值，生成脚本 `artwork/testdata/gen_preview_fingerprint.py`） |
| Python 写的预览状态被 Go 承认并服务（NAS 迁移回归）；16 位指纹必须判 missing；重启恢复接管 running 态；Go 写回 32 位（回滚兼容） | `local_preview._state_current/_recover_one/_write_state` | **新** `TestPreviewStateWrittenByPythonIsServed`（独立序列化器重算指纹，不信任生产 helper；`TestPythonStyleFingerprintHelperAgrees` 锚定） |
| 40 帧拼图结构：4 列 1280×1932 / 5 列 1600×1572、132px 头带、40 格全填充、digest/状态 | `local_preview.collage_size/_compose` | **新** `TestPreviewCollage40FrameStructure`（fake 工具链） |
| 真实 ffmpeg 端到端生成（100s 合成片、软解、40 帧、复用） | `local_preview.generate` | **新** `TestPreviewGenerateWithRealFFmpeg`（本机 ffmpeg 8.1.2 实测 PASS 2.4s；无 ffmpeg 环境 SKIP，fake 测试仍锁状态机） |
| backdrop w1280 派生尺寸/ETag/缓存命中（哨兵字节证明不重生成）/mtime_ns 失效/304 | `artwork.image_response/_write_derivative` | **新** `TestBackdropDerivativeCacheHitAndInvalidation` |
| cover/fanart 编辑 save→restore **磁盘字节往返** | `cover_edit.restore`/`fanart_edit.restore` | **新** `TestCoverFanartEditByteRoundTrip` |
| 本地封面缺失→媒体服务器封面（library scope、index 0、sha256 ETag）；scope=task/index>0 不回落；共享目录 dvdid 消歧；本地背景缺失→媒体宽图 | `server._media_cover_for_task/_unique_media_movie/_folder_aliases` | **新** `TestCoverBackdropMediaFallback` |
| media-* 封面读取失败→本地刮削封面（目录别名匹配、360 缩略图）；index>0 保持媒体错误 | `server._local_cover_for_media/_media_image_response` | **新** `TestMediaCoverLocalFallback` |
| 派生 MAE≤3 视觉门 | Pillow 12.3.0 `thumbnail`+q82 optimize | **新** `TestWriteDerivativeMAEAgainstPillowGolden`（提交 golden，`gen_mae_fixture.py` 可复现） |
| 既有：缓存 key/ETag/304/?v= 金值、预览状态机、抽帧公式/黑帧重试/全黑失败、FC2 剧照、编辑族、候选/上传、metadata/NFO、copy、collection、playback、restore、ffmpeg 设置/验证、B10 批处理/VAAPI 降级 | 各 Python 模块 | B3/B10 既有测试全绿（未改语义） |

拼图**字节级** Python↔Go 等同不可能（采样 RNG、字体光栅化、JPEG 编码器不同），按 plan §7.6/§10 以结构+状态契约+MAE 视觉级对齐；docs 既有 sha 对照（`benchmark_preview.py` 的 collage digest）是 Python 跨构建口径，本批以结构测试与真实 ffmpeg 端到端覆盖 Go 侧。

## 4. NFO 决策

任务书「NFO 用 go/internal/nfo（若 go 分支无则 cherry-pick 或最小移植）」：go 分支无 `internal/nfo`；`origin/go-full` 的 `internal/nfo` 是 **javsp/nfo.py 刮削输出写入器**（write_nfo/Info 模板），与 metadata PATCH 需要的 **`tasks._write_metadata_nfo` 原位改标签**（保留其它字段）是不同契约。B3 已在 `artwork/nfo.go` 完成该最小移植（order-preserving token 树 + replaceText/uniqueid num/actor 重建），既有测试 `TestMetadataPatchWritesOverrideNFOAndManualCopy`/`TestMetadataCreatesNFOWhenMissing` 锁定。本批**保留最小移植**，不引入 go-full 包（避免死代码与契约错配）。已知限制沿用 B3 §4.6：与 ElementTree 空白/自闭合逐字节不保证（XML 语义等价）。

## 5. 诚实限制（未在本批闭环）

1. 协作者降级沿用 B3/wire 现状：`Search`（封面爬虫桥）nil → 搜索后台写 failed+固定中文；`Copy/Translate` nil → copy/fetch 502；`CoverBrowser` nil → WS 503。任务书允许「可先降级中文提示」，未改动。
2. 派生编码/解码仍 Go 标准库 jpeg，冷缓存单图比 Pillow 慢 ~1.5–3×（§2）；进一步需 cgo libjpeg-turbo（超出本批范围，未引入）。
3. `get_cover_path` 的 `indexed-*` media_index 兜底查询仍按 B3 注释保留 override 列表（未移植 media_index lookup）。
4. 预览采样时间点与 Python 不同（RNG 算法不同，seed 公式已对齐）；拼图像素/字体按视觉级口径。
5. 旧 Go 16 位指纹状态一次性失效重生成（§1）。

## 6. 验证输出

环境：Windows 11 / go1.22.12 / Python 3.12.10 / Pillow 12.3.0 / ffmpeg 8.1.2（本机）。

```text
$ cd go && go test -count=1 ./...
ok  javsp-go/internal/aichat        ok  javsp-go/internal/artwork
ok  javsp-go/internal/contracts/pyjson  ok  javsp-go/internal/crawlerconfig
ok  javsp-go/internal/discovery     ok  javsp-go/internal/downloaders
ok  javsp-go/internal/fnos          ok  javsp-go/internal/fnosdb
ok  javsp-go/internal/httpsrv       ok  javsp-go/internal/imagesearch
ok  javsp-go/internal/imaging       ok  javsp-go/internal/javranking
ok  javsp-go/internal/mediaservers  ok  javsp-go/internal/pathbrowse
ok  javsp-go/internal/presets       ok  javsp-go/internal/profile
ok  javsp-go/internal/sidecar       ok  javsp-go/internal/tasks
ok  javsp-go/internal/taskscan      ok  javsp-go/internal/verif
ok  javsp-go/internal/wire
（21 包全绿；sidecar TestTaskRunnerStreamsProgressAndExitCode 在并行满载下偶发
 日志时序 flake，单独/复跑全绿，与本批改动无关——本批未触 sidecar）

$ go vet ./...                              （无输出）
$ GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...   （exit 0）
$ gofmt（LF 口径）：新增/修改文件全部 clean；工作区 CRLF 为 autocrlf 基线现象，
  提交 blob 为 LF（与基线一致）
```

## 7. 复跑方式

```sh
export PATH=/c/Users/CRUZ/tools/go/bin:$PATH
cd go
go test -count=1 ./internal/artwork ./internal/imaging -v
go test -count=1 ./...
go vet ./...
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...
go test -run XXX -bench BenchmarkWriteDerivative -benchtime 15x ./internal/imaging/
# golden 复现（可选，需 Pillow 12.3.0 + numpy）：
python -X utf8 internal/imaging/testdata/mae/gen_mae_fixture.py
python -X utf8 internal/artwork/testdata/gen_preview_fingerprint.py
```

## 8. 变更清单

| 文件 | 变更 |
| --- | --- |
| `go/internal/artwork/preview.go` | 指纹 [:16]→[:32]（根因 1） |
| `go/internal/imaging/fastscale.go` | 新增：定点 Catmull-Rom + box 预降 + YCbCr 直转（根因 2） |
| `go/internal/imaging/resize.go` | Thumbnail 接入快路径；ToRGB NRGBA 快拷贝 |
| `go/internal/artwork/mediafallback.go` | 新增：本地↔媒体封面/背景回落（根因 3） |
| `go/internal/artwork/deps.go` | `MediaCatalog` 可选协作者 |
| `go/internal/artwork/routes.go` | cover/backdrop/media-* 接入回落；`writeMediaImagePayload` 抽出 |
| `go/internal/wire/app.go` | `artworkMediaCatalog` 适配 + Deps 注入 |
| 测试 | `preview_parity_test.go`、`image_read_parity_test.go`、`mediafallback_test.go`、`mae_compare_test.go`、`derivative_bench_test.go` |
| fixture | `artwork/testdata/gen_preview_fingerprint.py`、`imaging/testdata/mae/`（源+golden+manifest+生成脚本，~2.1MB） |