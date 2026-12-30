# 314 · 合并 312 分类自动加载到 Lumen/313 main 并回归

## 0. 基线、范围与交付

- 仓库 `cruz0407/javsp-web-fnos`；worktree `C:\Users\CRUZ\orca\workspaces\javsp-web-fnos\oscar`，分支 `cruz0407/fix-javsp-category-premature`。
- 合并前：`HEAD = dec013c3`（312 分类自动加载填充视口，基线 `c4be1cda`）；`git fetch origin main` 后 `origin/main = 0f2a0b02`（含 `1ac894a0` 312 Lumen Glass + `0f2a0b02` 313 本地 tag 回退）。
- 合并后：`2ece2778 Merge remote-tracking branch 'origin/main' into cruz0407/fix-javsp-category-premature`，与 `origin/main` 为 `0 behind / 2 ahead`。
- 范围：只改 JavSP 前端/测试/文档；未 push、未部署、未改动生产 NAS、容器、镜像或数据。

## 1. 合并与冲突解决

### 1.1 合并方式

`git merge origin/main --no-edit`（保留双方提交历史的可审计合并，未 rebase、未丢弃 312 功能与测试）。

### 1.2 冲突：0 个

`git merge` 无冲突标记、无人工取舍。两侧改动在 `frontend/src/style.css` 落在互不重叠的区域：Lumen（312/311/310）重写了 token 与组件规则，分类自动加载只在 `.library-directory` 加 `position: relative` 并新增 `.library-category-sentinel`。Git 自动合并两侧语义，合并后 `style.css` 相对 `origin/main` 仅多 2 行（1 行改写 + 1 行新增）：

```diff
-.library-directory { display: grid; gap: 12px; }
+.library-directory { position: relative; display: grid; gap: 12px; }
+.library-category-sentinel { position: absolute; inset: auto 0 0; height: 1px; pointer-events: none; }
```

### 1.3 保留说明（双方向均未回退）

- **Lumen Glass 未回退**：合并树与 `origin/main` 的 `frontend/src/style.css` 只差上述 2 行；`:root` / `:root[data-theme="dark"]` / `@media (prefers-color-scheme: dark)` 三块 token 值一致（`docs/reports/312-lumen-implementation/contrast.cjs` 通过：浅色 33 组文本对最低 4.83:1、深色 33 组最低 4.83:1，深浅两深色块逐值一致）；`frontend/src/theme.tsx`、`javsp_web/web/next.html` 内联主题脚本、`frontend/tests/ui312.browser.mjs`、`ui303/ui304` 全部保留；`ui312.browser.mjs` 重跑后 `docs/reports/312-lumen-implementation/*.png` 与 `contrast-audit.json` 未产生任何内容变更（无改动、无回退）。
- **312 分类自动加载未丢失**：`frontend/src/library-categories.ts`、`frontend/src/pages/LibraryCategories.tsx`、`frontend/tests/library-categories.test.ts`、`tests/next_library_categories_browser.cjs`、`frontend/package.json` 的 `test:browser:categories` 脚本全部保留；相对 `origin/main` 的源文件差异恰好是这 4 个前端文件（+133/-13），无其他改动。
- **Lumen 与 312 的叠加语义**：`frontend/src/style.css` 里 `.library-category-card` 仍全部走 token（`--line` / `--surface` / `--accent` / `--raised`），使用场景无硬编码旧色；`LibraryCategories.tsx`/`library-categories.ts` 不含任何颜色值，仅类名与逻辑。

## 2. Lumen 环境下的兼容性检查

- `LibraryCategories.tsx`：搜索/切换/错误/总数边界/单飞/滚动末尾/按钮 fallback 逻辑未被 Lumen 改动触碰；`active`（被影片详情覆盖时 `visibility:hidden` + `max-height:0`）依旧暂停 observer。
- 主题切换：`theme.tsx` 只改 `document.documentElement.dataset.theme` 与 localStorage，不重挂载路由、不清 React Query 缓存，`pages` 引用不变，`tailState` 判定继续有效；实测切换前后不发任何分类请求、卡片数不变，切换后滚动仍能取下一页。
- 颜色/可读性：分类卡片底色 = `--surface`、标题 = `--ink`（浅色 `#ffffff`/`#0f172a`，深色 `#161616`/`#f5f5f5`）；按钮文字与自身填充（`--raised` 叠在 `--canvas` 上）在浅/深两态均 ≥ 4.5:1；错误行 `--danger` 叠在 `--canvas` 上浅色 5.30:1、深色 7.09:1。
- **未发现 312 自动加载在 Lumen 下的新缺陷**（首次自动填满、无提前“加载更多分类”、滚动到末尾、错误重试、主题切换、短结果/单页分类边界均正常），因此未改产品代码；只补了 Lumen 回归覆盖（见 §3.2）。

## 3. 改动文件

### 3.1 合并带入（来自 `origin/main`，非本任务新增）

`1ac894a0`（312 Lumen：`style.css`、各 feature CSS、`theme.tsx`、`next.html`、`ui304/ui312` 测试、`docs/reports/312-*`）与 `0f2a0b02`（313：`go/internal/sysupdate`、`scripts/docker_self_update.py`、`tests/test_docker_self_update.py`、`docs/oneclick-update.md`、`docs/reports/313-local-tag-pull-fix.md`）。

### 3.2 本任务提交新增

