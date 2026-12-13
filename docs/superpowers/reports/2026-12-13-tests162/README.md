# #162 统一整合：39 项逐例收口

- 仓库：`cruz0407/javsp-web-fnos`
- 基线：`f3bc5c32928b65703bc36ac24060bb6ab5a98e67`（交叉候选）
- 分支：`fix/tests162-integration`
- 候选代码 SHA：`1af4a3c20def6bbcca2a13f79b4628a14fa1ba11`
- 合并顺序：A → B → C → D
- 未推 `main`、未更新 `latest`、未部署。

## 1. 输入与祖先核对

| 输入 | 任务书 tip | 实际 tip | `merge-base --is-ancestor` |
| --- | --- | --- | --- |
| A `fix/tests162-A-numbering` | `980c536df41714ff8b8a8295ec338459e8df8f35` | 同左 | 通过 |
| B `fix/tests162-B-exe-proxy` | `d16ccdc744b65331ba77738ab83af569b0e6a2fd` | 同左 | 通过 |
| C `fix/tests162-C-javbus-airav` | `eca72d99c12925899ed22a78c1f8c40859545b24` | 同左 | 通过 |
| D `fix/tests162-D-other-sites` | `e7be7cec91ae07fa51f13c358540a5af0de3750b` | 同左 | 通过 |

四条 tip 均以基线 `f3bc5c32` 为祖先，无换用旧 tip。

## 2. 合并提交

四个合并均为 `--no-ff`，无冲突：

```
b57bf766 merge(tests162): A fix/tests162-A-numbering
89e43e4b merge(tests162): B fix/tests162-B-exe-proxy
99a8a57b merge(tests162): C fix/tests162-C-javbus-airav
94667ddf merge(tests162): D fix/tests162-D-other-sites
```

后续自动提交：

```
33c29df3 test(crawlers): guard fixture writes and route retired entries
1af4a3c2 test(crawlers): restore shared fixtures and refresh live expectations
```

A 的番号/分集语义、B 的 exe 构建与 proxyfree、C 的 javbus/airav 转发与别名、
D 的 avwiki/javdb 可选字段均按原分支保留，未改写实现。

## 3. 共享测试与夹具

### 3.1 禁止失败回写

`vendor/JavSP/unittest/test_crawlers.py` 原来在断言失败时，只要不在 GitHub
Actions 就调用 `online.dump(file)`。现改为只有显式
`JAVSP_WRITE_CRAWLER_FIXTURES=1` 才回写；默认只比较。本次更新夹具时显式设置该变量，
其余运行均未写回。

### 3.2 旧入口映射

按 C 报告，`test_crawlers.py` 的 `scraper_mod` 映射：

```python
{'javbus': 'jabusfix', 'airav': 'airavfix'}.get(scraper, scraper)
```

`javdb` 测试仍走 `javsp.web.javdb`，与 D 的离线契约（同时覆盖 `javdb` 与
`javdbfix`）一致；生产选择器对 `javdb` 的退役映射未在本测试中改变。

### 3.3 夹具恢复范围

`11d0a3ec` 实际清空了 13 个 javdb/javmenu 数据夹具。按 D 报告与 33 项范围，
本次恢复其中 8 个（4 javdb + 4 javmenu）：

```
082713-417 (javdb)       130614-KEIKO (javdb)
AGEMIX-175 (javdb)       FC2-2735981 (javdb)
FC2-1899973 (javmenu)    FC2-2764073 (javmenu)
FC2-718323 (javmenu)     IPX-177 (javmenu)
```

其余 5 个（`FC2-3189680`、`FC2-985469`、`ION-020`、`IPX-177`、`STARS-256`，
均 javdb）未恢复，仍是历史空夹具；本次全量运行中 `ION-020`、`IPX-177`、
`STARS-256` 因 javdb 登录页被部分解析而新增失败，见第 6 节。各路线证据
（`tests/fixtures/site-adapt/*`、`test_offline_contract.py`、
`test_other_site_crawlers.py`）未改动。

### 3.4 按真实响应更新的夹具

显式 `JAVSP_WRITE_CRAWLER_FIXTURES=1` 更新 14 个：

