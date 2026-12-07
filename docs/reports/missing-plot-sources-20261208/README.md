# 四部影片缺失简介的来源核对与补抓（#118）

- 基线：`main` / `91c182a`
- 功能分支：`fix/missing-plot-sources`
- 核对日期：2026-12-08（只读外部请求；未部署生产）

## 结论

| 影片 | 规范化番号 | DMM/FANZA 结论 | 现有来源核对 | 处理 |
| --- | --- | --- | --- | --- |
| PPPD-451 | `PPPD-451` | 搜索/详情 HTTP 200，无匹配条目 | jav321 404；JavBus 有条目但无简介；OPPAI 官网 0 结果 | **无可用实时原文，不写入** |
| MIDE-307 | `MIDE-307` | 搜索只命中 `EWDX-307`（番号不符），详情 `mide00307` 为空 | jav321 条目存在且有日文简介；旧解析漏掉第二段简介 | **已修复解析并接入 fallback，补抓成功** |
| IPX-247 | `IPX-247` | 搜索/详情 HTTP 200，无匹配条目 | jav321 条目存在且有日文简介；旧解析漏掉第二段简介 | **已修复解析并接入 fallback，补抓成功** |
| MIUM-1457 | `MIUM-1457`（实际系列 `300MIUM-1457`） | 搜索/详情 HTTP 200，无匹配条目 | jav321 命中 `/video/300mium-1457`，但简介行为空；MGStage/Prestige 403 | **无可用原文，不写入** |

## 逐部证据

### PPPD-451

- DMM GraphQL：`POST https://api.video.dmm.co.jp/graphql`
  - 详情 `ppvContent(id:"pppd00451")` → HTTP 200，`data.ppvContent = null`
  - 搜索 `legacySearchPPV(queryWord:"PPPD 451")` → HTTP 200，`contents = []`（`PPPD-451`、`pppd451` 同样为空）
- jav321：`POST /search sn=PPPD-451` → HTTP 404，最终 `/video/pppd00451`，响应体为空。
- JavBus：`GET /PPPD-451` → HTTP 200（页面存在），仅有标题/标签，没有简介字段。
- OPPAI 官网：`/search/list?keyword=PPPD451` → HTTP 200，0 个作品；`/works/detail/PPPD451` → 404 页面。
- 历史证据：Wayback 的 DMM 详情页 `20201101062504` 快照 HTTP 200，含日文简介；属于归档，不作为实时补抓来源接入。

结论：当前可访问的实时来源都没有可验证的 `PPPD-451` 简介，按“不写空内容”处理。

### MIDE-307

- DMM：
  - 详情 `ppvContent(id:"mide00307")` → HTTP 200，`null`
  - 搜索 `legacySearchPPV(queryWord:"MIDE 307")` → HTTP 200，唯一命中 `ewdx307`，其 `makerContentId` 为 `EWDX-307`，与 `MIDE-307` 不同，按相同番号校验拒绝。
- jav321：`POST /search sn=MIDE-307` → HTTP 302/200 至 `/video/mide00307`；页面“品番”为 `MIDE-307`，简介位于视频播放器之后的第二个 `col-md-12` 行。
- 旧解析只取第一个 `col-md-12` 的直接文本（播放器，空），因此表现为“条目有 plot 但解析漏”。
- 历史证据：Wayback DMM 详情 `20181204231635` 快照的简介与 jav321 当前简介一致。
- 处理：修复 jav321 解析；DMM 无条目时回退 jav321，实测返回日文简介。

### IPX-247

- DMM：
  - 详情 `ppvContent(id:"ipx00247")` → HTTP 200，`null`
  - 搜索 `legacySearchPPV(queryWord:"IPX 247")` → HTTP 200，`contents = []`
- jav321：`POST /search sn=IPX-247` → `/video/ipx00247`，品番 `IPX-247`，简介同样位于播放器后的第二个 `col-md-12` 行。
- 历史证据：Wayback DMM 详情 `20201127114806` 快照含同一段日文简介。
- 处理：同 MIDE-307，修复解析并回退成功。

