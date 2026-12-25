# 201 补简介 copy 抓取失败修复（Jav321 解析 + 任务卡片标题）

- 日期：2026-12-26
- 基线：`origin/main @ bb2977de2e7ccb0a13596071fd6510e3cbe56719`
- 范围：仅 JavSP 仓库；本地修复验证，未 push、未部署、未改生产 NAS/真实库/凭据。

## 现场证据（只读）

- 生产只读拷贝 `tasks.db`，批次 `066e969db4b0`（2026-12-26 03:20）：4 个失败任务均为 `task_type=copy`（智能补漏创建的补简介子任务），`copy_crawlers=["dmm","jav321","airavfix"]`，不是正常刮削主任务。
- `6965f3e9b0b2`（NMSL-026）：DMM `not_found`，jav321 `empty_plot`，airavfix `empty_plot`；summary `all_empty`。关联 `library_film` 已有标题、metadata、封面和 20 张剧照，仅缺 plot；copy 任务 payload 的 `title` 含影片标题，`name` 为 `补简介：<file_name>`，`file_name` 为原文件名。
- `ab36dcd4bd5b`（FC2-2526023）、`a6124c4c2b42`（FC2-2498047）、`b0f70b879f6b`（121914-760）：DMM `not_found`，airavfix empty/notfound，jav321 旧实现报 `parse_error`；summary `mixed_failure`。
- 任务卡片看到的是原文件名而非影片标题：任务列表摘要/装饰对失败任务把 `name` 设为 `file_name`，且未保留 payload 里的 `title`；前端 `ScrapeTaskRow` 又只用 `task.name || task.file_name`，copy 类型 meta 也没有“补简介”标识。

### Jav321 当前页面结构核对（2026-12-26，只读、仅记录结构）

使用普通 HTTP 请求核对结构，未绕过 Cloudflare/人工验证，未保存或打印页面正文、标题、图片 URL：

- 普通番号对照（MIDE-307）：`POST /search` 返回 301 后到详情页 `/video/mide00307`；详情含 `b` 标签“品番”，首个 `.panel-body` 依次为信息行（`.col-md-9`）、播放器行（`.col-md-12` 内含 `video`/`script`）、简介行（`.col-md-12` 有文本，约 198 字符）。旧 XPath 与新 parser 都可读取该行。
- NMSL-026：`POST /search` 返回 301 后到详情页 `/video/h_1814nmsl00026`；详情含“品番”NMSL-026；首个 `.panel-body` 的简介行 `.col-md-12` 文本长度为 0，面板内无其他简介段，meta 中也没有 description 字段。
- FC2-2526023 / FC2-2498047 / 121914-760：`POST /search` 返回 200 的 `/search` 无结果页，页面只有 `div.alert.alert-danger` 与搜索表单，无“品番”、无 `.panel-body`、无 `/video/` 链接；按番号生成的候选详情地址 `/video/fc22526023`、`/video/121914760` 等返回 404。`sn=FC2`、`sn=121914` 等分类搜索页同样没有结果项。
- 正常详情页未出现 Cloudflare/captcha 标记；无法访问或验证页会单独归类为 blocked，不做绕过。

## 根因

1. **搜索/无结果页被误判为解析异常**：旧 `_jav321_plot` 只接受含 `b[品番]` 的页面；FC2/carib 的 `/search` 返回 200 无结果页，不含品番，于是落入“未找到详情品番”的 `parse_error`，而不是 `not_found`。
2. **详情发现不完整**：旧实现只使用 `POST /search` 响应本身，不处理搜索列表页、canonical/og:url、结果链接、`/video/<prefix><5位>` 候选详情，也没有区分验证页/访问限制。
3. **简介抽取依赖单一 XPath**：旧 XPath 假定第一个 `panel-body` 的最后一个 `col-md-12` 就是简介；未先定位含“品番”的详情面板，也未系统排除播放器、脚本、广告、缩略图/关联作品网格和图片块。
4. **NMSL-026 属于“同片确实无简介”**：jav321 详情确实存在且品番一致，但简介行为空；只修 Jav321 parser 无法让该片成功，需要另加简介来源或人工简介。
5. **任务卡片标题丢失**：Python `_decorate_task` / Go `SummaryForStorage`、`decorateTaskRecord` 用日志 metadata 的 title 覆盖了任务 payload 里的影片标题；失败的 copy 任务没有 metadata 事件，摘要中 `title` 为空、`name` 变成文件名；前端也未针对 copy 任务优先显示标题，且 meta 未标注“补简介”。

