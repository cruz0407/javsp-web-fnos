# 189 阶段B·B5 回滚演练程序（Go 候选 ↔ Python 基线）

- 适用基线：`cruz0407/189-go-dev@f24219c3`（候选分支 `cruz0407/189-b5-stageB`，不合并 `main`、不部署生产）
- 角色：本文是给协调者 + 业主在 NAS 维护窗口执行的**演练程序**；本次只交付文档、CI 与 shadow 工具，**未接触真实 NAS / trim.media**。
- 前置文档：`docs/upgrade-rollback.md`（既有升级/回滚总则）、`docs/reports/189-image-search-v2-rebuild.md`（v2 索引重建）、`docs/reports/189-b5-validation-gates.md`（B5 验证闸门与 shadow 用法）。

## 1. 回滚点与镜像固定

**回滚点必须固定为 digest，禁止用 `latest` 或可移动标签。**

| 角色 | 引用 | 说明 |
| --- | --- | --- |
| 上一 Python 镜像（回滚点） | `ghcr.io/cruz0407/javsp-web-fnos@sha256:1067376c…`，标签 `sha-04fade5` | 对应提交 `04fade5de96d961d301652082cab1c52135eae71`。任务给定的 digest 为前缀 `sha256:1067376c…`；**切换前必须在可拉取 GHCR 的机器上补全完整 digest 并写入演练记录**，不可凭前缀回滚。 |
| 候选 Go 镜像 | `ghcr.io/cruz0407/javsp-web-fnos@sha256:<candidate-full-digest>` | 候选提交 SHA 由发布流水线记录；核对 `org.opencontainers.image.revision` 等于候选提交。 |
| 现有 Compose | `docker-compose.fnos.yml`（及 `.env`、额外挂载/插件配置） | 备份原始文件并在候选 Compose 中只替换镜像引用。 |

补全回滚点 digest（在能访问 GHCR 的机器执行，结果写入演练记录）：

```sh
set -eu
OLD_TAG=ghcr.io/cruz0407/javsp-web-fnos:sha-04fade5
docker buildx imagetools inspect "$OLD_TAG" | sed -n '1,20p'
docker pull "$OLD_TAG"
docker image inspect "$OLD_TAG" \
  --format 'Id={{.Id}} RepoDigests={{json .RepoDigests}} Revision={{index .Config.Labels "org.opencontainers.image.revision"}}'
# 期望 Revision=04fade5de96d961d301652082cab1c52135eae71；
# 将输出中 RepoDigests 的 @sha256:... 与给定前缀 sha256:1067376c 核对后固定为 OLD_IMAGE。
```

可选离线保全：`docker save "$OLD_TAG" | gzip > "$BACKUP/old-python-image.tar.gz"`，并记录 `sha256sum`。若 GHCR 不可达，至少保留旧镜像 tar，回滚时 `docker load`。

## 2. 回滚触发阈值与决策

出现以下任一情况，停止继续写入并在维护窗口内执行回滚（由窗口负责人决定）：

- `/health` 连续 3 次非 200，或登录/核心页面不可用超过 2 分钟。
- 库/overview、任务详情或图片接口 5xx 比例持续 > 1%（5 分钟），或 P95 延迟较旧镜像恶化超过 2 倍且无法在窗口内修复。
- `tasks.db`、`media_index.db`、`fnos_sync_state.db` 出现 `integrity_check` 非 `ok`、外键失败、写入报错或任务状态无法推进。
- 飞牛同步出现写入失败/数据异常；或真机抽查发现 NFO/图片/媒体被错误移动或改写（需立即停写并保全现场）。
- 图搜 v2 结果明显异常（误报/漏报、索引无法完成、查询 503/500 持续）且重建无效。

监控采样与预期基线见第 6 节。

## 3. 停写与备份（切换前）

1. 在旧实例内禁止新的整理/刮削/下载联动/定时计划，关闭飞牛定时与刮削后同步，等待运行中任务与同步结束；记录排队任务 ID 与输入目录。
2. 暂停自动更新和外部自动拉取镜像器，避免旧/新容器在窗口内被自动替换。
3. 停止旧容器，确认已退出，然后做**停写快照**（不要在线直接拷 SQLite `.db` 文件）：

