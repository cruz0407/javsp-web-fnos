# 312 · 落地 Lumen Glass 视觉风格（珊瑚主色 + 左下角浅/深色切换）

## 0. 基线、边界与交付物

- 仓库 `cruz0407/javsp-web-fnos`，`git fetch origin main` 后 `HEAD = origin/main = c4be1cda`（含 303–306 前端、307/309 风格原型、311 Lumen 深色修订）；独立 worktree `C:\Users\CRUZ\orca\workspaces\javsp-web-fnos\lumen-implement`，分支 `cruz0407/lumen-implement`。
- 只做视觉体系 + 珊瑚主色 + 浅/深色开关：**未改路由、权限、后端接口、数据结构与业务交互**（`javsp_web/*.py`、`go/`、`tests/` 零改动；`javsp_web/web/{next,login}.html` 只在 `<head>` 加了一段首屏主题脚本并把 `color-scheme` 改为 `light dark`）；未新增依赖（`frontend/package.json` 未动）；未 push、未部署、未触碰生产。
- 落地内容：309 的 A · Lumen Glass 浅色 + 311 的中性 Apple 深色，按业主两处修改——① 强调/主按钮从蓝改为老 JavSP 珊瑚（主按钮 `#ff9685` 底 + 深字；浅色文字强调用可读的深锈红 `#a3372a`；深色用浅珊瑚 `#ff9988`）；② 侧栏左下角（隐私开关/账号区）与移动抽屉左下角新增浅/深色切换，`localStorage` 持久化，首次跟随 `prefers-color-scheme`。
- 交付物：本报告、`docs/reports/312-lumen-implementation/`（26 张真实 Chromium PNG + `contrast.cjs` / `contrast-audit.json`）、`frontend/src/theme.tsx`、`frontend/tests/ui312.browser.mjs`、`frontend/tests/ui304.browser.mjs`（颜色断言更新 + `312` 矩阵模式）、`frontend/src/**/*.css` 17 个样式表、`javsp_web/web/{next,login}.html`。

---

## 1. 颜色体系：语义 token（`frontend/src/style.css` 顶部）

原来 17 个 CSS 文件里散落 **274 处 hex + 5 处 rgb()**，全部收敛为 **111 个语义 token**（浅色 `:root` / 深色 `:root[data-theme="dark"]` / 无 JS 降级 `@media (prefers-color-scheme: dark)`）。改完后组件规则里已无字面色（仅剩影片主图的透明度遮罩 `#000` 渐变与 `--canvas-layer` 极光渐变本身），`grep` 结果见 §7。

### 1.1 表面与文字

| 角色 | 浅色（默认） | 深色（311 中性 Apple 深色） | 对比 |
| --- | --- | --- | --- |
| 画布 `--canvas` | `#eef2fb` + 极光径向层（`--canvas-layer`） | `#0a0a0a` + 中性竖向渐变 `#101010 → #0a0a0a → #080808` | — |
| 内容面板 `--surface` | `#ffffff` | `#161616` | — |
| 次级面 `--surface-2` / `--rail` | `#f3f6fc` | `#202020` | — |
| 字段 `--field`（叠加后不透明参考 `--field-solid`） | `rgba(118,118,128,.12)` ≈ `#e9ecf3` | `rgba(120,120,120,.24)` = `#2e2e2e` | — |
| 抬升 `--raised` / hover `--raise-hover` | `rgba(118,118,128,.16)` / `.24` | `rgba(120,120,120,.32)` / `.42` | — |
| 线 `--line` / `--hairline` / 控件边 `--line-control` | `#dbe2ef` / `rgba(60,60,67,.14)` / `#6e7f9b` | `rgba(255,255,255,.12)` / `.08` / `#7c7c7c` | 控件边 4.06（白）/ 3.43（字段）/ 4.34 / 3.25（≥3） |
| 主文字 `--ink` | `#0f172a` | `#f5f5f5` | 17.85 / 16.60（对 surface） |
| 次文字 `--muted` | `#47536b` | `#b0b0b0` | 7.73 / 8.34 |
| 辅助字 `--label3`（占位/说明） | `#5f6b82` | `#9a9a9a` | 4.54（字段占位，最低）/ 4.83 |
| 焦点 `--focus` | `#0a66d8`（系统蓝，独立于强调色） | `#2e9bff` | 5.38 / 4.58（已选底） · 6.25 / 4.05（≥3） |

