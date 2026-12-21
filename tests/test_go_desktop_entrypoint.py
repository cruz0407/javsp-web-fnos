"""Go preview entrypoint desktop contract (item 189 · P6-vnc).

NAS evidence: the preview container kept Xvfb, the bridge and Chromium, but the
desktop supervisor was gone and a stale /tmp/javsp-xdesktop.sock remained, so
Go's EnsureDesktop had nobody to ask for x11vnc and noVNC reported "无法连接到
服务器". docker-entrypoint-go.sh now respawns a dead supervisor and reports desktop /
bridge readiness asynchronously so HTTP binds without waiting for the Python
desktop supervisor (item 240). These tests drive the real entrypoint with fake
binaries and a real stdlib control-socket owner to pin that contract:

- one desktop supervisor owns the desktop; x11vnc is never started eagerly,
- a supervisor that dies after the display came up is respawned,
- the respawn loop stands down when another owner answers the control socket
  (single-owner semantics stay with the supervisor's own flock),
- a never-ready owner only warns asynchronously; Go still starts immediately,
- a slow desktop supervisor or bridge never delays exec javsp-go,
- the bridge keeps browser-session duty only (no desktop arguments).

POSIX-only (sh + AF_UNIX + signals); skipped on other platforms. No third-party
imports: the fakes speak the frozen control protocol with the standard library.
"""
import contextlib
import json
import os
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
ENTRYPOINT = ROOT / 'docker-entrypoint-go.sh'
# POSIX-only attributes; the suite skips on platforms without them.
AF_UNIX: int = getattr(socket, 'AF_UNIX', 1)
SIGKILL: int = getattr(signal, 'SIGKILL', 9)

FAKE_PYTHON3 = """#!/bin/sh
printf 'python3 %s\\n' "$*" >> "$STATE/calls.log"
case "$*" in
  *desktop-supervisor*)
    exec "$REAL_PYTHON" "$STATE/fake_supervisor.py" "$STATE"
    ;;
  *go_browser_bridge.py*)
    exec "$REAL_PYTHON" "$STATE/fake_bridge.py" "$STATE" "$BRIDGE_PORT"
    ;;
  "- "*)
    exec "$REAL_PYTHON" "$@"
    ;;
esac
exit 0
"""

