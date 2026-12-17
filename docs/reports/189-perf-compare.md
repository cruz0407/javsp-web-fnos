# 189 阶段B·B8 CI 同条件前后对比：Python 现版 vs Go 版实测报告

- 分支：`cruz0407/189-b8-perf`（基于基线 `cruz0407/189-go-dev@c60785ad`；工具合并提交 `28350f40` / 目录修复 `656ad499` 已入 `cruz0407/189-go-dev`；**不合 `main`**）
- 只改 CI/脚本/文档：未改 `go/` 与 `javsp_web/` 业务逻辑；未触碰生产镜像、`latest` 或任何生产 tag。
- 交付文件：
  - `.github/workflows/perf-compare.yml`（同 runner / 同夹具 / 同端口先后跑，workflow_dispatch + push 触发）
  - `scripts/gen_perf_fixture.py`（1000 / 10000 部共享夹具：NFO + 小图 + 视频占位 + 复用 `benchmark_library.py` 的 `tasks.db` 行结构）
  - `scripts/bench_perf_compare.py`（Python/Go 基准与体积收集；输出 Markdown + JSON）
  - 本报告（真实 CI 数字回填）
- **真实 CI 运行**：`Perf compare (Python vs Go)` run `#2`，ID `49969573653`，commit `656ad499f6b9e3565fab2f88265670c22b07a65d`，ref `cruz0407/189-go-dev`：
  <https://github.com/cruz0407/javsp-web-fnos/actions/runs/49969573653>
  - `$GITHUB_STEP_SUMMARY` 已由 workflow「Publish comparison table to the run summary」写入完整对比表；
  - artifact `perf-compare` 已确认可下载，包含 `perf-compare.md`、`perf-compare.json`（全部原始样本）、`sizes.json`、`runner-spec.json`、`fixture-manifest.json`、`logs/*.log`（共 21 个文件）。
- 运行历史：首跑 `#1`（`49968783751`，commit `28350f40`）基准全绿但 artifact 未上传——`.perf-out/` 是隐藏目录而 `upload-artifact@v4` 默认 `include-hidden-files: false`；已把输出/夹具目录改为非隐藏 `perf-out/`、`perf-fixtures/` 并复跑 `#2`。

---

## 1. 关键结论（全部为 CI 同 runner 实测）

| 维度 | 1000 部 | 10000 部 | 结论 |
| --- | --- | --- | --- |
| 冷启动到 `/health` 200（中位，3 次） | Py **557.4ms** → Go **21.3ms**（**+96.2%**） | Py **577.7ms** → Go **21.5ms**（**+96.3%**） | Go 冷启动快约 26 倍，且不随夹具规模增长 |
| 空闲常驻 RSS（VmRSS） | Py **86.3 MiB** → Go **31.2 MiB**（**+63.9%**） | Py **86.4 MiB** → Go **37.2 MiB**（**+56.9%**） | Go 空闲内存约为 Python 的 1/3～2/5 |
| 热 overview p50（200 次） | Py **5.5ms** → Go **0.9ms**（**+83.7%**） | Py **36.3ms** → Go **4.4ms**（**+88.0%**） | 热态 Go 快 6–8 倍；Python 随规模线性变慢更明显 |
| 热 overview p95（200 次） | Py **6.0ms** → Go **2.6ms**（**+56.5%**） | Py **39.6ms** → Go **14.6ms**（**+63.1%**） | p95 同向显著改善 |
| 5 并发 p95（5×40=200 请求） | Py **22.6ms** → Go **3.5ms**（**+84.4%**） | Py **61.8ms** → Go **12.3ms**（**+80.2%**） | 并发下 Go 优势保持 80%+ |
| 5 并发吞吐 | Py **313.8** → Go **2642.7 req/s**（**+742.2%**） | Py **99.7** → Go **745.6 req/s**（**+647.8%**） | 吞吐提升 6–8 倍 |
| 冷 overview 首请求（中位，3 次） | Py **74.8ms** → Go **109.7ms**（**-46.5%**） | Py **600.1ms** → Go **1069.5ms**（**-78.2%**） | **Go 反而更慢**，列为后续优化项（见 §5） |
| 峰值 RSS VmHWM | Py **98.0 MiB** → Go **48.2 MiB**（**+50.9%**） | Py **175.9 MiB** → Go **209.0 MiB**（**-18.8%**） | 10k 规模 Go 峰值更高（见 §5） |
| ETag / 304 sanity | Py 100%（20/20）· Go 100%（20/20） | Py 100%（20/20）· Go 100%（20/20） | 两侧 ETag 稳定、304 全命中；响应字节数两侧一致 |
| 运行时语言产物 | Python site-packages **183.07 MB** vs Go 二进制 **18.21 MB**（**+90.05%**） | — | Go 语言产物约为 Python 的 1/10 |
| 运行时镜像（压缩层合计） | Python `latest` **490.91 MB** vs Go `go-preview-28350f4` **483.59 MB**（**+7.32 MB / +1.49%**） | — | 公共 Chromium/ffmpeg 层相同，仅 web 层差异 |
| 运行时镜像（`.Size`） | Python **490.93 MB** vs Go **483.61 MB**（+7.32 MB / +1.49%） | — | `docker pull` + `docker image inspect .Size` 实测 |

置信标注：以上除"文档基线"外全部为 **实测**（同一次 CI run、同一 runner、同一夹具；GHCR manifest 与 docker pull 为本次运行现场读取）。

---

## 2. 运行环境与夹具（CI 实测回填）

- Runner：GitHub-hosted `ubuntu-latest`（runner 镜像 `ubuntu26 / 20261129.15.1`）
- CPU：`Intel(R) Xeon(R) 6975P-C`，4 逻辑 CPU；内存 15.3 GiB（16,463,384,576 bytes）；根分区 144.3 GiB
- 内核 / 架构：`Linux 7.0.0-1018-aws` / `x86_64`
- Python 3.12.16（`setup-python@v5`，`pip install -r requirements.txt`）：Pillow 12.3.0、FastAPI 0.168.1、uvicorn 0.58.0、starlette 1.10.0、pydantic 2.14.4；SQLite 3.46.1
- Go 1.22.12（`setup-go@v5`，`CGO_ENABLED=1` + `libwebp-dev` 1.5.0，`go build -trimpath -buildvcs=false -ldflags='-s -w'`）
- 夹具（`scripts/gen_perf_fixture.py`，复用 `scripts/benchmark_library.py` 的 `library_films` / `tasks` 行结构；每部影片含 `.mp4` 占位、`.nfo`、`poster.jpg`、`fanart.jpg`）：

| 规模 | 影片数 | 记录数 | 媒体文件 | 媒体字节 | tasks.db 字节 | media tree sha256 | data tree sha256 |
| ---: | ---: | ---: | ---: | ---: | ---: | --- | --- |
| 1000 | 1000 | 1020 | 4002 | 4,784,899 | 4,763,648 | `dc117410d41d5ed1178069a99433e8146ce4584501f65fae7a4c65c343802c12` | `8259e11942330e6919b4160a169bcedd05d9062a046d5c1471ad1e5031dc229d` |
| 10000 | 10000 | 10200 | 40002 | 47,858,901 | 47,091,712 | `295500c6adced7929bd53a2fda38d7cd4606996efbc514109e5aaf946966f623` | `63343a94bfc3d0cd6fae28a20eb400d48a13352f7f0bd3f6912e25372ef1eaab` |

- 夹具生成器 sha256 `472348ce5e18fc9c798c2f60b7487d5df5e9fd652da818957001da4adfa9dfc4`；`benchmark_library.py` sha256 `c48e8c2e76c9355d8541c22396a435ae1d97adf7df82361f7c288213516094e7`；harness sha256 `1e4db84706b48e12cd45bb480c5e042ba6a7a2c5d68d9418e5438fddef7a100d`。
- 两栈各自使用同一 `size-N/data` 的一份全新副本（启动迁移/写操作互不污染），并共享同一只读 `media-N` 目录（tasks.db 内保存的是该共享树的绝对路径）。

---

## 3. 方法（同条件口径）

- 同一 runner 内依次启动：Python `python -m uvicorn javsp_web.server:app --host 127.0.0.1 --port <p>`；Go `./javsp-go -data-dir <copy> -web-dir javsp_web/web -vendor-dir vendor/JavSP -novnc-dir <tmp> -version <VERSION>`；两侧使用同一组环境变量（`JAVSP_FNOS_BRIDGE_ENABLED=0`、`JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE=0`、`JAVSP_FNOS_RUN_ON_START=0`、`JAVSP_WEB_HEALTH_AUTO_PROBE=0` 等）。
- **同一端口先后跑**：本次 run 使用端口 `54339`；前一进程退出并确认端口释放（连接被拒）后再启动下一个；1000 部顺序 `python → go`，10000 部顺序 `go → python`（交替抵消顺序偏差）。
- 每次启动/测量都使用一份全新的 `size-N/data` 副本。
- **冷启动**：从 `subprocess.Popen` 前计时到 `GET /health` 返回 200，各 3 次取中位；首次冷启动含磁盘缓存冷启动（Python 有一次 778.8ms 偏离）。
- **冷 overview**：`/health` 后登录一次 admin/admin，复用同一会话 cookie；`POST /api/image-search/pause {"paused":true}` 暂停后台图搜首扫，并用 `/proc/<pid>/stat` 等待 CPU 静默（两侧均约 0.5–0.75s）；随后测首个 `GET /api/tasks?view=overview&limit=24`，3 次取中位。
- **热请求**：单条 keep-alive 连接、复用同一 admin 会话 cookie、`Accept-Encoding: identity`；5 次 warmup + 200 次 `GET /api/tasks?view=overview&limit=24`；p50/p95 用最近秩分位。
- **5 并发**：5 线程 × 40 请求（共 200），每线程独立连接并复用同一会话 cookie，屏障同时起跑；记录 p50/p95 与整轮吞吐。
- **ETag / 304 sanity**：取冷响应 ETag，再发 20 次 `If-None-Match` 条件请求统计 304 命中；同时记录 ETag 变体数与响应字节数。
- **空闲/峰值 RSS**：`/proc/<pid>/status` 的 VmRSS / VmHWM，仅统计服务主进程；登录+暂停图搜+CPU 静默后测空闲，完整基准阶段后读高水位。
- **峰值内存口径**：Chromium（浏览器抓取）、ffmpeg 抽帧/转码、`python -m javsp` 爬虫子进程在两栈完全相同，且本基准不触发任务执行，不计入语言差异。
- 说明：Python 以 uvicorn CLI 默认参数启动（默认 access log 开启，写日志文件）；Go 为其默认运行模式（未传 `-no-scheduler`/`-no-task-workers`）；未对任何一侧做性能调优。

---

## 4. CI 实测对比表（artifact `perf-compare.md` 原文）

### 1000 部影片（顺序 python → go，同端口 54339）

