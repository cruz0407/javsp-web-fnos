# 319 · JavSP 标记缺失 ctts 且有 B 帧的视频（直放兼容性）

## 0. 基线、范围与交付

- 仓库 `cruz0407/javsp-web-fnos`，`git fetch origin main` 后基线 `HEAD = origin/main = bb1c5556`（含 303–314），独立 worktree `C:\Users\CRUZ\orca\workspaces\javsp-web-fnos\ctts-mark`，分支 `cruz0407/ctts-mark`。
- 背景：飞牛影视直连播放部分视频抽搐，已确认根因是 MP4 有 B 帧但缺失 `ctts`（PTS=DTS，显示时间倒退）；本任务在 JavSP 中真实检测、缓存、可重扫并可见地标记，只对“缺 ctts + 有 B 帧”标高风险。
- 实现层：生产 Go 后端（`go/internal/videocompat` + `go/internal/wire/videocompat.go`，新增 2 条 API 路由）+ React 前端（Lumen Glass 浅/深 token）+ 测试 + 文档/截图。未引入新依赖，未改生产 NAS/容器/数据，未 push、未部署。
- 交付：本地 commit（见交付消息的 commit SHA）；新 API、问题清单入口、截图和测试均在本文档记录。
- Python 旧版 `javsp_web`（仅源码/旧预览模式）未重复实现同一检测逻辑；生产 Go 镜像（`Dockerfile.go`）为实际运行路径。前端在旧后端（接口 404 / 非预期响应）时自动隐藏新入口与标记，不影响 303–314 现有页面行为。

## 1. 检测方法与判断证据

### 1.1 视频来源（不扫任意目录）

后台扫描只从 JavSP 已有数据收集视频路径：

- 本地媒体库 `library_films`：`_video_paths`（`file_organizer.organized_files`，为空时回退 `input_files` / `input_directory`），与 `task_store.catalog` 同源；
- 已绑定的媒体连接（Emby/Jellyfin）目录：`MediaCatalog()` 的 `input_directory`，与现有媒体库合并数据同源；
- 只保留视频扩展名（`.mp4/.m4v/.mov/.mkv/.avi/.wmv/.flv/.webm/.ts/.m2ts/.mpg/.mpeg`）；同一路径合并多个 `film_id`（本地库与媒体连接指向同一文件时都能在卡片/详情上命中）。

不递归扫描目录、不读取未索引文件。

### 1.2 MP4/MOV 结构检测（纯 Go，无外部进程/依赖）

`go/internal/videocompat/detect.go`：

1. 顶层读 `ftyp`/`moov`/`moof`（支持 32 位、64 位 largesize 与 size=0）；没有 `moov` 或截断 → `error`（不误标为高风险）。
2. 遍历 `moov/trak/mdia/hdlr` 取 `handler_type == vide` 的视频轨，进入 `minf/stbl`：
   - `stsd`：取样本条目 fourcc（`avc1/avc3/avc2/avc4` → H.264；`hvc1/hev1` → HEVC）与 `avcC`/`hvcC` 配置；记录 NAL 长度前缀宽度。
   - `ctts`：存在即 `missing_ctts=false`；不存在时 `missing_ctts=true`。
   - `stsz`/`stsc`/`stco`/`co64`：仅在需要切片扫描时用于定位样本，不读整文件。
3. B 帧判断（`sps.go`）：
   - 优先解析参数集：
     - H.264 `avcC` 内 SPS：解析 profile/constraint、`vui_parameters`、`bitstream_restriction_flag` 后的 `max_num_reorder_frames`；与 ffprobe `has_b_frames` 同一信号。无 VUI 时 Constrained Baseline（profile 66 + constraint_set1）判定无 B 帧；其余标记未知转切片扫描。
     - HEVC `hvcC` 内 SPS：解析 profile_tier_level 与 SPS DPB 参数，取 `sps_max_num_reorder_pics`。
   - 若参数集未判为“有 B 帧”，再做有界切片扫描复核：按 `stsc`/`stco`/`stsz` 计算前 180 个样本偏移（每样本最多读 16 KiB），解析 NAL 长度前缀：H.264 读 `slice_type`（`%5 == 1` 即 B）；HEVC 只解析 `first_slice_segment_in_pic_flag=1` 的 VCL 切片并读 `slice_type == 0`（B）。若 `avcC`/`hvcC` 缺少 SPS，也会从样本内 SPS NAL 回退解析。
   - 记录 `detect_method`（例如 `h264_sps_vui_max_num_reorder_frames`、`hevc_sps_max_num_reorder_pics`、`h264_sps_no_vui+slice_scan_b`、`h264_sps_vui_max_num_reorder_frames+slice_scan`）。
