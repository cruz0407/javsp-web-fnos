# 271 · 修复 270 审计：安全/防御性边界（F1-F7）

- 基线：`cruz0407/javsp-web-fnos`，`main = b7ea49b4`；独立 worktree；仅修改 JavSP；本地 commit，未 push/部署，未访问生产 NAS/真实库/凭据。
- 范围：按 `docs/reports/270-security-audit.md` 修复 F1-F7；所有测试均为中性合成 fixture，不涉及真实标题/番号/凭据/私有路径/生产日志。
- 工具链：Python 3.12.10 / pytest 9.2.0；Go 1.22.12（`C:/Users/CRUZ/go-sdk/go/bin/go.exe`）。

## 逐项修复

### F1（High）非管理员任务详情泄露预设网络/翻译凭据（Python + Go）

- Python：
  - `javsp_web/server.py:1764-1774`：`GET /api/tasks/{task_id}` 在 `local_preview.decorate` 之后，对非 `admin` 角色递归调用既有 `_redact_config`（键名敏感词 + URL userinfo/query + 嵌套继承）。
  - 任务持久化/worker 侧不改结构，copy/actor/repair/crawler_test 的 `network`、`translation_engines` 仍供 worker 使用；管理员响应保持原样。
  - 相关任务构造位置核对：`javsp_web/tasks.py:2315-2345`（copy）、`:2373-2390`（repair 合并 copy 字段）、`javsp_web/server.py:1528-1537`（crawler_test）。
- Go：
  - `go/internal/httpsrv/read_handlers.go:416-435`：`TaskDetailHandler` 对非 `admin` 角色调用 `redactConfig(item)`；保留 payload 中非敏感字段。
  - `go/internal/httpsrv/redact.go:1-112`：统一递归脱敏（与 Python `_redact_config`/`presets.redactConfig` 对齐，支持嵌套 `*OrderedMap`/列表与继承敏感状态、URL userinfo/查询参数）。
  - 任务来源位置核对：`go/internal/taskscan/gap.go:333-458`（copy/actor/repair 字段）、`go/internal/crawlerconfig/test.go:273-274`。
- 测试：
  - `tests/test_security_fixes_271.py:100-125`（operator 全任务类型脱敏 + 非敏感字段保留；admin 保留 worker 凭据）。
  - `go/internal/wire/security_271_test.go:15-88`（copy/actor_backfill/artwork_repair/crawler_test operator/admin 对比）。
- 未验证/兼容性：任务详情脱敏只作用于 HTTP 输出，worker 从任务记录读取秘密不变；如后续新增只读任务字段且键名命中敏感词，非管理员响应也会被掩码，需要按字段语义调整。

### F2（High，Go）`POST /api/presets/convert` 脱敏不完整

- `go/internal/httpsrv/config_handlers.go:75-79,203-223`：移除旧的仅按 key 名匹配的 `redactConfig`，改用新的完整递归实现；`PresetConvertHandler` 对非 admin 的 `merged`（含 `baseConfig()` 继承的 `data/config.yml`）统一脱敏。
- `go/internal/httpsrv/redact.go:18-112`：新增 URL userinfo/敏感查询参数脱敏、嵌套敏感容器继承（如 `crawler.cookies.*`、list 内敏感值），同时保留非敏感字段与类型。
- 测试：
  - `go/internal/httpsrv/security_271_test.go:13-76`（`redactConfig`/`RedactURL` 单元测试：userinfo、query、cookies 嵌套、继承列表、bool/空值/None）。
  - `go/internal/httpsrv/security_271_test.go:79-135`（operator/admin 双视角 `yaml` + `form` convert，响应无合成密钥；admin 仍可读）。
- 未验证/兼容性：Go `presets` 包保留自己的同规则实现以避开与 `httpsrv` 的 import cycle；`httpsrv` 与 `presets` 规则字符串需保持一致。

### F3（Medium，Python）图片重试/补图下载缺少公网地址校验（SSRF）

- `javsp_web/tasks.py:3255-3280`：`_download_retry_image` 改为复用 `_request_public_image`（公网 IP 校验 + 每跳校验重定向 + `allow_redirects=False` + 响应类型/大小/图片解码校验）。
- `javsp_web/tasks.py:3378-3416`：`_response_is_redirect` 显式识别 3xx（兼容 mock 响应），`_request_public_image` 新增可选 `stream/timeout/headers/with_cookies` 参数；重定向时关闭上一跳响应；保留 Google 候选/补图路径原有行为。
- 覆盖路径：`javsp_web/artwork_repair.py:74,83`、`javsp_web/tasks.py:3978-4090`（`_pick_retry_cover`/`_retry_task_images` 均经 `_download_retry_image`）。
- 测试：
  - `tests/test_security_fixes_271.py:156-190`：回环/私网/link-local/IPv6 本地地址不发起 `requests.get`；公网 302 重定向到私网在第二跳前阻断；公网图片下载仍成功且禁用自动重定向。
- 未验证/兼容性：DNS 重绑定 TOCTOU（L2）未在本项扩大处理（沿用既有 `_is_public_image_url` 语义与 Clash Fake-IP 豁免）；如部署要求更严格可在实际 dialer 层固定解析 IP。

