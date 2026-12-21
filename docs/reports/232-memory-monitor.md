# 232 应用内低开销内存监控：cgroup + 进程 + Go 堆（有界 JSONL + 管理员只读 API）

- 本地候选分支：`cruz0407/megamouth`，基线 `main` = `79f1cccef5e12886c4a21fb07d294839d525b08d`（候选 SHA 见本地 HEAD / 交付消息，未推送、未合并、未部署）。
- 范围：仅在 `javsp-web-fnos` Go 服务进程内增加只读内存诊断模块（不是外部 cron/systemd 定时任务，也不写入 JavSP 任务中心）。不改业务逻辑、不强制 GC、不清缓存、不限制内存，不触碰 NAS/生产/现有测试容器。
- 说明：后续澄清确认主要供卡尺（文本/API/日志）直接定位，管理端页面非必需；本轮保留了一个最小的只读「系统设置 → 内存监控」页签（无图表），后端日志与 API 是主交付。

## 1. 功能入口与采集口径

- 采样器：`go/internal/memmon`，由 `wire.New` 创建并在启动末尾异步 `Start`，`App.Close` 时 `Close`（取消 goroutine 并等待退出）；启动不阻塞。
- 环境变量：
  - `JAVSP_MEMORY_MONITOR`：默认开启；`0/false/off/no/disabled` 关闭自动采样（关闭后不创建/追加日志，手动采样返回 409）。
  - `JAVSP_MEMORY_MONITOR_INTERVAL`：支持 Go duration（`45s`、`2m`）或纯秒数（`60`）；默认 `60s`，最小 `10s`（低于最小值钳制为 `10s`，非法值回退 `60s`）。
- 固定日志：`<JAVSP_WEB_DATA_DIR 或 data>/memory-monitor.jsonl`（容器内默认 `/app/data/memory-monitor.jsonl`，compose 映射为宿主机 `./data/memory-monitor.jsonl`）。
- 采样字段（每条 JSONL 为单一时刻自包含快照）：
  - 身份：`ts`（UTC RFC3339 毫秒）、`ts_unix_ms`、`seq`、`pid`、`os`、`arch`、`interval_s`。
  - cgroup v2（优先）：`/sys/fs/cgroup`（按 `/proc/self/cgroup` + `/proc/self/mountinfo` 解析嵌套/容器路径）读取 `memory.current`、`memory.peak`、`memory.max`、`memory.stat`、`memory.events`、`memory.pressure` 与 `cgroup.procs`。记录 `file/anon/kernel/slab/slab_reclaimable/slab_unreclaimable/shmem/active_file/inactive_file/active_anon/inactive_anon/sock/page_tables/kernel_stack/file_mapped/file_dirty/file_writeback/pgfault/pgmajfault`；`events`（low/high/max/oom/oom_kill/oom_group_kill）；`psi`（some/full 的 avg10/avg60/avg300/total）。
  - cgroup v1 回退：`memory/memory.stat`、`memory.usage_in_bytes`、`memory.max_usage_in_bytes`、`memory.limit_in_bytes`（unlimited 哨兵值省略），`file`←`total_cache/cache`、`anon`←`total_rss/rss`、`shmem/active_*/inactive_*/mapped_file/...` 映射；v1 无 `kernel` 总计时 `kernel` 留空。
  - 不可读/非 Linux：`cgroup.available=false, version=0, stat={}, error="明确原因"`（如 `cgroup 内存统计仅支持 Linux（当前平台 windows/amd64）`、`未找到可读的 cgroup v2/v1 memory 统计（…）`、`cgroup 内存统计不可读：权限不足（/sys/fs/cgroup）`）；字段异常逐行跳过，不让整条采样失败。
  - 进程：读取 `cgroup.procs`（最多检查 64 个 PID），对每个 PID 读 `/proc/<pid>/status`（`Name`→`comm`、`VmRSS`、`VmHWM`、`RssAnon`、`RssFile`、`Threads`）与可行的 `/proc/<pid>/smaps_rollup`（`Pss`）；按 `rss` 降序取前 8 项（`processes.top`），并给 `listed/inspected/truncated/source/error`。`comm` 去掉控制字符并截断到 32 字节；**绝不读取** cmdline/environ/maps/cwd/exe/媒体路径，只记录 PID、comm 与数值；`cgroup.procs` 不可读时回退到自身 PID 并在 `processes.error` 说明。
  - Go 运行时：`heap_alloc`、`heap_sys`、`heap_inuse`、`heap_idle`、`heap_released`、`stack_inuse`、`sys`、`next_gc`、`num_gc`、`goroutines`（`runtime.ReadMemStats`，不调用 `debug.SetGCPercent`/`FreeOSMemory`）。
