# 270 · 爬虫、简介与图片链路只读审计

基线 `b7ea49b4`。结论：2 项高、6 项中、1 项低。优先修复保存目标选择和已有文件保护，再处理取消与配置一致性。仅审本仓库，不含部署判断。

## 方法与证据边界

单人分三遍：Hunter 从选源、抓取和落盘找候选；Skeptic 检查调用者是否已防护、对照测试与显式约定；Referee 只收录能给出输入和确定分支的功能缺陷。以下为静态裁决，**不是运行产品后的确认**。标有“模型”的三个例子另用 `python -I -B` 独立内存运算核对，未导入项目；其他为待集成验证的最小测试向量。未具备同时强制断网、只读挂载、空环境和资源上限的沙箱，未执行仓库 Python、Go、前端套件或外网请求。无真实素材、库、账号或生产环境访问。

## 高优先级

### H1 · 高 · 扫描选中 B，写回却选 A（静态 + 模型）

- `javsp_web/incremental.py:156-164` 按视频同名优先选 NFO；`javsp_web/tasks.py:2319-2342` 将结果存入 `nfo_file`。但 `tasks.py:1518-1527,1235-1245` 忽略该字段，无 `generated_files` 就取目录排序第一项。Go 手动保存同样调用 `go/internal/artwork/metadata.go:139,177,411` → `paths.go:938-960`。
- 复现：同目录 `a.nfo` 有简介，`b.nfo` 与目标视频同名且缺简介。设 copy 任务的 `nfo_file=b.nfo`、无生成清单、抓取返回中性文本。独立模型按同名匹配得 `b.nfo`，按写入排序得 `a.nfo`。`tasks.py:2770-2794` 还从写入目标反读标题，却按 B 的库 ID 更新简介。A 的已有文案被替换，B 仍缺文案，进度可能显示 A 的标题。`_nfo_presence` 的同名匹配只解决读取，不保护写入。
- 预期与建议：写前核对任务绑定 NFO、视频与影片标识，歧义时拒绝写；读写共用解析函数。扩展 `tests/test_smart_copy.py:153` 为双文件用例，断言 A 字节不变、B 与任务标题一致；Go 手动保存也测相同输入。

### H2 · 高 · 解析失败被当成不存在，旧 NFO 被替换（静态）

- `javsp_web/nfo_copy.py:25-49` 捕获读错误、解析错误和非 movie 根节点，创建空树并替换原文件；`javsp_web/tasks.py:1518-1528` 未按 helper 注释先保护已有文件。Go `go/internal/artwork/nfo.go:23-37,273-284` 同样将读取/解析失败变为空树继续写，调用点见 `metadata.go:139-142`。
- 复现：手动保存时目标已有标题、演员等字段但 XML 尾部截断，目录可写；或扫描通过后、自动写回前文件变为不可解析。实际可只剩标识与简介且写入返回成功。临时文件替换保证写入步骤，不保证保留旧字段。正常扫描能跳过部分坏文件，但手动保存不依赖此检查。
- 预期与建议：仅明确不存在且允许新建时建树；其他读错、根类型不符或解析失败均保留原字节并返回 `nfo_error`。分别测试缺失、截断、非影片根、有效文件四种情形。

## 中优先级

### M1 · 中 · 翻译期间取消仍会落盘并改回成功（静态）

`javsp_web/tasks.py:4183-4202` 可将运行任务置为 cancelled；`tasks.py:2753-2771,2791-2805` 最后一次正常路径检查在翻译前。用阻塞翻译 mock，进入后取消，再放行并返回成功：仍调用 NFO、库更新、通知并设置 succeeded。异常路径检查取消不能保护正常返回。建议以同一队列锁定义不可取消的提交点，提交前再次校验取消/删除和人工编辑状态，测试取消后写入与通知均为零。

### M2 · 中 · 手动抓取丢失预设网络参数（静态 + 模型）

`javsp_web/movie_copy_api.py:59` 只传编号和预设 ID。`javsp_web/movie_copy.py:210-212` 的 `_network` 已返回网络子字典，`:867-870` 再取一次 `network` 得空字典。独立模型：单层网络配置超时 9 秒 → 默认 15 秒；代理配置也不再传给 `:267-271,413-416,765-772`。显式传 network 的自动任务不触发此项。建议一次读取完整预设，仅解包一次，mock 请求参数断言手动与自动一致，不做真实请求。

### M3 · 中 · 排队后改预设，注册来源混用新旧网络设置（静态）

`javsp_web/tasks.py:2337-2340,2747-2749` 快照来源、翻译引擎和网络，但未传 `config`；`javsp_web/movie_copy.py:814-819,870,758-772,219-244` 对注册爬虫按 ID 重读当前配置作为 `Cfg()`，再用旧网络设置请求超时等。`vendor/JavSP/javsp/web/missavfix.py:120-139` 从 `Cfg().network.proxy_free` 选择首入口。排队后将入口 A 改为 B，原任务可使用 B 和 A 的超时；内置 dmm、jav321 不走此分支。建议将执行所需的预设快照传入作用域，测试入队后改预设或删除预设仍沿用入队版本。

