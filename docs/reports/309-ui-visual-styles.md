# 309 · 海报墙不动，换三套皮肤：三个明显不同的 JavSP UI 视觉风格

## 0. 基线、边界与交付物

- 仓库 `cruz0407/javsp-web-fnos`，独立 worktree `ui-visual-styles`；`git fetch origin main` 成功，`HEAD = origin/main = 9df19d3e`（含 303/304/305/306 与 307 设计方向文档）。
- 本任务**没有改动任何生产前端源码、后端、路由、权限或数据**；`frontend/`、`javsp_web/`、`go/` 等目录零改动。所有新增文件都在 `docs/reports/309-ui-visual-styles.md`（本文件）与 `docs/reports/309-ui-visual-styles/` 下。未 push、未部署、未访问真实站点/生产/凭据。
- 业主澄清：*“额，我现在本来就是海报呀，主要是ui风格设计呀”* → 本任务**保持 306 的页面布局骨架**（208px 侧栏 / 108px 平板轨 / 移动顶栏 + 底栏；影片库页头 + 分类 + 搜索筛选行 + 计数 + 瀑布海报墙；整理与刮削左表单右队列；设置左索引右面板；影片详情大图 + 区块），只换**视觉语言**：表面材质、明暗与色彩层级、字体字号质感、控件形状/圆角/描边/阴影、图标/标签/状态、留白节奏、动效反馈、Apple 味与品牌辨识度。
- 全部原型与截图使用 JavSP 自己的 logo（`javsp_web/web/assets/javsp-logo.png`，经 307 fixtures 复制）与中性夹具（封面为本地合成抽象图 `_fixtures/cover-01…12.png`，标题为 海岸/远山/晨雾…、`Demo`、`12 部影片`、`第 1–3 条，共 3 条`），无真实标题、番号、封面、路径、凭据或生产数据；原型为 `file://` 本地静态 HTML/CSS，不访问网络。
- 交付物：
  - 报告：`docs/reports/309-ui-visual-styles.md`（本文件）
  - 原型：`docs/reports/309-ui-visual-styles/{lumen,clay,brass}/{library,film,work,settings}.html` + 各自 `style.css` + `shots/`
  - 共享布局骨架：`docs/reports/309-ui-visual-styles/_shared/layout.css`（**三个方向逐字节共用**，只有几何/栅格/断点）
  - 生成与审计脚本：`build.cjs`、`screenshot.cjs`、`contrast.cjs`；审计结果 `shots-audit.json`、`contrast-audit.json`
  - 对比板：`docs/reports/309-ui-visual-styles/overview.html`、`overview-1440.png`（306 现状 vs 三方向，5 组画面）
  - 306/305 只读对照图：`baseline/`（见 `baseline/README.md`）
  - skill 证据：`evidence/README.md`（ui-ux-pro-max 全部查询与结果）、`evidence/apple-design-skill-citations.md`（HIG 引用清单）

---

## 1. 实际使用的 skill、版本与生成摘要

### 1.1 nextlevelbuilder/ui-ux-pro-max-skill

- 复用 307 在仓库外克隆的 `C:/Users/CRUZ/tmp/307/ui-ux-pro-max-skill`，本次核对 commit **`c5bf3c9af7498dd38ffc0cf74b3c244208d42ea6`**（2026-12-28），`skill.json` 版本 **2.15.0**；未安装 CLI、未改全局依赖、未提交该仓库。
- 在 `.claude/skills/ui-ux-pro-max` 下运行 `python scripts/search.py ...`，全部 24 条查询输出保存于 `evidence/`，命令/结果/采用方式逐条见 `evidence/README.md`。
- **主证据**（命中并被采用）：
  - `style` → **liquid-glass**（Q01）、**apple-native-experience**（Q02）、**nature-distilled**（Q03）、**soft-ui-evolution**（Q04）、**academia-scholarly-mobile**（Q05c，父级 editorial-grid-magazine）。
  - `color` → G07 Glass/system-blue、G08 暖米+绿/陶土、G09 深色+金属强调、G18 自然暖绿。
  - `typography` → Q10（Spatial Clear / Inter System 家族）、Q11（Soft Rounded humanist）、Q12（Academia Mobile：衬线+书衬线+雕刻小标三声部）。
  - `icons` Q13（Phosphor Outline，语义/aria 规则）、`gsap/motion` Q14（Subtle 150–200ms / Standard 200–300ms、位移 ≤4px、只动 transform/opacity、reduced-motion 立即终态）、`ux` Q15（焦点外观 ≥2px 3:1、触控 44pt/24px+、reduced motion）、`product` Q16、`stack react` Q17、`stack html-tailwind` Q18。
  - 0 结果如实记录并重写一次：Q05/Q05b（academia 前两次 0 结果）、Q17 首次 0、Q18 首次 0；`--design-system` 三次（`ds-lumen/terra/brass.txt`）都先套落地页 pattern 并给出与媒体库不符的配色/风格，**不照抄**，以显式 `--domain` 结果为准（与 307 的发现一致）。
- 生成结果如何结合 JavSP 调整（不照抄）：
  - Liquid Glass 的“玻璃只做功能层 + reduced transparency 回退”被严格遵守；`clear` 变体只放在影片详情返回按钮（覆盖在媒体上）并加 55% 暗化层。
  - 生成器给的蓝紫 / 草绿 / 蓝橙落地页配色被放弃；A 用 Apple 派生蓝（白字 5.42:1），B 把陶土主色换成**苔绿**（避免与 306 珊瑚撞色系），C 把 `#C9A962` 黄铜与深红 `#8B2635` 只用于危险/提示。
  - 生成器建议的远程 Google Fonts 全部放弃（自托管/离线可用）：A 系统 SF/Segoe 栈，B Candara + Segoe 栈，C Palatino/宋体 + Segoe + Cascadia Mono。
  - 三方向的密度/动效分别取 5/6、5/4、6/3（标准/轻快、标准/柔和、稍密/克制）。

### 1.2 dickwu/apple-design-skill