- 口径提醒（写入日志/页面/文档）：
  - `cgroup.stat.file` 是 page cache（含 shmem 之外的缓存页），**不是泄漏**；`current` 包含它。对比 719MB vs 157MB 时先看 `file`、`anon`、`kernel`、`shmem`、`active/inactive` 随时间变化。
  - 多个进程 `RSS` 相加会重复计算共享页，**不能当作实际物理占用**；有权限时用 `PSS`（按共享进程数分摊），无权限则为空。
  - Go 堆（HeapAlloc/HeapSys 等）与 cgroup 计费不是同一口径：前者是 runtime 视角，后者是内核记账。

## 2. 日志上限与轮转（硬上限）

- 单文件上限：`1048576` 字节（1 MiB）；保留当前文件 + 3 份备份（`.1` 最新 … `.3` 最旧），家族硬上限 `4 MiB`（`max_total_bytes=4194304`）。
- 单行上限：`8192` 字节（8 KiB）。采样 JSON 超限时按顺序裁减：标记 `truncated=true`→裁掉 `processes.top` 末尾→去掉可选错误/路径与进程段→最小身份+Go 统计；writer 拒绝任何超过单行/文件上限的行，保证文件始终是合法 JSONL。
- 轮转：追加前若 `当前大小 + 行长度 + 1 > 1 MiB`，`.1→.2`、`.2→.3`、当前→`.1`，删除 `.4` 之外的旧备份；轮转失败（权限等）不写入且返回错误，不会让文件无限增长。
- 并发/权限错误：写日志加互斥锁；错误只记录到内存状态 `last_write_error`（路径已脱敏为 `<data-dir>`/文件名，不含绝对路径）并按错误状态变化限频打印日志，不影响主服务；状态里的 `log_writable` 为 `true/false`（首次采样前为 `null` 未知）。
- 管理员接口读取历史时：单次读取量受日志家族 4 MiB 上限约束；导出最多 4000 行/4 MiB，默认按时间正序（旧→新）返回最新可容纳的行。

## 3. 管理员只读 API（冻结路由表 `AuthAdmin`，共 237 条路由）

| 方法与路径 | 说明 |
| --- | --- |
| `GET /api/memory-monitor` | 当前状态：`enabled/read_only/interval_seconds/min_interval_seconds/file/max_*/samples_written/last_sample_at/log_writable/last_write_error/history{...}/last_sample`（最新快照对象或 `null`）。`Cache-Control: no-store`。 |
| `GET /api/memory-monitor/history?lines=N` | 最近 N 条历史（默认 100，最小 1，超过 1000 钳制到 1000；非法/小于 1 返回 422 `{"detail":"请求参数无效：lines"}`），返回 `{count,limit,truncated,skipped_invalid,file,max_lines,max_export_bytes,read_error,lines:[…]}`。 |
| `GET /api/memory-monitor/history?export=1`（`download=1` 同义） | 受上限约束的 JSONL 导出：`Content-Type: application/x-ndjson; charset=utf-8`、`Content-Disposition: attachment; filename="memory-monitor.jsonl"`，默认最多 4000 行/4 MiB，头 `X-Memory-Monitor-Lines`、`X-Memory-Monitor-Truncated`。 |
| `POST /api/memory-monitor/sample` | 管理端触发一次进程内同步采样并写日志（不创建任务中心记录）；成功返回更新后的状态（同 GET），监控被 `JAVSP_MEMORY_MONITOR=0` 关闭时返回 409，已停止返回 503。 |

