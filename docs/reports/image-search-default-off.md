# 以图搜片默认关闭、用户按需启用（半 Go 服务）

基线：`main` = `3911c8dc`（独立工作区）。本次仅本地实现、测试与提交，未推送、未合并、未部署、未接触 NAS/真实库或现有数据。
本地提交 SHA 以 coordinator 的 `worker_done` 报告为准（本文件随该提交一起落盘）。

## 1. 结论与行为契约

1. **默认关闭**：系统设置新增「启用以图搜片」，持久化到 `data/image-search-settings.json`。
   - 新装、升级且没有该文件（或文件损坏、`enabled` 缺失/非布尔）一律视为关闭。
   - 用户显式选择 `true`/`false` 均原子写入并跨重启保持；显式 `false` 也会写入文件。
2. **关闭时零唤醒**：
   - `wire.New` 不再在启动时创建 `ImageIndex`；仅读取设置文件，关闭时不建立索引实例、不打开/创建 `image-search.sqlite3`、不启动扫描 goroutine、不读目录/指纹。
   - `GET /api/image-search/status|query|images`、`POST /api/image-search/{rebuild,pause}` 关闭时返回 `404 {"detail":"以图搜片未启用，请在系统设置中启用"}`，不会隐式唤醒；任何关闭态接口调用均不产生索引库。
   - 前端导航（桌面侧栏、手机抽屉、底部导航共用同一份链接数组）在设置非显式为开启时隐藏「图搜」入口；`#/image-search` 深链在关闭时只展示“以图搜片未启用”，不请求 `/api/image-search/status`。
3. **按需单实例与复用**：
   - `imagesearch.Manager` 串行化启用/关闭/清理切换；只持有一个 `ImageIndex` 实例。首次启用才创建；已有有效索引重新启用/重启时走原增量扫描并复用未变化的行（测试用 `images` 表 `rowid` 未变证明未重抽特征）。
   - 关闭 = 写持久化 `false` → 在数据面写锁下撤销启用标记 → 取消并向后台扫描发停止信号 → 等待扫描 goroutine 完全退出；已有索引库默认保留。
   - `Start()`/`Stop()` 可重启、幂等；并发/重复开关不会产生第二个实例或重复扫描；`ScanLatency` 模拟阻塞在 Stop 时立即取消。
   - 扫描错误（如索引路径不可用）会记录 `detail`/`state=error` 但保留显式启用选择；关闭、修复路径、再启用即可恢复。
4. **手动清理（独立入口，仅关闭态可用）**：
   - `DELETE /api/image-search/index`（管理员）要求 JSON `{"confirm": true}` 严格确认；未确认或非 `true` 返回 422 且不删任何文件；启用状态返回 409“请先关闭以图搜片再清理图搜索引”。
   - 清理在 `opMu` 写锁下执行：等待所有在途 status/query/thumbnail 读写退出，并确保扫描已停止后再删除。
   - 删除范围严格限定为 `data/` 下的 `image-search.sqlite3`、`-wal`、`-shm`、`-journal` 四个固定文件名；不删除 `image-search-settings.json`、`tasks.db`、`media_index.db`、影片、NFO、媒体文件、缩略图或其他缓存。删除后丢弃内存实例，下次启用重建。
   - 前端在关闭状态显示「清理图搜索引」入口，点击后在弹窗中必须勾选“我已了解后果，确认清理图搜索引”才能点击确认按钮（服务端同样强制 `confirm:true`）。
5. **兼容**：前端在 `/api/image-search/settings` 缺失（404，旧 Python/预览后端）时沿用旧行为，保留图搜入口与页面；当前 Go 服务始终返回 200 的设置对象（默认 `false`）。Python `javsp_web/*` 未改动，原 Python 以图搜测试 13 条照常通过。

## 2. 改动文件

