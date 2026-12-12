"""Durable media evidence, deliberately independent of task history cleanup."""
import hashlib
import json
import os
import sqlite3
import time
from contextlib import contextmanager
from pathlib import Path

from . import storage


def key(path):
    return os.path.normcase(os.path.abspath(str(path)))


_ready: set = set()
_FILE_ROWS_LIMIT = 200_000


@contextmanager
def connection():
    folder=storage.DATA_DIR;folder.mkdir(parents=True,exist_ok=True)
    path=folder/'media_index.db';key=str(path)
    conn=sqlite3.connect(path,timeout=10)
    try:
        # Schema once per database file: a scan opens this connection per film,
        # and the three DDL statements were most of its SQL.
        if key not in _ready or not conn.execute("SELECT 1 FROM sqlite_master WHERE name='scan_cache'").fetchone():
            conn.execute('CREATE TABLE IF NOT EXISTS media (path TEXT PRIMARY KEY,size INTEGER,identity TEXT,payload TEXT)')
            conn.execute('CREATE INDEX IF NOT EXISTS media_candidates ON media(size,identity)')
            conn.execute('CREATE TABLE IF NOT EXISTS scan_cache (scope TEXT PRIMARY KEY, signature TEXT, decision TEXT)')
            # Per-file validation evidence: only the stat identity decides reuse, so a
            # damaged or replaced file is re-checked the moment its state changes.
            conn.execute('CREATE TABLE IF NOT EXISTS files (path TEXT PRIMARY KEY, size INTEGER, mtime_ns INTEGER, '
                         'ctime_ns INTEGER, ok INTEGER, checked_at INTEGER)')
            _ready.add(key)
        yield conn;conn.commit()
    finally:
        conn.close()


def scan_cache(scope, signature, decision=None):
    with connection() as conn:
        if decision is not None:
            conn.execute('INSERT OR REPLACE INTO scan_cache VALUES (?, ?, ?)',
                         (scope, signature, json.dumps(decision, ensure_ascii=False)))
            return None
        row = conn.execute('SELECT decision FROM scan_cache WHERE scope=? AND signature=?',
                           (scope, signature)).fetchone()
        return json.loads(row[0]) if row else None


def lookup(path):
    with connection() as conn:
        row=conn.execute('SELECT payload FROM media WHERE path=?',(key(path),)).fetchone()
        return json.loads(row[0]) if row else None


def records_for(paths):
    """Read many video records in one connection instead of one query per film."""
    keys=list(dict.fromkeys(key(path) for path in paths))
    records={}
    for start in range(0,len(keys),500):
        chunk=keys[start:start+500]
        with connection() as conn:
            rows=conn.execute('SELECT payload FROM media WHERE path IN ('+','.join('?' for _ in chunk)+')',chunk).fetchall()
        for row in rows:
            record=json.loads(row[0])
            records[record.get('path')]=record
    return records


def candidates(size,identity):
    # Identity is only a narrowing hint, never proof of file equality.
    with connection() as conn:
        rows=conn.execute('SELECT payload FROM media WHERE size=? AND identity=? LIMIT 8',(size,identity)).fetchall()
        return [json.loads(r[0]) for r in rows]


def candidates_for(videos):
    """Preload candidate records for every film identity the scan may check."""
    from .incremental import identity
    identities={}
    for video in videos:
        value=identity(Path(video).stem)
        if value:identities.setdefault(value,set())
    found={}
    for start in range(0,len(identities),400):
        chunk=list(identities)[start:start+400]
        with connection() as conn:
            rows=conn.execute('SELECT size,identity,payload FROM media WHERE identity IN ('+','.join('?' for _ in chunk)+')',chunk).fetchall()
        for size,value,payload in rows:
            found.setdefault((size,value),[]).append(json.loads(payload))
    return found,set(identities)


def validations(paths):
    """Cached image validation results for many files in one query."""
    keys = list(dict.fromkeys(key(path) for path in paths))
    found = {}
    for start in range(0, len(keys), 500):
        chunk = keys[start:start + 500]
        with connection() as conn:
            rows = conn.execute('SELECT path,size,mtime_ns,ctime_ns,ok FROM files WHERE path IN ('
                                + ','.join('?' for _ in chunk) + ')', chunk).fetchall()
        for row in rows:
            found[row[0]] = (row[1], row[2], row[3], bool(row[4]))
    return found


