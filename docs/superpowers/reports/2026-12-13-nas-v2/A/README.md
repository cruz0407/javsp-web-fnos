# 路线 A：生产观测与可重复基准

- 基线：`a39484325a7ad2dd65b9e63481904b411d3de157`（`cruz0407/javsp-web-fnos` main，工作树干净）
- 候选：`perf/nasv2-A-observability`，报告数据采集时的 tip `91555beb51cf05e72138e7d23523fd612500fb4e`
- 业务代码未改动：基线与候选的 `javsp_web/`、`frontend/src/` 同为 `a394843` 内容；候选只增加基准脚本与测试，因此本次是 A/A 噪声标定，不是优化前后对比。
- 只读采样通道：`trim-cli --host 192.168.5.250 --tls-insecure`。默认 SSH `BatchMode` 未认证（`Permission denied (publickey,password)`），未尝试密码、未读取密钥、未改 SSH 配置。

## 交付文件

| 文件 | 内容 |
| --- | --- |
| `scripts/bench_nas_v2.py` | 新增基准脚本；`--help`、`--make-fixtures`、`--orchestrate`、`--compare`、内部 `--child`/`--serve` |
| `tests/test_bench_nas_v2.py` | 行为锁定：默认 303/1k/10k、夹具 manifest、共享输入 SHA256、随机交替、最近秩分位 |
| `docs/superpowers/reports/2026-12-13-nas-v2/A/baseline.json` | 基线三档 × 3 轮匿名原始结果 |
| `docs/superpowers/reports/2026-12-13-nas-v2/A/candidate.json` | 候选三档 × 3 轮匿名原始结果 |
| `docs/perf/154/nasv2/` | 生产只读证据、旧基准基线、A/A 对照表 |

## 生产只读采样

容器与镜像（原始投影：`docs/perf/154/nasv2/container-projection.json`、`images-projection.json`）：

| 项 | 值 |
| --- | --- |
| 容器 | `javsp-web-fnos`，running，`Up 14 minutes` |
| 镜像 | `ghcr.io/cruz0407/javsp-web-fnos:sha-a394843`，ImageID `sha256:5b317f51aaf9…4261c`，revision label `a39484325a7a…`，构建时间 `2026-12-12T21:12:32Z` |
| 版本 | `/health` = `1.1.43`（8090 与 8091 一致） |
| 特权 / 设备 | privileged=false；`/dev/dri/renderD128`、`/dev/fuse` 均为 rwm；无 CapAdd/CapDrop、无 docker.sock |
| 端口 / 网络 | 8090、8091 → 主机同端口；`javsp-web-fnos_default`；restart `unless-stopped` |
| 挂载 | 5 个，其中 1 个只读 bind；未记录宿主机路径明细 |
| 镜像体积 | 15 个镜像中，应用各 tag 约 1.238 GiB；`a394843` digest `sha256:9359e824…` |

端口健康与静态资源：同一目标 6 次串行、新 TCP 连接、`Accept-Encoding: identity`
（原始：`docs/perf/154/nasv2/http-serial.json`）：

| 入口 | 状态 | p50 / p95 ms | 响应字节 | ETag |
| --- | --- | --- | --- | --- |
| http 8090 `/health` | 200 | 30.54 / 36.95 | 34 | – |
| http 8090 `/` | 200 | 30.19 / 34.06 | 673 | `ae0998922b1b63c8b3d72b8f9ccef320` |
| http 8090 `/assets/next/app.js` | 200 | 38.97 / 47.60 | 329510 | `c880c7d89628a15711dc083655fd94cc` |
| http 8090 `/assets/next/app.css` | 200 | 30.83 / 37.98 | 89499 | `f9b9b94104190cbf88b0a99c612a50ca` |
| http 8090 `/login` | 200 | 29.98 / 32.49 | 2438 | – |
| https 8091 `/health` | 200 | 77.09 / 90.75 | 34 | – |
| https 8091 `/` | 200 | 77.63 / 91.85 | 673 | 同上 |

