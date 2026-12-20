# 210 — 剧照空白修复与 30 部真实分页回归证据

- 分支：`cruz0407/halfgo-210`，基线 `2318a8cd`（`fix(209/210): 移除 SharedDecode 共享解码表`）。
- 范围：仅本机 `127.0.0.1` + `scripts/bench_cold_detail.py` 生成的虚构媒体夹具（30 部 × 12 张 1280×720 剧照）；
  **未碰 NAS、未碰 8090/8092 部署、未读桌面或 HAR**。工作区原有修改全部保留。
- 证据 JSON：`docs/reports/210-film-stills-blank.json`（`exit=0`、`browser.ok=true`、四个场景全过，含 30 部影片逐片日志）。

## 1. 复现与根因

1. 在 `2318a8cd` 用夹具复现「剧照空白」：列表概览（`library_films.summary` 经同组 sibling 任务合并）给出
   `updated_at = 2026-12-12T18:16:31+08:00`，详情 `tasks.payload` 给出 `2026-11-29T05:39:59+08:00`，同一影片版本翻转。
2. 旧 `FilmStills` 在 `sliceKey = id|updated_at|finished_at` 变化时清空 `wanted/requested/inflight`，
   但 `IntersectionObserver` 的 effect 依赖里没有 `sliceKey`：旧观察器早已把这些卡片报告为 intersecting，
   清空后不会重新 `observe()`，`wanted` 永远为空 → 12 个 `.still-pending` 占位。
3. 原 30 部脚本的第二个问题：影片库每页只渲染 12 张卡（`pageSize = 12`，滚动/「加载更多」翻页），
   脚本按 `nth(index)` 直接点第 13–30 张导致超时；改成 `% 12` 又只会重复打开前 12 个 ID，不符合「实际打开 30 个不同 ID」。

## 2. 修复内容

**前端（`frontend/src/`）**

- `features/film/stills.ts`：抽出 `stillSliceKey(task)` 作为剧照代际键（`id|updated_at|finished_at`），补 `finished_at` 变化用例。
- `features/film/FilmStills.tsx`：
  - 代际变化时在 **render 阶段** 重置 `wanted/requested/inflight`（React “adjust state on prop change”），
    旧切片在同一次 commit 卸载，不会先按旧 `requested` 挂出新版本图片。
  - 在 render 阶段递增 `generation`；`IntersectionObserver` effect 依赖加入 `sliceKey`，重置后重新 `observe()` 所有卡片；
    观察器回调同时检查 `live && observerGeneration === generation.current`。
  - `<img>` 的 `onLoad/onError` 走 `release(index)`，回调捕获创建时的 `activeGeneration`；
    旧代际的延迟事件不能为新代际放行或释放名额（旧事件隔离）。
  - 切片 `Artwork` 传 `cancelOnUnmount`：代际切换/离开影片时真正取消在途切片请求。
- `ui.tsx` `Artwork`：新增可选 `cancelOnUnmount`，卸载清理时 `removeAttribute('srcset')` + `removeAttribute('src')`。
  实测 Chromium 仅把 `<img>` 移出 DOM **不会**取消在途 HTTP 请求（仍会跑完），清 `src` 才会得到 `ERR_ABORTED`；
  这正是版本翻转/快速切换时旧 2 个请求与新 2 个请求重叠（峰值 3–4）的原因，修复后线缆并发峰值保持 2。

**回归脚本（`tests/film_stills_regression_browser.cjs`、`scripts/bench_film_stills_regression.py`）**

- 分页/滚动加载完整影片库（滚到底触发下一页，8s 内未增长则回退点「加载更多」），断言 30 张唯一卡片；
  按卡片真实 `#/film/<id>` 链接点击，逐片校验 `location.hash` 等于目标 ID，**30 个不同 ID 全覆盖**（不再重复 12 张）。
- 每部影片输出一行进度（`id/opened/cells/pending/stale/cards/ms`）；所有步骤与稳定等待默认 **8 秒超时**
  （`--timeout-ms=8000` / `page.setDefaultTimeout(8000)`），超时即记录 `dumpState`、网络计数快照与 `*.timeout.png` 截图。
- 断言：真实可见解码（含 `img.decode()` 与可见区域解码计数）、版本切换（列表/详情时间戳必须不同，最终切片 URL 的 `v` 等于详情时间戳）、
  横滚（`scrollLeft > 0` 后右侧可见图解码）、热二击（重开请求 ≤ 12 且无占位）、快速切换（30 部逐片、含 3 次立即重入、
  1/11 注入 abort + 1/5 延迟 180ms，逐步检查 `stale=0` 无跨片残留）、并发峰值 ≤ 2（DOM 准入与浏览器 Resource Timing 双口径）、无占位/无跨片图。
