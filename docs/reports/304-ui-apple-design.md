## Design review · JavSP Web 304

### Summary

基线 `5b062345a1f1732b5880d535ad476fbb82d3bd64`（fetch 后与 origin/main 相同）。React 媒体管理工具，首屏任务是从海报认出影片，再按需整理、检查任务与管理服务。基线 **Needs work**：筛选、设置与命令都像一排同权按钮，画布、卡片、输入框层层描边，手机命中区域偏小。选择 Apple 媒体库方向而非只调颜色或复制原生界面：由独立海报和下方片名组成画廊，导航退后，珊瑚标出当前位置和主操作。

### Improvements

- **High · 移动操作与键盘。** 事实：390 基线菜单 42、搜索提交 36、设置分类 38、发现分段 32 px 短边。`accessibility.md › Mobility`、`buttons.md › Best practices`：“Make buttons easy for people to use.” 这是密集操作的风险，不能把低于推荐值直接说成低于最低值。改为菜单、搜索提交、筛选、分段、设置、任务刷新/搜索/选择标签、详情返回至少 44；底栏 55 → 62，登录 46。390/320 由 DOM 的 `min(offsetWidth,offsetHeight)` 抽查，覆盖范围见测试选择器，不代表每个编辑器或原生复选框都达标。搜索组整体 focus-within，键盘焦点从 2 px 珊瑚改为 3 px 浅蓝；Tab 跳转入口与菜单 Esc 有浏览器断言，固定栏预留滚动间距。
- **High · 一级与二级导航。** 判断：原八个同权入口、孤立的分类按钮与命令相似。`layout.md › Visual hierarchy`：“Group related items to clearly express related information or functions.” 侧栏/抽屉按浏览、媒体管理、工具与设置分区；保持权限、预加载和顺序。`tab-bars.md › Best practices`：“Use a tab bar to support navigation, not to provide actions.” 手机底栏仍是四个目的地，未加入假操作。设置 1040 以上改用内嵌分类列，以下四列、520 以下两列，365 以下省图标留文字。
- **Medium · 字阶、色彩与材质。** 判断：过去面板、输入和片卡都有相近实线。`typography.md › Conveying hierarchy`、`branding.md › Best practices`：“Apply your app’s accent color judiciously.” 保留 Inter、中文系统字体和 Lucide，Apple 系统优先本地系统字体。控件/面板/对话框分别 11/18/24，状态标签 5，分段外 14 内 10，选中仍有底线或侧线与字重。去海报外框、减弱面板边缘、片名不压图。顶底栏实色，只有已有对话框背景保留轻模糊，减少透明度时取消它和影片背景虚化图层。`motion.md › Best practices`：“Make motion optional.” 减少动态时停用动画、过渡和海报上移，不靠旋转单独表示加载。
- **Medium · 表单、数据和状态。** `searching.md › Best practices`：“Clearly display the current scope of a search.” 影片搜索始终在分类下，输入和提交共用底面；在 768 和手机搜索独占行，排序、合集与刷新同排。任务指标合为可选读数组，任务按分隔行，下载表头换深色底、鼠标与焦点定位行。`feedback.md › Best practices`：“Make sure all feedback is accessible.” 空态和失败不再套满宽卡，放大不同形状的图标；保留原有 status/alert、失败原因和重试、骨架及加载文字，停动画仍可区分。`accessibility.md › Vision`：“Convey information with more than color alone.”

### Craft notes · 设计与验证计划

1. 在 `frontend/tests/ui304.browser.mjs` 用 Vite 内存构建、Chromium 拦截夹具复现基线；先辨别错误边界、分组页、搜索、加载和错误，再对照手机目标短边与横向溢出。
2. `frontend/src/style.css` 定义深色角色：画布 #121214、分组 #222225、正文 #f5f5f7、辅助 #bcbcc4、珊瑚 #ff9685、危险 #ffb4b1。沿用系统中文和 Inter，标题 28–34，分组标题 18，正文 14–15，次要 12–13 CSS px，读数等宽数字；不新增进场动画。先让焦点可见、缩减动效、扩大操作区，再完成层级。
3. `main.tsx` 分区组织一级入口；`pages/Settings.tsx` 将长分类与表单分开。共享控件、搜索与分段、任务与状态采用不同层级。保留 303 的分隔行、窄屏单行分类、原生输入与瀑布流排布；去掉海报外框，不做无关的仪表卡。
4. 重新构建，按相同名称复拍；对照所有图片并核查边界和浏览器断言，运行单测、类型、构建和 271/289/303 回归，记录例外。

