# 191·P4a Go NFO 生成 parity 交付报告

- 基线：`origin/go-full@c15637b1`
- 分支：`cruz0407/191-p4a`
- 范围：仅新增 `go/internal/nfo/`（实现 + 测试 + `testdata/` + 本报告）；**未改** wire / Python 业务 / 其他 Go 包。Python 路径保持默认不变，开关留待后续 P4-wire。
- 对应依据：`191-full-go-plan.md` §P4；`191-study-providers.md` R1 §4.11（先做 Go vs Python 字节 diff parity 工具与 golden，再决定切换）。

## 1. 交付内容

| 文件 | 内容 |
|---|---|
| `nfo.go` | `Info`（对齐 `MovieInfo.get_info_dic`/`write_nfo` 所需字段，`Title *string` 保留 Python `None` 与 `""` 差异；`genre` 兼容 vendor 空串夹具）；`Options`/`DefaultOptions()`（内置 `vendor/JavSP/config.yml` 的 summarizer 默认值）；`InfoDict`、`Generate`、`Write`；lxml 兼容序列化（声明、2 空格 pretty-print、字段顺序、空叶元素 `></tag>`、文本/属性转义、XML 1.0 字符校验）；自定义 genre/tag 模板格式化（`{{`/`}}` 转义、`{field}`、`!s/!r/!a`、对齐/宽度/精度子集） |
| `atomic.go` / `atomic_unix.go` / `atomic_windows.go` | `AtomicText` 对齐 `organization.py::atomic_text`：`MkdirAll(parent, 0777&umask)` → 同目录 `CreateTemp(".javsp-write-*")`（0600）→ 写 UTF-8（不转换换行）→ `Sync` → `Close` → `Rename` → 非 Windows `fsync` 父目录；失败删除临时文件且旧目标不变 |
| `nfo_test.go` | 字段顺序/嵌套、lxml 字节期望、转义/CDATA 不产生、非法 XML 字符、`Title` nil/empty 语义、模板去重/格式化/缺失键、`InfoDict` 默认值与 censor、JSON 形状容错 |
| `atomic_test.go` | 父目录创建、逐字节写入（含 `\r\n`）、覆盖写 + 父目录 fsync 调用、rename 失败保留旧目录且无残留、Generate 失败不触碰旧文件、端到端 `Write` |
| `parity_test.go` | 读取 `testdata/golden_manifest.json`，逐用例对比 Go 输出与 Python golden 字节；允许且仅允许连续 `<genre>`/`<tag>` 块内部排序差异（canonicalize 后必须逐字节相等）；错误用例核对 Python 异常类别；支持 `-parity-out` 导出 Go 输出供工具复核 |
| `testdata/record_golden.py` | parity 工具：以 `PYTHONHASHSEED=0` 重录 Python `write_nfo` golden（`golden/*.nfo` + `golden_manifest.json`）；`--compare <go-dir>` 输出 parity 表并分类 `exact`/`genre_tag_order`/`error`/`diff`，非归因差异退出码 1 |
| `testdata/synthetic_cases.json` | 32 个合成构造用例（最小、全字段、空串/零值、转义、换行、属性特殊字符、Unicode、模板/缺失键、非法控制字符/非字符、`title=None` 等） |
| `testdata/golden_manifest.json` + `testdata/golden/*.nfo` | 115 个用例 golden：32 合成 + 2 真实 MovieInfo 构造（翻译 `ori_plot`、手工 `nfo_title`）+ 81 个 `vendor/JavSP/unittest/data/*.json` 真实夹具；golden 以原字节 `.nfo` 保存（`.gitattributes` 对 `go/**/testdata/** -text`），manifest 记录输入快照、sha256、字节数、错误类别 |

## 2. 对齐规则明细（lxml / nfo.py）

