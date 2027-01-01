# 327 · 功能开关改到管理员中心 UI（去掉改 compose/env 的负担）

> 基线：`main` `52e5ff3d`（含 324 修复中心与 325/326 修订）。本报告记录根因、改动、默认策略、自动安全根规则、权限与安全取舍、测试结果与未验证项。本地 commit，未 push、未部署、未触碰生产 NAS/原视频/凭据。截图均为中性合成夹具（`docs/reports/327-repair-ui-enable/`）。

## 1. 根因

- `Dockerfile.go` 镜像默认写入 `JAVSP_REPAIR_ENABLED=0 JAVSP_REPAIR_ROOT=`；`wire/videorepair.go` 要求 `JAVSP_REPAIR_ENABLED=1` 且 `JAVSP_REPAIR_ROOT` 非空才允许初始化根与工具；`Manager.Availability()` 在 env 关闭时直接返回 `DISABLED`，导致管理员 UI 的 `policy.enabled` 在默认镜像里永远无法生效。
- 个人飞牛用户升级镜像后仍看到“修复功能当前不可用（DISABLED）——修复功能未启用（部署端 JAVSP_REPAIR_ENABLED=0）”，为开启一个功能必须改 compose 环境变量并重新部署，体验不可接受。
- 安全前提仍必须保留：不能接受 Web 请求里的任意路径/根目录，默认不自动开始修复，备份/全片验证/原子替换/325 删除门禁/低优先级/硬件检测/权限/CSRF 全部保留。

## 2. 改动

- **部署门槛（可选 env，不再由镜像默认强制关闭）**
  - `Dockerfile.go` 的 runtime `ENV` 移除 `JAVSP_REPAIR_ENABLED=0` 与 `JAVSP_REPAIR_ROOT=`；`.github/workflows/docker-fnos.yml` 镜像元数据契约改为断言两者未设置；`tests/test_docker_image_contract.py` 更新为检查 `ENV` 指令里不存在这两个强制项。
  - 选定语义（`videorepair.ParseDeployGate`，写明于代码/README/本报告）：
    - **未设置**（或空）：`auto`。部署端不阻塞，由管理员 UI 的 `policy.enabled` 控制队列；`policy.enabled` 默认仍为 `false`，不会自动开始任何修复。
    - **`JAVSP_REPAIR_ENABLED=1`**：`enabled`。部署端显式允许（仍不会自动开始队列，管理员仍需在 UI 打开开关）。
    - **`JAVSP_REPAIR_ENABLED=0`**：`disabled`。明确的部署端 kill switch：始终禁用，UI 显示 `DEPLOYMENT_DISABLED`，管理员无法在 UI 绕过；需移除该变量后恢复 UI 控制。
  - `Manager`/`Availability` 不再因 env 缺省返回 `DISABLED`。`Start` 仅在显式 `=0` 时跳过工具探测与恢复（仍检查未完成提交并给恢复告警）；`auto/1` 正常探测工具与做启动对账，但队列仍受 `policy.enabled`（默认关）约束。
  - 快照新增 `deployment: { gate: "auto"|"enabled"|"disabled", root_source: "env"|"media_dir"|"indexed"|"none" }`；只返回分类，不返回真实根路径。
- **自动安全根（只来自服务端可信来源）**
  - 优先级（`videorepair.resolveRootFS`）：
    1. 部署端显式 `JAVSP_REPAIR_ROOT`（必须绝对路径）；
    2. 可信媒体目录：`JAVSP_FNOS_MEDIA_DIRS`（兼容 `:`/`;`/换行，并保护 Windows 盘符）、持久化飞牛媒体目录配置 `fnos.LoadSettings().MediaDirs`、存在且为目录的 `/video` 挂载；
    3. 已索引本地视频目标路径的共同祖先目录（单个目标取父目录；跨盘无共同祖先时取前几个已存在父目录；**永不选择文件系统根 `/` 或盘符根**）。
  - 只有目标路径实际位于该根之下（`relativeUnderRoot` + 受保护相对路径校验）才可预检/修复；不在根下的目标会被拒绝。
  - 候选目录必须存在且为目录；Linux 后端 `files_linux.go` 还检查：可打开、文件系统类型在允许白名单（拒绝网络/叠加文件系统）、`faccessat(W_OK)` 可写。失败分类：无法推导/不存在/不是目录/不可写/文件系统不接受 → `ROOT_UNAVAILABLE`；非 Linux 无测试沙箱 / 不支持同盘原子替换 → `PLATFORM_UNSUPPORTED`；UI 会显示具体原因而不是假装可用。
  - 可选 `JAVSP_REPAIR_ROOT` 用于媒体路径不在自动候选内时显式覆盖；Web 请求仍无任何接口可设置或修改根目录。
