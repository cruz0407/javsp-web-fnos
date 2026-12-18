# 189 · P9 全量逐端点功能审计（半 Go 基线 origin/go）

- 基线：`origin/go @ b54a30d5`（merge 189-P6；含 P5-artwork / P7-imgbase / P8-discovery / B1–B11）。工作分支 `cruz0407/189-p9-audit2`。
- 审计人：pi + ali/qwen4-max（Orca worker，task_231e6d642896）。日期：2026-12-18。
- 性质：**只读审计 + 报告**。未改任何产品代码；交付仅本报告。
- 对照物：`javsp_web/*.py`（87 模块，33,484 行）+ `vendor/JavSP` 被 Web 调用面；Go 侧 `go/internal/*`（22 包，365 文件，139,724 行）。
- master list 对照：`docs/reports/189-half-go-issues.md`（在 `origin/go-full @ d5ee4562`，本基线树内不存在，审计时从该提交读取）。

## 0. 结论摘要

**路由注册层面「半 Go 已无 501 stub」属实，但「注册数=移植完成」仍不成立。** 231 条冻结端点全部挂载且回放无一条 501/X-JavSP-Stub；然而逐端点语义对照发现 **26 条 minimal（降级/半实现/决策性下线）**，以及一批 **byte/键序/头部/文案级 parity 缺陷**（其中 1 个真 bug 会使渠道探活全部失效）。

| 深度分类 | 数量 | 说明 |
|---|---|---|
| **full** | 205 | 语义对齐 Python（含两处文档化有意映射：runtime deployment=exe、搜图 pixel-hash-v2 升级） |
| **minimal** | 26 | 已注册但降级：seam 留 nil、分支未移植、决策性 410、运行时 bug |
| **stub** | 0 | 无 501/空实现（A5 阶段 59 条 stub 已全部被 B1–B4/P5–P8 覆盖） |
| **missing** | 0 | 冻结表与 Python 实测装饰器逐条一致（231=231，含 2 WS；{index:int} 归一化后零差集） |

回放统计（245 个具体请求 + 2 WS 握手 + 4 组补充探针，双服务器同夹具克隆、零外网）：
逐请求 verdict：match 167 / body-diff 59 / status-mismatch 15 / error 2 / skip 2；
**逐路由最差 verdict：match 156 / body-diff 56 / status-mismatch 15 / error 2 / skip 2**。
15 条 status-mismatch 中：**8 条为 Sakura 决策性 410**、2 条为 Python 侧行为（static 500、scrape-status KeyError）、
2 条为测试顺序级联（干净夹具复探后消失）、1 条为 harness 配置（-no-task-workers）、1 条为环境失败模式（verification 409 vs 202）、1 条为 native-picker seam。

**最重要的新发现（master list 未收录）**：
1. **G2 渠道探活子进程 PYTHONPATH 缺仓库根**（`wire/routes.go:152` RootDir=dirname(vendor)=`vendor/`）→ `python -m javsp_web.health_probe` 模块找不到 → **所有手动探活永远 inconclusive**。干净夹具复探（javdbfix）确证。
2. **G1 渠道健康快照缺 known_sources/include_inactive 语义**：Go 只列 active 12 源，Python 列全注册表 20 源（含 severity 排序、summary.total=全量）。
3. **D6 cover/edit urls.thumbnail 重复 v 参数**（`coveredit.go:352-364`）：`?v=X&thumbnail=true&v=X` vs Python `?thumbnail=true&v=X`。
4. **D9 /api/users 丢空值字段**（avatar_id/display_name/created_at 为空即省略；Python 恒返回键）。
5. **G5 订阅刷新 film+actor 双分支全断**（`wire/discovery.go:433-440` subscriptionCatalog 两个方法都返回错误）——wire REPORT §4.5#10 声称 film 刷新已实现，**与代码不符**。
6. **D13 外层 mux 路由全部无 GZip**（presets 23.4KB vs Python 7.7KB；ai/settings 3.9KB vs 1.4KB）。
7. **D3 presets form_text YAML 过度加引号**（URL 含 `:` 即引号；PyYAML 仅必要时引号）——超出 yamlutil.go 已文档化的「缩进差异」。

## 1. 方法与证据基

1. **Python 路由全量枚举**：import `javsp_web.server:app`，展开 FastAPI 0.165 `_IncludedRouter`（11 个 include_router），得 237 对象 = 231 API（229 HTTP + 2 WS）+ 4 FastAPI 内置 docs + 2 StaticFiles mount。与 `httpsrv/routes_table.go` 冻结 231 条逐条 diff：**零差集**（仅 `{index:int}`→`{index}` 拼写归一化）。鉴权级别取冻结表（与 Python Depends 逐族核对一致）。
2. **Go 路由全量枚举**：静态提取全部 `mux.Handle`/`register`/`RouteSpec` 表（22 包），231/231 命中实现位置（见 §3 表）；运行时回放确证 0×501、0×X-JavSP-Stub。
3. **真 1:1 回放**：复用 `scripts/shadow_compare.py` 的确定性夹具播种（FIX-001/FIX-002 影片树 + tasks.db/media_index/trimmedia.db/state.db 种子）与双服务器 harness；**同夹具数据目录两份隔离克隆**（go-data/py-data），媒体树共享只读（写端点用快照-恢复守卫）。Go 二进制本地构建（go1.22.12 windows/amd64，CGO_ENABLED=0）。**零外网**：HTTP(S)_PROXY/ALL_PROXY 指向 127.0.0.1:9 黑洞（连接即拒），所有联网端点在失败模式下对照。回放 245 请求覆盖全部 231 路由（读端点全量 + 可安全写端点 + 422/404 边界 + 2 WS 握手）；另跑 4 组补充探针（干净夹具 cover-save/derived-MAE/scrape-status/users、gzip、engine=go verification、登录限流）。
4. **代码级 crosswalk**：逐模块对照（§5），分支/常量/编码/排序/锁/原子写/超时/重试/降级逐项核对；每条实跑 diff 归因到代码分歧或缺失（§4）。
5. **平台层**：docker-entrypoint-go.sh vs docker-entrypoint.sh、Dockerfile.go vs Dockerfile、进程治理（tasks/process_{unix,windows}.go、browser/proc_{linux,other}.go）、env parity（sidecar/env.go BuildEnv）、TLS 双监听（httpsrv/listeners.go vs entry_tls.py）。
6. 证据文件：回放原始结果 `C:/tmp/p9audit/work/replay-results.json`、补充探针 `work2/probe-results.json`、`work3/probe3.json`、`work4/probe4.json`（本机临时目录，不入库；关键数字已摘录本报告）。

**回放判读规则**：status+归一化 body（时间戳/数据目录路径替换）+键序+ETag+头部逐项 diff。派生图按 visual 层（尺寸+MAE≤3.0，B5 阈值）；随机 id/时间戳/随机身份按噪声层；测试顺序级联用干净夹具复探仲裁。

## 2. 路由注册与鉴权核对

Python 实测 231 API（229 HTTP + 2 WS）与冻结表 231 逐条一致；鉴权分级 public/user/admin/op/internal/ws 与 Python Depends（current_user/require_admin/require_operator/loopback+token/WS 自鉴权）逐族核对一致。StaticFiles mount /assets、/google-browser 不在 231 内，单独对照（D19）。

## 3. 逐路由状态表（231 条）

深度：**full**=语义对齐；**minimal**=降级/半实现/决策下线（G 码见 §6）；stub/missing 均为 0。回放=该路由全部回放请求的最差 verdict（match/body-diff/status-mismatch/error/skip；WS 为握手状态对照）。标注 D 码见 §4。

