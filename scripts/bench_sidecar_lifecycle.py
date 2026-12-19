#!/usr/bin/env python3
"""Compare the three item-212 candidates on one host (no NAS, no Chromium).

Stacks (same Go binary, same fake/real bridge scripts):

1. ``baseline``      resident ``scripts/go_browser_bridge.py`` on 8095 (default,
                     ``JAVSP_BRIDGE_LAZY=0``) — rolled back/current layout.
2. ``py-gateway``    the a8a5a142 candidate: a resident Python gateway on 8095
                     that spawns the bridge on demand (extracted from commit
                     a8a5a142 or passed with --py-gateway).
3. ``go-managed``    this candidate: ``JAVSP_BRIDGE_LAZY=1`` lets javsp-go own
                     127.0.0.1:8095 in-process and spawn the bridge on demand;
                     idle tree has no Python gateway and no bridge child.

Measured:
* **whole-tree idle memory** (Go process tree + variant sibling tree; the
  desktop supervisor/Xvfb is identical in every stack and is reported as a
  separate nonzero constant instead of being measured here),
* **first truly usable time** for a manual-browser request: POST fetch until
  the active session is visible in GET /internal/browser/sessions AND the
  result poll returns the terminal ``done`` state (or the bridge's real
  terminal state for the real-bridge run). The POST acknowledgement time
  ("受理时间") is reported separately and is not the comparison criterion.

On Linux the script reads VmRSS and Pss from /proc; on Windows it falls back to
psutil RSS. Build/find javsp-go with --go-binary, JAVSP_GO_BINARY, or --go.
"""
from __future__ import annotations

import argparse
import contextlib
import http.client
import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parent.parent
REAL_BRIDGE = ROOT / 'scripts' / 'go_browser_bridge.py'
FAKE_BRIDGE = r'''
import ctypes, json, os, signal, sys, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

state = Path(os.environ['FAKE_STATE'])
argv = sys.argv[1:]
port = int(argv[argv.index('--port') + 1])
pid = os.getpid()
(state / 'pid').write_text(str(pid), encoding='utf-8')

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

delay = state / 'startup_delay'
if delay.exists():
    time.sleep(float(delay.read_text(encoding='utf-8').strip() or '0'))
log('events.log', 'listening')

lock = threading.Lock()
jobs = {}
sessions = []
complete_after = 0.0
complete_delay = 0.2
cd = state / 'complete_delay'
if cd.exists():
    try:
        complete_delay = float(cd.read_text(encoding='utf-8').strip())
    except ValueError:
        pass
stop = threading.Event()
seq = {'n': 0}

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
            with lock:
                count = len(sessions)
            self._json(200, {'status': 'ok', 'service': 'javsp-browser-bridge',
                             'sessions': count})
        elif self.path == '/internal/browser/sessions':
            with lock:
                payload = list(sessions)
            self._json(200, {'sessions': payload})
        elif self.path.startswith('/internal/browser/result/'):
            job = self.path[len('/internal/browser/result/'):].split('?', 1)[0]
            with lock:
                item = jobs.get(job)
                ready = bool(item and time.monotonic() >= item['complete_at'])
            if item is None:
                self._json(404, {'detail': '人工验证请求不存在、已过期或任务不匹配'})
            elif ready:
                self._json(200, {'state': 'done', 'result': {
                    'status': 200, 'url': 'http://127.0.0.1/',
                    'response': '<html>bench</html>'}})
            else:
                self._json(200, {'state': 'pending'})
        else:
            self._json(404, {'detail': 'not found'})

    def do_POST(self):
        length = int(self.headers.get('Content-Length') or '0')
        body = self.rfile.read(length) if length else b''
        if self.path == '/internal/browser/fetch':
            global complete_after
            with lock:
                seq['n'] += 1
                job = 'job-%d-%d' % (pid, seq['n'])
                complete_at = time.monotonic() + complete_delay
                jobs[job] = {'complete_at': complete_at}
                sessions.append({
                    'id': 'sess-bench', 'scope': 'bench', 'host': 'example.test',
                    'status': 'waiting', 'phase': 'waiting', 'viewable': True,
                    'needs_interaction': True, 'expires_at': 999.0,
                    'stage_started_at': 1.0, 'phase_deadline': 999.0,
                    'total_deadline': 999.0, 'terminal_reason': '',
                    'terminal_at': 0.0,
                })
            log('fetch.log', job)
            self._json(200, {'job_id': job})
        elif self.path == '/internal/browser/scopes/close':
            with lock:
                sessions.clear()
                jobs.clear()
            self._json(200, {'ok': True})
        else:
            self._json(404, {'detail': 'not found'})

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
try:
    server.serve_forever(poll_interval=0.05)
finally:
    log('events.log', 'exit')
    server.server_close()
'''


