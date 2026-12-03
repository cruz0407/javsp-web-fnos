# 以图搜图

登录后打开 `/next#/image-search`，选择、拖入或粘贴一张 JPEG、PNG 或 WebP 图片。结果按最高相似度排序，每个规范化番号展示一个匹配图，优先打开任务影片详情。对应不同视频文件的匹配可通过影片详情的「匹配到的版本」切换。首版定位是同图、缩放和重压缩后的近似匹配。大幅裁剪、完全不同的剧照、相似人物和语义检索超出当前能力。

## 离线算法与候选

| 候选 | 来源、许可及制品 | 推理及首版决策 |
| --- | --- | --- |
| `pixel-hash-v1` | 本仓库的 `javsp_web/image_search_features.py`，使用 Pillow 12.3.0（MIT-CMU）。模型文件与 SHA-256 不适用，权重体积为 0 字节。 | 已有 Pillow 解码。原始文件 SHA-256 精确匹配，纵横比、双向 128 位差分哈希和 6×6 YCbCr 网格保守召回、排序。随应用离线部署。 |
| MobileCLIP2-S0 | Apple ML Research Model TOU，仅限科研用途。官方 `mobileclip2_s0.pt` 为 299,864,852 字节，LFS SHA-256 `bc3bc861baa680df2f9e3dc1aa0acbe5a21af21032df385026dda70c33505aa6`。 | 官方示例使用 PyTorch、OpenCLIP 和 Pillow。转 ONNX 还需验证导出和 CPU 延迟，科研许可不适合随当前产品镜像交付。 |
| CLIP ViT-B/32 视觉 INT8 | Xenova ONNX 转换，模型卡标记 MIT。`vision_model_int8.onnx` 为 88,648,877 字节，LFS SHA-256 `0ab0c1b3ace708e539633af1744d5a95247fe4e14d3e08ff197ef82a6cb9bd93`。 | ONNX Runtime CPU、图像归一化和余弦相似度。仅模型已超过首版新增体积预算。未下载或测量推理。 |
| 哈希召回 + 嵌入排序 | 组合前两类制品，两种检索效果需分别用真实样本验收。 | 窄候选上的嵌入排序可改善近误匹配。依然要携带模型，且哈希漏召回的语义相似图无法进入排序。 |

