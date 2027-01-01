# JavSP 个人版一键升级（直接 Docker socket）

面向**飞牛 fnOS 个人自用、只部署了一个 JavSP 容器**的默认升级方式：只需要在现有 JavSP 的 Compose 里多挂一行 Docker socket，以后打开 JavSP「系统设置 → 系统更新」，点一次「一键升级到最新版」即可。

- **不再需要** Watchtower 侧车、Compose override 文件、`install.sh`、`JAVSP_UPDATE_URL` / `JAVSP_UPDATE_TOKEN` 环境变量或任何命令行步骤。
- 不需要上传发布包、独立管理页/域名/证书，没有签名/备份/确认号流程。
- 不修改你原来的 Compose 文件内容；原有挂载、设备、端口、网络、环境变量全部保留。
- 只跟随**当前容器镜像仓库**的固定 `latest` 标签（缺省 `ghcr.io/cruz0407/javsp-web-fnos`），不接受页面传来的仓库名、命令或路径。
- 升级期间容器会短暂重启（通常几十秒）；**不做自动备份**，也不自动清理旧镜像、卷或数据。

> 旧的独立宿主助手（`deploy/fnos-personal/install.sh`，见 [inapp-update.md](inapp-update.md)）和 [301 Watchtower 方案](reports/301-oneclick-update.md) 代码仍保留但**不是个人自用的默认方式**；启用本方案后不要再用旧的 `update-javsp.sh` / 个人助手 / Watchtower 同时操作 JavSP 容器。

## 首次启用（只需一次，在飞牛 UI 里改一行）

1. 打开飞牛 fnOS 的 Docker / Compose 应用，编辑现有的 `javsp-web-fnos` 服务。
2. 在它的 `volumes:` 下增加这一行（**唯一的一次性动作**）：

   ```yaml
   volumes:
     - /var/run/docker.sock:/var/run/docker.sock
   ```

   原有 `./data:/app/data`、`/video`、`/trim/*`、`/certs`、`devices:`（如 `/dev/dri/renderD128`、`/dev/fuse`）、`ports:`、`networks:` 全部保持不动。保存后在飞牛 UI 里重启一次该容器即可，不需要执行命令，也不需要创建任何新容器或环境变量。
3. 以管理员打开 JavSP →「系统设置 → 系统更新」。页面显示当前版本和「一键升级到最新版」按钮即表示已启用。

> **为什么必须挂这一行**：Docker 容器不能直接替换自己，必须通过 Docker Engine API 完成「拉取新镜像 → 重建当前容器」。挂载 `/var/run/docker.sock` 是唯一需要授权的权限；升级助手只做固定动作（检查当前容器、拉取固定仓库镜像、重建当前 JavSP 容器），不执行任意命令或任意 URL。
>
> 如果不想给 JavSP 容器 socket，页面会一直只显示上面这一行挂载提示；没有别的脚本或侧车方案需要安装。

## 使用（日常）

1. 新版本构建发布到 GHCR 的 `latest` 之后，打开「系统设置 → 系统更新」，点击「一键升级到最新版」。
2. 后端先通过 Docker API 拉取镜像并比较 Image ID：
   - 若与当前容器 Image ID 相同，接口返回 `already_latest`，页面直接显示「已是最新版本」，**不会重启容器**。
   - 若不同，后端启动一次性升级助手容器 `javsp-self-updater-<随机>`；它把当前容器改名备份、用新镜像按原配置创建同名新容器、启动并等待健康检查；成功后删除旧容器，保留旧镜像与所有数据/卷。
3. 页面立即显示正在拉取/升级中，容器短暂重启期间自动轮询重连。
4. 重启后页面比较 `revision` / `started_at` / `image_id`：新版本显示「升级完成」；若新容器启动或健康检查失败，助手会停止并移除新容器、把旧容器改回原名并启动，页面显示「升级失败，已恢复旧版本（查看日志）」；超过 10 分钟显示超时提示。
5. 登录会话保存在内存中，重启后通常需要重新登录；重新登录后回到「系统设置 → 系统更新」也会凭浏览器里的 localStorage 标记识别结果。

页面按钮只有管理员可见；两个接口 `GET /api/system-update/status` 与 `POST /api/system-update/run` 也只允许管理员会话调用（未登录 401、非管理员 403）。

## 升级过程保留什么

升级助手通过 Docker Engine API 复制旧容器的创建参数，只替换镜像：

