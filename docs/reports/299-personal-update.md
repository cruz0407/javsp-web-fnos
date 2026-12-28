# 299 · 飞牛单机自用版一键更新

> 注（302 起）：飞牛个人自用默认改为[一键升级（直接 Docker socket）](../oneclick-update.md)（只需给 JavSP Compose 加一行 `/var/run/docker.sock:/var/run/docker.sock`）；301 Watchtower 方案仍保留但非默认；本报告的实现与助手保留但非默认，且不要与一键升级同时操作同一 JavSP 容器。

**状态：仓库实现与自动化测试完成；未在真实飞牛 NAS 实装、未签发真实发布包、未执行真实容器切换。** 开发前已 fetch 核对，独立 worktree 的 `HEAD` 与 `origin/main` 均为 `0989afcd`（主线基线）。未 push、未部署、未安装宿主组件、未触碰生产 NAS/容器/数据/卷/凭据；没有把 Docker socket、管理器、宿主 root 或管理凭据挂进 JavSP 业务容器。

## 实现与入口

新增文件：

- `scripts/personal_release.py`：个人版固定候选校验与官方 Release 访问。校验稳定 `vX.Y.Z`（拒绝 `latest`、版本回退、重复/回退契约）、`linux/amd64`、40 位 revision、镜像 index/manifest/config 摘要格式、`repository=ghcr.io/cruz0407/javsp-web-fnos`、`data_schema=candidate-copy`、`rollback=before-release-only`、`SHA256SUMS` 两个条目与 `release.json`/归档大小及 SHA-256；配置 `/etc/javsp-personal/release.pem` 时强制 `release.json.sig` OpenSSL 验签。在线检查只访问本仓库固定 GitHub API/Release 地址，过滤草稿/预发布/`latest`，每个资产 URL 必须匹配该 tag 的官方下载前缀，下载后仍完整校验，失败保留原候选。
- `scripts/personal_site.py`：`PersonalSite` 复用 296 的 `Site`/`update_host`/`fnos-upgrade`/`fnos_cutover` prepare/doctor/apply/promote/rollback/finish 语义；只替换候选来源（可选公钥、本地/官方固定包）与内置钩子。状态轮询会检查未决任务（`tasks.db`）、空间、Compose/挂载/镜像漂移，返回 `tasks`/`space`/`data`/`drift`/`no-candidate`/`version-not-newer`/`candidate-invalid`/`signature-required` 等原因；有未决任务/空间不足/无候选时禁用确认号。放写切换前拒绝归为 `blocked`，进入切换后的异常仍按原工具规则自动恢复或转 `manual`。
- `scripts/personal_discover.py`：一次安装自动识别唯一 JavSP 容器（镜像名/Compose 标签/数据环境判断）、Compose 项目/服务/`config_files`/`environment_file`、全部 bind 挂载、`/app/data` 源、字符设备列表（保留硬解设备，拒绝 `privileged` 和非字符设备）、固定发布端口，并核对 Compose 配置哈希、`config --format json` 渲染和端口。多候选/缺少 Compose 标签/非 bind 挂载/数据目录异常/无固定端口/漂移一律拒绝；支持 `--manual-site` 手工清单但必须与现场一致（`hook` 固定为内置钩子、`personal:true`）。
- `scripts/personal_hook.py`：内置受信宿主钩子（安装 0700，root 独占），实现与原协议同名阶段：`freeze` 真实检查 `idle(tasks.db)`、挂载、磁盘空间、容器存活；`snapshot` 在停容器的同点做只读 SQLite `backup` 到临时文件并执行 `integrity_check`/`foreign_key_check` 验证可恢复，同时检查挂载源存在（媒体不复制）；`verify` 真实检查容器健康、镜像 ID/平台、revision、`/health`、浏览器桥 `/health`、维护模式头、`/health` 版本与候选版本一致、Compose 渲染端口与实际端口一致；可选 `require_hardware` 时读取 root 0600 登录文件经 stdin 进入容器登录并调用 `/api/ffmpeg/verify` 核验 `ok/backend/device`，未配置或失败不伪造成功；`finish-live`/`finish-old` 复核容器、版本/revision、端口、journal 阶段、override 文件哈希与挂载资源。
- `scripts/personal_server.py`：独立 root 宿主 HTTPS 服务。独立管理员密码（随机生成、仅保存 scrypt 盐和摘要、失败每分钟最多 5 次、最多 8 会话、30 分钟绝对过期）；`__Host-` Secure/HttpOnly/SameSite=Strict Cookie、Host 允许清单、私有/回环源地址限制、同源 `Origin`、JSON 对象严格字段和 `X-CSRF`；动作白名单只有 `/login`、`/logout`、`/status`、`/update`、`/upload`、`/candidate/verify`、`/online/check`、`/online/fetch`，以及根/TLS 下固定静态资源；不接受 URL/命令/路径/镜像/挂载/Hook 参数；上传只接受 `release.json`、`SHA256SUMS`、`release.json.sig`、`image.tar.gz` 四个固定文件名并流式写入、限制大小与空间；确认号一次性、会话绑定、5 分钟过期，候选与账本操作串行并拒绝活动任务期间替换候选；支持 root CLI `credential`、`credential --stdin` 和仅复核不强制改 journal 的 `reconcile TASK_ID`。
- `scripts/personal_console/{index.html,app.js,app.css}`：无第三方资源的局域网更新页，展示当前版本/健康/配置 ID、候选版本/签名状态、数据目录、保留挂载、备份范围、硬解是否验证、上传固定离线包、可选 GitHub 固定版本检查、一次性确认更新、阶段/恢复建议、任务事件；断线只重新 GET `/status`，不自动重提交。
- `deploy/fnos-personal/install.sh` + `javsp-personal.service`：一次 root 安装脚本（检查 Linux/root/目标不存在/Python 3.10+/openssl/docker/systemctl；复制脚本与页面；自动识别或手工 `site.json`；生成自签 TLS 证书与随机管理员密码；生成仅局域网 `config.json`；安装并 `systemctl enable --now`；密码只显示一次）。服务以 root 运行、`NoNewPrivileges=yes`、`PrivateTmp=yes`、`ProtectSystem=full`、日志清空；不启动 nginx、不改原 Compose、不装系统依赖。
- 修改：`scripts/fnos_cutover.py` 在 `personal:true` 时使用个人健康检查字段（296 严格模式分支与默认行为不变）；`scripts/update_host.py` 增加 `Blocked` 前置阻断分类、`Manager` 可选 `check_ready`/`reason` 扩展、`current()` 和活动/人工任务期间禁止替换候选；`frontend/src/pages/Settings.tsx` 系统更新页改为说明飞牛个人版入口与限制（保留原“独立更新管理”标题、无密码输入、不伪造连接状态、不持有管理凭据）；`docs/inapp-update.md` 新增完整个人版手册；`docs/upgrade-rollback.md`、`README.md` 增加个人版入口；本报告。

