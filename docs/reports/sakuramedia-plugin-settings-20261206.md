# 系统设置 → SakuraMedia 插件管理

## 基线与分支

- 基线：`main` `944637b8025d2f782b880ba2b66ef043fd4db9d1`（已回退插件合并）。
- 安全修复分支：`fix/plugin-config-redaction-v2`。
- 安全修复分支头：`7b79ad5e4b1702f6a3db6de9f84bacf3b0f362cf`。
- 功能提交：`5470134ff3c2969ad57d135649d1968e1b158e11`（已合入 main）。
- 安全修复提交：`5c488186a311f48878fc1fe00c4bd73237ad5b3e`。
- 未部署。

## 实现

- 系统设置新增「插件管理」，仅管理员可见；支持 `?tab=plugins` 和旧式 `?section=plugins` 直达。
- 列表合并挂载目录与 `sakura-plugins.json`：显示插件 ID、名称、版本、能力、已登记状态、兼容/加载诊断、榜单、不支持的扩展和缺少文件。
- 空挂载目录显示挂载路径、配置文件和必需文件 `manifest.json`、`__init__.py`。
- 配置复用 `SakuraHost` 与现有 `sakura-plugins.json`，不改变插件运行语义，不引入市场、上传或运行时安装。
- 能力开关按插件 `register` 声明校验；未声明的能力不能从 `false` 开启。联网权限单独保存。
- 声明 `settings_model` 的插件按 JSON Schema 渲染表单；无字段声明的插件只显示空 JSON 编辑对象。
- 无 `settings_model` 的插件不返回旧 JSON 原文，只返回字段数量与值类型摘要；旧值留在服务端。提交时按合并处理，留空或未填字段保留，只有显式提交的字段更新；`settings_mode: "replace"` 对该类插件返回 `422`。
- `SecretStr`、`writeOnly: true` 或 `format: password` 字段不回传浏览器。留空或省略保留已有值，填写后替换。无法加载的插件隐藏现有设置，保存时按合并方式保留未显示字段。
- 保存使用修订号（配置文件 SHA-256）做并发检查，原子替换写入，Unix 下临时文件权限 `0600`。
- 保留其他插件条目、未显示字段和旧配置。

修改文件：

- `javsp_web/sakura_host.py`
- `javsp_web/sakura_worker.py`
- `javsp_web/discovery_api.py`
- `frontend/src/features/settings/Plugins.tsx`
- `frontend/src/pages/Settings.tsx`
- `frontend/src/features/settings/migration.css`
- `scripts/next_preview.py`
- `tests/test_sakura_plugin_api.py`
- `tests/next_plugin_settings_browser.cjs`
- `docs/sakuramedia-plugins.md`

## API

所有端点要求登录管理员；普通账号返回 `403`，未登录返回 `401`。

### `GET /api/sakura/plugins`

返回挂载路径、配置路径、必需文件、当前修订号和插件摘要。

```json
{
  "root": "/app/data/sakura-packages",
  "config_file": "/app/data/sakura-plugins.json",
  "required_files": ["manifest.json", "__init__.py"],
  "revision": "346f9d073303a4dbc35e21202ab8c61d2c2206bc9fcd6aa0e37b6fe26692f9d8",
  "plugins": [
    {
      "id": "example_settings",
      "display_name": "示例设置插件",
      "version": "1.2.0",
      "mounted": true,
      "configured": true,
      "compatible": true,
      "error_code": null,
      "error": null,
      "missing_files": [],
      "config": {"metadata": false, "actor_movies": false, "ranking": true, "network": false},
      "capabilities": {"metadata": false, "actor_movies": false, "ranking": true, "network": true},
      "diagnostics": {
        "boards": [
          {"source": "preview", "board": "weekly", "name": "旧配置来源 · 周榜", "periods": ["all"], "default_period": "all"}
        ],
        "unsupported": [],
        "ignored_jobs": 0,
        "python_version": "3.12.10",
        "settings_errors": []
      }
    }
  ]
}
```

不兼容插件返回 `compatible: false` 和固定分类原因，例如 `Host API 版本不匹配（需要 18）`。缺少文件的插件同时返回 `missing_files`。配置中存在但目录不存在的条目返回 `mounted: false` 和 `插件目录不存在`。

### `GET /api/sakura/plugins/{plugin_id}`

在列表字段之外返回完整 manifest、当前设置、JSON Schema、敏感字段和修订号。

```json
{
  "id": "example_settings",
  "revision": "346f9d073303a4dbc35e21202ab8c61d2c2206bc9fcd6aa0e37b6fe26692f9d8",
  "settings": {"label": "Legacy", "limit": 7, "legacy": "keep"},
  "settings_hidden": false,
  "settings_summary": {"field_count": 4, "types": {"string": 3, "integer": 1}},
  "sensitive": ["api_key"],
  "sensitive_set": ["api_key"],
  "settings_schema": {
    "type": "object",
    "properties": {
      "label": {"type": "string", "title": "Label", "default": "Default"},
      "limit": {"type": "integer", "title": "Limit", "default": 3},
      "mode": {"type": "string", "title": "Mode", "default": "fast", "enum": ["fast", "full"]},
      "api_key": {"title": "Api Key", "x-sensitive": true, "anyOf": [{"type": "string", "format": "password", "writeOnly": true}, {"type": "null"}]}
    }
  },
  "settings_errors": []
}
```

`api_key` 不出现在 `settings` 中；`sensitive_set` 只说明已保存该字段。插件无法加载或目录缺失时 `settings_hidden: true`，不返回现有设置值。

