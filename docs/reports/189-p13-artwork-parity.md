# 189·P13 — fanart / backdrop / cover 真机 404 回归定位与修复

基线：`origin/go` = `2ce1ef41`（含 P12 `263c7157`）。NAS：`javsp-go-preview:8092`（镜像 `go-preview-13ff043` = P10+P12）对 `javsp-web-fnos:8090`（PY 生产 `sha-04fade5`）。
本轮未改 Python 栈；Go 栈改动：`go/internal/imaging`、`go/internal/artwork`；门改动：`scripts/detail_gate.py`、`scripts/shadow_compare.py`。

## 0. 结论（一句话版）

1. **404 不是 P12 代码引入的**：出问题的预览容器把 `/video` 绑定到了一个**带尾随 CR 的宿主路径**（`/vol1/1000/飞牛影视/11\r`），容器内 `/video` 为空，于是 detail 走 DB 记录 200、而 fanart/backdrop/cover 找不到源文件 404。修正挂载后同一镜像三端点 **200 且字节与 PY 完全一致**。
2. 但全库 305 部真实数据扫出了**真实的 Go/PY 字节差异**（且早于 P12）：`dmmReference` 字面量少抄了 1 个 `0xff`，叠加 16x16 采样用的是 CatmullRom/`TryScaleExact` 而非 Pillow 的 LANCZOS → DMM「NOW PRINTING」占位图识别失败（MAE ≈ 4.9 > 2.5），占位图留在剧照列表里，**整条 fanart 索引错位一位**，detail 的 `fanart_count` 也随之偏差。
3. P13 修复后：全库 305 部 `fanart/0, fanart/0?v=1, backdrop, cover/0, preview` **status/字节/ETag 0 差异**，detail JSON **305/305 字节一致**；P12 的 304 暖缓存收益保持不变（NAS 实测 304 p50 2.2–4.7 ms，全部 ≤ 20 ms）。
4. `cover/0?thumbnail=true` 的 **JPEG 字节**在两边本就不同（Go 标准库编码器 vs libjpeg `quality=82, optimize=True`），P12 之前即如此；几何尺寸、ETag、status 一致，门里按 status+ETag+尺寸断言并写明原因。

## 1. 任务 1：NAS 复现与根因

### 1.1 预览容器（现场）

```
$ docker inspect javsp-go-preview
Mounts: /vol2/trim.media/img -> /trim/img ; /vol1/1000/javsp/go-preview-data -> /app/data ;
        /vol2/trim.media/cache/img -> /trim/cache ; "/vol1/1000/飞牛影视/11\r" -> /video ;
        /usr/local/apps/@appdata/trim.media/database -> /trim/db
$ docker exec javsp-go-preview ls /video      -> 空（0 项）
$ docker exec javsp-web-fnos    ls /video      -> 300MIUM-1436 / 300MIUM-1457 / ACHJ-089-UC ...
```

用**完全相同的形状**（`/video` 挂空目录 + 全新数据副本 + 同一镜像 `go-preview-13ff043`）重放：

| 端点 | Go(13ff043, /video 空) | Go(13ff043, /video 正常) | PY(04fade5) |
|---|---|---|---|
| `/api/tasks/e7537c75800f` | 200 | 200 | 200 |
| `/fanart/0` | **404** 剧照不存在 | 200 / 74515 B | 200 / 74515 B |
| `/fanart/0?v=1` | **404** | 200 / 74515 B | 200 / 74515 B |
| `/backdrop` | **404** 背景图不存在 | 200 / 169026 B | 200 / 169026 B |
| `/cover/0?thumbnail=true` | **404** 封面不存在 | 200 | 200 |
| `/cover/0` | 200… | 200 / 47346 B | 200 / 47346 B |

即：**404 由挂载点源路径的尾随 `\r` 造成**（容器内 `/video` 为空），三端点对 PY 的 src 解析顺序（`_cover_paths` / `_fanart_paths` / `_backdrop_path`：本地片目录优先，`save_dir`/`poster_file` 回退）本身无差异。
另外该现场数据副本 `library_films` 为 0 行（WAL 里被写空，主库 305 行）——按该副本请求 `e7537c75800f` 会得到「任务不存在」；这同样是副本/挂载异常，不是代码回归（新副本下 detail 305/305 一致）。

### 1.2 修正挂载后全库扫描（305 部）发现的真实差异

同数据（prod 副本）、同挂载（`/video` + `/trim/db` + `/trim/img` + `/trim/cache` + 同一套 `JAVSP_FNOS_*` 环境）、同端口口径，PY(8096) vs Go(8102/13ff043) 逐部请求 6 个端点（1830 次）：