| # | 方法 | 路径 | 鉴权 | Go 实现位置 | 深度 | 回放 | 标注 |
|---|---|---|---|---|---|---|---|
| 1 | GET | `/` | public | go/internal/httpsrv/server.go:397 | **full** | match | — |
| 2 | POST | `/api/ai/chat` | admin | go/internal/aichat/service.go:171 | **minimal** | match | G11 |
| 3 | GET | `/api/ai/conversations` | admin | go/internal/aichat/service.go:172 | **full** | match | — |
| 4 | DELETE | `/api/ai/conversations/{conversation_id}` | admin | go/internal/aichat/service.go:173 | **full** | match | — |
| 5 | GET | `/api/ai/conversations/{conversation_id}` | admin | go/internal/aichat/service.go:174 | **full** | match | — |
| 6 | PATCH | `/api/ai/conversations/{conversation_id}` | admin | go/internal/aichat/service.go:175 | **full** | match | — |
| 7 | POST | `/api/ai/conversations/{conversation_id}/actions/{action_id}` | admin | go/internal/aichat/service.go:176 | **full** | match | — |
| 8 | POST | `/api/ai/conversations/{conversation_id}/stop` | admin | go/internal/aichat/service.go:177 | **full** | match | — |
| 9 | POST | `/api/ai/models` | admin | go/internal/wire/routes.go:38 | **full** | match | D2 |
| 10 | GET | `/api/ai/settings` | admin | go/internal/wire/routes.go:35 | **full** | body-diff | D1,D2 |
| 11 | PUT | `/api/ai/settings` | admin | go/internal/wire/routes.go:36 | **full** | body-diff | D1,D2 |
| 12 | GET | `/api/ai/skills` | admin | go/internal/aichat/service.go:178 | **full** | match | — |
| 13 | PUT | `/api/ai/skills` | admin | go/internal/aichat/service.go:179 | **full** | body-diff | D1,D4 |
| 14 | POST | `/api/ai/skills/restore-defaults` | admin | go/internal/aichat/service.go:180 | **full** | match | — |
| 15 | DELETE | `/api/ai/skills/{name}` | admin | go/internal/aichat/service.go:181 | **full** | match | — |
| 16 | GET | `/api/ai/skills/{name}` | admin | go/internal/aichat/service.go:182 | **full** | match | — |
| 17 | POST | `/api/ai/test` | admin | go/internal/wire/routes.go:37 | **full** | match | D2 |
| 18 | POST | `/api/ai/test-search` | admin | go/internal/aichat/service.go:183 | **full** | match | — |
| 19 | POST | `/api/auth/login` | public | go/internal/httpsrv/server.go:388 | **full** | match | — |
| 20 | POST | `/api/auth/logout` | public | go/internal/httpsrv/server.go:389 | **full** | match | — |
| 21 | GET | `/api/auth/me` | user | go/internal/httpsrv/server.go:390 | **full** | match | — |
| 22 | GET | `/api/auto-scrape-schedules` | admin | go/internal/taskscan/routes.go:38 | **full** | match | — |
| 23 | POST | `/api/auto-scrape-schedules` | admin | go/internal/taskscan/routes.go:39 | **full** | body-diff | D17 |
| 24 | DELETE | `/api/auto-scrape-schedules/{schedule_id}` | admin | go/internal/taskscan/routes.go:41 | **full** | match | — |
| 25 | PUT | `/api/auto-scrape-schedules/{schedule_id}` | admin | go/internal/taskscan/routes.go:40 | **full** | match | — |
| 26 | POST | `/api/auto-scrape-schedules/{schedule_id}/run` | admin | go/internal/taskscan/routes.go:42 | **full** | match | — |
| 27 | DELETE | `/api/auto-scrape-schedules/{schedule_id}/runs/{run_id}` | admin | go/internal/taskscan/routes.go:43 | **full** | match | — |
| 28 | GET | `/api/avatars/{avatar_id}` | public | go/internal/httpsrv/server.go:395 | **full** | match | — |
| 29 | GET | `/api/channel-health` | user | go/internal/wire/routes.go:51 | **minimal** | body-diff | G1 |
| 30 | POST | `/api/channel-health/probe` | admin | go/internal/wire/routes.go:52 | **minimal** | body-diff | G1+G2 |
| 31 | POST | `/api/channel-health/reset` | admin | go/internal/wire/routes.go:53 | **minimal** | body-diff | G1+G3 |
| 32 | PUT | `/api/channel-health/settings` | admin | go/internal/wire/routes.go:54 | **minimal** | body-diff | G1 |
| 33 | POST | `/api/channel-health/{source}/probe` | admin | go/internal/wire/routes.go:55 | **minimal** | body-diff | G2 |
| 34 | POST | `/api/channel-health/{source}/reset` | admin | go/internal/wire/routes.go:56 | **minimal** | body-diff | G1 |
| 35 | GET | `/api/config` | admin | go/internal/httpsrv/server.go:409 | **full** | match | — |
| 36 | PUT | `/api/config` | admin | go/internal/httpsrv/server.go:410 | **full** | match | — |
| 37 | GET | `/api/cookiecloud` | admin | go/internal/wire/routes.go:59 | **full** | body-diff | D1 |
| 38 | PUT | `/api/cookiecloud` | admin | go/internal/wire/routes.go:60 | **full** | body-diff | D1 |
| 39 | POST | `/api/cookiecloud/sync` | admin | go/internal/wire/routes.go:61 | **full** | match | — |
| 40 | POST | `/api/cookiecloud/test` | admin | go/internal/wire/routes.go:62 | **full** | match | — |
| 41 | GET | `/api/copy-crawlers` | user | go/internal/crawlerconfig/routes.go:84 | **full** | match | — |
| 42 | GET | `/api/crawler-config` | user | go/internal/crawlerconfig/routes.go:81 | **full** | match | — |
| 43 | DELETE | `/api/crawler-config/built-in/{name}` | admin | go/internal/crawlerconfig/routes.go:89 | **full** | match | — |
| 44 | POST | `/api/crawler-config/built-in/{name}/restore` | admin | go/internal/crawlerconfig/routes.go:90 | **full** | match | — |
| 45 | PUT | `/api/crawler-config/custom` | admin | go/internal/crawlerconfig/routes.go:87 | **full** | match | — |
| 46 | DELETE | `/api/crawler-config/custom/{name}` | admin | go/internal/crawlerconfig/routes.go:88 | **full** | match | — |
| 47 | GET | `/api/crawler-config/names` | user | go/internal/crawlerconfig/routes.go:83 | **full** | match | — |
| 48 | POST | `/api/crawler-config/test` | admin | go/internal/crawlerconfig/routes.go:91 | **full** | match | — |
| 49 | GET | `/api/crawler-config/{name}` | admin | go/internal/crawlerconfig/routes.go:85 | **full** | match | — |
| 50 | PUT | `/api/crawler-config/{name}/version` | admin | go/internal/crawlerconfig/routes.go:86 | **full** | match | — |
| 51 | GET | `/api/crawlers` | user | go/internal/crawlerconfig/routes.go:82 | **full** | match | — |
| 52 | GET | `/api/discovery` | user | go/internal/httpsrv/server.go:416 | **full** | body-diff | D1,D10 |
| 53 | POST | `/api/discovery/javranking/refresh` | user | go/internal/javranking/routes.go:187; go/internal/verif/routes.go:158 | **full** | match | — |
| 54 | GET | `/api/discovery/javranking/schedule` | admin | go/internal/javranking/routes.go:185; go/internal/verif/routes.go:156 | **full** | match | — |
| 55 | PUT | `/api/discovery/javranking/schedule` | admin | go/internal/javranking/routes.go:186; go/internal/verif/routes.go:157 | **full** | match | — |
| 56 | GET | `/api/discovery/plugins` | admin | go/internal/javranking/routes.go:195; go/internal/javranking/routes.go:213 | **minimal** | status-mismatch | G12 |
| 57 | GET | `/api/discovery/rankings` | user | go/internal/httpsrv/server.go:418 | **full** | body-diff | D10 |
| 58 | GET | `/api/discovery/rankings/first-page` | user | go/internal/httpsrv/server.go:419 | **full** | match | — |
| 59 | POST | `/api/discovery/rankings/verification` | admin | go/internal/verif/routes.go:151 | **full** | status-mismatch | D21 |
| 60 | DELETE | `/api/discovery/rankings/verification/{verification_id}` | admin | go/internal/verif/routes.go:153 | **full** | match | — |
| 61 | GET | `/api/discovery/rankings/verification/{verification_id}` | admin | go/internal/verif/routes.go:152 | **full** | match | — |
| 62 | GET | `/api/discovery/sources` | user | go/internal/httpsrv/server.go:417 | **full** | body-diff | D1 |
| 63 | GET | `/api/download-auto-scrape-runs` | admin | go/internal/taskscan/routes.go:44 | **full** | match | — |
| 64 | GET | `/api/downloaders` | admin | go/internal/downloaders/handlers.go:97 | **full** | match | — |
| 65 | POST | `/api/downloaders` | admin | go/internal/downloaders/handlers.go:98 | **full** | match | — |
| 66 | POST | `/api/downloaders/test` | admin | go/internal/downloaders/handlers.go:99 | **full** | match | — |
| 67 | DELETE | `/api/downloaders/{downloader_id}` | admin | go/internal/downloaders/handlers.go:101 | **full** | match | — |
| 68 | PUT | `/api/downloaders/{downloader_id}` | admin | go/internal/downloaders/handlers.go:100 | **full** | match | — |
| 69 | POST | `/api/downloaders/{downloader_id}/test` | admin | go/internal/downloaders/handlers.go:102 | **full** | match | — |
| 70 | GET | `/api/downloads` | user | go/internal/downloaders/handlers.go:110 | **full** | match | — |
| 71 | POST | `/api/downloads/auto-scrape/path-check` | admin | go/internal/downloaders/handlers.go:113 | **full** | match | — |
| 72 | GET | `/api/downloads/settings` | admin | go/internal/downloaders/handlers.go:111 | **full** | match | — |
| 73 | PUT | `/api/downloads/settings` | admin | go/internal/downloaders/handlers.go:112 | **full** | match | — |
| 74 | DELETE | `/api/downloads/{downloader_id}/{torrent_hash}` | admin | go/internal/downloaders/handlers.go:114 | **full** | match | — |
| 75 | POST | `/api/extension/drafts` | user | go/internal/wire/routes.go:31 | **full** | body-diff | D2,D17 |
| 76 | POST | `/api/extension/drafts/{key}` | user | go/internal/wire/routes.go:32 | **full** | match | — |
| 77 | POST | `/api/extension/owned` | user | go/internal/wire/routes.go:30 | **full** | match | — |
| 78 | GET | `/api/ffmpeg/settings` | admin | go/internal/artwork/routes.go:127 | **full** | body-diff | D7 |
| 79 | PUT | `/api/ffmpeg/settings` | admin | go/internal/artwork/routes.go:128 | **full** | body-diff | D7 |
| 80 | POST | `/api/ffmpeg/verify` | admin | go/internal/artwork/routes.go:129 | **full** | match | D7 |
| 81 | GET | `/api/fnos-bridge/config` | user | go/internal/wire/routes.go:90 | **full** | match | — |
| 82 | PUT | `/api/fnos-bridge/config` | user | go/internal/wire/routes.go:91 | **full** | match | — |
| 83 | GET | `/api/fnos-bridge/database/delete-preview` | admin | go/internal/fnosdb/routes.go:108 | **full** | match | — |
| 84 | DELETE | `/api/fnos-bridge/database/record` | admin | go/internal/fnosdb/routes.go:107 | **full** | skip | — |
| 85 | GET | `/api/fnos-bridge/database/record` | admin | go/internal/fnosdb/routes.go:105 | **full** | match | — |
| 86 | PATCH | `/api/fnos-bridge/database/record` | admin | go/internal/fnosdb/routes.go:106 | **full** | skip | — |
| 87 | GET | `/api/fnos-bridge/database/rows` | admin | go/internal/fnosdb/routes.go:104 | **full** | match | — |
| 88 | GET | `/api/fnos-bridge/database/tables` | admin | go/internal/fnosdb/routes.go:103 | **full** | match | — |
| 89 | GET | `/api/fnos-bridge/history` | user | go/internal/wire/routes.go:95 | **full** | match | — |
| 90 | GET | `/api/fnos-bridge/logs` | user | go/internal/wire/routes.go:94 | **full** | body-diff | D12 |
| 91 | POST | `/api/fnos-bridge/poster/refresh` | op | go/internal/fnosdb/routes.go:110 | **full** | match | — |
| 92 | GET | `/api/fnos-bridge/poster/status` | user | go/internal/fnosdb/routes.go:109 | **full** | match | — |
| 93 | POST | `/api/fnos-bridge/run` | user | go/internal/wire/routes.go:93 | **full** | match | — |
| 94 | GET | `/api/fnos-bridge/status` | user | go/internal/wire/routes.go:92 | **full** | body-diff | D12 |
| 95 | GET | `/api/image-search/images/{image_id}` | user | go/internal/httpsrv/server.go:422 | **full** | match | D15 |
| 96 | POST | `/api/image-search/pause` | admin | go/internal/imagesearch/routes.go:45 | **full** | body-diff | D15 |
| 97 | POST | `/api/image-search/query` | user | go/internal/httpsrv/server.go:421 | **full** | match | D15 |
| 98 | POST | `/api/image-search/rebuild` | admin | go/internal/imagesearch/routes.go:44 | **full** | body-diff | D15 |
| 99 | GET | `/api/image-search/status` | user | go/internal/httpsrv/server.go:420 | **full** | body-diff | D15 |
| 100 | POST | `/api/library/collection/recompute` | op | go/internal/httpsrv/server.go:415 | **full** | match | — |
| 101 | GET | `/api/library/collection/rules` | user | go/internal/httpsrv/server.go:413 | **full** | match | — |
| 102 | PUT | `/api/library/collection/rules` | admin | go/internal/httpsrv/server.go:414 | **full** | match | — |
| 103 | POST | `/api/library/delete` | user | go/internal/artwork/routes.go:131 | **full** | match | — |
| 104 | POST | `/api/library/repair` | user | go/internal/artwork/routes.go:132 | **full** | match | — |
| 105 | GET | `/api/manual-browser` | admin | go/internal/wire/routes.go:44 | **full** | body-diff | D1,D2 |
| 106 | POST | `/api/manual-browser/internal/fetch` | internal | go/internal/wire/routes.go:42 | **full** | match | D2 |
| 107 | GET | `/api/manual-browser/internal/result/{job_id}` | internal | go/internal/wire/routes.go:43 | **full** | match | D2 |
| 108 | DELETE | `/api/manual-browser/{session_id}` | admin | go/internal/wire/routes.go:45 | **full** | match | — |
| 109 | WEBSOCKET | `/api/manual-browser/{session_id}/desktop` | ws | go/internal/wire/routes.go:48 | **full** | py 403 / go 403 | — |
| 110 | POST | `/api/manual-browser/{session_id}/extend` | admin | go/internal/wire/routes.go:46 | **full** | body-diff | D2,D11 |
| 111 | POST | `/api/manual-browser/{session_id}/refresh` | admin | go/internal/wire/routes.go:47 | **full** | body-diff | D2,D11 |
| 112 | GET | `/api/media-servers` | admin | go/internal/mediaservers/handlers.go:31 | **full** | match | — |
| 113 | POST | `/api/media-servers` | admin | go/internal/mediaservers/handlers.go:32 | **full** | match | — |
| 114 | POST | `/api/media-servers/libraries` | admin | go/internal/mediaservers/handlers.go:33 | **full** | match | — |
| 115 | DELETE | `/api/media-servers/{server_id}` | admin | go/internal/mediaservers/handlers.go:35 | **full** | match | — |
| 116 | PUT | `/api/media-servers/{server_id}` | admin | go/internal/mediaservers/handlers.go:34 | **full** | match | — |
| 117 | POST | `/api/media-servers/{server_id}/sync` | admin | go/internal/mediaservers/handlers.go:36 | **full** | match | — |
| 118 | GET | `/api/path-history` | user | go/internal/pathbrowse/routes.go:87 | **full** | match | — |
| 119 | PUT | `/api/path-history` | user | go/internal/pathbrowse/routes.go:88 | **full** | match | — |
| 120 | GET | `/api/path-mappings` | admin | go/internal/pathbrowse/routes.go:89 | **full** | match | — |
| 121 | PUT | `/api/path-mappings` | admin | go/internal/pathbrowse/routes.go:90 | **full** | match | — |
| 122 | GET | `/api/path/browse` | user | go/internal/pathbrowse/routes.go:83 | **full** | match | — |
| 123 | GET | `/api/path/options` | user | go/internal/pathbrowse/routes.go:84 | **full** | match | — |
| 124 | POST | `/api/path/select` | user | go/internal/pathbrowse/routes.go:85 | **minimal** | error | G9 |
| 125 | POST | `/api/path/select-multi` | user | go/internal/pathbrowse/routes.go:86 | **minimal** | status-mismatch | G9 |
| 126 | GET | `/api/presets` | user | go/internal/presets/routes.go:78 | **full** | body-diff | D3 |
| 127 | POST | `/api/presets` | admin | go/internal/presets/routes.go:79; go/internal/httpsrv/server.go:412 | **full** | body-diff | D3 |
| 128 | POST | `/api/presets/convert` | user | go/internal/httpsrv/server.go:411 | **full** | match | D3 |
| 129 | POST | `/api/presets/network/flaresolverr-test` | admin | go/internal/presets/routes.go:83 | **full** | match | — |
| 130 | POST | `/api/presets/network/proxy-test` | admin | go/internal/presets/routes.go:82 | **full** | match | — |
| 131 | DELETE | `/api/presets/{preset_id}` | admin | go/internal/presets/routes.go:81 | **full** | match | — |
| 132 | PUT | `/api/presets/{preset_id}` | admin | go/internal/presets/routes.go:80 | **full** | match | D3 |
| 133 | GET | `/api/profile` | user | go/internal/profile/profile.go:116 | **full** | match | — |
| 134 | PUT | `/api/profile` | user | go/internal/profile/profile.go:117 | **full** | match | — |
| 135 | DELETE | `/api/profile/community` | user | go/internal/profile/profile.go:118 | **full** | body-diff | D23 |
| 136 | PUT | `/api/profile/community` | user | go/internal/profile/profile.go:119 | **full** | match | — |
| 137 | GET | `/api/public-info` | public | go/internal/httpsrv/server.go:386 | **full** | match | — |
| 138 | GET | `/api/qbittorrent/settings` | admin | go/internal/downloaders/handlers.go:105 | **full** | match | — |
| 139 | PUT | `/api/qbittorrent/settings` | admin | go/internal/downloaders/handlers.go:106 | **full** | match | — |
| 140 | POST | `/api/qbittorrent/test` | admin | go/internal/downloaders/handlers.go:107 | **full** | match | — |
| 141 | GET | `/api/runtime` | user | go/internal/httpsrv/server.go:387 | **full** | body-diff | D14 |
| 142 | GET | `/api/sakura/market` | user | go/internal/verif/routes.go:161 | **minimal** | status-mismatch | G12 |
| 143 | POST | `/api/sakura/market/install/preflight` | user | go/internal/verif/routes.go:162 | **minimal** | status-mismatch | G12 |
| 144 | GET | `/api/sakura/plugins` | admin | go/internal/verif/routes.go:163 | **minimal** | status-mismatch | G12 |
| 145 | POST | `/api/sakura/plugins/install/confirm` | user | go/internal/verif/routes.go:164 | **minimal** | status-mismatch | G12 |
| 146 | POST | `/api/sakura/plugins/install/preflight` | user | go/internal/verif/routes.go:165 | **minimal** | status-mismatch | G12 |
| 147 | GET | `/api/sakura/plugins/{plugin_id}` | admin | go/internal/verif/routes.go:166 | **minimal** | status-mismatch | G12 |
| 148 | PUT | `/api/sakura/plugins/{plugin_id}` | admin | go/internal/verif/routes.go:167 | **minimal** | status-mismatch | G12 |
| 149 | POST | `/api/scrape-status` | user | go/internal/taskscan/routes.go:36 | **full** | status-mismatch | D1 |
| 150 | GET | `/api/subscriptions` | user | go/internal/wire/routes.go:65 | **full** | match | — |
| 151 | POST | `/api/subscriptions` | user | go/internal/wire/routes.go:66 | **minimal** | match | G5(actor分支) |
| 152 | GET | `/api/subscriptions/actors` | user | go/internal/wire/routes.go:68 | **minimal** | error | G5 |
| 153 | POST | `/api/subscriptions/refresh` | user | go/internal/wire/routes.go:67 | **minimal** | match | G5 |
| 154 | DELETE | `/api/subscriptions/{subscription_id}` | user | go/internal/wire/routes.go:71 | **full** | match | — |
| 155 | GET | `/api/subscriptions/{subscription_id}` | user | go/internal/wire/routes.go:69 | **full** | match | — |
| 156 | PATCH | `/api/subscriptions/{subscription_id}` | user | go/internal/wire/routes.go:70 | **full** | match | — |
| 157 | GET | `/api/tasks` | user | go/internal/httpsrv/server.go:404 | **full** | match | — |
| 158 | POST | `/api/tasks` | user | go/internal/taskscan/routes.go:33 | **full** | body-diff | D1,D17 |
| 159 | POST | `/api/tasks/clear-batch` | op | go/internal/wire/routes.go:78 | **full** | body-diff | D1,D4 |
| 160 | POST | `/api/tasks/completed/clear` | user | go/internal/wire/routes.go:76 | **full** | match | — |
| 161 | POST | `/api/tasks/failed/clear` | user | go/internal/wire/routes.go:77 | **full** | body-diff | — |
| 162 | GET | `/api/tasks/overview-groups` | user | go/internal/httpsrv/server.go:405 | **full** | match | — |
| 163 | POST | `/api/tasks/plan` | user | go/internal/taskscan/routes.go:34 | **full** | body-diff | D1,D5,D17 |
| 164 | POST | `/api/tasks/retry-batch` | op | go/internal/taskscan/routes.go:35 | **full** | body-diff | D1,D4 |
| 165 | GET | `/api/tasks/selection` | user | go/internal/httpsrv/server.go:406 | **full** | match | — |
| 166 | DELETE | `/api/tasks/{task_id}` | user | go/internal/wire/routes.go:75 | **full** | match | — |
| 167 | GET | `/api/tasks/{task_id}` | user | go/internal/httpsrv/server.go:407 | **full** | match | — |
| 168 | DELETE | `/api/tasks/{task_id}/artwork/{kind}/{index}` | user | go/internal/artwork/routes.go:108 | **full** | match | — |
| 169 | PUT | `/api/tasks/{task_id}/artwork/{kind}/{index}` | user | go/internal/artwork/routes.go:107 | **full** | match | — |
| 170 | GET | `/api/tasks/{task_id}/backdrop` | user | go/internal/artwork/routes.go:75 | **full** | body-diff | D18 |
| 171 | POST | `/api/tasks/{task_id}/cancel` | user | go/internal/wire/routes.go:74 | **full** | status-mismatch | — |
| 172 | GET | `/api/tasks/{task_id}/children` | user | go/internal/httpsrv/server.go:408 | **full** | match | — |
| 173 | PUT | `/api/tasks/{task_id}/collection` | op | go/internal/artwork/routes.go:120 | **full** | match | — |
| 174 | POST | `/api/tasks/{task_id}/collection/recompute` | op | go/internal/artwork/routes.go:121 | **full** | match | — |
| 175 | PUT | `/api/tasks/{task_id}/copy` | user | go/internal/artwork/routes.go:112 | **minimal** | match | G10(media-*分支) |
| 176 | POST | `/api/tasks/{task_id}/copy/fetch` | user | go/internal/artwork/routes.go:113 | **minimal** | body-diff | G7 |
| 177 | WEBSOCKET | `/api/tasks/{task_id}/cover/browser` | ws | go/internal/artwork/routes.go:105 | **minimal** | py 403 / go 503 | G6 |
| 178 | GET | `/api/tasks/{task_id}/cover/candidates` | user | go/internal/artwork/routes.go:97 | **full** | match | — |
| 179 | GET | `/api/tasks/{task_id}/cover/candidates/{candidate_id}/thumbnail` | user | go/internal/artwork/routes.go:99 | **full** | match | — |
| 180 | GET | `/api/tasks/{task_id}/cover/edit` | op | go/internal/artwork/routes.go:77 | **full** | body-diff | D6 |
| 181 | POST | `/api/tasks/{task_id}/cover/edit/crop` | op | go/internal/artwork/routes.go:81 | **full** | body-diff | D1,D18 |
| 182 | GET | `/api/tasks/{task_id}/cover/edit/fanart` | op | go/internal/artwork/routes.go:86 | **full** | body-diff | — |
| 183 | GET | `/api/tasks/{task_id}/cover/edit/fanart/candidates` | op | go/internal/artwork/routes.go:87 | **full** | match | — |
| 184 | POST | `/api/tasks/{task_id}/cover/edit/fanart/crop` | op | go/internal/artwork/routes.go:91 | **full** | body-diff | D1,D18 |
| 185 | POST | `/api/tasks/{task_id}/cover/edit/fanart/deselect` | op | go/internal/artwork/routes.go:93 | **full** | body-diff | — |
| 186 | GET | `/api/tasks/{task_id}/cover/edit/fanart/original` | op | go/internal/artwork/routes.go:88 | **full** | match | — |
| 187 | POST | `/api/tasks/{task_id}/cover/edit/fanart/restore` | op | go/internal/artwork/routes.go:95 | **full** | match | — |
| 188 | POST | `/api/tasks/{task_id}/cover/edit/fanart/rotate` | op | go/internal/artwork/routes.go:90 | **full** | body-diff | D18 |
| 189 | POST | `/api/tasks/{task_id}/cover/edit/fanart/save` | op | go/internal/artwork/routes.go:94 | **full** | body-diff | D18 |
| 190 | POST | `/api/tasks/{task_id}/cover/edit/fanart/select` | op | go/internal/artwork/routes.go:92 | **full** | match | — |
| 191 | GET | `/api/tasks/{task_id}/cover/edit/fanart/selected` | op | go/internal/artwork/routes.go:89 | **full** | match | — |
| 192 | GET | `/api/tasks/{task_id}/cover/edit/original` | op | go/internal/artwork/routes.go:78 | **full** | match | — |
| 193 | GET | `/api/tasks/{task_id}/cover/edit/prepared` | op | go/internal/artwork/routes.go:79 | **full** | body-diff | D18 |
| 194 | POST | `/api/tasks/{task_id}/cover/edit/reset` | op | go/internal/artwork/routes.go:82 | **full** | body-diff | D18 |
| 195 | POST | `/api/tasks/{task_id}/cover/edit/restore` | op | go/internal/artwork/routes.go:84 | **full** | match | — |
| 196 | POST | `/api/tasks/{task_id}/cover/edit/rotate` | op | go/internal/artwork/routes.go:80 | **full** | body-diff | D18 |
| 197 | POST | `/api/tasks/{task_id}/cover/edit/save` | op | go/internal/artwork/routes.go:83 | **full** | body-diff | D6,D18 |
| 198 | GET | `/api/tasks/{task_id}/cover/google-candidates` | user | go/internal/artwork/routes.go:98 | **full** | match | — |
| 199 | POST | `/api/tasks/{task_id}/cover/google-search` | user | go/internal/artwork/routes.go:101 | **minimal** | status-mismatch | G8 |
| 200 | POST | `/api/tasks/{task_id}/cover/google-select` | user | go/internal/artwork/routes.go:103 | **full** | match | — |
| 201 | POST | `/api/tasks/{task_id}/cover/search` | user | go/internal/artwork/routes.go:100 | **minimal** | match | G8 |
| 202 | POST | `/api/tasks/{task_id}/cover/select` | user | go/internal/artwork/routes.go:102 | **full** | match | — |
| 203 | POST | `/api/tasks/{task_id}/cover/upload` | user | go/internal/artwork/routes.go:104 | **full** | status-mismatch | — |
| 204 | GET | `/api/tasks/{task_id}/cover/{index:int}` | user | go/internal/artwork/routes.go:73 | **full** | body-diff | D18 |
| 205 | GET | `/api/tasks/{task_id}/fanart/{index:int}` | user | go/internal/artwork/routes.go:74 | **full** | body-diff | D18 |
| 206 | POST | `/api/tasks/{task_id}/images/retry` | user | go/internal/artwork/routes.go:110 | **full** | match | — |
| 207 | PATCH | `/api/tasks/{task_id}/metadata` | user | go/internal/artwork/routes.go:111 | **minimal** | body-diff | G10(media-*分支),D1 |
| 208 | GET | `/api/tasks/{task_id}/playback` | user | go/internal/artwork/routes.go:123 | **full** | match | — |
| 209 | POST | `/api/tasks/{task_id}/playback/seek` | user | go/internal/artwork/routes.go:125 | **full** | match | — |
| 210 | GET | `/api/tasks/{task_id}/playback/sessions` | user | go/internal/artwork/routes.go:124 | **full** | match | — |
| 211 | GET | `/api/tasks/{task_id}/preview` | user | go/internal/artwork/routes.go:114 | **full** | match | — |
| 212 | POST | `/api/tasks/{task_id}/preview` | user | go/internal/artwork/routes.go:115 | **full** | match | — |
| 213 | GET | `/api/tasks/{task_id}/preview/status` | user | go/internal/artwork/routes.go:116 | **full** | match | — |
| 214 | POST | `/api/tasks/{task_id}/restore` | user | go/internal/artwork/routes.go:117 | **full** | match | — |
| 215 | POST | `/api/tasks/{task_id}/stills/generate` | user | go/internal/artwork/routes.go:118 | **full** | match | — |
| 216 | GET | `/api/update` | user | go/internal/taskscan/routes.go:46 | **full** | match | — |
| 217 | POST | `/api/update/apply` | admin | go/internal/taskscan/routes.go:48 | **full** | body-diff | — |
| 218 | POST | `/api/update/check` | admin | go/internal/taskscan/routes.go:47 | **full** | body-diff | D17 |
| 219 | PUT | `/api/update/settings` | admin | go/internal/taskscan/routes.go:49 | **full** | match | — |
| 220 | GET | `/api/users` | admin | go/internal/httpsrv/server.go:391 | **full** | body-diff | D1,D9 |
| 221 | POST | `/api/users` | admin | go/internal/httpsrv/server.go:392 | **full** | match | — |
| 222 | DELETE | `/api/users/{username}` | admin | go/internal/httpsrv/server.go:394 | **full** | match | — |
| 223 | PUT | `/api/users/{username}` | admin | go/internal/httpsrv/server.go:393 | **full** | match | — |
| 224 | GET | `/classic` | public | go/internal/httpsrv/server.go:400 | **full** | match | — |
| 225 | GET | `/favicon.ico` | public | go/internal/httpsrv/server.go:401 | **full** | body-diff | D8 |
| 226 | GET | `/fnos-bridge` | public | go/internal/httpsrv/server.go:402 | **full** | match | — |
| 227 | GET | `/health` | public | go/internal/httpsrv/server.go:385 | **full** | match | — |
| 228 | GET | `/index.html` | public | go/internal/httpsrv/server.go:399 | **full** | match | — |
| 229 | GET | `/login` | public | go/internal/httpsrv/server.go:396 | **full** | body-diff | D16 |
| 230 | GET | `/next` | public | go/internal/httpsrv/server.go:398 | **full** | match | — |
| 231 | GET | `/{path:path}` | public | go/internal/httpsrv/server.go:403 | **full** | match | — |

