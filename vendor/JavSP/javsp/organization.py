"""Recoverable output transactions: stage first, publish without overwriting, retire sources last."""
from __future__ import annotations

import errno
import json
import os
import shutil
from contextlib import contextmanager
import tempfile
import uuid
from pathlib import Path


class RecoveryRequired(OSError):
    """Preserved files/journal need inspection before another organization attempt."""


MANUAL_COVER_MARKER = '.javsp-manual-cover.json'
MANUAL_FANART_MARKER = '.javsp-manual-fanart.json'


def manual_cover_protected(folder):
    """A manually adjusted poster is protected against later scrape/repair writes."""
    try:
        return (Path(folder) / MANUAL_COVER_MARKER).is_file()
    except OSError:
        return False


def manual_poster_preserved(folder, poster):
    """True only when a manual marker and a readable poster both exist."""
    if not manual_cover_protected(folder):
        return False
    try:
        from javsp.artwork_validation import valid_artwork
        return valid_artwork(poster)
    except (OSError, ValueError):
        return False


def manual_fanart_protected(folder):
    """A manually adjusted wide fanart is protected against later scrape writes."""
    try:
        return (Path(folder) / MANUAL_FANART_MARKER).is_file()
    except OSError:
        return False


def manual_fanart_preserved(folder, fanart):
    """True only when a manual fanart marker and a readable wide image exist."""
    if not manual_fanart_protected(folder):
        return False
    try:
        from javsp.artwork_validation import valid_artwork
        return valid_artwork(fanart)
    except (OSError, ValueError):
        return False


def signature(path):
    stat=Path(path).stat()
    return [stat.st_dev,stat.st_ino,stat.st_size,stat.st_mtime_ns]


def sync_directory(path):
    if os.name=='nt':return
    fd=os.open(path,os.O_RDONLY)
    try:os.fsync(fd)
    finally:os.close(fd)


def atomic_text(path,text):
    """A failed write never truncates a previous metadata file."""
    path=Path(path);path.parent.mkdir(parents=True,exist_ok=True)
    fd,temp=tempfile.mkstemp(prefix='.javsp-write-',dir=path.parent)
    try:
        with os.fdopen(fd,'w',encoding='utf-8',newline='') as stream:
            stream.write(text);stream.flush();os.fsync(stream.fileno())
        os.replace(temp,path);sync_directory(path.parent)
    finally:
        if os.path.lexists(temp):os.unlink(temp)


