"""SQLite task records, separate logs and small indexed list summaries."""
import json
import logging
import os
import shutil
import sqlite3
import threading
import time
from contextlib import contextmanager, suppress
from pathlib import Path

from .scrape_status import VIDEO_EXTENSIONS
from .series_prefix import series_prefix
from .timeutils import now_iso, timestamp

_init_lock = threading.RLock()
_ready = set()
_ADDED_META = 'film_added_v1'
# Only a completed scrape proves the film entered the library. Copy, preview and
# artwork repair inherit the identity's first entry instead of moving it.
_ESTABLISHING_TASK_TYPES = {'', 'scrape'}


def _dump(value):
    return json.dumps(value, ensure_ascii=False, separators=(',', ':'))


def film_keys(item):
    """Durable identity keys for a library record: its concrete videos, else folder and number."""
    progress = item.get('progress') or {}
    organizer = item.get('file_organizer') or {}
    keys = []
    for value in [*(organizer.get('organized_files') or []), *(item.get('input_files') or []),
                  *(organizer.get('original_files') or []), item.get('input_directory')]:
        normalized = normalize_path(value)
        if normalized and Path(normalized).suffix.lower() in VIDEO_EXTENSIONS:
            keys.append('file:' + normalized)
    if not keys:
        folder = normalize_path((progress.get('output') or {}).get('save_dir'))
        identifier = str((progress.get('metadata') or {}).get('dvdid') or '').strip().upper()
        if folder and identifier:
            keys.append('film:' + folder + '|' + identifier)
    return list(dict.fromkeys(keys))


def _remember_added(db, keys, added_at, source, film_id):
    db.executemany('INSERT OR IGNORE INTO film_added(film_key,added_at,source,first_id) VALUES(?,?,?,?)',
                   [(key, added_at, source, str(film_id)) for key in keys])


def _record_added_at(db, item, keys, *, observe=False):
    """First library entry for this identity; an existing identity is never re-dated."""
    if not keys:
        return ''
    stored = [row[0] for key in keys for row in db.execute(
        'SELECT added_at FROM film_added WHERE film_key=?', (key,))]
    if stored:
        return min((value for value in stored if value), key=lambda value: timestamp(value) or 0.0, default='')
    if not observe and (item.get('status') != 'succeeded'
                        or str(item.get('task_type') or '') not in _ESTABLISHING_TASK_TYPES):
        return ''
    added_at = now_iso() if observe else str(item.get('finished_at') or '')
    if not timestamp(added_at):
        return ''
    _remember_added(db, keys, added_at, 'discovery' if observe else 'scrape', item.get('id'))
    return added_at


def _write(db, item):
    from .tasks import summary_for_storage
    task_id = str(item['id'])
    summary = summary_for_storage(item)
    payload = {key: value for key, value in item.items() if key not in {'log_tail', 'list_summary'}}
    output = str((summary.get('progress') or {}).get('output', {}).get('save_dir') or '')
    if output and item.get('status') == 'succeeded' and item.get('task_type', 'scrape') != 'scan':
        payload['fanart_count'] = summary['fanart_count']
    keys = film_keys(item) if item.get('status') == 'succeeded' else []
    if keys:
        summary['added_at'] = _record_added_at(db, item, keys)
    group = ('output:' + output.lower()) if output else 'input:' + str(item.get('input_directory') or task_id).lower()
    db.execute('''INSERT INTO tasks(id, created_at, payload, summary, status, group_key)
        VALUES(?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET
        created_at=excluded.created_at, payload=excluded.payload, summary=excluded.summary,
        status=excluded.status, group_key=excluded.group_key''',
        (task_id, str(item.get('created_at') or ''), _dump(payload), _dump(summary), str(item.get('status') or ''), group))
    db.execute('INSERT INTO task_logs(id, lines) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET lines=excluded.lines',
               (task_id, _dump(item.get('log_tail') or [])))
    if item.get('status') == 'succeeded' and item.get('task_type', 'scrape') != 'scan' and (
        output or summary.get('title') or summary.get('cover_count') or summary.get('fanart_count')
    ):
        db.execute('INSERT OR REPLACE INTO library_films VALUES (?, ?, ?)', (task_id, _dump(summary), _dump(payload)))
        _touch_library(db)


_generation_lock = threading.Lock()
_generation = 0
_LIBRARY_REVISION_KEY = 'library_revision_v1'
_metrics_lock = threading.Lock()
_metrics_cache: tuple[str, float, int, dict] | None = None
_METRICS_TTL = 0.5


def _bump_generation():
    global _generation
    with _generation_lock:
        _generation += 1


def _current_generation():
    with _generation_lock:
        return _generation


def _touch_library(db):
    """Durable counter: every write that changes library_films bumps it, for every process."""
    db.execute('INSERT OR IGNORE INTO task_store_meta VALUES(?,?)', (_LIBRARY_REVISION_KEY, '0'))
    db.execute('UPDATE task_store_meta SET value=CAST(value AS INTEGER)+1 WHERE key=?', (_LIBRARY_REVISION_KEY,))


def catalog_revision():
    """Cheap signature of the persisted film catalog for caches keyed on its content.

    The counter lives in the database, so a write by any process (a finished scrape,
    an artwork edit, a deletion) invalidates the cache while task progress writes
    for an unrelated running scrape do not.
    """
    from .storage import TASKS_DB_FILE
    path = str(TASKS_DB_FILE)
    try:
        with connection() as db:
            row = db.execute('SELECT value FROM task_store_meta WHERE key=?', (_LIBRARY_REVISION_KEY,)).fetchone()
    except sqlite3.Error:
        return (path, -1)
    return (path, int(row[0]) if row else 0)


def catalog_metrics():
    """Workspace totals, coalesced for half a second so polling during a scrape stays cheap."""
    global _metrics_cache
    from .storage import TASKS_DB_FILE
    path = str(TASKS_DB_FILE)
    now = time.monotonic()
    generation = _current_generation()
    cached = _metrics_cache
    if cached and cached[0] == path and cached[1] > now and cached[2] == generation:
        return dict(cached[3])
    with connection() as db:
        value = _metrics(db)
    with _metrics_lock:
        _metrics_cache = (path, now + _METRICS_TTL, generation, value)
    return dict(value)


