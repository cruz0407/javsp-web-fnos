# 311 · 重做 Lumen Glass 深色配色（中性 Apple 深色）

## 0. 基线、边界与交付物

- 仓库 `cruz0407/javsp-web-fnos`，main 基线 `2fda0ed4`（含 309 三套同布局视觉风格原型/截图与报告），独立 worktree `lumen-dark-fix`，分支 `cruz0407/lumen-dark-fix`；本地 commit，**未 push、未部署**。
- 业主看过 309 的 Lumen Glass 深色截图后反馈：「深色版的配色太丑了」。本任务只重做 **Lumen Glass 的深色模式**（`prefers-color-scheme: dark` 及其与偏好媒体查询的组合），**浅色版保持逐字节不变**；布局骨架 `_shared/layout.css`、圆角/间距、玻璃只做壳层的规则、减少透明/高对比/减少动效偏好全部沿用。
- 改动范围仅限 `docs/reports/309-ui-visual-styles/` 下的 Lumen 样式/截图、生成与审计脚本，以及本报告 `docs/reports/311-lumen-dark-fix.md`、309 报告中的一条指向说明。**`frontend/`、`javsp_web/`、`go/` 等生产前端/后端/路由/权限/数据零改动**；沿用 309 的中性夹具与 JavSP 自己的 logo，没有真实标题/番号/封面/路径/凭据，未访问网络、未提交第三方仓库。

交付物：

| 文件 | 说明 |
| --- | --- |
| `docs/reports/309-ui-visual-styles/lumen/style.css` | 仅重写深色 token 与深色相关规则（浅色规则未改），新增深色 × 减少透明 / 深色 × 高对比 / 深色 × 移动壳层组合块 |
| `docs/reports/309-ui-visual-styles/lumen/shots/*-dark-*.png` | 17 张新深色截图（4 页 × 3 视口 + 深色对比/减少透明关键证据），浅色截图全部保留未改动 |
| `docs/reports/309-ui-visual-styles/lumen/shots/library-dark-1440-before.png` | 309 旧深色对照图（从 309 交付的 `library-dark-1440.png` 原样复制） |
| `docs/reports/309-ui-visual-styles/lumen/shots/library-dark-1440.png` | 新深色（同文件名替换为 311 新配色） |
| `docs/reports/309-ui-visual-styles/screenshot.cjs` | 新增 `--dark`（深色全套 + 深色偏好证据）与 `--overview-only`（只重拍对照板）；审计写入 `shots-audit-311-dark.json` / `shots-audit-311-overview.json`，不覆盖 309 的 `shots-audit.json` |
| `docs/reports/309-ui-visual-styles/build.cjs` + `overview.html` + `overview-1440.png` | 对照板新增「311 旧深色 → 新深色」与「新深色四页 1440×900」两组 |
| `docs/reports/309-ui-visual-styles/contrast.cjs` + `contrast-audit.json` | lumen 深色对更新为 311 新 token 并扩充到 31 对（浅色/clay/brass 对未改） |
| `docs/reports/309-ui-visual-styles/shots-audit-311-dark.json` | 17 次深色捕获的完整审计（含偏好仿真与计算后壳层材质） |
| `docs/reports/309-ui-visual-styles/shots-audit-311-overview.json` | 对照板捕获审计 |

## 1. 旧深色（309）的问题

对照图：`lumen/shots/library-dark-1440-before.png`（309 交付原图）。从截图与样式核对，问题与业主反馈一致：

