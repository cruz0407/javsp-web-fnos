#!/usr/bin/env python3
"""Item 189 (B8) same-runner Python vs Go performance comparison.

Starts the current Python server (``python -m uvicorn javsp_web.server:app``)
and the Go binary (``./javsp-go``) one after the other on the *same* loopback
port against copies of one shared fixture (``scripts/gen_perf_fixture.py``),
and records:

* cold start to ``GET /health`` 200 (3 runs, median)
* first (cold) overview request after the background image scan is paused
* idle resident memory (``/proc/<pid>/status`` VmRSS) and high-water mark
* hot ``GET /api/tasks?view=overview&limit=24`` p50/p95 over 200 requests on a
  keep-alive connection with one reused admin session cookie
* 5 concurrent clients p95 over 200 requests
* ETag stability and ``If-None-Match`` -> 304 sanity

The harness reads the fixture copies read-only, never touches real data, and
writes a Markdown comparison table plus a JSON document with every raw sample.

Usage:

    python scripts/bench_perf_compare.py --fixtures .perf-fixtures \\
        --go-binary ./javsp-go --python python \\
        --report .perf-out/perf-compare.md --json .perf-out/perf-compare.json
    python scripts/bench_perf_compare.py --collect-sizes .perf-out/sizes.json \\
        --go-binary ./javsp-go --pull-images
"""
from __future__ import annotations

import argparse
import contextlib
import hashlib
import http.client
import json
import math
import os
import platform
import re
import shutil
import socket
import sqlite3
import statistics
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
VIEW_ROUTE = '/api/tasks?view=overview&limit=24'
HEALTH_ROUTE = '/health'
LOGIN_ROUTE = '/api/auth/login'
IMAGE_STATUS_ROUTE = '/api/image-search/status'
IMAGE_PAUSE_ROUTE = '/api/image-search/pause'
LOGIN_BODY = {'username': 'admin', 'password': 'admin'}
COOKIE_PREFERENCE = ('javsp_web_session_http', 'javsp_web_session')
MANIFEST_ACCEPT = ', '.join((
    'application/vnd.oci.image.index.v1+json',
    'application/vnd.docker.distribution.manifest.list.v2+json',
    'application/vnd.oci.image.manifest.v1+json',
    'application/vnd.docker.distribution.manifest.v2+json',
))
DOCS_PYTHON_IMAGE = {
    'compressed_layers_bytes': 462200470,
    'store_size_bytes': 462216394,
    'unpacked_note': '文档记录应用 tag 镜像体积约 1.238 GiB（解包/本地；非本次运行实测）',
    'source': 'docs/reports/docker-image-size-20261209.md（main 928474c，CI 48140274302，2026-12-09）；'
              'docs/superpowers/reports/2026-12-13-nas-v2/A/README.md',
}


# --------------------------------------------------------------------------- small helpers

def percentile(values, p):
    """Nearest-rank percentile (same definition as scripts/bench_nas_v2.py)."""
    ordered = sorted(values)
    if not ordered:
        return None
    rank = max(0, min(len(ordered) - 1, math.ceil(p / 100 * len(ordered)) - 1))
    return ordered[rank]


def round_or_none(value, digits=3):
    if value is None:
        return None
    return round(float(value), digits)


def mib(value):
    if value is None:
        return None
    return round(value / 1048576.0, 2)


def improvement(python_value, go_value):
    """Positive percentage means Go is better (lower latency/memory/size)."""
    if python_value is None or go_value is None or python_value <= 0:
        return None
    return round((python_value - go_value) / python_value * 100.0, 1)


def fmt_improvement(value):
    if value is None:
        return '—'
    return f'{value:+.1f}%'


def fmt_ms(value):
    return '—' if value is None else f'{value:.1f}'


def fmt_mib(value):
    return '—' if value is None else f'{mib(value):.1f}'


def tail_text(path: Path, limit: int = 4000) -> str:
    try:
        return path.read_text(encoding='utf-8', errors='replace')[-limit:]
    except OSError:
        return ''


def iso_utc() -> str:
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())


def file_sha256(path: Path) -> str:
    digest = hashlib.sha256()
    with Path(path).open('rb') as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b''):
            digest.update(chunk)
    return digest.hexdigest()


# --------------------------------------------------------------------------- process helpers

def free_port() -> int:
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        return sock.getsockname()[1]


def wait_port_closed(port: int, timeout: float = 20.0) -> bool:
    deadline = time.perf_counter() + timeout
    while time.perf_counter() < deadline:
        with socket.socket() as sock:
            sock.settimeout(0.2)
            try:
                sock.connect(('127.0.0.1', port))
            except OSError:
                return True
        time.sleep(0.05)
    return False


def _kb_to_bytes(value):
    if not value:
        return None
    try:
        number = int(str(value).split()[0])
    except (ValueError, IndexError):
        return None
    return number * 1024


def proc_status(pid: int) -> dict:
    try:
        text = Path(f'/proc/{pid}/status').read_text(encoding='utf-8', errors='replace')
    except OSError:
        return {}
    parsed = {}
    for line in text.splitlines():
        if ':' in line:
            key, value = line.split(':', 1)
            parsed[key.strip()] = value.strip()
    return parsed


def process_memory(pid: int):
    """Return (VmRSS bytes, VmHWM bytes); falls back to psutil off Linux."""
    status = proc_status(pid)
    rss = _kb_to_bytes(status.get('VmRSS'))
    hwm = _kb_to_bytes(status.get('VmHWM'))
    if rss is None:
        with contextlib.suppress(Exception):
            import psutil  # noqa: PLC0415 - optional local fallback

            info = psutil.Process(pid).memory_info()
            rss = int(info.rss)
            hwm = int(getattr(info, 'peak_wset', info.rss))
    return rss, hwm


def process_cpu_seconds(pid: int):
    try:
        raw = Path(f'/proc/{pid}/stat').read_text(encoding='utf-8')
    except OSError:
        return None
    end = raw.rfind(')')
    if end < 0:
        return None
    fields = raw[end + 2:].split()
    if len(fields) < 13:
        return None
    sysconf = getattr(os, 'sysconf', None)
    if sysconf is None:
        return None
    try:
        ticks = float(sysconf('SC_CLK_TCK'))
        return (int(fields[11]) + int(fields[12])) / ticks
    except (ValueError, OSError, AttributeError):
        return None


def wait_cpu_quiet(pid: int, timeout: float = 30.0) -> dict:
    """Wait until the process stops burning CPU (background scan paused/stopped)."""
    started = time.perf_counter()
    first = process_cpu_seconds(pid)
    if first is None:
        return {'supported': False, 'quiet': False, 'waited_ms': 0.0}
    previous = first
    quiet_samples = 0
    while time.perf_counter() - started < timeout:
        time.sleep(0.25)
        current = process_cpu_seconds(pid)
        if current is None:
            return {'supported': True, 'quiet': True, 'waited_ms': round((time.perf_counter() - started) * 1000, 1)}
        delta = current - previous
        previous = current
        if delta <= 0.02:
            quiet_samples += 1
        else:
            quiet_samples = 0
        if quiet_samples >= 2:
            return {'supported': True, 'quiet': True, 'waited_ms': round((time.perf_counter() - started) * 1000, 1)}
    return {'supported': True, 'quiet': False, 'waited_ms': round((time.perf_counter() - started) * 1000, 1)}


def copy_data(source: Path, target: Path) -> None:
    try:
        if target.exists():
            shutil.rmtree(target)
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copytree(source, target)
    except (OSError, shutil.Error) as exc:
        raise RuntimeError(f'cannot copy fixture data {source} -> {target}: {exc}') from exc


# --------------------------------------------------------------------------- HTTP client

class Response:
    def __init__(self, status, headers, body, elapsed_ms, set_cookies):
        self.status = status
        self.headers = headers
        self.body = body
        self.elapsed_ms = elapsed_ms
        self.set_cookies = set_cookies

    @property
    def etag(self):
        return self.headers.get('etag')

    def json(self):
        try:
            return json.loads(self.body.decode('utf-8'))
        except (ValueError, UnicodeDecodeError):
            return None