# Stdlib stand-in for `python -m javsp_web.browser_manager --desktop-supervisor`:
# the display socket appears (fake Xvfb), the control socket answers the frozen
# protocol, and SIGTERM shuts down cleanly (socket removed). crash-once mimics
# the NAS death: display up, supervisor gone, no control socket. A control
# socket already owned by somebody else is never stolen (the real supervisor
# stands down via its flock; the fake stands down via EADDRINUSE).
FAKE_SUPERVISOR = """
import json, os, signal, socket, sys, threading, time
state = sys.argv[1]
delay = float(os.environ.get('FAKE_SUPERVISOR_DELAY') or '0')
if delay > 0:
    time.sleep(delay)
counter = os.path.join(state, 'supervisor-calls')
n = 0
if os.path.exists(counter):
    n = int(open(counter).read().strip() or '0')
with open(counter, 'w') as handle:
    handle.write(str(n + 1))
display = os.environ.get('DISPLAY', ':97')
number = display.lstrip(':').split('.')[0]
x_socket = os.path.join(os.environ['JAVSP_X11_SOCKET_DIR'], 'X' + number)
open(x_socket, 'w').close()
with open(os.path.join(state, 'spawn.log'), 'a') as handle:
    handle.write('Xvfb\\n')
with open(os.path.join(state, 'supervisor.pid'), 'w') as handle:
    handle.write(str(os.getpid()))
if n == 0 and os.path.exists(os.path.join(state, 'crash-once')):
    os._exit(1)
stopping = threading.Event()
def stop(signum, frame):
    stopping.set()
signal.signal(signal.SIGTERM, stop)
signal.signal(signal.SIGINT, stop)
server = None
if not os.path.exists(os.path.join(state, 'no-control')):
    control = os.environ['JAVSP_XDESKTOP_CONTROL']
    # The real supervisor never reaches serve_control when another owner
    # holds the desktop flock; the fake equivalent probes liveness first and
    # stands down, so a live owner's socket is never stolen.
    if os.path.exists(control):
        probe = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        probe.settimeout(1)
        try:
            probe.connect(control)
            probe.sendall(b'status\\n')
            if probe.recv(64):
                sys.exit(0)
        except OSError:
            pass
        finally:
            probe.close()
    try:
        os.unlink(control)
    except FileNotFoundError:
        pass
    server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    try:
        server.bind(control)
    except OSError:
        sys.exit(0)  # another owner already supervises this desktop
    server.listen(8)
    server.settimeout(0.2)
def answer(connection):
    with connection:
        try:
            command = connection.recv(64).decode().strip()
            if command == 'vnc-start':
                with open(os.path.join(state, 'spawn.log'), 'a') as handle:
                    handle.write('x11vnc\\n')
                reply = 'ok'
            elif command == 'status':
                reply = json.dumps({'display': display, 'vnc_started': False})
            else:
                reply = 'error unknown command'
            connection.sendall(reply.encode() + b'\\n')
        except OSError:
            pass
while not stopping.is_set():
    if server is None:
        stopping.wait(0.2)
        continue
    try:
        connection, _ = server.accept()
    except socket.timeout:
        continue
    except OSError:
        break
    threading.Thread(target=answer, args=(connection,), daemon=True).start()
if server is not None:
    server.close()
    try:
        os.unlink(os.environ['JAVSP_XDESKTOP_CONTROL'])
    except OSError:
        pass
"""

FAKE_BRIDGE = """
import json, os, signal, sys, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
delay = float(os.environ.get('FAKE_BRIDGE_DELAY') or '0')
if delay > 0:
    time.sleep(delay)
_argv = sys.argv[1:]
if '--port' in _argv:
    port = int(_argv[_argv.index('--port') + 1])
    state = os.environ.get('STATE') or os.environ.get('FAKE_STATE')
else:
    state, port = _argv[0], int(_argv[1])
with open(os.path.join(state, 'fake_bridge_spawns.log'), 'a') as handle:
    handle.write(str(os.getpid()) + '\\n')
class Handler(BaseHTTPRequestHandler):
    def _json(self, status, payload):
        body = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def do_GET(self):
        if self.path == '/health':
            self._json(200, {'status': 'ok', 'service': 'javsp-browser-bridge',
                             'sessions': 0})
        elif self.path == '/internal/browser/sessions':
            self._json(200, {'sessions': []})
        elif self.path.startswith('/internal/browser/result/'):
            self._json(200, {'state': 'pending'})
        else:
            self._json(404, {'detail': 'not found'})
    def do_POST(self):
        length = int(self.headers.get('Content-Length') or '0')
        if length:
            self.rfile.read(length)
        if self.path == '/internal/browser/fetch':
            with open(os.path.join(state, 'fake_bridge_fetches.log'), 'a') as handle:
                handle.write('fetch\\n')
            self._json(200, {'job_id': 'lazy-job'})
        elif self.path == '/internal/browser/scopes/close':
            self._json(200, {'ok': True})
        else:
            self._json(404, {'detail': 'not found'})
    def log_message(self, *args):
        pass
server = ThreadingHTTPServer(('127.0.0.1', port), Handler)
with open(os.path.join(state, 'bridge.pid'), 'w') as handle:
    handle.write(str(os.getpid()))
signal.signal(signal.SIGTERM,
              lambda *a: threading.Thread(target=server.shutdown, daemon=True).start())
server.serve_forever(poll_interval=0.1)
"""


