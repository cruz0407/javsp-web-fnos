# 路线 A：配置语义与预设 P0

- 基线：`8e8f31b3c7190a0b9b9fdeb6f41812ea8786b80b`（cruz0407/javsp-web-fnos main）
- 分支：`feat/integration-A-config`
- 提交：
  - `668dee9` test: 锁定配置递归合并的四处入口语义
  - `26d1d6d` refactor: 配置递归合并收敛为 merge_config
- 只改本路文件：`javsp_web/config_merge.py`（新增）、`javsp_web/config_validation.py`、`javsp_web/movie_copy.py`、`javsp_web/server.py`、`javsp_web/tasks.py`、`tests/test_config_merge.py`、本报告。

## 改动

`javsp_web/config_merge.py` 新增 `merge_config(base, override)`：仅当 `base[key]` 与 `override[key]` 同为 dict 时递归，其余值（显式 `false`、`0`、`None`、空列表、插件自定义字段）整体覆盖。语义与旧实现逐字一致：

- 结果顶层是新 dict，未改动的嵌套值仍与 `base` 共享引用（保留原有浅拷贝语义）；
- 不修改 `base` 与 `override`，覆盖值不做深拷贝；
- `override` 中显式的空 dict 与旧实现相同，不会清空 `base` 的同名子树。

替换的四处同构实现（每处都先由 AST/文本确认函数体相同）：

| 文件 | 原私有名 | 处理 |
|---|---|---|
| `javsp_web/config_validation.py:119` | `_merge` | 删除实现，`from .config_merge import merge_config as _merge` |
| `javsp_web/movie_copy.py:216` | `_merge` | 同上 |
| `javsp_web/server.py:883` | `_deep_merge` | 删除实现，别名导入；`javsp_web/ai_tools.py:132,197` 以 `server._deep_merge` 调用，别名即薄兼容层 |
| `javsp_web/tasks.py:1695` | `_deep_merge` | 删除实现，别名导入 |

其余引用仅是各文件内部调用点，无测试或脚本直接导入这些私有名。秘密字段掩码、空密码留存、权限判断仍在各自调用者中，本次未合并。

## 顺序验证

用临时数据目录（`storage` 路径全部 patch 到 tempdir）跑真实入口，四项断言通过（`order check ok`）：

1. 默认 → 用户：`vendor/JavSP/config.yml` 的 `network.retry=3` 被用户 `config.yml` 的 `11` 覆盖；未改动的 `scanner.skip_nfo_dir` 保持默认 `true`。
2. 用户 → 预设：表单预设 `network.retry=0` 覆盖用户的 `11`（显式 0 生效）；用户设置的 `crawler.hardworking=true` 在预设未提及处保留。
3. 预设 → 任务：`_build_task_config` 写出的 task YAML 中 `scanner.input_directory` / `input_files` / `manual=false` / `skip_nfo_dir=false` 按任务覆盖，非扫描字段沿用预设合并结果（`network.retry=0`）。
4. 补简介翻译引擎顺序：预设中用旧 `translator.engine` 写法时，`migrate_translation_engines` 先转成 `translation_engines: [{name: google}]`，再合并；列表整体覆盖不拼接，顺序保持。`tests/test_translation_engines.py` 10 passed / 3 subtests 通过。

四条链路的合并问题最终都落到同一个 `_merge`/`_deep_merge` 入口，旧实现的覆盖点（`server.py:847,872,1066,1594`、`tasks.py:247`、`movie_copy.py:246`、`config_validation.py:155`）逐一确认。

## 命令与结果

基线（提交 `668dee9` 之前、`config_merge.py` 尚未存在）：

```bash
python -m pytest -q tests/test_config_access.py tests/test_config_validation_messages.py tests/test_movie_copy.py tests/test_task_store.py
# 114 passed, 14 subtests passed in 26.91s
```

计划目标命令（基线时 `tests/test_config_merge.py` 不存在，故只跑了后四个文件）。

实现后（`26d1d6d`）：

```bash
python -m pytest -q tests/test_config_merge.py tests/test_config_access.py tests/test_config_validation_messages.py tests/test_movie_copy.py tests/test_task_store.py
# 118 passed, 94 subtests passed in 25.34s
```

差异：+4 个测试、+80 subtests，全部来自新增的 `tests/test_config_merge.py`；既有 114 个测试与 14 subtests 结果不变，无新增失败、无跳过变化。

单独复跑：

```bash
python -m pytest -q tests/test_config_merge.py            # 4 passed, 80 subtests
python -m pytest -q tests/test_translation_engines.py     # 10 passed, 3 subtests
```

先红后绿记录：`tests/test_config_merge.py` 提交时导入 `javsp_web.config_merge` 得到 `ModuleNotFoundError`，实现后 4 个用例全绿。

`tests/test_config_merge.py` 覆盖：嵌套字典、空覆盖 dict、嵌套空 dict、显式 `false`、`0`、`null`、列表、未知插件字段；四个入口逐一对照同一期望值；每个入口执行前后深拷贝比对确认输入未被修改；另断言未改动分支保持浅引用、覆盖列表对象不被复制。

## 未验证项

- 未跑前端（本路无前端改动）。
- 未跑容器/CI、未连真实飞牛或外站；所有验证使用临时目录与合成配置。
- 未验证历史数据中依赖“合并结果与旧实现共享嵌套引用”的外部改写路径；该项按既有语义保留，无调用方新增。
- 未对真实预设库做全量 `2^N` 组合回归；只对照默认/用户/预设/任务四层与翻译引擎顺序。

## 撤销办法

- 单路回退：`git revert 26d1d6d 668dee9`（先实现后测试），或直接丢弃 `feat/integration-A-config` 分支；未推 main，无生产影响。
- 若只想恢复某个入口：把对应模块的别名导入换回原 9 行 `_merge`/`_deep_merge` 实现即可，`javsp_web/config_merge.py` 可保留不动。