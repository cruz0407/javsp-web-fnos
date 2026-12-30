# 307 · 先看结构，再选皮肤：三个明显不同的 JavSP 设计方向

## 基线、边界与交付物

- 仓库 `cruz0407/javsp-web-fnos`，独立 worktree `ui-directions`（分支 `cruz0407/ui-directions`）；本地 `HEAD = origin/main = ee8142e25e72cf76504628a717a91ea1899e21b2`，含 305 Apple 看片台与 306 去下划线。`git fetch origin main` 因本机 schannel TLS 握手失败未完成（`SSL/TLS connection failed`），因此基线以本地已有的 `origin/main` 引用核对；未推送、未部署、未碰生产 NAS/容器/数据/凭据。
- 本任务没有改动任何生产前端源码、后端、路由、权限或数据。新增内容全部在 `docs/reports/307-ui-design-directions.md` 与 `docs/reports/307-ui-directions/` 下；第三方仓库（ui-ux-pro-max-skill、immich 文档）只克隆在仓库外 `C:/Users/CRUZ/tmp/307/`，未提交进 JavSP。
- 所有原型均使用 JavSP 自己的 logo（复制自仓库 `javsp_web/web/assets/javsp-logo.png`）、现有导航与功能结构、中性夹具（`DEMO-001`…、`Demo`、海岸/远山/晨雾…）和本地合成的抽象封面（`_fixtures/cover-01.png`…`cover-12.png`，PIL 生成），没有真实番号、标题、封面、路径、凭据或生产日志；原型是本地 `file://` 打开的静态 HTML/CSS，不连接服务、不访问外部数据。
- 交付物：
  - 报告：`docs/reports/307-ui-design-directions.md`（本文件）
  - 原型目录：`docs/reports/307-ui-directions/{cinema,console,catalog}/`（每个方向 4 个页面 + `style.css` + `shots/` 截图）
  - 方向总览：`docs/reports/307-ui-directions/overview.html`（截图 `overview-1440.png`）
  - 截图审计：`docs/reports/307-ui-directions/shots-audit.json`
  - 截图脚本：`docs/reports/307-ui-directions/screenshot.cjs`
  - skill 原始输出：`docs/reports/307-ui-directions/evidence/*.txt`

---

## 一、实际运行 ui-ux-pro-max-skill

### 1. 克隆与读取

- 来源：`https://github.com/nextlevelbuilder/ui-ux-pro-max-skill`，浅克隆到 `C:/Users/CRUZ/tmp/307/ui-ux-pro-max-skill`，commit **`c5bf3c9af7498dd38ffc0cf74b3c244208d42ea6`**（2026-12-28，`docs(stack): correct stale tech stack count in STACK.md (#882)`）。
- 版本：仓库 `skill.json` 标 **v2.15.0**；仓库内 `cli/package.json` 为 2.5.0。本次没有全局安装 CLI（按任务“不修改系统全局依赖”），直接从仓库 `.claude/skills/` 运行 Python 脚本（标准库，无网络请求）。
- 实际读取：
  - `README.zh.md`（v2.0 设计系统生成器说明、BM25 多域搜索、设计系统输出的结构、pre-delivery checklist）
  - `.claude/skills/ui-ux-pro-max/SKILL.md`（工作流、Query Contract、`--design-system`、`--variance/--motion/--density`、领域与 stack 查询、0 结果处理）
  - `.claude/skills/design-system/SKILL.md`（三层 token：primitive → semantic → component、组件状态表）
  - `.claude/skills/design/SKILL.md`、`.claude/skills/ui-styling/SKILL.md`（读取技能路由与 shadcn/ui + Tailwind 说明；未使用其生成器）
  - `.claude/skills/ui-ux-pro-max/references/pro-rules.md`（图标/触控/对比/间距与 Pre-Delivery Checklist；注意文件自己声明主要面向 native/mobile，Web 部分回到 SKILL.md）
  - 未完整通读：`references/quick-reference.md`、`brand/SKILL.md`、`banner-design/`、`slides/`（与本任务无关）。

### 2. 实际执行的命令与生成结果

工作目录：`C:/Users/CRUZ/tmp/307/ui-ux-pro-max-skill/.claude/skills/ui-ux-pro-max`。原始输出全部保存在 `docs/reports/307-ui-directions/evidence/`。

