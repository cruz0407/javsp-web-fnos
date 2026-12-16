# A4 sidecar / discovery 交付报告（item 189 阶段 A）

范围：`go/internal/sidecar/` + `go/internal/discovery/`（仅本包代码与测试，未改 contracts/main/go.mod/他人目录）。

## 已实现（对照 plan §6/§7.4/§7.7/§10 与 inventory §5/§6/§7/§11/§18）

### sidecar（Python 子进程 / IPC / 回调 / 熔断 / CookieCloud / extension / AI / noVNC / settings）
- `env.go`：冻结 env 名单（PYTHONPATH=data/crawlers:vendor/JavSP:root:原值、JAVSP_WEB_DATA_DIR、_DISABLED_BUILT_INS、_CUSTOM_CRAWLERS_DIR、_SOURCE_CHOICES、JAVSP_BACKFILL、JAVSP_PROGRESS=1、_SKIP_SOURCES/_SKIP_REASONS/_SKIP_FILE、JAVSP_MANUAL_BROWSER_URL/_TOKEN、JAVSP_COOKIECLOUD_FILE、JAVSP_DIAGNOSTIC_LOG、FLARESOLVERR_URL、JAVSP_CF_COOKIE_PASSTHROUGH、JAVSP_FFMPEG_HWACCEL）；`InternalMediaPath` 排除 `.javsp-txn-*`/`.javsp-backup-*`。
- `ipc.go`：`python -m javsp -c <cfg>`（cwd=vendor/JavSP，stdout+stderr 合并，stdin 不接管）；`JAVSP_PROGRESS` 经 `contracts.ParseIPCLine`（含行内 marker 兼容）；`StreamLine`（`\r` 折叠取末段）；`DecodeOutput`（UTF-8 校验+替换）；`CleanLogLines`（tqdm/进度行清理、同 key 原位替换、连续去重）；日志环形 5000 行/显示 1500 行；0.5s 节流持久化回调；退出码语义 + `ProcessFailureReason` + `抓取器均未获取到影片信息` + `JavSP 执行失败（退出码: N）`；取消传播（Unix 进程组 SIGTERM → Kill；Windows Kill）。
- `interpreter.go`：Python 解释器探测（version/implementation/modules，候选 override/JAVSP_PYTHON/python3/python）；并发闸门（全局 4，clamp 1..32；per-batch `task_concurrency` 1..32）。
- `manual_browser.go`：per-task token scope（24h TTL、失败即失效、30..300 clamp、`deadline=now+2*(timeout+5)`、max_attempts=2、剩余预算校验、timeout=min(timeout, manual_timeout, remaining-1,300)、最多 32 job）；`/api/manual-browser/internal/fetch|result/{job_id}`（127.0.0.1 限制 + `X-Javsp-Browser-Token` + 禁止缓存 + URL/代理校验，代理账号密码错误不回显）；`BrowserBackend` 接口 + loopback HTTP bridge 客户端（浏览器会话留 Python）；FlareSolverr 地址/代理/预算 `2*(timeout+15)` 与 `manual_budget=base+2*(manual_timeout+5)`；`_PageWatch`/extend 常量冻结（150/6/4/120/240/120/30）。
- `health.go` / `health_probe.go`：source_health 状态机（两 JSON：`channel-health.json` + `channel-health-skip.json`，Go 单写者原子写）；中文 status 文本/严重度/分类规则（classify_reason/event_status/sanitize_reason）；两连失败熔断、60s 失败节流、cooldown 指数上限、half_open 重载回 open、inconclusive 中性、trial 复用 5s；`Env()` 产出 `JAVSP_WEB_SKIP_*`；诊断探活子进程（`javsp_web.health_probe` + `JAVSP_HEALTH` marker，预算耗尽/spawn/child_exit 均为 inconclusive）。
- `cookiecloud.go`：CryptoJS legacy 动态 IV（Salted__/md5 派生 AES-256-CBC）与 aes-128-cbc-fixed 与 AES-128-ECB+PKCS7 解密（手写严格 unpad + 容错 unpad），已用 Python pycryptodome 生成的固定夹具验证字节兼容；CookieCloud 拉取/错误契约（不泄漏密码/响应体）；cookie 归一化（domain dict/list/legacy 平铺、session/expiry）；快照文件 `data/task-cookiecloud/<id>.json`；同步状态机（identity 变更清空、失败 60s 重试、成功按 interval）。
- `extension.go`：`/owned`（批量判拥有、排序、no-store、503 媒体库不可用）、`/drafts`（BackfillMetadata 校验、cover 仅 `https://c0[12].javdb.com/...`、1024 上限、600s TTL、session cookie sha256 绑定、consume 一次性+常量时间比较）。
- `ai.go`：AISettings 默认值/校验中文消息；ai-settings.json 读写（public 隐藏 api_key、clear_api_key、obsolete translation_enabled 忽略）；redact；token 估算/fit_context；OpenAI-compatible + Anthropic 请求与 SSE 流式解析（content/reasoning/tool_calls 分片、length/max_tokens 错误、提前断开错误）、list_models 排序与错误映射；AI HTTP 面（settings/test/models）。
- `settings.go` + `yaml.go` + `config.go`：YAML 子集解析/输出（锚点/别名/merge `<<`、映射顺序保留、流式集合、块标量、坐标中文报错）；`MergeConfig`（深合并/覆盖 false/0/nil/list/列表、不改输入）；`MigrateTranslationEngines`；config_validation 中文消息表/字段标签/格式器（不泄漏提交值）；`_build_task_config` scanner 覆盖；config 读写（原子 + fsync + flock；GET/PUT 契约）；CookieCloud 设置存储（public 不含密码）。
- `novnc.go`：纯 stdlib RFC6455 WebSocket 服务端握手/帧编解码/分片/控制帧；`DesktopHub` 单 viewer + supersede + revoke；`ServeVNC` 授权（same-origin、admin+backend.BrowserActive 回调）、`ensure_desktop`（unix socket `vnc-start`）、双向转发 + 100ms 连续 revoke 监视；未引入 websocket 依赖。

