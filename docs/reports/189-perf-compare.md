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