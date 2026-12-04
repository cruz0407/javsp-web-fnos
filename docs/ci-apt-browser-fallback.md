# CI 浏览器依赖安装：apt 有限重试与备用源

`Docker (fnos bridge)` 工作流在 “Verify `/next`, legacy redirects and UI” 前需要为 Playwright 安装
Chromium 的 Ubuntu 系统库。历史 run
[47169352305](https://github.com/cruz0407/javsp-web-fnos/actions/runs/47169352305) 在
`playwright install --with-deps chromium` 的 apt 阶段长时间停留在
`mesa-libgallium` 下载，最终仍成功。该步骤现在改为：

```bash
bash scripts/install_browser_deps.sh            # 有限重试、超时、主源失败自动切换备用源
npm --prefix frontend exec -- playwright install chromium   # 只下载浏览器，不再由 Playwright 调 apt
```

## 范围

- 仅适用于 **Ubuntu runner**（GitHub `ubuntu-latest`）。脚本读取 `/etc/os-release` 与
  `dpkg --print-architecture` 校验，非 Ubuntu 直接失败；suite 按 `VERSION_CODENAME`
  自动生成，不写死版本。实测 runner 为 Ubuntu 25.10（`resolute`）/ amd64。
- 覆盖 Playwright `chromium` 依赖组（`playwright install-deps --dry-run chromium` 输出的包）。
  不会安装 `tools` 组之外的浏览器依赖，也不改变 `/next`、`/classic` 兼容跳转、Playwright 测试用例。
- **不包括** `Dockerfile` 中容器的 Debian apt 安装：那一步使用 `python:3.12-slim-bookworm`
  的 Debian 源，构建逻辑未改动。

## 机制

1. 包列表来自本地 Playwright，避免手工维护版本相关的包名：Playwright 1.65+ 的
   `install-deps --dry-run` 改为执行 `apt-get install -s` 报告缺失包、不再打印安装命令，
   脚本注入临时 `apt-get` 垫片捕获其完整包列表；旧版本则回退到解析 dry-run 打印的 apt 命令。
2. 每个源生成独立的 deb822 源文件，写入临时目录，并通过
   `-o Dir::Etc::sourcelist=/dev/null -o Dir::Etc::sourceparts=<临时目录>/`
   仅让本次 apt 使用该源；包索引也隔离到 `-o Dir::State::lists=<临时目录>/lists`，
   每次尝试重建，避免回退后仍按主源索引解析下载地址。**不修改**
   `/etc/apt/sources.list`、`/etc/apt/sources.list.d`、`apt.conf.d` 或
   `/var/lib/apt/lists`，失败重跑不会遗留状态。
3. 源定义保留 `Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg`，
   InRelease/包签名照常校验；脚本没有、也不允许使用 `trusted=yes` 或
   `Acquire::AllowInsecureRepositories`。keyring 缺失时直接失败。
4. 每个源按 `apt-get update` → `apt-get install -y --no-install-recommends <包>` 执行；
   每步有硬限时（`timeout -k`），整个脚本还有总限时。`apt-get update` 只要有一个源成功
   就返回 0，因此脚本额外检查 `Err:` / `Failed to fetch` / 连接失败并按本源失败处理。
   任何阶段失败/超时都会打印原因并自动尝试下一个源，源用尽后失败，绝不无限重试。

### 默认源

| 角色 | archive | security |
| --- | --- | --- |
| 主源 | `http://archive.ubuntu.com/ubuntu` | `http://security.ubuntu.com/ubuntu` |
| 备用 1 | `http://azure.archive.ubuntu.com/ubuntu` | 同 archive（Azure 完整镜像） |
| 备用 2 | `https://mirrors.aliyun.com/ubuntu` | 同 archive（含 `-security`） |

备用源均为完整 Ubuntu 镜像：2026-12-04 已核对 `azure` 与 `aliyun` 对 `noble` 和
`resolute` 的 `-updates` / `-backports` / `-security` 四个 suite 均可访问；CI run
47175571000 在 `resolute` 上从 `azure` 安装 33 个 Chromium 依赖包。备用 1 与
GitHub runner 同属 Azure，通常比公网 `archive.ubuntu.com` 更稳定。

### APT 参数

```
Acquire::Retries=2
Acquire::http::Timeout=20
Acquire::https::Timeout=20
Acquire::ftp::Timeout=20
Acquire::http::Pipeline-Depth=0
Acquire::Queue-Mode=access
DPkg::Lock::Timeout=60
```

每个源每个阶段另有 `timeout` 限时：update 180s、install 900s；总限时 1500s
（总限时之外最多 5 秒 SIGKILL 宽限）。`Acquire::Retries` 是单文件层面的有限重试，
源切换是外层有限次尝试。

## 配置

工作流把同名仓库变量（Settings → Secrets and variables → Actions → Variables）传给脚本；
未设置时使用脚本默认值。`workflow_dispatch` 还提供一次性输入 `browser_deps_primary` /
`browser_deps_fallbacks`，用于在真实 CI 中注入坏主源验证自动回退，不修改仓库变量。

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `BROWSER_DEPS_PRIMARY` | `http://archive.ubuntu.com/ubuntu` | 主源 archive 根 |
| `BROWSER_DEPS_PRIMARY_SECURITY` | `http://security.ubuntu.com/ubuntu` | 主源 security 根 |
| `BROWSER_DEPS_FALLBACKS` | `http://azure.archive.ubuntu.com/ubuntu https://mirrors.aliyun.com/ubuntu` | 空格分隔；`archive@security` 可指定独立安全源 |
| `BROWSER_DEPS_APT_RETRIES` | `2` | 单文件重试次数 |
| `BROWSER_DEPS_HTTP_TIMEOUT` | `20` | 连接/读取超时（秒） |
| `BROWSER_DEPS_UPDATE_TIMEOUT` | `180` | 单源 update 限时（秒） |
| `BROWSER_DEPS_INSTALL_TIMEOUT` | `900` | 单源 install 限时（秒） |
| `BROWSER_DEPS_TOTAL_TIMEOUT` | `1500` | 全脚本总限时（秒） |

其他调试/模拟用变量：`BROWSER_DEPS_PACKAGES`（显式包列表）、`BROWSER_DEPS_PLAYWRIGHT`
（Playwright 路径）、`BROWSER_DEPS_OS_ID` / `BROWSER_DEPS_CODENAME` / `BROWSER_DEPS_ARCH`
（离线模拟时覆盖系统探测）、`BROWSER_DEPS_APT_GET` / `BROWSER_DEPS_ELEVATE` /
`BROWSER_DEPS_KEYRING` / `BROWSER_DEPS_TIMEOUT_BIN`（测试替身）。

退出码：`0` 成功；`2` 配置/系统不满足；`3` 所有源失败（含超时）；`124` 总限时用尽。

## 恢复方式

脚本不写系统源，因此无需清理。若要临时绕过：

```bash
# 仅本次使用某个镜像
BROWSER_DEPS_PRIMARY=https://mirrors.aliyun.com/ubuntu bash scripts/install_browser_deps.sh

# 完全回到 Playwright 原生行为（无备用源保障，仅用于应急）
npm --prefix frontend exec -- playwright install --with-deps chromium
```

## 本地模拟（无需外网/无需 root）

脚本的 apt 可执行文件、keyring、系统信息、超时均可注入替身。用一个模拟 apt 按源文件中的
`URIs:` 判断主源失败、备用源成功，即可验证回退路径：

```bash
# fake-apt 读取 -o Dir::Etc::sourceparts=... 下的 ubuntu.sources；
# 主源输出 “Failed to fetch ... Connection timed out” 并 exit 100，备用源 exit 0。
BROWSER_DEPS_APT_GET=/tmp/fake-apt \
BROWSER_DEPS_PLAYWRIGHT=/tmp/fake-playwright \
BROWSER_DEPS_KEYRING=/tmp/fake-keyring.gpg \
BROWSER_DEPS_OS_ID=ubuntu BROWSER_DEPS_CODENAME=noble BROWSER_DEPS_ARCH=amd64 \
BROWSER_DEPS_ELEVATE='' \
bash scripts/install_browser_deps.sh
```

已验证：主源失败后切换到备用源并 exit 0；三步全部坏源 exit 3 且日志含各源失败原因；
主源挂起被 `timeout` 杀掉后回退成功；全部挂起在总限时（示例 5s）内以 124 退出；
install 阶段主源失败同样会切源。真实安装由 GitHub Actions 的正常 workflow 覆盖。

## 限制与未验证项

- 已实测 Ubuntu 25.10 `resolute` / amd64 全流程；`noble` 的镜像 suite 已核对可访问，
  但未在 noble runner 上跑完整 workflow。arm64 允许但未在 CI 验证。
- 备用源必须同步 runner 当前的 Ubuntu codename 与 amd64；脚本按 `VERSION_CODENAME`
  自动生成 suite，升级 runner 后需确认备用镜像已同步。
- `playwright install chromium` 的浏览器二进制下载走 Playwright CDN，不在此 apt
  限时范围内；它原本就在同一 job 中执行，未新增失败面。
