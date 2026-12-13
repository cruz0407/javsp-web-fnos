# #168 收尾：JavLibrary 榜单快照开关合入最新 main

- 仓库：`cruz0407/javsp-web-fnos`
- 基线：`main` = `ad138b7533bf6cd6b186df6abd1cbe5c9ff11d1d`（含 #167 A+B；`git ls-remote` 同左）
- 输入：`feat/168-snapshot-toggle` = `200ee12707c1d5eaccdf1309ad0851e66bba02c8`
- 整合分支：`feat/168-integration`
- 部署：**未部署 NAS**，未改 NAS compose/变量，未触发部署流程。

## 1. 输入与祖先核对

| 输入 | 登记 SHA | `git ls-remote` 实际 | 结果 |
| --- | --- | --- | --- |
| 基线 `main` | `ad138b75` | `ad138b7533bf6cd6b186df6abd1cbe5c9ff11d1d` | 一致 |
| 168 `feat/168-snapshot-toggle` | `200ee127` | `200ee12707c1d5eaccdf1309ad0851e66bba02c8` | 一致 |

- 168 分支的 merge-base 是 `a3948432`，即当前 main 的祖先（落后 198 个提交）；
  分支自身从陈旧主线切出，但只新增 4 个提交（1 个 #167 B 合并 + 3 个 168 提交），
  不构成对主线的回退。
- `git log --oneline origin/main..feat/168-snapshot-toggle` 只有：
  `200ee127`、`bc7e1069`、`e68a85ee`、`2274a8ef`（merge #167 B）、`12856056`。
- `2274a8ef` 的第二父是 `58e0624f`（#167 B），该提交已经通过 `b6c0490d` 进入 main，
  因此重放时丢弃该合并提交，只重放 168 自己的 4 个提交（rebase 语义，不保留
  `2274a8ef` 的空合并）。`58e0624f` 的月份选择代码本来就在 main 上。

## 2. 重放记录（`feat/168-integration`，从 `origin/main` 起）

| 顺序 | 原提交 | 新提交 | 内容 | 冲突 |
| --- | --- | --- | --- | --- |
| 1 | `12856056` | `b60ffb0f` | 前端纯逻辑红测、后端快照隔离测试、`A.md` | 无 |
| 2 | `e68a85ee` | `2bd3302d` | `snapshot-toggle.ts` + `Explore.tsx` 视图接线 | 1 处 |
| 3 | `bc7e1069` | `00d561e3` | 桌面/手机真浏览器用例与截图 | 无 |
| 4 | `200ee127` | `67a0f00f` | `B.md` | 无 |

唯一冲突在 `frontend/src/pages/Explore.tsx` 的 `Rankings` 开头：main 侧已有 #167 的
`refreshAbort`（刷新中断）和 #163 的 `reloadAfterVerification`，168 侧新增
`wantedComplete` / `chooseSnapshot`。解决方式：三者在位，`refreshAbort` 保留在
main 的位置（`refresh` mutation 之前），168 的 `wantedComplete` effect 紧随其后，
删除 168 已废弃的 `view` state。

重放后与 168 分支 tip 的树差异只有两行搬动（`refreshAbort` 声明位置），逻辑等价：

```text
$ git diff feat/168-snapshot-toggle HEAD -- frontend/src
- (setView/refreshAbort 原位)
+ refreshAbort / wantedComplete / chooseSnapshot
... 仅此一处
```

与 main 的差异（18 个文件，+1141 / −17）：

```text
A docs/previews/next-snapshot-toggle/*            (11 张截图 + measurements.json)
A docs/superpowers/reports/2026-12-13-168/A.md
A docs/superpowers/reports/2026-12-13-168/B.md
A frontend/src/features/discovery/snapshot-toggle.ts
M frontend/src/pages/Explore.tsx
A frontend/tests/ranking-snapshot-toggle.browser.cjs
A frontend/tests/ranking-snapshot-toggle.test.ts
A tests/test_ranking_snapshot_toggle.py
```

`git diff --stat origin/main HEAD -- javsp_web` 为空：**后端产品代码零改动**，
#167 A 的 `javranking.py` / `discovery_api.py` 与 #163 的验证端点均未被触及。

