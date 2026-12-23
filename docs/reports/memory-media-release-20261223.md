# 内存监控/媒体文件页释放增强：定向 fadvise、自动加密采样与短命子进程、操作日志、手动清日志

- 工作区：`javsp-web-fnos` 独立工作区 `toadfish`，分支 `cruz0407/memmon-fadvise`。
- 基线：`main` = `046f221b`，先无冲突 cherry-pick 246 候选 `ada5ca37`（本地 `c36bf028`），未改其语义。
- 范围：仅本地/隔离合成测试与本地提交；未推送 main、未合并、未部署、未访问 NAS/真实库媒体/凭据。

## 1. 媒体处理真实路径与改动

| 路径 | 执行层 | 改动 |
| --- | --- | --- |
| 本地预览抽帧 `preview` | Go `internal/artwork`（生产 Go 主服务） | 统一 helper `internal/filepages`：预览成功后只对本次输入视频、临时抽帧、合成输出执行 `posix_fadvise(DONTNEED)`；`preview_start/end` + `file_release` 操作事件 |
| 本地剧照 `local_stills` | Go `internal/artwork` | 仅对输入视频 + 本次安装的剧照执行定向释放；`stills_start/end` + `file_release` |
| 补图重试 / 补图任务 | Go `internal/artwork` `retry.go`、`taskscan/artwork_repair_task.go` | 仅对本次下载/重生成的 fanart/poster/stills 定向释放；记录 `image_retry_start/end`、`file_release` |
| 封面/横版主图编辑 | Go `internal/artwork` `coveredit.go`/`fanartedit.go` | 保存成功后释放本次输出与备份图；记录 `image_processing`、`file_release` |
| 刮削封面/海报/剧照下载与处理 | Python sidecar `vendor/JavSP/javsp/__main__.py` + 新增 `javsp/resource_release.py` | `download_cover` 释放候选临时图+选定图；`fetch_stills` 释放本次新发布剧照；图片阶段结束释放 fanart/poster；通过 `JAVSP_PROGRESS` 的 `resource_release`/`image_processing` 事件由 Go 汇总进操作日志 |
| Python Web 本地预览/剧照回退 | `javsp_web/local_preview.py`、`local_stills.py` + `media_release.py` | 复用同一 vendor helper；成功后释放输入视频与本任务生成文件 |
| 共享 HTTP 缩略图缓存 | `internal/imaging`/`artwork.derive` | **不释放**：属于跨请求共享缓存，避免影响其它进程与请求，符合“不释放共享缓存”边界 |

统一安全 helper（Go `internal/filepages` / Python `javsp.resource_release`）：
- 仅处理显式传入路径，不扫描目录；去重、要求绝对路径/普通文件/媒体或图片扩展名；
- 必须在调用方受控根目录（`AllowedRoots`）内；拒绝文件系统根作为根目录；
- 跳过数据库/配置/JSON/监控日志/临时 partial 等受保护文件名，跳过 `dataDir` 下非受控子目录（如 `preview-cache` 等受控子目录可显式放行）；
- 跳过 `/proc`、`/sys`、`/dev`、`/run`；Linux 下跳过被其它进程 maps/fd 引用的文件（上限 256 PID/128 fd）；
- 非 Linux 显式降级为 `supported=false` + 原因，不报错、不影响业务；
- 报告字段仅含计数/字节/耗时/种类/脱敏失败原因/前后 cgroup `file/active_file/inactive_file/anon/current` 摘要，不含路径/标题/凭据；Go 侧同时打印有界 `javsp-media-release {json}` 容器日志并写入操作日志。

## 2. 自动加密采样（memmon）

- 环境变量：`JAVSP_MEMORY_MONITOR_BURST`（默认开，`0/false/off` 关闭）、`JAVSP_MEMORY_MONITOR_BURST_THRESHOLD_MB`（默认 50 MiB）、`JAVSP_MEMORY_MONITOR_BURST_INTERVAL`（默认 5s，1–10s）、`JAVSP_MEMORY_MONITOR_BURST_MAX_DURATION`（默认 120s，10s–10min）、`JAVSP_MEMORY_MONITOR_BURST_STABLE_SAMPLES`（默认 3，上限 20）、`JAVSP_MEMORY_MONITOR_BURST_SCAN_INTERVAL`（默认 1s，1–5s）。
- 相邻普通采样 cgroup `file` 增长 ≥ 阈值时进入 burst；样本增加 `burst`（`phase: trigger|active|ended`、触发/阈值/增量/耗时/结束原因）与 `short_lived`。
- 结束条件：连续 N 次 `file` 增量 ≤ 阈值/5（稳定）、达到时长上限、或样本数上限（64）；采样与 burst 共用同一 1 MiB ×（当前+3 备份）有界轮转，单行 8 KiB。
- burst 期间 1s 级轻量 `/proc`/cgroup 进程扫描：仅记录 PID、comm、峰值 RSS/PSS、首次/最后出现时间戳、扫描次数、是否已退出；最多跟踪 128 个 PID、输出 12 个（上限 24），不读 cmdline/environ/media 路径；不可读时降级为空/错误提示。
- 合成测试：触发/捕获 1–2s 级 ffmpeg 峰值/稳定退出；持续增长时 `max_duration`/`max_samples` 有界退出；日志族不超过硬上限。

## 3. 操作日志

