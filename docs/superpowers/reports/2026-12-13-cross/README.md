# 交叉整合：#160 性能/镜像 + #161 人工验证 + G 桌面常驻

- 仓库：`cruz0407/javsp-web-fnos`
- 基线：`a39484325a7ad2dd65b9e63481904b411d3de157`
- 分支：`integration/nasv2-manual-cross`
- 候选代码 SHA：`afb5ae265475e9f2ac51c842893003fb9b2f9f49`（本文报告提交前）
- 合并顺序：#161 E2 → #160（A–F、H–K）→ G
- 未推 `main`、未更新 `latest`、未部署。

## 1. 精确输入与祖先核对

| 输入 | 任务书 SHA | 实际 tip | 核对 |
| --- | --- | --- | --- |
| #161 E2 | `c46cfad3ced39a4f9f93a22d56cdce40a9281d86` | `c46cfad3ced39a4f9f93a22d56cdce40a9281d86` | `git merge-base --is-ancestor` 通过 |
| #160 候选 | `95bb0d6c248aca805cd8536d586e4cb48cad0c32` | `95bb0d6c248aca805cd8536d586e4cb48cad0c32` | 同上 |
| G | `9f83fbe2e7e75c5b1f56d16ad7c6e5dd6b506802` | `9f83fbe2e7e75c5b1f56d16ad7c6e5dd6b506802` | 同上 |

E2 的 A/B/C/D 合并来源已在其自身历史内（`d98f7085`、`77b28e37`、`527b7000`、
`a18c7677`），没有换用旧 tip。#160 候选按任务书不含 G；G 单独作为第三步合入。

## 2. 合并与冲突决策

三个合并均为 `--no-ff`：

```
44ac6f08 merge(manual): #161 E2 manual verification     a3948432 + c46cfad3
dd2a4766 merge(perf): #160 nasv2 integration            44ac6f08 + 95bb0d6c
00404350 merge(perf): #160 G idle desktop               dd2a4766 + 9f83fbe2
```

`dd2a476654bf76029d4e7b35c5b757f5aeac4fa8` 的唯一文本冲突在 `frontend/src/main.tsx`，其余自动合并。G 的冲突在
`javsp_web/browser_manager.py` 与 `javsp_web/vnc_proxy.py`；`docker-entrypoint.sh`
由 G 直接替换（#161 未改该文件）。

| 文件 | 决策 | 保留的行为 |
| --- | --- | --- |
| `browser_manager.py` | 仅 import 冲突（`hashlib` 对 `json`），两者都保留。A 的 `BrowserManager`、会话/令牌/单桌面逻辑原样；G 的 `DesktopSupervisor`、`_pid_alive`、`run_supervisor` 原样追加 | #161 的会话权限、任务作用域、过期/取消；G 的 flock 单所有者、Xvfb resident、按需 x11vnc、只清理死 pid 的 `/tmp/.X99-lock`、只停自己启动的子进程 |
| `vnc_proxy.py` | 保留 A 的 `DesktopHub`/`_Viewer`/`forward_vnc` 签名与权限、防串屏、`revoke`；仅加入 G 的 `desktop_managed`/`ensure_desktop`，并在 `claim` 与权限复查之后、打开 RFB 之前调用 | 单查看者、切换即断开、连续撤销、Origin/管理员/归属校验；本地 x11vnc 按需启动；远程 `JAVSP_GOOGLE_VNC_HOST` 不触发本地启动 |
| `docker-entrypoint.sh` | 采用 G：先启动 `browser_manager --desktop-supervisor`，等 X socket（非致命）后 exec `app_supervisor` | 不再有裸 `Xvfb`/`x11vnc &`；应用重启不再拥有或重启桌面；x11vnc 只在查看者连接时启动 |
| `server.py` | #161 的人工验证/发现续跑路由与 #160 的 `overview_page_json`/`overview_groups_json`/immutable 资产并存 | 304 空 body 与 `private, no-cache`；权限依赖 `current_user`；`_film_detail` 缺键才回落 |
| `main.tsx` | 保留 #161 的 `ManualVerificationCenter` 全局挂载；保留 #160 的 lazy 路由表、预取、旧 chunk 恢复和 `RouteBoundary` | 验证中心入口与工作台首屏/路由均存在 |
| `TaskInspector.tsx` / `query.ts` | 保留 #160 把 `refreshRecords` 移入 `query.ts` 的结果，以及 #161 在任务页的验证入口 | 两个调用方都从 `query` 导入；没有重复定义 |
| `.github/workflows/docker-fnos.yml` | E2 的 live 检查 `continue-on-error` 与离线门禁、F 的默认镜像与浏览器 smoke、真实桌面验收并存 | live 失败只进 summary/日志；默认 target 仍安装 Chromium/Xvfb/x11vnc/noVNC |
| 全局 CSS | 自动合并；构建通过 | 验证中心与工作台样式均在最终 `app.js`/`app.css` |