| 编号 | 命令（`python scripts/search.py ...`） | 实际结果（摘录自原始输出） | 如何采用 |
|---|---|---|---|
| Q1 | `"self-hosted media library organizer dark immersive web app" --design-system -p "JavSP" --density 6 --motion 4 --variance 5` | Pattern: **Feature-Rich Showcase**（Hero / Feature grid / Social proof / CTA）；Style: **Vibrant & Block-based**（Bold, energetic, playful, block layout；Best for startups/creative agencies/gaming/entertainment）；Primary `#E11D48`，Secondary `#FB7185`，Accent `#2563EB`，Background `#FFF1F2`，Foreground `#881337`（“Vibrant rose + engagement blue”）；Typography **Inter / Playfair Display**；Motion Stagger List；Avoid 重拟物 + 忽略无障碍 | **不采用其落地页 Pattern 与浅色玫瑰/蓝配色**：JavSP 是自托管工具，不是营销落地页；Vibrant & Block-based 也不符合需要长时间看图/排错的界面。仅保留“避免重拟物、保留 reduced-motion、SVG 图标”等通用规则。 |
| Q2 | `"operations task queue media management dashboard app shell dense" --design-system -p "JavSP Console" --density 9 --motion 2 --variance 4` | Pattern: **App Shell (Sidebar + Filterable Data Table + Detail Panel)**（优化 scan speed / keyboard navigation / data density；无营销 Hero）；Style: **Dark Mode (OLED)**（#000/#121212、低亮、高对比、成本低、无障碍风险 low）；Colors: Primary `#0F172A`、Secondary `#1E293B`、Accent `#16A34A`、Background `#020617`、Card `#0E1223`、Muted `#1A1E2F`、Muted Foreground `#94A3B8`、Border `#334155`，备注“Dark terminal + running green + failed red + queued amber”；Typography **Fira Code / Fira Sans**；Motion Scroll Reveal (Subtle)；Avoid “Slow dashboards + decorative charts + hidden error states” | **作为方向 B（指挥台）的主证据**：App Shell + 密集列表 + Detail Panel + 低动效 + 终端色语义。落地时把 Sidebar 改为更窄的图标轨、把绿色调为 `#4be3a1`（对比与辨识度）、警告保留琥珀 `#f0b45a`、字体改为系统可用的 Segoe UI Variable + Cascadia Mono/Consolas（不自托管 Fira 字体）。 |
| Q3 | `"editorial catalog archive collection library minimal swiss" --design-system -p "JavSP Catalog" --density 4 --motion 2 --variance 3` | Pattern: **Product Demo + Features**（落地页，已识别为不适用）；Style: **Minimalism & Swiss Style**（clean/spacious/functional/geometric/grid-based；Best for enterprise apps, dashboards, documentation, professional tools；成本 low、无障碍风险 low）；Colors: Primary `#D97706`、Secondary `#F59E0B`、Accent `#2563EB`、Background `#FFFBEB`、Foreground `#0F172A`、Card `#FFFFFF`、Muted `#FCF6F0`、Border `#FAEEE1`（“Warm amber + link blue”）；Typography Inter / Inter；Motion subtle；Avoid “Excessive decoration + complex shadows + 3D” | **作为方向 C（纸本目录）的主证据**：Swiss/编辑目录、暖底、低动效、克制阴影。落地时改为更暖的纸面（`#f5f0e6` / `#fffdf8`）、用铁锈红 `#b04423` 代替蓝/琥珀组合（延续 JavSP 暖色身份并保证 5.0:1），标题用系统衬线 Palatino Linotype/Georgia（不加载 Playfair/Libre Bodoni webfont）。 |
| Q4 | `"photo video library gallery immersive dark cinematic media manager" --design-system -p "JavSP Cinema" --density 5 --motion 5 --variance 5` | 仍返回落地页 Pattern **Feature-Rich Showcase** + **Vibrant & Block-based** + Inter/Playfair + 同样的玫瑰/蓝；与“媒体为先”不符 | **不采用该次 `--design-system` 的组合输出**（按其 SKILL 的 Query Contract，对跑偏结果改用显式 domain 查询补充，而不是照抄）。 |
| Q5 | `"dark cinematic immersive media gallery" --domain style -n 5` | 命中 5 条：Result 1 **Parallax Storytelling**（High complexity、a11y risk high）；Result 3 **Dark Mode (OLED)**（Deep Black #000000 / Dark Grey #121212 / Midnight Blue #0A0E27；低亮、eye-friendly、cost low、a11y risk low）；Result 2 Spatial UI (VisionOS)、Result 4 Cyberpunk、Result 5 3D & Hyperrealism（后三者均成本/风险偏高） | 方向 A 采用 **Dark Mode (OLED)** 的深黑/低亮/节省成本原则；**拒绝** Parallax / Spatial / Cyberpunk / 3D（对媒体库浏览没有信息收益，成本与可访问性风险高）。 |
| Q6 | `"media library photo video streaming dark" --domain color -n 5` | Result 1 **Video Streaming/OTT**：“Primary #0F0F23 / Secondary #1E1B4B / Accent #E11D48 / Background #000000 / Foreground #F8FAFC / Card #0C0C0D / Muted #181818 / Muted Foreground #94A3B8 / Border #312E81 / Notes: Cinema dark + play red” | 方向 A 采用“cinema dark + 单一暖色强调”的结构；强调色从 play red `#E11D48` 调为 JavSP 珊瑚 `#ff8a73`（延续品牌、暗底对比 8.82:1），背景用 `#050608` 而非纯黑以承托海报阴影。 |
| Q7 | `"cinematic dark editorial gallery modern" --domain typography -n 5` | Result 1 **Modern Dark Cinema (Inter System)**：single-family；Inter 700（-1.5 tracking）display、Inter 600（-0.5）H1/H2、Inter 400 body 16pt、Inter 500 uppercase +1.2 tracking 作 labels/mono；Best for streaming platforms / productivity apps。Result 3 **News Editorial**（Newsreader + Roboto） | 方向 A 采用“单字体家族 + 紧凑 display tracking + 大写宽字距 labels”的层级方法；实际字体栈改为系统优先（Segoe UI Variable Display / SF Pro Display / Inter fallback），不添加 Google Fonts 依赖（自托管离线可用性）。 |
| Q8 | `"editorial catalog archive typography" --domain typography -n 5` | Result 1 **Bold Typography Mobile (Inter Poster)**（Inter 600–800 + Playfair Display Italic + JetBrains Mono，12/16/22/32/40/56/72 尺度）；Result 2 **News Editorial**；Result 3 **Magazine Style**（Libre Bodoni + Public Sans） | 方向 C 采用“排版即英雄”的尺度层级（本原型 66px 页名、72px 详情名、mono 大写标签、大留白）与衬线/无衬线/等宽三声部；字体改为 Palatino Linotype/Georgia + Segoe UI + Cascadia Mono/Consolas，避免远程 webfont。 |
| Q9 | `"media library photo gallery organizer" --domain product -n 5` | Result 2 **News/Media Platform**：Primary Style Minimalism & Swiss Style + Flat Design，Secondary Dark Mode (OLED)，Dashboard Style Media Analytics Dashboard；Result 3 **Museum/Gallery**：Minimalism & Swiss Style + Motion-Driven，Secondary Swiss Modernism 2.0 / 3D，色板 “Art-appropriate neutrals + Exhibition accents” | 证明“媒体库 + 深色/瑞士排版”在 skill 数据里都有产品类型依据；但不直接套用其 Landing Page Pattern；强调 JavSP 的整理/任务/设置是独立于相册 IA 的一等公民。 |
| Q10 | `"photo grid lightbox detail view keyboard" --domain ux -n 5` | Keyboard Navigation（High：tab order 与视觉顺序一致，全部操作可无指针完成）；Skip Links（Medium：提供跳过导航）；Focus States（High：键盘与模态内控件都需可见 focus ring）；Mobile Keyboards（inputmode）；Maps Keyboard（不适用） | 三个方向原型都有 `:focus-visible` 2–3px 高对比焦点环；placeholder/aria-label 齐全；保留 skip link 的结构位（静态原型未放可见 skip 链接，落地时必加）。 |
| Q11 | `"app shell navigation responsive dense data table" --stack react -n 5` | Context 用于 app-wide state（不放频繁变化数据）；**semantic HTML**（`button` 做点击、`nav` 做导航，别用 `div onClick`）；Error Boundaries 包裹区域（High）；`use()` 只传稳定 promise/context；`useState` 惰性初始化 | 用于落地建议（见第五节）：阶段化改造时保持语义标签、错误边界、导航/路由行为不变；原型也全部用 `button`/`nav`/`a`/`table`/`dl`，不用 `div` 假按钮。 |
| Q12 | `"media grid responsive layout image lazy" --stack html-tailwind -n 5` | Responsive image layout（`w-full md:w-1/2`，不要固定桌面宽度）；Grid gaps（gap-4/6/8 统一父级 gap，不给单个项加 margin）；Reserve image space（`aspect-video` 或明确尺寸，防 CLS）；Responsive padding（`px-4 md:px-6 lg:px-8`）；Container queries | 原型全部用 `aspect-ratio: 7/10` 预留封面空间、父级 grid gap、随视口变化的 padding（`clamp()`）；在落地时以 CSS Grid + `aspect-ratio` + 容器宽度断点实现。 |

补充：`"photo library media asset browse" --domain style` 返回 0 结果（`Found: 0 results`）；按 SKILL 的 0 结果规则没有编造，改用更窄的 `"dark cinematic immersive media gallery"` 重试并命中上述 Q5。

### 3. 如何结合 JavSP 用途筛选/调整（不是照抄）

