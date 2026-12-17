# 191 全 Go 化方案（评审稿）：爬虫 provider / 反爬 / 浏览器 Go 化

- 分支：`go-full`（活跃）；`go`（半 Go）**冻结**供业主验证；`main` 不动直到阶段 C 切换。
- 依据：`191-study-providers.md`(R1,525行) + `191-study-antibot.md`(R2,665行) + 本方案裁决。
- 性质：设计评审稿，**未执行实现**；业主审过再派 worker 分批落地。

## 0. 结论与边界（TL;DR）

1. **爬虫纯 Go（业主决策：去掉 L2 Python 桥接）**：L1 内置 20 站 Go 化 + Go 浏览器控制面 + Go HTTP 快路径；**不再支持自定义 .py 刮削器**（破坏性变更，文档化；未来可选 L3 声明式 recipe）；Sakura 已下线；NFO/组织/事务/翻译 = P4 另立项（先留 Python）。爬虫路径零 Python 子进程。浏览器 Python UC/noVNC 仅作过渡兜底（Go 浏览器验收后可去）。
2. **关键实测结论（R2）**：f101w/javlibrary 现为 Cloudflare **非交互挑战**，requests/cloudscraper/curl_cffi 三臂全 403 cf-mitigated → **TLS 指纹模拟替代不了浏览器**。故反爬 Go 化 = **自研 Go 浏览器控制面（rod/chromedp 可换 Driver）**，utls/tls-client/curl-go 仅作可选被动指纹实验（默认 off）。
3. **不自动解题/不打码/不跨站搬 cf_clearance/挑战页不进解析器/普通403/429/登录页不触发浏览器/noVNC 人工始终可用/单桌面互斥/日志不泄凭据**——沿用现有不变量。
4. **默认安全可回退**：`JAVSP_BROWSER_ENGINE=python` 默认、`JAVSP_ANTIBOT_HTTP=off` 默认、`JAVSP_PROVIDER_ENGINE=python|go|shadow` 灰度；FlareSolverr + `go_browser_bridge.py` + Python UC/noVNC 保留作回退；vendor/JavSP 不删。

## 1. 架构与包布局

```
go/internal/crawlkit/      # 通用抓取基础(无站点知识): client工厂(timeout/retry/重试黑名单/cookiejar/代理/mirror回退)
                           # challenge判定 / healthclass(错误→状态词表) / budget(轮预算) / download(Referer/上限/deadline/图片校验)
                           # html(goquery/euc-jp/urljoin) / cookies(CookieCloud文件+站点池) / fs(FlareSolverr/browser HTTP端口)
go/internal/provider/      # 契约: MovieInfo(struct+ToMap+显式动态键) / Provider/MovieParser/Searcher/URLProvider/CopySupport/Prober
                           # errors(Kind*+CrawlError) / registry(显式RegisterAll) / aggregate(info_summary等价) / resolve(薄封装crawlerconfig)
go/internal/crawler/       # 运行器(parallel_crawler等价): runner(每源goroutine/重试/发布快照/deadline/cid_with_dvdid/javlib门控)
                           # events(JAVSP_PROGRESS逐行parity) / health(复用sidecar.health)  [无 python_bridge：业主决策纯 Go]
go/internal/crawler/sites/ # 20站每站一文件+一夹具+一错误语义测试; register.go 显式RegisterAll
go/internal/browser/       # Go浏览器控制面: Manager(实现BrowserBackend)/PageWatch/page_problem/password probe/cookie CDP/reaper/noVNC回调/跨进程桌面租约
go/internal/antibot/       # 可选被动TLS指纹实验(默认off; 需Go升级前置, 独立决策)
```
- 注册用**显式 RegisterAll**（javinizer 风格），不用 init() 空导入；与 crawlerconfig 清单管理一致。
- MovieInfo：**struct + ToMap + 显式动态键**（covers/big_covers/field_sources/preview_pic_groups），aggregate 输出处转保序 map（pyjson）。
- 事件/健康/预算/deadline/PageWatch/cookie CDP/noVNC 语义**逐条对齐 Python**（R1 §2.3 / R2 §4.5-4.7）。

## 2. 20 站点分批（P0–P3；P4 另立项）

