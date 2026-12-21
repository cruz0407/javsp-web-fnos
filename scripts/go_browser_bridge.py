#!/usr/bin/env python3
"""Loopback HTTP bridge that keeps Python as the manual-browser session owner.

The Go web/orchestration layer never drives Chromium itself: Go's
``sidecar.HTTPBrowserBackend`` talks to this process over 127.0.0.1 using the
frozen ``/internal/browser/*`` contract (fetch / result / sessions / cancel /
refresh / extend / scopes/close). The browser session itself still runs in
``javsp_web.browser_manager`` (Selenium + undetected-chromedriver, with Xvfb and
x11vnc owned by ``python -m javsp_web.browser_manager --desktop-supervisor``), so
the UC/stealth semantics and the noVNC desktop stay byte-for-byte the Python
implementation.

Token and scope model
---------------------
Go owns task capabilities (``JAVSP_MANUAL_BROWSER_TOKEN``) and all budget and
attempt accounting (``sidecar.ScopeManager``). A worker posts to Go's
``/api/manual-browser/internal/fetch``; Go validates the token and forwards it
here. Python's ``BrowserManager`` still requires a scope record per token, so
the bridge lazily registers one bridge scope per Go token with the 300 s
ceiling Go itself clamps to (the effective timeout Go passes is already
budget-limited). When Go closes a named scope it has already dropped that
scope's tokens; the bridge then probes each bridge token against Go's loopback
``/api/manual-browser/internal/result`` endpoint (403 = token invalid) and
closes the matching Python scopes. A background reaper does the same check
periodically so a Go restart cannot leave an orphan browser session behind.

Known contract gap (recorded in docs/reports/189-go-preview-image.md): Go's
``discovery.VerificationRegistry.scopeSession`` compares a session's ``scope``
field with its own ``discovery:<random>`` scope name, while Go only forwards
the per-task token here, so bridge sessions carry a token-derived ``go-<hash>``
scope label. Pass ``scope`` in the fetch payload (Go-side change) to close it.
"""
from __future__ import annotations

import contextlib
import hashlib
import http.client
import json
import os
import signal
import ssl
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, unquote, urlsplit

REPO_ROOT = Path(__file__).resolve().parent.parent
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from javsp_web.browser_manager import manager as browser_manager  # noqa: E402

SERVICE = 'javsp-browser-bridge'
MAX_BODY_BYTES = 1 << 20
BRIDGE_SCOPE_PREFIX = 'go-'
SCOPE_TTL_SECONDS = 24 * 60 * 60
SCOPE_MANUAL_TIMEOUT = 300
REAP_INTERVAL_SECONDS = 30.0
DEFAULT_PORT = 8095
DEFAULT_HOST = '127.0.0.1'
PROBE_JOB_ID = '__bridge_probe__'
PARENT_CHECK_SECONDS = 1.0


def _bridge_port() -> int:
    raw = (os.environ.get('JAVSP_BROWSER_BRIDGE_PORT') or '').strip()
    try:
        port = int(raw) if raw else DEFAULT_PORT
    except ValueError:
        port = DEFAULT_PORT
    return port if 1 <= port <= 65535 else DEFAULT_PORT


def _coerce_port(value) -> int:
    try:
        port = int(value)
    except (TypeError, ValueError):
        return 0
    return port if 1 <= port <= 65535 else 0


def _bridge_scope_label(token: str) -> str:
    """Stable, non-secret scope label for one Go capability token."""
    return BRIDGE_SCOPE_PREFIX + hashlib.sha256(token.encode('utf-8')).hexdigest()[:16]


# Tokens whose Python scope record this bridge created. The reaper iterates
# this set instead of scanning label prefixes, so a Go-provided scope name
# (for example "discovery:<random>") stays reapable after a Go restart.
_BRIDGE_TOKENS: set[str] = set()


def _normalized_scope(scope) -> str:
    """A caller-supplied scope name, or '' when absent or not a plain label."""
    text = str(scope or '').strip()
    if not text or len(text) > 200 or any(ord(ch) < 0x20 for ch in text):
        return ''
    return text