class Client:
    """Persistent keep-alive HTTP client with one reusable session cookie."""

    def __init__(self, port: int, timeout: float = 120.0, cookie: str | None = None):
        self.port = port
        self.timeout = timeout
        self.cookie = cookie
        self.conn = None
        self.reconnects = 0

    def close(self):
        if self.conn is not None:
            with contextlib.suppress(OSError):
                self.conn.close()
            self.conn = None

    def _connection(self):
        if self.conn is None:
            self.conn = http.client.HTTPConnection('127.0.0.1', self.port, timeout=self.timeout)
        return self.conn

    def request(self, method: str, path: str, *, body=None, headers=None) -> Response:
        raw_body = None
        request_headers = {'Accept-Encoding': 'identity', 'Connection': 'keep-alive'}
        if headers:
            request_headers.update(headers)
        if self.cookie:
            request_headers.setdefault('Cookie', self.cookie)
        if body is not None:
            raw_body = json.dumps(body, ensure_ascii=False).encode('utf-8')
            request_headers.setdefault('Content-Type', 'application/json')
        for attempt in (0, 1):
            connection = self._connection()
            try:
                started = time.perf_counter()
                connection.request(method, path, body=raw_body, headers=request_headers)
                response = connection.getresponse()
                payload = response.read()
                elapsed_ms = (time.perf_counter() - started) * 1000.0
                lower = {}
                for key, value in response.getheaders():
                    lower.setdefault(key.lower(), value)
                raw_cookies = response.headers.get_all('Set-Cookie') if response.headers else None
                return Response(int(response.status), lower, payload, elapsed_ms, list(raw_cookies or []))
            except (http.client.HTTPException, OSError):
                self.reconnects += 1
                self.close()
                if attempt == 1:
                    raise
        raise RuntimeError('unreachable')


def session_cookie_from(response: Response):
    found = {}
    for header in response.set_cookies:
        first = header.split(';', 1)[0]
        if '=' not in first:
            continue
        name, value = first.split('=', 1)
        name, value = name.strip(), value.strip()
        if name and value:
            found[name] = value
    for name in COOKIE_PREFERENCE:
        if name in found:
            return f'{name}={found[name]}'
    return None


def login(client: Client) -> dict:
    started = time.perf_counter()
    response = client.request('POST', LOGIN_ROUTE, body=LOGIN_BODY)
    elapsed = (time.perf_counter() - started) * 1000.0
    cookie = session_cookie_from(response)
    if cookie:
        client.cookie = cookie
    payload = response.json() or {}
    return {
        'ok': response.status == 200 and cookie is not None,
        'status': response.status,
        'ms': round(elapsed, 2),
        'role': payload.get('role') if isinstance(payload, dict) else None,
        'cookie_reused': cookie is not None,
    }


def pause_image_search(client: Client) -> dict:
    started = time.perf_counter()
    response = client.request('POST', IMAGE_PAUSE_ROUTE, body={'paused': True})
    pause_ms = (time.perf_counter() - started) * 1000.0
    last = None
    deadline = time.perf_counter() + 30.0
    while time.perf_counter() < deadline:
        status_response = client.request('GET', IMAGE_STATUS_ROUTE)
        payload = status_response.json()
        last = payload if isinstance(payload, dict) else None
        state = (last or {}).get('state')
        if state in ('paused', 'ready'):
            break
        time.sleep(0.1)
    state = (last or {}).get('state') if isinstance(last, dict) else None
    return {
        'pause_status': response.status,
        'pause_ms': round(pause_ms, 2),
        'state': state,
        'status': last if isinstance(last, dict) else None,
    }


# --------------------------------------------------------------------------- server lifecycle

def server_environment(data_dir: Path, port: int, repo: Path) -> dict:
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(('JAVSP_', 'PYTHONPATH'))}
    env.update({
        'JAVSP_WEB_DATA_DIR': str(data_dir),
        'JAVSP_WEB_PORT': str(port),
        'JAVSP_WEB_HOST': '127.0.0.1',
        'JAVSP_VENDOR_DIR': str(repo / 'vendor' / 'JavSP'),
        'JAVSP_FNOS_BRIDGE_ENABLED': '0',
        'JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE': '0',
        'JAVSP_FNOS_RUN_ON_START': '0',
        'JAVSP_WEB_DOCKER': '0',
        'JAVSP_WEB_HEALTH_AUTO_PROBE': '0',
        'PYTHONUTF8': '1',
    })
    return env


def spawn_server(stack: str, *, repo: Path, go_binary: Path | None, python: str,
                 data_dir: Path, port: int, work_dir: Path, version: str,
                 log_path: Path, env_extra: dict | None = None):
    env = server_environment(data_dir, port, repo)
    if env_extra:
        env.update({key: str(value) for key, value in env_extra.items()})
    log_path.parent.mkdir(parents=True, exist_ok=True)
    handle = log_path.open('wb')
    if stack == 'go':
        if go_binary is None:
            raise RuntimeError('Go binary path is required')
        command = [
            str(go_binary),
            '-data-dir', str(data_dir),
            '-web-dir', str(repo / 'javsp_web' / 'web'),
            '-vendor-dir', str(repo / 'vendor' / 'JavSP'),
            '-novnc-dir', str(work_dir / 'novnc'),
            '-version', version,
        ]
    else:
        command = [
            python, '-m', 'uvicorn', 'javsp_web.server:app',
            '--host', '127.0.0.1', '--port', str(port),
        ]
    try:
        proc = subprocess.Popen(command, cwd=str(repo), env=env,
                                stdout=handle, stderr=subprocess.STDOUT)
    except BaseException:
        handle.close()
        raise
    return proc, handle


def stop_process(proc, handle) -> None:
    if proc is not None and proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(timeout=8)
        except subprocess.TimeoutExpired:
            proc.kill()
            with contextlib.suppress(subprocess.TimeoutExpired):
                proc.wait(timeout=5)
    if handle is not None:
        with contextlib.suppress(OSError):
            handle.close()


def wait_health(port: int, proc, log_path: Path, started_at: float, timeout: float) -> float:
    while time.perf_counter() - started_at < timeout:
        if proc.poll() is not None:
            raise RuntimeError(f'server exited with {proc.returncode}: {tail_text(log_path)[-1200:]}')
        try:
            connection = http.client.HTTPConnection('127.0.0.1', port, timeout=1.5)
            connection.request('GET', HEALTH_ROUTE, headers={'Accept-Encoding': 'identity'})
            response = connection.getresponse()
            response.read()
            connection.close()
            if response.status == 200:
                return (time.perf_counter() - started_at) * 1000.0
        except (http.client.HTTPException, OSError):
            pass
        time.sleep(0.02)
    raise RuntimeError(f'/health did not return 200 within {timeout:.0f}s: {tail_text(log_path)[-1200:]}')


def start_and_prepare(stack: str, *, repo: Path, go_binary, python: str, fixture_data: Path,
                      run_root: Path, work_dir: Path, logs_dir: Path, log_name: str,
                      port: int, version: str, start_timeout: float,
                      env_extra: dict | None = None):
    data_dir = run_root / 'data'
    copy_data(fixture_data, data_dir)
    log_path = logs_dir / log_name
    started_at = time.perf_counter()
    proc, handle = spawn_server(stack, repo=repo, go_binary=go_binary, python=python,
                                data_dir=data_dir, port=port, work_dir=work_dir,
                                version=version, log_path=log_path, env_extra=env_extra)
    try:
        start_ms = wait_health(port, proc, log_path, started_at, start_timeout)
        client = Client(port)
        login_info = login(client)
        if not login_info['ok']:
            raise RuntimeError(f"login failed: {login_info} log={tail_text(log_path)[-1200:]}")
        pause_info = pause_image_search(client)
        quiet = wait_cpu_quiet(proc.pid)
        time.sleep(0.2)
        return proc, handle, client, log_path, {
            'start_ms': round(start_ms, 2),
            'login': login_info,
            'pause': pause_info,
            'cpu_quiet': quiet,
        }
    except BaseException:
        stop_process(proc, handle)
        raise


# --------------------------------------------------------------------------- measurements

def measure_hot(client: Client, requests: int) -> dict:
    latencies = []
    errors = 0
    statuses = {}
    sizes = set()
    etags = set()
    for _ in range(requests):
        try:
            response = client.request('GET', VIEW_ROUTE)
        except Exception:  # noqa: BLE001 - counted, report shows errors
            errors += 1
            continue
        statuses[str(response.status)] = statuses.get(str(response.status), 0) + 1
        if response.status != 200:
            errors += 1
            continue
        latencies.append(response.elapsed_ms)
        sizes.add(len(response.body))
        if response.etag:
            etags.add(response.etag)
    return {
        'requests': requests,
        'samples': len(latencies),
        'errors': errors,
        'statuses': statuses,
        'p50_ms': round_or_none(percentile(latencies, 50)),
        'p95_ms': round_or_none(percentile(latencies, 95)),
        'mean_ms': round_or_none(statistics.fmean(latencies)) if latencies else None,
        'min_ms': round_or_none(min(latencies)) if latencies else None,
        'max_ms': round_or_none(max(latencies)) if latencies else None,
        'response_bytes': max(sizes) if sizes else None,
        'response_byte_variants': sorted(sizes),
        'etag': sorted(etags)[0] if etags else None,
        'etag_variants': len(etags),
        'reconnects': client.reconnects,
    }


