# 影片详情首次打开先显列表摘要（2026-12-06）

## 范围与边界

- 协调任务 `task_464a971f0031`，dispatch `ctx_ec12b775466a`；目标 #103。
- 基线 `main` `0219321`；分支 `perf/film-detail-first-paint`。
- 只改新版前端详情入口、浏览器回归与一个陈旧的隐私测试选择器；没有改 `get_task` 返回结构、NFO/剧照/字幕检查、权限、刮削器、媒体库写入或生产配置，没有部署。
- 真实 NAS、Emby/Jellyfin 未接入；耗时来自隔离预览夹具与浏览器注入的详情延迟，不是生产网络测量。

## 根因

- 基线 `frontend/src/pages/Film.tsx` 只在 `/api/tasks/{id}` 返回后才渲染 `FilmDetail`；首屏完全等于详情接口等待时间。
- 影片库列表 `/api/tasks?view=overview` 已经携带标题、番号、演员、题材、发行日期、评分、时长、简介、封面数量、剧照数量和更新时间；这些字段本来就够绘制详情首屏。
- 经典版 `openTaskDetail` 先用列表摘要打开弹窗再请求详情；新版没有复用这条路径。
- `javsp_web/tasks.py get_task` 的 NFO、剧照占位图、字幕文件检查只在详情接口内执行。本轮没有把任何字段移出详情接口：本地夹具上详情接口本身耗时低于 50 ms，没有证据证明这些检查主导首次点击；真实 NAS 未测，不能据此改接口语义。

## 实现

| 文件 | 变更 |
| --- | --- |
| `frontend/src/ui.tsx` | `PosterCard` 的详情链接携带 `state={{ film: task }}`，复用影片库列表摘要。 |
| `frontend/src/pages/Film.tsx` | 详情响应前用摘要渲染 `FilmDetail`；没有摘要的直接链接显示骨架；详情失败时若已有摘要则保留内容并显示错误与重试；完全没有数据时才显示整页错误。所有摘要先按路由 `id` 校验。 |
| `frontend/src/film-summary.ts` | 新增 `filmSummary`（只接受同一影片 id 的摘要）与 `filmVersionState`（版本链接只保留图搜版本，不带上一部影片摘要）。 |
| `frontend/src/features/film/FilmDetail.tsx` | 新增 `FilmDetailSkeleton`；`complete` 控制待补齐状态，详情未返回时 NFO 显示「正在检查…」而不是误报「尚未检查」；新增详情错误横幅与重试，内容仍可读。 |
| `frontend/src/features/film/film-detail.css` | 骨架、错误横幅、减少动效偏好的样式。 |
| `frontend/src/types.ts` | 新增 `FilmLocationState`。 |
| `tests/next_film_first_open_browser.cjs` | 新增首屏回归：按住详情响应不放，断言标题/海报/元数据已出现；直接链接先出骨架；详情失败可重试；切换影片不串数据；隐私模式首屏仍模糊；桌面 1440×900 与窄屏 390×844。 |
| `tests/next_privacy_browser.cjs` | 仅测试定位器：`.workbench-section` 已不存在，改为当前任务队列 `.scrape-queue`，让隐私回归真正执行到「任务界面不被模糊」断言。 |
| `docs/previews/film-first-open/` | 首屏、骨架、错误、隐私截图。 |

行为约束：

- 只有列表摘要的 `id` 与 URL 中的影片 `id` 相同才会用于首屏；浏览器历史或图搜版本链接残留的摘要在切换影片时被丢弃。
- 详情请求照常发出并替换摘要；`refresh` 仍触发详情接口重取。
- 播放接口、后台/剧照接口不变；首屏复用摘要后，封面和背景按摘要中的 `cover_count`/更新时间立即请求。
- 详情接口失败不会清空已显示内容；无摘要的直接链接失败显示整页错误与重试。

## 首屏与请求证据

同一隔离夹具（60 部合成影片，`DEMO-002`）、同一预览服务；每项为点击到事件发生的毫秒数，浏览器 Chromium 无头。`delay=1500` 用 Playwright 注入详情接口延迟，模拟慢 NAS。

| 版本 | 视口 | 注入延迟 | 首屏 | 详情响应 | 封面完成 | 背景完成 | 剧照完成 | 重复打开首屏 |
| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 基线 `0219321` | 1440 | 0 | 112 | 152 | 150 | 152 | 200 | 61 |
| 基线 `0219321` | 1440 | 1500 | 1597 | 1615 | 1613 | 1615 | 1645 | 63 |
| 基线 `0219321` | 390 | 0 | 114 | 139 | 137 | 139 | 170 | 63 |
| 基线 `0219321` | 390 | 1500 | 1595 | 1630 | 1628 | 1630 | 1661 | 63 |
| 本分支 | 1440 | 0 | 79 | 131 | 116 | 118 | 184 | 64 |
| 本分支 | 1440 | 1500 | 80 | 1611 | 115 | 117 | 1647 | 62 |
| 本分支 | 390 | 0 | 63 | 122 | 103 | 105 | 152 | 64 |
| 本分支 | 390 | 1500 | 80 | 1591 | 99 | 101 | 1615 | 63 |

