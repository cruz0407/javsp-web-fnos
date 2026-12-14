# #170 A：飞牛旧缩略图只读核验

- 基线：`cruz0407/javsp-web-fnos` `bc9cce4e81a14e62c819506005b4dae2c289ab7b`
- 生产：`192.168.5.250`，JavSP Web `:8090`，飞牛影视 `:5667`
- 生产容器：`/javsp-web-fnos`，镜像 `ghcr.io/cruz0407/javsp-web-fnos:sha-bc9cce4`，
  `revision=bc9cce4e81a14e62c819506005b4dae2c289ab7b`，`StartedAt=2026-12-14T15:44:21Z`
- 样本：承接 #166 用户指定的三片 **SNOS-017、DLDSS-592、FC2-PPV-2526023**；
  166-A 旧样本报告在 `166-A` 工作树 `docs/superpowers/reports/2026-12-14-166/A.md`（未入库），本次按当前生产重新核验
- 约束：只读。未写 NAS、未清缓存、未改挂载、未重启容器、未调用写接口；报告不输出原图、凭据、签名 URL；
  target/cache 字节只在内存中解码和计算哈希，不落盘到仓库

## 结论先行

1. **源图与目标 WebP 正确**：三片当前目标均为 `poster-<movie_guid>-v1.webp`（2026-12-14 23:44:38–41 +08 写入）。
   目标 WebP 与源 `poster.jpg` 用同一桥接编码参数（Pillow 12.3.0/libwebp 1.6.0，`RGB`、`WEBP quality=90 method=4`）
   重编码后的 SHA-256 **逐字节一致**；解码尺寸与源 poster 相同、无裁剪/缩放；解码像素 PSNR 40.1–42.2 dB、MAE 1.44–1.77。
   全库 90 片的 180 个目标文件（poster+fanart）尺寸也全部等于同参数重编码尺寸。
2. **旧 400px 展示缓存仍在，且内容是旧代次**：三片旧的
   `poster-<movie_guid>.webp.400.0.-1` 缓存文件仍在原位，bytes/SHA/尺寸与 #166 记录一致（未被本轮版本化迁移改动）：
   SNOS `400×731`、DLDSS `400×600`、FC2 `400×570`。它们与当前目标预期的 400px 派生图
   （按宽 400 等比：`400×569` / `400×568` / `400×601`）尺寸/比例不符；与当前目标缩放后的解码像素
   PSNR 仅 8.5–12.3 dB、MAE 46.9–77.2，确证不是当前海报的 400px 图。
3. **版本化迁移后旧缓存是孤儿，当前 rel 的新缓存不存在**：
   `fnos_poster_versions.json` 90/90 为 `v1`；`entry.artwork.rel` 三片均为 `-v1.webp`；
   当前目标文件存在且时间晚于全部 cache 文件。全库 cache 中 **`-v1.webp` 命中 0 条**；
   旧固定名 400px poster 缓存仍覆盖 88/90 个 registry guid（2 个 `fv_...` 条目没有旧缓存）。
   因此“旧文件是否仍被界面命中”取决于飞牛 DB `item.posters` 当前值及展示 URL/客户端缓存：
   若 DB 已指向 `-v1.webp`，旧名缓存不应再被新 URL 命中（但本次无法直读 `trimmedia.db` 证实）；
   若仍命中旧名，才会继续显示旧图。**不能只看旧缓存存在就断言当前 UI 仍显示旧图。**
4. **检测边界**：生产容器当前只挂载 `/trim/db`、`/trim/img`、`/video`、`/app/data`、`/certs`，
   **未挂载** `/vol2/trim.media/cache/img`，环境变量也无 `JAVSP_FNOS_TRIM_CACHE_DIR`。
   app 侧当前没有可读缓存文件的通道，也拿不到飞牛媒体展示图：
   - `GET /v/api/v1/sys/img/<rel>?w=400` 未带媒体令牌返回 `200` JSON `{"msg":"Auth Failed","code":-2}`（43 字节）；
   - `trim-cli media status` 返回 `get Media OAuth configuration failed with HTTP 403`；
   - 应用 API `/api/fnos-bridge/poster/status` 未登录返回 401。
   所以在**当前挂载/权限下，app 内自动检测“源和目标正确但展示旧图”无法完成**；
   必须满足以下任一条件才能检测：只读挂载缓存目录（首选）、提供飞牛媒体 API 令牌/展示图接口、
   或有权限的旁路只读审计（本报告即用工作站既有 trim-cli 会话经 `file.download` 读取，报告中不含令牌/签名 URL）。
   未满足时 B/C 必须明确返回/显示“当前环境无法检测旧缩略图”，不得显示成功。
