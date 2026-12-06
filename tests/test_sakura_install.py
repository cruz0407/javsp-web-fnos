"""ZIP preflight and transactional install for SakuraMedia plugins."""
from __future__ import annotations

import asyncio
import errno
import io
import json
import os
from pathlib import Path
import stat
import sys
import threading
import time
import zipfile

from fastapi import FastAPI
from fastapi.testclient import TestClient
import httpx
import pytest

from javsp_web import discovery_api, sakura_install, sakura_runtime
from javsp_web.auth import current_user
from javsp_web.sakura_host import PluginError, SakuraHost


SOURCE = '''
raise RuntimeError('the host must not import a plugin during preflight or confirm')


def register(context):
    raise AssertionError('not called')
'''


def runtime_for(version='3.12.10', machine='x86_64', platform='linux', python=None):
    major, minor = version.split('.')[:2]
    env = {
        'implementation_name': 'cpython',
        'implementation_version': version,
        'os_name': 'posix' if platform == 'linux' else 'nt',
        'platform_machine': machine,
        'platform_release': 'test',
        'platform_system': 'Linux' if platform == 'linux' else 'Windows',
        'platform_version': 'test',
        'python_full_version': version,
        'platform_python_implementation': 'CPython',
        'python_version': f'{major}.{minor}',
        'sys_platform': platform,
        'extra': '',
    }
    return sakura_runtime.PluginRuntime(
        python=python or sys.executable, implementation='cpython', version=version,
        cache_tag=f'cpython-{major}{minor}',
        soabi=f'cpython-{major}{minor}-{machine}-linux-gnu',
        ext_suffix=f'.cpython-{major}{minor}-{machine}-linux-gnu.so',
        machine=machine, platform=platform, marker_environment=env)


@pytest.fixture(autouse=True)
def compatible_system(monkeypatch):
    monkeypatch.setattr(sakura_install, '_runtime', lambda: runtime_for())


@pytest.fixture
def host(tmp_path):
    root = tmp_path / 'packages'
    root.mkdir()
    data = tmp_path / 'host'
    data.mkdir()
    return SakuraHost(data, root=root, timeout=5.0)


@pytest.fixture
def app(host, monkeypatch):
    monkeypatch.setattr(discovery_api, 'plugin_host', host)
    app = FastAPI()
    app.include_router(discovery_api.router)
    app.dependency_overrides[current_user] = lambda: {'username': 'admin', 'role': 'admin'}
    return app


@pytest.fixture
def client(app):
    return TestClient(app)


def manifest(**overrides):
    values = {'plugin_id': 'demo', 'display_name': 'Demo Plugin',
              'version': '1.0', 'host_api_version': 18}
    values.update(overrides)
    return values


def zip_bytes(entries):
    buffer = io.BytesIO()
    with zipfile.ZipFile(buffer, 'w', zipfile.ZIP_DEFLATED) as archive:
        for name, value in entries:
            archive.writestr(name, value)
    return buffer.getvalue()


def plugin_zip(root='demo-1.0', *, data=None, source=SOURCE, extra=()):
    entries = [
        (f'{root}/', b''),
        (f'{root}/manifest.json', json.dumps(data if data is not None else manifest())),
        (f'{root}/__init__.py', source),
    ]
    entries.extend((f'{root}/{name}', value) for name, value in extra)
    return zip_bytes(entries)


def preflight(client, payload):
    return client.post('/api/sakura/plugins/install/preflight',
                       files={'file': ('plugin.zip', payload, 'application/zip')})


def confirm(client, token):
    return client.post('/api/sakura/plugins/install/confirm', json={'token': token})


def install(client):
    response = preflight(client, plugin_zip())
    assert response.status_code == 200, response.text
    body = response.json()
    response = confirm(client, body['token'])
    assert response.status_code == 200, response.text
    return body, response.json()


def package_dir(host, plugin_id='demo'):
    return host.root / plugin_id


