# 发现页 JavLibrary 排行榜横卡缩略图改用横版 fanart（item 186）

- 候选分支：`cruz0407/186-fanart`（基线 `main` = `4402aaec`，未合 main，由协调者亲核后整合）
- 范围：仅发现页排行榜横卡的选图；未触碰人工验证中心、noVNC、「浏览器刷新」「下载浏览器扩展」按钮、回传端点。

## 根因（三层核对）

| 层 | 事实 |
| --- | --- |
| (a) JavLibrary 榜单抓取 | `javsp_web/discovery.py` 的 `_javlibrary_movies` 只取榜单卡片 `img/@src` 存为 `cover`，没有其它图片字段；`_safe_cover` 只放行 `f101w.com`/`dmm.co.jp`。原生 JavLibrary 榜单卡片是 DMM 竖版 `…ps.jpg` package 图（147×200 poster）。 |
| (b) 前端排行榜卡片 | `frontend/src/ui.tsx` 的 `catalogArtwork(item, fanart=true)` 只在 `owned && film_id` 时走本地 `/api/tasks/{id}/backdrop`（横版 fanart）；未入库卡片直接显示榜单来源图 `cover`，即竖版 `ps.jpg`。用户截图 #1–#9 无「已入库」徽标 → 走未入库分支。 |
| (c) 源网站实际提供 | 原生 JavLibrary 榜单卡片 `img/@src` 为 `https://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459/h_068mxgs1459ps.jpg`（竖版）。用户浏览器看到横版，是安装了「JAV老司机（laosiji）」增强脚本：它把 `img.src` 末尾的 `ps.jpg` 换成同目录 `pl.jpg` 并预加载，失败才保留 `ps.jpg`（规则 `replace(/ps\.jpg(?:([?#].*)?)$/i, 'pl.jpg$1')`）。用户提供的真实 DOM 里 `data-laosiji-landscape-src` 即 `…h_068mxgs1459pl.jpg`，与 `src` 一致，属 laosiji 改写后的 DOM，不是原生 `src`。 |

结论：错误选图发生在**后端没有为榜单来源图派生横版**（+ 前端未入库横卡也没有横版来源可优先），不是已入库 `backdrop` 路径的问题。

## 修复

1. 后端 `javsp_web/discovery.py`
   - 新增 `wide_cover_source(url)`：`https` 且无凭据的 URL，路径文件名以 `ps.jpg` 结尾（忽略大小写）时，返回同目录 `pl.jpg` 兄弟地址，保留 `?query` 与 `#hash`；不复现旧式重复目录写法（`…/xxxps/xxxps.jpg` → 302 noimage），其它情况返回空字符串（不强行拼 `pl.jpg`）。
   - `Inventory.mark()` 新增 `source_fanart = wide_cover_source(source_cover)`，与已有的 `source_cover`/`backdrop` 一样是**每次响应时计算的呈现字段**。因此：
     - 服务端 `_javlibrary_movies` 抓取的行、扩展回传 `_import_items` 生成的行、以及**线上已存在的 `rankings-cache.json` 旧缓存**都立即生效，不必等 Cloudflare 榜单重新抓取；
     - `cover` / `source_cover` 语义不变，仍保留竖版 `ps.jpg` 作回退。
2. 前端
   - 抽纯函数模块 `frontend/src/catalog-artwork.ts`（原 `ui.tsx` 内的 `catalogPoster`/`catalogArtwork` 迁入，行为不变，便于单测）；`ui.tsx` 仅改为引入。
   - 未入库横卡（`fanart=true`）：`src = source_fanart`（横版 `pl.jpg`），`fallbackSrc = source_cover || cover`（竖版 `ps.jpg`），失败才占位；没有 `source_fanart` 时与原先完全一致（`{ src: cover }`）。
   - 已入库横卡、订阅页与其它竖卡（`fanart=false`）一律不变，仍用本地 `backdrop` 或本地 poster。
   - `CatalogFilm` 类型新增 `source_fanart?: string`。
3. 文档：`docs/discovery-subscriptions-api.md` 卡片字段补充 `source_fanart` 与未入库横卡的回退链。

与协调者指示的偏差（已回报）：派生放在 `Inventory.mark` 一处，而不是分别写进 `_javlibrary_movies` 与 `_import_items`。两点都覆盖，且省掉扩展回传路径的重复逻辑，并让线上旧缓存无需重抓即生效；若要改为写入缓存行，迁移成本很小。

## 证据

### 真实 DMM 图片（本机直连，2026-12-16，来自用户实例番号）

| URL | 状态 | 尺寸 |
| --- | --- | --- |
| `https://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459/h_068mxgs1459ps.jpg` | 200 / 12104 B | 147×200（竖版 poster） |
| `https://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459/h_068mxgs1459pl.jpg` | 200 / 142466 B | 800×539（横版 fanart） |
| `https://pics.dmm.co.jp/mono/movie/adult/2smra006/2smra006pl/2smra006pl.jpg`（旧式重复目录） | 302 → `pics.dmm.com/mono/noimage/...` | 无图，故不派生该形式 |