- 本次新克隆到仓库外 `C:/Users/CRUZ/tmp/309/apple-design-skill`，commit **`1a49b2289d23e34be196334786c8d176827586a5`**（2026-12-23）；未提交、未复制代码/图片/字体。
- 读取并引用：`SKILL.md`、`references/tokens.md`、`references/web-build.md`、`references/hig/{liquid-glass,materials,color,typography,accessibility,motion,dark-mode,buttons}.md`；逐条引用与对应落到哪个方向见 `evidence/apple-design-skill-citations.md`。
- 关键落点：
  - `materials.md › Liquid Glass`：玻璃只属于功能层，内容层用标准表面 → A 的 sidebar/顶栏/底栏玻璃，卡片全部实色。
  - `tokens.md`：Apple 字体栈、`--accent-fill` 白字 4.5:1 的做法（A 的 `#0066d6`）、字号阶梯（34/22/15/12）、圆角 10/14/22、动效 0.3–0.4s `cubic-bezier(.32,.72,0,1)`。
  - `typography.md › Using system fonts`、`› Ensuring legibility`：不内嵌字体、不用细字重、最小字号 → 三方向全部系统字体栈，无 300 以下字重。
  - `accessibility.md › Vision`（4.5:1、颜色非唯一信号、Increase Contrast）、`› Mobility`（44×44 pt）；`buttons.md`（44pt 命中区、必须按压态）→ 三方向 `@media (prefers-contrast: more)`、`@media (prefers-reduced-motion)`、状态 chip 文字+边框双编码、≤820px 触控 44px、A/B/C 都有 pressed 反馈。
  - `dark-mode.md`：不在 app 内做独立明暗开关；仅沉浸媒体场景可单深色 → C 的合理性说明，A/B 跟随系统 `prefers-color-scheme`。

---

## 2. 三个 UI 视觉风格方向

> 三方向共用同一个 `_shared/layout.css`：所有位置、栅格、列数、断点、组件尺寸、换行与截断规则完全一致；所有差异都在各自 `style.css`（颜色/字体/圆角/边框/阴影/背景/过渡/偏好媒体查询）。实测结构签名（`shots-audit.json → signature`）：A/B/C 的 sidebar 宽 208→108→隐藏、海报墙 5→4→3→2 列、`.film-detail-hero` 60vh/42vh、workspace 双栏/单栏全部相同。

### 方向 A · 流光玻璃 / Lumen Glass

**一句话气质**：白昼下的 iOS 26 相册——冷调玻璃浮层悬在柔和极光底上，蓝色是唯一强调色，海报像展品一样被干净地托起。

- **参考依据**：liquid-glass（Q01）+ apple-native-experience（Q02）+ glass 配色（Q07）+ 系统字体（Q10）+ Apple HIG（materials/color/typography/accessibility/motion/web-build）。
- **颜色体系**（全部真实 hex；对比度用 `contrast.cjs` 按 WCAG 相对亮度计算）：

> 注（311）：下表「深色」列记录的是 309 交付时的旧深色。业主反馈「深色版的配色太丑了」后，311 已把 Lumen Glass 深色重做为中性 Apple 深色（纯黑/石墨灰 + 低饱和中性玻璃 + 单一 Apple 蓝），浅色不变；新深色 token、对比度与截图见 `docs/reports/311-lumen-dark-fix.md`。

| 角色 | 浅色（默认） | 深色（`prefers-color-scheme: dark`，309 旧值） | 对比度（浅/深） |
| --- | --- | --- | --- |
| 画布 canvas | `#eef2fb` + 冷紫/蓝极光径向层 | `#0b1018` + 深蓝/紫/暖径向层 | — |
| 侧栏 rail（玻璃） | `rgba(255,255,255,.58)` + blur 30px saturate 180% | `rgba(14,20,32,.58)` | — |
| 内容表面 surface | `#ffffff`（卡片实色，不用玻璃） | `#121926` | — |
| 次级表面 surface-2 | `#f3f6fc` | `#18212f` | — |
| 字段 field | `rgba(118,118,128,.12)` | `rgba(120,120,128,.32)` | — |
| 主文字 ink | `#0f172a` | `#f2f5fb` | 17.85 / 16.12（对 surface） |
| 次文字 label-2 | `#47536b` | `#b3bfd2` | 7.73 / 9.47 |
| 辅助字 label-3（caption） | `#5f6b82` | `#8d9ab0` | 5.37 / 6.19 |
| 强调文字 accent | `#005ec4` | `#6fb2ff` | 6.18 / 7.95 |
| 主按钮 accent-fill / on | `#0066d6` / `#ffffff` | `#6fb2ff` / `#06121f` | 5.42 / 8.52 |
| 选中 selected / ink | `#e3edff` / `#004c9f` | `#1b2c47` / `#a8d0ff` | 7.03 / 8.77 |
| 状态 success / warn / danger | `#0f7a3d` / `#8a5a00` / `#c0261c` | `#62c98a` / `#f0c987` / `#ff9a93` | 5.42 / 5.93 / 5.94 |
| 边框 line-control | `#7486a4` | `#5c6b82` | 3.69（UI 边界）/ 3.25 |
| 焦点 focus | `#0a66d8` | `#7bbcff` | 5.38（对 surface） |
| 提示条 notice | 底 `#fff6e5`、线 `#ecc98a`、字 `#7a4d00` | 底 `#33291a`、线 `#6b5624`、字 `#f0c987` | 6.77 / 9.10 |

