# 189 阶段B·B7 Go 运行时预览镜像交付报告（go-preview-<shortsha>）

- 分支：`cruz0407/189-b7`（从基线 `cruz0407/189-go-dev@2c079676` 建；**不合 `main`、不部署生产、不触碰 NAS/trim.media**）
- 目标：产出可部署的 Go 运行时预览镜像 `ghcr.io/cruz0407/javsp-web-fnos:go-preview-<shortsha>`，供 NAS parity 验证与阶段 C 切换决策；不覆盖 `latest`/生产 tag。
- 设计约束：生产镜像仍是 `./Dockerfile` 的 Python 镜像；本预览镜像只新增/修改构建、入口与文档，**未改 Go 包逻辑**（`go/` 零改动，`go vet ./...` / `go build` 绿）。
- 本机环境：Windows 11，Go 1.22.12，Python 3.12.10；**本机无 Docker**，镜像构建、容器烟测与发布均由 CI `go-preview` job 执行（见 §3.1、§8）。
- 交付文件：
  - `Dockerfile.go`（新增；多阶段 Go 运行时预览镜像）
  - `docker-entrypoint-go.sh`（新增；Xvfb/x11vnc 桌面 supervisor + Python browser bridge + Go 主进程）
  - `scripts/go_browser_bridge.py`（新增；Python 侧 loopback `/internal/browser/*` 会话桥）
  - `.github/workflows/docker-fnos.yml`（`on.push.branches` 增加 `cruz0407/189-go-dev`；新增 `go-preview` job；`build` job 对 `dev` 与预览分支跳过）
  - 本报告（`docs/reports/189-go-preview-image.md`）

---

## 1. 预览镜像构成（`Dockerfile.go`）

三个阶段，无 `latest`/生产复用：

| stage | 基础镜像 | 作用 |
| --- | --- | --- |
| `next-build` | `node:22-bookworm-slim` | 与 `./Dockerfile` 完全相同的 `npm ci` + `npm run build`，产出 `/build/javsp_web/web/assets/next` |
| `go-build` | `golang:1.22-bookworm` | 安装 `libwebp-dev`、`pkg-config`；`CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags='-s -w' -o /out/javsp-go .`；打印 `pkg-config --modversion libwebp` 与二进制大小。`go/internal/imaging/webp_cgo.go` 的 `#cgo pkg-config: libwebp` 因此生效（与 Python 镜像 Pillow 12.3.0 / libwebp 1.6.0 golden 同族编码器） |
| `runtime` | `python:3.12-slim-bookworm` | `./Dockerfile` 的 apt 语义逐层复用：① 运行库 `ca-certificates ffmpeg fonts-noto-cjk intel-media-va-driver libseccomp2`（同样的 Dpkg 路径排除：去 doc/man/serif CJK/Adwaita cursors，保留 copyright 与 Flite 语音库）；② 浏览器与 X 栈 `chromium chromium-driver x11vnc xvfb` + 下载解包 `novnc` 到 `/usr/share/novnc`，删除 `libVkLayer_khronos_validation.so`（保留 `ARG JAVSP_WEB_BROWSER=1` 开关语义）；③ Python sidecar 依赖（`requirements.txt` 构建期过滤掉 web-only 的 `fastapi`、`uvicorn`、`pystray` 及其 FastAPI 专用卫星 `opentelemetry-api`、`python-multipart`；保留 Selenium/undetected-chromedriver、Pillow、lxml、requests/cloudscraper、PyYAML、confz/pydantic-extra-types（传递安装 pydantic）等）；④ 与 `./Dockerfile` 同样的 selenium 驱动管理器裁剪与 `__pycache__` 清理 |

最终镜像内容（与 Python 镜像相同的 `/app` 布局）：

- `/app/javsp-go`（Go 主进程，web/orchestration）
- `/app/vendor/JavSP`（爬虫与核心）、`/app/javsp_web/*.py`、`/app/javsp_web/web`（含 next 构建产物）、`/app/javsp_web/{fnos_bridge,skills}`
- `/app/scripts`（含 `go_browser_bridge.py`；channel health 的 `javsp_web.health_probe` 也在镜像内）
- `/app/docker-entrypoint-go.sh`、`VERSION`、`README.md`、`requirements.txt`、`Dockerfile`、`Dockerfile.go`
- `PYTHONPATH=/app`（Go 的 task/health 子进程会把自己的 `PYTHONPATH` 追加在后面，保证 `python3 -m javsp_web.health_probe` 可导入）
- 环境：`JAVSP_WEB_HOST=0.0.0.0`、`JAVSP_WEB_PORT=8090`、`JAVSP_WEB_DOCKER=1`、`TZ/JAVSP_WEB_TIMEZONE=Asia/Shanghai`、`JAVSP_WEB_DATA_DIR=/app/data`、`JAVSP_VENDOR_DIR=/app/vendor/JavSP`、`JAVSP_PYTHON=/usr/local/bin/python3`、`JAVSP_BROWSER_BRIDGE_PORT=8095`、`REQUESTS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt`、`SSL_CERT_FILE` 同上
- `EXPOSE 8090 8091`、`VOLUME ["/app/data", "/video"]`、`HEALTHCHECK` 同时探测 Go `/health`（`JAVSP_WEB_PORT`）与 bridge `/health`（`JAVSP_BROWSER_BRIDGE_PORT`）

### 1.1 入口与进程模型（`docker-entrypoint-go.sh` + `scripts/go_browser_bridge.py`）

