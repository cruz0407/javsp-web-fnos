# NAS v2 候选整合（A–F、H–K，不含 G）

- 仓库：`cruz0407/javsp-web-fnos`
- 基线：`a39484325a7ad2dd65b9e63481904b411d3de157`
- 整合分支：`perf/nasv2-integration`
- 候选代码 SHA（CI 覆盖）：`e307890d5065a2bad592aea6ba8bdf07db36d3f3`
- 合并顺序：A → B → C → D → E → F → H → I → J → K
- 未推 `main`、未更新 `latest`、未部署；候选 CI 只构建与验证，不推送镜像。

## 1. 分支 tip 核对

远端 `origin/perf/*` 与任务书逐条一致（本地 `cruz0407/nasv2-{A,B,F,J}` 是旧指针，
合并时使用 `origin` 远端 tip）：

| 路 | 分支 | 任务书 tip | 实际 tip |
| --- | --- | --- | --- |
| A | `perf/nasv2-A-observability` | `86c9fb0c` | `86c9fb0c4a8aa47df3a60ccc7b376d409efb6906` ✔ |
| B | `perf/nasv2-B-library` | `48db69b3` | `48db69b32f5caec6a2b424f90150ea086c4da576` ✔ |
| C | `perf/nasv2-C-detail` | `ebd62d39` | `ebd62d39dd3b10c61cec8388aef8194d47e72a70` ✔ |
| D | `perf/nasv2-D-taskstore` | `61f399f6` | `61f399f6e521584c7a5af2181cd429bbae546252` ✔ |
| E | `perf/nasv2-E-frontend` | `736767f3` | `736767f3e1077a1abd6daa7231e30c41fa5d002b` ✔ |
| F | `perf/nasv2-F-image` | `327c38fe` | `327c38fea6a689789d71f372594847ea94c9aa17` ✔ |
| H | `perf/nasv2-H-fnos` | `3d0d3dfe` | `3d0d3dfe8fbe30acfc3534d618c6e44661ecda67` ✔ |
| I | `perf/nasv2-I-imagesearch` | `730e0388` | `730e03883066f9e7f9cff47a25adc9cdcc6fe104` ✔ |
| J | `perf/nasv2-J-preview` | `a57e1a20` | `a57e1a200fa5ac7e82fb60bdbe68576b9e9f0333` ✔ |
| K | `perf/nasv2-K-crawler` | `29d54f99` | `29d54f990930832968060e7dd8c252946ac99ae7` ✔ |

十个合并均为 `--no-ff`，无文本冲突。合并后逐个
`git merge-base --is-ancestor <tip> HEAD` 全部通过。

## 2. 各路结果与保留/撤回

全部保留，没有撤回路线；A 不含业务代码，只作为观测/基准交付。

| 路 | 结果 | 整合处置 |
| --- | --- | --- |
| A 观测与基准 | `scripts/bench_nas_v2.py` + 夹具 + A/A 标定；业务代码与基线相同 | 保留脚本与报告 |
| B 片库 304 | 命中路径 10k 片 p95 降 52.6%–75.3%；304 不再序列化 27.8 KB；可用性 `stat` 保留 | 合并 + 由整合者应用 `server.py` 接线 |
| C 详情/播放 | 库内独有记录 19→16 条 SQL；重复打开播放 6.0 s→0.03 s；首屏 p95 −25% **未达成** | 合并 + 应用 `_film_detail` 一处接线 |
| D 任务存储 | `selection` 10k 7.7×、`active_records` 10k 37.6×；读库期间不再持锁 | 保留 |
| E 前端 | 工作台首访 JS 40.1→24.2 KB；哈希 chunk 404 自动恢复；7 页 × 3 视口无横向溢出 | 保留 + 应用哈希资源 immutable 接线 |
| F 镜像 | 默认压缩 544.8→488.9 MB（−10.3%）；可选 no-browser 289.8 MB（−46.8%）；仅源码重建下载 2.68→0.51 MB | 保留，默认 target 不变 |
| H 飞牛 | 1000 部无变化扫描 8.19 s→0.81 s；增量 9.72 s→1.36 s；`stat` 304,001→5,001 | 保留 |
| I 图搜 | 无变化重扫 −14%，目录列举 −32%，`stat/lstat` −47%/−50%；别名查询 −47% | 保留 |
| J 预览 | 同文件 ffprobe 2→1；两部并发生成剧照 3.64 s→2.30 s；输出逐字节一致 | 保留 |
| K 爬虫 | 版本缓存改为文件身份键；热快照 97.8–109.4 ms→3.8–6.9 ms | 保留 |
| G 内核加载 | 与 #161 的 `browser_manager`/`vnc_proxy` 冲突 | **不合并**，独立隔离验证 |

