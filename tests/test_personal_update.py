import hashlib
import http.client
import importlib
import io
import json
import secrets
import shutil
import sqlite3
import subprocess
import sys
import threading
import time
from http.server import HTTPServer
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

ROOT = Path(__file__).resolve().parents[1]
SCRIPTS = ROOT / 'scripts'
sys.path.insert(0, str(SCRIPTS))

release = importlib.import_module('personal_release')
discover = importlib.import_module('personal_discover')
hook = importlib.import_module('personal_hook')
server_mod = importlib.import_module('personal_server')
site_mod = importlib.import_module('personal_site')
host = importlib.import_module('update_host')
cut = importlib.import_module('fnos_cutover')

OLD = 'sha256:' + '1' * 64
NEW = 'sha256:' + '2' * 64
REV = 'a' * 40
BASE_VERSION = 'v1.2.3'
NEW_VERSION = 'v1.2.4'
REPO = 'cruz0407/javsp-web-fnos'


def digest_bytes(raw):
    return 'sha256:' + hashlib.sha256(raw).hexdigest()


def make_candidate(directory, *, version=NEW_VERSION, archive=b'archive-bytes', rev=REV,
                   config=NEW, private=None, signed=False, mutate=None, sums=True):
    directory = Path(directory)
    directory.mkdir(parents=True, exist_ok=True)
    meta = {
        'schema': 1, 'platform': 'linux/amd64', 'version': version, 'revision': rev,
        'index': 'sha256:' + '3' * 64, 'manifest': 'sha256:' + '4' * 64, 'config': config,
        'repository': 'ghcr.io/' + REPO, 'minimum_tool': 1, 'data_schema': 'candidate-copy',
        'rollback': 'before-release-only', 'size': len(archive), 'unpack': len(archive) * 2,
        'sha256': hashlib.sha256(archive).hexdigest(), 'file': f'javsp-{version}-amd64.tar.gz',
    }
    if mutate:
        meta.update(mutate)
    release_bytes = json.dumps(meta).encode()
    (directory / 'release.json').write_bytes(release_bytes)
    (directory / 'image.tar.gz').write_bytes(archive)
    if private is not None:
        subprocess.run(['openssl', 'dgst', '-sha256', '-sign', str(private), '-out',
                        str(directory / 'release.json.sig'), str(directory / 'release.json')],
                       check=True, capture_output=True)
    if sums:
        (directory / 'SHA256SUMS').write_text(
            f'{hashlib.sha256(release_bytes).hexdigest()}  release.json\n'
            f'{meta["sha256"]}  {meta["file"]}\n', encoding='ascii')
    return meta


@pytest.fixture
def signing(tmp_path):
    if shutil.which('openssl') is None:
        pytest.skip('openssl unavailable')
    private = tmp_path / 'private.pem'
    public = tmp_path / 'release.pem'
    subprocess.run(['openssl', 'genrsa', '-out', private, '2048'], check=True, capture_output=True)
    subprocess.run(['openssl', 'rsa', '-in', private, '-pubout', '-out', public], check=True, capture_output=True)
    return private, public


# --- fixed release validation -------------------------------------------------

def test_candidate_validation_hashes_sums_version_and_signature(tmp_path, signing):
    private, public = signing
    folder = tmp_path / 'candidate'
    make_candidate(folder, private=private, signed=True)
    validated, extra = release.validate_candidate(folder, BASE_VERSION, public)
    assert validated['version'] == NEW_VERSION and validated['config'] == NEW
    assert validated['pin'] == hashlib.sha256((folder / 'release.json').read_bytes()).hexdigest()
    assert extra['signature'] == 'verified'

    unsigned = tmp_path / 'unsigned'
    make_candidate(unsigned)
    validated, extra = release.validate_candidate(unsigned, BASE_VERSION, None)
    assert extra['signature'] == 'not-configured'
    with pytest.raises(release.CandidateError) as error:
        release.validate_candidate(unsigned, BASE_VERSION, public)
    assert error.value.code == 'missing-signature'

    tampered = tmp_path / 'tampered'
    make_candidate(tampered, private=private)
    (tampered / 'image.tar.gz').write_bytes(b'changed')
    with pytest.raises(release.CandidateError) as error:
        release.validate_candidate(tampered, BASE_VERSION, public)
    assert error.value.code in ('archive-mismatch', 'bad-signature')

    wrong_sum = tmp_path / 'wrong_sum'
    make_candidate(wrong_sum)
    (wrong_sum / 'SHA256SUMS').write_text('0' * 64 + '  release.json\n', encoding='ascii')
    with pytest.raises(release.CandidateError) as error:
        release.validate_candidate(wrong_sum, BASE_VERSION)
    assert error.value.code == 'sums-mismatch'

    for mutate, code in [
        ({'version': BASE_VERSION, 'file': f'javsp-{BASE_VERSION}-amd64.tar.gz'}, 'version-not-newer'),
        ({'version': 'latest'}, 'invalid-metadata'),
        ({'platform': 'linux/arm64'}, 'invalid-metadata'),
        ({'repository': 'ghcr.io/other/repo'}, 'invalid-metadata'),
        ({'file': 'javsp-latest-amd64.tar.gz'}, 'invalid-metadata'),
        ({'rollback': 'always'}, 'invalid-metadata'),
    ]:
        bad = tmp_path / ('bad-' + code + '-' + str(len(code)) + str(secrets.token_hex(2)))
        make_candidate(bad, mutate=mutate)
        with pytest.raises(release.CandidateError) as error:
            release.validate_candidate(bad, BASE_VERSION)
        assert error.value.code == code

    bad_sig = tmp_path / 'bad_sig'
    make_candidate(bad_sig, private=private)
    (bad_sig / 'release.json.sig').write_bytes(b'bad signature')
    with pytest.raises(release.CandidateError) as error:
        release.validate_candidate(bad_sig, BASE_VERSION, public)
    assert error.value.code == 'bad-signature'