- **字体与排版尺度**：`SF Pro Display/Text → Segoe UI Variable → 系统栈`（不加载 webfont）。H1 34px/700/-0.022em；H2 22px/700/-0.015em；正文 15px；caption 15px/600，副行 12px；分区小标 11px 大写 + .06em；数字 26px/600 tabular（`font-variant-numeric`）。
- **材质与层次**：**功能层玻璃、内容层实色**。玻璃只在 sidebar（blur 30/saturate 180%，1px 白高光边）、移动顶栏/底栏（blur 26）、影片详情返回按钮（clear 玻璃 + 55% 暗化）；内容卡片 `0 1px 2px + 0 10px 30px` 柔影；海报阴影 `0 0 0 1px rgba(16,24,40,.06) + 0 10px 22px`；无玻璃叠玻璃。
- **控件与圆角**：卡片 22px、控件/字段 12px、分段 tab 10px、封面 16px、胶囊 999px、标签 11px 圆角。主按钮为蓝色渐变 + 内高光 + 柔影；次按钮为灰色 tint 填充；按压 `scale(.97)`。
- **图标/标签/状态**：Lucide 风格线性 SVG，stroke 1.75（当前项 2.1，图标转强调色）；状态标签为 tinted 胶囊 + 绿点（文字 + 点，颜色非唯一信号）。
- **留白节奏**：间距 4/8/12/16/24，卡片内边距 16–24，页面左右 `clamp(20px,2.4vw,40px)`，海报墙 12px 栅格（≤599 为 8px）；首屏 5 列海报（1440）。
- **动效与 reduced-motion**：统一 `320ms cubic-bezier(.32,.72,0,1)`，hover 海报 `translateY(-3px) scale(1.008)`、按钮 `scale(.97)` 按压；`prefers-reduced-motion: reduce` 全部 transition/transform 关闭并回到静态终态。
- **偏好处理**：`prefers-color-scheme` 切深色玻璃（已截图）；`prefers-reduced-transparency` 玻璃变实色、去掉 `backdrop-filter`；`prefers-contrast: more` 提高 label、边框与选中底对比（`library-contrast-1440.png`）。
- **Apple 味**：直接来自 HIG 的系统字体、Large Title、分组实色卡、分段控件、clear glass 覆盖媒体、减少透明度/减少动效/提高对比三套系统偏好。
- **JavSP 品牌辨识度**：保留 logo 与 icon 图形；“唯一强调色 = 蓝”让海报成为唯一彩色主角；玻璃只出现在壳层，不与 306 的“全暗底 + 珊瑚”相似。
- **与 306 差异**：画布 `#eef2fb` vs `#0c0d10`（ΔE 91.8）；侧栏玻璃 vs 实心 `#15161a`（ΔE 88.9）；强调 `#0066d6` vs `#ff9988`（ΔE 95.5）；分段是“轨道+白色滑块”而非 tint 底；卡片 22px vs 16px；系统蓝 vs 珊瑚。**整体是浅色，因此一眼不同。**
- **实现方式/风险**：纯 CSS token + 规则即可（分段轨道直接复用现有 `nav.library-categories` / `nav.workspace-tabs` 容器，无需改 DOM）。风险：① 玻璃的 `backdrop-filter` 在低端设备/旧 WebView 上的性能与兼容（需保留实色回退，本原型已验证 reduced-transparency）；② 全站浅色意味着现有 CSS 里 214 处 hex 都要映射到语义 token；③ 夜间使用的偏好由深色变体承接，需真机复核；④ `.chip` 的绿点只是状态 chip 的装饰，落地时要避免把非状态 chip（如 warning）也带点。

### 方向 B · 和光陶土 / Warm Clay

**一句话气质**：晒过太阳的陶土与亚麻——暖燕麦底、奶油纸面卡片、苔绿按钮，所有隆起都是柔和的、可按下去的。

- **参考依据**：nature-distilled（Q03）+ soft-ui-evolution（Q04）+ 暖自然配色（Q08/Q18）+ humanist 字体（Q11）+ HIG 的字重/触控/按压态规则。
- **颜色体系**：

| 角色 | 浅色（默认） | 深色（`prefers-color-scheme: dark`） | 对比度（浅/深） |
| --- | --- | --- | --- |
| 画布 canvas | `#f4eee2` + 暖光径向层 | `#1c1913` | — |
| 侧栏 rail | `#fbf6ec`（渐变到 `#f8f2e6`，1px `#e5d9c2` 边） | `#221e17` | — |
| 内容表面 surface | `#fffdf8` | `#26221a` | — |
| 次级表面 surface-2 | `#f8f2e6` | `#2e2920` | — |
| 字段 field | `#f4ecdc`（内凹阴影） | `#2f2a20` | — |
| 主文字 ink | `#2b2117` | `#f3ecdd` | 15.50 / 13.46 |
| 次文字 label-2 | `#5c4d3b` | `#cbbda5` | 8.01 / 8.57 |
| 辅助字 label-3 | `#7a6a55` | `#a99a80` | 5.14 / 5.75 |
| 强调文字 accent（苔绿） | `#3f5c1f` | `#cfe39a` | 7.48 / 11.39 |
| 主按钮 accent-fill / on | `#476a22` / `#fffdf8` | `#b4cf77` / `#141a0b` | 6.16 / 10.26 |
| 选中 selected / ink | `#e6eed6` / `#334d17` | `#384024` / `#dbe9b6` | 7.93 / 8.48 |
| 状态 success / warn / danger | `#3c6b2e` / `#9a4f18` / `#a03224` | `#a4c98a` / `#e2b074` / `#ef9c8c` | 6.19 / 5.89 / 6.94 |
| 边框 line-control | `#9a876a` | `#7a6f5c` | 3.42（UI 边界）/ 3.21 |
| 焦点 focus | `#2f6a2f` | `#cfe39a` | 6.41（对 surface） |
| 提示条 notice | 底 `#fdf2df`、线 `#e3c089`、字 `#7c4a0e` | 底 `#352a1c`、字 `#f0c98d` | 6.66 / 8.97 |

