# 173 组合树隔离复验：#170 + #171（2026-12-15）

- 基线：`bc9cce4e81a14e62c819506005b4dae2c289ab7b`（`origin/main`，`git ls-remote` 复核未前进）
- 合并分支：`verify/170-171-combined`
- 合并来源（远端 tip 已复核）：
  - #170 `feat/170-integration@44aaa37bd8878bb260cba24f991293cad10b7d3b`（代码提交 `f170341a88be12b9ed8af8957ca431f3889874ef`）→ `--no-ff` 合并 `49d1b9c5c5508c3eac3bfef38852eea7cbde545f`
  - #171 `feat/171-integration@e50df60812be34329e45b8ba94714a0d7d260b78` → `--no-ff` 合并 **`a9bdd7edfa5ad12e5d0cf831ac31b364bdcf10c3`**
- 组合代码合并 SHA：**`a9bdd7edfa5ad12e5d0cf831ac31b364bdcf10c3`**
- 保留 #163/#166/#167/#168：基线 `bc9cce4e` 已含 #163（`5ed49177`、`d135f0d7`）、#166（`bc9cce4e` 自身）、#167（`99fac39a`、`11bad1d9`）、#168（`d0f8e93e`、`0fcffc00`、`901c59c6`）；本次组合未改这些文件，仅追加 #170/#171 文档与截图。
- 约束：未推 `main`/`latest`，未发布镜像，未删任何分支，未动 NAS，未新建付费资源，未使用 GitHub Actions。

## 一、隔离 VM Docker 环境与构建

- 环境：既有 VMware Workstation 隔离 VM `docker-test-171` 上的 Boot2Docker 19.03.12（Linux 4.19.130），未使用本机 WSL/Docker Desktop，未使用 GitHub Actions。
- Boot2Docker 默认 seccomp 拦截 Debian 13 glibc `clone3`（与 #171-A 记录一致）；仅在 VM 内写入 `{"defaultAction":"SCMP_ACT_ALLOW"}` 的 daemon seccomp profile 并重启 `dockerd`（未改仓库文件、未改产品代码）。
- 网络：VM 内可拉取 Docker Hub；`ghcr.io` 拉取报 `EOF`，因此主基线旧镜像无法从 GHCR 拉取，改为在 VM 内用同一 `Dockerfile` 从 `bc9cce4e` 源码构建并打 `org.opencontainers.image.revision=bc9cce4e…` 标签。
- 构建工具限制：Docker 19.03 legacy builder 会执行所有 stage，触发可选的 `release-nobrowser` 守卫失败；在 VM 的临时构建副本中截去该可选 stage，仅保留 `javsp` 阶段构建（仓库 `Dockerfile` 未改；最终 `release` stage 为 `FROM javsp AS release` 无附加指令，文件系统/配置等价）。
- 候选镜像：`javsp-web-fnos:verify`
  - ID：`sha256:92a7ec87bd84fac03568df8da8f55a3c896fe768bfbe7a338495cf1aaa23c960`
  - Size：`1,219,225,319` bytes；label `org.opencontainers.image.revision=a9bdd7edfa5ad12e5d0cf831ac31b364bdcf10c3`
  - 运行时：Python 3.12.16、Chromium/ChromeDriver `156.0.8078.149`（Debian 13 trixie）、ffmpeg `7.1.6`、noVNC、x11vnc、Xvfb、Pillow `12.3.0`
- 旧基线镜像（升级回滚对照）：`javsp-web-fnos:main-bc9cce4e`
  - ID：`sha256:f182607a545a8de3d7f8ff720a8472fce20bb603b15f6c1a29f21252346ecc59`
  - Size：`1,219,104,241` bytes；label revision `bc9cce4e81a14e62c819506005b4dae2c289ab7b`
  - 说明：由 `bc9cce4e` 源码本地构建，非 GHCR 已发布 digest；同 Dockerfile、同依赖层。
- 证据：`evidence/image-inspect.txt`、`evidence/summary.json`。

## 二、Docker 内回归结果

