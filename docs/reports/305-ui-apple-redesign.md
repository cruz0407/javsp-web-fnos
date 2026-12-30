# 305 · JavSP 的 Apple 味：像一张看片台

## 先定义，再画界面

我希望用户离开影片库时记得刚才看到了哪张海报，而不是记得这里用了什么控件。对管理自己媒体的人，下一秒也可能是排查失败的任务。这两种注意力不一样：找片靠轮廓和空间记忆，排错靠逐行比较。共同点是工具的位置可预测、读数可信、操作后仍知道自己在哪。**让图像有空间，让文字有秩序，让操作有分寸**，是我在这个 Web 产品上理解的 Apple 味。

基线 `git fetch origin main` 后 HEAD = origin/main = `e87bdeca73c554d690fdf34e44f25fb187ee189e`。阅读 [303](303-ui-design-audit.md)、[304](304-ui-apple-design.md)、320/1440 库与 390 设置截图，核对 React 壳、Library、Settings、共享样式和浏览器夹具。另在仓库外浅克隆 `dickwu/apple-design-skill@1a49b2289d23e34be196334786c8d176827586a5`，按 `SKILL.md › Design improvement mode` 从用途出发。以下引文来自该版本 `references/hig/`，方案是我的判断，不是 Apple 的 Web 规范。

- `design-principles.md › Delight`：“Don’t mistake delight for decoration.” 放弃大幅推荐头图：它会任意偏爱一部影片、挤掉第二行，在隐私模式下还会变成一大片糊色。也放弃给现有管理台统一换成圆胶囊：没有改变读图顺序。选看片台，标志是**照片上方一道窄索引，照片下方一行签注**，不是再造预览或假胶片齿孔。
- `layout.md › Visual hierarchy`：“Differentiate controls from content.” 304 桌面页名、分类、搜索、计数堆成四层，分类像一盘按钮，搜索被拉到八百像素。把位置和范围合为一行，命令留右，搜索与筛选靠同一基线；分类用文字和短线，真正改变值的分段才有底托。保留瀑布流、标题不压图、数量与加载进度。窄屏让分类独占行，宁肯多一行也不减命中区。
- `branding.md › Best practices`：“Ensure branding always defers to content.” 304 所有导航图标都是珊瑚色，当前项反而不突出。保留 JavSP 标志、深色、珊瑚与 Lucide；把色彩从每一行收回，交给当前目的地与关键动作。`materials.md › Liquid Glass`：“Don’t use Liquid Glass in the content layer.” 胶片承托面近黑，读写区略亮，固定导航才可有薄透感；设置与任务不能透出背景。
- `typography.md › Conveying hierarchy`、`color.md › Best practices`、`accessibility.md › Vision`：系统字优先，页名 28–34、组名 18、正文 14–15、签注 12–13 CSS px，计数等宽数字。用线、字重、文字和图形加强状态；禁用动态时不靠动画传意。保留单一暗室环境，不把未设计的浅色方案交给自动反色。
- `toolbars.md › Best practices`：“Choose items deliberately to avoid overcrowding.” 304 手机设置导航比内容标题还高四倍。低频切换多一次点击换更快读到当前设置，保留全部链接和权限。平板不该两头挤，尝试图标上、短名下的窄导航，不以悬停代替文字。固定栏风险是遮挡，窄列风险是换行，需看真实截图与焦点。

```text
常规  导航 │ 影片库    全部影片  …  媒体库        整理影片
          │ 搜索                 合集  排序  刷新
          │ 数量 / 进度 ──────────────────────
          │ 海报    海报    海报    海报    海报
紧凑  菜单  品牌  隐私       设置页：系统设置
      影片库     整理               当前分类  ∨
      全部影片 … 媒体库             当前表单
      搜索 / 筛选 / 读数
      海报      海报
      四个常用目的地
```

## 实施计划

