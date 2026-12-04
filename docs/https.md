# HTTPS 入口配置

本程序默认在容器内以 HTTP 监听 `8090`。HTTPS 有三种部署方式：

1. **反向代理终止 TLS（推荐）**：Nginx、Caddy、fnOS 反向代理或 NAS 网关负责证书，程序继续用 HTTP。
2. **原生双监听**：同一应用进程同时监听 HTTP `8090` 与 HTTPS `8091`，由 Uvicorn 直接持有证书；只有一个 lifespan、一套调度器和一份会话存储。
3. **单端口直连 TLS（兼容旧配置）**：只设置证书和私钥、不设置 `JAVSP_WEB_TLS_PORT` 时，主端口直接改为 HTTPS。

三种方式都只改部署配置，不需要修改前端、路由或生产证书。不要把证书和私钥提交到仓库。

## 反向代理终止 TLS（推荐）

程序需要知道“外部请求是 HTTPS”，才会给登录 Cookie 加 `Secure`，并按真实客户端 IP 做登录限流。只有在连接来源属于 `JAVSP_WEB_TRUSTED_PROXIES` 时，才读取代理头：

| 头 | 用途 | 代理要求 |
| --- | --- | --- |
| `X-Forwarded-Proto: https` | 判定 Secure Cookie、HTTPS 请求 | 必须覆盖，不能透传客户端自带值 |
| `X-Real-IP` 或 `X-Forwarded-For` | 登录限流的客户端 IP | 必须覆盖；`X-Real-IP` 优先 |
| `Host` | 同源 WebSocket 校验、播放链接 | 保留外部访问的域名和端口 |
| `Upgrade` / `Connection` | noVNC / 验证浏览器 WebSocket | 必须转发 |

`JAVSP_WEB_TRUSTED_PROXIES` 只接受**精确 IP**，逗号分隔，不支持网段或通配符。默认值为空，即完全忽略代理头。

### Docker 暴露方式

反代与程序在同一台宿主机时，建议只把端口发布到回环地址：

```yaml
services:
  javsp-web-fnos:
    image: ghcr.io/cruz0407/javsp-web-fnos:latest
    ports:
      - "127.0.0.1:8090:8090"
    environment:
      JAVSP_WEB_TRUSTED_PROXIES: "172.17.0.1"  # 按实际 Docker 网桥网关替换
```

宿主机反代连到 `127.0.0.1:8090` 时，容器看到的来源通常是 Docker 网桥网关（常见为 `172.17.0.1`），不是 `127.0.0.1`。用下面的命令确认当前网桥网关，再填入环境变量：

```sh
docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}'
```

若反代本身也是容器，应把该容器的固定 IP 加入名单；不要为了省事把整个网段加入。也可以用 `network_mode: host` 让反代与程序共享回环，但需自行确认端口冲突。

反代在另一台机器时，程序端口只应对反代地址开放，不能直接暴露到公网：

```yaml
    ports:
      - "192.168.1.20:8090:8090"  # 仅反代所在主机可访问
    environment:
      JAVSP_WEB_TRUSTED_PROXIES: "192.168.1.20"
```

### Nginx 示例

```nginx
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}

server {
    listen 80;
    server_name javsp.example.com;
    return 301 https://$host$request_uri;
}

server {
    listen 443 ssl;
    http2 on;
    server_name javsp.example.com;

    ssl_certificate     /etc/letsencrypt/live/javsp.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/javsp.example.com/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:8090;
        proxy_http_version 1.1;

        # 必须覆盖，不能沿用客户端伪造的值。
        proxy_set_header Host              $host;
        proxy_set_header X-Real-IP         $remote_addr;
        proxy_set_header X-Forwarded-For   $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;

        # noVNC / 验证浏览器 WebSocket。
        proxy_set_header Upgrade    $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
    }
}
```

`$host` 会去掉端口，适合标准 443。若通过非 443 端口访问，使用 `$http_host` 保留端口，并确保与浏览器 `Origin` 一致。