4. 判定：只有 `missing_ctts && has_b_frames` 才 `risk=true`；仅缺 ctts 无 B 帧 → `risk=false`（理由写明通常可正常播放）。
5. 不误标保护：
   - 非 MP4/MOV 扩展名 → `unsupported`，仅计数；
   - 分片 MP4（`moof`）→ `unsupported`，不按 `stbl` 误判；
   - 不支持的编码（如 mp4v/AV1/VP9/encv）→ `unsupported`；
   - 文件不存在 → `missing`；无权限/损坏/截断 → `error`；目录 → `unsupported`。全部 `risk=false`。

### 1.3 检测证据

- 合成夹具单测（`go/internal/videocompat/*_test.go`）覆盖：H.264 High 缺 ctts+B（高风险）、有 ctts+B（正常）、缺 ctts 无 B（不标）、Constrained Baseline（不标）、无 VUI 时切片扫描发现 B（高风险）/无 B（不标）、HEVC 缺 ctts+B / 有 ctts+B / 无 B、MOV 容器、非 MP4、损坏、moov 截断、分片 moof、路径不存在。
- 真实编码器对照（本机临时生成，不入库）：`ffmpeg libx264 -bf 0`（约束基线）→ `missing_ctts=true, has_b_frames=false, risk=false`，`libx264 -bf 2`（Main，含 ctts）→ `has_b_frames=true, risk=false`，`libx265 bframes=2`（含 ctts）→ `has_b_frames=true, method=hevc_sps_max_num_reorder_pics`；三者 `has_b_frames` 与 `ffprobe stream.has_b_frames` 的 `0 / 2 / 2` 一致。

## 2. 缓存、后台扫描与重扫

- 服务 `go/internal/videocompat/service.go`，持久化文件（322 起）：`<dataDir>/video-compatibility.sqlite3`（SQLite，`meta` + `entries`，WAL/busy_timeout，事务 upsert，损坏缓存重建）。旧的 `<dataDir>/video-compatibility.json` 只在首次迁移时读取并改名为 `.migrated`，不再生成或读取；详见 `docs/reports/322-ctts-sqlite.md`。
- 失效条件：每条缓存保存 `size` + `mtime_ns`；增量扫描/重扫时 `stat` 不一致就重新检测，未变化直接复用（不读文件）；手动重扫 `force=true` 重新检测全部。
- 触发方式：
  - `GET /api/library/video-compatibility` 只读内存/已加载缓存，不阻塞、不读文件；当本地库 revision 或媒体连接 revision 变化（或进程首次请求）时启动**单飞后台 goroutine** 增量扫描，页面轮询进度即可；
  - `POST /api/library/video-compatibility/rescan` 管理员手动重扫（默认 `force=true`，body `{force:false}` 可做增量 stat 校验）；
  - 扫描完成后清理不再属于媒体库的旧缓存条目。
- 进度：`scan.running/total/checked/scanned/reused/missing/unsupported/errors/risky` 可由 GET 查询；不返回当前文件路径。
- 实测：修复 DEMO-501（缺 ctts+B → 有 ctts）后点击“重新扫描”，摘要高风险从 2 变 1，列表/卡片标记同步消失（见 §4 浏览器用例）。

## 3. 接口与权限

新增路由（`go/internal/httpsrv/routes_table.go`，路由清单 237→239，并同步 `httpsrv/web_test.go`、`wire/app_test.go` 的数量断言）：

