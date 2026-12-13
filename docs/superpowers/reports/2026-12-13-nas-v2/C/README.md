# 路线 C：详情首屏与播放 P0

基线 `a39484325a7ad2dd65b9e63481904b411d3de157`，分支 `perf/nasv2-C-detail`。
可回退点：基线 SHA 本身；本路线不含数据库迁移、不改 schema、不写生产数据。

## 1. 结论

| 项 | 基线 | 候选 | 说明 |
|---|---|---|---|
| `_film_detail` 重复读（库内独有记录） | 19 条 SQL，含 1 次冗余 `SELECT summary FROM library_films` | 16 条 SQL，0 次冗余 | 值完全一致，空值语义保留 |
| `/api/tasks/{id}` p50（本机 TestClient，20 次） | 24.81 ms | 25.88 ms | 同进程噪声范围，无收益宣称 |
| `/preview/status`（每次打开详情） | 1 次请求，p50 21–25 ms，88 B | 0 次（影片详情页） | 改用任务负载已带的服务端校验状态；任务详情页仍实时轮询 |
| `/playback` 首次打开（外部服务每次延迟 2 s） | 6032.95 ms，3 次上游调用 | 6036.55 ms，3 次 | 冷路径未变 |
| `/playback` 重复打开 p95（同上） | 6051.24 ms，每次 3 次上游调用 | 28.83 ms，每次 0 次 | 播放可用时间 6.0 s → 0.03 s |
| 详情首屏资源数/字节（1440×900 夹具） | 19 个 / 296,102 B | 18 个 / 295,935 B | 少一次 JSON 请求 |
| 首屏标题绘制（同夹具，单次） | 974 ms | 853 / 993 / 896 ms | 噪声内，**未达成 −25%** |

首屏 p95 −25% 的目标**没有**在浏览器绘制路径上达成。本夹具里首屏剩余成本是 `app.js`（gzip 105 kB）与横版主图，均在共享文件内，不属路线 C。路线 C 实际达成的是：详情请求集合少一次重复状态请求、库内独有记录的重复 SQL 归零、播放入口在重复访问下由 6 s 降到 0.03 s。

`tests/perf_route_c_detail.py` 的 `bytes` 段：详情 JSON 2,009 B、1280 横图 18,023 B、封面缩略图 7,182 B、3 张剧照各约 8.2 kB、40 帧拼图 139,779 B。拼图在本夹具中位于首屏（`.film-preview` top≈793，视口 900），因此**不延迟加载**，只保留 `loading="lazy"` + 低优先级，避免为离线屏幕额外造一套观察器。

## 2. 红测（先失败）

```
python -m pytest -q tests/test_media.py
# 基线：3 failed
#   test_repeat_playback_reads_reuse_the_cached_library_list      StopIteration（重复请求超出预期）
#   test_playback_cache_is_scoped_to_one_folder                   同上
#   test_unreachable_server_keeps_the_last_good_playback_link     ConnectionError 直接抛出
# 候选：19 passed

node tests/next_film_detail_p0_browser.cjs
# 基线：AssertionError  1 !== 0（详情页仍请求 /preview/status）
# 候选：通过；preview_status_requests 0，preview_sheet_requests 1，original_still_requests 0
```

红测对应真实缺陷：`/playback` 每次打开都重新列媒体库、再搜条目、再读服务器 id，单一外部服务延迟 2 s 时单次打开固定 6 s，且同一部片重复打开不收敛。

## 3. 改动

`javsp_web/media.py`

- 新增 `normalize_path`，与原先的本地 lambda 等价，供三处匹配共用。
- 新增 `_server_key` / `_server_libraries`：按服务器配置缓存库列表（300 s；失败 60 s），`overview_libraries` 与 `playback_links` 共用。首次失败仍向上抛出，保留原有连接诊断文案；已有成功快照时用旧快照覆盖失败窗口，不再把播放入口清空。
- `_LIBRARY_FAILURES`：失败也记 60 s，60 s 内重复打开直接复现同一异常，不再每次都等 20 s 超时。`clear_catalog_cache` 一并清空。
- `_playback_entries`：把「库列表 → 条目搜索 → 服务器 id」整体按（服务器配置、路径集合、番号、绑定 item）记忆 60 s，未命中 15 s（新入库的片无需等完整过期）；`clear_catalog_cache`（媒体库扫描、图片写入、设置变更）立即失效。缓存返回副本，调用方 `pop('server')` 不会污染缓存。
- `_server_identity`：`/System/Info` 的服务器 id 按配置缓存 300 s，避免每个链接各读一次。
- `media_sessions` / `seek_media` 不再 `pop('server')` 破坏共享结构；`seek_media` 由 5 次上游调用降为 3 次（条目、服务器 id、会话）。

`frontend/src/features/film/FilmPreview.tsx`