60 秒空闲样本（`idle-60s.json`）：窗口 `06:04:59Z–06:05:59Z`，无 HTTP 请求；
容器内 4 个进程（supervisor、Xvfb、x11vnc、server）CPU 时间增量均为 `0.000 s`，
低于 `docker container top` 的 10 ms 分辨率。NAS 主机 i5-6400/4 线程/16 GiB，
窗口前后 1/5/15 分钟负载 `0.13/0.28/0.40` → `0.05/0.23/0.38`，busy 0%。
容器 RSS 未测：`trim-cli docker container stats` 返回
`appcgi.dockermgr.containerStats errno 52428800`，`monitor proc-info` 返回
`errno 100030001`；按边界未 exec 容器或读取 `/proc`。

## 冻结夹具与共享输入

`--make-fixtures` 生成三档真实磁盘文件、进程内假媒体服务器和 SQLite 库；每档数据库
在采集前复制并校验 SHA256，媒体树复用同一目录（`.built` 标记防止重写）：

| 档位 | 记录数 | 远端条目 | DB 字节 | DB SHA256 | 媒体树 SHA256 |
| --- | --- | --- | --- | --- | --- |
| 303 | 310 | 106 | 1,462,272 | `b51d871f…5c8ac918b` | `3cbb9a0e…6b7e4b8092b` |
| 1000 | 1021 | 280 | 4,665,344 | `8aebbd52…700830ca3` | `5a02253b…6a41bb92a54` |
| 10000 | 10201 | 2530 | 46,194,688 | `65e3e601…656c093d08` | `602db36b…be1897bcb5` |

共享输入 SHA256（代码 revision + 夹具 manifest + 脚本 SHA256，两角色一致）：
`2e1c2e2c6fac2b04589ddad12d631217f194e21e591aad23bfbff09e08bbbbef`。

## 复现命令

```sh
# 1) 冻结夹具（一次；可复用）
python scripts/bench_nas_v2.py --make-fixtures /tmp/nasv2-fixtures --sizes 303 1000 10000

# 2) 基线/候选独立进程、每档 3 轮、随机交替、含浏览器
PLAYWRIGHT_MODULE=<playwright-package> \
python scripts/bench_nas_v2.py --orchestrate \
  --baseline-root /path/to/javsp-baseline --candidate-root /path/to/javsp-candidate \
  --fixtures /tmp/nasv2-fixtures --sizes 303 1000 10000 --rounds 3 --seed 0 \
  --iterations 30 --clients 1 5 --browser \
  --output-dir docs/superpowers/reports/2026-12-13-nas-v2/A

# 3) 对照表
python scripts/bench_nas_v2.py --compare baseline.json candidate.json
```

每个 `(角色, 档位, 轮次)` 是一个独立子进程：重新构造进程内假媒体服务器与临时数据目录，
从冻结 DB 复制后运行，结束即删除；媒体树与 manifest 不重写。顺序由 `--seed` 决定，
3 轮为 `baseline→candidate` ×2 与 `candidate→baseline` ×1。热请求每档 30 次，10k 档
数据库/冷构建迭代降为 3 次；浏览器每轮 5 次冷页面加载。

## 结果（3 轮中位数）

完整字段见两份 JSON。`p50/p95` 为每轮内 30 次（10k 冷路径 3 次）请求分位，再取 3 轮中位数；
`min–max` 为三轮 p50 的波动范围。时间为墙钟，CPU 为进程 CPU 秒，RSS 为单次调用前后
进程 RSS 增量（正负均保留，中位数接近 0 表示复用缓存后无新增分配）。

### 303 条

