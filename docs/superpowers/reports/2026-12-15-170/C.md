# 170-C 巡检结果与无法检测提示

日期：2026-12-15。基线 `bc9cce4e81a14e62c819506005b4dae2c289ab7b`；候选分支 `feat/170-C-thumb-ui`（未推 main/latest，未部署）。

范围：只改前端展示、C 专用测试与报告；未改后端、`runner.py`、`server.py`、`Dockerfile`、CI、共享路由。B 路线后端巡检已在 `feat/170-B-thumb-audit`（`bcfd727e` / `649d1465`），C 按该提交的实际结果契约展示；A 路线只读核验给出的检测边界与配置入口已纳入提示文案（`2026-12-15-170/A.md`）。

## 实现

- 新增 `frontend/src/features/fnos/thumb-audit.ts`：消费 B 的 `last_run.thumb_audit`（`checked/fresh/detected/planned/refreshed/failed/unverified/protected/items/cache`）。按 `round.key` 与 `runKey(last_run)` 核对必须属于本轮，运行中/待提交轮次隐藏上一轮计数。
- 新增 `frontend/src/features/fnos/ThumbAudit.tsx` 与 `thumb-audit.css`：在飞牛同步工作台「当前进度」后展示本轮巡检。
  - 五项计数：检测数（`checked`）、确认旧图（`detected`）、已刷新（`refreshed`）、失败（`failed`）、未能验证（`unverified`）。
  - 四类区分：正常压缩（`fresh`）、无权限（`unverified` 且原因含权限不足 / permission denied）、不可读（无法解码/不可读/未挂载/源图或目标缺失/差异不足以确证）、并发跳过（显式并发/skip 状态或展示图在扫描与解码之间消失 `展示图…No such file/不存在`；B 并发第二次巡检的结果会归到此类）。
  - 无法读取展示图：`cache.mounted === false`、缓存目录不可读、或本轮所有检测项都未能验证时，明确显示「当前环境无法检测旧缩略图」，列出接口（`GET /v/api/v1/sys/img<rel>?w=400` 的只读媒体令牌，或同步状态返回本轮 `thumb_audit`）与只读缓存挂载（`/vol2/trim.media/cache/img -> /trim/cache:ro`，可选 `JAVSP_FNOS_TRIM_CACHE_DIR=/trim/cache`）及检查路径；即使有计数也不显示成功态。
  - 失败可重试：刷新失败/巡检异常/未能验证时显示「重试同步」，复用现有同步确认与 `POST /api/fnos-bridge/run`；`synchronizing`/`ready` 条件沿用现有工作台，运行中按钮禁用、不重复提交。
  - 运行中显示进度提示并隐藏旧结果；完成后由现有状态查询（同步中 1 秒、空闲 10 秒）刷新本轮结果，不新增查询或轮询循环。
  - 复用现有查询：组件只读 props（`status.data` 与 `round`），无新增 `fetch`/`useApi`/定时器；`thumb_audit_status` 为可选的 E 接线字段，仅用于首次同步前展示缓存挂载边界。
  - 隐私/键盘/窄屏：不渲染任何图片或原始目标路径；明细使用原生 `<details>/<summary>`，重试按钮原生可键盘操作；1440×900 与 390×844 无横向溢出。

## E 接线 diff（未应用，交整合者）

结果链已由 B 的 `runner._run_thumb_audit` 写入 `last_run.thumb_audit`，`/api/fnos-bridge/status` 与 `/history` 原样返回，C 无需新端点。仅建议在现有状态响应附带只读巡检边界，供首次同步前显示「当前环境无法检测旧缩略图」：

```diff
--- a/javsp_web/fnos_bridge_api.py
+++ b/javsp_web/fnos_bridge_api.py
@@
 from .fnos_bridge import refresh as poster_refresh
+from .fnos_bridge import audit as thumb_audit
@@
 @router.get("/api/fnos-bridge/status")
 def fnos_bridge_status(_: dict = Depends(current_user)) -> dict:
     """Read-only: polling must never start, recover or enqueue a sync batch."""
-    return manager.status()
+    payload = manager.status()
+    payload["thumb_audit_status"] = thumb_audit.status()
+    return payload
```

说明：
- 未采用 B 报告建议的 `GET /api/fnos-bridge/thumb-audit/status` + `POST .../run` 作为 C 的必需接线；巡检随同步执行，C 复用现有查询与按钮，避免新增轮询/重复入口。若 E 同时接入这些端点，不影响本页面。
- 合并时需带上 B 的 `javsp_web/fnos_bridge/audit.py` 与 `runner.py` 巡检调用；否则 `last_run.thumb_audit` 缺失，页面只会显示「本轮同步记录没有缩略图巡检结果（旧记录或本次未执行）」，不会报成功。
- 语义边界：B 将「没有 400px 展示图缓存」计入 `fresh`（正常压缩），A 报告建议当前 rel 缓存缺失应记「未生成/未能验证」；C 按 B 当前字段展示，未擅自改后端语义。若 E/B 调整该归类，C 的分类会随 `items`/`unverified` 字段自动反映。

