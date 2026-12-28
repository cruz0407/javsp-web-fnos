# JavSP 独立系统更新（可选宿主组件）

> **非默认/旧方案（302 起）**：飞牛单机个人自用的默认升级已改为[一键升级（直接 Docker socket）](oneclick-update.md)：只需在现有 JavSP Compose 的 `volumes:` 加一行 `/var/run/docker.sock:/var/run/docker.sock` 并重启一次，之后在「系统设置 → 系统更新」点按钮即可，不再需要 Watchtower、override、install.sh 或环境变量。
> 本页的独立宿主管理服务、签名发布包与 `deploy/fnos-personal/install.sh` 个人版宿主助手继续保留给企业/严格模式或隔离演练，但与一键升级不要同时操作同一个 JavSP 容器。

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

---

# 飞牛单机个人自用版（一键更新，无需 nginx/独立域名）

> **状态说明：以下是本仓库实现与自动化测试说明，尚未在任何真实飞牛 NAS 实装、签发或执行真实切换。** 个人版面向只部署了一个 JavSP 容器、自己个人使用的飞牛 fnOS 用户；不改变业务容器权限，不把 Docker socket、宿主 root、管理密钥或备份挂进 JavSP 容器。企业/严格模式（本文上半部分）仍保留且默认关闭。个人版复用同一套 `scripts/fnos-upgrade`、`scripts/fnos_cutover.py`、`scripts/fnos_doctor.py` 的 prepare/doctor/apply/promote/rollback 语义，没有另写第二套容器切换。

## 适合与不适合

- 适合：飞牛 fnOS、单个运行中且健康的 JavSP Compose 项目、amd64 镜像、固定本地端口、普通目录 bind `/app/data`，愿意在宿主 SSH 以 root 执行一次安装脚本。
- 不适合/会拒绝：多个 JavSP 容器或项目、非 bind 挂载（volume/tmpfs）、数据目录是挂载点或含软链、嵌套挂载、`privileged`、没有固定发布端口、自定义 `command`/`entrypoint`/`build`/`pull_policy`、非字符设备、arm64、缺少 Compose 标签或 Compose 配置哈希漂移。无法唯一识别时安装脚本退出并要求手工 `site.json`，不会猜测接管。
- 个人版只做**固定版本**更新：不接受 `latest`、回滚版本、任意镜像/URL/命令/路径/挂载/Hook/动作参数。离线包由本地页面选择上传；可选在线只读取本仓库 `cruz0407/javsp-web-fnos` 的正式 GitHub Release 元数据并下载固定 tag 资产，下载后仍校验哈希/签名，失败不会自动切换。

## 一次安装（SSH root，在仓库源码目录执行）

要求：Linux（飞牛 fnOS）root、`/usr/bin/python3` ≥ 3.10（含 scrypt/ssl/sqlite3）、Docker CLI、Compose v2、systemd、OpenSSL（支持 `-addext`）。不安装 nginx、独立域名、DNS、外部签名流水线或系统依赖；失败时不会以不安全 HTTP 启动。

```sh
# 在仓库根目录，默认自动识别并监听自动探测到的局域网 IP:8443
sh deploy/fnos-personal/install.sh
# 指定监听地址（建议具体局域网 IP，避免 0.0.0.0）
sh deploy/fnos-personal/install.sh --listen 192.168.1.20:8443
```

安装脚本会：① 检查目标路径不存在（不覆盖旧安装）；② 复制脚本到 `/opt/javsp-personal`、控制台静态页到 `console/`；③ 自动识别唯一 JavSP 容器并生成 `/etc/javsp-personal/site.json`（保留全部 bind 挂载和硬件设备，默认 `require_hardware:false`，不增加 privileged）；④ 初始化 `/var/lib/javsp-personal/ledger.json` 基线（当前镜像配置 ID 与稳定版本标签）；⑤ 生成 `/etc/javsp-personal/tls/` 自签证书；⑥ 生成随机管理员密码并只保存 scrypt 盐和校验值到 `/etc/javsp-personal/admin.json`；⑦ 安装并 `systemctl enable --now javsp-personal.service`。

自动识别失败（例如多个候选）时，手工写 `/tmp/site.json` 后重试（字段必须与现场一致；安装脚本会把 `hook` 固定为内置钩子并设置 `personal:true`）：

```json
{
  "project": "demo", "service": "javsp-web-fnos",
  "files": ["/vol1/1000/docker/javsp/compose.yml"],
  "env_files": ["/vol1/1000/docker/javsp/.env"],
  "data": "/vol1/1000/docker/javsp/data",
  "hook": "/opt/javsp-personal/personal_hook.py",
  "mounts": {
    "/app/data": ["/vol1/1000/docker/javsp/data", true],
    "/video": ["/vol1/1000/飞牛影视/11", true]
  },
  "devices": [["/dev/dri/renderD128", "/dev/dri/renderD128", "rwm"]],
  "require_hardware": false,
  "personal": true
}
```

