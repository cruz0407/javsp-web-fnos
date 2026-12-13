# 路线 E2：验收门禁与外站解耦、补简介并发

基线 `347adbbd93`，分支 `feat/manual-verify-E2`。本路只改配置作用域、CI 门禁与验收夹具，
未推 `main`、未更新 `latest`、未部署。

## 症状与根因

CI 在真实桌面验收（`Real desktop acceptance`）失败。日志（run `49091925923`）：

```
Error: task accept-copy-943e1d6dfb terminal timed out (last: null):
{"task_type":"copy","name":"补简介 ABCD-123","dvdid":"ABCD-123",
 "copy_crawlers":["plainfix"],"status":"running","log_tail":[]}
```

即验收第 4 段“第一个来源等待人工验证时，第二个来源继续”被串行阻塞：任务记录停在
`running`，没有任何进度行。

根因在 `javsp_web/movie_copy.py::_scoped_crawler_config`：它用
`Cfg.change_config_sources(...)` 替换**进程级**配置单例，并把模块级 `_cfg_lock`
一直持到 `module.parse_data(movie)` 返回。而 `challengefix` 的 `parse_data` 会进入
`javsp.flaresolverr.manual_solve`，轮询内部人工验证接口最长 `manual_browser_timeout`。
第二个 copy 任务只能等在 `_cfg_lock` 上，超过验收给的 45 秒。

本机定向复现：修复前 `tests/test_copy_concurrency.py` 在 20 秒 join 后失败
（`the second copy task was blocked by the first task's manual wait`），修复后 3.5 秒通过。

## 修复 1：线程级 `Cfg` 覆盖

`vendor/JavSP/javsp/config.py`：

- 新增 `scoped_config(config_sources)`：用 `threading.local` 保存本线程的 sources 和
  惰性构建的实例；`Cfg` 改用 `_ScopedCfgMetaclass`，在同一线程、未显式传入 sources 时
  返回该实例。嵌套 scope 恢复上一层。
- 不再写 `Cfg.CONFIG_SOURCES` / `Cfg.confz_instance`：进程单例、健康探针和其他线程读到的
  仍是原来的全局配置。

`javsp_web/movie_copy.py::_scoped_crawler_config`：

- 改为 `with scoped_config(sources): yield`，不再全局换源。
- `_cfg_lock` 换成 `_crawler_import_lock`，只包住 `load_effective_crawler(...)`
  （爬虫模块在 import 期会读 `Cfg()`，必须看到本任务预设）；`module.parse_data(movie)`
  不再持锁，人工验证等待期间其他 copy 任务照常运行。

## 修复 2：live 外站检查不再当门禁

`.github/workflows/docker-fnos.yml`：

- 第 9 步保留确定性部分：镜像内 Sakura 插件单测 + 离线
  `scripts/verify_sakura_plugins.py`（无 `--live`，不做外站抓取），资产下载到
  `$RUNNER_TEMP/sakura-assets` 供下一步复用。
- 新增 `Live SakuraMedia source checks (non-gating)`：`continue-on-error: true`，用同批
  资产跑 `--live`，输出 `tee` 到 `$RUNNER_TEMP/sakura-live.log`，退出码与末 60 行写入
  Job Summary。外站抖动仍被记录（红叉 + summary），但不会再跳过后面的桌面验收。

## 回归测试

`tests/test_copy_concurrency.py`（新增，2 个测试 / 2 个 subtest）：

- 第二个 copy 任务不被第一个的人工验证等待阻塞：本地 stub 实现
  `/api/manual-browser/internal/fetch` 与 `/result/<id>`，第一个任务走真实
  `manual_solve` 轮询；断言第二个任务在 20 秒内完成、第一个仍 `running`、每个任务读到
  自己预设的 `Cfg().network.proxy_server`（8118 / 9119）、两份 NFO 各写各的简介。
- 超时与取消互不污染：等待任务返回 `人工验证等待超时` 或期间被取消，第二个任务仍成功写
  自己的 NFO，失败/取消任务的 NFO 不出现简介。

本地（Windows，`PYTHONPATH=".;vendor/JavSP"`）：

```
python -m pytest -q tests/test_copy_concurrency.py
2 passed, 2 subtests passed in 3.53s        # 修复前同一文件 20s join 失败

python -m pytest -q tests/test_copy_concurrency.py tests/test_movie_copy.py \
  tests/test_manual_verification_binding.py tests/test_smart_copy.py \
  tests/test_smart_gap.py tests/test_discovery_verification.py \
  tests/test_config_access.py tests/test_config_validation_messages.py \
  tests/test_crawler_resolution.py
127 passed, 18 subtests passed in 46.20s

python -m pytest -q tests/test_manual_browser.py tests/test_manual_browser_api.py \
  tests/test_discovery_verification.py tests/test_manual_verification_task.py \
  tests/test_manual_verification_binding.py tests/test_manual_acceptance_fixture.py \
  tests/test_core_pipeline.py
90 passed, 10 subtests passed in 12.65s
```

