"""Recoverable output transactions: stage first, publish without overwriting, retire sources last."""
from __future__ import annotations

import errno
import json
import os
import shutil
import threading
import time
from contextlib import contextmanager
import tempfile
import uuid
from pathlib import Path


class RecoveryRequired(OSError):
    """Preserved files/journal need inspection before another organization attempt."""


LOCK_NAME = '.javsp-organize.lock'
TXN_PREFIX = '.javsp-txn-'
# A lock file is created empty and then written; never treat a fresh empty lock as abandoned.
LOCK_WRITE_GRACE_SECONDS = 5.0


def _proc_stat(pid):
    """Linux /proc/<pid>/stat: (state, starttime ticks) or None when unavailable."""
    try:
        line = Path(f'/proc/{pid}/stat').read_text(encoding='utf-8', errors='replace')
    except OSError:
        return None
    try:
        tail = line[line.rfind(')') + 1:].split()
        return tail[0], int(tail[19])
    except (IndexError, ValueError):
        return None


def _proc_boot_id():
    try:
        return Path('/proc/sys/kernel/random/boot_id').read_text(encoding='utf-8').strip() or None
    except OSError:
        return None


def _windows_process_alive(pid):
    try:
        import ctypes
        kernel32 = ctypes.WinDLL('kernel32', use_last_error=True)
        kernel32.OpenProcess.restype = ctypes.c_void_p
        kernel32.OpenProcess.argtypes = [ctypes.c_ulong, ctypes.c_int, ctypes.c_ulong]
        kernel32.GetExitCodeProcess.argtypes = [ctypes.c_void_p, ctypes.POINTER(ctypes.c_ulong)]
        kernel32.CloseHandle.argtypes = [ctypes.c_void_p]
    except (ImportError, AttributeError, OSError):
        return True
    handle = kernel32.OpenProcess(0x1000, False, pid)  # PROCESS_QUERY_LIMITED_INFORMATION
    if not handle:
        return ctypes.get_last_error() == 5  # ERROR_ACCESS_DENIED: exists but not queryable
    try:
        code = ctypes.c_ulong()
        if not kernel32.GetExitCodeProcess(handle, ctypes.byref(code)):
            return True
        return code.value == 259  # STILL_ACTIVE
    finally:
        kernel32.CloseHandle(handle)


def _valid_pid(pid):
    return isinstance(pid, int) and not isinstance(pid, bool) and pid > 0


def process_alive(pid):
    """Best-effort liveness probe; never signals the process (Windows os.kill would terminate)."""
    if not _valid_pid(pid):
        return False
    if Path('/proc').is_dir():
        stat = _proc_stat(pid)
        if stat is not None:
            return stat[0] not in ('Z', 'X')
        return Path(f'/proc/{pid}').is_dir()
    if os.name == 'nt':
        return _windows_process_alive(pid)
    if os.name == 'posix':
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            return False
        except PermissionError:
            return True
        except OSError:
            return True
        return True
    return True  # unknown platform: keep the conservative live assumption


def process_identity():
    """Identity of the current process, used to detect PID reuse after container/host restart."""
    if not Path('/proc').is_dir():
        return {}
    stat = _proc_stat(os.getpid())
    boot = _proc_boot_id()
    identity = {}
    if boot:
        identity['boot'] = boot
    if stat is not None:
        identity['start'] = stat[1]
    return identity


def lock_owner_status(owner):
    """'alive' while the recorded process still owns the lock; 'dead'/'reused' when abandoned."""
    pid = owner.get('pid') if isinstance(owner, dict) else None
    if not _valid_pid(pid):
        return 'dead'
    if Path('/proc').is_dir():
        boot = owner.get('boot')
        current_boot = _proc_boot_id()
        if boot and current_boot and boot != current_boot:
            return 'reused'
        stat = _proc_stat(pid)
        if stat is None:
            return 'alive' if Path(f'/proc/{pid}').is_dir() else 'dead'
        state, start = stat
        if state in ('Z', 'X'):
            return 'dead'
        if owner.get('start') is not None and start != owner['start']:
            return 'reused'
        return 'alive'
    return 'alive' if process_alive(pid) else 'dead'


def read_lock_owner(path, attempts=3, delay=0.05):
    """Return (owner, state) where state is 'ok', 'missing' or 'unreadable'."""
    path = Path(path)
    for attempt in range(attempts):
        try:
            text = path.read_text(encoding='utf-8')
        except FileNotFoundError:
            return None, 'missing'
        except OSError:
            text = ''
        if text.strip():
            try:
                data = json.loads(text)
            except ValueError:
                data = None
            if isinstance(data, dict) and _valid_pid(data.get('pid')):
                return data, 'ok'
        if attempt + 1 < attempts:
            time.sleep(delay)
    return None, 'unreadable'


def _recovery_hint(output):
    return f'python -m javsp.transaction_recovery recover "{output}" --confirm-stopped'


