# #167 整合：JavRanking DMM 月度榜单（后端 + 月份选择器）

- 仓库：`cruz0407/javsp-web-fnos`
- 基线：`main` = `cc4b3a6d7c21a77be93855aa0b0d884b8e4d12a5`（2026-12-14 `ls-remote` 同左）
- 整合分支：`feat/167-integration`（候选 `b6c0490dffab09f62564f005c2ed35f3147a2b3f`）
- 合并后 `main` SHA 与 CI、镜像 digest：见第 7、8 节
- 部署：**未部署 NAS**，未改 NAS compose/变量，未触发任何部署流程。

## 1. 输入与 ancestor 核对

| 输入 | 任务书 tip | `git ls-remote` 实际 | 结果 |
| --- | --- | --- | --- |
| 基线 `main` | `cc4b3a6d` | `cc4b3a6d7c21a77be93855aa0b0d884b8e4d12a5` | 一致 |
| A `feat/167-A-backend` | `6fb26fb48f3918b9f5bcecbeae23f1561a452d77` | 同左 | 一致 |
| B `feat/167-B-frontend` | `58e0624f3abc176a555956b35c0c959561aa1f40` | 同左 | 一致 |

- A、B 的 merge-base 都是 `a3948432`，而 `a3948432` 是基线 `cc4b3a6d` 的祖先
  （`git rev-list --count a3948432..cc4b3a6d` = 187）。即两条特性分支从陈旧的主线切出，
  但仍是基线的**严格后代祖先链**，可做普通三路合并。
- 合并后逐条核对：`git merge-base --is-ancestor <tip> HEAD` 对
  `cc4b3a6d`、`6fb26fb4`、`58e0624f` 全部通过。
- 三路合并的实际差异只有 A∪B 的 17 个文件（`git diff --name-status cc4b3a6d..HEAD`），
  +1034 / −36，没有任何主线文件被额外改动或回退。

## 2. 合并记录

```
d455911f merge(167): A backend DMM monthly board
b6c0490d merge(167): B frontend DMM monthly period picker
```

- A 合入无冲突。
- B 只在 `frontend/src/pages/Explore.tsx` 冲突一处：主线（#163 人工验证）新增
  `VerificationNotice` / `rankingRecovered` / `reloadAfterVerification`，
  B 改动了同一段上下文（`refreshAbort` 取消上一次刷新）。
  解决方式：两者都保留，`refreshAbort` 在前，`reloadAfterVerification` 紧随其后；
  B 的 `ranking-periods.ts`（`resolvePeriod` / `periodOptions` / `rankingPaths`）
  与主线的验证提示、错误码标签、`onVerified` 回调共存。

### 2.1 合并期风险：A 的陈旧基线与 #163 人工验证

A 基于 `a3948432`，其树中**没有** #163 的 `discovery_api.py` 人工验证端点。若把
`git diff cc4b3a6d..6fb26fb4` 误当作“A 删除了验证功能”，会得出错误结论：

- 该 diff 是“主线 → A 树”的整树差异，包含 187 个主线提交的反向内容。
- 实际三路合并以 `a3948432` 为 base，主线侧的验证代码并非 A 的删除，得以保留。

核对证据：

- `git diff cc4b3a6d..HEAD -- javsp_web/discovery_api.py` 只有 9 增 4 删，
  即 provider/`javranking_sync` 接线；`start_ranking_verification`、
  `_attach_verification`、`RANKING_SOURCE_PERIODS` 等全部在位（第 685–968 行）。
- `git diff 6fb26fb4 HEAD -- javsp_web/javranking.py` 为空：月度实现与 A tip 完全一致，
  主线未改过该文件。
- `tests/test_discovery_verification.py`、`tests/test_discovery_priority.py`、
  `tests/test_manual_browser_api.py` 在合并树上 38 passed。

## 3. 契约与真实后端验证

启动合并树（`JAVSP_WEB_DATA_DIR=C:/tmp/167data python -m uvicorn javsp_web.server:app`，
空数据目录，2026-12-14 全量冷启动），用 `probe_backend.py` 采集，原始数据见
`evidence-backend.json`。