### F4（Medium）含凭据数据文件默认 0644 → 0600

- Python：
  - `javsp_web/storage.py:51-68`：新增 `write_private_text`（`mkstemp` 0600 + `fsync` + `chmod` + `os.replace`，替换后再次 `chmod 0600`，异常清理临时文件）。
  - `javsp_web/storage.py:71-72,92-120,388-390`：`_write_json`（users/presets/qbittorrent/media-servers/cookiecloud 等）、`ensure_seed_data` 的 `config.yml`、`write_config` 全部走私有原子写；新建 `DATA_DIR`/`CUSTOM_CRAWLERS_DIR` 使用 0700。
  - `javsp_web/tasks.py:1808-1809,3026-3028,3836-3838`：`task-config/<id>.yml` 与 `task-cookiecloud/*` 快照使用私有原子写（目录创建 0700）。
  - `javsp_web/task_store.py:154-168,219-222,260-262`：`tasks.db` 及 `-wal/-shm/-journal`、旧 `tasks.pre-sqlite.json` 备份在连接/迁移后收紧为 0600（任务 payload 也含网络/翻译配置）。
- Go：
  - `go/internal/httpsrv/secure_file.go:10-53`：新增原子私有文件写器（0600 + fsync + chmod + rename）。
  - `go/internal/httpsrv/auth.go:443-449`：`users.json` 改 0600 原子写。
  - `go/internal/httpsrv/config_handlers.go:75-79`：`config.yml` 改 0600 原子写。
  - `go/internal/sidecar/settings.go:38,41,65,106`：`config.yml`/`presets.json` 改 0600。
  - `go/internal/tasks/taskconfig.go:637-649`：`task-config/<id>.yml` temp 文件 0600 + `Chmod(0600)` + 目录 0700。
  - `go/internal/sidecar/fsutil.go:12`：新建目录 0700。
- 测试：
  - `tests/test_security_fixes_271.py:195-233`（非 Windows：seed 文件、各 JSON 凭据文件、tasks.db、已 0644 文件替换后、任务快照/临时快照均 0600）。
  - `go/internal/httpsrv/security_271_test.go:138-175`、`go/internal/sidecar/settings_perm_test.go:10-35`、`go/internal/tasks/taskconfig_perm_test.go:10-29`（POSIX mode 0600；Windows 自动 skip）。
- 未验证/兼容性：本机为 Windows，Python/Go 的 POSIX `stat` 权限测试在 Windows 跳过；代码使用 `mkstemp`/`CreateTemp` + 显式 `chmod 0600` + 原子替换，Linux 下应由这些回归测试验证。已有文件在首次重写前仍保持旧权限（未在启动时批量 chmod，避免改动挂载卷 ACL）。

### F5（Low/Medium）`/api/fnos-bridge/config|status` operator 泄露 proxy 密码

- Python：
  - `javsp_web/fnos_bridge_api.py:18-56`：新增 `_redact_proxy_url`（userinfo/敏感 query）与 `_public_bridge_settings`（仅 admin 明文）。
  - `javsp_web/fnos_bridge_api.py:112-117,175-192`：GET config、PUT config、GET status 响应均对非 admin 脱敏 `settings.proxy`；保存/worker 实际配置仍保留完整值。
- Go：
  - `go/internal/wire/routes.go:1154-1166`：新增 `fnosSettingsPayload`，按角色（fail-closed）调用 `httpsrv.RedactURL` 脱敏 `settings.proxy`。
  - `go/internal/wire/routes.go:1168,1216,1269`：GET config、PUT config、GET status 统一使用该 helper。
- 测试：
  - `tests/test_fnos_bridge_api.py:101-139`（admin 写/读明文；operator GET config/status/PUT 响应无密码且显示 `********`；落盘仍保留完整代理）。
  - `go/internal/wire/security_271_test.go:91-155`（同上 Go 侧）。
- 未验证/兼容性：L5 中 operator 是否允许修改 fnOS 配置/触发同步的产品策略未改（仅脱敏凭据）；`preflight` 路径信息未变。

### F6（Low）Go copy/actor sidecar 将含凭据 JSON 放入 argv

- `go/internal/taskscan/copy_task.go:37-39,528-545`：sidecar 请求改为 stdin（UTF-8 二进制读取）；`execCopySidecar` 使用 `sidecarCommand`，argv 只有静态脚本。
- `go/internal/taskscan/actor_backfill_task.go:34-36,451-461`：同样改为 stdin 传递。
- 未写日志、未落临时文件；超时/输出解析路径不变。
- 测试：
  - `go/internal/taskscan/sidecar_payload_test.go:10-38`：构造含合成代理/翻译密钥的 payload，断言 `cmd.Args` 不含秘密、最后 argv 非 payload、stdin 内容精确等于 payload、脚本读取 stdin 且不读 `sys.argv[-1]`。
- 未验证/兼容性：Windows 本机未在 Linux `/proc/<pid>/cmdline` 实测，但密码已不在进程 argv；Python 侧读取 stdin 显式按 UTF-8 解码，兼容 Windows 管道与中文内容。

