# item 182 续作：人工验证耐心化（平时不弹、真正卡死才弹）+ 移除发现页浏览器扩展回传

- 候选分支：`cruz0407/182-patient-fallback`
- 基线 main：`4402aaec`
- 范围：只改「人工验证触发耐心化」与「发现页浏览器扩展回传移除」；未改排行榜卡片选图逻辑（item 186）。

## 决策落地

### B：兜底保留，但自动过期间绝不弹

- `javsp_web/browser_manager.py`
  - 移除 `CHALLENGE_MANUAL_AFTER = 10s` 的「挑战持续 10 秒即进入人工态」触发。
  - 挑战推进期间（`resources`/`title`/`text`/`ready` 签名仍在变化）`_PageWatch` 持续返回 `loading`，会话保持 `opening`、`needs_interaction=false`，不弹验证中心；无固定时长上限，只受调用方 deadline 约束。
  - 真正卡死：`CHALLENGE_NO_PROGRESS_WINDOW` 90 秒无任何进展（后续自动更新修复按 UC ~2min 提升为 150s，见 `182-discovery-auto-uc.md`） → `stalled` → 会话转入 `waiting`（`needs_interaction=true`、`viewable=true`），弹出验证中心（noVNC 实时桌面 + 刷新页面/继续等待/跳过此来源）。不再像旧 A/C 那样直接判失败。
  - 预算耗尽：自动等待预算用完（`effective >= MANUAL_FALLBACK_MIN_BUDGET = 30s`）仍停在挑战页 → 授予一次 `MANUAL_FALLBACK_SECONDS = 120s` 的人工兜底窗口，`needs_interaction=true` 弹出验证中心；兜底窗口结束仍无人操作则按 `timeout` 结束，保留 deadline 封顶。
  - 保留 `refresh()`（重置进度检测并重新加载）、`extend()`（继续等待，+120s、总计上限 +240s）与 `cancel()`（跳过）控制；保留 `deadline` 封顶。短预算（< 30s）不走人工兜底，仍直接 `timeout`，避免测试/极短任务被延长。
- `frontend/src/features/manual-verification/*`（验证中心）保留 noVNC 实时桌面与刷新/继续等待/跳过按钮，未删；`needs_interaction` 只在真正卡死/预算耗尽/需要可见操作时置真，前端 auto-prompt 才会打开验证中心。

### 移除发现页浏览器扩展回传（不含 noVNC 验证中心）

- 前端 `frontend/src/pages/Explore.tsx`
  - 删除「浏览器刷新」「下载浏览器扩展」按钮、扩展桥接握手 `registerWithExtension`、`import-requests`/`import-status` 轮询与回传提示、`RankingImportRequest`/`RankingImportStatus` 类型。
  - 删除「本轮验证榜单已更新并显示（操作 …）」操作横幅（`.rank-verification-success`）；保留验证恢复的失败/首页快照提示与 noVNC 人工验证入口。
  - 文案「浏览器首页快照 / 浏览器导入」改为中性「首页快照 / 榜单导入」。
- 后端
  - `javsp_web/discovery_api.py`：移除 `/api/discovery/ranking-extension.zip`、`/api/discovery/rankings/import-requests`、`/api/discovery/rankings/import-cancel`、`/api/discovery/rankings/import-status/{request_id}`、`/api/discovery/rankings/import` 及 `RankingImport*` 模型、内存令牌状态、校验/页面导入 helper；保留 `/api/discovery/rankings/first-page` 与 `/api/discovery/rankings/verification*`（noVNC 兜底/恢复流程不变）。
  - 删除 `javsp_web/extension_package.py`；`Dockerfile`、`JavSPWeb.spec` 不再打包该扩展下载目录。
- 扩展源码 `extension/`：移除 JavLibrary 榜单回传相关（删除 `bridge.js`；`background.js`/`content.js`/`manifest.json`/`style.css`/`README.md` 去掉 JavLibrary 榜单回传与 JavSP 桥接），保留既有 JavDB 已拥有/回填及 `/api/extension/*` 接口（非发现页回传，未删除）。
- 测试移除/更新：删除 `tests/test_ranking_import.py`、`tests/test_extension_download.py`、`frontend/tests/javlibrary-browser-refresh*.cjs`、`frontend/tests/javlibrary-extension-content.browser.cjs`；新增 `tests/test_browser_return_removed.py` 断言回传/下载端点已移除且 noVNC 人工验证路由保留；更新 `tests/test_page_problem.py`、`tests/test_manual_browser_session.py`、`frontend/tests/171-f-discovery.browser.cjs`、`frontend/tests/javlibrary-fallback.browser.cjs`、`tests/cookie_e2e_browser.cjs`、`tests/opening_stall_browser.cjs`。

## 验证证据（本机隔离夹具）

