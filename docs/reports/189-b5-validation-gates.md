# 189 阶段B·B5 验证闸门基建交付报告：CI Go stage + shadow 双跑 harness + 回滚演练程序

- 分支：`cruz0407/189-b5-stageB`（从 `cruz0407/189-go-dev@f24219c3` 建；**不合 `main`、不部署生产、未触碰 NAS/trim.media**）
- 工具链：Go 1.22.12（本机 Windows/amd64，无 cgo/libwebp；`go vet ./...`、`go build`、`GOOS=linux CGO_ENABLED=0 go build` 通过）、Python 3.12.10 / Pillow 12.3.0；Linux/cgo 的 `TestWebPGoldenDigest` 真实执行留给 CI。
- 交付文件：
  - `.github/workflows/docker-fnos.yml`：新增 `go` stage（dev 分支触发；main/tags/manual 保留完整 Python acceptance/镜像构建，不被破坏）
  - `scripts/shadow_compare.py`：Go/Python 同夹具 shadow 双跑 harness（字节/视觉/特征三级断言 + JSON 差异报告）
  - `docs/reports/189-rollback-drill.md`：回滚演练程序（固定上一 Python 镜像 digest、`data/` 向后兼容验证、切换/回滚命令、监控清单）
  - `docs/reports/189-image-search-v2-rebuild.md`：搜图 v2 索引重建步骤（真实数据/NAS 由协调者+业主执行）
  - 本报告

---

## 1. CI Go stage（`.github/workflows/docker-fnos.yml`）

### 1.1 触发与并存

- `on.push.branches` 增加 `dev`：`[main, dev]`；`tags: ["v*"]` 与 `workflow_dispatch` 保持。
- 新增独立 job **`go`**（`runs-on: ubuntu-latest`，`defaults.run.working-directory: go`）：
  1. `actions/checkout@v4`；
  2. `actions/setup-go@v5`，`go-version: '1.22'`，缓存 `go/go.sum`；
  3. 安装 `libwebp-dev`：先探测 apt 是否提供精确 `1.6.0`（`apt-cache madison libwebp-dev | grep '1\.6\.0'`），有则安装该版本；**不可得时安装发行版默认并记录实际版本**：
     - 把 `pkg-config --modversion libwebp` 与 `dpkg-query -W libwebp-dev/libwebp7/libwebp7t64` 写进 `$GITHUB_STEP_SUMMARY`；
     - 明确注明 golden 来源是 Pillow 12.3.0 / libwebp 1.6.0，若版本不同则由 golden 步骤报告 digest 差异；
  4. `CGO_ENABLED=1 go vet ./...`；
  5. `CGO_ENABLED=1 go test -count=1 ./...` —— 使 `go/internal/imaging.TestWebPGoldenDigest` **真实执行**（不再 SKIP）；
  6. `Record WebP golden digest output`（`if: always()`）：单独 `-run TestWebPGoldenDigest -v`，把退出码、实际 `pkg-config --modversion libwebp` 与最后 100 行测试输出写入 step summary，便于定位是版本漂移还是编码参数差异；
  7. `GOOS=linux CGO_ENABLED=1 GOARCH=amd64 go build -trimpath` 产出 `$RUNNER_TEMP/javsp-go-linux-amd64`，并 `ls -lh` / `file` 记录产物。
- **与既有 Python acceptance 并存不破坏**：
  - 原 `build` job（Docker 镜像、容器内 pytest/Playwright/Sakura/桌面验收/升级回滚/推送）**步骤未改**；
  - `build` job 增加条件 `if: github.ref != 'refs/heads/dev' || github.event_name == 'workflow_dispatch'`：`dev` 推送只跑 Go stage，`main`/`v*` tag/manual dispatch 仍跑完整既有流水线（推送条件仍只 `main`/`v*`）。
  - 风险提示：`go test ./...` 在有 cgo/libwebp 的 Linux 上首次真实跑 `TestWebPGoldenDigest`；若 runner 发行版 libwebp 不是 1.6.0 且编码字节不同，该步骤会给出实际版本 + digest diff 并失败（符合“记录实际版本与 golden 差异”的要求）。处理方式：在 runner 安装/构建 libwebp 1.6.0，或经确认后用对应 Pillow/libwebp 版本重新生成 `go/internal/imaging/testdata/webp_golden.json` 并记录来源版本，禁止改用其他编码器。

