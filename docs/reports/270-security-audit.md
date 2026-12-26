# 270 · JavSP WEB 安全审计（Astra 蜂群，独立复核 main b7ea49b4）

- 基线：`cruz0407/javsp-web-fnos`，`main = b7ea49b4`（`Merge remote-tracking branch 'origin/main' into cruz0407/missav-crawler`），独立 worktree。
- 方式：只读审计（源码走查 + 本机临时/隔离最小复现），未修改产品代码、未 push、未部署、未访问生产 NAS/真实库/真实凭据。
- 参考：`C:/tmp/cf-security-audit/SKILL.md`、`WEB-PROTOCOL-AND-AUTH.md`、`ATTACK-CLASSES.md`（按攻击面选读）与仓库 `docs/`/代码；报告风格参考 `C:/tmp/d81-security-audit-report.md`，结论为本次独立核查所得。
- 时间窗：单次审计窗口；未执行全量 Go/Python 测试套件，已执行的最小复现见各发现“验证”与 §4。

---

## 1. 威胁模型与假设（仓库无 `THREAT-MODEL.md`）

按代码与部署文档假设以下主体/边界：

| 主体 | 说明 |
|---|---|
| U | 未认证 LAN/公网客户端（可访问 8090 或 Go 同端口；默认 HTTP，见 `docker-compose*.yml`、`docker-entrypoint-go.sh`） |
| O | 已登录的非管理员账号（`role=operator` 或 `user`；`/api/presets` 明确对其脱敏，见 `tests/test_config_access.py` F03） |
| A | 管理员账号（`role=admin`） |
| L | 同机/同数据卷上的低权限本地用户或进程（容器共享 PID/挂载、NAS 宿主机 data 目录） |
| R | 不可信远端网站/抓取结果（标题、简介、图片 URL、重定向等由抓取器解析后进入任务记录） |

受保护资源：预设/全局配置中的代理凭据、翻译 API 密钥、CookieCloud 密码与 Cookie、用户密码哈希/评论会话、NAS 媒体树与 data 目录、Go/Python 后台进程。

---

## 2. 攻击面盘点（摘要）

- **Go 半栈**：`go/main.go` → `wire.New` 装配 `httpsrv` 冻结路由表（`go/internal/httpsrv/routes_table.go`，`AuthPublic/AuthUser/AuthAdmin/AuthOperator/AuthInternal/AuthWS`）+ 各业务包 `Guard` 包装；`httpsrv/server.go` 对冻结路由统一 `wrapRoute` 鉴权；`wire.App.guard` 对外层挂载路由做同一张表查询，未登记路由直接 403。
- **Python 栈**：`javsp_web/server.py` FastAPI + 11 个 include_router；`auth.py` 内存 session + PBKDF2；`login_security.py` 登录限流与显式代理信任；`storage.py`/`task_store.py` 数据目录 JSON/SQLite。
- **重点近期能力**：下载管理联动配对/撤销（`go/internal/dlmgr`、`docs/reports/241-javsp-link-pairing.md`）、CookieCloud/FlareSolverr（`javsp_web/{cookiecloud,flaresolverr_api}.py`、`go/internal/sidecar/cookiecloud.go`、`vendor/JavSP/javsp/{cookiecloud,flaresolverr}.py`）、MissAV/Jav321/Movie copy（`vendor/JavSP/javsp/web/missavfix.py`、`javsp_web/movie_copy.py`）、任务配置快照（`tasks.py`、`taskscan`）、自定义 crawler（`go/internal/crawlerconfig`、`server.save_custom_crawler`）、备份/清理/升级（`fnosdb`、`app_update.py`、`taskscan/{updater,app_update}.go`）、路径浏览/媒体扫描（`path_browse.py`、`pathbrowse`、`artwork` 路径处理）、代理/URL 抓取入口。
- 已检查并保持的强控制（不列入发现）：Go/Python 会话 token 随机且绑定 user_id/auth_version；密码改/角色改/重命名轮换 auth_version；登录限流按 IP+用户名、代理信任为精确 IP 白名单（需部署核实，见 §5）；冻结路由表鉴权级别与 Python Depends 逐族一致（`docs/reports/189-full-route-audit.md` 亦有核对）；下载联动凭据落盘 0600、公开快照不含 credential/poll_token、落地文件校验拒绝 `..`/symlink/.guangyapan-incomplete；`fnosdb`/任务搜索 SQL 使用参数绑定或标识符引用（表名/排序字段白名单）；Sakura ZIP 安装有 zip-slip/符号链接/大小/比率检查（Python 栈仍保留但 Go 已 410）；`path_browse`/`pathbrowse` 用 `resolve()`/`EvalSymlinks` 约束在 root 内；Go/Python 任务日志展示前经 `readable_error` 去掉 URL（`task_logs.py`、`tasks/tasklogs.go`）；CookieCloud 错误信息避免回显 URL/密码。

