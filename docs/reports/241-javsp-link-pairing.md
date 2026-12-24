# JavSP 连接光鸭授权与复用现有刮削目录（去掉手工令牌）

- 仓库：`cruz0407/javsp-web-fnos`
- 候选分支：`cruz0407/javsp-link-pairing`
- 基线：`origin/main @ d5dcb6d4`（独立工作区）
- 状态：本地候选提交；未 push、未合 main、未部署、未触碰生产 NAS/真实库/凭据。

## 1. 目标与完成情况

- 删除手工联动令牌与三套目录字段（`token`、`root_map`、`allowed_roots`、`service_target_dir`），不保留 fallback。
- 新增光鸭配对客户端流程：填光鸭地址 -> 发起配对 -> 光鸭管理员同意 -> JavSP 轮询一次性取得 `client_id` + `credential` + `approved_dir`，原子写入 `download-manager.json`（0600）；未批准前不写凭据。
- 联动目录从现有 `JAVSP_FNOS_MEDIA_DIRS` + `JAVSP_FNOS_PATH_MAP` 自动推导（生产 `/video` ↔ `/vol1/1000/飞牛影视/11`），只读展示；映射缺失或多根无法唯一确定时返回清晰错误。
- 作业 `target_dir` 使用已批准联动目录（光鸭侧建 `<approved_dir>/<job_id>/`）；JavSP 不再接受前端目标目录，客户端传入的 `target_dir` 被忽略。
- 保留现有作业/轮询/重试/取消/路径门禁/精确刮削/重启恢复/幂等/取消/预览并发语义。

## 2. 后端改动

### 2.1 配置与迁移

- `go/internal/dlmgr/types.go`
  - `Config` 改为：`Enabled`、`ServiceURL`、`ClientID`、`ClientName`、`Credential`（仅服务端 0600）、`LinkedLocalDir`、`LinkedServiceDir`、`AutoScrape`、`PresetID`、`PollIntervalSeconds`、`StabilitySeconds`。
  - `PublicSettings` 删除 `token_set`/`root_map`/`allowed_roots`/`service_target_dir`；新增 `connected`、可选 `client_id`/`client_name`、只读 `linked_dir`、`pair` 快照；永不返回 `credential`/`poll_token`。
  - 内部 `linkedRootMap()` 用唯一联动目录生成服务端→本地根映射；`effectiveAllowedRoots()` 只返回本地联动目录。
- `go/internal/dlmgr/service.go`
  - 加载旧 `download-manager.json` 时检测到 `token`/`root_map`/`allowed_roots`/`service_target_dir` 即丢弃并原子重写 0600，旧手工令牌不再可用。
  - 启动迁移标记历史作业：未提交的本地完成作业置 `needs_review` 并保留错误原因，进行中作业记录 `poll_error`；作业不删除、不伪造完成；`Legacy` 作业不自动重刮，重连后仍需人工核对。
  - `UpdateSettings` 只接受 `enabled/service_url/auto_scrape/preset_id/poll_interval_seconds/stability_seconds`，旧字段忽略；已连接时禁止修改服务地址。
  - 未连接时 `CreateJob`/刷新/重试/取消/刮削返回明确“请先连接光鸭”。
- `go/internal/dlmgr/linkeddir.go`（新）
  - `deriveLinkedDir` 解析 `JAVSP_FNOS_MEDIA_DIRS` + `JAVSP_FNOS_PATH_MAP`（与 fnos 同语义，最长前缀、去重、Windows 盘符兼容），多根/缺映射返回清晰错误。
  - `resolveApprovedLocal` 将光鸭批准的 `approved_dir` 映射回本地路径（同目录、子目录、或反向路径映射），无法映射则拒绝保存凭据。
- `go/internal/dlmgr/client.go`
  - 认证改为配对签发的 `credential`（`X-Integration-Token`），不再有手工 token 字段。
  - 配对：`POST /api/integration/pair/requests`（`client_name=JavSP`、`client_version`、`proposed_dir`），`GET /api/integration/pair/requests/{id}` + `X-Pair-Token`。
  - 断开优先 `POST /api/integration/clients/self/revoke`，兼容 `DELETE /api/integration/clients/self` 及旧 `DELETE/POST .../clients/{id}[/revoke]`。
  - 未连接健康检查仅探测地址可达性；连接后带凭据调用健康检查。