- `tests/next_library_categories_browser.cjs`（+183/-8）：在原 6 视口 + 错误重试用例外新增
  - 6 个视口（1440/1024/768/390/375/320）× 浅色/深色 两套外观的真实浏览器回归（首次自动填满、无提前加载更多、点击 fallback 一页、暂停、滚动末尾、搜索重置、分类切换、单页分类无按钮）；
  - `verifyLumenTheme(light|dark)`：`data-theme` 生效、`--accent`/`--accent-fill` 珊瑚 token 值、卡片底色/文字等于 Lumen `--surface`/`--ink`、卡片标题与按钮文字的 WCAG 对比度、错误行对比度；切换外观不重取、卡片不丢、token 立即切换、再切回仍不重取；切外观后的错误→重试继续自动填满；
  - `installDirectory` 新增一次性 `failOffset` 支持（原 `failOffset24` 保留），并修正测试内颜色合成/对比度计算（半透明背景先叠到画布再算对比度）。
- `docs/reports/314-merge-category-lumen.md`（本报告）与 `docs/reports/314-merge-category-lumen/`（32 张截图）。

### 3.3 未改动

`frontend/src/**` 产品代码（除合并带进来的上游改动）、`javsp_web/**`、`go/**`、`scripts/**`、其他 pytest 用例。

## 4. 测试命令与实际结果

均在本 worktree 实测；浏览器用例用本机 Playwright/Chromium，真实启动 `scripts/next_preview.py`（真实 FastAPI 后端 + 构建后的前端包），仅 `/api/tasks/overview-groups` 被测试内 route 拦截为合成目录数据。

| 命令 | 结果 |
| --- | --- |
| `cd frontend && npm test` | **297 passed / 0 failed**（含 `library-categories.test.ts` 8 条） |
| `cd frontend && npm run typecheck` | 通过（`tsc --noEmit` 无输出） |
| `cd frontend && npm run build` | 通过（`built in 4.45s`，产物 `javsp_web/web/assets/next/*`，未污染工作树） |
| `cd frontend && npm run test:browser:ui271` | `271 + 289 browser regressions passed` |
| `cd frontend && node tests/ui303.browser.mjs` | exit 0 |
| `cd frontend && node tests/ui304.browser.mjs` | exit 0 |
| `cd frontend && node tests/ui304.browser.mjs after 312` | exit 0（312 Lumen 五宽度矩阵） |
| `cd frontend && node tests/ui312.browser.mjs` | `312 Lumen theme browser checks passed`；`docs/reports/312-lumen-implementation/` 无文件变更 |
| `node docs/reports/312-lumen-implementation/contrast.cjs` | `contrast audit passed; dark fallback block matches [data-theme=dark]`（仅重写了 json 行尾，已还原，内容零差异） |
| `PYTHON=python NEXT_LIBRARY_CATEGORIES_SCREENSHOTS=docs/reports/314-merge-category-lumen node tests/next_library_categories_browser.cjs` | `library categories browser check passed: 6 viewports × light/dark + error/retry + Lumen tokens`（75s） |
| `python -m pytest tests/test_oneclick_update.py tests/test_docker_image_contract.py tests/test_retired_update_imports.py tests/test_ranking_snapshot_toggle.py tests/test_task_store.py -q` | `89 passed, 46 subtests passed` |

本机环境注意：当前 shell 的 `PYTHON` 环境变量指向无关 venv，浏览器用例会因它起不来预览服务；用 `PYTHON=python` 覆盖即可（未改测试里的环境变量解析逻辑）。

## 5. 浏览器实测结论（分类页 + Lumen）

- 首次自动填满：6 视口 × 浅/深 都在首屏自动连续请求 `offset=0,24,48…`，直到目录底部越过视口；每帧采样监听到的“视口未填满却出现加载更多按钮”违规数为 0。
- 无提前加载更多：按钮出现时其 `top` 必定 ≥ `innerHeight`；单飞无重复 offset；错误后不自动重试。
- 滚动末尾：滚动到底部按序取完 100 条，无重复卡片、末页后不再有按钮；短结果（搜索 20 条）与单页分类（片商 7 条）不出现按钮。
- 错误/重试：浅/深两态错误行与重试按钮可见、对比度达标，点击“重试分类”只重发失败 offset 并继续自动填满。
- 主题切换：`localStorage='javsp-theme'` 预置浅/深；切换按钮即时换 token，不请求、不丢卡片、不破坏 sentinel，页面滚动仍正常加载。

## 6. 截图/证据（`docs/reports/314-merge-category-lumen/`）

- 浅色 6 视口：`desktop-1440x900-*`、`laptop-1024x768-*`、`tablet-768x1024-*`、`phone-390x844-*`、`phone-375x667-*`、`phone-320x568-*`（`auto-filled` / `all-loaded`）。
- 深色 6 视口：同名 `dark-` 前缀。
- 错误/恢复：`error-retry.png`、`error-recovered.png`。
- Lumen token/主题切换：`lumen-light-auto-filled.png`、`lumen-light-switched-to-dark.png`、`lumen-light-error-retry.png`、`lumen-dark-auto-filled.png`、`lumen-dark-switched-to-light.png`、`lumen-dark-error-retry.png`。
- 人工目视核对：浅色卡片白底深字 + 珊瑚当前态、深色石墨底中性玻璃 + 珊瑚主色、两态错误行与首屏均无“加载更多分类”按钮、320/375/390 两列布局与底部导航正常。

## 7. 未验证项

- 未在真实飞牛 NAS / 生产容器 / 生产数据上运行（本任务明确禁止）；浏览器验证仅本机 Chromium viewport，未在真机 Safari/iOS/Android 浏览器实测。
- 未验证 313 的 Go 镜像自更新链路（仅跑了相关 pytest 89 条；上游 313 已自带验证记录）。
- 未在 CI 上跑本轮用例（无 push，按任务要求不触发远端流水线）。
- Chromium 下“加载更多分类”按钮的 hover/active 视觉未逐像素比对（仅在浅/深静态态核对了 token 与对比度）。
