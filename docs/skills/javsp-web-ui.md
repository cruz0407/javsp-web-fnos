# JavSP WEB UI skill（项目内规范）

> 用途：改本项目前端 UI（`index.html` / `app.js` / `overrides.css` / `fnos-bridge.html`）时的执行规范与检查清单。AI 代理与人类都按它做。

## 设计 token（只能用这些，禁止硬编码颜色）

定义在 `javsp_web/web/assets/theme.css` 的 `:root`（light）与 `:root[data-theme="dark"]`：
- 背景/表面：`--bg`、`--surface`、`--surface-subtle`、`--surface-muted`、`--surface-hover`
- 文字：`--text`、`--text-body`、`--text-secondary`、`--text-muted`、`--text-faint`
- 边框：`--border`、`--border-soft`、`--border-strong`、`--control-border`
- 强调：`--accent`、`--accent-hover`、`--accent-soft`、`--accent-border-soft`、`--accent-ink`
- 状态：`--danger`/`--danger-soft`、`--success`/`--success-soft`、`--warning`/`--warning-soft`
- 代码：`--code-bg`、`--code-text`、`--code-border`

规则：
1. 新样式一律 `var(--token)`；不写 `#fff`/`rgba(0,0,0,.x)` 等固定色。
2. 深色适配靠变量复用，不写额外 `.dark` 选择器。
3. 固定值只允许结构尺寸、圆角、过渡时长。

## 组件复用（优先现有类）

- 卡片：`.panel` / `.panel-heading` / `.muted`
- 按钮：`.button primary|secondary|danger` / `.icon-button`
- 表单：`.stack` / `label` / `.form-actions` / `.field-hint` / `.check-label`
- 对话框：`<dialog class="app-dialog">` + `.dialog-heading` / `.dialog-actions`，关闭用 `data-dialog-close`
- 主题切换：`.theme-toggle` + `.theme-icon` svg，写 `localStorage['javsp-web.theme']` 并设置 `document.documentElement.dataset.theme`
- 路径：`.path-field` / `.path-recent-chips` / `.path-chip` / `.path-browser-*`（`overrides.css` 末尾）

## 交互契约

- 对话框 Esc 关闭（原生 dialog 自带）；列表支持 ↑↓ 移动、Enter 确认、Backspace 返回。
- 异步区域三态齐全：加载 / 空 / 错误（错误用 `.form-error` 或 `--danger`）。
- 列表行 hover 高亮；选中用 `--accent-soft` + `--accent-border-soft`。
- 窄屏（≤640px）纵向排列，次要信息可隐藏，禁止横向溢出。

## 文件约定

- 结构 → `index.html`（独立页 → `fnos-bridge.html`）
- 行为/渲染 → `app.js` 就近函数；不引入框架/构建步骤
- 样式 → 追加到 `overrides.css` 末尾
- 后端 → `javsp_web/*_api.py` + 业务模块，鉴权统一 `Depends(current_user)`

## 检查清单

1. `node --check javsp_web/web/assets/app.js` 通过。
2. `.venv/bin/python -m unittest tests.test_ui_scrape_panel` 通过（新增元素补断言）。
3. 白天/暗黑两套主题都看过：对比度、边框、输入框、日志区。
4. 键盘可用：Tab / Esc / ↑↓ / Enter。
5. 加载、空、错误状态都有文案。
6. 无新增硬编码颜色；类名带功能前缀。
7. 640px 以下不横向溢出。
