# 282 · 对齐 MissAV 发现页与详情请求

## 结论与证据

独立工作树 fetch 后 HEAD 与 origin/main 均为 `b3c4a62a`。业主反馈发现页可用、补简介报告 `.ws` 已发 clearance 仍遭挑战。281 的 `_fetch_detail` 会遍历镜像，但 `_challenge_error` **只列收到挑战的最终主机**；这不证明 `.ws` 排第一、`.live` 没请求或其 Cookie 已失效。例如 `.live` 未找到、超时或解析失败再遇 `.ws` 挑战，旧提示均只列 `.ws`。基线还允许 `.live` 重定向到 `.ws`，两次尝试可能落在同一站。

已定位可修的请求头、跳转边界与诊断差异；**不能从现场提示确定 CF 的判定原因**。本工作树无 `data/presets.json`，未连接生产 NAS、真实库、凭据或站点。生产预设、实际加载版本、同步状态、出口与是否为缓存榜单均待维护者核对。没有证据表明生产一定旧版或 Cookie 一定过期。

## 链路对照（行号相对仓库）

| 项 | Go 发现页 | Python 详情与处理 |
|---|---|---|
| 分派及缓存 | `go/internal/discovery/ranking.go:222–320,994–1056` 的 `more_hot` 在生产用 `FetchMore`，支持 TTL、失败节流、已存快照、后续分页部分成功；`refresh` 跳过 TTL/节流。`sources.go:22–29,198–208` 只取 `.live/cn/` 下日周月热门。 | 详情是 `/cn/<slug>`，不读榜单缓存。`vendor/JavSP/config.yml:74`、`javsp/config.py:132` 已默认 `.live`，原先预设可把 `.ws` 提前。`vendor/JavSP/javsp/web/missavfix.py:38–45,105–139` 现在固定 HTTPS `.live` 首选，再尝试合法配置入口和 `.ws`，去重；不再让 `.ws` 配置改变首选。 |
| 请求头 | `go/internal/discovery/client.go:474–501` 不是通用 `BrowserHeaders`，是 Chrome 131、`text/html`、`en,ja;q=0.8`、`gzip, deflate`，无 Referer。 | 原为 `web/base.py:31,66` 的 Chrome 115、宽 Accept、中文优先、依赖环境的压缩列表。`missavfix.py:57–64` 仅本来源对齐四个头，保留中文路径。 |
| 跳转、预算与出口 | `client.go:72–170,474–545` 每链最多 4 次请求，手动跟随 `.live` 及子域；默认连接 4 秒、响应头 8 秒；`wire/app.go:179–183,278–283` 开环境代理。 | `missavfix.py:141–172` 从 5 次收紧至 4 次，限同一镜像及子域、HTTPS 标准端口、无用户信息；跨镜像只从独立入口重试，不续传 Location。连接/读取上限 4/8 秒，服从更短预设及 `network_budget.py:84–95` 总预算。保留 `base.py:49–70` 显式代理，否则 requests 使用环境；不强制直连。预设代理和环境代理可能不同。 |
| TLS | `discovery/cftls.go:32–88,164–229` 直连 `.live` 及子域使用 uTLS Firefox 预设、SNI、系统根验证、TLS 1.2+，ALPN 仅 HTTP/1.1，代理路径不装该钩子。 | requests 同为 HTTP/1.1，但 OpenSSL ClientHello 不同。`client.go:155–165` 记录历史场景是 Python 可读而 Go 标准 TLS 失败，不是 Python 必须用 uTLS。无当前同路径对照证明 TLS 是瓶颈；现有 Go 方法只返回正文，不提供详情所需逐跳快照、最终 URL 和完整状态，不加桥接、不改证书策略。 |
| CookieCloud | `wire/app.go:179–183` 虽装 provider，`discovery/challenge.go:85–122` 的登录 Cookie 选择用于通用 `FetchHTML`；`FetchMoreHTML` **不取 provider，也不带 Cookie**，`client_more_test.go:70–116` 明确断言。因此发现成功不能证明同步有效。 | `wire/app.go:949–957` 启用、同步及写快照成功才注入任务文件，`taskscan/copy_task.go:452` 传给文案子进程。`javsp/cookiecloud.py:90–140` 每跳按域及子域、条目域、路径、Secure、过期时间过滤；丢弃跟踪/挑战临时项，`JAVSP_CF_COOKIE_PASSTHROUGH` 默认开，关时不传 clearance 或 bm。保留此策略，不合并手工 Cookie、不额外发无 Cookie 探测。 |
| 分类及来源 | `discovery/challenge.go:148–175` 非成功响应按挑战头或 403 标记等分类，榜单 200 另交正文处理。 | `missavfix.py:141–172,379–395,405–493` 保留 Python 挑战头与 200/403/503 正文检测，带挑战头的跳转也不跟随，429 停止。按最终域区分关闭透传、未提供任务快照、无匹配有效项、已带仍挑战；另列其他入口固定失败类别，不记录路径或正文。`go/internal/crawlerconfig/resolution.go:60–83,164` 读版本不跨请求缓存；`copy.go:32–36` 别名映射未改。标题、简介、横版 cover、无剧照及文案合并不变。 |

## 离线测试

`tests/test_missav_crawler.py:211–225,322–416,460–485` 用中性 mock 固定与 Go 相同的头、镜像次序、同站跳转及 Cookie 作用域、代理和超时、重定向挑战、混合错误、快照缺失；保留人工及 FlareSolverr 禁用断言。改动前新约束测试失败，改后：

- `python -m pytest -q tests/test_missav*.py tests/test_movie_copy.py tests/test_copy_crawlers.py tests/test_cookiecloud_only.py --tb=no --disable-warnings`：98 passed，29 subtests passed。
- `go/` 下 Go 1.22.12，`GOPROXY=off GOTOOLCHAIN=local go test ./internal/discovery ./internal/artwork ./internal/crawlerconfig -run 'Test(FetchMoreHTML|MoreHTTP|.*MissAV|.*Missav|CF.*|.*CFTLS)' -count=1`：12 项通过，含本地传输、请求头、重定向、来源注册与文案别名。未改 Go。
- `git diff --check` 通过。与 281 一样，编辑器 Pyright 未解析测试第 17 行动态加入的 vendor 路径；设置 `PYTHONPATH=vendor/JavSP` 后 `find_spec` 逐项通过，导入行未改。未跑全仓、真实网络或生产任务。

## 维护者上线步骤（未执行）

1. 只读对照容器镜像摘要、内置与实际生效来源、同名自定义覆盖、停用/健康跳过状态及补简介来源顺序。Git LF 内容 SHA-256 前缀：281 `017995468450`，本版 `c862ddde00aa`。经正常流程构建并升级完整镜像，刷新面板复核生效版本；不要直接覆盖生产脚本。
2. 在授权面板只核对所选预设 `network.proxy_free.missav`、显式代理与服务/任务环境代理、出口是否一致；不展示代理地址或凭据。核对 CookieCloud 启用、最近同步是否成功、两域及实际子域的有效范围、透传开关和会话 UA/出口；如需更新，由用户在合法会话正常验证后重新同步，另开任务取得新快照。无需开启人工或 FlareSolverr。
3. 同一时段手动刷新发现榜单，确认抓取时间更新且无失败或旧快照提示；再分别测试资料来源、补简介。若仅详情失败，记录入口分类、最终挑战域及快照状态即可；区分路由/解析失败与站点对不同路径或会话的策略，不把缓存命中或 200 挑战页当成功。仍遭挑战则停止，未验证真实站点恢复。

仅本地提交，未 push、未部署、未读写生产。
