# C · 发现页人工验证入口与续跑

- 分支：`feat/manual-verify-C-discovery`（工作分支 `cruz0407/manual-C`）
- 基线：`a39484325a7ad2dd65b9e63481904b411d3de157`
- 实现提交：`3c4e47673575598ad7de21ef7b1d0016e3117522`
- 测试提交：`0a7e548282232c0e46668b08f16c8e29f57dfb0a`
- 代码与测试头：`0cd5e6154c11e979b422bff63197b499080038ad`（其后仅本报告的 SHA/文档更新）
- 回退：`git revert 0cd5e6154c 0a7e548282 3c4e476735` 或回到基线 SHA；无数据迁移、无配置文件改动。

## 契约

新增路由全部挂在现有 `discovery_api.router`，`server.py` 无需改动（已 `include_router`）。

| 方法 | 路径 | 权限 | 请求/响应 |
|---|---|---|---|
| POST | `/api/discovery/rankings/verification` | `require_admin` | `{source,period}` → 202 `{id,state,source,period,host,session_id,expires_at,error,error_code}` |
| GET | `/api/discovery/rankings/verification/{id}` | `require_admin` | 同上；`state` 为 `starting\|waiting\|verifying\|done\|expired\|cancelled\|failed` |
| DELETE | `/api/discovery/rankings/verification/{id}` | `require_admin` | 取消并返回最终记录 |

`GET /api/discovery/rankings` 和 `GET /api/discovery` 在明确 Cloudflare 挑战时返回 200，chart 增加：

```json
{"error_code":"challenge","verification":{"available":true,"source","period","host","url"}}
```

普通登录、429、普通 403、断网、未收录仍是错误（`/rankings` 为 502），只带 `error_code` 区分，不给 `verification` 入口。

会话对接：C 调 `browser_manager.manager.register_scope('discovery:<随机串>', 300)`，所以 `GET /api/manual-browser` 的 `sessions[].scope` 以 `discovery:` 开头；`session_id` 同时由 C 的状态接口返回。验证完成、取消、过期、失败都调用 `close_scope`。B 的验证中心监听 `window` 事件 `javsp:manual-verification:open`，`detail.session_id`。C 不复制桌面/倒计时。

## 行为

- 明确挑战：`cf-mitigated: challenge`，或 403/200 页面含 `Just a moment`、`challenge-platform`、`cf_chl_opt` 等标记。普通 Cloudflare 403（无挑战标记）归 `forbidden`。
- 长等待：`RankingCache.get` 只在读/写缓存和 in-flight 记账时持锁，网络读取与人工等待在锁外；浏览器任务本身在后台线程运行，原 HTTP 请求立即返回。
- 缓存：挑战失败只记录 `error/error_code/last_attempt`，保留上次 items；验证成功只写浏览器最终同站页面。`verified_url_matches` 校验 host、周期、页码；挑战页、异站页、错页不写。
- 单页来源（javdb/fc2）写完整缓存；多页来源（more_hot/javlibrary_*）写独立首页快照，完整旧榜单不被覆盖。
- 只读：验证 URL 由内置 `source/period` 生成，不接受任意 URL；仅同 host 登录 Cookie 进入浏览器，Cloudflare 挑战 Cookie 不进入请求，也不向 `requests` 回传。
- 同一 `source+period` 已有进行中的验证时，管理员再次点击复用同一记录，不新开浏览器。

## 前端

- 发现页只在 `verification.available` 时显示“来源站要求人机验证”，与登录/429/403/断网/未收录文案分开。
- 管理员看到“人工接管验证”；操作员只看到“需要管理员在验证中心人工接管”，没有入口按钮。
- 验证完成后只失效当前 `source/period` 的 `rankings` 与 `first-page` 查询，URL 的 `source/period` 参数不变。
- 组件：`frontend/src/features/discovery/VerificationNotice.tsx`（仅入口/状态，不含远程桌面）。

## 验证

基线（`a394843`，临时 worktree）：

```
python -m pytest -q tests/test_manual_browser.py tests/test_manual_browser_api.py tests/test_discovery_subscriptions.py
33 passed, 5 subtests passed
```

实现后：

```
python -m pytest -q tests/test_discovery_verification.py
13 passed, 8 subtests passed

python -m pytest -q tests/test_manual_browser.py tests/test_manual_browser_api.py tests/test_discovery_subscriptions.py tests/test_discovery_verification.py
46 passed, 13 subtests passed

python -m pytest -q tests/test_javranking.py tests/test_ranking_import.py
26 passed, 10 subtests passed

npm --prefix frontend run typecheck
通过

npm --prefix frontend test
109 passed, 0 failed

npm --prefix frontend run build
成功

cd frontend && node tests/discovery-verification.browser.cjs
discovery verification browser test passed
```

浏览器测试使用 `tests/discovery_verification_preview.py`：真实 FastAPI + React，仅把 `manual_manager` 替换成本地等待/返回同站页的桩。覆盖桌面 1440、手机 390 的管理员挑战→恢复→筛选保留，以及操作员无入口。截图：

- `docs/previews/manual-verification-C/desktop-challenge.png`
- `docs/previews/manual-verification-C/desktop-recovered.png`
- `docs/previews/manual-verification-C/desktop-operator.png`
- `docs/previews/manual-verification-C/mobile-challenge.png`
- `docs/previews/manual-verification-C/mobile-recovered.png`
- `docs/previews/manual-verification-C/mobile-operator.png`

单元/API 覆盖：挑战/登录/429/403/断网/404 分类、挑战不污染缓存、慢读取不持缓存锁、异站/错页/挑战页拒绝写入、多页快照保留完整榜单、非管理员 403、取消收回 scope、过期保留旧榜、进行中请求合并。

## 未验与限制

- 本机无容器 Chromium/Xvfb/noVNC，真实远程桌面、真实外站挑战未跑；浏览器测试用桩替代桌面，E 的完整镜像验收仍是必需项。
- 多页来源验证后只写入首页快照；剩余页不复用浏览器会话继续抓取，旧完整榜单保留，UI 可切换。未实现跨页续跑。
- B 的 `features/manual-verification` 尚未落地；本分支不 import，避免 typecheck/build 失败。C 只发 `javsp:manual-verification:open` 事件，整合时由 E/B 接消费端。
- 未做生产 NAS、外站、部署；未推 main、未更新 latest。