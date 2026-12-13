# 路线 F：Docker 体积与增量更新 P0

分支 `perf/nasv2-F-image`，基线 `a39484325a7ad2dd65b9e63481904b411d3de157`。
镜像与探针实测提交 `a9d30ff2de8fa5fb4eee2c98a464f8708e30d518`；本报告与原始 JSON
随分支 tip 一起推送。

> 计划文件 `docs/superpowers/plans/2026-12-13-javsp-nas-v2.md`（§2、§3F、§4）在仓库与全部
> 分支/工作树中都不存在（`git log --all -- <path>` 为空，仅存在
> `2026-12-13-javsp-integration.md`，其 F 路是“图片生命周期”）。本报告按任务书给出的
> 判据执行：默认镜像降 10%、可选镜像降 30%、同平台 OCI 压缩层/共享层/构建时间/功能验证。

## 1. 结论

| 组 | 压缩 OCI | 本地存储 | 安装文件 | 层数 | 全量构建 | 仅源码重建 |
| --- | --- | --- | --- | --- | --- | --- |
| 默认镜像 基线 | 544.8 MB | 544.8 MB | 1292.3 MB | 17 | 100 s | 9.0 s，新增 2.68 MB |
| 默认镜像 候选 | 488.9 MB | 488.9 MB | 1206.8 MB | 21 | 91 s | 7.0 s，新增 **0.51 MB** |
| 可选 no-browser | 289.8 MB | 289.8 MB | 745.5 MB | 22 | 76 s | 5.8 s，新增 0.51 MB |
| sakura-compat（共享工作流实测） | 508.9 MB | — | — | — | — | — |

- 默认镜像 **−10.3 %**（−55.9 MB 压缩，目标 10 %）达成。
- 可选镜像 **−46.8 %**（目标 30 %）达成；它是隔离实验 target，默认版未变，不会自动拉取。
- 仅源码重建的**下载增量**从 2.68 MB 降到 0.51 MB（−81 %），共享层从 10 层升至 13 层
  （可选镜像 14 层）；跨提交升级的层复用见 §4.5。
- 构建上下文从 156.5 MB / 2163 文件降到 12.0 MB / 618 文件（−92.4 %）。
- 生产 `sha-a394843` 的 du（Chromium 383M、字体 93M、site-packages 129M、共享库 504M）
  与审计同一量级，分解见 §3.1–3.3；没有重复 SSH。
- 功能面：默认镜像 31/32 项检查通过（唯一“失败”项是 i965 VAAPI 驱动，镜像只带 iHD，
  基线同样如此）；`docker-fnos.yml` 在候选分支同 SHA 跑通（见 §7）。

## 2. 方法（为什么数字来自 CI）

工作站没有 Docker（Windows，无 WSL 发行版），因此所有体积/层/时间/功能证据都在
`ubuntu-latest` 上产生，与发布构建同平台（`linux/amd64`）：

- `scripts/image_audit.py`：构建指定 target → `docker buildx --output type=oci` 导出 OCI
  layout 取**精确压缩层大小与 blob 摘要** → `docker run` 执行探测脚本 → 追加一次源码改动
  重建测增量。
- `scripts/image_audit_probe.sh`：在镜像内取 `dpkg Installed-Size`、`site-packages`、
  `du`、依赖目录、字体、最大文件清单，并跑功能检查（Chromium/chromedriver/Xvfb/VNC、
  中文渲染、HTTPS、FFmpeg、VAAPI、扩展、Sakura、`pip check`）。`#LIB` 记录对
  chromium/chromedriver/ffmpeg/iHD 的 `ldd` 结果先 `realpath` 去重，再输出每个库的
  字节数与 dpkg 归属，用于 §3.2 的共享库分解。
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
| `/usr/lib/chromium` | 400.6 MB | 单个 331 MB 的 `chromium` 二进制 + 24.9 MB chromedriver + 20.4 MB resources.pak + 10.8 MB icudtl.dat；`locales/` 只有 `en-US.pak` 一个（592,014 B），无可删多语言包 |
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

