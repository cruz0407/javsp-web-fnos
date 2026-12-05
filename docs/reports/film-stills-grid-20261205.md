# 影片剧照响应式网格与灯箱

## 范围

- 基线 `main` `cdcace6`，分支 `feat/film-stills-grid`。
- 只新增剧照局部组件、剧照模型、CSS 与验收测试；未修改 `frontend/src/pages/Film.tsx`，由整合人接入。
- 未改后端、权限、生产配置，未推送 `main`，未构建或推送 Docker 镜像。

## 实现

- 新增 `frontend/src/features/film/FilmStills.tsx`：剧照面板、响应式网格、展开/收起、灯箱、编号、上一张/下一张、键盘左右键、焦点返回、图片错误回退、任务级图片重试和隐私样式复用。
- 新增 `frontend/src/features/film/stills.ts`：数量归一化、首屏 6 张预览（任务详情弹窗传 8 张）、展开后数量、编号文案和键盘步进边界。
- 网格桌面使用 `repeat(auto-fill, minmax(220px, 1fr))`，单张上限 260px；手机 `<=700px` 固定两列。缩略图使用 `object-fit: contain` 完整显示，不再横向滚动。
- 灯箱标题为 `剧照 N / 总数`，支持 `ArrowLeft`/`ArrowRight`，关闭后焦点回到点击的缩略图；隐私模式继续使用既有 `.still img` / `.lightbox img` 模糊规则。
- 多图默认展示 6 张（任务详情弹窗为 8 张），超过时显示 `展开其余 N 张`，展开后可 `收起剧照`；图片加载失败复用 `Artwork` 的 `.artwork-missing` 回退，任务级重试入口保留。

## 接入点（Film.tsx 未改）

将 `frontend/src/pages/Film.tsx` 中现有 `<section className="panel gallery">…</section>` 整段替换为：

```tsx
<FilmStills task={task} refresh={refresh} />
```

并新增：

```tsx
import { FilmStills } from '../features/film/FilmStills';
```

替换后可从 `Film.tsx` 移除仅剧照使用的 `still` 状态、`Modal`、`Artwork`、`artwork` 导入及旧的灯箱/重试 JSX。

## 尺寸实测

同一测试页面注入旧 `.stills` 规则（`grid-auto-flow: column` + `overflow-x: auto`）对照；两种视口页面均无横向溢出。

| 视口 | 指标 | 改前 | 改后 |
| --- | --- | --- | --- |
| 1440×900 | 单张剧照宽 | 190px | 220px |
| 1440×900 | 网格内容宽 / 可视宽 | 1185 / 1140px | 1140 / 1140px |
| 390×844 | 单张剧照宽 | 115px | 166px |
| 390×844 | 网格内容宽 / 可视宽 | 735 / 340px | 340 / 340px |

1440×900 为 5 列，390×844 为 2 列；展开 9 张后仍无横向溢出。截图与原始数据：

- `docs/previews/next-film-stills/desktop-stills-collapsed.png`
- `docs/previews/next-film-stills/desktop-stills-expanded.png`
- `docs/previews/next-film-stills/desktop-stills-lightbox.png`
- `docs/previews/next-film-stills/desktop-stills-lightbox-privacy.png`
- `docs/previews/next-film-stills/mobile-stills-collapsed.png`
- `docs/previews/next-film-stills/mobile-stills-expanded.png`
- `docs/previews/next-film-stills/mobile-stills-lightbox.png`
- `docs/previews/next-film-stills/mobile-stills-lightbox-privacy.png`
- `docs/previews/next-film-stills/mobile-stills-error.png`
- `docs/previews/next-film-stills/measurements.json`

## 验证

- `npm run typecheck`：通过。
- `npm test`：33 项通过（新增 `frontend/tests/film-stills.test.ts`）。
- `NEXT_FILM_STILLS_... node tests/next_film_stills_browser.cjs`：通过；覆盖 1440/390 网格与展开、灯箱编号、左右键、焦点进入/返回、隐私模糊、图片错误回退、空状态和重试入口。
- `npm run build`：通过。
- `PYTHON=python node tests/next_privacy_browser.cjs`：通过；现有隐私验收在未接入新组件的实际影片页仍通过。

## 未验证 / 注意

- 实际 `Film.tsx` 尚未接入新组件，因此生产影片页目前只自动获得新 CSS，灯箱编号/键盘/展开要等整合人替换后生效。
- 现有 `/api/tasks/{id}/fanart/{index}` 不提供剧照缩略图变体，网格仍请求原图，由 CSS 完整显示并浏览器缓存；未改后端。
- 未连接 NAS，未用真实剧照文件验收；未构建/发布 Docker 镜像，未推送 GitHub。
