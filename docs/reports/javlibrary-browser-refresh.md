# JavLibrary 月榜 / 总榜浏览器刷新

- 分支：`feat/javlibrary-browser-refresh`
- 基线：`4fc2603`（main）
- 范围：JavLibrary 高评价 / 最想要，月榜 / 总榜；Chrome / Edge（Manifest V3）。
- 生产未部署，未推送 main。

## 用户流程

1. JavSP「发现 → 榜单」选择 JavLibrary 来源和月榜/总榜，点击「浏览器刷新」。
2. JavSP 创建一次性导入请求（TTL 300 秒），绑定当前登录会话、source、period；打开来源站第一页，令牌只放在 URL fragment `#javsp_import=<token>`，来源站服务器收不到。
3. 用户在 `f101w.com` / `javlibrary.com` 完成人机验证。扩展不自动上传；页面右下角出现「JavSP 榜单回传」面板。
4. 用户点击面板按钮后，content script 才按原顺序提取当前页番号、标题、原站链接和封面，background 以浏览器登录 Cookie 回传；不读取、不发送整页 Cookie。
5. JavSP 校验后替换同一 `source + period` 的 ranking cache。回到 JavSP 页面会自动轮询请求状态并刷新榜单，显示「浏览器导入 · 时间」与来源页面链接。
6. 验证未完成、回传失败、令牌过期/已用、周期或域名不符、权限不足时，旧榜和最后成功数据保持不变。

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
  "source": "javlibrary_top",
  "period": "monthly",
  "source_url": "https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1",
  "page_url": "https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1#javsp_import=…",
  "expires_at": "2026-12-08T03:10:00+00:00",
  "ttl_seconds": 300
}
```

查询状态（同一登录会话）：

```http
GET /api/discovery/rankings/import-requests/{token}
```

```json
200 {"state":"pending","source":"javlibrary_top","period":"monthly","expires_at":"…","count":0,"imported_at":null}
```

扩展回传（同一登录会话；token 成功使用后立即失效）：

```http
POST /api/discovery/rankings/import
Content-Type: application/json

{
  "token": "…",
  "source": "javlibrary_top",
  "period": "monthly",
  "page_url": "https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1#javsp_import=…",
  "items": [
    {"rank":1,"code":"ABC-001","title":"…","source_url":"https://www.f101w.com/cn/…","cover":"https://pics.dmm.co.jp/…"}
  ]
}
```

```json
200 {"ok":true,"source":"javlibrary_top","period":"monthly","count":25,"imported_at":"…","fetched_at":"…","source_url":"https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1"}
```

校验与拒绝：

- `401` 未登录；`403` 非管理员/编辑；`404` token 不存在或不属于当前会话。
- `410` token 过期或已使用；`422` source/period 与 token 或页面不一致、非第一页、非 `f101w.com`/`javlibrary.com`、条目少于 20、番号格式错误、重复、顺序不一致、周期不符。
- 所有失败路径不写 ranking cache；只有成功导入才替换 `source:period` 条目并记录 `imported_at` / `import_origin=browser`。

## 扩展

- `extension/manifest.json`：Manifest V3；JavDB 与 `f101w.com` / `javlibrary.com` 内容脚本；`storage` 权限；按需 NAS host 权限。
- `extension/content.js`：从 URL 路径识别 `vl_bestrated.php` / `vl_mostwanted.php`，从 `mode=1/2` 识别月/总榜；显示回传面板；仅在点击后提取并按原顺序发送；页面结构与周期不符时禁用。
- `extension/background.js`：校验来源标签页同源，携带浏览器登录 Cookie 调用 JavSP；不接收/不转发 Cookie 内容；处理 401/403/410/422。
- `extension/README.md`：Chrome / Edge 解压加载、授权、登录、JavLibrary 流程与限制。

## 测试

后端：

```text
python -m pytest tests/test_ranking_import.py -q
7 passed, 6 subtests passed
```

覆盖成功导入、月/总榜隔离、错误周期、错误域名/榜单/第二页、19 条、重复/非法番号/顺序错误、201 条、过期、重放、未知 token、跨会话、未登录、普通角色、旧榜保留、已入库/封面/跳转沿用。

前端/扩展：

```text
cd frontend
npm run typecheck
npm test                                  # 74 passed
npm run build
node tests/javlibrary-extension-content.browser.cjs
node tests/javlibrary-browser-refresh.browser.cjs
```

- 扩展提取测试用本地 fixture 榜单页，验证来源/周期、25 条原顺序、token fragment、点击前零请求、点击后 payload 不含 Cookie、19 条/无 mode/第二页禁用、回传失败提示。
- 页面测试桌面/手机覆盖「浏览器刷新」入口、一次性 token 打开新页、状态轮询、导入时间显示、月/总榜隔离、过期失败保留旧榜。

截图：

- `docs/reports/javlibrary-browser-refresh/desktop-monthly-imported.png`
- `docs/reports/javlibrary-browser-refresh/desktop-total-expired.png`
- `docs/reports/javlibrary-browser-refresh/mobile-monthly-imported.png`
- `docs/reports/javlibrary-browser-refresh/mobile-total-expired.png`

## 未验证

- 未连接真实 JavLibrary / f101w 成功页面；线上仍可能被 Cloudflare 拦截，真实 DOM 结构需用户在完成人机验证后手动验证。
- 未在真实 Chrome / Edge 中加载解压扩展并完成端到端回传；扩展使用本地 fixture + Playwright 验证提取和页面流程。
- 未验证 HTTPS 自签名证书、真实 NAS 登录态、扩展 host 权限弹窗；未部署生产。
- 未自动绕过任何人机验证或验证码。

本次代码提交 SHA 见 worker_done 回传；本报告随功能分支提交。