### 1.2 本机可验证部分

```text
cd go
go vet ./...                                     # 无输出
go test -count=1 ./...                           # 21 个包全部 ok；本机无 cgo → TestWebPGoldenDigest SKIP + stub 断言
go test -count=1 -run TestWebPGoldenDigest -v ./internal/imaging
--- SKIP: TestWebPGoldenDigest (0.00s)            # cgo libwebp unavailable in this environment
GOOS=linux CGO_ENABLED=0 go build -o /tmp/javsp-go-linux-check .   # 成功
```

工作流 YAML 通过 `yaml.safe_load` 解析，jobs 为 `['go', 'build']`；新增行满足仓库 yamllint 80 列规则（原有历史长行未改）。

---

## 2. shadow 双跑 harness（`scripts/shadow_compare.py`）

### 2.1 用法

```sh
# 从仓库根目录运行；未指定 --go-binary 时自动在 go/ 执行 go build
python scripts/shadow_compare.py --report /tmp/189-shadow-report.json
# 复用已构建的二进制并保留工作目录（夹具、服务日志、报告）
python scripts/shadow_compare.py \
  --go-binary /path/to/javsp-go \
  --work-dir /tmp/189-shadow --report /tmp/189-shadow-report.json
```

参数：`--repo-root`、`--go-binary`、`--python`、`--work-dir`、`--keep`、`--report`。退出码：**有 gating 断言失败返回 1**；harness 自身异常返回 2；全部 gating 通过返回 0（`gating_skip` 单列，不计失败）。运行环境需安装仓库 `requirements.txt`（Pillow/FastAPI/uvicorn 等）；若启动 harness 的解释器与 Python 服务不同，用 `--python` 指定（否则会明确提示缺少 Pillow）。

### 2.2 夹具与隔离

- 启动一次 Python 子进程用仓库自身模块构造确定性夹具（`fixture/data` + `fixture/media` + 共享只读 `trimmedia.db`）：
  - 媒体：`FIX-001`（poster.png 600×900、fanart.jpg 1280×720、extrafanart/1.jpg 与 2.jpg、NFO）、`FIX-002`（poster.jpg 800×538、fanart.jpg 1280×720）；
  - `tasks.db`：两部成功影片（含真实 `JAVSP_PROGRESS` metadata/output 日志事件、`library_films`/`film_added`/`film_collection` schema）；
  - `media_index.db`：一行 `media` 证据（使用真实 `media_index.fingerprint`）与 `files` 样例；
  - `fnos_sync_state.db`：`meta` + 一条 `entries`；
  - `trimmedia.db`：`item`/`person`/`item_person`/`item_tag`（含 `Alpha`/`Beta` 与关联行）；
  - `data/*.json`：`config.yml`（规范化为 LF 后重建默认预设）、`presets.json`、`users.json`（预置确定性 profile 字段避免惰性随机值）、`fnos_bridge.json`、`path-mappings.json`。
- 分别复制 `fixture/data` 到 `go-data/` 与 `py-data/`（两个服务各自独立数据目录），**媒体目录共用只读同一路径**：这样图片 `ETag = sha256(resolved:mtime_ns:size:spec:version)` 可直接逐字节比较。
- 并排启动：
  - Go：`javsp-go -data-dir go-data -web-dir javsp_web/web -vendor-dir vendor/JavSP -version <VERSION> -no-scheduler -no-task-workers`，`JAVSP_WEB_PORT` 随机空闲端口；
  - Python：`python -m uvicorn javsp_web.server:app --host 127.0.0.1 --port <random>`，`JAVSP_WEB_DATA_DIR=py-data`；
  - 清理 `JAVSP_*`/`PYTHONPATH` 环境，禁用飞牛调度与自动同步；两边 `admin/admin` 登录；等待 `/api/image-search/status` 双方 `ready`。
- 服务日志写 `go-server.log` / `py-server.log`；异常时报告附带日志尾部并清理子进程。