| 套件（镜像内，挂载 `tests/` 只读） | 结果 |
| --- | --- |
| `tests/test_fnos_thumb_audit.py -v`（#170 真实缓存命名/版本链/巡检） | **27 passed**（3.74s，逐项见 `evidence/container-tests.log` 第 1–38 行） |
| #170 相关回归：`test_fnos_bridge`、`test_fnos_bridge_api`、`test_fnos_incremental`、`test_fnos_poster_refresh`、`test_fnos_poster_force_refresh`、`test_poster_display_166b`、`test_fnos_writes_164b` | **137 passed**（7.07s） |
| #171 手动验证/发现/会话/夹具/reaping 套件（`test_manual_browser_session`、`test_manual_browser`、`test_manual_browser_api`、`test_discovery_verification`、`test_discovery_priority`、`test_discovery_chromium`、`test_manual_verification_task`、`test_manual_verification_binding`、`test_manual_acceptance_fixture`、`test_cookie_e2e_fixture`、`test_browser_reaping`） | 初始 **4 failed, 136 passed, 1 skipped, 44 subtests**；均为 `tests/test_discovery_chromium.py` 因容器镜像有意移除 Selenium Manager、该旧测试未显式传 `Service` 导致 `NoSuchDriverException`。测试-only 修复（`1eb9d62823fc699039b68c2e3e39219c9337ce68`，仅 `tests/test_discovery_chromium.py` 按 `test_cookie_e2e_recovery.py` 同方式显式选择 `/usr/bin/chromedriver`）后复跑：**5 passed, 1 skipped**（该文件）与 **140 passed, 1 skipped, 44 subtests passed**（全套 38.95s）。原始失败日志保留在 `evidence/container-tests.log`，修复后日志见 `evidence/container-tests-171-fixed.log`。 |
| `tests/test_cookie_e2e_recovery.py`（独立进程，真实无头 Chromium + FastAPI 夹具） | **4 passed, 3 subtests passed**（68.95s） |

本机（Windows，非替代 Docker 验收）：`npm --prefix frontend run typecheck` 通过；`npm --prefix frontend test` **178 passed**；`npm --prefix frontend run build` 通过；`PYTHON=python node tests/next_fnos_thumb_audit_browser.cjs` 桌面 1440×900 与手机 390×844 全部通过（不可检测/旧图/正常/分类/失败重试/进行中防重复/无变化/隐私/键盘）。

## 三、#170 真实缓存命名矩阵

真实命名依据 #170-A 只读核实的 `/vol2/trim.media/cache/img` 布局：`poster-<guid>.webp.400.0.-1` 旧固定名与 `poster-<guid>-vN.webp.400.0.-1` 当前版本名；全部用临时 SQLite/合成图片/只读缓存模拟，隔离于生产。

| 组合 | 真实缓存命名/夹具 | 期望 | 用例 | 结果 |
| --- | --- | --- | --- | --- |
| A 仅旧固定名 | 仅 `poster-<guid>.webp.400.0.-1`（旧图）；另放 `.540` 非 400 缓存；当前 v1 无缓存 | `unverified`、`legacy_display=1`、零写库/零删缓存、目标哈希不变 | `RealCacheNamingTests.test_old_fixed_cache_only_is_unverified_with_zero_writes` | PASSED |
| B 旧固定名 + 当前 v1 共存 + fanart | `poster-<guid>.webp.400.0.-1` + 正确 `poster-<guid>-v1.webp.400.0.-1` + 旧 `fanart-<guid>.webp.400.0.-1` | `fresh=1`、`display_verified=1`、`detected=refreshed=0`；只比对当前 v1，fanart 不参与判定，零写 | `RealCacheNamingTests.test_old_fixed_and_correct_current_v1_coexist_is_fresh_without_refresh` | PASSED |
| C 当前 v1 旧图 + 只读残留 | `poster-<guid>-v1.webp.400.0.-1` 旧图；`os.remove` 被 `PermissionError` 拒绝（只读缓存）；刷新后旧缓存保留 | 升 v2、`address_changed=1`/`display_verified=0`；旧 v1 缓存字节不变；再跑两次不换版且 `unverified/待生成`；v2 缓存出现并读到新图后才 `fresh`/`display_verified=1` | `RealCacheNamingTests.test_v1_stale_refreshes_to_v2_retains_old_cache_and_never_versions_again`、`SafetyAndFailureTests.test_readonly_cache_refreshes_without_claiming_cache_purge` | PASSED |
| D 同 GUID 其它分片/其它 GUID 隔离 | 同 GUID 其它分片旧固定名 + 不同 GUID 缓存；当前 v1 旧图 | 仅刷新当前影片 v2；其它分片记 `legacy_display`、其它 GUID 缓存字节不变；`checked=1` | `RealCacheNamingTests.test_real_suffix_same_guid_other_shard_and_other_guid_are_isolated` | PASSED |
| 真实后缀读失败 | 当前 v1 缓存 `PermissionError` | `unverified`、`address_changed=display_verified=0`、零写 | `RealCacheNamingTests.test_real_suffix_read_failure_is_unverified_with_zero_writes` | PASSED |
| 并发生成只升一次版本 | 两线程同时巡检同一影片 | 仅一次 `refreshed`、v2 仅一份文件 | `RealCacheNamingTests.test_real_suffix_concurrent_audits_generate_only_one_new_version` | PASSED |
| 旧图才刷新/正常不写 | 未变同步检测旧 400px → 刷新；正常压缩/裁剪 `fresh` 零写；二次同步零刷新零内容写 | 仅旧图 `refreshed=1`，其余零写 | `test_unchanged_sync_detects_stale_400px_display_and_refreshes_one_film`、`test_normal_compression_and_crop_are_fresh_with_zero_writes`、`test_second_sync_same_data_zero_refresh_and_zero_content_write` | PASSED |

