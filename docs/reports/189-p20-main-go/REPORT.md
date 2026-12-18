# 189 · P20 main 已是半 Go（976f42bf）——main 的 CI 构建/发布半 Go 生产镜像

- 基线：`origin/main` @ `976f42bf`（原 go 分支内容；PY 最终版保留在 `py-final` @ `baf16014`，未触碰）
- 分支：`cruz0407/189-p20-main-go`
- 结论：main push（及 `v*` tag）现在构建/发布 **`Dockerfile.go`** 的生产镜像，标签沿用 main 生产约定（`latest` + `sha-<short7>`，tag push 追加 `v*`）；Python `Dockerfile` 的 build job 在 main / `v*` 上不再运行、也不再推送任何标签；go tests（cgo libwebp + P19 指纹门）保留，并新增 `go-prod` job 的镜像内容/入口/标签/健康检查/VAAPI verify/data 目录兼容断言。一次「main 式」构建已在分支上通过 `workflow_dispatch` 验证成功（run 50372645960）。
- 判定：**可安全 merge main**（见 §5）。

## 1. workflow 改动点（`.github/workflows/docker-fnos.yml`）

| 项 | 改前 | 改后 |
| --- | --- | --- |
| `on.push.branches` | `[main, dev, 189-go-dev, 189-p7-imgbase, 189-p8-discovery, 189-p17-browser, 189-p19-missav]` | 追加 `cruz0407/189-p20-main-go`（分支验证只跑 `go` job，见下） |
| `go` job | Go tests (cgo libwebp, go vet/test/GOOS=linux 构建, P19 uTLS 指纹门) | **未改**；成为 `go-prod` 的 `needs` 依赖 → main 口径下 go 不绿就不发镜像 |
| `go-prod`（新增） | — | `if: ref == refs/heads/main \|\| startsWith(ref,'refs/tags/v') \|\| event_name == 'workflow_dispatch'`；`needs: go`；构建 `Dockerfile.go` + 全套断言 + 推送 |
| `go-preview` | `if: <4 个预览分支> \|\| workflow_dispatch`，推 `go-preview-<short7>` | 条件去掉 `workflow_dispatch`（dispatch 现在是 main 式生产验证路径，归 `go-prod`）；预览分支与 `go-preview-<short7>` 标签逻辑未变 |
| `build`（PY `Dockerfile`） | `if: (ref != dev && != go-dev && != p7-imgbase) \|\| workflow_dispatch`；main/tag 上 `Push verified container` 推 `latest` + `sha-*` | `if:` 改为 `ref != main && !startsWith(ref,'refs/tags/v') && ref != dev/go-dev/p7-imgbase/189-p20-main-go`；**删除 `Push verified container` 步骤**；其余 PY 验收/回归步骤原样保留（分支回归用，不再发布任何标签） |

### 1.1 `go-prod` job 的步骤（顺序即门禁顺序）

