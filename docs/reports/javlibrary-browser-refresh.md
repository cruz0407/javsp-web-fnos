> **已移除（item 182）**：发现页浏览器刷新 / 浏览器扩展回传流程已按业主决策整体移除，改由容器内 UC 自动过验证 + noVNC 人工验证兜底。见 `docs/reports/182-patient-fallback.md`。

# JavLibrary 月榜 / 总榜浏览器刷新

- 分支：`feat/javlibrary-browser-refresh`
- 基线：`4fc2603`（main）
- 范围：JavLibrary 高评价 / 最想要，月榜 / 总榜；Chrome / Edge（Manifest V3）。
- 生产未部署，未推送 main。

## 用户流程（token 不经过来源站）

1. JavSP「发现 → 榜单」选择 JavLibrary 来源和月榜/总榜，点击「浏览器刷新」。
2. JavSP 创建一次性导入请求（TTL 300 秒），返回 `token` 与用于轮询的 `request_id`。token 只存在于 JavSP 页面内存、JavSP 桥接 content script 的转交过程、扩展 `storage.session`。
3. JavSP 页面 `postMessage` 桥接脚本；桥接脚本转发到扩展 background。background 校验消息来自已配置的 JavSP 页面，保存 token，并打开干净的来源站第一页。
4. 来源站标签页 URL 只有 `f101w.com`/`javlibrary.com` 榜单参数；token 不进入 URL、Referer、页面 localStorage/sessionStorage/window.name、页面 DOM 或页面网络请求。来源站 content script 不读取 token。
5. 用户在来源站完成人机验证。扩展不自动上传；页面右下角出现「JavSP 榜单回传」面板。
6. 用户点击面板后，content 只提交可见条目（rank/code/title/source_url/cover）和当前干净页面地址；background 用消息的 `sender.tab.id` 校验该标签页就是扩展打开的来源站标签，并校验 URL 对应的 source/period，再用 token 直接 POST JavSP。
7. JavSP 校验后把首页写成独立的 `first_page` 快照（25 条、`import_scope=first_page`、`page=1`）；上次完整快照保持原样，不合并、不改写。JavSP 页面按 `request_id` 轮询，默认显示首页快照并可切换上次完整榜单。
8. 验证未完成、回传失败、令牌过期/已用、周期或域名不符、权限不足时，首页快照和完整快照都保持不变。JavSP 页面刷新/关闭时桥接脚本通知 background 删除本地 token，并调用取消接口清理服务端 token。

## API

创建一次性请求（管理员/编辑）：

```http
POST /api/discovery/rankings/import-requests
Content-Type: application/json

{"source":"javlibrary_top","period":"monthly"}
```

```json
201 {
  "token": "…43 chars…",
  "request_id": "…22 chars…",
  "source": "javlibrary_top",
  "period": "monthly",
  "source_url": "https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1",
  "expires_at": "2026-12-08T03:10:00+00:00",
  "ttl_seconds": 300
}
```

`request_id` 只用于状态查询，不能用于导入；token 不出现在任何请求 URL。

状态查询（同一登录会话）：

```http
GET /api/discovery/rankings/import-status/{request_id}
```

```json
200 {"request_id":"…","state":"pending","source":"javlibrary_top","period":"monthly","expires_at":"…","count":0,"imported_at":null}
```

扩展 background 回传（同一登录会话；token 成功使用后立即失效）：

```http
POST /api/discovery/rankings/import
Content-Type: application/json

{
  "token": "…",
  "source": "javlibrary_top",
  "period": "monthly",
  "page_url": "https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1",
  "import_scope": "first_page",
  "page": 1,
  "items": [
    {"rank":1,"code":"ABC-001","title":"…","source_url":"https://www.f101w.com/cn/…","cover":"https://pics.dmm.co.jp/…"}
  ]
}
```

```json
200 {
  "ok": true,
  "source": "javlibrary_top",
  "period": "monthly",
  "count": 25,
  "import_scope": "first_page",
  "page": 1,
  "imported_count": 25,
  "total_items": 25,
  "is_complete": false,
  "imported_at": "…",
  "fetched_at": "…",
  "source_url": "https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1"
}
```

首页快照与上次完整快照查询（互不合并）：

```http
GET /api/discovery/rankings/first-page?source=javlibrary_top&period=monthly
```

