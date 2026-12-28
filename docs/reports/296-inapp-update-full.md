# 296 · 独立一键更新实现与验收记录

> 注（302 起）：飞牛个人自用默认改为[一键升级（直接 Docker socket）](../oneclick-update.md)（只需给 JavSP Compose 加一行 `/var/run/docker.sock:/var/run/docker.sock`）；301 Watchtower 方案仍保留但非默认；本报告的实现与助手保留但非默认，且不要与一键升级同时操作同一 JavSP 容器。

**交付状态：已实现本地可安装组件，默认关闭；不等于已通过宿主或生产验收。** 开发前 fetch 核对独立 worktree 的 HEAD 与 origin/main 均为 `6335e2e0`，按[295 设计](295-inapp-update.md)实施。[安装、启用、投递、停用和恢复手册](../inapp-update.md)。未 push、未部署、未安装代理、未接触生产 NAS、容器、卷、数据库、凭据或站点网络配置。

## 代码与边界

- `15517e64`：`scripts/update_host.py`、账本和宿主测试。`84afcb43`：`scripts/update_api.py`、`scripts/console/`、独立鉴权与设置说明。`e6ed3dc3`：中断对账、签名项目契约与站点输入检查。`2b3c1393`：`deploy/inapp-update/`、README、升级指南、安装手册、严格 JSON 与页面/签名流程测试。原 `scripts/fnos-upgrade`、`fnos_cutover.py`、`fnos_doctor.py` 和业务容器权限不变，离线演练仍独立。
- 管理域 HTTPS → 专用代理 → ACL Unix socket → 一个 systemd 激活的宿主管理进程。仅代理有 socket 访问权；管理 HTTP 解析器和任务线程共享高权限进程，不是权限沙箱，必须在受限管理网、独立受信代理后运行。执行器不会随业务容器重建。业务设置只给管理员说明，不持有地址配置或管理凭据，使用带外 HTTPS 书签，避免从不可信业务页面接收登录目标。
- 单站、单独管理员：终端录入独立 256 位随机密钥，仅保存盐和 scrypt 校验值。每分钟最多五次失败，最多八个内存会话，30 分钟绝对过期。Host 精确匹配，POST 同源 Origin、JSON 对象与严格字段集；会话 Cookie 为 `__Host-`、Secure、HttpOnly、Strict，写操作还需 X-CSRF。拒绝额外字段、重复 JSON 键和任意动作。页面无第三方资源，no-store、CSP、无请求日志，异常和命令输出不回显。

| 接口 | 行为 |
| --- | --- |
| GET `/`、`/app.js`、`/app.css` | 固定静态资源；未认证不能读状态 |
| POST `/login` | 仅 `secret`，建立独立会话 |
| GET `/status` | 受保护的基线版本、配置摘要、健康、候选、停机估计、最近任务和阶段时间；可更新时才返回 5 分钟确认号，另返回会话 CSRF |
| POST `/update` | 仅 `ticket`；服务端绑定该会话、固定站点和完整候选，重新核对，账本持久化后 202 返回任务 id；已接受的请求号摘要永久映射原任务，不重复切换 |
| POST `/logout` | 空对象，销毁会话 |

400 输入错误，401 未认证，403 来源或 CSRF 错，404 未开放动作，409 确认失效或冲突，429 登录限速，503 服务不可用。断线只重新 GET；浏览器不持久保存密钥、确认号或授权信息。动作接口不接收 URL、镜像、路径、命令、挂载、钩子、版本或通用参数。

## 状态与故障边界

- 服务全程持独占状态目录锁，确认与记录由互斥锁串行化，执行器跨阶段持与原工具相同的项目目录锁。独立账本原子替换并同步文件和父目录，每个任务用随机新目录；未知目录、非终态、孤立记录或异常现场不自动继续。浏览器只读脱敏摘要；主机保留受保护输入、备份及 cutover journal。
- 固定 root 管理的单份离线候选；带外项目公钥强制验签，核对项目、平台、稳定三段递增版本、revision、摘要和回退契约。签名清单哈希绑定至 `prepare --file` 和 `doctor --json`，不提供在线 URL 或自动下载；包大小、哈希、标签、ID、空间及维护能力由原工具校验。全部必需检查必须存在且均为 ok，警告、未知和漂移均拒绝。`blocked` 表示未进入切换。
- `apply → promote → verify_live/verify_restored` 复用 Transaction，不自建换容器逻辑。原 Compose 只叠加镜像和维护期环境。freeze/snapshot/verify 覆盖外部写入、同点快照和冷启动验收。`released` 在启动可写实例之前记录，此后禁止自动覆盖。只识别原工具已完成的恢复，从不再调一次 rollback。核实磁盘 journal、配置、健康、身份、端口、挂载和设备，再要求独立 `finish-live/finish-old` 核验业务、持久 override 与恢复外部服务。仅通过才报告 `live/restored` 并登记下一次使用的 override。
- 不确定、恢复失败或进程中断转 `manual`，保持隔离并人工查证；网页无强制放写或清锁。仅本地 root 可在确认 `live/restored` 后运行 `reconcile`，核对原任务、配置、镜像及现场并重做验收。缺失 journal、边界不清或未闭合时拒绝；放写前人工 rollback 和放写后保留增量按[原指南](../upgrade-rollback.md)处理。

## 本地验证（Windows，合成数据及回环）

- Python 3.12.10：`python -m pytest -q -rs tests/test_{update_host,update_api,retired_update_imports,task_store,docker_image_contract,idle_desktop,entry_tls,fnos_upgrade,fnos_doctor,fnos_cutover,core_pipeline,config_access,config_merge,config_validation_messages}.py`（Bash）190 通过，131 子测试通过，4 个既有桌面 AF_UNIX 用例因 Windows 缺能力跳过。新增 23 项包括临时 OpenSSL 实际签名与篡改/缺签、版本回退、doctor 不完整/漂移/空间、会话/CSRF/请求白名单、互斥与重放、重启、钩子失败、恢复与放写边界、固定工具参数和 mock 成功链。未运行全部 Python 套件。
- Node 24.16：`node --test tests/{inapp_update,update_console}.test.cjs` 14 通过（含原 11 项离线演练），新测试覆盖断线不重提、重复点击、故障信息和 VM 模拟 DOM 交互。前端离线安装依赖，`npm --prefix frontend test` 281 通过，`frontend/` 下 `tsc --noEmit` 通过。新增设置浏览器断言仅做语法检查，未运行浏览器套件。
- Go 1.26.12：`go/` 下 `GOPROXY=off go test -count=1 ./...` 26 包通过，4 包无测试。Python 编译、Node 语法、安装脚本 `sh -n`、示例 JSON 解析和 git 空白检查通过。9 个改动代码路径主动 LSP 错误扫描无诊断，其中 4 个辅助 opengrep 未确认，不能视为完整安全审计；升级指南有既有 Markdown 列表样式提示。

## 仍须授权与验证

未启动真实 Docker、切换、Linux flock、AF_UNIX/systemd 激活、nginx、TLS、真实发布签名或站点钩子。没有通用快照/冻结脚本、自动签名基础设施或线上候选发现器；这些必须由发布方和站点管理员独立授权配置，不能用固定成功回执代替。基线版本由管理员带外核准，运行时按镜像 ID 对账。只支持固定本地投递、单项目、单实例；不能发现其他任意位置的外部事务。上线前须在隔离 Linux/Compose 副本及 fnOS 验证权限、管理网络、真实密钥轮换、容量、硬解、写入排空、还原、异常断电、外部服务恢复、下一次升级和 override 持久化。未经审核与窗口授权保持关闭。
