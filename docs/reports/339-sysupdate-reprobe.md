# 339 · 修复一键升级启动瞬间 Docker API 超时后永久“未启用”

- 基线：`main` `69508c80`（已 fetch 核对），分支 `cruz0407/sysupdate-reprobe`。
- 范围：`go/internal/sysupdate`、`docs/oneclick-update.md`、本报告；未改生产环境、未 push、未部署。

## 根因与路径

路径：进程启动 → `wire/app.go` 创建 `sysupdate.NewFromEnv` → `sysupdate.New` 启动探测 → `GET /api/system-update/status` / `POST /api/system-update/run` → `Service.Status` / `RunDocker` / `runHandler` → 前端设置页。

1. `New` 在 Docker socket 存在时只调用一次 `probeDocker`（3 秒超时）。
2. 宿主机重启期间 Docker API 短暂超时或返回非 200 时，探测失败，服务把 `modeReason` 设为 `DockerUnavailableHint`，`mode` 保持空；后续进程内没有任何重新探测入口。
3. `Status()` 只读进程内快照，`/api/system-update/run` 也因 `isDockerMode()` 为假直接按未配置拒绝，因此页面会一直显示“尚未启用”，只能再次重启 JavSP 容器恢复。
4. 没有 socket 的情况与“socket 已挂载但 daemon 暂时不可用”被混在同一生命周期里：前者需要改 Compose 后重启，后者只是启动瞬间不可用，应当可以运行期恢复。

## 修复行为

- 保留启动探测与原有固定文案/安全边界；新增运行期按需重新探测：
  - `Service.Status()`、`POST /api/system-update/run` 入口和 `RunDocker()` 在到期时调用 `refreshDockerIfNeeded()`。
  - 成功探测后更新 `mode=docker`、当前容器快照、镜像仓库、`target_note`，清除不可用提示；`Status` 恢复 `configured=true`、`docker_available=true`，页面刷新/重新请求即可看到一键按钮。
  - 若原本已配置成功、后续探测失败，则真实降级：清除 Docker 快照并返回不可用提示；如果保留的 Watchtower 配置完整，则按原兼容语义回退到 `mode=watchtower`，不再继续探测 Docker。
  - 启动时 socket 文件不存在仍直接返回 `DockerSocketHint`，不会创建 Docker client，也不会在运行期误报可用；socket 在启动后被移除时也能区分为 socket missing。
  - 探测错误内部分类为 `socket missing` / `daemon unavailable` / `self container unresolved`，只用于选择固定提示与安全日志标签；底层错误不返回浏览器，不新增任何请求参数/路径/命令输入。
- 并发与时间策略：
  - `probeMu` 串行化探测（单飞），并发 `Status` 共享一次探测，不产生 data race。
  - `dockerMu`（RWMutex）保护运行期可变 Docker 状态；探测网络请求期间不持有状态锁，`Status` 读取不被长时间持锁阻塞。
  - 时间来源沿用可选注入的 `Options.Now`（同时用于请求时间和探测 TTL/退避），单测可确定性推进时钟。
  - 常量：探测超时 `3s`（沿用原有有界超时，覆盖 ping + resolveSelf）、成功缓存 `30s`、失败退避 `3s`。TTL/退避内 `Status` 不打 Docker；过期后才重新探测。
- 前端：组件原本在打开设置页/刷新页面时请求一次 `/api/system-update/status`；该请求现在会触发到期重探测并同步返回恢复后的状态，所以刷新页面即可看到可用，无需重启 JavSP。未改 UI 文案与请求契约（仍不接受 body/query）。

## 修改文件

- `go/internal/sysupdate/service.go`：拆分校验原因与 Docker 状态、加锁快照、`Status`/`Begin`/`RunDocker` 读取与刷新。
- `go/internal/sysupdate/docker.go`：探测错误分类、`probeDocker` 返回 error、`refreshDockerIfNeeded`、TTL/退避/超时常量、并发安全读取。
- `go/internal/sysupdate/handlers.go`：`POST /api/system-update/run` 路由判断前刷新。
- `go/internal/sysupdate/reprobe_test.go`：新增覆盖测试。
- `docs/oneclick-update.md`：排查说明补充自动重探测行为与报告链接。

## 测试与结果

在 `go/` 下使用 Go 1.22.12：

- `gofmt -w`（仅改本次涉及文件）
- `go test ./internal/sysupdate/ ./internal/wire/` → 全部通过：
  - `ok javsp-go/internal/sysupdate 0.227s`
  - `ok javsp-go/internal/wire 37.846s`
- `go vet ./internal/sysupdate/ ./internal/wire/` → 无输出（通过）。
- 新增单测（`reprobe_test.go`）覆盖：
  - 启动探测首次 transport timeout / HTTP 500 失败后，运行期退避到期 `Status` 恢复为 `mode=docker`、可用并有镜像信息；退避内不重复打 Docker。
  - 无 socket 在推进 1 小时/24 小时后仍 `Unavailable + DockerSocketHint`，`RunDocker` 仍返回 `ErrNotConfigured`。
  - 成功 TTL 内多次 `Status` 不重复 ping；TTL 过期后重新探测；后续 daemon 失败真实降级；失败退避内不重试；再次恢复后重新可用。
  - 16 个并发 `Status` 共享一次单飞探测（ping 次数仅 +1）。
  - `POST /api/system-update/run` 在启动探测失败后无需先 `Status`，运行期恢复并完成 Docker 路径（返回 `already_latest`）。
  - Watchtower 兼容：回退模式下不探测 Docker；Docker 成功后再降级时若 Watchtower 配置完整则回退到 `mode=watchtower`。
- 回归确认：`go test -count=20 -run "TestConcurrentStatusSingleflightsDueDockerProbe|TestDockerProbeSuccessTTLBackoffAndDegrade|TestStatusRecoversFromStartupProbeTimeoutAndHTTP500" ./internal/sysupdate/` → 通过。
- `go test -race` 未能运行：本机没有 `gcc`/cgo（`cgo: C compiler "gcc" not found`），已用并发单测与 `go vet` 替代，真实 race 检测待在具备 cgo 工具链的环境或 Linux CI 运行。
- 前端未改 UI/文案，未新增前端测试；静态相关约束可按需运行 `frontend` 测试与 `tests/test_oneclick_update.py`。

## 未验证项

- 未在真实飞牛 NAS 上复现“宿主机重启瞬间 Docker API 超时 → 运行中恢复”的端到端场景；已用 mock transport 的 timeout/HTTP 500 与真实 unix socket wire 测试覆盖 Go 侧路径。
- 未验证真实 Docker daemon 在容器内 socket 文件被移除/重建的边界场景。
- 未在具备 cgo 的环境执行 `go test -race`。