`sh deploy/fnos-personal/install.sh --manual-site /tmp/site.json --baseline-version v1.1.43`（当前镜像没有 `org.opencontainers.image.version` 时必须给 `--baseline-version`；脚本仍核对镜像 revision、Compose 哈希、挂载、设备、端口）。安装后清单保存在 `/etc/javsp-personal/site.json`（0600，root 独占）。

## 访问地址、密码与局域网限制

- 安装结束会打印 `https://<局域网IP>:8443/`。证书是自签的，首次访问浏览器需确认继续；不要把这个页面暴露到公网。
- 管理员密码只在安装完成时显示一次（随机 24 字节 URL-safe），不是 JavSP 账号密码。页面只保存哈希；忘记时以 root 交互重设：
  ```sh
  /usr/bin/python3 -EsB /opt/javsp-personal/personal_server.py credential
  ```
- 服务默认只接受私有/回环源地址，并核对 `Host` 和同源 `Origin`；请用防火墙/路由器只允许局域网访问该端口。若要改监听地址/主机名/端口，编辑 `/etc/javsp-personal/config.json` 的 `listen` 与 `hosts` 后 `systemctl restart javsp-personal.service`。不要在 `hosts` 加入公网域名。
- 独立登录：每分钟最多 5 次失败，最多 8 个会话，30 分钟绝对过期；会话 Cookie 为 `__Host-`、Secure、HttpOnly、SameSite=Strict；写操作还需 `X-CSRF`。页面无第三方资源，使用 CSP、no-store，不输出请求日志。
- 停用/卸载：先确认无运行中的更新任务；`systemctl disable --now javsp-personal.service`；需要彻底移除时删除 `/etc/systemd/system/javsp-personal.service` 后 `systemctl daemon-reload`，并确认不再需要后再删除 `/opt/javsp-personal`、`/etc/javsp-personal`、`/var/lib/javsp-personal`、`/var/lib/javsp-personal-candidates`。**不要在任务进行中停服务或删除状态。** 备份/候选包含数据与配置，删除前自行确认。

## 上传固定版本候选与一键更新

1. 从本仓库正式 Release 获取固定版本资产：`release.json`、`SHA256SUMS`、`javsp-vX.Y.Z-amd64.tar.gz`；若配置了公钥还需 `release.json.sig`。把项目发布公钥放到 `/etc/javsp-personal/release.pem`（0600，root 独占）即强制验签；文件不存在时页面会标明“未配置发布公钥，仅校验 SHA256SUMS 与哈希”，不冒充已验签。
2. 登录更新页，在“本地固定版本候选”依次选择四个文件（页面会把归档按固定名 `image.tar.gz` 上传，不接受任意文件名）；点击“上传并校验候选”。服务器校验：稳定 `vX.Y.Z` 且高于当前版本、非 `latest`、`schema=1`、`linux/amd64`、40 位 revision、`repository` 为本项目、`data_schema=candidate-copy`、`rollback=before-release-only`、`minimum_tool=1`、`SHA256SUMS` 与 `release.json`/归档大小与 SHA-256 一致、配置公钥时 OpenSSL 验签。校验失败不会替换当前候选。
3. 可选 GitHub 固定版本：默认 `online_fetch:false`。如需在页面检查/下载本仓库正式 Release，可把 `/etc/javsp-personal/config.json` 的 `online_fetch` 改为 `true` 并重启服务。页面只请求本仓库固定官方 API/Release 地址，过滤草稿/预发布/`latest`；每个资产 URL 必须匹配本仓库该 tag 的官方下载地址，下载后仍执行完整 SHA-256/签名/结构校验，失败保持原候选不变。
4. 页面显示当前版本/健康/配置 ID、数据目录、保留挂载、备份范围、硬解验证状态、候选版本与签名状态。点击“备份并更新到 vX.Y.Z”提交一次性、会话绑定、5 分钟有效的确认号；服务端串行化并持久化账本，重复请求返回原任务，不重复切换。有未完成任务、空间不足、Compose/挂载/镜像漂移或无可用候选时按钮禁用并显示原因；页面不提供强制覆盖或清锁按钮。
5. 执行阶段：`prepare`（按钉住的 `release.json` 哈希与可选公钥验签，校验归档哈希并加载固定本地 tag）→ `doctor`（全部必需检查通过）→ `apply`（内置钩子检查无未决任务、数据目录、挂载和空间；停旧容器；WAL 一致备份数据并验证可恢复；维护模式启动候选；连续健康检查）→ `promote`（放行写入前记录 `released`；启动可写实例并检查健康）→ `verify_live/verify_restored`。断线时页面只 GET `/status` 查询，不自动重新提交；刷新/重登后查看最近任务。
6. 成功（`live`）后页面提示重新打开 JavSP 核对版本/任务/硬解；页面账本保留本次 override 路径供下一次更新使用。**不要用旧的裸 Compose 清单重建容器**，否则更新助手会检测到镜像/配置漂移并阻止下一次更新。

