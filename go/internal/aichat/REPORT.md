# 阶段A·B4b 交付报告：AI 对话 / 技能 / 工具循环（item 189）

- 分支：`cruz0407/189-b4b`（基线 `cruz0407/189-go-dev@b855e533`）
- 只新增：`go/internal/aichat/`（13 条 `/api/ai/*` 路由 + 内嵌 7 个内置 `SKILL.md` + 测试）与 `go/internal/profile/`（4 条 `/api/profile*` 路由 + 测试）。
- **未改** `wire` / `main` / `contracts` / `httpsrv` / `tasks` / `sidecar` / 其它已存在包，也未改 `go.mod`。
- 复用 A4：`sidecar.AISettingsStore`（读写/合并 `data/ai-settings.json`）、`sidecar.AIHost` 的 `Store`/`Client`、`sidecar.Complete` + `sidecar.StreamResult`（OpenAI 兼容 + Anthropic SSE 分片解析）、`sidecar.Redact`/`EstimateTokens`/`ContextSize`/`FitContext`/`AnthropicMessages`/`WriteFileAtomic`。
- 验证（`go1.22.12 windows/amd64`，`cd go`）：
  - `go test -count=1 ./...` 全绿（15 个包，含新增 `internal/aichat`、`internal/profile`）
  - `go vet ./...` 无输出；`GOOS=linux CGO_ENABLED=0 go build ./...` 通过
  - `gofmt -l internal/aichat internal/profile` 无输出

---

## 1. 路由与实现清单（13 条，全部 admin，冻结表对齐）

| 方法 | 路径 | 处理器 | 说明 |
|---|---|---|---|
| POST | `/api/ai/chat` | `handleChat` | 校验 enabled/连接/并发上限(2)/长度上限(2000 turns,1000 actions)，消息脱敏后落盘并启动后台 `runAnalysis`，返回 **202** + 公开会话 |
| GET | `/api/ai/conversations` | `handleListConversations` | 只列当前用户会话摘要（id/title/status/created_at/updated_at，无 turns/owner），按 `(updated_at,id)` 降序 |
| GET | `/api/ai/conversations/{conversation_id}` | `handleGetConversation` | 公开视图（剔除 `owner` 与每个 action 的 `snapshot`）；重启残留 `running` 自动转 `failed`、`executing` action 转 `unknown` |
| PATCH | `/api/ai/conversations/{conversation_id}` | `handleRenameConversation` | 1..80 字符校验；running 409；标题脱敏后落盘 |
| DELETE | `/api/ai/conversations/{conversation_id}` | `handleDeleteConversation` | running 409；删除 `data/ai-conversations/<id>.json` |
| POST | `/api/ai/conversations/{conversation_id}/stop` | `handleStopConversation` | 有 `executing` action → 409；running 时写入取消标记，由分析循环协作停止 |
| POST | `/api/ai/conversations/{conversation_id}/actions/{action_id}` | `handleDecideAction` | `approve:bool`；reject→`rejected`；approve 重新 `prepareAction` 校验 `snapshot` 摘要一致后执行一次；重复处理 409 |
| GET | `/api/ai/skills` | `handleListSkills` | `ai_tools.skill_catalog()`：`[{name,description,kind}]`（无 source） |
| PUT | `/api/ai/skills` | `handleSaveSkill` | `source` 1..32000；规范化 CRLF/LF 后校验 YAML 头部/名称/描述/正文并写入 `data/ai-skills.json` |
| GET | `/api/ai/skills/{name}` | `handleGetSkill` | 返回 `{name,description,source,kind}`；不存在/已禁用 → 404 `Skill 不存在或已删除` |
| DELETE | `/api/ai/skills/{name}` | `handleDeleteSkill` | 自定义删除并记入 disabled；内置删除记入 disabled（`restore-defaults` 可恢复） |
| POST | `/api/ai/skills/restore-defaults` | `handleRestoreSkills` | 清空 disabled 并返回目录 |
| POST | `/api/ai/test-search` | `handleTestSearch` | 用 `MergeSettings(current, body)` **未保存**配置调用 `search_web`，返回 `{message,count}` |

`/api/ai/settings`、`/api/ai/test`、`/api/ai/models` 仍由 A4 `sidecar.AIHost` 提供，未在本包重复注册。

### 1.1 工具循环（`ai_router._run` / `ai_tools` 等价）