### Caddy 示例

Caddy 默认自动申请证书，并自动处理 WebSocket 与 `X-Forwarded-Proto` / `X-Forwarded-For`。补上 `X-Real-IP` 即可：

```caddyfile
javsp.example.com {
    reverse_proxy 127.0.0.1:8090 {
        header_up Host {host}
        header_up X-Real-IP {remote_host}
    }
}
```

Caddy 的 `{remote_host}` 是反代看到的客户端地址；确认反代前面没有另一层代理，否则按实际链路设置可信来源。

### 代理侧 HTTP 跳转

程序不会强制把 HTTP 跳到 HTTPS，避免反代与容器之间形成重定向循环；HTTP 仍可正常登录（Cookie 不带 `Secure`）。如需只允许 HTTPS，在反代层跳转，例如上面的 Nginx `server` 块。不要把容器内的健康检查 `/health` 也跳转，否则容器编排可能误判。

### 验证

```sh
# 证书链与握手
curl -vI https://javsp.example.com/login

# 登录响应必须带 Secure，且会话可用
curl -sS -c /tmp/javsp.cookies -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"你的密码"}' \
  https://javsp.example.com/api/auth/login -D -
curl -sS -b /tmp/javsp.cookies https://javsp.example.com/api/auth/me
```

`Set-Cookie` 应包含 `Secure; HttpOnly; SameSite=lax`。如果缺少 `Secure`，先检查 `JAVSP_WEB_TRUSTED_PROXIES` 是否等于反代实际来源 IP，以及反代是否覆盖了 `X-Forwarded-Proto`。

## 原生双监听（HTTP 8090 + HTTPS 8091）

适合没有反代、又希望保留 HTTP 入口的部署。设置证书、私钥和独立 TLS 端口后：

- `JAVSP_WEB_PORT`（默认 `8090`）继续监听 HTTP；
- `JAVSP_WEB_TLS_PORT`（如 `8091`）监听 HTTPS；
- 两个监听器共享同一个 FastAPI app、同一个进程和同一份内存会话，只有 HTTP 主监听执行一次应用 lifespan，图片索引、调度器和关闭钩子不会重复；
- 任一端口被占用、TLS 配置无效或证书无法加载时整体拒绝启动，并打印具体端口或错误；
- HTTP 不强制跳转 HTTPS，跳转和访问控制由防火墙或上层网关决定。

| 变量 | 说明 |
| --- | --- |
| `JAVSP_WEB_TLS_CERTFILE` | 容器内证书链路径（PEM） |
| `JAVSP_WEB_TLS_KEYFILE` | 容器内私钥路径（PEM） |
| `JAVSP_WEB_TLS_PORT` | 第二个监听端口，原生 TLS；设置后主端口保持 HTTP |
| `JAVSP_WEB_PORT` | HTTP 监听端口，默认 `8090` |
| `JAVSP_WEB_HOST` | 两个监听器共用的绑定地址，默认 `127.0.0.1`，容器内通常为 `0.0.0.0` |

证书与私钥必须同时设置；只设置 `JAVSP_WEB_TLS_PORT` 而不提供证书会拒绝启动。`JAVSP_WEB_TLS_PORT` 必须是 `1-65535`，且不能与 `JAVSP_WEB_PORT` 相同。镜像已声明 `EXPOSE 8090 8091`，Compose 只需映射实际使用的端口：

```yaml
services:
  javsp-web-fnos:
    image: ghcr.io/cruz0407/javsp-web-fnos:latest
    ports:
      - "8090:8090"   # HTTP；只想暴露 HTTPS 时不要发布这一行
      - "8091:8091"   # HTTPS
    environment:
      JAVSP_WEB_HOST: "0.0.0.0"
      JAVSP_WEB_PORT: "8090"
      JAVSP_WEB_TLS_PORT: "8091"
      JAVSP_WEB_TLS_CERTFILE: /certs/tls.crt
      JAVSP_WEB_TLS_KEYFILE: /certs/tls.key
    volumes:
      - ./data:/app/data
      - /your/videos:/video
      - ./certs:/certs:ro
```

