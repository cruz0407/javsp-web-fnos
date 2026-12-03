# `/next` 影片分类与发现

影片库沿用经典版的分类下钻方式。选择「女优」「片商」「年份」或「媒体库」后，先从馆藏读取对应分类、数量和缩略图。分类目录可按名称搜索。打开一个分类会继续使用原来的影片搜索词和排序，按每批 12 部续载。「清除分类」回到全部影片，保留影片搜索和排序。女优目录采用经典版的「仅显示已有女优」范围。

发现页展示订阅上新和热门榜单，各区完整显示接口返回的卡片。预览夹具中两区各有 12 部。失效榜单缓存保留旧数据并提供重试。

## 隔离预览

```sh
npm --prefix frontend ci
npm --prefix frontend run build
python scripts/next_preview.py --port 18098
```

使用账号 `preview`，密码 `javsp-local-preview`。预览从临时 SQLite 读取 60 部合成影片的真实入库记录及分类。[影片库](http://127.0.0.1:18098/next#/library) · [发现](http://127.0.0.1:18098/next#/discover)

## Playwright 截图

| 画面 | 1440×900 | 390×844 |
| --- | --- | --- |
| 女优分类 | [桌面](desktop-actress.png) | [窄屏](mobile-actress.png) |
| 片商分类 | [桌面](desktop-producer.png) | [窄屏](mobile-producer.png) |
| 年份、搜索和排序组合 | [桌面](desktop-filter.png) | [窄屏](mobile-filter.png) |
| 分类加载失败 | [桌面](desktop-category-error.png) | [窄屏](mobile-category-error.png) |
| 分类搜索无结果 | [桌面](desktop-category-empty.png) | [窄屏](mobile-category-empty.png) |
| 空馆藏无分类 | [桌面](desktop-category-no-values.png) | [窄屏](mobile-category-no-values.png) |
| 订阅上新 | [桌面](desktop-discover.png) | [窄屏](mobile-discover.png) |
| 热门榜单 | [桌面](desktop-discover-bottom.png) | [窄屏](mobile-discover-bottom.png) |

```sh
npm --prefix frontend exec -- playwright install chromium
PYTHON="$(python -c 'import sys;sys.stdout.write(sys.executable)')" PYTHONUTF8=1 \
  NEXT_SCREENSHOTS=docs/previews/next-classify \
  NEXT_SCREENSHOT_PAGES=actress,producer,filter,category-error,category-empty,category-no-values,discover,discover-bottom \
  npm --prefix frontend run test:browser
```
