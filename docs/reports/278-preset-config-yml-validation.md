# 278：预设切换 config.yml 时误报超时字段

## 现场与复现

`git fetch origin main` 后，独立工作树 HEAD 和 origin/main 均为 `eb7e2aaf`。依据业主提供的报错描述，用临时目录、测试会话和仓库自带默认配置复现，未读取生产数据。

修复前，向 `POST /api/presets/convert` 提交 `{"mode":"form","form":{"network":{"flaresolverr_timeout":60,"manual_browser_timeout":180}}}` 返回 HTTP 400：`配置校验失败: 网络 / 浏览器等待秒数：请输入整数; 网络 / 人工验证等待秒数：请输入整数`。无需旧数据或缺失字段即可复现。默认预设若已有匹配的缓存 YAML 会直接复用；无缓存或表单已变化时才走该请求（`frontend/src/features/presets/Presets.tsx:229`）。不能据此推断现场缓存状态。

## 根因与改动

- `go/internal/httpsrv/config_handlers.go:139` 的有序 JSON 解码保留 `pyjson.Number`，表单转换没有像持久化接口（`go/internal/presets/routes.go:142`）一样转为原生数字。`go/internal/httpsrv/config_validation.go:302` 的 `intField` 只接受原生数字，恰好只用于这两个字段。现复用 `PyIntFromAny`（`pyvalidation.go:350`），接受有序 JSON 数字、整数值及十进制整数字符串，保留布尔拒绝、非整数与上下界校验。转换、保存均校验合并后的配置。
- `vendor/JavSP/javsp/config.py:121–124`：两项分别默认 60 / 180 秒，范围 5–60 / 30–300；缺失时继承基础配置。`network.timeout` 才是时长，两个秒数字段不接受 `PT...`。YAML 显式空串、null、布尔、小数和越界值仍失败。表单空字段的既有后端清理策略未改。`crawlerconfig/test.go:147` 也支持十进制整数字符串。
- `frontend/src/features/presets/model.ts:363,619`、`Presets.tsx:277`：整数检查不再将数组、十六进制或科学计数字符串隐式转成合法整数。保存时校验当前 YAML 转换返回的合并表单，而非隐藏的旧草稿；仍提交 `mode: yaml` 和原文，不附旧表单。切回表单继续采用匹配缓存或服务端转换结果。无须迁移生产数据。

## 验证

- `go/internal/httpsrv/config_test.go:305`：HTTP 表单→YAML→表单，默认数字、数字字符串、缺失、非法值；修复前上述双报错，修复后通过。
- `go/internal/presets/presets_test.go:537`：更新默认预设、重读内容和模式、对比 `tasks.LoadPresetConfigData` 快照；覆盖无 network、部分覆盖、引号整数及非法 YAML 字段。
- `frontend/tests/presets.test.ts:77,97`：当前 YAML 与旧表单冲突、保存载荷、转回表单、转换失败、整数与范围。`npm run typecheck` 通过；`npm test` 279 通过、0 失败、0 跳过。用仓库默认 YAML 解析后单独调用 `validatePreset` 返回空问题列表。
- Go 1.22.12：`go test ./internal/httpsrv ./internal/presets ./internal/crawlerconfig ./internal/tasks -count=1` 四包通过。Go LSP 不可用，以实际编译和测试为准；辅助静态检查另报既有 `model.ts:275` 的 `getPath` 返回 unknown，未改动该函数。

未进行浏览器端到端、真实刮削或生产环境验证；未推送、未部署、未访问 NAS、真实库或凭据。
