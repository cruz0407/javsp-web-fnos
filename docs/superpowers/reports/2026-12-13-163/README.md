# #163 整合：正常访问优先、隐藏密码框与转圈分类

- 仓库：`cruz0407/javsp-web-fnos`
- 基线：`2e402c00d051aa55ad59634c71e7719c50959892`
- 整合分支：`fix/163-integration`（候选 `16594f50d654af8dfca8e48aee9c8dacb828e8e6`）
- 合并后 main SHA：`1297c662da36ce19237ba1684e84174b7cd7d86e`（merge `merge(163): A page_problem, B discovery, C frontend`）
- 部署：**未部署 NAS**，未改 NAS compose/变量。

## 1. 输入与祖先核对

| 输入 | 任务书 tip | `git ls-remote` 实际 | `merge-base --is-ancestor` |
| --- | --- | --- | --- |
| A `fix/163-A-pageproblem` | `bbb18c8fca0b7bbf3454f44e2d6f69596c9b51f5` | 同左 | 通过 |
| B `fix/163-B-discovery` | `7e80f98b4a854bdfc400b5d832564e35c3a3f695` | 同左 | 通过 |
| C `fix/163-C-frontend` | `4d2a3c282ab3b04531b0dad24dcf8306195f81e0` | 同左 | 通过 |

按 A → B → C 顺序 `--no-ff` 合并，无冲突：

```
0dee6209 Merge commit 'bbb18c8fca0b7bbf3454f44e2d6f69596c9b51f5' into fix/163-integration
63222435 Merge commit '7e80f98b4a854bdfc400b5d832564e35c3a3f695' into fix/163-integration
91649b39 Merge commit '4d2a3c282ab3b04531b0dad24dcf8306195f81e0' into fix/163-integration
```

## 2. 根因（三路合并后的完整因果）

1. **隐藏密码框被判登录**：`page_problem` 对整页 HTML 做 `<input[^>]+type=password`
   正则。JavDB 榜单页在 `</footer>` 后携带未登录的 Bulma 认证弹层
   （`.modal{display:none}`），于是已渲染 60 条日榜的 200 响应被判 `login`，
   `fetch` 每 0.25s 重试，状态永远 `waiting`。
2. **正常访问被判挑战**：`discovery.CHALLENGE_MARKERS` 把裸字符串
   `cdn-cgi/challenge-platform` 当作挑战标记，而它是 Cloudflare 注入正常页面的
   JS 探测脚本。正常 200 永远走人工验证；失败 entry 又按 TTL 缓存一小时。
3. **转圈没有分类**：challenge 页一律 `waiting`，无控件的转圈会长期占用远程桌面
   直到超时，且前端只要 `verification.available` 就弹阻塞提示，缓存榜单场景也在弹。
4. **本地化挑战文档**（本次整合新增发现）：`page_problem` 只用英文标题判定
   challenge。f101w 现在返回中文标题的挑战文档（`请稍候…` + `_cf_chl_opt`），
   修复前被当作**正常页面**返回 200，转圈分类根本没有机会运行。

## 3. 逐项前后

