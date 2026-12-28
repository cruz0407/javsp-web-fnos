import importlib
import json
import secrets
import subprocess
import sys
import threading
from pathlib import Path
from unittest.mock import Mock

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'scripts'))
host = importlib.import_module('update_host')

OLD = 'sha256:' + '1' * 64
NEW = 'sha256:' + '2' * 64


def release(version='v1.2.4'):
    return {'schema': 1, 'platform': 'linux/amd64', 'version': version, 'revision': 'a' * 40,
            'repository': 'ghcr.io/cruz0407/javsp-web-fnos', 'data_schema': 'candidate-copy',
            'rollback': 'before-release-only', 'minimum_tool': 1,
            'config': NEW, 'manifest': OLD, 'index': NEW, 'size': 8, 'unpack': 10, 'sha256': 'b' * 64}


@pytest.fixture
def signed(tmp_path):
    private = tmp_path / 'private'
    pub = tmp_path / 'release.pem'
    subprocess.run(['openssl', 'genrsa', '-out', private, '2048'], check=True, capture_output=True)
    subprocess.run(['openssl', 'rsa', '-in', private, '-pubout', '-out', pub], check=True, capture_output=True)
    (tmp_path / 'image.tar.gz').write_bytes(b'archive!')

    def sign(**updates):
        path = tmp_path / 'release.json'
        path.write_text(json.dumps(release() | updates))
        subprocess.run(['openssl', 'dgst', '-sha256', '-sign', private, '-out', tmp_path / 'release.json.sig', path],
                       check=True, capture_output=True)
    sign()
    return sign


def test_real_signature_required_even_with_valid_json(tmp_path, signed):
    assert host.candidate(tmp_path, 'v1.2.3')['config'] == NEW
    for change in [{'repository': 'other.invalid'}, {'rollback': 'always'}, {'platform': 'linux/arm64'},
                   {'version': 'v1.2.3'}, {'version': 'v1.1.99'},
                   {'version': 'v1.2.4-rc1'}, {'config': 'bad'}, {'minimum_tool': 2}]:
        signed(**change)
        with pytest.raises(ValueError):
            host.candidate(tmp_path, 'v1.2.3')
    signed()
    (tmp_path / 'release.json').write_text(json.dumps(release('v9.9.9')))
    with pytest.raises(subprocess.CalledProcessError):
        host.candidate(tmp_path, 'v1.2.3')
    (tmp_path / 'release.json.sig').unlink()
    with pytest.raises(subprocess.CalledProcessError):
        host.candidate(tmp_path, 'v1.2.3')


def test_duplicate_fields_cannot_change_signed_or_hook_meaning():
    with pytest.raises(ValueError):
        host.parse(b'{"accepted":false,"accepted":true}')
    with pytest.raises(ValueError):
        host.parse(b'not-json')


def test_doctor_requires_complete_pass():
    names = 'docker docker_space compose journal site release project inputs no_pull launch container hash devices mounts ports old_image candidate data policy space'
    checks = {name: {'status': 'ok'} for name in names.split()}
    report = {'schema': 1, 'status': 'ok', 'checks': checks}
    host.accept(report)
    for key, value in [('space', 'fail'), ('hash', 'warn'), ('journal', 'unknown')]:
        with pytest.raises(ValueError):
            host.accept(report | {'checks': checks | {key: {'status': value}}})
    del checks['release']
    with pytest.raises(ValueError):
        host.accept(report)


class FakeSite:
    def __init__(self):
        self.meta = release()
        self.gate = threading.Event()
        self.gate.set()
        self.calls = []
        self.outcome = 'live'

    def observe(self, current):
        return current | {'healthy': True}

    def candidate(self, current):
        return self.meta

    def run_update(self, job, current, stage):
        self.calls.append(job['id'])
        self.gate.wait(3)
        stage('doctor')
        if self.outcome == 'blocked':
            raise ValueError('private detail')
        stage('apply')
        if self.outcome == 'interrupted':
            raise RuntimeError('private detail')
        stage('promote')
        return self.outcome


@pytest.fixture
def manager(tmp_path):
    host.initialize(tmp_path, 'v1.2.3', OLD)
    return host.Manager(tmp_path, FakeSite())


