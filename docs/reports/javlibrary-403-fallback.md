# JavLibrary 403 与榜单缓存回退

- 分支：`fix/javlibrary-403-fallback`
- 基线：`8359ea7`
- 范围：JavLibrary 高评价/最想要月榜、总榜；不部署生产。

## 线上只读探测（2026-12-07）

使用 `curl`，分别带桌面 Chrome 与移动 Safari UA，`Accept-Language` 覆盖 `zh-CN,zh;q=0.9`、`en,ja;q=0.8`，不携带登录 Cookie，不求解验证码。

| URL | 状态 | 响应特征 |
| --- | --- | --- |
| `https://www.javlibrary.com/cn/` | 403 | `Server: cloudflare`，`Cf-Mitigated: challenge` |
| `https://www.javlibrary.com/en/` | 403 | 同上 |
| `https://www.javlibrary.com/cn/vl_bestrated.php?&mode=1&page=1` | 403 | 同上 |
| `https://www.javlibrary.com/cn/vl_bestrated.php?mode=1&page=1` | 403 | 同上 |
| `https://www.javlibrary.com/cn/vl_bestrated.php?&mode=2&page=1` | 403 | 同上 |
| `https://www.javlibrary.com/cn/vl_mostwanted.php?&mode=1&page=1` | 403 | 同上 |
| `https://www.javlibrary.com/cn/rss.php` | 403 | 同上 |
| `https://javlibrary.com/cn/vl_bestrated.php?mode=1` | 403 | 同上 |
| `https://www.f101w.com/cn/` | 403 | `Server: cloudflare`，`Cf-Mitigated: challenge` |
| `https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1` | 403 | 同上 |
| `https://www.f101w.com/cn/vl_bestrated.php?mode=1&page=1` | 403 | 同上 |
| `https://www.f101w.com/cn/vl_bestrated.php?mode=2` | 403 | 同上 |
| `https://www.f101w.com/cn/vl_mostwanted.php?mode=2&page=1` | 403 | 同上 |
| `https://f101w.com/cn/vl_bestrated.php?mode=1` | 403 | 同上 |
| `https://m.javlibrary.com/cn/vl_bestrated.php?mode=1` | 无响应 | `curl` 退出码 000 |

现有包入口与仓库内置入口一致：默认镜像 `https://www.f101w.com`，详情搜索 `/cn/vl_searchbyid.php?keyword=`，榜单 `/cn/vl_bestrated.php`、`/cn/vl_mostwanted.php`。本次没有发现可用、官方或授权的免 Cloudflare 入口；换 UA、语言、`mode`、`www`/裸域均无法改变 403。未使用第三方镜像，也未绕过验证码或挑战页。

## 实现

- `fetch_html` 识别 Cloudflare 挑战（`cf-mitigated: challenge` 或 403 + `Server: cloudflare`），失败原因明确为“返回 HTTP 403（Cloudflare 人机验证，未自动绕过）”。
- `RankingCache` 失败时保留同来源、同周期的上次成功 `items` 与 `timestamp`，只在条目旁记录本次 `error` 和 `last_attempt`；重启后仍能返回上次榜单并解释失败。
- API 返回 `fetched_at`（最后成功时间）、`failed_at`（本次失败时间）、`error` 与 `stale`。
- 月榜、总榜继续按 `source:period` 独立缓存；一个周期失败不影响另一个周期，失败不会清空或替换成功数据。
- JavLibrary 分页抓取改为必须完整：后续页 403/超时或总预算耗尽都会回退到旧榜，不会用只有第一页的残缺数据覆盖完整缓存。MissAV 保持原有部分分页行为。
- 无缓存时返回 502 和来源原因，前端显示“榜单加载失败 + 来源/周期 + 失败原因 + 当前没有可用的旧榜单缓存 + 重试”，不伪造空榜。
- 有缓存时前端显示“最后成功更新时间”、旧缓存标记、本次失败时间与原因、重试按钮，并保留已入库影片跳转。

## 验证

后端：

```text
python -m pytest tests/test_discovery_subscriptions.py tests/test_javranking.py -q
30 passed, 3 subtests passed
```

覆盖：403 请求记录与挑战识别、月榜缓存保留时间/原因、总榜独立无缓存报错、进程重启后的回退、分页中途 403 不覆盖完整缓存、API 返回已入库跳转。

前端：

```text
cd frontend
npm run typecheck                          # 通过
npm run build                              # 通过
npm test                                   # 67 passed
node tests/javlibrary-fallback.browser.cjs  # desktop/mobile 通过
node tests/discovery-tabs.browser.cjs       # desktop/mobile 通过
node tests/ranking-aspect.browser.cjs       # desktop/mobile 通过
cd .. && node tests/next_preview_browser.cjs # desktop/mobile 通过
```

截图：

- `docs/reports/javlibrary-403-fallback/desktop-stale.png`
- `docs/reports/javlibrary-403-fallback/mobile-stale.png`
- `docs/reports/javlibrary-403-fallback/desktop-no-cache.png`
- `docs/reports/javlibrary-403-fallback/mobile-no-cache.png`

浏览器测试通过拦截同源 `/api/discovery/rankings` 构造 403 旧缓存与无缓存响应，验证桌面/手机布局、时间/原因、旧缓存标记、已入库跳转、重试后恢复；未连接真实 JavLibrary 成功响应。

## 未验证与边界

- 未在真实 NAS/生产环境部署或刷新；生产数据未改动。
- 真实 JavLibrary 页面始终 403，未能用线上成功页面复核解析器结构；解析仍依赖现有 fixture。
- 未测试登录态、Cookie、FlareSolverr、人工浏览器或任何验证码绕过方案；按任务要求不绕过。
- `m.javlibrary.com` 在本机网络无响应，未确认其是否为可用移动入口。