| 项 | 期望 | 实测 |
| --- | --- | --- |
| 来源注册 | 新来源 `javranking_dmm_monthly`，9 个月份，新到旧 | 9 个：`2026-11,2026-10,2025-12,2025-11,2025-10,2025-09,2025-08,2025-07,2025-06`；`default_period=2026-11` |
| 2026-11 | 100 条，完整 | 200 / 100 条 / `is_complete=true` / `stale=false` / 首位 `SNOS-461` |
| 2026-10 | 92 条，含缺位 | 200 / 92 条；缺失名次 `6,8,19,23,30,32,70,87` |
| 2026-09 | 目录外（原站 `.md` 404） | 422 `不支持的榜单周期`，未发抓取请求 |
| 2026-12（未来月） | 未发布 | 422 `不支持的榜单周期` |
| 非法周期 | `2026-13`、`2026-1`、`2026/10`、`1999-12`、空串 | 全部 422 `不支持的榜单周期` |
| 跨年 | 2025-12 可用 | 200 / 86 条，URL `…/dmm-monthly-2025-12/` |
| 原站链接 | `https://javranking.cc/zh-hans/rankings/dmm-monthly-YYYY-MM/` | 11/10/2025-12 三条 URL 与月份一一对应 |
| 缓存键 | 共享 `RankingCache` 的 `source:period` | `rankings-cache.json` 出现 `javranking_dmm_monthly:2026-11`、`:2026-10`、`:2025-12` 等 |
| 缓存时间 | 命中缓存不重抓 | 两次 2026-10 均 0.01s，`fetched_at` 相同 |
| 刷新 | `refresh=true` 重抓当月 | 1.41s，`fetched_at` 变更，仍 92 条 |
| 并发（同月） | 6 线程只抓一次 | 2025-08 冷启动 6 并发：6×200、86 条，`fetched_at` 只有 1 个取值 |
| 并发（跨月） | 各月互不串 | 2025-07 / 2025-06 各 3 并发：各自单次抓取（97 / 91 条），无交叉 |
| 目录持久化 | `javranking-months.json` | 首次读取后落盘，含 9 个月份与时间戳 |
| 调度 | 只刷 4 个固定榜 + 当前/最新月 | 由 A 的注入时钟测试覆盖（`test_javranking.py`），未等真实 cron |

## 4. 保留项回归（原四来源、周榜缓存、订阅）

- 来源列表仍含原四条：`javranking_dmm_weekly`、`javranking_weekly_hot`、
  `javranking_javlibrary`、`javranking_awarded`，周期都是 `all`。
- 真实后端：`javranking_weekly_hot` 200 / 250 条 / 1.56s；
  `javranking_javlibrary` 200 / 250 条 / 1.66s；缓存键仍为 `…:all`。
- **上游变化（非本次回归）**：`https://javranking.cc/zh-hans/rankings/dmm-weekly.md`
  现在返回 404（同目录 `…/dmm-weekly/` 页面仍 200），因此
  `javranking_dmm_weekly` 抓取报 `JavRanking 返回 HTTP 404`（502）。
  该周榜代码与 URL 构造在合并前后完全一致（`git diff cc4b3a6d HEAD -- javsp_web/javranking.py`
  只含月度新增），属于站点撤掉该 `.md` 的既存状况，不是 #167 引入。
- 订阅：`POST /api/subscriptions`（film `SNOS-461`）201，`GET /api/subscriptions` 返回该记录；
  切到 2026-10 月度榜后订阅列表内容不变。`/api/subscriptions` 本身不含月份字段，
  与月度榜互不影响。

## 5. 前端与浏览器验证

命令（`frontend/`）：

```
npm run typecheck   # tsc --noEmit 通过
npm test            # 152 tests, 152 pass, 0 fail
npm run build       # vite build ✓ built in 3.84s
node tests/monthly-ranking.browser.cjs   # desktop/mobile 均 passed（B 的 mock 用例）
```

真实后端浏览器验证（`browser_check.cjs`，桌面 1440×900 / 手机 390×844），
36/36 通过，原始结果 `evidence-browser.json`，截图在 `shots/`：

- 月份下拉按新到旧（`2026年11月` 在首位），默认选中最新月，`#167` 月份即 URL `period`。
- 11 月标题 `JavRanking · DMM 月度热销 · 2026年11月 … 100 部`，首 5 个番号与 API 一致；
  10 月 `92 部`，首 5 个番号与 API 一致。
- `来源页面 ↗` 指向对应月份原站 URL，`target=_blank`；`更新时间` 与缓存时间一致。
- `更新榜单` 发出的请求带 `source=javranking_dmm_monthly&period=2026-10&refresh=true`，
  刷新后仍是 10 月、链接仍为 `dmm-monthly-2026-10/`。