原生 TLS 不需要 `JAVSP_WEB_TRUSTED_PROXIES`；不要为了它设置可信代理。若只希望外部使用 HTTPS，在防火墙或端口映射层只发布 `8091`，不要同时把 `8090` 暴露到公网。

### Cookie、同源与 WebSocket

Cookie 按主机名共享，不按端口隔离，但 `Secure` 标志限制发送条件：

- 从 HTTP `8090` 登录时 Cookie 不带 `Secure`；浏览器会把它同时发给 `8090` 和同主机的 `8091`，因此 HTTP 登录的会话在 HTTPS 页面也可用。
- 从 HTTPS `8091` 登录时 Cookie 带 `Secure`；浏览器不会把它发给 HTTP `8090`，HTTP 页面会显示未登录。这是浏览器规则，不是会话丢失。
- 两种登录写入同一份服务端会话存储，但会话 token 不同；在一个端口退出只删除当前 token，另一个端口的登录状态仍保留到过期。
- 页面内的 API、静态资源和 WebSocket 都使用相对路径，留在当前端口与当前 scheme。`Origin` 校验按主机名和实际端口比较，因此 `http://host:8090` 与 `https://host:8091` 各自正常，跨端口调用会被当作跨源拒绝。不要把前端配置成从 8090 调 8091 的 API。
- 自签证书需要客户端先信任；证书通常签给域名或 NAS 的固定 IP，使用其他地址访问会先遇到证书主机名不匹配。

### 健康检查

- 双监听：应用自更新的健康探测使用 `http://127.0.0.1:JAVSP_WEB_PORT/api/public-info`，不会误探 HTTPS。
- 单端口直连 TLS：仍使用 `https://127.0.0.1:JAVSP_WEB_PORT/api/public-info`，并跳过本机证书主机名校验。
- 容器编排的健康检查继续使用 `/health`，不要把它重定向到 HTTPS。

### 验证

以 IP SAN `192.168.5.250` 的自签证书为例：

```sh
openssl req -x509 -newkey rsa:2048 -nodes -days 2 \
  -keyout certs/tls.key -out certs/tls.crt \
  -subj '/CN=192.168.5.250' \
  -addext 'subjectAltName=IP:192.168.5.250'

# HTTP 入口
curl -fsS http://127.0.0.1:8090/health
curl -fsS http://127.0.0.1:8090/next

# HTTPS 直达；--resolve 只用于本机验证 IP SAN
curl --cacert certs/tls.crt --resolve 192.168.5.250:8091:127.0.0.1 -fsS https://192.168.5.250:8091/health
openssl s_client -connect 127.0.0.1:8091 -CAfile certs/tls.crt \
  -verify_ip 192.168.5.250 -verify_return_error </dev/null

# HTTPS 登录 Cookie 必须带 Secure，HTTP 登录不能带
curl --cacert certs/tls.crt -sS -c /tmp/javsp.cookies \
  -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"你的密码"}' \
  https://192.168.5.250:8091/api/auth/login -D -
curl -sS -c /tmp/javsp-http.cookies \
  -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"你的密码"}' \
  http://127.0.0.1:8090/api/auth/login -D -
```

预期：两个 `/health` 都返回 200；HTTPS `Set-Cookie` 含 `Secure; HttpOnly; SameSite=lax`，HTTP 不带 `Secure`；同一个进程只有一个应用 lifespan，日志中 `Application startup complete.`/`Application shutdown complete.` 各出现一次。

## 单端口直连 TLS（兼容旧配置）

只设置证书和私钥、不设置 `JAVSP_WEB_TLS_PORT` 时，程序会在 `JAVSP_WEB_PORT` 上直接监听 HTTPS。这是旧部署的兼容行为：

