#!/usr/bin/python3
"""LAN HTTPS update page for the personal fnOS single-site updater.

The server is a standalone root process on the host. It never mounts a Docker
socket or management credential into the JavSP container and accepts only a
small fixed action allowlist. No third-party page resources are used.
"""
import getpass
import hashlib
import ipaddress
import json
import os
import re
import secrets
import shutil
import ssl
import sys
import threading
import time
import urllib.parse
from contextlib import suppress
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))

from fnos_cutover import check, save  # noqa: E402
from personal_release import (  # noqa: E402
    VERSION,
    CandidateError,
    fetch_official,
    online_releases,
    reset_staging,
    swap_active,
    validate_candidate,
    write_approved,
)
from personal_site import PersonalSite  # noqa: E402
from update_host import Conflict, Manager, parse  # noqa: E402

CONFIG = Path('/etc/javsp-personal')
STATE = Path('/var/lib/javsp-personal')
CANDIDATES = Path('/var/lib/javsp-personal-candidates')
STATIC = Path(__file__).with_name('console')
ASSETS = {'/': ('index.html', 'text/html'), '/app.js': ('app.js', 'text/javascript'),
          '/app.css': ('app.css', 'text/css')}
COOKIE = '__Host-javsp-personal'
UPLOAD_NAMES = {'release.json': 1 << 20, 'SHA256SUMS': 1 << 20,
                'release.json.sig': 1 << 20, 'image.tar.gz': None}
MAX_JSON = 1024
CODES = {'invalid-version', 'candidate-invalid', 'version-not-newer', 'no-candidate', 'missing-file',
         'sums-mismatch', 'archive-mismatch', 'bad-signature', 'missing-signature', 'invalid-key',
         'network-failed', 'download-failed', 'not-official-release', 'invalid-metadata', 'too-large',
         'file-not-allowed', 'busy', 'upload-failed', 'cleanup-failed', 'signature-required'}


def verifier(secret, salt=None):
    salt = salt or secrets.token_hex(16)
    digest = hashlib.scrypt(secret.encode(), salt=bytes.fromhex(salt), n=32768, r=8, p=1, maxmem=64 << 20)
    return {'salt': salt, 'digest': digest.hex()}


def parse_listen(value):
    check(isinstance(value, str) and value, 'invalid listen')
    try:
        parsed = urllib.parse.urlsplit('https://' + value)
        host, port = parsed.hostname, parsed.port
    except ValueError as exc:
        raise ValueError('invalid listen') from exc
    check(host and port and 1 <= port <= 65535 and '/' not in value and '@' not in value, 'invalid listen')
    return host, port


def parse_config(raw):
    data = parse(raw)
    check(isinstance(data, dict), 'invalid config')
    check(type(data.get('enabled')) is bool and type(data.get('minutes')) is int
          and 1 <= data['minutes'] <= 1440 and type(data.get('online_fetch')) is bool
          and type(data.get('max_package_bytes')) is int
          and 1 << 20 <= data['max_package_bytes'] <= 1 << 34, 'invalid config')
    host, port = parse_listen(data.get('listen'))
    check(isinstance(data.get('hosts'), list) and data['hosts']
          and all(isinstance(h, str) and re.fullmatch(r'[A-Za-z0-9.-]{1,253}', h) for h in data['hosts']),
          'invalid hosts')
    check(isinstance(data.get('cert'), str) and Path(data['cert']).is_absolute()
          and isinstance(data.get('key'), str) and Path(data['key']).is_absolute(), 'invalid tls paths')
    key = data.get('release_key')
    check(key is None or (isinstance(key, str) and Path(key).is_absolute()), 'invalid release key')
    data['listen_host'], data['listen_port'] = host, port
    return data


def read_admin(path):
    data = parse(Path(path).read_bytes())
    check(isinstance(data, dict) and isinstance(data.get('salt'), str)
          and re.fullmatch('[0-9a-f]{32}', data['salt']) is not None
          and isinstance(data.get('digest'), str) and re.fullmatch('[0-9a-f]{64}', data['digest']) is not None,
          'invalid credential')
    return data