| 批 | 范围 | 验收 | 风险 |
|---|---|---|---|
| P0 契约骨架 | provider/crawlkit/crawler 骨架 + `javsp-go crawl-one` 只读调试 | 错误→health 表全绿；事件与 Python 录制流逐行等价；config 键覆盖；MovieInfo 81 golden 载入/回写 | 低 |
| P1 13 静态站 | jav321fix/airavfix/avsox/avwiki/dl_getchu/gyutto/arzon/arzon_iv/fc2fan/fc2ppvdb/javmenu/njav/mgstage | 每站 HTML 回放 fixture + golden 字段全等（euc-jp/POST/Referer/本地图片/age cookie/hardworking） | 低-中 |
| P2 3 cookie/API 站 | prestige(500=NotFound)/fanza(GraphQL+legacy+geo)/fc2(id.fc2.com/200提示页/评分/sample API) | 请求体/响应/排序/geo/age 判定对齐 | 中 |
| P3 4 CF/登录/人工站 + 浏览器 | jabusfix/javdbfix/javlibfix/javlib；BrowserPort 接 FlareSolverr+Python 人工；Go 浏览器控制面 spike→层→wire | 挑战判定/会话重建/多域+证书回退/登录页/人工 deferral gate；noVNC 夹具回归；NAS 实机+人工接管+CookieCloud 透传 | 高 |
| P4 另立项 | info_summary 落地/health_probe 切 Go/NFO 生成/组织事务/翻译/文案/L3 recipe | 字节级 NFO diff；事务 crash 恢复夹具；NAS 双栈对照一周 | 高 |

- **golden 重录**：vendor 81 个 unittest fixture 早于 2026-10 airav.io 迁移与 2026-12 JavBus 年龄 cookie 改造 → 先用现 Python 重录新基准，旧 fixture 仅作形状参考。
- 灰度：`JAVSP_PROVIDER_ENGINE=shadow`（Go+Python 双跑比差异不采用 Go）→ 无差异站点切 go；per-site 用 SOURCE_CHOICES/disabled_built_ins；shadow 诊断写 data/task-logs/。

## 3. 反爬 / 浏览器 Go 化（R2 路线）

- **浏览器控制面自研**：rod 默认候选（go1.21 可编译、依赖小）、chromedp 活跃备选；`Driver` 接口可切换；**不依赖 go-rod/stealth / Unrevealed**（en-US 脚本/维护风险）。
- 关键配置：`NoDefaultDevice` + 正确 userAgentMetadata + zh-CN locale；移植现有 STEALTH_JS；验收硬门槛=真实 f101w/javlibrary/javdb 对照通过率。
- 会话/排队/并发/cookie CDP/预算/deadline/PageWatch/noVNC/跨进程桌面租约 对齐现有语义（R2 §4.4-4.9）。
- **TLS 指纹实验可选**：utls/tls-client/curl-go 需 **Go 工具链升级**（独立前置决策，默认不升）；`JAVSP_ANTIBOT_HTTP=off` 默认旁路。
- 过渡共存：FlareSolverr + Python UC + go_browser_bridge.py 保留；开 Go 浏览器时默认不并行 FlareSolverr（共享 ScopeManager 预算/单桌面）。
- 回退：`JAVSP_BROWSER_ENGINE=python` 一键回退，noVNC/Xvfb/DB/前端零改动。

## 4. 兼容策略（纯 Go，业主决策去掉 L2）

- L1 内置 20 站 → Go sites；SOURCE_CHOICES built_in 指 Go；crawlerconfig 清单管理保留。
- **L2 去掉**：不再支持 `data/crawlers/*.py` 自定义刮削器与同名 custom 覆盖（**破坏性变更**，发布说明文档化；现有自定义用户需迁 Go 或等 L3）。Sakura 已下线。过渡期未迁移站走旧 Python 引擎开关（ProviderEngine=python），P3 完成后全 Go。
- L3 声明式 recipe（未来可选，YAML+goquery/XPath 子集）给用户「不改代码加站」，替代原自定义 .py 生态。
- 不在 Go 里 exec Python AST；不删 vendor/JavSP（回退用）。

