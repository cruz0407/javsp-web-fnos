# SakuraMedia Host API 18 插件

JavSP Linux 版可接入 SakuraMedia 元数据与榜单来源，并可为已有演员订阅补充作品。安装目录和配置由服务器管理员管理。功能默认关闭。

## 安装

1. 核对下方兼容性清单及发布页的 SHA-256 和许可证。解压插件到 `$JAVSP_WEB_DATA_DIR/sakura-packages/<plugin_id>/`，目录中直接放置 `manifest.json` 与 `__init__.py`。Docker 默认数据目录为 `/app/data`。也可设置 `JAVSP_SAKURA_PLUGIN_DIR=/plugins`，并挂载独立只读目录 `./sakura-packages:/plugins:ro`。
2. 在 `$JAVSP_WEB_DATA_DIR/sakura-plugins.json` 中登记插件。文件及其所在目录只授权 JavSP 的运行账号和管理员。Unix 建议配置文件权限 `0600`。以下配置启用 JavRanking 榜单联网。`metadata`、`ranking`、`actor_movies` 和 `network` 均默认为 `false`。插件自定义选项写在可选的 `settings` 对象里。管理员也可以登录后进入「系统设置 → 插件管理」，在网页中启停能力、修改联网权限和插件设置；网页保存仍写入同一个 `sakura-plugins.json`，并保留其他插件条目和未显示字段。插件声明 `SecretStr`、`writeOnly` 或 JSON Schema `format: password` 的设置字段不会回传浏览器；留空保留已保存值，填写后替换。

   ```json
   {
     "sakuramedia_javranking": {
       "ranking": true,
       "network": true
     }
   }
   ```

3. 用管理员账号访问 `/api/discovery/plugins` 或「系统设置 → 插件管理」检查加载情况。`/next` 的「发现」和「排行榜」会列出已启用的榜单，每块榜单作为独立来源。插件管理页从挂载目录 `$JAVSP_WEB_DATA_DIR/sakura-packages/`（或 `JAVSP_SAKURA_PLUGIN_DIR`）读取已挂载插件，每个插件目录需要 `manifest.json` 和 `__init__.py`。网页不会安装、下载或上传插件。修改 `sakura-plugins.json` 或网页保存后，新调用会读取新配置。修改容器环境变量后重建容器。

插件依赖由管理员在自有镜像构建时固定版本并安装。ZIP 预检、市场预检、确认和插件宿主统一使用实际运行插件的解释器：设置了 `JAVSP_SAKURA_PYTHON` 时使用该绝对路径，否则使用主服务解释器。宿主以只读探测查询目标解释器的实现、版本、ABI、CPU 架构和 PEP 508 环境标记，预检不导入插件。兼容检查按目标解释器核对 `requires_python`、原生扩展的 CPython ABI 与 CPU 架构、依赖版本及环境标记；同一插件包可同时提供多个 ABI/架构构建，只要存在与目标匹配的一项即可。解释器路径不存在、不可执行或无法探测时返回明确错误。预检只校验 manifest 声明的依赖；Nuitka 等编译扩展可能在运行时导入 manifest 未声明的模块（官方 AVMOO 与 JavDB 评论包使用 `httpx`、`loguru`、`pydantic`），这类缺口会在首次加载时以 `dependency_missing` 出现，运行日志和错误详情会给出缺失模块名。构建及运行均不自动下载插件或插件依赖。首版接受普通 PEP 508 依赖与环境标记，URL 和 extras 依赖有独立诊断。要求 Linux x86‑64 或 arm64、Linux Landlock ABI 3 以上和 `libseccomp.so.2`。Windows 和 Windows EXE 无法应用此隔离，插件会被拒绝加载。

默认镜像使用 CPython 3.12；当前发布流水线只构建 `linux/amd64`。市场中的原生插件目前提供 `cpython-310` 的 x86‑64 与 arm64 两个 `.so`，因此默认 3.12 镜像会明确拒绝这些包，而不会误判为缺依赖。插件需要 3.10 时，用 `docker build --target sakura-compat -t javsp-web:sakura-compat .` 构建可选镜像。它单独为插件子进程提供 CPython 3.10，主服务仍用 3.12。CPython 3.10 已结束安全维护，建议只在隔离验证环境运行此目标。也可通过 `JAVSP_SAKURA_PYTHON` 指向受信任的绝对解释器路径，并为其安装 `pydantic>=2.11,<3`、`packaging>=26,<27`、`httpx>=0.28,<1` 和 `loguru>=0.7,<1`；`sakura-compat` 目标已包含这些包。当前发布流水线只构建 `linux/amd64`；arm64 需要在本机或 arm64 runner 上用 `docker buildx build --platform linux/arm64 --target sakura-compat` 构建，并在 arm64 内核上验证 Landlock ABI 3、`libseccomp.so.2`、CPython 3.10 原生扩展加载和插件回调。官方市场原生包同时提供 `cpython-310` 的 x86‑64 与 arm64 `.so`；JavSP 仓库没有 arm64 镜像或真机验收记录，未实测前不承诺 arm64 运行。