```sh
set -eu
: "${JAVSP_DATA:?}" "${JAVSP_COMPOSE:?}" "${BACKUP_PARENT:?}"
JAVSP_DATA=$(realpath "$JAVSP_DATA")
BACKUP_PARENT=$(realpath "$BACKUP_PARENT")
case "$BACKUP_PARENT/" in "$JAVSP_DATA/"*) echo "backup must be outside data"; exit 1;; esac
umask 077
BACKUP=$(mktemp -d "$BACKUP_PARENT/javsp-cutover.XXXXXXXX")
tar --acls --xattrs --numeric-owner -C "$JAVSP_DATA" -cpf "$BACKUP/javsp-data.tar" .
cp -p "$JAVSP_COMPOSE" "$BACKUP/original-compose.yml"
cp -p "$JAVSP_COMPOSE.env" "$BACKUP/original-compose.env" 2>/dev/null || true
# trim.media 停写快照由业主在其维护窗口按飞牛要求另存；至少保全 trimmedia.db 备份。
(
  cd "$BACKUP"
  sha256sum javsp-data.tar original-compose.yml > SHA256SUMS
  sha256sum -c SHA256SUMS
)
find "$JAVSP_DATA" -type f -printf '%s %P\n' | sort > "$BACKUP/javsp-data.inventory"
(
  cd "$BACKUP"
  sha256sum javsp-data.inventory >> SHA256SUMS
)
printf 'BACKUP=%s\n' "$BACKUP"
```

4. 单独保全图搜旧索引（回滚关键）：停写快照中的 `data/image-search.sqlite3`（如存在）即 Python v1 索引；确认没有未合并的 `-wal/-shm` 需要一并保全（停写后应已 checkpoint，可直接整目录复制）。如文件很大可只 `cp` 该文件到 `$BACKUP/image-search.v1.sqlite3` 并记录 sha256。
5. 记录旧实例证据：镜像 Id/RepoDigests/修订、容器内 Python/Pillow/libwebp 版本、数据文件大小与哈希、样本查询结果、`tasks.db` 的 `PRAGMA integrity_check; PRAGMA foreign_key_check;`。

## 4. `data/` 向后兼容验证步骤

目标：证明 Go 候选在副本上读写后，回滚用旧 Python 镜像仍能启动并正确读出历史数据；**图搜 v1/v2 特征不兼容必须单独处理**。

在隔离副本上执行（不碰生产）：

1. **解包副本并校验**（同 `docs/upgrade-rollback.md`）：
   ```sh
   set -eu
   : "${BACKUP:?}" "${RESTORE_PARENT:?}"
   ( cd "$BACKUP" && sha256sum -c SHA256SUMS )
   RESTORE=$(mktemp -d "$RESTORE_PARENT/javsp-compat.XXXXXXXX")
   tar --acls --xattrs --numeric-owner -C "$RESTORE" -xpf "$BACKUP/javsp-data.tar"
   test "$(sqlite3 "$RESTORE/tasks.db" 'PRAGMA integrity_check; PRAGMA foreign_key_check;')" = ok
   sqlite3 "$RESTORE/media_index.db" 'PRAGMA integrity_check; PRAGMA foreign_key_check;' 2>/dev/null || true
   sqlite3 "$RESTORE/fnos_sync_state.db" 'PRAGMA integrity_check; PRAGMA foreign_key_check;' 2>/dev/null || true
   ```
2. **候选 Go 冷启动（只读阶段）**：用候选镜像/二进制以 `JAVSP_WEB_DATA_DIR=$RESTORE` 启动（隔离端口、禁用调度与任务 worker/或按演练清单关闭联网项），确认 `/health`、登录、库列表、overview、任务列表/详情、预设、配置、飞牛设置、路径映射、媒体索引与图搜状态均能读取。记录 `data/*.json`、`tasks.db`、`media_index.db`、`fnos_sync_state.db` 前后哈希；只读请求不得改写业务数据（允许 Go/Python 启动迁移的已知增量字段）。
3. **候选写样本（仅副本）**：执行一次 `PUT /api/library/collection/rules`、`POST /api/library/collection/recompute`、`PUT /api/tasks/{id}/collection`、`PUT /api/fnos-bridge/config`、`PUT /api/path-mappings`。记录响应与 `data/`、`tasks.db` 的差异；用 `scripts/shadow_compare.py` 对照 Python 行为（见 B5 报告）。
4. **schema/字段向后兼容检查**：
   - `tasks.db` 仍为同一组表：`tasks`、`task_logs`、`library_films`、`film_added`、`film_collection`、`task_store_meta`；Go 迁移如新增 `task_store_meta` 键，旧 Python 应忽略未知键。核对 `PRAGMA table_info` 无破坏性变化。
   - `fnos_sync_state.db` 允许 `entries.artwork` 等附加列（Python 侧 `_schema` 已定义 artwork 列）；`media_index.db` 表结构不变。
   - `data/*.json` 能被旧 Python `json.loads` 解析；`collection-rules.json`、`fnos_bridge.json`、`path-mappings.json`、`presets.json`、`config.yml`、`users.json` 抽查字段类型与旧实例读取结果。注意 Windows 本地 Python `json.dump` 的 CRLF 只是行尾差异，Linux 容器均为 LF。
   - **`image-search.sqlite3` 不向后兼容**：Go 写入的是 `pixel-hash-v2` 特征（`MODEL.id`），旧 Python 是 `pixel-hash-v1`；表结构相同但没有模型列，旧 Python 会按 v1 解释 v2 BLOB，结果会错。回滚前必须恢复停写快照的 `image-search.v1.sqlite3`，或删除 `data/image-search.sqlite3` 让旧 Python 重新建 v1 索引。详见 `docs/reports/189-image-search-v2-rebuild.md`。