def test_active_candidate_checks_floor_key_and_tamper(tmp_path, signing):
    private, public = signing
    active = tmp_path / 'active'
    make_candidate(active, private=private)
    validated, extra = release.validate_candidate(active, BASE_VERSION, public)
    release.write_approved(active, validated, extra)
    loaded = release.load_active(active, BASE_VERSION, public)
    assert loaded == validated and loaded['pin'] == validated['pin']
    with pytest.raises(release.CandidateError) as error:
        release.load_active(active, NEW_VERSION, public)
    assert error.value.code == 'version-not-newer'
    with pytest.raises(release.CandidateError) as error:
        release.load_active(tmp_path / 'missing', BASE_VERSION)
    assert error.value.code == 'no-candidate'
    (active / 'release.json').write_bytes((active / 'release.json').read_bytes() + b' ')
    with pytest.raises(release.CandidateError) as error:
        release.load_active(active, BASE_VERSION, public)
    assert error.value.code == 'candidate-invalid'

    unsigned = tmp_path / 'unsigned'
    make_candidate(unsigned, private=private)
    validated, extra = release.validate_candidate(unsigned, BASE_VERSION, None)
    release.write_approved(unsigned, validated, extra)
    with pytest.raises(release.CandidateError) as error:
        release.load_active(unsigned, BASE_VERSION, public)
    assert error.value.code == 'signature-required'


class Reply(io.BytesIO):
    def __enter__(self):
        return self

    def __exit__(self, *args):
        return None


def fake_opener(routes):
    def open_request(request, timeout=30):
        url = getattr(request, 'full_url', request)
        if url not in routes:
            raise OSError('offline')
        return Reply(routes[url])
    return open_request


def test_online_release_listing_and_fetch_never_use_latest(tmp_path):
    api_url = release.API + '?per_page=20'
    listing = json.dumps([
        {'tag_name': 'v1.2.5', 'draft': False, 'prerelease': False},
        {'tag_name': 'v1.2.4', 'draft': False, 'prerelease': False},
        {'tag_name': 'v1.2.3', 'draft': False, 'prerelease': False},
        {'tag_name': 'v1.2.6', 'draft': False, 'prerelease': True},
        {'tag_name': 'v1.2.7', 'draft': True, 'prerelease': False},
        {'tag_name': 'latest', 'draft': False, 'prerelease': False},
    ]).encode()
    assert release.online_releases(BASE_VERSION, opener=fake_opener({api_url: listing})) == ['v1.2.5', 'v1.2.4']
    with pytest.raises(release.CandidateError) as error:
        release.online_releases(BASE_VERSION, opener=fake_opener({}))
    assert error.value.code == 'network-failed'

    archive = b'archive-bytes'
    make_candidate(tmp_path / 'seed', archive=archive)
    release_bytes = (tmp_path / 'seed' / 'release.json').read_bytes()
    sums_bytes = (tmp_path / 'seed' / 'SHA256SUMS').read_bytes()
    version = NEW_VERSION
    name = f'javsp-{version}-amd64.tar.gz'
    downloads = {
        'release.json': release_bytes, 'SHA256SUMS': sums_bytes, name: archive,
    }
    tag_url = release.API + '/tags/' + version
    assets = [{'name': key, 'browser_download_url': release.DOWNLOAD + version + '/' + key}
              for key in downloads]
    routes = {tag_url: json.dumps({'tag_name': version, 'draft': False, 'prerelease': False,
                                    'assets': assets}).encode()}
    for key, raw in downloads.items():
        routes[release.DOWNLOAD + version + '/' + key] = raw

    def fake_resume(url, target, size, checksum):
        assert url == release.DOWNLOAD + version + '/' + name
        assert size == len(archive) and checksum == hashlib.sha256(archive).hexdigest()
        target.write_bytes(archive)
        return target

    staging = tmp_path / 'staging'
    staging.mkdir()
    validated, extra = release.fetch_official(version, staging, BASE_VERSION, None,
                                               opener=fake_opener(routes), resume_fn=fake_resume)
    assert validated['version'] == version and extra['signature'] == 'not-configured'
    assert (staging / 'image.tar.gz').read_bytes() == archive

    for bad_version in ('latest', 'v1.2.3', 'v1.2.4-rc1', '../x'):
        with pytest.raises(release.CandidateError) as error:
            release.fetch_official(bad_version, staging, BASE_VERSION, None,
                                   opener=fake_opener(routes), resume_fn=fake_resume)
        assert error.value.code in ('invalid-version', 'version-not-newer')
    tag_data = json.loads(routes[tag_url])
    wrong_tag = json.loads(json.dumps(tag_data))
    for asset in wrong_tag['assets']:
        if asset['name'] == 'release.json':
            asset['browser_download_url'] = 'https://evil.invalid/release.json'
    wrong_url = {tag_url: json.dumps(wrong_tag).encode()}
    with pytest.raises(release.CandidateError) as error:
        release.fetch_official(version, staging, BASE_VERSION, None,
                               opener=fake_opener(wrong_url), resume_fn=fake_resume)
    assert error.value.code == 'not-official-release'
    draft = json.loads(json.dumps(tag_data))
    draft['draft'] = True
    with pytest.raises(release.CandidateError) as error:
        release.fetch_official(version, staging, BASE_VERSION, None,
                               opener=fake_opener({tag_url: json.dumps(draft).encode()}),
                               resume_fn=fake_resume)
    assert error.value.code == 'not-official-release'

    missing_sig_routes = {tag_url: json.dumps(tag_data).encode()}
    with pytest.raises(release.CandidateError) as error:
        release.fetch_official(version, staging, BASE_VERSION, tmp_path / 'missing.pem',
                               opener=fake_opener(missing_sig_routes), resume_fn=fake_resume)
    assert error.value.code in ('missing-file', 'invalid-key')


# --- discovery ----------------------------------------------------------------

