# JavRanking 神作 TOP100 标题修复（263）

- 工作区：`javranking-title-fix`（`cruz0407/javsp-web-fnos`）
- 基线：`13d920f4`
- 范围：只改 `go/internal/javranking/`（解析、缓存与测试）和本报告；未访问真实站点、未改动其他工作区、未 push、未部署。
- 测试数据：全部为中性合成 HTML 夹具（`SAMPLE-001` / `示例标题` / `Sample Title`），不含真实影片标题、番号或站点原始页面。

## 根因

`FetchAwardedItems` 组装榜单条目时把 `title` 写死为番号；`ParseVideoDetail` 只解析番号与封面，详情页标题从未解析；`awardedEntry` / `awardedCache` 也只保存 code/cover，因此即使补抓详情也无法保留标题。

## 实现

### 1. 标题解析（`parse.go`）

- 保持 `ParseVideoDetail(content) (code, cover, error)` 原签名与 `python_golden.json` 完全兼容；`ParseVideoCode` 不变。
- 新增 `ParseVideoDetailWithTitle(content) (code, cover, title, error)`，供 awarded 路径使用。
- 新增导出 `ParseVideoTitle(content, code string) string`，按以下优先级取第一个可用候选，全部不可用或与番号相同时回退 `code`：
  1. ld+json 中深度优先遍历到的字符串 `name`（独立于封面解析，坏 JSON/非字符串跳过）；
  2. `meta[property="og:title"]`；
  3. `meta[name="twitter:title"]`；
  4. `<title>` 文本（去除尾部站点后缀，如 ` - JavRanking` / ` | JavRanking`）；
  5. `<h1>` 文本（忽略嵌套标签，保留其文字）。
- 所有候选统一做 HTML entity 解码、`strings.Fields` 合并空白并 trim、300 rune 上限截断；中文/日文/符号按普通字符串原样保留。
- 轻量 HTML tokenizer 沿用现有 `tagEnd`/`parseStartTag`，跳过注释与 `script`/`style` 正文。

### 2. 缓存与抓取

- `awardedEntry` 增加 `Title *string`：`nil` 表示旧缓存缺少标题；`awardedCache` JSON 读写 `code`/`title`/`cover`。
- 旧缓存（字符串条目，或只有 `code`/`cover` 的对象）`Title == nil`，视为缺失并重新抓详情；仅封面命中不会跳过标题补抓。
- 条目中的未知字段继续容忍忽略；保留原有保序写盘、原子写、写失败后本次运行内存保留、权限与并发限速/错误语义。
- `FetchAwardedItems` 输出的 `items[].title` 使用解析标题（缺失回退 `code`）；`rank`/`code`/`source`/`source_url`/`cover`/`released_at`、100 条校验、去重、最低数量与错误文案不变。
- 详情解析得到的回退标题（等于番号）会作为非空标题写盘，避免后续反复重抓。

## 测试

新增 `go/internal/javranking/title_test.go`，并更新 `parse_test.go` 中手工构造完整缓存的测试夹具（补 `Title`）。

覆盖：

- 解析策略：JSON-LD `name`（含 `@graph`）、`og:title`、`twitter:title`、`<title>` 去站点后缀、`<h1>` 嵌套标签、优先级、实体/空白、坏 JSON 回落、缺失/等于番号回退、注释与脚本忽略、单引号/大写属性、300 rune 长度上限；
- `ParseVideoDetail` 签名与 golden 兼容、`ParseVideoDetailWithTitle` 结果、无效番号错误；
- `FetchAwardedItems`：首次写入合成标题、第二次缓存命中不再抓详情、无标题对象缓存与旧字符串缓存自动补抓并写回、回退标题不会反复重抓、缓存写失败内存保留、未知字段兼容；条数/重复/无效番号/错误文案回归由原有测试覆盖。

执行结果（Windows，Go 1.22.12）：

- `go vet ./internal/javranking`：通过
- `go test ./internal/javranking -count=1`：`ok`
- `go test ./internal/discovery -count=1`：`ok`
- 相关子测试 `-run 'Title|Awarded' -v`：全部 PASS

## 未验证项

- 未连接真实 JavRanking 站点验证真实详情页的标题 DOM/JSON-LD 形态（按任务约束仅使用中性夹具）。
- 未运行依赖 CGO 的 `-race` 测试（环境默认 `CGO_ENABLED=0`）。
- 未改动 Python 版 `javsp_web/javranking.py`，未运行其测试。
- 未 push、未部署、未合入 main（由协调者核对后合入）。
