import hashlib
import json
import runpy
import subprocess
import sys
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

scripts = Path(__file__).parents[1] / 'scripts'
sys.path.insert(0, str(scripts))
api = runpy.run_path(str(scripts / 'fnos-upgrade'))['main'].__globals__
OLD, NEW = ['sha256:' + c * 64 for c in 'ab']
REV = 'c' * 40
CANARY = 'private-token-example'


@pytest.fixture
def host(tmp_path, monkeypatch, capsys):
    monkeypatch.delenv('JAVSP_RELEASE_PUBLIC_KEY', raising=False)
    monkeypatch.delenv('DOCKER_HOST', raising=False)
    monkeypatch.setattr(sys, 'platform', 'linux')
    data = tmp_path / CANARY
    data.mkdir()
    (data / 'tasks.db').write_bytes(b'SQLite format 3\0')
    policy = data / 'ffmpeg-settings.json'
    policy.write_text(json.dumps({'mode': 'none', 'extra': CANARY}))
    state = tmp_path / 'state'
    site = tmp_path / 'site'
    cfg: dict = {'project': 'demo', 'service': 'web', 'files': [str(tmp_path / 'compose')],
                 'env_files': [str(tmp_path / 'env')], 'hook': str(tmp_path / 'hook'), 'data': str(data),
                 'devices': [], 'require_hardware': False, 'mounts': {'/app/data': [str(data), True]},
                 'image': 'javsp-local:v1-' + REV, 'id': NEW}
    for path in [*cfg['files'], *cfg['env_files'], cfg['hook']]:
        Path(path).touch(mode=0o700)
    release = tmp_path / 'release.json'
    release.write_text(json.dumps({'schema': 1, 'version': 'v1', 'revision': REV, 'platform': 'linux/amd64',
                                   'index': NEW, 'manifest': NEW, 'config': NEW}))
    pin = hashlib.sha256(release.read_bytes()).hexdigest()
    container = {'Image': OLD, 'Config': {'Env': ['JAVSP_WEB_DATA_DIR=/app/data', 'PASSWORD=' + CANARY],
                 'Labels': {'com.docker.compose.config-hash': 'match'}},
                 'State': {'Running': True, 'Health': {'Status': 'healthy'}},
                 'Mounts': [{'Type': 'bind', 'Destination': '/app/data', 'Source': str(data), 'RW': True}],
                 'HostConfig': {'Privileged': False, 'Devices': []},
                 'NetworkSettings': {'Ports': {'8090/tcp': [{'HostPort': '8090', 'HostIp': '127.0.0.1'}]}}}
    calls = []
    def docker(*args, **kw):
        calls.append(args)
        if args[0] in missing:
            raise FileNotFoundError(CANARY)
        if args[0] == 'context':
            return b'unix:///local'
        if args[0] == 'version':
            return b'26.1.0'
        if args[0] == 'info':
            return str(tmp_path).encode()
        if args[0] == 'compose':
            if 'version' in args:
                return b'v2.29.0'
            if '--help' in args:
                return b'--pull never --no-build --no-deps'
            if 'ps' in args:
                return b'cid'
            if '--hash' in args:
                return b'web match'
            if 'config' in args:
                return b'{"services":{"web":{"image":"old","ports":[{"target":8090,"published":"8090"}]}}}'
        if args[:2] == ('container', 'inspect'):
            return json.dumps([container]).encode()
        if args[:2] == ('image', 'inspect'):
            if args[-1].startswith('javsp-rollback:') or args[-1] in missing:
                return None
            return json.dumps([{'Id': OLD if args[-1] == OLD else NEW, 'Os': 'linux', 'Architecture': 'amd64',
                     'Config': {'Labels': {'org.opencontainers.image.revision': REV,
                                           'io.javsp.upgrade-maintenance': '1'}}}]).encode()
        pytest.fail('unexpected docker operation')
    missing = set()
    monkeypatch.setitem(api, 'docker', docker)
    monkeypatch.setattr('os.access', lambda *args: True)
    monkeypatch.setattr('shutil.disk_usage', lambda _: SimpleNamespace(free=2**40))
    monkeypatch.setattr('socket.getaddrinfo', lambda *a, **kw: pytest.fail('unexpected DNS'))
    monkeypatch.setattr('urllib.request.OpenerDirector.open', lambda *a, **kw: pytest.fail('unexpected HTTP'))
    monkeypatch.setattr('subprocess.run', lambda *a, **kw: pytest.fail('unexpected subprocess'))
    def run(*extra, code=0, partial=False, human=False):
        site.write_text(json.dumps(cfg))
        args = [] if partial else ['--site', str(site), '--state', str(state), '--release', str(release), '--pin', pin]
        monkeypatch.setattr(sys, 'argv', ['fnos-upgrade', 'doctor', *args, *extra] + ([] if human else ['--json']))
        with pytest.raises(SystemExit) as result:
            api['main']()
        output = capsys.readouterr()
        assert result.value.code == code
        assert CANARY not in output.out + output.err and str(tmp_path) not in output.out + output.err
        assert OLD not in output.out and REV not in output.out
        if human or code == 2:
            return output.out
        assert not output.err
        report = json.loads(output.out)
        assert report['schema'] == 1
        return {k: v['status'] for k, v in report['checks'].items()}
    return SimpleNamespace(**locals())


