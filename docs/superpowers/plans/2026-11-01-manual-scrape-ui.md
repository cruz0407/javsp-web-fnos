# 手动刮削面板 UI 优化 + 账号级路径记忆 实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 重做「手动刮削 → 浏览容器路径」对话框与路径选择区，并把上次浏览位置按账号存到服务端。

**Architecture:** 服务端新增 `javsp_web/path_history.py`（按 username/key 的 JSON 存储）+ FastAPI 路由；`javsp_web/path_browse.py` 负责目录枚举（含 size/mtime），server 直接委托。前端复用现有 `path-browser-dialog` 结构重写渲染逻辑（面包屑/搜索/最近/键盘），并重排手动刮削面板的路径行。

**Tech Stack:** Python 3.12 / FastAPI / unittest；原生 HTML + JS + CSS（无构建步骤）。

**Spec:** `docs/superpowers/specs/2026-11-01-manual-scrape-ui-design.md`

## Global Constraints
- 所有新 API 必须 `Depends(current_user)`；按 username 隔离数据。
- 存储文件 `data/path-history.json` 权限 0600，写入用临时文件 + `os.replace`。
- key 白名单：`scrape`、`schedule`、`preset-output`。
- recent 去重、最多 5 条；last 与 recent[0] 保持一致。
- 前端不引入框架/构建；沿用现有 CSS 变量与 `.button`/`.icon-button` 等类。
- 不改刮削/整理业务逻辑。

## Review Focus
- 未登录访问 `/api/path-history` 必须 401，不能泄露其他账号路径。
- 存储文件损坏/权限异常时，读历史降级为空，不影响刮削（接口 200）。
- 浏览路径越界（`../`、绝对路径逃逸 `/`）必须拒绝（400）。
- 搜索过滤对大小写与中文均可用；空目录给出可理解提示而不是空白。
- 客户端传入非法 key 必须 400，不能写入任意数据。

---

### Task 1: 服务端路径历史模块

**Files:**
- Create: `javsp_web/path_history.py`
- Test: `tests/test_path_history.py`

**Interfaces:**
- Consumes: `javsp_web.storage.DATA_DIR`
- Produces: `ALLOWED_KEYS: tuple[str,...]`；`history_path() -> Path`；`load_history(username: str) -> dict[str, dict]`；`record_path(username: str, key: str, path: str) -> dict`；`HistoryError(ValueError)`

- [ ] **Step 1: 写失败测试**（记录/去重/上限/多账号隔离/非法 key/文件损坏降级）
- [ ] **Step 2: 运行测试确认失败**
- [ ] **Step 3: 实现 `path_history.py`**
- [ ] **Step 4: 运行测试通过**
- [ ] **Step 5: 提交**

### Task 2: 浏览目录枚举模块 + browse API 扩展

**Files:**
- Create: `javsp_web/path_browse.py`
- Modify: `javsp_web/server.py`（`browse_path` 委托给新模块，条目加 size/mtime）
- Test: `tests/test_path_browse.py`

**Interfaces:**
- Consumes: `VIDEO_EXTENSIONS`（由 server 传入或模块内定义同列表）
- Produces: `browse_directory(root: Path, requested: str, video_extensions: set[str]) -> dict`，返回 `{"path","parent","entries":[{"name","path","kind","size","mtime"}]}`；`PathBrowseError(RuntimeError)`（消息直接给用户）

- [ ] **Step 1: 写失败测试**（目录/视频条目、size/mtime 存在、越界 ../ 拒绝、不存在目录报错）
- [ ] **Step 2: 运行测试确认失败**
- [ ] **Step 3: 实现模块并让 server.browse_path 调用它**
- [ ] **Step 4: 运行测试通过**
- [ ] **Step 5: 提交**

### Task 3: path-history API 路由

**Files:**
- Create: `javsp_web/path_history_api.py`
- Modify: `javsp_web/server.py`（`app.include_router(path_history_router)`）
- Test: `tests/test_path_history_api.py`

**Interfaces:**
- Produces: `GET /api/path-history` → `{"histories": {...}}`；`PUT /api/path-history` body `{"key","path"}` → `{"key","last","recent"}`

- [ ] **Step 1: 写失败测试**（未登录 401、GET 返回结构、PUT 保存并回读、非法 key 400）
- [ ] **Step 2: 运行测试确认失败**
- [ ] **Step 3: 实现 router 并注册**
- [ ] **Step 4: 运行测试通过**
- [ ] **Step 5: 提交**

### Task 4: 前端浏览对话框重写

**Files:**
- Modify: `javsp_web/web/index.html`（对话框结构：面包屑、搜索、最近 chips、列表容器、底部当前路径）
- Modify: `javsp_web/web/assets/app.js`（`renderDockerPathBrowser`、`loadDockerPathBrowser`、`openDockerPathBrowser`、新增 `loadPathHistory`/`savePathHistory`/键盘处理/面包屑/过滤）
- Modify: `javsp_web/web/assets/overrides.css`（对话框尺寸、面包屑、搜索、chips、行、图标、骨架）
- Test: `tests/test_ui_scrape_panel.py`（静态断言：新元素 id 存在、app.js 含关键函数与事件绑定）

- [ ] **Step 1: 写静态失败测试**（要求 `path-browser-breadcrumb`、`path-browser-search`、`path-browser-recent`、`path-browser-path-input`、`app.js` 中 `savePathHistory`/`pathHistory`/`keydown`）
- [ ] **Step 2: 运行测试确认失败**
- [ ] **Step 3: 改 index.html 结构 + overrides.css 样式**
- [ ] **Step 4: 改 app.js 渲染与交互，运行静态测试通过**
- [ ] **Step 5: 提交**

### Task 5: 手动刮削面板路径区重构

**Files:**
- Modify: `javsp_web/web/index.html`（路径标签区：输入框 + 浏览按钮 + 最近 chips 容器 + 清空）
- Modify: `javsp_web/web/assets/app.js`（渲染最近 chips、点击 chips 填路径、浏览按钮打开对话框时带当前值）
- Modify: `javsp_web/web/assets/overrides.css`

- [ ] **Step 1: 静态测试断言 chips 容器与按钮存在**
- [ ] **Step 2: 实现结构/样式/JS**
- [ ] **Step 3: 测试通过并提交**

### Task 6: 项目内 UI skill

**Files:**
- Create: `docs/skills/javsp-web-ui/SKILL.md`（或通过 create_skill 落到 DSH skills 目录并同步仓库）

- [ ] **Step 1: 用 create_skill 创建 `javsp-web-ui`**（设计 token、组件模式、改动检查清单）
- [ ] **Step 2: 把内容同步进仓库 `docs/skills/javsp-web-ui.md` 并提交**

### Task 7: 构建、部署、真机验证

- [ ] **Step 1: 跑全部相关单测**：`.venv/bin/python -m unittest tests.test_path_history tests.test_path_browse tests.test_path_history_api tests.test_ui_scrape_panel -v`
- [ ] **Step 2: commit + push，等 GitHub Actions 构建成功**
- [ ] **Step 3: `update-fnos.sh` 拉镜像、重新部署**
- [ ] **Step 4: 验证首页/`/fnos-bridge` HTTP 200，页面含新元素；`/api/path-history` 未登录返回 401**
