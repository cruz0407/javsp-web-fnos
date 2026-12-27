# 287｜fnOS 升级实施交付

基线：fetch 后独立工作树 HEAD 与 origin/main 均为 `8a02f24c`。依 286 的 C+A、B 顺序本地提交；未 push、未部署、未连接生产或修改 NAS、容器、卷、服务数据及凭据。**建议先试用策略修复和不停服 prepare；apply 是需要管理员接入和隔离演练的宿主工具，不是已在真机验收的一键升级。** 操作及钩子契约见 [升级与回滚](../upgrade-rollback.md)。

## 阶段和提交

| 版本 | 文件和结果 |
|---|---|
| `c43d1add` | Go `internal/artwork` service/routes/ffmpeg/ffmpeg_policy、`internal/wire/app.go`，Python `javsp_web/{storage,server,ffmpeg_hwaccel}.py`，前端 `Ffmpeg.tsx` 和回归测试。构造时应用文件（含 none）> 合法环境 > auto；缺失不写，损坏/未知 schema 告警拒写，兼容原 v1 并保留额外字段。保存串行、成功才更新内存，验证不写 none；任务子进程取当前策略。显式重探仅清能力缓存；展示来源、实际后端/设备、失败原因和本次首帧结果，兼容旧 switched_to。 |
| `81fbf943` | `scripts/fnos-upgrade`、`deploy/fnos/compose.override.example.yml`、`docker-compose.fnos.yml`、`.gitattributes`、文档与 `tests/test_fnos_upgrade.py`。可信清单 plan/prepare，优先本地 ID，GHCR → 南大 → 可选批准仓，固定索引/子清单/config ID/完整 revision，禁 latest 兜底。原项目、设备、端口、挂载不靠新模板重填。 |
| `646e4c55` | `.github/workflows/docker-fnos.yml`、`scripts/fnos_release.py` 和 CLI/测试。受开关和环境审批约束的 v 标签 Release，从已测试 ID 导出 gzip docker save 和元数据，不重建。可选 OpenSSL 签名；未配置公钥必须独立固定元数据哈希。支持版本在线优先、Release 兜底、ETag/Range 续传、本地文件离线导入和标签冲突拒绝。 |
| `ee975e1f` | `Dockerfile.go`、Go `internal/wire/{app,maintenance}.go`、CLI、`scripts/fnos_cutover.py`、README 与测试。宿主锁、受限日志、核对清单及运行态、备份、候选副本、维护门、健康验收、显式 promote 和 rollback。旧数据原样留在同盘，失败候选保留；放行前失败尝试恢复旧 ID，放行标记后即视为可能有写入，禁止自动覆盖。 |
| `6e9e662f` | `scripts/fnos_probe.py`、`tests/test_fnos_probe.py`、`docs/upgrade-rollback.md`。钩子可调用容器内登录/摘要/首帧验证助手，旧版不触发可能改策略的 verify，候选不先访问设置页。 |

## 隔离验证

* `go test ./internal/artwork ./internal/wire -count=1`：两包通过。两次独立构造、环境/文件优先级和未知 schema，保存拒绝、验证失败不改策略；维护模式跳过调度和任务管理，临时服务实际 HTTP 登录、冷验证及预设/概览路由、外部和写入请求拦截。
* Python 3.12 `pytest tests/test_ffmpeg*py tests/test_fnos_upgrade.py tests/test_fnos_cutover.py tests/test_fnos_probe.py`：39 项通过。覆盖模拟设备、持久化写错、换源/摘要、错误签名、不可信清单、归档损坏、Range 206/200、临时 SQLite WAL、未完成任务、模拟 Compose 切换与重开记录回滚、健康超时和放行后拒绝覆盖。CLI `--help`、四个宿主脚本 py_compile、工作流 YAML 解析通过。
* 前端 `npx tsc --noEmit`、`npm test`：280 项通过，新增为源码契约检查，不是浏览器交互测试。`git diff --check` 通过。未做全仓测试；编辑器的 Python 导入/类型和 YAML 风格诊断未全部清零，不宣称静态扫描无误。

## 未验证与决策

1. 未真实 Docker pull/load/Compose 重建、NAS 快照或容器/硬件 VAAPI 验收；未运行线上 CI、未生产签名或 Release。未测真实链路、磁盘预算、停机时长、崩溃断电、ACL/xattr 恢复。镜像站未必支持固定摘要；CLI 的空闲判断基于进程输出而非真实 blob 字节，取消客户端后只能重查本地 ID，无法证明 daemon 已取消。版本元数据也不可达时应转 PC 离线传包。
2. 管理员批准仓列表、宿主执行权限、稳定版本/标签保护、分发许可、签名钥匙和带外信任渠道。站点须配置同一项目的全量 bind/device 白名单、备份位置、停写窗口、保留期和负责人，并提供真实 freeze/snapshot/verify 钩子。工具不猜测飞牛快照接口，不自动解冻，不能验证钩子是否虚报。仅支持文档列出的本机 Linux 和 Compose 子集；输入变化、无法验证、未知挂载均应保持停写人工处理。任务和库助手只比对摘要，非全量数据证明。
3. 先隔离恢复旧备份、验证挂载/组权限，连续两次候选重建，确认 8090 与桥健康、登录/摘要和实际首帧后放行。核显原来可用建议严格阻断；无设备明确关闭严格要求，旧 none 不自动打开。中断优先按日志回滚而非重跑迁移；放行后冻结、保存增量、人工对账。未实现 FPK、浏览器变体、ARM 或 Web 管理 Docker。