def measure_conditional(client: Client, etag: str, requests: int) -> dict:
    statuses = {}
    for _ in range(requests):
        try:
            response = client.request('GET', VIEW_ROUTE, headers={'If-None-Match': etag})
        except Exception:  # noqa: BLE001
            statuses['error'] = statuses.get('error', 0) + 1
            continue
        statuses[str(response.status)] = statuses.get(str(response.status), 0) + 1
    not_modified = statuses.get('304', 0)
    return {
        'requests': requests,
        'not_modified': not_modified,
        'hit_rate': round(not_modified / requests, 3) if requests else None,
        'statuses': statuses,
    }


def measure_concurrent(port: int, cookie: str | None, clients: int, per_client: int) -> dict:
    results = [[] for _ in range(clients)]
    errors = [0] * clients
    barrier = threading.Barrier(clients)

    def worker(index):
        client = Client(port, cookie=cookie)
        try:
            barrier.wait(timeout=30)
            for _ in range(per_client):
                try:
                    response = client.request('GET', VIEW_ROUTE)
                    if response.status == 200:
                        results[index].append(response.elapsed_ms)
                    else:
                        errors[index] += 1
                except Exception:  # noqa: BLE001
                    errors[index] += 1
        except threading.BrokenBarrierError:
            errors[index] += per_client

    threads = [threading.Thread(target=worker, args=(index,), daemon=True) for index in range(clients)]
    started = time.perf_counter()
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join()
    elapsed_ms = (time.perf_counter() - started) * 1000.0
    samples = [ms for row in results for ms in row]
    return {
        'clients': clients,
        'per_client_requests': per_client,
        'requests': clients * per_client,
        'samples': len(samples),
        'errors': sum(errors),
        'duration_ms': round(elapsed_ms, 1),
        'rps': round(len(samples) / (elapsed_ms / 1000.0), 1) if elapsed_ms > 0 else None,
        'p50_ms': round_or_none(percentile(samples, 50)),
        'p95_ms': round_or_none(percentile(samples, 95)),
        'max_ms': round_or_none(max(samples)) if samples else None,
    }


def cold_run(stack: str, size: int, index: int, fixture_data: Path, work_dir: Path,
             logs_dir: Path, options: dict) -> dict:
    run_root = work_dir / f'{stack}-{size}-cold-{index}'
    log_name = f'{stack}-{size}-cold-{index}.log'
    try:
        proc, handle, client, log_path, info = start_and_prepare(
            stack, repo=options['repo'], go_binary=options['go_binary'], python=options['python'],
            fixture_data=fixture_data, run_root=run_root, work_dir=work_dir, logs_dir=logs_dir,
            log_name=log_name, port=options['port'], version=options['version'],
            start_timeout=options['start_timeout'])
        try:
            response = client.request('GET', VIEW_ROUTE)
            result = {
                'start_ms': info['start_ms'],
                'overview_ms': round(response.elapsed_ms, 2),
                'overview_status': response.status,
                'overview_bytes': len(response.body),
                'etag': response.etag,
                'login': info['login'],
                'pause': info['pause'],
                'cpu_quiet': info['cpu_quiet'],
                'log': str(log_path),
            }
        finally:
            client.close()
            stop_process(proc, handle)
        return result
    finally:
        wait_port_closed(options['port'])
        if not options['keep_work']:
            shutil.rmtree(run_root, ignore_errors=True)


def main_run(stack: str, size: int, fixture_data: Path, work_dir: Path, logs_dir: Path,
             options: dict) -> dict:
    run_root = work_dir / f'{stack}-{size}-main'
    log_name = f'{stack}-{size}-main.log'
    try:
        proc, handle, client, log_path, info = start_and_prepare(
            stack, repo=options['repo'], go_binary=options['go_binary'], python=options['python'],
            fixture_data=fixture_data, run_root=run_root, work_dir=work_dir, logs_dir=logs_dir,
            log_name=log_name, port=options['port'], version=options['version'],
            start_timeout=options['start_timeout'])
        try:
            idle_before, _ = process_memory(proc.pid)
            time.sleep(options['idle_settle'])
            idle_rss, idle_hwm = process_memory(proc.pid)
            cold_response = client.request('GET', VIEW_ROUTE)
            if cold_response.status != 200:
                raise RuntimeError(f'cold overview failed: {cold_response.status} {cold_response.body[:300]!r}')
            cold_info = {
                'ms': round(cold_response.elapsed_ms, 2),
                'status': cold_response.status,
                'bytes': len(cold_response.body),
                'etag': cold_response.etag,
                'cache_control': cold_response.headers.get('cache-control'),
                'content_type': cold_response.headers.get('content-type'),
            }
            etag = cold_response.etag
            warmup_errors = 0
            for _ in range(options['warmups']):
                warmup = client.request('GET', VIEW_ROUTE)
                if warmup.status != 200:
                    warmup_errors += 1
            hot = measure_hot(client, options['hot_requests'])
            if etag:
                conditional = measure_conditional(client, etag, options['conditional_requests'])
            else:
                conditional = {'requests': 0, 'not_modified': 0, 'hit_rate': None, 'statuses': {},
                               'skipped': 'no etag returned'}
            concurrent = measure_concurrent(options['port'], client.cookie, options['clients'],
                                            options['per_client_requests'])
            peak_rss, peak_hwm = process_memory(proc.pid)
            reconnects = client.reconnects
        finally:
            client.close()
            stop_process(proc, handle)
        return {
            'start_ms': info['start_ms'],
            'login': info['login'],
            'pause': info['pause'],
            'cpu_quiet': info['cpu_quiet'],
            'idle_rss_before_settle_bytes': idle_before,
            'idle_rss_bytes': idle_rss,
            'idle_vmhwm_bytes': idle_hwm,
            'peak_rss_bytes': peak_rss,
            'peak_vmhwm_bytes': peak_hwm,
            'cold_overview': cold_info,
            'warmups': options['warmups'],
            'warmup_errors': warmup_errors,
            'hot': hot,
            'conditional': conditional,
            'concurrent': concurrent,
            'reconnects': reconnects,
            'log': str(log_path),
        }
    finally:
        wait_port_closed(options['port'])
        if not options['keep_work']:
            shutil.rmtree(run_root, ignore_errors=True)


def summarize_runs(runs: list[dict], key: str) -> dict:
    values = [run[key] for run in runs if isinstance(run.get(key), (int, float))]
    return {
        'runs_ms': values,
        'median_ms': round_or_none(statistics.median(values)) if values else None,
        'p95_ms': round_or_none(percentile(values, 95)),
        'min_ms': round_or_none(min(values)) if values else None,
        'max_ms': round_or_none(max(values)) if values else None,
    }


def measure_stack(stack: str, size: int, fixture_data: Path, work_dir: Path, logs_dir: Path,
                  options: dict) -> dict:
    cold_runs = []
    for index in range(options['cold_runs']):
        cold_runs.append(cold_run(stack, size, index, fixture_data, work_dir, logs_dir, options))
    main = main_run(stack, size, fixture_data, work_dir, logs_dir, options)
    return {
        'cold_start': summarize_runs(cold_runs, 'start_ms'),
        'cold_overview': summarize_runs(cold_runs, 'overview_ms'),
        'cold_runs': cold_runs,
        'main': main,
    }


# --------------------------------------------------------------------------- NAS stat latency

