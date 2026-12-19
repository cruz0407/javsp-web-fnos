# 195 · JavLibrary 最想要 (javlibrary_wanted) 验证通过后 not_indexed

基线 `origin/main@def11568`（半 Go）。分支 `cruz0407/195-jlw`。
模型 `cc-switch-deep-seek/deepseek-v4.1-flash`。

## 结论（TL;DR）

1. **根因**：GO 浏览器 fetch 在 `page_problem` 干净 + `pageContentReady`（body 有任意内容）
   就立即返回。f101w 在 Cloudflare 挑战清除后的瞬间可以给出一个 **5666 字节的导航/登录空壳**
   （body 已存在、挑战标记为 false、标题正常），但列表节点尚未出现；GO rod 的 CDP 读取很快，
   首帧空壳被当作 done 交给 importer，`VerifiedPageRows` 解析 0 行 → `not_indexed`。
   PY 同刻读到完整页面后解析出 40 条，所以显示成功；页面判定本身没有内容/列表门，差异在
   读取时机。空壳结构统计：`bytes=5666`，`class="video"` 0、`class="id"` 0、
   `videothumblist` 0、`<table` 0；完整页这些结构存在，可解析 40 条。
2. **修复**：
   - 浏览器内容门（`go/internal/browser/content.go`、`fetch.go`）：对 JavLibrary 榜单地址
     （`vl_bestrated.php` / `vl_mostwanted.php`，f101w/javlibrary 域）在现有 body 物化门之上
     追加列表结构门 `pageListReady`（必须同时出现 `videos`/`videothumblist` 容器、
     `class="video"` 卡片、`class="id"` 单元，均为解析器产出行所需前置结构）并检查
     `document.readyState != "loading"`。空壳持续时最多等 15s 再退回最新干净页，避免吃满整个
     验证预算；其他站点/非榜单页保持原有语义。
   - 验证兜底（`go/internal/discovery/verification.go`）：验证首页仍报 `not_indexed` 时，在同一
     验证 scope 内用同 token 重新导航一次首页并重解析（有界单次重试），成功后再按原逻辑续页；
     重试仍失败才落 `not_indexed`。诊断日志改为纯结构统计（bytes / title_present /
     challenge_marker / videos / ids / list_container / sha256 前 16 位），不打印页面正文或标题。
3. **结果**：脱敏 5666B 空壳 fixture 下，GO 等待/重试后得到 40 条（25+15 两页），
   `javlibrary_wanted` 与 `javlibrary_top` 解析字段与 PY `parse_javlibrary` 一致
   （`rank/code/title/source/source_url/cover/released_at`）；`go vet ./...`、
   `go test -count=1 ./...`（23 个测试包全绿）、`GOOS=linux GOARCH=amd64` build 均绿。
   NAS 8092 真机复验待协调者部署后执行（见 §5 预期值）。

## 1. GO / PY 验证抓取路径对照

| 环节 | PY (`javsp_web/browser_manager.py`) | GO (`go/internal/browser/fetch.go`) 修复前 |
|---|---|---|
| 导航 | `driver.get(url)`，Selenium 等 load；TimeOut 容忍 | rod `Navigate` + `WaitLoad` |
| 挑战判定 | `page_problem`：挑战/登录/空页，无列表门 | `PageProblem`：同定义（逐字移植） |
| 干净页判定 | `if not problem:` 立即 return `page_source` | `if problem==""` + `pageContentReady`（body 任意元素/文本）→ 立即 return `driver.HTML()` |
| 读取循环 | 250ms 轮询，`page_source` 往返较慢 | 250ms 轮询，CDP HTML 读取很快，首帧空壳命中 |
| 历史差异 | 恰好等到完整页（未做结构判定） | 5666B 空壳 → 0 行 → `not_indexed` |

共享验证接口（`verification.go waitPage` 轮询 `Backend.Result` 的 `done/error` 与 `url/response`，
`completeWithImporter` 调 `VerifiedPageRows`）两栈字段一致；问题不是 verification API，而是
GO 在空壳帧上过早宣告完成。

## 2. 代码改动

