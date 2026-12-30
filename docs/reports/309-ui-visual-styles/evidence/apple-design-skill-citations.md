# apple-design-skill · 本次读取与引用记录

- 来源：`https://github.com/dickwu/apple-design-skill`，浅克隆到仓库外
  `C:/Users/CRUZ/tmp/309/apple-design-skill`，commit **`1a49b2289d23e34be196334786c8d176827586a5`**
  （2026-12-23，`Merge pull request #39 from dickwu/fix/web-build-last-clean-text`）。
- 未把该仓库的代码、图片、字体或文本整段复制进 JavSP；只读取并按文件/标题引用原则。
- 实际读取的文件（`references/…` 相对于 skill 目录）：
  - `SKILL.md`（工作模式、Apple 设计八原则、复核流程）
  - `references/tokens.md`（源码等级 Apple text / Computed / Skill suggestion；iOS 字号阶梯；对比度底线；44×44 pt / 28×28 pt；系统色 hex；Web tokens；间距 4–32、圆角 10/14/22、动效 0.3–0.4s + `cubic-bezier(.32,.72,0,1)`）
  - `references/web-build.md`（两层模型；组件尺寸；红色/减弱动效/减弱透明/提高对比度处理；"What does not look like Apple"；验证步骤）
  - `references/hig/liquid-glass.md`（两层：内容层 / 功能层；Liquid Glass 仅用于浮动控件与导航；clear 变体用于照片/视频之上，必要时加 35% 暗化层；色彩节制；reduced transparency / increase contrast 状态）
  - `references/hig/materials.md`（`Liquid Glass` 与 `Standard materials` 的定义；"Don't use Liquid Glass in the content layer."；regular / clear 变体与 35% dimming；vibrancy）
  - `references/hig/color.md`（`Liquid Glass color`：玻璃本身无色、取自背后内容；强调色只用于主操作/状态；`Increase Contrast` 与深浅色变体）
  - `references/hig/typography.md`（`Using system fonts`：不内嵌系统字体，Web 用系统字体栈；默认 17 pt / macOS 13 pt 与最小 11/10 pt；避免 Ultralight/Thin/Light 小字；权重/字号/颜色层级）
  - `references/hig/accessibility.md`（`Vision`：4.5:1、颜色不是唯一信号、Increase Contrast 时提供更高对比方案；`Mobility`：iOS 44×44 pt / 最低 28×28 pt；`Reduce Motion` 时减少自动与重复动画、收紧弹簧、以淡入替代位移）
  - `references/hig/motion.md`（有目的地加动效、频繁交互不加动效、可取消；Liquid Glass 动效响应触摸强度）
  - `references/hig/dark-mode.md`（不提供 app 内独立外观开关；只在少数沉浸媒体场景可永久深色；深浅与 Increase Contrast + Reduce Transparency 组合检查）
  - `references/hig/buttons.md`（44×44 pt 命中区；自定义按钮必须有按压态；一处视图最多 1–2 个 prominent 按钮）
- 实际对照的数值（`tokens.md`）：`--accent #007aff / #0a84ff`、`--accent-fill #0071ec / #0974df`（白字 ≥4.5:1）、`--label-2 rgba(60,60,67,.73)`、`--placeholder …76%`、`--separator rgba(60,60,67,.29)`、`--bg #ffffff / #000000`、`--bg-2 #f2f2f7 / #1c1c1e`、`--fill-2 rgba(120,120,128,.12)`、`--segment-track rgba(118,118,128,.12)`、`--glass-bg rgba(255,255,255,.55)`、`--glass-border rgba(255,255,255,.6)`、圆角建议 10/14/22、动效 0.3–0.4s `cubic-bezier(.32,.72,0,1)`、系统字体栈 `-apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI", Roboto, …`。
- 应用方式：
  - **A 流光玻璃**：直接遵循“玻璃只做功能层、内容层实色”的两层模型；sidebar / 移动顶栏 / 底栏用 regular 玻璃（模糊 + 提高亮度），影片详情返回按钮用 clear 玻璃 + 55% 暗化层（亮度最高的内容也不破 4.5:1）；系统字体栈 + 34px Large Title / 22px Title 2 / 15px body / 12px caption；圆角 22（卡片）/14（控件）/16（封面）/999（胶囊）；动效 `.32,.72,0,1` 320ms；hover 位移 ≤3px（`motion.md`：反馈短促精确）；`prefers-reduced-transparency` 变实色、`prefers-reduced-motion` 全关、`prefers-contrast: more` 提对比、`prefers-color-scheme: dark` 提供深色玻璃；焦点环 3px + 2px offset；触控 ≤820px 时 44px。
  - **B 和光陶土**：取 HIG 的“系统字体不内嵌、避免细字重、层级靠字重/字号/颜色”规则；44px 触控、按压态（下压 1px + 内阴影，对应 `buttons.md` “Always include a press state”）、1–2 个主按钮；半透明只用于无意义装饰之外的静态背景；无 blur（`web-build.md` 的 “Heavy shadows…not Apple” 被有意放宽为“暖色多层软阴影”，并在报告中标注为 JavSP 品牌取舍）；无独立外观开关，跟随系统。
  - **C 玄木铜金**：引用 `dark-mode.md` “In rare cases, consider using only a dark appearance…immersive media viewing” 作为单深色外观的理由；`typography.md` 的字重层级（不用细字重）、小标大写 + 字距；`motion.md` 的克制、可取消；`accessibility.md › Vision` 的“颜色不是唯一信号”（chip 用文字 + 边框，边框/文本双编码）；颜色全部按 `tokens.md` 方法重算对比度（4.5:1 文本、3:1 控件边界）；不加载任何远程字体（`typography.md › Using system fonts`）。
  - 全三方向均未使用 Apple 商标、SF 字体文件或 SF Symbols（`web-build.md › Limits`）；图标沿用 306 已有的 Lucide 风格线性 SVG 符号。
- 对比度计算：按 `web-build.md › Verify` 的 WCAG 相对亮度步骤在本仓库 `contrast.cjs` 独立实现并重新计算（未直接运行该 skill 的 `scripts/contrast.mjs`，因为输入 token 文件不同）。