| 指标 | Python 现版 | Go 版 | 提升%（Go 相对 Python） | 置信 | 说明 |
| --- | ---: | ---: | ---: | --- | --- |
| 冷启动到 /health 200（中位，ms） | 557.4 | 21.3 | +96.2% | 实测 | 3 次中位；Py 各次 [778.79, 555.73, 557.36] / Go 各次 [22.43, 21.25, 21.34] |
| 冷 overview 首请求（中位，ms） | 74.8 | 109.7 | -46.5% | 实测 | 暂停图搜+CPU 静默后的首个 overview；Py 各次 [74.85, 74.34, 400.21] / Go 各次 [109.67, 110.0, 109.29] |
| 空闲常驻 RSS（MiB） | 86.3 | 31.2 | +63.9% | 实测 | VmRSS，主进程单进程 |
| 峰值 RSS VmHWM（MiB） | 98.0 | 48.2 | +50.9% | 实测 | 完整基准阶段高水位 |
| 热 overview p50（ms） | 5.5 | 0.9 | +83.7% | 实测 | keep-alive、cookie 复用、200 次（warmup 5） |
| 热 overview p95（ms） | 6.0 | 2.6 | +56.5% | 实测 | 200 次样本最近秩分位 |
| 热 overview mean（ms） | 5.6 | 1.1 | +81.0% | 实测 | 同上样本算术平均 |
| 5 并发 overview p95（ms） | 22.6 | 3.5 | +84.4% | 实测 | 5 线程 × 40 请求（共 200），各自连接复用同一 cookie |
| 5 并发吞吐（req/s） | 313.8 | 2642.7 | +742.2% | 实测 | 整轮并发窗口吞吐（提升% 按越大越好计算） |
| ETag / 304 命中率（sanity） | 100.0% (20/20) | 100.0% (20/20) | — | 实测(sanity) | ETag 变体数 Py=1 Go=1 |
| overview 响应字节（sanity） | 32636 | 32636 | — | 实测(sanity) | 两侧变体数均为 1 |
| 登录耗时（ms，辅助） | 35.01 | 40.76 | -16.4% | 实测(辅助) | POST /api/auth/login admin/admin（PBKDF2）；不计入核心指标 |

- 图搜首扫处理：Py `state=paused` / pause_status=200，CPU 静默等待 500.7ms；Go `state=paused` / pause_status=200，CPU 静默等待 500.6ms。

### 10000 部影片（顺序 go → python，同端口 54339）

| 指标 | Python 现版 | Go 版 | 提升%（Go 相对 Python） | 置信 | 说明 |
| --- | ---: | ---: | ---: | --- | --- |
| 冷启动到 /health 200（中位，ms） | 577.7 | 21.5 | +96.3% | 实测 | 3 次中位；Py 各次 [596.93, 576.11, 577.74] / Go 各次 [21.2, 21.84, 21.47] |
| 冷 overview 首请求（中位，ms） | 600.1 | 1069.5 | -78.2% | 实测 | 暂停图搜+CPU 静默后的首个 overview；Py 各次 [600.06, 579.04, 609.86] / Go 各次 [1052.51, 1069.48, 1085.42] |
| 空闲常驻 RSS（MiB） | 86.4 | 37.2 | +56.9% | 实测 | VmRSS，主进程单进程 |
| 峰值 RSS VmHWM（MiB） | 175.9 | 209.0 | -18.8% | 实测 | 完整基准阶段高水位 |
| 热 overview p50（ms） | 36.3 | 4.4 | +88.0% | 实测 | keep-alive、cookie 复用、200 次（warmup 5） |
| 热 overview p95（ms） | 39.6 | 14.6 | +63.1% | 实测 | 200 次样本最近秩分位 |
| 热 overview mean（ms） | 36.7 | 5.9 | +84.0% | 实测 | 同上样本算术平均 |
| 5 并发 overview p95（ms） | 61.8 | 12.3 | +80.2% | 实测 | 5 线程 × 40 请求（共 200） |
| 5 并发吞吐（req/s） | 99.7 | 745.6 | +647.8% | 实测 | 整轮并发窗口吞吐 |
| ETag / 304 命中率（sanity） | 100.0% (20/20) | 100.0% (20/20) | — | 实测(sanity) | ETag 变体数 Py=1 Go=1 |
| overview 响应字节（sanity） | 32755 | 32755 | — | 实测(sanity) | 两侧变体数均为 1 |
| 登录耗时（ms，辅助） | 33.46 | 44.74 | -33.7% | 实测(辅助) | PBKDF2 登录，不计入核心指标 |

- 图搜首扫处理：Py `state=paused`，CPU 静默 500.7ms；Go `state=paused`，CPU 静默 751.0ms。
- 原始逐次样本：`perf-compare.json`（artifact）；热请求原始 p50/p95/mean/min/max、并发逐样本、冷启动 3 次列表均已保存。

### 体积对比（实测）

| 项 | Python 现版 | Go 版 | 差值 / 提升% | 置信 | 来源 / 说明 |
| --- | ---: | ---: | ---: | --- | --- |
| 语言运行时磁盘产物 | site-packages **183.07 MB**（183,069,011 bytes，7076 文件） | `javsp-go` 二进制 **18.21 MB**（18,212,944 bytes） | +164.86 MB / **+90.05%** | 实测 | Python：CI `pip install -r requirements.txt` 后 site-packages 文件合计；Go：`CGO_ENABLED=1 go build -trimpath -ldflags='-s -w'` 产物 |
| 运行时镜像 · 压缩层合计 | **490.91 MB**（490,910,131 bytes），`latest` digest `sha256:7f94af899f7ec0aab621f02aa0cef20ed62a142455f1786a2d564260d798a107` | **483.59 MB**（483,585,662 bytes），`go-preview-28350f4` digest `sha256:c9f812d4fa9383538e2ba096a5962fc7bfa3bddf1a717c59d84ad54815330b16` | +7.32 MB / **+1.49%** | 实测（GHCR manifest） | GHCR `cruz0407/javsp-web-fnos` manifest layers 求和；采集时 `GITHUB_SHA` 对应的 `go-preview-656ad49` 也已发布，字节数同为 483,585,662 |
| 运行时镜像 · 解包 `.Size` | **490.93 MB**（490,928,369 bytes） | **483.61 MB**（483,605,239 bytes） | +7.32 MB / **+1.49%** | 实测（`docker pull` + `image inspect`） | CI 内 `docker pull` 两个镜像后读取 `.Size`，两镜像 `docker` 均返回 ok |
| 文档基线 · Python 镜像 | 压缩层合计 462.20 MB（462,200,470 bytes）/ `.Size` 462.22 MB（462,216,394 bytes）；文档另记录应用 tag 镜像体积约 1.238 GiB（不同口径/时点，非本次运行实测） | — | — | 文档 | `docs/reports/docker-image-size-20261209.md`（main `928474c`，CI `48140274302`，2026-12-09）；`docs/superpowers/reports/2026-12-13-nas-v2/A/README.md` |

> 体积口径：Go 镜像是在 Python 基础运行时之上替换 web 层（去掉 `fastapi`/`uvicorn`/`pystray` 等，加入 Go 二进制），Chromium/ffmpeg/字体等公共层两镜像相同；因此整镜像压缩体积只小 7.32 MB（+1.49%），而"语言产物"口径 Go 只有 Python site-packages 的约 1/10。
> 说明：`docker image inspect .Size` 本次实测为 490.93 MB / 483.61 MB（与压缩层合计只差 config+元数据），与文档中 NAS 侧 `docker ps` 记录的约 1.238 GiB 口径不同；两者均如实列出，建议后续统一口径时不混用。

---

## 5. 发现与待办（如实记录，不在本轮改业务逻辑）

1. **Go 冷 overview 首请求比 Python 慢**：1000 部 109.7ms vs 74.8ms（-46.5%），10000 部 1069.5ms vs 600.1ms（-78.2%），3 次冷测均稳定复现；热态后 Go 反超 6–8 倍。疑似 Go 首次请求加载/解码 10k 行 `library_films` 构建内存目录的路径更重（可能包含重复解码/分配），属于阶段 C Go 侧可优化点（不改业务语义）。
2. **10k 规模 Go 峰值 RSS 更高**：VmHWM 209.0 MiB vs Python 175.9 MiB（-18.8%），而空闲 RSS 仍显著更低（37.2 vs 86.4 MiB）；说明 Go 冷目录加载会有一次较高瞬时分配，建议同上排查（可能与 (1) 同源）。
3. **两栈 ETag 字面值不同但各自稳定**：同一夹具、同一响应字节数（1000：32636；10000：32755）下，Py 与 Go 返回的 ETag 字符串不同（例如 1000 部 Py `W/"909b…"` / Go `W/"396f…"`），但两侧 ETag 变体数均为 1、`If-None-Match` 20/20 全 304。本基准只做 ETag/304 sanity；大夹具（含 copy 重复记录、`film_added`、1020 条 library_films）下的 overview payload 字段差异建议协调者用 `scripts/shadow_compare.py` 在 B9 复核（B5/B6 shadow 已对 2 部影片夹具做过字节级 ETag 断言）。
4. **Python 冷 request 有单次离群值**：1000 部冷 overview 3 次里有 1 次 400.21ms（另外两次 74–75ms），冷启动 3 次里有 1 次 778.79ms（另外两次约 556ms），应是 host 页面缓存/首次磁盘读或调度噪声；已用 3 次中位，且该离群不影响同一次 run 下 Go 的结论。
5. **入口/触发限制（CI 机制事实）**：`workflow_dispatch` 在 GitHub 上只注册默认分支 `main` 上存在的工作流；本任务禁止合 `main`，因此本次真实运行由推送到 `cruz0407/189-go-dev` 的 `push` 触发（`perf-compare.yml` 的 `on.push.branches` 含 `cruz0407/189-go-dev` 与 `dev`，并带 `paths` 过滤）。待该 workflow 进入 `main` 后，可直接：
   `gh workflow run "Perf compare (Python vs Go)" --ref cruz0407/189-go-dev`（并可覆盖 `sizes`、`hot_requests`、`pull_images` 输入）。
6. **同 push 的既有失败**：`docker-fnos.yml` 的 Go tests 在 `189-go-dev` 上仍为失败（`internal/... TestAuditFreshCompressionAndCropZeroWrites`，与本次 B8 无关——B8 未改 Go 代码；`go-preview` 镜像 job 成功）。本 perf workflow 本身全部步骤成功。
7. **首跑 artifact 问题已修**：`#1` 用 `.perf-out/`（隐藏目录）导致 `upload-artifact@v4` 默认忽略；`72060d9a` 改为 `perf-out/`、`perf-fixtures/` 后 `#2` 上传成功（21 个文件）。若后续在 git 历史回看，请以 `#2`（`49969573653`）数字为准。

---

## 6. 复现

CI（当前仓库状态）：

```sh
# 推送到 189-go-dev / dev 且命中 paths，或 workflow_dispatch 后：
gh run list --workflow "Perf compare (Python vs Go)" --limit 3
gh run view <run-id> --log
gh run download <run-id> -n perf-compare -D /tmp/perf-artifact
```

本地等价（Linux/CI 推荐；本机 Windows 无 Go 与 `/proc`，仅验证了 Python 栈与夹具生成）：

```sh
python scripts/gen_perf_fixture.py --output perf-fixtures --sizes 1000 10000
(cd go && CGO_ENABLED=1 go build -trimpath -ldflags='-s -w' -o ../javsp-go .)
python scripts/bench_perf_compare.py \
  --fixtures perf-fixtures --go-binary ./javsp-go --python python \
  --work-dir /tmp/perf-work --log-dir perf-out/logs \
  --runner-spec perf-out/runner-spec.json --sizes-json perf-out/sizes.json \
  --report perf-out/perf-compare.md --json perf-out/perf-compare.json
```