---

## 3. 已证实发现（按严重级排序）

> 证据分级：**[已复现]** 为本地隔离/临时脚本验证；**[源码确认]** 为完整入口→鉴权→输入→文件/网络/结果链路的静态证据，未能/未在窗口内执行。所有示例值均为中性合成值。

### F1（High）非管理员可通过任务详情读取预设密钥（代理凭据、翻译 API Key）

- **位置（Python）**：
  - `javsp_web/tasks.py:2314-2350`（`_make_copy_task` 将 `translation_engines` 与 `network` 原样写入任务记录，关键在 `:2339`；`:2387-2388` 的 repair 任务同样复制 `translation_engines`/`network`）
  - `javsp_web/tasks.py:1140-1188`（`get_task` 返回原始任务字段，未剔除）
  - `javsp_web/server.py:1763-1769`（`GET /api/tasks/{task_id}` 仅要求 `current_user`）
  - 对照控制：`javsp_web/server.py:1074-1142`（`_SENSITIVE_CONFIG_KEY`、`_redact_url`、`_redact_config`、`_operator_preset`）与 `tests/test_config_access.py`（F03 明确要求 operator 不能读取配置内凭据）
- **位置（Go）**：
  - `go/internal/taskscan/gap.go:333-367`（`makeCopyTask` 写入 `"translation_engines"` 与 `"network"`，`:355-356`）；`:370-405` 的 `makeActorBackfillTask` 写入 `"network"`（`:392`）；`:445-458` repair 子任务复制 `translation_engines`/`network`
  - `go/internal/wire/detail.go:150-168`（`detailRecord` 直接返回 `tasks.payload` 全部键）；`:273-360`（`decorateTaskRecord` 只增改展示字段，不删除 `network`/`translation_engines`）
  - `go/internal/httpsrv/read_handlers.go:416-430`（`TaskDetailHandler` 仅 `CurrentUser`）；`go/internal/httpsrv/routes_table.go:203` 鉴权级别 `AuthUser`
- **触发条件**：任意已登录非管理员账号（`operator`/`user`）先 `GET /api/tasks` 取任务 ID，再 `GET /api/tasks/{task_id}`；不需要管理员权限。复制/补简介/补演员/补图任务以及 `crawler_test` 任务（`javsp_web/server.py:1534`、`go/internal/crawlerconfig/test.go:273-274` 也把 `network` 写入任务）都携带这些字段。
- **影响**：直接绕过 F03 脱敏控制，向低权限账号泄露：
  1. `network.proxy_server` 中可能包含 `http://user:pass@host` 形式的代理凭据；
  2. `translation_engines[].api_key` / `app_id`（百度/必应/Claude/OpenAI 等付费或可计费密钥）以及引擎 `url` 中的查询参数密钥。
  这些凭据可被用于外部调用、账单滥用或横向移动。
- **验证 [已复现]**：隔离临时 data 目录 + `TestClient(server.app)`，以 `operator` 覆盖 `current_user`，插入一条按 `_make_copy_task` 形状构造的 `copy` 任务（含中性合成 `proxy_server` 与 `translation_engines.api_key`）：
  - `GET /api/presets` → 200 且响应不含两组合成密钥（脱敏正常）；
  - `GET /api/tasks/{id}` → 200，响应直接包含 `network.proxy_server`（含 `user:pass`）与 `translation_engines[0].api_key`。
  另确认 `GET /api/tasks` 列表摘要不泄露，但已足够拿到任务 ID 后再读详情。
- **修复方向**：任务记录不再持久化整个 `network`/`translation_engines`；只保存 runner 需要的非敏感引用（`preset_id`/`config_path`），由 worker 从服务端只读配置装载秘密；或在任务详情/列表输出层统一做与 `/api/presets` 相同的脱敏并加字段白名单。补 operator 视角回归测试：构造 copy/actor/repair 任务后断言详情无 `proxy_server` userinfo 与 `api_key`。

### F2（High，Go 半栈）`POST /api/presets/convert` 脱敏不完整，operator 可读全局配置中的代理/URL/Cookie 密钥

