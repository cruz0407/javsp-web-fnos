"""Route C baseline/candidate measurement for the film-detail first screen.

Run before and after the route C change; the same script measures both variants
of the ``_film_detail`` added_at lookup so the server-side diff is quantified
without editing the integrator-owned ``server.py``.

    python tests/perf_route_c_detail.py --label baseline

Every number comes from this process: a temporary data directory, synthetic
succeeded records with real JPEG artwork, and a fake media server that delays
each response by ``--delay`` seconds (default 2, the "slow external service"
case). ``first_screen`` lists the responses a browser pulls for the film detail
before any user interaction.
"""
from __future__ import annotations

import argparse
import json
import os
import sqlite3
import statistics
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
TEMP = tempfile.TemporaryDirectory(prefix='route-c-perf-')
os.environ['JAVSP_WEB_DATA_DIR'] = TEMP.name
os.environ['JAVSP_VENDOR_DIR'] = str(ROOT / 'vendor' / 'JavSP')
sys.path.insert(0, str(ROOT))

from fastapi.testclient import TestClient  # noqa: E402

from javsp_web import media, storage, task_store  # noqa: E402

TASK_ID = 'perf-detail-001'
LIBRARY_ID = 'perf-library-001'
CODE = 'ABC-123'
DATA = Path(TEMP.name)
MEDIA_ROOT = DATA / 'media' / 'movies'
FOLDER = MEDIA_ROOT / CODE


class SlowMediaHandler(BaseHTTPRequestHandler):
    delay = 2.0
    hits: list[tuple[str, float]] = []

    def log_message(self, *args):  # keep the measurement output clean
        pass

    def do_GET(self):
        started = time.perf_counter()
        time.sleep(self.delay)
        path = self.path.split('?', 1)[0]
        if path.endswith('/Library/VirtualFolders'):
            body = [{'ItemId': 'movies', 'Name': 'Movies', 'Locations': [MEDIA_ROOT.as_posix()]}]
        elif path.endswith('/Items'):
            body = {'Items': [{'Id': 'item-1', 'Path': (FOLDER / 'video.mkv').as_posix()}],
                    'TotalRecordCount': 1}
        elif path.endswith('/System/Info'):
            body = {'Id': 'server-1'}
        else:
            body = {}
        payload = json.dumps(body).encode()
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)
        type(self).hits.append((path, time.perf_counter() - started))


def artwork(path: Path, size: tuple[int, int], number: int) -> None:
    from PIL import Image, ImageDraw

    image = Image.new('RGB', size, '#191b3f')
    draw = ImageDraw.Draw(image)
    for band in range(12):
        draw.rectangle((0, size[1] * band / 12, size[0], size[1] * (band + 1) / 12),
                       fill='#ad81d9' if (band + number) % 2 else '#191b3f')
    path.parent.mkdir(parents=True, exist_ok=True)
    image.save(path, quality=88)


def record(task_id: str, *, with_task_row: bool) -> dict:
    video = FOLDER / 'video.mkv'
    item = {
        'id': task_id, 'status': 'succeeded', 'task_type': 'scrape', 'source': 'manual',
        'name': f'{CODE} fixture', 'title': f'{CODE} fixture', 'file_name': video.name,
        'input_directory': str(video), 'input_files': [str(video)],
        'cover_count': 1, 'fanart_count': 3,
        'created_at': '2026-12-12T09:00:00+08:00', 'finished_at': '2026-12-12T09:05:00+08:00',
        'file_organizer': {'organized_files': [str(video)]},
        'progress': {'metadata': {'dvdid': CODE, 'title': f'{CODE} fixture', 'actress': ['A', 'B'],
                                  'producer': 'Studio', 'publish_date': '2026-12-01', 'duration': 120},
                     'output': {'save_dir': str(FOLDER), 'poster_file': str(FOLDER / 'poster.jpg'),
                                'fanart_file': str(FOLDER / 'fanart.jpg')},
                     'images': {'cover_status': 'completed'}},
        'log_tail': [],
    }
    if with_task_row:
        with task_store.connection() as db:
            task_store._write(db, item)
    else:
        task_store.catalog_discovery(item)
    return item


