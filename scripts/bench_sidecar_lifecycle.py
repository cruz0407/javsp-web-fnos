#!/usr/bin/env python3
"""Measure the on-demand sidecar gateway (item 212).

Produces the numbers the plan asks for without touching the NAS:

* resident baseline: ``python scripts/go_browser_bridge.py`` running idle,
* lazy idle: the gateway alone, with no bridge child,
* first-call cost: ``POST /internal/browser/fetch`` with an invalid scheme so
  the real bridge spawns (heavy Selenium import) but no Chromium session starts,
* hard-kill cleanup: gateway SIGKILL leaves no bridge child behind.

On Linux it reports PSS from ``/proc/<pid>/smaps_rollup`` and VmRSS from
``/proc/<pid>/status``.  On Windows/macOS it falls back to psutil RSS when
available and marks PSS as unavailable.  ``--json`` emits machine-readable
output; exit status is 0 when the lazy idle probe is smaller than the resident
baseline (the invariant behind the change).
"""
from __future__ import annotations

import argparse
import contextlib
import http.client
import json
import os
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
GATEWAY = ROOT / 'scripts' / 'go_sidecar_gateway.py'
BRIDGE = ROOT / 'scripts' / 'go_browser_bridge.py'


def _free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as probe:
        probe.bind(('127.0.0.1', 0))
        return probe.getsockname()[1]