- **位置**：
  - `go/internal/httpsrv/config_handlers.go:142-231`（`PresetConvertHandler` 对非 admin 调用本地 `redactConfig`）
  - `go/internal/httpsrv/config_handlers.go:59-76`（`baseConfig` 会合并 `data/config.yml`，因此继承的全局凭据会进入响应）
  - `go/internal/httpsrv/config_handlers.go:331-365`（本文件的 `redactConfig`/`redactConfigValue`：只按 key 名匹配 `sensitiveKeyRE`，既没有 URL userinfo/敏感查询参数脱敏，也没有把 `inherited` 敏感状态传进嵌套 map/list）
  - `go/internal/httpsrv/routes_table.go:164`（该路由为 `AuthUser`）
  - 对照正确实现：`go/internal/presets/public.go:17-91` 的 `redactURL` + `redactConfigValue(..., inherited)`；Python 版本 `javsp_web/server.py:1083-1142` 同样做了 URL 脱敏与继承脱敏。
- **触发条件**：Go 部署下任意 operator 调用 `POST /api/presets/convert`（`mode=form` 传 `{"form":{}}` 或 `mode=yaml`），响应中的 `merged` 来自 `baseConfig()`（含 `data/config.yml` 全局配置），仅经过 `httpsrv.redactConfig`。
- **影响**：
  1. `network.proxy_server: "http://user:pass@proxy.local:8080"` 原样返回（key 名不匹配 `pass`，值又没有走 URL 脱敏）；
  2. `translator...url: "https://api.example.com/v1?api_key=...&model=x"` 的查询密钥原样返回；
  3. `crawler.cookies.javdb: "..."` 这类敏感容器 key 下的嵌套字符串未被屏蔽（因为递归时没有继承敏感状态）。
- **验证 [已复现]**：在仓库外用 Go `-overlay` 临时测试（不写入工作区产品代码，`go test -vet=off -overlay ... ./internal/httpsrv -run TestAuditRedactSecretURL`），对 `redactConfig` 构造同时含 `proxy_server` userinfo、`url?api_key=`、`crawler.cookies.*` 的 `OrderedMap`：
  - 输出中 `api_key` 字段被替换为 `********`；
  - 但 `proxy_server` 中的密码、`url` 查询参数值、`crawler.cookies` 的值全部原样保留，测试按预期失败。
  该函数只被 `PresetConvertHandler` 使用（`grep redactConfig go/internal/httpsrv` 仅指向该文件），因此漏洞可经 HTTP 直接触发。
- **修复方向**：删除 `httpsrv` 内的重复脱敏实现，改用 `presets` 包的 `redactConfig`/`redactURL`（需导出或在 httpsrv 实现同样的 `inherited` + URL 规则），并给 `POST /api/presets/convert` 的 operator 路径增加与 `tests/test_config_access.py` 同等的断言（含继承的全局配置与嵌套 cookies）。

### F3（Medium，Python 栈）图片重试/补图下载缺少公网地址校验，可被用于 SSRF

- **位置**：
  - `javsp_web/tasks.py:3255-3282`（`_download_retry_image`：只检查 `http://`/`https://` 前缀，随后 `requests.get(url, ..., proxies=proxies)`，未调用任何私网/回环过滤，默认 `allow_redirects=True`）
  - `javsp_web/artwork_repair.py:74,83`（封面与剧照补齐直接使用 `_pick_retry_cover` / `_download_retry_image`）
  - `javsp_web/tasks.py:3978-4025,4060-4082`（`_retry_task_images` 使用任务 `image_sources.cover_urls/preview_pics` 进入 `_pick_retry_cover`/`_download_retry_image`；入口 `POST /api/tasks/{task_id}/images/retry` 为 `current_user`，见 `javsp_web/server.py:3000-3006` 与 Go `go/internal/httpsrv/routes_table.go`）
  - 对照已实现但未用于该路径的防护：`javsp_web/tasks.py:3336-3390`（`_is_public_image_url` 拒绝非全局 IP 含回环/私网/link-local；`_request_public_image` 每跳校验、`allow_redirects=False`，目前仅用于 Google 候选封面）
  - Go 对应路径已防护：`go/internal/artwork/retry.go:100-116` 调用 `fetchPublicImage`；`go/internal/artwork/httpfetch.go:30-100` 逐跳校验公网地址并禁止自动重定向。