def _harden_db_files(path):
    for suffix in ("", "-wal", "-shm", "-journal"):
        with suppress(OSError):
            os.chmod(str(path) + suffix, 0o600)


@contextmanager
def connection():
    from .storage import TASKS_DB_FILE, TASKS_FILE
    TASKS_DB_FILE.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    _harden_db_files(TASKS_DB_FILE)
    key = str(TASKS_DB_FILE.resolve())
    db = sqlite3.connect(TASKS_DB_FILE, timeout=30)
    _harden_db_files(TASKS_DB_FILE)
    db.row_factory = sqlite3.Row
    db.create_function('casefold', 1, lambda value: str(value or '').casefold(), deterministic=True)
    try:
        with _init_lock:
            if key not in _ready or not db.execute("SELECT 1 FROM sqlite_master WHERE name='task_store_meta'").fetchone():
                db.execute('PRAGMA journal_mode=WAL')
                db.execute('PRAGMA foreign_keys=ON')
                db.execute('BEGIN IMMEDIATE')
                db.execute('CREATE TABLE IF NOT EXISTS task_store_meta (key TEXT PRIMARY KEY, value TEXT)')
                db.execute('CREATE TABLE IF NOT EXISTS tasks (id TEXT PRIMARY KEY, created_at TEXT NOT NULL, payload TEXT NOT NULL)')
                columns = {row['name'] for row in db.execute('PRAGMA table_info(tasks)')}
                for name in ('summary', 'status', 'group_key'):
                    if name not in columns:
                        db.execute(f"ALTER TABLE tasks ADD COLUMN {name} TEXT NOT NULL DEFAULT ''")
                db.execute('CREATE TABLE IF NOT EXISTS task_logs (id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE, lines TEXT NOT NULL)')
                db.execute('CREATE INDEX IF NOT EXISTS tasks_created ON tasks(created_at DESC, id)')
                db.execute('CREATE INDEX IF NOT EXISTS tasks_status ON tasks(status, created_at, id)')
                db.execute('CREATE TABLE IF NOT EXISTS library_films (id TEXT PRIMARY KEY, summary TEXT NOT NULL, payload TEXT NOT NULL)')
                # First library entry per film identity; survives re-scrapes, previews,
                # retries and task-history cleanup. An empty added_at pins identities
                # whose early history cannot prove a first entry.
                db.execute('''CREATE TABLE IF NOT EXISTS film_added (
                    film_key TEXT PRIMARY KEY,
                    added_at TEXT NOT NULL DEFAULT '',
                    source TEXT NOT NULL DEFAULT '',
                    first_id TEXT NOT NULL DEFAULT ''
                )''')
                # Collection judgment is a sidecar keyed by stable film identity; existing
                # records start empty and are evaluated lazily on read.
                db.execute('''CREATE TABLE IF NOT EXISTS film_collection (
                    film_key TEXT PRIMARY KEY,
                    manual_state TEXT NOT NULL DEFAULT '',
                    auto_state TEXT NOT NULL DEFAULT '',
                    auto_rule TEXT NOT NULL DEFAULT '',
                    auto_reason TEXT NOT NULL DEFAULT '',
                    auto_confidence REAL,
                    auto_at TEXT NOT NULL DEFAULT '',
                    manual_at TEXT NOT NULL DEFAULT '',
                    updated_at TEXT NOT NULL DEFAULT ''
                )''')
                if not db.execute("SELECT 1 FROM task_store_meta WHERE key='json_imported'").fetchone():
                    if not db.execute('SELECT 1 FROM tasks LIMIT 1').fetchone() and TASKS_FILE.exists():
                        # Fail closed: corrupt or duplicate-ID history must not become an empty store.
                        raw = TASKS_FILE.read_text(encoding='utf-8')
                        items = json.loads(raw)
                        if not isinstance(items, list) or any(not isinstance(item, dict) or not item.get('id') for item in items):
                            raise ValueError('tasks.json 格式无效，已停止数据库迁移')
                        if len({item['id'] for item in items}) != len(items):
                            raise ValueError('tasks.json 有重复任务 ID，已停止数据库迁移')
                        if items:
                            backup = TASKS_FILE.with_name('tasks.pre-sqlite.json')
                            if not backup.exists():
                                with backup.open('xb') as target, TASKS_FILE.open('rb') as source:
                                    shutil.copyfileobj(source, target)
                                with suppress(OSError):
                                    os.chmod(backup, 0o600)
                            for item in items:
                                _write(db, item)
                    db.execute("INSERT INTO task_store_meta VALUES('json_imported','1')")
                for row in db.execute("SELECT payload FROM tasks WHERE summary='' ").fetchall():
                    _write(db, json.loads(row['payload']))
                if not db.execute("SELECT 1 FROM task_store_meta WHERE key='library_films_imported'").fetchone():
                    db.execute("""INSERT OR IGNORE INTO library_films SELECT id,summary,payload FROM tasks
                        WHERE status='succeeded' AND coalesce(json_extract(payload,'$.task_type'),'scrape')!='scan'
                        AND (json_extract(summary,'$.progress.output.save_dir')!='' OR json_extract(summary,'$.title')!=''
                             OR json_extract(summary,'$.cover_count')>0 OR json_extract(summary,'$.fanart_count')>0)""")
                    db.execute("INSERT INTO task_store_meta VALUES('library_films_imported','1')")
                    _touch_library(db)
                if not db.execute("SELECT 1 FROM task_store_meta WHERE key=?", (_ADDED_META,)).fetchone():
                    migrate_film_added(db)
                # Route D covering indexes. ``selection`` only needs five scalars, and
                # active reads are a few rows in a large archive: the first index keeps
                # the default selection scan off the multi-KB summaries, the partial
                # index finds image-retry rows without scanning every payload.
                # Both are additive and reversible with DROP INDEX.
                db.execute('''CREATE INDEX IF NOT EXISTS tasks_selection ON tasks(
                    created_at DESC, id, status,
                    json_extract(summary,'$.task_type'),
                    coalesce(json_extract(summary,'$.image_retry_running'),0),
                    coalesce(json_extract(summary,'$.google_cover_search_running'),0))''')
                db.execute('''CREATE INDEX IF NOT EXISTS tasks_active_flags ON tasks(id)
                    WHERE coalesce(json_extract(summary,'$.image_retry_running'),0)=1
                    OR coalesce(json_extract(summary,'$.google_cover_search_running'),0)=1''')
                if not db.execute("SELECT 1 FROM task_store_meta WHERE key='sources_migrated'").fetchone():
                    from .storage import list_auto_scrape_schedules, load_auto_scrape_history
                    sources = {str(task_id): 'schedule' for schedule in list_auto_scrape_schedules()
                               for run in schedule.get('runs') or [] for task_id in run.get('task_ids') or []}
                    sources.update({str(task_id): 'download' for entry in load_auto_scrape_history().values()
                                    if isinstance(entry, dict) for task_id in entry.get('task_ids') or []})
                    for row in db.execute("SELECT id,payload,summary FROM tasks WHERE json_extract(summary,'$.source') IS NULL").fetchall():
                        payload, summary = json.loads(row['payload']), json.loads(row['summary'])
                        payload['source'] = summary['source'] = sources.get(row['id'], 'manual')
                        db.execute('UPDATE tasks SET payload=?,summary=? WHERE id=?', (_dump(payload), _dump(summary), row['id']))
                    db.execute("INSERT INTO task_store_meta VALUES('sources_migrated','1')")
                db.commit()
                _harden_db_files(TASKS_DB_FILE)
                _ready.add(key)
        db.execute('PRAGMA foreign_keys=ON')
        yield db
        db.commit()
    except BaseException:
        db.rollback()
        raise
    finally:
        if db.total_changes:
            _bump_generation()
        db.close()


