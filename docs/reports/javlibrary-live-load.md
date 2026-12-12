# JavLibrary 榜单实时加载与 CookieCloud

- 合并分支：`fix/javlibrary-live-load`
- 基线 main：`d2fc872`（2026-12-12）
- 范围：发现页 JavLibrary 高评价/最想要月榜、总榜；不部署生产。

## 合并结论

- main 已有的浏览器扩展回传流程全部保留：首页快照与完整榜单分开保存、一次性 token、扩展下载、失效提示与重试入口均未删除或弱化。
- 本次只在后端 `fetch_html` 增加 CookieCloud 直刷尝试、浏览器请求头和 JavLibrary 403 说明；前端沿用现有「更新榜单 / 浏览器刷新」入口，点击一次「更新榜单」即带 `refresh=true` 直连来源站。
- 冲突仅在 `javsp_web/discovery.py` 常量区：合并后同时保留 main 的 `JAVLIBRARY_HOSTS` 与分支的 `BROWSER_HEADERS`，`_is_javlibrary` 复用 `JAVLIBRARY_HOSTS`。

## 实现

- `fetch_html` 读取进程内共享 CookieCloud 快照，按目标主机筛选：`host == domain` 或 `host.endswith('.' + domain)`，更具体域名覆盖父域；不会把其他站点 Cookie 发到当前主机。
- 显式排除 `cf_clearance`、`__cf_bm`、`_cfuvid`、`__cf_chl*`。这些只描述通过挑战的浏览器/网络，不作为服务端可复用凭据；常规站点登录 Cookie 仍会携带。
- 统一桌面 UA（Chrome/115，与 JavSP 请求层一致）、`Accept`、`Accept-Language`；JavLibrary 请求额外带同源 `/cn/` Referer。
- Cookie 只传给 `requests`。错误文本只说明“未启用/同步失败/没有目标域名 Cookie/已携带但仍要求验证”，不包含 Cookie 名或值；未新增 Cookie 日志。
- JavLibrary 403/Cloudflare 挑战的错误会附带 CookieCloud 状态；前端继续显示旧榜最后成功时间、失败时间、原因、重试按钮，以及同处的「浏览器刷新」和「下载浏览器扩展」入口。
- 缓存语义未改：月榜/总榜按 `source:period` 独立；刷新成功替换为新排名与更新时间，失败保留上次成功榜单与缓存条目，无缓存时返回 502。

## 四种状态

| 状态 | 后端 | 前端（桌面/手机） |
| --- | --- | --- |
| 首次无缓存 | `SourceError` → 502，不写入空榜单 | 「榜单加载失败」+ 具体 403/CookieCloud 原因；点「重试」一次即 `refresh=true` |
| 旧缓存 + 403 | 保留 `items`、`fetched_at`，记录 `failed_at` 与 `stale=true`；缓存文件保留旧榜和错误文本 | 显示「旧缓存」「最后成功更新时间」与失败原因；旧榜可看；浏览器回传入口仍在 |
| Cloudflare 挑战 | 不自动绕过，不重试验证码；不写入新榜单 | 错误文案区分未启用/无匹配 Cookie/已携带仍验证 |
| 成功新排名 | 替换缓存 items 和 `fetched_at`，`stale=false`，清除失败状态 | 「更新榜单」后直接显示新排名；不残留旧缓存标记 |

`source`/`period` 继续各自缓存；月榜失败不会删除总榜，首次无缓存也不会伪造空榜。错误与缓存均不含 Cookie 值，测试对错误文本和缓存文件做了断言。

## 验证

### 自动化（模拟数据）

后端：

```text
python -m pytest tests/test_discovery_subscriptions.py tests/test_ranking_import.py tests/test_javlib_paired.py tests/test_extension_api.py tests/test_extension_download.py tests/test_cookiecloud_sync.py tests/test_javranking.py -q
66 passed, 15 subtests passed
```

新增/覆盖：目标域筛选、更具体域覆盖父域、跨站 Cookie 不发送、Cloudflare 验证 Cookie 排除、UA/Referer/Accept-Language、403 时五种 CookieCloud 状态提示、错误与缓存文件不含 Cookie 值；原有月/总榜独立缓存、刷新失败回退、浏览器导入与扩展下载测试继续通过。

前端：

```text
cd frontend
npm run typecheck      # 通过
npm test               # 91 passed
npm run build          # 通过
PYTHON=python node tests/javlibrary-fallback.browser.cjs   # desktop/mobile 通过
PYTHON=python node tests/javlibrary-browser-refresh.browser.cjs  # desktop/mobile 通过
PYTHON=python node tests/discovery-tabs.browser.cjs       # desktop/mobile 通过
```

浏览器测试使用同源 `/api/discovery/rankings` 模拟旧缓存、刷新成功后新排名、无缓存 502；并在 403 旧缓存页面断言「浏览器刷新」「下载浏览器扩展」仍可见。未连接真实 JavLibrary 成功响应。

### 真实站点探测（2026-12-12，本机）

本机 `data/cookiecloud.json` 不存在，CookieCloud 未配置。使用合并后的 `discovery.fetch_html` 实际请求：

| URL | 结果 |
| --- | --- |
| `https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1` | 读取超时（`ReadTimeout`） |
| `https://www.f101w.com/cn/vl_bestrated.php?&mode=2&page=1` | 403，`Cf-Mitigated: challenge`，`Server: cloudflare` |
| `https://www.f101w.com/cn/vl_mostwanted.php?&mode=1&page=1` | 读取超时（`ReadTimeout`） |
| `https://www.f101w.com/cn/vl_mostwanted.php?&mode=2&page=1` | 403，`Cf-Mitigated: challenge`，`Server: cloudflare` |

错误示例：`www.f101w.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）；未启用 CookieCloud，无法携带站点登录 Cookie`。

**真实结果未观察到 HTTP 200，也没有拿到新排名；不能声称线上刷新已成功。** 以上真实探测与模拟测试分开记录。

## 未验证与部署路径

- 本机没有 CookieCloud 服务地址/UUID/密码，无法执行“实际携带登录 Cookie 后刷新出新排名”的验收；当前所有真实榜单请求仍为 403/超时。
- 本机没有 Docker/WSL，未本地构建镜像；同 SHA 镜像以 push main 后的 CI `Docker (fnos bridge)` 构建结果为准。
- 部署后验证：在“系统设置 → CookieCloud”配置并同步包含 `f101w.com` 常规登录 Cookie 的数据，在发现页选择 JavLibrary 月榜/总榜点击“更新榜单”，确认返回 `stale=false` 且排名与源站一致。
- 若携带常规 Cookie 后仍 403，页面会显示“已携带 CookieCloud 匹配域名的常规登录 Cookie，站点仍要求验证”。此时需要用户/站点提供获授权的数据入口；不绕过验证码，也不把浏览器 clearance 当作服务端凭据。
- 未部署生产，未修改生产数据。
