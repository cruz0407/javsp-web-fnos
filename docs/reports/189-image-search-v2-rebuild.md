# 189 搜图 v2 索引重建步骤（真实数据 / NAS 由协调者与业主执行）

- 适用：Go 候选（`pixel-hash-v2`）切换；旧 Python 镜像当前仍是 `pixel-hash-v1`。
- 本次仅提供步骤与验证清单；**未在真实 NAS、真实 `data/` 或真实图库上执行**。
- 相关：`docs/image-search.md`（算法、接口与预算）、`docs/reports/189-rollback-drill.md`（整体回滚）、`docs/reports/189-b5-validation-gates.md`（shadow 对比）。

## 1. 为什么必须显式重建

- Go 侧特征模型是 `pixel-hash-v2`（`imaging.ModelV2.ID`，CatmullRom + BT.601 YCbCr）；Python 侧是 `pixel-hash-v1`（Pillow LANCZOS）。
- `data/image-search.sqlite3` 的 `images` 表存的是特征 BLOB（`digest/ratio/gradient/colors`），**没有 `model` 列**；Go 扫描的“未变化复用”条件只检查 `stamp/revision/video/video_hash`（`go/internal/imagesearch/index.go` 的 `scanStaged`），不会因为模型版本不同自动重算。
- 因此：**若直接保留旧 v1 索引启动 Go 候选，未变更图片会继续复用 v1 特征 BLOB，却用 v2 查询特征和阈值比较，结果不可信**。Go 候选必须在对外提供搜图查询前完成一次全量重建；回滚到旧 Python 镜像时同理必须恢复/删除 v2 索引，不能把 v2 BLOB 交给 v1 打分。

## 2. 重建前检查与备份（停写窗口）

1. 在旧 Python 实例确认图搜当前状态，记录：`state/ready/images/films/skipped/scanned_films/last_finished_at/model`。
   ```sh
   curl -fsS -b "$COOKIE" http://127.0.0.1:8090/api/image-search/status
   ```
   期望 `model.id = pixel-hash-v1`、`ready = true`。
2. 停止旧实例并确认退出（与整体停写窗口一致），不要在运行中直接拷贝 SQLite 文件。
3. 保全旧索引与证据（放到 `data/` 之外的受限备份目录）：
   ```sh
   set -eu
   : "${JAVSP_DATA:?}" "${BACKUP:?}"
   test -d "$BACKUP" || mkdir -p "$BACKUP"
   if [ -f "$JAVSP_DATA/image-search.sqlite3" ]; then
     sqlite3 "$JAVSP_DATA/image-search.sqlite3" 'PRAGMA wal_checkpoint(TRUNCATE); PRAGMA integrity_check;' || true
     cp -p "$JAVSP_DATA/image-search.sqlite3" "$BACKUP/image-search.v1.sqlite3"
     sha256sum "$BACKUP/image-search.v1.sqlite3" | tee -a "$BACKUP/SHA256SUMS"
   fi
   ```
   同时按第 5.2 节保留 `$BACKUP` 整包（`tasks.db`、`media_index.db`、`fnos_sync_state.db`、`data/*.json`）与 `trimmedia.db` 的停写快照。
4. 记录样本查询（同图、缩放重压缩图、无结果各至少 3 张，使用授权副本；只记录返回影片 ID/评分/耗时，不保存敏感原图）。

## 3. 重建方式（二选一）

### 方式 A（推荐，维护窗口）：离线移走旧索引后启动候选

候选首次启动时 `image-search.sqlite3` 不存在，后台线程会直接按 `pixel-hash-v2` 全量扫描并建索引；启动期间搜图接口返回“索引尚未就绪”（503），不会对外给出错误结果。

```sh
set -eu
# 旧实例已停止、旧索引已备份到 $BACKUP/image-search.v1.sqlite3
rm -f "$JAVSP_DATA/image-search.sqlite3" \
      "$JAVSP_DATA/image-search.sqlite3-wal" "$JAVSP_DATA/image-search.sqlite3-shm"
# 启动候选 Go 镜像（固定 digest），只读核对阶段先不放量
docker compose -f "$NEW_COMPOSE" up -d --no-build
```

### 方式 B（不能离线删索引时）：启动候选后立即强制重建

如果保留旧索引启动候选，扫描会先复用 v1 行；必须**在放量查询前**安排 `rebuild` 并等待完成，期间不要依赖搜图结果：

```sh
set -eu
# 管理员登录并保存 cookie（示例使用 127.0.0.1:8090，实际端口按部署）
curl -fsS -c "$COOKIE_FILE" -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"<admin-password>"}' \
  http://127.0.0.1:8090/api/auth/login
curl -fsS -b "$COOKIE_FILE" -X POST \
  http://127.0.0.1:8090/api/image-search/rebuild
# 期望 202，返回 status（state=building/pending，model.id=pixel-hash-v2）
```