1. `Assert Go runtime base matches production Dockerfile`：`Dockerfile` 的 `AS javsp` 基础镜像 == `Dockerfile.go` 的 `AS runtime` 基础镜像（当前都 `python:3.12-slim` → trixie），且 `golang:1.24-trixie`（go-build）与运行阶段 `VERSION_CODENAME` 一致；写 `PROD_CODENAME` 供第 5 步。
2. `Extract production image metadata`：`docker/metadata-action@v5`，`images: ghcr.io/${{ github.repository }}`，`tags:` `type=raw,value=latest,enable={{is_default_branch}}` + `type=ref,event=tag` + `type=sha` —— **与原 PY build job 的 meta 步骤逐行相同**，所以标签约定不变：main push → `latest` + `sha-<short7>`；`v*` tag push → `v<tag>` + `sha-<short7>`。
3. `Build Go production image`：`file: Dockerfile.go`、`platforms: linux/amd64`、`load: true`、`tags: javsp-go-prod:verify`、`labels: meta.outputs.labels`、`build-args: JAVSP_WEB_RELEASE_LABEL=fnos-bridge` + `JAVSP_WEB_RELEASE_COMMIT=<sha>`（与 PY 生产镜像同 label，`/api/public-info` 的 `version` 与 PY 生产镜像一致）、GHA cache scope `javsp-go-prod`（`cache-from` 复用 `javsp-go-preview` 预热）。
4. `Assert production image contents and entrypoint contract`：`/app/javsp-go` 可执行且 `-h` 可跑；`/app/docker-entrypoint-go.sh` 存在、可执行、`#!/bin/sh`、含 `exec "$app_dir/javsp-go"` 与 `go_browser_bridge.py`；`/app/javsp-go-cfprobe` 可执行；`/app/javsp_web/web/assets/next/app.js` 非空且无 `/app/frontend`；`/app/data`、`/app/vendor/JavSP`、`/app/scripts`、`/app/VERSION`、`/usr/share/novnc` 均在；chromium/chromedriver/ffmpeg/ffprobe、`ffmpeg -hwaccels` 含 `vaapi`、`ldd /app/javsp-go` 无 `not found`、`go_browser_bridge.py --self-test`、`import javsp_web.health_probe`、`import selenium, undetected_chromedriver`、`! import fastapi`（sidecar 过滤语义）。
5. `Assert production image metadata contract`：`Cmd == ["/app/docker-entrypoint-go.sh"]`、无覆盖 `Entrypoint`、`ExposedPorts` 8090/8091、`Volumes` `/app/data` + `/video`、`Healthcheck` 存在、`JAVSP_WEB_DATA_DIR=/app/data`、`JAVSP_WEB_PORT=8090`、`JAVSP_BROWSER_BRIDGE_PORT=8095`、`org.opencontainers.image.revision == github.sha`。
6. `Assert production image cfprobe fingerprint parity (P19 gate)`：镜像内 `/app/javsp-go-cfprobe -fingerprint` 必须报 `Firefox-120` / `alpn=["http/1.1"]` / `fingerprint=9fef75b0430808a99d1044428b36ba72` / 无 ML-KEM 混合组 —— 与 go job 的指纹门同值，保证镜像里编进去的 uTLS 传输与 CI 门是同一份。
7. `Verify production VAAPI probe and /api/ffmpeg/verify parity`：`scripts/verify_preview_vaapi.py --expected-codename $PROD_CODENAME`（有 `/dev/dri/renderD128` 时加 `--require-hardware`），语义与 go-preview 完全相同。
8. `Smoke production runtime and PY data dir compatibility`：用**Python 生产时代的 data 目录**（`scripts/next_go_preview_fixture.py` 写出的 `tasks.json` + media）挂 `/app/data` 启动容器 → 120s 内 `/health` ok；记录 `GET /health`、`GET /api/public-info`、bridge `/health`、`/tmp/.X11-unix/X99`；再断言 `tasks.db` 已建、`tasks.pre-sqlite.json` 备份与源 `tasks.json` 逐字节等价、sqlite `tasks` 表含 `preview-real`。
9. `Log in to GHCR` → `Push Go production image`：逐个 tag 做 `case` 守卫（`latest` 仅允许 `refs/heads/main`；允许 `sha-*`、`v*`；其它一律 `refusing unexpected tag` 退出）→ `docker tag` + `docker push`。
10. `Record Go production digest and size` + `Upload Go production digest`：`buildx imagetools inspect` 取权威 digest、`docker image inspect` 取大小、`docker history` 记层，写 Step Summary 与 artifact `go-prod-image/go-prod-digest.txt`（内容 `<tag>@sha256:...`，每行一个 tag）。

### 1.2 保留的门禁