## 健康检查、备份范围与硬解

- 健康检查必过：容器运行且 `healthy`、镜像 ID/配置 ID 与候选一致、镜像 `org.opencontainers.image.revision` 与实际切换镜像一致、linux/amd64、`/health` 与浏览器桥 `/health` 正常、维护模式环境头符合阶段、`/health` 版本与候选版本一致、Compose 渲染端口与实际容器映射一致；放行后的 `finish` 再次核对容器、挂载/设备、Compose 配置哈希、override 和端口。
- 硬解：默认保留容器原有设备映射（如 `/dev/dri/renderD128`）但不伪造验证，页面明确显示“硬解未验证”。若要让更新强制验证硬解：在 `site.json` 设置 `"require_hardware": true, "backend": "vaapi", "device": "/dev/dri/renderD128"`，并把 JavSP 管理员账号密码放到 root 0600 文件 `/etc/javsp-personal/javsp-login.json`（`{"username":"...","password":"..."}`），在 `site.json` 增加 `"login_file": "/etc/javsp-personal/javsp-login.json"`。更新时内置钩子会在容器内真实登录并调用 `POST /api/ffmpeg/verify`，核验 `ok`、`backend`、`device`；凭据只经 stdin 进入容器，不写命令行、日志或备份；未配置或验证失败会阻止放行（放写前失败恢复旧版）。
- 备份范围：**只复制并验证 JavSP 数据目录（`/app/data` 挂载源，含 `tasks.db` 及 WAL、配置、任务记录）**，位置 `/var/lib/javsp-personal/<任务号>/cutover/backup`；旧数据目录改名保留为 `<数据目录>.old-<后缀>`，候选数据在失败恢复时保留为 `<数据目录>.candidate-<后缀>`。复制前先停业务容器，保留权限/属主/哈希清单，校验 SQLite `integrity_check`、外键和未决任务；内置 `snapshot` 钩子还会做一次只读 SQLite Backup 到临时文件并验证可恢复。**媒体、飞牛影视库和图片目录不整盘复制**，仅作为原有挂载原路径保留；这些目录里的外部写入者/飞牛同步/刮削计划需你在更新窗口自行停止或确认，工具无法冻结它们。备份含敏感配置和数据库，留在 root 目录中，确认更新稳定后手工清理旧任务目录（工具不自动清理）。
- 放写前失败（`blocked`/`restored`）：停止写旧容器之前/期间的异常由原 `fnos_cutover` 恢复旧数据目录、启动旧镜像并做健康检查；页面显示“已恢复旧版本”或“未切换”。`released` 之后即使启动超时也**禁止自动回滚或用旧备份覆盖数据**，页面显示需人工处理（`manual`）：立即确认业务已停、保留两侧数据与 journal，不要重复提交。人工确认 journal 已是 `live` 或 `restored` 且现场匹配后，root 可运行：
  ```sh
  /usr/bin/python3 -EsB /opt/javsp-personal/personal_server.py reconcile "$TASK_ID"
  ```
  它只复核账本/现场并调用同一验收，不改写 journal；无法确认时拒绝，不提供清锁/强制覆盖。

## 个人版安全边界与简化取舍

- 保留：独立管理员密码哈希与限速/会话；Host/Origin/CSRF；一次性确认号与重放幂等；固定动作/固定文件名白名单；互斥锁与状态持久化；固定版本/哈希/摘要/revision/平台/版本递增检查；可选公钥强制验签；不放宽 `privileged`；不向业务容器挂 Docker socket 或宿主目录；健康检查与放写前自动恢复/放写后禁止覆盖；脱敏页面错误（只回固定错误码）。
- 简化：不需要 nginx、独立域名/DNS、企业审批流水线、独立站点钩子/外部快照服务；使用内置受信钩子与本机自签 HTTPS；媒体/外部库不做快照，只提示风险和保留挂载；默认不强制硬解登录探针；在线 GitHub 检查默认关闭；没有自动镜像发现/自动下载 `latest`；只支持单项目单实例 linux/amd64；安装不自动装系统依赖。管理进程以 root 运行且可调用 Docker/改名目录，其安全等价于宿主 root；任何能写 `/etc/javsp-personal`、`/opt/javsp-personal` 或 `/var/lib/javsp-personal-candidates` 的本地 root 都能改变信任，请保持这些目录与密钥 0600/0700 且不与任何容器挂载重叠。
