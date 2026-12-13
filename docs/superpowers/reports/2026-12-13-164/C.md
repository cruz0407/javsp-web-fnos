# 164 C：飞牛模式/计数显示与单次提交

基线 `2e402c00d051aa55ad59634c71e7719c50959892`；候选分支 `fix/164-C-fnos-ui`。
文件范围：`frontend/src/pages/FnosBridge.tsx`、`frontend/src/features/fnos/status.ts`、`frontend/tests/fnos-round.test.ts`。
未改 `main.tsx`、`History.tsx`、`model.ts`、runner、Dockerfile、CI、`server.py`。

## 复现

按报告回合构造状态负载（全库 23:34:11 完成、更新 89、增量队列 0；随后 23:34:22 查看页面），
在 `frontend/tests/fnos-round.test.ts` 先写红测，读旧实现：

| 场景 | 旧行为（红） | 证据 |
| --- | --- | --- |
| 全库运行结束、`current_mode` 已清空 | `bridgeSummary().mode` 回落 `incremental`（影片页摘要印“增量”） | `status.ts` 旧第 66 行 `status.current_mode === 'full' ? 'full' : 'incremental'` |
| 定时全库正在运行 | 进度标题印“正在同步 · 增量”（`current_mode='scheduled'` 不等于 `'full'`） | `FnosBridge.tsx` 旧 `CurrentProgress` 第 59 行同一回落 |
| 刷新页面 / 切页后 | 客户端 `activeRun` 状态丢失，运行中只按 `current_mode` 猜模式，开始时间未知 | 旧 `useState<RunRequest>()` 无服务端恢复路径 |
| 空队列增量完成 | 只能看到“已更新 0”，没有“无变化”表述，读者误读为沿用上次 89 | `model.ts` 的 `runSummary` 只印 `已更新 N` |
| 本轮日志 | `logs_tail` 直接渲染，新一轮刚开始时是上一次“同步结束（全库/全库）：成功 89”尾巴 | 旧 `CurrentProgress` 直接 `data.logs_tail.join()` |
| 迟到/旧响应 | 无单调守卫；点击前发出的状态响应可把面板拉回上一轮 | 旧代码无 round 采纳逻辑 |
| 重复提交 | 依赖 `launchLock`，但 `onError` 与点击同帧的第二次提交未显式挡 `run.isPending` | 旧 `start()` 守卫 `if (!ready \|\| launchLock.current)` |

## 修复

新增 `status.ts` 的“本轮”模型（纯函数，可测）：

- `roundOf(status)`：`syncing` 时用 `incremental.last_batch`（`status='running'`）的 mode/scope/started_at/total，
  回退 `current_mode`；结束后只用 `last_run` 的 `mode`/`scope`/`auto_full`，不再拿 `current_mode` 猜。
  模式映射：`manual|full` → 全库/增量，`scheduled|scrape-batch` → 自动（带范围），`resume` → 重试。
- `pendingRound(...)` + `adoptRound(...)`：点击后立即显示“已提交”占位；只采纳开始时间不早于点击、
  或结束时间不早于当前展示回合的响应。迟到的旧状态不会回退面板。
- `roundCountsText` / `roundHeadline`：本轮 counts（更新/跳过/失败/检查/无变化/待处理 前→后）与
  开始/结束；空跑明确“无变化”“本轮没有需要处理的条目”。
- `roundImages`：从本轮 `results[].detail` 的 `图片 N` 汇总“封面/背景 写入 · 未写入 · 失败”，
  明细被截断时标注合计可能偏小；`roundImageWarning` 在未写入/失败 > 0 时提示“飞牛影视可能仍显示旧海报”
  并给重试入口（增量；重刮后签名变化即可重新处理）。
- `roundLogs`：以最后一次“开始…同步（范围：…”为界；长时间运行把该行挤出 5 行尾巴时，
  以最后一次“同步结束（”为界，绝不再显示上一轮日志。