- `go` job 全量保留：libwebp-dev 1.6.0/发行版默认 + `pkg-config` 记录、`go vet`、`go test ./...`（含 `TestWebPGoldenDigest`）、`GOOS=linux CGO_ENABLED=1` 构建、P19 `cfprobe -fingerprint` 指纹门。
- `go-preview`（预览分支）全部烟测/断言保留，标签仍是 `go-preview-<short7>`，`latest`/生产标签照旧不碰。
- PY `build` job 的全部 Python 验收步骤保留（Sakura Host API 18、frontend typecheck/browser、manual acceptance、cookie e2e、升级回滚演练、容器内 pytest 批次），只是不再推送镜像。

## 2. Dockerfile.go 生产镜像核查（第 2 条）

未改任何构建逻辑与产物布局，只更新了已过期的头部注释（"preview image" → 生产镜像），并在 `docker-entrypoint-go.sh` 同步注释。核查结论：

| 生产镜像要求 | 现状 | 证据 |
| --- | --- | --- |
| entrypoint | `CMD ["/app/docker-entrypoint-go.sh"]`，无 `Entrypoint`；脚本 `#!/bin/sh` + `set -eu`，`update-ca-certificates`（root）→ `cd /app` → 桌面 supervisor（Xvfb/x11vnc，含崩溃重生 + 单 owner flock）→ `scripts/go_browser_bridge.py` → 等 X99 / `javsp_xdesktop` 控制 socket / bridge `/health` → `exec /app/javsp-go --data-dir … --web-dir … --vendor-dir … --novnc-dir /usr/share/novnc --python … --deployment docker` | go-prod 第 4/5 步断言通过 |
| frontend | `next-build`（`node:22-bookworm-slim`，`npm ci` + `npm run build`）→ 覆盖 `javsp_web/web/assets/next`；运行镜像无 node、无 `/app/frontend` | 第 4 步断言通过（`app.js` 963 kB 层） |
| `/app/javsp-go` | go-build（`golang:1.24-trixie`，`libwebp-dev`，`CGO_ENABLED=1`，`-trimpath -buildvcs=false -ldflags='-s -w'`）→ `/app/javsp-go` 26.5 MB；`ldd` 全部可解析（libwebp.so.7 + glibc 与运行阶段同为 trixie） | 第 4/7 步断言通过；`#VAAPI pkg_libwebp7 1.5.0-0.1`、`go_binary_ldd 6 libs, unresolved=0` |
| sidecar 文件 | Python sidecar 依赖按 `requirements-sidecar` 过滤（去 fastapi/uvicorn/pystray/opentelemetry-api/python-multipart），保留 selenium/UC/Pillow/lxml/requests/cloudscraper/confz 等；`/app/scripts`、`/app/javsp_web/{*.py,fnos_bridge,skills,web}`、`/app/vendor/JavSP`；`import fastapi` 必须失败 | 第 4 步断言通过 |
| 标签 | `org.opencontainers.image.{revision,version,source,title,description}` 来自 meta（main：`version=latest`；dispatch/分支：`version=sha-<short7>`）；`JAVSP_WEB_RELEASE_LABEL=fnos-bridge` + `COMMIT=<sha>` 与 PY 生产镜像一致 | 第 5 步断言通过；`/api/public-info` 返回 `version=fnos-bridge`、`/health` 返回 `version=1.1.43` |
| 健康检查 | `HEALTHCHECK --interval=30s --timeout=6s --start-period=60s --retries=3` 同时探 Go `JAVSP_WEB_PORT/health` 与 bridge `JAVSP_BROWSER_BRIDGE_PORT/health`（两者都 `status=ok` 才 healthy）；`EXPOSE 8090 8091`、`VOLUME ["/app/data","/video"]` | 第 5 步断言通过（有 Healthcheck/ExposedPorts/Volumes） |
| 与 py-final 生产镜像行为对齐 | 同一 `python:3.12-slim` 运行基（trixie）+ 同一 apt 层（ffmpeg 7.1.6 / intel-media-va-driver 25.2.3 / libva2 / fonts-noto-cjk / chromium+chromedriver / x11vnc / xvfb / novnc 解包 / 同一 Dpkg 排除项）；`/app` 布局与 `docker-entrypoint.sh` 的进程归属一致（桌面 supervisor + 会话桥 + 应用进程） | 第 1、7 步断言通过（`#VAAPI result ok`） |
| data 目录兼容 | 两侧同用 `/app/data` 与冻结文件名（`config.yml` / `users.json` / `tasks.json` / `presets.json` …，Go 侧常量见 `go/internal/tasks/jsonstore.go`）；Go 首启把 `tasks.json` 迁入 `tasks.db`（WAL/sqlite），并写 `tasks.pre-sqlite.json` 备份、保留原 `tasks.json`；`JAVSP_WEB_DATA_DIR=/app/data`、`JAVSP_VENDOR_DIR=/app/vendor/JavSP` 同上 | 第 8 步断言通过（见 §3） |