1. **画布带冷紫/蓝彩色极光**：`body::before` 叠了 3 个彩色径向层（`#16233c` 深蓝、`#231b3a` 深紫、`#33201c` 暖棕）+ 蓝灰竖向渐变；整屏偏蓝灰浑浊。实测 1440 深色截图取样：画布 `rgb(9,14,24)`、色相 **220°**、饱和度 **62.5%**；画布顶部 `rgb(13,20,32)` 色相 217.9°。
2. **侧栏是深蓝玻璃**：`rgba(14,20,32,.58)` + `saturate(180%)`；取样 `rgb(10,18,31)`，色相 **217.1°**、饱和度 **67.7%**，与「中性玻璃」相去甚远。
3. **层级是 navy 蓝而不是黑灰**：`--surface #121926`、`--surface-2 #18212f`、`--line #243043`、`--field/--raised rgba(120,120,128,.32)`；选中态 `#1b2c47`（色相 216.8°）、分段当前项 `#22344f`（色相 216°）、chip `#1a2333`、film chip `rgba(18,25,38,.86)` 全部是蓝底。
4. **强调色/主按钮像塑料**：旧强调 `#6fb2ff`/`#84c0ff` 浅粉蓝渐变 + 内高光 + `#06121f` 字；实测主按钮像素 `rgb(126,188,255)` → `rgb(116,181,255)` 竖向渐变，在暗底上发灰发亮、缺乏干净的 Apple 蓝。
5. **文字与状态偏蓝**：`--ink #f2f5fb`、`--label2 #b3bfd2`、`--label3 #8d9ab0`、`--success #62c98a`、`--warn #f0c987`、`--danger #ff9a93` 都带冷色或偏粉，不属于「黑白灰层级」。
6. **阴影偏黑偏重**：`rgba(0,0,0,.4)` / `.45` / `.5` 多层叠加，暗底上显脏。

## 2. 新深色设计（中性 Apple 深色 / 暗色相册感）

设计依据：Apple HIG `dark-mode.md`（跟随系统外观，不在 app 内做明暗开关）、`materials.md › Liquid Glass`（玻璃只用于功能层，内容层实色）、`color.md`（语义色、单一强调色）、`accessibility.md`（文字 4.5:1、控件边界 3:1、Increase Contrast）。目标气质：干净、克制、现代的 Apple 深色（iOS/macOS 暗色相册）——中性纯黑/石墨灰分层、低饱和中性玻璃、清楚的黑白灰层级、单一且克制的 Apple 蓝；**去掉全部紫/蓝彩色光晕与彩色渐变**，不做霓虹/发光/拟物。

### 2.1 Token 表（深色，真实 hex；`contrast.cjs` 按 WCAG 2.x 相对亮度计算）

| 角色 | 309 旧深色 | 311 新深色 | 对比度（对标注底） |
| --- | --- | --- | --- |
| 画布 canvas | `#0b1018` + 蓝/紫/暖径向层 | `#0a0a0a` + 中性竖向渐变 `#101010 → #0a0a0a → #080808` | —（取样饱和度 0%） |
| 侧栏玻璃 rail | `rgba(14,20,32,.58)` + `blur(30px) saturate(180%)` | `rgba(28,28,28,.72)` + `blur(30px) saturate(110%)`，`border-right rgba(255,255,255,.08)` | —（取样饱和度 0%） |
| 内容表面 surface（实色） | `#121926` | `#161616` | — |
| 次级表面 surface-2 | `#18212f` | `#202020` | — |
| 字段 fill | `rgba(120,120,128,.32)` | `rgba(120,120,120,.24)`（over surface ≈ `#2e2e2e`） | — |
| 次按钮 raised | `rgba(120,120,128,.28)` | `rgba(120,120,120,.32)`（over surface ≈ `#383838`） | — |
| 面板描边 panel-border | `transparent` | `rgba(255,255,255,.07)` | 暗底上轻定义卡片 |
| 分隔线 line / hairline | `#243043` / `rgba(255,255,255,.12)` | `rgba(255,255,255,.12)` / `rgba(255,255,255,.08)` | — |
| 控件边界 line-control | `#5c6b82` | `#6e6e6e` | 3.55（对 surface）/ 3.88（对 canvas），UI ≥3 |
| 主文字 ink | `#f2f5fb` | `#f5f5f5` | 18.16（canvas）/ 16.60（surface）/ 14.94（surface-2） |
| 次文字 label-2 | `#b3bfd2` | `#b0b0b0` | 9.13 / 8.34 / 7.51 / 6.26（field） |
| 辅助字 label-3 | `#8d9ab0` | `#9a9a9a` | 6.43（surface）/ 7.04（canvas）/ 5.79（surface-2）/ 4.83（placeholder on field） |
| 强调文字 accent（链接/图标/搜索） | `#6fb2ff` | `#2e9bff`（Apple 蓝，暗色链接蓝） | 6.25（surface）/ 6.83（canvas）/ 4.69（field 上的「搜索」） |
| 主按钮 accent-fill / on-accent | `#6fb2ff` 渐变 / `#06121f` | `#0071e3` 实色 / `#ffffff`（无渐变、无内高光） | 4.70（默认）/ 5.40（hover `#0067d4`） |
| 选中 selected / ink | `#1b2c47` / `#a8d0ff` | `#383838` / `#ffffff`（中性石墨灰胶囊） | 11.73；当前图标 `#2e9bff` 对 selected 4.05（UI ≥3） |
| 分段当前 tab 滑块 / 字 | `#22344f` / `#a8d0ff` | `#6b6b6b`（iOS 暗色 segmented 滑块）/ `#ffffff` | 5.33；滑块对轨道 `#202020` 3.06（UI ≥3） |
| chip | `#1a2333` / `#2a3a54` / `#c3cede` | `#242424` / `#3a3a3a` / `#d1d1d1` | 10.17 |
| 状态 success / warn / danger | `#62c98a` / `#f0c987` / `#ff9a93` | `#3ed17f` / `#e8c35a` / `#ff6b60` | 9.16 / 10.67 / 6.48 |
| 提示条 notice | `#33291a` / `#6b5624` / `#f0c987` | `#241f16` / `#57482a` / `#e8c76a`（仅提示条语义色，低饱和琥珀） | 9.99 |
| 影片详情 chip（覆盖海报） | `rgba(18,25,38,.86)` / `#a9e3c0` | `rgba(28,28,28,.86)` / `#d7e8dc` + 绿点 | 13.36（对 `#1c1c1c`） |
| 开关关 switch-off | `#2a3547` | `#3a3a3a` | 中性灰轨 + 白钮 |
| 焦点 focus | `#7bbcff` | `#2e9bff`（与 accent 同一蓝） | 6.25（surface）/ 4.69（field） |
| 阴影 | `rgba(0,0,0,.4–.5)` 多层 | 轻柔：卡片 `0 1px 2px rgba(0,0,0,.28), 0 8px 24px rgba(0,0,0,.22)`；海报 `0 0 0 1px rgba(255,255,255,.08), 0 1px 2px rgba(0,0,0,.32), 0 8px 18px rgba(0,0,0,.28)`；hover ring `rgba(46,155,255,.55)` | 暗底不显脏 |
| 影片详情背景 | `opacity .72`，blur 42 saturate .85 | `--backdrop-opacity: .4`，`blur(42px) saturate(.6)`，veil 渐变到 `--canvas` | 只留封面自身的暗色氛围，不做彩色光晕 |
| 影片返回按钮 film-back | `rgba(8,12,20,.6)` / 边 `rgba(255,255,255,.22)` | `rgba(28,28,28,.62)` / 边 `rgba(255,255,255,.18)`，hover `rgba(28,28,28,.82)`，blur 18 保留 clear glass | — |

