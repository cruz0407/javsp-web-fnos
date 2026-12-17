# 191·W-int 整合 wiring + 灰度交付报告（轻活）

- 分支：`cruz0407/191-wint`（候选，从 `origin/go-full@e14d90b5` 建）
- 基线：`e14d90b5`（merge(191-P1) 入 go-full）
- 模型：ali/qwen4-max
- 范围：wire / crawl-one / cmd（main.go）+ 测试；**不改 sites/provider 契约语义**。
  例外见 §2：基线合并缺陷导致 sites 包无法编译，做了零语义的私有 helper 改名修复。

## 1. 交付内容

### 1.1 crawl-one 接入 sites.RegisterAll（16 站）
- `go/internal/crawlone/crawlone.go`：`Run` 的默认 registry 由空 registry 改为
  `sites.NewRegistry()`（P1 13 静态站 + P2 fanza/fc2/prestige，共 16 站，显式注册无 init 副作用）。
- P3 四站（jabusfix/javdbfix/javlibfix/javlib）仍未注册，`crawl-one` 对其保持冻结文案
  「Go provider 尚未实现或未注册」+ 退出码 2。
- 原 `sites/parity_test.go::TestCrawlOneDebug` 移入 `crawlone/crawlone_sites_test.go`
  （crawl-one 依赖 sites 后，sites 内部测试再 import crawlone 会成测试环）。回放机制不变
  （httptest + rewriteTransport，零外网）。

### 1.2 wire app 接入 + JAVSP_PROVIDER_ENGINE 灰度开关
- `go/internal/wire/providerengine.go`（新）：
  - `ProviderEngine` = `python|go|shadow`；`ParseProviderEngine` 空值默认 **python**（安全回退默认），
    非法值 **fail-fast**（`wire.New` 直接报错，避免静默跑错引擎）。
  - `Options.ProviderEngine` 显式覆盖 env；`Options.ProviderExecutable` 覆盖自执行二进制（测试/打包用）。
  - `App.ProviderEngine` + `App.Providers`（sites.RegisterAll 16 站 registry）在 `wire.New` 装配。
- **执行接缝 = tasks.ManagerConfig.CommandBuilder**（tasks 包零改动）：
  - `python`（默认）：不设置 CommandBuilder，`python -m javsp -c <config>` 原样，行为零变化。
  - `go`/`shadow`：CommandBuilder 返回**自执行** `<javsp-go> provider-run --engine <go|shadow>
    --config <config_path> --task-id <id> --data-dir … --vendor-dir … --python …`。
    Manager 的子进程监督/取消/日志消费/JAVSP_PROGRESS 解析/重启恢复全部原样复用。
- **R10 回滚可见性**：`sidecarEnv` 给每个刮削任务记录 `provider_engine` 字段并注入
  `JAVSP_PROVIDER_ENGINE` env（worker 持有的 task map 上写入，无竞态）。一键回退 =
  env 改回 python（或删掉），vendor/JavSP 未动。

### 1.3 provider-run 侧车（go/internal/crawlone/providerrun.go + providerrun_scan.go，新）
- **engine=go**：纯 Go 抓取轮 —— `crawlkit.LoadConfigView` 读任务配置 →
  `provider.MigrateSelection`（见 §1.4）→ `crawler.Runner`（P0 运行器，事件/deadline/重试/skip 语义不变）
  → `provider.Aggregate`（info_summary 等价）。事件流对齐 Python 顺序
  （scan→movie running→metadata start→concurrent→crawler…→summary→metadata final→movie completed→task completed），
  失败文案对齐「为其配置的N个抓取器均未获取到影片信息」「资料汇总失败：缺少抓取成功必需字段」。
  MovieInfo 结果写 `data/task-logs/<task-id>.go.json`（原子 temp+rename）。
  **诚实边界**：Go 引擎当前只覆盖抓取阶段；图片下载/NFO/组织/翻译属 P4 未移植，
  事件流里发 notice 明示「仅覆盖抓取阶段…未执行」。go 为显式 opt-in 实验档，默认 python 不受影响。
- **engine=shadow**：Python 侧车**原样** spawn（`python -m javsp -c config`，cwd=vendor，env 继承），
  其输出**逐字节转发**（任务日志/进度/健康观测完全仍是 Python 的）；tap 监听 metadata 事件：
  - start（仅 dvdid）→ 为该番号起一个**静默** Go 轮（Writer=io.Discard、Health=nil，
    Go 事件绝不进入被采用的任务流）；
  - final（含 title）→ 记录 Python 采用字段。
  - Python 退出后等待 Go 轮（各轮自带 round deadline，另有总等待上限），逐字段比对
    （JSON 归一化；genre 用 genre_norm 优先、series↔serial、actress/field_sources 空值归一），
    差异诊断写 `data/task-logs/<task-id>.shadow.json`（含 python/go 字段、diffs、go_sources、
    go_error、selection_warnings、summary）。**Go 结果永不采用、永不改变退出码**（退出码=Python 的）。
  - 结束发一条 notice「影子对照完成：N 部影片，M 部一致，K 部存在差异（不采用 Go 结果）…」。
  - SIGTERM/SIGINT → ctx 取消 → CommandContext 终止 Python 子进程（linux 取消语义完整）。

### 1.4 per-site SOURCE_CHOICES / disabled_built_ins 语义保留
- Go 引擎侧车以 `provider.MigrateSelection` 处理 crawler.selection：
  `Disabled=provider.DisabledFromEnv()`（JAVSP_WEB_DISABLED_BUILT_INS）、
  `Choices=provider.SourceChoicesFromEnv()`（JAVSP_WEB_SOURCE_CHOICES）、
  BuiltIns=**已注册 Go providers**（16 站；P3 未移植站不可用→按 Python 同款规则丢弃）。
