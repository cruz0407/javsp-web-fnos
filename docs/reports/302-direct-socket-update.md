# 302 · 免除命令：JavSP 直接挂 Docker socket 的一键自升级

**状态：仓库实现与自动化测试完成；未在真实飞牛 fnOS / Docker 宿主上执行容器重建，未 push、未部署、未触碰生产 NAS、容器、卷或凭据。** 开发前已 `git fetch origin main` 核对：独立 worktree `cruz0407/direct-oneclick` 的 `HEAD` 与 `origin/main` 均为 `407d5e5a`（含 301 Watchtower 方案与首次拉取修复）。301 Watchtower 代码/测试及 296/299 旧助手完整保留，不再作为个人默认，设置页不再显示其配置。

## 用户唯一一次动作

在现有 JavSP 的 Compose（飞牛 UI 编辑器，不用命令行）里给 `javsp-web-fnos` 的 `volumes:` 增加一行，然后重启一次：

```yaml
volumes:
  - /var/run/docker.sock:/var/run/docker.sock
```

此后每次升级只需：管理员打开 JavSP「系统设置 → 系统更新」→ 点击「一键升级到最新版」。不再需要 Watchtower、`docker-compose.override.yml`、`install.sh`、`JAVSP_UPDATE_URL` / `JAVSP_UPDATE_TOKEN` 或任何命令。

## 改动文件

### Go 后端（`go/internal/sysupdate/`）

- 新增 `docker.go`：纯 Go 标准库 Docker Engine API（HTTP over Unix socket dialer，不引入 Docker SDK/二进制）：
  - 自身识别：默认用主机名（Docker 默认即容器短 ID）inspect；找不到时列出全部容器并按 `Config.Hostname`/容器名匹配（优先运行中），校验是当前容器。
  - 读取当前容器 `Id`、`Name`、`Image`（Image ID）、`Config.Image`、`Config.Hostname`/`State`，不读取或返回 Env 值。
  - 仓库从当前容器 `Config.Image` 解析（去掉 tag/digest，缺省 `ghcr.io/cruz0407/javsp-web-fnos`），校验 repository 格式；目标 tag 固定 `latest`。不可变 digest 或非 latest tag 时在状态/响应 `target_note` 说明会升级到 `repo:latest`。
  - `POST /images/create?fromImage=<repo>&tag=latest` 拉取并逐行解析 Docker JSON 流；`error`/`errorDetail.message` 当作失败返回，HTTP 非 200 也失败。
  - 拉取后 `GET /images/<repo>:latest/json` 取新 Image ID；与当前容器 Image ID 相同返回 `already_latest`，不创建 helper、不重启。
  - 创建一次性 helper：名称 `javsp-self-updater-<12位随机hex>`（冲突重试 3 次）、`Entrypoint=["python3"]`、命令 `python3 /app/scripts/docker_self_update.py --socket /var/run/docker.sock --old-id ... --old-name ... --new-image ... --new-image-ref ...`；`HostConfig.AutoRemove=true`、`NetworkMode="none"`、唯一挂载 `/var/run/docker.sock:/var/run/docker.sock`；不传任何环境变量。
  - 启动前通过 `GET /containers/<helper>/archive?path=/app/scripts/docker_self_update.py` 校验脚本存在；当前容器镜像缺少脚本时清理该临时容器并自动改用刚拉取的新镜像尝试；两个镜像都缺脚本时明确报错，现有容器完全不动。
  - helper 启动成功后才返回 accepted；任何拉取/检查/创建/启动失败都释放互斥锁、记录脱敏 detail 并返回非 2xx，不伪装成功。