安装路径（仅设计，未在宿主执行）：`/opt/javsp-personal`、`/etc/javsp-personal`（site/config/admin/release.pem/tls）、`/var/lib/javsp-personal`（账本与任务/cutover 备份）、`/var/lib/javsp-personal-candidates/{active,staging}`、`/etc/systemd/system/javsp-personal.service`。

## 使用步骤（中文摘要）

1. SSH 以 root 在仓库根目录执行 `sh deploy/fnos-personal/install.sh`（可 `--listen 192.168.x.x:8443`；自动识别失败先写手工 `site.json` 再加 `--manual-site FILE`，镜像缺少版本标签时加 `--baseline-version vX.Y.Z`）。
2. 保存终端只显示一次的随机管理员密码；浏览器打开脚本输出的 `https://<局域网IP>:8443/`，确认自签证书警告；防火墙只允许局域网访问该端口。
3. 从正式 Release 取得 `release.json`、`SHA256SUMS`、`javsp-vX.Y.Z-amd64.tar.gz`（可选 `release.json.sig`），登录后依次选择并“上传并校验候选”；如需强制验签，把公钥放 `/etc/javsp-personal/release.pem`（0600）。可选把 `/etc/javsp-personal/config.json` 的 `online_fetch` 设为 `true` 后重启服务，用页面检查/下载本仓库正式固定版本。
4. 核对页面显示的当前版本/数据目录/挂载/备份范围/硬解验证状态，点击“备份并更新到 vX.Y.Z”。成功显示 `live` 后重新打开 JavSP 核对；失败页面区分 `blocked`（未切换）、`restored`（已恢复旧版）和 `manual`（放写后需人工处理，不自动覆盖）。
5. 备份在 `/var/lib/javsp-personal/<任务号>/cutover/backup`（仅 JavSP 数据目录含 WAL/配置/任务库，媒体和挂载原路径不复制，需自行停外部写入/同步）；稳定后手工清理旧任务备份。放写后人工对账仅在确认 journal 已为 `live`/`restored` 且现场匹配后以 root 执行 `personal_server.py reconcile TASK_ID`。停用：`systemctl disable --now javsp-personal.service`；卸载及目录清理注意事项见 `docs/inapp-update.md`。