1. `update-ca-certificates`（root 时，与现入口一致），`cd /app`，导出 `DISPLAY=:99`、`JAVSP_GOOGLE_BROWSER_VNC=1`、`JAVSP_WEB_DOCKER=1` 等。
2. `python3 -m javsp_web.browser_manager --desktop-supervisor &`：与现 Python 镜像完全相同的桌面归属（Xvfb 常驻、按需启动 x11vnc、`/tmp/javsp-xdesktop.sock` 控制协议）。Go 的 `novnc.go` 直接使用该控制 socket 与 `127.0.0.1:5900` VNC，无需 FastAPI。
3. `python3 /app/scripts/go_browser_bridge.py &`：只监听 `127.0.0.1:${JAVSP_BROWSER_BRIDGE_PORT:-8095}` 的 stdlib HTTP 服务，实现 Go `sidecar.HTTPBrowserBackend` 的冻结契约：
   - `POST /internal/browser/fetch` `{token,url,timeout,cookies,proxy}` → `{job_id}`
   - `GET /internal/browser/result/{job_id}?token=` → `{state,result?,error?,error_code?}`
   - `GET /internal/browser/sessions` → `{sessions:[...]}`
   - `DELETE /internal/browser/sessions/{id}` → `{ok:bool}`
   - `POST /internal/browser/sessions/{id}/refresh|extend` → 会话 dict（或 `null`/409）
   - `POST /internal/browser/scopes/close` `{scope}` → `{ok:true}`
   - `GET /health` → `{status:"ok",service:"javsp-browser-bridge",sessions:N}`（入口等待与容器 HEALTHCHECK 用）
   - 命令行：`python3 /app/scripts/go_browser_bridge.py --probe HOST:PORT` 探测 `/health`（exit 0=ok）、`--self-test` 做无 Chromium 的契约自检
   浏览器会话本体仍在 `javsp_web.browser_manager`（Selenium + 保留的 `undetected-chromedriver`/`browser_uc`/`browser_stealth` 语义）。
4. 等待 X socket `/tmp/.X11-unix/X99`（与现入口相同，超时仅告警），等待 bridge `/health`（超时仅告警，Go 仍可提供无人工验证的服务）。
5. `export JAVSP_MANUAL_BROWSER_URL="http://127.0.0.1:${JAVSP_BROWSER_BRIDGE_PORT}"`（Go 进程读它作为 `HTTPBrowserBackend.BaseURL`，自动追加 `/internal/browser/*`）；随后 `exec /app/javsp-go --data-dir /app/data --web-dir /app/javsp_web/web --vendor-dir /app/vendor/JavSP --novnc-dir /usr/share/novnc --python /usr/local/bin/python3 --deployment docker`。

### 1.2 bridge 的 token / scope 模型（重要）

- Go `sidecar.ScopeManager` 仍是唯一的能力令牌与预算/次数所有者：worker 拿到 `JAVSP_MANUAL_BROWSER_TOKEN`，先请求 Go 的 `/api/manual-browser/internal/fetch`，Go 校验令牌、URL/代理、`BeginJob` 预算后，才通过 `HTTPBrowserBackend` 把同一 token 转发给 bridge。
- Python `BrowserManager.start/result` 仍要求 `scopes[token]` 存在，所以 bridge 收到 `fetch` 时懒注册一条 bridge scope 记录：`scope=go-<sha256(token)[:16]>`、`manual_timeout=300`（与 Go 的 30..300 clamp 上限一致；实际生效 timeout 由 Go 传入，Python 不会二次收紧）、`max_attempts=2`、24h 过期。
- `POST /internal/browser/scopes/close`：Go 在关闭命名 scope 时先删掉该 scope 的 token，再通知 bridge；bridge 无法从 Go 的 scope 名映射到 token，因此对每个 bridge token 回调 Go 的环回内部端点 `GET /api/manual-browser/internal/result/__bridge_probe__`（带 `X-Javsp-Browser-Token`）：**403 = token 已被 Go 作废** → 关闭对应 Python scope；404/200 = 仍有效 → 保留；Go 不可达 → 不关闭（会话仍会按自身预算到期，绝不会误杀其他 scope）。后台 reaper 每 30s 做同样检查，避免 Go 重启后遗留孤儿会话。
- **已知契约缺口（不计为 B7 阻塞，需阶段 C Go 侧小改）**：Go `discovery.VerificationRegistry.scopeSession` 用 `session["scope"] == rec.Scope`（`discovery:<random>`）识别会话，但 Go 只向 bridge 传 token，不传 scope 名，因此 bridge 产出的 session `scope` 为 `go-<hash>`，`scopeSession` 匹配不到。影响：验证记录的 `session_id`/`phase`/`viewable`/`needs_interaction` 不能从轮询会话回填、分页续取时无法通过 `scopeSession` 提前识别"再次要求人工验证"；自动验证的 `Result` 轮询完成、`/api/manual-browser` 会话列表与 noVNC 桌面代理（按 session id 匹配）仍可用。修复方式（阶段 C，Go 侧 2 行）：在 `/internal/browser/fetch` 请求体增加 `scope`（`ScopeManager` 记录已有 `record.Scope`），bridge 将其写入 Python scope record。

---

## 2. CI 变更（`.github/workflows/docker-fnos.yml`）

1. `on.push.branches`：`[main, dev]` → `[main, dev, cruz0407/189-go-dev]`。这样推送到 `cruz0407/189-go-dev` 会触发既有 `go` stage（cgo libwebp 测试/构建）与新的 `go-preview` job。
2. 既有 `build` job（完整 Python acceptance/构建/推送）的 `if` 改为：
   `(github.ref != 'refs/heads/dev' && github.ref != 'refs/heads/cruz0407/189-go-dev') || github.event_name == 'workflow_dispatch'`
   —— `dev` 与预览分支只跑 Go stage + go-preview；`main`/`v*`/手动 dispatch 的完整 Python 流程保持不变。