def load(ids=None):
    with connection() as db:
        if ids is not None and not ids:
            return []
        where = ' WHERE t.id IN (' + ','.join('?' for _ in ids) + ')' if ids is not None else ''
        rows = db.execute('SELECT t.payload,l.lines FROM tasks t LEFT JOIN task_logs l ON l.id=t.id' + where + ' ORDER BY t.created_at,t.id', tuple(ids or [])).fetchall()
        return [json.loads(row['payload']) | {'log_tail': json.loads(row['lines'] or '[]')} for row in rows]


def recoverable():
    with connection() as db:
        rows = db.execute("""SELECT t.payload,l.lines FROM tasks t LEFT JOIN task_logs l ON l.id=t.id
            WHERE t.status IN ('queued','running') OR json_extract(t.payload,'$.image_retry_running')=1
            OR json_extract(t.payload,'$.google_cover_search_running')=1 ORDER BY t.created_at,t.id""").fetchall()
        return [json.loads(row['payload']) | {'log_tail': json.loads(row['lines'] or '[]')} for row in rows]


def upsert(item):
    with connection() as db:
        _write(db, item)


def upsert_many(items):
    with connection() as db:
        for item in items:
            _write(db, item)


def replace(items):
    with connection() as db:
        db.execute('DELETE FROM tasks')
        for item in items:
            _write(db, item)


def completed_ids():
    with connection() as db:
        return [row['id'] for row in db.execute("SELECT id FROM tasks WHERE status='succeeded' ORDER BY created_at,id")]


def failed_ids():
    with connection() as db:
        return [row['id'] for row in db.execute("SELECT id FROM tasks WHERE status='failed' ORDER BY created_at,id")]


def delete_idle(ids, status):
    with connection() as db:
        rows = db.execute('''DELETE FROM tasks WHERE status=?
            AND id IN (SELECT value FROM json_each(?))
            AND NOT coalesce(json_extract(payload,'$.image_retry_running'),0)
            AND NOT coalesce(json_extract(payload,'$.google_cover_search_running'),0)
            RETURNING id, json_extract(payload,'$.config_path')''', (status, _dump(ids))).fetchall()
        return dict(rows)


def delete_selected(ids, active_ids=()):
    """Delete only the requested idle terminal records; report why each ID was kept."""
    ids = list(dict.fromkeys(str(task_id) for task_id in ids))
    if not ids:
        return {'deleted_ids': [], 'skipped': [], 'config_paths': {}}
    active = {str(task_id) for task_id in active_ids}
    with connection() as db:
        # Selection writes the same task_type and retry flags into summary and payload.
        # Read the smaller summary projection here; the DELETE below still revalidates
        # every guard against the payload, which is the authoritative write boundary.
        rows = db.execute("""SELECT id,status,
            json_extract(summary,'$.task_type','$.image_retry_running','$.google_cover_search_running') AS flags
            FROM tasks WHERE id IN (SELECT value FROM json_each(?))""", (_dump(ids),)).fetchall()
        found = {row['id']: row for row in rows}
        eligible, skipped = [], []
        for task_id in ids:
            row = found.get(task_id)
            if not row:
                skipped.append({'id': task_id, 'reason': '记录不存在或已被清除'})
                continue
            if row['status'] in ('queued', 'running'):
                skipped.append({'id': task_id, 'reason': '任务执行中或排队中，不能清除'})
                continue
            if task_id in active:
                skipped.append({'id': task_id, 'reason': '任务进程仍在退出，请稍后再清除'})
                continue
            task_type, image_retry_running, google_cover_search_running = json.loads(
                row['flags'] or '[null,null,null]')
            if image_retry_running or google_cover_search_running:
                skipped.append({'id': task_id, 'reason': '正在补图或搜索封面，不能清除'})
                continue
            if str(task_type or '') == 'media':
                skipped.append({'id': task_id, 'reason': '影片库记录需在影片页维护，不随工作台清除'})
                continue
            if row['status'] not in ('succeeded', 'failed', 'cancelled'):
                skipped.append({'id': task_id, 'reason': '任务状态已变化，不能清除'})
                continue
            eligible.append(task_id)
        deleted, configs = [], {}
        if eligible:
            rows = db.execute('''DELETE FROM tasks WHERE id IN (SELECT value FROM json_each(?))
                AND status IN ('succeeded','failed','cancelled')
                AND NOT coalesce(json_extract(payload,'$.image_retry_running'),0)
                AND NOT coalesce(json_extract(payload,'$.google_cover_search_running'),0)
                AND coalesce(json_extract(payload,'$.task_type'),'')<>'media'
                RETURNING id, json_extract(payload,'$.config_path')''', (_dump(eligible),)).fetchall()
            deleted = [row['id'] for row in rows]
            configs = {row['id']: row[1] for row in rows if row[1]}
            deleted_set = set(deleted)
            skipped.extend({'id': task_id, 'reason': '任务状态已变化，未清除'}
                           for task_id in eligible if task_id not in deleted_set)
        return {'deleted_ids': deleted, 'skipped': skipped, 'config_paths': configs}


