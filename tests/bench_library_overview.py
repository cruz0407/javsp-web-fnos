"""Synthetic hot-path benchmark for the merged film library overview.

Creates 303 / 1k / 10k local film records backed by real files, then measures the
cache-hit request path the overview page and its group headers use.  Run from the
repository root:

    python tests/bench_library_overview.py --films 303,1000,10000 \\
        --out docs/superpowers/reports/2026-12-13-nas-v2/B/baseline.json

The script writes a JSON report (latencies, per-request work counters, SQL
connections, payload bytes) and a correctness digest so a candidate run can be
diffed field by field.  It never reads the developer's real task database.
"""
import argparse
import hashlib
import json
import os
import statistics
import sys
import tempfile
import time
import unittest.mock
from pathlib import Path
from types import SimpleNamespace

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp_web import artwork, collection, library, media, storage, task_store, tasks


def _isolate_storage(folder: Path):
    """Point every data path at the temporary folder (same trick as the tests)."""
    old = storage.DATA_DIR
    patches = []
    for name, value in list(vars(storage).items()):
        if isinstance(value, Path) and value.is_relative_to(old):
            patched = folder / value.relative_to(old)
            patches.append(unittest.mock.patch.object(storage, name, patched))
    patches.append(unittest.mock.patch.object(tasks, 'DATA_DIR', folder))
    patches.append(unittest.mock.patch.object(tasks, '_TASK_COVERS_DIR', folder / 'task-covers'))
    patches.append(unittest.mock.patch.object(tasks, '_logs', {}))
    patches.append(unittest.mock.patch.object(artwork, 'DATA_DIR', folder))
    for patcher in patches:
        patcher.start()
    return patches


def _film(index, root: Path):
    number = f'ABC-{index:05d}'
    video = root / f'{number}.mp4'
    return {
        'id': number,
        'task_type': 'scrape',
        'status': 'succeeded',
        'created_at': f'2026-01-{index % 28 + 1:02d}T10:00:00+08:00',
        'finished_at': f'2026-01-{index % 28 + 1:02d}T10:05:00+08:00',
        'updated_at': f'2026-02-{index % 27 + 1:02d}T11:00:00+08:00',
        'input_directory': str(video),
        'file_name': video.name,
        'size_bytes': 1024,
        'cover_count': 0,
        '_video_paths': [str(video)],
        '_original_paths': [],
        'library_keys': [],
        'progress': {'output': {'save_dir': str(root / number)}, 'metadata': {
            'dvdid': number,
            'title': f'Fixture film {number}',
            'actress': [f'Actress {index % 97:02d}', f'Actress {index % 31:02d}'],
            'producer': f'Studio {index % 13:02d}',
            'publish_date': f'2025-{index % 12 + 1:02d}-15',
            'series': f'PRD-{index % 211:03d}',
            'plot': 'x' * 40,
        }},
    }


def _create_files(root: Path, count: int):
    for index in range(count):
        (root / f'ABC-{index:05d}.mp4').touch()


class CountingConnection:
    def __init__(self, db, stats):
        self._db = db
        self._stats = stats

    def execute(self, *args, **kwargs):
        self._stats['queries'] += 1
        return self._db.execute(*args, **kwargs)

    def executemany(self, *args, **kwargs):
        self._stats['queries'] += 1
        return self._db.executemany(*args, **kwargs)

    def __enter__(self):
        self._db.__enter__()
        return self

    def __exit__(self, *exc):
        return self._db.__exit__(*exc)

    def close(self):
        return self._db.close()

    def __setattr__(self, name, value):
        if name.startswith('_'):
            object.__setattr__(self, name, value)
        else:
            setattr(self._db, name, value)

    def __getattr__(self, name):
        return getattr(self._db, name)


def install_fixture(items, root: Path):
    """Replace the catalog/media collaborators and keep the collection cache enabled."""
    revision = [1]
    settings = SimpleNamespace(media_dirs=[str(root)])
    stubs = {
        'catalog': lambda: {'items': items, 'metrics': {}},
        'delete_catalog_entries': lambda ids: 0,
        'catalog_revision': lambda: ('bench', revision[0]),
        'catalog_metrics': lambda: {'total': len(items)},
    }
    movies = lambda: ([], [])
    media_revision = lambda: revision[0]
    mappings = lambda: []

    patches = [
        unittest.mock.patch.object(task_store, name, value) for name, value in stubs.items()
    ] + [
        unittest.mock.patch.object(media, 'catalog_movies', movies),
        unittest.mock.patch.object(media, 'catalog_revision', media_revision),
        unittest.mock.patch.object(media, 'list_path_mappings', mappings),
        unittest.mock.patch.object(library, '_COLLABORATORS',
                                   (task_store.catalog, task_store.delete_catalog_entries,
                                    task_store.catalog_revision, media.catalog_movies,
                                    media.catalog_revision, media.list_path_mappings)),
        unittest.mock.patch('javsp_web.fnos_bridge.manager.manager.settings', lambda: settings),
    ]
    for patcher in patches:
        patcher.start()
    # The patched attributes must be the ones `_cache_available` compares against.
    library._COLLABORATORS = (task_store.catalog, task_store.delete_catalog_entries,
                              task_store.catalog_revision, media.catalog_movies,
                              media.catalog_revision, media.list_path_mappings)
    return patches