## 3. 契约验证

### 3.1 前端纯逻辑（`frontend/tests/ranking-snapshot-toggle.test.ts`）

覆盖并同轮转绿：JavLibrary 高评价/最想要 × 月榜/总榜四个 `source:period` 互不影响、
默认有旧快照即显示旧快照、开关快速切换以最后一次为准、`localStorage` 持久与重新挂载、
存储损坏回落默认、关闭后立即允许完整榜请求、晚到 first-page 只供数据不抢视图、
验证结果只属本周期、清除一个榜单不影响其他。

### 3.2 后端缓存隔离（`tests/test_ranking_snapshot_toggle.py`，4 个测试）

四个 JavLibrary 榜同时存在完整榜与首页快照、8 个键互不覆盖；首页快照导入不重写完整
榜单历史、第二次只替换快照；`import_verified()` 只写 `import_origin=verification` 的
首页快照；javdb 完整缓存不受影响，非法周期仍被拒绝。

### 3.3 命令与结果（整合树上、最后一处提交之后）

```text
frontend$ npm run typecheck     → 通过（tsc --noEmit，无输出）
frontend$ npm test              → tests 160 / pass 160 / fail 0（539.65ms）
frontend$ npm run build         → vite build ✓ built in 3.23s
$ python -m pytest tests/test_ranking_snapshot_toggle.py tests/test_ranking_import.py \
    tests/test_discovery_verification.py tests/test_discovery_subscriptions.py -q
  → 43 passed, 20 subtests passed in 8.79s
$ python -m pytest tests/test_manual_browser_api.py -q   → 13 passed in 0.99s
```

## 4. 浏览器验证（Playwright，桌面 1440×900 / 手机 390×844）

### 4.1 快照开关：3 轮 × 双视口

```text
frontend$ node tests/ranking-snapshot-toggle.browser.cjs   ×3
run 1: desktop/mobile passed   run 2: desktop/mobile passed   run 3: desktop/mobile passed
```

每轮断言（`errors` 数组为空）：

| 场景 | 断言 |
| --- | --- |
| 默认 | 显示旧首页快照；`aria-pressed` 快照=true；**零**完整榜请求；`localStorage` 为空 |
| 关闭开关 | 立即出现 `FULL-TOP-M`；只剩一条非 refresh 的 `period=monthly` 请求；存 `{"javlibrary_top:monthly":false}` |
| 另一周期 | 切到总榜仍显示快照、无新请求；关闭后存 `{"javlibrary_top:monthly":false,"javlibrary_top:all":false}` |
| 切回月榜 | 沿用存储选择，直接显示已取回的完整榜 |
| 重开快照 | 旧快照原样显示，完整榜仍在内存；存储回到 `true` |
| 另一 JavLibrary 榜 | 独立持有开关，默认仍是快照 |
| 刷新/重载后晚到探测 | 延迟 first-page 响应、reload 后仍停完整榜，探测不抢回视图；同一数据仍可切回首屏 |
| 验证结果同周期 | `人工验证恢复 · 首页快照` 只出现在本榜本月，切榜、切周期后均不出现 |

截图：`docs/previews/next-snapshot-toggle/`（重跑会重写截图像素与端口，已恢复为提交版）。

### 4.2 #167 月份选择与旧来源回归

```text
frontend$ node tests/monthly-ranking.browser.cjs
desktop: monthly picker, cancellation, same-month fallback, tabs, keyboard and privacy passed
mobile:  monthly picker, cancellation, same-month fallback, tabs, keyboard and privacy passed
```

月度来源「来源/月份」下拉、月份即 URL `period`、快速切月取消旧请求、同月回退、
页签与键盘可用、隐私模式无 `localStorage` 异常，双视口均通过。`docs/previews/next-monthly-ranking`
被重写后已恢复为 #167 提交版本。

## 5. 未验证

- 未连真实 JavLibrary 站点做抓取（开关只影响前端视图选择；后端快照/完整榜写入由
  pytest 覆盖）。真实站点依赖浏览器扩展回传，本轮不触发。
- 未部署 NAS。