| 项 | P8 镜像 `17fdc0d` | P12 镜像 `13ff043` | P13 修复后 |
|---|---|---|---|
| status 不一致 | 0 | 0 | **0** |
| 字节不一致（fanart/0, fanart/0?v=1） | 16（8 部×2） | 16（8 部×2） | **0** |
| ETag 不一致 | 16 | 16 | **0** |
| detail JSON 差异（`fanart_count` 等） | 8/305 | 15/305 | **0/305** |

字节差异样例（`8c17edcd3be5` = `/video/IPX-247/IPX-247.H265.mp4`）：PY `fanart/0` = 93260 B，Go = 2732 B（`extrafanart/0.png` 是 DMM 占位图），Go `fanart/1` 才等于 PY `fanart/0` → **索引整体错位**。

### 1.3 根因（两条，均在 P12 之前）

1. `go/internal/artwork/stillsdup.go` 的 `dmmReference` 字面量：`artwork_validation.py` 的 256 字节参考前 17 个字节是 `0xff`，Go 只抄了 16 个，导致从第 16 字节起整表左移 1（`TestProbeRealDMMPlaceholder` 复现：旧表 MAE 4.99 / 校正后 0.008）。
2. 16x16 采样核：Python `validate_image._known_placeholder` 是 `image.convert('L').resize((16,16), Image.Resampling.LANCZOS)`；Go 旧码用 `imaging.Resize`（x/image CatmullRom），P12 又换成 `imaging.TryScaleExact`（Pillow thumbnail 的整数预缩 + 定点 Catmull-Rom）。两者对真实 90×122 NOW PRINTING 图都得不出 Pillow 的采样（MAE 4.91 / 4.94），`<= 2.5` 门永不通过。32×32 去重签名同样应是 LANCZOS RGB，旧码用 CatmullRom 近似。

## 2. 任务 2：修复（保留 304 暖缓存）

- `go/internal/imaging/pillow_resample.go`（新）：**逐位复刻 Pillow 8bpc LANCZOS**（`precompute_coeffs`：`filterscale=max(scale,1)`、`support=3*filterscale`、`center=(x+.5)*scale`、`xmin=int(center-support+.5)` 钳制、权重归一；`normalize_coeffs_8bpc`：`round(w*2^22)`；水平/垂直两趟均按 Pillow 夹到 8 位中间量；`convert('L')` 用 Pillow 的 ITU-R 601 整数公式；`convert('RGB')` 丢 alpha 保原色）。导出 `PillowLanczosGray16` / `PillowLanczosRGB32`。
- `go/internal/artwork/stillcache.go`：`placeholderFromImage` 用 `PillowLanczosGray16`，`signatureFromImage` 用 `PillowLanczosRGB32`（替换 P12 的 `TryScaleExact`）；stat-keyed 两层 LRU 与画廊级 stat-vector 暖缓存原样保留。
- `go/internal/artwork/stillsdup.go`：校正 `dmmReference`（256 字节与 `artwork_validation._DMM_REFERENCE` 完全一致）。
- `go/internal/imaging/fastscale.go`：删除已被替换且语义不足的 `TryScaleExact`（`thumbnailScale` 仍服务派生图 `Thumbnail`）。
- 测试：`imaging/pillow_resample_test.go`（对 Pillow 12 生成的 16×16 L / 32×32 RGB 金标**逐字节**断言）；`artwork/stillcache_test.go` 加真实 DMM 图回归 `TestPlaceholderDetectsRealDMMArtwork`（夹具 `artwork/testdata/dmm_placeholder.jpg`，2732 B 真机占位图）与 `TestPlaceholderDecisionMatchesPillowLanczos`。

NAS 复验（PY 8096 vs Go 8102，同一数据/挂载，305 部）：

| 端点 | 首击 200 bytes | 字节 | 304 暖 p50 / p95 / max | PY 304 p50 |
|---|---|---|---|---|
| `/fanart/0` | 74515（e7537c75800f）… 全库一致 | 一致 | **2.23 / 4.96 / 7.65 ms** | 24.30 ms |
| `/backdrop` | 169026 … 全库一致 | 一致 | **4.72 / 5.09 / 5.55 ms** | 16.32 ms |
| `/cover/0` | 47346 … 全库一致 | 一致 | **4.52 / 5.26 / 8.78 ms** | 16.52 ms |
| `/fanart/0?v=1` | 一致 | 一致 | 含在上表 fanart 行 | — |
| `/preview` | 一致 | 一致 | — | — |
| detail JSON | — | **305/305 byte-equal** | — | — |