def test_read_only_success(host):
    checks = host.run()
    for key in ('docker', 'compose', 'container', 'old_image', 'candidate', 'mounts', 'devices', 'ports',
                'data', 'policy', 'space', 'journal', 'release'):
        assert checks[key] == 'ok'
    assert '预检' in host.run(human=True)
    assert not host.state.exists()
    assert all('up' not in args or '--help' in args for args in host.calls)


@pytest.mark.parametrize('cmd,key', [('context', 'docker'), ('compose', 'compose'), (OLD, 'old_image'),
                                    ('javsp-local:v1-' + REV, 'candidate')])
def test_missing(host, cmd, key):
    host.missing.add(cmd)
    assert host.run(code=1)[key] == 'fail'


def test_drift_and_missing_device(host):
    host.container['Mounts'][0]['RW'] = False
    host.container['NetworkSettings']['Ports']['8090/tcp'][0]['HostPort'] = '8080'
    host.cfg['devices'] = [[str(host.data / 'missing'), '/dev/test', 'rwm']]
    host.container['HostConfig']['Devices'] = [{'PathOnHost': host.cfg['devices'][0][0], 'PathInContainer': '/dev/test', 'CgroupPermissions': 'rwm'}]
    checks = host.run(code=1)
    assert checks['devices'] == checks['mounts'] == checks['ports'] == 'fail'


@pytest.mark.parametrize('raw', ['{', '{"schema":true,"mode":"none"}', '{"mode":"bad"}'])
def test_policy_and_permissions(host, raw, monkeypatch):
    host.policy.write_text(raw)
    monkeypatch.setattr('os.access', lambda p, mode: p != host.data)
    assert host.run(code=1)['data'] == 'fail'
    monkeypatch.setattr('os.access', lambda *args: True)
    assert host.run(code=1)['policy'] == 'fail'
    assert host.policy.read_text() == raw


def test_space_and_journal(host, monkeypatch):
    host.state.mkdir()
    record = host.state / 'journal.json'
    record.write_text('{"stage":"released"}')
    monkeypatch.setattr('shutil.disk_usage', lambda _: SimpleNamespace(free=0))
    checks = host.run(code=1)
    assert checks['space'] == checks['journal'] == 'fail'
    assert record.read_text() == '{"stage":"released"}'


