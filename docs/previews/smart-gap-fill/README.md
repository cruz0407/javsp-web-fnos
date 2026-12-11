# 智能刮削本地查缺补漏

基线 `main` `63f6d98b60d6fc6ef9217c8149b480cd959fed6c`，分支 `feat/smart-gap-fill`。智能刮削不再只按 NFO 是否存在跳过：点击后先在所选路径内做只读本地缺口检查，展示每片缺什么、预计补什么，确认后只提交需要修复的影片。全量刮削行为不变。

## 缺口与行动

| 本地检查 | 缺失时的行动 |
| --- | --- |
| 视频文件存在 | 不存在或不可读时不进入任务；无视频时返回扫描原因 |
| NFO 存在且可解析 | 缺失或损坏时正常刮削；标题为空按 NFO 不完整处理 |
| 标题 / 简介 `plot` | 仅简介缺失时走现有补简介任务；人工简介保护时不覆盖 |
| 海报 / 横图 / 剧照 | 走现有补图任务，不重写有效图片或人工图片 |
| `preview.jpg` | 仅缺预览时使用本地 FFmpeg 预览后端生成，不联网；共享目录按任务缓存，不共用一个 `preview.jpg` |
| 完全完整 | 跳过并在计划与批次详情给出原因 |

- 同一目录多片、同一番号不同文件沿用现有稳定身份与分 P 分组，分别检查、分别行动，不串片。
- 补简介或补图成功后，若同一片仍缺预览，复用预览后端在后台补生成；预览失败不改变已有资料修复结果。
- 图片与简介同时缺失时，补图任务继续复用补简介流程，按同一部影片一个子任务串行处理，避免两个任务争用同一 NFO。
- 只读目录缺少 NFO、标题、简介或图片时标记“只读”并跳过写入，不创建必然失败的任务；仅缺预览时仍可使用本地预览缓存。
- 智能提交前新增 `POST /api/tasks/plan`，只读本地文件、不联网、不创建任务；计划最多展示前 300 部，计数仍覆盖全部影片。确认后 `POST /api/tasks/smart` 只使用计划令牌直接创建修复子任务，不再二次遍历挂载盘，也不创建每片一个扫描任务。
- 每批只保留一个 `gap` 父任务：展示检查影片、总缺口、直接创建子任务、跳过完整片、需人工检查、跳过处理中、创建失败与失败子任务，并可重试失败子任务。完整影片不产生任何子任务，也不会生成扫描任务；N 部缺失片只产生 N 个对应修复子任务。
- 同一计划重复提交按计划令牌幂等返回原批次；重新检查时只剩真实缺口。

## 截图

桌面 1440×900、窄屏 390×844，隔离预览数据。计划数据由浏览器回归夹具固定，验证确认前不发 `POST /api/tasks`、确认后只发一次。

| 画面 | 桌面 | 窄屏 |
| --- | --- | --- |
| 智能刮削缺口计划 | [桌面](desktop-01-gap-plan.png) | [窄屏](mobile-01-gap-plan.png) |
| 全部完整，无可提交项 | [桌面](desktop-02-complete-plan.png) | — |
| 批次详情：总缺口、直接子任务、完整跳过、失败重试 | [桌面](desktop-03-batch-detail.png) | — |

## 验证

```sh
npm --prefix frontend run typecheck
npm --prefix frontend run test
npm --prefix frontend run build
python -m pytest tests/test_smart_gap.py tests/test_task_scans.py tests/test_incremental.py tests/test_smart_copy.py tests/test_scrape_status.py tests/test_path_browse.py
PYTHON=python NEXT_SMART_GAP_SCREENSHOTS=docs/previews/smart-gap-fill node tests/next_smart_gap_browser.cjs
PYTHON=python node tests/next_workbench_split_browser.cjs
PYTHON=python node tests/next_fnos_scrape_browser.cjs
PYTHON=python node tests/next_preview_browser.cjs
```

结果：TypeScript 类型检查通过；前端 87 项测试通过；Vite build 通过；新增 16 项智能缺口测试与扫描/增量/补简介/路径浏览回归通过；桌面与窄屏浏览器回归通过。新增浏览器回归断言计划弹出、每片缺口、只读/人工保护提示、确认前零提交、确认后只发一次且携带计划令牌、全部完整不可提交、批次详情只显示修复子任务与失败重试，并检查窄屏无横向溢出。

全量 Python `python -m pytest tests -q`：1184 通过、6 跳过，4 项失败为基线已存在的环境/旧测试问题（`test_flaresolverr_api` 2 项 404、`test_organization_log` 缺少 `cover_status`、`test_scrape_logging` 的 FC2 响应状态为空），已在基线 `63f6d98` 的独立 worktree 复现，本次未修改。

本机没有可用 `docker` 命令，无法在本工作区构建同 SHA 镜像；按既有流程待推送后由 Docker 工作流按同一提交构建 `sha-<commit>`，未部署生产。未连接真实飞牛媒体库或真实 DMM/FANZA 网络；FFmpeg 预览任务使用本地预览后端既有 API/文件约定，浏览器测试以固定计划数据验证交互。