## 4. 1:1 回放 diff 归因表（每条差异 → 代码分歧/缺失/噪声）

### 4.1 实现缺口（minimal 深度，G 码见 §6）

| 路由 | 回放现象 | 归因（代码证据） |
|---|---|---|
| GET /api/subscriptions/actors | py 502(ProxyError，联网失败) vs go 502「演员搜索需要 JavDB 在线目录（WebCatalog 尚未移植到 Go 版本）」 | G5：`wire/discovery.go:433` subscriptionCatalog.Actor 恒错误；Python `discovery_api.py:30` catalog=WebCatalog() 实现在线目录 |
| POST /api/subscriptions（actor） | go 恒 502（干净夹具同） | G5：`wire/routes.go` subscriptionCreateHandler actor 分支显式 502；Python `discovery_api.py:1067` catalog.actor 解析演员名 |
| POST /api/subscriptions/refresh | 202 排队一致，但 go 所有刷新结果 last_error | G5：`wire/discovery.go:437` Film 同样恒错误（**film 分支也断**，wire REPORT §4.5#10 描述失实） |
| WS /api/tasks/{id}/cover/browser | py 403（无活跃浏览器会话）vs go 503「封面搜索浏览器代理未配置」 | G6：`artwork/routes.go:105` handleCoverBrowser，`wire/app.go` Artwork.Deps.CoverBrowser=nil（wire REPORT §4.2#4 已文档化） |
| POST /api/tasks/{id}/copy/fetch | py 502「无法连接 DMM/FANZA…」(联网失败) vs go 502「未配置文案抓取服务（DMM/FANZA 需要爬虫侧）」 | G7：`artwork/copy.go:172` Copy seam=nil 恒 502；Python movie_copy 走 vendor 爬虫侧 |
| POST /api/tasks/{id}/cover/search、/cover/google-search | 202 一致；go 后台搜索恒 failed | G8：Search seam=nil（wire REPORT §4.5#23），候选永远为空 → select/thumbnail 实际不可用 |
| POST /api/path/select、/select-multi | py 打开 tkinter 对话框（harness 超时）/409 vs go 500「当前 Go 服务未提供系统文件选择窗口」 | G9：`pathbrowse` NativePicker=nil（wire REPORT §4.2#1）；容器内双方均 400 一致 |
| PATCH /api/tasks/{id}/metadata、PUT /api/tasks/{id}/copy（media-*） | 未配置媒体服务器时本地分支一致；media-* go 恒 400「未配置媒体服务器」 | G10：Emby/Jellyfin 元数据写回未移植（wire REPORT §4.2#5）；`artwork/routes.go` handleMetadataPatch/handleCopySave media- 分支 |
| POST /api/ai/chat | AI 关闭时 400 一致；开启后工具动作为只读降级 | G11：aichat.Deps.Tools=nil（wire REPORT §4.2#7）；Python ai_tools 真实执行 StartTask/UpdateMetadata/TestCrawler/Lookup |
| channel-health 6 条 | sources 12 vs 20、summary.total=active、severity 排序缺失、reset 不复位 settings、probe 子进程模块找不到 | G1/G2/G3：`sidecar/health.go:915` HealthSnapshot(sources) 无 known_sources/include_inactive；`wire/routes.go:152` RootDir=filepathDir(VendorDir)=vendor/（**应为仓库根**，Python source_health._default_runner root=模块父父目录）；`wire/routes.go:211` resetChannelsHandler 只逐源 ResetSource，Python reset_all 重建 state→settings 回默认 |
| sakura 7 条 + GET /api/discovery/plugins | py 200/404/422/502（功能仍在）vs go 410「Sakura 插件功能已下线」+X-JavSP-Retired | G12：B2 决策性下线（verif/sakura.go:16、javranking/routes.go:234）；**Python 侧未下线**，前端插件页在 Go 预览全 410。决策出处 189-go-rewrite-plan §7.4（该计划文档不在本树） |

