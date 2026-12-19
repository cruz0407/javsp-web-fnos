"""Explicit recovery of abandoned output transactions after workers are stopped."""
import argparse
import json
import os
import shutil
from pathlib import Path

from .organization import RecoveryRequired, signature, sync_directory


def inspect(output):
    output=Path(output).resolve()
    records=[]
    for folder in sorted(output.glob('.javsp-txn-*')):
        try:
            data=json.loads((folder/'journal.json').read_text(encoding='utf-8'))
            records.append({'journal':str(folder/'journal.json'),'state':data.get('state'),'files':len(data.get('operations',[]))})
        except (OSError,ValueError) as exc:records.append({'journal':str(folder/'journal.json'),'error':str(exc)})
    return {'output':str(output),'locked':(output/'.javsp-organize.lock').exists(),'transactions':records}


def _validated(output,folder):
    if folder.is_symlink() or folder.resolve().parent!=output:raise ValueError('事务目录无效')
    data=json.loads((folder/'journal.json').read_text(encoding='utf-8'))
    if data.get('version')!=1 or Path(data['output']).resolve()!=output:raise ValueError('不匹配的恢复日志')
    def target(value):
        p=Path(value)
        if p.is_symlink() or not p.is_absolute() or not p.resolve().is_relative_to(output) or p.resolve().is_relative_to(folder):raise ValueError('无效目标路径：'+str(p))
    def internal(value,prefix):
        p=Path(value)
        if p.is_symlink() or p.resolve().parent!=folder or not p.name.startswith(prefix):raise ValueError('无效备份/暂存路径')
    for entry in data['published']:
        target(entry['path']);internal(entry['staged'],'publish-')
        if len(entry.get('signature',[]))!=4:raise ValueError('缺少已发布文件校验信息')
    for entry in data['backups']:target(entry['path']);internal(entry['backup'],'backup-')
    for entry in data['operations']:
        target(entry['target'])
        if not Path(entry['source']).is_absolute() or Path(entry['source']).is_symlink():raise ValueError('无效源路径')
        if len(entry['signature'])!=4:raise ValueError('缺少源文件校验信息')
        if entry.get('staged'):internal(entry['staged'],'publish-')
    for value in data.get('partials', []):
        target(value)
        name = Path(value).name
        token = name.removeprefix('.javsp-image-').removesuffix('.part')
        if name != f'.javsp-image-{token}.part' or len(token) != 32 or any(c not in '0123456789abcdef' for c in token):
            raise ValueError('无效图片下载暂存路径：'+value)
    return data


