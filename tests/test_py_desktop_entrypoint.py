"""Production (Python) entrypoint desktop contract (item 189 · P18).

NAS evidence (same failure the Go preview hit in P6): the desktop supervisor is
started once with ``&``, so a supervisor killed after boot (crash / OOM) leaves
Xvfb running and a stale ``/tmp/javsp-xdesktop.sock`` behind with nobody to ask
for x11vnc — every remote-browser open stays "启动失败" for the rest of the
container's life. ``docker-entrypoint.sh`` now respawns a dead supervisor with
bounded backoff, keeps the single-owner flock/lease semantics (the wrapper
stands down when another owner already answers the control socket) and gates
readiness on that socket warning-only.

These tests drive the real entrypoint with fake binaries and a real stdlib
control-socket owner to pin that contract:

- one desktop supervisor owns the desktop; x11vnc is never started eagerly,
- a supervisor that dies after the display came up is respawned,
- the respawn loop stands down when another owner answers the control socket
  (single-owner semantics stay with the supervisor's own flock),
- a never-ready owner only warns; the web app still starts.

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
ENTRYPOINT = ROOT / 'docker-entrypoint.sh'
# POSIX-only attributes; the suite skips on platforms without them.
AF_UNIX: int = getattr(socket, 'AF_UNIX', 1)
SIGKILL: int = getattr(signal, 'SIGKILL', 9)

# The production entrypoint calls `python` (the image's interpreter). The fake
# dispatcher logs every call, runs the desktop supervisor through a stdlib
# stand-in, forwards the heredoc probes to the real interpreter and lets the web
# app ("app_supervisor") return immediately instead of serving forever.
FAKE_PYTHON = """#!/bin/sh
printf 'python %s\\n' "$*" >> "$STATE/calls.log"
case "$*" in
  *desktop-supervisor*)
    exec "$REAL_PYTHON" "$STATE/fake_supervisor.py" "$STATE"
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
# stands down via its flock; the fake stands down via a liveness probe).
FAKE_SUPERVISOR = """
import json, os, signal, socket, sys, threading
state = sys.argv[1]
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
    # The real supervisor never reaches serve_control when another owner holds
    # the desktop flock; the fake equivalent probes liveness first and stands
    # down, so a live owner's socket is never stolen.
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


def _pid_alive(pid: int) -> bool:
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


class PyDesktopEntrypointTests(unittest.TestCase):
    def setUp(self):
        if os.name != 'posix':
            self.skipTest('POSIX signals/sh required')
        shell = shutil.which('sh')
        if not shell:
            self.skipTest('POSIX shell required')
        if not hasattr(socket, 'AF_UNIX'):
            self.skipTest('AF_UNIX socket required')
        self.shell = shell
        self.tmp = Path(tempfile.mkdtemp(prefix='javsp-py-entry-'))
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.state = self.tmp / 'state'
        self.state.mkdir()
        (self.tmp / 'x11').mkdir()
        self.control = self.tmp / 'control.sock'
        fakebin = self.tmp / 'bin'
        fakebin.mkdir()
        (fakebin / 'python').write_text(
            FAKE_PYTHON.replace('$REAL_PYTHON', sys.executable)
            .replace('$STATE', str(self.state)))
        (fakebin / 'id').write_text('#!/bin/sh\necho 1000\n')
        (fakebin / 'update-ca-certificates').write_text('#!/bin/sh\nexit 0\n')
        for path in (fakebin / 'python', fakebin / 'id', fakebin / 'update-ca-certificates'):
            path.chmod(0o755)
        (self.state / 'fake_supervisor.py').write_text(FAKE_SUPERVISOR)
        self.env = {
            **os.environ,
            'PATH': str(fakebin) + os.pathsep + os.environ.get('PATH', ''),
            'STATE': str(self.state),
            'HOME': str(self.tmp),
            'DISPLAY': ':97',
            'JAVSP_X11_SOCKET_DIR': str(self.tmp / 'x11'),
            'JAVSP_XDESKTOP_CONTROL': str(self.control),
        }
        self._owned_control = None
        self.addCleanup(self._cleanup_processes)

    # -- helpers ----------------------------------------------------------
    def run_entrypoint(self, timeout=60):
        # Orphaned background children keep pipe write ends open, so the output
        # goes to files instead of subprocess pipes.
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

    def app_calls(self):
        return [line for line in self.calls() if 'app_supervisor' in line]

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
        pidfile = self.state / 'supervisor.pid'
        if pidfile.exists():
            try:
                pid = int(pidfile.read_text().strip())
            except ValueError:
                pid = 0
            if pid and _pid_alive(pid):
                with contextlib.suppress(OSError):
                    os.kill(pid, signal.SIGTERM)
        self._take_control_ownership()
        # Wait for the respawn loop to stand down: while we answer the control
        # socket, any respawned fake exits by itself (liveness probe) and the
        # wrapper's next probe is answered by us. Only release the socket once
        # the start count has been stable for a grace window, so no orphan
        # supervisor can bind after cleanup.
        last_count = self.supervisor_count()
        stable_since = time.monotonic()
        deadline = time.monotonic() + 20
        while time.monotonic() < deadline:
            count = self.supervisor_count()
            if count != last_count:
                last_count = count
                stable_since = time.monotonic()
                if pidfile.exists():
                    try:
                        pid = int(pidfile.read_text().strip())
                        if _pid_alive(pid):
                            os.kill(pid, SIGKILL)
                    except (ValueError, OSError):
                        pass
            elif time.monotonic() - stable_since >= 3:
                break
            time.sleep(0.2)
        # Force-kill any straggler (e.g. a supervisor mid-respawn).
        if pidfile.exists():
            try:
                pid = int(pidfile.read_text().strip())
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
    def test_one_owner_supervisor_and_app_with_no_eager_vnc(self):
        result, _, stderr = self.run_entrypoint()
        self.assertEqual(result.returncode, 0, stderr)
        self.assertNotIn('did not become ready', stderr)
        self.assertEqual(len(self.supervisor_calls()), 1, self.calls())
        self.assertEqual(len(self.app_calls()), 1, self.calls())
        # Xvfb up, x11vnc only on demand: nothing asked yet.
        self.assertIn('Xvfb', self.spawn_log())
        self.assertNotIn('x11vnc', self.spawn_log())
        status = json.loads(self.command_control('status'))
        self.assertEqual(status['display'], ':97')
        self.assertEqual(self.command_control('vnc-start'), 'ok')
        self.assertIn('x11vnc', self.spawn_log())

    def test_dead_supervisor_is_respawned_and_ready_gate_passes(self):
        (self.state / 'crash-once').write_text('1')
        result, _, stderr = self.run_entrypoint()
        self.assertEqual(result.returncode, 0, stderr)
        self.assertNotIn('did not become ready', stderr)
        self.assertEqual(self.supervisor_count(), 2, self.calls())
        self.assertEqual(self.spawn_log().count('Xvfb'), 2)
        self.assertNotIn('x11vnc', self.spawn_log())
        self.assertEqual(len(self.app_calls()), 1, self.calls())
        self.assertEqual(json.loads(self.command_control('status'))['display'], ':97')

    def test_respawn_loop_stands_down_when_another_owner_answers(self):
        result, _, stderr = self.run_entrypoint()
        self.assertEqual(result.returncode, 0, stderr)
        self.assertEqual(self.supervisor_count(), 1)
        pid = self.wait_pidfile('supervisor.pid')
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

    def test_missing_owner_only_warns_and_the_app_still_starts(self):
        (self.state / 'no-control').write_text('1')
        result, _, stderr = self.run_entrypoint(timeout=90)
        self.assertEqual(result.returncode, 0, stderr)
        self.assertIn('desktop supervisor', stderr)
        self.assertIn('did not become ready', stderr)
        self.assertEqual(len(self.app_calls()), 1, self.calls())


if __name__ == '__main__':
    unittest.main()
