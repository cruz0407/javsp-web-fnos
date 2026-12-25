#!/usr/bin/env python3
"""264 benchmark: film detail fan-out across baselines.

Reuses the deterministic 210 fixture (scripts/bench_cold_detail.py SEED_SOURCE:
real files/NFO/poster/fanart/preview/12 stills + sibling-version rows) and its
6-slot browser-pool scenario, but runs an arbitrary list of baselines against
the *same* fixture:

    current Go (8ceda28d) · previous Go (d5dcb6d4) · half-Go (3911c8dc) ·
    current Go availability TTL off · py-final

For every baseline it records, per opened film:
  * cold open / hot re-open / conditional revalidation / second-open with the
    detail version: wall time, per-route TTFB+total, request count, bytes,
    statuses and errors
  * preview/status poll loop latency / bytes
  * Go logical read accounting (/debug/readstats via JAVSP_READ_TRACE=1 +
    JAVSP_GO_DIAG_ADDR) before/after a cold and hot open
  * process memory and Go heap before/after

Usage:
  python scripts/bench_detail_264.py --baselines baselines.json \
      --work perf-work/detail --films 4 --rounds 3 --stills 12 \
      --width 1280 --height 720 --diverge 2 \
      --json out/detail-264.json --report out/detail-264.md
"""
from __future__ import annotations

import argparse
import contextlib
import http.client
import json
import os
import platform
import shutil
import socket
import statistics
import subprocess
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'scripts'))

import bench_cold_detail as bcd  # noqa: E402


def free_port() -> int:
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        return sock.getsockname()[1]


def percentile(values, p):
    if not values:
        return None
    ordered = sorted(values)
    rank = max(0, min(len(ordered) - 1, int(round((len(ordered) - 1) * p / 100))))
    return ordered[rank]


def round_or_none(value, digits=2):
    return None if value is None else round(value, digits)


def diag_get(addr: str | None, path: str):
    if not addr:
        return None
    try:
        host, port = addr.rsplit(':', 1)
        conn = http.client.HTTPConnection(host, int(port), timeout=5)
        conn.request('GET', path, headers={'Accept-Encoding': 'identity'})
        response = conn.getresponse()
        body = response.read()
        conn.close()
        if response.status != 200:
            return None
        return json.loads(body.decode('utf-8'))
    except Exception:  # noqa: BLE001 - diagnostics only
        return None


def diag_post(addr: str | None, path: str):
    if not addr:
        return None
    try:
        host, port = addr.rsplit(':', 1)
        conn = http.client.HTTPConnection(host, int(port), timeout=5)
        conn.request('POST', path)
        response = conn.getresponse()
        response.read()
        conn.close()
        return response.status
    except Exception:  # noqa: BLE001
        return None


def memory_of(pid: int) -> dict:
    out: dict[str, int | None] = {
        'rss_bytes': None, 'peak_wset_bytes': None, 'hwm_bytes': None,
        'private_bytes': None}
    with contextlib.suppress(Exception):
        import psutil  # noqa: PLC0415

        info = psutil.Process(pid).memory_info()
        out['rss_bytes'] = int(getattr(info, 'rss', 0)) or None
        out['peak_wset_bytes'] = int(getattr(info, 'peak_wset', 0)) or None
        out['private_bytes'] = int(getattr(info, 'private', 0)) or None
    with contextlib.suppress(OSError):
        for line in Path(f'/proc/{pid}/status').read_text(encoding='utf-8').splitlines():
            if line.startswith('VmHWM:'):
                out['hwm_bytes'] = int(line.split()[1]) * 1024
                break
    return out


