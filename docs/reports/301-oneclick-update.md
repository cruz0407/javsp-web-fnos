> 注（302 起）：个人版默认改为[直接 Docker socket 一键升级](../oneclick-update.md)，不再需要 Watchtower 侧车、override、install.sh 或环境变量；本报告的 Watchtower 代码与测试保留但非默认。

# 301 · JavSP 设置页真正一键升级（Watchtower 方案）

**状态：仓库实现与自动化测试完成；未在真实飞牛 NAS / Docker 宿主实装或执行容器重建，未 push、未部署、未触碰生产 NAS、容器、卷或凭据。** 开发前已 `git fetch origin main` 核对：独立 worktree `cruz0407/oneclick-update` 的 `HEAD` 与 `origin/main` 均为 `e580d0ae8fe45faecdb0790b8360f2239ab2d1e6`。基线含 296/299 的独立宿主更新助手代码，本次全部保留未改；系统设置页的「系统更新」从旧说明替换为简洁的一键升级。

## 改动文件

新增：

- `deploy/oneclick/docker-compose.override.yml`：Compose override（放到用户原 Compose 同目录自动加载）。
  - `javsp-web-fnos`：固定 `image: ghcr.io/cruz0407/javsp-web-fnos:latest`，标签 `com.centurylinklabs.watchtower.enable: "true"`，环境 `JAVSP_UPDATE_URL=http://javsp-watchtower:8080`、`JAVSP_UPDATE_TOKEN=${JAVSP_UPDATE_TOKEN:-javsp-oneclick-local}`、`JAVSP_UPDATE_IMAGE=ghcr.io/cruz0407/javsp-web-fnos`；不覆盖用户原有卷/设备/端口/网络/env。
  - `javsp-watchtower`：固定 `containrrr/watchtower:1.7.1`，`container_name: javsp-watchtower`，`restart: unless-stopped`，仅挂 `/var/run/docker.sock:/var/run/docker.sock`，不发布端口、不挂项目目录；环境 `WATCHTOWER_HTTP_API_UPDATE=true`、与 JavSP 相同的 `WATCHTOWER_HTTP_API_TOKEN`、`WATCHTOWER_LABEL_ENABLE=true`、`TZ=Asia/Shanghai`；标签 `com.centurylinklabs.watchtower.enable: "false"`；不设轮询/清理/定时环境变量。