- 只读残留：组合 C 与 `test_readonly_cache_refreshes_without_claiming_cache_purge` 同时验证刷新成功但旧缓存不删除、不声称 `cache_purge`。
- fanart 忽略：组合 B 中 `fanart-<guid>.webp.400.0.-1` 不进入 `item.display`，只留在当前 rel 判定之外。
- 完整 27 项输出见 `evidence/container-tests.log`（含并发跳过、失败限次、保护手动/外部海报、轮巡不遗漏、性能预算等）。

## 四、#171 隔离六步与冷暖/首帧/验证后可见时间

夹具：本地 `127.0.0.1` 隔离站 `tests/manual_acceptance_app.py`，真实发现 UI + 人工验证中心 + noVNC/Chromium 桌面，操作员点击画布按钮后服务端才下发同站 `HttpOnly; SameSite=Lax` Cookie；旧榜 `OLD-001..025`，本轮标记 `R<marker>-001..050`（第 1/2 页各 25，第 3 页 200 空页结束）。全部证据只含状态/计数/耗时，不含 Cookie 值、令牌或页面正文。

冷 3 轮（每轮新建容器）与暖 3 轮（同一容器连续 3 轮）均 **outcome=passed**：
- 六步 `[1..6]` 全 `ok=true`；`complete_board_50=true`（`snapshot_count=0`，`complete=50`）、`page1_valid_request=true`、`page2_valid_request=true`、`page3_end_request=true`；
- 普通发现 API 返回 50 条新标记且无 `error_code`；DOM 第 1 页与第 2 页末条可见；验证提示/内联提示清零；
- warm reload 保留本轮标记；验证后刷新后新标记仍可见且 `after_verification_refresh_completed=true`；
- `http_only_same_site_cookie=true`、`cookie_not_leaked=true`、`accept_state_redacted=true`、`page_errors=[]`。

| 轮次 | 容器健康 | 旧榜首次可见 | noVNC 首帧 | 点击→新标记可见（验证后可见时间） | verification done | warm reload→标记 | 50 条/第 2、3 页 | Cookie 不泄露 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | --- | --- |
| cold-1 | 2820.5 ms | 1970 ms | 819 ms | 2724 ms | 2504 ms | 389 ms | 通过 | 通过 |
| cold-2 | 2815.6 ms | 1968 ms | 692 ms | 2383 ms | 2312 ms | 865 ms | 通过 | 通过 |
| cold-3 | 2801.3 ms | 1956 ms | 929 ms | 2126 ms | 2018 ms | 890 ms | 通过 | 通过 |
| warm-1 | 同一容器 | 1965 ms | 933 ms | 2078 ms | 2027 ms | 374 ms | 通过 | 通过 |
| warm-2 | 2804.2 ms（容器） | 921 ms | 913 ms | 2868 ms | 2044 ms | 877 ms | 通过 | 通过 |
| warm-3 | 同上 | 448 ms | 815 ms | 2611 ms | 1772 ms | 387 ms | 通过 | 通过 |
| **冷中位** | 2815.6 ms | 1968 ms | 819 ms | **2383 ms** | 2312 ms | 865 ms | — | — |
| **暖中位** | — | 921 ms | 913 ms | **2611 ms** | 2027 ms | 387 ms | — | — |

