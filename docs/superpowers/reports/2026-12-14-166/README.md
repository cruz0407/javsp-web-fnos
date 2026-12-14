# 166 收尾：飞牛海报版本化与按影片强刷（2026-12-14）

- 合并前基线 `main`：`ad138b7533bf6cd6b186df6abd1cbe5c9ff11d1d`（已含 #167 月份）
- 候选分支：`feat/166-integration`，代码 SHA `09f3870eef6f0eb29c20f4455f42fea8da706e51`，
  吸收 #168 后合并 SHA `553c8f9b60922ffc294ab5412fb2bd48cf10149b`
- 合并来源：
  - B `fix/166-B-poster-display` @ `707ec1a74fedf2ab06adb9ab53bbd4aa700bfdd9` → 合并 `3717f860`
  - C `feat/166-C-force-refresh` @ `239afe604c9736ce60e4384d387643d44b4f1ab6` → 合并 `3848ef42`
- 隔离：全部测试使用临时目录、合成图片、临时 SQLite 与进程内假接口；未连接 NAS/飞牛、未部署、未挂载缓存目录、未删除任何分支。

## 一、唯一版本方案

B 的 `poster-<guid>-<sha12>.webp` 与 C 的 `poster-<guid>-v<n>.webp` 统一为**单一路径 + 单一注册表**：

- 目标路径：`/<md5[0:2]>/<md5[2:4]>/<kind>-<guid>-v<n>.webp`；旧固定名 `<kind>-<guid>.webp` 仅为 `n=0` 的迁移前状态。
- 注册表：`data/fnos_poster_versions.json`，`guid` 下按 `poster`/`fanart` 记录 `rel`、`version`、`source_sha256`、输出 `sha256`、尺寸与时间；poster 字段同时保留在顶层，兼容既有扁平读取。
- 版本只能单调增加：
  - 同步写入链发现源图内容摘要变化时 `n+1`，并写新文件；内容不变时复用写入戳与注册表 pin，零写。
  - 强刷即使源图字节相同也 `n+1`，保证同图强刷 URL 必换。
  - 强刷 pin 的 `source_sha256` 与当前源图一致时，写入链优先沿用 pin；全库、增量、计划任务都不会把路径改回固定名。
- 写入链与强刷共用 `pins.film_lock(guid)`，同一影片的版本分配、图片落盘与数据库引用更新串行；跨线程请求仍由 `BEGIN IMMEDIATE` 兜底。
- 旧版本文件只在事务提交、数据库引用全部指向新路径后，按 `<kind>-<guid>` 家族删除未被任何行引用的文件；仍被共享或指向其它图片的引用保留。

C 报告中的 `integrator-runner-hook.diff` 语义已应用，但未按原补丁只读 `stored.rel`：pin 由统一注册表提供，写入链在 `source_sha256` 匹配时沿用 pin，源图变化时继续递增，而不是重写同一版本文件。这消除了原补丁“内容变化 URL 不变”的缺口。

## 二、冲突与决策

| 冲突 | 决策 |
| --- | --- |
| B 以内容 sha12 命名，C 以 `vN` 命名 | 统一 `vN` 注册表；内容摘要只作为“是否需要新版本”的判断依据，不再进入文件名。B 的迁移、旧文件清理、列表/详情换图回退与 ETag 版本键原样保留。 |
| C 原生测试断言“全库同步会改回固定路径” | 按本轮要求改为“全库/计划任务保留 pin”；新增丢写入戳、计划任务全库、强刷后源图再变化三类回归。 |
| C 的 `_film_lock` 与 B 的写入链互不相识 | 抽到 `pins.film_lock`，强刷与 `sync_artwork` 共用；注册表读写、版本递增与文件写入处于同一锁。 |
| 注册表结构 | `guid.{poster,fanart}` 嵌套，同时把 poster 字段平铺到顶层，兼容 C 文档与既有读取。 |
| 同图强刷 | 版本强制 `+1`；下一轮同步按 pin 的源摘要复用该 URL，不回退。 |

未发现需要删除的手工封面/外部海报保护逻辑：强刷仍拒绝覆盖影片行或目录行的外部海报（409），仍只读本地 `poster/cover` 与人工标记；写入链仍不清除手工图源。

## 三、改动文件

- 新增 `javsp_web/fnos_bridge/pins.py`：统一注册表、路径、版本解析、按影片锁。
- `javsp_web/fnos_bridge/runner.py`：版本选择、pin 优先、旧固定路径迁移、注册表更新、按影片锁、修复探测按版本路径判断。
- `javsp_web/fnos_bridge/refresh.py`：沿用统一路径/注册表/锁；提交后写 pin，失败回滚与提交后清理保持原顺序。
- `tests/test_fnos_poster_force_refresh.py`：更新全库同步预期，新增丢 stamp、计划任务、强刷后源图变化。
- `tests/test_poster_display_166b.py`：写入戳 `ver` 断言改为统一版本号。
- `.github/workflows/docker-fnos.yml`：容器 CI 增加 166 的飞牛同步、强刷与展示测试。

## 四、验证（本轮实际执行）

| 命令 | 结果 |
| --- | --- |
| `python -m unittest discover -s tests -p 'test_fnos*.py' -q` | 188 项通过 |
| `python -m unittest tests.test_poster_display_166b -q` | 12 项通过 |
| `python -m unittest tests.test_fnos_poster_force_refresh tests.test_poster_display_166b -q` | 38 项通过 |
| `python -m unittest tests.test_cover_edit tests.test_missing_covers tests.test_placeholder_artwork tests.test_task_scans tests.test_core_recovery tests.test_poster_crop tests.test_cover_progress -q` | 135 项通过（B 的列表/详情换图回退与 ETag 版本相关面） |
| `cd frontend && npm test` | 152 项通过 |
| `cd frontend && npm run typecheck` | 通过 |
| `cd frontend && npm run build` | 通过 |
| `node tests/next_fnos_poster_refresh_browser.cjs` | 1440×900 与 390×844 通过；无横向溢出；POST body `{task_id:"demo-001"}` |

