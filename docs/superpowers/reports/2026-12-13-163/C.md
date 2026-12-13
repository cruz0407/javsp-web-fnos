# 163 C · 发现页等待触发与恢复

- 分支：`fix/163-C-frontend`（从 `origin/main` = `2e402c00d051aa55ad59634c71e7719c50959892` 开始）
- 对照：`a39484325a7ad2dd65b9e63481904b411d3de157`（人工验证合并前基线）
- 提交：
  - `2ee17c1` 红测：等待触发分类、队列门禁、单次退休与任务刷新
  - `27f8ef2` 浏览器用例：缓存榜单、排队会话、恢复后退休等待
  - `ccc920e` 实现：显式等待才提示，恢复后单次关闭
- 未推 `main`/`latest`，未部署，无数据迁移与配置改动。

## 复现

基线交互：JavDB 日榜已有上一次成功榜单（`/api/discovery/rankings` 在挑战时保留旧
`items` 并返回 `error_code=challenge` + `verification.available`）。页面已经显示
Rankings 卡片，但仍弹出“来源站要求人机验证”；管理员接管后验证中心按任意会话
`expires_at` 倒计时。正常日榜加载成功时，早先创建的等待会话仍留在
`GET /api/manual-browser`，中心继续显示“等待手动验证”，刷新后也会自动弹回。

四个独立原因：

1. `RankInfo` 只看 `verification.available`，不看当前是否已有榜单。挑战发生在后台
   刷新时，旧榜单和阻塞提示同时出现，标题仍是正常的 Rankings。
2. 中心恢复条件为 `sessions.length > 0`。`queued`、`opening`、`unknown` 和已过期
   会话都算“有会话”，刷新后自动 `showModal()`，倒计时随之出现；这些状态并不需要
   操作员。
3. 挑战等待没有前端生命周期。正常榜单恢复后没有人调用
   `DELETE /api/discovery/rankings/verification/{id}`，只能等后端 300 秒超时；
   刷新后请求 id 丢失，更无法关闭。
4. `VerificationNotice` 失效的键是 `['/api/discovery/rankings']` 与
   `['/api/discovery/rankings/first-page']`，而实际查询键是带
   `?source=...&period=...` 的完整路径，前缀永远不匹配；旧的在途响应也可能在
   恢复后覆盖新榜单。

红测先于实现：`frontend/tests/manual-verification-recovery.test.ts` 在实现前因缺少
`features/discovery/recovery.ts` 失败（`npm test` 133 项，1 项 fail）；浏览器用例
新增的缓存、排队、恢复场景在实现前分别会命中 `.verification-notice`、自动打开的
中心对话框和未收回的等待。

## 修复

触发条件（后端显式状态优先）：

- `verificationBlocked(chart)`：仅当 `verification.available === true` 且
  `error_code === 'challenge'` 且当前没有 `items` 时，渲染阻塞提示。
- `verificationInline(chart)`：同样有明确挑战、但已有旧榜单时，只渲染紧凑的
  “人工接管验证”行，不遮挡 Rankings，不自动打开中心。
- 登录、429、普通 403、断网、未收录、解析失败即使误带 `verification` 也不提示。
- 中心只在至少一个 `waiting`/`expiring` 会话时于刷新后恢复面板；`queued`、
  `opening`、`unknown`、已过期会话仍计入徽标，但不自动弹窗，也不显示桌面。

恢复：

- 新增 `frontend/src/features/discovery/recovery.ts`：
  - `rememberRankingVerification` / `storedRankingVerification` /
    `forgetRankingVerification` 以 `source:period` 为键持久化等待 id；刷新后直接
    轮询原记录，不再 POST 第二次。
  - `settleRankingVerification` 在榜单成功且无错误时读取并先移除等待 id，再发送
    一次 `DELETE`；在途集合去重，重复 effect/重复标签页不会重复提交。404 与瞬时
    失败忽略，后端仍按超时回收。
- `VerificationNotice`：
  - 挂载时从持久化恢复 id；`waiting/verifying` 才显示“窗口已就绪”和“在验证中心
    打开”；`starting` 只显示“正在确认验证状态”。
  - 终态清除持久化；404 清除并回到可接管状态；取消成功后同样清除。
  - 组件不再做无效的裸路径失效，恢复刷新统一交给 `Rankings` 的精确键。
