import json
import shutil
import sqlite3
import sys
from pathlib import Path
from unittest.mock import Mock

import pytest

sys.path.insert(0, str(Path(__file__).parents[1] / 'scripts'))
import fnos_cutover as cut


def test_wal_copy_and_pending(tmp_path):
    root = tmp_path / 'data'
    root.mkdir()
    with sqlite3.connect(root / 'tasks.db') as db:
        db.execute('pragma journal_mode=wal')
        db.execute('create table tasks(status text, payload text)')
        db.execute("insert into tasks values('queued','{}')")
        db.commit()
        with pytest.raises(ValueError):
            cut.idle(root)
        db.execute("update tasks set status='succeeded'")
        db.commit()
        cut.idle(root)
        assert cut.inventory(root)
    db.close()


def transaction(tmp_path):
    conf = tmp_path / 'site.json'
    conf.write_text(json.dumps({'project': 'demo', 'service': 'web', 'data': str(tmp_path / 'data'),
                                'files': [str(tmp_path / 'compose.yml')], 'hook': str(tmp_path / 'check')}))
    tx = cut.Transaction(conf, tmp_path / 'state', Mock())
    tx.state.mkdir()
    tx.journal = {'old': 'old', 'new': 'new'}
    tx.data.mkdir()
    return tx


def test_before_release_recovery_and_idempotence(tmp_path):
    tx = transaction(tmp_path)
    tx.original.mkdir()
    (tx.original / 'original').touch()
    tx.stage('starting')
    tx.stop = Mock()
    tx.up = Mock()
    tx.health = Mock()
    tx.unchanged = Mock()
    tx.rollback()
    tx.rollback()
    assert tx.up.call_count == 1 and (tx.data / 'original').exists()
    assert tx.failed.is_dir() and tx.journal['stage'] == 'restored'


def test_post_release_never_overwrites(tmp_path):
    tx = transaction(tmp_path)
    tx.stage('released')
    (tx.data / 'new-write').touch()
    with pytest.raises(ValueError, match='reconcile'):
        tx.rollback()
    assert (tx.data / 'new-write').exists()
    tx.docker.assert_not_called()


def test_auto_rollback_on_migration_or_timeout(tmp_path):
    tx = transaction(tmp_path)
    tx.prepare = Mock()
    tx.stop = Mock()
    tx.snapshot = Mock()
    tx.up = Mock()
    tx.health = Mock(side_effect=TimeoutError)
    tx.rollback = Mock()
    with pytest.raises(TimeoutError):
        tx.apply()
    tx.rollback.assert_called_once()


def test_full_fake_compose_rollback(tmp_path, monkeypatch):
    tx = transaction(tmp_path)
    tx.files[0].touch()
    tx.hook_path.touch(mode=0o700)
    tx.hook_path.chmod(0o700)
    with sqlite3.connect(tx.data / 'tasks.db') as db:
        db.execute('create table tasks(status text,payload text)')
    db.close()
    (tx.data / 'policy').write_text('none')
    old, new = ['sha256:' + c * 64 for c in 'ab']
    tag = 'javsp-local:v1-' + 'c' * 40
    tx.cfg.update(image=tag, id=new, devices=[], mounts={'/app/data': [str(tx.data), True]}, require_hardware=False)
    tx.site.write_text(json.dumps(tx.cfg))
    running = [old]
    phases = []
    labels = {'com.docker.compose.config-hash': 'match', 'io.javsp.upgrade-maintenance': '1',
              'org.opencontainers.image.revision': tag[-40:]}
    def fake(*args, **kw):
        if 'compose' in args:
            if '--help' in args:
                return b'--pull never --no-build --no-deps'
            if '--hash' in args:
                return b'web match'
            if 'ps' in args:
                return b'cid' if running else b''
            if 'config' in args:
                if args.count('-f') == 2:
                    return Path(args[args.index('config') - 1]).read_bytes()
                return b'{"services":{"web":{"image":"prior"}}}'
            assert 'up' in args and 'never' in args and '--no-deps' in args and '--no-build' in args
            running[:] = [old if args[args.index('up') - 1].endswith('old.json') else new]
            return b''
        if args[0] == 'container':
            return json.dumps([{'Id': 'cid', 'Image': running[0], 'State': {'Running': True, 'Health': {'Status': 'healthy'}},
                                'Config': {'Labels': labels, 'Env': ['JAVSP_WEB_DATA_DIR=/app/data', 'JAVSP_UPGRADE_MAINTENANCE=1']},
                                'Mounts': [{'Destination': '/app/data', 'Source': str(tx.data), 'Type': 'bind', 'RW': True}],
                                'HostConfig': {'Privileged': False}}]).encode()
        if args[0] == 'image':
            return json.dumps([{'Id': new if args[-1] == tag else old, 'Config': {'Labels': labels},
                                'Os': 'linux', 'Architecture': 'amd64'}]).encode()
        if args[0] == 'info':
            return str(tmp_path).encode()
        if args[0] == 'rm':
            running.clear()
        assert args[0] in ('stop', 'rm', 'exec')
        return b''
    def copy(args, **kw):
        if args[0] == 'cp':
            shutil.copytree(args[-2], args[-1])
        else:
            assert args == ['sync']
    monkeypatch.setattr(cut.subprocess, 'run', copy)
    monkeypatch.setattr(cut.time, 'sleep', lambda _: None)
    monkeypatch.setattr(cut.os, 'access', lambda *args: True)
    tx.docker = fake
    tx.hook = lambda phase, *args: phases.append(phase)
    tx.apply()
    assert running == [new] and phases == ['freeze', 'snapshot', 'verify']
    (tx.data / 'policy').write_text('candidate')
    reopened = cut.Transaction(tx.site, tx.state, fake)
    reopened.rollback()
    assert running == [old] and (tx.data / 'policy').read_text() == 'none'
    assert (tx.failed / 'policy').read_text() == 'candidate'