| 维度 | skill 建议 | JavSP 的调整 | 理由 |
|---|---|---|---|
| 结构（Pattern） | Feature-Rich Showcase / Product Demo / App Shell | A 用“顶栏 + 时间线网格 + 沉浸详情”（原创，借鉴 Immich 结构）；B 采用 App Shell 三栏；C 用“报头 + 目录 + 图版/台账”（编辑目录，不套落地页） | JavSP 的核心是看片库 + 整理任务 + 系统设置，不是转化漏斗；三个方向在 shell 与内容组织上刻意完全不同 |
| 密度 | 5/9/4 三档（`--density`） | A 标准偏松（正文 14–15px，6 列海报）；B 高密度（12–13px UI、54px 表行、8px 网格节奏、mono 数据）；C 宽松编辑节奏（正文 14px、大标题、4 列图版、宽留白） | 看片需要图像呼吸感；排错需要一屏多行；目录需要“翻阅感” |
| 动效 | Stagger List / Scroll Reveal / 200–300ms / minimal glow | A 200–320ms ease-out 海报轻放大 + hover 浮层；B 120–180ms 简单状态过渡，无入场动画；C 160–220ms 颜色/下划线/轻缩放；全部支持 `prefers-reduced-motion` | B 是长时间值守的工作台，入场动画是干扰；A/C 只保留有意义的 hover 反馈 |
| 调色 | 玫瑰/蓝、终端绿、暖琥珀/蓝 | A：近黑 + 象牙白 + JavSP 珊瑚（+ 成功绿）；B：OLED 黑 + 薄荷绿 `#4be3a1` + 琥珀警示；C：暖纸 + 墨黑 + 铁锈红 `#b04423`（+ 墨绿成功） | 三个方向色调与明暗都有明显差异；A 延续品牌，B 的绿来自生成器的“running green”，C 从暖琥珀调整为铁锈红以避开“蓝链接”并满足对比 |
| 字体 | Inter、Playfair、Fira Code/Fira Sans、Libre Bodoni | A 系统无衬线（Segoe UI Variable / SF Pro / Inter 回退）；B 系统无衬线 + Cascadia Mono/Consolas；C Palatino Linotype/Georgia 衬线 + Segoe UI + Cascadia Mono | 自托管/离线环境不依赖 Google Fonts；在 Windows Chromium 截图里实际渲染为上述系统字体 |
| 圆角/材质 | 未限定 | A：12–16px 圆角、模糊封面背景、仅固定顶栏薄透；B：4–6px 硬朗圆角、1px 细线、点阵底、几乎无阴影；C：0–2px 近直角、1px 正文线、无阴影 | 三种完全不同的“手感” |
| 数据与状态 | 强调可取消/可恢复/语义状态（UX 规则） | 统一“全部/已取消/执行中/排队中/失败/已完成”六态；状态用点 + 文字，不只依赖颜色 | 遵循 skill 的“不要只靠颜色传意” |

---

## 二、Immich 媒体库结构：只读研究、借鉴与舍弃

- 只读研究对象：`https://github.com/immich-app/immich`，稀疏浅克隆到仓库外 `C:/Users/CRUZ/tmp/307/immich`，commit **`9fb8ce76f51f86d7d84e876dc7628e8fc3f00278`**（2026-12-26，`chore: strip tests from venv (#34550)`），仅 sparse checkout `docs`。没有把 Immich 源码、图片或资产复制进 JavSP，也没有访问任何真实 Immich 服务。
- 结构依据：docs 中 `features/searching.md`（搜索类型：人物、上下文、文件名/扩展名、完整路径/文件夹、描述、OCR、地点、标签、相机、时间段、媒体类型、显示选项…）、`features/folder-view.md`（除 timeline 外的 Folder view，类似文件浏览器，适合高度整理过的外部库）、`features/libraries.md`（外部库扫描进主 timeline）、`features/user-settings.md`（右上角用户图标 → Account Settings）、`features/mobile-app.mdx`（Settings → Photo Grid 等移动设置）；以及公开文档/介绍里的 Web 结构摘要：`Photos`（按日期分组的时间线网格）、`Explore`（People / Places / Things）、`Map`、`Sharing`（Albums / Partner）、`Utilities`、`Settings`，管理区另分用户、库、队列、系统设置、维护与服务状态；移动端使用底部导航；资产详情为全屏查看器 + 信息面板。
- 借鉴（三个方向都参考，但用法不同）：
  1. **按时间分组的大量媒体网格**（timeline + 响应式缩略图网格）→ A 直接采用为“月份分组 + 6 列时间线”；C 变成“月份分章 + 4 列图版”；B 把时间作为列表的一列与排序，不默认网格。
  2. **媒体优先、搜索与筛选在浏览界面顶部显眼** → A 的大搜索框 + 分类 + 过滤行；C 的报纸式搜索行；B 的全局 `Ctrl K` 命令栏。
  3. **资产详情的信息面板/沉浸查看** → A 的模糊封面 Hero + 侧栏资料卡；B 的检查器（Inspector）；C 的“双页版面 + 资料表”。
  4. **移动端底部导航** → 三个方向手机端均为 4 项底栏 + 顶部品牌/菜单（B 另有状态 pill）。
  5. **管理区与用户区分离** → B 把“影片库/整理”与“设置”在轨道上明确分组；C 的“目录/手册”章节编号；A 顶栏把设置收为图标 + 抽屉保留全链接。
- 有意舍弃：
  1. 不照搬 `Photos / Explore / Albums / Sharing / Map / Partner` 的通用相册 IA：JavSP 的核心差异化是“整理与刮削”“下载管理”“飞牛同步”“AI 助手”“图搜”，不能弱化成通用相册。三方向都保留 8 个真实目的地（影片库、发现、图搜、整理与刮削、飞牛同步、下载管理、AI 助手、系统设置）。
  2. 不采用 **无限时间线** 与“只按日期浏览”的照片范式：JavSP 的库不是手机相机胶卷，还需要合集状态、入库/最近、分类（全部影片/女优/片商/年份/媒体库）；三方向都保留这些分类与筛选。
  3. 不把“人物/地点/地图/共享/合作伙伴”硬翻译成 JavSP 功能；图谱里出现过的字段只使用现有真实字段（演员、系列、发行日期、制作商、发行商、导演、剧照、影片预览 40 帧、简介、状态）。
  4. 不复制 Immich 的视觉皮肤（它的浅色 Material 风）与资产；只借结构概念与响应式模式。
- 可选参考 `lobehub/lobehub`、`twentyhq/twenty`、`maybe-finance/maybe`：本次未使用（时间和范围控制）；三个方向的差异已经足够由 ui-ux-pro-max 生成结果 + Immich 结构概念支撑。

---

## 三、三个明显不同的方向

### 方向 A · 放映厅 / Picture House（媒体先行，Immich 式时间线）

**一句话定位**：打开就看见海报墙；顶栏负责全部目的地，影片库按月份分组铺满屏幕，详情像一张放映海报的灯箱。

- **目标气质**：暗房 / 小影院。深黑承托暖色海报，有 JavSP 珊瑚作为唯一强调色；比 305 更“放映”而不是“管理台”。Apple 味来自克制的材质层级（顶栏薄透、内容近黑）、超大标题的紧密字距、图像与留白的比例，而不是手机控件的圆角。
- **Shell / 导航**
  - 桌面（1440）：**64px 顶栏**，无侧栏，内容全宽。品牌（logo + JavSP + WEB）+ 主导航 4 项（影片库、发现、整理与刮削、下载管理）+ 右侧 4 个图标按钮（图搜、飞牛同步、AI 助手、系统设置）+ 头像；当前主项为文字胶囊 + 底部珊瑚短线（仅顶栏，非生产 306 的导航下划线）。所有 8 个真实目的地都在首屏可达。
  - 平板（768）：顶栏保留品牌 + 4 项主导航 + 4 图标 + 头像，间距收紧。
  - 手机（390）：顶栏 56px（logo + JavSP、设置图标、头像、菜单）；菜单打开右侧全量抽屉（8 项）；底部固定 4 项底栏（影片库、发现、整理与刮削、下载管理，52px 高，当前项珊瑚底）。
