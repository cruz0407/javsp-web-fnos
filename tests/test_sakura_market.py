"""SakuraMedia plugin market: index listing and verified package preflight."""
from __future__ import annotations

from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import asyncio
import hashlib
import io
import json
import sys
import threading
import time
import types
import zipfile

from fastapi import FastAPI
from fastapi.testclient import TestClient
import httpx
import pytest

from javsp_web import discovery_api, sakura_market, sakura_runtime
from javsp_web.auth import current_user
from javsp_web.sakura_host import SakuraHost
from javsp_web.sakura_market import MarketError, SakuraMarket


def runtime_for(version='3.12.10', machine='x86_64', platform='linux'):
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
        python=sys.executable, implementation='cpython', version=version,
        cache_tag=f'cpython-{major}{minor}',
        soabi=f'cpython-{major}{minor}-{machine}-linux-gnu',
        ext_suffix=f'.cpython-{major}{minor}-{machine}-linux-gnu.so',
        machine=machine, platform=platform, marker_environment=env)


def make_zip(plugin_id='market_official', version='1.1.0', host_api_version=18,
             requires_python=None, extra=()):
    buffer = io.BytesIO()
    manifest = {
        'plugin_id': plugin_id,
        'display_name': 'Market Plugin',
        'version': version,
        'host_api_version': host_api_version,
        'description': 'A test package',
        'author': 'Tester',
    }
    if requires_python:
        manifest['requires_python'] = requires_python
    with zipfile.ZipFile(buffer, 'w', zipfile.ZIP_DEFLATED) as archive:
        archive.writestr('manifest.json', json.dumps(manifest, ensure_ascii=False))
        archive.writestr('__init__.py', 'def register(context):\n    return None\n')
        for name, value in extra:
            archive.writestr(name, value)
    return buffer.getvalue()


def sha256(payload):
    return hashlib.sha256(payload).hexdigest()


def market_entry(plugin_id='market_official', version='1.1.0', *, host_api_version=18,
                 official=True, download_url='', digest='0' * 64, name='Market Plugin',
                 description='A market plugin'):
    return {
        'plugin_id': plugin_id,
        'display_name': name,
        'description': description,
        'author': 'Tester',
        'repo': 'example/market',
        'homepage': 'https://example.invalid/',
        'categories': ['metadata'],
        'official': official,
        'source': 'market' if official else 'external',
        'latest': {
            'version': version,
            'host_api_version': host_api_version,
            'download_url': download_url,
            'sha256': digest,
            'published_at': '2026-11-30T09:03:00Z',
        },
    }


def index_payload(entries, updated_at='2026-11-30T09:03:00Z'):
    return {'schema_version': 1, 'updated_at': updated_at, 'plugins': entries}


def install_package(host, plugin_id, version, host_api_version=18):
    package = host.root / plugin_id
    package.mkdir(parents=True)
    (package / 'manifest.json').write_text(json.dumps({
        'plugin_id': plugin_id,
        'display_name': 'Installed Plugin',
        'version': version,
        'host_api_version': host_api_version,
    }), encoding='utf8')
    (package / '__init__.py').write_text('', encoding='utf8')


class FakeServer:
    def __init__(self):
        self.routes = {}
        self.requests = []
        self.delays = {}
        self.started = {}
        owner = self

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                owner.requests.append(self.path)
                event = owner.started.get(self.path)
                if event is not None:
                    event.set()
                delay = owner.delays.get(self.path)
                if delay:
                    time.sleep(delay)
                route = owner.routes.get(self.path)
                if route is None:
                    status, headers, body = 404, {}, b'not found'
                else:
                    status, headers, body = route
                self.send_response(status)
                for name, value in headers.items():
                    self.send_header(name, value)
                self.send_header('Content-Length', str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *args):
                pass

        self.httpd = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)
        self.thread.start()

    @property
    def base_url(self):
        return f'http://127.0.0.1:{self.httpd.server_port}'

    def url(self, path):
        return self.base_url + path

    def serve_json(self, path, payload, status=200):
        self.routes[path] = (status, {'Content-Type': 'application/json'},
                             json.dumps(payload, ensure_ascii=False).encode('utf8'))

    def serve_bytes(self, path, payload, content_type='application/octet-stream'):
        self.routes[path] = (200, {'Content-Type': content_type}, payload)

    def delay(self, path, seconds):
        self.delays[path] = seconds

    def started_event(self, path):
        return self.started.setdefault(path, threading.Event())

    def stop(self):
        self.httpd.shutdown()
        self.httpd.server_close()
        self.thread.join(timeout=5)