- **字体与排版尺度**：`Candara（拉丁/数字）→ Segoe UI Variable → 系统中文栈`；正文 Segoe UI Variable 15px；H1 30px/700/-0.012em；H2 21px/700；caption 15px/650；小标 11px 大写 + .09em；数字 26px/700。
- **材质与层次**：**哑光、无玻璃、无模糊**。卡片与控件是“软陶隆起”：顶部 1px 白内高光 + 2 层暖棕柔影（`0 1px 2px rgba(96,74,40,.08) + 0 12px 28px rgba(96,74,40,.10)`）；输入框是“压痕”：内凹 2px 阴影 + 3:1 边线；背景是暖光渐变，不抢内容；海报 20px 圆角 + 暖棕描边影。
- **控件与圆角**：卡片 20px、控件/字段 14px、tab/标签 999px 胶囊、封面 20px、指标容器 18px。主按钮苔绿渐变 + 顶部内高光 + 底部 2px “厚度”边 + 柔影；hover 上浮 1px，active 下压 1px 并切内凹阴影（可按下去的物理感）；次按钮奶油凸起。
- **图标/标签/状态**：stroke 1.9（更圆润）；状态标签为奶油胶囊 + 深棕字 + 1px 暖边（无点，靠文字）；当前导航为浅苔绿圆角底 + 深苔绿字 + 内高光边。
- **留白节奏**：与 A 相同的栅格，但视觉上更松：页面左右同样的 gutter，卡片 24px 内边距，H1 略小、行高更舒展（1.55），海报 20px 圆角让网格间隙显得更软。
- **动效与 reduced-motion**：`260ms cubic-bezier(.22,.8,.32,1)`，hover 上浮 1–3px，active 下压 + 内影（不再用位移以外的属性）；`prefers-reduced-motion` 全关。
- **偏好处理**：深浅色跟随 `prefers-color-scheme`（深色是“暖炭褐”，已截图）；`prefers-contrast: more` 加深文字/边线/选中底；无玻璃所以无需 reduced-transparency 特判（保留了媒体查询占位以与 A 一致）。
- **Apple 味**：HIG 的系统字体不内嵌、避免细字重、44px 触控、必须的按压态、一处 1–2 个主按钮、跟随系统外观；把 Apple 的克制用在“留白 + 排版 + 一致的圆角体系”上，而不是玻璃。
- **JavSP 品牌辨识度**：暖色调与 JavSP 现有的“观影温度”一脉相承但完全告别深炭灰 + 珊瑚；苔绿是全新品牌记忆点，海报的暖色在奶油底上显色自然。
- **与 306 差异**：画布 ΔE 91.0、侧栏 ΔE 89.8、强调 ΔE 70.6；明暗、材质（哑光隆起 vs 平暗）、形状（20/14/999 vs 16/10/5）、tab（实心苔绿 vs 珊瑚淡底）、选中（苔绿浅底 vs 珊瑚褐底）全部不同。
- **实现方式/风险**：纯 CSS token + 规则，零 DOM 改动；**无常驻模糊，性能最好**。风险：① 暖底会让偏冷色的海报看起来更暖，需用真实封面校准；② Candara 只在 Windows 存在，Mac/Linux 会回退到 Segoe/SF 家族（可接受但需跨平台确认）；③ 大量柔影在低端屏可能出现“脏边”，需在 1x 屏复核；④ 苔绿主色对“播放/主操作”的通用语汇弱于蓝色，可在文案与图标上补足。

### 方向 C · 玄木铜金 / Nocturne Brass

**一句话气质**：私人藏书室里的媒体档案柜——桃花心木与橡木的暖黑、羊皮纸色字、黄铜刻度，衬线标题与等宽小标，海报像装框的图版。

- **参考依据**：academia-scholarly-mobile（Q05c，父级 editorial-grid-magazine）+ 深色金属/羊皮纸/黄铜/深红配色（Q09）+ 衬线三声部（Q12）+ 克制动效（Q14）+ `dark-mode.md` 的沉浸媒体单深色依据。
- **颜色体系**（单深色外观；`prefers-color-scheme: light` 不改，理由见下）：

| 角色 | 值 | 对比度 |
| --- | --- | --- |
| 画布 canvas | `#1c1714` + 暗角径向层 | — |
| 侧栏 rail | `#17120f → #1e1814` 渐变 + 1px `#4a3f35` 边 + 黄铜内线 | — |
| 内容表面 surface（橡木） | `#251e19` | — |
| 次级表面 surface-2 | `#2c241d` | — |
| 字段 field | `#2e2620`（内凹阴影） | — |
| 主文字 ink（羊皮纸） | `#ece2d3` | 12.82（对 surface） |
| 次文字 label-2 | `#c4b49c` | 8.10 |
| 辅助字 label-3 | `#a3947e` | 5.55 / 6.28（对 rail） |
| 强调文字 accent（黄铜） | `#d5b56c` | 8.33 / 9.01 |
| 主按钮 accent-fill / on | `#c9a962` / `#1c1714` | 7.90 |
| 选中 selected / ink | `#3a2c1e` / `#e2c27c` | 7.85 |
| 状态 success / warn / danger | `#a9c487` / `#e0ad5a` / `#e89898` | 8.55 / 8.05 / 7.33 |
| 标签 chip | 底透明、边 `#6b5844`、字 `#d5c2a4`（等宽 11px 大写） | 8.54（对 `#2e2620` 参考底） |
| 边框 line-control | `#8c7a62` | 3.97（UI 边界）/ 4.29 |
| 焦点 focus | `#f0d38a` | 11.26（对 surface） |
| 提示条 notice | 底 `#33231c`、线 `#7a3b34` + 3px 深红左条 `#8b2635`、字 `#f0b9a8` | 8.73 |

