# `/next` 瀑布流整行预载预览

影片库与发现页按视口使用 2 至 5 列。卡片按接口顺序进入当前最短列，页面统一纵向滚动。

续载不再固定提前 240 px，而是按当前渲染结果计算一整行卡片的高度：

```text
行高 = (瀑布流打包高度 + 卡片间距) / ceil(已加载卡片数 / 列数)
```

该值作为 IntersectionObserver 的底部 `rootMargin`。列数读取 `.masonry` 的 `--masonry-columns`，间距读取 `--masonry-gap`；网格尺寸变化（缩放窗口、图片撑高）时重新测量。首批 12 部时实测桌面 1440×900 为 5 列、行高 400 px，窄屏 390×844 为 2 列、行高 332 px。滚动到距已加载海报末尾不足一行时请求下一批，因此不会等到页尾只差一张才加载。

切换搜索、排序或分组会从头查询并重建观察器；请求仍按 limit/offset 分页，按影片 id 去重，尾部失败可重试，到底显示「没有更多影片」。发现返回的每一组最多 12 项，每组完整展示。

## 本地预览

```sh
python -m pip install -r requirements.txt
npm --prefix frontend ci
npm --prefix frontend run build
python scripts/next_preview.py --port 18098
```

预览使用独立临时 SQLite 和数据目录，飞牛同步与更新检查均关闭。影片库包含 60 部合成影片，首批 12 部，继续滚动可再加载 4 批。发现页的最近入库、订阅上新和热门榜单各显示 12 部。

使用账号 `preview` 和密码 `javsp-local-preview` 登录。[影片库](http://127.0.0.1:18098/next#/library) · [发现](http://127.0.0.1:18098/next#/discover)

## Chromium 实拍

| 页面 | 桌面 1440×900 | 窄屏 390×844 |
| --- | --- | --- |
| 影片库第一批 | [桌面](desktop-library.png) | [窄屏](mobile-library.png) |
| 整行预载触发位置 | [桌面](desktop-row-preload.png) | [窄屏](mobile-row-preload.png) |
| 续载中 | [桌面](desktop-more-loading.png) | [窄屏](mobile-more-loading.png) |
| 续载失败与重试 | [桌面](desktop-more-error.png) | [窄屏](mobile-more-error.png) |
| 续载完成 | [桌面](desktop-library-end.png) | [窄屏](mobile-library-end.png) |
| 分组筛选 | [桌面](desktop-filter.png) | [窄屏](mobile-filter.png) |
| 发现顶部 | [桌面](desktop-discover.png) | [窄屏](mobile-discover.png) |
| 发现页订阅上新 | [桌面](desktop-discover-subscriptions.png) | [窄屏](mobile-discover-subscriptions.png) |
| 发现页榜单区 | [桌面](desktop-discover-bottom.png) | [窄屏](mobile-discover-bottom.png) |
| 首批请求失败 | [桌面](desktop-error.png) | [窄屏](mobile-error.png) |
| 空库 | [桌面](desktop-empty.png) | [窄屏](mobile-empty.png) |

```sh
npm --prefix frontend exec -- playwright install chromium
PYTHON="$(python -c 'import sys;sys.stdout.write(sys.executable)')" PYTHONUTF8=1 \
  NEXT_SCREENSHOTS=docs/previews/next-masonry-row \
  NEXT_SCREENSHOT_PAGES=library,row-preload,more-error,more-loading,library-end,filter,discover,discover-subscriptions,discover-bottom,error,empty \
  npm --prefix frontend run test:browser
```

两个视口都验证了：距海报末尾 1.25 行时仍不请求，进入 0.8 行（桌面 320 px、窄屏 266 px，均大于旧 240 px）时立即请求；随后从 12 部逐批追加到 60 部，尾部请求故障后可重试，到底显示「没有更多影片」。测试还检查了影片 ID 去重、无横向滚动、搜索与排序及分组重置、短列表（3 部）不误触发，以及发现各区显示接口返回的全部卡片。
