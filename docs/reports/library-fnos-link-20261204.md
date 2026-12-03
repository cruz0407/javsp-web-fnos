# 新版影片库飞牛联动与全库同步数据库缺失（2026-12-04，item 63）

## 结论

生产容器 `7b0117125b5c` 的 `/trim/db`、`/trim/img` 没有挂载。配置里的数据库路径本身正确
（`/trim/db/trimmedia.db`），宿主数据库也确实存在于
`/usr/local/apps/@appdata/trim.media/database/trimmedia.db`；容器内看不到它，所以：

- 影片库详情查询播放入口返回 404；
- 全库同步报 `打开数据库失败：数据库不存在：/trim/db/trimmedia.db`。

不是路径映射错误，不是数据库文件损坏，也不是飞牛条目未扫描。恢复方式是给现有容器补回
`/trim/db`（读写）和 `/trim/img`（读写）两个挂载后重建，而不是只重启容器。

## 生产只读证据

- 容器：`7b0117125b5c`，镜像 `ghcr.io/cruz0407/javsp-web-fnos:sha-2ad9c02`，运行中，端口 8090/8091。
- 实际 binds：
  - `/vol1/1000/javsp/data -> /app/data`
  - `/vol1/1000/javsp/https-test/certs -> /certs:ro`
  - `/vol1/1000/飞牛影视/11 -> /video:ro`
  - **无 `/trim/db`，无 `/trim/img`**
- 旧备份 inspect（`backup-20261204-011848/tmp-prod-inspect.json` 与
  `backup-20261204-022342/tmp-before-20261204-022342.json`）同样只有 data/certs/video，没有 `/trim`；
  说明该挂载在更早的部署中就已丢失。
- `data/fnos_bridge.json`：`trim_db=/trim/db/trimmedia.db`、`trim_img_dir=/trim/img`、
  `path_map={"/video":"/vol1/1000/飞牛影视/11"}`、`media_dirs=["/video"]`。
- 宿主数据库（通过同一镜像的临时只读/复制容器核对，未写生产）：
  - 路径：`/usr/local/apps/@appdata/trim.media/database/trimmedia.db`
  - 权限：`0600`，uid/gid `0/0`
  - 大小：`1,060,864` 字节
  - sha256：`e813706a52e95efa09f86fc8888f1b91dc0136ca1ea09607c8be46cfc8aba5c2`
  - `PRAGMA integrity_check = ok`，`user_version = 0`，`item` 表 172 行
  - 目录内还有 `trimmedia.before-subtitle-fields-*.bak` 等既有备份，未创建空库
- 飞牛图片目录：`/vol2/trim.media/img` 存在，因此 `/trim/img` 的宿主源有效。
- ATID-710 条目：
  - `item.guid = df95cd2ecb0a4188a5e341f9dc1a74bb`
  - `type = Movie`
  - `path = /vol1/1000/飞牛影视/11/ATID-710/4k688.com@ATID-710.mp4`
  - 与 `/video/ATID-710/4k688.com@ATID-710.mp4` 经 `/video -> /vol1/1000/飞牛影视/11` 映射后完全一致。
- 生产应用任务：任务 `a66ed4e11123`，媒体库索引 `indexed-ef4560cc41cbb8d70d21c863`，均指向上述 ATID-710 路径。

## 隔离副本验证

使用生产数据副本、同一镜像 `sha-2ad9c02`、同一 `path_map`，在隔离容器中验证：

1. 挂载宿主数据库目录到 `/trim/db`，读写：
   - `GET /api/tasks/a66ed4e11123/playback` 返回 200；
   - 链接为 `http://127.0.0.1:5666/v/video/df95cd2ecb0a4188a5e341f9dc1a74bb`，条目名与 ATID-710 一致。
   - HTTP 18090 与 HTTPS 18091 登录后结果相同；页面从影片库搜索 ATID-710、进入详情后显示
     「飞牛影视 · ATID-710 …」按钮，点击在新标签打开对应条目。
2. 将 `/trim/db` 改为只读挂载时，SQLite 报 `unable to open database file`。该库使用 WAL，
   `/trim/db` 必须读写；`/trim/img` 同理需要读写。
3. 全库同步副本：
   - `run_once(dry_run=True)`：找到 1 个 NFO，更新 1，失败 0；
   - `run_once(dry_run=False)`：更新 1，失败 0，并在副本目录生成
     `trimmedia.db.nfo-bridge-<时间>-<随机>.bak`；
   - 生产数据库和全库同步均未触发。