@contextlib.contextmanager
def _open_log(path):
    with open(path, 'a', encoding='utf-8') as handle:
        yield handle


def _free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as probe:
        probe.bind(('127.0.0.1', 0))
        return probe.getsockname()[1]


def _go_binary(args) -> str:
    for candidate in (args.go_binary, os.environ.get('JAVSP_GO_BINARY', '')):
        if candidate and Path(candidate).is_file():
            return str(Path(candidate).resolve())
    go = args.go or os.environ.get('JAVSP_GO', '') or shutil.which('go') or ''
    if not go:
        raise SystemExit('go toolchain/binary not found: pass --go-binary or --go (or set JAVSP_GO)')
    target_dir = Path(tempfile.mkdtemp(prefix='javsp-go-bench-build-'))
    target = target_dir / ('javsp-go.exe' if os.name == 'nt' else 'javsp-go')
    env = {**os.environ, 'CGO_ENABLED': '0',
           'PATH': str(Path(go).parent) + os.pathsep + os.environ.get('PATH', '')}
    result = subprocess.run(
        [go, 'build', '-trimpath', '-buildvcs=false', '-o', str(target), '.'],
        cwd=str(ROOT / 'go'), env=env, capture_output=True, text=True, encoding='utf-8', errors='replace', check=False)
    if result.returncode != 0:
        raise SystemExit(f'go build failed: {result.stderr[-600:]}')
    return str(target)


def _extract_py_gateway(explicit: str) -> str:
    if explicit:
        return explicit if Path(explicit).is_file() else ''
    try:
        result = subprocess.run(
            ['git', '-C', str(ROOT), 'show', 'a8a5a142:scripts/go_sidecar_gateway.py'],
            capture_output=True, text=True, encoding='utf-8', errors='replace',
            timeout=15, check=False)
    except (OSError, subprocess.TimeoutExpired):
        return ''
    if result.returncode != 0 or not result.stdout.strip():
        return ''
    out = Path(tempfile.mkdtemp(prefix='javsp-py-gateway-')) / 'go_sidecar_gateway.py'
    out.write_text(result.stdout, encoding='utf-8')
    return str(out)


def _http(port: int, method: str, path: str, payload: Any = None, timeout: float = 10.0):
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


def _wait_until(predicate, timeout: float, interval: float = 0.05):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        value = predicate()
        if value:
            return value
        time.sleep(interval)
    return predicate()


def _health_ok(port: int) -> bool:
    try:
        status, payload = _http(port, 'GET', '/health', timeout=2)
    except (OSError, http.client.HTTPException):
        return False
    return status == 200 and isinstance(payload, dict) and payload.get('status') == 'ok'


def _proc_tree(roots: list) -> list:
    """Return all live pids in the trees rooted at ``roots`` (inclusive)."""
    roots = [pid for pid in roots if pid and _pid_alive(pid)]
    if not roots:
        return []
    if os.name == 'nt':
        try:
            import psutil
        except Exception:  # noqa: BLE001 - optional dependency for Windows RSS
            return roots
        pids = set(roots)
        for pid in list(roots):
            try:
                children = psutil.Process(pid).children(recursive=True)
            except Exception:  # noqa: BLE001 - process may vanish
                children = []
            for child in children:
                pids.add(child.pid)
        return sorted(pids)
    children: dict[int, list] = {}
    for entry in Path('/proc').iterdir():
        if not entry.name.isdigit():
            continue
        try:
            fields = (entry / 'stat').read_text(encoding='utf-8', errors='replace').rsplit(')', 1)[1].split()
            ppid = int(fields[1])
        except (OSError, ValueError, IndexError):
            continue
        children.setdefault(ppid, []).append(int(entry.name))
    seen = set()
    stack = list(roots)
    while stack:
        pid = stack.pop()
        if pid in seen:
            continue
        seen.add(pid)
        stack.extend(children.get(pid, []))
    return sorted(seen)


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