1. **声明与编码**：固定 `<?xml version="1.0" encoding="UTF-8" standalone="yes" ?>` + `\n`；输出 UTF-8 无 BOM，LF 换行；与 Python `tostring(..., encoding='unicode', pretty_print=True, doctype=...)` 一致。
2. **缩进/空元素**：根 `<movie>` 内每层 2 空格；有子节点元素换行缩进闭合；叶子元素（含空文本如 `<thumb></thumb>`、`<genre></genre>`）不自闭合，与 lxml `pretty_print=True` 一致（根始终有 title/mpaa/country，不会出现空根）。
3. **字段顺序/条件**（逐条对齐 `nfo.py`）：`title`（优先 `nfo_title`，否则 `title`；`title=None` 且无 `nfo_title` → TypeError）→ `originaltitle` → `rating`（truthy 字符串，`"0"` 写入）→ `plot` → `originalplot`(`ori_plot`) → `runtime` → `mpaa=NC-17` → `uniqueid type=num default=true`(dvdid) → `uniqueid type=cid`(cid) → genres（`genre_norm` 优先，否则 `genre`，追加 `custom_genres_fields` 格式化结果）→ tags（仅 `custom_tags_fields`）→ `country=日本` → `set/name`(serial) → `director` → `premiered`(publish_date) → `studio`(producer) → `trailer`(preview_video) → `actor`(每个 actress：`name`，若 `actress_pics` 非空且含该键则加 `thumb`，空 URL 也保留空 `<thumb></thumb>`)。`publisher`/`cover` 等不入 NFO，与 Python 一致。
4. **转义/CDATA**：文本转义 `& < >`，`\r` → `&#13;`，`\n`/`\t` 字面保留，`"`/`'` 不转义；属性转义 `& < > "`，`\n`/`\t`/`\r` → `&#10;`/`&#9;`/`&#13;`；不产生 CDATA（`<![CDATA[` 在文本中被 `&lt;` 转义），已由 `escape_text`/`escape_newlines`/`attr_specials` 等用例验证。
5. **XML 合法字符**：与 libxml2/lxml 相同范围：允许 `#x9 #xA #xD #x20-#xD7FF #xE000-#xFFFD #x10000-#x10FFFF`；拒绝 NUL/控制字符 `#x0-#x8 #xB #xC #xE-#x1F`、`#xFFFE/#xFFFF`、非法 UTF-8；错误文本带 `ValueError:`，`title=None` 带 `TypeError:`，模板缺键带 `KeyError:`（对齐 Python 异常类别，供调用方/parity 工具分类）。
6. **模板字典**：`InfoDict` 逐字段对齐 `datatype.py::get_info_dic`（`num/title/rawtitle/actress/score/censor/serial/director/producer/publisher/date/year/label/genre`，含 `or` 默认值、`censor_options_representation[1 if uncensored else 0]`、`year=date.split('-')[0]`、`label=num.split('-')[0] if len>1 else '---'`）。
7. **原子写**：同目录临时文件前缀 `.javsp-write-`、写后 `fsync`、重命名替换、非 Windows 父目录 `fsync`、异常清理临时文件；Python 仍走 `write_nfo`，本包默认未接线。

## 3. Parity 工具用法与结果

```sh
# 重录 golden（脚本自动 re-exec 到 PYTHONHASHSEED=0；需要 vendor 的 Python 依赖 lxml/confz/yaml）
python go/internal/nfo/testdata/record_golden.py
# 导出 Go 输出并逐字节对比（CI 只需跑第一条 Go 测试，不依赖 Python）
cd go && go test ./internal/nfo -run TestParityAgainstPythonGolden -args -parity-out /tmp/nfo-go-out
python internal/nfo/testdata/record_golden.py --compare /tmp/nfo-go-out
```

本次结果（Python 3.12.10 / lxml 6.2.0.0，`PYTHONHASHSEED=0`）：

- 用例总数 **115**：合成 32 + 构造 2 + vendor unittest 81。
- 逐字节相同 `exact`：**55**；仅 `<genre>`/`<tag>` 块顺序差异 `genre_tag_order`：**55**；按预期报错 `error`：**5**；无法归因差异 `diff`：**0**。
- 按来源：synthetic 17 exact / 10 order-only / 5 error；constructed 0 exact / 2 order-only；vendor 38 exact / 43 order-only。
- canonicalize（仅在连续同标签块内排序）后 **115/115 全部逐字节相同**；唯一差异全部归因于 Python `list(set(genre/tags))` 的字符串哈希随机化顺序，而非序列化/字段顺序/转义/声明差异。

### 3.1 差异归因（唯一差异类型）

