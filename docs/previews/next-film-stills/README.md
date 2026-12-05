# 影片剧照网格与按入口预览上限

`FilmStills` 默认最多显示 6 张剧照；不超过 6 张时全部显示，超过 6 张时保留「展开其余 N 张」并在展开后显示全部。刮削任务详情弹窗单独传入 8 张上限，影片库详情沿用默认 6 张。灯箱编号、上一张/下一张、方向键、焦点返回、图片错误回退、隐私模糊和任务级重试未改。

## 截图

桌面 1440×900 与窄屏 390×844，使用 9 张虚构剧照；组件默认 6 张：

| 状态 | 桌面 | 窄屏 |
| --- | --- | --- |
| 默认 6 张 + 展开入口 | [桌面](desktop-stills-collapsed.png) | [窄屏](mobile-stills-collapsed.png) |
| 展开后 9 张 | [桌面](desktop-stills-expanded.png) | [窄屏](mobile-stills-expanded.png) |
| 灯箱 | [桌面](desktop-stills-lightbox.png) | [窄屏](mobile-stills-lightbox.png) |
| 灯箱隐私模糊 | [桌面](desktop-stills-lightbox-privacy.png) | [窄屏](mobile-stills-lightbox-privacy.png) |
| 图片错误回退 | — | [窄屏](mobile-stills-error.png) |

`measurements.json` 记录折叠/展开时的卡片数量、列数、尺寸和溢出检查。

## 复现

```sh
npm --prefix frontend run typecheck
npm --prefix frontend test
npm --prefix frontend run build
NEXT_FILM_STILLS_SCREENSHOTS=docs/previews/next-film-stills \
NEXT_FILM_STILLS_MEASUREMENTS=docs/previews/next-film-stills/measurements.json \
  node tests/next_film_stills_browser.cjs
```

覆盖：9 张默认 6 张与「展开其余 3 张」、8 张在 `limit=8` 下无展开按钮、展开后灯箱/键盘/隐私/错误回退/空状态。任务弹窗的 8 张上限由工作台浏览器回归单独验证。