1. 复用 `frontend/tests/ui304.browser.mjs` 的内存 Vite 构建与中性拦截，独立 305 输出，先拍全部五档基线。新增首屏空间、设置展开切换和焦点约束，先确认基线不满足新条件。
2. `frontend/src/style.css` 先改角色（画布 #0c0d10、面板 #1c1e23、正文 #f5f5f7、次文 #b7bac4、珊瑚 #ff9988、焦点 #91caff），再改导航、控件、表单和数据节奏。`pages/Library.tsx` 重组索引，`pages/Settings.tsx` 与 `features/settings/migration.css` 适配紧凑分类。保持业务数据、URL、挂载与授权逻辑。
3. 复拍并查看配对图，修复后复拍；运行单测、类型、构建、271/289、303、304、305 和差异检查，记录证据与限制。

## 最终改动

方向与上节一致，未改设计语言、未加功能、未动后端/接口/路由/授权逻辑。提交 `cruz0407/ui-apple-think`，工作区无未提交改动。

- `frontend/src/style.css`：角色重定（画布 `#0c0d10`、轨道 `#15161a`、面板 `#1c1e23`、抬升 `#353840`、输入 `#292c33`、线 `#444750`、正文 `#f5f5f7`、次文 `#b7bac4`、珊瑚 `#ff9988`、焦点 `#91caff`），圆角 10/16、侧栏 208、基线 `clamp(20px, 2.4vw, 40px)`。导航图标默认次文、仅当前项珊瑚且加 `--selected` 底与 2.2 描边；`library-categories`／`workspace-tabs` 从"分段"改为无底托索引（当前项 22×3px 珊瑚短线，`workspace-tabs` 加底线）；库页 `page-heading` 改三列网格（≤767 两列、分类独占第二行）；搜索与筛选去描边、`results-meta` 改读数列 + 1px 分隔线；面板去外描边、嵌套面板保留 `hairline`、首个 `h2` 加底线；移动底栏/顶栏在 `prefers-reduced-transparency: no-preference` 与 `prefers-contrast: no-preference` 下才用 91% 透明 + 18px 模糊；701–960 侧栏改 108px 图标上、短名下的窄导航，分组名只留分隔线；`.button` 描边并为一行 `border: 1px solid var(--hairline)`（Astra 先写 `var(--line)` 后在下一行覆盖，本次收尾合并，计算样式不变）。
- `frontend/src/pages/Library.tsx`：分类索引进 `Header` 子节点（合集页仍跟在 `CollectionHeader` 后），链接、`aria-current`、`dir`、路由参数、挂载与滚动恢复逻辑未变。
- `frontend/src/pages/Settings.tsx`：新增 `SettingsIndex`——≤700 时折叠为「设置分类 + 当前名 + ChevronDown」按钮（`aria-expanded`/`aria-controls`，44px 高），Esc 收起并把焦点还给按钮，带修饰键的点击不收起；≥701 仍是原来的分类索引，桌面（≥1041）吸顶。授权门禁 `canManage` 与旧 `tab=maintenance` 分支不变。
- `frontend/src/features/settings/migration.css`、`frontend/src/features/scrape/scrape.css`：设置分类去外框、当前项 `--surface` 底与 icon 珊瑚；FFmpeg 摘要合为一组（桌面三列带竖线、≤599 两列标签/值）；任务队列去面板底改为分隔行列表，指标底色改 `--surface`。
- `frontend/tests/ui304.browser.mjs`：`argv[3] === '305'` 走五档全量矩阵；新增首屏空间上限（库 ≥1024 `<190`、768 `<250`、≤390 `<315`；设置 ≤390 `<245`）、搜索框焦点 `outline-width: 3px`、设置折叠按钮 44px / Esc 回焦 / 链接后收起断言。无参数仍是只跑检查、不写文件。
- `docs/reports/305-ui-apple/after/`：150 张复验图（与 before 同名）。

## 真实浏览器复验

隔离环境：`frontend` 内内存 Vite 构建真实入口与完整 CSS，Chromium 独立页面，回环 origin 全部路由拦截（非本源请求阻断）、`serviceWorkers: 'block'`、`reducedMotion: 'reduce'`；只拦 API 与合成几何图，未连真实服务、未注入界面。命令 `node tests/ui304.browser.mjs after 305`（退出 0，150 组合）。

以 DOM／计算样式／尺寸／像素差取证（本次环境无法查看图片，视觉模型配额用尽，故不做主观审美结论）：

