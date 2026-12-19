#!/usr/bin/env python3
"""Item 209 — Go vs Python memory harness (heap, cache retention, drop-back).

The plan (§209) asks for two fresh instances (one Python, one Go) on identical
data copies, identical mount permissions and the identical request sequence,
measuring startup, continuous details, two previews (two-way preview
generation) and the 1/5/15 minute idle checkpoints, for at least three rounds,
and aligning:

* cgroup working set and the anon / file / kernel split (memory.current +
  memory.stat, cgroup v2; v1 fallback),
* the PSS / Private_Dirty / RssAnon / RssFile breakdown of every process in
  the server tree (``/proc/<pid>/smaps_rollup`` + ``/proc/<pid>/status``),
* the Go heap: live (HeapAlloc), retained (HeapIdle - HeapReleased) and
  released (HeapReleased) plus GC cycle counts, from the opt-in loopback
  diagnostics listener (``JAVSP_GO_DIAG_ADDR``, see
  ``go/internal/wire/memdiag.go``; gctrace log lines are parsed as a fallback),
* peak, CPU seconds and request latency (p50/p95/max) in the same run.

The plan's second round adds four split replays (browse-only, preview-only,
mixed, repeat-same-batch) and three diagnostic states: natural drop-back,
post-GC live (``POST /debug/gc``) and after a forced return-to-OS
(``POST /debug/free`` for Go, ``malloc_trim(0)`` / ``msvcrt.heapmin()`` for
Python).  Those two controls are *diagnostics only*: the server never forces a
GC per request.  The Python side gets the same controls through a harness-owned
``sitecustomize.py`` on ``PYTHONPATH`` (no repository Python code is changed).

On Windows there is no cgroup and no PSS: the harness records Working Set
(RSS), Private Bytes and per-process Peak Working Set instead and marks those
fields ``null``; the Linux code path is the one used by CI / production
containers and is selected automatically.

Modes
-----

Full two-stack run (one plan per group; ``group=rounds@idle,idle,...``)::

    python scripts/bench_halfgo_memory.py \\
        --seed --films 24 --go-binary go/javsp-go \\
        --python python \\
        --plans 'mixed=3@60,300,900;browse=1@60;preview=1@60;repeat=1@60' \\
        --report out/memory.md --json out/memory.json

Attach mode (same metrics for an already running pid tree; run inside each
container for the NAS same-timestamp cgroup/PSS reconciliation)::

    python scripts/bench_halfgo_memory.py --snapshot-pid 123 --snapshot-seconds 30

Self-test (pure parsers and report math, arbitrary OS)::

    python scripts/bench_halfgo_memory.py --self-test
"""
from __future__ import annotations

import argparse
import concurrent.futures
import contextlib
import http.client
import json
import math
import os
import platform
import shutil
import socket
import statistics
import subprocess
import sys
import threading
import time
import traceback
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(Path(__file__).resolve().parent))

try:
    import psutil  # noqa: PLC0415 - optional on Linux (the /proc path is primary)
except Exception:  # pragma: no cover - psutil is in requirements.txt
    psutil = None

HEALTH_ROUTE = '/health'
LOGIN_ROUTE = '/api/auth/login'
LOGIN_BODY = {'username': 'admin', 'password': 'admin'}
IMAGE_STATUS_ROUTE = '/api/image-search/status'
LOGIN_COOKIES = ('javsp_web_session_http', 'javsp_web_session')
DEFAULT_PLANS = 'mixed=3@60,300,900;browse=1@60;preview=1@60;repeat=1@60'
DETAIL_FANART_COUNT = 6
PREVIEW_POLL_INTERVAL = 0.25
PREVIEW_TIMEOUT_SECONDS = 180.0

PYDIAG_SITECUSTOMIZE = r'''
# Item 209 memory harness diagnostics (harness-owned temp dir, not repo code).
# Starts only when JAVSP_HALFGO_PYDIAG_PORT is set by the benchmark harness and
# only listens on 127.0.0.1: GET /debug/mem, POST /debug/gc, POST /debug/trim.
import os


def _halfgo_start():
    raw_port = os.environ.get("JAVSP_HALFGO_PYDIAG_PORT", "").strip()
    if not raw_port:
        return
    try:
        port = int(raw_port)
    except ValueError:
        return
    import gc
    import json
    import threading
    from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

    def memory():
        info = {}
        try:
            import psutil

            process = psutil.Process()
            mem = process.memory_info()
            for key in ("rss", "private", "vms", "peak_wset"):
                info[key] = getattr(mem, key, None)
            cpu = process.cpu_times()
            info["cpu_s"] = cpu.user + cpu.system
        except Exception as error:  # noqa: BLE001 - diagnostic only
            info["error"] = repr(error)
        info["gc_counts"] = list(gc.get_count())
        try:
            stats = gc.get_stats()
            info["gc_stats"] = stats[:1]
        except Exception:  # noqa: BLE001
            pass
        try:
            import tracemalloc

            info["tracemalloc"] = bool(tracemalloc.is_tracing())
            if tracemalloc.is_tracing():
                current, peak = tracemalloc.get_traced_memory()
                info["traced_current"] = current
                info["traced_peak"] = peak
        except Exception:  # noqa: BLE001
            pass
        return info

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):  # noqa: D401 - silence access log
            return

        def _send(self, payload, status=200):
            body = json.dumps(payload).encode("utf-8")
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.send_header("Cache-Control", "no-store")
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self):  # noqa: N802 - http.server API
            if self.path.startswith("/debug/mem"):
                self._send(memory())
            else:
                self._send({"error": "not found"}, 404)

        def do_POST(self):  # noqa: N802 - http.server API
            if self.path.startswith("/debug/gc"):
                collected = gc.collect()
                self._send({"collected": collected, **memory()})
            elif self.path.startswith("/debug/trim"):
                trimmed = None
                try:
                    if os.name == "nt":
                        import msvcrt

                        trimmed = "heapmin:%r" % (msvcrt.heapmin(),)
                    else:
                        import ctypes

                        libc = ctypes.CDLL("libc.so.6")
                        trimmed = "malloc_trim:%r" % (libc.malloc_trim(0),)
                except Exception as error:  # noqa: BLE001
                    trimmed = "error:%r" % (error,)
                self._send({"trimmed": trimmed, **memory()})
            else:
                self._send({"error": "not found"}, 404)

    server = ThreadingHTTPServer(("127.0.0.1", port), Handler)
    server.daemon_threads = True
    threading.Thread(target=server.serve_forever, daemon=True).start()


_halfgo_start()
'''


# --------------------------------------------------------------------------- small helpers

def percentile(values, p):
    ordered = sorted(values)
    if not ordered:
        return None
    rank = max(0, min(len(ordered) - 1, math.ceil(p / 100 * len(ordered)) - 1))
    return ordered[rank]


def round_or_none(value, digits=2):
    if value is None:
        return None
    return round(float(value), digits)


def mib(value):
    if value is None:
        return None
    return round(float(value) / 1024.0 / 1024.0, 2)


def fmt_mib(value, digits=1):
    if value is None:
        return '—'
    return f'{value:.{digits}f} MiB'


def fmt_ms(value, digits=1):
    if value is None:
        return '—'
    return f'{value:.{digits}f} ms'


def median(values):
    values = [v for v in values if v is not None]
    if not values:
        return None
    return float(statistics.median(values))


def free_port():
    sock = socket.socket()
    try:
        sock.bind(('127.0.0.1', 0))
        return sock.getsockname()[1]
    finally:
        sock.close()


def file_sha256(path: Path) -> str:
    import hashlib

    digest = hashlib.sha256()
    with Path(path).open('rb') as handle:
        for chunk in iter(lambda: handle.read(1 << 20), b''):
            digest.update(chunk)
    return digest.hexdigest()


# --------------------------------------------------------------------------- Linux /proc parsers

def parse_proc_status(text: str) -> dict:
    """Parse the kb fields of /proc/<pid>/status into bytes."""
    fields = {}
    mapping = {
        'VmRSS': 'rss',
        'VmHWM': 'peak_rss',
        'RssAnon': 'anon',
        'RssFile': 'file',
        'RssShmem': 'shmem',
        'VmSize': 'vms',
        'VmSwap': 'swap',
    }
    for line in text.splitlines():
        key, _, rest = line.partition(':')
        key = key.strip()
        if key not in mapping:
            continue
        parts = rest.split()
        if not parts:
            continue
        try:
            fields[mapping[key]] = int(parts[0]) * 1024
        except ValueError:
            continue
    if 'Threads:' in text:
        for line in text.splitlines():
            if line.startswith('Threads:'):
                with contextlib.suppress(ValueError):
                    fields['threads'] = int(line.split()[1])
    return fields


_SMAPS_KEYS = {
    'Pss': 'pss',
    'Pss_Anon': 'pss_anon',
    'Pss_File': 'pss_file',
    'Pss_Shmem': 'pss_shmem',
    'Shared_Clean': 'shared_clean',
    'Shared_Dirty': 'shared_dirty',
    'Private_Clean': 'private_clean',
    'Private_Dirty': 'private_dirty',
    'Anonymous': 'smaps_anon',
    'Swap': 'smaps_swap',
    'SwapPss': 'swap_pss',
}


def parse_smaps_rollup(text: str) -> dict:
    """Parse /proc/<pid>/smaps_rollup (kB values) into bytes."""
    fields = {}
    for line in text.splitlines():
        key, _, rest = line.partition(':')
        key = key.strip()
        if key not in _SMAPS_KEYS:
            continue
        parts = rest.split()
        if not parts:
            continue
        try:
            fields[_SMAPS_KEYS[key]] = int(parts[0]) * 1024
        except ValueError:
            continue
    return fields


def parse_proc_stat_cpu(text: str, clock_ticks: float = 100.0) -> float:
    """utime+stime (fields 14/15) of /proc/<pid>/stat in seconds."""
    try:
        tail = text[text.rindex(')') + 2:].split()
        utime = int(tail[11])
        stime = int(tail[12])
        return (utime + stime) / clock_ticks
    except (ValueError, IndexError):
        return 0.0


def parse_cgroup_stat(text: str) -> dict:
    out = {}
    for line in text.splitlines():
        key, _, rest = line.partition(' ')
        key = key.strip()
        if not key:
            continue
        try:
            out[key] = int(rest.strip())
        except ValueError:
            continue
    return out


def parse_mountinfo_cgroup2(text: str):
    """(root_of_mount, mount_point) of the cgroup2 hierarchy, or None."""
    for line in text.splitlines():
        before, _, after = line.partition(' - ')
        if not after.startswith('cgroup2 '):
            continue
        fields = before.split()
        mount_root = fields[3] if len(fields) > 3 else '/'
        mount_point = fields[4] if len(fields) > 4 else None
        return mount_root or '/', mount_point
    return None