- **字体与排版尺度**：`Palatino Linotype / 宋体衬线`（H1 36px/600/+.005em，H2 22px/600，caption/标题 16px）；正文 `Segoe UI Variable` 15px；小标/编号/数据/标签用 `Cascadia Mono` 等宽大写 10.5–11px + .08–.14em 字距；数字 26px 衬线。
- **材质与层次**：**木与铜**。侧栏是暖木渐变 + 右缘 1px 黄铜内线；卡片 1px `#4a3f35` 边框 + `inset 0 1px 0 rgba(201,169,98,.08)` 刻线 + 深阴影；海报是“装框图版”：`0 0 0 1px #6b5844, 0 0 0 4px #1f1915` 双层框 + 深影（不改变单元格尺寸）；指标条是 6 格竖线分隔的“表”；无 blur/玻璃。
- **控件与圆角**：**小圆角**：卡片 6px、控件/字段 4px、标签 2px、封面 4px、品牌 4px、全圆仅返回按钮与头像。主按钮黄铜渐变 + 内高光 + 深影；次按钮深橡木渐变 + 1px 边；focus 3px 黄铜环。
- **图标/标签/状态**：stroke 1.6（更细、更“刻”）；状态标签为等宽大写小牌 + 黄铜边框；当前导航/当前 tab 为 `#3a2c1e` 底 + 1px 黄铜内框 + 黄铜字（无下划线、无底条）。
- **留白节奏**：与 A/B 同一栅格（布局不变），但“密而不挤”：小圆角、1px 线、等宽小标、海报外框让信息密度读起来像台账/图录；分区间距 28px。
- **动效与 reduced-motion**：`280ms cubic-bezier(.22,.61,.36,1)`，仅 hover 边框转黄铜、海报上浮 2px、按钮亮度变化；无弹簧、无缩放弹跳；`prefers-reduced-motion` 全关。
- **偏好处理**：**有意只做单深色**（引 `dark-mode.md`：“In rare cases, consider using only a dark appearance… immersive media viewing”）；`prefers-color-scheme: light` 保持同一深色；`prefers-contrast: more` 提亮次文/边框并强化海报框；`prefers-reduced-motion` 全关；无玻璃所以 reduced-transparency 无需处理。
- **Apple 味**：来自“排版即品牌”的编辑感（大字衬线、等宽小标、刻线、克制到几乎只有边框色变化的反馈）、单一强调色只给黄铜、无装饰性渐变/霓虹、动效只做反馈。
- **JavSP 品牌辨识度**：**最高**：黄铜 + 桃花心木 + 宋体标题 + 等宽小标 + 装框图版，是三个里最像“作品集/档案室”的；与 JavSP 的“整理与收藏”最贴。
- **与 306 差异**：仍是深色，所以亮度接近（画布 ΔE 6.6、侧栏 ΔE 6.1），但**色相家族** 从 306 的中性炭灰/蓝灰（`#0c0d10`、`#15161a`）换成暖棕（`#1c1714`、`#191410`），强调从珊瑚 `#ff9988` 换成黄铜 `#c9a962`（ΔE 37.1），字体从 sans 换衬线 + 等宽，圆角 16/10→4/4，海报加双层装框，tab 从珊瑚淡底换黄铜描边。**这是“同为深色但气质完全不同”的一版，不是换色。**
- **实现方式/风险**：纯 CSS。风险：① 因整站仍然暗底，若业主对“不同”的判据是明暗，这一版可能被认为变化不如 A/B 明显——必须在真实前端里看到衬线/装框/黄铜的差异；② 宋体/SimSun 在 Windows 小字号下偏细（本原型小字用等宽/无衬线，衬线只用于 H1/H2/片名，已验证 ≥16px 可用），Mac/Linux 回退到 Palatino/Georgia 会改变观感；③ 单深色不跟随系统浅色偏好，需业主确认；④ 暖色低对比氛围对户外强光可读性弱于 A/B（文字对已 ≥4.5:1，但仍需真机验证）。

---

## 3. 同布局高保真原型与真实浏览器截图

- 生成：`node build.cjs` 生成 3 × 4 页面 + `overview.html`；所有页面都引用 `../_shared/layout.css`（同一份）与各自 `style.css`。
- 真实渲染：`node screenshot.cjs`，本机 Windows Chromium（Playwright，`C:/Users/CRUZ/AppData/Local/ms-playwright/chromium-1255`），`reducedMotion: 'reduce'`、`deviceScaleFactor: 1`，`file://` 打开，无服务/无网络；视口 1440×900、768×1024、390×844。
- 截图总量 **43 张**：3 方向 × 4 页面 × 3 视口 = 36；每方向另加 `library-dark-1440.png`（`colorScheme: dark`）与 `library-contrast-1440.png`（`contrast: 'more'`）共 6；加 `overview-1440.png`（整页 1440×2063）。全部经 PIL 核对尺寸与视口一致（0 个不符）。
- **自动审计**（`shots-audit.json`，43 次捕获）：
  - 横向滚动 **0**（`documentElement.scrollWidth == 视口宽`，所有 43 次）；
  - 破图 **0**（所有 `<img>` 完整且 `naturalWidth > 0`）；
  - 无省略号约定的文字溢出 **0**（扫描 h1–h4/p/span/strong/em/dt/dd/a/button/label/li 的可见文本叶子）；
  - 当前项装饰回退 **0**（`:is(a[aria-current],a.current,button[aria-pressed=true]...)` 无 `text-decoration: underline`、无可见 `::before/::after` 条、无 `inset 0 -2px` 底部条——检查沿用 306 的不下划线不变量）；
  - console error / pageerror / requestfailed **0**；
  - 可见交互控件中高度 <30px 的 **0**（≤820px 时由 layout.css 把按钮/输入/链接/隐私开关提到 44px；`.skip` 为聚焦才可见的跳转链接，不计入）；
  - 每张截图的 `signature`（canvas、字体族、H1 字号/字重、海报圆角/阴影、按钮主色/圆角、tab 当前色、选中导航色）已写入审计 JSON，用来证明三方向不是同一套换色。

### 实际查看并修正（不是只看 DOM）

1. **首轮 390 截图发现侧栏没隐藏**：一次补丁误删了 `@media (max-width:700px){ .sidebar{display:none} }`，390 下 208px 侧栏留在页面上并挤压内容（lumen/library-390 可见）。恢复该规则并复查三方向 390 全部页面。
2. **分段/分类容器被拉满**：`.library-view .page-heading` 的中间列是 `1fr`，`nav.library-categories` 在 A 里带轨道底色时横跨到右端；把 `nav.library-categories` 改为 `justify-self:start; width:fit-content`（移动端仍 100%）。三个方向共享布局因此一并修正。
3. **整理与刮削的导语换行**：`.page-heading p` 的 `max-width:72ch` 使 1440 下导语折成两行（306 为一行），调为 84ch，1440 恢复单行；三方向一致。
4. **390 影片详情的“影片预览”按钮掉到文字下方**：`.film-preview-empty` 在 390 换行成两行（按钮掉第二行），改为移动端 `flex-wrap:nowrap` + 文本列 `flex:1 1 auto;min-width:0` + 11.5px 辅助文案；重拍后按钮稳定在右侧，与 306 一致。
5. **当前项装饰误报**：第一版审计把所有 `inset` 阴影都当成“当前项底部条”，把 clay/brass 的 1px 内框与 clay 的按压内影误判为 306 已删除的下划线；修正为只匹配 `inset 0 -N` 形态的底部条（当前项内框/内高光不算下划线），并保留 text-decoration 与伪元素检查。
6. **退出链接过矮**：桌面侧栏 `.logout` 只有 18px 高，加到 32px；`.skip` 从“小触控”统计中排除（它被裁切到 1px 直到聚焦）。
7. **暗色/高对比复核**：查看 `lumen/library-dark-1440`、`clay/library-dark-1440`、`brass/library-contrast-1440`、`lumen/library-contrast-1440`，确认暗色下文字/选中/chip 仍有对比，高对比下边线与次文明显变强。
8. **整体复核**：把每个方向的 12 张（4 页 × 3 宽）拼成检查板逐一查看（+ 逐张查看 1440/768/390 关键页），确认海报墙列数（5/3/2 或 5/4/3/2）、当前导航、当前 tab/metric 选中态、chip 状态、底栏当前项、设置移动端折叠条、影片详情返回按钮位置（桌面在侧栏右侧、移动在顶栏下方）都正确且不溢出。