def recover(output,confirmed_stopped=False,*,expected_pid=None,expected_id=None,expected_lock_absent=False):
    if not confirmed_stopped:raise ValueError('先停止对应 JavSP 工作进程，再明确确认恢复')
    output=Path(output).resolve()
    lock=output/'.javsp-organize.lock'
    if expected_lock_absent and os.path.lexists(lock):
        return {'recovered':0,'output':str(output)}
    if expected_pid is not None and not lock.is_file():
        return {'recovered':0,'output':str(output)}
    guard=output/'.javsp-recovery.lock'
    try:fd=os.open(guard,os.O_CREAT|os.O_EXCL|os.O_WRONLY,0o600)
    except FileExistsError as exc:raise RecoveryRequired('已有恢复操作或遗留恢复锁：'+str(guard)) from exc
    os.close(fd)
    try:
        # Re-check ownership under the guard: a new organizer may have started meanwhile.
        if expected_lock_absent and os.path.lexists(lock):
            return {'recovered':0,'output':str(output)}
        if expected_pid is not None:
            try:
                if lock.is_symlink():
                    return {'recovered':0,'output':str(output)}
                owner = json.loads(lock.read_text(encoding='utf-8'))
                if not isinstance(owner, dict) or owner.get('pid') != expected_pid:
                    return {'recovered':0,'output':str(output)}
                if expected_id is not None and owner.get('id') != expected_id:
                    return {'recovered':0,'output':str(output)}
            except (FileNotFoundError, ValueError):
                return {'recovered':0,'output':str(output)}
        # Preserve any abandoned organizer lock. Otherwise reserve the directory now.
        if not os.path.lexists(lock):
            fd=os.open(lock,os.O_CREAT|os.O_EXCL|os.O_WRONLY,0o600);os.close(fd)
        if lock.is_symlink():raise RecoveryRequired('整理锁为符号链接，停止恢复')
        folders=sorted(output.glob('.javsp-txn-*'))
        try:plans=[(folder,_validated(output,folder)) for folder in folders]
        except (OSError,ValueError,KeyError,TypeError) as exc:raise RecoveryRequired('恢复日志校验失败：'+str(exc)) from exc
        errors=[];recovered=0
        for folder,data in plans:
            current=[]
            committed=data['state'] in ('committed','committed_cleanup_required')
            if committed:
                # Never remove another source until every published output is still ours.
                for entry in data['published']:
                    try:
                        if not os.path.samefile(entry['path'],entry['staged']) or signature(entry['path'])!=entry['signature']:raise ValueError('已提交目标被替换或内容属性已变化')
                    except (OSError,ValueError) as exc:current.append(entry['path']+': '+str(exc))
                if not current:
                    for op in data['operations']:
                        if op['kind']!='video' or op['hardlink'] or op['same']:continue
                        source=Path(op['source'])
                        try:
                            if source.exists():
                                if signature(source)!=op['signature']:raise ValueError('源文件被更改，保留原文件')
                                source.unlink()
                        except (OSError,ValueError) as exc:current.append(str(source)+': '+str(exc))
            else:
                for entry in reversed(data['published']):
                    path=Path(entry['path'])
                    try:
                        if path.exists():
                            restored=next((b for b in data['backups'] if b['path']==str(path) and Path(b['backup']).exists()
                                and signature(b['backup'])==b['signature'] and os.path.samefile(path,b['backup'])),None)
                            if restored:continue
                            if not os.path.samefile(path,entry['staged']):raise ValueError('目标不是此事务发布的文件，未删除')
                            path.unlink()
                    except (OSError,ValueError) as exc:current.append(str(path)+': '+str(exc))
                for entry in reversed(data['backups']):
                    path=Path(entry['path']);backup=Path(entry['backup'])
                    try:
                        if not backup.exists():
                            if entry['removed']:raise ValueError('原文件备份缺失')
                            continue
                        if signature(backup)!=entry['signature']:raise ValueError('原文件备份已变化')
                        if path.exists():
                            if not os.path.samefile(path,backup):raise ValueError('旧文件恢复目标被占用')
                        else:os.link(backup,path)
                    except (OSError,ValueError) as exc:current.append(f'{path} <- {backup}: {exc}')
            for value in data.get('partials', []):
                try:Path(value).unlink(missing_ok=True)
                except OSError as exc:current.append(value+': '+str(exc))
            if current:errors.extend(current)
            else:
                shutil.rmtree(folder);recovered+=1
        if errors:raise RecoveryRequired('恢复尚未完成，已保留备份和日志：'+'；'.join(errors))
        lock.unlink(missing_ok=True);sync_directory(output)
        return {'recovered':recovered,'output':str(output)}
    finally:guard.unlink(missing_ok=True)


def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('action',choices=['inspect','recover']);parser.add_argument('output')
    parser.add_argument('--confirm-stopped',action='store_true',help='Confirm all workers writing this directory are stopped')
    args=parser.parse_args()
    try:
        result=inspect(args.output) if args.action=='inspect' else recover(args.output,args.confirm_stopped)
        print(json.dumps(result,ensure_ascii=False,indent=2))
    except (OSError,ValueError) as exc:parser.exit(1,str(exc)+'\n')


if __name__=='__main__':main()