- custom .py 在 Go 引擎不可用（方案 §4 L2 去除）：`SOURCE_CHOICES=custom` 的名字被丢弃，
  **不会**静默改跑 built-in（有测试锁定）。
- Runner 继续尊重 skip env/文件（JAVSP_WEB_SKIP_SOURCES/_REASONS/_FILE，Manager 已注入）。
- 任务配置里的 selection 在 prepare 阶段已经过 EffectiveCrawlerSelection（same_name_choices 等），
  与 Python 路径一致；侧车不重复改写配置。

## 2. 基线缺陷与最小修复（重要）

**基线 e14d90b5 本身编译失败、测试红**（P1/P2 合并遗留，非本批引入）：

1. **私有 helper 同名冲突**（P1 `helpers.go` 的 *html.Node 版 vs P2 `common.go` 的
   *goquery.Selection 版）：`firstDirectText` / `tailText` / `normalizeSpace` / `strftimeToMinutes`。
   修复 = **纯机械改名，零语义变化**：
   - P1 node 版 → `nodeFirstDirectText` / `nodeTailText`（7 个 P1 站点文件 18 处调用同步改名）；
   - P1 `strftimeToMinutes` → `strftimeToMinutesAtoi`（fc2ppvdb/njav 2 处调用；
     common.go 的 parsePythonInt 版保留原名，common_test.go 不动）；
   - `normalizeSpace` 两版语义恒等（Fields+Join 已含 TrimSpace 效果），删 helpers.go 重复版，
     全部调用落到 common.go 版；`collapseSpace` 保留（airavfix/gyutto 在用）。
   - **未动任何 provider 契约/站点解析逻辑**；sites 全部 parity/回放/事件 golden 测试修复后全绿。
2. **过期测试**（合并后未更新）：
   - `parity_test.go::TestRegisterAll` 期望 13 站 → 更新为合并后的 16 站；
   - `register_test.go::TestRegisterAllRegistersP2Sites` 期望 Names() 恰为 3 个 P2、
     且 `RegisterAll(nil)` 报错 → 更新为「16 站中 P2 子集存在且属性正确」、
     nil 为 register.go 文档化的 no-op。
3. 测试环：见 §1.1（TestCrawlOneDebug 迁移）。

## 3. 验证（本机全绿，零外网）

```sh
cd go
GOTOOLCHAIN=local go test ./...        # 26 个包全 ok（含 crawlone/wire/sites 新旧测试）
GOTOOLCHAIN=local go vet ./...         # 无输出
GOTOOLCHAIN=local GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...
```

- 新增测试：
  - crawlone：defaultRegistry 16 站/P3 缺席、crawl-one 真实 javmenu 回放、
    extractScanID 表、scan 子集（分 P 分组/minimum_size/扩展名过滤/ignored_id_pattern/事务目录跳过）、
    compareShadowFields 表（genre_norm 优先/空值归一/严格 null 判定）、
    provider-run go e2e（事件流+.go.json）、no-sources 失败、disabled_built_ins 丢弃、
    SOURCE_CHOICES=custom 丢弃、shadow 差异 e2e（Python 逐字转发+Go 静默+.shadow.json）、
    shadow 一致 e2e（Go 聚合回放为 Python 事件→match）、shadow 采用 Python 退出码（Go 失败不改结果）、用法退出码。
  - wire：ParseProviderEngine 表、默认 python+16 站 registry、env/选项优先级、非法值 fail-fast、
    providerCommand 命令行、sidecarEnv 记录 provider_engine、go 引擎 Manager 装配。
- 真实二进制冒烟（离线）：`provider-run` 用法/坏配置退出码；`crawl-one --crawler javlib` 冻结缺席文案；
  **shadow 全链路**（真 Python 子进程跑假 javsp 模块发录制事件 + 真 Go 轮）：Python 输出逐字转发、
  退出码采用、.shadow.json 差异/go_error 正确；go 引擎 disabled 场景退出码 1 + .go.json。
- `go test -count=3` crawlone/wire 无抖动。

## 4. 已知边界（诚实清单）

1. **go 引擎只覆盖抓取阶段**（P1+P2 16 站）；图片/NFO/组织/翻译 = P4 另立项。
   go 档任务不会组织文件，事件流有明示 notice；灰度请先用 shadow，默认 python 不变。
2. **Go 侧车扫描为文档化最小集**：标准番号/FC2/分 P 同目录分组/大小/扩展名/ignored_id_pattern；
   不含 media_types 检测器、legacy CID、HEYDOUGA/MUGEN 特例、文件夹名回退（P4 全量对齐）。
   shadow 的 Go 轮按 metadata 事件驱动，FC2 前缀走 cid 组（近似 Python 媒体类型判定）。
3. **Windows 取消语义**：Manager 在 Windows 直接 Kill 侧车进程，Python 孙进程可能短暂孤儿
   （linux 生产路径 SIGTERM→ctx→子进程终止完整）；部署目标 fnOS/linux 不受影响。
4. shadow 比对字段集 = Python final metadata 事件的键（dvdid/title/actress/director/producer/
   publisher/publish_date/series/field_sources/plot/score/duration/genre）；cover/preview 等
   不在该事件中的字段不参与比对（后续可扩展）。
5. `exec.Command(pythonPath…)` 的 Semgrep 审计提示为预期设计：解释器来自 JAVSP_PYTHON/配置，
   与 tasks.Manager 现有信任边界一致，非任务用户输入。

## 5. 回滚

- `JAVSP_PROVIDER_ENGINE=python`（或删除该 env）一键回退；任务记录带 provider_engine 可审计；
  vendor/JavSP 未删；python 默认路径零行为变化（CommandBuilder 不设置）。