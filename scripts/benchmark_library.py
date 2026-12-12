"""Reproducible overview-library benchmark in an isolated temporary data directory.

Builds synthetic library films (real files on disk so availability checks are honest),
a fake media server answering from an in-process HTTP mock, and then times the same
call chain /api/tasks?view=overview uses. SQL statements, filesystem calls, CPU time
and RSS are counted per phase. No real data directory, NAS, crawler or media server.

    python scripts/benchmark_library.py --sizes 84 1000 10000 --output docs/perf/154/baseline.json
    python scripts/benchmark_library.py --compare docs/perf/154/baseline.json docs/perf/154/candidate.json
"""
from __future__ import annotations

import argparse
import builtins
import collections
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import platform
import random
import sqlite3
import statistics
import subprocess
import sys
import tempfile
import threading
import time
from unittest.mock import patch
from urllib.parse import parse_qs, urlsplit

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

DEFAULT_ITERATIONS = 30
WARMUP = 5
SQLITE_VERSION = sqlite3.sqlite_version

_counts = collections.Counter()
_counting = False
_originals = {}


STAT_DELAY_SECONDS = 0.0


def _install_counters():
    """Count filesystem calls and SQL statements without changing their behavior."""
    if _originals:
        return
    _originals['Path.stat'] = Path.stat
    _originals['os.stat'] = os.stat
    _originals['os.scandir'] = os.scandir
    _originals['open'] = builtins.open
    _originals['connect'] = sqlite3.connect

    def stat(self, *args, **kwargs):
        if _counting:
            _counts['stat'] += 1
        return _originals['Path.stat'](self, *args, **kwargs)

    def os_stat(*args, **kwargs):
        if _counting:
            _counts['os.stat'] += 1
        return _originals['os.stat'](*args, **kwargs)

    def scandir(*args, **kwargs):
        if _counting:
            _counts['scandir'] += 1
        return _originals['os.scandir'](*args, **kwargs)

    def open_(*args, **kwargs):
        if _counting:
            _counts['open'] += 1
        return _originals['open'](*args, **kwargs)

    Path.stat = stat
    os.stat = os_stat
    os.scandir = scandir
    builtins.open = open_

    if STAT_DELAY_SECONDS:
        import time as _time
        counted_path_stat, counted_os_stat = Path.stat, os.stat

        def delayed_path_stat(self, *args, **kwargs):
            _time.sleep(STAT_DELAY_SECONDS)
            return counted_path_stat(self, *args, **kwargs)

        def delayed_os_stat(*args, **kwargs):
            _time.sleep(STAT_DELAY_SECONDS)
            return counted_os_stat(*args, **kwargs)

        Path.stat, os.stat = delayed_path_stat, delayed_os_stat


def _install_sql_counter(task_store):
    """Route task_store connections through a counted wrapper (statement trace)."""
    original = task_store.connection

    class _Proxy:
        def __init__(self, db):
            self._db = db

        def __getattr__(self, name):
            return getattr(self._db, name)

        def execute(self, *args, **kwargs):
            if _counting:
                _counts['sql'] += 1
            return self._db.execute(*args, **kwargs)

        def executemany(self, *args, **kwargs):
            if _counting:
                _counts['sql_many'] += 1
            return self._db.executemany(*args, **kwargs)

    class _Connection:
        def __init__(self):
            self._cm = original()

        def __enter__(self):
            db = self._cm.__enter__()
            self._db = db
            return _Proxy(db) if _counting else db

        def __exit__(self, *exc):
            return self._cm.__exit__(*exc)

    def connection():
        return _Connection()

    task_store.connection = connection
    return original