def discovery_setup(tmp_path, monkeypatch):
    root = tmp_path.resolve()
    data = root / 'data'
    data.mkdir()
    (data / 'tasks.db').write_bytes(b'SQLite format 3\0' + b'\0' * 100)
    media = root / 'media'
    media.mkdir()
    compose = root / 'compose.yml'
    compose.write_text('services: {}\n')
    env_file = root / 'env.txt'
    env_file.write_text('A=1\n')
    hook_file = root / 'hook.py'
    hook_file.write_text('#!/usr/bin/python3\n')
    hook_file.chmod(0o755)
    monkeypatch.setattr(discover, '_access', lambda path, mode: True)
    device_path = str(root / 'renderD128')

    container = {
        'Id': 'cid', 'Name': '/javsp-web-fnos', 'Image': OLD,
        'Config': {'Image': 'ghcr.io/' + REPO + ':latest',
                   'Env': ['JAVSP_WEB_DATA_DIR=/app/data'],
                   'Labels': {'com.docker.compose.project': 'demo', 'com.docker.compose.service': 'web',
                              'com.docker.compose.project.config_files': str(compose),
                              'com.docker.compose.project.environment_file': str(env_file),
                              'com.docker.compose.project.working_dir': str(root),
                              'com.docker.compose.config-hash': 'match'}},
        'State': {'Running': True, 'Health': {'Status': 'healthy'}},
        'Mounts': [{'Type': 'bind', 'Destination': '/app/data', 'Source': str(data), 'RW': True},
                   {'Type': 'bind', 'Destination': '/video', 'Source': str(media), 'RW': True}],
        'HostConfig': {'Privileged': False,
                       'Devices': [{'PathOnHost': device_path,
                                    'PathInContainer': '/dev/dri/renderD128',
                                    'CgroupPermissions': 'rwm'}]},
        'NetworkSettings': {'Ports': {'8090/tcp': [{'HostPort': '8090', 'HostIp': '127.0.0.1'}]}},
    }
    image = {'Id': OLD, 'Os': 'linux', 'Architecture': 'amd64',
             'RepoTags': ['ghcr.io/' + REPO + ':latest'], 'RepoDigests': [],
             'Config': {'Labels': {'org.opencontainers.image.version': '1.1.43',
                                   'org.opencontainers.image.revision': 'c' * 40}}}

    def fake_docker(*args, **kwargs):
        if args[:1] == ('ps',):
            return b'cid\n'
        if args[:2] == ('container', 'inspect'):
            return json.dumps([container]).encode()
        if args[:2] == ('image', 'inspect'):
            return json.dumps([image]).encode()
        if args[:1] == ('compose',):
            if '--hash' in args:
                return b'web match'
            return json.dumps({'services': {'web': {'image': 'old',
                                                    'ports': [{'target': 8090, 'published': '8090'}]}}}).encode()
        if args[:1] == ('exec',):
            return b'1.1.43\n'
        raise AssertionError(args)
    return SimpleNamespace(root=root, data=data, media=media, compose=compose, env_file=env_file,
                           hook=hook_file, container=container, image=image, docker=fake_docker,
                           device_path=device_path)


def test_discovery_identifies_unique_site_without_privilege(tmp_path, monkeypatch):
    setup = discovery_setup(tmp_path, monkeypatch)
    cfg, baseline = discover.discover(setup.docker, hook=setup.hook, device_ok=lambda p: True,
                                      reserved=[setup.root / 'opt'])
    assert cfg['project'] == 'demo' and cfg['service'] == 'web'
    assert cfg['files'] == [str(setup.compose)] and cfg['env_files'] == [str(setup.env_file)]
    assert cfg['data'] == str(setup.data) and cfg['personal'] is True
    assert cfg['mounts'] == {'/app/data': [str(setup.data), True], '/video': [str(setup.media), True]}
    assert cfg['devices'] == [[setup.device_path, '/dev/dri/renderD128', 'rwm']]
    assert cfg['require_hardware'] is False
    assert baseline == {'version': 'v1.1.43', 'id': OLD, 'revision': 'c' * 40}


def test_discovery_rejects_multiple_candidates_privileged_and_bad_mounts(tmp_path, monkeypatch):
    setup = discovery_setup(tmp_path, monkeypatch)
    def two(*args, **kwargs):
        if args[:1] == ('ps',):
            return b'cid\ncid2\n'
        return setup.docker(*args, **kwargs)
    with pytest.raises(discover.DiscoveryError) as error:
        discover.discover(two, hook=setup.hook, device_ok=lambda p: True)
    assert error.value.code == 'multiple-javsp-containers'

    setup.container['HostConfig']['Privileged'] = True
    with pytest.raises(discover.DiscoveryError) as error:
        discover.discover(setup.docker, hook=setup.hook, device_ok=lambda p: True)
    assert error.value.code == 'privileged-container'
    setup.container['HostConfig']['Privileged'] = False

    setup.container['Mounts'].append({'Type': 'volume', 'Destination': '/extra', 'Source': 'vol', 'RW': True})
    with pytest.raises(discover.DiscoveryError) as error:
        discover.discover(setup.docker, hook=setup.hook, device_ok=lambda p: True)
    assert error.value.code == 'unsupported-mount'
    setup.container['Mounts'].pop()

    setup.container['Config']['Labels'].pop('com.docker.compose.project.config_files')
    with pytest.raises(discover.DiscoveryError) as error:
        discover.discover(setup.docker, hook=setup.hook, device_ok=lambda p: True)
    assert error.value.code == 'compose-labels-missing'


def test_discovery_rejects_missing_ports_devices_and_drift(tmp_path, monkeypatch):
    setup = discovery_setup(tmp_path, monkeypatch)
    setup.container['NetworkSettings']['Ports'] = {'8090/tcp': [{'HostPort': '8080', 'HostIp': '127.0.0.1'}]}
    with pytest.raises(discover.DiscoveryError) as error:
        discover.discover(setup.docker, hook=setup.hook, device_ok=lambda p: True)
    assert error.value.code == 'port-mismatch'
    setup.container['NetworkSettings']['Ports'] = {'8090/tcp': [{'HostPort': '8090', 'HostIp': '127.0.0.1'}]}

    with pytest.raises(discover.DiscoveryError) as error:
        discover.discover(setup.docker, hook=setup.hook, device_ok=lambda p: False)
    assert error.value.code == 'unsupported-device'

    setup.container['Config']['Labels']['com.docker.compose.config-hash'] = 'other'
    with pytest.raises(discover.DiscoveryError) as error:
        discover.discover(setup.docker, hook=setup.hook, device_ok=lambda p: True)
    assert error.value.code == 'compose-drift'