def nas_stat_run(size: int, fixture_data: Path, work_dir: Path, logs_dir: Path, options: dict,
                 layout: str, cache_mode: str) -> dict:
    """Item 189 B10: overview under a NAS-style per-stat latency.

    The Go binary exposes two diagnostics-only switches (defaults reproduce
    production): JAVSP_LIBRARY_STAT_LATENCY_MS sleeps before every availability
    stat, and JAVSP_LIBRARY_STAT_CACHE=off restores the pre-B10 per-request stat
    semantics. Both variants therefore run in the same run, on the same runner
    and fixture, so the cache-on/cache-off delta is a real A/B.
    """
    tag = f'{layout}-{cache_mode}-{size}'
    run_root = work_dir / f'go-nas-{tag}'
    log_name = f'go-nas-{tag}.log'
    env_extra = {
        'JAVSP_LIBRARY_STAT_LATENCY_MS': options['nas_stat_latency_ms'],
        'JAVSP_LIBRARY_STAT_CACHE': 'on' if cache_mode == 'on' else 'off',
    }
    try:
        proc, handle, client, log_path, info = start_and_prepare(
            'go', repo=options['repo'], go_binary=options['go_binary'], python=options['python'],
            fixture_data=fixture_data, run_root=run_root, work_dir=work_dir, logs_dir=logs_dir,
            log_name=log_name, port=options['port'], version=options['version'],
            start_timeout=options['start_timeout'], env_extra=env_extra)
        try:
            cold = client.request('GET', VIEW_ROUTE)
            if cold.status != 200:
                raise RuntimeError(f'cold overview failed: {cold.status} {cold.body[:200]!r}')
            warm = []
            for _ in range(options['nas_warm_requests']):
                response = client.request('GET', VIEW_ROUTE)
                if response.status != 200:
                    raise RuntimeError(f'warm overview failed: {response.status}')
                warm.append(round(response.elapsed_ms, 2))
            return {
                'layout': layout,
                'cache': cache_mode,
                'size': size,
                'stat_latency_ms': options['nas_stat_latency_ms'],
                'cold_ms': round(cold.elapsed_ms, 2),
                'cold_status': cold.status,
                'cold_bytes': len(cold.body),
                'etag': cold.etag,
                'warm_runs_ms': warm,
                'warm_median_ms': round_or_none(statistics.median(warm)) if warm else None,
                'warm_p95_ms': round_or_none(percentile(warm, 95)) if warm else None,
                'start_ms': info['start_ms'],
                'log': str(log_path),
            }
        finally:
            client.close()
            stop_process(proc, handle)
    finally:
        wait_port_closed(options['port'])
        if not options['keep_work']:
            shutil.rmtree(run_root, ignore_errors=True)


def measure_nas_stat(sizes: list[int], fixtures: Path, selected: dict, work_dir: Path,
                     logs_dir: Path, options: dict) -> dict:
    """Run the NAS stat-latency A/B per size and media layout."""
    document = {}
    layouts = (('film', lambda size: Path(selected[str(size)]['data_path'])),
               ('grouped', lambda size: fixtures / f'size-grouped-{size}' / 'data'))
    for size in sizes:
        entry = {}
        for layout, resolver in layouts:
            data_dir = resolver(size)
            if not data_dir.is_dir():
                entry[layout] = {'skipped': f'fixture data missing: {data_dir}'}
                continue
            variants = {}
            for cache_mode in ('off', 'on'):
                try:
                    variants[cache_mode] = nas_stat_run(size, data_dir, work_dir, logs_dir, options,
                                                        layout, cache_mode)
                except Exception as exc:  # noqa: BLE001 - reported in the table
                    variants[cache_mode] = {'error': f'{type(exc).__name__}: {exc}'}
                print(f'[perf] nas-stat size={size} layout={layout} cache={cache_mode} done',
                      file=sys.stderr, flush=True)
            entry[layout] = variants
        document[str(size)] = entry
    return document


# --------------------------------------------------------------------------- fixture metadata

def load_fixtures(fixtures: Path, sizes: list[int]) -> tuple[dict, dict]:
    manifest_path = fixtures / 'manifest.json'
    if not manifest_path.is_file():
        raise SystemExit(f'fixture manifest missing: {manifest_path}; run scripts/gen_perf_fixture.py first')
    try:
        manifest = json.loads(manifest_path.read_text(encoding='utf-8'))
    except (OSError, ValueError) as exc:
        raise SystemExit(f'cannot read fixture manifest: {exc}') from exc
    selected = {}
    for size in sizes:
        meta = (manifest.get('sizes') or {}).get(str(size))
        data_dir = fixtures / f'size-{size}' / 'data'
        if not meta or not data_dir.is_dir():
            raise SystemExit(f'fixture size {size} missing under {fixtures}; regenerate fixtures')
        selected[str(size)] = ({**meta, 'data_path': str(data_dir),
                                'media_path': str(fixtures / meta.get('media_dir', f'media-{size}'))})
    return manifest, selected


# --------------------------------------------------------------------------- artifact sizes

def python_site_packages(python: str) -> dict:
    script = (
        'import json, os, sys, sysconfig\n'
        'paths = sysconfig.get_paths()\n'
        "dirs = sorted({p for p in (paths.get('purelib'), paths.get('platlib')) if p and os.path.isdir(p)})\n"
        'total = 0\n'
        'files = 0\n'
        'for root in dirs:\n'
        '    for base, _dirs, names in os.walk(root):\n'
        '        for name in names:\n'
        '            path = os.path.join(base, name)\n'
        '            try:\n'
        '                stat = os.lstat(path)\n'
        '            except OSError:\n'
        '                continue\n'
        '            if not os.path.islink(path):\n'
        '                total += stat.st_size\n'
        '                files += 1\n'
        "print(json.dumps({'paths': dirs, 'bytes': total, 'files': files, 'python': sys.version.split()[0]}))"
    )
    try:
        completed = subprocess.run([python, '-c', script], capture_output=True, text=True,
                                   timeout=120, check=True)
        payload = json.loads(completed.stdout.strip().splitlines()[-1])
        return {'measured': True, **payload}
    except Exception as exc:  # noqa: BLE001 - reported in JSON, not gating
        return {'measured': False, 'reason': str(exc)[:400]}


def _https_get(host: str, path: str, headers: dict | None = None, timeout: float = 120.0,
               max_redirects: int = 5):
    current_host = host
    current_path = path
    current_headers = dict(headers or {})
    for _ in range(max_redirects + 1):
        connection = http.client.HTTPSConnection(current_host, timeout=timeout)
        try:
            connection.request('GET', current_path, headers=current_headers)
            response = connection.getresponse()
            body = response.read()
            status = int(response.status)
            lower = {key.lower(): value for key, value in response.getheaders()}
        finally:
            connection.close()
        location = lower.get('location')
        if status in (301, 302, 303, 307, 308) and location:
            parsed = urllib.parse.urlparse(location)
            if parsed.scheme == 'https':
                if parsed.netloc != current_host:
                    current_headers = {key: value for key, value in current_headers.items()
                                       if key.lower() != 'authorization'}
                current_host = parsed.netloc
                current_path = parsed.path + (f'?{parsed.query}' if parsed.query else '')
                continue
        return status, body, lower
    raise RuntimeError(f'too many redirects for https://{host}{path}')


def _registry_token(host: str, repository: str) -> str:
    path = f'/token?service={host}&scope=' + urllib.parse.quote(f'repository:{repository}:pull')
    try:
        status, body, _headers = _https_get(host, path, timeout=60.0)
        if status != 200:
            raise RuntimeError(f'token endpoint returned {status}')
        return json.loads(body.decode('utf-8'))['token']
    except (OSError, ValueError, KeyError) as exc:
        raise RuntimeError(f'registry token request failed: {exc}') from exc


def _registry_get(url: str, token: str, accept: str | None = None):
    parsed = urllib.parse.urlparse(url)
    if parsed.scheme != 'https' or parsed.netloc != 'ghcr.io':
        raise RuntimeError(f'refusing non-GHCR registry URL: {url}')
    path = parsed.path + (f'?{parsed.query}' if parsed.query else '')
    headers = {'Authorization': f'Bearer {token}'}
    if accept:
        headers['Accept'] = accept
    status, body, lower = _https_get(parsed.netloc, path, headers)
    if status >= 400:
        raise RuntimeError(f'registry GET {parsed.path} returned {status}: {body[:200]!r}')
    return body, lower


def _list_tags(host: str, repository: str, token: str) -> list[str]:
    tags = []
    next_url = f'https://{host}/v2/{repository}/tags/list?n=1000'
    seen = set()
    while next_url and next_url not in seen:
        seen.add(next_url)
        body, headers = _registry_get(next_url, token)
        try:
            payload = json.loads(body.decode('utf-8'))
        except (ValueError, UnicodeDecodeError) as exc:
            raise RuntimeError(f'registry tags payload unreadable: {exc}') from exc
        tags.extend(payload.get('tags') or [])
        match = re.search(r'<([^>]+)>;\s*rel="next"', headers.get('link', ''))
        next_url = None
        if match:
            next_url = match.group(1)
            if next_url.startswith('/'):
                next_url = f'https://{host}' + next_url
    return tags