class Env:
    def __init__(self, tmp_path, monkeypatch):
        self.server = FakeServer()
        self.root = tmp_path
        packages = tmp_path / 'packages'
        packages.mkdir()
        data = tmp_path / 'host'
        data.mkdir()
        self.host = SakuraHost(data, root=packages, timeout=5.0)
        self.market = SakuraMarket(
            tmp_path / 'market-data', plugin_host=self.host,
            index_url=self.server.url('/index.json'), allowed_hosts={'127.0.0.1'})
        app = FastAPI()
        app.include_router(discovery_api.router)
        app.dependency_overrides[current_user] = lambda: {'username': 'admin', 'role': 'admin'}
        self.app = app
        self.client = TestClient(app)
        monkeypatch.setattr(discovery_api, 'market', self.market)
        monkeypatch.setattr(discovery_api, 'plugin_host', self.host)
        # Keep the fallback staging path deterministic; the lane 1 delegation
        # case is covered by its own fake installer test below.
        monkeypatch.setitem(sys.modules, 'javsp_web.sakura_install', None)
        monkeypatch.setattr(sakura_market, '_runtime', lambda: runtime_for())


@pytest.fixture
def env(tmp_path, monkeypatch):
    value = Env(tmp_path, monkeypatch)
    try:
        yield value
    finally:
        value.server.stop()


def test_market_listing_search_installed_update_source_and_compatibility(env):
    official_zip = make_zip(version='1.1.0')
    community_zip = make_zip('market_community', '2.0.0')
    env.server.serve_bytes('/official.zip', official_zip)
    env.server.serve_bytes('/community.zip', community_zip)
    install_package(env.host, 'market_official', '1.0.0')
    env.server.serve_json('/index.json', index_payload([
        market_entry(download_url=env.server.url('/official.zip'),
                     digest=sha256(official_zip), name='Official Plugin',
                     description='Official metadata source'),
        market_entry('market_community', '2.0.0', official=False,
                     download_url=env.server.url('/community.zip'),
                     digest=sha256(community_zip), name='Community Plugin',
                     description='Community ranking source'),
        market_entry('market_old_api', '0.9.0', host_api_version=17,
                     download_url=env.server.url('/official.zip'),
                     digest=sha256(official_zip), name='Old API'),
    ]))

    response = env.client.get('/api/sakura/market')
    assert response.status_code == 200, response.text
    payload = response.json()
    assert payload['source'] == env.market.index_url
    assert payload['updated_at'] == '2026-11-30T09:03:00Z'
    entries = {item['id']: item for item in payload['entries']}
    assert set(entries) == {'market_official', 'market_community', 'market_old_api'}

    official = entries['market_official']
    assert official['plugin_id'] == official['id'] == 'market_official'
    assert official['source'] == 'official'
    assert official['installed_version'] == '1.0.0'
    assert official['update_available'] is True
    assert official['compatibility'] == {'ok': True, 'reasons': []}

    community = entries['market_community']
    assert community['source'] == 'community'
    assert community['installed_version'] is None
    assert community['update_available'] is False

    old = entries['market_old_api']
    assert old['compatibility']['ok'] is False
    assert any('Host API' in reason for reason in old['compatibility']['reasons'])

    filtered = env.client.get('/api/sakura/market', params={'search': 'community'})
    assert filtered.status_code == 200
    assert [item['id'] for item in filtered.json()['entries']] == ['market_community']

    index_requests = env.server.requests.count('/index.json')
    assert env.client.get('/api/sakura/market', params={'refresh': 0}).status_code == 200
    assert env.server.requests.count('/index.json') == index_requests
    assert env.client.get('/api/sakura/market', params={'refresh': 1}).status_code == 200
    assert env.server.requests.count('/index.json') == index_requests + 1


