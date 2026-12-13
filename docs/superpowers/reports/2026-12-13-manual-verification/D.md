# 路线 D：刮削任务验证与续跑

基线 `a39484325a7ad2dd65b9e63481904b411d3de157`，分支 `feat/manual-verify-D-scrape`。
本路只改任务适配层、任务详情与资料来源页的测试入口；未改 `main.tsx`、全局 CSS、
Dockerfile，也未改 `main`、`latest` 或部署。

## 提交

| 提交 | 内容 |
|---|---|
| `728d23c7a9` | 合入 A 的 `feat/manual-verify-A-session` `d98f7085`（会话回收、单一桌面查看者、同会话重连） |
| `59422c0756` | 单源测试改为可查询任务；补简介获得逐任务人工验证绑定；支持矩阵、前端入口与回归测试 |
| 本报告提交 | 记录契约、证据与剩余限制 |

## 契约

`GET /api/tasks/{id}` 详情新增只读字段 `manual_verification`（`tasks.py get_task()` 仍只有
最初约定的 4 行 hunk）：

```json
{"supported": true, "reason": "", "enabled": true, "timeout": 180, "hint": ""}
```

- `supported`：该任务是否持有自己的浏览器 capability。
- `enabled` / `timeout`：读取任务创建时的 `task-config/<id>.yml` 快照；`timeout` 与
  `register_scope` 一致，整数、30–300，缺省 180。预设后续变化不会改写已排队任务。
- `hint`：未启用时给出 `设置 → 预设 → 网络` 的位置；前端只展示，不写回。
- 不含 session、令牌、URL 或 Cookie。会话仍由 A 的 `GET /api/manual-browser` 提供，
  `scope` 等于任务 ID，`expires_at` 为 epoch 秒。

## 支持范围（本次补齐）

| 入口 | 支持 | scope / capability |
|---|---|---|
| 普通刮削 | 是 | 子进程 `JAVSP_MANUAL_BROWSER_TOKEN`，scope = 任务 ID |
| 智能补漏的刮削子任务 | 是 | 子任务本身就是普通刮削任务，scope = 子任务 ID |
| 智能补漏批次（`gap`） | 否 | 批次本身不联网，只创建子任务；详情提示打开子任务 |
| 单源测试 `/api/crawler-config/test` | 是 | 请求期间存在可查询的 `crawler_test` 任务，scope = 该任务 ID |
| 补简介（copy） | 是，逐任务绑定 | Web 进程内 `register_scope(task_id)`，capability 只在该次抓取调用内生效 |
| 补预览 / 扫描 / 补图 | 否 | 不读取来源详情页 |

单源测试：

- 浏览器生成 `crawler-test-<12hex>` 并随请求提交；服务端校验它未占用，写入一条
  `task_type=crawler_test` 的运行中任务，`config_path` 指向本次测试配置。
- 等待人工验证期间，其他标签页可直接 `GET /api/tasks/<id>` 打开同一任务；刷新后按 A 的
  会话列表恢复验证窗口。任务结束后记录删除，不污染工作台列表。
- 响应新增 `task_id`；未启用人工验证时不注册令牌，任务详情显示 `enabled=false`。

补简介：

- `_run_copy_task` 按任务快照启用状态调用 `browser_manager.register_scope(task_id, timeout)`，
  在 `finally` 中 `close_scope(task_id)`。
- `movie_copy.fetch_copy(..., manual=...)` 只把该 capability 传给抓取调用；
  `vendor/JavSP/javsp/flaresolverr.py` 用 `contextvars` 读取本次调用，不再读/写
  `os.environ`，并发 copy 任务不会串令牌或桌面。
- 取消（`_cancelled_tasks` / 状态已 cancelled）在取数前、取数后与异常分支都只标记
  cancelled；超时或取消不会写 NFO，也不会把其他来源的等待算作失败。

## 前端行为

`frontend/src/features/task/ManualVerification.tsx`（TaskInspector 内联面板）：

- 仅管理员订阅 `/api/manual-browser`，只在任务运行且快照已启用时轮询 2 秒。
- 显示站点、`等待人工验证 / 正在打开浏览器 / 等待其他验证结束`、`剩 m:ss` 倒计时。
- “打开验证窗口”用 `<dialog>` 内嵌 noVNC；关闭只销毁 iframe，不取消会话。
- “跳过本站验证”调用 `DELETE /api/manual-browser/{id}`；只影响该站点。
- 会话消失、超时或跳过都不显示成功；成功仍由任务终态、同片解析与实际写入决定。
- 刷新后从服务端会话列表恢复，不写 localStorage。