artifact 结构（`#2` 实测）：`perf-compare.md`（本报告 §4 表）、`perf-compare.json`（39,836 bytes 原始数据）、`sizes.json`（2,208 bytes）、`runner-spec.json`（587 bytes）、`fixture-manifest.json`（1,487 bytes）、`logs/{python,go}-{1000,10000}-{cold-0..2,main}.log`（16 个服务日志，Go 主日志 74 bytes，Python 主日志含 uvicorn 访问日志约 36 KB）。

---

## 7. 置信与边界（再次明确）

- **实测**：冷启动、冷 overview、空闲/峰值 RSS、热 p50/p95/mean、5 并发 p95/吞吐、ETag/304 sanity、响应字节数、登录耗时、Go 二进制大小、Python site-packages 大小、GHCR manifest 压缩层合计、`docker pull` 后 `.Size`——均来自本次 CI run 同一 runner、同一夹具、同一端口先后跑。
- **实测(sanity)**：ETag/304 仅证明缓存协商可用，不代表 payload 逐字节等价（需 `shadow_compare.py` 另行断言）。
- **文档**：Python 镜像历史基线 462.2 MB / 约 1.238 GiB 来自仓库既有报告，非本次运行；与本次 `latest`/`go-preview` 现场实测并列展示，不混用结论。
- **非语言差异**：Chromium/ffmpeg/爬虫子进程两栈相同，未计入本表；`image-search` 后台首扫已在两侧同样暂停后测量；runner 的 4 vCPU/15.3 GiB 为 GitHub 托管规格，不同 runner 绝对数值会漂移，但同一 run 内两栈对比有效。
- **数据规模**：夹具为合成 1000/10000 部（NFO+小图+视频占位；无真实 NAS、无外网抓取、无任务执行），与真实影片库在媒体文件大小/图片分辨率上不同，首页 overview 的绝对值会随真实图片解码等差异变化；结论以同 run 相对对比为准。
---

## 8. B9 优化后真实对照（冷首请求 / 10k 峰值 RSS / ETag 跨栈复核）

- 分支：`cruz0407/189-b9-opt`（基于 `go@fb3df734`；**未合 `main`**）
- 优化提交：`0aa57e806b7f815c01499d3af861789910fdcd2d`
- **真实 CI 运行**：`Perf compare (Python vs Go)` `#3`（`workflow_dispatch --ref cruz0407/189-b9-opt`），run ID `49983169586`：
  <https://github.com/cruz0407/javsp-web-fnos/actions/runs/49983169586>
  - workflow 全部 25 个步骤成功；artifact `perf-compare` 已下载并核对（`perf-compare.md` / `perf-compare.json` / `sizes.json` / `runner-spec.json` / `fixture-manifest.json` / logs）。
  - 同条件口径与 §2/§3 完全一致（同一 runner、同一夹具、同端口先后跑、3 次冷测取中位、200 次热请求、5×40 并发、ETag/304 sanity、`/proc/<pid>/status` VmRSS/VmHWM）。

### 8.1 本轮 Runner 与可比性说明

| 项 | B8 基线 run `#2` | B9 优化后 run `#3` |
| --- | --- | --- |
| Runner 镜像 | ubuntu26 / 20261129.15.1 | ubuntu26 / 20261129.15.1 |
| CPU | Intel Xeon 6975P-C（4 逻辑 CPU） | **AMD EPYC 7763（4 逻辑 CPU）** |
| 内核 | Linux 7.0.0-1018-aws | Linux 7.0.0-1020-azure |
| 夹具 | 1000 / 10000 部（生成器 sha256 `472348…`） | 同一生成器与同一夹具规格（`media-1000/10000` tree sha256 与 B8 一致） |

> **可比性**：两次 run 被调度到不同 CPU 型号；同一夹具下 Python 自身绝对耗时也明显变化（1000 冷 overview 74.8 → 110.2ms，10000 600.1 → 916.3ms，热 p50 5.5 → 14.2ms / 36.3 → 118.0ms），说明不能用跨 run 绝对值直接归因。下表同时给出：(a) 同一次 run 内 Python vs Go 对比；(b) Go 相对本 run Python 的比值/方向变化；(c) Go 自身跨 run 绝对值（含 runner 变慢的保守口径）；(d) 内存峰值（与 CPU 主频基本无关，可跨 run 对照）。

### 8.2 冷 overview 首请求：优化前（B8）vs 优化后（B9）

| 指标（中位，ms） | B8 Python | B8 Go | B9 Python（同 run 对照） | **B9 Go（优化后）** | B9 Go 相对同 run Python | B8→B9 Go 绝对值 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 1000 部冷 overview 首请求 | 74.8 | 109.7（Go 慢 1.47×） | 110.2 | **51.6** | **+53.2%（Go 快 2.14×）** | 109.7 → 51.6（**-53.0%**） |
| 10000 部冷 overview 首请求 | 600.1 | 1069.5（Go 慢 1.78×） | 916.3 | **432.1** | **+52.8%（Go 快 2.12×）** | 1069.5 → 432.1（**-59.6%**） |

- 冷 overview 3 次样本（B9 Go）：1000 `[51.56, 61.02, 51.34]`；10000 `[427.13, 442.38, 432.15]`。
- 同 run Python 样本（B9）：1000 `[110.19, 103.43, 241.02]`；10000 `[913.84, 916.29, 924.49]`。
- 结论：**冷首请求已从"Go 比 Python 慢 46–78%"反转为"Go 比 Python 快 53% / 2.1×"**，达到并优于任务目标（持平或更好）；热态/并发优势保持。

### 8.3 10k 峰值 RSS 与其余核心指标（B9 同 run 对照表）

#### 1000 部影片（同 run：python → go，端口 46289）

| 指标 | Python 现版 | Go 优化后 | 提升%（Go 相对 Python） | 置信 | 说明 |
| --- | ---: | ---: | ---: | --- | --- |
| 冷启动到 /health 200（中位，ms） | 861.8 | 21.5 | +97.5% | 实测 | 3 次中位 |
| 冷 overview 首请求（中位，ms） | 110.2 | **51.6** | **+53.2%** | 实测 | 暂停图搜+CPU 静默后的首个 overview |
| 空闲常驻 RSS（MiB） | 86.3 | 30.1 | +65.2% | 实测 | `/proc/<pid>/status` VmRSS |
| 峰值 RSS VmHWM（MiB） | 97.7 | **42.5** | **+56.5%** | 实测 | B8 Go 为 48.2 MiB（-11.8%） |
| 热 overview p50（ms） | 14.2 | 1.5 | +89.4% | 实测 | 200 次（warmup 5） |
| 热 overview p95（ms） | 14.8 | 2.8 | +80.8% | 实测 | 最近秩分位 |
| 热 overview mean（ms） | 14.2 | 1.7 | +88.0% | 实测 | 同上样本 |
| 5 并发 overview p95（ms） | 37.0 | 5.2 | +86.0% | 实测 | 5×40=200 |
| 5 并发吞吐（req/s） | 162.1 | 1539.1 | +849.5% | 实测 | 整轮并发窗口 |
| ETag / 304 命中率（sanity） | 100.0% (20/20) | 100.0% (20/20) | — | 实测(sanity) | 变体数 Py=1 Go=1 |
| overview 响应字节（sanity） | 32636 | 32636 | — | 实测(sanity) | 两侧一致 |

#### 10000 部影片（同 run：go → python，端口 46289）

| 指标 | Python 现版 | Go 优化后 | 提升%（Go 相对 Python） | 置信 | 说明 |
| --- | ---: | ---: | ---: | --- | --- |
| 冷启动到 /health 200（中位，ms） | 878.8 | 41.8 | +95.2% | 实测 | 3 次中位 |
| 冷 overview 首请求（中位，ms） | 916.3 | **432.1** | **+52.8%** | 实测 | 暂停图搜+CPU 静默后的首个 overview |
| 空闲常驻 RSS（MiB） | 86.3 | 30.5 | +64.7% | 实测 | `/proc/<pid>/status` VmRSS |
| 峰值 RSS VmHWM（MiB） | 176.0 | **125.3** | **+28.8%** | 实测 | **B8 Go 为 209.0 MiB（-40.0%）；已不高于 Python** |
| 热 overview p50（ms） | 118.0 | 10.3 | +91.3% | 实测 | 200 次（warmup 5） |
| 热 overview p95（ms） | 122.3 | 20.6 | +83.2% | 实测 | 最近秩分位 |
| 热 overview mean（ms） | 117.6 | 12.1 | +89.7% | 实测 | 同上样本 |
| 5 并发 overview p95（ms） | 142.4 | 25.4 | +82.2% | 实测 | 5×40=200 |
| 5 并发吞吐（req/s） | 37.2 | 329.1 | +784.7% | 实测 | 整轮并发窗口 |
| ETag / 304 命中率（sanity） | 100.0% (20/20) | 100.0% (20/20) | — | 实测(sanity) | 变体数 Py=1 Go=1 |
| overview 响应字节（sanity） | 32755 | 32755 | — | 实测(sanity) | 两侧一致 |

- 峰值 RSS 对照汇总：10k B8 Python 175.9 / Go 209.0（Go **+18.8% 更差**）→ B9 Python 176.0 / Go **125.3**（Go **-28.8% 更优**）；1000 B8 Go 48.2 → B9 **42.5**。两规模 Go 峰值均已低于 Python，且 Go 空闲常驻仍约为 Python 的 1/3。
- 日志：`logs/go-*.log` 主日志仍为空/极小（未新增访问日志），Python uvicorn 日志约 36 KB；两侧后台图搜均 `state=paused`，CPU 静默等待 Py 500.7ms / Go 500.7ms。

### 8.4 本轮优化内容（仅 `go/`，语义与字节 parity 不变）

