# JavSP WEB 升级、验收与回滚

> 飞牛单机个人自用的默认升级方式是[一键升级（直接 Docker socket）](oneclick-update.md)：在现有 JavSP Compose 加一行 `/var/run/docker.sock:/var/run/docker.sock`，之后 JavSP 系统设置里的按钮直接通过 Docker socket 拉取 latest 镜像并由一次性助手重建当前容器（失败自动回滚）；不再需要 Watchtower、override 或 install.sh。以下人工/受控流程与旧的[独立更新管理服务](inapp-update.md)保留给企业/严格模式、无 Watchtower 或需要受控回滚的场景；不要与一键升级同时操作同一容器。

可选的[独立一键更新管理服务](inapp-update.md)默认关闭；经授权验收后复用本文工具，另要求强制验签、单站账本及外部恢复钩子。飞牛单机个人自用可改用[飞牛个人版宿主助手](inapp-update.md#飞牛单机个人自用版一键更新无需-nginx独立域名)：一次 root 安装、内置钩子与局域网自签 HTTPS 页面，复用本文同一 `fnos-upgrade`/`fnos_cutover` 语义，但媒体目录不备份、仍须自行停外部写入；当前仅为仓库实现与测试，未在真实 NAS 验证。管理服务接管后禁止同时手工切换。[一键更新离线演练](reports/295-inapp-update.md)不会启动任何宿主操作。旧版内置检查、自动下载和源码覆盖已移除，原更新目录不再加载；不要为清理旧设置删除数据。此文档包含合成样本演练和正式切换步骤。正式切换由 NAS 管理员在预约窗口执行。GitHub Actions 构建并发布镜像，NAS 上的部署独立执行。

生产镜像由 `Dockerfile.go` 构建。源码验证按 [README](../README.md#本地构建-go-生产镜像仅隔离验证) 在隔离环境运行，不使用指向旧 `Dockerfile` 的 `docker-compose.build.yml` 覆盖原项目。升级保留原 Compose 和环境文件：旧服务运行时用 [scripts/fnos-upgrade](../scripts/fnos-upgrade) 完成 `plan` 和 `prepare`，确认旧镜像可回退；停写后完成一致备份、校验和恢复验证，再切换。以下命令从仓库根目录执行，其他工作目录请改用脚本实际路径。

## fnOS 原项目预拉（Linux 宿主，Python 3.10+、Docker CLI、Buildx、Compose v2）

先在原项目目录核对项目名、服务名、所有 `-f` 和 `--env-file`、绝对数据源、媒体/飞牛库/图目录、8090/8091、网络、restart、组权限、浏览器和懒加载环境。保留既有 `/dev/dri/renderD128`、`/dev/fuse`，无设备不新增，不开 privileged。新装示例不是迁移文件。勿复制 inspect 原文或凭据到工单。确认宿主使用本地 daemon，镜像站只用各自的授权，不要配置全局 mirror 或共享上游凭据。

切换前可先运行只读预检：`python3 scripts/fnos-upgrade doctor --site "$SITE" --state "$STATE" --release release.json --pin "$TRUSTED_SHA256"`。候选尚未 prepare 时本地缺失会阻断；准备后复查。默认不探测镜像站，`--check-sources` 显式开启，`--json` 输出脱敏结果。退出 0 仍可能包含警告和未知，不能替代停写、快照或硬解验收。详见[预检指南与验证记录](reports/290-upgrade-doctor.md)。

由管理员独立核准 `release.json` 的 SHA256；最小字段 `schema: 1`、`version: v…`、`platform: linux/amd64`、`revision`（完整 40 位）、`index`、`manifest`、`config`（三者含 sha256: 前缀，单清单时前两者相同）。

```sh
python3 scripts/fnos-upgrade plan --release release.json --pin "$TRUSTED_SHA256"
python3 scripts/fnos-upgrade prepare --release release.json --pin "$TRUSTED_SHA256"
```

已存在相同 ID 优先复用；再试 GHCR、南大及可选 `--mirror 域名/仓库`，不退回 latest。`--connect 10 --idle 120 --budget 1800` 秒分别限制单次清单请求、pull 输出静默和在线阶段；CLI 非终端输出可能只报层事件，慢链路请增大 idle，取消客户端不能保证 daemon 同步取消。准备失败旧服务照常运行。将打印的 local tag 作为 `JAVSP_VERIFIED_IMAGE`，在项目外复制 override 示例并对齐原服务名，用原参数追加 `-f` 后 `config` 对比，只允许 image 改变。先按下文停写备份，切换必须 `up -d --no-deps --pull never --no-build 服务名`。保留旧 ID、清单和原数据，不 prune。

硬解保存到数据根 `ffmpeg-settings.json`，合法文件（包括关闭）优先于合法环境，再默认 auto。损坏或未知 schema 先备份人工处理。冷启动先验证首帧再打开设置页；重探不保存，验证失败不会改写已选策略。设备缺失须恢复宿主映射，旧 none 需手动选择并保存。

### 正式版本及断网导入

发布者须先给 `fnos-release` 环境配置审批人、保护 `v*` 标签，确认再分发许可和范围，再开启仓库变量 `FNOS_RELEASE_APPROVED=true`。仅 push 正式版本触发；作业按已测试 ID 核对发布摘要，导出唯一版本标签的 gzip `docker save`，在 GitHub Release 长期发布包、`release.json` 和 `SHA256SUMS`。可选环境密钥 `FNOS_RELEASE_SIGNING_KEY` 为 OpenSSL dgst SHA256 支持的 PEM（例如 RSA），签名资产 `release.json.sig`；密钥托管、轮换和公钥带外分发待业主决定。没有密钥时不会生成签名，必须由独立可信渠道确认 release.json 的完整 SHA256。**同站哈希只能防传输损坏**。配置 `JAVSP_RELEASE_PUBLIC_KEY` 或 `--key` 后强制验签，缺签名或错误均拒绝，不降级为仅校验哈希。

```sh
# 在受限、可写且空间充足的工作目录，保留 scripts 下配套模块
python3 scripts/fnos-upgrade prepare --version "$VERSION" --pin "$TRUSTED_SHA256"
# 或 PC 下载元数据、包、签名（若启用）后走局域网，离线端不请求 Release/registry
python3 scripts/fnos-upgrade prepare --release release.json --file "$ARCHIVE" --pin "$TRUSTED_SHA256"
```

`--version` 先取可信元数据，按层在线优先，源耗尽才下载整包。中断后重跑，强 ETag、Range 和 Content-Range 一致才续传，否则完整重下（异常 206 需再重跑）；冲突文件先人工隔离。Docker 根目录须在本机可读。load 前验证清单、平台、包大小/哈希、空间及归档唯一 tag，load 后核实 ID/完整 revision。归档哈希不是镜像摘要。未发布的版本不能如此下载，仍可用管理员核准的本地最小清单做预拉。

### 受控切换（试用，先在隔离主机演练）

只支持当前 SQLite 任务库、单实例、本地 Linux Docker socket、同一 Compose v2（支持 `config --hash`）、GNU cp/sync、独立普通目录 bind；不支持数据根是挂载点、内含软链/嵌套挂载、匿名卷、定制启动命令或 pull_policy。必须有宿主执行授权和唯一管理者。无合规钩子则**只用 prepare**。用前备份现有项目并验证可恢复；不要把配置、备份和状态放在项目源码或任一容器挂载内。以下为虚构站点 JSON，实际须列全 bind、devices 和原清单，`image`/`id` 填本次可信 prepare 输出。无硬解要求时明确 `require_hardware: false`，设备列表依旧必须与现场一致。

```json
{
  "project": "example", "service": "javsp-web-fnos",
  "files": ["/example/project/compose.yml"], "env_files": ["/example/project/.env"],
  "data": "/example/data", "hook": "/example/admin/attest",
  "mounts": {"/app/data": ["/example/data", true], "/video": ["/example/media", true],
             "/trim/db": ["/example/db", true], "/trim/img": ["/example/img", true]},
  "devices": [["/dev/dri/renderD128", "/dev/dri/renderD128", "rwm"], ["/dev/fuse", "/dev/fuse", "rwm"]],
  "image": "填 verified 本地标签", "id": "填 sha256:配置ID",
  "require_hardware": true, "backend": "vaapi", "device": "/dev/dri/renderD128"
}
```

宿主管理员提供受限可执行钩子 `hook 阶段 状态目录 容器ID`（无容器时最后一个参数为空），限时 30 分钟，失败非零退出，stdout 只返回 JSON，以下字段必须按核验结果为布尔真。**不能用固定返回成功的脚本**。切换期始终保持宿主入口和外部写入冻结，包括失败时；钩子不能自动解冻。

* `freeze`：关闭入口、外部自动更新器及任务/同步，排空并确认其他写入者已停；核实所有额外挂载/服务 env_file/外置插件的备份、ACL、磁盘和停机预算。返回 `ingress_closed,writers_idle,mounts_approved,space_ok`。记录旧版摘要，不调用旧版硬解验证。
* `snapshot`：旧容器已停，同点快照媒体、飞牛数据库和图目录，并校验恢复点。返回 `media,database,pictures,consistent,restorable`。恢复凭据及引用由宿主管理，升级器不代替快照系统。
* `verify`：在候选容器内登录，先 POST `/api/ffmpeg/verify` 空对象而不是打开设置页，对比期望策略、库/任务和预设摘要，返回 `login,library,presets,tasks,cold_policy`，严格模式还要 `hardware` 真和 `backend,device` 匹配。可将 `scripts/fnos_probe.py` 的代码通过 `docker exec -i 容器ID python3 -c` 传入旧/新容器，stdin 由本机密钥服务在内存提供含 `login` 对象的 JSON，禁止写入参数、日志、站点清单或备份。freeze 时不传 `baseline`，输出摘要（预设 ID、概览和任务首 50 个 ID/状态及可用总数）；verify 时传 `baseline` 为这些摘要加 `mode` 期望值，直接返回核验 JSON。摘要不是全库一致性证明。

```sh
# STATE 为此次专用、尚不存在的绝对目录，父目录仅管理员可用
python3 scripts/fnos-upgrade apply --site "$SITE" --state "$STATE"
# ready 后二选一：确认放行，或回到旧版
python3 scripts/fnos-upgrade promote --site "$SITE" --state "$STATE"
# 或（不在 promote 后运行）：
python3 scripts/fnos-upgrade rollback --site "$SITE" --state "$STATE"
```

apply 持项目目录锁，核对 Compose 哈希、设备与挂载、禁拉能力及镜像；停旧服务后复制完整 data 含 WAL，校验权限/属主/哈希、SQLite integrity 和外键，保留原目录 `.old-*`，候选副本换入同一绝对路径。仅测试清单额外设置维护环境，Go 跳过任务恢复和调度，只放行容器内健康与受认证验收路由。容器 healthy、8090 和内部桥默认 8095 `/health` 连续三次成功再验收。失败自动尝试恢复；中断后检查 `journal.json` 和实际容器，放行前用同一参数 rollback，不重跑 apply。若输入漂移或恢复失败，保持冻结，人工检查。备份与渲染清单包含敏感信息，严禁外传。

promote 在启动可写版**之前**记 `released`；此后即使异常也可能已有写入，禁止自动覆盖，立即冻结、保存增量、按下文对账。live 或 restored 验收健康后，把 `live.json` 或 `old.json` 作为原项目最后一份 `-f` 持续使用（下次升级也加入 files），再人工恢复外部服务。勿用裸原清单重建，勿自动 prune、删旧目录或删除仍引用的状态文件。

## 隔离演练

从 Git 仓库根目录执行。Docker 模式在回环地址使用动态端口，媒体夹具只读，实例的数据目录各自独立。脚本只创建和挂载临时目录，无需飞牛、下载器或媒体服务器凭据。

```sh
python -m pip install -r requirements.txt -r tests/requirements.txt pytest
npm --prefix frontend ci
npm --prefix frontend run build
npm --prefix frontend exec -- playwright install chromium
npm --prefix frontend run test:browser
python -u scripts/rehearse_upgrade.py
```

本地模式对同一提交运行真实 Uvicorn，覆盖重启与数据恢复。Windows Bash 如无法从 Node 找到 Python，可设 `PYTHON="$(python -c 'import sys;sys.stdout.write(sys.executable)')"` 和 `PYTHONUTF8=1`。旧、新镜像对照使用下列命令或 GitHub Actions 中的 `Rehearse isolated upgrade and rollback`。私有 GHCR 镜像使用有拉取权限的账号登录。

```sh
set -eu
OLD=ghcr.io/cruz0407/javsp-web-fnos@sha256:a2f7e0b0782f9c49c9162c01a3f03b66c5263183c4690acfbef5ad2893be866c
REV=$(git rev-parse HEAD)
NEW=javsp-web-fnos:rehearsal

docker pull "$OLD"
docker build --label "org.opencontainers.image.revision=$REV" \
  --build-arg "JAVSP_WEB_RELEASE_COMMIT=$REV" \
  --build-arg JAVSP_WEB_RELEASE_LABEL=fnos-bridge -t "$NEW" .
python -u scripts/rehearse_upgrade.py --old-image "$OLD" --new-image "$NEW"
NEXT_TEST_IMAGE="$NEW" npm --prefix frontend run test:browser
```

脚本在旧实例退出后复制完整数据目录，校验备份和源的文件大小与 SHA-256。在新实例运行期间，第二个端口启动同一镜像并导入尚未迁移的历史 JSON，检查原始任务日志、人工资料、同番号两个版本、演员分组、NFO 路径及图片字节。重启后检查 SQLite `integrity_check`、外键和任务行，确认未重复导入。模拟任务中断采用旧记录中已持久化的 `running` 状态。服务重新排队后，空扫描给出可见失败；手动重试产生带原任务引用的新任务。随后强制停止新实例，重启检查已提交的重试记录，再用旧镜像与单独恢复的备份验证回滚边界。扩展草稿与发起会话绑定并保存在进程内，切换或重启前处理完毕，过期后从扩展重新填写。

### 验证矩阵

以下 Docker 基线与发布证据对应提交 `e2e23b74cd201bfad63532e5d2e254827e4fdb61`。后续提交须将该 SHA 换成实际候选提交，通过 `gh run list --workflow docker-fnos.yml --commit "$REV" --json databaseId,headSha,conclusion,url` 和 `gh run view RUN_ID --log` 取证。

| 项目 | 命令或 Actions 步骤 | 结果与证据 |
| --- | --- | --- |
| 根入口与 `/next`、旧 `/classic#...` 跳转、同源会话、深链接刷新、退出、详情图片、库筛选、整理和任务进度 | `npm --prefix frontend run test:browser` | 本地 Windows Chromium 桌面和移动视口通过，含旧 `/classic#overview` 跳转到 `/#/library`。基线 Linux Docker 两视口通过，日志见下方运行。 |
| 发现、JavDB/FC2、周期、原始排名、更新时间、旧缓存与错误、库存匹配、单片与演员订阅、去重、暂停/恢复、刷新、手动整理 | `npm --prefix frontend run test:browser` 和 `python -m pytest -q tests/test_discovery_subscriptions.py` | 浏览器使用离线来源夹具。基线 Docker 含 API 检查。订阅只更新发现清单，下载联动单独验证。 |
| 图搜同图/近似/无结果、重建/暂停、新增剧照与移动/删除失效 | 浏览器命令和 `python -m pytest -q tests/test_image_search.py` | 合成图片的浏览器和本地 API 通过。Docker 的 API 与生命周期数据见候选运行。真实图片精度待真机采样。 |
| 官方样例、JavRanking、AVMOO、插件失败回退 | `Verify SakuraMedia Host API 18 in the built container` | 基线 Linux Docker 测试 33 项、16 子测试通过。3 个 SDK 样例通过，JavRanking `dmm_weekly/all` 返回 89 项，AVMOO 0.2.1 返回 `dependency_missing`。测试覆盖空结果、异常、超时、版本诊断及原流程继续。包版本、SHA-256 和许可须与 `docs/sakuramedia-plugins.md` 核对。 |
| 扩展、批量助手、下载联动入口、飞牛同步入口 | `python -m pytest -q tests/test_extension_api.py tests/test_daily_workflow.py tests/test_fnos_bridge_api.py` | Python 本地集成结果见下方。下载和飞牛生产服务尚未验收。 |
| 历史库、手改资料、多版本、演员、旧预设与配置、扩展草稿、迁移/重启/回滚 | `Rehearse isolated upgrade and rollback` 和 `Validate compatibility APIs and durable history in the built container` | 候选运行的 `phase` JSON 给出每个实例证据，包括回滚后新任务 404、历史数据完整、媒体哈希不变，以及飞牛写入目标不存在。 |
| 封面优先、剧照逐张发布、事务失败保留旧资产、飞牛写入逻辑 | `python -m pytest -q tests/test_core_pipeline.py tests/test_fnos_bridge.py tests/test_fnos_database.py tests/test_daily_workflow.py` | 本地 57 项、2 子测试通过。写入测试使用合成 SQLite。 |

本地基线 API 检查通过 145 项，跳过 2 项，通过 26 个子测试。封面数量回归测试在 Windows 和 Linux 复现。读取详情时会漏计手工替换，并可能在删除后仍计入备份中的旧封面。候选统一按人工维护的封面列表计算数量，回归覆盖新增、替换和删除。Linux 复现及同次隔离演练见 [9b0212d 构建](https://github.com/cruz0407/javsp-web-fnos/actions/runs/46952056601)。

本地同提交演练使用 4 张图片。首次索引在启动后 1.547 秒可查询，备份恢复后为 1.203 秒；回环查询 p50 分别为 30.404 和 32.244 毫秒。停机备份 120,108 B，新增重试任务后为 124,204 B。源数据和 52,830 B 媒体文件的哈希没有变化。CPU 与内存在 Docker 产生记录。

Docker 隔离演练在 `9b0212d` 使用旧镜像 `acf8adb` 验证了两个版本各自启动、同镜像独立端口并行、迁移幂等、强制停止后重启及恢复。12 部影片、48 张图片的冷索引耗时分别为旧版 0.695 秒、新版 0.688 秒，查询 p95 为 6.67/6.63 毫秒，峰值内存约 39.1 MB，索引均为 53,248 B。4 张图的服务演练在旧/新容器分别采得 0.41%/0.38% CPU、123.2/115.6 MiB 内存，升级数据目录增量为 0 B。该构建整体受封面数量测试阻塞，最终镜像发布记录以候选 SHA 的 Actions 为准。

| 基线镜像 | linux/amd64 大小 | CI 运行证据 |
| --- | ---: | --- |
| `acf8adbdf16fef26ee3c272914a67e0985ee4b1b`，`sha256:a2f7e0b0782f9c49c9162c01a3f03b66c5263183c4690acfbef5ad2893be866c` | 408,025,782 B | [发布运行](https://github.com/cruz0407/javsp-web-fnos/actions/runs/46940386979) |
| `e2e23b74cd201bfad63532e5d2e254827e4fdb61`，`sha256:3ebdf832a834f3ad7fd9d1302d48ce8501ed0801677946912408ccd6ff98adaf` | 408,041,666 B，+15,884 B | [发布运行](https://github.com/cruz0407/javsp-web-fnos/actions/runs/46948243171) · [Docker 插件和 Playwright 日志](https://github.com/cruz0407/javsp-web-fnos/actions/runs/46946154966) |

候选运行的摘要记录旧/新镜像配置 ID、`RepoDigests`、架构、版本、样本清单、文件 SHA-256 与数据增量。未推送的本地镜像没有 `RepoDigests`，候选发布后从 Actions 的 `Push verified container` 记录 registry digest。`index_ready_since_start_seconds` 含容器启动、登录和 HTTP 探测。升级在备份恢复的图片索引上测量，旧镜像是首次建索引。相同数据量的冷、热索引对照可分别在两个镜像运行以下微基准。`query_p50_ms` 和最大值来自九次回环 HTTP 查询。`docker stats` 记录当次 CPU/内存采样，实际高峰另在 NAS 采集。

```sh
for image in "$OLD" "$NEW"; do
  docker run --rm --entrypoint python "$image" /app/scripts/benchmark_image_search.py --films 12
done
```

## 飞牛真机预演与切换证据

**真机演练待执行。** 确定候选 SHA 和批准的停机窗口后，在 NAS 保留下列证据。日志和文件清单存入受限目录，分享副本时去除令牌、密码、媒体标题与内部路径。

- [ ] 记录 NAS 实际架构、Docker 版本、核心数、可用 RAM、各挂载 I/O、数据和图片可用空间。用拷贝上的相同代表样本采集冷索引和重启索引耗时、查询 p50/p95、Docker CPU 和 RAM 峰值、数据库与缩略图磁盘增量。候选镜像架构必须与 NAS 匹配。
- [ ] 在独立端口使用独立数据、媒体、飞牛 SQLite 和图片目录副本。核对容器内绝对路径与历史记录一致，保存挂载与权限清单。在副本设置中禁用刮削计划、下载联动、外部自动更新器、飞牛定时和刮削后同步，去掉生产服务器地址和凭据。`fnos_bridge.json` 的值优先于环境变量。检查副本不存在指向生产的 symlink、硬链接或嵌套挂载。
- [ ] 对生产图片的授权副本验证同图、缩放/转码、误报、无结果、换图、文件移动和删除。记录实际 Linux 内核、Landlock、seccomp、Python ABI、插件依赖、启用能力与包哈希。用候选镜像和副本验证插件回退及原有来源可用。
- [ ] 确认真实飞牛影视直达链接、正确媒体条目/库、封面与剧照、人工修改、同番号不同版本和演员关系。执行鉴权后核对 NAS 本机的扩展与批量助手入口。用副本先试运行，再正式同步一条合成影片，在 SQLite 副本和图片目录验证前后差异。媒体整理必须在独立可写副本验证实际移动、NFO、图片、失败退出及恢复。
- [ ] 记下实际生产旧镜像 ID、registry digest、候选 registry digest、两份 Compose 配置及数据/媒体/飞牛备份的校验清单。保存历史任务状态与路径、库总数及抽样条目、旧预设、同步检查和可查询的错误状态。
- [ ] 定义回滚停写窗口、恢复耗时、负责人、切换后新增任务与文件移动的复核人。预演旧镜像恢复与任务重提，核对飞牛写入的 SQLite 行和图片能回到备份。

### 停写和备份

1. 禁止新整理请求并暂停下载自动刮削和所有刮削计划。等待运行中任务结束或经确认停止，记录排队任务 ID 与输入目录。关闭飞牛定时同步和刮削后同步，等待正在同步的任务结束。暂停外部自动更新或镜像自动拉取器。停止旧 JavSP 实例后核验已退出。
2. 在停写点对 `/app/data` 的宿主挂载、Compose 文件和运行环境做一致备份。记录媒体目录和飞牛数据库/图像的同一时点快照，若业务允许恢复它们，先协调飞牛影视其他写入者。SQLite 只在相关写入者停止时整体复制其目录；在线备份使用 SQLite Backup API 或飞牛支持的一致性快照，保留 WAL 中已提交的内容。备份应保留权限、ACL、导入历史和插件独立数据，备份目标必须位于这些源目录之外。

以下命令备份 JavSP 数据，路径由操作者通过审批后的 NAS 配置传入。使用与 NAS 兼容的 GNU tar，按文件系统补充 ACL 和快照策略。

```sh
set -eu
: "${JAVSP_DATA:?}/" "${JAVSP_COMPOSE:?}" "${BACKUP_PARENT:?}"
JAVSP_DATA=$(realpath "$JAVSP_DATA")
BACKUP_PARENT=$(realpath "$BACKUP_PARENT")
case "$BACKUP_PARENT/" in "$JAVSP_DATA/"*) exit 1;; esac
umask 077
BACKUP=$(mktemp -d "$BACKUP_PARENT/javsp-cutover.XXXXXXXX")
tar --acls --xattrs --numeric-owner -C "$JAVSP_DATA" -cpf "$BACKUP/javsp-data.tar" .
cp -p "$JAVSP_COMPOSE" "$BACKUP/original-compose.yml"
( cd "$BACKUP" && sha256sum javsp-data.tar original-compose.yml > SHA256SUMS && sha256sum -c SHA256SUMS )
find "$JAVSP_DATA" -type f -printf '%s %P\n' | sort > "$BACKUP/javsp-data.inventory"
printf '%s\n' "$BACKUP"
```

备份后在新目录解包，并逐项检查 `tasks.db`、旧 `tasks.json`（如存在）、预设、配置和同步设置。实际数据存在 SQLite 数据库时执行 `sqlite3 "$RESTORE/tasks.db" 'PRAGMA integrity_check; PRAGMA foreign_key_check;'`，期望只输出 `ok`。完整恢复命令见下节。补齐外置的 Compose `.env`、额外挂载的插件代码及设置文件的备份。禁止从运行中的 SQLite 目录单拷 `.db` 文件。

### 切换

1. 将经过验证的 `image: ghcr.io/cruz0407/javsp-web-fnos@sha256:…` 固定在候选 Compose 文件。核对 `docker image inspect` 的架构、配置 ID、`RepoDigests` 和 OCI revision。从旧版迁移时，如有源码覆盖层，先核实实际运行版本与镜像差异，备份并在副本验证仅用候选镜像可启动。
2. 从停写备份解包新数据目录，保持 `/app/data`、`/video` 等既有容器路径。候选切换时仅挂载获准的目录。核对 `docker compose -f "$CANDIDATE_COMPOSE" config` 后，以 `docker compose -f "$CANDIDATE_COMPOSE" up -d --no-build --pull never --no-deps "$SERVICE"` 启动候选。先确认 `/health`、旧 `/`、`/next` 和登录，再核对库、旧预设、配置、历史任务、图片及图搜状态。
3. 写入启用前完成只读核对，记录数据库和媒体清单与旧实例的差异。用代表性影片核对整理、NFO、封面、剧照和飞牛直达。试运行同步后逐步恢复下载联动、整理计划、飞牛定时和刮削后同步。记录首个实际写入任务及修改路径，保留回滚窗口内的任务和文件变更表。

### 回滚和迁移期间新增写入的处理

1. 停止提交、计划、下载联动和同步，停止候选，保留其数据目录、运行日志和受影响媒体/飞牛目录的第二份快照。用任务 ID、输入路径、`file_organizer` 中的移动和生成路径，结合两时点文件清单核对差量。仅在签名校验通过后将旧备份解包到新路径。

```sh
set -eu
: "${BACKUP:?}" "${RESTORE_PARENT:?}"
( cd "$BACKUP" && sha256sum -c SHA256SUMS )
RESTORE=$(mktemp -d "$RESTORE_PARENT/javsp-restore.XXXXXXXX")
tar --acls --xattrs --numeric-owner -C "$RESTORE" -xpf "$BACKUP/javsp-data.tar"
if test -f "$RESTORE/tasks.db"; then
  test "$(sqlite3 "$RESTORE/tasks.db" 'PRAGMA integrity_check; PRAGMA foreign_key_check;')" = ok
fi
printf '%s\n' "$RESTORE"
```

2. 用旧 Compose 与旧镜像 digest，将 `/app/data` 指向该还原路径。确认容器只能访问预期数据。若回滚窗口内已有飞牛写入，协调所有相关写入者暂停。根据变更清单恢复关联的 SQLite 快照和图片目录，先检查窗口内其他来源的合法写入。飞牛 DB 的单次自动 `.bak` 不包含图片目录。
3. 对候选期已移动的媒体先比对源、目标、文件哈希和冲突。仅把确认需要撤销的任务按逆序移动回原路径，冲突文件移入额外保全目录并人工处理。连同 NFO、图片和字幕恢复同一时点。若选择保留已整理结果，由管理员在旧版用对应路径重新索引并核对飞牛关联。
4. 新任务保留在候选快照中。从只读备份执行 `python scripts/export_task_history.py "$CANDIDATE_SNAPSHOT/tasks.db" "$RECONCILIATION/tasks.json"` 输出到一个新文件，按任务 ID 标出需重提和已完成的记录。核对文件已经在哪个目录，再在旧实例重新提交仍需要处理的任务。扩展草稿由用户重新创建。保留手改元数据与 NFO 差量，逐片核对后补录。禁止将升级后的 SQLite 直接覆盖旧实例的备份。
5. 启动旧容器，核对旧 digest、登录、页面、库、预设、任务、NFO、飞牛写入前后的指定记录及图片。维护窗口负责人核对任务和文件变更表后再恢复自动任务。
