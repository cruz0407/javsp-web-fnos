# 268 jabusfix 关闭 FlareSolverr 后仍显示 FlareSolverr 错误排查

- 日期：2026-12-26
- 基线：`origin/main @ 89f50067699c2ae218dd95cdd4f49de5ac2742f2`（工作区独立分支）
- 范围：只读核对代码，未连接真实站点、生产 NAS 或生产容器；本地修改 vendor/JavSP 与离线测试。

## 结论

**根因已确认：jabusfix 本身不依赖 FlareSolverr；截图里的 “FlareSolverr 连接失败、超时或响应无效；请检查配套容器、地址与 Docker 网络” 来自 Web 面板人工验证（manual browser）内部回环调用被错误套用了 FlareSolverr 的错误文案。**

现场预设和任务快照均是 `flaresolverr_enabled: false`、`manual_browser_enabled: true`。在该组合下：

1. `jabusfix` 创建 `Request(use_scraper=True)`（`vendor/JavSP/javsp/web/jabusfix.py:33`），由公共 `Request.get` 发起 direct/mirror/CookieCloud 请求（`vendor/JavSP/javsp/web/base.py:93-106`）。
2. 响应被识别为 Cloudflare/站点挑战后进入 `fallback`（`vendor/JavSP/javsp/flaresolverr.py:242-255`）。`flaresolverr_enabled` 使用严格 `is True` 判断，生产值 `false` 时**不会**调用 `solve`、不会读取 `flaresolverr_url`、不会执行健康检查；由于 `manual_browser_enabled=true`，直接进入 `manual_solve`。
3. 修改前 `manual_solve` 复用共用函数 `_service_call` 向本机 Web 面板的内部人工验证接口发请求（旧 `flaresolverr.py:246-253`），而 `_service_call` 在连接失败/超时/响应不是 JSON 对象时固定抛出 FlareSolverr 文案（旧 `flaresolverr.py:131-132`）；HTTP 非 200 时 `_service_error` 也固定写 “FlareSolverr 服务 HTTP …”（旧 `flaresolverr.py:114`），并且只读取 `message`，不读取 Web 内部接口实际返回的 `detail`。
4. 因此一旦人工验证窗口未完成/内部接口超时或不可达，`jabusfix` 的真实人工验证失败被显示成 FlareSolverr 错误。离线用 `bounded_request` 抛出 `requests.Timeout` 复现，修改前得到完全一致的错误文本；修改后变为“人工验证服务连接失败、超时或响应无效；请检查 Web 面板的人工验证窗口或稍后重试”。

补充核对：

- `vendor/JavSP/javsp/web/base.py:103` / `:153` 在所有 GET 出口统一调用 `browser_fallback`，`flaresolverr_enabled` 关闭时不会走自动 solver。
- `go/internal/presets/flaresolverr.go:38-56` 同一句文案只用于“预设网络 → FlareSolverr 联通测试”接口（`/api/presets/network/flaresolverr-test`），不是任务运行时刮削调用；`go/internal/presets/presets_test.go:847` 也固定该接口文本，因此保留未改。
- `Cfg()` 通过 `-c <config_path>` 读取任务快照（`vendor/JavSP/javsp/config.py:397-409`），容器环境仅 `FLARESOLVERR_URL`，不会覆盖 `JAVSP_NETWORK`；任务 `config_path` 中的 network 值就是运行时唯一来源，没有发现旧预设/旧配置覆盖的证据。
- `javlibfix` 在 `flaresolverr_enabled=false` 时同样不会调用 FlareSolverr。它日志中的 CF 挑战/skipped 是直连挑战未被人工接管时的正常“站点挑战”结果，不是 FlareSolverr 容器报错。
- `go/internal/wire/app.go`、`go/internal/sidecar/manual_browser.go` 的 manual browser scope 与 FlareSolverr 配置是分开的；任务 env 注入人工验证 token/URL 不代表会调用 FlareSolverr。
- `javsp_web/health_probe.py:94`、`javsp_web/source_health.py:573` 与 Go 探活预算均只在 `flaresolverr_enabled is True` 时计算 FlareSolverr 等待，不会因关闭开关而触发 solver。

## 修复

文件：`vendor/JavSP/javsp/flaresolverr.py`

1. `_service_call` / `_service_error` 增加 `service` 参数：
   - 默认 `flaresolverr`：原有 `solve` / `health` 的错误文案与行为保持不变。
   - `manual_solve` 的 fetch/result 内部调用显式传 `service='manual'`，任何连接失败/超时/无效响应都输出独立的人工验证文案，不再出现 FlareSolverr。
