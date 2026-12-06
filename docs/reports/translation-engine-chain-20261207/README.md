# 翻译引擎梯队（2026-12-07）

## 行为
- 预设保存 `translator.translation_engines` 数组，按数组顺序尝试真实 Google/MyMemory 实现。
- 首选成功即停止；超时、报错、空译文、与原文相同或缺少中文的无效译文才进入下一项。
- 全部失败时保留日文原文，返回各引擎实际原因；详情页可重试或直接保存原文。
- 手动/定时刮削读取预设梯队；详情 DMM 文案优先读取关联预设，否则默认 `google → mymemory`。

## 旧预设映射
- `translator.engine = {name: google}` → `[google]`（保留原来明确选择，不自动追加）。
- `translator.engine = null` 或无 translator 段 → `[]`（仍为关闭）。
- 已存在的 `translation_engines` 原样保留顺序。

## 请求序列证据（离线 mock 网络，真实引擎函数）
```
google success                  => engine=google, attempts=[], mymemory_called=False
google 429 -> mymemory          => engine=mymemory, attempts=[google], mymemory_called=True
all fail                       => error="google: rate limited；MyMemory 请求超时", attempts=[google, mymemory]
```

## 截图
- `desktop-preset-translator-chain.png` / `mobile-preset-translator-chain.png`
- `desktop-translated-preview.png` / `mobile-translated-preview.png`（中文预览）
- `desktop-translation-error.png` / `mobile-translation-error.png`（详情文案引擎全部失败）
- `desktop-plot-saved.png` / `mobile-plot-saved.png`
- `desktop-title-saved.png` / `mobile-title-saved.png`

## 测试
- `tests.test_translation_engines`：顺序、降级、空/无效译文、全部失败、旧预设迁移、详情字段级回退。
- `tests.test_movie_copy` / `tests.test_library_copy`：详情默认与关联预设顺序、失败原文保存。
- `next_preset_editor_browser`：桌面/手机增删、排序、保存顺序。
- `next_library_copy_browser`：桌面/手机详情翻译失败与原文保存。