def parse_gctrace(lines) -> dict:
    """Summarize Go gctrace/scavtrace log lines.

    Returns {'gc': [{'num','at_s','heap_before','heap_end','live_after','goal'}],
             'scav': [{'at_s','released'}]} in bytes/MB-aligned values.
    """
    import re

    gc_re = re.compile(
        r'^gc (\d+) @([0-9.]+)s \d+%: .*? ([\d.]+)->([\d.]+)->([\d.]+) MB, ([\d.]+) MB goal')
    # Go <=1.21 scavenge format: "scav ... A->B->C MB D MB goal E MB released".
    scav_re = re.compile(
        r'^scav \d+ .*? ([\d.]+)->([\d.]+)->([\d.]+) MB ([\d.]+) MB goal ([\d.]+) (B|KB|MB) released')
    # Go 1.22+ scavenge format:
    # "scav 0 KiB work (bg), 0 KiB work (eager), 3096 KiB now, 40% util".
    scav_work_re = re.compile(
        r'^scav (\d+) KiB work \(bg\), (\d+) KiB work \(eager\), (\d+) KiB now, ([\d.]+)% util')
    units = {'B': 1.0, 'KB': 1024.0, 'MB': 1024.0 * 1024.0}
    gc_rows, scav_rows = [], []
    if isinstance(lines, str):
        lines = lines.splitlines()
    for line in lines:
        match = gc_re.search(line.strip())
        if match:
            gc_rows.append({
                'num': int(match.group(1)),
                'at_s': float(match.group(2)),
                'heap_before_mb': float(match.group(3)),
                'heap_end_mb': float(match.group(4)),
                'live_after_mb': float(match.group(5)),
                'goal_mb': float(match.group(6)),
            })
            continue
        match = scav_re.search(line.strip())
        if match:
            released_bytes = float(match.group(5)) * units.get(match.group(6), 1.0)
            scav_rows.append({
                'inuse_mb': float(match.group(1)),
                'idle_mb': float(match.group(3)),
                'goal_mb': float(match.group(4)),
                'released': match.group(5) + match.group(6),
                'released_bytes': int(released_bytes),
            })
            continue
        match = scav_work_re.search(line.strip())
        if match:
            scav_rows.append({
                'bg_work_bytes': int(match.group(1)) * 1024,
                'eager_work_bytes': int(match.group(2)) * 1024,
                'now_bytes': int(match.group(3)) * 1024,
                'util_percent': float(match.group(4)),
            })
    return {'gc': gc_rows, 'scav': scav_rows}


# --------------------------------------------------------------------------- platform collectors

def _proc_pid_metrics_linux(pid: int) -> dict:
    row = {'pid': pid, 'name': '', 'rss': None, 'private': None, 'peak_rss': None,
           'pss': None, 'private_dirty': None, 'anon': None, 'file': None,
           'cpu_s': None, 'threads': None}
    try:
        status = Path(f'/proc/{pid}/status').read_text(encoding='utf-8', errors='replace')
        parsed = parse_proc_status(status)
        row.update({k: parsed.get(k) for k in ('rss', 'peak_rss', 'anon', 'file', 'threads')})
        for line in status.splitlines():
            if line.startswith('Name:'):
                row['name'] = line.split(':', 1)[1].strip()
                break
    except OSError:
        return row
    with contextlib.suppress(OSError):
        rollup = Path(f'/proc/{pid}/smaps_rollup').read_text(encoding='utf-8', errors='replace')
        parsed = parse_smaps_rollup(rollup)
        row.update({k: parsed.get(k) for k in ('pss', 'private_dirty', 'pss_anon', 'pss_file')})
        if row['pss'] is None:
            row['pss'] = parsed.get('pss')
    ticks = getattr(os, 'sysconf', lambda _name: 100.0)('SC_CLK_TCK') if hasattr(os, 'sysconf') else 100.0
    with contextlib.suppress(OSError, ValueError):
        phase = Path(f'/proc/{pid}/stat').read_text(encoding='utf-8', errors='replace')
        row['cpu_s'] = parse_proc_stat_cpu(phase, ticks)
    if row['private'] is None:
        # Private_Dirty is the closest /proc analogue of a private-commit
        # figure; RssAnon + Private_Dirty are both reported separately.
        row['private'] = row['private_dirty']
    return row


def _proc_pid_metrics_windows(pid: int) -> dict:
    row = {'pid': pid, 'name': '', 'rss': None, 'private': None, 'peak_rss': None,
           'pss': None, 'private_dirty': None, 'anon': None, 'file': None,
           'cpu_s': None, 'threads': None}
    if psutil is None:
        return row
    try:
        process = psutil.Process(pid)
        with process.oneshot():
            row['name'] = process.name()
            info = process.memory_info()
            row['rss'] = int(getattr(info, 'wset', getattr(info, 'rss', 0)) or 0)
            row['private'] = int(getattr(info, 'private', 0) or 0)
            row['peak_rss'] = int(getattr(info, 'peak_wset', 0) or 0)
            row['threads'] = process.num_threads()
            times = process.cpu_times()
            row['cpu_s'] = float(times.user + times.system)
    except Exception:  # noqa: BLE001 - process vanished
        return row
    return row


def pid_metrics(pid: int) -> dict:
    if os.name == 'nt':
        return _proc_pid_metrics_windows(pid)
    return _proc_pid_metrics_linux(pid)


def tree_pids(root_pid: int) -> list:
    pids = []
    if psutil is not None:
        try:
            parent = psutil.Process(root_pid)
            pids.append(root_pid)
            for child in parent.children(recursive=True):
                pids.append(child.pid)
        except Exception:  # noqa: BLE001
            return [root_pid]
        return pids
    # Linux fallback: walk /proc ppid
    try:
        children = {}
        for entry in Path('/proc').iterdir():
            if not entry.name.isdigit():
                continue
            try:
                text = (entry / 'stat').read_text(encoding='utf-8', errors='replace')
                tail = text[text.rindex(')') + 2:].split()
                ppid = int(tail[1])
            except (OSError, ValueError, IndexError):
                continue
            children.setdefault(ppid, []).append(int(entry.name))
        stack = [root_pid]
        while stack:
            current = stack.pop()
            if current in pids:
                continue
            pids.append(current)
            stack.extend(children.get(current, []))
    except OSError:
        return [root_pid]
    return pids


def sample_tree(root_pid: int) -> dict:
    processes = []
    for pid in tree_pids(root_pid):
        row = pid_metrics(pid)
        if row.get('rss') is None and row.get('name') == '' and pid != root_pid:
            continue
        row['role'] = 'main' if pid == root_pid else 'child'
        processes.append(row)
    aggregate = {
        'process_count': len(processes),
        'rss': sum(row.get('rss') or 0 for row in processes),
        'private': sum(row.get('private') or 0 for row in processes),
        'peak_rss': max((row.get('peak_rss') or 0 for row in processes), default=0) or None,
        'pss': sum(row['pss'] for row in processes if row.get('pss') is not None) or None,
        'private_dirty': sum(row['private_dirty'] for row in processes
                             if row.get('private_dirty') is not None) or None,
        'anon': sum(row['anon'] for row in processes if row.get('anon') is not None) or None,
        'file': sum(row['file'] for row in processes if row.get('file') is not None) or None,
        'cpu_s': sum(row.get('cpu_s') or 0 for row in processes),
        'threads': sum(row.get('threads') or 0 for row in processes),
    }
    main = next((row for row in processes if row['role'] == 'main'), None)
    return {'aggregate': aggregate, 'main': main, 'processes': processes}


def sample_cgroup(pid: int) -> dict | None:
    """cgroup v2 (preferred) / v1 memory readings for pid, None on Windows."""
    if os.name == 'nt':
        return None
    try:
        mount = None
        with contextlib.suppress(OSError):
            mount = parse_mountinfo_cgroup2(
                Path('/proc/self/mountinfo').read_text(encoding='utf-8', errors='replace'))
        rel = None
        v1_path = None
        try:
            for line in Path(f'/proc/{pid}/cgroup').read_text(encoding='utf-8', errors='replace').splitlines():
                parts = line.split(':', 2)
                if len(parts) != 3:
                    continue
                if parts[0] == '0' and parts[1] == '':
                    rel = parts[2].strip()
                if parts[1] == 'memory':
                    v1_path = parts[2].strip()
        except OSError:
            return None
        if mount is not None and rel is not None:
            mount_root, mount_point = mount
            if mount_root != '/':
                with contextlib.suppress(ValueError):
                    if rel.startswith(mount_root):
                        rel = '/' + rel[len(mount_root):].lstrip('/')
            base = Path(mount_point) / rel.lstrip('/')
            stat_path = base / 'memory.stat'
            current_path = base / 'memory.current'
            if stat_path.exists():
                stat = parse_cgroup_stat(stat_path.read_text(encoding='utf-8', errors='replace'))
                current = None
                with contextlib.suppress(OSError, ValueError):
                    current = int(current_path.read_text().strip())
                peak = None
                with contextlib.suppress(OSError, ValueError):
                    peak = int((base / 'memory.peak').read_text().strip())
                events = {}
                with contextlib.suppress(OSError):
                    events = parse_cgroup_stat((base / 'memory.events').read_text(encoding='utf-8',
                                                                                  errors='replace'))
                return {
                    'version': 2,
                    'path': str(base),
                    'container': rel not in ('', '/'),
                    'working_set': current,
                    'peak': peak,
                    'anon': stat.get('anon'),
                    'file': stat.get('file'),
                    'kernel': stat.get('kernel'),
                    'kernel_stack': stat.get('kernel_stack'),
                    'slab': stat.get('slab'),
                    'slab_reclaimable': stat.get('slab_reclaimable'),
                    'slab_unreclaimable': stat.get('slab_unreclaimable'),
                    'sock': stat.get('sock'),
                    'shmem': stat.get('shmem'),
                    'file_mapped': stat.get('file_mapped'),
                    'file_dirty': stat.get('file_dirty'),
                    'file_writeback': stat.get('file_writeback'),
                    'pgfault': stat.get('pgfault'),
                    'pgmajfault': stat.get('pgmajfault'),
                    'events': events,
                    'stat': stat,
                }
        if v1_path:
            base = Path('/sys/fs/cgroup/memory') / v1_path.lstrip('/')
            stat_path = base / 'memory.stat'
            current_path = base / 'memory.usage_in_bytes'
            if stat_path.exists():
                stat = parse_cgroup_stat(stat_path.read_text(encoding='utf-8', errors='replace'))
                current = None
                with contextlib.suppress(OSError, ValueError):
                    current = int(current_path.read_text().strip())
                limit = None
                with contextlib.suppress(OSError, ValueError):
                    limit = int((base / 'memory.limit_in_bytes').read_text().strip())
                return {
                    'version': 1,
                    'path': str(base),
                    'container': v1_path not in ('', '/'),
                    'working_set': current,
                    'peak': None,
                    'limit': limit,
                    'anon': stat.get('total_rss') or stat.get('rss'),
                    'file': stat.get('cache'),
                    'kernel': stat.get('kernel_stack'),
                    'slab': stat.get('slab'),
                    'sock': stat.get('sock'),
                    'shmem': stat.get('shmem'),
                    'file_mapped': stat.get('mapped_file'),
                    'stat': stat,
                }
    except Exception:  # noqa: BLE001 - cgroup read is best effort
        return None
    return None


def http_json(port: int, method: str, path: str, body=None, timeout: float = 4.0):
    connection = http.client.HTTPConnection('127.0.0.1', port, timeout=timeout)
    try:
        headers = {'Accept': 'application/json'}
        data = None
        if body is not None:
            data = json.dumps(body).encode('utf-8')
            headers['Content-Type'] = 'application/json'
        connection.request(method, path, body=data, headers=headers)
        response = connection.getresponse()
        raw = response.read()
        parsed = None
        with contextlib.suppress(ValueError, UnicodeDecodeError):
            parsed = json.loads(raw.decode('utf-8'))
        return response.status, parsed
    finally:
        connection.close()