| 方法 | 路径 | 鉴权 | 说明 |
| --- | --- | --- | --- |
| GET | `/api/library/video-compatibility` | `AuthUser`（已登录） | 返回 `{summary, scan, updated_at, generated_at, items}`；支持 `?film_id=<id>` 只返回该影片（命中 `film_ids`）的条目，`summary` 仍为全局；按需启动后台增量扫描 |
| POST | `/api/library/video-compatibility/rescan` | `AuthAdmin` | 启动后台重扫，返回 `202` `{started, scan}`；body `{force?: boolean}`，默认 `true` |

- 每个条目返回：`film_id/film_ids`、`title/dvdid`、`state`、`reason`、`missing_ctts`、`has_b_frames`、`risk`、`risk_label`、`container`、`video_codec`、`detect_method`、`checked_at`、`size`、`mtime_ns`。
- **路径保护**：`path`/`file_name` 仅管理员响应包含；普通登录用户响应序列化时直接省略（测试断言响应不含 `.mp4`/媒体目录/`"path"`/`"file_name"`）。服务端不打印路径日志；错误原因只写通用中文描述（不拼 `os.PathError`）。扫描进度不含当前路径。
- 测试：`go/internal/wire/videocompat_test.go` 覆盖未登录 401、普通用户 GET 可用且无路径、管理员有路径、operator POST 403、管理员 POST 202、`film_id` 过滤、后台扫描完成后高风险判定。

## 4. UI 入口与验证

### 4.1 入口与展示

- **影片库页头**：接口可用时显示“直放兼容性”按钮，有高风险时带数字徽标（如 `直放兼容性 2`）；发现高风险时列表上方显示提示条“发现 N 部高风险视频（缺 ctts + B 帧），直连播放可能抽搐。查看问题视频清单”。
- **独立问题清单页 `/next#/compatibility`**（也可从影片库页头/详情进入）：
  - 汇总卡片：已检测视频 / 高风险 / 仅缺 ctts / 跳过与异常（不支持的容器与编码、路径不存在、读取失败）；
  - 筛选分段：高风险（默认）/ 仅缺 ctts / 跳过与异常 / 全部，带数量；
  - 列表每条：标题（链到影片详情）、番号、文字+图标标签（`高风险：缺 ctts + B 帧`、`检测到 B 帧`、`缺少 ctts`、编码）、原因、检测方式、检测时间、容器；管理员额外显示文件名与完整路径，普通用户不显示；
  - 管理员“重新扫描”按钮 + 扫描进度条/后台扫描状态/完成提示；普通用户显示“仅管理员可操作”说明；
  - 加载态（读取中/后台扫描中）、空态（无视频/未发现高风险视频/筛选空）、错误态（加载失败、扫描失败、重扫失败，带重试）；折叠“检测方式与判定说明”。
- **影片卡片**：高风险影片海报左上角显示图标+文字徽标“直放风险”（`title`/`aria-label` 为完整原因）；仅缺 ctts 无 B 帧、正常、不支持容器均不加徽标。
- **影片详情**：
  - 高风险：标题下方醒目提示条“直放兼容性：缺 ctts + B 帧，可能抽搐 / 建议转码或修复 ctts 后再直连播放” + 图标 + “查看问题视频清单”按钮；标签区同步显示“缺 ctts + B 帧” chip；
  - 仅缺 ctts 无 B：不显示高风险提示条，标签区显示中性提示“缺 ctts（无 B 帧）”；
  - “管理与诊断”内新增“直放兼容性”区，显示检测明细/检测方式/时间/管理员路径，并提供问题清单入口。
- **Lumen 兼容**：新增样式仅使用现有语义 token（`--surface/--ink/--muted/--label3/--danger* /--warn* /--line/--hairline/--radius-control/--accent` 等），未引入旧硬编码颜色或下划线；移动端 390 宽无横向溢出；风险 chip/提示条/卡片徽标在浅/深色的计算对比度均 ≥ 4.5（浏览器用例内断言）。

### 4.2 截图与交互验证（真实 Chromium + 真实 Go 后端）

