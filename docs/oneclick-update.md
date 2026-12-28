# JavSP 个人版一键升级（Watchtower）

面向**飞牛 fnOS 个人自用、只部署了一个 JavSP 容器**的默认升级方式：在 JavSP「系统设置 → 系统更新」点一次「一键升级到最新版」，由同项目的 Watchtower 侧车拉取最新 GHCR 镜像并重建 JavSP 容器。

- 不需要上传发布包、不需要独立管理页/域名/证书、没有签名/备份/确认号流程。
- 不修改你原来的 Compose 文件；原有挂载、设备、端口、网络、环境变量全部保留。
- JavSP 容器**不挂** Docker socket；只有独立的 Watchtower 侧车挂 Docker socket，且不发布任何端口。
- 只跟随固定镜像 `ghcr.io/cruz0407/javsp-web-fnos:latest`（Watchtower 拉取该 tag 的新 digest）。
- 升级期间容器会短暂重启（通常几十秒）；**不做自动备份**，也不自动清理旧镜像或数据。

> 旧的独立宿主助手（`deploy/fnos-personal/install.sh`，见 [inapp-update.md](inapp-update.md)）和企业/严格模式文档仍保留，但**不是个人自用的默认方式**。启用本方案后不要再用旧的 `update-javsp.sh` / 个人助手同时操作 JavSP 容器。

## 首次启用（只需一次，NAS 上执行）

前置：你已经用 Compose 部署了 JavSP，服务名 `javsp-web-fnos`，镜像为 `ghcr.io/cruz0407/javsp-web-fnos:latest`；宿主机有 Docker 与 Compose v2。

1. 在仓库或本目录取得以下两个文件（同一目录）：`deploy/oneclick/docker-compose.override.yml` 与 `deploy/oneclick/install.sh`。
2. 在 NAS 宿主（root 或 docker 组用户）运行：

   ```sh
   sh deploy/oneclick/install.sh /vol1/1000/javsp/compose-smart-plan
   ```

   把参数换成你的 Compose 目录（里面有 `compose.yaml` / `docker-compose.yml`）。脚本会：
   - 检查该目录**没有** `docker-compose.override.yml`（已存在则拒绝，不覆盖）；
   - 确认服务名是 `javsp-web-fnos`；
   - 复制 override 到 Compose 目录（Compose 会自动加载）；
   - 先执行 `docker compose pull javsp-web-fnos javsp-watchtower` 显式拉取最新镜像（本地已有旧 `latest` 时直接 `up` 不会重新拉取，打开仍是旧设置页）；拉取失败会移除本次写入的 override 并退出，不重建任何容器。
   - 再执行一次 `docker compose up -d --no-deps javsp-web-fnos javsp-watchtower`，把刚拉取的最新镜像装成带本次按钮的版本，给 JavSP 加标签和固定升级环境变量，并启动 Watchtower 侧车。
   脚本不会停止其他服务、不会卸载旧助手、不会打印 token。

   也可以手工完成同样的事：把 `deploy/oneclick/docker-compose.override.yml` 复制为 Compose 目录下的 `docker-compose.override.yml`，然后在该目录依次执行 `docker compose pull javsp-web-fnos javsp-watchtower` 和 `docker compose up -d --no-deps javsp-web-fnos javsp-watchtower`。首次启用一定要先 `pull`，否则本地旧的 `latest` 不会更新到带按钮的新镜像。
3. 打开 JavSP（以管理员登录）→「系统设置 → 系统更新」。页面显示当前版本和「一键升级到最新版」按钮即表示已启用；之后每次升级只需点击该按钮。

> 端口/网络：Watchtower 只在 Compose 项目网络内以 `http://javsp-watchtower:8080` 被 JavSP 访问，不映射到宿主端口。如果你的 Compose 给 `javsp-web-fnos` 指定了自定义 `networks`（没有使用默认网络），把 `javsp-watchtower` 也加入同一网络，否则 JavSP 无法连接升级组件（页面会提示升级组件未运行/连接失败）。

## 使用（日常）