- **UI（Lumen 浅/深/移动端）**
  - `RepairCenter`：默认 `available=true && policy.enabled=false` 时显示信息横幅“修复功能未启用（默认关闭，管理员可开启）· 无需修改部署参数”，不再把 `JAVSP_REPAIR_ENABLED=0` 当成普通用户阻塞；显式 kill switch 单独显示 `DEPLOYMENT_DISABLED` 危险横幅并禁用开关；已开启显示“修复功能已启用”；顶栏新增“功能开关 / 根目录”分类 chip（如“由管理员中心控制（默认关闭）· 自动推导（媒体目录）”）。管理员复选框文案区分“未启用 · 管理员可开启 / 已开启 / 不可用”。
  - `RepairPolicy`：策略面板开关及文案说明“无需改 compose/env；部署端 JAVSP_REPAIR_ENABLED=0 只是可选强制禁用”，不可用时显示准确原因；保存按钮/开关在不可用或 kill switch 时禁用。
  - `VideoCompatibility` / `FilmDetail`：默认未启用提示改为“可由管理员开启，去转换与修复中心打开修复队列总开关”；普通用户仍无导航、无入口、直访仅“需要管理员权限”且不请求修复 API。
  - `frontend/src/video-repair.ts` 新增 `deploymentGateLabel` / `repairRootSourceLabel` / `repairDeploymentSummary` 类型与展示 helper。
- **文档**：README 的“转换与修复中心”章节更新为默认无需 compose/env、管理员 UI 开启、自动根规则与可选 env 说明；`docs/reports/324-ctts-repair-impl.md` 添加 327 更新说明并标注旧“镜像默认关闭/部署端必须设置两变量”描述已被取代。

## 3. 默认策略与权限/安全取舍

- 默认仍**关闭**：`DefaultPolicy().Enabled=false`，镜像不自动开启、不自动排队、不自动写媒体；管理员需要在 UI 明确开启并仍走每次确认、备份、全片验证与 325 删除门禁。
- **管理员可一键开关**：`POST /api/library/video-repairs/settings`（`AuthAdmin`）持久化 `policy.enabled` 到独立 SQLite，重启后保留；关闭队列立即停止领取，已运行任务仍按安全逻辑完成/取消/恢复。
- **普通用户不能开启**：全部修复接口仍是 `AuthAdmin`，operator 直访与 POST settings 均 403；UI 无导航/无开关/不发修复请求。
- **根不可由 Web 指定**：根来源仅为可信 env/媒体目录/已索引路径；请求体拒绝未知字段，无任何 root/path 参数；API 不返回真实路径或根路径。
- **不可绕过部署 kill switch**：显式 `JAVSP_REPAIR_ENABLED=0` 时即使数据库里 policy.enabled 被保存为 true，`Availability` 仍为 `DEPLOYMENT_DISABLED`，`Preview/CreateBatch/tick` 全部拒绝；UI 也禁用开关，如实显示。
- **未改动**：325 删除门禁、备份/恢复/原子替换、全片验证阈值、低优先级/PSI/cgroup、硬解检测与回退、CSRF/Origin/Sec-Fetch-Site/16KiB/幂等/版本 CAS/错误脱敏逻辑均保持原样。

## 4. 测试证据（本机 Windows，Go 1.22.12 / Node 24 / ffmpeg 8.1.2 / mkvmerge v104.0 / Chromium Playwright）

| 命令 | 结果 |
| --- | --- |
| `go test ./internal/videocompat ./internal/videorepair ./internal/wire ./internal/httpsrv -count=1` | PASS（videocompat 0.86s / videorepair 0.96s / wire 83.4s / httpsrv 5.9s） |
| 新增 Go 单测（`root_test.go` + `manager_test.go` + `wire/videorepair_test.go`） | PASS：`ParseDeployGate` 四态；默认无 env 时 `Availability` 不再 `DISABLED` 且 policy 默认关、可设置开启并跨重启持久化；显式 `DeployGateForceOff` → `DEPLOYMENT_DISABLED` 且无法被 policy 绕过；自动根从媒体目录/已索引共同根推导；目标在根内通过、根外 `CONFLICT`；无根/显式根不是目录 → `ROOT_UNAVAILABLE` 且原因含 `JAVSP_REPAIR_ROOT` 提示；非 Linux stub → `PLATFORM_UNSUPPORTED`；`IndexedRootCandidates` 不选择文件系统根；wire 默认无 env + `JAVSP_FNOS_MEDIA_DIRS` 自动根、`deployment.gate=auto/root_source=media_dir`、settings 开启持久化且不泄露路径；显式 `=0` 返回 `DEPLOYMENT_DISABLED` 并保留原有 CSRF/权限/幂等/版本/硬件编码拒绝断言 |
| `go vet ./internal/videorepair ./internal/wire` | PASS |
| `GOOS=linux GOARCH=amd64 go test -c ./internal/videorepair` | 编译通过（Linux fd 锚定/可写检查/limits 测试需 Linux 机运行） |
| `cd frontend && npm test` | PASS（307 单测，含新增 327 deployment 标签/根来源 helper 用例） |
| `cd frontend && npm run typecheck` | PASS |
| `cd frontend && npm run build` | PASS（vite build） |
| `JAVSP_GO_BIN=... JAVSP_FFMPEG=... JAVSP_FFPROBE=... JAVSP_MKVMERGE=... NEXT_REPAIR_SCREENSHOTS=docs/reports/327-repair-ui-enable node tests/next_repair_browser.cjs` | PASS（真实 Chromium + 真实 Go 后端 + 真实工具：**未设置 `JAVSP_REPAIR_ENABLED`/`JAVSP_REPAIR_ROOT`**，仅保留 compose 已有 `JAVSP_FNOS_MEDIA_DIRS` 自动推导根；默认状态“未启用（默认关闭，管理员可开启）”且不出现 `JAVSP_REPAIR_ENABLED=0` 阻塞文案 → 管理员 UI 一键开启 → 兼容性清单/确认框/预检/队列/自动删除/保留-恢复-清理/失败重试/暂停领取全流程；普通用户无入口、无请求、POST settings 403；显式 `DEPLOYMENT_DISABLED` 覆盖状态显示正确且开关禁用；旧 API 404 降级；浅/深/390/320 截图与对比度/无横向溢出检查） |
| `python -m pytest -q tests/test_docker_image_contract.py` | PASS（29 passed, 144 subtests；含镜像 `ENV` 不再强制 `JAVSP_REPAIR_ENABLED`/`JAVSP_REPAIR_ROOT` 与 workflow 镜像元数据断言） |

