# 265 · 下载管理体验修复：连接设置折叠、同名文件夹、进度及时同步、清除记录

- 基线：`origin/main @ 8ceda28d`，工作区分支 `cruz0407/download-ux`；仅修改 JavSP（前端 / Go `internal/dlmgr` / 测试 / 文档）。
- 边界：未修改光鸭仓库、其他工作区、真实 NAS、生产库或凭据；未 push、未合并、未部署。

## 1. 连接设置自动收起

- `frontend/src/features/downloads/MagnetManager.tsx` `SettingsPanel`：
  - 连接状态作为默认折叠键：`connected` 时默认收起，只显示紧凑摘要（连接状态、服务地址、客户端、联动本地/宿主机目录）与「展开设置」按钮；`disconnected` / `pending` / `rejected` / `expired` / 错误状态默认展开。
  - 用户手动展开/收起以当前连接状态为键保持；连接状态变化后回到该状态的默认值（断开/拒绝/过期恢复展开，连接获批自动收起）。
  - `pending` 倒计时、拒绝/过期提示、保存/断开/错误提示均放在折叠区域之外，折叠时不会被隐藏。
  - 展开后仍包含原有全部能力：服务地址（连接后只读）、断开连接、只读联动目录、自动刮削、高级设置与保存设置；桌面/移动端使用同一套 `facts` / `migration-stack` 布局。
- 浏览器回归已覆盖：连接获批后自动收起、摘要展示、手动收起/展开、断开后自动展开、高级设置与保存仍可用。

## 2. 同名文件夹名称

### JavSP 实现