def readstats_delta(before, after) -> dict:
    if not isinstance(before, dict) or not isinstance(after, dict):
        return {'enabled': False}
    def counters(node):
        return {'ops': int(node.get('ops', 0)), 'bytes': int(node.get('bytes', 0))}
    b_total = counters(before.get('total') or {})
    a_total = counters(after.get('total') or {})
    delta = {
        'enabled': bool(after.get('enabled')),
        'ops': a_total['ops'] - b_total['ops'],
        'bytes': a_total['bytes'] - b_total['bytes'],
        'by_category': {},
    }
    b_cats = before.get('by_category') or {}
    a_cats = after.get('by_category') or {}
    for name, node in a_cats.items():
        a = counters(node)
        b = counters(b_cats.get(name) or {})
        ops = a['ops'] - b['ops']
        bytes_ = a['bytes'] - b['bytes']
        if ops or bytes_:
            delta['by_category'][name] = {'ops': ops, 'bytes': bytes_}
    return delta


class Harness:
    def __init__(self, args, manifest):
        self.args = args
        self.manifest = manifest
        self.fixture_data = (Path(args.work) / 'fixture' / 'data').resolve()
        self.proc = None
        self.log = None
        self.port = 0
        self.diag_addr = None
        self.cookie = ''
        self.label = ''

    def start(self, case: dict):
        self.label = case['label']
        data = Path(self.args.work) / f"{self.label}-data"
        with contextlib.suppress(OSError):
            shutil.rmtree(data, ignore_errors=True)
        shutil.copytree(self.fixture_data, data)
        self.port = free_port()
        diag_port = free_port() if case['kind'] == 'go' else None
        self.diag_addr = f'127.0.0.1:{diag_port}' if diag_port else None
        repo = Path(case['repo'])
        env = {k: v for k, v in os.environ.items() if not k.startswith(('JAVSP_', 'PYTHONPATH'))}
        env.update({
            'JAVSP_WEB_DATA_DIR': str(data),
            'JAVSP_WEB_PORT': str(self.port),
            'JAVSP_WEB_HOST': '127.0.0.1',
            'JAVSP_VENDOR_DIR': str(repo / 'vendor' / 'JavSP'),
            'JAVSP_FNOS_BRIDGE_ENABLED': '0',
            'JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE': '0',
            'JAVSP_FNOS_RUN_ON_START': '0',
            'JAVSP_WEB_DOCKER': '0',
            'JAVSP_WEB_HEALTH_AUTO_PROBE': '0',
            'PYTHONUTF8': '1',
        })
        if case['kind'] == 'go' and self.diag_addr:
            env['JAVSP_READ_TRACE'] = '1'
            env['JAVSP_GO_DIAG_ADDR'] = self.diag_addr
        env.update({k: str(v) for k, v in (case.get('env') or {}).items()})
        version = case.get('version')
        if not version:
            with contextlib.suppress(OSError):
                version = (repo / 'VERSION').read_text(encoding='utf-8').strip()
        self.log = (Path(self.args.work) / f"{self.label}-server.log").open('wb')
        if case['kind'] == 'go':
            command = [
                str(case['binary']), '-data-dir', str(data),
                '-web-dir', str(repo / 'javsp_web' / 'web'),
                '-vendor-dir', str(repo / 'vendor' / 'JavSP'),
                '-novnc-dir', str(Path(self.args.work) / f'novnc-{self.label}'),
                '-version', version or '', '-no-scheduler', '-no-task-workers',
            ]
        else:
            command = [
                case.get('python') or sys.executable, '-m', 'uvicorn',
                'javsp_web.server:app', '--host', '127.0.0.1', '--port', str(self.port),
            ]
        started = time.perf_counter()
        self.proc = subprocess.Popen(command, cwd=str(repo), env=env, stdout=self.log,
                                     stderr=subprocess.STDOUT)
        if getattr(self.args, 'cores', 0):
            bcd.pin_process_to_cores(self.proc.pid, self.args.cores)
        deadline = time.monotonic() + 120
        while True:
            try:
                status, _, _ = bcd.get_json(self.port, '', '/health')
                if status == 200:
                    break
            except OSError:
                pass
            if self.proc.poll() is not None:
                raise RuntimeError(f"server exited {self.proc.returncode}: "
                                   f"{self.log.name}")
            if time.monotonic() > deadline:
                raise RuntimeError('server did not become healthy within 120s')
            time.sleep(0.05)
        self.start_ms = round((time.perf_counter() - started) * 1000, 1)
        status, self.cookie = bcd.login(self.port)
        if status != 200:
            raise RuntimeError(f'login failed: {status}')
        # Image search: Go fixture has it disabled (404); py-final starts a
        # background index build, so ask it to pause and wait briefly for the
        # state to settle before timing (same semantics for every baseline).
        image_state = None
        pause_http = None
        with contextlib.suppress(Exception):
            pause_conn = http.client.HTTPConnection('127.0.0.1', self.port, timeout=10)
            pause_conn.request('POST', '/api/image-search/pause',
                               body=json.dumps({'paused': True}).encode('utf-8'),
                               headers={'Cookie': self.cookie,
                                        'Content-Type': 'application/json'})
            pause_response = pause_conn.getresponse()
            pause_response.read()
            pause_http = pause_response.status
            pause_conn.close()
        deadline = time.monotonic() + 5.0
        while True:
            status, _, payload = bcd.get_json(self.port, self.cookie, '/api/image-search/status')
            try:
                image_state = json.loads(payload)
            except ValueError:
                image_state = {'status': status, 'raw': payload[:200].decode('utf-8', 'replace')}
            state = (image_state or {}).get('state') if isinstance(image_state, dict) else None
            if status != 200 or state in ('paused', 'ready'):
                break
            if time.monotonic() > deadline:
                break
            time.sleep(0.1)
        self.image_state = {'pause_http': pause_http, 'status': image_state}
        time.sleep(0.2)
        self.health_ms = self.start_ms
        return self

    def stop(self):
        if self.proc and self.proc.poll() is None:
            self.proc.terminate()
            try:
                self.proc.wait(timeout=8)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait(timeout=5)
        if self.log:
            self.log.close()
        self.proc = None


