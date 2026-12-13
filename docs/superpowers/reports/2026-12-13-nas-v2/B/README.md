# B — 片库缓存与 304 P0

## 范围

基线 `a39484325a7ad2dd65b9e63481904b411d3de157`，分支 `perf/nasv2-B-library`。
只改 `javsp_web/library.py`、`tests/test_library_catalog.py`（两处测试接缝）、
`tests/test_library_overview_cache.py`、`tests/bench_library_overview.py` 与本目录报告。
`server.py` 未改，接线 diff 见下文。

> 计划文档 `docs/superpowers/plans/2026-12-13-javsp-nas-v2.md` 在基线提交和所有本地
> ref（`git log --all -- <path>`）中都不存在；仓库里只有
> `2026-12-13-javsp-integration.md`。本报告按派单文本里的 §2/§3B/§4 要求执行，
> 没有引用不存在的章节原文。

## 基线量化（10,000 片，命中路径，单请求）

| 项 | 基线 |
|---|---|
| 命中仍执行的可用性检查 | 每次请求 1 次 `_missing_films`；10,005 次 `stat`（10,000 个视频 + 5 个根目录判定） |
| `overview_page` 重复工作量 | 全量 `list(items)` 拷贝；`_keys` 每片一次；查询串每片重建；`timestamp()` ISO 解析每片一次后全量排序；再切片 24 条 |
| `overview_groups` 重复工作量 | 全表扫描 + `_keys` 每片一次 + 全部分组排序；`by=actress` 每次请求解析 7.4 MB / 34,087 条 `avatar-catalog.json` |
| 304 请求序列化量 | 24 条页面 27,808 B（1k 片 27,734 B）每次 `json.dumps` + `sha256`；分组响应 157–1,721 B 同理 |
| SQL（每命中页请求） | 1 个连接 / 4 次 `execute` |

## 实现

`javsp_web/library.py`：

- **可用性检查保留、无 TTL**：命中仍然每次 `_missing_films`。归一化路径在构建时算一次
  （`_prepare_paths`），请求内只做 `stat`；`N >= 512` 时把条目切成 4 段交给共享
  `ThreadPoolExecutor`（`os.stat` 释放 GIL），结果按原顺序合并，语义与串行一致。
  “路径是否在媒体根下”按根集合缓存（配置轮换即失效）。
- **同代并发合并检查**：`_missing_shared` 让同一 collection generation 的在途请求共享
  一次 stat 结果；owner 完成后记录即移除，下个请求重新检查，因此外部删除仍即时可见。
  异常不共享，等待者自行重查。
- **不可变排序索引**：`_ordered(entry, sort, direction)` 每个 generation 只排序一次，
  之后请求按索引扫描/切片。`_Collection` 在构建时固化 `ids/added/updated/first/publish/search`。
- **分组快照**：`_group_snapshot` 每个 generation 只做一次 `_keys`/计数/封面/排序；
  请求只做 group/query 过滤和分页。`actress_scope=all` 每请求只合并已缓存的
  `name -> avatar_id` 映射（不缓存 34k 分组，限制内存）。
- **头像目录**：按文件 `(mtime_ns, size)` 缓存解析结果，只保留 `gfriends` 的
  `name -> id`。
- **响应/ETag 复用**：`overview_page_json` / `overview_groups_json` 返回
  `('W/"<sha256>"', payload)`，与服务器 `json.dumps(..., ensure_ascii=False,
  separators=(',', ':'))` 逐字节一致。键包含：
  `kind, scope(用户权限), generation(库/媒体/映射版本), 判定指纹, libraries(key,name,roots),
  metrics, 全部筛选/排序/分页参数`；页面另含 `collection` 过滤。
  容量 64 条（LRU），构建异常不写入；写入键用装配完成后的判定指纹，旧 generation
  的响应不会顶替新请求。`_collection_entry` 先做可用性校验，未通过则重建、generation
  变化，因此复用只发生在“权限 + 外部变化校验通过”之后。

容量：8 个 collection、6 个排序索引、8 张键表、6 个分组快照、64 个响应；均按 LRU/清空
截断。

## 基准（`tests/bench_library_overview.py`）

合成 303 / 1,000 / 10,000 片本地目录（真实文件 + 真实 `stat`），命中路径，3 次预热后
30 次采样；每个数字是 3 轮“基线→候选”交叉运行的中位数（单轮原始值见 JSON 的
`p95_runs`）。完整数据见 `baseline.json` / `candidate.json`，正确性摘要（逐 ID、total、
排序、分组计数、warnings、metrics 的 SHA）三档规模全部逐项一致。

10,000 片（毫秒）：

| 请求 | 基线 p95 | 候选 p95 | 降幅 | 基线 p50 | 候选 p50 |
|---|---:|---:|---:|---:|---:|
| page head (24) | 375.58 | 178.20 | 52.6% | 323.58 | 133.16 |
| page middle | 327.74 | 144.92 | 55.8% | 293.52 | 116.33 |
| page query | 591.54 | 146.02 | 75.3% | 505.63 | 118.15 |
| page group | 504.09 | 164.42 | 67.4% | 388.45 | 133.69 |
| groups all | 470.54 | 148.74 | 68.4% | 380.13 | 132.65 |
| groups actress | 546.14 | 168.34 | 69.2% | 457.28 | 139.10 |
| groups library | 672.91 | 193.84 | 71.2% | 550.61 | 150.20 |

