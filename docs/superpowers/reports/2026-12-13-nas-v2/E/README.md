# E 路线：前端一致性与首屏 P1

基线 `a39484325a7ad2dd65b9e63481904b411d3de157`，工作区 `nasv2-E`，分支 `perf/nasv2-E-frontend`。计划 §2、§3E、§4。

## 环境与样本

| 项 | 值 |
|---|---|
| 系统 | Windows 10.0.26300 / x64 |
| Node | 24.16.0（frontend/package.json 要求 ≥22.12） |
| Python | 3.12.10 |
| 浏览器 | Playwright 1.58.2 Chromium，headless |
| 隔离服务 | `scripts/next_preview.py --login-free --task-detail`（临时 fixture，独立端口 8393；基线用同一脚本在 `nasv2-A` 树、端口 8397） |
| 前置 | `npm --prefix frontend ci`；`npm --prefix frontend run build`（`javsp_web/web/assets/next/`） |
| 采集 | `frontend/tests/nasv2-e.browser.cjs`，每视口一次首访/返访/刷新；`frontend/tests/nasv2-e-behavior.browser.cjs` 逐场景 |
| 样本量 | 每个视口 7 个页面 × 首访 + 返访；冷启动 1 次/视口（另有 3 轮基线/候选交替冷启动，见下） |

`transfer` 为 Chromium 记录的网络字节；`LCP` 为首屏最大内容绘制（ms，页面相对时间）。单次本地样本只用于同机前后对照，不作线上分位承诺。

```bash
npm --prefix frontend run typecheck && npm --prefix frontend test && npm --prefix frontend run build
node frontend/tests/nasv2-e.browser.cjs --json <out> --shots <dir>
node frontend/tests/nasv2-e.browser.cjs --root ../nasv2-A --port 8397 --json <baseline> --shots <dir>
node frontend/tests/nasv2-e-behavior.browser.cjs --scenario <name>
```

## 首屏与返访

默认入口 `/next`（未带 hash，重定向到 `#/library`）：

| 指标 | 基线 | 候选 | 说明 |
|---|---|---|---|
| 冷启动 JS | 113,365 B | 114,042 B | +677 B，为恢复/预取代码；app.js 105,874→106,551 B |
| 冷启动 CSS | 16,781 B | 16,781 B | 未拆 CSS |
| LCP 1440/390/320 | 572 / 244 / 248 ms | 568 / 240 / 264 ms | 单次样本，320 宽 +16 ms 属噪声 |
| Library chunk 开始 | 318 ms（`/api/auth/me` 279–284 ms 之后） | 248 ms（auth 273–280 ms 之前） | 预取与鉴权并行 |
| 3 轮交替冷启动 cardMs | 1190 / 958 / 951 | 1128 / 985 / 942 | 无回退 |

各页首访（1440 宽；390/320 的 chunk 字节相同）：

| 页面 | 首访 JS（基线→候选） | 首访 API 请求 | 返访 JS / 请求 | 主要来源 |
|---|---|---|---|---|
| 影片库 | 5.7+1.3+0.5 KB（冷启动已计） | 1（首屏列表） | 0 B / 1（列表重取） | `/api/tasks?view=overview` |
| 发现 | 6.0 → 6.0 KB | 11 | 0 B / 0 | sources、first-page、完整榜单、8 张 backdrop |
| 图搜 | 2.6 → 2.6 KB | 1（索引状态） | 0 B / 0 | `/api/image-search/status` |
| 工作台 | **40.1 → 24.2 KB，11 → 10 个 chunk** | 4 | 0 B / 0 | presets、runtime、schedules、task list |
| 飞牛同步 | 11.5 → 11.5 KB | 2 | 0 B / 0 | status、history |
| 下载管理 | 6.7 → 6.7 KB | 1 | 0 B / 0 | downloads |
| 系统设置 | 12.8 → 12.8 KB | 2 | 0 B / 0 | media-servers、cookiecloud |

- 工作台节省来自把 `refreshRecords` 从 `organize/TaskInspector.tsx` 移到 `query.ts`：此前 `OrganizeForm → TaskInspector → FilmPreview` 把 32.7 KB（TaskInspector）和 17.2 KB（FilmPreview）静态拖进工作台图。Organize 详情页仍按需加载它们。
- 返访（导航离开再回）没有新增 chunk 传输；除影片库外 0 请求（影片库按访问重建无限列表，属既有语义）。
- 全部 7 页首访没有相同 GET 的重复请求；发现页的 first-page 与 complete 是两个不同端点的既有回退，不合并。
- 首访长任务：基线 1440 宽在飞牛/下载/设置各出现 1 次 61 ms（同一次采集），候选全部为 0；单样本，不作结论。
- 刷新：固定名 `app.js`/`app.css` 与哈希 chunk 均返回 300 B 的 304 重验证（`Cache-Control: public, no-cache`）。当前中间件只在 `?v=ASSET_VERSION` 时给 immutable，`next.html` 引用不带 v，所以哈希 chunk 也没用上长期缓存。`server.py` 归整合者，建议接线（不改本路文件）：