5. **可用性判断**：`snos017`/`dldss592`/`fc2` 三片的旧缓存已可读出并证明旧代次；
   但当前 `bc9cce4e` 版本化路径刚生成 `-v1.webp`，**尚无同 rel 的 `.400` 缓存**（0/90），
   也没有媒体 HTTP 200 响应头/字节证据；当前 UI 是否还显示旧图属于**未验**，
   需要读 `trimmedia.db` 当前 `posters` 或带媒体令牌请求展示 URL（或只读缓存挂载后按当前 rel 定位）。

## 只读命令与取证方式

```bash
# 生产容器、挂载与环境（只读）
trim-cli --host 192.168.5.250 --tls-insecure docker container inspect <container_id>
trim-cli --host 192.168.5.250 --tls-insecure docker container ls

# 目标/缓存元数据（只读）
trim-cli --host 192.168.5.250 --tls-insecure file search 'webp' /vol2/trim.media/cache/img
trim-cli --host 192.168.5.250 --tls-insecure file search 'v1.webp' /vol2/trim.media/cache/img
trim-cli --host 192.168.5.250 --tls-insecure file prop /vol2/trim.media/img/<aa>/<bb>/<file>
trim-cli --host 192.168.5.250 --tls-insecure file prop /vol2/trim.media/cache/img/<aa>/<bb>/<file>

# 源图（Windows 只读 SMB，NAS→本机，不回写）
# //192.168.5.250/飞牛影视/11/<sample>/poster.jpg、fanart.jpg
python - <<'PY'  # SHA-256、JPEG 量化表/质量、Pillow 解码尺寸
from PIL import Image
im = Image.open(r'//192.168.5.250/飞牛影视/11/<sample>/poster.jpg')
print(im.format, im.size, im.quantization[0])
PY

# target/cache 字节（只读）：使用本机既有 trim-cli 会话签名 /ogh/ac/w 的 file.download，
# 取临时下载 uri 后仅在内存读取；不打印 accessToken、签名 uri 或原图。
# 逐层解码、同参数重编码比较、PSNR/MAE 均在本地 Python/Pillow 内存中完成。

# 接口探测（只读）
curl -sS -m 8 -o /dev/null -w '%{http_code}\n' http://192.168.5.250:8090/health
curl -sS -m 8 -o /dev/null -w '%{http_code}\n' 'http://192.168.5.250:8090/api/fnos-bridge/poster/status?task_id=2449d22cd469'
curl -sk -m 8 -o /dev/null -w '%{http_code}\n' 'https://192.168.5.250:5667/v/api/v1/sys/img/<rel>?w=400'
trim-cli --host 192.168.5.250 --tls-insecure media status

# 代码基线（只读；本工作树分支较旧，按基线 bc9cce4e 读取）
git show bc9cce4e:javsp_web/fnos_bridge/refresh.py
git show bc9cce4e:javsp_web/fnos_bridge/runner.py
git show bc9cce4e:javsp_web/fnos_bridge/pins.py
```

说明：

- 166-A 报告记录过 file API 读 `/usr/local/apps/@appdata/trim.media/database` 被拒（errno `4100`）；
  本次复核 `/vol1/@appdata` 同样 `errno 4100`，`trimmedia.db` 经文件 API 不可读。
  因此当前 `item.posters` 的**直接数据库值**未由本报告读取；版本化路径结论来自
  `fnos_poster_versions.json`、`fnos_sync_state.db.entries.artwork`、目标文件属性与代码写入顺序。
- 本机 `trim-cli` 会话可读 `/vol2/trim.media/img` 与 `/vol2/trim.media/cache/img`（`file.download`），
  这是工作站旁路只读通道，不是 app 容器内可用通道（容器没有 trim-cli 会话/令牌，也没有缓存挂载）。
- 沙箱内 Linux `curl` 写 `/tmp` 失败不影响 HTTP 结论；状态码由 `-w` 输出取得。

## 脱敏计数

