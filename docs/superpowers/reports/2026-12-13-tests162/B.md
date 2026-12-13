# #162 B：真实 exe 构建与代理空列表

基线 `f3bc5c32928b65703bc36ac24060bb6ab5a98e67`，分支 `fix/tests162-B-exe-proxy`。
本轮只新增/改写 B 归属的测试与 `javsp/web/proxyfree.py` 最小修复，未改 main/latest，未部署。

## 一、修复前失败栈

```
$ python -m pytest vendor/JavSP/unittest/test_exe.py -x -q
vendor/JavSP/unittest/test_exe.py:12: in test_javsp_exe
    os.chdir(dist_dir)
E   FileNotFoundError: [WinError 2] 系统找不到指定的文件。:
    '...\tests162-B\vendor\JavSP\dist'
```

```
$ python -m pytest vendor/JavSP/unittest/test_proxyfree.py -x -q
vendor/JavSP/unittest/test_proxyfree.py:9: in test_get_url
    assert get_proxy_free_url('javlib') != ''
E   AssertionError: assert '' != ''
```

## 二、根因

### 2.1 `test_exe.py`

旧断言针对上游 JavSP 的 `vendor/JavSP/dist/JavSP.exe`（自动抓取 javdb 生成
fanart/poster/nfo）。本仓库的打包入口是根目录 `JavSPWeb.spec`：`launcher.py`、one-file、
windowed、产物 `dist/JavSP-Web.exe`，规格里不存在 `vendor/JavSP/dist`，也没有可被该测试复用的
`JavSP.exe`。旧测试既没有触发本项目的真实构建，也无法命中当前打包入口，因此必然在 `chdir` 处失败。

### 2.2 `test_proxyfree.py`

`get_proxy_free_url` 的实测链路：

1. `_get_javlib_urls()` 用精确 class 串
   `p-note user-profile-bio mb-3 js-user-profile-bio f4` 取 GitHub bio。GitHub 已把附加 class
   改成 `tmp-mb-3`，xpath 命中 0 个节点，`[0]` 抛 `IndexError`，被 `get_proxy_free_url`
   的裸 `except` 吞掉 → 返回 `''`。同一函数在正则不匹配时还会返回 `None`。
2. `_get_javdb_urls()` 以 `https://jav524.app` 为源、假设页面存在 `/js/index` 脚本再解析
   `$officialUrl`。实测该域名的证书链在本机 certifi（2026.11.20）下验证失败，且首页已是
   反爬跳转壳页、不再有 `/js/index`，函数同样返回 `None`。

两处都是“抓取结果不是列表”的空列表语义问题：`_choose_one(None)` 会抛 `TypeError`，被外层
吞成 `''`。

## 三、改动

### 3.1 实现（`vendor/JavSP/javsp/web/proxyfree.py`）

- `_choose_one`：`for url in urls or []`，并跳过空串；空列表/`None` 一律返回 `''`。
- `_get_javlib_urls`：xpath 只认语义 class `user-profile-bio`；节点或正则缺失时返回 `[]`。
- `_get_javdb_urls`：改用 JavDB 官方首页 `https://javdb.com` 页脚公布的
  「最新域名 / 永久域名」链接（实测 `javdb581.com`、`javdb582.com`、`javdb.com`），排除
  `app.*` App 专用域名；不再依赖已失效的 `jav524.app`。这是站点自己发布的可用入口，不是伪造代理。
- 删除因此不再使用的 `get_resp_text`、`request_get` 导入。

### 3.2 测试

`vendor/JavSP/unittest/test_proxyfree.py`

- 保留原 `test_get_url`（javlib/javdb 非空）与 `test_get_url_with_prefer` 断言原样。
- 新增：空列表、`None`、单项、多项（首个不可用→第二个）、全部超时、源抛异常、
  prefer_url 超时回退、未知站点抛错。连接测试全部 monkeypatch `is_connectable`，
  并断言每次候选探测的超时参数为 5 秒，不依赖外网。

`vendor/JavSP/unittest/test_exe.py`

- 按项目真实打包配置构建：`python -m PyInstaller --noconfirm --distpath dist
  --workpath build/pyi JavSPWeb.spec`；`dist/JavSP-Web.exe` 不存在或旧于
  spec/launcher/javsp_web/vendor 时重建，缺 PyInstaller 时给出最小安装命令并失败（不跳过）。
- `test_bundle_contains_packaged_resources`：用 `CArchiveReader` 断言冻结包内含
  `vendor/JavSP/javsp/__main__.py`、`vendor/JavSP/image/sub_mark.png`、
  `javsp_web/web/assets/next/app.js`、`javsp_web/web/assets/javsp-logo.ico`
  （覆盖 spec 的 datas 与前端构建产物）。