### 2.2 保留与移除

- **保留**：浅色版全部规则；`_shared/layout.css` 布局/圆角/间距/断点；玻璃只用于功能壳层（侧栏、移动顶栏、底栏、影片返回按钮），内容面板一律实色；`prefers-reduced-motion`（layout.css）；`prefers-reduced-transparency` 与 `prefers-contrast: more` 的浅色规则；当前项无下划线/无底条不变量。
- **移除**：深色 `body::before` 的 3 个彩色径向层（改为单一中性竖向渐变）；主按钮蓝色渐变与内高光（改为 `#0071e3` 实色 + 白字）；所有 navy/蓝底色（surface/selected/chip/film chip/line/switch/field）。
- **深色偏好组合**（为 309 深色只覆盖 library 的补充）：
  - `dark + prefers-reduced-transparency: reduce`：侧栏/顶栏/底栏/返回按钮全部去掉 `backdrop-filter`，改为实色 `--surface #161616`（返回按钮 `#1c1c1c`），玻璃 token 回退 `#1c1c1c`。修复了通用 `reduced-transparency` 的 `backdrop-filter: none` 被后出现的深色 `.sidebar` 规则覆盖的级联问题。
  - `dark + prefers-contrast: more`：`label2 #d6d6d6`、`label3 #c4c4c4`、`line/hairline rgba(255,255,255,.32)`、`line-control #c7c7c7`、`selected #484848`、`field rgba(120,120,120,.38)`、`chip-line #c7c7c7`，海报描边改中性 `#c7c7c7`（覆盖浅色高对比块的蓝灰 `#33445f`）。
  - `dark + (max-width:700px)`：移动顶栏/底栏玻璃 `blur(26px) saturate(110%)`，导航按钮 `rgba(44,44,44,.74)`（覆盖浅色白色按钮）。