def test_manual_site_must_match_running_container(tmp_path, monkeypatch):
    setup = discovery_setup(tmp_path, monkeypatch)
    manual = setup.root / 'manual.json'
    cfg = {
        'project': 'demo', 'service': 'web', 'files': [str(setup.compose)],
        'env_files': [str(setup.env_file)], 'data': str(setup.data), 'hook': '/ignored/hook',
        'mounts': {'/app/data': [str(setup.data), True], '/video': [str(setup.media), True]},
        'devices': [[setup.device_path, '/dev/dri/renderD128', 'rwm']],
        'require_hardware': False, 'personal': True,
    }
    manual.write_text(json.dumps(cfg))
    def manual_docker(*args, **kwargs):
        if args[:1] == ('compose',) and 'ps' in args:
            return b'cid\n'
        return setup.docker(*args, **kwargs)
    got, baseline = discover.discover_from_site(manual, manual_docker, hook=setup.hook,
                                                device_ok=lambda p: True)
    assert got['hook'] == str(setup.hook) and got['personal'] is True
    assert baseline['id'] == OLD and baseline['version'] == 'v1.1.43'
    cfg['mounts']['/video'][1] = False
    manual.write_text(json.dumps(cfg))
    with pytest.raises(discover.DiscoveryError) as error:
        discover.discover_from_site(manual, manual_docker, hook=setup.hook, device_ok=lambda p: True)
    assert error.value.code == 'mount-mismatch'


# --- personal hook ------------------------------------------------------------

def hook_env(tmp_path, monkeypatch, tasks=('succeeded',)):
    root = tmp_path.resolve()
    data = root / 'data'
    data.mkdir()
    with sqlite3.connect(data / 'tasks.db') as db:
        db.execute('create table tasks(status text, payload text)')
        for status in tasks:
            db.execute('insert into tasks values(?, ?)', (status, '{}'))
        db.commit()
    media = root / 'media'
    media.mkdir()
    work = root / 'state' / 'job'
    cutover = work / 'cutover'
    cutover.mkdir(parents=True)
    site_file = work / 'site.json'
    tag = 'javsp-local:' + NEW_VERSION + '-' + REV
    cfg = {'personal': True, 'project': 'demo', 'service': 'web',
           'files': [str(root / 'compose.yml')], 'env_files': [], 'data': str(data),
           'hook': str(SCRIPTS / 'personal_hook.py'),
           'mounts': {'/app/data': [str(data), True], '/video': [str(media), True]},
           'devices': [], 'require_hardware': False, 'id': NEW, 'image': tag}
    site_file.write_text(json.dumps(cfg))
    container = {'Id': 'cid', 'Image': NEW,
                 'State': {'Running': True, 'Health': {'Status': 'healthy'}},
                 'Config': {'Labels': {'com.docker.compose.config-hash': 'match'},
                            'Env': ['JAVSP_WEB_DATA_DIR=/app/data']},
                 'Mounts': [{'Type': 'bind', 'Destination': '/app/data', 'Source': str(data), 'RW': True},
                            {'Type': 'bind', 'Destination': '/video', 'Source': str(media), 'RW': True}],
                 'HostConfig': {'Privileged': False, 'Devices': []},
                 'NetworkSettings': {'Ports': {'8090/tcp': [{'HostPort': '8090', 'HostIp': '127.0.0.1'}]}}}
    image = {'Id': NEW, 'Os': 'linux', 'Architecture': 'amd64',
             'Config': {'Labels': {'org.opencontainers.image.revision': REV,
                                   'io.javsp.upgrade-maintenance': '1'}}}
    probe = {'status': 'ok', 'version': NEW_VERSION.lstrip('v'), 'maintenance': '1', 'bridge': 'ok'}
    rendered = {'services': {'web': {'image': tag, 'ports': [{'target': 8090, 'published': '8090'}]}}}

    def fake_docker(*args, **kwargs):
        if args[:2] == ('container', 'inspect'):
            current = dict(container)
            if args[-1] == 'oldcid':
                current['Image'] = OLD
            return json.dumps([current]).encode()
        if args[:2] == ('image', 'inspect'):
            current = dict(image)
            if args[-1] == OLD:
                current['Id'] = OLD
                current['Config'] = {'Labels': {'org.opencontainers.image.revision': REV}}
            return json.dumps([current]).encode()
        if args[:1] == ('exec',) and 'python3' in args:
            return json.dumps(probe).encode()
        if args[:1] == ('compose',):
            return json.dumps(rendered).encode()
        if args[:1] == ('info',):
            return str(root).encode()
        raise AssertionError(args)

    monkeypatch.setattr(hook, 'docker', fake_docker)
    monkeypatch.setattr(hook, 'accessible', lambda *args: True)
    return SimpleNamespace(root=root, data=data, media=media, work=work, cutover=cutover,
                           site_file=site_file, cfg=cfg, container=container, image=image,
                           probe=probe, rendered=rendered, docker=fake_docker)


def test_hook_freeze_refuses_unfinished_tasks_and_snapshot_verifies_wal(tmp_path, monkeypatch):
    setup = hook_env(tmp_path, monkeypatch, tasks=('succeeded', 'queued'))
    result = hook._freeze(setup.cfg, setup.cutover, 'cid')
    assert result == {'ingress_closed': False, 'writers_idle': False,
                      'mounts_approved': True, 'space_ok': True}
    with sqlite3.connect(setup.data / 'tasks.db') as db:
        db.execute("update tasks set status='succeeded'")
        db.commit()
    result = hook._freeze(setup.cfg, setup.cutover, 'cid')
    assert all(result.values())

    with sqlite3.connect(setup.data / 'tasks.db') as db:
        db.execute('pragma journal_mode=wal')
        db.execute("insert into tasks values('succeeded','{}')")
        db.commit()
        snapshot = hook._snapshot(setup.cfg, setup.cutover)
        assert all(snapshot.values()), snapshot
    assert not (setup.cutover / '.verify-snapshot.db').exists()

    (setup.data / 'tasks.db').write_bytes(b'not sqlite')
    snapshot = hook._snapshot(setup.cfg, setup.cutover)
    assert snapshot['database'] is False and snapshot['restorable'] is False