### 截图索引

根目录 `docs/reports/309-ui-visual-styles/`；页面为 `<风格>/{library,film,work,settings}.html`，截图为 `<风格>/shots/<页面>-<宽度>.png`（1440/768/390 对应 1440×900 / 768×1024 / 390×844）。

| 风格 | 页面 | 1440×900 | 768×1024 | 390×844 |
| --- | --- | --- | --- | --- |
| A 流光玻璃 `lumen/` | 影片库 | `lumen/shots/library-1440.png` | `lumen/shots/library-768.png` | `lumen/shots/library-390.png` |
| A | 影片详情 | `lumen/shots/film-1440.png` | `lumen/shots/film-768.png` | `lumen/shots/film-390.png` |
| A | 整理与刮削 | `lumen/shots/work-1440.png` | `lumen/shots/work-768.png` | `lumen/shots/work-390.png` |
| A | 系统设置 | `lumen/shots/settings-1440.png` | `lumen/shots/settings-768.png` | `lumen/shots/settings-390.png` |
| A | 偏好附加 | `lumen/shots/library-dark-1440.png`、`lumen/shots/library-contrast-1440.png` | — | — |
| B 和光陶土 `clay/` | 影片库 | `clay/shots/library-1440.png` | `clay/shots/library-768.png` | `clay/shots/library-390.png` |
| B | 影片详情 | `clay/shots/film-1440.png` | `clay/shots/film-768.png` | `clay/shots/film-390.png` |
| B | 整理与刮削 | `clay/shots/work-1440.png` | `clay/shots/work-768.png` | `clay/shots/work-390.png` |
| B | 系统设置 | `clay/shots/settings-1440.png` | `clay/shots/settings-768.png` | `clay/shots/settings-390.png` |
| B | 偏好附加 | `clay/shots/library-dark-1440.png`、`clay/shots/library-contrast-1440.png` | — | — |
| C 玄木铜金 `brass/` | 影片库 | `brass/shots/library-1440.png` | `brass/shots/library-768.png` | `brass/shots/library-390.png` |
| C | 影片详情 | `brass/shots/film-1440.png` | `brass/shots/film-768.png` | `brass/shots/film-390.png` |
| C | 整理与刮削 | `brass/shots/work-1440.png` | `brass/shots/work-768.png` | `brass/shots/work-390.png` |
| C | 系统设置 | `brass/shots/settings-1440.png` | `brass/shots/settings-768.png` | `brass/shots/settings-390.png` |
| C | 偏好附加 | `brass/shots/library-dark-1440.png`、`brass/shots/library-contrast-1440.png` | — | — |
| 对照板 | 306 vs A/B/C | `overview-1440.png`（整页 1440×2063；源 `overview.html`） | — | — |
| 基线（只读） | 306/305 | `baseline/306-library-1440.png`、`306-work-1440.png`、`306-settings-1440.png`、`305-film-1440.png`、`306-work-768.png`、`306-library-390.png` | | |

### 视觉差异度（定量）

对 1440 影片库截图下采样到 72×45 后做 RGB 平均绝对差（0–255），以及区域均值在 CIE Lab 的 ΔE76：

| 指标 | 306 → A | 306 → B | 306 → C | A↔B | A↔C | B↔C |
| --- | --- | --- | --- | --- | --- | --- |
| 全图平均 RGB 差 | 111.3 | 109.0 | 24.5 | 8.7 | 95.2 | 91.9 |
| 侧栏区域 ΔE76 | 83.1 | 84.0 | 7.2 | 12.2 | 84.4 | 84.3 |
| 页头+画布区域 ΔE76 | 82.3 | 81.8 | 11.0 | 20.0 | 76.2 | 73.6 |
| token 强调色 ΔE76（`#ff9988` → 各自 accent-fill） | 95.5 | 70.6 | 37.1 | — | — | — |

解读（不粉饰）：A、B 是浅色体系，与 306 的整图/区域差异极大；C 与 306 同为深色，**亮度接近**（侧栏 ΔE 7.2、画布 11.0），C 的“明显不同”必须靠色相（中性冷灰→暖棕）、强调（珊瑚→黄铜 ΔE 37.1）、字体（无衬线→衬线+等宽）、圆角（16/10→4/4）与装框图版来成立——从对照板看是成立的，但如果业主只以“明暗变化”为判据，C 的说服力弱于 A/B。A↔B 都是浅色，全图平均差只有 8.7，但页头/画布区域 ΔE 20.0 且材质（玻璃 vs 哑光隆起）、强调色（蓝 vs 苔绿）、tab（白滑块轨道 vs 实心苔绿）与字体（SF vs Candara）不同，属于“同为浅色、不同物种”。

---

## 4. 对比与推荐