- Go
  - `go/internal/imagesearch/settings.go`（新）：设置文件读写（原子 temp+rename，缺失/非法默认关闭）。
  - `go/internal/imagesearch/manager.go`（新）：`Manager` 生命周期、数据面闸门、设置/清理/兼容路由。
  - `go/internal/imagesearch/index.go`：可重启的 Start/Stop（等待扫描真实退出）、生命周期计数、可取消的扫描延迟等待。
  - `go/internal/httpsrv/read_handlers.go`：可选 `Enabled()` 闸门，关闭时 status/query/images 返回 404。
  - `go/internal/httpsrv/routes_table.go`：登记 `GET/PUT /api/image-search/settings`、`DELETE /api/image-search/index`（234 条）。
  - `go/internal/wire/app.go`：改为持有 `*imagesearch.Manager`，启动应用持久化开关，关闭时只停扫描不改设置。
- 前端
  - `frontend/src/image-search.ts`（新）：设置类型、显式开启判定、导航过滤（桌面/手机共用）、深链页面模式、清理二次确认纯函数。
  - `frontend/src/pages/ImageSearch.tsx`：先读设置；关闭时展示未启用状态且不挂载状态轮询/查询；启用时保持原行为。
  - `frontend/src/pages/Settings.tsx` 与 `frontend/src/features/settings/ImageSearch.tsx`（新）：系统设置「以图搜片」页签、开关、手动清理入口与二次确认弹窗。
  - `frontend/src/main.tsx`：导航按设置隐藏/显示「图搜」。
- 测试
  - `go/internal/imagesearch/manager_test.go`（新）：默认关跨周期无扫描/无索引/无目录读、启用建库与命中、重启复用、扫描中关闭、并发/反复开关幂等、扫描错误恢复、清理范围与等待在途读。
  - `go/internal/wire/image_search_toggle_test.go`（新）：默认关全接口 404 且不建库、权限（匿名 401/operator 403/admin）、设置校验、启用建库命中、旧库升级未显式配置默认关且不改库、启用复用命中、显式关闭重启保持、清理二次确认与范围、清理后重建。
  - 既有 Go 图搜测试改为“先显式写入启用设置再复跑原行为”，未削弱断言：`go/internal/wire/app_test.go` 的 `newTestApp` 与 `startup_overview_test.go` 显式启用，并新增 `newTestAppDefault`。
  - `frontend/tests/image-search-settings.test.ts`（新）：5 条纯逻辑测试。
  - `frontend/tests/image-search-toggle.browser.cjs`（新）：真实 Go 服务 + Playwright 桌面/手机/重启端到端验证。

## 3. 测试命令与脱敏结果

环境：Windows 11 x64，Go `go1.22.12 windows/amd64`（`/c/Users/CRUZ/go-sdk/go/bin/go`，不在 PATH），Node v24.16.0，Playwright Chromium；所有数据均在系统临时目录夹具中，未读取/修改真实 NAS 或现有库。

| 命令 | 结果 |
| --- | --- |
| `cd go && go test ./... -count=1` | **全部通过**（23 个包；`imagesearch` 16.5s、`httpsrv` 12.0s、`wire` 30.6s 等）。注：`httpsrv.TestDirOfAndDirSignatureBasics` 是既有的 Windows mtime 粒度偶发（本改动无关；单独复跑 2/3 通过，全量运行通过） |
| `cd go && go vet ./...` | 干净（exit 0） |
| `cd frontend && npm run typecheck` | 干净（exit 0） |
| `cd frontend && npm test` | **213 pass / 0 fail**（含新增 5 条） |
| `cd frontend && npm run build` | 成功（仅验证构建，产物不入库） |
| `python -m pytest tests/test_image_search.py -q` | **13 passed**（Python 实现未改，回归通过） |
| `JAVSP_GO_BIN=<本地 javsp-go.exe> node frontend/tests/image-search-toggle.browser.cjs --port 18491` | **全部通过**，摘要见下 |
| `PYTHON=<本地 python> node frontend/tests/nasv2-e-behavior.browser.cjs --scenario visibility --port 18494 --login` | 通过：`idlePollsInFiveSeconds=6, hiddenRequests=0, focusRequests=1`（Python 预览后端 404 legacy 回退保持旧行为） |
| `PYTHON=<本地 python> node frontend/tests/nasv2-e-behavior.browser.cjs --scenario permissions --port 18495 --login` | 通过：operator 导航仍为 影片库/发现/图搜/整理与刮削/飞牛同步/下载管理，设置页权限不足不变 |

