# #164 A：飞牛运行历史只读核验

- 基线：`2e402c00d051aa55ad59634c71e7719c50959892`（cruz0407/javsp-web-fnos）
- 核验时间：2026-12-13 23:37–23:52（Asia/Shanghai）
- 方式：只读。未触发同步、未重建基线、未写库、未改配置、未重启容器、未读取/输出凭据或影片标题。
- 结论先行：23:32:12–23:35:48 的 18 次运行不是定时任务，也不是 18 次人工点击，而是 **1 次全库运行 + 17 次自动恢复（resume）**。恢复循环由 `GET /api/fnos-bridge/status` 的副作用触发：每次状态请求都会调用 `manager.start()`，后者无条件执行 `recover_interrupted()`，把**当前仍在运行**的批次标成 `interrupted`，5 秒后到期；单次运行约 11.4 秒，到期时间已过，于是立即再起一次。每次 resume 继承 `scope=full`，绕过了未变更跳过逻辑，重复重写 89 条条目和 178 张 WebP。

## 1. 环境与取证路径

| 项 | 值 |
|---|---|
| 飞牛主机 | `192.168.5.250`（只读查询） |
| 容器 | `javsp-web-fnos`，`running`，Started `2026-12-13 22:22:34`（本机时区） |
| 镜像 | `ghcr.io/cruz0407/javsp-web-fnos:sha-2e402c0` |
| 镜像 revision | `2e402c00d051aa55ad59634c71e7719c50959892` |
| 关键环境 | `JAVSP_FNOS_RUN_ON_START=true`、`JAVSP_FNOS_CRON=5 2 * * *`、`JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE=true`、`JAVSP_FNOS_SYNC_ARTWORK=true` |
| 应用数据 | `/vol1/1000/javsp/data`（容器 `/app/data`） |
| 源媒体 | `/vol1/1000/飞牛影视/11`（容器 `/video`） |
| 飞牛图片 | `/vol2/trim.media/img`（容器 `/trim/img`） |
| 飞牛数据库 | `/usr/local/apps/@appdata/trim.media/database`（容器 `/trim/db`） |

`trim-cli` 的 `file.download-url` 会对含签名的 URL 做脱敏（输出 `[REDACTED]`），不能取回文件内容。本次用 Windows 现有只读 SMB 会话复制 `javsp` 共享下的 `fnos_sync_history.json`、`fnos_sync_state.db`、`tasks.db` 到本地临时目录分析；复制方向是 NAS→本机，未写回 NAS，未新增凭据。容器 stdout JSON 日志位于 `/vol1/docker/containers/<id>/<id>-json.log`（276,493 字节，mtime `23:38:50`），不在任何 SMB 共享内，本次未读取其内容。

## 2. 运行历史与时间线

`fnos_sync_history.json` 共 20 条；`fnos_sync_state.db.batches` 共 66 条。与 23:34 相关的是最近 18 条：