```json
200 {
  "snapshot": {"import_scope":"first_page","imported_page":1,"imported_count":25,"total_items":25,"is_complete":false,"imported_at":"…","items":["…25 条…"]},
  "complete": {"total_items":250,"is_complete":true,"fetched_at":"…","items":["…250 条…"]}
}
```

无完整缓存时 `complete` 为 `null`，界面只显示带「第1页（部分）」标识的首页快照。完整导入可发送 `"import_scope":"full"`（max 1000 条）替换完整快照并删除首页快照。

取消（JavSP 页面 refresh/close 时由 background 调用）：

```http
POST /api/discovery/rankings/import-cancel
Content-Type: application/json

{"token":"…"}
```

校验与拒绝：

- `401` 未登录；`403` 非管理员/编辑；`404` token/request_id 不存在或不属于当前会话。
- `410` token 过期或已使用；`422` source/period 与 token 或页面不一致、非第一页、非 `f101w.com`/`javlibrary.com`、条目少于 20、番号格式错误、重复、顺序不一致、周期不符。
- 所有失败路径不写 ranking cache；首页成功导入只写 `source:period:first_page`，完整快照 `source:period` 保持原字节内容。完整导入写 `source:period` 并删除首页快照。
- 缓存记录字段：`import_scope`、`imported_page`、`imported_count`、`total_items`、`is_complete`、`imported_at`、`import_origin`。

## 扩展

- `extension/manifest.json`：Manifest V3；JavDB 与 `f101w.com` / `javlibrary.com` 内容脚本；`storage`、`scripting`；NAS 主机按需授权；仅本地 E2E 预置 `127.0.0.1`/`localhost` 主机权限。
- `extension/bridge.js`：扩展动态注册到已配置 JavSP 源；只转发 JavSP 页面的请求到 background，ack 不含 token；`pagehide` 时通知后台清理。
- `extension/background.js`：保存 token 到 `storage.session`（`TRUSTED_CONTEXTS`，来源站 content script 不可读）；打开干净来源站标签；按 `sender.tab.id` + URL 校验状态/回传；仅自己 POST JavSP；页面关闭/刷新时取消服务端 token。
- `extension/content.js`：来源站只提取可见条目；通过 background 获取 pending/expired/mismatch 状态；点击后才提交条目，绝不读取或发送 token。
- `extension/README.md`：Chrome / Edge 解压加载、授权、登录、桥接刷新要求、JavLibrary 流程与限制。
- `frontend/src/pages/Explore.tsx`：默认显示首页快照，提供「上次完整榜单 · 条数 · 时间」切换；首页显示「第1页（部分）」标识，不把首页范围称为完整榜单。

### 安装（Chrome / Edge，解压加载）

1. 打开 `chrome://extensions` 或 `edge://extensions`，开启开发者模式。
2. 「加载已解压的扩展」选择本仓库 `extension/` 目录。
3. 扩展选项中填写 JavSP 根地址并授权，登录 JavSP，刷新 JavSP 页面以注入桥接脚本。
4. 在 JavSP「发现 → 榜单」使用「浏览器刷新」。

命令行快速加载（Chromium/Chrome）：

```text
chrome --disable-extensions-except=<repo>/extension --load-extension=<repo>/extension
```

真实 Chromium 自动化加载使用 Playwright persistent context：

```text
chromium.launchPersistentContext(tmp, {
  channel: 'chromium', headless: true,
  args: [
    '--disable-extensions-except=<repo>/extension',
    '--load-extension=<repo>/extension',
  ],
})
```

## 测试

后端：

```text
python -m pytest tests/test_ranking_import.py -q
9 passed, 7 subtests passed

python -m pytest tests/test_ranking_import.py tests/test_discovery_subscriptions.py tests/test_javranking.py tests/test_extension_api.py -q
44 passed, 10 subtests passed
```

覆盖成功导入、月/总榜隔离、错误周期、错误域名/榜单/第二页、19 条、重复/非法番号/顺序错误、201 条、过期、重放、未知 token、跨会话、未登录、普通角色、取消、旧榜保留、已入库/封面/跳转沿用。

快照验收：