浏览器端到端脱敏摘要（临时数据目录路径已省略，脚本结束删除夹具）：

```json
{
  "desktop": {
    "defaultHidden": true,
    "deepLinkNoWake": true,
    "settingsToggle": true,
    "enabledIndexBuilt": true,
    "disabledKeepsIndex": true,
    "doubleConfirmCleanup": true
  },
  "mobile": {
    "drawerHidden": true,
    "settingsFit": true,
    "deepLinkDisabled": true
  },
  "restart": {
    "offSurvivesRestart": true,
    "onSurvivesRestart": true
  }
}
```

新增 Go 测试覆盖的关键场景（`go test ./internal/imagesearch ./internal/wire -run 'Manager|ImageSearch' -count=1`）：
- 默认关：多个 `Interval`（15ms 夹具）周期后仍无 `image-search.sqlite3`、catalog 调用 0 次、index 实例为 nil、所有数据接口 404。
- 启用：`images=3/films=1`、精确图片查询命中；重启后显式启用保持、`rowid` 不变（复用未重抽特征）；关闭保留索引、重启显式关闭保持。
- 扫描中关闭：300ms 模拟 I/O 在 Stop 时立即取消，扫描 goroutine 退出且扫描计数不再变化；重新启用后完成并命中。
- 并发 8 路启用/关闭：`runs=1/scans=1`（无重复实例/扫描），4 轮开关 `runs=5` 精确递增。
- 错误恢复：索引路径为目录时 `state=error` 且保留启用选择；关闭→移除障碍→启用恢复为 ready 并命中。
- 清理：启用时 409；未确认（缺失/`{}`/`false`/字符串 `"true"`）422 且文件不动；持有 `opMu.RLock` 模拟在途读时清理阻塞，释放后才删除；仅移除 3 个图搜文件（含手工放置的 `-wal/-shm`），`tasks.db`、`media_index.db`、`config.yml`、`ffmpeg-settings.json`、`thumbnails/keep.jpg`、海报/视频及设置文件内容不变。
- 旧库升级：存在旧 `image-search.sqlite3` 但无设置文件时，新进程默认关闭、现有库 SHA-256 字节不变；显式启用后复用并可命中；显式关闭后重启仍关闭且库保留。

## 4. 联合验收注意点

1. **半 Go 生产路径**：`docker-entrypoint-go.sh` 启动 Go 服务，读取 `data/image-search-settings.json`。Python `javsp_web/server.py` 未加开关；若后续要让纯 Python 模式也默认关闭，需要另开任务在 Python lifespan/设置同步，并同步冻结路由表到 Python。
2. **路由表**：`httpsrv.Routes()` 由 231 增至 234（新增 settings GET/PUT、index DELETE），`web_test.go` 与 `wire/app_test.go` 的数量断言已同步；若并行组也改路由表需按新基线合并。
3. **依赖旧“启动即图搜”行为的脚本/基准**（`detail_gate.py`、`bench_*`、`next_preview.py` Python 预览等）：Go 相关脚本在新建临时数据目录上需要先写 `{"enabled":true}` 或调用 `PUT /api/image-search/settings`；Python 预览不受影响（前端 404 legacy 回退）。
4. **索引文件清理范围**：只认四个固定文件名，未做通配删除；如未来新增图搜专属缓存文件（例如磁盘缩略图），必须同时加入 `indexCleanupFiles` 并在临时夹具补充清理测试。
5. **并发/重启**：设置写为 temp+rename 原子替换；切换在 `Manager.mu` 下串行。「关闭」会等待当前影片/图片的检查点返回，不会在返回后继续写索引；清理在数据面读写锁保护下删除，部署层仍需保证同一数据目录只有一个 Go 实例（既有 flock 约束）。
6. **未做/未验证**：未接触 NAS/FUSE 真实挂载（扫描延迟仅本地夹具模拟）；未推送/合并/部署；未验证 Docker 镜像内前端构建产物（仅本地 `npm run build` 成功）。