### 2.3 覆盖路径与分级断言（plan §10）

| 级别 | 断言口径 | 覆盖项 |
| --- | --- | --- |
| **字节级 `byte`** | 状态码、payload 字节、ETag、`Cache-Control`/`Content-Type`、`If-None-Match`→304 空响应；DB/JSON 副作用规范化后逐字节/结构比对 | `GET /health`、`/api/public-info`、`/api/config`；`GET /api/tasks?view=overview`（payload+ETag+304）；`GET /api/tasks/overview-groups?by=library|actress`（payload+ETag+304）；`GET /api/library/collection/rules`（写前/写后）；`GET /api/path-mappings`；原始封面/剧照/背景图（字节+ETag+304）；缺失封面 404 文案；trimmedia `tables`/`rows(item,person,item_person,搜索)`/`record`/`delete-preview`；写路径 `PUT /api/library/collection/rules`、`POST /api/library/collection/recompute`、`PUT /api/tasks/{id}/collection`、`PUT /api/path-mappings` 的响应与 `tasks.db`（`film_collection`）增量；`data/*.json`（`collection-rules.json`/`fnos_bridge.json`/`path-mappings.json`）落盘副作用；`media_index.db`、`fnos_sync_state.db`、`trimmedia.db` 全程无意外改动快照 |
| **视觉级 `visual`** | 状态/ETag/`Content-Type`/尺寸一致 + `If-None-Match`→304；像素允许 Pillow LANCZOS vs Go CatmullRom 差异，`MAE ≤ 3.0`（0–255 RGB 平均绝对误差，阈值远小于 fnOS 审计 `FreshMAE=8.0`）；派生图缓存文件名与 `.revision` 标记一致 | `GET /api/tasks/task-alpha/cover/0?thumbnail=true&v=rev1`（360×540 派生 JPEG）；`GET /api/tasks/task-alpha/fanart/0?width=480`（480×270 派生 JPEG）；`data/thumbnails` 缓存键/revision 标记 |
| **特征级 `feature`** | 索引就绪与计数一致；Go 模型必须 `pixel-hash-v2`（Python 当前 `pixel-hash-v1`，记录为预期升级）；查询结果 `film_id/kind/title/code/detail_url/file_label/image_url` 一致，分数容差 `0.05` 且命中需 ≥0.82；无关图双方无结果；缩略图尺寸一致且 `MAE ≤ 3.0`；`images` 表逻辑内容（`film_id/kind/path`）与 `video_bindings` 一致（不比较 v1/v2 特征 BLOB） | `GET /api/image-search/status`；`POST /api/image-search/query`（原图海报 / 缩放重压缩变体 / 无关图）；`GET /api/image-search/images/{id}` 缩略图；`image-search.sqlite3` 逻辑内容 |
| **辅助对比（`gating:false`）** | 同样请求并记录差异，不阻塞核心闸门；用于暴露已知/待办 parity 缺口 | `/api/runtime`、`/api/tasks?view=all`（无 `limit` 与 `limit=50`）、`/api/tasks/selection`、`/api/tasks/{id}` 详情、`/api/tasks/{id}/children`、`/api/presets`、`/api/fnos-bridge/config`、`/api/fnos-bridge/status`、`/api/path/options`、`/api/profile`、`PUT /api/fnos-bridge/config` 响应 |

规范化说明：
- HTTP 响应仅比较选定头（`Content-Type` 基底、`Cache-Control`、需要时的 `ETag`），`Accept-Encoding: identity` 规避 Go/Python gzip 字节差异。
- 数据目录绝对路径在 JSON 中替换为 `<DATA_DIR>`（`fnos database tables.backup_directory` 等）；`path-mappings` 的随机 12 位 hex `id` 规范为 `<ID>`（Python/Go 都按 `uuid/rand` 新生成）；DB 中近 6 小时内的 ISO/epoch 时间戳规范为 `<NOW>`/`<NOW_EPOCH>`；`tasks.db` 的启动迁移基线差异不计入写路径增量（按 before/after 增量对比）。
- Windows 平台特殊处理（报告会注明）：Python `json.dump` 文本模式产生 CRLF，`data/*.json` 在 Windows 按 CRLF 规范化比较（Linux 为严格字节）；trimmedia `revision` 在 Windows 因 `os.stat` 与 Go `GetFileInformationByHandle` 的 `st_dev/st_ino` 语义不同，仅 `revision` 不同时记为 `skip` 并注明“Linux 严格相等”，Linux 上为硬断言。

