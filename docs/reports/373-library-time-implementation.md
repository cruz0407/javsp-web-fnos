# 373｜影片库原始创建时间排序 v2 实施记录

**状态：已在隔离工作区实现、通过本机测试，未发布。** `git fetch origin main` 核对基线 `c1026728`，分支 `cruz0407/library-time-design`。本次以一个版本整体切换，未推送、部署或操作生产数据、原片、运行中的任务与容器。

## 1. 多段裁决与回归

首次评审的内存 SQLite 反例见本分支 `9f07b40d`。同一最高角色含 a、b，时间分别为 100、300，另有对照片 200。先仅 b 可读，另一入口随后单独绑定 a。两种发现顺序的 v2 契约列完全相同，既保持旧主段又取最小 tie 不可兼得。已按裁决修订 [372 §3、§5](372-library-time-final-design.md)：最高有效角色内取规范 `tie` 字节序最小者，tie 并列按当前路径；段恢复可验证属于成员变化，允许改选。不同入口不强并成员，不增加主片表。

`TestPrimaryConvergesAfterPartialDiscovery` 在旧实现上实测返回 300（应为 100）；新实现先仅 b 可读，再单独绑定 a，冷读 `[b,a]`、`[a,b]` 及重复候选均为 100。仅 b 在组织输出角色、a 在输入角色时仍选 b。受控交接不改变同一段的键。

## 2. 实现与删除项

| 契约 | 实现位置及行为 |
| --- | --- |
| §2–3 单一绑定 | `go/internal/mediatime/{durable,identity,birth_linux,paths}.go`。原 SQLite 内新增 `media_time_v2`，规范路径主键，代际索引，正整数纳秒或 NULL、来源、tie、成对 pending、未决证据。Linux 从禁止跟随链接的同一文件句柄取得 statx、文件系统类型及 fsid、inode；不拿 dev 单独作永久卷号。Windows 用句柄卷序号及文件号。弱身份使用大小与 SHA-256，普通请求仅排队，单后台读取器限速约 64 MiB/s。强代际同 inode/btime 改 mtime 不重定时。唯一强身份且旧路径消失才迁移 tie；硬链接多解不推断。 |
| §4 启动 | `tasks/store.go` 在任务 schema 提交后启动；`mediatime/{migrate,evidence}.go` 读取同一任务只读快照，退出事务再探测。旧库 quick_check、`VACUUM INTO` 受限备份 `.v1.bak`，校验备份及旧来源计数，已有备份不覆盖。预演打印样本序号、来源、弱证据、疑点 B/D/S、当前文件与拟议顺序名次、冲突及未恢复数，不输出原路径、片名或任务 ID。复核后一个 `BEGIN IMMEDIATE` 建表、写入、核数、设置 `user_version=2`。旧表及 v1 meta 保留不双写。未来版本拒写；任务 meta `media_time_v2_seen` 在库丢失时阻止空库重建，冷读未知、禁替换。 |
| §4.2 一次性取证 | 按真实路径、受信根及当前摘要连接已安装/恢复链，不按任务 ID 继承；普通按 B，无 btime 冻结 mtime。疑点才取有采集前界的旧索引，冲突放弃该级，目录仅限可完整枚举的专属单片目录且满足上界。确证链才允许粗估 `legacy_seen`。无法核实的未决路径保留 `legacy_unresolved` 和摘要/时间证据，重启或查询补全；不能证明连续性则使用当前代际并告警，未解交接不冒充新片。 |
| §5 替换和恢复 | `videorepair/pipeline.go` 的准备阶段对锁定源校验并持久化，`original_meta` 只写真实源信息。候选安装、自动回滚、人工恢复共用 `replaceWithTime`；`mediatime/handoff.go` 在原有最终校验及原子 rename 前以 WAL、FULL、条件写提交唯一令牌，完成或启动按源/候选实际身份清除或提升。第三方或不可读保留待核验。清账本、删除备份前检查交接已落定，仍需通过原修复安全门。任务清理不删 v2。 |
| §6 双入口 | `wire/adapters.go` 保留代表的原始组织输出/输入角色，展示前移除辅助字段；`wire/videorepair.go` 注入同一个任务库 resolver。`httpsrv/library*.go` 和 `tasks/library_sort.go` 共用候选构造和 `Less`：已知先、纳秒按方向、tie 与代表 ID 升序，未知两向末尾。UI 固定键数组与版本后查响应缓存，全局顺序筛选后分页；任务 overview 保留 eligible/rank/where，在同一只读事务全量排序、夹紧 offset、按页回查。业务 added_at、发布日期、更新时间及普通任务列表未改。 |
| 缓存 | `mediatime/mediatime.go` 仅缓存路径探测（8 并发、8192 条、最长 30 秒），另保留最近提交快照供故障时使用；按需分批查库，不截断。提交、交接、扫描落定、发现映射变化即推进版本，取消及在途旧探测不污染新版本。 |

