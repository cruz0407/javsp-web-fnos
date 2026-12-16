# 阶段 A 并行分区（plan §9 阶段A；一次性落地）

共享：`go/internal/contracts`（类型+IPC 冻结契约，协调者维护）、`go/main.go`（协调者整合 wiring）、`go/go.mod`（协调者加依赖）。
**各 workstream 只改自己的包目录 + 自己的测试；不要改他人目录/contracts/main/go.mod。** 需要新共享类型→回报协调者加到 contracts。

| Workstream | 包目录 | 范围 |
|---|---|---|
| A1 httpsrv | `go/internal/httpsrv` | net/http+chi 路由骨架、auth/session(双cookie+HTTPS优先)、PBKDF2、静态服务+缓存、ETag/304、GZip、双监听；读路径 library/overview/catalog/discovery读/搜图查询 的 handler+缓存+逐请求stat语义 |
| A2 tasks | `go/internal/tasks` | 任务队列(4worker+per-batch限流)+os/exec 子进程托管+取消/恢复(recover_interrupted_tasks)、状态机、task_store/media_index SQLite、data/ JSON 单写者(fsync+flock)、调度器(cron) |
| A3 fnos | `go/internal/fnos` + `go/internal/imaging` | fnos bridge(trimmedia 首写备份/每片事务/增量/挂载保留/审计)、图像(Go jpeg/png、cgo libwebp q90method4、黑帧601-2截断12/3/28、拼图、MAE)、搜图特征 v2+重建索引 |
| A4 sidecar | `go/internal/sidecar` + `go/internal/discovery` | Python sidecar spawn/IPC(§6)/日志环形缓冲/熔断JSON、cookiecloud AES-ECB+PKCS7、extension API、AI 宿主、noVNC WS 代理+token 授权、discovery 榜单/健康/verification 透传(不改反爬语义) |

约定：
- 每包暴露 `RegisterRoutes(mux *http.ServeMux, deps Deps)`（deps 接口由协调者在 contracts 定稿后下发）；当前阶段先实现纯逻辑+handler+单测，wiring 后置。
- 存储一律经 SQLite(modernc.org/sqlite 或 mattn) + data/ 单写者；WAL/BEGIN IMMEDIATE/casefold/json_extract 语义对齐 inventory §10。
- parity：对照 Python 现行为写测试（字节级/视觉级/特征级分级，plan §10）；高风险 17 条涉及本包者必测。
- 交付：候选分支（从 cruz0407/189-go-dev 建）+ 报告 + worker_done；不自行合 main/dev，协调者整合。
- 模型 ali/deepseek-v4.1-flash-1214；复杂设计/整合/最终核对留主模型。