- `analyzeLoop`：系统提示词（权限/确认/核验规则 + Skills 目录 + `system_prompt`/默认提示词）、最近 12 条 action 状态、最近 4 条真实工具记录（含“本轮再次调用”提示）、历史摘要/压缩、最多 `max_rounds` 轮与 `max_tool_calls` 次调用。
- `validateToolArguments`：18 个工具与 Python `registry()` 对齐（`read_skill/list_crawlers/get_crawler/test_crawler/ai_lookup/web_search/read_webpage/list_presets/get_preset/list_tasks/get_task/list_schedules/create_task/save_crawler/change_preset/create_preset/create_schedule/update_metadata`）；未知字段 `工具参数包含未知字段`、未知工具 `未知工具`、参数错误按 Pydantic 风格中文字段标签格式化；`search_enabled=false` 时三个联网工具既不注入定义也拒绝执行（`联网搜索已关闭，请到系统设置 → AI 接入中启用`）。
- 只读工具直接执行；写入工具（`create_task/save_crawler/change_preset/create_preset/create_schedule/update_metadata`）只生成 `pending` action（含 `snapshot` 摘要，公开响应隐藏），用户 `approve` 时才执行；`changes` 分组白名单 + 脱敏占位/凭据拒绝（`请在设置页面修改凭据，AI 不能写入密钥或脱敏占位符`）。
- 步骤记录：`step = {id,turn_id,tool,status,result}`；结果经 `sidecar.Redact`（含 API key、URL 账号密码、kv 密钥）后回给模型，>24000 字符截断为 `{truncated,excerpt}`；失败步骤 `result={"error":...}` 且 status=`failed`。
- 流式进度：`OnUpdate` 每次分片更新 `reply.content/reasoning_content/phase`，非 final 时对隐藏密钥的“尾部前缀”额外做 `[已隐藏]` 替换，按 300ms 节流落盘，先落盘再完成；`stop` 在 complete 中/后均协作停止并保留已收到内容。
- 上下文压缩：`summarize`（分块二分预算、限制 `min(1024,max(256,(context-2048)/8))` 输出、失败保留原对话）与 `compactContext`（只替换完整 call+tool 结果组，不拆散配对，保留最新工具组）。
- 写操作执行失败/成功状态分别写 `failed/completed`，结果脱敏；错误统一 `errorMessage`（`*sidecar.AIError`/`*httpsrv.HTTPError`/`ValidationError`）并脱敏密钥。
- 事务：`runAnalysis` 结束（含 `analysisStopped`、普通错误、panic 保护）必写回会话、清 `active/cancelled`。

### 1.2 会话持久化（`data/ai-conversations/<id>.json`）

- ID 校验 `^[0-9a-f]{32}$`，否则 404 `对话不存在`；文件归属 `owner` 必须为当前管理员，否则 404。
- `_load` 语义：`title` 缺省为第一条 user 内容前 40 字或 `新对话`；turn 缺省 `id=legacy-<index>`；服务重启残留：会话 `failed` + `服务已重启，本次 AI 操作已中断；请查看已生成的操作后重新提问`，running turn→failed，executing action→`unknown` + `服务重启，请核对实际结果，勿重复执行`。
- 写入使用 `sidecar.WriteFileAtomic` + `pyjson.EncodePrettyString`（UTF-8 不转义、两空格缩进、无尾随换行），字段保留未知键；`created_at/updated_at` 用 `httpsrv.NowISO()`（Asia/Shanghai 默认时区）。
- 公开响应剔除 `owner`/`action.snapshot`；`chat` 返回快照在启动后台协程前深拷贝，避免 Go map 并发读写。

### 1.3 技能（`ai_skills.py` 等价）

- 7 个内置默认值 `go/internal/aichat/skills/*/SKILL.md` 从 `javsp_web/skills` 逐字节内嵌（读入时 CRLF→LF，与 Python 文本模式一致）；顺序按目录名排序。
- `ai-skills.json`：`{custom:{name:source}, disabled:[...]}`，自定义项保留插入顺序；保存上限 30 项/200000 字符；`restore-defaults` 仅清 disabled。
- 元数据错误文案逐条对齐：`Skill 需要包含 name、description 的 YAML 头部`、`Skill 的 YAML 头部格式错误`、`Skill 名称仅支持小写字母、数字和连字符，最多 64 个字符`、`请提供 1 至 1024 字符的 Skill 描述`、`Skill 正文不能为空`、`Skill 不存在或已删除`。

### 1.4 统计 / 联网 / 网页（`ai_scrape.search_web` + `ai_web` 等价）