- 鉴权：三条路由写入 `go/internal/httpsrv/routes_table.go`，均为 `AuthAdmin`；wire 用既有 `guard` 包装。未登录 → 401 `{"detail":"未登录"}`；operator → 403 `{"detail":"需要管理员权限"}`；admin → 200。测试覆盖匿名/operator/admin 正负例。
- 页面入口（最小只读页签，非必需）：`#/settings?tab=memory-monitor`（或 `#/settings?section=memory-monitor`，系统设置 → 内存监控，仅管理员可见）；显示状态、当前快照、最近历史、刷新/手动采样/导出日志，无图表，不显示绝对路径或凭据。

## 4. 本地直接读取/解析命令

```bash
# 1) 直接看宿主机映射的 JSONL（compose 默认 ./data 映射到容器 /app/data）
tail -n 5 data/memory-monitor.jsonl

# 2) 按关键字段简表（jq）
jq -c 'select(.cgroup.available) | {ts, file: .cgroup.stat.file, anon: .cgroup.stat.anon,
  kernel: .cgroup.stat.kernel, shmem: .cgroup.stat.shmem,
  active_file: .cgroup.stat.active_file, inactive_file: .cgroup.stat.inactive_file,
  current: .cgroup.current, heap: .go.heap_alloc, procs: .processes.inspected}' data/memory-monitor.jsonl

# 3) 无 jq 时用 Python 解析
python -c "import json,sys; [print(json.loads(l)['ts'], json.loads(l)['cgroup'].get('stat',{}).get('file'), json.loads(l)['cgroup'].get('stat',{}).get('anon')) for l in open('data/memory-monitor.jsonl', encoding='utf-8') if l.strip()]"

# 4) 通过管理员 API 读取（cookie 与现有登录一致；示例端口 8090）
curl -s -c /tmp/javsp.cookies -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"<密码>"}' http://127.0.0.1:8090/api/auth/login
curl -s -b /tmp/javsp.cookies http://127.0.0.1:8090/api/memory-monitor
curl -s -b /tmp/javsp.cookies 'http://127.0.0.1:8090/api/memory-monitor/history?lines=20'
curl -s -b /tmp/javsp.cookies -X POST -H 'Content-Type: application/json' -d '{}' \
  http://127.0.0.1:8090/api/memory-monitor/sample
curl -s -b /tmp/javsp.cookies -D - -o memory-monitor-export.jsonl \
  'http://127.0.0.1:8090/api/memory-monitor/history?export=1'
```

## 5. 示例采样 JSON

### 5.1 本机 Windows 实际运行输出（真实降级口径）

本机 Windows 11 无 cgroup / `/proc`，`cgroup.available=false` 且带明确原因；Go 统计正常（来自本地启动的 Go 二进制，`data/memory-monitor.jsonl` 第 1 行）：

```json
{"ts":"2026-12-21T18:12:19.438Z","ts_unix_ms":1797876739438,"seq":1,"pid":19396,"os":"windows","arch":"amd64","interval_s":60,"cgroup":{"available":false,"version":0,"stat":{},"error":"cgroup 内存统计仅支持 Linux（当前平台 windows/amd64）"},"processes":{"source":"self","listed":1,"error":"过程统计仅支持 Linux（当前平台 windows/amd64）"},"go":{"heap_alloc":2498240,"heap_sys":12189696,"heap_inuse":4743168,"heap_idle":7446528,"heap_released":7200768,"stack_inuse":393216,"sys":18565368,"next_gc":4194304,"num_gc":1,"goroutines":6}}
```

### 5.2 Linux cgroup v2 口径样例（由伪造 cgroup/proc 夹具生成，非真实容器实测）

以下由单测夹具（`go/internal/memmon/collect_test.go`，cgroup v2 文件 + `/proc/<pid>` 假文件）经同一 `Collector` 序列化得到，用于确认字段形状/命名；**未在真实 Linux 容器验证**：