说明：`Dockerfile.go` 未改 `JAVSP_WEB_BROWSER` 开关语义；`release`/`release-nobrowser`/`sakura-compat` 目标与 3.10 插件运行时只属于 PY `Dockerfile`（py-final 保留），Go 生产镜像不需要。

## 3. 验证

### 3.1 静态检查（本机）

- `python -c "yaml.safe_load(...)"`：YAML 可解析，4 个 job（`go` / `go-prod` / `go-preview` / `build`），步骤数 8 / 13 / 16 / 32。
- `actionlint v1.7.7`（GitHub Actions 官方语义级 linter，含 shellcheck 关闭模式）：`.github/workflows/docker-fnos.yml` **零 error 零 warning**。
- 抽出全部 53 段脚本（`run:` 块 + 内嵌 `<<'SH'`/`<<'PY'` heredoc）：`bash -n` / `sh -n` / `ast.parse` 全部通过。

### 3.2 CI「main 式」构建验证（run 50372645960）

- 触发：`gh workflow run docker-fnos.yml --ref cruz0407/189-p20-main-go`（`workflow_dispatch` → `go-prod` 的 main 分支条件命中）。
- run：https://github.com/cruz0407/javsp-web-fnos/actions/runs/50372645960 （head `d3c834a5`，branch `cruz0407/189-p20-main-go`）
- job 结果：`Go tests (cgo libwebp)` **success**；`Go production image (Dockerfile.go)` **success**（14 步全绿）；`Go preview image (Dockerfile.go)` **skipped**；`build` **skipped** —— 即 main 口径下只有 go tests + Go 生产构建，PY build 不再运行/发布。
- 产出的镜像与标签：
  - tag：`ghcr.io/cruz0407/javsp-web-fnos:sha-d3c834a`
  - digest：`sha256:42ca954e410305e73e5d0ecc8732acae6164546c51bcff63481b1ffea3f67a36`
  - size：499 790 805 bytes（linux/amd64，≈476.6 MiB）
  - meta 输出的完整 tag 列表只有 `sha-d3c834a`（`is_default_branch=false` → **未产生 `latest`**，本次验证未触碰生产 `latest`；main push 时会多出 `latest`）。
- 镜像内容确认（Step 4/5/6 断言 + 层清单）：
  - `26.5MB COPY /out/javsp-go /app/javsp-go`、`8.21MB COPY /out/javsp-go-cfprobe /app/javsp-go-cfprobe`、`16.4kB COPY docker-entrypoint-go.sh ./`、`963kB … assets/next`、`CMD ["/app/docker-entrypoint-go.sh"]`、`HEALTHCHECK …`、`VOLUME [/app/data /video]`、`EXPOSE [8090/tcp 8091/tcp]`；
  - `production image metadata OK sha-d3c834a d3c834a50b6c909a45d9c5d1cb28d9f8cce0426e`；
  - `production image cfprobe fingerprint OK: 0x0303,0x1301-…-0xfe0d,0x001d-0x0017-0x0018-0x0019-0x0100-0x0101,0`（Firefox-120 / h1 / 无 ML-KEM，与 P19 门同值）；
  - `#VAAPI result ok`：`base_codename ok got=trixie expected=trixie`、`ffmpeg_version 7.1.6-0+deb13u1`、`intel_media_va_driver 25.2.3+dfsg1-1`、`go_binary_ldd 6 libs, unresolved=0`、`go_endpoint_unavailable` 与 `python_verify_unavailable` 字段完全一致、模拟成功路径 `go_endpoint_simulated_success` 与 `python_verify_simulated_success` 字段一致。