- `SearchClient.SearchWeb`：Bing RSS / SearXNG JSON，超时/结果数/分块截断（title 500、snippet 2000）、去重、结果数上限；SearXNG URL 参数按 Python 顺序 `?q=...&format=json`；错误统一 `未能取得搜索结果，请检查搜索服务、JSON 输出配置及网络连接`；关闭时 `联网搜索已关闭，请到系统设置 → AI 接入中启用`。
- SSRF：`isPublicIP`（loopback/private/link-local/multicast/unspecified/CGNAT/文档段等）+ 仅 80/443 + 禁止账号/非 http(s)；`ai_scrape` 允许 Clash fake-IP `198.18.0.0/15`，`ai_web` 不允许；`_fetch` 最多 4 跳、每跳重校验、1.5MB 上限。
- `WebClient.ReadWebpage`：enabled+search 门控、公开地址校验、4 跳重定向、401/403 冻结文案、Content-Type 校验、1.5MB/超时、CookieCloud（注入 `CookieStore/CookieSync`，仅 https 携带匹配域名 cookie，凭据不回传模型）、HTML 清理（drop script/style/noscript/input/textarea/button/iframe/object/embed/注释/敏感 meta 与 on*/token/secret/password/cookie/nonce 属性）、title/text/links(15)/images(15)、`authentication_used/access_status/notice`、`offset/next_offset/truncated` 与 8000 字符分页、22KB 预算折半缩减、页面凭据脱敏。同一轮内多次 `read_webpage` 共享一个 Go `cookiejar` 会话，轮结束丢弃。

---

## 2. 协调者 wiring 指引（不改本包）

```go
// Deps 字段：DataDir, VendorDir, AI *sidecar.AIHost（或 SettingsStore/HTTPClient）,
// Guard func(method,path string,next http.Handler) http.Handler,
// CurrentUser func(*http.Request) (string, error), Tasks *tasks.TaskStore,
// CookieStore *sidecar.CookieCloudStore, CookieSync *sidecar.CookieCloudSync,
// Tools aichat.ToolHooks（按需覆盖），Complete aichat.Completer（测试用，生产留 nil）
app.AIChat = aichat.RegisterRoutes(outer, aichat.Deps{
    DataDir:     app.Options.DataDir,
    VendorDir:   app.Options.VendorDir,
    Guard:       app.guard,
    AI:          app.AI, // A4 已有的 *sidecar.AIHost（含 Store/Client）
    Tasks:       app.Tasks,
    CookieStore: app.CookieStore,
    CookieSync:  app.CookieSync,
    CurrentUser: func(r *http.Request) (string, error) {
        user, herr := app.Server.RequireAdmin(r) // 冻结表 admin；也可用 CurrentUser
        if herr != nil { return "", herr }
        return user.Username, nil
    },
    // 可选：把服务端既有能力接给工具（不接则走本包默认降级，见 §4）
    Tools: aichat.ToolHooks{
        // StartTask:    func(ctx context.Context, body map[string]any) (any, error) { ... taskscan ... },
        // UpdateMetadata: func(ctx context.Context, taskID string, body map[string]any) (any, error) { ... },
        // TestCrawler:  func(ctx context.Context, name, input, presetID, taskID string) (any, error) { ... },
        // Lookup:       func(ctx context.Context, identifier string) (map[string]any, error) { ... },
    },
})
```

- `aichat.RegisterRoutes` 用 `deps.Guard(method, FrozenPath, handler)` 包裹每条路由（方法/路径与冻结表逐条一致，`Routes()` 可自检）。
- 本包自行响应 `/api/ai/*`；未注册路由仍回落 `httpsrv` 501 stub。`wire` 当前 `app_test.go` 里 `/api/ai/skills` 仍是 501 的旧断言需 coordinator 在 wiring 轮更新（本次按任务约束未改 wire）。

---

## 3. Parity 证据（Python 事实 → Go 测试）