| 指标 | 计数 | 说明 |
|---|---:|---|
| `fnos_poster_versions.json` 条目 | 90 | 全部 `version=1`；poster `rel` 全部 `-v1.webp` |
| registry 中 `fv_...` 风格 guid | 2 | 无旧 400px 缓存；其余 88 个标准 32-hex guid 有旧缓存 |
| 源图 poster 存在 / SHA 匹配 registry | 90 / 90 | SMB 源 `poster.jpg` 与 `source_sha256` 全匹配 |
| 目标 WebP 文件存在（poster+fanart） | 180 / 180 | `file.prop` 全部存在；mtime 2026-12-14 23:44:38–41 +08 |
| 目标尺寸 = 源同参数重编码尺寸（poster / fanart） | 90/90 / 90/90 | Pillow 12.3.0、libwebp 1.6.0、q90/q88、method=4 |
| 全库 cache webp 文件（`file search 'webp'`） | 343 | poster 178、fanart 104、act 33、其他/哈希名 28 |
| cache 中 `-v1` 版本化文件 | 0 | 新 rel 尚未生成 400/540/1440 缓存 |
| 旧固定名 `poster-<guid>.webp.400.0.-1` 匹配 registry | 131 条 / 88 guid | 其中 film 分片（`md5(guid)[:4]`）88 条；另 43 条在同名其他分片 |
| 旧固定名 400px poster（全部，含未匹配） | 173 | 其中 42 条未匹配当前 registry |
| 旧 film 分片 400px 缓存早于当前 source mtime | 14 / 88 | 14 片可确定缓存代次早于当前源图 |
| 旧 film 分片 400px 缓存早于当前 v1 目标 mtime | 88 / 88 | 全部早于本轮 23:44 迁移 |
| 所有 cache webp 的 mtime 早于 v1 目标最早 mtime | 343 / 343 | cache max `1797182474` < target min `1797263069` |
| 匹配 registry 的 cache 条目早于当前 source mtime | 86 / 207 | poster 133 + fanart 74 匹配条目合计 |
| 三片旧主 400px 缓存与当前目标比例/尺寸一致 | 0 / 3 | 三片全部不符（见逐片表） |
| 三片同参数重编码与目标 WebP SHA 一致 | 3 / 3 | 逐字节一致（同编码参数，非跨编码直接比字节） |

补充：旧缓存还有同 guid 多分片/多尺寸（如 `fanart-...webp.1440/540`、`poster-...webp.540/60`）。检测时不能只按
`md5(guid)[:4]` 计算一个路径，必须按文件名/内容或扫描受限的分片目录。

## 逐片结论

### 1. SNOS-017

- Movie guid：`201403eb710e4b25a83297e307efebfe`（报告脱敏：`201403eb…`）；Directory guid：`fv_2579ed0e53a84c839baf1ab085f88702`（`fv_2579…`）。
- 当前 `posters` rel（app 状态/registry）：`/92/28/poster-201403eb…-v1.webp`；目标存在，`49056` 字节，mtime `2026-12-14 23:44:41 +08`。
- 导出引用：`entries.artwork.poster.refs` 同时含 movie guid 与 directory guid（两条引用）；旧缓存文件名使用 movie guid，不是 `fv_`。

| 层 | 路径（脱敏） | 编码/质量 | 解码尺寸 | 字节 | SHA-256 | mtime (+08) |
|---|---|---|---|---|---:|---|---|
| 源 poster | `/video/<sample>/poster.jpg` | JPEG，量化表匹配 q≈75，无 EXIF Orientation | 378×538 | 40375 | `969d198bcf1df21f89e4ef942a4dbddd19a7baad1290e4ba431608f30929ef59` | 2026-12-13 02:51:24 |
| 目标 WebP | `/vol2/trim.media/img/92/28/poster-201403eb…-v1.webp` | WebP VP8 lossy，代码 q=90/method=4 | 378×538 | 49056 | `4cfa2aa82e7177cd63fb6848d6d56334eeff24051fd8f54cc9c25aec1aba66dc` | 2026-12-14 23:44:41 |
| 旧 400px 缓存 | `/vol2/trim.media/cache/img/92/28/poster-201403eb….webp.400.0.-1` | WebP VP8 lossy，质量参数文件内不可读 | **400×731** | 51884 | `2945f4f508ce6c619d5c159d85a454b0ae3d0da6ee74ac98806b2fb4749b7ea0` | **2026-12-12 04:39:07** |
| 同一 guid 其他分片 400px | `/vol2/trim.media/cache/img/92/01/poster-201403eb….webp.400.0.-1` | WebP VP8 | 400×225 | 3214 | `5a4c53e624e026df0ae26a832bca000acd0d8a6d3a3944fba7c86f3f4256930a` | 2026-12-12 01:35:01 |