## 权限与数据

- 每次调用在子进程重新执行 `register(context)`。插件只收到自己的设置和数据目录，工作目录为 `$JAVSP_WEB_DATA_DIR/sakura-plugin-data/<plugin_id>/`。插件代码和解释器运行库只读。进程清空继承环境中的凭据和代理，移除 Linux capabilities，并由 Landlock 和 seccomp 限制文件、进程和套接字访问。
- 遇到 `permission_denied` 时，检查容器内 JavSP 运行用户是否可遍历插件包目录、读取包内文件以及写入插件自己的数据目录。插件子进程没有 Linux 的文件权限绕过能力。即使主服务以 root 运行，其他 NAS 用户名下的 `0600` 插件文件也会导致导入失败。按容器内实际 UID/GID 为插件包授权，避免递归修改整个数据卷的权限。
- `network: true` 允许 IPv4/IPv6 TCP 和 UDP 出站访问。部署者应通过专用网络和防火墙限制出站目标，阻止访问局域网、容器宿主和其他服务。仅安装可信插件。操作系统限制主要隔离文件和服务，插件可向其获准访问的目的地发送自己的配置和调用参数。
- 单次最多 12 秒，地址空间 384 MiB，单文件 24 MiB，回包与每次日志读取上限 1 MiB。同一插件的调用串行化。宿主不转发 stdout/stderr、原始异常、Cookie 或设置。短期任务诊断显示错误类别。插件专属数据会持久化，应纳入数据卷配额与备份。
- 插件任务、评论、互动统计、媒体 Provider、数据库接口、下载控制和其他宿主扩展不开放。诊断端点报告不支持的扩展与忽略的任务数。

## 接入行为

- **元数据**按配置顺序获取第一个验证通过的插件结果。已有刮削来源继续补齐可用字段。番号严格规范化匹配，映射标题、简介、演员、标签、日期、时长、片商、导演、系列与图片。封面和剧照必须位于插件的同一个 `metadata-tmp` 请求目录。接受完整解码的 JPEG、PNG、WebP 静态图。单图 20 MiB，最短边 16 像素，最大 2400 万像素。宿主接管图片后清理交付目录。整理事务仍负责逐张发布和生成海报。插件空结果、错误、超时或图片无效时，现有刮削来源继续工作。AVMOO 图片回退仍由刮削预设控制。
- **榜单**以 `sakura.<plugin_id>.<source_key>.<board_key>` 作为来源 ID，按插件次序保留原始名次。去重或跳过无效番号时保留名次间隔。缓存按来源和周期保存抓取完成时间。刷新失败时保留旧缓存并显示诊断。榜单先显示番号，并与本地入库状态匹配。
- **演员订阅**继续使用已确认的 JavDB 演员 ID。仅给通过本地验证的插件开启 `actor_movies`。插件接收稳定的演员身份、姓名与无歧义别名。单次增量调用最多八页，按规范番号去重。成功结果、最后消费的游标和完成时间一起写入订阅文件。API 18 的 `next_cursor` 只在当次同步内有效。下一次从空游标开始，增量范围由插件保存在自己的数据目录。异常不会覆盖旧结果，下次自动或手动刷新可重试。此功能不发起下载。

## 逐插件支持清单