### 3.1 生产容器 du 对账（`sha-a394843`，#160）

用户已在生产容器 `sha-a394843` 用 SSH 只读核实下列 `du`。审计脚本用 `du -sbx`（表观
字节），生产用 `du -sh`（1 KiB 块，MiB）；小文件多的目录会因块分配偏大，单个大文件
两者应一致。没有重复 SSH，也没有传递凭据。

| 路径 | 生产 `du -sh` | 审计候选 `du -sb` | 可选 no-browser | 说明 |
| --- | --- | --- | --- | --- |
| `/usr/lib/chromium` | 383M | 400,622,411 B = 382.1 MiB | 同候选 | Chromium 树未改 |
| `/usr/share/fonts` | 93M | 42,927,328 B = 40.9 MiB | 同候选 | 基线 96,735,740 B = 92.3 MiB，候选只留 Sans |
| `site-packages` | 129M | 119,354,160 B = 113.8 MiB | 同候选 | 基线 124,895,992 B = 119.1 MiB；129M 是块口径，候选再删 selenium-manager |
| `/usr/lib/x86_64-linux-gnu` | 504M | 523,135,416 B = 498.9 MiB | 486,110,256 B = 463.6 MiB | 候选删了 Vulkan validation 层；生产基线多该层，块口径也偏大 |
| `/app/vendor/JavSP` | 12M | 840,980 B = 0.8 MiB | 同候选 | 基线 12,003,497 B = 11.4 MiB；只留运行期读取的 data/config |
| `/app/javsp_web` | 11M | 10,509,973 B = 10.0 MiB | 同候选 | 源码与静态资源 |

结论：生产 du 与 CI 审计同一量级，差异来自 `du` 口径与被删文件，不是漏算或重复计算。

### 3.2 依赖分解：Chromium、字体、共享库

**Chromium（`/usr/lib/chromium` 382.1 MiB）**

| 组成 | 大小 | 证据 |
| --- | --- | --- |
| `/usr/lib/chromium/chromium` | 331.4 MB | 单个二进制（多语言 pak 在 chromium-common） |
| `chromedriver` | 24.9 MB | 独立 `chromium-driver` 包 |
| `resources.pak` | 20.4 MB | 界面资源 |
| `icudtl.dat` | 10.8 MB | ICU 数据 |
| `libvk_swiftshader.so` | 5.4 MB | headless 软件 Vulkan/GL |
| `locales/en-US.pak` | 0.59 MB | **只有 1 个**，无多语言可删 |
| 其余 `chromium-common` | ≈7.2 MB | libEGL/GLESv2/vulkan、chrome_*.pak、snapshots、crashpad |

dpkg `Installed-Size`：chromium 316.5 MiB、chromium-common 65.3 MiB、chromium-driver
24.1 MiB，合计 405.9 MiB；与 `du` 的 382.1 MiB 差在 wrapper/配置与块口径。Chromium 的
`ldd` 闭包为 **49.8 MB / 101 个库**（`chromium_libs`），主要是 glib 3.9、opus 3.6、
libc 3.3、libstdc++ 2.5、gnutls 2.3、nss 1.9、cairo 1.4、X11 1.3、alsa 1.2；这些多数
基础镜像已有。真正只在默认镜像存在的浏览器系统库是默认↔可选
`/usr/lib/x86_64-linux-gnu` 的 **37.0 MB** 差集（GTK/NSS/X11 等），加图标、noVNC、
dpkg 记录，与 Chromium 树一起构成 461.3 MB 的默认→可选安装差。

**字体（`/usr/share/fonts`）**

四个 ttc 合计 93,343,956 B（89.0 MiB）：Sans Regular 19.5 MB、Sans Bold 20.1 MB、
Serif Regular 26.4 MB、Serif Bold 27.4 MB。候选只解包 Sans，字体目录 92.3→40.9 MiB
（−51.4 MiB；Serif 文件本身 53.8 MB）。中文证据：