def poll_preview_status(port: int, cookie: str, path: str, requests: int) -> dict:
    latencies, sizes = [], set()
    statuses, errors = {}, 0
    conn = http.client.HTTPConnection('127.0.0.1', port, timeout=60)
    started = time.perf_counter()
    for _ in range(requests):
        try:
            t0 = time.perf_counter()
            conn.request('GET', path, headers={'Cookie': cookie, 'Accept': '*/*'})
            response = conn.getresponse()
            body = response.read()
            elapsed = (time.perf_counter() - t0) * 1000.0
            statuses[str(response.status)] = statuses.get(str(response.status), 0) + 1
            if response.status != 200:
                errors += 1
                continue
            latencies.append(elapsed)
            sizes.add(len(body))
        except Exception:  # noqa: BLE001
            errors += 1
            statuses['error'] = statuses.get('error', 0) + 1
            with contextlib.suppress(Exception):
                conn.close()
            conn = http.client.HTTPConnection('127.0.0.1', port, timeout=60)
    conn.close()
    wall_s = time.perf_counter() - started
    return {
        'requests': requests,
        'samples': len(latencies),
        'errors': errors,
        'statuses': statuses,
        'p50_ms': round_or_none(percentile(latencies, 50)),
        'p95_ms': round_or_none(percentile(latencies, 95)),
        'mean_ms': round_or_none(statistics.fmean(latencies)) if latencies else None,
        'max_ms': round_or_none(max(latencies)) if latencies else None,
        'rps': round(len(latencies) / wall_s, 1) if wall_s > 0 else None,
        'response_bytes': max(sizes) if sizes else None,
    }


