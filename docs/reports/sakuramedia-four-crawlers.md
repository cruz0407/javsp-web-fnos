# SakuraMedia 四站爬虫对照

对照基线 `32f94d4e8e8558c8a37cb03dd3522438d2e6d884`。2026-12-02 15:29–15:39 UTC，在同一 Windows Orca 工作区进行 HTTP 探测。使用该工作区默认出网，未另设代理或切换地区，出口地理位置未核实。所有站点匿名，无账户登录。FANZA 新旧网页额外复测了本仓库已有的非账户年龄标记，GraphQL 无 Cookie。图片验证检查 HTTP 类型、尺寸、解码与 SHA-256 去重，已知占位图从有效统计剔除。

## 版本与许可

| 材料 | 固定版本或 Git SHA | SHA-256 |
| --- | --- | --- |
| 插件目录、开发文档、FAQ | SakuraMedia `f0de97e6aaac8e0eec712845084b6fcd4ab1308b` | `plugins.md` `e52401b213ce99d649887799ce9d6587d9a17559a9523d05f46d0e136828ac28` · `plugin-development.md` `585b8aecf2dd68655e8d5d73aedc2adad079bf23f90a99dc0be794fa8b5cd608` · `faq.md` `0e82351c03b38ca75205b9398e77bbe54a9eef992ecfb8a28bb303e61b1e6ca9` |
| 后端 SDK | Host API 18，`fa09aebd293add6e75f014c9935fd8d8970894dc` | `aa2c387cb0d1785eff300b2058d4420e2932cd104c15a757cbe6cbbb7795965e` |
| 插件市场索引 | `01e1ea92b41be3d28596179fbde04bca06a3d0f5` | `11e146bf3664817efe76152e715f0785987c2f827248dad05ef68f4ecd357cd1` |
| JavBus 发布 ZIP | `0.3.1` / API 18 | `b0954e84af58eb7562cd3ee6b5b548d171d71ae1212d4b5526f0d2aa3e9d3bba` |
| JavLibrary 发布 ZIP | `0.1.1` / API 18 | `cb3275bff8324a822d5179dbebfb8225f0d617fb0e130e1725a4a8fe70bbed8d` |
| DMM / FANZA 发布 ZIP | `0.1.2` / API 18 | `aa9b68d49c5c176af165a554fa00f542c83c9de4f9f3a64f430ed6409759ae20` |
| FC2 发布 ZIP | `0.1.1` / API 18 | `487a7fe7a1718d5657244b3c21f14943fabbd346caf533a049cccf19f9e0e456` |

