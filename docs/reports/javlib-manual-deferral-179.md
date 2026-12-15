# 工作台刮削延后 JavLibrary 人工验证（item 179）

- 日期：2026-12-15
- 基线：`origin/main a48a10c5dbe26a2fcf6ee54ab676420b2067c216`
- 分支：`cruz0407/179-W`
- 实现提交：`b32d55824e0f793ec89e1a6cc6cf95fe810145c5`
- 范围：工作台刮削的 JavLibrary 人工验证触发顺序；未合并 main、未部署 NAS、未修改生产数据。

## 根因与当前顺序

1. 工作台刮削任务由 Web 侧启动独立 JavSP 工作进程，`parallel_crawler` 同时为配置中启用的每个来源启动线程，共享同一轮租约与网络预算。
2. JavLibrary（`javlibfix` / `javlib`）请求遇到 Cloudflare 挑战且开启人工接管时，`flaresolverr.manual_solve` 立即向 Web 内部接口发起人工验证请求，Web 的 `BrowserManager` 随即创建会话并等待用户操作。
3. 其他来源此时仍可能稍后成功，或任务被取消/批量结束；原实现只要 JavLibrary 命中挑战就先创建人工验证会话并等待，导致人工验证中心出现不必要会话，任务也被人工等待占用。
4. 单源 JavLibrary 需要人工验证时应照常提示；发现页走独立的人工验证接口，不经过 `parallel_crawler`。

## 改动

1. `vendor/JavSP/javsp/__main__.py`
   - 在每轮 `parallel_crawler` 内维护轮内门控：记录除 JavLibrary 外的已启用来源是否仍在运行、是否已有成功结果。
   - JavLibrary 工作线程通过 `defer_manual_verification` 上下文调用门控；门控等待其他来源结束：
     - 任一其他来源成功：抛出 `ManualVerificationDeferred`，不调用人工验证接口，工作线程发出 `skipped` 事件并结束；
     - 全部其他来源失败或被熔断跳过：放行原有人工验证流程；
     - 本轮预算耗尽或轮次关闭：不创建人工验证，避免迟到线程遗留等待；
     - 仅 JavLibrary 单源：其他来源集合为空，立即按原流程放行人工验证。
   - 跳过/缺失模块同样计入失败来源；其他来源结果发布后再通知门控，保持原有优先级与聚合结果不变。
   - `ManualVerificationDeferred` 在来源包装器中按 `skipped` 记录，不计入渠道失败；人工验证等待超时/取消等原失败原因仍按原路径记录。
2. `vendor/JavSP/javsp/flaresolverr.py`
   - 新增任务/线程级 `_manual_deferral` 上下文与 `defer_manual_verification(gate)`，`manual_solve` 在创建人工验证会话前调用门控。
   - 未设置门控的调用方（单源测试、补简介、发现页等）行为不变。
3. `vendor/JavSP/javsp/web/exceptions.py`
   - 新增 `ManualVerificationDeferred` 异常。
4. `javsp_web/task_logs.py`
   - 可读任务日志为 `crawler` 的 `skipped` 状态补充「已跳过」与 muted 级别，保留跳过原因。
5. `tests/test_manual_verification_deferral.py`
   - 新增隔离回归测试，使用本机回环假人工验证端点和中性 mock 标记，不访问真实站点、不输出真实编号/标题/URL 查询串/Cookie/令牌。

## 测试清单与结果

实现提交后的最终运行命令：

```text
python -m pytest -q tests/test_manual_verification_deferral.py tests/test_core_crawler_deadline.py tests/test_manual_verification_task.py tests/test_manual_verification_binding.py tests/test_flaresolverr.py tests/test_flaresolverr_api.py tests/test_javlib_paired.py tests/test_javdb_paired.py tests/test_manual_browser.py tests/test_manual_browser_api.py tests/test_manual_browser_session.py tests/test_page_problem.py tests/test_discovery_verification.py tests/test_discovery_priority.py tests/test_scrape_logging.py tests/test_copy_concurrency.py tests/test_core_pipeline.py tests/test_official_crawlers.py tests/test_config_access.py tests/test_same_site_crawlers.py tests/test_vendor_loading.py tests/test_source_health.py tests/test_manual_acceptance_fixture.py tests/test_cover_progress.py
```

结果：`367 passed, 83 subtests passed`（约 79 秒）。新增用例单独连续运行 3 次均 `10 passed`。

覆盖的行为：

| 场景 | 结果 |
| --- | --- |
| 其他已启用来源成功、JavLibrary 需人工验证 | 不创建人工验证请求、不等待人工、结果采用成功来源 |
| 其他来源先失败后晚到成功 | 仍不创建人工验证 |
| 所有其他来源失败后 JavLibrary 需人工验证 | 延迟到其他来源失败后才请求人工验证并采用结果 |
| 全部来源失败、人工验证失败/超时 | 保留原失败原因（人工验证等待超时），不伪造成功；重试轮次再次请求人工验证并可成功 |
| 仅单一 JavLibrary 来源需人工验证 | 立即创建请求并等待人工结果，符合原提示行为 |
| JavLibrary 无需人工验证 | 保持来源优先级与正常成功结果，不请求人工验证 |
| 同一任务连续多部影片 / 并发两个轮次 | 门控互不串扰，人工验证请求只出现在全失败轮次 |
| 轮次结束/等待中超时、取消 | 无迟到人工验证请求；任务作用域关闭后等待会话与任务清理，无遗留活动会话 |
| 发现页手动验证与普通发现行为 | 既有 `test_discovery_verification.py`、`test_discovery_priority.py` 回归通过；未改发现页代码 |
| 既有刮削/手动验证/浏览器回归套件 | 上述套件全部通过 |

## 未验证范围

- 未连接真实 JavLibrary 或真实上游站点，未在真实 NAS/容器桌面执行人工点击与 noVNC 观感验证。
- 未做前端文案/浏览器端 E2E；人工验证中心前端未改，后端会话取消与作用域清理沿用既有契约。
- 未修改发现页、补简介路径、Sakura 插件来源与 AI 兜底来源的触发顺序。