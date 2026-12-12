# SNOS-017 封面返工：按实际主图尺寸出 378×438 海报

分支：`fix/snos017-poster-crop`（基线 `origin/main` `6c00703`）

## 结论

生产上一轮部署记录为 `ghcr.io/cruz0407/javsp-web-fnos:sha-ed6742d`，镜像 ID
`sha256:049af2e38bdf…`，RepoDigest `sha256:f8380372d1ad…`，revision
`ed6742d348ca148402aef69d9fa774081bcb4134`。`4e32d69`（上一轮 fanart 修复）是它的祖先，
**修复已进镜像，不是“没部署”**。本次是选择策略、海报比例和人工保护三个真实代码缺陷叠加。

## 实测证据（未写生产）

### 生产落盘文件

| 文件 | 尺寸 | 比例 | SHA-256 前 12 位 | 说明 |
|---|---|---|---|---|
| `fanart.jpg` | **800×538** | 1.487 | `d77b0316ac7f` | DMM `snos00017pl.jpg` |
| `poster.jpg` | 359×538 | 0.667 | `4ffe5e5c1985` | 旧自动中心裁剪 |
| `poster.original.jpg` | **不存在** | — | — | marker 指向它，但文件缺失 |
| `.javsp-manual-cover.json` | 记 292×438，backup `poster.original.jpg` | — | — | 15:35 的人工记录 |

### 界面实际展示的图

- 生产文件里“主图”是 **800×538**，不是 800×438；我反复核对 SMB 文件和任务记录，
  800×438 是 JavDB 主封面候选 `yxd6zX.jpg`（实测下载 800×438，比例 1.8265，
  SHA-256 前 12 位 `57e7621a4ca2`）。
- 在隔离副本中，`/api/tasks/3a53477a9a2c/backdrop` 返回的真实图片解码为 **800×438**，
  来源 `https://c0.jdbstatic.com/covers/yx/yxd6zX.jpg`；截图
  `real-snos017-378-source.png` 同时在页面上显示 `800 × 438 · 比例 1.83`。
- 旧生产副本的 `/backdrop` 解码为 800×538，截图 `real-snos017-crop.png` 顶部显示
  `800 × 538 · 比例 1.49`。**用户说 800×438、生产文件是 800×538，二者冲突**；
  本轮不宣称生产文件已经变成 800×438，而是修正“应使用哪张图”的规则并提供存量重算路径。

### “没法调整”的具体失败点

1. 任务 `973c7d2fb48f` 在 18:11 执行补图，`_retry_task_images` 自动替换 fanart 后
   `_rebuild_retry_poster` 无条件重写 poster；没有检查 `.javsp-manual-cover.json`，
   人工海报被覆盖。
2. marker 的 `poster.original.jpg` 已缺失；`cover_edit._backup_for_save` 对 marker 缺备份
   直接返回 409。编辑器保存会失败，用户看到“没法调整”。
3. 海报编辑器只以“当前海报”为源；2:3 海报套 2:3 裁剪框没有移动空间，无法换回横版主图。

## 新规则：尺寸驱动，不强制比例

### 主图选择

- `vendor/JavSP/javsp/fanart_select.py`
  - 删除 `IDEAL_RATIO`、`TARGET_RATIO_MIN/MAX`、`MIN_LANDSCAPE_RATIO`、
    `MAX_STANDARD_RATIO`、`source_rank`。
  - `geometry()` 只按真实像素：宽 > 高、宽 ≥ 640、高 ≥ 360、面积 ≥ 160×90 即为可用；
    **800×438 现在是 standard，不再标非标准/降级**。
  - `choose()` 按 metadata 源的候选顺序取第一张可用横版；不再让 DMM 800×538 因“更大”
    或“更接近 3:2”覆盖主封面 800×438。
  - `ordered_urls()` 保持原顺序，不再按来源重排。
- `download_cover` 改为 `covers → big_covers → fallback`，主封面优先；重试/补图同样按
  `cover_urls` 顺序。这样 SNOS-017 的主源 JavDB 800×438 会成为 fanart。

### 海报尺寸

项目原本并非 2:3：

- `vendor/JavSP/javsp/cropper/interface.py` 的 `DefaultCropper.crop()` 默认 ratio 1.42，
  538 高主图得到约 378×538；
- `javsp_web/tasks.py` 的 `_t66y_poster()` 明确写 `target_width, target_height = 378, 538`，
  并对 800×538 主图右侧 378 宽裁剪后输出。

因此新规则采用项目既有 **海报宽度 378 px**，高度使用实际主图高度：

| 主图 | 海报 |
|---|---|
| 800×438 | **378×438**（高度 438，宽度 378） |
| 800×538 | 378×538 |
| 800×450 | 378×450 |
| 1280×720 | 378×720 |
| 竖版 438×800 | 378×800 |
| 宽 < 378（如 320×180） | 保持 320×180，不放大 |