def seed() -> None:
    FOLDER.mkdir(parents=True)
    (FOLDER / 'video.mkv').write_bytes(b'fixture')
    artwork(FOLDER / 'poster.jpg', (420, 600), 1)
    artwork(FOLDER / 'fanart.jpg', (1600, 900), 2)
    for index in range(3):
        artwork(FOLDER / 'extrafanart' / f'{index}.jpg', (1200, 675), 3 + index)
    # A generation-owned preview replaced by the manual preview.jpg below: the
    # detail page serves it as "done" without any sidecar state.
    artwork(FOLDER / 'preview.jpg', (1920, 3000), 9)
    record(TASK_ID, with_task_row=True)
    record(LIBRARY_ID, with_task_row=False)
    storage.save_media_servers([{
        'id': 'perf-server', 'name': 'Perf', 'type': 'jellyfin', 'url': 'http://127.0.0.1:1',
        'external_url': 'https://play.test/jellyfin', 'api_key': 'perf-secret', 'libraries': ['movies'],
    }])


def traced(fn):
    statements: list[str] = []
    real_connect = sqlite3.connect

    def connect(*args, **kwargs):
        connection = real_connect(*args, **kwargs)
        connection.set_trace_callback(statements.append)
        return connection

    with patch.object(sqlite3, 'connect', connect):
        result = fn()
    return result, statements


def detail_variants():
    """Both ``_film_detail`` bodies; only the added_at line differs."""
    from javsp_web import collection as collection_judge
    from javsp_web.task_store import catalog_added_at, catalog_detail
    from javsp_web.tasks import get_task

    def eager(task_id):
        item = get_task(task_id) or catalog_detail(task_id)
        if item is not None:
            item.setdefault('added_at', catalog_added_at(task_id))
        return collection_judge.enrich_item(item) if item else None

    def explicit(task_id):
        item = get_task(task_id) or catalog_detail(task_id)
        if item is not None and 'added_at' not in item:
            item['added_at'] = catalog_added_at(task_id)
        return collection_judge.enrich_item(item) if item else None

    return eager, explicit


def percentile(values: list[float], fraction: float) -> float:
    ordered = sorted(values)
    index = min(len(ordered) - 1, max(0, round(fraction * (len(ordered) - 1))))
    return round(ordered[index], 2)


