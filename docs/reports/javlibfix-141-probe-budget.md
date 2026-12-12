# javlibfix 探活预算与工作台同片验证（item 141）

## 结论

1. 旧探活把 20 秒普通请求超时误报成父进程截止，实际子进程截止是 35 秒；父进程只用 `timeout` 文案，没有记录本次耗时。
2. `_apply_status` 只在 `elapsed_ms` 为真时更新，超时和失败会保留上一轮耗时（NAS 快照中的 5092 ms）。
3. 探活和真实刮削都优先加载 `data/crawlers/javlibfix.py`。NAS 自定义文件 SHA256 为 `05926c88…`；本次工作区内置版 git blob 为 `c5c9a3d8…`（Windows 工作区换行后文件哈希为 `aab9d454…`）。
4. 自定义脚本在第一个入口失败时直接 `raise`，不会尝试配置镜像；内置版会继续下一个入口。真实站点实测：自定义版 68.1 秒报挑战失败，内置版 128.3 秒成功；同一 SMRA-006 内置版 103.5/95.7 秒取得真实标题与封面，修补后的自定义副本 111.8 秒成功一次。
5. 修复后预算按实际预设计算：普通请求上限 20 秒 + 2×(FlareSolverr 等待 60 秒 + 15 秒余量) = 170 秒；父进程另留 15 秒，等待方共用 170 秒。合法慢请求不再被 35 秒硬杀。
6. 从 NAS 原 open 状态（50 次失败、旧耗时 5092 ms）实测：未修补自定义脚本先失败；修补副本探活 145.4 秒成功后，工作台任务 `ad9a86c2f37e` 成功写出 NFO、封面、fanart 和 19 张 extrafanart，所有元数据字段来源均为 `javlibfix`。

## 复现现场

- 调查基线：`origin/main` `de6273d8d19fda4d01d7304a11c29179924e3396`。工作区原有未提交改动已保留（`.tmp/pre-align-work.patch`），分支已对齐该基线。
- 原 NAS 健康记录（脱敏副本）：
  - `status=timeout`，`reason=探活超过 20 秒未返回`
  - `elapsed_ms=5092`，`consecutive_failures=50`，`trips=294`，`origin=probe`
- 旧代码路径：
  - `_default_runner` 实际 `subprocess.run(timeout=timeout + 15)`，即 20+15=35 秒；
  - `TimeoutExpired` 只返回文案中的名义 `timeout`；
  - `_apply_status` 为 `if elapsed_ms: record['elapsed_ms'] = ...`，失败/预算不足时保留旧值。
- 模块来源实测（新探活结果内记录）：
  - 自定义：`data/crawlers/javlibfix.py`，SHA256 `05926c88303b6c9402c4173ea6e917ba18025f8cefc43bb94707d81c0c4b63f1`
  - 内置：`vendor/JavSP/javsp/web/javlibfix.py`，git blob SHA256 `c5c9a3d86c4d105003d2e1b3d0851f2e90dc9b1d83490e25a87227221bee6276`
  - 探活样本 `IPX-001`，普通请求上限 20 秒，服务等待 60 秒，子进程预算 170 秒，父截止 185 秒。

## 真实站点对照

| 场景 | 结果 |
| --- | --- |
| NAS 自定义脚本探活 | 68.1 秒，`challenge_required`，第一个入口挑战失败后不再尝试镜像 |
| 内置脚本探活 | 128.3 秒，`ok`，镜像兜底成功 |
| 内置脚本 SMRA-006 | 103.5 / 95.7 秒，`dvdid=SMRA-006`，真实标题、封面 `pics.dmm.co.jp/.../2smra006pl.jpg` |
| 原自定义脚本 SMRA-006 | 6.4 秒 `ProtocolError`；另一轮 66.5 秒挑战失败 |
| 最小修补副本 SMRA-006 | 111.8 秒成功；另一轮 71.4 秒双入口传输截断 |

真实站点存在波动，修补后仍可能遇到双入口截断；本次不宣称站点稳定恢复。

## 代码修复

- `javsp_web/health_probe.py`：改用 `time.monotonic()`；每条退出路径都输出本次 `elapsed_ms`；输出 `stage`、`request_timeout_ms`、`service_wait_ms`、`module_path`、`module_sha256`、`sample`；配置/预算失败标记 `inconclusive`。
- `javsp_web/source_health.py`：
  - `_apply_status` 始终覆盖本次耗时，允许真实 0，缺失写 `null`；
  - 记录子进程预算、父截止、请求上限、服务等待、阶段、模块来源和 SHA；
  - `inconclusive` 不清零、不误熔断；open/half_open 保持或恢复 open 并重置有界冷却；
  - 重启时把持久化的 `half_open` 恢复为 `open`，避免永久卡住；
  - 探活截止按实际预设的 FlareSolverr 等待计算；手动、定时、冷却和等待方共用同一截止；
  - 探活配置写入失败按单源无法判定处理；
  - `skip_details()` 提供任务日志与界面的跳过原因。
