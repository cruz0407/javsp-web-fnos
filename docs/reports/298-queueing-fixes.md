# 298 · 排队修复与验证

独立工作树，`git fetch origin main` 后 HEAD、origin/main 均为 `4ce26597`。读完 297 后，按局部证据分三步：先用阻塞 mock 约束强刷和活动轮询，再复现 copy 取消未传到子进程，最后在现有操作事件内记录等待和尝试。下列 Go 文件相对 `go/internal/`。不改并发、重试、超时、外站校验、人工流程或持久化格式。

## 1. copy：切断已经取消的工作，不猜测失败可重试性

- 297 的 26 次里 23 次失败，345.82 秒占 copy 秒数 85.6%，占全量 26.8%；平均每次成功摊 134.59 秒。没有逐次源结果，**不能断定 23 次主要是未收录、超时或重试**。`javsp_web/copy_crawlers.py:69,94,150` 去重并区分空结果和失败；`javsp_web/movie_copy.py:852–929` 按顺序尝试，首个匹配即返回。`vendor/JavSP/javsp/__main__.py:136–225` 是普通抓取的重试循环，并非每个 copy 都重跑整链。`taskscan/retry.go:100,216` 是显式重试路径。相邻启动不证明自动重排；外部未收录或空简介无法靠扩池解决。未跳过后备来源、未加负缓存或退避。
- **确证浪费**：原 `Manager.Cancel` 能停止已登记抓取进程，但 copy 由 `taskscan/copy_task.go:450,533–548` 的一次性 `CommandContext` 运行，原先只继承 worker 背景上下文与预算，用户取消后仍可占槽。`tasks/copy_run.go:15–41`、`tasks/queue.go:641–645,845–849` 现在按运行实例登记独立子上下文，在取消写入成功后按任务 ID 通知，结束时移除。只中断 fetch 子进程，不取消原上下文；原来的取消复查、人工 scope 关闭、预览收尾与终态持久化仍运行。保留原输出、错误及尝试汇总；无更改 NFO 写入或翻译失败回退。
- `taskscan/taskhandlers_test.go:556` 在 sidecar 内触发真实 Manager.Cancel：修复前上下文未取消，修复后立即为 Canceled，持久状态 cancelled 无错误。原失败保留 NFO、人工保护、翻译回退、预览取消测试也通过。只省已取消的剩余抓取时间；未测真实子进程树、继承管道或人工会话释放延迟，不声称已节省历史 345.82 秒。
- `taskscan/copy_task.go:477–480`、`tasks/copy_run.go:43–70`、`tasks/queue.go:859` 将本次结构化源行分成成功、未收录、空简介、错片、验证/拒绝、超时、网络/HTTP、解析、其他九类。`task_end.copy_*` 只发非零计数，未知值不透传；一次任务可含多类，源成功不等于写回成功，缺行不能当零失败，外层超时/进程异常/翻译/写入不从字符串推断。未采集源名、原因正文或额外标识。`tasks/queueing_test.go:9` 检查分类、未知值、跨次清理。

## 2. 批门：保留首个合资格调度，区分真正排队与创建延迟

`taskscan/gap.go:349` 把 copy 批限写为 1。297 三项同时就绪估算第三项等 8.815 + 19.090 = 27.905 秒，与创建至启动 28.095 秒差约 0.19 秒；没有证据说明漏唤醒。`tasks/queue.go:256–283,321,386–413,839–844` 在队列项内保存单调时间和是否曾在扫描时被批额度挡住，随 `task_start` 发 `queue_wait_ms`（实际追加至 worker 开始，不含准备/恢复前历史）与 `batch_blocked`。后者不是阻塞时长；全局无空槽时可能根本没扫描，false 不排除批门影响。直接 RunTask 不伪造排队时间。每个 pending 项固定额外开销，不新增定时扫队或日志写次。

`tasks/queueing_test.go:52` 两槽、同批限 1、跨批一项：观测顺序为首项→跨批→同批第二项，只有最后一项观测到批阻塞。配对预览仍免批额度。`memmon/oplog.go:36–38,271–284` 限定新增字段名和整数/布尔类型，`memmon/queueing_test.go:9` 验证拒绝字符串和嵌套内容。沿用 `wire/app.go:441` 的有界日志，可能略缩短轮转覆盖窗。

## 3. 活动下载：只复用重叠期间完成且落账的 GET