- 前端 `frontend/src/features/downloads/resolve.ts`：
  - 新增 `stripLastExtension`：去掉最后一个扩展名（`LAFBD-41.H265.mp4 → LAFBD-41.H265`；无扩展名/前导点/结尾点保留全名；保留 Unicode/空格）。
  - 新增 `validateWrapFolderName`（与后端 L-6 规则一致：拒绝 `/`、`\`、控制字符、`.`/`..`/`..` 子串、空、超过 200 字符；trim 后返回）。
  - 新增 `wrapFolderCandidate`：恰选 1 个文件时取该文件名去最后扩展名；无子文件资源回退任务标题；多选返回空。
  - `buildCreatePayload`：勾选同名文件夹时显式发送 `wrap_folder_name`（任务显示名 `name` 仍独立保留）；多选仍自动关闭 `wrap_folder` 且不发送 `wrap_folder_name`。
  - 解析弹窗勾选同名文件夹时预览「将创建同名文件夹：<名称>（取所选文件名去掉最后扩展名 / 无子文件时使用任务名称）」；非法名称前端实时提示并禁用提交。
- 后端 `go/internal/dlmgr/service.go`：
  - `CreateRequest` 新增可选 `wrap_folder_name`（`json:"wrap_folder_name"`）。
  - `wrap_folder=true` 时优先使用显式 `wrap_folder_name` 并通过统一的 `validateWrapFolderName` 校验；空值/缺省回退到任务显示名，兼容旧客户端；非法名称在调用光鸭前返回 400（含「同名文件夹」提示）。
  - 幂等键继续把校验后的文件夹名纳入 `idempotencyKey`：同文件夹名复用、不同文件夹名/普通提交互不误判；不勾选时旧幂等键算法逐字节不变。
  - 多选 + 同名文件夹仍拒绝（400，不调用远端）。

### 光鸭侧契约核对（只读，未修改光鸭）

只读核对本地光鸭工作区 `guangyapan-fnos-migration/bramble`（HEAD `2bb3146`，v1.3.2）的 `guangyapan/integration.py`：

- `POST /api/integration/jobs` 的 `create_job()` 目前读取 `magnet`、`selection`、`target_dir`、`name`、`cloud_parent_id`、`auto_download`、`idempotency_key`；**未读取 `wrap_folder_name`**。
- 本地落地目录固定为 `landing_dir = self._safe_join(target_dir, job_id)`，`job_id = "gy-" + uuid.uuid4().hex[:16]`（即 `<target_dir>/<job_id>`）。
- 本地完成硬校验要求文件 `realpath` 仍在作业 `landing_dir` 内；`web_server.py` 中的 `wrapFolderName` 只用于光鸭云添加（云端文件夹），与联动作业本地 landing 目录无关。

**因此：JavSP 已正确发送同名文件夹名，但要让实际落盘目录也变成同名文件夹，必须由光鸭侧配合修改，不能假装已解决。** 期望的光鸭侧契约：

1. 联动 `create_job()` 接受可选 `wrap_folder_name` 字符串，按同一安全规则校验（拒绝路径分隔符、控制字符、`.`/`..`、空、过长；`422/400` 明确错误），并保留现有 `name` 仅作显示名。
2. 当 `wrap_folder_name` 非空且为单文件/无子文件作业时，将 `landing_dir` 设为 `<target_dir>/<wrap_folder_name>`（仍须通过 `_safe_join` / realpath 白名单校验，禁止指向 `.guangyapan-incomplete` 或逃逸 `target_dir`）；`job_id` 仍作为内部主键、幂等键与隔离目录后缀。
3. 需要明确文件夹已存在时的契约：建议不覆盖既有文件（唯一化后缀或明确冲突错误），失败/取消隔离目录继续使用 `job_id` 命名；并在响应 `public_job.landing_dir` 和完成文件绝对路径 `path` 中返回真实落地位置，JavSP 会按该清单映射本地路径。
4. 重启对账继续以持久化的 `landing_dir` 为准；若历史作业已是 `gy-...` 目录则保持可读。

在光鸭完成上述修改前，JavSP 侧不会做危险的本地重命名绕过；实际本地目录仍为 `<target_dir>/<job_id>`。JavSP 已把正确的 `wrap_folder_name` 发到请求体并纳入幂等键，光鸭升级后无需再改 JavSP 请求格式。

### 测试

- Go `go/internal/dlmgr/wrap_folder_test.go`：显式 `wrap_folder_name` 与显示名分离、非法显式名拒绝且不调用远端、空值回退旧客户端、同/不同文件夹名与普通提交的幂等去重差异；保留既有 Unicode/多选拒绝测试。
- 前端 `frontend/tests/magnet-resolve.test.ts`：去扩展名（多扩展名/无扩展名/中文空格/隐藏文件）、单文件文件夹名与显示名分离、无子文件回退标题、多选不发送、`validateWrapFolderName` 合法/非法（分隔符、点段、控制字符、空、超长）。
- 浏览器 `tests/next_magnet_downloads_browser.cjs`：解析弹窗预览文件夹名 `ABC-123-A`，请求体断言 `wrap_folder_name: 'ABC-123-A'` 且 `name` 保持显示名。

## 3. 下载进度及时同步

- 后端：
  - 新增 `GET /api/download-manager/jobs?refresh=active`：仅对本地非终态（非 `local_done`/`failed`/`cancelled`）作业调用光鸭 `getJob` 并更新阶段/进度/文件清单；终态作业不产生远端请求；未连接/关闭时不做远端调用；单个作业轮询失败只记录 `PollError` 且仍返回本地列表；与后台 poller 通过 `pollMu` 串行，更新后按既有 `maybeAutoScrape` 语义触发自动刮削。
  - 普通 `GET /api/download-manager/jobs` 仍只读本地，不访问光鸭；后台 poller 的 `poll_interval_seconds` 语义保持不变。
- 前端：
  - 新增 `frontend/src/features/downloads/jobs.ts` 纯函数：终态识别、活动计数、`?refresh=active` 选择、2s 活动轮询/8s 空闲轮询与连续错误退避（×2/×4/×8 上限）。
  - `MagnetManager` 作业查询：仅当列表存在活动作业时按约 2s 使用 `refresh=active` 拉取；无活动作业时使用普通本地列表（8s）；完成后自动停止高频刷新；页面隐藏由 `refetchIntervalInBackground: false` 暂停，恢复可见/窗口聚焦立即刷新一次；连续请求错误按失败次数退避；保留手动「刷新阶段」按钮。
- 浏览器验证：提交后不点击刷新，界面自动出现 50% 与「文件清单（1）」；手动刷新到 `local_done` 后 3 秒内 `refresh=active` 调用数不再增长。
- 单元测试：`frontend/tests/jobs.test.ts` 覆盖终态/活动分类、路径参数、活动/空闲间隔与错误退避。
- Go 测试：`go/internal/dlmgr/clear_test.go` 覆盖 `refresh=active` 只访问活动作业、终态后无远端调用、普通 list 不访问远端、轮询失败记录 `PollError`、路由参数生效。

## 4. 清除任务记录

- 后端（管理员会话鉴权，沿用 `s.admin`）：
  - `DELETE /api/download-manager/jobs/{id}`：单条清除；不存在返回 404；非终态或受保护返回 409 明确中文原因。
  - `POST /api/download-manager/jobs/clear`：请求体 `{ "ids"?: string[] }`；省略/空数组时清除全部可清除的已结束记录，显式 `ids` 时逐条处理并在 `skipped[]` 返回不存在/受保护/活动原因（部分跳过不报错）。返回 `{cleared, skipped, jobs}`。
  - 只允许终态 `local_done` / `failed` / `cancelled`；若 `scrape.status` 为 `submitting`（刮削提交未确认）或 `needs_review`（刮削待核对）一律保护并拒绝/跳过，避免静默丢失恢复/历史证据；`legacy` 标记记录按同样规则处理（终态且非受保护可清除，受保护仍保留），字段序列化不变。
  - 仅从内存 `jobs` map 移除并原子写回 `data/download-manager-jobs.json`（`AtomicWriteFile`，0600）；写失败回滚内存并返回 500；并发由 `mu` 串行，重复删除幂等；不删除媒体文件、不调用光鸭 cancel/retry/revoke、不删除 `tasks.db` 中的刮削任务/历史记录。
- 前端：
  - 作业列表标题栏显示「清除已结束记录（N）」按钮（仅存在可清除记录时）；每条可清除的终态作业显示「清除记录」；活动作业与刮削待核对/待确认记录不显示清除，并提示受保护数量。
  - 清除前弹出 `Confirm` 确认框，列出条数/单条名称并明确说明「只从 JavSP 本地任务列表移除，不删除文件、不取消光鸭远端作业、不影响已提交的刮削任务/日志/历史证据」；取消不发请求；确认按钮/操作期间禁用；成功后刷新列表并反馈清除/跳过数量与原因（`role="status"`）。
- 测试：
  - Go `clear_test.go`：活动/受保护（`needs_review`/`submitting`）拒绝、单条/批量/显式 ids 跳过、legacy 处理、重复幂等、并发清除仅一次成功、持久化与重启后状态、0600 权限（非 Windows）、媒体文件/`tasks.db`/远端作业未受影响、未触发 cancel/revoke。
  - 路由鉴权测试补充了新路由（`dlmgr_test.go`、`reconcile_test.go`）。
  - 浏览器：活动期间无清除入口；终态单条/批量确认、取消不请求、确认后仅移除本地 fixture 记录、未触发 remote cancel。

## 5. 验证结果

- Go：`go test ./internal/dlmgr ./internal/wire -count=1` 通过：
  - `ok javsp-go/internal/dlmgr`
  - `ok javsp-go/internal/wire`
- 前端：`npm run typecheck` 通过；`npm test` 通过（268 tests, 0 fail）；`npm run build` 通过（生成 `javsp_web/web/assets/next/` 构建产物，未纳入版本库）。
- 浏览器：`node tests/next_magnet_downloads_browser.cjs` desktop 与 mobile 均通过（覆盖配对握手/等待/取消/拒绝/过期/自动连接/断开、设置折叠、同名文件夹预览与请求体、进度自动同步与终态停止、清除确认与仅清本地记录）。

## 6. 未验证项 / 待光鸭配合

1. **光鸭本地 landing 目录同名化**：如上所述，当前光鸭联动接口忽略 `wrap_folder_name` 且固定 `landing_dir=<target_dir>/<job_id>`；需要光鸭侧按第 2 节契约修改后，真实本地目录才会变为同名文件夹。本工作区只在 JavSP 侧完成请求字段、校验、幂等与 UI 预览，未做本地重命名绕过。
2. 真实光鸭服务/真实云账号/真实 NAS 上的端到端落盘、同名文件夹已存在时的冲突策略、跨盘 rename、FUSE mtime 精度，均需隔离联调或授权环境复核。
3. 前端浏览器测试使用本地 mock 服务，未连接真实 NAS/凭据；移动端仅通过 Playwright 390×844 视口验证，未覆盖真实移动浏览器软键盘/滚动细节。
4. `refresh=active` 在页面隐藏时由 react-query 暂停、聚焦立即刷新，该行为由库语义与浏览器测试覆盖，未做真实移动端后台切换验证。
