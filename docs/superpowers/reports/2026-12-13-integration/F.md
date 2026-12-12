# F 路线：图片生命周期 P1

分支 `feat/integration-F-images`（工作区本地 `cruz0407/integration-F`），基线 `8e8f31b3c7190a0b9b9fdeb6f41812ea8786b80b`。

## 提交

| 提交 | 内容 |
|---|---|
| `f45eb72` | 测试先行：黑帧阈值/帧序号对照、封面写失败回滚、800×438 黑边、标记隔离 |
| `92d3fff` | 最小实现：`javsp_web/frame_quality.py`、两条抽帧路径改调用、标记写入失败回滚 |
| 本文件所在提交 | 结果记录 |

## 命令与前后值

计划命令：

```bash
python -m pytest -q tests/test_local_preview.py tests/test_local_stills.py tests/test_cover_edit.py tests/test_poster_crop.py
```

| 时间点 | 结果 |
|---|---|
| 基线 `8e8f31b` | `79 passed, 16 subtests passed in 63.88s` |
| 本路完成 | `97 passed, 32 subtests passed in 101.19s` |

新增用例在基线上先跑：`FrameQualityTests` 与 `CrossPathFrameTests` 全绿（行为锁定）。两个回滚用例在基线上如预期失败（标记写入失败后海报/横版已被覆盖、备份残留），实现后转绿。耗时增加来自新增的 FFmpeg 端到端片段（30 秒合成视频）。

## 提取的函数与调用点

新增 `javsp_web/frame_quality.py`：`black_frame(path)` 与原 `local_preview._black_frame`、`local_stills._black_frame` 函数体完全一致，常量改为 `BLACK_MEAN=12.0`、`BLACK_FLAT_MEAN=28.0`、`FLAT_DEVIATION=3.0`。模块只依赖 `PIL.Image/ImageStat`，无 FFmpeg 初始化、无全局缓存；`test_frame_quality_import_does_not_initialise_ffmpeg` 在全新解释器里验证导入它不会加载 `javsp_web.ffmpeg_hwaccel`、`local_preview`、`local_stills`。

调用点：

- `javsp_web/local_preview.py` `_accept_frame`：改为 `black_frame(candidate)`；删除本模块 `_black_frame` 与 `_BLACK_*`、`ImageStat` 导入。
- `javsp_web/local_stills.py` `_accept_frame`：改为 `black_frame(path)`；删除同名函数、常量与 `PIL.Image` 导入（该模块已无其它用途）。

按计划保留未动：两条路径各自的抽帧策略（`_pick_points` 的 inset 分别 0.2/0.15、批大小 8、重试 4 次）、缓存键（`preview-cache/<task>-<revision>.jpg`）、`MAX_FRAMES=40`/`frame_total`、`manifests`、以及 `ffmpeg_hwaccel` 的硬解回退。

## 人工保护标记、原子写入与备份的独立核对

`cover_edit` 与 `fanart_edit` 的 marker 读写和备份逻辑逐项对照后**没有合并**：

- marker 文件名与字段不同：`.javsp-manual-cover.json`（`poster`/`original_poster`/`original_width`…）与 `.javsp-manual-fanart.json`（`fanart`/`original_fanart`/`ratio`/`previous_source`…）。
- 写失败异常不同：两者的 `_write_marker` 都抛 `CoverEditError(400)`，但文案不同（“人工调整标记写入失败”/“人工横版主图标记写入失败”），且 `fanart_edit` 用 `cover_edit.CoverEditError` 反向依赖。
- 备份语义不同：`cover_edit._backup_for_save` 在备份丢失时从当前图重建并写 `backup_rebuilt`；`fanart_edit._backup_for_save` 直接 409 拒绝。`_backup_path` 对 `_safe_child` 的异常处理也不同（前者不捕获、后者捕获返回 None）。

因此只对“报告失败就必须回滚”的底层行为做了同构处理：`cover_edit._snapshot` / `_restore_output` 记录写前字节，标记写入失败时恢复输出并在本次新建备份时删除该备份；`fanart_edit.save` 的本地分支复用同一对操作。媒体库分支（media kind）不在此范围。

## 证据

- 800×438 横版：`prepare_poster` → 800×538，黑边为第 0–49 行与第 488–537 行（上下各 50 行，共 100 行），中间 438 行保留内容；`crop_poster` → 378×538。由 `test_poster_crop.py::test_800x438_gets_fifty_black_rows_above_and_below` 断言，并用脚本实测：`canvas (800, 538) black_rows 0..49 and 488..537 count 100`、`crop (378, 538)`。
- 标准 800×538 无补边、窄图 320×180 不放大、宽图 1200×720 只右裁 378 宽：由既有的 `test_standard_800x538_crop_has_no_padding`、`test_narrow_and_tall_sources_are_not_upscaled_or_padded`、`test_poster_size_is_378_wide…` 覆盖，未修改。
- 原图哈希：脚本对 400×600 海报连续保存 90°、180°，`poster.original.jpg` 的 sha256 `dd6e02393601e661…` 与原始海报一致，目录内仅一份 `poster.original.jpg`；`test_repeated_saves_keep_one_backup_and_the_original_hash` 锁定该行为。
- 标记互不覆盖：先存海报再存横版，两个 marker 同时存在、`poster`/`fanart` 字段与备份名互不相同；恢复海报只删海报 marker，横版 marker 与已编辑横版保持；随后恢复横版回到原始字节（`test_poster_and_fanart_markers_never_overwrite_each_other`）。
- 重刮：两个 marker 都在时 `tasks._retry_task_images` 不触发 `_download_retry_image`，两张图字节不变（`test_rescrape_keeps_both_manual_files_and_markers`）。
- 写失败：标记写入抛错后海报/横版字节与目录（无 marker、无新备份）恢复原样；`_atomic_bytes` 在 `os.replace` 失败时保留旧文件且不留临时文件。
- 帧判定对照：纯黑、均值 12/13/28 平场、29 平场、纹理均值 12（黑）与 16（保留）、暗景 65、调色板/RGBA/CMYK、坏图、缺图，两条路径逐项一致；同一候选序列（黑、可用、重复、平场暗、可用、坏图）两条路径都只保留第 2、5 段；`frame_total(120)=40`、`frame_total(6000)=40`。
- 端到端对照：30 秒纯黑与 `0x141414` 平场视频两条路径抛出同一句“未能从视频中提取有效画面…”，暗纹理（`eq=brightness=-0.4`）两条路径都全部保留；半黑半亮视频两条路径都跳过前段，预览日志 `X/13 帧，N 段跳过` 满足 `X+N=13`，剧照 `generated+skipped=8`。抽帧窗口对 30/90/300 秒与 8/13/40 段，两条路径的每次尝试都落在同一分段边界内。

## 未验证

- 媒体库（`kind='media'`）分支的标记写入失败回滚：媒体写入不可本地模拟，未加断言；该分支行为未改动。
- 真实 NAS/SMB、只读挂载与磁盘满：仅用异常注入模拟，未在真实共享盘验证。
- FFmpeg 硬解回退：本路未修改 `ffmpeg_hwaccel`，其行为依赖既有测试，未在本路重跑专项硬件用例。
- 前端封面编辑器：本路未改 UI，未做浏览器回归。

## 撤销

单路撤销：`git revert 92d3fff f45eb72`（或按逆序单独 revert）；撤销后 `frame_quality.py` 随实现提交删除，两条路径恢复各自 `_black_frame`，封面保存不再回滚标记写入失败。未推送 main，无部署动作。