### 1.2 珊瑚主色（业主要求的改动 ①）

| 角色 | 浅色 | 深色 | 对比度 |
| --- | --- | --- | --- |
| 强调文字/图标/链接 `--accent` | `#a3372a`（深锈红，保证对白底 4.5:1） | `#ff9988`（浅珊瑚） | 对 surface 6.69 / 8.76；对画布 5.97 / 9.58 |
| 主按钮填充 `--accent-fill` | `#ff9685`（老 JavSP 珊瑚） | `#ff9988` | — |
| 主按钮文字 `--accent-ink` | `#321511`（深棕） | `#321511` | **7.96 / 8.12**（hover `#ff8a76` / `#ffb0a2`：7.31 / 9.58） |
| 主按钮描边 | `var(--accent)` = `#a3372a`（1px，对白 6.69，满足 3:1 边界） | `var(--accent)` = `#ff9988`（与填充同色） | 6.69 / 8.76 |
| 当前项已选底 `--selected` | `#ffe8e2`（珊瑚淡底） | `#383838`（311 中性石墨） | — |
| 当前项文字/图标 `--selected-ink` | `#a3372a` | `#ff9988` | 对已选底 5.70 / 5.68 |
| 分段当前滑块 `--seg-current-bg` / `--seg-current-ink` | `#ffe8e2` / `#a3372a` | `#383838` / `#ff9988` | 5.70 / 5.68 |
| 分段轨道 `--seg-bg` | `rgba(118,118,128,.13)` | `rgba(120,120,120,.22)` | — |
| 强调描边 `--accent-line`（警告 chip/状态边） | `#efbdb3` | `#6b4139` | — |

**没有蓝色主按钮/蓝色强调**：`--accent` / `--accent-fill` / `--selected-ink` / `--seg-current-*` 在两种主题下都是珊瑚系；`ui312.browser.mjs` 对每个 `.button.primary` 与每个当前项断言「不是蓝底（b > r + 8 即失败）」且颜色等于上面两套值。焦点环保留系统蓝（`--focus`），它是独立的焦点语义、与强调色分离（任务要求「焦点色独立合理，焦点不要变弱」），在 `prefers-contrast: more` 下更明显（3px 环 + 更强边界）。

### 1.3 状态、提示与媒体（两套主题独立取值）

| 角色 | 浅色 | 深色 | 对比（对各自 tint 底） |
| --- | --- | --- | --- |
| success `--success` / `--success-bg` / `--success-line` | `#0f7a3d` / `#e7f6ec` / `#b7e0c6` | `#3ed17f` / `#1c2a22` / `#2f5a41` | 4.85 / 7.57 |
| warn | `#8a5a00` / `#fff4e0` / `#ecd3a0` | `#e8c35a` / `#2a2418` / `#5c4a26` | 5.44 / 9.08 |
| danger | `#c0261c` / `#fdecea` / `#edb9b3` | `#ff6b60` / `#2e1d1b` / `#5e3733` | 5.19 / 5.75 |
| 提示条 `--notice-*`（琥珀） | `#fff6e5` / `#ecc98a` / `#7a4d00` | `#241f16` / `#57482a` / `#e8c76a` | 6.77 / 9.99 |
| 信息条 `--info-*` | `#edf3fb` / `#c3d4e8` / `#2a4a6b` | `#1b2430` / `#3a4d63` / `#cfe1f3` | 8.21 / 11.72 |
| chip `--chip-*` | `#f1f3f8` / `#d8dde8` / `#33405a` | `#242424` / `#3a3a3a` / `#d1d1d1` | 9.36 / 10.17 |
| 开关 `--switch-off` / `--switch-knob` | `#d5dbe7` / `#ffffff` | `#3a3a3a` / `#f5f5f5` | 10.43（深色白钮） |
| 媒体叠加（不随主题翻转） | `--on-media #ffffff`、`--on-media-muted #ffe2db`、`--scrim`、`--overlay-bg rgba(20,19,20,.90)`、`--media-badge-*`、`--media-scrim rgba(0,0,0,.60)`、`--stage-bg #171614`/`#0e0e0e` | 同左（`--on-media-muted #ffd9d1`） | 15.37（遮罩上） |