- `python -m pytest tests/test_discovery_chromium.py tests/test_page_problem.py -q` → `41 passed, 1 skipped, 26 subtests passed`
- `python -m pytest tests/test_manual_browser_session.py tests/test_manual_browser_api.py tests/test_manual_browser.py tests/test_discovery_verification.py tests/test_browser_return_removed.py tests/test_extension_api.py tests/test_ranking_snapshot_toggle.py -q` → `83 passed, 11 subtests passed`
- `cd frontend && npm test` → `180 pass / 0 fail`；`npm run typecheck` 通过；`npm run build` 通过
- 前端隔离浏览器夹具：
  - `node tests/discovery-verification.browser.cjs` → passed
  - `node tests/manual-verification.browser.cjs` → 7 groups passed
  - `node tests/171-f-discovery.browser.cjs` → passed
  - `node tests/javlibrary-fallback.browser.cjs` → passed（已断言浏览器刷新/扩展下载按钮不存在）
  - `node tests/ranking-snapshot-toggle.browser.cjs` → passed
- 备注：Windows 上全量 pytest 有与本改动无关的既有失败/超时（如 `test_ai_translation.py`、`test_channel_probe_budget.py` 控制台编码）；本次涉及模块已单独全绿。

## 需真实外站复验（用户 NAS/VM）

- 容器内 UC 自动通过 f101w Cloudflare 期间 `needs_interaction=false`、不弹验证中心，直到自动完成；真正长时间无进展/预算耗尽后才弹 noVNC 验证中心并可刷新/继续等待/跳过。
- 发现页不再出现「浏览器刷新」「下载浏览器扩展」按钮与操作横幅；404 扩展下载/回传端点。
- 真实外站闭环由用户部署 NAS/VM 后复验。


## CI 合并 run 49812924036 修复（candidate `cruz0407/182-desktop-acceptance-fix`）

- 失败步骤：`Real desktop acceptance (Chromium/Xvfb/x11vnc/noVNC)`，`tests/manual_acceptance_browser.cjs:584`（场景 7：`IJKL-654` 可见按钮挑战 + `manual_browser_timeout=35s`）等待 `phase=failed && terminal_reason=timeout` 的会话终态记录超时（`last: null`）。
- 根因判定：**(b) 182 真实回归**（非验收脚本时序缺口）。`browser_manager.fetch()` 的「预算耗尽 → 120s 人工兜底」条件只检查 `last_problem == 'challenge'`，没有区分会话是否已经因为可见控件/无进展进入 `waiting` 并提示过用户。场景 7 的挑战页有可见按钮，会话 0 秒即进入 `waiting`（`needs_interaction=true`）；35s 预算耗尽时仍被 `grant_manual_fallback()` 追加 120s 并延长 scope/job deadline。任务侧 `flaresolverr.manual_solve` 的固定 `network_deadline(seconds + 5)` 在 40s 先超时，`_run_copy_task` finally `close_scope()` 把会话终态写成 `phase=ended, terminal_reason=scope_closed`，因此验收等待的 `failed/timeout` 记录永远不出现，且 websocket 会话被提前关闭（frames 少）。
- 修复：`javsp_web/browser_manager.py` 记录 `operator_prompted`（`set_phase('waiting', ...)` 时置真）；预算耗尽兜底只在「从未提示过操作者、仍在自动解挑战」的会话上触发一次。已进入 `waiting`（可见控件/无进展）的会话在预算耗尽时保持原 timeout 语义，由 `check()` 产出 `failed/timeout` 终态记录。`_PageWatch` 耗尽预算返回 `manual` 的分支同样检查 `operator_prompted`。
- 新增回归测试（先写失败再修复）：
  - `tests/test_manual_browser_session.py::BrowserSessionTests::test_prompted_challenge_timeout_is_not_extended_by_auto_fallback`（修复前 elapsed=2.125s 失败；修复后通过，终态 `failed/timeout`）
  - `tests/test_manual_browser_session.py::BrowserSessionTests::test_stalled_wait_timeout_is_not_extended_by_auto_fallback`
- 验证输出：
  - `python -m pytest tests/test_manual_browser_session.py -q` → `23 passed`
  - `python -m pytest tests/test_discovery_chromium.py tests/test_page_problem.py tests/test_discovery_verification.py tests/test_browser_return_removed.py -q` → `62 passed, 1 skipped, 37 subtests passed`
- 环境限制：本机为 Windows，无法运行 `manual_acceptance_browser.cjs` 所需的容器真实桌面（Chromium/Xvfb/x11vnc/noVNC），已用隔离夹具覆盖同一状态机回归；真实桌面验收需 CI 复验。


## CI run 49819212492 workflow 清理（candidate `cruz0407/182-ci-workflow-fix`）

- 失败原因：`.github/workflows/docker-fnos.yml` 的「Validate compatibility APIs and durable history in the built container」pytest 列表仍硬编码 `tests/test_extension_download.py`（182 已删除），pytest exit 4。
- 修复：仅从该列表移除 `tests/test_extension_download.py`；保留 `tests/test_extension_api.py`（JavDB 未拥有/回填扩展 API，文件仍在）。
- 扫描结论：对 `.github/workflows/docker-fnos.yml` 与 `.github/workflows/docker-image-audit.yml` 全部 55 处仓库路径引用（tests/、scripts/、frontend/、Dockerfile 等）逐一检查存在性，无其它缺失；两个 YAML 均可正常解析；workflows/scripts/packaging 中无对已移除的 `ranking-extension.zip` / `import-requests|import|import-status|import-cancel` / `extension_package` / `test_ranking_import` / `javlibrary-browser-refresh*` / `javlibrary-extension-content` 的残留引用。`frontend/package.json` 的 `test:browser` 指向 `tests/next_preview_browser.cjs` 也存在。