def test_hook_verify_checks_health_version_revision_container_and_port(tmp_path, monkeypatch):
    setup = hook_env(tmp_path, monkeypatch)
    report = hook._verify(setup.cfg, setup.cutover, 'cid')
    assert all(report[k] is True for k in ('health', 'version', 'revision', 'container', 'port'))
    assert 'hardware' not in report

    setup.probe['version'] = '9.9.9'
    assert hook._verify(setup.cfg, setup.cutover, 'cid')['version'] is False
    setup.probe['version'] = NEW_VERSION.lstrip('v')
    setup.probe['maintenance'] = ''
    assert hook._verify(setup.cfg, setup.cutover, 'cid')['health'] is False
    setup.probe['maintenance'] = '1'
    setup.container['NetworkSettings']['Ports']['8090/tcp'][0]['HostPort'] = '8080'
    assert hook._verify(setup.cfg, setup.cutover, 'cid')['port'] is False
    setup.container['NetworkSettings']['Ports']['8090/tcp'][0]['HostPort'] = '8090'

    setup.cfg['require_hardware'] = True
    setup.cfg['backend'] = 'vaapi'
    setup.cfg['device'] = '/dev/dri/renderD128'
    assert hook._verify(setup.cfg, setup.cutover, 'cid')['hardware'] is False
    monkeypatch.setattr(hook, '_hardware_probe', lambda cid, cfg: {
        'ok': True, 'backend': 'vaapi', 'device': '/dev/dri/renderD128'})
    report = hook._verify(setup.cfg, setup.cutover, 'cid')
    assert report['hardware'] is True and report['backend'] == 'vaapi' and report['login'] is True


def test_cutover_personal_verify_keys_and_strict_mode_unchanged(tmp_path, monkeypatch):
    setup = hook_env(tmp_path, monkeypatch)
    site_file = setup.site_file
    tx = cut.Transaction(site_file, setup.cutover, Mock())
    report = {'health': True, 'version': True, 'revision': True, 'container': True, 'port': True}
    monkeypatch.setattr(cut.subprocess, 'run', lambda *a, **kw: SimpleNamespace(stdout=json.dumps(report).encode()))
    tx.hook('verify', 'cid')
    for key in report:
        report[key] = False
        with pytest.raises(ValueError):
            tx.hook('verify', 'cid')
        report[key] = True

    strict_site = setup.work / 'strict.json'
    cfg = dict(setup.cfg)
    cfg.pop('personal')
    strict_site.write_text(json.dumps(cfg))
    strict_state = setup.work / 'strict-state'
    strict_state.mkdir()
    tx2 = cut.Transaction(strict_site, strict_state, Mock())
    with pytest.raises(ValueError):
        tx2.hook('verify', 'cid')
    strict_report = {'login': True, 'library': True, 'presets': True, 'tasks': True, 'cold_policy': True}
    monkeypatch.setattr(cut.subprocess, 'run',
                        lambda *a, **kw: SimpleNamespace(stdout=json.dumps(strict_report).encode()))
    tx2.hook('verify', 'cid')


def test_hook_finish_and_journal_checks(tmp_path, monkeypatch):
    setup = hook_env(tmp_path, monkeypatch)
    setup.probe['maintenance'] = ''
    overrides = []
    for name in ('test', 'live', 'old', 'rendered'):
        path = setup.cutover / (name + '.json')
        path.write_text(json.dumps({'services': {'web': {'image': setup.cfg['image']}}}))
        overrides.append(cut.sha(path))
    (setup.cutover / 'journal.json').write_text(json.dumps({
        'stage': 'live', 'old': OLD, 'new': NEW, 'oldtag': 'javsp-rollback:' + OLD.split(':')[1],
        'overrides': overrides}))
    result = hook._finish(setup.cfg, setup.cutover, 'cid', 'finish-live')
    assert result == {'accepted': True, 'override_persisted': True, 'external_resumed': True}
    (setup.cutover / 'live.json').unlink()
    result = hook._finish(setup.cfg, setup.cutover, 'cid', 'finish-live')
    assert result['override_persisted'] is False
    (setup.cutover / 'journal.json').write_text(json.dumps({'stage': 'released', 'old': OLD, 'new': NEW}))
    assert hook.main(['finish-live', str(setup.cutover), 'cid']) == 1


def test_personal_site_status_reasons_and_check_ready(tmp_path, monkeypatch):
    site = site_mod.PersonalSite.__new__(site_mod.PersonalSite)
    site.project = SimpleNamespace(data=tmp_path)
    site.state = tmp_path
    site.docker = Mock()
    site.cfg = {}
    with sqlite3.connect(tmp_path / 'tasks.db') as db:
        db.execute('create table tasks(status text, payload text)')
        db.execute("insert into tasks values('queued','{}')")
        db.commit()
    assert site.check_ready({'version': BASE_VERSION, 'id': OLD}) == 'tasks'
    with sqlite3.connect(tmp_path / 'tasks.db') as db:
        db.execute("update tasks set status='succeeded'")
        db.commit()
    monkeypatch.setattr(site_mod, 'check_space', lambda *a: None)
    monkeypatch.setattr(site_mod, 'check_docker_space', lambda *a: None)
    assert site.check_ready({'version': BASE_VERSION, 'id': OLD}) is None
    monkeypatch.setattr(site_mod, 'check_docker_space', Mock(side_effect=ValueError('insufficient Docker space')))
    assert site.check_ready({'version': BASE_VERSION, 'id': OLD}) == 'space'
    assert site.reason(release.CandidateError('version-not-newer')) == 'version-not-newer'
    assert site.reason(host.Blocked('tasks')) == 'tasks'

    class PendingSite:
        def observe(self, current):
            return current | {'healthy': True}
        def check_ready(self, current):
            return 'tasks'
        def candidate(self, current):
            raise AssertionError('candidate must not be queried while busy')
        def reason(self, exc):
            return 'untrusted'
    state = tmp_path / 'manager-state'
    state.mkdir()
    host.initialize(state, BASE_VERSION, OLD)
    manager = host.Manager(state, PendingSite())
    view = manager.status()
    assert view['reason'] == 'tasks' and not view.get('ticket')


# --- HTTPS personal server ----------------------------------------------------

class FakeManager:
    def __init__(self):
        self.submit = Mock(return_value='task-id')
        self.lock = threading.Lock()
        self.current_value = {'version': BASE_VERSION, 'id': OLD}
        self.status_value = {'current': {'version': BASE_VERSION, 'id': OLD, 'healthy': True},
                             'reason': 'drift'}

    def current(self):
        return self.current_value.copy()

    def status(self, session=''):
        return dict(self.status_value)

    def submit_ticket(self, ticket, session):
        return self.submit(ticket, session)

    def modify_candidate(self, action):
        return action()