- `nfo.py` 对 genre 和 tag 都执行 `list(set(list))`；CPython 字符串 `hash` 默认随机化，同一输入在不同进程/不同 `PYTHONHASHSEED` 下生成顺序不同（golden 固定 seed=0 以可复现）。Go 实现采用**首次出现顺序去重**（稳定、跨进程确定），因此在有重复/多个自定义 genre/tag 的用例上只改变这些 `<genre>`/`<tag>` 行的排列。
- 证据：所有 55 个 `genre_tag_order` 用例经连续块内 canonical sort 后与 Python 输出逐字节相等；其余 60 个成功/报错用例 output/异常类别完全一致；`diff=0`。该差异不是空白、缩进、声明、编码、转义或字段顺序差异。
- 若后续 P4-wire 要求与某一固定 Python 进程输出完全逐字节（含 genre/tag 顺序），需在切换前决定统一排序策略；当前建议保留 Go 首现顺序（确定性优于 Python set 随机性），并在 shadow 对照中按集合语义比较 `<genre>`/`<tag>` 多行。

### 3.2 验证记录

- `cd go && go test -count=1 ./...`：全绿（`internal/nfo` 含 115 用例 parity）。
- `cd go && go vet ./...`：无输出。
- `cd go && GOOS=linux CGO_ENABLED=0 go build ./...`：通过。
- `cd go && gofmt -l internal/nfo`：无输出。
- parity 工具 `--compare` 摘要：`exact=55, genre_tag_order=55, error=5, diff=0`（退出码 0）。

## 4. 后续（不属于本批）

- P4-wire 开关：由 wire/config 读取 `summarizer.nfo` 与 `summarizer.censor_options_representation` 映射到 `Options`，在 shadow/灰度后再决定切换 Python 默认路径。
- 组织事务 `atomic_text` 之外的文件组织/事务恢复仍按 R1 §4.11 独立立项；本批未触碰 `organization.py` 及其他 Python 业务。

## 5. Parity 表（全量 115 用例）