- `test_javsp_help`：真实运行 `JavSP-Web.exe --run-javsp --help`，返回码 0，输出含
  `usage: JavSP` 与 `--config`。
- `test_javsp_version`：以 `cwd=vendor/JavSP`（与 `javsp_web/tasks.py` 冻结任务一致）运行
  `--run-javsp -c <临时配置>`，临时配置把输入目录指向空目录、关闭更新检查；断言诊断日志出现
  `JavSP <vendor/JavSP/pyproject.toml 版本>`（1.8.0）。该次运行同时证明冻结入口能导入全部
  JavSP 模块、读到打包的图片/数据资源、到达扫描阶段。

旧 `test_javsp_exe` 的 fanart/poster/f4v/nfo 断言不再保留：它依赖已不存在的
`vendor/JavSP/dist/JavSP.exe`，并需要对真实站点完成一次完整刮削（外站可用性、Cookies、
ffmpeg）。本任务要求验证的是“按当前打包配置构建的 exe 能启动、`--help`、版本”，因此断言集合
按此替换；没有 mock、没有 skip，构建与三个检查都是真实子进程。

## 四、构建环境与产物

- Python 3.12.10；PyInstaller 6.22.3（`python -m pip install "pyinstaller>=6.16,<7"`）；
  Node v24.16.0 / npm 11.17.0。
- 先构建前端（spec 打包 `javsp_web/web`，缺 `assets/next` 会打出没有前端的包）：
  `npm --prefix frontend ci && npm --prefix frontend run build`（输出 `javsp_web/web/assets/next`）。
- 再执行上面的 PyInstaller 命令。本次产物：`dist/JavSP-Web.exe`，95,148,003 字节；
  CArchive 条目 8,225 个。
- 备注：`frontend/node_modules`、`javsp_web/web/assets/next`、`build/`、`dist/` 均被
  `.gitignore` 忽略，未进入提交。

## 五、修复后验证

```
$ python -m pytest vendor/JavSP/unittest/test_proxyfree.py -q
10 passed in 11.76s

$ python -m pytest vendor/JavSP/unittest/test_exe.py -q -s
built JavSP-Web.exe in 71s (95148003 bytes)
...
3 passed in 87.86s (0:01:27)

# 第二次运行，exe 未过期，直接复用构建产物
$ python -m pytest vendor/JavSP/unittest/test_exe.py -q -s
reusing .../dist/JavSP-Web.exe (95148003 bytes)
3 passed in 18.17s
```

测试文件修改时间只触发一次重建；`__pycache__`、`.pytest_cache`、`*.pyc` 被排除在过期判断之外，
避免每次导入后重复构建。

实测 `get_proxy_free_url('javlib') == 'https://www.e100k.com'`，
`get_proxy_free_url('javdb') == 'https://javdb581.com/'`（候选列表
`javdb581.com`、`javdb582.com`、`javdb.com`，均实测可连接）。

冻结入口实跑输出（空输入目录）：

```
================================
   Jav Scraper Package: 1.8.0
================================
JAVSP_PROGRESS {"stage":"scan","status":"running"}
扫描影片文件...
ERROR main [MainThread] 未找到影片文件
```

## 六、未验证 / 风险

- 未在 CI 或其他机器复跑；PyInstaller 不在 `requirements.txt`，构建机需自行安装。
- 未运行完整测试套件、Docker 镜像或真实刮削产物校验；外站（javlib 的 GitHub bio、
  javdb 页脚）内容变化会让两条实时断言再次失败，属源站可用性风险。
- `jav524.app` 的证书链在本机 certifi 下仍验证失败；修复后已不再依赖它，未改证书策略。
- `test_javsp_version` 依赖仓库内 `vendor/JavSP` 相对路径资源解析（与冻结任务 cwd 一致），
  不是对 `_MEIPASS` 资源的直接运行校验；打包资源完整性由 CArchive 断言覆盖。
- 未改 `launcher.py`，exe 没有 `--version`；版本校验走 JavSP 诊断日志。

## 七、回退

- 回退实现：`git revert <fix 提交>`（仅 `vendor/JavSP/javsp/web/proxyfree.py`）。
- 回退测试：`git revert <test 提交>`。
- 或整体丢弃分支：`git checkout main -- vendor/JavSP/javsp/web/proxyfree.py
  vendor/JavSP/unittest/test_exe.py vendor/JavSP/unittest/test_proxyfree.py`。
- 本分支未推送 main/latest、未部署；构建产物均可删除重建。