class FakeMediaServer:
    """Jellyfin-shaped stand-in over real localhost HTTP (no patched requests)."""

    def __init__(self, items, libraries):
        self.items = items
        self.libraries = libraries
        owner = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                return

            def do_GET(self):
                path = urlsplit(self.path).path
                if path.endswith('/Library/VirtualFolders'):
                    body = {'Items': owner.libraries}
                elif path.endswith('/Items'):
                    query = parse_qs(urlsplit(self.path).query)
                    start = int((query.get('StartIndex') or ['0'])[0])
                    body = {'Items': owner.items[start:start + 1000], 'TotalRecordCount': len(owner.items)}
                else:
                    body = {}
                payload = json.dumps(body).encode()
                self.send_response(200)
                self.send_header('Content-Type', 'application/json')
                self.send_header('Content-Length', str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)

        self.httpd = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.httpd.daemon_threads = True
        threading.Thread(target=self.httpd.serve_forever, daemon=True).start()

    @property
    def url(self):
        return f'http://127.0.0.1:{self.httpd.server_address[1]}'

    def stop(self):
        self.httpd.shutdown()
        self.httpd.server_close()


class Phase:
    """One measured call: wall, CPU, RSS, SQL, filesystem and cache counters."""

    def __init__(self, name, call, iterations, stats=None):
        self.name = name
        self.call = call
        self.iterations = iterations
        self.stats = stats

    def run(self):
        for _ in range(WARMUP):
            self.call()
        wall, cpu, rss = [], [], []
        counts = collections.Counter()
        process = None
        try:
            import psutil
            process = psutil.Process()
        except ImportError:
            process = None
        global _counting
        cache = collections.Counter()
        for _ in range(self.iterations):
            _counts.clear()
            before = self.stats() if self.stats else None
            start_wall = time.perf_counter()
            start_cpu = _cpu_now(process)
            if process is not None:
                base_rss = process.memory_info().rss
            _counting = True
            try:
                self.call()
            finally:
                _counting = False
            cpu.append((_cpu_now(process) - start_cpu) * 1000)
            wall.append((time.perf_counter() - start_wall) * 1000)
            counts.update(_counts)
            if process is not None:
                rss.append(process.memory_info().rss - base_rss)
            if self.stats and before is not None:
                after = self.stats()
                cache.update({key: after.get(key, 0) - before.get(key, 0) for key in after})
        wall.sort()
        cpu.sort()
        return {
            'iterations': self.iterations,
            'median_ms': round(statistics.median(wall), 2),
            'p95_ms': round(wall[min(len(wall) - 1, int(round(0.95 * (len(wall) - 1))))], 2),
            'min_ms': round(wall[0], 2),
            'max_ms': round(wall[-1], 2),
            'cpu_median_ms': round(statistics.median(cpu), 2),
            'rss_delta_median_kb': round(statistics.median(rss) / 1024, 1) if rss else None,
            'sql_per_call': round(counts['sql'] / self.iterations, 2),
            'sql_executemany_per_call': round(counts['sql_many'] / self.iterations, 2),
            'path_stat_per_call': round(counts['stat'] / self.iterations, 2),
            'os_stat_per_call': round(counts['os.stat'] / self.iterations, 2),
            'scandir_per_call': round(counts['scandir'] / self.iterations, 2),
            'open_per_call': round(counts['open'] / self.iterations, 2),
            **({key: round(value / self.iterations, 2) for key, value in cache.items()} if cache else {}),
        }


def _cpu_now(process):
    """Process CPU seconds at a resolution finer than time.process_time's 1/64 s on Windows."""
    if process is not None:
        times = process.cpu_times()
        return times.user + times.system
    return time.process_time()


def _iso(index):
    return f'2026-{(index % 12) + 1:02d}-{(index % 27) + 1:02d}T{(index % 24):02d}:00:00+08:00'