def test_orphan_state_blocks_startup(manager, tmp_path):
    (tmp_path / 'abandoned').mkdir()
    with pytest.raises(ValueError):
        host.Manager(tmp_path, manager.site)


def test_replay_conflict_restart(manager, tmp_path):
    manager.site.gate.clear()
    ticket = manager.status()['ticket']
    other = manager.status()['ticket']
    task = manager.submit(ticket)
    assert manager.submit(ticket) == task
    with pytest.raises(host.Conflict):
        manager.submit(other)
    assert not manager.status().get('ticket')
    manager.site.gate.set()
    manager.worker.join(5)
    assert manager.site.calls == [task]
    restarted = host.Manager(tmp_path, manager.site)
    assert restarted.submit(ticket) == task
    assert restarted.status()['current']['id'] == NEW
    assert restarted.status()['job']['stage'] == 'live'
    assert not restarted.status().get('ticket')


def test_ticket_bound_to_session_and_expiry(manager, monkeypatch):
    ticket = manager.status('one')['ticket']
    with pytest.raises(host.Conflict):
        manager.submit(ticket, 'two')
    ticket = manager.status('two')['ticket']
    monkeypatch.setattr(host.time, 'monotonic', lambda: float('inf'))
    with pytest.raises(host.Conflict):
        manager.submit(ticket, 'two')
    assert not manager.site.calls


def test_candidate_change_and_ticket_forgery(manager):
    ticket = manager.status()['ticket']
    manager.site.meta['manifest'] = NEW
    for value in [ticket, secrets.token_hex(32)]:
        with pytest.raises(host.Conflict):
            manager.submit(value)
    assert not manager.site.calls


@pytest.mark.parametrize('outcome,expected', [('interrupted', 'manual'), ('blocked', 'blocked'), ('restored', 'restored')])
def test_failure_boundary(manager, outcome, expected):
    manager.site.outcome = outcome
    manager.submit(manager.status()['ticket'])
    manager.worker.join(5)
    status = manager.status()
    assert status['job']['stage'] == expected
    assert status['current']['id'] == OLD
    assert 'private detail' not in json.dumps(status)
    assert bool(status.get('ticket')) == (expected != 'manual')


def test_abandoned_job_never_restarted(manager, tmp_path):
    manager.site.gate.clear()
    manager.submit(manager.status()['ticket'])
    try:
        after = host.Manager(tmp_path, FakeSite()).status()
        assert not after.get('ticket') and after['job']['stage'] == 'manual'
    finally:
        manager.site.gate.set()
        manager.worker.join(5)


@pytest.mark.parametrize('journal', ['released', 'restoring', 'unknown', 'restored'])
def test_cutover_failure_does_not_repeat_rollback(journal):
    tx = Mock()
    tx.journal = {'stage': 'ready'}

    def fail():
        tx.journal['stage'] = journal
        raise RuntimeError()

    tx.promote.side_effect = fail
    if journal == 'restored':
        assert host.switch(tx, lambda _: None) == 'restored'
    else:
        with pytest.raises(RuntimeError):
            host.switch(tx, lambda _: None)
    tx.rollback.assert_not_called()


def test_manual_reconciliation_requires_closed_journal_and_host_evidence(manager, tmp_path):
    manager.site.outcome = 'interrupted'
    task = manager.submit(manager.status()['ticket'])
    manager.worker.join(5)
    manager.site.reconcile = Mock(side_effect=ValueError('pending'))
    with pytest.raises(ValueError):
        manager.reconcile(task)
    assert not manager.status().get('ticket')
    manager.site.reconcile = Mock(return_value='restored')
    with pytest.raises(ValueError):
        manager.reconcile('different')
    manager.reconcile(task)
    assert host.Manager(tmp_path, manager.site).status()['job']['stage'] == 'restored'