结论：目标与源同参数重编码 SHA 完全一致（无裁剪/缩放）；解码 PSNR 40.12 dB、MAE 1.77（WebP 正常损压）。
旧缓存 400×731（比例 0.547）与当前目标 378×538（0.703）比例不同，按当前目标应有 400×569；旧缓存 vs 当前目标缩放
PSNR 9.71 dB、MAE 63.2，确认是旧代次，不是当前海报。当前 `-v1.webp` 对应缓存不存在。

### 2. DLDSS-592

- Movie guid：`d0fbeff41ad344e5a6b14e7287d775fc`（`d0fbeff4…`）；Directory guid：`fv_e43123a24bdc4c778afb245ee0f89ea2`（`fv_e431…`）。
- 当前 `posters` rel：`/be/9d/poster-d0fbeff4…-v1.webp`；目标 `57816` 字节，mtime `2026-12-14 23:44:38 +08`。

| 层 | 路径（脱敏） | 编码/质量 | 解码尺寸 | 字节 | SHA-256 | mtime (+08) |
|---|---|---|---|---|---:|---|---|
| 源 poster | `/video/<sample>/poster.jpg` | JPEG，量化表匹配 q≈75 | 378×537 | 42996 | `b15340660b4a650be9edadd57f7586bf2cba108cf67bdc2a365f8fce4f7307d9` | 2026-12-10 01:52:44 |
| 目标 WebP | `/vol2/trim.media/img/be/9d/poster-d0fbeff4…-v1.webp` | WebP VP8 lossy，q=90/method=4 | 378×537 | 57816 | `648d7a2ceebf5200b54ce0afa7a84a317a2de7b9be95506a994b227886007b99` | 2026-12-14 23:44:38 |
| 旧 400px 缓存 | `/vol2/trim.media/cache/img/be/9d/poster-d0fbeff4….webp.400.0.-1` | WebP VP8 lossy，质量参数文件内不可读 | **400×600** | 43740 | `b0ebbeb5dbe22878c8a75a3a4a8a3da5a5c08ddf758a7944a5b03dc50fca86ab` | **2026-12-09 02:52:31** |
| 同一 guid 其他分片 400px | `/vol2/trim.media/cache/img/e6/08/poster-d0fbeff4….webp.400.0.-1` | WebP VP8 | 400×225 | 2678 | `4603087d305c18b83775e97cfddf8c3f40db436936f0e0a5788c0df577dc1011` | 2026-12-09 01:16:23 |
| 旧 fanart 缓存 | `/vol2/trim.media/cache/img/be/9d/fanart-d0fbeff4….webp.1440.0.-1` | WebP VP8 | 1440×967 | 140662 | `ffd8f03cf7b4fef9cfb71bfc5a9aa63fab51ccc862ac9f48e229acf8d27f4a1e` | 2026-12-09 02:52:44 |

结论：目标与源同参数重编码 SHA 完全一致；解码 PSNR 40.95 dB、MAE 1.67。
旧缓存 400×600（比例 0.667，旧 2:3 代次）与当前目标 378×537（0.704）不符，当前目标应约 400×568；
旧缓存 vs 当前目标缩放 PSNR 8.53 dB、MAE 77.2，确认旧图。当前 `-v1.webp` 缓存不存在。

### 3. FC2-PPV-2526023

- Movie guid：`59f118bd959748b89b9acada0aa9e454`（`59f118bd…`）；Directory guid：`fv_f3d37079cd924f9784051da113fc9cc0`（`fv_f3d3…`）。
- 当前 `posters` rel：`/d2/96/poster-59f118bd…-v1.webp`；目标 `15352` 字节，mtime `2026-12-14 23:44:39 +08`。