def ensure_scope(token: str, scope: str = '') -> None:
    """Register the Go-validated capability as a Python scope record once.

    Go already enforces the real manual timeout (30..300) and the attempt
    budget; this record only lets ``BrowserManager.start/result`` accept the
    token. The 300 s ceiling matches Go's own clamp so Python never tightens a
    budget Go already granted. When Go sends the scope name that owns the job
    (discovery verification sends ``discovery:<random>``), the record carries
    it so the session's public ``scope`` field matches the registry record;
    the legacy token-derived ``go-<hash>`` label stays the fallback.
    """
    token = (token or '').strip()
    if not token:
        raise ValueError('人工验证任务令牌已失效')
    label = _normalized_scope(scope) or _bridge_scope_label(token)
    now = time.monotonic()
    with browser_manager.lock:
        _BRIDGE_TOKENS.add(token)
        record = browser_manager.scopes.get(token)
        if record is not None and record.get('expires', 0) > now:
            return
        browser_manager.scopes[token] = {
            'scope': label,
            'deadline': None,
            'expires': now + SCOPE_TTL_SECONDS,
            'manual_timeout': SCOPE_MANUAL_TIMEOUT,
            'attempts': 0,
            'max_attempts': 2,
        }


def _go_probe_target():
    """(scheme, port, path) of Go's internal result endpoint, or None.

    Mirrors ``entry_tls.internal_scheme``: single TLS keeps HTTPS on the main
    port; dual HTTP+TLS and plain HTTP use HTTP on the main port.
    """
    port = _coerce_port((os.environ.get('JAVSP_WEB_PORT') or '').strip())
    if not port:
        return None
    cert = (os.environ.get('JAVSP_WEB_TLS_CERTFILE') or '').strip()
    tls_port = (os.environ.get('JAVSP_WEB_TLS_PORT') or '').strip()
    scheme = 'https' if cert and not tls_port else 'http'
    path = f'/api/manual-browser/internal/result/{PROBE_JOB_ID}'
    return scheme, port, path


def _token_live_in_go(token: str):
    """Return True/False from Go's token check, None when Go cannot be asked.

    Go's internal result handler validates ``X-Javsp-Browser-Token`` before
    looking up the job: an invalid token is 403, a valid token with the probe
    job id is 404. The route guard only admits loopback callers, and the bridge
    is loopback. When Go is unreachable (starting/stopped) the answer is None
    and the caller leaves scopes alone: the browser session still ends at its
    own budget deadline, so an unknown answer can never cancel another scope.
    """
    target = _go_probe_target()
    if target is None:
        return None
    scheme, port, path = target
    connection = None
    try:
        if scheme == 'https':
            # Single-TLS deployments may use a self-signed certificate; an
            # unverifiable handshake answers None (safe: no scope is closed).
            connection = http.client.HTTPSConnection(
                '127.0.0.1', port, timeout=2, context=ssl.create_default_context())
        else:
            connection = http.client.HTTPConnection('127.0.0.1', port, timeout=2)
        connection.request('GET', path, headers={'X-Javsp-Browser-Token': token})
        response = connection.getresponse()
        response.read()
        return response.status != 403
    except (OSError, ValueError, http.client.HTTPException, ssl.SSLError):
        return None
    finally:
        if connection is not None:
            with contextlib.suppress(OSError):
                connection.close()


def _bridge_scope_records():
    with browser_manager.lock:
        records = []
        for token in list(_BRIDGE_TOKENS):
            record = browser_manager.scopes.get(token)
            if record is None:
                _BRIDGE_TOKENS.discard(token)
                continue
            records.append((token, str(record.get('scope') or '')))
        # Legacy bridge-process scopes registered before this set existed.
        for token, record in browser_manager.scopes.items():
            if token in _BRIDGE_TOKENS:
                continue
            label = str(record.get('scope') or '')
            if label.startswith(BRIDGE_SCOPE_PREFIX):
                records.append((token, label))
        return records


def close_scope(scope: str = '') -> None:
    """Close Python sessions for the Go scope that was just invalidated.

    Go's ``ScopeManager.CloseScope`` drops its tokens first and then sends its
    own scope name; the bridge only ever saw tokens, so it asks Go which bridge
    tokens are now invalid and closes exactly those Python scopes. Exact-name
    scopes (if a future wiring ever uses them) are closed by name first. When
    no Go port is configured (standalone runs) only a single bridge scope is
    closed, to avoid dropping another live scope blind.
    """
    if scope:
        browser_manager.close_scope(scope)
    records = _bridge_scope_records()
    if not records:
        return
    probe_available = _go_probe_target() is not None
    for token, label in records:
        live = _token_live_in_go(token) if probe_available else None
        if live is False or (live is None and not probe_available and len(records) == 1):
            browser_manager.close_scope(label)


def _reaper(stop_event: threading.Event) -> None:
    while not stop_event.wait(REAP_INTERVAL_SECONDS):
        try:
            close_scope('')
        except Exception as exc:  # noqa: BLE001 - a reaper must keep running
            print(f'go_browser_bridge: reaper 异常: {exc}', file=sys.stderr, flush=True)