```diff
 if request.url.path.startswith("/assets/"):
-    response.headers["Cache-Control"] = "public, max-age=31536000, immutable" if request.query_params.get("v") == ASSET_VERSION else "public, no-cache"
+    hashed = request.url.path.startswith("/assets/next/assets/")
+    response.headers["Cache-Control"] = "public, max-age=31536000, immutable" if request.query_params.get("v") == ASSET_VERSION or hashed else "public, no-cache"
```

未采用“所有资源 immutable”：`app.js`/`app.css` 是固定名，必须保留重验证；`next.html` 已 `no-store`。

## 行为对照（片库/发现/图搜/工作台/同步/下载/设置）

| 场景 | 结论（候选实测；相关代码未改的项基线同路径） |
|---|---|
| 空态 | 各页 `State`：影片库为空/无匹配、榜单暂无、图搜无结果、下载无任务、记录空；保留 |
| 加载态 | `State mode=loading` / skeleton；保留 |
| 错误与重试 | `Failure` 带重试；图搜索引操作失败仍无重试（既有，未改） |
| 权限 | 受限角色导航只剩 6 项（无系统设置/AI 助手）；直达 `#/settings`、`#/scrape?tab=automation`、`#/downloads?tab=settings` 均显示“权限不足” |
| 分页 | 影片库无限滚动 + 手动“加载更多”；工作台 offset 分页；整理记录分页；保留 |
| 旧书签 | `#/rankings`、`#/subscriptions`、`#/dashboard`、`#/maintenance`、`#/overview` 与 `/classic` 全部到达目标 |
| 隐私 | `javsp-web.privacy-mode` 写入 localStorage，刷新保持（实测 0→1→刷新 1→0） |
| 加载中切筛选 | 先搜索再切合集，旧请求晚到不覆盖（2 请求，最终 `#/library?q=CJOD&collection=collection`，0 部影片） |
| 隐藏→回焦（图搜） | 隐藏 6 s 0 次状态请求；回焦 1 次（用 `visibilityState`+`blur/focus` 合成；`useApi` 未改） |

同名 UI 未合并不同领域状态：图搜索引状态、飞牛同步状态、下载器状态各自保留。

## 视口与截图

- 1440×900、390×844、320×640；7 页 × 3 视口，`document.scrollWidth - innerWidth` 全部为 0（无横向溢出）。
- 截图：`shots-baseline/`、`shots-candidate/`（各 21 张）。像素对比：除发现页榜单缩略图 0.01–0.08% 外全部为 0，工作台/设置等无视觉变化。

## 实现

| 提交 | 内容 |
|---|---|
| `test(e)` | 首访/返访采集脚本与行为场景脚本（旧资源 404、预取、筛选竞态、隐藏、权限、旧书签、隐私、任务详情） |
| `feat(e)` | `chunk-recovery.ts` 与 `main.tsx`：路由表统一 lazy + 当前路由/悬停预取；哈希 chunk 404 时一次自动刷新（30 s 窗口，失败显示“页面加载失败”卡片）；`query.ts` 承载 `refreshRecords` 以拆掉工作台对 TaskInspector/FilmPreview 的静态依赖 |
| `docs(e)` | 本报告与 baseline/candidate JSON、截图 |

复现红测：基线在发现页 chunk 首次 404 时整页空白（`blank: true`，`pageerror: Failed to fetch dynamically imported module`）。候选同一场景自动刷新后到达“发现”；持续 404 时保留外壳并显示“页面加载失败”（3 次请求后停止，无循环）。

预取证据：冷启动 Library chunk 请求从“鉴权完成后”提前到“鉴权完成前”；悬停“发现”再点击只发 1 次 chunk 请求。

## CSS

未拆分，保持 `cssCodeSplit: false`。理由：`app.css` 89.5 KB / gzip 16.6 KB，是一份阻塞样式；按路由拆分后懒路由的 CSS 要到 JS 到达才注入，首访会出现无样式帧，而可节省的 gzip 只有数 KB，低于 app.js 106 KB gzip。`next.html` 已预加载 `app.css`，保持不变。本路不改全局 CSS。

## 未测

- 真实 NAS、媒体服务器、飞牛库、下载器与生产登录；全部为合成 fixture。
- 真实部署替换哈希（用 Playwright 拦截 404 模拟）、CDN/反代缓存行为。
- 真实浏览器标签隐藏（headless 用 `visibilityState` 合成）、Safari/Firefox、真机 390/320。
- 图搜索引重建/暂停的真实长任务；本路未改其轮询。
- `server.py` 的 immutable 接线由整合者完成，本路只给 diff。

## 风险与回退

- 自动刷新只针对动态 import 失败，30 s 内同 chunk 只刷新一次；存储不可用时直接显示错误卡片，不循环。
- 预取会让登录页也拉取默认 Library chunk（约 5.7 KB gzip）；悬停预取只在指针/焦点意图时发生。
- 回退：按提交逆序 revert 实现与测试提交即可；无数据、接口或迁移变化，已知基线 `a394843`。