- **触发条件**：任务记录中的 `image_sources.cover_urls` / `preview_pics`（或修复计划中的 `artwork.cover_urls` / `preview_pics`）包含任意 `http(s)://` URL。这些 URL 来自抓取器对远端页面的解析结果（`JAVSP_PROGRESS image_sources` 事件，`javsp_web/tasks.py:485-491,711-724`），可由不可信来源页面内容或恶意镜像/自定义源影响；随后由已登录用户调用图片重试，或由智能补图流程自动执行。校验缺失使 `http://127.0.0.1:<port>/...`、`http://169.254.169.254/...`、内网服务及 30x 重定向目标均可被服务端 GET。
- **影响**：服务器侧请求可抵达仅本机/内网可达的服务（管理接口、云元数据、NAS 内部 HTTP 等）；可读取响应并作为图片/错误文本/任务日志间接回显（内容需过图片解码时会失败，但请求本身与状态/时序副作用已发生；若目标返回小图片则可写入媒体目录）。
- **验证 [已复现]**：隔离进程中 monkeypatch `tasks.requests.get` 记录参数，调用 `_download_retry_image("http://127.0.0.1:18080/internal.png", tmp_path)`：
  - 观察 `requests.get` 被以回环 URL 调用，`allow_redirects` 使用默认值（True）；
  - 同一进程 `tasks._is_public_image_url("http://127.0.0.1:18080/internal.png", {})` 返回 `False`，证明防护函数存在但未接入重试路径。
- **修复方向**：让 `_download_retry_image` 复用 `_request_public_image`（公网 IP 校验 + 每跳重定向校验 + 大小/类型限制），或在下载前后做相同校验；补单测覆盖回环、私网、link-local、重定向到私网。另可对抓取结果进入 `image_sources` 前做 URL 归一化与合法性过滤，并限制可下载主机白名单。

### F4（Medium）含凭据的数据文件默认以 0644 写入 data 目录（本地同机/共享卷可读）

- **位置（Python）**：
  - `javsp_web/storage.py:50-54`（`_write_json` 用 `write_text`/`replace`，未设置权限；同文件 `:23-39` 定义 `CONFIG_FILE`/`USERS_FILE`/`PRESETS_FILE`/`COOKIECLOUD_FILE` 等）
  - `javsp_web/storage.py:80-93,207,236,254`（`users.json`：PBKDF2 密码哈希、`user_id/auth_version`、`comment_token` 评论会话令牌）
  - `javsp_web/storage.py:361-365`（`config.yml`：全局代理凭据、翻译 API Key、crawler cookies 等）
  - `javsp_web/storage.py:410-416`（`presets.json` 同含上述秘密）；`:482/495/724`（`qbittorrent.json` 下载器凭据、`media-servers.json` 媒体服务器 API Key）
  - `javsp_web/storage.py:727-768`（`cookiecloud.json` 保存 CookieCloud 密码；经 `_write_json` 落盘 0644）
  - `javsp_web/tasks.py:1799-1810`（`task-config/<task_id>.yml` 任务配置快照，含完整预设配置，`write_text` 默认 0644）
  - `javsp_web/tasks.py:3021-3029,3823-3826`（`task-cookiecloud/<task_id>.json` 保存全部站点 CookieCloud Cookie，`write_text` 默认 0644；仅任务结束时删除，异常退出可留存）
- **位置（Go）**：
  - `go/internal/httpsrv/auth.go:444-457`（`users.json` 临时文件 `0o644` 后 rename）
  - `go/internal/sidecar/settings.go:38,65,106`（`config.yml`/`presets.json` `0o644`）；`go/internal/httpsrv/config_handlers.go:78-86`（`config.yml` `0o644`）；`go/internal/tasks/taskconfig.go:640-645`（task-config 快照 `0o644`）
  - 对照已有正确做法：`go/internal/dlmgr/service.go:145,260,312`（`download-manager*.json` 0600）、`go/internal/sidecar/cookiecloud.go:531-542`（task Cookie 快照 0600）、`go/internal/fnos/config.go:427-475`（fnos_bridge.json 0600）、Go `cookiecloud.json` 0600（`sidecar/settings.go:285`）。
