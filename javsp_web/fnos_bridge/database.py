"""Bounded schema browsing and optimistic metadata edits on the configured fnOS DB."""
from __future__ import annotations

import hashlib
import json
import math
import sqlite3
import time
import uuid
from contextlib import contextmanager, closing
from pathlib import Path

from .. import storage


EDITABLE = {
    'item': {'title', 'original_title', 'sort_title', 'overview', 'runtime', 'release_date', 'adult', 'content_ratings'},
    'person': {'name', 'original_name', 'biography', 'birthday', 'deathday', 'place_of_birth', 'gender'},
}
LABELS = {'item':'影片', 'person':'演员', 'item_person':'影片与演员关联', 'item_tag':'影片标签'}
NUMBERS = {'runtime':(0, 100000), 'adult':(0, 1), 'gender':(0, 3)}


class DatabaseError(Exception):
    def __init__(self, message: str, status: int = 400):
        super().__init__(message)
        self.status = status


def quote(name):
    return '"' + name.replace('"', '""') + '"'


@contextmanager
def connect(path, write=False):
    path = Path(path).resolve()
    if not path.is_file():
        raise DatabaseError('影视数据库不存在，请先检查同步设置和容器挂载。')
    conn = None
    try:
        conn = sqlite3.connect(path.as_uri() + ('?mode=rw' if write else '?mode=ro'), uri=True, timeout=3)
        conn.row_factory = sqlite3.Row
        conn.execute('PRAGMA trusted_schema=OFF')
        if not write:
            conn.execute('PRAGMA query_only=ON')
            deadline = time.monotonic() + 3
            conn.set_progress_handler(lambda: int(time.monotonic() > deadline), 10000)
        yield conn
    except sqlite3.Error as exc:
        raise DatabaseError('数据库读取或写入失败（可能正在占用或查询超时），请刷新重试：' + str(exc), 503) from exc
    except OSError as exc:
        raise DatabaseError('数据库文件无法访问：' + str(exc), 503) from exc
    finally:
        if conn is not None:
            conn.close()


def tables_for(conn):
    return [row['name'] for row in conn.execute("SELECT name FROM sqlite_master WHERE type='table' AND substr(name,1,7) != 'sqlite_' ORDER BY name")]


def columns_for(conn, table):
    if table not in tables_for(conn):
        raise DatabaseError('数据表不存在或不可访问。')
    rows = conn.execute('PRAGMA table_xinfo(' + quote(table) + ')').fetchall()
    names = {row['name'] for row in rows}
    return [{'name':row['name'], 'type':row['type'], 'nullable':not bool(row['notnull']),
             'editable':table in EDITABLE and 'guid' in names and row['name'] in EDITABLE[table] and not row['pk'] and not row['hidden']}
            for row in rows if row['hidden'] != 1]


def list_tables(path):
    with connect(path) as conn:
        tables = [{'name':name, 'label':LABELS.get(name, name), 'editable':any(c['editable'] for c in columns_for(conn, name))} for name in tables_for(conn)]
    return {'database':Path(path).name, 'tables':tables, 'backup_directory':str(storage.DATA_DIR / 'fnos_database_backups')}


def visible(value, limit=1000):
    if isinstance(value, bytes):
        return '[BLOB · %s 字节]' % len(value)
    if isinstance(value, str) and len(value) > limit:
        return value[:limit] + '…'
    if isinstance(value, float) and not math.isfinite(value):
        return str(value)
    return value


def revision_for(path, table, row):
    path = Path(path).resolve()
    stat = path.stat()
    values = [(key, row[key].hex() if isinstance(row[key],bytes) else row[key], type(row[key]).__name__) for key in row.keys()]
    raw = json.dumps([str(path), stat.st_dev, stat.st_ino, table, values], ensure_ascii=True, sort_keys=True)
    return hashlib.sha256(raw.encode()).hexdigest()


def browse(path, table, q='', limit=25, offset=0, sort='', direction='asc'):
    with connect(path) as conn:
        columns = columns_for(conn, table)
        names = [c['name'] for c in columns]
        if sort and sort not in names or direction not in ('asc', 'desc'):
            raise DatabaseError('无效的排序字段或方向。')
        params = []
        where = ''
        if q:
            # Literal substring search, including % and _, across actual non-BLOB columns.
            searchable = [c['name'] for c in columns if 'BLOB' not in c['type'].upper()]
            preferred = [name for name in ('title','name','path','guid') if name in searchable]
            searchable = (preferred + [name for name in searchable if name not in preferred])[:24]
            where = ' WHERE (' + ' OR '.join('instr(lower(CAST(%s AS TEXT)),lower(?))>0' % quote(name) for name in searchable) + ')' if searchable else ' WHERE 0'
            params = [q] * len(searchable)
        conn.execute('BEGIN')
        total = conn.execute('SELECT COUNT(*) FROM ' + quote(table) + where, params).fetchone()[0]
        # A stable column order supports paging, even on tables without a primary key.
        order = list(dict.fromkeys(([sort] if sort else []) + ([n for n in ('guid','item_guid','person_guid') if n in names] or names)))
        ordering = ','.join(quote(name) + (' DESC' if direction=='desc' else ' ASC') for name in order)
        rows = conn.execute('SELECT * FROM ' + quote(table) + where + (' ORDER BY ' + ordering if ordering else '') + ' LIMIT ? OFFSET ?', [*params,limit,offset]).fetchall()
        editable = any(c['editable'] for c in columns)
        deletable = table in EDITABLE and 'guid' in names
        result = [{'values':{k:visible(row[k]) for k in row.keys()}, 'key':row['guid'] if (editable or deletable) and row['guid'] is not None else None} for row in rows]
        return {'table':table, 'columns':columns, 'rows':result, 'total':total, 'offset':offset, 'limit':limit, 'editable':editable, 'deletable':deletable,
                'readonly_reason':'' if editable else '此表只读；仅影片与演员的资料字段支持编辑。'}