def instrument():
    """Count the work the request path does, without changing its result."""
    stats = {'paths_judged': 0, 'stats': 0, 'sql_connections': 0, 'queries': 0}
    real_connect = task_store.sqlite3.connect
    real_stat = os.stat

    def stat(path, *args, **kwargs):
        stats['paths_judged'] += 1
        stats['stats'] += 1
        return real_stat(path, *args, **kwargs)

    def connect(*args, **kwargs):
        stats['sql_connections'] += 1
        return CountingConnection(real_connect(*args, **kwargs), stats)

    patches = [
        unittest.mock.patch.object(library.os, 'stat', stat),
        unittest.mock.patch.object(task_store.sqlite3, 'connect', connect),
    ]
    for patcher in patches:
        patcher.start()
    return stats, patches


def measure(function, stats=None, iterations=25, warmup=3):
    timings = []
    for index in range(iterations + warmup):
        if stats is not None:
            for key in stats:
                stats[key] = 0
        started = time.perf_counter()
        result = function()
        elapsed = (time.perf_counter() - started) * 1000
        if index >= warmup:
            timings.append(elapsed)
    return result, {
        'p50_ms': round(statistics.median(timings), 2),
        'p95_ms': round(sorted(timings)[max(0, int(len(timings) * 0.95) - 1)], 2),
        'max_ms': round(max(timings), 2),
        'iterations': iterations,
    }


def digest(result):
    """Stable fingerprint of one response for baseline/candidate comparison."""
    items = result.get('items')
    if items is not None:
        body = {
            'ids': [item.get('id') for item in items],
            'total': result.get('total'),
            'offset': result.get('offset'),
            'limit': result.get('limit'),
            'warnings': result.get('warnings'),
            'metrics': result.get('metrics'),
        }
    else:
        body = {
            'groups': [[group.get('key'), group.get('name'), group.get('count')]
                       for group in result.get('groups') or []],
            'total': result.get('total'),
            'offset': result.get('offset'),
            'all': result.get('all'),
            'warnings': result.get('warnings'),
            'libraries_available': result.get('libraries_available'),
        }
    return hashlib.sha256(json.dumps(body, ensure_ascii=False, sort_keys=True, default=str)
                          .encode('utf-8')).hexdigest()[:16]


def request_work(stats):
    return {key: stats[key] for key in ('paths_judged', 'stats', 'sql_connections', 'queries')}


def run(count, root: Path, iterations=25):
    root.mkdir(parents=True, exist_ok=True)
    items = [_film(index, root) for index in range(count)]
    _create_files(root, count)
    patches = install_fixture(items, root)
    libraries = [{'key': 'bench:movies', 'name': 'Bench', 'roots': [str(root)]}]
    stats, counters = instrument()
    try:
        library.clear_collection_cache()
        library.reset_cache_stats()
        started = time.perf_counter()
        cold = library.overview_page(24, 0, libraries)
        cold_ms = (time.perf_counter() - started) * 1000

        middle = max(0, (count // 2 // 24) * 24)
        checks = {
            'page_head': lambda: library.overview_page(24, 0, libraries),
            'page_middle': lambda: library.overview_page(24, middle, libraries),
            'page_search': lambda: library.overview_page(24, 0, libraries, query='ABC-00007'),
            'page_group': lambda: library.overview_page(24, 0, libraries, group_by='library',
                                                        group='bench:movies'),
            'groups_all': lambda: library.overview_groups('all', 0, 24, '', libraries),
            'groups_actress': lambda: library.overview_groups('actress', 0, 24, '', libraries),
            'groups_library': lambda: library.overview_groups('library', 0, 24, '', libraries),
        }
        report = {'films': count, 'cold_build_ms': round(cold_ms, 2), 'requests': {}, 'digests': {}}
        for name, function in checks.items():
            result, timings = measure(function, stats, iterations=iterations)
            payload = json.dumps(result, ensure_ascii=False, separators=(',', ':')).encode('utf-8')
            started = time.perf_counter()
            etag = 'W/"' + hashlib.sha256(payload).hexdigest() + '"'
            hash_ms = (time.perf_counter() - started) * 1000
            report['requests'][name] = dict(timings, payload_bytes=len(payload),
                                            etag_hash_ms=round(hash_ms, 2), etag=etag[-12:],
                                            work=request_work(stats))
            report['digests'][name] = digest(result)
        report['requests']['page_head']['total'] = cold['total']
        report['cache'] = library.cache_stats()
        return report
    finally:
        for patcher in counters + patches:
            patcher.stop()
        library.clear_collection_cache()


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--films', default='303,1000,10000')
    parser.add_argument('--out', default='')
    parser.add_argument('--label', default='')
    parser.add_argument('--iterations', type=int, default=25)
    options = parser.parse_args()
    counts = [int(value) for value in options.films.split(',') if value.strip()]

    report = {'label': options.label, 'python': sys.version.split()[0]}
    with tempfile.TemporaryDirectory() as temp:
        temp = Path(temp)
        _isolate_storage(temp / 'data')
        for count in counts:
            report[str(count)] = run(count, temp / f'films-{count}', options.iterations)

    text = json.dumps(report, ensure_ascii=False, indent=2)
    print(text)
    if options.out:
        Path(options.out).parent.mkdir(parents=True, exist_ok=True)
        Path(options.out).write_text(text + '\n', encoding='utf-8')


if __name__ == '__main__':
    main()