| 层 | 路径（脱敏） | 编码/质量 | 解码尺寸 | 字节 | SHA-256 | mtime (+08) |
|---|---|---|---|---|---:|---|---|
| 源 poster | `/video/<sample>/poster.jpg` | JPEG，量化表匹配 q≈75 | 217×326 | 12257 | `a57052e0b64e995f80c64c32c8b2621166ff80d9a02b65d6402ca637a57cf10f` | 2026-12-12 16:40:16 |
| 目标 WebP | `/vol2/trim.media/img/d2/96/poster-59f118bd…-v1.webp` | WebP VP8 lossy，q=90/method=4 | 217×326 | 15352 | `4b9830b256f58ee36a9335e43d0f919d4d14439f8b1ed2b095b330d911bd822e` | 2026-12-14 23:44:39 |
| 旧 400px 缓存 | `/vol2/trim.media/cache/img/d2/96/poster-59f118bd….webp.400.0.-1` | WebP VP8 lossy，质量参数文件内不可读 | **400×570** | 8288 | `479658603a3554fe32db99c7af2dcd6fbb20e7568c2707e19062df55cec9e3e7` | **2026-12-09 02:52:31** |
| 同一 guid 其他分片 400px | `/vol2/trim.media/cache/img/3e/11/poster-59f118bd….webp.400.0.-1` | WebP VP8 | 400×225 | 6284 | `f72f8cbac421fa9512e3e5974f9c2e2718cefe0eab7faf68853586c06757428d` | 2026-12-08 22:17:32 |
| 旧 fanart 缓存 | `/vol2/trim.media/cache/img/d2/96/fanart-59f118bd….webp.1440.0.-1` | WebP VP8 | 1440×1025 | 38004 | `8f0fa719b95f337ff0a361ec85d7c52cad84e838de90b75681b45b5d0b177d91` | 2026-12-09 02:53:25 |

结论：目标与源同参数重编码 SHA 完全一致；解码 PSNR 42.15 dB、MAE 1.44。
旧缓存 400×570（比例 0.702，旧 378×538 代次）与当前目标 217×326（0.666）不符，当前目标按宽 400 应约 400×601；
旧缓存 vs 当前目标缩放 PSNR 12.31 dB、MAE 46.9，确认旧图。当前 `-v1.webp` 缓存不存在。

### 逐片小结

- 三片的“源原图→目标 WebP”层均正确：目标路径已换成 `-v1.webp`，目标 bytes 与源同参数重编码完全一致，源/目标尺寸一致，不存在文档所列的选图/写入/裁剪错误。
- 三片旧的 400px 缓存均是旧代次（尺寸比例、像素内容、mtime 都能区分），且本轮 v1 迁移没有清理/刷新这些旧文件。
- 旧缓存存在 ≠ 当前页面必显示旧图：当前 v1 展示 URL 的缓存缺失；需要读 `trimmedia.db` 当前 `posters` 或媒体 API/缓存挂载后确认实际展示路径。

## 飞牛 Movie GUID、展示 URL、缓存定位与接口

### GUID / 行类型

- 飞牛 `item.guid` 为 32-hex（本报告三片为 `201403eb…`、`d0fbeff4…`、`59f118bd…`）；`fnos_sync_state.entries.item_guid` 与 `fnos_poster_versions.json` 键一致。
- 目录行是 `fv_...` guid（三片为 `fv_2579…`、`fv_e431…`、`fv_f3d3…`），也引用同一张 poster（`entries.artwork.refs` 同时含 movie 与 directory guid）。
- 展示缓存的主文件路径与 movie guid 的 md5 分片一致（`md5(guid)[0:2]/[2:4]`）；另有 43 条同名 400px 缓存落在非 `md5(guid)[:4]` 分片（解码样本为 400×225），说明不能只按当前 guid 的 md5 分片找缓存。

### 展示 URL 与缓存键

- 166-A 从飞牛媒体前端 bundle 归因的展示 URL：
  `https://192.168.5.250:5667/v/api/v1/sys/img<posters_rel>?w=400`。
  当前飞牛前端 bundle 仍包含 `sys/img` 常量与 `KE(e)=<sys/img>+e+"?w=400"` 的拼装逻辑。
- 对应服务端缓存文件：`/vol2/trim.media/cache/img/<aa>/<bb>/<basename>.webp.400.0.-1`；
  fanart 另有 `*.1440.0.-1`、`*.540.0.-1`，poster 另有 `*.540/60` 等。
  三片旧缓存文件名 `poster-<guid>.webp.400.0.-1` 对应旧 `posters_rel=/92/28/poster-<guid>.webp` 等；迁移后的 `-v1.webp` 尚无缓存文件。
