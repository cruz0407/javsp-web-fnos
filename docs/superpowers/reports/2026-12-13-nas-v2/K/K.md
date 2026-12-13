# K 爬虫插件与回归可信度（2026-12-13）

- 基线：`a39484325a7ad2dd65b9e63481904b411d3de157`
- 分支：`cruz0407/nasv2-K`（未另起分支，未推 main、未更新 latest、未部署）
- 改动提交：
  - 测试 `ec532c1155c0b0e506c10e7ed2861c9ae48a5646`（`test(crawler): pin version identity invalidation and real disk reads`）
  - 实现 `21dd72612a91033c95e6f9b2ff3718113120a331`（`fix(crawler): key version cache on file identity, not mtime and size`）
- 计划原件：`C:/Users/CRUZ/.orca/bots/gptbot/docs/superpowers/plans/2026-12-13-javsp-nas-v2.md` §3K
- 机器可读：`baseline.json`、`candidate.json`、`failures.json`

## 一、缺陷与复现

`a1e9530d` 的版本结果缓存以 `（路径, mtime_ns, size）` 为键。复现步骤与结果（临时目录，未提交）：

1. 建 `x.py` 写入 `a = 1`，调用 `_file_version` 预热；
2. 新文件写 `a = 2`，`os.utime` 恢复原 `mtime_ns`，`os.replace` 覆盖原路径；
3. 修复前 `_file_version` 返回旧哈希 `d49f8f6e…`，文件实际哈希为 `5c21e66a…`。

替换后的 inode 与变更时间都已改变，旧键只看 mtime+size 因此不失效。同长度原地改写会更新 mtime（本机实测可失效），但同样不能只靠 mtime+size 证明内容未变。

## 二、改动

1. **身份**：缓存值为 `（签名, 事实）`，签名是 `（st_dev, st_ino, st_size, st_mtime_ns, 变更时间）`。
   - POSIX 用 `st_ctime_ns`（写入与元数据变化必变，`utime` 无法恢复）。
   - Windows 的 `st_ctime_ns` 是创建时间，改用 NTFS `ChangeTime`（`GetFileInformationByHandleEx`）。实测同长度改写并恢复 mtime 后 `ChangeTime` 仍前进。
   - 取不到变更时间的文件系统一律不缓存，按次重读。
2. **显式刷新**：新增 `invalidate_version(path)`；`reset_version_cache()` 仍清空全部。
3. **锁范围**：全局锁只保护字典和单飞表。内容读取与 AST 解析在锁外；同文件并发只读一次（per-file single-flight），不同文件互不阻塞。
4. **真实读盘**：`_version_source` 一次打开、一次读取，同一份字节同时算 SHA-256 和 AST 复制扫描；哈希与 AST 不再各读一次盘。`source_supports_copy` 接受已读字节。
5. **加载一致性**：`load_effective_crawler` 用解析摘要校验已加载模块，不一致时丢弃模块并由装载器重载；装载器清理按 mtime+size 命名的过期字节码缓存，`_file_stamp` 也加入 dev/inode/ctime。
6. **夹具**：实时测试失败时自动回写的两个 javdb 夹具恢复为中性空值，只保留新增的 `preview_pic_groups` 字段；仓库内不出现抓取到的日文标题、外站 URL 或 HTML。

## 三、前后值

`tests/bench_crawler_resolution.py --conflicts 8 --tasks 3 --json`，16 个同名文件，一次任务快照 = `ensure_same_name_decisions` + `source_choice_map`。

| 指标 | 基线 `a3948432` | 候选 `21dd7261` |
|---|---|---|
| 冷快照中位 | 693.49 ms（首次磁盘缓存冷） | 79.07 ms（5 进程：85.88/66.33/91.77/68.40/79.07） |
| 热快照 | 97.83–109.37 ms | 3.75–6.92 ms（5 组） |
| 每任务内容读取 | 64 次（32 哈希 + 32 AST，各整读一次） | 冷 16 次，热 0 次 |
| 每文件哈希/扫描 | 4 次（每遍各 2 次，任务内两遍） | 每遍 1 次，跨任务复用 |
| 重复读取 | 16 个文件重复 | 0 |

代价：Windows 热路径每次解析多做一次属性句柄以读 `ChangeTime`，比 `a1e9530d` 的 mtime+size 缓存（2.6–3.2 ms）慢约 2 ms；内容读取仍为 0，整体仍比基线快约 20 倍。不缓存时以正确性优先。

## 四、回归与边界用例

`tests/test_crawler_resolution_cache.py`（11 项）覆盖：