- `cjk_regular` / `cjk_bold`：`fc-match` 命中 `NotoSansCJK-Regular.ttc` / `Bold.ttc`，
  PIL 墨量 973 / 1501。
- `chromium_cjk_render`：Chromium 自身管线渲染“中文字幕测试”，800×300 墨量 3893。
- `cjk_serif_fonts`：候选 `absent 0`（基线 `present 53,808,412`）。
- `cjk_serif_fallback`：`serif:lang=zh-cn` 回退到 `NotoSansCJK-Regular.ttc`，墨量 973；
  删除 Serif 不会让中文变成方框。

没有做字形子集化：片名含大量生僻字，按常用字裁剪会静默缺字，收益也不足以抵消风险。

**共享库（`/usr/lib/x86_64-linux-gnu` 498.9 MiB）**

| 组 | 大小 | 是否随 no-browser 消失 | 证据 |
| --- | --- | --- | --- |
| mesa DRI/llvmpipe：`libllvm19` + `mesa-libgallium` + `libz3-4` | 200.1 MB | **否** | 依赖链 `ffmpeg → libsdl2-2.0-0 → libgbm1 → mesa-libgallium → libllvm19 → libz3-4`；无浏览器镜像同样有这三个包；DRI 驱动由 GLX `dlopen`，不在任何 `ldd` 闭包里 |
| FFmpeg 加载闭包（211 个库） | 227.9 MB | 否 | `ffmpeg_libs`；flite 19.7、avcodec 16.9、x265 16.9、codec2 16.9、avfilter 14.4、placebo 9.4、svtav1 8.0、ssl 7.6、lapack 7.6、librsvg 6.2 |
| 浏览器专属系统库 | 37.0 MB | 是 | 默认 523.1 MB − 可选 486.1 MB；GTK/NSS/X11 等 |
| iHD VAAPI 驱动闭包 | 6.7 MB | 否 | `ihd_libs`：libstdc++ 2.5、libc 2.0、libm 1.0、libigdgmm 0.9、ld 0.2 |
| Chromium 加载闭包 | 49.8 MB | 是 | `chromium_libs`；含基础库，不能与上面相加 |
| chromedriver 加载闭包 | 11.3 MB | 是 | `chromedriver_libs` |

要点：`ldd` 只看 ELF 的 `DT_NEEDED` 与已加载对象，**看不到** mesa 的 DRI/GLX
`dlopen`，所以 200.1 MB 的 mesa 栈必须用 dpkg/依赖链证据；它和 FFmpeg 闭包有重叠，
各闭包之间也不能直接相加。mesa 栈在 no-browser 镜像中仍在，说明它不是浏览器专属：
Debian 的 `ffmpeg` 直接依赖 `libsdl2-2.0-0`，SDL2 依赖 `libgbm1`，`libgbm1` 依赖
`mesa-libgallium`，后者再拉 `libllvm19`/`libz3-4`。删 mesa 等于让 ffmpeg 无法装载，
不属于本路可安全删除的范围。

### 3.3 FFmpeg / iHD / VAAPI 运行时库证据

- `ffmpeg_libva ok`：`/usr/bin/ffmpeg` 的 `ldd` 直接解析到
  `libva.so.2 => /lib/x86_64-linux-gnu/libva.so.2`；`libva2` 版本 `2.22.0-3`。
- `ffmpeg_hwaccels` 含 `vaapi`；`iHD_drv_video.so` 18,157,784 B 在
  `/usr/lib/x86_64-linux-gnu/dri/`。
- `ihd_libva ok plugin-loaded-by-libva`：iHD 驱动本身**不**链接 libva（它的 6 个依赖是
  libstdc++/libc/libm/libigdgmm/ld/libgcc），由 libva 按 `LIBVA_DRIVER_NAME` 以插件方式
  `dlopen`；这是 libva 驱动模型的正常形态，不是缺库。