5. **旧 Python 镜像反向验证（副本）**：先恢复/移除图搜索引，再用固定旧 digest `OLD_IMAGE` 启动，核验：
   - `/health`、`/`、`/next`、登录、库/overview、任务列表与详情、预设、配置、飞牛设置、路径映射；
   - 抽样媒体/NFO/图片哈希与停写快照一致（读路径不应改媒体）；
   - 旧 Python 写入一条样本（如合集人工标记/路径映射）成功，`image-search` 状态为 `pixel-hash-v1` 且查询可用；
   - `tasks.db`/`media_index.db`/`fnos_sync_state.db` `integrity_check` 仍为 `ok`。
6. **自动化演练**：在具备 Docker 的环境运行既有 `scripts/rehearse_upgrade.py --old-image "$OLD_IMAGE" --new-image "$NEW_IMAGE"`，记录 `upgrade/restart/rollback passed` 与数据增量；如候选为 Go 镜像，脚本内的 Python 兼容断言可能需按候选实际镜像调整（以本文步骤与 shadow 对比结果为准）。同时运行 `python scripts/shadow_compare.py --report ...` 获取当前 parity 差异清单。

## 5. 切换与回滚命令

### 5.1 切换（维护窗口，先只读后放量）

```sh
set -eu
CANDIDATE_IMAGE='ghcr.io/cruz0407/javsp-web-fnos@sha256:<candidate-digest>'
NEW_COMPOSE="$BACKUP/candidate-compose.yml"
cp -p "$JAVSP_COMPOSE" "$NEW_COMPOSE"
# 用固定 digest 替换 image: 行；核对仍有 ./data:/app/data 等既有挂载
sed -i "s|^    image:.*|    image: ${CANDIDATE_IMAGE}|" "$NEW_COMPOSE"
grep -n '^    image:' "$NEW_COMPOSE"
# 候选首次启动前处理图搜索引（二选一，推荐离线改名）：
#   mv "$RESTORE/image-search.sqlite3" "$RESTORE/image-search.v1.bak"
docker compose -f "$NEW_COMPOSE" config >/dev/null
docker compose -f "$NEW_COMPOSE" up -d --no-build
# 健康与只读核对（隔离端口/经批准的反向代理）
curl -fsS http://127.0.0.1:8090/health
```

放量顺序：只读页面/库/任务/预设/配置 → 图搜重建并 `ready` → 小范围写入（合集、路径映射、飞牛设置）→ 恢复定时/下载联动/刮削后同步。记录首个实际写入任务与受影响路径。

### 5.2 回滚（暂停写入 → 保全候选现场 → 恢复旧 digest）

```sh
set -eu
NEW_COMPOSE="$BACKUP/candidate-compose.yml"
OLD_IMAGE='ghcr.io/cruz0407/javsp-web-fnos@sha256:<old-full-digest>'
ROLLBACK_PARENT='<outside-data-dir>'       # 存放候选现场快照，位于数据目录之外
# 1) 停写并停止候选
docker compose -f "$NEW_COMPOSE" stop -t 20
# 2) 保全候选现场（含 data/ 与候选日志；如需保留窗口内新任务先导出）
CANDIDATE_SNAPSHOT=$(mktemp -d "$ROLLBACK_PARENT/javsp-candidate.XXXXXXXX")
tar --acls --xattrs --numeric-owner -C "$JAVSP_DATA" -cpf "$CANDIDATE_SNAPSHOT/candidate-data.tar" .
# 3) 校验并还原停写备份到新目录
( cd "$BACKUP" && sha256sum -c SHA256SUMS )
RESTORE=$(mktemp -d "$ROLLBACK_PARENT/javsp-rollback.XXXXXXXX")
tar --acls --xattrs --numeric-owner -C "$RESTORE" -xpf "$BACKUP/javsp-data.tar"
test "$(sqlite3 "$RESTORE/tasks.db" 'PRAGMA integrity_check; PRAGMA foreign_key_check;')" = ok
# 4) 图搜索引回退到 Python v1（若停写备份没有该文件，则删除让旧版重建）
if [ -f "$BACKUP/image-search.v1.sqlite3" ]; then
  cp -p "$BACKUP/image-search.v1.sqlite3" "$RESTORE/image-search.sqlite3"
else
  rm -f "$RESTORE/image-search.sqlite3" "$RESTORE/image-search.sqlite3-wal" "$RESTORE/image-search.sqlite3-shm"
fi
# 5) 旧 Compose 指向旧 digest，并把 ./data 指向还原目录（示例用只读备份的绝对路径挂载）
OLD_COMPOSE="$BACKUP/rollback-compose.yml"
cp -p "$JAVSP_COMPOSE" "$OLD_COMPOSE"
sed -i "s|^    image:.*|    image: ${OLD_IMAGE}|" "$OLD_COMPOSE"
sed -i "s|^      - ./data:/app/data|      - ${RESTORE}:/app/data|" "$OLD_COMPOSE"
docker compose -f "$OLD_COMPOSE" up -d --no-build
curl -fsS http://127.0.0.1:8090/health
```