人工复核：`server.py`、`main.tsx`、`TaskInspector.tsx`、`query.ts`、`api.ts`、
`style.css`、工作流均无冲突标记；前端 typecheck、单测、build 通过。

## 3. 计划文件

`docs/superpowers/plans/` 下两份计划均已存在，未覆盖。按 git blob 计算：

| 计划 | 源 SHA256（候选分支 blob） | 目标 SHA256（整合树 blob） |
| --- | --- | --- |
| `2026-12-13-manual-verification.md` | `d1f28b4d0816c3fbcdb85abb8e2be772841b1b207a4158cbf594c68707a45c20` | 同左 |
| `2026-12-13-javsp-integration.md` | `eff22798138605935f9683227fe87468d47b553f1337ea3f35fb9fe3dce54947` | 同左 |

工作区因 `core.autocrlf` 读出的字节哈希不同；上表是提交内容（LF）的哈希，源与目标一致。

## 4. 后端全量 pytest 与失败差异

命令（Windows，`PYTHONPATH=".;vendor/JavSP"`）：

```
python -m pytest -q --tb=no
39 failed, 1624 passed, 10 skipped, 1 warning, 429 subtests passed in 459.23s
```

39 条全部在 `vendor/JavSP/unittest`；`tests/` 为 0 失败。组成：33 条实时外站
`test_crawlers.py` 参数化 + 6 条 vendor 确定性失败。

### 4.1 33 条实时外站（本次逐条）

```
[012717_472: airav]      [080719-976: airav]
[082713-417: airav]      [082713-417: javbus]
[082713-417: javdb]      [130614-KEIKO: javbus]
[130614-KEIKO: javdb]    [300MIUM-1001: avwiki]
[ABC-000: prestige]      [ABP-647: airav]
[AGEMIX-175: javbus]     [AGEMIX-175: javdb]
[CND-037: airav]         [FC2-1899973: javmenu]
[FC2-2735981: javdb]     [FC2-2764073: javmenu]
[FC2-718323: javmenu]    [GANA-2156: javbus]
[GYUTTO-266923: gyutto]  [IPX-177: airav]
[IPX-177: javbus]        [IPX-177: javmenu]
[IPZ-037: javbus]        [KING-048: javbus]
[MTF-020: javbus]        [NANP-030: javbus]
[RED-096: airav]         [SKYHD-012: airav]
[SQTE-148: airav]        [SQTE-148: javbus]
[SSIS-698: avwiki]       [STAR-299: airav]
[STAR-676: javbus]
```

按站点：javbus 11、airav 10、javdb 4、javmenu 4、avwiki 2、prestige 1、gyutto 1。
原因仍是外站 5xx/空文档/TLS/连接中断与页面期望变化，和两条候选的既有分类相同。

### 4.2 6 条 vendor 确定性失败（两条候选与基线同集合）

```
test_avid.py::test_cid_valid
test_avid.py::test_from_file
test_exe.py::test_javsp_exe                 (vendor/JavSP/dist 缺失)
test_file.py::test_scan_movies__wrong_initial_id[files0]
test_file.py::test_scan_movies__not_consecutive[files0]
test_proxyfree.py::test_get_url             (代理列表为空)
```

### 4.3 与两条候选失败集对照

| 树 | 总数 | 实时外站 | vendor 确定性 | `tests/` 失败 |
| --- | --- | --- | --- | --- |
| #160 `95bb0d6c`（其报告记录） | 48 | 42 | 6 | 0 |
| #161 `c46cfad3`（本次同机复跑） | 42 | 36 | 6 | 0 |
| 交叉树 `afb5ae2` | 39 | 33 | 6 | 0 |