四个 ZIP 的实测哈希与市场一致。主仓库、后端、市场及 JavBus、DMM、FC2 包内的 `LICENSE` 哈希均为 `1823af72809e35e7a7d2b7c2321ccd68a411724a095adbbf51566bcb59bed750`（PolyForm Noncommercial 1.0.0）。JavLibrary ZIP 无 `LICENSE`，发布包许可不可核实。仅查阅公开文档、包内元数据和独立核对所需的静态字段，未加载或运行插件。实现以本仓库的约定独立编写，提交中没有上游代码、样式、二进制或站点图片。Host API 提供按番号查询和临时图片路径交付。宿主验号后按启用顺序取第一个成功来源。本仓库继续合并来源并按已有发布链路处理图片。[SDK](https://github.com/tinypinglite/sakuramediabe/blob/fa09aebd293add6e75f014c9935fd8d8970894dc/plugin-sdk/README.md) · [插件目录与开发规范](https://github.com/tinypinglite/sakuramedia/tree/f0de97e6aaac8e0eec712845084b6fcd4ab1308b/wiki/guide) · [市场版本与下载](https://github.com/tinypinglite/sakuramedia-plugin-market/blob/01e1ea92b41be3d28596179fbde04bca06a3d0f5/index.json)

## 内置脚本来源与版本

在基线 `32f94d4`，`vendor/JavSP/javsp/web/` 下的 `jabusfix.py`、`javdbfix.py`、`jav321fix.py`、`airavfix.py` 和 `javlibfix.py` 五份内置文件与飞牛现网原始脚本逐字节一致。[五份文件的基线 SHA-256](sakuramedia-artwork-fallback.md#现网脚本与集成文件的-sha-256)仅适用于该提交中的内置文件。`c8f4964` 更新了其中两份内置实现，版本差异如下。

| 内置文件 | `32f94d4` SHA-256（与现网原件一致） | `c8f4964` SHA-256 | 改动目的 |
| --- | --- | --- | --- |
| `jabusfix.py` | `c7845c5e43c81c2c300c52c83783075f2f5c59516bfda2c9b330ce2502f0c86e` | `fa12d5dca712b47b53395f8018f64c0619642912566267d3bddcf15fe0768bc3` | 识别中英文详情番号，拒绝错配，缺少可选字段时保留有效资料，按页面顺序去重剧照。 |
| `javlibfix.py` | `05926c88303b6c9402c4173ea6e917ba18025f8cefc43bb94707d81c0c4b63f1` | `0536143b9509a90081e2de6ac874f8143e7d7e4b4aa0f558d6c1902bdeedf4fe` | 与 `javlib.py` 共用详情番号校验和剧照提取，保留唯一非蓝光结果优先的规则。 |

飞牛容器优先加载 `/app/data/crawlers/` 中的同名用户脚本。这些用户文件保持原样，现网已有同名脚本时继续运行用户原件。只有缺少对应用户脚本时，才会加载改进后的同名内置版。

## 逐站证据

| 源 | 入口与匹配 | 封面、剧照及优先级 | 失败行为与差异 |
| --- | --- | --- | --- |
| JavBus | 官方 `GET /{番号}`、`GET /en/{番号}`，探测均匿名可达。中、英文详情分别使用 `識別碼:`、`ID:`。市场 README 说明语言路径和人机验证。`jabusfix` 原先用中文行并直接接受详情所报番号。 | 同页 `a.bigImage[href]` 和图内 `src` 在样本中相同，剧照为 `#sample-waterfall` 内链接，按页面顺序。英语页证实使用相同图片。 | 假番号是真 HTTP 404。现有镜像连接回退、年龄/登录识别及 Cookie 池不需要改。按详情字段严格验号，允许缺可选资料。发布包详细图片回退不可核实。 |
| JavLibrary | `GET /cn/vl_searchbyid.php?keyword=番号`。发布包含 `vl_searchbyid.php`、`#video_id .text`，镜像可配置，默认 `www.f101w.com`。仓库支持直达或结果列表，已有唯一非蓝光优先逻辑，`javlibfix` 已验详情，默认 `javlib` 原先仅校验列表。 | 发布包明确含 `#video_jacket_img`、`div.previewthumbs a[href]`、`div.previewthumbs img[src]`。仓库均仅取封面。新增同一剧照链接优先、图片 `src` 兜底及 URL 去重，现网尺寸不可核实。 | 主站和上述镜像六个请求均 Cloudflare 403，英文镜像补测也为 403。访问阶段的无结果、限流、超时、回退顺序不能从本次在线结果核实。现有验证、镜像及非蓝光策略沿用。 |
| DMM / FANZA | 旧站 `GET /digital/videoa/-/detail/=/cid={cid}/`、404 后旧搜索。匿名旧、新网页均转年龄页，带现有年龄标记后旧站 301 到 `video.dmm.co.jp/av/content/?id={cid}`，三例返回字节相同的前端壳。网页公开 JS 与市场包共同证实 `POST https://api.video.dmm.co.jp/graphql`，按 CID 调用 `ppvContent(id:)`，返回 `id` 与不同语义的 `makerContentId`。 | `packageImage.largeUrl`、`mediumUrl` 分级，`sampleImages[].imageUrl` 保持目录顺序。旧 HTML 读 `#sample-video` 和样张图元素。 | GraphQL 正常产品和 `ppvContent: null` 同为 HTTP 200，错误响应/结构与无结果区分，CID 不一致时拒绝。GraphQL 市场包静态字符串也含 `legacySearchPPV`，其运行时排序与地区错误不可核实。 |
| FC2 | `GET /article/{商品号}/`，探测详情匿名可达，发布包 README 也声明不依赖 Cookie、年龄门或 Cloudflare。详情 `og:url` 含真实商品号。旧实现只根据输入写入 `dvdid`。 | `og:image` 为店铺主图，页面有 `w276` 缩略封面，样张 `data-feed=sample-images` 里的链接为 `w1280`，内层图片为 `w480`。旧实现有样张时用第一张作为封面。市场包含样张容器与存储 URL 字符串。两例解开 `w1280` URL 的存储图片均没有新增有效样张，部分尺寸反而从 1280 降到 800。保留官方大样张链接及顺序。 | `9999999` 为 HTTP 200 软 404，页标题为 `找不到您要找的商品`，无详情。登录重定向识别沿用。发布包下载失败的实际分支不可核实。 |

FANZA 前端 chunk SHA-256 `6bf7980e8f0def65128abf6fd4a6e6ec38b8ac1b150a783bd874efa7f023b721`。[站点公开前端资源](https://assets.video.dmm.co.jp/_next/static/chunks/9309-c4dcd6ef111a0c69-pc-20261201112452-3199c51.js)

## 匿名样本

精确率以可读正例详情为分母，假号单列。剧照值为 URL 与内容 SHA-256 去重后的有效张数。对照使用相同详情响应和图片出口，未运行 SakuraMedia 插件。

| 源 | 常见号码（精确 / 有效封面 / 剧照） | 缺字段样本（精确 / 有效封面 / 剧照） | 不存在或错号 | 与基线差异 |
| --- | --- | --- | --- | --- |
| JavBus | `SSIS-001` 是 / 1（800×538）/ 10 | `HEYZO-1032` 是 / 1（1100×619）/ 0，缺导演及剧照 | `ZZZZ-999998` 中英均 404，0 / 0 | 正例精确 2/2。中文正常数据相同，英文基线无法解析番号字段。补测 `ABP-001` 八个 CDN URL 实际是同一张已知 90×122 占位图，现有图片校验拒绝。 |
| JavLibrary | `SSIS-001` 不可核实 | `MIDV-010` 不可核实，无法确认缺字段 | `ZZZZ-999998` 不可核实 | 主站和默认镜像均 403，精确率和图数不可核实。离线夹具核对番号码错配与剧照字段。 |
| DMM / FANZA | `ssis00001` 是 / 2（2184×1468、1032×1468）/ 10 | `48midv00010` 是 / 2（800×537、147×200）/ 20，缺发行日期 | `zzzz999998` 返回 `null`，0 / 0 | 精确 2/2，旧网页三个响应均无法提取详情。`midv00010` 和 `48midv00010` 的 `makerContentId` 相同，CID 不同。 |
| FC2 | `FC2-4996298` 是 / 主图 1（716×716）/ 7 | `FC2-4715134` 是 / 主图 1（1080×1080）/ 4，缺原解析器所用日期字段 | `FC2-9999999` 软 404，0 / 0 | 正例精确 2/2。基线均有 1 张可解码封面，但选中了第一张剧照。官方缩略图均为 276×276，备用。剧照图数未变。 |

FANZA 的两组目录样张都是 120×90。针对 `awsimgsrc.dmm.co.jp` 同 CID 的数字样张命名，`jp-N` 大图逐张验证为 10/10 和 20/20 张有效，尺寸分别为 800×450、800×534 或 533×800，以及 720×540。其他格式继续使用目录原 URL。启用高清封面时，各源仍按已有规则先试高清候选，再试普通候选和 AVMOO。单张大样张下载失败沿用现有继续和缺项回退。

## 可重复验证

`tests/test_same_site_crawlers.py` 使用独立编写的最小 HTML/JSON 夹具。它覆盖中英番号、前缀错配、未提供日期或封面、JavLibrary 非蓝光优先、DMM CID 与厂商编号冲突、候选顺序及 FC2 软 404。本仓库已有的图片测试覆盖内容类型、解码和尺寸、同图去重、封面交换、逐张写入、历史重试、AVMOO 缺项回退与缓存。JavLibrary 正例现网未取得，仍须在可访问镜像的网络复核图片尺寸。
