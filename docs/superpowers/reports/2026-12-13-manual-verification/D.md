# 路线 D：刮削任务验证与续跑

基线 `a39484325a7ad2dd65b9e63481904b411d3de157`，分支 `feat/manual-verify-D-scrape`。本路只改任务适配层与任务详情；未改 `main.tsx`、`server.py`、全局 CSS、`browser_manager`/`vnc_proxy`、Dockerfile。

## 契约

`GET /api/tasks/{id}` 详情新增只读字段 `manual_verification`：

```json
{"supported": true, "reason": "", "enabled": true, "timeout": 180, "hint": ""}
```

- `supported`：该任务类型是否有独立的人工验证任务令牌。普通刮削与智能补漏的刮削子任务为 true。
- `enabled` / `timeout`：读取任务创建时写入的 `task-config/<id>.yml` 快照，`timeout` 与 `register_scope` 一致，整数、30–300，缺省 180。预设之后变化不会改写已排队任务。
- `hint`：未启用时给出 `设置 → 预设 → 网络` 的位置；前端只展示，不写回。
- 不含 session、令牌、URL、Cookie。会话仍由 A 的 `GET /api/manual-browser` 提供，`scope` 等于任务 ID，`expires_at` 为 epoch 秒。

给 E 的 `tasks.py` 唯一 hunk（`get_task()`，`catalog_detail` 回退之后）：

```python
    if task is not None:
        from .manual_verification_task import describe as manual_verification_state

        task["manual_verification"] = manual_verification_state(task)
```

## 支持范围

| 入口 | 支持 | 依据 |
|---|---|---|
| 普通刮削 / 智能补漏的刮削子任务 | 是 | 子进程带 `JAVSP_MANUAL_BROWSER_TOKEN`，`fallback → manual_solve`；scope 为子任务 ID |
| 单源测试（`/api/crawler-config/test`） | 是，但不是任务 | scope 为 `crawler-test-<uuid>`，不在任务详情展示；设置位置与超时同样来自预设 |
| 补简介（copy） | 否 | `_run_copy_task` 在 Web 进程内调用来源，没有逐任务令牌；并发 copy 若写 `os.environ` 会串令牌，故不改 |
| 补预览 / 扫描 / 智能补漏批次 / 补图 | 否 | 不访问来源详情页；批次只创建子任务 |

不支持的路径在任务详情显示一句原因，不出现“打开验证”按钮。

## 前端行为

`frontend/src/features/task/ManualVerification.tsx`（TaskInspector 内联面板）：

- 仅管理员订阅 `/api/manual-browser`，只在任务运行且快照已启用时轮询 2 秒；操作员不请求该接口。
- 显示站点、`等待人工验证 / 正在打开浏览器 / 等待其他验证结束`、`剩 m:ss` 倒计时（`expires_at` epoch 秒）。
- “打开验证窗口”用 `<dialog>` 内嵌 `/google-browser/vnc.html?...path=api/manual-browser/<id>/desktop`（复用 server.py 已挂载的 noVNC 与同源 WebSocket）；关闭只销毁 iframe，不取消会话。
- “跳过本站验证”调用 `DELETE /api/manual-browser/{id}`；文案明确只影响该站点、任务继续。
- 会话消失、超时或跳过都不显示成功；成功仍由任务终态、同片解析与实际写入决定。
- 刷新后从服务端会话列表恢复，不写 localStorage。

## 验证

基线（改前）：`python -m pytest -q tests/test_manual_browser.py tests/test_manual_browser_api.py tests/test_discovery_subscriptions.py` → 33 passed, 5 subtests。

改后同命令加 D 回归：53 passed, 5 subtests（新增 `tests/test_manual_verification_task.py` 20 项）。

`tests/test_manual_verification_task.py` 覆盖：

- 超时上下界与非法值、`register_scope` 一致；
- 支持矩阵，copy 原因给出普通刮削/单源测试替代；
- 启用/未启用、快照重读、坏 YAML、`network` 内存回退、不修改任务对象、详情字段不含令牌/URL；
- `get_task` 详情字段（真实 task_store）；
- 第二来源不被阻塞：第一个爬虫抛 `SiteBlocked('人工验证已取消')`，同一影片仍只采用第二个来源的成功结果（复用 `parallel_crawler` 离线 harness）；
- 适配层重复调用不写任务目录。

前端：`typecheck` 通过；`npm test` 117 通过（新增 `frontend/tests/manual-verification.test.ts` 8 项）；`build` 通过。

真实浏览器 `tests/next_manual_verification_browser.cjs`（`scripts/next_preview.py --task-detail --login-free`，Playwright Chromium，1440×900 与 390×844）：

- 等待会话：倒计时递减、站点显示、打开 dialog 的 iframe 指向 noVNC 路径、关闭 dialog 后 iframe 移除且会话未取消、刷新后恢复；
- 跳过：发出一次 DELETE，面板消失，任务仍为“处理中”；
- 过期：`expires_at` 到点后显示“等待任务收回”，不宣称成功；
- 未启用：显示 `设置 → 预设 → 网络` 与预设链接，不请求会话列表；
- 补简介：显示不支持原因，无接管按钮；
- 操作员：不请求 `/api/manual-browser`，无按钮；
- 手机：390px 无横向溢出，dialog 边界在视口内。

截图：`manual-verify-desktop-waiting.png`、`manual-verify-desktop-dialog.png`、`manual-verify-desktop-disabled.png`、`manual-verify-mobile-dialog.png`（本目录）。Windows 无 `/usr/share/novnc`，iframe 内容显示 StaticFiles 缺失；容器内的真实桌面由 E 验收。

## 未验证 / 限制

- 真实容器 noVNC 桌面操作、真实 Cloudflare 挑战、第二来源实站并发：本机无 Docker/Xvfb，未验，留 E。
- 单源测试不是任务，任务详情不展示；其 scope 与 API 行为沿用既有实现。
- 补简介按不支持处理；若后续要支持，需要把令牌改为逐任务参数而不是 `os.environ`。
- 重启找回依赖服务端内存会话；Web 进程重启后旧会话消失，任务由既有 `recover_interrupted_tasks` 处理，本路未新增持久化。

回退：`git revert` 本路提交即可，基线 `a394843`。未推 main、未更新 latest、未部署。