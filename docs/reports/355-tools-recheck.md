# 355 · 修复 TOOLS_UNAVAILABLE 启动瞬时失败被永久缓存

- 基线：`main` `dd340ae2`（已 fetch 核对，独立 worktree `cruz0407/tools-recheck`）
- 范围：仅 `go/internal/videorepair` 工具检查/重试/可用性状态、`go/internal/wire` 状态返回、前端修复中心展示与测试；未改修复业务/验证/备份/队列/权限，未改 self-update helper。

## 问题与证据

- `runner.go CheckTools` 原实现只有一次共享 8s context 顺序执行 `ffmpeg -version` / `ffprobe -version` / `mkvmerge --version`；任一步 `err != nil` 或 `ExitCode != 0` 立即返回 `TOOLS_UNAVAILABLE`。
- `manager.go Start` 只在启动时调用一次 `CheckTools`，结果写入 `m.tools`；`Availability` 只读该字段，没有运行期重检，因此更新镜像重建后的首次启动瞬时失败（冷缓存/系统忙/首启争用/超时）会被锁死到下次手动重启容器。
- 用户重启容器（16:01）后恢复，与“启动瞬时失败被永久缓存”一致；未确认 ffmpeg 本身损坏，不将瞬时失败断言为二进制损坏。

## 改动

### Runner.CheckTools（`go/internal/videorepair/runner.go`）

- 每个工具独立尝试超时 `toolCheckAttemptTimeout = 2s`，最多 2 次尝试（一次有限重试），总预算 `toolCheckTotalBudget = 8s`；单个工具失败不会耗尽其它工具的机会。
- 仅对瞬时失败重试一次：context deadline/超时、启动失败（非权限/非缺失）、非 126/127 的非零退出。
- 不重试的确定性失败：路径为空/文件缺失、权限不足不可执行、版本输出异常、mkvmerge 非 v104.0、退出码 126（启动器配置拒绝）。
- 失败分类（`ToolsStatus.ReasonKind` / `FailedTool`，均为受控安全值，不含用户路径/原始 env/原始 stderr）：
  - `missing`：缺少修复工具（含 Linux 启动器退出码 127 且文件不存在）
  - `start_failed`：启动失败/权限不足/启动配置失败
  - `timeout`：context deadline 超时（区别于非零退出）
  - `exit_error`：非零退出（Reason 仅包含白名单工具名与退出码）
  - `version_invalid`：版本输出不符合要求（mkvmerge 锁定 v104.0）
  - `output_invalid`：版本输出为空
- 成功后更新 `r.versions` / 可用状态；硬件能力只在首次成功或从不可用恢复时重探，健康状态下的运行期重检不再额外 fork `ffmpeg -hwaccels`/`vainfo`。
- `RunSpec.TerminateGrace` 可配置（默认仍 6s）；工具检查使用 500ms 宽限，避免取消时长时间等待子进程。
- `Runner.checkMu` 串行化直接并发调用 `CheckTools`，避免多份版本探测并发 fork。
- 仍全程通过既有 `Launcher` 走 low priority/PSI/工具白名单固定 argv 路径，未放宽任何安全检查。

### Manager 运行期重检（`go/internal/videorepair/manager.go`）

- 启动仍立即执行一次 `CheckTools`（不延迟首次可用性）；结果记录到受锁保护的 `m.tools` / `m.toolsNextCheck`。
- 新增策略常量：
  - 成功缓存 TTL：`30s`
  - 失败退避：`3s`
  - 运行期重检总预算：`6s`
- `Availability()`（`Snapshot`/状态读取、`Preview` 预检、`CreateBatch`、`Action` 重试等入口共用）在进入不可用判断前调用 `refreshToolsIfNeeded()`：
  - 退避/TTL 未到不做任何探测（正常可用不频繁 fork）；
  - 到期后单飞（`toolsCheckMu` + 锁内复查时间）执行一次重检，并发调用共享同一结果，不产生多份 `ffmpeg -version`；
  - 成功后刷新 `m.tools`，API/UI 立即恢复可用，无需重启；后续工具持续坏时按 TTL 到期重新降级提示；
  - 部署强制禁用（`JAVSP_REPAIR_ENABLED=0`）、数据库不可用、manager 已关闭时跳过重探；
  - 注入的测试 `ToolsStatus` 且未注入 `CheckTools` 时视为静态状态，不触发真实探测。
- `Deps.CheckTools` 提供可注入测试缝；`Snapshot` 新增安全字段 `reason_kind`、`failed_tool`。
- 未修改修复队列/任务/备份/恢复/验证流程。

### 前端（`frontend/src/video-repair.ts`、`RepairCenter.tsx`）

