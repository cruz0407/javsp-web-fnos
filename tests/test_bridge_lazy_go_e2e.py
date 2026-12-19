"""End-to-end: Go-managed browser bridge lifecycle through the real javsp-go binary.

Builds ``javsp-go`` from the working tree (skipped when no Go toolchain is
available) and drives it with a fake Python bridge child so no Chromium/X11 is
needed:

* idle: GET /health on the Go-owned loopback bridge port answers
  ``lazy:true / bridge_state:stopped`` and no bridge child is spawned,
* concurrent/first use: a cold POST /internal/browser/fetch acks a synthetic
  ``pending-*`` job quickly, the bridge child starts, the session becomes
  visible through GET /internal/browser/sessions and the result poll maps to
  the bridge job,
* keepalive/idle: a live session blocks the idle stop; dense health/session
  polling after the session ends does not pin or restart the bridge,
* crash recovery: a killed bridge child is detected and the next fetch starts
  a new generation with a new pid,
* hard-kill cleanup: killing the Go process stops the bridge child through
  JAVSP_PARENT_PID with no orphan left behind.
"""
from __future__ import annotations

import contextlib
import http.client
import json
import os
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parent.parent

FAKE_BRIDGE = r'''
import ctypes, json, os, signal, sys, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

state = Path(os.environ['FAKE_STATE'])
argv = sys.argv[1:]
port = int(argv[argv.index('--port') + 1])

def log(name, text):
    with open(state / name, 'a', encoding='utf-8') as handle:
        handle.write(text + '\n')

def pid_alive(pid):
    if os.name == 'nt':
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
(state / 'pid').write_text(str(pid), encoding='utf-8')
(state / 'port').write_text(str(port), encoding='utf-8')
log('spawns.log', str(pid))
delay = state / 'startup_delay'
if delay.exists():
    time.sleep(float(delay.read_text(encoding='utf-8').strip() or '0'))
if (state / 'exit_on_start').exists():
    log('events.log', 'exit-on-start')
    raise SystemExit(3)

def sessions():
    path = state / 'sessions.json'
    if not path.exists():
        return []
    try:
        return json.loads(path.read_text(encoding='utf-8') or '[]')
    except ValueError:
        return []

def jobs():
    path = state / 'jobs.json'
    if not path.exists():
        return []
    try:
        return json.loads(path.read_text(encoding='utf-8') or '[]')
    except ValueError:
        return []

stop = threading.Event()
lock = threading.Lock()

class Handler(BaseHTTPRequestHandler):
    def _json(self, status, payload):
        data = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        if self.path == '/health':
            self._json(200, {'status': 'ok', 'service': 'javsp-browser-bridge',
                             'sessions': len(sessions())})
        elif self.path == '/internal/browser/sessions':
            self._json(200, {'sessions': sessions()})
        elif self.path.startswith('/internal/browser/result/'):
            log('calls.log', 'result ' + self.path)
            job = self.path[len('/internal/browser/result/'):].split('?', 1)[0]
            with lock:
                known = job in jobs()
            if not known:
                self._json(404, {'detail': '人工验证请求不存在、已过期或任务不匹配'})
                return
            payload = state / 'result_state.json'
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
            log('calls.log', 'fetch')
            with lock:
                rows = jobs()
                job_id = 'job-%d-%d' % (pid, len(rows) + 1)
                rows.append(job_id)
                (state / 'jobs.json').write_text(json.dumps(rows), encoding='utf-8')
            self._json(200, {'job_id': job_id})
        elif self.path == '/internal/browser/scopes/close':
            log('calls.log', 'scopes/close')
            self._json(200, {'ok': True})
        elif self.path.startswith('/internal/browser/sessions/') and (
                self.path.endswith('/refresh') or self.path.endswith('/extend')):
            self._json(200, {'id': 'session'})
        else:
            self._json(404, {'detail': 'not found'})

    def do_DELETE(self):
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
        if not pid_alive(parent):
            log('events.log', 'orphan-exit')
            stop_now()
            return

threading.Thread(target=watch_parent, daemon=True).start()
log('events.log', 'listening')
try:
    server.serve_forever(poll_interval=0.05)
finally:
    log('events.log', 'exit')
    server.server_close()
'''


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


