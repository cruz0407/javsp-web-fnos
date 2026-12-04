# AI 接入设置迁移到 AI 助手页

## 整合入口

| 入口 | 新位置 | 组件 |
| --- | --- | --- |
| AI 助手 | `/next#/ai-scrape` | `pages/Assistant` 默认导出，`canManage={user.role === 'admin'}` |
| AI 接入设置 | AI 助手页顶部面板 | `features/assistant/AiAccess.tsx` 的 `AiAccessPanel` |
| 旧 AI 接入页 | 不再需要设置页分类 | 由整合人从 `pages/Settings` 移除 |

本 lane 不改共享导航、路由、`main.tsx` 或全局样式。`AiAccessPanel` 已直接放入 AI 助手页，系统设置中的重复 AI 分类由整合人移除：

1. 从 `frontend/src/pages/Settings.tsx` 删除 `['ai', 'AI 接入']` 分类、`AiSettings` 导入和 `tab === 'ai'` 渲染。
2. 可删除 `frontend/src/features/settings/Ai.tsx`。它现在只是兼容包装，表单与 Skills 已迁到 `features/assistant/AiAccess.tsx`。
3. 更新 `docs/guide-ai.html`、`docs/guide-scraping.html` 等文档中的“系统设置 → AI 接入”指向“AI 助手 → AI 接入设置”。

## 深链接映射

| 旧入口 | 新目标 |
| --- | --- |
| `/next#/settings?tab=ai` | `/next#/ai-scrape?section=ai-access` |
| `/next#/ai-scrape` | `/next#/ai-scrape`（面板显示入口，默认收起） |
| `/next#/ai-scrape?conversation=<id>` | 保持不变；AI 接入面板仍可用 |
| 经典版 `/#settings` 内 AI 分类 | 经典版没有可分享的分类深链接，无需重定向 |

`?section=ai-access` 会自动展开面板；`?conversation=` 继续用于恢复会话。整合人只需把旧 `tab=ai` 地址重定向到新目标，或让设置页旧入口链接到该地址。

## 功能与 API

| 功能 | 行为 | API |
| --- | --- | --- |
| 模型连接 | 启用开关、服务商、API 地址、模型名称、超时；支持获取模型列表 | `GET/PUT /api/ai/settings`、`POST /api/ai/models` |
| 密钥 | 只提交新密钥；留空保留已保存密钥；密码框遮盖；显式清除需确认；页面不返回明文 | `GET/PUT /api/ai/settings` |
| 测试连接 | 使用未保存表单测试模型工具调用；失败显示原因，可再次测试 | `POST /api/ai/test` |
| 联网搜索 | 开关、Bing/SearXNG、搜索参数和独立测试 | `POST /api/ai/test-search` |
| 上下文与提示词 | 上下文、输出长度、轮数、工具调用数、温度、预设提示词 | `GET/PUT /api/ai/settings` |
| 项目 Skills | 查看、编辑、添加、确认删除、恢复内置项 | `GET/PUT /api/ai/skills`、`GET/DELETE /api/ai/skills/{name}`、`POST /api/ai/skills/restore-defaults` |
| 权限 | 仅管理员可进入 AI 助手和读取/保存配置；普通用户直达显示权限不足 | 既有后端管理员校验 |

保存会更新同一 React Query 缓存，AI 助手的连接状态立即刷新。提交期间禁用表单并加同步互斥，重复提交只发出一次请求。

## 验证

```bash
cd frontend
npm run typecheck
npm test
npm run build
PYTHON=python node tests/ai-access-settings/browser.mjs
```

浏览器夹具使用独立临时数据目录、真实登录和真实 `GET/PUT /api/ai/settings`，并拦截测试连接接口覆盖成功、失败和重试。桌面 1440×900、窄屏 390×844 均验证无横向溢出。

```bash
cd frontend
PYTHON=python NEXT_AI_ACCESS_SCREENSHOTS=../docs/previews/next-ai-access-settings node tests/ai-access-settings/browser.mjs
```

| 状态 | 桌面 | 窄屏 |
| --- | --- | --- |
| 已保存密钥 | [1440×900](desktop-assistant-ai-access.png) | [390×844](mobile-assistant-ai-access.png) |
| 无密钥 | [1440×900](desktop-assistant-ai-access-empty.png) | [390×844](mobile-assistant-ai-access-empty.png) |
