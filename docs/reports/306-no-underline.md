# 306 · 去掉 JavSP 当前导航/分类/标签下划线

## 基线

`git fetch origin main` 后 `HEAD = origin/main = 03d99478`（含 305 Apple 看片台重设计）。只改 JavSP 前端样式、浏览器测试、截图与文档；本地提交，不 push、不部署、不碰生产。

## 移除的规则与文件

- `frontend/src/style.css`
  - 删除 `:is(.sidebar, .drawer-content) nav .current span { text-decoration: underline; ... }`。
  - 删除 `.bottom-nav .current span { text-decoration: underline; ... }`。
  - 删除 `nav:is(.library-categories, .workspace-tabs) .button[aria-current=page]::after`（22×3px 珊瑚短条）、对应的 `nav:is(.library-categories, .workspace-tabs) .button[aria-current=page]` 覆盖（透明底）与只为它服务的 `position: relative`。
  - 删除 `nav.workspace-tabs { border-bottom: 1px solid var(--hairline); }`（短线所叠的容器底线）。
  - `:is(.library-categories, .workspace-tabs, .migration-tabs) .button[aria-current="page"]` 去掉 `box-shadow: inset 0 -2px var(--accent)`，不再使用 `--raised` 底与 `--hairline` 描边。
  - `.segments .button[aria-pressed=true]` 去掉 `box-shadow: inset 0 -2px var(--accent)`。
- `frontend/src/features/settings/migration.css`
  - 删除桌面 `.settings-layout .settings-tabs .button[aria-current=page] { background: var(--surface); color: var(--ink); box-shadow: none; }` 和仅给选中项改色的 `.settings-tabs .button[aria-current=page] svg` 规则。
  - 删除 `@media (max-width: 1040px)` 下 `.settings-layout .settings-tabs .button[aria-current=page] { box-shadow: inset 0 -2px var(--accent); }`。
- `frontend/src/features/scrape/scrape.css`
  - `.scrape-metrics .button[aria-pressed=true]` 去掉 `box-shadow: inset 0 -2px var(--accent)`。

保留的非当前导航下划线语义：默认 `a` 的 `text-underline-offset`、`.account a:hover`、`.section-heading a:hover`、`film-detail.css` 的 `.film-code-link:hover` / `.film-actresses a:hover`。`results-meta::after` 是读数列后的 1px 分隔线，`privacy-toggle` / `poster-card` 的伪元素与当前导航无关，均保留。

## 替代 active 设计（不使用底线、短条或下划线）

- 侧栏/抽屉当前项：珊瑚文字与图标 `#ff9988` + `--selected #49302f` 底 + 字重 650 + 图标 `stroke-width: 2.2`；新增 `:hover` 保持当前项样式，不再被普通 hover 覆盖。
- 手机底栏当前项：珊瑚文字 + `--selected` 圆角选中底（`border-radius: 12px`）+ 字重 650 + 图标 `stroke-width: 2.5`；`nav` 内边距 4/6px、项高 54px，整栏仍为 62px（触控 ≥54px）。
- 影片库分类 / 工作区 tabs 当前项：珊瑚文字 + `--selected` 底 + 字重 650；移除 `::after` 短条与容器底线。非当前项 hover 为 `--raised` 底 + 正文色。
- 设置 / 迁移 / 下载 tabs 当前项：继承同一珊瑚文字 + `--selected` 底 + 字重 650，桌面不再覆写成 `--surface`/正文色；图标随 `currentColor` 变珊瑚。
- 分段控件 `.segments` 与刮削指标 `.scrape-metrics` 的按压项：`--selected` 底 + 珊瑚文字 + 字重 650，去掉底部 inset 条；`segments` 非按压项 hover 为 `--raised` 底 + 正文色。

## 真实浏览器截图

`frontend` 内用内存 Vite 构建真实入口与完整 CSS，Chromium 独立页面、回环 origin 全路由拦截、`serviceWorkers: 'block'`、`reducedMotion: 'reduce'`，未连真实服务。命令 `node tests/ui304.browser.mjs after 306`（退出 0）重拍并写入 `docs/reports/306-no-underline/`：