```json
{"ts":"2026-12-22T02:03:04.567Z","ts_unix_ms":1797904984567,"seq":12,"pid":102,"os":"linux","arch":"amd64","interval_s":60,"cgroup":{"available":true,"version":2,"path":"/","current":720896000,"peak":900000000,"limit":2147483648,"stat":{"file":594542592,"anon":115343360,"kernel":8388608,"slab":4000000,"slab_reclaimable":3000000,"slab_unreclaimable":1000000,"shmem":1048576,"active_file":209715200,"inactive_file":384827392,"active_anon":62914560,"inactive_anon":52428800,"sock":65536,"page_tables":131072,"kernel_stack":262144,"file_mapped":1048576,"file_dirty":4096,"file_writeback":8192,"pgfault":123456,"pgmajfault":78},"events":{"low":0,"high":1,"max":2,"oom":0,"oom_kill":0},"psi":{"some":{"avg10":0.1,"avg60":0.2,"avg300":0.3,"total":1234},"full":{"avg10":0.01,"avg60":0.02,"avg300":0.03,"total":99}}},"processes":{"source":"cgroup.procs","listed":3,"inspected":3,"top":[{"pid":101,"comm":"ffmpeg","rss":81920000,"hwm":92160000,"pss":51200000,"rss_anon":61440000,"rss_file":20480000,"threads":4},{"pid":102,"comm":"javsp-go","rss":61440000,"hwm":62464000,"rss_anon":51200000,"rss_file":10240000,"threads":12},{"pid":103,"comm":"python3","rss":30720000,"hwm":31744000,"rss_anon":25600000,"rss_file":5120000,"threads":3}]},"go":{"heap_alloc":580672,"heap_sys":4030464,"heap_inuse":1089536,"heap_idle":2940928,"heap_released":2940928,"stack_inuse":163840,"sys":8276216,"next_gc":4194304,"num_gc":0,"goroutines":2}}
```

## 6. 采样成本证据（低开销）

- 设计上限：每次采样固定读取 cgroup 目录若干小文件（`memory.stat/current/peak/max/events/pressure/cgroup.procs` 等）+ 最多 64 个 PID 的 `status`/`smaps_rollup`；典型 3 进程夹具实测 **15 次文件读取、约 891 字节读取、约 1.64 ms/样本**（Windows 本机夹具，`TestCollectCostIsBounded`；夹具文件偏小，真实 Linux 每进程 status+smaps_rollup 约 2–4 KB，10–30 个进程仍是几十 KB/分钟量级）。默认每 60 秒一次；不做 GC、不做缓存清理、不写业务数据；管理员接口的读取/导出也受 4 MiB 上限约束。
- 说明：不把 `file` 当泄漏、不把 `ΣRSS` 当物理占用；`file` 变化需结合 `inactive_file/active_file` 与时间序列判断。

## 7. 本地验证结果

