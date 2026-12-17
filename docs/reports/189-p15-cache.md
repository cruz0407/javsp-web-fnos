# 189·P15 — GO 读取 PY 盘上派生缓存（互写互认，首击 ms 级）

基线：`origin/go` = `77feb29d`（含 P12/P13/P14）。分支：`cruz0407/189-p15-cache`。
改动范围：`go/internal/imaging`（cachekey/resize/pillow_resample）、`go/internal/artwork`（derive/paths/stillcache）、
`scripts/detail_gate.py`（P15 交叉缓存门）、本报告。**未改 Python 栈**。

## 0. 结论

1. **键/布局/revision 语义已逐字段对齐 PY `javsp_web/artwork.py`**：GO 在 NAS 上 305 部影片 × 5 个派生端点（fanart/0 w320/w480、backdrop w768/w1280、cover thumbnail）共 1525 次请求**全部命中 PY 写出的 `data/thumbnails/<cache_key>.jpg(+.revision)`，status/字节/sha256 与 PY 0 差异**。
2. **NAS 首击慢的真根因不是缓存键不认，而是冷进程为解析 fanart/0 解码了整条剧照库**：62 张剧照的 `88641a578d8a` 在基线 GO 冷进程首击 1817.9ms（305 片 w320 扫描 p95 761ms、91/305 >50ms），PY 缓存其实已命中（字节一致）。新增 `fanart/0` 索引 0 的零整库解码路径（头部宽高比即可判定非 DMM 占位图，首张非占位图必为索引 0，无需计算全库 32×32 去重签名）+ `ToRGB`/Pillow LANCZOS 快速路径后，同一冷进程首击：
   - `88641a578d8a` fanart/0 w320：**6.4ms**（raw 11.6ms）；`23fcef4a3d9d` 4.3ms；`e7537c75800f` 7.0ms。
   - NAS 本机 305 片 w320 首击：**p50 3.1ms / p95 9.7ms / p99 13.9ms / max 43.1ms / >50ms 0 片**（PY 8094 同口径 p50 245.3ms / p95 501.7ms）。
3. **互认双向验证**：本地门 PY 写缓存 → 冷 GO 首击 **3.01ms**（≤50ms），fanart/backdrop/cover 字节+ETag 完全一致且 GO 未改写缓存文件；GO 写出的 w480 派生图被 PY 冷进程直接按字节服务（18448 B 完全一致，未重编码）。NAS 上 GO 写出的 13099 B `...-05a0b57ed5ad0830-320.jpg` 复制到 PY 8094 数据副本后，PY 直接返回同一 sha256/ETag。
4. **P12/P13/P14 收益保留**：NAS 8092 overview `all.count=91`、detail 200、fanart_count 10，304 热重验证 p50 fanart 2.8ms / backdrop 2.8ms / cover 2.9ms（≤20ms）；本地 `detail_gate.py --skip-timing` **287 pass / 0 fail**；完整计时模式 291 pass / 2 fail，仅 Windows 15.6ms 定时器刻度上的 `cover_thumb` 抖动（304 12.95ms vs PY 8.36ms=1.55×、热二击 13.49ms vs 9.94ms），与 P13 报告记录的既有 Windows 抖动同形。

## 1. 键/revision/布局对齐（PY `javsp_web/artwork.py`）

| 语义 | PY | GO（本轮修复后） |
| --- | --- | --- |
| 路径规范化 | `str(path.resolve())`（解析目录与末级符号链接） | `imaging.AbsolutePath`：目录 `EvalSymlinks` 记忆化 + 末级 `Lstat`/`EvalSymlinks`，与 `Path.resolve(strict=False)` 一致 |
| 缓存键 | `sha256(resolved)` + 可选 `-sha256(v)[:16]` + 可选 `-width` | 一致（`imaging.CacheKey`） |
| revision/ETag | `sha256("{resolved}:{mtime_ns}:{size}:{spec}:{version}")`，`spec=w{width}` 或 `True/False` | 一致（`imaging.Revision`） |
| `?v=` 处理 | `str(params.get('v') or '')` **不 trim** | 去掉旧的 `strings.TrimSpace`，原样参与键与 revision |
| 文件布局 | `data/thumbnails/<key>.jpg` + `<key>.revision`（64 字节 hex，无换行） | 一致；命中按 marker == revision 直接服务 |
| 互写互认 | — | GO 只写同布局；PY 读 GO 写的 `.jpg`+`.revision` 时按同一 key/revision 命中 |

补充：`ToRGB` 为 `*image.YCbCr` / `*image.RGBA` / `*image.NRGBA` / `*image.Gray` 增加快速路径（保持与 `color.NRGBAModel` 逐字节相同），`pillowResampleH/V` 做 1/3 通道专用循环（累加顺序不变）；800×450 JPG 的 `ToRGB` 13.9ms→2.8ms、全库冷扫描不再成为首击瓶颈。

## 2. CI 门（`scripts/detail_gate.py`，fixture 先跑 PY 再跑 GO）