def page_summary(page: dict) -> dict:
    routes = page['routes']
    statuses = sorted({s for r in routes.values() for s in r['status']})
    errors = 0
    requests = 0
    bytes_total = 0
    for route, payload in routes.items():
        statuses_route = payload['status']
        count = len(statuses_route)
        requests += count
        bytes_total += payload['bytes']
        if route == 'fanart':
            # routes dict merged six fanart replies into one stats block
            requests -= 1
            requests += 6
        for status in statuses_route:
            if status not in (200, 204, 304):
                errors += 1
    return {
        'wall_ms': page['wall_ms'],
        'p50_total_ms': page['all']['total'].get('p50'),
        'p95_total_ms': page['all']['total'].get('p95'),
        'max_total_ms': page['all']['total'].get('max'),
        'p50_ttfb_ms': page['all']['ttfb'].get('p50'),
        'p95_ttfb_ms': page['all']['ttfb'].get('p95'),
        'p50_queue_ms': page['all']['queue'].get('p50'),
        'requests': 12,
        'bytes': bytes_total,
        'statuses': statuses,
        'errors': errors,
        'routes': {
            route: {
                'status': payload['status'],
                'ttfb_p50': payload['ttfb'].get('p50'),
                'ttfb_p95': payload['ttfb'].get('p95'),
                'total_p50': payload['total'].get('p50'),
                'total_p95': payload['total'].get('p95'),
                'bytes': payload['bytes'],
            }
            for route, payload in routes.items()
        },
    }


def page_readstats(before, after):
    return readstats_delta(before, after)


def _pick_version(payload: dict) -> tuple[str, str]:
    """Canonical artwork version (256) with legacy updated_at fallback."""
    if isinstance(payload, dict):
        canonical = str(payload.get('artwork_version') or '').strip()
        if canonical:
            return canonical, 'artwork_version'
        legacy = str(payload.get('updated_at') or '').strip()
        if legacy:
            return legacy, 'updated_at'
    return '', 'none'