### 2.4 本机实测结果（Windows 11 / Go 1.22.12 / CGO_ENABLED=0 二进制 / Python 3.12.10）

命令：`python scripts/shadow_compare.py --go-binary <built> --work-dir <tmp> --report <tmp>/report.json`（夹具与产物保留在临时目录，仓库未提交机器路径）。

**汇总：`pass=44, fail=8, skip=2, gating_fail=0, gating_skip=2`**
- `byte`: 35 pass / 8 fail（全部为非 gating 辅助项）/ 2 skip（Windows trimmedia revision 平台差异）
- `visual`: 3 pass / 0 fail
- `feature`: 6 pass / 0 fail

核心通过项（节选）：
- `overview` / `overview-groups` 的 payload 字节、`ETag`、304 完全一致（写规则后再次一致）；
- 原始封面/剧照/背景图字节与 ETag/304 一致；
- trimmedia `tables`/`rows`/`search` 读请求字节一致；`record`/`delete-preview` 仅 Windows `revision` 差异（Linux 严格断言）；
- 派生图视觉：`cover/0?thumbnail=true&v=rev1` MAE **0.051**（360×540，ETag 一致）、`fanart/0?width=480` MAE **0.203**（480×270，ETag 一致），缓存文件/`.revision` 一致；
- 写路径：collection rules/recompute/task manual、path mappings 响应与 `tasks.db` 增量一致；`data/*.json` 副作用一致（Windows 规范化行尾后）；`media_index.db`/`fnos_sync_state.db`/`trimmedia.db` 零意外改动；
- 图搜 v2：双方 `ready=true`、`images=6, films=2, skipped=0, scanned_films=2`；Go `model.id=pixel-hash-v2`（Python `pixel-hash-v1` 预期）；原图查询双方 `task-alpha` score=1.0、`image_url` 一致；缩放重压缩变体双方同影片同 `kind`/`image_url`，score `0.9988` vs `0.9793`（差 0.0195 ≤ 0.05），无关图双方空结果；缩略图尺寸一致、MAE 远低于阈值；索引逻辑内容（6 条图片 + 2 条视频绑定）一致。

**发现的现有 parity 差异（辅助项，`gating:false`，供协调者 triage；本轮只报告不修他人包）**：

| 路径 | 差异摘要 |
| --- | --- |
| `GET /api/tasks?view=all`（无 `limit`） | Python 返回数组 `[...]`；Go 返回对象 `{"items":[...],...}`。带 `limit=50` 时两者一致（都已通过）。 |
| `GET /api/tasks/{id}` 详情 | Python 现场 enrich 出 `nfo_status/nfo_file/subtitle_files/preview_*/manual_verification/frames_*` 等字段及完整 `progress.copy/output`；Go 返回 stored summary/payload 视图（多出 `batch_id/gap_*/scan/...` 等 null 键）。 |
| `GET /api/tasks/selection` | JSON 语义一致（已通过解析对比），但键序不同（Go `clearable,id,retryable,status`；Python `id,status,retryable,clearable`），原始字节不同。 |
| `GET /api/presets` | `form_text` YAML 序列化风格差异（Go 缩进/引号 vs Python 非缩进/无引号），YAML 语义等价但字节不同（已知 `dumpYAML` 近似实现）。 |
| `GET/PUT /api/fnos-bridge/config` | Go `preflight` 为简化形状（`media_dirs` 整数、`reachable_dirs`、`trim_db` bool、`cron` bool）；Python 为 `media_dirs:[{path,exists}]`、`trim_db:{path,exists}`、`trim_img_dir:{...}`。响应字节不同；落盘 `fnos_bridge.json` 规范化后一致。 |
| `GET /api/fnos-bridge/status` | Python 返回 `running/syncing/enabled/incremental/next_run*/auto_sync_*/preflight/thumb_audit_status/logs_tail` 等完整状态；Go 返回精简 `running/settings/logs/last_run`（字段集合差异较大）。 |
| `GET /api/runtime` | `deployment` 为 `go` vs `python`（预期平台标识差异）。 |