- vendor 6 条三棵树完全相同，均为基线既有。
- 实时外站集合每次运行都变：E2 独有 `KIDM-1137B: arzon_iv`、`FC2-238629: avsox`、
  `62knbm009: fanza`、`STARS-256: javdb`；交叉树独有 `ABC-000: prestige`；#160 另有
  `dl_getchu`、`fc2` 与更多 fanza/javdb 条目。差异全部可由外站可用性解释，
  没有落在 `tests/` 或本次改动模块。
- `test_crawlers.py` 运行后会回写 `vendor/JavSP/unittest/data/*.json`；三棵树都已在
  运行后恢复，提交中没有抓取内容。

## 5. 前端

```
npm --prefix frontend run typecheck   # 通过
npm --prefix frontend test            # 132 passed
npm --prefix frontend run build       # 通过
```

构建产物：`app.js` 347.39 kB / gzip 111.69 kB；路由 chunk 正常生成，旧 chunk 恢复与
预取逻辑未丢。CI 的同 SHA 步骤也通过。

## 6. 关键浏览器与人工验证

本地（Playwright Chromium，headless，Windows）：

| 用例 | 结果 |
| --- | --- |
| `tests/next_film_detail_p0_browser.cjs` | 通过；详情首屏 0 次 `/preview/status` |
| `tests/next_film_preview_browser.cjs` | 通过；缩放/拖动边界、状态与桌面/手机布局 |
| `tests/next_film_detail_browser.cjs` | 通过；长标题/多演员/缺系列、混合尺寸灯箱、隐私 |
| `nasv2-e-behavior --scenario stale-chunk` | 通过；旧 chunk 404 自动恢复，非空白页 |
| `nasv2-e-behavior --scenario prefetch` | 通过；chunk 请求早于鉴权完成 |
| `nasv2-e-behavior --scenario filter-race` | 通过；旧请求晚到不覆盖 |
| `nasv2-e-behavior --scenario visibility` | 通过；隐藏 0 请求、回焦 1 请求 |
| `tests/next_manual_verification_browser.cjs` | 通过；桌面与 390px、权限、跳过、超时、刷新恢复 |

CI 真实容器验收（Chromium/Xvfb/x11vnc/noVNC）见第 7 节；桌面、手机、等待/排队切换、
错误番号、取消、超时、刷新恢复均由 `manual-verification-desktop` artifact 记录。

## 7. CI、镜像与容器验收

工作流 `docker-fnos.yml` 在 `integration/nasv2-manual-cross` 上以
`workflow_dispatch` 运行，未推 main、未推镜像。

| run | SHA | 结果 |
| --- | --- | --- |
| `49099267426` | `66385948` | 全部 success；含真实桌面验收、live 非门禁、升级/回滚、`/next`、浏览器 smoke |
| `49100441225` | `afb5ae265475e9f2ac51c842893003fb9b2f9f49` | **success**：同全部步骤；真实桌面验收改用 G supervisor |

两次 run 的默认镜像：`javsp-web-fnos:verify` = 488,990,590 B（最终 run；前一 run
488,990,599 B）；`sakura-verify` = 508,929,163 B。默认镜像仍安装 Chromium、chromedriver、Xvfb、x11vnc、noVNC，smoke 通过。

## 8. G 在交叉树上的真实桌面测量

E2 原有的验收容器自己启动 `Xvfb` 和 `x11vnc`，会把 G 的按需路径藏起来。交叉树的
验收容器已改为启动 `python -m javsp_web.browser_manager --desktop-supervisor`，
并在第一个查看者之前断言没有 `x11vnc` 进程。`tests/manual_acceptance_browser.cjs`
额外记录（被动采集，不改断言）：

- 首次打开到 noVNC canvas 有像素的耗时；
- 重载重连/切换/手机各次打开耗时；
- `Xvfb`/`x11vnc` 的 RSS 与 PSS（`/proc/<pid>/smaps_rollup`）；
- 容器实际暴露端口（应为 `8090/tcp -> 127.0.0.1:8090`）。