def measure_case(harness: Harness, case: dict, args) -> dict:
    harness.start(case)
    try:
        proc = harness.proc
        if proc is None:
            raise RuntimeError('server process was not started')
        port = harness.port
        diag = harness.diag_addr
        idle_mem = memory_of(proc.pid)
        idle_heap = diag_get(diag, '/debug/memstats') if diag else None
        result = {
            'label': case['label'],
            'kind': case['kind'],
            'sha': case.get('sha'),
            'env': case.get('env') or {},
            'start_ms': harness.start_ms,
            'image_state': harness.image_state,
            'idle_memory': idle_mem,
            'idle_heap': idle_heap,
            'rounds': [],
        }
        # overview list (version source for the page requests)
        list_path = '/api/tasks?view=overview&limit=12&offset=0&sort=added_at&direction=desc'
        t0 = time.perf_counter()
        status, headers, body = bcd.get_json(port, harness.cookie, list_path)
        list_elapsed = round((time.perf_counter() - t0) * 1000, 1)
        list_items = {}
        if status == 200:
            with contextlib.suppress(ValueError):
                for item in json.loads(body).get('items', []):
                    if item.get('id'):
                        list_items[item['id']] = item
        result['list'] = {'status': status, 'ms': list_elapsed, 'bytes': len(body)}
        pool = bcd.Pool(port, harness.cookie, slots=args.slots)
        films = harness.manifest['films']
        peak_mem = idle_mem
        for round_index, film in enumerate(films[:args.rounds]):
            summary = {'film': film['code'], 'round': round_index}
            list_item = list_items.get(film['id']) or {}
            list_version, version_field = _pick_version(list_item)
            summary['list_version'] = list_version
            summary['version_field'] = version_field

            # cold open
            rs0 = diag_get(diag, '/debug/readstats') if diag else None
            cpu0 = bcd.process_cpu_ms(proc.pid)
            cold, cold_results = bcd.measure_page(
                pool, film, list_version, args.slots, f'cold-{round_index}', sched='all')
            cpu1 = bcd.process_cpu_ms(proc.pid)
            rs1 = diag_get(diag, '/debug/readstats') if diag else None
            mem = memory_of(proc.pid)
            cold_summary = page_summary(cold)
            cold_summary['server_cpu_ms'] = None if cpu0 is None or cpu1 is None else round(cpu1 - cpu0, 1)
            cold_summary['readstats'] = page_readstats(rs0, rs1)
            summary['cold'] = cold_summary
            peak_mem = _max_mem(peak_mem, mem)
            detail_reply = cold_results.get('detail')
            detail_version = ''
            if detail_reply is not None and detail_reply.status == 200:
                with contextlib.suppress(ValueError):
                    detail_payload = json.loads(detail_reply.body)
                    detail_version, _ = _pick_version(detail_payload)
            summary['detail_version'] = detail_version
            summary['version_agree'] = bool(detail_version) and detail_version == list_version

            # hot re-open
            rs0 = diag_get(diag, '/debug/readstats') if diag else None
            cpu0 = bcd.process_cpu_ms(proc.pid)
            hot, hot_results = bcd.measure_page(
                pool, film, list_version, args.slots, f'hot-{round_index}', sched='all')
            cpu1 = bcd.process_cpu_ms(proc.pid)
            rs1 = diag_get(diag, '/debug/readstats') if diag else None
            hot_summary = page_summary(hot)
            hot_summary['server_cpu_ms'] = None if cpu0 is None or cpu1 is None else round(cpu1 - cpu0, 1)
            hot_summary['readstats'] = page_readstats(rs0, rs1)
            summary['hot'] = hot_summary

            # conditional revalidation of image URLs (200 vs 304)
            conditional = []
            for label, path, _ in bcd.page_requests(film, list_version):
                if label in ('detail', 'preview_status', 'playback'):
                    continue
                etag = hot_results[label].headers.get('etag', '')
                conditional.append((label, path, {'If-None-Match': etag}))
            rs0 = diag_get(diag, '/debug/readstats') if diag else None
            revalidated, wall = pool.run(conditional, slots=args.slots)
            rs1 = diag_get(diag, '/debug/readstats') if diag else None
            rev = bcd.summarize(revalidated, wall)
            rev_summary = page_summary(rev)
            rev_summary['requests'] = len(conditional)
            rev_summary['readstats'] = page_readstats(rs0, rs1)
            summary['revalidate'] = rev_summary

            # second open with the detail payload version (256/259 version flip)
            if detail_version and detail_version != list_version:
                rs0 = diag_get(diag, '/debug/readstats') if diag else None
                flipped, _ = bcd.measure_page(
                    pool, film, detail_version, args.slots, f'flip-{round_index}', sched='all')
                rs1 = diag_get(diag, '/debug/readstats') if diag else None
                flip_summary = page_summary(flipped)
                flip_summary['readstats'] = page_readstats(rs0, rs1)
                summary['second_open'] = flip_summary

            # preview/status polling loop (260/262 read path)
            status_path = f"/api/tasks/{film['id']}/preview/status"
            rs0 = diag_get(diag, '/debug/readstats') if diag else None
            poll = poll_preview_status(port, harness.cookie, status_path, args.status_polls)
            rs1 = diag_get(diag, '/debug/readstats') if diag else None
            poll['readstats'] = page_readstats(rs0, rs1)
            summary['preview_status_poll'] = poll
            result['rounds'].append(summary)

        # process memory after rounds
        result['final_memory'] = memory_of(proc.pid)
        result['peak_memory_seen'] = _max_mem(peak_mem, result['final_memory'])
        final_heap = diag_get(diag, '/debug/memstats') if diag else None
        if final_heap is not None:
            diag_post(diag, '/debug/gc')
            after_gc = diag_get(diag, '/debug/memstats') if diag else None
            result['final_heap'] = final_heap
            result['heap_after_gc'] = after_gc
        result['summary'] = aggregate(result['rounds'])
        return result
    finally:
        harness.stop()


