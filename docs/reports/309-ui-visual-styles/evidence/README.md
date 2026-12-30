# 309 · ui-ux-pro-max-skill 原始查询输出

- 来源：`https://github.com/nextlevelbuilder/ui-ux-pro-max-skill`，浅克隆到仓库外
  `C:/Users/CRUZ/tmp/307/ui-ux-pro-max-skill`（307 已克隆，本次直接复用，未提交进 JavSP）。
- 本次核对 commit：**`c5bf3c9af7498dd38ffc0cf74b3c244208d42ea6`**（2026-12-28，
  `docs(stack): correct stale tech stack count in STACK.md (#882)`），`skill.json` 版本 **2.15.0**。
- 运行目录：`C:/Users/CRUZ/tmp/307/ui-ux-pro-max-skill/.claude/skills/ui-ux-pro-max`
- 运行方式：`python scripts/search.py ...`（Python 3 标准库，无网络、无安装）；每条命令的输出
  原样重定向到本目录下的对应 `q*.txt` / `ds-*.txt`。

| 文件 | 查询（`python scripts/search.py ...`） | 用来决定什么 |
| --- | --- | --- |
| `q01-style-glass.txt` | `--domain style -n 10 "apple liquid glass frosted translucent light layered"` | 命中唯一结果 **liquid-glass**（Apple Liquid Glass：仅作导航/控件功能层、自适应半透明、必须 reduced-transparency/reduced-motion 回退、a11y risk conditional）→ 方向 A 材质定位 |
| `q02-style-apple-native.txt` | `--domain style -n 5 "apple native experience system typography grouped surfaces"` | 命中 **apple-native-experience**：语义色、system 字体、8pt 间距、150–300ms、44px targets、reduced-motion/reduced-transparency → 方向 A 的组件规则 |
| `q03-style-warm-clay.txt` | `--domain style -n 8 "nature distilled warm organic tactile clay"` | 命中 **nature-distilled**：Terracotta `#C67B5C` / Sand Beige `#D4C4A8` / Olive `#6B7B3C` / Soft Cream `#F5F0E1`、自然软阴影、humanist sans → 方向 B 配色与材质起点 |
| `q04-style-soft-ui.txt` | `--domain style -n 5 "soft ui evolution subtle depth accessibility light"` | 命中 **soft-ui-evolution**：多层柔影（比 neumorphism 清晰）、200–300ms、2–3px focus outline、4.5:1 → 方向 B 的软阴影/交互尺度 |
| `q05-style-academia.txt`、`q05b-style-academia.txt` | `--domain style -n 5 "academia scholarly mahogany brass serif dark"` / `"academia mahogany"` / `"scholarly reading app dark leather brass serif"` | 前两次 **0 结果**（按 Query Contract 如实记录）；第三次只返回 e-ink-paper / dark-mode-oled / swiss / cyberpunk，无效 → 继续收窄 |
| `q05c-style-academia.txt` | `--domain style -n 8 "academia scholarly mobile"` | 命中 **academia-scholarly-mobile**（父级 editorial-grid-magazine）：Mahogany `#1C1714` / Oak `#251E19` / Parchment `#E8DFD4` / Brass `#C9A962` / Crimson `#8B2635`、radius 4、衬线标题 + Cinzel 小标 → 方向 C 主证据 |
| `q06-color-media.txt` | `--domain color -n 8 "media library photo gallery video organizer"` | 媒体类产品色板参考（含深色/浅色与标准媒体库组合），确认“媒体库≠单一深色” |
| `q07-color-glass.txt` | `--domain color -n 5 "glass translucent frosted blue violet light UI"` | Spatial/玻璃配色与 system blue 参考，方向 A 的蓝紫强调起点（改用 Apple `--accent-fill #0071ec` 派生的 `#0066d6` 以满足白字 4.5:1） |
| `q08-color-warm.txt` | `--domain color -n 5 "warm cream sand olive terracotta organic natural"` | Recipe/Notes 类暖米色 + 绿/陶土色板（`#FFFBEB` 背景、`#9A3412`/`#D97706` + 绿），方向 B 采用“暖燕麦 + 苔绿”而不是陶土主色（避开与 306 珊瑚撞家族） |
| `q09-color-academia.txt` | `--domain color -n 5 "mahogany brass parchment dark luxury academic"` | Auction / E-commerce Luxury 深色 + 琥珀/金强调参考；方向 C 的 `<dark> + 单一金属强调` 结构 |
| `q10-type-apple.txt` | `--domain typography -n 8 "apple system font clean modern UI sans display"` | Spatial Clear / Modern Dark Cinema / Flat Design 等系统字体系；方向 A 采用单一家族 + 紧字距 display |
| `q11-type-warm.txt` | `--domain typography -n 5 "warm humanist rounded editorial soft"` | Soft Rounded / Claymorphism（Nunito、Varela Round）等圆润 humanist 组合；方向 B 取“humanist/温润”的主张，但**不加载**远程字体，改用本机 Candara + 系统中文栈 |
| `q12-type-academia.txt` | `--domain typography -n 5 "serif display scholarly academic book film"` | Academic/Research、**Academia Mobile (Cormorant + Crimson + Cinzel)**、Editorial Classic；方向 C 取“衬线标题 + 无衬线正文 + 等宽小标”三声部结构，字体换成本机 Palatino/宋体 + Segoe UI + Cascadia Mono |
| `q13-icons.txt` | `--domain icons -n 8 "image gallery film camera home library"` | Phosphor Outline 图标语义/aria 用法；三方向统一沿用 306 的 24px 网格线性图标（`stroke` token 分 1.6 / 1.75 / 1.9 三档），不引入图标库 |
| `q14-motion.txt` | `--domain gsap -n 5 "hover press smooth transitions"` | Subtle hover（150–200ms power1.out，位移 <2px）与 Standard hover（200–300ms，-4px + scale 1.02）；配套 `prefers-reduced-motion` 立即终态、不动画布局属性 → A 320ms spring-like、B 240–260ms lift+press、C 280ms 慢收 |
| `q15-ux-a11y.txt` | `--domain ux -n 8 "focus visible reduced motion contrast touch target"` | Touch target（iOS 44pt、web 24px+WCAG）、Reduced Motion、Focus Appearance（≥2px 周长、3:1 状态对比）→ 三方向 ≥3px focus ring + offset、触控 ≥44px、动画可关 |
| `q16-product.txt` | `--domain product -n 6 "media library photo video gallery organizer"` | News/Media Platform、Short Video Editor 等推荐风格组合；确认媒体库可走浅色极简与深色 OLED 两条路，三方向都不照搬“落地页 pattern” |
| `q17-stack-react.txt` | `--stack react -n 5 "theme context dark mode"`（首次 `"theme tokens css variables color scheme light dark"` 为 0 结果，按 Query Contract 改写重试） | 主题放 Context（不放频繁变化数据）、一个 ThemeContext、useMemo；用于落地建议（不改现有路由/权限，仅加主题 CSS/Context） |
| `q18-color-natural.txt` | `--domain color -n 6 "wellness organic nature skincare calm"` | Plant Care / Beauty 暖绿+奶油组合，方向 B 的“苔绿主强调 + 琥珀警示”依据 |
| `q18-stack-html.txt` | `--stack html-tailwind -n 5 "responsive image grid aspect ratio"`（首次 `"backdrop blur frosted glass fallback"` 0 结果，改写重试） | aspect-ratio 预留封面空间、显式尺寸防 CLS、统一父级 gap → 原型全部 `aspect-ratio: 7/10` + `width/height` 属性 |
| `ds-lumen.txt` | `"light translucent apple liquid glass photo library" --design-system -p "JavSP Lumen" --density 5 --motion 6 --variance 6` | 生成器返回落地页 pattern（Hero + Testimonials）+ Dark Mode (OLED) + 靛紫配色，与“浅色玻璃媒体库”不符 → **不采用该组合**；按 Query Contract 回到显式 domain 结果（Q01/Q02/Q07/Q10）自建 |
| `ds-terra.txt` | `"warm natural clay photo library organizer light" --design-system -p "JavSP Terra" --density 5 --motion 4 --variance 5` | 返回 Minimalism & Swiss + 亮绿/粉落地页组合 → 不采用组合，仅保留“低动效/无复杂阴影”的通用约束 |
| `ds-brass.txt` | `"dark academia brass film archive library" --design-system -p "JavSP Brass" --density 6 --motion 3 --variance 4` | 返回 Swiss + 蓝色落地页组合，未识别 academia → 不采用；方向 C 完全以 Q05c/Q09/Q12 为依据 |

结论：`--design-system` 聚合器（本版本）总是先套落地页 Pattern，对“自托管媒体库的皮肤”不是可靠主证据；本次以显式 `--domain` 的 style/color/typography/icons/ux/motion 结果为主证据，并在报告中标注每一处 JavSP 调整（不照抄）。
