# `/next` 瀑布流预览

影片库与发现页按视口使用 2 至 5 列。卡片按接口顺序进入当前最短列，页面统一纵向滚动。浏览到馆藏底部前 240 px 时加载下一批，也可使用底部的「加载更多」按钮。切换搜索、排序或分组会从头查询。发现返回的每一组最多 12 项，每组完整展示。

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
  NEXT_SCREENSHOTS=docs/previews/next-masonry \
  NEXT_SCREENSHOT_PAGES=library,library-end,more-loading,more-error,discover,discover-subscriptions,discover-bottom,filter,error,empty \
  npm --prefix frontend run test:browser
```

两个视口都验证了从 12 部逐批加载到 60 部，尾部请求故障后可以重试，到底显示「没有更多影片」。测试还检查了影片 ID 去重、列表无横向滚动、搜索与排序及分组重置，以及发现各区显示接口返回的全部卡片。
