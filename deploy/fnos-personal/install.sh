#!/bin/sh
# 飞牛单机个人自用版更新助手：仅 root 在 fnOS 宿主执行一次。
# 不安装 nginx，不改防火墙，不改原有 Compose，不把 Docker socket 或凭据放进 JavSP 容器。
set -eu
umask 077
[ "$(id -u)" = 0 ] && [ "$(uname -s)" = Linux ] || { echo '请以 root 在 Linux（飞牛 fnOS）宿主执行。' >&2; exit 1; }
LISTEN=''
MANUAL=''
BASELINE=''
while [ "$#" -gt 0 ]; do
    case "$1" in
        --listen)
            [ "$#" -ge 2 ] || { echo '--listen 需要 host:port。' >&2; exit 2; }
            LISTEN=$2; shift 2;;
        --manual-site)
            [ "$#" -ge 2 ] || { echo '--manual-site 需要 site.json 路径。' >&2; exit 2; }
            MANUAL=$2; shift 2;;
        --baseline-version)
            [ "$#" -ge 2 ] || { echo '--baseline-version 需要 vX.Y.Z。' >&2; exit 2; }
            BASELINE=$2; shift 2;;
        -h|--help)
            echo '用法: sh deploy/fnos-personal/install.sh [--listen 局域网IP:8443] [--manual-site FILE] [--baseline-version vX.Y.Z]'; exit 0;;
        *) echo "未知参数: $1" >&2; exit 2;;
    esac
done
cd "$(dirname "$0")/../.."
[ -f scripts/personal_server.py ] && [ -f deploy/fnos-personal/javsp-personal.service ] || { echo '请在仓库根目录保留完整脚本后执行。' >&2; exit 1; }
app=/opt/javsp-personal
cfg=/etc/javsp-personal
state=/var/lib/javsp-personal
cands=/var/lib/javsp-personal-candidates
unit=/etc/systemd/system/javsp-personal.service
for path in "$app" "$cfg" "$state" "$cands" "$unit"; do
    if [ -e "$path" ] || [ -L "$path" ]; then
        echo "已存在安装路径 ${path}：请先核对旧安装，不要覆盖或清空数据。" >&2
        exit 1
    fi
done
[ -x /usr/bin/python3 ] || { echo '未找到 /usr/bin/python3。' >&2; exit 1; }
/usr/bin/python3 -c 'import hashlib, ssl, sqlite3, sys; sys.exit(0 if sys.version_info >= (3, 10) and hasattr(hashlib, "scrypt") else 1)' || {
    echo '需要 Python 3.10+（含 scrypt 与 ssl）。' >&2; exit 1; }
command -v openssl >/dev/null 2>&1 || { echo '需要 openssl 生成自签 HTTPS 证书；未安装时不会以不安全 HTTP 启动。' >&2; exit 1; }
command -v docker >/dev/null 2>&1 || { echo '未找到 docker CLI。' >&2; exit 1; }
command -v systemctl >/dev/null 2>&1 || { echo '未找到 systemd/systemctl。' >&2; exit 1; }
install -d -m 0700 "$app" "$app/console" "$cfg" "$cfg/tls" "$state" "$cands" "$cands/staging"
install -m 0600 scripts/fnos-upgrade scripts/fnos_cutover.py scripts/fnos_doctor.py scripts/fnos_probe.py \
    scripts/fnos_release.py scripts/update_host.py scripts/personal_release.py scripts/personal_site.py \
    scripts/personal_discover.py scripts/personal_server.py "$app/"
install -m 0700 scripts/personal_hook.py "$app/personal_hook.py"
install -m 0600 scripts/personal_console/index.html scripts/personal_console/app.js scripts/personal_console/app.css "$app/console/"
reserved="$app,$cfg,$state,$cands"
if [ -n "$MANUAL" ]; then
    [ -f "$MANUAL" ] || { echo '手工 site.json 不存在。' >&2; exit 1; }
    if [ -n "$BASELINE" ]; then
        /usr/bin/python3 -EsB "$app/personal_discover.py" --site "$cfg/site.json" --state "$state" \
            --hook "$app/personal_hook.py" --manual-site "$MANUAL" --baseline-version "$BASELINE" --reserved "$reserved"
    else
        /usr/bin/python3 -EsB "$app/personal_discover.py" --site "$cfg/site.json" --state "$state" \
            --hook "$app/personal_hook.py" --manual-site "$MANUAL" --reserved "$reserved"
    fi
else
    if [ -n "$BASELINE" ]; then
        /usr/bin/python3 -EsB "$app/personal_discover.py" --site "$cfg/site.json" --state "$state" \
            --hook "$app/personal_hook.py" --baseline-version "$BASELINE" --reserved "$reserved"
    else
        /usr/bin/python3 -EsB "$app/personal_discover.py" --site "$cfg/site.json" --state "$state" \
            --hook "$app/personal_hook.py" --reserved "$reserved"
    fi
