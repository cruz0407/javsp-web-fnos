# 171-C：发现页人工验证后自动显示新榜单 — 隔离 Cookie 端到端验收

- 分支：`feat/171-C-cookie-e2e`（基线 `bc9cce4e81a14e62c819506005b4dae2c289ab7b`）
- 范围：隔离测试夹具、真实发现 UI / noVNC 验收、真实 Chromium 恢复回归、脱敏六步证据与冷暖/渲染耗时；未改产品主链路，未触碰 NAS/生产，未推 `main`/`latest`。
- 测试与夹具提交：`884b768c5b`（夹具/浏览器验收）、`dbb869a44b`（恢复与负例 UI）、`4872cb6d92`（重置恢复旧榜）、`b552d85778`（全量/部分轮次断言）、`5f56b6ee85`（容器 chromedriver 显式服务与当前验证态诊断）、`f625ab668b`（轮次/负例取最新验证记录）、`23eea41e42`（负例重试前最小化验证中心）。
- 本报告与脱敏证据随 docs 提交推送到同一 feature 分支（紧随测试提交 `23eea41e42`）。

## 1. 隔离测试与真实站点的边界

| 项 | 隔离验收（本次实际运行） | 真实站点（本次未完成） |
| --- | --- | --- |
| 来源站 | `tests/manual_acceptance_app.py` 本地 `127.0.0.1` 测试站，`javlibrary_top/monthly` 映射到 `/__cookie/rankings?mode=1&page=N` | 真实 `f101w.com` / `javlibrary.com` |
| 内容 | 预置旧完整榜 `OLD-001..025`；点击后本轮随机标记 `R<marker>-001..050`，DOM 为 JavLibrary 结构的本地合成页 | 现有只读探测仍为 403 challenge；本任务未绕过、未断言真实站点恢复成功 |
| Cookie | 仅 `POST /__cookie/accept`（管理页按钮点击）由服务端下发同站 `HttpOnly; SameSite=Lax; Path=/`；缺失/无效/过期/仍挑战一律 403 challenge | 未读取、未导出、未记录任何真实 Cookie/令牌/正文 |
| 操作 | 测试操作员点击 noVNC canvas 中心（Docker）或测试端 Selenium 点击夹具按钮（恢复用例）；产品/夹具不自动点击、不自动解题 | 未进行真人真实站点操作 |
| 运行环境 | 本报告“Docker”证据来自 GitHub Actions 内构建的 `javsp-web-fnos:verify` 镜像 + Chromium/Xvfb/x11vnc/noVNC；B1+B2 融合探针是 Windows 本机隔离进程，不是 Docker | 真实 NAS/外网站点均未用作验收替身 |

隔离站点只记录脱敏事件：`{page, cookie_state: missing|invalid|expired|valid, status, note, at_ms}`、点击次数、会话签发次数、本轮标记与缓存首条/计数；不写 Cookie 值、令牌、页面正文。`tests/test_cookie_e2e_fixture.py` 断言 `/__cookie/state` 序列化结果不含实际 HttpOnly Cookie 值、不含页面 DOM；浏览器证据 JSON 同样只含这些字段。

## 2. 夹具与测试

- `tests/manual_acceptance_app.py`
  - 增加 `/__cookie/rankings`（`mode=1&page=1|2` 有效会话返回 25+25 条本轮标记；第 3 页返回 200 空页终止 JavLibrary 分页；缺失/无效/过期/`still_challenge` 返回 403 challenge）、`POST /__cookie/accept`（服务端写同站 HttpOnly Cookie 后 303 回第 1 页）、`POST /__cookie/scenario`（normal/reject_cookie/expired_cookie/still_challenge/empty/connection_drop/expire_after_first/delay，`keep_sessions` 用于跨用户验证）、`GET /__cookie/state`（脱敏状态）。
  - 启动时预置可区分旧完整榜 `javlibrary_top:monthly`（`OLD-001..025`，timestamp 超 TTL 以触发挑战）；每次 reset 恢复旧榜，避免多轮/全量写入污染下一轮旧榜前提。
  - 增加第二条管理员 `accept-admin2` 供跨用户 Cookie 不串用检查。
