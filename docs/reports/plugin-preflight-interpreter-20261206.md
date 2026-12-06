# 插件预检按实际解释器/架构检查（#108）

## 基线与复现

- 基线：`main` `36a17b3`；分支：`fix/plugin-preflight-interpreter`。
- 复现环境：主服务 CPython 3.12.10 / Windows amd64；配置 `JAVSP_SAKURA_PYTHON` 指向 CPython 3.10.21。
- 复现插件：`requires_python >=3.10,<3.11`，含 `native.cpython-310-aarch64-linux-gnu.so`。
- 修复前 `sakura_install._compatibility` 输出：

```text
host python: 3.12.10
configured interpreter: ...\cpython-3.10-windows-x86_64-none\python.exe
(False,
 ['需要 Python >=3.10,<3.11，当前 3.12.10',
  '插件包含 Python ABI 不兼容的扩展：native.cpython-310-aarch64-linux-gnu.so（需要 310，当前 312）'],
 ['python_version', 'abi_incompatible'])
```

说明 ZIP/市场预检和确认都绕过配置的插件解释器，直接使用主进程 `sys.version_info`。

## 修复

新增 `javsp_web/sakura_runtime.py`，作为 ZIP 预检、市场预检、确认和插件宿主共用的目标解释器来源：

- 解释器路径：`JAVSP_SAKURA_PYTHON` 绝对路径优先，否则主服务 `sys.executable`；不存在、非文件、空值、相对路径、不可执行或探测失败分别返回 `interpreter_missing` / `interpreter_unavailable`，并带路径说明。
- 只读探测：独立子进程执行 `-I -B -X utf8` 内联 stdlib 脚本，返回 implementation、version、cache tag、SOABI/EXT_SUFFIX、machine、platform 和完整 PEP 508 环境标记；不导入插件，不安装依赖。
- 缓存按解释器真实路径 + mtime + size 失效；依赖版本每次按目标解释器读取，避免管理员安装依赖后缓存过期。
- 兼容检查按目标解释器执行：`requires_python`、依赖版本、环境标记、原生扩展 ABI、CPU 架构和 Linux 平台。
- 原生扩展按“模块 + 目录”分组：同一插件的 aarch64/x86_64 或不同 ABI 构建只要存在一项与目标 ABI、架构、平台同时匹配即通过；没有匹配项时区分 `abi_incompatible` 与 `arch_incompatible`。
- `.whl` 文件名同样检查 Python/ABI 标签和平台标签。
- `sakura_host._worker_command` 改用同一运行时缓存，插件宿主与预检使用同一个已探测解释器；worker 环境构造也集中到该模块。
- 市场 fallback 与 lane 1 共用同一套检查；REST 错误码和 `PluginError` 详情已补充。
- `scripts/next_preview.py` 的 Windows 预览专用系统检查旁路改为 `sakura_runtime.system_reason`。

## AVMOO / JavDB 评论运行态追查（GPTBot 追加）

### 缺失依赖与预检放行原因

- `sakuramedia_avmoo_metadata` 0.2.1 的 manifest 为 `dependencies: []`，预检因此没有可检查的依赖项。
- 包内 Nuitka 编译扩展的导入表包含 `httpx`、`loguru`、`pydantic`。在只装 `httpx`、未装 `loguru` 的 3.10 镜像里直接导入，目标解释器 traceback 明确为：

```text
File ".../sakuramedia_avmoo_metadata/sakuramedia_avmoo_metadata/source.py", line 14, in <module>
ModuleNotFoundError: No module named 'loguru'
```

- 预检放行的原因：预检按要求不导入插件，只校验 manifest 声明的依赖、`requires_python`、原生扩展 ABI/架构和 wheel 标签；编译扩展在 import 时才发现 `loguru`/`httpx` 这类未声明模块，运行态因此报 `dependency_missing`。这不是 Python/ABI 误判，也不是 worker import 路径问题。
- 修复：`sakura-python310` 镜像除 pydantic/packaging 外安装 `httpx>=0.28,<1` 和 `loguru>=0.7,<1`；`SakuraHost` 的 worker 错误现在把缺失模块名写入日志和错误详情（仅模块名）。

### amd64 兼容镜像安装 → 加载证据

- 工作流 `Docker (fnos bridge)` run `47665165595`，代码 SHA `6a2c16ee56c574ba786a60adeb35e0966edaa46b`，`linux/amd64`，镜像 `javsp-web-fnos:verify` 大小 `407968775` bytes。
- 目标解释器：`/opt/sakura/bin/python3.10`，CPython `3.10.22`，linux/x86_64；`httpx/loguru/pydantic/packaging` 为 `0.29.0 / 0.8.0 / 2.14.4 / 26.3`。
- `sakuramedia_avmoo_metadata`：preflight `ok=True` → confirm install `ok=True` → 直接导入 `rc=0` → `host.describe` 加载成功（`actor_movies=True`）→ `--live` fetch_movie 验证成功。
- `sakuramedia_javdb_comment` 0.1.1（包 SHA-256 `fe340fd8c8ed44077069431c1810d3ddc5134d65b57729632155d017a6eeae15`）：包内同时含 `*.cpython-310-aarch64-linux-gnu.so`（1,395,008 bytes）和 `*.cpython-310-x86_64-linux-gnu.so`（1,289,168 bytes），manifest 同样 `dependencies: []`；用合成配置（`host=jdforrepam.com`、固定用户名/密码等）验证 preflight `ok=True`、confirm install `ok=True`、直接导入 `rc=0`、`host.describe` 加载成功，返回 `unsupported=['catalog.movie_reviews']`（Host API 18 不支持评论扩展点，不是加载失败）。x86_64 构建存在，因此 amd64 路径已覆盖；若需 arm64，使用 `docker buildx build --platform linux/arm64 --target sakura-compat` 并在 arm64 主机重复同一安装/加载流程。
- 同一容器内后端回归：`98 passed, 1 skipped, 16 subtests passed`；浏览器桌面/移动回归通过；升级/回滚演练通过。

