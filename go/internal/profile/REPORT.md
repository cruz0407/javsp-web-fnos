# 阶段A·B4b 交付报告：用户 Profile / Community Session（item 189）

- 分支：`cruz0407/189-b4b`（基线 `cruz0407/189-go-dev@b855e533`）
- 只新增：`go/internal/profile/`（4 条路由 + 测试）；未改 `wire/main/contracts/httpsrv/tasks/sidecar` 等任何既有包。
- 验证：`cd go && go test -count=1 ./...` 全绿；`go vet ./...` 无输出；`GOOS=linux CGO_ENABLED=0 go build ./...` 通过；`gofmt -l internal/profile` 无输出。

## 1. 路由（4 条，AuthUser，冻结表逐条对齐）

| 方法 | 路径 | 处理器 | 行为 |
|---|---|---|---|
| GET | `/api/profile` | `handleGetProfile` | 读取当前账号 profile（缺省时惰性生成 `comment_token`/匿名 display_name/avatar_id 并落盘）；`Cache-Control: no-store` |
| PUT | `/api/profile` | `handleSaveProfile` | `display_name`(1..32, trim 后非空且无控制字符) + `avatar_id`(默认 "")；忽略 `role/comment_token` 等额外字段；头像必须来自 `web/assets/avatar-catalog.json`；`no-store` |
| PUT | `/api/profile/community` | `handleSaveCommunity` | 校验 `comment_token ^[A-Za-z0-9_-]{40,100}$`、`comment_username`(1..24)、`display_name == <comment_username>#[A-Z0-9]{4}`、头像库；写 `comment_token/display_name/avatar_id/comment_username` 且 `identity_ready=true`；不存 `pin` 等任何额外字段；`no-store` |
| DELETE | `/api/profile/community` | `handleClearCommunity` | 仅清当前账号：轮换 `comment_token`、`identity_ready=false`、重置匿名 `display_name`（不含 `#`），保留 `comment_username` 作为登录提示；不影响其他账号；`no-store` |

> 任务描述写作“community GET/PUT/DELETE”，但冻结路由表（`httpsrv/routes_table.go` 与 Python `server.py`）只有 **GET/PUT `/api/profile` + PUT/DELETE `/api/profile/community`** 共 4 条，无 `GET /api/profile/community`；本包按冻结表实现 4 条（全量 231 对齐）。

## 2. Python 行为对齐（`storage.user_profile` + `server.py`）

- 数据文件：`data/users.json`（与 A1 `httpsrv.FileUserStore` 同一文件）；按账号查找、保留未提及字段（`password/user_id/auth_version/role/...`）；有序 JSON（`contracts/pyjson`）+ `sidecar.WriteFileAtomic` 原子写，UTF-8 不转义、indent=2、无尾随换行（等价 `storage._write_json`）。
- 缺省值：`comment_token = secrets.token_urlsafe(32)`（32 随机字节 base64url 无填充，43 字符）；`display_name = "匿名用户-" + secrets.token_hex(3).upper()`；`avatar_id = ""`；`identity_ready` 缺省 false、`comment_username` 缺省 ""。
- 返回字段顺序：`username, display_name, avatar_id, comment_token, identity_ready, comment_username`（`httpsrv.OrderedMap`）。
- 用户文件不存在/空时按 `ensure_seed_data` 生成 `admin/admin`（`httpsrv.HashPassword`，240k PBKDF2），与 A4 登录一致。
- `PUT /api/profile` 显式错误文案：`请填写有效的用户名`、`请从头像库选择头像`；`PUT /api/profile/community`：`评论身份无效`、`请从头像库选择头像`、缺失/非法字段 `请求参数无效：<field>`（Pydantic 422 → Go 422 单一 detail；不返回 FastAPI 详情数组）。
- 头像目录：懒加载 `Deps.WebDir/assets/avatar-catalog.json` 的 `id` 集合（或 `AvatarCatalogPath`/`AvatarIDs` 覆盖），与 `/api/avatars/{id}` 同源；目录缺失/格式错时按空集合拒绝非空头像（422）。
- 并发：包内 `Service.mu` 串行化 `users.json` 读-改-写，避免同账号并发 PUT 丢失更新。

## 3. Wiring 指引

```go
app.Profile = profile.RegisterRoutes(outer, profile.Deps{
    DataDir: app.Options.DataDir,
    WebDir:  app.Options.WebDir,
    Guard:   app.guard, // frozen AuthUser
    CurrentUser: func(r *http.Request) (string, error) {
        user, herr := app.Server.CurrentUser(r) // 冻结表 user；admin/operator 均可
        if herr != nil { return "", herr }
        return user.Username, nil
    },
})
```

`profile.Service.Routes()` 暴露 4 条 `{Method,Pattern,FrozenPath,Auth}` 供 wiring/自检。未命中路由仍回落 `httpsrv` 501 stub。

## 4. 测试证据（`profile_test.go`）

| 测试 | 覆盖 |
|---|---|
| `TestProfileIdentitySurvivesRenameWithoutLeaking` | GET 首次生成 token ≥40/匿名名/`identity_ready=false`/`no-store`；PUT 忽略 `role/comment_token` 伪造、保留 token；bob 不复用；账号改名（模拟 users.json username 变更）后私有 identity 仍随行保留 |
| `TestProfileValidationAndAuthentication` | 匿名 401；空白/控制字符/超长/缺字段/非法头像/越权路径头像全部 422 + 准确中文；合法 PUT trim 并落盘 avatar |
| `TestCommunitySessionSelfOnlyAndClearing` | 匿名 401；PUT 200 + `no-store` + `identity_ready=true`；`pin` 不落盘；bob 隔离；伪造 display_name/token/avatar 422 + 文案；DELETE 轮换 token、清匿名名不含 `#`、保留 `comment_username`、不影响 bob |
| `TestRoutesAndGuardCoverFrozenTable` | 4 条路由 method/frozen path/auth 对齐冻结表；Guard 收到 `GET /api/profile`；GET 成功 |

## 5. 已知限制 / 说明

1. 与 `httpsrv.FileUserStore` 共享 `users.json` 但各自持有进程内锁；跨服务并发写（如登录/改密与 profile PUT 同时发生）由 `sidecar.WriteFileAtomic` 的原子 rename 保证文件不撕裂，但极端并发下仍可能后写覆盖先写（Python 侧为同一 `storage._lock` 单锁）。建议 coordinator 若需严格串行可让登录/用户管理与 profile 共用存储或仅在管理员/单写者场景使用。
2. `CurrentUser` 缺失时默认 `admin` 仅用于包内独立测试；真实 wiring 必须注入 `httpsrv.Server.CurrentUser` 适配器（guard 已先做 AuthUser 校验）。
3. 用户不存在时按 Python 未捕获 `ValueError` 语义返回 500 `用户不存在`（正常鉴权路径不会出现）。
4. Pydantic 422 详情数组在 Go 响应中折叠为 `{"detail":"..."}` 中文单字符串（状态码与显式业务文案保持一致）。