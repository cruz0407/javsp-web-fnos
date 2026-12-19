"""On-demand sidecar gateway lifecycle (item 212).

The gateway owns the frozen bridge HTTP contract (``JAVSP_BROWSER_BRIDGE_PORT``)
and, with ``JAVSP_DESKTOP_LAZY=1``, the desktop control contract
(``JAVSP_XDESKTOP_CONTROL``).  These tests drive the real gateway script with
fake bridge/supervisor children on loopback TCP (the gateway's
``JAVSP_SIDECAR_TEST_TRANSPORT=1`` test seam, since Windows Python has no
AF_UNIX) and pin the paths from the plan:

* nobody using it: probes never wake a child, an idle bridge stops again,
* in session: a live session is visible through the gateway and blocks the
  idle sweep, a desktop lease blocks the desktop idle sweep,
* first use / crash: concurrent callers share one start, a cold fetch returns
  a synthetic job id immediately (worker POST budget is 5 s) and maps the
  result poll to the bridge, a dead child is cleaned up and the next request
  starts a new generation,
* hard kill: a hard-killed gateway leaves no orphan, the next fetch recovers
  on a replacement gateway and a competing instance stands down,
* container exit: no orphan bridge or supervisor survives,
* Dockerfile.go / entrypoint / HEALTHCHECK reference the real paths.

The resident-mode switch (``JAVSP_BRIDGE_LAZY=0``, the default) keeps the
original entrypoint path in ``tests/test_go_desktop_entrypoint.py``.
"""
from __future__ import annotations

import contextlib
import http.client
import json
import os
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parent.parent
GATEWAY = ROOT / 'scripts' / 'go_sidecar_gateway.py'
BRIDGE = ROOT / 'scripts' / 'go_browser_bridge.py'

FAKE_BRIDGE = r'''
import json, os, signal, sys, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

state = Path(os.environ['FAKE_STATE'])
argv = sys.argv[1:]
port = int(argv[argv.index('--port') + 1])
job_seq = {'n': 0}
job_lock = threading.Lock()

def log(name, text):
    with open(state / name, 'a', encoding='utf-8') as handle:
        handle.write(text + '\n')

def pid_alive(pid):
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
    except OSError:
        return False
    return True

pid = os.getpid()
(state / 'bridge.pid').write_text(str(pid), encoding='utf-8')
(state / 'bridge.port').write_text(str(port), encoding='utf-8')
log('bridge_spawns.log', str(pid))
delay = state / 'bridge_startup_delay'
if delay.exists():
    time.sleep(float(delay.read_text(encoding='utf-8').strip() or '0'))
if (state / 'bridge_exit_on_start').exists():
    log('bridge_events.log', 'exit-on-start')
    raise SystemExit(3)

def sessions():
    path = state / 'sessions.json'
    if not path.exists():
        return []
    try:
        return json.loads(path.read_text(encoding='utf-8') or '[]')
    except ValueError:
        return []

def known_jobs():
    path = state / 'bridge_jobs.log'
    if not path.exists():
        return set()
    return set(path.read_text(encoding='utf-8').split())

stop = threading.Event()

class Handler(BaseHTTPRequestHandler):
    def _json(self, status, payload):
        data = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        if (state / 'bridge_never_ready').exists() and self.path == '/health':
            self._json(503, {'detail': 'not ready'})
            return
        if self.path == '/health':
            self._json(200, {'status': 'ok', 'service': 'javsp-browser-bridge',
                             'sessions': len(sessions())})
        elif self.path == '/internal/browser/sessions':
            self._json(200, {'sessions': sessions()})
        elif self.path.startswith('/internal/browser/result/'):
            log('bridge_calls.log', 'result ' + self.path)
            job_id = self.path[len('/internal/browser/result/'):].split('?', 1)[0]
            if job_id not in known_jobs():
                self._json(404, {'detail': '人工验证请求不存在、已过期或任务不匹配'})
                return
            payload = state / 'result_payload.json'
            if payload.exists():
                self._json(200, json.loads(payload.read_text(encoding='utf-8')))
            else:
                self._json(200, {'state': 'pending'})
        else:
            self._json(404, {'detail': 'not found'})

    def do_POST(self):
        length = int(self.headers.get('Content-Length') or '0')
        body = self.rfile.read(length) if length else b''
        if self.path == '/internal/browser/fetch':
            log('bridge_calls.log', 'fetch ' + body.decode('utf-8', 'replace'))
            (state / 'last_fetch.json').write_bytes(body or b'{}')
            with job_lock:
                job_seq['n'] += 1
                job_id = 'job-%d-%d' % (pid, job_seq['n'])
                log('bridge_jobs.log', job_id)
            self._json(200, {'job_id': job_id})
        elif self.path == '/internal/browser/scopes/close':
            log('bridge_calls.log', 'scopes/close')
            self._json(200, {'ok': True})
        elif self.path.startswith('/internal/browser/sessions/') and (
                self.path.endswith('/refresh') or self.path.endswith('/extend')):
            log('bridge_calls.log', 'session-action ' + self.path)
            self._json(200, {'id': 'session'})
        else:
            self._json(404, {'detail': 'not found'})

    def do_DELETE(self):
        log('bridge_calls.log', 'cancel ' + self.path)
        self._json(200, {'ok': True})

    def log_message(self, *args):
        pass

server = ThreadingHTTPServer(('127.0.0.1', port), Handler)

def stop_now(*args):
    stop.set()
    threading.Thread(target=server.shutdown, daemon=True).start()

signal.signal(signal.SIGTERM, stop_now)
signal.signal(signal.SIGINT, stop_now)

def watch_parent():
    raw = (os.environ.get('JAVSP_PARENT_PID') or '0').strip() or '0'
    parent = int(raw)
    if parent <= 0:
        return
    while not stop.wait(0.1):
        if os.getppid() != parent or not pid_alive(parent):
            log('bridge_events.log', 'orphan-exit')
            stop_now()
            return

threading.Thread(target=watch_parent, daemon=True).start()
log('bridge_events.log', 'listening')
try:
    server.serve_forever(poll_interval=0.05)
finally:
    log('bridge_events.log', 'exit')
    server.server_close()
'''

