"""End-to-end entrypoint recovery for the opt-in lazy sidecar gateway (212).

Drives the real ``docker-entrypoint-go.sh`` through ``sh`` (Git Bash on
Windows and ``/bin/sh`` on Linux runners) with the real
``scripts/go_sidecar_gateway.py`` but fake ``javsp-go``/bridge/supervisor
children.  It covers the coordinator's recovery scenarios without a container:

* entrypoint starts the gateway in opt-in mode (``JAVSP_BRIDGE_LAZY=1``),
  the fake Go binary is exec'd with ``JAVSP_MANUAL_BROWSER_URL``;
* a cold fetch returns quickly, the active bridge session is visible through
  ``GET /internal/browser/sessions`` and polling does not keep the bridge
  alive once the session ends;
* hard-killing the gateway pid (kill -9 / taskkill /F) is recovered by the
  entrypoint's respawn loop without restarting the container: the next fetch
  works on the replacement gateway, a competing instance stands down, there
  is exactly one bridge spawn per gateway lifetime, and no old bridge child
  survives.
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

from tests.test_sidecar_gateway import (  # pyright: ignore[reportMissingImports]
    FAKE_BRIDGE,
    FAKE_SUPERVISOR,
    _pid_alive,
)

ROOT = Path(__file__).resolve().parent.parent
ENTRYPOINT = ROOT / 'docker-entrypoint-go.sh'
GATEWAY = ROOT / 'scripts' / 'go_sidecar_gateway.py'


@contextlib.contextmanager
def _open_log(path):
    with open(path, 'a', encoding='utf-8') as handle:
        yield handle


def _free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as probe:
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


def _read_pid(state: Path, name: str) -> int:
    path = state / name
    for _ in range(50):
        if path.exists():
            try:
                value = int(path.read_text(encoding='utf-8').strip() or '0')
            except ValueError:
                value = 0
            if value:
                return value
        time.sleep(0.05)
    return 0


def _read_lines(state: Path, name: str) -> list:
    path = state / name
    if not path.exists():
        return []
    return [line for line in path.read_text(encoding='utf-8').splitlines() if line.strip()]


class SidecarEntrypointE2ETests(unittest.TestCase):
    def setUp(self):
        self.sh = shutil.which('sh') or ''
        if not self.sh:
            self.skipTest('POSIX sh required')
        self.tmp = Path(tempfile.mkdtemp(prefix='javsp-entry-e2e-'))
        self.addCleanup(self._cleanup)
        self.state = self.tmp / 'state'
        self.state.mkdir()
        self.bin = self.tmp / 'bin'
        self.bin.mkdir()
        self.app = self.tmp / 'app'
        (self.app / 'scripts').mkdir(parents=True)
        shutil.copy(GATEWAY, self.app / 'scripts' / 'go_sidecar_gateway.py')
        (self.state / 'fake_bridge.py').write_text(FAKE_BRIDGE, encoding='utf-8')
        (self.state / 'fake_supervisor.py').write_text(FAKE_SUPERVISOR, encoding='utf-8')
        go = self.app / 'javsp-go'
        go.write_text(
            '#!/bin/sh\n'
            'printf "go %s\\n" "$*" > "$STATE/go.log"\n'
            'printf "URL=%s\\n" "$JAVSP_MANUAL_BROWSER_URL" >> "$STATE/go.log"\n'
            'sleep 120\n', encoding='utf-8')
        go.chmod(0o755)
        shim = self.bin / 'python3'
        shim.write_text('#!/bin/sh\nexec python "$@"\n', encoding='utf-8')
        shim.chmod(0o755)
        self.bridge_port = _free_port()
        self.control_port = _free_port()
        self.internal_port = _free_port()
        self.lock_path = self.tmp / 'gateway.lock'
        self.pid_file = self.tmp / 'gateway.pid'
        self.proc = None
        self._logs = contextlib.ExitStack()
        self.addCleanup(self._logs.close)

    def _cleanup(self):
        self._kill_entrypoint()
        for pid_file in (self.pid_file, self.state / 'bridge.pid', self.state / 'supervisor.pid'):
            if pid_file.exists():
                try:
                    pid = int(pid_file.read_text(encoding='utf-8').strip())
                except ValueError:
                    continue
                if _pid_alive(pid):
                    self._hard_kill(pid)
        shutil.rmtree(self.tmp, ignore_errors=True)

    @staticmethod
    def _hard_kill(pid: int) -> None:
        if os.name == 'nt':
            subprocess.run(['taskkill', '/PID', str(pid), '/F'],
                           capture_output=True, check=False)
            return
        with contextlib.suppress(OSError):
            os.kill(pid, getattr(signal, 'SIGKILL', signal.SIGTERM))

    def _kill_entrypoint(self):
        proc, self.proc = self.proc, None
        if proc is None or proc.poll() is not None:
            return
        if os.name == 'nt':
            subprocess.run(['taskkill', '/PID', str(proc.pid), '/T', '/F'],
                           capture_output=True, check=False)
        else:
            with contextlib.suppress(OSError):
                os.killpg(os.getpgid(proc.pid), signal.SIGKILL)
        with contextlib.suppress(Exception):
            proc.wait(timeout=5)

    def _env(self) -> dict:
        return {
            **os.environ,
            'PATH': str(self.bin) + os.pathsep + os.environ.get('PATH', ''),
            'STATE': str(self.state),
            'FAKE_STATE': str(self.state),
            'JAVSP_APP_DIR': str(self.app),
            'JAVSP_PYTHON': sys.executable,
            'JAVSP_BRIDGE_LAZY': '1',
            'JAVSP_DESKTOP_LAZY': '1',
            'JAVSP_WEB_PORT': '18090',
            'JAVSP_WEB_DATA_DIR': str(self.tmp / 'data'),
            'JAVSP_VENDOR_DIR': str(self.tmp / 'vendor'),
            'JAVSP_BROWSER_BRIDGE_PORT': str(self.bridge_port),
            'JAVSP_BROWSER_BRIDGE_SCRIPT': str(self.state / 'fake_bridge.py'),
            'JAVSP_BRIDGE_IDLE_SECONDS': '1',
            'JAVSP_BRIDGE_START_TIMEOUT': '6',
            'JAVSP_BRIDGE_STOP_TIMEOUT': '2',
            'JAVSP_SIDECAR_TICK_SECONDS': '0.2',
            'JAVSP_SIDECAR_LOCK': str(self.lock_path),
            'JAVSP_SIDECAR_PID_FILE': str(self.pid_file),
            'JAVSP_SIDECAR_TEST_TRANSPORT': '1',
            'JAVSP_XDESKTOP_CONTROL': f'tcp://127.0.0.1:{self.control_port}',
            'JAVSP_XDESKTOP_SUPERVISOR_CONTROL': f'tcp://127.0.0.1:{self.internal_port}',
            'JAVSP_DESKTOP_SUPERVISOR_ENTRY': str(self.state / 'fake_supervisor.py'),
            'JAVSP_DESKTOP_START_TIMEOUT': '6',
            'JAVSP_DESKTOP_STOP_TIMEOUT': '2',
            'JAVSP_DESKTOP_IDLE_SECONDS': '1',
            'JAVSP_DESKTOP_RESPAWN_GRACE': '1',
            'JAVSP_GOOGLE_BROWSER_VNC': '1',
            'DISPLAY': ':97',
            'PYTHONUNBUFFERED': '1',
        }

    # -- helpers ----------------------------------------------------------
    def start_entrypoint(self):
        stdout = self._logs.enter_context(_open_log(self.tmp / 'entry.out'))
        stderr = self._logs.enter_context(_open_log(self.tmp / 'entry.err'))
        kwargs = {'cwd': str(ROOT), 'env': self._env(), 'stdout': stdout, 'stderr': stderr}
        if os.name != 'nt':
            kwargs['start_new_session'] = True
        self.proc = subprocess.Popen([self.sh, str(ENTRYPOINT)], **kwargs)
        self.assertTrue(
            _wait_until(lambda: self._health_ok(), 20),
            'gateway not ready\n' + self.entry_stderr())
        self.assertTrue(_wait_until(lambda: (self.state / 'go.log').exists(), 10),
                        'javsp-go was not exec\'d\n' + self.entry_stderr())
        return self.proc

    def entry_stderr(self) -> str:
        path = self.tmp / 'entry.err'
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

    def _health_ok(self) -> bool:
        try:
            status, payload = self._health()
        except (OSError, http.client.HTTPException):
            return False
        return status == 200 and isinstance(payload, dict) and payload.get('status') == 'ok'

    def _fetch(self):
        started = time.monotonic()
        status, payload = self._request(
            'POST', '/internal/browser/fetch',
            {'token': 't', 'url': 'http://127.0.0.1/', 'timeout': 30}, timeout=10)
        return status, payload, time.monotonic() - started

    def _wait_bridge_ready(self, timeout=15.0) -> int:
        def ready():
            try:
                status, payload = self._health()
            except (OSError, http.client.HTTPException):
                return False
            return status == 200 and bool(payload.get('bridge_running'))
        self.assertTrue(_wait_until(ready, timeout), self.entry_stderr())
        return _read_pid(self.state, 'bridge.pid')

    def _gateway_pid(self) -> int:
        return _read_pid(self.tmp, 'gateway.pid')

    def test_hard_kill_gateway_recovers_through_entrypoint(self):
        self.start_entrypoint()
        go_log = (self.state / 'go.log').read_text(encoding='utf-8').splitlines()
        self.assertIn(f'URL=http://127.0.0.1:{self.bridge_port}', go_log)
        status, health = self._health()
        self.assertEqual(status, 200)
        self.assertTrue(health['lazy'])
        self.assertEqual(health['bridge_state'], 'stopped')
        self.assertEqual(_read_lines(self.state, 'bridge_spawns.log'), [])

        # Cold fetch: quick synthetic job id, bridge starts in the background.
        status, payload, elapsed = self._fetch()
        self.assertEqual(status, 200)
        self.assertLess(elapsed, 1.5)
        self.assertRegex(payload.get('job_id', ''), r'^[\w-]+$')
        first_bridge = self._wait_bridge_ready()
        self.assertTrue(_wait_until(
            lambda: any(line.startswith('fetch ')
                        for line in _read_lines(self.state, 'bridge_calls.log')), 6),
            self.entry_stderr())

        # The active session is visible through the gateway with real fields.
        session = {'id': 'sess-e2e', 'scope': 'go-e2e', 'host': 'example.test',
                   'status': 'waiting', 'phase': 'waiting', 'viewable': True,
                   'needs_interaction': True, 'expires_at': 999.0,
                   'stage_started_at': 1.0, 'phase_deadline': 999.0,
                   'total_deadline': 999.0, 'terminal_reason': '', 'terminal_at': 0.0}
        (self.state / 'sessions.json').write_text(json.dumps([session]), encoding='utf-8')
        status, body = self._request('GET', '/internal/browser/sessions')
        self.assertEqual((status, body), (200, {'sessions': [session]}))
        self.assertEqual(self._health()[1]['sessions'], 1)

        # Session ends; polling must not renew the idle window -> bridge stops.
        (self.state / 'sessions.json').write_text('[]', encoding='utf-8')
        deadline = time.monotonic() + 3.0
        while time.monotonic() < deadline and _pid_alive(first_bridge):
            self._request('GET', '/health')
            self._request('GET', '/internal/browser/sessions')
            time.sleep(0.15)
        self.assertTrue(_wait_until(lambda: not _pid_alive(first_bridge), 6), self.entry_stderr())
        self.assertTrue(_wait_until(
            lambda: self._health()[1]['bridge_state'] == 'stopped', 5), self.entry_stderr())

        # Hard-kill the gateway (container-level crash, no restart): the
        # entrypoint respawn loop must bring up a replacement gateway.
        first_gateway = self._gateway_pid()
        self.assertTrue(first_gateway and _pid_alive(first_gateway))
        self._hard_kill(first_gateway)
        self.assertTrue(_wait_until(lambda: not _pid_alive(first_gateway), 6),
                        'gateway pid did not die')
        self.assertTrue(_wait_until(
            lambda: (self._gateway_pid() not in (0, first_gateway)) and self._health_ok(), 20),
            'entrypoint did not respawn the gateway\n' + self.entry_stderr())
        second_gateway = self._gateway_pid()
        self.assertTrue(_pid_alive(second_gateway))

        # A competing instance must stand down (no duplicate gateway/bridge).
        duplicate = subprocess.run(
            [sys.executable, str(GATEWAY)], cwd=str(ROOT), env=self._env(),
            timeout=15, capture_output=True, text=True, check=False)
        self.assertEqual(duplicate.returncode, 0, duplicate.stderr)
        self.assertIn('standing down', duplicate.stderr)
        self.assertEqual(self._gateway_pid(), second_gateway)

        # Next fetch after the kill works without any container restart.
        status, payload, elapsed = self._fetch()
        self.assertEqual(status, 200)
        self.assertLess(elapsed, 1.5)
        second_bridge = self._wait_bridge_ready()
        self.assertNotEqual(second_bridge, first_bridge)
        self.assertEqual(_read_lines(self.state, 'bridge_spawns.log'),
                         [str(first_bridge), str(second_bridge)])
        self.assertTrue(_wait_until(
            lambda: len([line for line in _read_lines(self.state, 'bridge_calls.log')
                         if line.startswith('fetch ')]) == 2, 6), self.entry_stderr())

        # Session visibility still works on the replacement gateway.
        (self.state / 'sessions.json').write_text(json.dumps([session]), encoding='utf-8')
        status, body = self._request('GET', '/internal/browser/sessions')
        self.assertEqual((status, body), (200, {'sessions': [session]}))
        (self.state / 'sessions.json').write_text('[]', encoding='utf-8')

        # Container exit path: stopping the gateway leaves no bridge/supervisor
        # children behind (children watch JAVSP_PARENT_PID).
        supervisor_pid = _read_pid(self.state, 'supervisor.pid')
        if os.name == 'nt':
            subprocess.run(['taskkill', '/PID', str(second_gateway), '/F'],
                           capture_output=True, check=False)
        else:
            os.kill(second_gateway, signal.SIGTERM)
        self.assertTrue(_wait_until(lambda: not _pid_alive(second_bridge), 10), self.entry_stderr())
        if supervisor_pid:
            self.assertTrue(_wait_until(lambda: not _pid_alive(supervisor_pid), 10),
                            self.entry_stderr())
        self._kill_entrypoint()


if __name__ == '__main__':
    unittest.main()
