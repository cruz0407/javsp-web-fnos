# 路线 F：Docker 体积与增量更新 P0

分支 `perf/nasv2-F-image`，基线 `a39484325a7ad2dd65b9e63481904b411d3de157`。
实测提交 `f549b373e7e54952afaca3d5336487ee6393eb10`。

> 计划文件 `docs/superpowers/plans/2026-12-13-javsp-nas-v2.md`（§2、§3F、§4）在仓库与全部
> 分支/工作树中都不存在（`git log --all -- <path>` 为空，仅存在
> `2026-12-13-javsp-integration.md`，其 F 路是“图片生命周期”）。本报告按任务书给出的
> 判据执行：默认镜像降 10%、可选镜像降 30%、同平台 OCI 压缩层/共享层/构建时间/功能验证。

## 1. 结论

| 组 | 压缩 OCI | 本地存储 | 安装文件 | 层数 | 全量构建 | 仅源码重建 |
| --- | --- | --- | --- | --- | --- | --- |
| 默认镜像 基线 | 544.8 MB | 544.8 MB | 1292.3 MB | 17 | 100 s | 9.0 s，新增 2.68 MB |
| 默认镜像 候选 | 488.9 MB | 488.9 MB | 1206.8 MB | 21 | 107 s | 7.6 s，新增 **0.51 MB** |
| 可选 no-browser | 289.8 MB | 289.8 MB | 745.5 MB | 22 | 83 s | 6.9 s，新增 0.51 MB |
| sakura-compat（共享工作流实测） | 508.9 MB | — | — | — | — | — |

- 默认镜像 **−10.3 %**（−55.9 MB 压缩，目标 10 %）达成。
- 可选镜像 **−46.8 %**（目标 30 %）达成；它是隔离实验 target，默认版未变，不会自动拉取。
- 仅源码重建的**下载增量**从 2.68 MB 降到 0.51 MB（−81 %），共享层从 10 层升至 13 层。
- 构建上下文从 156.5 MB / 2163 文件降到 12.0 MB / 618 文件（−92.4 %）。
- 功能面：默认镜像 21/22 项检查通过（唯一“失败”项是 i965 VAAPI 驱动，镜像只带 iHD，
  基线同样如此）；`docker-fnos.yml` 在候选分支同 SHA 跑通（见 §7）。

## 2. 方法（为什么数字来自 CI）

工作站没有 Docker（Windows，无 WSL 发行版），因此所有体积/层/时间/功能证据都在
`ubuntu-latest` 上产生，与发布构建同平台（`linux/amd64`）：

- `scripts/image_audit.py`：构建指定 target → `docker buildx --output type=oci` 导出 OCI
  layout 取**精确压缩层大小与 blob 摘要** → `docker run` 执行探测脚本 → 追加一次源码改动
  重建测增量。
- `scripts/image_audit_probe.sh`：在镜像内取 `dpkg Installed-Size`、`site-packages`、
  `du`、依赖目录、字体、最大文件清单，并跑功能检查（Chromium/chromedriver/Xvfb/VNC、
  中文渲染、HTTPS、FFmpeg、VAAPI、扩展、Sakura、`pip check`）。
- `.github/workflows/docker-image-audit.yml`：只在本分支和 `audit/nasv2-F-baseline` 上
  触发，**不登录 registry、不推送、不打 tag**，产物为 JSON artifact。
- 基线由 `audit/nasv2-F-baseline`（基线提交 + 同一套工具）实测，因此基线与候选由同一脚本、
  同一 runner 产出，可直接比较。本目录 `baseline.json`、`candidate.json`、
  `optional-nobrowser.json` 即为原始 JSON，表格由
  `python scripts/image_audit_compare.py <三个 JSON>` 生成。

尺寸口径：`compressed_bytes` 是 OCI manifest 各层压缩 blob 之和（registry/pull 真正传输的
字节）；`store_bytes` 为 `docker image inspect .Size`（containerd 存储按压缩内容计），
两者相差 ≤5 KB；`installed_bytes` 是容器内 `du -sbx /`，即解包后占用。

