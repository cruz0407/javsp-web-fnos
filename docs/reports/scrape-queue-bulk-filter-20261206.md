# 刮削队列批量栏与状态筛选整理

- 日期：2026-12-06
- 基线：`9391f91`
- 分支：`fix/scrape-queue-bulk-filter`
- 范围：`frontend/src/pages/Scrape.tsx`、`frontend/src/features/scrape/model.ts`、`frontend/src/features/scrape/scrape.css`，以及队列测试和 `task_store._metrics` 的取消计数。

## 改动

1. 批量操作栏仅在当前页有可重试任务或仍有跨页选择时显示；已勾选项、全选、取消选择和重试按钮是一组。
2. 「清理已完成」「清理失败」按全局指标禁用：对应数量为 0 时不可点；清理返回的 `deleted_ids` 会从选择集合中移除，其他页的有效选择保留。
3. 状态筛选统一为「全部 / 已取消 / 执行中 / 排队中 / 失败 / 已完成」；指标按钮和下拉框共用同一顺序与全局计数，后端指标新增 `cancelled`。
4. 选择跨分页、跨搜索/路径筛选保留；删除后刷新或新建任务不会恢复陈旧勾选。
5. 单条「重试」解析批量重试响应：只有返回已入队任务才提示成功；目标被跳过或没有任务入队时展示具体原因。
6. 剧照进度与封面状态解耦：有 `fanart_done/fanart_total` 但没有 `cover_status` 时仍显示「已处理 X/Y 张」，封面状态单独一行。
7. 分页越界：前端收到服务端夹紧后的页码时同步 `offset`，并使可能命中的旧缓存失效，避免回到缓存中清理前的计数与空白页。

## 分页越界实际复现

夹具 13 条任务（12 条已完成 + 1 条失败），搜索「分页」后进入第 2 页：

- 清理前接口：`offset=12, total=13, items=1`，页面显示「第 13–13 条，共 13 条」。
- 在页内清理失败任务后，服务端已将 `offset=12` 夹紧为 `offset=0, total=12, items=12`；直接请求仍返回第 1 页，没有空白页。
- 但前端最初复用了 15 秒 `staleTime` 内的旧第 1 页缓存，仍显示 `total=13`。修复为在检测到服务端夹紧页码时使任务列表缓存失效，随后发出 `offset=0` 请求并显示「第 1–12 条，共 12 条」。
- 「上一页/下一页」在清理前可双向切换；清理后只剩一页时两个按钮均禁用；搜索条件「分页」保留。
- 结论：接口本身已自动纠正越界页码；前端需要让夹紧后的查询绕过旧缓存，这是本次修复点。

## 验证

| 检查 | 结果 |
| --- | --- |
| `cd frontend && npm run typecheck` | 通过 |
| `cd frontend && npm test` | 46 通过 |
| `python -m unittest tests.test_task_store` | 58 通过 |
| `cd frontend && npm run build` | 通过 |
| `PYTHON=python NEXT_BATCH_RETRY_SCREENSHOTS=../docs/previews/scrape-queue-bulk-filter node tests/batch-retry/browser.mjs` | 桌面/手机均通过；覆盖计数、批量栏隐藏、跨页/搜索选择、单条重试成功与被跳过、清理禁用、删除后新建、空队列、13 条末页清理回退 |

浏览器测试覆盖：

- 全局指标 `全部 15 / 已取消 1 / 执行中 0 / 排队中 0 / 失败 4 / 已完成 10`，下拉框同值。
- 无勾选且在「已完成」筛选下批量栏完全隐藏；有跨页选择时仍显示。
- 单条重试：返回已入队任务时提示成功；返回跳过时显示「重试未提交：已提交重试，请等待扫描完成」。
- 删除后仅移除被删除任务的选择；刷新和新增任务后没有已勾选项。
- 空队列时批量栏消失，两个清理按钮禁用。

## 截图

见 [preview README](../previews/scrape-queue-bulk-filter/README.md)。

## Docker / 发布

- 本机无 `docker` 命令，未构建同 SHA 镜像。
- 按仓库既有流程，中文提交合入 `main` 后由 `Docker (fnos bridge)` 工作流在推送的同一 SHA 构建 `linux/amd64` 镜像并运行容器内回归。
- 未预览、未部署。
- 未验证：真实 Docker 构建、NAS/媒体库并发任务、真机移动浏览器；本轮不涉及后端刮削流程变更。