def _memory(pid: int) -> dict:
    """Return {"rss_kib": int|None, "pss_kib": int|None, "source": str}."""
    if pid <= 0:
        return {'rss_kib': None, 'pss_kib': None, 'source': 'none'}
    status = Path(f'/proc/{pid}/status')
    rollup = Path(f'/proc/{pid}/smaps_rollup')
    if status.exists():
        rss = None
        for line in status.read_text(encoding='utf-8', errors='replace').splitlines():
            if line.startswith('VmRSS:'):
                parts = line.split()
                if len(parts) >= 2:
                    rss = int(parts[1])
                break
        pss = None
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
        rss = int(psutil.Process(pid).memory_info().rss // 1024)
        return {'rss_kib': rss, 'pss_kib': None, 'source': 'psutil-rss'}
    except Exception:  # noqa: BLE001 - psutil may be absent or the process gone
        return {'rss_kib': None, 'pss_kib': None, 'source': 'unavailable'}


def _http(port: int, method: str, path: str, payload=None, timeout: float = 20.0):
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
        with contextlib.suppress(OSError):
            connection.close()


def _wait(predicate, timeout: float, interval: float = 0.05):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        value = predicate()
        if value:
            return value
        time.sleep(interval)
    return predicate()


def _child_pids(pid: int) -> list:
    path = Path(f'/proc/{pid}/task/{pid}/children')
    if path.exists():
        try:
            return [int(item) for item in path.read_text().split()]
        except (OSError, ValueError):
            return []
    try:
        import psutil
        return [child.pid for child in psutil.Process(pid).children(recursive=True)]
    except Exception:  # noqa: BLE001 - children are best-effort
        return []


def _stop(proc, timeout: float = 10.0) -> None:
    if proc is None or proc.poll() is not None:
        return
    with contextlib.suppress(OSError):
        proc.terminate()
    try:
        proc.wait(timeout=timeout)
    except subprocess.TimeoutExpired:
        with contextlib.suppress(OSError):
            proc.kill()
        with contextlib.suppress(Exception):
            proc.wait(timeout=3)


def run() -> dict:
    result: dict = {'notes': []}
    tmp = Path(tempfile.mkdtemp(prefix='javsp-sidecar-measure-'))
    port = _free_port()
    env = {
        **os.environ,
        'JAVSP_PYTHON': sys.executable,
        'JAVSP_BROWSER_BRIDGE_PORT': str(port),
        'JAVSP_BROWSER_BRIDGE_SCRIPT': str(BRIDGE),
        'JAVSP_BRIDGE_IDLE_SECONDS': '300',
        'JAVSP_BRIDGE_START_TIMEOUT': '25',
        'JAVSP_SIDECAR_TICK_SECONDS': '0.5',
        'JAVSP_SIDECAR_LOCK': str(tmp / 'gateway.lock'),
        'JAVSP_SIDECAR_PID_FILE': str(tmp / 'gateway.pid'),
        'JAVSP_DESKTOP_LAZY': '0',
        'JAVSP_GOOGLE_BROWSER_VNC': '0',
        'PYTHONUNBUFFERED': '1',
    }
    resident = None
    gateway = None
    try:
        # 1. Resident baseline: the bridge as docker-entrypoint-go.sh used to
        #    start it (idle, no session).
        bridge_port = _free_port()
        resident = subprocess.Popen(
            [sys.executable, str(BRIDGE), '--port', str(bridge_port)],
            cwd=str(ROOT), env={**env, 'JAVSP_BROWSER_BRIDGE_PORT': str(bridge_port)},
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        if not _wait(lambda: _health_ok(bridge_port), 30):
            raise RuntimeError('resident bridge did not become ready')
        time.sleep(0.5)
        result['resident_bridge_kib'] = _memory(resident.pid)
        started = time.monotonic()
        status, body = _http(
            bridge_port, 'POST', '/internal/browser/fetch',
            {'token': 'measure-token', 'url': 'ftp://invalid/', 'timeout': 5}, timeout=20)
        result['resident_fetch_seconds'] = round(time.monotonic() - started, 3)
        result['resident_fetch_status'] = status
        result['resident_fetch_job'] = bool(
            isinstance(body, dict) and body.get('job_id'))
        _stop(resident)
        resident = None

        # 2. Lazy idle: the gateway alone, no bridge child.
        gateway = subprocess.Popen(
            [sys.executable, str(GATEWAY)], cwd=str(ROOT), env=env,
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        if not _wait(lambda: _health_ok(port), 20):
            raise RuntimeError('gateway did not become ready')
        time.sleep(0.5)
        result['gateway_idle_kib'] = _memory(gateway.pid)
        result['gateway_idle_children'] = len(_child_pids(gateway.pid))
        _, health = _http(port, 'GET', '/health')
        result['gateway_idle_health'] = health

        # 3. Cold first call: the invalid scheme makes the real bridge spawn
        #    (full Selenium import) while its session thread fails before any
        #    Chromium launch. The POST only acks a synthetic job id; the spawn
        #    cost is visible on the result poll.
        payload = {'token': 'measure-token', 'url': 'ftp://invalid/', 'timeout': 5}
        started = time.monotonic()
        status, body = _http(port, 'POST', '/internal/browser/fetch', payload, timeout=20)
        result['first_call_seconds'] = round(time.monotonic() - started, 3)
        result['first_call_status'] = status
        job_id = body.get('job_id', '') if isinstance(body, dict) else ''
        result['first_call_job'] = bool(job_id)
        result['first_call_synthetic'] = job_id.startswith('pending-')
        started = time.monotonic()
        ready = _wait(lambda: _health_ok(port) and bool(
            (_http(port, 'GET', '/health')[1] or {}).get('bridge_running')), 30)
        result['cold_to_bridge_ready_seconds'] = round(time.monotonic() - started, 3)
        result['cold_bridge_ready'] = bool(ready)
        started = time.monotonic()
        final_state = None
        if job_id:
            for _ in range(400):
                rstatus, payload_body = _http(
                    port, 'GET', f'/internal/browser/result/{job_id}?token=measure-token',
                    timeout=3)
                if rstatus == 200 and isinstance(payload_body, dict):
                    final_state = payload_body.get('state')
                    if final_state and final_state != 'pending':
                        break
                time.sleep(0.05)
        result['cold_first_result_seconds'] = round(time.monotonic() - started, 3)
        result['cold_final_state'] = final_state
        started = time.monotonic()
        status, warm = _http(port, 'POST', '/internal/browser/fetch', payload, timeout=20)
        result['warm_fetch_seconds'] = round(time.monotonic() - started, 3)
        result['warm_fetch_status'] = status
        result['warm_fetch_job'] = isinstance(warm, dict) and bool(warm.get('job_id'))
        time.sleep(0.5)
        children = _child_pids(gateway.pid)
        result['bridge_child_kib'] = [_memory(pid) for pid in children]
        result['bridge_child_count'] = len(children)

        # 4. Hard kill: no bridge child may outlive the gateway.
        killed_at = time.monotonic()
        with contextlib.suppress(OSError):
            gateway.kill()
        gateway.wait(timeout=10)
        gateway = None
        _wait(lambda: not any(_pid_alive(pid) for pid in children), 8)
        result['orphans_after_kill'] = sum(
            1 for pid in children if _pid_alive(pid))
        result['orphan_cleanup_seconds'] = round(time.monotonic() - killed_at, 2)
        result['notes'].append('idle stop after a session is bounded below by the '
                               'bridge terminal-record TTL (60s) plus the idle window')
        return result
    finally:
        _stop(resident)
        _stop(gateway)


def _health_ok(port: int) -> bool:
    try:
        status, payload = _http(port, 'GET', '/health', timeout=2)
    except (OSError, http.client.HTTPException):
        return False
    return status == 200 and isinstance(payload, dict) and payload.get('status') == 'ok'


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
    except OSError:
        return False
    return True


def _format(result: dict) -> str:
    def mem(value):
        if not isinstance(value, dict):
            return 'n/a'
        parts = []
        if value.get('pss_kib') is not None:
            parts.append(f"PSS {value['pss_kib'] / 1024:.1f} MiB")
        if value.get('rss_kib') is not None:
            parts.append(f"RSS {value['rss_kib'] / 1024:.1f} MiB")
        return ', '.join(parts) or value.get('source', 'n/a')

    lines = [
        '# Sidecar lifecycle measurement (item 212)',
        '',
        f"- resident bridge (idle): {mem(result.get('resident_bridge_kib'))}",
        (f"- lazy gateway only (idle): {mem(result.get('gateway_idle_kib'))}, "
         f"children={result.get('gateway_idle_children')}"),
        (f"- resident bridge /fetch latency: {result.get('resident_fetch_seconds')} s"),
        (f"- candidate cold /fetch POST ack: {result.get('first_call_seconds')} s "
         f"(synthetic={result.get('first_call_synthetic')}); bridge ready after "
         f"{result.get('cold_to_bridge_ready_seconds')} s; first non-pending result after "
         f"{result.get('cold_first_result_seconds')} s (state={result.get('cold_final_state')})"),
        (f"- candidate warm /fetch latency: {result.get('warm_fetch_seconds')} s"),
        f"- bridge child after first call: {result.get('bridge_child_count')} process(es): "
        + ', '.join(mem(item) for item in result.get('bridge_child_kib', [])),
        (f"- orphans after gateway SIGKILL: {result.get('orphans_after_kill')} "
         f"(child exit within {result.get('orphan_cleanup_seconds')} s)"),
    ]
    for note in result.get('notes', []):
        lines.append(f'- note: {note}')
    return '\n'.join(lines) + '\n'


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--json', action='store_true', help='emit JSON')
    args = parser.parse_args(argv)
    result = run()
    if args.json:
        print(json.dumps(result, ensure_ascii=False, indent=2, sort_keys=True))
    else:
        print(_format(result), end='')
    resident = result.get('resident_bridge_kib') or {}
    idle = result.get('gateway_idle_kib') or {}
    savings = None
    if resident.get('pss_kib') is not None and idle.get('pss_kib') is not None:
        savings = resident['pss_kib'] - idle['pss_kib']
    elif resident.get('rss_kib') is not None and idle.get('rss_kib') is not None:
        savings = resident['rss_kib'] - idle['rss_kib']
    if savings is None:
        return 3
    return 0 if savings > 0 else 4


if __name__ == '__main__':
    raise SystemExit(main())
