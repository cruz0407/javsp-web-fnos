# DMM 文案只处理简介(2026-12-07)

## 详情页
- 抓取请求只取 DMM/FANZA `description`;返回 `original={"plot":"…"}`，不再请求或返回标题。
- 翻译调用字段为 `{"plot":"日本語の紹介"}`，请求体不含标题。
- 保存请求示例：`{"plot":"中文简介","original_plot":"日本語の紹介"}`；`title` 字段即使被旧客户端提交也会被忽略。
- 保存前后标题保持正常刮削值；只更新 `plot` 与 NFO `originalplot`，`originaltitle` 不变。
- 无任务/旧任务清理的 `indexed-*` 库记录同样走 `library_films` 持久化，NFO 只改简介。
- 翻译全部失败时保留日文，任务/预览返回各引擎真实原因，可重试或直接保存原文。

## 刮削
- 预设 `copywriting.fetch/translate` 只作用于简介；标题始终由正常刮削流程获取。
- 智能刮削遇到已有 NFO 但缺少 `<plot>`：按预设创建 `task_type=copy` 的补简介任务，不因“资料完整”跳过。
- 全量刮削正常跑 copy 阶段；任务结束后再次把 `plot/originalplot` 写入现有 NFO，避免整理策略跳过 NFO 发布。
- 预设关闭抓取、智能跳过、抓取失败在扫描判断/任务详情分别显示原因；扫描详情汇总“补简介 / 预设关闭 / 人工保护 / 简介已存在”；人工简介标记不会被智能补简介覆盖。

## 验证样例
- 只手改标题 / 只手改简介的 NFO 与详情值由 `tests/test_scrape_copy.py` 断言。
- 详情标题不变：`title_before=SHKD-916 影片`，保存后仍为 `SHKD-916 影片`；`plot` 更新为 `手工简介`。
- NFO：`title=标题保留`、`plot=中文简介`、`originaltitle=日本語タイトル`、`originalplot=日本語の紹介`。
- 智能任务：`tests.test_smart_copy` 覆盖智能/全量、定时来源、预设关闭、NFO 简介存在、人工保护、抓取失败、翻译失败、库记录同步。

## 截图
- `desktop|mobile-translated-preview.png`：详情中文简介预览。
- `desktop|mobile-plot-saved.png`：只保存简介后标题不变。
- `desktop|mobile-translation-error.png`：翻译失败保留日文。
- `desktop|mobile-smart-decisions.png`：智能判断中的补简介/预设关闭/已存在提示。
- `desktop|mobile-copy-failed.png`：任务详情抓取失败原因。
- `desktop|mobile-copy-disabled.png`：任务详情预设未开启抓取提示。
- `desktop|mobile-preset-copywriting.png`：预设中的简介抓取/翻译开关。