- 运行时烟测（Step 8，PY 生产时代 data 目录）：
  - `GET /health -> {"status":"ok","version":"1.1.43"}`、`GET /api/public-info -> {"name":"JavSP WEB","version":"fnos-bridge"}`、`bridge /health -> {"status":"ok","service":"javsp-browser-bridge","sessions":0}`、`Xvfb X99 ok`；
  - `PY data dir parity OK: tasks.json -> ['preview-real']`（`tasks.db` 已建、`tasks.pre-sqlite.json` 与源 `tasks.json` 等价、原 `tasks.json` 保留）。
- 分支 push 路径（run 50372629908，同一 commit）：仅 `go` job 运行且 success，`go-prod` / `go-preview` / `build` 均未创建/跳过 —— 分支不发布镜像。

### 3.3 未覆盖/已知边界

- `v*` tag push 路径未实际触发（避免往仓库打真实发布 tag）；标签规则与 main 完全相同（同一 meta 步骤 + `type=ref,event=tag`），已在 §1.1 第 2 步与 §3.1 静态核对。
- 本机无 Docker，镜像构建/容器断言均在 GitHub runner 上完成。
- `latest` 由 main push 才写；本次分支 `workflow_dispatch` 只写了 `sha-d3c834a`（守卫代码路径：非 main ref 时 `latest` 直接 `refusing latest from <ref>` 退出）。
- `go-prod` 未重复 `go-preview` 的 Playwright/abrun 真实浏览器门（P17 Bug A/C）；那是预览分支 job 的职责，main 发布门保留 go tests + 内容/标签/VAAPI/data 断言（如需合并可后续加，代价是 main 每次发布多 ~6–8 分钟）。

## 4. 交付文件

- `.github/workflows/docker-fnos.yml`（新增 `go-prod`；调整 `go-preview.if`、`build.if`、`on.push.branches`；删除 PY 推送步骤）
- `Dockerfile.go`（仅头部注释：由"preview image"改为生产镜像说明，构建逻辑零改动）
- `docker-entrypoint-go.sh`（仅头部注释，脚本逻辑零改动）
- `docs/reports/189-p20-main-go/REPORT.md`（本报告）
- 未触碰 `py-final` 分支、未触碰 `Dockerfile` / `docker-entrypoint.sh` / `go/` / `javsp_web/` / `frontend/`

## 5. 是否可安全 merge main

**可以。** 依据：

1. merge 后 main 的 push 只会跑 `go`（门禁）+ `go-prod`（`Dockerfile.go` → `latest` + `sha-<short7>`）；`build`（PY）在 main/`v*` 上被 `if` 排除且已无推送步骤，不会再出现「PY 镜像覆盖 main 的 `latest`」。
2. 生产镜像的全部断言（基镜像一致、内容/入口、标签、健康检查、cfprobe 指纹、VAAPI verify 语义、PY data 目录迁移）在分支的 main 式 dispatch 构建里逐条通过。
3. `py-final` 分支自带一份未改动的 `docker-fnos.yml`，PY 生产构建/发布路径不受本改动影响。
4. 回滚成本低：revert 单个 workflow commit 即恢复「main 发 PY 镜像」的旧行为；已发布的 `sha-d3c834a`（Go）与旧 PY `latest` 并存，无覆盖。