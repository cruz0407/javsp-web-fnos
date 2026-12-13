# #162 A：番号与分集四项

- 基线：`f3bc5c32928b65703bc36ac24060bb6ab5a98e67`
- 分支：`fix/tests162-A-numbering`
- 实现提交：`b1d80a43`
- 范围：`vendor/JavSP/javsp/avid.py`、`vendor/JavSP/unittest/test_file.py`

## 逐项结果

| 用例 | 前 | 后 | 根因 |
|---|---|---|---|
| `test_cid_valid` | fail | pass | `CD_POSTFIX` 把 `123_0456` 的 `_0456` 当分片后缀剥掉；先识别 `^\d{3}_\d{4,5}$` 为合法 CID。 |
| `test_from_file` | fail | pass | 只剥离 testdata 有明确证据的站点前缀 `SCUTE/HMNF/ABP/XVSR/SYBI/STARS/MIFD/IPX/KAWD`；`200GANA`、`261ARA`、`300MIUM` 与未知数字前缀保持基线。 |
| `test_scan_movies__wrong_initial_id` | fail | pass | 旧测试仍期待“CD2 起始无效”；现实现明确保留显式数字后缀原分片号，改为断言 1 部、`[2,3,4]`。 |
| `test_scan_movies__not_consecutive` | fail | pass | 同上，显式数字后缀允许缺号；改为断言 1 部、`[1,3,4]`。 |

## 验证命令

```text
python -m pytest -q vendor/JavSP/unittest/test_avid.py vendor/JavSP/unittest/test_file.py --tb=line
52 passed, 28 subtests passed in 6.47s
```

基线四项复现命令与失败栈已核对；测试文件使用中性断言，不新增原始标题/HTML 夹具。

## 验收补充

- 追加 `test_numeric_prefix_series`：明确保留 `200GANA-123`、`261ARA-123`、`300MIUM-1436`，只剥离有证据的 9 个站点前缀；未知 `200XYZ-123` 保持基线。
- 追加 `test_scan_movies__legacy_start_invalid` / `legacy_gap_invalid`：非显式数字后缀的旧式分片仍拒绝 B 起始与缺号。
- 已跑 `test_avid.py + test_file.py + tests/test_multipart.py`，52 passed / 28 subtests。

## 说明与未验

- `CD2/CD3/CD4` 两项是**测试语义过期**，不是放松：实现注释与运行结果都明确“显式数字后缀保留原分片号，即使有缺号”。若产品要求相反语义，需单独决策后改实现。
- 未跑全量 pytest、未跑同 SHA 容器 CI；由 #162 统一整合执行。
- 未推 main、未更新 latest、未部署。