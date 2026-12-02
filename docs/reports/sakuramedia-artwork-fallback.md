# SakuraMedia 图片回退

## 公开接口与许可

SakuraMedia Host API 18 使用进程内 Python 插件。插件以 `register(context)` 声明 `catalog.metadata_source`，通过 `fetch_movie(movie_number)` 返回 `PluginMovieMetadata`。封面和剧照以临时文件路径交付，宿主校验返回番号，按启用顺序尝试来源并采用第一个成功结果。JavSP WEB 自行解析 AVMOO 公共接口，只读取图片候选。来源见 [Host API 18 开发文档](https://github.com/tinypinglite/sakuramedia/blob/main/wiki/guide/plugin-development.md) 和 [宿主来源分派](https://github.com/tinypinglite/sakuramediabe/blob/fa09aebd293add6e75f014c9935fd8d8970894dc/src/service/catalog/plugin_sources.py)。

主仓库、后端和插件市场当前 `main` 使用 PolyForm Noncommercial 1.0.0，复制分发受非商业用途和声明条件约束。下表六个市场包均通过市场登记的 SHA-256 核对。包中可读内容包括描述、环境、入口和配置。主要实现是 Python 3.10 的 Linux 编译扩展。JavLibrary 的发布包未附许可证。JavSP WEB 复用可公开核对的接口和行为，以独立 Python 实现；仓库不包含上游插件代码或二进制。见 [宿主许可证](https://github.com/tinypinglite/sakuramediabe/blob/fa09aebd293add6e75f014c9935fd8d8970894dc/LICENSE) 和 [市场许可证](https://github.com/tinypinglite/sakuramedia-plugin-market/blob/01e1ea92b41be3d28596179fbde04bca06a3d0f5/LICENSE)。

| 插件 | 发布包中可核对的行为 | 包内许可 |
| --- | --- | --- |
| [AVMOO 0.2.1](https://github.com/tinypinglite/sakuramedia-plugin-market/releases/tag/sakuramedia_avmoo_metadata-v0.2.1) | 搜索 API 按番号精确筛选，再取详情的 `posterLarge` 和 `sampleLarge`，图片 CDN 为 `jp.netcdn.space`。 | PolyForm Noncommercial 1.0.0 |
| [JavBus 0.3.1](https://github.com/tinypinglite/sakuramedia-plugin-market/releases/tag/sakuramedia_javbus_metadata-v0.3.1) | 通过站点影片页的番号字段识别，英文用 `/en/`，中英字段名分别处理，交付封面和剧照。 | PolyForm Noncommercial 1.0.0 |
| [DMM / FANZA 0.1.2](https://github.com/tinypinglite/sakuramedia-plugin-market/releases/tag/sakuramedia_dmm_metadata-v0.1.2) | 按番号查询 DMM 官方 GraphQL 目录，交付封面和样张。 | PolyForm Noncommercial 1.0.0 |
| [FC2 0.1.1](https://github.com/tinypinglite/sakuramedia-plugin-market/releases/tag/sakuramedia_fc2_metadata-v0.1.1) | 按商品号读取 FC2 官方商品页，获取封面和样张。 | PolyForm Noncommercial 1.0.0 |
| [FC2CMADB 0.1.1](https://github.com/tinypinglite/sakuramedia-plugin-market/releases/tag/sakuramedia_fc2cmadb_metadata-v0.1.1) | 按商品号读取镜像商品页，提供封面，剧照列表为空。 | PolyForm Noncommercial 1.0.0 |
| [JavLibrary 0.1.1](https://github.com/tinypinglite/sakuramedia-plugin-market/releases/tag/sakuramedia_javlibrary_metadata-v0.1.1) | 从可配置镜像读取番号、封面、预览图、统计和评论。默认镜像 `www.f101w.com`。 | 未确认 |

通过 AVMOO 公开网页的请求定义和发布包静态字符串核对了 `POST /jav/data/api/search`、`POST /jav/data/api/getMovie`、`movieId`、`movieFanHao` 及图片字段。匿名 `curl` 和内置 Python 适配器都用 `SSIS-001` 得到精确搜索结果，详情返回同一番号、封面和 10 个剧照 URL。文件写入由离线夹具验证。飞牛出口、其他插件请求分支和镜像行为待核对。[AVMOO 网页入口](https://avmoo.shop/) · [插件网络说明](https://github.com/tinypinglite/sakuramedia/blob/main/wiki/zh-CN/faq.md#元数据插件网络与代理)

## 使用方式

「刮削预设 → 图片与字幕 → AVMOO 封面与剧照回退」默认开启。先尝试所选来源的封面，再按番号查找 AVMOO 封面，之后才使用预设中开启的 Google 兜底。剧照先下载原来源的图片，再补下载失败的序号；原来源未给剧照时可从 AVMOO 获取。已有有效图片直接复用。每张图在通过响应类型、尺寸、解码和占位图校验后写入，并立即更新任务进度。历史任务重试沿用已记录的封面和剧照路径。

旧预设的 `javbus`、`javdb`、`airav`、`jav321` 会分别转换成 `jabusfix`、`javdbfix`、`airavfix`、`jav321fix`。预览和任务保留原顺序并去重，替代源不可用时显示跳过原因。原预设文件会在管理员主动保存时更新。同名脚本优先使用数据目录中的用户版本。

## 现网来源证据

三份默认启用的现网来源为 `jabusfix`、`javdbfix`、`jav321fix`。`airavfix` 与 `javlibfix` 可在预设中选用。同时选择 `javlib` 和 `javlibfix` 时，同一影片只运行配置中排在前面的一个，并提示已跳过另一个。

### 现网脚本与集成文件的 SHA-256

`309c302` 的交接文件与原始哈希均一致。该提交的集成文件中，`jabusfix` 删除了浏览器 Cookie 池和换 Cookie 重试，并调整了镜像取值与错误处理。`javdbfix` 将两处镜像键读取改成了 `.get()`。本次更正恢复这两份脚本的原始字节。表中的集成 SHA-256 指更正后的 `vendor/JavSP/javsp/web/` 文件。

下表记录的是 `32f94d4` 中的内置文件快照。`c8f4964` 更新后的 `jabusfix.py` 与 `javlibfix.py` 使用新的 SHA-256，见[内置脚本来源与版本](sakuramedia-four-crawlers.md#内置脚本来源与版本)。

| 来源 | 现网原始 SHA-256 | 更正后集成 SHA-256 | 逐字节一致 | 必要差异与现网证据 |
| --- | --- | --- | --- | --- |
| `jabusfix` | `c7845c5e43c81c2c300c52c83783075f2f5c59516bfda2c9b330ce2502f0c86e` | `c7845c5e43c81c2c300c52c83783075f2f5c59516bfda2c9b330ce2502f0c86e` | 是 | 脚本无差异。恢复现网 Cookie 池、换 Cookie 重试和镜像逻辑。现网成功 4 次。 |
| `javdbfix` | `2499bce54e11ace916433bdc56b742c20e4dd4c1c02ac9c5022749311bf681c0` | `2499bce54e11ace916433bdc56b742c20e4dd4c1c02ac9c5022749311bf681c0` | 是 | 脚本无差异。恢复原始镜像键读取。现网成功 4 次。 |
| `jav321fix` | `1ea488daec1ed32fbb6465947d28f3a1c0e8ec5ddcf21bae0c1ccd854e76f278` | `1ea488daec1ed32fbb6465947d28f3a1c0e8ec5ddcf21bae0c1ccd854e76f278` | 是 | 脚本无差异。匹配详情品番并按 CID 过滤图片。现网成功 4 次。 |
| `airavfix` | `b47e05d7d3ac50b028b5b43d160d8c9c710decb23e22e39ba30708933251348d` | `b47e05d7d3ac50b028b5b43d160d8c9c710decb23e22e39ba30708933251348d` | 是 | 脚本无差异。从番号 API 读取封面和剧照。现网 3 次 HTTP 403、1 次未找到。 |
| `javlibfix` | `05926c88303b6c9402c4173ea6e917ba18025f8cefc43bb94707d81c0c4b63f1` | `05926c88303b6c9402c4173ea6e917ba18025f8cefc43bb94707d81c0c4b63f1` | 是 | 脚本无差异。匹配详情并提供封面。现网 4 次失败，原因待核对。 |

兼容处理位于宿主。旧快照缺少 `javbus` 或 `javdb` 镜像键时，配置模型分别补入 `www.javbus.com` 和 `javdb575.com`，并保留已有值。Chromium 辅助函数在没有本地资料目录的容器中返回空列表，确认页和登录页由现网脚本报告凭据错误。JavBus 和镜像各自的 CookieCloud 注入由共享请求按域完成。离线测试覆盖无浏览器目录、候选 Cookie 筛选和切换，以及镜像证书失败时回退官网并重新选择该域 Cookie。