实现：`vendor/JavSP/javsp/poster_crop.py` 的 `POSTER_WIDTH = 378` 与 `crop_poster()`；
右侧裁剪（与既有 cropper/主图人物位置一致）。`javsp_web/cover_edit.py` 的
`POSTER_WIDTH = 378` 与 `default_crop()` 使用相同规则；删除了 `COVER_RATIO = 2/3` 及
`_crop()` 的 2×3 整数单位强制。前端 `CoverEditor.tsx` 删除 `POSTER_RATIO = 2/3`，
默认裁剪 378×源高，裁剪框可自由改变宽高。

`process_poster` 不再旋转宽图：800×438 直接裁成 378×438；FC2/无码保留既有 face-aware cropper，普通影片走 378 宽实际高度。

## 人工保护与编辑器

- `_retry_task_images` 检查 `manual_poster_preserved`；替换 fanart/记录来源时保留人工 poster。
- marker 存在但备份缺失时，`_backup_for_save` 用当前 poster 重建备份，不再 409；
  `info.backup_missing` 在界面明确提示。
- 海报编辑器新增「当前海报 / 横版主图」来源切换；从横版主图保存时写 poster 并记录
  `source=fanart / source_width / source_height`；fanart 文件不变。
- 裁剪框自由拖动/缩放，实时预览；保存后刷新任务、影片详情、列表；恢复原图清 marker。

## 验证

### 后端

```sh
PYTHONPATH="$PWD;$PWD/vendor/JavSP" python -m pytest -q \
  tests/test_poster_crop.py tests/test_cover_edit.py tests/test_fanart_selection.py \
  tests/test_cover_progress.py tests/test_core_pipeline.py tests/test_sakura_artwork.py \
  tests/test_same_site_crawlers.py tests/test_incremental.py tests/test_placeholder_artwork.py
# 116 passed, 39 subtests passed
```

覆盖：800×438/800×538/800×450/640×480/竖版/320×180；主源顺序；800×438 不再非标准；
800×438→378×438；800×538→378×538；窄图不放大；人工标记保护；备份重建；从 fanart 保存/恢复。

### 前端

```sh
npm --prefix frontend run typecheck   # passed
npm --prefix frontend test            # 96 passed
npm --prefix frontend run build       # passed
```

### Playwright

```sh
PYTHON="$(which python)" NEXT_COVER_EDIT_SCREENSHOTS=docs/reports/snos017-poster-crop/screenshots \
  node tests/next_cover_edit_browser.cjs
# cover editor: desktop/mobile rotation, free crop, restore, landscape, FC2, broken image, privacy passed

PYTHON="$(which python)" NEXT_SCREENSHOTS=docs/reports/snos017-poster-crop/screenshots \
  NEXT_SCREENSHOT_PAGES=organize,task,detail-fanart-hero,detail-replaced,detail-missing-fanart \
  npm --prefix frontend run test:browser
# desktop/mobile 主预览 passed
```

### 真实 SNOS-017 数据端到端（临时副本，未写生产）

使用真实 JavDB 800×438 主图（sha12 `57e7621a4ca2`，131533 bytes）和旧 438×800 海报：

| 阶段 | 主图 | 海报 | marker |
|---|---|---|---|
| 打开 | 800×438 | 438×800（旧旋转错图） | 无 |
| 编辑器保存 | 800×438 | **378×438** `0d6cfcfa0392` | source `fanart`，backup 存在 |
| 刷新后 | 800×438 | 378×438 | 仍为人工 |
| 影片详情 | — | 请求缩略图 360×417，实际文件 378×438 | — |

浏览器网络请求：`/api/tasks/3a53477a9a2c/backdrop` 解码 **800×438**，来源
`https://c0.jdbstatic.com/covers/yx/yxd6zX.jpg`。桌面 1440×900、手机 390×844 均无横向溢出。
截图：`real-snos017-378-source.png`、`real-snos017-378-crop.png`、
`real-snos017-378-after.png`、`real-snos017-378-reload.png`、
`real-snos017-378-detail.png`、`real-snos017-378-library.png`、
`real-snos017-378-mobile-crop.png`、`real-snos017-378-mobile-after.png`。

### 存量重算/替换路径

对已有 SNOS 任务执行图片重试/补图（或重新刮削）时：

- 旧 fanart 800×538 `d77b0316ac7f`，旧生产 poster 359×538 `4ffe5e5c1985`；
- 重试后 fanart **800×438** `57e7621a4ca2`，poster **378×438** `0d6cfcfa0392`；
- `image_sources.fanart_source.url` 更新为 JavDB 主封面；
- 若存在人工封面 marker，则只更新 fanart，poster 字节不变（单测覆盖）。

## PR / main / Docker / 生产

