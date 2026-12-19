# 197 — 影片库瀑布流封面适配 1K/2K/4K（响应式列数 + 封面 srcSet）

- 基线：`origin/main` = `def11568`（半 Go）。分支：`cruz0407/197-masonry`。
- 范围：影片库瀑布流（`Masonry.tsx` / `masonry-layout.ts` / `style.css`）、`PosterCard` 封面（`ui.tsx` / 新增 `artwork.ts`）、以及为了让 `/cover/{i}?width=` 真正生效而补齐的 Go+Python 封面派生宽度（两端保持字节/语义 parity）。
- 未触碰：发现页排行榜横卡（`catalog-artwork.ts` 选图逻辑不变）、剧照/详情封面、人工验证中心、NAS 部署。

## 0. 根因

| 层 | 基线事实 | 后果 |
| --- | --- | --- |
| 列数 | `frontend/src/style.css` `.masonry{--masonry-columns:5}`，仅 1180/960/599 三个窄屏媒体查询，宽屏全分辨率固定 5 列 | 3837px 视口下每列 ~700px，卡片巨大 |
| 封面 | `PosterCard` 用 `artwork(task,'cover',0,true)`（`thumbnail=true` 固定 360×540 派生盒），无 `srcSet/sizes` | 360px 缩略图被拉伸到 700px 宽；即便缩小列数，2x DPR 下仍需 ~520px 像素 |
| 后端宽度 | 任务书假设 `/cover/0?width=` 支持派生宽度；基线实测 **Python 与 Go 的 cover 路由都不读取 `width` 查询参数**（只有 `fanart` / `backdrop` 读取），`?width=480` 返回原图或 360 缩略图 | 直接写 `width=` srcSet 会全部退化成同一张图，4K 依旧糊 |

## 1. 改动

### 1.1 响应式列数（按内容区宽度计算）

- `frontend/src/masonry-layout.ts` 新增纯函数：
  - `masonryGap(contentWidth)`：8 / 12 / 16 / 20px（随内容区变宽略增）。
  - `masonryColumns(contentWidth)`：`ceil((width + gap) / (target + gap))`，`target = clamp(215, 260, 180 + width/18)`，clamp 2–32 列。
  - `masonryLayout(width)`、`resolveMasonryLayout(current, width)`：对列数变化加 24px 死区（`MASONRY_COLUMN_DEADBAND`），滚动条出现/消失导致内容区宽度 ±15px 时不会在两种列数间来回抖动；参考宽度仅在接受新布局或列数不变时更新，小幅连续变化会累积到阈值后再切换。
- `frontend/src/Masonry.tsx`：在 `arrange()` 里用实测 grid 内容区宽度调用 `resolveMasonryLayout`，把 `--masonry-columns` / `--masonry-gap` 写到 grid 内联样式后按列高重排；`ResizeObserver`（grid + 每张卡片）与 `MutationObserver` 保持原有重排触发；卸载时清理内联变量。
- `frontend/src/style.css`：`.masonry` 媒体查询更新为与纯函数一致的预水合/skeleton 兜底断点（1237/1599/1925/2205/2485/2765/3045/3325/3605/3885px）。

参考视口实测（`docs/reports/197-masonry/evidence/measurements.json`）：

| 视口 | 内容区宽度 | 列数 | gap | 卡片宽度 | 封面候选 |
| --- | ---: | ---: | ---: | ---: | --- |
| 手机 390 | 366px | 2 | 8px | 179.0px | `width=320`（320×457） |
| 1280 | 1016px | 5 | 12px | 193.6px | `width=320`（320×457） |
| 1920 | 1656px | 6 | 20px | 259.3px | `width=320`（320×457） |
| 2560 | 2296px | 9 | 20px | 237.3px | `width=320`（320×457） |
| 3840 | 3576px | 13 | 20px | 256.6px | `width=320`（320×457） |

- 各视口横向溢出 `scrollWidth-innerWidth = 0`；卡片宽度全部落在 179–259px（目标 ~180–260px）。
- Resize 重排（不刷新页面）：1920→6 列 → 1280→5 列 → 2560→9 列 → 3840→13 列 → 1920→6 列，每次 150ms/250ms 两次采样列数稳定。
- 与任务书桶位的对应：移动 390→2 列（2–3）；1080p(1920)→6 列（5–6）；2K(2560)→9 列（8–9）；4K(3840)→13 列（11–13）。任务书 “1440p ~6–7” 与 “2K(2560) ~8–9” 都指向 2560 宽且互相矛盾，按 180–260px 卡宽目标连续取 9 列；1440 宽视口实测 5 列（222px 卡）。

### 1.2 封面清晰度（srcSet / sizes）