| 项目 | 命令 | 结果 |
| --- | --- | --- |
| Go 构建 | `cd go && go build ./...` | 通过 |
| Go 静态检查 | `cd go && go vet ./...` | 0 问题 |
| Go 全量测试 | `cd go && go test ./... -count=1` | 首次全量全部包 ok（含 `internal/memmon`、`internal/httpsrv` 路由清单/鉴权、`internal/wire` 全部路由非 stub 扫描与鉴权负例）；复核时 `internal/httpsrv` 的既有 Windows 目录 mtime 用例 `TestDirOfAndDirSignatureBasics` 出现偶发失败（暂时去掉本轮 httpsrv 改动后仍可复现，与本次改动无关）；`internal/memmon` 与 `internal/wire` 复跑稳定通过 |
| 内存监控单测 | `go test ./internal/memmon -count=1` | 覆盖 cgroup v2/v1/缺失/权限不足/字段异常/嵌套路径/mountinfo、`/proc` 解析与 comm 清洗、进程 Top/检查上限、PSS/异常、敏感文件未读取且输出无敏感内容、轮转/单行上限/总上限/并发追加/导出上限、Monitor 启动异步/父上下文取消/重复与并发 Close/关闭后不再采样/禁用/手动采样/写失败脱敏与限频、HTTP 状态/历史/导出参数校验与 422/409/503、guard 路由路径。 |
| 路由/鉴权负例 | `go test ./internal/wire -run TestMemoryMonitor -count=1 -v` | 匿名 401、operator 403、admin 200；禁用环境变量后无日志写入、手动采样 409；响应/日志无数据目录绝对路径、无 cmdline/environ/媒体路径；三路由均登记 `AuthAdmin` |
| 前端类型检查 | `cd frontend && npm run typecheck` | 通过 |
| 前端单测 | `cd frontend && npm test` | 218 通过 / 0 失败（含新增 `memory-monitor.test.ts` 格式化/状态/上限/缺失数据用例） |
| 前端构建 | `cd frontend && npm run build` | 通过（构建产物写入 gitignored `javsp_web/web/assets/next/`） |
| 本地真实服务冒烟（Windows） | 构建 `javsp-go.exe`，临时 data 目录、`JAVSP_WEB_PORT=18099` 启动 | `/health` 200；启动后异步写入第 1 条日志；匿名 `GET /api/memory-monitor` → 401 `{"detail":"未登录"}`；admin 登录后 GET 状态 200、手动采样 200（`samples_written=2`）、历史 200、导出 200（`Content-Disposition: attachment; filename="memory-monitor.jsonl"`，`X-Memory-Monitor-Lines: 2`）；日志文件 1122 字节、每行合法 JSON。 |
| 轮转/上限测试 | `go test ./internal/memmon -run TestWriter -count=1` | 小上限下文件数 ≤ `maxBackups+1`、每文件 ≤ `MaxFileBytes`、总字节受限、单行超限拒绝、导出按行/字节截断保留最新、并发追加仍为合法 JSONL |

## 8. 未验证/限制（单列）

1. **真实 Linux 容器 cgroup v2/v1 与 PSS 实测未做**：本机为 Windows 11（无 Docker/WSL/cgroup），仅有伪造夹具与 Windows 真实降级路径；需在飞牛/Linux 容器内启动一次确认 `/sys/fs/cgroup`（含 cgroupns 私有或 host 挂载）、`memory.stat` 字段、`smaps_rollup` 权限及真实 719MB/157MB 样例对账。代码对缺失/权限/非 Linux 显式降级，不会让服务失败。
2. `go test -race` 未跑（本机无 gcc）；并发安全通过互斥锁设计与并发测试覆盖。
3. `go/internal/httpsrv` 既有用例 `TestDirOfAndDirSignatureBasics` 在本机 Windows 目录 mtime 粒度下偶发失败（去掉本轮 httpsrv 改动后仍可复现，非本次引入；Linux CI 不受影响）。
4. 最小管理页未做真实浏览器 E2E 测试（仅 `typecheck`/单测/`build`）；按最新澄清页面非必需，主交付为日志/API/CLI。
5. 未推送、未合并、未部署，未触碰 rudd/char 工作区、现有测试容器、生产或 NAS。

## 9. 变更文件

- 新增：`go/internal/memmon/{types,procfs,collect,writer,monitor,handlers}.go`、`go/internal/memmon/{procfs,collect,writer,monitor,handlers}_test.go`、`go/internal/wire/memmon_wire_test.go`。
- 修改：`go/internal/wire/app.go`（创建/启动/关闭 Monitor）、`go/internal/wire/routes.go`（挂载三路由）、`go/internal/httpsrv/routes_table.go`（新增 3 条 Admin 路由，237 条）、`go/internal/httpsrv/web_test.go`、`go/internal/wire/app_test.go`（路由数量断言 237）。
- 新增（最小只读页签，可选）：`frontend/src/features/settings/MemoryMonitor.tsx`、`frontend/src/features/settings/memory-monitor.ts`、`frontend/src/features/settings/memory-monitor.css`、`frontend/tests/memory-monitor.test.ts`；修改 `frontend/src/pages/Settings.tsx`（内存监控页签与 section 解析）。
- 文档：本报告。