- `Rankings`：
  - 正常榜单出现时调用 `settleRankingVerification`。
  - `reloadAfterVerification` 先 `cancelQueries` 再 `invalidateQueries`
    `[path]` 与 `[firstPagePath]`，避免旧响应覆盖新榜单、重复刷新同一来源/周期。
- 刮削任务面板：`sessionEnded(previous, current)` 为真时对当前任务
  `refresh()` 一次；首次挂载与同一会话轮询不触发。

## 前后对照

| 场景 | 修复前 | 修复后 |
|---|---|---|
| JavDB 日榜已有旧榜单，后台刷新遇挑战 | 榜单与阻塞提示同时出现 | 保留榜单，只显示紧凑接管行 |
| 刷新后仅有 `queued/opening` 会话 | 中心自动弹出并倒计时 | 不弹窗；徽标保留计数 |
| 管理员接管后正常榜单恢复 | 会话等待到超时，中心继续倒计时 | 收到正常榜单即单次 `DELETE`，中心计数消失 |
| 接管后刷新页面 | 请求 id 丢失，无法关闭 | 恢复原 id 继续轮询；已恢复则立刻退休 |
| 验证完成回原页 | 可能被旧在途响应覆盖 | 先取消在途查询，再按原 source/period 刷新一次 |

## E 接线 diff

`main.tsx`、`server.py`、全局 CSS 未改。E 不需要为本修复增加接线；现有挂载保持：

```diff
  <footer className="bottom-nav" inert={menu}>{navigation(undefined, true)}</footer>
  <div className="manual-verification-mount"><ManualVerificationCenter /></div>
```

- 事件名仍是 `javsp:manual-verification:open`，detail 仍为 `{ session_id }`。
- `frontend/src/features/manual-verification/index.ts` 导出未变；C 内部只新增
  `model.ts::hasActionableSessions`。
- 新增样式仅 `frontend/src/pages/Explore.css::.rank-verification-inline`，不进入
  全局 `style.css`。

## 验证（最后一次修改后）

```
npm --prefix frontend run typecheck
通过

npm --prefix frontend test
138 passed, 0 failed

python -m pytest -q tests/test_discovery_verification.py \
  tests/test_manual_browser.py tests/test_manual_browser_api.py
45 passed, 8 subtests passed

npm --prefix frontend run build
通过

cd frontend && node tests/discovery-verification.browser.cjs
discovery verification browser test passed

cd frontend && node tests/manual-verification.browser.cjs
manual verification browser checks: 6 groups passed
```

浏览器用例覆盖桌面 1440×900 与手机 390×844：

- 原挑战→接管→恢复→筛选保留、操作员无入口；
- 缓存榜单 `CACHE-001` + 挑战：无阻塞提示、无中心弹窗，只有紧凑接管入口；
- 挑战接管后切正常日榜并点“更新榜单”：等待会话 `DELETE` 恰好一次、徽标归零、
  中心不弹出、1.2 秒后旧响应未把提示带回；
- 预置 `queued` 会话并写入 `manual-verification.open=1`：刷新后对话框保持关闭，
  徽标为 1。

截图：

- `docs/previews/manual-verification-C/desktop-cached.png`
- `docs/previews/manual-verification-C/desktop-recovered-wait.png`
- `docs/previews/manual-verification-C/mobile-cached.png`
- `docs/previews/manual-verification-C/mobile-recovered-wait.png`

## 未验与限制

- 本机无容器 Chromium/Xvfb/noVNC，真实 Cloudflare 挑战与远程桌面未操作；
  浏览器测试用桩替代桌面，E 的容器验收仍是必需项。
- 未在真实 NAS 或生产数据上验证；未做跨标签页同时接管的强一致仲裁：后端按
  `source+period` 复用记录，正常榜单会以最后一次读取为准关闭等待。
- 倒计时仍直接使用服务端 `expires_at`，未校时；同机部署可接受。
- 手机为 Chromium 视口模拟，未覆盖真实 iOS/Android 软键盘与双指缩放。

## 回退

```bash
git revert ccc920e   # 实现
git revert 27f8ef2   # 浏览器用例
git revert 2ee17c1   # 红测
```

或直接回到 `2e402c00d051aa55ad59634c71e7719c50959892`。无迁移、无配置、无部署副作用。