def _memory(pid: int) -> dict:
    if os.name != 'nt':
        rss = None
        status = Path(f'/proc/{pid}/status')
        if status.exists():
            for line in status.read_text(encoding='utf-8', errors='replace').splitlines():
                if line.startswith('VmRSS:'):
                    parts = line.split()
                    if len(parts) >= 2:
                        rss = int(parts[1])
                    break
        pss = None
        rollup = Path(f'/proc/{pid}/smaps_rollup')
        if rollup.exists():
            for line in rollup.read_text(encoding='utf-8', errors='replace').splitlines():
                if line.startswith('Pss:'):
                    parts = line.split()
                    if len(parts) >= 2:
                        pss = int(parts[1])
                    break
        return {'rss_kib': rss, 'pss_kib': pss, 'source': 'proc'}
    try:
        import psutil
        return {'rss_kib': int(psutil.Process(pid).memory_info().rss // 1024),
                'pss_kib': None, 'source': 'psutil-rss'}
    except Exception:  # noqa: BLE001 - optional dependency for Windows RSS
        return {'rss_kib': None, 'pss_kib': None, 'source': 'unavailable'}


def _tree_memory(roots: list) -> dict:
    pids = _proc_tree(roots)
    total_rss = 0
    total_pss = 0
    have_rss = False
    have_pss = True
    per = []
    for pid in pids:
        item = _memory(pid)
        per.append({'pid': pid, **item})
        if item['rss_kib'] is not None:
            total_rss += item['rss_kib']
            have_rss = True
        if item['pss_kib'] is not None:
            total_pss += item['pss_kib']
        else:
            have_pss = False
    return {'pids': pids, 'per_process': per,
            'rss_kib': total_rss if have_rss else None,
            'pss_kib': total_pss if (have_pss and pids) else None}


def _terminate(proc) -> None:
    if proc is None or proc.poll() is not None:
        return
    with contextlib.suppress(OSError):
        proc.terminate()
    try:
        proc.wait(timeout=6)
    except subprocess.TimeoutExpired:
        with contextlib.suppress(OSError):
            proc.kill()
        with contextlib.suppress(Exception):
            proc.wait(timeout=3)


class Stack:
    """One candidate stack: built javsp-go plus the variant sidecar process."""

    def __init__(self, kind: str, go_binary: str, py_gateway: str, tmp: Path):
        self.kind = kind
        self.go_binary = go_binary
        self.py_gateway = py_gateway
        self.tmp = tmp
        self.state = tmp / ('state-' + kind)
        self.state.mkdir(parents=True, exist_ok=True)
        self.bridge_port = _free_port()
        self.web_port = _free_port()
        self.go: subprocess.Popen | None = None
        self.extra: subprocess.Popen | None = None
        self.fake_bridge = self.state / 'fake_bridge.py'
        self.fake_bridge.write_text(FAKE_BRIDGE, encoding='utf-8')
        self.logs = contextlib.ExitStack()
        self.add_log = None

    def _log_handle(self, name: str):
        return self.logs.enter_context(_open_log(self.tmp / f'{self.kind}-{name}.log'))

    def start(self, *, bridge_script: Path, startup_delay: float = 0.0) -> None:
        if startup_delay > 0:
            (self.state / 'startup_delay').write_text(str(startup_delay), encoding='utf-8')
        env = {
            **os.environ,
            'FAKE_STATE': str(self.state),
            'JAVSP_PYTHON': sys.executable,
            'JAVSP_WEB_PORT': str(self.web_port),
            'JAVSP_WEB_DATA_DIR': str(self.tmp / ('data-' + self.kind)),
            'JAVSP_VENDOR_DIR': str(ROOT / 'vendor' / 'JavSP'),
            'JAVSP_MANUAL_BROWSER_URL': f'http://127.0.0.1:{self.bridge_port}',
            'JAVSP_BROWSER_BRIDGE_PORT': str(self.bridge_port),
            'JAVSP_BRIDGE_LAZY': '0',
            'DISPLAY': ':99',
            'PYTHONUNBUFFERED': '1',
        }
        if self.kind == 'baseline':
            self.extra = subprocess.Popen(
                [sys.executable, str(bridge_script), '--port', str(self.bridge_port)],
                env={**env, 'JAVSP_BROWSER_BRIDGE_PORT': str(self.bridge_port),
                     'JAVSP_GOOGLE_BROWSER_VNC': '0' if bridge_script == REAL_BRIDGE else env.get('JAVSP_GOOGLE_BROWSER_VNC', '0')},
                cwd=str(ROOT), stdout=self._log_handle('extra'),
                stderr=subprocess.STDOUT)
            if not _wait_until(lambda: _health_ok(self.bridge_port), 30):
                raise RuntimeError('baseline resident bridge did not become ready')
        elif self.kind == 'py-gateway':
            gateway_env = {
                **env,
                'JAVSP_BROWSER_BRIDGE_SCRIPT': str(bridge_script),
                'JAVSP_DESKTOP_LAZY': '0',
                'JAVSP_GOOGLE_BROWSER_VNC': '0',
                'JAVSP_BRIDGE_IDLE_SECONDS': '300',
                'JAVSP_SIDECAR_TICK_SECONDS': '0.2',
                'JAVSP_SIDECAR_LOCK': str(self.tmp / ('gateway-' + self.kind + '.lock')),
                'JAVSP_SIDECAR_PID_FILE': str(self.tmp / ('gateway-' + self.kind + '.pid')),
            }
            self.extra = subprocess.Popen(
                [sys.executable, self.py_gateway], env=gateway_env,
                cwd=str(ROOT), stdout=self._log_handle('extra'),
                stderr=subprocess.STDOUT)
            if not _wait_until(lambda: _health_ok(self.bridge_port), 20):
                raise RuntimeError('python gateway did not become ready')
        elif self.kind == 'go-managed':
            env['JAVSP_BRIDGE_LAZY'] = '1'
            env['JAVSP_BROWSER_BRIDGE_SCRIPT'] = str(bridge_script)
            env['JAVSP_BRIDGE_IDLE_SECONDS'] = '300'
            env['JAVSP_SIDECAR_TICK_SECONDS'] = '0.2'
            env['JAVSP_GOOGLE_BROWSER_VNC'] = '0'
        else:
            raise ValueError(self.kind)
        go_process = subprocess.Popen(
            [self.go_binary,
             '-data-dir', env['JAVSP_WEB_DATA_DIR'],
             '-web-dir', str(ROOT / 'javsp_web' / 'web'),
             '-vendor-dir', env['JAVSP_VENDOR_DIR'],
             '-novnc-dir', str(self.tmp / 'novnc'),
             '-python', sys.executable,
             '-deployment', 'exe', '-no-scheduler', '-no-task-workers'],
            cwd=str(ROOT), env=env, stdout=self._log_handle('go'), stderr=subprocess.STDOUT)
        self.go = go_process
        if not _wait_until(lambda: go_process.poll() is None and _health_ok(self.web_port), 30):
            raise RuntimeError(f'{self.kind}: javsp-go did not become ready')
        if not _wait_until(lambda: _health_ok(self.bridge_port), 20):
            raise RuntimeError(f'{self.kind}: bridge contract port {self.bridge_port} not ready')

    def roots(self) -> list:
        roots = []
        if self.go is not None and self.go.poll() is None:
            roots.append(self.go.pid)
        if self.extra is not None and self.extra.poll() is None:
            roots.append(self.extra.pid)
        return roots

    def memory(self) -> dict:
        roots = self.roots()
        data = _tree_memory(roots)
        data['components'] = {}
        for label, proc in (('go', self.go), ('extra', self.extra)):
            if proc is not None and proc.poll() is None:
                item = _memory(proc.pid)
                data['components'][label] = item
        return data

    def fetch_timing(self, *, real_bridge: bool) -> dict:
        if real_bridge:
            payload = {'token': 't', 'url': 'ftp://invalid/', 'timeout': 5}
        else:
            payload = {'token': 't', 'url': 'http://127.0.0.1/', 'timeout': 30}
        started = time.monotonic()
        status, body = _http(self.bridge_port, 'POST', '/internal/browser/fetch',
                             payload, timeout=10)
        ack = time.monotonic() - started
        if status != 200 or not isinstance(body, dict) or not body.get('job_id'):
            return {'error': f'fetch {status} {body}'}
        job_id = body['job_id']
        usable = None
        session_seen = False
        terminal_state = None
        deadline = time.monotonic() + (30 if real_bridge else 15)
        while time.monotonic() < deadline:
            try:
                st_s, sessions = _http(self.bridge_port, 'GET', '/internal/browser/sessions',
                                       timeout=3)
                if st_s == 200 and isinstance(sessions, dict):
                    rows = sessions.get('sessions') or []
                    if any(row.get('id') == 'sess-bench' for row in rows if isinstance(row, dict)):
                        session_seen = True
            except (OSError, http.client.HTTPException):
                pass
            try:
                st_r, result = _http(
                    self.bridge_port, 'GET',
                    f'/internal/browser/result/{job_id}?token=t', timeout=3)
            except (OSError, http.client.HTTPException):
                st_r, result = 0, None
            if st_r == 200 and isinstance(result, dict):
                state = result.get('state')
                if state and state != 'pending':
                    terminal_state = state
                    if real_bridge or session_seen:
                        usable = time.monotonic() - started
                        break
            time.sleep(0.05)
        return {
            'job_id': job_id,
            'synthetic': job_id.startswith('pending-'),
            'ack_seconds': round(ack, 4),
            'usable_seconds': None if usable is None else round(usable, 4),
            'session_visible': session_seen,
            'terminal_state': terminal_state,
        }

    def close(self) -> None:
        _terminate(self.go)
        _terminate(self.extra)
        self.logs.close()


def _run_memory(bench, go_binary: str, py_gateway: str) -> dict:
    results = {}
    scenarios = {
        'baseline': REAL_BRIDGE,
        'py-gateway': None,      # fake bridge script only used if spawned; idle has none
        'go-managed': REAL_BRIDGE,
    }
    for kind, script in scenarios.items():
        stack = Stack(kind, go_binary, py_gateway, Path(bench))
        try:
            bridge_script = script or REAL_BRIDGE
            if kind == 'py-gateway':
                # The gateway receives the real bridge script; it is not
                # spawned while idle.
                stack.start(bridge_script=REAL_BRIDGE, startup_delay=0.0)
            else:
                stack.start(bridge_script=bridge_script, startup_delay=0.0)
            time.sleep(0.8)
            results[kind] = stack.memory()
        finally:
            stack.close()
    return results


def _run_fake_timing(bench, go_binary: str, py_gateway: str) -> dict:
    results = {}
    for kind in ('baseline', 'py-gateway', 'go-managed'):
        state_dir = Path(bench) / f'timing-{kind}'
        state_dir.mkdir(parents=True, exist_ok=True)
        fake_script = state_dir / 'fake_bridge.py'
        fake_script.write_text(FAKE_BRIDGE, encoding='utf-8')
        stack = Stack(kind, go_binary, py_gateway, Path(bench))
        # Stack creates its own state dir; point the fake script state to it.
        fake_in_state = stack.state / 'fake_bridge.py'
        fake_in_state.write_text(FAKE_BRIDGE, encoding='utf-8')
        try:
            stack.start(bridge_script=fake_in_state, startup_delay=0.8)
            results[kind] = stack.fetch_timing(real_bridge=False)
        finally:
            stack.close()
    return results


def _run_real_timing(bench, go_binary: str, py_gateway: str) -> dict:
    results = {}
    for kind in ('baseline', 'py-gateway', 'go-managed'):
        stack = Stack(kind, go_binary, py_gateway, Path(bench))
        try:
            stack.start(bridge_script=REAL_BRIDGE, startup_delay=0.0)
            results[kind] = stack.fetch_timing(real_bridge=True)
        finally:
            stack.close()
    return results


def _format(payload: dict) -> str:
    def mb(value):
        if value is None:
            return 'n/a'
        return f'{value / 1024:.1f} MiB'

    lines = ['# Sidecar lifecycle comparison (item 212)', '']
    memory = payload.get('idle_memory', {})
    if memory:
        lines.append('## Idle whole-tree memory (desktop supervisor identical across stacks, excluded)')
        for kind, data in memory.items():
            parts = ', '.join(f'{label}={mb(item.get("rss_kib"))}'
                              for label, item in (data.get('components') or {}).items())
            pss = f", PSS {data.get('pss_kib') / 1024:.1f} MiB" if data.get('pss_kib') else ''
            lines.append(f'- {kind}: RSS {mb(data.get("rss_kib"))}{pss} '
                         f'({len(data.get("pids") or [])} process(es): {parts})')
        lines.append('')
    fake = payload.get('first_usable_fake_bridge', {})
    if fake:
        lines.append('## First truly usable (fake bridge: 0.8 s cold start, 0.2 s session completion)')
        lines.append('| stack | POST ack (not the criterion) | session visible + result done |')
        lines.append('| --- | ---: | ---: |')
        for kind, data in fake.items():
            lines.append(f'| {kind} | {data.get("ack_seconds")} s | {data.get("usable_seconds")} s |')
        lines.append('')
    real = payload.get('first_usable_real_bridge', {})
    if real:
        lines.append('## First truly usable (real bridge script, invalid scheme: spawn + terminal result)')
        lines.append('| stack | POST ack (not the criterion) | first terminal result |')
        lines.append('| --- | ---: | ---: |')
        for kind, data in real.items():
            lines.append(f'| {kind} | {data.get("ack_seconds")} s | {data.get("usable_seconds")} s '
                         f'(state={data.get("terminal_state")}) |')
        lines.append('')
    for note in payload.get('notes', []):
        lines.append(f'- note: {note}')
    return '\n'.join(lines) + '\n'


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--go-binary', default='', help='prebuilt javsp-go binary')
    parser.add_argument('--go', default='', help='go toolchain binary (builds javsp-go)')
    parser.add_argument('--py-gateway', default='', help='path to a8a5a142 go_sidecar_gateway.py')
    parser.add_argument('--json', action='store_true')
    parser.add_argument('--skip-real', action='store_true', help='skip the real-bridge timing run')
    parser.add_argument('--skip-fake', action='store_true', help='skip the fake-bridge timing run')
    args = parser.parse_args(argv)
    go_binary = _go_binary(args)
    py_gateway = _extract_py_gateway(args.py_gateway)
    notes = []
    if not py_gateway:
        notes.append('a8a5a142 python gateway script not found; py-gateway stack skipped')
    bench = tempfile.mkdtemp(prefix='javsp-sidecar-bench-')
    payload: dict = {'notes': notes}
    try:
        payload['idle_memory'] = _run_memory(bench, go_binary, py_gateway)
        if not args.skip_fake:
            payload['first_usable_fake_bridge'] = _run_fake_timing(bench, go_binary, py_gateway)
        if not args.skip_real:
            payload['first_usable_real_bridge'] = _run_real_timing(bench, go_binary, py_gateway)
        notes.append('desktop supervisor/Xvfb (52.0 + 15.8 MiB Linux baseline RSS, 189 B11) '
                     'is identical in all stacks and not included in the measured tree')
        notes.append('Windows measurements are RSS (psutil); PSS requires Linux /proc smaps_rollup')
    finally:
        shutil.rmtree(bench, ignore_errors=True)
    if args.json:
        print(json.dumps(payload, ensure_ascii=False, indent=2, sort_keys=True))
    else:
        print(_format(payload), end='')
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