class Application:
    def __init__(self, manager, config, site, credential, config_dir=CONFIG, state_dir=STATE,
                 candidate_dir=CANDIDATES):
        self.manager = manager
        self.config = config
        self.site = site
        self.credential = credential
        self.config_dir = Path(config_dir)
        self.state_dir = Path(state_dir)
        self.candidate_dir = Path(candidate_dir)
        self.active = self.candidate_dir / 'active'
        self.staging = self.candidate_dir / 'staging'
        self.minutes = config['minutes']
        self.online = bool(config.get('online_fetch'))
        self.max_package = int(config['max_package_bytes'])
        self.key_path = Path(config['release_key']) if config.get('release_key') else None
        self.lock = threading.Lock()
        self.io_lock = threading.Lock()
        self.failures = []
        self.sessions = {}
        self.download = None

    # -- authentication -------------------------------------------------
    def login(self, secret):
        now = time.monotonic()
        with self.lock:
            self.failures = [t for t in self.failures if t > now - 60]
            if len(self.failures) >= 5:
                return 429, {}, None
            digest = verifier(secret, self.credential['salt'])['digest']
            if not secrets.compare_digest(digest, self.credential['digest']):
                self.failures.append(now)
                return 401, {}, None
            sid = secrets.token_hex(32)
            if len(self.sessions) >= 8:
                self.sessions.pop(next(iter(self.sessions)))
            self.sessions[sid] = (secrets.token_hex(32), now + 1800)
            return 200, {}, sid

    def session(self, headers):
        cookies = [s.strip().partition('=')[2] for s in headers.get('Cookie', '').split(';')
                   if s.strip().startswith(COOKIE + '=')]
        sid = cookies[0] if len(cookies) == 1 else ''
        if not sid:
            return '', None
        with self.lock:
            entry = self.sessions.get(sid)
            if not entry or time.monotonic() >= entry[1]:
                return '', None
            return sid, entry[0]

    def logout(self, sid):
        with self.lock:
            self.sessions.pop(sid, None)

    def csrf_ok(self, csrf, headers):
        value = headers.get('X-CSRF', '')
        return isinstance(csrf, str) and secrets.compare_digest(csrf.encode(), value.encode())

    # -- status ---------------------------------------------------------
    def page_info(self):
        cfg = getattr(self.site, 'cfg', {}) or {}
        project = getattr(self.site, 'project', None)
        data = getattr(project, 'data', None) or cfg.get('data')
        state = getattr(self.site, 'state', None) or self.state_dir
        info = None
        method = getattr(self.site, 'candidate_info', None)
        if callable(method):
            try:
                info = method()
            except Exception:
                info = None
        with self.lock:
            download = dict(self.download) if self.download else None
        return {
            'data_dir': str(data) if data else '',
            'state_dir': str(state),
            'mounts': sorted((cfg.get('mounts') or {}).keys()),
            'hardware': {'configured': cfg.get('require_hardware') is True,
                         'devices': len(cfg.get('devices') or [])},
            'candidate': info,
            'key_configured': bool(self.key_path and self.key_path.is_file()),
            'online': self.online,
            'download': download,
        }

    def status(self, sid):
        view = self.manager.status(sid)
        return view | {'minutes': self.minutes, 'page': self.page_info()}

    # -- JSON actions ---------------------------------------------------
    def update(self, sid, data):
        if set(data) != {'ticket'} or not isinstance(data['ticket'], str) or not re.fullmatch('[0-9a-f]{64}', data['ticket']):
            return 400, {'error': 'invalid-action'}
        try:
            return 202, {'id': self.manager.submit(data['ticket'], sid)}
        except Conflict:
            return 409, {'error': 'conflict'}

    def active_key(self):
        return self.key_path if self.key_path and self.key_path.is_file() else None

    def _swap(self, staging):
        meta, extra = validate_candidate(staging, self.manager.current()['version'], self.active_key())
        write_approved(staging, meta, extra)
        self.manager.modify_candidate(lambda: swap_active(staging, self.active))
        return meta, extra

    def verify_uploaded(self, sid, data):
        if data != {}:
            return 400, {'error': 'invalid-action'}
        if not self.io_lock.acquire(blocking=False):
            return 409, {'error': 'busy'}
        try:
            meta, extra = self._swap(self.staging)
            return 200, {'version': meta['version'], 'id': meta['config'],
                         'signature': extra['signature']}
        except Conflict:
            return 409, {'error': 'conflict'}
        except CandidateError as exc:
            return 400, {'error': exc.code if exc.code in CODES else 'candidate-invalid'}
        finally:
            self.io_lock.release()

    def online_check(self, sid, data):
        if data != {}:
            return 400, {'error': 'invalid-action'}
        if not self.online:
            return 404, {}
        try:
            versions = online_releases(self.manager.current()['version'])
            return 200, {'versions': versions}
        except CandidateError as exc:
            return 503, {'error': exc.code if exc.code in CODES else 'network-failed'}

    def online_fetch(self, sid, data):
        if set(data) != {'version'} or not isinstance(data['version'], str) \
                or not re.fullmatch(VERSION, data['version']) or 'latest' in data['version'].lower():
            return 400, {'error': 'invalid-version'}
        if not self.online:
            return 404, {}
        if not self.io_lock.acquire(blocking=False):
            return 409, {'error': 'busy'}
        try:
            with self.lock:
                self.download = {'version': data['version']}
            reset_staging(self.staging)
            fetch_official(data['version'], self.staging, self.manager.current()['version'], self.active_key())
            meta, extra = self._swap(self.staging)
            return 200, {'version': meta['version'], 'id': meta['config'],
                         'signature': extra['signature']}
        except Conflict:
            return 409, {'error': 'conflict'}
        except CandidateError as exc:
            reset_staging(self.staging)
            return 400, {'error': exc.code if exc.code in CODES else 'download-failed'}
        finally:
            with self.lock:
                self.download = None
            self.io_lock.release()

    # -- streaming upload ----------------------------------------------
    def upload(self, sid, name, length, stream):
        if name not in UPLOAD_NAMES:
            return 400, {'error': 'file-not-allowed'}
        limit = UPLOAD_NAMES[name] or self.max_package
        if not isinstance(length, int) or length < 1 or length > limit:
            return 413 if isinstance(length, int) and length > limit else 400, {'error': 'too-large'}
        if not self.io_lock.acquire(blocking=False):
            return 409, {'error': 'busy'}
        try:
            if name == 'release.json':
                reset_staging(self.staging)
            else:
                self.staging.mkdir(mode=0o700, parents=True, exist_ok=True)
            target = self.staging / name
            temp = self.staging / (name + '.part')
            try:
                free = shutil.disk_usage(self.staging).free
            except OSError:
                free = None
            if free is not None and free < length + (256 << 20):
                return 507, {'error': 'insufficient-space'}
            remaining = length
            try:
                with temp.open('wb') as out:
                    while remaining:
                        block = stream.read(min(1 << 20, remaining))
                        if not block:
                            raise OSError('short upload')
                        out.write(block)
                        remaining -= len(block)
                    out.flush()
                    os.fsync(out.fileno())
                temp.replace(target)
            except OSError:
                temp.unlink(missing_ok=True)
                return 400, {'error': 'upload-failed'}
            return 201, {'stored': name, 'size': length}
        finally:
            self.io_lock.release()