`tests/next_compat_browser.cjs` 启动真实 `javsp-go`（`--no-scheduler --no-task-workers`）和中性夹具 `scripts/next_go_compat_fixture.py`（6 条记录：H.264 缺 ctts+B、HEVC/MOV 缺 ctts+B、仅缺 ctts 无 B、有 ctts+B、mkv、路径不存在；小文件全部合成，无真实视频/标题/番号），Vite 内存构建真实前端，回环 127.0.0.1，无外网。验证内容：

- 管理员登录后影片库页头出现“直放兼容性 2”、提示条；2 张高风险卡片出现“直放风险”徽标，仅缺 ctts/安全/跳过卡片无徽标；
- 问题清单默认 2 条高风险（DEMO-501/DEMO-502），筛选切换计数正确（仅缺 ctts 1 / 跳过与异常 2 / 全部 6）；
- 详情页高风险提示条/图标/chip/管理区明细，仅缺 ctts 与安全影片不显示高风险提示；
- 修改 DEMO-501 为含 ctts 后点击“重新扫描”，真实 API 返回 202，后台扫描完成，摘要/列表/卡片变为 1 条高风险并保留 DEMO-502；
- 创建 operator 账号并重新登录：可看问题清单与数量，但无“重新扫描”按钮、无路径/文件名；
- 空/加载中（延迟响应）/后台扫描进度/加载失败错误/零高风险筛选空态均验证；
- 浅色 1440、深色 1440、浅/深色 390 移动端截图与无横向溢出断言；风险元素计算对比度 ≥ 4.5。

截图（`docs/reports/319-ctts-marking/`，全部由上述真实浏览器生成）：

- `library-light-1440.png`、`library-dark-1440.png`、`library-mobile-light-390.png`、`library-mobile-dark-390.png`
- `compatibility-light-1440.png`、`compatibility-all-light-1440.png`、`compatibility-dark-1440.png`、`compatibility-mobile-light-390.png`、`compatibility-mobile-dark-390.png`
- `compatibility-operator-light-1440.png`
- `film-risky-light-1440.png`、`film-risky-dark-1440.png`、`film-risky-mobile-light-390.png`、`film-risky-mobile-dark-390.png`
- `compatibility-scanning-light-1440.png`、`compatibility-error-light-1440.png`

## 5. 改动文件

Go 后端：

- `go/internal/videocompat/bits.go`、`sps.go`、`detect.go`、`service.go`：位读取/RBSP、H.264/HEVC SPS 与切片解析、MP4/MOV 检测、缓存/后台扫描/快照。
- `go/internal/videocompat/fixture_test.go`、`detect_test.go`、`service_test.go`：合成 MP4/MOV 夹具与检测/缓存/失效/单飞测试。
- `go/internal/wire/videocompat.go`：媒体库/媒体连接目标收集、revision、GET/POST handler。
- `go/internal/wire/videocompat_test.go`：API 权限/路径保护/film 过滤/重扫集成测试。
- `go/internal/wire/app.go`、`routes.go`：服务初始化/关闭与路由挂载。
- `go/internal/httpsrv/routes_table.go`、`web_test.go`、`go/internal/wire/app_test.go`：新增 2 条路由与清单数量 237→239（非放宽测试，补上真实路由）。

前端：

- `frontend/src/video-compat.ts`：类型、筛选/标签/路径纯函数。
- `frontend/src/features/compatibility/VideoCompatibility.tsx`、`compatibility.css`：问题清单页面组件与样式。
- `frontend/src/pages/Compatibility.tsx`、`frontend/src/main.tsx`：`/compatibility` 懒加载路由。
- `frontend/src/pages/Library.tsx`、`LibraryResults.tsx`：页头入口/计数、提示条、卡片风险徽标。
- `frontend/src/features/film/FilmDetail.tsx`、`film-detail.css`：详情提示条/chip/管理区明细。
- `frontend/src/ui.tsx`：`PosterCard` 可选 `warning` 徽标（图标+文字）。
- `frontend/src/style.css`：共享的风险标记/入口/提示条 token 样式。
- `frontend/tests/video-compat.test.ts`：筛选/映射/标签/路径纯函数单测。