def test_index_failure_is_explicit_and_other_plugin_routes_still_work(env, monkeypatch):
    install_package(env.host, 'installed_plugin', '1.0.0')
    monkeypatch.setattr(env.host, 'prepare', lambda *args, **kwargs: {})
    env.server.routes['/index.json'] = (500, {}, b'upstream failed')

    response = env.client.get('/api/sakura/market')
    assert response.status_code == 502
    assert 'HTTP 500' in response.json()['detail']
    assert response.json()['code'] == 'market_unavailable'

    plugins = env.client.get('/api/sakura/plugins')
    assert plugins.status_code == 200
    assert [item['id'] for item in plugins.json()['plugins']] == ['installed_plugin']


def _serve_preflight(env, zip_payload, *, plugin_id='market_official', version='1.1.0',
                     digest=None, download_url=None, host_api_version=18):
    env.server.serve_bytes('/package.zip', zip_payload)
    env.server.serve_json('/index.json', index_payload([
        market_entry(plugin_id, version, host_api_version=host_api_version,
                     download_url=download_url or env.server.url('/package.zip'),
                     digest=digest or sha256(zip_payload)),
    ]))
    env.market.list_plugins(refresh=True)


def test_slow_preflight_does_not_block_read_request(env):
    payload = make_zip()
    _serve_preflight(env, payload)
    env.server.delay('/package.zip', 0.6)
    started = env.server.started_event('/package.zip')

    async def scenario():
        transport = httpx.ASGITransport(app=env.app)
        async with httpx.AsyncClient(transport=transport, base_url='http://test') as client:
            task = asyncio.create_task(client.post(
                '/api/sakura/market/install/preflight',
                json={'plugin_id': 'market_official', 'version': '1.1.0'}))
            assert await asyncio.to_thread(started.wait, 3)
            begin = time.monotonic()
            response = await client.get('/api/sakura/plugins')
            elapsed = time.monotonic() - begin
            assert response.status_code == 200
            assert elapsed < 0.5, elapsed
            assert not task.done()
            result = await task
            total = time.monotonic() - begin
        assert result.status_code == 200, result.text
        assert total >= 0.5
        env.market.discard(result.json()['token'])

    asyncio.run(scenario())


def test_slow_preflight_keeps_failure_semantics(env):
    payload = make_zip()
    _serve_preflight(env, payload, digest='0' * 64)
    env.server.delay('/package.zip', 0.3)

    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'})
    assert response.status_code == 422
    assert response.json()['code'] == 'sha256_mismatch'
    if env.market.staging.exists():
        assert list(env.market.staging.iterdir()) == []


def test_preflight_stages_verified_zip_and_returns_lane_one_payload(env):
    payload = make_zip()
    _serve_preflight(env, payload)

    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'})
    assert response.status_code == 200, response.text
    result = response.json()
    assert result['action'] == 'install'
    assert result['plugin'] == {
        'id': 'market_official', 'name': 'Market Plugin',
        'version': '1.1.0', 'description': 'A test package',
    }
    assert result['compatibility'] == {
        'ok': True, 'reasons': [], 'host_api': 18, 'requires': None,
    }
    assert result['installed'] is None
    assert result['token']

    staged, metadata = env.market.staged(result['token'])
    assert staged.read_bytes() == payload
    assert metadata['plugin_id'] == 'market_official'
    assert metadata['sha256'] == sha256(payload)
    assert metadata['size'] == len(payload)
    assert metadata['index_url'] == env.market.index_url

    env.market.discard(result['token'])
    with pytest.raises(MarketError):
        env.market.staged(result['token'])


