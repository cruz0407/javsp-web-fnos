# 影片详情 NFO 判定修复

## 结论

影片详情的「无 NFO 记录」是误判。原判定只读取任务记录（`availability.nfo` 与 `file_organizer.generated_files`），从不查看影片目录里的实际文件：

- 普通刮削任务的详情数据没有 `availability.nfo`；只有扫描决策才带这个字段。
- 旧任务、外部工具写入、或任务未记录 `generated_files` 的 NFO，即使文件就在目录里，也会显示「无 NFO 记录」。
- 反过来，任务报告里有生成记录、但文件已不存在时，仍显示「任务报告已生成」。

## 复现

隔离临时目录：

- `ABC-123.mp4` 与真实 `ABC-123.nfo`；
- 构造 `succeeded` 任务，只有 metadata/output 进度事件，没有 `file_organizer`；
- 修复前 `get_task` 不返回任何 NFO 字段，前端落入 `无 NFO 记录`；
- 生产 `46b43c2` 的 `frontend/src/pages/Film.tsx`（旧详情）与 `javsp_web/tasks.py:get_task`、main `a04704b` 的 `frontend/src/features/film/FilmDetail.tsx` 使用同一判定。

## 修复

- `javsp_web/tasks.py` 新增 `_nfo_presence`：详情打开时对任务目录做一次列举（不扫描媒体树），返回 `nfo_status` 为 `present` / `missing` / `unknown`，并给出 `nfo_file`。
  - 识别与视频同名的 NFO（大小写不敏感）、`movie.nfo`、目录中唯一的 NFO。
  - 目录不存在/不可读/未映射，或多个 NFO 无法对应本片时，返回 `unknown`，不猜测。
- `get_task` 将磁盘结果附到详情响应；磁盘文件优先于旧任务记录，`generated_files` 证据保留。
- `frontend/src/features/film/nfo.ts` 集中文案：
  - 已存在 → `已存在 · <路径>`
  - 目录可读且无 NFO → `目录中没有 NFO`
  - 不可确认 → `无法确认 · 目录不可读、未映射或 NFO 无法对应本片`
  - 旧记录：`任务报告已生成 …（目录不可读，未核对）`、`任务报告曾生成 NFO，但目录中已找不到`
  - 扫描索引和历史媒体条目保留各自文案，未检查时不再说成「没有」。
- 不改变 NFO 写入/整理语义，不删除旧记录，不修改权限；只在详情请求增加单目录列举。

## 验证

| 检查 | 结果 |
| --- | --- |
| `python -m pytest -q tests/test_task_store.py tests/test_library_catalog.py tests/test_task_scans.py tests/test_media.py tests/test_cover_progress.py tests/test_incremental.py` | 163 passed，18 subtests |
| `npm --prefix frontend test` | 43 passed |
| `npm --prefix frontend run typecheck` | 通过 |
| `npm --prefix frontend run build` | 通过 |
| `python -m compileall -q javsp_web/tasks.py` / `git diff --check` | 通过 |

新增覆盖：真实 `.nfo` 存在、目录无 NFO、目录不存在（未映射）、`iterdir` 权限错误、`movie.nfo`/大小写命名、多个无关 NFO 不冒认、旧 `generated_files` 记录、清理任务历史后从媒体库记录读取，以及前端文案分支。

## 生产差异

- 生产基线 `46b43c2` 使用旧 `frontend/src/pages/Film.tsx`，同一 `reportedNfo` 判定；后端 `get_task` 也没有 `nfo_status`。本次修复位于 main 线的 `fix/nfo-record-detection`，需重新构建后才会在生产生效。
- 本机未挂载生产媒体目录（`/vol1`、`/vol2` 不存在），生产只读核对通过本地提交 `46b43c2` 完成，未触碰 NAS 文件或配置。

## 未验证

- 真实 NAS 的权限/路径映射现场（无挂载）。
- 同 SHA Docker 镜像构建（本机无 Docker）。
- 浏览器预览（按任务要求不预览、不部署）。
