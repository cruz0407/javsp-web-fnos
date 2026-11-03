# Media Workbench Implementation Plan

> **For agentic workers:** Use superpowers:executing-plans in this session. User requested recommended decisions, self-review, then implementation in one pass.

**Goal:** 统一 JavSP 刮削与飞牛影视同步的日常操作流程，并补齐完成后自动同步。

**Architecture:** 保留 FastAPI + 原生 JavaScript；通过独立模块与模板 partial 统一页面。BridgeManager 将 cron 与刮削完成事件串行调度，使用 30 秒静默合并。

**Tech Stack:** Python 3.12, FastAPI, unittest, Node assert/vm, Playwright。

**Spec:** ../specs/2026-11-04-media-workbench-design.md

## Global Constraints

- 保留单镜像、现有配置格式与 /app/data、/video 挂载约定。
- 跳过已有 NFO 默认启用；已有 enabled 继续只控制定时同步。
- auto_sync_after_scrape 默认 true；合并窗口 30 秒。
- 不自动创建飞牛影视条目；只更新匹配的视频。
- 文件名/路径/错误不能作为 HTML 解释。
- 不访问生产 NAS 或发布镜像；交付可审核的代码、补丁、验证报告。

## Task 1: 自动同步与调度正确性

**Files:** tests/test_fnos_automation.py; javsp_web/fnos_bridge/{manager,config}.py; javsp_web/tasks.py

**Interfaces:** notify_scrape_completed() -> bool 安排静默合并；_tick(now: float) -> float 运行一次调度判断并返回等待秒数；status 新增 auto_sync_pending/auto_sync_due_ts。

- [x] 写失败测试：cron 截止前不运行；截止时运行；多个完成事件延后同一 due；busy 时保留 pending；关闭自动同步不安排。
  ```python
  bridge.notify_scrape_completed()
  self.assertTrue(bridge.status()['auto_sync_pending'])
  bridge._tick(now + 29)
  run.assert_not_called()
  bridge._tick(now + 31)
  run.assert_called_once()
  ```
- [x] 运行 `.venv/Scripts/python.exe -m unittest discover -s tests -p test_fnos_automation.py`，确认缺失接口/调度行为失败。
- [x] config 加 bool 字段和环境默认；manager 提取 tick 判断 cron 真正到期，处理 pending 与 busy，保持单同步；tasks 成功路径追加通知并隔离异常。
- [x] 对接 tasks 完成钩子的测试同时覆盖失败/取消不通知，以及原 media server 通知不受影响。
- [x] 重跑新增测试与 test_fnos_bridge*.py，记录证据。

## Task 2: 主导航与页面职责

**Files:** web/index.html; web/assets/{console.js,console.css,app.js}; server.py; fnos_bridge_api.py; tests/test_console_client.cjs; tests/test_fnos_bridge_api.py

**Interfaces:** window.JavspConsole.resolveView(value, role), navigate(view, role, historyMode), loadDashboard(api); window.JavspBridge.activate()/deactivate()。

- [x] 写并运行导航测试，验证未知路由回工作台、operator 不进管理页、hash 优先于旧 saved view、任务请求使用 view=all。
  ```js
  assert.equal(console.resolveView('settings', 'operator'), 'dashboard');
  assert.equal(console.resolveView('tasks', 'admin'), 'tasks');
  ```
- [x] 新增工作台与任务记录 panel，将队列从 scrape 移至 tasks；调整 loadTasks/taskPageRequest/轮询分支，保留原筛选与详情。
- [x] 新模块定义唯一视图字典与 hash 处理；app.js 调用并派发视图切换事件；为新增按钮使用委托事件。
- [x] 设置页按「媒体连接、下载联动、AI、账号、维护」分类显示；保留已存在动态面板及原保存逻辑。
- [x] 加统一 CSS、移动端导航按钮、主题适配、focus-visible、reduced-motion。
- [x] 将 /fnos-bridge 兼容为重定向并修改页面测试为首页 partial 集成断言；运行前端回归。

## Task 3: 飞牛同步模块与状态反馈

**Files:** web/partials/fnos-bridge.html; web/assets/fnos-bridge.js; tests/test_bridge_client.cjs; server.py

**Interfaces:** 既有 /api/fnos-bridge/{status,logs,config,run} 保持；module 使用自身作用域与共享 api callback，activate/deactivate 控制单轮询。

- [x] 测试先覆盖文件名安全、设置加载不覆盖编辑、失败后重试、保存排他、运行排他、离页停止轮询。
  ```js
  assert.equal(bridge.resultSummary({dry_run:true,updated:2}), '试运行：预计更新 2');
  assert.equal(bridge.escape('<img>'), '&lt;img&gt;');
  ```
- [x] 编写 partial（状态/设置/日志）、表单分组及自动同步/封面字段。
- [x] 实现请求失败可恢复轮询、请求序列防止过期响应、pending/busy/dirty 约束、保存反馈、结果过滤与文本安全。
- [x] 时间按服务器返回 next_run_tz 展示；日志只在 near-bottom 时跟随；试运行使用“预计更新”。
- [x] 首页生成注入 partial，删除旧独立 HTML/脚本，保证 Docker COPY 自然包含新资源。

## Task 4: 综合验证、文档与交付

**Files:** README.md; docs/飞牛同步.md; docs/reports/media-workbench-20261104.md; browser smoke script（work 下）。

- [x] 原有 Python、Node 全套回归；新增用例由红到绿；`git diff --check` 与 JS 语法检查。
- [x] 本地启动服务，浏览器验证导航、任务、同步页、设置分组、旧 URL、明暗主题及手机宽度；模拟同步 API 用于成功/失败/脏表单场景。
- [x] 自查 diff：所有旧业务入口仍可达；通知不阻塞刮削；cron 不提前执行；busy 不丢事件；用户内容安全。
- [x] 文档补齐三步使用流程、auto_sync 默认与停用方式、NFO 判据、飞牛扫描前置条件与验证限制。
- [x] 输出源码压缩包、Git 补丁、设计/计划与验证说明；保留独立分支供审核。远程推送与部署需用户后续明确要求。

## Plan self-review

已对照 spec 逐条映射：统一导航/新建任务/任务中心见 Task 2；同步标签、dirty、失败恢复与日志见 Task 3；自动化及 cron 修复见 Task 1；验收与迁移说明见 Task 4。保留现有技术栈与接口，避免“顺手重写”扩大范围。接口名称与配置字段在任务间一致。测试先验证行为，浏览器负责真实 DOM/可达性。

## Execution notes

2026-11-04：四个任务完成。额外修复混合目录 NFO 判定、分 P 同步、SQLite WAL 备份；默认跳过扩展至定时与下载联动，全部已有 NFO 为正常空操作。测试与限制详见 ../../reports/media-workbench-20261104.md。用户授权保留本地分支并交付源码，不自动发布。