### discovery
- `sources.go`：站点/周期/榜单 URL 常量、`NormalizeCode`/`NormalizeActorName`（NFKC 子集）、`VerifiedURLMatches`、`SafeURL`、`UtcTime`。
- `challenge.go`：`CHALLENGE_MARKERS`（前 256k）、`cf-mitigated: challenge`、cookie 配对（`cf_clearance`+`__cf_bm` 由 `JAVSP_CF_COOKIE_PASSTHROUGH` 控制、`__cfuvid`/`__cf_chl*` 总是丢弃）、`_cookiecloud_cookies` 域名匹配与中文缺失原因；`ResponseProblem` 精确中文错误+码（challenge/login/rate_limit/not_indexed/unavailable/forbidden）；FlareSolverr 页面挑战判定（429 非挑战、header 优先、title+marker）。
- `client.go`：net/http 等价客户端（trust_env/proxies 显式/SOCKS4/5 手写 dialer、4s 连接+8s 读头、禁止自动重定向、Referer/JavLibrary、2MiB 限制、content-type/empty 校验、offline 不冒充挑战）；MissAV 同站 4 跳重定向。
- `ranking.go`：`RankingCache` 复刻（store vs store_first_page、`import_verified`/`import_verified_board`、first_page 快照不覆盖完整榜、TTL/60s 失败节流/inflight 单飞/generations/not_before/paged partial 规则、60s 失败保留上次 items 与 error_code、verified first-page 无 fetch 直读）；`SupersedeVerifications`。
- `verification.go`：`_BROWSER_ERROR_CODES`/`_VERIFICATION_FAILURES` 映射；预算常量冻结（FlareSolverr 2*(timeout+15)、manual_budget、150/6/4/120/240/120/30、TTL300、continue 25、page 15）；`VerificationRegistry`（内存态、按 source/period 去重共享、催耐心自动会话、轮询、续页、first-page snapshot vs 完整榜、取消/失败终态、`Supersede`、`MaybeAutoVerify`/`AttachVerification`/`AutoVerificationPayload`）。
- `subscriptions.go`：`data/subscriptions.json` CRUD、6h due 检查、刷新结果合并/排序/ok|error|empty/`；` 错误连接、`PublicSubscriptionRow`。
- `parse.go`：JavDB/FC2/MissAV/JavLibrary 榜单页解析已升级为 `golang.org/x/net/html` 结构 DOM 解析（mirror lxml xpath 语义：`.//` 后代 / `./` 直接子节点 / class token 断言 / `normalize-space` / `string(@attr)` / 属性存在断言 / `text()`），可抗嵌套包装、属性乱序、单引号、注释与实体转义；保留 challenge/页码/结构错误契约。

