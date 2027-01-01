# 331 · 修复一键升级重建容器保留旧镜像环境变量（旧 kill switch 卡住新功能）

> 基线：`main` `294b2241`（已 fetch 核对；含 327 管理员 UI 开关/自动根、329 修复能力状态与 313 仓库引用保留）。修改 `scripts/docker_self_update.py`、`go/internal/sysupdate/docker.go`（助手镜像选择）、对应测试与 `docs/oneclick-update.md`。本地 commit，未 push、未部署、未触碰生产容器/数据。本文中的现场证据来自任务提供的只读真实飞牛容器 `docker inspect`（未在本机接触 NAS）。

## 1. 根因

- 现场只读证据：容器 `javsp-web-fnos` 的 `Image` 指向最新镜像，但 `Config.Env` 仍是旧镜像 baked 的 `JAVSP_REPAIR_ENABLED=0`、`JAVSP_REPAIR_ROOT=`，且 `JAVSP_WEB_RELEASE_COMMIT=bb1c5556...` 仍是旧提交；UI 因显式 `JAVSP_REPAIR_ENABLED=0` 显示 `DEPLOYMENT_DISABLED`。
- 直接原因：`scripts/docker_self_update.py` 的 `build_create_payload` 把旧容器 `Config.Env` 原样复制进新容器创建参数。Docker 创建时 payload 中的 env 覆盖镜像默认值，因此旧镜像默认写入并已随 327 从新镜像 `Dockerfile.go` 删除的 repair 默认 env，以及旧 `JAVSP_WEB_RELEASE_COMMIT`，被永久带到新容器。
- 助手自身也有一层问题：Go `sysupdate` 原先优先使用**当前（旧）容器镜像**创建一次性助手容器，再从里面运行旧镜像自带的 `docker_self_update.py`，导致第一次升级仍然执行旧版助手逻辑。现在改为优先使用刚拉取的新镜像（若新镜像缺助手脚本再回退当前镜像）。

## 2. 改动

### 2.1 环境变量合并（`scripts/docker_self_update.py`）

- 新增 `DockerClient.inspect_image`：`GET /images/<name>/json`，读取镜像 `Config.Env`；失败返回受控 `DockerError`，日志只记录脱敏原因，不打印 env 值。
- 新增 `RELEASE_ENV_KEYS`（`JAVSP_WEB_RELEASE_COMMIT`、`JAVSP_WEB_RELEASE_LABEL`）及 `JAVSP_WEB_RELEASE_*` 前缀识别；新增纯函数 `parse_env_list` / `serialize_env_list` / `merge_container_env` / `_inspect_image_env`。
- `perform_update` 在重命名旧容器前 inspect 旧镜像（旧容器 `Image` ID）与新镜像（`--new-image` ID）的 `Config.Env`，再调用带 `old_image_env` / `new_image_env` 的 `build_create_payload`；inspect 失败记录日志并保守回退。
- `build_create_payload` 不再直接复制 `Config.Env`，改用合并结果；其他 `CONFIG_COPY_FIELDS`、`HOST_CONFIG_COPY_FIELDS`、安全检查/许可/挂载/设备/网络/端口/主机名/回滚流程全部保持不变。

合并规则：

| 场景 | 结果 |
| --- | --- |
| 新镜像定义的 key，旧容器值等于旧镜像默认值 | 使用新镜像值 |
| 新镜像定义的 key，旧容器值与旧镜像默认值不同 | 视为用户显式覆盖，保留旧容器值 |
| 旧镜像默认有、新镜像已删除（如旧 `JAVSP_REPAIR_ENABLED=0` / `JAVSP_REPAIR_ROOT=`），旧容器值等于旧镜像默认值 | 丢弃，不再强制旧默认 |
| 旧镜像默认有、新镜像已删除，但旧容器值 != 旧镜像默认值（如 `JAVSP_REPAIR_ENABLED=1` 或非空 `JAVSP_REPAIR_ROOT`） | 保留用户覆盖 |
| 发布元数据 key（`JAVSP_WEB_RELEASE_COMMIT` / `JAVSP_WEB_RELEASE_LABEL` 等） | 总是使用新镜像值；新镜像已不定义则丢弃旧值 |
| 新镜像新增的 env | 追加到结果 |
| 旧容器有、旧/新镜像均未定义的用户自定义 env | 保留 |
| 旧镜像 inspect 失败、新镜像可用 | 无法证明旧容器值曾是默认值：保留旧容器值，仍更新发布元数据，并追加新镜像新增 key |
| 新镜像 inspect 失败 | 保守回退当前行为：原样保留旧容器 env，并写日志说明 |
| 重复 key | 去重（后出现值生效，保留首次出现位置），顺序稳定：旧容器顺序在前，新镜像新增项按新镜像顺序追加 |