def test_preflight_rejects_sha_mismatch(env):
    payload = make_zip()
    _serve_preflight(env, payload, digest='0' * 64)

    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'})
    assert response.status_code == 422
    assert response.json()['code'] == 'sha256_mismatch'
    assert 'SHA-256' in response.json()['detail']
    if env.market.staging.exists():
        assert list(env.market.staging.iterdir()) == []


def test_preflight_rejects_package_id_and_version_mismatch(env):
    payload = make_zip(plugin_id='other_plugin')
    _serve_preflight(env, payload)
    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'})
    assert response.status_code == 422
    assert response.json()['code'] == 'manifest_invalid'
    assert 'ID' in response.json()['detail']

    payload = make_zip(version='9.9.9')
    _serve_preflight(env, payload)
    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'})
    assert response.status_code == 422
    assert response.json()['code'] == 'manifest_invalid'
    assert '版本' in response.json()['detail']


def test_preflight_reports_unknown_runtime_compatibility(env):
    payload = make_zip(requires_python='>=99')
    _serve_preflight(env, payload)
    assert env.client.get('/api/sakura/market').json()['entries'][0]['compatibility']['ok'] is True

    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'})
    assert response.status_code == 200, response.text
    result = response.json()
    assert result['compatibility']['ok'] is False
    assert result['compatibility']['requires'] == '>=99'
    assert 'Python' in result['compatibility']['reasons'][0]
    env.market.discard(result['token'])


def test_fallback_uses_configured_plugin_interpreter(env, monkeypatch):
    monkeypatch.setattr(sakura_market, '_runtime', lambda: runtime_for('3.10.21'))
    payload = make_zip(
        requires_python='>=3.10,<3.11',
        extra=(('market_official.cpython-310-x86_64-linux-gnu.so', b'x'),))
    _serve_preflight(env, payload)

    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'})
    assert response.status_code == 200, response.text
    result = response.json()
    assert result['compatibility']['ok'] is True
    assert result['compatibility']['requires'] == '>=3.10,<3.11'
    env.market.discard(result['token'])


def test_fallback_accepts_one_matching_multi_arch_build(env, monkeypatch):
    monkeypatch.setattr(sakura_market, '_runtime',
                        lambda: runtime_for('3.10.21', machine='aarch64'))
    payload = make_zip(extra=(
        ('market_official.cpython-310-aarch64-linux-gnu.so', b'x'),
        ('market_official.cpython-310-x86_64-linux-gnu.so', b'y'),
    ))
    _serve_preflight(env, payload)

    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'})
    assert response.status_code == 200, response.text
    assert response.json()['compatibility']['ok'] is True
    env.market.discard(response.json()['token'])


def test_fallback_reports_architecture_and_abi_separately(env, monkeypatch):
    payload = make_zip(extra=(
        ('market_official.cpython-310-aarch64-linux-gnu.so', b'x'),))
    _serve_preflight(env, payload)

    monkeypatch.setattr(sakura_market, '_runtime',
                        lambda: runtime_for('3.10.21', machine='x86_64'))
    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'})
    assert response.status_code == 200, response.text
    reasons = response.json()['compatibility']['reasons']
    assert any('aarch64' in reason and 'x86_64' in reason for reason in reasons)
    env.market.discard(response.json()['token'])

    monkeypatch.setattr(sakura_market, '_runtime',
                        lambda: runtime_for('3.12.10', machine='x86_64'))
    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'})
    assert response.status_code == 200, response.text
    reasons = response.json()['compatibility']['reasons']
    assert any('cp310' in reason and 'cp312' in reason for reason in reasons)
    env.market.discard(response.json()['token'])