- 快速 11 → 10 → 11 切换后停在 11 月、100 条，番号集合等于 11 月 API 结果，没有混月。
- 旧来源：`JavRanking · 本周热播` 切回后仍渲染 `总榜 … 250 部`。
- 「订阅」页签不出现月份控件，切月不影响订阅。
- 手机视口无横向溢出（`scrollWidth == innerWidth`）。

## 6. 新增/沿用的文件

- 后端（A）：`javsp_web/javranking.py`、`javsp_web/discovery_api.py`、
  `tests/test_javranking.py`（+242 行）、`docs/reports/javranking-dmm-monthly-20261214.md`。
- 前端（B）：`frontend/src/ranking-periods.ts`、`frontend/src/pages/Explore.tsx`、
  `frontend/tests/ranking-periods.test.ts`、`frontend/tests/monthly-ranking.browser.cjs`、
  `docs/previews/next-monthly-ranking/`。
- 本整合分支未新增产品代码，只解一处前端冲突；上面的 `probe_backend.py`、
  `browser_check.cjs`、`evidence-*.json`、`shots/` 是验证产物。

## 7. 候选同 SHA CI 与合并 main

- 候选：`feat/167-integration` = `11bad1d96cf345c56a2833a3ee10e6f94b91f62e`
  （含全部验证证据与报告初稿）。
- 候选 CI：run `49139151907`（`workflow_dispatch` on `feat/167-integration`）**success**，
  18 个步骤全绿，含 `Real desktop acceptance (Chromium/Xvfb/x11vnc/noVNC)`、
  `Manual verification regression in the built container`、容器内前端 typecheck/单测；
  分支非 main，`Push verified container` 按设计 **skipped**。
- 合并 main：`git fetch origin main` 仍为 `cc4b3a6d`，普通双父合并
  （tree 与候选相同，`HEAD^{tree}` = `0eae53dadfe634598a230935246bde336dfcf4a6`），
  main = `99fac39aec2889178265c9069ebe01aacddd4209`。
- 同 SHA main Actions：run `49140436966`（push main，`99fac39`）**success**，关键步骤：

| 步骤 | 结论 |
| --- | --- |
| Frontend typecheck and unit tests | success |
| Manual verification regression in the built container | success |
| Real desktop acceptance (Chromium/Xvfb/x11vnc/noVNC) | success（`manual verification container acceptance passed`） |
| Rehearse isolated upgrade and rollback | success（`upgrade/restart/rollback passed`，delta 65650 字节） |
| Push verified container | success |
| Compare last published image size | skipped（无上一发布基线可比） |

- 镜像大小：`javsp-web-fnos:verify` **489099667** 字节（上次发布 489090818，+8849）；
  `javsp-web-fnos:sakura-verify` **509038218** 字节（上次 509029396，+8822）。
- 标签与 digest（`ghcr.io/cruz0407/javsp-web-fnos`，匿名 manifest 核对）：

```
latest          sha256:e46be15299b6d78624a461fb7326aa8137c6f5542954d75b295f8ef0aa1d0a96
sha-99fac39     sha256:e46be15299b6d78624a461fb7326aa8137c6f5542954d75b295f8ef0aa1d0a96
labels          org.opencontainers.image.revision=99fac39aec2889178265c9069ebe01aacddd4209
```

- `latest` 与 `sha-99fac39` 指向同一 manifest；每次向 main 推送（含本报告的文档提交）
  都会重打这两个 tag，digest 随提交变更，代码内容不变。
- 记录上述 CI 的文档提交 `d41ed6fe`（run `49141829864`）同样 **success**，
  关键步骤与 `99fac39` 一致（真实桌面验收、升级回滚、`Push verified container`）；
  该提交 `verify` 489099674 字节、`sakura-verify` 509038223 字节（仅标签长度差 7 字节），
  镜像：

```
latest          sha256:2bd11b5fff85e6d2d78a06113ca2d70e7daf04f8d6f09a7c80a1f6679512921b
sha-d41ed6f     sha256:2bd11b5fff85e6d2d78a06113ca2d70e7daf04f8d6f09a7c80a1f6679512921b
labels          org.opencontainers.image.revision=d41ed6fe4d051905cb7098383e8bd6cc4fbc3206
```

- 未部署 NAS：没有触发 NAS compose、没有改 NAS 变量。

## 8. 未验证

- 真实 cron 到点的长时运行（调度只由注入时钟的单测覆盖）。
- 月度页真实封面数量未逐条核对（复用既有封面增强；封面失败不覆盖榜单）。
- `javranking_dmm_weekly` 因上游 `.md` 404 无法验证线上数据，仅确认代码路径未变。
- NAS 部署按任务书不做。