def test_preflight_does_not_import_and_install_is_disabled(client, host):
    response = preflight(client, plugin_zip())
    assert response.status_code == 200, response.text
    body = response.json()
    assert body['action'] == 'install'
    assert body['plugin'] == {
        'id': 'demo', 'name': 'Demo Plugin', 'version': '1.0',
        'description': '',
    }
    assert body['compatibility'] == {
        'ok': True, 'reasons': [], 'host_api': 18, 'requires': None,
    }
    assert body['installed'] is None
    assert not package_dir(host).exists()
    assert not host.config.exists()

    response = confirm(client, body['token'])
    assert response.status_code == 200, response.text
    assert response.json() == {
        'ok': True, 'plugin_id': 'demo', 'version': '1.0',
        'enabled': False, 'action': 'install',
    }
    assert (package_dir(host) / 'manifest.json').is_file()
    assert (package_dir(host) / '__init__.py').is_file()
    assert not host.config.exists()

    fresh = SakuraHost(host.config.parent, root=host.root)
    assert fresh.package_ids() == ('demo',)
    assert fresh.package_status('demo')['manifest']['version'] == '1.0'


def test_explicit_enable_after_install(client, host, monkeypatch):
    install(client)
    monkeypatch.setattr(host, 'prepare', lambda *args, **kwargs: {
        'sensitive': [], 'schema': None, 'settings_errors': [], 'describe_error': None,
        'describe': {'metadata': True, 'actor_movies': False, 'boards': []},
    })
    revision, entry = host.save_plugin(
        'demo', flags={'metadata': True}, settings={}, revision='')
    assert entry['metadata'] is True
    assert host.enabled('metadata') == ('demo',)
    assert json.loads(host.config.read_text(encoding='utf8'))['demo']['metadata'] is True


def test_update_preserves_enabled_settings_and_data(client, host):
    install(client)
    config = {
        'demo': {'ranking': True, 'network': True,
                 'settings': {'api_key': 'old-secret', 'note': 'keep'}},
        'other': {'metadata': True, 'settings': {'token': 'other-secret'}},
    }
    original_config = json.dumps(config, ensure_ascii=False, indent=2)
    host.config.write_text(original_config, encoding='utf8')
    data = host.data / 'demo'
    data.mkdir(parents=True)
    (data / 'state.json').write_text('{"cursor":"saved"}', encoding='utf8')

    response = preflight(client, plugin_zip(
        'demo-2.0', data=manifest(version='2.0', description='Updated')))
    assert response.status_code == 200, response.text
    body = response.json()
    assert body['action'] == 'update'
    assert body['plugin']['version'] == '2.0'
    assert body['plugin']['description'] == 'Updated'
    assert body['installed'] == {'version': '1.0', 'enabled': True}

    response = confirm(client, body['token'])
    assert response.status_code == 200, response.text
    assert response.json() == {
        'ok': True, 'plugin_id': 'demo', 'version': '2.0',
        'enabled': True, 'action': 'update',
    }
    assert (package_dir(host) / 'manifest.json').is_file()
    assert host.package_status('demo')['manifest']['version'] == '2.0'
    assert host.config.read_text(encoding='utf8') == original_config
    assert (data / 'state.json').read_text(encoding='utf8') == '{"cursor":"saved"}'


@pytest.mark.parametrize('overrides, extra, code', [
    ({'host_api_version': 17}, (), 'api_version'),
    ({'requires_python': '>=99'}, (), 'python_version'),
    ({'dependencies': ['definitely-not-installed-package>=1']}, (), 'dependency_missing'),
    ({'dependencies': ['demo @ https://example.invalid/demo.whl']}, (), 'dependency_unsupported'),
    ({}, (('native.cpython-999-x86_64-linux-gnu.so', b'x'),), 'abi_incompatible'),
])
def test_compatibility_failure_is_reported_and_not_installed(client, host, overrides, extra, code):
    payload = plugin_zip(data=manifest(**overrides), extra=extra)
    response = preflight(client, payload)
    assert response.status_code == 200, response.text
    body = response.json()
    assert body['compatibility']['ok'] is False
    assert body['compatibility']['reasons']
    assert body['compatibility']['host_api'] == overrides.get('host_api_version', 18)

    response = confirm(client, body['token'])
    assert response.status_code == 422, response.text
    assert response.json()['code'] == code
    assert not package_dir(host).exists()
    assert not host.config.exists()