3. 新增 `go-preview` job：
   - 触发：`github.ref == 'refs/heads/cruz0407/189-go-dev'` 或 `workflow_dispatch`。
   - 标签：`ghcr.io/<owner>/<repo>:go-preview-<GITHUB_SHA 前 7 位>`；push 前用 `case` 硬断言只允许 `ghcr.io/*:go-preview-*`，**绝不推送 `latest`、`sha-*`、`v*` 或其他生产标签**。
   - 步骤：checkout → 计算 tag → buildx → `docker/build-push-action@v6`（`file: Dockerfile.go`、`platforms: linux/amd64`、`load: true`、`tags: javsp-go-preview:verify`、`build-args: JAVSP_WEB_RELEASE_LABEL=go-preview` + `JAVSP_WEB_RELEASE_COMMIT=${{ github.sha }}`、GHA cache scope `javsp-go-preview`）→ 镜像内容烟测（Go 二进制 `-h`、chromium/chromedriver/ffmpeg/ffprobe、`go_browser_bridge.py --self-test`、`import javsp_web.health_probe`、`import selenium, undetected_chromedriver`、断言 `import fastapi` 失败）→ 有界启动烟测（`docker run -d` 仅发布 `127.0.0.1:18090:8090`；90s 内轮询宿主 `GET /health`；用 `docker exec ... go_browser_bridge.py --probe 127.0.0.1:8095` 探测容器内环回 bridge、记录 `/api/public-info` 与容器内 `/tmp/.X11-unix/X99` 存在；失败自动 `docker logs` 并清理容器）→ GHCR 登录 → tag+push 预览标签 → `docker buildx imagetools inspect "$TAG" --format '{{.Manifest.Digest}}'` 取权威 digest、`docker image inspect` 取大小、`docker history` 记层明细，写入 `$GITHUB_STEP_SUMMARY` 与 artifact `go-preview-image/go-preview-digest.txt`（内容 `<tag>@sha256:...`）。
   - 说明：`go-preview` 的 release label 为 `go-preview`，因此 `/api/public-info` / `/api/runtime` 的 `version` 会显示 `go-preview` 而非 `1.1.43`，这是刻意让预览实例在 UI/日志中可区分的标识（`JAVSP_WEB_RELEASE_COMMIT` 仍指向真实提交）。

---

## 3. 构建、部署与回滚命令

### 3.1 CI 构建与取 digest（推荐，本机无 Docker 时唯一路径）

```sh
# 触发：推送到 cruz0407/189-go-dev，或 GitHub Actions 手动 Run workflow
# 产物：ghcr.io/cruz0407/javsp-web-fnos:go-preview-<7位sha>
# 记录位置：Actions run 的 Step Summary「Go preview image」+ artifact go-preview-image
gh run list --workflow "Docker (fnos bridge)" --branch cruz0407/189-go-dev --limit 5
gh run watch <run-id>
gh run download <run-id> -n go-preview-image -D /tmp/go-preview-image
cat /tmp/go-preview-image/go-preview-digest.txt   # <tag>@sha256:...
```

本地（有 Docker 的机器）等价构建：

```sh
set -eu
SHORT=$(git rev-parse --short=7 HEAD)
TAG="ghcr.io/cruz0407/javsp-web-fnos:go-preview-${SHORT}"
docker build -f Dockerfile.go -t "$TAG" \
  --build-arg JAVSP_WEB_RELEASE_LABEL=go-preview \
  --build-arg JAVSP_WEB_RELEASE_COMMIT="$(git rev-parse HEAD)" .
docker run --rm --entrypoint sh "$TAG" -ec '
  test -x /app/javsp-go
  python3 /app/scripts/go_browser_bridge.py --self-test
  chromium --version && chromedriver --version
  ffmpeg -version >/dev/null && ffprobe -version >/dev/null
  ! python3 -c "import fastapi" 2>/dev/null
'
```

### 3.2 部署到 NAS（预览实例；不改生产容器/生产 tag）

先记录并固定本次预览镜像 digest（把 `<PREVIEW_FULL_DIGEST>` 替换为 §3.1 的完整 `sha256:...`），再在 `docker-compose.fnos.yml` 同目录创建覆盖文件（不要改原 compose 的生产 `image:`）：

```sh
cat > docker-compose.go-preview.override.yml <<'YAML'
services:
  javsp-web-fnos:
    image: ghcr.io/cruz0407/javsp-web-fnos@sha256:<PREVIEW_FULL_DIGEST>
    container_name: javsp-web-fnos-go-preview
YAML
docker compose -f docker-compose.fnos.yml -f docker-compose.go-preview.override.yml up -d
docker compose -f docker-compose.fnos.yml -f docker-compose.go-preview.override.yml logs -f --tail=100
```

等价的 `docker run`（不经过 compose 时；卷/环境与 `docker-compose.fnos.yml` 一致）：

```sh
docker run -d --name javsp-web-fnos-go-preview --restart unless-stopped \
  -p 8090:8090 \
  -e TZ=Asia/Shanghai -e JAVSP_WEB_TIMEZONE=Asia/Shanghai \
  -e JAVSP_FNOS_BRIDGE_ENABLED=true \
  -e JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE=true \
  -e JAVSP_FNOS_MEDIA_DIRS=/video \
  -e JAVSP_FNOS_PATH_MAP='/video=/vol1/1000/飞牛影视/11' \
  -e JAVSP_FNOS_TRIM_DB=/trim/db/trimmedia.db \
  -e JAVSP_FNOS_TRIM_IMG_DIR=/trim/img \
  -e JAVSP_FNOS_CRON='5 2 * * *' \
  -v ./data:/app/data \
  -v /vol1/1000/飞牛影视/11:/video \
  -v /usr/local/apps/@appdata/trim.media/database:/trim/db \
  -v /vol2/trim.media/img:/trim/img \
  --device /dev/dri/renderD128 \
  ghcr.io/cruz0407/javsp-web-fnos@sha256:<PREVIEW_FULL_DIGEST>
```