- 返工代码：`b1ea5fddeb2944c6b9a2d416b4c0f19796b28767`。
- PR #3 合并：`90a27e44c6188f23820d4d675ebacce46c0be29d`。
- 分支 Docker：run `48973617002` 在 `b1ea5fd` 上 success。
- main Docker：run `48974472881`（`90a27e44`）与 `48975949149`（文档 `f74cf4e`）均 success。
- 镜像：
  - `ghcr.io/cruz0407/javsp-web-fnos:sha-90a27e4`，digest
    `sha256:fca75dc15e4ecc5927dc293aaf19fd177bde168169a98cb5a5b8ba44b9557cd7`
  - 生产最终 `sha-f74cf4e`，ImageID `sha256:88e8d8efaf83…`，digest
    `sha256:5729f9dd4e3227d05902653575da52ee6fd9f8c1ab259cf445545f6fb6b9e34f`；
    revision `f74cf4e`，代码包含 `b1ea5fd`。

### 生产切换

- 切换前：容器 `javsp-web-fnos`，镜像 `sha-ed6742d`，ImageID `sha256:049af2e38bdf…`，
  digest `sha256:f8380372d1ad…`。
- 备份：`/vol1/1000/javsp/backup-20261212-poster/data`（51 MB）；切换前 inspect
  `docs/reports/snos017-poster-crop/prod/container-before-20261212-poster.json`。
- 使用 `trim-cli --host 192.168.5.250 --tls-insecure`：
  `docker image pull` 成功后 `image inspect` 核对 digest；通过 `docker request
  appcgi.dockermgr.composeBuild` 重建 Compose 项目，保留：
  - `/dev/dri/renderD128`、`/dev/fuse`
  - 5 个 bind（`/app/data`、`/video`、`/trim/db`、`/trim/img`、`/certs:ro`）
  - 8090/8091、bridge 网络 `javsp-web-fnos_default`、29 项环境变量
- 切换后 inspect：`docs/reports/snos017-poster-crop/prod/container-after-20261212-poster.json`。
- 无需登录接口：`/health` 200（HTTP/HTTPS）、`/` 200、`/next` 200、`/classic` 200、
  `/assets/next/app.js` 200、`/api/auth/me` 401。

### SNOS-017 重试与落盘

用同镜像的一次性后台容器调用生产 `_retry_task_images` + 横版主图保存（不依赖 GUI）：

- source 更新为 JavDB `https://c0.jdbstatic.com/covers/yx/yxd6zX.jpg`，800×438，
  sha12 `57e7621a4ca2`。
- `fanart.jpg` 落盘 **800×438**，sha12 `57e7621a4ca2`。
- `poster.jpg` 落盘 **378×438**，sha12 `487772689f06`。
- marker `source=fanart`、`source_width=800`、`source_height=438`、`width=378`、`height=438`；
  原 359×538 海报备份为 `poster.original.jpg`（sha12 `4ffe5e5c1985`）。
- 重试日志：`docs/reports/snos017-poster-crop/prod/retry-snos-20261212.log`。

### 回滚

1. 把 `/vol1/1000/javsp/compose-smart-plan/docker-compose.yml` 的 image 改回
   `ghcr.io/cruz0407/javsp-web-fnos:sha-ed6742d`；
2. `trim-cli --host 192.168.5.250 --tls-insecure docker request
   appcgi.dockermgr.composeBuild --json '{"project_name":"javsp-web-fnos"}' --yes`；
3. 如需恢复数据，先停容器，把 `/vol1/1000/javsp/backup-20261212-poster/data`
   覆盖回 `/vol1/1000/javsp/data`，再启动。
4. 旧容器 inspect 在 `container-before-20261212-poster.json`。

## 未验证项

- 生产 UI 未登录，未直接点按详情页；落盘文件尺寸/哈希与隔离同代码 Playwright
  截图共同作为证据（`real-snos017-378-detail.png` 等）。
- 影片库/详情小缩略图仍受既有 CSS `aspect-ratio` 容器影响（详情 2:3、库卡 7:10），
  但落盘 poster 实际是 378×438；未改全局卡片比例。
- 生产当前镜像为 `sha-f74cf4e`（main 文档提交构建，代码同 `b1ea5fd`），不是
  `sha-90a27e4`；两者代码一致，digest 已分别记录。
## 未验证 / 部署阻塞

- 生产切换**未完成**：本机无 SSH/Docker CLI；NAS 的 fnOS Web 需要登录，Chrome 的 fnOS
  session 已过期，`https://192.168.5.250:5666/` 跳转 `/signin`。无法在没有 fnOS 凭据或
  前台登录的情况下执行 Compose/容器切换。
- 生产文件仍是旧状态：`fanart.jpg` 800×538、`poster.jpg` 359×538；未触发 SNOS-017 重试。
- 生产无需登录接口仍为 `http://192.168.5.250:8090/health` 200、`/api/auth/me` 401。
- 已准备的回滚点：当前生产镜像 `sha-ed6742d`（旧 digest `f838…` 来自上一轮部署记录）；
  切到 `sha-90a27e4` 前应备份 `/vol1/1000/javsp/data` 与容器 inspect，回滚即把 Compose
  `image` 改回 `sha-ed6742d` 并重建容器。
- 影片库/详情的小缩略图仍受既有 CSS `aspect-ratio` 容器影响（详情 2:3、库卡 7:10），
  但落盘文件是 378×438；未改全局卡片比例，避免影响其它影片。