## 3. 基线构成（`baseline.json` 证据）

`du` 与 `dpkg` 定点（基线，安装大小）：

| 位置 | 大小 | 说明 |
| --- | --- | --- |
| `/usr/lib/chromium` | 400.6 MB | 单个 331 MB 的 `chromium` 二进制 + 24.9 MB chromedriver + 20.4 MB resources.pak + 10.8 MB icudtl.dat；Debian trixie 包无 locales 目录，无本地化包可删 |
| `/usr/local/lib/python3.12/site-packages` | 119.1 MB | uvloop 16.6、cryptography 14.9、pillow.libs 14.1、pycryptodome 13.1、lxml 11.9、selenium 11.9、pip 5.7 |
| `/usr/share/fonts` | 93.3 MB | fonts-noto-cjk 只有 4 个 ttc：Sans 19.5+20.1、**Serif 26.4+27.4** |
| `/app` | 22.9 MB | 其中 `vendor/JavSP/image/JavSP.svg` 10.8 MB |
| `/usr/share/icons` | 13.3 MB | adwaita-icon-theme（GTK 依赖） |
| `/usr/lib/x86_64-linux-gnu/dri` | 18.3 MB | 仅 iHD 一个 VAAPI 驱动 |
| `/usr/share/doc` | 5.3 MB | 基本全是各包 copyright |
| `/usr/share/tcltk` | 3.0 MB | x11vnc → tk 依赖，x11vnc 并不链接 tk/tcl |
| `/var/lib/dpkg` | 8.0 MB | 包数据库（保留，供容器内排查） |

最大单文件：`chromium` 331 MB、`libLLVM.so.19.1` 129.7 MB、`libgallium` 42.6 MB、
`libz3.so.4` 27.8 MB、Serif 字体 27.4/26.4 MB。LLVM/z3/gallium 属 mesa GL 栈，未动（§5）。

## 4. 变更与证据链

### 4.1 `.dockerignore`：精确排除（上下文 −92 %）

- `docs`（131 MB）、`tests`、`examples`、`.github`、`.openhands-workflow`：镜像不 COPY 它们，
  只拖慢上下文上传；CI 里的 `tests` 是运行时 `-v` 挂载，不受影响。
- `vendor/JavSP` 只保留运行期真正读取的部分：`config.yml`（`javsp_web/app_update.REQUIRED`）、
  `data/genre_*.csv` 与 `data/actress_alias.json`（`javsp/web/*.py` 直接构造 `GenreMap('data/...')`）、
  `image/sub_mark.png`/`unc_mark.png`（`javsp/__main__.py` 模块级 `Image.open`）。
  排除 `.github`、`docker/`、`unittest/`、`tools/`、`poetry.lock`、`pyproject.toml`、`setup.py`、
  `CHANGELOG.md`、`image/JavSP.svg`；`tests/test_docker_image_contract.py` 断言这些路径没有任何
  运行期引用，且 `javsp_web`、`scripts`、`launcher.py` 不 import `unittest`/`tools`。
- `image/JavSP.svg` 10.8 MB 只被 `vendor/JavSP/README.md` 引用（全仓库扫描，除 docs/tests）。
- `**/__pycache__`、`**/*.pyc`、`**/.pytest_cache`：原来的 `__pycache__`/`*.pyc` 在 Docker
  语义下只匹配根目录，是无效规则，已改为 `**` 形式。

### 4.2 `Dockerfile`：只留运行期需要的内容