def _pid_alive(pid: int) -> bool:
    if pid <= 0:
        return False
    if pid == os.getpid():
        return True
    if os.name == 'nt':
        import ctypes
        kernel32 = ctypes.windll.kernel32
        handle = kernel32.OpenProcess(0x1000, False, int(pid))
        if not handle:
            return False
        try:
            code = ctypes.c_ulong()
            if not kernel32.GetExitCodeProcess(handle, ctypes.byref(code)):
                return False
            return code.value == 259
        finally:
            kernel32.CloseHandle(handle)
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    except OSError:
        return False
    return True


def _parent_watch(parent_pid: int, stop_event: threading.Event,
                  stop_server) -> None:
    """Exit when the launcher that spawned this bridge is gone.

    The launcher owns the bridge lifetime; without this probe a hard-killed
    launcher would leave a resident Python bridge (and an idle cost) behind.
    ``JAVSP_PARENT_PID`` is only set by the on-demand launcher, so a manually
    started bridge keeps its original behaviour.
    """
    while not stop_event.wait(PARENT_CHECK_SECONDS):
        if os.getppid() != parent_pid or not _pid_alive(parent_pid):
            print('go_browser_bridge: 父进程已退出，桥接退出', file=sys.stderr, flush=True)
            stop_event.set()
            threading.Thread(target=stop_server, daemon=True).start()
            return


def _coerce_timeout(value) -> float:
    if isinstance(value, bool):
        return 180.0
    if isinstance(value, (int, float)):
        return float(value)
    if isinstance(value, str):
        with contextlib.suppress(ValueError):
            return float(value)
    return 180.0