def query_diag(port, path: str, method: str = 'GET') -> dict | None:
    if not port:
        return None
    try:
        status, payload = http_json(port, method, path)
        if status == 200 and isinstance(payload, dict):
            return payload
        return {'error': f'status {status}'} if status != 200 else None
    except Exception as error:  # noqa: BLE001
        return {'error': repr(error)}


def fetch_bytes(port, path: str, timeout: float = 30.0):
    """Fetch raw bytes (binary pprof profiles) from the loopback diag server."""
    if not port:
        return None
    try:
        connection = http.client.HTTPConnection('127.0.0.1', port, timeout=timeout)
        try:
            connection.request('GET', path)
            response = connection.getresponse()
            data = response.read()
            return data if response.status == 200 else None
        finally:
            connection.close()
    except Exception:  # noqa: BLE001
        return None


# --------------------------------------------------------------------------- HTTP server client

class Response:
    __slots__ = ('status', 'body', 'headers', 'elapsed_ms', 'error')

    def __init__(self, status, body, headers, elapsed_ms, error=None):
        self.status = status
        self.body = body
        self.headers = headers
        self.elapsed_ms = elapsed_ms
        self.error = error


def request(port: int, method: str, path: str, cookie: str = '', body=None,
            headers=None, timeout: float = 120.0) -> Response:
    started = time.perf_counter()
    connection = http.client.HTTPConnection('127.0.0.1', port, timeout=timeout)
    try:
        request_headers = {'Accept-Encoding': 'identity'}
        if cookie:
            request_headers['Cookie'] = cookie
        if headers:
            request_headers.update(headers)
        data = None
        if body is not None:
            data = json.dumps(body).encode('utf-8')
            request_headers['Content-Type'] = 'application/json'
        connection.request(method, path, body=data, headers=request_headers)
        response = connection.getresponse()
        raw = response.read()
        elapsed = (time.perf_counter() - started) * 1000.0
        return Response(response.status, raw, {k.lower(): v for k, v in response.getheaders()}, elapsed)
    except Exception as error:  # noqa: BLE001 - recorded as an error sample
        elapsed = (time.perf_counter() - started) * 1000.0
        return Response(0, b'', {}, elapsed, repr(error))
    finally:
        with contextlib.suppress(Exception):
            connection.close()


def cookie_from(response: Response) -> str:
    raw = response.headers.get('set-cookie', '') or ''
    # header dict keeps only the last value; a single Set-Cookie is expected here
    return raw.split(';')[0].strip() if raw else ''


# --------------------------------------------------------------------------- sampler

class Sampler(threading.Thread):
    """Background process-tree sampler with explicit checkpoint points."""

    def __init__(self, pid: int, interval: float = 0.25, go_diag_port=None, py_diag_port=None,
                 include_diag: bool = False):
        super().__init__(daemon=True)
        self.pid = pid
        self.interval = interval
        self.go_diag_port = go_diag_port
        self.py_diag_port = py_diag_port
        self.include_diag = include_diag
        self.samples = []
        self.points = {}
        self._stop_event = threading.Event()
        self._lock = threading.Lock()
        self.started = time.perf_counter()

    def collect(self, tag=None, with_diag=False) -> dict:
        sample = {
            'tag': tag,
            't': round(time.perf_counter() - self.started, 3),
            'wall': round(time.time(), 3),
            'tree': sample_tree(self.pid),
            'cgroup': sample_cgroup(self.pid),
            'go': query_diag(self.go_diag_port, '/debug/memstats') if with_diag and self.go_diag_port else None,
            'py': query_diag(self.py_diag_port, '/debug/mem') if with_diag and self.py_diag_port else None,
        }
        return sample

    def run(self):
        with contextlib.suppress(Exception):
            self.point('start')
        while not self._stop_event.is_set():
            # the sampler thread must never kill a run; a vanished child or a
            # closed diag port simply drops one sample.
            with contextlib.suppress(Exception):
                sample = self.collect(with_diag=self.include_diag)
                with self._lock:
                    self.samples.append(sample)
            self._stop_event.wait(self.interval)

    def point(self, tag: str, with_diag: bool = True) -> dict:
        sample = self.collect(tag=tag, with_diag=with_diag)
        with self._lock:
            self.samples.append(sample)
            self.points[tag] = sample
        return sample

    def stop(self):
        self._stop_event.set()
        self.join(timeout=5)

    def peak(self, key: str, start_t=None, end_t=None, section: str = 'tree'):
        """Max sampled value of one metric in [start_t, end_t].

        section='tree' reads sample['tree']['aggregate'][key]; section='cgroup'
        reads sample['cgroup'][key] (Linux only). The value is the sample grid
        (0.5 s by default) maximum, not a per-process lifetime high-water mark.
        """
        best = None
        with self._lock:
            samples = list(self.samples)
        for sample in samples:
            if start_t is not None and sample['t'] < start_t:
                continue
            if end_t is not None and sample['t'] > end_t:
                continue
            if section == 'cgroup':
                value = (sample.get('cgroup') or {}).get(key)
            else:
                value = sample['tree']['aggregate'].get(key)
            if value is None:
                continue
            if best is None or value > best['value']:
                best = {'value': value, 't': sample['t'], 'tag': sample.get('tag')}
        return best


# --------------------------------------------------------------------------- fixture preparation

def ensure_ffmpeg_tools():
    ffmpeg = shutil.which('ffmpeg')
    ffprobe = shutil.which('ffprobe')
    return ffmpeg, ffprobe


def prepare_fixture(work_dir: Path, repo: Path, python: str, films: int, seed: bool,
                    reuse: bool) -> dict:
    manifest_path = work_dir / '209-fixture.json'
    if reuse and manifest_path.is_file():
        try:
            payload = json.loads(manifest_path.read_text(encoding='utf-8'))
            if payload.get('films') == films and Path(payload['fixture_dir']).is_dir():
                return payload
        except (OSError, ValueError, KeyError):
            pass
    if not seed:
        raise SystemExit('no fixture manifest and --seed not given')
    sys.path.insert(0, str(repo / 'scripts'))
    import detail_gate as dg  # noqa: PLC0415 - repo script reused for the media-library fixture

    started = time.time()
    fixture_dir, media, trim_db, catalog = dg.seed_fixture(
        work_dir, repo, python, films, reuse=False)
    ffmpeg, _ffprobe = ensure_ffmpeg_tools()
    preview_codes = [catalog[0]['code'], catalog[1]['code']] if len(catalog) >= 2 else []
    preview_video_sha = None
    if ffmpeg and preview_codes:
        sample_video = work_dir / 'preview-source.mp4'
        subprocess.run([
            ffmpeg, '-hide_banner', '-loglevel', 'error', '-y',
            '-f', 'lavfi', '-i', 'testsrc=size=640x360:rate=25',
            '-t', '6', '-pix_fmt', 'yuv420p', str(sample_video),
        ], check=True, timeout=120)
        preview_video_sha = file_sha256(sample_video)
        for code in preview_codes:
            folder = media / code
            shutil.copyfile(sample_video, folder / f'{code}.mp4')
            preview = folder / 'preview.jpg'
            if preview.exists():
                preview.unlink()
    payload = {
        'fixture_dir': str(fixture_dir),
        'media': str(media),
        'trim_db': str(trim_db),
        'trim_img_dir': str(trim_db.parent / 'img'),
        'trim_cache_dir': str(trim_db.parent / 'trim-cache'),
        'films': films,
        'catalog': catalog,
        'preview_codes': preview_codes,
        'preview_video_sha256': preview_video_sha,
        'ffmpeg': ffmpeg,
        'ffprobe': shutil.which('ffprobe'),
        'seed_seconds': round(time.time() - started, 2),
    }
    manifest_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding='utf-8')
    return payload


def reset_preview_outputs(fixture: dict) -> list:
    """Remove previous preview.jpg for the preview-target films (identical start state)."""
    removed = []
    media = Path(fixture['media'])
    for code in fixture.get('preview_codes') or []:
        target = media / code / 'preview.jpg'
        for _attempt in range(20):
            try:
                if target.exists():
                    target.unlink()
                    removed.append(str(target))
                break
            except PermissionError:
                time.sleep(0.25)
            except OSError:
                break
    return removed


# --------------------------------------------------------------------------- requests / groups

def login(port: int) -> tuple:
    response = request(port, 'POST', LOGIN_ROUTE, body=LOGIN_BODY, timeout=30)
    cookie = cookie_from(response)
    return response, cookie


def wait_health(port: int, proc, timeout: float) -> float:
    started = time.perf_counter()
    last = None
    while time.perf_counter() - started < timeout:
        if proc.poll() is not None:
            raise RuntimeError(f'server exited early with {proc.returncode}')
        try:
            response = request(port, 'GET', HEALTH_ROUTE, timeout=1.5)
            if response.status == 200:
                return (time.perf_counter() - started) * 1000.0
            last = f'status {response.status}'
        except Exception as error:  # noqa: BLE001
            last = repr(error)
        time.sleep(0.03)
    raise RuntimeError(f'/health did not answer 200 within {timeout:.0f}s: {last}')


def wait_image_index_ready(port: int, cookie: str, timeout: float) -> float:
    started = time.perf_counter()
    last = None
    while time.perf_counter() - started < timeout:
        response = request(port, 'GET', IMAGE_STATUS_ROUTE, cookie=cookie, timeout=10)
        payload = None
        with contextlib.suppress(ValueError, UnicodeDecodeError):
            payload = json.loads(response.body.decode('utf-8'))
        if response.status == 200 and isinstance(payload, dict) and payload.get('ready'):
            return time.perf_counter() - started
        last = payload if payload is not None else response.status
        time.sleep(0.25)
    raise RuntimeError(f'image index not ready within {timeout:.0f}s: {last!r}')


class LatencyBook:
    def __init__(self):
        self.rows = {}
        self._lock = threading.Lock()

    def record(self, label: str, response: Response):
        with self._lock:
            entry = self.rows.setdefault(label, {'ms': [], 'bytes': [], 'statuses': {}, 'errors': 0,
                                                 'etags': set()})
            entry['ms'].append(response.elapsed_ms)
            entry['bytes'].append(len(response.body))
            status = str(response.status)
            entry['statuses'][status] = entry['statuses'].get(status, 0) + 1
            if response.status == 0 or response.status >= 500:
                entry['errors'] += 1
            etag = response.headers.get('etag')
            if etag:
                entry['etags'].add(etag)

    def summary(self, include_raw: bool = False) -> dict:
        out = {}
        with self._lock:
            for label, entry in self.rows.items():
                values = entry['ms']
                row = {
                    'count': len(values),
                    'errors': entry['errors'],
                    'statuses': dict(entry['statuses']),
                    'p50_ms': round_or_none(percentile(values, 50)),
                    'p95_ms': round_or_none(percentile(values, 95)),
                    'max_ms': round_or_none(max(values) if values else None),
                    'mean_ms': round_or_none(statistics.fmean(values) if values else None),
                    'bytes': sum(entry['bytes']),
                    'max_bytes': max(entry['bytes']) if entry['bytes'] else None,
                    'etag_variants': len(entry['etags']),
                }
                if include_raw:
                    row['raw_ms'] = [round(value, 2) for value in values]
                out[label] = row
        return out


