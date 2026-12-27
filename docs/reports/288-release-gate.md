# 288 · fnOS 发布门禁与升级入口

基线：`git fetch origin main` 后，独立工作树 HEAD 与 `origin/main` 均为 `1276668b`。仅调整 CI 和说明，不操作部署。

## 缺口与方案

- `.github/workflows/docker-fnos.yml:27–150` 的 `go` 已有 CGO vet、全包测试、WebP golden、Linux 构建和指纹检查。原 `go-prod` 只等它；旧 `build`（现 863 行起）排除 main 和版本标签，虽含 movie copy、前端和浏览器检查，却未显式运行本次指定的 MissAV 和 CookieCloud-only 文件。`docker-image-audit.yml` 是独立测量，不发布。仓库没有 `docs/operations`，以升级指南、`scripts/fnos-upgrade` 和 `scripts/fnos_probe.py` 为准。
- 同一工作流 151–189 行：新增只读 `regression`，与 `go` 并行，匹配 main、v* 和手动构建。无需先构建旧 Python 镜像，不重复跑 Playwright。190–249 行：`go-prod` 必须等两者成功；显式设置 Buildx 以支持已有 GHA 缓存，仍构建并加载 `Dockerfile.go` 的 linux/amd64 镜像。
- 374–474 行：沿用合成数据启动、健康、桥接、Xvfb 及 SQLite 迁移断言；在同一容器内通过回环地址登录，用同一 Requests 会话读取 `/api/tasks?view=all&limit=50`，必须返回合成任务 `preview-real`。禁重定向，不打印会话或任务内容。检查失败在 GHCR 登录和推送（475 行起）之前停止。
- 542 行起的 `offline-release` 与后续作业原文不变。仍需 `go-prod` 成功、push v*、`FNOS_RELEASE_APPROVED=true` 及 `fnos-release` 环境保护；沿用已测试镜像和 `gh release create`，不增加覆盖资产逻辑。门禁失败不会发布；多标签推送本身并非原子事务。
- `README.md:57–67`、`docs/飞牛同步.md:10`、`docs/upgrade-rollback.md:5`：根目录 Buildx 隔离构建，旧 Python override 不用于生产；保留原 Compose 和环境，先核准清单、预拉，再停写、备份并验证恢复点。

## 复现与耗时

Ubuntu runner，Python 3.12 独立环境、Node 22、npm，仓库根目录执行：

```sh
python -m pip install pytest httpx -r requirements.txt -r tests/requirements.txt
PYTHONPATH=.:vendor/JavSP python -m pytest -q tests/test_missav*.py tests/test_movie_copy.py tests/test_cookiecloud_only.py
npm --prefix frontend ci
npm --prefix frontend run typecheck
npm --prefix frontend test
```

新增作业缓存 pip 下载（两份 requirements）及 npm 下载（frontend 锁文件）。估计约 1–5 分钟，超时 15 分钟；构建前等待两作业较慢者，非两者相加。容器内新增两次 HTTP 请求通常数秒，每次超时参数 15 秒。全流程仍取决于 Go/CGO、libwebp、Buildx、基础镜像下载和 GHCR，粗估 10–30 分钟，不含排队和审批，非实测。

## 本地验证与待验收

- Windows Python 3.12 现有环境：指定四文件 96 项通过，另 34 个子测试通过；加 `tests/test_fnos_probe.py` 和 `tests/test_fnos_upgrade.py` 合跑 103 项及 34 个子测试通过。未在空环境重装全部依赖。
- Node 24.16：`npm --prefix frontend ci --no-audit --no-fund`、typecheck 成功；Node 测试 280/280 通过，无跳过。未在本地复现 CI Node 22。
- PyYAML 解析、依赖和条件断言、与基线对比其他作业、Git Bash `bash -n` 检查两个相关作业、`git diff --check` 通过。按 Git LF 文本对比，默认 yamllint 基线和本次均 87 条提示，未新增；未重排旧工作流。提取新增冒烟片段，模拟正常、401、角色错误、空列表、错误 ID 五种响应，均符合预期。
- 本机无可用 Go、Docker 或 actionlint，未执行 Go 全测、真实镜像构建/启动、浏览器、Actions、GHCR、Release 或离线包验收。首次 CI 需核对两个前置作业、Buildx 缓存、容器验收及摘要；手动触发也可能推送镜像，不作无副作用演练。正式升级仍须按指南核对可信摘要、挂载和回滚点，门禁不替代现场备份。