- `go/internal/dlmgr/pair.go`（新）
  - 内存临时 `pendingPair` 保存 `request_id` + `poll_token` + 过期时间 + 建议目录；轮询短周期状态机：`pending` / `approved` / `rejected` / `expired` / `consumed`。
  - 批准时一次性保存 `client_id/credential/approved_dir`，原子写 0600；拒绝/过期/取消清理 pending，不保存任何凭据。
  - 断开：调用自助吊销；成功或远端不可达均清理本地凭据与联动目录、保留历史作业；远端失败时提示管理员去光鸭页面确认撤销。
- `go/internal/dlmgr/routes.go`
  - 所有路由继续管理员鉴权，新增：
    - `POST /api/download-manager/pair`
    - `GET /api/download-manager/pair/status`
    - `DELETE /api/download-manager/pair`（等待确认时的取消按钮；原计划未列，属额外交互路由）
    - `DELETE /api/download-manager/connection`
    - `POST /api/download-manager/test`（健康检查/地址探测）
- `go/internal/dlmgr/scrape.go`
  - 路径校验改用唯一联动目录映射；保留 `..`、符号链接逃逸、`.guangyapan-incomplete`、`.javsp-txn-*`、文件存在/大小、`.aria2`、稳定窗、精确 `input_files`、`skip_scraped`、外部引用对账。
  - 自动刮削与恢复均要求已连接；取消/失败作业不会新提交扫描。

## 3. 与光鸭侧契约对齐（协调消息 63da16c / e083b44）

- `POST /api/integration/pair/requests` 请求/响应字段按约定；`poll_token` 仅存内存，不落盘、不进公开响应。
- 轮询：`pending` 200；批准后第一次 200 返回 `client_id`/`credential`/`approved_dir`/`target_dir`（兼容 `service_dir`/`linked_dir`/`dir` 别名）；后续 `410 consumed`；拒绝 `403`；过期 `410`；错误 token `403`。JavSP 同时兼容旧式 200 `status` 响应。
- `GET /api/integration/health` 现在也要求凭据；JavSP 首次连接直接发起配对并按错误显示，不依赖无凭据 health。`POST /test` 未连接时把 401/403 视为地址可达（提示尚未连接），连接后走带凭据健康检查。
- 作业 `target_dir` 使用已批准联动目录（等于 `approved_dir`，光鸭强制 `<approved_dir>/<job_id>/`）。
- 断开优先调用 `POST /api/integration/clients/self/revoke`；端点不可用/网络失败仍本地清理并提示管理员去光鸭设置页确认撤销。
- 差异：新增 `DELETE /api/download-manager/pair` 供 UI 取消等待确认；计划其余路由/字段保持约定。

## 4. 前端改动

- `frontend/src/features/downloads/pairing.ts`（新）：只读联动目录/设置/配对状态类型，倒计时、提交门禁、状态文案辅助函数。
- `frontend/src/features/downloads/MagnetManager.tsx`
  - 设置面板改为：光鸭服务地址（已连接时只读）、连接光鸭/断开连接/取消等待按钮、等待管理员确认与剩余倒计时、只读联动目录（JavSP 本地路径 + 光鸭宿主机路径）、自动精确刮削开关、折叠“高级设置”（预设/轮询/稳定窗）。
  - 删除联动令牌、服务端下载根目录、JavSP 本地根目录、服务端目标目录输入框；删除启用开关与测试已保存连接按钮。
  - `GET /api/download-manager/pair/status` 在 pending 时 2 秒轮询；同意后自动切换已连接并刷新设置，无需刷新页面；处理拒绝/过期/取消/错误地址/断开；重启后读取已保存连接。
  - 未连接时磁链提交区显示“请先连接光鸭”并禁用提交；已连接后保留原作业列表、刷新、重试/取消、核对恢复刮削、精确刮削流程。
- 无令牌/凭据字段；前后端测试断言不发送/不回显 `token`、`root_map`、`allowed_roots`、`service_target_dir`、`credential`。

