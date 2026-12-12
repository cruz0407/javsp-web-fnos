# 路线 B：飞牛与片库识别 P0

基线 `cruz0407/javsp-web-fnos` main `8e8f31b3c7190a0b9b9fdeb6f41812ea8786b80b`（2026-12-13）。
分支 `feat/integration-B-fnos`，未推送 main。

## 提交

| 提交 | 内容 |
|---|---|
| `27ba13d501488fd3839bf3e3c1609fe20c306e69` | test(fnos)：锁定片库候选匹配的同名、大小写与伪视频目录 |
| `e26944a529143de0b1d62024687481f18c473463` | refactor(fnos)：用纯匹配函数统一 NFO 与正片对应 |
| `a65910a949dd705eb1b35c399e3d64116e6f68f2` | fix(fnos)：多点文件名只去一次扩展名，保持完整 stem |

只改本路文件：`javsp_web/fnos_bridge/video_match.py`（新增）、`runner.py`、`state.py`、
`tests/test_fnos_video_match.py`（新增）、`tests/test_fnos_incremental.py`、本报告。
未改路由、CSS、依赖、CI、共享脚本或其他路线文件。

## 问题（基线实测）

`runner.find_videos` 与 `state._video_for_nfo` 各有一套选片规则，分歧点：

1. `find_videos` 的同名分支只比较原样大小写，且不检查是否为文件。目录名恰好等于 NFO 基名
   加视频扩展名（如 `movie.nfo` 旁的 `movie.mp4/` 目录）会被当作正片返回。
2. `handle_nfo` 的“混合目录”判定按扩展名统计名单，不区分文件与目录。一个伪装成 `.mp4`
   的目录会让单片目录被当成多片目录：跳过 `allow_directory` 回退，并禁止封面绑定。
3. 同一番号两套文件（`ABC-123.mp4` + `ABC-123.mkv`）的同名分支依赖 `os.listdir` 顺序，
   不同枚举顺序会写入不同条目。
4. `state._video_for_nfo` 用 `iterdir + is_file + casefold`，与 runner 的同名/大小写语义不同。

新增测试在基线代码上实测失败（导出 `8e8f31b` 树后只替换测试文件）：

```
FAILED test_directory_named_like_the_nfo_is_never_the_video        (updated 0 != 1)
FAILED test_pretend_video_directory_does_not_make_the_folder_mixed  (webp 0 != 1)
FAILED test_enumeration_order_cannot_switch_the_written_file        (mp4 vs mkv)
FAILED test_same_name_ignoring_case_wins_in_a_flat_folder           (updated 0 != 1)
```

## 实现

- `video_match.match_video(base_name, candidates)`：纯函数，只接收 `(路径或文件名, 是否真实文件)`
  候选，自行排序，不再访问文件系统。同名（`casefold`）优先；否则只接受同一
  `scrape_status.movie_file_key` 的整组候选（CD1/CD2 可共用 NFO）；多片且无同名返回
  `AMBIGUOUS` 及原因。`VideoMatch.representative` 为排序首片。
- `video_match.folder_mixed(candidates)`：只统计真实文件，伪装成视频扩展名的目录不再影响
  混合判定。
- `runner.handle_nfo`：保留“一个目录只 `listdir` 一次”，新增 `_video_candidates` 对每个
  视频扩展名候选最多一次 `os.path.isfile`（无新增 SQL、无网络访问）；保留多候选依次查库，
  歧义时按原提示“目录内有多部影片……”跳过。删除只有此处使用的 `find_videos`。
- `state._video_for_nfo`：改为调用同一纯函数，保留单一代表语义（排序首片），歧义/无片返回空。
- `state.signature`：签名中的视频与字幕集合收敛到匹配到的同片文件；歧义时保留整目录，
  避免“签名覆盖 A+B、实际只写 A”。单片目录的签名字节不变。
- 路径映射（`trimdb.to_host_path`）、播放记录（`playback.py`）与删除规则
  （`database_delete.py`）未改。

## 验证命令与结果

基线（`8e8f31b`，计划中的 B 命令）：

```
python -m pytest -q tests/test_fnos_bridge.py tests/test_fnos_incremental.py \
  tests/test_fnos_path_map.py tests/test_fnos_database.py tests/test_library_catalog.py
100 passed in 12.75s
```

改后（同命令 + 新增纯函数测试文件）：

```
python -m pytest -q tests/test_fnos_bridge.py tests/test_fnos_incremental.py \
  tests/test_fnos_path_map.py tests/test_fnos_database.py tests/test_library_catalog.py \
  tests/test_fnos_video_match.py
125 passed in 13.09s
```

多点修复后（`a65910a`，同命令）：

```
python -m pytest -q tests/test_fnos_bridge.py tests/test_fnos_incremental.py \
  tests/test_fnos_path_map.py tests/test_fnos_database.py tests/test_library_catalog.py \
  tests/test_fnos_video_match.py
133 passed in 13.18s
```

调用方回归：

```
python -m pytest -q tests/test_fnos_bridge_api.py tests/test_fnos_automation.py \
  tests/test_fnos_database_delete.py tests/test_core_organization.py
44 passed in 3.47s

python -m pytest -q tests/test_collection_judge.py tests/test_daily_workflow.py \
  tests/test_discovery_subscriptions.py tests/test_javranking.py tests/test_subtitles.py
75 passed, 8 subtests passed in 14.83s
```

## 修复：多点文件名被二次剥离