```text
常规  [JavSP | 影片库                   整理影片]   紧凑 [菜单 JavSP 隐私]
      [浏览  | 分类分段                         ]        [影片库    整理]
      [管理  | 搜索           合集 排序 刷新    ]        [分类 / 搜索   ]
      [账户  | 封面  封面  封面  封面  封面     ]        [筛选与刷新    ]
                                                         [封面    封面  ]
                                                         [四个主入口    ]
```

### What works

保留 [303 的 25 项记录](303-ui-design-audit.md) 的意图，而非冻结旧尺寸：有区分的圆角、间距与仅必要的圆形控件（1–7）、无数据时收起空列、筛选和流程按宽度适配、操作与状态分层（8–14）、等宽数字与加载文字、无发光、空态不过度嵌套、分隔行、弱阴影和非颜色选中标记（15–21）、媒体瀑布流、真实路由和内容、品牌和原生文件控件（22–25）。不增加产品操作，未改接口、授权逻辑或路由。

### Platform notes

使用 `dickwu/apple-design-skill`，在仓库外 `git clone --depth 1`，版本 `1a49b2289d23e34be196334786c8d176827586a5`。先读 `SKILL.md`，再按 Review → Improvement；如下是本次查阅的章节索引，每组复用基础资料、按主题节选，不把审美判断归给 Apple。`references/hig/` 下按文件名列出：

- 基础：`accessibility.md › Vision`、`accessibility.md › Mobility`、`layout.md › Adaptability`、`typography.md › Ensuring legibility`、`color.md › Inclusive color`、`designing-for-ios.md › Best practices`、`designing-for-macos.md › Best practices`；另有 `references/cross-platform.md › Conventions to check`。
- 导航：`sidebars.md › Best practices`、`toolbars.md › Best practices`、`tab-bars.md › Best practices`、`menus.md › Labels`、`buttons.md › Best practices`。表单与结果：`entering-data.md › Best practices`、`text-fields.md › Best practices`、`lists-and-tables.md › Best practices`、`settings.md › Best practices`、`searching.md › Best practices`。
- 状态：`loading.md › Best practices`、`feedback.md › Best practices`、`writing.md › Getting started`、`motion.md › Best practices`。品牌：`design-principles.md › Flexibility`、`design-principles.md › Craft`、`branding.md › Best practices`、`icons.md › Best practices`、`dark-mode.md › Best practices`、`liquid-glass.md › The two layers`（技能整理）。
- Web：`references/tokens.md › Contrast, hit regions, and control sizes`、`references/web-build.md › Verify`、`references/code-audit.md › Liquid Glass in code`、`references/code-audit.md › Touch on a Mac in code`。`frontend/src/main.tsx:212` 悬停仅预取且焦点同样预取，点击仍导航；`frontend/src/style.css:420,546–551` 对话框背景及偏好处理。检索未发现 Apple Pay 入口。不模拟原生窗口、菜单栏、设备折叠规则或 SF Symbols；保留深色单主题，不宣称浅色、原生 Dynamic Type 或完整 HIG 合规。技能引述的移动默认 44 pt、最小 28 pt 是原生值；本案以 44 CSS px 作设计目标，不是物理等价。字号、圆角、色值为项目判断。

### 计算证据

在技能目录运行 `node scripts/contrast.mjs assets/apple-style.css --tokens references/tokens.md`，27 行对照通过，仅为参考表自检；未引入其 CSS。项目逐对用 `node scripts/contrast.mjs --fg '#…' --bg '#…'` 计算，采用技能建议的正文 4.5:1 线，不用截图估色。

|用途|前景 / 背景|比值|
|---|---|---:|
|正文 / 画布、面板|`#f5f5f7` / `#121214`、`#222225`|17.18、14.57|
|辅助 / 面板、输入、抬升面|`#bcbcc4` / `#222225`、`#2c2c30`、`#38383d`|8.41、7.37、6.18|
|主按钮|`#321511` / `#ff9685`|7.96|
|搜索、已选任务|`#ff9685` / `#2c2c30`、`#49302f`|6.59、5.70|
|影片库错误 / 画布|`#ffb4b1` / `#121214`|11.06|
|焦点 / 抬升面|`#91caff` / `#38383d`|6.72|

这些是指定实色对，不是所有禁用态、封面叠字、半透明材质或第三方插件逐像素验证。增加对比度时提高辅助字和线条明度，未在真机验证该偏好。

### 截图索引与实际复验

