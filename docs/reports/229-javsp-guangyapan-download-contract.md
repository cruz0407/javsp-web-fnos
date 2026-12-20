# 229 · 磁链下载联动接口契约（JavSP 调度 / 光鸭只负责下载）

- 性质：第二批独立候选（基于 JavSP `3911c8dc` + 光鸭 `cruz0407/guangyapan-fnos@81926730`）。仅本地实现与隔离联调；未推送、未合并、未触发真实云任务/真实下载。
- 边界：**JavSP 是唯一入口与调度方**；光鸭不包含任何 JavSP/刮削/预设/NFO 业务逻辑，只提供通用的"磁链/云端离线 + 本地下载作业"接口与持久化状态。JavSP 不调用光鸭云端 API、不复制下载器。

## 1. 角色与流程

```
用户在 JavSP 粘贴磁链
  → JavSP 生成幂等键 → POST 光鸭 /api/integration/jobs（X-Integration-Token）
  → 光鸭：解析磁链 → 云端离线(create_task) → 云完成 → 自动本地下载到 <target_dir>/<jobId>/
  → 光鸭校验落盘（存在/大小/无 .aria2/稳定窗）→ local_done + 已完成文件清单
  → JavSP 轮询自己提交的 jobId（只跟踪本应用提交的任务）
  → local_done 且路径映射通过白名单/无穿越/无符号链接/文件完整
  → JavSP 复用现有 POST /api/tasks 语义（input_files 精确清单，skip_scraped=true，preset_id）
  → 只触发一次精确刮削；后续整理沿用现有预设策略
```

## 2. 光鸭侧新增接口（默认关闭）

- 开关：`config.json` 的 `integration.enabled`（缺省 `false`）。关闭时所有 `/api/integration/*` 返回 `404 {"error":"联动接口未启用"}`。
- 鉴权：仅接受 `X-Integration-Token` 请求头（独立于 Web 密码/Cookie 会话；Web 会话不能访问该前缀，该令牌也不能访问其他 `/api/*`）。
  - 配置 `integration.token_hash`（`pbkdf2_sha256$<salt>$<hex>`，120000 轮）；也支持启动环境变量 `GUANGYAPAN_INTEGRATION_TOKEN`（仅当 `token_hash` 为空时明文常量时间比较）。
  - 令牌不写入日志、不出现在任何响应体。
- 目录白名单：`integration.allowed_roots`（绝对路径列表）。所有 `target_dir` 及作业落地目录必须 realpath 位于某个 root 内，拒绝 `..`、符号链接逃逸、`.guangyapan-incomplete` 内部路径。
- 作业落地隔离：`<target_dir>/<job_id>/`（每作业独立目录）；失败/取消时整个目录移动到 `<target_dir>/.guangyapan-incomplete/<job_id>-<ts>/`（半成品隔离，绝不进入完成清单）。
- 持久化：`<config 同目录>/integration_jobs.json`（0600，原子写+fsync）。重启后对未完成作业继续对账、补建/恢复本地下载、补判 `local_done`。

### 2.1 数据模型（公开视图）

```json
{
  "job_id": "gy-<16hex>",
  "idempotency_key": "...",
  "name": "可选显示名",
  "status": "cloud_pending|cloud_done|downloading|local_done|failed|cancelled",
  "cloud_task_id": "...",
  "target_dir": "/abs/under/allowed_roots",
  "landing_dir": "/abs/target_dir/gy-....",
  "attempts": 0,
  "last_error": "",
  "can_retry": false,
  "created_at": 1760000000.0,
  "updated_at": 1760000000.0,
  "quarantine_dir": "",
  "progress": {"completed_files": 0, "verified_files": 0, "total_files": 0, "percent": 0},
  "files": [
    {"file_id": "...", "file_name": "ABC-123.mp4", "size": 12345, "path": null, "state": "pending|downloading|verified|failed|quarantined", "verified_size": 0}
  ]
}
```

- `path` 只在 `local_done` 且校验通过的 `verified` 文件上给出（绝对路径、canonical）；其他状态为 `null`。
- 响应/列表中**从不返回磁链原文**（内部为断线重试需要保存，文件权限 0600，不出日志/接口）。

