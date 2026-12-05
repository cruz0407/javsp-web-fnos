# `/next` 工作台直接提交与原地任务检查

> 本目录记录早期的独立扫描卡片方案；该卡片和自动日志面板已由[任务列表复用方案](../next-workbench-scan-dedupe/README.md)取代，直接提交和原地详情行为保留。

工作台的「新建扫描」不再先调用 `/api/scrape-status`，也不再在成功后跳到 `/task/:id`。选择源路径、预设、可选文件清单后直接提交一次 `POST /api/tasks`，停留在 `#/scrape`，在任务区原地显示本次扫描卡片和任务详情。

## 行为

- 默认智能增量：只提交一次后台扫描；返回 queued/running/succeeded/failed/cancelled 时卡片轮询同一个任务 ID，显示后台阶段、发现数量、已创建子任务、跳过数量和智能判断原因。
- 复用与退出中：`reused` 卡片提示同范围已有扫描并跟踪原任务；`stopping` 提示原扫描正在退出且本次未创建任务。
- 筛选与分页：提交成功和扫描完成只刷新当前 `view=all` 查询，保留搜索、状态筛选和页码；卡片独立于列表，筛选隐藏任务时仍可见。
- 原地详情：提交后自动选中本次扫描；宽屏详情与列表并排，窄屏详情紧接扫描卡片之后。列表每行的「查看详情」原地切换选中任务，显示路径、预设、当前阶段、扫描判断、实时日志、失败原因和输出。停止/重试/刷新按任务状态出现，独立 `/task/:id` 直链继续可用。
- 日志跟随：日志框在底部时追加内容自动滚到最新；用户向上阅读时保持 `scrollTop`，回到底部后继续跟随。
- 强制重刮：关闭智能增量时显示一次包含路径、预设和覆盖策略的确认。后台扫描在 `_prepare_tasks` 内对 review/deferred 做只读 guard，在创建子任务、配置或入队前终止并给出原因。`retry_batch` 沿用原任务的 `review_guard`，旧任务没有该字段时不改变原有重试行为。
- `/api/scrape-status` 服务契约未改动，其他消费者继续可用。

## 截图

隔离预览数据，桌面 1440×900 与窄屏 390×844。

| 画面 | 桌面 | 窄屏 |
| --- | --- | --- |
| 提交后卡片 + 原地详情 | [桌面](desktop-01-submit-card-detail.png) | [窄屏](mobile-01-submit-card-detail.png) |
| 停止、重试与日志跟随 | [桌面](desktop-02-stop-retry-log.png) | [窄屏](mobile-02-stop-retry-log.png) |

浏览器夹具在同一轮记录提交响应到卡片的耗时：桌面 253 ms、窄屏 286 ms；受控慢扫描的前端完成时间分别约 8.9 s（由夹具按详情轮询推进，不代表真实 NAS 扫描耗时）。

## 验证

```sh
npm --prefix frontend run typecheck
npm --prefix frontend test
npm --prefix frontend run build
python -m pytest tests/test_task_scans.py tests/test_scrape_status.py tests/test_scrape_status_api.py
PYTHON=python node tests/next_workbench_split_browser.cjs
```

- `typecheck`、前端 43 项测试和 Vite build 通过。
- 后端 45 项测试通过，新增强制模式 review 终止和普通新文件仍创建子任务的回归。
- 浏览器夹具桌面/窄屏各断言默认与强制流程 0 次 `/api/scrape-status`、一次 `POST /api/tasks`、URL 留在工作台；覆盖慢扫描、重复提交、筛选/页码保持、reused/stopping、提交 HTTP 失败、后台失败、取消、重试、强制模式确认与 guard 原因，以及慢响应切任务不覆盖当前详情。
- 本机没有 `docker` 命令和 WSL；同 SHA 镜像由 main 推送后的 `Docker (fnos bridge)` 工作流在 linux/amd64 构建并打 `sha-<commit>` 标签。生产未部署。
