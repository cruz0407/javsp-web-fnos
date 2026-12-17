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