def _max_mem(a: dict, b: dict) -> dict:
    out = {}
    for key in ('rss_bytes', 'peak_wset_bytes', 'hwm_bytes', 'private_bytes'):
        values = [v for v in (a.get(key), b.get(key)) if isinstance(v, (int, float))]
        out[key] = max(values) if values else None
    return out


def aggregate(rounds: list[dict]) -> dict:
    out = {}
    for scenario in ('cold', 'hot', 'revalidate', 'second_open'):
        entries = [r[scenario] for r in rounds if scenario in r]
        if not entries:
            out[scenario] = {'n': 0}
            continue
        walls = [e['wall_ms'] for e in entries]
        p95s = [e['p95_total_ms'] for e in entries if e.get('p95_total_ms') is not None]
        p50s = [e['p50_total_ms'] for e in entries if e.get('p50_total_ms') is not None]
        bytes_ = [e['bytes'] for e in entries]
        reads = [e.get('readstats') or {} for e in entries]
        out[scenario] = {
            'n': len(entries),
            'requests_per_open': entries[0]['requests'],
            'wall_ms': [round(w, 1) for w in walls],
            'wall_p50_ms': round_or_none(percentile(walls, 50)),
            'wall_p95_ms': round_or_none(percentile(walls, 95)),
            'route_total_p50_ms': round_or_none(statistics.median(p50s)) if p50s else None,
            'route_p95_median_ms': round_or_none(statistics.median(p95s)) if p95s else None,
            'bytes_per_open': bytes_,
            'bytes_p50': round_or_none(percentile(bytes_, 50)),
            'statuses': sorted({s for e in entries for s in e['statuses']}),
            'errors': sum(e['errors'] for e in entries),
            'read_ops': sum(int(r.get('ops', 0)) for r in reads) if reads and any(r.get('enabled') for r in reads) else None,
            'read_bytes': sum(int(r.get('bytes', 0)) for r in reads) if reads and any(r.get('enabled') for r in reads) else None,
        }
    polls = [r['preview_status_poll'] for r in rounds if 'preview_status_poll' in r]
    if polls:
        out['preview_status_poll'] = {
            'requests': polls[0]['requests'],
            'p50_ms_median': round_or_none(statistics.median([p['p50_ms'] for p in polls if p.get('p50_ms') is not None]))
            if any(p.get('p50_ms') is not None for p in polls) else None,
            'p95_ms_median': round_or_none(statistics.median([p['p95_ms'] for p in polls if p.get('p95_ms') is not None]))
            if any(p.get('p95_ms') is not None for p in polls) else None,
            'bytes': polls[0]['response_bytes'],
            'errors': sum(p['errors'] for p in polls),
            'statuses': sorted({s for p in polls for s in p['statuses']}),
            'read_ops': sum(int((p.get('readstats') or {}).get('ops', 0)) for p in polls)
            if any((p.get('readstats') or {}).get('enabled') for p in polls) else None,
        }
    versions = [r['version_agree'] for r in rounds]
    out['version_agree'] = f"{sum(1 for v in versions if v)}/{len(versions)}"
    return out