- `vendor/JavSP/javsp/web/health.py`：新增 `inconclusive` 状态；浏览器挑战失败归为 `challenge_required`；原始 `ProtocolError`/`IncompleteRead` 归为真实 `network_error`。
- `vendor/JavSP/javsp/__main__.py`：worker 跳过事件带实际原因。
- `javsp_web/tasks.py`：任务日志写入实际跳过原因。
- 前端：显示本次耗时、阶段、预算明细、跳过标记和“下次复测”。

## 自定义脚本迁移（未写入 NAS 用户文件）

NAS 上的 `data/crawlers/javlibfix.py` 保持原样。若要让它像内置版一样尝试配置镜像，最小改动为：

```python
        try:
            response = request.get(candidate, delay_raise=True)
        except (CredentialError, SitePermissionError):
            raise  # 不吞掉登录、权限与取消类错误
        except Exception as exc:
            # 浏览器/镜像失败与原始传输异常都应继续尝试下一个入口。
            failures.append(f'{urlsplit(candidate).hostname}: {type(exc).__name__}: {exc}')
            continue
```

不要删除用户的同名文件，也不要用内置版覆盖。修改前保留备份，修改后重启应用并先跑一次单源探活。

## 工作台验收

隔离数据、独立输入目录、仅启用 `javlibfix`，不读取旧 NFO/图片，不使用其他来源。

- 原 open 起点：`status=timeout`、`failures=50`、`reason=探活超过 20 秒未返回`。
- 未修补自定义脚本：任务 `d73eb80081af` 失败，`javlibfix` 跳过原因为“已熔断，等待冷却：探活超过 20 秒未返回”，未写出文件。
- 修补副本：
  - 探活 145.4 秒成功，熔断关闭，失败计数清零；
  - 任务 `ad9a86c2f37e` 成功，耗时 224.8 秒；
  - 产出 `movie.nfo`、`poster.jpg`（378×538）、`fanart.jpg`（800×538）、19 张 `extrafanart/*.png`、`SMRA-006.srt`；
  - `crawler_details.javlibfix.status=success`，`dvdid=SMRA-006`；
  - `field_sources` 中 title/cover/actress/director/duration/genre/producer/publish_date/publisher/score/url/dvdid 全部为 `javlibfix`；
  - 封面来源 `https://pics.dmm.co.jp/mono/movie/adult/2smra006/2smra006pl.jpg`；
  - NFO 标题、番号、首映日、片商、时长、演员与实际详情一致；
  - 恢复后健康记录 `status=ok`、`breaker=closed`、`consecutive_failures=0`，`channel-health-skip.json` 已移除 `javlibfix`。
- 任务日志顺序证明走的是修补后的自定义脚本：主站挑战失败 → 尝试人工验证入口（本机无面板服务）→ 继续 `f101w.com` → FlareSolverr 取得页面 → 解析成功。内置版在人工验证失败时会直接抛出，不会继续镜像。

## 验证命令

- `python -m pytest tests/test_source_health.py tests/test_channel_probe_budget.py tests/test_core_crawler_deadline.py tests/test_task_scans.py tests/test_task_store.py`
  - 结果：147 passed，11 subtests passed。
- `cd frontend && npm run typecheck && npm test && npm run build`
  - 结果：typecheck 通过；92 项前端测试通过；生产构建通过。
- `gh workflow run docker-fnos.yml --ref cruz0407/javsp-javlibfix-breaker`，运行 `48948251401`，同 SHA `f71a35bdb3c85d2f19ee8c44723cb105461e9c7a` 成功；镜像 `javsp-web-fnos:verify` 大小 538,421,693 字节。
- 受控 HTTP：慢成功、预算不足、明确请求超时、403 挑战、无结果、并发单探、重启、旧耗时污染均有测试覆盖。
- 真实慢请求：修补副本探活 145.4 秒成功；工作台任务 224.8 秒成功。

## 缺口

- 真实站点仍可能出现 FlareSolverr 60 秒挑战超时或双入口传输截断；本次通过重试和镜像兜底成功，未绕过人工验证。NAS 上的 Chromium/noVNC 人工验证入口保留。
- 本地没有 Docker CLI；已用 GitHub Actions 同 SHA 构建、冒烟和容器内测试通过，未在本地重复构建。
- 未修改 NAS 配置、生产熔断、影片文件；未部署。
- 前端只做了类型检查、单元测试和构建，未做真实浏览器截图验证。