### 1.4 玻璃只做壳层（沿用 309/311 规则）

| 壳层 token | 浅色 | 深色 |
| --- | --- | --- |
| `--shell-bg` | `rgba(255,255,255,.58)` | `rgba(28,28,28,.72)` |
| `--shell-blur` / `-mobile` | `blur(30px) saturate(180%)` / `blur(26px) saturate(180%)` | `blur(30px) saturate(110%)` / `blur(26px) saturate(110%)` |
| `--shell-line` / `--shell-shadow` | `rgba(255,255,255,.72)` / 白高光 + 冷柔影 | `rgba(255,255,255,.08)` / 深柔影 |
| `--shell-solid`（减少透明回退） | `#ffffff` | `#1c1c1c` |
| `--nav-button-bg`（移动顶栏圆钮） | `rgba(255,255,255,.68)` | `rgba(44,44,44,.74)` |
| `--film-back-*` / `--film-back-solid` | `rgba(255,255,255,.62)` / `#0f172a` 字 / `#ffffff` | `rgba(28,28,28,.62)` / `#ffffff` 字 / `#1c1c1c` |
| 内容卡片 `--shadow-card`、海报 `--shadow-poster(-hover)`、按钮 `--shadow-button`、`--shadow-float/pop/control` | 冷调柔影、珊瑚 hover 环 `rgba(163,55,42,.32)` | 轻黑柔影、珊瑚 hover 环 `rgba(255,153,136,.55)` |

玻璃只出现在 `.sidebar`、`.mobile-header`、`.bottom-nav`、`.film-back`；`.panel`/`.state`/`.collection-header`/输入/表格/弹窗一律实色 `--surface`。

### 1.5 形状、排版与动效

- 圆角：卡片/弹窗 `--radius 22px`、海报 `16px`、控件/字段 `12px`、分段/索引 `10–14px`、标签 `--radius-tag 999px`（胶囊）、`--touch 44px`。
- 字体：系统栈（`SF Pro Text/Display → Segoe UI Variable → 系统中文栈`），标题用 `--font-display`、字距 `-.022em / -.015em`，等宽 `--font-mono`；不加载任何 webfont。
- 动效：`--motion 180ms cubic-bezier(.32,.72,0,1)`、海报 hover `--motion-slow 320ms` 上浮 3px + 放大 1.008；`prefers-reduced-motion: reduce` 下所有 transition/transform/`nav a:active` 过滤全部关闭并回到终态。
- 分段控件：`nav.library-categories` / `nav.workspace-tabs` / `.segments` / `.scrape-metrics` 用 `--seg-bg` 轨道 + `--selected` 珊瑚淡底滑块，`701px` 以上 `width: fit-content` 不再拉满整行（沿用 309 原型修正）。
- 具体组件重定：输入/下拉/搜索框为 `--field` 底 + `--line-control` 1px 边（3:1 边界）；`.chip` 变胶囊并按 warn/danger/success tint；`.notice`/`.notice.info` 用 notice/info token；`.privacy-toggle` 与 `.theme-toggle` 共用开关语言（珊瑚轨 + 深字钮）；状态节点（workflow/task/fnos/health/ffmpeg/plugin）全部改用 success/warn/danger 的 `*` / `*-bg` / `*-line` 三件套而不是旧硬编码色。

---

## 2. 浅/深色切换（业主要求的改动 ②）

### 2.1 状态与存储（`frontend/src/theme.tsx`）