说明：`8095`（browser bridge）与 `5900`（x11vnc）只在容器内环回，不对外发布；noVNC 静态与 websocket 仍经 Go 的 `8090 /google-browser/...` 与 `/api/manual-browser/{id}/desktop` 提供。`--device /dev/dri/renderD128` 仅在宿主存在核显时加（镜像已含 `intel-media-va-driver`）。

部署后自检：

```sh
curl -fsS http://127.0.0.1:8090/health
curl -fsS http://127.0.0.1:8090/api/public-info
docker exec javsp-web-fnos-go-preview sh -c '
  test -e /tmp/.X11-unix/X99 && echo "Xvfb X99 ok"
  python3 /app/scripts/go_browser_bridge.py --probe 127.0.0.1:8095
  ps -eo pid,rss,comm,args --sort=-rss | head -12
'
```

### 3.3 回滚（固定回滚点：现 Python 镜像 `sha-04fade5`）

回滚点与完整步骤见 `docs/reports/189-rollback-drill.md`：`ghcr.io/cruz0407/javsp-web-fnos:sha-04fade5`，对应提交 `04fade5de96d961d301652082cab1c52135eae71`，digest 前缀 `sha256:1067376c…`，**切换前必须补全完整 digest 并写入记录，禁止用 `latest` 或 `go-preview-*` 以外标签回滚**。

```sh
set -eu
: "${PREVIEW_CONTAINER:=javsp-web-fnos-go-preview}"
: "${OLD_TAG:=ghcr.io/cruz0407/javsp-web-fnos:sha-04fade5}"
# 1) 在能访问 GHCR 的机器补全回滚 digest（核对 Revision=04fade5… 与前缀 sha256:1067376c）
docker buildx imagetools inspect "$OLD_TAG" | sed -n '1,20p'
OLD_FULL=$(docker buildx imagetools inspect "$OLD_TAG" --format '{{.Manifest.Digest}}')
printf 'ROLLBACK_IMAGE=%s@%s\n' "$OLD_TAG" "$OLD_FULL" | tee rollback-point.txt

# 2) 停写 + 备份（按 189-rollback-drill.md §3；停旧容器后 tar data/、保全 image-search.v1.sqlite3）
#    —— 若只是预览实例验证，可在独立数据副本上操作，避免影响生产 data/ 与 trim.media。

# 3) 切回 Python 镜像：把 compose/override 的 image 改回固定 digest
#    或直接用旧镜像启动（保留相同卷/环境）：
docker compose -f docker-compose.fnos.yml -f docker-compose.go-preview.override.yml down
# 编辑 override（或移除 override）使 image 指向：
#   ghcr.io/cruz0407/javsp-web-fnos@sha256:<OLD_FULL>
docker compose -f docker-compose.fnos.yml up -d
# 4) 回滚验证
curl -fsS http://127.0.0.1:8090/health
docker inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' \
  "$(docker compose -f docker-compose.fnos.yml ps -q javsp-web-fnos)"   # 期望 04fade5…
# 图搜：Go 预览镜像已写 v2 特征，回滚 Python 前必须恢复 v1 索引或删除
# data/image-search.sqlite3 让 Python 重建（见 docs/reports/189-image-search-v2-rebuild.md）。
```

回滚触发阈值沿用 `docs/reports/189-rollback-drill.md §2`（`/health` 连续 3 次非 200、核心接口 5xx >1%/5min、SQLite `integrity_check` 异常、飞牛同步写入异常、图搜持续异常等）。

---

## 4. NAS parity 清单（Go 预览镜像 ↔ 现 Python 镜像，逐族）

执行方式：在隔离数据副本（`data/` + 只读媒体目录）上用同一账号、同一配置、同一批影片，分别启动 Python 镜像（`sha-04fade5` 固定 digest）与 Go 预览镜像，逐族核对；字节级/视觉级/特征级可复用 `scripts/shadow_compare.py`（B5 交付），真机差异记录到本文附录/工单。图例：✅ 预期一致（B5 shadow 已过或 B1-B4 报告锁定） · ⚠️ 有已知降级/差异（见 §5） · 🧪 需真机/CI 实测确认。