```
012717_472 (airav)   080719-976 (airav)   082713-417 (airav)
ABP-647 (airav)      CND-037 (airav)      IPX-177 (airav)
SQTE-148 (airav)     STAR-299 (airav)
FC2-1899973 (javmenu) FC2-2764073 (javmenu)
FC2-718323 (javmenu)  IPX-177 (javmenu)
SSIS-698 (avwiki)     GYUTTO-266923 (gyutto)
```

更新内容全部来自当前在线响应：airav 域名/`hid` URL、封面、剧照、标题；
javmenu 封面与 genre_id；avwiki 封面 CDN；gyutto 标题去掉尾随 NBSP。
没有删除跳转、没有放宽断言、没有伪造字段。

## 4. 33 条实时外站逐例

“前”取交叉树 `afb5ae2` 的 33 条失败集；“后”为本候选 2026-12-13 实跑。
HTTP 证据格式为 `状态/字节/SHA256 前 12 位`，多条响应按请求顺序列出。
`GANA-2156` 与 `ABC-000` 的夹具注释明确为“测试找不到番号”，因此解析失败时
测试按空夹具语义通过；它们仍是无数据的外站阻塞，不计入收口。

| # | 用例 | 前 | 后 | 解析 | 真实响应（状态/长度/SHA12） | 更新夹具 | 外站阻塞 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | 012717_472: airav | fail | **pass** | 成功 | 200/49079/62557fe4db3f<br>200/77612/075f00270c48 | 是 | — |
| 2 | 080719-976: airav | fail | **pass** | 成功 | 200/47982/699c41666af4<br>200/77881/5e320cdd74d1 | 是 | — |
| 3 | 082713-417: airav | fail | **pass** | 成功 | 200/47989/3b51647d6c4c<br>200/78813/2c0fbbafe456 | 是 | — |
| 4 | 082713-417: javbus | fail | **pass** | 成功 | 200/36645/12fac420044c | 否 | — |
| 5 | 082713-417: javdb | fail | fail | 失败 | 302/0/e3b0c44298fc<br>200/36561/1be988719e37 | 否 | 302 → `/login` |
| 6 | 130614-KEIKO: javbus | fail | **pass** | 成功 | 200/35626/9c2e2d1542c4 | 否 | — |
| 7 | 130614-KEIKO: javdb | fail | fail | 失败 | 302/0/e3b0c44298fc<br>200/36561/6811cfe52d77 | 否 | 302 → `/login` |
| 8 | 300MIUM-1001: avwiki | fail | **pass** | 成功 | 301/0/e3b0c44298fc<br>200/106457/11a7d0422dc3 | 否 | — |
| 9 | ABC-000: prestige | fail | pass（空夹具） | 失败 | 403/3440/66dcf83efc31 | 否 | 403，无数据 |
| 10 | ABP-647: airav | fail | **pass** | 成功 | 200/47933/2217ab17b0c5<br>200/80777/1a69a43a2a6f | 是 | — |
| 11 | AGEMIX-175: javbus | fail | **pass** | 成功 | 200/42541/9326bcc309f5 | 否 | — |
| 12 | AGEMIX-175: javdb | fail | fail | 失败 | 302/0/e3b0c44298fc<br>200/36561/aadf0cda3fbc | 否 | 302 → `/login` |
| 13 | CND-037: airav | fail | **pass** | 成功 | 200/48025/5267c69c9bb6<br>200/74608/4b06fc5d4a63 | 是 | — |
| 14 | FC2-1899973: javmenu | fail | **pass** | 成功 | 200/105822/afbafa29ac62 | 是 | — |
| 15 | FC2-2735981: javdb | fail | fail | 失败 | 302/0/e3b0c44298fc<br>200/36561/d4efe540d698 | 否 | 302 → `/login` |
| 16 | FC2-2764073: javmenu | fail | **pass** | 成功 | 200/120041/4043b8f70ab7 | 是 | — |
| 17 | FC2-718323: javmenu | fail | **pass** | 成功 | 200/105017/350aa4525d2b | 是 | — |
| 18 | GANA-2156: javbus | fail | pass（空夹具） | 失败 | 404/20445/7949b2c960b2<br>404/23168/ff6a6fb1fdfc | 否 | 404 |
| 19 | GYUTTO-266923: gyutto | fail | **pass** | 成功 | 200/100859/f9b956c40fb5 | 是 | — |
| 20 | IPX-177: airav | fail | **pass** | 成功 | 200/49876/c82ddb4215f7<br>200/77156/9f24abce414e | 是 | — |
| 21 | IPX-177: javbus | fail | **pass** | 成功 | 200/40584/c5d83d1b0ac9 | 否 | — |
| 22 | IPX-177: javmenu | fail | **pass** | 成功 | 200/168164/c38f0197a4e5 | 是 | — |
| 23 | IPZ-037: javbus | fail | **pass** | 成功 | 200/40038/4c16858c9801 | 否 | — |
| 24 | KING-048: javbus | fail | **pass** | 成功 | 200/34780/b5f5527c07e6 | 否 | — |
| 25 | MTF-020: javbus | fail | **pass** | 成功 | 200/40396/f78a8d3dda55 | 否 | — |
| 26 | NANP-030: javbus | fail | **pass** | 成功 | 200/42269/a095a2138393 | 否 | — |
| 27 | RED-096: airav | fail | **pass** | 成功 | 200/49019/a95a73633611<br>200/76747/c2af8712c553<br>200/77265/a8c25439076f | 否 | — |
| 28 | SKYHD-012: airav | fail | fail | 无结果 | 200/46873/fd0e82add816 | 否 | 搜索无结果 |
| 29 | SQTE-148: airav | fail | **pass** | 成功 | 200/49907/1596fb1db474<br>200/78786/139124f0cb17 | 是 | — |
| 30 | SQTE-148: javbus | fail | **pass** | 成功 | 200/62743/05db1277a058 | 否 | — |
| 31 | SSIS-698: avwiki | fail | **pass** | 成功 | 301/0/e3b0c44298fc<br>200/102763/731747df68b3 | 是 | — |
| 32 | STAR-299: airav | fail | **pass** | 成功 | 200/48883/8668d1fb7dfe<br>200/76439/3c6ca01a2e2c | 是 | — |
| 33 | STAR-676: javbus | fail | **pass** | 成功 | 200/42181/ecd55ba238e0 | 否 | — |

