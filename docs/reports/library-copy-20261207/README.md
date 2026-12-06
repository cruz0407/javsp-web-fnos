# 影片库 DMM 文案保存修复（2026-12-07）

## 复现
影片库记录 `indexed-shkd916`（番号 SHKD-916，无关联刮削任务）点击“保存到影片资料”时，旧代码只调用 `/api/tasks/{id}/copy` 的 task 分支，返回：

```
HTTP 400 {"detail":"任务不存在，或任务仍在运行中"}
```

根因：`library_films` 中的 `indexed-*` 记录没有 `tasks` 行，`tasks.update_task_copy` 对不存在的任务返回 `None`。

## 修复后请求/响应
只保存简介（日文原文）：

```
PUT /api/tasks/indexed-shkd916/copy
{"plot":"濃密な接吻とSEXの紹介"}

HTTP 200
{"ok":true,"target":"library","film_id":"indexed-shkd916","dvdid":"SHKD-916",
 "metadata":{"title":"抓取标题","plot":"濃密な接吻とSEXの紹介"},
 "nfo_path":".../SHKD-916.nfo","nfo_error":""}
```

磁盘 NFO 保留未勾选字段和日文原文：

```xml
<movie>
  <title>抓取标题</title>
  <plot>濃密な接吻とSEXの紹介</plot>
  <originaltitle>日本語タイトル</originaltitle>
  <originalplot>日本語の紹介</originalplot>
  <uniqueid type="num" default="true">SHKD-916</uniqueid>
  <director>留存的导演</director>
</movie>
```

## 翻译失败
未配置 AI 时抓取预览返回 200，保留日文并提供真实原因；页面支持重试翻译或直接保存日文原文：

```
{"translated":null,
 "translation_error":"未启用 AI 刮削。请在系统设置中开启，或在当前预设中取消 AI 翻译"}
```

## 截图
- `desktop-translation-error.png` / `mobile-translation-error.png`
- `desktop-plot-saved.png` / `mobile-plot-saved.png`
- `desktop-title-saved.png` / `mobile-title-saved.png`

## 验证
- 只勾简介、只勾标题、两者；无任务、旧任务已清理、任务运行中。
- 翻译成功预览中文；翻译失败保留日文并可保存原文。
- 桌面 1440×900 与手机 390×844 浏览器流程。
