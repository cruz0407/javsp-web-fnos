# #163 B · 发现：残留脚本与正常访问优先级

- 分支：`fix/163-B-discovery`（基线 `2e402c00d051aa55ad59634c71e7719c50959892`，未合 main/latest、未部署）
- 测试提交：`a1941174dc5addfda440fab5f2a867d5f1d9abd8`
- 实现提交：`850c253b9f0c0083f1eef49dc387bb935d7aa0de`
- 回退：`git revert 850c253b9f a1941174dc` 或直接回到基线；无数据迁移、无配置变更。

## 根因

`discovery.CHALLENGE_MARKERS` 把裸字符串 `cdn-cgi/challenge-platform` 当作 Cloudflare 挑战页标记。
该路径是 Cloudflare 注入到**正常页面**的 JS 探测脚本（脚本里再创建 script 和隐藏 iframe），
并非挑战文档。于是 JavDB 日榜的 200 正常响应被 `_read_html` 判成挑战：

- 正常 HTTP 永远拿不到页面，只能走人工验证，违背“正常访问优先”；
- 人工验证结果把正常页写回缓存后，下一次普通请求仍可能因旧 entry 的挑战错误被继续展示；
- 挑战失败被 `RankingCache.get` 按 TTL 缓存一小时，60 秒失败节流之后也不重试正常 HTTP。

实测（本机，2026-12-13）：`GET https://javdb.com/rankings/movies?p=daily` 返回 200、
100301 字节，页面含 `cdn-cgi/challenge-platform/scripts/jsd/main.js` 注入脚本和 60 条日榜；
基线 `is_challenge_page` 返回 `True`，修复后返回 `False` 且 `parse_javdb` 解析出 60 条。

## 改动

`javsp_web/discovery.py`

- 挑战标记只保留真正的挑战文档特征：`Just a moment / Checking your browser / Verifying you are human`
  标题、`_cf_chl_opt` / `cf_chl_opt`、`cf-chl-browser|verify|running`、JS-cookie 提示文本；
  删除裸 `cdn-cgi/challenge-platform`。
- `_read_html` 对空白响应单独报 `code='empty'`，与挑战、登录、403 分开。
- `RankingCache.get`：带错误的缓存 entry 只在 60 秒失败节流内直接返回旧榜；
  节流结束后重新走正常 HTTP（TTL 快捷路径只对无错误 entry 生效），修复“旧 entry 卡一小时”。
- `import_verified` 对多页来源也清理失败节流，验证成功后下一次读取可恢复。
- 新增 `stored_timestamp()`：读取完整榜与首页快照的最新时间戳，供“旧请求晚到”判定。

`javsp_web/discovery_api.py`

- 验证任务先原子占位 `source+period` 再启动浏览器：并发点击只开一个桌面。
- 完成路径 `_complete_verification`：在锁内检查任务是否已取消/过期；若缓存已有比验证开始更新的
  正常结果则不再写入；否则只导入一次并关闭等待。导入期间的任何异常都落到
  `failed / verify_failed`，不再让线程死掉后永久 `waiting`。
- 失败分类 `_verification_failure`：登录 `login`、空页 `empty`、超时 `timeout`、
  权限 `permission`、取消 `cancelled`、跳转 `redirect`，其余 `verify_failed`；
  超时/过期分别给 `expired` 状态。
- 普通请求成功（非 stale、无 error）且时间晚于验证开始时，`_supersede_verifications`
  取消等待、关闭会话，正常访问优先；`ranking` 与 `discovery` 两个入口都生效。
- 直接挑战错误也带 `failed_at`，旧缓存不再伪装成刚发生的挑战。

## 命令与结果

基线（仅测试提交，`2e402c00` + `a1941174`）：

```
python -m pytest -q tests/test_discovery_priority.py
15 failed, 2 passed, 2 warnings
```

失败点与预期一致：正常页含残留脚本被判挑战、空白页不报错、旧 entry 不重试、
迟到验证覆盖新结果、取消后仍写入、并发开两个浏览器、登录/空页/超时/权限/取消同码、
异常后永久 waiting、正常成功不关闭等待、验证页重复导入。

实现后（最后一次修改之后）：

```
python -m pytest -q tests/test_discovery_priority.py
12 passed, 5 subtests passed in 6.80s

python -m pytest -q tests/test_discovery_chromium.py
5 passed, 1 skipped in 20.84s

python -m pytest -q tests/test_discovery_priority.py tests/test_discovery_chromium.py \
  tests/test_discovery_verification.py tests/test_discovery_subscriptions.py \
  tests/test_ranking_import.py tests/test_javranking.py tests/test_manual_browser.py \
  tests/test_manual_browser_api.py tests/test_manual_acceptance_fixture.py
110 passed, 1 skipped, 28 subtests passed in 45.66s
```

真实隔离 Chromium（本机 Chrome，独立 `--user-data-dir`，本地中性日榜）：

| 场景 | 结果 |
|---|---|
| 正常页（带 Cloudflare 注入脚本） | 自然加载完成，`parse_javdb` 得 1 条；不再提示验证 |
| 挑战页 1 秒后自动刷新为正常页 | 自然加载自行恢复，会话关闭，不等待管理员 |
| 持续挑战 | 3 秒超时，`expired/timeout` |
| 取消 | 会话可见为 `waiting`，取消后释放，错误含“取消” |
| 已显示日榜 + 隐藏登录弹窗 | 跳过：归路线 A 的 `page_problem`，它仍把密码输入框读成 login |
| 登录页 / 空页 | `page_problem` 分别返回 `login` / `empty`；浏览器端错误细分归 A |

## server.py / 跨路协作

- 本轮**不需要** `server.py` 改动，`discovery_api.router` 已被现有 `include_router` 挂载；
  给 E 的 diff 为空。
- 需要 A/E 确认：`browser_manager.page_problem` 不应把已显示榜单里的隐藏登录弹窗判成
  `login`（当前真实 Chromium 会一直 waiting，直到超时）；同时希望它把登录、空页、权限
  作为不同的 `ValueError` 文本抛出。B 已按“登录/空页/超时/权限/取消”关键词映射错误码，
  A 落地后无需再改 discovery。

## 未验证 / 限制

- 未用真人解决真实外站 Cloudflare 挑战；验证页恢复只用本地中性夹具和桩管理器。
- 未在容器 Chromium/noVNC 桌面实际点击；真实 Chromium 用本机 headless Chrome 验证。
- 多页来源验证后仍只写首页快照，未复用浏览器会话继续抓后续页（与 C 的限制一致）。
- 本机未跑 Docker/CI；未推送 main/latest。

## 回退

- 只回退实现：`git revert 850c253b9f`（恢复旧挑战判定与验证状态机）。
- 连同测试：`git revert 850c253b9f a1941174dc`，或回到 `2e402c00d0`。
- 无新增持久化字段；缓存文件仍是原有 `data/rankings-cache.json` 结构。