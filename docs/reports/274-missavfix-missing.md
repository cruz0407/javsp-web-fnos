# 274 · 预设新增 missavfix 误报缺失

## 结论与复现

基线 `c23e50de`。已证实前端有一条可稳定产生截图全部特征的路径，并非缺少标签注册。保存的链只有 dmm、jav321、airavfix 时，`/api/presets` 的 `copy_crawler_details` 也只有这三项。编辑时选择器从 `/api/copy-crawlers` 完整目录添加第 4 项 missavfix，但 `CopyCrawlersEditor` 只要发现非空 details 就用它替换整个目录。新增项查不到，`sourceInfo` 直接生成原名、`missing` 和“未注册或文件缺失”，旧行仍正常。与此不同，Go 即使真的找不到文件，`DescribeCopySources` 也会为已知名称调用 `SourceLabel`，不会同时丢失中文标签。旧的“全部不可用”也取自保存时而非编辑中的链。

## 只读现场与边界

- `trim-cli` inspect：容器运行中，镜像标签 `sha-c23e50d`，ID 前缀 `8c03bbc4`，启动于 2026-12-26 17:16:59 UTC；vendor 环境指向镜像内标准目录，应用目录下仅数据目录被挂载，未覆盖 vendor。
- 现场预设文件修改时间 2026-12-27 08:27:54 UTC；文案链已是 `dmm → jav321 → airavfix → missavfix`，并非旧别名，未存储详情快照。来源设置中没有 missav 相关项，未发现同名自定义文件，无显式选择、停用或同名哈希冲突证据。仅检查相关结构，未写生产。
- 匿名查询生产目录返回 401，未使用凭据或进入容器。未验证生产镜像层文件、实际鉴权响应、浏览器缓存或截图发生在保存前还是保存后；不能据此断言现场唯一成因或保证刷新已解决。没有证据要求更换生产配置。

## 设计与修复

1. 目录与预设使用同一 Go 来源解析：`httpsrv` 声明鉴权，`wire` 注册 `crawlerconfig`，扫描 vendor 的 `javsp/web/*.py`，以选择、禁用、文件存在性判可用，独立扫描 `plot` 判文案能力。显式版本优先，非显式冲突优先可用内置；哈希用于版本诊断。实际脚本写入 `movie.plot`。Go tasks 和 Python `copy_crawlers` / `movie_copy` 已按顺序解析旧别名，存储与来源选择不应强制开启可选源。`Dockerfile.go` 整目录复制，`.dockerignore` 未排除此文件；`JavSPWeb.spec` 同时包含 vendor 数据与隐藏导入。无需修改打包或爬虫。
2. 前端按草稿顺序逐名匹配目录，使用当前标签、版本、能力及原因。目录缺项只复用保存的不可用诊断，不让旧的可用快照掩盖缺失；已知名复用 `film-copy` 标签，未知名保留。目录尚不可用时提示刷新，不断言整链失效。整链告警以当前行计算，显式空链仍为空。
3. 编辑与表单提交将 `missav` 归一为 `missavfix`，保留首次顺序并去重；不改原始 YAML、默认链或生产数据。

## 验证

- 新前端测试先失败，修复后 `node --test tests/{presets,film-copy,task-copy}.test.ts` 25/25，`tsc --noEmit` 通过。覆盖三项快照追加第四项、停用/恢复、无文案能力、目录缺项、空链、别名与保存。npm 离线缓存不全、联网安装连接重置，类型检查使用同仓库锁文件完全相同的本地依赖副本。
- Go 1.26.12，`go test ./internal/crawlerconfig ./internal/presets ./internal/httpsrv ./internal/tasks ./internal/wire -count=1` 五包通过。新测试使用仓库真实 vendor 文件访问本地 HTTP 目录、保存并重新读取预设，核对内置可用、标签、能力、别名去重、原有三项与未知来源提示。
- `python -m pytest -q tests/test_missav_copy.py tests/test_missav_crawler.py tests/test_copy_crawlers.py tests/test_config_access.py`：52 项、11 子测试通过。`git diff --check` 通过。未运行浏览器 E2E、镜像及 PyInstaller 构建、真实站点抓取或生产变更。

## 上线与复核

由维护者按正常流程构建含新前端的镜像并更新容器，强制刷新 Web。以管理员身份核对目录的 missavfix 为 `built_in`、`available=true`、`copy_capable=true`。在测试预设前三项后添加该源，保存前即应显示“MissAV（修复版）”和内置版本；保存重开后顺序与标签保持。若仍异常，分别核对两接口的该行、前端资源版本与容器内文件，不要删除预设或强改来源选择。本次仅本地提交，未 push、未部署、未修改生产。