- **触发条件**：以 Unix 默认 umask 022（常见）运行，且 data 目录被挂载/共享给同机其他用户或其他容器（compose 使用 `./data:/app/data`，fnOS 宿主机目录常为共享卷）。任意能读取 `/app/data` 的本地主体即可读取；不需要应用账号。
- **影响**：读取上述文件即可获得代理/翻译/CookieCloud/媒体服务器/下载器凭据、用户密码哈希与评论会话 cookie、任务 CookieCloud 全量 Cookie；其中 CookieCloud 与评论 token 可直接用于冒用外部站点会话。
- **证据缺口**：本机为 Windows，未对 Unix 权限位做实机测量；结论由写入调用（无 chmod、常规 umask 022）与既有 0600 文件对比得出；建议在 Linux 用 `stat.S_IMODE` 单测固化 `users.json`/`config.yml`/`presets.json`/`cookiecloud.json`/`task-cookiecloud/*` 及 Go 对应文件为 0600、data 目录 0700。
- **修复方向**：统一敏感文件写入器（`mkstemp`/`O_EXCL` + `chmod 0600` + 原子替换；目录 0700）。Python `_write_json` 增加私有权限；`tasks.py` 的 task-config 与 cookie 快照改 0600 并在生成后立即限权；Go 将 `auth.go`/`settings.go`/`config_handlers.go`/`taskconfig.go` 的 0644 改为 0600。CookieCloud 并发任务快照改为仅存当前任务所需域名或短时内存/匿名管道。

### F5（Low/Medium，Python 与 Go 同构）operator 可读取 fnOS 同步配置中的代理凭据（`/api/fnos-bridge/config`、`/api/fnos-bridge/status`）

- **位置**：
  - Python `javsp_web/fnos_bridge_api.py:137-150`（GET/PUT 均为 `current_user`；返回 `settings.to_dict()`）；`javsp_web/fnos_bridge/manager.py:121-151`（`status()` 直接带 `settings.to_dict()`，`proxy` 在 `:139`）
  - Go `go/internal/wire/routes.go:1154-1159`（`fnosConfigPayload` 直接返回 `orderedStruct(settings)`）；`:1213-1271`（`fnosStatusHandler` 的 `settings` 同样未脱敏）；`go/internal/httpsrv/routes_table.go:109-110,122`（GET/PUT/status 均为 `AuthUser`）
  - `javsp_web/fnos_bridge/config.py:66-90,130-152`（`proxy` 字段可含 `http://user:pass@...`；`settings/bridge` 默认来自 `JAVSP_FNOS_PROXY`）
- **触发条件**：已配置带认证的 `fnos.proxy`/`JAVSP_FNOS_PROXY` 时，任意 operator 请求上述接口即可读到明文代理 URL；`PUT /api/fnos-bridge/config` 也允许 operator 修改这些路径/代理设置并触发 `POST /api/fnos-bridge/run`（前端 `FnosBridge` 仅对 tools/database 隐藏，设置表单对所有角色可见，需确认该角色策略是否确实允许）。
- **影响**：低权限账号获得代理凭据；若代理凭据被外泄可用于出站流量劫持/滥用。若角色策略本意仅管理员可改同步配置，则同时构成越权修改配置（operator → 管理员级设置）。
- **验证 [已复现，Python]**：隔离进程中以带认证的中性合成代理地址启动（如 `http://user:<DEMO-PASS>@proxy.invalid:8080`），operator 调用 `GET /api/fnos-bridge/config` 与 `/api/fnos-bridge/status`，两者响应均包含该合成代理密码（`settings.proxy`）。Go 同源路径为直接返回结构体，未做脱敏（源码确认）。
- **修复方向**：对非 admin 的 `settings.proxy` 做 userinfo 脱敏（复用 URL 脱敏规则），或把 fnOS 配置写入/读取按管理员权限收紧（若产品策略要求）；状态接口同样不应回显完整代理串。

### F6（Low）Go 复制/补演员 sidecar 将含凭据的 JSON 放入命令行参数

- **位置**：
  - `go/internal/taskscan/copy_task.go:414-445`（`fetchTaskCopy` 构造 `request`，含 `Set("network", network)` 与 `Set("engines", task["translation_engines"])`）；`:527-535`（`exec.CommandContext(ctx, s.pythonBin, "-c", copySidecarScript, payload)`，payload 作为 argv 传入）
  - `go/internal/taskscan/actor_backfill_task.go:368-397`（`request` 含 `network`）；`:451-458`（同样 argv 传入）
  - Python 栈同任务使用 `task["config_path"]` 文件路径，不把 secret 放 argv（`javsp_web/tasks.py:2977`）。
- **触发条件**：Go 栈执行 copy/actor_backfill 任务时（operator 可触发智能计划/补简介/补演员），同 PID 命名空间内的本地用户或进程监控可读取 `/proc/<pid>/cmdline`；若容器/宿主机共享 PID 或开启进程审计，即暴露 `network.proxy_server` 密码与翻译 API Key。
- **影响**：本地凭据泄露；与 F4 同属进程/文件层秘密暴露，但载体为 argv，且不依赖文件权限。
- **证据缺口**：未在 Linux PID 命名空间下实测 `/proc` 读取；由 `exec.CommandContext` argv 结构代码确认。Windows 无 `/proc`，但等价进程列举/ETW/任务管理器命令行可见。
- **修复方向**：通过 stdin、临时 0600 文件（或匿名管道）传递 JSON 请求，避免命令行携带秘密；同步在 Python sidecar 脚本读取方式调整。