def film_still_indexes(film: dict) -> list:
    """fanart indexes 0..N-1 the detail view requests (HAR: six 320px stills)."""
    count = max(0, int(film.get('stills') or 0))
    return list(range(min(DETAIL_FANART_COUNT, count)))


def detail_burst(port: int, cookie: str, film: dict, book: LatencyBook) -> dict:
    """One film detail paint: detail JSON + concurrent fanart/backdrop/cover/preview."""
    film_id = film['id']
    code = film['code']
    started = time.perf_counter()
    jobs = [
        ('detail', f'/api/tasks/{film_id}'),
        ('playback', f'/api/tasks/{film_id}/playback'),
        ('preview_status', f'/api/tasks/{film_id}/preview/status'),
        ('preview', f'/api/tasks/{film_id}/preview'),
        ('backdrop', f'/api/tasks/{film_id}/backdrop?width=768'),
        ('cover_thumb', f'/api/tasks/{film_id}/cover/0?thumbnail=true'),
    ]
    for index in film_still_indexes(film):
        jobs.append((f'fanart_{index}', f'/api/tasks/{film_id}/fanart/{index}?width=320'))
    with concurrent.futures.ThreadPoolExecutor(max_workers=min(10, len(jobs))) as pool:
        futures = {pool.submit(request, port, 'GET', path, cookie=cookie): label
                   for label, path in jobs}
        for future in concurrent.futures.as_completed(futures):
            label = futures[future]
            book.record(label, future.result())
    return {'film': code, 'wall_ms': round((time.perf_counter() - started) * 1000.0, 1)}


def run_browse(port: int, cookie: str, films: list, book: LatencyBook) -> dict:
    details = []
    for _ in range(3):
        book.record('overview', request(port, 'GET', '/api/tasks?view=overview&limit=24', cookie=cookie))
    for film in films:
        details.append(detail_burst(port, cookie, film, book))
    return {'details': details}


def wait_preview(port: int, cookie: str, film_id: str, timeout: float) -> dict:
    deadline = time.perf_counter() + timeout
    last = {}
    while time.perf_counter() < deadline:
        response = request(port, 'GET', f'/api/tasks/{film_id}/preview/status', cookie=cookie, timeout=15)
        payload = {}
        with contextlib.suppress(ValueError, UnicodeDecodeError):
            payload = json.loads(response.body.decode('utf-8')) or {}
        last = payload if isinstance(payload, dict) else {}
        if last.get('status') in ('done', 'failed', 'missing'):
            return last
        time.sleep(PREVIEW_POLL_INTERVAL)
    return {'status': 'timeout', 'last': last}


def run_previews(port: int, cookie: str, films: list, book: LatencyBook) -> dict:
    """Queue the two previews together, poll both to done, then read both."""
    queued = {}
    for film in films:
        response = request(port, 'POST', f'/api/tasks/{film["id"]}/preview?columns=4',
                           cookie=cookie, body={}, timeout=60)
        book.record('preview_queue', response)
        queued[film['code']] = {'status': response.status, 'body': response.body[:120].decode('utf-8', 'replace')}
    results = {}

    def poll(film):
        return film['code'], wait_preview(port, cookie, film['id'], PREVIEW_TIMEOUT_SECONDS)

    with concurrent.futures.ThreadPoolExecutor(max_workers=len(films) or 1) as pool:
        for code, payload in pool.map(poll, films):
            results[code] = payload
    image_sizes = {}
    for film in films:
        response = request(port, 'GET', f'/api/tasks/{film["id"]}/preview', cookie=cookie, timeout=120)
        book.record('preview_image', response)
        image_sizes[film['code']] = len(response.body)
    generated = {code: int((payload or {}).get('frames_done') or 0) > 0
                 for code, payload in results.items()}
    return {'queued': queued, 'statuses': results, 'generated': generated,
            'image_sizes': image_sizes}


def run_repeat(port: int, cookie: str, films: list, book: LatencyBook, times: int) -> dict:
    batch = films[:4] if len(films) >= 4 else list(films)
    rounds = []
    for index in range(times):
        started = time.perf_counter()
        details = []
        for film in batch:
            details.append(detail_burst(port, cookie, film, book))
        rounds.append({'batch': index + 1, 'wall_ms': round((time.perf_counter() - started) * 1000.0, 1),
                       'details': details})
    return {'rounds': rounds, 'batch_films': [film['code'] for film in batch]}


def execute_group(group: str, session, cfg) -> dict:
    port, cookie = session.port, session.cookie
    book = LatencyBook()
    films = session.browse_films
    preview_films = session.preview_films
    started = time.perf_counter()
    extra = {}
    if group == 'browse':
        extra = run_browse(port, cookie, films, book)
    elif group == 'preview':
        if not preview_films:
            raise RuntimeError('preview group needs ffmpeg and two preview films')
        extra = run_previews(port, cookie, preview_films, book)
    elif group == 'mixed':
        extra = run_browse(port, cookie, films, book)
        extra.update(run_previews(port, cookie, preview_films, book) if preview_films else {})
    elif group == 'repeat':
        extra = run_repeat(port, cookie, films, book, cfg.repeat_times)
    else:
        raise SystemExit(f'unknown group {group!r}')
    elapsed = round((time.perf_counter() - started), 2)
    latencies = book.summary(include_raw=True)
    requests_total = sum(row['count'] for row in latencies.values())
    errors_total = sum(row['errors'] for row in latencies.values())
    return {
        'duration_s': elapsed,
        'requests': requests_total,
        'errors': errors_total,
        'latency': latencies,
        'bytes_total': sum(row['bytes'] for row in latencies.values()),
        'details': extra,
    }


# --------------------------------------------------------------------------- stack session

class StackSession:
    def __init__(self, stack: str, group: str, round_index: int, cfg, fixture: dict):
        self.stack = stack
        self.group = group
        self.round_index = round_index
        self.cfg = cfg
        self.fixture = fixture
        self.work = cfg.work_dir / 'runs' / f'{stack}-{group}-r{round_index}'
        self.data_dir = self.work / 'data'
        self.log_path = cfg.logs_dir / f'{stack}-{group}-r{round_index}.log'
        self.port = free_port()
        self.diag_port = free_port() if stack == 'go' else None
        self.py_diag_port = free_port() if stack == 'python' else None
        self.proc = None
        self._log = None
        self.cookie = ''
        self.started_wall = None
        self.ready_monotonic = None
        self.load_end_monotonic = None
        self.sampler = None  # Sampler, set in start()
        self.browse_films = []
        self.preview_films = []
        self.meta = {}
        self.load_result = None

    # -- environment / launch ------------------------------------------------
    def environment(self) -> dict:
        fixture = self.fixture
        env = {key: value for key, value in os.environ.items()
               if not key.startswith(('JAVSP_', 'PYTHONPATH'))}
        env.update({
            'JAVSP_WEB_DATA_DIR': str(self.data_dir),
            'JAVSP_WEB_PORT': str(self.port),
            'JAVSP_WEB_HOST': '127.0.0.1',
            'JAVSP_VENDOR_DIR': str(self.cfg.repo / 'vendor' / 'JavSP'),
            'JAVSP_FNOS_BRIDGE_ENABLED': '0',
            'JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE': '0',
            'JAVSP_FNOS_RUN_ON_START': '0',
            'JAVSP_WEB_DOCKER': '0',
            'JAVSP_WEB_HEALTH_AUTO_PROBE': '0',
            'JAVSP_FNOS_MEDIA_DIRS': fixture['media'],
            'JAVSP_FNOS_TRIM_DB': fixture['trim_db'],
            'JAVSP_FNOS_TRIM_IMG_DIR': fixture['trim_img_dir'],
            'JAVSP_FNOS_TRIM_CACHE_DIR': fixture['trim_cache_dir'],
            'PYTHONUTF8': '1',
        })
        if self.stack == 'go':
            env['JAVSP_GO_DIAG_ADDR'] = f'127.0.0.1:{self.diag_port}'
            # gctrace is the fallback heap live/released source when the
            # diagnostics listener is unavailable; scavtrace logs pages
            # returned to the OS.
            env['GODEBUG'] = 'gctrace=1,scavtrace=1'
        else:
            env['PYTHONPATH'] = str(self.cfg.pydiag_dir)
            env['JAVSP_HALFGO_PYDIAG_PORT'] = str(self.py_diag_port)
        return env

    def command(self) -> list:
        cfg = self.cfg
        if self.stack == 'go':
            return [
                str(cfg.go_binary),
                '-data-dir', str(self.data_dir),
                '-web-dir', str(cfg.repo / 'javsp_web' / 'web'),
                '-vendor-dir', str(cfg.repo / 'vendor' / 'JavSP'),
                '-novnc-dir', str(self.work / 'novnc'),
                '-version', cfg.version,
            ]
        return [cfg.python, '-m', 'uvicorn', 'javsp_web.server:app',
                '--host', '127.0.0.1', '--port', str(self.port)]

    def start(self):
        for _attempt in range(10):
            if not self.work.exists():
                break
            shutil.rmtree(self.work, ignore_errors=True)
            if self.work.exists():
                time.sleep(0.3)
        if self.work.exists():
            raise RuntimeError(f'cannot clear previous run directory {self.work}')
        self.work.mkdir(parents=True, exist_ok=True)
        shutil.copytree(Path(self.fixture['fixture_dir']) / 'data', self.data_dir)
        reset_preview_outputs(self.fixture)
        self.log_path.parent.mkdir(parents=True, exist_ok=True)
        self._log = self.log_path.open('wb')
        self.started_wall = time.time()
        self.started = time.perf_counter()
        self.proc = subprocess.Popen(self.command(), cwd=str(self.cfg.repo), env=self.environment(),
                                     stdout=self._log, stderr=subprocess.STDOUT)
        self.health_ms = wait_health(self.port, self.proc, self.cfg.start_timeout)
        login_response, self.cookie = login(self.port)
        if login_response.status != 200 or not self.cookie:
            raise RuntimeError(f'{self.stack} login failed: {login_response.status} '
                               f'{login_response.body[:200]!r}')
        self.ready_s = wait_image_index_ready(self.port, self.cookie, self.cfg.ready_timeout)
        self.ready_monotonic = time.perf_counter()
        self.startup = {
            'health_ms': round(self.health_ms, 1),
            'login_status': login_response.status,
            'image_search_ready_s': round(self.ready_s, 2),
            'ready_total_s': round(time.perf_counter() - self.started, 2),
        }
        self.sampler = Sampler(self.proc.pid, interval=self.cfg.sample_interval,
                               go_diag_port=self.diag_port, py_diag_port=self.py_diag_port)
        self.sampler.start()
        time.sleep(0.8)

    def select_films(self):
        catalog = self.fixture['catalog']
        preview_codes = set(self.fixture.get('preview_codes') or [])
        self.preview_films = [film for film in catalog if film['code'] in preview_codes]
        rest = [film for film in catalog if film['code'] not in preview_codes]
        self.browse_films = rest[:self.cfg.films_per_round]

    def baseline(self):
        assert self.sampler is not None
        point = self.sampler.point('baseline')
        self.save_heap_profile('baseline')
        return point

    def save_heap_profile(self, tag: str):
        """Save a Go heap profile (pprof) for holder attribution when configured."""
        if self.stack != 'go' or not self.diag_port or not self.cfg.pprof_dir:
            return
        data = fetch_bytes(self.diag_port, '/debug/pprof/heap')
        if not data:
            return
        target = Path(self.cfg.pprof_dir) / f'{self.stack}-{self.group}-r{self.round_index}-{tag}.pprof'
        with contextlib.suppress(OSError):
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(data)
            self.meta.setdefault('heap_profiles', []).append(str(target))

    def load(self):
        assert self.sampler is not None
        self.select_films()
        # The media tree is shared between the two stacks (same read-only
        # inputs, like the production NAS mount). Preview targets must start
        # missing for THIS stack too: the other stack's load already ran and
        # wrote preview.jpg / state, and a found preview.jpg would turn this
        # stack's "two previews" into a no-op read instead of an identical
        # ffmpeg + collage workload.
        reset_preview_outputs(self.fixture)
        self.sampler.point('before_load')
        self.load_start_t = time.perf_counter() - self.sampler.started
        started = time.perf_counter()
        self.load_result = execute_group(self.group, self, self.cfg)
        self.load_end_monotonic = time.perf_counter()
        self.load_window = (self.load_start_t, self.load_end_monotonic - self.sampler.started)
        self.load_result['wall_s'] = round(self.load_end_monotonic - started, 2)
        self.sampler.point('after_load')
        return self.load_result

    def checkpoint(self, tag: str):
        assert self.sampler is not None
        return self.sampler.point(tag)

    def diagnose(self):
        assert self.sampler is not None
        out = {}
        if self.stack == 'go':
            out['gc'] = query_diag(self.diag_port, '/debug/gc', method='POST')
        else:
            out['gc'] = query_diag(self.py_diag_port, '/debug/gc', method='POST')
        time.sleep(0.6)
        out['post_gc'] = self.sampler.point('post_gc')
        self.save_heap_profile('post_gc')
        if self.stack == 'go':
            out['free'] = query_diag(self.diag_port, '/debug/free', method='POST')
        else:
            out['free'] = query_diag(self.py_diag_port, '/debug/trim', method='POST')
        time.sleep(0.8)
        out['post_free'] = self.sampler.point('post_free')
        return out

    def stop(self):
        if self.sampler is not None:
            with contextlib.suppress(Exception):
                self.sampler.stop()
        if self.proc is not None and self.proc.poll() is None:
            with contextlib.suppress(Exception):
                self.proc.terminate()
            try:
                self.proc.wait(timeout=8)
            except Exception:  # noqa: BLE001
                with contextlib.suppress(Exception):
                    self.proc.kill()
                with contextlib.suppress(Exception):
                    self.proc.wait(timeout=5)
        # kill any leftover child (e.g. a still-running ffmpeg) so the next
        # run starts clean; only children of this server process are touched.
        if psutil is not None and self.proc is not None:
            with contextlib.suppress(Exception):
                parent = psutil.Process(self.proc.pid)
                for child in parent.children(recursive=True):
                    with contextlib.suppress(Exception):
                        child.kill()
        if self._log is not None:
            with contextlib.suppress(OSError):
                self._log.close()
        if not self.cfg.keep and self.work.exists():
            shutil.rmtree(self.work, ignore_errors=True)