- `statusText` / `bridgeSummary`：改为复用本轮模型，结束态印本轮结果或“无变化”，
  全库结束后不再回落“增量”。

`FnosBridge.tsx`：删除客户端 `activeRun` 猜测，改为 `round` 状态 + `adoptRound` 采纳；
`CurrentProgress` 渲染“本轮模式/范围/本轮计数/开始/结束/图片”，封面缺口告警与重试按钮；
`start()` 增加 `run.isPending` 守卫，两次同帧点击只发一次 POST（Playwright 实测 1 次）。
本轮块不携带设置、路径或原始日志，隐私范围与影片页摘要一致。

## 验证

- `frontend/tests/fnos-round.test.ts`（新增 10 例）：全库结束模式、定时全库、无变化、图片写入/缺失/失败、
  截断、点击前旧响应、迟到响应、服务端新回合采纳、刷新后重建、日志归属。
- `npm run typecheck` 通过；`npm test` 142/142（原 132 + 新增 10）。
- 后端未改：`python -m pytest tests/test_fnos_bridge_api.py tests/test_fnos_automation.py -q` → 22 passed。
- Playwright（临时脚本，跑完删除）在 `scripts/next_preview.py` 上以路由模拟状态，桌面 1440×900 与手机 390×844：
  - 全库结束：标题“本轮已结束 · 全库”，计数“更新 89 · 跳过 0 · 失败 0 · 检查 89 · 无变化 0 · 待处理 0 → 0”，
    图片“写入 3 · 未写入 1 · 失败 1”，告警含“旧海报”，空闲不显示日志；
  - 定时全库运行中：“正在同步 · 自动 · 全库”，开始时间来自 batch，日志只含本轮“开始定时同步”，
    不含上一轮“成功 89”；
  - 空跑：“本轮已结束 · 增量 · 无变化”“本轮没有需要处理的变更”，计数全 0，不显示截断提示；
  - 双击确认：POST 恰 1 次；点击前的旧全库/旧增量响应不会替换“已提交同步 · 增量”。

## 服务端 diff

无需改 `server.py`；`status()` 现有字段（`last_run.mode/scope/started_at/pending_before/after`、
`incremental.last_batch`、`logs_tail`）已足够驱动本轮显示。

只有“海报 vs 背景”逐项真实计数还缺数据：runner 把 poster 与 fanart 合成一个 `图片 N`，
旧海报留在库内时无法从结果区分。若整合者要精确到海报，建议（未应用，属 runner 写路径，B 的边界）：

```diff
--- a/javsp_web/fnos_bridge/runner.py
+++ b/javsp_web/fnos_bridge/runner.py
@@ def run_once(...)
         "plot_backfill_skipped": 0,
+        "artwork_written": 0,
+        "artwork_missing": 0,
+        "artwork_failed": 0,
```
并在 `handle_nfo` 返回 `artwork` 同时返回 poster/fanart 是否写入；`summary` 逐条累加后
`status.last_run` 即可直接给出海报数，前端 `roundImages` 优先读新字段、回退现有解析。

## 未验证 / 已知限制

- 真机 fnOS 数据库与 `/trim/img` 写入未在本机复验；“旧海报仍在”的场景用模拟负载验证展示与提示逻辑。
- 试运行进行中若刷新页面，`current_mode` 不含 `dry_run`，面板显示“进行中”而非“试运行”（客户端占位符仍正确）。
- 两个浏览器标签同时确认同步仍可能各自 POST；服务端 409 会拒绝第二个，未做跨标签互斥。
- `History.tsx` 的“同步记录”摘要仍由 `model.ts` 的 `runSummary` 渲染，不在本次文件边界内；
  本轮面板已独立给出无变化与图片状态。

## 回退

`git revert` 本分支的测试、实现与文档提交即可；不涉及数据迁移、后端或构建产物。