def _manifest_info(host: str, repository: str, token: str, tag: str, depth: int = 0) -> dict:
    body, headers = _registry_get(f'https://{host}/v2/{repository}/manifests/{tag}', token, MANIFEST_ACCEPT)
    digest = headers.get('docker-content-digest') or 'sha256:' + hashlib.sha256(body).hexdigest()
    try:
        document = json.loads(body.decode('utf-8'))
    except (ValueError, UnicodeDecodeError) as exc:
        raise RuntimeError(f'registry manifest unreadable for {tag}: {exc}') from exc
    if 'manifests' in document and depth < 2:
        candidates = document.get('manifests') or []
        selected = next((item for item in candidates
                         if (item.get('platform') or {}).get('os') == 'linux'
                         and (item.get('platform') or {}).get('architecture') == 'amd64'), None)
        if selected is None and candidates:
            selected = candidates[0]
        if selected is not None:
            child = _manifest_info(host, repository, token, selected['digest'], depth + 1)
            child['index_digest'] = digest
            child['tag'] = tag
            return child
    layers = document.get('layers') or []
    compressed = sum(int(layer.get('size') or 0) for layer in layers)
    created = None
    config_digest = (document.get('config') or {}).get('digest')
    if config_digest:
        try:
            blob, _ = _registry_get(f'https://{host}/v2/{repository}/blobs/{config_digest}', token)
            created = json.loads(blob.decode('utf-8')).get('created')
        except Exception:  # noqa: BLE001 - created is only for ordering tags
            created = None
    return {
        'tag': tag,
        'digest': digest,
        'media_type': document.get('mediaType'),
        'layers': len(layers),
        'compressed_bytes': compressed,
        'config_digest': config_digest,
        'created': created,
    }


def docker_image_size(reference: str, timeout: float = 900.0) -> dict:
    if shutil.which('docker') is None:
        return {'measured': False, 'reason': 'docker CLI not available'}
    try:
        subprocess.run(['docker', 'pull', '-q', reference], capture_output=True, text=True,
                       timeout=timeout, check=True)
        inspect = subprocess.run(['docker', 'image', 'inspect', '--format', '{{.Size}}', reference],
                                 capture_output=True, text=True, timeout=60, check=True)
        return {'measured': True, 'unpacked_bytes': int(inspect.stdout.strip())}
    except Exception as exc:  # noqa: BLE001 - reported, not gating
        return {'measured': False, 'reason': str(exc)[:400]}


def collect_sizes(args) -> dict:
    document = {
        'generated_at': iso_utc(),
        'docs_python_image_baseline': DOCS_PYTHON_IMAGE,
        'go_binary': None,
        'python_site_packages': python_site_packages(args.python),
        'images': {},
    }
    if args.go_binary and Path(args.go_binary).is_file():
        binary = Path(args.go_binary)
        document['go_binary'] = {
            'path': str(binary),
            'bytes': binary.stat().st_size,
            'sha256': file_sha256(binary),
        }
    host = 'ghcr.io'
    repository = (args.registry_repository or os.environ.get('GITHUB_REPOSITORY')
                  or 'cruz0407/javsp-web-fnos').lower()
    images = document['images']
    try:
        token = _registry_token(host, repository)
        tags = _list_tags(host, repository, token)
        images['registry'] = {'host': host, 'repository': repository, 'tag_count': len(tags)}
        try:
            python_live = _manifest_info(host, repository, token, 'latest')
            python_ref = f'{host}/{repository}:latest'
            python_live['ref'] = python_ref
            if args.pull_images:
                python_live['docker'] = docker_image_size(python_ref)
            images['python_live'] = python_live
        except Exception as exc:  # noqa: BLE001
            images['python_live'] = {'measured': False, 'reason': str(exc)[:400]}
        preview_tags = [tag for tag in tags if tag.startswith('go-preview-')]
        images['go_preview_candidates'] = preview_tags
        if preview_tags:
            short = (os.environ.get('GITHUB_SHA') or '')[:7]
            preferred = f'go-preview-{short}' if short else None
            details = []
            for tag in preview_tags[-20:]:
                try:
                    details.append(_manifest_info(host, repository, token, tag))
                except Exception as exc:  # noqa: BLE001
                    details.append({'tag': tag, 'error': str(exc)[:200]})
            valid = [item for item in details if 'compressed_bytes' in item]
            chosen = next((item for item in valid if item.get('tag') == preferred), None)
            if chosen is None and valid:
                chosen = max(valid, key=lambda item: (item.get('created') or '', item.get('tag') or ''))
            if chosen is not None:
                chosen = dict(chosen)
                chosen['ref'] = f'{host}/{repository}:{chosen["tag"]}'
                if args.pull_images:
                    chosen['docker'] = docker_image_size(chosen['ref'])
                images['go_preview'] = chosen
            else:
                images['go_preview'] = {'measured': False, 'reason': 'no readable go-preview manifest',
                                        'candidates': details}
        else:
            images['go_preview'] = {'measured': False, 'reason': 'no go-preview-* tag in registry'}
    except Exception as exc:  # noqa: BLE001 - offline/registry failure is a recorded limitation
        images['error'] = str(exc)[:400]
    return document


# --------------------------------------------------------------------------- report

def environment_document(runner_spec_path: Path | None) -> dict:
    runner_spec = None
    if runner_spec_path and runner_spec_path.is_file():
        try:
            runner_spec = json.loads(runner_spec_path.read_text(encoding='utf-8'))
        except (OSError, ValueError):
            runner_spec = None
    version = ''
    with contextlib.suppress(OSError):
        version = (ROOT / 'VERSION').read_text(encoding='utf-8').strip()
    return {
        'generated_at': iso_utc(),
        'github': {
            'repository': os.environ.get('GITHUB_REPOSITORY'),
            'runner_ref': os.environ.get('GITHUB_REF'),
            'ref_name': os.environ.get('GITHUB_REF_NAME'),
            'sha': os.environ.get('GITHUB_SHA'),
            'run_id': os.environ.get('GITHUB_RUN_ID'),
            'run_number': os.environ.get('GITHUB_RUN_NUMBER'),
            'server_url': os.environ.get('GITHUB_SERVER_URL'),
            'workflow': os.environ.get('GITHUB_WORKFLOW'),
            'event': os.environ.get('GITHUB_EVENT_NAME'),
        },
        'host': {
            'platform': platform.platform(),
            'python': sys.version.split()[0],
            'sqlite': sqlite3.sqlite_version,
            'cpu_count': os.cpu_count(),
            'version_file': version,
            'harness_sha256': file_sha256(Path(__file__)),
        },
        'runner_spec': runner_spec,
    }


def _cell(value):
    return str(value).replace('|', '\\|').replace('\n', ' ')


