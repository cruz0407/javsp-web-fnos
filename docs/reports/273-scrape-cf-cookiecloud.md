# 273 · CookieCloud 优先，JavLibrary 最后兜底

基线 `c23e50de`。仅本地代码、测试和报告；未推送、未部署、未写生产 NAS、真实库或凭据。未连接真实站点或云账号，未尝试解决或绕过挑战。

## 业主补充：JavLibrary 最后执行，只有 javlibfix 可人工兜底

- 原 `config.yml` 把旧 `javlib` 放在 normal 第三位；生产 default 保存的选择中 `javlibfix` 在 `javdbfix` 之后、`jav321fix` 之前。新默认 normal 将 `javlibfix` 置于末尾，人工开关仍默认为关。已有预设不写回、不强行增加来源、不替换用户明确选择的版本。`import_crawlers` 对加载后的任务快照稳定重排，其他来源相对次序不变；历史预设界面可仍显示原顺序。
- 旧门控只推迟创建人工会话，站点请求早已开始。现在 `parallel_crawler` 在 CID 补充来源后再次排末，`javlib`/`javlibfix` 工作线程在进入解析器、发布 running 或发 HTTP 前等待本轮其他来源。其他来源并行；任一来源已发布成功结果则跳过整个 JavLibrary，全部失败、不可用或被健康跳过才放行。单源时立即执行；同站去重、健康跳过、整轮截止及结果隔离仍有效。若截止时尚有其他来源未完成，不再启动迟到的验证。
- `javlibfix` 每次先用按域快照请求；只有明确 CF 挑战且 `manual_browser_enabled=true` 时调用现有 `manual_solve`，不调用 `solve` 或旧 fallback。复用发现板块所用的底层人工浏览器与窗口管理，但使用刮削任务自己的 scope、内部 fetch/result 和取消、同域校验、超时、关闭语义，不共享发现任务令牌、页面或榜单状态。仅交付当前跳已过滤的 Cookie 元数据。人工等待受任务预算和人工超时限制，不受短 HTTP 超时截断。取消或超时不切镜像；缺少有效任务授权或服务不可达会如实失败。没有增加自动解题逻辑。
- 旧 `javlib` 同样排末，但只用快照，不再预探测或轮换代理。若希望使用人工窗口，请仅选 `javlibfix`、开启人工开关并确认任务窗口可用。其余四个目标脚本仍遇挑战立即停止。其他非目标来源保持原兼容行为。

## 现场核对（只读、脱敏）

- 生产 `data/presets.json` 的 default 开关为 `flaresolverr_enabled=false`、`manual_browser_enabled=true`。`tasks.db` 以只读 immutable 模式读取的主文件只有两条任务，不能代表含 WAL 的最新视图。另对 `tasks.db-wal` 只读做固定标记匹配：出现的两项布尔值与预设一致；相邻标记分别命中 javlibfix-v4 与旧服务提示、jabusfix 与人工服务连接失败、javdbfix-v3 与 WebsiteError。WAL 可含重复或过时版本，未还原单一任务的完整事务或环境，不能认定每条报错来自同一快照。
- `channel-health.json` 有 javlibfix-v4、SiteBlocked 和旧提示，`channel-health-skip.json` 含 javlibfix。结合反馈，健康跳过是此前失败的结果，不等于本轮实际发起了浏览器请求。jabusfix 在取页阶段进入人工服务，连接/超时/无效响应共用一个错误，无法进一步定因。javdbfix 在取页阶段聚合了 WebsiteError，不能据此断定解析器损坏或一定缺 Cookie。
- `data/crawler-settings.json`：下表五项均未禁用内置，`choice=built_in`、`explicit=false`；记录的内置哈希匹配基线，custom 哈希匹配现场文件（比较时兼容换行差异）。五份 custom 均不同于基线。Go `crawlerconfig/resolution.go` 默认优先可用内置，显式选择优先；Web 通过 `JAVSP_WEB_SOURCE_CHOICES` 传入 Python。`crawler_sources.py` 中 `custom_paths` 负责发现，`load_crawler` 在选择 built_in 时忽略同名 custom；**没有选择映射**且传入 custom 路径时才默认由 custom 覆盖。当前正常 Web 解析应走内置；未采集历史进程实际模块路径。

|脚本|现场 custom 关键特征|本次内置处理|
|---|---|---|
|javlibfix.py|scraper、显式挑战判断及旧服务指引|删除原自动服务指引；只有传输异常才试下一个入口，明确挑战按上述条件可交给人工窗口。|
|jabusfix.py|scraper、浏览器 Cookie 池|移除跨镜像复用浏览器凭据的路径；保留站点原有默认值，同域快照优先。登录/确认页为 CredentialError，不再换凭据或尝试下一站。保留 404 搜索及停放页回退。|
|javdbfix.py|两个 scraper 构造点、Cookie 名称诊断、WebsiteError|统一新建请求，按入口重选快照；分类和重试见下。|
|jav321fix.py|公共 POST 搜索与 GET 详情|两条路径均走新策略，保留原 POST 特殊链接解析；挑战不进入猜测详情地址的重试。普通无匹配并非 CF 证据。|
|airavfix.py|custom 使用 scraper，基线内置为普通 Request|显式新策略，保留 404 未找到语义。|