def server_client(tmp_path, monkeypatch):
    manager = FakeManager()
    manager.submit = Mock(return_value='task-id')
    data = tmp_path / 'data'
    data.mkdir()
    site = SimpleNamespace(
        cfg={'data': str(data), 'mounts': {'/app/data': [str(data), True], '/video': [str(tmp_path / 'media'), True]},
             'devices': [['/dev/dri/renderD128', '/dev/dri/renderD128', 'rwm']], 'require_hardware': False},
        project=SimpleNamespace(data=data), state=tmp_path / 'state',
        candidate_info=lambda: {'version': NEW_VERSION, 'signature': 'not-configured'})
    secret = secrets.token_hex(32)
    configured = {
        'enabled': True, 'listen': '127.0.0.1:8443', 'hosts': ['127.0.0.1', 'localhost'],
        'cert': str(tmp_path / 'cert.pem'), 'key': str(tmp_path / 'key.pem'), 'minutes': 10,
        'release_key': None, 'online_fetch': True, 'max_package_bytes': 16 << 20,
    }
    config = server_mod.parse_config(json.dumps(configured).encode())
    app = server_mod.Application(manager, config, site, server_mod.verifier(secret),
                                 config_dir=tmp_path / 'cfg', state_dir=tmp_path / 'state',
                                 candidate_dir=tmp_path / 'candidates')
    httpd = HTTPServer(('127.0.0.1', 0), server_mod.make_handler(app))
    app.config['listen_port'] = httpd.server_port
    worker = threading.Thread(target=httpd.serve_forever, kwargs={'poll_interval': 0.02})
    worker.start()
    host_header = f'127.0.0.1:{httpd.server_port}'
    origin = f'https://{host_header}'

    def raw_call(method, path, body=None, headers=None):
        hdrs = {'Host': host_header, 'Origin': origin, 'Content-Type': 'application/json'}
        if headers:
            for key, value in headers.items():
                if value is None:
                    hdrs.pop(key, None)
                else:
                    hdrs[key] = value
        conn = http.client.HTTPConnection('127.0.0.1', httpd.server_port, timeout=5)
        conn.request(method, path, body, hdrs)
        response = conn.getresponse()
        raw = response.read()
        out_headers = response.headers
        conn.close()
        return response.status, out_headers, raw

    def call(path, data=None, **headers):
        return raw_call('GET' if data is None else 'POST', path,
                        None if data is None else json.dumps(data), headers)

    def login(secret_value=secret):
        code, headers, body = call('/login', {'secret': secret_value})
        assert code == 200, (code, body)
        cookie = headers['Set-Cookie'].split(';')[0]
        code, headers, body = call('/status', Cookie=cookie)
        assert code == 200
        csrf = json.loads(body)['csrf']
        return cookie, csrf, json.loads(body)

    def upload(name, content, cookie, csrf, **headers):
        hdrs = {'Host': host_header, 'Origin': origin, 'Content-Type': 'application/octet-stream',
                'X-File': name, 'Cookie': cookie, 'X-CSRF': csrf}
        hdrs.update(headers)
        return raw_call('POST', '/upload', content, hdrs)

    def close():
        httpd.shutdown()
        worker.join()

    return SimpleNamespace(app=app, manager=manager, secret=secret, site=site, data=data,
                           call=call, raw_call=raw_call, login=login, upload=upload,
                           close=close, headers=host_header, origin=origin,
                           server_port=httpd.server_port)


@pytest.fixture
def client(tmp_path, monkeypatch):
    c = server_client(tmp_path, monkeypatch)
    try:
        yield c
    finally:
        c.close()


def test_personal_login_host_origin_csrf_and_allowlist(client):
    call = client.call
    assert call('/status')[0] == 401
    assert call('/login', {'secret': client.secret}, Host='evil.invalid')[0] == 403
    assert call('/login', {'secret': client.secret}, Origin='https://evil.invalid')[0] == 403
    assert call('/login', {'secret': client.secret}, **{'Content-Type': 'text/plain'})[0] == 400
    assert call('/login', {'secret': 'wrong'})[0] == 401
    code, headers, body = call('/login', {'secret': client.secret})
    assert code == 200 and client.secret.encode() not in body
    cookie_header = headers['Set-Cookie']
    assert all(flag in cookie_header for flag in ['__Host-', 'Secure', 'HttpOnly', 'SameSite=Strict'])
    cookie, csrf, status = client.login()
    assert status['page']['data_dir'] == str(client.data)
    assert status['page']['hardware']['configured'] is False
    assert status['minutes'] == 10 and status['csrf'] == csrf
    session = {'Cookie': cookie}
    assert call('/update', {'ticket': 'a' * 64}, **session)[0] == 403
    assert call('/update', {'ticket': 'a' * 64}, **session, **{'X-CSRF': csrf},
                Origin='https://evil.invalid')[0] == 403
    for extra in ('image', 'url', 'path', 'args', 'hook', 'command', 'action'):
        assert call('/update', {'ticket': 'a' * 64, extra: 'x'}, **session,
                    **{'X-CSRF': csrf})[0] == 400
    assert call('/rollback', {'ticket': 'a' * 64}, **session, **{'X-CSRF': csrf})[0] == 404
    assert client.manager.submit.call_count == 0
    code, _, body = call('/update', {'ticket': 'a' * 64}, **session, **{'X-CSRF': csrf})
    assert code == 202 and json.loads(body)['id'] == 'task-id'
    assert client.manager.submit.call_count == 1
    code, _, _ = call('/logout', {}, **session, **{'X-CSRF': csrf})
    assert code == 200
    assert call('/status', **session)[0] == 401


def test_personal_login_throttle_session_expiry_and_peer_filter(client):
    for _ in range(5):
        assert client.call('/login', {'secret': 'bad'})[0] == 401
    assert client.call('/login', {'secret': client.secret})[0] == 429
    with client.app.lock:
        client.app.failures.clear()
    cookie, csrf, _ = client.login(client.secret)
    with client.app.lock:
        sid = next(iter(client.app.sessions))
        token, _ = client.app.sessions[sid]
        client.app.sessions[sid] = (token, time.monotonic() - 1)
    assert client.call('/status', Cookie=cookie)[0] == 401
    assert server_mod._peer_allowed('127.0.0.1') and server_mod._peer_allowed('192.168.1.20')
    assert not server_mod._peer_allowed('8.8.8.8') and not server_mod._peer_allowed('bad')