- **影片库构图**：页名 + 右侧“刷新 / 整理影片”；整行大搜索框（带队 `kbd /`）+ 全部合集状态 / 最近入库；分类行（全部影片 12 / 女优 / 片商 / 年份 / 媒体库）与计数“12 部影片 · 已显示 12 部”；下面按 `2025 年 12 月`、`2025 年 11 月` 分组（组头 + 细分隔线 + 数量），**6 列海报（1440）/ 3 列（768）/ 2 列（390）**，7:10 封面，12px 圆角；悬停时显示底部渐变 veil、状态点（已完成）、快速“查看详情”与 1.035 倍图缩放。
- **详情 / 预览**：全宽模糊封面背景（`cover-03` 模糊 26px、放大 1.1、叠暗层）+ 280px 宽海报（7:10，16px 圆角，长阴影）+ 右侧 58px 大标题、`DEMO-003` 等宽签注、Demo/2025/已完成、简介、操作（生成预览 / 编辑 / 返回影片库）和“未找到可用的外部播放入口”。下方 1fr + 310px 两列：左侧卡片收容剧照（0 张）、影片预览（40 帧拼图、不修改影片文件）、简介；右侧固定“影片资料”卡（封面小图 + 演员/系列/发行日期/制作商/发行商/导演）。桌面和手机都保持“先看到大图，再看到资料”的读序。
- **工作台 / 任务**：页头 + 胶囊式 4 类切换（工作台/渠道健康/刮削预设/资料来源）；横向“管线”卡片（源路径 + 选择路径、预设、智能刮削/全量刮削，提示没有可用预设）；六格等宽统计条（全部 3 高亮珊瑚、已取消 0、执行中 0、排队中 0、失败 0、已完成 3）；下方左侧任务队列（搜索、全选筛选结果(3)、三行任务带 36×52 缩略图、复选框、状态、分页）与右侧“定时同步”“当前任务”卡。把“新建刮削”从侧栏提到页面上方，降低从任务回到新建的转换。
- **设置**：页名 + 提示；左 8 项设置导航（编号 01–08 + 图标，sticky 在 86px），右侧单张 24px 内边距面板；`FFmpeg 视频处理` 标题 + 未安装徽标；三列摘要（保存的策略 / 实际生效 / FFmpeg）；硬件解码策略下拉 + 辅助说明；保存设置 / 重新探测并验证硬解；琥珀色“未找到 ffmpeg”提示条。手机端设置导航变为单行横向滚动，并以脚本把当前项滚到可视区中央（原先 390 截图里当前项被推出视口，已修）。
- **视觉语言**：画布 `#050608`、软黑 `#090b0f`、面板 `#0e1116`、抬升 `#14181e`、线 `rgba(255,255,255,.08)`；正文象牙 `#f5f1e9`、次文 `#9698a1`、珊瑚 `#ff8a73`（主按钮文字 `#2a0f0a`）、成功 `#7bd88f`、警告 `#f1c27d`、焦点 `#8cc8ff`。系统无衬线（Segoe UI Variable Display / SF Pro Display / Inter 回退），标题 -0.035em 字距，46/58px 页面/详情名，标签 10.5px/0.16em 大写。圆角：封面 12、卡片 14、输入 10、胶囊 999；材质：顶栏 `backdrop-filter: blur(18px) saturate(140%)` + 91% 透明度（仅固定层），内容面板实色微渐变 + 内描边；动效 160–380ms、hover 轻缩放、`prefers-reduced-motion` 全部关闭。对比度实测：正文/底 17.99、次文/底 7.05、珊瑚/底 8.82、主按钮 7.80、成功/面板 10.86。
- **响应式策略**：≥1180 6 列、4 列（≤1180）、3 列（≤960）、2 列（≤760）；顶栏主导航在 ≤760 隐藏并以底栏 + 抽屉承接；搜索框在手机独占一行，过滤器横向可滚；详情在 ≤760 把海报缩到 168px 宽，主列在 ≤1180 单列，资料卡排在内容后；工作台统计条 6→3×2；设置导航横向滚动。画布无横向滚动（见审计）。
- **为何适合 JavSP**：最贴近“看片库”的主场景；保留用户已有的“海报墙 + 分类”心智；与 Immich 时间线/网格/底栏直接对话；对现有 React 结构改动集中在 Layout 外壳（sidebar → topbar）与 Library/Film 的呈现，后端与路由不动。
- **不适合 / 风险**：对重度整理用户，顶栏把“整理与刮削”放在第 3 个位置，任务状态不如 B 一眼可见；全宽海报在 320–390 仍需要 2 列否则信息密度太高；顶部大背景模糊依赖 `backdrop-filter`，旧设备需回退为实色；无侧栏后，8 个目的地里 4 个在图标/抽屉内，需要 tooltip 与键盘可发现性。
- **实现成本**：中（约 8–12 个文件：`main.tsx` 壳、`style.css`、Library/Film/Scrape/Settings 页面与若干 CSS；无路由/API 改动）。风险来自视觉回归（全站 token 换血）与移动端抽屉/底栏的既有测试改写。
- **Immich 借鉴/舍弃**：借时间线分组、响应式缩略图网格、全局搜索、移动底栏、详情信息面板；舍弃 Explore/相册/共享/地图、无限滚动、通用相册的“只有日期没有整理状态”。
- **原型**：`docs/reports/307-ui-directions/cinema/{library,film,work,settings}.html`、`style.css`；截图 `cinema/shots/{view}-{1440,768,390}.png`。

---

### 方向 B · 指挥台 / Screening Console（桌面级工作台，App Shell）

**一句话定位**：把影片库变成可扫读、可键盘操作的数据台；整理、队列、设置都收进同一个三栏指挥台。

- **目标气质**：仪器面板 / 采编控制室。OLED 近黑、薄荷绿运行色、琥珀警告、等宽数字与标签；视觉密度高但不拥挤。Apple 味来自严格对齐的 8px 网格、行选中态左侧 2px 指示、稳定的焦点环与“所有状态都可见”，而不是大圆角卡片。
- **Shell / 导航**
  - 桌面（1440）：**68px 左侧图标轨**（品牌 + 7 项主区：影片库、发现、图搜、整理、飞牛同步、下载、AI 助手；分隔线；底部设置 + 头像），每项图标上/文字下（9.5px 短名，不截断）；当前项薄荷绿 + 左 2px 竖条 + 淡绿底。顶部 **46px 命令栏**：面包屑（`JavSP / 影片库`）+ 居中全局搜索 `Ctrl K` + 右侧状态 pill（队列 · 3 已完成 / FFmpeg 未安装）+ 头像。内容区为内部滚动的 `workspace`，带 18px 点阵背景（低对比）。
  - 平板（768）：轨道收窄到 60px；命令栏搜索缩短、非必要 pill 隐藏；内容区全宽。
  - 手机（390）：轨道与命令栏隐藏，改为 50px 顶部品牌条（`JAVSP / CONSOLE` + 状态 pill + 头像）+ 底部 4 项导航（影片库/发现/整理/下载）。