- **浅色未改动**：`git diff` 中 `style.css` 只改了文件头注释与 `@media (prefers-color-scheme: dark)` 及其后的组合块；浅色截图未被重拍或修改。

## 3. 深色截图（真实 Chromium，`file://`，reducedMotion: reduce）

生成命令：`node screenshot.cjs lumen --dark`（17 次捕获）与 `node screenshot.cjs --overview-only`。Chromium 159（Playwright 1.65.2，`ms-playwright/chromium-1255`），`deviceScaleFactor: 1`。

| 页面 | 1440×900 | 768×1024 | 390×844 |
| --- | --- | --- | --- |
| 影片库 | `lumen/shots/library-dark-1440.png` | `lumen/shots/library-dark-768.png` | `lumen/shots/library-dark-390.png` |
| 影片详情 | `lumen/shots/film-dark-1440.png` | `lumen/shots/film-dark-768.png` | `lumen/shots/film-dark-390.png` |
| 整理与刮削 | `lumen/shots/work-dark-1440.png` | `lumen/shots/work-dark-768.png` | `lumen/shots/work-dark-390.png` |
| 系统设置 | `lumen/shots/settings-dark-1440.png` | `lumen/shots/settings-dark-768.png` | `lumen/shots/settings-dark-390.png` |

偏好证据（关键图）：

| 偏好 | 截图 |
| --- | --- |
| 旧深色（309）对照 | `lumen/shots/library-dark-1440-before.png` |
| 深色 + 高对比 `prefers-contrast: more` | `lumen/shots/library-dark-contrast-1440.png`、`lumen/shots/film-dark-contrast-1440.png` |
| 深色 + 减少透明 `prefers-reduced-transparency: reduce` | `lumen/shots/library-dark-reduced-transparency-1440.png`、`lumen/shots/film-dark-reduced-transparency-1440.png`、`lumen/shots/film-dark-reduced-transparency-390.png` |
| 对照板（新增 311 旧→新与四页深色） | `overview.html`、`overview-1440.png`（1440×2850） |

浅色截图（`library/film/work/settings-{1440,768,390}.png`、`library-contrast-1440.png`）保持 309 原样未重拍，`clay/`、`brass/` 全部未改动。

## 4. 对比度与审计结果

### 4.1 对比度（`node contrast.cjs`，exit 0，写入 `contrast-audit.json`）

lumen 深色共 31 对：**26 对文字全部 ≥4.5:1，5 对 UI 边界全部 ≥3:1**。关键色对：

| 类别 | 色对 | 对比度 |
| --- | --- | --- |
| 文字 / 画布 | `#f5f5f5` on `#0a0a0a` | 18.16 |
| 文字 / 面板 | `#f5f5f5` on `#161616` | 16.60 |
| 文字 / 次级面板 | `#f5f5f5` on `#202020` | 14.94 |
| 次级文字 / 画布·面板·field | `#b0b0b0` on `#0a0a0a` / `#161616` / `#2e2e2e` | 9.13 / 8.34 / 6.26 |
| 辅助字（caption/placeholder） | `#9a9a9a` on `#161616` / `#2e2e2e` | 6.43 / 4.83 |
| 强调文字 / 面板·画布·field | `#2e9bff` on `#161616` / `#0a0a0a` / `#2e2e2e` | 6.25 / 6.83 / 4.69 |
| 主按钮白字 / 蓝底 | `#ffffff` on `#0071e3`（hover `#0067d4`） | 4.70（5.40） |
| 选中项白字 / 选中底 | `#ffffff` on `#383838` | 11.73 |
| 分段当前白字 / 滑块 | `#ffffff` on `#6b6b6b` | 5.33 |
| chip / notice / film chip | `#d1d1d1` on `#242424`；`#e8c76a` on `#241f16`；`#d7e8dc` on `#1c1c1c` | 10.17 / 9.99 / 13.36 |
| 状态 success / warn / danger（对 surface） | `#3ed17f` / `#e8c35a` / `#ff6b60` | 9.16 / 10.67 / 6.48 |
| 焦点环 / 面板·field | `#2e9bff` on `#161616` / `#2e2e2e` | 6.25 / 4.69 |
| UI：控件边界 / 面板·画布 | `#6e6e6e` on `#161616` / `#0a0a0a` | 3.55 / 3.88（≥3） |
| UI：分段滑块 / 轨道；当前图标 / 选中底 | `#6b6b6b` on `#202020`；`#2e9bff` on `#383838` | 3.06 / 4.05（≥3） |