def delete(task_id):
    with connection() as db:
        return db.execute('DELETE FROM tasks WHERE id=?', (task_id,)).rowcount > 0


def record(task_id, logs=True):
    if logs:
        return next(iter(load([task_id])), None)
    with connection() as db:
        row = db.execute('SELECT payload FROM tasks WHERE id=?', (task_id,)).fetchone()
        return json.loads(row[0]) if row else None


def manual_override_records():
    """Tasks that carry manual metadata, without loading their log history."""
    with connection() as db:
        rows = db.execute(
            "SELECT payload, summary FROM tasks WHERE json_extract(payload,'$.metadata_override') IS NOT NULL"
        ).fetchall()
    return [(json.loads(row['payload']), json.loads(row['summary'] or '{}')) for row in rows]


def children(batch_id):
    """Scan parents list the tasks they created without loading every task log."""
    with connection() as db:
        rows = db.execute('''SELECT summary FROM tasks
            WHERE json_extract(summary,'$.batch_id')=? AND id<>?
            ORDER BY created_at,id''', (str(batch_id), str(batch_id))).fetchall()
        child_items = [json.loads(row['summary']) for row in rows]
        _fill_copy_task_titles(db, child_items)
        return child_items


def catalog():
    with connection() as db:
        rows = db.execute('''SELECT summary, coalesce(json_extract(payload,'$.file_organizer.organized_files'), '[]'),
            coalesce(json_extract(payload,'$.input_files'), '[]'),
            coalesce(json_extract(payload,'$.file_organizer.original_files'), '[]') FROM library_films''')
        items = []
        for summary, organized, inputs, originals in rows:
            item = json.loads(summary)
            item['_video_paths'] = json.loads(organized) or json.loads(inputs) or [item.get('input_directory')]
            item['_original_paths'] = json.loads(originals)
            items.append(item)
        return {'items': items, 'metrics': _metrics(db)}


def delete_catalog_entries(ids):
    with connection() as db:
        removed = sum(db.execute('DELETE FROM library_films WHERE id=?', (film_id,)).rowcount for film_id in ids)
        if removed:
            _touch_library(db)
        return removed


def repair_catalog():
    """Collapse records only when they identify the same concrete video or source."""
    with connection() as db:
        db.execute('BEGIN IMMEDIATE')
        rows = db.execute('SELECT id, summary, payload FROM library_films ORDER BY id').fetchall()
        records = [(row['id'], json.loads(row['summary']), json.loads(row['payload'])) for row in rows]
        records.sort(key=lambda row: (not row[0].startswith('indexed-'), row[1].get('updated_at') or row[1].get('created_at') or ''), reverse=True)
        seen = set()
        duplicates = []
        for film_id, summary, payload in records:
            progress = summary.get('progress') or {}
            folder = normalize_path((progress.get('output') or {}).get('save_dir'))
            source = normalize_path(payload.get('input_directory'))
            files = (payload.get('file_organizer') or {}).get('organized_files') or payload.get('input_files') or []
            if not files and source and folder and source.rpartition('/')[0] == folder:
                files = [source]
            identifier = str((progress.get('metadata') or {}).get('dvdid') or '').casefold()
            keys = {('file', normalize_path(path)) for path in files if path} if folder else set()
            if folder and source and identifier:
                keys.add(('source', folder, source, identifier))
            if seen.intersection(keys):
                duplicates.append(film_id)
            seen.update(keys)
        if duplicates:
            db.executemany('DELETE FROM library_films WHERE id=?', ((film_id,) for film_id in duplicates))
            _touch_library(db)
        return len(duplicates)


def catalog_discovery(item):
    """Persist a durable library record observed without a live task row."""
    return catalog_discovery_many([item])


def catalog_discovery_many(items):
    """Persist several observed records in one transaction (one entry time lookup each)."""
    items = [dict(item) for item in items if item and item.get('id')]
    if not items:
        return 0
    with connection() as db:
        for item in items:
            keys = film_keys(item)
            item['added_at'] = _record_added_at(db, item, keys, observe=True)
            db.execute('INSERT OR REPLACE INTO library_films VALUES (?, ?, ?)',
                       (item['id'], _dump(item), _dump(item)))
        _touch_library(db)
    return len(items)


def update_catalog_copy(film_id, values, *, manual=True):
    """Update title/plot on a durable library record that has no live task row.

    ``manual=True`` records the value as a manual override; the automatic plot
    backfill passes ``manual=False`` so it only refreshes normal metadata and
    keeps any existing manual override untouched.
    """
    with connection() as db:
        row = db.execute('SELECT summary,payload FROM library_films WHERE id=?', (film_id,)).fetchone()
        if not row:
            return None
        summary = json.loads(row['summary'] or '{}')
        payload = json.loads(row['payload'] or '{}')
        progress = summary.setdefault('progress', {})
        metadata = progress.setdefault('metadata', {})
        override = summary.get('metadata_override')
        override = dict(override) if isinstance(override, dict) else {}
        for key in ('title', 'plot'):
            if key not in values:
                continue
            value = str(values.get(key) or '').strip()
            metadata[key] = value
            if manual:
                override[key] = value
            if key == 'title':
                summary['title'] = value
                summary['name'] = value
        if manual:
            summary['metadata_override'] = override
            payload_override = payload.get('metadata_override')
            payload_override = dict(payload_override) if isinstance(payload_override, dict) else {}
            payload_override.update({key: value for key, value in override.items() if key in ('title', 'plot')})
            payload['metadata_override'] = payload_override
        payload_progress = payload.get('progress')
        if isinstance(payload_progress, dict) and isinstance(payload_progress.get('metadata'), dict):
            payload_progress['metadata'].update({key: value for key, value in metadata.items()
                                                 if key in ('title', 'plot')})
        # A manual edit is a recent update, never a new library entry.
        summary['updated_at'] = payload['updated_at'] = now_iso()
        db.execute('UPDATE library_films SET summary=?, payload=? WHERE id=?',
                   (_dump(summary), _dump(payload), film_id))
        _touch_library(db)
        return {'id': film_id, 'summary': summary, 'payload': payload}


