# 313 · 修复本地镜像 tag 导致一键升级拉取镜像 404

## 0. 基线、范围与交付

- 仓库 `cruz0407/javsp-web-fnos`，`git fetch origin main` 后 `HEAD = origin/main = 1ac894a0`（312 Lumen Glass）。独立 worktree `C:\Users\CRUZ\orca\workspaces\javsp-web-fnos\local-tag-pull-fix`，分支 `cruz0407/local-tag-pull-fix`。
- 改动范围仅限 Go `internal/sysupdate`、Python 升级助手、相关测试与 `docs/oneclick-update.md` + 本报告；未改前端/CSS/路由/权限/其他模块，未 push、未部署、未改动生产 NAS 或任何容器/镜像。

## 1. 现场证据（只读检查，未改动）

- 用户在飞牛点击 JavSP 一键升级，前端报 `拉取镜像失败（Docker HTTP 404）`。
- 只读查看 NAS compose `/vol1/1000/javsp/compose-smart-plan/docker-compose.yml`：`image: javsp-local:v1.1.43-1ac894a06f3e7f06b69f95ed48fda97484abb85c`（本地 tag，不是 GHCR 全名）。
- 只读检查容器状态：`/var/run/docker.sock` 挂载已存在，容器已运行最新 `1ac894a0`。未输出凭据或环境变量值。

## 2. 根因

1. 旧逻辑 `selfImageRepo` 只校验仓库名格式，`javsp-local:v1.1.43-...` 解析出的 repo 为 `javsp-local`，被判定合法后直接 `pullImage(repo="javsp-local", tag="latest")`，Docker 按 Docker Hub 仓库拉取 `javsp-local:latest`，返回 HTTP 404。
2. 同类的非 registry 引用也会误判：裸镜像 ID `sha256:<id>` 解析出 repo `sha256`，`local/...` 这类首段无 registry host 的名字会被当成 Docker Hub 仓库。
3. 升级助手重建容器时把 `Config.Image` 写成新镜像 ID（`sha256:...`）。下一次一键升级再从 `Config.Image` 解析会得到 repo `sha256`，再次拉取错误。
4. 非 200 拉取响应体被丢弃，页面只看到 `Docker HTTP 404`，看不到 Docker 返回的 `message`。

## 3. 修复

### 3.1 Go 仓库解析回退（`go/internal/sysupdate/docker.go`）

- 新增 `repoHasRegistryHost`：仓库首段必须是显式 registry host（含 `.`、含 `:` 端口，或 `localhost`）。
- `selfImageRepo`：仓库无效、为 `sha256` 之类本地名，或首段不是 registry host（如单段 `javsp-local`、`local/...`）时回退到 `DefaultImage = ghcr.io/cruz0407/javsp-web-fnos`；显式 registry host（`ghcr.io/...`、`registry.example/...`、`registry:5000/...`、`localhost:5000/...`）保持原行为。
- `target` 始终为 `repo + ":latest"`。
- `selfTargetNote`：本地 tag / 镜像 ID 回退时提示「当前镜像为本地 tag 或镜像 ID，将升级到官方仓库 ghcr.io/cruz0407/javsp-web-fnos:latest（无需修改 Compose）」；对非 `latest` tag 与 digest 的说明保持原行为（tag 文本做了脱敏截断）。
- 用户当前 compose 无需修改：仍挂载 `/var/run/docker.sock`，点击升级会自动回退到官方 GHCR 仓库拉取 `latest` 并重建。

### 3.2 重建容器保留仓库引用（`scripts/docker_self_update.py`）

- `build_create_payload(old, new_image, new_image_ref="")` 使用 `new_image_ref || new_image` 作为创建容器的 `Image`；`perform_update` 传入 `--new-image-ref`（Go 始终传 `repo:latest`）。
- 新容器 `Config.Image` 因此是 `ghcr.io/cruz0407/javsp-web-fnos:latest`（或显式 registry 仓库的 `repo:latest`），不再是裸镜像 ID；`docker create` 用该 ref 解析本地已经 pull 下来的目标镜像。
- 健康检查、等待就绪、失败回滚、旧容器清理等逻辑未改。

### 3.3 非 200 拉取错误附脱敏 message（`go/internal/sysupdate/docker.go`）

- `pullImage` 对非 200 响应读取最多 64KB 响应体，使用 `dockerMessageSuffix` 附加 JSON `message`，例如 `拉取镜像失败（Docker HTTP 404：manifest unknown）`。
- `dockerMessageSuffix` 现在先经 `redactDetail` 脱敏（`Bearer/Basic <token>`、`Authorization/token/password/secret` 赋值），再经 `sanitizeDetail` 去控制字符并截断到 240 字符；不输出 registry auth 头、凭据或环境变量。

### 3.4 文档

- `docs/oneclick-update.md`：补充本地 tag/镜像 ID/非 registry 引用回退官方 GHCR、重建后 `Config.Image` 保留仓库引用、非 200 拉取错误附脱敏 message 的说明。

## 4. 测试

新增/更新：

- Go `go/internal/sysupdate/docker_test.go`
  - `javsp-local:v1.1.43-1ac894a...` 回退 `DefaultImage`，`target`、`target_note`、实际 pull 参数、helper `--new-image-ref` 均正确。
  - `sha256:<id>`、`javsp-local@sha256:...`、`local/...`、无效引用回退 `DefaultImage`；`ghcr.io/...`、`registry.example/...`、`registry:5000/...`、`localhost:5000/...` 保留原仓库。
  - 非 200 拉取（HTTP 404 + JSON `message`）错误为 `拉取镜像失败（Docker HTTP 404：manifest unknown...）`，且 `Bearer` 凭据已脱敏、无控制字符、不创建 helper、状态为 failed。
  - 已有 `RunDocker` / helper 参数 / wire mock 断言全部通过。
- Python `tests/test_docker_self_update.py`
  - `build_create_payload` 优先使用 `new_image_ref`，缺省仍用 `new_image`。
  - 成功重建的创建 payload `Image` 为 `ghcr.io/cruz0407/javsp-web-fnos:latest` 而非 `sha256:newimage`；回滚/重命名/健康检查等原有测试保持通过。

验证结果（本机 Windows + Go 1.22.12 / Python 3.12.10）：

- `go vet ./...`：通过。
- `go test -count=1 ./...`：全部通过（含 `internal/sysupdate`、`internal/wire`）。
- `python -m pytest -q tests/test_docker_self_update.py tests/test_oneclick_update.py`：15 passed。
- `python -m py_compile scripts/docker_self_update.py`：通过。
- `git diff --check`：无空白错误。

## 5. 未验证项

- 未在真实飞牛 NAS 上执行一键升级（未部署、未触碰生产容器/镜像），因此未实测从 `javsp-local:v1.1.43-1ac894a...` 真实拉取 GHCR 并重建容器的完整流程。
- 未连接真实 Docker daemon / Unix socket 跑升级助手，helper 流程仅通过进程内 mock 与 Go wire 的 Unix socket mock 验证。
- 真实 GHCR 网络可达性、私有仓库凭据场景未验证（沿用「宿主机已 docker login」的前提，不向页面/助手传递凭据）。
