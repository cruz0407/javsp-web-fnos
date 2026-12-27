# 284 · MissAV 详情误判登录页

**真实抓取成功，未部署。** fetch 后独立工作树 HEAD 与 origin/main 均为 `4b99dd56`。2026-12-27 本机用生产只读任务快照、修改后的 `missavfix.parse_data` 两次取得目标详情：`.live` HTTP 200、目标路径、标题存在、简介 141 字符、封面 URL 存在，未请求图片。首次成功确认携带 clearance、无挑战；第二次只统计 DOM 结构：**6 个密码框，6 个都在 `role=dialog` 内**，规范链接、标题番号均匹配。没有记录真实标题、正文、图片、Cookie 或凭据。

## 原因及边界

- 基线 `vendor/JavSP/javsp/web/missavfix.py::_is_login_page` 只要页面任意位置存在密码框就拒绝，以上正常详情必被误判；单纯登录文字或链接不会触发。旧 `login` 也可能表示 HTTP 401、最终登录/年龄路径，历史响应未保存，因此对这次线上错误是高置信解释，不声称看到了线上当时的 DOM。第一入口被错误放弃后，第二入口的真实挑战会作为主错误显示。
- 修改后先判断挑战和 HTTP 状态，区分 `login_401`、`login_path`、`age_path`、`login_password`，识别镜像/语言前缀。只在所有密码框都属于导航、页头、弹窗或隐藏区域，且标题含目标番号、规范地址或 og:url 匹配、存在简介或可用封面时才继续正常校验；请求 URL 本身不作豁免依据。未添加登录、年龄 Cookie 或验证流程，不调用人工/FlareSolverr，不改请求、逐跳 Cookie、错号校验、无剧照及文案合并语义。
- 本机无 Cookie 两域 403（协调者探测）。本机同一快照首次运行基线也两域 403 challenge，随后上述两次成功；**改动不消除 403**。`.ws` 实测匹配且发送了 clearance 仍挑战，不能归因为本地过期或完全漏传。站点服务端有效性、浏览器 UA、出口 IP、时段或策略差异无法由响应确定。未尝试绕过或无限重试。

## 生产只读核对（本地时间）

- `trim-cli docker container inspect javsp-web-fnos` 过滤后确认镜像 `sha-4b99dd5`，无常见环境代理或 `JAVSP_CF_COOKIE_PASSTHROUGH` 覆盖（默认开）；唯一预设 `form.network.proxy_free.missav` 指向 `.live`，无显式 `proxy_server`。本机 requests 未选环境代理。不能据此认定 NAS、浏览器与本机同出口。
- SMB 数据目录只读：CookieCloud 已启用。`task-cookiecloud` 22:57:43 快照按真实 HTTPS 详情 URL 经 `request_cookie_entries` 过滤后 `.live` 5/5、`.ws` 3/3；两域 clearance 的域匹配、路径 `/`、Secure、到期时间均通过。20:08:55 快照分别 2/3 项，也均有未到期 clearance。快照时间不是上游最后登录时间。`go/internal/wire/app.go::sidecarEnv` 将成功写出的快照路径传给任务，`taskscan/copy_task.go` 向子进程传递；线上错误中 `.ws` 已携带的分支也支持实际注入。未读取运行中子进程环境。
- `tasks.db` 主文件在内存中只读分析，未合并 WAL：20:08:55 失败任务含 `BrowserChallengeError` 且同 ID 快照存在。独立 WAL 字节标记含最新快照 ID、`missav.live：login`、`BrowserChallengeError`，不将 WAL 命中数当任务数或已提交记录。文件日志最近为 18:53，不足以还原晚间请求。
- `rankings-cache.json` 当日 `.live` 日/周/月榜各 100 项、完整、无错误、无 verification 导入标识，时间依次为 20:10:49、03:34:05、18:47:59。检查时均超默认 3600 秒 TTL。已证实榜单有历史成功数据，不能证明业主某次打开时是现抓或同一会话。

## 发现与详情链路

