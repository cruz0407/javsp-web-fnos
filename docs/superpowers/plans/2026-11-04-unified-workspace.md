# Unified Scraping Workspace Implementation Plan

> Use superpowers:executing-plans in this session; complete the reviewed recommended design without another confirmation round, per user instruction.

**Goal:** 把创建、进度、失败处理、日志和飞牛后续状态组织成一条不跳页的日常操作链。

**Architecture:** 原生前端拆出工作区控制器；app.js 提供现有任务操作，console.js 管导航。后端增加全局状态计数，原 API 与存储兼容。

**Tech Stack:** FastAPI, SQLite, vanilla JS/CSS, unittest, Node VM, Playwright。

**Spec:** ../specs/2026-11-04-unified-workspace-design.md

## Constraints

- 表单与任务必须在同一个 #scrape 页面，旧 #tasks/#dashboard 归并。
- 保留路径记忆、跳过已有 NFO、自动同步、角色与所有业务入口。
- 计数来自全局数据库；运行中与排队分开计数，保留旧 running 字段兼容。
- 日志/状态失败可重试，离页停止，迟到响应不污染当前选择。
- 不访问生产 NAS、不自动发布。

### Task 1: 路由和全局计数

Files: console.js, task_store.py, tests/test_console_client.cjs, tests/test_task_store.py。

- [x] 测试先确认 `resolveView('tasks','admin') === 'scrape'`、未知默认 scrape、操作员管理页回 scrape。
- [x] 写数据库测试：队列 1 / 执行 1 / 失败 1 / 完成 1 在状态筛选和分页后仍是全局值。
- [x] 实现别名、导航父项和兼容统计字段；移除孤立 dashboard 的控制器。

### Task 2: 工作区控制器和页面

Files: scrape-workspace.js/css, index.html, app.js, tests/test_scrape_workspace_client.cjs。

Produces: `createController({api,reloadTasks}).activate()/deactivate()/updateTasks(payload)/inspect(id)/submitted(result)`。

- [x] 先测试任务状态展示、日志文本、未知状态、选中日志回复乱序及错误后恢复。
- [x] 实现检查区和飞牛卡生命周期；不将外部文本拼为 HTML。
- [x] 同页双栏、统计条、筛选/搜索/高级条件、任务列表、检查区；表单保留路径记忆。
- [x] app.js 对 scrape 加载和轮询全部任务，提交后调用 submitted；停止/重试仍走已有接口。
- [x] 删除被覆盖的旧 taskCard/renderTasks/progressMarkup 定义，保留实际生效实现及媒体库详情逻辑。

### Task 3: 主要页面衔接

Files: console.js, index.html, app.js, fnos-bridge.js, demo-mock.js, build_demo.py。

- [x] 工作区二级导航统一规则/预设/来源；主导航仅保留任务型入口。
- [x] 媒体库移除任务统计；下载列表置于策略之前，提供连接设置定位。
- [x] 设置分组可从具体操作入口直达；飞牛卡可直达状态/设置 tab。
- [x] 演示补齐新全局计数和任务日志，生成新资源。

### Task 4: 验证与交付

- [x] 更新原浏览器测试对独立任务页的假设，增加提交同页看到扫描、日志读取、重试回填、路径保留、旧路由兼容。
- [x] 全部 Node、Python 回归；真实 FastAPI 与静态演示浏览器验证，包含手机/主题。
- [x] superpowers:requesting-code-review 复核并修复重要问题。
- [x] 更新使用文档、设计决策和验证报告；刷新预览，更新源码包与补丁。

## Plan self-review

四项任务分别覆盖新规范的路由/计数、统一操作面板、跨页面关系与验收。所有新入口有实际操作目标，计数与日志有服务器来源。保留已有路径记忆改动，避免用户刚确认的需求回退。没有未定义的接口依赖；控制器由 app.js 注入实际 API，不引入框架或新的服务。

## 执行记录

已完成四项任务。额外用红绿测试修复切换预设页后丢失选择、删除选中任务后保留旧日志操作的问题。相关旧设计被新规范替代；本地验证与部署边界见 ../../reports/unified-workspace-20261104.md。
