# `/next` 工作台宽屏双列与共用标题/切换栏

工作台、刮削预设、资料来源共用同一个稳定标题「整理与刮削」和同一条切换栏；点击「工作台」「刮削预设」「资料来源」只替换下方内容。路由仍为 `/scrape`、`/presets`、`/crawlers`，`/organize` 深链也使用同一外壳。

## 布局

- 宽屏 `≥1100px`：新建与检查、定时同步并排；任务与进度跨两列紧贴下方。定时同步在右栏内部改为单列，避免窄栏表单拥挤。
- 窄屏与中等宽度：新建与检查、定时同步、任务与进度按顺序单列叠放。
- 操作员仍只能看到「工作台」「刮削预设」，定时同步和资料来源仅管理员可用；`/crawlers` 直达显示权限不足。
- 保留可视化预设编辑、完整 YAML、未知字段、服务端校验、任务操作与逐张图片进度。

## 路由与深链

- `/scrape`、`/presets`、`/crawlers` 直接访问由服务端 307 跳转到 HashRouter 对应地址。
- 旧 `#presets`、`#crawler-config`、`#auto-scrape`、`#scrape`、`#tasks` 与 `?tab=presets|crawlers|automation|tasks` 保持可用。
- 侧栏「整理与刮削」在四个路由上保持高亮。

## 截图

隔离预览数据（60 部合成影片、1 条失败任务、默认预设），桌面 1440×900 与窄屏 390×844。

| 画面 | 桌面 | 窄屏 |
| --- | --- | --- |
| 工作台 · 宽屏双列 / 窄屏单列 | [桌面](desktop-01-workbench-layout.png) | [窄屏](mobile-01-workbench-layout.png) |
| 工作台 · 路径检查 | [桌面](desktop-02-workbench-check.png) | [窄屏](mobile-02-workbench-check.png) |
| 刮削预设 · 共用标题与切换栏 | [桌面](desktop-03-presets.png) | [窄屏](mobile-03-presets.png) |
| 资料来源 · 共用标题与切换栏 | [桌面](desktop-04-sources.png) | [窄屏](mobile-04-sources.png) |
| 工作台 · 定时同步保存 | [桌面](desktop-05-workbench-schedule.png) | [窄屏](mobile-05-workbench-schedule.png) |
| 工作台 · 任务与进度全宽 | [桌面](desktop-06-workbench-tasks.png) | [窄屏](mobile-06-workbench-tasks.png) |

## 复现

```sh
npm --prefix frontend ci
npm --prefix frontend run typecheck
npm --prefix frontend test
npm --prefix frontend run build
PYTHON="$(python -c 'import sys;sys.stdout.write(sys.executable)')" PYTHONUTF8=1 \
  NEXT_WORKBENCH_LAYOUT_SCREENSHOTS=docs/previews/next-workbench-layout-v2 \
  node tests/next_workbench_split_browser.cjs
```

截图使用 `scripts/next_preview.py` 的隔离数据，管理员 `preview-admin` / 操作员 `preview`，密码 `javsp-local-preview`。

## 验证结果

- `npm --prefix frontend run typecheck`：通过。
- `npm --prefix frontend test`：通过。
- `npm --prefix frontend run build`：通过。
- `tests/next_workbench_split_browser.cjs`：桌面 1440×900 与窄屏 390×844 通过；断言宽屏双列、任务全宽、窄屏单列顺序、标题/切换栏跨路由保持挂载、切换与深链、路径检查、定时保存、任务进度与操作员权限。
- 回归：`tests/next_switch_browser.cjs`、`tests/next_preset_editor_browser.cjs`、`tests/next_preview_browser.cjs` 桌面与窄屏全部通过。