| 维度 | A 流光玻璃 | B 和光陶土 | C 玄木铜金 |
| --- | --- | --- | --- |
| 与当前 306 差异度（整体） | **很高**（浅色冷调 + 玻璃 + 蓝） | **很高**（浅色暖调 + 哑光隆起 + 苔绿） | **高但需看细节**（仍深色；靠暖棕/黄铜/衬线/装框） |
| 看海报体验 | **最好**：白色内容层 + 16px 圆角 + 柔影，海报是唯一彩色；冷底显色准确 | **好**：奶油底让封面显暖、20px 圆角更柔；暖底会轻微改色 | **好**：双层装框像展品，但 4px 圆角/细框让画面更“硬”，深底对暗部海报对比更低 |
| 耐看 / 质感 | 高：克制、系统感、不过时；但玻璃在低端机可能发糊 | **最高**：哑光、无玻璃、无渐变噪点，长时间看最不累 | 高：书卷气、有品牌故事；但衬线+等宽小字久看略“重” |
| 信息可读性 | **最好**：白底黑字，正文 17.85:1，辅助 5.37:1 | 好：暖底深字 15.5:1，辅助 5.14:1 | 好：羊皮纸/暖黑 12.8:1，辅 5.55:1；小标 10.5px 等宽最考验视力 |
| 可访问性（对比/触控/焦点/减动效） | 全部 ≥4.5:1、控件边 3.69、焦点 3px、44px、减动效/减透明/提对比全有；深色变体齐全 | 全部 ≥4.5:1、控件边 3.42、焦点 3px、44px、减动效/提对比有；**无模糊性能负担** | 全部 ≥4.5:1、控件边 3.97、焦点 3px/11.26、44px、减动效/提对比有；**不跟随系统浅色**是已知取舍 |
| 品牌辨识度（JavSP） | 中高：像“Apple 相册”，品牌感来自克制，稍缺独家记忆点 | 中高：暖调+苔绿有温度，与“看片/收藏”结合自然 | **最高**：铜金/木色/宋体标题/等宽小标，独一无二 |
| 实现工程量 / 风险 | 中：纯 CSS 可落，但要重映射全部颜色；玻璃性能与回退、浅色下既有对比度断言要重跑 | 中低：纯 CSS，无性能风险；要校准暖底对封面颜色与柔影脏边 | 中：纯 CSS；风险是业主“仍深色”的观感、宋体跨平台回退、单深色偏好 |
| 只改 CSS 主题的可落地性 | 高（零 DOM 改动；分段轨道直接复用现有 nav 容器） | **最高**（零 DOM 改动、无新属性依赖） | 高（零 DOM 改动；衬线只在标题/片名用变量） |

**推荐顺序：A 流光玻璃 → B 和光陶土 → C 玄木铜金。**

1. **首选 A（流光玻璃）**：业主抱怨“305/306 区别不大”，A 把明暗、材质、主色、控件形态、字体气质全部换掉，是最没有争议的“明显不同”；它同时是最 Apple 味道的一版（玻璃只做功能层、内容实色、系统字体、分段控件、系统偏好齐备），且强调色只有蓝，海报墙作为主角的体验最好。玻璃范围被限制在壳层，`prefers-reduced-transparency` 一键回退实色，性能可控。
2. **次选 B（和光陶土）**：如果业主更看重“耐看/温润/不刺眼”，B 是最舒服、最省性能的一版，也是落地风险最低的；苔绿 + 奶油底的辨识度足够，且日后想加“深色”已有暖炭褐变体。它的弱点是“媒体播放”的语汇不如蓝色直接、暖底会轻微改变海报色温。
3. **备选 C（玄木铜金）**：如果业主要求**必须保持深色**，那么 C 就是答案——它是“同为深色但完全不同的皮肤”，品牌辨识度最高，且因为只做单深色，CSS 变量最少。但若业主要以“明暗变化”来感知“不同”，C 可能再次被评价为“差不多”，所以排第三；可在 A/B 落地后作为“深色/典藏”外观的备选。

### 下一步：如何以最小侵入应用到现有前端（不改业务/路由/权限）

现状核对：`frontend/src` 的 TSX/TS **0 处硬编码颜色**；`frontend/src` 下 14 个 CSS 文件共有 **214 处 hex + 5 处 rgb()**。也就是说三套皮肤在技术上都是 **纯 CSS 换肤**：把颜色/圆角/阴影/字体收敛到 `frontend/src/style.css` 顶部的 `:root` 语义 token（建议再新增 `tokens.css`），并把各 CSS 文件里的字面色替换为 token；TSX、hooks、路由、权限、API、测试夹具完全不动。

**纯 CSS 就能做的（占 95%）**
- `:root` 语义 token：`--canvas/--rail/--surface/--surface-2/--field/--raised/--line/--line-control/--hairline/--ink/--label2/--label3/--accent/--accent-fill/--on-accent/--selected/--selected-ink/--chip-*/--success/--warn/--danger/--notice-*/--focus/--radius-*/--shadow-*/--font-*`（本原型 `lumen|clay|brass/style.css` 已是可直接搬用的 token 清单）。
- 组件规则：`.button`（含 `.primary`）、`input/select/textarea`、`.search-box`、`.chip`、`.poster-card` / `.poster-artwork` / `.poster-caption`、`.results-meta`、`nav.library-categories` / `nav.workspace-tabs`（分段/胶囊/描边三种皮肤都只改容器与按钮样式，不改 DOM）、`.scrape-metrics` / `.scrape-task-*` / `.scrape-pagination`、`.settings-layout` / `.settings-tabs` / `.settings-toggle` / `.migration-metrics` / `.notice`、`.film-detail*` / `.film-back` / `.film-poster-thumb` / `.facts`，以及 `main.tsx` 的侧栏/底栏/移动顶栏（`.sidebar`、`.bottom-nav`、`.mobile-header`、`.privacy-toggle`）。
- 偏好媒体查询：`@media (prefers-reduced-motion: reduce)`、`@media (prefers-reduced-transparency: reduce)`、`@media (prefers-contrast: more)`、`@media (prefers-color-scheme: dark)`（A/B）——306 已有 `prefers-reduced-motion` 与 `prefers-reduced-transparency`/`prefers-contrast` 片段，直接扩展即可。
- 现有对比度/无下划线/触控断言的调整：`frontend/tests/ui304.browser.mjs` 里 305/306 的断言写死了珊瑚 `rgb(255,153,136)`、`rgb(73,48,47)` 等计算值（见 306 报告），换肤后需把这些断言改为读取新的语义期望值；这只是测试数据更新，不改产品行为。

