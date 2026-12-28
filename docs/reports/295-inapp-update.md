# 295 · JavSP 项目内一键更新：先演练，生产默认关闭

**决策：项目自带独立更新页，宿主执行器负责换镜像。** 本次交付离线交互演练，并按业主追加要求移除旧升级链路。新更新功能不接生产，不安装代理，不新增 Web 权限或生产路由。单实例重建有停机窗口；不能承诺失败都不停服。目标是准备失败不动旧服务、放写前可恢复、放写后不丢新增写入。

## 依据与取舍

已 fetch 核对 `HEAD`、`origin/main` 与 `FETCH_HEAD` 均为 `2e8544bc`（开发前）。本树有 [287](287-upgrade-implementation.md)、[288](288-release-gate.md)、[290](290-upgrade-doctor.md)，未找到 286 报告，不据此推断现场。未接触 NAS。

- 基线中 `go/internal/taskscan/app_update.go` 的代码包来自其他上游，依赖 supervisor；`Dockerfile.go` 编译 Go 二进制，由 `docker-entrypoint-go.sh` 启动。覆盖源码不能换 Go、系统库或镜像，也会使版本身份失真。
- 不给 Web 容器 Docker socket、宿主写权限或任意命令接口。即使限制页面为登录用户，应用被攻破仍可能取得宿主控制权，且替换自身会中断执行与进度查询。
- 选用独立管理入口和单项目宿主服务，复用 [升级工具链](../upgrade-rollback.md)。一次安装需要管理员授权，日常不再传 Compose、手填摘要或登录 NAS；做不到可信发布和站点自动化时，保持关闭，沿用人工流程。

## 正式版交互与权限设计（未开通）

1. 设置 → 系统更新，打开管理网独立 HTTPS 站点（独立于被停服务和业务入口冻结规则）。重新验证站点管理员身份，不能沿用普通 JavSP 会话。显示当前版本、唯一批准候选、预估停机和备份范围。未配代理/无可信候选/有未决事务时禁用更新并给出原因。
2. 点击「备份并更新到所示版本」。仅接受同源、带 CSRF 防护的 POST，绑定管理员、站点、已展示候选摘要和一次性请求号；旧页面遇候选变化须刷新。管理服务通过受 ACL 限制的本机 IPC 调用固定动作，拒绝任意 URL、镜像、路径、命令、参数或钩子。宿主执行器持 Docker 权限，限本机单项目；代码、密钥、站点清单和状态均在应用不可写、非挂载的受限位置。
3. 宿主持跨阶段互斥锁，先持久化任务再回任务号；重复请求返回原任务，冲突拒绝。页面轮询仅管理员可见的脱敏阶段、版本和处置建议，断线不重提，重连查未决任务。应用停止不影响此页。进程中断后以受保护的事务记录、实际容器、目录和冻结证据对账，不能靠浏览器进度推断或重跑 apply。

## 执行契约

| 阶段 | 放行依据与失败处理 |
| --- | --- |
| prepare | 宿主固定源、带外固定公钥强制验签，校验平台、版本递增、防重放、revision 和镜像 ID；仅用已验证本地镜像，可走已验证离线包。无可信签名渠道时不能无人值守；同站哈希不算授权。失败不切换。 |
| doctor | 用批准站点和候选运行 `doctor --json`，逐项要求必需检查通过；退出 0 仍可能 warn/unknown，不清楚就阻断。核对旧镜像可恢复、空间、原项目文件顺序、环境、端口、网络、组、挂载、设备及硬解策略，禁止套新装模板。 |
| apply | 真实 freeze 钩子先封入口、停计划、排空所有写入者；停旧实例，同点快照媒体、外部库和图目录并验证可恢复；校验完整 data 含 WAL、SQLite、权限与哈希，保留原目录。沿用原 Compose，只替换镜像，测试期另加维护环境，禁拉禁构建。候选健康连续三次，核验登录、库、任务、预设及冷启动首帧硬解策略、后端与设备，不重写设置。 |
| ready → promote | 再查漂移与健康。`scripts/fnos_cutover.py` **启动可写服务前**记 `released`，之后即使启动超时也不得自动回滚。`live` 还须核实新 ID、健康、原配置、持续使用的最后一份 override 和外部恢复结果，才显示成功。用户重开 JavSP 核对版本、任务和硬解。 |
| 故障 | freeze 部分失败或日志不明：保持隔离，人工核实。放写前依据日志和现场状态处理，优先识别工具已自动恢复的 `restored`，不重复切换；旧实例验收和外部恢复确认后才报告已恢复。恢复失败、`released` 后异常或无法确认边界：冻结、保留两侧数据和增量，管理员按升级指南对账，不显示成功或提供强制覆盖。 |

## 本次范围及验收设计

项目内独立静态页，双击本地文件即可运行。JS 纯模拟阶段和故障，不调用 Docker、站点、网络或真实钩子，不持有凭据，不模拟授权通过；刷新丢失演练状态。自动测试覆盖成功、预检阻断、放写前恢复、恢复失败、放写后禁止覆盖和重复触发。演练只证明交互与状态决策，不证明数据可恢复。

## 如何演练与验证

