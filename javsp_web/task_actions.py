"""Queue-aware, lexical-path task actions; never inspect media mounts here."""
from __future__ import annotations

import json
import os
import re
from pathlib import Path
from collections import deque


def path_key(path):
    return os.path.normcase(os.path.abspath(os.path.expanduser(str(path).strip())))


def scope_key(task):
    files=task.get('input_files')
    paths=tuple(sorted({path_key(p) for p in files})) if files else ()
    # Typed part paths may expand to sibling parts; an explicit manifest must stay exact.
    # Conservative lexical detection needs no mount access or preset file loading.
    if len(paths)==1:
        stem=Path(paths[0]).stem
        match=re.search(r'(?:[-_ .]+(?:cd|part|pt|p)?\s*|(?:cd|part|pt|p)\s*)(\d{1,3})(?:(?:[-_ .]+)(?:\d{3,4}p|\d{1,2}k))?$',stem,re.I)
        if match and (re.search(r'\d',stem[:match.start()]) or re.search(r'(?:cd|part|pt|p)',match.group(),re.I)):
            return ('files',paths)
    return ('files',paths) if len(paths)>1 else ('path',paths[0] if paths else path_key(task.get('input_directory') or ''))


# Fields active callers read. The payload projection avoids decoding whole records,
# and the two indexes in task_store keep the id lookup independent of the archive size.
_ACTIVE_FIELDS=('task_type','input_directory','input_files','gap_plan','preset_id','file_organizer.organized_files')
_ACTIVE_PARTS='json_extract(payload,'+','.join("'$."+field+"'" for field in _ACTIVE_FIELDS)+')'


def _reserved_ids():
    from . import tasks
    from .artwork_repair import running_jobs
    with tasks._lock:
        return set(tasks._processes)|tasks._cancelled_tasks|running_jobs


def _read_active(reserved, only_ids=False):
    from .task_store import connection
    ids=list(dict.fromkeys(str(task_id) for task_id in reserved))
    clauses=[]
    if not only_ids:
        clauses.append("SELECT id FROM tasks WHERE status IN ('queued','running')")
        clauses.append("""SELECT id FROM tasks WHERE coalesce(json_extract(summary,'$.image_retry_running'),0)=1
            OR coalesce(json_extract(summary,'$.google_cover_search_running'),0)=1""")
    if ids:
        clauses.append('SELECT id FROM tasks WHERE id IN ('+','.join('?' for _ in ids)+')')
    values={}
    with connection() as conn:
        task_ids=[row[0] for row in conn.execute(' UNION '.join(clauses), ids if ids else ())]
        for start in range(0,len(task_ids),500):
            chunk=task_ids[start:start+500]
            for row in conn.execute('SELECT id,status,'+_ACTIVE_PARTS+' AS parts FROM tasks WHERE id IN ('
                                    +','.join('?' for _ in chunk)+')',chunk):
                parts=json.loads(row['parts'] or '[]')
                item={'id':row['id'],'status':row['status'],**dict(zip(_ACTIVE_FIELDS,parts))}
                organized=item.pop('file_organizer.organized_files',None)
                item['file_organizer']={'organized_files':organized} if organized else {}
                values[row['id']]=item
    return values


def active_records():
    # Snapshot and read in the same order as before, but the database scan is no
    # longer part of the critical section. Callers that need atomicity (scan and
    # retry submission) already hold tasks._queue_condition around this call.
    reserved=_reserved_ids()
    values=_read_active(reserved)
    late=_reserved_ids()-reserved
    if late:
        # A task that started or began stopping during the read still owns its path.
        values.update(_read_active(late,only_ids=True))
    return list(values.values())


def filter_active_children(prepared):
    active=active_records()
    paths={path_key(p) for task in active if task.get('task_type') not in ('scan','gap') for p in (task.get('input_files') or [task.get('input_directory')]) if p}
    kept,skipped=[],[]
    for child in prepared:
        child_paths={path_key(p) for p in (child.get('input_files') or [child['input_directory']])}
        if child_paths & paths:
            skipped.append(child)
        else:
            kept.append(child);paths.update(child_paths)
    return kept,skipped


