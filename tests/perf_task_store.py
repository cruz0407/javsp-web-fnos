"""Measure the route-D task-store hot paths on an isolated synthetic database.

Usage: python tests/perf_task_store.py --out docs/superpowers/reports/2026-12-13-nas-v2/D/baseline.json

The script seeds 9, 1,000 and 10,000 rows with the real summary/payload shape,
then reports medians for selection, batch clear, active records and writes.
It never touches the configured data directory.
"""
from argparse import ArgumentParser
from contextlib import contextmanager
import json
import os
from pathlib import Path
import statistics
import sys
import tempfile
import threading
import time

ROOT = Path(__file__).resolve().parents[1]
TEMP = tempfile.TemporaryDirectory()
os.environ['JAVSP_WEB_DATA_DIR'] = TEMP.name
sys.path.insert(0, str(ROOT))
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp_web import storage, task_actions, task_store, tasks  # noqa: E402


def task_item(index, status='succeeded', flagged=False):
    folder = f'/mnt/media/ABC-{index:05d}'
    return {
        'id': f'task-{index:05d}', 'status': status, 'task_type': 'scrape',
        'created_at': f'2026-12-{(index % 28) + 1:02d}T{(index // 28) % 24:02d}:00:00Z',
        'finished_at': '2026-12-01T00:00:00Z', 'input_directory': folder + '/ABC.mp4',
        'input_files': [folder + '/ABC.mp4'], 'file_name': 'ABC.mp4',
        'preset_id': 'default', 'preset_name': '默认预设', 'source': 'manual',
        'size_bytes': 4 * 1024 ** 3, 'title': f'标题 {index}', 'cover_count': 1,
        'fanart_count': 6, 'has_artwork_sources': True, 'image_retry_running': flagged,
        'file_organizer': {'organized_files': [folder + '/ABC.mp4']},
        'progress': {
            'metadata': {'title': f'标题 {index}', 'plot': '剧情梗概' * 160,
                         'dvdid': f'ABC-{index:05d}', 'actress': ['演员甲', '演员乙'],
                         'producer': '片商', 'publish_date': '2026-01-01', 'series': '系列'},
            'output': {'save_dir': folder}, 'stages': {}, 'crawlers': {},
            'crawler_details': {}, 'images': {}, 'subtitles': {},
        },
        'log_tail': [],
    }


def build_rows(count, active=0):
    summary = tasks.summary_for_storage(task_item(0))
    payload = {key: value for key, value in task_item(0).items() if key not in {'log_tail', 'list_summary'}}
    rows = []
    for index in range(count):
        status = 'running' if index < active else 'succeeded'
        summary_row = json.loads(json.dumps(summary))
        summary_row.update(id=f'task-{index:05d}', status=status,
                           created_at=f'2026-12-{(index % 28) + 1:02d}T{(index // 28) % 24:02d}:00:00Z')
        payload_row = dict(payload, id=f'task-{index:05d}', status=status)
        rows.append((f'task-{index:05d}', summary_row['created_at'],
                     json.dumps(payload_row, ensure_ascii=False, separators=(',', ':')),
                     json.dumps(summary_row, ensure_ascii=False, separators=(',', ':')),
                     status, 'output:/mnt/media'))
    return rows


def seed(count, active=0):
    rows = build_rows(count, active)
    with task_store.connection() as db:
        db.execute('DELETE FROM tasks')
        db.executemany('INSERT INTO tasks(id,created_at,payload,summary,status,group_key) VALUES(?,?,?,?,?,?)', rows)
    return rows


def median_ms(function, repeats=5):
    values = []
    for _ in range(repeats):
        start = time.perf_counter()
        result = function()
        values.append((time.perf_counter() - start) * 1000)
    return round(statistics.median(values), 3), result


@contextmanager
def traced():
    """Collect the SQL the store actually executes, independent of the implementation."""
    statements = []
    real_connection = task_store.connection

    @contextmanager
    def wrapper():
        with real_connection() as db:
            db.set_trace_callback(statements.append)
            try:
                yield db
            finally:
                db.set_trace_callback(None)

    task_store.connection = wrapper
    try:
        yield statements
    finally:
        task_store.connection = real_connection