删除旧 `BackfillDurableTimes`、`migrateDurableMediaTimesTx`、film/file 多键最小值、`FirstSeenNS`、小时阈值封顶、运行期 repair/index 查询、按前次 mtime/任务继承、UI 浮点秒与双层 TTL、两端业务时间兜底。未新增服务、开关、前端排序字段或 Python 实现。

## 3. 验证结果

- Windows amd64，Go 1.22.12：模块内 `go test ./... -count=1` 通过（30 包，另 4 包无测试），`go vet ./...` 通过；`GOOS=linux GOARCH=amd64 go build ./...` 及 `go test -c` 编译 `mediatime`、`tasks`、`httpsrv`、`videorepair`、`wire` 五个 Linux 测试程序均成功。
- `frontend/`：离线 `npm ci`、`npm run typecheck`、`npm test` 317/317、`npm run build`（独立临时输出目录）通过，未改前端源码及发布产物。
- `TestUpgradeEvidenceMatrix`：11 条脱敏合成记录含目录早半小时、插入对照、跨日新批次、两次修复摘要链、第三方替换、旧/新/冲突索引、单片/共享/晚建目录，删账本和索引后冷读断言来源与纳秒。预演为 `birth=6, legacy_dir=3, legacy_mtime=1, legacy_original=1`。`TestMigrationBackupCountsFrozenRetry` 用 455 个 first_seen 加一个孤立 original（含重复映射和别名），只生成两条候选绑定，其中一条先未决；另测版本拒写、事务中途失败回滚、缺库保护、挂载晚到及重复启动。
- `TestPendingCrashRecoveryAndCAS`、`TestRepeatRepairRollbackAndWriteFailure` 等覆盖并发抢占、错误令牌、写失败、rename 前后以冷 resolver 模拟中断、第三方文件、连续安装和恢复。另有真实临时文件、无 btime 后台校验、改 mtime、离线、映射冲突、超时取消、旧探测竞争、外部新代及改名测试。
- `wire/TestSameMediaTimeOrderBothEntrypoints` 对同一组任务比较 HTTP 和 TaskStore 两向跨页拼接，含同秒相差 1 ns 和并列。覆盖过滤、分组、越界、ETag 变更、304、gzip。旧 Python golden 的 `default/page2/group_actress/group_series/clamped_offset/media_merged` 六组均缺可验证本地文件，已从原夹具按代表 ID 重排、切页并重算 ETag；不恢复业务日期兜底。

## 4. 未验证、发布门禁和回退

- 本机未找到 QEMU、Docker 或可用 WSL Linux，`-race` 因缺 CGO/GCC 不可用。Linux statx、fsid 跨重挂载稳定性、实际 fd 替换/恢复以及真实断电未实跑；交叉编译和模拟中断不能替代这些验证。部署环境不支持安全打开或卷身份时须核查未知/弱身份及后台 I/O 成本。
- **未访问真实 NAS、120 部清单或生产库副本，未做现场迁移预演及审批。** 上述计数均为合成测试，不代表现场复原率。旧修复及外部同路径换片证据可能完全相同，目录和旧 mtime 只是估算；仅有弱 S、无法可靠确定根、超时或缺摘要都要逐项复核。升级取证及未决摘要复核可能延长启动。不要据此直接上线。
- 发布前按 372 §7 在授权隔离副本核对预演、两向全量和分页、同一主视频、修复→清列表→删备份→重扫重刮→冷启以及外部换片。未解释逆序、丢片、未决交接、无法核清的弱证据或恢复失败均阻止上线。迁移事务失败保留原表；切换后回退须禁新替换、排空 pending、在线备份最新 v2，旧镜像仅只读，不用迁移前备份覆盖后续交接。