- 溢出与截字：五档 30 场景的 `document.documentElement.scrollWidth` 全部等于视口；额外 21 场景 × 5 档逐元素扫描未发现 `overflow: visible` 且 `scrollWidth > clientWidth` 的文本叶子。分类索引在 320、390、430、431、460、500、560、600、650、700、701、760、768、820、900、960、961 均单行同 `offsetTop`。
- 空间与层级：库页海报顶部 320/390/768/1024/1440 = 306/306/231/165/168；`h1` 27.9px（≤1024）／34.05px（1440）、`h2` 14px/650、正文 15px；瀑布流列数 2/2/3/4/5，海报 7:10（0.700）、圆角 10px；侧栏 768 为 108px（导航项 92×56，图标上短名下，标签 `scrollWidth === clientWidth` 无截断），1024/1440 为 208px（项 184×44）；≤700 侧栏隐藏、底栏项 62px。
- 导航与色彩：当前导航项计算色 `#ff9988` 字、`#49302f` 底、字重 650，非当前项 `#b7bac4` 图标；底栏当前图标 `stroke-width: 2.5` + 下划线；设置索引当前项 `#1c1e23` 底、珊瑚图标，其余透明 + 次文图标；库分类导航容器透明、padding 0。
- 设置紧凑：折叠按钮 320 为 296×44、390 为 366×44（`scrollWidth === clientWidth` 无截字），内容区顶部 233/213；768/1024 索引四列、内容区顶部 213；1440 索引 184px `position: sticky`、内容顶部 113。
- 焦点：105 个组合 Tab 首焦点均 `:focus-visible` 且 `outline: 3px solid rgb(145, 202, 255)`；`s-ffmpeg` ≤390 由夹具断言 Enter 展开、Tab、Esc 收起回焦、点链接后 `aria-expanded=false` 且焦点回到按钮。
- 偏好：CDP `Emulation.setEmulatedMedia` 实测 `prefers-reduced-transparency: reduce` 与 `prefers-contrast: more` 下顶栏/底栏模糊与半透明都取消（回落到 `#0c0d10`／`#15161a` 实色），`more` 下 `--muted` 变 `#e6e6ea`、`--line` 变 `#98989f`。
- 计算对比（`#f5f5f7`/`#0c0d10` 17.85、`/面板` 15.31、正文/抬升 10.77；次文/面板 8.60、/抬升 6.05、/画布 10.03；珊瑚/面板 8.07、/已选底 5.82；主按钮 `#321511`/`#ff9988` 8.12；危险/画布 11.49；焦点/抬升 6.75）。**非文字边界**：面板/画布 1.17、抬升/面板 1.42、`--line`/面板 1.80、`--hairline` 合成后/面板 1.23，低于 3:1，属材质差取向，见下方待复核项与限制。
- 配对图：before/after 各 150 张、文件名集合一致、尺寸全部等于视口（320×568、390×844、768×1024、1024×768、1440×900）。像素差>1% 的场景 148/150；仅 `film-320`（0.9%）与 `film-390`（0.5%）近乎未变；变化最大为 `library-*`（41–52%）与 `tasks-*`（35–63%）。本次仅合并一条冗余声明后再跑一次，150 张与合并前逐字节一致，证明截图与最终代码一致。

## 测试与构建

`frontend` 目录，均为实际输出：

| 命令 | 结果 |
|---|---|
| `npm run typecheck` | 通过（`tsc --noEmit` 无输出） |
| `npm test` | `tests 289 / pass 289 / fail 0` |
| `npm run build` | 成功，`app.js 371.66 kB (gzip 119.57 kB)`，写出 `javsp_web/web/assets/next/`（已忽略） |
| `npm run test:browser:ui271` | `271 + 289 browser regressions passed` |
| `node tests/ui303.browser.mjs` | 退出 0 |
| `node tests/ui304.browser.mjs`（无参数，304 只检查） | 退出 0 |
| `node tests/ui304.browser.mjs after 305` | 退出 0，30 场景 × 5 档 = 150 组合全部通过新断言并重拍 |
| 仓库根 `git diff --check` | 通过 |
| `python -m pytest tests/test_oneclick_update.py tests/test_docker_image_contract.py tests/test_retired_update_imports.py tests/test_ranking_snapshot_toggle.py tests/test_task_store.py -q` | `89 passed, 46 subtests passed`（含读取 `Settings.tsx` 的静态断言与 `/assets/next/app.css` 路由断言） |