- **影片库构图**：页头（22px 标题 + `12 部影片 · 已显示 12 部` mono 计数）+ 右侧“列表/网格”视图切换（列表为默认）+ 刷新 + 绿色“整理影片”按钮。主体左 **数据表**：sticky 表头（封面、标题/编号、演员、年份、状态、入库）+ 12 行，每行 54px 高、36×51 封面缩略图、标题 + mono `DEMO-001`、状态 `已完成` 绿色 chip；第 3 行“晨雾”选中（淡绿底 + 左侧 2px 薄荷条 + 勾选框）。右 **292px 检查器**：16:10 封面裁切、标题、`DEMO-003 · 2025 · Demo`、五条键值（编号/演员/年份/入库/状态）、影片预览状态 + 主按钮“生成预览”、编辑/打开详情。表格底部“第 1–12 条，共 12 条 · ↑↓ 选择 · Enter 打开”。在 ≤1179 检查器隐藏，页面顶部显示选中影片的瘦身 fallback 条（缩略图 + 状态 + 打开详情）。
- **详情 / 预览**：页头返回链接 + 标题“晨雾”与状态 chip + 右侧编辑/生成预览；下方 292px 封面面板（7:10 原比例海报、已完成 chip、7:10 标记、外部播放入口提示、编辑按钮）+ 右侧堆叠面板：剧照（0 张，虚线空态）、影片预览（尚未生成预览 + 40 帧说明 + 生成预览）、简介（暂无简介）、影片资料（三列 × 两行键值表：演员/系列/发行日期/制作商/发行商/导演，未记录用低对比文字）。信息密度高于 A/C，适合边看边改。
- **工作台 / 任务**：页头 + 右侧分段标签（工作台/渠道健康/刮削预设/资料来源）。**三栏**：左 268px（新建刮削 + 定时同步）— 中自适应（任务与进度）— 右 258px（当前任务）。中栏：标题与说明 + 刷新；六格 KPI（全部 3 薄荷高亮 / 已取消 0 / 执行中 0 / 排队中 0 / 失败 0 / 已完成 3），每格 mono 大数字；搜索 + 搜索 + 全选筛选结果(3)；三行任务表（勾选、封面、任务名 + `TASK 001 · 手动`、来源、状态、箭头）；分页脚注。右栏“当前任务 / SELECTED”：选中任务缩略图、状态/来源/关联影片、主按钮“打开任务详情”、说明、选择任务复选框、全选按钮。左栏以细线分区，没有卡片套卡片。
- **设置**：页头 + 左 206px 设置侧栏（01–08 + 图标，当前项薄荷底/左条）+ 右侧主面板：标题“FFmpeg 视频处理” + 未安装 chip + `SETTINGS / 03` 右侧签注；说明；三格 KPI（保存的策略/实际生效/FFmpeg，标签 mono 大写）；**水平表单行**（左标签 128px + 右控件 + 辅助说明）；警告条；底部保存栏（说明 + 重新探测并验证硬解 + 保存设置）。平板/手机：侧栏变为横向可滚 chip 行，当前项自动居中，表单行在 ≤720 变上下结构。
- **视觉语言**：OLED 底 `#05070b`、面板 `#0a0f17`、面板 2 `#0d1520`、面板 3 `#111b28`、线 `#1b2735`/`#2a3b50`；正文 `#e7eef5`、次文 `#8ba0b5`、薄荷 `#4be3a1`（主按钮文字 `#042116`）、警告 `#f0b45a`、危险 `#f26d6d`、焦点 `#63b3ff`。字体 Segoe UI Variable（13px 正文、22px 页名、10px 大写标签），数据/编号/按键用 Cascadia Mono/Consolas。圆角 4–6px；1px 细线；无大阴影；按钮 30px 高、任务行 54px、表格 12 行一屏可扫；动效仅 130–150ms 颜色/边框变化，无入场动画。对比度：正文/底 17.23、次文/面板 7.13、薄荷/底 12.29、主按钮 10.37、警告/面板 10.41。
- **响应式策略**：三栏 → 1180 以下隐藏检查器并显示 fallback 条；≤900 工作台变两栏（表单列 + 队列）且当前任务检查器移入队列下方；≤720 去掉轨道/命令栏，启用顶部品牌条 + 底部导航；表格隐藏演员/年份/入库列，保留勾选/封面/标题/状态；工作台在 ≤720 把任务队列排到新建刮削之前（已修，保证手机上先看到任务）；设置侧栏横向滚动；KPI 3×2；表单上下堆叠。
- **为何适合 JavSP**：直接服务“管理自己的媒体、下一秒可能排错”的第二注意力；任务队列、筛选、状态、设置在一个稳态壳里，切换成本最低；列表可排序可多选，适合批量整理与键盘操作；与生成器返回的 App Shell + Dark OLED + 终端色语义最匹配。
- **不适合 / 风险**：默认列表会削弱“看片”的愉悦感，对习惯海报墙的业主是最大习惯改变（可提供网格切换缓解）；实现量最大：需要数据表组件、选中态/检查器联动、键盘快捷键、内部滚动布局、列在窄屏的折叠；密集界面在 320px 与系统大字号下更容易溢出（已做 390/768 校验，但 320 未单独截图）；小按钮 26–30px 不满足 44px 触控建议（桌面鼠标优先，手机端已把导航项做到 48px，但表格行内按钮仍偏小）。
- **实现成本**：高（约 15–22 个文件：轨道/命令栏外壳、Library 表 + Inspector、Film 面板化、Work3 三栏、Settings 两栏 + 表单行、键盘与选中状态、表格响应式；需重写部分既有 DOM 结构，风险在交互状态与旧测试）。
- **Immich 借鉴/舍弃**：借信息面板/检查器（从 Assets viewer 的信息面板演化为常驻 Inspector）、底部导航、时间分组（在列表中用入库日期列/排序）；舍弃 time-line 网格作为默认、Explore/相册/共享、沉浸式背景；保留并强化 JavSP 的整理/任务/设置。
- **原型**：`docs/reports/307-ui-directions/console/{library,film,work,settings}.html`、`style.css`；截图 `console/shots/*`。

---

### 方向 C · 纸本目录 / The Catalog（暖浅色编辑目录）

**一句话定位**：像翻一本关于自己收藏的印刷目录——报头、目录页、大图版、资料表；把“整理”写成“编务台”。

- **目标气质**：纸张、铅字、图录。暖纸底 + 近黑墨 + 铁锈红作为唯一强调；大号 Palatino 衬线标题、等宽大写小标签、1px 粗细线、无阴影近直角。Apple 味来自排版尺度与留白纪律（字号层级、基线、对齐、克制的动效），以及“内容像展品一样被陈列”的尊重感；与 A/B 的暗色完全不同。
- **Shell / 导航**
  - 桌面（1440）：**76px 报头**（sticky，纸色 94% + 12px 模糊 + 1px 墨线），左侧 logo + 衬线 `JavSP` + `影片目录`，中间 8 项全部真实导航（当前项以珊瑚圆点 + 加粗表示，不用下划线），右侧搜索图标 + 墨色圆形头像。无侧栏。
  - 平板（768）：≤1024 只显示前 4 个主导航 + “更多”菜单按钮（打开全量抽屉）；≤860 报头 66px、隐藏副标题。
  - 手机（390）：58px 报头（logo + JavSP、头像、菜单），主导航收进抽屉；底部 4 项浅色底栏（当前项墨色字 + 3px 锈红短线，无下划线）。