def _free_port() -> int:
    with socket.socket() as probe:
        probe.bind(('127.0.0.1', 0))
        return probe.getsockname()[1]


def _wait_until(predicate, timeout: float, interval: float = 0.05):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        value = predicate()
        if value:
            return value
        time.sleep(interval)
    return predicate()


def _pid_alive(pid: int) -> bool:
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


class GoDesktopEntrypointTests(unittest.TestCase):
    def setUp(self):
        if os.name != 'posix':
            self.skipTest('POSIX signals/sh required')
        shell = shutil.which('sh')
        if not shell:
            self.skipTest('POSIX shell required')
        if not hasattr(socket, 'AF_UNIX'):
            self.skipTest('AF_UNIX socket required')
        self.shell = shell
        self.tmp = Path(tempfile.mkdtemp(prefix='javsp-go-entry-'))
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.state = self.tmp / 'state'
        self.state.mkdir()
        (self.tmp / 'x11').mkdir()
        # The entrypoint execs "$JAVSP_APP_DIR/javsp-go" by absolute path, so
        # the fake Go binary lives in a fake app layout, not on PATH.
        self.app_dir = self.tmp / 'app'
        (self.app_dir / 'scripts').mkdir(parents=True)
        self.control = self.tmp / 'control.sock'
        self.port = _free_port()
        fakebin = self.tmp / 'bin'
        fakebin.mkdir()
        real_python = sys.executable
        (fakebin / 'python3').write_text(
            FAKE_PYTHON3.replace('$REAL_PYTHON', real_python)
            .replace('$STATE', str(self.state)))
        (self.app_dir / 'javsp-go').write_text(
            '#!/bin/sh\nprintf "javsp-go %s\\n" "$*" >> "$STATE/go.log"\n'
            'printf "JAVSP_MANUAL_BROWSER_URL=%s\\n" "$JAVSP_MANUAL_BROWSER_URL" >> "$STATE/go.log"\n'
            'printf "JAVSP_BRIDGE_LAZY=%s\\nJAVSP_BROWSER_BRIDGE_SCRIPT=%s\\nJAVSP_BROWSER_BRIDGE_PORT=%s\\n" '
            '"$JAVSP_BRIDGE_LAZY" "$JAVSP_BROWSER_BRIDGE_SCRIPT" "$JAVSP_BROWSER_BRIDGE_PORT" >> "$STATE/go.env.log"\n'
            .replace('$STATE', str(self.state)))
        (fakebin / 'id').write_text('#!/bin/sh\necho 1000\n')
        (fakebin / 'update-ca-certificates').write_text('#!/bin/sh\nexit 0\n')
        for path in (fakebin / 'python3', self.app_dir / 'javsp-go',
                     fakebin / 'id', fakebin / 'update-ca-certificates'):
            path.chmod(0o755)
        (self.state / 'fake_supervisor.py').write_text(FAKE_SUPERVISOR)
        (self.state / 'fake_bridge.py').write_text(FAKE_BRIDGE)
        self.env = {
            **os.environ,
            'PATH': str(fakebin) + os.pathsep + os.environ.get('PATH', ''),
            'STATE': str(self.state),
            'BRIDGE_PORT': str(self.port),
            'HOME': str(self.tmp),
            'DISPLAY': ':97',
            'JAVSP_APP_DIR': str(self.app_dir),
            'JAVSP_X11_SOCKET_DIR': str(self.tmp / 'x11'),
            'JAVSP_XDESKTOP_CONTROL': str(self.control),
            'JAVSP_BROWSER_BRIDGE_PORT': str(self.port),
            'JAVSP_WEB_PORT': '8090',
            'JAVSP_PYTHON': real_python,
            # Existing P6 contract tests pin the resident layout
            # (JAVSP_BRIDGE_LAZY=0 default); the Go-managed lazy entrypoint
            # contract has its own test below.
            'JAVSP_BRIDGE_LAZY': '0',
        }
        self.env.pop('JAVSP_MANUAL_BROWSER_URL', None)
        self._owned_control = None
        self.addCleanup(self._cleanup_processes)

    # -- helpers ----------------------------------------------------------
    def run_entrypoint(self, timeout=60):
        # Orphaned background children keep pipe write ends open, so the
        # output goes to files instead of subprocess pipes.
        out = self.tmp / 'entrypoint.out'
        err = self.tmp / 'entrypoint.err'
        with open(out, 'w') as stdout, open(err, 'w') as stderr:
            result = subprocess.run([self.shell, str(ENTRYPOINT)], cwd=str(ROOT),
                                    env=self.env, stdout=stdout, stderr=stderr,
                                    timeout=timeout, check=False)
        return result, out.read_text(), err.read_text()

    def calls(self):
        log = self.state / 'calls.log'
        return log.read_text().splitlines() if log.exists() else []

    def supervisor_calls(self):
        return [line for line in self.calls() if 'desktop-supervisor' in line]

    def supervisor_count(self):
        counter = self.state / 'supervisor-calls'
        return int(counter.read_text().strip()) if counter.exists() else 0

    def spawn_log(self):
        log = self.state / 'spawn.log'
        return log.read_text().splitlines() if log.exists() else []

    def wait_pidfile(self, name, timeout=15):
        path = self.state / name
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if path.exists():
                text = path.read_text().strip()
                if text:
                    return int(text)
            time.sleep(0.05)
        self.fail(f'{name} did not appear within {timeout}s')

    def wait_file(self, path, timeout=15):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if path.exists():
                return path
            time.sleep(0.01)
        self.fail(f'{path.name} did not appear within {timeout}s')

    def wait_stderr_contains(self, needle, timeout=15):
        path = self.tmp / 'entrypoint.err'
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if path.exists() and needle in path.read_text(errors='replace'):
                return path.read_text(errors='replace')
            time.sleep(0.05)
        text = path.read_text(errors='replace') if path.exists() else ''
        self.fail(f'stderr never contained {needle!r}: {text!r}')

    def wait_desktop_ready(self, timeout=15):
        pid = self.wait_pidfile('supervisor.pid', timeout)
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            try:
                if json.loads(self.command_control('status'))['display'] == ':97':
                    return pid
            except (OSError, ValueError):
                pass
            time.sleep(0.05)
        self.fail('desktop control socket did not become ready')

    def command_control(self, text, path=None):
        connection = socket.socket(AF_UNIX, socket.SOCK_STREAM)
        connection.settimeout(3)
        connection.connect(str(path or self.control))
        try:
            connection.sendall(text.encode() + b'\n')
            return connection.recv(4096).decode().strip()
        finally:
            connection.close()

    def _take_control_ownership(self):
        """Become the answering desktop owner so the respawn loop stands down."""
        with contextlib.suppress(FileNotFoundError):
            self.control.unlink()
        server = socket.socket(AF_UNIX, socket.SOCK_STREAM)
        server.bind(str(self.control))
        server.listen(4)
        server.settimeout(0.2)
        self._owned_control = server

        def serve():
            while self._owned_control is server:
                try:
                    connection, _ = server.accept()
                except TimeoutError:
                    continue
                except OSError:
                    return
                with connection:
                    try:
                        connection.recv(64)
                        connection.sendall(b'{"display": ":97"}\n')
                    except OSError:
                        pass
        threading.Thread(target=serve, daemon=True).start()

    def _cleanup_processes(self):
        # Stop the fake supervisor, then own the control socket: the wrapper's
        # next probe is answered by us and it exits instead of respawning.
        # Scenario markers must not leak into respawned fakes.
        for marker in ('crash-once', 'no-control'):
            with contextlib.suppress(FileNotFoundError):
                (self.state / marker).unlink()
        for name in ('supervisor.pid', 'bridge.pid'):
            path = self.state / name
            if path.exists():
                try:
                    pid = int(path.read_text().strip())
                except ValueError:
                    continue
                if _pid_alive(pid):
                    with contextlib.suppress(OSError):
                        os.kill(pid, signal.SIGTERM)
        self._take_control_ownership()
        # Wait for the respawn loop to stand down: while we answer the control
        # socket, any respawned fake exits by itself (liveness probe) and the
        # wrapper's next probe is answered by us. A fake that bound the socket
        # before our ownership is killed via its pidfile. Only release the
        # socket once the start count has been stable for a grace window, so
        # no orphan supervisor can bind after cleanup.
        last_count = self.supervisor_count()
        stable_since = time.monotonic()
        deadline = time.monotonic() + 20
        while time.monotonic() < deadline:
            count = self.supervisor_count()
            if count != last_count:
                last_count = count
                stable_since = time.monotonic()
                path = self.state / 'supervisor.pid'
                if path.exists():
                    try:
                        pid = int(path.read_text().strip())
                        if _pid_alive(pid):
                            os.kill(pid, SIGKILL)
                    except (ValueError, OSError):
                        pass
            elif time.monotonic() - stable_since >= 3:
                break
            time.sleep(0.2)
        # Force-kill any straggler (e.g. a supervisor mid-respawn).
        for name in ('supervisor.pid', 'bridge.pid'):
            path = self.state / name
            if path.exists():
                try:
                    pid = int(path.read_text().strip())
                    if _pid_alive(pid):
                        os.kill(pid, SIGKILL)
                except (ValueError, OSError):
                    pass
        if self._owned_control is not None:
            self._owned_control.close()
            self._owned_control = None
        with contextlib.suppress(OSError):
            self.control.unlink()

    # -- tests ------------------------------------------------------------
    def test_one_owner_bridge_and_go_with_no_eager_vnc(self):
        result, _, stderr = self.run_entrypoint()
        self.assertEqual(result.returncode, 0, stderr)
        self.wait_desktop_ready()
        self.wait_pidfile('bridge.pid')
        time.sleep(0.4)  # let the async readiness watchdog finish its probes
        stderr = (self.tmp / 'entrypoint.err').read_text()
        self.assertNotIn('did not become ready', stderr)
        self.assertEqual(len(self.supervisor_calls()), 1, self.calls())
        bridge_calls = [line for line in self.calls() if 'go_browser_bridge.py' in line]
        self.assertEqual(len(bridge_calls), 1, self.calls())
        # The bridge keeps browser-session duty only: no desktop arguments.
        self.assertTrue(bridge_calls[0].endswith('scripts/go_browser_bridge.py'), bridge_calls)
        go_log = (self.state / 'go.log').read_text().splitlines()
        self.assertEqual(len(go_log), 2, go_log)
        self.assertIn('--deployment docker', go_log[0])
        self.assertEqual(go_log[1], f'JAVSP_MANUAL_BROWSER_URL=http://127.0.0.1:{self.port}')
        # Resident mode (JAVSP_BRIDGE_LAZY=0): the entrypoint itself spawned
        # the bridge process in the background; Go starts before it is ready
        # and the async watchdog reports readiness without blocking exec.
        self.assertTrue((self.state / 'fake_bridge_spawns.log').exists(), self.calls())
        self.assertEqual(
            len((self.state / 'fake_bridge_spawns.log').read_text().splitlines()), 1)
        self.assertTrue((self.state / 'bridge.pid').exists())
        self.assertNotIn('managed on demand by javsp-go', stderr)
        # Xvfb up, x11vnc only on demand: nothing asked yet.
        self.assertIn('Xvfb', self.spawn_log())
        self.assertNotIn('x11vnc', self.spawn_log())
        status = json.loads(self.command_control('status'))
        self.assertEqual(status['display'], ':97')
        self.assertEqual(self.command_control('vnc-start'), 'ok')
        self.assertIn('x11vnc', self.spawn_log())

    def test_dead_supervisor_is_respawned_and_desktop_becomes_ready(self):
        (self.state / 'crash-once').write_text('1')
        result, _, stderr = self.run_entrypoint()
        self.assertEqual(result.returncode, 0, stderr)
        deadline = time.monotonic() + 15
        while self.supervisor_count() < 2 and time.monotonic() < deadline:
            time.sleep(0.05)
        self.assertEqual(self.supervisor_count(), 2, self.calls())
        self.wait_desktop_ready()
        time.sleep(0.4)
        self.assertNotIn('did not become ready',
                         (self.tmp / 'entrypoint.err').read_text())
        self.assertEqual(self.spawn_log().count('Xvfb'), 2)
        self.assertNotIn('x11vnc', self.spawn_log())
        self.assertEqual(json.loads(self.command_control('status'))['display'], ':97')

    def test_respawn_loop_stands_down_when_another_owner_answers(self):
        result, _, stderr = self.run_entrypoint()
        self.assertEqual(result.returncode, 0, stderr)
        self.assertEqual(self.supervisor_count(), 1)
        pid = self.wait_pidfile('supervisor.pid')
        self.wait_desktop_ready()
        # Kill the owner without cleanup (NAS state: stale socket, no owner).
        os.kill(pid, SIGKILL)
        deadline = time.monotonic() + 5
        while _pid_alive(pid) and time.monotonic() < deadline:
            time.sleep(0.05)
        self._take_control_ownership()
        # The wrapper may respawn once before our ownership is visible; the
        # fake supervisor refuses to steal a bound socket, and the next probe
        # is answered by us, so the loop must settle at <= 2 starts.
        deadline = time.monotonic() + 12
        settled = 0
        while time.monotonic() < deadline:
            count = self.supervisor_count()
            self.assertLessEqual(count, 2, self.calls())
            if count >= 1:
                settled += 1
            if settled >= 6 and count <= 2:
                break
            time.sleep(0.5)
        self.assertLessEqual(self.supervisor_count(), 2, self.calls())
        self.assertEqual(self.command_control('status'), '{"display": ":97"}')

    def test_missing_owner_only_warns_and_go_still_starts(self):
        (self.state / 'no-control').write_text('1')
        started = time.monotonic()
        result, _, stderr = self.run_entrypoint(timeout=90)
        elapsed = time.monotonic() - started
        self.assertEqual(result.returncode, 0, stderr)
        # Go must not wait for the never-ready desktop supervisor (10s gate).
        self.assertLess(elapsed, 5.0, elapsed)
        stderr = self.wait_stderr_contains('did not become ready', timeout=15)
        self.assertIn('desktop supervisor', stderr)
        go_log = (self.state / 'go.log').read_text().splitlines()
        self.assertEqual(len(go_log), 2, go_log)
        self.assertEqual(go_log[1], f'JAVSP_MANUAL_BROWSER_URL=http://127.0.0.1:{self.port}')

    def _start_and_time_go(self):
        out = self.tmp / 'entrypoint.out'
        err = self.tmp / 'entrypoint.err'
        with open(out, 'w') as stdout, open(err, 'w') as stderr:
            started = time.monotonic()
            process = subprocess.Popen([self.shell, str(ENTRYPOINT)], cwd=str(ROOT),
                                       env=self.env, stdout=stdout, stderr=stderr)
            self.wait_file(self.state / 'go.log', timeout=4)
            elapsed = time.monotonic() - started
        self.addCleanup(lambda: process.poll() is None and process.kill())
        return elapsed

    def test_go_exec_is_not_blocked_by_slow_desktop_and_bridge(self):
        # Reproduces item 240: the Python desktop supervisor and resident
        # bridge need seconds before Xvfb/control/health are ready. Go must
        # already be exec'd (HTTP binds) before either of them exists.
        self.env.update({
            'FAKE_SUPERVISOR_DELAY': '2',
            'FAKE_BRIDGE_DELAY': '2',
        })
        elapsed = self._start_and_time_go()
        self.assertLess(elapsed, 1.5, elapsed)
        self.assertFalse((self.tmp / 'x11' / 'X97').exists(),
                         'Xvfb must still be starting when Go is exec\'d')
        self.assertFalse((self.state / 'bridge.pid').exists(),
                         'bridge must still be starting when Go is exec\'d')
        self.wait_desktop_ready(timeout=10)
        self.wait_pidfile('bridge.pid', timeout=10)
        time.sleep(0.5)
        stderr = (self.tmp / 'entrypoint.err').read_text()
        self.assertNotIn('did not become ready', stderr)

    def test_lazy_bridge_is_managed_by_go_and_entrypoint_spawns_no_python_gateway(self):
        # Go-managed opt-in mode: the entrypoint keeps the necessary desktop
        # supervision, does NOT spawn the bridge or a Python gateway, never
        # gates exec on the desktop or 8095 readiness, and hands
        # JAVSP_BRIDGE_LAZY / bridge script / URL to javsp-go.
        self.env.update({
            'JAVSP_BRIDGE_LAZY': '1',
            'JAVSP_BROWSER_BRIDGE_SCRIPT': str(self.state / 'fake_bridge.py'),
            'FAKE_SUPERVISOR_DELAY': '2',
        })
        elapsed = self._start_and_time_go()
        self.assertLess(elapsed, 1.5, elapsed)
        self.assertFalse((self.tmp / 'x11' / 'X97').exists(),
                         'lazy entrypoint must not wait for Xvfb before exec')
        self.wait_desktop_ready(timeout=10)
        time.sleep(0.5)
        stderr = (self.tmp / 'entrypoint.err').read_text()
        self.assertEqual(len(self.supervisor_calls()), 1, self.calls())
        self.assertEqual(self.spawn_log().count('Xvfb'), 1)
        self.assertIn('managed on demand by javsp-go', stderr)
        self.assertNotIn('did not become ready', stderr)
        # Lazy mode (JAVSP_BRIDGE_LAZY=1): the entrypoint leaves the bridge to
        # javsp-go. No bridge child was spawned and no 8095 readiness probe
        # against 127.0.0.1:$JAVSP_BROWSER_BRIDGE_PORT ever ran (Go binds that
        # port in-process after exec).
        self.assertFalse(any('go_browser_bridge.py' in line for line in self.calls()),
                         self.calls())
        self.assertFalse(any(line == f'python3 - {self.port}' for line in self.calls()),
                         self.calls())
        self.assertFalse((self.state / 'fake_bridge_spawns.log').exists())
        self.assertFalse((self.state / 'bridge.pid').exists())
        # Neither the bridge nor any Python gateway is started by the entrypoint.
        python_calls = self.calls()
        self.assertFalse(any('go_browser_bridge.py' in line for line in python_calls), python_calls)
        self.assertFalse(any('gateway' in line for line in python_calls), python_calls)
        go_log = (self.state / 'go.log').read_text().splitlines()
        self.assertEqual(len(go_log), 2, go_log)
        self.assertIn('--deployment docker', go_log[0])
        self.assertEqual(go_log[1], f'JAVSP_MANUAL_BROWSER_URL=http://127.0.0.1:{self.port}')
        env_log = (self.state / 'go.env.log').read_text().splitlines()
        self.assertIn('JAVSP_BRIDGE_LAZY=1', env_log)
        self.assertIn(f'JAVSP_BROWSER_BRIDGE_SCRIPT={self.state / "fake_bridge.py"}', env_log)
        self.assertIn(f'JAVSP_BROWSER_BRIDGE_PORT={self.port}', env_log)

if __name__ == '__main__':
    unittest.main()