测试/夹具/文档：

- `scripts/next_go_compat_fixture.py`：中性 Go 夹具生成（合成 MP4/MOV + PNG + tasks.json）。
- `tests/next_compat_browser.cjs`：真实 Go + 前端浏览器回归与截图。
- `docs/reports/319-ctts-marking.md`、`docs/reports/319-ctts-marking/*.png`。

## 6. 测试结果（本 worktree 实测）

| 命令 | 结果 |
| --- | --- |
| `cd go && go test ./internal/videocompat -count=1` | 通过（`ok javsp-go/internal/videocompat`） |
| `cd go && go test ./internal/httpsrv ./internal/wire -count=1` | 通过（含路由清单 239、`TestAllFrozenRoutesAreNotStubbed`、`TestVideoCompatibilityAPIAndPermissions`） |
| `cd go && go vet ./...` | 无输出通过 |
| `cd frontend && npm test` | **301 passed / 0 failed**（含 `video-compat.test.ts` 4 条） |
| `cd frontend && npm run typecheck` | 通过（无输出） |
| `cd frontend && npm run build` | 通过（`built in 16.71s`） |
| `JAVSP_GO_BIN=... PYTHON=python NEXT_COMPAT_SCREENSHOTS=docs/reports/319-ctts-marking node tests/next_compat_browser.cjs` | 通过（风险徽标/清单/筛选/详情/重扫失效/权限/空加载错误态/浅深色/移动端，16 张截图） |
| `cd frontend && node tests/ui312.browser.mjs` | 通过（`312 Lumen theme browser checks passed`，312 截图无变更） |
| `cd frontend && node tests/ui303.browser.mjs` / `node tests/ui304.browser.mjs` | 通过（退出 0） |
| `PYTHON=python node tests/next_library_categories_browser.cjs` | 通过（`6 viewports × light/dark + error/retry + Lumen tokens`，314 回归） |

已知基线问题（非本任务引入）：`tests/next_film_detail_browser.cjs` 在 `verifyStillSwitch` 断言 `.film-artwork` 背景为旧值 `rgb(38, 35, 36)`，但 312 Lumen 后 `--canvas` 已改为 `rgb(238, 242, 251)`（`film-detail.css` 该行为基线原样，本任务未改 `.film-artwork` 背景），因此该断言在基线 main 即会失败。

## 7. 限制与未验证项

- 未在真实飞牛 NAS / 生产容器 / 真实 113 个媒体文件上运行（任务禁止改生产）；检测算法在合成夹具与临时生成的 ffmpeg 真实编码小片段上验证，未对真实 NAS 媒体库逐一探测。
- 媒体连接（Emby/Jellyfin）路径来源复用现有 `MediaCatalog()`，但自动化测试只构造了本地媒体库目录；未连接真实 Emby/Jellyfin 做端到端媒体连接联动验证。
- 分片 MP4（`moof`）标记为 `unsupported` 并跳过判定；非 H.264/HEVC 编码只统计不支持；无 SPS VUI 的文件依赖前 180 个样本切片复核，极端只在很晚 GOP 才出现 B 帧的视频可能漏检（SPS 有 `max_num_reorder_frames`/`sps_max_num_reorder_pics` 时不受此限）。
- Python 旧版 `javsp_web` 源码模式未实现该接口（生产 Go 镜像已实现；旧后端下前端自动隐藏入口/徽标）；`scripts/next_preview.py` 浏览器回归因此不覆盖本功能，本功能回归使用真实 Go 后端。
- 截图由真实 Chromium 生成并做布局/对比度自动化断言；因本机 modlens 外部视觉配额耗尽，未额外做逐张本地目视复核，也未在 Safari/iOS/Android 真机浏览器验证。
- 未完整跑完 `go test ./...`（500s 超时；已运行全部受影响包 `videocompat`、`httpsrv`、`wire` 并全部通过）；未 push、未运行远端 CI；本地只提交 commit。
