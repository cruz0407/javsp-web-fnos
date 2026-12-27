# 281 · MissAV 内置来源仅使用 CookieCloud

## 证据和边界

已 fetch，独立工作树 HEAD 和 origin/main 均为 `7df9a8e7`。截图第 4 项内置版本 `0c87622f2812` 与该基线 `vendor/JavSP/javsp/web/missavfix.py` 的 Git 文件内容 SHA-256 前 12 位完全一致，不能据此认定是旧镜像。269 引入的脚本已有按域 Cookie，但直接取 `cookie_entries_for_url`，未按 273 公共策略检查过期、路径、Secure 等元数据，且允许脚本 Cookie 覆盖。274 报告当时未发现同名自定义覆盖，不代表当前生产状态。280 的发现页确认机制不控制这个 Python 脚本。

旧脚本 `_request_candidate` 可复用已验证的人工会话；否则镜像未成功且遇到挑战时，`_fetch_detail` 仅凭任一浏览器开关就调用 `fallback`。`javsp/flaresolverr.py:239–255,310–315` 两条路径均可进 `manual_solve`；截图文案对应同文件第 148 行人工服务调用失败，不是解析器或无简介产生。按反馈的预设（人工开、FlareSolverr 关），无需既有会话就能在挑战后触发人工服务。离线测试证实旧分支可达，不能确定现场走了哪一个入口、页面是否确实被挑战或服务失败的具体原因。未连接生产、真实站点、凭据或真实库，不能判断当前镜像、覆盖、同步状态、UA/IP 或有效期。

## 改动与错误语义

- `go/internal/wire/app.go:953–954` 写入任务快照环境变量 `JAVSP_COOKIECLOUD_FILE`，`go/internal/taskscan/copy_task.go:452` 将任务环境传给文案进程。未改任务或预设。
- `vendor/JavSP/javsp/web/missavfix.py:57,125–155` 沿用固定 UA、语言头、代理和请求预算。配置入口优先，再去重尝试 live、ws；仅允许这两个域及子域，最多跟随四跳，每跳关闭自动跳转并重新选取快照，不合并脚本 Cookie。与 jabusfix/javdbfix 一样仅用 CookieCloud，但保留本脚本的域限制与错误分类，不采用 javlibfix 的人工选项。公共 `javsp/cookiecloud.py:107–140` 校验作用域和过期时间，丢弃 `_cfuvid`、`__cf_chl*`，按透传开关处理 `cf_clearance`、`__cf_bm`。
- `missavfix.py:361–373,381–477` 挑战按实际最后一跳的主机与发送时是否带有 clearance 记录，不保留挑战正文；区分透传关闭、缺失/已过期或域路径不匹配、已发送仍遇挑战（核对 UA/IP）。仅有 `__cf_bm` 不视为已有 clearance。开关全开也不走人工或 FlareSolverr。保留全镜像未找到、编号不符、普通拒绝访问、限频、登录、超时、网络与解析错误的原有分类。挑战在健康检查为 `challenge_required`，文案链为 `blocked`。
- `missavfix.py:480–492` 和 `javsp_web/movie_copy.py:121,804` 保持原解析和合并语义：详情可返回标题、简介与横版 cover，不写剧照；文案只取简介，缺失为 `empty_plot`，可继续下一来源。别名、默认选择与来源顺序未改。

## 离线验证

`tests/test_missav_crawler.py:405,413` 与 `tests/test_missav_copy.py:184` 增加双开关、人工单开、重定向后真实域、过期与作用域、禁用透传、脚本 Cookie 隔离和脱敏断言。旧代码先出现 3 个预期失败。修改后执行：

`python -m pytest -q tests/test_missav*.py tests/test_movie_copy.py tests/test_copy_crawlers.py tests/test_cookiecloud_only.py --tb=no --disable-warnings`

95 passed，25 subtests passed；`git diff --check` 通过。编辑器 Pyright 未识别测试运行时加入的 vendor 路径，报告原有导入缺失；导入行未变，另用 `find_spec` 验证相关模块均可解析。Go 和前端无改动，未运行其测试。未实测站点、容器或生产任务。

## 维护者上线核对（未执行）

1. 只读核对实际容器镜像摘要、内置版本、来源选择和停用状态、`data/crawlers` 有无同名覆盖及核心是否配套；不要用单文件覆盖或修改生产数据来升级。通过正常发布流程构建并更新包含本提交与公共 CookieCloud 核心的完整镜像。
2. 刷新 Web 并重开预设，确认文案链顺序和 `missavfix` 为可用内置来源，新 Git 内容摘要前缀 `017995468450`（LF）；无需为该来源启用人工或 FlareSolverr。若仍显示旧版，先排查镜像、挂载和来源选择。
3. 在受权面板核对 CookieCloud 启用及同步结果、目标镜像域覆盖、有效期和透传策略（默认启用）；只看状态，不展示值。若需要，由用户在合法浏览器会话正常完成验证并重新同步，核对实际 UA 和代理出口是否一致。启动新任务获取新快照，分别复测单源及补简介；仍遇挑战时按脱敏提示排查，不绕过验证。

仅本地提交，未 push、未部署、未读写生产。