负例 UI（`tests/cookie_e2e_negative_browser.cjs`）`outcome=passed`：取消保留旧榜并可重试、切榜迟到不覆盖当前榜、空页失败保留旧榜并重试成功（`retry_to_new_marker_ms=1966`）；全部 `cancel_*`、`switch_*`、`empty_*` 断言为真，`page_errors=[]`。详见 `evidence/cookie-e2e-cold-{1,2,3}.json`、`evidence/cookie-e2e-warm-{1,2,3}.json`、`evidence/cookie-e2e-negative.json`。

### 真实桌面冷/暖（manual acceptance）

- 容器健康：`2835.4 ms`；真实 noVNC 桌面打开并绘制像素 10 次：`[954, 826, 741, 1117, 714, 14, 570, 12, 665, 2410]` ms，`painted` 全为 true；首个桌面（冷）`954 ms`，后续暖打开 `12–2410 ms`。
- 阶段/终态：`starting(false,false) → opening(false,false) → waiting(true,true)`；`completed`、`cancelled`、`timeout` 终态记录均 `viewable=false`；跳过/取消/超时均未成功写入；第二个来源不被等待中的第一个来源阻塞。
- 进程清理：`zombiesBefore=0`、`zombiesAfterFirstCopy=0`、`zombiesAfter=0`；容器内 `test_browser_reaping.py` 17 tests OK（8.552s）；Xvfb/x11vnc 内存采样与端口 `8090/tcp -> 0.0.0.0:18080` 记录在 `evidence/manual-acceptance-evidence.json`。
- 会话 ID 在入库证据中脱敏为 `<fixture-session-id>`。

## 五、升级与回滚演练

- 命令：`scripts/rehearse_upgrade.py --old-image javsp-web-fnos:main-bc9cce4e --new-image javsp-web-fnos:verify`，在 VM 内以候选镜像作驱动容器（挂载 `/var/run/docker.sock`、VM 的 `docker` CLI、`--network host`、共享 `/tmp/rehearse`），等价于 CI 的宿主机 Docker 演练。
- 结果：**`upgrade/restart/rollback passed`**（`mode: Docker`，`upgraded_data_delta_bytes: 4096`）。
- 覆盖：旧镜像启动与索引、停写备份完整性（文件大小 + SHA-256）、新镜像升级与强杀重启、同镜像独立端口旧 JSON 迁移/重启幂等、回滚旧镜像后新任务 404、任务/预设/扩展/媒体哈希保留、飞牛写入目标不存在。完整日志见 `evidence/upgrade-rollback.log`。

## 六、远端分支预核（未执行删除）

基于 `git ls-remote origin`、`git merge-base --is-ancestor`、`gh api repos/cruz0407/javsp-web-fnos/pulls?state=all`、`gh run list`：
- 开放 PR：**0**（仓库 3 个 PR 均已在 2026-11/12 关闭或合并，均非 166/167/168/170/171 分支）。
- 活动 GitHub Actions：**0 个进行中/排队**；各集成分支最近一次运行见下表。

| 远端分支 | 远端 tip | 相对 main 祖先 | 未入 main 提交/说明 | 最近运行 | 本次判定（不执行删除） |
| --- | --- | --- | --- | --- | --- |
| `feat/166-integration` | `bc9cce4e81a14e62c819506005b4dae2c289ab7b` | **是**（tip=main） | 无 | success `49192056391` | **可删候选**；本机 166-E worktree 仍指向该分支（删远端不影响本地） |
| `feat/167-integration` | `2b05b110d63caec7ea15739bca31e858afc10fe3` | 否（merge-base `11bad1d9`） | 仅 2 个 docs 提交 `8c8f4e75`、`2b05b110`；主分支已有等价报告内容（文件 diff 为空）但提交非祖先 | success `49139151907`（head `11bad1d9`） | **保留**（非git祖先，避免丢提交；确认可弃文档后可删） |
| `feat/168-integration` | `901c59c64f43b5da2752f46da50333e0c7c9d358` | **是** | 无 | success `49144940812` | **可删候选** |
| `feat/170-integration` | `44aaa37bd8878bb260cba24f991293cad10b7d3b` | 否（merge-base `bc9cce4e`） | 含 #170 全部提交；已合入 `verify/170-171-combined@a9bdd7ed`，尚未入 main | success `49350242967`（head `f170341a`） | **保留**（未合 main；本次复验与本地 170-E 依赖） |
| `feat/171-integration` | `e50df60812be34329e45b8ba94714a0d7d260b78` | 否（merge-base `bc9cce4e`） | 含 #171 全部提交；已合入 `verify/170-171-combined@a9bdd7ed`，尚未入 main | failure `49371589204`（head `e50df608`） | **保留**（未合 main；最新 CI failure，需以本次隔离复验/后续修复为准；本地 171-E 依赖） |