## 验收夹具随并发修复一并修正

并发修复后，此前从未执行到的验收第 4 段之后各段第一次真正运行，暴露出夹具自身的
假设问题，逐个修正（全部只改 `tests/manual_acceptance_*`，不改产品）：

- 第 5 段：第二个 `challengefix` 任务现在真的进入排队。选中排队会话时面板按既有实现切到
  排队提示并断开上一个查看器，断言改为：没有第二个 iframe、排队会话没有 desktop
  WebSocket、后端 `desktop` 为空、等待会话仍持有唯一浏览器；原断言“等待会话仍占用
  `desktop`”与 `DesktopHub`“连接断开即释放”的语义矛盾。
- 第 5 段像素比较：夹具挑战页把按钮放在正中心，单点像素会取到同一个白色字形；
  改为 5×5 网格，看到两页不同的底色（`[18,35,63]` 对 `[18,63,34]`）。
- 第 6 段：`wrongfix` 原来直接 GET 挑战页、从不进入人工验证；改为与 `challengefix`
  一样走 `fallback`/`manual_solve`，验证后才返回错误番号。
- 夹具爬虫的等待时间改为读任务作用域内的 `Cfg().network`（预设 40 秒），不再写死 120 秒；
  超时用例的 35 秒任务上限因此真正生效。
- 第 6/7 段取消与超时改用新番号（`EFGH-321`、`IJKL-654`）：`ABCD-123` 已在第 4 段由
  第二来源写入简介，不能再用来断言“NFO 没有简介”。
- 第 8/9 段：`a.brand` 在两个断点各渲染一次，`.first()` 会命中隐藏的那个；改为等待
  可见的 `a.brand`。

## CI

| run | SHA | 结果 |
|---|---|---|
| `49093081327` | `a70775cd77` | 离线 Sakura 通过；live 非门禁步骤通过；第 4 段并发首次通过；失败在从未运行过的第 5 段旧断言 |
| `49094078793` | `c22adfb7d1` | 第 5 段排队断言通过；失败在单点像素比较（中心字形相同） |
| `49095062283` | `6435942eaa` | 第 1–7 段通过（含并发、排队切桌面、错误番号、取消、超时）；失败在第 8 段隐藏的 `a.brand` |
| `49096056030` | `e13bc1211b` | **全部 success**：含 `Real desktop acceptance`、`Live SakuraMedia source checks (non-gating)` 与后续升级/兼容性步骤；`Push verified container` 按分支条件 skipped |

`49096056030` 的验收证据（artifact `manual-verification-desktop`，已下载）：

```json
{"secondSource": {"plain": "succeeded", "stillWaiting": true},
 "screens": {"first": "accept-copy-37f00f8ac2", "second": "accept-copy-05a4fb3ebd",
             "firstPixel": [[255,255,255], ... [18,35,63] ...],
             "secondPixel": [[255,255,255], ... [18,63,34] ...]},
 "wrongAndCancel": {"wrong": "failed", "cancel": "failed"},
 "timeout": "failed"}
```

同一次 run 的 live 步骤输出：

```
sakuramedia_avmoo_metadata 0.2.1: live fetch_movie verified
WARNING: sakuramedia_javranking dmm_weekly/all live check skipped: ... unavailable (HTTP 404)
```

即 avmoo 外站本次可用并通过；javranking 榜单外站 404 被记录为 warning，不再影响门禁。

## 截图

`docs/superpowers/reports/2026-12-13-manual-verification/shots-E/`（run `49096056030`
的验收 artifact 原图）：

- `discovery-challenge.png` / `discovery-recovered.png`：榜单挑战与接管后恢复。
- `copy-recovered.png` / `copy-written.png`：补简介解验证后写入 NFO。
- `desktop-switch.png`：唯一桌面在排队会话释放后显示自己的页面。
- `refresh-recovered.png`：刷新后会话与桌面找回。
- `wrong-solved.png`：错误番号解验证后不写入。
- `operator-mobile.png`：操作员 390px 无入口、无请求。
- `mobile-desktop.png`：手机全宽对话框与已连接桌面。
- `evidence.json`：上述像素与任务终态。

## 未验证 / 限制

- 内置爬虫模块在 import 期读到的 `Cfg()` 值仍按**首次导入**冻结（与改前一致，改前也由
  `sys.modules` 缓存决定）。`module.request.proxies/timeout` 仍是模块级状态：不同预设同时
  用**同一来源**做 copy 时可能互相覆盖；同一预设的并发 copy 取值相同，不受影响。
- `dmm` / `jav321` 是直连 API，不读 `Cfg()`，本路未改动。
- live 检查每次运行仍只跑一次、不重试；失败详情进 summary 与日志，不再阻断后续步骤。
- 本机无 Docker/Xvfb，真实桌面验收只在 CI 容器执行；本地证据为针对性回归测试。
- 回退：`git revert e13bc1211b 6435942eaa c22adfb7d1 a70775cd77`，或丢弃分支
  `feat/manual-verify-E2`。