合并后（`553c8f9b`）本地复跑：

| 命令 | 结果 |
| --- | --- |
| `python -m unittest tests.test_fnos_poster_force_refresh tests.test_poster_display_166b tests.test_fnos_poster_refresh tests.test_fnos_writes_164b tests.test_ranking_snapshot_toggle -q` | **68 项通过**（含 #168 快照开关） |
| `cd frontend && npm test` | **160 项通过** |
| `cd frontend && npm run typecheck` | 通过 |

强刷行为由 `tests/test_fnos_poster_force_refresh.py` 覆盖并实际执行：

- 同图强刷换 URL（`v1 → v2`），字节与 SHA-256 不变；A→B→A 最终字节回到 A、URL 为新版本。
- 强刷后全库、增量、刮削批次、计划全库均保持 pin；删除写入戳后全库仍从注册表恢复 pin 且不新建文件。
- 强刷后源图再变化时写入链继续 `n+1`，旧版本清理，`status.reverted=false`。
- 共享旧路径行一起迁移；指向其它图片的行跳过；影片/目录外部海报 409 拒绝。
- 并发两次强刷串行且版本 [1,2]；事务失败回滚保留旧图并删除新图；未挂载缓存目录时明确返回检测边界。

## 五、CI 与合并

- 隔离基线同 SHA CI：`docker-fnos` run [49145919280](https://github.com/cruz0407/javsp-web-fnos/actions/runs/49145919280)，
  head `09f3870eef6f0eb29c20f4455f42fea8da706e51`，结论 **success**。
- #168 合入后（`main` 到 `d0f8e93e`，随后文档提交 `0fcffc00`），候选两次跟随 `main`：
  `ecbc4bf6`（run [49190558472](https://github.com/cruz0407/javsp-web-fnos/actions/runs/49190558472) success）与最终
  `553c8f9b`（run [49192056391](https://github.com/cruz0407/javsp-web-fnos/actions/runs/49192056391) **success**）。
  两次都是 `--no-ff` 跟随合并，无冲突；#168 快照开关、#167 月份、B/C 统一 `vN` 注册表与
  `pins.film_lock` runner hook 原样保留，代码树两者相同（仅 #168 报告文档差异）。
- main 同 SHA Actions：run [49193372162](https://github.com/cruz0407/javsp-web-fnos/actions/runs/49193372162)
  （push `main`，head `553c8f9b`）**success**，关键步骤：

| 步骤 | 结论 |
| --- | --- |
| Record image size | success（`javsp-web-fnos:verify` **489111849** 字节；`sakura-verify` **509050419** 字节） |
| Frontend typecheck and unit tests | success（`tests 160 / pass 160 / fail 0`） |
| Real desktop acceptance (Chromium/Xvfb/x11vnc/noVNC) | success（`manual verification container acceptance passed`） |
| Rehearse isolated upgrade and rollback | success（`upgrade/restart/rollback passed`，delta 65650 字节） |
| Validate compatibility APIs and durable history | success（`391 passed, 1 skipped, 26 subtests passed`） |
| Compare last published image size | success（上一发布 `0fcffc00`：489099925 字节，delta **+11924**） |
| Push verified container | success |

- 标签与 digest（`ghcr.io/cruz0407/javsp-web-fnos`；来自 main run 的 push 输出，并用匿名
  registry manifest HEAD 复核，两 tag 一致、size 4291）：

```text
latest          sha256:c6047dd8b20c40ede85c41ad8372f14c1522bcb25cf7f25b8484a21af6be8712
sha-553c8f9     sha256:c6047dd8b20c40ede85c41ad8372f14c1522bcb25cf7f25b8484a21af6be8712
labels          org.opencontainers.image.revision=553c8f9b60922ffc294ab5412fb2bd48cf10149b
```

- 该次 push 为快进：`origin/main` `0fcffc00` → `553c8f9b`；本地用户主工作树
  （`C:/Users/CRUZ/javsp-web-fnos`）在其自身 HEAD 上未动。
- 未部署 NAS，未删除 `fix/166-B-poster-display`、`feat/166-C-force-refresh` 或候选分支。

## 六、未验证

- 真实飞牛 400px 缩略图缓存：容器未挂载 `@appmeta/trim.media`，无法证明飞牛按路径还是按文件身份缓存；版本化 URL 是可验证兜底，挂载后才走定向清理。
- 真实 NAS/飞牛实例、生产库与真实图片目录未连接；全部为合成夹具。
- Windows 本地未构建 Docker 镜像；同 SHA 容器验证由 GitHub Actions run 49193372162 执行。
- 手工封面与外部海报保护由合成测试覆盖；未在真实 NAS 的人工选图场景复验。
- 本文件所在文档提交（main tip 前进一个 docs 提交）会再触发一次 main 构建；其代码树与
  `553c8f9b` 相同，digest 会随 tag 元数据变化，不在本文件内。

## 七、截图

沿用 C 路已入库截图：

- `../2026-12-14-166-C/shots/desktop-status.png`
- `../2026-12-14-166-C/shots/desktop-refreshed.png`
- `../2026-12-14-166-C/shots/mobile-status.png`
- `../2026-12-14-166-C/shots/mobile-refreshed.png`