| # | 开始 | 结束 | 用时 | mode | scope | found | updated | skipped | failed | pending 前/后 |
|---|---|---|---|---|---|---|---|---|---|---|
| B01 | 23:32:12.388 | 23:32:26.619 | 14.24s | full | full | 89 | 89 | 0 | 0 | 0/0 |
| B02 | 23:32:26.651 | 23:32:37.811 | 11.17s | resume | full | 89 | 89 | 0 | 0 | 0/0 |
| B03 | 23:32:38.081 | 23:32:49.602 | 11.53s | resume | full | 89 | 89 | 0 | 0 | 0/0 |
| B04 | 23:32:49.622 | 23:33:00.819 | 11.20s | resume | full | 89 | 89 | 0 | 0 | 0/0 |
| B05 | 23:33:01.260 | 23:33:12.661 | 11.41s | resume | full | 89 | 89 | 0 | 0 | 0/0 |
| B06 | 23:33:12.691 | 23:33:24.369 | 11.68s | resume | full | 89 | 89 | 0 | 0 | 0/0 |
| B07 | 23:33:25.184 | 23:33:36.660 | 11.48s | resume | full | 89 | 89 | 0 | 0 | 0/0 |
| B08 | 23:33:36.688 | 23:33:47.960 | 11.28s | resume | full | 89 | 89 | 0 | 0 | 0/0 |
| B09 | 23:33:48.107 | 23:33:59.493 | 11.39s | resume | full | 89 | 89 | 0 | 0 | 0/0 |
| B10 | 23:33:59.608 | **23:34:11.302** | 11.70s | resume | full | 89 | 89 | 0 | 0 | 0/0 |
| B11 | 23:34:12.159 | 23:34:23.701 | 11.55s | resume | full | 89 | 89 | 0 | 0 | 0/0 |
| B12 | 23:34:23.740 | 23:34:35.176 | 11.44s | resume | full | 89 | 89 | 0 | 0 | 0/0 |
| B13 | 23:34:35.248 | 23:34:46.618 | 11.38s | resume | full | 89 | 89 | 0 | 0 | 0/0 |
| B14 | 23:34:46.727 | 23:34:59.326 | 12.61s | resume | full | 89 | 89 | 0 | 0 | 0/0 |
| B15 | 23:35:00.209 | 23:35:11.926 | 11.72s | resume | full | 89 | 89 | 0 | 0 | 0/0 |
| B16 | 23:35:12.727 | 23:35:24.384 | 11.66s | resume | full | 89 | 89 | 0 | 0 | 0/0 |
| B17 | 23:35:25.175 | 23:35:36.642 | 11.47s | resume | full | 89 | 89 | 0 | 0 | 0/0 |
| B18 | 23:35:37.500 | 23:35:48.900 | 11.41s | resume | full | 89 | 89 | 0 | 0 | 0/0 |

- 18 次合计运行时间 210.32 秒，跨度 216.51 秒（约 3 分 36 秒）。
- 每条历史 `results` 均为 89 条，全部 `status=完成`，detail 均含 `图片 2`；18×89=1,602 条结果，`完成` 1,602，`跳过` 0，`失败` 0。
- 每次 `pending_before=0`、`pending_after=0`；`fnos_sync_state.db.pending` 当前 0 行。增量队列始终为空，循环不是由待处理队列驱动。
- B01 之前还有两条更早的手动增量：13:49:12、22:22:43（后者与容器启动后的 `RUN_ON_START` 时间吻合）；不属于本次循环。

状态库收尾值：

| 键 | 值 |
|---|---|
| `entries` | 89 行，全部 `status=succeeded`、`mode=resume` |
| `pending` | 0 行 |
| `baseline_entries` | 89 |
| `baseline_at` | `1797176148.5157452` = 23:35:48.516 |
| `batches` | 66 行 |

## 3. 截图时间线与证据

截图 `23:34:11 上次更新 89、增量队列空`：

- B10 在 **23:34:11.302** 结束，`updated=89`、`pending_after=0`。截图时间与 B10 的 `finished_at` 对齐。
- 这里的“上次更新 89”是 `last_run.updated`，不是“本次新增 89 部”；89 是每批 `found/updated` 的固定值。

截图 `23:34:22 仍显示已更新`：

- B11 于 23:34:12.159 开始，23:34:23.701 才结束；23:34:22 时 B11 仍在运行。
- 页面此时显示的“上次更新”仍是 B10 的 23:34:11.302 / 89，所以看起来“仍显示已更新”。23:34:23.701 后才会读到 B11 的新 `last_run`，数值仍是 89。
- 因此 23:34:22 不是“又更新了一次”，而是**上一批的状态在下一批运行期间保持显示**；真正的新完成点是 23:34:23.701。

循环停止：