- 存储键 **`javsp-theme`**，值 `'light' | 'dark'`。优先级：**已存的选择 > 系统 `prefers-color-scheme`**；没存选择时不写 localStorage，只跟随系统（并监听 `matchMedia('(prefers-color-scheme: dark)')` 的 `change` 实时跟随）；一旦点了开关就写入并固定，之后系统切换不再覆盖（`ui312` 用 `emulateMedia` 双向验证）。
- 解析结果写到 `document.documentElement.dataset.theme`（`'light'|'dark'`），CSS 立即响应，**不刷新、不导航、不重排**；`ui312` 断言切换前后 `.sidebar / h1 / 首张海报 / 分类栏 / 搜索框 / 账号区` 的 `getBoundingClientRect` 完全一致，且 `location` 未变。
- 跨标签页：监听 `storage` 事件，另一标签页切换后本页同步（`ui312` 双页验证）。
- 模块导入时同步执行一次 `paint()`（与 `privacy.tsx` 同一模式），因此即使在测试注入的 HTML（没有首屏脚本）里也不会出现未设主题的中间态。

### 2.2 首屏不闪色

- `javsp_web/web/next.html` 与 `javsp_web/web/login.html` 的 `<head>`（样式表之后、模块之前）各加一段内联脚本：
  `try{var t=localStorage.getItem('javsp-theme');if(t!=='light'&&t!=='dark')t=matchMedia('(prefers-color-scheme: dark)').matches?'dark':'light';document.documentElement.dataset.theme=t;}catch(e){}`
  并把 `<meta name="color-scheme" content="dark">` 改为 `light dark`（让浏览器原生控件/滚动条跟随）。
- CSS 侧兜底：`:root` 是浅色默认，`:root[data-theme="dark"]` 是深色；另外用 `@media (prefers-color-scheme: dark) { :root:not([data-theme="light"]) { … } }` 复制一份同样的深色 token，**脚本未执行（无 JS / 脚本被拦截 / 内联脚本晚于首绘）时仍按系统深色渲染**。`contrast.cjs` 会逐 token 比对这两个深色块，值不一致就 exit 1（当前 `darkBlocksIdentical: true`）。
- `ui312` 直接读 `javsp_web/web/next.html` 断言这段脚本存在；测试自己提供的 HTML 壳也带同一段脚本，所以 `colorScheme: 'dark'` 的新上下文在首绘前就是深色。

### 2.3 控件（`frontend/src/theme.tsx` 的 `<ThemeToggle />`）

- 位置：`main.tsx` 的 `account` 区（`<PrivacyToggle />` 之后、退出按钮之前）——这个区同时渲染在**侧栏左下角**与**移动抽屉左下角**，无需改抽屉结构；保留原有隐私开关、账号名、退出按钮与顺序（账号 → 隐私 → 外观 → 退出）。
- 形态：`<button role="switch" aria-checked={dark} aria-label="深色模式">`，内部是 34×20 轨道 + 14px 滑块（Sun/Moon 图标）+ «浅色 / 深色» 文本。状态由 `aria-checked`、图标形状、文字三处同时编码（不只靠颜色）；`title="切换浅色 / 深色外观"`。
- 键盘/触控：原生 `<button>`，可 Tab 聚焦、`Enter/Space` 切换，`:focus-visible` 3px 焦点环；加入 `@media (max-width: 820px), (pointer: coarse)` 的 44px 规则，`ui312` 在 390 抽屉中断言控件高、宽都 ≥ 44px，并在 Tab 后断言 `:focus-visible`。
- 宽度 701–960 的 108px 窄侧栏里，`.theme-toggle` 与 `.privacy-toggle` 一样居中并允许换行，`ui312`/`ui304` 在 768 下无横向溢出。
- 登录页（SPA 与静态 `login.html`）没有侧栏，故不放开关，但仍响应已存主题。

---

## 3. 改动文件