def test_preflight_reports_manifest_host_api_failure(env):
    payload = make_zip(host_api_version=17)
    _serve_preflight(env, payload)

    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'})
    assert response.status_code == 200, response.text
    result = response.json()
    assert result['compatibility']['ok'] is False
    assert result['compatibility']['host_api'] == 17
    assert 'Host API' in result['compatibility']['reasons'][0]
    env.market.discard(result['token'])


def test_preflight_reports_installed_update_action(env):
    payload = make_zip()
    install_package(env.host, 'market_official', '1.0.0')
    _serve_preflight(env, payload)

    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'})
    assert response.status_code == 200, response.text
    result = response.json()
    assert result['action'] == 'update'
    assert result['installed'] == {'version': '1.0.0', 'enabled': False}
    env.market.discard(result['token'])


def test_preflight_requires_index_version_and_allowed_download_host(env):
    payload = make_zip()
    _serve_preflight(env, payload)
    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '0.1.0'})
    assert response.status_code == 409
    assert response.json()['code'] == 'market_version_not_found'

    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0',
        'download_url': 'http://evil.invalid/package.zip'})
    assert response.status_code == 422
    assert response.json()['code'] == 'invalid_request'

    _serve_preflight(env, payload, download_url='http://evil.invalid/package.zip')
    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'})
    assert response.status_code == 502
    assert response.json()['code'] == 'download_source_rejected'
    assert '下载地址' in response.json()['detail']
    assert '/package.zip' not in env.server.requests


def test_preflight_rejects_redirect_to_unlisted_host(env):
    payload = make_zip()
    env.server.routes['/redirect.zip'] = (
        302, {'Location': 'http://evil.invalid/package.zip'}, b'')
    _serve_preflight(env, payload, download_url=env.server.url('/redirect.zip'))
    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'})
    assert response.status_code == 502
    assert response.json()['code'] == 'download_source_rejected'
    assert '允许' in response.json()['detail']


def test_preflight_uses_lane_one_staging_when_available(env, monkeypatch):
    payload = make_zip()
    seen = {}

    class FakeInstaller:
        def __init__(self, host):
            seen['host'] = host

        def preflight(self, archive):
            with zipfile.ZipFile(io.BytesIO(archive)) as package:
                seen['names'] = package.namelist()
                manifest = json.loads(package.read('market_official/manifest.json'))
            return {
                'token': 'lane-one-token', 'action': 'install',
                'plugin': {'id': manifest['plugin_id'], 'name': manifest['display_name'],
                           'version': manifest['version'], 'description': ''},
                'compatibility': {'ok': True, 'reasons': [],
                                  'host_api': 18, 'requires': None},
                'installed': None,
            }

    module = types.ModuleType('javsp_web.sakura_install')
    module.SakuraInstaller = FakeInstaller
    monkeypatch.setitem(sys.modules, 'javsp_web.sakura_install', module)
    _serve_preflight(env, payload)

    response = env.client.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'})
    assert response.status_code == 200, response.text
    assert response.json()['token'] == 'lane-one-token'
    assert seen['host'] is env.host
    assert 'market_official/manifest.json' in seen['names']
    assert 'market_official/__init__.py' in seen['names']


def test_market_requires_admin(env):
    _serve_preflight(env, make_zip())
    app = FastAPI()
    app.include_router(discovery_api.router)
    app.dependency_overrides[current_user] = lambda: {'username': 'bob', 'role': 'operator'}
    operator = TestClient(app)
    response = operator.get('/api/sakura/market')
    assert response.status_code == 403
    assert response.json()['code'] == 'forbidden'
    response = operator.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'})
    assert response.status_code == 403
    assert response.json()['code'] == 'forbidden'

    app_without_override = FastAPI()
    app_without_override.include_router(discovery_api.router)
    anonymous = TestClient(app_without_override)
    assert anonymous.get('/api/sakura/market').status_code == 401
    assert anonymous.post('/api/sakura/market/install/preflight', json={
        'plugin_id': 'market_official', 'version': '1.1.0'}).status_code == 401