## 代码改动

### 1. Jav321 copy 解析（`javsp_web/movie_copy.py`）

- 新增 `_jav321_request`：统一 `POST /search` 与详情 `GET`；区分 `timeout`、`network_error`、`not_found`（404/410）、`blocked`（401/403/429 或验证页）、`unavailable`（5xx）、`http_error`（其他非 200）。
- 新增 `_jav321_is_challenge` / `_jav321_document`：用标题、验证表单/captcha 节点和 Cloudflare challenge 脚本特征识别验证/拦截页，归为 `blocked`；不执行任何绕过或验证破解。
- 详情发现：
  - `POST /search` 响应直接是详情页时（含品番字段）直接解析。
  - 搜索列表页时，通过结果卡片/`panel-body` 内 `/video/<cid>` 链接、canonical/og:url 收集候选，按 `_cid_matches` 或番号文本匹配目标后再 `GET` 详情页。
  - 搜索页无法识别或列表无匹配时，按番号生成 `/video/<prefix><5位>`、`/video/<prefix><数字>` 候选（最多 2 个）并 `GET` 验证；总数有界（1 次搜索 + 最多 3 个列表候选 + 2 个生成候选），不无限重试。
  - 详情品番用 `_same_film` 校验，避免拿错片；同片无简介抛 `empty_plot`/`JAV321_NO_PLOT`，品番不一致为 `wrong_code`，无结果页为 `not_found`，未知页面为 `parse_error`。
- 简介抽取：先定位包含“品番”的 `panel-body`；优先读取播放器行之后的 `col-md-12` 行，其次该面板内 `col-md-12`，最后才匹配 description/plot/summary 等语义 class；读取嵌套文本，排除 `script/style/noscript/video/iframe/object/embed/ins`、广告标记、缩略图/`col-xs-6` 网格和图片块；结果仍经 `_clean_text`。
- 错误文案保持固定短句，attempt 记录保留分类 `status`，不返回原始页面/标题/图片/凭据。
- `dmm`、`airavfix` 协议与来源列表未改动；`jav321fix` 未加入 copy 来源：它与内置 jav321 同站重复，且其简介 XPath 只读直接文本、未处理无结果/列表页；现有 copy 链路保持 `dmm → jav321 → airavfix`。

### 2. 任务标题与卡片

- `javsp_web/tasks.py`
  - `_decorate_task` 对 copy 任务在 metadata 无标题时保留 payload 存储的影片标题。
  - `_linked_copy_artwork`/`_linked_film_title` 在任务标题为空时从关联影片记录（payload/summary）回填标题。
- `javsp_web/task_store.py`
  - 新增 `_fill_copy_task_titles`，在 `page`、`summaries`、`children` 读取旧摘要时，对缺标题的 copy 任务按 payload `title` → 关联 `library_films` 标题 → payload metadata 标题回填；已有标题或其他任务类型不受影响。
- `go/internal/tasks/progress.go`：`SummaryForStorage` 对 copy 任务保留 payload 存储的标题，再写入摘要。
- `go/internal/wire/detail.go`：`decorateTaskRecord` 对 copy 任务在 metadata 无标题时回退 payload 标题。
- `go/internal/wire/adapters.go`：`orderedPage`/`allSummaries` 读取旧摘要后调用 `fillCopyTaskTitles` 批量回填 copy 标题（每 500 个 ID 一次有界查询）。
- `frontend/src/features/scrape/model.ts`：新增 `taskDisplayName`，copy 任务优先 `task.title` → `progress.metadata.title`，无标题才回退 `task.name` → `task.file_name` → `task.id`；其他任务保持原 `name || file_name || id` 逻辑。
- `frontend/src/pages/Scrape.tsx`：`ScrapeTaskRow` 使用 `taskDisplayName`，meta 增加 `copy → · 补简介`（保留其他类型标签和预设名）。
- `frontend/src/pages/Organize.tsx`：整理记录列表统一使用 `taskDisplayName`；详情页原有 `title(task)` 已按 metadata → task.title → name → file_name 显示。