- `service.go`：
  - 增加 `DockerSocket` / `Hostname` / `DockerTransport`（测试 seam）/ `DockerTimeout` 选项；`NewFromEnv` 读取可选运维环境变量 `JAVSP_DOCKER_SOCKET`，默认检查 `/var/run/docker.sock`（存在且 daemon 可达 / 可识别自身才启用 docker 模式）。
  - 优先级：可用的 Docker socket > 保留的 legacy Watchtower 配置（`JAVSP_UPDATE_URL`/`JAVSP_UPDATE_TOKEN`/`JAVSP_UPDATE_IMAGE`，旧 wire/service 测试仍通过）> 未配置。无 socket 时 `configured=false`，hint 固定为 `给 javsp-web-fnos 的 Compose volumes 加一行 /var/run/docker.sock:/var/run/docker.sock 后重启一次；以后无需命令`；socket 存在但不可用时给出不含 daemon 敏感信息的通用提示。
  - `Status` 增加 `mode`（docker/watchtower）、`docker_available`、`image_tag`、`target_image`、`image_id`、`target_note`；docker 模式返回仓库/latest/Docker 可用性/当前版本/revision/启动时间/升级状态与最近任务；不返回 docker daemon 敏感信息、Env 值、token 或凭据。
  - `RunDocker` 用互斥锁防并发（第二次 `ErrBusy`）；accepted 后保持 upgrading=true/state=accepted 直到进程被替换；already_latest 释放锁、state=idle、detail=已是最新版本；错误路径 state=failed 且 detail 脱敏（截断 240 字符、去除控制字符）。
- `handlers.go`：现有 `GET /api/system-update/status` / `POST /api/system-update/run` 路由不变（仍为冻结路由表 AuthAdmin，仅管理员；无参数校验不变）。run 在 docker 模式同步执行拉取/已最新判断/helper 启动：already_latest 返回 `200 {"already_latest":true,"status":"already_latest",...}`；启动 helper 后返回 `202 {"already_latest":false,"status":"accepted",...}`；未配置 503、并发 409、Docker 错误 502 并带安全 detail。legacy Watchtower 路径保持原 202+后台调用行为。
- `docker_test.go`：mock Docker API（httptest + 注入 transport）：无 socket 最小 hint、docker status 字段与不泄漏、pull 流错误不建 helper/failed、已最新不重建、helper 参数/镜像/网络 none/AutoRemove/绑定 socket/启动、当前镜像缺脚本回退新镜像、两边都缺脚本不碰当前容器、仓库派生/target_note、并发 ErrBusy、handler already_latest/502、repo 解析、自定义主机名经容器列表识别。
- `go/internal/wire/system_update_wire_test.go`：更新未配置断言为最小 socket hint（不再要求 JAVSP_UPDATE_URL）；新增真实 Unix socket mock Docker 的 wire 集成测试：`mode=docker`、`docker_available=true`、仓库/tag 字段、拒绝 query/body 参数、admin run 202 accepted 且 helper 启动、响应不泄漏凭据。

### 升级助手（`scripts/docker_self_update.py`）

- Python 3 标准库（`http.client` + Unix socket，无 requests/subprocess/external 依赖）：
  - inspect 旧容器并校验 ID/名称/运行状态；生成备份名 `<name>-old-<UTC时间戳>`；rename 旧容器失败时直接退出，现有容器不动。
  - 先创建同名新容器再停旧容器，减少停机；`HostConfig` 只按 create schema 白名单复制 `Binds`、long-syntax `Mounts`（top-level `Mounts` 仅在无对应 Binds 时转换）、`Devices`、`PortBindings`、`RestartPolicy`、`NetworkMode`、`Privileged`、`SecurityOpt`、`Tmpfs`、`ShmSize`、`ExtraHosts`、`LogConfig`、`GroupAdd`、`CapAdd`、`CapDrop`、`IpcMode`、`PidMode`、`Ulimits` 等；不复制 inspect 只读字段、不新增 privileged/挂载。
  - `Config` 复制 Env/Labels/Cmd/Entrypoint/User/WorkingDir/Healthcheck/ExposedPorts/Volumes/StopSignal/StopTimeout 等；旧主机名若由 Docker 自动生成（等于旧 ID 前缀）则省略让新容器获得新 ID 主机名（便于 Go 重启后直接识别自己），自定义主机名保留；`Image` 换为新镜像 ID。
  - `NetworkingConfig.EndpointsConfig` 按旧 `NetworkSettings.Networks` 复制网络、`Aliases`、`IPAMConfig`（IPv4/IPv6/LinkLocalIPs）、Links/DriverOpts，不复制 NetworkID/EndpointID/Gateway 等只读字段。
  - 启动新容器后等待 Running + Healthcheck healthy（若有 Health，`unhealthy` 失败；无 Health 时稳定 `--stable-seconds` 窗口），并检测立即退出/反复重启；默认健康等待 240s，可参数化用于测试。
  - 任何创建/停止/启动/健康失败：停止并移除新容器，旧容器 rename 回原名并启动，退出非零并打印脱敏原因；成功后才删除旧容器（不 prune 镜像/卷/数据，保留旧镜像）。日志只含固定文案与容器/镜像 ID/名称，不输出 Env 等配置。
  - 所有 Docker API 请求走可替换 `DockerClient`，便于离线 mock 测试。