def test_personal_upload_verify_and_invalid_candidates(client, tmp_path):
    cookie, csrf, _ = client.login()
    folder = tmp_path / 'candidate-src'
    make_candidate(folder)
    assert client.upload('evil.tar', b'x', cookie, csrf)[0] == 400
    assert client.upload('release.json', (folder / 'release.json').read_bytes(), cookie, csrf,
                         **{'X-CSRF': ''})[0] == 403
    assert client.app.upload('', 'image.tar.gz', 999999999, io.BytesIO(b''))[0] == 413
    for name in ('release.json', 'SHA256SUMS', 'image.tar.gz'):
        code, _, body = client.upload(name, (folder / name).read_bytes(), cookie, csrf)
        assert code == 201, (name, code, body)
    code, _, body = client.call('/candidate/verify', {}, Cookie=cookie, **{'X-CSRF': csrf})
    assert code == 200, body
    result = json.loads(body)
    assert result['version'] == NEW_VERSION and result['id'] == NEW
    assert (client.app.active / 'approved.json').is_file()
    assert client.app.candidate_info() if hasattr(client.app, 'candidate_info') else True
    code, _, body = client.call('/candidate/verify', {'path': '/etc/passwd'}, Cookie=cookie, **{'X-CSRF': csrf})
    assert code == 400

    # invalid archive never replaces the active candidate
    before = (client.app.active / 'release.json').read_bytes()
    bad = tmp_path / 'bad-src'
    make_candidate(bad)
    (bad / 'image.tar.gz').write_bytes(b'tampered')
    for name in ('release.json', 'SHA256SUMS', 'image.tar.gz'):
        assert client.upload(name, (bad / name).read_bytes(), cookie, csrf)[0] == 201
    code, _, body = client.call('/candidate/verify', {}, Cookie=cookie, **{'X-CSRF': csrf})
    assert code == 400 and json.loads(body)['error'] in ('archive-mismatch', 'sums-mismatch')
    assert (client.app.active / 'release.json').read_bytes() == before


def test_personal_online_check_and_fetch(tmp_path, monkeypatch):
    client = server_client(tmp_path, monkeypatch)
    try:
        cookie, csrf, _ = client.login()
        monkeypatch.setattr(server_mod, 'online_releases', lambda floor: ['v1.2.5', 'v1.2.4'])
        code, _, body = client.call('/online/check', {}, Cookie=cookie, **{'X-CSRF': csrf})
        assert code == 200 and json.loads(body)['versions'] == ['v1.2.5', 'v1.2.4']

        def fake_fetch(version, staging, floor, key_path):
            make_candidate(staging, version=version)
            return release.validate_candidate(staging, floor, key_path)

        monkeypatch.setattr(server_mod, 'fetch_official', fake_fetch)
        assert client.call('/online/fetch', {'version': 'latest'}, Cookie=cookie,
                           **{'X-CSRF': csrf})[0] == 400
        code, _, body = client.call('/online/fetch', {'version': NEW_VERSION}, Cookie=cookie,
                                    **{'X-CSRF': csrf})
        assert code == 200 and json.loads(body)['version'] == NEW_VERSION
        assert (client.app.active / 'approved.json').is_file()

        def fail_fetch(*args):
            raise release.CandidateError('download-failed')
        monkeypatch.setattr(server_mod, 'fetch_official', fail_fetch)
        before = (client.app.active / 'release.json').read_bytes()
        code, _, body = client.call('/online/fetch', {'version': 'v1.2.5'}, Cookie=cookie,
                                    **{'X-CSRF': csrf})
        assert code == 400 and json.loads(body)['error'] == 'download-failed'
        assert (client.app.active / 'release.json').read_bytes() == before
        assert client.app.download is None
    finally:
        client.close()


def test_personal_page_has_no_third_party_resources():
    html = (SCRIPTS / 'personal_console' / 'index.html').read_text(encoding='utf-8')
    css = (SCRIPTS / 'personal_console' / 'app.css').read_text(encoding='utf-8')
    assert 'http://' not in html and 'https://' not in html
    assert 'http://' not in css and 'https://' not in css
    assert 'type="password"' in html
    assert 'src="/app.js"' in html and 'href="/app.css"' in html
    service = (ROOT / 'deploy' / 'fnos-personal' / 'javsp-personal.service').read_text(encoding='utf-8')
    assert 'User=root' in service and 'NoNewPrivileges=yes' in service
    assert 'personal_server.py serve' in service
    compose = (ROOT / 'docker-compose.fnos.yml').read_text(encoding='utf-8')
    assert 'docker.sock' not in compose and 'privileged: true' not in compose


def test_personal_tls_context_requires_private_key(tmp_path, client):
    if shutil.which('openssl') is None:
        pytest.skip('openssl unavailable')
    cert = tmp_path / 'cert.pem'
    key = tmp_path / 'key.pem'
    subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-keyout', key,
                    '-out', cert, '-days', '1', '-subj', '/CN=localhost'],
                   check=True, capture_output=True)
    key.chmod(0o600)
    context = server_mod.make_ssl_context({'cert': str(cert), 'key': str(key)})
    assert context.minimum_version == server_mod.ssl.TLSVersion.TLSv1_2
    if sys.platform != 'win32':
        key.chmod(0o644)
        with pytest.raises(ValueError):
            server_mod.make_ssl_context({'cert': str(cert), 'key': str(key)})


def test_install_script_syntax_and_permissions():
    script = ROOT / 'deploy' / 'fnos-personal' / 'install.sh'
    text = script.read_text(encoding='utf-8')
    if sys.platform != 'win32':
        assert script.stat().st_mode & 0o111
    assert '[ "$(id -u)" = 0 ]' in text and 'umask 077' in text
    assert 'install -d -m 0700' in text and 'install -m 0700 scripts/personal_hook.py' in text
    assert 'systemctl enable --now javsp-personal.service' in text
    assert 'openssl req -x509' in text and 'credential --stdin' in text
    assert '--privileged' not in text and 'docker.sock' not in text
    sh = shutil.which('sh')
    if sh:
        result = subprocess.run([sh, '-n', str(script)], capture_output=True)
        assert result.returncode == 0, result.stderr