# --------------------------------------------------------------------------- run orchestration

def parse_plans(raw: str) -> list:
    plans = []
    for chunk in raw.split(';'):
        chunk = chunk.strip()
        if not chunk:
            continue
        group, _, rest = chunk.partition('=')
        rounds_raw, _, idles_raw = rest.partition('@')
        rounds = int(rounds_raw or '1')
        idles = [int(item) for item in (idles_raw or '60').split(',') if item.strip()]
        plans.append({'group': group.strip(), 'rounds': rounds, 'idles': idles})
    return plans


def _point_summary(sample) -> dict | None:
    if not sample:
        return None
    tree = sample['tree']
    return {
        't': sample['t'],
        'tree': tree['aggregate'],
        'main': tree['main'],
        'processes': tree['processes'],
        'cgroup': sample.get('cgroup'),
        'go': sample.get('go'),
        'py': sample.get('py'),
    }


def _session_record(session: StackSession, idle_elapsed: dict, diagnostics: dict,
                    peak: dict, timeline: list) -> dict:
    sampler = session.sampler
    assert sampler is not None
    points = {tag: _point_summary(sample) for tag, sample in sampler.points.items()}
    record = {
        'stack': session.stack,
        'group': session.group,
        'round': session.round_index,
        'platform': platform.system(),
        'started_wall': session.started_wall,
        'startup': session.startup,
        'group_result': session.load_result,
        'points': points,
        'idle_elapsed_s': idle_elapsed,
        'peak': peak,
        'diagnostics': diagnostics,
        'timeline': timeline,
        'heap_profiles': session.meta.get('heap_profiles', []),
    }
    return record


def run_round(plan: dict, round_index: int, cfg, fixture: dict) -> list:
    group = plan['group']
    records = []
    sessions = []
    try:
        for stack in cfg.stacks:
            session = StackSession(stack, group, round_index, cfg, fixture)
            sessions.append(session)
        for session in sessions:
            session.start()
        for session in sessions:
            session.baseline()
        # Loads are sequential so latency/CPU of one stack is not measured
        # while the other stack is decoding images or running ffmpeg.
        for session in sessions:
            session.load()
        idle_elapsed = {session.stack: {} for session in sessions}
        for idle in plan['idles']:
            tag = f'idle_{idle}s'
            for session in sessions:
                target = session.load_end_monotonic + idle
                delay = target - time.perf_counter()
                if delay > 0:
                    time.sleep(delay)
                session.checkpoint(tag)
                idle_elapsed[session.stack][tag] = round(
                    time.perf_counter() - session.load_end_monotonic, 1)
        diagnostics = {}
        for session in sessions:
            diagnostics[session.stack] = session.diagnose()
        for session in sessions:
            sampler = session.sampler
            assert sampler is not None
            start_t, end_t = session.load_window
            peak = {
                'load_window': {'start_t': round(start_t, 3), 'end_t': round(end_t, 3)},
                'tree_rss': sampler.peak('rss', start_t, end_t),
                'tree_private': sampler.peak('private', start_t, end_t),
                'tree_pss': sampler.peak('pss', start_t, end_t),
                'cgroup_working_set': sampler.peak('working_set', start_t, end_t, section='cgroup'),
                'whole_run_tree_rss': sampler.peak('rss'),
                'whole_run_tree_private': sampler.peak('private'),
            }
            timeline = []
            for sample in sampler.samples:
                # Keep the JSON bounded: explicit checkpoint points plus the
                # load window (0.5 s cadence), not the 15-minute idle stream.
                in_load = start_t <= sample['t'] <= end_t
                if sample.get('tag') or in_load:
                    timeline.append({
                        't': sample['t'],
                        'tag': sample.get('tag'),
                        'rss': sample['tree']['aggregate']['rss'],
                        'private': sample['tree']['aggregate']['private'],
                        'pss': sample['tree']['aggregate'].get('pss'),
                        'proc_count': sample['tree']['aggregate']['process_count'],
                        'cpu_s': round(sample['tree']['aggregate']['cpu_s'] or 0.0, 2),
                        'go_heap_alloc': (sample.get('go') or {}).get('heap_alloc'),
                        'go_heap_released': (sample.get('go') or {}).get('heap_released'),
                    })
            records.append(_session_record(session, idle_elapsed[session.stack], diagnostics[session.stack],
                                           peak, timeline))
            # parse gctrace from the Go log (fallback heap evidence)
            if session.stack == 'go' and session.log_path.exists():
                text = session.log_path.read_text(encoding='utf-8', errors='replace')
                records[-1]['gctrace'] = parse_gctrace(text)
    finally:
        for session in sessions:
            try:
                session.stop()
            except Exception:  # noqa: BLE001
                traceback.print_exc()
    return records


def _gc_snapshot(record: dict, tag: str):
    point = record['points'].get(tag) or {}
    return point