def get_row(conn, table, key, require_editable=True):
    if table not in EDITABLE:
        raise DatabaseError('此表只读。')
    columns = columns_for(conn, table)
    if 'guid' not in {c['name'] for c in columns}:
        raise DatabaseError('此表没有可定位的 guid，禁止操作。')
    if require_editable and not any(c['editable'] for c in columns):
        raise DatabaseError('此表没有可编辑的资料字段。')
    rows = conn.execute('SELECT * FROM ' + quote(table) + ' WHERE "guid" = ? LIMIT 2', (key,)).fetchall()
    if not rows:
        raise DatabaseError('记录已不存在，请刷新表格。', 404)
    if len(rows) != 1:
        raise DatabaseError('记录标识不唯一，已禁止编辑。', 409)
    return columns, rows[0]


def record_payload(path, table, columns, row):
    # Never present a truncated/BLOB value as an editable original.
    columns = [{**c, 'editable':c['editable'] and not isinstance(row[c['name']],bytes) and not (isinstance(row[c['name']],str) and len(row[c['name']])>100000)} for c in columns]
    editable = {c['name'] for c in columns if c['editable']}
    return {'table':table, 'key':row['guid'], 'columns':columns, 'revision':revision_for(path,table,row),
            'values':{key:visible(row[key], 100000 if key in editable else 1000) for key in row.keys()}}


def record(path, table, key):
    with connect(path) as conn:
        columns, row = get_row(conn, table, key)
        return record_payload(path,table,columns,row)


def validated_changes(columns, changes):
    if not isinstance(changes, dict) or not changes or len(changes)>16:
        raise DatabaseError('请提交 1–16 个修改字段。')
    fields = {c['name']:c for c in columns if c['editable']}
    for key, value in changes.items():
        if key not in fields:
            raise DatabaseError('字段不允许修改：' + key)
        if value is None:
            if not fields[key]['nullable']:
                raise DatabaseError(key + ' 不允许设置为 NULL。')
            continue
        if key in NUMBERS:
            low, high = NUMBERS[key]
            if type(value) is not int or not low <= value <= high:
                raise DatabaseError('%s 必须为 %s–%s 的整数。' % (key,low,high))
        elif not isinstance(value, str) or len(value)>100000:
            raise DatabaseError(key + ' 必须是长度不超过 100000 的文本。')
    return changes


def backup_database(path):
    folder = storage.DATA_DIR / 'fnos_database_backups'
    folder.mkdir(parents=True, exist_ok=True)
    target = folder / ('trimmedia-%s-%s.bak' % (time.strftime('%Y%m%d-%H%M%S'),uuid.uuid4().hex[:12]))
    try:
        # Separate reader works while the editing connection holds BEGIN IMMEDIATE.
        # No UPDATE occurs until this consistent, WAL-aware backup has completed.
        with connect(path) as source, closing(sqlite3.connect(target)) as backup:
            deadline = time.monotonic() + 30
            def progress(*_):
                if time.monotonic() > deadline:
                    raise OSError('备份超时')
            source.backup(backup, pages=256, progress=progress)
    except Exception:
        target.unlink(missing_ok=True)
        raise
    return str(target)


def update(path, table, key, revision, changes):
    with connect(path, write=True) as conn:
        conn.execute('BEGIN IMMEDIATE')
        columns, row = get_row(conn,table,key)
        if revision != revision_for(path,table,row):
            raise DatabaseError('记录或数据库已发生变化。请重新读取后再修改，当前草稿未写入。', 409)
        changes = validated_changes(columns, changes)
        actual = {k:v for k,v in changes.items() if v != row[k]}
        if not actual:
            return {'record':record_payload(path,table,columns,row), 'backup':None, 'changed':[]}
        try:
            backup = backup_database(path)
        except (OSError, sqlite3.Error, DatabaseError) as exc:
            raise DatabaseError('备份失败，已停止保存：' + str(exc),503) from exc
        values = dict(actual)
        if 'update_time' in row.keys():
            values['update_time'] = int(time.time()*1000)
        assignments = ','.join(quote(k)+'=?' for k in values)
        conn.execute('UPDATE '+quote(table)+' SET '+assignments+' WHERE "guid"=?', [*values.values(),key])
        columns, updated = get_row(conn,table,key)
        payload = record_payload(path,table,columns,updated)
        conn.commit()
        return {'record':payload, 'backup':backup, 'changed':list(actual)}