## 5. 协调者裁决（R1 六个开放问题）

1. **L2 去掉**（业主决策纯 Go）：不支持自定义 .py；无 python_bridge；未来 L3 recipe 可选。
2. MovieInfo=**struct+ToMap+显式动态键**。
3. resolve_alias 别名表=engine init 时从 vendor data/actress_alias.json 经 deps 注入（只读共享），对齐 Python 注入源（实现时 grep 确认 Web 侧写入点）。
4. P4=**另立项**（NFO/组织/事务/翻译 Go 化），不阻塞 191；provider 只保证 MovieInfo 完整可序列化。
5. 新增依赖最小集：**goquery+cascadia**(BSD)、x/text/encoding(japanese, 已有 x/text)、retryablehttp(或自写30行)、goimagehash(可选)；浏览器 **rod**(MIT)；**utls/tls-client/curl-go 暂不引为核心**（需 Go 升级另决）；不引 Unrevealed/stealth 为核心。
6. 灰度开关=**env `JAVSP_PROVIDER_ENGINE=python|go|shadow`** + per-site SOURCE_CHOICES；shadow 诊断写 data/task-logs/；浏览器 `JAVSP_BROWSER_ENGINE`、antibot `JAVSP_ANTIBOT_HTTP` 独立 env。

## 6. parity 验证（四级+在线+NAS）

1 解析级字段全等（重录 golden + HTML 回放 httptest + 正常/404/403/429/空/结构变/登录/挑战/重定向/500 错误语义表 + MovieInfo 往返）；2 事件级 JAVSP_PROGRESS 逐行 diff + health 记录一致；3 端到端双栈对照（同 config+本地假站：任务记录/目录树/NFO 或 MovieInfo 字典/图片 SHA/field_sources）；4 在线冒烟 `javsp-go probe` 夜间全 20 站（非阻断，站点改版预警）；5 NAS 每批实机刮削+人工接管+CookieCloud 透传；CI 默认零外网（-tags live 才在线）。

## 7. 风险与回退（摘要 R1 R1-R10 / R2 §6）

脱离上游自维护（fix 站本就自研）→站点契约测试+夜间 probe+健康预警前置；反爬不可纯 Go→BrowserPort 外置+Python 兜底不删；站点细节回归→表驱动测试+逐行对照 Python SOP；许可（GPL 本仓库/metatube Apache/javinizer MIT）→参照设计不抄码、抄片段注明来源+NOTICE、新依赖优先 MIT/BSD/Apache；并发限流→全局+每站限流+共享去重+健康 skip；两套站点知识→internal/sitesources 统一先镜像后收敛；自定义生态→L2 全语义保留+crawlerconfig 不动+回归网；事件契约→events 常量集中+逐行 diff；性能不夸大→P1 后测单片耗时/内存/子进程数；回滚→ProviderEngine=python 一键+任务记 provider_engine+vendor 不删。浏览器：rod 低维护→Driver 可换 chromedp；UA/hints 误配→NoDefaultDevice+验收硬门槛；二阶指纹→同出口 A/B 区分出口问题 vs 实现缺陷；clearance 设备绑定→不回灌、会话内续页；单桌面→跨进程租约；僵尸/泄漏→Setpgid/Pdeathsig/subreaper+空闲60s关+48h 压测。

## 8. 实施拆单（审过后派 worker，go-full）

- W-P0 契约骨架+crawl-one；W-P1 13 静态站；W-P2 3 cookie/API；W-P3a 浏览器 spike(rod vs chromedp 真实对照)；W-P3b Go browser 层；W-P3c wire 接入+4 CF 站；P4 另立项。**无 python_bridge worker**（纯 Go）；可选 W-L3 recipe/自定义迁移工具另立。每批 parity+NAS+灰度 shadow→go。
- 前置独立决策：Go 工具链升级与否（默认不升；rod 不需升）；浏览器引擎默认（python 默认，验收后 go）。

## 9. 分支与冻结关系

go-full=全 Go 活跃；go=半 Go 冻结（业主晚上验证，B10 优化合入 go）；go-full 后续同步继承 go 的 B10/B11；main 不动直到阶段 C。B11 整体内存数字以含 B10 的 run 为准。