| 文件 | 改动 |
| --- | --- |
| `frontend/src/style.css` | 新增 Lumen token（浅/深/降级三块，111 个）+ 全部基础组件重定（壳层玻璃、按钮/输入/分段/标签/面板/海报/弹窗/健康页/偏好媒体查询）+ `.theme-toggle` 样式 |
| `frontend/src/theme.tsx`（新） | 主题解析/持久化/跨标签同步 + `<ThemeToggle />` |
| `frontend/src/main.tsx` | 只加 `import { ThemeToggle }` 与 `account` 区一行 `<ThemeToggle />` |
| 其余 15 个 CSS（`film-detail`、`film-preview`、`fnos`、`thumb-audit`、`manual-verification`、`preset-editor`、`next-workspace`、`scrape`、`migration`、`cover-editor`、`task-detail`、`workflow`、`Explore`、`ai-access`、`memory-monitor`、`workbench`） | 把全部字面色换成 token；状态 tint/border 改用 success/warn/danger 三件套；清除透明面板上的多余阴影（`.panel.scrape-queue`、`.task-detail-modal .task-detail.panel`、`.panel .panel`、`.film-detail-stills .gallery`） |
| `javsp_web/web/next.html`、`login.html` | `<meta name="color-scheme" content="light dark">` + 首屏主题内联脚本 |
| `frontend/tests/ui304.browser.mjs` | 306 颜色断言更新为浅色主题新值（珊瑚字 `rgb(163,55,42)` + 已选底 `rgb(255,232,226)`）；新增 `312` 模式跑五档矩阵（不写旧目录截图） |
| `frontend/tests/ui312.browser.mjs`（新） | 主题/持久化/系统默认/跨页/移动抽屉/珊瑚断言/计算对比度/两主题截图/深色 30 场景 × 5 档矩阵/页面审计 |
| `docs/reports/312-lumen-implementation/` | 26 张真实 PNG、`contrast.cjs`、`contrast-audit.json` |

未改：`frontend/src/**/*.tsx` 其他组件、`frontend/src/*.ts`、`javsp_web/*.py`、`go/`、`tests/`（pytest 静态断言用的 TSX/HTML 结构均未被破坏）。

---

## 4. 真实浏览器复验与实看结果

环境：本机 Windows Chromium（Playwright，`ms-playwright/chromium-*`），隔离内存 Vite 构建（真实入口 + 完整 CSS），回环 origin 全路由拦截、`serviceWorkers: 'block'`、`reducedMotion: 'reduce'`；无网络、无真实服务、无真实标题/番号/封面/凭据（封面是合成 SVG，标题是 海岸/远山/晨雾…、Demo）。

### 4.1 实看截图并修掉的问题（不是只看 DOM）

逐张查看了 26 张交付图，并把 30 个场景 × 两主题做成 1440 缩略接触板巡检，过程中实际发现并修复 7 个问题：

1. **浅色海报标题变白（最严重）**：`.poster-caption` 的 `--on-media` 白色同时作用于瀑布流的静态标题，浅色画布上几乎不可读。改为 `.masonry .poster-caption { color: var(--ink) }` 与 `:is(span, small) { color: var(--muted) }`；复拍后标题为深墨 + 次文辅助行。
2. **分段轨道拉满整行**：`nav.library-categories` 在 `auto 1fr auto` 页头里被撑到 900px（309 报告里记录过的同款问题）；`701px` 以上 `width: fit-content; justify-self: start`，库页与工作台、设置页的 5 个分段都回到内容宽度。
3. **任务队列/空态/登录卡多出卡片阴影**：给 `.panel/.state` 加 `--shadow-card` 后，原本透明的 `.panel.scrape-queue`、`.library-view .state`、`.panel .state:not(.state-error)`、`.film-detail-stills .gallery`、`.panel .panel` 都出现「悬空阴影」（工作台 1440 截图右侧可见矩形影）；逐一 `box-shadow: none`，并把登录卡改为实色 `--surface` 卡片。
4. **浅色主按钮边界不足 3:1**（`contrast.cjs` 报 `#ff9685` 对白 2.11）：主按钮加 1px 深锈红描边 `var(--accent)`（对白 6.69），深色主题下描边与珊瑚填充同色不可见；隐私开关与主题开关的开启态同步处理。复看登录页，珊瑚按钮带一圈锈红细边，观感更利落。
5. **滤镜栏 1px 错位导致 ui303 失败**：分段加 padding 后筛选行整体下移 6px，`<select>`（39px）与刷新按钮（38px）在居中时分成 86/87 两个 `offsetTop`。给库页筛选行的 select 固定 `height: 38px`（触控断言的 `min-height: 44px` 仍生效），ui303 恢复通过。
6. **移动端 390 首屏被历史滚动带偏**（测试环境问题，非产品缺陷）：同一标签页重复访问库页时 `library-position.ts` 会恢复上一次滚动位置，截图里 h1 被顶栏盖住。`ui312` 改为每张截图用独立上下文/标签页（`colorScheme` 决定主题），并断言 `scrollY === 0`。
7. **截图命名重复**（`drawer-390-390-light.png`）：`capture()` 拼名时重复宽度，改为 `drawer` / `library-contrast` / `library-reduced-transparency`；删掉首轮旧图后用最终 CSS 重拍 26 张。

