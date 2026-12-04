# `/next` 整理与刮削单页工作台

`/next#/organize` 与 `/next#/scrape` 现在共用同一页顺序滚动：新建与检查（1）、定时同步（2，管理员）、任务与进度（3）。刮削预设与资料来源已从工作台移出，分别使用 `/presets`、`/crawlers` 独立页；旧 `?tab=presets|crawlers` 深链会跳转到独立页，`?tab=automation|tasks` 仍滚动到工作台区块。本目录截图记录拆分前的单页版本，后续验收见 [`../next-workbench-split/`](../next-workbench-split/) 与 [`../next-workbench-layout-v2/`](../next-workbench-layout-v2/)。

## 覆盖范围

- 新建与检查：保留源路径、指定文件清单、预设、智能增量、路径检查、确认提交；移除飞牛同步入口与卡片。
- 定时同步：复用 `/api/auto-scrape-schedules` 的列表、保存、启停、立即运行、删除与运行记录，不新增调度。
- 任务与进度：任务列表、按状态筛选、搜索、分页、逐张图片进度、失败原因、重试、取消、重试失败图片与清理已完成/失败。
- 权限：操作员看不到定时同步区块，直达管理员深链仍显示“权限不足”；资料来源独立页同样仅管理员可用。

## 截图

隔离预览数据（60 部合成影片、1 条失败任务、默认预设），桌面 1440×900 与窄屏 390×844。

| 画面 | 桌面 | 窄屏 |
| --- | --- | --- |
| 新建与检查 | [桌面](desktop-01-create.png) | [窄屏](mobile-01-create.png) |
| 检查结果 / 待检查 | [桌面](desktop-02-create-check.png) | [窄屏](mobile-02-create-check.png) |
| 定时同步 | [桌面](desktop-03-schedule.png) | [窄屏](mobile-03-schedule.png) |
| 定时规则保存与启停 | [桌面](desktop-04-schedule-saved.png) | [窄屏](mobile-04-schedule-saved.png) |
| 任务列表 / 逐张进度 | [桌面](desktop-05-tasks.png) | [窄屏](mobile-05-tasks.png) |
| 失败重试 | [桌面](desktop-06-retry.png) | [窄屏](mobile-06-retry.png) |
| 空筛选结果 | [桌面](desktop-07-tasks-empty.png) | [窄屏](mobile-07-tasks-empty.png) |
| 预设深链定位 | [桌面](desktop-08-presets-deeplink.png) | — |

## 复现

```sh
npm --prefix frontend ci
npm --prefix frontend run typecheck
npm --prefix frontend test
npm --prefix frontend run build
PYTHON="$(python -c 'import sys;sys.stdout.write(sys.executable)')" PYTHONUTF8=1 \
  node tests/next_switch_browser.cjs
PYTHON="$(python -c 'import sys;sys.stdout.write(sys.executable)')" PYTHONUTF8=1 \
  node tests/next_fnos_scrape_browser.cjs
```

截图使用 `scripts/next_preview.py --port 18997` 的隔离数据，管理员 `preview-admin` / 操作员 `preview`，密码 `javsp-local-preview`。截图脚本在本轮验证后删除，未提交。