class OrganizationTransaction:
    def __init__(self,output,policy='never'):
        self.output=Path(output).absolute();self.policy=policy;self.operations=[];self.backups=[];self.published=[]
        self.committed=False;self.failed_recovery=False;self.rolled_back=False;self.stage=None;self.lock=None
        self.state='staging'
        self.partials = []

    def __enter__(self):
        self.output.mkdir(parents=True,exist_ok=True)
        self.output=self.output.resolve()
        self.lock=self.output/'.javsp-organize.lock'
        try:
            fd=os.open(self.lock,os.O_CREAT|os.O_EXCL|os.O_WRONLY,0o600)
        except FileExistsError as exc:
            raise RecoveryRequired(f'目标目录正在整理或上次异常退出，请检查锁文件：{self.lock}') from exc
        self.lock_owned=True
        try:
            with os.fdopen(fd,'w',encoding='utf-8') as stream:
                stream.write(json.dumps({'pid':os.getpid(),'id':uuid.uuid4().hex}));stream.flush();os.fsync(stream.fileno())
            stale=list(self.output.glob('.javsp-txn-*'))
            if stale:raise RecoveryRequired(f'发现未清理的整理事务，先检查恢复日志：{stale[0] / "journal.json"}')
            self.stage=Path(tempfile.mkdtemp(prefix='.javsp-txn-',dir=self.output))
            self._journal()
            return self
        except BaseException:
            self.lock.unlink(missing_ok=True);self.lock_owned=False
            raise

    def _journal(self):
        atomic_text(self.stage/'journal.json',json.dumps({'version':1,'state':self.state,'output':str(self.output),
                   'operations':self.operations,'backups':self.backups,'published':self.published,
                   'partials':self.partials},ensure_ascii=False,indent=2))

    def _target(self,path):
        path=Path(path).absolute()
        if path.is_symlink() or not path.resolve().is_relative_to(self.output):
            raise ValueError('整理目标超出输出目录或为符号链接：'+str(path))
        if path==self.lock or path.is_relative_to(self.stage):raise ValueError('无效整理目标：'+str(path))
        return path

    def _add(self,source,target,kind,hardlink=False,conflicts=()):
        source=Path(source).absolute();target=self._target(target)
        if (any(op['target']==str(target) for op in self.operations)
                or any(entry['path']==str(target) for entry in self.published)):
            raise ValueError('多个文件使用相同整理目标：'+str(target))
        if source.is_symlink() or not source.is_file():raise ValueError('源文件不存在或为符号链接：'+str(source))
        same=target.is_file() and os.path.samefile(source,target)
        conflict_paths=list(dict.fromkeys([str(self._target(p)) for p in conflicts]+([str(target)] if target.exists() and not same else [])))
        if conflict_paths and self.policy=='never' and not same:raise FileExistsError('保留已有文件：'+str(target))
        if kind=='video' and not same:
            incoming=source.stat()
            for conflict in conflict_paths:
                existing=Path(conflict).stat()
                if (self.policy=='larger' and incoming.st_size<=existing.st_size) or (self.policy=='newer' and incoming.st_mtime_ns<=existing.st_mtime_ns):
                    raise FileExistsError('整理期间目标版本已变化，按覆盖策略保留已有影片：'+conflict)
        op={'source':str(source),'target':str(target),'kind':kind,'hardlink':hardlink,'same':same,'signature':signature(source),
            'conflicts':[{'path':p,'signature':signature(p)} for p in conflict_paths if p!=str(source)]}
        self.operations.append(op);self._journal()

    def add_video(self,source,target,hardlink=False,conflicts=()):self._add(source,target,'video',hardlink,conflicts)
    def add_asset(self,source,target):self._add(source,target,'asset')

    @contextmanager
    def image_partial(self, destination):
        target = self._target(destination)
        if any(entry['path'] == str(target) for entry in self.published):
            raise FileExistsError('多个图片使用相同整理目标：'+str(target))
        target.parent.mkdir(parents=True, exist_ok=True)
        partial = target.parent / f'.javsp-image-{uuid.uuid4().hex}.part'
        self.partials.append(str(partial))
        self._journal()
        try:
            os.close(os.open(partial, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600))
        except FileExistsError:
            self.partials.remove(str(partial))
            self._journal()
            raise
        try:
            yield partial
        finally:
            partial.unlink(missing_ok=True)
            self.partials.remove(str(partial))

    def publish_image(self, partial, destination):
        target = self._target(destination)
        old = None
        if os.path.lexists(target):
            if self.policy == 'never':
                raise FileExistsError('保留已有文件：'+str(target))
            old = {'path': str(target), 'signature': signature(target)}
        # Retain inode references for rollback and recovery without copying image bytes.
        staged = self.stage / f'publish-image-{len(self.published)}'
        old_backup_count = len(self.backups)
        os.link(partial, staged)
        try:
            if old:
                self._backup(old, keep_target=True)
            entry = {'path': str(target), 'staged': str(staged), 'signature': signature(staged)}
            self.published.append(entry)
            self._journal()
            if (signature(target) != old['signature'] if old else os.path.lexists(target)):
                raise FileExistsError('目标文件在检查后发生变化，未覆盖：'+str(target))
            os.replace(partial, target)
        except Exception:
            if self.published and self.published[-1]['staged'] == str(staged):
                self.published.pop()
            backups = self.backups[old_backup_count:]
            del self.backups[old_backup_count:]
            self._journal()
            for backup in backups:
                Path(backup['backup']).unlink(missing_ok=True)
            staged.unlink()
            raise

    def _prepare(self,op,index):
        source=Path(op['source']);staged=self.stage/f'publish-{index}{source.suffix}'
        if signature(source)!=op['signature']:raise OSError('源文件在整理期间已变化：'+str(source))
        try:os.link(source,staged)
        except OSError as exc:
            if op['hardlink'] or exc.errno not in (errno.EXDEV,errno.EPERM,errno.EACCES,errno.ENOTSUP,errno.EOPNOTSUPP):raise
            shutil.copy2(source,staged)
            with staged.open('r+b') as stream:os.fsync(stream.fileno())
        if signature(source)!=op['signature'] or staged.stat().st_size!=op['signature'][2]:
            raise OSError('整理暂存文件验证失败：'+str(source))
        op['staged']=str(staged);self._journal()

    def _backup(self,conflict,keep_target=False):
        path=Path(conflict['path'])
        if any(b['path']==str(path) for b in self.backups):return
        if signature(path)!=conflict['signature']:raise FileExistsError('目标文件在检查后发生变化，未覆盖：'+str(path))
        backup=self.stage/f'backup-{len(self.backups)}{path.suffix}'
        entry={**conflict,'backup':str(backup),'removed':False}
        self.backups.append(entry);self._journal()
        os.link(path,backup)
        if signature(path)!=conflict['signature']:raise FileExistsError('备份时目标变化：'+str(path))
        if not keep_target:path.unlink()
        entry['removed']=True;self._journal()

    def _rollback(self,original):
        self.rolled_back=True;errors=[]
        for entry in reversed(self.published):
            target=Path(entry['path'])
            try:
                if target.exists():
                    if not os.path.samefile(target,entry['staged']):
                        if any(b['path']==str(target) and Path(b['backup']).exists()
                               and os.path.samefile(target,b['backup']) for b in self.backups):
                            continue
                        raise OSError('目标已被其他写入者更改')
                    target.unlink()
            except OSError as exc:errors.append(f'{target}: {exc}')
        for entry in reversed(self.backups):
            if not entry['removed']:continue
            try:
                target=Path(entry['path']);backup=Path(entry['backup'])
                if target.exists():
                    if not os.path.samefile(target,backup):raise FileExistsError('恢复目标已被占用')
                else:os.link(backup,target)
            except OSError as exc:errors.append(f'{entry["path"]} <- {entry["backup"]}: {exc}')
        self.state='recovery_required' if errors else 'rolled_back'
        try:self._journal()
        except OSError as exc:errors.append('恢复日志写入失败：'+str(exc))
        if errors:
            self.failed_recovery=True
            raise RecoveryRequired(f'整理失败：{original}；部分恢复失败：'+ '；'.join(errors)+f'。保留恢复日志：{self.stage / "journal.json"}') from original

    def commit(self):
        if self.committed:raise ValueError('事务已提交')
        try:
            self.state='preparing';self._journal()
            for i,op in enumerate(self.operations):
                if not op['same']:self._prepare(op,i)
            self.state='publishing';self._journal()
            for op in self.operations:
                if op['same']:continue
                for conflict in op['conflicts']:self._backup(conflict)
                target=Path(op['target']);target.parent.mkdir(parents=True,exist_ok=True)
                # Atomic exclusive publication; no rename/move fallback can clobber a late file.
                entry={'path':str(target),'staged':op['staged'],'signature':signature(op['staged'])};self.published.append(entry);self._journal()
                try:os.link(op['staged'],target)
                except BaseException:
                    self.published.pop();self._journal();raise
                sync_directory(target.parent)
            for op in self.operations:
                if signature(op['source'])!=op['signature']:raise OSError('提交前源文件已变化：'+op['source'])
            for entry in self.published:
                if signature(entry['path'])!=entry['signature']:raise OSError('提交前输出文件已变化：'+entry['path'])
                if Path(entry['staged']).name.startswith('publish-image-'):
                    sync_directory(Path(entry['path']).parent)
            self.state='committed';self._journal();self.committed=True
        except Exception as exc:
            self._rollback(exc);raise
        # A completed copy remains usable even if source removal fails. Keep journal/backups.
        cleanup=[]
        for op in self.operations:
            if op['kind']=='video' and not op['hardlink'] and not op['same']:
                try:
                    if any(signature(entry['path'])!=entry['signature'] for entry in self.published):raise OSError('输出文件已变化，保留源文件')
                    if signature(op['source'])!=op['signature']:raise OSError('源文件已变化，保留源文件')
                    Path(op['source']).unlink()
                except OSError as exc:cleanup.append(op['source']+': '+str(exc))
        if cleanup:
            self.failed_recovery=True;self.state='committed_cleanup_required';self._journal()
            raise RecoveryRequired('输出已完整提交，但源文件清理未完成：'+'；'.join(cleanup)+f'。日志：{self.stage / "journal.json"}')

    def __exit__(self,typ,value,tb):
        try:
            if typ and not self.committed and not self.rolled_back:self._rollback(value)
            if not self.failed_recovery:shutil.rmtree(self.stage)
        finally:
            if getattr(self,'lock_owned',False):self.lock.unlink(missing_ok=True)