avsox 未找到不作 CF 归因；mgstage/prestige 的 IP 区域限制需独立核对获准使用的网络出口及地区，不在本次改动内。未改其他渠道、示例脚本、注册或标签。

## 根因和请求约束

1. 原 `Request.get` 并非完全漏注入：先检查 `manual_page`，普通网络请求已有按域扁平 Cookie，再把挑战交给 `browser_fallback`。人工开关独立于 FlareSolverr，关闭后者不会关闭前者；前者开启也只代表允许请求，并不保证服务可用。原 javlibfix 还在响应返回后写死旧提示。原 javdbfix 重建也使用 Request，但广泛捕获异常、记类型后跳镜像，最后一律 SiteBlocked，掩盖了包括人工服务 WebsiteError 在内的原因。
2. 四个目标脚本及旧 `javlib` 显式 `Request(cookiecloud_only=True)`，`javlibfix` 使用 `Request(manual_on_challenge=True)`。均为普通 requests、固定公共 UA、原配置代理/超时和网络预算，不启用 cloudscraper，不走已验证人工页缓存或 FlareSolverr。其他请求保持兼容；仅复用现有纯挑战判定与透传开关，不移除旧模块或全局配置。响应带挑战头或符合标题与 CF 标记组合且不走人工时抛脱敏 SiteBlocked，不把普通 403、503、429 一概描述为 CF。不再输出挑战内容、Cookie 名值、页面标题或查询串。
3. `cookiecloud.request_cookie_entries` 读取工作进程 `JAVSP_COOKIECLOUD_FILE` 快照，按主机边界及元数据域、路径、Secure、正数过期时间筛选。禁用自动重定向，最多六跳请求，每跳按目标重选，不把扁平凭据带给异域；不向另一来源重发 POST 数据。丢弃 `_cfuvid` 和 `__cf_chl*`；`cf_clearance`、`__cf_bm` 只来自快照，`JAVSP_CF_COOKIE_PASSTHROUGH` 默认开，`0/false/off/no` 关闭。未改变其他渠道的扁平 Cookie 接口。
4. 挑战时区分透传关闭、该域验证 Cookie 缺失或过期、已有但不被接受。检查对应实际入口（含镜像）的授权会话与最近同步状态，重新同步后新建任务；核对浏览器与工作进程的 UA 和代理出口 IP 是否一致。UA 使用 `base.headers` 的固定值，不从快照推断，也不自动刷新。站点可能绑定 UA、IP 或其他浏览器状态；不能据报错区分确切失效原因或保证可用。仍受阻则停止。
5. JavDB 对每个去重候选最多两次独立请求，重建时保留请求头、代理和超时，不复用 Cookie。传输异常、500/502/503/504、空响应或停放页可重试，耗尽为脱敏 WebsiteError。挑战、403、429 立即 SiteBlocked；401/登录与权限页分别分类，保留原本已精确命中搜索卡片时的详情权限降级。其他非成功状态、解析错误、缺失结构不会伪造成成功或挑战。已分类 WebsiteError 不再吞掉。未能验证生产每次 WebsiteError 的内部原因。

## 上线时由维护者操作

1. 备份五个同名 `data/crawlers/*.py` 及来源选择；先重建并更新包含 `vendor/JavSP/config.yml`、`javsp/{__main__.py,cookiecloud.py,flaresolverr.py,web/base.py,web/javlib.py}` 和五个 `web/*fix.py` 的完整应用，再重启工作进程。只替换脚本而沿用旧核心不支持新参数。
2. 优先在来源管理确认五项均选可用内置。按现场设置无需删除 custom；若实际环境显式选 custom、内置不可用或缺少选择映射，则切回内置，或审核本地定制后分别同步表中五份脚本并核对版本。不要覆盖无关脚本。回滚时核心和脚本成套恢复。
3. 核对预设与新任务快照、来源选择及 CookieCloud 同步状态；按管理流程复核或重置旧健康跳过，再用获授权的单源测试确认错误分类、只有符合上述条件的 javlibfix 会产生人工窗口且无敏感输出。旧任务和历史健康原因不会被本提交追溯修改。

## 离线验证

`python -m pytest -q` 运行 `tests/` 下 `test_cookiecloud_only.py`、`test_same_site_crawlers.py`、`test_other_site_crawlers.py`、`test_official_crawlers.py`、`test_flaresolverr.py`、`test_javdb_paired.py`、`test_javlib_paired.py`、`test_crawler_resolution.py`、`test_cookiecloud_sync.py`、`test_manual_verification_deferral.py`、`test_source_health.py`，以及 `test_manual_verification_binding.py`、`test_manual_verification_task.py`、`test_manual_browser.py`、`test_cover_progress.py`、`test_config_access.py`：**254 passed，45 subtests passed**。人工浏览器跨域测试原先看到 opening 即访问尚未创建的驱动，复现后改为等待 waiting；使用模拟驱动及回环接口验证成功跳过、失败放行、取消、超时、关闭和短 HTTP 预算隔离。覆盖域名/路径/Secure/过期/开关、重定向、UA、挑战与两种开关组合、镜像和重试边界、解析与兼容渠道。`git diff --check` 通过。未改 Go 注册或标签；尝试 `GOPROXY=off go test ./internal/crawlerconfig`，本机无 go 命令，未执行。未跑全部仓库测试、真实站点、线上任务或升级验证。