## 4. 重建状态与验收（真实数据 / NAS）

1. 轮询状态直到 `ready=true` 且计数稳定（`POST /rebuild` 只是安排，不代表完成）：
   ```sh
   watch -n 5 'curl -fsS -b "$COOKIE_FILE" http://127.0.0.1:8090/api/image-search/status'
   ```
   记录：
   - `model.id = pixel-hash-v2`
   - `ready = true`、`detail = null`、`state = ready`
   - `images`、`films`、`scanned_films`、`skipped`
   - `last_finished_at` 与总耗时
2. 预算与资源：按 `docs/image-search.md` 估算，2 核 x86-64 / 4 GiB RAM、20,000 部影片、100,000 张图片首轮约 2–3 小时；每 5 分钟周期复扫。期间监控 CPU、RSS、`/app/data` 磁盘增量（`image-search.sqlite3` 含 WAL 与扫描临时表）、挂载 I/O；如超出预期可在 UI 或 `POST /api/image-search/pause {"paused":true}` 暂停，恢复用 `{"paused":false}`。暂停只影响当前进程，重启后继续待扫描。
3. SQLite 完整性：
   ```sh
   sqlite3 "$JAVSP_DATA/image-search.sqlite3" 'PRAGMA integrity_check; SELECT count(*), count(DISTINCT film_id) FROM images;'
   ```
   期望 `ok`，计数与状态接口一致（在停写/只读副本上检查；不要在写入时直接拷库）。
4. 真实样本查询（授权副本，管理员/普通账号均可）：
   ```sh
   for sample in exact.jpg resized-recompressed.jpg unrelated.jpg; do
     printf '%s: ' "$sample"
     curl -fsS -b "$COOKIE_FILE" -H 'Content-Type: image/jpeg' \
       --data-binary "@$SAMPLES/$sample" \
       http://127.0.0.1:8090/api/image-search/query | head -c 500
     echo
   done
   ```
   验收：同图返回 `film_id`/`kind`/`score≈1.0`；缩放/重压缩返回同一影片且分数 ≥0.82；无关图无结果或只返回预期之外但可人工解释的近似结果（按既有真机样本标准由业主确认）；`image_url` 打开的缩略图可读（`/api/image-search/images/{id}`）。
5. 与旧基线对照：记录旧版本同样本的返回影片 ID、评分、P50/P95 耗时；差异逐片人工核对（v2 与 v1 分数可有小幅差异，`scripts/shadow_compare.py` 合成夹具中容差为 0.05，且必须同一影片/类型）。
6. 重建失败或结果异常：查看 `/logs`、容器日志与 `detail`；若 `SQLite 图片索引…` 错误检查 `data/` 权限/空间；修复后重试 `POST /rebuild`；无法在窗口内解决则按 `docs/reports/189-rollback-drill.md` 回滚。

## 5. 索引兼容与回滚规则

| 方向 | 处理 |
| --- | --- |
| Python v1 → Go v2 | 必须按第 2–4 节重建；保留 `$BACKUP/image-search.v1.sqlite3`。 |
| Go v2 → Python v1（回滚） | 停止候选后，把 `$BACKUP/image-search.v1.sqlite3` 恢复到 `data/image-search.sqlite3`；若备份缺失则删除 v2 索引与 `-wal/-shm`，让旧 Python 重新扫描生成 v1。**禁止直接复用 v2 索引**。 |
| 索引损坏 | 用 `sqlite3 ... integrity_check` 确认；从停写备份恢复对应模型版本索引，或删除后重建；保留 `video_bindings` 证据可减少同路径新视频误绑定。 |
| 仅切换 Go 版本（均 v2） | 同一 `pixel-hash-v2` 下可保留索引，未变化文件按 stamp 复用；如模型 ID 或特征算法变更则必须再次重建。 |

## 6. 证据记录模板（协调者/业主填写）

| 项 | 记录 |
| --- | --- |
| 候选镜像 digest / 修订 | `sha256:...` / commit |
| 旧镜像 digest（回滚点） | `sha256:1067376c…` 的完整值 + 修订 `04fade5d` |
| NAS 架构 / 内核 / Docker / CPU / RAM | |
| 停写时间 / 恢复时间 / 负责人 | |
| 旧索引 sha256 + 文件大小 / 旧状态 JSON | |
| 重建方式（A 离线 / B 强制） | |
| 重建开始/结束、总耗时、`images/films/skipped/scanned_films` | |
| 采样查询样本数、命中/无结果/耗时（不含敏感内容） | |
| SQLite `integrity_check` 结果与文件增量 | |
| 异常与处置 / 是否触发回滚 | |

## 7. 本次边界

- 未接触真实数据/NAS，未执行真实重建；以上命令中 `<...>` 占位由协调者按实际挂载与端口替换。
- 旧 Python 镜像仍为 `pixel-hash-v1`；若后续 Python 也升级到 v2，需重新核对模型 ID 与迁移规则。