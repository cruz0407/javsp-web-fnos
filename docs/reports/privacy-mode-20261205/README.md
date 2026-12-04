# 新版隐私模式（Lane B）

基线：`origin/main` `59d23d3`。分支：`cruz0407/javsp-privacy-mode`。

## 经典实现对照

经典版只模糊图片，不遮盖标题、番号、状态、错误或操作文案：

| 可见面 | 经典选择器 | 效果 |
| --- | --- | --- |
| 媒体库封面 | `.lc-film-cover` / `.lc-poster` / `.lc-diagonal` | `blur(18px) scale(1.12)` |
| 详情封面 | `.detail-poster` | `blur(18px) scale(1.08)` |
| 详情剧照 | `.detail-fanart-grid img` | `blur(18px)` |
| 详情背景 | `.lc-film-backdrop img` | `blur(40px) brightness(.3)` |
| 剧照查看器 | `.stills-image` | `blur(22px) scale(1.02)` |
| 库页背景 | `.lc-backdrop img` | `blur(5cqw) brightness(.4)` |

- 存储：`localStorage['javsp-web.privacy-mode']`，值为 `'1'` / `'0'`。
- 应用方式：`html[data-privacy-mode="1"]`，`index.html` 内的早到脚本在首屏前恢复，避免闪烁。
- 开关：库工具栏 `#privacy-mode`；切换只写 dataset 与 localStorage，刷新保持。

## 新版实现

- `frontend/src/privacy.tsx`：复用同一 localStorage key 和 `html[data-privacy-mode]` 约定；`useSyncExternalStore` 让同一页面的多个开关实例同步，并监听 `storage` 事件吸收其它标签页/经典版的修改。
- 开关位置：桌面侧栏账号区、移动端抽屉账号区（同一组件）、移动端顶栏紧凑开关。
- `javsp_web/web/next.html`：加入与经典版相同的首屏恢复脚本。
- `frontend/src/style.css`：仅选择图片元素，保持文本、状态、错误与按钮可读。
  - `.poster-card img`（库、榜单、订阅、图搜结果）`blur(18px)`，封面容器 `overflow: hidden`，封面 `scale(1.06)`。
  - `.library-category-card img` `blur(18px)`。
  - `.film-artwork > img` `blur(18px) scale(1.08)`。
  - `.film-backdrop img` `blur(40px) brightness(.3)`。
  - `.still img` `blur(18px)`；`.lightbox img` `blur(22px)`。
  - `.image-preview img`（图搜待查询图片）`blur(14px)`。
  - 任务列表、日志、结果、状态徽章、错误提示不带任何过滤。

无新增依赖、服务端配置、密钥或后端语义变更；经典 UI 未删除或修改。

## 验证

隔离夹具 `scripts/next_preview.py`（非本地开发预览），视口 1440×900 与 390×844：

- `cd frontend && npm run typecheck`：通过。
- `cd frontend && npm test`：26 项通过。
- `cd frontend && npm run build`：成功，产物写入 `javsp_web/web/assets/next/`（gitignore）。
- `PYTHON=python NEXT_PRIVACY_SCREENSHOTS=docs/reports/privacy-mode-20261205 node ../tests/next_privacy_browser.cjs`：通过。
  - 开/关、刷新持久化、localStorage 与 dataset。
  - 库封面、榜单、女优分类封面、详情封面、背景、剧照、剧照放大、图搜预览均被模糊。
  - 文本与任务状态保持可读；任务页无任何过滤。
  - 新版开启后经典版读取同一偏好并模糊 `.lc-film-cover img`；在经典版关闭后新版恢复。
  - 每张截图前断言 `documentElement.scrollWidth === viewport.width`，无横向溢出。
- `PYTHON=python npm run test:browser`：既有新版浏览器套件桌面/移动全部通过。

注：本机环境变量 `PYTHON` 指向无效解释器，运行时显式覆盖为 `PYTHON=python`。

## 截图

`docs/reports/privacy-mode-20261205/`

- 桌面：`desktop-library-privacy.png`、`desktop-library-normal.png`、`desktop-discover-privacy.png`、
  `desktop-library-categories-privacy.png`、`desktop-film-privacy.png`、`desktop-film-privacy-lightbox.png`、
  `desktop-image-search-privacy.png`、`desktop-workbench-privacy.png`、`desktop-classic-privacy.png`。
- 移动端：`mobile-library-privacy.png`、`mobile-library-normal.png`、`mobile-film-privacy.png`、
  `mobile-drawer-privacy.png`。

## 共享接入需求

整合人需要带入以下共享文件的最小改动：

- `frontend/src/main.tsx`：引入 `PrivacyToggle`，在侧栏/抽屉账号区与移动端顶栏各渲染一次。
- `javsp_web/web/next.html`：首屏隐私恢复脚本。
- 新增 `frontend/src/privacy.tsx`、`frontend/src/style.css` 中的开关与遮盖规则、`tests/next_privacy_browser.cjs`。

## 未验证 / 限制

- 仅用 Chromium（Playwright）验证；Firefox、Safari、真实移动设备未测。
- 开关标签颜色使用 `:has()`；开关本身的功能与遮盖不依赖它。
- 经典版不会实时响应其它标签页的 storage 事件，仍需刷新；这是既有行为，未改动。
- 未运行生产 Docker 构建、后端测试或真实媒体库；任务范围限定为前端可见面。