### 4.2 语义分歧（full 深度上的真缺陷/决策差异）

| # | 路由 | 分歧 | 代码证据 |
|---|---|---|---|
| D6 | GET /api/tasks/{id}/cover/edit、POST …/cover/edit/save | urls.thumbnail=`?v=X&thumbnail=true&v=X`（重复 v、顺序错）vs Python `?thumbnail=true&v=X` | `artwork/coveredit.go:352-364` editURLs 先拼 suffix 再追加 thumbnail；Python `cover_edit.py:_urls` 先 thumbnail 后 v |
| D9 | GET /api/users | go 省略空 avatar_id/display_name/created_at；Python 恒返回键（含 ""） | `httpsrv/auth.go:1117-1128` 条件 Set；Python `storage.py:173 list_users` 键过滤但保留存在键 |
| D11 | POST /api/manual-browser/{id}/extend、/refresh（backend=nil） | go 404「验证会话已结束」vs py 404「验证会话已结束或不可操作」 | `sidecar/manual_browser.go:675` nil-backend 早退文案；Python `manual_browser_api.py:65/73`。engine=go 且有会话时文案一致（:701） |
| D21 | POST /api/discovery/rankings/verification | 无 Chromium 主机：py 202+failed 会话（可查可取消）vs go 409「人工验证浏览器无法启动」（无会话记录） | `verif/registry.go` startVerificationHandler 启动失败即 409；Python 先建会话后异步失败。P8 CI（go engine+Chromium）javdb 3/3 已验证成功路径；**失败模式形状分歧仍在** |
| D19 | GET /google-browser/`<不存在>` | py 500 Internal Server Error vs go 404 | Python StaticFiles(check_dir=False) 目录缺失抛异常（Python 侧健壮性 bug）；Go 404 更正确。归因：Python 缺陷，非 Go 缺口 |
| D20 | POST /api/scrape-status（扫描/rebuild 后状态） | py 400「检查失败：'mtime_ns'」vs go 200 正常 | Python incremental.Inspector 读 files 缓存行 KeyError（Python 侧健壮性待查）；干净夹具双方 200 且 item 值全等（仅键序差）。归因：Python 缺陷嫌疑 + Go 键序 D1 |
| D10 | GET /api/discovery、/rankings（黑洞失败模式） | 错误分类文案 ProxyError vs ConnectionError | Python requests 异常类名 vs Go 网络栈分类；语义同为「无法读取 javdb.com」，分类名不同 |
| D12 | GET /api/fnos-bridge/status、/logs | go 缺启动日志行「飞牛同步器…」；running 语义=schedulerStarted | `fnos/manager.go` BridgeManager 无 Start/线程（Python manager.start() 在 import 时启动）；`wire/routes.go:844` fnosStatusHandler running=a.schedulerStarted（生产带 scheduler 时一致；-no-scheduler harness 下 False） |
| D7 | GET/PUT /api/ffmpeg/settings、POST /verify | platform=windows vs win32；ffmpeg 路径大小写差异 | `artwork/ffmpeg.go:142` Platform=runtime.GOOS；Python `ffmpeg_hwaccel.py:486` sys.platform。**仅 Windows 预览差异**；Linux 生产双方均 linux |
| D8 | GET /favicon.ico | content-type image/vnd.microsoft.icon vs image/x-icon | Go mime 类型库默认；Python FileResponse 猜测 image/x-icon |
| D23 | DELETE /api/profile/community | 双方均随机再生身份（display_name 后缀/comment_token 不同） | 噪声：Python secrets 随机；Go 同语义随机。非缺陷 |