说明：辅助项非 gating 是为了让 B5 的核心三级闸门先可用；这些差异真实存在且已逐项记录在报告 JSON 中，协调者可按优先级安排 B5 后续修复或在前端/兼容层接受（例如 `deployment`、键序）。

---

## 3. 回滚演练程序与搜图 v2 重建文档

- **回滚程序**：`docs/reports/189-rollback-drill.md`
  - 固定回滚点为上一 Python 镜像 digest（`ghcr.io/cruz0407/javsp-web-fnos@sha256:1067376c…`，标签 `sha-04fade5`，对应提交 `04fade5de96d961d301652082cab1c52135eae71`）；要求切换前补全完整 digest 并记录，禁止 `latest` 回滚；
  - 停写/备份命令（tar + SHA256SUMS + 目录清单、SQLite `integrity_check`/`foreign_key_check`、单独保全 `image-search.v1.sqlite3`）；
  - `data/` 向后兼容验证：副本解包校验 → Go 只读核对 → Go 写样本 → schema/字段兼容检查 → 恢复 v1 图搜索引后旧 Python 反向验证 → 自动化 `rehearse_upgrade.py`/shadow 对照；
  - 切换与回滚命令（固定 digest、还原备份、导出候选期间新任务、飞牛 SQLite/图片恢复边界）、监控清单与阈值、证据记录要求；
  - 明确本次未拉镜像/未碰 NAS，真机由协调者+业主执行。
- **搜图 v2 重建步骤**：`docs/reports/189-image-search-v2-rebuild.md`
  - 解释为何必须显式重建：`images` 表无模型列，Go `scanStaged` 对未变化文件按 `stamp/revision/video/video_hash` 复用，保留旧 v1 索引会以 v1 特征 BLOB 参与 v2 打分；
  - 备份旧 v1 索引（停写 + `wal_checkpoint` + `integrity_check` + sha256）；
  - 两种重建方式：维护窗口离线移走旧索引后启动 Go（推荐）或启动后立即 `POST /api/image-search/rebuild` 并等待 `ready`；
  - 真机验收：`model.id=pixel-hash-v2`、`ready/detail`、images/films/skipped/scanned_films、耗时/CPU/RAM/磁盘增量、SQLite integrity、真实样本同图/缩放重压缩/无结果查询与旧基线对照；
  - 回滚规则：回滚旧 Python 必须恢复 v1 索引或删除索引重建，禁止 v2 索引交给 v1 打分；以及索引损坏/后续模型升级的处理。

---

## 4. 边界与后续

- **未做**：未合并 `main`/`dev`、未推送镜像、未部署、未接触真实 NAS/trim.media/生产数据；未在真实数据上执行图搜 v2 重建与回滚演练（按任务由协调者+业主执行）。
- **CI 未在本机执行**：Linux GitHub Actions 上实际 `libwebp-dev` 版本与 `TestWebPGoldenDigest` 的真实结果需以 dev 分支首次运行日志/step summary 取证；若版本非 1.6.0，按第 1.1 节处理。
- **本机无 cgo/libwebp**：`TestWebPGoldenDigest` 在 Windows 本地 SKIP（符合预期）；WebP 编码字节严格 parity 依赖 CI Go stage。
- **shadow harness 平台说明**：Windows 上 trimmedia `revision` 的 `st_dev/st_ino` 语义差异记 `skip`；Linux 为严格断言。harness 当前未加入 CI workflow（需要 Python 完整依赖 + 启动双服务，耗时较长）；可按需作为后续 job 或本地/维护窗口闸门运行。
- **建议后续**：协调者对第 2.4 节辅助差异逐项决定修复或接受；将 `docs/reports/189-rollback-drill.md` 与 `189-image-search-v2-rebuild.md` 作为真机维护窗口执行清单；候选合并前在 dev/main 同 SHA 复跑 CI Go stage 与 shadow（Linux）。