| 位置 | 问题（定位证据） | 优化 |
| --- | --- | --- |
| `go/internal/contracts/pyjson/parse.go` | 冷 overview 的首要瓶颈：`librarySources.Catalog` 逐行解析 10200 条 `library_films.summary`（约 9.5 MB）+ 3 个路径数组列；原 `encoding/json.Decoder.Token()` 逐 token 分配（benchmark 29.35 MB/s、52,627 allocs/100 条，10k 冷路径约 200 MiB 分配、0.33s CPU） | 手写严格 RFC 8259 保序扫描器（保留 `Number` 原字面量、对象插入序、重复键语义、`\u` 代理对、非法 UTF-8 替换）；新增 `ParseJSONString` 零拷贝子串解析供字符串源使用。10k 摘要解析 29.35 → 101.28 MB/s，allocs 52,627 → 7,136（每 100 条） |
| `go/internal/contracts/pyjson/pyjson.go` | 每个 JSON 对象一个 Go map + keys slice：10k 摘要约 4 万个嵌套对象，每对象 map 桶开销 ~5 KiB/KiB 摘要（冷路径主要分配源与峰值驻留） | `OrderedMap` 改为并行 `keys []string` / `vals []any` 切片（保持顺序、Set 原位更新、Delete 保序、Clone 语义不变；空对象零 map 分配）。本地单次冷 overview 请求窗口总分配 858 → 160 MiB（同 harness，含 GC 与后台图搜窗口，诊断值） |
| `go/internal/httpsrv/library.go` | `pythonCasefold` 每次调用重建 `strings.NewReplacer`（13 对 trie），`normalizePath` 在 `fileKeys`/`folderOf`/`identifierOf` 中每片调用多次：单次冷 overview 的 replacer trie 分配约 280 MiB、CPU ~0.23s | 提升为包级 `pythonCasefoldReplacer`；纯 ASCII 快路径跳过 Replace |
| `go/internal/httpsrv/library.go` | `localCollection` 对每片重复求值 `fileKeys` / `folderOf` / `identifierOf`（union-find 扫描、bucket join、`mediaRecord` 各算一遍），排序比较器每次比较重新读取并构键 | 预计算排序键 slice、每片 `filesCache/folderCache/identCache` 复用；`filmMergeableWith`/`mediaRecordWith` 接受预计算集合（合并后文件存在性按成员并集判断，保持语义） |
| `go/internal/httpsrv/library.go` + `go/internal/wire/adapters.go` | `buildCollection` 对刚由 SQLite 解析出的 owned 行再做一次全量 `Clone()` | 引入 `ownedCatalogSources` 标记；SQLite 适配器声明 `OwnedCatalog() bool` 后直接移交行，内存夹具仍走防御性 Clone。省掉一次 10k 顶层次拷贝 |
| `go/internal/imagesearch/index.go` | **10k 峰值 RSS 主因之一**：后台图搜启动即 `loadFilms` 把全部 10k 行 `summary+payload` 解码为 `[]*imageIndexFilm` 驻留堆上（Python `films()` 是生成器逐条流式），在暂停首扫前已抬高 Go 峰值并抢占冷请求 CPU | `scanStaged` 改为 `forEachFilm` 流式按行（128 行分块）解码并逐片 `scanFilm`，与 Python 生成器语义一致；暂停检查在首个 checkpoint 生效，不再物化整库 |
| `go/internal/mediaservers/cache.go` | 同款 `pythonCasefold` 每次重建 Replacer（媒体目录合并路径，媒体库场景） | 提升为包级 `pythonCasefoldReplacer` + ASCII 快路径 |

### 8.5 ETag 跨栈复核与决策（`shadow_compare.py` + 大夹具直测）

**复核方法**

1. `scripts/shadow_compare.py`（2 部影片确定性夹具，两栈并排运行）：
   - `GET /api/tasks?view=overview`（payload + ETag + 304）：**PASS（byte 级）**，两栈 ETag 均为 `W/"84138d374fae01fc12273f094947636e9296d58d68585d4a5f6add89d3a027e4"`、响应 4368 B、body sha256 完全一致，`If-None-Match` 两侧均 `304` 且 304 ETag 一致；
   - `overview-groups?by=library` / `by=actress`（payload + ETag + 304）：**PASS（byte 级）**；
   - 汇总：`gating_fail = 0`；`pass 51`，仅 1 个非 gating 失败为既有 B6 已知 `/api/presets` YAML 文本缩进/引号格式差异（与本次改动无关），2 个 Windows-only 的 `revision` st_dev/st_ino SKIP（Linux CI 严格比较）。
2. 大夹具（1000 / 10000，`gen_perf_fixture.py` 生成，与 perf-compare 同一夹具）跨栈直测：同夹具 `size-N/data` 各自副本、同 media、按 pending 流程登录/暂停后取首个 overview 响应：
   - 1000：Go ETag `W/"691602…"`（bytes 32180） vs Python `W/"33f64d…"`（bytes 32180）；**两侧 ETag 均等于各自响应 body 的 sha256**（Go `sha256(body)=691602…`，Python `sha256(body)=33f64d…`）；
   - 10000：Go `W/"567db2…"`（bytes 32299） vs Python `W/"6f7e30…"`（bytes 32299），同样各自等于 body sha256；
   - 把两栈 body 中"当前时间窗口内的 ISO 时间戳"统一替换为 `<TS>` 后，**1000 与 10000 的 Go/Python payload 均逐字节相等（`normalized equal True`）**；差异仅是 payload 内 `collection` 自动判定写入的 `updated_at`（评估时刻生成，例如 1000：Go `2026-12-17T05:19:20+00:00` vs Py `05:19:22+00:00`；10000：Go `05:22:14+00:00` vs Py `05:22:17+00:00`，因为顺序启动相隔 2–3 秒）。
   - 两侧 `If-None-Match` 条件请求（CI sanity 20/20）：Python 100%、Go 100%；ETag 变体数均为 1（进程内稳定）。

**结论与决策**

- **算法已经一致，不存在需要"对齐到 Python"的算法差异**：两栈都使用弱 ETag `W/"<exact payload UTF-8 bytes 的 SHA-256 hex>"`（Go `httpsrv.ETagForPayload`；Python `server._etag_json` / `library._json_parts`）；2 部影片同秒启动时两栈字面值完全相同（`shadow_compare` 已断言）。
- 大夹具字面值不同的**根因是 payload 内含实时生成的时间戳**（collection 自动判定 `updated_at`），与 ETag 算法无关；且两栈顺序运行天然相差数秒，同一进程内 ETag 稳定（变体 1、304 100%）。
- **决策：不改 ETag 算法，接受跨栈升级切换后的首次全量拉取（一次 200），随后恢复 100% 304 命中。** 理由：
  1. ETag 算法与 Python 逐字节一致，已通过 `shadow_compare` byte 级断言；
  2. 要让跨栈 ETag 字面值相等只能改动 payload 中的实时时间戳（例如冻结/去掉 `updated_at` 或忽略时间戳哈希），这会同时改变 Python 与 Go 的响应字节/语义，违反 parity 冻结契约，且属于越界改动 Python 业务逻辑；
  3. 前端对 `If-None-Match`/304 的语义不受影响：切换后首个请求拿到新 ETag + 完整 payload（切换本来就需要一次最新数据），之后 304 命中率 100%（CI 两规模 20/20，Go 内部 304 仍 100%）；不存在需要跨栈缓存复用的离线场景。
- 该决策已记录于本节；若未来产品要求"升级零全量拉取"，应作为独立需求评估"payload 时间戳可复现性"（需双栈同步设计，不在 B9 范围）。

### 8.6 验证（本轮）

- `go test ./...`（`CGO_ENABLED=0`，Windows 本机，2026-12-17）：全部包 `ok`（含 `internal/contracts/pyjson`、`internal/httpsrv`、`internal/imagesearch`、`internal/wire`、`internal/javranking` 等）；新增 `TestParseJSONFastParserSemantics` / `TestParseJSONRejectsMalformedInput` 覆盖快速解析器。
- `go vet ./...`：无输出（绿）。
- Linux 构建：`CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags='-s -w'` 成功（产物 18 MB）；CI perf-compare 第 6 步使用 `CGO_ENABLED=1` + `libwebp-dev` 的 Linux 构建成功。
- `scripts/shadow_compare.py --go-binary <built> ...`：gating_fail=0（见 §8.5）。
- CI `Perf compare (Python vs Go)` run `49983169586`：所有步骤 success（含夹具生成、Go CGO 构建、体积采集、基准、artifact 上传）。
- 改动范围：仅 `go/internal/contracts/pyjson/{parse.go,pyjson.go,pyjson_test.go}`、`go/internal/httpsrv/library.go`、`go/internal/imagesearch/index.go`、`go/internal/mediaservers/cache.go`、`go/internal/wire/adapters.go` 与本报告；未改 `javsp_web/` 业务逻辑，未改 `main`，未触碰生产镜像/tag。

---

## 9. B10 优化后真实对照（目录级 stat 快照缓存 + 抽帧任务级 VAAPI 批量初始化）

- 分支：`cruz0407/189-b10-cache`（基于 `go@7d9a2417`；**未合 `main`**）
- 优化提交：`016799fe00c31ed853dc6f0a23da23778b49194a`（`go/` + 基准/夹具脚本；未改 `javsp_web/` 业务逻辑）；分支后续提交 `6a1e0524` 只补测试与文档（与本 run 的生产代码一致）
- **优化后真实 CI 运行**：`Perf compare (Python vs Go)` `#5`（`workflow_dispatch --ref cruz0407/189-b10-cache`），run ID `49995714787`：
  <https://github.com/cruz0407/javsp-web-fnos/actions/runs/49995714787>
  - 全部步骤 success；artifact `perf-compare` 已下载核对（`perf-compare.md` / `perf-compare.json` / `sizes.json` / `runner-spec.json` / `fixture-manifest.json` / `logs/*.log`）。
- **优化前基线（同日、同 workflow、`go@7d9a2417`）**：`Perf compare (Python vs Go)` `#4`（push `cruz0407/189-go-dev`），run ID `49990356665`：
  <https://github.com/cruz0407/javsp-web-fnos/actions/runs/49990356665>
- 同条件口径与 §2/§3 一致（同一 runner 规格、同一夹具生成器、同端口先后跑、3 次冷测取中位、200 次热请求、5×40 并发、ETag/304 sanity、`/proc/<pid>/status` VmRSS/VmHWM）；新增“NAS 模拟 stat 延迟”口径见 §9.3。

### 9.1 本轮 Runner 与可比性说明

| 项 | 基线 run `#4`（`7d9a2417`） | B10 run `#5`（`016799fe`） |
| --- | --- | --- |
| Runner 镜像 | ubuntu26 / 20261129.15.1 | ubuntu26 / 20261129.15.1 |
| CPU | Intel Xeon 6975P-C（4 逻辑 CPU） | **AMD EPYC 9V74 80-Core（4 逻辑 CPU）** |
| 内核 | Linux 7.0.0-1018-aws | Linux 7.0.0-1020-azure |
| Go / Python | go1.22.12 / 3.12.16 | go1.22.12 / 3.12.16 |
| 夹具 | 1000 / 10000 部（`media-N` 每片独立目录） | 同规格，另生成 `grouped` 布局夹具（每 100 片一个目录）用于 §9.3 |

> **可比性**：两次 run 再次被调度到不同 CPU 型号。同 run 内 Python 自身也变化明显（1000 热 overview p50 5.55 → 11.16ms，10000 40.90 → 90.79ms；冷 overview 10000 582.3 → 1014.2ms），Go 的绝对耗时同样整体上浮（1000 热 p50 0.90 → 1.50ms，10000 4.29 → 11.63ms，冷启动 21.2 → 41.7ms），说明**跨 run 绝对值不可直接归因**。因此本节以 (a) 同 run 内 Python vs Go 对比、(b) 同 run / 同二进制 / 同夹具的 NAS 模拟 stat 延迟 A/B（§9.3，可直接归因）为主证据，(c) 跨 run 绝对值仅作方向参考（含 runner 变慢的保守口径）。

### 9.2 同 run 对照：Python 现版 vs Go（B10 优化后，run `#5`）

#### 1000 部影片（顺序 python → go）

| 指标 | Python 现版 | Go 优化后 | 提升%（Go 相对 Python） | 置信 | 说明 |
| --- | ---: | ---: | ---: | --- | --- |
| 冷启动到 /health 200（中位，ms） | 660.9 | 21.3 | +96.8% | 实测 | 3 次中位 |
| 冷 overview 首请求（中位，ms） | 108.8 | **42.3** | **+61.1%** | 实测 | Go 样本 `[228.13, 40.0, 42.33]`（第 1 次为冷 FS 离群值） |
| 空闲常驻 RSS（MiB） | 86.2 | 29.9 | +65.3% | 实测 | VmRSS |
| 峰值 RSS VmHWM（MiB） | 97.8 | **42.5** | +56.6% | 实测 | 完整基准阶段高水位 |
| 热 overview p50（ms） | 11.158 | **1.502** | +86.5% | 实测 | 200 次（warmup 5） |
| 热 overview p95（ms） | 11.538 | 2.717 | +76.5% | 实测 | 最近秩分位 |
| 热 overview mean（ms） | 10.868 | 1.660 | +84.7% | 实测 | 同上样本 |
| 5 并发 overview p95（ms） | 27.896 | 4.204 | +84.9% | 实测 | 5×40=200 |
| 5 并发吞吐（req/s） | 218.5 | 1810.0 | +728.4% | 实测 | 整轮并发窗口 |
| ETag / 304 命中率（sanity） | 100.0% (20/20) | 100.0% (20/20) | — | 实测(sanity) | 变体数 Py=1 Go=1 |
| overview 响应字节（sanity） | 32636 | 32636 | — | 实测(sanity) | 两侧一致 |