def timed(fn, repeats: int) -> dict:
    samples = []
    result = None
    for _ in range(repeats):
        started = time.perf_counter()
        result = fn()
        samples.append((time.perf_counter() - started) * 1000)
    return {'runs': repeats, 'p50_ms': round(statistics.median(samples), 2),
            'p95_ms': percentile(samples, 0.95), 'min_ms': round(min(samples), 2),
            'max_ms': round(max(samples), 2), 'result': result}


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument('--label', default='run')
    parser.add_argument('--delay', type=float, default=2.0)
    parser.add_argument('--repeats', type=int, default=30)
    args = parser.parse_args()

    seed()
    SlowMediaHandler.delay = args.delay
    fake = ThreadingHTTPServer(('127.0.0.1', 0), SlowMediaHandler)
    threading.Thread(target=fake.serve_forever, daemon=True).start()
    storage.save_media_servers([{
        'id': 'perf-server', 'name': 'Perf', 'type': 'jellyfin',
        'url': f'http://127.0.0.1:{fake.server_address[1]}',
        'external_url': 'https://play.test/jellyfin', 'api_key': 'perf-secret', 'libraries': ['movies'],
    }])

    eager, explicit = detail_variants()
    report: dict = {'label': args.label, 'delay_seconds': args.delay, 'added_at': {}}
    for task_id in (TASK_ID, LIBRARY_ID):
        # Warm-up: the first detail read syncs fanart counts (one extra write),
        # which would otherwise be charged to whichever variant runs first.
        eager(task_id)
        eager_item, eager_sql = traced(lambda: eager(task_id))
        explicit_item, explicit_sql = traced(lambda: explicit(task_id))
        report['added_at'][task_id] = {
            'record_has_added_at': 'added_at' in (explicit_item or {}),
            'returned_added_at': (explicit_item or {}).get('added_at'),
            'eager_sql_statements': len(eager_sql),
            'explicit_sql_statements': len(explicit_sql),
            'eager_redundant_added_at_reads': sum('SELECT summary FROM library_films' in sql for sql in eager_sql),
            'explicit_redundant_added_at_reads': sum('SELECT summary FROM library_films' in sql for sql in explicit_sql),
        }

    with patch('threading.Thread.start'):
        from javsp_web import server
    app = server.app
    overrides = {server.current_user: lambda: {'username': 'admin', 'role': 'admin'},
                 server.require_operator: lambda: {'username': 'admin', 'role': 'admin'}}
    with patch.dict(app.dependency_overrides, overrides):
        client = TestClient(app)
        detail = timed(lambda: client.get(f'/api/tasks/{TASK_ID}'), args.repeats)
        assert detail['result'].status_code == 200, detail['result'].text
        status = timed(lambda: client.get(f'/api/tasks/{TASK_ID}/preview/status'), args.repeats)

        media.clear_catalog_cache()
        SlowMediaHandler.hits.clear()
        started = time.perf_counter()
        first_playback = client.get(f'/api/tasks/{TASK_ID}/playback')
        first_playback_ms = round((time.perf_counter() - started) * 1000, 2)
        cold_hits = len(SlowMediaHandler.hits)
        SlowMediaHandler.hits.clear()
        playback = timed(lambda: client.get(f'/api/tasks/{TASK_ID}/playback'), args.repeats)
        hot_hits = len(SlowMediaHandler.hits) / max(1, args.repeats)

        def fetch(path):
            response = client.get(path)
            return {'status': response.status_code, 'bytes': len(response.content)}

        first_screen = {
            'detail_json': fetch(f'/api/tasks/{TASK_ID}'),
            'backdrop_1280': fetch(f'/api/tasks/{TASK_ID}/backdrop?width=1280'),
            'cover_thumbnail': fetch(f'/api/tasks/{TASK_ID}/cover/0?thumbnail=true&width=320'),
            'stills': [fetch(f'/api/tasks/{TASK_ID}/fanart/{index}?width=320') for index in range(3)],
            'preview_status': fetch(f'/api/tasks/{TASK_ID}/preview/status'),
            'preview_sheet': fetch(f'/api/tasks/{TASK_ID}/preview'),
        }
        detail_result = detail['result']
        detail_bytes = len(detail_result.content)
        detail_preview_status = detail_result.json().get('preview_status')

    client.close()
    fake.shutdown()

    def total(section: dict, keys) -> int:
        return sum(int(section[key]['bytes']) for key in keys if section[key]['status'] == 200)

    report.update({
        'task': {'id': TASK_ID, 'detail_preview_status': detail_preview_status},
        'detail_request': {key: value for key, value in detail.items() if key != 'result'},
        'detail_json_bytes': detail_bytes,
        'preview_status_request': {key: value for key, value in status.items() if key != 'result'},
        'playback': {'first_request_ms': first_playback_ms, 'first_upstream_calls': cold_hits,
                     'hot_p95_ms': playback['p95_ms'],
                     'hot_upstream_calls_per_request': round(hot_hits, 2),
                     'status_code': first_playback.status_code},
        'bytes': {name: {'status': item['status'], 'bytes': item['bytes']}
                  for name, item in first_screen.items() if name != 'stills'},
        'first_screen_bytes': {
            'without_preview_sheet': total(first_screen, ('detail_json', 'backdrop_1280', 'cover_thumbnail'))
            + sum(item['bytes'] for item in first_screen['stills']),
            'with_preview_sheet': total(first_screen, ('detail_json', 'backdrop_1280', 'cover_thumbnail',
                                                       'preview_sheet'))
            + sum(item['bytes'] for item in first_screen['stills']),
        },
    })
    print(json.dumps(report, ensure_ascii=False, indent=2))


if __name__ == '__main__':
    main()