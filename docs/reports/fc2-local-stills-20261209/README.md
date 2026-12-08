# FC2 本地抽帧剧照（#127）

- 基线：`main` `1c3e7bb`；分支：`feat/fc2-local-stills`；实现提交：`c3f2f2b`。
- 仅 FC2（`FC2-PPV-*` / `FC2-*`）可生成；自动生成默认关闭，旧预设行为不变。
- 生产未部署。

## 行为

### 预设

`summarizer.fc2_stills`：

```yaml
summarizer:
  fc2_stills:
    enabled: false   # 默认关闭；旧预设/旧 YAML 缺少此段时仍为关闭
    count: 8         # 1–24，默认 8
```

- 预设编辑器「图片与字幕」提供「FC2 本地剧照」开关与「本地剧照张数」。
- 任务创建时预设快照写入 task config；刮削成功后读取该任务自己的开关。
- 非 FC2 影片即使开启也不会抽帧。

### 抽帧

`javsp_web/local_stills.py`：

- `ffprobe` 读取时长与视频轨；没有视频轨、不可解码、短于 30 秒均返回明确中文错误。
- 可用区间为 `[5% 时长, 95% 时长]`（边距 2–60 秒），避开片头/片尾。
- 按请求张数等分区间，每段随机取点，最多 4 次尝试；整体预算 240 秒。
- 黑帧：亮度均值 ≤ 12，或近似纯色且均值 ≤ 28。
- 近似重复：复用 `javsp.artwork_validation.StillDuplicates`；已有剧照也加入去重集合。
- 输出宽度上限 1280，保持宽高比，JPEG 质量 3（ffmpeg `-q:v 3`）。
- 每张最多 20 秒，串行执行；进程内按 gallery 加锁，避免并发安装互相覆盖。
- 遇到黑帧/重复导致某段无可用画面时只跳过并提示，不阻断刮削。

### 命名、排序与幂等

- 固定目录：`<影片目录>/extrafanart/`，与下载剧照、人工剧照同一目录。
- 保留命名空间：`fc2local-001.jpg` … `fc2local-024.jpg`，三位数字补零，排序稳定。
- 清单：`extrafanart/.fc2-local-stills.json`，记录版本、源视频路径/大小/mtime、请求张数、实际文件名。
- 重复执行：
  - 源视频未变、请求张数相同、清单内文件都存在 → 直接复用，不启动 ffmpeg。
  - 源视频或张数变化 → 只备份/替换 `fc2local-*.jpg` 与清单临时文件，生成成功后原子安装。
  - `0.png`、`1.png`、`extrafanart` 内其他下载/人工剧照永不删除、不覆盖。
- 生成失败时恢复旧的一批 `fc2local-*` 文件，不影响已有剧照。

### 接口与权限

`POST /api/tasks/{task_id}/stills/generate?count=8`

- 沿用影片编辑接口的 `current_user` 权限。
- `media-*` 媒体库记录返回 400（本地目录不可保证可写；请从本地刮削记录生成）。
- 非 FC2、非 `succeeded` 状态、非 scrape 任务类型均返回 400。
- 成功后返回 `generated/reused/count/skipped/message`，并同步 `fanart_count`。
- 任务后处理失败只写日志：`FC2 本地剧照未生成：…`，任务仍为 `succeeded`。

请求示例：

```bash
curl -b cookies.txt -X POST \
  'http://127.0.0.1:8090/api/tasks/<task_id>/stills/generate?count=8'
```

响应示例：

```json
{
  "ok": true,
  "generated": 8,
  "reused": false,
  "count": 9,
  "skipped": 0,
  "message": "已生成 8 张本地剧照，当前共 9 张剧照"
}
```

### 容器

`Dockerfile` 的 `apt-get install` 增加 `ffmpeg`，并在同一构建层执行：

```sh
ffmpeg -version >/dev/null && ffprobe -version >/dev/null
```

CI 容器测试列表增加 `tests/test_local_stills.py`，在镜像内实际生成视频并抽帧。

## 抽帧样本

样本来源为 `ffmpeg` 合成的 `testsrc2` 90 秒视频（640×360，非真实影片内容），用于证明抽帧、拒绝黑帧/重复、保留已有剧照和幂等行为。

- 首次：`已生成 8 张本地剧照，当前共 9 张剧照`
- 再次：`本地剧照已是最新，共 8 张，未重复生成`
- 文件：`samples/`；尺寸/字节数见 `samples.json`。
- 尺寸：`0.png` 与 8 张 `fc2local-*.jpg` 均为 640×360。
- 单张大小：21,232–23,825 字节（JPEG）。

| 桌面 | 手机 |
| --- | --- |
| ![](desktop-fc2-local-stills.png) | ![](mobile-fc2-local-stills.png) |

| 预设桌面 | 预设手机 |
| --- | --- |
| ![](desktop-preset-fc2-stills.png) | ![](mobile-preset-fc2-stills.png) |

## 验证

在本机（Windows，真实 ffmpeg 8.1.2，Python 3.12）执行：

```sh
python -m pytest -q tests/test_local_stills.py
# 16 passed

python -m pytest -q tests/test_local_stills.py tests/test_config_validation_messages.py \
  tests/test_config_access.py tests/test_task_scans.py tests/test_cover_progress.py \
  tests/test_placeholder_artwork.py tests/test_copy_task_images.py
# 94 passed, 9 subtests passed

python -m pytest -q tests/test_multipart.py
# 22 passed, 28 subtests passed

npm --prefix frontend run typecheck
# passed

npm --prefix frontend test
# 78 passed, 0 failed

npm --prefix frontend run build
# built successfully

PYTHON=<python> node tests/next_fc2_stills_browser.cjs
# FC2 本地剧照：桌面/手机生成 8 张、重复执行幂等、非 FC2 无入口通过

PYTHON=<python> node tests/next_preset_editor_browser.cjs
# desktop/mobile preset form ... passed（含 FC2 开关默认关闭、张数 8、保存 true/6）

PYTHON=<python> node tests/next_film_detail_browser.cjs
# 详情整页布局、长标题/多演员/缺系列、真实混合尺寸灯箱固定按钮、加载占位与隐私通过
```

`tests/test_local_stills.py` 覆盖：

- FC2 识别、旧预设默认关闭、`count` 上限。
- 90 秒长视频默认 8 张、指定 5 张。
- 已有 `0.png` 保留，生成文件与人工/下载剧照共存。
- 重复执行复用；修改张数只替换 `fc2local-*`。
- 前半黑帧视频跳过黑帧且不整批失败。
- 全静态画面只保留 1 张，其余按近似重复跳过。
- 10 秒短视频、纯音频、缺失视频、非 FC2 的明确错误。
- 任务后处理启用/关闭/非 FC2/失败日志隔离。
- API 非 FC2、`media-*` 拒绝，成功响应计数。

## 未验证 / 限制

- 本机无 Docker（`docker` 命令不存在），未在本地执行镜像构建；Dockerfile 的 ffmpeg 安装与构建期校验已提交，容器 CI 结果见 GitHub Actions 运行记录（工作流 `Docker (fnos bridge)`，分支 `feat/fc2-local-stills`，`workflow_dispatch`）。
- 未使用真实 FC2 影片验证；样本为合成视频。真实站点刮削、真实 NAS 挂载目录读写未在本机复现。
- 生产环境未部署，未推送 `main`。
- 已知预存失败（与本改动无关）：`tests/test_scrape_logging.py::ParserTests::test_fc2_missing_optional_fields_preserves_title_and_cover` 在本地 `requests` 版本下因 mock `status_code=None` 报 `TypeError`。