class MovieTransaction:
    """Keep the legacy Movie API while staging metadata and tracking live artwork."""
    fields=('nfo_file','fanart_file','poster_file')

    def __init__(self,movie,policy='never'):
        self.movie=movie;self.tx=OrganizationTransaction(movie.save_dir,policy);self.original={};self.staged=False

    def __enter__(self):self.tx.__enter__();return self

    def stage_assets(self):
        self.original={field:getattr(self.movie,field) for field in (*self.fields,'save_dir')}
        for field in self.fields:
            path=Path(getattr(self.movie,field)).absolute()
            relative=path.relative_to(Path(self.movie.save_dir).absolute())
            if field != 'nfo_file':
                setattr(self.movie,field,str(self.tx.output/relative))
            else:
                staged=self.tx.stage/'assets'/relative;staged.parent.mkdir(parents=True,exist_ok=True)
                setattr(self.movie,field,str(staged))
        self.movie.save_dir=str(self.tx.stage/'assets');self.staged=True
        self.movie._organization_transaction=self

    def final_path(self,path):
        path=Path(path).absolute()
        assets=self.tx.stage/'assets'
        return str(self.tx.output/path.relative_to(assets) if self.staged and path.is_relative_to(assets) else path)

    def organize(self,hardlink=False,policy='never',move=True):
        final_fields={field:self.final_path(getattr(self.movie,field)) for field in self.fields} if self.staged else {}
        if move:
            for source,target in zip(self.movie.files,self.movie.organization_paths()):
                target=self.final_path(target) if self.staged else target
                staged_dir=self.movie.save_dir
                self.movie.save_dir=str(self.tx.output)
                try:conflicts=self.movie.organization_conflicts(target)
                finally:self.movie.save_dir=staged_dir
                self.tx.add_video(source,target,hardlink,conflicts)
        if self.staged:
            for asset in sorted((self.tx.stage/'assets').rglob('*')):
                if asset.is_file():self.tx.add_asset(asset,self.final_path(asset))
        self.tx.commit()
        for field,path in final_fields.items():setattr(self.movie,field,path)
        if self.staged:self.movie.save_dir=self.original['save_dir']
        if move:self.movie.new_paths=self.movie.organization_paths()

    def __exit__(self,*exc):
        try:return self.tx.__exit__(*exc)
        finally:
            if self.staged and not self.tx.committed:
                for field,value in self.original.items():setattr(self.movie,field,value)
            if hasattr(self.movie,'_organization_transaction'):del self.movie._organization_transaction
