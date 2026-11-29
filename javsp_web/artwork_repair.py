"""Missing-artwork jobs: never scrape metadata or organize media files."""
import hashlib
import os
import uuid
from pathlib import Path

from requests import RequestException
from .incremental import Inspector, valid_image
from .timeutils import now_iso

running_jobs=set()


def make_task(paths,preset_id,batch_id,source,decision,config=None):
    artwork = decision.get('artwork') or {}
    output = {key: artwork.get(key, '') for key in ('fanart_file', 'poster_file')}
    output['save_dir'] = str(Path(paths[0]).parent)
    return {'id':uuid.uuid4().hex[:12],'task_type':'artwork_repair','name':'补图：'+Path(paths[0]).name,'file_name':Path(paths[0]).name,
            'input_directory':str(paths[0]),'input_files':list(map(str,paths)),'preset_id':preset_id,'preset_name':preset_id,
            'image_output': output,
            'batch_id':batch_id,'task_concurrency':1,'source':source,'status':'queued','created_at':now_iso(),
            'log_tail':[decision['reason']],'incremental_reason':decision['reason'],'size_bytes':0,
            'incremental_config':{'summarizer':{'extra_fanarts':{'enabled':(config or {}).get('summarizer',{}).get('extra_fanarts',{}).get('enabled',True)}}}}


def repair(paths,check_cancelled,config=None):
    from . import tasks,media_index
    inspector=Inspector(config,include_active=False);plan=inspector.classify_group(paths)
    if plan['state']=='complete':return []
    if plan['state']!='repair':raise ValueError(plan['reason'])
    member=next(r for r in plan['members'] if r['state']=='repair')
    artwork=member['artwork'];folder=Path(paths[0]).parent.resolve()
    nfo=Path(member['nfo']);nfo_hash=hashlib.sha256(nfo.read_bytes()).hexdigest()
    originals=[(Path(p),Path(p).stat().st_size,Path(p).stat().st_mtime_ns) for p in paths]

    def check():
        check_cancelled()
        if hashlib.sha256(nfo.read_bytes()).hexdigest()!=nfo_hash:raise ValueError('NFO 在补图时已变化，停止操作')
        if any((p.stat().st_size,p.stat().st_mtime_ns)!=(size,mtime) for p,size,mtime in originals):raise ValueError('视频在补图时已变化，停止操作')

    def safe_target(path):
        target=Path(path)
        resolved=target.resolve()
        if resolved.parent not in (folder,folder/'extrafanart') or (resolved.parent==folder/'extrafanart' and (folder/'extrafanart').resolve()!=folder/'extrafanart'):
            raise ValueError('图片目标超出影片目录，停止补图')
        return target

    warnings = []

    def write_missing(target,writer):
        target=safe_target(target);check()
        if valid_image(target):return
        target.parent.mkdir(parents=True,exist_ok=True)
        temporary=target.with_name('.incremental-'+uuid.uuid4().hex+target.suffix)
        try:
            try:
                writer(temporary)
                if not valid_image(temporary):
                    raise ValueError('下载或生成的图片无效')
            except InterruptedError:
                raise
            except (OSError, ValueError, RequestException) as exc:
                warnings.append(f'{target.name}：{exc}')
                return
            check()
            if not valid_image(target):os.replace(temporary,target)
        finally:temporary.unlink(missing_ok=True)

    fanart=safe_target(artwork['fanart_file']);poster=safe_target(artwork['poster_file'])
    missing=set(p for r in plan['members'] for p in r['missing'])
    if str(fanart) in missing:
        def cover_writer(target):
            errors=[]
            for url in artwork.get('cover_urls') or []:
                check()
                try:tasks._download_retry_image(url,target);return
                except InterruptedError:
                    raise
                except (OSError, ValueError, RequestException) as exc:
                    errors.append(str(exc))
            raise ValueError('封面补齐失败：'+'；'.join(errors[-2:]))
        write_missing(fanart,cover_writer)
    if str(poster) in missing and valid_image(fanart):
        write_missing(poster,lambda target:tasks._rebuild_retry_poster(fanart,target))
    for i,url in enumerate(artwork.get('preview_pics') or []):
        target=folder/'extrafanart'/f'{i}.png'
        if str(target) in missing:write_missing(target,lambda temp,url=url:tasks._download_retry_image(url,temp))
    check()
    stills = (folder / 'extrafanart').glob('*')
    if warnings and not (valid_image(poster) or valid_image(fanart) or any(valid_image(path) for path in stills)):
        raise ValueError('未获取到有效封面或剧照：' + '；'.join(warnings[-3:]))
    if not warnings:
        final = Inspector(config, include_active=False).classify_group(paths)
        if final['state'] != 'complete':
            raise ValueError('补图后仍需检查：' + final['reason'])
    return warnings


def run(task):
    from . import tasks,media_index
    with tasks._lock:running_jobs.add(task['id'])
    def check():
        with tasks._lock:
            if task['id'] in tasks._cancelled_tasks or task['id'] in tasks._deleted_tasks:raise InterruptedError('补图已停止')
    try:
        check();task.update(status='running',started_at=now_iso());tasks._persist(task)
        warnings = repair(task.get('input_files') or [task['input_directory']], check, task.get('incremental_config'))
        check()
        task.update(status='succeeded', error=None)
        task['log_tail'].extend(warnings or [])
        task['log_tail'].append('补图完成，已保留可用图片' if warnings else '只补齐缺失图片完成，视频与 NFO 保持原样')
    except InterruptedError:
        task.update(status='cancelled',error=None)
    except Exception as exc:
        task.update(status='failed',error=str(exc));task['log_tail'].append(str(exc))
    finally:
        with tasks._lock:
            if task['id'] in tasks._cancelled_tasks:task.update(status='cancelled',error=None)
            if task['id'] not in tasks._deleted_tasks:
                task['finished_at']=now_iso();tasks._persist(task)
            tasks._cancelled_tasks.discard(task['id']);tasks._deleted_tasks.discard(task['id'])
            running_jobs.discard(task['id'])
        if task['status']=='succeeded':
            tasks._notify_fnos_after_scrape(task)