def summarize_record(record: dict) -> dict:
    """Derive steady-state / peak / drop-back / growth for one run."""
    points = record['points']
    baseline = points.get('baseline') or {}
    after_load = points.get('after_load') or {}
    idle_tags = [tag for tag in points if tag.startswith('idle_')]

    def rss_of(point):
        return ((point or {}).get('tree') or {}).get('rss')

    idle_rss = {tag: rss_of(points[tag]) for tag in sorted(idle_tags,
                                                          key=lambda t: int(t.split('_')[1].rstrip('s')))}
    peak = record['peak'].get('tree_rss') or {}
    summary = {
        'stack': record['stack'], 'group': record['group'], 'round': record['round'],
        'idle_elapsed_s': record.get('idle_elapsed_s'),
        'health_ms': record['startup']['health_ms'],
        'image_ready_s': record['startup']['image_search_ready_s'],
        'requests': (record.get('group_result') or {}).get('requests'),
        'errors': (record.get('group_result') or {}).get('errors'),
        'load_s': (record.get('group_result') or {}).get('wall_s'),
        'baseline_rss': rss_of(baseline),
        'after_load_rss': rss_of(after_load),
        'peak_rss': peak.get('value'),
        'idle_rss': idle_rss,
        'steady_rss': idle_rss.get(sorted(idle_rss, key=lambda t: int(t.split('_')[1].rstrip('s')))[-1])
        if idle_rss else rss_of(after_load),
        'main_baseline_rss': ((baseline.get('main') or {}).get('rss')),
        'main_after_load_rss': ((after_load.get('main') or {}).get('rss')),
        'main_peak_rss': ((after_load.get('main') or {}).get('peak_rss')),
        'tree_sum_proc_peak_rss': sum(((proc or {}).get('peak_rss') or 0)
                                      for proc in (after_load.get('processes') or [])),
        'main_idle_rss': {
            tag: ((points[tag].get('main') or {}).get('rss')) for tag in idle_rss
        },
    }
    peak_value = summary['peak_rss']
    steady = summary['steady_rss']
    summary['drop_from_peak'] = (peak_value - steady) if (peak_value is not None and steady is not None) else None
    summary['drop_ratio'] = round(summary['drop_from_peak'] / peak_value, 3) if summary['drop_from_peak'] and peak_value else None
    # cgroup working_set / PSS counterparts (Linux): the plan aligns cgroup
    # working set + PSS, so the summary must carry them explicitly instead of
    # only the Windows-proxy tree Working Set. They stay None on Windows.
    def cgroup_ws_of(point):
        return ((point or {}).get('cgroup') or {}).get('working_set')

    def pss_of(point):
        return ((point or {}).get('tree') or {}).get('pss')

    summary['baseline_cgroup_ws'] = cgroup_ws_of(baseline)
    summary['after_load_cgroup_ws'] = cgroup_ws_of(after_load)
    summary['idle_cgroup_ws'] = {
        tag: cgroup_ws_of(points[tag]) for tag in idle_rss
    }
    summary['steady_cgroup_ws'] = summary['idle_cgroup_ws'].get(
        sorted(idle_rss, key=lambda t: int(t.split('_')[1].rstrip('s')))[-1]) if idle_rss else summary['after_load_cgroup_ws']
    summary['baseline_pss'] = pss_of(baseline)
    summary['after_load_pss'] = pss_of(after_load)
    summary['idle_pss'] = {tag: pss_of(points[tag]) for tag in idle_rss}
    summary['steady_pss'] = summary['idle_pss'].get(
        sorted(idle_rss, key=lambda t: int(t.split('_')[1].rstrip('s')))[-1]) if idle_rss else summary['after_load_pss']
    peak = record['peak']
    peak_cgroup_ws = (peak.get('cgroup_working_set') or {}).get('value')
    peak_pss_sampled = (peak.get('tree_pss') or {}).get('value')
    steady_cgroup_ws = summary.get('steady_cgroup_ws')
    steady_pss = summary.get('steady_pss')
    summary['peak_cgroup_ws'] = peak_cgroup_ws
    summary['peak_pss_sampled'] = peak_pss_sampled
    if isinstance(peak_cgroup_ws, (int, float)) and isinstance(steady_cgroup_ws, (int, float)):
        summary['drop_cgroup_ws'] = peak_cgroup_ws - steady_cgroup_ws
    if isinstance(peak_pss_sampled, (int, float)) and isinstance(steady_pss, (int, float)):
        summary['drop_pss'] = peak_pss_sampled - steady_pss
    # continuous growth: change across idle checkpoints beyond the first
    ordered = sorted(idle_rss, key=lambda t: int(t.split('_')[1].rstrip('s')))
    if len(ordered) >= 2:
        first, last = idle_rss[ordered[0]], idle_rss[ordered[-1]]
        if first is not None and last is not None:
            summary['idle_growth'] = last - first
            summary['idle_growth_per_min'] = round((last - first) / max(1.0, (
                int(ordered[-1].split('_')[1].rstrip('s')) - int(ordered[0].split('_')[1].rstrip('s'))) / 60.0), 1)
    post_gc = _gc_snapshot(record, 'post_gc')
    post_free = _gc_snapshot(record, 'post_free')
    summary['post_gc_rss'] = rss_of(post_gc)
    summary['post_free_rss'] = rss_of(post_free)
    if post_gc is not None and post_gc.get('go'):
        summary['post_gc_go'] = {
            'heap_alloc': post_gc['go'].get('heap_alloc'),
            'heap_idle': post_gc['go'].get('heap_idle'),
            'heap_released': post_gc['go'].get('heap_released'),
            'num_gc': post_gc['go'].get('num_gc'),
        }
    if post_free is not None and post_free.get('go'):
        summary['post_free_go'] = {
            'heap_alloc': post_free['go'].get('heap_alloc'),
            'heap_released': post_free['go'].get('heap_released'),
        }
    if after_load.get('go'):
        summary['after_load_go'] = {
            'heap_alloc': after_load['go'].get('heap_alloc'),
            'heap_inuse': after_load['go'].get('heap_inuse'),
            'heap_idle': after_load['go'].get('heap_idle'),
            'heap_released': after_load['go'].get('heap_released'),
            'heap_sys': after_load['go'].get('heap_sys'),
            'num_gc': after_load['go'].get('num_gc'),
            'goroutines': after_load['go'].get('goroutines'),
            'gogc': after_load['go'].get('gogc'),
        }
    if baseline.get('go'):
        summary['baseline_go'] = {
            'heap_alloc': baseline['go'].get('heap_alloc'),
            'heap_released': baseline['go'].get('heap_released'),
            'gogc': baseline['go'].get('gogc'),
        }
    idle_go = {}
    for tag in ordered:
        go = points[tag].get('go')
        if go:
            idle_go[tag] = {
                'heap_alloc': go.get('heap_alloc'),
                'heap_idle': go.get('heap_idle'),
                'heap_released': go.get('heap_released'),
                'heap_sys': go.get('heap_sys'),
                'num_gc': go.get('num_gc'),
            }
    if idle_go:
        summary['idle_go'] = idle_go
    cgroup = None
    if ordered:
        cgroup = after_load.get('cgroup') or (points.get(ordered[-1]) or {}).get('cgroup')
    if cgroup:
        summary['cgroup'] = {
            'version': cgroup.get('version'), 'container': cgroup.get('container'),
            'working_set': cgroup.get('working_set'), 'anon': cgroup.get('anon'),
            'file': cgroup.get('file'), 'kernel': cgroup.get('kernel'),
            'slab': cgroup.get('slab'), 'sock': cgroup.get('sock'),
        }
    cpu = {}
    for tag, point in points.items():
        tree = (point or {}).get('tree') or {}
        cpu[tag] = tree.get('cpu_s')
    summary['cpu_s'] = cpu
    before = cpu.get('before_load')
    end = cpu.get('after_load')
    if before is not None and end is not None:
        summary['load_cpu_s'] = round(end - before, 2)
    last_tag = ordered[-1] if ordered else None
    if end is not None and last_tag and cpu.get(last_tag) is not None:
        summary['idle_cpu_s'] = round(cpu[last_tag] - end, 2)
    return summary


def aggregate_summaries(records: list) -> list:
    return [summarize_record(record) for record in records]


# --------------------------------------------------------------------------- rendering

def _cell(value):
    if value is None:
        return '—'
    return str(value)


def _fmt_point_mem(point, key='rss'):
    if not point:
        return '—'
    value = ((point.get('tree') or {}).get(key))
    return fmt_mib(mib(value)) if value is not None else '—'