## 5. 测试与结果

运行环境：Windows 本机，Go 1.22.12（`C:/Users/CRUZ/go-toolchain/go/bin/go.exe`，`GOFLAGS=-mod=mod`），Node v24.16.0。

| 测试 | 命令 | 结果 |
| --- | --- | --- |
| Go dlmgr 全量（配对状态机/迁移/目录推导/门禁/对账/重试/取消/自动刮削/无泄露） | `go test ./internal/dlmgr -count=1` | `ok javsp-go/internal/dlmgr` |
| Go vet dlmgr | `go vet ./internal/dlmgr` | 无输出 |
| Go wire | `go test ./internal/wire -count=1` | `ok javsp-go/internal/wire` |
| Go taskscan | `go test ./internal/taskscan -count=1` | `ok javsp-go/internal/taskscan` |
| Go httpsrv | `go test ./internal/httpsrv -count=1` | 仅 `TestDirOfAndDirSignatureBasics` 失败；该测试在本机 Windows 上即使基线 `d5dcb6d4` 归档也随机失败，与本改动无关，其余通过 |
| 伪光鸭隔离 E2E（单文件） | `GO_BIN=<go> python tests/e2e_dlmgr_guangyapan.py --files 1` | `E2E OK ... pairing=approved+revoked` |
| 伪光鸭隔离 E2E（双文件） | `GO_BIN=<go> python tests/e2e_dlmgr_guangyapan.py --files 2` | `E2E OK ... pairing=approved+revoked` |
| 前端类型检查 | `npm --prefix frontend run typecheck` | 通过 |
| 前端单元测试 | `npm --prefix frontend test` | `225 pass / 0 fail`（含新增 `magnet-pairing.test.ts`） |
| 前端构建 | `npm --prefix frontend run build` | 构建成功（产物位于被 gitignore 的 `javsp_web/web/assets/next/`） |
| 浏览器桌面+移动端 | `node tests/next_magnet_downloads_browser.cjs` | desktop/mobile 均通过：等待确认/倒计时/取消/拒绝/过期/同意后自动已连接/断开/无令牌字段/作业与刮削回归 |

## 6. 改动文件

- `go/internal/dlmgr/types.go`
- `go/internal/dlmgr/service.go`
- `go/internal/dlmgr/client.go`
- `go/internal/dlmgr/pair.go`（新）
- `go/internal/dlmgr/linkeddir.go`（新）
- `go/internal/dlmgr/routes.go`
- `go/internal/dlmgr/scrape.go`
- `go/internal/dlmgr/dlmgr_test.go`
- `go/internal/dlmgr/reconcile_test.go`
- `go/internal/dlmgr/e2e_test.go`
- `frontend/src/features/downloads/MagnetManager.tsx`
- `frontend/src/features/downloads/pairing.ts`（新）
- `frontend/tests/magnet-pairing.test.ts`（新）
- `tests/e2e_dlmgr_guangyapan.py`
- `tests/next_magnet_downloads_browser.cjs`
- `docs/reports/241-javsp-link-pairing.md`（本报告）

## 7. 未验证项与边界

- 未与真实光鸭候选分支（`cruz0407/guangya-link-pairing @ 63da16c / e083b44`）做真实进程联调；E2E/单元测试使用按最新契约实现的伪光鸭服务。
- 未在真实 NAS/生产容器环境验证 `/video` ↔ `/vol1/1000/飞牛影视/11` 的实际挂载与文件落盘、飞牛媒体库扫描影响；仅验证推导逻辑与伪服务流程。
- 生产 `download-manager.json` 的 0600 权限断言在 Linux/Unix 上生效；本机 Windows 跳过权限位断言（仍验证文件内容不含旧令牌/凭据不回显）。
- 未运行真实云端/磁链/光鸭管理员页面；未部署、未 push、未合并、未触碰生产 NAS/真实库/凭据。
- `frontend/node_modules` 与 `javsp_web/web/assets/next/` 未入库（已被 gitignore）；CI 运行浏览器测试前需先 `npm --prefix frontend install && npm --prefix frontend run build`。