- `tests/test_cookie_e2e_fixture.py`：纯 HTTP 夹具语义与脱敏断言（旧榜初始读取 403、点击前无 `Set-Cookie`、点击后 HttpOnly/SameSite/Lax、第 1/2 页解析 25+25、第 3 页空页、无效/过期/仍挑战 403、空页/第二页过期保留旧榜、跨页无会话 403、状态不泄漏 Cookie/正文）。
- `tests/cookie_e2e_browser.cjs`：Docker 内真实发现 UI + 人工验证中心 + noVNC canvas 点击验收；记录六步与冷暖/渲染耗时；断言普通发现 API、two-page full 50、DOM 第 1/2 页标记、验证提示清除、warm reload、验证后刷新。
- `tests/cookie_e2e_negative_browser.cjs`：Docker 真实 UI 负例（取消后旧榜保留且可重试、切榜后旧验证迟到不覆盖当前榜、空页失败保留旧榜并可重试成功）。
- `tests/test_cookie_e2e_recovery.py`：独立 pytest 进程 + 真实无头 Chromium + 真实 FastAPI 应用 + 本地测试站；覆盖无效/过期 Cookie、仍挑战、空页、连接中断、取消、延迟响应、跨用户 Cookie 隔离、切榜迟到与重试。仅在独立进程运行（需要独立临时数据目录）。
- `.github/workflows/docker-fnos.yml`：把 `test_cookie_e2e_fixture.py` 纳入容器内回归；新增独立恢复测试步骤、Docker 隔离 Cookie 正例与负例 UI 验收步骤。

## 3. 基线第一处断点（Docker 隔离真实 UI）

环境：`javsp-web-fnos:verify`（提交 `23eea41e42`，run `49346309186`；首次复现 `884b768c5b`/run `49337512028` 同一断点），`manual-accept` 容器 + Chromium/Xvfb/x11vnc/noVNC；操作员通过 noVNC canvas 中心点击测试站按钮。脱敏证据见 `C-evidence/baseline-docker-23eea41e.json`。

| 六步 | 结果 | 观测（脱敏） |
| --- | --- | --- |
| 1 人工完成 | 通过 | 点击后夹具 `clicks=1`，accept 197ms |
| 2 测试站确认同一浏览器后续请求带有效会话 | 通过 | 同浏览器后续 `page=1 cookie_state=valid status=200`，204ms；但无 page2 请求 |
| 3 原榜单响应有效 | 通过 | `page1 board 200`，verification `done` |
| 4 解析并写入本轮数据 | 通过（仅部分） | `first_page` 快照 25 条带本轮标记；完整榜仍 `OLD-001`/25 条（未覆盖） |
| 5 发现 API 返回对应版本 | **失败（第一处断点）** | 普通 `GET /api/discovery/rankings?source=javlibrary_top&period=monthly` 返回旧榜 25 条、`error_code=challenge`、`stale=true`；`/first-page` 仅快照带新标记，`complete` 仍旧 + challenge |
| 6 前端列表渲染本轮标记 | 通过（仅第 1 页） | 新标记可见，提示清除；第 2 页条目不可见 |

基线其余观测：

- 无 page2/page3 请求；`page2_valid_request=false`，`full_two_page_closure=false`。
- 验证后点击「更新榜单」：测试站只收到 `page=1 cookie_state=missing status=403`，新标记从页面消失（`after_verification_refresh_marker=false`）——验证完成即关闭会话/scope，有效期刷新无有效会话。
- 第 1 页快照可见约 1.6s（手动点击到新标记可见），但完整榜与普通发现 API 仍为旧榜；因此断点定在第 5 步，而不是前端完全没显示。

## 4. 负例与恢复覆盖