1,000 片降幅 45.3%–78.2%。303 片 p50 全部下降，但 p95 进入噪声区（页面中间/搜索分别
−3.5% / −28.1%，绝对差 0.5–5 ms，重复运行方向不稳定）；300 片规模下 303 次 `stat` 已
是主体成本。万片热路径目标（≥30%）达到；剩余成本几乎全是每请求约 10k 次 `stat`——
这是“外部删除即时可见”的代价，未用 TTL 换取。

冷构建（每个 generation 一次）中位数：303 片 284 → 305 ms，1k 105 → 116 ms，
10k 859 → 1,171 ms；候选在构建时预计算排序/搜索所需的派生数组，换来后续零解析的
命中路径。该成本只落在目录变更后的第一个请求上。

每请求计数（10k）：`stat` 10,005 → 10,003；SQL `execute` 4 → 3（连接数不变）；
304 路径不再序列化 27,808 B（改为命中缓存 payload/ETag）。命中计数：231 次请求中
`page_reuse` 129、`group_reuse` 96、`build` 1。

## server 接线 diff（未直接改 `server.py`）

`javsp_web/server.py` 中 `_etag_json` 之后新增：

```python
def _etag_json_parts(request: Request, etag: str, payload: bytes) -> Response:
    headers = {'ETag': etag, 'Cache-Control': 'private, no-cache'}
    if request.headers.get('if-none-match') == etag:
        return Response(status_code=304, headers=headers)
    return Response(payload, media_type='application/json', headers=headers)
```

`tasks()` 的 `view == 'overview'` 分支（约 1602–1606 行）：

```diff
     if view == 'overview':
         # created_at is the pre-fix name for the entry sort; it now means first entry.
-        return _etag_json(request, film_library.overview_page(limit or 24, offset, overview_libraries(),
-            group_by=group_by, group=group, query=query, sort='added_at' if sort == 'created_at' else sort,
-            direction=direction, collection=collection))
+        etag, payload = film_library.overview_page_json(
+            limit or 24, offset, overview_libraries(),
+            group_by=group_by, group=group, query=query,
+            sort='added_at' if sort == 'created_at' else sort,
+            direction=direction, collection=collection,
+            scope=f"{_.get('username')}:{_.get('role')}")
+        return _etag_json_parts(request, etag, payload)
```

`task_overview_groups()`（约 1631–1636 行）：

```diff
     libraries = overview_libraries()
-    result = film_library.overview_groups(by, offset, limit, query.strip(), libraries, actress_scope=actress_scope,
-                                          group=group.strip())
-    result['libraries_available'] = bool(libraries)
-    return _etag_json(request, result)
+    etag, payload = film_library.overview_groups_json(
+        by, offset, limit, query.strip(), libraries, actress_scope=actress_scope,
+        group=group.strip(), scope=f"{_.get('username')}:{_.get('role')}")
+    return _etag_json_parts(request, etag, payload)
```

`_` 是 `Depends(current_user)` 的注入名；若改名为 `user`，相应替换。两处返回值与现有
Header 完全一致（`ETag`、`Cache-Control: private, no-cache`、304 无 body）。
`_etag_json` 继续服务 `list_task_summaries` 分支。`extension_api.py` 只用
`library._collection`，不受影响。

## 正确性对照

`tests/test_library_overview_cache.py`（14 项）锁定：payload/ETag 与服务器序列化逐字节
一致；重复请求复用同一 payload 对象；同代并发只做一次可用性检查；外部删除/新增/改名/
媒体服务失败与恢复/库配置轮换/手动合集判定/合集规则变更都会换 ETag 和内容；所有排序方向的分页切片
等于全量排序切片；分组分页等于全量分组切片；容量上限；装配异常不缓存；装配期间丢失
generation 的请求不会回写过期 payload。

基准的 `digests` 在三档规模、七种请求上与基线逐项相等。

## 未测 / 风险

- 基准是本地 NTFS；真实 SMB/NAS 的 `stat` 延迟、并发上限未测。
- `server.py` 未接线，端到端 304 未在本分支跑（库层已保证字节与 ETag 一致）。
- `actress_scope=all` 仍需每请求合并 34k 头像条目（只省掉 JSON 解析），未计入候选收益。
- 未做内存剖析；估算：头像映射 ~3–5 MB，响应缓存 ≤64×~28 KB ≈ 1.8 MB，
  排序索引 6×10k int ≈ 2.4 MB。
- 现有测试里两处 `GfriendsTests` 改为 patch `_collection_entry`（内部接缝变化，
  行为断言未改）。

## 回退

基线 SHA `a39484325a7ad2dd65b9e63481904b411d3de157`；本分支三个提交
（测试 / 实现 / 报告）可整体 revert，`server.py` 未动。