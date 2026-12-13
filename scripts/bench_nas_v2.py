"""Repeatable route-A benchmark for the NAS v2 plan (303 / 1k / 10k films).

One overview request is split into measured phases: SQLite catalog decode,
per-file availability checks, page build, JSON+ETag serialization, ASGI
transport and (optional) headless browser render. Baseline and candidate code
roots run in separate processes in randomized alternating order against one
frozen synthetic fixture. No production data, NAS write path or external
network is touched.

    python scripts/bench_nas_v2.py --make-fixtures .bench-fixtures --sizes 303 1000 10000
    python scripts/bench_nas_v2.py --orchestrate \\
        --baseline-root ../javsp-baseline --candidate-root . \\
        --fixtures .bench-fixtures --sizes 303 1000 10000 --rounds 2 \\
        --output-dir docs/superpowers/reports/2026-12-13-nas-v2/A
    python scripts/bench_nas_v2.py --compare baseline.json candidate.json

The child and serve modes are internal. Set PLAYWRIGHT_MODULE to a Playwright
package path when frontend/node_modules is not installed; without it the
browser phase is reported as not measured.
"""
from __future__ import annotations

import argparse
import collections
import hashlib
import json
import math
import os
from pathlib import Path
import platform
import random
import shutil
import socket
import statistics
import subprocess
import sys
import tempfile
import threading
import time
from urllib.request import urlopen

ROOT = Path(__file__).resolve().parents[1]
SCRIPTS = ROOT / 'scripts'
DEFAULT_SIZES = [303, 1000, 10000]
DEFAULT_ITERATIONS = 30
WARMUP = 5
VIEW_ROUTE = '/api/tasks?view=overview&limit=24'


# --------------------------------------------------------------------------- pure helpers

def percentile(values, p):
    """Nearest-rank percentile: the smallest value covering p% of samples."""
    ordered = sorted(values)
    if not ordered:
        return 0.0
    rank = max(0, min(len(ordered) - 1, math.ceil(p / 100 * len(ordered)) - 1))
    return ordered[rank]


def fixture_manifest(media_root):
    """SHA256 over sorted relative paths, sizes and file bytes of a fixture tree."""
    root = Path(media_root)
    digest = hashlib.sha256()
    files = sorted(path for path in root.rglob('*') if path.is_file())
    for path in files:
        rel = path.relative_to(root).as_posix()
        content = path.read_bytes()
        digest.update(rel.encode('utf-8'))
        digest.update(b'\0')
        digest.update(str(len(content)).encode('ascii'))
        digest.update(b'\0')
        digest.update(hashlib.sha256(content).digest())
    return digest.hexdigest()


def shared_input_sha256(code_revision, fixture_sha256, script_sha256):
    digest = hashlib.sha256()
    for value in (code_revision, fixture_sha256, script_sha256):
        digest.update(str(value).encode('utf-8'))
        digest.update(b'\0')
    return digest.hexdigest()


def alternating_orders(rounds, seed):
    """Random role order per round; when two rounds tie, force the other order."""
    rng = random.Random(seed)
    orders = []
    for _ in range(max(1, rounds)):
        order = ['baseline', 'candidate']
        rng.shuffle(order)
        orders.append(order)
    if len(orders) > 1 and len({tuple(order) for order in orders}) == 1:
        orders[-1] = list(reversed(orders[-1]))
    return orders


