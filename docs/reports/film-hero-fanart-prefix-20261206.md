# 影片详情主图改横向 fanart、番号仅前缀可点

- 基线：`3c10df8`（`origin/main`，开工复核）
- 分支：`fix/film-hero-fanart-prefix`
- 范围：`frontend/src/features/film/FilmDetail.tsx`、`frontend/src/features/film/film-detail.css`、相关浏览器回归

## 改动

1. 详情顶部可见主图不再请求 `/cover/0` 海报，改为与背景同一鉴权端点 `/api/tasks/{id}/backdrop`，即配置的横向 fanart。
2. 主图与背景共用 `FilmBackdrop`；失败时组件返回空，`.film-artwork` 保留底色 `#262324`，不回退海报。
3. 删除详情内不再使用的 `FilmCover` 海报组件及其封面诊断逻辑；海报仍只用于列表/竖版封面缩略图场景。
4. 番号拆成前缀与数字：`SHKD-916` 仅 `SHKD` 渲染为 `.film-code-link`，`-916` 为普通文本；系列路由仍使用原 `seriesPrefix`/`seriesRoute` 语义（大写前缀作为 series key）。无字母前缀（如 `123-456`）整串普通显示。
5. 隐私模式继续模糊主图（`blur(18px)`）、背景（`blur(40px) brightness(.3)`）和剧照。

## 请求与断言证据

预览夹具 `DEMO-002`：`poster.jpg` 420×600、`fanart.jpg` 640×360、`extrafanart/0.jpg` 1200×675，三张内容哈希互不相同。

- 主图 `<img src="/api/tasks/preview-002/backdrop?v=...">` 返回 200，`naturalWidth/naturalHeight = 640/360`。
- 主图响应体 SHA-256 等于 `fanart.jpg`，且不等于 `poster.jpg`、`extrafanart/0.jpg`。
- 详情页不再请求 `/cover/0?thumbnail=true`；`thumbnailRequests = 0`。
- `fanart_count = 0`（无剧照）时，主图仍为 640×360 fanart，背景同样保留 fanart。
- 拦截 `/backdrop` 返回 404 时，`.film-artwork` 与 `.film-detail-backdrop` 均为底色 `rgb(38, 35, 36)`，无 `img`，无海报回退。
- 番号链接 `href=/library?by=series&group=CJOD`，链接文本仅 `CJOD`；`dd` 全文 `CJOD-522`；整串链接数为 0。无前缀 `123-456` 链接数为 0。
- 隐私模式主图 `filter: blur(18px)`，背景 `blur(40px) brightness(0.3)`。

截图（1440×900 / 390×844）：

- `docs/previews/film-hero-fanart-prefix/desktop-detail-hero-box.png`
- `docs/previews/film-hero-fanart-prefix/mobile-detail-hero-box.png`
- `docs/previews/film-hero-fanart-prefix/desktop-detail.png`
- `docs/previews/film-hero-fanart-prefix/mobile-detail.png`
- `docs/previews/film-hero-fanart-prefix/desktop-detail-privacy.png`
- `docs/previews/film-hero-fanart-prefix/mobile-detail-privacy.png`
- `docs/previews/film-hero-fanart-prefix/desktop-detail-missing-fanart.png`
- `docs/previews/film-hero-fanart-prefix/mobile-detail-missing-fanart.png`
- `docs/previews/film-hero-fanart-prefix/desktop-detail-fanart-only.png`
- `docs/previews/film-hero-fanart-prefix/mobile-detail-fanart-only.png`

## 验证命令

```bash
cd frontend
npm run typecheck
npm test
npm run build
cd ..
PYTHON='C:\Users\CRUZ\AppData\Local\Programs\Python\Python312\python.exe' node tests/next_film_detail_browser.cjs
PYTHON='...' node tests/next_film_first_open_browser.cjs
PYTHON='...' node tests/next_privacy_browser.cjs
PYTHON='...' node tests/next_preview_browser.cjs
PYTHON='...' node tests/next_actor_series_browser.cjs
```

结果：

- typecheck 通过；单测 54/54 通过；Vite build 通过。
- 详情浏览器回归 desktop/mobile 通过（含主图哈希、缺图底色、无剧照、隐私、番号前缀点击）。
- 首屏摘要回归通过：详情请求挂起时仍先绘制摘要与 fanart 主图，首次绘制 94 ms（桌面）/109 ms（手机）。
- 隐私回归通过；预览全量回归通过；演员/系列回归通过。

## 未验证项

- 本机无 Docker CLI（`docker`、`wsl` 均不可用），未构建“同 SHA Docker 镜像”，也未部署。
- 仅使用 `scripts/next_preview.py` 夹具验证；未接入真实媒体库与真实 fanart 文件。
