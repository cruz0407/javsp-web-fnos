# `/next` 分类、下载、AI、设置、飞牛同步与刮削整合

> 2026-12-05 调整：`/next` 系统设置已移除“维护”标签；下方设置截图保留当时的界面记录。软件更新改在经典版 `#settings`，全局 `config.yml` 编辑界面已移除。

## 路由与导航

`frontend/src/main.tsx` 将两条迁移 lane 接入现有 HashRouter。所有页面沿用同源会话，权限由 `user.role === 'admin'` 决定。

| 页面 | 路由 | 权限 | 导航位置 |
| --- | --- | --- | --- |
| 下载管理 | `/next#/downloads` | 已登录 | 侧栏、窄屏抽屉、底部导航 |
| AI 助手 | `/next#/ai-scrape` | 管理员 | 侧栏、窄屏抽屉 |
| 系统设置 | `/next#/settings` | 管理员 | 侧栏、窄屏抽屉 |
| 飞牛同步 | `/next#/fnos-bridge` | 已登录，管理操作按管理员显示 | 侧栏、窄屏抽屉 |
| 刮削 | `/next#/scrape` | 已登录，管理操作按管理员显示 | 侧栏、窄屏抽屉 |

影片库、发现、排行榜、订阅、图搜、整理、任务详情和影片详情保持原路由。窄屏底部导航为影片库、发现、排行榜、整理、下载管理五项；完整导航在侧栏或抽屉。操作员看不到 AI 助手与系统设置入口，直达时页面显示权限不足。整理页的飞牛同步卡改为 React 路由链接。

## 验证

在最终提交上执行：

```sh
npm --prefix frontend run typecheck
npm --prefix frontend test
npm --prefix frontend run build
node tests/next_preview_browser.cjs
node tests/next_fnos_scrape_browser.cjs
node frontend/tests/download-ai-settings/browser.mjs
```

三个浏览器用例均通过桌面 1440×900 与窄屏 390×844：瀑布流续载、分类切换、发现页、任务与详情、图搜，下载筛选与失败恢复，AI 增量回复与中断，设置写入，飞牛同步与刮削，以及整合后的路由、权限和导航。

本机没有 `docker` 命令和 WSL，同 SHA Docker 验证由 GitHub Actions 的 `Docker (fnos bridge)` 工作流完成。main 推送后在 linux/amd64 上构建镜像，在容器内运行 `/next` 与经典 UI Playwright、兼容 API 测试及升级/回滚演练，记录镜像大小并推送 GHCR。工作流同时构建 `sakura-compat` 目标。

本地复现构建与运行命令：

```sh
REV=$(git rev-parse HEAD)
docker build --label "org.opencontainers.image.revision=$REV" \
  --build-arg JAVSP_WEB_RELEASE_COMMIT="$REV" -t javsp-web-fnos:"$REV" .
docker run --rm --publish 18097:8090 \
  --env JAVSP_FNOS_BRIDGE_ENABLED=0 --env JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE=0 \
  javsp-web-fnos:"$REV"
```

真实 NAS、下载器、飞牛影视和外部 AI 服务仍未在隔离预览中接入。

## 隔离预览

```sh
npm --prefix frontend ci
npm --prefix frontend run build
python scripts/next_preview.py --port 18098
```

操作员账号 `preview`，管理员账号 `preview-admin`，密码均为 `javsp-local-preview`。预览使用临时 SQLite、合成影片和隔离的飞牛同步数据库。

| 画面 | 1440×900 | 390×844 |
| --- | --- | --- |
| 下载管理 | [桌面](desktop-downloads.png) | [窄屏](mobile-downloads.png) |
| 刮削 | [桌面](desktop-scrape.png) | [窄屏](mobile-scrape.png) |
| 飞牛同步 | [桌面](desktop-fnos-bridge.png) | [窄屏](mobile-fnos-bridge.png) |
| 系统设置 | [桌面](desktop-settings.png) | [窄屏](mobile-settings.png) |
| AI 助手 | [桌面](desktop-assistant.png) | [窄屏](mobile-assistant.png) |

```sh
PYTHON="$(python -c 'import sys;sys.stdout.write(sys.executable)')" PYTHONUTF8=1 \
  NEXT_SCREENSHOTS=docs/previews/next-integration \
  NEXT_SCREENSHOT_PAGES=downloads,scrape,fnos-bridge,settings,assistant \
  node tests/next_preview_browser.cjs
```