def update_catalog_metadata(film_id, metadata_override, progress_metadata=None):
    """Patch editable metadata on a durable library record without a task row."""
    updates = dict(metadata_override or {})
    progress_updates = dict(progress_metadata if progress_metadata is not None else updates)
    with connection() as db:
        row = db.execute('SELECT summary,payload FROM library_films WHERE id=?', (film_id,)).fetchone()
        if not row:
            return None
        summary = json.loads(row['summary'] or '{}')
        payload = json.loads(row['payload'] or '{}')
        override = summary.get('metadata_override')
        override = dict(override) if isinstance(override, dict) else {}
        override.update(updates)
        summary['metadata_override'] = payload['metadata_override'] = override
        for document in (summary, payload):
            progress = document.get('progress')
            if isinstance(progress, dict):
                metadata = progress.get('metadata')
                if not isinstance(metadata, dict):
                    metadata = progress['metadata'] = {}
                metadata.update(progress_updates)
        if 'title' in override:
            value = str(override.get('title') or '')
            summary['title'] = payload['title'] = value
            summary['name'] = payload['name'] = value
        summary['updated_at'] = payload['updated_at'] = now_iso()
        db.execute('UPDATE library_films SET summary=?, payload=? WHERE id=?',
                   (_dump(summary), _dump(payload), film_id))
        _touch_library(db)
        return {'id': film_id, 'summary': summary, 'payload': payload}


def catalog_added_at(film_id):
    with connection() as db:
        row = db.execute('SELECT summary FROM library_films WHERE id=?', (film_id,)).fetchone()
    return json.loads(row[0]).get('added_at', '') if row else ''


def catalog_detail(film_id):
    with connection() as db:
        row = db.execute('SELECT summary,payload FROM library_films WHERE id=?', (film_id,)).fetchone()
        return json.loads(row['payload']) | json.loads(row['summary']) if row else None


def update_fanart_count(film_id, count):
    with connection() as db:
        for table in ('tasks', 'library_films'):
            changed = db.execute(f'''UPDATE {table} SET
                summary=json_set(summary,'$.fanart_count',?,'$.progress.images.fanart_done',?),
                payload=json_set(payload,'$.fanart_count',?)
                WHERE id=? AND (json_extract(summary,'$.fanart_count') IS NOT ?
                    OR json_extract(payload,'$.fanart_count') IS NOT ?)''',
                (count, count, count, film_id, count, count)).rowcount
            if table == 'library_films' and changed:
                _touch_library(db)


def catalog_artwork_record(film_id):
    with connection() as db:
        row = db.execute('SELECT payload FROM library_films WHERE id=?', (film_id,)).fetchone()
        return json.loads(row[0]) if row else None


def catalog_artwork_records(film_ids):
    """Payloads for many film ids in one query, for a scan that must not per-film."""
    ids = list(dict.fromkeys(str(film_id) for film_id in film_ids or [] if film_id))
    if not ids:
        return {}
    found = {}
    with connection() as db:
        for start in range(0, len(ids), 500):
            chunk = ids[start:start + 500]
            rows = db.execute('SELECT id, payload FROM library_films WHERE id IN ('
                              + ','.join('?' for _ in chunk) + ')', chunk).fetchall()
            for row in rows:
                found[row['id']] = json.loads(row['payload'])
    return found


def _fill_copy_task_titles(db, items):
    """Recover a copy task's film title for summaries saved before #201."""
    missing = [item for item in items
               if isinstance(item, dict) and item.get('task_type') == 'copy'
               and not str(item.get('title') or '').strip() and item.get('id')]
    if not missing:
        return
    ids = list(dict.fromkeys(str(item['id']) for item in missing))
    titles = {}
    for start in range(0, len(ids), 500):
        chunk = ids[start:start + 500]
        rows = db.execute(
            "SELECT t.id, coalesce("
            "nullif(trim(coalesce(json_extract(t.payload,'$.title'),'')),''),"
            "nullif(trim(coalesce((SELECT json_extract(f.summary,'$.title') FROM library_films f"
            " WHERE f.id=json_extract(t.payload,'$.library_id')),'')),''),"
            "nullif(trim(coalesce(json_extract(t.payload,'$.progress.metadata.title'),'')),''),'')"
            " FROM tasks t WHERE t.id IN (" + ','.join('?' for _ in chunk) + ")", chunk).fetchall()
        titles.update({row[0]: str(row[1] or '').strip() for row in rows})
    for item in missing:
        title = titles.get(str(item['id']), '')
        if title:
            item['title'] = title


def summaries():
    with connection() as db:
        items = [json.loads(row[0]) for row in db.execute('SELECT summary FROM tasks ORDER BY created_at DESC,id')]
        _fill_copy_task_titles(db, items)
        return items