### 2.1 B/C/E 的 `server.py` 接线（整合者提交 `e307890d`）

- B：新增 `_etag_json_parts`；`/api/tasks?view=overview` 改用
  `overview_page_json(..., scope=f"{username}:{role}")`；`/api/tasks/overview-groups`
  改用 `overview_groups_json(..., scope=...)`。权限仍由 `current_user` 依赖判定，
  `Cache-Control: private, no-cache` 与 304 空 body 保持；`list_task_summaries` 分支
  继续走 `_etag_json`。`overview_libraries()` 的失败返回 `[]` 语义未动。
- C：`_film_detail` 的 `setdefault('added_at', catalog_added_at(...))` 改为
  “仅缺键才回落”，避免默认参数总求值导致的多一次连接/查询；空字符串仍保留。
- E：`/assets/next/assets/` 下的内容哈希文件给 `immutable`；固定名
  `app.js`/`app.css` 仍 `no-cache` 重验证。

### 2.2 D/E 文件冲突说明

任务书预期 D 与 E 在 `TaskInspector/main.tsx` 冲突。实际 D 分支只改
`javsp_web/task_actions.py`、`task_store.py` 与测试，不触碰前端；E 对
`TaskInspector.tsx`/`main.tsx` 的改动自动合并。人工核对合并结果：

- `refreshRecords` 已从 `TaskInspector.tsx` 移到 `query.ts`，`TaskInspector` 与
  `OrganizeForm` 均从 `query` 导入；工作台不再静态拖入 TaskInspector/FilmPreview。
- `main.tsx` 保留路由表 lazy + 预取 + 旧 chunk 恢复；没有丢失任一侧行为。
- 无文本冲突，也无需要手工拼接的 hunk。

## 3. 验证

### 3.1 后端全量 pytest

```
python -m pytest -q --tb=no
48 failed, 1530 passed, 6 skipped, 1 warning, 419 subtests passed in 470.93s
```

48 条失败全部在 `vendor/JavSP/unittest`，`tests/` 与本次改动文件 0 失败：

| 组 | 数量 | 明细 |
| --- | --- | --- |
| 实时外站 | 42 | javbus 11、airav 10、javdb 9、javmenu 4、fanza 3、avwiki 2、gyutto 1、fc2 1、dl_getchu 1；逐次运行集合不同 |
| vendor 确定性 | 6 | 见 3.2，基线同样失败 |

跑完后 `test_crawlers.py` 自动回写了 10 个夹具，已 `git checkout` 恢复到提交版本；
提交树里没有抓取内容。

### 3.2 K 的 44→43 逐项核对

历史 44（`docs/superpowers/reports/2026-12-13-integration/README.md`，路线 #159 最终树）
= 40 实时外站 + 4 vendor（缺 `dist`、`scan_movies` ×2、proxyfree 空串）。

K 的 43 = 37 实时外站 + 6 vendor。差异逐项如下：

- **实时外站 40→37**：集合本身随外站响应逐次变化，不是代码回归；K 报告与本次整合
  运行都没有落在 `tests/` 或改动模块的失败。
- **vendor 4→6**：新增 `test_avid.py::test_cid_valid`（`'123_0456' != ''`）与
  `test_avid.py::test_from_file`（`'229SCUTE-1014' != 'SCUTE-1014'`）。两项在基线
  `a3948432` 的干净工作树上同样失败，属基线既有差异，不是 K 引入。
- 6 项 vendor 逐项在基线复现（`nasv2-ALL` @ `a3948432`，180 s 内）：

```
6 failed in 1.75s
test_avid.py::test_cid_valid
test_avid.py::test_from_file
test_exe.py::test_javsp_exe            (vendor/JavSP/dist 缺失)
test_file.py::test_scan_movies__not_consecutive[files0]
test_file.py::test_scan_movies__wrong_initial_id[files0]
test_proxyfree.py::test_get_url        (代理列表为空)
```

结论：43 与 44 的差全部来自实时外站波动与基线既有的两项 `test_avid`；
本路线确定性新增失败为 0。整合树为 48 = 42 实时 + 6 vendor，同一分类。

### 3.3 前端

```
npm --prefix frontend run typecheck   # 通过
npm --prefix frontend test            # 113 passed
npm --prefix frontend run build       # 通过；app.js 331.45 kB / gzip 106.57 kB
```

### 3.4 关键浏览器用例（Playwright Chromium，headless）