基准为 SakuraMedia Host API 18。开发文档提交 `f0de97e6aaac8e0eec712845084b6fcd4ab1308b`，SDK 提交 `fa09aebd293add6e75f014c9935fd8d8970894dc`，市场索引提交 `01e1ea92b41be3d28596179fbde04bca06a3d0f5`。三仓为 PolyForm Noncommercial 1.0.0。插件许可按各自发行页为准。JavSP 仓库和镜像不包含上游插件代码或二进制。 [开发文档](https://github.com/tinypinglite/sakuramedia/blob/f0de97e6aaac8e0eec712845084b6fcd4ab1308b/wiki/zh-CN/guide/plugin-development.md) · [SDK](https://github.com/tinypinglite/sakuramediabe/tree/fa09aebd293add6e75f014c9935fd8d8970894dc/plugin-sdk) · [市场索引](https://github.com/tinypinglite/sakuramedia-plugin-market/tree/01e1ea92b41be3d28596179fbde04bca06a3d0f5)

| 插件 | 能力与验证范围 |
| --- | --- |
| `example_hello_metadata` | 公开 Python 样例。容器检查加载、元数据、封面交付与清理、空结果。样例未声明演员作品方法。 |
| `example_ranking_source` | 公开 Python 样例。容器检查加载、返回顺序与无效周期。宿主忽略样例定时任务。 |
| `example_reviews_stats` | 公开 Python 样例。容器检查声明可读，评论与互动统计能力明确不支持。 |
| `sakuramedia_javranking` 1.3.2 | MIT，纯 Python，要求 Python ≥3.10。容器检查四块榜单的注册及 `dmm_weekly/all` 联网抓取。其余三块榜单未联机验证。 [发布包](https://github.com/InkiChang/sakuramedia_javranking/releases/tag/v1.3.2) · [许可证](https://github.com/InkiChang/sakuramedia_javranking/blob/v1.3.2/LICENSE) |
| `sakuramedia_avmoo_metadata` 0.2.1 | PolyForm Noncommercial 1.0.0，Linux x86‑64/arm64 的 `cpython-310` 原生扩展。已核对包和 manifest。默认镜像的 CPython 3.12 ABI 不兼容。可选 3.10 镜像的回调未验收。它与 JavSP 原有 AVMOO 补图是两项独立功能。 |
| `sakuramedia_javbus_metadata`、`sakuramedia_dmm_metadata`、`sakuramedia_fc2_metadata`、`sakuramedia_fc2cmadb_metadata`、`sakuramedia_javlibrary_metadata`、`sakuramedia_javdb_ranking`、`sakuramedia_more_rank_movies` | API 18 市场包，具体 Python ABI、依赖和扩展点未实测。 |
| `sakuramedia_actor_metadata`、`sakuramedia_115_provider`、`sakuramedia_guangyapan_provider`、`sakuramedia_local_provider`、`sakuramedia_javdb_comment`、`sakuramedia_subtitlecat`、`sakuramedia_movie_scrape_translate` | 主用途超出兼容层支持的扩展点。未验收。 |

`sakuramedia_judge_collecttion_movie` 的合集判定不再依赖插件：JavSP WEB 已内置 0.2.9 的时长与番号规则、人工优先语义和懒判定迁移，见 [合集影片判定](reports/collection-judge-20261206.md)。
| JavSP 独立测试夹具 | 验证演员作品分页、去重与失败隔离。没有已验证可用于本版的市场演员作品插件。 |

固定下载文件的 SHA-256：

```text
f823b8586cb80ade451606bbcda057ea3600c83f4ee6628f4ed93d0e8755193d  SDK 提交 tar.gz
25a2789b3fdc07c54976638e579ee7dc982ccdd5972f17b06f0647f0c8a1dd68  sakuramedia_javranking-1.3.2.zip
ea12e118ef51d1d2d7754062f016d71e965c6b47f07387fff955cf8be07f5373  sakuramedia_avmoo_metadata-0.2.1.zip
```

## 禁用、回滚与复测

把某项能力改为 `false`，或从配置文件移除该插件。等待已启动的调用结束后再替换插件目录。历史榜单缓存、已有订阅发现及已写入的 NFO、图片和媒体路径会保留。如需回滚插件，恢复旧版包和匹配配置，必要时同时从备份恢复该插件的独立数据目录。

Docker 发布任务使用隔离容器检查内核限制、官方样例、市场包及原有流程。下载上述固定归档到独立目录，在 Linux 镜像中执行 `PYTHONPATH=/app python /app/scripts/verify_sakura_plugins.py <sdk.tar.gz> <javranking.zip> --live`。省略 `--live` 时只检查本地静态能力与市场包注册。`--live` 下 JavRanking `dmm_weekly/all` 仍按 200 响应严格校验榜单格式与条目数（≥70）；外部页面返回 HTTP 错误或网络不可达、超时时，只打印 warning 并跳过这一项联网检查，构建与发布继续。开发夹具使用 `python -m pytest -q tests/test_sakura_plugins.py tests/test_discovery_subscriptions.py tests/test_core_pipeline.py tests/test_sakura_artwork.py`。
