# 影片剧照网格与 8 张默认预览

`FilmStills` 默认最多显示 8 张剧照；不超过 8 张时全部显示，超过 8 张时保留「展开其余 N 张」并在展开后显示全部。灯箱编号、上一张/下一张、方向键、焦点返回、图片错误回退、隐私模糊和任务级重试未改。

任务详情弹窗与影片详情页共用该组件，因此两处预览上限均为 8 张。

## 截图

桌面 1440×900 与窄屏 390×844，使用 9 张虚构剧照：

| 状态 | 桌面 | 窄屏 |
| --- | --- | --- |
| 默认 8 张 + 展开入口 | [桌面](desktop-stills-collapsed.png) | [窄屏](mobile-stills-collapsed.png) |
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

覆盖：9 张默认 8 张与「展开其余 1 张」、8 张无展开按钮、展开后灯箱/键盘/隐私/错误回退/空状态。