| 用例 | 结果 |
| --- | --- |
| `tests/next_film_detail_p0_browser.cjs` | 通过；详情首屏 0 次 `/preview/status`，拼图/剧照请求符合报告 |
| `tests/next_film_preview_browser.cjs` | 通过；缩放、拖动边界、状态与桌面/手机布局 |
| `tests/next_film_detail_browser.cjs` | 通过；长标题/多演员/缺系列、混合尺寸灯箱、加载占位与隐私 |
| `frontend/tests/nasv2-e-behavior.browser.cjs --scenario stale-chunk` | 通过；旧 chunk 404 自动恢复，非空白页 |
| `... --scenario prefetch` | 通过；chunk 请求早于鉴权完成 |
| `... --scenario filter-race` | 通过；旧请求晚到不覆盖 |
| `... --scenario visibility` | 通过；隐藏 0 请求、回焦 1 请求 |

### 3.5 行为确认

- **304**：`tests/test_task_store.py` 的 overview-groups 304 通过；另以 TestClient
  验证 `/api/tasks?view=overview`：200 的 body 与 `overview_page(scope='u:admin')`
  的服务器序列化逐字节相等、ETag 相等，`If-None-Match` 返回 304 且空 body；
  桩函数验证两个端点确实调用 `overview_page_json`/`overview_groups_json` 并传入
  `username:role`。相关定向测试 104 passed / 12 subtests。
- **任务批量**：`tests/test_task_store_batch.py` 跨页 39 选 38、50+11 分批、重复 id、
  summary/payload 不一致边界、读库不持锁，全部通过。
- **飞牛/图搜/预览/爬虫缓存**：`tests/test_fnos_*`、`tests/test_image_search.py`、
  `tests/test_j_preview_work.py`、`tests/test_local_preview.py`、
  `tests/test_crawler_resolution_cache.py` 均在上述全量运行中通过。
- **F 镜像契约**：`tests/test_docker_image_contract.py` 17 passed / 41 subtests；
  `Dockerfile` 默认 `JAVSP_WEB_BROWSER=1` 安装 chromium、chromium-driver、xvfb、
  x11vnc、noVNC；最终阶段 `FROM javsp AS release`；`release-nobrowser` 需显式
  `--build-arg JAVSP_WEB_BROWSER=0 --target release-nobrowser` 且有守卫，发布默认不用它。
  Windows 工作站无 Docker，合并树镜像体积未本地重建；F 的 audit run
  49079538533 与分支 CI 49077758223 为同脚本证据。本次候选 CI 构建默认镜像与
  sakura-compat，并对默认镜像做 Chromium/chromedriver/ffmpeg smoke。

### 3.6 A 噪声复测

用同一 `scripts/bench_nas_v2.py`，303/1000 两档、2 轮交替、15 次热请求、单客户端、
无浏览器，在整合树上做 A/A（同一代码根）：

| 阶段（303） | p50 差 |
| --- | --- |
| db_catalog | −3.9% |
| page_build_hot | −3.4% |
| page_build_cold | +0.8% |
| api_hot_304 | +0.8% |
| etag_sha256 | +29.0%（0.31→0.40 ms，亚毫秒） |

1000 档 db_catalog −10.2%、page_build_cold −6.8%、api_hot_full +1.8%。同代码仍有
±10% 级波动、亚毫秒阶段出现过 ±29%，与 A 报告“303 冷路径噪声大”一致；本次没有
可复现的系统性回退。数字保留原样，未做挑选。

## 4. CI

- 候选代码 SHA `e307890d5065a2bad592aea6ba8bdf07db36d3f3`，
  `docker-fnos.yml` workflow_dispatch（ref=`perf/nasv2-integration`）。
  该工作流在分支上只构建并验证，不推送镜像；`latest` 仅在 `main` 生效
  （最后一步 `Push verified container` 在分支上 skipped）。