def _allowed_host(config, headers):
    hosts = headers.get_all('Host') or []
    if len(hosts) != 1:
        return None
    value = hosts[0]
    if not value or any(ch in value for ch in '@/\\ \t\r\n'):
        return None
    try:
        parsed = urllib.parse.urlsplit('https://' + value)
        hostname, port = parsed.hostname, parsed.port or 443
    except ValueError:
        return None
    if hostname is None or hostname not in config['hosts'] or port != config['listen_port']:
        return None
    return value


def _peer_allowed(address):
    try:
        ip = ipaddress.ip_address(address)
    except ValueError:
        return False
    return bool(ip.is_private or ip.is_loopback)


def make_handler(app):
    class Handler(BaseHTTPRequestHandler):
        server_version = 'javsp-personal'
        sys_version = ''

        def log_message(self, format, *args):
            pass

        def send_error(self, code, message=None, explain=None):
            self.reply(code, {})

        def reply(self, code, data, cookie=None, mime=None):
            mime = mime or 'application/json'
            payload = data if isinstance(data, bytes) else json.dumps(data).encode()
            self.send_response(code)
            self.send_header('Cache-Control', 'no-store')
            self.send_header('Content-Type', mime + '; charset=utf-8')
            self.send_header('Content-Length', str(len(payload)))
            self.send_header('X-Content-Type-Options', 'nosniff')
            self.send_header('Referrer-Policy', 'no-referrer')
            self.send_header('X-Frame-Options', 'DENY')
            self.send_header('Content-Security-Policy',
                             "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; object-src 'none'")
            if cookie is not None:
                self.send_header('Set-Cookie', f'{COOKIE}={cookie}; Secure; HttpOnly; SameSite=Strict; Path=/'
                                 + ('' if cookie else '; Max-Age=0'))
            self.end_headers()
            if self.command != 'HEAD':
                self.wfile.write(payload)

        def drain(self):
            if self.headers.get('Transfer-Encoding'):
                self.close_connection = True
                return
            sizes = self.headers.get_all('Content-Length') or []
            if len(sizes) == 1 and sizes[0].isdigit():
                length = int(sizes[0])
                if 0 < length <= (1 << 20):
                    with suppress(OSError):
                        self.rfile.read(length)
                elif length > (1 << 20):
                    self.close_connection = True

        def request_meta(self):
            if not _peer_allowed(self.client_address[0]):
                return None, (403, {})
            host = _allowed_host(app.config, self.headers)
            if host is None:
                return None, (403, {})
            return host, None

        def read_json_body(self):
            if self.headers.get('Transfer-Encoding'):
                self.close_connection = True
                return None
            types = self.headers.get_all('Content-Type') or []
            sizes = self.headers.get_all('Content-Length') or []
            if len(sizes) != 1 or not sizes[0].isdigit():
                return None
            length = int(sizes[0])
            if not 0 < length <= MAX_JSON:
                if length > MAX_JSON:
                    self.close_connection = True
                return None
            try:
                raw = self.rfile.read(length)
            except OSError:
                return None
            if types != ['application/json']:
                return None
            try:
                data = parse(raw)
            except (ValueError, RecursionError):
                return None
            return data if isinstance(data, dict) else None

        def do_GET(self):
            try:
                host, failure = self.request_meta()
                if failure:
                    return self.reply(*failure)
                if self.path in ASSETS:
                    name, mime = ASSETS[self.path]
                    return self.reply(200, (STATIC / name).read_bytes(), mime=mime)
                if self.path != '/status':
                    return self.reply(404, {})
                sid, csrf = app.session(self.headers)
                if not sid:
                    return self.reply(401, {})
                view = app.status(sid)
                return self.reply(200, view | {'csrf': csrf})
            except Exception:
                self.reply(503, {})

        def do_POST(self):
            try:
                if self.path == '/upload':
                    host, failure = self.request_meta()
                    if failure:
                        self.drain()
                        return self.reply(*failure)
                    if not host or self.headers.get_all('Origin') != ['https://' + host]:
                        self.drain()
                        return self.reply(403, {})
                    return self.do_upload()
                data = self.read_json_body()
                host, failure = self.request_meta()
                if failure:
                    return self.reply(*failure)
                if not host or self.headers.get_all('Origin') != ['https://' + host]:
                    return self.reply(403, {})
                if self.path not in ('/login', '/logout', '/update', '/candidate/verify',
                                     '/online/check', '/online/fetch'):
                    return self.reply(404, {})
                if data is None:
                    return self.reply(400, {})
                if self.path == '/login':
                    if set(data) != {'secret'} or not isinstance(data['secret'], str):
                        return self.reply(400, {})
                    code, payload, sid = app.login(data['secret'])
                    return self.reply(code, payload, cookie=sid if sid else None)
                sid, csrf = app.session(self.headers)
                if not sid:
                    return self.reply(401, {})
                if not app.csrf_ok(csrf, self.headers):
                    return self.reply(403, {})
                if self.path == '/logout':
                    if data != {}:
                        return self.reply(400, {})
                    app.logout(sid)
                    return self.reply(200, {}, cookie='')
                if self.path == '/update':
                    code, payload = app.update(sid, data)
                elif self.path == '/candidate/verify':
                    code, payload = app.verify_uploaded(sid, data)
                elif self.path == '/online/check':
                    code, payload = app.online_check(sid, data)
                else:
                    code, payload = app.online_fetch(sid, data)
                return self.reply(code, payload)
            except Exception:
                self.reply(503, {})

        def do_upload(self):
            sid, csrf = app.session(self.headers)
            if not sid:
                self.drain()
                return self.reply(401, {})
            if not app.csrf_ok(csrf, self.headers):
                self.drain()
                return self.reply(403, {})
            if self.headers.get('Transfer-Encoding'):
                self.close_connection = True
                return self.reply(400, {})
            names = self.headers.get_all('X-File') or []
            types = self.headers.get_all('Content-Type') or []
            sizes = self.headers.get_all('Content-Length') or []
            if len(names) != 1 or types != ['application/octet-stream'] or len(sizes) != 1:
                self.drain()
                return self.reply(400, {})
            raw_size = sizes[0]
            if not raw_size.isdigit():
                return self.reply(400, {})
            length = int(raw_size)
            if names[0] not in UPLOAD_NAMES:
                self.drain()
                return self.reply(400, {'error': 'file-not-allowed'})
            code, payload = app.upload(sid, names[0], length, self.rfile)
            if code not in (200, 201):
                self.close_connection = True
            return self.reply(code, payload)
    return Handler