def test_site_pipeline_passes_only_pinned_local_archive_and_checks_doctor(tmp_path, monkeypatch):
    from contextlib import nullcontext
    site = host.Site.__new__(host.Site)
    site.config = tmp_path
    site.state = tmp_path
    site.project = Mock(files=[tmp_path / 'compose'])
    site.observe = Mock()
    site.project_for = Mock(return_value=Mock(cfg={'project': 'sample'}))
    site.candidate = Mock(return_value=release() | {'pin': 'd' * 64})
    site.finish = Mock()
    job = {'meta': site.candidate(), 'id': 'task'}
    site.docker = Mock()
    monkeypatch.setattr(host, 'exclusive', lambda _: nullcontext())
    invoke = Mock(side_effect=[b'', b'{"schema":1,"status":"ok","checks":{}}'])
    monkeypatch.setattr(host, 'invoke', invoke)
    phases = []
    with pytest.raises(ValueError):
        site.run_update(job, {}, phases.append)
    assert phases == ['doctor'] and not site.finish.called
    prepare = invoke.call_args_list[0].args
    assert prepare == ('prepare', '--release', tmp_path / 'release.json', '--key', tmp_path / 'release.pem',
                       '--pin', 'd' * 64, '--file', tmp_path / 'image.tar.gz')
    assert invoke.call_args_list[1].args[:2] == ('doctor', '--json')


def test_signed_success_persists_next_compose_override(tmp_path, signed, monkeypatch):
    from contextlib import nullcontext
    config = tmp_path
    state = tmp_path / 'state'
    state.mkdir()
    host.initialize(state, 'v1.2.3', OLD)
    site = host.Site.__new__(host.Site)
    site.state = state
    site.config = config
    site.docker = Mock()
    site.cfg = {'files': [str(tmp_path / 'compose')]}
    site.project = Mock(files=[tmp_path / 'compose'])
    site.observe = Mock(return_value={'version': 'v1.2.3', 'id': OLD, 'healthy': True})
    site.project_for = Mock(return_value=Mock(cfg=site.cfg))
    site.finish = Mock()
    monkeypatch.setattr(host, 'exclusive', lambda _: nullcontext())
    report = {'schema': 1, 'status': 'ok', 'checks': {key: {'status': 'ok'} for key in host.CHECKS}}
    monkeypatch.setattr(host, 'invoke', Mock(side_effect=[b'', json.dumps(report).encode()]))
    tx = Mock(journal={})
    tx.apply.side_effect = lambda: tx.journal.update(stage='ready')
    tx.promote.side_effect = lambda: tx.journal.update(stage='live')
    monkeypatch.setattr(host, 'Transaction', Mock(return_value=tx))
    manager = host.Manager(state, site)
    ticket = manager.status('admin')['ticket']
    task = manager.submit(ticket, 'admin')
    manager.worker.join(5)
    site.finish.assert_called_once_with(tx, 'live')
    assert manager.status()['job']['stage'] == 'live'
    ledger = json.loads((state / 'ledger.json').read_bytes())
    assert ledger['current'] == {'version': 'v1.2.4', 'id': NEW,
                                 'override': str(state / task / 'cutover' / 'live.json')}
    assert ticket not in json.dumps(ledger)
    approved = json.loads((state / task / 'site.json').read_bytes())
    assert approved['files'] == site.cfg['files']
    assert approved['image'] == 'javsp-local:v1.2.4-' + 'a' * 40


def test_fixed_tool_invocation(tmp_path, monkeypatch):
    run = Mock(return_value=Mock(stdout=b'{}'))
    monkeypatch.setattr(host.subprocess, 'run', run)
    host.invoke('doctor', '--json', '--site', tmp_path / 'site.json')
    cmd = run.call_args.args[0]
    assert Path(cmd[2]).name == 'fnos-upgrade'
    assert cmd[3:] == ['doctor', '--json', '--site', str(tmp_path / 'site.json')]
    assert run.call_args.kwargs['check'] and not run.call_args.kwargs.get('shell')


def test_finish_hook_failure_never_success():
    tx = Mock()
    tx.journal = {'stage': 'live', 'new': NEW}
    tx.record.read_bytes.return_value = json.dumps(tx.journal).encode()
    tx.healthy_current.return_value = {'Image': NEW, 'Id': 'current',
                                       'Config': {'Labels': {'com.docker.compose.config-hash': 'hash'}}}
    tx.compose.return_value = b'hash'
    tx.service = 'web'
    tx.rendered.return_value = {'services': {'web': {}}}
    from unittest.mock import patch
    with patch.object(host, 'ports', return_value=True), patch.object(host.subprocess, 'run') as run:
        run.return_value.stdout = b'{"accepted":true,"override_persisted":true,"external_resumed":false}'
        with pytest.raises(ValueError, match='finish'):
            host.Site.finish(Mock(), tx, 'live')
    tx.rollback.assert_not_called()