- 以上是静态/装载期证据。CI 无 `/dev/dri`，真实 `-hwaccel vaapi` 转码仍未测（§9）。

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
- 仅源码重建：基线 9.0 s / +2.68 MB → 默认 7.0 s / +0.51 MB、可选 5.8 s / +0.51 MB；
  默认与基线共享 13 层（基线 10 层），可选共享 14 层。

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
- 基线 ∩ 候选：5 层 / 43.26 MB（只有基础镜像层）——apt 与 pip 层因 `/var/log/apt`、
  `/var/log/dpkg.log` 的时间戳每次构建都不同而不可能字节相同。
- 候选 ∩ 可选：6 层 / 43.26 MB（基础镜像 + 一个 32 B 空层）。默认↔可选的依赖层
  虽然内容相同、都是 208.32 MB，但 digest 不同（208,321,765 B vs 208,322,106 B），
  registry 不能复用；浏览器层 199.13 MB 在切换变体时必须重新下载。
- 实际升级/切换下载量：基线→候选 445.69 MB，默认→可选 246.56 MB，可选→默认 445.69 MB；
  同缓存下仅源码重建才是 0.51 MB。只有构建可复现（去掉 apt/dpkg 日志时间戳、固定
  tar mtime）才可能让 208.32 MB 依赖层跨变体共享，本任务未改。

### 4.5 变体账本：可减层、共享层、增量

| 项目 | 默认 `release` | `release-nobrowser` | 差 |
| --- | --- | --- | --- |
| 压缩 OCI | 488.94 MB | 289.82 MB | −199.13 MB |
| 安装文件 | 1206.81 MB | 745.51 MB | −461.29 MB |
| 层数 | 21 | 22 | +1 |
| 全量构建 | 91 s | 76 s | — |
| 仅源码重建 | 7.0 s / +0.51 MB / 13 共享层 | 5.8 s / +0.51 MB / 14 共享层 | — |

- 压缩层构成：默认 488.94 = 基础 43.26 + 依赖 208.32 + 浏览器 199.13 + pip 35.31 +
  应用 2.93；可选 289.82 = 基础 43.26 + 依赖 208.32 + pip 35.31 + 应用 2.93。
  浏览器层是唯一在默认版存在、在可选版完全不存在的整层。
- 默认版唯一能整层删除的是浏览器层：压缩 199.13 MB、解包 461.3 MB（Chromium 树
  400.6 MB + 浏览器专属系统库 37.0 MB + 图标/noVNC/dpkg 等约 23.6 MB），删它即
  `release-nobrowser`，会失去真实浏览器抓取、登录态、手动浏览器 + VNC。其余大头不是
  “可减层”：mesa 200.1 MB 由 ffmpeg → SDL2 → libgbm1 → mesa-libgallium 链带入，
  FFmpeg 闭包 227.9 MB 在两个变体都在，删了 ffmpeg 无法启动；pip 层 35.31 MB 全部被 import；
  uvloop 16.6 MB 是事件循环性能；docs 5.3 MB 是许可证。
- 默认版已经减掉的：Serif 53.8 MB、Adwaita 光标 12.0 MB、tcltk 3.0 MB、
  vendor 非运行期 11.2 MB、selenium-manager 5.3 MB；合计安装 −85.5 MB、压缩 −55.9 MB。
- 共享层：默认↔可选只有基础镜像 43.26 MB 字节相同；依赖层 208.32 MB 逻辑相同但 digest
  不同（见 §4.4）。若两者都发布，切换变体的下载量是 246.56 MB（去可选）或 445.69 MB
  （回默认），不是 0。
- `release-nobrowser` 永远不是默认：`Dockerfile` 最后阶段是 `FROM javsp AS release`，
  `docker-fnos.yml` 构建时不传 `target`，因此发布构建只会得到默认镜像；可选 target 必须
  显式 `--target release-nobrowser --build-arg JAVSP_WEB_BROWSER=0`，且该阶段有
  `RUN test "$JAVSP_WEB_BROWSER" = "0"` 守卫。

## 5. 被否定的“瘦身”（避免假减肥）