def render_markdown(document: dict) -> str:
    environment = document.get('environment') or {}
    fixture = document.get('fixture') or {}
    sizes_doc = document.get('artifact_sizes') or {}
    results = document.get('results') or {}
    lines = []
    add = lines.append
    add('# 阶段B·B8 CI 同条件前后对比：Python 现版 vs Go 版（item 189）')
    add('')
    github = environment.get('github') or {}
    if github.get('run_id'):
        run_url = f"{github.get('server_url', 'https://github.com')}/{github.get('repository')}/actions/runs/{github['run_id']}"
        add(f"- CI run：`{github.get('workflow')}` #{github.get('run_number')}（{github.get('event')}）"
            f" · commit `{github.get('sha')}` · ref `{github.get('runner_ref')}` · {run_url}")
    add(f"- 生成时间（UTC）：{document.get('generated_at')}")
    add('- 夹具生成器：`scripts/gen_perf_fixture.py`（复用 `scripts/benchmark_library.py` 的行结构，'
        'JSON 摘要、小图、视频占位；两栈各自持有同一 `size-N/data` 的独立副本，共享只读 `media-N`）')
    add('- 报告范围：仅比较 Python 与 Go 主进程；Chromium/ffmpeg 子进程两栈相同，不计入语言差异。')
    add('')

    add('## 1. Runner 规格与夹具')
    add('')
    runner = environment.get('runner_spec')
    if isinstance(runner, dict):
        add('| 项 | 值 |')
        add('| --- | --- |')
        for key, label in (
            ('os', 'OS'), ('kernel', '内核'), ('cpu_model', 'CPU'), ('cpu_count', '逻辑 CPU'),
            ('memory_total_bytes', '内存'), ('python', 'Python'), ('go', 'Go'),
            ('sqlite', 'SQLite'), ('runner_image', 'Runner 镜像'), ('disk_root_bytes', '根分区容量'),
            ('pillow', 'Pillow'), ('fastapi', 'FastAPI'), ('uvicorn', 'uvicorn'),
        ):
            value = runner.get(key)
            if value in (None, ''):
                continue
            if key == 'memory_total_bytes' or key == 'disk_root_bytes':
                value = f'{int(value) / 1073741824:.1f} GiB ({int(value)} bytes)'
            add(f'| {_cell(label)} | {_cell(value)} |')
        add('')
    host = environment.get('host') or {}
    add(f"- 采集脚本 Python：{host.get('python')} · SQLite {host.get('sqlite')} · "
        f"平台 `{host.get('platform')}` · harness sha256 `{host.get('harness_sha256')}`")
    add('')
    fixture_sizes = fixture.get('sizes') or {}
    if fixture_sizes:
        add('| 规模 | 影片数 | 记录数 | 媒体文件 | 媒体字节 | tasks.db 字节 | media tree sha256 | data tree sha256 |')
        add('| ---: | ---: | ---: | ---: | ---: | ---: | --- | --- |')
        for size in sorted(fixture_sizes, key=lambda value: int(value)):
            meta = fixture_sizes[size]
            add(f"| {size} | {meta.get('films')} | {meta.get('records')} | {meta.get('media_files')} | "
                f"{meta.get('media_bytes')} | {meta.get('tasks_db_bytes')} | "
                f"`{str(meta.get('media_tree_sha256'))[:16]}…` | `{str(meta.get('data_tree_sha256'))[:16]}…` |")
        add('')
        add(f"- 夹具生成器 sha256：`{fixture.get('generator_sha256')}` · "
            f"benchmark_library sha256：`{fixture.get('benchmark_library_sha256')}`")

    add('')
    add('## 2. 方法（同 runner / 同夹具 / 同端口先后跑）')
    add('')
    method = document.get('method') or {}
    for bullet in method.get('bullets') or []:
        add(f'- {bullet}')
    add('')

    add('## 3. 逐规模对比')
    add('')
    for size in sorted(results, key=lambda value: int(value)):
        entry = results[size]
        add(f'### {size} 部影片')
        add('')
        order = entry.get('order') or []
        add(f"- 顺序：{' → '.join(order)}（同端口 `{document.get('method', {}).get('port')}` 先后启动，避免同时运行互扰）")
        add('')
        add('| 指标 | Python 现版 | Go 版 | 提升%（Go 相对 Python） | 置信 | 说明 |')
        add('| --- | ---: | ---: | ---: | --- | --- |')
        python = entry.get('python') or {}
        go = entry.get('go') or {}
        if 'error' in python or 'error' in go:
            add(f"| 运行状态 | {_cell(python.get('error', 'ok'))} | {_cell(go.get('error', 'ok'))} | — | 实测 | 失败详情见 JSON / 日志 artifact |")
            add('')
            continue

        def metric_row(label, py_value, go_value, unit_fmt, note, confidence='实测',
                       improve=True, raw_py=None, raw_go=None):
            py_text = unit_fmt(py_value) if py_value is not None else '—'
            go_text = unit_fmt(go_value) if go_value is not None else '—'
            if improve:
                pct = fmt_improvement(improvement(raw_py if raw_py is not None else py_value,
                                                  raw_go if raw_go is not None else go_value))
            else:
                pct = '—'
            add(f'| {_cell(label)} | {py_text} | {go_text} | {pct} | {confidence} | {_cell(note)} |')

        py_main = python.get('main') or {}
        go_main = go.get('main') or {}
        py_cold = python.get('cold_start') or {}
        go_cold = go.get('cold_start') or {}
        py_cold_ov = python.get('cold_overview') or {}
        go_cold_ov = go.get('cold_overview') or {}
        metric_row('冷启动到 /health 200（中位，ms）',
                   py_cold.get('median_ms'), go_cold.get('median_ms'),
                   lambda value: fmt_ms(value),
                   f"{len(py_cold.get('runs_ms') or [])} 次中位；Py 各次 {py_cold.get('runs_ms')} / Go 各次 {go_cold.get('runs_ms')}")
        metric_row('冷 overview 首请求（中位，ms）',
                   py_cold_ov.get('median_ms'), go_cold_ov.get('median_ms'),
                   lambda value: fmt_ms(value),
                   f"暂停图搜+CPU 静默后的首个 /api/tasks?view=overview&limit=24；Py 各次 {py_cold_ov.get('runs_ms')} / Go 各次 {go_cold_ov.get('runs_ms')}")
        metric_row('空闲常驻 RSS（MiB）',
                   py_main.get('idle_rss_bytes'), go_main.get('idle_rss_bytes'),
                   lambda value: fmt_mib(value),
                   '/proc/<pid>/status VmRSS；登录+暂停图搜并静默后，主进程单进程 RSS')
        metric_row('峰值 RSS VmHWM（MiB）',
                   py_main.get('peak_vmhwm_bytes') or py_main.get('peak_rss_bytes'),
                   go_main.get('peak_vmhwm_bytes') or go_main.get('peak_rss_bytes'),
                   lambda value: fmt_mib(value),
                   '/proc/<pid>/status VmHWM（完整基准阶段主进程高水位）')
        py_hot = py_main.get('hot') or {}
        go_hot = go_main.get('hot') or {}
        metric_row('热 overview p50（ms）', py_hot.get('p50_ms'), go_hot.get('p50_ms'), fmt_ms,
                   f"keep-alive 单连接、复用 admin 会话 cookie；{py_hot.get('requests')} 次（warmup {py_main.get('warmups')}）")
        metric_row('热 overview p95（ms）', py_hot.get('p95_ms'), go_hot.get('p95_ms'), fmt_ms,
                   f"最近秩分位；同一次 {py_hot.get('requests')} 请求样本")
        metric_row('热 overview mean（ms）', py_hot.get('mean_ms'), go_hot.get('mean_ms'), fmt_ms,
                   '同上样本算术平均')
        py_conc = py_main.get('concurrent') or {}
        go_conc = go_main.get('concurrent') or {}
        client_count = (py_conc.get('clients') or go_conc.get('clients')
                        or (document.get('method') or {}).get('concurrent_clients') or 5)
        metric_row(f'{client_count} 并发 overview p95（ms）', py_conc.get('p95_ms'), go_conc.get('p95_ms'), fmt_ms,
                   f"{py_conc.get('clients')} 线程 × {py_conc.get('per_client_requests')} 请求（共 {py_conc.get('requests')}），各自独立连接复用同一 cookie")
        py_rps, go_rps = py_conc.get('rps'), go_conc.get('rps')
        rps_pct = None
        if py_rps and go_rps is not None:
            rps_pct = round((go_rps - py_rps) / py_rps * 100.0, 1)
        add(f"| {client_count} 并发吞吐（req/s） | "
            f"{'—' if py_rps is None else f'{py_rps:.1f}'} | "
            f"{'—' if go_rps is None else f'{go_rps:.1f}'} | "
            f"{fmt_improvement(rps_pct)} | 实测 | 整轮并发窗口吞吐；提升% 按越大越好计算 |")
        py_cond = py_main.get('conditional') or {}
        go_cond = go_main.get('conditional') or {}
        add(f"| ETag / 304 命中率（sanity） | "
            f"{_cell(fmt_rate(py_cond))} | {_cell(fmt_rate(go_cond))} | — | 实测(sanity) | "
            f"`If-None-Match` 条件请求 {py_cond.get('requests')} 次；"
            f"ETag 变体数 Py={py_hot.get('etag_variants')} Go={go_hot.get('etag_variants')} |")
        add(f"| overview 响应字节（sanity） | {py_hot.get('response_bytes')} | {go_hot.get('response_bytes')} | — | 实测(sanity) | "
            f"Py 变体 {py_hot.get('response_byte_variants')} / Go 变体 {go_hot.get('response_byte_variants')} |")
        add(f"| 登录耗时（ms，辅助） | {py_main.get('login', {}).get('ms')} | {go_main.get('login', {}).get('ms')} | "
            f"{fmt_improvement(improvement(py_main.get('login', {}).get('ms'), go_main.get('login', {}).get('ms')))} | 实测(辅助) | "
            f"POST /api/auth/login admin/admin（PBKDF2）；不计入核心指标 |")
        add('')
        py_pause = py_main.get('pause') or {}
        go_pause = go_main.get('pause') or {}
        add(f"- 后台图搜扫描处理：Py `state={py_pause.get('state')}` pause_status={py_pause.get('pause_status')} · "
            f"Go `state={go_pause.get('state')}` pause_status={go_pause.get('pause_status')}；"
            f"CPU 静默等待 Py {py_main.get('cpu_quiet', {}).get('waited_ms')}ms / Go {go_main.get('cpu_quiet', {}).get('waited_ms')}ms")
        add('')

    add('## 4. 体积对比')
    add('')
    add('| 项 | Python 现版 | Go 版 | 差值 / 提升% | 置信 | 来源 / 说明 |')
    add('| --- | ---: | ---: | ---: | --- | --- |')
    go_binary = sizes_doc.get('go_binary') or {}
    site_packages = sizes_doc.get('python_site_packages') or {}
    go_binary_bytes = go_binary.get('bytes')
    site_bytes = site_packages.get('bytes') if site_packages.get('measured') else None
    add(f"| 语言运行时磁盘产物 | site-packages {fmt_bytes(site_bytes)} | javsp-go 二进制 {fmt_bytes(go_binary_bytes)} | "
        f"{size_delta(site_bytes, go_binary_bytes)} | 实测 | "
        f"Python: `du` 等价的 site-packages 文件合计（CI pip install -r requirements.txt，{site_packages.get('files')} 文件）；"
        f"Go: `CGO_ENABLED=1 go build -trimpath -ldflags='-s -w'` 产物 |")
    images = sizes_doc.get('images') or {}
    python_live = images.get('python_live') or {}
    go_preview = images.get('go_preview') or {}
    py_live_bytes = python_live.get('compressed_bytes') if isinstance(python_live, dict) else None
    go_live_bytes = go_preview.get('compressed_bytes') if isinstance(go_preview, dict) else None
    add(f"| 运行时镜像 · 压缩层合计 | {fmt_bytes(py_live_bytes)} (`latest`{(' `' + str(python_live.get('digest')) + '`') if python_live.get('digest') else ''}) | "
        f"{fmt_bytes(go_live_bytes)} (`{go_preview.get('tag')}`{(' `' + str(go_preview.get('digest')) + '`') if go_preview.get('digest') else ''}) | "
        f"{size_delta(py_live_bytes, go_live_bytes)} | 实测（GHCR manifest） | "
        f"GHCR `{images.get('registry', {}).get('repository')}` manifest layers 求和；"
        f"Python latest created={python_live.get('created')}；Go newest go-preview created={go_preview.get('created')} |")
    py_docker = (python_live.get('docker') or {}) if isinstance(python_live, dict) else {}
    go_docker = (go_preview.get('docker') or {}) if isinstance(go_preview, dict) else {}
    py_unpacked = py_docker.get('unpacked_bytes') if py_docker.get('measured') else None
    go_unpacked = go_docker.get('unpacked_bytes') if go_docker.get('measured') else None
    add(f"| 运行时镜像 · 解包 `.Size` | {fmt_bytes(py_unpacked)} | {fmt_bytes(go_unpacked)} | "
        f"{size_delta(py_unpacked, go_unpacked)} | "
        f"{'实测（docker pull + image inspect）' if (py_unpacked and go_unpacked) else '未测量/部分'} | "
        f"Py docker: {py_docker.get('reason') or 'ok'}；Go docker: {go_docker.get('reason') or 'ok'} |")
    docs = sizes_doc.get('docs_python_image_baseline') or DOCS_PYTHON_IMAGE
    add(f"| 文档基线 · Python 镜像 | 压缩层合计 {fmt_bytes(docs.get('compressed_layers_bytes'))} / "
        f"`.Size` {fmt_bytes(docs.get('store_size_bytes'))}；{_cell(docs.get('unpacked_note'))} | — | — | 文档 | "
        f"{_cell(docs.get('source'))} |")
    add('')
    add('> 体积口径：Go 镜像是在 Python 基础运行时之上替换 web 层（去掉 fastapi/uvicorn/pystray 等，加入 Go 二进制），'
        'Chromium/ffmpeg/字体等公共层两镜像相同；本表同时给出“语言产物”与“整镜像”两种口径。')
    add('')
    nas_stat = document.get('nas_stat')
    if isinstance(nas_stat, dict) and 'error' not in nas_stat:
        add('## 5. NAS 模拟 stat 延迟（item 189 B10 可用性缓存 A/B）')
        add('')
        latency = None
        for size_entry in nas_stat.values():
            for layout_entry in (size_entry or {}).values():
                if isinstance(layout_entry, dict):
                    for variant in layout_entry.values():
                        if isinstance(variant, dict) and variant.get('stat_latency_ms'):
                            latency = variant['stat_latency_ms']
        add(f'- 口径：Go 二进制在每次可用性 stat 前按 `JAVSP_LIBRARY_STAT_LATENCY_MS={latency}` ms 休眠，'
            '模拟 NAS 上每次 stat 的往返开销；`JAVSP_LIBRARY_STAT_CACHE=off` 还原 B10 前的逐请求 stat 语义，'
            '`on`（默认）为目录级快照缓存。两个开关都是诊断用，默认值即生产行为。')
        add('- 布局：`film` = 每片独立目录（`media-N/<code>/<code>.mp4`，JavSP 默认，夹具 `size-N/data`）；'
            '`grouped` = 每 100 片共享一个目录（`media-grouped-N/gNNN/<code>.mp4`，夹具 `size-grouped-N/data`）。')
        add('')
        add('| 规模 | 布局 | 缓存 | 首请求（ms） | 热请求中位（ms） | 热请求 p95（ms） | 置信 | 说明 |')
        add('| ---: | --- | --- | ---: | ---: | ---: | --- | --- |')
        for size in sorted(nas_stat, key=lambda value: int(value)):
            size_entry = nas_stat[size] or {}
            for layout in ('film', 'grouped'):
                layout_entry = size_entry.get(layout) or {}
                for cache_mode in ('off', 'on'):
                    variant = layout_entry.get(cache_mode)
                    if not isinstance(variant, dict) or variant.get('error'):
                        error = (variant or {}).get('error') if isinstance(variant, dict) else 'missing'
                        add(f'| {size} | {layout} | {cache_mode} | — | — | — | 失败 | {_cell(error)} |')
                        continue
                    add(f"| {size} | {layout} | {cache_mode} | {fmt_ms(variant.get('cold_ms'))} | "
                        f"{fmt_ms(variant.get('warm_median_ms'))} | {fmt_ms(variant.get('warm_p95_ms'))} | 实测 | "
                        f"首请求 bytes={variant.get('cold_bytes')}；热请求样本 {len(variant.get('warm_runs_ms') or [])} 次 |")
        add('')
        add('> `film` 布局下每片独占一个目录，逐请求至少需要每片一次 stat 才能保证「外部删除下一请求即时生效」；'
            '`grouped` 布局下同目录多片共享一次目录签名 stat，是 B10 目录快照的直接收益口径。')
        add('')

    add('## 6. 峰值内存与边界说明')
    add('')
    add('- Chromium（浏览器抓取）、ffmpeg 抽帧/转码、`python -m javsp` 爬虫子进程在两栈完全相同，'
        '且本基准不触发任务执行，因此不计入语言差异；表中只计主进程 `/proc/<pid>/status` 的 VmRSS / VmHWM。')
    add('- 后台图搜首扫会在两侧同时启动；基准在登录后调用 `POST /api/image-search/pause {"paused":true}` '
        '并用 `/proc/<pid>/stat` 等待 CPU 静默，确保两侧以同一“已暂停后台扫描”的稳态接受测量。')
    add('- 两栈使用同一随机空闲端口先后启动（前一进程退出并确认端口释放后再起下一进程），避免并发互扰；'
        '冷启动与主测量各用一份 `size-N/data` 全新副本，因此每次启动看到的数据完全一致。')
    add('- 冷启动耗时从 `subprocess.Popen` 前计时到 `GET /health` 返回 200；热请求在单条 keep-alive 连接上发送，'
        '只发送 `Accept-Encoding: identity`，登录一次后复用同一 admin 会话 cookie；p50/p95 使用最近秩分位。')
    add('')
    return '\n'.join(lines) + '\n'