class Server(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True

    def get_request(self):
        conn, address = super().get_request()
        conn.settimeout(180)
        return conn, address

    def handle_error(self, request, client_address):
        pass


def load_settings(path=CONFIG / 'config.json'):
    try:
        return parse_config(Path(path).read_bytes())
    except Exception as exc:
        raise RuntimeError('invalid personal update configuration') from exc


def make_ssl_context(config):
    cert, key = Path(config['cert']), Path(config['key'])
    check(cert.is_file() and not cert.is_symlink() and key.is_file() and not key.is_symlink(), 'missing TLS files')
    try:
        mode = key.stat().st_mode
    except OSError as exc:
        raise ValueError('missing TLS files') from exc
    if os.name == 'posix':
        check(mode & 0o077 == 0, 'TLS key permissions')
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.minimum_version = ssl.TLSVersion.TLSv1_2
    context.load_cert_chain(str(cert), str(key))
    return context


def serve(config_dir=CONFIG, state_dir=STATE, candidate_dir=CANDIDATES):
    if sys.platform != 'linux' or os.geteuid() != 0:
        raise RuntimeError('Linux administrator required')
    config = load_settings(Path(config_dir) / 'config.json')
    check(config['enabled'] is True, 'update helper disabled')
    credential = read_admin(Path(config_dir) / 'admin.json')
    key_path = Path(config['release_key']) if config.get('release_key') and Path(config['release_key']).is_file() else None
    site = PersonalSite(Path(config_dir), Path(state_dir), Path(candidate_dir), key_path)
    manager = Manager(Path(state_dir), site)
    app = Application(manager, config, site, credential, config_dir, state_dir, candidate_dir)
    context = make_ssl_context(config)
    server = Server((config['listen_host'], config['listen_port']), make_handler(app))
    server.socket = context.wrap_socket(server.socket, server_side=True)
    try:
        server.serve_forever()
    finally:
        server.server_close()


def write_credential(config_dir, secret):
    check(isinstance(secret, str) and re.fullmatch(r'[!-~]{16,256}', secret) is not None, 'invalid secret')
    check(sys.platform != 'linux' or os.geteuid() == 0, 'Linux administrator required')
    config_dir = Path(config_dir)
    config_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
    save(config_dir / 'admin.json', verifier(secret))


def main(args):
    os.umask(0o077)
    if args in (['credential'], ['credential', '--stdin']):
        if args == ['credential']:
            check(sys.stdin.isatty(), 'interactive terminal required')
            secret = getpass.getpass('New personal update admin password (16+ chars): ')
            check(secret == getpass.getpass('Confirm: '), 'passwords differ')
        else:
            secret = sys.stdin.readline().strip()
        write_credential(CONFIG, secret)
        print('凭据已保存（仅哈希）。')
        return
    if len(args) == 2 and args[0] == 'reconcile':
        if sys.platform != 'linux' or os.geteuid() != 0:
            raise RuntimeError('Linux administrator required')
        config = load_settings(CONFIG / 'config.json')
        key_path = Path(config['release_key']) if config.get('release_key') and Path(config['release_key']).is_file() else None
        site = PersonalSite(CONFIG, STATE, CANDIDATES, key_path)
        Manager(STATE, site).reconcile(args[1])
        print('已按账本与现场记录复核，未改变 journal。')
        return
    check(args == ['serve'], 'expected credential, credential --stdin, reconcile TASK or serve')
    serve()


if __name__ == '__main__':
    try:
        main(sys.argv[1:])
    except Exception:
        sys.exit('Personal update helper unavailable: check Linux/root, configuration, credential, lock and ledger.')