- `frontend/src/artwork.ts`：把 `artworkId` / `artwork` / `backdrop` / `artworkSrcSet` 从 `ui.tsx` 抽成纯模块（`ui.tsx` 重新导出，既有引用不变），新增：
  - `posterCoverWidths = [320, 480, 768, 1280]`（后端 `DERIVATIVE_WIDTHS` 全集）
  - `posterCoverSizes = '(min-width: 700px) 260px, 46vw'`（覆盖 179–259px 的实际卡宽）
  - `posterCoverSrcSet(task)` → 每项 `?v=<version>&width=<w> <w>w`（不带 `thumbnail=true`）
- `PosterCard`（`ui.tsx`）：`src` 仍为 360 缩略图兜底，新增 `srcSet={posterCoverSrcSet(task)}` 与 `sizes={posterCoverSizes}`；`Artwork` 原有失败回退 `backdrop` 链路不变（回退时清空 srcSet/sizes）。
- 证据：DPR2（1920×1080 @2x）下浏览器选中 `width=768` 候选（259px 卡 ×2 ≈ 518px 设备像素，320w/480w 不够）；DPR1 各视口选 `width=320`，解码 320×457 ≥ 显示宽度。预览夹具原图仅 420×600，所以 480/768/1280 请求按“不放大源图”返回 420×600（已记录）；生产海报源图更大时 `width=768` 实际派生 768×1152。

### 1.3 后端补齐 `/cover/{i}?width=`（Python + Go parity）

- `javsp_web/artwork.py`：`_derivative_box(thumbnail, width, portrait=False)`；`portrait=True` 且给了 `width` 时盒子为 `(width, width*3//2)`，让竖版 7:10 海报的输出宽度等于请求宽度（方形盒会把 7:10 海报缩成 0.7×width，与 `w` 描述符不符）。`image_response(..., portrait=False)` 透传。
- `javsp_web/server.py` `task_cover`：新增 `width: int | None = Query(None, ge=64, le=2560)`，调用 `image_response(..., width=width, portrait=True)`，不支持宽度 → 400 `图片尺寸无效`。
- `go/internal/imaging/cachekey.go`：新增 `PortraitDerivativeBox`（内部 `derivativeBox(..., portrait)`，`DerivativeBox` 行为不变）。
- `go/internal/artwork/derive.go`：新增 `imageResponseInfoPortrait`（`imageResponseInfo` 委托 portrait=false，ETag spec 仍为 `w<width>`、缓存键不变，PY/GO 可互读缓存）。
- `go/internal/artwork/routes.go` `handleCoverImage`：解析 `width`（64–2560），传 `imageResponseInfoPortrait(..., widthValue, true)`，错误映射 400 `图片尺寸无效`。
- 未改：`media-*` 任务封面仍走媒体服务器（宽度忽略）；`fanart` / `backdrop` 盒语义与缓存键不变。

## 2. 证据文件

`docs/reports/197-masonry/evidence/`：

- `masonry-phone-390.jpg`、`masonry-desktop-1280.jpg`、`masonry-desktop-1920.jpg`、`masonry-desktop-2560.jpg`、`masonry-desktop-3840.jpg`、`masonry-desktop-1920-dpr2.jpg`
- `measurements.json`：每视口 grid 宽度 / 列数 / gap / 卡片宽度 / 可见封面 `currentSrc`+`width` 参数+解码像素 / 请求前 4 条 cover 响应；`dpr2` 与 `resize` 序列。

## 3. 验证命令与结果

```text
cd frontend && npm run typecheck            # 通过
cd frontend && npm test                     # 192 pass / 0 fail（新增 masonry-layout、poster-artwork 共 8 个用例）
cd frontend && npm run build                # 通过；app.js 366.28 kB (gzip 117.66 kB)
cd frontend && node tests/197-masonry.browser.cjs   # 5 视口 + DPR2 + resize 断言全过，产出 evidence
python -m pytest tests/test_task_store.py -q                      # 65 passed（含新增 cover width 用例）
python -m pytest tests/test_cover_edit.py tests/test_media.py tests/test_discovery_subscriptions.py -q  # 74 passed
cd go && go test ./internal/artwork/ ./internal/imaging/ -count=1 # ok
cd go && go build ./...                                           # ok
```

后端实测（预览服务）：`cover/0?width=320` → 320×457；`width=480/768/1280` → 420×600（源图 420×600 不放大）；`width=333` → 400 `图片尺寸无效`；`cover/0?thumbnail=true` 仍 360×514。

## 4. 备注 / 偏差

- 任务书称“后端 /cover/0?width= 支持派生宽度”，基线（def11568）PY 与 Go 两端实际都忽略 cover 的 `width`；本分支在两端补齐并加测试，否则 srcSet 候选会全部返回同一张图。若不想改后端，需把 srcSet 改为仅 `thumbnail=true` 单候选，4K/DPR2 无法不糊。
- Go 端 portrait 盒与 Python 实现逐公式一致（`width*3//2`），`go test ./internal/artwork/ ./internal/imaging/` 已过；NAS 8092 部署复验留给协调者。