class BridgeHandler(BaseHTTPRequestHandler):
    server_version = 'JavSPBrowserBridge/1'

    # -- plumbing -----------------------------------------------------------
    def log_message(self, format, *args):  # noqa: A002 - base class parameter name
        if os.environ.get('JAVSP_BROWSER_BRIDGE_VERBOSE') == '1':
            print(f'go_browser_bridge: {self.address_string()} {format % args}',
                  file=sys.stderr, flush=True)

    def _loopback(self) -> bool:
        host = self.client_address[0] if self.client_address else ''
        return host in ('127.0.0.1', '::1', '::ffff:127.0.0.1')

    def _send_json(self, status: int, payload) -> None:
        data = json.dumps(payload, ensure_ascii=False).encode('utf-8')
        self.send_response(status)
        self.send_header('Content-Type', 'application/json; charset=utf-8')
        self.send_header('Cache-Control', 'no-store')
        self.send_header('Content-Length', str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def _error(self, status: int, detail: str) -> None:
        self._send_json(status, {'detail': detail})

    def _body_json(self) -> dict:
        try:
            length = int(self.headers.get('Content-Length') or '0')
        except ValueError:
            length = 0
        if length < 0 or length > MAX_BODY_BYTES:
            raise ValueError('请求内容过大')
        raw = self.rfile.read(length) if length else b''
        try:
            body = json.loads(raw.decode('utf-8')) if raw else {}
        except (UnicodeDecodeError, json.JSONDecodeError):
            raise ValueError('请求内容格式无效') from None
        if not isinstance(body, dict):
            raise ValueError('请求内容格式无效')
        return body

    # -- routes -------------------------------------------------------------
    def do_GET(self):
        self._dispatch('GET')

    def do_POST(self):
        self._dispatch('POST')

    def do_DELETE(self):
        self._dispatch('DELETE')

    def _dispatch(self, method: str):
        if not self._loopback():
            self._error(403, '人工验证内部接口仅供本机任务调用')
            return
        parsed = urlsplit(self.path)
        path = parsed.path.rstrip('/') or '/'
        query = parse_qs(parsed.query)
        try:
            if method == 'GET' and path == '/health':
                self._send_json(200, {
                    'status': 'ok',
                    'service': SERVICE,
                    'sessions': len(browser_manager.status()),
                })
                return
            if method == 'POST' and path == '/internal/browser/fetch':
                self._fetch()
                return
            if method == 'GET' and path.startswith('/internal/browser/result/'):
                job_id = unquote(path[len('/internal/browser/result/'):])
                token = (query.get('token') or [''])[0]
                self._result(token, job_id)
                return
            if method == 'GET' and path == '/internal/browser/sessions':
                self._send_json(200, {'sessions': browser_manager.status()})
                return
            if method == 'POST' and path == '/internal/browser/scopes/close':
                body = self._body_json()
                close_scope(str(body.get('scope') or ''))
                self._send_json(200, {'ok': True})
                return
            prefix = '/internal/browser/sessions/'
            if path.startswith(prefix):
                rest = path[len(prefix):]
                action = ''
                if rest.endswith('/refresh'):
                    action, rest = 'refresh', rest[:-len('/refresh')]
                elif rest.endswith('/extend'):
                    action, rest = 'extend', rest[:-len('/extend')]
                session_id = unquote(rest)
                if method == 'DELETE' and not action and session_id:
                    ok = bool(browser_manager.cancel(session_id))
                    self._send_json(200, {'ok': ok})
                    return
                if method == 'POST' and action and session_id:
                    self._session_action(session_id, action)
                    return
            self._error(404, 'not found')
        except ValueError as exc:
            self._error(400, str(exc))
        except Exception as exc:  # noqa: BLE001 - never leak a traceback to Go
            print(f'go_browser_bridge: {method} {path} 内部错误: {exc!r}',
                  file=sys.stderr, flush=True)
            self._error(500, '人工验证浏览器桥内部错误')

    def _fetch(self):
        body = self._body_json()
        token = str(body.get('token') or '')
        url = str(body.get('url') or '')
        timeout = _coerce_timeout(body.get('timeout'))
        raw_cookies = body.get('cookies')
        cookies = raw_cookies if isinstance(raw_cookies, dict) else {}
        proxy = str(body.get('proxy') or '')
        scope = str(body.get('scope') or '')
        try:
            ensure_scope(token, scope)
            reply = browser_manager.start(token, url, timeout, cookies, proxy)
        except ValueError as exc:
            self._error(400, str(exc))
            return
        job_id = str((reply or {}).get('job_id') or '')
        if not job_id:
            self._error(500, '人工验证服务未返回请求编号')
            return
        self._send_json(200, {'job_id': job_id})

    def _result(self, token: str, job_id: str):
        try:
            state = browser_manager.result(token, job_id)
        except ValueError as exc:
            self._error(404, str(exc))
            return
        self._send_json(200, state)

    def _session_action(self, session_id: str, action: str):
        try:
            session = browser_manager.refresh(session_id) if action == 'refresh' \
                else browser_manager.extend(session_id)
        except ValueError as exc:
            self._error(409, str(exc))
            return
        # Go decodes the response straight into its session map and turns a
        # null/empty value into the frozen "验证会话已结束或不可操作" reply.
        self._send_json(200, session if session else None)


def make_server(host: str = DEFAULT_HOST, port: int | None = None) -> ThreadingHTTPServer:
    port = _bridge_port() if port is None else port
    server = ThreadingHTTPServer((host, port), BridgeHandler)
    server.daemon_threads = True
    return server


def _http_json(host: str, port: int, method: str, path: str, payload=None,
               timeout: float = 5.0):
    body = None
    headers = {}
    if payload is not None:
        body = json.dumps(payload, ensure_ascii=False).encode('utf-8')
        headers['Content-Type'] = 'application/json'
    connection = http.client.HTTPConnection(host, port, timeout=timeout)
    try:
        connection.request(method, path, body=body, headers=headers)
        response = connection.getresponse()
        raw = response.read()
        try:
            decoded = json.loads(raw.decode('utf-8')) if raw else None
        except (UnicodeDecodeError, json.JSONDecodeError):
            decoded = None
        return response.status, decoded
    finally:
        connection.close()


def _probe(target: str) -> int:
    """Probe one bridge /health endpoint: `--probe HOST:PORT` (exit 0 = ok)."""
    host, sep, port_text = target.rpartition(':')
    if not sep:
        host, port_text = '127.0.0.1', host
    port = _coerce_port(port_text)
    if not host or not port:
        print(f'go_browser_bridge: 无效的探测目标 {target!r}', file=sys.stderr)
        return 2
    try:
        status, payload = _http_json(host, port, 'GET', '/health', timeout=3.0)
    except (OSError, http.client.HTTPException) as exc:
        print(f'go_browser_bridge: probe {target} 失败: {exc}', file=sys.stderr)
        return 1
    if status == 200 and isinstance(payload, dict) and payload.get('status') == 'ok':
        print(json.dumps(payload, ensure_ascii=False))
        return 0
    print(f'go_browser_bridge: probe {target} 异常 {status} {payload!r}',
          file=sys.stderr)
    return 1


def _self_test() -> int:
    """Validate the HTTP contract without Chromium or a Go process."""
    server = make_server('127.0.0.1', 0)
    port = _coerce_port(server.server_address[1])
    if not port:
        server.server_close()
        print('self-test: 无法获得监听端口', file=sys.stderr)
        return 1
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        status, health = _http_json('127.0.0.1', port, 'GET', '/health')
        if (status != 200 or not isinstance(health, dict)
                or health.get('status') != 'ok' or health.get('service') != SERVICE):
            print(f'self-test: unexpected /health {status} {health!r}', file=sys.stderr)
            return 1
        status, sessions = _http_json(
            '127.0.0.1', port, 'GET', '/internal/browser/sessions')
        if (status != 200 or not isinstance(sessions, dict)
                or sessions.get('sessions') != []):
            print(f'self-test: unexpected sessions {status} {sessions!r}', file=sys.stderr)
            return 1
        status, closed = _http_json(
            '127.0.0.1', port, 'POST', '/internal/browser/scopes/close',
            {'scope': 'bridge-self-test'})
        if status != 200 or not isinstance(closed, dict) or closed.get('ok') is not True:
            print(f'self-test: unexpected scopes/close {status} {closed!r}', file=sys.stderr)
            return 1
        status, _ = _http_json(
            '127.0.0.1', port, 'GET', '/internal/browser/result/missing?token=none')
        if status != 404:
            print(f'self-test: missing job returned {status}, want 404', file=sys.stderr)
            return 1
        print('go_browser_bridge self-test ok')
        return 0
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=5)