回滚后核对：

- 容器实际 digest = `OLD_IMAGE`，`org.opencontainers.image.revision` = `04fade5…`。
- 登录、`/`、`/next`、库、overview、任务、预设、配置、飞牛设置、路径映射正常；`image-search` 状态为 `pixel-hash-v1` 且抽样查询可用。
- `tasks.db` `PRAGMA integrity_check; PRAGMA foreign_key_check;` = `ok`；媒体/NFO/图片哈希与停写快照一致（除窗口内确认保留的变更）。
- 回滚窗口内新任务：候选期间新任务不直接合并回旧库；用 `python scripts/export_task_history.py "$CANDIDATE_SNAPSHOT/candidate-data/tasks.db" "$ROLLBACK_PARENT/reconcile/tasks.json"` 导出并人工核对哪些需在旧实例重提（文件已移动的按逆序恢复或保留）。
- 如候选期间有飞牛写入：由业主在相关写入者暂停后，用停写快照恢复 `trimmedia.db`（自动 `.bak` 不包含图片目录），核对 `trimmedia.db` 目标行与 `/trim/img` 图片后再恢复自动同步。
- 保留候选数据快照与日志至问题归零后，再按批准流程清理。

## 6. 监控清单（切换后与回滚观察期）

每 1–2 分钟采样并记录，至少持续切换后 30 分钟和首个同步任务完成后：

| 类别 | 采样/命令 | 观察与阈值 |
| --- | --- | --- |
| 存活 | `curl -fsS http://127.0.0.1:8090/health` | 连续 3 次失败触发回滚评估 |
| 鉴权/页面 | 登录 + `GET /`、`/next`、`/api/public-info` | 状态码 200 / 页面可渲染 |
| 读路径 | `GET /api/tasks?view=overview`、`/api/tasks/selection`、`/api/fnos-bridge/config`、`/api/presets`、`/api/config` | 状态 200；ETag/内容无异常；P95 不显著劣化 |
| 读数据库 | `sqlite3 data/tasks.db 'PRAGMA integrity_check; PRAGMA foreign_key_check;'` | 只输出 `ok` |
| 写路径 | 合集规则/人工标记、路径映射、飞牛设置保存 | 响应 200、落盘文件与 DB 行可读；失败即停写 |
| 媒体/飞牛 | 抽查 `trimmedia.db` 目标行、NFO 与图片哈希 | 与批准变更一致，无意外改写/移动 |
| 图搜 | `GET /api/image-search/status` | `model.id=pixel-hash-v2`、`ready=true`、`detail=null`；重建耗时与 images/films 计数记录 |
| 任务队列 | `/api/tasks?view=all&limit=50`、日志 | 新任务能排队/完成/取消；无 5xx/崩溃重启循环 |
| 容器资源 | `docker stats --no-stream`、磁盘 `data/` 增量 | 无持续增长/磁盘打满；WAL 可 checkpoint |
| 日志 | `docker logs --since 10m` | 无反复 panic、SQLite 锁超时或未处理异常 |

切换成功判定：以上核心项通过、图搜已完成重建、至少完成一次真实写入与飞牛同步抽查；否则按第 5.2 节回滚。

## 7. 本次未执行与真机由协调者/业主完成的边界

- 未拉取/推送任何镜像，未触碰真实 NAS / trim.media / 生产数据目录，未部署。
- `OLD_IMAGE` 的完整 digest 需由协调者在可访问 GHCR 的环境补全（本仓库仅有 `sha-04fade5` 对应提交 `04fade5d` 与给定前缀 `sha256:1067376c…`）。
- 真机演练证据（架构、Docker/内核版本、代表性样本查询、图搜 v2 冷/热索引耗时、CPU/RAM/磁盘增量、飞牛 SQLite/图片前后差异、首个真实写入任务）由协调者与业主按本程序采集并归档；记录中禁止包含令牌、Cookie、真实标题或内部路径明文。