def test_preflight_uses_configured_plugin_interpreter(client, host, monkeypatch):
    monkeypatch.setattr(sakura_install, '_runtime', lambda: runtime_for('3.10.21'))
    payload = plugin_zip(
        data=manifest(requires_python='>=3.10,<3.11'),
        extra=(('demo.cpython-310-x86_64-linux-gnu.so', b'x'),))
    response = preflight(client, payload)
    assert response.status_code == 200, response.text
    body = response.json()
    assert body['compatibility'] == {
        'ok': True, 'reasons': [], 'host_api': 18, 'requires': '>=3.10,<3.11',
    }
    response = confirm(client, body['token'])
    assert response.status_code == 200, response.text
    assert (package_dir(host) / 'demo.cpython-310-x86_64-linux-gnu.so').is_file()


@pytest.mark.parametrize('machine', ['x86_64', 'aarch64'])
def test_preflight_accepts_one_matching_multi_arch_build(client, monkeypatch, machine):
    monkeypatch.setattr(sakura_install, '_runtime', lambda: runtime_for('3.10.21', machine=machine))
    payload = plugin_zip(
        data=manifest(requires_python='>=3.10,<3.11'),
        extra=(
            ('demo.cpython-310-aarch64-linux-gnu.so', b'x'),
            ('demo.cpython-310-x86_64-linux-gnu.so', b'y'),
        ))
    response = preflight(client, payload)
    assert response.status_code == 200, response.text
    assert response.json()['compatibility']['ok'] is True


def test_architecture_mismatch_is_distinct_and_blocks_confirm(client, host, monkeypatch):
    monkeypatch.setattr(sakura_install, '_runtime', lambda: runtime_for('3.10.21', machine='x86_64'))
    payload = plugin_zip(
        data=manifest(requires_python='>=3.10,<3.11'),
        extra=(('demo.cpython-310-aarch64-linux-gnu.so', b'x'),))
    response = preflight(client, payload)
    assert response.status_code == 200, response.text
    body = response.json()
    assert body['compatibility']['ok'] is False
    assert any('aarch64' in reason and 'x86_64' in reason
               for reason in body['compatibility']['reasons'])
    response = confirm(client, body['token'])
    assert response.status_code == 422, response.text
    assert response.json()['code'] == 'arch_incompatible'
    assert not package_dir(host).exists()


def test_default_312_rejects_cp310_native_package(client, host):
    payload = plugin_zip(extra=(('demo.cpython-310-x86_64-linux-gnu.so', b'x'),))
    response = preflight(client, payload)
    assert response.status_code == 200, response.text
    body = response.json()
    assert body['compatibility']['ok'] is False
    assert any('cp310' in reason and 'cp312' in reason
               for reason in body['compatibility']['reasons'])
    response = confirm(client, body['token'])
    assert response.status_code == 422, response.text
    assert response.json()['code'] == 'abi_incompatible'
    assert not package_dir(host).exists()


def test_missing_plugin_interpreter_is_explicit(client, monkeypatch):
    def missing():
        raise sakura_runtime.InterpreterError(
            'interpreter_missing', 'JAVSP_SAKURA_PYTHON 指向的解释器不存在：/opt/sakura/bin/python3.10')

    monkeypatch.setattr(sakura_install, '_runtime', missing)
    response = preflight(client, plugin_zip())
    assert response.status_code == 500, response.text
    assert response.json()['code'] == 'interpreter_missing'
    assert '/opt/sakura/bin/python3.10' in response.json()['detail']


def test_system_unsupported_is_reported(client, host, monkeypatch):
    monkeypatch.setattr(sakura_install, '_runtime', lambda: runtime_for(platform='win32'))
    response = preflight(client, plugin_zip())
    assert response.status_code == 200, response.text
    assert response.json()['compatibility']['ok'] is False
    assert 'Linux' in response.json()['compatibility']['reasons'][0]

    response = confirm(client, response.json()['token'])
    assert response.status_code == 422
    assert response.json()['code'] == 'system_unsupported'
    assert not package_dir(host).exists()


def test_invalid_archive_is_rejected(client, host):
    response = preflight(client, b'not a zip')
    assert response.status_code == 422, response.text
    assert response.json()['code'] == 'zip_invalid'
    assert not list((host.config.parent / 'sakura-install').glob('*'))