def file_sha256(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def git_state(code_root):
    def run(*args):
        return subprocess.run(['git', *args], capture_output=True, text=True, cwd=code_root).stdout.strip()
    return {'revision': run('rev-parse', 'HEAD'),
            'branch': run('rev-parse', '--abbrev-ref', 'HEAD'),
            'dirty': bool(run('status', '--porcelain', '--untracked-files=no'))}


def _library(code_root):
    """Import the existing fixture builder, then put the measured code root first."""
    if str(SCRIPTS) not in sys.path:
        sys.path.insert(0, str(SCRIPTS))
    import benchmark_library as builder  # noqa: PLC0415 - deliberate late import
    builder.ROOT = Path(code_root).resolve()
    sys.path.insert(0, str(builder.ROOT))
    return builder


def _free_port():
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        return sock.getsockname()[1]


def _load_snapshot():
    try:
        import psutil
        return {'cpu_percent': round(psutil.cpu_percent(interval=0.25), 1),
                'memory_percent': round(psutil.virtual_memory().percent, 1),
                'processes': len(psutil.pids())}
    except ImportError:
        return {'cpu_percent': None, 'memory_percent': None, 'processes': None}


def environment(code_root):
    try:
        import psutil
        memory_total = psutil.virtual_memory().total
    except ImportError:
        memory_total = None
    return {
        'python': platform.python_version(), 'platform': platform.platform(),
        'sqlite': __import__('sqlite3').sqlite_version,
        'cpu_count': os.cpu_count(), 'cpu': platform.processor() or platform.machine(),
        'memory_total_bytes': memory_total,
        'code_root': str(Path(code_root).resolve()),
        'git': git_state(code_root),
        'script_sha256': file_sha256(Path(__file__).resolve()),
        'bench_python_flags': sys.flags.__str__(),
    }


# --------------------------------------------------------------------------- measurement

class Phase:
    def __init__(self, name, call, iterations, stats=None, payload_bytes=None, warmup=WARMUP):
        self.name = name
        self.call = call
        self.iterations = iterations
        self.stats = stats
        self.payload_bytes = payload_bytes
        self.warmup = warmup

    def run(self):
        for _ in range(self.warmup):
            self.call()
        walls, cpus, rss = [], [], []
        counts = collections.Counter()
        cache = collections.Counter()
        process = None
        try:
            import psutil
            process = psutil.Process()
        except ImportError:
            pass
        import benchmark_library as builder  # noqa: PLC0415 - same process, same counters
        global_counter = builder._counts
        counting = builder
        for _ in range(self.iterations):
            global_counter.clear()
            before = self.stats() if self.stats else None
            rss_before = process.memory_info().rss if process is not None else 0
            start_wall = time.perf_counter()
            start_cpu = _cpu_seconds(process)
            counting._counting = True
            try:
                self.call()
            finally:
                counting._counting = False
            cpus.append((_cpu_seconds(process) - start_cpu) * 1000)
            walls.append((time.perf_counter() - start_wall) * 1000)
            rss.append(process.memory_info().rss - rss_before if process is not None else 0)
            counts.update(global_counter)
            if self.stats and before is not None:
                after = self.stats()
                cache.update({key: after.get(key, 0) - before.get(key, 0) for key in after})
        walls_sorted = sorted(walls)
        result = {
            'iterations': self.iterations,
            'p50_ms': round(percentile(walls, 50), 2),
            'p95_ms': round(percentile(walls, 95), 2),
            'min_ms': round(walls_sorted[0], 2),
            'max_ms': round(walls_sorted[-1], 2),
            'cpu_seconds_total': round(sum(cpus) / 1000, 4),
            'cpu_median_ms': round(statistics.median(cpus), 2),
            'rss_median_kb': round(statistics.median(rss) / 1024, 1) if rss else None,
            'rss_peak_kb': round(max(rss) / 1024, 1) if rss else None,
            'sql_per_call': round(counts['sql'] / self.iterations, 2),
            'sql_executemany_per_call': round(counts['sql_many'] / self.iterations, 2),
            'path_stat_per_call': round(counts['stat'] / self.iterations, 2),
            'os_stat_per_call': round(counts['os.stat'] / self.iterations, 2),
            'scandir_per_call': round(counts['scandir'] / self.iterations, 2),
            'open_per_call': round(counts['open'] / self.iterations, 2),
        }
        result.update({key: round(value / self.iterations, 2) for key, value in cache.items()})
        if self.payload_bytes is not None:
            result['bytes'] = self.payload_bytes
        return result


def _cpu_seconds(process):
    if process is not None:
        times = process.cpu_times()
        return times.user + times.system
    return time.process_time()


class LockWatch:
    """Count and time acquisitions of the library collection lock."""

    def __init__(self, lock):
        self._lock = lock
        self.stats = {'acquires': 0, 'waits': 0, 'wait_ms': 0.0}

    def __enter__(self):
        start = time.perf_counter()
        self._lock.acquire()
        waited = (time.perf_counter() - start) * 1000
        self.stats['acquires'] += 1
        if waited >= 0.5:
            self.stats['waits'] += 1
            self.stats['wait_ms'] += waited
        return self

    def __exit__(self, *exc):
        self._lock.release()
        return False


def _prepare(size, iterations, code_root, fixtures, browser):
    builder = _library(code_root)
    load_start = _load_snapshot()
    fixture = builder.build(size, fixtures=fixtures)
    folder = Path(fixture['folder'])
    frozen_db = Path(fixtures) / f'size-{size}' / 'data' / 'tasks.db'
    db_sha = None
    if frozen_db.is_file():
        db_sha = file_sha256(frozen_db)
        shutil.copy2(frozen_db, folder / 'data' / 'tasks.db')
        if file_sha256(folder / 'data' / 'tasks.db') != db_sha:
            raise RuntimeError('frozen database copy changed bytes')
    return builder, fixture, folder, frozen_db, db_sha, load_start


def measure(size, iterations, clients, code_root, fixtures, browser):
    builder, fixture, folder, frozen_db, db_sha, load_start = _prepare(
        size, iterations, code_root, fixtures, browser)
    from javsp_web import library, media, task_store
    from types import SimpleNamespace
    import importlib
    bridge_manager = importlib.import_module('javsp_web.fnos_bridge.manager')

    media_root = Path(fixture['media_root'])
    libraries = fixture['libraries']
    builder._install_counters()
    builder._install_sql_counter(task_store)
    rows = collections.defaultdict(list)
    report = {}
    try:
        with _bridge_roots(bridge_manager, media_root):
            media.clear_catalog_cache()
            library.overview_page(24, 0, libraries)  # warm media + collection caches

            catalog_items = None

            def catalog_once():
                nonlocal catalog_items
                catalog_items = task_store.catalog()
                return catalog_items

            catalog_phase = Phase('db_catalog', catalog_once, iterations)
            rows['db_catalog'].append(catalog_phase.run())

            catalog_once()
            file_paths = [item.get('_video_paths') or [] for item in catalog_items['items']]
            rows['file_checks'].append(Phase(
                'file_checks', lambda: library._missing_films(catalog_items['items'], file_paths),
                iterations).run())

            rows['page_build_hot'].append(Phase(
                'page_build_hot', lambda: library.overview_page(24, 0, libraries), iterations).run())

            small = max(3, iterations // 10)
            rows['page_build_cold'].append(Phase(
                'page_build_cold', _cold(library, libraries), small, warmup=1).run())

            page = library.overview_page(24, 0, libraries)
            payload = json.dumps(page, ensure_ascii=False, separators=(',', ':')).encode('utf-8')
            rows['serialize'].append(Phase('serialize', lambda: json.dumps(
                page, ensure_ascii=False, separators=(',', ':')).encode('utf-8'),
                iterations, payload_bytes=len(payload)).run())

            def etag_payload():
                body = json.dumps(page, ensure_ascii=False, separators=(',', ':')).encode('utf-8')
                return 'W/"' + hashlib.sha256(body).hexdigest() + '"'

            rows['etag_sha256'].append(Phase('etag_sha256', etag_payload, iterations).run())

            with _bridge_roots(bridge_manager, media_root):
                api = _api(size, iterations, libraries, media)
            report['api'] = api

            watch_stats = {}
            with _bridge_roots(bridge_manager, media_root):
                concurrency, watch_stats = _concurrency(library, libraries, clients)
            report['concurrency'] = concurrency
            report['lock'] = watch_stats

            if browser:
                report['browser'] = _browser(size, fixtures, code_root)
            else:
                report['browser'] = {'measured': False, 'reason': '--browser not requested'}

        db_path = folder / 'data' / 'tasks.db'
        report.update({
            'size': {'films': size,
                     'records': len(fixture['summaries']) + len(fixture['summaries']) // 50 + 1,
                     'remote_items': len(fixture['remotes']),
                     'db_bytes': db_path.stat().st_size if db_path.is_file() else None,
                     'media_bytes': sum(path.stat().st_size for path in media_root.rglob('*') if path.is_file())},
            'fixture': {
                'media_root_name': f'media-{size}',
                'manifest_sha256': fixture_manifest(media_root),
                'db_sha256': db_sha,
                'frozen_db_present': db_sha is not None,
            },
            'phases': {name: values[0] for name, values in rows.items()},
            'load': {'start': load_start, 'end': _load_snapshot()},
            'stat_delay_ms': 0.0,
        })
    finally:
        fixture['fake'].stop()
        shutil.rmtree(folder, ignore_errors=True)
    return report


class _bridge_roots:
    """Pin media roots for the availability check without touching real settings."""

    def __init__(self, manager, media_root):
        self.manager = manager
        self.media_root = media_root

    def __enter__(self):
        from types import SimpleNamespace
        from unittest.mock import patch
        self._patch = patch.object(self.manager.manager, 'settings',
                                   return_value=SimpleNamespace(media_dirs=[str(self.media_root)]))
        self._patch.start()
        return self

    def __exit__(self, *exc):
        self._patch.stop()
        return False


def _cold(library, libraries):
    def call():
        clear = getattr(library, 'clear_collection_cache', None)
        if clear:
            clear()
        return library.overview_page(24, 0, libraries)
    return call


def _api(size, iterations, libraries, media):
    from unittest.mock import patch
    with patch('threading.Thread.start'):
        from javsp_web import server as web
    web.app.dependency_overrides[web.current_user] = lambda: {'username': 'bench', 'role': 'admin'}
    from fastapi.testclient import TestClient
    client = TestClient(web.app)
    hot = max(30, iterations)
    api = {'scenarios': {}, 'decoded_bytes': 0}
    try:
        media.clear_catalog_cache()
        started = time.perf_counter()
        first = client.get(VIEW_ROUTE)
        first.raise_for_status()
        api['first_request_ms'] = round((time.perf_counter() - started) * 1000, 2)
        api['decoded_bytes'] = len(first.content)
        etag = first.headers['etag']
        api['scenarios']['cold_first'] = {'requests': 1, 'p50_ms': api['first_request_ms'],
                                          'p95_ms': api['first_request_ms'], 'bytes': len(first.content)}
        api['scenarios']['hot_full'] = Phase('hot_full', lambda: client.get(VIEW_ROUTE), hot).run()
        api['scenarios']['hot_304'] = Phase(
            'hot_304', lambda: client.get(VIEW_ROUTE, headers={'If-None-Match': etag}), hot).run()
        full = client.get(VIEW_ROUTE)
        conditional = client.get(VIEW_ROUTE, headers={'If-None-Match': etag})
        api['scenarios']['hot_full']['bytes'] = len(full.content)
        api['scenarios']['hot_304']['bytes'] = len(conditional.content)
        api['scenarios']['hot_full']['status'] = full.status_code
        api['scenarios']['hot_304']['status'] = conditional.status_code
        api['http_requests_per_hot_call'] = 1
    finally:
        client.close()
        web.app.dependency_overrides.clear()
    return api


def _concurrency(library, libraries, clients, seconds=2.0):
    stats = {}
    lock = getattr(library, '_COLLECTION_LOCK', None)
    watch = LockWatch(lock) if lock is not None else None
    if watch is not None:
        library._COLLECTION_LOCK = watch
    results = {}
    try:
        for workers in clients:
            threads, samples = [], []
            for index in range(workers):
                thread = threading.Thread(target=_hammer, args=(library, libraries, samples, index, seconds),
                                          daemon=True)
                threads.append(thread)
                thread.start()
            for thread in threads:
                thread.join()
            results[f'clients_{workers}'] = {
                'requests': len(samples),
                'p50_ms': round(percentile(samples, 50), 2),
                'p95_ms': round(percentile(samples, 95), 2),
                'max_ms': round(max(samples), 2),
            }
            if watch is not None:
                stats[f'clients_{workers}'] = dict(watch.stats)
                watch.stats.update({'acquires': 0, 'waits': 0, 'wait_ms': 0.0})
    finally:
        if watch is not None:
            library._COLLECTION_LOCK = lock
    return results, stats


def _hammer(library, libraries, samples, index, seconds):
    deadline = time.perf_counter() + seconds
    while time.perf_counter() < deadline:
        start = time.perf_counter()
        library.overview_page(24, (index * 24) % 240, libraries)
        samples.append((time.perf_counter() - start) * 1000)


# --------------------------------------------------------------------------- browser

def _playwright_module(code_root):
    candidates = []
    env = os.environ.get('PLAYWRIGHT_MODULE')
    if env:
        candidates.append(Path(env))
    candidates.extend([Path(code_root) / 'frontend' / 'node_modules' / 'playwright',
                       ROOT / 'frontend' / 'node_modules' / 'playwright'])
    for candidate in candidates:
        if (candidate / 'package.json').is_file():
            return str(candidate.resolve())
    return None


BROWSER_SCRIPT = r"""
const { chromium } = require(process.env.PLAYWRIGHT_MODULE);
(async () => {
  const runs = Number(process.env.BENCH_RUNS || 5);
  const url = process.env.BENCH_URL;
  const out = [];
  const browser = await chromium.launch();
  try {
    for (let i = 0; i < runs; i++) {
      const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
      const page = await context.newPage();
      const errors = [];
      page.on('pageerror', error => errors.push(String(error)));
      await page.goto(url, { waitUntil: 'load', timeout: 60000 });
      await page.waitForSelector('.masonry .poster-card', { state: 'attached', timeout: 60000 });
      const firstCard = await page.evaluate(() => performance.now());
      await page.evaluate(() => new Promise(resolve => requestAnimationFrame(
        () => requestAnimationFrame(() => resolve()))));
      const settled = await page.evaluate(() => performance.now());
      const resources = await page.evaluate(() => performance.getEntriesByType('resource')
        .filter(entry => /\/api\/tasks\?view=overview|app\.js|app\.css/.test(entry.name))
        .map(entry => ({ name: entry.name, transferSize: entry.transferSize,
                         encodedBodySize: entry.encodedBodySize, decodedBodySize: entry.decodedBodySize })));
      const cards = await page.evaluate(() => document.querySelectorAll('.masonry .poster-card').length);
      out.push({ first_card_ms: firstCard, settled_ms: settled, cards, errors, resources });
      await context.close();
    }
  } finally {
    await browser.close();
  }
  console.log(JSON.stringify(out));
})().catch(error => { console.error(error); process.exit(1); });
"""


def _browser(size, fixtures, code_root):
    module = _playwright_module(code_root)
    if not module:
        return {'measured': False,
                'reason': 'Playwright package not found; set PLAYWRIGHT_MODULE or run npm --prefix frontend ci'}
    if shutil.which('node') is None:
        return {'measured': False, 'reason': 'node not found on PATH'}
    port = _free_port()
    server = subprocess.Popen(
        [sys.executable, str(Path(__file__).resolve()), '--serve', '--size', str(size),
         '--fixtures', str(fixtures), '--code-root', str(code_root), '--port', str(port),
         '--assets-root', str(ROOT / 'javsp_web' / 'web' / 'assets')],
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    url = f'http://127.0.0.1:{port}/next#/library'
    try:
        _wait_health(port, server)
        env = {**os.environ, 'PLAYWRIGHT_MODULE': module, 'BENCH_URL': url, 'BENCH_RUNS': '5'}
        completed = subprocess.run(['node', '-e', BROWSER_SCRIPT], capture_output=True, text=True,
                                   env=env, timeout=240)
        if completed.returncode != 0:
            return {'measured': False, 'reason': f'node exited {completed.returncode}: '
                                                 f'{completed.stderr.strip()[-400:]}'}
        samples = json.loads(completed.stdout)
    finally:
        server.terminate()
        try:
            server.wait(timeout=10)
        except subprocess.TimeoutExpired:
            server.kill()
    first = [row['first_card_ms'] for row in samples]
    settled = [row['settled_ms'] for row in samples]
    api = [entry for row in samples for entry in row['resources'] if '/api/tasks?view=overview' in entry['name']]
    return {
        'measured': True,
        'runs': len(samples),
        'first_card_p50_ms': round(percentile(first, 50), 2),
        'first_card_p95_ms': round(percentile(first, 95), 2),
        'settled_p50_ms': round(percentile(settled, 50), 2),
        'settled_p95_ms': round(percentile(settled, 95), 2),
        'cards_rendered': samples[0]['cards'] if samples else 0,
        'api_transfer_bytes': api[0]['transferSize'] if api else None,
        'api_encoded_bytes': api[0]['encodedBodySize'] if api else None,
        'page_errors': sorted({error for row in samples for error in row['errors']})[:5],
        'raw': samples,
    }


def _wait_health(port, server, timeout=120):
    deadline = time.perf_counter() + timeout
    while time.perf_counter() < deadline:
        if server.poll() is not None:
            output = server.stdout.read() if server.stdout else ''
            raise RuntimeError(f'bench server exited {server.returncode}: {output[-800:]}')
        try:
            with urlopen(f'http://127.0.0.1:{port}/health', timeout=2) as response:
                if response.status == 200:
                    return
        except OSError:
            time.sleep(0.2)
    raise RuntimeError('bench server did not become healthy')


# --------------------------------------------------------------------------- serve mode

def serve(args):
    fixtures = Path(args.fixtures).resolve()
    builder, fixture, folder, _, _, _ = _prepare(args.size, 1, args.code_root, fixtures, False)
    os.environ['JAVSP_FNOS_MEDIA_DIRS'] = str(fixture['media_root'])
    os.environ.setdefault('JAVSP_WEB_HEALTH_AUTO_PROBE', '0')
    from javsp_web import server, storage
    storage.upsert_user('bench', 'bench', 'admin')
    user = storage.find_user('bench')

    from javsp_web.auth import HTTP_SESSION_COOKIE, create_session
    token = create_session(user)
    cookie_name = HTTP_SESSION_COOKIE.encode()

    class LoginFree:
        def __init__(self, app):
            self.app = app

        async def __call__(self, scope, receive, send):
            if scope.get('type') == 'http':
                headers = list(scope.get('headers') or [])
                cookie = next((value for key, value in headers if key.lower() == b'cookie'), b'')
                if cookie_name not in cookie:
                    joined = (cookie + b'; ' if cookie else b'') + cookie_name + b'=' + token.encode()
                    headers = [(key, value) for key, value in headers if key.lower() != b'cookie']
                    headers.append((b'cookie', joined))
                    scope = {**scope, 'headers': headers}
            await self.app(scope, receive, send)

    server.app.add_middleware(LoginFree)
    if args.assets_root:
        _remount_assets(server.app, args.assets_root)
    import uvicorn
    print(f'serving size {args.size} on {args.port}', flush=True)
    try:
        uvicorn.run(server.app, host='127.0.0.1', port=args.port, log_level='warning', access_log=False)
    finally:
        fixture['fake'].stop()
        shutil.rmtree(folder, ignore_errors=True)


# --------------------------------------------------------------------------- orchestration

def _remount_assets(app, directory):
    """Serve the measured frontend build from the harness tree when a code root has no dist."""
    from starlette.routing import Mount
    from starlette.staticfiles import StaticFiles
    for route in app.router.routes:
        if isinstance(route, Mount) and route.path == '/assets':
            route.app = StaticFiles(directory=directory)
            return True
    return False


def prepare_one(args):
    fixtures = Path(args.fixtures).resolve()
    fixtures.mkdir(parents=True, exist_ok=True)
    builder = _library(args.code_root)
    fixture = builder.build(args.size, fixtures=fixtures)
    folder = Path(fixture['folder'])
    target = fixtures / f'size-{args.size}' / 'data'
    try:
        if target.exists():
            shutil.rmtree(target)
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copytree(folder / 'data', target)
        meta = {
            'films': args.size,
            'records': len(fixture['summaries']) + len(fixture['summaries']) // 50 + 1,
            'remote_items': len(fixture['remotes']),
            'manifest_sha256': fixture_manifest(fixture['media_root']),
            'db_sha256': file_sha256(target / 'tasks.db'),
            'db_bytes': (target / 'tasks.db').stat().st_size,
            'media_bytes': sum(path.stat().st_size for path in Path(fixture['media_root']).rglob('*')
                               if path.is_file()),
        }
        Path(args.meta_file).write_text(json.dumps(meta, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
        print(json.dumps(meta, ensure_ascii=False))
    finally:
        fixture['fake'].stop()
        shutil.rmtree(folder, ignore_errors=True)


def make_fixtures(sizes, fixtures):
    fixtures = Path(fixtures).resolve()
    fixtures.mkdir(parents=True, exist_ok=True)
    manifest = {}
    for size in sizes:
        with tempfile.NamedTemporaryFile('r', suffix='.json', delete=False, encoding='utf-8') as handle:
            meta_file = Path(handle.name)
        subprocess.run([sys.executable, str(Path(__file__).resolve()), '--prepare-one',
                        '--size', str(size), '--fixtures', str(fixtures),
                        '--code-root', str(ROOT), '--meta-file', str(meta_file)], check=True)
        manifest[str(size)] = json.loads(meta_file.read_text(encoding='utf-8'))
        meta_file.unlink(missing_ok=True)
    doc = {'sizes': manifest, 'generated_by': file_sha256(Path(__file__).resolve())}
    (fixtures / 'manifest.json').write_text(json.dumps(doc, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    return doc


def _child(args, role, round_index, output):
    result = measure(args.size, args.iterations, args.clients, args.code_root, args.fixtures, args.browser)
    result['role'] = role
    result['round'] = round_index
    output.parent.mkdir(parents=True, exist_ok=True)
    output.write_text(json.dumps(result, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')


def orchestrate(args):
    fixtures = Path(args.fixtures).resolve()
    if not (fixtures / 'manifest.json').is_file():
        raise SystemExit(f'fixture manifest missing under {fixtures}; run --make-fixtures first')
    fixture_doc = json.loads((fixtures / 'manifest.json').read_text(encoding='utf-8'))
    roots = {'baseline': Path(args.baseline_root).resolve(), 'candidate': Path(args.candidate_root).resolve()}
    report = {}
    fixture_digest = hashlib.sha256(json.dumps(fixture_doc['sizes'], sort_keys=True).encode('utf-8')).hexdigest()
    for role, root in roots.items():
        report[role] = {'role': role, 'environment': environment(root), 'fixture': fixture_doc,
                        'orders': [], 'runs': {}, 'aggregate': {}}
        report[role]['fixture']['shared_input_sha256'] = shared_input_sha256(
            report[role]['environment']['git']['revision'], fixture_digest,
            report[role]['environment']['script_sha256'])
    for size in args.sizes:
        for role in roots:
            report[role]['runs'][str(size)] = []
        for round_index, order in enumerate(alternating_orders(args.rounds, args.seed), start=1):
            for role in order:
                handle, output_name = tempfile.mkstemp(suffix='.json')
                os.close(handle)
                output = Path(output_name)
                iterations = args.iterations if size <= 2000 else max(3, args.iterations // 10)
                command = [sys.executable, str(Path(__file__).resolve()),
                           '--child', '--size', str(size), '--iterations', str(iterations),
                           '--clients', *map(str, args.clients), '--code-root', str(roots[role]),
                           '--fixtures', str(fixtures), '--output', str(output)]
                if args.browser:
                    command.append('--browser')
                subprocess.run(command, check=True)
                result = json.loads(output.read_text(encoding='utf-8'))
                result['role'] = role
                result['round'] = round_index
                report[role]['runs'][str(size)].append(result)
                report[role]['orders'].append({'size': size, 'round': round_index, 'order': order})
                output.unlink(missing_ok=True)
        for role in roots:
            report[role]['aggregate'][str(size)] = _aggregate(report[role]['runs'][str(size)])
    output_dir = Path(args.output_dir)
    output_dir.mkdir(parents=True, exist_ok=True)
    for role in roots:
        (output_dir / f'{role}.json').write_text(
            json.dumps(report[role], ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    return report


def _aggregate(runs):
    phases = collections.defaultdict(lambda: collections.defaultdict(list))
    for run in runs:
        for name, values in run['phases'].items():
            for key in ('p50_ms', 'p95_ms', 'cpu_seconds_total', 'sql_per_call',
                        'path_stat_per_call', 'os_stat_per_call', 'open_per_call'):
                if values.get(key) is not None:
                    phases[name][key].append(values[key])
        api = run.get('api', {}).get('scenarios', {})
        for name, values in api.items():
            for key in ('p50_ms', 'p95_ms', 'bytes'):
                if values.get(key) is not None:
                    phases[f'api_{name}'][key].append(values[key])
        browser = run.get('browser') or {}
        if browser.get('measured'):
            for key in ('first_card_p50_ms', 'first_card_p95_ms', 'settled_p50_ms', 'settled_p95_ms'):
                phases['browser_render'][key].append(browser[key])
    aggregate = {}
    for name, metrics in phases.items():
        entry = {key: round(statistics.median(values), 2) for key, values in metrics.items() if values}
        for key in ('p50_ms', 'p95_ms', 'first_card_p50_ms', 'first_card_p95_ms'):
            if metrics.get(key):
                entry[f'{key}_min'] = round(min(metrics[key]), 2)
                entry[f'{key}_max'] = round(max(metrics[key]), 2)
        entry['rounds'] = len(runs)
        aggregate[name] = entry
    return aggregate


def compare(baseline, candidate):
    baseline = json.loads(Path(baseline).read_text(encoding='utf-8'))
    candidate = json.loads(Path(candidate).read_text(encoding='utf-8'))
    lines = ['| tier | phase | baseline p50/p95 ms | candidate p50/p95 ms | delta p50 | sql b/c | stat b/c |',
             '| --- | --- | --- | --- | --- | --- | --- |']
    for size in baseline['aggregate']:
        other = candidate['aggregate'].get(size)
        if not other:
            continue
        lines.append(f'| **{size}** | | | | | | |')
        for name, before in baseline['aggregate'][size].items():
            after = other.get(name)
            if not after:
                continue
            before_p50 = before.get('p50_ms', before.get('first_card_p50_ms', 0))
            after_p50 = after.get('p50_ms', after.get('first_card_p50_ms', 0))
            before_p95 = before.get('p95_ms', before.get('first_card_p95_ms', 0))
            after_p95 = after.get('p95_ms', after.get('first_card_p95_ms', 0))
            delta = (after_p50 - before_p50) / before_p50 * 100 if before_p50 else 0.0
            lines.append(f"| {size} | {name} | {before_p50}/{before_p95} | {after_p50}/{after_p95} | "
                         f"{delta:+.1f}% | {before.get('sql_per_call', '')}/{after.get('sql_per_call', '')} | "
                         f"{before.get('path_stat_per_call', '')}/{after.get('path_stat_per_call', '')} |")
    return '\n'.join(lines)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--sizes', nargs='+', type=int, default=DEFAULT_SIZES,
                        help='library sizes; default 303 1000 10000')
    parser.add_argument('--iterations', type=int, default=DEFAULT_ITERATIONS,
                        help='hot requests per phase; 10k tiers use one tenth (minimum 3)')
    parser.add_argument('--clients', nargs='+', type=int, default=[1, 5])
    parser.add_argument('--fixtures', type=Path, help='persistent frozen fixture root')
    parser.add_argument('--make-fixtures', type=Path, metavar='DIR',
                        help='build frozen media trees and databases, then exit')
    parser.add_argument('--orchestrate', action='store_true',
                        help='alternate baseline and candidate child processes')
    parser.add_argument('--baseline-root', type=Path, default=ROOT)
    parser.add_argument('--candidate-root', type=Path, default=ROOT)
    parser.add_argument('--rounds', type=int, default=2)
    parser.add_argument('--seed', type=int, default=0, help='deterministic order seed')
    parser.add_argument('--output', type=Path)
    parser.add_argument('--output-dir', type=Path)
    parser.add_argument('--browser', action='store_true', help='measure headless Chromium render (needs Playwright)')
    parser.add_argument('--compare', nargs=2, type=Path, metavar=('BASELINE', 'CANDIDATE'))
    parser.add_argument('--child', action='store_true', help=argparse.SUPPRESS)
    parser.add_argument('--size', type=int, help=argparse.SUPPRESS)
    parser.add_argument('--code-root', type=Path, default=ROOT, help=argparse.SUPPRESS)
    parser.add_argument('--serve', action='store_true', help=argparse.SUPPRESS)
    parser.add_argument('--prepare-one', action='store_true', help=argparse.SUPPRESS)
    parser.add_argument('--meta-file', type=Path, help=argparse.SUPPRESS)
    parser.add_argument('--port', type=int, help=argparse.SUPPRESS)
    parser.add_argument('--assets-root', type=Path, help=argparse.SUPPRESS)
    args = parser.parse_args()

    if args.compare:
        print(compare(*args.compare))
        return
    if args.make_fixtures:
        print(json.dumps(make_fixtures(args.sizes, args.make_fixtures), ensure_ascii=False, indent=2))
        return
    if args.prepare_one:
        prepare_one(args)
        return
    if args.serve:
        serve(args)
        return
    if args.child:
        if args.output:
            _child(args, role='single', round_index=0, output=args.output)
        else:
            handle, output_name = tempfile.mkstemp(suffix='.json')
            os.close(handle)
            _child(args, role='single', round_index=0, output=Path(output_name))
        return
    if args.orchestrate:
        orchestrate(args)
        return
    if not args.fixtures:
        raise SystemExit('--fixtures is required for a measured run; see --help')
    result = measure(args.size or args.sizes[0], args.iterations, args.clients,
                     args.code_root, args.fixtures, args.browser)
    text = json.dumps(result, ensure_ascii=False, indent=2) + '\n'
    if args.output:
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(text, encoding='utf-8')
    else:
        print(text)


if __name__ == '__main__':
    main()