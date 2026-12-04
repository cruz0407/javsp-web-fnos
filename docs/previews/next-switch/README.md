# `/` 默认进入 React 新版与整理/刮削统一工作台

## 入口切换

生产代码的根入口 `/` 现在返回 React 应用，`/next` 继续可用；经典控制台保留在 `/classic`。登录、退出、HttpOnly 会话、权限判断和 `/login` 继续使用原有后端接口。

| 经典入口 | 新入口 | 行为 |
| --- | --- | --- |
| `/` | `/` | 默认 React 影片库；未登录时显示 React 登录 |
| `/#overview` | `/library` | 旧书签跳转到影片库 |
| `/#scrape`、`/#tasks`、`/#dashboard` | `/scrape?tab=tasks` | 统一工作台的任务与进度 |
| `/#presets` | `/presets` | 刮削预设独立页 |
| `/#crawler-config` | `/crawlers` | 资料来源独立页 |
| `/#auto-scrape` | `/scrape?tab=automation` | 自动化规则 |
| `/#downloads` | `/downloads` | 下载管理 |
| `/#settings` | `/settings` | 系统设置 |
| `/#ai-scrape` | `/ai-scrape` | AI 助手 |
| `/#fnos-bridge`、`/fnos-bridge` | `/fnos-bridge` | 飞牛同步，管理员多一个影视数据库页 |
| 经典控制台 | `/classic` | 原页面与 hash 路由完整保留，作为兼容路径 |

`tests/next_switch_browser.cjs` 在桌面 1440×900 与窄屏 390×844 验证根入口、经典路径、旧 hash 映射、登录和权限。

## 整理 + 刮削工作台

`/scrape` 是工作台入口，`/organize` 仍可作为新建任务的深链。工作台、刮削预设、资料来源共用稳定标题「整理与刮削」和同一条切换栏，按钮只切换下方内容；宽屏 `≥1100px` 时新建与检查、定时同步并排，任务与进度全宽紧贴下方，窄屏按顺序单列。旧 `?tab=presets|crawlers` 深链仍跳转到对应内容。

| 模块 | 内容 | 旧入口对应 |
| --- | --- | --- |
| 新建与检查 | 源路径、文件清单、预设、智能增量、路径检查、确认提交 | 经典刮削工作区、整理页 |
| 定时同步 | Cron、目录、预设、启停、立即运行、运行记录、删除 | 经典自动化规则 |
| 任务与进度 | 全部/手动/定时/下载联动任务、搜索、状态筛选、分页、取消、单条重试、清理完成/失败记录、逐张图片进度与失败原因 | 经典任务列表与批量操作 |
| 刮削预设（独立页） | 预设列表、完整 YAML 编辑、并发、创建、保存、删除、服务端校验与爬虫警告 | 经典预设可视化表单与 YAML 模式 |
| 资料来源（独立页） | 内置/自定义爬虫、源码编辑、测试爬虫、停用与恢复、删除 | 经典爬虫配置 |

任务详情 `/task/:id` 保留扫描判断、封面/剧照进度、失败原因、图片重试、任务日志，并新增“编辑资料”写回 `PATCH /api/tasks/{id}/metadata`（人工资料或目录内 NFO）。飞牛同步的影视数据库页提供只读/可编辑表格、搜索、分页、记录编辑和带备份的删除。

预设编辑以完整 YAML 为主，不再复刻经典版的逐字段可视化控件；字段校验、转换和敏感字段脱敏仍由同一后端负责。

## 验证

```sh
npm --prefix frontend run typecheck
npm --prefix frontend test
npm --prefix frontend run build
node tests/next_preview_browser.cjs
node tests/next_switch_browser.cjs
node tests/next_workbench_split_browser.cjs
```

两套预览浏览器用例均覆盖桌面与窄屏。`next_switch` 实际创建并删除预设、自定义爬虫和自动规则，编辑影视数据库记录和任务人工资料，并检查旧 hash 跳转与 `/classic` 兼容。

## 预览与截图

```sh
python scripts/next_preview.py --port 18098
```

操作员 `preview`，管理员 `preview-admin`，密码 `javsp-local-preview`。隔离数据包含 60 部合成影片、分类、任务、飞牛数据库和预设。

| 页面 | 1440×900 | 390×844 |
| --- | --- | --- |
| 工作台 · 新建与检查 | [桌面](desktop-workbench-new.png) | [窄屏](mobile-workbench-new.png) |
| 工作台 · 任务与进度 | [桌面](desktop-workbench.png) | [窄屏](mobile-workbench.png) |
| 刮削预设（独立页） | [桌面](desktop-presets.png) | [窄屏](mobile-presets.png) |
| 定时同步 | [桌面](desktop-automation.png) | [窄屏](mobile-automation.png) |
| 资料来源（独立页） | [桌面](desktop-crawlers.png) | [窄屏](mobile-crawlers.png) |
| 影视数据库 | [桌面](desktop-database.png) | [窄屏](mobile-database.png) |
| 任务资料编辑 | [桌面](desktop-metadata.png) | [窄屏](mobile-metadata.png) |
| 经典控制台兼容入口 | [桌面](desktop-classic.png) | [窄屏](mobile-classic.png) |

```sh
PYTHON="$(python -c 'import sys;sys.stdout.write(sys.executable)')" PYTHONUTF8=1 \
  NEXT_SWITCH_SCREENSHOTS=docs/previews/next-switch \
  node tests/next_switch_browser.cjs
```