1. 新版本构建发布到 GHCR 的 `latest` 之后，打开「系统设置 → 系统更新」，点击「一键升级到最新版」。
2. 页面立即显示「正在升级，容器会短暂重启，请稍候…」；JavSP 容器被 Watchtower 重建，页面会断线并自动重试。
3. 容器回来后页面检测到新的启动时间/版本并显示「升级完成」，同时刷新当前版本。由于登录会话保存在内存中，重启后通常需要重新登录；重新登录后回到「系统设置 → 系统更新」也会识别到完成状态。
4. 若等待超过 10 分钟仍未重启（例如镜像已是最新 digest，Watchtower 不会重建容器；或 Watchtower 未运行），页面会显示超时提示，可按下面排查后重试。

页面按钮只有管理员可见；后端两个接口也只允许管理员会话调用（未登录 401、非管理员 403）。

## 组成与安全边界

- `deploy/oneclick/docker-compose.override.yml`
  - `javsp-web-fnos`：固定 `image: ghcr.io/cruz0407/javsp-web-fnos:latest`，标签 `com.centurylinklabs.watchtower.enable: "true"`，环境变量：
    - `JAVSP_UPDATE_URL=http://javsp-watchtower:8080`
    - `JAVSP_UPDATE_TOKEN=${JAVSP_UPDATE_TOKEN:-javsp-oneclick-local}`
    - `JAVSP_UPDATE_IMAGE=ghcr.io/cruz0407/javsp-web-fnos`
  - `javsp-watchtower`：固定 `containrrr/watchtower:1.7.1`，`restart: unless-stopped`，只挂 `/var/run/docker.sock:/var/run/docker.sock`，不发布端口、不挂项目目录；环境 `WATCHTOWER_HTTP_API_UPDATE=true`、与 JavSP 相同的 `WATCHTOWER_HTTP_API_TOKEN`、`WATCHTOWER_LABEL_ENABLE=true`、`TZ=Asia/Shanghai`；标签 `com.centurylinklabs.watchtower.enable: "false"`。
- 只按按钮触发：`WATCHTOWER_HTTP_API_UPDATE=true` 启用 HTTP API；Watchtower 在 HTTP API 模式下默认不周期轮询，本方案也不设置 `WATCHTOWER_POLL_INTERVAL` 或其他定时轮询。
- 后端 `GET /api/system-update/status` 返回 `configured`、当前 `version` / `revision` / `started_at`、`image`、`upgrading`、最近请求状态；不返回 token 或 Watchtower 地址。
- 后端 `POST /api/system-update/run` 不接受任何请求参数（body/query 非空直接 400）；只使用环境变量里的固定地址和镜像，调用 `GET {JAVSP_UPDATE_URL}/v1/update?image={JAVSP_UPDATE_IMAGE}`，请求头 `Authorization: Bearer <token>`；不跟随重定向；互斥锁防重复触发（并发第二次返回 409）；先返回 202 再在后台调用；token 不写日志、不下发前端。
- 后端只校验环境变量：`JAVSP_UPDATE_URL` 必须是 `http(s)` 地址（不含凭据/查询串）、`JAVSP_UPDATE_TOKEN` 非空且不含空白/控制字符、`JAVSP_UPDATE_IMAGE` 合法（缺省为 `ghcr.io/cruz0407/javsp-web-fnos`）。任一无效时 `configured=false`，页面显示未配置提示，`run` 返回 503。

## 自定义服务名 / 镜像 / 网络

- 服务名不是 `javsp-web-fnos`：复制 override 后把其中两个 `javsp-web-fnos` 服务键改成你的服务名，再执行 `docker compose up -d --no-deps <你的服务名> javsp-watchtower`。`install.sh` 会因找不到 `javsp-web-fnos` 而拒绝写入，此时手工放置 override。
- 镜像不是 `ghcr.io/cruz0407/javsp-web-fnos:latest`：`image`、`JAVSP_UPDATE_IMAGE` 和 Watchtower 标签需与你的镜像一致；`JAVSP_UPDATE_IMAGE` 不写 `:latest`（Watchtower `?image=` 选择器使用仓库名）。
- 自定义网络：`javsp-watchtower` 需要与 `javsp-web-fnos` 在同一 Docker 网络，`http://javsp-watchtower:8080` 才可解析。
- **私有 GHCR 镜像**：`containrrr/watchtower` 拉取私有镜像需要它能拿到 registry 认证（例如在 Watchtower 容器可读的路径挂载 Docker `config.json`，或使用具备 `read:packages` 的凭据）。本仓库未提供、也未验证私有镜像认证配置；公开的 `ghcr.io/cruz0407/javsp-web-fnos` 不需要额外认证。