同目录 `ps.jpg`→`pl.jpg` 变换在本机对真实番号成立，与 laosiji 规则一致。

### 修复前后对照

| 场景 | 修复前 | 修复后 |
| --- | --- | --- |
| 未入库 JavLibrary 月榜卡片（`cover=…/h_068mxgs1459ps.jpg`） | `<img src="…ps.jpg">`，147×200 竖版 | `<img src="…pl.jpg">`，800×539 横版；`onerror` 回退 `source_cover`（`…ps.jpg`）；再失败占位 |
| 已入库卡片 | `/api/tasks/{id}/backdrop?width=480/768` | 不变 |
| 订阅页 / 其它竖卡 | 本地 poster | 不变 |
| 来源图不以 `ps.jpg` 结尾（JavDB `c0…/covers/*.jpg`、JavRanking `…/cover/9.webp`、FC2） | 直接用来源图 | `source_fanart=''`，直接用来源图（不变） |

### 自动化（本机已跑）

```text
python -m pytest tests/test_discovery_subscriptions.py -q -k "wide_dmm_jacket or wide_source_fanart"
2 passed, 17 deselected

python -m pytest tests/test_discovery_subscriptions.py tests/test_discovery_verification.py \
  tests/test_discovery_priority.py tests/test_discovery_chromium.py tests/test_ranking_import.py \
  tests/test_ranking_snapshot_toggle.py tests/test_javranking.py tests/test_extension_download.py \
  tests/test_sakura_plugins.py tests/test_sakura_plugin_api.py -q
123 passed, 5 skipped, 39 subtests passed

cd frontend
npm run typecheck                 # 通过
npm test                          # 183 passed（含新增 tests/ranking-card-artwork.test.ts 3 例）
npm run build                     # 通过
PYTHON=python node tests/ranking-covers.browser.cjs            # desktop/mobile 通过（新增未入库横版卡 #6 与横版失败回退竖版卡 #7）
PYTHON=python node tests/ranking-inlibrary-badge.browser.cjs   # desktop/mobile 通过
```

TDD：先写 `tests/test_discovery_subscriptions.py` 两例（`wide_cover_source` + `Inventory.mark`、`/api/discovery/rankings` 返回 `source_fanart`）与 `frontend/tests/ranking-card-artwork.test.ts`，确认红（`KeyError: 'source_fanart'` / 模块缺失）后再实现。

浏览器夹具截图已更新：`docs/previews/next-ranking-fanart/desktop-javranking_javlibrary.png` 等（新增未入库横版 fanart 卡 #6 与回退卡 #7）。

## 已验证 vs 需真实外站复验

- 本机已验证：DMM `h_068mxgs1459` 的 `ps.jpg`/`pl.jpg` 真实尺寸与可得性；`ps.jpg`→`pl.jpg` 派生、回退链、已入库/订阅隔离（Python 单测、前端单测、桌面/手机浏览器夹具）。
- 需真实外站/生产实例复验：真实 f101w.com / javlibrary.com 仍被 Cloudflare 403 拦截，本机未取得真实榜单页 HTML，也未读取任何真实 Cookie/凭据；请在部署实例上确认：(1) `rankings-cache.json` 里 `javlibrary_top:monthly` 条目的 `cover` 确以 `ps.jpg` 结尾（若是镜像自托管图且不以 `ps.jpg` 结尾，则 `source_fanart` 为空、横卡仍是竖版，属无法同目录推导的情形）；(2) 发现 → 排行榜 → JavLibrary·高评价·月榜未入库卡片显示横版 `pl.jpg`，且不再出现竖版 poster；(3) 已入库卡片、订阅页与 `javlibrary_wanted` 总榜无回归。

## 所触文件

- `javsp_web/discovery.py`（新增 `wide_cover_source`、`Inventory.mark` 增加 `source_fanart`）
- `frontend/src/catalog-artwork.ts`（新，纯选图逻辑，从 `ui.tsx` 迁出）
- `frontend/src/ui.tsx`（改为引入 `catalogArtwork`）
- `frontend/src/types.ts`（`CatalogFilm.source_fanart?`）
- `tests/test_discovery_subscriptions.py`（新增 2 个后端测试）
- `frontend/tests/ranking-card-artwork.test.ts`（新，3 个前端单测）
- `frontend/tests/ranking-covers.browser.cjs`（新增未入库横版/回退两卡断言）
- `docs/discovery-subscriptions-api.md`（卡片字段说明）
- `docs/previews/next-ranking-fanart/*`（浏览器夹具重新生成的截图与 measurements）