| 场景 | 覆盖测试 | 基线/恢复结果 | 旧榜保留与重试 |
| --- | --- | --- | --- |
| Cookie 无效（reject_cookie） | fixture + recovery 真实浏览器 | 403 challenge，无写入 | 旧 `OLD-001` 完整保留，取消/重试启动可继续 |
| Cookie 过期（expired_cookie / expire_after_first） | fixture + recovery 真实浏览器 | 403 challenge（含第二页过期） | 旧榜保留，重试入口可用 |
| 仍挑战（still_challenge） | fixture + recovery 真实浏览器 | 403 challenge，无新写入 | 旧榜保留，取消后可重试 |
| 空页 | fixture + recovery + Docker 负例 UI | 空页解析 `not_indexed` 失败；UI 保留旧榜并显示「重新验证」 | 重试成功后新标记渲染、提示清除 |
| 连接中断（connection_drop / connection refused） | recovery 真实浏览器 | 验证失败（`verify_failed`/`not_indexed` 范围内），无新写入 | 旧榜保留，可重试 |
| 取消 | recovery + Docker 负例 UI | 取消前点击与延迟响应后取消均 `cancelled`，无写入 | 旧榜保留，「人工接管验证」重试入口可见 |
| 跨用户 | recovery 真实浏览器（双管理员 + keep_sessions） | 管理员 1 完成后管理员 2 仍从无 Cookie 的 403 challenge 开始，`clicks=0`，无新写入 | 不串用管理员 1 的 HttpOnly 会话 |
| 切榜 | recovery + Docker 负例 UI | 等待期间切到 JavDB，旧 JavLibrary 结果迟到完成后 JavDB 仍 challenge 且不含旧榜标记 | 当前视图不被迟到结果覆盖 |
| 迟到响应 | recovery（delay + cancel）+ Docker 负例 UI（切榜后完成） | 取消/切榜后迟到结果不写当前视图、不覆盖新视图 | 旧榜保留 |
| 失败保留旧榜可重试 | 所有负例 + Docker 负例 UI | 失败路径均无 cache 写入；UI 保留旧榜和重试按钮；重试成功新标记可见 | 已覆盖 |

补充：
- 本地真实 Chromium 恢复套件（独立进程）为 `4 passed, 3 subtests passed`；夹具与发现回归组合为 `35 passed, 16 subtests passed`。
- Docker run `49346309186`（提交 `23eea41e42`）容器内回归步骤 17 成功（`89 passed, 11 subtests passed`，含 `test_cookie_e2e_fixture.py`）；步骤 18 `Isolated cookie-challenge browser recovery (171-C)` 成功；步骤 23 `Isolated cookie-challenge negative UI acceptance (171-C)` 成功，全部检查为真（取消、切榜迟到、空页失败重试，`retry_to_new_marker_ms=1829`），脱敏证据 `C-evidence/negative-ui-docker-23eea41e.json`。
- 同一 Docker run 步骤 22（正例六步）按预期停在基线第 5 步断点，故该基线分支 job 为 failure；容器镜像构建成功，`Push verified container` 因非 main 为 skipped。
- B2/B1 分支融合探针（非 Docker、不含 F）中恢复套件 `4 passed, 3 subtests passed`。

## 5. 冷暖/渲染耗时

### 5.1 Docker 基线（隔离测试站，单次冷启动）

来源：`C-evidence/baseline-docker-23eea41e.json`（run `49346309186`，提交 `23eea41e42`；首次基线 run `49337512028`/`884b768c5b` 复现同一步骤 5 断点，证据保留在 `baseline-docker-884b768c.json`）。此轮在第 5 步断点，故只记录到第 6 步可观测数据和 warm reload；完整两页/刷新成功耗时需整合候选复跑。

| 指标 | 值 |
| --- | --- |
| Explore 旧榜首次可见（冷，Docker/noVNC 首次） | 538 ms |
| 远程 noVNC 首帧到 canvas 有像素 | 13,957 ms |
| noVNC 点击 → 测试站收到有效会话 page1 | 204 ms |
| noVNC 点击 → verification 终态 `done` | 1,278 ms |
| 手动点击 → 前端新标记可见 | 1,378 ms |
| warm reload → 新标记可见（快照视图） | 871 ms |
| 验证后刷新（基线） | 失败；站点收到 missing 403，新标记消失 |

