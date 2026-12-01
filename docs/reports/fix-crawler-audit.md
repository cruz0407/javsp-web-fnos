# fix 爬虫审计

审计基线 `acf8950003aa00ca46b307f229792bb02523a60e`。飞牛镜像 `sha-fdb01ae`，镜像 ID `sha256:0917632f7de50ae59f4a1185b9b34a395f817d0b34c9cc4aff16e33d9c61e785`。飞牛路径来自协调者只读清单。

飞牛禁用了内置 `airav`、`jav321`、`javbus`、`javdb`。动态目录中的五个脚本均保留，实际选择与顺序仍待预设和任务日志核对。

| 飞牛文件 | 仓库实现与来源 | 默认与可选项 | 依赖与维护证据 |
|---|---|---|---|
| `javdbfix.py` | 仓库示例 `examples/crawlers/javdbfix_v5.py:174`，来自另一会话的 JavDB v4。飞牛版本待核对 | 示例无默认引用，飞牛文件动态列出 | 示例使用预设镜像、`javdb575.com`、`javdb.com`，见脚本 19、74 行，维护提交 `c2d7f6c` |
| `javlibfix.py` | 仓库示例 `examples/crawlers/javlibfix_v4.py:83`，来自用户 v3 证书诊断版。飞牛版本待核对 | 同上 | 示例使用 `www.javlibrary.com` 与预设镜像，见脚本 22、28 行，维护提交 `801a6ae` |
| `jabusfix.py` | 名称对应内置 `vendor/JavSP/javsp/web/javbus.py:15`，实际来源待源码核对 | fix 动态列出，内置 `javbus` 默认启用 | 内置访问 `www.javbus.com` 或预设镜像，飞牛源码依赖待核对 |
| `airavfix.py` | 名称对应内置 `vendor/JavSP/javsp/web/airav.py:20`，实际来源待源码核对 | fix 动态列出，内置 `airav` 默认启用 | 内置访问 `www.airav.wiki` API，飞牛源码依赖待核对 |
| `jav321fix.py` | 名称对应内置 `vendor/JavSP/javsp/web/jav321.py:13`，实际来源待源码核对 | fix 动态列出，内置 `jav321` 默认启用 | 内置向 `www.jav321.com/search` 请求，飞牛源码依赖待核对。`610af96` 涉及内置图片处理 |

内置核心来自 [Yuukiy/JavSP](https://github.com/Yuukiy/JavSP)，见 `README.md:31`。默认选择见 `vendor/JavSP/config.yml:94`，前端静态项见 `javsp_web/web/assets/app.js:19`，动态登记见 `javsp_web/server.py:735`、`:751`。镜像基线中 fix 命中仅见示例、说明和测试。`javsp_web/storage.py:74` 创建数据目录，`:92` 仅在配置文件缺失时写默认配置，`:100` 仅在预设文件缺失时初始化。旧选择的模块导入与无效模块告警见 `vendor/JavSP/javsp/__main__.py:72`。剔除清单为空，现有证据未确认任一默认条目长期失效。

## 样本

- 内置 Jav321 使用匿名 curl 获取线上 HTML，再交给仓库 `parse_data`。`SSIS-001` 和 `SSNI-497` 解析出标题、封面与剧照，评分为空。`JAVSP-NONEXISTENT-999` 返回 HTTP 200 的搜索页，解析抛出 `MovieNotFoundError`。
- JavDB 官网与 `javdb575.com` 带 `f=all` 的常见样本搜索返回 HTTP 200 和结果区。官网带该参数的不存在样本返回 HTTP 200 且无结果区。按示例原始查询参数请求官网时，三个样本均由示例解析器归类为 `SiteBlocked`（HTTP 403）。`javdb368.com` 两轮遇到连接提前关闭。
- JavLibrary 主站搜索返回 HTTP 403 Cloudflare 挑战，`www.y78k.com` 两轮连接提前关闭。AirAV 内置 API 三个样本均遇到 HTTP 403 Cloudflare 挑战。JavBus 常见样本 HTTP 200，内容为年龄确认页。实机账号或浏览器接管条件下的结果待核对。
- 配套 Python 夹具覆盖正常解析、允许缺字段、镜像连接失败、限流、人工取消及错误页面。在线探测未验证飞牛数据目录里的改版实现，也未发现足以判定站点退役的证据。

## 图片回退

- 核心汇总保留各源的普通封面、高分封面和去重剧照。默认将内置 JavDB 普通封面排到最后。策略只查 `javdb` 键，`javdbfix` 的封面仍按源优先级处理。`vendor/JavSP/javsp/__main__.py:275`、`:338`。
- 开启高清时先试高清候选，再试普通候选。候选按配置重试，高清 HTTP 错误提前切换。候选耗尽后可选搜索引擎兜底，默认关闭。最终使用候选后缀写入输出封面并据此生成海报，失败时仍整理影片。`vendor/JavSP/javsp/__main__.py:590`、`:781`、`:923`，`vendor/JavSP/config.yml:174`。
- 剧照按聚合列表下载，验证内容并去重，逐张直写 `extrafanart/<序号>.png`。失败跳到下一候选。空列表或全部失败时没有外部补图。`vendor/JavSP/javsp/__main__.py:606`。
- Web 图像重试复用任务已记录的候选和已有图片。已有有效海报可让封面重试成功。重试不会重新刮削候选，空列表无法补图。逐张错误可能在已有成功图片时只显示在单张事件中。`javsp_web/tasks.py:2352`、`:2384`。单独的封面查找会遍历自己的内置列表和数据目录脚本，独立于任务预设的选源顺序。`javsp_web/tasks.py:119`。

## 飞牛待补脱敏输出

1. 已收到五个 fix、`config.yml` 和 `crawler-settings.json` 的路径清单，以及镜像 ID。补充镜像 RepoDigests 和相关预设文件路径。
2. 提供五个自定义脚本的入口、站点地址、依赖和版本线索，`config.yml` 爬虫段、`crawler-settings.json` 和当前使用的预设覆盖。Cookie、Token、密码、Authorization 和 URL 内嵌凭据统一替换为 `<redacted>`。
3. 提供各任务实际生效的源列表和顺序，以及与默认配置的差异。
4. 提供多个时间点的分源日志，包含时间、源名、错误类别和已脱敏的 URL。
5. 提供封面与剧照的回退实例，包括番号、失败字段、回退来源及最终结果。
