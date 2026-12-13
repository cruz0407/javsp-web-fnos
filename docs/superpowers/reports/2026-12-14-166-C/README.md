# 166-C 按影片定向强刷飞牛海报展示缓存

日期：2026-12-14。基线 `main` = `cc4b3a6d`；分支 `feat/166-C-force-refresh`。
隔离：全部使用临时目录、合成图片与临时 SQLite；未写 NAS、未部署、未挂载新目录、未清理全库缓存。

## 只读核对（基线）

| 项目 | 现状 | 结论 |
| --- | --- | --- |
| API | `javsp_web/fnos_bridge_api.py`：`/api/fnos-bridge/status|run|logs|history|config`；数据库浏览/编辑走 `require_admin`，运行与配置用 `current_user` | 强刷写 NAS，按既有写操作惯例改用 `require_operator` |
| UI | `frontend/src/pages/FnosBridge.tsx` 是同步工作台；影片详情 `features/film/FilmDetail.tsx` 的「管理与诊断」已挂 `SyncPanel` | 按影片入口放在影片详情，不新增页面路由 |
| 权限 | `auth.current_user` / `require_operator` / `require_admin` | GET 用 `current_user`，POST 用 `require_operator` |
| 锁 | `BridgeManager._lock` 串行化同步启动与手动编辑；`TrimDB` 连接 `busy_timeout=15000` | 不强刷期间启动同步；强刷用独立按 guid 的锁 + `BEGIN IMMEDIATE`，与同步在 SQLite 层串行 |
| 事务 | `TrimDB.deferred()` 按影片合并提交；`update_artwork` 单行提交 | 强刷自建事务：图片先落盘 → 事务内改所有引用 → 校验 → 提交；失败回滚并删除新图 |
| 图片路径 | `runner._artwork_relative(guid, kind)` 生成 `/md5[0:2]/md5[2:4]/poster-<guid>.webp`，按 guid 固定复用 | 同一路径重写内容时，飞牛按路径缓存的 400px 缩略图可能仍是旧图（164-D 报告 F6，本机无法验证） |
| 缓存目录 | 容器只挂 `/trim/db`、`/trim/img`；飞牛缩略图缓存在 `@appmeta/trim.media` 一侧，未挂载 | 未挂载时不读取、不删除、不声称缓存已失效；显式返回检测边界 |
| 人工封面 | 影片目录 `.javsp-manual-cover.json` 标记；刮削侧据此保留海报 | 强刷只读本地 `poster/cover`，不改写源图与标记 |

## 机制

1. **版本化路径（主机制）**：从该影片当前本地海报编码出 `poster-<guid>-v<n>.webp`，版本号单调递增并持久化到
   `data/fnos_poster_versions.json`。同一张图重复强刷也得到新文件名/新 URL。
2. **定向缓存失效（可用时优先）**：`JAVSP_FNOS_TRIM_CACHE_DIR`（或已存在的 `/trim/cache`）挂载了飞牛缓存目录时，
   只删除文件名包含该片 guid 或旧封面名的派生文件，最多两层、只删普通文件；其它影片文件不动。
   未挂载时返回 `cache.mounted=false`、`supported=false`、`invalidated=0` 与明确说明。
3. **共享引用**：事务内更新影片行、目录行、同目录成员以及数据库中所有仍引用旧路径的行；
   指向其它图片的行保留（`skipped`），影片行本身若使用外部/手动海报则直接 409 拒绝，不覆盖。
4. **提交前后顺序**：新图写完才开事务；提交成功后才清理不再被任何行引用的旧版本文件；
   失败时回滚并删除新图，旧图与其数据库引用保持不变。
5. **下一轮同步不回退**：强刷后把同一份 artwork 记录（`rel/hash/src/tgt/refs`）写回增量状态，
   默认「立即同步」「刮削批次」会把该片视为未变更，不改回固定路径。
6. **并发**：同一 guid 的强刷在进程内串行；跨请求由 `BEGIN IMMEDIATE` + busy_timeout 兜底；版本单调。