| 场景 | 尺寸 | 文件 |
| --- | --- | --- |
| 影片库 | 1440×900 | `library-1440.png` |
| 影片库 | 390×844 | `library-390.png` |
| 工作台（scrape） | 1440×900 | `work-1440.png` |
| 工作台（scrape） | 768×1024 | `work-768.png` |
| 设置（FFmpeg） | 1440×900 | `s-ffmpeg-1440.png` |
| 设置（FFmpeg） | 390×844 | `s-ffmpeg-390.png` |
| 影片详情 | 768×1024 | `film-768.png` |
| 任务详情 | 768×1024 | `detail-768.png` |

与 `docs/reports/305-ui-apple/after/` 同名图逐像素对比（Pillow）：`library-1440` 0.25%（变化区域 `56,27–452,134`）、`library-390` 3.13%、`work-1440` 5.11%、`work-768` 7.13%、`s-ffmpeg-1440` 0.59%、`s-ffmpeg-390` 0.65%、`film-768` 0.01%、`detail-768` 0.01%。尺寸全部等于视口。305 的 `before/after` 目录保留为 305 历史证据，本次未覆盖。

306 分支还会跑满 30 场景 × 5 档（320/390/768/1024/1440）共 150 组合，除原 304/305 的溢出、首屏空间、焦点、触控与折叠断言外，新增 `checkNoUnderline`：
- 当前项（侧栏/抽屉、底栏、库分类、工作区 tabs、设置/迁移 tabs、segments、刮削指标）可见时：元素与内部 `span/strong/small` 计算 `text-decoration-line` 均不含 underline，`::before/::after` 均为 `none`，`box-shadow` 不含 `inset`。
- 当前项计算样式必须为 `rgb(255, 153, 136)` 文字/图标、`rgb(73, 48, 47)` 底、字重 ≥600；`nav.workspace-tabs` 的 `border-bottom-width` 为 `0px`。
- 非空校验：library 场景必有可见库分类当前项且对应侧栏（>700）或底栏（≤700）当前项；work 场景必有工作区 tab 当前项与指标按压项；discover/subscriptions 必有 segments 按压项；设置场景 >700 及 s-ffmpeg 展开导航后必有迁移 tab 当前项。

## 测试与构建

| 命令 | 结果 |
| --- | --- |
| `npm test`（frontend） | `tests 289 / pass 289 / fail 0` |
| `npm run typecheck` | 通过（`tsc --noEmit` 无输出） |
| `npm run build` | 成功，`app.js 371.66 kB (gzip 119.57 kB)`，写出被忽略的 `javsp_web/web/assets/next/` |
| `npm run test:browser:ui271` | `271 + 289 browser regressions passed` |
| `node tests/ui303.browser.mjs` | 退出 0 |
| `node tests/ui304.browser.mjs`（304 检查） | 退出 0 |
| `node tests/ui304.browser.mjs '' 305`（305 检查，不写图） | 退出 0 |
| `node tests/ui304.browser.mjs after 306` | 退出 0，150 组合通过新断言并重拍 8 张关键图 |
| 仓库根 `git diff --check` | 通过 |
| `python -m pytest tests/test_oneclick_update.py tests/test_docker_image_contract.py tests/test_retired_update_imports.py tests/test_ranking_snapshot_toggle.py tests/test_task_store.py -q` | `89 passed, 46 subtests passed` |

## 未验项与说明

- 未做真机、Safari/Firefox、系统字号放大、读屏、高对比/减少透明度偏好、弹窗与权限组合、真实数据/后端联调、同步/下载/更新。
- 截图只保存了指定的 8 张关键画面；其余 142 个组合只做 DOM/计算样式/尺寸/触控断言，未逐张留图。
- 305 报告「待复核项」第 2 条（当前导航同时用珊瑚字 + 已选底 + 650 + 下划线，下划线是否多余）已按业主反馈去掉下划线；第 3 条中分类索引由「无底托 + 珊瑚短线」改为「`--selected` 底 + 珊瑚字 + 650」，`workspace-tabs` 容器底线同时移除。
- 未 push、未部署、未改动生产环境或后端/接口/路由/权限逻辑。