def render_markdown(doc: dict) -> str:
    meta = doc['meta']
    lines = []
    add = lines.append
    add('# 209 半 Go 内存：Go 堆、缓存保留与可复用测量脚本')
    add('')
    add(f"- 生成时间（UTC）：`{meta.get('generated_utc')}`")
    add(f"- 基线：`origin/main` = `{meta.get('origin_main')}`，`origin/py-final` = `{meta.get('origin_py_final')}`，"
        f"本分支 HEAD = `{meta.get('head')}`，分支 `{meta.get('branch')}`")
    add(f"- 平台：`{meta.get('platform')}` · CPU 逻辑核 {meta.get('cpu_count')} · Python `{meta.get('python_version')}`"
        + (f" · Go 二进制 sha256 `{meta.get('go_binary_sha256')}`" if meta.get('go_binary_sha256') else ''))
    add(f"- 采集能力：`{meta.get('capabilities')}`")
    add('')
    add('## 0. 摘要')
    add('')
    for line in doc.get('summary_lines') or []:
        add(f'- {line}')
    add('')
    if doc.get('changes'):
        add('## 0.1 本轮改动清单')
        add('')
        for item in doc.get('changes') or []:
            add(f'- {item}')
        add('')
    add('## 1. 口径与复用方式')
    add('')
    add('测量脚本 `scripts/bench_halfgo_memory.py`：每个实例一份独立数据副本（`data/` 复制、同一媒体树、'
        '同一组环境开关），按相同请求序列驱动；同一轮内 Go 与 Python 的负载阶段**串行**执行（避免一方解码/ffmpeg '
        '污染另一方的延迟与 CPU），空闲检查点按各自负载结束后 1/5/15 分钟取点；每轮至少 3 轮。')
    add('')
    add('| 维度 | Linux / 容器口径（CI/生产） | 本机 Windows 口径 |')
    add('| --- | --- | --- |')
    add('| 整组工作集 | cgroup v2 `memory.current` + `memory.stat`（anon/file/kernel/slab/sock/shmem） | 无 cgroup；以进程树 Working Set 合计近似 |')
    add('| 单进程 | `/proc/<pid>/smaps_rollup` PSS、Private_Dirty；`/proc/<pid>/status` RssAnon/RssFile/VmHWM | psutil `wset`(≈RSS)、`private`、`peak_wset`；无 PSS/anon/file 拆分 |')
    add('| Go 堆 | `JAVSP_GO_DIAG_ADDR` 回环端口 `/debug/memstats`（HeapAlloc/HeapIdle/HeapReleased/NumGC）+ `GODEBUG=gctrace,scavtrace` 日志 | 同左（本机回环可用） |')
    add('| 诊断控制 | Go: `POST /debug/gc`、`/debug/free`；Python: harness 自建 `sitecustomize` 的 `/debug/gc`、`/debug/trim` | 同左（仅诊断，不进入请求路径） |')
    add('| 峰值/CPU/延迟 | 采样树 RSS 最大值；树 CPU 秒（/proc stat）；请求 p50/p95/max | 采样树 Working Set/Private 最大值；psutil CPU 秒；请求 p50/p95/max |')
    add('')
    add('复用命令（Linux CI / 容器内同样可用；`--snapshot-pid` 可对 8090/8092 容器内主进程取同刻 cgroup/PSS 快照）：')
    add('')
    add('```bash')
    add('python scripts/bench_halfgo_memory.py --seed --films 24 \\')
    add('  --go-binary go/javsp-go --python python \\')
    add("  --plans 'mixed=3@60,300,900;browse=1@60;preview=1@60;repeat=1@60' \\")
    add('  --report out/memory.md --json out/memory.json')
    add('python scripts/bench_halfgo_memory.py --snapshot-pid <pid> --snapshot-seconds 30')
    add('python scripts/bench_halfgo_memory.py --self-test')
    add('```')
    add('')
    add('## 2. 环境与限制')
    add('')
    for item in doc.get('limitations') or []:
        add(f'- {item}')
    add('')

    records = doc.get('records') or []
    summaries = doc.get('summaries') or []
    by_run = {}
    for record, summary in zip(records, summaries, strict=True):
        by_run[(record['group'], record['stack'], record['round'])] = (record, summary)

    add('## 3. 分轮原始结果')
    add('')
    add('| 组 | 轮 | 栈 | 启动 /health | 图搜就绪 | 请求 | 错误 | 负载 s | 负载峰值树 RSS | 负载后树 RSS | 稳态(最后空闲) | 峰值回落 | 空闲增长/min | 负载 CPU s |')
    add('| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |')
    for key in sorted(by_run, key=lambda item: (item[0], item[2], item[1])):
        record, summary = by_run[key]
        add('| {} | {} | {} | {} | {} s | {} | {} | {} | {} | {} | {} | {} | {} | {} |'.format(
            summary['group'], summary['round'], summary['stack'],
            fmt_ms(summary.get('health_ms')),
            _cell(summary.get('image_ready_s')),
            _cell(summary.get('requests')), _cell(summary.get('errors')),
            _cell(summary.get('load_s')),
            fmt_mib(mib(summary.get('peak_rss'))),
            fmt_mib(mib(summary.get('after_load_rss'))),
            fmt_mib(mib(summary.get('steady_rss'))),
            fmt_mib(mib(summary.get('drop_from_peak'))),
            _cell(summary.get('idle_growth_per_min') and round(summary['idle_growth_per_min'] / 1024 / 1024, 2)),
            _cell(summary.get('load_cpu_s')),
        ))
    add('')

    add('## 4. 同组对齐：Python vs Go（各轮中位）')
    add('')
    add('| 组 | 指标 | Python | Go | 差值（Go−Py） |')
    add('| --- | --- | ---: | ---: | ---: |')
    groups = sorted({item['group'] for item in summaries})
    for group in groups:
        subset = [item for item in summaries if item['group'] == group]

        def med(stack, field, subset=subset):
            return median([item.get(field) for item in subset if item['stack'] == stack])

        for label, field, conv in (
            ('稳态树 RSS (MiB)', 'steady_rss', lambda v: mib(v)),
            ('稳态 cgroup working_set (MiB, Linux)', 'steady_cgroup_ws', lambda v: mib(v)),
            ('稳态进程 PSS 合计 (MiB, Linux)', 'steady_pss', lambda v: mib(v)),
            ('负载峰值树 RSS (MiB)', 'peak_rss', lambda v: mib(v)),
            ('负载峰值 cgroup working_set (MiB, Linux)', 'peak_cgroup_ws', lambda v: mib(v)),
            ('主进程高水位 (MiB)', 'main_peak_rss', lambda v: mib(v)),
            ('负载后树 RSS (MiB)', 'after_load_rss', lambda v: mib(v)),
            ('峰值回落 (MiB)', 'drop_from_peak', lambda v: mib(v)),
            ('空闲增长/分 (MiB)', 'idle_growth_per_min', lambda v: round(v / 1024 / 1024, 3) if v is not None else None),
            ('负载 CPU s', 'load_cpu_s', lambda v: round(v, 2) if v is not None else None),
            ('启动 /health ms', 'health_ms', lambda v: round(v, 1) if v is not None else None),
        ):
            py_val, go_val = med('python', field), med('go', field)
            py_c, go_c = (conv(py_val) if py_val is not None else None), (conv(go_val) if go_val is not None else None)
            delta = round(go_c - py_c, 3) if (py_c is not None and go_c is not None) else None
            add(f'| {group} | {label} | {_cell(py_c)} | {_cell(go_c)} | {_cell(delta)} |')
    add('')

    add('## 5. 延迟（同组各轮合并的请求样本）')
    add('')
    add('| 组 | 栈 | 端点 | 次数 | p50 ms | p95 ms | max ms | 错误 |')
    add('| --- | --- | --- | ---: | ---: | ---: | ---: | ---: |')
    for group in groups:
        for stack in ('python', 'go'):
            merged = {}
            for record in records:
                if record['group'] != group or record['stack'] != stack:
                    continue
                latency = (record.get('group_result') or {}).get('latency') or {}
                for label, row in latency.items():
                    bucket = merged.setdefault(label, {'ms': [], 'errors': 0})
                    bucket['errors'] += row['errors']
                    bucket['ms'].extend(row.get('raw_ms') or [])
            for label, bucket in sorted(merged.items()):
                values = bucket['ms']
                add('| {} | {} | {} | {} | {} | {} | {} | {} |'.format(
                    group, stack, label, len(values),
                    _cell(round_or_none(percentile(values, 50))),
                    _cell(round_or_none(percentile(values, 95))),
                    _cell(round_or_none(max(values) if values else None)),
                    bucket['errors'],
                ))
    add('')

    add('## 6. Go 堆存活 / 释放量（同轮点）')
    add('')
    add('| 组 | 轮 | 点 | HeapAlloc (MiB) | HeapIdle (MiB) | HeapReleased (MiB) | HeapSys (MiB) | NumGC | Goroutines |')
    add('| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: |')
    for record in records:
        if record['stack'] != 'go':
            continue
        for tag, point in (record.get('points') or {}).items():
            go = (point or {}).get('go')
            if not go or 'heap_alloc' not in go:
                continue
            add('| {} | {} | {} | {} | {} | {} | {} | {} | {} |'.format(
                record['group'], record['round'], tag,
                mib(go.get('heap_alloc')), mib(go.get('heap_idle')),
                mib(go.get('heap_released')), mib(go.get('heap_sys')),
                _cell(go.get('num_gc')), _cell(go.get('goroutines')),
            ))
    add('')

    add('## 7. 诊断状态：自然回落 / GC 后存活 / 强制归还后驻留')
    add('')
    add('| 组 | 轮 | 栈 | 最后空闲树 RSS | GC 后树 RSS | 强制归还后树 RSS | Go HeapAlloc(GC后) | Go HeapReleased(强制归还后) |')
    add('| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: |')
    for summary in summaries:
        post_gc_go = summary.get('post_gc_go') or {}
        post_free_go = summary.get('post_free_go') or {}
        add('| {} | {} | {} | {} | {} | {} | {} | {} |'.format(
            summary['group'], summary['round'], summary['stack'],
            fmt_mib(mib(summary.get('steady_rss'))),
            fmt_mib(mib(summary.get('post_gc_rss'))),
            fmt_mib(mib(summary.get('post_free_rss'))),
            fmt_mib(mib(post_gc_go.get('heap_alloc'))) if post_gc_go else '—',
            fmt_mib(mib(post_free_go.get('heap_released'))) if post_free_go else '—',
        ))
    add('')

    if doc.get('cgroup_rows'):
        add('## 8. cgroup working set / anon / file / kernel（Linux 采集）')
        add('')
        add('| 组 | 轮 | 栈 | working_set | anon | file | kernel | slab | sock | PSS 合计 |')
        add('| --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |')
        for row in doc['cgroup_rows']:
            add('| {} | {} | {} | {} | {} | {} | {} | {} | {} | {} |'.format(
                row['group'], row['round'], row['stack'],
                fmt_mib(mib(row.get('working_set'))), fmt_mib(mib(row.get('anon'))),
                fmt_mib(mib(row.get('file'))), fmt_mib(mib(row.get('kernel'))),
                fmt_mib(mib(row.get('slab'))), fmt_mib(mib(row.get('sock'))),
                fmt_mib(mib(row.get('pss'))),
            ))
        add('')

    add('## 9. 36.36 MB 差额对账（第二轮）')
    add('')
    for line in doc.get('gap_lines') or []:
        add(f'- {line}')
    add('')

    add('## 10. 静态缓存/保留审计')
    add('')
    add('| 持有者 | 位置 | 值类型/上界 | 结论 |')
    add('| --- | --- | --- | --- |')
    for row in doc.get('cache_audit') or []:
        add('| {} | `{}` | {} | {} |'.format(row['name'], row['where'], row['bound'], row['verdict']))
    add('')

    add('## 11. 210 预读：卡顿 HAR 脱敏统计（只读）')
    add('')
    for line in doc.get('har_lines') or []:
        add(f'- {line}')
    add('')

    add('## 12. 未验证项 / 交接')
    add('')
    for line in doc.get('unverified') or []:
        add(f'- {line}')
    add('')
    return '\n'.join(lines) + '\n'


# --------------------------------------------------------------------------- self-test

def self_test() -> int:
    failures = []
    assert percentile([1, 2, 3, 4], 50) == 2
    assert percentile([], 95) is None
    status = parse_proc_status('Name:\tjavsp-go\nVmRSS:\t  2048 kB\nRssAnon:\t 1024 kB\nRssFile:\t 1024 kB\n'
                               'VmHWM:\t 4096 kB\nThreads:\t 12\n')
    if status['rss'] != 2048 * 1024 or status['anon'] != 1024 * 1024 or status['threads'] != 12:
        failures.append(f'parse_proc_status {status}')
    rollup = parse_smaps_rollup('00400000-7ffd0000 ---p 00000000 00:00 0\n'
                                'Rss: 2048 kB\nPss: 1500 kB\nPss_Anon: 1000 kB\nPss_File: 500 kB\n'
                                'Private_Dirty: 700 kB\nAnonymous: 900 kB\n')
    if rollup['pss'] != 1500 * 1024 or rollup['private_dirty'] != 700 * 1024 or rollup['pss_file'] != 500 * 1024:
        failures.append(f'parse_smaps_rollup {rollup}')
    if parse_proc_stat_cpu('123 (javsp-go) S ' + ' '.join(['0'] * 10) + ' 150 50 0 0', 100.0) != 2.0:
        failures.append('parse_proc_stat_cpu')
    mount = parse_mountinfo_cgroup2(
        '30 25 0:26 / /sys/fs/cgroup rw,nosuid - cgroup2 cgroup rw\n')
    if mount != ('/', '/sys/fs/cgroup'):
        failures.append(f'parse_mountinfo_cgroup2 {mount}')
    if parse_cgroup_stat('anon 123456\nfile 654321\nkernel 1000\n') != {'anon': 123456, 'file': 654321, 'kernel': 1000}:
        failures.append('parse_cgroup_stat')
    trace = parse_gctrace(
        'gc 1 @0.010s 2%: 0.2+1.5+0.1 ms clock, 1.6+12.0/3.2/0.0 ms cpu, 4->5->2 MB, 5 MB goal, 8 P\n'
        'scav 0 3.8ms clock 0.0ms cpu 10->10->6 MB 12 MB goal 4 MB released\n')
    if len(trace['gc']) != 1 or trace['gc'][0]['live_after_mb'] != 2.0 or trace['gc'][0]['num'] != 1:
        failures.append(f'parse_gctrace gc {trace}')
    if len(trace['scav']) != 1 or trace['scav'][0]['released_bytes'] != 4 * 1024 * 1024:
        failures.append(f'parse_gctrace scav {trace}')
    trace122 = parse_gctrace('scav 0 KiB work (bg), 16 KiB work (eager), 3096 KiB now, 40% util\n')
    if len(trace122['scav']) != 1 or trace122['scav'][0]['now_bytes'] != 3096 * 1024:
        failures.append(f'parse_gctrace scav 1.22 {trace122}')
    plans = parse_plans('mixed=3@60,300,900;browse=1@60')
    if plans[0]['rounds'] != 3 or plans[0]['idles'] != [60, 300, 900] or plans[1]['group'] != 'browse':
        failures.append(f'parse_plans {plans}')
    # summary math
    def fake_point(rss, go_alloc=None, go_released=None):
        return {'t': 0, 'tree': {'rss': rss, 'private': rss, 'cpu_s': 1.0, 'process_count': 1},
                'main': {'rss': rss}, 'processes': [], 'cgroup': None,
                'go': ({'heap_alloc': go_alloc, 'heap_released': go_released, 'heap_idle': 0,
                        'heap_sys': 0, 'num_gc': 1, 'goroutines': 10, 'gogc': 100}
                       if go_alloc is not None else None), 'py': None}
    record = {
        'stack': 'go', 'group': 'mixed', 'round': 1,
        'startup': {'health_ms': 100.0, 'image_search_ready_s': 2.0},
        'group_result': {'requests': 10, 'errors': 0, 'wall_s': 3.0, 'latency': {}},
        'points': {
            'baseline': fake_point(30 << 20, 5 << 20, 10 << 20),
            'after_load': fake_point(50 << 20, 20 << 20, 15 << 20),
            'idle_60s': fake_point(45 << 20, 12 << 20, 20 << 20),
            'idle_300s': fake_point(42 << 20, 12 << 20, 24 << 20),
            'idle_900s': fake_point(41 << 20, 11 << 20, 26 << 20),
            'post_gc': fake_point(40 << 20, 9 << 20, 28 << 20),
            'post_free': fake_point(38 << 20, 9 << 20, 30 << 20),
        },
        'peak': {'tree_rss': {'value': 60 << 20, 't': 1.0}},
        'diagnostics': {}, 'timeline': [],
    }
    summary = summarize_record(record)
    if summary['drop_from_peak'] != 19 << 20 or summary['steady_rss'] != 41 << 20:
        failures.append(f'summarize_record drop/steady {summary}')
    if summary['idle_growth'] != -(4 << 20):
        failures.append(f'summarize_record idle_growth {summary["idle_growth"]}')
    if summary['post_gc_go']['heap_alloc'] != 9 << 20:
        failures.append('summarize_record post_gc_go')
    doc = {
        'meta': {'generated_utc': 'test', 'origin_main': 'm', 'origin_py_final': 'p', 'head': 'h',
                 'branch': 'b', 'platform': platform.platform(), 'cpu_count': os.cpu_count(),
                 'python_version': platform.python_version(), 'capabilities': 'self-test'},
        'summary_lines': ['x'], 'records': [record], 'summaries': [summary],
        'limitations': ['l'], 'cache_audit': [], 'har_lines': [], 'unverified': [],
    }
    text = render_markdown(doc)
    if '## 3. 分轮原始结果' not in text or '41.0 MiB' not in text:
        failures.append('render_markdown')
    if failures:
        print('SELF-TEST FAILED')
        for item in failures:
            print(' -', item)
        return 1
    print('SELF-TEST OK')
    return 0