| # | 路由/能力族 | 现 Python 行为 | Go 预览镜像行为（预期） | 状态 | 验证方法 |
| --- | --- | --- | --- | --- | --- |
| 1 | 认证/会话/用户（`/login`、`/api/login`、`/api/users*`、`/api/auth*`、session cookie、登录限流、受信代理） | FastAPI + 自研会话存储 | httpsrv A1 同契约（PBKDF2、cookie 名、CSRF/Origin 规则） | ✅ | 登录/登出/改密/删除用户/限流；`/api/tasks` 未登录 401 |
| 2 | `GET /health`、`/api/public-info` | `{status,version}`；版本 `1.1.43` | `{status:"ok",version}`；预览镜像 `version=go-preview`（release label） | ⚠️ 版本标签有意不同 | curl 对比，确认 `status=ok` |
| 3 | `GET /api/runtime` | `deployment=docker`（容器内）、`docker=true`、版本/时区/`ai_enabled` | 入口传 `--deployment docker`，`JAVSP_WEB_DOCKER=1` → 同 Python 的 `docker`；字段一致 | ✅ | 登录后 GET 对比 |
| 4 | 任务总览/列表/详情/selection/children（`/api/tasks...`、`overview`、`overview-groups`、`selection`） | A2 SQLite `tasks.db` + 派生 | `overview`/`overview-groups` 字节+ETag+304 一致（B5 shadow 通过）；已知辅助差异：`?view=all` 无 `limit` 时 Python 返回数组而 Go 返回 `{items,...}`；`selection` 键序不同；任务详情缺少现场 enrich 字段（`nfo_status`/`subtitle_files`/`preview_*`/`frames_*` 等） | ⚠️ | shadow `GET /api/tasks?view=overview` 字节；`view=all`+`limit=50`；`GET /api/tasks/{id}` 抽查字段 |
| 5 | 任务执行/扫描/缺口/重试/自动刮削计划（`POST /api/tasks`、`plan`、`retry-batch`、`scrape-status`、`auto-scrape-schedules*`、`download-auto-scrape-runs`） | Python 任务队列 + uvicorn | Go `tasks` Manager 子进程跑 `python -m javsp`（同一 vendor 爬虫/Python 依赖），SQLite `tasks.db` 同一 schema；auto-scrape tick 已实现（B1） | 🧪 | 在数据副本上 plan/start 一次 scan/gap；比任务记录、日志、输出文件、重启恢复 |
| 6 | 库/收藏/规则/路径映射（`/api/library/*`、`collection/rules`、`recompute`、`path-mappings`） | Python `library.py` + SQLite `library_films`/`film_collection` | 字节级 shadow 通过（含写路径 `PUT` 的 `tasks.db`/`data/*.json` 增量） | ✅ | shadow `collection`/`path-mappings`/`tasks/{id}/collection` |
| 7 | 图片读取与派生（封面/剧照/背景图/缩略图/原图、ETag/304、缺失封面 404 文案） | Pillow 12.3 + libwebp 1.6.0 | Go `imaging`（CatmullRom/JPEG 与 Pillow LANCZOS 允许 MAE≤3）；WebP 编码 cgo libwebp（与入镜像 libwebp 版本相关，CI Go stage 记录并跑 `TestWebPGoldenDigest`） | ✅（视觉级）/ 🧪 WebP 字节 | shadow `visual`：cover/fanart 派生尺寸/ETag/304/MAE；WebP 用例实机抽样 |
| 8 | 封面/剧照编辑与候选、Google 封面候选、上传、恢复、stills 抽帧、ffmpeg 设置/验证、playback、library delete/repair | Python 51 条 artwork 路由 + movie_copy/爬虫桥/媒体服务器 | 51 条全挂载；`Playback`/`Media` 已接 B4a 媒体服务器；已知降级：`Search`（封面爬虫桥）、`Copy`/`Translate`（movie_copy 桥）、`CoverBrowser`（`/cover/browser` WS）留 nil → 封面搜索后台写 `failed`+固定文案、`copy/fetch` 降级、`/cover/browser` 503；`/api/ffmpeg/settings` `/verify`、`preview/stills`、fanart 选择/保存等可用 | ⚠️ | 容器内 `GET/PUT /api/ffmpeg/settings`、`POST /api/ffmpeg/verify`、`preview`/`stills`、cover edit；记录降级文案与 Python 对照 |
| 9 | 图片搜索 v1/v2（`/api/image-search/status|query|images/{id}|rebuild|pause`） | Python 索引 `pixel-hash-v1` | Go `ImageIndex` 就绪，模型 `pixel-hash-v2`（预期升级，分数容差 0.05）；旧 v1 索引必须先 `POST /api/image-search/rebuild` 或移除旧 `data/image-search.sqlite3` | ⚠️模型升级（预期） | shadow `feature` 6 项；真机按 `189-image-search-v2-rebuild.md` 重建并比查询结果 |
| 10 | 飞牛同步桥（`/api/fnos-bridge/config|status|run|logs|history` + `JAVSP_FNOS_*` 定时/自动同步） | Python `fnos_bridge` 管理器 + 直接写 `trimmedia.db`/NFO/图片/字幕 | A3 `fnos` Go 移植：同设置文件 `data/fnos_bridge.json`、同 `trimmedia.db`/图片目录/路径映射语义、同 cron 调度；已知差异：`config/status` 响应形状简化（见 §5）、`subtitles.py` 未移植（`SubtitlesHook=nil`，同步跳过字幕注册阶段） | ⚠️ | 隔离副本上跑一次 `POST /api/fnos-bridge/run` + `GET /status|logs|history`；比对 `fnos_sync_state.db`、写入的 NFO/图片（不碰生产 trim.media） |
| 11 | 飞牛数据库编辑器/海报（`/api/fnos-bridge/database/{tables,rows,record,delete-preview}`、`poster/{status,refresh}`） | Python `fnos_database`/`fnos_database_delete`/`fnos_bridge` | Go `fnosdb` 8 条路由；读路径 `tables`/`rows`/`record`/`delete-preview` 字节级 shadow 通过；写入前自动备份语义保留 | ✅（读）/ 🧪写 | shadow trimmedia 读写 + 真机副本 `delete-preview` |
| 12 | 路径浏览/历史/预设（`/api/path/*`、`/api/path-history`、`/api/presets*`） | Python `path_browse`/`presets`（tkinter 原生选择仅非容器桌面） | 容器内 `/api/path/browse` 200 列 `/`、`/api/path/select*` 400 容器提示；`/api/presets` YAML `form_text` 序列化风格差异（语义等价） | ⚠️ YAML 文本差异 | shadow `path-mappings`/`presets`；`/api/path/options` |
| 13 | 下载器/qBittorrent/媒体服务器（`/api/downloaders*`、`/api/downloads*`、`/api/qbittorrent*`、`/api/media-servers*`） | Python 下载器与 qB 客户端、Emby/Jellyfin 客户端 | B4a 20 条路由实现；已知降级：qB 下载管理缺后台轮询 worker（`downloads` 读快照缓存，未配置下载器为空）；`media-*` 的元数据/文案保存返回 400（写回 Emby 未移植）；媒体服务器已配置时详情/图片/播放/seek 可用 | ⚠️ | API 冒烟：CRUD、测试连接、设置脱敏（无密码回显）；有配置时列库/播放 |
| 14 | AI 对话/技能/工具/Profile（`/api/ai/*` 13 条 + `/api/profile*` 4 条） | Python `ai_router`/`ai_tools`/`profile` | B4b 实现：对话/技能 CRUD/SSE/设置/测试可用；已知降级：`aichat.Deps.Tools=nil`（StartTask/UpdateMetadata/TestCrawler/Lookup 走内置只读降级），`/api/ai/test-search` 无搜索后端 400 | ⚠️ | 对话/技能 CRUD/SSE；工具调用观察降级响应 |
| 15 | 发现/榜单/订阅/验证中心/manual browser（`/api/discovery*`、`/api/subscriptions*`、`/api/discovery/rankings/verification*`、`/api/manual-browser*`、`/api/channel-health*`、`/api/cookiecloud*`、`/api/crawler-config*`） | Python `discovery`/`discovery_api`/`flaresolverr` + `browser_manager` | 10 个榜单源（含 5 个 `javranking_*` provider）；验证中心通过 A4 `ScopeManager`→bridge→Python `browser_manager`（UC/selenium 保留）；已知：`app/verify` 的 `scopeSession` scope 名匹配缺口（§1.2）、`subscriptions` 的 actor 目录/`POST /api/subscriptions` actor 502（JavDB WebCatalog 未移植）、`/api/ai/test-search` 依赖外网、`javranking` 月度目录首次需联网 | ⚠️ | 榜单读取（javdb/fc2/more_hot/javlibrary/javranking 各 1 次）、验证中心启动→桌面若可交互（需改 scope 后自动回填）、`/api/manual-browser` 会话列表、CookieCloud 配置/同步 |
| 16 | 渠道健康（`/api/channel-health*`、`probeChannels`） | Python `source_health` + `health_probe.py` 子进程 | A4 `HealthService` + `RunHealthProbe` 调 `python3 -m javsp_web.health_probe`（镜像已备 Python 依赖与 `PYTHONPATH=/app`）；熔断/半开/跳过文件同契约 | 🧪 | 在副本上 `POST /api/channel-health/probe` 选单源，核对 `channel-health.json`/`channel-health-skip.json` 与 `JAVSP_HEALTH` 输出 |
| 17 | 更新（`/api/update*`） | Python `app_supervisor` 代码级更新 + 镜像更新检查 | B1 `updater`/`app_update` 路由已挂；Go 预览镜像**不设** `JAVSP_WEB_APP_SUPERVISOR=1`，故代码级应用更新关闭（`/api/update/apply` 返回容器外/不可用语义），只做镜像级更新检查 | ⚠️（预览有意关闭代码级更新） | `GET /api/update`、`POST /api/update/check`（联网非 gating） |
| 18 | 静态前端/next/noVNC/SPA | `javsp_web/web` + `assets/next` + `/google-browser/vnc.html` | Go `httpsrv` 同 `WebDir`/`NoVncDir`；next 构建产物同源；`GET /google-browser/vnc.html` 200 | ✅ | 浏览器打开 `/`、`/next`、`/login`、`/google-browser/vnc.html`；确认无 `/app/frontend` 与 node |
| 19 | 数据与卷向后兼容（`data/`、SQLite `tasks.db`/`media_index.db`/`fnos_sync_state.db`/`trimmedia.db`、`data/*.json`） | Python 读写 | Go 同一 schema/文件名；`shadow_compare.py` 写路径与落盘副作用已验证；真实 NAS 数据需按 `189-rollback-drill.md §4` 做副本兼容验证（含回滚 Python 的反向验证） | 🧪 | 停写备份 → 副本上 Go 读写 → 旧 Python 反向启动读同一副本；`PRAGMA integrity_check; foreign_key_check;` |