| 变量 | 说明 |
| --- | --- |
| `JAVSP_WEB_TLS_CERTFILE` | 容器内证书链路径（PEM） |
| `JAVSP_WEB_TLS_KEYFILE` | 容器内私钥路径（PEM） |
| `JAVSP_WEB_PORT` | HTTPS 监听端口，默认 `8090`；可直接用 `443` 或 `8443` |

两个变量必须同时设置；只设置一个或文件不存在时程序拒绝启动。证书和私钥以只读方式挂载：

```yaml
services:
  javsp-web-fnos:
    image: ghcr.io/cruz0407/javsp-web-fnos:latest
    ports:
      - "8443:8443"
    environment:
      JAVSP_WEB_PORT: "8443"
      JAVSP_WEB_TLS_CERTFILE: /certs/tls.crt
      JAVSP_WEB_TLS_KEYFILE: /certs/tls.key
    volumes:
      - ./data:/app/data
      - /your/videos:/video
      - ./certs:/certs:ro
```

打开 `https://服务器地址:8443/login`。容器内进程以 root 运行，监听 `443` 也可用，但端口映射和防火墙需自行放行。

单端口直连 TLS 时：

- 登录 Cookie 直接按连接 scheme 加 `Secure`，不依赖 `JAVSP_WEB_TRUSTED_PROXIES`。
- 应用内部的人工验证回调走 `https://127.0.0.1:<端口>`，仅本机回环，不经过外部网络。
- 容器健康检查/应用自更新健康探测使用 HTTPS 回环，跳过本机证书主机名校验（证书通常签给公网域名）。
- 仍然建议在前面再放一层反代做统一证书续期和访问控制；此时不要再设置这两个变量，回到反向代理模式。

### 自签证书验证

```sh
openssl req -x509 -newkey rsa:2048 -nodes -days 2 \
  -keyout certs/tls.key -out certs/tls.crt \
  -subj '/CN=javsp.local' -addext 'subjectAltName=DNS:javsp.local,IP:192.168.1.30'

curl --cacert certs/tls.crt -vI https://javsp.local:8443/login
curl --cacert certs/tls.crt -sS -c /tmp/javsp.cookies \
  -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"你的密码"}' \
  https://javsp.local:8443/api/auth/login -D -
```

浏览器访问自签地址会提示证书不受信任，这是证书信任问题，不是程序登录问题；正式环境使用受信任证书。

## 端口与访问路径

- 容器内部端口由 `JAVSP_WEB_PORT` 决定；双监听时 HTTPS 端口由 `JAVSP_WEB_TLS_PORT` 决定。Docker 映射写成 `宿主机端口:容器端口`。
- `/` 与 `/next` 都是 React 新版；`/classic` 只提供旧书签到新版的跳转。页面与 `/assets`、`/api`、WebSocket 使用相对路径，HTTPS 下自动使用 `https` / `wss`，没有单独的“API base URL”配置。
- noVNC 静态资源在 `/google-browser/`，WebSocket 路径由前端按当前页面 scheme 生成；反代只需正确转发 `Upgrade`。
- 若反代改写了路径前缀（例如 `https://host/javsp/`），当前程序不支持子路径部署；请使用独立域名或根路径反代。

## 安全边界

- 只信任 `JAVSP_WEB_TRUSTED_PROXIES` 中的精确 IP。来自其他来源的 `X-Forwarded-Proto`、`X-Real-IP`、`X-Forwarded-For` 一律忽略，不能伪造 HTTPS 或绕过登录限流。
- `X-Forwarded-For` 从右向左查找代理追加的真实客户端；最右侧值非法时不回退到更左侧的客户端可控值。
- WebSocket 校验浏览器 `Origin` 与 `Host` 同源，兼容 `:443`/`:80` 默认端口差异；跨站来源拒绝。
- 原生双监听不读取代理头，不需要设置 `JAVSP_WEB_TRUSTED_PROXIES`；证书由应用自己持有。
- HTTP 仍兼容，但生产环境应只暴露 HTTPS 端口；双监听部署时不要在公网同时开放 `8090`。
- 不要在仓库、Compose 文件或镜像里写入生产证书、私钥、真实域名或密码。