另做一次全站自动巡检（两主题 30 场景）：**透明元素带阴影 0 处、文字对比 <3:1 的叶子节点 0 处**（这条检查已并入 `ui312` 的 `pageAudit`），浅色/深色均无「暗字压暗卡」「白字压白卡」的漏改。

### 4.2 截图索引（`docs/reports/312-lumen-implementation/`，26 张，全部等视口尺寸）

| 场景 | 浅色 | 深色 |
| --- | --- | --- |
| 影片库 1440×900 | `library-1440-light.png` | `library-1440-dark.png` |
| 影片库 768×1024 | `library-768-light.png` | `library-768-dark.png` |
| 影片库 390×844 | `library-390-light.png` | `library-390-dark.png` |
| 影片详情 1440×900 | `film-1440-light.png` | `film-1440-dark.png` |
| 影片详情 390×844 | `film-390-light.png` | `film-390-dark.png` |
| 整理与刮削 1440×900 | `work-1440-light.png` | `work-1440-dark.png` |
| 系统设置·FFmpeg 1440×900 | `s-ffmpeg-1440-light.png` | `s-ffmpeg-1440-dark.png` |
| 系统设置·FFmpeg 390×844 | `s-ffmpeg-390-light.png` | `s-ffmpeg-390-dark.png` |
| 发现 1440×900 | `discover-1440-light.png` | `discover-1440-dark.png` |
| 登录 1440×900 | `login-1440-light.png` | `login-1440-dark.png` |
| 移动抽屉（含主题开关）390×844 | `drawer-390-light.png` | `drawer-390-dark.png` |
| 提高对比 `prefers-contrast: more` 1440×900 | `library-contrast-1440-light.png` | `library-contrast-1440-dark.png` |
| 减少透明 `prefers-reduced-transparency: reduce` 1440×900 | `library-reduced-transparency-1440-light.png` | `library-reduced-transparency-1440-dark.png` |

其余 22 个场景（搜索/空/加载/错误/合集/系列/仅合集/订阅/图搜/任务队列/任务详情/渠道健康/预设/来源/飞牛同步/下载/AI 助手/设置 8 个 tab）由 `node tests/ui304.browser.mjs '' 312` 在浅色跑满 5 档断言与无下划线检查，由 `node tests/ui312.browser.mjs` 在深色跑满 5 档（溢出/主题/渲染/阴影/对比巡检），按「控制截图数量」不逐张留图。

### 4.3 对比度审计（`node docs/reports/312-lumen-implementation/contrast.cjs`，exit 0）

脚本直接解析 `frontend/src/style.css` 的真实 token（不复制数值），浅/深各 **33 对文字 + 10 对 UI 边界/焦点**，写入 `contrast-audit.json`；同时校验两个深色块逐值一致。