### F7（Low）已知用户名登录锁定 DoS

- Python `javsp_web/login_security.py:141-148`：用户名失败桶由全局 `username` 改为 `(client_ip, username)` 维度；保留每 IP 30 次上限与窗口退款/预占逻辑，避免一个来源地址锁死所有客户端的同名账号。
- Go `go/internal/httpsrv/auth.go:700-755`：`LoginLimiter.Attempt` 用户名桶 key 改为 `clientIP + "\x00" + username`，与 Python 语义一致。
- 测试：
  - `tests/test_login_security.py:45-65`：同一 IP 10 次失败后该 IP+账号 429（正确密码也预检拒绝），不同 IP 同账号仍可登录；多 IP 各失败不锁账号；原 IP 上限测试保持。
  - `tests/test_login_security.py:169-199`（调整并发预占测试为同一 IP，仍验证预占与窗口内不误放）。
  - `go/internal/httpsrv/auth_test.go:378-446`（同步更新新增锁桶隔离、IP 上限、预占/内存上限测试）。
- 未验证/兼容性：同一 NAT/IP 下正常用户连续输错 10 次仍会被该 IP+账号短暂限流（原有行为，未改）；分布式多 IP 撞库仍由每 IP 上限限制，若需账号维度更严格可后续按报告加入验证码/指数退避策略。

## 测试执行记录

- Python（全部通过，除下述基线既有失败）：
  - `python -m pytest tests/test_config_access.py tests/test_login_security.py tests/test_auth_sessions.py tests/test_fnos_bridge_api.py tests/test_security_fixes_271.py tests/test_placeholder_artwork.py tests/test_sakura_artwork.py tests/test_cover_edit.py -q` → 122 passed, 3 skipped；1 failed 为 `tests/test_sakura_artwork.py::test_core_cover_tries_primary_then_fallback_and_keeps_existing_file`，错误为 `NameError: name 'release_media_pages' is not defined`（vendor 测试夹具既有问题，与本次改动无关，未修改 vendor）。
  - `python -m pytest tests/test_task_store.py tests/test_smart_copy.py tests/test_movie_copy.py tests/test_copy_crawlers.py tests/test_daily_workflow.py tests/test_incremental.py -q` → 176 passed, 15 subtests passed。
  - `python -m pytest tests/test_manual_verification_task.py tests/test_manual_verification_binding.py tests/test_library_copy.py tests/test_scrape_copy.py tests/test_flaresolverr_api.py -q` → 72 passed。
  - `python -m pytest tests/test_task_store.py tests/test_fnos_bridge_api.py tests/test_security_fixes_271.py -q` → 82 passed, 3 skipped（F4 Windows skip）。
- Go（`go1.22.12`，全部通过）：
  - `go test ./internal/httpsrv ./internal/wire ./internal/tasks ./internal/taskscan ./internal/sidecar ./internal/presets -count=1` → 6 个包全部 ok。
  - 其中 POSIX 权限测试在 Windows 自动 skip（`TestCredentialFilesUsePrivateMode`/`TestConfigStoreCredentialFilesArePrivate`/`TestWriteTaskConfigFileIsPrivate`），需 Linux CI 复核。

## 共享文件与协调说明

- `javsp_web/tasks.py`（与其他 worker H1 共享）：本次仅改动以下最小 hunk，未动爬虫逻辑：
  - import 行新增 `write_private_text`（L31）
  - `_build_task_config` 私有写（L1808-1809）
  - CookieCloud 快照私有写（L3026-3028、L3836-3838）
  - `_download_retry_image` / `_request_public_image` / `_response_is_redirect`（L3255-3416）
- `go/internal/wire/app.go`：本次未修改（避免与逻辑 worker 冲突）；F5 仅改 `go/internal/wire/routes.go`。
- `go/internal/wire/routes.go`：F5 fnos settings 脱敏 helper 与三处调用（L1154-1166、L1168、L1216、L1269）。
- 其他安全修复文件：`javsp_web/server.py`、`storage.py`、`task_store.py`、`fnos_bridge_api.py`、`login_security.py`、`go/internal/httpsrv/{redact.go,secure_file.go,read_handlers.go,config_handlers.go,auth.go}`、`go/internal/sidecar/{settings.go,fsutil.go}`、`go/internal/tasks/taskconfig.go`、`go/internal/taskscan/{copy_task.go,actor_backfill_task.go}`。
- 测试新增/更新：`tests/test_security_fixes_271.py`、`tests/test_fnos_bridge_api.py`、`tests/test_login_security.py`、`tests/test_placeholder_artwork.py`、`tests/test_sakura_artwork.py`、`go/internal/httpsrv/security_271_test.go`、`go/internal/wire/security_271_test.go`、`go/internal/taskscan/sidecar_payload_test.go`、`go/internal/{tasks,sidecar}/*_perm_test.go`。
- 未修改：`go/internal/dlmgr/**`、`go/internal/taskscan/**` 中除 copy/actor sidecar 传参外的逻辑、`frontend/**`、`vendor/**`、真实凭据/生产数据。