4. 封面/剧照：
   - HTTP 与 HTTPS 的 `cover/0?thumbnail=true` 均为 200、`image/jpeg`、43,205 字节；
   - `fanart/0` 均为 200、`image/jpeg`、156,794 字节；
   - Playwright 中所有可见 `img[data-artwork]` 解码成功；无页面错误、无请求失败、无混合内容错误。
   - 登录前有一次 `/api/auth/me` 401，属于未登录探测，不影响登录后资源。
5. 截图（桌面 1440×900、窄屏 390×844）：
   - `docs/previews/next-library-fnos-link/desktop-fnos-playback-http.png`
   - `docs/previews/next-library-fnos-link/desktop-fnos-playback-https.png`
   - `docs/previews/next-library-fnos-link/mobile-fnos-playback-http.png`
   - `docs/previews/next-library-fnos-link/mobile-fnos-playback-https.png`

## 代码改动

1. `javsp_web/fnos_bridge/playback.py`：查询播放入口前先判断数据库文件是否存在，缺失时返回
   包含实际路径和挂载恢复提示的 404，而不是笼统的「无法读取数据库」。
2. `javsp_web/fnos_bridge/trimdb.py`：全库同步的 `FileNotFoundError` 增加
   `/usr/local/apps/@appdata/trim.media/database -> /trim/db` 恢复提示。
3. `frontend/src/pages/Film.tsx` + `frontend/src/style.css`：播放入口按钮的条目名改为单行省略，
   避免长标题把按钮内容挤出卡片（桌面和窄屏截图已复测）。完整文字保留在 `title`。
4. 测试：新增 `indexed-` 媒体库详情播放入口、数据库缺失提示、全库同步缺失提示三个用例。

## 生产恢复路径（由整合人执行；本 lane 未改生产）

给现有 `docker run` / compose 增加：

```text
-v /usr/local/apps/@appdata/trim.media/database:/trim/db \
-v /vol2/trim.media/img:/trim/img \
```

然后重建容器。`docker-compose.fnos.yml` 已包含这两项；手工 `docker run` 部署需要补上。
重建后只读核对：

```bash
docker inspect -f '{{range .Mounts}}{{.Source}} -> {{.Destination}} ({{.Mode}}){{"\n"}}{{end}}' javsp-web-fnos
docker exec javsp-web-fnos test -f /trim/db/trimmedia.db && echo trim-db-ok
```

再到「飞牛同步」确认预检显示数据库和图片目录「已找到」，先试运行，再执行全库同步。
影片库详情应直接出现飞牛播放入口；ATID-710 为对照。

## 验证结果

- `python -m unittest tests.test_task_store tests.test_fnos_bridge tests.test_fnos_path_map tests.test_media tests.test_fnos_database tests.test_fnos_bridge_api`：99 tests OK。
- `npm --prefix frontend run typecheck`：通过。
- `npm --prefix frontend test`：16 pass。
- `npm --prefix frontend run build`：通过。
- `node tests/next_preview_browser.cjs`：桌面/窄屏全流程通过，包括详情封面和自动播放入口。
- 隔离 HTTP/HTTPS Playwright：4 组（桌面/窄屏 × HTTP/HTTPS）通过，截图见上。
- 全量 Python：713 tests，2 failures + 2 errors + 1 skipped。4 个失败均在未改动区域，单独运行同样失败：
  `test_organization_log` 的 `cover_status` KeyError、`test_scrape_logging` 的 vendor FC2 mock 状态码、
  `test_flaresolverr_api` 的两个 404。与本次播放/同步改动无关，未修改。

## 未验证 / 风险

- 本机没有 Docker，未在本地构建同 SHA 镜像；隔离验证使用生产同镜像 `sha-2ad9c02` 的新容器，
  代码改动本身由单元测试、typecheck、前端测试和本地双端口 Playwright 覆盖。
- 未改生产容器、未写生产数据库、未触发生产全库同步；生产补挂载和重建需整合人执行并复测。
- 生产 `data/fnos_bridge.json` 的 `trim_db` 指向默认 `/trim/db/trimmedia.db`，与恢复挂载一致；
  若改为其他路径，必须同步修改挂载目标。