| 变更 | 依据 | 安装大小 |
| --- | --- | --- |
| 只解包 Sans CJK（`--path-exclude=.../NotoSerifCJK-*.ttc`） | 全局 CSS 只有 `sans-serif`；`javsp_web.local_preview._FONT_CANDIDATES` 用 Sans Regular/Bold | −53.8 MB |
| 排除 Adwaita 光标集（`/usr/share/icons/Adwaita/cursors/*`） | VNC 里不画 GTK 光标；整目录排除会让 `libgtk-3-common` 的图标缓存 postinst 失败（CI 实测） | −12.0 MB |
| 排除 `/usr/share/tcltk/*` | `ldd /usr/bin/x11vnc` 不链接 tk/tcl | −3.0 MB |
| 排除 `vendor/JavSP` 非运行期文件 | 见 4.1 | −11.2 MB（`/app`） |
| 删除 selenium 四平台 selenium-manager | `browser_manager.py`/`tasks.py` 均传 `Service(executable_path=...)`，Selenium 只有在未指定时才用它 | −5.3 MB（site-packages 119.1→113.8） |
| 排除 `/usr/share/doc/*` 但保留 `*/copyright`、`/usr/share/man/*` | 许可证保留，正文/手册运行期无人读取 | 实测 ≈0（该镜像的 doc 本来就几乎只有 copyright），保留以防增长 |

合计安装体积 1292.3 → 1206.8 MB（−85.5 MB，−6.6 %）；压缩后 −55.9 MB（−10.3 %）。

### 4.3 分层与增量

- 浏览器/X 栈拆成独立 RUN，用 `ARG JAVSP_WEB_BROWSER` 守卫：依赖层（ca-certificates、ffmpeg、
  字体、iHD）与浏览器层（chromium、chromium-driver、xvfb、x11vnc、noVNC）分开，可选镜像
  不需要下载后者。发布 ARG/ENV 仍排在 apt/pip 之后，普通提交不会击穿依赖层。
- 应用层按“变化频率”排序：`vendor/JavSP` → `javsp_web/web`（静态资源 8.6 MB）→ 前端构建产物
  → `javsp_web/*.py` → `fnos_bridge` → `skills` → `extension` → `scripts` → 入口文件。源码级修复
  只重写 ~1.6 MB 的那一层（原来一次 `COPY javsp_web` 是 9.6 MB）。
- 仅源码重建：9.0 s / +2.68 MB → 7.6 s / +0.51 MB；与基线共享 13 层（基线 10 层）。

### 4.4 层清单（候选，压缩后）

| # | 压缩 | 层 |
| --- | --- | --- |
| 0 | 29.84 MB | `debian.sh --arch amd64 out/ 'trixie'` |
| 1 | 1.29 MB | 基础镜像 apt（ca-certificates/netbase/tzdata） |
| 2 | 12.12 MB | 基础镜像 CPython 构建残留清理层 |
| 3–5 | 0.00 MB | 基础镜像收尾、`WORKDIR /app`、`COPY requirements.txt` |
| 6 | 208.32 MB | 依赖层（ffmpeg/字体/iHD/libseccomp，含 Serif/文档/图标/光标排除） |
| 7 | 199.13 MB | 浏览器层（chromium+driver+xvfb+x11vnc+noVNC，`JAVSP_WEB_BROWSER=1`） |
| 8 | 35.31 MB | pip 依赖层（含 selenium manager 清理） |
| 9 | 0.23 MB | `COPY vendor/JavSP` |
| 10 | 1.93 MB | `COPY javsp_web/web` |
| 11 | 0.24 MB | 前端构建产物 |
| 12 | 0.35 MB | `COPY javsp_web/*.py`（源码改动只动这一层） |
| 13–15 | 0.06 MB | fnos_bridge / skills / extension |
| 16 | 0.00 MB | `test -s extension/manifest.json` |
| 17 | 0.09 MB | `COPY scripts` |
| 18 | 0.01 MB | launcher/README/Dockerfile/entrypoint |
| 19–20 | 0.00 MB | chmod、`mkdir /app/data` |