截图（`docs/reports/327-repair-ui-enable/`）：`repairs-default-disabled-light-1440.png`（默认未启用 + 管理员可开启 + 自动根 chip）、`repairs-policy-light-1440.png`、`repairs-deployment-disabled-light-1440.png`（显式部署禁用）、`repairs-success-light-1440.png`、`repairs-states-light-1440.png`、`repairs-dark-1440.png`、`repairs-mobile-light-390/320.png`、`repairs-mobile-dark-390.png`、`repairs-operator-denied-1440.png`、`compatibility-repair-*`、`compat-old-api-light-1440.png`。

## 5. 用户如何只通过 UI 开启（无需改 compose/部署参数）

1. 升级镜像后直接用管理员登录；
2. 左侧进入「转换与修复」，默认看到“修复功能未启用（默认关闭，管理员可开启）· 无需修改部署参数”和“根目录：自动推导（媒体目录）”；
3. 勾选「修复队列总开关」即可启用（仍默认低优先级、单并发、需预检/确认/备份/全片验证；不会自动开始修复）；
4. 回到「播放兼容性」或影片详情，对高风险视频点击「无损修复」。

若页面显示 `ROOT_UNAVAILABLE`：按提示确认媒体卷挂载（`/video` 或 `JAVSP_FNOS_MEDIA_DIRS`）存在可写，或在部署端可选设置 `JAVSP_REPAIR_ROOT=/可写媒体根`；若显示 `PLATFORM_UNSUPPORTED`：当前平台不支持同盘原子替换（生产需 Linux 容器）；若显示 `DEPLOYMENT_DISABLED`：部署端显式设置了 `JAVSP_REPAIR_ENABLED=0`，移除即可。

## 6. 未验证项

1. **真实飞牛 NAS 路径/挂载**：本机 Windows 无法验证生产 `docker-compose.fnos.yml` 中 `/vol1/1000/飞牛影视/11:/video` 挂载的自动根推导、真实目录可写性、文件系统白名单（ext4/btrfs 等）与 Linux `faccessat(W_OK)` 行为；由代码路径与 Windows 测试沙箱/模拟根覆盖，需部署端实测确认。
2. **Linux fd 锚定替换/可写检查/limits 测试**：`files_linux.go` 与 `limits_linux_test.go` 仅交叉编译通过（`GOOS=linux go test -c`），真实 Linux 运行、只读挂载 `ROOT_UNAVAILABLE`、容器内替换/恢复/清理与低优先调度需 CI/测试机执行。
3. **Docker 镜像构建与容器内验收**：本机无 Docker，`Dockerfile.go` 移除默认 env 后的真实镜像构建、镜像 `docker inspect` 元数据与 `repair_runtime_probe.sh` 仍在 CI/部署端执行。
4. **VAAPI 真实硬件**：无 `/dev/dri`/vainfo，维持 324 的未验证说明；本次未改硬解路径。
5. **真实 NAS 上 2h/5GB 长片与飞牛实际直放**：仍按 325/326/324 要求在飞牛上用两组独立副本验证后才对真实媒体确认替换；本次仅验证 UI 开关与流程，未触碰真实媒体。

## 7. 边界声明

未 push、未部署、未改生产 NAS/原视频/凭据；所有浏览器/工具测试使用隔离临时根与中性合成夹具。