- `deploy/oneclick/install.sh`（可执行）：参数为 Compose 目录。检查目录/`docker compose` v2/Compose 文件；`docker-compose.override.yml` 已存在（含软链）直接拒绝不覆盖；用 `docker compose config --services` 确认存在服务 `javsp-web-fnos`（否则不写文件并退出）；复制 override 后**先显式执行 `docker compose pull javsp-web-fnos javsp-watchtower`**（本地已有旧 `latest` 时直接 `up` 不会拉新镜像，用户会仍看到旧设置页），再执行一次 `docker compose up -d --no-deps javsp-web-fnos javsp-watchtower`；`pull` 失败时移除本次写入的 override 并退出，不执行 `up`、不重建/停止现有容器；打印后续使用/查看/停止说明；不停其他服务、不触碰 `fnos-personal` 旧助手、不输出 token。
- `go/internal/sysupdate/service.go`：固定环境变量配置与校验（`http(s)` URL 无凭据/查询串/片段、非空无空白 token、镜像名合法且缺省 `ghcr.io/cruz0407/javsp-web-fnos`）；内存请求状态（`idle/requested/accepted/failed`）；`Begin()` 互斥（并发第二次返回 `ErrBusy`）；后台单次调用 `GET {URL}/v1/update?image={IMAGE}` + `Authorization: Bearer <token>`，不跟随重定向；超时/连接被切断（EOF/reset，容器已被重建的常见表现）记为 `accepted`，连接失败或非 2xx 记为 `failed`（仅记录安全固定文案/状态码，不记录 token/请求头/完整错误）。
- `go/internal/sysupdate/handlers.go`：`GET /api/system-update/status`（返回 `configured`、`version`、`revision`、`started_at`、`image`、`upgrading`、`state`、`detail`、`last_request_at`、未配置 `hint`；不含 token 与 Watchtower 地址）、`POST /api/system-update/run`（不接受 query/body 参数，非空 400；未配置 503；进行中 409；先写 202 并 Flush，再后台触发）。响应带 `Cache-Control: no-store`。
- `go/internal/sysupdate/service_test.go`：环境校验（缺 URL/token、错误协议、URL 凭据/查询串、token 控制字符、非法镜像）、状态不泄漏 token/地址、未配置拒绝、并发互斥、固定 GET 路径与 `?image=ghcr.io%2Fcruz0407%2Fjavsp-web-fnos` 与 Bearer 头、上游 500/重定向不跟随/不可达失败、连接切断与超时按 accepted、失败日志不含 token、handler 参数拒绝/202 立即返回/未配置 503、guard 注册参数。
- `go/internal/wire/system_update_wire_test.go`：真实 wire 集成测试：冻结路由表两条均为 `AuthAdmin`；匿名 401、operator 403、admin 200；status 字段与不泄漏 token/URL；拒绝 query/body 参数且不调用 Watchtower；admin `run` 返回 202 后 mock Watchtower 收到固定 GET/Bearer/image 查询；并发 `run` 409 且不产生第二次 Watchtower 调用；未配置环境变量时 status 诚实、run 503。
- `frontend/src/features/settings/system-update.ts`：纯逻辑（状态解析、localStorage 标记 `javsp.system-update.marker.v1` 读写/过期/损坏清理、`detectRestart` 依次比较 `started_at`/`revision`/`version`、`evaluateUpdatePhase` 产出 `idle/unconfigured/running/succeeded/failed/timeout`、启动门禁、POST 响应分类、文案）。
- `frontend/src/features/settings/SystemUpdate.tsx`：简洁个人版面板。显示当前版本/构建版本/本次启动时间；已配置显示「一键升级到最新版」大按钮，点击后写 localStorage 标记（旧 `started_at`/`revision`/`version`）再 POST；2 秒轮询 status，断线/非 2xx 重试；检测到新进程身份后提示完成并刷新版本；超过 10 分钟提示超时（含"已是最新镜像未重启"说明）；Watchtower 明确失败显示后端 detail；重启后会话失效（会话在内存）时派发 `sessionExpired` 走重新登录，重新进入本页凭 localStorage 标记识别成功；按钮点击中/升级中禁用；未配置时显示一次安装说明与 `docs/oneclick-update.md`；无上传/签名/确认号/密码输入、无 token、无 URL 参数。
- `frontend/tests/system-update.test.ts`：纯逻辑与静态约束测试（状态解析、标记读写/过期/损坏/存储异常、重启判定、各阶段流转、启动门禁、POST 响应分类、文案、设置页使用 `<SystemUpdate />`、旧文案删除、组件无 input/password/body/query/token）。
- `docs/oneclick-update.md`：个人版手册（3 步启用、日常使用、组成与安全边界、自定义服务名/镜像/网络、私有 GHCR 认证注意、更换 token、查看/停止/卸载、失败排查、不要与旧 `update-javsp.sh`/个人助手同时操作）。
- `tests/test_oneclick_update.py`：静态约束测试（override YAML 只含两个服务与固定 env、watchtower 仅挂 docker.sock/无端口/无轮询清理、javsp 不挂 docker.sock；install.sh 不覆盖/不打印 token/不碰旧助手且 `sh -n` 通过；文档要点；设置页新面板与旧文案移除）。

修改：

- `go/internal/httpsrv/routes_table.go`：新增两条 `AuthAdmin` 路由 `GET /api/system-update/status`、`POST /api/system-update/run`（表内 235 → 237，与文件头注释一致）。
- `go/internal/httpsrv/web_test.go`、`go/internal/wire/app_test.go`：冻结路由数量断言 235 → 237。
- `go/internal/wire/app.go`、`go/internal/wire/routes.go`：`App.SystemUpdate` 由环境变量构建（版本取 release label/VERSION 去前导 v；revision 取 `JAVSP_WEB_RELEASE_COMMIT`，回退 Go build info vcs.revision），`sysupdate.RegisterRoutes(mux, a.guard, a.SystemUpdate)`。
- `frontend/src/pages/Settings.tsx`：`system-update` 标签页改为 `<SystemUpdate />`（仍只在 `canManage` 管理员分支内渲染）；删除旧独立更新管理/宿主助手/上传发布包文案。
- `frontend/tests/download-ai-settings/browser.mjs`：设置页系统更新标签页标题断言 `独立更新管理` → `系统更新`。
- `README.md`、`docs/inapp-update.md`、`docs/upgrade-rollback.md`、`docs/reports/296-inapp-update-full.md`、`docs/reports/299-personal-update.md`：把个人版默认升级指向 `docs/oneclick-update.md`，旧 296/299 企业/助手方案保留并标明非默认。

## 接口

- `GET /api/system-update/status`（仅管理员）：无参数；`200` 返回上述状态字段；不返回 token/Watchtower 地址。
- `POST /api/system-update/run`（仅管理员）：无参数（query 或非空 body 一律 `400`）；未配置 `503`；互斥进行中 `409`；成功先 `202 {"status":"requested",...}` 再后台调用 Watchtower；不改变任何用户 env/Compose/文件。
- 鉴权复用冻结路由表的 `app.guard`（`AuthAdmin`）：未登录 401、非管理员 403；与现有 Go API 一致（同源 Cookie）。

## 本地验证结果