### M4 · 中 · 自动补抓被标为手工编辑（静态）

`javsp_web/tasks.py:2790-2795` 自动回写复用 `javsp_web/task_store.py:478-511`，后者同时写 `metadata_override.plot`。`javsp_web/movie_copy_api.py:43-48`、`go/internal/artwork/copy.go:229-234` 用该值判断 manual。选择原先没有 override 的持久库记录，完成自动补抓并重新打开该记录预览，已有简介会被标成人工。此结论限于库记录标志，不等同于已写入独立人工保护表。建议区分自动刷新与人工覆盖，自动路径只更新普通元数据且保留已有人工值；测试两类写入后 manual 分别为假、真。

### M5 · 中 · Jav321 搜索空结果吞掉候选详情超时（静态）

`javsp_web/movie_copy.py:648-655,680-710`：模拟搜索页明确无结果、生成的详情候选一项超时、其余 404。虽保存 `candidate_error`，但 `search_outcome == not_found` 提前返回 not_found。`javsp_web/copy_crawlers.py:94-100` 将其计为空而非请求失败。列表未命中分支反而会传播该错误。建议保留搜索为空与候选请求失败两层证据，至少在候选未查完时标记请求未完成。给 `tests/test_movie_copy.py:349` 加明确空结果页组合，另保留全 404 对照。

### M6 · 中 · MissAV 单镜像 404 掩盖其余镜像故障（静态）

`vendor/JavSP/javsp/web/missavfix.py:456-465,503-528`：一个镜像 404，另一个超时或返回挑战，无成功结果时首先抛 MovieNotFoundError；`javsp_web/movie_copy.py:113-130` 映射为 not_found，用户看不到超时或 CookieCloud 更新提示。两个镜像均 404 仍应为空；`tests/test_missav_crawler.py:149-161` 覆盖同类结果，不足以约束混合结果。建议仅全为明确不存在时判空，混合结果保留逐镜像原因与可操作状态；两种返回顺序均测。

## 低优先级

### L1 · 低 · Go 任务摘要未统一 MissAV 别名（静态 + 模型）

`go/internal/tasks/incremental.go:1620-1649,1668-1679,1934` 仅 trim 去重，`prepare.go:225` 保存该列表；`go/internal/crawlerconfig/copy.go:102-104` 和 `javsp_web/copy_crawlers.py:68-86` 先映射别名。独立模型输入 `[missav, missavfix]`，任务摘要两项，配置/实际 Python 解析一项。仅断言摘要与快照不一致，不推断重复请求。建议统一解析器，扩展 `go/internal/tasks/missav_label_test.go:6` 覆盖别名和混排。

## 覆盖、反证与未验证项

- 抽查 `go/internal/crawlerconfig/sources.go:24-51` 退役映射、可选源与 JavLib 站点键，`javsp_web/movie_copy.py:738-812` 注册加载、禁用与返回编号复核，`source_health.py` 与 `vendor/JavSP/javsp/web/health.py:168-202` 健康分类。JavBus/JavDB/AirAV/JavLib/FC2 仅定位入口，未逐站验证页面变化、熔断恢复和并发隔离。内置 jav321 与注册 jav321fix 是两条路径；列表文本宽匹配后还有 `movie_copy.py:617-628` 详情校验，不据此判定抓错片。
- `missavfix.py:365-405,428-528` 核对地址校验与镜像状态。CookieCloud 为常规路径；`:507-519` 和 `vendor/JavSP/javsp/flaresolverr.py:245-253` 仍存在显式开关控制的浏览器回退，不能描述为强制依赖，也不能保证启用旧配置时只走 CookieCloud。若要求严格仅用 CookieCloud，应明确禁用旧回退并测试开关矩阵。未执行验证绕过、账号操作或安全漏洞探测，不对 Cookie 隔离、凭据处理、SSRF 作安全结论。
- `vendor/JavSP/javsp/__main__.py:354-453,757-814,830-1015,1452-1508` 追踪字段优先级、人工文案、封面复用、候选测量、剧照分组补位与已存在位置跳过。重复剧照不再触发其他组是 `tests/test_cover_progress.py:687` 明确约定，不报缺陷。Go `artwork/stillcache.go`、`preview.go` 仅抽查缓存键、预览入口与超时边界；未跑解码、磁盘回滚、FFmpeg、并发发布或压力测试。
- 前端核对 `frontend/src/features/film/film-copy.ts:42-94`、`features/presets/model.ts:416-426`、`features/scrape/model.ts:8-16`。卡片优先任务标题再取进度标题，所以 H1 的反读错误不一定在每个卡片可见。未跑浏览器、端到端任务或实际 Go/Python 路由切换。以上风险均按具体调用路径限定，非全量审计。