说明：选中胶囊 `#383838` 与玻璃侧栏（取样 `rgb(22,22,22)`）之间的亮度差较低（约 1.4:1），这是 Apple 暗色侧栏的常规做法；当前项同时由白色 650 字重文字、蓝色图标（4.05:1 vs selected）与 `aria-current` 共同编码，不是唯一依赖底色。浅色 18 对、clay 29 对、brass 18 对结果与 309 完全一致。

### 4.2 渲染审计（`shots-audit-311-dark.json`）

17 次深色捕获，**0 flagged**：横向滚动 0（所有视口 `scrollWidth == 视口宽`）、破图 0、文字溢出/裁切 0、当前项下划线/伪元素条 0、可见交互控件 <30px 0、console error / pageerror / requestfailed 0。对照板 `overview-1440.png`：1440×2850，`scrollWidth 1440`，破图 0、裁切 0、错误 0（`shots-audit-311-overview.json`）。

偏好仿真证据（同一 JSON 的 `prefs` 字段）：

| 捕获 | media 匹配 | 计算后壳层 |
| --- | --- | --- |
| `library-dark-contrast-1440` | `dark: true`, `contrastMore: true` | 侧栏玻璃 `rgba(28,28,28,.72)` / `blur(30px) saturate(1.1)` |
| `library-dark-reduced-transparency-1440` | `dark: true`, `reducedTransparency: true` | 侧栏 `rgb(22,22,22)`、`backdrop: none`（移动顶栏/底栏同） |
| `film-dark-reduced-transparency-1440` | `dark: true`, `reducedTransparency: true` | 返回按钮 `rgb(28,28,28)`、`backdrop: none`；还原后为玻璃 `rgba(28,28,28,.62)` + `blur(18px) saturate(1.6)` |

（Playwright 没有 `prefers-reduced-transparency` 构造参数，`screenshot.cjs` 用 Chromium CDP `Emulation.setEmulatedMedia` 注入该媒体特性；`matchMedia` 返回 `true` 且计算样式变为实色无模糊，证明该分支真实生效。）

### 4.3 中性度实测（1440 影片库截图取样）

| 位置 | 旧深色（309） | 新深色（311） |
| --- | --- | --- |
| 画布 | `rgb(9,14,24)`，色相 220.0°，饱和度 62.5% | `rgb(10,10,10)`，色相 0°，饱和度 0% |
| 画布顶部 | `rgb(13,20,32)`，217.9°，59.4% | `rgb(16,16,16)`，0°，0% |
| 侧栏玻璃 | `rgb(10,18,31)`，217.1°，67.7% | `rgb(22,22,22)`，0°，0% |
| 选中胶囊 | `rgb(27,44,71)`，216.8°，62.0% | `rgb(56,56,56)`，0°，0% |
| 分段当前滑块 | `rgb(34,52,79)`，216.0°，57.0% | `rgb(107,107,107)`，0°，0% |
| 搜索框 field | `rgb(71,75,85)`，222.9° | `rgb(59,59,59)`，0°，0% |
| 主按钮（上→下） | `rgb(126,188,255)` → `rgb(116,181,255)`（渐变） | `rgb(0,113,227)` 单色 `#0071e3`（无渐变） |

## 5. 实际查看并修正（不是只看 DOM）

所有 17 张深色截图与 `overview-1440.png` 都用真实 Chromium 渲染后逐张查看（1440/768/390 四页 + 深色对比/减少透明），并做了像素取样验证。过程中修正：