- `RepairsSession` 增加可选 `reason_kind` / `failed_tool` 类型。
- 新增 `repairAvailabilityNotice` 统一不可用横幅文案，刷新会话后自动消失。
- 新增 `repairSessionPollInterval`：活动任务仍 2s；`TOOLS_UNAVAILABLE` 且无活动任务时以 5s 重试轮询（配合 `useApi` 退避），运行期恢复后 UI 自动更新，健康空闲不轮询。
- 不可用横幅保留 `data-tool-failure-kind` 便于定位分类。

## 重试 / 超时 / 缓存策略汇总

| 项 | 值/行为 |
| --- | --- |
| 单工具尝试超时 | 2s（独立 context） |
| 单工具重试次数 | 1 次（仅瞬时失败：timeout / start_failed / exit_error） |
| 检查总预算 | 8s（Runner），运行期调用方再以 6s 上限包裹 |
| 取消终止宽限 | 工具检查 500ms（普通运行默认 6s 不变） |
| 失败退避 | 3s（单飞；并发调用不重复 fork） |
| 成功缓存 TTL | 30s |
| 失败分类 | missing / start_failed / timeout / exit_error / version_invalid / output_invalid |

## 测试

新增/更新：

- `go/internal/videorepair/tools_recheck_test.go`
  - `TestToolsRuntimeRecheckRecoversAfterStartupTransientFailure`：启动超时失败 → 退避内不重探 → 退避到期读取 Availability/Snapshot 自动重检恢复，无需重启。
  - `TestToolsRuntimeRecheckPersistentFailureBacksOff`：持续失败按 3s 退避，不狂刷。
  - `TestToolsRuntimeRecheckConcurrentSingleFlight`：8 并发 Availability 只触发 1 次运行期重检（启动 1 次 + 重检 1 次）。
  - `TestToolsRuntimeRecheckSuccessTTLAndDegrade`：30s 成功缓存内不重探；TTL 到期重探；工具后续变坏重新降级。
  - `TestToolsRuntimeRecheckBeforePreflight`：预检前自动重检，不再返回陈旧的 `TOOLS_UNAVAILABLE`。
  - `TestToolsRuntimeRecheckSkippedWhenDeploymentDisabled`：部署禁用不探测工具。
  - `TestCheckToolsSuccessOneProbePerTool` / `TestCheckToolsRetriesTransientTimeoutOnce` / `TestCheckToolsRetriesTransientExitOnce`：正常 1 次探测；瞬时超时/非零退出一有限重试后恢复。
  - `TestCheckToolsDistinguishesPersistentTimeoutFromExit`：持续超时与持续非零退出分别分类且最多 2 次尝试；单工具失败不影响后续工具独立检查。
  - `TestCheckToolsMissingAndVersionMismatchStayUnavailable`：真实缺失、空路径、不可执行、mkvmerge 版本不符、输出为空均保持不可用且不假成功、不做无意义重试。
- `go/internal/videorepair/integration_test.go`：`TestCheckToolsFailsClosedWhenMissing` 增加安全分类断言（`missing` / `ffmpeg`）。
- `go/internal/wire/videorepair_test.go`
  - `TestVideoRepairAPIReportsRuntimeToolRecoveryAfterRecheck`：真实 HTTP `GET /api/library/video-repairs` 先返回 `TOOLS_UNAVAILABLE`+`reason_kind=timeout`，退避内不重复探测，到期刷新后返回 `available=true` 且清除原因；响应不泄露媒体根路径。
- `frontend/tests/video-repair.test.ts`：`355 TOOLS_UNAVAILABLE notice and poll reflect runtime recheck recovery` 覆盖不可用展示、恢复后横幅消失、轮询节奏与活动任务节奏。

已执行结果（Windows 本机，Go 1.22.12 / Node v24.16.0）：

- `gofmt -w` 已执行
- `go vet ./internal/videorepair/ ./internal/wire/`：通过（无输出）
- `go test ./internal/videorepair/ ./internal/wire/`：通过
- `node --experimental-strip-types --test tests/video-repair.test.ts`：12/12 通过
- `npm test`（frontend）：310/311 通过；唯一失败为既有环境缺依赖 `tests/query-refresh.test.ts` 导入 `react` 报 `ERR_MODULE_NOT_FOUND`（本 worktree 未安装 `frontend/node_modules`），与本次改动无关
- 前端完整 `tsc`/构建未运行（缺 `node_modules`，同样无法解析 React 类型）

## 未验证项 / 说明

- 未在真实 Linux 容器/飞牛实机复现 16:01 首次启动场景，也未验证真实 VAAPI 设备路径；已通过可注入 CheckTools/Runner 的确定性测试覆盖启动瞬时失败→运行期恢复与并发单飞。
- 未运行 `JAVSP_REPAIR_INTEGRATION=1` 的真实 ffmpeg/ffprobe/mkvmerge 全流程集成测试（需要夹具与 Linux 工具链）。
- 未 push、未部署、未改生产环境/原片；本地 commit。