def _kill_pid(pid: int) -> None:
    if pid <= 0:
        return
    if os.name == 'nt':
        subprocess.run(['taskkill', '/PID', str(pid), '/F'], capture_output=True, check=False)
        return
    with contextlib.suppress(OSError):
        os.kill(pid, getattr(signal, 'SIGKILL', signal.SIGTERM))


def _find_go() -> str:
    candidate = (os.environ.get('JAVSP_GO') or '').strip()
    if candidate and Path(candidate).is_file():
        return candidate
    for name in ('go', 'go.exe'):
        found = shutil.which(name)
        if found:
            return found
    return ''


@unittest.skipUnless(sys.platform.startswith(('win', 'linux', 'darwin')), 'desktop-independent test')
class BridgeLazyGoE2ETests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.go_binary = (os.environ.get('JAVSP_GO_BINARY') or '').strip()
        if cls.go_binary and Path(cls.go_binary).is_file():
            return
        go = _find_go()
        if not go:
            raise unittest.SkipTest('go toolchain not available (set PATH or JAVSP_GO/JAVSP_GO_BINARY)')
        cls.tmp_build = tempfile.mkdtemp(prefix='javsp-go-build-')
        cls.go_binary = str(Path(cls.tmp_build) / ('javsp-go.exe' if os.name == 'nt' else 'javsp-go'))
        env = {**os.environ, 'CGO_ENABLED': '0',
               'PATH': str(Path(go).parent) + os.pathsep + os.environ.get('PATH', '')}
        result = subprocess.run(
            [go, 'build', '-trimpath', '-buildvcs=false', '-o', cls.go_binary, '.'],
            cwd=str(ROOT / 'go'), env=env, capture_output=True, text=True, timeout=300, check=False)
        if result.returncode != 0:
            raise unittest.SkipTest(f'go build failed: {result.stderr[-400:]}')

    @classmethod
    def tearDownClass(cls):
        tmp = getattr(cls, 'tmp_build', '')
        if tmp:
            shutil.rmtree(tmp, ignore_errors=True)

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix='javsp-go-lazy-e2e-'))
        self.addCleanup(self._cleanup)
        self.state = self.tmp / 'state'
        self.state.mkdir()
        (self.state / 'fake_bridge.py').write_text(FAKE_BRIDGE, encoding='utf-8')
        self.bridge_port = _free_port()
        self.web_port = _free_port()
        self.proc = None
        self._logs = contextlib.ExitStack()
        self.addCleanup(self._logs.close)

    def _cleanup(self):
        proc, self.proc = self.proc, None
        if proc is not None and proc.poll() is None:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                with contextlib.suppress(Exception):
                    proc.wait(timeout=3)
        for pid in self._spawned_pids():
            if _pid_alive(pid):
                _kill_pid(pid)
        shutil.rmtree(self.tmp, ignore_errors=True)

    def _spawned_pids(self) -> list:
        path = self.state / 'spawns.log'
        if not path.exists():
            return []
        pids = []
        for line in path.read_text(encoding='utf-8').splitlines():
            with contextlib.suppress(ValueError):
                pids.append(int(line.strip()))
        return pids

    def _request(self, port: int, method: str, path: str, payload: Any = None,
                 timeout: float = 10.0) -> tuple[int, Any]:
        connection = http.client.HTTPConnection('127.0.0.1', port, timeout=timeout)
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

    def _start_go(self):
        env = {
            **os.environ,
            'FAKE_STATE': str(self.state),
            'JAVSP_BRIDGE_LAZY': '1',
            'JAVSP_BROWSER_BRIDGE_PORT': str(self.bridge_port),
            'JAVSP_BROWSER_BRIDGE_SCRIPT': str(self.state / 'fake_bridge.py'),
            'JAVSP_PYTHON': sys.executable,
            'JAVSP_MANUAL_BROWSER_URL': f'http://127.0.0.1:{self.bridge_port}',
            'JAVSP_BRIDGE_IDLE_SECONDS': '1',
            'JAVSP_BRIDGE_START_TIMEOUT': '10',
            'JAVSP_SIDECAR_TICK_SECONDS': '0.2',
            'JAVSP_WEB_PORT': str(self.web_port),
            'JAVSP_WEB_DATA_DIR': str(self.tmp / 'data'),
            'JAVSP_VENDOR_DIR': str(ROOT / 'vendor' / 'JavSP'),
            'DISPLAY': ':99',
            'PYTHONUNBUFFERED': '1',
        }
        log = self._logs.enter_context(
            open(self.tmp / 'go.log', 'w', encoding='utf-8'))  # noqa: SIM115 - held for Popen
        proc = subprocess.Popen(
            [self.go_binary,
             '-data-dir', str(self.tmp / 'data'),
             '-web-dir', str(ROOT / 'javsp_web' / 'web'),
             '-vendor-dir', str(ROOT / 'vendor' / 'JavSP'),
             '-novnc-dir', str(self.tmp / 'novnc'),
             '-python', sys.executable,
             '-deployment', 'exe', '-no-scheduler', '-no-task-workers'],
            cwd=str(ROOT), env=env, stdout=log, stderr=subprocess.STDOUT)
        self.proc = proc
        self.assertTrue(_wait_until(
            lambda: proc.poll() is None and self._go_health_ok(), 30),
            'javsp-go did not become ready\n' + self._go_log())
        return proc

    def _go_log(self) -> str:
        path = self.tmp / 'go.log'
        return path.read_text(encoding='utf-8', errors='replace') if path.exists() else ''

    def _go_health_ok(self) -> bool:
        try:
            status, _ = self._request(self.web_port, 'GET', '/health', timeout=1)
        except (OSError, http.client.HTTPException):
            return False
        return status == 200

    def _bridge_health(self):
        return self._request(self.bridge_port, 'GET', '/health', timeout=3)

    def _wait_bridge_ready(self, timeout=12.0):
        def ready():
            try:
                status, payload = self._bridge_health()
            except (OSError, http.client.HTTPException):
                return False
            return status == 200 and bool(payload.get('bridge_running'))
        self.assertTrue(_wait_until(ready, timeout), self._go_log())
        return _int_file(self.state / 'pid')

    def _post_fetch(self):
        started = time.monotonic()
        _status, payload = self._request(
            self.bridge_port, 'POST', '/internal/browser/fetch',
            {'token': 't', 'url': 'http://127.0.0.1/', 'timeout': 30}, timeout=10)
        return payload, time.monotonic() - started

    def test_go_managed_bridge_lifecycle_end_to_end(self):
        (self.state / 'startup_delay').write_text('0.5', encoding='utf-8')
        self._start_go()

        # 1. Idle: Go owns the loopback contract, no bridge child exists.
        status, health = self._bridge_health()
        self.assertEqual(status, 200, self._go_log())
        self.assertEqual(health['status'], 'ok')
        self.assertEqual(health['service'], 'javsp-browser-bridge')
        self.assertTrue(health['lazy'])
        self.assertFalse(health['bridge_running'])
        self.assertEqual(health['bridge_state'], 'stopped')
        for _ in range(3):
            self.assertEqual(self._bridge_health()[0], 200)
        status, sessions = self._request(self.bridge_port, 'GET', '/internal/browser/sessions')
        self.assertEqual((status, sessions), (200, {'sessions': []}))
        time.sleep(0.5)
        self.assertEqual(self._spawned_pids(), [], 'idle health/session probes must not spawn the bridge')

        # 2. Cold fetch acks a synthetic job fast; session becomes visible and
        #    the result poll maps to the bridge job ("first truly usable").
        started = time.monotonic()
        payload, ack = self._post_fetch()
        self.assertEqual(payload['job_id'][:8], 'pending-')
        self.assertLess(ack, 0.5, 'cold fetch POST must not block on bridge startup')
        status, pending = self._request(
            self.bridge_port, 'GET', f"/internal/browser/result/{payload['job_id']}?token=t")
        self.assertEqual((status, pending), (200, {'state': 'pending'}))
        first_pid = self._wait_bridge_ready()
        self.assertTrue(_wait_until(
            lambda: (self.state / 'calls.log').exists()
            and 'fetch' in (self.state / 'calls.log').read_text(encoding='utf-8'), 5),
            self._go_log())
        session = {'id': 'sess-e2e', 'scope': 'go-e2e', 'host': 'example.test',
                   'status': 'waiting', 'phase': 'waiting', 'viewable': True,
                   'needs_interaction': True, 'expires_at': 999.0,
                   'stage_started_at': 1.0, 'phase_deadline': 999.0,
                   'total_deadline': 999.0, 'terminal_reason': '', 'terminal_at': 0.0}
        (self.state / 'sessions.json').write_text(json.dumps([session]), encoding='utf-8')
        status, sessions = self._request(self.bridge_port, 'GET', '/internal/browser/sessions')
        self.assertEqual((status, sessions), (200, {'sessions': [session]}))
        (self.state / 'result_state.json').write_text(json.dumps(
            {'state': 'done', 'result': {'status': 200, 'url': 'http://127.0.0.1/',
                                         'response': '<html>ok</html>'}}),
            encoding='utf-8')
        usable = None
        deadline = time.monotonic() + 6
        while time.monotonic() < deadline:
            _, result = self._request(
                self.bridge_port, 'GET', f"/internal/browser/result/{payload['job_id']}?token=t")
            if isinstance(result, dict) and result.get('state') == 'done':
                usable = time.monotonic() - started
                break
            time.sleep(0.05)
        self.assertIsNotNone(usable, 'result poll never mapped to the bridge job')
        self.assertEqual(self._bridge_health()[1]['sessions'], 1)

        # 3. Live session blocks the 1 s idle stop; polling after it ends does
        #    not pin or restart the bridge.
        time.sleep(1.6)
        status, health = self._bridge_health()
        self.assertTrue(health['bridge_running'], 'live session must keep the bridge')
        (self.state / 'sessions.json').write_text('[]', encoding='utf-8')
        deadline = time.monotonic() + 4
        while time.monotonic() < deadline:
            self._bridge_health()
            self._request(self.bridge_port, 'GET', '/internal/browser/sessions')
            if self._bridge_health()[1].get('bridge_state') == 'stopped':
                break
            time.sleep(0.1)
        self.assertTrue(_wait_until(
            lambda: self._bridge_health()[1].get('bridge_state') == 'stopped', 4), self._go_log())
        self.assertEqual(self._spawned_pids(), [first_pid], 'polling must not spawn again')

        # 4. Crash recovery: kill the bridge child; the next fetch starts a new
        #    generation and the result poll maps again.
        _kill_pid(first_pid)
        self.assertTrue(_wait_until(lambda: not _pid_alive(first_pid), 6))
        self.assertTrue(_wait_until(
            lambda: self._bridge_health()[1].get('bridge_state') == 'stopped', 5), self._go_log())
        payload2, _ = self._post_fetch()
        self.assertTrue(payload2['job_id'].startswith('pending-'))
        second_pid = self._wait_bridge_ready()
        self.assertNotEqual(second_pid, first_pid)
        self.assertEqual(self._spawned_pids(), [first_pid, second_pid])

        # 5. Hard-kill the Go process while the bridge child runs: the child
        #    watches JAVSP_PARENT_PID and exits; no orphan remains.
        proc = self.proc
        self.assertIsNotNone(proc, 'javsp-go process missing')
        assert proc is not None
        proc.kill()
        proc.wait(timeout=10)
        self.proc = None
        self.assertTrue(_wait_until(lambda: not _pid_alive(second_pid), 8),
                        'bridge child outlived a hard-killed Go process')
        with contextlib.suppress(OSError):
            probe = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
            probe.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1 if os.name != 'nt' else 0)
            probe.bind(('127.0.0.1', self.bridge_port))
            probe.close()


def _int_file(path: Path) -> int:
    if not path.exists():
        return 0
    try:
        return int(path.read_text(encoding='utf-8').strip() or '0')
    except ValueError:
        return 0


if __name__ == '__main__':
    unittest.main()