| 文件 | 改动 |
|---|---|
| `go/internal/browser/content.go` | 新增 `javLibraryBoardURL`（仅 f101w/javlibrary 的 `vl_bestrated.php`/`vl_mostwanted.php`）与 `pageListReady`（tokenizer 跳过 script/style/template/noscript，要求容器+video+id 三个 class token） |
| `go/internal/browser/fetch.go` | 干净分支：非 JavLibrary 榜单保持 body 门；JavLibrary 榜单追加列表门 + `readyState` 非 loading；空壳首见起计 `boardReadyFallbackSeconds=15s`，超时返回最新干净页交验证重试 |
| `go/internal/browser/pagewatch.go` | 新增 `readyStateJS` / `readReadyState`（rod Eval `document.readyState`，测试 fake 兼容 map 的 ready 字段） |
| `go/internal/discovery/verification.go` | `completeWithImporter` 在 `not_indexed` 时调用 `renavigateFirstPage` 有界重试一次；诊断日志去正文/标题，改结构统计+hash |
| `go/internal/browser/boardgate_test.go`（新） | 5666B 空壳 fixture、列表结构门、空壳后出现列表仍等待、`readyState=loading` 等待、15s 有界退回 |
| `go/internal/discovery/parse_test.go` | 5666B 空壳 fixture；`javlibrary_wanted` 40 行解析与字段集合/值断言，top 40 行不变，空壳 → `not_indexed` |
| `go/internal/discovery/verification_test.go` | 首页空壳 → 重试首页 → 第 2 页 → 导入 40 条（`import_origin=verification`,`is_complete=true`）；重试仍空壳时仅重试一次并失败 `not_indexed`、不写缓存 |

## 3. 单测 / CI 门

新增 8 个零外网测试（全部随 `go test ./...` 进入 CI）：

- `browser.TestPageListReady` / `TestJavLibraryBoardURL`：空壳 false、完整列表 true、只有容器/
  缺 id/仅 script 内标记均 false；榜单 URL 识别，其他 host/path/missav 为 false。
- `browser.TestJavLibraryShellWaitsForList`：首 2 次读返回 5666B 空壳（即使
  `readyState=complete`），第 3 次完整页；断言返回完整页、读取 >=3。
- `browser.TestJavLibraryBoardWaitsForReadyState`：列表已存在但 `readyState=loading` 时继续等。
- `browser.TestJavLibraryBoardShellFallback`：空壳永不消失时在 15s 窗口后返回最新干净页
  （不挂死到 session deadline）。
- `discovery.TestParseJavLibraryWanted`：40 条 wanted 解析，字段集合逐行等于 PY
  （7 键），首末 rank/code/source/source_url/cover/released_at 断言；top 40 条不变；空壳
  解析 `not_indexed`。本地用 PY `parse_javlibrary` 对同一 40 行 fixture 对照，键集合与首行
  字段逐值一致。
- `discovery.TestVerificationJavLibraryWantedShellRetry`：响应序列 空壳(5666B) → 完整首页
  (25 条) → 第 2 页(15 条)；断言 Start URL 序列 `page=1, page=1, page=2`、最终 state done、
  `import_scope=full`、缓存 `total_items=40`、40 条、`import_origin=verification`。
- `discovery.TestVerificationShellRetryIsBoundedOnce`：两次均空壳时恰好 Start 2 次，
  state failed、`error_code=not_indexed`、缓存未写入。

## 4. 验证矩阵（本机 Windows go1.22.12）

| 检查 | 结果 |
|---|---|
| `go vet ./...` | 绿 |
| `go test -count=1 ./...` | 绿（23 个包，aichat 9.1s / artwork 37.0s / browser 11.7s / discovery 2.2s 等） |
| `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build .` | 绿（34MB 二进制） |
| 新测试单跑 | 8/8 绿 |

## 5. NAS 真机复验（待协调者部署 8092 后）

部署 8092 `javsp-go-preview` 后触发 `GET /api/discovery/rankings?source=javlibrary_wanted&period=monthly&refresh=true`：

- 预期：verification `state=done`、`terminal_reason=""`、`import_scope=full`、
  `total_items=40`、`import_origin=verification`、`stale=false`；docker logs 不再出现
  `[人工验证页面解析失败]`（若出现，仅含结构统计/hash，无正文）。
- 对照：8090 PY 同源 refresh 同为 40 条、`import_origin=verification`、`stale=false`。
- 同时回归 `javlibrary_top monthly` 40 条。
- 备注：本次 NAS 复验尚未执行（需协调者先构建/部署 8092 镜像），结果以部署后实测为准。