- 浅色：文字最低 **4.54**（`--label3` 占位字 / 字段底），UI 最低 **3.43**（控件边 / 字段底）。
- 深色：文字最低 **4.83**，UI 最低 **3.25**。

| 关键色对 | 浅色 | 深色 |
| --- | --- | --- |
| 主文字 / 面板 | `#0f172a`/`#ffffff` 17.85 | `#f5f5f5`/`#161616` 16.60 |
| 次文字 / 面板 | 7.73 | 8.34 |
| 强调文字 / 面板 | 6.69 | 8.76 |
| 强调文字 / 当前项已选底 | 5.70 | 5.68 |
| 主按钮字 / 珊瑚底 | `#321511`/`#ff9685` 7.96 | `#321511`/`#ff9988` 8.12 |
| 主按钮 hover | 7.31 | 9.58 |
| chip 字 / chip 底 | 9.36 | 10.17 |
| success / warn / danger 对各自 tint 底 | 4.85 / 5.44 / 5.19 | 7.57 / 9.08 / 5.75 |
| 控件边 / 面板 · 字段 | 4.06 · 3.43 | 4.34 · 3.25 |
| 焦点环 / 面板 · 已选底 | 5.38 · 4.58 | 6.25 · 4.05 |

**如实记录的三个低于 3:1 的「材质差异」对**（脚本标为 `info`，不计入失败）：`--accent-fill` 对白 2.11（浅色珊瑚填充本身，靠 1px `--accent` 描边 6.69 与深字 7.96 成立，3:1 由描边满足）；`--selected` 对面板 1.17 / 1.54、分段当前滑块对轨道 1.00 / 1.19——与 311 报告里 Apple 暗色侧栏选中胶囊（1.4:1）同一取向，当前项同时由珊瑚文字/图标（5.7:1）、字重 650、`aria-current` 与（分段）描边/滑块形状共同编码，不是唯一依赖底色。

---

## 5. 测试与构建结果

均在 `frontend/` 下执行（除 pytest 在仓库根）；以下是最终代码的实测输出。

| 命令 | 结果 |
| --- | --- |
| `npm test` | `tests 289 / pass 289 / fail 0` |
| `npm run typecheck` | 通过（`tsc --noEmit` 无输出） |
| `npm run build` | 成功，`app.js 373.87 kB (gzip 120.19 kB)`，写出被忽略的 `javsp_web/web/assets/next/` |
| `npm run test:browser:ui271` | `271 + 289 browser regressions passed` |
| `node tests/ui303.browser.mjs` | exit 0（分类/筛选单行、五档无横向溢出、任务图不截断、预设空态不占列） |
| `node tests/ui304.browser.mjs`（仅检查） | exit 0，30 场景 × 5 档 |
| `node tests/ui304.browser.mjs '' 312` | exit 0，30 场景 × 5 档（320/390/768/1024/1440）浅色矩阵：横向溢出 0、首屏空间阈值、键盘焦点、44px 触控、设置折叠按钮 Enter/Esc 回焦、`checkNoUnderline`（当前项无下划线、无 `::before`/`::after` 装饰、无 inset 阴影，颜色为新的珊瑚值，非空校验通过） |
| `node tests/ui312.browser.mjs` | exit 0：系统默认（light/dark 两个上下文）、首屏脚本存在、切换即时生效且不换 URL、`localStorage['javsp-theme']` 写入、刷新后保持、显式选择压过系统、双向 `emulateMedia` 不覆盖手选、跨标签页同步、390 抽屉开关 ≥44×44 且可 Tab 聚焦、当前项/主按钮颜色与「无蓝底」审计、两主题计算对比度 ≥4.5、切换前后 6 个区块几何完全一致、两主题 26 张截图、深色 30 场景 × 5 档（溢出/主题/渲染/阴影/对比巡检） |
| `node docs/reports/312-lumen-implementation/contrast.cjs` | exit 0，浅 33+10 对 / 深 33+10 对，两个深色块逐值一致 |
| `python -m pytest tests/test_oneclick_update.py tests/test_docker_image_contract.py tests/test_retired_update_imports.py tests/test_ranking_snapshot_toggle.py tests/test_task_store.py -q` | `89 passed, 46 subtests passed` |
| `git diff --check` | 通过（仅 CRLF 提示，无空白错误） |