### MIUM-1457

- 实际番号确认：jav321 `POST /search sn=MIUM-1457` → `/video/300mium-1457`；页面“品番”为 `MIUM-1457`，制作商为 `PRESTIGE PREMIUM`，配信开始日 `2026-10-16`。不是文件名后缀拆分，也不是 `MIUM-145`/`MIUM-457`。
- DMM：
  - `ppvContent` 尝试 `mium01457`、`300mium01457` 等 → HTTP 200，均为 `null`
  - 搜索 `MIUM 1457`、`300MIUM 1457`、`MIUM1457` → HTTP 200，`contents = []`
- jav321：条目存在，但简介 `col-md-12` 为空，未返回原文。
- MGStage：`GET /product/product_detail/300MIUM-1457/` → HTTP 403（CloudFront “Request blocked”，当前出口地区受限）。
- Prestige 官网：`GET /goods/goods_detail.php?sku=300MIUM-1457` → HTTP 403。
- Wayback：没有 `300MIUM-1457` 的可用快照（CDX 为空）。
- 处理：没有可验证的实时原文，不写空内容；没有把 `MIUM-1457` 硬猜成其它番号。

## 接入方式

- `javsp_web/movie_copy.py`
  - DMM/FANZA 仍是主来源。
  - 仅在 DMM 返回“无匹配条目”或“条目缺少简介”时，按同一规范化番号查询 jav321。
  - jav321 必须满足“页面品番与请求番号一致”，才返回简介；只返回 `original.plot`，不返回标题。
  - DMM 的拒绝访问、超时、网络、解析错误不触发 fallback，保留原错误语义。
- `vendor/javsp/javsp/web/jav321fix.py`
  - 简介 XPath 改为取第一个 `panel-body` 内最后一个“直接文本非空”的 `col-md-12`，跳过播放器空行。
- `vendor/javsp/javsp/__main__.py`
  - 人工文案保护在任意成功补抓来源下都保留日文原文为 `originalplot`，不再只认 `source == dmm`。
- `javsp_web/tasks.py`
  - 补简介日志和智能扫描原因标注实际来源/fallback，不误写 DMM/FANZA。
  - 仍只写 `plot` / `originalplot`；人工简介保护、翻译梯队未改。
- 前端 `FilmCopy`
  - 预览来源按实际 `source` 显示：`DMM/FANZA` 或 `jav321 备用来源`。

## 验证

脱敏 fixture：

- `tests/fixtures/plot-fallback/jav321-MIDE-307.html`
- `tests/fixtures/plot-fallback/jav321-IPX-247.html`
- `tests/fixtures/plot-fallback/jav321-MIUM-1457.html`

离线测试：

```text
PYTHONPATH=. ; vendor/JavSP python -m pytest -q \
  tests/test_movie_copy.py tests/test_official_crawlers.py \
  tests/test_scrape_copy.py tests/test_smart_copy.py \
  tests/test_library_copy.py tests/test_fnos_incremental.py
# 93 passed
```

前端（2026-12-08）：`npm test` 73 passed；`npm run typecheck`；`npm run build` 通过。

```text
cd frontend
npm test
npm run typecheck
npm run build
```

实时只读复跑（2026-12-08）：

```text
PPPD-451   FAIL  DMM/FANZA 未找到这个番号
MIDE-307   OK    jav321  https://www.jav321.com/video/mide00307
IPX-247    OK    jav321  https://www.jav321.com/video/ipx00247
MIUM-1457  FAIL  DMM/FANZA 未找到这个番号
```

## 未验证 / 未接入

- Wayback 的 DMM 归档页只用于核对 `PPPD-451` 历史简介，没有接入为实时来源。
- MGStage/Prestige 当前出口 HTTP 403，未能在线验证 `300MIUM-1457` 的简介内容，因此未接入。
- JavDB 当前返回登录/Cloudflare 挑战，未作为本次来源。
- 生产环境未部署。