- run [49093600027](https://github.com/cruz0407/javsp-web-fnos/actions/runs/49093600027)：
  **失败**。失败步骤为 `Verify SakuraMedia Host API 18`，`sakuramedia_avmoo_metadata`
  实时抓取返回“插件未返回结果”；其余步骤未执行。该步依赖公开站点实时响应，属外站波动。
- run [49094000771](https://github.com/cruz0407/javsp-web-fnos/actions/runs/49094000771)：
  **成功**。同一 SHA 重跑，Sakura `live fetch_movie verified`，默认镜像构建与
  Chromium/chromedriver/ffmpeg smoke、`/next` 桌面/手机 UI、升级回滚、
  容器内 303 + 225 项 pytest 全部通过。
- 合并树默认镜像 `javsp-web-fnos:verify` = **488,970,533 B（488.97 MB）**，
  `sakura-verify` = 508,909,110 B；与 F 路候选 488.9 MB 一致，默认镜像仍带浏览器栈。
- 失败清单（CI）：仅上述实时 Sakura 插件一次，重跑不复现；无测试或构建失败。
- 报告提交为文档增量；最终 HEAD 的同 SHA CI run 由 worker_done 附上。
- F 路原始证据：默认镜像 audit run 49079538533（release + release-nobrowser），
  分支 CI 49077758223。

## 5. 未验项

1. 真实 NAS/SMB/NFS 的 `stat` 延迟与并发；A/B/H/I/J 的数字均为本机 NTFS/临时目录。
2. 真实 Jellyfin/Emby、真实飞牛库、下载器、生产登录；浏览器全部为合成 fixture。
3. 100k 级任务表、多进程 WAL 争用、真实 `/dev/dri` VAAPI 转码（CI 无 GPU）。
4. Linux/POSIX 的 `st_ctime_ns` 失效路径与 PyInstaller 下的 `ChangeTime` 绑定。
5. 合并树镜像体积/层数与 noVNC/x11vnc 运行时（本机无 Docker；沿用 F 路同脚本 CI 证据，
   本次 CI 只 smoke Chromium/chromedriver/ffmpeg）。
6. 真机 390/320、Safari/Firefox；E 的隐藏/回焦为 headless 合成。
7. G 与 #161 的 `browser_manager`/`vnc_proxy` 隔离验证尚未进行。

## 6. 回退点

- 总回退：基线 `a39484325a7ad2dd65b9e63481904b411d3de157`（整合分支可整体丢弃）。
- 逐路回退：
  - A：`86c9fb0c`（无业务代码；删脚本/报告即可）
  - B：`48db69b3` 及其两提交；`server.py` 接线在 `e307890d`
  - C：`ebd62d39`；`_film_detail` 接线在 `e307890d`
  - D：实现 `73674db1`、测试 `0c134fc2`
  - E：`736767f3`；`main.tsx`/`TaskInspector.tsx`/`query.ts` 随实现提交
  - F：`327c38fe`，实现提交 `037d416`（`Dockerfile` + `.dockerignore`）
  - H：实现 `088862ba`，测试 `2179d8f3`、`2d5ff0a8`
  - I：实现 `47e32dfc`，测试 `e3421371`
  - J：实现 `ce9a5a70`，测试/基准 `861a1474`
  - K：实现 `21dd7261`，测试 `ec532c11`
- D 的两个索引可单独撤销：
  `DROP INDEX IF EXISTS tasks_selection; DROP INDEX IF EXISTS tasks_active_flags;`
- H/I/J 无 schema/数据迁移；B/C/E 无迁移。

## 7. G 未合并说明

G（内核加载）与 #161 的 `browser_manager`/`vnc_proxy` 改动范围重叠，合并会引入
未隔离的加载顺序与 VNC 代理行为变化。本分支不包含 G，也未包含 #161；G 需在独立
工作树/分支上单独验证后再决定。当前候选的浏览器能力仍来自基线
`browser_manager`/`vnc_proxy` 与 F 的镜像内容。

## 8. 附录：本次全量运行的 42 条实时外站失败

全部为 `vendor/JavSP/unittest/test_crawlers.py` 参数化用例，逐条如下：

```
[012717_472: airav]      [080719-976: airav]      [082713-417: airav]
[082713-417: javbus]     [082713-417: javdb]      [130614-KEIKO: javbus]
[130614-KEIKO: javdb]    [145dmn000007: fanza]    [1stars931r: fanza]
[300MIUM-1001: avwiki]   [ABP-647: airav]         [AGEMIX-175: javbus]
[AGEMIX-175: javdb]      [CND-037: airav]         [FC2-1899973: javmenu]
[FC2-2735981: javdb]     [FC2-2764073: javmenu]   [FC2-3189680: javdb]
[FC2-718323: fc2]        [FC2-718323: javmenu]    [FC2-985469: javdb]
[GANA-2156: javbus]      [GETCHU-4016932: dl_getchu] [GYUTTO-266923: gyutto]
[ION-020: javdb]         [IPX-177: airav]         [IPX-177: javbus]
[IPX-177: javdb]         [IPX-177: javmenu]       [IPZ-037: javbus]
[KING-048: javbus]       [MTF-020: javbus]        [NANP-030: javbus]
[RED-096: airav]         [SKYHD-012: airav]       [SQTE-148: airav]
[SQTE-148: javbus]       [SSIS-698: avwiki]       [STAR-299: airav]
[STAR-676: javbus]       [STARS-256: javdb]       [sqte00300: fanza]
```

按站点计数：javbus 11、airav 10、javdb 9、javmenu 4、fanza 3、avwiki 2、
gyutto 1、fc2 1、dl_getchu 1。失败原因为外站 HTTP 5xx/空文档/TLS/连接中断与
期望值变化；同一次运行中没有落在 `tests/` 或本次改动模块的失败。