def repair_artwork_paths():
    """Refresh old missing-cover summaries without holding a DB lock during mount I/O."""
    from .tasks import _resolved_image_output, _artwork_availability
    marker = 'artwork_extensions_v1'
    with connection() as db:
        if db.execute('SELECT 1 FROM task_store_meta WHERE key=?', (marker,)).fetchone():
            return 0
        rows = db.execute("""SELECT id,payload,summary FROM tasks
            WHERE status IN ('succeeded','failed','cancelled')
            AND coalesce(json_extract(payload,'$.image_retry_running'),0)=0
            AND coalesce(json_extract(summary,'$.cover_count'),0)=0
            AND coalesce(json_extract(payload,'$.image_output.poster_file'),'')<>''""").fetchall()
    repaired, conflicts = 0, False
    for row in rows:
        payload, summary = json.loads(row['payload']), json.loads(row['summary'])
        output = _resolved_image_output(payload)
        availability = _artwork_availability(payload | {'fanart_count': summary.get('fanart_count')}, output)
        payload['image_output'] = output
        summary.update(availability)
        updated_payload, updated_summary = _dump(payload), _dump(summary)
        if updated_payload == row['payload'] and updated_summary == row['summary']:
            continue
        with connection() as db:
            # A retry, restore, edit or deletion made during filesystem I/O wins.
            changed = db.execute('UPDATE tasks SET payload=?,summary=? WHERE id=? AND payload=? AND summary=?',
                                 (updated_payload, updated_summary, row['id'], row['payload'], row['summary'])).rowcount
        repaired += changed
        conflicts |= not changed
    if not conflicts:
        with connection() as db:
            db.execute('INSERT OR IGNORE INTO task_store_meta VALUES(?,?)', (marker, '1'))
    return repaired


def start_artwork_path_repair():
    def run():
        try:
            repaired = repair_artwork_paths()
            if repaired:
                logging.info('已修复 %s 条历史任务的封面路径/状态', repaired)
        except Exception:
            logging.exception('历史封面路径修复失败，将在下次启动重试')
    threading.Thread(target=run, name='artwork-path-repair', daemon=True).start()


def run_counts(runs):
    ids = list({str(task_id) for run in runs for task_id in run.get('task_ids') or []})
    statuses = {}
    with connection() as db:
        for start in range(0, len(ids), 500):
            batch = ids[start:start + 500]
            statuses.update(dict(db.execute('SELECT id,status FROM tasks WHERE id IN (' + ','.join('?' for _ in batch) + ')', batch)))
    result = []
    for run in runs:
        counts = dict(total=len(run.get('task_ids') or []), succeeded=0, failed=0, running=0, queued=0)
        for task_id in run.get('task_ids') or []:
            state = statuses.get(str(task_id))
            state = 'failed' if state == 'cancelled' else state
            if state in counts and state != 'total':
                counts[state] += 1
        result.append(run | {'counts': counts})
    return result


# One representative record per film folder; shared by the overview wall and its groups.
_ELIGIBLE = """WITH eligible AS (SELECT id,created_at,summary,status,group_key, json_group_array(id) OVER (PARTITION BY group_key) AS task_ids, row_number() OVER (
    PARTITION BY group_key ORDER BY (status='succeeded') DESC,created_at DESC,id) AS rank
    FROM tasks WHERE status IN ('succeeded','failed','cancelled') AND
    (json_extract(summary,'$.cover_count')>0 OR json_extract(summary,'$.fanart_count')>0 OR json_extract(summary,'$.has_artwork_sources')=1)) """
_YEAR_SQL = ("CASE WHEN substr(trim(coalesce(json_extract(summary,'$.progress.metadata.publish_date'),'')),1,4) GLOB '[0-9][0-9][0-9][0-9]' "
             "THEN substr(trim(coalesce(json_extract(summary,'$.progress.metadata.publish_date'),'')),1,4) ELSE '' END")
_SAVE_DIR_SQL = "rtrim(casefold(replace(coalesce(json_extract(summary,'$.progress.output.save_dir'),''),'\\','/')),'/') || '/'"
_DVDID_SQL = "upper(trim(coalesce(json_extract(summary,'$.progress.metadata.dvdid'),'')))"
GROUP_FIELDS = ('library', 'actress', 'producer', 'year', 'series')
_UNKNOWN_GROUP = {'actress': '未知女优', 'producer': '未知片商', 'year': '未知年份'}


def group_entry(group_by, key, names=None):
    names = names or {}
    if group_by == 'series':
        return {'key': key, 'name': key, 'producer': '', 'count': 0, 'covers': []}
    return {'key': key, 'name': names.get(key) or key or _UNKNOWN_GROUP.get(group_by, '未分类'), 'count': 0, 'covers': []}


def normalize_path(value) -> str:
    return str(value or '').replace('\\', '/').rstrip('/').casefold()


def _film_added_plan(db):
    """Group durable records by film identity and pick provable first-entry evidence."""
    records = []
    for row in db.execute('SELECT id, summary, payload FROM library_films'):
        summary, payload = json.loads(row['summary'] or '{}'), json.loads(row['payload'] or '{}')
        records.append((row['id'], summary, payload, film_keys(payload) or film_keys(summary)))
    parents = list(range(len(records)))

    def find(index):
        while parents[index] != index:
            parents[index] = parents[parents[index]]
            index = parents[index]
        return index

    owner, groups = {}, {}
    for index, (_, _, _, keys) in enumerate(records):
        for key in keys:
            if key in owner:
                first, second = find(index), find(owner[key])
                if first != second:
                    parents[second] = first
            else:
                owner[key] = index
    for index in range(len(records)):
        groups.setdefault(find(index), []).append(index)
    plans = []
    for members in groups.values():
        keys = sorted({key for index in members for key in records[index][3]})
        if not keys:
            continue
        evidence = []
        for index in members:
            film_id, summary, _ = records[index][:3]
            if str(summary.get('status') or '') != 'succeeded' or \
                    str(summary.get('task_type') or '') not in _ESTABLISHING_TASK_TYPES:
                continue
            finished = str(summary.get('finished_at') or '')
            if timestamp(finished):
                evidence.append((timestamp(finished), finished, film_id))
        added_at, first_id = min(evidence)[1:] if evidence else ('', '')
        plans.append({'keys': keys, 'added_at': added_at, 'first_id': first_id, 'members': members})
    identified = sum(1 for plan in plans for _ in plan['members'])
    counts = {
        'records': len(records),
        'groups': len(plans),
        'recovered': sum(1 for plan in plans if plan['added_at']),
        'recovered_records': sum(len(plan['members']) for plan in plans if plan['added_at']),
        'unrecovered': sum(1 for plan in plans if not plan['added_at']),
        'unrecovered_records': sum(len(plan['members']) for plan in plans if not plan['added_at']),
        'unidentified': len(records) - identified,
    }
    return counts, records, plans