其余同编号远端子分支：`feat/166-C-force-refresh`、`fix/166-B-poster-display`、`feat/167-A-backend`、`feat/167-B-frontend` 均为 main 祖先（可删候选但未执行）；`feat/170-B-thumb-audit`、`feat/170-C-thumb-ui` 已入 `feat/170-integration`（保留）；`feat/171-B1-session`、`feat/171-B2-recovery`、`feat/171-C-cookie-e2e`、`feat/171-F-ui` 已入 `feat/171-integration`（保留）；`feat/168-snapshot-toggle`（`200ee127`）非 main 祖先（保留）。所有分支 `protected=false`。

## 七、已有证据复用说明

- 本次在组合 SHA `a9bdd7ed` 上**实际重跑**了上表全部 Docker 验证、缓存矩阵、升级回滚与真实桌面/冷暖轮次，不以旧结果替代。
- 对照引用：#170 报告记录的同 SHA CI（run `49350242967`，head `f170341a`）success；#171-A/C/F 报告与 171-E 既有本地证据（e50df608 附近）仅作基线/上下文对照，未用于替换本次组合复验结果。

## 八、未验与边界

- **真实 NAS/飞牛缓存未验**：未挂载 `/vol2/trim.media/cache/img`、未读 `trimmedia.db`、未写任何媒体/数据库/缓存；#170 矩阵为临时目录 + 合成图片 + 本地回环 HTTP；真实媒体令牌/展示图 200 响应仍未验证。
- **真实站点未验**：真实 `f101w.com`/`javlibrary.com` 的挑战未绕过、未人工完成、未读取/导出任何真实 Cookie、令牌或页面正文；六步/负例均为本地隔离夹具。
- **构建环境差异**：VM 为 Boot2Docker 19.03.12 + daemon 级 `SCMP_ACT_ALLOW`；当前 Docker Hub `python:3.12-slim` 为 Debian 13 trixie/Chromium 156，镜像大小 1.22 GB，与历史 CI 镜像 digest/大小不可直接比较；VM 内 GHCR 不可达，旧基线镜像为本地 `bc9cce4e` 源码构建；仅构建默认浏览器镜像，未构建 `sakura-compat`/`release-nobrowser`。
- **未跑全套 `/next` 容器浏览器套件与 Sakura 18 套件**：本轮执行了前端 typecheck/178 单测/build、#170 缩略图巡检桌面/手机浏览器用例、Docker 真实桌面验收与 #171 Cookie 冷/暖/负例；完整 CI 其它套件留待 main 合入前同 SHA CI。
- **测试-only 修复**：`1eb9d62823fc699039b68c2e3e39219c9337ce68` 仅改 `tests/test_discovery_chromium.py`（显式 `Service`），不改变 `a9bdd7ed` 产品代码树；初始 4 项失败日志保留在 `evidence/container-tests.log`。
- 未推 `main`/`latest`，未删分支，未发布镜像，未部署，未触碰 NAS。

## 九、证据文件

- `evidence/summary.json`：机器可读汇总（合并 SHA、镜像、轮次、缓存/时间/祖先信息）
- `evidence/image-inspect.txt`：候选镜像 inspect
- `evidence/container-tests.log`：初始容器测试（含 4 项 Selenium Manager 测试失败原始记录）
- `evidence/container-tests-171-fixed.log`：测试-only 修复后 Chromium 5 passed/1 skipped 与 171 全套 140 passed/1 skipped/44 subtests
- `evidence/cookie-e2e-cold-{1,2,3}.json`、`evidence/cookie-e2e-warm-{1,2,3}.json`：六轮脱敏六步与耗时
- `evidence/cookie-e2e-negative.json`：负例 UI 脱敏证据
- `evidence/manual-acceptance-evidence.json`：真实桌面冷/暖、进程 reaping、终态与内存脱敏证据
- `evidence/upgrade-rollback.log`：升级/重启/回滚演练日志
