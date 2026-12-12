# E 路线：飞牛状态与交互 P1

基线 `8e8f31b3c7190a0b9b9fdeb6f41812ea8786b80b`，分支 `feat/integration-E-fnos`。

## 提交

| 提交 | 内容 |
|---|---|
| `d54bd71935f4a142f04c1dde0ccab2f8ac07d00f` | `test(fnos)`：新增 `frontend/tests/fnos-summary.test.ts`，先锁定两个入口共用同一状态 |
| `220bbbac71935b18ec93633f5b59af8f43d744e5` | `refactor(fnos)`：摘要改由状态映射派生，删除重复的 `Sync` 类型 |

改动文件：`frontend/src/features/fnos/status.ts`（新增）、`frontend/src/features/fnos/model.ts`、`frontend/src/pages/FnosBridge.tsx`、`frontend/src/ui.tsx`、`frontend/src/types.ts`、`frontend/tests/fnos-summary.test.ts`（新增）。未动共享脚本、全局 CSS、路由、依赖和 CI。

## 缺陷位置（基线）

- `frontend/src/ui.tsx:156` 的 `SyncPanel` 直接查询 `'/api/fnos-bridge/status'`，并以 `frontend/src/types.ts:114` 的 `Sync` 类型和一份独立的三元链推导文案。
- `frontend/src/features/fnos/model.ts:59` 的 `BridgeStatus` 才是完整响应；完整页 `pages/FnosBridge.tsx:22` 另有一份排序不同的 `statusText`。
- 同一运行的优先级不一致：摘要先判 `resume_pending` 再判 `auto_sync_pending`，完整页与 `bridgeState` 相反；摘要对阻断项没有状态，但会显示与完整页不同的错误文案。

## 实现

- `model.ts` 新增 `bridgePhase`（唯一优先级：`syncing` → `blocked` → `auto-pending` → `resume-pending` → `errored` → `partial` → `idle`），`bridgeState` 由它派生；新增 `runCounts`，`runSummary` 复用；新增 `fnosTabs(canManage)`，权限受限时不产出“工具”管理入口。
- 新增 `features/fnos/status.ts`：`BridgeSummary` 只含 `phase`、`state`、`mode` 和 `lastRun`（`dry_run`、`mode`、`scope`、`auto_full`、`baseline_created`、`updated`、`skipped`、`failed`、`error`，均为可选），不含 `settings`、`preflight`、`logs_tail`；`summaryText` 与完整页 `statusText` 同用 `bridgePhase`。
- `ui.tsx` 的 `SyncPanel` 改用 `bridgeStatusPath`，类型改为 `BridgeStatus`，经 `bridgeSummary`/`summaryText` 渲染“状态 · 文案”；`types.ts` 删除 `Sync`。
- 请求：两处本就使用同一查询键 `['/api/fnos-bridge/status']`，生产构建实测同一次挂载只有 1 个请求；开发模式因 `StrictMode` 双挂载会出现 2 个，属开发期行为，未新增合并在途查询。启动确认逻辑（`pages/FnosBridge.tsx` 运行后 6 次轮询等待 `syncing` 或新 `runKey`）保持不变。

## 命令与结果

基线（改动前）：

```bash
npm --prefix frontend test          # 99 pass / 0 fail
npm --prefix frontend run typecheck # 通过
python -m pytest -q tests/test_fnos_bridge_api.py tests/test_fnos_automation.py  # 22 passed
```

改动后：

```bash
npm --prefix frontend test          # 109 pass / 0 fail（新增 10 条）
npm --prefix frontend run typecheck # 通过
python -m pytest -q tests/test_fnos_bridge_api.py tests/test_fnos_automation.py  # 22 passed
```

`fnos-summary.test.ts` 覆盖：空历史、同步（全库/增量）、待恢复、自动等待（与待恢复同时存在时取自动等待）、试运行、部分失败、失败错误、阻断项、403 无权限、离线、迟到响应；每个场景断言摘要与完整页的状态标签、语气与计数一致，且摘要不携带配置、路径或日志。

## 浏览器验证

隔离环境：`scripts/next_preview.py --port 8391 --login-free --task-detail --fixture-parent <临时目录>`（临时数据目录，独立端口），前端由临时 Vite 根目录经 `/@fs` 加载源码，`/api` 代理到该服务；每个场景用不同查询串强制整页加载以清空缓存。截图目录 `C:\Users\CRUZ\AppData\Local\Temp\javsp-E-shots\`：

| 截图 | 场景 |
|---|---|
| `01-workbench-idle.png` | 真实后端，空闲工作台（阻断项） |
| `02-workbench-syncing.png` | 模拟同步中，轮询 1 秒 |
| `03-summary-partial-film.png` | 影片详情“管理与诊断”内的摘要 |
| `04-workbench-partial.png` | 同一运行在完整页的状态与计数 |
| `05-workbench-late-response.png` | 刷新并发与迟到响应后仍为最新状态 |
| `06-workbench-offline.png` | 断网 |
| `07-workbench-forbidden.png` | 403 无权限 |
| `08-workbench-operator.png` | operator 角色，无“工具”入口 |

请求数（请求拦截计数）：

| 场景 | 结果 |
|---|---|
| 空闲 60 秒 | 6 次 `GET /api/fnos-bridge/status`（10 秒间隔） |
| 同步中 60 秒 | 59 次（1 秒间隔，窗口 60014 ms） |
| 点击“刷新状态” | 1 次 GET，`POST /api/fnos-bridge/run` 0 次 |
| 生产构建：影片详情挂载 | 1 次；切到飞牛页 0 次；返回 0 次（15 秒内复用缓存） |
| 刷新并发（两次连点，首个响应延迟 2 秒） | 发出 4 次，取消 1 次；最终显示新数据且 1.5 秒后未回退 |
| 摘要 ↔ 完整页往返 | 摘要“上次同步有失败 · 上次同步 · 增量 · 更新 1 · 跳过 4 · 失败 2”，完整页 chip“上次同步有失败”，统计 增量/1/4/2，往返后文本一致 |

权限：以 `preview`（operator）登录后访问 `?tab=tools`，`#fnos-tab-tools` 数量为 0、`#fnos-panel-tools` 不存在，仍停留在同步设置；管理员保留该入口。

## 未验证

- 真实飞牛影视数据库与真实 SMB/NAS 的同步运行；浏览器场景中的同步中、待恢复、自动等待、试运行、部分失败均为拦截响应构造。
- 移动端/深色/隐私切换下的摘要外观；本路未改样式，仅沿用 `.sync-panel` 与完整页文案。
- 请求数只在本地实测：生产构建 1 次/挂载，开发模式 2 次属 `StrictMode`，未在 CI 复核。
- 摘要新增的状态标签未使用完整页的彩色 chip 样式（影片页不加载 `fnos.css`），只显示文本标签。

## 撤销

按提交逆序回退即可，无数据或接口迁移：

```bash
git revert 220bbbac71935b18ec93633f5b59af8f43d744e5
git revert d54bd71935f4a142f04c1dde0ccab2f8ac07d00f
```

只回退实现而保留测试会因 `features/fnos/status.ts` 缺失而失败，二者应成对回退。