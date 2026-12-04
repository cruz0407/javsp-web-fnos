# `/next` 下载、AI 助手与系统设置迁移

> 2026-12-05 调整：`/next` 系统设置已移除“维护”标签，软件更新保留在经典版 `#settings`，全局 `config.yml` 编辑界面已移除。下文记录当时的迁移与验收，不再代表当前入口。

## 整合入口

| 旧入口 | `/next` HashRouter 路由 | 组件及参数 | 导航权限 |
| --- | --- | --- | --- |
| `/#downloads` | `/next#/downloads` | `pages/Downloads` 默认导出，`canManage={user.role === 'admin'}` | 已登录用户 |
| `/#ai-scrape` | `/next#/ai-scrape` | `pages/Assistant` 默认导出，`canManage={user.role === 'admin'}` | 管理员 |
| `/#settings` | `/next#/settings` | `pages/Settings` 默认导出，`user={user}` | 管理员 |

整合端的 `frontend/src/main.tsx` 负责注册三个 lazy 路由、在桌面与窄屏全部导航中显示权限匹配的入口，并移除指向经典版下载页的重复链接。管理员以外的用户直达 AI 助手或设置时，可由组件显示权限不足。AI 配置深链接为 `/settings?tab=ai`，下载器为 `/settings?tab=downloads`，接管策略为 `/settings?tab=downloads&section=policy`，会话使用 `/ai-scrape?conversation=<id>`。这些是 HashRouter 内部路径。其余共享文件无需配套改动。

## 旧功能与 API 对照

| 旧功能 | 新位置及行为 | 现有 API |
| --- | --- | --- |
| 下载器切换、已接管任务、状态、进度和速度、搜索/筛选/排序 | 下载管理 › 下载任务。区分未连接、正在读取、未接管、无结果和连接错误。可刷新或重试。窄屏以任务卡片显示明细。 | `GET /api/downloads` |
| 手动移除种子 | 下载任务 › 删除种子。管理员确认后只删除任务记录，保留文件。 | `DELETE /api/downloads/{downloader_id}/{torrent_hash}` |
| qBittorrent 下载器 | 系统设置 › 下载联动 › 下载器。添加、编辑、测试或确认删除连接。空密码保留已保存密码。 | `GET/POST /api/downloaders`、`PUT/DELETE /api/downloaders/{id}`、`POST /api/downloaders/test`、`POST /api/downloaders/{id}/test` |
| 路径映射 | 下载联动 › 路径映射。添加、移除及保存整组映射。 | `GET/PUT /api/path-mappings` |
| 接管条件、限速、分享率、做种分钟、非活跃分钟、自动删种 | 下载联动 › 接管与做种策略。将启用的接管或联动策略提交前进行确认。显示局部限速应用错误。 | `GET/PUT /api/downloads/settings` |
| 下载完成后自动刮削 | 接管与做种策略 › 下载完成后自动刮削。创建规则前检查路径，按首条启用的匹配规则执行预设。定时规则与自动化运行历史属于旧自动化规则页。 | `GET /api/presets`、`POST /api/downloads/auto-scrape/path-check`、`PUT /api/downloads/settings` |
| AI 对话输入、加载和增量结果 | AI 助手。输入或选择建议，显示工具记录、思考内容、Markdown、停止或中断状态。提交返回 `202`，轮询读取服务端快照。中断时保留已生成内容。 | `POST /api/ai/chat`、`GET /api/ai/conversations/{id}`、`POST /api/ai/conversations/{id}/stop` |
| AI 对话管理 | AI 助手 › 会话。新建、搜索、恢复、重命名和确认删除。 | `GET /api/ai/conversations`、`GET/PATCH/DELETE /api/ai/conversations/{id}` |
| AI 建议有副作用的操作 | 对话 › 待确认操作。显示参数、执行结果、失败或未知状态，可明确执行或取消。 | `POST /api/ai/conversations/{id}/actions/{action_id}` |
| AI 接入配置 | 系统设置 › AI 接入。保存服务商、地址、模型和密钥选项，获取模型列表，测试工具能力和联网搜索，设置上下文、生成参数、预设提示词。 | `GET/PUT /api/ai/settings`、`POST /api/ai/models`、`POST /api/ai/test`、`POST /api/ai/test-search` |
| 项目 Skills | AI 接入 › 项目 Skills。查看及编辑 `SKILL.md`，添加、确认删除、恢复被移除的内置 Skills。 | `GET/PUT /api/ai/skills`、`GET/DELETE /api/ai/skills/{name}`、`POST /api/ai/skills/restore-defaults` |
| Emby、Jellyfin | 系统设置 › 媒体连接 › 媒体服务器。服务 URL、外部播放 URL、密钥、验证并选择库、整理后扫描和延迟、手动同步、确认删除。 | `GET/POST /api/media-servers`、`PUT/DELETE /api/media-servers/{id}`、`POST /api/media-servers/libraries`、`POST /api/media-servers/{id}/sync` |
| CookieCloud | 媒体连接 › CookieCloud。启停、间隔、地址、UUID、加密方式、密码保存及清除。提供测试、立即同步、同步计数及故障状态。 | `GET/PUT /api/cookiecloud`、`POST /api/cookiecloud/test`、`POST /api/cookiecloud/sync` |
| 用户角色与密码 | 系统设置 › 账号管理。新建、编辑和确认删除。修改当前账号的用户名或角色需额外确认。当前账号不可删除。 | `GET/POST /api/users`、`PUT/DELETE /api/users/{username}` |
| 软件维护与更新 | 系统设置 › 维护 › 软件更新。检查、间隔、自动更新、体验计划、安装支持及进度。安装与可能触发安装的切换要求确认。 | `GET /api/update`、`PUT /api/update/settings`、`POST /api/update/check`、`POST /api/update/apply` |
| 全局配置 `config.yml` | 系统设置 › 维护 › 配置文件。支持服务端校验和配置警告，替换时确认。旧版设置页的可视化刮削选项通过独立的刮削预设入口维护。 | `GET/PUT /api/config` |

系统设置和 AI 的读取与写入均需管理员权限。下载任务读取沿用已登录权限，其他下载接口仍要求管理员。网络与 API 错误显示在当前区块，读取支持重试。三个组件沿用同源 HttpOnly 会话，分支内处理更新接口需要的 `PUT` 方法，认证过期仍通知新版会话管理。

## 浏览器验收与截图

`node frontend/tests/download-ai-settings/browser.mjs` 启动临时 Vite 页面与隔离的 FastAPI 数据目录。测试经真实登录写入用户和路径映射，并读取服务端确认落盘。测试使用合成下载快照和 AI 对话响应。预览壳负责提供这三个页面的应用入口，整合端负责生产导航。

从仓库根目录设置 `NEXT_MIGRATION_SCREENSHOTS=docs/previews/next-migrate/download-ai-settings` 可重新生成六张截图。桌面为 1440×900，窄屏为 390×844。运行需已安装前端依赖、Playwright Chromium 和项目 Python 依赖，可用 `PYTHON` 指定解释器。

| 页面 | 桌面 | 窄屏 |
| --- | --- | --- |
| 下载管理 | [1440×900](desktop-downloads.png) | [390×844](mobile-downloads.png) |
| AI 助手 | [1440×900](desktop-assistant.png) | [390×844](mobile-assistant.png) |
| 系统设置 | [1440×900](desktop-settings.png) | [390×844](mobile-settings.png) |