### F7（Low）针对已知用户名的无认证登录锁定（每 5 分钟 10 次失败即可持续拒绝）

- **位置**：
  - Python `javsp_web/login_security.py:117-161`（`LoginLimiter`：`username` 维度 `username_limit=10`，与客户端 IP 独立；`attempt` 在 limits 超限时直接抛 429，正确密码也走同一限流）
  - Go `go/internal/httpsrv/auth.go:695-790`（`LoginLimiter` `UsernameLimit: 10, Window: 300`；`Attempt` 对 username 桶同样先拒绝再校验密码）
- **触发条件**：未认证攻击者知道/猜测存在用户名（默认安装为 `admin`，见 `storage.ensure_seed_data` 与 Go `ensureSeedLocked`），以任意 IP 连续提交 10 次错误密码；之后在 5 分钟窗口内该用户名所有登录（含正确密码）均返回 429。攻击者每 5 分钟补 10 次即可长期维持。另若部署在反代后面且未配置 `JAVSP_WEB_TRUSTED_PROXIES`，所有客户端共享代理 IP，同一攻击者可同时锁住其他账号（见 §5 L1）。
- **影响**：可用性/弱 DoS：管理员无法登录处理，且该限流键不与账号存在性区分。
- **验证 [已复现，Python]**：隔离进程 `TestClient(server.app)` 对 `username=admin` 发送 10 次错误密码（返回 401），第 11 次使用管理员正确密码返回 `429`（限流文案）。
- **修复方向**：将“用户名失败桶”按 `(username, client_ip)` 拆分，或对正确密码校验与错误失败使用不同窗口/指数退避；对同一 IP 的全局失败设置严格上限；管理员/本地回环可保留独立通道或验证码挑战。避免把“账户锁定”作为唯一防爆破手段。

---

## 4. 验证记录（本机最小复现）

未修改产品代码；临时脚本/测试均在本机隔离临时目录或 `C:/tmp` 外部目录，未写入仓库，未访问真实服务/NAS/凭据。

| 编号 | 命令/方法（摘要） | 结果 |
|---|---|---|
| F1 | `python` + `TestClient(server.app)`，临时 `JAVSP_WEB_DATA_DIR`，operator dependency override；插入按 `_make_copy_task` 结构构造的 `copy` 任务（中性 `proxy`/`api_key`），比较 `/api/presets` 与 `/api/tasks/{id}` | `/api/presets` 不含合成秘密；`/api/tasks/{id}` 200 且包含 `network.proxy_server`（含 `user:pass`）与 `translation_engines[0].api_key` |
| F2 | 外部 `-overlay` 临时 Go 测试 `TestAuditRedactSecretURL`（`go test -vet=off -overlay ... ./internal/httpsrv`）调用包内 `redactConfig` | 输出保留 `proxy_server` userinfo 密码、URL 查询 `api_key`、`crawler.cookies.javdb` 值；`api_key` 字段本身被掩码；测试失败确认缺陷 |
| F3 | `python` monkeypatch `javsp_web.tasks.requests.get` 后调用 `_download_retry_image("http://127.0.0.1:18080/...")` | `requests.get` 以回环地址被调用且默认跟随重定向；`_is_public_image_url` 对同一 URL 返回 False |
| F5 | `python` + `TestClient`，`JAVSP_FNOS_PROXY` 设为合成带密码代理，以 operator 请求 `/api/fnos-bridge/config`、`/api/fnos-bridge/status` | 两响应均包含合成代理密码（`settings.proxy`） |
| F7 | `python` + `TestClient`，对 `admin` 连续 10 次错误密码后提交正确密码 | 前 10 次 401，随后 429 |
| F4/F6 | 源码走查 + 临时文件写入路径核对（Windows 主机无法实测 Unix 0644/PID 命名空间 argv） | 标注证据缺口；建议 Linux 回归测试验证 `stat.S_IMODE` 与 `/proc` 可见性 |

---

## 5. 待验证项 / 线索（不当作已证实发现）