- 直接请求需媒体认证：无媒体令牌请求展示 URL 返回 200 JSON `Auth Failed code -2`（43 字节）；
  `trim-cli media status` 403（Media OAuth 配置不可用）；JavSP `/api/fnos-bridge/poster/status` 与 `/api/fnos-bridge/status` 均 401。

### 可用只读接口 / 通道

| 通道 | 现状 | 能做什么 | 限制 |
|---|---|---|---|
| 容器内文件系统 | 已挂 `/trim/db`、`/trim/img`、`/video`、`/app/data` | app 可读源图、目标 WebP、trimmedia.db；可写 `-vN` 版本文件 | **未挂** `/vol2/trim.media/cache/img`，app 读不到 400px 缓存 |
| 飞牛 file API（trim-cli 工作站会话） | `/ogh/ac/w` `file.download` 对 `/vol2/trim.media/{img,cache/img}` 可用 | 只读定位、读取目标/缓存字节、拿 prop/search 计数 | 需要工作站已授权会话；报告中不含 token/签名 URL；`/vol1/@appdata`/trimmedia.db 返回 errno 4100 |
| 飞牛媒体 API `/v/api/v1/sys/img<rel>?w=400` | 无媒体令牌；未验证 200 图片响应 | 理论上可取实际展示字节 | `trim-cli media` 403、无鉴权 `Auth Failed code -2`；需要媒体 OAuth/token/签名能力 |
| SMB | `//192.168.5.250/飞牛影视` 是源 `/vol1/1000/飞牛影视`；`//192.168.5.250/javsp` 是 app 数据 | 读源图/应用状态文件 | 没有 `/vol2/trim.media` 共享；不能读目标/缓存/trimmedia.db |
| trim-cli docker | 有 container inspect/top/stats，无 exec；`docker request` 仅限 `appcgi.dockermgr.*` | 容器/挂载/环境核对 | 不能借 container exec 读 `/trim/db` 或缓存 |
| app API | `/api/fnos-bridge/poster/status` 等存在 | 已登录后可读当前引用/缓存边界 | 未登录 401；本次不读取用户凭据、不写 refresh |

### 可选只读缓存挂载（推荐配置，未在本次执行）

1. **只读挂载缓存目录（检测首选）**：
   - 宿主机 `Source=/vol2/trim.media/cache/img` → 容器 `Destination=/trim/cache`，`RW=false`（`:ro`）。
   - 可选设置 `JAVSP_FNOS_TRIM_CACHE_DIR=/trim/cache`（`refresh.py` 已支持 env，默认候选 `/trim/cache`）。
   - 好处：app 可按当前 `posters_rel` 的 basename 读取 `<rel>.400.0.-1` 的字节，解码比较；只读不会改动 NAS/缓存。
   - 注意：`refresh._purge_cache()` 当前在检测到目录存在时会尝试 `os.remove()` 定向删除；在 `:ro` 下会失败并进入 `errors`，B 应把“读取检测”和“删除失效”分离，只读挂载时应只检测/版本化换 URL，不把删除失败当成功，也不要误报 `invalidated`。
2. **媒体 API/令牌通道**：给 app 提供只读媒体图片接口或受控 token，直接请求 `GET /v/api/v1/sys/img<posters_rel>?w=400` 取实际展示字节；可验证实际 HTTP 响应/客户端缓存链。缺点是 token 管理与权限边界，当前 `trim-cli media` 尚不可用。
3. **外部只读审计**：工作站用现有 trim-cli/file API 定期只读导出元数据/解码比对，适合本报告这种核验，不适合容器内同步的即时检测。
4. **SMB 只读共享**：若管理员新建 `/vol2/trim.media/cache/img` 只读共享，也可作为旁路；本次未改共享/挂载。

## 全库 / 增量 / 自动轮巡建议与性能预算

### 检测算法（给 B）

- **不要比异编码字节**：源 JPEG、目标 WebP、缓存 WebP 必须分别解码到 RGB；比较解码尺寸/宽高比、裁剪几何和像素差异（PSNR/MAE 或感知哈希/SSIM）。
  - 目标层校验可用“同编码同参数重编码后 SHA 相等”作为精确校验（q90/method=4）；缓存层因其缩放/编码参数未知，只按解码尺寸/比例+像素相似度判定。
  - 当前缓存与当前目标预期 400px（宽 400 等比例，必要时不放大/按 fnOS 实际规则校准）若尺寸比例不符或 PSNR 明显低于阈值，即可判旧；本次三片差异极大（比例不同、PSNR 8–12 dB），阈值容易区分正常压缩（目标 vs 源 PSNR ~40 dB）。
