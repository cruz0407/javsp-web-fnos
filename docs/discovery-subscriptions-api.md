# `/next` 发现、排行榜与订阅 API

接口使用现有会话 cookie。已登录的管理员和操作员可查看和管理同一份服务器订阅。未登录或会话失效返回 `401`。HTTP 错误正文使用 FastAPI 的 `detail` 字段。

## 榜单与发现

| 接口 | 请求参数与返回值 |
| --- | --- |
| `GET /api/discovery/sources` | `{sources: [{id, name, periods, default_period?}]}`。内置来源为 `javdb`、`fc2`，支持 `daily`、`weekly`、`monthly`。已启用的 SakuraMedia 榜单来源按插件声明提供周期。 |
| `GET /api/discovery/rankings` | 参数 `source`、`period` 默认 `javdb`、`daily`。用户主动重试可传 `refresh=true`。返回 `{source, period, source_url, fetched_at, ttl_seconds, stale, error, items}`。 |
| `GET /api/discovery` | 参数同榜单。返回 `{local, subscriptions, ranking, subscription_errors}`。前三部分按番号跨区去重，优先放入本地近期入库、订阅发现、榜单。每区最多 12 项。`subscription_errors` 为 `{name, error}` 数组。 |
| `GET /api/discovery/plugins` | 管理员访问。返回登记结果、兼容能力和脱敏诊断。配置方法见 [SakuraMedia 插件兼容层](sakuramedia-plugins.md)。 |

卡片字段为 `{code, title, cover, source, owned, film_id}`。来源可能为 `local`、`javdb`、`fc2` 或 `javdatabase`。外部卡片还提供 `source_url` 和 `released_at`，榜单卡片提供原始 `rank`，本地卡片提供 `added_at`。缺封面或日期时返回空字符串。`film_id` 为本地馆藏 ID 或 `null`，可用来进入影片详情。`source_cover` 保留榜单来源图，`source_fanart` 为由 `ps.jpg` 竖版来源图推导的同目录横版地址（`ps.jpg`→`pl.jpg`，无此结尾时为空字符串），`backdrop` 为已入库影片的 `/api/tasks/{film_id}/backdrop` 基址（未入库为空字符串）；发现榜单的已入库横卡优先用该端点按卡片尺寸请求横版 fanart 派生档，失败后使用 `source_cover`，最后显示占位。发现榜单的未入库横卡优先使用 `source_fanart`（JavLibrary 榜单原生只给竖版 `ps.jpg` poster），加载失败回退 `source_cover` 的来源图，再回退占位。订阅页和其他竖卡继续使用本地 poster，不请求 fanart。库存取自本机 JavSP 馆藏。番号做全角、大小写、分隔符和 FC2 前缀规范化，保留数字前导零，只用明确的影片番号字段进行匹配。

榜单缓存记录实际抓取完成时间，TTL 为一小时。未发布上游更新时间时展示 `fetched_at`。过期后源站读取失败，有历史缓存时返回 `stale: true`、原抓取时间及 `error`。无缓存时榜单接口返回 `502`，发现接口会保留独立的本地及订阅数据，并在 `ranking.error` 报告失败。普通读取对失败结果退避 60 秒，主动重试可提前尝试。

### 来源证据

- JavDB 公开「有码」作品榜按页面次序提供名次，首屏作品卡片列出番号、标题、封面、发布日期与原始详情。开发环境实测三个周期可访问。原始页面：[日榜](https://javdb.com/rankings/movies?p=daily&t=censored) · [周榜](https://javdb.com/rankings/movies?p=weekly&t=censored) · [月榜](https://javdb.com/rankings/movies?p=monthly&t=censored)
- FC2 内容市场官方榜首屏提供显式名次、作品链接和封面。以官方作品链接中的数字 ID 生成 `FC2-数字`。开发环境实测三个周期可访问。原始页面：[日榜](https://adult.contents.fc2.com/ranking/article/daily) · [周榜](https://adult.contents.fc2.com/ranking/article/weekly) · [月榜](https://adult.contents.fc2.com/ranking/article/monthly)
- FANZA 公开路径返回年龄确认或无可验证的榜单结构，因此本版采用以上来源。第三方站点可能限流、改版或阻挡特定地区的请求。后端依照上述错误与缓存约定返回结果。

## 订阅

| 接口 | 请求体与返回值 |
| --- | --- |
| `GET /api/subscriptions` | `{refreshing, items}`。列表可在 `refreshing` 为真时轮询。 |
| `GET /api/subscriptions/actors?query=...` | 按演员名或现有别名映射返回 `{items: [{id, name, url}]}`。候选必须由用户选择。同名不同 ID 可分别订阅。共有别名返回 `422`，提示改用演员名或可验证的专属链接。 |
| `POST /api/subscriptions` | `{kind: "film" \| "actor", value}`。单片传番号，演员传候选 ID 或 `https://javdb.com/actors/<id>`。成功返回 `201` 和记录，重复返回 `409`，无效身份或番号返回 `422`。 |
| `GET /api/subscriptions/{id}` | 单条记录及状态。 |
| `PATCH /api/subscriptions/{id}` | `{paused: true \| false}`。暂停或恢复并返回记录。 |
| `DELETE /api/subscriptions/{id}` | 删除后返回 `{ok: true}`。 |
| `POST /api/subscriptions/refresh` | `202` 和 `{refreshing}`。提交一次所有启用订阅的刷新，正在运行的队列可共用，全部暂停时返回 `false`。 |

订阅记录包含 `id`、`kind`、`value`、`name`、`source_url`、`paused`、`created_at`、`last_checked_at`、`last_result`、`last_error`、`refreshing` 和 `items`。`last_result` 为 `unchecked`、`ok`、`empty` 或 `error`。`last_checked_at` 在第一次检查前为 `null`。结果卡片结构与发现相同，`owned` 和 `film_id` 每次读取按当前库存计算。无历史记录时待入库区为空，单片订阅仍可用输入的 `value` 提示用户选择对应源文件。

启用订阅每六小时由现有整理调度循环提交异步检查。单片精确匹配 JavDB 搜索结果，另可核对 JAV Database 番号详情与 FC2 官方作品详情。演员检查已选定的 JavDB 演员页，按发行日期浏览首屏。遇到 JavDB 搜索要求登录时可直接提交演员专属链接。已发现的结果按番号累积，检查失败时保留已有结果。`subscriptions.json` 与 `rankings-cache.json` 随现有 `JAVSP_WEB_DATA_DIR` 持久化，独立于原任务和设置文件。

手动整理继续使用现有整理页与 `POST /api/tasks`。未入库卡片可带番号作为显示提示，由用户提供视频路径并确认预设。订阅检查只更新资料与入库状态，不会触发下载或绕开现有下载设置。