- **影片库构图**：页头左侧 `COLLECTION · 2025 · 全部影片` 小标 + **66px 衬线“影片库”**；右侧“12 部影片 / 已显示 12 部”+ “整理影片 →”下划线箭头链接。下一行：下划线式搜索（placeholder + 右侧墨色“搜索”）、右侧三个文字下拉/刷新（全部合集状态 / 最近入库 / 刷新）。主体：**左侧 168px sticky“目录 / CONTENTS”**（全部影片 12、女优、片商、年份、媒体库；下方三行“按入库时间分组”的说明）+ **右侧 4 列图版**，每章以 2px 墨线 + 衬线月份标题（2025 年 12 月 / 2025 年 11 月）+ 右侧 mono 数量；图版 7:10、1px 纸边、左上角斜体衬线编号 01–12，图下 19px 衬线片名 + mono 大写 `DEMO · 2025 · 已完成`。手机端目录变成横向可滚章节条（当前项墨底反白），2 列图版。
- **详情 / 预览**：面包屑 `影片库 / 2025 / 晨雾`；`DEMO-003 · 影片详情` 小标 + 72px 衬线“晨雾”；右侧 mono 元信息（Demo · 2025 · 7:10 / 已完成）。下方双页式：左侧 360px 图版（7:10 封面 + “图版 01 · 封面”图注）；右侧记录栏按横线分区：简介（19px 衬线引文式“暂无简介。”）、影片预览（尚未生成预览 + 40 帧说明 + 墨色“生成预览” + 线框“编辑”，上下细线夹住）、剧照（0 张）、影片资料（六行左右对齐表：演员/系列/发行日期/制作商/发行商/导演）。页脚 mono 小字“未找到可用的外部播放入口。”。手机端图版改为 4:3 横幅裁切（保留太阳与山形），避免过高的单列封面；随后是标题与记录栏。
- **工作台 / 任务**：`MEDIA WORKROOM` 小标 + 64px 衬线“整理与刮削” + 编辑式导语；编号章节切换 `01 工作台 / 02 渠道健康 / 03 刮削预设 / 04 资料来源`（当前项墨色加粗，编号锈红）。两栏：左 340px“新建刮削”（下划线输入/下拉、墨色“智能刮削”+ 线框“全量刮削”）与“定时同步”（同步规则行 + 新建定时规则 + 空态说明）；右主栏“任务与进度”+ 刷新 + **台账式统计**（六列，列间 1px 竖线，全部 3 锈红，23px mono 大数字）+ 下划线搜索 + 墨“搜索”/线框“全选筛选结果(3)”+ 任务台账（编号 01/02/03、36×51 缩略图、19px 衬线片名、来源、`• 已完成` 墨绿状态、箭头）+ 分页。手机端任务台账排在新建刮削之前（已修），统计 3×2。
- **设置**：`MANUAL · SETTINGS` + 64px 衬线“系统设置” + 导语；左侧 220px sticky“目录 / CONTENTS”（01–08 编号列表，当前 03 FFmpeg 墨色加粗 + 锈红编号）；右侧“第 03 节”+ 44px 衬线“FFmpeg 视频处理”+ 导语；三列摘要（保存的策略/实际生效/FFmpeg，未安装为锈红/琥珀色）+ 下划线下拉 + 辅助说明；墨色“保存设置”+ 线框“重新探测并验证硬解”；左侧 3px 琥珀竖线的提示“未找到 ffmpeg / 预览与抽帧都无法运行，请检查安装或镜像。”。手机端目录变为横向章节条，当前项自动滚入视口。
- **视觉语言**：纸 `#f5f0e6`、浅纸 `#faf6ee`、图版 `#fffdf8`、墨 `#1c1915`、次墨 `#3b352c`、次文 `#6c6456`、淡字 `#978d7b`、线 `#d8cdbb`/`#b7a88f`、强调锈红 `#b04423`、OK `#3f6a4b`、警告 `#9a5a12`、焦点 `#2456b8`。字体 Palatino Linotype / Georgia（标题与片名）、Segoe UI（UI）、Cascadia Mono/Consolas（小标签/编号/表格数据）。圆角 0–2px；无阴影；1px/2px 线；留白 20–56px；动效 150–420ms 仅限颜色/下划线/图片轻缩放，`prefers-reduced-motion` 关闭。对比度：墨/纸 15.42、次文/纸 5.14、次文/图版 5.75、锈红/纸 5.00、OK/图版 6.12、警告/图版 5.37。
- **响应式策略**：1440 4 列；≤1024 3 列；≤860 目录/设置目录变横向滚动条、工作台单列；≤720 2 列图版、报头只留品牌/头像/菜单、底栏出现、详情图版 4:3、任务台账隐藏来源列、设置摘要单列。所有页面 390/768/1440 无横向滚动、无文字溢出（见审计）。
- **为何适合 JavSP**：给收藏管理一种“作品集/档案”的尊严感，适合喜欢按年份/片商整理、慢慢翻看的用户；浅色与另外两个暗色方向形成最强对比，能直接让业主看出“结构 + 语言”都换了；分类与设置章节清晰，落地难度介于 A/B 之间。
- **不适合 / 风险**：浅色全站改造意味着现有 305/306 的暗色 token、对比度断言、`prefers-contrast`、透明偏好都要重新验证；低密度图版在 100 部以上时翻页成本高（需要分页/虚拟化或高密度列表模式）；不提供暗色（本方向刻意只做暖浅色），夜间使用可能不如 A/B；衬线/大字对 Windows 以外字体回退敏感（需在 Mac/Linux 验证 Palatino/Georgia 回退）；照片在暖底上色偏与海报本身色彩的关系需真实海报校准；任务效率略低于 B。
- **实现成本**：中高（约 14–20 个文件：全站浅色 token、报头、Library 目录 + 图版、Film 双页、Workroom 台账、Settings 手册、无侧栏后的响应式导航；需重做对比度与透明偏好测试）。风险主要在主题大改与全站视觉回归。
- **Immich 借鉴/舍弃**：借时间分组（作为“章”）、分类目录（作为印刷式 contents）、详情信息面板（变成资料表）、移动底栏；舍弃沉浸暗色、密网格的“缩略图库”感、人物/地点/共享/相册 IA；强化 JavSP 的整理/任务/设置（台账与手册）。
- **原型**：`docs/reports/307-ui-directions/catalog/{library,film,work,settings}.html`、`style.css`；截图 `catalog/shots/*`。

---

## 四、对比、推荐顺序与理由

| 维度 | A · 放映厅 | B · 指挥台 | C · 纸本目录 |
|---|---|---|---|
| 视觉差异度（相对 305/306 与彼此） | **高**：顶栏替代侧栏、黑底 + 珊瑚 + 时间线 6 列 + 模糊 Hero，一眼是媒体库 | **高**：OLED 黑 + 薄荷、图标轨/命令栏/检查器、表格与 KPI，一眼是工作台 | **很高**：暖纸浅色 + 衬线大标题 + 目录/图版/台账，与前两者完全不同的明暗与阅读方式 |
| 媒体浏览体验 | **最好**：6 列大海报、月份分组、悬停/快速详情、沉浸详情 | **偏弱**：默认列表（可切网格），但有 36×51 缩略图与检查器大图 | **好**：4 列大图版、图注/编号，翻阅感强但单位屏数量少 |
| 整理 / 任务效率 | 中：管线 + 统计条 + 队列，新建刮削在页头下方 | **最好**：三栏固定、KPI 格子、表格行、选中态与检查器、键盘提示 | 中：台账清楚（编号/来源/状态/分页），但没有常驻检查器与快捷键 |
| 设置可维护性 | 好：8 项左轨 + 单面板 + 三列摘要；手机横向滚动 + 当前项居中 | **最好**：编号侧栏 + 三格 KPI + 水平表单 + 底部保存栏；信息最全 | 好：章节号 + 目录 + 手册正文，层级清楚；但表单控件较“轻”，状态反馈不如 B 显眼 |
| 移动端 | **最好**：底栏 4 项 + 抽屉、2 列海报、详情单列、设置当前项居中 | 可用：底栏 + 顶部品牌条，表格隐藏次要列，工作台任务优先；但需处理表格/检查器降级 | 好：底栏 + 抽屉、2 列图版、4:3 详情图版、设置章节条；工作台任务优先 |
| 实现工程量 / 风险 | 中：8–12 文件；风险是全站 token 与响应式回归 | 高：15–22 文件；风险是表格/检查器/键盘的交互状态与旧测试 | 中高：14–20 文件；风险是全站浅色主题、对比度/偏好与大字回退 |
| 与现有用户习惯兼容 | **最高**：保留海报墙、分类、看片路径；只是换了容器与导航 | 最低：默认列表与三栏是明显习惯切换（需要网格选项与过渡） | 中：分类/详情结构熟悉，但浅色报头与目录式导航是新习惯 |
| 对 JavSP 差异化（整理/任务/设置）的保留 | 好：8 个目的地、任务/预设/设置都在，但任务不是主角 | **最好**：整理/任务/设置与影片库同级甚至更突出 | 好：编务台与手册有明确位置，但不如 B 高密度 |