1. **L1 反代下 `X-Real-IP` / `X-Forwarded-For` 信任语义（需部署核实）**：`javsp_web/login_security.py:37-72` 与 `go/internal/httpsrv/auth.go:900-935` 仅在 peer 属于 `JAVSP_WEB_TRUSTED_PROXIES` 时信任 `X-Real-IP`（单条）或最右不可信 XFF。若实际反代只追加 XFF 而不覆盖/清理客户端自带的 `X-Real-IP`，攻击者可自带 `X-Real-IP` 绕过 IP 限流，并用随机值制造 `AuthRuntime.failures`/限流桶增长（Python `max_keys=4096` 满后拒绝新登录）。若反代未配置为 trusted proxy，则所有请求共享反代 IP（F7 影响放大）。需核查 `JAVSP_WEB_TRUSTED_PROXIES` 配置、反代是否覆盖 `X-Real-IP`/`X-Forwarded-For`，并在隔离环境用两条请求验证。
2. **L2 公网图片校验的 DNS 重绑定 TOCTOU**：`javsp_web/tasks.py:3336-3390` 与 `go/internal/artwork/httpfetch.go:80-140` 先解析域名判断是否公网，再交给 `requests`/`net/http` 二次解析连接；未固定解析 IP。若用户可选图片 URL 的域名由攻击者控制（Google 图片候选/远程抓取结果），可先返回公网再重绑定到内网。F3 修复时可一并固定 IP 或使用受控 dialer 校验实际对端地址。
3. **L3 上传/多部分请求的磁盘/内存消耗**：Go `artwork/covercandidates.go:642-655` 的 `r.ParseMultipartForm(limit+1)` 在读取 `FormFile` 前会先把大文件落临时盘；Python FastAPI `UploadFile` 在处理器读 `await file.read(16MiB+1)` 前已由 Starlette 多部分解析器 spool 到磁盘；服务层未见全局请求体大小上限/配额。已登录低权限账号可用超大请求填满 `/tmp` 或磁盘。需确认部署是否有反代请求体上限；若没有，建议加 `MaxBytesReader`/上传配额与临时文件清理。
4. **L4 会话 Cookie 与默认口令**：HTTP 部署下 session cookie 无 `Secure`（`auth.go:1060-1077`、`auth.py:26-28`），LAN 抓包可重放 12 小时会话；默认 data 目录为空时会生成 `admin/admin`（`storage.py:78-84`、`auth.go:466-478`）且未强制首次改密。属于部署/初始化 hardening，未作为漏洞单独计分。
5. **L5 fnOS 配置/角色边界确认**：`PUT /api/fnos-bridge/config` 与 `POST /api/fnos-bridge/run` 为 `AuthUser`（`routes_table.go:110,120`；`fnos_bridge_api.py:95-150`），operator 可改 `trim_db`/`trim_img_dir`/媒体目录并触发数据库写入流程。前端同步设置表单对非管理员可见，可能是有意授权；若产品策略是仅管理员管理同步，则应改为 `AuthAdmin`（并保留只读 status）。需产品确认后再定级。
6. **L6 任务输入目录不限制媒体根**：`POST /api/tasks`/`/api/tasks/plan` 接受任意存在的 `input_directory`（`tasks.py:1813-1837`、Go `taskscan/scan.go:279-380` 仅做存在/文件名/大小校验），operator 可扫描容器内任意目录并在任务详情/计划里看到路径与视频文件名；后续 `PATCH metadata` + `apply_to_folder=true` 可在该目录写 `movie.nfo`、封面编辑可在该目录写图片（固定/随机文件名）。若角色模型不允许操作任意容器目录，这是边界问题；需确认 NAS 部署是否以媒体挂载隔离以及 operator 的预期权限。未发现可覆盖任意已有非 NFO/图片文件或逃逸到根文件系统的证据。
7. **L7 其他 Go/Python 行为差异**：Go `httpsrv` 的 `redactConfig` 之外，Go 侧还存在若干已由 189 审计记录的 minimal/parity 差异（如部分诊断/插件路由）；本次未把所有业务 parity 差异逐一复核为安全问题，仅关注可导致越权/泄露/SSRF 的路径。

---

## 6. 覆盖范围与未覆盖项