def retry_batch(ids):
    from . import tasks, task_scans
    from .storage import get_task_record, get_preset
    from .task_store import connection
    accepted,skipped=[],[]
    pending=deque(dict.fromkeys(ids))
    visited=set()
    # Serialize checking originals, duplicate scan creation and marking retry links.
    with tasks._queue_condition:
        while pending:
            task_id=pending.popleft()
            if task_id in visited:
                continue
            if len(visited)>=200 or len(accepted)>=50:
                skipped.append({'id':task_id,'reason':'单次最多提交 50 条，请在失败列表分批重试'})
                continue
            visited.add(task_id)
            original=get_task_record(task_id,logs=False)
            reason=''
            if not original: reason='记录不存在'
            elif original.get('task_type')=='media': reason='媒体库记录不可重试'
            elif original.get('status') not in ('failed','cancelled'): reason='任务不再处于失败或停止状态'
            elif original.get('image_retry_running') or original.get('google_cover_search_running'): reason='正在补图或搜索封面'
            elif not original.get('input_directory'): reason='历史记录缺少输入路径'
            elif not get_preset(original.get('preset_id') or 'default'): reason='原预设已删除，请单条重试并选择可用预设'
            previous=get_task_record(original['retry_task_id'],logs=False) if original and original.get('retry_task_id') else None
            from .artwork_repair import running_jobs
            if not reason and (task_id in tasks._processes or task_id in tasks._cancelled_tasks or task_id in running_jobs):
                reason='任务正在停止，请等待进程退出'
            if not reason and previous and previous.get('status') in ('queued','running'):
                reason='已提交重试，请等待扫描完成'
            if not reason and previous and previous.get('status')=='succeeded':
                with connection() as conn:
                    children=conn.execute("SELECT id,status FROM tasks WHERE json_extract(payload,'$.batch_id')=? AND id!=? LIMIT 51",(previous['id'],previous['id'])).fetchall()
                if len(children)>50:
                    reason='该批次较大，请直接在失败列表勾选影片任务，分批重试'
                else:
                    failed=[r['id'] for r in children if r['status'] in ('failed','cancelled')]
                    if failed:
                        pending.extend(failed)
                        skipped.append({'id':task_id,'name':original.get('file_name') or original.get('name'),'reason':f'上次扫描已完成，改为处理其中 {len(failed)} 条失败/停止影片任务'})
                        continue
                    if children:
                        reason='重试影片仍在处理或已完成，没有需要再次重试的失败影片'
            if reason:
                skipped.append({'id':task_id,'name':original.get('file_name') or original.get('name') if original else None,'reason':reason});continue
            if original.get('task_type') == 'gap' and original.get('gap_plan') is not None:
                # Retrying a failed smart plan must run another local plan, not
                # a forced full scrape of the same mount.
                new_plan=tasks.create_gap_plan(original['input_directory'],original.get('preset_id') or 'default',original.get('input_files'))
                if new_plan.get('reused'):
                    skipped.append({'id':task_id,'reason':'相同范围已有运行中的智能计划，未重复创建：'+new_plan['id']})
                    continue
                original['retry_task_id']=new_plan['id'];tasks._persist(original)
                accepted.append(new_plan)
                continue
            if original.get('task_type') in ('copy','preview','artwork_repair'):
                # Repair children keep their known identity and type; retrying
                # one must never turn into a fresh scan of the mount.
                import uuid
                from .timeutils import now_iso

                clone={key:value for key,value in original.items()
                       if key not in {'log_tail','log_entries','progress','started_at','finished_at','error','retry_task_id','retry_of'}}
                clone.update(id=uuid.uuid4().hex[:12],status='queued',created_at=now_iso(),
                             retry_of=task_id,log_tail=[f'重试{original.get("task_type")}任务：{original.get("name") or original.get("file_name") or task_id}'])
                original['retry_task_id']=clone['id'];tasks._persist(original)
                tasks._persist(clone);tasks._enqueue_task(clone)
                accepted.append(clone)
                continue
            try:
                scan=task_scans.submit_scan(original['input_directory'],original.get('preset_id') or 'default',original.get('input_files'),skip_scraped=original.get('task_type')=='artwork_repair',retry_of=task_id,review_guard=bool(original.get('review_guard')))
                if scan.get('reused'):
                    skipped.append({'id':task_id,'reason':'相同范围已有活动扫描，未重复提交：'+scan['id']})
                    continue
                original['retry_task_id']=scan['id'];tasks._persist(original)
                accepted.append(scan)
            except (ValueError,OSError) as exc:
                skipped.append({'id':task_id,'reason':str(exc)})
    return {'tasks':accepted,'count':len(accepted),'scan':True,'skipped':skipped}