@pytest.mark.parametrize('payload, code', [
    (zip_bytes([
        ('demo-1.0/manifest.json', json.dumps(manifest())),
        ('demo-1.0/__init__.py', SOURCE),
        ('demo-1.0/../evil.py', b'x'),
    ]), 'zip_unsafe'),
    (zip_bytes([
        ('/demo-1.0/manifest.json', json.dumps(manifest())),
        ('/demo-1.0/__init__.py', SOURCE),
    ]), 'zip_unsafe'),
    (zip_bytes([
        ('demo-1.0/manifest.json', json.dumps(manifest())),
        ('demo-1.0/__init__.py', SOURCE),
        ('demo-1.0/__init__.py', 'duplicate'),
    ]), 'zip_unsafe'),
    (zip_bytes([
        ('demo-1.0/manifest.json', json.dumps(manifest())),
        ('demo-1.0/__init__.py', SOURCE),
        ('other/manifest.json', json.dumps(manifest())),
    ]), 'zip_structure'),
    (zip_bytes([
        ('manifest.json', json.dumps(manifest())),
        ('__init__.py', SOURCE),
    ]), 'zip_structure'),
    (zip_bytes([
        ('demo-1.0/manifest.json', json.dumps(manifest())),
    ]), 'zip_structure'),
])
def test_unsafe_and_structurally_invalid_archives_are_rejected(client, host, payload, code):
    response = preflight(client, payload)
    assert response.status_code == 422, response.text
    assert response.json()['code'] == code
    assert not package_dir(host).exists()


def test_backslash_entry_is_rejected():
    class Entry:
        filename = 'demo-1.0\\manifest.json'

        def is_dir(self):
            return False

    with pytest.raises(PluginError) as error:
        sakura_install._entry_parts(Entry())
    assert error.value.code == 'zip_unsafe'


def test_symlink_entry_is_rejected(client, host):
    buffer = io.BytesIO()
    with zipfile.ZipFile(buffer, 'w', zipfile.ZIP_DEFLATED) as archive:
        archive.writestr('demo-1.0/manifest.json', json.dumps(manifest()))
        archive.writestr('demo-1.0/__init__.py', SOURCE)
        link = zipfile.ZipInfo('demo-1.0/escape')
        link.external_attr = (stat.S_IFLNK | 0o777) << 16
        archive.writestr(link, '/etc/passwd')
    response = preflight(client, buffer.getvalue())
    assert response.status_code == 422, response.text
    assert response.json()['code'] == 'zip_unsafe'


def test_upload_and_unpacked_size_limits(client, host, monkeypatch):
    monkeypatch.setattr(sakura_install, 'MAX_ARCHIVE_BYTES', 128)
    response = preflight(client, plugin_zip())
    assert response.status_code == 413, response.text
    assert response.json()['code'] == 'upload_too_large'
    monkeypatch.setattr(sakura_install, 'MAX_ARCHIVE_BYTES', 16 * 1024 * 1024)
    monkeypatch.setattr(sakura_install, 'MAX_UNPACKED_BYTES', 256)
    response = preflight(client, plugin_zip(extra=(('large.bin', b'x' * 1024),)))
    assert response.status_code == 422, response.text
    assert response.json()['code'] == 'zip_too_large'


def test_invalid_manifest_json(client, host):
    payload = zip_bytes([
        ('demo-1.0/manifest.json', '{not json'),
        ('demo-1.0/__init__.py', SOURCE),
    ])
    response = preflight(client, payload)
    assert response.status_code == 422, response.text
    assert response.json()['code'] == 'manifest_invalid'


def test_token_is_one_time_and_expires(client, host, monkeypatch):
    response = preflight(client, plugin_zip())
    token = response.json()['token']
    response = confirm(client, token)
    assert response.status_code == 200, response.text
    response = confirm(client, token)
    assert response.status_code == 404, response.text
    assert response.json()['code'] == 'token_invalid'

    response = preflight(client, plugin_zip(
        'demo-9.9', data=manifest(version='9.9'), source='# second package\n'))
    token = response.json()['token']
    real = sakura_install.time.time
    monkeypatch.setattr(sakura_install.time, 'time',
                        lambda: real() + sakura_install.TOKEN_TTL + 1)
    response = confirm(client, token)
    assert response.status_code == 410, response.text
    assert response.json()['code'] == 'token_expired'
    assert host.package_status('demo')['manifest']['version'] == '1.0'