无 `settings_model` 的插件不返回旧 JSON 原文：

```json
{
  "id": "example_json",
  "settings": {},
  "settings_hidden": true,
  "settings_summary": {"field_count": 3, "types": {"string": 3}},
  "settings_schema": null,
  "sensitive": [],
  "sensitive_set": []
}
```

响应中的 `settings_summary` 只包含字段数量和类型计数，不包含字段名或值。

### `PUT /api/sakura/plugins/{plugin_id}`

保存体：

```json
{
  "revision": "346f9d073303a4dbc35e21202ab8c61d2c2206bc9fcd6aa0e37b6fe26692f9d8",
  "metadata": false,
  "ranking": true,
  "actor_movies": false,
  "network": true,
  "settings": {
    "label": "浏览器来源",
    "limit": 9,
    "mode": "full",
    "api_key": "browser-secret-value"
  },
  "settings_mode": "merge"
}
```

- `settings_mode: "merge"`：合并现有设置，保留未提交字段；适合有字段声明的表单和无字段声明插件的 JSON 编辑器。
- `settings_mode: "replace"`：仅用于有字段声明且 schema 可用的插件；无 `settings_model` 的插件会返回 `422`，避免清空未编辑字段。
- 敏感字段省略或传空字符串时保留旧值；传非空值替换。无字段声明插件的现有值不在读取响应中出现，显式提交字段后按合并保存。
- 未声明能力不能开启；字段类型、枚举和插件自定义模型由插件 `settings_model` 校验。
- 修订号不一致返回 `409`，提示刷新后重试。

成功响应：

```json
{
  "ok": true,
  "plugin_id": "example_settings",
  "revision": "0d5b8a70d8a8f9f7f0b1d6a9c4b0c6a61f2b8e2a9d1d4a8c2b5e6f7a8b9c0d1e",
  "config": {"metadata": false, "actor_movies": false, "ranking": true, "network": true}
}
```

保存写入同一 `sakura-plugins.json`；下一次插件调用读取新配置，无需重启宿主。

## 验证

### 后端

```text
python -m pytest -q tests/test_sakura_plugin_api.py tests/test_sakura_plugins.py tests/test_sakura_artwork.py tests/test_discovery_subscriptions.py tests/test_core_pipeline.py
42 passed, 4 skipped, 16 subtests passed
```

覆盖：

- 空挂载目录提示路径和必需文件。
- 兼容/不兼容插件、缺少文件、配置存在但目录缺失。
- 保存后刷新回读，下一次 `describe` 使用新设置（榜单来源名改变）。
- 普通账号 `403`、匿名 `401`。
- 敏感字段不回传；留空保留；显式替换。
- 其他插件条目、未显示设置字段保留。
- 字段类型错误、未声明能力、非法插件 ID、无字段插件的 JSON 对象合并。
- 带测试令牌的无字段插件：列表/详情/保存/刷新响应均不含令牌或旧 JSON 值；留空保存保留令牌与普通字段；显式更新令牌后下一次 `describe` 生效；`replace` 被拒绝。
- 过期修订号 `409`。

4 个跳过项为 Linux 地址空间/文件系统隔离测试，当前 Windows 工作区无法执行。

### 前端

```text
cd frontend && npm run typecheck   # 通过
cd frontend && npm run build       # 通过
cd frontend && npm test            # 54 passed
```

### 浏览器

```text
node tests/next_plugin_settings_browser.cjs
node tests/next_preview_browser.cjs
```

插件管理用例覆盖桌面 `1440×900`、手机 `390×844` 和管理员/普通账号：

- 旧式 `?section=plugins` 与 `?tab=plugins` 直达。
- 兼容、不兼容、缺少文件、目录缺失诊断。
- 表单字段、敏感值占位、能力开关禁用/启用。
- 保存后读取真实 `sakura-plugins.json` 校验敏感值、旧字段和其他插件条目。
- 刷新后敏感值仍不回传，普通账号 API `403` 且页面显示权限不足。
- 每次截图前断言页面无横向溢出。

`next_preview_browser.cjs` 桌面/手机回归通过。

## 截图

- `docs/previews/next-plugin-settings/desktop-plugin-list.png`
- `docs/previews/next-plugin-settings/desktop-plugin-editor.png`
- `docs/previews/next-plugin-settings/desktop-plugin-saved.png`
- `docs/previews/next-plugin-settings/mobile-plugin-list.png`
- `docs/previews/next-plugin-settings/mobile-plugin-editor.png`
- `docs/previews/next-plugin-settings/mobile-plugin-saved.png`

## Docker 与未验证项

当前工作区没有 Docker CLI（`docker: command not found`），未构建镜像。功能提交对应建议镜像标签：

```text
javsp-web-fnos:fix-plugin-config-redaction-5c48818
```

构建命令：

```text
docker build \
  --build-arg JAVSP_WEB_RELEASE_COMMIT=5c488186a311f48878fc1fe00c4bd73237ad5b3e \
  -t javsp-web-fnos:fix-plugin-config-redaction-5c48818 .
```

未验证：

- Docker 镜像构建与容器内运行（无 Docker）。
- Linux Landlock/seccomp 插件子进程路径（Windows 本地用测试补丁跳过隔离；相关 4 个 Linux 测试跳过）。
- 真实第三方市场插件包（仅合成夹具，未下载 `sakuramedia_javranking` 等）。
- 真实 NAS 挂载权限、容器 UID/GID 与 `0600` 文件所有权。
- 部署。