### 2.2 接口列表

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/integration/health` | `{"enabled":true,"version":"1.2.18","allowed_roots_count":N}`，供 JavSP 测试连通性/开关 |
| POST | `/api/integration/jobs` | 创建或复用作业（幂等） |
| GET | `/api/integration/jobs?status=&limit=` | 仅返回作业摘要列表（按 `updated_at` 倒序） |
| GET | `/api/integration/jobs/{job_id}` | 作业详情/进度/完成文件清单 |
| POST | `/api/integration/jobs/{job_id}/retry` | 失败重试（云失败→retry_task；本地失败/重启丢失→重新入队下载） |
| POST | `/api/integration/jobs/{job_id}/cancel` | 取消本地传输并置 `cancelled`，半成品隔离 |

**POST /api/integration/jobs 请求体**

```json
{
  "magnet": "magnet:?xt=urn:btih:...",
  "target_dir": "/abs/under/allowed_roots",
  "selection": {"file_indexes": [0, 2], "file_names": ["ABC-123.mp4"]},
  "idempotency_key": "可选；缺省 = sha256(btih|selection|target_dir)",
  "name": "可选显示名",
  "cloud_parent_id": "",
  "auto_download": true
}
```

- 校验：`magnet` 必须含 `urn:btih:`；`target_dir` 在白名单内；`selection` 可为空=整资源；最多 1000 项。
- 幂等：同 `idempotency_key` 已存在（任意状态）→ 直接返回既有作业（HTTP 200 + `"deduplicated": true`），不重复创建云任务/下载；新作业 HTTP 201。
- 多文件：按 `selection` 传给云端 `fileIndexes`；云完成后以云端实际交付文件清单为准再套用 `selection` 过滤，每个文件分别下载/校验，全部通过才 `local_done`。
- **云完成 ≠ 落盘**：`cloud_done` 仅表示云端有文件；必须本地传输完成且校验通过才是 `local_done`。

**状态机**：`cloud_pending → cloud_done → downloading → local_done`；任一步失败 → `failed`（`can_retry=true`）；取消 → `cancelled`。

**本地完成硬校验**（全部满足才 `verified`）：
1. 路径 `realpath` 仍在作业 `landing_dir` 内，且非符号链接；
2. 文件存在、大小 > 0；云端给出 `size>0` 时必须完全一致；
3. 同目录不存在 `<name>.aria2` 残留；
4. `mtime` 距今 ≥ `integration.stability_seconds`（默认 15s）；
5. 传输任务状态为 `completed`（或重启补查时上述 1–4 全部满足）。

**错误响应**：`{"error":"中文说明","code":"bad_request|unauthorized|forbidden|not_found|conflict|upstream"}`；状态码 400/401/403/404/409/502。

## 3. JavSP 侧（半 Go）新增能力（默认关闭）

- 配置 `data/download-manager.json`（0600，单写者原子写）：
  - `enabled`（默认 `false`）、`service_url`、`token`（只写不回显，API 返回 `token_set`）、
  - `root_map`: `[{"service_path":"/vol1/1000/Downloads/guangya","local_path":"/video/Downloads/guangya"}]`（服务端路径→JavSP 容器路径，最长前缀匹配）、
  - `allowed_roots`: 可选本地白名单，缺省取 `root_map[].local_path`、
  - `service_target_dir`（缺省 `root_map[0].service_path`）、`auto_scrape`（默认 `false`）、`preset_id`（默认 `default`）、`poll_interval_seconds`（默认 10）、`stability_seconds`（默认 15）。
- 服务凭据（token）**不进浏览器响应、不进日志、不进前端 bundle**；设置接口只返回 `token_set`。登录方式不变（仍为现有会话 Cookie）；新接口走管理员会话鉴权，不修改 231 条冻结路由表。
- 只跟踪本应用通过 `POST /api/download-manager/jobs` 提交的 `service_job_id`；不遍历/不接管光鸭其他下载任务。
- 后台轮询（启动即恢复，重启补查）：仅查询本地记录的活跃 `service_job_id`。
- 自动刮削门禁：
  - `enabled && auto_scrape` 且服务 `status=local_done`；
  - 文件清单非空、映射后均位于 `allowed_roots`、`realpath` 在根内且非符号链接、拒绝 `.guangyapan-incomplete`/`.javsp-txn-*`/`..`；
  - 文件存在、大小与清单一致（>0）、无 `.aria2`、`mtime` 稳定 ≥ `stability_seconds`；
  - 调用现有 `submitScan`（`input_files` 精确文件清单、`skip_scraped=true`、`preset_id`），**每个作业只提交一次**（持久化 `scrape.submitted_at/task_id`；重复轮询/重启不重复提交；现有 scope 去重作为第二道幂等）。
- 失败展示与重试：各阶段状态映射为中文；`failed` 可调 `POST /api/download-manager/jobs/{id}/retry`（代理光鸭 retry）；`local_done` 但未刮削可调 `POST /api/download-manager/jobs/{id}/scrape` 手动精确刮削（同样门禁）。

### 3.1 JavSP 新接口（管理员会话鉴权）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/download-manager/settings` | 返回配置（token 仅 `token_set`） |
| PUT | `/api/download-manager/settings` | 保存配置；`token` 为空表示保留原值 |
| POST | `/api/download-manager/test` | 用当前/已存配置访问光鸭 `/api/integration/health` |
| POST | `/api/download-manager/jobs` | 粘贴磁链提交（`magnet`、可选 `name`/`selection`/`target_dir`）；幂等 |
| GET | `/api/download-manager/jobs` | 仅本应用提交的作业列表（含阶段/错误/`can_retry`） |
| GET | `/api/download-manager/jobs/{id}` | 单个作业详情与完成文件清单/刮削状态 |
| POST | `/api/download-manager/jobs/{id}/refresh` | 立即向光鸭查询一次并推进状态 |
| POST | `/api/download-manager/jobs/{id}/retry` | 代理光鸭重试 |
| POST | `/api/download-manager/jobs/{id}/cancel` | 代理光鸭取消 |
| POST | `/api/download-manager/jobs/{id}/scrape` | 手动触发精确刮削（走同一安全门禁，仅一次） |

## 4. 未验证项（需隔离联调或有授权后核实）

1. 真实光鸭云端 `list_task` 多文件种子的交付形状（单 `fileId` 目录还是多文件/子项）——代码按"有 `files/subfiles` 列表则展开；`resType==2` 或解析出多文件时用 `list_all_files` 递归展开；否则单文件"兼容实现，需伪云/实机核实。
2. 真实光鸭账号/网盘登录、真实磁链离线与 aria2 下载（本批禁用）。
3. 真实 NAS/FUSE 上 rename、mtime 精度、`.aria2` 残留、跨卷行为（本批仅在临时目录验证）。
4. JavSP 真实整理（`file_organizer`）与 `allowed_roots` 的输出目录隔离需部署前按实际预设确认。