#### 10000 部影片（顺序 go → python）

| 指标 | Python 现版 | Go 优化后 | 提升%（Go 相对 Python） | 置信 | 说明 |
| --- | ---: | ---: | ---: | --- | --- |
| 冷启动到 /health 200（中位，ms） | 682.7 | 41.7 | +93.9% | 实测 | 3 次中位 |
| 冷 overview 首请求（中位，ms） | 1014.2 | **357.2** | **+64.8%** | 实测 | Go 样本 `[356.56, 375.34, 357.19]` |
| 空闲常驻 RSS（MiB） | 86.3 | 29.9 | +65.3% | 实测 | VmRSS |
| 峰值 RSS VmHWM（MiB） | 175.7 | **123.1** | +29.9% | 实测 | 仍低于 Python |
| 热 overview p50（ms） | 90.786 | **11.628** | +87.2% | 实测 | 200 次（warmup 5） |
| 热 overview p95（ms） | 94.195 | 23.682 | +74.9% | 实测 | 最近秩分位 |
| 热 overview mean（ms） | 90.939 | 13.258 | +85.4% | 实测 | 同上样本 |
| 5 并发 overview p95（ms） | 109.117 | 30.848 | +71.7% | 实测 | 5×40=200 |
| 5 并发吞吐（req/s） | 48.3 | 291.4 | +503.3% | 实测 | 整轮并发窗口 |
| ETag / 304 命中率（sanity） | 100.0% (20/20) | 100.0% (20/20) | — | 实测(sanity) | 变体数 Py=1 Go=1 |
| overview 响应字节（sanity） | 32755 | 32755 | — | 实测(sanity) | 两侧一致 |

- 相对本 run Python：Go 热态快 7–8 倍、并发快 3–5 倍、冷首请求快 61–65%，两规模一致；B9 已确认的冷首请求/峰值优势保持（本轮绝对值上浮由 runner CPU 变慢解释，见 §9.1）。

### 9.3 NAS 模拟 stat 延迟口径（B10 直接归因证据，run `#5` 同 run 实测）

- 口径：`JAVSP_LIBRARY_STAT_LATENCY_MS=0.2` 让 Go 在**每次可用性探测**（目录签名 stat 与逐路径 stat 都算）前休眠，模拟 NAS 每次 stat 的往返开销；`JAVSP_LIBRARY_STAT_CACHE=off` 还原 B10 之前的逐请求 stat 语义，`on`（默认）为目录级快照缓存。两个开关均是诊断用、默认值即生产行为，因此同一二进制、同一 runner、同一夹具上的 `off`/`on` 对照就是 B10 前后的真实 A/B。
  - 实测单次探测有效开销 ≈ **1.1ms**（Go `time.Sleep` 定时器粒度使 0.2ms 请求实际约 1.1ms；热请求 10000 次探测 / 4 worker ≈ 2.7s 可反推），因此该口径是**保守上限**，不是 0.2ms 的理想值。
- 布局：`film` = 每片独立目录（`media-N/<code>/<code>.mp4`，JavSP 默认，夹具 `size-N/data`）；`grouped` = 每 100 片共享一个目录（`media-grouped-N/gNNN/<code>.mp4`，夹具 `size-grouped-N/data`）。
- 判定 probe 次数（`LibraryCacheStats` 的 `stat_path` / `stat_dir`，单元测试 `TestStatProbeCountsForGroupedAndPerFilmLayouts` 锁定）：`grouped` 冷 = 10000 路径 + 100 目录、热 = 0 路径 + 100 目录；`film` 冷/热都是 10000 路径（单片独占目录的快照只会多一次系统调用，故不缓存）。

| 规模 | 布局 | 缓存 | 首请求（ms） | 热请求中位（ms） | 热请求 p95（ms） | 热请求相对 B10 前 | 置信 |
| ---: | --- | --- | ---: | ---: | ---: | ---: | --- |
| 1000 | film | off（B10 前） | 1115.9 | 270.4 | 271.0 | — | 实测 |
| 1000 | film | on（B10） | 1133.7 | 270.9 | 270.9 | ±0（无收益也无回退） | 实测 |
| 1000 | grouped | off（B10 前） | 1120.6 | 270.4 | 270.6 | — | 实测 |
| 1000 | grouped | **on（B10）** | 1117.4 | **5.2** | 6.2 | **51.6× 更快（-98.1%）** | 实测 |
| 10000 | film | off（B10 前） | 11057.7 | 2697.9 | 2698.6 | — | 实测 |
| 10000 | film | on（B10） | 11244.8 | 2699.6 | 2702.0 | ±0（无收益也无回退） | 实测 |
| 10000 | grouped | off（B10 前） | 11028.1 | 2695.7 | 2704.0 | — | 实测 |
| 10000 | grouped | **on（B10）** | 11164.6 | **65.7** | 72.5 | **41.0× 更快（-97.6%）** | 实测 |

- 热请求样本（grouped/on）：1000 `[6.18, 5.37, 5.22, 5.24, 5.23]`；10000 `[72.5, 66.5, 65.67, 64.03, 63.95]`。
- 冷请求：目录快照必须**填满**（每片至少一次 stat），因此冷首请求在四种组合下都 ≈ 11.0–11.2s（10000）/1.1s（1000），与 B10 前一致；B10 只降低"稳态请求"的 stat 次数，不改变冷请求为取证必须做的首轮探测。
- ETag/304 与响应字节：NAS 场景四个组合的 `If-None-Match` 均 100%，响应字节与对应布局的常规基准一致（film 32636/32755，grouped 32852/32971）；ETag 因 payload 含 `collection` 实时时间戳而在两次运行间不同（§8.5 结论不变，算法未改）。

### 9.4 本轮优化内容（`go/` 相关包 + 基准脚本）

| 位置 | 问题（定位证据） | 优化 |
| --- | --- | --- |
| `go/internal/httpsrv/library_statcache.go`（新）、`library_dirsig_{linux,other}.go`（新）、`library.go` | 可用性判定（`library.py::_available_local_items/_missing_range` 的 Go 移植）对每片每请求 `os.stat` 一次：万片库 10000 次/请求，§9.3 口径下约 2.7s/请求 | 目录级快照缓存：按目录取**签名**（Linux: mtime/ctime/size/ino/dev；其它平台 mtime/size），同目录 ≥2 条受判路径时复用已有判定，每请求每目录只 1 次 stat；签名变化时**只刷新该目录**已知路径（增量失效）；单片独占目录保持逐路径 stat（避免多一次系统调用） |
| 同上 | 失效正确性 | ① 无 TTL：目录签名在位即视为未变，签名一变下一请求即重探（外部删除/替换下一请求生效）；② catalog/media 修订号（集合签名）变化 → 丢弃全部快照重 stat；③ 仅 `ENOENT` 判删，权限/IO 等非 ENOENT 错误永不误删；④ 目录无法 stat（被删/无权限/未挂载）→ 逐路径回落，绝不沿用旧快照；⑤ 快照签名在逐路径探测**之前**采样，任何后续变化必然推动目录签名，不会把陈旧判定永久缓存；⑥ `ClearLibraryCaches()` 一并清空；⑦ 容量上限 16384 目录 / 400000 路径，超出整体回收；⑧ 每 pass 每目录单飞（4 个分片 worker 共享一次目录校验），并发同 generation 请求仍共享一次可用性 pass。诊断计数 `stat_path/stat_dir/stat_reuse/stat_dir_refresh/stat_fallback/stat_revision_drop` |
| `go/internal/httpsrv/server.go` | 目录级探测需要元数据视图 | `Deps.StatInfo func(string) (os.FileInfo, error)`（可选，nil → `os.Stat`），保留 `Deps.Stat` 逐路径注入点；`/health`、路由、payload 均未改 |
| `go/internal/artwork/ffmpeg.go`、`preview.go`、`local_stills.go` | 每帧一次 VAAPI 初始化的历史问题（vaapi-146 报告：约 0.3s/进程，40 帧 ≈ 12s）；B9 时代已按 8 帧分块（5 个进程 / 5 次初始化） | `ExtractFramesBatch`：一次抽帧任务的 attempt-0 帧在**单个 ffmpeg 进程**内完成（预览 40 帧、剧照最多 24 帧 → 1 次初始化，原 5 次 / 3 次）；每帧仍保留自己的 `-ss/-i/-map/-frames:v 1/-vf/-q:v`，输出 JPEG 与分块/单帧完全一致；硬件批次失败即 `degrade()` 并回落原有 8 帧分块软解 + 单帧重试，超时预算按帧数缩放（下限 10s）；`ffmpeg_hwaccel` 探测 TTL 30s、`SetMode`/`Reset` 清缓存语义不变 |
| `scripts/gen_perf_fixture.py` | 现有夹具每片独立目录，无法体现目录级快照收益 | 追加 `grouped` 夹具（`media-grouped-N/gNNN/<code>.mp4`，每 100 片一目录，独立 `size-grouped-N/data` 副本并把 `library_films/tasks/film_added/fnos_bridge.json` 的路径改写到该布局）；原 `media-N` / `size-N/data` 输出**逐字节不变**（§1/§2 摘要与 B8/B9 可直接对照） |
| `scripts/bench_perf_compare.py` | 无 NAS stat 延迟口径 | 新增 `--nas-stat-latency-ms`（默认 0.2，0 关闭）/`--nas-warm-requests`（默认 5）场景与报告 §5 表格：同一二进制在 `film`/`grouped` 两布局下各跑 `cache=off/on`，输出首请求与热请求中位/p95 |

### 9.5 验证（本轮）