| 阶段 | 基线 p50/p95（min–max） | 候选 p50/p95（min–max） | SQL/次 | stat/次 |
| --- | --- | --- | --- | --- |
| db_catalog | 11.64/15.99（10.37–13.67） | 9.26/13.87（8.23–10.76） | 3 | 2 os.stat |
| file_checks | 7.38/9.66（5.92–10.01） | 6.53/9.84（5.79–12.01） | 0 | 304 |
| page_build_hot | 14.76/18.93（14.69–15.17） | 16.06/23.38（13.63–17.35） | 3.07 | 315 |
| page_build_cold | 42.07/42.83（36.33–46.04） | 59.98/64.11（34.00–94.48） | 7 | 324 |
| serialize | 0.45/0.75 | 0.34/0.57 | 0 | 0 |
| etag_sha256 | 0.35/0.64 | 0.34/0.84 | 0 | 0 |
| API hot 200 | 20.28/25.73 | 22.27/28.26 | – | – |
| API hot 304 | 19.78/26.27 | 23.44/36.62 | – | – |
| 浏览器首卡 | 933.1/1099.4 | 931.1/1101.9 | – | – |

### 1000 条

| 阶段 | 基线 p50/p95（min–max） | 候选 p50/p95（min–max） | SQL/次 | stat/次 |
| --- | --- | --- | --- | --- |
| db_catalog | 35.30/59.85（35.01–35.94） | 40.74/74.83（35.75–56.32） | 3 | 2 os.stat |
| file_checks | 25.51/33.95（24.81–25.52） | 30.96/38.72（26.29–31.38） | 0 | 1001 |
| page_build_hot | 37.96/54.09（31.19–38.33） | 38.22/44.53（31.66–45.46） | 3.13 | 1012 |
| page_build_cold | 125.36/147.46（101.20–126.15） | 129.42/171.12（111.08–179.44） | 7.67 | 1022 |
| serialize | 0.46/0.52 | 0.46/0.64 | 0 | 0 |
| etag_sha256 | 0.41/0.52 | 0.44/0.63 | 0 | 0 |
| API hot 200 | 45.36/52.26 | 45.53/50.17 | – | – |
| API hot 304 | 44.09/60.01 | 43.78/55.01 | – | – |
| 浏览器首卡 | 958.7/1118.9 | 943.5/1105.0 | – | – |

### 10000 条

| 阶段 | 基线 p50/p95（min–max） | 候选 p50/p95（min–max） | SQL/次 | stat/次 |
| --- | --- | --- | --- | --- |
| db_catalog | 561.17/575.77（455.14–730.37） | 508.99/551.58（452.37–767.53） | 3 | 2 os.stat |
| file_checks | 268.21/316.36（250.32–569.82） | 289.82/331.51（243.16–320.38） | 0 | 10001 |
| page_build_hot | 345.46/364.41（263.57–421.21） | 338.28/485.56（330.01–465.10） | 3.67 | 10013 |
| page_build_cold | 2139.73/2219.14（2078.18–2313.01） | 2093.35/2546.58（1710.58–2300.55） | 9 | 10023 |
| serialize | 0.48/0.60 | 0.52/0.55 | 0 | 0 |
| etag_sha256 | 0.46/0.51 | 0.32/0.40 | 0 | 0 |
| API hot 200 | 399.59/504.51 | 329.70/419.45 | – | – |
| API hot 304 | 412.08/496.36 | 419.93/521.30 | – | – |
| 浏览器首卡 | 993.7/2699.7 | 998.7/2459.9 | – | – |

响应字节稳定：303 档 37,470 B；1000 档 37,703 B；10k 档 37,842 B。
浏览器 1440×900 每页 12 张卡片；`first_card` 从导航开始到首卡挂载，
`settled` 再等两帧。10k 的 p95 尾部受共享机器负载影响明显。

并发与锁（2 秒窗口，同进程多线程；原始值见 JSON）：

| 档位 | 角色 | 1 客户端 p95 | 5 客户端 p95 | 5 客户端 max | collection 锁等待 |
| --- | --- | --- | --- | --- | --- |
| 303 | 基线 / 候选 | 17.20 / 24.12 | 71.98 / 71.43 | 121.37 / 113.42 | 0 次 / 0 ms |
| 1000 | 基线 / 候选 | 48.00 / 47.45 | 183.61 / 183.77 | 326.05 / 228.14 | 0 次 / 0 ms |
| 10000 | 基线 / 候选 | 1922.36 / 2728.38 | 1605.92 / 1885.39 | 1738.82 / 1901.66 | 0 次 / 0 ms |