- 延迟注入的 route handler 捕获已取消请求的 `Route is already handled`，避免测试进程因旧代际取消请求而异常退出（exit 1）。
- `scripts/bench_film_stills_regression.py`：`--timeout-ms` 默认 8000，报告附带服务日志尾部与浏览器 JSON。

## 3. 验证结果

**构建与单测**

| 命令 | 结果 |
| --- | --- |
| `cd frontend && npm run typecheck` | exit 0（`tsc --noEmit` 无输出） |
| `cd frontend && npm run build` | exit 0，vite 构建成功（`app.js 366.55 kB`；`✓ built in 30.68s`） |
| `cd frontend && node --experimental-strip-types --disable-warning=ExperimentalWarning --test tests/*.test.ts` | **204 pass / 0 fail**（含 8 个 film-stills 用例） |
| `cd go && go build -o /tmp/javsp-go-210-stills.exe .` | exit 0（Go 代码未改，二进制对应 `2318a8cd`） |

**真实浏览器回归（Chromium/Playwright，`tests/film_stills_regression_browser.cjs`）**

夹具：30 部虚构影片 × 12 张 1280×720 剧照，`diverge=30`（每部都有更新的 sibling 预览任务行，复刻生产版本翻转）；冷启动 Go 服务。
全量 seed（`[seed] 30 films x 12 stills 1280x720 in 20.0s`）与复用夹具复跑均为 exit 0；下表数字取自提交的证据 JSON。

| 场景 | 结果 | 关键证据 |
| --- | --- | --- |
| `flip` 版本切换 | PASS | 列表 `v=2026-12-12T18:16:31` ≠ 详情 `2026-11-29T05:39:59`；请求序列覆盖旧/新两个版本；最终切片 `v=2026-11-29T05:39:59`；cells=12、pending=0、decoded 12/12、可见 8/8 解码、foreign=0；并发峰值 DOM/Resource Timing 均为 **2**（旧代际 2 个请求被 abort） |
| `scroll` 横滚 | PASS | `scrollLeft=880`（`scrollWidth 2012` / `clientWidth 1132`）；cells=12、pending=0、decoded 12/12、可见 9/9 解码、foreign=0；线缆峰值 **2** |
| `hot` 热二击 | PASS | SPA 返回后重开同一片：cells=12、pending=0、decoded 12/12、可见 8/8；切片请求 **0** 次，峰值 **0** |
| `rapid` 快速切换 30 部 | PASS | 分页加载 **30** 张唯一卡片；逐片打开 **30/30 个不同 ID**（`expected===opened` 全部一致，含 3 次立即重入）；30 步 `stale=0`；共 74 次切片请求、72 次失败（旧代际取消 + 注入 1/11 abort）；移除注入路由后重开最后一片：cells=12、pending=0、decoded 12/12、可见 8/8、foreign=0，最终稳定耗时 1838ms，线缆峰值 **2** |

**旧事件隔离审查结论**

- 观察器：旧代际回调在 `live=false` 或 `observerGeneration !== generation.current` 时直接丢弃，无法回填新代际的 `wanted`。
- 图片事件：`onLoad/onError` 的 `release()` 按创建时 `activeGeneration` 判别；旧代际延迟事件不能释放新代际的 `inflight` 槽位；
  清理期间还会主动清空旧 `<img>` 的 `src/srcset`，在途请求变 `ERR_ABORTED`（flip 2 个、rapid 旧片若干），不再占用连接。
- 重复打开/快速切换：30 步逐片 DOM 检查无其他影片 ID 的图片（`stale=0`），最终重开解码 12/12；无占位、无错片残留。

## 4. 复现命令

```bash
# 前端类型检查 / 单测 / 构建
cd frontend
npm run typecheck
node --experimental-strip-types --disable-warning=ExperimentalWarning --test tests/*.test.ts
npm run build

# Go 二进制（源码未改，对应 2318a8cd）
cd ../go && <go-sdk>/go/bin/go.exe build -o /tmp/javsp-go-210-stills.exe .

# 30 部 × 12 剧照，本地虚构夹具，8 秒超时取证，并发 2
cd ..
python scripts/bench_film_stills_regression.py --films 30 --stills 12 \
  --concurrency 2 --timeout-ms 8000 \
  --go-binary /tmp/javsp-go-210-stills.exe \
  --report docs/reports/210-film-stills-blank.json
```

`--keep-work` 可保留 `fixture/`；`--reuse` 可复用已 seed 的夹具复跑。未发生 8 秒超时（失败路径会写入 `*.timeout.png`
与 `dumpState`/网络快照；本次全绿，无超时截图）。