def fmt_rate(conditional: dict) -> str:
    if not conditional or conditional.get('requests') in (None, 0):
        return '—'
    hit = conditional.get('hit_rate')
    return f"{(hit or 0) * 100:.1f}% ({conditional.get('not_modified')}/{conditional.get('requests')})"


def fmt_bytes(value) -> str:
    if value is None:
        return '—'
    return f'{value / 1e6:.2f} MB ({int(value)} bytes)'


def size_delta(python_value, go_value) -> str:
    if python_value is None or go_value is None or python_value <= 0:
        return '—'
    pct = (python_value - go_value) / python_value * 100.0
    diff = python_value - go_value
    return f"{diff / 1e6:+.2f} MB / {pct:+.2f}%"


# --------------------------------------------------------------------------- orchestration

def run_comparison(args) -> tuple[dict, int]:
    fixtures = args.fixtures.resolve()
    fixture_manifest, selected = load_fixtures(fixtures, args.sizes)
    work_dir = args.work_dir.resolve() if args.work_dir else Path(tempfile.mkdtemp(prefix='javsp-perf-'))
    work_dir.mkdir(parents=True, exist_ok=True)
    logs_dir = args.log_dir.resolve() if args.log_dir else work_dir / 'logs'
    logs_dir.mkdir(parents=True, exist_ok=True)
    go_binary = args.go_binary.resolve() if args.go_binary else None
    stacks = [part.strip() for part in args.stacks.split(',') if part.strip()]
    if 'go' in stacks and (go_binary is None or not go_binary.is_file()):
        raise SystemExit(f'--go-binary must point at an existing binary for go stack: {go_binary}')
    version = ''
    with contextlib.suppress(OSError):
        version = (args.repo_root / 'VERSION').read_text(encoding='utf-8').strip()
    port = free_port()
    options = {
        'repo': args.repo_root.resolve(),
        'go_binary': go_binary,
        'python': args.python,
        'port': port,
        'version': version,
        'cold_runs': args.cold_runs,
        'hot_requests': args.hot_requests,
        'conditional_requests': args.conditional_requests,
        'warmups': args.warmups,
        'clients': args.clients,
        'per_client_requests': args.per_client_requests,
        'idle_settle': args.idle_settle_seconds,
        'start_timeout': args.start_timeout,
        'keep_work': args.keep_work,
        'nas_stat_latency_ms': args.nas_stat_latency_ms,
        'nas_warm_requests': args.nas_warm_requests,
    }
    results = {}
    failed = False
    for index, size in enumerate(args.sizes):
        fixture_data = Path(selected[str(size)]['data_path'])
        order = list(stacks)
        if index % 2 == 1:
            order.reverse()
        entry = {'order': order, 'fixture': selected[str(size)]}
        for stack in order:
            try:
                entry[stack] = measure_stack(stack, size, fixture_data, work_dir, logs_dir, options)
            except Exception as exc:  # noqa: BLE001 - recorded in report and exit code
                failed = True
                entry[stack] = {'error': f'{type(exc).__name__}: {exc}'}
                print(f'[perf] {stack} {size} failed: {exc}', file=sys.stderr, flush=True)
            print(f'[perf] finished {stack} size={size}', file=sys.stderr, flush=True)
        results[str(size)] = entry
    nas_stat = None
    if args.nas_stat_latency_ms and args.nas_stat_latency_ms > 0 and 'go' in stacks:
        print(f'[perf] nas-stat scenario: latency={args.nas_stat_latency_ms}ms', file=sys.stderr, flush=True)
        try:
            nas_stat = measure_nas_stat(args.sizes, fixtures, selected, work_dir, logs_dir, options)
        except Exception as exc:  # noqa: BLE001 - reported in the artifact
            nas_stat = {'error': f'{type(exc).__name__}: {exc}'}
            print(f'[perf] nas-stat scenario failed: {exc}', file=sys.stderr, flush=True)
    artifact_sizes = None
    if args.sizes_json and args.sizes_json.is_file():
        try:
            artifact_sizes = json.loads(args.sizes_json.read_text(encoding='utf-8'))
        except (OSError, ValueError):
            artifact_sizes = None
    document = {
        'schema': 1,
        'item': '189-B8',
        'generated_at': iso_utc(),
        'environment': environment_document(args.runner_spec),
        'fixture': fixture_manifest,
        'fixture_selected': selected,
        'method': {
            'port': port,
            'route': VIEW_ROUTE,
            'cold_runs': args.cold_runs,
            'hot_requests': args.hot_requests,
            'warmups': args.warmups,
            'conditional_requests': args.conditional_requests,
            'concurrent_clients': args.clients,
            'per_client_requests': args.per_client_requests,
            'idle_settle_seconds': args.idle_settle_seconds,
            'stacks': stacks,
            'bullets': [
                '同 runner（ubuntu-latest）内、同一夹具（gen_perf_fixture.py）上依次启动 Python 与 Go；同一端口先后跑，先退出并确认端口释放再启动下一个。',
                f'Python：`python -m uvicorn javsp_web.server:app --host 127.0.0.1 --port {port}`；Go：`./javsp-go -data-dir <copy> -web-dir javsp_web/web -vendor-dir vendor/JavSP -novnc-dir <tmp> -version <VERSION>`；两侧使用同一组环境变量（禁用飞牛桥接/自动同步/渠道探活）。',
                '每次启动使用同一夹具 `size-N/data` 的一份全新副本，媒体目录共享只读；冷启动 3 次取中位（Popen → /health 200）。',
                '登录一次 admin/admin 后复用同一会话 cookie；随后 `POST /api/image-search/pause {"paused":true}` 暂停后台图搜首扫，并等待 `/proc/<pid>/stat` CPU 静默后再测空闲 RSS 与请求。',
                f'热请求：单条 keep-alive 连接连续 {args.warmups} 次 warmup + {args.hot_requests} 次 `GET /api/tasks?view=overview&limit=24`（`Accept-Encoding: identity`），p50/p95 用最近秩分位。',
                f'并发：{args.clients} 线程 × {args.per_client_requests} 请求（共 {args.clients * args.per_client_requests}），每线程独立连接复用同一 cookie，屏障同时起跑。',
                f'ETag/304 sanity：从冷响应取 ETag，再发 {args.conditional_requests} 次 `If-None-Match` 条件请求统计 304 命中；同时记录 ETag 变体数与响应字节一致性。',
                '峰值内存说明：Chromium/ffmpeg/爬虫子进程两栈相同且本基准不触发任务，不计入语言差异；RSS 仅统计服务主进程。',
            ],
        },
        'artifact_sizes': artifact_sizes,
        'nas_stat': nas_stat,
        'results': results,
        'command': ' '.join(sys.argv),
    }
    if args.json_path:
        args.json_path.parent.mkdir(parents=True, exist_ok=True)
        args.json_path.write_text(json.dumps(document, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    markdown = render_markdown(document)
    if args.report:
        args.report.parent.mkdir(parents=True, exist_ok=True)
        args.report.write_text(markdown, encoding='utf-8')
    print(markdown)
    return document, (1 if failed else 0)


def main(argv=None) -> int:
    if not sys.stderr.isatty():
        pass
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--fixtures', type=Path, help='fixture root from gen_perf_fixture.py')
    parser.add_argument('--sizes', type=int, nargs='+', default=None, help='fixture sizes (default: manifest)')
    parser.add_argument('--go-binary', type=Path, help='path to built javsp-go')
    parser.add_argument('--python', default=sys.executable, help='python interpreter for the Python server')
    parser.add_argument('--repo-root', type=Path, default=ROOT)
    parser.add_argument('--work-dir', type=Path, default=None)
    parser.add_argument('--log-dir', type=Path, default=None)
    parser.add_argument('--report', type=Path, help='write Markdown report')
    parser.add_argument('--json', type=Path, dest='json_path', help='write JSON report')
    parser.add_argument('--runner-spec', type=Path, help='JSON runner specification')
    parser.add_argument('--sizes-json', type=Path, help='JSON artifact sizes from --collect-sizes')
    parser.add_argument('--stacks', default='python,go')
    parser.add_argument('--cold-runs', type=int, default=3)
    parser.add_argument('--hot-requests', type=int, default=200)
    parser.add_argument('--conditional-requests', type=int, default=20)
    parser.add_argument('--warmups', type=int, default=5)
    parser.add_argument('--clients', type=int, default=5)
    parser.add_argument('--per-client-requests', type=int, default=40)
    parser.add_argument('--idle-settle-seconds', type=float, default=1.0)
    parser.add_argument('--nas-stat-latency-ms', type=float, default=0.2,
                        help='item 189 B10: simulated per-stat latency for the NAS availability scenario (0 disables)')
    parser.add_argument('--nas-warm-requests', type=int, default=5,
                        help='item 189 B10: warm overview samples per NAS stat-latency variant')
    parser.add_argument('--start-timeout', type=float, default=180.0)
    parser.add_argument('--keep-work', action='store_true')
    parser.add_argument('--collect-sizes', type=Path, metavar='OUT', help='measure artifact/image sizes and exit')
    parser.add_argument('--pull-images', action='store_true', help='with --collect-sizes: docker pull + image inspect .Size')
    parser.add_argument('--registry-repository', default=None)
    args = parser.parse_args(argv)
    if args.collect_sizes:
        document = collect_sizes(args)
        args.collect_sizes.parent.mkdir(parents=True, exist_ok=True)
        args.collect_sizes.write_text(json.dumps(document, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
        print(json.dumps(document, ensure_ascii=False, indent=2))
        return 0
    if not args.fixtures:
        raise SystemExit('--fixtures is required unless --collect-sizes is used')
    if not args.sizes:
        manifest_path = args.fixtures.resolve() / 'manifest.json'
        try:
            manifest = json.loads(manifest_path.read_text(encoding='utf-8'))
            args.sizes = sorted(int(key) for key in (manifest.get('sizes') or {}))
        except (OSError, ValueError) as exc:
            raise SystemExit(f'cannot read fixture sizes from {manifest_path}: {exc}') from exc
        if not args.sizes:
            raise SystemExit('fixture manifest has no sizes')
    _, exit_code = run_comparison(args)
    return exit_code


if __name__ == '__main__':
    raise SystemExit(main())