def plans(statements):
    result = []
    for sql in statements:
        if not sql.lstrip().upper().startswith('SELECT'):
            continue
        with task_store.connection() as db:
            result.append({'sql': ' '.join(sql.split()), 'plan': [tuple(row) for row in db.execute('EXPLAIN QUERY PLAN ' + sql)]})
    return result


def lock_block_ms():
    """How long a competing thread waits for tasks._lock while active_records reads the DB."""
    real_connection = task_store.connection
    reading = threading.Event()
    release = threading.Event()

    @contextmanager
    def slow_connection():
        reading.set()
        release.wait(5)
        with real_connection() as db:
            yield db

    def run():
        task_actions.active_records()

    worker = threading.Thread(target=run)
    original = task_store.connection
    task_store.connection = slow_connection
    try:
        worker.start()
        reading.wait(5)
        start = time.perf_counter()
        acquired = tasks._lock.acquire(timeout=2)
        blocked = (time.perf_counter() - start) * 1000
        if acquired:
            tasks._lock.release()
        release.set()
        worker.join(5)
    finally:
        task_store.connection = original
    assert not worker.is_alive()
    return round(blocked, 3)


def main():
    import sqlite3

    parser = ArgumentParser()
    parser.add_argument('--out', required=True)
    args = parser.parse_args()
    output = {'label': Path(args.out).stem, 'sqlite': sqlite3.sqlite_version}

    output['selection'] = {}
    for count in (9, 1000, 10000):
        seed(count)
        elapsed, result = median_ms(lambda: task_store.selection())
        with traced() as statements:
            task_store.selection()
        output['selection'][str(count)] = {
            'ms': elapsed, 'total': result['total'], 'statements': plans(statements),
        }
    with task_store.connection() as db:
        output['selection']['10000']['summary_bytes'] = db.execute('SELECT sum(length(summary)) FROM tasks').fetchone()[0]
        output['selection']['10000']['payload_bytes'] = db.execute('SELECT sum(length(payload)) FROM tasks').fetchone()[0]
    seed(10000)
    with traced() as statements:
        task_store.selection(status='succeeded')
    output['selection']['10000']['status_filter_statements'] = plans(statements)

    ids = [f'task-{index:05d}' for index in range(61)]
    seed(61)
    with task_store.connection() as db:
        payload_bytes = db.execute('SELECT sum(length(payload)) FROM tasks WHERE id IN (SELECT value FROM json_each(?))',
                                   (json.dumps(ids),)).fetchone()[0]
    delete_times = []
    for _ in range(5):
        seed(61)
        start = time.perf_counter()
        result = task_store.delete_selected(ids)
        delete_times.append((time.perf_counter() - start) * 1000)
    seed(61)
    with traced() as statements:
        task_store.delete_selected(ids)
    output['delete_61'] = {'ms': round(statistics.median(delete_times), 3),
                           'deleted': len(result['deleted_ids']), 'payload_bytes': payload_bytes,
                           'statements': plans(statements)}

    output['active_records'] = {}
    for count in (9, 1000, 10000):
        seed(count, active=9)
        elapsed, result = median_ms(lambda: task_actions.active_records())
        with traced() as statements:
            task_actions.active_records()
        output['active_records'][str(count)] = {
            'ms': elapsed, 'returned': len(result), 'lock_block_ms': lock_block_ms(),
            'statements': plans(statements),
        }

    items = [task_item(index) for index in range(61)]
    start = time.perf_counter()
    task_store.upsert_many(items)
    output['write_61_ms'] = round((time.perf_counter() - start) * 1000, 3)
    items = [task_item(index) for index in range(1000)]
    start = time.perf_counter()
    task_store.upsert_many(items)
    output['write_1000_ms'] = round((time.perf_counter() - start) * 1000, 3)

    with task_store.connection() as db:
        output['indexes'] = [row[0] for row in db.execute(
            "SELECT name FROM sqlite_master WHERE type='index' AND tbl_name='tasks' ORDER BY name")]
    output['db_bytes'] = storage.TASKS_DB_FILE.stat().st_size if storage.TASKS_DB_FILE.exists() else 0
    Path(args.out).parent.mkdir(parents=True, exist_ok=True)
    Path(args.out).write_text(json.dumps(output, ensure_ascii=False, indent=2), encoding='utf-8')
    print(json.dumps(output, ensure_ascii=False, indent=2))


if __name__ == '__main__':
    main()