#!/usr/bin/env python3
"""264 benchmark: overview/library API + resources across baselines.

Reuses scripts/bench_perf_compare.py (same fixture, same client, same env) but
runs an arbitrary list of baselines in one session on the same machine/fixture:

    current Go (8ceda28d) · current Go with availability TTL disabled ·
    previous Go (d5dcb6d4) · first half-Go (3911c8dc, optional) · py-final

Per baseline and fixture size it measures:
  * cold start to /health 200 and first overview after restart (3 runs median)
  * idle + peak process memory (psutil rss/peak_wset/private; Go heap via
    JAVSP_GO_DIAG_ADDR=/debug/memstats when available)
  * hot overview limit=24, limit=1 and no-limit probes (p50/p95/mean, bytes,
    errors, req/s)
  * If-None-Match -> 304 sanity
  * 5-client concurrent limit=24 and limit=1 (p50/p95, req/s, errors)
  * optional post-TTL-expiry probe (baseline config expiry_probe_sleep)

No product code, real data, real NAS or credentials are touched.

Usage:
  python scripts/bench_perf_264.py --fixtures perf-fixtures \
      --sizes 1000 10000 --baselines baselines.json \
      --json out/overview-264.json --report out/overview-264.md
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
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'scripts'))

import bench_cold_detail as bcd  # noqa: E402
import bench_perf_compare as bpc  # noqa: E402

ROUTES = [
    ('overview_limit24', '/api/tasks?view=overview&limit=24'),
    ('overview_limit1', '/api/tasks?view=overview&limit=1'),
    ('overview_nolimit', '/api/tasks?view=overview'),
]


def percentile(values, p):
    ordered = sorted(values)
    if not ordered:
        return None
    rank = max(0, min(len(ordered) - 1, int(round((len(ordered) - 1) * p / 100))))
    return ordered[rank]


def round_or_none(value, digits=2):
    return None if value is None else round(value, digits)


def free_port() -> int:
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        return sock.getsockname()[1]


def process_memory(pid: int) -> dict:
    out: dict[str, int | None] = {
        'rss_bytes': None, 'peak_wset_bytes': None, 'hwm_bytes': None,
        'private_bytes': None}
    with contextlib.suppress(Exception):
        import psutil  # noqa: PLC0415 - local measurement helper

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


def process_cpu_seconds(pid: int):
    try:
        import psutil  # noqa: PLC0415

        times = psutil.Process(pid).cpu_times()
        return float(times.user) + float(times.system)
    except Exception:  # noqa: BLE001
        return None


def wait_cpu_quiet(pid: int, timeout: float = 15.0) -> dict:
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
            break
        delta = current - previous
        previous = current
        if delta <= 0.02:
            quiet_samples += 1
        else:
            quiet_samples = 0
        if quiet_samples >= 2:
            return {'supported': True, 'quiet': True,
                    'waited_ms': round((time.perf_counter() - started) * 1000, 1)}
    return {'supported': True, 'quiet': False,
            'waited_ms': round((time.perf_counter() - started) * 1000, 1)}


def diag_json(addr: str | None, path: str):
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


def repo_version(repo: Path) -> str:
    with contextlib.suppress(OSError):
        return (repo / 'VERSION').read_text(encoding='utf-8').strip()
    return ''


def spawn_case(case: dict, *, data_dir: Path, port: int, diag_port: int | None,
               work_dir: Path, log_path: Path, cores: int = 0):
    repo = Path(case['repo'])
    kind = case['kind']
    env_extra = dict(case.get('env') or {})
    if diag_port and kind == 'go':
        env_extra.setdefault('JAVSP_GO_DIAG_ADDR', f'127.0.0.1:{diag_port}')
    proc, handle = bpc.spawn_server(
        'go' if kind == 'go' else 'python',
        repo=repo,
        go_binary=Path(case['binary']) if kind == 'go' and case.get('binary') else None,
        python=case.get('python') or sys.executable,
        data_dir=data_dir,
        port=port,
        work_dir=work_dir,
        version=case.get('version') or repo_version(repo),
        log_path=log_path,
        env_extra=env_extra,
    )
    if cores:
        bcd.pin_process_to_cores(proc.pid, cores)
    return proc, handle


def boot_case(case: dict, fixture_data: Path, run_root: Path, work_dir: Path,
              log_path: Path, options: dict):
    data_dir = run_root / 'data'
    bpc.copy_data(fixture_data, data_dir)
    port = free_port()
    diag_port = free_port() if case['kind'] == 'go' else None
    started = time.perf_counter()
    proc, handle = spawn_case(case, data_dir=data_dir, port=port, diag_port=diag_port,
                              work_dir=work_dir, log_path=log_path,
                              cores=options.get('cores', 0))
    try:
        start_ms = bpc.wait_health(port, proc, log_path, started, options['start_timeout'])
        client = bpc.Client(port)
        login = bpc.login(client)
        if not login['ok']:
            raise RuntimeError(f"login failed: {login} log={bpc.tail_text(log_path)[-800:]}")
        pause_started = time.perf_counter()
        pause = client.request('POST', bpc.IMAGE_PAUSE_ROUTE, body={'paused': True})
        pause_ms = (time.perf_counter() - pause_started) * 1000.0
        status = client.request('GET', bpc.IMAGE_STATUS_ROUTE)
        status_payload = status.json()
        quiet = wait_cpu_quiet(proc.pid)
        time.sleep(0.15)
        info = {
            'port': port,
            'diag_port': diag_port,
            'start_ms': round(start_ms, 2),
            'login': login,
            'pause': {
                'status': pause.status,
                'ms': round(pause_ms, 2),
                'image_status': status.status,
                'state': (status_payload or {}).get('state') if isinstance(status_payload, dict) else None,
                'ready': (status_payload or {}).get('ready') if isinstance(status_payload, dict) else None,
            },
            'cpu_quiet': quiet,
            'diag_addr': f'127.0.0.1:{diag_port}' if diag_port else None,
        }
        return proc, handle, client, info
    except BaseException:
        bpc.stop_process(proc, handle)
        raise


def stop_server(proc, handle):
    bpc.stop_process(proc, handle)
    time.sleep(0.1)


def measure_route(client: bpc.Client, path: str, requests: int, warmups: int) -> dict:
    for _ in range(warmups):
        with contextlib.suppress(Exception):
            client.request('GET', path)
    latencies, sizes, etags = [], set(), set()
    statuses, errors = {}, 0
    started = time.perf_counter()
    for _ in range(requests):
        try:
            response = client.request('GET', path)
        except Exception:  # noqa: BLE001
            errors += 1
            statuses['error'] = statuses.get('error', 0) + 1
            continue
        statuses[str(response.status)] = statuses.get(str(response.status), 0) + 1
        if response.status != 200:
            errors += 1
            continue
        latencies.append(response.elapsed_ms)
        sizes.add(len(response.body))
        if response.etag:
            etags.add(response.etag)
    wall_s = time.perf_counter() - started
    return {
        'route': path,
        'requests': requests,
        'samples': len(latencies),
        'errors': errors,
        'statuses': statuses,
        'p50_ms': round_or_none(percentile(latencies, 50)),
        'p95_ms': round_or_none(percentile(latencies, 95)),
        'mean_ms': round_or_none(statistics.fmean(latencies)) if latencies else None,
        'min_ms': round_or_none(min(latencies)) if latencies else None,
        'max_ms': round_or_none(max(latencies)) if latencies else None,
        'rps': round(len(latencies) / wall_s, 1) if wall_s > 0 else None,
        'response_bytes': max(sizes) if sizes else None,
        'response_byte_variants': sorted(sizes),
        'etag_variants': len(etags),
    }


def measure_conditional(client: bpc.Client, etag: str | None, path: str, requests: int) -> dict:
    statuses = {}
    if not etag:
        return {'requests': requests, 'not_modified': 0, 'hit_rate': None, 'statuses': {},
                'skipped': 'no etag'}
    for _ in range(requests):
        try:
            response = client.request('GET', path, headers={'If-None-Match': etag})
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


def measure_concurrent(port: int, cookie: str | None, path: str, clients: int,
                       per_client: int) -> dict:
    import threading  # noqa: PLC0415

    results = [[] for _ in range(clients)]
    errors = [0] * clients
    statuses = {}
    barrier = threading.Barrier(clients)

    def worker(index):
        client = bpc.Client(port, cookie=cookie)
        try:
            barrier.wait(timeout=30)
            for _ in range(per_client):
                try:
                    response = client.request('GET', path)
                    status = str(response.status)
                    if response.status == 200:
                        results[index].append(response.elapsed_ms)
                    else:
                        errors[index] += 1
                except Exception:  # noqa: BLE001
                    errors[index] += 1
                    status = 'error'
                statuses[status] = statuses.get(status, 0) + 1
        except threading.BrokenBarrierError:
            errors[index] += per_client
        finally:
            client.close()

    threads = [threading.Thread(target=worker, args=(index,), daemon=True)
               for index in range(clients)]
    started = time.perf_counter()
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join()
    elapsed_ms = (time.perf_counter() - started) * 1000.0
    samples = [ms for row in results for ms in row]
    return {
        'route': path,
        'clients': clients,
        'per_client_requests': per_client,
        'requests': clients * per_client,
        'samples': len(samples),
        'errors': sum(errors),
        'statuses': statuses,
        'duration_ms': round(elapsed_ms, 1),
        'rps': round(len(samples) / (elapsed_ms / 1000.0), 1) if elapsed_ms > 0 else None,
        'p50_ms': round_or_none(percentile(samples, 50)),
        'p95_ms': round_or_none(percentile(samples, 95)),
        'max_ms': round_or_none(max(samples)) if samples else None,
    }


def cold_run(case: dict, size: int, index: int, fixture_data: Path, work_dir: Path,
             logs_dir: Path, options: dict) -> dict:
    run_root = work_dir / f"{case['label']}-{size}-cold-{index}"
    log_path = logs_dir / f"{case['label']}-{size}-cold-{index}.log"
    try:
        proc, handle, client, info = boot_case(case, fixture_data, run_root, work_dir,
                                               log_path, options)
        try:
            response = client.request('GET', ROUTES[0][1])
            return {
                'start_ms': info['start_ms'],
                'login': info['login'],
                'pause': info['pause'],
                'cpu_quiet': info['cpu_quiet'],
                'overview_ms': round(response.elapsed_ms, 2),
                'overview_status': response.status,
                'overview_bytes': len(response.body),
                'etag': response.etag,
            }
        finally:
            client.close()
            stop_server(proc, handle)
    finally:
        if not options['keep_work']:
            shutil.rmtree(run_root, ignore_errors=True)


def summarize_cold(runs: list[dict], key: str) -> dict:
    values = [run[key] for run in runs if isinstance(run.get(key), (int, float))]
    return {
        'runs_ms': values,
        'median_ms': round_or_none(statistics.median(values)) if values else None,
        'min_ms': round(min(values), 2) if values else None,
        'max_ms': round(max(values), 2) if values else None,
        'p95_ms': round_or_none(percentile(values, 95)) if values else None,
    }


def main_run(case: dict, size: int, fixture_data: Path, work_dir: Path, logs_dir: Path,
             options: dict) -> dict:
    run_root = work_dir / f"{case['label']}-{size}-main"
    log_path = logs_dir / f"{case['label']}-{size}-main.log"
    try:
        proc, handle, client, info = boot_case(case, fixture_data, run_root, work_dir,
                                               log_path, options)
        try:
            idle_mem = process_memory(proc.pid)
            idle_heap = diag_json(info.get('diag_addr'), '/debug/memstats') if info.get('diag_addr') else None
            cold_response = client.request('GET', ROUTES[0][1])
            cold_info = {
                'ms': round(cold_response.elapsed_ms, 2),
                'status': cold_response.status,
                'bytes': len(cold_response.body),
                'etag': cold_response.etag,
            }
            etag = cold_response.etag
            probes = {}
            for name, path in ROUTES:
                requests = options['hot_requests'] if name == 'overview_limit24' else options['probe_requests']
                probes[name] = measure_route(client, path, requests, options['warmups'])
            conditional = measure_conditional(
                client, etag, ROUTES[0][1], options['conditional_requests'])
            concurrent = measure_concurrent(
                info['port'], client.cookie, ROUTES[0][1],
                options['clients'], options['per_client_requests'])
            concurrent_limit1 = measure_concurrent(
                info['port'], client.cookie, ROUTES[1][1],
                options['clients'], options['probe_per_client'])
            expiry = None
            sleep_s = float(case.get('expiry_probe_sleep') or 0)
            if sleep_s > 0:
                time.sleep(sleep_s)
                samples = []
                for _ in range(3):
                    resp = client.request('GET', ROUTES[0][1])
                    samples.append({'ms': round(resp.elapsed_ms, 2), 'status': resp.status,
                                    'bytes': len(resp.body)})
                expiry = {'sleep_s': sleep_s, 'samples': samples}
            peak_mem = process_memory(proc.pid)
            peak_heap = diag_json(info.get('diag_addr'), '/debug/memstats') if info.get('diag_addr') else None
            if peak_heap is not None:
                with contextlib.suppress(Exception):
                    bpc_client = http.client.HTTPConnection('127.0.0.1', info['diag_port'], timeout=5)
                    bpc_client.request('POST', '/debug/gc')
                    bpc_client.getresponse().read()
                    bpc_client.close()
                    # heap_after_gc reflects live objects after a diagnostic GC
                    after_gc = diag_json(info.get('diag_addr'), '/debug/memstats')
                    if isinstance(after_gc, dict):
                        peak_heap['heap_alloc_after_gc'] = after_gc.get('heap_alloc')
            return {
                'start_ms': info['start_ms'],
                'login': info['login'],
                'pause': info['pause'],
                'cpu_quiet': info['cpu_quiet'],
                'idle_memory': idle_mem,
                'idle_heap': idle_heap,
                'cold_overview': cold_info,
                'probes': probes,
                'conditional': conditional,
                'concurrent': concurrent,
                'concurrent_limit1': concurrent_limit1,
                'expiry_probe': expiry,
                'peak_memory': peak_mem,
                'peak_heap': peak_heap,
                'log': str(log_path),
            }
        finally:
            client.close()
            stop_server(proc, handle)
    finally:
        if not options['keep_work']:
            shutil.rmtree(run_root, ignore_errors=True)


def measure_case(case: dict, size: int, fixture_data: Path, work_dir: Path,
                 logs_dir: Path, options: dict) -> dict:
    cold_runs = []
    for index in range(options['cold_runs']):
        cold_runs.append(cold_run(case, size, index, fixture_data, work_dir, logs_dir, options))
        print(f"[264] {case['label']} size={size} cold {index + 1}/{options['cold_runs']} done",
              file=sys.stderr, flush=True)
    main = main_run(case, size, fixture_data, work_dir, logs_dir, options)
    print(f"[264] {case['label']} size={size} main done", file=sys.stderr, flush=True)
    return {
        'label': case['label'],
        'kind': case['kind'],
        'sha': case.get('sha'),
        'repo': case['repo'],
        'binary': case.get('binary'),
        'env': case.get('env') or {},
        'cold_start': summarize_cold(cold_runs, 'start_ms'),
        'cold_overview': summarize_cold(cold_runs, 'overview_ms'),
        'cold_runs': cold_runs,
        'main': main,
    }


def render_markdown(document: dict) -> str:
    lines = ['# 264 overview benchmark', '']
    env = document['environment']
    lines.append(f"- 机器: {env['platform']} · CPU {env['cpu_count']} 逻辑核 · "
                 f"Python {env['python']} · SQLite {env['sqlite']}")
    lines.append(f"- 夹具: `{document['fixture_root']}` · 热请求 {document['method']['hot_requests']} 次"
                 f"（limit=24）、探针 {document['method']['probe_requests']} 次（limit=1 / 无 limit）、"
                 f"并发 {document['method']['clients']}×{document['method']['per_client_requests']}；"
                 f"冷启动 {document['method']['cold_runs']} 次取中位")
    lines.append('')
    for size, entry in document['results'].items():
        lines.append(f'## 规模 {size} 部（顺序: {", ".join(entry["order"])}）')
        lines.append('')
        lines.append('| 指标 | ' + ' | '.join(c['label'] for c in entry['cases']) + ' |')
        lines.append('| --- | ' + ' | '.join('---:' for _ in entry['cases']) + ' |')

        def row(label, getter, cases=entry['cases']):
            cells = []
            for case in cases:
                if 'error' in case:
                    cells.append('ERROR')
                else:
                    with contextlib.suppress(Exception):
                        value = getter(case)
                        cells.append('' if value is None else str(value))
                        continue
                    cells.append('—')
            lines.append(f'| {label} | ' + ' | '.join(cells) + ' |')

        row('冷启动 /health 中位 ms', lambda c: c['cold_start']['median_ms'])
        row('冷 overview 首请求中位 ms', lambda c: c['cold_overview']['median_ms'])
        row('空闲 RSS MiB', lambda c: round((c['main']['idle_memory']['rss_bytes'] or 0) / 1048576, 1))
        row('峰值 RSS/HWM MiB', lambda c: round(((c['main']['peak_memory'].get('hwm_bytes') or c['main']['peak_memory'].get('peak_wset_bytes')) or 0) / 1048576, 1))
        row('Go heap_alloc MiB', lambda c: round((c['main']['idle_heap'] or {}).get('heap_alloc', 0) / 1048576, 1)
            if c['main'].get('idle_heap') else '—')
        row('冷启动后首 overview ms', lambda c: c['main']['cold_overview']['ms'])
        for name, _ in ROUTES:
            row(f'{name} p50 ms', lambda c, n=name: c['main']['probes'][n]['p50_ms'])
            row(f'{name} p95 ms', lambda c, n=name: c['main']['probes'][n]['p95_ms'])
            row(f'{name} bytes', lambda c, n=name: c['main']['probes'][n]['response_bytes'])
            row(f'{name} errors', lambda c, n=name: c['main']['probes'][n]['errors'])
        row('304 命中率', lambda c: c['main']['conditional']['hit_rate'])
        row(f'{document["method"]["clients"]} 并发 limit=24 p95 ms',
            lambda c: c['main']['concurrent']['p95_ms'])
        row(f'{document["method"]["clients"]} 并发 limit=24 req/s',
            lambda c: c['main']['concurrent']['rps'])
        row(f'{document["method"]["clients"]} 并发 limit=1 p95 ms',
            lambda c: c['main']['concurrent_limit1']['p95_ms'])
        row('过期探测首请求 ms', lambda c: (c['main'].get('expiry_probe') or {}).get('samples', [{}])[0].get('ms'))
        lines.append('')
    return '\n'.join(lines) + '\n'


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--fixtures', type=Path, required=True)
    parser.add_argument('--baselines', type=Path, required=True)
    parser.add_argument('--sizes', type=int, nargs='+', required=True)
    parser.add_argument('--work-dir', type=Path, default=None)
    parser.add_argument('--json', type=Path, required=True)
    parser.add_argument('--report', type=Path, default=None)
    parser.add_argument('--cold-runs', type=int, default=3)
    parser.add_argument('--hot-requests', type=int, default=200)
    parser.add_argument('--probe-requests', type=int, default=100)
    parser.add_argument('--conditional-requests', type=int, default=20)
    parser.add_argument('--warmups', type=int, default=5)
    parser.add_argument('--clients', type=int, default=5)
    parser.add_argument('--per-client-requests', type=int, default=40)
    parser.add_argument('--probe-per-client', type=int, default=20)
    parser.add_argument('--start-timeout', type=float, default=120.0)
    parser.add_argument('--keep-work', action='store_true')
    parser.add_argument('--cores', type=int, default=4,
                        help='pin each measured server to the top N logical CPUs (0 = off)')
    parser.add_argument('--no-prewarm', dest='prewarm', action='store_false', default=True,
                        help='skip the untimed per-baseline launch before measuring')
    args = parser.parse_args(argv)

    fixtures = args.fixtures.resolve()
    manifest, selected = bpc.load_fixtures(fixtures, args.sizes)
    try:
        baselines = json.loads(args.baselines.read_text(encoding='utf-8'))
    except (OSError, ValueError) as exc:
        parser.error(f'cannot read --baselines: {exc}')
    import tempfile  # noqa: PLC0415 - only used for the default work directory

    work_dir = (args.work_dir or Path(tempfile.gettempdir()) / 'javsp-bench-264').resolve()
    work_dir.mkdir(parents=True, exist_ok=True)
    logs_dir = work_dir / 'logs'
    logs_dir.mkdir(parents=True, exist_ok=True)
    options = {
        'cold_runs': args.cold_runs,
        'hot_requests': args.hot_requests,
        'probe_requests': args.probe_requests,
        'conditional_requests': args.conditional_requests,
        'warmups': args.warmups,
        'clients': args.clients,
        'per_client_requests': args.per_client_requests,
        'probe_per_client': args.probe_per_client,
        'start_timeout': args.start_timeout,
        'keep_work': args.keep_work,
        'cores': args.cores,
    }
    if args.prewarm:
        # Warm the OS/binary/page cache once per baseline so the first measured
        # cold run is not penalised by first-ever execution (Defender, disk).
        smallest = Path(selected[str(min(args.sizes))]['data_path'])
        for case in baselines:
            run_root = work_dir / f"prewarm-{case['label']}"
            log_path = logs_dir / f"prewarm-{case['label']}.log"
            try:
                proc, handle, client, _ = boot_case(case, smallest, run_root, work_dir,
                                                    log_path, options)
                client.close()
                stop_server(proc, handle)
            except Exception as exc:  # noqa: BLE001
                print(f"[264] prewarm {case['label']} failed: {exc}", file=sys.stderr, flush=True)
            finally:
                if not options['keep_work']:
                    shutil.rmtree(run_root, ignore_errors=True)
    results = {}
    for size_index, size in enumerate(args.sizes):
        fixture_data = Path(selected[str(size)]['data_path'])
        cases = list(baselines)
        if size_index % 2 == 1:
            cases.reverse()
        entry = {'order': [c['label'] for c in cases], 'fixture': selected[str(size)], 'cases': []}
        for case in cases:
            try:
                entry['cases'].append(measure_case(case, size, fixture_data, work_dir,
                                                   logs_dir, options))
            except Exception as exc:  # noqa: BLE001
                print(f"[264] {case['label']} size={size} failed: {exc}", file=sys.stderr, flush=True)
                entry['cases'].append({'label': case['label'], 'kind': case['kind'],
                                       'sha': case.get('sha'), 'error': f'{type(exc).__name__}: {exc}'})
        results[str(size)] = entry
    document = {
        'schema': 1,
        'item': '264',
        'generated_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
        'environment': {
            'platform': platform.platform(),
            'machine': platform.machine(),
            'processor': platform.processor(),
            'cpu_count': os.cpu_count(),
            'python': sys.version.split()[0],
            'sqlite': __import__('sqlite3').sqlite_version,
        },
        'fixture_root': str(fixtures),
        'fixture_manifest': manifest,
        'method': {
            **options,
            'routes': [{'name': n, 'path': p} for n, p in ROUTES],
            'baselines': baselines,
            'notes': [
                '每条基线启动时使用同一夹具 data 的全新副本；媒体目录共享只读。',
                '冷启动/冷 overview：3 次独立新进程，login 后暂停图搜（一次 POST，不轮询），等待 CPU 静默 0.25s×2 后测首个 overview。',
                '热探针：单条 keep-alive 连接、同一 admin cookie、Accept-Encoding: identity；先 warmup 再计时。',
                '并发：独立连接，屏障同时起跑。',
                '资源：psutil rss / peak_wset(Win)/private；Go 额外通过 JAVSP_GO_DIAG_ADDR 读取 /debug/memstats。',
                'Windows 无 /proc、无 cgroup、无 PSS；跨平台绝对值不可直接比较，仅同机基线间比较。',
            ],
        },
        'results': results,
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
