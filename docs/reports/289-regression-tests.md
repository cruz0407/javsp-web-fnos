# 289 · 近期前端修复的浏览器回归

`git fetch origin main` 后独立工作树 HEAD 与 origin/main 均为 `1276668b`。仅改测试与报告，无业务改动、依赖变更、推送或部署。

## 入口与覆盖

`frontend/tests/ui271.browser.mjs` 在原有任务重试、预设草稿测试之后调用新增的 `frontend/tests/ui289.mjs`。共用 Vite 内存构建、回环 HTTP 服务和表单夹具；各组新场景独立页面和上下文，拦截外部请求，API 全部模拟。Chromium 桌面 1440×900、移动 390×844 各跑一遍。无需 Python 服务或已生成的静态包。

| 场景 | 断言 | 旧实现对照 |
| --- | --- | --- |
| 下载解析 | 挂起 A，检查输入锁；模拟排队的原生 input 事件将值改成 B，先显示 B 再放行 A。只创建一次，磁链为 B，索引仅为 7 而非 A 的 2。 | `54dc08c3^` 未锁输入。 |
| 跨卡片刷新 | 挂起慢卡，快卡可操作，快卡完成后慢卡仍禁用；再次尝试点击不产生重复请求，放行后恢复。 | `54dc08c3^` 快卡完成后慢卡已解锁。 |
| operator 直达下载设置 | 显示权限不足及原因，无刷新按钮，不预取下载列表；点击返回入口后加载列表，全程无 `/null`。 | `54dc08c3^` 显示错误的刷新按钮。 |
| 合集返回 | 点击详情页返回链接，断言完整 hash 路由：女优 `/library?by=actress`，系列 `/library`，详情头卸载。 | `1d616be0^` 女优返回目标错误。 |
| 预设 config.yml | 从表单切换，模拟转换接口返回当前 YAML 的超时值；40.5 报整数错误且不写入，再改为十进制字符串 45，错误清除且只保存一次完整 YAML。 | `c2f2a227^` 未拦截当前 YAML 中的小数。 |
| 硬解 | 指定 VAAPI，验证带 `reprobe: true`；失败时仍保留选择且不写策略。另选自动保存遇 500，显示错误，已保存值仍为 VAAPI，无成功提示。 | `c43d1add^` 验证请求缺少 `reprobe`。 |

对照方式：在临时归档的基线前端中换入表内各提交父版本对应的组件（预设也换入 model），缩短超时并逐项捕获失败；第二轮跳过解析以单测跨卡片，使用旧验证按钮触发探测。两种视口均观察到表列失败；不是全仓历史版本验收。正式测试遇错即失败。

## 本地执行

Node 24.16.0，Playwright 1.65.2，使用已缓存依赖和 Chromium。

- `npm --prefix frontend ci --offline --no-audit --no-fund`：成功。
- `npm --prefix frontend run typecheck`：通过。
- `npm --prefix frontend test`：280/280 通过，无跳过。
- `npm --prefix frontend run test:browser:ui271`：原有及新增用例在两个视口通过。
- `npm --prefix frontend run test:browser:downloads`：初次缺少静态构建；执行 `npm --prefix frontend run build` 成功后重跑，两个视口通过。

## 边界与遗留

未发现需修改业务代码的缺陷。模拟接口只验证前端请求、状态和错误处理，不证明后端 YAML 转换、权限、硬解策略落盘或真实设备行为；未访问真实站点、生产库或服务。未跑所有独立浏览器脚本、其他浏览器或 Python 预览服务。旧 `tests/next_ffmpeg_settings_browser.cjs` 仍使用旧按钮名并期待失败后自动关闭，和 287 契约不符，未运行或改写；本次用隔离 mock 覆盖新契约。