### 5.2 B1+B2 本地隔离融合探针（非 Docker，仅本机 Windows Chromium，不含 F）

目的：确认真实 B1/B2 分支与同一夹具对齐后的两页闭环与冷热趋势；不是 Docker 候选验收。原始脱敏 JSON 见 `C-evidence/integrated-local-b1b2-timings.json`。

冷（每轮重启本机测试进程/夹具，3 轮）：

| 轮次 | 手动点击→新标记可见 | page2 可见 | complete 条数 | 普通发现 API 新标记 |
| --- | --- | --- | --- | --- |
| cold-1 | 5,378 ms | 是 | 50 | 是（50 条，无 challenge） |
| cold-2 | 5,449 ms | 是 | 50 | 是 |
| cold-3 | 5,667 ms | 是 | 50 | 是 |

暖（同一进程连续 3 轮）：

| 轮次 | 手动点击→新标记可见 | page2 可见 | complete 条数 | 普通发现 API 新标记 |
| --- | --- | --- | --- | --- |
| warm-1 | 3,405 ms | 是 | 50 | 是 |
| warm-2 | 5,302 ms | 是 | 50 | 是 |
| warm-3 | 5,571 ms | 是 | 50 | 是 |

冷中位 5,449 ms，暖中位 5,302 ms；该探针所有轮次测试站记录 page1/page2 `valid 200 board`、page3 `valid 200 end`，complete 为 50 条新标记，`/api/discovery/rankings` 返回新版本（无 challenge），warm reload 约 850ms，且前端第 2 页条目可见。此结果仅证明 B1+B2 在本地夹具上对齐了断点方向；F 的自动刷新/切榜前端与 Docker noVNC 候选仍需整合后复跑。

## 6. 复跑命令与 CI

本地（在仓库根目录）：

```text
python -m pytest -q tests/test_manual_acceptance_fixture.py tests/test_cookie_e2e_fixture.py \
  tests/test_discovery_verification.py tests/test_discovery_priority.py
# 35 passed, 16 subtests passed

python -m pytest -q tests/test_cookie_e2e_fixture.py
# 5 passed, 3 subtests passed

# 该文件必须独立 pytest 进程运行（模块导入前绑定隔离临时数据目录）
python -m pytest -q tests/test_cookie_e2e_recovery.py
# 4 passed, 3 subtests passed

node --check tests/cookie_e2e_browser.cjs
node --check tests/cookie_e2e_negative_browser.cjs
```

Docker（GitHub Actions `workflow_dispatch` on `feat/171-C-cookie-e2e`，run `49346309186`）：
步骤 17/18/21/23 通过；步骤 22 在基线第 5 步按预期失败；`manual-verification-desktop` artifact 含脱敏 JSON 与截图。本分支 CI 为基线断点验收，不是最终整合候选；合并 B1/B2/F 后应在同一 SHA 复跑步骤 22 并要求其通过。

## 7. 未验证 / 限制

- **未验证真实站点人工完成恢复**：真实 `f101w.com`/`javlibrary.com` 仍会返回挑战；本任务不自动解题、不绕过验证、不读取/导出真实 Cookie/正文/令牌，因此真实站点端到端闭环未验。
- **Docker 整合候选（B1+B2+F+C）三冷暖六轮未在本分支复跑**：本分支 Docker CI 是基线断点与夹具/负例验收（步骤 22 在基线失败）；`C-evidence/integrated-local-b1b2-timings.json` 是本地隔离融合探针且不含 F。整合方需在合并候选同一 SHA 上复跑 `cookie_e2e_browser.cjs`（含 3 冷/3 暖）与负例。
- **连接中断**用夹具跳转到本机拒绝端口模拟连接失败（真实浏览器得到错误页后由页面校验/解析失败收口），未覆盖真实网络中途断流的每一种 TCP 行为。
- **跨用户**验证的是不同管理员会话的浏览器 Cookie 隔离（管理员 1 完成后管理员 2 不自动获得有效 Cookie）；未修改或验证普通操作员账号权限模型（仍为管理员专属验证入口）。
- 未部署 NAS、未改生产配置、未推 `main`/`latest`。