（`thumbnail_encoder_delta=305`：仅 `cover/0?thumbnail=true` 的 JPEG 压缩字节不同，几何 360×540 一致、ETag 相同；修正挂载后的 13ff043/17fdc0d 也是同样差异，属编码器固有差，不在本轮回归范围。）

## 3. 任务 3：CI 真实数据门（`scripts/detail_gate.py` + `scripts/shadow_compare.py`）

夹具扩为 **NAS 形态**：

- `trimmedia.db`（真 sqlite，`item`/`item_media` 表，行含 `posters`/`backdrops` 相对路径与 `video` 映射）+ `img/`（trim 图片库）+ `trim-cache/`；每第 5 部片在 trim 库里也有一份**内容/尺寸不同的** poster 与 backdrop；
- 两栈启动环境注入 `JAVSP_FNOS_TRIM_DB / TRIM_IMG_DIR / TRIM_CACHE_DIR / MEDIA_DIRS`（`shadow_compare.Harness.extra_env`），与生产容器一致；
- `fnos_bridge.json` 的 `trim_db`/`trim_img_dir` 指向夹具同一路径。

断言扩展：

- 端点 5 → **7**：新增 `fanart/0?v=1`、`cover/0?thumbnail=true`；状态 cold/hot/second/conditional 全覆盖。
- 字节 parity：`fanart/0`、`fanart/0?v=1`、`backdrop`、`cover/0`、`preview` **逐字节**；`cover/0?thumbnail=true` 改断 status + ETag + **解码尺寸一致**（写明编码器差）。
- **本地目录优先**断言：`local movie folder wins over the trim library (fanart/backdrop/cover)`——trim 库存在的片上，两栈响应必须等于片目录文件字节且**不得**等于 trim 库图（10 片夹具：2 部×2 栈×3 端点 = 12 次）。
- 耗时断言：新增**绝对 304 预算** `304 revalidation p50 GO <= 20ms`（fanart/stills_v/backdrop/cover/cover_thumb）；原有 `304 p50 GO <= PY*1.5`、cold/hot/second 门与 6 并发 fanart 304 排队门覆盖新端点。

本地跑（Windows，`--films 10 --hot-rounds 2 --second-rounds 2`）：

- 全 timing 模式：**287 pass / 1 gating fail**；唯一失败是既有的 `hot second-hit p50 GO<=PY` 在 Windows 10 片小样本下的 `cover` 抖动（GO 10.63 vs PY 8.28 ms，Windows 15.6 ms 计时粒度），与 P13 改动无关；其余门（cold/hot/304 相对、304 绝对 ≤20ms、304 语义、6 并发排队 max 2.7 ms、本地优先）全绿。
- `--skip-timing` 模式：**282 pass / 0 fail / 0 parity_failures**（含本地优先断言）。

## 4. 任务 4：验证矩阵

| 项 | 结果 |
|---|---|
| `gofmt`（新增/改动 LF 文件） | 干净 |
| `go build ./...` / `go vet ./...` | 通过 |
| `go test ./...`（全部包） | 通过 |
| `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build` | 通过（23367832 B，NAS 复验用的就是这份二进制） |
| NAS 全库 305 部 × 6 端点 parity | status 0 / 字节 0 / ETag 0 差异；detail 0/305 |
| NAS 304 暖缓存 | fanart 2.23 / backdrop 4.72 / cover 4.52 ms（p50），max 8.78 ms，全部 ≤ 20 ms |
| NAS 首击 200 | Go 6.1–6.8 ms p50 vs PY 51.7–305.5 ms p50；字节与 PY 一致 |
| `scripts/detail_gate.py`（NAS 形态夹具） | `--skip-timing` 282/282；timing 模式仅既有 second-hit Windows 抖动 1 项 |

## 5. 残留 / 备注

- **现场容器需重建**：`javsp-go-preview` 的 `/video` 绑定源是带 `\r` 的 `"/vol1/1000/飞牛影视/11\r"`（空目录），重建时用干净的宿主路径 + 新数据副本；`/video` 为空时 Go 与 PY 都会 404，只是 detail 仍能 200，容易误判成「只有静图坏了」。
- 发布镜像需用 CI 重建（含本提交）；NAS 上留存的验证对：`p13-py`(8096, PY `sha-04fade5`)、`p13-go2`(8102, 本提交二进制，绑到 `ghcr.io/cruz0407/javsp-web-fnos:go-preview-13ff043` 壳)，数据副本 `/vol1/1000/javsp/p13-{py,go2}-data`。
- `cover/0?thumbnail=true` 的 JPEG 字节差分（Go stdlib vs libjpeg）是既有限制，如需像素级对齐需引入 libjpeg 系编码器，属另立条目。