- **挂载**：`HostConfig.Binds`（`/app/data`、`/video`、`/trim/*`、`/certs` 等）与 long-syntax `Mounts`；不新增挂载。
- **设备**：`/dev/dri/renderD128`、`/dev/fuse` 等原 `Devices`；不新增 privileged。
- **端口与网络**：原 `PortBindings`、`NetworkMode`、`NetworkingConfig.EndpointsConfig`、网络别名（Aliases）和静态 IPAM 配置。
- **配置**：`Env`（按新旧镜像合并，见下条）、`Cmd`、`Entrypoint`、`User`、`WorkingDir`、`Labels`、`Healthcheck`、`ExposedPorts`、`Volumes`、`RestartPolicy`、`LogConfig`、`Tmpfs`、`Ulimits`、`SecurityOpt`、`CapAdd/CapDrop` 等。
- **环境变量（旧容器 + 旧/新镜像 `Config.Env` 合并）**：助手读取旧容器环境变量、旧容器所用旧镜像与新镜像的 `Config.Env`：
  - 新镜像定义的 key 使用新镜像值；若旧容器值明显是用户覆盖（旧容器值 != 旧镜像默认值）则保留用户值；
  - 旧镜像默认有、新镜像已删除的 key（例如旧镜像曾默认写入的 `JAVSP_REPAIR_ENABLED=0`、`JAVSP_REPAIR_ROOT=`）在旧容器值仍等于旧镜像默认值时丢弃；用户显式覆盖值（如 `JAVSP_REPAIR_ENABLED=1` 或非空 `JAVSP_REPAIR_ROOT`）保留；
  - `JAVSP_WEB_RELEASE_COMMIT`、`JAVSP_WEB_RELEASE_LABEL` 等镜像发布元数据总是采用新镜像值，不再永久沿用旧 commit；
  - 新镜像新增的 env 自动加入，其他用户自定义 env 保留；结果去重且顺序稳定（沿用旧容器顺序，新镜像新增项按新镜像顺序追加）；
  - 旧/新镜像 inspect 失败时保守保留旧容器环境变量（新镜像可用时仍更新发布元数据）并在助手日志说明，不误删用户 env；
  - 安全检查、许可、挂载、设备、网络、端口与回滚验证逻辑不变。
- **从旧版本首次升级到含本合并逻辑的镜像**：若当前容器仍带着旧镜像默认的 `JAVSP_REPAIR_ENABLED=0` / `JAVSP_REPAIR_ROOT=`，在镜像已更新后重建当前容器一次即可清除（飞牛 Docker/Compose 重新部署，或 `docker compose up -d --force-recreate javsp-web-fnos`）；之后的一键升级会自动按上述规则合并环境变量。
- **主机名**：原主机名若由 Docker 自动生成（等于旧容器 ID），新容器交给 Docker 重新生成，方便新进程通过主机名识别自己；自定义主机名保留。
- **不删除**：数据目录、卷、挂载、旧镜像；只清理临时升级助手容器，成功后才删除被替换的旧容器。
- **不做自动备份**：点击前请自行确认数据；升级不改动 `/app/data` 内容。

镜像只允许当前容器 `Config.Image` 的仓库（缺省 `ghcr.io/cruz0407/javsp-web-fnos`），拉取标签固定为 `latest`。若当前镜像是不可变 digest（`repo@sha256:...`）或非 `latest` tag，仍按仓库拉取 `latest`，响应/状态里的 `target_note` 会说明目标。若 `Config.Image` 不是带 registry host 的远程仓库引用（例如本地 tag `javsp-local:v1.1.43-...`、本地路径 `local/...` 或裸镜像 ID `sha256:...`），会自动回退到官方仓库 `ghcr.io/cruz0407/javsp-web-fnos:latest` 并继续升级，无需修改 Compose；显式 registry host（如 `ghcr.io/...`、`registry.example/...`、`registry:5000/...`）仍按原仓库升级。

**公开 GHCR**：`ghcr.io/cruz0407/javsp-web-fnos:latest` 是公开镜像，直接拉取无需认证。若你使用私有 GHCR 镜像，Docker 守护进程需要已有该仓库的登录凭据（例如宿主机已 `docker login ghcr.io`）；本方案不向页面或助手传递任何私有 GHCR 凭据，也未在真实飞牛上验证私有镜像拉取。

## 安全边界

- `GET /api/system-update/status` 返回 `configured`、`mode=docker`、`docker_available`、当前 `version` / `revision` / `started_at`、`image` / `image_tag` / `target_image` / `image_id`、`upgrading`、最近请求状态与未配置时的最小提示；不返回 Docker daemon 敏感信息、环境变量值、token 或凭据。
- `POST /api/system-update/run` **不接受任何参数**（query 或非空 body 一律 400）；只允许 `POST`，仅管理员；互斥锁防止重复点击（并发第二次 409）。
- 仓库从当前容器 `Config.Image` 派生（缺省 `ghcr.io/cruz0407/javsp-web-fnos`）；本地 tag / `sha256` 镜像 ID / 非 registry 引用回退到官方仓库，tag 固定 `latest`；不接收请求里的 URL、镜像、命令、路径。
- 升级助手容器：名称固定前缀 `javsp-self-updater-<随机>`，优先使用刚拉取的新镜像（运行最新助手逻辑，含新旧镜像环境变量合并）；仅当新镜像缺少 `/app/scripts/docker_self_update.py` 时才回退当前容器镜像。只挂 `/var/run/docker.sock`，`NetworkMode=none`（不加入应用网络、不发布端口），`AutoRemove=true`，只接收旧容器 ID/名字、新镜像 ID 与目标仓库引用等非敏感参数；重建的新容器 `Config.Image` 写为目标仓库引用（如 `ghcr.io/cruz0407/javsp-web-fnos:latest`），不是裸镜像 ID，因此下一次一键升级仍能识别仓库。
- 启动助手前会校验镜像内确实存在 `/app/scripts/docker_self_update.py`；缺失时清理临时容器并明确报错，现有容器完全不动。
- 拉取流或非 200 响应中的 Docker 错误会如实返回（520/502 等），不会伪装成 202 成功；非 200 响应会附上 Docker 返回 JSON 的 `message`（例如 `拉取镜像失败（Docker HTTP 404：manifest unknown）`），错误信息经过截断/去控制字符/凭据脱敏，不包含 token、凭据或环境变量值。
- 助手失败回滚：新容器创建/启动/健康检查失败时停止并移除新容器、把旧容器 rename 回原名并启动；不会 prune 镜像/卷/数据。旧容器 rename 失败时直接退出，不碰现有容器。