def _transaction_requires_manual_review(folder):
    """A journal whose own rollback failed is never auto-retried; it needs inspection."""
    try:
        data = json.loads((Path(folder) / 'journal.json').read_text(encoding='utf-8'))
    except (OSError, ValueError):
        return True
    return data.get('state') == 'recovery_required'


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
        # Concurrent still/cover downloads share one transaction: each download
        # writes its own partial and only the short publish step mutates the
        # journal/lists, so an RLock keeps the shared state (and the atomic
        # journal writes) consistent without serialising the network transfer.
        self._lock = threading.RLock()

    def _clear_abandoned_state(self):
        """Recover residue left by a crashed/restarted process before taking the lock."""
        expected_pid=expected_id=None
        if os.path.lexists(self.lock):
            if self.lock.is_symlink() or not self.lock.is_file():
                raise RecoveryRequired(f'整理锁不是普通文件，请人工检查后移除：{self.lock}')
            owner,status=read_lock_owner(self.lock)
            if status=='ok':
                if lock_owner_status(owner)=='alive':
                    raise RecoveryRequired(f'目标目录正在整理或上次异常退出，请检查锁文件：{self.lock}')
                expected_pid=owner.get('pid');expected_id=owner.get('id')
            elif status=='unreadable':
                try:age=time.time()-self.lock.stat().st_mtime
                except OSError:age=LOCK_WRITE_GRACE_SECONDS
                # A concurrent owner may still be writing the payload it just created.
                if age<LOCK_WRITE_GRACE_SECONDS:
                    raise RecoveryRequired(f'目标目录正在整理，请稍后重试：{self.lock}')
        folders=sorted(self.output.glob(TXN_PREFIX+'*'))
        manual=[folder for folder in folders if _transaction_requires_manual_review(folder)]
        if manual:
            raise RecoveryRequired(f'发现未清理的整理事务，请检查恢复日志：{manual[0] / "journal.json"}；确认无整理进程后执行：{_recovery_hint(self.output)}')
        if not folders and not os.path.lexists(self.lock):
            return
        from .transaction_recovery import recover
        guard=({'expected_pid':expected_pid,'expected_id':expected_id} if expected_pid is not None
               else ({'expected_lock_absent':True} if not os.path.lexists(self.lock) else {}))
        try:
            recover(self.output,confirmed_stopped=True,**guard)
        except (OSError,ValueError) as exc:
            raise RecoveryRequired(f'自动恢复残留整理事务失败：{exc}。确认无整理进程后执行：{_recovery_hint(self.output)}') from exc

    def __enter__(self):
        self.output.mkdir(parents=True,exist_ok=True)
        self.output=self.output.resolve()
        self.lock=self.output/LOCK_NAME
        self._clear_abandoned_state()
        try:
            fd=os.open(self.lock,os.O_CREAT|os.O_EXCL|os.O_WRONLY,0o600)
        except FileExistsError as exc:
            raise RecoveryRequired(f'目标目录正在整理或上次异常退出，请检查锁文件：{self.lock}') from exc
        self.lock_owned=True
        try:
            self.lock_id=uuid.uuid4().hex
            payload={'pid':os.getpid(),'id':self.lock_id};payload.update(process_identity())
            with os.fdopen(fd,'w',encoding='utf-8') as stream:
                stream.write(json.dumps(payload));stream.flush();os.fsync(stream.fileno())
            stale=list(self.output.glob(TXN_PREFIX+'*'))
            if stale:raise RecoveryRequired(f'发现未清理的整理事务，先检查恢复日志：{stale[0] / "journal.json"}')
            self.stage=Path(tempfile.mkdtemp(prefix=TXN_PREFIX,dir=self.output))
            self._journal()
            return self
        except BaseException:
            self.lock.unlink(missing_ok=True);self.lock_owned=False
            raise

    def _journal(self):
        with self._lock:
            atomic_text(self.stage/'journal.json',json.dumps({'version':1,'state':self.state,'output':str(self.output),
                       'pid':os.getpid(),'lock_id':getattr(self,'lock_id',None),
                       'operations':self.operations,'backups':self.backups,'published':self.published,
                       'partials':self.partials},ensure_ascii=False,indent=2))

    def _target(self,path):
        path=Path(path).absolute()
        if path.is_symlink() or not path.resolve().is_relative_to(self.output):
            raise ValueError('整理目标超出输出目录或为符号链接：'+str(path))
        if path==self.lock or path.is_relative_to(self.stage):raise ValueError('无效整理目标：'+str(path))
        return path

    def _add(self,source,target,kind,hardlink=False,conflicts=()):
        with self._lock:
            self._add_locked(source,target,kind,hardlink,conflicts)

    def _add_locked(self,source,target,kind,hardlink=False,conflicts=()):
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
        with self._lock:
            if any(entry['path'] == str(target) for entry in self.published):
                raise FileExistsError('多个图片使用相同整理目标：'+str(target))
            target.parent.mkdir(parents=True, exist_ok=True)
            partial = target.parent / f'.javsp-image-{uuid.uuid4().hex}.part'
            self.partials.append(str(partial))
            self._journal()
        try:
            os.close(os.open(partial, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600))
        except FileExistsError:
            with self._lock:
                self.partials.remove(str(partial))
                self._journal()
            raise
        try:
            yield partial
        finally:
            partial.unlink(missing_ok=True)
            with self._lock:
                if str(partial) in self.partials:
                    self.partials.remove(str(partial))

    def publish_image(self, partial, destination):
        with self._lock:
            self._publish_image_locked(partial, destination)

    def _publish_image_locked(self, partial, destination):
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
        with self._lock:
            return self._rollback_locked(original)

    def _rollback_locked(self,original):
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
        with self._lock:
            return self._commit_locked()

    def _commit_locked(self):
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