FAKE_SUPERVISOR = r'''
import json, os, signal, socket, sys, threading, time
from pathlib import Path

state = Path(os.environ['FAKE_STATE'])
control = os.environ['JAVSP_XDESKTOP_CONTROL']
assert control.startswith('tcp://'), control
host, _, port_text = control[len('tcp://'):].rpartition(':')
port = int(port_text)

def log(name, text):
    with open(state / name, 'a', encoding='utf-8') as handle:
        handle.write(text + '\n')

def pid_alive(pid):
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
    except OSError:
        return False
    return True

pid = os.getpid()
(state / 'supervisor.pid').write_text(str(pid), encoding='utf-8')
log('supervisor_spawns.log', str(pid))
if (state / 'supervisor_exit_on_start').exists():
    log('supervisor_events.log', 'exit-on-start')
    raise SystemExit(4)

stop = threading.Event()
lease = {'owner': None}
lock = threading.Lock()
server = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
server.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
server.bind((host or '127.0.0.1', port))
server.listen(16)
server.settimeout(0.2)

def display_ready():
    return not (state / 'display_not_ready').exists()

def status_payload():
    with lock:
        owner = lease['owner']
    return {
        'display': os.environ.get('DISPLAY', ':99'),
        'display_running': display_ready(),
        'vnc_started': (state / 'vnc_started').exists(),
        'browser_lease_owner': owner,
    }

def reply(connection, text):
    try:
        connection.sendall(text.encode('utf-8') + b'\n')
    except OSError:
        pass

def serve_connection(connection):
    with connection:
        try:
            connection.settimeout(5.0)
            buffer = b''
            while b'\n' not in buffer:
                chunk = connection.recv(256)
                if not chunk:
                    return
                buffer += chunk
            line = buffer.split(b'\n', 1)[0].decode('utf-8', 'replace').strip()
            if not line:
                return
            parts = line.split(' ', 1)
            command = parts[0]
            if command == 'status':
                reply(connection, json.dumps(status_payload()))
            elif command == 'vnc-start':
                log('supervisor_events.log', 'vnc-start')
                (state / 'vnc_started').write_text('1', encoding='utf-8')
                reply(connection, 'ok')
            elif command == 'browser-acquire':
                owner = parts[1].strip() if len(parts) > 1 else ''
                with lock:
                    if lease['owner'] is not None:
                        reply(connection, 'error desktop busy')
                        return
                    lease['owner'] = owner
                log('supervisor_events.log', 'acquire ' + owner)
                reply(connection, 'ok')
                connection.settimeout(None)
                try:
                    while True:
                        data = connection.recv(256)
                        if not data:
                            break
                        message = data.decode('utf-8', 'replace').strip()
                        if message == 'browser-release':
                            reply(connection, 'ok')
                            break
                        reply(connection, 'error unknown command')
                except OSError:
                    pass
                finally:
                    with lock:
                        if lease['owner'] == owner:
                            lease['owner'] = None
                    log('supervisor_events.log', 'release ' + owner)
            elif command == 'browser-release':
                with lock:
                    lease['owner'] = None
                reply(connection, 'ok')
            else:
                reply(connection, 'error unknown command')
        except OSError:
            pass

def watch_parent():
    raw = (os.environ.get('JAVSP_PARENT_PID') or '0').strip() or '0'
    parent = int(raw)
    if parent <= 0:
        return
    while not stop.wait(0.1):
        if os.getppid() != parent or not pid_alive(parent):
            log('supervisor_events.log', 'orphan-exit')
            stop.set()
            return

def request_stop(*args):
    stop.set()

signal.signal(signal.SIGTERM, request_stop)
signal.signal(signal.SIGINT, request_stop)
threading.Thread(target=watch_parent, daemon=True).start()
log('supervisor_events.log', 'listening')
try:
    while not stop.is_set():
        try:
            connection, _ = server.accept()
        except TimeoutError:
            continue
        except OSError:
            break
        threading.Thread(target=serve_connection, args=(connection,), daemon=True).start()
finally:
    log('supervisor_events.log', 'exit')
    try:
        server.close()
    except OSError:
        pass
'''


@contextlib.contextmanager
def _open_log(path):
    with open(path, 'a', encoding='utf-8') as handle:
        yield handle


def _free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as probe:
        probe.bind(('127.0.0.1', 0))
        return probe.getsockname()[1]


def _pid_alive(pid: int) -> bool:
    if pid <= 0:
        return False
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


def _wait_until(predicate, timeout: float, interval: float = 0.05):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        value = predicate()
        if value:
            return value
        time.sleep(interval)
    return predicate()


def _read_pid(state: Path, name: str) -> int:
    path = state / name
    if not path.exists():
        return 0
    try:
        return int(path.read_text(encoding='utf-8').strip() or '0')
    except ValueError:
        return 0


def _read_lines(state: Path, name: str) -> list:
    path = state / name
    if not path.exists():
        return []
    return [line for line in path.read_text(encoding='utf-8').splitlines() if line.strip()]


class SidecarGatewayTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix='javsp-sidecar-'))
        self.addCleanup(self._cleanup)
        self.state = self.tmp / 'state'
        self.state.mkdir()
        (self.state / 'fake_bridge.py').write_text(FAKE_BRIDGE, encoding='utf-8')
        (self.state / 'fake_supervisor.py').write_text(FAKE_SUPERVISOR, encoding='utf-8')
        self.bridge_port = _free_port()
        self.control_port = _free_port()
        self.internal_control_port = _free_port()
        self.lock_path = self.tmp / 'gateway.lock'
        self.pid_file = self.tmp / 'gateway.pid'
        self.gateway: subprocess.Popen | None = None
        self._logs = contextlib.ExitStack()
        self.addCleanup(self._logs.close)

    def _cleanup(self):
        if self.gateway is not None and self.gateway.poll() is None:
            self._proc().terminate()
            try:
                self._proc().wait(timeout=10)
            except subprocess.TimeoutExpired:
                self._proc().kill()
                with contextlib.suppress(Exception):
                    self.gateway.wait(timeout=3)
        for name in ('bridge.pid', 'supervisor.pid'):
            pid = _read_pid(self.state, name)
            if pid and _pid_alive(pid):
                with contextlib.suppress(OSError):
                    os.kill(pid, signal.SIGTERM)
        import shutil
        shutil.rmtree(self.tmp, ignore_errors=True)

    # -- harness ----------------------------------------------------------
    def gateway_env(self, *, desktop_lazy=False, **env_overrides):
        env = {
            **os.environ,
            'FAKE_STATE': str(self.state),
            'JAVSP_PYTHON': sys.executable,
            'JAVSP_BROWSER_BRIDGE_PORT': str(self.bridge_port),
            'JAVSP_BROWSER_BRIDGE_SCRIPT': str(self.state / 'fake_bridge.py'),
            'JAVSP_BRIDGE_START_TIMEOUT': '4',
            'JAVSP_BRIDGE_STOP_TIMEOUT': '2',
            'JAVSP_BRIDGE_IDLE_SECONDS': '300',
            'JAVSP_BRIDGE_FORWARD_TIMEOUT': '10',
            'JAVSP_SIDECAR_TICK_SECONDS': '0.2',
            'JAVSP_SIDECAR_LOCK': str(self.lock_path),
            'JAVSP_SIDECAR_PID_FILE': str(self.pid_file),
            'JAVSP_SIDECAR_TEST_TRANSPORT': '1',
            'JAVSP_DESKTOP_LAZY': '1' if desktop_lazy else '0',
            'JAVSP_XDESKTOP_CONTROL': f'tcp://127.0.0.1:{self.control_port}',
            'JAVSP_XDESKTOP_SUPERVISOR_CONTROL': f'tcp://127.0.0.1:{self.internal_control_port}',
            'JAVSP_DESKTOP_SUPERVISOR_ENTRY': str(self.state / 'fake_supervisor.py'),
            'JAVSP_DESKTOP_START_TIMEOUT': '4',
            'JAVSP_DESKTOP_STOP_TIMEOUT': '2',
            'JAVSP_DESKTOP_IDLE_SECONDS': '300',
            'JAVSP_DESKTOP_RESPAWN_GRACE': '300',
            'JAVSP_GOOGLE_BROWSER_VNC': '1',
            'DISPLAY': ':97',
            'PYTHONUNBUFFERED': '1',
        }
        env.update({key: str(value) for key, value in env_overrides.items()})
        return env

    def start_gateway(self, *, desktop_lazy=False, port=None, **env_overrides):
        env = self.gateway_env(desktop_lazy=desktop_lazy, **env_overrides)
        if port is not None:
            env['JAVSP_BROWSER_BRIDGE_PORT'] = str(port)
        stdout = self._logs.enter_context(_open_log(self.tmp / 'gateway.out'))
        stderr = self._logs.enter_context(_open_log(self.tmp / 'gateway.err'))
        gateway = subprocess.Popen(
            [sys.executable, str(GATEWAY)], cwd=str(ROOT), env=env,
            stdout=stdout, stderr=stderr)
        self.gateway = gateway
        self.assertTrue(
            _wait_until(lambda: gateway.poll() is None and self._health_ok(), 15),
            'gateway did not start\n' + self.gateway_stderr())
        return gateway

    def _proc(self) -> subprocess.Popen:
        gateway = self.gateway
        assert gateway is not None
        return gateway

    def gateway_stderr(self) -> str:
        path = self.tmp / 'gateway.err'
        return path.read_text(encoding='utf-8', errors='replace') if path.exists() else ''

    def _request(self, method, path, payload=None, timeout=15.0) -> tuple[int, Any]:
        connection = http.client.HTTPConnection('127.0.0.1', self.bridge_port, timeout=timeout)
        try:
            body = None
            headers = {}
            if payload is not None:
                body = json.dumps(payload).encode('utf-8')
                headers['Content-Type'] = 'application/json'
            connection.request(method, path, body=body, headers=headers)
            response = connection.getresponse()
            raw = response.read()
            try:
                decoded = json.loads(raw.decode('utf-8')) if raw else None
            except ValueError:
                decoded = None
            return response.status, decoded
        finally:
            connection.close()

    def _health(self):
        return self._request('GET', '/health', timeout=2.0)

    def _health_ok(self):
        try:
            status, payload = self._health()
        except (OSError, http.client.HTTPException):
            return False
        return status == 200 and isinstance(payload, dict) and payload.get('status') == 'ok'

    def _control(self, line: str, timeout: float = 10.0):
        connection = socket.create_connection(('127.0.0.1', self.control_port), timeout=timeout)
        try:
            connection.settimeout(timeout)
            connection.sendall(line.encode('utf-8') + b'\n')
            data = b''
            while not data.endswith(b'\n'):
                chunk = connection.recv(4096)
                if not chunk:
                    break
                data += chunk
            return data.decode('utf-8', 'replace').strip()
        finally:
            connection.close()

    def _open_lease(self, owner: str):
        connection = socket.create_connection(('127.0.0.1', self.control_port), timeout=10.0)
        connection.settimeout(10.0)
        connection.sendall(f'browser-acquire {owner}\n'.encode())
        data = b''
        while not data.endswith(b'\n'):
            chunk = connection.recv(4096)
            if not chunk:
                break
            data += chunk
        return connection, data.decode('utf-8', 'replace').strip()

    def _spawns(self, name='bridge_spawns.log'):
        return _read_lines(self.state, name)

    def _bridge_pid(self) -> int:
        return _read_pid(self.state, 'bridge.pid')

    def _supervisor_pid(self) -> int:
        return _read_pid(self.state, 'supervisor.pid')

    def _wait_bridge_ready(self, timeout=15.0):
        def ready():
            try:
                status, payload = self._health()
            except (OSError, http.client.HTTPException):
                return False
            return status == 200 and bool(payload.get('bridge_running'))
        self.assertTrue(_wait_until(ready, timeout), self.gateway_stderr())
        return self._bridge_pid()

    def _fetch(self, timeout=10.0):
        started = time.monotonic()
        status, payload = self._request(
            'POST', '/internal/browser/fetch',
            {'token': 't', 'url': 'http://127.0.0.1/', 'timeout': 30}, timeout=timeout)
        elapsed = time.monotonic() - started
        return status, payload, elapsed

    def _poll_result(self, job_id, timeout=10.0) -> tuple[int, Any]:
        return self._request(
            'GET', f'/internal/browser/result/{job_id}?token=t', timeout=timeout)

    # -- unused path ------------------------------------------------------
    def test_unused_gateway_answers_probes_without_starting_children(self):
        self.start_gateway()
        status, payload = self._health()
        self.assertEqual(status, 200)
        self.assertEqual(payload['service'], 'javsp-browser-bridge')
        self.assertFalse(payload['bridge_running'])
        self.assertEqual(payload['bridge_state'], 'stopped')
        # Docker HEALTHCHECK (30 s) and the admin UI poll every 15 s: many
        # probes must not wake the bridge.
        for _ in range(4):
            status, payload = self._health()
            self.assertEqual(status, 200)
            self.assertTrue(payload['status'] == 'ok')
        status, payload = self._request('GET', '/internal/browser/sessions')
        self.assertEqual((status, payload), (200, {'sessions': []}))
        status, payload = self._request('GET', '/internal/browser/result/missing?token=x')
        self.assertEqual(status, 404)
        self.assertEqual(payload['detail'], '人工验证请求不存在、已过期或任务不匹配')
        status, payload = self._request('POST', '/internal/browser/scopes/close', {'scope': 'x'})
        self.assertEqual((status, payload), (200, {'ok': True}))
        status, payload = self._request('POST', '/internal/browser/sessions/s1/refresh')
        self.assertEqual((status, payload), (200, None))
        status, payload = self._request('DELETE', '/internal/browser/sessions/s1')
        self.assertEqual((status, payload), (200, {'ok': False}))
        status, payload = self._request('GET', '/unknown')
        self.assertEqual((status, payload), (404, {'detail': 'not found'}))
        time.sleep(0.6)
        self.assertEqual(self._spawns(), [], 'probes must not start the bridge')
        self.assertEqual(self._spawns('supervisor_spawns.log'), [])

    # -- first use / budget ----------------------------------------------
    def test_cold_fetch_returns_immediately_and_result_maps_to_bridge(self):
        (self.state / 'bridge_startup_delay').write_text('1.5', encoding='utf-8')
        self.start_gateway()
        status, payload, elapsed = self._fetch()
        self.assertEqual(status, 200)
        job_id = payload.get('job_id', '')
        self.assertRegex(job_id, r'^[\w-]+$')
        self.assertTrue(job_id.startswith('pending-'), payload)
        # Cold start must stay far below the crawler's 5 s POST timeout.
        self.assertLess(elapsed, 0.9, 'cold fetch blocked on bridge startup')
        status, pending = self._poll_result(job_id)
        self.assertEqual((status, pending), (200, {'state': 'pending'}))
        pid = self._wait_bridge_ready()
        self.assertTrue(_pid_alive(pid))
        # The bridge received the forwarded fetch once it became ready.
        self.assertTrue(_wait_until(
            lambda: any(line.startswith('fetch ') for line in _read_lines(self.state, 'bridge_calls.log')), 5),
            self.gateway_stderr())
        (self.state / 'result_payload.json').write_text(json.dumps(
            {'state': 'done', 'result': {'status': 200, 'url': 'http://127.0.0.1/', 'response': '<html>ok</html>'}}),
            encoding='utf-8')
        deadline = time.monotonic() + 5
        done: Any = None
        while time.monotonic() < deadline:
            status, done = self._poll_result(job_id)
            if status == 200 and isinstance(done, dict) and done.get('state') == 'done':
                break
            time.sleep(0.1)
        self.assertEqual(status, 200)
        self.assertEqual(done.get('state'), 'done', done)
        self.assertEqual(done['result']['response'], '<html>ok</html>')
        # The token query was forwarded to the bridge with the real job id.
        result_lines = [line for line in _read_lines(self.state, 'bridge_calls.log')
                        if line.startswith('result ')]
        self.assertTrue(result_lines and '?token=t' in result_lines[-1], result_lines)
        # A warm fetch returns the bridge job id synchronously (baseline shape).
        status, warm, warm_elapsed = self._fetch()
        self.assertEqual(status, 200)
        self.assertTrue(warm['job_id'].startswith('job-'), warm)
        self.assertLess(warm_elapsed, 0.5)

    def test_concurrent_first_use_shares_one_bridge_start(self):
        (self.state / 'bridge_startup_delay').write_text('0.6', encoding='utf-8')
        self.start_gateway()
        results = []
        started = threading.Event()

        def call():
            started.wait(5)
            results.append(self._fetch(timeout=20))

        workers = [threading.Thread(target=call) for _ in range(8)]
        for worker in workers:
            worker.start()
        started.set()
        for worker in workers:
            worker.join(20)
        self.assertEqual(len(results), 8)
        self.assertTrue(all(status == 200 for status, _p, _e in results), results)
        self.assertTrue(all(_p.get('job_id', '').startswith('pending-') for _s, _p, _e in results), results)
        self.assertTrue(all(elapsed < 2.0 for _s, _p, elapsed in results),
                        [(elapsed) for _s, _p, elapsed in results])
        self._wait_bridge_ready()
        self.assertTrue(_wait_until(
            lambda: len([line for line in _read_lines(self.state, 'bridge_calls.log')
                         if line.startswith('fetch ')]) == 8, 8), self.gateway_stderr())
        self.assertEqual(len(self._spawns()), 1, self._spawns())
        # Every pending job maps to a real bridge job and polls cleanly.
        for _s, payload, _e in results:
            status, body = self._poll_result(payload['job_id'])
            self.assertEqual(status, 200)
            self.assertEqual(body, {'state': 'pending'})
        self.assertEqual(len(self._spawns()), 1, 'shared start must not spawn twice')

    def test_start_failure_is_reported_via_result_poll_and_retried(self):
        (self.state / 'bridge_never_ready').write_text('1', encoding='utf-8')
        self.start_gateway(JAVSP_BRIDGE_START_TIMEOUT='1.2')
        status, payload, elapsed = self._fetch()
        self.assertEqual(status, 200)
        self.assertLess(elapsed, 0.9)
        job_id = payload['job_id']
        self.assertEqual(self._poll_result(job_id), (200, {'state': 'pending'}))
        deadline = time.monotonic() + 8
        failed: Any = None
        while time.monotonic() < deadline:
            status, failed = self._poll_result(job_id)
            if status == 200 and isinstance(failed, dict) and failed.get('state') == 'error':
                break
            time.sleep(0.1)
        self.assertEqual(status, 200)
        self.assertEqual(failed.get('state'), 'error', failed)
        self.assertTrue(failed.get('error'), failed)
        self.assertEqual(failed.get('error_code'), 'browser_start')
        spawned_pid = self._bridge_pid()
        self.assertTrue(spawned_pid)
        self.assertTrue(_wait_until(lambda: not _pid_alive(spawned_pid), 6),
                        'timed-out bridge child must be cleaned up')
        self.assertEqual(self._spawns(), [str(spawned_pid)])
        self.assertEqual(self._health()[1]['bridge_state'], 'stopped')
        # The next request starts a fresh generation once the failure clears.
        with contextlib.suppress(FileNotFoundError):
            (self.state / 'bridge_never_ready').unlink()
        status, payload, _elapsed = self._fetch()
        self.assertEqual(status, 200)
        new_pid = self._wait_bridge_ready()
        self.assertEqual(len(self._spawns()), 2)
        self.assertNotEqual(new_pid, spawned_pid)
        self.assertEqual(self._poll_result(payload['job_id'])[0], 200)

    def test_pending_fetch_cancelled_by_scope_close(self):
        (self.state / 'bridge_startup_delay').write_text('1.0', encoding='utf-8')
        self.start_gateway()
        status, payload, _elapsed = self._fetch()
        self.assertEqual(status, 200)
        job_id = payload['job_id']
        status, closed = self._request('POST', '/internal/browser/scopes/close', {'scope': 'go-x'})
        self.assertEqual((status, closed), (200, {'ok': True}))
        status, result = self._poll_result(job_id)
        self.assertEqual(status, 200)
        self.assertEqual(result.get('state'), 'error')
        self.assertEqual(result.get('error_code'), 'scope_closed')
        self._wait_bridge_ready()
        time.sleep(0.3)
        fetches = [line for line in _read_lines(self.state, 'bridge_calls.log')
                   if line.startswith('fetch ')]
        self.assertEqual(fetches, [], 'a cancelled pending job must not start a session')

    # -- in session / idle ------------------------------------------------
    def test_active_session_sessions_visible_through_gateway(self):
        self.start_gateway()
        self.assertEqual(self._fetch()[0], 200)
        self._wait_bridge_ready()
        sessions = [
            {'id': 'sess-1', 'scope': 'go-x', 'host': 'example.test', 'status': 'waiting',
             'phase': 'waiting', 'viewable': True, 'needs_interaction': True,
             'expires_at': 123.5, 'stage_started_at': 1.0, 'phase_deadline': 123.5,
             'total_deadline': 123.5, 'terminal_reason': '', 'terminal_at': 0.0},
            {'id': 'sess-2', 'scope': 'go-x', 'host': 'example.test', 'status': 'ended',
             'phase': 'ended', 'viewable': False, 'needs_interaction': False,
             'expires_at': 100.0, 'stage_started_at': 1.0, 'phase_deadline': 100.0,
             'total_deadline': 100.0, 'terminal_reason': 'completed', 'terminal_at': 99.0},
        ]
        (self.state / 'sessions.json').write_text(json.dumps(sessions), encoding='utf-8')
        status, payload = self._request('GET', '/internal/browser/sessions')
        self.assertEqual(status, 200)
        self.assertEqual(payload, {'sessions': sessions})
        status, health = self._health()
        self.assertEqual(health['sessions'], 2)
        self.assertTrue(health['bridge_running'])
        status, payload = self._request('DELETE', '/internal/browser/sessions/sess-1')
        self.assertEqual((status, payload), (200, {'ok': True}))
        status, payload = self._request('POST', '/internal/browser/sessions/sess-1/refresh')
        self.assertEqual((status, payload), (200, {'id': 'session'}))
        status, payload = self._request('POST', '/internal/browser/scopes/close', {'scope': 'go-x'})
        self.assertEqual((status, payload), (200, {'ok': True}))
        calls = _read_lines(self.state, 'bridge_calls.log')
        self.assertTrue(any('cancel /internal/browser/sessions/sess-1' in line for line in calls), calls)
        self.assertTrue(any('session-action' in line for line in calls), calls)
        self.assertTrue(any(line == 'scopes/close' for line in calls), calls)

    def test_session_keeps_bridge_while_idle_window_elapses(self):
        self.start_gateway(JAVSP_BRIDGE_IDLE_SECONDS='1.0')
        self.assertEqual(self._fetch()[0], 200)
        pid = self._wait_bridge_ready()
        (self.state / 'sessions.json').write_text(
            json.dumps([{'id': 's1', 'phase': 'waiting'}]), encoding='utf-8')
        time.sleep(2.6)
        self.assertTrue(_pid_alive(pid), 'a live session must block the idle stop')
        _status, payload = self._health()
        self.assertTrue(payload['bridge_running'])
        # Session ends: bridge stops only after the idle window with no sessions.
        (self.state / 'sessions.json').write_text('[]', encoding='utf-8')
        self.assertTrue(_wait_until(lambda: not _pid_alive(pid), 8), self.gateway_stderr())
        self.assertEqual(self._health()[1]['bridge_state'], 'stopped')
        self.assertEqual(self._spawns(), [str(pid)])

    def test_polling_after_idle_does_not_pin_the_bridge(self):
        self.start_gateway(JAVSP_BRIDGE_IDLE_SECONDS='1.0')
        self.assertEqual(self._fetch()[0], 200)
        pid = self._wait_bridge_ready()
        deadline = time.monotonic() + 2.4
        while time.monotonic() < deadline and self._health_ok():
            self._request('GET', '/health')
            self._request('GET', '/internal/browser/sessions')
            time.sleep(0.15)
        self.assertTrue(_wait_until(lambda: not _pid_alive(pid), 5), self.gateway_stderr())
        self.assertEqual(self._health()[1]['bridge_state'], 'stopped')
        self.assertEqual(self._spawns(), [str(pid)], 'health/session polls must not spawn or restart')

    # -- crash ------------------------------------------------------------
    def test_bridge_crash_is_detected_and_next_use_starts_new_generation(self):
        self.start_gateway()
        self.assertEqual(self._fetch()[0], 200)
        first = self._wait_bridge_ready()
        self.assertTrue(_pid_alive(first))
        os.kill(first, signal.SIGTERM)
        self.assertTrue(_wait_until(lambda: not _pid_alive(first), 5))
        self.assertTrue(_wait_until(lambda: self._health()[1]['bridge_state'] == 'stopped', 6),
                        self.gateway_stderr())
        self.assertEqual(self._fetch()[0], 200)
        second = self._wait_bridge_ready()
        self.assertNotEqual(first, second)
        self.assertTrue(_pid_alive(second))
        self.assertEqual(self._spawns(), [str(first), str(second)])

    # -- hard kill / recovery / single instance ---------------------------
    def test_hard_killed_gateway_leaves_no_orphan_children(self):
        self.start_gateway(desktop_lazy=True)
        self.assertEqual(self._control('vnc-start'), 'ok')
        self.assertEqual(self._fetch()[0], 200)
        bridge_pid = self._wait_bridge_ready()
        supervisor_pid = self._supervisor_pid()
        self.assertTrue(_pid_alive(supervisor_pid))
        self._proc().kill()  # TerminateProcess on Windows, SIGKILL on POSIX
        self._proc().wait(timeout=10)
        self.gateway = None
        self.assertTrue(_wait_until(lambda: not _pid_alive(bridge_pid), 8),
                        'bridge outlived a hard-killed gateway')
        self.assertTrue(_wait_until(lambda: not _pid_alive(supervisor_pid), 8),
                        'desktop supervisor outlived a hard-killed gateway')
        with contextlib.suppress(OSError):
            probe = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
            probe.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            probe.bind(('127.0.0.1', self.bridge_port))
            probe.close()

    def test_hard_kill_recovery_next_fetch_single_instance_and_sessions(self):
        self.start_gateway(JAVSP_BRIDGE_IDLE_SECONDS='1.0')
        self.assertEqual(self._fetch()[0], 200)
        first_pid = self._wait_bridge_ready()
        self._proc().kill()
        self._proc().wait(timeout=10)
        self.gateway = None
        self.assertTrue(_wait_until(lambda: not _pid_alive(first_pid), 8))
        owner_check = subprocess.run(
            [sys.executable, str(GATEWAY), '--owner-check'],
            cwd=str(ROOT), env=self.gateway_env(),
            timeout=15, capture_output=True, text=True, check=False)
        self.assertEqual(owner_check.returncode, 1, 'dead gateway must release the lock')
        # The replacement started by the entrypoint respawn loop recovers
        # service without a container restart.
        self.start_gateway(JAVSP_BRIDGE_IDLE_SECONDS='1.0')
        replacement_pid = int(self.pid_file.read_text(encoding='utf-8').strip())
        self.assertEqual(self._health()[1]['bridge_state'], 'stopped')
        # A competing instance must stand down instead of binding/spawning.
        duplicate = subprocess.run(
            [sys.executable, str(GATEWAY)], cwd=str(ROOT),
            env=self.gateway_env(JAVSP_BRIDGE_IDLE_SECONDS='1.0'), timeout=15,
            capture_output=True, text=True, check=False)
        self.assertEqual(duplicate.returncode, 0, duplicate.stderr)
        self.assertIn('standing down', duplicate.stderr)
        # Next fetch after the hard kill works on the replacement gateway.
        status, _payload, elapsed = self._fetch()
        self.assertEqual(status, 200)
        self.assertLess(elapsed, 0.9)
        second_pid = self._wait_bridge_ready()
        self.assertNotEqual(second_pid, first_pid)
        self.assertEqual(self._spawns(), [str(first_pid), str(second_pid)])
        # The active session is visible through the gateway with real fields.
        session = {'id': 'sess-real', 'scope': 'go-a', 'host': 'example.test',
                   'status': 'waiting', 'phase': 'waiting', 'viewable': True,
                   'needs_interaction': True, 'expires_at': 555.5,
                   'stage_started_at': 2.0, 'phase_deadline': 555.5,
                   'total_deadline': 555.5, 'terminal_reason': '', 'terminal_at': 0.0}
        (self.state / 'sessions.json').write_text(json.dumps([session]), encoding='utf-8')
        status, body = self._request('GET', '/internal/browser/sessions')
        self.assertEqual((status, body), (200, {'sessions': [session]}))
        self.assertEqual(self._health()[1]['sessions'], 1)
        self.assertEqual(int(self.pid_file.read_text(encoding='utf-8').strip()), replacement_pid)
        # Polling does not renew the idle window; the replacement bridge stops.
        (self.state / 'sessions.json').write_text('[]', encoding='utf-8')
        deadline = time.monotonic() + 3.0
        while time.monotonic() < deadline and _pid_alive(second_pid):
            self._request('GET', '/health')
            self._request('GET', '/internal/browser/sessions')
            time.sleep(0.15)
        self.assertTrue(_wait_until(lambda: not _pid_alive(second_pid), 5), self.gateway_stderr())
        self.assertTrue(_wait_until(
            lambda: self._health()[1]['bridge_state'] == 'stopped', 5), self.gateway_stderr())
        self.assertEqual(self._spawns(), [str(first_pid), str(second_pid)])

    def test_request_during_stop_waits_for_next_generation(self):
        import importlib.util
        from unittest import mock
        spec = importlib.util.spec_from_file_location('go_sidecar_gateway_under_test', GATEWAY)
        assert spec is not None and spec.loader is not None
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        with mock.patch.dict(os.environ, {'FAKE_STATE': str(self.state)}):
            manager = module.BridgeManager(
                python=sys.executable,
                script=str(self.state / 'fake_bridge.py'),
                start_timeout=8.0,
                stop_timeout=2.0,
                idle_seconds=5.0,
            )
            try:
                self.assertTrue(manager.ensure())
                first_pid = manager.proc.pid
                entered = threading.Event()
                release = threading.Event()
                real_terminate = module._terminate_process

                def blocking_terminate(proc, timeout):
                    entered.set()
                    release.wait(8)
                    real_terminate(proc, timeout)

                with mock.patch.object(module, '_terminate_process', blocking_terminate):
                    stopper = threading.Thread(
                        target=manager.tick, args=(time.monotonic() + 100,), daemon=True)
                    stopper.start()
                    self.assertTrue(entered.wait(8), 'idle stop did not start')
                    self.assertEqual(manager.state, module.STOPPING)
                    # A request arrives while the old generation is stopping:
                    # it must wait for the stop and then start the next one.
                    result = []

                    def late_request():
                        result.append(manager.begin_active())

                    waiter = threading.Thread(target=late_request, daemon=True)
                    waiter.start()
                    time.sleep(0.3)
                    self.assertTrue(waiter.is_alive(), 'request must wait during STOPPING')
                    release.set()
                    stopper.join(10)
                    waiter.join(15)
                self.assertEqual(result, [True], 'request during stop must start the next generation')
                self.assertNotEqual(manager.state, module.STOPPING)
                self.assertTrue(manager.state == module.READY)
                second_pid = manager.proc.pid
                self.assertNotEqual(second_pid, first_pid)
                self.assertTrue(_pid_alive(second_pid))
                self.assertTrue(_wait_until(lambda: not _pid_alive(first_pid), 5))
                self.assertEqual(self._spawns(), [str(first_pid), str(second_pid)])
                # The finishing tick belongs to the old generation: it must
                # not stop the freshly started bridge.
                manager.tick(time.monotonic())
                self.assertTrue(_pid_alive(second_pid))
                manager.end_active()
                self.assertEqual(manager.generation, 2)
            finally:
                manager.stop('test')

    def test_single_instance_and_owner_check(self):
        self.start_gateway()
        owner_check = subprocess.run(
            [sys.executable, str(GATEWAY), '--owner-check'],
            cwd=str(ROOT), env=self.gateway_env(),
            timeout=15, check=False)
        self.assertEqual(owner_check.returncode, 0)
        second = subprocess.run(
            [sys.executable, str(GATEWAY)], cwd=str(ROOT),
            env=self.gateway_env(JAVSP_BROWSER_BRIDGE_PORT=str(_free_port())),
            timeout=15, capture_output=True, text=True, check=False)
        self.assertEqual(second.returncode, 0, second.stderr)
        self.assertIn('standing down', second.stderr)
        self._proc().terminate()
        self._proc().wait(timeout=10)
        self.gateway = None
        self.assertTrue(_wait_until(
            lambda: subprocess.run(
                [sys.executable, str(GATEWAY), '--owner-check'], cwd=str(ROOT),
                env=self.gateway_env(),
                timeout=10, check=False).returncode == 1, 5))

    def test_external_bridge_owner_is_not_fought(self):
        external = subprocess.Popen(
            [sys.executable, '-c', FAKE_BRIDGE, '--port', str(self.bridge_port)],
            cwd=str(ROOT),
            env={**os.environ, 'FAKE_STATE': str(self.state)},
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.addCleanup(lambda: (external.terminate(), external.wait(timeout=5)))
        self.assertTrue(_wait_until(
            lambda: self._health_ok(), 10), 'external fake bridge did not answer')
        # Gateway started while the port is taken must stand down with 75.
        result = subprocess.run(
            [sys.executable, str(GATEWAY)], cwd=str(ROOT),
            env=self.gateway_env(JAVSP_DESKTOP_LAZY='0'), timeout=20,
            capture_output=True, text=True, check=False)
        self.assertEqual(result.returncode, 75, result.stderr)
        self.assertIn('standing down', result.stderr)
        self.assertEqual(len(self._spawns()), 1, self._spawns())

    # -- desktop lifecycle (optional JAVSP_DESKTOP_LAZY=1) ----------------
    def test_desktop_status_does_not_wake_and_vnc_start_does(self):
        self.start_gateway(desktop_lazy=True)
        status = json.loads(self._control('status'))
        self.assertEqual(status['display'], ':97')
        self.assertFalse(status['display_running'])
        self.assertFalse(status['vnc_started'])
        self.assertIsNone(status['browser_lease_owner'])
        time.sleep(0.5)
        self.assertEqual(self._spawns('supervisor_spawns.log'), [])
        self.assertEqual(self._control('vnc-start'), 'ok')
        self.assertEqual(len(self._spawns('supervisor_spawns.log')), 1)
        status = json.loads(self._control('status'))
        self.assertTrue(status['display_running'])
        self.assertTrue(status['vnc_started'])
        self.assertIn('vnc-start', _read_lines(self.state, 'supervisor_events.log'))

    def test_desktop_lease_blocks_idle_stop_and_release_stops(self):
        self.start_gateway(desktop_lazy=True, JAVSP_DESKTOP_IDLE_SECONDS='1.0')
        self.assertEqual(self._control('vnc-start'), 'ok')
        first_pid = self._supervisor_pid()
        self.assertTrue(_pid_alive(first_pid))
        # vnc-start set vnc_started; clear it to emulate the supervisor's own
        # idle x11vnc stop (probe unavailable on non-POSIX -> conservative).
        (self.state / 'vnc_started').unlink()
        connection, reply = self._open_lease('owner-one')
        self.assertEqual(reply, 'ok')
        self.assertEqual(json.loads(self._control('status'))['browser_lease_owner'], 'owner-one')
        second_connection, second_reply = self._open_lease('owner-two')
        self.assertEqual(second_reply, 'error desktop busy')
        second_connection.close()
        time.sleep(2.4)
        self.assertTrue(_pid_alive(first_pid), 'a held desktop lease must block the idle stop')
        connection.close()
        self.assertTrue(_wait_until(
            lambda: json.loads(self._control('status'))['browser_lease_owner'] is None, 5))
        self.assertTrue(_wait_until(lambda: not _pid_alive(first_pid), 10), self.gateway_stderr())
        status = json.loads(self._control('status'))
        self.assertFalse(status['display_running'])
        self.assertFalse(status['vnc_started'])

    def test_desktop_crash_is_respawned_while_bridge_is_active(self):
        self.start_gateway(desktop_lazy=True, JAVSP_BRIDGE_IDLE_SECONDS='300')
        self.assertEqual(self._fetch()[0], 200)
        # The cold-start worker ensures the desktop before spawning the bridge.
        self.assertTrue(_wait_until(lambda: self._supervisor_pid() != 0, 10), self.gateway_stderr())
        self._wait_bridge_ready()
        first_pid = self._supervisor_pid()
        self.assertTrue(_pid_alive(first_pid))
        self.assertTrue(json.loads(self._control('status'))['display_running'])
        os.kill(first_pid, getattr(signal, 'SIGKILL', signal.SIGTERM))
        self.assertTrue(_wait_until(lambda: not _pid_alive(first_pid), 5))
        self.assertTrue(_wait_until(
            lambda: len(self._spawns('supervisor_spawns.log')) >= 2, 12), self.gateway_stderr())
        self.assertTrue(_wait_until(lambda: json.loads(self._control('status'))['display_running'], 10))
        self.assertNotEqual(self._supervisor_pid(), first_pid)

    def test_external_desktop_owner_is_not_stolen(self):
        external = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        external.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        external.bind(('127.0.0.1', self.control_port))
        external.listen(4)
        self.addCleanup(external.close)

        def serve():
            while True:
                try:
                    connection, _ = external.accept()
                except OSError:
                    return
                with connection:
                    try:
                        connection.recv(64)
                        connection.sendall(b'{"display": ":97", "display_running": true, '
                                           b'"vnc_started": false, "browser_lease_owner": null}\n')
                    except OSError:
                        pass

        threading.Thread(target=serve, daemon=True).start()
        self.start_gateway(desktop_lazy=True)
        status = json.loads(self._control('status'))
        self.assertTrue(status['display_running'])
        self.assertEqual(self._spawns('supervisor_spawns.log'), [])
        self.assertEqual(self._control('vnc-start'), '{"display": ":97", "display_running": true, '
                                                     '"vnc_started": false, "browser_lease_owner": null}')
        self.assertEqual(self._spawns('supervisor_spawns.log'), [])

    # -- image/layout contract -------------------------------------------
    def test_dockerfile_entrypoint_and_healthcheck_real_paths(self):
        dockerfile = (ROOT / 'Dockerfile.go').read_text(encoding='utf-8')
        entrypoint = (ROOT / 'docker-entrypoint-go.sh').read_text(encoding='utf-8')
        self.assertIn('COPY scripts ./scripts', dockerfile)
        self.assertIn('COPY docker-entrypoint-go.sh ./', dockerfile)
        self.assertIn('WORKDIR /app', dockerfile)
        self.assertIn('JAVSP_BROWSER_BRIDGE_PORT=8095', dockerfile)
        self.assertIn('JAVSP_WEB_PORT=8090', dockerfile)
        lines = dockerfile.splitlines()
        index = next((i for i, line in enumerate(lines)
                      if line.strip().startswith('HEALTHCHECK')), -1)
        self.assertGreaterEqual(index, 0)
        parts = []
        for line in lines[index:]:
            parts.append(line.strip())
            if not line.rstrip().endswith('\\'):
                break
        healthcheck = ' '.join(parts)
        self.assertIn("os.environ.get('JAVSP_WEB_PORT','8090')", healthcheck)
        self.assertIn("os.environ.get('JAVSP_BROWSER_BRIDGE_PORT','8095')", healthcheck)
        self.assertIn("ok('http://127.0.0.1:'+port+'/health')", healthcheck)
        self.assertIn("ok('http://127.0.0.1:'+bridge+'/health')", healthcheck)
        self.assertIn('CMD ["/app/docker-entrypoint-go.sh"]', dockerfile)
        # Default stays the resident layout; the lazy gateway is opt-in.
        self.assertIn('export JAVSP_BRIDGE_LAZY="${JAVSP_BRIDGE_LAZY:-0}"', entrypoint)
        self.assertIn('export JAVSP_DESKTOP_LAZY="${JAVSP_DESKTOP_LAZY:-0}"', entrypoint)
        self.assertIn('export JAVSP_BROWSER_BRIDGE_SCRIPT="${JAVSP_BROWSER_BRIDGE_SCRIPT:-$app_dir/scripts/go_browser_bridge.py}"', entrypoint)
        self.assertIn('python3 "$app_dir/scripts/go_sidecar_gateway.py"', entrypoint)
        self.assertIn('python3 "$app_dir/scripts/go_sidecar_gateway.py" --owner-check', entrypoint)
        self.assertIn('exec "$app_dir/javsp-go"', entrypoint)
        self.assertIn('export JAVSP_MANUAL_BROWSER_URL="http://127.0.0.1:${JAVSP_BROWSER_BRIDGE_PORT}"', entrypoint)
        # Both scripts exist next to the gateway and are covered by `COPY scripts`.
        self.assertTrue((ROOT / 'scripts' / 'go_browser_bridge.py').is_file())
        self.assertTrue(GATEWAY.is_file())


if __name__ == '__main__':
    unittest.main()