def save_validations(records):
    """Persist validation evidence in one transaction; the table stays bounded."""
    if not records:
        return 0
    now = int(time.time())
    rows = [(path, state[0], state[1], state[2], 1 if state[3] else 0, now)
            for path, state in records.items()]
    with connection() as conn:
        conn.executemany('INSERT INTO files(path,size,mtime_ns,ctime_ns,ok,checked_at) VALUES(?,?,?,?,?,?) '
                         'ON CONFLICT(path) DO UPDATE SET size=excluded.size,mtime_ns=excluded.mtime_ns,'
                         'ctime_ns=excluded.ctime_ns,ok=excluded.ok,checked_at=excluded.checked_at', rows)
        total = conn.execute('SELECT count(*) FROM files').fetchone()[0]
        if total > _FILE_ROWS_LIMIT:
            conn.execute('DELETE FROM files WHERE path IN (SELECT path FROM files ORDER BY checked_at LIMIT ?)',
                         (total - _FILE_ROWS_LIMIT,))
    return len(rows)


def save(record):
    with connection() as conn:
        conn.execute('INSERT INTO media VALUES(?,?,?,?) ON CONFLICT(path) DO UPDATE SET size=excluded.size,identity=excluded.identity,payload=excluded.payload',
                     (key(record['path']),record['size'],record.get('identity',''),json.dumps(record,ensure_ascii=False)))


def fingerprint(path):
    path=Path(path);before=path.stat()
    digest=hashlib.sha256(str(before.st_size).encode())
    with path.open('rb') as stream:
        for offset in sorted({0,max(0,before.st_size//2-32768),max(0,before.st_size-65536)}):
            stream.seek(offset);block=stream.read(65536);digest.update(str(offset).encode());digest.update(block)
    after=path.stat()
    if (before.st_size,before.st_mtime_ns)!=(after.st_size,after.st_mtime_ns):
        raise OSError('文件在检查时变化，可能尚未下载完成')
    return digest.hexdigest()


def remember_task(task):
    """Called after a successful scrape/repair; retain trusted crawler artwork sources."""
    if task.get('status')!='succeeded' or task.get('task_type')=='scan':
        return
    from .incremental import Inspector
    organizer=task.get('file_organizer') or {}
    paths=organizer.get('organized_files') or task.get('input_files') or [task.get('input_directory')]
    sources=task.get('image_sources') or (task.get('progress') or {}).get('image_sources') or {}
    output=task.get('image_output') or (task.get('progress') or {}).get('output') or {}
    inspector=Inspector(include_active=False,stability_seconds=0)
    for p in paths:
        if not p or not Path(p).is_file():continue
        decision=inspector.classify(p,learn=False)
        if not decision.get('metadata_valid'):continue
        video=Path(p);stat=video.stat()
        previous=lookup(video) or {}
        artwork={**output,**sources} if output.get('fanart_file') else previous.get('artwork',{})
        record={'path':key(video),'size':stat.st_size,'mtime_ns':stat.st_mtime_ns,'identity':decision.get('identity',''),
                'fingerprint':fingerprint(video),'nfo':decision.get('nfo'),'artwork':artwork,
                'original_paths':organizer.get('original_files') or task.get('input_files') or [task.get('input_directory')]}
        save(record)


def legacy_evidence(video):
    """Migrate a matching historic successful output lazily, before history is cleared."""
    return legacy_evidence_for([video]).get(key(video))


def legacy_evidence_for(videos):
    """One task-history query for every folder in a scan; newest record wins."""
    from .task_store import connection as task_connection
    folders=list(dict.fromkeys(str(Path(video).parent) for video in videos))
    if not folders:
        return {}
    found={}
    with task_connection() as conn:
        rows=conn.execute("""SELECT payload FROM tasks WHERE status='succeeded' AND
            (json_extract(payload,'$.image_output.save_dir') IN (SELECT value FROM json_each(?))
             OR json_extract(payload,'$.progress.output.save_dir') IN (SELECT value FROM json_each(?)))
            ORDER BY created_at DESC""",(json.dumps(folders),json.dumps(folders))).fetchall()
    for row in rows:
        task=json.loads(row[0]);paths=(task.get('file_organizer') or {}).get('organized_files') or task.get('input_files') or [task.get('input_directory')]
        artwork={**(task.get('image_output') or (task.get('progress') or {}).get('output') or {}),**(task.get('image_sources') or (task.get('progress') or {}).get('image_sources') or {})}
        for path in paths:
            if path:found.setdefault(key(path),{'artwork':artwork})
    return found