- Go 1.22.12（Windows，`CGO_ENABLED` 默认）：`go vet ./...` 无输出；`go test -count=1 ./...` 全部包通过（含新增 `javsp-go/internal/sysupdate`；`internal/wire` 含 `TestSystemUpdateRoutesAuthAndRun`、`TestSystemUpdateUnconfigured`、`TestAllFrozenRoutesAreNotStubbed`、`TestRouteInventoryAndStubs`）。
- Node 24.16 / npm 11.17：`npm test`（`frontend`）：**288 passed, 0 failed**（含新增 `system-update.test.ts`）；`npm run typecheck` 通过；`npm run build` 成功（构建输出到被 `.gitignore` 忽略的 `javsp_web/web/assets/next/`）。验证前从本机 main worktree 复制了被忽略的 `frontend/node_modules`（未入库）。
- Python 3.12：`pytest -q tests/test_oneclick_update.py` **4 passed**；`pytest -q tests/test_personal_update.py tests/test_update_api.py tests/test_update_host.py tests/test_retired_update_imports.py` **46 passed**；`ruff check tests/test_oneclick_update.py --select E,F,I,W` 通过；`sh -n deploy/oneclick/install.sh` 通过；`yaml.safe_load` 解析 override 通过。
- 未运行：Playwright 浏览器套件（`frontend/tests/download-ai-settings/browser.mjs` 等，需预览 fixture/浏览器环境）；完整 Python 套件；真实镜像构建（`docker buildx`）。

## 未验证项（真实 NAS/宿主机）

- 未在真实飞牛 fnOS 上复制 override、执行 `install.sh` 或运行 `containrrr/watchtower:1.7.1`：Watchtower 实际拉取最新 GHCR `latest` digest、HTTP API Bearer 校验、容器重建并保留挂载/设备/端口/网络/数据目录均未经真机验证。
- 未对真实 Watchtower 1.7.1 验证 `GET /v1/update?image=<repo>` 的响应时序、无新镜像时是否 200 且不重启（前端会等待至超时并提示）、HTTP API 模式默认不周期轮询的实际行为（按任务给定文档实现，未实测）。
- 未在真实浏览器中验证：点击按钮、页面断线重连、容器重启后登录会话失效再登录、localStorage 识别新 `started_at`/`revision`/版本并显示完成。
- 私有 GHCR 镜像的 Watchtower registry 认证未实现、未验证；自定义 Compose 服务名、自定义网络、非 latest 标签的调整只在文档说明。
- 未验证真实宿主上 `docker compose config --services` 对 fnOS 用户的权限与输出格式、Compose 自动加载 override 的实际合并结果。

## 用户首次启用步骤（最短）

1. 在 NAS 宿主（root 或 docker 组用户）于仓库根目录执行：`sh deploy/oneclick/install.sh /vol1/1000/javsp/compose-smart-plan`（参数换成实际 Compose 目录）。
2. 以管理员打开 JavSP →「系统设置 → 系统更新」，应显示当前版本和「一键升级到最新版」。
3. 以后有新镜像时点击「一键升级到最新版」，等待容器短暂重启；重启后重新登录并回到该页查看新版本。

## 本地提交

本报告与全部改动在独立 worktree `cruz0407/oneclick-update` 本地提交（基线 `e580d0ae`），**未 push、未部署、未安装任何宿主组件、未修改生产 NAS/容器/卷/凭据**。提交 SHA 见最终交付消息与 `git log -1`。

## 追加修复：首次安装显式拉取最新镜像

首次启用时若宿主本地已有旧的 `ghcr.io/cruz0407/javsp-web-fnos:latest`，`docker compose up -d` 不会重新拉取该 tag，用户打开仍是旧镜像的旧设置页（没有「一键升级到最新版」按钮）。已在 `deploy/oneclick/install.sh` 的 `up` 前加入：

```sh
if ! (cd "$dir" && docker compose pull javsp-web-fnos javsp-watchtower); then
    rm -f "$override"
    echo "拉取最新镜像失败：已移除本次写入的 $override，原服务未改动。请检查网络/镜像仓库后重试。" >&2
    exit 1
fi
```

- `pull` 只下载镜像，不重建/停止现有容器；失败时脚本以 `set -e` 语义退出并清理本次新写入的 override（运行前已确认其原不存在），不会执行 `up`。
- `docs/oneclick-update.md` 的首次启用步骤、手工等价命令与排查项（旧界面/无按钮 → 先 `pull` 再 `up`）同步更新。
- `tests/test_oneclick_update.py` 增加静态断言：`pull` 行存在且位于 `up` 之前、`pull` 失败分支存在并清理 override、文档含该命令；`sh -n deploy/oneclick/install.sh` 通过，`pytest -q tests/test_oneclick_update.py` 4 passed，`ruff` 通过。
- 该追加修复为独立本地 commit（未 push、未部署）；`pull` 对真实 GHCR/宿主 Docker 的端到端行为仍未在真实 NAS 验证。