| 方案 | 结果 |
| --- | --- |
| 删除 Flite 语音库 `/usr/lib/x86_64-linux-gnu/libflite_cmu_*.so*`（26.9 MB） | **CI 构建直接失败**：`ffmpeg: error while loading shared libraries: libflite_cmu_us_awb.so.1`。它们是 libavfilter 的 DT_NEEDED，不是可选数据。已回退 |
| 排除整个 `/usr/share/icons/*`（13.3 MB） | `libgtk-3-common` 安装脚本失败（图标缓存），改为只排除 Adwaita 光标 |
| 删除 `libLLVM.so.19.1`（129.7 MB）/ `libgallium` / `libz3` | 未做。**无浏览器镜像同样包含这三个包**（200.1 MB），依赖链是 `ffmpeg → libsdl2-2.0-0 → libgbm1 → mesa-libgallium → libllvm19 → libz3-4`，不是 Chromium 专属；手动删 `.so` 会让 ffmpeg 无法装载，属于“后层删除假瘦身” |
| 删除 pip（5.7 MB） | 未做。`docker-fnos.yml` 的容器内测试用 `python -m pip install pytest` |
| 删除 `ensurepip`（1.9 MB） | 未做。它在基础镜像层，后层 `rm` 只是 whiteout，镜像不变 |
| 移除 `uvloop`（16.6 MB，`uvicorn[standard]`） | 未做。事件循环性能是真实收益，为 16 MB 换取性能回退不值得 |
| 裁剪 chromium 本地化包 | 不适用：`/usr/lib/chromium/locales/` 只有 `en-US.pak` 一个（592,014 B），没有多语言包可删 |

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
| 中文 serif 回退 | —（旧探针） | ok Sans fallback ink=973 | ok |
| Serif 字体文件 | —（旧探针） | absent 0 | absent 0 |
| Chromium locales | —（旧探针） | 1 file / 592,014 B | 预期缺失 |
| HTTPs（系统 CA） | ok | ok | ok |
| FFmpeg/ffprobe | ok 7.1.6 | ok 7.1.6 | ok |
| FFmpeg 链接 libva | —（旧探针） | ok `libva.so.2` / 2.22.0-3 | ok |
| iHD 驱动 | iHD ok 18.2 MB，i965 缺失 | 同基线；`plugin-loaded-by-libva` | 同基线 |
| 加载闭包 | —（旧探针） | chromium 49.8 MB/101、chromedriver 11.3 MB/20、ffmpeg 227.9 MB/211、iHD 6.7 MB/6 | 仅 ffmpeg/iHD 同值 |
| 扩展包 manifest | ok | ok | ok |
| noVNC / x11vnc | ok / ok | ok / ok | 预期缺失 |
| Sakura 侧车 | 不在此 target | 不在此 target | 不在此 target |
| `pip check` | ok | ok | ok |

- 中文：`chromium_cjk_render` 用 Chromium 自身管线渲染“中文字幕测试”，像素墨量 3893；
  `fc-match sans-serif:lang=zh-cn` 命中 `NotoSansCJK-Regular.ttc`，bold 命中
  `NotoSansCJK-Bold.ttc`（`javsp_web.local_preview` 与浏览器都用这两支）。
  `cjk_serif_fallback` 在 Serif 被删后仍命中 Sans 并渲染（ink=973），候选
  `cjk_serif_fonts absent 0`，说明中文不会缺字或方框。
- 手动浏览器：在 `:99` 上以 `docker-entrypoint.sh` 相同方式启动 Chromium，进程存活
  （`chromium_headed ok alive-on-Xvfb`），并检查 `x11vnc 0.9.17`、`/usr/share/novnc/vnc.html`。
- VAAPI 运行时：`ffmpeg_libva ok`（解析到 `libva.so.2`，`libva2 2.22.0-3`），
  `iHD_drv_video.so` 18.2 MB 是 libva 插件（`plugin-loaded-by-libva`，不直接链接 libva），
  其闭包 6.7 MB；CI 无 `/dev/dri`，真实转码未测（§9）。