共享层差集（压缩 blob，registry 去重的口径）：
- 基线 ∩ 候选：5 层 / 43.3 MB（只有基础镜像层）——apt 与 pip 层因 `/var/log/apt`、
  `/var/log/dpkg.log` 的时间戳每次构建都不同而不可能字节相同；
- 候选 ∩ 可选：5 层 / 43.3 MB，可选镜像多 15 层、少 16 层。也就是说默认↔可选之间能复用的
  只有基础镜像层，浏览器层 199 MB 在切换变体时必须重新下载。

## 5. 被否定的“瘦身”（避免假减肥）

| 方案 | 结果 |
| --- | --- |
| 删除 Flite 语音库 `/usr/lib/x86_64-linux-gnu/libflite_cmu_*.so*`（26.9 MB） | **CI 构建直接失败**：`ffmpeg: error while loading shared libraries: libflite_cmu_us_awb.so.1`。它们是 libavfilter 的 DT_NEEDED，不是可选数据。已回退 |
| 排除整个 `/usr/share/icons/*`（13.3 MB） | `libgtk-3-common` 安装脚本失败（图标缓存），改为只排除 Adwaita 光标 |
| 删除 `libLLVM.so.19.1`（129.7 MB）/ `libgallium` / `libz3` | 未做。它们由 mesa/GTK 依赖提供，手动删 `.so` 会让手动浏览器的 GL 路径在运行时静默降级，属于“后层删除假瘦身” |
| 删除 pip（5.7 MB） | 未做。`docker-fnos.yml` 的容器内测试用 `python -m pip install pytest` |
| 删除 `ensurepip`（1.9 MB） | 未做。它在基础镜像层，后层 `rm` 只是 whiteout，镜像不变 |
| 移除 `uvloop`（16.6 MB，`uvicorn[standard]`） | 未做。事件循环性能是真实收益，为 16 MB 换取性能回退不值得 |
| 裁剪 chromium 本地化包 | 不适用：Debian trixie 的 chromium 是单个二进制，没有 `locales/*.pak` |

`requirements.txt` 审计结论：**未改动**。运行期依赖全部被 import（`pip check` 通过），
`pystray` 只出现在 `launcher.py` 的桌面托盘入口（Docker 不走该入口，但与 PyInstaller
桌面产物共用 requirements，删除会破坏桌面打包，约 0.2 MB，保留）；`tzdata` 在 Linux 由
`/usr/share/zoneinfo` 提供，但它只是桌面 Windows 的回退，保留以免破坏共享依赖与 `pip check`。

## 6. 功能验证（候选镜像实测，`probe.checks`）

| 检查 | 基线 | 候选 | 可选 no-browser |
| --- | --- | --- | --- |
| Chromium | ok 156.0.8078.149 | ok 156.0.8078.149 | 预期缺失 |
| chromedriver | ok 156.0.8078.149 | ok 156.0.8078.149 | 预期缺失 |
| Chromium headless 渲染 | ok | ok | — |
| Chromium 有头（Xvfb） | ok | ok | 预期缺失 |
| Chromium 中文渲染 | ok ink=3893 | ok ink=3893 | — |
| 中文 regular/bold（`fc-match`+PIL） | ok Sans Regular/Bold | ok Sans Regular/Bold | ok |
| HTTPs（系统 CA） | ok | ok | ok |
| FFmpeg/ffprobe | ok 7.1.6 | ok 7.1.6 | ok |
| VAAPI 驱动 | iHD ok 18.2 MB，i965 缺失 | 同基线 | 同基线 |
| 扩展包 manifest | ok | ok | ok |
| noVNC / x11vnc | ok / ok | ok / ok | 预期缺失 |
| Sakura 侧车 | 不在此 target | 不在此 target | 不在此 target |
| `pip check` | ok | ok | ok |

- 中文：`chromium_cjk_render` 用 Chromium 自身管线渲染“中文字幕测试”，像素墨量 3893；
  `fc-match sans-serif:lang=zh-cn` 命中 `NotoSansCJK-Regular.ttc`，bold 命中
  `NotoSansCJK-Bold.ttc`（`javsp_web.local_preview` 与浏览器都用这两支）。