2. 人工验证内部接口非 200 时优先读取并清理 Web 返回的 `detail`（去控制字符、隐藏 URL 与 token/cookie/session/password 等键值，截断 160 字符），保留如“人工验证浏览器不可用”“人工验证任务令牌已失效”等可操作错误；无 detail 时按状态码给出 401/403、404、503 等独立说明。
3. 保持 `fallback` 的严格 `is True` 判断不变：关闭或非 bool truthy 值（字符串、数字、字典）都不会调用 solver、不会读取 FlareSolverr URL 或 health；开启时原有 solve 与 manual 回退顺序不变。
4. 保留 direct/mirror/CookieCloud、人工验证、SiteBlocked/BrowserChallengeError 语义；不绕过任何挑战。

测试文件：`tests/test_flaresolverr.py`

新增覆盖：

- `flaresolverr_enabled=false`（含 `'true'`、`1`、字典等非 bool truthy 值）时，挑战响应不调用 `solve`、`service_url`、`health`，返回原响应；`manual_browser_enabled` 同步为 false/非 bool 时也不误入人工验证。
- `Request.get` 与 `request_get` 入口在 `flaresolverr_enabled=false`、`manual_browser_enabled=true` 时只走人工验证，不触碰 solver。
- 人工验证内部接口超时、非 JSON 响应、503/403/400 detail 均输出“人工验证服务…”且不含 `FlareSolverr`，并验证 URL/凭据会被脱敏。
- FlareSolverr 自身超时仍保留原 `FlareSolverr` 文案。
- 缺少新字段的旧 `Network` 配置解析为 `flaresolverr_enabled=false`、`manual_browser_enabled=false`，挑战响应直接返回，兼容旧任务快照。

## 测试结果

在本机工作区执行（无真实站点/生产 NAS 访问）：

- `python -m pytest -q tests/test_flaresolverr.py` → `22 passed, 4 subtests passed`
- `python -m pytest -q tests/test_manual_verification_deferral.py tests/test_javlib_paired.py tests/test_javdb_paired.py tests/test_copy_concurrency.py` → `23 passed, 2 subtests passed`
- `python -m pytest -q tests/test_official_crawlers.py tests/test_vendor_loading.py tests/test_config_access.py tests/test_same_site_crawlers.py tests/test_core_crawler_deadline.py` → `84 passed, 12 subtests passed`
- `PYTHONIOENCODING=utf-8 python -m pytest -q tests/test_source_health.py::ChannelHealthStateTests::test_probe_subprocess_emits_a_result` → `1 passed`（未设置 `PYTHONIOENCODING` 时该测试因 Windows 控制台编码导致中文断言失败，与本次改动无关）
- 额外运行 `tests/test_source_health.py` + `tests/test_flaresolverr_api.py`：`45 passed, 5 subtests passed, 1 failed`（即上面同一控制台编码用例，设置 UTF-8 后通过）
- 额外运行 `tests/test_manual_browser.py`：`1 failed` 于 `test_redirect_to_a_different_host_is_never_returned_as_target_content`（`self.drivers[0]` 为空，环境无 driver 夹具/时序问题；本次未修改该模块）。其余 `test_manual_browser.py`、`test_manual_browser_api.py` 通过。
- Go 测试：本机环境未安装 `go`（`go: command not found`），未执行 Go 单测；本次未修改 Go 代码，相关 Go 逻辑只读核对。

## 用户侧建议

1. 预设“网络”中关闭 FlareSolverr 后，`jabusfix` 会走直连/配置镜像/CookieCloud；如果同时打开“允许人工验证”，遇到站点挑战会在 Web 面板开启人工验证窗口，而不是连接 FlareSolverr 容器。无需启动 FlareSolverr 即可运行这两个来源。
2. 若不需要人工接管，可在预设关闭“允许人工验证”，此时挑战会以站点自身的 `SiteBlocked`/CF 挑战错误结束后再走其他来源，不会冒充 FlareSolverr 错误。
3. 已入队任务使用创建时的 `data/task-config/<task_id>.yml` 快照；修改预设后请重新创建任务，或核对任务详情中的 `config_path` / `network` 值。
4. 更新镜像后如渠道健康页仍保留旧任务写入的历史错误/熔断原因，可在渠道健康页重置对应来源再跑一次；新日志会明确区分“人工验证服务…”与 FlareSolverr。

## 未验证项

- 未访问真实 JavBus/JavLibrary 站点、生产 NAS、生产容器或真实 Cloudflare 挑战。
- 未做真实 Chromium/noVNC 人工验证端到端与 Docker 镜像构建验证。
- 未运行 Go 单测（本机无 Go 工具链）。
- 未修改前端 UI；本次通过独立错误文案消除误判，任务/日志尚未额外输出 network 摘要字段（如需可在后续 UI 迭代加）。
