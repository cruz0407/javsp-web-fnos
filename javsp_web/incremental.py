"""Explainable incremental decisions; no video writes or network requests."""
import os
import hashlib
import json
import re
import sqlite3
import time
import xml.etree.ElementTree as ET
from pathlib import Path

from PIL import Image
from .artwork_validation import validate_image

from . import media_index
from .scrape_status import VIDEO_EXTENSIONS, movie_file_key

LABELS={'new':'新影片','copy':'补简介','complete':'已完成','repair':'待补全','preview':'补预览','review':'待检查','deferred':'暂缓处理'}
GAP_LABELS={'poster':'海报','fanart':'横图','stills':'剧照'}


def identity(value):
    value=str(value)
    # Use an explicit identifier, not arbitrary trailing digits or an entire title.
    match=re.search(r'(?i)(?:FC2[-_ ]*(?:PPV[-_ ]*)?\d{5,}|(?:\d{1,4})?[a-z]{2,12}[-_]\d{2,8}|\d{6}[-_]\d{2,4})',value)
    if match:
        # The numeric maker prefix is only a query hint; grouping keeps the
        # catalogue's printed code stable across 300MIUM/MIUM history.
        compact = re.sub(r'[^a-z0-9]','',match.group().casefold()).replace('fc2ppv','fc2')
        return re.sub(r'^\d{1,4}(?=[a-z]{2})','',compact)
    compact=re.fullmatch(r'(?i)(?:\d{1,4})?[a-z]{2,12}\d{2,8}',value.strip())
    if compact:
        compact=compact.group().casefold()
        return re.sub(r'^\d{1,4}(?=[a-z]{2})','',compact)
    return ''


def valid_image(path):
    try:
        if not Path(path).is_file() or Path(path).stat().st_size==0:return False
        validate_image(path)
        return True
    except (OSError,ValueError,SyntaxError,Image.DecompressionBombError):
        return False