### 4.1 33 条最终分布

| 站点 | 可收口 | 外站阻塞 | 说明 |
| --- | --- | --- | --- |
| javbus | 10/11 | 1 | `GANA-2156` 404，空夹具按“找不到番号”通过但无数据 |
| airav | 9/10 | 1 | `SKYHD-012` 搜索 200 但无结果 |
| javmenu | 4/4 | 0 | 4 条按当前封面/分类更新 |
| avwiki | 2/2 | 0 | `SSIS-698` 封面 CDN 更新 |
| gyutto | 1/1 | 0 | 标题尾随 NBSP 更新 |
| javdb | 0/4 | 4 | 搜索 302 到 `/login`，无法解析 |
| prestige | 0/1 | 1 | `ABC-000` 403，空夹具按“找不到番号”通过但无数据 |
| **合计** | **26** | **7** | 实时测试显示 28 pass / 5 fail；差额正是 2 条空夹具无数据用例 |

## 5. 6 条 vendor 确定性

| 用例 | 结果 | 证据 |
| --- | --- | --- |
| `test_avid.py::test_cid_valid` | pass | 数字下划线 CID 不再被当作分片后缀 |
| `test_avid.py::test_from_file` | pass | 只剥离有证据的站点数字前缀 |
| `test_file.py::test_scan_movies__explicit_numeric_start` | pass | 显式数字后缀允许 CD2 起始 |
| `test_file.py::test_scan_movies__explicit_numeric_gap` | pass | 显式数字后缀允许缺号 |
| `test_proxyfree.py::test_get_url` | pass | 空列表语义 + javdb 官方页脚入口 |
| `test_exe.py`（3 条） | pass | 真实构建 `dist/JavSP-Web.exe`，95,285,695 字节，CArchive 与 `--help`/版本通过 |

A 额外加的两条旧式分片拒绝用例（`legacy_start_invalid`、`legacy_gap_invalid`）
也通过。执行：

```
python -m pytest -q vendor/JavSP/unittest/test_avid.py::test_cid_valid \
  vendor/JavSP/unittest/test_avid.py::test_from_file \
  vendor/JavSP/unittest/test_file.py::test_scan_movies__explicit_numeric_start \
  vendor/JavSP/unittest/test_file.py::test_scan_movies__explicit_numeric_gap \
  vendor/JavSP/unittest/test_file.py::test_scan_movies__legacy_start_invalid \
  vendor/JavSP/unittest/test_file.py::test_scan_movies__legacy_gap_invalid \
  vendor/JavSP/unittest/test_proxyfree.py
16 passed
```