# --------------------------------------------------------------------------- snapshot mode

def run_snapshot(args) -> int:
    pid = int(args.snapshot_pid)
    if os.name != 'nt' and not Path(f'/proc/{pid}').exists() and (psutil is None or not psutil.pid_exists(pid)):
        raise SystemExit(f'pid {pid} not found')
    deadline = time.perf_counter() + args.snapshot_seconds
    samples = []
    while time.perf_counter() < deadline:
        samples.append({
            'wall': round(time.time(), 3),
            'tree': sample_tree(pid),
            'cgroup': sample_cgroup(pid),
        })
        time.sleep(args.snapshot_interval)
    doc = {
        'pid': pid,
        'platform': platform.platform(),
        'cgroup_note': ('cgroup v2/v1 memory.* + per-process smaps_rollup PSS/Private_Dirty; '
                        'use the same instant on both containers to reconcile a working-set delta, '
                        'keeping an unexplained residual instead of summing RSS'),
        'samples': samples,
        'peak': {
            'tree_rss': max((s['tree']['aggregate']['rss'] for s in samples), default=0),
            'tree_pss': max((s['tree']['aggregate'].get('pss') or 0 for s in samples), default=0),
            'cgroup_working_set': max(((s.get('cgroup') or {}).get('working_set') or 0 for s in samples),
                                      default=0),
        },
        'last': samples[-1] if samples else None,
    }
    if args.json:
        Path(args.json).parent.mkdir(parents=True, exist_ok=True)
        Path(args.json).write_text(json.dumps(doc, ensure_ascii=False, indent=2), encoding='utf-8')
    print(json.dumps(doc, ensure_ascii=False)[:20000])
    return 0


# --------------------------------------------------------------------------- main

def git_output(repo: Path, *args) -> str:
    try:
        result = subprocess.run(['git', *args], cwd=str(repo), capture_output=True, text=True, timeout=20)
        return result.stdout.strip()
    except Exception:  # noqa: BLE001
        return ''


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--repo', default=str(ROOT))
    parser.add_argument('--go-binary', default=str(ROOT / 'go' / 'javsp-go'))
    parser.add_argument('--python', default=sys.executable)
    parser.add_argument('--work-dir', default=str(ROOT / '.halfgo209-work'))
    parser.add_argument('--report', default='')
    parser.add_argument('--json', default='')
    parser.add_argument('--plans', default=DEFAULT_PLANS)
    parser.add_argument('--stacks', default='go,python')
    parser.add_argument('--seed', action='store_true', help='seed the media-library fixture via detail_gate')
    parser.add_argument('--reuse-fixture', action='store_true')
    parser.add_argument('--films', type=int, default=24)
    parser.add_argument('--films-per-round', type=int, default=8)
    parser.add_argument('--repeat-times', type=int, default=5)
    parser.add_argument('--sample-interval', type=float, default=0.5)
    parser.add_argument('--start-timeout', type=float, default=120.0)
    parser.add_argument('--ready-timeout', type=float, default=300.0)
    parser.add_argument('--keep', action='store_true')
    parser.add_argument('--pprof-dir', default='', help='save Go heap profiles (pprof) here when configured')
    parser.add_argument('--self-test', action='store_true')
    parser.add_argument('--snapshot-pid', default='')
    parser.add_argument('--snapshot-seconds', type=float, default=15.0)
    parser.add_argument('--snapshot-interval', type=float, default=1.0)
    parser.add_argument('--plan-filter', default='', help='comma separated group names to run (subset of --plans)')
    parser.add_argument('--summary-json', default='', help='optional JSON with report narrative fields')
    parser.add_argument('--render-from', default='', help='re-render Markdown from an existing JSON document')
    args = parser.parse_args(argv)

    if args.self_test:
        return self_test()
    if args.render_from:
        doc = json.loads(Path(args.render_from).read_text(encoding='utf-8'))
        if args.summary_json and Path(args.summary_json).is_file():
            narrative = json.loads(Path(args.summary_json).read_text(encoding='utf-8'))
            for key in ('summary_lines', 'limitations', 'gap_lines', 'cache_audit', 'har_lines', 'unverified', 'changes'):
                if key in narrative:
                    doc[key] = narrative[key]
        if args.report:
            Path(args.report).parent.mkdir(parents=True, exist_ok=True)
            Path(args.report).write_text(render_markdown(doc), encoding='utf-8')
        return 0
    if args.snapshot_pid:
        return run_snapshot(args)

    repo = Path(args.repo).resolve()
    work_dir = Path(args.work_dir).resolve()
    work_dir.mkdir(parents=True, exist_ok=True)
    logs_dir = work_dir / 'logs'
    logs_dir.mkdir(parents=True, exist_ok=True)
    pydiag_dir = work_dir / 'pydiag'
    pydiag_dir.mkdir(parents=True, exist_ok=True)
    (pydiag_dir / 'sitecustomize.py').write_text(PYDIAG_SITECUSTOMIZE, encoding='utf-8')

    fixture = prepare_fixture(work_dir, repo, args.python, args.films,
                              seed=args.seed, reuse=args.reuse_fixture)

    plans = parse_plans(args.plans)
    if args.plan_filter:
        allowed = {item.strip() for item in args.plan_filter.split(',') if item.strip()}
        plans = [plan for plan in plans if plan['group'] in allowed]
    stacks = [item.strip() for item in args.stacks.split(',') if item.strip()]

    cfg = argparse.Namespace(
        repo=repo, go_binary=Path(args.go_binary).resolve(), python=args.python,
        work_dir=work_dir, logs_dir=logs_dir, pydiag_dir=pydiag_dir,
        version=(repo / 'VERSION').read_text(encoding='utf-8').strip() if (repo / 'VERSION').exists() else '',
        films_per_round=args.films_per_round, repeat_times=args.repeat_times,
        sample_interval=args.sample_interval, start_timeout=args.start_timeout,
        ready_timeout=args.ready_timeout, keep=args.keep, stacks=stacks,
        pprof_dir=args.pprof_dir,
    )

    started = time.time()
    records = []
    for plan in plans:
        for round_index in range(1, plan['rounds'] + 1):
            print(f'[209] group={plan["group"]} round={round_index} stacks={",".join(stacks)}', flush=True)
            try:
                records.extend(run_round(plan, round_index, cfg, fixture))
            except Exception:  # noqa: BLE001
                traceback.print_exc()
                print(f'[209] group={plan["group"]} round={round_index} FAILED', flush=True)
    summaries = aggregate_summaries(records)

    ffmpeg, ffprobe = ensure_ffmpeg_tools()
    git_head = git_output(repo, 'rev-parse', 'HEAD')
    go_binary = Path(args.go_binary).resolve()
    meta = {
        'generated_utc': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
        'origin_main': git_output(repo, 'rev-parse', 'origin/main'),
        'origin_py_final': git_output(repo, 'rev-parse', 'origin/py-final'),
        'head': git_head,
        'branch': git_output(repo, 'rev-parse', '--abbrev-ref', 'HEAD'),
        'platform': f'{platform.system()} {platform.release()} ({platform.machine()})',
        'cpu_count': os.cpu_count(),
        'python_version': platform.python_version(),
        'go_binary': str(go_binary),
        'go_binary_sha256': file_sha256(go_binary) if go_binary.is_file() else None,
        'ffmpeg': ffmpeg, 'ffprobe': ffprobe,
        'argv': sys.argv,
        'duration_s': round(time.time() - started, 1),
        'fixture': {key: fixture.get(key) for key in ('films', 'preview_codes', 'preview_video_sha256',
                                                       'seed_seconds')},
        'capabilities': ('cgroup=yes PSS=yes' if os.name != 'nt' else
                         'cgroup=no PSS=no (Windows: Working Set + Private Bytes + Peak Working Set only)'),
        'sampling': {
            'interval_s': args.sample_interval,
            'steady': 'last explicit idle checkpoint (idle_900s when present, otherwise the last idle point)',
            'peak_sampled': 'max over samples in the load window [before_load, after_load]; 0.5 s grid, includes descendants',
            'main_peak': 'per-process lifetime high-water mark (Windows peak_wset / Linux VmHWM), includes startup',
            'drop_from_peak': 'peak_sampled - steady (same metric)',
            'idle_growth_per_min': '(last idle point - first idle point) / minutes; negative = still dropping',
            'idle_checkpoint': 'per stack: load_end + configured seconds; actual elapsed recorded in idle_elapsed_s',
            'tree': 'server root pid + recursive descendants (psutil children / /proc ppid walk); excludes PGID-only kin, reparented orphans and the desktop/browser/bridge stack (not started by this harness)',
        },
    }

    narrative = {}
    if args.summary_json and Path(args.summary_json).is_file():
        with contextlib.suppress(Exception):
            narrative = json.loads(Path(args.summary_json).read_text(encoding='utf-8'))

    cgroup_rows = []
    for summary in summaries:
        after = (next((r for r in records if r['group'] == summary['group']
                       and r['stack'] == summary['stack'] and r['round'] == summary['round']), {})
                .get('points') or {}).get('after_load') or {}
        cgroup = after.get('cgroup')
        if cgroup:
            row = {'group': summary['group'], 'round': summary['round'], 'stack': summary['stack']}
            row.update({key: cgroup.get(key) for key in ('working_set', 'anon', 'file', 'kernel', 'slab', 'sock')})
            row['pss'] = ((after.get('tree') or {}).get('pss'))
            cgroup_rows.append(row)

    doc = {
        'meta': meta,
        'fixture': fixture,
        'records': records,
        'summaries': summaries,
        'cgroup_rows': cgroup_rows,
        'summary_lines': narrative.get('summary_lines') or [],
        'limitations': narrative.get('limitations') or [],
        'gap_lines': narrative.get('gap_lines') or [],
        'cache_audit': narrative.get('cache_audit') or [],
        'har_lines': narrative.get('har_lines') or [],
        'unverified': narrative.get('unverified') or [],
        'changes': narrative.get('changes') or [],
    }
    json_path = Path(args.json) if args.json else None
    if json_path:
        json_path.parent.mkdir(parents=True, exist_ok=True)
        json_path.write_text(json.dumps(doc, ensure_ascii=False, indent=2), encoding='utf-8')
    if args.report:
        report_path = Path(args.report)
        report_path.parent.mkdir(parents=True, exist_ok=True)
        report_path.write_text(render_markdown(doc), encoding='utf-8')
    print(f'[209] runs={len(records)} duration={meta["duration_s"]}s', flush=True)
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
