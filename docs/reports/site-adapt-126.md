# 站点适配 #126：JavBus、AirAV 与默认源清退

基线 `53f4908`，分支 `feat/crawler-site-adapt`，验证日期 2026-12-09。在线样本使用同一网络、同一时间段、20 秒超时；
离线测试使用 `tests/fixtures/site-adapt/` 的脱敏 HTML。

## 三版对照

### JavBus

| 实现 | IPZZ-989 | SSNI-497 | NANP-030 | 结论 |
|---|---|---|---|---|
| 原版 `javbus.py` | 失败 `ParserError: Document is empty`，约 2.5s | 同左 | 同左 | 默认镜像返回空页面，已不可用 |
| 当前 fix `jabusfix.py`（改前） | 失败“页面缺少影片标题或信息区域”，约 1.0s | 同左 | 同左 | 未带年龄确认 Cookie，且 `www.seedmm.help` 已变成跳转壳页 |
| Fork `00cac426` `javbus.py` | 成功，约 1.1s | 成功，约 1.0s | 成功，约 1.3s | 使用 `dv=1` + 官网，字段与解析均正常 |
| 本分支 `jabusfix.py` | 成功，0.78s | 成功，0.79s | 成功，1.00s | 修复请求、搜索、详情和解析；字段与 Fork 一致 |

字段对照：三个样本均取得番号、标题、封面、发行日期、时长、类别、演员，剧照 10/10/20 张；SSNI-497 与 NANP-030 另有演员头像。
额外验证：`SSNI497`（无分隔符）直连 404 后经搜索页匹配到 `SSNI-497` 详情，1.75s 成功；旧配置镜像
`www.seedmm.help` 会先失败再回退官网，1.81s 成功。

### AirAV

| 实现 | IPZZ-989 | SSNI-497 | NANP-030 | 结论 |
|---|---|---|---|---|
| 原版 `airav.py`（airav.wiki API） | 失败 HTTP 521，约 0.8s | 同左 | 同左 | 旧站停服 |
| 当前 fix `airavfix.py`（改前，airav.io 旧 API） | 失败 HTTP 404，约 1.7s | 同左 | 同左 | 新站已无 JSON API |
| Fork `00cac426` `airav.py`（HTML） | 成功，约 3.3s | 成功，约 3.9s | 成功，约 4.2s | 搜索 + 站内 ID 详情方案正确 |
| 本分支 `airavfix.py` | 成功，1.78s | 成功，1.86s | 成功，2.32s | 沿用搜索 + `hid` 详情，补充字段并减少候选详情请求 |

字段对照：三个样本均取得番号、标题、封面、简介、类别、发行日期；IPZZ-989 另有 9 个类别，SSNI-497 有演员和厂商。
发行日期与 JavBus 对照：IPZZ-989 均为 `2026-10-09`，SSNI-497 均为 `2019-06-19`，NANP-030 均为 `2016-03-11`。
新站详情页没有剧照列表，`preview_pics` 留空；FC2 与不存在番号均如实返回 `MovieNotFoundError`（实测 0.8–2.3s）。

## 默认源与镜像

| 项目 | 改前 | 改后 | 证据 |
|---|---|---|---|
| `avsox` | 默认 `normal`、`fc2` 列表 | 移出新默认；脚本保留 | 三个样本的 `/tw/search/...` 均 302 到 `tellme.pw/avsox` 跳转壳页，无 `movie-box`，解析报未找到 |
| JavBus 默认地址 | `https://www.seedmm.help` | `https://www.javbus.com` | 旧地址返回 200 跳转壳页；官网带 `dv=1` 正常 |
| JavDB 默认地址 | `https://javdb368.com` | `https://javdb.com` | 旧地址返回“Redirecting...”页面；官网实测 `IPX-177` 成功 |
| JavDB 回退 | 跳转页被当作正常页面，候选链中断 | 识别 “Redirecting...” 后继续候选 | `javdb368` 旧镜像实测 3.71s 回退官网成功 |
| `javlib`、`mgstage`、`prestige` | 默认 | 保留 | 当前网络分别遇到 Cloudflare/区域 403，不能据此判定退役 |
| `airavfix`、`javlibfix` | 可单独选用 | 保持可单独选用 | 不改健康页/熔断边界 |

旧预设中的 `javbus`、`javdb`、`airav`、`jav321` 仍按既有映射迁移；`avsox` 仍可通过旧预设或自定义源继续使用。

## 验证

- `python -m pytest -q tests/test_official_crawlers.py tests/test_same_site_crawlers.py tests/test_config_access.py tests/test_cover_progress.py`：57 passed，18 subtests passed。
- `python -m pytest -q tests`：1069 passed，6 skipped，233 subtests passed；4 个失败在基线 `53f4908` 同样失败（`test_flaresolverr_api` 的 `javdb` 测试源 404、`test_organization_log` 的 `cover_status` KeyError、`test_scrape_logging` 的 FC2 测试响应缺少 status），与本次改动无关。
- `python -m py_compile`：通过。
- `npm run typecheck`、`npm test`（74 passed）、`npm run build`：通过。

## 未验证/限制

- 中国大陆网络、代理出口、CookieCloud 浏览器 Cookie 的真实组合未在本机复测；代码保留原有 Cookie 切换与镜像回退。
- `javlib`、`mgstage`、`prestige` 的 403 可能来自当前出口地区，未据此删除默认源。
- AirAV 新站未提供剧照列表；FC2 在该站无收录。
- 生产不部署。