- `go test ./...`（`CGO_ENABLED=0`，Windows 本机，2026-12-17）：21 个包全部 `ok`（含新增/改写的 13 个用例）：
  - 可用性缓存：`TestStatCacheHitAndExternalDeletion`（冷 3 路径/1 目录 → 热 0 路径/1 目录 → 外部删除下一请求生效且只重探该目录 3 路径 → 修订号变化重探 2 路径 → 再热 0 路径；非 ENOENT 不误删、目录不可读回落不误删）、`TestStatCacheIncrementalInvalidation`（同目录替换不误删、仅变更目录重探、未变目录 0 重探、修订号全量重探、整目录删除仍判定删除）、`TestStatCachePerFilmDirectoryKeepsOneProbePerFilm`、`TestStatProbeCountsForGroupedAndPerFilmLayouts`、`TestDirOfAndDirSignatureBasics`、`TestConcurrentIdenticalRequestsShareOneStatPass`（热快照 3 并发仅 1 次目录探测）、`TestConcurrentIdenticalRequestsShareOneColdStatPass`（冷 pass 单飞保留）。
  - 抽帧批处理：`TestExtractFramesBatchUsesOneHardwareProcessPerJob`（40 帧 → 1 进程、40 个 `-map`、40 次 `-hwaccel vaapi`）、`TestExtractFramesBatchSoftwareSkipsHardwareSilently`（软解不跑硬件批次）、`TestExtractFramesBatchDegradesOnHardwareFailure`（失败即降级、不再起硬件批次、`Reset`/`SetMode` 清缓存语义）、`TestPreviewJobRunsOneHardwareProcessPerJob`（27 帧预览 1 进程）、`TestPreviewJobFallsBackToChunkedSoftwareWhenHardwareFails`（硬件失败 → 1 次失败批次 + 4 个软解分块，仍完成拼图）、`TestStillsJobRunsOneHardwareProcessPerJob`、`TestFramesCommandMatchesSingleFrameCommandsWithRealFFmpeg`（真 ffmpeg 8.1.2 软解：8 帧单进程与 8 次单帧进程输出 JPEG 逐字节相同）。
  - 回归：`TestCollectionAndResponseCacheBoundsAndRevisionInvalidation`、`TestCollectionRulesAndManualChangesInvalidateETag`、`TestMetricsCacheHalfSecondTTL`（0.5s metrics TTL 保持）、`TestOverviewGoldenParity` 等全部通过（payload / ETag 逐字节未变）。
- `go vet ./...`：无输出（绿，Linux 与 Windows 两套 GOOS 各跑一遍）。
- Linux 构建：`CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags='-s -w'` 成功（20,013,218 bytes）；CI 用 `CGO_ENABLED=1` + `libwebp-dev` 的构建同样成功（run `#5` 步骤 6）。
- `scripts/shadow_compare.py --go-binary <built>`（Windows 本机，2026-12-17）：**gating_fail = 0**，`pass 51 / fail 1（既有 B6 `/api/presets` YAML 格式差异，非 gating）/ skip 2（Windows-only revision SKIP）`，与 §8.5 完全一致（overview payload + ETag + 304 逐字节 PASS）。
- 本机（Windows 10，ffmpeg 8.1.2 软解）新增抽帧批处理实测：40 帧 60s 720p 片段 —— 40 次单帧进程 9.2–11.4s、5×8 分块 3.4–4.6s、**1×40 单进程 3.5–4.3s**；`chunked` 与单进程输出 40/40 逐字节相同。
- CI `Perf compare (Python vs Go)` run `49995714787`：全部步骤 success（含新增 `grouped` 夹具生成、CGO 构建、体积采集、基准、NAS 场景、artifact 上传）；`#4`（基线）同为 success。
- 改动范围：`go/internal/httpsrv/{library.go,library_statcache.go,library_dirsig_linux.go,library_dirsig_other.go,server.go,library_cache_test.go,REPORT.md}`、`go/internal/artwork/{ffmpeg.go,preview.go,local_stills.go,ffmpeg_batch_test.go,ffmpeg_fake_test.go}`、`scripts/{gen_perf_fixture.py,bench_perf_compare.py}` 与本报告；未改 `javsp_web/`、未改 `main`、未触碰生产镜像/tag。

---

## 10. B11 整体进程树内存（含子进程）：Python vs Go 实测

- 分支：`cruz0407/189-b11-treemem`（已由协调者合入 `go@2c9b96c0` / `dev@92a6ecc9`；**不合 `main`**）
- 交付文件：
  - `scripts/bench_tree_memory.py`（`/proc` 进程树 RSS 采样 + loopback mock 站点 + 两栈同条件负载 + Markdown/JSON 报告；`--self-test` 可任意 OS 自检）
  - `.github/workflows/tree-memory.yml`（push `dev` / `cruz0407/189-go-dev` / `cruz0407/189-b11-treemem` + `workflow_dispatch`；artifact `tree-memory` 含 `tree-memory.md`、`tree-memory.json`、`runner-spec.json`、`fixture-manifest.json` 与每栈 `main/bridge/desktop/tasklog/taskconfig` 日志）
  - Go sidecar env parity 最小修复：`go/internal/tasks/queue.go`（commit `a891a0f6`）+ 回归测试 `go/internal/tasks/sidecar_env_test.go`（仅此一处 go 业务改动，其余 go 业务未动；详见 §10.5）
  - 本节回填
- **定稿真实 CI 运行**：`Tree memory (Python vs Go)` `#9`，run ID `50000305385`，commit `30fbf84c4ec675aea1784dc94ee5fcdb79fad9b8`（工作树与 `go@2c9b96c0` 的差异仅 `.github/workflows/tree-memory.yml` 顶部一条注释；即含 **B10** `ebcb22da` + **B11 env 修复** + 本 harness 的 `go` 树）：
  <https://github.com/cruz0407/javsp-web-fnos/actions/runs/50000305385>
  - workflow 全部步骤 success；artifact `tree-memory` 已下载核对（`tree-memory.md/json`、`runner-spec.json`、`fixture-manifest.json`、`logs/*`）。
  - 该 run 两栈均**无任何 workaround**：夹具不写 `crawler-settings.json`、栈环境不注入 `PYTHONPATH`（修复前为跑通 Go 栈曾临时注入，见 §10.5 修复前后对照）。
- 同条件复现 run（B10+env 修复代码，共 4 次 success）：`50000305385`（定稿）、`49999700038`（`dev@92a6ecc9` 同步 go）、`49999570600`、`49999029276`；修复前排障 run：`49995684732` / `49996096834` / `49996676082` / `49997161193` / `49997790750`。

### 10.1 定稿 run 环境与口径

- Runner：`ubuntu-latest`（实测镜像 `ubuntu26 / 20261129.15.1`）；CPU `AMD EPYC 9V74 80-Core Processor`（4 逻辑 CPU）；内存 15.6 GiB（16,759,431,168 B）；内核 `Linux 7.0.0-1020-azure`；Python 3.12.16、Go 1.22.12、libwebp 1.5.0、ffmpeg 8.0.1-3ubuntu2、`/usr/bin/google-chrome` Google Chrome 158.0.8127.88 + `/usr/bin/chromedriver` ChromeDriver 158.0.8127.88、`/usr/bin/Xvfb`（apt 安装 `libwebp-dev pkg-config ffmpeg xvfb` + 尽力安装 `x11vnc`）。
- 夹具：`scripts/gen_perf_fixture.py --sizes 1000`（1000 部；`media-1000` 为每片独立目录，含 `.mp4` 占位/NFO/poster/fanart，`media_tree_sha256 dc117410d41d5ed1178069a99433e8146ce4584501f65fae7a4c65c343802c12`）；生成器 sha256 `436e3150e1c68db460e1fd83f27a6ed929601ffe9d569a744a2b7a069638d7d3`。两栈各用一份 `size-1000/data` 全新副本；每栈另建媒体副本并在每个影片目录补 `preview.jpg`（使 scan 判为“已完成”、不产生离线预览子任务）；负载影片为 32s 合成视频 `FC2-PPV-1234567.mp4`（复制后回填 mtime 到 1 小时前以通过 15s 稳定窗口守卫）。
- 两栈进程构成如实对齐容器入口：Python 栈 = `python -m javsp_web.browser_manager --desktop-supervisor`（Xvfb/x11vnc）+ `python -m uvicorn javsp_web.server:app`（人工验证会话在主进程内，对应 `docker-entrypoint.sh`）；Go 栈 = 同一桌面守护 + `python scripts/go_browser_bridge.py`（Python 会话桥，对应 `docker-entrypoint-go.sh`）+ `./javsp-go`。两栈的 Xvfb、Chromium、ChromeDriver、reaper、`python -m javsp`、ffmpeg 子进程完全相同。
- 进程树口径：扫描 `/proc/<pid>/stat` + `/proc/<pid>/status`；栈成员 = 栈根进程（桌面守护 / 桥 / 主服务）+ 其 PGID 成员 + 全部 PPID 子孙（递归；覆盖 `browser_reaper` 用 `start_new_session` 另起的 ChromeDriver 与 Chromium 整棵子树）；排除基准进程自身、跳过僵尸进程；对树内进程 VmRSS 求和（RSS 合计会重复计共享页，绝对值偏保守，同 run 内两栈可比；报告同时给出每进程 VmHWM）。基础每 0.2s 采样，stills/preview 的 ffmpeg 阶段提速到 0.05s 以捕获短命子进程。空闲 = 启动到 `/health` 200 + 登录 + `POST /api/image-search/pause` + `/proc/<pid>/stat` CPU 静默 + 静默 5s 后 3 次采样中位；高峰 = 整负载窗口内树合计最大采样。
- 负载（两栈同一组 HTTP 调用、不依赖外网，mock 站点为 harness 自起的 loopback HTTP 服务）：① 1000 部已刮削夹具的本地 scan（0 子任务）；② 1 部 FC2 影片 scrape：mock 站点对普通 HTTP 返回 Cloudflare 形态挑战页（`<title>Just a moment...</title>` + `/cdn-cgi/challenge-platform/`，403），`python -m javsp` 因此走人工验证接口开启 Chromium 会话（Xvfb 上有头 Chrome），Chromium 带 `Sec-Fetch-Mode` 的请求获得正常影片页后返回；③ `POST /api/tasks/{id}/stills/generate?count=8`（ffmpeg 抽帧）；④ `POST /api/tasks/{id}/preview?columns=4`（ffmpeg 拼图，轮询到 done）。两栈浏览器环境一致：`JAVSP_GOOGLE_BROWSER_VNC=1`、`JAVSP_BROWSER_UC=0`、`manual_browser_timeout=60`、`retry=1`、`timeout=PT10S`、`sleep_after_scraping=PT0S`、`move_files=false`、`download_subtitles=false`。

### 10.2 定稿 run 关键对照（run `50000305385`，B10+env 修复）

| 指标 | Python 现版 | Go（B10+env 修复） | Go 相对 Python |
| --- | ---: | ---: | ---: |
| 空闲树 RSS 合计（MiB） | 166.5 | 151.3 | **+9.1%**（−15.1 MiB） |
| 高峰树 RSS 合计（MiB） | 1490.0 | 1624.6 | −9.0%（+134.6 MiB，Chromium 波动主导，见 §10.4） |
| 高峰树 RSS · 不含 Chromium/ChromeDriver（MiB） | 386.2 | 401.3 | −3.9%（+15.1 MiB） |
| 高峰 / 空闲 倍率 | 8.95x | 10.73x | — |
| 空闲进程数（树内） | 3 | 4 | — |
| 高峰进程数（最大采样） | 19 | 20 | — |
| 高峰采样数（0.2s + ffmpeg 阶段 0.05s） | 83 | 120 | — |
| 冷启动到 /health 200（ms） | 1113.2 | 21.4 | — |

负载步骤与断言（两栈全绿）：

| 步骤 | Python | Go |
| --- | --- | --- |
| ① 本地 scan（1000 部，已刮削） | succeeded · 1.14s · 子任务 0 | succeeded · 9.06s · 子任务 0 |
| ② scrape（`python -m javsp` + 人工验证浏览器） | succeeded · 12.55s · 子任务 1（`7b77f16cd818`） | succeeded · 12.47s · 子任务 1（`9e028f0fe0a4`） |
| ③ stills（ffmpeg 抽帧） | HTTP 200 · 0.49s · generated=8 · 共 11 张 | HTTP 200 · 0.53s · generated=8 · 共 11 张 |
| ④ preview（ffmpeg 拼图） | done · 0.62s · frames 14/14 | done · 0.76s · frames 14/14 |
| mock 站点请求计数 | `{challenge:1, page:1, image:4}` | `{challenge:1, page:1, image:4}` |
| 子进程角色观测 | main、desktop-supervisor、xvfb、javsp-worker、chromium、chromedriver、browser-reaper、ffmpeg | 同上 + **browser-bridge** |

