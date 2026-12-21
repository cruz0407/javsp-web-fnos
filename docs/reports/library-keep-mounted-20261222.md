# 影片库详情覆盖：消除返回黑闪并保留已加载瀑布流

- 基线：`main` `79f1cccef5e12886c4a21fb07d294839d525b08d`（javsp-web-fnos 新工作区，本地合成夹具）
- 本地改动差异 SHA-256（`git diff | sha256sum`）：`028ddfd74a745984e746c721de2c67680274a7a521076dfe5f3190c464aa42b6`
- 新浏览器用例 SHA-256：`d3ba6d283c388866703067cb2b778b68ee6cc501a20a513e3e3892464e9522ab`
- HAR 仅作只读计数参考，未把其中的原文、媒体标题或真实 ID 写入代码或本报告。

## 复现与根因（修改前）

真实 Chromium + 60 部合成夹具（含详情附加记录时总数为 61 条），CDP `Page.startScreencast` 逐帧采集：

- 基线返回详情时，`Library` 路由卸载重挂：`LibraryResults` 的 `useId()` 变化且 `gcTime: 0`，先画 10 个 `.poster-skeleton` 占位帧，再回到列表顶部，再逐页重取 overview 并恢复位置。桌面基线画面在 297ms 才回到已加载瀑布流；其中占位帧与参考图最小平均绝对误差 28.85，顶部帧偏差 37.61。
- 基线每次返回都重取整页 overview（桌面/移动各 4 个 `/api/tasks?view=overview` 请求，按已加载 48 部计算）；HAR 中 8 页场景对应约 8 个请求。
- 详情页本身是深色 `#232222`/`#262324` 全屏背景，页面卸载后没有内容锚点，因此占位帧/顶部跳帧在视觉上表现为极短黑闪与空白占位。

## 实现

- `frontend/src/main.tsx`
  - 新增 `LibraryStack`（pathless 路由同时包住 `library` 与 `film/:id`）：从列表进入详情时保留并隐藏 `Library`，详情作为同一 `main` 下的覆盖路由；离开该路由对、直达详情、刷新后回退仍按原逻辑挂载/回退 `#/library`。
  - 固定列表的 router location（筛选、搜索、排序、history key），详情期间列表继续读取自己的入口；不同 history key/筛选变化会重建列表，不套旧位置。
  - 预取 film 路由 chunk，详情首次进入不因 Suspense 替换列表；`Layout` 滚动重置改为 layout effect，并让列表与详情的滚动恢复由列表栈负责。
- `frontend/src/pages/Library.tsx`
  - 接受固定 location 与 `active`；进入详情前用渲染阶段读到的 scrollY 与卡片绝对文档偏移记录锚点，避免较短详情页先钳制滚动位置。
  - 返回时在同一次 layout 提交内按锚点恢复滚动（先于绘制），保留已加载页数、卡片 DOM 与 `<img>` 元素；返回同一历史入口不重建结果组件。
- `frontend/src/pages/LibraryResults.tsx`、`frontend/src/Masonry.tsx`
  - 隐藏时暂停 tail `IntersectionObserver`、恢复观察器与 Masonry 的 Resize/Mutation 观察器，并停止加载更多与动画；重新显示时先按当前宽度重排 packed 布局再恢复锚点（窗口尺寸变化场景）。
  - 隐藏时关闭 `refetchOnReconnect`，避免后台重连重取。
- `frontend/src/style.css`、`frontend/src/main.tsx`
  - 隐藏列表容器使用 `data-paused="true"`（`visibility: hidden; max-height: 0; overflow: hidden`），保持 packed masonry 几何但让文档高度不膨胀；叠加 `inert` 与 `aria-hidden`，暂停子树动画/过渡，禁止键盘焦点。
  - 离开 library/film 对时容器卸载，观察器、待执行帧与 DOM 一并释放。
- `tests/next_library_keep_mounted_browser.cjs`：桌面/移动逐帧、DOM 节点身份、请求计数、滚动锚点、多次返回（固定按钮与浏览器后退）、详情滚动、灯箱、隐藏期间静默、窗口缩放、筛选/搜索、直达详情、退出释放、CDP 指标与 tracing 记录；`frontend/package.json` 增加 `test:browser:keep-mounted`。

## 修改前后对比（本地合成夹具，桌面 1440x900 / 移动 390x844）