---

## 5. 已知差异/缺口汇总（供协调者 triage；B7 不改 Go 包逻辑）

1. **Bridge session `scope` 与 Go `rec.Scope` 不匹配**（§1.2）：需阶段 C 在 Go `HTTPBrowserBackend.Start` 请求体加 `scope`（Go 侧 2 行）后完全消除；当前不影响人工浏览器会话执行、取消、桌面 noVNC 与自动验证的 `Result` 完成判断，但验证记录回填 `session_id/phase/viewable/needs_interaction` 与分页"再次要求人工验证"提前终止缺失。
2. **A5/B5 已记录的响应形状差异**：`GET /api/tasks?view=all`（无 `limit`）Go 返回对象 vs Python 数组；`/api/tasks/{id}` 详情 enrich 字段差异；`/api/tasks/selection` 键序；`/api/presets` `form_text` YAML 风格；`/api/fnos-bridge/config|status` 简化形状（`preflight`/`status` 字段集不同）。B5 报告 §2.4 有逐项明细。
3. **wire §4.2 已记录的降级路由**：`POST /api/path/select(-multi)` 容器内 400（原生选择器不适用）；`SubtitlesHook=nil`（fnOS 字幕注册跳过）；qB 下载管理无后台轮询 worker；`/api/tasks/{id}/cover/browser` WS 503；`media-*` 元数据/文案保存 400；封面爬虫/文案/翻译协作者 nil；`aichat.Deps.Tools=nil` 只读降级；`/api/ai/test-search` 400；`/api/subscriptions` actor 目录 502。
4. **图搜模型**：Go `pixel-hash-v2` vs Python `pixel-hash-v1`；切回 Python 前必须恢复 v1 索引或删除重建（`189-image-search-v2-rebuild.md`）。
5. **预览镜像的代码级应用更新关闭**：不设 `JAVSP_WEB_APP_SUPERVISOR=1`；升级通过替换镜像 digest 完成（预览镜像本身也不存在 `app_supervisor` 入口）；`/api/update/check` 仍可查询 GitHub 最新版本。
6. **bridge 回调 Go 探测令牌的 TLS 边界**：单 TLS（`JAVSP_WEB_TLS_CERTFILE` 且无 `JAVSP_WEB_TLS_PORT`）时 Go 主端口为 HTTPS；若证书为自签/不被系统 CA 信任，bridge 的 `scope close` 探测返回"不可达"→ 不主动关闭 Python scope，会话最多在 Go 授予的 timeout 到期后自行结束（无跨 scope 误杀）；普通 HTTP 与 dual-TLS 主 HTTP 端口不受影响。真机 TLS 场景可在后续让 Go 在 `CloseScope` 请求中直接带上失效 token 列表，或配置受信 CA。
7. **本机无 Docker**：镜像未在本地构建；`Dockerfile.go`、entrypoint、bridge 的确定性本地检查见 §8，完整镜像构建/烟测结果以 CI `go-preview` job 首次运行日志与 Step Summary 为准。
8. **CI 工作流既有长行**：`.github/workflows/docker-fnos.yml` 原有 `build` job 中 63 处 >80 列历史行按 B5 决定未改；本次新增行全部 ≤80 列（`git diff` 新增行校验为空），并已将工作副本规范为 LF。