def _summary(index, root):
    dvdid = f'ABC-{index:05}'
    folder = root / dvdid
    video = folder / f'{dvdid}.mp4'
    return {
        'id': f'task{index:07}', 'name': dvdid, 'input_directory': str(video),
        'status': 'succeeded', 'created_at': _iso(index), 'finished_at': _iso(index),
        'updated_at': _iso(index + 1), 'task_type': 'scrape', 'source': 'manual',
        'preset_id': 'default', 'preset_name': 'Bench', 'file_name': dvdid,
        'size_bytes': 1024 ** 3, 'cover_count': 1, 'fanart_count': 5, 'title': f'Title {index}',
        'has_artwork_sources': True,
        'progress': {
            'stages': {'scrape': {'status': 'completed'}}, 'crawlers': {},
            'crawler_details': {},
            'metadata': {'dvdid': dvdid, 'title': f'Title {index}',
                         'actress': [f'Actress {index % 120}'], 'producer': f'Studio {index % 30}',
                         'series': '', 'publish_date': f'20{10 + index % 15}-0{(index % 9) + 1}-1{index % 9}'},
            'images': {}, 'subtitles': {}, 'output': {'save_dir': str(folder)},
        },
    }


def _payload(summary):
    return {'input_files': [summary['input_directory']],
            'file_organizer': {'organized_files': [summary['input_directory']],
                               'original_files': [summary['input_directory']]},
            'input_directory': summary['input_directory']}


def _remote(index, root):
    dvdid = f'ABC-{index:05}'
    path = str(root / dvdid / f'{dvdid}.mp4')
    return {'Id': f'movie-{index:07}', 'Name': f'Title {index}', 'Path': path,
            'Overview': 'bench', 'ImageTags': {'Primary': 'tag'},
            'BackdropImageTags': ['a', 'b'], 'People': [{'Type': 'Actor', 'Name': f'Actress {index % 120}'}],
            'Studios': [{'Name': f'Studio {index % 30}'}], 'ProviderIds': {'JavSPDVDID': dvdid},
            'DateCreated': _iso(index), 'DateLastSaved': _iso(index + 1),
            'PremiereDate': '2020-01-01'}


