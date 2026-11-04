# FlareSolverr 配套接入 Implementation Plan

> **For agentic workers:** Use superpowers:executing-plans to implement this plan task by task. 用户已指定采用推荐方案、一次性落地，轻量回归后提交仓库。

**Goal:** 将可选的 FlareSolverr 容器与预设网络设置、公共 GET 请求层及连接诊断接通。

**Architecture:** 在现有 Network 配置中加入启用、服务地址、浏览器超时及浏览器代理。共享请求层只有检测到明确 CF 挑战才调用浏览器服务，直接使用返回 HTML，不复制验证 Cookie 回 requests。使用临时浏览器会话，无持久会话清理负担；保持现有任务网络预算和取消边界。

**Tech Stack:** Python / requests / Pydantic / FastAPI / 原生 JavaScript / Docker Compose。

**Spec:** 本文件的设计约束；另一会话 javdbfix_v4.py 作为接口参考，不复制其全局抓取状态。

## 设计与自查

- 不修改三个已有 Compose 文件的默认运行行为，新增 `docker-compose.flaresolverr.yml`，通过 overlay 把服务接入现有默认网络，默认不发布 8191 端口。
- 正式刮削和爬虫测试使用相同预设网络配置；测试接口允许指定预设，否则使用默认配置，并对整体请求设置 80 秒预算。
- `Request.get()` 和 `request_get()` 共用兜底；普通成功、登录/年龄确认、一般 403、429 不触发浏览器。POST、HEAD、图片下载不额外调用浏览器服务。
- 明确 CF 响应最多兜底一次；返回仍是挑战、空响应、无效 solution、服务离线/超时均抛出可读错误，不输出响应原文、Cookie 值和代理凭据。
- Cookie 保留当前请求地址匹配的 CookieCloud 与爬虫显式数据，排除 CF 验证 Cookie，绑定原主机与路径；跨域重定向不能把原登录 Cookie 安装在目标域名，不把结果 Cookie 回灌全局请求。
- 服务 HTTP 请求禁用环境代理，浏览器代理独立配置且必须从浏览器容器可达；当前 request.get API 不支持认证代理，配置时明确拒绝凭据。配套服务默认日志级别 warning，避免上游 INFO 输出含 Cookie 的请求体。
- 浏览器单次超时默认 20 秒，范围 5–25 秒，给服务传输及既有 90 秒测试上限留余量。普通刮削总预算扩展两次浏览器调用的额度，内部不重置剩余预算。
- Web 的“测试浏览器服务”只证明接口可用，不声称能通过所有网站验证。默认关闭功能，已有配置仍可读取。

## Task 1: 核心 GET 兜底与模型

Files: `vendor/JavSP/javsp/flaresolverr.py`, `web/base.py`, `config.py`, `config.yml`, `__main__.py`, `tests/test_flaresolverr.py`。

- [x] 先写失败测试：普通响应不调用服务、明确挑战触发、登录 Cookie 过滤、直接解析 solver HTML、仍挑战/离线/429失败、预算限制、配置拒绝凭据与旧配置兼容。
- [x] 实现 `is_challenge(response)`、`solve(url, endpoint, timeout_seconds, browser_proxy, cookies)` 和 `fallback(response, url, network, cookies)`；构造标准 requests.Response 交给已有解析器。
- [x] GET 两个出口接入；正式抓取预算按启用状态增加，保持关闭时现有行为。
- [x] 定向测试通过后进入 API 和 Web 接入。

## Task 2: 预设、连接诊断与部署

Files: `javsp_web/flaresolverr_api.py`, `server.py`, `web/assets/app.js`, `docker-compose.flaresolverr.yml`, `README.md`, `tests/test_flaresolverr_api.py`, `tests/test_flaresolverr_client.cjs`。

- [x] 先写失败测试：管理员诊断、普通用户拒绝、健康响应校验、服务错误脱敏、预设选择及测试参数传递。
- [x] 网络表单提供全部字段、说明和测试按钮；测试未保存字段即可得到反馈。爬虫测试传递对应预设配置。
- [x] 新增 Compose overlay、NAS 部署步骤、已有自定义 v4 脚本兼容边界与实际访问失败排查。
- [x] 运行有限核心/API/前端回归，独立复核，记录没有执行真实 NAS/CF 端到端验证的限制。83 项 Python、11 项 Node、桌面/手机浏览器检查通过；复核四项发现均已闭环。

交付：提交推送 `refactor/media-workbench`，刷新交付归档，最终提交号以 Git 历史为准。
