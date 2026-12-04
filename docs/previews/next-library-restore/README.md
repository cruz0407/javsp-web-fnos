# `/next` 影片库返回恢复预览

影片库的搜索、排序与分组一直保存在 URL 中，从详情页返回筛选不会丢。此前浏览器返回会把列表重新从第 1 页开始并滚动到顶部。

现在每个浏览器历史条目在 `sessionStorage` 中记录自己的滚动位置和已加载数量：

- 从已筛选、已续载的长列表打开影片，再浏览器返回：筛选、已加载范围与滚动位置一起恢复。
- 刷新同一历史条目：仍按保存的范围逐页续载，并回到原滚动位置。
- 分享链接、在新标签打开或直接访问：没有该历史条目的记录，从首批 12 部、页面顶部开始。
- 切换搜索、排序或分组：照常从顶部重新查询，不串用其他条目的位置。

返回时先按记录的数量逐页请求列表（每页 12 部），列表渲染完成后再恢复滚动，避免页面高度不足时把位置截断。`history.scrollRestoration` 切为手动，避免浏览器原生的 SPA 滚动恢复与列表恢复互相覆盖；浏览器在路由切换时先把 hash 改到目标页，因此旧路由不会把目标页的置顶滚动写回历史条目。

## Chromium 实拍

| 页面 | 桌面 1440×900 | 窄屏 390×844 |
| --- | --- | --- |
| 详情返回后恢复筛选、36 部以上与滚动位置 | [桌面](desktop-library-restored.png) | [窄屏](mobile-library-restored.png) |
| 直接打开筛选链接从首批 12 部、顶部开始 | [桌面](desktop-library-direct-link.png) | [窄屏](mobile-library-direct-link.png) |

## 本地预览与验收

```sh
python -m pip install -r requirements.txt
npm --prefix frontend ci
npm --prefix frontend run build
PYTHON="$(python -c 'import sys;sys.stdout.write(sys.executable)')" PYTHONUTF8=1 \
  LIBRARY_SCREENSHOTS=docs/previews/next-library-restore \
  node tests/next_library_restore_browser.cjs
```

测试使用 `scripts/next_preview.py` 的 60 部合成影片，登录账号 `preview` / `javsp-local-preview`。桌面和窄屏都执行同一流程：搜索 `mp4`、片商 `DEMO`、按发行日期升序，续载到 36 部以上后滚动到 900 px，打开可见影片，浏览器返回到筛选列表，刷新，再在新标签直接打开同一筛选链接。断言筛选值与 URL、已加载数量、滚动位置，以及直接链接只显示首批 12 部并停在顶部。
