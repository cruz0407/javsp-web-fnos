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