- Go 栈子进程日志（artifact `logs/go-tasklog-9e028f0fe0a4.log`）无 `ERROR`（仅 Pillow 可选插件 `olefile` 缺失的 DEBUG 提示），结尾为 `刮削完成，相关文件已保存到 … run-go/load/FC2-PPV-1234567/movie.nfo`；Python 栈同款成功日志（`logs/python-tasklog-7b77f16cd818.log`）。
- 删掉的旧口径：§5 中“子进程两栈相同、不计入语言差异”在本节不再适用——本节把两栈**含全部子进程**作为整体测量，并单独给出“不含 Chromium/ChromeDriver”口径。

### 10.3 逐进程 breakdown（定稿 run 快照）

#### 10.3.1 空闲（启动 + 登录 + 暂停图搜 + CPU 静默 + 静默 5s 后）

**Python** 空闲合计 **166.5 MiB**（3 个进程；3 次采样均为 166.5 MiB）

| 角色 | comm | PID | PPID | RSS (MiB) | HWM (MiB) | 命令行 |
| --- | --- | ---: | ---: | ---: | ---: | --- |
| 主服务 | `python` | 3684 | 3646 | 98.5 | 99.4 | `python -m uvicorn javsp_web.server:app --host 127.0.0.1 --port 42331` |
| 桌面守护 (`browser_manager --desktop-supervisor`) | `python` | 3683 | 3646 | 52.1 | 52.1 | `python -m javsp_web.browser_manager --desktop-supervisor` |
| Xvfb | `Xvfb` | 3686 | 3683 | 15.8 | 15.8 | `Xvfb :97 -screen 0 1440x900x24 -ac +extension GLX +render -noreset` |

**Go** 空闲合计 **151.3 MiB**（4 个进程；3 次采样均为 151.3 MiB）

| 角色 | comm | PID | PPID | RSS (MiB) | HWM (MiB) | 命令行 |
| --- | --- | ---: | ---: | ---: | ---: | --- |
| Python 浏览器桥 (`go_browser_bridge.py`) | `python` | 4711 | 3646 | 53.3 | 53.3 | `python …/scripts/go_browser_bridge.py` |
| 桌面守护 (`browser_manager --desktop-supervisor`) | `python` | 4710 | 3646 | 52.0 | 52.0 | `python -m javsp_web.browser_manager --desktop-supervisor` |
| 主服务 | `javsp-go` | 4718 | 3646 | 30.2 | 30.8 | `javsp-go -data-dir …/run-go/data …` |
| Xvfb | `Xvfb` | 4712 | 4710 | 15.8 | 15.8 | `Xvfb :96 -screen 0 1440x900x24 -ac +extension GLX +render -noreset` |

> 空闲差异完全来自语言层与桥：Python 主进程（uvicorn 98.5，内含 browser_manager）vs Go 主进程 30.2 + Python 桥 53.3 = 83.5；桌面守护（52.0–52.1）与 Xvfb（15.8）两栈相同。

#### 10.3.2 高峰（树 RSS 最大采样时刻的快照）

**Python** 高峰合计 **1490.0 MiB**（19 个进程；83 次采样，窗口 14.82s）

| 角色 | comm | PID | PPID | RSS (MiB) | HWM (MiB) | 命令行（截断） |
| --- | --- | ---: | ---: | ---: | ---: | --- |
| Chromium/Chrome [browser] | `chrome` | 3739 | 3731 | 213.6 | 213.6 | `/usr/bin/google-chrome --allow-pre-commit-input …` |
| Chromium/Chrome [gpu-process] | `chrome` | 3778 | 3753 | 158.6 | 158.6 | `/opt/google/chrome/chrome --type=gpu-process …` |
| Chromium/Chrome [renderer] | `chrome` | 3813 | 3754 | 155.4 | 155.4 | `/opt/google/chrome/chrome --type=renderer --top-chrome-webui …` |
| Chromium/Chrome [renderer] | `chrome` | 3837 | 3754 | 141.1 | 141.1 | `/opt/google/chrome/chrome --type=renderer …` |
| 主服务 | `python` | 3684 | 3646 | 126.3 | 126.3 | `python -m uvicorn javsp_web.server:app …` |
| Chromium/Chrome [utility] | `chrome` | 3781 | 3739 | 125.7 | 125.7 | `… --type=utility … network.mojom.NetworkService` |
| Chromium/Chrome [renderer] | `chrome` | 3849 | 3754 | 110.9 | 110.9 | `/opt/google/chrome/chrome --type=renderer …` |
| Chromium/Chrome [zygote] | `chrome` | 3753 | 3739 | 102.6 | 102.6 | `… --type=zygote --no-zygote-sandbox …` |
| Chromium/Chrome [zygote] | `chrome` | 3754 | 3739 | 102.5 | 102.5 | `… --type=zygote …` |
| 刮削子进程 (`python -m javsp`) | `python` | 3718 | 3684 | 72.9 | 81.1 | `python -m javsp -c …/run-python/data/task-config/…yml` |
| 桌面守护 | `python` | 3683 | 3646 | 52.1 | 52.1 | `python -m javsp_web.browser_manager --desktop-supervisor` |
| Chromium/Chrome [utility] | `chrome` | 3794 | 3754 | 47.7 | 47.7 | `… storage.mojom.StorageService` |
| ChromeDriver | `chromedriver` | 3731 | 3730 | 22.9 | 22.9 | `/usr/bin/chromedriver --enable-chrome-logs --port=52371` |
| Xvfb | `Xvfb` | 3686 | 3683 | 21.3 | 21.3 | `Xvfb :97 …` |
| 浏览器 reaper 包装 | `python` | 3730 | 3684 | 12.5 | 12.5 | `python -m javsp_web.browser_reaper -- /usr/bin/chromedriver …` |
| 其它 | `cat` | 3743 | 3739 | 7.0 | 7.0 | `cat` |
| 其它 | `cat` | 3744 | 3739 | 7.0 | 7.0 | `cat` |
| Chromium/Chrome [crashpad] | `chrome_crashpad` | 3746 | 3730 | 4.9 | 4.9 | `chrome_crashpad_handler --monitor-self …` |
| Chromium/Chrome [crashpad] | `chrome_crashpad` | 3748 | 3730 | 4.9 | 4.9 | `chrome_crashpad_handler --no-periodic-tasks …` |

**Go** 高峰合计 **1624.6 MiB**（20 个进程；120 次采样，窗口 22.84s）

| 角色 | comm | PID | PPID | RSS (MiB) | HWM (MiB) | 命令行（截断） |
| --- | --- | ---: | ---: | ---: | ---: | --- |
| Chromium/Chrome [browser] | `chrome` | 4755 | 4747 | 233.7 | 233.7 | `/usr/bin/google-chrome --allow-pre-commit-input …` |
| ffmpeg | `ffmpeg` | 5173 | 4718 | 181.3 | 181.3 | `/usr/bin/ffmpeg -nostdin -hide_banner -loglevel error -ss 3.092 -i …/run-go/load/…` |
| Chromium/Chrome [gpu-process] | `chrome` | 4796 | 4769 | 159.6 | 160.2 | `… --type=gpu-process …` |
| Chromium/Chrome [renderer] | `chrome` | 4852 | 4770 | 149.9 | 150.6 | `… --type=renderer --top-chrome-webui …` |
| Chromium/Chrome [renderer] | `chrome` | 4879 | 4770 | 142.8 | 142.8 | `… --type=renderer …` |
| Chromium/Chrome [utility] | `chrome` | 4799 | 4755 | 134.5 | 135.8 | `… network.mojom.NetworkService` |
| Chromium/Chrome [renderer] | `chrome` | 4891 | 4770 | 112.1 | 112.1 | `… --type=renderer …` |
| Chromium/Chrome [zygote] | `chrome` | 4770 | 4755 | 104.3 | 104.3 | `… --type=zygote …` |
| Chromium/Chrome [zygote] | `chrome` | 4769 | 4755 | 103.8 | 103.8 | `… --type=zygote --no-zygote-sandbox …` |
| Python 浏览器桥 (`go_browser_bridge.py`) | `python` | 4711 | 3646 | 70.9 | 70.9 | `python …/scripts/go_browser_bridge.py` |
| 桌面守护 | `python` | 4710 | 3646 | 52.0 | 52.0 | `python -m javsp_web.browser_manager --desktop-supervisor` |
| Chromium/Chrome [utility] | `chrome` | 4802 | 4770 | 49.5 | 49.5 | `… storage.mojom.StorageService` |
| 主服务 | `javsp-go` | 4718 | 3646 | 44.8 | 62.3 | `javsp-go -data-dir …/run-go/data …` |
| Xvfb | `Xvfb` | 4712 | 4710 | 26.1 | 26.1 | `Xvfb :96 …` |
| ChromeDriver | `chromedriver` | 4747 | 4746 | 23.2 | 23.2 | `/usr/bin/chromedriver --enable-chrome-logs --port=34867` |
| 浏览器 reaper 包装 | `python` | 4746 | 4711 | 12.2 | 12.2 | `python -m javsp_web.browser_reaper -- /usr/bin/chromedriver …` |
| 其它 | `cat` | 4759 | 4755 | 7.0 | 7.0 | `cat` |
| 其它 | `cat` | 4760 | 4755 | 7.1 | 7.1 | `cat` |
| Chromium/Chrome [crashpad] | `chrome_crashpad` | 4762 | 4746 | 5.0 | 5.0 | `chrome_crashpad_handler --monitor-self …` |
| Chromium/Chrome [crashpad] | `chrome_crashpad` | 4764 | 4746 | 4.8 | 4.8 | `chrome_crashpad_handler --no-periodic-tasks …` |

> 完整未截断的逐进程快照与全部采样序列在 artifact `tree-memory.json`（`results.{python,go}.peak.snapshot.processes` 与 `peak.series`）。

#### 10.3.3 各角色高峰 RSS（0.2s 采样窗口内每角色取最大，0.05s 覆盖 ffmpeg 阶段）

| 角色 | Python (MiB) | Go (MiB) | 说明 |
| --- | ---: | ---: | --- |
| 主服务 | 141.1 | 61.5 | Python = uvicorn（内含 browser_manager）；Go = javsp-go 二进制 |
| Python 浏览器桥 | — | 70.9 | 仅 Go：`go_browser_bridge.py`（人工验证会话仍在 Python） |
| 刮削子进程 (`python -m javsp`) | 72.9 | 79.4 | 两栈相同实现（任务队列 spawn） |
| Chromium/Chrome（主进程+renderer+GPU+zygote+utility+crashpad） | 1167.9 | 1237.8 | 两栈相同实现（同一份 Chrome 158 + 同一页面） |
| ChromeDriver | 22.9 | 23.2 | 两栈相同（reaper 包装） |
| 浏览器 reaper 包装 | 12.5 | 12.2 | 两栈相同 |
| 桌面守护 | 52.1 | 52.0 | 两栈相同 |
| Xvfb | 21.3 | 26.1 | 两栈相同 |
| ffmpeg | 176.8 | 181.3 | 两栈相同（stills 8 帧 + preview 14 帧单批进程） |
| 其它（chrome wrapper 的 `cat`） | 14.1 | 14.1 | 两栈相同 |