完整结果在本地 JSON（`KEEP_MOUNTED_REPORT` 生成）；核心数字：

| 指标 | 基线桌面 | 修改后桌面 | 基线移动 | 修改后移动 |
|---|---|---|---|---|
| 已加载卡片 | 48 | 36 | 48 | 36 |
| 返回 overview 请求 | 4 | 0 | 4 | 0 |
| 返回封面请求 | 0 | 0 | 0 | 0 |
| 返回后首帧到已加载瀑布流 | 297ms | 87ms | 241ms | 62ms |
| 返回帧 | 17 | 12 | 16 | 11 |
| 返回帧与详情/已加载库最大偏差 | 37.61 | 0.68 | 45.24 | 1.50 |
| 占位/顶部跳帧 | 有（偏差 28.85/37.61） | 无 | 有（偏差 45.24） | 无 |
| trace `Layout` 次数 | 11 | 2 | 10 | 2 |
| trace `ImageDecodeTask` | 92 | 71 | 50 | 27 |
| 隐藏期 DOM 节点数（前→隐藏时） | — | 5924→6203 | — | 5638→5915 |
| 隐藏期 JSHeap（前→隐藏时→返回） | — | 9.97MB→11.23MB→9.62MB | — | 10.65MB→9.67MB→10.57MB |

- 修改后返回期间每一帧都只匹配“已就绪详情”或“已恢复瀑布流”（桌面最大 0.68、移动 1.50），没有骨架/空白/顶部跳帧；进入详情的帧同样无纯黑或低方差空帧（修改后进入帧最小标准差：桌面 40、移动 19.8）。
- 连续 3 次返回（固定返回按钮 + 浏览器后退 + 固定按钮）、详情滚动后返回、灯箱关闭后返回、窗口缩放隐藏后再返回，均保持滚动 `y=900`/目标卡片偏移（桌面 137，移动 392）、已加载页数不变、卡片与图片节点身份不变；离开列表到刮削页后 `.library-view` 卸载；直达详情回退 `#/library` 顶部正常。
- 图片解码说明：隐藏/静止期间 trace 为 0 次解码；返回绘制时 Chromium 仍会对重新进入视口的图片执行 `ImageDecodeTask`（同页普通滚动 36 张也会触发约 97 次），因此“重复解码”未被完全消除，但已无网络图片请求、无 DOM 重建，解码量低于基线同场景；这是 headless Chromium 绘制缓存行为，真实 GPU 桌面浏览器未验。

## 验证命令与结果

在 `rasbora` 工作区：

- `cd frontend && npm run typecheck`：通过
- `cd frontend && npm test`：213 通过 / 0 失败
- `cd frontend && npm run build`：通过
- `PYTHON=python node tests/next_library_keep_mounted_browser.cjs`：通过（桌面、移动；含逐帧、请求、DOM、锚点、缩放、筛选/搜索、直达详情、释放）
- `PYTHON=python node tests/next_library_detail_return_browser.cjs`：通过
- `PYTHON=python node tests/next_library_restore_browser.cjs`：通过（含刷新恢复）
- `PYTHON=python node tests/next_film_detail_browser.cjs`：通过
- `PYTHON=python node tests/next_film_detail_p0_browser.cjs`：通过
- `PYTHON=python node tests/next_preview_browser.cjs`：通过（路由、搜索/排序/筛选、分页、图搜、工作台等）

未通过/未验项：

- `tests/next_film_first_open_browser.cjs`：失败（详情链接定位到“午夜信号（另一版本）”而非预期标题）；已在基线构建复跑，同样失败，属基线既有问题。
- `tests/next_library_missing_covers_browser.cjs`：失败（等待“仅海报”卡片超时）；已在基线构建复跑，同样失败，属基线既有问题。
- `tests/next_library_copy_browser.cjs`：失败于 `getByRole('alert')` 严格模式匹配到两个既有 alert（翻译失败与飞牛封面状态）；未针对基线复跑，从定位器冲突看与本次改动无关。
- 未验证：真实 FNOS/NAS/真实影片库、Safari/Firefox、真实 GPU 解码缓存与长时间隐藏后的内存淘汰策略、屏幕阅读器实际朗读；本地夹具实际记录数为 61（60 部预设 + 既有附加记录）。