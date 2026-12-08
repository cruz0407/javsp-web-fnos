# JavLibrary 榜单实时加载与 CookieCloud

- 分支：`fix/javlibrary-live-load`
- 基线：`4fc2603`（main）
- 范围：发现页 JavLibrary 高评价/最想要月榜、总榜；不部署生产。

## 差异核对

| 位置 | 原状态 |
| --- | --- |
| `vendor/JavSP/javsp/web/base.py` / `javsp/cookiecloud.py` | 每个请求按 URL 主机匹配 CookieCloud 域，注入登录 Cookie；使用统一桌面 UA；FlareSolverr/人工浏览器另行处理验证。 |
| `javsp_web/discovery.py` | JavLibrary、JavDB、FC2、JavDatabase 共用独立 `requests.get`，只带 `Accept`/`Accept-Language`，没有 CookieCloud，也没有浏览器 UA 与 Referer。 |

## 实现

- `fetch_html` 接入进程内共享 CookieCloud 快照，按目标主机筛选：`host == domain` 或 `host.endswith('.' + domain)`，更具体域名覆盖父域；不会把其他站点 Cookie 发到当前主机。
- 显式排除 `cf_clearance`、`__cf_bm`、`_cfuvid`、`__cf_chl*`。这些只描述通过挑战的浏览器/网络，不作为服务端可复用凭据；常规站点登录 Cookie 仍会携带。
- 统一桌面 UA（Chrome/115，与 JavSP 请求层一致）、`Accept`、`Accept-Language`；JavLibrary 请求额外带同源 `/cn/` Referer。
- Cookie 只传给 `requests`。错误文本只说明“未启用/同步失败/没有目标域名 Cookie/已携带但仍要求验证”，不包含 Cookie 名或值；未新增 Cookie 日志。
- JavLibrary 403/Cloudflare 挑战的错误会附带 CookieCloud 状态，前端继续显示旧榜最后成功时间、失败时间、原因与重试按钮。
- 缓存语义未改：月榜/总榜按 `source:period` 独立；刷新成功替换为新排名与更新时间，失败保留上次成功榜单，无缓存时返回 502。

## 线上只读探测（2026-12-08，本机）

本机 `data/cookiecloud.json` 不存在，CookieCloud 未配置。使用更新后的 `discovery.fetch_html` 实际请求：

| URL | 结果 |
| --- | --- |
| `https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1` | 403，`Cf-Mitigated: challenge`，`Server: cloudflare` |
| `https://www.f101w.com/cn/vl_bestrated.php?&mode=2&page=1` | 403，同上 |
| `https://www.f101w.com/cn/vl_mostwanted.php?&mode=1&page=1` | 403，同上 |
| `https://www.f101w.com/cn/vl_mostwanted.php?&mode=2&page=1` | 403，同上 |
| `https://www.javlibrary.com/cn/vl_bestrated.php?&mode=1&page=1` | 403，同上 |
| `https://www.javlibrary.com/cn/vl_mostwanted.php?&mode=2&page=1` | 403，同上 |
| `https://www.javlibrary.com/cn/rss.php`、`https://www.f101w.com/cn/rss.php` | 403，同上 |
| `https://www.javlibrary.com/cn/`、`https://www.f101w.com/cn/` | 403，同上 |

错误示例：`www.f101w.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）；未启用 CookieCloud，无法携带站点登录 Cookie`。

## 方案 B 核实

- JavLibrary 没有可用官方 API；官方页面和 `/cn/rss.php` 在本机网络均被 Cloudflare 挑战。
- RSSHub 存在 JavLibrary `bestrated`/`mostwanted` 路由，但路由本身抓取源站；公共 `rsshub.app` 从本机请求同样返回 Cloudflare 403。未使用随机第三方镜像，也无法在源站 403 时核对排名一致性，因此未接入。
- 现有 `javranking_javlibrary` provider 只有 JavRanking 的 JavLibrary TOP250 总榜，没有月榜，且无法与源站实时排名逐项核对；保持原状。

## 验证

后端：

```text
python -m pytest tests/test_discovery_subscriptions.py tests/test_javranking.py tests/test_cookiecloud_sync.py -q
39 passed, 8 subtests passed
```

新增覆盖：目标域筛选、更具体域覆盖父域、跨站 Cookie 不发送、Cloudflare 验证 Cookie 排除、UA/Referer/Accept-Language、403 时五种 CookieCloud 状态提示（未启用/同步失败/无匹配 Cookie/仅验证 Cookie/已携带仍验证）、错误文本不含 Cookie 值；原有月/总榜独立缓存与刷新失败回退测试继续通过。

前端：

```text
cd frontend
npm run typecheck      # 通过
npm test               # 74 passed
npm run build          # 通过
node tests/javlibrary-fallback.browser.cjs  # desktop/mobile 通过
node tests/discovery-tabs.browser.cjs       # desktop/mobile 通过
```

浏览器测试使用同源 `/api/discovery/rankings` 模拟旧缓存、刷新成功后新排名、无缓存 502；未连接真实 JavLibrary 成功响应。

## 未验证与部署路径

- 本机没有 CookieCloud 服务地址/UUID/密码，无法执行“实际携带登录 Cookie 后刷新出新排名”的验收；当前所有真实榜单请求仍为 403。不能声称已修好线上加载。
- 部署后验证：在“系统设置 → CookieCloud”配置并同步包含 `f101w.com` 常规登录 Cookie 的数据，在发现页选择 JavLibrary 月榜/总榜点击“更新榜单”，确认返回 `stale=false` 且排名与源站一致。
- 若携带常规 Cookie 后仍 403，页面会显示“已携带 CookieCloud 匹配域名的常规登录 Cookie，站点仍要求验证”。此时需要用户/站点提供获授权的数据入口；不绕过验证码，也不把浏览器 clearance 当作服务端凭据。
- 未部署生产，未修改生产数据。