- 手动浏览器：在 `:99` 上以 `docker-entrypoint.sh` 相同方式启动 Chromium，进程存活
  （`chromium_headed ok alive-on-Xvfb`），并检查 `x11vnc 0.9.17`、`/usr/share/novnc/vnc.html`。
- Sakura/扩展/插件：`docker-fnos.yml` 在同一 SHA 的候选分支实测通过（`Verify SakuraMedia
  Host API 18`、`verify_sakura_plugins.py --live`、容器内 pytest 全绿），
  该工作流同时记录 `javsp-web-fnos:verify` = 488 944 476 B、`sakura-verify` = 508 883 043 B。

## 7. 同 SHA CI

- `docker-fnos.yml`（`workflow_dispatch`，ref=`perf/nasv2-F-image`）：run 49077758223 ✔
  默认镜像构建、`Record image size`、浏览器/媒体 smoke、Sakura 18 与 live 插件校验、
  容器内 5 组 pytest 全通过。
- `docker-image-audit.yml`：run 49078383098（候选）、49078389078（基线）✔。

## 8. latest / 生产风险

- 本分支**没有**更新 `latest`、没有推送 registry、没有改动业务代码与全局 CSS；
  审计工作流无 registry 登录，`docker-fnos.yml` 的推送步骤仍只在 `main`/`v*` 上生效。
- 合并到 `main` 后，现有自动化会在下一次 `main` 推送（即合并提交本身）自动用本镜像更新
  `latest`——**这一点在合并前必须由维护者确认**（任务书要求“未确认前不更新 latest”）。
  若要停用自动更新，需另开任务改 `docker-fnos.yml` 的触发/推送条件，本任务未动该文件的步骤。
- 回退：镜像层面回退只需 revert 实现提交 `037d416`（`Dockerfile`+`.dockerignore`），
  基线 SHA 为 `a39484325a7ad2dd65b9e63481904b411d3de157`（已实测 544.8 MB 可用镜像）。
- 基础镜像漂移（已记录未修改）：`python:3.12-slim` 现为 Debian **trixie**，而 `Dockerfile`
  顶部注释与 sakura 阶段仍写 bookworm；本任务保持选择不变，避免引入未验证的 glibc/包版本变化。

## 9. 未测 / 需要硬件

1. `/dev/dri` 真实 VAAPI 转码（CI 无 GPU）：只验证了 iHD 驱动存在与 `ffmpeg -hwaccels` 含 vaapi。
2. 手动浏览器的交互流程（登录、验证码、Cookie 回填）：只验证了 X11 启动与页面渲染。
3. FNOS 真机安装/升级、`/video` 挂载与 `app_update` 在线更新路径。
4. ARM64、非 amd64 平台。
5. 仓库缺少计划文件 `2026-12-13-javsp-nas-v2.md`，§2/§3F/§4 的具体验收条款无法逐条对照。

## 10. 复现

```bash
# 体积/层/功能/增量（需要在有 Docker 的 Linux 上，或直接用 workflow）
python scripts/image_audit.py build --target release --out out/release.json --strict
python scripts/image_audit.py build --target release-nobrowser --out out/nobrowser.json --strict
python scripts/image_audit.py context          # 只算 .dockerignore 后的上下文
python scripts/image_audit_compare.py baseline.json candidate.json optional-nobrowser.json

# 可选镜像（隔离实验，勿替换默认版）
docker buildx build --build-arg JAVSP_WEB_BROWSER=0 --target release-nobrowser -t javsp-web-fnos:slim .
```

可选镜像丢失的功能：一切需要真实浏览器的路径（网站登录态抓取、手动浏览器 + VNC 观察、
基于 Chromium 的截图/校验）；保留 API、扫描、FFmpeg 转码、封面/剧照、Sakura 插件与通知。