**需要组件小改的（很少，可选项）**
- **A 的玻璃**：不需要改 DOM——`body::before` 极光层与 `.sidebar`/`.mobile-header`/`.bottom-nav`/`.film-back` 的 `backdrop-filter` 纯 CSS 即可；如担心 Firefox 性能可加一个 `@supports not (backdrop-filter: blur(1px))` 实色回退（CSS 即可）。
- **A 的 chip 绿点**：当前 `.chip` 也用于非状态 chip（如 `chip warning`、`media-badge`）；若采用 A，把 `::before` 圆点限定到状态 chip（例如 `.chip.status::before`）或在 `ui.tsx` 的 `Chip` 上加一个 `tone` 类——这是唯一可能碰组件的小改。
- **A 的移动抽屉**：306 已有 `.nav-drawer` 抽屉（`[open]` 显示），A 的玻璃抽屉直接复用即可，无需改 `main.tsx`。
- **B/C 不需要任何组件改动**（B 只改样式；C 只改标题/片名/小标的 `font-family` 变量）。
- **图标**：三方向都沿用现有 SVG symbol，只调 `stroke-width` 变量；不需要换图标库。
- **文案**：三个方向都保留 306 的全部真实文案（`未找到可用的外部播放入口。`、`生成后显示 40 帧拼图；不会修改影片文件。`、`未找到 ffmpeg…` 等），不改任何功能语义。

**建议的落地步骤（不改后端/路由/权限/业务）**
1. 新建 `frontend/src/tokens.css`（或放进 `style.css` 顶部）：先原样搬入 306 现有值 → 跑现有测试确认零变化；再整体替换为所选风格 token。
2. 逐步把 14 个 CSS 文件中的 214 处 hex 映射到 token（`style.css` → `film-detail.css` → `scrape.css/next-workspace.css` → `migration.css` → 其余），期间用 `npm run build` + 现有测试保证不破坏布局断言。
3. 换 `main.tsx` 壳层的 CSS（玻璃/实色侧栏、底栏、移动顶栏），不改布局结构与导航链接计算。
4. 更新 `tests/ui304.browser.mjs` 中 305/306 写死颜色的断言（当前项/选中底/焦点环/chip 等），并新增所选皮肤的 `prefers-color-scheme`（A/B）、`prefers-contrast: more`、`prefers-reduced-transparency` 断言；跑满 5 档宽度矩阵。
5. 全量验证：`npm run typecheck`、`npm test`、`npm run build`、`npm run test:browser:ui271`、`node tests/ui303.browser.mjs`、`node tests/ui304.browser.mjs`、`git diff --check`，并重拍 306 同款 8 张关键图与 150 组合矩阵。
6. 在独立分支实施，不直接改 main；先在 1440/768/390 看真实海报校准（尤其是暖底对封面颜色、A 的玻璃对低端设备）。

**粗略工作量**：A ≈ 2–4 人日（token 映射 + 玻璃回退 + 测试断言）；B ≈ 1.5–3 人日（无玻璃，最少风险）；C ≈ 2–3 人日（token 映射 + 衬线回退验证 + 单深色约束确认）。均不含后端。

---

## 5. 未做 / 未验证 / 限制

- 原型为静态 HTML/CSS：仅有原生 `onclick` 的设置移动端折叠开关，没有真实搜索、筛选、分页、上传、抽屉开关、路由或数据；状态色/选中态只覆盖本页展示的 1–2 个状态（已完成/全部/当前项/未安装）。
- 未在真实 React 前端里应用任一皮肤（按要求不动生产前端）；因此 14 个 CSS 文件 214 处 hex 的映射只是可行性判断（已核实 TSX 0 处硬编码颜色），未逐条改写与实测。
- 未在真机、Safari/Firefox、低端 GPU/旧 WebView 上验证 `backdrop-filter` 性能与观感；`prefers-reduced-transparency` 无法用 Playwright 自动仿真，只做 CSS 实现与人工检查规则；`prefers-contrast: more` 与 `colorScheme: dark` 已用 Playwright 仿真并截图。
- 未覆盖 320px 宽度、系统字号放大、100%/125%/150% DPI、高对比下的 390 详情、键盘 Tab 顺序与读屏（原型有 skip link、`aria-current`、`aria-label`，但未做自动化可访问性扫描）；未做实时对比度工具（如 axe）扫描，对比度是按 WCAG 相对亮度公式在 `contrast.cjs` 中计算。
- 未做 A/B/C 的 30 场景 × 5 档真实前端矩阵；未与真实海报库（混合冷暖封面）校准；未做主题切换开关（按 HIG 不建议 app 内明暗开关，跟随系统）。
- 单深色的 C 未提供浅色变体，是有意取舍；A/B 的深色变体只验证了 library 1440 单页，未逐页截图深色版。
- 未访问真实站点/后端/生产/凭据；未 push、未部署；`frontend/`、`javsp_web/`、`go/` 零改动。

---

## 6. 复验命令与结果

| 命令（在 `docs/reports/309-ui-visual-styles/` 下） | 结果 |
| --- | --- |
| `node build.cjs` | 写出 3 × 4 HTML + `overview.html` |
| `node contrast.cjs` | 全部通过：lumen 浅/深 29 对、clay 浅/深 29 对、brass 18 对（文本全部 ≥4.5:1，UI 边线 ≥3:1），写入 `contrast-audit.json` |
| `node screenshot.cjs` | 43 次捕获，`0 flagged`（横向滚动 0 / 破图 0 / 文本溢出 0 / 当前项装饰 0 / console 错误 0 / 过小可见控件 0），写入 `shots-audit.json` |
| `git status --short` | 仅 `docs/reports/309-ui-visual-styles.md` 与 `docs/reports/309-ui-visual-styles/` 新增；`frontend/`、`javsp_web/`、`go/` 无改动 |
| 仓库根 `git diff --check` | 通过 |
| `git log` | 本地提交（见最终交付消息中的 commit SHA）；未 push、未部署 |