未跳过、未放宽任何既有断言：`ui304.browser.mjs` 只把 306 写死的珊瑚/已选底由旧 306 深色值改为新浅色主题值，并新增 `312` 模式；`ui303`、`ui271`、`ui289`、`npm test` 全部原样通过。

---

## 6. 保留的不变量

- 306 的布局骨架与位置未变：208px 侧栏 / 108px 平板窄轨 / 移动顶栏 + 底栏 / 海报墙 5→4→3→2 列 / 详情大图 + 区块 / 左表单右队列 / 设置左索引右面板；只改颜色、材质、圆角、阴影、字距与少量背景几何（分段轨道 padding 3px、筛选行 select 固定 38px 高）。
- 305/306 的去下划线决定保留：当前项 = 珊瑚文字/图标 + 已选底 + 字重 650（分段含 `--seg-shadow` 滑块投影，**不是**下划线也不是 inset 条），`nav.workspace-tabs` 无底线；`ui304` 的 `checkNoUnderline` 在 150 组合上全部通过。
- 隐私模式（`html[data-privacy-mode]` 模糊规则）、`prefers-reduced-motion`、`prefers-contrast: more`、`prefers-reduced-transparency` 全部保留并扩展到新 token：高对比下 `--muted/--label3/--line/--line-control/--selected/--field` 加深、`.button/.chip/.panel/.poster-artwork` 加实体边；减少透明下侧栏/顶栏/底栏/返回按钮去掉 `backdrop-filter` 并改实色（`ui312` 断言 `backdropFilter === 'none'` 且背景不透明，两主题各验一次）。
- 状态不只颜色：chip/提示条/workflow 节点/fnos 与 health 状态都是「文字 + 图标/边框 + tint 底」；主题开关是「aria-checked + Sun/Moon 图标 + 浅色/深色 文字」。
- 焦点：`:focus-visible { outline: 3px solid var(--focus); outline-offset: 2px }`，`--focus` 在浅/深分别 5.38/6.25（对面板），`prefers-contrast: more` 不削弱。

---

## 7. 未做 / 未验证 / 限制

- 单浏览器实拍：只在 Windows Chromium（Playwright）验证；未在 Safari/Firefox、真机 iOS/Android、低端 GPU/旧 WebView 上看 `backdrop-filter` 观感与性能（`prefers-reduced-transparency` 有 CSS 回退 + CDP 仿真断言，但未在真实系统偏好下切换验证）。
- 未做读屏（NVDA/VoiceOver）、Tab 顺序全链路、axe 自动化扫描；对比度为 WCAG 2.x 相对亮度计算（`contrast.cjs` + 浏览器内计算），不是实时工具。
- 未覆盖系统字号放大、125%/150% DPI、320px 详情页的逐张留图（320 在矩阵里只做断言不留图）；`prefers-contrast: more` / `reduced-transparency` 只重拍库页，未逐页留图（但自动巡检覆盖了两主题 30 场景）。
- 未与真实海报库（混合冷暖封面）校准；`--canvas-layer` 浅色极光的五个径向层保留了 309 的冷色 + 一处暖色底光，真实封面混色下的观感需真机确认。
- 有 3 对「材质差异」低于 3:1（见 §4.3），是有意的 Apple 暗色/浅色取向并有文字+图标+`aria-current` 多编码，但仍建议在强光/低对比屏上人工复核。
- 未验证多用户同时在线后主题切换对既有隐私开关状态的影响（两者独立存储键，逻辑上互不影响）；`login.html` 静态页不提供开关（无侧栏），只跟随已存/系统主题。
- 未 push、未部署、未访问生产或真实站点/凭据；`javsp_web/*.py`、`go/`、路由/权限/接口/数据零改动。