def _parse_options(argv):
    """Extract ``--port N`` / ``--parent-pid N``; return (port, parent, rest).

    ``--port`` lets the on-demand launcher bind the bridge on a private
    loopback port (the frozen 8095 port stays owned by the gateway); ``0``
    asks the kernel for a free port. Absent options keep the original
    environment-driven behaviour byte-for-byte.
    """
    port = None
    parent = None
    rest = []
    index = 0
    while index < len(argv):
        item = argv[index]
        if item == '--port' and index + 1 < len(argv):
            raw = argv[index + 1]
            try:
                value = int(raw)
            except (TypeError, ValueError):
                raise ValueError(f'无效端口 {raw!r}') from None
            if not 0 <= value <= 65535:
                raise ValueError(f'无效端口 {raw!r}')
            port = value
            index += 2
            continue
        if item == '--parent-pid' and index + 1 < len(argv):
            raw = argv[index + 1]
            try:
                parent = int(raw)
            except (TypeError, ValueError):
                raise ValueError(f'无效父进程号 {raw!r}') from None
            index += 2
            continue
        rest.append(item)
        index += 1
    if parent is None:
        raw = (os.environ.get('JAVSP_PARENT_PID') or '').strip()
        if raw:
            try:
                parent = int(raw)
            except ValueError:
                parent = None
    return port, parent, rest


def main(argv=None) -> int:
    argv = list(sys.argv[1:] if argv is None else argv)
    if '--self-test' in argv:
        return _self_test()
    if len(argv) >= 2 and argv[0] == '--probe':
        return _probe(argv[1])
    try:
        explicit_port, parent_pid, _rest = _parse_options(argv)
    except ValueError as exc:
        print(f'go_browser_bridge: {exc}', file=sys.stderr)
        return 2

    host = (os.environ.get('JAVSP_BROWSER_BRIDGE_HOST') or DEFAULT_HOST).strip() or DEFAULT_HOST
    if host not in ('127.0.0.1', '::1', 'localhost'):
        print(f'go_browser_bridge: bridge 仅允许本机回环地址，拒绝 {host!r}', file=sys.stderr)
        return 2
    port = _bridge_port() if explicit_port is None else explicit_port
    bind_host = '127.0.0.1' if host == 'localhost' else host
    server = make_server(bind_host, port)
    actual_port = _coerce_port(server.server_address[1])
    stop_event = threading.Event()

    def request_stop(signum, frame):  # noqa: ARG001 - signal handler signature
        stop_event.set()
        threading.Thread(target=server.shutdown, daemon=True).start()

    signal.signal(signal.SIGTERM, request_stop)
    signal.signal(signal.SIGINT, request_stop)
    threading.Thread(target=_reaper, args=(stop_event,), daemon=True).start()
    if parent_pid and parent_pid > 0:
        threading.Thread(target=_parent_watch,
                         args=(parent_pid, stop_event, server.shutdown),
                         daemon=True).start()
    print(f'go_browser_bridge: listening on http://127.0.0.1:{actual_port} '
          f'(desktop={os.environ.get("DISPLAY", ":99")})', file=sys.stderr, flush=True)
    try:
        server.serve_forever(poll_interval=0.2)
    finally:
        stop_event.set()
        server.server_close()
        with contextlib.suppress(Exception):
            browser_manager.shutdown()
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