**推荐顺序：A（放映厅）→ B（指挥台）→ C（纸本目录）。**

1. **首选 A**：业主最不满的是“骨架没换”。A 直接把 305/306 的“左侧栏 + 内容区”换成“全宽顶栏 + 时间线 + 沉浸详情”，视觉与结构都明显不同；同时它是三版里对现有用户习惯最友好、对现有 React 代码改动最可控（中成本）的方向。它的媒体浏览最好，也最直接回应“参考 Immich 的媒体库结构”。
2. **次选 B**：如果业主的核心痛点是“整理/任务效率”和“像桌面软件一样快”，B 是最强，且是 ui-ux-pro-max 生成器（App Shell + Dark OLED + 终端色）命中最完整的一版。代价是工程量最大、默认列表改变习惯；可作为 A 落地后的二期，或与 A 的“网格视图”共存。
3. **备选 C**：C 的品牌辨识度与“作品集”气质最强，能让业主一眼看到完全不同的设计语言；但如果目标是“先让日常看片与整理更顺手”，它的全站浅色改造与低密度浏览成本更高，建议作为需要品牌焕新/展示向时的选择，而不是第一步。

**若选某方向如何落地到现有 React 前端**（不改后端/路由/权限/API；所有阶段保持现有 URL 与授权逻辑）：

- 现有落点：`frontend/src/main.tsx`（`Layout`、`links`、`Brand`、侧栏/底栏、`active` 计算）、`frontend/src/style.css`（全局 token 与壳）、`pages/Library.tsx`（分类索引 + 搜索/筛选 + 网格）、`pages/Film.tsx` + `film-detail.css`、`pages/Scrape.tsx`/`Workbench.tsx`/`Organize.tsx` + `features/scrape/scrape.css`、`pages/Settings.tsx` + `features/settings/migration.css`、`frontend/tests/ui304.browser.mjs`（真实 Vite 入口 + 5 档浏览器矩阵）与 `npm test`（289 单测）。
- 通用步骤（从 design-system skill 的三层 token 出发）：① 把颜色/字号/间距/圆角/阴影先落成 `primitive → semantic → component` 变量（新增 `frontend/src/tokens.css` 或先替换 `style.css` 顶部 `:root`），确保旧组件无样式断裂；② 改 `main.tsx` 壳，保留 `navigationLinks` 的角色过滤、`imageSearchNavigationVisible`、`useMatch` active 映射、drawer focus 管理与滚动恢复；③ 按 Library → Film → Scrape/Workbench → Settings 顺序逐页替换内部结构，业务 hooks/查询参数/`aria-current` 不变；④ 同步扩 `tests/ui304.browser.mjs` 的 1440/768/390（及 320）断言与截图；⑤ 全量跑 `npm run typecheck`、`npm test`、`npm run build`、`npm run test:browser:ui271`、`ui303`、`ui304`、`git diff --check`，再评审。
- **A 的落地**：`main.tsx` 把 `<aside className="sidebar">` 改为 `<header className="topbar">` + 移动抽屉/底栏；`Library.tsx` 保留 `LibraryCategories` 的链接与 `aria-current`，但把分类移入顶栏下方横条，并给结果网格加月份分组头（依据现有入库时间/分组数据，若无该字段则不做假分组，先在现有顺序上加组头）；`Film.tsx` 加 backdrop + hero 栅格，现有详情字段/预览/剧照/外部播放逻辑原样保留；`Scrape.tsx` 把“新建刮削”从侧卡移到页头管线；`Settings.tsx` 现有分类索引沿用，仅样式与移动横向滚动调整。
- **B 的落地**：新增 `IconRail` + `CommandBar` 组件；Library 增加表格视图（默认列表，保留网格切换）与 `Inspector`（用现有选中/路由状态驱动）；需要新增键盘交互（↑↓/Enter、Ctrl K、Esc 关闭检查器），并在 `main.tsx` 管理内部滚动容器；Scrape 三栏布局需拆 `Workbench`/`TaskQueue`/`TaskInspector`，保持任务数据 hooks 与分页逻辑；Settings 将现有 `SettingsIndex` 改为编号侧栏；必须先扩浏览器测试覆盖 390/768/1440 表格列折叠与 focus 顺序。
- **C 的落地**：这是全站 token 换肤 + 壳层更换：先全局替换 `style.css` 的色板/字体/圆角/阴影并在 `tests/ui304.browser.mjs` 重算对比度/偏好断言；`main.tsx` 把 sidebar 改报头 + 抽屉（8 项全保留），Library 用 CSS Grid 做“目录 + 图版”，Film 改双页，Workbench 改台账，Settings 改手册目录；需要新增图片占位/比例约束（`aspect-ratio: 7/10`）与衬线字体的跨平台回退测试；不提供暗色，需确认夜间使用与系统主题偏好策略。
- 工程估算（粗略，含测试/截图复验，不含后端）：A 2–4 人日；B 4–7 人日；C 3–6 人日。三者都应先在独立分支做，不直接改生产前端；本轮只交付方向与原型。

---

## 五、真实浏览器渲染、截图与审计

- 环境：本机 Windows + Chromium（Playwright 1.58.2，`C:/Users/CRUZ/AppData/Local/ms-playwright/chromium-1255`），`node docs/reports/307-ui-directions/screenshot.cjs cinema console catalog`，通过 `file://` 打开本地 HTML，无服务、无网络请求；`reducedMotion: 'reduce'`，`deviceScaleFactor: 1`，视口 1440×900 / 768×1024 / 390×844。脚本位置见 `docs/reports/307-ui-directions/screenshot.cjs`；当前环境 `PLAYWRIGHT_MODULE` 指向同级 worktree 的 `no-underline/frontend/node_modules/playwright`（可用环境变量覆盖）。
- 截图总数：**37 张**（3 方向 × 4 页面 × 3 视口 = 36，+ `overview-1440.png`）。全部为 Chromium 真实渲染的 viewport 截图，尺寸已用 PIL 核对（0 个尺寸不符）。
- 自动审计（`shots-audit.json`）：37 次捕获中 **0 次横向滚动**（`document.documentElement.scrollWidth == viewport width`）、**0 张破图**、**0 处无省略号约定的文字溢出**（脚本扫描 h1–h4/p/span/strong/em/dt/dd/a/button/label/li 的可见文本叶子）、**0 条 console error / pageerror / requestfailed**。
- **实际查看并修正**（使用视觉能力直接查看每方向 1440 页面与 390/768 拼图；不是仅靠 DOM）：
  1. A 详情页初版背景是未模糊的巨幅太阳，压住标题；改为 `blur(26px) scale(1.1) opacity .85` 并加暗色渐变，1440/390 复拍。
  2. A 工作台右栏第二张卡初版写成“刮削概览 / 队列空闲”，属于编造的状态卡；改为真实的“当前任务 / 未选择任务”，不新增功能。
  3. A 设置页 390 初版横向设置导航把当前项“FFmpeg 视频处理”推到视口外；加入 `scrollIntoView({inline:'center', block:'nearest'})` 后复拍，当前项完整可见。
  4. B / C 工作台 390 初版首先看到的是“新建刮削 + 定时同步”，任务队列在首屏以下；在 ≤720 用 CSS `order` 把“任务与进度”排在最前，复拍确认任务、KPI、分页先出现。
  5. C 详情页 390 初版 210px 宽的封面右侧大片空白；改为全宽 4:3 裁切图版（保留太阳与山形），复拍。
  6. C 详情页 1440 初版“影片资料”最后一行被 900 高度裁切；收紧 `rec-block` 的上下间距，6 行资料完整可见。
  7. 另外从 768/390 拼图检查了各方向所有 4 页的布局（导航、栅格、表头、分页、底栏不遮挡内容）并重拍全部 37 张。