- **主要阅读**：
  - Go：`go/main.go`、`go/internal/wire/{app,routes,serve,detail,adapters}.go`、`go/internal/httpsrv/{routes_table,auth,server,static,config_handlers,read_handlers,handlers_parts}.go`、`go/internal/dlmgr/{routes,pair,client,linkeddir,scrape,types,service}.go`、`go/internal/crawlerconfig/{routes,handlers,test,store}.go`、`go/internal/fnosdb/{routes,database}.go`、`go/internal/fnos/{config,refresh}.go`、`go/internal/taskscan/{routes,scan,gap,copy_task,actor_backfill_task,app_update,updater}.go`、`go/internal/artwork/{routes,covercandidates,retry,httpfetch,paths,metadata,playback}.go`、`go/internal/presets/{public,routes}.go`、`go/internal/pathbrowse/*`、`go/internal/sidecar/{cookiecloud,settings,config,novnc,manual_browser,extension,ai,bridge_manager}.go`、`go/internal/fnosdb` 路由/DB 片段、`go/internal/tasks/{store,taskconfig,tasklogs,queue,detail}.go` 片段、`go/internal/browser/{manager,proc_linux,release}.go` 关键片段。
  - Python：`javsp_web/server.py`（路由/认证/配置/预设/任务/头像/路径/下载/权限相关段）、`auth.py`、`login_security.py`、`storage.py`、`tasks.py`（任务创建/快照/复制/重试/图片/日志/还原/清理）、`task_store.py`、`task_logs.py`、`movie_copy.py`、`movie_copy_api.py`、`copy_translate.py`、`copy_crawlers.py`、`cookiecloud.py`、`discovery.py`、`discovery_api.py`、`flaresolverr_api.py`、`manual_browser_api.py`、`extension_api.py`、`image_search_api.py`、`path_browse.py`、`fnos_bridge/{config,manager,database,database_delete,playback,refresh,images,runner}.py`、`sakura_install.py`/`sakura_host.py` 关键段、`app_update.py`/`updater.py`、`subtests`/`source_health.py` 部分、`vendor/JavSP/javsp/web/missavfix.py`、`vendor/JavSP/javsp/{cookiecloud,flaresolverr}.py` 与 `web/base.py`。
  - 文档：`docs/reports/241-javsp-link-pairing.md`、`269-missav-crawler.md`、`268-jabusfix-flaresolverr.md`、`189-full-route-audit.md`（鉴权核对部分）、`下载管理联动使用说明.md`、`tests/test_config_access.py`（F03 不变式）。
- **未覆盖/残余风险**：
  - 前端 React 全量（仅对 `dangerouslySetInnerHTML`/HTML 注入/危险链接做 grep；`AssistantMarkdown` 仅管理员）；浏览器端 XSS/CSRF 场景未逐页走查。
  - `vendor/JavSP` 全部爬虫解析器、`javsp_web` 全部辅助模块（如翻译、字幕、Sakura 插件市场全链路、AI 工具/搜索）、`go/internal/{aichat,imagesearch,mediaservers,downloaders,memmon,javranking,verif,discovery}` 的完整语义未逐一通读。
  - 实际部署：反代/`JAVSP_WEB_TRUSTED_PROXIES`、TLS 终止、容器/PID 命名空间与挂载权限、umask、NAS 共享 ACL、`JAVSP_FNOS_PROXY`/CookieCloud/Guangyapan 真实配置。
  - 全量 Go/Python 测试与依赖漏洞扫描（OSV/npm/pip/go advisories）未执行；Windows 本机无法验证 Unix 文件模式与 `/proc`。
  - 自动升级 ZIP/FPK 包校验、Docker 镜像构建、CI 发布权限、打包脚本未做完整供应链审计。
  - 未做真实攻击/并发 DoS/模糊测试；F3/F6/F7 的实际可利用性依赖上游页面可控性、本地 PID/共享卷权限或部署配置，已在对应条目注明。

---

## 7. 结论与优先修复顺序

1. **先修 F1/F2（凭据泄露）**：任务详情和 Go 的 preset convert 都会把明确要求对 operator 脱敏的密钥返回；建议统一一个服务端脱敏/字段白名单实现，并增加 operator 角色回归测试（同时覆盖 Python 与 Go）。
2. **修 F3（Python 图片重试 SSRF）**：复用现有 `_request_public_image` 防护并加测试；复核所有 `image_sources` / 抓取图片 URL 入口。
3. **修 F4/F6（本地持久化与 argv 凭据）**：统一 0600/0700 写入器；sidecar 改 stdin/临时文件传参。
4. **修 F5/F7 与确认 L1/L5/L6**：对 fnOS 配置与登录限流做角色/脱敏确认，结合部署反代行为验证；L3/L2 视暴露面排期。
5. 本轮仅产出报告，未修改产品代码、未 push、未部署；报告中所有测试值均为中性合成值，未包含真实标题/番号/凭据/令牌/生产日志。