| case | parity | detail |
|---|---|---|
| `minimal_dvdid` | exact | 295B |
| `minimal_cid` | exact | 282B |
| `full_fields` | genre_tag_order | only <genre>/<tag> block order |
| `genre_fallback` | genre_tag_order | only <genre>/<tag> block order |
| `genre_norm_empty_list` | genre_tag_order | only <genre>/<tag> block order |
| `genre_both_empty` | exact | 284B |
| `genre_dedup` | genre_tag_order | only <genre>/<tag> block order |
| `genre_norm_empty_item` | genre_tag_order | only <genre>/<tag> block order |
| `uncensored_true` | exact | 279B |
| `uncensored_false` | exact | 280B |
| `uncensored_null` | exact | 279B |
| `score_zero_duration_zero` | exact | 329B |
| `empty_strings` | exact | 288B |
| `escape_text` | genre_tag_order | only <genre>/<tag> block order |
| `escape_newlines` | exact | 379B |
| `attr_specials` | exact | 521B |
| `unicode_fields` | genre_tag_order | only <genre>/<tag> block order |
| `custom_fields_empty` | exact | 233B |
| `custom_fields_templates` | genre_tag_order | only <genre>/<tag> block order |
| `custom_field_missing_key` | error | KeyError |
| `invalid_control_nul` | error | ValueError |
| `invalid_control_vt` | error | ValueError |
| `title_none_no_nfo_title` | error | TypeError |
| `actress_pics_partial_empty_url` | exact | 437B |
| `actress_empty_list` | exact | 283B |
| `ori_plot_only` | exact | 337B |
| `whitespace_title` | exact | 275B |
| `long_multiline_plot` | exact | 322B |
| `title_pattern_custom` | exact | 314B |
| `custom_genre_join_dedup` | genre_tag_order | only <genre>/<tag> block order |
| `invalid_noncharacter` | error | ValueError |
| `genre_with_newline` | genre_tag_order | only <genre>/<tag> block order |
| `constructed/translated_plot` | genre_tag_order | only <genre>/<tag> block order |
| `constructed/manual_nfo_title` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/012717_472 (airav)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/080719-976 (airav)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/082713-417 (airav)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/082713-417 (avsox)` | exact | 301B |
| `vendor/082713-417 (javbus)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/082713-417 (javdb)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/130614-KEIKO (avsox)` | exact | 305B |
| `vendor/130614-KEIKO (javbus)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/130614-KEIKO (javdb)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/145dmn000007 (fanza)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/145tb017 (fanza)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/1stars931r (fanza)` | exact | 286B |
| `vendor/259LUXU-593 (avwiki)` | exact | 303B |
| `vendor/300MIUM-1001 (avwiki)` | exact | 868B |
| `vendor/62knbm009 (fanza)` | exact | 284B |
| `vendor/ABC-000 (prestige)` | exact | 295B |
| `vendor/ABP-647 (airav)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/ABP-647 (mgstage)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/ABP-647 (prestige)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/AbW-001 (javlib)` | exact | 295B |
| `vendor/AGEMIX-175 (javbus)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/AGEMIX-175 (javdb)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/AGEMIX-175 (javlib)` | exact | 301B |
| `vendor/CND-037 (airav)` | exact | 382B |
| `vendor/CSCT-011 (arzon)` | exact | 297B |
| `vendor/d_aisoft3356 (fanza)` | exact | 290B |
| `vendor/DCV-137 (jav321)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/FC2-10000 (fc2)` | exact | 299B |
| `vendor/FC2-10000 (javdb)` | exact | 299B |
| `vendor/FC2-10000 (javmenu)` | exact | 299B |
| `vendor/FC2-1899973 (javmenu)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/FC2-238629 (avsox)` | exact | 301B |
| `vendor/FC2-2735981 (javdb)` | exact | 371B |
| `vendor/FC2-2764073 (javmenu)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/FC2-3189680 (javdb)` | exact | 303B |
| `vendor/FC2-718323 (avsox)` | exact | 301B |
| `vendor/FC2-718323 (fc2)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/FC2-718323 (javmenu)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/FC2-985469 (avsox)` | exact | 301B |
| `vendor/FC2-985469 (javdb)` | exact | 301B |
| `vendor/GANA-2156 (javbus)` | exact | 299B |
| `vendor/GETCHU-4016932 (dl_getchu)` | exact | 309B |
| `vendor/GETCHU-4041026 (dl_getchu)` | exact | 309B |
| `vendor/GETCHU-4049233 (dl_getchu)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/GETCHU-4052694 (dl_getchu)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/GYUTTO-242158  (gyutto)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/GYUTTO-266923 (gyutto)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/hjmo00214 (fanza)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/ION-020 (javdb)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/ipx-001 (javlib)` | exact | 295B |
| `vendor/IPX-177 (airav)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/IPX-177 (jav321)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/IPX-177 (javbus)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/IPX-177 (javdb)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/IPX-177 (javlib)` | exact | 295B |
| `vendor/IPX-177 (javmenu)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/IPZ-037 (javbus)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/KIDM-1137B (arzon_iv)` | exact | 301B |
| `vendor/KING-048 (javbus)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/midv-001 (javdb)` | exact | 297B |
| `vendor/midv-001 (javlib)` | exact | 297B |
| `vendor/MTF-020 (javbus)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/NANP-030 (javbus)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/OPCYN-174 (jav321)` | exact | 847B |
| `vendor/parathd03639 (fanza)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/RED-096 (airav)` | exact | 295B |
| `vendor/SCUTE-1177 (jav321)` | exact | 402B |
| `vendor/SHMO-031  (arzon_iv)` | exact | 1137B |
| `vendor/SIRO-4718 (mgstage)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/SKY-247 (jav321)` | exact | 644B |
| `vendor/SKYHD-012 (airav)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/SONE-273  (arzon)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/SQTE-148 (airav)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/SQTE-148 (javbus)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/sqte00300 (fanza)` | exact | 284B |
| `vendor/SSIS-698 (avwiki)` | exact | 584B |
| `vendor/SSNI-589 (javlib)` | exact | 297B |
| `vendor/STAR-299 (airav)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/STAR-676 (javbus)` | genre_tag_order | only <genre>/<tag> block order |
| `vendor/STARS-213 (javlib)` | exact | 299B |
| `vendor/STARS-256 (javdb)` | genre_tag_order | only <genre>/<tag> block order |