def test_missing_or_invalid_confirm_body(client):
    response = client.post('/api/sakura/plugins/install/confirm', json={})
    assert response.status_code == 422
    assert response.json()['code'] == 'invalid_request'
    response = client.post('/api/sakura/plugins/install/confirm', json=['token'])
    assert response.status_code == 422
    assert response.json()['code'] == 'invalid_request'
    response = client.post('/api/sakura/plugins/install/confirm', content=b'not json')
    assert response.status_code == 400
    assert response.json()['code'] == 'invalid_request'
    response = confirm(client, '../../escape')
    assert response.status_code == 404
    assert response.json()['code'] == 'token_invalid'


def test_missing_upload_reports_code(client):
    response = client.post('/api/sakura/plugins/install/preflight')
    assert response.status_code == 422, response.text
    assert response.json()['code'] == 'upload_missing'


def test_operator_is_forbidden_and_anonymous_is_unauthenticated(host, monkeypatch):
    monkeypatch.setattr(discovery_api, 'plugin_host', host)
    app = FastAPI()
    app.include_router(discovery_api.router)
    operator = TestClient(app)
    app.dependency_overrides[current_user] = lambda: {'username': 'bob', 'role': 'operator'}
    response = operator.post('/api/sakura/plugins/install/preflight',
                             files={'file': ('plugin.zip', plugin_zip(), 'application/zip')})
    assert response.status_code == 403, response.text
    assert response.json() == {'detail': '需要管理员权限', 'code': 'forbidden'}
    response = operator.post('/api/sakura/plugins/install/confirm', json={'token': 'x'})
    assert response.status_code == 403
    assert response.json()['code'] == 'forbidden'

    app.dependency_overrides.clear()
    anonymous = TestClient(app)
    response = anonymous.post('/api/sakura/plugins/install/confirm', json={'token': 'x'})
    assert response.status_code == 401


def test_read_only_plugin_root_rolls_back(client, host, monkeypatch):
    install(client)
    host.config.write_text(json.dumps({'demo': {'ranking': True,
                                               'settings': {'note': 'keep'}}}), encoding='utf8')
    data = host.data / 'demo'
    data.mkdir(parents=True)
    (data / 'state.json').write_text('saved', encoding='utf8')
    response = preflight(client, plugin_zip('demo-2.0', data=manifest(version='2.0')))
    token = response.json()['token']

    def read_only(source, target):
        raise PermissionError(errno.EROFS, 'read-only file system')

    monkeypatch.setattr(sakura_install, '_rename', read_only)
    response = confirm(client, token)
    assert response.status_code == 409, response.text
    assert response.json()['code'] == 'read_only'
    assert host.package_status('demo')['manifest']['version'] == '1.0'
    assert json.loads(host.config.read_text(encoding='utf8'))['demo']['ranking'] is True
    assert (data / 'state.json').read_text(encoding='utf8') == 'saved'
    assert not list(host.root.glob('.sakura-*'))


def test_failed_update_restores_old_package(client, host, monkeypatch):
    install(client)
    host.config.write_text(json.dumps({'demo': {'ranking': True,
                                               'settings': {'note': 'keep'}}}), encoding='utf8')
    data = host.data / 'demo'
    data.mkdir(parents=True)
    (data / 'state.json').write_text('saved', encoding='utf8')
    response = preflight(client, plugin_zip('demo-2.0', data=manifest(version='2.0')))
    token = response.json()['token']

    real_rename = os.rename

    def fail_candidate(source, target):
        if Path(source).name.startswith('.sakura-install-'):
            raise OSError(errno.EIO, 'simulated failure')
        real_rename(source, target)

    monkeypatch.setattr(sakura_install, '_rename', fail_candidate)
    response = confirm(client, token)
    assert response.status_code == 500, response.text
    assert response.json()['code'] == 'io_error'
    assert host.package_status('demo')['manifest']['version'] == '1.0'
    assert json.loads(host.config.read_text(encoding='utf8'))['demo']['ranking'] is True
    assert (data / 'state.json').read_text(encoding='utf8') == 'saved'
    assert not list(host.root.glob('.sakura-*'))