- `tests/test_docker_self_update.py`：9 个 mock Docker API 单测：创建参数保持挂载/设备/端口/网络/环境/重启策略并去只读字段、自定义主机名与 long-syntax 挂载、成功重建并删除旧容器（无 prune）、健康失败回滚并重启旧容器、新容器退出回滚、rename 失败不动容器、create 失败恢复旧名且不停止旧容器、等待超时回滚、脚本无 subprocess/external 依赖。

### 前端（`frontend/src/features/settings/`）

- `system-update.ts`：状态解析新增 `mode` / `docker_available` / `image_tag` / `target_image` / `image_id` / `target_note`；标记新增 `image_id`；`evaluateUpdatePhase` 区分成功（新 image_id）与回滚 `rolled_back`（旧 image_id 或旧 revision 回来）；新增 `parseRunResponse` 识别 `already_latest`；新增固定 socket hint / 可复制 `volumes:` 片段；文案改为直连 Docker socket：未配置只说明 Compose 挂载一行，不再出现 Watchtower/override/install.sh/JAVSP_UPDATE_*。
- `SystemUpdate.tsx`：显示当前版本/构建版本/本次启动/目标镜像；已配置显示「一键升级到最新版」大按钮，点击后显示“正在拉取/升级中…”，断线自动轮询重连，localStorage 标记防页面重启丢状态，按钮禁用防重复；`already_latest` 显示「已是最新版本」；重连比较 image_id/revision/started_at 显示「升级完成」或「升级失败，已恢复旧版本（查看日志）」；超时提示；未配置只显示一行挂载说明、可复制的 `volumes:` 片段与文档提示，无 Watchtower/override/install.sh/上传/签名/token/输入框。
- `frontend/tests/system-update.test.ts`：更新为 302 字段/标记/回滚阶段/already_latest/新文案与面板静态约束测试。

### 文档与测试

- `docs/oneclick-update.md`：重写为直接 Docker socket 主说明（唯一一次 Compose 行、飞牛 UI、为何需要 socket、使用流程、保留/不删除范围、公开 GHCR/私有 GHCR 说明、安全边界、失败排查、301 Watchtower 停用兼容、相关文档）。
- `README.md`、`docs/inapp-update.md`、`docs/upgrade-rollback.md`、`docs/reports/296-inapp-update-full.md`、`docs/reports/299-personal-update.md`、`docs/reports/301-oneclick-update.md`：更新个人默认说明为直连 Docker socket / 保留 301 非默认注记。
- `tests/test_oneclick_update.py`：保留原 301 override/install/文档/面板断言，并新增 302 静态断言（socket 文档要点、设置页无旧配置、片段/hint/回滚文案、脚本参数）。

## 安全边界与 Docker API 流程