fi
if [ -z "$LISTEN" ]; then
    LAN=$(/usr/bin/python3 -c 'import ipaddress, socket
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
try:
    s.connect(("192.0.2.1", 9))
    ip = s.getsockname()[0]
    print(ip if ipaddress.ip_address(ip).is_private else "127.0.0.1")
except OSError:
    print("127.0.0.1")
finally:
    s.close()')
    LISTEN="${LAN}:8443"
fi
/usr/bin/python3 -EsB - "$cfg/config.json" "$LISTEN" "$cfg" <<'PY'
import ipaddress, json, re, sys, urllib.parse
from pathlib import Path
out, listen, cfgdir = sys.argv[1], sys.argv[2], sys.argv[3]
parsed = urllib.parse.urlsplit('https://' + listen)
host, port = parsed.hostname, parsed.port
if not host or not port or not 1 <= port <= 65535 or '/' in listen or '@' in listen:
    raise SystemExit('无效的 --listen 地址，应为 局域网IP:端口。')
if host in ('0.0.0.0', '::'):
    raise SystemExit('请填写具体的局域网 IP（例如 192.168.1.20:8443），不要用 0.0.0.0。')
if host != 'localhost':
    try:
        ipaddress.ip_address(host)
    except ValueError:
        if not re.fullmatch(r'[A-Za-z0-9.-]{1,253}', host):
            raise SystemExit('无效的监听主机名。')
    if not host == 'localhost':
        try:
            if not (ipaddress.ip_address(host).is_private or ipaddress.ip_address(host).is_loopback):
                raise SystemExit('默认仅允许局域网/回环监听地址。')
        except ValueError:
            pass
hosts = []
for value in (host, '127.0.0.1', 'localhost'):
    if value not in hosts:
        hosts.append(value)
config = {'enabled': True, 'listen': listen, 'hosts': hosts,
          'cert': cfgdir + '/tls/cert.pem', 'key': cfgdir + '/tls/key.pem',
          'minutes': 10, 'release_key': cfgdir + '/release.pem',
          'online_fetch': False, 'max_package_bytes': 4 * 1024 ** 3}
Path(out).write_text(json.dumps(config, indent=2) + '\n', encoding='utf-8')
PY
chmod 0600 "$cfg/config.json"
HOST=$(/usr/bin/python3 -c 'import sys, urllib.parse; p=urllib.parse.urlsplit("https://"+sys.argv[1]); print(p.hostname)' "$LISTEN")
PORT=$(/usr/bin/python3 -c 'import sys, urllib.parse; p=urllib.parse.urlsplit("https://"+sys.argv[1]); print(p.port)' "$LISTEN")
san="IP:127.0.0.1,DNS:localhost"
case "$HOST" in
    127.0.0.1|localhost) ;;
    *[!0-9.]*) san="$san,DNS:$HOST";;
    *) san="$san,IP:$HOST";;
esac
openssl req -x509 -newkey rsa:2048 -nodes -keyout "$cfg/tls/key.pem" -out "$cfg/tls/cert.pem" \
    -days 825 -sha256 -subj "/CN=javsp-personal-$HOST" -addext "subjectAltName=$san" >/dev/null 2>&1 || {
    echo '生成自签 TLS 证书失败（需要支持 -addext 的 OpenSSL）。' >&2; exit 1; }
chmod 0600 "$cfg/tls/key.pem" "$cfg/tls/cert.pem"
secret=$(/usr/bin/python3 -c 'import secrets; print(secrets.token_urlsafe(24))') || { echo '生成管理员密码失败。' >&2; exit 1; }
printf '%s\n' "$secret" | /usr/bin/python3 -EsB "$app/personal_server.py" credential --stdin >/dev/null || {
    echo '写入管理员密码哈希失败。' >&2; exit 1; }
install -m 0644 deploy/fnos-personal/javsp-personal.service "$unit"
systemctl daemon-reload
systemctl enable --now javsp-personal.service
if ! systemctl is-active --quiet javsp-personal.service; then
    echo '服务未启动成功。请检查 systemctl status javsp-personal.service 与 /etc/javsp-personal 配置；管理员密码尚未显示，可用 personal_server.py credential 重新设置。' >&2
    exit 1
fi
echo
echo "安装完成。访问地址：https://${HOST}:${PORT}/"
echo '浏览器首次会出现自签证书警告，请确认是本人 NAS 的局域网地址后继续。'
echo "管理员密码（只显示这一次，请立即保存到密码管理器）：${secret}"
unset secret
echo '建议在飞牛/路由器防火墙只允许局域网访问该端口；未改任何现有容器或 Compose。'
echo '关闭服务：systemctl disable --now javsp-personal.service；恢复/卸载步骤见 docs/inapp-update.md。'