- 对比度（按 WCAG 相对亮度计算，非浏览器自动工具；详见正文各方向数值）：A 正文/底 17.99、次文/底 7.05、珊瑚/底 8.82、主按钮 7.80；B 正文/底 17.23、次文/面板 7.13、薄荷/底 12.29、主按钮 10.37；C 墨/纸 15.42、次文/纸 5.14、锈红/纸 5.00、OK/图版 6.12、警告/图版 5.37。均超过正文 4.5:1。
- 原型交互限制：静态 HTML/CSS，只有少量原生 `onclick` 抽屉开关与设置导航 `scrollIntoView`；没有真实搜索/筛选/分页/上传/缩放行为。按钮与链接的 hover/focus-visible 样式已定义；未做 JS 路由与状态。

### 截图索引

根目录：`docs/reports/307-ui-directions/`。每个方向页面为 `<方向>/{library,film,work,settings}.html`，截图为 `<方向>/shots/<页面>-<宽度>.png`。

| 方向 | 页面 | 1440×900 | 768×1024 | 390×844 |
|---|---|---|---|---|
| A 放映厅 `cinema/` | 影片库 | `cinema/shots/library-1440.png` | `cinema/shots/library-768.png` | `cinema/shots/library-390.png` |
| A 放映厅 | 影片详情 | `cinema/shots/film-1440.png` | `cinema/shots/film-768.png` | `cinema/shots/film-390.png` |
| A 放映厅 | 整理与刮削 | `cinema/shots/work-1440.png` | `cinema/shots/work-768.png` | `cinema/shots/work-390.png` |
| A 放映厅 | 系统设置 | `cinema/shots/settings-1440.png` | `cinema/shots/settings-768.png` | `cinema/shots/settings-390.png` |
| B 指挥台 `console/` | 影片库 | `console/shots/library-1440.png` | `console/shots/library-768.png` | `console/shots/library-390.png` |
| B 指挥台 | 影片详情 | `console/shots/film-1440.png` | `console/shots/film-768.png` | `console/shots/film-390.png` |
| B 指挥台 | 整理与刮削 | `console/shots/work-1440.png` | `console/shots/work-768.png` | `console/shots/work-390.png` |
| B 指挥台 | 系统设置 | `console/shots/settings-1440.png` | `console/shots/settings-768.png` | `console/shots/settings-390.png` |
| C 纸本目录 `catalog/` | 影片库 | `catalog/shots/library-1440.png` | `catalog/shots/library-768.png` | `catalog/shots/library-390.png` |
| C 纸本目录 | 影片详情 | `catalog/shots/film-1440.png` | `catalog/shots/film-768.png` | `catalog/shots/film-390.png` |
| C 纸本目录 | 整理与刮削 | `catalog/shots/work-1440.png` | `catalog/shots/work-768.png` | `catalog/shots/work-390.png` |
| C 纸本目录 | 系统设置 | `catalog/shots/settings-1440.png` | `catalog/shots/settings-768.png` | `catalog/shots/settings-390.png` |
| 总览 | 三方向对比板 | `overview-1440.png` | — | — |

页面入口（可直接本地打开）：
- 总览：`docs/reports/307-ui-directions/overview.html`
- A：`cinema/library.html`、`cinema/film.html`、`cinema/work.html`、`cinema/settings.html`
- B：`console/library.html`、`console/film.html`、`console/work.html`、`console/settings.html`
- C：`catalog/library.html`、`catalog/film.html`、`catalog/work.html`、`catalog/settings.html`

---

## 六、未做 / 未验证 / 限制

- 未运行 ui-ux-pro-max 的 DOM/React 代码生成器写业务组件，只使用其设计系统生成与检索结果；`brand` / `banner` / `slides` 等子技能未使用（与任务无关）。
- 未修改任何生产前端文件（`frontend/src/**`）、后端、路由、权限、数据或 Docker/部署配置；未 push、未部署、未连接生产 NAS/容器/真实服务；未访问外部媒体 API。
- 原型为静态高保真 HTML/CSS：未实现真实搜索、筛选、视图切换、分页、任务状态切换、表单提交、API 数据、拖动/排序、收藏/隐私模式、键盘快捷键（仅视觉与 hover/focus 静态状态）；B 的 `Ctrl K`、列表 ↑↓/Enter 是设计意图，未实现交互。
- 未做真实浏览器之外的验证：未在 Safari/Firefox/移动真机/系统字号放大/屏幕阅读器/高对比模式下测试；未做 320px 宽度、横屏、触控手势、弹窗/权限组合；对比度是手工公式计算，不是完整 a11y 审计；focus 顺序只在静态 DOM 上目测，未做完整 Tab 巡览。
- 图片使用本地合成封面（抽象色块/山形），不能代表真实海报在高对比、复杂画面、纯黑背景上的裁切与可读性；未做真实数据长标题/长路径/无封面/加载失败/空库/大量数据的原型页面。
- 字号/字体依赖本机 Windows 字体：A/B 的 Segoe UI Variable 与 C 的 Palatino Linotype 在 macOS/Linux 回退可能不同，落地前需跨平台复验；未引入远程 WebFont。
- 移动端底部固定导航覆盖内容的问题通过 `padding-bottom: 66px`（A）/`62px`（B/C）规避；未在真机安全区（iPhone home indicator）与大字号浏览器缩放组合下验证；B 的表格行内小按钮（26–30px）低于 44px 触控建议，属于桌面优先的取舍。
- 截图审计的“文字溢出”扫描只检测 `overflow-x: visible` 的文本叶子；带 `text-overflow: ellipsis`、`overflow: hidden` 的标题被有意截断（不视为溢出），未逐条检查截断是否可接受。
- `git fetch origin main` 因本机 TLS（schannel handshake）失败，基线以本地 `origin/main = HEAD = ee8142e2` 为准；交付前未再从远端更新。`immich` 只读了 docs 目录与公开文档摘要，未读其 Web 应用源码，因此“Immich 结构”是概念级参考而非逐组件对照。
- 未使用可选参考 `lobehub/lobehub`、`twentyhq/twenty`、`maybe-finance/maybe`；如需要可再补一轮对照。
- 下一步需要业主选方向后才能进入实施：选择 A/B/C 后按第四节落地路径开独立分支，先把 token 与外壳迁好，再逐页替换并扩展 `ui304.browser.mjs` 的真实浏览器断言；本报告不包含实施代码。
