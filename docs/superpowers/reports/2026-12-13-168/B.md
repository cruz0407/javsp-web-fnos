# 168-B：快照开关实现、#167 合并与真浏览器验证

基线：`feat/168-snapshot-toggle@12856056`（含 A 轮测试）+ `#167 B`
`feat/167-B-frontend@58e0624f3abc176a555956b35c0c959561aa1f40`。
本轮只改前端视图接线，未改 `javsp_web` 后端、CSS、协议或部署。

## 提交

| 提交 | 内容 |
|---|---|
| `2274a8ef1291d38e39dbd7b81e1ae855a7ca1f24` | merge(168)：`#167 B` 月份选择 tip，保留月份选择、刷新中断与验证恢复接线 |
| `e68a85ee9d7d38b83c98ee68734add32c75f2669` | feat(168)：按 `source:period` 持久化快照开关，关闭即拉实时完整榜 |
| `bc7e1069bfc0f913ba9a072cf741662ba432f941` | test(168)：桌面/手机真浏览器切换、持久化、晚到探测与验证同周期 |
| 本报告 | docs(168)：实现、验证与未验边界 |

## 合并 #167 B

`58e0624f` 只领先 `a3948432` 一个提交，与 168 分支唯一的冲突在
`frontend/src/pages/Explore.tsx` 的 `Rankings` 开头：`#167` 加入
`refreshAbort` 刷新中断，168 基线加入 `reloadAfterVerification`。两者都保留，
合并提交只包含 `#167` 的月份选择、取消旧月份请求和相关测试/截图；
快照开关在下一个提交单独落地，`Explore` 之外无冲突。

`#167` 回归：

```text
frontend$ npm test                      → 160 pass（含 ranking-periods 24 断言）
frontend$ node tests/monthly-ranking.browser.cjs
desktop: monthly picker, cancellation, same-month fallback, tabs, keyboard and privacy passed
mobile: monthly picker, cancellation, same-month fallback, tabs, keyboard and privacy passed
```

该浏览器测试会重写 `docs/previews/next-monthly-ranking`（端口号与截图字节），
重跑后已恢复为 `#167` 提交的原始文件，本轮不改 `#167` 证据。

## 实现

### `frontend/src/features/discovery/snapshot-toggle.ts`（新增）

纯函数模块，契约与 A 轮红测一致：`SNAPSHOT_STORAGE_KEY =
'javsp-web.ranking-snapshot'`，键为 `source:period`，值为布尔；存储不可用、
JSON 损坏、非布尔值一律回落到默认 `true`（有旧快照就看旧快照）。
`snapshotChoice` 同时给出视图与是否需要立即请求完整榜：

| 偏好 | 有快照 | first-page 在途 | 视图 | 拉完整榜 |
|---|---|---|---|---|
| 默认(true) | 是 | 任意 | 首页快照 | 否 |
| 默认(true) | 否 | 是 | 完整榜（等待探测） | 否 |
| 默认(true) | 否 | 否 | 完整榜 | 是 |
| 关闭(false) | 任意 | 任意 | 完整榜 | 是 |

### `frontend/src/pages/Explore.tsx`

- 删除独立的 `view` state 与「快照一变化就 `setView('first_page')`」的 effect；
  视图由 `preference + snapshot + firstPage.isLoading` 推导，晚到的 first-page
  响应只提供数据，不再抢回视图。
- `useApi` 的完整榜路径改为 `choice.fetchComplete ? path : null`。关闭开关后
  即使旧快照还在、first-page 仍在加载，也立即按 `source+period` 发实时
  `GET /api/discovery/rankings`（不带 `refresh=true`），并跳过快照优先与
  扩展导入的视图抢占。
- 开→关的瞬间用 `wantedComplete` ref 触发一次 `query.refetch()`，绕开 15s
  `staleTime` 返回旧缓存；`更新榜单` 成功时把 ref 与偏好一起置为完整榜，
  避免刷新后再多发一次请求。
- 按钮改为 `首页快照` / `上次完整榜单`（无缓存时标「实时读取」，不再禁用）；
  标签数量取 `query.data ?? cachedComplete`。
- 保留并复用 `#167` 的 `rankingPaths`、月份选择、`refreshAbort` 与
  `reloadAfterVerification`；验证结果仍只失效当前 `source+period` 的两条
  query，并按开关决定显示快照还是完整榜。
- 不新增任何删除逻辑：重新打开开关仍显示旧首页快照；首页快照导入/验证恢复
  仍只写 `:first_page` 键，不重写完整榜历史；完整导入/完整刷新按原协议删除
  首页快照。

## 验证

```text
frontend$ npm run typecheck                          → tsc --noEmit 通过
frontend$ npm test                                   → 160 tests, 160 pass, 0 fail
  （含 tests/ranking-snapshot-toggle.test.ts 8 个用例由红转绿）
frontend$ npm run build                              → vite build ✓ 3.25s
frontend$ node tests/ranking-snapshot-toggle.browser.cjs   → 连续 3 次通过
desktop: snapshot default, instant live board, per-board persistence, reload and late probe passed
mobile:  snapshot default, instant live board, per-board persistence, reload and late probe passed

python -m pytest tests/test_ranking_snapshot_toggle.py tests/test_ranking_import.py \
  tests/test_discovery_verification.py tests/test_discovery_subscriptions.py -q
43 passed, 20 subtests passed
```

浏览器用例用 mock 的 `javlibrary_top`（高评价）/`javlibrary_wanted`（最想要）
× `monthly`/`all` 四块榜，覆盖：

1. 默认：有旧快照即显示旧快照，完整榜请求 0 次（旧行为）。
2. 关闭：立即发一次不带 `refresh=true` 的完整榜请求，旧快照行不再出现；
   `localStorage` 写入 `{"javlibrary_top:monthly": false}`。
3. 四块榜互不影响：总榜仍是快照，切回月榜沿用已记住的完整榜。
4. 重新打开：旧快照原样显示；再切完整榜仍能取回，历史未删。
5. 另一块榜（最想要）默认仍是自己的快照，未写入偏好。
6. 关闭状态刷新页面：先显示完整榜，延迟 1.5s 的 first-page 探测到达后视图
   仍停在完整榜（晚到响应不抢回），偏好持久。
7. 人工验证快照只出现在自己的 `source+period`，切到另一块榜/另一周期不可见。

截图与测量：`docs/previews/next-snapshot-toggle/`
（`desktop|mobile` × `snapshot-on`、`snapshot-off`、`second-board`、
`reload-complete`、`reopen-snapshot`，及 `measurements.json`，桌面 1440×900、
手机 390×844，无横向溢出）。

## 未验 / 边界

- 未连真实 JavLibrary 网络、未跑真实浏览器扩展回传；浏览器验证全部基于
  mock 榜单（隔离验证），真实来源的人机验证仍需人工在 NAS 上做。
- 未在物理手机或真实鼠标/触摸设备上手测；Chromium 视口与真实
  `localStorage`、真实 DOM 点击已验证。
- 未部署、未推 `main`/`latest`，未重建 Docker/飞牛镜像。
- 「不删历史」按现有协议：首页快照导入与验证恢复不重写完整榜；完整导入/
  完整刷新仍按原设计删除服务端首页快照，若要保留需另开后端变更。