def migrate_film_added(db, *, apply=True):
    """Backfill first-entry times from provable successful records; idempotent."""
    counts, records, plans = _film_added_plan(db)
    if not apply:
        return counts
    for plan in plans:
        source = 'migration' if plan['added_at'] else 'migration-unknown'
        db.executemany('''INSERT INTO film_added(film_key,added_at,source,first_id) VALUES(?,?,?,?)
            ON CONFLICT(film_key) DO UPDATE SET added_at=excluded.added_at,
            source=excluded.source, first_id=excluded.first_id''',
                       [(key, plan['added_at'], source, plan['first_id']) for key in plan['keys']])
        for index in plan['members']:
            film_id, summary, _ = records[index][:3]
            if plan['added_at'] == summary.get('added_at', ''):
                continue
            if plan['added_at']:
                summary['added_at'] = plan['added_at']
            else:
                summary.pop('added_at', None)
            db.execute('UPDATE library_films SET summary=? WHERE id=?', (_dump(summary), film_id))
            _touch_library(db)
    db.execute('INSERT OR REPLACE INTO task_store_meta VALUES(?,?)', (_ADDED_META, '1'))
    return counts


def rollback_film_added(db):
    """Remove durable first-entry state; the previous read path ignores it entirely."""
    cleared = 0
    for row in db.execute('SELECT id, summary FROM library_films').fetchall():
        summary = json.loads(row['summary'] or '{}')
        if 'added_at' not in summary:
            continue
        summary.pop('added_at')
        db.execute('UPDATE library_films SET summary=? WHERE id=?', (_dump(summary), row['id']))
        cleared += 1
    if cleared:
        _touch_library(db)
    db.execute('DELETE FROM film_added')
    db.execute('DELETE FROM task_store_meta WHERE key=?', (_ADDED_META,))
    return cleared


def _metrics(db):
    metrics = dict(db.execute("""SELECT count(*) AS total,
        coalesce(sum(status IN ('queued','running')),0) AS running,
        coalesce(sum(status='running'),0) AS executing,
        coalesce(sum(status='queued'),0) AS queued,
        coalesce(sum(status='failed'),0) AS failed,
        coalesce(sum(status='cancelled'),0) AS cancelled,
        coalesce(sum(status='succeeded'),0) AS succeeded
        FROM tasks""").fetchone())
    latest = db.execute('SELECT status FROM tasks ORDER BY created_at DESC,id LIMIT 1').fetchone()
    metrics['latest_status'] = latest[0] if latest else ''
    return metrics


def _group_condition(group_by, group, roots):
    """SQL condition (on a summary column) that keeps one overview group."""
    group = str(group or '').strip()
    if group_by == 'actress':
        if not group:
            return "NOT EXISTS (SELECT 1 FROM json_each(summary,'$.progress.metadata.actress') WHERE trim(value)<>'')", []
        return "EXISTS (SELECT 1 FROM json_each(summary,'$.progress.metadata.actress') WHERE trim(value)=?)", [group]
    if group_by == 'producer':
        return "trim(coalesce(json_extract(summary,'$.progress.metadata.producer'),''))=?", [group]
    if group_by == 'year':
        return _YEAR_SQL + '=?', [group]
    if group_by == 'library':
        prefixes = [normalize_path(root) + '/' for root in roots or [] if normalize_path(root)]
        if not prefixes:
            return '0', []
        return '(' + ' OR '.join(f'instr({_SAVE_DIR_SQL},?)=1' for _ in prefixes) + ')', prefixes
    if group_by == 'series':
        prefix = series_prefix(group)
        if not prefix:
            return '0', []
        # Full leading run: CJOD matches CJOD-522 but not CJODE-001.
        return (f"substr({_DVDID_SQL},1,?)=? AND substr({_DVDID_SQL},?,1) NOT GLOB '[A-Z]'",
                [len(prefix), prefix, len(prefix) + 1])
    return '', []


def _group_values(summary, group_by, libraries):
    metadata = (summary.get('progress') or {}).get('metadata') or {}
    if group_by == 'actress':
        value = metadata.get('actress')
        names = [str(item).strip() for item in (value if isinstance(value, list) else [value]) if str(item or '').strip()]
        return list(dict.fromkeys(names)) or ['']
    if group_by == 'producer':
        return [str(metadata.get('producer') or '').strip()]
    if group_by == 'year':
        year = str(metadata.get('publish_date') or '').strip()[:4]
        return [year if len(year) == 4 and year.isdigit() else '']
    if group_by == 'series':
        key = series_prefix(metadata.get('dvdid'))
        return [key] if key else []
    if group_by == 'library':
        folder = normalize_path(((summary.get('progress') or {}).get('output') or {}).get('save_dir')) + '/'
        return [library['key'] for library in libraries or []
                if any(folder.startswith(normalize_path(root) + '/') for root in library.get('roots') or [] if normalize_path(root))]
    return []


def _cover_ref(summary):
    return {'id': summary.get('id'), 'v': str(summary.get('updated_at') or summary.get('finished_at') or '')}


