# 影片预览交互修正（#136）

- 基线 `63f6d98`（main），工作分支 `fix/film-preview-ux`；只改前端交互与样式，未改预览生成、状态契约或后端。
- 默认「适应」：按容器同时约束宽高，整张拼图完整可见；预览卡 `overflow: hidden`，不再出现内层滚动条，卡片高度固定（桌面 64vh/620px 上限，窄屏 56vh/520px，任务弹窗紧凑卡 48vh/420px）。
- 倍率含义改为相对适应尺寸：`适应 → 125% → 150% → 200% → 250% → 300% → 400%`，不再把图片原始像素当 100%。操作栏固定在预览卡底部，顺序为缩小 / 倍率 / 放大 / 重置。
- 滚轮以指针位置为中心缩放；双击在适应与 200% 间切换；键盘 `+`/`-`/`0` 仍可用。放大后才启用拖动，边界按实际渲染尺寸收敛；触控支持单指拖动与双指缩放，交互区 `touch-action: none`，不带动页面滚动。
- 重新生成放在标题栏次要位置，提交时显示「正在提交…」并旋转图标；抽帧中、未生成、失败、图片加载失败状态与隐私模糊保持不变。抽帧中使用与完成态同高的占位卡，避免完成后布局跳动。

## 截图（1440×900 / 390×844）

- 桌面：[默认适应（1440×900）](desktop-film-preview-fit.png) · [整页上下文](desktop-film-preview-fit-page.png) · [125% 拖动](desktop-film-preview-zoom.png) · [隐私模糊](desktop-film-preview-privacy.png)
- 桌面任务详情：[完成](desktop-task-preview-ready.png) · [抽帧中](desktop-task-preview-running.png) · [失败重试](desktop-task-preview-failed.png)
- 手机：[默认适应（390×844）](mobile-film-preview-fit.png) · [整页上下文](mobile-film-preview-fit-page.png) · [125% 拖动](mobile-film-preview-zoom.png) · [隐私模糊](mobile-film-preview-privacy.png)
- 手机状态：[未生成](mobile-film-preview-missing.png) · [抽帧中](mobile-film-preview-progress.png) · [完成](mobile-film-preview-ready.png) · [失败](mobile-film-preview-failed.png)
- 手机任务详情：[抽帧中](mobile-task-preview-running.png) · [完成](mobile-task-preview-ready.png) · [失败重试](mobile-task-preview-failed.png)
- 真实后端联调截图：[目录](real/)
- 尺寸/倍率/边界数据：[measurements.json](measurements.json)

## 验证

```sh
cd frontend && npm run typecheck && npm test && npm run build
PYTHON=python node tests/next_film_preview_browser.cjs       # 状态、轮询、适配、缩放拖动、滚轮/双指、隐私、布局
PYTHON=python node tests/next_film_preview_real_browser.cjs  # 真实视频抽帧与真实端点
PYTHON=python node tests/next_film_detail_browser.cjs
PYTHON=python node tests/next_film_stills_browser.cjs
PYTHON=python node tests/next_workbench_split_browser.cjs
PYTHON=python node tests/next_fc2_stills_browser.cjs
python -m pytest -q tests/test_local_preview.py
```

浏览器用例在桌面与窄屏都断言：默认完整可见且无内层滚动条、倍率为「适应」、操作栏顺序与禁用态、适应态拖动无效、125% 后边界、滚轮指针中心与页面不滚动、双击切换、手机双指缩放、加载中/失败/隐私状态。

## 未验证

- 生产部署未执行；真实 NAS、反向代理和真实影片库未在本轮重新验证。
- 真实摄像机多点触控未验证，双指缩放使用 Chromium CDP 合成触摸事件回归。