| 验收项 | 修复前 | 修复后 | 证据 |
| --- | --- | --- | --- |
| JavDB 日榜含 `cdn-cgi/challenge-platform` 但 200 | 判挑战 → 永远 waiting | 正常返回，60 条 | 线上 `GET /rankings/movies?p=daily&t=censored&locale=en`：200 / 99934 字节 / `4b2149fdd8e7` / `is_challenge_page=false` / 60 条；`BrowserManager` 真机 Chromium：85805 字节 / 60 条，状态只有 `opening` |
| 隐藏 Bulma 密码框 | 判 `login`，桌面一直 waiting | 不判 login；有可见密码框才 `login` | `tests/test_page_problem.py`（27 项，含 12 种声明式隐藏、真实 Chromium 桌面/移动） |
| 有可见控件 / 可见密码框 | `waiting` | 仍 `waiting` + 桌面可用 | `test_visible_control_is_interaction_and_no_probe_keeps_waiting`、`test_cancelling_releases_the_visible_session`（改用带可见按钮的挑战页） |
| f101w `Performing security verification` 无控件转圈 | 一律 `waiting`，桌面被占 | `opening`（不占桌面）→ 12s 无变化判停滞，持续变化 30s 上限 | 线上复跑：时间线只有 `opening`，35.1s 后抛停滞错误并释放；单测 `test_static_spinner_is_loading_then_stalled`、`test_spinner_that_keeps_changing_is_loading_until_the_cap` |
| 停滞提示可重试/跳过并释放桌面 | 无 | 明确文案 + `finally` 关闭驱动、注销会话、释放 operation/桌面 | `test_stalled_spinner_fails_clearly_and_releases_desktop` |
| 转正常自动恢复 / 转交互才提示 | 无法区分 | 恢复直接 200；出现可见控件才 `waiting` 并开放桌面 | `test_spinner_that_turns_normal_is_not_reported_as_interaction`、`test_spinner_that_turns_interactive_exposes_desktop_then_succeeds` |
| 空页 / 读页失败 / 导航异常 | 可能永久 waiting | 分别明确错误并关闭驱动 | `test_empty_page_loading_then_stalled`、`test_persistent_page_read_failure_is_a_connection_error`、`test_initial_navigation_failure_is_reported_as_connection_error` |
| 取消 / 超时释放 | 释放但不区分原因 | 均释放，错误含“取消”/“超时”，后端映射 `cancelled`/`timeout` | `test_cancelling_releases_the_visible_session`、`test_spinner_timeout_and_cancel_release_the_desktop`、`test_login_empty_timeout_permission_and_cancel_keep_distinct_codes` |
| 不自动解题 / 不绕验证 / 不读凭据 | — | 只读 `page_source`、`readyState`、资源数、可见控件；无点击、无输入、无刷新、无验证码识别 | `javsp_web/browser_manager.py` 变更仅新增只读探针 |
| 榜单有内容时内联接管、不自动开中心 | 阻塞提示 + 自动弹中心 | 紧凑接管行；`queued/opening/unknown/过期` 不弹窗 | `frontend/tests/discovery-verification.browser.cjs`（桌面 1440×900 / 手机 390×844） |
| 中心只在 `waiting`/`expiring` | 任意会话都算 | 仅可操作会话自动恢复面板 | `hasActionableSessions` 单测 8 项 |
| 恢复只 `DELETE` 一次并刷新原来源/周期 | 无生命周期，永久等待到 300s | 持久化 `source:period` → 单次 `DELETE`，`cancelQueries` + 精确键刷新 | `manual-verification-recovery.test.ts`、浏览器用例“恰好一次 DELETE” |
| 刮削面板等待消失刷新一次 | 不刷新 | `sessionEnded` 时刷新一次 | `frontend/tests/manual-verification-task.test.ts` |
| 本地化挑战文档 | 当正常页返回 200 | 判 `challenge`，转圈分类生效 | `test_localized_challenge_document_is_still_a_challenge`；线上 f101w 复跑 |

## 4. 整合改动（本整合分支新增）

1. `97ed769d` test(163)：B 的取消用例原本用裸转圈页，A 现在把裸转圈判为停滞而非
   等待，取消路径改用**带可见按钮**的挑战页；新增本地化挑战文档与残留脚本对照用例。
2. `16594f50` fix(browser)：`page_problem` 复用 `discovery.is_challenge_page`
   （HTTP 与浏览器同一定义），保留无标记的 `Attention Required` 拦截页判定。

只改 `javsp_web/browser_manager.py`、`tests/`，未改 A/B/C 的实现语义。

## 5. 本机验证

```text
python -m pytest tests -q
1 failed, 1603 passed, 11 skipped, 460 subtests   # 仅 tests/test_smart_gap.py WinError 32（临时库文件被占用，Windows 环境）
python -m pytest -q tests/test_smart_gap.py
21 passed                                         # 单独复跑全过，与本次改动无关

python -m pytest -q tests/test_page_problem.py tests/test_discovery_chromium.py \
  tests/test_discovery_priority.py tests/test_manual_browser.py \
  tests/test_manual_browser_api.py tests/test_manual_acceptance_fixture.py
81 passed, 1 skipped, 31 subtests

npm --prefix frontend run typecheck
通过
npm --prefix frontend test
138 passed
npm --prefix frontend run build
通过
cd frontend && node tests/discovery-verification.browser.cjs
discovery verification browser test passed
cd frontend && node tests/manual-verification.browser.cjs
manual verification browser checks: 6 groups passed
```

真实隔离 Chromium（本机 Chrome headless，独立 `--user-data-dir`，只读）：