- B18 结束于 23:35:48.900 后不再有新批次；`fnos_sync_history.json` 与 `fnos_sync_state.db` 的 mtime 均为 23:35:48。
- 同期没有 `scheduled` 或 `scrape-batch` 批次，`JAVSP_FNOS_CRON=5 2 * * *` 的下一次执行不在 23:35。循环停止与前端页面不可见/关闭后停止轮询一致，而不是定时器继续触发。

## 4. 触发源与根因

### 4.1 分类

| 假设 | 结论 | 证据 |
|---|---|---|
| 定时任务 | 否 | 23:32–23:35 无 `scheduled` 批次；cron 为 02:05 |
| 刮削后自动同步 | 否 | 无 `scrape-batch` 批次；`auto_sync_pending` 无对应记录 |
| 人工重复点击 | 否（仅 1 次人工全库） | 1 条 `mode=full`、17 条 `mode=resume`；resume 只由服务端调度产生 |
| 重复提交 | 是（服务端自动重复提交） | 17 条 resume 由状态查询副作用触发 |
| 日志回放 | 否 | 18 个不同批次、18 组 89 条 `results`、18 段真实运行时间；目标图片 mtime 与 DB `update_time` 均变化 |
| 重复业务写 | 是 | 每批 89 条 `handle_nfo`，每批重写 178 张 WebP，并更新 `update_time` |

### 4.2 代码路径

1. `GET /api/fnos-bridge/status` 调用 `manager.start()`：
   - `javsp_web/fnos_bridge_api.py:72-75`
2. `start()` **每次调用**都执行 `sync_state.recover_interrupted()`：
   - `javsp_web/fnos_bridge/manager.py:160-169`
3. `recover_interrupted()` 不看进程归属，把所有 `status='running'` 的批次改成 `interrupted`：
   - `javsp_web/fnos_bridge/state.py:398-405`
4. 若状态请求落在某批运行期间，`start()` 设置 `_resume_due = now + 5`；该批实际运行约 11.4 秒，结束时 5 秒期限早已过期，`_tick` 立即启动 `mode=resume`：
   - `manager.py:226-235`
5. 前端在 `syncing || auto_sync_pending || resume_pending` 时每 1 秒请求一次状态：
   - `frontend/src/pages/FnosBridge.tsx:89`
   - `refetchIntervalInBackground: false`，页面隐藏时停止轮询：`frontend/src/query.ts:22-28`
6. 初始全库批次的 `scope=full` 被 `_resume_scope` 继承；resume 仍走 full 分支，`_candidates` 直接返回全部 89 个 NFO，绕过未变更跳过：
   - `runner.py:260-266`（scope=full）
   - `runner.py:560-561`（begin_batch）
7. `sync_artwork` 每次无条件重新编码并覆盖目标 WebP：
   - `runner.py:75-88`（`Image.save(..., "WEBP", quality=..., method=4)`）
   - `runner.py:91-123`（poster q90、fanart q88）
8. `update_item` 与 `update_artwork` 每次都写 `update_time`：
   - `javsp_web/fnos_bridge/trimdb.py:226-233`
   - `trimdb.py:371-375`

### 4.3 为什么是 17 次而不是无限

- 状态请求每 1 秒一次；`recover_interrupted()` 只在该批已经 `begin_batch` 之后才会看到 `running`。如果某次运行期间没有状态请求落在 `begin_batch` 之后，就不会再排 resume，循环自然结束。
- B18 之后没有新批次，符合“页面隐藏/关闭后 1 秒轮询停止”或“最后一次请求未命中 running 窗口”。这不是定时器停止，而是副作用链断开。

## 5. 脱敏计数