- 完整快照 250 条 + 首页 25 条：完整快照逐字段保持不变；首页快照第 5 名为 `NEW-005`；完整快照第 30 名仍为 `OLD-030`，仍在第 30 位。
- 无完整快照：只写 `source:period:first_page`（25 条），`complete=null`，`is_complete=false`、`total_items=25`。
- 完整导入 250 条：写完整快照并把首页快照删除，`is_complete=true`。
- 错误周期/过期/重放均不写任何快照，首页与完整快照保持原样。

全量后端 `python -m pytest tests -q` 为 `1061 passed, 6 skipped, 4 failed, 233 subtests passed`；4 项是本次无关的既有失败（`test_flaresolverr_api` preset 404×2、`test_organization_log` `cover_status`、`test_scrape_logging` FC2 `status None`），单独运行同样失败。

前端/扩展：

```text
cd frontend
npm run typecheck
npm test                                  # 74 passed
npm run build
node tests/javlibrary-extension-content.browser.cjs
node tests/javlibrary-browser-refresh.browser.cjs
node tests/javlibrary-browser-refresh-extension.browser.cjs
```

真实 Chromium 扩展 E2E 证据：

- 使用 Playwright persistent context + `--load-extension` 加载真实 `extension/`，页面流程：JavSP 登录 → 发现/榜单 → 点击「浏览器刷新」→ 扩展打开 `https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1` → 来源面板回传 25 条 → JavSP 默认显示首页快照并与旧完整快照独立切换。
- 首页快照显示「第1页（部分，共 25 条）」；切到「上次完整榜单」仍见旧 `DEMO-003`，切回首页仍是新 `E2E-001`，无混合排名。
- 来源站 URL 精确等于干净 URL，无 hash/token；来源站 DOM/URL/localStorage/sessionStorage/window.name/performance resources 中无 token。
- 来源站所有请求的 URL、headers（含 Referer）、body 中无 token；全部网络 URL 无 token。
- 来源站页面脚本无法打开扩展 storage；JavSP 页面 URL/localStorage/sessionStorage/window.name 不持久化 token；桥接 ack 不含 token。
- token 只出现在 background `storage.session` 与 background 发往 JavSP 的 import POST body；成功后面板后台清空 token。
- JavSP 刷新后 background 清除 token，服务端 import 状态返回 404（取消成功）。
- 错误周期：来源标签导航到 `mode=2` 后面板显示周期不一致并禁用回传，直接错误周期请求返回 422，旧榜 `E2E-001` 保持。
- 过期：将扩展 token 过期后重载来源页，面板显示已过期并禁用，旧榜保持。
- 重放：同一 token 再次 POST 返回 410，首页快照仍为 `E2E-001`，旧完整快照仍为 `DEMO-003`。
- 输出证据：`docs/reports/javlibrary-browser-refresh/e2e-real-extension-monthly.png`、`e2e-real-extension-source-clean.png`、`e2e-real-extension-wrong-period.png`。

页面轮询/桌面/手机：

- `desktop-monthly-imported.png`、`desktop-total-expired.png`、`mobile-monthly-imported.png`、`mobile-total-expired.png`。

## 真实源站探测（与 fixture E2E 分开）

`frontend/tests/javlibrary-real-source-probe.cjs` 不使用 fixture、扩展、Cookie 或验证绕过，记录：

```json
{
  "requested_url": "https://www.f101w.com/cn/vl_bestrated.php?mode=1&page=1",
  "final_url": "https://www.f101w.com/cn/vl_bestrated.php?mode=1&page=1",
  "status": 403,
  "server": "cloudflare",
  "cf_mitigated": "challenge",
  "title": "Just a moment...",
  "body_prefix": "www.f101w.com Performing security verification ..."
}
```

真实 JavLibrary/f101w 站点仍要求用户手动完成 Cloudflare 人机验证；本次未绕过验证，也未在真实站点完成端到端回传。截图：`real-source-probe.png`。

## 未验证

- 未在真实 Chrome / Edge 中人工安装扩展并完成真实 JavLibrary 人机验证；真实站点仅记录 403 challenge。
- 未验证 HTTPS 自签名证书、真实 NAS 登录态、扩展 host 权限弹窗；未部署生产。
- 未自动绕过任何人机验证或验证码。

本次代码提交 SHA 见 worker_done 回传；本报告随功能分支提交。
