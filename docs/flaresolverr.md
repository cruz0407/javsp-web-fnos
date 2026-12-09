# FlareSolverr 浏览器备用请求

普通爬虫请求遇到明确的 Cloudflare 挑战时，可以让独立的浏览器服务获取 HTML，再交给原爬虫解析。此功能默认关闭；它不替代账号权限、年龄确认和站点访问权限，也不能保证通过所有挑战。

## 飞牛 NAS 部署

在应用的 Compose 项目中叠加 `docker-compose.flaresolverr.yml`。本分支源码自行构建：

```sh
docker compose -f docker-compose.fnos.yml -f docker-compose.build.yml -f docker-compose.flaresolverr.yml up -d --build
```

若部署镜像已经包含本次功能，可使用：

```sh
docker compose -f docker-compose.fnos.yml -f docker-compose.flaresolverr.yml up -d
```

普通版将第一个文件替换为 `docker-compose.yml`；使用其原本的应用镜像或构建配置。更新前核对媒体路径和飞牛数据库挂载。升级应用镜像并不会自动升级已有 Compose 定义，需要把新 overlay 文件也放入项目目录。

FlareSolverr 与应用共享 Compose 默认网络，通过 `http://flaresolverr:8191/v1` 通信；不需要把 8191 发布到 NAS。若原部署使用自定义网络，两项服务必须加入同一个网络。单独在飞牛 Docker 界面创建容器时，也需要自行配置共享网络与可解析的服务名。

`docker-compose.flaresolverr.yml` 的日志级别为 `warning`。上游 INFO 日志会记录请求体，其中可能含登录 Cookie，因此不建议改成 INFO/DEBUG；`LOG_HTML=false` 只关闭 HTML 输出，不能替代日志级别设置。

## Web 中配置和测试

1. 编辑实际用于刮削的预设，打开“网络”。
2. 启用“FlareSolverr 浏览器备用请求”，服务地址填 `http://flaresolverr:8191/v1`，也可只填 `http://flaresolverr:8191`。
3. 浏览器等待秒数默认 60，允许 5–60 秒；JavLibrary 等挑战有时需要 30–60 秒，过短会在服务端返回“挑战超时”的 HTTP 500。
4. 点击“测试浏览器服务”。这仅检查 API 就绪状态，不代表网站挑战已通过。
5. 保存预设。爬虫代码的“测试预设”选择同一预设，再测试影片；尚未保存的表单设置不会进入爬虫测试。

网络 YAML 的对应字段：

```yaml
network:
  flaresolverr_enabled: true
  flaresolverr_url: http://flaresolverr:8191/v1
  flaresolverr_timeout: 60
  flaresolverr_proxy: ''
```

服务地址留空时，使用应用进程的 `FLARESOLVERR_URL` 环境变量；未设置则使用上面的容器默认地址。环境变量仅提供地址，不自动开启预设开关。

## 代理与 Cookie

应用请求 FlareSolverr 的内部接口时不使用环境 HTTP_PROXY。浏览器出口代理独立设置，留空为直连，不继承普通爬虫的 `proxy_server`；需要同一出口时，请为两者填写实际可达的代理。

浏览器代理支持 `http://主机:端口`、`socks4://主机:端口`、`socks5://主机:端口`。当前上游 request.get 接口不支持代理账号密码，因此 Web 保存时会拒绝认证代理。`127.0.0.1` 指 FlareSolverr 容器自身；访问 NAS 上的代理可使用可达 NAS 地址，或 overlay 提供的 `host.docker.internal`。

备用请求保留当前请求使用的 CookieCloud 和爬虫显式 Cookie，排除旧 CF 验证 Cookie，并将登录 Cookie 绑定原始主机。不会把上一个域名的浏览器结果 Cookie 搬到另一个镜像，也不会把浏览器验证 Cookie 回灌 requests。

跨域重定向时，原域名登录 Cookie 不会被改成目标域名 Cookie；因此浏览器可能报告域名不匹配或仍停留登录页。这种情况需要对应域名的有效登录状态，不能靠跨域复制 Cookie 解决。

## 自定义脚本与失败反馈

公共兜底覆盖 `Request.get()` 和 `request_get()`。直接调用第三方 requests、自己实现浏览器请求的自定义脚本，不受这个公共入口统一管理。

另一会话的 `javdbfix_v4.py` 已有自己的私有兜底，本次提供完整配套版 [javdbfix_v5.py](../examples/crawlers/javdbfix_v5.py)，保留它的解析修复并统一使用公共 Request。请在 Web 资料来源中用 v5 全部内容替换原自定义脚本，保存后在预设爬虫列表选择该脚本，再选择同一预设测试。不自动覆盖 `/app/data/crawlers` 中的用户代码。

## 人工验证

在实际使用的预设“网络”中开启“允许人工接管站点验证”，等待默认 180 秒，范围 30–300 秒。可以独立于 FlareSolverr 开启；启用两者时先自动尝试，失败后进入人工流程。此流程使用应用容器内置的 Chromium/Xvfb/noVNC，无需再增加第三个浏览器容器或公开 VNC 端口。

管理员保持面板打开，出现等待提示后点击“打开验证窗口”，直接操作 NAS 浏览器完成验证。关闭窗口保留等待，“取消验证”结束此次页面请求；停止刮削任务会撤销其浏览器权限。搜索和详情页沿用同任务、同主机的浏览器读取 HTML，不导出验证 Cookie。跨域跳转明确失败；同一桌面一次仅供一个任务操作，与 Google 验证互斥。任务结束、取消、超时或空闲 60 秒回收浏览器。

每个任务/测试最多两次人工页面请求，共享有限总截止时间；队列等待也计入。多个爬虫都要求验证时可能用完两次额度，需选择目标爬虫单独测试或重新提交任务。等待不保证 CF 接受自动化浏览器；验证未通过时如实失败。

`manual_browser_enabled: true` 和 `manual_browser_timeout: 180` 位于 network。爬虫测试内部和外部超时按此预设增加有限额度，Web 提交测试的等待也已调整。桌面访问要求管理员登录且会话有效，并在连接期间持续校验；内部页面请求仅使用每任务随机能力令牌及回环地址。

正常网页不调用浏览器；一般 403、429、登录/年龄确认页不会被误当作 CF 挑战。浏览器仍返回挑战、登录、订阅页或空结果时，日志会说明失败，其他爬虫仍可继续。POST、HEAD 与图片下载不走浏览器接口，现有剧照占位图校验仍有效。

浏览器使用临时会话，请求结束由服务销毁，不在应用中保存长期浏览器会话。服务开销高于普通 HTTP，NAS 首次建议保持较低的同时刮削影片数量。

本地回归使用模拟服务和真实本地 HTTP 往返，未在实际飞牛设备或真实 CF 挑战上验证成功率。

接口依据：FlareSolverr 官方仓库 README 的 request.get 参数与 src/flaresolverr_service.py 的 Cookie 注入、请求日志及就绪响应实现。