## 截图索引

`docs/reports/305-ui-apple/before/<场景>-<宽度>.png` ↔ `after/<场景>-<宽度>.png`，宽度 320/390/768/1024/1440，场景 30 个：`login`、`library`、`search`、`empty`、`loading`、`error`、`collection`、`series`、`only`、`film`、`discover`、`subscriptions`、`image`、`work`、`tasks`、`detail`、`health`、`presets`、`sources`、`bridge`、`downloads`、`assistant`、`s-media`、`s-collection`、`s-ffmpeg`、`s-image-search`、`s-memory-monitor`、`s-account`、`s-plugins`、`s-system-update`。`before` 为 `d5fc9022` 的基线，未覆盖；`after` 由最终代码重拍。

## 保留的功能与回归

库分类链接与 URL 参数、合集分组页、`aria-current`、列表挂载/滚动恢复（`library-position.ts` 逻辑未动）；设置全部分类链接、旧 `tab=` 重定向、`canManage` 门禁与维护页说明；任务队列筛选、指标切换、任务行与批量操作；下载表、预设、来源、桥接、助手面板均只改外层样式。单测 289、271/289、303、304、305 与静态测试全部通过，未改动或跳过任何既有断言；`ui304.browser.mjs` 只增加 305 分支断言。

## 仍待 Astra 短复核的主观视觉项

本次无法读图，以下需人工看配对图后拍板（均已给出确定数值）：

1. 按钮去掉可见描边后（`--hairline`），控件与面板只靠填充差区分（抬升/面板 1.42:1）；尤其 `.account .button` 与筛选栏「刷新」现在是透明无框文字，是否仍一眼可点。
2. 当前导航项同时用珊瑚字 + `--selected` 底 + 字重 650 + 文字下划线四种信号；下划线是否多余（底栏与侧栏/抽屉都有）。
3. 库页分类索引 15px（手机 13px）无底托，与标题、与右侧「整理影片」的 24px 间距是否平衡；`workspace-tabs` 的 ::after 短线叠在容器底线上是否显得双线。
4. 库页搜索框用 `--surface` 且无描边，而其他页面输入框是 `--field` + `--line`；是否是想要的同一基线观感。
5. 设置桌面当前项底为 `--surface`（对画布 1.17:1），只靠文字/图标色区分；768 的四列索引与 1440 的 184px 吸顶列是否都清晰。
6. 768 窄导航用 `font-size: 0` 隐藏分组名（"浏览/管理"）只留分隔线，是否接受；品牌改为图标在上、`JavSP` 在下。
7. `results-meta::after` 1px 全宽横线（对画布 2.09:1）的视觉重量；面板统一去外描边、仅嵌套面板留 `hairline` 的层次是否够。
8. 登录页去掉卡片底、只留一条 1px 顶线，是否仍读作"卡片"。
9. 响应式中间宽度（431–767）未留图，只做了 DOM 断言。

## 限制与其他发现

- 未做真机、Safari/Firefox、系统字号放大、读屏、弹窗与权限组合、真实数据/长标题、后端联调、同步/下载/更新；未推送、未部署、未触碰生产或真实数据。
- 本次未发现 Astra 改动引入的明确缺陷（溢出、截字、焦点、对比、五档阈值、折叠交互全部达标）。发现但**未改**的既有问题（`e87bdeca` 之前就有，不在本次方案范围）：移动端部分组件按钮低于 44px——`detail` 的封面编辑分段按钮 25px、任务记录行 38px；`film` 的预览/合集操作 38px；`state` 内「重试/刷新页面/配置下载器」38px；桥接标题操作 42px（`fnos.css`）；`film-actresses` 内联链接 38×16（文本链接）。是否统一提到 44px 涉及各功能模块密度取舍，留给后续决定。
- 非文字边界对比（面板/画布 1.17、抬升/面板 1.42、`--line` 1.80、`--hairline` 1.23）低于 WCAG 1.4.11 的 3:1；`prefers-contrast: more` 只提高文字与线条，不改填充。属材质分层取向，未在真机或高对比用户环境验证。