def render_markdown(document: dict) -> str:
    lines = ['# 264 detail fan-out benchmark', '']
    lines.append(f"- 机器: {document['environment']['platform']} · CPU {document['environment']['cpu_count']} 逻辑核")
    lines.append(f"- 夹具: {document['films']} 部 x {document['stills']} 静帧 {document['size'][0]}x{document['size'][1]}, "
                 f"diverge={document['diverge']}, slots={document['slots']}, rounds={document['rounds']}, "
                 f"preview/status 轮询 {document['status_polls']} 次")
    lines.append('')
    lines.append('| 指标 | ' + ' | '.join(c['label'] for c in document['cases']) + ' |')
    lines.append('| --- | ' + ' | '.join('---:' for _ in document['cases']) + ' |')
    for scenario in ('cold', 'hot', 'revalidate', 'second_open'):
        for metric, key in (('wall p50 ms', 'wall_p50_ms'), ('wall p95 ms', 'wall_p95_ms'),
                            ('总字节/次', 'bytes_p50'), ('错误数', 'errors')):
            cells = []
            for case in document['cases']:
                if 'error' in case:
                    cells.append('ERROR')
                else:
                    cells.append(str(case['summary'].get(scenario, {}).get(key, '—')))
            lines.append(f'| {scenario} {metric} | ' + ' | '.join(cells) + ' |')
    lines.append('')
    return '\n'.join(lines) + '\n'


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--baselines', type=Path, required=True)
    parser.add_argument('--work', type=Path, required=True)
    parser.add_argument('--films', type=int, default=4)
    parser.add_argument('--rounds', type=int, default=3)
    parser.add_argument('--stills', type=int, default=12)
    parser.add_argument('--width', type=int, default=1280)
    parser.add_argument('--height', type=int, default=720)
    parser.add_argument('--diverge', type=int, default=2)
    parser.add_argument('--slots', type=int, default=6)
    parser.add_argument('--status-polls', type=int, default=20)
    parser.add_argument('--json', type=Path, required=True)
    parser.add_argument('--report', type=Path, default=None)
    parser.add_argument('--reseed', action='store_true')
    parser.add_argument('--cores', type=int, default=4,
                        help='pin each measured server to the top N logical CPUs (0 = off)')
    args = parser.parse_args(argv)
    args.work.mkdir(parents=True, exist_ok=True)
    try:
        baselines = json.loads(args.baselines.read_text(encoding='utf-8'))
    except (OSError, ValueError) as exc:
        parser.error(f'cannot read --baselines: {exc}')

    manifest_path = args.work / 'fixture' / 'bench-manifest.json'
    if args.reseed or not manifest_path.is_file():
        seed_args = argparse.Namespace(
            films=args.films, stills=args.stills, width=args.width, height=args.height,
            diverge=args.diverge, work=str(args.work), reuse=False, go_binary='',
            cores=0, gomaxprocs=0, wait_index=False, side='go', slots=args.slots, report='')
        seeder = bcd.Bench(seed_args)
        manifest = seeder.seed()
    else:
        try:
            manifest = json.loads(manifest_path.read_text(encoding='utf-8'))
        except (OSError, ValueError) as exc:
            parser.error(f'cannot read fixture manifest: {exc}')
    harness = Harness(args, manifest)
    cases = []
    for case in baselines:
        try:
            cases.append(measure_case(harness, case, args))
            print(f"[264-detail] {case['label']} done", file=sys.stderr, flush=True)
        except Exception as exc:  # noqa: BLE001
            print(f"[264-detail] {case['label']} failed: {exc}", file=sys.stderr, flush=True)
            cases.append({'label': case['label'], 'kind': case['kind'], 'sha': case.get('sha'),
                          'error': f'{type(exc).__name__}: {exc}'})
    document = {
        'schema': 1,
        'item': '264',
        'generated_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
        'environment': {
            'platform': platform.platform(),
            'machine': platform.machine(),
            'cpu_count': os.cpu_count(),
            'python': sys.version.split()[0],
        },
        'films': args.films,
        'rounds': args.rounds,
        'stills': args.stills,
        'size': [args.width, args.height],
        'diverge': args.diverge,
        'slots': args.slots,
        'status_polls': args.status_polls,
        'baselines': baselines,
        'cases': cases,
        'command': ' '.join(sys.argv),
    }
    args.json.parent.mkdir(parents=True, exist_ok=True)
    args.json.write_text(json.dumps(document, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    markdown = render_markdown(document)
    if args.report:
        args.report.parent.mkdir(parents=True, exist_ok=True)
        args.report.write_text(markdown, encoding='utf-8')
    print(markdown)
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
