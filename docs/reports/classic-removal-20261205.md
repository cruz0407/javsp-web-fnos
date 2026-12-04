# 经典前端退役记录（2026-12-05）

## 删除边界

- 删除经典入口 `/classic` 的应用内容：`javsp_web/web/index.html`、`partials/fnos-bridge.html` 以及 `javsp_web/web/assets/` 下经典专用 JS/CSS。
- 删除只验证经典 DOM/脚本的 Node 测试、`scripts/build_demo.py`、`docs/demo*` 和文档演示站专用静态资源。
- 保留 `/login`、`/next`、`/`、React 静态资源、logo、共享头像资源、全部 FastAPI 路由、认证、任务、下载、AI、飞书/飞牛、路径选择器、媒体与扩展 API，以及 `/google-browser` noVNC。
- 保留 Dockerfile、PyInstaller spec 的 `javsp_web/web` 打包路径；新版静态资源仍由 `npm --prefix frontend run build` 生成。

## 旧地址兼容

- `/classic` 返回轻量跳转页，不加载旧 DOM；`#overview`、`#scrape`、`#tasks`、`#settings`、`#fnos-bridge`、`#film/<id>`、`#task/<id>` 等映射到新版对应 HashRouter 页面，查询参数保留。
- `/index.html` 307 到 `/`；根路径、`/next` 和旧 Hash 路径由新版路由承接。
- 新版移除所有“经典版”链接；`/settings?tab=maintenance` 提示维护页已退役，不再链接旧入口。

## 影响与未迁移项

- 随经典 UI 退役：网页软件更新/体验计划、全局 `config.yml` 编辑、人工浏览器验证窗口、主题切换、经典封面/详情操作入口。对应后端 API 仍保留，供新版或兼容调用。
- 旧 Hash 中没有对应新版功能的自定义页面落到影片库；不再提供经典 DOM 级兜底。
- 文档演示站退役，官网保留教程、安装和文档页面；历史报告中的经典截图仅作审计记录。

## 验证

- 前端 `typecheck`、29 项单测、Vite build。
- 批量重试、隐私模式、FNOS、路径选择器、工作台/预设、下载/AI、`next_switch`、`next_preview` 在桌面 1440×900 与窄屏 390×844 通过；旧 Hash、`/classic`、`/index.html` 与 `/login` 单独回归。
- 后端项目测试：721 通过、5 跳过、4 个既有失败（在基线 59d23d3 同样失败，均为 vendor/网络与既有夹具问题）；同 SHA Docker Actions 以最终提交为准。
- 本机未安装 PyInstaller，无法执行 spec 实跑；已确认 spec 仍指向 `javsp_web/web`，构建前必须先运行前端 build。该限制在交付报告标注。