`dlmgr/service.go:61–68,1247–1306,1463–1559`、`dlmgr/poll.go:21–90`：`pollMu` 仍串行，改为容量一的可取消门。进入与 GET 返回用原子序号排序，避免粗粒度时钟同刻误判。只在有重叠者时记录每作业最后一次成功落账的凭据（内存中的匹配信息，不含响应副本）；最后一人离开清空。等待者重新枚举，检查归属、状态、无在途变更、同 client/服务身份/作业实例/远程 ID/代次，且 GET 完成序号晚于本次进入。失败、账本写失败、换代或已完成的旧读取按原串行路径重读。`service.go:277,965` 在换代或其他写回时清除匹配信息。等待取消不取消领读者。`client.go:409` 普通 GET 之外的创建确认、单项刷新、重试、取消、`scrape.go:148,262` 对账与提交不合并；后台仍可占门等待对账。

`dlmgr/queueing_test.go:29` 阻塞本地 mock：两页十项完全重叠实测 10 GET（逐轮基准 20，减少 50%）；两项只重叠第二项时为 3 而非 2；前后台互为领读者均能共享，后台排队时另一个待对账任务仍恰好提交一次。覆盖等待取消、远端失败、落账失败、替换实例、服务身份/client/代次变化、下一轮强制新读。不是现场延迟数据；慢单轮、非重叠轮询仍逐项串行。

## 4. 榜单：只共享同键成功的在途强刷

`discovery/ranking.go:30–56,225,272–307,352–367,497–503,665,732,855`：原分片锁保护同一批 Go map，且文件读、写分别加锁，异键可并发改 map 或丢整板。改用每个缓存实例的状态锁覆盖共享状态和整文件读改写，远程 Fetch 在锁外。仅同来源、解析后周期、URL、同起始完整板及首页代次的强刷可加入；结束后重读已落盘完整板，核对代次、时间戳、身份和错误，不共享可变 map。失败、并发导入抢先写、落盘失败等不发布成功。普通 TTL、失败节流、人工验证合并规则不改；订阅调度不动。

`discovery/queueing_test.go:22,85` 同键五请求阻塞重放从修复前 5 次 Fetch 降至 1 次；两请求首轮失败或被同时间戳导入取代时均为 2 次，后续独立强刷重新访问；异周期同时进入 Fetch 且两板均保留。代价为跨键本地状态段串行。现有 `wire/discovery.go:123,183` 与 RankingCache.Get 无请求上下文，未改 API 或声称可中断榜单等待；不提供跨进程协调。

## 验证、边界与上线前检查

Windows amd64，Go 1.26.12，`GOPROXY=off`，关闭外部下载 E2E，临时测试账本/存储及本地 mock。下列在 `go/` 运行通过（Bash 展开）：

```bash
go vet ./internal/{discovery,dlmgr,tasks,taskscan,memmon}
go test ./internal/{discovery,dlmgr,tasks,taskscan,memmon} -count=1
go test ./internal/{wire,httpsrv} -run 'TestMemoryMonitorClearAndOperationsWire|TestDiscoverySourceUsesRankingCache|TestDiscoveryReadEndpoints' -count=1
go test ./internal/{dlmgr,discovery,tasks,memmon,taskscan} -run 'TestQueue|TestCopyHandlerCancelledDuringFetchMarksCancelled' -count=10
```

本机无 CGO 编译器，`go test -race` 未能启动；无 gopls，不能称 LSP 全绿。静态扫描提示 `tasks/queue.go:931` 的既有动态 exec，已核对 `defaultCommand` 使用配置解释器、参数分离，未改该启动路径。未跑全仓、真实站点、Linux 子进程或生产负载；未 push、部署或访问生产资源。

上线须另行授权。先在有 CGO 的环境补五包 race、真实取消和人工 scope 释放；隔离环境按 1/10/50 作业、1/2/5 页测 GET、等待与数据年龄 P95。监测至少一周且重点类型各 ≥100 次，按批大小比较排队 P95、每成功服务秒、空结果与超时分布。297 高内存采样 25 点中 22 点在任务外，不能按窗均 0.12% 扩池；预览、Chromium、FFmpeg 仍需联合测峰。固定全局仅在隔离重放中比较批限 1/2，要求等待降 ≥20%、成功率不降、交互 P95 与内存峰值不增逾 10%。出现陈旧跨身份读、重复/丢写、取消失效、对账遗漏、限流或 OOM 即停并回退本提交；无格式迁移。