许可和文件信息来源见 [Pillow 许可](https://raw.githubusercontent.com/python-pillow/Pillow/12.3.0/LICENSE)、[Apple 模型许可](https://github.com/apple/ml-mobileclip/blob/main/LICENSE_MODELS)、[Apple 制品清单](https://huggingface.co/api/models/apple/MobileCLIP2-S0/tree/main)、[Xenova 模型卡](https://huggingface.co/Xenova/clip-vit-base-patch32) 与 [ONNX 制品清单](https://huggingface.co/api/models/Xenova/clip-vit-base-patch32/tree/main/onnx)。候选 SHA-256 取自上游 LFS 元数据。

## 索引范围与失效

SQLite 文件为 `JAVSP_WEB_DATA_DIR/image-search.sqlite3`，记录影片 ID、封面或剧照类型、本地路径、文件状态（含 mtime 和大小）、图片 SHA-256、特征以及影片内容指纹。读取现有本地影片目录记录，覆盖本地刮削和被整理扫描登记的影片。目录记录必须提供本机可读的影片路径。远程媒体服务器专有图片需先作为本地影片资料落盘并登记。单片目录可匹配通用命名的 `poster`、`fanart` 和 `extrafanart`，有多部影片的目录仅匹配带片名的图片以避免错绑。

服务启动后后台扫描，完成后每 5 分钟检查一次。每次单线程扫描并按实际线程 CPU 时间休眠两倍时长，通常约占单核三分之一。文件状态未变时复用图像特征。查询与扫描分别执行，扫描完成后用短事务切换仍有效的结果。管理员可暂停、继续或重建，暂停状态在当前服务进程内有效。有上一轮可用索引时，重建期间可继续查询。

每次返回命中或读取匹配图前，重新核对影片在目录中的归属、本地视频内容采样和图片完整 SHA-256。找不到文件、内容被替换或归属变化时立即忽略，下一轮清理失效图。影片移动后，整理或增量扫描登记新位置，下一轮使用新路径，旧路径立即失效。重建保留原影片内容绑定，防止把同路径的新视频重新挂到旧影片 ID。视频按头、中、尾最多各 64 KiB 采样，排序结果限 12 部影片。

上传仅在内存中处理。接受单帧 JPEG、PNG、WebP，最大 8 MiB、1600 万像素，上传时限 15 秒，同时处理最多两次查询。索引状态会说明当前算法无需模型文件。SQLite 损坏时检查权限和磁盘空间并从备份恢复索引，保留视频绑定证据。

| 方法及路径 | 说明 |
| --- | --- |
| `GET /api/image-search/status` | 会话鉴权。返回状态、可查询标志、影片和图片数、本轮进度、诊断和算法能力。 |
| `POST /api/image-search/query` | 会话鉴权。请求体为原始图片字节，`Content-Type` 声明图片类型。返回 `results`，每条含 `film_id`、`score`、`kind`、`image_url`、`detail_url`、标题、番号、文件标签 `file_label` 和其他匹配版本 `versions`。无匹配时 `results: []`。 |
| `GET /api/image-search/images/{image_id}` | 会话鉴权。根据不透明 ID 返回校验后的缩略图。 |
| `POST /api/image-search/pause` | 管理员鉴权。JSON `{ "paused": true }` 暂停，使用 `false` 继续。 |
| `POST /api/image-search/rebuild` | 管理员鉴权。HTTP 202，安排完整提取，保留影片绑定。 |

## 合成样本实测与 NAS 预算

运行 `python scripts/benchmark_image_search.py --films 60`。使用独立临时 SQLite 和 60 部合成影片，每部一个 420×600 封面和三个 640×360 剧照。查询样本包含同图、缩放重压缩图和无结果，各 15 次。环境为 Windows 11 x64、Ryzen 5 5600、64 GiB 内存、本地文件系统、Python 3.12.10、Pillow 12.3.0、SQLite 3.49.1。

| 指标 | 实测 |
| --- | ---: |
| 240 张首轮索引，默认限速 | 8.697 秒 |
| 无变化复扫 | 0.476 秒 |
| 进程峰值 RSS | 40.1 MiB，生成夹具后、索引前的峰值为 31.2 MiB |
| 单次检索 P50 / P95 | 13.44 / 24.91 毫秒，含解码和文件校验，不含 HTTP |
| SQLite 文件 | 237,568 字节（232 KiB），关闭连接后 |

NAS 试运行预算按 2 核 x86-64、4 GiB RAM、20,000 部影片和 100,000 张本地图片估算。索引分配 256 MiB（含 WAL 和扫描暂存），进程在既有服务之上预留 300 MiB 供一次后台解码和两次并行查询。按样本速率和较弱 NAS CPU 的 2–3 倍系数估计首轮 2–3 小时。线性扫描特征的 P95 目标为 2 秒以内，需用真实素材验证。视频采样每轮最多约 3.7 GiB，NAS 实际 I/O 超过预算时可暂停。100,000 张以上应先测候选量、挂载延迟和内存，再评估特征分桶或 ANN。

新增模型和推理依赖为 0 字节，镜像新增应用代码和前端资源的预算为 1 MiB。Docker 工作流以 `docker image inspect` 记录 Linux amd64 镜像总量，并用同 SHA 镜像执行容器内的 `/next` Playwright 验证。发布前尝试拉取上一个已发布的镜像，记录其提交与体积差值。上述本地实测未接触飞牛生产数据，NAS 真机性能、真实图片精度与远端挂载 I/O 尚未测量。
