# 插件 ZIP 并发修复与真实后端安装 E2E

## 基线、分支与范围

- 基线：`main` `b3a0da02d8af83259b8b811eb7bb0ddd3bd60005`。
- 分支：`fix/plugin-install-concurrency-e2e`。
- 未部署生产；未访问真实插件市场；未新增第三方依赖。

## 并发修复

`POST /api/sakura/plugins/install/preflight` 与 `POST /api/sakura/plugins/install/confirm`
过去在 `async def` 路由里同步解包、校验和写文件，会阻塞事件循环。现在只保留
`await` 文件读取/JSON 读取，把 `SakuraInstaller.preflight(payload)` 与
`SakuraInstaller.confirm(token)` 经 `run_in_threadpool` 放入线程池，与市场预检一致。

保持不变：

- 一次性 token、`TOKEN_TTL` 过期、`token_invalid`/`token_expired` 错误码。
- `_LOCK` 串行化预检与确认；并发使用同一 token 时只有一个确认成功。
- 暂存目录、`_install_tree` 的候选/备份目录与回滚语义。
- 普通账号 `403`、未登录 `401`、上传缺失、ZIP 安全和兼容性错误码。

测试夹具：

- `tests/test_sakura_install.py` 新增慢 ZIP（`_open_archive` 延迟 0.6s）和慢磁盘
  （`_verify_package` 延迟 0.6s）夹具，安装请求进行中读取
  `GET /api/sakura/plugins` 必须小于 0.5s 且安装任务仍未完成。
- 并发确认同一 token：一个 `200`，另一个 `404 token_invalid`。
- 临时切回同步调用进行反向验证：两个慢请求测试均失败（读取请求被阻塞，安装任务已提前完成），
  随后恢复线程池实现。

## 真实后端 E2E

新增 `tests/next_plugin_install_real_backend_browser.cjs`：

- 合成市场 HTTP 服务：`index.json`、根目录 ZIP 包、正确 SHA-256；另提供一个
  SHA 初始错误的条目，用于失败恢复。
- 启动隔离的 `scripts/next_preview.py`（`--empty --plugins` + 临时数据目录 + 环境
  `JAVSP_SAKURA_MARKET_INDEX_URL` 指向本地合成市场）。
- 浏览器不拦截任何插件 API，所有预检、确认、刷新和市场请求都到真实 FastAPI 路由。
- 场景：
  1. 桌面拖入 ZIP → 预检 → 确认 → 刷新后版本 `v1.0.0`，配置全为 `false`（默认停用）。
  2. 手机（390×844）点选 ZIP → 预检 → 确认 → 刷新后同样安装且默认停用。
  3. 市场更新 `example_settings` `v1.2.0 → v1.3.0`：刷新后版本更新，`ranking` 保持启用，
     `label`/`limit`/敏感值占位与 4 个设置字段保留；市场新装 `market_zip_demo v2.0.0`
     刷新后默认停用。
  4. 普通账号 `preview` 进入插件页显示「权限不足」，直接调用预检/确认均为 `403 forbidden`；
     损坏 ZIP 显示「插件包不是有效的 ZIP」并可重试；错误 SHA 显示
     「插件包 SHA-256 校验失败」，暂存目录为空，刷新市场索引后重试预检/确认成功。
  5. 额外：真实后端上并发确认同一 token，状态码为 `200` 与 `404` 各一个。
- 截图每次断言页面 `scrollWidth` 等于桌面 1440 或手机 390，无横向溢出。

运行：

```sh
cd frontend && npm run build
cd ..
node tests/next_plugin_install_real_backend_browser.cjs
```

截图（9 张）：`docs/previews/plugin-install-e2e/`

| 文件 | 场景 |
| --- | --- |
| `desktop-zip-review.png` | 桌面拖入 ZIP 预检 |
| `desktop-zip-installed.png` | 刷新后新版本、默认停用 |
| `mobile-zip-review.png` | 手机点选 ZIP 预检 |
| `mobile-zip-installed.png` | 手机刷新后安装结果 |
| `desktop-market-before.png` | 市场更新前与已安装版本 |
| `desktop-market-installed.png` | 市场更新/安装后刷新 |
| `desktop-bad-zip.png` | 损坏 ZIP 错误与重试 |
| `desktop-market-bad-sha.png` | 错误 SHA 与重试 |
| `desktop-operator-forbidden.png` | 普通账号权限不足 |

## 验证结果

| 检查 | 命令 | 结果 |
| --- | --- | --- |
| 后端安装/并发 | `python -m pytest tests/test_sakura_install.py -q` | 32 passed |
| 市场/插件 API | `python -m pytest tests/test_sakura_market.py tests/test_sakura_plugin_api.py tests/test_sakura_plugins.py -q` | 37 passed, 4 skipped |
| 前端类型 | `cd frontend && npm run typecheck` | 通过 |
| 前端单测 | `cd frontend && npm test` | 59 passed |
| 前端构建 | `cd frontend && npm run build` | 通过 |
| 真实后端浏览器 | `node tests/next_plugin_install_real_backend_browser.cjs` | 通过（桌面 + 手机 390×844） |

## 未验证与限制

- 当前主机没有 Docker（`docker: command not found`），未构建或运行 Docker 镜像；未验证
  同 SHA 镜像在 Linux/Docker 的实际运行。
- 真实后端 E2E 在 Windows 本地 `uvicorn` + 隔离临时数据目录运行，不是容器隔离。
- Linux 内核隔离路径未实际运行；Windows 预览夹具在 `scripts/next_preview.py --plugins`
  下跳过平台隔离和系统兼容性检查，仅用于本地测试，生产 `_system_reason` 未改动。
- 手机场景为 Playwright 390×844 视口，未使用实体手机。
- 未连接真实 SakuraMedia 市场或仓库；市场索引、ZIP、SHA 均为本项目合成数据。