---

## 6. 与现 Python 镜像的体积/内存对比方法

### 6.1 对比对象与记录模板

- 基线（Python 回滚点）：`ghcr.io/cruz0407/javsp-web-fnos:sha-04fade5`（切换前固定完整 digest）。
- 候选（Go 预览）：`ghcr.io/cruz0407/javsp-web-fnos:go-preview-<shortsha>`（用 §3.1 的 digest）。
- 每次记录到维护窗口日志：镜像 tag+digest+`org.opencontainers.image.revision`、`Size`、层数与每层大小、空闲/负载 RSS/CPU、启动到 `/health` 时间、OOM 状态。

### 6.2 镜像体积

```sh
set -eu
OLD=ghcr.io/cruz0407/javsp-web-fnos@sha256:<OLD_FULL>
NEW=ghcr.io/cruz0407/javsp-web-fnos@sha256:<PREVIEW_FULL>
for ref in "$OLD" "$NEW"; do
  docker pull "$ref"
  echo "== $ref"
  docker image inspect "$ref" --format 'Size={{.Size}} Layers={{len .RootFS.Layers}}'
  docker history --no-trunc --format '{{.Size}} {{.CreatedBy}}' "$ref" | cut -c1-220
  # 镜像内占用 Top 热点（/app、Python site-packages、chromium、novnc、ffmpeg 库）
  docker run --rm --entrypoint sh "$ref" -ec '
    du -xhd1 /app /usr/share/novnc /usr/lib/chromium 2>/dev/null | sort -h | tail -15
    du -xhd1 /usr/local/lib/python3.12/site-packages 2>/dev/null | sort -h | tail -15
  ' | tee -a size-compare.txt
done
```

判定口径：Go 镜像增加约 25–30 MB Go 二进制（`-s -w` 后实测Linux amd64 约 25 MB），同时移除 `fastapi`/`uvicorn`/`pystray`/`opentelemetry-api`/`python-multipart` 及其依赖；记录 `Size` 差值与层明细，若体积异常（例如多出不应有的构建缓存/前端源）先修 `Dockerfile.go` 再看功能。CI 的 `go-preview` 已把 `Size` 与 `docker history` 写入 Step Summary。

### 6.3 运行时内存/CPU/启动

两镜像用**同一数据副本、同一配置、同一端口隔离**（不同时间跑，避免相互干扰）：

```sh
# 1) 启动到 /health 就绪耗时
python3 - <<'PY'
import time, urllib.request
start = time.time()
while time.time() - start < 120:
    try:
        urllib.request.urlopen('http://127.0.0.1:8090/health', timeout=1); break
    except Exception: time.sleep(0.1)
print(f'ready_in={time.time()-start:.2f}s')
PY
# 2) 空闲基线：就绪后等 60s，采样 10 次（1s 间隔）
for i in $(seq 1 10); do
  docker stats --no-stream --format '{{.Name}} {{.CPUPerc}} {{.MemUsage}}' "$C"
  sleep 1
done
docker exec "$C" sh -c 'cat /sys/fs/cgroup/memory.current; cat /sys/fs/cgroup/memory.peak 2>/dev/null || true'
docker exec "$C" ps -eo pid,ppid,rss,pcpu,comm,args --sort=-rss | head -15
# 3) 负载场景（每个场景单独记录，每次前后各采样）
#    A. 登录 + GET /api/tasks?view=overview ×20（curl -w 记录 p95）
#    B. GET /api/image-search/status + POST /api/image-search/query（同一测试图）
#    C. 人工验证：启动一次 verify → 等待 session waiting（此时统计 Go + bridge + Xvfb + Chromium RSS）
#    D. 一个 scan/gap 任务（Python 子进程 RSS 单列：ps 的 args 含 `-m javsp`）
# 4) 内存上限与 OOM
docker run --rm --memory=2g ...  # 用同一上限跑空闲+A/B/C 场景
docker inspect --format 'OOMKilled={{.State.OOMKilled}}' "$C"
```