def build(size, seed=154, remote_ratio=0.25, fixtures=None):
    """Create the isolated data directory, films on disk, and the fake media server."""
    random.seed(seed)
    folder = Path(tempfile.mkdtemp(prefix=f'javsp-bench-{size}-'))
    os.environ['JAVSP_WEB_DATA_DIR'] = str(folder / 'data')
    os.environ['JAVSP_VENDOR_DIR'] = str(ROOT / 'vendor/JavSP')
    if fixtures is None:
        media_root = folder / 'media'
    else:
        media_root = Path(fixtures) / f'media-{size}'
    media_root.mkdir(parents=True, exist_ok=True)
    marker = media_root / '.built'
    reuse = marker.is_file()

    from javsp_web import storage, task_store
    if not storage.DATA_DIR.is_relative_to(folder):
        raise RuntimeError(f'refusing to benchmark outside the temporary directory: {storage.DATA_DIR}')
    summaries = []
    videos = []
    for index in range(size):
        summary = _summary(index, media_root)
        folder_path = Path(summary['progress']['output']['save_dir'])
        if not reuse:
            folder_path.mkdir(parents=True, exist_ok=True)
            (folder_path / f'ABC-{index:05}.mp4').write_bytes(b'x')
        videos.append(summary['input_directory'])
        summaries.append(summary)
    if not reuse:
        marker.write_text(str(size), encoding='utf-8')
    # Duplicate scrapes of the same film identity (same folder, same file).
    duplicates = []
    for index in range(0, size, 50):
        clone = json.loads(json.dumps(summaries[index]))
        clone['id'] = f'copy{index:07}'
        clone['task_type'] = 'copy'
        clone['created_at'] = _iso(index + 7)
        duplicates.append(clone)

    with task_store.connection() as db:
        for summary in summaries + duplicates:
            payload = _payload(summary)
            db.execute('INSERT OR REPLACE INTO library_films VALUES (?, ?, ?)',
                       (summary['id'], json.dumps(summary, ensure_ascii=False), json.dumps(payload, ensure_ascii=False)))
            db.execute('INSERT OR REPLACE INTO tasks(id,created_at,payload,summary,status,group_key) VALUES(?,?,?,?,?,?)',
                       (summary['id'], summary['created_at'], json.dumps(payload, ensure_ascii=False),
                        json.dumps(summary, ensure_ascii=False), summary['status'], 'output:' + summary['input_directory'].lower()))
            for path in (summary['input_directory'],):
                db.execute('INSERT OR IGNORE INTO film_added(film_key,added_at,source,first_id) VALUES(?,?,?,?)',
                           ('file:' + path.replace('\\', '/'), summary['created_at'], 'scrape', summary['id']))
        for status in ('queued', 'running', 'failed'):
            db.execute("INSERT OR REPLACE INTO tasks(id,created_at,payload,summary,status,group_key) VALUES(?,?,?,?,?,?)",
                       (status, _iso(0), '{}', '{"id":"%s"}' % status, status, status))

    remotes = [_remote(index, media_root) for index in range(0, size, max(1, round(1 / remote_ratio)))]
    # Remote duplicates of one item and of one file exercise both dedupe branches.
    for index in range(min(10, len(remotes))):
        clone = json.loads(json.dumps(remotes[index]))
        clone['Path'] = clone['Path'].replace('.mp4', '-dupe.mp4')
        remotes.append(clone)
    remotes.extend(_remote(size + offset, media_root) for offset in range(min(20, size // 10 + 1)))
    fake = FakeMediaServer(remotes, [{'ItemId': 'movies', 'Name': 'Movies', 'Locations': [str(media_root)]}])
    server = {'id': 'bench-server', 'name': 'Bench', 'type': 'jellyfin', 'url': fake.url,
              'api_key': 'bench', 'libraries': ['movies']}
    storage.save_path_mappings([])
    storage.save_media_servers([server])
    return {'folder': folder, 'media_root': media_root, 'summaries': summaries, 'remotes': remotes,
            'server': server, 'fake': fake,
            'libraries': [{'key': 'bench-server:movies', 'name': 'Movies',
                           'server': 'Bench', 'roots': [str(media_root)]}]}


def measure(size, iterations, clients, fixtures=None):
    fixture = build(size, fixtures=fixtures)
    from javsp_web import library, media, task_store
    folder, media_root, libraries = (fixture[key] for key in ('folder', 'media_root', 'libraries'))
    rows = collections.defaultdict(list)
    _install_counters()
    _install_sql_counter(task_store)

    from types import SimpleNamespace
    import importlib
    bridge_manager = importlib.import_module('javsp_web.fnos_bridge.manager')

    with patch.object(bridge_manager.manager, 'settings',
                      return_value=SimpleNamespace(media_dirs=[str(media_root)])):
        media.clear_catalog_cache()
        # Warm the media-server and collection caches so phases measure the steady state.
        library.overview_page(24, 0, libraries)
        phases = [
            Phase('catalog_parse', task_store.catalog, iterations),
            Phase('collection', lambda: library._collection(libraries), iterations),
            Phase('overview_page_1', lambda: library.overview_page(24, 0, libraries), iterations),
            Phase('overview_page_mid', lambda: library.overview_page(24, min(size // 2, max(0, size - 24)), libraries), iterations),
            Phase('overview_page_query', lambda: library.overview_page(24, 0, libraries, query='Title 1'), iterations),
            Phase('overview_groups', lambda: library.overview_groups('actress', 0, 24, '', libraries), iterations),
            Phase('overview_page_collection', lambda: library.overview_page(24, 0, libraries, collection='collection'), max(3, iterations // 5)),
            Phase('overview_page_cold', _cold(library, libraries), max(3, iterations // 3)),
        ]
        for phase in phases:
            rows[phase.name].append(phase.run())

        # Five concurrent clients, same steady-state request, one shared process.
        def hammer(results, index):
            deadline = time.perf_counter() + 2.0
            while time.perf_counter() < deadline:
                start = time.perf_counter()
                library.overview_page(24, (index * 24) % max(24, size), libraries)
                results.append((time.perf_counter() - start) * 1000)

        concurrency = {}
        for workers in clients:
            threads, results = [], []
            for index in range(workers):
                thread = threading.Thread(target=hammer, args=(results, index), daemon=True)
                threads.append(thread)
                thread.start()
            for thread in threads:
                thread.join()
            results.sort()
            concurrency[f'clients_{workers}'] = {
                'requests': len(results),
                'median_ms': round(statistics.median(results), 2),
                'p95_ms': round(results[min(len(results) - 1, int(round(0.95 * (len(results) - 1))))], 2),
                'max_ms': round(results[-1], 2),
            }

        # Endpoint-level scenarios; at least 30 hot requests per fixture size.
        from fastapi.testclient import TestClient
        with patch('threading.Thread.start'):
            from javsp_web import server as web
        web.app.dependency_overrides[web.current_user] = lambda: {'username': 'bench', 'role': 'admin'}
        client = TestClient(web.app)
        route = '/api/tasks?view=overview&limit=24'
        # Every profile keeps at least 30 hot requests; delayed stat runs are simply slower.
        hot = max(30, iterations)
        stats = getattr(library, 'cache_stats', None)
        reset = getattr(library, 'reset_cache_stats', None)
        api = {'decoded_bytes': 0, 'scenarios': {}}
        try:
            # First request in a fresh process: no collection or media cache yet.
            if reset:
                reset()
            media.clear_catalog_cache()
            started = time.perf_counter()
            first = client.get(route)
            first.raise_for_status()
            api['first_request_ms'] = round((time.perf_counter() - started) * 1000, 2)
            api['decoded_bytes'] = len(first.content)
            api['scenarios']['cold_first'] = {'requests': 1, 'median_ms': api['first_request_ms'],
                                              'p95_ms': api['first_request_ms']}
            etag = first.headers['etag']
            api['scenarios']['hot_full'] = Phase('hot_full', lambda: client.get(route), hot, stats).run()
            api['scenarios']['hot_304'] = Phase('hot_304', lambda: client.get(
                route, headers={'If-None-Match': etag}), hot, stats).run()
            api['scenarios']['hot_full']['bytes'] = len(client.get(route).content)
            api['scenarios']['hot_304']['bytes'] = len(client.get(route, headers={'If-None-Match': etag}).content)

            # External file change: a new film record appears, the next request must show it.
            added = []

            def add_film(index):
                code = f'ABC-9{index:04}'
                folder = media_root / code
                folder.mkdir(parents=True, exist_ok=True)
                video = folder / f'{code}.mp4'
                video.write_bytes(b'x')
                task_store.catalog_discovery({'id': f'indexed-bench-{index:03}', 'status': 'succeeded',
                    'input_directory': str(video), 'input_files': [str(video)], 'title': f'Title {code}',
                    'progress': {'metadata': {'dvdid': code, 'title': f'Title {code}'},
                                 'output': {'save_dir': str(folder)}}})
                added.append(code)

            def after_change(index=[0]):
                add_film(index[0])
                index[0] += 1
                response = client.get(route)
                response.raise_for_status()
                return response

            api['scenarios']['external_file_change'] = Phase('external_file_change', after_change,
                                                            max(5, hot // 6), stats).run()
            visible = library.overview_page(1000, 0, libraries)
            listed = {item.get('progress', {}).get('metadata', {}).get('dvdid') for item in visible['items']}
            api['scenarios']['external_file_change']['visible'] = all(code in listed for code in added[-3:])

            # Unreachable media server: warnings, local films still served, no empty library.
            import requests as requests_module
            connection_error = requests_module.ConnectionError('bench: server unreachable')
            media.clear_catalog_cache()
            unreachable = []

            outages = []

            def during_outage():
                with patch.object(media.requests, 'get', side_effect=connection_error):
                    response = client.get(route)
                response.raise_for_status()
                payload = response.json()
                outages.append({'status': response.status_code,
                                'warnings': [str(item) for item in payload.get('warnings') or []],
                                'items': [item['id'] for item in payload.get('items') or []],
                                'total': payload.get('total')})
                return response

            api['scenarios']['media_unreachable'] = Phase('media_unreachable', during_outage, 5, stats).run()
            sample = outages[-1] if outages else {'status': 0, 'warnings': [], 'items': [], 'total': 0}
            api['scenarios']['media_unreachable'].update({
                'status_ok': all(entry['status'] == 200 for entry in outages),
                'warnings_sample': sample['warnings'][:2],
                'local_items': len(sample['items']),
                'total': sample['total'],
                'warnings_every_request': all(entry['warnings'] for entry in outages),
            })
            media.clear_catalog_cache()

            # Configuration rotation: path mappings change; a cached response must equal a
            # freshly rebuilt one, so an old in-flight result cannot be served as the new state.
            from javsp_web import storage
            rotations = []

            def rotate(index=[0]):
                mappings = [] if index[0] % 2 == 0 else [
                    {'id': 'bench', 'source_path': str(media_root), 'target_path': str(media_root)}]
                index[0] += 1
                storage.save_path_mappings(mappings)
                cached = client.get(route)
                cached.raise_for_status()
                clear = getattr(library, 'clear_collection_cache', None)
                if clear:
                    clear()
                fresh = client.get(route)
                fresh.raise_for_status()
                rotations.append(cached.content == fresh.content)
                return cached

            api['scenarios']['config_rotation'] = Phase('config_rotation', rotate, 6, stats).run()
            api['scenarios']['config_rotation']['consistent'] = all(rotations)
            api['scenarios']['config_rotation']['matches'] = len(rotations)
            storage.save_path_mappings([])
        finally:
            client.close()
            web.app.dependency_overrides.clear()

    report = {
        'stat_delay_ms': round(STAT_DELAY_SECONDS * 1000, 3),
        'size': {'films': size, 'duplicate_records': len(fixture['summaries']) // 50 + 1,
                 'remote_items': len(fixture['remotes']), 'db_bytes': (folder / 'data' / 'tasks.db').stat().st_size},
        'phases': {name: values[0] for name, values in rows.items()},
        'concurrency': concurrency,
        'api': api,
    }
    fixture['fake'].stop()
    return report, folder


def _cold(library, libraries):
    """Full recompute: drop any collection cache the candidate build keeps."""
    def call():
        clear = getattr(library, 'clear_collection_cache', None)
        if clear:
            clear()
        return library.overview_page(24, 0, libraries)
    return call


def environment():
    binary = None
    try:
        binary = subprocess.run(['ffmpeg', '-version'], capture_output=True, text=True).stdout.splitlines()[0]
    except (OSError, IndexError):
        binary = ''
    return {
        'python': platform.python_version(), 'platform': platform.platform(),
        'sqlite': SQLITE_VERSION, 'cpu_count': os.cpu_count(), 'ffmpeg': binary,
        'commit': subprocess.run(['git', 'rev-parse', 'HEAD'], capture_output=True, text=True,
                                 cwd=ROOT).stdout.strip() or '',
        'dirty': bool(subprocess.run(['git', 'status', '--porcelain'], capture_output=True, text=True,
                                     cwd=ROOT).stdout.strip()),
        'data_dir': 'tempfile', 'media': 'synthetic 1-byte files', 'external_network': 'none (in-process mock)',
    }


def compare(baseline, candidate):
    lines = ['| phase | before p50/p95 ms | after p50/p95 ms | delta p50 | sql before/after | stat before/after |',
             '| --- | --- | --- | --- | --- | --- |']
    for size in baseline['runs']:
        key = str(size['size']['films'])
        other = next((run for run in candidate['runs'] if str(run['size']['films']) == key), None)
        if not other:
            continue
        lines.append(f'| **{key} films** | | | | | |')
        for name, before in size['phases'].items():
            after = other['phases'].get(name)
            if not after:
                continue
            delta = (after['median_ms'] - before['median_ms']) / before['median_ms'] * 100 if before['median_ms'] else 0.0
            lines.append(f"| {name} | {before['median_ms']}/{before['p95_ms']} | {after['median_ms']}/{after['p95_ms']} | "
                         f'{delta:+.1f}% | {before["sql_per_call"]}/{after["sql_per_call"]} | '
                         f'{before["path_stat_per_call"]}/{after["path_stat_per_call"]} |')
        for name, before in size.get('concurrency', {}).items():
            after = other.get('concurrency', {}).get(name)
            if not after:
                continue
            delta = (after['p95_ms'] - before['p95_ms']) / before['p95_ms'] * 100 if before['p95_ms'] else 0.0
            lines.append(f"| {name} p95 | {before['p95_ms']} | {after['p95_ms']} | {delta:+.1f}% | | |")
        for name in ('full', 'not_modified'):
            before = size.get('api', {}).get(name)
            after = other.get('api', {}).get(name)
            if not before or not after:
                continue
            delta = (after['median_ms'] - before['median_ms']) / before['median_ms'] * 100
            lines.append(f"| api_{name} | {before['median_ms']}/{before['p95_ms']} | {after['median_ms']}/{after['p95_ms']} | "
                         f'{delta:+.1f}% | {before["sql_per_call"]}/{after["sql_per_call"]} | |')
    return '\n'.join(lines)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--sizes', nargs='+', type=int, default=[84, 1000, 10000])
    parser.add_argument('--iterations', type=int, default=DEFAULT_ITERATIONS)
    parser.add_argument('--clients', nargs='+', type=int, default=[1, 5])
    parser.add_argument('--output', type=Path)
    parser.add_argument('--fixtures', type=Path, help='reuse one media tree between runs')
    parser.add_argument('--stat-delay-ms', type=float, default=0.0,
                        help='simulate a slow filesystem by delaying every os.stat/Path.stat')
    parser.add_argument('--compare', nargs=2, type=Path, metavar=('BASELINE', 'CANDIDATE'))
    parser.add_argument('--child', action='store_true', help=argparse.SUPPRESS)
    parser.add_argument('--size', type=int, help=argparse.SUPPRESS)
    args = parser.parse_args()

    if args.compare:
        print(compare(json.loads(args.compare[0].read_text(encoding='utf-8')),
                      json.loads(args.compare[1].read_text(encoding='utf-8'))))
        return

    if not args.child and len(args.sizes) > 1:
        report = {'environment': environment(), 'method': __doc__.strip().splitlines()[0], 'runs': []}
        for size in args.sizes:
            with tempfile.NamedTemporaryFile('r', suffix='.json', delete=False, encoding='utf-8') as handle:
                path = handle.name
            # Large fixtures cost seconds per iteration; keep the run bounded.
            iterations = args.iterations if size <= 2000 else max(3, args.iterations // 10)
            command = [sys.executable, str(Path(__file__)), '--child', '--size', str(size),
                       '--iterations', str(iterations), '--clients', *map(str, args.clients), '--output', path,
                       '--stat-delay-ms', str(args.stat_delay_ms)]
            if args.fixtures:
                command += ['--fixtures', str(args.fixtures)]
            subprocess.run(command, check=True)
            report['runs'].append(json.loads(Path(path).read_text(encoding='utf-8')))
            Path(path).unlink(missing_ok=True)
        _emit(report, args.output)
        return

    global STAT_DELAY_SECONDS
    STAT_DELAY_SECONDS = max(0.0, args.stat_delay_ms) / 1000.0
    result, folder = measure(args.size or args.sizes[0], args.iterations, args.clients, args.fixtures)
    _emit(result, args.output)
    import shutil
    shutil.rmtree(folder, ignore_errors=True)


def _emit(report, output):
    text = json.dumps(report, ensure_ascii=False, indent=2) + '\n'
    if output:
        output.parent.mkdir(parents=True, exist_ok=True)
        output.write_text(text, encoding='utf-8')
    else:
        print(text)


if __name__ == '__main__':
    main()