## 安全边界与简化取舍

- 保留：独立管理员认证/限速/会话过期、Host/Origin/CSRF、一次性确认与重放幂等、固定动作与文件名白名单、互斥锁与持久账本、固定版本/哈希/摘要/revision/平台/版本递增、可选公钥强制验签、不放宽 `privileged`、不向业务容器挂 Docker socket/宿主目录、健康与放写前恢复/放写后禁止旧备份覆盖、页面不显示未验证的硬解成功。
- 简化：不需要 nginx/独立域名/DNS/企业审批流水线/外部签名与站点钩子，改用内置受信钩子与本机自签 HTTPS；媒体/飞牛库/图片不备份，只在页面和文档声明范围与风险并保留挂载；默认不验证硬解登录探针；在线 GitHub 检查默认关闭；只支持单项目单实例 linux/amd64；不自动装依赖、不自动清理备份/旧目录、不提供强制覆盖/清锁按钮。管理进程是 root 等价权限，任何本地 root 都能改配置/公钥/代码，目录权限需保持 0700/0600 且不与容器挂载重叠。

## 本地验证结果

- Python 3.12.10：`python -m pytest -q tests/test_update_host.py tests/test_update_api.py tests/test_fnos_upgrade.py tests/test_fnos_cutover.py tests/test_fnos_doctor.py tests/test_retired_update_imports.py tests/test_personal_update.py`：**78 passed**（其中新增个人版 22 项，含候选哈希/SUM/签名/回退/绝不 latest 与官方 API 过滤、离线/在线下载校验、自动发现（多候选/无特权/挂载/设备/端口/漂移/手工 site 校验）、内置钩子（未决任务拒绝、WAL 只读备份可恢复性、健康/版本/revision/端口、硬件探针配置与否、finish/override/journal）、个人 Site 流水线与放写前 blocked/切换中异常、Manager 候选替换拦截、个人 HTTPS 处理器（认证/Host/Origin/CSRF/重放/字段白名单/上传/候选校验/在线检查/限速/过期/源地址过滤）、TLS 上下文密钥权限、安装脚本语法与静态权限/无特权断言；296 严格模式与既有 `test_update_*`、`test_fnos_*` 全部回归通过）。
- Node 24.16：`node --test tests/inapp_update.test.cjs tests/update_console.test.cjs tests/personal_console.test.cjs`：**19 passed**（新增 5 项：断线不重提/不重复提交、原因与结果文案区分、上传失败不触发校验、在线失败不重试、VM 页面渲染备份范围/硬解未验证/签名状态及 manual 锁定）。
- 前端：`npm --prefix frontend test` **277 passed, 1 failed**；失败项 `frontend/tests/query-refresh.test.ts` 因离线环境缺少 `frontend/node_modules`/`react` 包（“Cannot find package 'react'”）无法导入，与本次设置文案改动无关；`frontend/node_modules` 不存在，未运行 `tsc --noEmit`、构建或浏览器套件，`Settings.tsx` 仅做静态文本修改。未验证前端初始化渲染。
- 语法/静态：`python -m py_compile`（含 `scripts/fnos-upgrade`、新增脚本与测试）、`sh -n deploy/fnos-personal/install.sh`、`node --check scripts/personal_console/app.js`、`git diff --check` 通过；`python -m ruff check ... --select E402,I001,S310` 对新脚本/测试通过；LSP 对 `Settings.tsx` 因缺少依赖报告 JSX 类型缺失（环境导致），未视为代码通过。Go 未安装，未运行 Go 测试；未运行完整 Python 套件。
- 明确未验证：真实 Docker、Linux flock、systemd 单元实际启动、自签 TLS 浏览器访问、真实 OpenSSL 发布签名端到端、真实站点钩子/备份恢复、真实容器切换、断电/断网恢复、浏览器点击与上传大文件、NAS 局域网防火墙、真实硬解登录探针。以上均需在隔离 Linux/Compose v2 副本及飞牛真机确认后才能声称可用；当前未在真实 NAS 上执行任何安装或切换。