- 独立有界文件 `<dataDir>/memory-monitor-ops.jsonl`（同 1 MiB × 4 MiB 轮转上限、8 KiB 行上限）。
- Go `memmon.Monitor.RecordOperation` 白名单字段 + 脱敏（去掉 `path/title/url/cookie/password/token/...` 键，文本中的 URL/路径 token 替换为 `<url>/<path>`，控制字符清理，长度截断）。
- 事件覆盖：
  - 任务：Go `tasks.Manager` 的 `task_start`/`task_end`（task_id、task_type、status、duration_ms；失败仅记 `task_failed`，不记原始错误文本）；
  - 预览/剧照：`preview_start/end`、`stills_start/end`；
  - 图片：sidecar `images` → `image_download`；sidecar/Go `image_processing`；Go 补图 `image_retry_start/end`；
  - 文件页释放：`file_release`（operation/released/bytes/kinds/cgroup_before/after/delta/失败原因摘要）；
  - burst：`mem_burst_start`/`mem_burst_end`（含短命进程摘要）。
- 管理员只读接口：`GET /api/memory-monitor/operations?lines=N`、`?export=1`（JSONL 附件），与样本历史同样受行/字节上限约束，`AuthAdmin`。

## 4. 手动清除日志

- 新路由（冻结路由表 239 条，均 `AuthAdmin`）：`POST /api/memory-monitor/clear`。
- 必须显式 `{"confirm": true}`（或 query `confirm=1`），缺失返回 422；`scope` 仅 `all`(默认)/`samples`/`operations`，非法返回 422。
- 仅删除固定文件：`memory-monitor.jsonl`(.1–.3) 与 `memory-monitor-ops.jsonl`(.1–.3)；不删 `tasks.db`、媒体、任务、配置或其它任意文件。
- 并发安全：清样本持 `sampleMu`（与采样/手动采样互斥），清操作日志持 `opMu`（与事件写入互斥）；保留内存中最近快照（`status_kept=true`）。
- 响应明确返回 `removed_files/removed_bytes/removed_lines/details/history/ops_history`。
- 前端 `系统设置 → 内存监控` 新增“清除日志”按钮 + 现有 `Confirm` 确认弹层（说明仅清除监控固定日志、保留最近快照），并展示操作日志文件名与 burst 配置摘要。

## 5. 验证记录

| 项目 | 命令 | 结果 |
| --- | --- | --- |
| Go 全量 | `cd go && go vet ./... && go test ./... -count=1` | vet 通过；27 个包全部 ok |
| Go 定向 | `go test ./internal/memmon ./internal/filepages ./internal/artwork ./internal/tasks ./internal/taskscan ./internal/wire ./internal/httpsrv -count=1` | 全部通过（含新 burst/操作日志/清理/释放/权限用例） |
| Python 定向 | `PYTHONPATH=vendor/JavSP python -m pytest tests/test_resource_release.py tests/test_local_preview.py tests/test_local_stills.py tests/test_scrape_parallel.py tests/test_core_pipeline.py tests/test_cover_progress.py -q` | 分两批运行：`test_local_preview + test_local_stills + test_resource_release` 57 passed/16 subtests；`test_core_pipeline + test_cover_progress + test_resource_release` 32 passed/18 subtests；`test_scrape_parallel` 8 passed（含一次 Windows 计时抖动复跑通过） |
| 前端 | `cd frontend && npm run typecheck && npm test && npm run build` | typecheck 通过；222 tests passed；build 通过 |
| 清理接口 | `memmon/handlers_test.go`、`wire/memmon_wire_test.go` | 匿名 401/operator 403/admin 200；缺 confirm 422；非法 scope 422；仅固定文件被删，`tasks.db`/`config.yml`/媒体样本保留；并发采样+清理无死锁、日志仍为合法 JSONL |
| 释放安全 | `go/internal/filepages/release_test.go`、`release_linux_test.go`、`tests/test_resource_release.py` | 仅白名单根内媒体文件；跳过 db/config/json/相对路径/root 外/dataDir 非受控路径；去重；单文件失败降级并脱敏路径；非 Linux 显式降级；Linux 真实 fadvise 用例在 Linux CI 才运行 |

### 合成测试/日志示例

- burst 样本（合成夹具，非生产）：
  `{"ts":"...","burst":{"phase":"trigger","trigger_file_bytes":3000,"delta_bytes":2000,"threshold_bytes":1000,"samples":1,...},"...}`
  及 active/ended 样本含 `short_lived:[{"pid":777,"comm":"ffmpeg","peak_rss":52428800,"peak_pss":31457280,...}]`。
- 操作日志行（脱敏）：
  `{"ts":"...","type":"file_release","task_id":"task-1","operation":"preview_extraction","attempted":2,"released":2,"bytes":4096,"cgroup_before":{"available":true,"file":1000},"cgroup_after":{...}}`
- 容器释放日志：`javsp-media-release {"supported":true,"operation":"preview_extraction","released":2,"bytes":4096,...}`（无路径）。

## 6. 未验证项 / 限制

1. **真实 Linux 容器/生产 cgroup + posix_fadvise 变化未实测**：本机为 Windows 11，Go/Linux 真实 fadvise 用例（`release_linux_test.go`）未在本机运行；`release_linux.go` 与 Python `os.posix_fadvise` 分支需在 Linux CI/容器确认 `file/active_file` 前后变化及实际释放字节；Windows 上验证的是过滤/降级/脱敏/接口路径。
2. **burst 短命进程扫描为 1s 级**：真实生产 ffmpeg/chromium 峰值需在 Linux 观察 `memory-monitor.jsonl` 的 `short_lived`；本机用 1–2s 合成进程夹具验证。
3. **高频 burst 写日志真实磁盘开销未压测**：样本/op 日志均有 4 MiB 硬上限轮转；burst 最长 120s、样本上限 64；默认普通采样成本不变。
4. **前端浏览器交互验证未做**：完成 typecheck、单测、build；未启动真实浏览器点击“清除日志”确认弹层（现有 `Confirm` 组件模式沿用）。
5. 未推送 main、未合并、未部署；未触碰其它工作区、生产/NAS/真实库媒体。