class Inspector:
    def __init__(self,config=None,include_active=True,stability_seconds=15):
        self.config=config or {};self.directories={};self.nfos={};self.image_cache={};self.shared_folders={};self.include_active=include_active;self.active_paths=None;self.stability_seconds=stability_seconds


    @staticmethod
    def directory_signature(folder):
        extensions = VIDEO_EXTENSIONS | {'.nfo', '.jpg', '.jpeg', '.png', '.webp'}
        entries = []
        for directory in (folder, folder / 'extrafanart'):
            try:
                with os.scandir(directory) as children:
                    for child in children:
                        if Path(child.name).suffix.casefold() in extensions and child.is_file():
                            stat = child.stat()
                            entries.append((str(directory), child.name, stat.st_size, stat.st_mtime_ns, stat.st_ctime_ns))
            except FileNotFoundError:
                if directory == folder:
                    raise
        return sorted(entries)

    def entries(self,folder):
        folder=Path(folder)
        if folder not in self.directories:
            self.directories[folder]=[p for p in folder.iterdir() if p.is_file()]
        return self.directories[folder]

    def nfo_for(self,video):
        entries=self.entries(video.parent)
        nfos=[p for p in entries if p.suffix.casefold()=='.nfo']
        exact=next((p for p in nfos if p.stem.casefold()==video.stem.casefold()),None)
        if exact:return exact
        videos=[p for p in entries if p.suffix.casefold() in VIDEO_EXTENSIONS]
        same={movie_file_key(p) for p in videos}=={movie_file_key(video)}
        if not same:return None
        return next((p for p in nfos if p.name.casefold()=='movie.nfo'),nfos[0] if len(nfos)==1 else None)

    def metadata(self,path):
        if path in self.nfos:return self.nfos[path]
        if path.stat().st_size>2*1024*1024:raise ValueError('NFO 超过 2MiB，未自动处理')
        raw=path.read_bytes()
        text=raw.decode('utf-16' if raw.startswith((b'\xff\xfe',b'\xfe\xff')) else 'utf-8-sig')
        if '<!DOCTYPE' in text.upper() or '<!ENTITY' in text.upper():raise ValueError('NFO 含 DTD/实体声明，未自动处理')
        root=ET.fromstring(text)
        if root.tag!='movie':raise ValueError('NFO 不是 movie 资料')
        title=(root.findtext('title') or '').strip()
        number=next(((n.text or '').strip() for n in root.findall('uniqueid') if (n.get('type') or '').casefold() in ('num','cid')), '') or (root.findtext('num') or '').strip()
        if not title and not number:raise ValueError('NFO 缺少标题和影片标识')
        series=next(((node.text or '').strip() for node in root.findall('set/name') if node.text),'') or (root.findtext('set') or '').strip()
        plot=(root.findtext('plot') or root.findtext('outline') or '').strip()
        self.nfos[path]={'title':title,'number':number,'identity':identity(number) or identity(title),'plot':plot,'root':root,'series':series}
        return self.nfos[path]

    def image_ok(self,path):
        path=Path(path)
        if path not in self.image_cache:self.image_cache[path]=valid_image(path)
        return self.image_cache[path]

    @staticmethod
    def writable(folder):
        try:
            return os.access(folder, os.W_OK)
        except OSError:
            return False

    def shared_folder(self, folder):
        folder=Path(folder)
        if folder not in self.shared_folders:
            videos=[p for p in self.entries(folder) if p.suffix.casefold() in VIDEO_EXTENSIONS]
            self.shared_folders[folder]=len({movie_file_key(p) for p in videos})>1
        return self.shared_folders[folder]

    def classify(self,path,learn=True):
        video=Path(path)
        result={'path':str(video),'name':video.name,'state':'new','reason':'没有对应 NFO 或可靠的完整资料','metadata_valid':False,'nfo':'','missing':[],
                'missing_kinds':[],'readonly':False,'preview_missing':False}
        def finish(state,reason):
            result.update(state=state,label=LABELS[state],reason=reason,scraped=bool(result['metadata_valid']))
            return result
        try:
            stat=video.stat()
            if self.include_active:
                if self.active_paths is None:
                    from .task_actions import active_records
                    self.active_paths={media_index.key(p) for t in active_records() if t.get('task_type')!='scan'
                                       for p in ((t.get('file_organizer') or {}).get('organized_files') or t.get('input_files') or [t.get('input_directory')]) if p}
                if media_index.key(video) in self.active_paths:return finish('deferred','影片正在排队、处理或补图，暂不重复操作')
            if stat.st_size==0:return finish('deferred','视频为空，可能仍在下载')
            if time.time_ns()-stat.st_mtime_ns<self.stability_seconds*1_000_000_000:return finish('deferred','视频在最近 15 秒内有写入，等待稳定后再处理')
            from .local_preview import preview_gap

            readonly = not self.writable(video.parent)
            preview = preview_gap(video, shared=self.shared_folder(video.parent), writable=not readonly)
            result.update(readonly=readonly, preview_path=preview['path'], preview_missing=preview['missing'],
                          preview_reason=preview['reason'], preview_shared=preview['shared'])
            nfo=self.nfo_for(video)
            if not nfo:
                entries=self.entries(video.parent)
                other_stems={p.stem.casefold() for p in entries if p.suffix.casefold() in VIDEO_EXTENSIONS and p!=video}
                if any(p.suffix.casefold()=='.nfo' and p.stem.casefold() not in other_stems for p in entries):
                    return finish('review','目录内 NFO 无法唯一对应此视频，请检查影片与资料匹配')
                result['availability'] = {'nfo': False, 'preview': not preview['missing']}
                if readonly:
                    return finish('review', '目录只读，无法写入缺失的 NFO；请解除只读后重试')
                if media_index.lookup(video):
                    return finish('new', '已刮削影片缺少 NFO，准备重新刮削')
                return finish('new','没有对应 NFO，准备获取影片资料')
            result['nfo']=str(nfo)
            meta=self.metadata(nfo)
            expected=identity(video.stem)
            if expected and meta['identity'] and expected!=meta['identity']:
                return finish('review','NFO 影片标识与视频文件名冲突')
            result.update(metadata_valid=True,identity=meta['identity'] or expected,
                          nfo_title=meta['title'],nfo_number=meta['number'],nfo_plot=meta.get('plot',''))
            if not meta['title']:
                result['metadata_valid']=False
                result['availability'] = {'nfo': True, 'title': False, 'plot': bool(meta.get('plot')),
                                          'preview': not preview['missing']}
                if readonly:
                    return finish('review', '目录只读，无法补写 NFO 缺失的标题；请解除只读后重试')
                return finish('new', 'NFO 缺少标题，准备重新刮削补齐')
            record=media_index.lookup(video)
            sample=None
            if record and (record['size'],record['mtime_ns'])!=(stat.st_size,stat.st_mtime_ns):
                sample=media_index.fingerprint(video)
                if record['size']!=stat.st_size or record.get('fingerprint')!=sample:
                    return finish('review','视频与处理索引不同，可能已替换版本；不自动套用旧资料')
            if not record and result['identity']:
                candidates=media_index.candidates(stat.st_size,result['identity'])
                if candidates:
                    sample=media_index.fingerprint(video)
                    matching=[r for r in candidates if r.get('fingerprint')==sample]
                    if matching:
                        # Only reuse same-folder artwork targets; moved folders require fresh local discovery.
                        record=matching[0] if Path(matching[0]['path']).parent==video.parent else {**matching[0],'artwork':{}}
                        result['fingerprint_hint']='抽样指纹匹配，已另外校验当前 NFO；不代表精确查重'
            if not record:
                record=media_index.legacy_evidence(video)
            artwork=(record or {}).get('artwork') or {}
            required=[]; kinds=[]
            if artwork.get('fanart_file') and artwork.get('poster_file'):
                for name in ('fanart_file','poster_file'):
                    target=Path(artwork[name])
                    if target.resolve().parent!=video.parent.resolve():return finish('review','历史图片目标不在影片目录内，需人工确认')
                    required.append(target)
                    kinds.append('fanart' if name=='fanart_file' else 'poster')
                if self.config.get('summarizer', {}).get('extra_fanarts', {}).get('enabled', True):
                    gallery = video.parent / 'extrafanart'
                    has_stills = any(self.image_ok(path) for path in gallery.glob('*')
                                     if path.suffix.lower() in {'.jpg', '.jpeg', '.png', '.webp'})
                    if not has_stills:
                        required.extend(gallery / f'{i}.png' for i, _ in enumerate(artwork.get('preview_pics') or []))
                        kinds.extend('stills' for _ in artwork.get('preview_pics') or [])
            else:
                movie_keys={movie_file_key(p) for p in self.entries(video.parent) if p.suffix.casefold() in VIDEO_EXTENSIONS}
                isolated=len(movie_keys)==1
                for basename in ('poster','fanart'):
                    allowed={(video.stem+'-'+basename).casefold()}
                    if isolated:allowed.add(basename)
                    candidates=[p for p in self.entries(video.parent) if p.stem.casefold() in allowed and p.suffix.casefold() in ('.jpg','.jpeg','.png','.webp')]
                    fallback=video.parent/((basename if isolated else video.stem+'-'+basename)+'.jpg')
                    required.append(next((p for p in candidates if self.image_ok(p)),fallback))
                    kinds.append(basename)
            missing=[str(p) for p in required if not self.image_ok(p)]
            missing_kinds=[]
            for kind,path in zip(kinds,required):
                if str(path) in missing and kind not in missing_kinds:missing_kinds.append(kind)
            result['missing']=missing
            result['missing_kinds']=missing_kinds
            result['artwork']=artwork
            poster = required[1] if artwork.get('fanart_file') and artwork.get('poster_file') else required[0]
            result['catalog_cover'] = str(poster) if self.image_ok(poster) else ''
            from .tasks import _fanart_paths

            result['availability'] = {
                'nfo': True,
                'title': bool(meta['title']),
                'plot': bool(meta.get('plot')),
                'poster': bool(result['catalog_cover']),
                'fanart': self.image_ok(required[0] if artwork.get('fanart_file') and artwork.get('poster_file') else required[1]),
                'stills': len(_fanart_paths(str(video), {'save_dir': str(video.parent)})),
                'preview': not preview['missing'],
            }
            if missing:
                if readonly:
                    return finish('review', f'目录只读，无法写入缺少或损坏的 {len(missing)} 张图片；请解除只读后重试')
                cover_missing=any(Path(p).parent==video.parent for p in missing)
                can_cover=not cover_missing or bool(artwork.get('cover_urls')) or (artwork.get('fanart_file') and self.image_ok(artwork['fanart_file']) and missing==[artwork.get('poster_file')])
                if artwork and can_cover:return finish('repair',f'资料有效，缺少或损坏 {len(missing)} 张图片，仅补图')
                return finish('review',f'资料有效，但缺少或损坏 {len(missing)} 张图片；没有可信图片来源，请检查或强制重刮')
            if learn:
                sample=sample or (record or {}).get('fingerprint') or media_index.fingerprint(video)
                after=video.stat()
                if (stat.st_size,stat.st_mtime_ns)!=(after.st_size,after.st_mtime_ns):return finish('deferred','文件在检查时发生变化，稍后重新检查')
                media_index.save({**(record or {}),'path':media_index.key(video),'size':stat.st_size,'mtime_ns':stat.st_mtime_ns,'identity':result['identity'],'fingerprint':sample,'nfo':str(nfo),'artwork':artwork})
            if preview['missing']:
                return finish('preview', 'NFO 有效且图片完整，缺少 preview.jpg；使用本地 FFmpeg 生成预览（不联网）' + (f'；{preview["reason"]}' if preview.get('reason') else ''))
            return finish('complete','NFO 有效且对应影片，所需图片完整，跳过')
        except (OSError,ValueError,ET.ParseError,sqlite3.Error) as exc:
            return finish('review','检查失败，未自动覆盖：'+str(exc))

    @staticmethod
    def discovery_id(video):
        return 'indexed-' + hashlib.sha256(media_index.key(video).encode()).hexdigest()[:24]

    def index_discovery(self, decision):
        from .task_store import catalog_discovery

        video = Path(decision['files'][0])
        meta = self.metadata(Path(decision['nfo']))
        root = meta['root']
        cover = decision.get('catalog_cover', '')
        film_id = self.discovery_id(video)
        catalog_discovery({
            'id': film_id, 'status': 'succeeded', 'input_directory': str(video),
            'input_files': decision['files'], 'title': meta['title'], 'cover_count': int(bool(cover)),
            'fanart_count': decision['availability']['stills'],
            'artwork_override': {'cover': [cover] if cover else []},
            'progress': {'metadata': {'dvdid': meta['number'], 'title': meta['title'],
                         'actress': [name.text for name in root.findall('actor/name') if name.text],
                         'producer': root.findtext('studio', ''), 'publish_date': root.findtext('premiered', ''),
                         'series': meta.get('series', '')},
                         'output': {'save_dir': str(video.parent)}},
        })

    def classify_group(self, paths, *, cached=False, learn=True):
        paths = list(paths)
        signature = None
        if cached:
            folder = Path(paths[0]).parent
            scope = json.dumps(sorted(media_index.key(p) for p in paths))
            extra = self.config.get('summarizer', {}).get('extra_fanarts', {}).get('enabled', True)
            try:
                signature = json.dumps([4, extra, self.directory_signature(folder)])
                existing = media_index.scan_cache(scope, signature)
                if existing is not None:
                    if learn:
                        from .task_store import catalog_artwork_record

                        if catalog_artwork_record(self.discovery_id(paths[0])) is None:
                            self.index_discovery(existing)
                    return existing
            except (OSError, sqlite3.Error):
                signature = None
        results=[self.classify(p, learn=learn) for p in paths]
        priority={'review':6,'deferred':5,'new':4,'copy':3,'repair':3,'preview':2,'complete':1}
        decision=max(results,key=lambda r:priority.get(r['state'],0))
        decision = {**decision, 'files': [str(p) for p in paths], 'members': results}
        if cached and learn and decision.get('metadata_valid'):
            try:
                self.index_discovery(decision)
            except (OSError, sqlite3.Error):
                signature = None
        if signature is not None and decision['state'] == 'complete' and learn:
            try:
                if signature == json.dumps([4, extra, self.directory_signature(folder)]):
                    media_index.scan_cache(scope, signature, decision)
            except (OSError, sqlite3.Error):
                pass
        return decision