| 项 | Python 来源 | Go 测试 |
|---|---|---|
| 7 个内置 Skills 默认值/顺序/元数据/CRLF→LF | `javsp_web/skills/*/SKILL.md`、`ai_skills.catalog` | `skills_test.go::TestSkillsBuiltInDefaultsMatchPythonCatalog` |
| 技能 YAML/名称/描述/正文错误文案 | `ai_skills._metadata` | `TestSkillMetadataValidationMessages` |
| 技能增改删/禁用内置/恢复默认/30 项上限 | `ai_skills.save/delete/restore_defaults` | `TestSkillSaveDeleteRestoreAndLimits`、`TestSkillCustomLimit`、`TestSkillHTTPRoutes` |
| 工具循环/技能注入/步骤 turn_id/落盘/公开剔除 owner | `ai_router._run/_public/_save` | `TestChatToolLoopSkillInjectionAndPersistence` |
| 追问携带真实历史工具证据（`login_or_permission_required`/"本轮再次调用"） | `ai_router._run` recent_steps | `TestFollowupIncludesPreviousToolEvidence` |
| 关闭联网：不广告不执行 + 中文拒绝 | `ai_router._run`、`test_disabled_search_is_not_advertised_or_executed` | `TestDisabledSearchHiddenAndRejected` |
| `read_webpage` 参数默认值与只读分发（不生成 action） | `ai_tools.WebPage`/`execute` | `TestWebpageToolAvailableAndDispatched` |
| 工具结果送模型前脱敏 | `ai_tools.execute` + `ai.redact` | `TestToolResultsRedactedBeforeSentToLLM` |
| 未知工具不派发、轮数上限、调用上限、错误脱敏 | `ai_router._run`、`ai_tools.validate_arguments` | `TestUnknownToolAndRoundLimitAndSecretRedaction`、`TestToolCallLimitAndMetadataPreserve` |
| 写入 action 确认一次/拒绝不执行/重复 409/公开隐藏 snapshot | `ai_router.decide_action/_public`、`test_action_is_not_executed_until_confirmed_and_only_once` | `TestActionConfirmRejectAndSnapshotMismatch` |
| 预设变更快照失配 409 且不执行 | `ai_tools.prepare_action` digest | `TestActionConfirmRejectAndSnapshotMismatch`（`change_preset` 分支） |
| 预设 patch 保留未提及字段/并发度 | `server._deep_merge` / `ai_tools.execute` | `TestPresetPatchPreservesExistingKeys` |
| `update_metadata` 预览合并已有字段/快照随任务变化/运行中拒绝 | `ai_tools.prepare_action` | `TestMetadataPreviewPreservesFieldsAndTracksChanges` |
| 历史摘要增量、工具证据、旧对话保留、摘要失败不执行 | `ai.summarize/compact_context`、`ai_router._run` | `TestSummaryIsIncrementalAndPreservesToolEvidence`、`TestSummaryFailureKeepsHistoryAndDoesNotExecute` |
| 大资料摘要分块且不带 tools | `ai.summarize` | `TestSummarizeChunksLargeInput` |
| 压缩只替换完整工具组且保留最新工具配对 + Anthropic 转换 | `ai.compact_context/_anthropic_messages` | `TestCompactContextReplacesWholeToolGroups` |
| 预设提示词传入模型/自定义覆盖默认/旧配置回落默认 | `ai_router._run` | `TestPromptReachesModelAndUsesLatestSetting`、`TestLegacySettingsPromptDefault` |
| SSE 分片解析、中间态落盘、密钥部分尾缀隐藏、最终内容 | `ai._stream_result`、`sidecar.Complete/StreamResult` | `TestSSEStreamingProgressPersistedAndRedacted`、`TestChatAgainstRealAIServerJSONResponse`（非流式回落） |
| 流式停止保留已收内容且阻止后续工具 | `ai_router._run` stop | `TestStopPreservesPartialReplyAndPreventsTools`、`TestStopBlockedWhileConfirmedActionExecuting` |
| 会话 CRUD/归属隔离/重命名校验/删除/列表排序/重启恢复/legacy id | `ai_router.*_conversation` | `TestConversationManagementOwnershipAndLegacyRecovery`、`TestRunningConversationCannotBeDeletedOrRenamed` |
| chat 校验/禁用/并发上限/合法 conversation_id | `ai_router.chat` | `TestChatValidationAndActiveLimit` |
| `test-search` 未保存配置且不落盘、成功/空/错误 | `ai_router.test_search`、`ai_scrape.search_web` | `TestTestSearchUsesUnsavedSettings` |
| Bing RSS / SearXNG 参数/超时/上限/SSRF/fake-IP/私网重定向 | `ai_scrape.search_web/_fetch/_public_target` | `search_test.go` 全部用例 |
| `read_webpage` 清理/登录提示/分页/401-403/重定向/内容类型/凭据脱敏 | `ai_web.read_webpage/_redact_page_text` | `web_test.go` 全部用例 |
| 13 条路由冻结方法/路径/admin + Guard 调用 | `httpsrv/routes_table.go` | `TestRoutesAndGuardCoverFrozenTable` |