## 验证

| 命令 | 结果 |
| --- | --- |
| `cd frontend && npm run typecheck` | 通过 |
| `cd frontend && npm test` | 169 项通过（含 `tests/thumb-audit.test.ts` 9 项） |
| `cd frontend && npm run build` | 通过（`FnosBridge-*.js` 47.09 kB / gzip 14.92 kB） |
| `PYTHON=python node tests/next_fnos_thumb_audit_browser.cjs` | 1440×900、390×844 通过：无法检测/旧图/正常压缩/无权限/不可读/并发跳过/失败重试/进行中防重复提交/本轮替换/二次无变化/隐私/键盘/无溢出 |
| `PYTHON=python node tests/next_fnos_scrape_browser.cjs` | 167 相关回归全部通过（桌面/手机、空状态、数据库缺失、进行中、失败恢复、双确认单 POST 等） |
| `PYTHON=python NEXT_FNOS_THUMB_AUDIT_SCREENSHOTS=docs/superpowers/reports/2026-12-15-170/shots node tests/next_fnos_thumb_audit_browser.cjs` | 通过并生成截图 |

- 浏览器夹具：`tests/next_fnos_thumb_audit_fixture.py` 启动真实 FastAPI 应用，真实登录、`/api/fnos-bridge/status` 与 `/api/fnos-bridge/run` 接口；通过夹具切换 `last_run.thumb_audit`/`syncing`/`thumb_audit_status`，覆盖 B 提交的实际字段与用户要求的状态。未登录访问状态仍返回 401。
- 无新增查询验证：浏览器记录所有请求，断言没有 `/api/fnos-bridge/thumb-audit/*` 请求，状态只走既有 `/api/fnos-bridge/status`；运行中切换为真实 `POST /api/fnos-bridge/run`，确认没有重复 POST。
- 截图（`docs/superpowers/reports/2026-12-15-170/shots/`）：
  `desktop-unavailable.png`、`desktop-refreshed.png`、`desktop-running.png`、`desktop-new-round.png`、`desktop-normal.png`、`desktop-failure.png`、`desktop-categories.png`、`desktop-unavailable-round.png`、`desktop-privacy.png`，以及同名 `mobile-*.png`。

## 候选补验更新（2026-12-15）

- 后端按 SSH 只读核实的真实缓存后缀补齐：`poster-<guid>[-vN].webp.400.0.-1` 只匹配当前 `posters` rel 的 400px 缓存；旧固定名/旧版本缓存只记历史残留，当前 v1 无缓存时为 `unverified/待生成`，不会误刷新或连续换版。刷新结果显式区分 `address_changed`（已换版地址）与 `display_verified`（已读取新图验证）。
- `frontend/src/features/fnos/thumb-audit.ts` 增加可选字段 `address_changed`/`display_verified`：当本轮结果提供 `display_verified` 且 `display_verified < refreshed` 时，状态为「地址已更换，展示图待验证」（`success=false`、可重试），不再把只换 URL 当作展示图验证成功；未提供该字段的旧夹具/旧记录行为保持兼容。
- `frontend/tests/thumb-audit.test.ts` 新增 1 项（共 170 项前端单测）：只换地址且 `display_verified=0` 时不得报成功。

## 未验与边界

- 未与 A/B/E 合并后的真实后端联调：本分支没有 B 的 `audit.py`，浏览器夹具按 `bcfd727e` 的字段契约提供真实 HTTP 响应；真实 `run_once` 巡检结果经 `/api/fnos-bridge/status` 的端到端链路待 E 合并后验证。
- 真实 NAS/飞牛缩略图缓存挂载、媒体令牌接口未在本机配置或验证；`/vol2/trim.media/cache/img -> /trim/cache:ro` 与媒体接口提示来自 A 报告，未在生产写挂载或调用。
- 未执行 Docker 构建、未推送 main/latest、未部署。
- 旧历史记录（无 `thumb_audit` 字段）只显示「无巡检记录」中性提示；不补算、不显示成功。
- B 当前没有显式 `concurrent_skip` 状态字段，C 的并发跳过依赖展示图消失类原因推断；如 E 要求强契约分类，需要 B/A 在结果里补显式分类字段后 E 更新前端对应字段。

## 文件

- 实现：`frontend/src/features/fnos/thumb-audit.ts`、`frontend/src/features/fnos/ThumbAudit.tsx`、`frontend/src/features/fnos/thumb-audit.css`、`frontend/src/pages/FnosBridge.tsx`
- 测试：`frontend/tests/thumb-audit.test.ts`、`frontend/tests/fnos-thumb-audit-preview.html`、`frontend/tests/fnos-thumb-audit-preview.tsx`、`tests/next_fnos_thumb_audit_fixture.py`、`tests/next_fnos_thumb_audit_browser.cjs`
- 报告/截图：`docs/superpowers/reports/2026-12-15-170/C.md`、`docs/superpowers/reports/2026-12-15-170/shots/*.png`