## 测试
`go test ./...` 全绿（sidecar + discovery，含 fake python 子进程 IPC/取消/健康探活、Python 生成的 CookieCloud 密文夹具、AES-ECB/CBC、熔断状态机、internal fetch/result、extension 草稿、AI SSE/Anthropic/HTTP、config YAML 锚点/顺序/中文报错、noVNC WS 代理端到端+SOCKS5 代理端到端、榜单缓存 store/first_page/verified/supersede、订阅、挑战映射）。

## 需协调者补充（contracts / deps / wiring）
1. **deps 现状**：已使用 dev go.mod 中的 `golang.org/x/net v0.33.0`（discovery DOM 解析）与 `golang.org/x/text v0.21.0`（sidecar `DecodeOutput` gb18030→cp932→U+FFFD 回退）。因 x/net 要求，`go mod download` 把 go.mod 的 indirect `golang.org/x/sys` 由 v0.22.0 提升到 v0.28.0，并补齐 go.sum 的 x/net、yaml.v3、x/sys v0.28.0 条目（未改任何直接依赖）。`gopkg.in/yaml.v3` 仍可选用于替换 `yaml.go` 子集解析器；websocket/SOCKS5 保持 stdlib 实现。
2. **contracts 可新增（非必须，现有 const 已够用）**：`HeaderBrowserToken` 可移入 contracts；跨包共享的 sidecar/browser 常量（预算/头名）可按需提升；`contracts.ParseIPCLine` 当前在 `JAVSP_PROGRESS {json}` 前缀下工作，A4 已在调用侧兼容行内 marker，无需修改。
3. **wiring**：`ScopeManager.RegisterInternalRoutes`（manual-browser internal）、`ExtensionAPI.RegisterExtensionRoutes`、`AIHost.RegisterAIRoutes`、`ConfigHandlers`、`ControlHandler`、`DesktopHandler`、`HealthService`、`CookieCloudSync`、`RankingCache`/`VerificationRegistry`/`Subscriptions` 由 `main.go`/httpsrv 挂载与注入 deps（auth、library owned、media/目录、config Validate hook、Python browser bridge base URL、health active sources list）。Python 侧 browser session bridge 的 loopback HTTP 契约见 `HTTPBrowserBackend`（路径 `/internal/browser/*`）；本包假设浏览器会话仍由 Python 进程持有，Go 仅代理+授权+预算换算。

## 已知差异 / 后续
- discovery HTML 解析为分段正则（非 lxml DOM），对站点改版敏感；建议阶段 B 前换 `x/net/html` 做结构 DOM parity。
- cookiecloud 任务书写到 AES-ECB，而 Python 现实现为 CryptoJS 动态 IV + fixed IV；Go 同时实现 ECB/CBC 三种，拉取默认优先对齐 Python（fixed/legacy）。
- source_health active_sources 需要 coordinator 从预设/配置选择列表注入 `HealthOverview/HealthSnapshot` 的 sources 参数。
- Sakura ranking 插件源（已按决策下线）未实现；provider 接口已保留。
- MD5 用于 CookieCloud 协议密钥派生（Python 侧同款协议），不能替换为 SHA-256，否则与现有 CookieCloud 服务不兼容；安全扫描器对此报警为协议约束。