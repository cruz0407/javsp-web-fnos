"""Reviewed, backed-up removal of one media/person record and known join rows."""
from __future__ import annotations

import hashlib
import json
import re
import sqlite3

from . import database as db

LINKS = {'item': [('item_person','item_guid'), ('item_tag','item_guid')], 'person': [('item_person','person_guid')]}


def deletion_plan(conn, path, table, key):
    _, row = db.get_row(conn,table,key,require_editable=False)
    tables = db.tables_for(conn)
    schemas = {name:conn.execute('PRAGMA table_xinfo('+db.quote(name)+')').fetchall() for name in tables}
    related, fingerprints, blocked = [], [], []
    known = set(LINKS[table])
    for name, column in LINKS[table]:
        if name not in tables:
            continue
        if column not in {c['name'] for c in schemas[name]}:
            blocked.append('关联表 %s 缺少 %s，当前版本无法安全清理。' % (name,column))
            continue
        rows = conn.execute('SELECT * FROM '+db.quote(name)+' WHERE '+db.quote(column)+'=?',(key,)).fetchall()
        related.append({'table':name,'column':column,'count':len(rows)})
        fingerprints.extend(sorted(db.revision_for(path,name,r) for r in rows))

    affected = {table} | {r['table'] for r in related if r['count']}
    for name in tables:
        columns = {c['name'] for c in schemas[name]}
        references = {(c,key) for c in columns if c.endswith('_guid') or c in ('parent_id','item_id','person_id')}
        foreign_keys = conn.execute('PRAGMA foreign_key_list('+db.quote(name)+')').fetchall()
        for fk in foreign_keys:
            if fk['table']==table:
                target=fk['to'] or 'guid'
                if target in row.keys() and row[target] is not None:
                    references.add((fk['from'],row[target]))
            elif fk['table'] in affected:
                # Do not let an automatic cascade from a join table delete unseen records.
                blocked.append('%s 引用了关联表 %s，当前版本未适配这项级联关系。' % (name,fk['table']))
        for column, value in references:
            if column not in columns or value is None or (name,column) in known:
                continue
            count=conn.execute('SELECT COUNT(*) FROM '+db.quote(name)+' WHERE '+db.quote(column)+'=?',(value,)).fetchone()[0]
            if count:
                blocked.append('%s.%s 有 %s 条引用，请先在飞牛影视中处理该关联。' % (name,column,count))
    for trigger in conn.execute("SELECT name,tbl_name,sql FROM sqlite_master WHERE type='trigger'"):
        if trigger['tbl_name'] in affected and re.search(r'\bDELETE\s+ON\b',trigger['sql'] or '',re.I):
            blocked.append('表 %s 存在删除触发器 %s，当前版本不执行未知级联。' % (trigger['tbl_name'],trigger['name']))
    schema=[tuple(r) for r in conn.execute("SELECT type,name,tbl_name,sql FROM sqlite_master ORDER BY type,name")]
    signature=hashlib.sha256(json.dumps([db.revision_for(path,table,row),fingerprints,schema],ensure_ascii=True).encode()).hexdigest()
    return {'table':table,'key':row['guid'],'revision':signature,'title':db.visible(row['title'] if 'title' in row.keys() else row['name'] if 'name' in row.keys() else key),
            'path':db.visible(row['path']) if 'path' in row.keys() else None, 'related':related,'allowed':not blocked,'blocked':sorted(set(blocked))}


def preview(path, table, key):
    with db.connect(path) as conn:
        conn.execute('BEGIN')
        return deletion_plan(conn,path,table,key)


def delete(path, table, key, revision):
    with db.connect(path,write=True) as conn:
        conn.execute('PRAGMA foreign_keys=ON')
        conn.execute('BEGIN IMMEDIATE')
        # Schema scans are bounded independently of the backup operation.
        import time
        deadline=time.monotonic()+3
        conn.set_progress_handler(lambda:int(time.monotonic()>deadline),10000)
        plan=deletion_plan(conn,path,table,key)
        conn.set_progress_handler(None,0)
        if revision!=plan['revision']:
            raise db.DatabaseError('记录、关联或数据库结构已变化，请关闭确认窗口并重新预览删除。',409)
        if not plan['allowed']:
            raise db.DatabaseError('无法删除：'+'；'.join(plan['blocked']),409)
        try:
            backup=db.backup_database(path)
        except (OSError,sqlite3.Error,db.DatabaseError) as exc:
            raise db.DatabaseError('备份失败，未删除任何记录：'+str(exc),503) from exc
        before=conn.total_changes
        expected=1
        for relation in plan['related']:
            cursor=conn.execute('DELETE FROM '+db.quote(relation['table'])+' WHERE '+db.quote(relation['column'])+'=?',(key,))
            if cursor.rowcount!=relation['count']:
                raise db.DatabaseError('关联数量不一致，删除已回滚。',409)
            expected+=cursor.rowcount
        cursor=conn.execute('DELETE FROM '+db.quote(table)+' WHERE "guid"=?',(key,))
        if cursor.rowcount!=1 or conn.total_changes-before!=expected:
            raise db.DatabaseError('检测到未预览的级联修改，删除已回滚。',409)
        conn.commit()
        return {'deleted':1,'table':table,'key':key,'related_deleted':expected-1,'backup':backup}