def test_personal_pipeline_reuses_shared_switch_without_key_when_unconfigured(tmp_path, monkeypatch):
    from contextlib import nullcontext
    site = site_mod.PersonalSite.__new__(site_mod.PersonalSite)
    config = tmp_path / 'cfg'
    config.mkdir()
    state = tmp_path / 'state'
    state.mkdir()
    candidate_dir = tmp_path / 'candidate'
    candidate_dir.mkdir()
    compose = tmp_path / 'compose.yml'
    compose.write_text('services: {}\n')
    site.config = config
    site.state = state
    site.candidate_dir = candidate_dir
    site.key_path = None
    site.docker = Mock()
    site.cfg = {'files': [str(compose)], 'hook': str(SCRIPTS / 'personal_hook.py')}
    site.project = Mock(files=[compose])
    site.observe = Mock()
    site.project_for = Mock(return_value=Mock(cfg={'project': 'demo'}))
    meta = {'version': NEW_VERSION, 'config': NEW, 'pin': 'd' * 64, 'revision': REV}
    site.candidate = Mock(return_value=meta)
    site.check_ready = Mock(return_value=None)
    site.finish = Mock()
    monkeypatch.setattr(site_mod, 'exclusive', lambda _: nullcontext())
    report = {'schema': 1, 'status': 'ok',
              'checks': {key: {'status': 'ok'} for key in host.CHECKS}}
    invoke = Mock(side_effect=lambda *args: b'' if args[0] == 'prepare' else json.dumps(report).encode())
    monkeypatch.setattr(site_mod, 'invoke', invoke)
    tx = Mock(journal={})
    tx.apply.side_effect = lambda: tx.journal.update(stage='ready')
    tx.promote.side_effect = lambda: tx.journal.update(stage='live')
    monkeypatch.setattr(site_mod, 'Transaction', Mock(return_value=tx))
    phases = []
    job = {'meta': meta, 'id': 'task-id'}
    assert site.run_update(job, {'version': BASE_VERSION, 'id': OLD}, phases.append) == 'live'
    assert phases == ['doctor', 'apply', 'promote', 'verify_live']
    prepare_args = invoke.call_args_list[0].args
    assert prepare_args[:5] == ('prepare', '--release', candidate_dir / 'release.json', '--pin', 'd' * 64)
    assert '--key' not in prepare_args and prepare_args[-2:] == ('--file', candidate_dir / 'image.tar.gz')
    assert invoke.call_args_list[1].args[:2] == ('doctor', '--json')
    site.finish.assert_called_once_with(tx, 'live')

    # Active tasks block before any transaction is created.
    site.check_ready = Mock(return_value='tasks')
    site.finish.reset_mock()
    job2 = {'meta': meta, 'id': 'task-2'}
    with pytest.raises(host.Blocked) as error:
        site.run_update(job2, {'version': BASE_VERSION, 'id': OLD}, phases.append)
    assert error.value.reason == 'tasks'
    assert not site.finish.called


def test_personal_pipeline_pre_switch_refusal_is_blocked_not_manual(tmp_path, monkeypatch):
    from contextlib import nullcontext
    site = site_mod.PersonalSite.__new__(site_mod.PersonalSite)
    config = tmp_path / 'cfg'
    config.mkdir()
    state = tmp_path / 'state'
    state.mkdir()
    candidate_dir = tmp_path / 'candidate'
    candidate_dir.mkdir()
    compose = tmp_path / 'compose.yml'
    compose.write_text('services: {}\n')
    site.config = config
    site.state = state
    site.candidate_dir = candidate_dir
    site.key_path = None
    site.docker = Mock()
    site.cfg = {'files': [str(compose)], 'hook': str(SCRIPTS / 'personal_hook.py')}
    site.project = Mock(files=[compose])
    site.observe = Mock()
    site.project_for = Mock(return_value=Mock(cfg={'project': 'demo'}))
    meta = {'version': NEW_VERSION, 'config': NEW, 'pin': 'd' * 64, 'revision': REV}
    site.candidate = Mock(return_value=meta)
    site.check_ready = Mock(return_value=None)
    site.finish = Mock()
    monkeypatch.setattr(site_mod, 'exclusive', lambda _: nullcontext())
    report = {'schema': 1, 'status': 'ok',
              'checks': {key: {'status': 'ok'} for key in host.CHECKS}}
    monkeypatch.setattr(site_mod, 'invoke',
                        Mock(side_effect=lambda *args: b'' if args[0] == 'prepare' else json.dumps(report).encode()))
    tx = Mock(journal={})
    tx.apply.side_effect = ValueError('freeze refused')
    monkeypatch.setattr(site_mod, 'Transaction', Mock(return_value=tx))
    with pytest.raises(host.Blocked):
        site.run_update({'meta': meta, 'id': 'task-id'},
                        {'version': BASE_VERSION, 'id': OLD}, lambda _: None)

    # Once stop/swap has begun, an exception is not downgraded to blocked.
    tx2 = Mock(journal={'stage': 'starting'})
    tx2.apply.side_effect = RuntimeError('mid-switch')
    monkeypatch.setattr(site_mod, 'Transaction', Mock(return_value=tx2))
    with pytest.raises(RuntimeError):
        site.run_update({'meta': meta, 'id': 'task-2'},
                        {'version': BASE_VERSION, 'id': OLD}, lambda _: None)


def test_manager_modify_candidate_blocks_active_and_manual_jobs(tmp_path):
    class FakeSite:
        def observe(self, current):
            return current | {'healthy': True}
        def candidate(self, current):
            return {'version': 'v1.3.0', 'config': NEW}
    state = tmp_path / 'state'
    state.mkdir()
    host.initialize(state, BASE_VERSION, OLD)
    manager = host.Manager(state, FakeSite())
    with manager.lock:
        manager.jobs.append({'id': 'abc', 'request': 'x', 'meta': {'version': NEW_VERSION, 'config': NEW},
                             'events': [], 'stage': 'apply'})
        manager.record('apply')
    with pytest.raises(host.Conflict):
        manager.modify_candidate(lambda: 'done')
    with manager.lock:
        manager.jobs[-1]['stage'] = 'manual'
    with pytest.raises(host.Conflict):
        manager.modify_candidate(lambda: 'done')
    with manager.lock:
        manager.jobs[-1]['stage'] = 'live'
    assert manager.modify_candidate(lambda: 'done') == 'done'
