# `/next` 工作台三分区与预设/资料来源独立入口

`/next#/organize` 与 `/next#/scrape` 只保留三段顺序区块：新建与检查（1）、定时同步（2，管理员）、任务与进度（3）。刮削预设与资料来源从工作台移出，分别使用独立页 `/presets`、`/crawlers`；页头按钮进入，独立页提供“返回工作台”。本目录记录拆分第一版，宽屏双列与共用标题/切换栏见 [`../next-workbench-layout-v2/`](../next-workbench-layout-v2/)。

## 覆盖范围

- 新建与检查：源路径、指定文件清单、预设、智能增量、路径检查、确认提交；不改变后端扫描与调度。
- 定时同步：沿用 `/api/auto-scrape-schedules` 的列表、保存、启停、立即运行、删除与运行记录。
- 任务与进度：任务列表、状态筛选、搜索、分页、逐张图片进度、失败原因、重试、取消、清理。
- 刮削预设独立页：保留可视化表单、完整 YAML、未知字段与敏感字段脱敏、服务端校验和保存/删除。
- 资料来源独立页：保留内置/自定义爬虫、源码编辑、测试、停用/恢复与删除，仅管理员可维护。
- 兼容：`#/presets`、`#/crawler-config`、`#/scrape?tab=presets|crawlers` 跳转到独立页；`#/auto-scrape`、`#/scrape?tab=automation` 仍定位到定时同步区块；`#/scrape?tab=tasks` 仍定位任务与进度。

## 截图

隔离预览数据（60 部合成影片、1 条失败任务、默认预设），桌面 1440×900 与窄屏 390×844。

| 画面 | 桌面 | 窄屏 |
| --- | --- | --- |
| 工作台 · 新建与检查（页头独立入口） | [桌面](desktop-01-workbench-new.png) | [窄屏](mobile-01-workbench-new.png) |
| 工作台 · 路径检查 | [桌面](desktop-02-workbench-check.png) | [窄屏](mobile-02-workbench-check.png) |
| 刮削预设独立页 | [桌面](desktop-03-presets.png) | [窄屏](mobile-03-presets.png) |
| 资料来源独立页 | [桌面](desktop-04-sources.png) | [窄屏](mobile-04-sources.png) |
| 工作台 · 定时同步保存 | [桌面](desktop-05-workbench-schedule.png) | [窄屏](mobile-05-workbench-schedule.png) |
| 工作台 · 任务与进度 | [桌面](desktop-06-workbench-tasks.png) | [窄屏](mobile-06-workbench-tasks.png) |

## 复现

```sh
npm --prefix frontend ci
npm --prefix frontend run typecheck
npm --prefix frontend test
npm --prefix frontend run build
PYTHON="$(python -c 'import sys;sys.stdout.write(sys.executable)')" PYTHONUTF8=1 \
  node tests/next_workbench_split_browser.cjs
PYTHON="$(python -c 'import sys;sys.stdout.write(sys.executable)')" PYTHONUTF8=1 \
  node tests/next_switch_browser.cjs
```

截图使用 `scripts/next_preview.py` 的隔离数据，管理员 `preview-admin` / 操作员 `preview`，密码 `javsp-local-preview`：

```sh
PYTHON="$(python -c 'import sys;sys.stdout.write(sys.executable)')" PYTHONUTF8=1 \
  NEXT_WORKBENCH_SPLIT_SCREENSHOTS=docs/previews/next-workbench-split \
  node tests/next_workbench_split_browser.cjs
```

## 验证结果

- `npm --prefix frontend run typecheck`：通过。
- `npm --prefix frontend test`：16 项通过。
- `npm --prefix frontend run build`：通过。
- `tests/next_workbench_split_browser.cjs`：桌面与窄屏通过，覆盖三分区顺序、页头独立入口、返回工作台与浏览器回退、`#presets`/`#crawler-config`/`#auto-scrape`/`#scrape`/`#tasks` 及带斜杠深链、路径检查、定时保存、任务进度和操作员权限。
- 回归：`tests/next_switch_browser.cjs`、`tests/next_preset_editor_browser.cjs`、`tests/next_preview_browser.cjs` 桌面与窄屏全部通过。