### 2.2 Go 助手调用（`go/internal/sysupdate/docker.go`）

- `RunDocker` 改为先用刚拉取的新镜像 ID 创建助手容器（携带本次发布的 `docker_self_update.py` 合并逻辑）；只有新镜像缺少 `/app/scripts/docker_self_update.py` 时才回退当前容器镜像；两者都缺脚本仍按原逻辑报错且不动现有容器。
- 助手参数与安全边界不变：`--old-id`、`--old-name`、`--new-image`、`--new-image-ref`；只挂 docker socket、`NetworkMode=none`、`AutoRemove=true`、不传 env。

### 2.3 测试与文档

- `tests/test_docker_self_update.py`：`FakeDocker` 支持 `inspect_image`；新增 10 个 env 合并/集成测试：
  - 丢弃旧镜像默认 `REPAIR_ENABLED=0` / `REPAIR_ROOT=`（新镜像已删除），旧 `REMOVED_DEFAULT` 丢弃；
  - 用户覆盖 `=1` / `root` 路径、`TZ` 覆盖保留，`PATH` 随新镜像更新；
  - 新镜像定义而旧镜像未定义的 key 保留容器值（用户覆盖）；
  - release commit/label 始终用新镜像值（容器值看似自定义也替换；新镜像缺失则丢弃）；
  - 旧镜像 inspect 失败降级（保留旧 env、更新 release、追加新 key）；
  - 新镜像 inspect 失败原样保留旧 env；
  - 数组去重、后值生效、顺序稳定；
  - `build_create_payload` 合并 env 同时保持挂载/设备/端口不变；
  - `perform_update` 实际调用旧/新镜像 inspect 并写出合并后 `Env`；
  - inspect 失败时保守回退并有日志。
- `go/internal/sysupdate/docker_test.go`：更新助手镜像断言为新镜像；新增/改写“新镜像缺脚本回退当前镜像”测试。
- `docs/oneclick-update.md`：记录环境变量合并规则、助手优先新镜像、以及旧容器一次性清理步骤。

## 3. 对当前容器的所需一次性操作

运行中的旧容器（旧 Go 代码与可能旧助手逻辑）升级到本修复镜像的**第一次**仍可能保留旧 env；且镜像已最新时页面显示“已是最新版本”不会再重建。需要的一次性动作：

1. 确认宿主机已经拉取包含本修复的新镜像（打开一次一键升级或 `docker compose pull javsp-web-fnos`）。
2. 重建当前容器一次以按新镜像 `Config.Env` 重新生成环境变量：飞牛 Docker/Compose 中重新部署/重建该容器，或执行 `docker compose up -d --force-recreate javsp-web-fnos`。若当前 compose 没有显式写 `JAVSP_REPAIR_ENABLED` / `JAVSP_REPAIR_ROOT`，重建后旧镜像默认的 `=0` / 空 root 即消失，管理员可在 UI 开启修复功能；若 compose 显式写了这两个变量则按用户配置保留。
3. 之后的一键升级会由新助手自动按上述规则合并环境变量，不再永久保留旧镜像默认 env 或旧 `JAVSP_WEB_RELEASE_COMMIT`。

## 4. 验证

| 命令 | 结果 |
| --- | --- |
| `python -m pytest -q tests/test_docker_self_update.py` | PASS（20 passed） |
| `python -m pytest -q tests/test_docker_self_update.py tests/test_oneclick_update.py` | PASS（25 passed） |
| `python -m py_compile scripts/docker_self_update.py` | PASS |
| `python -m pytest -q tests/test_docker_image_contract.py` | PASS（29 passed, 146 subtests） |
| `python -m pytest -q tests/test_personal_update.py tests/test_update_api.py tests/test_update_host.py tests/test_retired_update_imports.py` | PASS（46 passed） |
| `go test ./internal/sysupdate -count=1` | PASS |
| `go vet ./internal/sysupdate` | PASS |

未做：未在真实飞牛/NAS 上实际执行升级或重建；未 push、未部署、未改生产容器。生产容器一次性重建需由业主按第 3 节自行执行。安全边界（socket 固定挂载、`NetworkMode=none`、无任意镜像/命令参数、失败回滚、不 prune 镜像/卷/数据、不交付/打印 env 值）保持不变。
