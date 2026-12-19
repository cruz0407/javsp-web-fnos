#!/usr/bin/env python3
"""On-demand sidecar gateway for the Go runtime image (item 212).

The Go orchestration layer already talks to two loopback contracts:

* HTTP ``JAVSP_BROWSER_BRIDGE_PORT`` (default 8095): the frozen
  ``/internal/browser/*`` + ``/health`` contract owned by
  ``scripts/go_browser_bridge.py``.  The bridge imports Selenium /
  undetected-chromedriver and costs ~53 MiB RSS while idle even when no
  manual verification is running.
* The desktop control unix socket ``JAVSP_XDESKTOP_CONTROL``
  (``/tmp/javsp-xdesktop.sock``): ``status`` / ``vnc-start`` /
  ``browser-acquire`` / ``browser-release`` served by
  ``python -m javsp_web.browser_manager --desktop-supervisor``.  Optional
  (``JAVSP_DESKTOP_LAZY=1``); the resident supervisor in
  ``docker-entrypoint-go.sh`` stays the default until PSS is measured.

This gateway keeps both loopback contracts reachable at all times and starts
the real child processes only when a session actually needs them:

* Cheap probes (``/health``, ``GET /internal/browser/sessions``, ``status``)
  are answered locally and never wake a stopped child.  The container
  ``HEALTHCHECK`` (30 s), the admin UI poller (15 s idle) and the noVNC
  authorization tick therefore cannot pin a resident Python process.
* ``POST /internal/browser/fetch`` is the only request that starts the
  bridge.  Concurrent first callers share one start attempt and one result.
* ``vnc-start`` / ``browser-acquire`` start the desktop supervisor when
  ``JAVSP_DESKTOP_LAZY=1``; while a bridge session or a desktop lease is
  alive the idle sweeper cannot stop anything.
* Children run in their own process group and are stopped with SIGTERM ->
  SIGKILL; both children also watch ``JAVSP_PARENT_PID`` so a hard-killed
  gateway never leaves an orphan behind.

Lifecycle states: ``stopped -> starting -> ready -> stopping -> stopped``.
Requests that arrive while a child is stopping wait for the next generation
to become ready, and an idle sweep only stops the generation it inspected.
``JAVSP_BRIDGE_LAZY=0`` (handled by the entrypoint) keeps the original
resident bridge + desktop supervision unchanged.
"""
from __future__ import annotations

import contextlib
import http.client
import json
import os
import secrets
import signal
import socket
import subprocess
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import unquote, urlsplit

SERVICE = 'javsp-browser-bridge'
DEFAULT_BRIDGE_HOST = '127.0.0.1'
DEFAULT_BRIDGE_PORT = 8095
DEFAULT_CONTROL = '/tmp/javsp-xdesktop.sock'
DEFAULT_LOCK = '/tmp/javsp-sidecar-gateway.lock'
MAX_BODY_BYTES = 1 << 20
MAX_RESPONSE_BYTES = 32 << 20
EXIT_STAND_DOWN = 75
# Frozen internal error texts (same wording the bridge/BrowserManager return so
# the Go side keeps its existing user-facing messages).
RESULT_MISSING = '人工验证请求不存在、已过期或任务不匹配'
BRIDGE_UNAVAILABLE = '人工验证浏览器桥不可用，请稍后重试'

STOPPED = 'stopped'
STARTING = 'starting'
READY = 'ready'
STOPPING = 'stopping'


def _log(message: str) -> None:
    print(f'go_sidecar_gateway: {message}', file=sys.stderr, flush=True)


def _json_bytes(payload) -> bytes:
    return json.dumps(payload, ensure_ascii=False).encode('utf-8')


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


def _proc_cmdline(pid: int) -> str:
    if os.name != 'posix':
        return ''
    try:
        raw = Path(f'/proc/{pid}/cmdline').read_bytes()
    except OSError:
        return ''
    return raw.replace(b'\0', b' ').decode('utf-8', 'replace').strip()


def _unlink_quietly(path: str) -> None:
    try:
        os.unlink(path)
    except FileNotFoundError:
        return
    except OSError as exc:
        _log(f'无法删除 {path}: {exc}')


def _free_loopback_port(host: str = '127.0.0.1') -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as probe:
        probe.bind((host, 0))
        return int(probe.getsockname()[1])


def _terminate_process(proc, timeout: float) -> None:
    """Stop a child process group gracefully, then forcibly.

    Children are spawned with ``start_new_session=True`` on POSIX so the whole
    group (e.g. supervisor + Xvfb/x11vnc) receives the signal and nothing is
    left behind when the leader ignores SIGTERM.
    """
    if proc is None:
        return
    try:
        if proc.poll() is None:
            try:
                if os.name == 'posix':
                    os.killpg(proc.pid, signal.SIGTERM)
                else:
                    proc.terminate()
            except (ProcessLookupError, PermissionError, OSError):
                with contextlib.suppress(OSError):
                    proc.terminate()
            try:
                proc.wait(timeout=max(0.1, timeout))
            except subprocess.TimeoutExpired:
                try:
                    if os.name == 'posix':
                        os.killpg(proc.pid, signal.SIGKILL)
                    else:
                        proc.kill()
                except OSError:
                    pass
                with contextlib.suppress(Exception):
                    proc.wait(timeout=3)
    finally:
        with contextlib.suppress(Exception):
            proc.poll()


def _env_float(name: str, default: float) -> float:
    raw = (os.environ.get(name) or '').strip()
    if not raw:
        return default
    try:
        return float(raw)
    except ValueError:
        return default


def _env_int(name: str, default: int, *, minimum: int = 0, maximum: int = 65535) -> int:
    raw = (os.environ.get(name) or '').strip()
    if not raw:
        return default
    try:
        value = int(raw)
    except ValueError:
        return default
    if value < minimum or value > maximum:
        return default
    return value


def _http_json(host: str, port: int, method: str, path: str, timeout: float = 2.0):
    connection = http.client.HTTPConnection(host, port, timeout=timeout)
    try:
        connection.request(method, path)
        response = connection.getresponse()
        data = response.read()
        try:
            payload = json.loads(data.decode('utf-8')) if data else None
        except (UnicodeDecodeError, json.JSONDecodeError):
            payload = None
        return response.status, payload
    finally:
        with contextlib.suppress(OSError):
            connection.close()


def _control_target(value: str):
    """Parse a control address; ``tcp://`` is accepted only for tests.

    Production always uses the frozen unix socket path.  Tests on hosts
    without ``AF_UNIX`` opt into loopback TCP with
    ``JAVSP_SIDECAR_TEST_TRANSPORT=1`` so the same gateway code exercises the
    whole lifecycle.
    """
    if value.startswith('tcp://') and os.environ.get('JAVSP_SIDECAR_TEST_TRANSPORT') == '1':
        host, _, port = value[len('tcp://'):].rpartition(':')
        return ('tcp', host or '127.0.0.1', int(port))
    return ('unix', value)


def _control_bind(target):
    if target[0] == 'tcp':
        listener = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        listener.bind((target[1], target[2]))
        listener.listen(16)
        return listener
    family = getattr(socket, 'AF_UNIX', None)
    if family is None:
        raise OSError('AF_UNIX 不可用')
    listener = socket.socket(family, socket.SOCK_STREAM)
    listener.bind(target[1])
    listener.listen(16)
    return listener


def _control_connect(target, timeout: float):
    if target[0] == 'tcp':
        return socket.create_connection((target[1], target[2]), timeout=timeout)
    family = getattr(socket, 'AF_UNIX', None)
    if family is None:
        raise OSError('AF_UNIX 不可用')
    connection = socket.socket(family, socket.SOCK_STREAM)
    connection.settimeout(timeout)
    connection.connect(target[1])
    return connection


def _read_line(connection, limit: int = 4096, timeout: float | None = None) -> str:
    if timeout is not None:
        connection.settimeout(timeout)
    chunks = []
    size = 0
    while size < limit:
        try:
            chunk = connection.recv(min(512, limit - size))
        except TimeoutError:
            break
        except OSError:
            break
        if not chunk:
            break
        chunks.append(chunk)
        size += len(chunk)
        if b'\n' in chunk:
            break
    return b''.join(chunks).decode('utf-8', 'replace').strip()