### 10.4 复现性与波动（B10+env 修复代码的 4 次 run）

| 指标（MiB） | `49999029276` | `49999570600` | `49999700038`(dev) | **`50000305385`（定稿）** | 范围 / 中位 |
| --- | ---: | ---: | ---: | ---: | --- |
| Python 空闲树 | 167.05 | 166.94 | 166.20 | 166.48 | 166.20–167.05（中位 166.71） |
| Go 空闲树 | 152.05 | 151.73 | 151.43 | 151.34 | 151.34–152.05（中位 151.58） |
| Python 高峰树 | 1508.91 | 1470.81 | 1485.96 | 1489.95 | 1470.81–1508.91 |
| Go 高峰树 | 1586.54 | 1489.93 | 1590.65 | 1624.55 | 1489.93–1624.55 |
| Python 不含 Chromium 高峰 | —（该 run 尚未输出此口径） | 545.66 | 379.55 | 386.21 | 379.55–545.66 |
| Go 不含 Chromium 高峰 | — | 311.44 | 407.70 | 401.28 | 311.44–407.70 |
| Chromium 角色高峰 Python / Go | 1188.62 / 1216.15 | 1151.36 / 1171.97 | 1175.46 / 1164.92 | 1167.93 / 1237.81 | 1151.36–1237.81 |
| Python / Go 主服务高峰 | 143.3 / 60.1 | 142.05 / 61.69 | 139.39 / 57.01 | 141.1 / 61.51 | — |
| Python / Go 主服务空闲 | 98.5 / 30.2 | 98.5 / 30.2 | 98.5 / 30.2 | 98.5 / 30.2 | 极稳定 |

**结论（按证据强度排列）**

1. **空闲树（稳定、可归因）**：4 次 run 中 Go 一致比 Python 低 **14.5–15.1 MiB（8.7–9.1%）**。完全来自语言层与桥：Python 主进程 98.5 MiB（uvicorn + browser_manager）vs Go 主进程 30.2 + Python 桥 53.3 = 83.5 MiB；桌面守护（52.0–52.1）与 Xvfb（15.8）两栈逐字节相同。空闲数 3 采样三次一致，波动 < 0.1 MiB。
2. **高峰树由 Chromium 子树主导（不可据此判定语言优劣）**：Chromium 角色高峰 1151–1238 MiB，占整树高峰的 **77–81%**；4 次 run 两栈高峰差值变号（Go 低 3.3% → 高 5.1% / 1.3% / 9.0%），属同一份 Chrome 158 + 同一页面的自身分配波动（Chrome 主进程 213–234、renderer 各 ±10、zygote/GPU/utility 数十 MiB）；**高峰树合计两栈相当（~1.45–1.62 GiB），不能用单次 run 判定 Go 高峰更差或更好**。
3. **不含 Chromium/ChromeDriver 的高峰口径**：两栈主服务 + 其余子进程的高峰基本相当（定稿 run Go +3.9% = +15.1 MiB；4 次 run 方向不一致且受 ffmpeg 单批进程瞬时峰值是否被最大采样命中影响：ffmpeg 角色高峰 Python 173–346 / Go 93–186 MiB）。其内部构成成立：Python 主进程高峰 139–143 vs Go 主进程 57–62 + 桥 70.9 ≈ 128–133（**峰值时两栈主服务层基本打平，Go 的内存优势被 Docker 组合里独立的 Python 桥抵消**）；javsp 子进程、桌面守护、Xvfb、reaper、ffmpeg 同为一份实现，差值在测量波动内。
4. **机制解读**：Go 在**无人工验证**场景保留全部主进程内存优势（对照 §8/§9 的单进程口径：Go 空闲 ~30 MiB vs Python ~86 MiB）；但 `docker-entrypoint-go.sh` 组合下人工验证会话仍由独立的 Python 桥承载（空闲 53.3 / 高峰 70.9 MiB），把 Go 主进程省下的内存吃掉大半，于是**整栈口径下**：空闲 Go 仍低 ~15 MiB，高峰相当。若要让“整栈”复现单进程口径的 ~55–65 MiB 优势，需把人工验证会话迁出 Python（不在本轮范围）。
5. **B10 的影响**：本轮 Go 构建含 B10（`ebcb22da`）；对空闲/整树高峰数字而言，B10 不改变结论（详见 §10.6 按布局分列）。

### 10.5 B11 发现并修复的 Go sidecar env parity 缺陷（修复前后对照）

真实 scrape 负载（`python -m javsp` 子进程 + 人工验证浏览器）首次把 Go 任务队列的 sidecar 环境暴露出来，发现两处与 Python `javsp_web/tasks.py` 不一致的缺陷（均在 `go/internal/tasks/queue.go` 的 `buildEnv`）：

| # | 缺陷 | 修复前 CI 证据（真实日志） | 根因 | 修复（commit `a891a0f6`） |
| --- | --- | --- | --- | --- |
| a | `JAVSP_WEB_DISABLED_BUILT_INS` 传 JSON `null` | run `49995684732` / `49996096834`：Go 栈 scrape 子进程 ~0.5s 退出码 1；`logs/go-tasklog-*.log` 记录 `disabled = set(json.loads(os.environ.get('JAVSP_WEB_DISABLED_BUILT_INS', '[]')))` → `'NoneType' object is not iterable`（`javsp/__main__.py:76`）；mock 站点 challenge 计数 0 | `crawler-settings.json` 缺失或没有 `disabled_built_ins` 键时 `ToStrings(nil)` 得 nil 切片，`DumpJSON(nil)` 编码为 `null`；Python `tasks.py` 恒传 `json.dumps(sorted(set()))` = `[]` | 新增 `disabledBuiltInsJSON()`：缺文件/缺键/`null`/空数组均返回 `[]`（排序后 JSON 数组，永不 `null`） |
| b | 子进程 `PYTHONPATH` 缺仓库根 | run `49996676082`：Go 栈 crawl 与人工验证均成功（`mocklocal: 抓取成功`），随后 `影片刮削失败: No module named 'javsp_web'` | 同处 `buildEnv` 只加 `custom_crawlers`、`vendor/JavSP`、`vendor`；Python `tasks.py` 第三项是仓库根（`Path(__file__).parent.parent`），`python -m javsp` 刮削成功后 `from javsp_web import manual_copy` 等需要它 | 新增 `SidecarRepoRoot()`（`<root>/vendor/JavSP` → 仓库根；非标准布局则选含 `javsp_web/` 的候选）+ `PYTHONPATH=custom_crawlers:vendor/JavSP:vendor:repo根:原值` |
| — | 回归测试 | — | — | 新增 `go/internal/tasks/sidecar_env_test.go`：`TestBuildEnvDisabledBuiltInsIsAlwaysJSONList`（缺文件/缺键/null/显式空/排序名）、`TestBuildEnvPythonPathIncludesRepositoryRoot`（顺序含 repo 根）、`TestSidecarRepoRootFallsBackToDerivedParent`、`TestBuildEnvSidecarChildProcessStartsWithBuiltEnv`（真实 Python 子进程以 `cwd=vendor` + `buildEnv` env 启动，断言 `set(json.loads(...))` 不抛异常且 `javsp_web`/`javsp` 可被 `find_spec` 解析——修复前正对应上述两处 CI 失败） |
| — | 验证 | 修复前需靠 harness 绕过才能跑通 Go 负载（run `49997161193` / `49997790750`：临时写 `crawler-settings.json` 种子 + 注入 `PYTHONPATH`） | — | 修复后**移除全部绕过**：定稿 run `50000305385` 两栈在默认状态下完成全部负载；Go 子进程日志干净并写出 `movie.nfo`；本地 `go vet ./...` 无输出、`CGO_ENABLED=0 go test ./...` 21 包全 `ok`（含 4 个新测试） |

改动范围：仅 `go/internal/tasks/queue.go`（+ 新测试文件）；未改 `javsp_web/`、未改其它 go 业务、未改 `main`。

### 10.6 B10（stat 快照缓存 + VAAPI 批量）在本口径下按布局分列

- 本轮 Go 构建含 B10（`origin/go ebcb22da`，报告 `docs/reports/189-b10-stat-cache-vaapi.md`）。
- **每片独立目录（JavSP 默认布局，本 B11 夹具即此布局：`media-1000/<code>/<code>.mp4`）**：目录级 stat 快照缓存对单片目录退化为逐路径 stat（1:1，**无收益也无回退**；B10 报告 §9.3 的 `film` 行：热请求中位 270.4 → 270.9 ms，±0）。本 B11 的 scan 负载即建立在该布局上，故 B11 的 scan 内存/耗时数字不包含 B10 stat 缓存收益。
- **共享目录大库布局（多片同目录，如 B10 §9.3 的 `grouped`：每 100 片一个目录）**：一次目录快照替代同目录多片重复 stat，B10 stat 缓存的大收益出现在该布局（以 B10 报告 §9.3 实测为准）；B11 未构造共享目录负载，不把跨布局收益计入 §10 表。
- **VAAPI 批量初始化**：仅在启用 VAAPI 硬件加速的抽帧路径生效；CI runner 无 VAAPI 设备，本轮 stills（8 帧单批）/preview（14 帧单批）走软件解码，两栈 ffmpeg 行为一致（见 §10.3.3 ffmpeg 行：176.8 vs 181.3 MiB）。
- 因此 B11 的结论（空闲树 Go −15 MiB / 高峰树由 Chromium 主导、两栈相当）与 B10 的优化方向不冲突：B10 作用于扫描/读取路径的 CPU 与瞬时内存，§10 全部数字均为含 B10 的 Go 构建实测。

### 10.7 置信与边界（B11）

- **实测**：§10.2–§10.4 全部数字来自同一次 run（`50000305385`）同 runner、同夹具副本、同端口先后跑的 `/proc` 0.2s/0.05s 树 RSS 采样与逐进程快照；负载结果、断言、mock 计数、子进程日志来自该 run 的 artifact `tree-memory`（`tree-memory.md`、`tree-memory.json`、`runner-spec.json`、`fixture-manifest.json`、`logs/*`）。
- **复现性**：B10+env 修复代码共 4 次 success run（`49999029276` / `49999570600` / `49999700038` / `50000305385`），空闲树结论在 4 次中完全一致；高峰树与“不含 Chromium 高峰”给出范围与波动来源。
- **口径限制**：树 RSS 合计按进程 VmRSS 求和（重复计共享页，非 PSS），Chromium 多进程使绝对值偏保守；同 run 内两栈可比。高峰树由 Chrome 分配波动主导（77–81%），单次 run 的高峰差值不可归因语言。
- **未覆盖 / 未断言**：x11vnc（基准不打开远程桌面，未启动）；ffprobe（瞬时进程，0.05s 仍可能漏采，未纳入断言）；共享目录布局下的 scan 内存；无人工验证场景的“整栈”对照（§10.4 仅以角色峰值解释机制，未单独跑无浏览器负载）。
- **不触碰**：未改 `main`、未改生产镜像/tag、未改 `javsp_web/` 业务；go 侧仅 §10.5 的最小 env parity 修复 + 回归测试。