| 指标 | 计数 | 依据 |
|---|---:|---|
| 23:32–23:35 运行批次 | 18 | history / batches |
| 其中 full | 1 | B01 |
| 其中 resume | 17 | B02–B18 |
| 每次候选 | 89 | `found/checked` |
| `handle_nfo` 调用 | 1,602 | 18×89；每条结果一条 detail |
| 影片条目 SQL UPDATE | 1,602 | 每个 `handle_nfo` 一次 `update_item` |
| 封面/背景 SQL UPDATE | 1,602–3,204 | 每片 item + 目录 item；目录 item 是否存在依库而定 |
| 目标 WebP 文件写入 | 3,204 | 89×2×18；每条 detail 均为“图片 2” |
| 增量队列（pending） | 0 | 每批前后 0；`pending` 表 0 行 |
| baseline 条目 | 89 | `baseline_entries=89` |
| 最后一次更新 | 23:35:48.900 | B18 `finished_at` |
| 失败/跳过 | 0 / 0 | 1,602 条结果全部“完成” |

说明：

- 影片 SQL 只统计 `handle_nfo` 的 `update_item`。演员/标签写入在首轮后基本为 no-op（`link_person` 先查存在、`set_tags` 先查存在），未单独计数；本次 1,602 条 detail 的标签数均为 0。
- 图片 SQL 的目录 item 计数是上限：`find_directory_item` 可能返回影片自身，代码在 guid 相同时不会二次更新。因此写“1,602–3,204”，不虚报为确定值。
- `update_time` 每次都会被改写，这是 FNOS 界面认为“已更新”的直接原因之一。

## 6. 核心场景：源 poster 与飞牛目标 WebP

### 6.1 方法

- 对 `entries` 的 89 个条目，按 `item_guid` 计算目标相对路径：
  `/<md5(guid)[0:2]>/<md5(guid)[2:4]>/poster-<guid>.webp` 与 `fanart-<guid>.webp`。
- 目标目录：`/vol2/trim.media/img`（容器 `/trim/img`）。
- 源图：`/vol1/1000/飞牛影视/11/<dir>/poster.jpg` 与 `fanart.jpg`（或 `cover/background/backdrop`、`extrafanart` 回退）。
- 用本地 Pillow 12.3.0、libwebp 1.6.0 按应用同参数重编码：`convert("RGB")`、`WEBP`、poster `quality=90`、fanart `quality=88`、`method=4`。
- 用 `file.prop` 批量读取 178 个目标文件的 `size/mtime/btim`。

### 6.2 结果

| 指标 | 计数 |
|---|---:|
| 条目 | 89 |
| 源 poster / fanart 存在 | 89 / 89 |
| 目标 poster / fanart 存在 | 89 / 89 |
| 目标文件总数 | 178 |
| 缺失 | 0 |
| 源图缺失/复制失败 | 0 |
| 期望大小 = 目标大小 | **178 / 178** |
| 大小不一致 | 0 |
| 目标总字节 / 期望总字节 | 17,032,438 / 17,032,438 |
| 目标 mtime 落在最后一轮 | 176 |
| 目标 mtime 在前一轮尾部（23:35:37） | 2 |
| 源图 mtime 早于目标 | 178 / 178 |

目标 mtime 分布（全部 178 个文件）：

`23:35:37:2, 23:35:38:18, 23:35:39:14, 23:35:40:17, 23:35:41:19, 23:35:42:18, 23:35:43:13, 23:35:44:19, 23:35:45:17, 23:35:46:19, 23:35:47:19, 23:35:48:3`

即最后一轮在 23:35:37–23:35:48 内把 178 张全部重写；2 张在 23:35:37（上一轮尾部），仍在循环窗口内。没有“只更新一部分”的迹象。

### 6.3 哈希说明（重要限制）

- 已为 178 张源图计算“同参数重编码后的期望 SHA-256”，共 178 个值（其中 176 个唯一，存在两组源图完全相同的重复）。
- **目标文件的 SHA-256 未能读取**：`trim-cli` 没有文件内容/哈希读取端点；`file.download-url` 的签名 URL 被脱敏；`file.prop` 只有大小/时间；目标目录不在可读 SMB 共享内；FNOS 媒体图片接口返回 `Auth Failed`。
- 因此本次的“内容一致”证据是 **178/178 大小完全相等 + 源图字节未变 + 同版本 Pillow/libwebp 同参数确定性编码**，不是目标字节哈希。若验收要求逐字节 SHA-256，需要另开只读导出通道（例如经 FNOS 媒体 API 授权读取，或由有权限的只读共享导出目标文件）；在现有权限下不能声称已比对目标哈希。