def test_bad_release_and_signature(host, monkeypatch):
    assert host.run('--pin', '0'*64, code=1)['release'] == 'fail'
    host.release.with_name('release.json.sig').write_bytes(b'bad')
    verify = Mock(side_effect=subprocess.CalledProcessError(1, CANARY))
    monkeypatch.setattr('subprocess.run', verify)
    assert host.run('--key', CANARY, code=1)['release'] == 'fail'
    verify.assert_called_once()
    host.release.write_bytes(b'{}')
    assert host.run('--pin', hashlib.sha256(b'{}').hexdigest(), code=1)['release'] == 'fail'


def test_partial_and_bounded_network(host, monkeypatch):
    get = Mock(side_effect=TimeoutError('https://example.invalid/?token=' + CANARY))
    monkeypatch.setattr('urllib.request.OpenerDirector.open', get)
    checks = host.run('--project', 'demo', '--service', 'web', '-f', host.cfg['files'][0],
                      '--env-file', host.cfg['env_files'][0], '--data', str(host.data),
                      '--check-sources', '--connect', '3', partial=True)
    assert checks['source_1'] == 'warn' and checks['release'] == 'unknown'
    assert get.call_count == 2
    assert checks['container'] == 'ok'
    assert any('--env-file' in args for args in host.calls)
    assert get.call_args.kwargs['timeout'] == 3
    host.run('--connect', '0', code=2)


def test_release_only_checks_local_tag(host):
    checks = host.run('--release', str(host.release), '--pin', host.pin, partial=True)
    assert checks['candidate'] == 'ok' and checks['old_image'] == 'unknown'


def test_policy_conflict_and_unauthorized_site(host):
    host.cfg.update(require_hardware=True, backend='vaapi', device='/dev/dri/renderD128')
    del host.cfg['mounts']
    checks = host.run(code=1)
    assert checks['mounts'] == checks['policy'] == 'fail'


def test_docker_remote_no_daemon_calls(host, monkeypatch):
    monkeypatch.setenv('DOCKER_HOST', 'tcp://' + CANARY)
    checks = host.run(code=1)
    assert checks['docker'] == 'fail' and checks['candidate'] == 'unknown'
    assert not any(args[0] in ('image', 'container', 'version', 'info') for args in host.calls)


def test_invalid_arguments_never_echo_values(host):
    host.run('--connect', CANARY, code=2)
    host.run('--version', CANARY, partial=True, code=2)


def test_policy_fallback_and_journal_status(host):
    host.policy.unlink()
    host.container['Config']['Env'].append('JAVSP_FFMPEG_HWACCEL=off')
    host.state.mkdir()
    record = host.state / 'journal.json'
    record.write_text('{"stage":"restored"}')
    checks = host.run()
    assert checks['policy'] == 'ok' and checks['journal'] == 'warn'
    record.write_text(CANARY)
    assert host.run(code=1)['journal'] == 'fail'


def test_invalid_site_and_digest_redaction(host):
    host.cfg['require_hardware'] = 0
    assert host.run(code=1)['site'] == 'fail'
    host.cfg['require_hardware'] = False
    host.container['Image'] = CANARY
    assert host.run(code=1)['old_image'] == 'fail'


def test_insufficient_backup_without_daemon(host, monkeypatch):
    host.missing.add('context')
    monkeypatch.setattr('shutil.disk_usage', lambda _: SimpleNamespace(free=0))
    assert host.run(code=1)['space'] == 'fail'


def test_missing_hardware_alias_disabled(host):
    host.cfg.update(require_hardware=True, backend='vaapi', device='/dev/dri/renderD128')
    host.policy.write_text('{"mode":"off"}')
    assert host.run(code=1)['policy'] == 'fail'


def test_source_auth_is_not_pull_proof(host, monkeypatch):
    from email.message import Message
    from urllib.error import HTTPError
    probe = Mock(side_effect=HTTPError(CANARY, 401, CANARY, Message(), None))
    monkeypatch.setattr('urllib.request.OpenerDirector.open', probe)
    assert host.run('--check-sources')['source_1'] == 'warn'
    assert probe.call_args_list[0].args == ('https://ghcr.io/v2/',)