对比要点：Go 主进程 RSS vs Python `uvicorn` 主进程 RSS；bridge 进程只承载浏览器会话，空闲时 RSS 应接近 Python 的 browser 模块常驻；`python -m javsp` 爬虫子进程两镜像相同，不作为差异项；Chromium/Xvfb/x11vnc 两镜像相同，单独列出。CPU 以 `docker stats` 的 `CPUPerc` 与 `/api/tasks?view=overview` 的 `curl -w '%{time_total}'` p95 对比。判定：启动 ≤ 现镜像 + 10s、空闲 RSS 不高于现镜像、2g 限额下无 OOM、核心接口 p95 不劣于现镜像（参考 `docs/reports/docker-image-size-20261209.md` 与 `189-rollback-drill.md §2` 的阈值）。

---

## 7. 本机验证记录（无 Docker）

| 检查 | 命令 | 结果 |
| --- | --- | --- |
| Go vet | `cd go && go vet ./...` | 通过，无输出 |
| Go build（本机 / Linux 交叉） | `go build -trimpath -buildvcs=false`；`GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build` | 通过（约 26 MB / 25 MB）；CGO libwebp 链接在 CI `go` stage / `go-preview` build 验证 |
| Go 主进程启动（本机 Windows，无 Docker） | 空数据目录 + `--web-dir javsp_web/web --vendor-dir vendor/JavSP --deployment docker --no-scheduler`，监听 `127.0.0.1:18110` | 约 1s 就绪：`GET /health` → `{"status":"ok","version":"1.1.43"}`；`GET /api/public-info` → `{"name":"JavSP WEB","version":"1.1.43"}`；验证了入口 flag 组合与静态/数据目录布局可用 |
| bridge 契约自测 | `python scripts/go_browser_bridge.py --self-test` | `go_browser_bridge self-test ok`（`/health`、`/internal/browser/sessions`、`/scopes/close`、缺失 job 404） |
| bridge 探测 CLI | `python scripts/go_browser_bridge.py --probe 127.0.0.1:18099`（无监听） | 输出连接失败并退出 1；监听时输出 `{"status":"ok",...}` 且退出 0（CI 启动烟测用同一命令在容器内探测 `127.0.0.1:8095`） |
| bridge 实机监听/优雅日志 | 启动于 `127.0.0.1:18099`，HTTP `GET /health` → `{"status":"ok","service":"javsp-browser-bridge","sessions":0}`；`GET /internal/browser/sessions` → `{"sessions":[]}`；`POST /scopes/close` → `{"ok":true}` | 通过（Windows 下 `terminate()` 为强制终止，Linux 走 SIGTERM 优雅关闭） |
| sidecar 依赖裁剪验证 | 屏蔽 `fastapi/uvicorn/pystray/starlette/opentelemetry/multipart` 后 `import javsp_web.browser_manager, health_probe, source_health, discovery` | 全部成功；`requirements.txt` 过滤后 5 条 web-only 行被移除，pydantic 由 `confz`/`pydantic-extra-types` 保留 |
| entrypoint 语法 | `sh -n docker-entrypoint-go.sh` | 通过 |
| 工作流解析 | `yaml.safe_load`：jobs=`go,go-preview,build`；push branches 含 `cruz0407/189-go-dev`；`build` if 排除 `dev` 与预览分支；`go-preview` if 仅在预览分支/dispatch 触发 | 通过 |
| Dockerfile HEALTHCHECK | 提取 JSON 数组并用 Python `compile()` | 3 参数、语法通过；hadolint 仅剩与 `./Dockerfile` 同模式的 DL3008/DL3003 提示 |
| `requirements.txt` 过滤规则 | `grep -Ev '^(fastapi|uvicorn|pystray|opentelemetry-api|python-multipart)([<>=!~\[;]|$)' requirements.txt` | 移除 5 条 web-only 依赖，保留 20 条依赖（+2 条注释） |

**未在本机执行**：`docker build -f Dockerfile.go`、`docker run` 启动烟测、`docker push`、NAS 真机 parity/回滚演练——全部依赖 Docker/CI/GHCR/NAS，按 §3 由 CI `go-preview` job 与协调者+业主在维护窗口执行；首次 CI 结果（digest、Size、烟测输出）需回填到本报告与 `docs/reports/189-b5-validation-gates.md` 的后续记录中。

---

## 8. 后续与准入

1. 推 `cruz0407/189-go-dev`（或手动 dispatch）触发 `go` + `go-preview`，确认：`go-preview` 成功推送 `go-preview-<shortsha>`、digest 落 artifact/Step Summary、容器烟测（Go `/health`、bridge `/health`、Xvfb X99、无 fastapi）通过；`build` job 在预览分支被跳过；`main`/tag 流程保持原样。
2. 按 §4 在隔离数据副本执行 NAS parity 清单，重点先验证：扫描/任务族（5）、fnos 同步与数据库族（10/11）、图搜 v2（9）、人工验证/桌面（15）、渠道健康（16）；逐项记录与 Python 基线的差异和是否 gating。
3. 阶段 C 切换前完成：bridge `scope` 契约补齐（§5 第 1 项）、A5/B5 响应形状差异 triage、图搜 v2 重建、`189-rollback-drill.md` 全流程演练与回滚点完整 digest 固定；切换后仍以 `sha-04fade5`/完整 digest 为回滚点。