保留 [index.html](../../examples/inapp-update/index.html) 和同目录 [rehearsal.js](../../examples/inapp-update/rehearsal.js)，用浏览器打开本地 HTML（无需服务端），选择场景后点「一键演练更新」。默认从 A 到 B，查看阶段记录与顶部结果；再选「候选冷启动硬解失败」观察恢复 A，「放写后启动超时」观察禁止覆盖提示。共 11 个场景。重复点击保护仅限同一页面，状态机用合成事件演示，不读取宿主日志，不执行真实检查。

- Node 24：`node --test tests/inapp_update.test.cjs`，11 通过，0 跳过。覆盖 11 个场景、未知输入、重复触发、日志白名单和放写边界。
- Python 3.12：`python -m pytest -q tests/test_fnos_upgrade.py tests/test_fnos_doctor.py tests/test_fnos_cutover.py`，32 通过。仅现有工具单测，不代表原型调用了它们。
- Orca 内置浏览器实际通过本地文件运行正常更新和放写后启动超时，分别显示版本 B 开放与禁止自动回滚。未增加任何生产 API、鉴权服务或代理。

## 旧更新链路退役（已实施，非模拟）

| 层面 | 删除与保留 |
| --- | --- |
| Go | 删除 `go/internal/taskscan/{app_update,updater,git_object_id}.go` 和旧测试、专用 golden、网络和重启依赖；清理 `wire`、`httpsrv`、`tasks` 中的接线、60 秒检查、旧状态布局与路由表。`GET /api/update`、`POST /api/update/check`、`POST /api/update/apply`、`PUT /api/update/settings` 均不再注册，冻结清单 239 → 235。保留版本展示、任务调度、CookieCloud、来源健康、飞牛同步等。 |
| Python | 删除 `javsp_web/{app_update,updater,app_supervisor}.py`、更新检查与通道切换、下载覆盖、设置持久化、后台启动和同组 API。旧 Python `Dockerfile` 无浏览器目标及 `docker-entrypoint.sh` 直接运行 `javsp_web.server`，不再选择数据目录中的覆盖版本；独立桌面守护与 TLS 监听保留。Go 镜像入口未改。 |
| 内置 JavSP 与前端 | `vendor/JavSP` 的 CLI 也有自己的上游查询和下载、解压替换、重启逻辑，已连同调用、配置默认值、迁移模板、旧校验和字段文案删除。前端此前已退役经典更新页，本次删除剩余两个预设开关。`other.check_update` 和 `other.auto_update` 仅在前端兼容名单识别，避免老预设报未知字段；旧键可原样随配置保留，但 CLI 模型忽略，无下载或检查消费者。保留 `other.interactive`。 |
| 测试及文档 | 删除旧专用测试 `tests/test_app_update.py`、`tests/test_updater.py`、`go/internal/taskscan/updater_test.go` 及混合套件内旧行为断言；清理浏览器夹具、预览、演练脚本的停更调用。新增路由缺席、旧导入、目录布局、预设兼容与入口断言。更新 README、维护教程与升级指南；历史验收记录按当时版本保留，相关 Go 报告加退役说明。 |

**不迁移、不清空现场数据。** 不主动删除旧设置文件、下载目录或备份。曾运行覆盖版本的旧 Python 站点须先核对运行代码与基础镜像差异，验证候选包含所需变更，并排查外部自定义启动命令是否依赖旧 supervisor。未改 `scripts/fnos-upgrade`、发布/预检/切换/探测模块，也没有为演练接入 Web 容器权限。

### 清理后验证

- 删除前新增 Go、Python 路由断言均能检出旧注册，删除后通过。检索运行源码和启动脚本中的旧模块、定时任务、路由、设置与 CLI 字段，仅剩上述前端兼容名单。`tests/test_retired_update_imports.py` 用 AST 查可选 Python 入口及测试夹具的遗留导入与旧存储调用。
- Go 1.22.12（`go/`）：`GOPROXY=off go test -count=1 ./...` 26 包通过，4 包无测试；`GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...` 成功。首次全测 `discovery.TestSubscriptionsCRUDAndRefresh` 一次失败，未改该包，单测连续 3 次、全量无缓存和再次全量均通过；偶发原因未确认。
- 前端离线安装依赖（`npm ci --offline --ignore-scripts --no-audit --no-fund`），`npm test` 281 通过，`tsc --noEmit` 通过；演练测试另计 11 通过。
- Python 3.12：`python -m pytest -q -rs tests/test_{retired_update_imports,task_store,docker_image_contract,idle_desktop,entry_tls,fnos_upgrade,fnos_doctor,fnos_cutover,core_pipeline,config_access,config_merge,config_validation_messages}.py`（Bash）167 通过，131 子测试通过，含前述 32 项。Windows 缺少 AF_UNIX，原有 4 项桌面套接字用例自动跳过，需 Linux 补验。未跑全部 Python 套件。静态诊断仍有既有类型、导入顺序和工作区解析告警，未作无关重构，不宣称全库静态检查通过。

## 上线前必须完成

管理员批准宿主服务、独立身份与受限 IPC、管理网络和维护窗口；发布方落实受保护版本、签名、公钥轮换及可信候选发现；站点方提供实际 freeze/snapshot/verify、恢复外部入口与写入者、持久化 live/old override 的机制（现有工具不自动解冻）。在隔离 Linux Docker/Compose v2 单实例与副本上验证站点兼容、ACL、磁盘预算、硬解、快照还原、并发、断电重启与下一次升级，再经 fnOS 验收。未满足时不连接生产。当前本机无 Docker CLI，未做以上验证。
