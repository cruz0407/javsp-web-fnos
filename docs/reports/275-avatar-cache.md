# 275 · 女优头像本地缓存与预取

## 基线与范围

独立工作树 HEAD 与从本地 `origin/main` 引用 fetch 到的版本均为 `1e2a1acd`。因禁止访问 GitHub，未在线核实远端。仓库目录 34,087 条，其中 34,080 条带 raw.githubusercontent.com URL；内置 WebP 247 个。旧接口返回 302，浏览器需自行访问外部源。`LibraryCategories` 和 `CollectionHeader` 使用原 `/api/avatars/{id}` 和 Artwork，保留现有懒加载、占位及无 ID 分支，无前端改动。

## 行为与边界

- 只接受目录中的 1–128 位 ASCII 字母、数字、下划线、连字符 ID。优先只读 `assets/avatars/<id>.webp`，再读 `DataDir/avatar-cache/<id>.img`，只打开非空普通文件。用 `ServeContent` 按内容识别类型，带 ETag、Last-Modified、一天公开缓存、HEAD/Range/304。未知、下载失败或等待超时返回 404，不再跳转外网。
- 首次生成库内 actress 分组快照后按排序入队，在补入零作品目录项之前选取 ID。缓存快照复用时不重新排队；重启后首次分组重新检查磁盘。直接请求缺图也可填充，并将对应排队任务提到队首。每进程最多 4 个共享 worker，空队列退出，每 ID 最多一个任务，队列上限为有效目录 ID 数，不默认预取全目录。分组线程不做图片 I/O。应用关闭取消上下文；浏览器断开不取消共享任务。
- HTTPS 精确限定 raw.githubusercontent.com，禁止自定义端口、用户信息、跳转；使用 fnOS 设置的代理，未设时走 Go 环境代理。单次 4 秒，前台最多等 5 秒，排队超时仍可后台填充。只接收 200、最多 8 MiB、声明 MIME 与内容匹配的 JPEG/PNG/WebP，完整解码前限制单边 4096、总像素 4,194,304。失败按 ID 在进程内退避 10 分钟，期满后由后续请求或新快照重试。`JAVSP_AVATAR_DOWNLOADS=0` 禁止下载，仍可读本地。
- 目录按 0700 创建，临时文件按 0600 在同目录写入，关闭后原子 rename，正常路径清理临时文件。多进程没有跨进程锁，可能重复下载但不发布半文件。强杀遗留 `.avatar-*` 可停机清理。请持久化、限制写权限并监控数据目录；无自动淘汰或同 ID 换图刷新，需要时删除对应缓存并等待浏览器缓存到期。冷库正常每个缺失 ID 一次源请求，热库和重启命中零源请求；旧 302 可能仍被浏览器缓存一天。

## 验证

- Windows Go 1.22.12、`GOPROXY=off go test ./internal/httpsrv ./internal/wire -count=1` 两包通过。中性合成 PNG 与进程内模拟 HTTP Transport，覆盖并发首次下载、重启、内置优先、响应头/HEAD/Range/304、未知与穿越、非法源及跳转、超时/状态/类型/无效内容/大小/退避、分组范围、并发上限、已有文件跳过。
- 借用本地已有前端依赖，`npm run typecheck`、`npm test`（277 通过、0 跳过）、`npm run build -- --outDir .avatar-build` 通过；已清理临时链接与构建目录。
- 未验证真实外网、代理连通、生产 NAS、真实库、浏览器实机、跨进程压力或 race；未推送、未部署。未提交缓存图片。