新增 `Gate.cross_cache_gate()`（在既有 P12/P13/P14 门之后、独立端口/独立数据副本上跑）：

1. 只起 PY 栈，请求 `fanart/0?width=320&v=p15-cross-v1`、`backdrop?width=768`、`cover/0?thumbnail=true`，确认 `data/thumbnails` 写出 3 组 `.jpg+.revision`（6 文件）。
2. 停 PY，整目录复制 PY 数据副本给 GO，起 **冷 GO 进程**（仅 `/api/tasks?limit=1` 预热任务库连接，不触达 artwork），首击计时并断言：
   - **PY 写缓存→GO 首击 ≤50ms**（实测 3.01ms）；
   - GO 响应字节与 PY 派生图逐字节一致、ETag 一致；
   - GO 请求前后 `thumbnails` 全部文件 `(size, mtime_ns)` 不变（未重写/未重编码）。
   - backdrop w768、cover thumbnail 同样字节+ETag 一致。
3. GO 写反向：请求未缓存的 `fanart/0?width=480&v=p15-cross-v1`（GO 写出新 `.jpg+.revision`），停 GO，整目录复制给 PY，起 PY 冷进程请求同一 URL，断言返回字节与 GO 写入完全一致（未按 libjpeg 重编码）、ETag 一致。

运行：

```bash
python scripts/detail_gate.py --films 10 --skip-timing --skip-mixed \
  --go-binary <javsp-go> --report <report.json>   # 287 pass / 0 fail（含 3 条 P15 交叉门）
python scripts/detail_gate.py --films 10 --reuse-fixture \
  --go-binary <javsp-go> --report <report.json>   # 291 pass / 2 fail（仅 Windows cover_thumb 定时器抖动）
```

## 3. NAS 交叉复验（`javsp-go-preview:8092` 新二进制 vs `javsp-py-coldtest:8094`）

- 8092 容器：镜像 `go-preview-bb02245` 壳 + 本轮 `CGO_ENABLED=0 GOOS=linux` 二进制挂载 `/app/javsp-go`；数据副本 `/vol1/1000/javsp/p15-go-data` = `go-coldtest-data`（PY 已写全库派生缓存）的 `cp -a` 副本；原 `go-preview-data` 未动。
- **全库交叉读取（305×5=1525 请求）**：GO 返回 PY 派生图字节，status/字节/sha256 与 PY 8094 记录 **0 差异**。
- **冷首击（8092 重启后、image-search ready，NAS 本机 localhost 计时）**：

| 影片（剧照数） | GO 8092 fanart/0 w320 | GO raw fanart/0 | PY 8094 同请求 |
| --- | ---: | ---: | ---: |
| `88641a578d8a`（62） | **6.4 ms** / 10925 B | 11.6 ms / 67045 B | 842.0 ms |
| `23fcef4a3d9d`（61） | **4.3 ms** / 15354 B | 5.1 ms / 75716 B | 861.2 ms |
| `e7537c75800f`（10） | **7.0 ms** / 12778 B | 5.2 ms / 74515 B | 154.9 ms |

| 305 片 fanart/0 w320 首击 sweep（本机） | p50 | p95 | p99 | max | >50ms |
| --- | ---: | ---: | ---: | ---: | ---: |
| GO 8092（本轮） | **3.1 ms** | **9.7 ms** | 13.9 ms | 43.1 ms | **0** |
| PY 8094（同副本） | 245.3 ms | 501.7 ms | 815.5 ms | 879.5 ms | — |
| GO 基线（冷进程、同 PY 数据副本，客户端口径） | — | 761.3 ms | — | 1817.9 ms | 91 |

- **GO 写→PY 读**：8092 请求 `e7537c75800f/fanart/0?width=320&v=p15-nas-reverse-1`，写入 `6331c0eb...-05a0b57ed5ad0830-320.jpg`（13099 B，Go 编码，sha256 `b5b4ba21…`）；复制该 `.jpg+.revision` 到 8094 数据副本后，PY 8094 直接返回 **13099 B / sha256 `b5b4ba21…` / 同一 ETag**（未重编码）。
- **既有能力**：overview `all.count=91`（8092=8094）、detail 200；304 重验证 p50 GO 8092 fanart 2.8 / backdrop 2.8 / cover 2.9 ms vs PY 21.2/13.3/10.5 ms。

## 4. 测试与构建

- `go test -count=1 ./...`：全包通过（含新增 `TestAbsolutePathResolvesSymlinksLikePython`、`TestDerivativeCacheVersionKeepsWhitespaceMatchesPython`、`TestPlaceholderFromContentMatchesIsPlaceholder`、`TestFanartPathZeroMatchesGalleryFirstStill`）。
- `go vet ./...`、`go build ./...`：通过。
- `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build`：通过（32728556 B，NAS 8092 使用的即此二进制）。
- `scripts/detail_gate.py`：`--skip-timing` 287/0；计时模式 291/2（仅 Windows `cover_thumb` 定时器刻度抖动）。