1 客户端 p95 在 10k 档约等于窗口内最后一个请求的最大值（2 秒内约 7 个请求），
不能当作稳态 p95；锁等待为 0 表示集合缓存命中路径未出现 >0.5 ms 的等待。

## 机器负载表

本机 AMD 12 逻辑核 / 64 GiB，Windows 11 10.0.26300，Python 3.12.10，SQLite 3.49.1，
Node 24.16.0，Playwright Chromium 1.58。计划要求“重基准独占机器”，实际采集时同一工作站
还有其他 Orca worker 与本地任务，CPU 占用不能清零，原始 JSON 逐进程记录 `load.start/end`：

| 档位 | 基线 CPU% 范围 | 候选 CPU% 范围 | 内存占用% 范围 |
| --- | --- | --- | --- |
| 303 | 42.0–92.5 | 34.7–71.6 | 40.5–42.3 |
| 1000 | 49.0–81.7 | 67.5–89.9 | 37.4–43.3 |
| 10000 | 57.9–96.5 | 56.9–85.2 | 42.6–48.4 |

A/A 噪声因此可量化：同代码同夹具的 3 轮中位数差异在 303 冷构建 +42.6%、
10k 热 API −17.5%，但各自区间重叠；后续路线判断收益时要先对比该噪声底，
不能把本轮差异当成优化或退化。原始逐轮值（含 min/max）保留在 JSON 的 `aggregate` 与
`runs` 中，未挑选最快一轮。

## 测试与红测

先写 `tests/test_bench_nas_v2.py` 并运行：脚本尚不存在时 6 项全部失败
（`FileNotFoundError: …/scripts/bench_nas_v2.py`），随后实现使 6 项通过。
最终检查命令与结果：

```sh
python -m pytest -q tests/test_bench_nas_v2.py
# 6 passed
python scripts/bench_nas_v2.py --help   # 0，含 --sizes/--baseline-root/--candidate-root/--fixtures/--rounds/--output-dir
```

旧基准 `scripts/benchmark_library.py --sizes 303 1000 10000` 的基线结果另存
`docs/perf/154/nasv2/library-baseline-a394843.json`，用于与 #154 的 84/1k/10k 数据衔接；
本轮新脚本把“数据库 / 文件检查 / 序列化 / 传输 / 浏览器”分开计量。

## 未测项与边界

- 生产受限端点（片库、详情、任务页）未测：没有合法登录态，未登录或复用他人会话。
- 容器 RSS、per-container stats、NAS 内 `SQLite` 只读核对未测：统计 API 报错，SSH 未认证；未 exec 容器、未读 `/proc`。
- 未做生产写入、扫描、重刮、重启、清缓存、装包或镜像/工作区删除。
- 浏览器阶段复用工作区已构建的 `javsp_web/web/assets/next`（由 `npm --prefix frontend run build` 生成，gitignore）；基线代码根无本地 dist，因此静态资源取自同一份候选构建产物，前端源码两角色相同（`a394843`）。
- 并发窗口为 2 秒、每档 1/5 客户端；不是压测，也不代表多进程 uvicorn。
- 机器未独占，10k 档 p95/冷构建尾部存在明显外部负载噪声。
- 夹具是合成 1 字节视频与进程内假媒体服务器，不代表真实 NAS I/O、文件系统缓存或真实媒体服务器延迟。

## 回退

路线 A 不修改业务代码、生产容器或 NAS。回退即删除分支
`perf/nasv2-A-observability` 或 revert 以下提交，代码树回到
`a39484325a7ad2dd65b9e63481904b411d3de157`；基线容器不受影响。

- `11b87d7` test: 行为锁定测试
- `bbcbc9f` perf(bench): 基准脚本
- `277bb7b` fix(bench): 关闭临时输出句柄
- `91555be` fix(bench): 标注轮次并保留波动区间