[before](304-ui-apple/before/) ↔ [after](304-ui-apple/after/)，文件名 `<场景>-<宽度>.png`。每行列出的每个场景都有 **1440×900、768×1024、390×844**；★ 另有 **1024×768、320×568**。共 100 对原始 PNG，约 12 MiB，已逐对核对名称、解码与尺寸。每组在本地按同名截图左右并排查看缩略图，另读重点原图；最后复拍与前轮做像素差异筛选，对变化项重新查看。不是逐个像素的人工验收。

|场景前缀|真实路由或状态|观察与复验判断|
|---|---|---|
|`login`|未登录访问影片库|品牌图居中，登录标题不再与重复字标并列，输入两行。|
|`library`★、`search`、`only`|`#/library`、关键词、仅合集|桌面五列、768 三列、手机两列；320 仍一行五分类，修正下拉文字贴边。|
|`empty`、`loading`、`error`|空列表、挂起请求、受控 400|引导、骨架和重试区分清楚，手机仍可返回导航。|
|`collection`、`series`、`film`|按演员/系列分组、`#/film/demo`|分组标题突出；详情全宽主图、独立缩略图和圆形返回保留。|
|`discover`、`subscriptions`、`image`|`#/discover`、`#/subscriptions`、`#/image-search`|周期、订阅表单与空结果分层；图搜有就绪索引和文件输入。|
|`work`★、`tasks`、`detail`、`health`|`#/scrape`、`#/tasks` 定位任务区、`#/task/demo`、`#/health`|桌面双栏，手机任务筛选 3×2，分页在底栏以上；修正面板扩大把 1440 流程挤成纵列，768 仍纵排。健康摘要独立一组。|
|`presets`、`sources`、`bridge`、`downloads`★、`assistant`|`#/presets`、`#/crawlers`、`#/fnos-bridge`、`#/downloads`、`#/ai-scrape`|无预设与无来源不占空列；未配置同步的阻断原因保留；下载表在区域内滚动、手机改列表；助手先显示接入配置。|
|`s-media`、`s-collection`、`s-ffmpeg`★、`s-image-search`|`#/settings?tab=` 后接去掉 `s-` 的值|桌面分类列和表单并列；平板品牌复原单行，视频摘要三列，手机摘要单列。|
|`s-memory-monitor`★、`s-account`、`s-plugins`、`s-system-update`|内存、账号、插件、更新标签|操作与说明分组，手机监控操作 2×2，空账号、未挂载与更新提示未被分类覆盖。|

重点对照：[桌面库前](304-ui-apple/before/library-1440.png) / [后](304-ui-apple/after/library-1440.png) · [平板工作台前](304-ui-apple/before/work-768.png) / [后](304-ui-apple/after/work-768.png) · [手机任务前](304-ui-apple/before/tasks-390.png) / [后](304-ui-apple/after/tasks-390.png) · [窄屏设置前](304-ui-apple/before/s-ffmpeg-320.png) / [后](304-ui-apple/after/s-ffmpeg-320.png)。

### 验证和边界

- `frontend` 下 `node tests/ui304.browser.mjs before` 与 `after` 各自内存构建真实入口和完整 CSS，Chromium 独立页面、回环 URL 路由全部拦截、禁用 Service Worker，非本源请求阻断。使用仓库标志、中性几何图和虚拟 API，未连接真实服务。首次发现错误边界与监控字段缺失，修正夹具后用 `git archive 5b062345` 的源码配最终夹具重拍基线；截图不是线上数据。除任务锚点外为首屏。无参数模式不写文件。
- 基线运行新移动目标断言失败；整改后 `after` 跑 30 × 5 = 150 组合，文档 `scrollWidth` 均等于视口，未触发页面异常、错误边界、undefined/NaN、目标尺寸或分类换行断言。检查 Tab 首焦点、手机菜单打开与 Esc 关闭、减少动态时片卡过渡为零。实际对照未发现需要横滚整个页面或无法到达的关键操作；长页仍要下滚，局部表格可滚动，不能据此断言所有状态都无遮挡。
- `npm test` 289/289（首轮设置外壳改变触发管理员门禁源码断言，恢复原门禁结构，未删除或修改旧测试）；`npm run typecheck`、`npm run build`、`npm run test:browser:ui271`（271 + 289）、`node tests/ui303.browser.mjs`、`node tests/ui304.browser.mjs after`、`git diff --check` 通过。
- 未验真机、Safari/Firefox、最大字号、系统读屏、所有弹窗与权限、非空真实榜单、长标题/真实图、所有旧重定向、播放/上传/修改、实际后台任务、同步、下载、模型或升级。无后端联调、生产访问、部署或推送。