- 状态查询按需：影片详情页在任务负载已给出确定状态（`done/missing/failed`）时不再二次请求 `/preview/status`；`running`、状态未知、以及任务详情页（`compact`，可能的实时视图）仍轮询。点「生成预览」后 `setTracking(true)` + `invalidateQueries`，两条路径都能立即读到排队状态。
- 停止轮询只看查询自身、且只认点击之后到达的答案（`dataUpdatedAt > submittedAt`），避免把点击前的旧状态当成结果。
- 保留最近一次状态，轮询停止后不会跌回旧负载快照。
- 换片：`task.id` 变化时重置视图、尺寸、加载/失败标记、版本与轮询；`<img>` 以 `task.id + version` 为 key，切换影片不会复用上一部片的位图，旧请求随元素移除被浏览器取消。
- 拼图 `loading="lazy"`、`decoding="async"`、`fetchPriority="low"`，不抢首屏主图带宽。

`tests/next_film_preview_browser.cjs`：`running status is polled` 由 `>= 2` 改为 `>= 1`。原来第 1 次是挂载时的重复读，第 2 次才是点击后的读；现在第 1 次就是点击后的读，后续 `waitForPreviewImage` 与「进度清空」仍证明轮询持续。不是放宽到不再检查。

## 4. 需要整合者裁定的 server.py 接线（本路不改）

`javsp_web/server.py` 的 `_film_detail`（基线 1715–1719 行）：

```python
        item = get_task(task_id) or catalog_detail(task_id)
        if item is not None:
            item.setdefault('added_at', catalog_added_at(task_id))
```

`setdefault` 的默认值参数总会求值：库内独有记录的回退结果（`catalog_detail` 返回 `payload | summary`，`summary` 已含 `added_at`）仍然会新开一个连接再查一次 `library_films.summary`。建议改为：

```python
        item = get_task(task_id) or catalog_detail(task_id)
        # 键存在即保留，值为空也保留；只有缺键才回落到首次入库记录。
        if item is not None and 'added_at' not in item:
            item['added_at'] = catalog_added_at(task_id)
```

语义不变：`setdefault` 本来也不会覆盖已存在的空字符串，两种写法返回值相同（见 `added_at.returned_added_at`）。差别只有每次打开详情少一条 SQL 和一个 sqlite 连接。任务行（payload 无 `added_at`）仍需读一次，两种写法都是 16 条语句；库内独有记录 19 → 16。`tests/perf_route_c_detail.py` 同时测这两种实现，所以数值可在同一次运行里对照。

## 5. 正确性

- **本地片**：详情 200，`added_at` 与基线一致（`2026-12-12T09:05:00+08:00`），拼图 ready/缩放/灯箱由 `tests/next_film_preview_browser.cjs`、`tests/next_film_detail_browser.cjs` 覆盖。
- **媒体库片**（`media-*`）：仍走 `catalog_task`，未改；播放缓存返回新建字典，`media_sessions`/`seek_media` 的 `pop` 不再影响缓存内容。
- **慢外部**（每响应 2 s）：首次打开 6.0 s（与基线相同），重复打开 29 ms；首屏其余部分不等待它（独立请求）。
- **离线**：首次仍抛出 `ConnectionError`，`server.py` 映射为「媒体库读取失败：…」；60 s 内重复打开立即得到同一错误，不再每次阻塞 20 s。`overview_libraries` 契约不变（失败返回 `[]`）。
- **连续切片**：缓存键含归一化目录、番号与服务器配置；`test_playback_cache_is_scoped_to_one_folder` 断言两部片各自解析，不复用上一部片的 item。
- **首次入库排序**：未触碰 `film_added`/`added_at` 写入与排序；两种实现返回的 `added_at` 相同。
- **跨用户**：没有新增按用户区分的缓存；缓存内容只有媒体服务器配置与条目 id，与 `/api/library` 已返回的数据同级，`/api/tasks/{id}` 仍是登录即可读（与基线相同）。点击生成、手动合集等写操作仍走 `require_operator`。前端按 `task.id` 重置，返回后不显示上一部片的状态/图片。

## 6. 未测

- 真实 Jellyfin/Emby 与真实媒体库（只有本地桩服务器，固定 2 s 延迟）。
- Docker 冷启动与并发下的 CPU 争用；本次为单进程串行测量。
- 浏览器首屏 p95 −25%：见第 1 节，未达成，也不声称达成。
- 真机移动端渲染；`compact` 任务详情页的真机滚动性能。

## 7. 复现

```bash
python tests/perf_route_c_detail.py --label baseline   # 需在改动前运行
python tests/perf_route_c_detail.py --label candidate
python -m pytest -q tests/test_media.py tests/test_library_catalog.py tests/test_task_store.py tests/test_collection_judge.py
npm --prefix frontend run typecheck && npm --prefix frontend test && npm --prefix frontend run build
PYTHON=... node tests/next_film_detail_p0_browser.cjs
PYTHON=... node tests/next_film_preview_browser.cjs
PYTHON=... node tests/next_film_detail_browser.cjs
```

本机 `PYTHON` 环境变量指向了失效的解释器，运行浏览器脚本前需显式覆盖（见上方命令）。