数据来自 CI run `49100441225` 的 `manual-verification-desktop/evidence.json`
（`desktop.idle`、`desktop.opens`、`desktop.memory`、`desktop.ports`）。与 #160 的
G 报告不同，本数据来自合并树上的真实容器；合并前的热启动首开为 15,258 ms，
本次冷启动 15,166 ms，未观察到 x11vnc 按需启动带来的额外首开成本。

| 指标 | 值 |
| --- | --- |
| 首个查看者前 x11vnc | **不存在**；idle 只有 `Xvfb`（RSS 16,276 KB / PSS 14,380 KB），CI 在开桌面前另有进程断言 |
| 首次打开延迟 | **15,166 ms** 到 canvas 有像素（含 x11vnc 冷启动、noVNC 握手与 Playwright iframe） |
| 关闭/重开延迟 | 10 次打开全部 `painted`；重开/切换为 35–3,046 ms，刷新重连 513 ms |
| Xvfb RSS/PSS（开桌面后） | 32,496 KB / 20,216 KB |
| x11vnc RSS/PSS（开桌面后） | 23,552 KB / 14,600 KB |
| 暴露端口 | 仅 `8090/tcp -> 127.0.0.1:8090`，无新增 TCP 端口 |

## 9. 行为确认

| 能力 | 证据 |
| --- | --- |
| 发现续跑 | `tests/test_discovery_verification.py`、CI 验收的榜单挑战恢复 |
| 刮削续跑（单源/copy/智能补漏） | `tests/test_copy_concurrency.py`、`test_movie_copy.py`、`test_smart_copy.py`、`test_smart_gap.py`、CI 验收的补简介写入与不写错误番号 |
| 防串屏 | `tests/test_manual_browser.py`、`test_manual_verification_binding.py`、CI 验收的排队会话无桌面 socket、切换后像素不同 |
| 权限/取消/超时 | `test_manual_browser_api.py`、验收的 operator 403、cancel/timeout 终态 |
| 304/首屏 | `tests/test_task_store.py`、`test_library_overview_cache.py`、`test_library_catalog.py` |
| 任务批量 | `tests/test_task_store_batch.py` |
| 飞牛/图搜/预览/爬虫缓存 | `tests/test_fnos_*`、`test_image_search.py`、`test_j_preview_work.py`、`test_local_preview.py`、`test_crawler_resolution_cache.py` |

以上文件均在全量运行中通过；CI 容器内另跑人工验证回归、`/next`、升级/回滚、
兼容 API 与源健康/爬虫版本/复制/封面 smoke。

## 10. 未验证 / 限制

- 本机无 Docker、无 WSL，G 的容器数据只能在 CI 采集；本机只验证单元与浏览器层。
- 实时外站检查每次集合不同，不能作为门禁；CI 中 live Sakura 检查已非门禁。
- Windows 上 4 个需要 `AF_UNIX` 的 G 测试跳过，Linux CI 覆盖。
- 首次打开延迟包含 x11vnc 启动和 noVNC 握手；这是产品首次查看者的真实路径。
- 外站真实挑战仍需人工操作，未纳入自动验收。

## 11. 回退点

- `a39484325a7ad2dd65b9e63481904b411d3de157`：完全回到基线。
- `44ac6f08e305ff7f56b776ddce4fdd63d428d5b1`：只保留 #161。
- `dd2a476654bf76029d4e7b35c5b757f5aeac4fa8`：只保留 #161 + #160（不含 G）。
- `00404350806ec955a9889ee9e50a136b3f8f8c31`：加入 G。
- `afb5ae265475e9f2ac51c842893003fb9b2f9f49`：加入验收测量与真实桌面 supervisor 启动。
- 任一后续提交可用 `git revert`；无数据迁移、无配置文件变更、未推 main/latest。

## 12. G 未并入 #160 候选的说明

#160 的 `perf/nasv2-integration@95bb0d6c` 有意不含 G，因为 G 与 #161 A 同时修改
`browser_manager.py`、`vnc_proxy.py`、`docker-entrypoint.sh`。本交叉树按任务书把 G
作为第三步合入，并在合并后保留 A 的会话/权限/单桌面语义与 G 的单所有者/常驻 Xvfb/
按需 x11vnc/flock/Unix socket/无新增 TCP 端口。若 G 需要单独回退，revert `00404350806ec955a9889ee9e50a136b3f8f8c31`
即可回到 #161 + #160 的状态。