| 场景 | 结果 |
| --- | --- |
| JavDB 日榜（含注入脚本）经 `BrowserManager.fetch` | 200 / 85805 字节 / 60 条，状态仅 `opening`，无等待、无桌面 |
| f101w 榜单页（修复前） | 2.8s 返回 200（标题 `请稍候…`、`is_challenge_page=true`）——本地化挑战被当成正常页 |
| f101w 榜单页（修复后） | 时间线仅 `opening`；35.1s 抛“安全验证一直停在…可重试或跳过该来源”，驱动关闭、桌面与 operation 释放 |

`tests/test_discovery_chromium.py` 中“已渲染榜单 + 隐藏登录弹层”一条仍按 B 的约定
跳过：夹具把密码框放在无 CSS 的可见文档流里，静态判定必然为 `login`，真实探针路径
由 A 的 `test_page_problem.py` 覆盖。

## 6. 候选同 SHA CI

- 候选 SHA：`16594f50d654af8dfca8e48aee9c8dacb828e8e6`（`fix/163-integration`）
- run `49128220327`：success（`workflow_dispatch` on `fix/163-integration`）
- 该分支不是 main，`Push verified container` 按设计跳过

## 7. 合并 main 与同 SHA Actions

- `git fetch origin main` 后 main 仍为基线 `2e402c00`，直接在基线之上普通合并，推送后 main =
  `1297c662da36ce19237ba1684e84174b7cd7d86e`；合并树与候选树相同
  （`HEAD^{tree}` = `b74656a8ee8aa905036373a046e80d8efd84067d`）。
- run `49129573643`（push main，SHA `1297c662`）：success，全部步骤通过，含
  - 真实桌面验收（Chromium/Xvfb/x11vnc/noVNC）：`manual verification container acceptance passed`
  - 升级回滚演练：`{"result": "upgrade/restart/rollback passed", "mode": "Docker", "upgraded_data_delta_bytes": 65650}`
  - 兼容 API 与持久历史、源健康/爬虫版本/复制/封面、容器内手动验证回归
  - `Push verified container`：success
- 镜像：`javsp-web-fnos:verify` 489090818 字节（较上次发布 489084637 字节，+6181）；
  `javsp-web-fnos:sakura-verify` 509029396 字节。
- 标签与 digest（`ghcr.io/cruz0407/javsp-web-fnos`）：

```
sha-1297c66     sha256:950f3c811b9abf8d9afeaed69b90c2710677b12b6ea05b1d0dd94e08143376cc
labels          org.opencontainers.image.revision=1297c662da36ce19237ba1684e84174b7cd7d86e
```

本报告随文档提交 `d135f0d734573081e2b986cd17ccfe7ca1e67758` 进入 main，
run `49131280825` success（真实桌面验收、升级回滚、`Push verified container` 同样通过），
该提交的镜像：

```
latest          sha256:a032258e513122094eb874ab31704f3d8b594e01755bb855e94cca9c5a94bdb0
sha-d135f0d     sha256:a032258e513122094eb874ab31704f3d8b594e01755bb855e94cca9c5a94bdb0
```

文档提交镜像与 `1297c662` 的差异仅为本报告与 tag 元数据；`latest` 始终指向 main 最近一次
构建（每加一个纯文档提交都会重打同名 tag，digest 随之更新）。

## 8. 未验 / 限制

- 未在容器 noVNC 桌面里人工操作真实 Turnstile；CI 的真实桌面验收使用桩桌面，
  真实站点侧以本机 headless Chromium 只读观测为准。
- 跨域 captcha iframe 内部是否真的可操作未验证；只按可见性与 `src/title` 计为交互入口。
- 位于首屏之外、需要滚动的真实登录表单会被当作“无需交互”（“实际窗口”语义的取舍）。
- 静态回退（无驱动）无法解析外部 CSS 类，只处理声明式隐藏；生产路径始终用实时探针。
- 30s 上限从首次识别 challenge 起算，不含浏览器启动与 `driver.get`；最小人工超时的任务
  可能先收到“等待超时”。
- 手机为 Chromium 视口模拟，未覆盖真实 iOS/Android 软键盘与双指缩放。
- 未部署 NAS，未在真实 NAS 数据上验证。

## 9. 回退

```bash
# 整条整合
git revert -m 1 1297c662da36ce19237ba1684e84174b7cd7d86e   # main 回到 2e402c00 的树
# 或只回本整合新增的两条
git revert --no-edit 16594f50 97ed769d
# 三路各自回退见同目录 A.md / B.md / C.md
```

无数据库迁移、无配置变更、无持久化字段新增；人工验证缓存仍是原
`data/rankings-cache.json` 结构，回退不需要清理数据。