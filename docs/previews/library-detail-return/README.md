# 影片库多页返回恢复与详情固定返回按钮

基于 `origin/main` `bd5d7eb` 实现，代码提交 `68bce296`。两处需求共用同一条影片库 → 详情 → 影片库往返路径。

## 复现与最小实现

- 复现：详情页原有 `.film-back` 只有 `Link to="/library"`，从已筛选、已续载的影片库进入后点击它，会丢掉搜索/片商/排序 URL 并重新从第 1 页开始；`.film-back` 原为 `position: absolute`，详情滚到底部时返回按钮离开视口。
- 影片库位置现在同时记录历史条目、已加载数量、滚动值和一张可见卡片锚点（卡片 ID + 相对视口偏移）。返回时按已保存数量逐页续载，卡片及异步图片/瀑布流布局稳定前保持该卡片锚点；页面重载/迟到的图片加载不会把视口跳回顶部。搜索、排序或分组改变时，新查询仍从首批 12 部、顶部开始。
- 影片卡片链接把来源历史条目写入路由 state。详情现有返回按钮在来源是影片库时走 `navigate(-1)`（保留原条目、筛选与位置），直接打开详情没有来源时仍安全跳到 `#/library`。没有新增第二个返回按钮。
- 同一返回按钮改为 `position: fixed`：桌面端固定在侧栏右侧的内容区左上；窄屏固定在吸顶导航栏下方并叠加 `env(safe-area-inset-*)` 安全区。手机端 meta 增加 `viewport-fit=cover`，导航与内容区同步避让安全区。图片弹层打开时（顶层 `<dialog>`）隐藏该按钮，避免透出遮罩或与弹层争抢点击。

## 浏览器实测证据

虚构 60 部影片夹具（`scripts/next_preview.py`，每页 12 部，`preview` 账号）：搜索 `mp4`、片商 `DEMO`、排序 `publish_date:asc`，续载到 36 部并滚动到 900 px，打开可见卡片。

| 项目 | 桌面 1440×900 | 手机 390×844（安全区 top 24 / left 12） |
| --- | --- | --- |
| 返回前卡片 / 偏移 | `preview-037`，top 149 px | `preview-025`，top 395 px |
| 详情返回按钮后 | y 900，卡片 36 部，top 149 px | y 900，卡片 36 部，top 395 px |
| 延迟图片 700 ms 后 | y 900，top 149 px 不变 | y 900，top 395 px 不变 |
| 浏览器后退 | y 900，top 149 px | y 900，top 395 px |
| 再次详情按钮返回 | y 900，top 149 px | y 900，top 395 px |
| 详情滚到底部 | scrollY 455，按钮固定 top 16 / left 232 px，命中按钮 | scrollY 570，按钮 top 95 / left 24 px（导航栏底 83 px），命中按钮 |
| 换排序（同条目） | 12 部，y 0 | 12 部，y 0 |
| 换搜索（新条目） | 12 部，y 0，`q=DEMO` | 12 部，y 0，`q=DEMO` |
| 新标签直接打开筛选链接 | 12 部，y 0 | 12 部，y 0 |
| 直接打开详情再点返回 | `#/library`，12 部，y 0 | `#/library`，12 部，y 0 |
| 剧照图片弹层 | 返回按钮隐藏，关闭后恢复固定可点 | 返回按钮隐藏，关闭后恢复固定可点 |

完整逐项数值见 [evidence.json](evidence.json)，截图：

- [桌面：详情底部返回按钮](desktop-detail-bottom-back.png)
- [桌面：按钮返回后列表恢复](desktop-library-restored-by-button.png)
- [手机：详情底部返回按钮](mobile-detail-bottom-back.png)
- [手机：按钮返回后列表恢复](mobile-library-restored-by-button.png)

## 验证命令

```sh
npm --prefix frontend run typecheck
npm --prefix frontend test
npm --prefix frontend run build
PYTHON="$(python -c 'import sys;sys.stdout.write(sys.executable)')" PYTHONUTF8=1 \
  LIBRARY_DETAIL_RETURN_SCREENSHOTS=docs/previews/library-detail-return \
  LIBRARY_DETAIL_RETURN_REPORT=docs/previews/library-detail-return/evidence.json \
  TESTED_COMMIT=68bce296 \
  node tests/next_library_detail_return_browser.cjs
```

回归覆盖：`frontend/tests/library-position.test.ts`（锚点解析/选择/滚动回算）、`frontend/tests/client.test.ts`（来源 state 校验）、`tests/next_library_detail_return_browser.cjs`（桌面与手机全流程）。原 `tests/next_library_restore_browser.cjs` 与 `tests/next_preview_browser.cjs` 同时回归通过。