### 6.4 影片/目录引用与显示缓存

- 89 个条目均有 `item_guid`，`entries.status=succeeded`、`mode=resume`；89 个 NFO/video 路径一一对应，未出现 `failed` 或 `skipped`。
- 代码对每个影片 item 更新封面/背景后，还会用 `find_directory_item(host_directory)` 更新目录 item（`runner.py:116-123`）。目录 item 的 guid 未在本次可读数据中保存，故“目录引用 89 条”是代码路径推断，不是独立计数。
- 目标图片 mtime 在每轮被刷新；`update_time` 在 `update_item` 和 `update_artwork` 中都被写。`/vol2/trim.media/cache/img` 目录 mtime 为 23:47:26，说明媒体侧缓存在图片写入后还有一次刷新；但缓存内容未逐项读取。
- 截图中的“已更新”是真实 DB `update_time`/目标文件 mtime 变化，不是单纯日志回放或前端缓存。

## 7. 未知项

1. B01（23:32:12 全库）的直接触发者。`mode=full`、`resumed=0`、`auto_full=false`，与 `/api/fnos-bridge/run` 的 `mode=full` 路径一致；但没有访问日志/操作者记录，不能区分“用户点了一次全库”与“另一个已登录客户端调用”。17 次 resume 可确定为服务端自动产生。
2. 容器 stdout JSON 日志内容（276,493 字节，mtime 23:38:50）。`appcgi.dockermgr.containerLogs` 只返回 `result/rev` 元数据，未返回日志正文；文件不在可读共享内。因此没有逐行 `[INFO] 检测到未完成的同步批次` 日志证据，根因由代码 + 批次时间 + 状态库共同证明。
3. 目标 WebP 的实际 SHA-256（见 6.3）。
4. `trimmedia.db` 中 `item.update_time`、`poster_width/height`、目录 item 的 guid/路径。`trim_cli` 无数据库读取端点，`trimmedia.db` 不在可读共享内。
5. FNOS 媒体显示缓存的实际键/失效行为；只看到了目标 mtime 和缓存目录 mtime。
6. 没有读取 `users.json`、session、token 或任何凭据；没有尝试登录应用 API（`/api/fnos-bridge/history` 返回 401）。

## 8. 对 B/C/D 的输入

### B（飞牛与片库识别）

- 89 个 NFO 在 18 次全库/恢复中均匹配成功，`failed=0`、`skipped=0`；本次循环不是片库识别错误导致的。
- 全库分支每次重新 `collect_nfo_files` 并计算 89 个签名；单批约 11.4 秒。B 可把“89 条 / 11.4 秒”作为本机基线，但不要把该数字当作性能承诺。
- 需要 B 关注的是 **resume 继承 full scope**：一次全库被中断后，恢复不会降级为增量；`_candidates(scope="full")` 直接返回全部 NFO，签名未变也不会跳过。若 B 要收敛全库/增量，需明确 resume 的 scope 选择。

### C（剧照与补图）

- `sync_artwork` 当前不是幂等的：每次 `handle_nfo` 都重新编码并覆盖 2 张目标 WebP；18 轮共 3,204 次写入，即使源图 mtime/大小未变。
- 目标大小与源图同参数重编码完全一致（178/178），说明写出的内容本身正确；问题在于**重复写**，不是写错。
- C 可考虑：目标文件存在且源图签名未变时跳过；或先比较目标 size/mtime 与期望再写；保留“源图变化必须重写”的路径。注意不要用目标文件大小相等作为唯一正确性判断（不同内容可能同大小），但可作为跳过重复编码的快速门槛。
- 本次没有覆盖“目标缺失/复制失败”的真实样本（0 缺失、0 失败），C 的失败回退仍需构造夹具验证。