`go/internal/discovery/{ranking,sources,client,cftls}.go`、`go/internal/wire/app.go`：`more_hot` 通过 `FetchMore → FetchMoreHTML` 请求 `https://missav.live/cn/{today,weekly,monthly}-hot` 及分页。支持 TTL、失败节流、旧榜、验证首页快照与部分分页；强刷跳过 TTL/节流。该专用路径不用通用 CookieCloud provider，不带 Cookie，不自动进行年龄/登录确认；最多四跳同站含子域，200 交榜单解析，不按密码框拒绝。环境代理开启，直连用 Firefox 预设 uTLS，HTTP/1.1，不走 HTTP/2，代理路径不用该直连钩子。

Python 详情不读榜单，直接 `/cn/<slug>`，`.live` → 合法预设去重 → `.ws`，各自最多四跳，仅同镜像 HTTPS，逐跳按域/路径/Secure/过期及透传开关选快照。requests/OpenSSL HTTP/1.1，预设代理或环境代理。两条路径均 Chrome 131 UA、`Accept: text/html`、`en,ja;q=0.8`、`gzip, deflate`，无 Referer。`is_challenge` 检查挑战头或 200/403/503 正文组合标记，429 停止。榜单可用不是详情可用或 Cookie 有效的证明。

## 只读复测

在含本次改动的授权环境、仓库根目录执行。指定本次任务已有的快照文件路径，不在命令行填 Cookie 值；本机实际选择 22:57:43 快照。以下是成功运行的诊断命令（路径用占位符代替）；第二次以 `_login_reason` 观察器统计上述结构，未修改响应。不要直接替换生产脚本。

```sh
export JAVSP_COOKIECLOUD_FILE='/app/data/task-cookiecloud/<task_id>.json'
PYTHONPATH=vendor/JavSP python -B -c '
import logging, os, pathlib
logging.disable(logging.CRITICAL)
from javsp.web import missavfix as m
assert pathlib.Path(os.environ["JAVSP_COOKIECLOUD_FILE"]).is_file()
fetch = m._request_candidate
def observe(url):
    r, host, sent = fetch(url)
    print("live" if url.startswith(m.permanent_url + "/") else "fallback", r.status_code,
          "clearance", sent, "challenge", m.is_challenge(r), "detail_path", m._code_from_url(r.url) == "NMSL-026")
    return r, host, sent
m._request_candidate = observe
try:
    x = m.MovieInfo("NMSL-026")
    m.parse_data(x)
    print("title", bool(x.title), "plot_length", len(x.plot or ""), "cover", bool(x.cover))
    if not (x.title and x.plot and x.cover): raise SystemExit(2)
except Exception as e:
    print(type(e).__name__, [k for k in ("login_401", "login_path", "age_path", "login_password") if k in str(e)])
    raise SystemExit(1)
' 2>/dev/null
```

## 回归与上线

- 先红：正常弹窗详情和五个分类子用例在基线失败。中性 fixture 覆盖六个弹窗、普通登录表单、跳转、年龄、401、携完整元数据的 200 挑战；保留缺失/过期/已携带 Cookie、回退、解析测试。
- `PYTHONPATH=vendor/JavSP python -m pytest -q tests/test_missav*.py tests/test_movie_copy.py tests/test_copy_crawlers.py tests/test_cookiecloud_only.py --tb=no --disable-warnings`：100 passed，34 subtests passed。编辑器 Pyright 与 282 同样无法静态解析测试动态 vendor 路径；设置 PYTHONPATH 后模块查找和实际测试通过。
- `go/` 下 Go 1.22.12 `GOPROXY=off GOTOOLCHAIN=local go test ./internal/discovery ./internal/artwork ./internal/crawlerconfig -run 'Test(FetchMoreHTML|MoreHTTP|ParseMoreHot|.*MissAV|.*Missav|CF.*|.*CFTLS)' -count=1` 三包通过，含发现成功、请求形状与跳转。`git diff --check` 通过。
- 尚未在生产容器出口试跑新版或完成面板端到端验收，未测全仓、未验证 `.ws` 成功。维护者正常升级镜像后新开资料来源/补简介任务复核。如仍挑战，用户在合法浏览器会话确认访问、核对出口与 UA、刷新 CookieCloud 后新建任务，观察新快照范围与入口分类；仍被拒绝则停止。未 push、未部署、未修改生产数据或配置。
