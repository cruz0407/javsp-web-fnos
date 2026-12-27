# 290 · fnOS 升级只读预检

基线 `1276668b`，面向本地 Linux Docker 主机。预检不生成状态文件，不执行站点钩子，不进行登录、硬解验证、镜像拉取/导入/打标签、容器切换、数据库连接或自动修复。只使用已批准的本地 Compose 文件、站点和环境文件，不要传入会解析远端资源的 Compose 项目。

## 用法

```sh
# 先检查宿主；未提供的项目、发布信息等为 unknown
python3 scripts/fnos-upgrade doctor

# 没有站点清单时，按原项目顺序传入绝对路径；-f 和 --env-file 可重复
python3 scripts/fnos-upgrade doctor --project "$PROJECT" --service "$SERVICE" \
  -f "$COMPOSE" --env-file "$ENV_FILE" --data "$DATA" --state "$STATE"

# 准备好镜像后，在 apply 前核对批准清单与独立可信摘要
python3 scripts/fnos-upgrade doctor --site "$SITE" --state "$STATE" \
  --release release.json --pin "$TRUSTED_SHA256" --json

# 单独选择检查镜像站，可追加 --mirror 域名/仓库
python3 scripts/fnos-upgrade doctor --check-sources --connect 5
```

`--site` 使用[受控切换站点 JSON](../upgrade-rollback.md)，不与单独指定的项目参数混用。`--state` 是拟新建的绝对目录，父目录须已存在；也可指向某个旧事务检查其 journal，不扫描其他路径。`--release` 只读本地元数据；`--version` 仅用于与它比对。配置 `--key` 或 `JAVSP_RELEASE_PUBLIC_KEY` 后必须通过同目录 `release.json.sig` 验签，若另传 pin 也必须匹配。不会只凭本地文件自行生成可信 pin。

## 判读

退出码 1 表示存在阻断项，2 表示 CLI 用法错误，0 仅表示已检查项中无阻断。JSON 顶层为 `schema: 1`、`status`、`checks`；总体取最严重状态 `fail > warn > unknown > ok`。每项固定 `status/reason/next`，不输出路径、环境、原始错误、完整 ID 或 URL。示例节选：

```text
升级预检（只读）：阻断
[通过] old_image: 配置摘要 aaaaaaaaaaaa，revision cccccccccccc
[阻断] journal: 状态目录异常或事务未完成 保持冻结，核查 journal；released 后禁止自动回滚。
```

```json
{"schema":1,"status":"fail","checks":{"journal":{"status":"fail","reason":"状态目录异常或事务未完成","next":"保持冻结，核查 journal；released 后禁止自动回滚。"}}}
```

- `fnos_doctor.py` 汇总本地 socket、Docker 服务端和 Compose 版本、项目文件与钩子权限、禁拉选项帮助、启动策略、单实例健康、Compose 哈希、bind 和字符设备、特权模式、固定发布端口。没有站点时不能确认挂载/设备获批。旧镜像显示配置 ID 与 OCI revision 前 12 位，不代表 registry 清单摘要。
- 与 `fnos_cutover.py` 共用项目查询、健康/漂移检查、回滚标签冲突、候选 linux/amd64 ID、revision 和维护标签、空间预算。候选未就绪先按原流程 `prepare`，再复查。`fnos-upgrade` 复用发布校验和源列表；`fnos_release.py` 对本地签名直接调用 OpenSSL，不新增临时签名文件。
- 数据根检查当前宿主用户权限、普通目录与 SQLite 文件头，不做在线完整性证明。策略文件优先，缺失时查容器环境或默认 auto；仅检查结构和硬解要求，不证明容器用户可访问 GPU。备份和数据盘按文件逻辑大小、同盘双份和 512 MiB 余量估算，Docker 根另查 512 MiB，不含外部快照和拉取空间。
- `journal` 未完成、不可判定或目录异常时禁止继续；只有 `live/restored` 为终态，仍要换新目录。可能已放行时保持冻结并人工对账。新目录检查不证明其他事务已结束。
- `--check-sources` 才主动请求 HTTPS `/v2/`，`source_1/2/3` 依次为 GHCR、南大、自选源；不带认证、不跟随重定向、不使用环境代理。每源连接/读取超时取 `--connect` 和 30 秒较小值（非 DNS/全程硬期限）。401 表示可达但需授权，超时等为警告；不证明特定镜像可拉取。

## 验证与边界

Windows Python 3.12，`pytest -q tests/test_fnos_*.py` 共 **255 通过**。最终运行限制 `socket.create_connection` 仅允许已有两项本机回环 HTTP 夹具。新增 21 个用例使用临时目录、fake Docker/Compose、模拟权限、空间、签名错误和 HTTP；覆盖缺失、漂移、损坏、未决事务、脱敏及退出码。开发中首次超时测试误 mock 了 `urlopen` 而非实际 opener，可能尝试了两个公开站点的匿名探测；已改为拦截 opener 并禁止 DNS，未以真实站点结果作验证。

未在真实 Docker、NAS、硬解设备、发布密钥或生产环境验收；未 pull/load、部署或执行真实切换。后续先在隔离副本核对实际 Compose 版本、设备组、端口和磁盘预算，再按原指南演练停写、快照、冷启动和恢复；预检不能替代这些步骤。