- Sakura/扩展/插件：`docker-fnos.yml` 在同一 SHA 的候选分支实测通过（`Verify SakuraMedia
  Host API 18`、`verify_sakura_plugins.py --live`、容器内 pytest 全绿），
  该工作流同时记录 `javsp-web-fnos:verify` ≈ 488.9 MB、`sakura-verify` ≈ 508.9 MB
  （最终审计重建为 488,946,245 B，差异来自构建时间戳）。

## 7. CI 证据

- `docker-fnos.yml`（`workflow_dispatch`，ref=`perf/nasv2-F-image`）：run 49077758223 ✔
  默认镜像构建、`Record image size`、浏览器/媒体 smoke、Sakura 18 与 live 插件校验、
  容器内 5 组 pytest 全通过。后续提交只改探针/报告，镜像内容未变。
- `docker-image-audit.yml`：产生本轮 JSON 的 run 49079538533（`a9d30ff`，release +
  release-nobrowser 两 target）✔；探针注释变更后的 run 49080193480（`5a652f08`）两 target
  重建同样 ✔。此前 run 49078383098（候选）、49078389078（基线）同样通过。

## 8. latest / 生产风险

- 本分支**没有**更新 `latest`、没有推送 registry、没有合并 `main`、没有部署；审计工作流
  无 registry 登录，`docker-fnos.yml` 的推送步骤仍只在 `main`/`v*` 上生效。
- `docker-fnos.yml` 的 latest 触发条件已按当前文件与 GitHub 默认分支核实：
  1. `on.push.branches: [main]`、`tags: ["v*"]`，另加 `workflow_dispatch`；
  2. metadata 为 `type=raw,value=latest,enable={{is_default_branch}}`，GitHub API
     `default_branch=main`，所以只有 `main` 会生成 `latest`；
  3. 推送步骤 `if: github.ref == 'refs/heads/main' || startsWith(github.ref, 'refs/tags/v')`。
  因此**合并 `main` 会自动构建并推送 `latest`**；`v*` 只推版本 tag 与 sha；在 `main` 上手动
  dispatch 也会推 `latest`，在分支上 dispatch 不会。**未确认前不合并 `main`、不更新
  `latest`**；若要停用自动更新，需另改该工作流的触发/推送条件，本任务未动该文件。
- 回退：镜像层面回退只需 revert 实现提交 `037d416`（`Dockerfile`+`.dockerignore`），
  基线 SHA 为 `a39484325a7ad2dd65b9e63481904b411d3de157`（已实测 544.8 MB 可用镜像）。
- 基础镜像漂移（已记录未修改）：`python:3.12-slim` 现为 Debian **trixie**，而 `Dockerfile`
  顶部注释与 sakura 阶段仍写 bookworm；本任务保持选择不变，避免引入未验证的 glibc/包版本变化。

## 9. 未测 / 需要硬件

1. `/dev/dri` 真实 VAAPI 转码（CI 无 GPU）：已验证 ffmpeg 链接 `libva.so.2`（2.22.0-3）、
   iHD 驱动存在且按 libva 插件加载、`-hwaccels` 含 vaapi；未跑真实硬解/转码。
2. 手动浏览器的交互流程（登录、验证码、Cookie 回填）：只验证了 X11 启动与页面渲染。
3. FNOS 真机安装/升级、`/video` 挂载与 `app_update` 在线更新路径。
4. ARM64、非 amd64 平台。
5. 计划原件在仓库外 `C:/Users/CRUZ/.orca/bots/gptbot/docs/superpowers/plans/2026-12-13-javsp-nas-v2.md`；
   仓库内没有同名文件，本报告按任务书给出的 §2/§3F/§4 判据执行。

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

本报告的候选/可选原始 JSON 来自 `a9d30ff` 的 audit run 49079538533；基线 JSON 来自
`audit/nasv2-F-baseline` 的 run 49078389078。重新生成对比表：

```bash
python scripts/image_audit_compare.py baseline.json candidate.json optional-nobrowser.json
```