1. 仅管理员会话可调用状态/运行接口（冻结路由表 `AuthAdmin`；匿名 401、operator 403）。
2. `POST /run` 不接受 query/body 任何参数；不接收 URL、仓库、命令、路径、token。
3. 仓库只从当前容器 `Config.Image` 派生（缺省 `ghcr.io/cruz0407/javsp-web-fnos`），tag 固定 `latest`，不拉取任意镜像。
4. 状态响应不包含 daemon 敏感信息、环境变量值、token、凭据；错误 detail 脱敏截断。
5. helper 只挂 Docker socket、无网络（`none`）、不发布端口、`AutoRemove=true`，只执行固定参数的重建脚本；启动前校验脚本存在；缺失时不破坏旧容器。
6. 允许的固定动作：检查自身容器、拉取固定仓库 `latest`、创建/启动一次性 helper；helper 只重建当前 JavSP 容器，保留所有挂载/设备/端口/网络/Compose 配置；失败回滚；不删除数据/卷/挂载/旧镜像、不 prune、不触碰其他容器/项目。
7. 旧 301 Watchtower 代码保留为兼容回退（socket 不可用且旧环境变量齐全时），但设置页不显示也不需要其配置。

## 本地验证结果

- Go 1.22.12（Windows amd64，`/c/Users/CRUZ/go-sdk/go/bin/go.exe`）：
  - `go vet ./internal/sysupdate/... ./internal/wire/...` 无输出；
  - `go test -count=1 ./...` 全部包通过（`internal/sysupdate` 0.244s，`internal/wire` 27.074s，含新增 Docker 单测与 wire Unix socket 测试、旧 301 Watchtower 测试）。
- Node 24 / npm（`frontend`）：
  - `npm test`：**289 passed, 0 failed**（含更新后的 `system-update.test.ts`）；
  - `npm run typecheck` 通过；
  - `npm run build` 成功（构建输出到 gitignore 的 `javsp_web/web/assets/next/`；测试前从本地其他 worktree 复制了被忽略的 `frontend/node_modules`，未入库）。
- Python 3.12：
  - `pytest -q tests/test_docker_self_update.py tests/test_oneclick_update.py tests/test_personal_update.py tests/test_update_api.py tests/test_update_host.py tests/test_retired_update_imports.py`：**60 passed**（9 新 helper 单测 + 5 静态 + 46 旧 296/299）；
  - `ruff check scripts/docker_self_update.py tests/test_docker_self_update.py tests/test_oneclick_update.py` 通过；
  - `sh -n deploy/oneclick/install.sh` 通过（静态测试执行）。

## 未验证项（真实飞牛/宿主）

- 未在真实飞牛 fnOS 上给 JavSP Compose 挂载 `/var/run/docker.sock`、重启、点击按钮并真正重建容器；Docker Engine API 版本差异、socket 权限（容器用户/root）、实际保留 `/dev/dri/renderD128`、`/dev/fuse`、`/app/data`、`/video`、`/trim/*`、`/certs`、端口、网络别名、Compose 配置均未经真机验证。
- 未验证真实执行 `GET /containers/<created>/archive` 校验脚本在当前/新镜像中的行为（按 Docker API 语义实现，mock 覆盖）。
- 未验证真实 GHCR 拉取最新 `latest` digest、已是最新 Image ID 比较、私有 GHCR 凭据、真实 helper 健康检查 240s 时序（JavSP 镜像 HEALTHCHECK 30s/start-period 60s）与 AutoRemove 日志清理。
- 未验证真实失败回滚（新容器健康失败/端口冲突）后旧容器 rename 回原名并启动的端到端恢复；helper 容器异常退出后日志可能随 AutoRemove 消失。
- 未验证真实浏览器中点击按钮、断线自动重连、重启后会话失效重新登录、localStorage 识别成功/回滚、already_latest 提示。
- 未在真实 NAS 验证飞牛 UI Compose 编辑器保存挂载后的实际合并结果与端口/设备保留；未验证旧 301 Watchtower 与直连 socket 同时配置时的宿主行为。

## 本地提交

本报告及全部改动在独立 worktree `cruz0407/direct-oneclick` 本地提交（基线 `407d5e5a`），**未 push、未部署、未安装任何宿主组件、未修改生产 NAS/容器/卷/凭据**。提交 SHA 见最终交付消息与 `git log -1`。