- 定位缓存时：优先按当前 `posters_rel` 的 basename 找 `<basename>.400.0.-1`；不能假定只在 `md5(guid)[:4]` 分片；如只读挂载，限制遍历深度（保持 `_purge_cache` 的两层语义），按文件名过滤 poster/fanart + guid/basename。
- **区分“当前 rel 缓存”与“历史旧缓存”**：
  - 当前 rel（如 `-v1.webp`）缓存缺失 → 不能判“展示旧图”，应标记“未发现当前缓存/待生成或无法检测”；
  - 旧固定名/旧版本缓存仍在 → 标记“历史残留缓存”（可清理但需所有者/事务保护）；
  - 当前 rel 缓存存在且与当前目标预期不一致 → 确认旧图，执行定向刷新（复用版本递增/锁/事务/回滚，不手改源图）。
- 无缓存挂载/无媒体令牌：统一返回“当前环境无法检测旧缩略图”，不计入检测成功；不要用“旧文件存在”冒充当前展示失败。

### 调度建议

- **全库**：迁移/升级后跑一次全量元数据核对（90 条），覆盖存量旧缓存；只读检测零写，只有确认当前 rel 缓存过期才刷新。
- **增量**：同步/刮削后先看源图 mtime/哈希与目标 marker 是否变化；再检测受影响 guid 的当前 rel 缓存。历史存量用**有界轮巡**补齐，不漏检且不每轮全扫。
- **自动轮巡**：每次同步/定时任务取固定预算，例如每次 10–20 片或按 cursor 持久化游标轮转；优先选 `source_mtime > cache_mtime` 或 `target_mtime > cache_mtime` 的片；连续两轮无变化零写；每片一轮最多刷新一次。
- 并发/失败保护：按 guid 使用 `pins.film_lock`；检测与刷新分离；刷新复用现有版本递增/事务/回滚/限次重试；缓存读取遇到部分写/短读先 stat 两次或重试一次；失败保留“未验/失败”计数，不误报成功。

### 性能预算（本机实测 + 余量）

- 实测三张 400px WebP 本地内存 `decode+resize` 中位数 **23.26 ms**（P95 26.73 ms，约 7.8 ms/张；Pillow 12.3.0）。
- 全库 90 片仅解码/比较约 **0.7–1 s CPU**；加 90 个 cache stat/读取（本地 bind 或 SMB/网络文件系统另算）预计全库 **1–3 s**（网络共享盘或冷 I/O 需按实际挂载测量；建议预算上限 5 s、超时拆分批次）。
- 增量/轮巡 10–20 片/轮：**<0.5 s CPU**，读取 10–20 个 ≤150 KB 文件；无变化零编码、零写盘。
- 旧缓存目录 343 个 webp（当前），全目录遍历仅元数据可接受；不要对 1440px fanart/actor 缓存全量解码；仅 poster 400 目标按需解码。

## 失败 / 无权限 / 并发风险

- **无缓存挂载**：app 看不到 `/vol2/trim.media/cache/img`；检测必须返回“无法检测”，UI 不应显示“正常/已刷新”。
- **只读挂载与删除**：`:ro` 挂载下 `_purge_cache` 的 `os.remove` 会失败；必须区分“已检测”与“已失效”，版本化 URL 才是主机制，删除只能作为可选 rw 挂载下的附加动作。
- **媒体鉴权**：`/v/api/v1/sys/img` 需要媒体认证；`trim-cli media` 配置 403；不要用写操作或打印 token 换取读；token 泄露风险高。
- **DB 不可读**：外部 file API 读 trimmedia.db/`@appdata` errno 4100；app 容器内已挂 `/trim/db` 可读，但需登录态/业务代码路径确认 `item.posters`。不要用缓存文件名推断 DB 已更新到 v1。
- **旧缓存分片/多重性**：旧 400px 缓存 131 条匹配 registry 中只有 88 条在 film shard，43 条在别的 shard；全库/轮巡必须按 basename/过滤扫描或维护多路径集合，避免漏检。
- **并发**：fnOS 媒体服务可能在读取期间重写缓存（部分文件/原子替换）；检测应 stat 前后校验或重试一次；刷新与同步写入共用 per-guid 锁和 SQLite `BEGIN IMMEDIATE`/busy_timeout；同片并发只允许一次刷新；不要删除正在被引用/写入的当前 rel 缓存。
- **误判/保护**：只对有可靠当前 rel 证据的旧图刷新；缺失/不可解码/权限拒绝计“无法检测/失败”；保留人工封面、外部海报（现有 409/标记保护）和共享引用清理规则。
- **客户端缓存**：即使服务端缓存更新/版本化 URL 更换，飞牛 App/浏览器/HTTP 缓存仍可能保留旧图；需要界面验证或 cache-busting URL 版本（当前 `-v1.webp` 已提供 URL 变化）。

