"""HTTPS proxy backend for the single-site update console. No TCP listener."""
import getpass
import hashlib
import json
import os
import re
import secrets
import socket
import socketserver
import sys
import time
from http.server import BaseHTTPRequestHandler
from pathlib import Path

from fnos_cutover import check, save
from update_host import Conflict, Manager, Site, exclusive, initialize

CONFIG = Path('/etc/javsp-update')
STATE = Path('/var/lib/javsp-update')
STATIC = Path(__file__).with_name('console')
ASSETS = {'/': ('index.html', 'text/html'), '/app.js': ('app.js', 'text/javascript'), '/app.css': ('app.css', 'text/css')}
COOKIE = '__Host-javsp-update'


def verifier(secret, salt=None):
    salt = salt or secrets.token_hex(16)
    digest = hashlib.scrypt(secret.encode(), salt=bytes.fromhex(salt), n=32768, r=8, p=1, maxmem=64 << 20)
    return {'salt': salt, 'digest': digest.hex()}


class Application:
    """The IPC server serializes requests; only the cutover worker runs concurrently."""
    def __init__(self, manager, origin, credential, minutes):
        check(re.fullmatch(r'https://[a-z0-9.-]+(?::[0-9]{1,5})?', origin), 'HTTPS origin required')
        check(type(minutes) is int and 1 <= minutes <= 1440, 'estimate')
        self.manager = manager
        self.origin = origin
        self.credential = credential
        self.minutes = minutes
        self.failures = []
        self.sessions = {}

    def login(self, secret):
        now = time.monotonic()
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

    def dispatch(self, path, headers, data):
        if path == '/login':
            if set(data) != {'secret'} or not isinstance(data['secret'], str):
                return 400, {}, None
            return self.login(data['secret'])
        cookies = [s.strip().partition('=')[2] for s in headers.get('Cookie', '').split(';')
                   if s.strip().startswith(COOKIE + '=')]
        sid = cookies[0] if len(cookies) == 1 else ''
        csrf, expires = self.sessions.get(sid, ('', 0))
        if time.monotonic() >= expires:
            return 401, {}, None
        if path == '/status':
            return 200, self.manager.status(sid) | {'csrf': csrf, 'minutes': self.minutes}, None
        if not secrets.compare_digest(csrf.encode(), headers.get('X-CSRF', '').encode()):
            return 403, {}, None
        if path == '/logout' and not data:
            del self.sessions[sid]
            return 200, {}, ''
        if (path == '/update' and set(data) == {'ticket'} and isinstance(data['ticket'], str)
                and re.fullmatch('[a-f0-9]{64}', data['ticket'])):
            return 202, {'id': self.manager.submit(data['ticket'], sid)}, None
        return 400, {}, None


def unique(pairs):
    check(len(dict(pairs)) == len(pairs), 'duplicate field')
    return dict(pairs)


def handler(app):
    class Console(BaseHTTPRequestHandler):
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
            self.send_header('Content-Security-Policy', "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; object-src 'none'")
            if cookie is not None:
                self.send_header('Set-Cookie', f'{COOKIE}={cookie}; Secure; HttpOnly; SameSite=Strict; Path=/'
                                 + ('' if cookie else '; Max-Age=0'))
            self.end_headers()
            self.wfile.write(payload)

        def request_data(self):
            headers = self.headers
            if headers.get_all('Host') != [app.origin[8:]]:
                return 403, {}
            if self.command == 'GET':
                if self.path in ASSETS:
                    name, mime = ASSETS[self.path]
                    return 200, (STATIC / name).read_bytes(), None, mime
                if self.path != '/status':
                    return 404, {}
                return app.dispatch(self.path, headers, {})
            if self.path not in ('/login', '/update', '/logout'):
                return 404, {}
            if headers.get_all('Origin') != [app.origin]:
                return 403, {}
            sizes = headers.get_all('Content-Length', [])
            if ('Transfer-Encoding' in headers or headers.get_all('Content-Type') != ['application/json']
                    or len(sizes) != 1 or not sizes[0].isdigit() or not 1 <= int(sizes[0]) <= 1024):
                return 400, {}
            try:
                data = json.loads(self.rfile.read(int(sizes[0])), object_pairs_hook=unique)
                check(isinstance(data, dict), 'object required')
            except (ValueError, RecursionError):
                return 400, {}
            return app.dispatch(self.path, headers, data)

        def do_GET(self):
            try:
                response = self.request_data()
            except Conflict:
                response = 409, {}
            except Exception:
                response = 503, {}
            self.reply(*response)

        do_POST = do_GET

    return Console


class Backend(socketserver.TCPServer):
    def get_request(self):
        conn, _ = self.socket.accept()
        conn.settimeout(10)
        return conn, ('localhost', 0)

    def handle_error(self, request, client_address):
        # Never log HTTP headers, body, exception messages or host output.
        pass


def settings(name):
    try:
        return json.loads((CONFIG / name).read_bytes(), object_pairs_hook=unique)
    except (ValueError, OSError) as exc:
        raise RuntimeError('invalid management settings') from exc


def main(args):
    os.umask(0o077)
    if sys.platform != 'linux' or os.geteuid() != 0:
        raise RuntimeError('Linux administrator required')
    with exclusive(STATE):
        if args == ['credential']:
            check(sys.stdin.isatty(), 'interactive terminal required')
            secret = getpass.getpass('New independent random admin secret (64 hex): ')
            check(re.fullmatch('[0-9a-f]{64}', secret) and secret == getpass.getpass('Confirm: '), 'invalid secret')
            save(CONFIG / 'admin.json', verifier(secret))
            return
        if len(args) == 3 and args[0] == 'init':
            initialize(STATE, args[1], args[2])
            return
        if len(args) == 2 and args[0] == 'reconcile':
            Manager(STATE, Site(CONFIG, STATE)).reconcile(args[1])
            return
        check(args == ['serve'], 'expected credential, init VERSION ID, reconcile TASK or serve')
        config = settings('manager.json')
        check(config['enabled'] is True, 'management disabled')
        check(os.getenv('LISTEN_PID') == str(os.getpid()) and os.getenv('LISTEN_FDS') == '1', 'socket activation required')
        listener = socket.socket(fileno=3)
        check(listener.family == socket.AF_UNIX, 'only local IPC allowed')
        manager = Manager(STATE, Site(CONFIG, STATE))
        app = Application(manager, config['origin'], settings('admin.json'), config['minutes'])
        with Backend(('localhost', 0), handler(app), bind_and_activate=False) as server:
            server.socket.close()
            server.socket = listener
            server.serve_forever()


if __name__ == '__main__':
    try:
        main(sys.argv[1:])
    except Exception:
        sys.exit('Update management unavailable: check local mode, configuration, credentials, lock and ledger.')