### 4.3 编码/键序/头部 parity（byte 层门禁会挂）

| # | 影响路由（回放实测） | 分歧 | 代码证据 |
|---|---|---|---|
| D1 | POST /api/tasks、/api/tasks/plan、/api/tasks/clear-batch、/api/tasks/retry-batch、PATCH metadata、POST scrape-status、GET/PUT ai/settings、GET/PUT cookiecloud、GET discovery、GET discovery/sources、GET manual-browser、GET users、cover/edit/crop、fanart/crop、PUT ai/skills、channel-health 全族 | Go map 载荷键序=字母序 vs Python dict 插入序 | pyjson 契约（contracts/pyjson）已保序，但这些 handler 直接交 map[string]any → encoding/json sorted。wire REPORT §4.5#2 已文档化 A4 族；**taskscan/artwork/httpsrv-users 族未文档化**（本审计新增量化） |
| D2 | GET/PUT ai/settings、ai/test、ai/models、manual-browser GET/extend/refresh、internal fetch/result、extension/drafts | go Content-Type 带 charset=utf-8 + Cache-Control:no-store（部分）vs py application/json 无 charset | `sidecar/manual_browser.go:398-400` writeJSON 统一加 charset+no-store；extension 自有 writer 仅 charset。FastAPI JSONResponse 无此二头部 |
| D3 | GET/POST/PUT presets、POST presets/convert | form_text YAML：①列表项缩进+2（已文档化）②**含 `:` 的字符串一律单引号**（URL 等；PyYAML 仅必要时引号，未文档化） | `httpsrv/config_handlers.go:437-455 yamlScalar` ContainsAny(":…") 即引号；`presets/yamlutil.go:139` 注释仅承认缩进差异 |
| D4 | POST retry-batch/clear-batch（ids=[]）、PUT ai/skills（extra 字段）等 422 | py pydantic 错误列表 [{type,loc,msg,input}] vs go {"detail":"请求内容格式无效"} 字符串 | taskscan/aichat 校验分支；Python pydantic RequestValidationError 形状。系统性：所有 go 422 均字符串 detail |
| D5 | POST /api/tasks/plan | gap_plan.checked/created/failed/gap_total=0.0 vs 0 | int 计数经 JSON 往返成 float64（`taskscan/scan.go:99-102` 初始 int，响应路径 round-trip 后 pyjson FormatFloat 补 .0） |
| D13 | 外层 mux 全部路由（presets、ai/*、profile、extension、manual-browser、channel-health、cookiecloud、subscriptions、downloaders、media-servers、fnos-bridge wire 族、taskscan、artwork、verif、crawlerconfig、pathbrowse、fnosdb、imagesearch rebuild/pause） | 无 GZip（py >1024B 即 gzip） | wire REPORT §4.5#4 已文档化；实测 presets 23,424B vs 7,670B、ai/settings 3,924B vs 1,444B。httpsrv 兜底路由 gzip 正常 |
| D16 | GET /login | CRLF vs LF（2297B vs 2341B，44 行差） | Windows checkout 模板 CRLF；Go 模板 LF。**Linux CI 无此差异**（环境噪声） |
| D17 | update/check checked_epoch、plan_id/batch_id/draft key/schedule id、cover-save urls.v=mtime | 随机 id/时间戳 | 噪声层（双方同语义随机/时钟） |
| D18 | cover thumbnail、fanart?width、backdrop?width、cover/edit/prepared、rotate/crop/reset/save 预览 | JPEG 字节差（Pillow LANCZOS+optimize vs Go CatmullRom+标准 jpeg） | visual 层：实测 MAE thumbnail 0.053 / prepared 0.003 / fanart320 0.386 / backdrop480 0.110，尺寸全等、ETag 全等 → **B5 visual 门 PASS**。save 响应 .bytes 字段因此差（3089 vs 6710 等） |
| D14 | GET /api/runtime | deployment=exe vs python | 文档化映射（Go 编译二进制=Python frozen exe 标签）；生产 docker 双方均 docker。非缺陷 |
| D15 | image-search status/query/pause/rebuild/images | model.id=pixel-hash-v2 vs v1 | 文档化模型升级（B3）；counts/ready/查询身份一致（B5 feature 门）。非缺陷 |

### 4.4 测试顺序级联（干净夹具复探仲裁后排除）

| 首跑现象 | 仲裁 |
|---|---|
| cover/upload py200 vs go400；google-search py400 vs go202 | 首跑 media 快照-恢复使 py 侧 DB 指向已删 poster.jpg（py 视为无封面→接受上传），go 侧记录未变→拒绝。**干净夹具双方 upload 均 400「该任务已有封面」、search 均 202**（work2 probe）。非代码分歧；暴露双方「封面存在」判定依据略有差异（文件 vs 记录），仅在 DB↔文件不一致态可见 |
| cover/edit/save manual_cover.original_width py600 vs go378 | 干净夹具双方 marker original_width=source_width=600、width=378 全等（work2 probe）。首跑差异为前序写测试污染。非代码分歧 |
| tasks/cancel py400 vs go503「任务队列未启动」 | harness `-no-task-workers` → Manager=nil（`wire/routes.go:628`）。带 worker 时 go 400「任务当前不可取消」（:635）与 Python 逐字一致。非代码分歧 |
| update/apply py409「当前安装方式…」vs go409「当前还有刮削、排队或图片任务…」 | go 侧首跑创建的 scan 任务因 -no-task-workers 永远 queued→active 守卫先触发；py 侧 scan 已失败。守卫顺序与文案代码逐字一致（`taskscan/updater.go:577-596` vs `updater.py:apply`）。非代码分歧 |
| fnos status running py True vs go False | -no-scheduler harness 产物（见 D12）；生产一致 |
| subscriptions/actors UnicodeEncodeError | 回放客户端未 URL 编码中文 query（harness bug）；补探编码后双方 502（归因 G5/D10） |
| path/select py 超时 | Python 在 Windows 真开 tkinter 对话框（harness 副作用，进程终止后关闭）；go 500 seam（G9） |

## 5. 代码级 crosswalk（javsp_web 模块 → Go 对应物）

深度记法：F=full 移植（分支/常量/编码对齐，回放或包测试佐证）；P=部分（seam/分支缺）；D=决策性下线；N=未移植（无路由面）。
「Web 调用面」指该模块被路由/sidecar 实际调用的函数族；纯内部 helper 随主函数对照。

| Python 模块 | Go 对应物 | 关键函数/常量对照 | 深度 | 分支/边界/编码备注 |
|---|---|---|---|---|
| `__init__.py` | `httpsrv/server.go:21 DefaultVersion` + `go/main.go:52 readVersionFile` | `__version__=1.1.43` | F | VERSION 文件=__version__=DefaultVersion 三方一致 |
| `server.py` | httpsrv/{server,auth,read_handlers,library,config_handlers,static}.go + wire/{app,routes,adapters}.go + taskscan + presets | handlers() 38 路由 + registerWiredRoutes 42 + 各包 RegisterRoutes | F | 231 路由拆分挂载；中间件 GZip/asset-cache/panic 在 httpsrv，外层 mux 路由缺 GZip（D13） |
| `auth.py` | httpsrv/auth.go | CurrentUser/RequireAdmin/RequireOperator、双 cookie session、PBKDF2 | F | 回放 login/logout/me/users 边界一致；空值字段省略 D9 |
| `login_security.py` | httpsrv/auth.go:670-876 | LoginLimiter(30/IP,10/user,300s,4096)、CanonicalIP、XFF 右起首不可信跳、X-Real-IP 单值、x-forwarded-proto | F | 阈值/窗口/键上限逐字一致；7 次坏登录双方均 401（未达阈值） |
| `storage.py` | tasks/{jsonstore,store}.go + sidecar/config.go | DataStore 单写者 fsync+flock、ensure_seed_data、list_users、path-mappings | F | users 键过滤差异 D9；种子 admin/admin 一致 |
| `library.py` | httpsrv/library.go + library_statcache.go + library_dirsig_*.go | overview 缓存+ETag、逐请求 stat、目录快照缓存(B10)、series_prefix | F | B5/B6 byte 门+回放 match；冷路径优化仍 ⏳(A5) |
| `collection.py` | httpsrv/collection.go + artwork/collectionops.go | 规则/判定/recompute、sqliteCollection | F | rules GET/PUT、recompute 回放 match |
| `tasks.py` | tasks/{queue,store,prepare,detail,progress,logs}.go + taskscan/scan.go | Manager 4worker、create_tasks/scan/gap、cancel、recover_interrupted、google cover 门控 | F/P | cancel/restore/retry 回放一致；封面搜索 Search seam P(G8)；Windows 树 kill 双方均无 |
| `task_store.py` | tasks/store.go | tasks.db WAL/BEGIN IMMEDIATE、overview_groups、run_counts、artwork_path_repair | F | overview-groups/selection 回放 match |
| `task_scans.py` | taskscan/{scan,gap,retry,schedules}.go | submitScan/runScan/runGapPlan/retryBatch/AutoScrapeTick | F/P | scan 任务真实后台扫描；键序 D1、int/float D5、422 形状 D4 |
| `task_actions.py` | tasks/queue.go + wire/routes.go | filter_active_children、retry/clear 批处理、running 保护 | F | retry-batch/clear-batch 边界一致（422 形状 D4） |
| `task_logs.py` | tasks/logs.go | log_tail 环形、JAVSP_PROGRESS 解析 | F | detail/log 回放 match |
| `incremental.py` | tasks/incremental.go + taskscan/scrape_status.go | Inspector.classify/identity、smart-incremental-v1、15s 写入稳定窗 | F | scrape-status item 值全等（键序 D1）；Python 侧 KeyError D20 待查 |
| `scrape_status.py` | fnos/mediapath.go + taskscan/scrape_status.go | nfo_for_video/is_scraped/directory_scrape_summary/inspect | F | 同上 |
| `scrape_status_api.py` | taskscan/routes.go:36 | handleScrapeStatus | F | POST-only（冻结表一致） |
| `media_index.py` | tasks/media_index.go | fingerprint/key/files/scan_cache | F | 夹具种子兼容；rebuild 后 Python KeyError D20 |
| `artwork.py` | artwork/{derive,response,paths}.go + imaging/ | image_response ETag=sha256(path:mtime:size:spec:version)、304、缩略图缓存、单飞 | F | ETag 全等；派生字节 visual 层 D18 |
| `artwork_repair.py` | artwork/retry.go | images/retry 门控+后台补图、人工标记保护 | F | 回放 400 门控一致 |
| `artwork_validation.py` | artwork/stillsdup.go | DMM NOW PRINTING 16×16 占位检测、StillDuplicates RMS≤3 | F | B3 包测试锁定 |
| `cover_edit.py` | artwork/coveredit.go | context_for/info/prepared/rotate/crop/save/reset/restore、800×538 pad、378 右裁、marker 原子写+回滚 | F | 干净夹具 save marker 全等；**D6 thumbnail URL bug**；D18 编码器 |
| `fanart_edit.py` | artwork/fanartedit.go | 比例 1.5/16:9、候选缓存、select/deselect/save/restore、.javsp-manual-fanart.json | F | 回放一致（时间戳噪声）；D18 |
| `local_preview.py` | artwork/preview.go | 状态机 pending/running/done/failed/missing、批抽帧 8、黑帧剔除、拼图 q85、重启恢复 | F | preview/status 回放 match；POST 排队 202 一致 |
| `local_stills.py` | artwork/local_stills.go | FC2 识别、fc2_stills 预设、8 默认≤24、manifest、命名空间回滚 | F | 非 FC2 400 门控一致 |
| `frame_quality.py` | imaging/luma.go | 黑帧 601-2 截断 12/3/28 | F | A3 imaging  golden |
| `image_search.py` | imagesearch/index.go + imaging/features | ImageIndex sqlite 后台扫描、pixel-hash-v2、query_slots、rebuild/pause | F | v1→v2 文档化升级 D15；counts/ready 一致 |
| `image_search_api.py` | httpsrv/read_handlers.go + imagesearch/routes.go | status/query/images/{id}、415/413/429/408 边界 | F | 回放 match（model id D15） |
| `image_search_catalog.py` | imagesearch/index.go | library_films 直读、films 计数 | F | 同上 |
| `image_search_features.py` | imaging/features.go | 特征 v2、score | F | B5 feature 门 |
| `discovery.py` | discovery/{client,parse,ranking,sources,challenge,verification}.go | FetchHTML(4s/8s 超时,禁重定向)、missav 同站≤4 跳、CF challenge、RankingCache+RegisterProvider | F/P | A3 代码齐；错误分类文案 D10；WebCatalog 未移植(G5) |
| `discovery_api.py` | wire/discovery.go + verif/{registry,adapter,javranking}.go + httpsrv/discovery handlers | discover/rankings/first-page/sources、verification、javranking schedule/refresh、订阅路由 | F/P | challenge 200+挑战图语义对齐；verification 失败模式 D21；订阅 G5；键序 D1 |
| `javranking.py` | javranking/{constants,parse,fetch,boards}.go | 4 板+月度、parse_table/award/ld+json、cover_url 白名单、DEFAULT_CRON | F | B4d 全量移植（REPORT 逐函数表）；回放 sources 10 源 |
| `subscriptions.py` | discovery/subscriptions.go | create/modify/snapshot/Enqueue(dueOnly) | F/P | 存储/调度对齐；Catalog seam 断(G5) |
| `crawler_sources.py` | crawlerconfig/store.go + sidecar/config.go | built_in_paths/custom_paths、版本注册 | F | crawler-config 族回放 match |
| `crawler_resolution.py` | crawlerconfig/resolution.go | choice built_in/custom/auto、缓存哈希、遮蔽冲突 | F | version 切换/禁用/恢复回放一致 |
| `copy_crawlers.py` | crawlerconfig/copy.go | copy-crawlers 目录 | F | 回放 match |
| `movie_copy.py` | artwork/copy.go | NETWORK 文案、fetch 链 | P | Copy seam=nil 恒 502(G7)；保存分支可用 |
| `movie_copy_api.py` | artwork/routes.go + copy.go | save_copy/fetch_copy | F/P | PUT copy 本地一致；fetch G7；media-* G10 |
| `manual_copy.py` | artwork/manualcopy.go | manual-copy.json | F | metadata/copy 回放 match（键序 D1） |
| `nfo_copy.py` | artwork/nfo.go | NFO 同步写 | F | apply_to_folder 分支（夹具未写媒体） |
| `copy_translate.py` | artwork/copy.go Translate seam | 引擎列表/译文 | P | Translate=nil 降级(G7) |
| `ai_translate.py` | — | 翻译引擎 | N | 未移植（随 Translate seam） |
| `ai.py` | sidecar/ai.go + aichat/ | AISettings(extra=forbid)、MergeSettings、Complete/StreamResult、Anthropic SSE | F | settings GET/PUT 回放值一致（键序 D1+头部 D2） |
| `ai_router.py` | aichat/service.go | 13 路由、会话落盘、并发 2、脱敏 | F/P | chat 400 门控一致；Tools=nil(G11) |
| `ai_web.py` | aichat/search.go | search_web(bing/searxng) | F | test-search 400（无后端）一致 |
| `ai_scrape.py` | aichat/defaults.go + service.go | AI 刮削提示/工具 | P | 随 Tools seam |
| `ai_skills.py` | aichat/skills.go + 内嵌 SKILL.md | skill_catalog/保存校验/restore-defaults | F | skills CRUD 回放一致（422 形状 D4） |
| `ai_tools.py` | aichat/tools.go | StartTask/UpdateMetadata/TestCrawler/Lookup | P | Tools=nil 只读降级(G11) |
| `cookiecloud.py` | sidecar/cookiecloud.go | AES-128-ECB+PKCS7(strict/tolerant)、settings 存储、SchedulerTick | F | GET/PUT 值一致（键序 D1）；sync/test 黑洞失败模式一致 |
| `extension_api.py` | sidecar/extension.go | owned/drafts/consume、BackfillMetadata 校验 | F | 回放 match（随机 key D17+charset D2） |
| `channel_health_api.py` | wire/routes.go:49-56 + sidecar/health.go | 6 路由薄封装 | P | G1/G2/G3 |
| `source_health.py` | sidecar/health.go | breaker/cooldown/probe 预算、known_sources、auto-probe 调度 | P | G1/G2/G3/G4；breaker 状态机本身对齐 |
| `health_probe.py` | （Python 侧保留，Go 经子进程调用） | JAVSP_HEALTH marker | F | 被 G2 env bug 阻断 |
| `flaresolverr_api.py` | presets/routes.go handleFlareSolverrTest | BrowserServiceTest | F | 黑洞失败模式回放一致 |
| `fnos_bridge_api.py` | wire/routes.go fnos 族 + fnosdb/ | config/status/run/logs/history + database 6 + poster 2 | F/P | run/status/logs 回放 match（D12 启动日志）；database 读全等；PATCH/DELETE 共享夹具跳过（代码已实现，B4c 测试覆盖） |
| `fnos_bridge/config.py` | fnos/config.go + cron.go | BridgeSettings/Validate 中文消息/ToHostPath 最长前缀/cron 五段 | F | A3 REPORT 逐条 |
| `fnos_bridge/nfo.py` | fnos/nfo.go | Kodi/Emby NFO、genre/tag 去重保序、uniqueid | F | B11 canonical 后一致 |
| `fnos_bridge/state.py` | fnos/state.go | WAL+busy15000、签名 payload sort_keys 逐字节、RecoverInterrupted | F | B5 byte 门 |
| `fnos_bridge/trimdb.py` | fnos/trimdb.go | 首写备份 VACUUM INTO、每片事务 WithDeferred、UpdateItem diff 不 bump | F/P | G17：P4b2 journal 矩阵仅 go-full |
| `fnos_bridge/runner.py` | fnos/runner.go | RunOnce 挂载守护/无基线升级全库/50 条批写/400px 巡检 | F/P | 字幕阶段跳过(G13) |
| `fnos_bridge/refresh.py` | fnos/refresh.go | 定向强刷、写文件→BEGIN IMMEDIATE→回读校验→回滚 | F | B4c |
| `fnos_bridge/pins.py` | fnos/pins.go | md5 分片版本注册表 | F | A3 |
| `fnos_bridge/audit.py` | fnos/audit.go | MAE 多箱裁切 FRESH8/STALE22、重试 3 | F | A3 |
| `fnos_bridge/images.py` | fnos/images.go | 头像下载 UA/大小上限/代理 | F | A3 |
| `fnos_bridge/manager.py` | fnos/manager.go | Settings 缓存/日志环/NotifyScrapeCompleted | F/P | 无 Start 线程→D12 启动日志/running 语义 |
| `fnos_bridge/playback.py` | artwork/playback.go | 播放链接/会话/seek、trimmedia 兜底 | F | 回放 404/422 边界一致 |
| `fnos_bridge/database.py` | fnosdb/database.go | tables/rows/record/update/delete-preview/delete | F | B4c 35 测试；回放读全等 |
| `media.py` | mediaservers/{client,catalog}.go | Emby/Jellyfin 客户端、catalog/overview/playback/sync | F/P | 读/播放/图片可用；media-* 写回 G10 |
| `media_index.py` | tasks/media_index.go | （见上） | F |  |
| `qbittorrent.py` | downloaders/client.go | Open SID/表单顺序、ListDownloads round(progress*100,1)、SetShareLimits str 数字、DeleteTorrent deleteFiles=false | F | B4a 假服务单测锁表单；黑洞失败模式一致 |
| `download_cache.py` | downloaders/cache.go | 单飞快照 sha256 全字段键、5s 窗、失败 items=[] | F | B4a |
| `updater.py` | taskscan/updater.go | check/apply/capability/scheduler_tick、ACTIVE 守卫顺序 | F | apply 守卫顺序/文案逐字一致（§4.4 级联仲裁） |
| `app_update.py` | taskscan/app_update.go | github archive+git blob sha 校验、stage/install/exit 重启 | F | 容器 restart 策略等价 app_supervisor |
| `app_supervisor.py` | （容器 restart 策略替代） | 进程内重启循环 | F | 等价（§7） |
| `ffmpeg_hwaccel.py` | artwork/ffmpeg.go | 模式别名/能力探测/-init_hw_device/verify switched_to/30s TTL | F/P | P7 vaapi 语义对齐；D7 platform 标签(Windows) |
| `path_browse.py` | pathbrowse/browse.go | resolveWithin EvalSymlinks、目录优先 casefold 排序、scraped 标记 | F | 回放 400（非容器）一致；容器内 B4c 测试 |
| `path_history.py` | pathbrowse/history.go | record_path/HistoryError | F | 回放 match |
| `path_history_api.py` | pathbrowse/routes.go | GET/PUT | F | 回放 match |
| `avatars.py` | httpsrv/static.go + avatar catalog | avatar_directory/avatar_url | F | 404 边界一致 |
| `timeutils.py` | httpsrv/timeutil.go | local_now/timezone_name | F | runtime.timezone 一致 |
| `vendor_access.py` | sidecar/env.go PythonPath | sys.path 设置→Go 子进程 PYTHONPATH | F | 设计等价（Go 不进程内 import javsp）；G2 是 probe 路径例外 |
| `entry_tls.py` | httpsrv/listeners.go | tls_enabled/dual/options | F | env 契约一致 |
| `vnc_proxy.py` | sidecar/novnc.go + DesktopHandler | forward_vnc、token 授权、binary 子协议(P6) | F | desktop WS 403 边界一致；cover/browser seam G6 |
| `browser_manager.py` | （Python 桥保留）+ browser/manager.go(go 引擎) | DesktopSupervisor、register_scope、UC 会话 | F | P6 respawn+租约；P8 go 引擎可选；G15 桥 scope |
| `browser_reaper.py` | browser/proc_linux.go + 桥 reaper | 孤儿回收 | F | Linux subreaper 优于 Python |
| `browser_stealth.py` | browser/stealth.go | install UA/metadata | F/P | **B9：Python 缺 userAgentMetadata 仍未修**；Go 已有 |
| `browser_uc.py` | browser/rod.go + 桥 UC | undetected-chromedriver/rod | F | P3b/P3c A/B：javdb 3/3、f101w 3/3（head-only 兜底） |
| `manual_browser_api.py` | sidecar/manual_browser.go | sessions/cancel/extend/refresh/internal fetch/result | F/P | D11 nil-backend 文案；D2 头部；internal 403 一致 |
| `manual_verification_task.py` | verif/registry.go + adapter.go | 验证注册/导入/supersede/自动验证 | F/P | D21 失败模式；G15 scope；P8 成功路径 CI 已验 |
| `sakura_contracts.py` | — | 契约 | D | G12 下线 |
| `sakura_host.py` | — | 宿主 | D | G12 |
| `sakura_install.py` | — | 安装 | D | G12 |
| `sakura_isolation.py` | — | 隔离 | D | G12 |
| `sakura_market.py` | — | 市场 | D | G12 |
| `sakura_runtime.py` | — | 运行时 | D | G12 |
| `sakura_scrape.py` | — | 刮削 | D | G12 |
| `sakura_worker.py` | — | worker | D | G12 |
| `subtitles.py` | — | 字幕注册 | N | G13 |
| `config_merge.py` | httpsrv/config_handlers.go MergeConfig + sidecar/config.go | 深合并/覆盖 false/0/nil/list | F | config PUT 回放 match |
| `config_validation.py` | httpsrv/config_validation.go + sidecar/settings.go | 中文消息表/字段标签 | F | B5 门 |
| `series_prefix.py` | httpsrv/library.go | 系列前缀 | F | overview 一致 |

### 5.1 ① Go 缺失函数（Web 调用面）

| Python 函数/族 | 影响 | Go 现状 |
|---|---|---|
| discovery.WebCatalog.actor/film（在线目录） | 订阅刷新/演员搜索/actor 创建全断 | wire/discovery.go:433-440 恒错误 stub |
| source_health.known_sources/overview(include_inactive)/severity 排序 | 健康仪表盘少 8 源、汇总错 | sidecar/health.go:915 仅 active |
| source_health.reset_all 的 settings 复位 | reset 后 auto_probe 不回默认 | wire/routes.go:211 逐源 reset |
| source_health 自动探活调度（auto_probe_enabled/interval） | 设置无效 | wire tick 仅 SkipDetails |
| movie_copy 抓取链（vendor 爬虫侧） | copy/fetch 恒 502 | artwork/copy.go:172 seam |
| copy_translate/ai_translate 引擎 | 文案翻译降级 | Translate seam=nil |
| 封面爬虫搜索桥（tasks.search_google_cover 的 crawler 侧） | 封面搜索恒 failed | Search seam=nil |
| server._select_native_paths（tkinter） | 非容器路径选择 500 | NativePicker=nil |
| media.update_catalog_metadata（Emby/Jellyfin 写回） | media-* 资料保存 400 | artwork media- 分支恒 400 |
| ai_tools 真实动作执行 | AI 工具只读降级 | aichat.Tools=nil |
| qB 下载管理后台轮询（takeover/auto-scrape/限制） | 自动化不运行 | 无 worker |
| subtitles.register（281 行） | fnos 字幕阶段跳过 | SubtitlesHook=nil |
| browser_stealth.userAgentMetadata（**Python 侧缺**） | javlibrary UC 0/3（B9） | Go stealth.go 已有；Python 待修 |
| fnos txn journal/recovery crash 矩阵（191-P4b2） | go 分支缺加固 | 仅 go-full |

### 5.2 ② 语义分歧（见 §4.2 逐条证据）

G1/G2/G3（健康）、G5（订阅）、D6（thumbnail URL）、D9（users 键）、D11（404 文案）、D21（verification 失败模式）、G12（sakura 410 vs live）、D19/D20（Python 侧健壮性）。

### 5.3 ③ 常量/编码/顺序差异（见 §4.3）

D1 键序 sorted（pyjson 契约被 map handler 绕过）、D2 charset/no-store、D3 YAML 引号+缩进、D4 422 形状、D5 int→float、D7 platform 标签、D8 favicon MIME、D13 GZip、D10 异常类名。常量面（阈值 30/10/300、预算 budget+15、ETag 公式、378/800×538、1.5/16:9、q90/q92/q85、MAE 阈值、cron 默认）抽查均逐字对齐。

### 5.4 ④ stub/半实现

注册层 0 stub；深度层 26 minimal（§3 表 G 码）+ 域级 17 项（§6）。锁/原子写/超时/重试抽查：marker 原子写+回滚（coveredit.go）、DataStore fsync+flock、trimdb 首写备份+每片事务、probe budget+15、preview 4 次重试、单飞 8s——均与 Python 对齐。

## 6. 功能域缺口清单（G 码）

| 码 | 域 | 缺口 | 证据 | 严重度 |
|---|---|---|---|---|
| G1 | 渠道健康 | 快照只列 active 源（12）vs Python known_sources 全注册表（20，built_in_paths+custom+state）；summary.total/active 均=active；缺 severity 排序；include_inactive 参数被忽略 | `sidecar/health.go:915-953` vs `source_health.py:overview/summary/known_sources:394` | 高（仪表盘少 8 源、汇总数错） |
| G2 | 渠道健康 | 探活子进程 PYTHONPATH 缺仓库根：RootDir=dirname(VendorDir)=vendor/ → `python -m javsp_web.health_probe` 模块找不到 → 全部 inconclusive(child_exit) | `wire/routes.go:150-156` vs `source_health.py:_default_runner`（root=仓库根）；work4 probe javdbfix 确证 | **高（探活全断，真 bug）** |
| G3 | 渠道健康 | reset 不复位 settings（Python reset_all 重建 state→auto_probe_enabled 回 True）；reset 只覆盖 active 源 | `wire/routes.go:211-216` vs `source_health.py:reset_all` | 中 |
| G4 | 渠道健康 | source-health 自动探活调度 tick 未实现（仅 SkipDetails 快照）；auto_probe_enabled/interval 设置无效 | wire REPORT §4.5#6；`wire/app.go` buildScheduler | 中 |
| G5 | 订阅 | WebCatalog 未移植：actor 搜索/actor 创建/**film+actor 刷新**全 502/last_error；film 创建/列表/暂停/删除可用 | `wire/discovery.go:428-440`、`wire/routes.go` subscriptionCreateHandler；`discovery/subscriptions.go:240-252` | 高（订阅域核心断） |
| G6 | 封面浏览器 | WS /cover/browser CoverBrowser=nil → 503；Python 转发 VNC（google_captcha_browser_active 时） | `artwork/routes.go:105`、wire app.go Artwork.Deps | 中 |
| G7 | 文案/翻译 | Copy/Translate seam=nil：copy/fetch 恒 502；translate 分支降级；PUT copy（本地保存）可用 | `artwork/copy.go:172`、wire app.go | 高（DMM 文案抓取断） |
| G8 | 封面搜索 | Search seam=nil：后台封面搜索恒 failed，候选空 → select/thumbnail 实际不可用；upload 可用 | `artwork/covercandidates.go`、wire REPORT §4.5#23 | 高 |
| G9 | 路径选择 | NativePicker=nil：非容器 select/select-multi 500（容器内 400 与 Python 一致）；网页路径浏览器可用 | `pathbrowse` Deps、wire REPORT §4.2#1 | 低（有网页替代） |
| G10 | 媒体服务器 | media-* 影片 PATCH metadata/PUT copy 写回 Emby/Jellyfin 未移植（恒 400）；读/播放/图片可用 | `artwork/routes.go` handleMetadataPatch/handleCopySave、wire REPORT §4.2#5 | 中 |
| G11 | AI | aichat.Deps.Tools=nil：工具动作只读降级（不触发真实任务/爬虫测试/元数据更新）；对话/技能/SSE/搜索可用 | `aichat/service.go`、wire REPORT §4.2#7 | 中 |
| G12 | 插件 | Sakura 8 路由决策性 410（Python 仍 live）；前端插件页/市场在 Go 预览不可用 | `verif/sakura.go:16`、`javranking/routes.go:234`；决策出处 plan §7.4（文档不在本树，**需业主确认**） | 决策项 |
| G13 | 字幕 | subtitles.py（281 行）未移植：fnos.RunOnce 跳过字幕阶段；SubtitlesHook=nil | `fnosdb` Deps、wire REPORT §4.2#2 | 中 |
| G14 | 下载管理 | qB 后台轮询 worker 未移植：takeover/auto-scrape/分享限制自动化不运行；14 条路由 CRUD/快照/测试可用 | downloaders REPORT、wire REPORT §4.2#3 | 中 |
| G15 | 人工验证 | python-engine 桥 scope 标签契约缺口：bridge 会话 scope=`go-<hash>` vs verif `discovery:<random>`，会话匹配/清理链受影响；go-engine 路径不经桥（P8 已验证） | `scripts/go_browser_bridge.py` docstring「Known contract gap」、`sidecar/manual_browser.go:426` InternalFetchHandler 不传 scope | 中（默认部署引擎=python） |
| G16 | 图像编码 | 非 cgo 构建（Windows 预览/本机）WebP 编码 ErrWebPUnavailable；生产 Docker CGO=1+libwebp 正常 | `imaging/webp_stub.go`、Dockerfile.go go-build | 低（平台性） |
| G17 | fnos 事务 | 每片事务+首写备份+回滚已在（trimdb.go WithDeferred/refresh.go）；**191-P4b2 txn journal/recovery 21 场景 crash 矩阵仅在 go-full**，origin/go 未含 | `fnos/trimdb.go`、go-full@80744d8c | 跨分支同步项 |

**域级结论**：影片库 overview/详情/收藏（B5/B6 byte 门+本次回放 match）、刮削任务/扫描/增量（B1，scan/gap 双任务类型+AutoScrapeTick 真实建任务）、整理/事务（A2+A3，restore move/hardlink 双模式+回滚）、NFO（A3 nfo.go，B11 canonical 排序）、图片/预览/剧照/cover/fanart 编辑（P5，visual MAE≤0.39）、搜图（B3 v2）、飞牛同步/trimmedia（A3+B4c，database 6+poster 2）、下载器/qB（B4a 路由全，worker 缺）、媒体服务器（B4a，写回缺）、AI（B4b，工具缺）、设置/预设/路径/更新/ffmpeg 硬解（B4c+B1+P7）、人工验证/noVNC/桌面租约（A4+P6+P8，桥 scope 缺口）、CookieCloud（A4 AES-ECB+PKCS7）、extension（A4）、auth/限流/代理信任（A1，30/10/300s 阈值与 XFF 右起首个不可信跳逐字对齐）——**主干均已移植且回放对齐**；缺口集中在上表 17 项。

## 7. 平台/运行时缺口

| 项 | 状态 | 证据 |
|---|---|---|
| entrypoint desktop-supervisor/x11vnc（master A2） | **已修（P6）**：respawn 循环+控制 socket 就绪门+单所有权探测+bridge 就绪门 | docker-entrypoint-go.sh:36-127 vs docker-entrypoint.sh |
| Dockerfile.go 基镜像/ffmpeg/cgo（master A4） | **已修（P7）**：runtime=python:3.12-slim（trixie，与生产同 tag）、apt ffmpeg 7.1.x、intel-media-va-driver、go-build=golang:1.24-trixie CGO=1+libwebp-dev | Dockerfile.go:22-46 vs Dockerfile:11/34 |
| Python 依赖过滤 | 安全：bridge 用 stdlib http.server+browser_manager（selenium/UC），不需要 fastapi/uvicorn | scripts/go_browser_bridge.py:35-53 |
| sakura-compat 层 | Go 镜像无 python3.10 sakura 层（与 G12 下线一致）；生产 Dockerfile 仍有 | Dockerfile:8/107 |
| 进程治理 | Linux：browser proc_linux Setpgid/Pdeathsig/subreaper+waitid/组 kill（优于 Python）；tasks process_unix 同族。Windows：terminateProcess=直接 Kill（**与 Python Popen.terminate 同语义**，双方均无树 kill；scraper 的 ffmpeg 孙进程孤儿风险为两栈共有的平台风险，非 Go 回归） | tasks/process_windows.go、browser/proc_other.go、javsp_web/tasks.py（无 psutil/killpg） |
| 更新重启 | Python app_supervisor 进程内重启循环；Go scheduleAppUpdate→exit(appRestartCode) 依赖容器 restart:unless-stopped（三个 compose 文件均有）→ 等价 | taskscan/app_update.go:359-390、docker-compose*.yml:5/7 |
| env parity | BuildEnv：PYTHONPATH=crawlers:vendor:仓库根、DISABLED_BUILT_INS 恒 JSON 数组（B11 已修）；**例外：health-probe runner RootDir 错（G2）** | sidecar/env.go:92-126、wire/routes.go:152 |
| TLS 双监听 | listeners.go 与 entry_tls.py 同 env 契约（cert/key 路径、dual 8091）；无自签生成（双方均要求外部证书） | httpsrv/listeners.go、entry_tls.py |
| 版本 | VERSION=1.1.43=__version__=DefaultVersion；main.go 读 VERSION 文件 | go/main.go:31/52、javsp_web/__init__.py:3 |
| Windows 孤儿/句柄 | tasks live-table 防重复 kill；browser rod launcher CREATE_NEW_PROCESS_GROUP 自管；无 JobObject 树治理（同 Python 风险面） | tasks/queue.go:357-370、browser/proc_other.go |
| HEALTHCHECK | Go 镜像探针=web /health + bridge /health 双查（比生产多 bridge 项，合理） | Dockerfile.go HEALTHCHECK |
| 桌面租约 | P6：DefaultDesktopLease 控制 socket 存在时走 XDesktopLease，supervisor browser-acquire/release 协议逐字对齐（P3c e2e） | browser/lease.go、REPORT-P3C.md §3 |

## 8. 与 master list（189-half-go-issues.md @ go-full d5ee4562）差异

### 8.1 master 项在 origin/go@b54a30d5 的实测状态

| master 项 | master 状态 | 本审计实测 |
|---|---|---|
| A1 图片/预览/剧照 501 | 🔧 P5 | **已修**：46 条 artwork 路由全落地，派生图 MAE≤0.39、ETag 全等；残留 D6 thumbnail URL bug + D18 编码器差（visual 层合格） |
| A2 entrypoint desktop | 🔧 P6 | **已修**：respawn+就绪门+bridge（§7） |
| A3 红框源 | 🔧 P8 | **代码已齐**：javranking provider（B4d）+P3c 引擎/head-only 兜底/terminal_reason+missav 同站重定向（client.go:362-371）+CF challenge（challenge.go）；**NAS 端到端未验**（C1 出口问题仍在）；默认引擎=python，G15 桥 scope 缺口未闭 |
| A4 Dockerfile/ffmpeg | 🔧 P7 | **已修**（§7）；Windows 预览另有 D7 platform 标签差 |
| A5 首屏冷路径 | ⏳ | 仍在：B10 目录缓存已合，布局感知/inotify/预热未做 |
| A6 自定义 .py 刮削器 | ✅ 决策 | 半 Go 保留 Python sidecar，custom crawler 保存/测试路由可用（crawlerconfig）；纯 Go 弃 L2 决策仅约束 go-full |
| B1/B2 env parity | ✅ B11 | sidecar 任务 env 已修；**新发现 G2：health-probe runner 是另一条 env 路径，未修** |
| B9 Python browser_stealth userAgentMetadata | ⏳ | **仍未修**：javsp_web/browser_stealth.py 无 userAgentMetadata（grep 零命中）；Go browser/stealth.go 反而已有 |
| D1 门禁「231/231 无 stub」 | 硬门禁 | 注册层达标（0 stub）；**但逐族 parity 未全绿**（本报告 D1-D13/G1-G17），按 D1 口径仍不可验收 |
| E1-E8 go-full 同步清单 | — | E1/E2/E3 已在 go 修（go-full 需 cherry-pick 核对）；E4 端到端仍待；**G17：go-full 的 P4b2 txn journal 反向未回灌 go** |

### 8.2 建议补入 master list 的新发现（本审计首次量化/确证）

| 建议# | 内容 | 归属 |
|---|---|---|
| N1 | **G2 探活 PYTHONPATH bug**（wire/routes.go:152 RootDir=vendor/）→ 渠道探活全断；修复=RootDir 取仓库根（与 BuildEnv 任务路径一致） | 半 Go+go-full 同源核对 |
| N2 | **G1 渠道健康 known_sources/include_inactive/severity 排序/summary.total** 缺失（12 vs 20 源） | 同上 |
| N3 | **G3 reset 不复位 settings** + **G4 自动探活 tick 缺失** | 同上 |
| N4 | **G5 订阅刷新 film 分支也断**（subscriptionCatalog.Film 恒错误）——更正 wire REPORT §4.5#10「film 刷新已实现」 | 同上 |
| N5 | **D6 cover/edit thumbnail URL 重复 v** | 同上 |
| N6 | **D9 /api/users 空值字段省略** | 同上 |
| N7 | **D3 YAML 过度引号**（超出已文档化缩进差）+ **D4 422 形状**（pydantic list vs string）+ **D5 int→float** | byte 门 |
| N8 | **D1 键序 sorted 族量化**（taskscan/artwork/users 族未在 wire §4.5#2 文档化）+ **D2 sidecar charset/no-store 头部** + **D13 外层 mux 无 GZip 量化** | byte/传输门 |
| N9 | **G12 Sakura 410 vs Python live**：决策需业主确认并同步 Python 侧下线（或 Go 恢复），否则前端插件页两栈行为分裂 | 决策项 |
| N10 | **G15 桥 scope 契约缺口**（默认 python 引擎验证链）；**D21 verification 失败模式 409 vs 202+failed** | 验证链 |
| N11 | **D19 Python static 500**、**D20 Python scrape-status KeyError 'mtime_ns'**（Python 侧健壮性，生产同样暴露） | Python 侧 |
| N12 | **G17 P4b2 txn journal 未回灌 origin/go**（go-full→go 反向同步） | 跨分支 |
| N13 | **D7 ffmpeg platform=windows vs win32 + 路径大小写**（Windows 预览）；**D8 favicon MIME**；**D11 nil-backend 404 文案**；**D12 fnos 启动日志行** | 低优先 parity |

## 9. 局限与后续建议

1. **零外网约束**：所有联网端点（discovery 榜单/刷新、订阅刷新、AI、CookieCloud sync/test、qB/下载器/媒体服务器 test/sync、update check、crawler test、channel probe、cover search、verification）在黑洞代理失败模式下对照——**失败语义对齐已验，成功路径未在本审计实跑**；成功路径依赖 B2/B4/P8 包测试与 CI A/B（javdb 3/3、f101w 3/3）及 NAS 复验（master C1/E4）。
2. **共享 trimmedia.db**：database PATCH/DELETE 两条写端点未实跑（共享夹具写不安全），深度判定依据 B4c 35 个包测试+代码对照。
3. **Windows 宿主**：D7/D16/G16 为 Windows 预览特有；Linux 生产口径以 CI（CGO=1+libwebp）为准。harness `-no-scheduler -no-task-workers` 造成的 cancel/fnos-running 差异已用代码仲裁（§4.4）。
4. **media-* 全链**（配置媒体服务器后的详情/图片/播放/写回）未实跑（需 Emby/Jellyfin 夹具服务器）；读侧依据 B4a 包测试，写侧 G10 已确认。
5. 建议修复优先级：**G2（探活全断，一行 RootDir 修复）> G5（订阅核心）> G1/G3/G4（健康域）> D6/D9（用户可见）> G7/G8（文案/封面搜索）> D1/D2/D3/D4/D13（byte 门）> 其余**。
6. 门禁建议：把本审计 §4.3 的 D1-D5/D13 纳入 B5 shadow_compare 的 gating 集（当前 harness 对键序/头部不敏感）；G2 修复后补一条「probe 子进程能 import javsp_web」的 CI 冒烟。
7. 本报告仅新增文档，未改任何产品代码；回放脚本与原始 JSON 留在本机 C:/tmp/p9audit/（不入库）。