---

## 4. 已知偏差 / 诚实限制

1. **工具后端默认降级**：本包不修改 `taskscan`/`httpsrv`/`crawlerconfig` 路由层，因此写操作默认实现与 Python 服务端处理器存在差距：
   - `create_task` 默认返回 503 `任务队列未启动`；`update_metadata` 默认返回 400 `任务不存在，或任务仍在运行中` —— coordinator 应通过 `ToolHooks.StartTask` / `UpdateMetadata` 适配既有 `taskscan.Service`/任务存储；
   - `save_crawler` 默认直接原子写 `data/crawlers/<name>.py`（重命名删除旧文件、退役名/重名检查），**不做 Python `compile()` 语法检查**（无内嵌 Python 编译器），也不写同名内置版本决策（`crawler-settings.json`），coordinator 可接 `SaveCrawler` hook 复用 `crawlerconfig`；
   - `change_preset/create_preset` 默认读写 `data/presets.json`，准备阶段用 `httpsrv.ValidateConfigData` 校验合并配置；未覆盖 Python `_public_preset` 的 `form_text/crawler_warnings/copy_crawler_details` 等展示字段（AI 工具只读取 `id/name/form_values/task_concurrency`）；
   - `test_crawler` 默认返回 503 `爬虫测试需要 Python 解释器`，需 `ToolHooks.TestCrawler`；`ai_lookup` 需 `ToolHooks.Lookup`，默认返回 `AI 刮削未找到可核实的影片页面，未生成资料`（`ai_scrape.lookup` 的 LLM 字段核验链路未移植，超出本包范围）。
2. **`read_webpage` 的 XPath selector 未实现**：非空 `selector` 返回 `网页内容或 XPath 无法解析，请检查页面地址与选择器`（Go 无 lxml XPath）；页面 HTML 用 `x/net/html` 做 DOM 清理，非空 selector 需要时可由 coordinator 注入 `ToolHooks.ReadWebpage`。同样未实现 cloudscraper 挑战提交/JS 渲染（与 Python 工具声明“不执行 JavaScript”一致）；响应 charset 仅做 UTF-8 容错，不按 meta/响应 charset 做 GB18030 转码。
3. **`ai_web` 会话粒度为每轮一个 Go `cookiejar`**：同一轮多个 `read_webpage` 共享 jar，轮结束丢弃；CookieCloud 同步 cookie 通过注入 `CookieStore/CookieSync` 生效，未注入时忽略 `use_cookiecloud`。
4. **工具 JSON Schema 简化**：`parameters` 保留 `type/required/properties(类型/长度/数值范围/pattern/数组上限)/additionalProperties:false`，未带 Pydantic 生成的 `title`、`anyOf` 描述性细节；工具名/描述/字段默认值与 Python `registry()` 对齐。
5. **请求体 Pydantic 校验细节**：Go 手写校验保留状态码（422）与冻结中文/显式 detail，不返回 FastAPI 的 422 详情数组；未知字段返回 `请求参数无效：<key>`。`/api/ai/test-search` 对未知 AISettings 字段沿用 A4 `MergeSettings` 的宽松合并（不报 422）。
6. **`/api/ai/chat` 202 响应快照**：在启动分析协程前复制，因此响应中没有 Python 竞态下可能出现的 assistant 占位 turn；前端随后轮询 `GET /api/ai/conversations/{id}`（Python 测试对 `_start_analysis` 打桩时同样只看到 user turn）。
7. **并发**：活跃分析上限 2 与取消标记为进程内 map（与 Python `_active/_cancelled` 一致）；`-race` 本机因无 cgo 工具链未跑（报 `-race requires cgo`），但共享 map 只在 `Service.mu` 下读写，后台分析地图不跨协程共享（chat 启动前深拷贝快照）。
8. **内置 Skills 内容**：Go 包内嵌了当前 7 个 `SKILL.md` 副本（LF）；若后续 Python `javsp_web/skills` 更新，需要同步复制 `go/internal/aichat/skills`（无构建期拷贝脚本，避免改其他目录/构建配置）。

## 5. 复跑方式

```sh
cd go
go test -count=1 ./...
go vet ./...
GOOS=linux CGO_ENABLED=0 go build ./...
go test -count=1 ./internal/aichat ./internal/profile
```