可选运维环境变量 `JAVSP_DOCKER_SOCKET` 可覆盖 socket 路径（默认 `/var/run/docker.sock`），**个人用户不需要在 Compose 里设置它**。

## 失败排查

- **页面显示“启用一键升级（只需一次）”**：Compose 的 `javsp-web-fnos` 服务 `volumes:` 尚未挂载 `/var/run/docker.sock:/var/run/docker.sock`，或修改后没有重启容器。按页面片段加一行并重启一次。
- **`configured=false` 且有 socket 提示但不可用**：确认飞牛 UI 里挂的是 `/var/run/docker.sock:/var/run/docker.sock`、容器有权限访问 socket；查看 `docker logs --tail=100 javsp-web-fnos`。若是宿主机刚重启、Docker 守护进程暂时超时，后端会在运行中按退避自动重新探测（成功缓存 30 秒、失败退避 3 秒），恢复后刷新「系统设置 → 系统更新」即可看到可用，无需再次重启 JavSP；socket 本身未挂载时仍只显示挂载提示，不会误报可用。
- **点击后提示“已是最新版本”**：当前 `latest` 镜像 ID 与运行容器相同，没有重建，属正常。
- **升级失败，已恢复旧版本**：查看 `javsp-web-fnos` 容器日志；助手容器运行中可用 `docker logs javsp-self-updater-<随机>` 查看失败原因（异常退出后会被自动清理）。常见原因：GHCR 网络/拉取失败、端口被占用、健康检查失败、新镜像启动异常。
- **一直超时**：确认容器是否已重启并查看 `docker ps` 中新容器状态；如果已是最新镜像不会重启，刷新本页确认版本即可。
- **查看镜像/容器**：`docker inspect javsp-web-fnos --format '{{.Config.Image}} {{.Image}}'`；旧镜像保留，可按需自行 `docker rmi` 清理（本功能不会自动清理）。

## 兼容：已使用 301 Watchtower 如何停用（不强制）

如果之前按 301 方案放过 `deploy/oneclick/docker-compose.override.yml` 并运行过 `install.sh`：

1. 在 Compose 目录移除该 `docker-compose.override.yml`，把 `javsp-web-fnos` 服务中 `JAVSP_UPDATE_URL=http://javsp-watchtower:8080`、`JAVSP_UPDATE_TOKEN`、`JAVSP_UPDATE_IMAGE`、Watchtower 标签和 `WATCHTOWER_HTTP_API_UPDATE` 等旧配置去掉；如需手动回退，可在 Compose 目录执行 `docker compose pull javsp-web-fnos javsp-watchtower` 与 `docker compose up -d --no-deps javsp-web-fnos`。
2. 停止并移除侧车：`docker compose stop javsp-watchtower`、`docker compose rm javsp-watchtower`；按需清理 `containrrr/watchtower` 镜像。
3. 按本文开头给 `javsp-web-fnos` 增加 `/var/run/docker.sock:/var/run/docker.sock` 重启一次。
4. 旧的 Watchtower 日志可用 `docker compose logs --tail=100 javsp-watchtower` 查看；旧方案里 `javsp-watchtower` 与 JavSP 需要在同一个 Compose 网络（JavSP 通过一个 Compose 网络访问 `http://javsp-watchtower:8080`），新方案不再需要这个网络。旧的 `prd/update-javsp.sh` 等手工流程也不要与新按钮同时操作同一容器。

301 Watchtower 代码与测试保留，配置了 `JAVSP_UPDATE_URL` / `JAVSP_UPDATE_TOKEN` 且 Docker socket 不可用时后端仍会使用旧模式；但设置页不展示 Watchtower/override/install.sh 配置。两种模式同时配置时，优先使用可用的 Docker socket。

## 相关文档

- 301 Watchtower 实现与兼容说明：[reports/301-oneclick-update.md](reports/301-oneclick-update.md)
- 本轮直接 socket 实现与测试记录：[reports/302-direct-socket-update.md](reports/302-direct-socket-update.md)
- 启动瞬间 Docker API 超时自动重探测修复：[reports/339-sysupdate-reprobe.md](reports/339-sysupdate-reprobe.md)
- 旧独立宿主管理服务与企业/严格模式（非默认）：[inapp-update.md](inapp-update.md)
- 人工升级与回滚流程：[upgrade-rollback.md](upgrade-rollback.md)