def test_case_insensitive_duplicate_is_rejected(client, host):
    payload = zip_bytes([
        ('demo-1.0/manifest.json', json.dumps(manifest())),
        ('demo-1.0/__init__.py', SOURCE),
        ('demo-1.0/__INIT__.py', 'duplicate'),
    ])
    response = preflight(client, payload)
    assert response.status_code == 422, response.text
    assert response.json()['code'] == 'zip_unsafe'
    assert not package_dir(host).exists()


def test_compression_ratio_bomb_is_rejected(client, host):
    payload = plugin_zip(extra=(('bomb.bin', b'\0' * (2 * 1024 * 1024)),))
    response = preflight(client, payload)
    assert response.status_code == 422, response.text
    assert response.json()['code'] == 'zip_too_large'
    assert not package_dir(host).exists()


def test_failed_new_install_leaves_no_partial_package(client, host, monkeypatch):
    response = preflight(client, plugin_zip())
    token = response.json()['token']

    def fail(source, target):
        raise OSError(errno.EIO, 'simulated failure')

    monkeypatch.setattr(sakura_install, '_rename', fail)
    response = confirm(client, token)
    assert response.status_code == 500, response.text
    assert response.json()['code'] == 'io_error'
    assert not package_dir(host).exists()
    assert not list(host.root.glob('.sakura-*'))
    assert not host.config.exists()


def test_slow_zip_preflight_does_not_block_read_requests(app, monkeypatch):
    real_open = sakura_install._open_archive
    started = threading.Event()

    def slow_open(payload):
        started.set()
        time.sleep(0.6)
        return real_open(payload)

    monkeypatch.setattr(sakura_install, '_open_archive', slow_open)
    payload = plugin_zip()

    async def scenario():
        transport = httpx.ASGITransport(app=app)
        async with httpx.AsyncClient(transport=transport, base_url='http://test') as client:
            task = asyncio.create_task(client.post(
                '/api/sakura/plugins/install/preflight',
                files={'file': ('plugin.zip', payload, 'application/zip')}))
            assert await asyncio.to_thread(started.wait, 3)
            begin = time.monotonic()
            response = await client.get('/api/sakura/plugins')
            elapsed = time.monotonic() - begin
            assert response.status_code == 200, response.text
            assert elapsed < 0.5, elapsed
            assert not task.done()
            result = await task
            assert result.status_code == 200, result.text
            assert result.json()['plugin']['id'] == 'demo'

    asyncio.run(scenario())


def test_slow_confirm_does_not_block_read_requests(app, monkeypatch):
    token = preflight(TestClient(app), plugin_zip()).json()['token']
    real_verify = sakura_install._verify_package
    started = threading.Event()

    def slow_verify(package):
        started.set()
        time.sleep(0.6)
        return real_verify(package)

    monkeypatch.setattr(sakura_install, '_verify_package', slow_verify)

    async def scenario():
        transport = httpx.ASGITransport(app=app)
        async with httpx.AsyncClient(transport=transport, base_url='http://test') as client:
            task = asyncio.create_task(client.post(
                '/api/sakura/plugins/install/confirm', json={'token': token}))
            assert await asyncio.to_thread(started.wait, 3)
            begin = time.monotonic()
            response = await client.get('/api/sakura/plugins')
            elapsed = time.monotonic() - begin
            assert response.status_code == 200, response.text
            assert elapsed < 0.5, elapsed
            assert not task.done()
            result = await task
            assert result.status_code == 200, result.text
            assert result.json() == {'ok': True, 'plugin_id': 'demo', 'version': '1.0',
                                     'enabled': False, 'action': 'install'}

    asyncio.run(scenario())


def test_concurrent_confirm_with_same_token_succeeds_once(app):
    payload = plugin_zip()

    async def scenario():
        transport = httpx.ASGITransport(app=app)
        async with httpx.AsyncClient(transport=transport, base_url='http://test') as client:
            staged = await client.post(
                '/api/sakura/plugins/install/preflight',
                files={'file': ('plugin.zip', payload, 'application/zip')})
            assert staged.status_code == 200, staged.text
            token = staged.json()['token']
            responses = await asyncio.gather(*(
                client.post('/api/sakura/plugins/install/confirm', json={'token': token})
                for _ in range(2)))
        return sorted((item.status_code, item.json().get('code')) for item in responses)

    results = asyncio.run(scenario())
    assert results == [(200, None), (404, 'token_invalid')]