## 更换 token（可选）

默认本地 token 是 `javsp-oneclick-local`，仅用于同一 Compose 网络内的 Watchtower 鉴权；JavSP 与 Watchtower 必须使用同一个值。更换方式：在 Compose 目录的 `.env` 写入 `JAVSP_UPDATE_TOKEN=<你的新值>`（或在执行 `docker compose` 的环境中导出同名变量），然后 `docker compose up -d javsp-web-fnos javsp-watchtower` 重建两个容器。页面不会显示 token，不要把它写进前端或文档。

## 查看、停止与卸载

```sh
cd /vol1/1000/javsp/compose-smart-plan
docker compose ps
docker compose logs --tail=100 javsp-watchtower
# 临时停止 Watchtower（按钮会提示升级组件不可用）
docker compose stop javsp-watchtower
# 恢复
docker compose start javsp-watchtower
```

卸载：`docker compose stop javsp-watchtower`，移走 Compose 目录中的 `docker-compose.override.yml`，再执行 `docker compose up -d --no-deps javsp-web-fnos`（恢复无标签/无升级环境变量的原服务）。Watchtower 容器和镜像可按需 `docker compose rm javsp-watchtower` / `docker rmi containrrr/watchtower:1.7.1` 清理；不会触碰你的数据。

## 失败排查

- **页面显示未配置 / `run` 返回 503**：确认 Compose 已加载 override 且 JavSP 容器内有 `JAVSP_UPDATE_URL`、`JAVSP_UPDATE_TOKEN`、`JAVSP_UPDATE_IMAGE`（`docker compose config` / `docker inspect` 核对），改完后 `docker compose up -d --no-deps javsp-web-fnos`。
- **首次启用后设置页还是旧界面、没有「一键升级到最新版」按钮**：宿主本地已有旧的 `ghcr.io/cruz0407/javsp-web-fnos:latest` 镜像，`docker compose up -d` 不会自动重新拉取。在 Compose 目录执行 `docker compose pull javsp-web-fnos javsp-watchtower` 后再 `docker compose up -d --no-deps javsp-web-fnos javsp-watchtower`（重新运行 `install.sh` 前需先移走已存在的 override）。
- **升级组件未运行 / 连接失败（HTTP 500 或"无法连接升级组件"）**：`docker compose ps` 确认 `javsp-watchtower` 在运行；`docker compose logs javsp-watchtower` 查看启动错误（例如无法拉取 `containrrr/watchtower:1.7.1`、Docker socket 权限问题）。
- **Watchtower 运行但 JavSP 没升级（一直等到超时）**：
  - 标签是否生效：`docker inspect javsp-web-fnos --format '{{index .Config.Labels "com.centurylinklabs.watchtower.enable"}}'` 应为 `true`（`WATCHTOWER_LABEL_ENABLE=true` 时只处理带标签容器）；
  - 是否连到同一个 Compose 网络（见上文）；
  - 是否已经是最新 digest：Watchtower 发现没有新镜像时不会重建容器，页面最终显示超时属正常，刷新本页确认当前版本即可；
  - Watchtower 日志出现 401/403：两边 `JAVSP_UPDATE_TOKEN` / `WATCHTOWER_HTTP_API_TOKEN` 不一致；
  - GHCR 拉取失败：检查 NAS 网络/镜像加速与（私有镜像时）registry 认证。
- **点击后容器重启但页面一直"正在升级"**：重启后会话失效属正常，重新登录并回到「系统设置 → 系统更新」；若仍无结果，确认容器已换到新镜像（`docker inspect javsp-web-fnos --format '{{.Image}}'` / `docker compose ps`）并查看 `docker compose logs --tail=100 javsp-web-fnos`。
- **不要同时使用**旧的 `update-javsp.sh`、`deploy/fnos-personal/install.sh` 安装的宿主助手或手工 `docker compose pull/up` 操作同一容器，避免两个控制器同时重建。

## 相关文档

- 旧独立宿主管理服务与企业/严格模式（非默认）：[inapp-update.md](inapp-update.md)
- 人工升级与回滚流程：[upgrade-rollback.md](upgrade-rollback.md)
- 本轮实现与测试记录：[reports/301-oneclick-update.md](reports/301-oneclick-update.md)
