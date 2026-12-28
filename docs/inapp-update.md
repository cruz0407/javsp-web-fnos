# JavSP 独立系统更新（可选宿主组件）

**未安装、未验收时保持关闭。** 本页是经授权后在隔离副本演练、再另行申请上线的操作手册，不是要求现在执行。默认镜像、Compose 和业务服务都不启动管理端；不向业务容器挂载 Docker socket、管理密钥、管理 IPC、宿主目录或备份。仅有业务管理员账号不能升级。单实例有停机窗口；无可信签名渠道、可靠冻结或外部恢复机制时沿用[人工流程](upgrade-rollback.md)。

## 架构与授权清单

- 系统设置 → 系统更新只说明如何进入。管理员另发独立 HTTPS 书签，而不是信任可能被替换的业务页传递链接或接收管理凭据。管理域、证书、代理和冻结规则均与业务站点隔离。管理页直接由宿主管理进程提供，业务停机时仍可登录和查询。
- 专用管理网 HTTPS 反代 → 仅本机 Unix socket（systemd 激活）→ 单站 Python 管理进程及其非守护任务线程。进程持宿主 Docker、目录改名、完整备份和钩子权限，**等同 root**，不是任意用户可访问的代理；HTTP 解析和执行器在同一信任域。只允许受信管理员网络，宜加 VPN、mTLS 和代理层限速；不能直出公网或走业务容器反代。示例只绑定回环，不是可直接公网部署的配置。
- 先核准唯一 Linux amd64 主机、本地 Unix Docker、Compose v2、GNU cp/sync、OpenSSL、Python ≥3.11（scrypt、SQLite）、systemd 和原站点唯一管理权。原项目必须满足[受控切换限制](upgrade-rollback.md#受控切换试用先在隔离主机演练)，包含健康检查、可核实旧镜像 revision、固定发布端口、普通目录 bind、受支持的启动方式。禁止并行手工 Compose、自动重建、镜像清理、外部未决事务和其他站点控制器。先查历史 journal、容器、数据目录、冻结和恢复证据；本工具无法发现散落在其他路径的人工事务。
- 管理代码、所有配置及上级目录、密钥、站点钩子、Compose 文件与隐式 `.env`、状态、项目目录与 data 父目录由宿主管理员控制，不能被容器、反代用户、其他账号或不可信投递者改写，拒绝软链、硬链、挂载重叠及不可信 ACL。配置和状态目录 0700，文件 0600，钩子 0700；备份含环境和数据库，需要加密、审计和保留策略。不要将这些文件放在任何容器挂载内。核对 Docker context、PATH、所有依赖程序和钩子环境；服务使用 `PrivateTmp`、`ProtectSystem=full`，不支持临时目录站点或需改写系统配置目录的钩子。

## 首次安装（仅经批准的副本）

1. 从已审计、固定提交、root 独占的源码目录以 root 执行 `sh deploy/inapp-update/install.sh`。只复制文件和单元，不安装系统依赖、不覆盖现有安装、不启动或启用；失败先检查部分安装，不要清空状态重跑。目标为 `/opt/javsp-update`、`/etc/javsp-update`、`/var/lib/javsp-update` 和 `/etc/systemd/system`。无 systemd 的机型没有等价已验证安装方式，不要直接用普通 HTTP 代替。
2. 在 `/etc/javsp-update/site.json` 使用[原站点清单格式](upgrade-rollback.md#受控切换试用先在隔离主机演练)，省略 `image`、`id`（从批准候选生成）。按原顺序列 `files`、`env_files`，包括接管前持久使用的 override，列全 `mounts`、`devices`、`project`、`service`、`data`、`hook`、`require_hardware` 与必要的 `backend`、`device`。不能套用新装模板。额外网络、组、端口、设备、插件与环境由站点钩子核实真实运行态；Compose 哈希不能替代现场核查。先验证下节的全部钩子。
3. 核对 `manager.json`：`origin` 必须是独立 HTTPS 源（不带路径、尾斜杠或默认端口），`minutes` 是按副本实测填写的停机分钟数，`enabled` 暂留 `false`。使用独立密码管理器生成 **32 随机字节的小写十六进制表示**，只在受保护终端交互输入，不放在命令行、环境或配置。首次登记的版本由管理员带外核对发布记录和实际运行镜像，摘要为完整 Docker 配置 ID，不是 tag、容器 ID 或 manifest 摘要。以 root 执行（变量由管理员事先在本地核准）：

   ```sh
   cd /opt/javsp-update
   /usr/bin/python3 -EsB update_api.py credential
   /usr/bin/python3 -EsB update_api.py init "$BASELINE_VERSION" "$BASELINE_IMAGE_ID"
   ```

   基线为 `v主.次.补丁`，只允许空状态目录初始化；之后以账本和现场核对，不可用重置基线绕开防回退。仅保存随机盐和 scrypt 校验值。单一独立站点管理员；换密钥前确认无任务，停 socket 和 service，重新执行 `credential`，重启后旧会话失效。
4. 审核 [socket](../deploy/inapp-update/javsp-update.socket)、[service](../deploy/inapp-update/javsp-update.service) 和 [反代样例](../deploy/inapp-update/nginx.example.conf)。将 `SocketGroup` 替换为**专用**代理工作进程的组，不能与业务站点共享。按站点配置证书、独立域名、监听地址和管理网允许清单；防火墙同步限制源地址和端口。保留 Host、Origin、Cookie、X-CSRF；禁止代理重试、缓存、请求体/头日志、跟踪和凭据外送；配置默认拒绝的其他虚拟主机。验证 TLS、ACL、代理配置和 socket 权限，不能让非管理员访问。不要通过业务页面嵌入管理页。
5. 完成可信投递、备份恢复、硬解、断电重启、并发和失败演练后，经批准在相应环境将 `enabled` 改为布尔 `true`，执行 `systemctl daemon-reload`、`systemctl enable --now javsp-update.socket`。只启用 socket，按访问启动服务。首次访问独立域名，核对证书和基线；若不可用，检查配置、权限、单元状态和挂载，禁止通过打开 TCP 调试端口绕过。更改站点/密钥/管理配置前确认无活跃任务并停两个单元。停用时先撤管理访问，确认无任务，再 `systemctl disable --now javsp-update.socket`、`systemctl stop javsp-update.service`，设回 `enabled:false`。**不要删除状态或在任务中途停服务。**

## 发布批准与日常一键更新

仅固定本地投递，不在线查询最新版本。发布方用受保护 tag 和现有 `scripts/fnos_release.py` 导出正式离线包及原始 `release.json`，在隔离签名环境对**原始字节**作 OpenSSL `dgst -sha256 -sign` 兼容的分离签名。私钥不在宿主。现有 CI 输出哈希不等于已有可信签名。带外核实项目专用公钥及指纹，独立安装为 `/etc/javsp-update/release.pem`，不得来自同一投递包；轮换须停机复核公钥、吊销旧信任并更换批准候选。

授权投递流程只在无任务时将**唯一批准**的 `release.json`、`release.json.sig` 和原始压缩包（本地固定命名 `image.tar.gz`）作为 root 独占普通文件放在 `/etc/javsp-update`，先移走旧签名，最后原子发布新签名；投递端不能写公钥、配置或运行脚本。可由站点独立审批流水线完成，未提供网络下载器。更新期间禁止替换。仅接受本项目、稳定三段递增版本、linux/amd64、schema/tool 1、candidate-copy 与 before-release-only。签名、版本、归档大小先检查，准备阶段再次验签并绑定清单哈希，核实包哈希、空间、唯一标签、镜像 ID 和 revision；doctor 还要求维护能力及全部检查通过。发布源没有签名时按钮保持禁用。

登录后核对版本、完整配置摘要、停机和备份范围，点击一次「备份并更新到…」。系统依次 prepare → doctor → apply → promote → 独立外部验收。任务期间页面只轮询；连接中断只查状态，刷新或重新登录查询最近任务，不根据浏览器超时重新发起。超过五分钟请重新检查以取得新确认号。成功后重新打开业务站点核对版本、账号、任务、预设与硬解。后续升级管理器将上次有效 override 放在原 `files` 最后；站点启停也必须保持相同效果，不能裸用旧清单或重复把管理器生成的 override 写回 `site.json`。

## 必需宿主钩子与恢复

必须按[原协议](upgrade-rollback.md#受控切换试用先在隔离主机演练)实现真实 `freeze`、`snapshot`、`verify`；不能用常量成功脚本。冻结涵盖入口、计划、同步、全部写入者；快照含媒体、外部库和图片并实际验证还原；维护实例先验登录与冷启动首帧、后端和设备，再验库/任务/预设。另需同一可信可执行文件支持 `finish-live`、`finish-old`，参数仍为阶段、事务目录、容器 ID，限时 1800 秒。仅在对应 `live` 或 `restored` 已落盘、身份健康和配置核实后调用：

- 再验真实容器、数据目录、冻结证据与业务摘要，旧版也要验收；将事务内 `live.json` 或 `old.json` 作为原 Compose 的最后一份 `-f` **持久**接入站点启停方式，核对实际生效，再恢复外部入口、写入者与计划并复查。幂等，重复对账不得重复执行有副作用的动作。任一步不明保持或重新隔离，非零退出。仅在事实成立时向 stdout 输出单个 JSON 对象，`accepted`、`override_persisted`、`external_resumed` 必须均为布尔真。凭据和外部快照引用由站点保管，禁止放入输出和参数。
- `blocked`：准备/预检阻断，未进入切换；核对候选、空间和漂移。`restored`：工具已恢复并通过旧版和外部验收，不再 rollback。`manual` 或未确认：立即隔离、保存双方数据和新增写入，检查受保护 `ledger.json` 以及 `/var/lib/javsp-update/<任务号>/cutover/journal.json`、容器、目录和站点证据，不能重跑 apply。宿主崩溃不会靠页面恢复执行。
- 人工恢复先关闭管理访问，确认无在运行的执行器或子进程，停两个单元并持有唯一操作权。仅在确认放写前且原工具支持该阶段时按[升级指南](upgrade-rollback.md)用同任务的 `site.json` 和 `cutover` 目录运行原 `rollback`。`released` 起即便启动超时也**禁止自动回滚或用旧备份覆盖**。人工确认日志已经是 `live` 或 `restored`、现场和冻结证据匹配后，root 在安装目录执行 `/usr/bin/python3 -EsB update_api.py reconcile "$TASK_ID"`；只复核、重验健康并调用相应 finish，不能强制改变 journal。无 journal（含 freeze 部分失败）、边界丢失、未闭合或恢复失败时此命令拒绝，保持停用交由管理员独立处置、审计并重新批准接管，不提供清锁/强制覆盖按钮。