`match_video('ABC-123.1080p', [('ABC-123.mp4', True), ('ABC-123.1080p.mp4', True)])`
在 `e26944a` 上返回 `ABC-123.mp4`。调用方已经只去一次扩展名：
`runner.handle_nfo` 用 `splitext(basename(nfo))[0]`，`state._video_for_nfo` 与
`state.signature` 用 `Path(nfo).stem`；`video_match.match_video` 又对 base_name
做 `splitext`，把完整的 `ABC-123.1080p` 剥成 `ABC-123`，于是精确分支命中
`ABC-123.mp4`。

修复（`a65910a`）：`match_video` 只取 basename，不再剥扩展名；候选仍只去最后一个
扩展名（`ABC-123.1080p.mp4 → ABC-123.1080p`）。同目录两个版本时，
`ABC-123.1080p.nfo` 精确选中 `ABC-123.1080p.mp4`；`movie.nfo` 面对两个不同
`movie_file_key` 仍判歧义，不猜。

新增测试：

- 纯函数（`tests/test_fnos_video_match.py`）：多点 stem 精确选中、大小写、同目录
  两版本、CD1/CD2、`movie.nfo` 歧义、不同枚举顺序。
- 实际同步查库（`tests/test_fnos_incremental.py`）：全库同步只更新
  `ABC-123.1080p.mp4` 的条目，`ABC-123.mp4` 条目不变。
- 增量签名：改写 `ABC-123.mp4` 签名不变；改写 `ABC-123.1080p.mp4` 签名变化；
  增量运行只同步后者。

修复后同一计划 B 命令与调用方回归全绿（见下）。

## 临时库行为

用临时影视库与临时 `DATA_DIR` 实测（`run_once`）：

- dry-run：修改一份 NFO 后试运行，`updated=1`，影视库写入语句 0，增量队列不变。
- 增量无变化：第二次运行 `found=0`，影视库与状态库写入语句均为 0。
- 失败保留基线：权限失败后条目仍在 `entries`，`pending=1`，影视库未写；恢复后重跑
  `updated=1`、`pending=0`，人物与关联行数不变（无重复）。
- 断挂恢复：两个媒体根其一离线时只把该根条目记为失败并保留；恢复挂载后 `found=0`、
  `unchanged=2`，条目未被重写。
- 空目录无结果；只有 NFO 的目录仍按目录条目回退更新（行为不变）。
- 歧义目录（`movie.nfo` + 两个不同番号）跳过 1 条，两个条目均未写。

## 1000 部对比

同一夹具（1000 个单片目录、1000 条 item）分别在 `8e8f31b` 导出树与候选树上运行同一测量脚本，
统计 `os.listdir/scandir/stat/lstat` 次数与影视库 SQL 语句数（状态库单列）。

| 运行 | 版本 | 用时 s | listdir | scandir | stat | 影视库 SQL | 影视库写 | 状态库 SQL | 状态库写 |
|---|---|---|---|---|---|---|---|---|---|
| 全库首次 | 基线 | 8.639 | 2000 | 1001 | 7026 | 9008 | 3001 | 2133 | 2008 |
| 全库首次 | 候选 | 8.664 | 2000 | 1001 | 7026 | 9008 | 3001 | 2133 | 2008 |
| 增量无变化 | 基线 | 0.332 | 1000 | 0 | 3004 | 0 | 0 | 19 | 0 |
| 增量无变化 | 候选 | 0.355 | 1000 | 0 | 3004 | 0 | 0 | 19 | 0 |
| 试运行（1 条变更） | 基线 | 0.330 | 1001 | 0 | 3004 | 9 | 0 | 19 | 0 |
| 试运行（1 条变更） | 候选 | 0.364 | 1001 | 0 | 3004 | 9 | 0 | 19 | 0 |
| 增量（1 条变更） | 基线 | 0.363 | 1001 | 0 | 3010 | 12 | 1 | 38 | 4 |
| 增量（1 条变更） | 候选 | 0.393 | 1001 | 0 | 3010 | 12 | 1 | 38 | 4 |
| 恢复后增量 | 基线 | 0.339 | 1000 | 0 | 3004 | 0 | 0 | 19 | 0 |
| 恢复后增量 | 候选 | 0.402 | 1000 | 0 | 3004 | 0 | 0 | 19 | 0 |

路径映射、播放记录与删除规则相关测试全绿；`to_host_path` 相关用例未改。单片目录下
新增的匹配为纯内存计算，目录读取、stat、SQL 与写次数均与基线一致；用时差异在噪声范围
（单次运行，未做独占计时）。

## 未验证

- 未在真实飞牛影视库、真实 SMB/挂载权限与 Linux 大小写敏感文件系统上运行；大小写用例在
  Windows 上通过 `scrape-batch` 走真实文件名验证，Linux 行为由纯函数测试覆盖。
- 权限失败用 `os.listdir`/`Path.iterdir` 抛 `PermissionError` 模拟，未构造真实 ACL。
- 未跑浏览器用例（`next_fnos_scrape_browser.cjs`）与前端；本路未改 UI。
- 1000 部为单片目录夹具，未覆盖 1000 部混合目录或全库重建耗时。

## 撤销

```bash
git revert --no-edit e26944a529143de0b1d62024687481f18c473463 \
                      27ba13d501488fd3839bf3e3c1609fe20c306e69
```

或丢弃分支 `feat/integration-B-fnos`，回到 `8e8f31b`。实现与测试分属两个提交，可单独回退
测试提交而不影响运行时行为。升级后混合目录的条目会因签名收敛重跑一次，之后保持稳定。