结论：

- 注入 1500 ms 详情延迟时，基线首屏 1595–1597 ms，本分支 80 ms；首屏不再等详情响应。
- 详情接口响应仍是 1591–1611 ms（注入量），没有被前端改写或跳过；接口语义不变。
- 封面与背景在本分支约 99–118 ms 完成，早于详情响应；剧照按钮在首屏已按摘要数量渲染，图片懒加载在滚动到剧照区后完成，因此表中「剧照完成」仍接近详情返回后的滚动时刻。
- 本地无延迟时详情接口本身耗时：基线 23–25 ms、本分支 40–45 ms（服务器请求计时，夹具本机磁盘）；两者都远小于注入延迟。没有真实 NAS 数据，无法判断 NFO/剧照/字幕检查在生产上的占比，因此没有移动这些检查。
- 重复打开两种版本都已由 React Query 缓存秒开（61–64 ms）；本分支首次打开已与重复打开同一量级。

浏览器请求证据（`tests/next_film_first_open_browser.cjs` 输出）：

- 桌面：首屏 78 ms，详情请求在 130 ms 才发出；移动：首屏 81 ms，详情请求在 122 ms 才发出。测试在详情响应被 Playwright 路由挂起时断言标题、海报与元数据已渲染，再放行响应。
- 直接打开 `#/film/preview-001` 时先出现骨架 `.film-detail-skeleton`，详情响应放行后才出现标题。
- 详情接口固定返回 500 时，从影片库进入仍显示摘要与「完整资料加载失败：详情暂不可用」及重试；直接链接则显示整页「影片详情加载失败」与重试；解除拦截后重试恢复。
- 打开 `preview-002` 时按住其详情请求，页面只出现 `海岸放映室`，不会出现上一部 `午夜信号`；版本链接状态下不会携带上一部摘要。

## 验证

| 命令 | 结果 |
| --- | --- |
| `cd frontend && npm test` | 54 passed（新增 2 个摘要/版本链路单测） |
| `cd frontend && npm run typecheck` | 通过 |
| `cd frontend && npm run build` | 通过；`app.js` 321.86 kB，gzip 102.87 kB |
| `PYTHON=python node tests/next_film_first_open_browser.cjs` | 通过；桌面/手机首屏、骨架、失败重试、切换影片、隐私首屏 |
| `PYTHON=python node tests/next_film_detail_browser.cjs` | 通过；详情布局、长标题/多演员/缺系列、混合尺寸灯箱、加载占位、隐私 |
| `PYTHON=python node tests/next_privacy_browser.cjs` | 通过；桌面/手机隐私覆盖与持久化，任务界面不被模糊 |
| `PYTHON=python node tests/next_preview_browser.cjs` | 通过；影片库、详情、刮削、发现、图搜、权限与空态全流程 |

## 截图

目录 `docs/previews/film-first-open/`：

- 首屏（详情响应被挂起）：[桌面](previews/film-first-open/desktop-first-paint.png) · [手机](previews/film-first-open/mobile-first-paint.png)
- 直接链接骨架：[桌面](previews/film-first-open/desktop-skeleton.png) · [手机](previews/film-first-open/mobile-skeleton.png)
- 隐私首屏：[桌面](previews/film-first-open/desktop-privacy-first-paint.png) · [手机](previews/film-first-open/mobile-privacy-first-paint.png)
- 详情失败：[桌面](previews/film-first-open/desktop-detail-error.png) · [手机](previews/film-first-open/mobile-detail-error.png)
- 详情补齐后：[桌面](previews/film-first-open/desktop-complete.png) · [手机](previews/film-first-open/mobile-complete.png)

## Docker / 提交

- 本机没有 `docker` 命令，未在本地构建镜像。
- 计划推送 `perf/film-detail-first-paint` 后用 `.github/workflows/docker-fnos.yml` 的 `workflow_dispatch` 从同一 HEAD SHA 构建 `linux/amd64` 并跑容器内浏览器与后端回归；非 `main` 分支只验证、不推送镜像。运行记录见交付消息。
- 未合入/推送 `main`、未部署；`main` 与镜像推进由协调方按交付流程处理。

## 未验证 / 风险

- 未连接真实 NAS、Emby/Jellyfin 或真实生产库；真实首次点击、详情接口、背景/剧照耗时未知。
- 摘要来自详情打开前的列表快照；若列表之后被其他会话修改，首屏短暂显示旧值，详情返回后纠正。摘要只在同一影片 id 下复用。
- 列表摘要没有 `metadata_override` 布尔值和 NFO/字幕字段：人工资料角标、NFO 与字幕在详情返回后出现，首屏管理区显示「正在检查…」。
- 剧照图片仍是懒加载；首屏只保证剧照入口数量来自摘要，不保证所有剧照图片在详情返回前完成解码。
- 骨架只在没有摘要的直接链接出现；从影片库进入时首屏直接复用摘要，所以不会看到骨架。
- 未测真实移动网络和高延迟下的布局稳定性；现有断言覆盖 1440×900 与 390×844 无横向溢出。