## 各任务修复后结论

| 影片/编号 | Jav321 实际页面 | 修复后状态 | 是否能由本次修复成功补简介 |
| --- | --- | --- | --- |
| NMSL-026 | 详情存在、品番一致、简介行为空 | `empty_plot`（`Jav321 的同片详情没有简介`）；链路 summary 保持 `all_empty` | 不能。jav321 确实无简介，需要另加简介来源或人工简介；不会伪造结果。 |
| FC2-2526023 / FC2-2498047 | `/search` 无结果页（alert-danger），候选详情 404 | `not_found`（`Jav321 未收录这个番号`），summary 由 `mixed_failure` 变为 `all_empty` | 不能。jav321 未收录，需 FC2 专门来源或人工简介；本次未新增来源，也未改 airavfix/DMM。 |
| 121914-760 | `/search` 无结果页，候选详情 404 | `not_found` | 不能。jav321 未收录，需 carib 来源或人工简介。 |
| 普通番号（对照 MIDE-307） | 详情 301 跳转，简介行可读 | `success`，旧 fixture 与新结构 fixture 均通过 | 能。 |

## 测试与验证

- Python（显式 Python 3.12 + `PYTHONPATH=vendor/JavSP`）：
  - `tests/test_movie_copy.py`：41 个测试通过（包含旧布局 fixture、SAMPLE-001/002/003/004/005/006/007 合成 HTML fixture：当前布局、嵌套布局、搜索结果列表跳详情、无结果页 FC2/carib 分类、未知页 parse_error 不泄露正文、验证页 blocked、空简介 empty_plot、候选详情超时/拦截、搜索超时/网络错误）。
  - 相关组合集（movie_copy、copy_crawlers、smart_copy、task_store、scrape_copy、copy_task_images、copy_concurrency）：157 个测试通过；其中 `test_task_store` 新增旧摘要 copy 标题回填（payload 标题 + 关联影片标题）与详情回填用例。
  - 扩展相关集（placeholder_artwork、official_crawlers、library_copy、scrape_logging、organization_log）：101 个测试通过。
  - 现场只读结构核对：用真实请求验证 MIDE-307 成功、NMSL-026 `empty_plot`、FC2/121914 `not_found`；未保存页面正文/标题/图片。
- 前端：`frontend/tests/scrape.test.ts` 9 个 Node 测试通过（`node --experimental-strip-types --test`），包含 copy 标题优先、metadata 回退、文件名/id 兜底、非 copy 展示不变。
- 未运行/受环境限制：
  - 前端 `tsc`/build 未运行（工作区无 `node_modules`）。
  - Go 测试未运行（当前环境无 `go` 工具链）；Go 改动为小范围摘要/装饰回填，待有 Go 环境时运行 `go test ./internal/tasks/... ./internal/wire/...`。
  - 未连接真实 NAS、未重试生产 4 个失败任务、未重建或部署镜像。

## 剩余未验证/需后续处理

1. NMSL-026 和 3 个 FC2/carib 任务仍无法仅靠内置 jav321 获得 plot；需要新增可用简介来源（例如经评估支持 copy/plot 的 FC2/carib 专用爬虫）或人工补简介，本次未扩大来源范围。
2. 真实生产任务卡片展示需在合入并重建部署后，使用现有失败记录或新失败记录复核；本次仅用单元测试与合成 fixture 验证。
3. 若 Jav321 后续再改版，新的详情/简介结构可能需要按同样方式补充 selector；当前 parser 已将错误分为 not_found/empty_plot/parse_error/blocked/timeout/network_error/unavailable/wrong_code，便于定位。
4. `jav321fix` 未改动、未加入 copy 源；后续若发现其版本与内置 jav321 行为差异影响普通刮削，可另行核对。