1. **残余冷蓝**：第一轮新配色里 `--surface-2`、field/raised 仍沿用 Apple 带蓝的 fill `rgba(118,118,128,…)`，取样 field 为 `rgb(57,57,63)`（B+6）、侧栏 `rgb(22,22,25)`（B+3）；全部改回纯中性灰（`#161616/#202020`、`rgba(120,120,120,…)`、`#f5f5f5/#b0b0b0/#9a9a9a`、`#6e6e6e`），重拍后画布/侧栏/选中/滑块/field 的 R=G=B，饱和度 0%。
2. **分段滑块过亮**：第一版当前 tab/指标滑块用 `#6e6e73`，在暗底上是一块偏亮的灰方块，观感突兀；调为 `#6b6b6b`（白字 5.33:1、对轨道 3.06:1），更接近 iOS 暗色 segmented，也更克制。
3. **field 上的蓝字对比度贴线**：`#2997ff` 在 field `#2e2e2e` 上为 4.50:1（过于临界），提到 `#2e9bff`（4.69:1 / 对 surface 6.25:1），焦点环同步用同一蓝。
4. **减少透明在深色下失效的级联 bug**：深色块 `.sidebar { backdrop-filter: blur(30px) saturate(110%) }` 写在通用 `prefers-reduced-transparency` 之后，把它的 `backdrop-filter: none` 覆盖掉（首轮截图几乎无差别，查计算样式才发现）；新增 `dark + reduced-transparency` 组合块显式重置 `backdrop-filter: none` 并改用实色，`shots-audit-311-dark.json` 记录到 `backdrop: none`、`bg: rgb(22,22,22)`。
5. **主按钮去塑料**：去掉渐变与内高光，改 `#0071e3` 实色 + 白字（4.70:1），hover 略深 `#0067d4`（5.40:1），保留轻柔投影。
6. **影片详情**：背景不再用浅色 `opacity .72` 的彩色模糊，降到 `.4` 并把 `saturate` 降到 `.6`、veil 渐到纯黑画布；返回按钮改中性 `rgba(28,28,28,.62)` clear glass；chip 改中性深灰胶囊 + 绿点；预览空态改实色面板 + 中性虚线边。
7. **浅色确实没被带动**：`git status` 里 18 张浅色截图、`clay/`、`brass/` 均无改动；`node build.cjs` 生成的 HTML 与 309 一致（已 `git checkout` 恢复仅 EOL 差异的三方页面）。

## 6. 未做 / 未验证 / 限制

- 未在真机（iOS/Android）、Safari/Firefox、低端 GPU/旧 WebView 上验证 `backdrop-filter` 的深色观感与 `saturate(110%)` 性能；Chromium 159（Playwright）为唯一实拍浏览器。
- `prefers-reduced-transparency` 只能用 Chromium CDP 仿真（`matchMedia` 与计算样式已证实生效），但未在真实操作系统偏好下切换验证；`prefers-contrast: more` 同样为 Playwright 仿真。
- 未做读屏（NVDA/VoiceOver）、键盘 Tab 顺序、axe 自动化可访问性扫描；对比度按 WCAG 2.x 相对亮度在 `contrast.cjs` 计算（非实时工具）。未覆盖 320px 宽度、系统字号放大、125%/150% DPI、高对比下的 390 详情页。
- 深色只做了静态原型；仍未应用到生产 React 前端（按要求不动生产），真实海报墙的封面混色、film 背景模糊在真实封面上的观感未校准。
- 未在 app 内提供明暗开关（跟随系统 `prefers-color-scheme`，符合 Apple HIG）；旧深色只在 `library-dark-1440-before.png` 留档，旧深色未逐页截图。

## 7. 复验命令与结果

在 `docs/reports/309-ui-visual-styles/` 下（本机 Playwright 模块通过 `PLAYWRIGHT_MODULE` 指向 `perf-benchmark/frontend/node_modules/playwright`）：

| 命令 | 结果 |
| --- | --- |
| `node build.cjs` | 重新生成 3 × 4 HTML + `overview.html`（三方页面内容与 309 一致，已恢复 EOL 差异，仅 `build.cjs`/`overview.html` 进 commit） |
| `node contrast.cjs` | exit 0；lumen 深色 31 对全部通过（26 对文字 ≥4.5:1，5 对 UI ≥3:1），写入 `contrast-audit.json` |
| `node screenshot.cjs lumen --dark` | 17 次深色捕获，**0 flagged**（横滚 0 / 破图 0 / 文字溢出 0 / 当前项装饰 0 / 小控件 0 / console 错误 0），写入 `shots-audit-311-dark.json` |
| `node screenshot.cjs --overview-only` | `overview-1440.png` 1440×2850，`scrollWidth 1440`，0 flagged，写入 `shots-audit-311-overview.json` |
| `git status --short` | 仅 `docs/reports/311-lumen-dark-fix.md`、`docs/reports/309-ui-visual-styles/` 下 Lumen 深色样式/截图、脚本与对照板；`frontend/`、`javsp_web/`、`go/` 无改动 |
| 仓库根 `git diff --check` | 通过 |
| `git log` | 本地提交，未 push、未部署（commit SHA 见最终交付消息） |