## 未验（明确边界）

1. 飞牛展示 URL 带媒体令牌时的真实 `200` 响应、`Content-Type`/`Cache-Control`/ETag、以及是否返回旧缓存字节：无媒体令牌，未验证；仅用工作站 file API 读取缓存文件字节作为旧缓存证据。
2. `trimmedia.db` 当前 `item.posters`/`poster_width`/`poster_height`/`update_time` 与数字 rowid：文件 API 拒绝 `@appdata`（errno 4100），本次未登录 app DB API；v1 引用为 registry + state + 目标文件/代码路径推定，不是直接 DB 查询结果。
3. 迁移后当前飞牛界面是否仍显示旧图：当前 `-v1.webp` 的 400px 缓存不存在（0/90），旧固定名缓存仍在但可能只被旧 URL/旧客户端命中；没有媒体 API/只读缓存挂载/UI 会话，无法断定用户当前看到哪一层。
4. 飞牛缓存失效触发条件（mtime/size/重启/定向删除/URL 变化）及客户端 App/TV 第二层缓存：只读，未做触发/清理/重启。
5. 只读缓存挂载尚未实际配置，`:ro` 下 `refresh._purge_cache` 的行为仅按代码推断；未改生产挂载/容器。
6. 全库只解码了 3 片样本；其余 87 片只有元数据/尺寸重编码计数，未逐片解码缓存做视觉比对。
7. 未检查飞牛 `trim.media` 索引 store 的数字 rowid 对应关系；未验证媒体 API 其他端点（`item/info` 等均 Auth Failed）。

## 给 B / C 的输入

- **B（自动巡检与定向刷新）**：
  - 生产当前已是 `bc9cce4e` 版本化 `-v1.webp`；三片目标 WebP 与源同参数重编码逐字节一致；旧固定名 400px 缓存仍存在（88/90 guid，131 条匹配，43 条在其他分片）且 v1 缓存为 0。
  - 在容器内要检测展示缓存，先加 `:ro` 挂载 `/vol2/trim.media/cache/img -> /trim/cache`（或提供媒体 API 令牌）；否则只能明确返回“无法检测”，不要以旧缓存文件存在报成功。
  - 当前 rel 的 `<rel>.400.0.-1` 不存在时是“未生成/未验证”，不是确认旧图；当前 rel 缓存存在但解码尺寸/比例/像素不符才是确认旧图；历史固定名缓存可单独标“残留”。
  - 缓存查找按 basename/受限遍历，不假设 shard=`md5(guid)[:4]`；比较必须解码后按尺寸/比例/像素（PSNR/MAE/感知哈希），禁止跨编码直接比字节；目标层可保持同参数重编码 SHA 校验。
  - 只读挂载下 `_purge_cache` 的删除会失败，需拆分“检测读取”与“删除”；刷新复用现有 `pins.film_lock`/版本/事务/回滚；无变化零写；14/88 film 缓存早于源 mtime 可作为优先候选。
- **C（巡检结果与无法检测提示）**：
  - 无缓存挂载/无媒体令牌时显示“当前环境无法检测旧缩略图”，展示需要配置的只读挂载（`/vol2/trim.media/cache/img -> /trim/cache:ro`，可选 `JAVSP_FNOS_TRIM_CACHE_DIR=/trim/cache`）或媒体接口/令牌；不显示成功态。
  - 计数区分：检测数、确认当前 rel 旧图数、已刷新数、失败数、未能验证数；另可显示历史残留旧缓存数（旧固定名/v1 缓存缺失）而不冒充当前展示故障。
  - 不要沿用上次结果；并发提交禁用；失败可重试；不要新增轮询循环（复用现有查询）。