def overview_groups(group_by='actress', offset=0, limit=24, query='', libraries=None):
    """Aggregate film representatives into cover groups, newest covers first."""
    names = {library['key']: library['name'] for library in libraries or []}
    groups, everything = {}, {'count': 0, 'covers': []}
    with connection() as db:
        db.execute('BEGIN')
        metrics = _metrics(db)
        rows = db.execute(_ELIGIBLE + 'SELECT summary FROM eligible WHERE rank=1 ORDER BY created_at DESC,id').fetchall()
    for row in rows:
        summary = json.loads(row[0])
        has_cover = int(summary.get('cover_count') or 0) > 0
        everything['count'] += 1
        if has_cover and len(everything['covers']) < 9:
            everything['covers'].append(_cover_ref(summary))
        for key in _group_values(summary, group_by, libraries):
            entry = groups.setdefault(key, group_entry(group_by, key, names))
            entry['count'] += 1
            if has_cover and len(entry['covers']) < 9:
                entry['covers'].append(_cover_ref(summary))
    items = list(groups.values())
    if group_by == 'library':
        known = {key for key in names}
        items += [{'key': key, 'name': name, 'count': 0, 'covers': []} for key, name in names.items() if key not in groups]
        order = list(names)
        items.sort(key=lambda item: order.index(item['key']) if item['key'] in known else len(order))
    elif group_by == 'year':
        items.sort(key=lambda item: item['key'] or '0000', reverse=True)
    else:
        items.sort(key=lambda item: (not item['key'], -item['count'], item['name'].casefold(),
                                     str(item.get('producer') or '').casefold()))
    if query:
        needle = str(query).casefold()
        items = [item for item in items if needle in item['name'].casefold()]
    total = len(items)
    offset = min(max(0, offset), max(0, ((total - 1) // limit) * limit)) if total else 0
    return {'by': group_by, 'groups': items[offset:offset + limit], 'total': total, 'offset': offset, 'limit': limit,
            'all': everything, 'metrics': metrics}


def _task_conditions(view='all', query='', field='all', status='', size_min=None, size_max=None,
                     date_from='', date_to=''):
    """Fixed SQL vocabulary for list filters; user values are always bound."""
    conditions, params = [], []
    if view == 'manual':
        conditions.append("(coalesce(json_extract(summary,'$.source'),'manual')='manual' OR json_extract(summary,'$.image_retry_started_at') IS NOT NULL)")
    if status:
        conditions.append('status=?')
        params.append(status)
    fields = {'path': '$.input_directory', 'title': '$.title', 'dvdid': '$.progress.metadata.dvdid', 'actress': '$.progress.metadata.actress'}
    if query:
        paths = [fields[field]] if field in fields else list(fields.values())
        expression = " || ' ' || ".join(f"coalesce(json_extract(summary,'{path}'),'')" for path in paths)
        conditions.append(f'instr(casefold({expression}),?)>0')
        params.append(query.casefold())
    for value, op in ((size_min, '>='), (size_max, '<=')):
        if value is not None:
            conditions.append(f"coalesce(json_extract(summary,'$.size_bytes'),0){op}?")
            params.append(value * 1024 * 1024)
    for value, op in ((date_from, '>='), (date_to, '<=')):
        if value:
            conditions.append(f'julianday(created_at){op}julianday(?)')
            params.append(value)
    return conditions, params


def selection(query='', field='all', status='', view='all'):
    """All matching task IDs, with the same filters as the paginated list."""
    conditions, params = _task_conditions(view, query, field, status)
    where = ' WHERE ' + ' AND '.join(conditions) if conditions else ''
    with connection() as db:
        rows = db.execute("""SELECT id,status,
            coalesce(json_extract(summary,'$.task_type'),'') AS task_type,
            coalesce(json_extract(summary,'$.image_retry_running'),0) AS image_retry_running,
            coalesce(json_extract(summary,'$.google_cover_search_running'),0) AS google_cover_search_running
            FROM tasks""" + where + ' ORDER BY created_at DESC,id', params).fetchall()
    terminal = ('succeeded', 'failed', 'cancelled')
    items = [{
        'id': row['id'], 'status': row['status'],
        'retryable': row['status'] in ('failed', 'cancelled') and row['task_type'] != 'media'
                     and not row['image_retry_running'] and not row['google_cover_search_running'],
        'clearable': row['status'] in terminal and row['task_type'] != 'media'
                     and not row['image_retry_running'] and not row['google_cover_search_running'],
    } for row in rows]
    return {'items': items, 'total': len(items)}


def page(limit=50, offset=0, view='all', query='', field='all', status='', size_min=None,
         size_max=None, date_from='', date_to='', sort='created_at', direction='desc',
         group_by='', group='', group_roots=None):
    conditions, params = [], []
    if view == 'overview' and group_by in GROUP_FIELDS:
        condition, values = _group_condition(group_by, group, group_roots)
        conditions.append(condition)
        params.extend(values)
    more_conditions, more_params = _task_conditions(view, query, field, status, size_min, size_max, date_from, date_to)
    conditions.extend(more_conditions)
    params.extend(more_params)
    where = ' WHERE ' + ' AND '.join(conditions) if conditions else ''
    with connection() as db:
        db.execute('BEGIN')
        metrics = _metrics(db)
        if view == 'overview':
            cte = _ELIGIBLE
            # Filter the displayed representative after grouping so searches and
            # pagination keep the complete set of task IDs for each film.
            library_where = ' WHERE rank=1' + (' AND ' + ' AND '.join(conditions) if conditions else '')
            total = db.execute(cte + 'SELECT count(*) FROM eligible' + library_where, params).fetchone()[0]
            order = "coalesce(json_extract(summary,'$.progress.metadata.publish_date'),'')" if sort == 'publish_date' else 'created_at'
            order += ' ASC' if direction == 'asc' else ' DESC'
            offset = min(offset, max(0, ((total - 1) // limit) * limit))
            rows = db.execute(cte + f'SELECT summary,task_ids FROM eligible{library_where} ORDER BY {order},id LIMIT ? OFFSET ?', [*params, limit, offset]).fetchall()
            items = []
            for row in rows:
                item = json.loads(row['summary'])
                item['task_ids'] = json.loads(row['task_ids'])
                items.append(item)
        else:
            total = db.execute('SELECT count(*) FROM tasks' + where, params).fetchone()[0]
            offset = min(offset, max(0, ((total - 1) // limit) * limit))
            order = " ORDER BY (status IN ('queued','running')) DESC, CASE WHEN status IN ('queued','running') THEN created_at END ASC, created_at DESC,id"
            items = [json.loads(row[0]) for row in db.execute('SELECT summary FROM tasks' + where + order + ' LIMIT ? OFFSET ?', [*params, limit, offset])]
            _fill_copy_task_titles(db, items)
        return {'items': items, 'total': total, 'limit': limit, 'offset': offset, 'metrics': metrics}