资料来源页 `Crawlers.tsx`：

- 开始测试时生成任务 ID 并轮询该任务详情；显示“已作为任务运行”与任务详情链接。
- 任务详情面板沿用同一 `ManualVerificationPanel`，因此单源测试、补简介、普通刮削的入口
  和 B 的 `scope` 契约一致。
- 未启用预设显示设置位置；操作员没有入口，也不请求会话列表。

## 验证

基线（改前）D 命令：

```
python -m pytest -q tests/test_manual_browser.py tests/test_manual_browser_api.py \
  tests/test_discovery_subscriptions.py
33 passed, 5 subtests
```

改后（同一命令 + D/A 回归 + 本路调用方）：

```
python -m pytest -q tests/test_manual_browser.py tests/test_manual_browser_api.py \
  tests/test_discovery_subscriptions.py tests/test_manual_verification_task.py \
  tests/test_manual_verification_binding.py tests/test_movie_copy.py \
  tests/test_smart_copy.py tests/test_flaresolverr_api.py tests/test_config_access.py
149 passed, 13 subtests
```

补充调用方：

```
python -m pytest -q tests/test_smart_gap.py tests/test_task_store.py
85 passed, 6 subtests
```

前端：

```
npm --prefix frontend run typecheck   # 通过
npm --prefix frontend test            # 118 passed
npm --prefix frontend run build       # 通过
```

浏览器夹具 `tests/next_manual_verification_browser.cjs`（`next_preview.py --task-detail`，
Playwright Chromium，1440×900 与 390×844）：

- 等待会话：倒计时、站点、打开/关闭 dialog、刷新找回；
- 跳过与过期：只结束本站等待，不宣称成功；
- 未启用：显示设置位置，不请求会话；
- 补简介：现在是支持的逐任务入口，出现“打开验证窗口”，刷新后找回；
- 单源测试：`crawler_test` 任务出现同一入口，刷新后会话找回；
- 补图：显示不支持原因，无接管按钮；
- 操作员：不请求 `/api/manual-browser`；
- 手机：390px 无横向溢出。

Windows 无 `/usr/share/novnc`，iframe 内容显示 StaticFiles 缺失；容器内真实桌面仍由 E 验收。

`tests/test_manual_verification_binding.py` 新增 12 项：

- 单源测试创建可查询的 `crawler_test` 任务，scope 等于任务 ID，结束后删除；
- 另一个请求可在测试等待期间按 ID 读取该任务（可续跑）；
- 未启用预设不注册令牌；已占用 ID 返回 409；操作员返回 403；
- copy 任务注册并撤销自己的 scope，capability 指向内部 fetch；禁用时不传；
- copy 等待超时、取数前取消、取数中取消都不写 NFO；
- 错误番号不写 NFO；第一来源人工等待超时后第二来源仍写入同片简介；
- `contextvars` 断言 `os.environ` 始终没有令牌。

## 未验证 / 限制

- 真实容器 noVNC 桌面操作、真实 Cloudflare 挑战、第二来源实站并发：本机无 Docker/Xvfb，
  留 E。
- 补简介的浏览器接管只覆盖走 `javsp.web.base` 的爬虫来源；`dmm`（GraphQL POST）与
  `jav321`（表单 POST）是直连 API，不经过 HTML 浏览器回退，遇到 403 仍按原有
  blocked/timeout 结果结束。默认文案来源就是这两者，因此默认 copy 任务可能一直不产生
  验证会话。具体阻塞点：浏览器代理只执行 GET 页面；最小可行替代是预设里加入任一
  crawler 文案来源（如 `airavfix`/`javbus`），即可用同一逐任务令牌接管，无需全局令牌。
  该限制已在详情与报告中明确，不把 copy 标成“无绑定”。
- 单源测试是同步 POST；刷新资料来源页会失去客户端生成的任务 ID，但任务与服务端会话仍在，
  可从任务详情链接或任务列表按 ID 继续。未新增持久化。
- 重启找回依赖服务端内存会话；Web 进程重启后旧会话消失，任务由既有
  `recover_interrupted_tasks` 处理，本路未新增持久化。

回退：`git revert 59422c0756`（本路功能与测试）、`git revert 728d23c7a9`（A 合并），
或丢弃分支 `feat/manual-verify-D-scrape`，回到基线 `a394843`。未推 main、未更新 latest、未部署。