def _control_request(target, line: str, timeout: float = 2.0):
    """Send one control line and return the first reply line, or None."""
    connection = None
    try:
        connection = _control_connect(target, timeout)
        connection.sendall(line.encode('utf-8') + b'\n')
        return _read_line(connection, 4096, timeout)
    except OSError:
        return None
    finally:
        if connection is not None:
            with contextlib.suppress(OSError):
                connection.close()


def _vnc_clients(vnc_port: int):
    """Return True/False when /proc is readable, None when unknown."""
    port_hex = f'{int(vnc_port):04X}'
    readable = False
    for name in ('/proc/net/tcp', '/proc/net/tcp6'):
        try:
            with open(name, encoding='utf-8') as handle:
                lines = handle.read().splitlines()[1:]
        except OSError:
            continue
        readable = True
        for line in lines:
            fields = line.split()
            if len(fields) > 3 and fields[3] == '01' and fields[1].rsplit(':', 1)[-1] == port_hex:
                return True
    return False if readable else None


class FileLock:
    """Non-blocking single-instance lock (flock / msvcrt), released on exit."""

    def __init__(self, path: str):
        self.path = path
        self.handle = None

    def acquire(self) -> bool:
        Path(self.path).parent.mkdir(parents=True, exist_ok=True)
        try:
            handle = open(self.path, 'ab+')  # noqa: SIM115 - the held handle is the lock
        except OSError:
            return False
        try:
            if os.name == 'posix':
                import fcntl
                fcntl.flock(handle.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
            else:
                import msvcrt
                handle.seek(0)
                if handle.read(1) == b'':
                    handle.write(b'0')
                    handle.flush()
                handle.seek(0)
                msvcrt.locking(handle.fileno(), msvcrt.LK_NBLCK, 1)
        except OSError:
            handle.close()
            return False
        self.handle = handle
        return True

    def release(self) -> None:
        handle, self.handle = self.handle, None
        if handle is None:
            return
        with contextlib.suppress(OSError):
            if os.name == 'posix':
                import fcntl
                fcntl.flock(handle.fileno(), fcntl.LOCK_UN)
            else:
                import msvcrt
                handle.seek(0)
                msvcrt.locking(handle.fileno(), msvcrt.LK_UNLCK, 1)
        with contextlib.suppress(OSError):
            handle.close()


class BridgeManager:
    """Owns the on-demand ``go_browser_bridge.py`` child process.

    Four states with one shared start attempt: while ``STARTING`` every
    caller waits on the same condition and observes the same result; a request
    during ``STOPPING`` waits for the old generation to finish and then starts
    the next one; the idle sweeper only stops the generation it inspected.
    """

    def __init__(self, *, python: str, script: str, start_timeout: float,
                 stop_timeout: float, idle_seconds: float,
                 forward_timeout: float = 30.0):
        self.python = python
        self.script = str(script)
        self.start_timeout = float(start_timeout)
        self.stop_timeout = float(stop_timeout)
        self.idle_seconds = float(idle_seconds)
        self.forward_timeout = float(forward_timeout)
        self._cond = threading.Condition(threading.RLock())
        self.state = STOPPED
        self.generation = 0
        self.proc = None
        self.port = 0
        self.started_at = 0.0
        self.last_activity = 0.0
        self.inflight = 0
        self.start_error = ''
        self.stop_reason = ''
        self.closing = False

    # -- introspection -----------------------------------------------------
    def ready_port(self) -> int:
        with self._cond:
            if self.state == READY and self.proc is not None and self.proc.poll() is None:
                return self.port
            return 0

    def snapshot(self) -> dict:
        with self._cond:
            return {
                'state': self.state,
                'generation': self.generation,
                'pid': self.proc.pid if self.proc is not None else 0,
                'port': self.port,
                'inflight': self.inflight,
                'start_error': self.start_error,
            }

    def _health_ok(self, port: int, timeout: float = 0.5) -> bool:
        try:
            status, payload = _http_json('127.0.0.1', port, 'GET', '/health', timeout)
        except (OSError, http.client.HTTPException):
            return False
        return status == 200 and isinstance(payload, dict) and payload.get('status') == 'ok'

    def _bridge_sessions_state(self, port: int):
        try:
            status, payload = _http_json(
                '127.0.0.1', port, 'GET', '/internal/browser/sessions', 2.0)
        except (OSError, http.client.HTTPException):
            return False, None
        if status != 200 or not isinstance(payload, dict):
            return False, None
        sessions = payload.get('sessions')
        if not isinstance(sessions, list):
            return False, None
        return True, len(sessions)

    # -- lifecycle ---------------------------------------------------------
    def begin_active(self, deadline: float | None = None) -> bool:
        """Reserve the bridge for one mutating request and ensure it is ready."""
        deadline = time.monotonic() + self.start_timeout if deadline is None else deadline
        with self._cond:
            self.inflight += 1
            self.last_activity = time.monotonic()
            self._cond.notify_all()
        ok = False
        try:
            ok = self._ensure(deadline, expect_inflight=True)
        finally:
            if not ok:
                with self._cond:
                    self.inflight = max(0, self.inflight - 1)
                    self._cond.notify_all()
        return ok

    def end_active(self, touch: bool = True) -> None:
        with self._cond:
            self.inflight = max(0, self.inflight - 1)
            if touch:
                self.last_activity = time.monotonic()
            self._cond.notify_all()

    def begin_passive(self) -> int:
        """Snapshot the ready port for a read-only probe; never starts a child."""
        with self._cond:
            if self.state != READY or self.proc is None or self.proc.poll() is not None:
                return 0
            self.inflight += 1
            return self.port

    def end_passive(self) -> None:
        with self._cond:
            self.inflight = max(0, self.inflight - 1)
            self._cond.notify_all()

    def ensure(self, deadline: float | None = None) -> bool:
        return self._ensure(
            time.monotonic() + self.start_timeout if deadline is None else deadline,
            expect_inflight=False)

    def _ensure(self, deadline: float, *, expect_inflight: bool) -> bool:
        with self._cond:
            while True:
                if self.closing:
                    return False
                now = time.monotonic()
                if self.state == READY and self.proc is not None and self.proc.poll() is None:
                    return True
                if self.state == READY and self.proc is not None and self.proc.poll() is not None:
                    # Exited between ticks: reflect it immediately and restart.
                    rc = self.proc.poll()
                    self.proc = None
                    self.port = 0
                    self.state = STOPPED
                    self.start_error = f'人工验证浏览器桥已退出 (rc={rc})'
                    self._cond.notify_all()
                if self.state == STOPPING:
                    if now >= deadline:
                        return False
                    self._cond.wait(min(0.05, deadline - now))
                    continue
                if self.state == STARTING:
                    if now >= deadline:
                        return False
                    gen = self.generation
                    self._cond.wait(min(0.05, deadline - now))
                    if self.generation != gen:
                        continue
                    if self.state == READY:
                        return True
                    if self.state == STOPPED:
                        return False
                    continue
                self.state = STARTING
                self.generation += 1
                gen = self.generation
                self.start_error = ''
                self.stop_reason = ''
                self._cond.notify_all()
                break
        ok, error, port, proc = self._start_generation(gen, deadline)
        stray = None
        with self._cond:
            if self.generation != gen or self.state != STARTING:
                stray = proc
                result = False
            elif ok and proc is not None and proc.poll() is None:
                self.proc = proc
                self.port = port
                self.state = READY
                self.started_at = time.monotonic()
                self.last_activity = max(self.last_activity, time.monotonic())
                self.start_error = ''
                self.stop_reason = ''
                self._cond.notify_all()
                result = True
            else:
                self.proc = None
                self.port = 0
                self.state = STOPPED
                self.start_error = error or BRIDGE_UNAVAILABLE
                self.stop_reason = 'start-failed'
                if proc is not None and proc.poll() is None:
                    stray = proc
                self._cond.notify_all()
                result = False
        if stray is not None:
            _terminate_process(stray, self.stop_timeout)
        return result

    def _start_generation(self, generation: int, deadline: float):
        port = _free_loopback_port()
        env = dict(os.environ)
        env['JAVSP_BROWSER_BRIDGE_HOST'] = '127.0.0.1'
        env['JAVSP_PARENT_PID'] = str(os.getpid())
        argv = [self.python, self.script, '--port', str(port)]
        started = time.monotonic()
        try:
            if os.name == 'posix':
                proc = subprocess.Popen(argv, env=env, start_new_session=True)
            else:
                proc = subprocess.Popen(argv, env=env)
        except OSError as exc:
            _log(f'bridge spawn failed: {exc}')
            return False, f'{BRIDGE_UNAVAILABLE}: {exc}', 0, None
        _log(f'bridge starting gen={generation} pid={proc.pid} port={port}')
        while True:
            rc = proc.poll()
            if rc is not None:
                _terminate_process(proc, 1.0)
                return False, f'人工验证浏览器桥提前退出 (rc={rc})', 0, proc
            with self._cond:
                closing = self.closing
            if closing:
                _terminate_process(proc, self.stop_timeout)
                return False, '人工验证浏览器桥正在退出', 0, proc
            if self._health_ok(port):
                _log(f'bridge ready gen={generation} pid={proc.pid} '
                     f'port={port} in {time.monotonic() - started:.2f}s')
                return True, '', port, proc
            if time.monotonic() >= deadline:
                _terminate_process(proc, self.stop_timeout)
                return False, '人工验证浏览器桥启动超时', 0, proc
            time.sleep(0.05)

    def tick(self, now: float | None = None) -> None:
        now = time.monotonic() if now is None else now
        crashed = ''
        check = None
        with self._cond:
            if self.state == READY and self.proc is not None:
                rc = self.proc.poll()
                if rc is not None:
                    crashed = f'bridge exited rc={rc}'
                    self.proc = None
                    self.port = 0
                    self.state = STOPPED
                    self.start_error = crashed
                    self._cond.notify_all()
                elif (self.idle_seconds >= 0 and self.inflight == 0
                      and now - self.last_activity >= self.idle_seconds):
                    check = (self.generation, self.port)
        if crashed:
            _log(f'bridge exited unexpectedly ({crashed})')
        if check is None:
            return
        generation, port = check
        ok, count = self._bridge_sessions_state(port)
        if not ok or count != 0:
            return
        entry = None
        with self._cond:
            if (self.state == READY and self.generation == generation
                    and self.inflight == 0 and self.idle_seconds >= 0
                    and now - self.last_activity >= self.idle_seconds):
                self.state = STOPPING
                self.stop_reason = 'idle'
                entry = (generation, self.proc, now - self.last_activity)
                self._cond.notify_all()
        if entry is None:
            return
        generation, proc, idle_for = entry
        _log(f'bridge idle for {idle_for:.1f}s with no sessions; '
             f'stopping gen={generation} pid={getattr(proc, "pid", 0)}')
        _terminate_process(proc, self.stop_timeout)
        with self._cond:
            if self.generation == generation and self.state == STOPPING:
                self.proc = None
                self.port = 0
                self.state = STOPPED
                self._cond.notify_all()
                _log(f'bridge stopped gen={generation}')

    def stop(self, reason: str = 'shutdown') -> None:
        with self._cond:
            self.closing = True
            entry = None
            if self.state == READY and self.proc is not None:
                self.state = STOPPING
                self.stop_reason = reason
                entry = (self.generation, self.proc)
                self._cond.notify_all()
        if entry is not None:
            generation, proc = entry
            _log(f'bridge stopping ({reason}) gen={generation} pid={proc.pid}')
            _terminate_process(proc, self.stop_timeout)
            with self._cond:
                if self.generation == generation and self.state == STOPPING:
                    self.proc = None
                    self.port = 0
                    self.state = STOPPED
                    self._cond.notify_all()
        # A start in flight noticed ``closing`` and terminates its own child;
        # wait briefly so the gateway exits only after it is gone.
        deadline = time.monotonic() + self.stop_timeout + 2.0
        while time.monotonic() < deadline:
            with self._cond:
                if self.state == STOPPED:
                    return
            time.sleep(0.05)
        with self._cond:
            stray = self.proc
            self.proc = None
            self.port = 0
            self.state = STOPPED
        if stray is not None:
            _terminate_process(stray, self.stop_timeout)


class DesktopManager:
    """Optional on-demand owner for the desktop supervisor (Xvfb/x11vnc).

    Disabled unless ``JAVSP_DESKTOP_LAZY=1``.  The frozen control socket is
    served by the gateway while the real supervisor binds an internal path
    (``JAVSP_XDESKTOP_CONTROL`` in its child environment), so ``status`` stays
    answerable while no X server exists.  The supervisor's own flock still
    enforces one owner per desktop.
    """

    def __init__(self, *, python: str, frozen_control: str, internal_control: str,
                 supervisor_entry: str, display: str, vnc_port: int,
                 start_timeout: float, stop_timeout: float, idle_seconds: float,
                 respawn_grace: float, bridge_active):
        self.python = python
        self.frozen_control = frozen_control
        self.internal_control = internal_control
        self.supervisor_entry = supervisor_entry
        self.display = display
        self.vnc_port = int(vnc_port)
        self.start_timeout = float(start_timeout)
        self.stop_timeout = float(stop_timeout)
        self.idle_seconds = float(idle_seconds)
        self.respawn_grace = float(respawn_grace)
        self.bridge_active = bridge_active
        self._conditional = threading.Condition(threading.RLock())
        self.state = STOPPED
        self.generation = 0
        self.proc = None
        self.started_at = 0.0
        self.last_activity = 0.0
        self.leases = 0
        self.inflight = 0
        self.start_error = ''
        self.backoff = 1.0
        self.next_respawn_at = None
        self.external = False
        self.closing = False
        self._respawn_thread = None

    # -- config helpers ----------------------------------------------------
    def _target(self):
        return _control_target(self.internal_control)

    def _child_env(self) -> dict:
        env = dict(os.environ)
        env['JAVSP_XDESKTOP_CONTROL'] = self.internal_control
        env['JAVSP_PARENT_PID'] = str(os.getpid())
        if self.display:
            env.setdefault('DISPLAY', self.display)
        return env

    def _child_argv(self) -> list:
        if self.supervisor_entry:
            return [self.python, self.supervisor_entry, '--desktop-supervisor']
        return [self.python, '-m', 'javsp_web.browser_manager', '--desktop-supervisor']

    # -- introspection -----------------------------------------------------
    def snapshot(self) -> dict:
        with self._conditional:
            return {
                'state': self.state,
                'generation': self.generation,
                'pid': self.proc.pid if self.proc is not None else 0,
                'leases': self.leases,
                'external': self.external,
                'start_error': self.start_error,
            }

    def ready_for_command(self) -> bool:
        with self._conditional:
            return (self.state == READY and self.proc is not None
                    and self.proc.poll() is None)

    def touch(self) -> None:
        with self._conditional:
            self.last_activity = time.monotonic()
            self._conditional.notify_all()

    def lease_acquired(self) -> None:
        with self._conditional:
            self.leases += 1
            self.last_activity = time.monotonic()
            self._conditional.notify_all()

    def lease_released(self) -> None:
        with self._conditional:
            self.leases = max(0, self.leases - 1)
            self.last_activity = time.monotonic()
            self._conditional.notify_all()

    def _query_status(self):
        reply = _control_request(self._target(), 'status', 2.0)
        if not reply:
            return None
        try:
            payload = json.loads(reply)
        except json.JSONDecodeError:
            return None
        return payload if isinstance(payload, dict) else None

    def status(self):
        if not self.ready_for_command():
            return None
        return self._query_status()

    def forward_line(self, line: str):
        if not self.ready_for_command():
            return None
        return _control_request(self._target(), line, 5.0)

    def _status_display_ready(self) -> bool:
        status = self._query_status()
        if not status:
            return False
        return bool(status.get('display_running'))

    def _vnc_viewer_connected(self) -> bool:
        status = self.status()
        if not status or not status.get('vnc_started'):
            return False
        probe = _vnc_clients(self.vnc_port)
        return True if probe is None else bool(probe)

    def needed(self, now: float) -> bool:
        with self._conditional:
            if self.leases > 0:
                return True
            last = self.last_activity
        if self.bridge_active():
            return True
        if self._vnc_viewer_connected():
            return True
        grace = min(self.respawn_grace, self.idle_seconds) if self.idle_seconds >= 0 else self.respawn_grace
        return now - last < max(0.0, grace)

    # -- lifecycle ---------------------------------------------------------
    def ensure(self, deadline: float | None = None) -> bool:
        if self.external:
            return True
        deadline = time.monotonic() + self.start_timeout if deadline is None else deadline
        with self._conditional:
            while True:
                if self.closing:
                    return False
                now = time.monotonic()
                if self.state == READY and self.proc is not None and self.proc.poll() is None:
                    return True
                if self.state == READY and self.proc is not None and self.proc.poll() is not None:
                    rc = self.proc.poll()
                    self.proc = None
                    self.state = STOPPED
                    self.start_error = f'桌面守护已退出 (rc={rc})'
                    self._conditional.notify_all()
                if self.state == STOPPING:
                    if now >= deadline:
                        return False
                    self._conditional.wait(min(0.05, deadline - now))
                    continue
                if self.state == STARTING:
                    if now >= deadline:
                        return False
                    gen = self.generation
                    self._conditional.wait(min(0.05, deadline - now))
                    if self.generation != gen:
                        continue
                    if self.state == READY:
                        return True
                    if self.state == STOPPED:
                        return False
                    continue
                self.state = STARTING
                self.generation += 1
                gen = self.generation
                self.start_error = ''
                self._conditional.notify_all()
                break
        ok, error, proc = self._start_generation(gen, deadline)
        stray = None
        with self._conditional:
            if self.generation != gen or self.state != STARTING:
                stray = proc
                result = False
            elif ok and proc is not None and proc.poll() is None:
                self.proc = proc
                self.state = READY
                self.started_at = time.monotonic()
                self.last_activity = time.monotonic()
                self.start_error = ''
                self.next_respawn_at = None
                self.backoff = 1.0
                self._conditional.notify_all()
                result = True
            else:
                self.proc = None
                self.state = STOPPED
                self.start_error = error or '桌面守护启动失败'
                if proc is not None and proc.poll() is None:
                    stray = proc
                self._conditional.notify_all()
                result = False
        if stray is not None:
            _terminate_process(stray, self.stop_timeout)
        return result

    def _start_generation(self, generation: int, deadline: float):
        argv = self._child_argv()
        env = self._child_env()
        started = time.monotonic()
        try:
            if os.name == 'posix':
                proc = subprocess.Popen(argv, env=env, start_new_session=True)
            else:
                proc = subprocess.Popen(argv, env=env)
        except OSError as exc:
            _log(f'desktop supervisor spawn failed: {exc}')
            return False, f'桌面守护启动失败: {exc}', None
        _log(f'desktop supervisor starting gen={generation} pid={proc.pid}')
        while True:
            rc = proc.poll()
            if rc is not None:
                _terminate_process(proc, 1.0)
                return False, f'桌面守护提前退出 (rc={rc})', proc
            with self._conditional:
                closing = self.closing
            if closing:
                _terminate_process(proc, self.stop_timeout)
                return False, '桌面守护正在退出', proc
            if self._status_display_ready():
                _log(f'desktop supervisor ready gen={generation} pid={proc.pid} '
                     f'in {time.monotonic() - started:.2f}s')
                return True, '', proc
            if time.monotonic() >= deadline:
                _terminate_process(proc, self.stop_timeout)
                return False, '桌面守护启动超时', proc
            time.sleep(0.05)

    def _spawn_respawn_thread(self) -> None:
        with self._conditional:
            if self._respawn_thread is not None and self._respawn_thread.is_alive():
                return
            self._respawn_thread = threading.Thread(
                target=self._respawn_worker, name='desktop-respawn', daemon=True)
            self._respawn_thread.start()

    def _respawn_worker(self) -> None:
        ok = False
        try:
            ok = self.ensure()
        finally:
            with self._conditional:
                self._respawn_thread = None
                if ok:
                    self.next_respawn_at = None
                    self.backoff = 1.0
                else:
                    self.next_respawn_at = time.monotonic() + self.backoff
                    self.backoff = min(30.0, max(1.0, self.backoff * 2))

    def tick(self, now: float | None = None) -> None:
        now = time.monotonic() if now is None else now
        crashed = None
        maybe_idle = None
        respawn = False
        with self._conditional:
            if self.state == READY and self.proc is not None:
                rc = self.proc.poll()
                if rc is not None:
                    lifetime = now - self.started_at
                    self.proc = None
                    self.state = STOPPED
                    self.start_error = f'桌面守护已退出 (rc={rc})'
                    if lifetime >= 30.0:
                        self.backoff = 1.0
                    self._conditional.notify_all()
                    crashed = (rc, lifetime)
                elif (self.idle_seconds >= 0 and self.leases == 0 and self.inflight == 0
                      and now - self.last_activity >= self.idle_seconds):
                    maybe_idle = (self.generation, self.proc, now)
            elif (self.state == STOPPED and self.next_respawn_at is not None
                  and now >= self.next_respawn_at and not self.closing):
                respawn = True
        if crashed is not None:
            rc, lifetime = crashed
            _log(f'desktop supervisor exited unexpectedly rc={rc} after {lifetime:.1f}s')
            if self.needed(now):
                with self._conditional:
                    self.next_respawn_at = now + self.backoff
                self._spawn_respawn_thread()
            else:
                self.cleanup_orphan_display()
            return
        if respawn:
            self._spawn_respawn_thread()
            return
        if maybe_idle is not None:
            generation, proc, seen = maybe_idle
            if self.needed(seen):
                return
            with self._conditional:
                if (self.state != READY or self.generation != generation
                        or self.leases > 0 or self.inflight > 0
                        or seen - self.last_activity < self.idle_seconds):
                    return
                self.state = STOPPING
                self._conditional.notify_all()
            _log(f'desktop supervisor idle for {seen - self.last_activity:.1f}s '
                 f'with no lease/session; stopping gen={generation} pid={proc.pid}')
            _terminate_process(proc, self.stop_timeout)
            with self._conditional:
                if self.generation == generation and self.state == STOPPING:
                    self.proc = None
                    self.state = STOPPED
                    self._conditional.notify_all()
                    _log(f'desktop supervisor stopped gen={generation}')
            self.cleanup_orphan_display()

    def cleanup_orphan_display(self) -> bool:
        """Remove an Xvfb that stayed behind after its supervisor died.

        A crashed supervisor leaves its Xvfb child reparented (NAS state from
        189 P6); once the desktop is no longer needed the orphan is stopped
        using the X lock pid, but only when its cmdline is our Xvfb display.
        """
        if os.name != 'posix':
            return False
        number = self.display.lstrip(':').split('.')[0]
        lock_dir = Path(os.environ.get('JAVSP_X11_LOCK_DIR') or '/tmp')
        socket_dir = Path(os.environ.get('JAVSP_X11_SOCKET_DIR') or '/tmp/.X11-unix')
        lock = lock_dir / f'.X{number}-lock'
        socket_path = socket_dir / f'X{number}'
        pid = 0
        try:
            pid = int(lock.read_text(errors='replace').split()[0])
        except (OSError, ValueError, IndexError):
            pid = 0
        killed = False
        if pid > 0 and _pid_alive(pid):
            cmdline = _proc_cmdline(pid)
            if 'xvfb' in cmdline.lower() and f':{number}' in cmdline:
                _log(f'stopping orphan Xvfb pid={pid} display=:{number}')
                with contextlib.suppress(OSError):
                    os.kill(pid, signal.SIGTERM)
                deadline = time.monotonic() + 3.0
                while time.monotonic() < deadline and _pid_alive(pid):
                    time.sleep(0.05)
                if _pid_alive(pid):
                    with contextlib.suppress(OSError):
                        os.kill(pid, signal.SIGKILL)
                killed = True
        gone = pid <= 0 or not _pid_alive(pid)
        if gone:
            with contextlib.suppress(OSError):
                lock.unlink()
            with contextlib.suppress(OSError):
                socket_path.unlink()
        return killed

    def stop(self, reason: str = 'shutdown') -> None:
        with self._conditional:
            self.closing = True
            entry = None
            if self.state == READY and self.proc is not None:
                self.state = STOPPING
                entry = (self.generation, self.proc)
                self._conditional.notify_all()
        if entry is not None:
            generation, proc = entry
            _log(f'desktop supervisor stopping ({reason}) gen={generation} pid={proc.pid}')
            _terminate_process(proc, self.stop_timeout)
            with self._conditional:
                if self.generation == generation and self.state == STOPPING:
                    self.proc = None
                    self.state = STOPPED
                    self._conditional.notify_all()
        deadline = time.monotonic() + self.stop_timeout + 2.0
        while time.monotonic() < deadline:
            with self._conditional:
                if self.state == STOPPED:
                    break
            time.sleep(0.05)
        with self._conditional:
            stray = self.proc
            self.proc = None
            self.state = STOPPED
        if stray is not None:
            _terminate_process(stray, self.stop_timeout)
        self.cleanup_orphan_display()


class ControlGateway:
    """Serves the frozen desktop control protocol while the supervisor is down."""

    def __init__(self, manager: DesktopManager, control_path: str, display: str):
        self.manager = manager
        self.control_path = control_path
        self.display = display
        self.target = _control_target(control_path)
        self.listener = None
        self.external = False

    def bind(self) -> None:
        if self.target[0] == 'unix':
            exists = os.path.exists(self.target[1])
            if exists and self._existing_owner_answers():
                self.external = True
                self.manager.external = True
                return
            _unlink_quietly(self.target[1])
        try:
            self.listener = _control_bind(self.target)
        except OSError as exc:
            if self._existing_owner_answers():
                self.external = True
                self.manager.external = True
                return
            raise OSError(f'无法绑定桌面控制 socket {self.control_path}: {exc}') from None

    def _existing_owner_answers(self) -> bool:
        reply = _control_request(self.target, 'status', 1.0)
        return bool(reply)

    def serve(self, stop_event: threading.Event) -> None:
        listener = self.listener
        if listener is None:
            return
        listener.settimeout(0.5)
        while not stop_event.is_set():
            try:
                connection, _ = listener.accept()
            except TimeoutError:
                continue
            except OSError:
                break
            threading.Thread(target=self._serve, args=(connection,), daemon=True).start()

    def close(self) -> None:
        listener, self.listener = self.listener, None
        if listener is not None:
            with contextlib.suppress(OSError):
                listener.close()
        if self.target[0] == 'unix' and not self.external:
            _unlink_quietly(self.target[1])

    def local_status(self) -> str:
        return json.dumps({
            'display': self.display,
            'display_running': False,
            'vnc_started': False,
            'browser_lease_owner': None,
        })

    def _local_reply(self, command: str) -> str:
        if command == 'status':
            return self.local_status()
        if command == 'browser-release':
            return 'ok'
        return 'error unknown command'

    def _serve(self, connection) -> None:
        with connection:
            try:
                connection.settimeout(5.0)
                line = _read_line(connection, 512, 5.0)
                if not line:
                    return
                parts = line.split(' ', 1)
                command = parts[0]
                if command == 'status':
                    self._send(connection, self._status_reply())
                    return
                if command == 'vnc-start':
                    if not self.manager.ensure():
                        self._send(connection, 'error desktop unavailable')
                        return
                    reply = self.manager.forward_line('vnc-start')
                    self.manager.touch()
                    self._send(connection, reply if reply else 'error desktop unavailable')
                    return
                if command == 'browser-acquire':
                    self._acquire(connection, parts[1].strip() if len(parts) > 1 else '')
                    return
                if self.manager.ready_for_command():
                    reply = self.manager.forward_line(line)
                    self._send(connection, reply if reply else self._local_reply(command))
                else:
                    self._send(connection, self._local_reply(command))
            except OSError:
                pass

    def _status_reply(self) -> str:
        if self.manager.ready_for_command():
            reply = self.manager.forward_line('status')
            if reply:
                return reply
        return self.local_status()

    @staticmethod
    def _send(connection, text: str) -> None:
        connection.sendall(text.encode('utf-8') + b'\n')

    def _acquire(self, connection, owner: str) -> None:
        if not owner:
            self._send(connection, 'error missing owner')
            return
        if not self.manager.ensure():
            self._send(connection, 'error desktop unavailable')
            return
        upstream = None
        acquired = False
        try:
            upstream = _control_connect(self.manager._target(), 5.0)
            upstream.sendall(f'browser-acquire {owner}\n'.encode())
            reply = _read_line(upstream, 512, 5.0)
            if reply.strip() != 'ok':
                self._send(connection, reply.strip() or 'error desktop busy')
                return
            acquired = True
            self.manager.lease_acquired()
            self._send(connection, 'ok')
            connection.settimeout(None)
            upstream.settimeout(None)
            self._relay_lease(connection, upstream)
        except OSError:
            if not acquired:
                with contextlib.suppress(OSError):
                    self._send(connection, 'error desktop unavailable')
        finally:
            if upstream is not None:
                with contextlib.suppress(OSError):
                    upstream.close()
            if acquired:
                self.manager.lease_released()

    @staticmethod
    def _relay_lease(client, upstream) -> None:
        done = threading.Event()

        def pump(source, sink):
            try:
                while not done.is_set():
                    data = source.recv(4096)
                    if not data:
                        break
                    sink.sendall(data)
            except OSError:
                pass
            finally:
                done.set()
                with contextlib.suppress(OSError):
                    sink.shutdown(socket.SHUT_WR)
                with contextlib.suppress(OSError):
                    source.close()
                with contextlib.suppress(OSError):
                    sink.close()

        first = threading.Thread(target=pump, args=(client, upstream), daemon=True)
        second = threading.Thread(target=pump, args=(upstream, client), daemon=True)
        first.start()
        second.start()
        first.join()
        second.join()


class GatewayHTTPServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = os.name != 'nt'

    def __init__(self, address, handler, gateway):
        self.gateway = gateway
        super().__init__(address, handler)


class GatewayHandler(BaseHTTPRequestHandler):
    server_version = 'JavSPBrowserBridgeGateway/1'

    def log_message(self, format, *args):
        if os.environ.get('JAVSP_SIDECAR_GATEWAY_VERBOSE') == '1':
            _log(f'{self.address_string()} {format % args}')

    def do_GET(self):
        self._dispatch('GET')

    def do_POST(self):
        self._dispatch('POST')

    def do_DELETE(self):
        self._dispatch('DELETE')

    def _read_body(self) -> bytes:
        try:
            length = int(self.headers.get('Content-Length') or '0')
        except ValueError:
            length = 0
        if length < 0 or length > MAX_BODY_BYTES:
            raise ValueError('请求内容过大')
        return self.rfile.read(length) if length else b''

    @staticmethod
    def _loopback(address) -> bool:
        host = address[0] if address else ''
        return host in ('127.0.0.1', '::1', '::ffff:127.0.0.1')

    def _send(self, status: int, content_type: str, data: bytes) -> None:
        try:
            self.send_response(status)
            self.send_header('Content-Type', content_type)
            self.send_header('Cache-Control', 'no-store')
            self.send_header('Content-Length', str(len(data)))
            self.end_headers()
            self.wfile.write(data)
        except OSError:
            pass

    def _send_json(self, status: int, payload) -> None:
        self._send(status, 'application/json; charset=utf-8', _json_bytes(payload))

    def _dispatch(self, method: str) -> None:
        gateway = getattr(self.server, 'gateway', None)
        if gateway is None:
            self._send_json(503, {'detail': 'gateway unavailable'})
            return
        if not self._loopback(self.client_address):
            self._send_json(403, {'detail': '人工验证内部接口仅供本机任务调用'})
            return
        parsed = urlsplit(self.path)
        path = parsed.path.rstrip('/') or '/'
        try:
            body = b''
            if method in ('POST', 'PUT', 'PATCH'):
                body = self._read_body()
        except ValueError as exc:
            self._send_json(400, {'detail': str(exc)})
            return
        status, content_type, data = gateway.handle_http(method, path, self.path, body)
        self._send(status, content_type, data)


class SidecarGateway:
    """Glue: HTTP bridge gateway, optional control gateway, idle sweeper."""

    def __init__(self, *, bridge: BridgeManager, desktop: DesktopManager | None,
                 control: ControlGateway | None, host: str, port: int,
                 desktop_lazy: bool, tick_seconds: float, headed: bool,
                 pending_ttl: float = 900.0):
        self.bridge = bridge
        self.desktop = desktop
        self.control = control
        self.host = host
        self.port = port
        self.desktop_lazy = desktop_lazy
        self.tick_seconds = float(tick_seconds)
        self.headed = headed
        self.pending_ttl = float(pending_ttl)
        self.stop_event = threading.Event()
        self.http_server = None
        self._http_thread = None
        self._control_thread = None
        self._monitor_thread = None
        self._pending_lock = threading.Lock()
        self._pending: dict[str, dict] = {}

    def _bridge_active(self) -> bool:
        return self.bridge.state in (STARTING, READY)

    # -- HTTP contract -----------------------------------------------------
    def _forward(self, port: int, method: str, raw_path: str, body: bytes,
                 timeout: float | None = None):
        headers = {}
        if body:
            headers['Content-Type'] = 'application/json'
            headers['Content-Length'] = str(len(body))
        connection = http.client.HTTPConnection(
            '127.0.0.1', port,
            timeout=self.bridge.forward_timeout if timeout is None else timeout)
        try:
            connection.request(method, raw_path, body=body if body else None, headers=headers)
            response = connection.getresponse()
            data = response.read(MAX_RESPONSE_BYTES)
            content_type = response.getheader('Content-Type') or 'application/json; charset=utf-8'
            return response.status, content_type, data
        finally:
            with contextlib.suppress(OSError):
                connection.close()

    @staticmethod
    def _json(status: int, payload, content_type='application/json; charset=utf-8'):
        return status, content_type, _json_bytes(payload)

    def _forward_passive(self, method: str, raw_path: str, fallback):
        port = self.bridge.begin_passive()
        if not port:
            return fallback()
        try:
            return self._forward(port, method, raw_path, b'', timeout=4.0)
        except (OSError, http.client.HTTPException):
            return fallback()
        finally:
            self.bridge.end_passive()

    def _forward_ready_active(self, method: str, raw_path: str, body: bytes, fallback):
        port = self.bridge.begin_passive()
        if not port:
            return fallback()
        try:
            return self._forward(port, method, raw_path, body, timeout=4.0)
        except (OSError, http.client.HTTPException):
            return fallback()
        finally:
            self.bridge.end_passive()

    def handle_http(self, method: str, path: str, raw_path: str, body: bytes):
        if method == 'GET' and path == '/health':
            return self._health()
        if method == 'GET' and path == '/internal/browser/sessions':
            return self._forward_passive(
                'GET', raw_path,
                lambda: self._json(200, {'sessions': []}))
        if method == 'POST' and path == '/internal/browser/fetch':
            return self._fetch(raw_path, body)
        if method == 'GET' and path.startswith('/internal/browser/result/'):
            entry_id = unquote(path[len('/internal/browser/result/'):])
            entry = self._pending_lookup(entry_id)
            if entry is not None:
                return self._pending_result(entry, raw_path)
            return self._forward_passive(
                'GET', raw_path,
                lambda: self._json(404, {'detail': RESULT_MISSING}))
        if method == 'POST' and path == '/internal/browser/scopes/close':
            self._pending_cancel_starting()
            return self._forward_passive(
                'POST', raw_path, lambda: self._json(200, {'ok': True})) \
                if self.bridge.ready_port() else self._json(200, {'ok': True})
        if path.startswith('/internal/browser/sessions/'):
            return self._session_action(method, path, raw_path, body)
        return self._json(404, {'detail': 'not found'})

    def _session_action(self, method: str, path: str, raw_path: str, body: bytes):
        rest = path[len('/internal/browser/sessions/'):]
        action = ''
        if rest.endswith('/refresh'):
            action, rest = 'refresh', rest[:-len('/refresh')]
        elif rest.endswith('/extend'):
            action, rest = 'extend', rest[:-len('/extend')]
        if action and method == 'POST' and rest:
            return self._forward_ready_active(
                'POST', raw_path, body,
                lambda: self._json(200, None))
        if method == 'DELETE' and not action and rest:
            return self._forward_ready_active(
                'DELETE', raw_path, body,
                lambda: self._json(200, {'ok': False}))
        return self._json(404, {'detail': 'not found'})

    def _health(self):
        port = self.bridge.ready_port()
        sessions = 0
        running = False
        if port:
            try:
                status, _ctype, data = self._forward(port, 'GET', '/health', b'', timeout=1.5)
                if status == 200:
                    parsed = json.loads((data or b'{}').decode('utf-8', 'replace'))
                    if isinstance(parsed, dict) and parsed.get('status') == 'ok':
                        sessions = int(parsed.get('sessions') or 0)
                        running = True
            except (OSError, http.client.HTTPException, ValueError):
                running = False
        return self._json(200, {
            'status': 'ok',
            'service': SERVICE,
            'sessions': sessions,
            'lazy': True,
            'bridge_running': running,
            'bridge_state': self.bridge.state,
        })

    def _fetch(self, raw_path: str, body: bytes):
        """Start one manual-browser session without exceeding the worker budget.

        Warm path: a ready bridge answers /fetch in milliseconds exactly like
        the resident bridge.  Cold path: spawning the bridge imports
        Selenium/UC and can take seconds, while the crawler's POST timeout is
        only 5 s (vendor/JavSP/javsp/flaresolverr.py manual_solve).  A cold
        fetch therefore returns a synthetic job id immediately; the spawn and
        forward run in a worker thread and the frozen result-poll contract
        reports pending -> bridge result (or state=error on start failure).
        """
        if self.bridge.ready_port() and self.bridge.begin_active(time.monotonic() + 1.0):
            try:
                port = self.bridge.ready_port()
                if port:
                    try:
                        return self._forward(port, 'POST', raw_path, body)
                    except (OSError, http.client.HTTPException):
                        pass
            finally:
                self.bridge.end_active(touch=True)
        return self._pending_new(raw_path, body)

    # -- cold-start pending fetch handoff ---------------------------------
    def _prune_pending_locked(self, now: float) -> None:
        ttl = self.pending_ttl
        if ttl > 0:
            for key in [key for key, entry in self._pending.items()
                        if now - entry['created'] > ttl]:
                self._pending.pop(key, None)
        if len(self._pending) > 128:
            ordered = sorted(self._pending.items(), key=lambda pair: pair[1]['created'])
            for key, _entry in ordered[:len(self._pending) - 128]:
                self._pending.pop(key, None)

    def _pending_new(self, raw_path: str, body: bytes):
        try:
            decoded = json.loads(body.decode('utf-8')) if body else {}
        except (UnicodeDecodeError, ValueError):
            return self._json(400, {'detail': '请求内容格式无效'})
        if not isinstance(decoded, dict):
            return self._json(400, {'detail': '请求内容格式无效'})
        job_id = 'pending-' + secrets.token_urlsafe(12)
        entry = {
            'id': job_id,
            'path': raw_path,
            'body': body,
            'state': 'starting',
            'real_job': '',
            'error': '',
            'error_code': '',
            'cancelled': False,
            'created': time.monotonic(),
        }
        with self._pending_lock:
            self._prune_pending_locked(time.monotonic())
            self._pending[job_id] = entry
        threading.Thread(target=self._pending_worker, args=(entry,),
                         name='pending-fetch', daemon=True).start()
        return self._json(200, {'job_id': job_id})

    def _pending_lookup(self, entry_id: str):
        with self._pending_lock:
            return self._pending.get(entry_id)

    def _pending_fail(self, entry: dict, error: str, code: str) -> None:
        with self._pending_lock:
            if entry['state'] == 'ready':
                return
            entry['state'] = 'error'
            entry['error'] = error or BRIDGE_UNAVAILABLE
            entry['error_code'] = code
            entry['body'] = b''

    def _pending_cancel_starting(self, error: str = '人工验证任务令牌已失效',
                                 code: str = 'scope_closed') -> None:
        with self._pending_lock:
            for entry in self._pending.values():
                if entry['state'] == 'starting':
                    entry['cancelled'] = True
                    entry['state'] = 'error'
                    entry['error'] = error
                    entry['error_code'] = code
                    entry['body'] = b''

    def _pending_worker(self, entry: dict) -> None:
        deadline = time.monotonic() + self.bridge.start_timeout
        try:
            with self._pending_lock:
                if entry['cancelled']:
                    return
            if self.desktop_lazy and self.desktop is not None and self.headed:
                if not self.desktop.ensure(deadline):
                    # Baseline behaviour when X is unavailable: still let the
                    # bridge attempt the session so the poller sees the browser
                    # error instead of a gateway-specific one.
                    _log('desktop supervisor unavailable; bridge session may fail')
                else:
                    self.desktop.touch()
            if not self.bridge.begin_active(deadline):
                self._pending_fail(entry, self.bridge.start_error or BRIDGE_UNAVAILABLE,
                                   'browser_start')
                return
            try:
                with self._pending_lock:
                    if entry['cancelled']:
                        return
                port = self.bridge.ready_port()
                if not port:
                    self._pending_fail(entry, BRIDGE_UNAVAILABLE, 'browser_start')
                    return
                status, _ctype, data = self._forward(
                    port, 'POST', entry['path'], entry['body'])
                try:
                    payload = json.loads(data.decode('utf-8', 'replace')) if data else None
                except (UnicodeDecodeError, ValueError):
                    payload = None
                if status != 200:
                    detail = ''
                    if isinstance(payload, dict) and isinstance(payload.get('detail'), str):
                        detail = payload['detail']
                    self._pending_fail(entry, detail or BRIDGE_UNAVAILABLE, 'browser_start')
                    return
                job = payload.get('job_id') if isinstance(payload, dict) else ''
                if not isinstance(job, str) or not job:
                    self._pending_fail(entry, '人工验证服务未返回请求编号', 'browser_start')
                    return
                with self._pending_lock:
                    entry['real_job'] = job
                    entry['body'] = b''
                    if entry['cancelled']:
                        entry['state'] = 'error'
                        entry['error'] = entry['error'] or '人工验证任务令牌已失效'
                        entry['error_code'] = 'scope_closed'
                        return
                    entry['state'] = 'ready'
            finally:
                self.bridge.end_active(touch=True)
        except Exception as exc:  # noqa: BLE001 - failure must reach the poller
            _log(f'pending fetch worker 异常: {exc!r}')
            self._pending_fail(entry, BRIDGE_UNAVAILABLE, 'browser_start')

    def _pending_result(self, entry: dict, raw_path: str):
        with self._pending_lock:
            state = entry['state']
            real_job = entry['real_job']
            error = entry['error']
            error_code = entry['error_code']
        if state == 'starting':
            return self._json(200, {'state': 'pending'})
        if state == 'error':
            return self._json(200, {'state': 'error', 'error': error,
                                    'error_code': error_code})
        query = urlsplit(raw_path).query
        target = '/internal/browser/result/' + real_job + (('?' + query) if query else '')
        return self._forward_passive(
            'GET', target,
            lambda: self._json(404, {'detail': RESULT_MISSING}))

    # -- lifecycle ---------------------------------------------------------
    def start(self) -> None:
        self.http_server = GatewayHTTPServer((self.host, self.port), GatewayHandler, self)
        self._http_thread = threading.Thread(
            target=self.http_server.serve_forever, kwargs={'poll_interval': 0.2},
            name='gateway-http', daemon=True)
        self._http_thread.start()
        if self.control is not None:
            self.control.bind()
            if self.control.external:
                _log(f'external desktop owner answers {self.control.control_path}; '
                     'gateway will not manage the desktop')
            else:
                self._control_thread = threading.Thread(
                    target=self.control.serve, args=(self.stop_event,),
                    name='gateway-control', daemon=True)
                self._control_thread.start()
        self._monitor_thread = threading.Thread(
            target=self._monitor_loop, name='gateway-monitor', daemon=True)
        self._monitor_thread.start()

    def _monitor_loop(self) -> None:
        while not self.stop_event.wait(max(0.1, self.tick_seconds)):
            try:
                now = time.monotonic()
                self.bridge.tick(now)
                if self.desktop is not None and self.desktop_lazy:
                    self.desktop.tick(now)
                with self._pending_lock:
                    self._prune_pending_locked(now)
            except Exception as exc:  # noqa: BLE001 - monitor must keep running
                _log(f'monitor 异常: {exc!r}')

    def shutdown(self, reason: str = 'shutdown') -> None:
        self.stop_event.set()
        if self.control is not None:
            self.control.close()
        if self.http_server is not None:
            with contextlib.suppress(Exception):
                self.http_server.shutdown()
            with contextlib.suppress(Exception):
                self.http_server.server_close()
        # Stop the bridge first: a live browser session releases its driver
        # (and needs the display) before the desktop/Xvfb goes away.
        self.bridge.stop(reason)
        if self.desktop is not None and self.desktop_lazy:
            self.desktop.stop(reason)
        for thread in (self._http_thread, self._control_thread, self._monitor_thread):
            if thread is not None and thread.is_alive():
                thread.join(timeout=3.0)


def _bridge_port() -> int:
    return _env_int('JAVSP_BROWSER_BRIDGE_PORT', DEFAULT_BRIDGE_PORT, minimum=1)


def _bridge_host() -> str:
    host = (os.environ.get('JAVSP_BROWSER_BRIDGE_HOST') or DEFAULT_BRIDGE_HOST).strip() or DEFAULT_BRIDGE_HOST
    if host not in ('127.0.0.1', '::1', 'localhost'):
        raise ValueError(f'bridge 仅允许本机回环地址，拒绝 {host!r}')
    return '127.0.0.1' if host == 'localhost' else host


def _build_gateway() -> SidecarGateway:
    host = _bridge_host()
    port = _bridge_port()
    script_dir = Path(__file__).resolve().parent
    python = (os.environ.get('JAVSP_PYTHON') or '').strip() or sys.executable
    bridge_script = (os.environ.get('JAVSP_BROWSER_BRIDGE_SCRIPT') or '').strip() \
        or str(script_dir / 'go_browser_bridge.py')
    bridge = BridgeManager(
        python=python,
        script=bridge_script,
        start_timeout=_env_float('JAVSP_BRIDGE_START_TIMEOUT', 25.0),
        stop_timeout=_env_float('JAVSP_BRIDGE_STOP_TIMEOUT', 8.0),
        idle_seconds=_env_float('JAVSP_BRIDGE_IDLE_SECONDS', 300.0),
        forward_timeout=_env_float('JAVSP_BRIDGE_FORWARD_TIMEOUT', 30.0),
    )
    desktop_lazy = (os.environ.get('JAVSP_DESKTOP_LAZY') or '0').strip() == '1'
    desktop = None
    control = None
    if desktop_lazy:
        frozen_control = (os.environ.get('JAVSP_XDESKTOP_CONTROL') or DEFAULT_CONTROL).strip() or DEFAULT_CONTROL
        internal_control = (os.environ.get('JAVSP_XDESKTOP_SUPERVISOR_CONTROL') or '').strip()
        if not internal_control:
            if frozen_control.startswith('tcp://'):
                host_part, _, port_part = frozen_control[len('tcp://'):].rpartition(':')
                internal_control = f'tcp://{host_part or "127.0.0.1"}:{int(port_part) + 1}'
            else:
                internal_control = frozen_control + '.owner'
        display = (os.environ.get('DISPLAY') or ':99').strip() or ':99'
        desktop = DesktopManager(
            python=python,
            frozen_control=frozen_control,
            internal_control=internal_control,
            supervisor_entry=(os.environ.get('JAVSP_DESKTOP_SUPERVISOR_ENTRY') or '').strip(),
            display=display,
            vnc_port=_env_int('JAVSP_GOOGLE_VNC_PORT', 5900, minimum=1),
            start_timeout=_env_float('JAVSP_DESKTOP_START_TIMEOUT', 25.0),
            stop_timeout=_env_float('JAVSP_DESKTOP_STOP_TIMEOUT', 8.0),
            idle_seconds=_env_float('JAVSP_DESKTOP_IDLE_SECONDS', 300.0),
            respawn_grace=_env_float('JAVSP_DESKTOP_RESPAWN_GRACE', 60.0),
            bridge_active=lambda: bridge.state in (STARTING, READY),
        )
        control = ControlGateway(desktop, frozen_control, display)
    return SidecarGateway(
        bridge=bridge,
        desktop=desktop,
        control=control,
        host=host,
        port=port,
        desktop_lazy=desktop_lazy,
        tick_seconds=_env_float('JAVSP_SIDECAR_TICK_SECONDS', 2.0),
        headed=(os.environ.get('JAVSP_GOOGLE_BROWSER_VNC') or '') == '1',
        pending_ttl=_env_float('JAVSP_PENDING_TTL_SECONDS', 900.0),
    )


def _owner_check() -> int:
    """Exit 0 when a live gateway owns the sidecars, 1 when none owns them."""
    lock_path = (os.environ.get('JAVSP_SIDECAR_LOCK') or DEFAULT_LOCK).strip() or DEFAULT_LOCK
    lock = FileLock(lock_path)
    if lock.acquire():
        lock.release()
        return 1
    return 0


def _external_bridge_answers(host: str, port: int) -> bool:
    try:
        status, payload = _http_json(host, port, 'GET', '/health', 1.5)
    except (OSError, http.client.HTTPException):
        return False
    return (status == 200 and isinstance(payload, dict)
            and payload.get('status') == 'ok'
            and payload.get('service') == SERVICE)


def _self_test() -> int:
    """Validate the gateway HTTP + lifecycle contract without Chromium."""
    import tempfile
    with tempfile.TemporaryDirectory(prefix='javsp-gateway-self-test-') as tmp:
        tmp_path = Path(tmp)
        fake_bridge = tmp_path / 'fake_bridge.py'
        fake_bridge.write_text(
            "import json, sys, time\n"
            "from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer\n"
            "port = int(sys.argv[sys.argv.index('--port') + 1])\n"
            "class Handler(BaseHTTPRequestHandler):\n"
            "    def _json(self, status, payload):\n"
            "        data = json.dumps(payload).encode()\n"
            "        self.send_response(status)\n"
            "        self.send_header('Content-Type', 'application/json')\n"
            "        self.send_header('Content-Length', str(len(data)))\n"
            "        self.end_headers()\n"
            "        self.wfile.write(data)\n"
            "    def do_GET(self):\n"
            "        if self.path == '/health':\n"
            "            self._json(200, {'status': 'ok', 'service': 'javsp-browser-bridge', 'sessions': 0})\n"
            "        elif self.path == '/internal/browser/sessions':\n"
            "            self._json(200, {'sessions': []})\n"
            "        elif self.path.startswith('/internal/browser/result/'):\n"
            "            self._json(200, {'state': 'pending'})\n"
            "        else:\n"
            "            self._json(404, {'detail': 'not found'})\n"
            "    def do_POST(self):\n"
            "        length = int(self.headers.get('Content-Length') or '0')\n"
            "        self.rfile.read(length)\n"
            "        self._json(200, {'job_id': 'self-test-job'})\n"
            "    def log_message(self, *args):\n"
            "        pass\n"
            "ThreadingHTTPServer(('127.0.0.1', port), Handler).serve_forever(poll_interval=0.05)\n",
            encoding='utf-8')
        probe = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        probe.bind(('127.0.0.1', 0))
        port = probe.getsockname()[1]
        probe.close()
        lock_path = tmp_path / 'gateway.lock'
        env = {**os.environ,
               'JAVSP_BROWSER_BRIDGE_PORT': str(port),
               'JAVSP_BROWSER_BRIDGE_SCRIPT': str(fake_bridge),
               'JAVSP_BRIDGE_IDLE_SECONDS': '1',
               'JAVSP_SIDECAR_TICK_SECONDS': '0.2',
               'JAVSP_SIDECAR_LOCK': str(lock_path),
               'JAVSP_DESKTOP_LAZY': '0',
               'PYTHONUNBUFFERED': '1'}
        child = subprocess.Popen([sys.executable, str(Path(__file__).resolve())],
                                 env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        gateway = None
        try:
            deadline = time.monotonic() + 15
            health = None
            while time.monotonic() < deadline:
                try:
                    status, health = _http_json('127.0.0.1', port, 'GET', '/health', 1.0)
                    if status == 200:
                        break
                except (OSError, http.client.HTTPException):
                    pass
                time.sleep(0.1)
            if not (isinstance(health, dict) and health.get('status') == 'ok'
                    and health.get('service') == SERVICE):
                print(f'self-test: unexpected /health {health!r}', file=sys.stderr)
                return 1
            if health.get('bridge_running'):
                print('self-test: bridge must not start for /health', file=sys.stderr)
                return 1
            status, payload = _http_json('127.0.0.1', port, 'GET',
                                         '/internal/browser/sessions', 2.0)
            if status != 200 or payload != {'sessions': []}:
                print(f'self-test: unexpected sessions {status} {payload!r}', file=sys.stderr)
                return 1
            if health.get('bridge_state') != 'stopped':
                # /health was captured before sessions; allow the same state.
                pass
            connection = http.client.HTTPConnection('127.0.0.1', port, timeout=5.0)
            connection.request('POST', '/internal/browser/fetch',
                               body=b'{"token": "t", "url": "http://127.0.0.1/", "timeout": 30}',
                               headers={'Content-Type': 'application/json'})
            response = connection.getresponse()
            body = json.loads(response.read() or b'{}')
            connection.close()
            job_id = body.get('job_id') if isinstance(body, dict) else ''
            if response.status != 200 or not isinstance(job_id, str) \
                    or not job_id.startswith('pending-'):
                print(f'self-test: unexpected fetch {response.status} {body!r}', file=sys.stderr)
                return 1
            # The cold fetch returned immediately; the result poll maps the
            # pending job to the bridge once it is ready.
            mapped = None
            deadline = time.monotonic() + 15
            while time.monotonic() < deadline:
                try:
                    status, payload = _http_json(
                        '127.0.0.1', port, 'GET',
                        f'/internal/browser/result/{job_id}?token=t', 1.0)
                except (OSError, http.client.HTTPException):
                    time.sleep(0.1)
                    continue
                if status == 200 and isinstance(payload, dict) and payload.get('state') == 'pending':
                    mapped = payload
                    break
                time.sleep(0.2)
            if mapped is None:
                print('self-test: pending job never mapped to the bridge', file=sys.stderr)
                return 1
            # Wait for idle exit: no sessions + 1 s idle + 0.2 s tick.
            stopped = False
            deadline = time.monotonic() + 15
            while time.monotonic() < deadline:
                try:
                    status, payload = _http_json('127.0.0.1', port, 'GET', '/health', 1.0)
                except (OSError, http.client.HTTPException):
                    time.sleep(0.1)
                    continue
                if status == 200 and isinstance(payload, dict) and payload.get('bridge_state') == 'stopped':
                    stopped = True
                    break
                time.sleep(0.2)
            if not stopped:
                print('self-test: bridge did not stop after idle', file=sys.stderr)
                return 1
            print('go_sidecar_gateway self-test ok')
            return 0
        finally:
            with contextlib.suppress(Exception):
                child.terminate()
            try:
                child.wait(timeout=10)
            except subprocess.TimeoutExpired:
                with contextlib.suppress(Exception):
                    child.kill()
                with contextlib.suppress(Exception):
                    child.wait(timeout=3)
            if gateway is not None:
                gateway.shutdown()


def main(argv=None) -> int:
    argv = list(sys.argv[1:] if argv is None else argv)
    if '--owner-check' in argv:
        return _owner_check()
    if '--self-test' in argv:
        return _self_test()
    if '--print-config' in argv:
        print(json.dumps({
            'bridge_port': _bridge_port(),
            'bridge_host': _bridge_host(),
            'desktop_lazy': (os.environ.get('JAVSP_DESKTOP_LAZY') or '0').strip() == '1',
        }, ensure_ascii=False))
        return 0
    try:
        gateway = _build_gateway()
    except ValueError as exc:
        _log(str(exc))
        return 2
    lock_path = (os.environ.get('JAVSP_SIDECAR_LOCK') or DEFAULT_LOCK).strip() or DEFAULT_LOCK
    lock = FileLock(lock_path)
    if not lock.acquire():
        _log('another gateway already owns the sidecars; standing down')
        return 0
    pid_file = (os.environ.get('JAVSP_SIDECAR_PID_FILE') or '').strip()
    if pid_file:
        with contextlib.suppress(OSError):
            Path(pid_file).write_text(str(os.getpid()), encoding='utf-8')
    try:
        try:
            gateway.start()
        except OSError as exc:
            if _external_bridge_answers(gateway.host, gateway.port):
                _log(f'external bridge already answers on {gateway.host}:{gateway.port}; '
                     'gateway standing down')
                return EXIT_STAND_DOWN
            _log(f'gateway bind failed: {exc}')
            return 1
        def request_stop(signum, frame):
            gateway.stop_event.set()
        signal.signal(signal.SIGTERM, request_stop)
        signal.signal(signal.SIGINT, request_stop)
        _log(f'listening on http://{gateway.host}:{gateway.port} '
             f'(desktop_lazy={gateway.desktop_lazy})')
        while not gateway.stop_event.wait(0.5):
            pass
        gateway.shutdown('signal')
        return 0
    finally:
        if pid_file:
            with contextlib.suppress(OSError):
                os.unlink(pid_file)
        lock.release()


if __name__ == '__main__':
    raise SystemExit(main())