- 同一任务每文件一次内容读取，第二任务零读取；
- 保时替换（同路径、同大小、同 mtime、新 inode）重新哈希，哈希与 AST 各一次；
- 同长度原地改写重新哈希；
- `invalidate_version` 对未变文件强制重读；
- 缓存结果按值复制，外部篡改不回流；
- 8 线程并发快照每文件只读一次；
- 一个文件读取阻塞时另一文件仍可解析（全局锁内无读盘/AST）；
- 保时替换后 `load_effective_crawler` 返回新源码，`__javsp_source_sha256__` 等于解析摘要；
- 缺失文件不缓存为缺失。

## 五、失败分类（#159 的 44 项）

最终树全量 `python -m pytest -q --tb=no`：**43 failed, 1460 passed, 6 skipped, 378 subtests passed（764.59 s）**。逐项清单见 `failures.json`。

历史 44 项（`docs/superpowers/reports/2026-12-13-integration/README.md`）为 40 项实时外站 + 4 项 vendor。本次为 37 项实时外站 + 6 项 vendor：

| 分组 | 数量 | 说明 |
|---|---|---|
| 实时外站 | 37 | airav 521 ×10；javbus 空文档 ×10、TLS ×1；javdb 空文档 ×1、封面 TLS ×1、期望值 ×1；javmenu 期望值 ×4；gyutto 标题期望 ×1；avwiki 空结果 ×2；fanza TLS ×3、连接中断 ×1；prestige TLS ×1；fc2 连接中断 ×1 |
| vendor 确定性 | 6 | 缺 `dist` ×1；`scan_movies` 既有差异 ×2；proxyfree 空代理列表 ×1；`test_avid` 解析差异 ×2 |

vendor 6 项在基线 `a3948432` 的干净归档上逐项复现（`6 failed, 24 passed`），与本路改动无关。历史 4 项 vendor 即缺 dist、两项 `scan_movies`、proxyfree；本分支基线另有 2 项 `test_avid` 差异，同样在基线复现。实时外站集合逐次运行不同，未出现落在 `tests/` 或本路改动文件上的失败。

注意：`test_crawlers.py` 在断言失败时会自动把抓取结果回写到 `vendor/JavSP/unittest/data/*.json`。本次全量运行后已把这 5 个非本路夹具恢复到提交版本，报告提交只含中性内容；后续跑全量需在提交前复查该目录。

## 六、离线契约

`tests/test_crawler_offline_contract.py`（6 项）与 `vendor/JavSP/unittest/test_offline_contract.py`（3 项）全部通过；实时 `test_crawlers.py` 保留独立结果，未被改写或跳过：

- 配置顺序优先，后续来源只补缺；
- FPRE-251 首组 20 条按来源顺序保留；
- 全源空字段时失败，不发布默认值；
- 插件失败不阻塞下一个已启用插件，事件状态依次为 running/failed/running/success；
- 原因脱敏保留诊断但去掉 URL、凭据、代理与内网地址；
- 探活前归一化重复拼写，同名只请求一次；
- 固定 JavBus 详情、AirAV 搜索+详情响应解析（中性占位夹具）；
- 403 按 `cf-mitigated` 证据分为 challenge 与 blocked。

## 七、验证命令

```
python -m pytest -q tests/test_crawler_resolution.py tests/test_crawler_resolution_cache.py \
  tests/test_crawler_offline_contract.py tests/test_copy_crawlers.py tests/test_vendor_loading.py \
  tests/test_sakura_runtime.py tests/test_sakura_plugins.py tests/test_sakura_install.py \
  tests/test_sakura_market.py tests/test_sakura_artwork.py tests/test_sakura_plugin_api.py \
  tests/test_official_crawlers.py tests/test_same_site_crawlers.py
# 192 passed, 5 skipped, 23 subtests passed (52.75 s)

python -m pytest -q --tb=no
# 43 failed, 1460 passed, 6 skipped, 378 subtests passed (764.59 s)

python tests/bench_crawler_resolution.py --conflicts 8 --tasks 3 --json
```

## 八、未验证 / 边界

- Linux/POSIX 的 `st_ctime_ns` 失效路径未在本机执行；逻辑与 Windows 分支同构，但未实跑。
- SMB/NAS 挂载若变更时间粒度粗或不可用，会走“不缓存、按次重读”的保守分支，未在真实 NAS 上测。
- 读取过程中被并发改写只能保证下一次解析看到新内容，不做读取锁。
- 实时外站失败未逐项重试确认站点当前状态；分类依据是异常类型、请求目标与基线同项复现。
- 未验证打包环境（PyInstaller）下的 `ChangeTime` 绑定；绑定失败即退化为不缓存。

## 九、回退

按逆序 `git revert 21dd72612a91033c95e6f9b2ff3718113120a331 ec532c1155c0b0e506c10e7ed2861c9ae48a5646`；报告提交单独回退。回退后恢复 `a1e9530d` 的 mtime+size 缓存及其保时替换缺陷。