## 验证结果

| 检查 | 命令 | 结果 |
| --- | --- | --- |
| 后端相关回归 | `python -m pytest -q tests/test_sakura_artwork.py tests/test_sakura_install.py tests/test_sakura_market.py tests/test_sakura_plugin_api.py tests/test_sakura_plugins.py tests/test_sakura_runtime.py tests/test_discovery_subscriptions.py tests/test_core_pipeline.py` | `106 passed, 4 skipped, 16 subtests passed`；4 skipped 为 Linux Landlock/seccomp 专属 |
| 真实解释器探测 | 当前 3.12 + uv CPython 3.10.21 | 3.12 返回 `cp312`/`AMD64`；3.10 返回 `cp310`/`AMD64` |
| 真实 AVMOO 0.2.1 | 配置 3.10 解释器，包装官方 ZIP 后走 preflight + confirm | preflight `ok=true`；confirm `200 install` |
| 默认 3.12 拒绝 | 不设置 `JAVSP_SAKURA_PYTHON` | preflight 同时报告 `requires_python` 与 `abi_incompatible`（cp310 vs cp312）；confirm `422 python_version` |
| ABI-only 拒绝 | 3.12 目标 + 无 `requires_python` 的 cp310 包 | confirm `422 abi_incompatible` |
| 架构拒绝 | 3.10 amd64 目标 + 仅 aarch64 `.so` | preflight 中文原因含 aarch64/x86_64；confirm `422 arch_incompatible` |
| 多构建包 | 同时含 cp310 aarch64/x86_64 | x86_64 与 aarch64 目标均 `ok=true` |
| 缺解释器 | `JAVSP_SAKURA_PYTHON` 指向不存在路径/相对路径 | `500 interpreter_missing`，详情含具体路径 |
| 前端类型检查 | `npm --prefix frontend run typecheck` | 通过 |
| 前端单测 | `npm --prefix frontend test` | 59 passed |
| 前端构建 | `npm --prefix frontend run build` | 通过 |
| 浏览器安装 E2E | `node tests/next_plugin_install_real_backend_browser.cjs` | 通过；Windows 预览通过 `allow_preview_plugins()` 旁路系统检查，未验证原生 Linux 隔离 |

## ARM64 结论

已核对的事实：

- `.github/workflows/docker-fnos.yml` 的两个 Buildx 步骤都写死 `platforms: linux/amd64`（主镜像和 `sakura-compat`）。
- GHCR `ghcr.io/cruz0407/javsp-web-fnos:latest` 当前是单平台 OCI manifest：
  - digest `sha256:c2e3c4e29a3983097ed1e8109b38ba383446c3ca6b82b071f731228723149cc4`
  - config `architecture=amd64`, `os=linux`
  - label revision `36a17b32570777ffef230d935c0bdcfdb65ed041`，`PYTHON_VERSION=3.12.16`
- 官方市场 18 个包中，16 个原生包都同时提供 `*.cpython-310-aarch64-linux-gnu.so` 与 `*.cpython-310-x86_64-linux-gnu.so`；`sakuramedia_javranking` 与 `sakuramedia_new_more_movies` 为纯 Python。没有 cp312 原生构建。
- Docker Hub 的 `python:3.10-slim-bookworm`、`python:3.12-slim`、`node:22-bookworm-slim` 均提供 `linux/arm64/v8`。
- Debian bookworm arm64 的 `chromium`、`chromium-driver`、`x11vnc`、`xvfb`、`libseccomp2`、`novnc` 包页面可访问（HTTP 200）。

可复现支持路径（未实测，不承诺）：

```sh
docker buildx build --platform linux/arm64 --target sakura-compat \
  -t javsp-web:sakura-compat-arm64 .
# 在 arm64 主机/runner 上：
JAVSP_SAKURA_PYTHON=/opt/sakura/bin/python3.10 ...
PYTHONPATH=/app python /app/scripts/verify_sakura_plugins.py ... --avmoo ... --live
```

前提：arm64 内核提供 Landlock ABI 3（运行时由 `sakura_isolation` 检查）、存在 `libseccomp.so.2`、CPython 3.10 与 `/opt/sakura` 布局按 `sakura-compat` 目标复制。当前没有 arm64 镜像、真机或 QEMU 实测，不能把 arm64 写入支持承诺。

## 未覆盖

- 本机无 Docker，同 SHA 镜像由 `Docker (fnos bridge)` 工作流构建；本机未直接运行容器。
- 未构建或运行 arm64 镜像；`sakuramedia_javdb_comment` 的 arm64 构建仅由包内 aarch64 `.so` 存在性确认，未加载实测。
- JavDB 评论插件只验证安装和加载；未配置真实账号、未做评论网络请求。
- 未部署生产，未访问真实插件市场数据目录。