### D（React 页面与视觉一致性）

- `GET /api/fnos-bridge/status` 目前有写副作用：`manager.start()` → `recover_interrupted()`。状态查询必须是只读的；至少要把 `recover_interrupted()` 限制在进程启动时执行一次，或让它只回收“本进程不持有”的批次。
- `FnosBridge.tsx:89` 在同步/待恢复时 1 秒轮询；在状态接口修成只读后，这个频率可以保留。修复前，任何 1 秒轮询都会把正在运行的批次标成中断并触发 resume。
- 建议 D 增加浏览器回归：打开同步页 → 触发一次全库 → 运行期间保持页面可见 → 断言只产生 1 个 full 批次，不产生 resume 链；再切到后台/关闭页面，断言轮询停止。
- “上次更新 89”应明确是 `updated` 计数，不是新增影片数；23:34:22 的显示是上一批结果，避免在 UI 上把它解释成本轮新完成。

## 9. 复现命令（只读）

```bash
# 容器与镜像
trim-cli --host 192.168.5.250 --tls-insecure docker container ls
trim-cli --host 192.168.5.250 --tls-insecure docker container inspect <container_id>

# 应用数据与时间戳
trim-cli --host 192.168.5.250 --tls-insecure +ls /vol1/1000/javsp/data
trim-cli --host 192.168.5.250 --tls-insecure file prop /vol1/1000/javsp/data/fnos_sync_history.json

# 目标图片属性（批量，只读）
trim-cli --host 192.168.5.250 --tls-insecure raw --yes file.prop \
  --json '{"files":["/vol2/trim.media/img/<aa>/<bb>/poster-<guid>.webp", "..."]}'

# 目标目录
trim-cli --host 192.168.5.250 --tls-insecure +ls /vol2/trim.media/img
```

本地分析（不写 NAS）：

```bash
# 只读复制（Windows 现有 SMB 会话）
powershell -NoProfile -Command "Copy-Item '\\\\192.168.5.250\\javsp\\data\\fnos_sync_history.json','\\\\192.168.5.250\\javsp\\data\\fnos_sync_state.db','\\\\192.168.5.250\\javsp\\data\\tasks.db' -Destination '<local-temp>' -Force"

# SQLite / JSON 只读统计
python - <<'PY'
import sqlite3, json
c = sqlite3.connect('fnos_sync_state.db')
print(c.execute("select count(*) from entries").fetchone())
print(c.execute("select count(*) from pending").fetchone())
print(c.execute("select count(*) from batches").fetchone())
PY
```

## 10. 未做与禁止项

- 未调用 `/api/fnos-bridge/run`，未触发任何同步。
- 未执行 `recover_interrupted`、未重建 baseline、未写 `fnos_sync_state.db`。
- 未修改配置、未重启/停止容器、未写 NAS 文件。
- 未读取/输出 token、密码、session；未读取影片标题并在报告中脱敏。
- 未提交代码；本报告为新增文档。

## 11. 结论

- 23:34:11 的“上次更新 89”对应 B10 的 `finished_at 23:34:11.302`；23:34:22 的“仍显示已更新”是 B11 运行期间仍展示 B10 的结果，B11 于 23:34:23.701 才完成。
- 18 次运行是 1 次全库 + 17 次服务端自动 resume；根因是状态查询调用 `manager.start()`，后者无条件 `recover_interrupted()`，把运行中的批次标成中断并排入 5 秒后的 resume；全库 scope 被继承，导致每轮重写 89 条和 178 张图。
- 增量队列始终为空；不是队列积压、不是日志回放、不是 18 次人工重复点击。
- 目标 WebP 178/178 存在且与源图同参数重编码大小完全一致；目标字节哈希在现有权限下不可读，已单独列为未知项。