## API

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/api/fnos-bridge/poster/status?task_id=` | 登录用户 | 只读：飞牛条目、当前封面、版本、人工标记、缓存边界、是否被同步改回 |
| POST | `/api/fnos-bridge/poster/refresh` | 操作员/管理员 | body `{task_id}`；返回新地址/版本/尺寸/字节/SHA-256/引用条目/缓存结果 |

错误语义：`404` 未匹配影片，`409` 外部海报或多义匹配，`503` 数据库/图片目录不可用。

## 前后数据（合成夹具，实际执行）

| 步骤 | `posters` | 字节 | SHA-256 前 16 |
| --- | --- | --- | --- |
| 基线（B 链全库） | `/5e/ca/poster-aaaa…aaaa.webp` | 94 | `b03cdbb3d8e7b953` |
| 第 1 次强刷 | `/5e/ca/poster-aaaa…aaaa-v1.webp` | 94 | `b03cdbb3d8e7b953` |
| 同图再强刷 | `…-v2.webp` | 94 | `b03cdbb3d8e7b953` |
| 换图 B | `…-v3.webp` | — | `1d9e601b5a25e185` |
| 换回 A | `…-v4.webp` | 94 | `b03cdbb3d8e7b953` |

同图强刷 URL 改变、字节不变；A→B→A 最终字节回到 A、URL 为新版本。
浏览器测试另外通过真实 HTTP 请求新 URL，校验 200、解码 60×90、字节哈希等于返回值；旧 URL 返回 404。

## 验证

| 命令 | 结果 |
| --- | --- |
| `python -m unittest tests.test_fnos_poster_force_refresh -q` | 23 项通过（版本路径、同图强刷、A→B→A、共享/外部引用、目录行外部海报、人工标记、并发、回滚、缓存边界、真实 HTTP 字节、增量/刮削批次不回退、全库改回检测、权限） |
| `python -m unittest tests.test_fnos_bridge tests.test_fnos_incremental tests.test_fnos_poster_refresh tests.test_fnos_bridge_api tests.test_fnos_database tests.test_fnos_path_map -q` | 99 项通过 |
| `cd frontend && npm run typecheck` | 通过 |
| `cd frontend && npm test` | 148 项通过 |
| `cd frontend && npm run build` | 通过 |
| `node tests/next_fnos_poster_refresh_browser.cjs` | 1440×900 与 390×844 通过；无横向溢出；POST body 为 `{task_id:"demo-001"}` |

截图：`shots/desktop-status.png`、`shots/desktop-refreshed.png`、`shots/mobile-status.png`、`shots/mobile-refreshed.png`。

## 边界与未验证

- **真实飞牛 400px 缩略图缓存未验证**：容器没有挂载 `@appmeta/trim.media` 缓存目录，无法确认飞牛按路径还是按文件身份缓存。
  版本化 URL 是对 F6 的可验证兜底；挂载缓存目录后才走定向删除，且只按 guid/旧文件名匹配。
- **全库同步会改回固定路径**：166-B 的全库同步按设计重建 `poster-<guid>.webp` 并校验 DB 引用，强刷的版本路径会被覆盖；
  版本文件保留，`status.reverted=true`，UI 明确提示可再次强刷。默认增量/刮削批次不受影响。
  若要使全库同步也保留版本，需要 166-B 写链配合；见 `integrator-runner-hook.diff`（未应用，交整合者）。
- 未连真实 NAS/飞牛实例，未部署，未做同 SHA Docker 构建（环境无 docker）。
- 浏览器测试使用真实 React 组件 + 契约一致的假接口（Vite 预览），不是真实后端；后端契约由 23 项 Python 测试覆盖。

## 文件

- 实现：`javsp_web/fnos_bridge/refresh.py`、`javsp_web/fnos_bridge_api.py`、`frontend/src/features/fnos/PosterRefresh.tsx`、
  `frontend/src/features/film/FilmDetail.tsx`、`frontend/src/features/fnos/fnos.css`
- 测试：`tests/test_fnos_poster_force_refresh.py`、`frontend/tests/fnos-poster-refresh-preview.*`、
  `tests/next_fnos_poster_refresh_browser.cjs`
- 未改 `runner.py` / `trimdb.py` / `artwork*` / `server.py`：路由已在 `server.py` 中通过 `fnos_bridge_api.router` 注册，不需要额外的 server 改动。