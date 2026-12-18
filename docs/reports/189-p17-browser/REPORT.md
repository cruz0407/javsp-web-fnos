# 189 · P17 浏览器级三 bug 根因与修复（预览二击卡 / FC2 封面占位 / 远程浏览器启动失败 + MissAV/JavLibrary CF）

- 分支：`cruz0407/189-p17-browser`（基线 `origin/go` = `bddef1c8`；8092 预览镜像当时构建自 `ab4ea0f6`，即同一代码基线）
- 提交：`f5877aa9`（A/B/C 修复 + CI 门）→ `ab470a26`（MissAV parity：locale en→cn、dm 前缀、Go 取请求对齐、探针脚本）→ 本 REPORT
- 验证环境：本机 Windows 11 / Go 1.26.12（模块缓存工具链）/ Python 3.12.10 / Playwright Chromium 1255；NAS 192.168.5.250：8092 = `javsp-go-preview`（GO 预览）、8090 = `javsp-web-fnos`（PY 生产，只读对照，不动）；NAS 侧命令由协调者用 `nas_ssh.py` 代跑（凭据不入任务书）。
- 证据目录：`docs/reports/189-p17-browser/evidence/`

## 0. 结论

| Bug | 根因（证据） | 修复 | 真实浏览器复验 |
| --- | --- | --- | --- |
| A 预览二击恒卡「正在加载预览…」 | 共用前端缺陷（PY 8090 与 GO 8092 同时复现）：`FilmPreview.tsx` 的 `<img>` 在 `onLoad` 前无布局尺寸（`imageSize` 依赖 `natural`，`natural` 只由 `onLoad` 写入），同时 `visibility:hidden` + `loading="lazy"` + `fetchPriority="low"`。二次 SPA 进入时位图已在浏览器缓存 `complete=true natural=1280x1932`，新元素不再触发 `onLoad` → `natural` 恒 0 → 永远 hidden + 加载文案（实测旧 8092/8090 二次/三次进入均 `{"phase":"ready","loading":"正在加载预览…","complete":true,"natural":[1280,1932],"visibility":"hidden","style":["",""]}`） | `preview.ts` 新增 `previewSheetSize(columns, frames)` 对齐后端 `local_preview.collage_size`（320×180 tile、132 header）预留拼图布局盒；`FilmPreview.tsx` 用预期拼图盒（加载后切换真实 natural）计算 fit/pan/imageSize，去掉 `visibility` 门，`loading="eager" fetchPriority="auto"`，并新增挂载时从 `img.complete && naturalWidth>0` 自愈 natural 的 effect（覆盖缓存图漏发 load） | 旧 8092/8090 用新 e2e 复现失败；修复后本机 PY 夹具(18192) 与 GO 二进制(18193) 真实浏览器：首击/二击/历史回退/连点/按钮与双击缩放均出图；CI：Python 容器门与 Go 预览容器门均绿 |
| B FC2 日榜 20 卡占位水印 | **GO 特有 parity 缺陷**：`go/internal/wire/discovery.go::wideCoverSource` 对所有图片 URL 机械追加 `_fanart`；PY `discovery.wide_cover_source` 只对同目录 `<id>ps.jpg` 派生 `<id>pl.jpg`（DMM/JavLibrary 海报）。FC2 外链 `contents-thumbnail2.fc2.com/.../xxx.jpg` 的 `_fanart.jpg` 在 FC2 CDN **HTTP 404** 且响应体是 image/png 占位图（356×201）→ `<img>` 正常解码“成功”，不触发 fallback，20 卡全水印。真实浏览器 network：GO 20× `_fanart` 404；PY 20× 原始封面 200（356×356） | 逐字对齐 PY `wide_cover_source`（仅 `(?i)^(.+)ps\.jpg$`、https、无 userinfo、非同名目录、保留 query/fragment），FC2 `source_fanart` 回归空串，前端 `catalogArtwork` 回落到真实 `cover` | 真实浏览器 GO 8092 旧构建 20 卡 natural 全 356×201 + 20×404；PY 8090 20 卡 356×356 + 20×200；修复后 Go 单测/ PY 单测锁定 `source_fanart==""` 与全量 Python 用例 |
| C `terminal_reason=browser_start`「远程浏览器启动失败」 | 预览容器（Xvfb:99 活、supervisor 活、`/usr/bin/chromium` 在、`JAVSP_BROWSER_ENGINE=go`）下 **GO 引擎与桌面 supervisor 租约协议不匹配**：Go `XDesktopLease.Acquire` 发 `browser-acquire <owner>`；`javsp_web/browser_manager.py::DesktopSupervisor._answer`（P8 只移植了 `go/internal/browser`，未移植 191-p3b-linux 的 Python supervisor 租约实现）只认 `vnc-start/status`，回 `error unknown command` → Go `ErrLeaseUnsupported` → `stop("browser_start", "人工验证需要更新后的 Web 面板")`。NAS 直接探针输出 `b'error unknown command\n'`；8092 上 MissAV 自动验证记录 `terminal_reason=browser_start, error_code=browser_start, viewable=false`（`evidence/broker-verification-old-8092-browser_start.json`） | 移植 191-p3b-linux（`6d52ce47`）的 supervisor `browser-acquire/browser-release` 连接绑定租约（busy/EOF 释放/shutdown 唤醒/`browser_lease_owner` status）、`DesktopLeaseClient/acquire_desktop_lease`、`javsp_web/tasks.py` Python Google headed 浏览器跨进程租约与 `tests/test_desktop_lease.py` | CI go-preview 新门：容器内 `abrun`（生产 `browser.Manager` + rod + `XDesktopLease`）在 Xvfb:99 启动/**真实 headed Chromium** 加载本地页面，`state=done, passed=true, lease_kind=xdesktop`；NAS 部署后复验见 §4 |

生产 `javsp-web-fnos`（8090）只读结论（协调者 NAS 实测，未改动）：无 Xvfb 进程、`/tmp/.X11-unix` 无 X99 → **PY 远程浏览器失败是桌面 supervisor 死亡且 PY entrypoint 无 respawn**（与 GO 预览容器不同：后者 Xvfb/supervisor 存活，失败在租约协议）。修复建议（供业主决策，本次不动生产）：恢复选项 = 重启生产容器，或后续把 P6-vnc 的 entrypoint respawn 方案回合入生产 `docker-entrypoint.sh`；不建议本次越权修改。

## 1. Bug A：影片预览二次进入死锁

### 1.1 真实浏览器复现（旧构建）

用 Playwright Chromium 对 NAS 旧构建做 SPA 进入（影片库 → 影片详情 → 返回 → 再进入）：

- GO 8092（`evidence/bugA-old-go-8092.json` / `.jpg`）与 PY 8090（`evidence/bugA-old-py-8090.json` / `.jpg`）在**第二次进入**均出现 `phase=ready`、`loadingText="正在加载预览…"`、`img.complete=true, naturalWidth=1280, naturalHeight=1932, visibility=hidden, styleWidth="", styleHeight=""`、`rect=[339,512]`（尺寸来自 CSS max-height/固有比例，但被 hidden+加载蒙层盖住）。PY 8090 的第三/滚动后仍卡（缓存图不会再触发 load）。
- 新 e2e 直接对旧 8092 运行也精确失败于同一状态：
  `Error: desktop: second entry: preview sheet is not visible: {"phase":"ready","loading":"正在加载预览…","complete":true,"natural":[1280,1932],"visibility":"hidden","style":["",""],"rect":[339,512]}`
- 结论：`API 侧 preview/status=done、preview 200/304` 与前端状态一致；不是缓存坏响应，而是**前端加载门自锁**（同时 `loading=lazy` + 0×0 布局在非缓存路径也会延迟/阻塞请求，`visibility` 依赖 `onLoad`）。

### 1.2 修复

- `frontend/src/features/film/preview.ts`
  - 导出 `previewSheetSize(columns, frames)`：镜像后端 `local_preview.collage_size`（`FRAME_WIDTH=320 / FRAME_HEIGHT=180 / HEADER_HEIGHT=132`，columns/frames 夹在 1..40，rows=ceil(frames/columns)）。40 帧 4 列 → `1280×1932` 与真实拼图一致；2 列 40 帧 → `640×3732`。
- `frontend/src/features/film/FilmPreview.tsx`
  - `expectedSize = previewSheetSize(current.columns, total)`；`box = natural>0 ? natural : expectedSize`；`fit/canPan/zoom/pan/imageSize` 全部基于 `box`（加载前即可有正确布局盒；加载后无缝切到真实 natural）。缩放/拖动/双击语义不变（同一套 `previewZoomPan/previewScaleStep/...`）。
  - `<img>`：`loading="eager"`、`fetchPriority="auto"`（主内容不再 lazy+low）；移除 `visibility: imageSize ? 'visible' : 'hidden'` 门（加载中由 `.film-preview-loading` 覆盖层提示，不再让图元 0×0/隐藏）。
  - 新增 `imageRef` + `useEffect(..., [phase, version, task.id, imageFailed])`：若 `image.complete && naturalWidth>0` 则直接 `setNatural` + `setImageLoading(false)`，治愈缓存图漏发 `load` 事件的路径。
- 单测：`frontend/tests/film-preview.test.ts` 增加 `previewSheetSize` 用例（40 帧 4 列、1 帧、2 列 5 帧、1 列 40 帧、40 列、缺失/非法默认、超界夹取）；`npm test` 184 pass，`npm run typecheck` 通过。

### 1.3 真实浏览器复验（修复后）

本机双栈 harness（同一份构建产物 `javsp_web/web/assets/next`）：

- **PY 栈**：`scripts/next_preview.py --task-detail --film-preview`（18192）生成真实 40 帧拼图（`/app` 侧 `POST /api/tasks/preview-real/preview` → `done 40/40 columns=4`）。
- **GO 栈**：本机 `javsp-go.exe --data-dir <fixture>`（18193），夹具由 `scripts/next_go_preview_fixture.py` 生成（tasks.json + 真实 libx264 90s 视频/PIL 海报横图；Go 启用 tasks.json→tasks.db 迁移），`POST /api/tasks/preview-real/preview` → `done 40/40 columns=4`。

新 e2e `tests/next_film_preview_reentry_browser.cjs`（desktop 1440×900 + mobile 390×844）：

| 步骤 | PY 18192 | GO 18193 |
| --- | --- | --- |
| 首击出图 | natural `[1280,1932]`，白框 `[339,512]` | 同 |
| 二击（SPA，缓存图） | 无 loading、visibility visible、style `339.213px/512px`、rect `[339,512]` | 同 |
| 历史 back/forward | 同上 | 同上 |
| 连点（快速进出） | 同上 | 同上 |
| 放大 125% / 双击 200% / 双击回适应 | `[424,640]` / `[678,1024]` / `[339,512]`，标签「适应」 | 同 |
| 移动端 | `[271,409]` → 放大 `[339,511]` → 200% `[542,817]` | 同 |

证据：`evidence/reentry-local-py.json`、`evidence/reentry-local-go.json`、`evidence/py-smoke/*`、`evidence/go-smoke/*`（截图：首击/二击/缩放，desktop+mobile）。既有 `tests/next_film_preview_browser.cjs`（mock 状态机 + 缩放/拖动/双指/滚轮/任务详情）回归通过（`evidence/mock-preview-regression.log`）。

### 1.4 CI 门（A，两栈）

- Python 镜像（build job）：`NEXT_TEST_IMAGE="$IMAGE" npm --prefix frontend run test:browser:reentry` — 在 CI 构建的生产容器里用真实 `next_preview.py` + ffmpeg 生成真实预览并跑上述 e2e（run 50347868674 该步 ✓）。
- Go 预览镜像（go-preview job）：同一脚本 `P17_BASE_URL=http://127.0.0.1:18091 P17_USER=admin P17_PASS=admin P17_TASK=preview-real node tests/next_film_preview_reentry_browser.cjs`，对 Go 容器真实后端的预览（Go `artwork` 包 ffmpeg 生成）跑二击/连点/缩放（run 50347868674 该步 ✓）。
- 新增 npm script：`frontend/package.json` `"test:browser:reentry"`；新增夹具脚本 `scripts/next_go_preview_fixture.py`。

## 2. Bug B：FC2 内容市场日榜占位水印

### 2.1 真实浏览器取证（旧构建，同刻双栈）

- rankings JSON 的 `cover/source_cover` 两栈完全相同（`contents-thumbnail2.fc2.com/...`）；差异在 `source_fanart`：GO 把它拼成 `..._fanart.jpg`，PY 返回空串（`evidence/bugB-go-8092.json` / `bugB-py-8090.json` 的 cards 段为浏览器渲染结果；API 原始对照：GO `source_fanart=..._fanart.jpg`，PY `source_fanart=""`）。
- 真实浏览器 network（Chromium）：
  - GO 8092：20 个 `<img>` 请求 `..._fanart.jpg/png` 全部 **404**（`content-type: image/png`），但解码为 356×201 占位图，`naturalWidth=356, naturalHeight=201`，无 `.artwork-missing` → 20 卡全占位水印；console 20 条 `Failed to load resource: 404`；无 CSP 报错、不是 ERR_BLOCKED/hotlink/egress。
  - PY 8090：20 个 `<img>` 请求原始封面全部 **200**，356×356，正常封面。
- 直接 curl 验证 FC2 CDN：`...jpg` 200（356×356 真图）；`..._fanart.jpg` 404 且 body 为占位 PNG —— 说明 `_fanart` 是**不存在的派生 URL**，不是 egress/DNS/403。

### 2.2 根因与修复

- PY `javsp_web/discovery.py::wide_cover_source`（`_POSTER_NAME = (?i)^(.+)ps\.jpg$`，仅同目录 `<id>ps.jpg` → `<id>pl.jpg`，且 schema=https、无 userinfo、排除同名目录 `xxxps/xxxps.jpg`）。
- GO `go/internal/wire/discovery.go::wideCoverSource` 原实现对任意 png/jpg/jpeg/webp 后缀追加 `_fanart` —— 与 PY 不同源（P8 移植时简化的 parity 缺陷）。
- 修复：GO `wideCoverSource` 逐字对齐 PY（`posterNameRE`、https/userinfo 校验、目录末级同名排除、raw query/fragment 保留）。FC2、通用 jpg/webp、已 wide URL 一律返回空。
- 前端 `catalogArtwork(item, fanart=true)` 既有逻辑：`source_fanart` 为空 → 用 `source_cover`（真实封面），已由 `frontend/tests/ranking-card-artwork.test.ts` 锁定。
- 单测：
  - Go `go/internal/wire/discovery_wide_test.go`：PY `tests/test_discovery_subscriptions.py` 的全部 `wide_cover_source` 用例 + FC2 三例；`TestFC2RankingCardsDoNotFabricateSourceFanart` 断言 `cover==source_cover`、`source_fanart==""`；同步修正旧断言 `TestAppInventoryMarksOwnedFilms`（原断言 `source_fanart=..._fanart.jpg` 正是 bug 行为）。
  - Python `tests/test_discovery_subscriptions.py::test_fc2_ranking_api_keeps_source_fanart_empty`（FC2 缓存条目 API 返回 `cover==source_cover`、`source_fanart==''`）。
- 说明：不需要服务端封面代理/缓存——两栈在修复后均直接用 FC2 CDN 真封面（PY 已 200），GO 现与 PY 行为一致。

## 3. Bug C：远程浏览器启动失败（人工验证中心 `browser_start`）

### 3.1 根因链（NAS 证据 + 代码核对）

1. 预览容器 `javsp-go-preview`（镜像 `go-preview-ab4ea0f`）：`JAVSP_BROWSER_ENGINE=go`，pid1 `javsp-go`、entrypoint `go_browser_bridge.py`、`browser_manager --desktop-supervisor` 存活，Xvfb `:99` 活、`/tmp/.X11-unix/X99` 在，`/tmp/javsp-xdesktop.sock` 在。
2. 在容器内向控制 socket 发 `browser-acquire probe` → 实际应答 **`b'error unknown command\n'`**（协调者代跑）；supervisor `_answer` 只实现 `vnc-start` / `status`。
3. Go 引擎 `go/internal/browser/lease.go::XDesktopLease.Acquire` 收到 `unknown command` → `ErrLeaseUnsupported`；`fetch.go` 把它转成 `stop("browser_start", "人工验证需要更新后的 Web 面板")`；`browserErrorCodes["browser_start"] = failed/browser_start`。
4. 8092 旧构建上 MissAV 自动验证记录（`evidence/broker-verification-old-8092-browser_start.json`）：`state=failed, error_code=browser_start, terminal_reason=browser_start, session_id=HB8Lzd6MI5QNKbN3n62FaHat, viewable=false` → 前端人工验证中心显示「远程浏览器启动失败」。
5. 为何缺：P8（`9850e1cb`）从 `go-full` 原样移植了 `go/internal/browser/**`（含租约客户端），但**未同步** 191-p3b-linux（`6d52ce47`）对 `javsp_web/browser_manager.py` / `javsp_web/tasks.py` / `tests/test_desktop_lease.py` 的 supervisor 租约实现。
6. 不是 rod launch flags / DISPLAY / sandbox / /dev/shm / user-data-dir 问题：租约在任何浏览器启动之前就失败（`lease.Acquire` 在 `m.factory()` 之前）；容器内 Go 进程继承 entrypoint 的 `DISPLAY=:99`，Chromium 路径探测与参数在 CI 的 abrun 门中真机验证通过。

### 3.2 修复

- `javsp_web/browser_manager.py`（移植 `6d52ce47`）：
  - `DesktopSupervisor.browser_lease`、`_answer` 支持 `browser-acquire <owner>`（busy 拒绝、缺 owner 拒绝、租约绑定连接、EOF 自动释放、`browser-release` 仅 holder 生效、未知命令保持 `error unknown command`）、`status` 增加 `browser_lease_owner`、`shutdown` 唤醒/关闭 holder 连接。
  - `DesktopLeaseClient` / `acquire_desktop_lease`（PY Google headed 浏览器跨进程租约客户端；旧 supervisor 无命令时返回 False 保持旧行为）。
- `javsp_web/tasks.py`：`_google_images_with_chromium` 的 headed 路径持跨进程桌面租约（与 Go 手动浏览器单桌面互斥），异常/退出释放。
- `tests/test_desktop_lease.py`：协议/端到端（AF_UNIX Linux-only skip）/Python 客户端测试，本机 10 tests OK（3 skipped）。
- 不改：`scripts/go_browser_bridge.py`、Go 租约/scope 语义、生产 `docker-entrypoint.sh`。

### 3.3 修复后真实浏览器/引擎验证

- **CI 门（C，Linux 容器，真实 headed Chromium）**：go-preview job 新步骤
  - 用本分支构建 `abrun`（`go/internal/browser/abrun`，生产 `browser.Manager` + rod + `XDesktopLease`），`docker cp` 进 `javsp-go-preview:verify` 容器；
  - 容器内起本地 HTML 夹具（5×`.video/.id` 卡片，无外网）；
  - `docker exec -e DISPLAY=:99 -e JAVSP_XDESKTOP_CONTROL=/tmp/javsp-xdesktop.sock -e JAVSP_GOOGLE_BROWSER_VNC=1 /tmp/abrun -url http://127.0.0.1:18080/index.html -site f101w -binary /usr/bin/chromium -timeout 60`；
  - 断言 `state=="done" && passed==true && lease_kind=="xdesktop" && error_code==""`（run 50347868674 该步 ✓，即真实 Chromium 在 Xvfb:99 启动、经 supervisor `browser-acquire` 租约、页面解析通过；修前该路径会 `error_code=browser_start`）。
- 本机 `go test ./internal/browser/`（含 `lease_test.go`/`headonly_test.go` 租约协议）通过；`test_desktop_lease.py` 协议测试通过。
- NAS 8092 部署后复验：见 §4（待协调者部署 `go-preview-ab470a2` 后回贴 D1-D3 与自动验证记录）。

## 4. 追加验收：MissAV / JavLibrary「更新榜单」CF 自动链（与 C 同根）

### 4.1 旧构建同刻对照（NAS，同一 egress，同时发起）

| 栈 | 请求 | 结果 |
| --- | --- | --- |
| PY 8090 生产 | `GET /api/discovery/rankings?source=more_hot&period=weekly&refresh=true` | **成功** `fetched_at=2026-12-18T16:59:51Z, total_items=96, error=""`（8 页全过，`evidence/missav-refresh-old-py-8090.json`） |
| GO 8092 预览 | 同 URL 同刻 | **403 challenge** `error="MissAV 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）", error_code=challenge, stale=true, failed_at=16:59:43Z`，保留 12/15 旧缓存 96 条；触发自动验证但 `browser_start` 失败（§3.1）→ 恒 403 留旧缓存（`evidence/missav-refresh-old-go-8092.json`） |

- 与 C 的同根链成立：`browser_start` 失败 → 自动接管（engine=go 耐心浏览器）无法执行 → 403 留旧缓存。
- 但 GO 直连快路径在同一出口/同一刻仍 403，而 PY requests 8 页全 200 → **存在 GO 特有 parity 缺陷**，需区分 egress 与客户端指纹/stealth（B9：PY browser_stealth 缺 userAgentMetadata，而 GO rod 已设 userAgentMetadata）。
- 本机 egress（HKG/代理）验证：GO `FetchMoreHTML` 在该出口可 200 并解析 12 行（与 NAS 出口不同），说明非代码级死错，而是出口+客户端形状组合。

### 4.2 已落地的 GO 对 PY 实现对齐（按业主指示抄 PY + locale en→cn）

1. **locale en→cn**：PY `discovery.ranking_page_url` 与 GO `discovery.RankingPageURL` 的 `more_hot` 由 `/en/{slug}` 改 `/cn/{slug}`（未改其他源）。MissAV 站点默认中文域名路径（`/cn/weekly-hot`，站点会 302 到 `/dm170/cn/weekly-hot`）。
2. **dm 镜像前缀容忍**：`verified_url_matches` / `VerifiedURLMatches` 对 `more_hot` 容忍每会话前缀 `/dm<digits>/...`（仅同主机 + 同源/周期/页码；`/dm170/en/...`、`/en/...` 仍拒绝），保证浏览器验证后回传 `/dm170/cn/weekly-hot` 能通过校验写入。
3. **Go requests 形状传输（FetchMoreHTML 专用）**：
   - HTTP/1.1 only（关 h2：`ForceAttemptHTTP2=false` + 空 `TLSNextProto` + `NextProtos: ["http/1.1"]`；Python requests 不协商 h2。实现中曾因克隆 transport 仍向 CF 宣告 ALPN h2 而把 h2 帧误读为 HTTP/1.x → ConnectionError，`c1db96d` 固定 ALPN 并加单测断言）；
   - TLS `CurvePreferences` 固定为经典 4 曲线（去掉 Go 1.24+ 默认的 `X25519MLKEM768` 混合曲线，OpenSSL 3.0 的 requests 不发送）；
   - 请求头与 PY `fetch_more_html` 一致并显式 `Accept-Encoding: gzip, deflate`（requests 默认），自行 gzip/deflate 解码（`decodeContentEncoding`）；
   - 其余链保持 PY 同源：同站最多 4 跳 `fetch_more_html` 重定向跟随、`_read_html`/`_response_problem` 挑战判定、`_paged_ranking` 分页/预算/部分容忍。
   - 单测 `go/internal/discovery/client_more_test.go`（gzip/deflate 解码、headers、重定向+200 gzip 解密、MoreHTTP 传输形状与 ALPN 断言）。
4. **本机 GO 栈真实更新榜单验证（HKG 出口，c1db96d 代码）**：`GET /api/discovery/rankings?source=more_hot&period=weekly&refresh=true` → `source_url=https://missav.live/cn/weekly-hot, stale=false, error="", total_items=100`（9 页 12 条/页封顶 100），首条 `DLDSS-580, source_url=https://missav.live/cn/dldss-580`（`evidence/missav-refresh-local-go-fixed.json`）。旧代码同出口同 URL 仅能 12 条或 403。
5. **NAS 出口探针** `scripts/missav_probe.py`（打入新镜像）：三种变体 `requests-python-shape`（PY 精确头 + requests 默认 Accept-Encoding）、`requests-go-encoding`（Go 的 `Accept-Encoding: gzip`）、`httpclient-go-headers-h1`（HTTP/1.1 + Go 头），逐跳输出 `status/cf_ray/cf_mitigated/title`。
   - 判定门：requests-python-shape 200 而 requests-go-encoding 403 ⇒ 头部/编码触发；requests 两变体皆 200 仅 httpclient 403 ⇒ h1/TLS 层；全 403 ⇒ 出口/CF 策略。结果待协调者回贴（§4.4）。

### 4.3 CI 门（B/C/MissAV parity）

- Go 单测门（`go` job `go test ./...`）：`TestWideCoverSourceMirrorsPythonDiscovery`、`TestFC2RankingCardsDoNotFabricateSourceFanart`、`TestRankingURLContract`（more_hot cn）、`TestVerifiedURLMatches`（dm 前缀/拒绝 en）、`TestDecodeContentEncoding`、`TestFetchMoreHTMLRequestsShape`、`TestMoreHTTPTransportMatchesRequestsShape`。
- Python 容器测试（build job）：`tests/test_discovery_subscriptions.py` 新增 FC2 `source_fanart==''` 与 more_hot cn/dm 前缀 URL 断言（随现有容器 pytest 套件运行）。
- go-preview job：`abrun` 真机浏览器启动门（C）+ Go 栈预览二击 e2e（A）。

### 4.4 NAS 部署与复验结果（8092；c1db96d → c8551ad → 最终 0079325）

协调者将 `ghcr.io/cruz0407/javsp-web-fnos:go-preview-c1db96d` 部署到 8092（NAS ghcr EOF，经 Windows 中转逐层 sha256 校验；binds/env 按 A4 保留，`JAVSP_BROWSER_ENGINE=go`、`/vol1/1000/javsp/go-preview-data:/app/data`、`8090->8092`）。

**D1 租约协议（Bug C 实锤）**：`browser-acquire` → `b'ok\n'`，`browser-release` → `b'ok\n'`（旧构建同探针为 `b'error unknown command\n'`）。

**D2 NAS 出口 MissAV 探针 `scripts/missav_probe.py`**：三个变体 `requests-python-shape` / `requests-go-encoding` / `httpclient-go-headers-h1` 均 `301 → 200`，无 `cf_mitigated`（`/cn/weekly-hot → dm170 → 200`，184569 B gzip，title `Watch Most viewed by week…`）——当时 CF 对该出口/IP 均放行，不能单靠探针归因。

**D3**：`/app/javsp_web/web/assets/next/app.js` 存在（frontend-ok）；`docker logs --tail 120` 仅 `go_browser_bridge listening desktop=:99`，无 error/panic。

**A（8092 真浏览器 e2e）**：`P17_BASE_URL=…:8092 P17_TASK=5fa9eaf665c4 node tests/next_film_preview_reentry_browser.cjs` → **退出 0**：首击/二击/历史回退/连点/按钮与双击缩放均出图，加载文案清除（`evidence/reentry-8092-c1db96d.json`）。

**B（8092 发现页 FC2 日榜真浏览器）**：20 卡全部真封面（356×356 / 356×627 等），`non200=[]`、`console=[]`、无 `.artwork-missing`（`evidence/bugB-go-8092-fixed.json` / `.jpg`）。

**MissAV more_hot weekly「更新榜单」（真实自动链）**：
1. `GET /api/discovery/rankings?source=more_hot&period=weekly&refresh=true`：直连快路径仍返回 `403 challenge`（`error_code=challenge`，保留 96 条旧完整榜单 stale=true），同时附带 `verification.auto=true, id=QauiYSLdeL4azNa2`（自动启动了 Go 引擎浏览器；不再 browser_start）。
2. 轮询验证记录：`state=verifying, phase=opening→waiting, viewable=true`（真实桌面已起；`needs_interaction` 短暂 true），约 17:48:37 自动过 CF 完成。
3. 终态：`state=done, import_scope=first_page, error_code=partial, error="仅恢复首页，第 6 页续取未完成", session_id=PYFAUKTCMuE-q0r9kfcqHs9_`（`evidence/nas-missav-verification-done.json`）。
4. 写入的首页快照（`evidence/nas-missav-snapshot-imported.json`）：`source_url=https://missav.live/dm170/cn/weekly-hot, fetched_at/imported_at=2026-12-18T17:48:37Z, import_origin=verification, import_scope=first_page, imported_count=12, is_complete=false, error=""`，条目 `DLDSS-580, HJMO-746, START-690…`（`source_url=https://missav.live/cn/…`）。**dm170 前缀 URL 通过 `VerifiedURLMatches` 校验（本次新增的 dm 前缀容忍生效）**。
5. 结论：MissAV 已从「恒 403 留 12/15 旧缓存」变为「自动浏览器过 CF → 新首页快照入库」（UI 默认展示首页快照，旧完整榜单仍可切换）；直连快路径仍 403（Python requests 探针同刻 200）→ 差异在 Go TCP/TLS 指纹层（crypto/tls vs OpenSSL；已关 h2、去 ML-KEM、对齐 headers 仍 403），但产品链路由浏览器自动接管，stealth 正常（浏览器过 CF 成功），不是 B9 stealth 缺陷或出口不可过。

**JavLibrary javlibrary_top monthly「更新榜单」**：
1. `refresh=true` 直连 `403 challenge`（否附 CookieCloud 缺失提示），自动验证 `kPvef7LTEjpiSfvu` 启动。
2. **第一次尝试**（c1db96d）：浏览器真启动（`viewable=true, phase=opening, session=LmSv8qtJL7-aDhcEWmhiTrEu`），约 10s 后终态 `failed / terminal_reason=not_indexed / error="JavLibrary · 高评价 未返回可识别的榜单"`（`evidence/nas-javlibrary-verification-not_indexed.json`）——已不再 browser_start/403；当时无 HTML 证据。
3. **加诊断+重试**（c8551ad）：
   - 本地 Playwright 对 f101w 的 CF 拦截页取证：`403, cf-mitigated: challenge, title="请稍候…"`, body「正在进行安全验证 / 本网站使用安全服务防护恶意自动程序… / Ray ID」且含 `_cf_chl_opt`。
   - 新增有界诊断 `[人工验证页面解析失败]`（url/title/bytes/challenge_marker/videos/ids/文本样本，`c8551ad`）。
   - 重新触发 `javlibrary_top monthly`（验证 `G9IOq-t_wwqxXLTC`，session `bWzyvB9_Zd4_AF_uWGpktlJi`）：**自动过 CF 成功**，`state=done, import_scope=full, error_code=""`，耗时 ~27s（17:59:06→17:59:27），写入完整榜单 40 条：`source_url=…/cn/vl_bestrated.php?&mode=1&page=1, fetched_at/imported_at=2026-12-18T17:59:27Z, import_origin=verification, import_scope=full, imported_count=40, total_items=40, is_complete=true, stale=false, error=""`（条目 `MIAB-679, SNOS-473, SNOS-477…`，`source_fanart` 正确派生 dmm `pl.jpg`）；coordinator 另一次触发 `P4mZuokcuvLZvg23`（session `_SrCovdLrb9kRwD9VU9uudJS`）同样 `done/full`（`evidence/nas-javlibrary-verification-*.json`）。两次成功均无 `[人工验证页面解析失败]` 日志（符合预期）。
4. **首次 not_indexed 的加固**：判断为 f101w 本地化 Cloudflare 拦截/安全验证页（中文文案、无英文 `Just a moment` 标题；Turnstile “Verify you are human”）在首轮未被 `IsChallengePage`/`PageProblem` 识别，浏览器立即返0行页。已向 PY `CHALLENGE_MARKERS` 与 GO `challengeMarkersRE` 补入本地化 CF 文案与 Turnstile 控件文案（与 sidecar/health.go 已有口径一致），并补 Go/PY 单测；此类页面现在会被归为 challenge（继续等待/转人工）而不是 not_indexed。

**发现页 UI 复验（8092 真实浏览器，`evidence/nas-8092-discovery-ui-check.json` / `nas-8092-discovery-*.jpg`）**：
- MissAV 周榜：`#/discover?source=more_hot&period=weekly` 12 卡（DLDSS-580/HJMO-746/START-690），无「本次更新失败」横幅、无「旧缓存」徽标；标题「MissAV · 热门 · 周榜 · 首页快照 12 部」；快照切换：「首页快照 · 12 条」/「上次完整榜单 · 96 条 · 2026/12/15 20:34:40」；标籾「人工验证恢复 · 首页快照（12 条）· 2026/12/19 01:48:37」。
- JavLibrary 高评价月榜：40 卡（MIAB-679/SNOS-473/SNOS-477），无失败横幅/无旧缓存；「人工验证恢复（40 条）· 2026/12/19 02:00:49」。

### 4.5 归因结论（追加验收）

- **C 同根链确认**：旧 8092 `browser_start` 根因（supervisor 缺 `browser-acquire`）→ GO 浏览器无法启动 → 自动验证不能执行 → MissAV/JavLibrary 恒 403 留旧缓存。租约修复后两个源都经 Go 引擎真实浏览器自动过 CF 并写入新榜单（MissAV 首页快照 12 条；JavLibrary 完整 40 条）。
- **MissAV 直连快路径仍 403**（同刻 PY requests 探针和本机 GO 新传输均测 200）：NAS 出口下 Go 客户端（crypto/tls）与 Python OpenSSL 仍有指纹差异（已较正 h1/去 ML-KEM/headers/gzip），但已由自动浏览器接管。不是出口不可过（PY 同刻成功，D2 三变体均 200），也不是 B9 stealth 缺陷（Go rod 带 userAgentMetadata 的浏览器真实过了 CF）；B9（PY browser_stealth 缺 userAgentMetadata）仅作档记录。
- **JavLibrary**：修好启动后不再 403 持续失败；首次 not_indexed 归因为本地化 CF 拦截页未识别（已补标记），重试自动过 CF 写入 40 条完整榜单。

### 4.6 生产 8090 复验（sha-a4a182ad，2026-12-19 02:25–02:26 本地）

生产已升级为 `sha-a4a182ad`（含本次摘入 main 的前端预览修复、PY 桌面租约、MissAV/tasks 修复；app.js 含 `eager`/`.complete`，count 91，preview 200/459120 B）。用本任务 e2e 脚本对 `http://192.168.5.250:8090`（admin）复验：

- **影片预览二击/连点/缩放**（`tests/next_film_preview_reentry_browser.cjs`，task `5fa9eaf665c4`）：退出 0。desktop：首击 natural `[1280,1932]` rect `[339,512]`；二击（SPA 缓存图）无 loading、visibility visible、style `339.213px/512px`、rect `[339,512]`；历史回退/连点均同；放大 125% `[424,640]`、双击 200% `[678,1024]`、双击回适应 `[339,512]`。mobile：`[271,409]` → 放大 `[339,511]` → 200% `[542,817]` → 适应 `[271,409]`。证据 `evidence/reentry-8090-prod-a4a182ad.json`。
- **发现页 FC2 内容市场日榜封面抽查**（真浏览器）：20 卡均真实外部封面（natural 356×356 / 356×627 / 356×201 等），20/20 个外链响应 **200**，无 `.artwork-missing`、`non200=[]`、`console=[]`；rankings API 20 条 `source_fanart` 全为空串（`source_fanart_nonempty=0`，`cover==source_cover`）。证据 `evidence/prod-8090-fc2-browser.json`、`prod-8090-fc2.jpg`、`prod-8090-fc2-ranking-api.json`。
- **观察（非 Bug B 回归）**：复验期间对 8090 读取 FC2 日榜时恰逢 TTL 过期触发刷新，PY 直连 `adult.contents.fc2.com` 报 `SSLError`（缓存保留旧 20 条、`stale=true`），属该容器当时对外网络/TLS 的瞬时失败（FC2 抓取代码本次未改）；展示与封面加载不受影响，且 8092 GO 侧 FC2 刷新与 20 卡封面均正常。

## 5. 验证汇总

| 命令 | 结果 |
| --- | --- |
| `go vet ./...` | 无输出 |
| `go test -count=1 ./...`（Go 1.26.12 windows/amd64） | 24 包全 ok |
| `frontend: npm run typecheck` | 通过 |
| `frontend: npm test` | 184 pass / 0 fail |
| `frontend: npm run build` | 通过 |
| `python -m unittest tests.test_desktop_lease -v` | 10 tests OK（3 skipped=Windows 无 AF_UNIX） |
| `python -m pytest tests/test_discovery_subscriptions.py tests/test_discovery_priority.py tests/test_discovery_verification.py -q` | 56 passed + 21 subtests（改动后含新增用例） |
| `node tests/next_film_preview_reentry_browser.cjs`（本机 PY 18192 / GO 18193） | 两栈退出 0；desktop+mobile 首击/二击/历史/连点/缩放均出图 |
| `node tests/next_film_preview_browser.cjs`（mock 预览全交互回归） | 通过（exit 0） |
| 真实浏览器对旧 NAS 8092/8090 | Bug A 复现（二击 stuck）；Bug B 复现（GO 404 占位图 / PY 200 真图） |
| GitHub Actions run 50345840701 (f5877aa9) | ✓ 全绿（go、go-preview、build） |
| GitHub Actions run 50347868674 (ab470a26) | ✓ 全绿（go、go-preview、build；含双边二击 e2e 与 Go 真机浏览器启动门） |
| GitHub Actions run 50350267180 (c1db96d) | ✓ 全绿（15m21s） |
| GitHub Actions run 50354121218 (c8551ad) | ✓ 全绿（go、go-preview、build） |
| GitHub Actions run 50356662704 (0079325，最终代码 tip) | ✓ 全绿（go 57s、go-preview 3m23s、build 14m59s；含双边二击 e2e 与 Go 真机浏览器启动门） |
| 最终部署 | `go-preview-0079325` 已由协调者中转部署到 8092（binds/env 不变，烟测就绪）；生产 8090 由协调者独立流程（main 已摘入 P17 前端+租约+MissAV/任务修复 `a4a182ad`） |
| NAS 8092 真浏览器 e2e（二击/连点/缩放） | 退出 0（`reentry-8092-c1db96d.json`） |
| NAS 8092 发现页 FC2 日榜（真浏览器） | 20 卡真封面，0×404，0 console error |
| NAS 8092 MissAV weekly「更新榜单」 | 自动浏览器过 CF，done，首页快照 12 条（stale=false）；UI 无失败横幅/旧缓存 |
| NAS 8092 JavLibrary monthly「更新榜单」 | 自动浏览器过 CF，done/full，完整榜单 40 条（stale=false）；UI 无失败横幅/旧缓存 |
| 生产 8090 (sha-a4a182ad) 真浏览器二击/连点/缩放 e2e | 退出 0（desktop+mobile，`reentry-8090-prod-a4a182ad.json`） |
| 生产 8090 FC2 日榜封面抽查（真浏览器） | 20 卡真封面，20/20 响应 200，0 console error，`source_fanart` 全空 |

## 6. 已知边界 / 未做 / 留档

- **未触碰生产容器/生产代码**（8090 `javsp-web-fnos`）：PY 生产也复现 Bug A 是共用前端缺陷；其修复需在新镜像构建后由业主决定何时升级生产。PY 远程桌面失败结论（无 Xvfb、无 X99 → supervisor 已死且 PY entrypoint 无 respawn）只记录供业主决策恢复选项。
- **PY browser_stealth 缺 userAgentMetadata（B9）**：留档；GO rod 驱动已有 UA/userAgentMetadata 覆盖（`rod.go`），MissAV 403 的 egress vs stealth 归因见 §4.5。
- **MissAV locale en→cn**：按业主建议同时改 PY 与 GO URL；PY 侧仅源码修复，不部署生产。
- **JavLibrary**：首次 not_indexed 归因为本地化 CF 拦截页未被识别（已补标记+单测）；重试自动过 CF 成功。
- **MissAV 首页快照仅 12 条**：分页续取受 `RankingVerificationContinueSeconds=25s` 预算限制（验证记录 `error="仅恢复首页，第 6 页续取未完成", error_code=partial`），与 PY 冻结常量一致，未改预算；旧完整榜单 96 条仍可切换查看。
- **Go 直连 HTTP 仍被 CF 拒 403**（MissAV）：已尽量对齐 requests 形状（h1/经典曲线/headers/gzip），NAS 出口下仍与 OpenSSL 指纹有别；产品链路由自动浏览器接管完成更新。后续若追求直连快路径 parity，需要 TLS 指纹模拟（uTLS 等）或经 Python sidecar 转请求，本次未引入新依赖。
- 巨型历史文件（`javsp_web/browser_manager.py` / `tasks.py` / `tests/test_discovery_subscriptions.py`）的 lint/类型告警为既有存量（本次仅移植上游 `6d52ce47` 原样代码与新增租约/parity 测试）。