`test_exe.py` 单独运行：`built JavSP-Web.exe in 74s (95285695 bytes)`，
`3 passed in 91.37s`。

## 6. 33 条之外的当前外站失败

全量运行比 33 名单多 3 条 javdb 失败，均由登录页/部分解析引起，不属于本次
收口范围，但必须记录：

| 用例 | 现象 | 真实响应 |
| --- | --- | --- |
| `ION-020: javdb` | 解析出畸形 URL `https://javdb.comv/9qvxw` | 302 → `/login` |
| `IPX-177: javdb` | 解析出畸形 URL `https://javdb.comv/0ez7k` | 302 → `/login` |
| `STARS-256: javdb` | 解析出畸形 URL `https://javdb.comv/eDZBr` | 302 → `/login` |

`FC2-3189680`、`FC2-985469` 本次未出现部分解析，仍按空夹具通过；它们与上表
三例都属于第 3.3 节未恢复的 5 个历史空夹具。畸形 URL 的根因在
`javdb.py` 的 `base_url + url` 拼接（缺少 `/`），需要单独立项，本次未改实现。

## 7. 验证汇总

```
python -m pytest -q vendor/JavSP/unittest/test_crawlers.py
6 failed, 72 passed in 110.59s

python -m pytest -q vendor/JavSP/unittest/test_avid.py \
  vendor/JavSP/unittest/test_file.py tests/test_multipart.py \
  tests/test_other_site_crawlers.py \
  vendor/JavSP/unittest/test_crawler_legacy_entry.py \
  vendor/JavSP/unittest/test_offline_contract.py
64 passed, 28 subtests passed in 6.49s

PYTHONPATH=".;vendor/JavSP" python -m pytest -q --tb=no
8 failed, 1677 passed, 10 skipped, 1 warning, 429 subtests passed in 503.23s
```

全量 8 条失败全部在 `vendor/JavSP/unittest/test_crawlers.py` 的实时外站
参数化：4 条名单内 javdb、`SKYHD-012: airav`、以及第 6 节的 3 条 javdb。
`tests/` 为 0 失败，6 条确定性 vendor 全部转绿。

前端无源码改动，未重新构建；B 的构建产物仅用于跑 `test_exe`，未提交。

## 8. 候选 CI

- 候选代码 SHA：`1af4a3c20def6bbcca2a13f79b4628a14fa1ba11`
- 分支：`fix/tests162-integration`
- workflow run：`49107428296`（`https://github.com/cruz0407/javsp-web-fnos/actions/runs/49107428296`）
- 状态：**success**，`build` job 成功；构建、容器 smoke、Sakura Host API、
  升级/回滚、兼容 API、源健康/爬虫版本/复制/封面检查全部通过。
- 未推 `main`/`latest`，未部署。

## 9. 未验证 / 限制

- javdb 的挑战/登录重定向需要人工浏览器，自动测试只能记录 302/403，不能收口。
- 实时外站集合每次运行会变化；第 6 节的 3 条是本次运行新增，下一次可能不同。
- 5 个历史空夹具未在本次恢复；其中 3 个已暴露为部分解析失败。
- 未在本机复跑 Docker/容器；CI 使用同 SHA 构建与验收。
- `GANA-2156`、`ABC-000` 的“pass”是空夹具的找不到番号语义，不是抓到数据。

## 10. 回退

- 整体回到基线：`git reset --hard f3bc5c32928b65703bc36ac24060bb6ab5a98e67`
- 只去掉夹具刷新：`git revert 1af4a3c20def6bbcca2a13f79b4628a14fa1ba11`
- 只去掉测试保护/映射：`git revert 33c29df37359c5ff0b7dcd63077c2a28204eefcc`
- 单个输入回退：revert 对应合并提交 `b57bf766`、`89e43e4b`、`99a8a57b`、`94667ddf`
- 无数据迁移、无配置变更；构建产物 `build/`、`dist/`、`frontend/node_modules`、
  `javsp_web/web/assets/next` 均被忽略，可删除重建。
