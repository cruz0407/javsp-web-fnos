"""Admin web configuration for mounted SakuraMedia plugins."""
from __future__ import annotations

import hashlib
import json
from pathlib import Path
import sys

from fastapi import FastAPI
from fastapi.testclient import TestClient
import pytest

from javsp_web import discovery_api
from javsp_web.auth import current_user
from javsp_web.sakura_host import SakuraHost


SETTINGS_PLUGIN = '''
from pydantic import BaseModel, SecretStr
from typing import Literal

from src.plugins import (PluginExtension, PluginRankingBoard, PluginRankingSource,
                         PluginRegistration)


class Settings(BaseModel):
    label: str = 'Default'
    limit: int = 3
    mode: Literal['fast', 'full'] = 'fast'
    api_key: SecretStr | None = None


def register(context):
    label = context.settings.get('label') or 'Default'
    return PluginRegistration(
        plugin_id='settings_plugin', display_name='Settings Plugin', version='1.0',
        extensions=(PluginExtension(key='discovery.ranking_source', data=PluginRankingSource(
            source_key='settings', name=label,
            boards=[PluginRankingBoard(key='board', name='Board', supported_periods=['all'],
                                       fetch_numbers=lambda period: ['TEST-001'])])),))
'''

JSON_PLUGIN = '''
import hashlib

from src.plugins import (PluginExtension, PluginRankingBoard, PluginRankingSource,
                         PluginRegistration)


def register(context):
    token = str(context.settings.get('token') or '')
    marker = hashlib.sha256(token.encode()).hexdigest()[:8] if token else 'none'
    return PluginRegistration(
        plugin_id='json_plugin', display_name='JSON Plugin', version='0.5',
        extensions=(PluginExtension(key='discovery.ranking_source', data=PluginRankingSource(
            source_key='json', name=f'JSON-{marker}',
            boards=[PluginRankingBoard(key='board', name='Board', supported_periods=['all'],
                                       fetch_numbers=lambda period: ['TEST-002'])])),))
'''

BROKEN_PLUGIN = '''
def register(context):
    return None
'''


def write_package(root, plugin_id, manifest, source):
    package = root / plugin_id
    package.mkdir(parents=True)
    (package / 'manifest.json').write_text(json.dumps(manifest), encoding='utf8')
    (package / '__init__.py').write_text(source, encoding='utf8')
    return package


@pytest.fixture
def host(tmp_path, monkeypatch):
    if sys.platform != 'linux':
        from javsp_web import sakura_host
        monkeypatch.setattr(sakura_host, '_worker_command', lambda: [
            sys.executable, '-I', '-B', '-c',
            'import sys; sys.path.insert(0, sys.argv.pop(1)); import sakura_worker as w; '
            'w.isolate = lambda *args: None; w.main()',
            str(Path(sakura_host.__file__).parent),
        ])
    root = tmp_path / 'packages'
    root.mkdir()
    data = tmp_path / 'host'
    data.mkdir()
    return SakuraHost(data, root=root, timeout=5.0)


@pytest.fixture
def client(host, monkeypatch):
    monkeypatch.setattr(discovery_api, 'plugin_host', host)
    app = FastAPI()
    app.include_router(discovery_api.router)
    app.dependency_overrides[current_user] = lambda: {'username': 'admin', 'role': 'admin'}
    return TestClient(app)


def add_settings_plugin(host):
    write_package(host.root, 'settings_plugin', {
        'plugin_id': 'settings_plugin', 'display_name': 'Settings Plugin',
        'version': '1.0', 'host_api_version': 18, 'settings_model': 'Settings',
    }, SETTINGS_PLUGIN)


def add_json_plugin(host):
    write_package(host.root, 'json_plugin', {
        'plugin_id': 'json_plugin', 'display_name': 'JSON Plugin',
        'version': '0.5', 'host_api_version': 18,
    }, JSON_PLUGIN)


def add_incompatible_plugin(host):
    write_package(host.root, 'legacy_plugin', {
        'plugin_id': 'legacy_plugin', 'display_name': 'Legacy Plugin',
        'version': '0.1', 'host_api_version': 17,
    }, BROKEN_PLUGIN)


def seed_config(host):
    host.config.write_text(json.dumps({
        'settings_plugin': {
            'ranking': True, 'network': False,
            'settings': {'label': 'Legacy', 'limit': 7, 'api_key': 'old-secret', 'legacy': 'keep'},
        },
        'json_plugin': {
            'ranking': False,
            'settings': {'feed': 'https://example.invalid/chart', 'note': 'old',
                         'token': 'json-secret-token'},
        },
        'other_plugin': {'metadata': True, 'settings': {'token': 'other-secret'}},
    }), encoding='utf8')


def get_detail(client, plugin_id='settings_plugin'):
    response = client.get(f'/api/sakura/plugins/{plugin_id}')
    assert response.status_code == 200, response.text
    return response.json()


def save(client, plugin_id, revision, **body):
    payload = {'revision': revision, 'settings_mode': 'merge', **body}
    return client.put(f'/api/sakura/plugins/{plugin_id}', json=payload)


def test_empty_mount_reports_directory_and_required_files(client, host):
    response = client.get('/api/sakura/plugins')
    assert response.status_code == 200
    payload = response.json()
    assert payload['plugins'] == []
    assert payload['root'] == str(host.root)
    assert payload['config_file'] == str(host.config)
    assert payload['required_files'] == ['manifest.json', '__init__.py']
    assert payload['revision'] == ''


def test_list_shows_mounted_compatibility_and_config(client, host):
    add_settings_plugin(host)
    add_json_plugin(host)
    add_incompatible_plugin(host)
    (host.root / 'missing_files').mkdir()
    (host.root / 'missing_files' / 'manifest.json').write_text('{}', encoding='utf8')
    seed_config(host)

    payload = client.get('/api/sakura/plugins').json()
    plugins = {item['id']: item for item in payload['plugins']}
    assert set(plugins) == {'settings_plugin', 'json_plugin', 'legacy_plugin', 'missing_files', 'other_plugin'}

    settings = plugins['settings_plugin']
    assert settings['compatible'] is True
    assert settings['configured'] is True
    assert settings['capabilities']['ranking'] is True
    assert settings['capabilities']['metadata'] is False
    assert settings['config']['ranking'] is True
    assert settings['diagnostics']['boards'][0]['name'] == 'Legacy · Board'

    legacy = plugins['legacy_plugin']
    assert legacy['compatible'] is False
    assert 'Host API 版本不匹配' in legacy['error']

    missing = plugins['missing_files']
    assert missing['compatible'] is False
    assert missing['missing_files'] == ['__init__.py']

    orphan = plugins['other_plugin']
    assert orphan['mounted'] is False
    assert orphan['configured'] is True
    assert '插件目录不存在' in orphan['error']


def test_orphan_config_hides_settings(client, host):
    seed_config(host)
    detail = get_detail(client, 'other_plugin')
    assert detail['settings'] == {}
    assert detail['settings_hidden'] is True
    assert 'other-secret' not in json.dumps(detail)


def test_detail_redacts_declared_secrets_and_exposes_schema(client, host):
    add_settings_plugin(host)
    seed_config(host)
    detail = get_detail(client)
    assert detail['sensitive'] == ['api_key']
    assert detail['sensitive_set'] == ['api_key']
    assert 'api_key' not in detail['settings']
    assert detail['settings']['legacy'] == 'keep'
    assert 'old-secret' not in json.dumps(detail)
    schema = detail['settings_schema']['properties']['api_key']
    assert schema['x-sensitive'] is True
    assert 'default' not in schema
    assert detail['settings_schema']['properties']['limit']['default'] == 3


def test_save_readback_keeps_other_entries_and_takes_effect(client, host):
    add_settings_plugin(host)
    add_json_plugin(host)
    seed_config(host)
    detail = get_detail(client)
    response = save(client, 'settings_plugin', detail['revision'], ranking=True, network=True,
                    settings={'label': 'New', 'limit': 9, 'mode': 'full', 'api_key': 'new-secret'})
    assert response.status_code == 200, response.text
    saved = response.json()
    assert saved['config']['ranking'] is True and saved['config']['network'] is True

    on_disk = json.loads(host.config.read_text(encoding='utf8'))
    assert on_disk['settings_plugin']['settings'] == {
        'label': 'New', 'limit': 9, 'mode': 'full', 'api_key': 'new-secret', 'legacy': 'keep',
    }
    assert on_disk['json_plugin'] == {
        'ranking': False,
        'settings': {'feed': 'https://example.invalid/chart', 'note': 'old',
                     'token': 'json-secret-token'},
    }
    assert on_disk['other_plugin'] == {'metadata': True, 'settings': {'token': 'other-secret'}}

    # The next host call uses the saved settings without a restart.
    described = host.describe('settings_plugin')
    assert described['boards'][0]['name'] == 'New · Board'

    detail = get_detail(client)
    assert 'new-secret' not in json.dumps(detail)
    assert detail['sensitive_set'] == ['api_key']
    assert detail['settings']['label'] == 'New' and detail['settings']['legacy'] == 'keep'


def test_blank_secret_is_kept_and_explicit_value_replaces(client, host):
    add_settings_plugin(host)
    seed_config(host)
    revision = get_detail(client)['revision']
    response = save(client, 'settings_plugin', revision, ranking=True,
                    settings={'label': 'Keep', 'api_key': ''})
    assert response.status_code == 200, response.text
    stored = json.loads(host.config.read_text(encoding='utf8'))['settings_plugin']['settings']
    assert stored['api_key'] == 'old-secret' and stored['label'] == 'Keep'

    revision = get_detail(client)['revision']
    response = save(client, 'settings_plugin', revision, ranking=True,
                    settings={'api_key': 'replaced'})
    assert response.status_code == 200, response.text
    stored = json.loads(host.config.read_text(encoding='utf8'))['settings_plugin']['settings']
    assert stored['api_key'] == 'replaced' and stored['legacy'] == 'keep'


def test_declared_capability_and_field_types_are_enforced(client, host):
    add_settings_plugin(host)
    seed_config(host)
    revision = get_detail(client)['revision']
    response = save(client, 'settings_plugin', revision, metadata=True, settings={'label': 'A'})
    assert response.status_code == 422
    assert '未声明元数据能力' in response.json()['detail']

    revision = get_detail(client)['revision']
    response = save(client, 'settings_plugin', revision, ranking=True, settings={'limit': 'bad'})
    assert response.status_code == 422
    assert '自定义设置无效' in response.json()['detail']
    assert 'limit' in response.json()['detail']

    response = save(client, 'settings_plugin', revision, ranking=True, settings=[])
    assert response.status_code == 422

    response = client.put('/api/sakura/plugins/Bad.ID',
                          json={'revision': '', 'metadata': False, 'settings': {}})
    assert response.status_code == 422


def test_unregistered_compatible_plugin_can_be_configured_but_incompatible_cannot(client, host):
    add_settings_plugin(host)
    add_incompatible_plugin(host)
    payload = client.get('/api/sakura/plugins').json()
    assert {item['id'] for item in payload['plugins']} == {'settings_plugin', 'legacy_plugin'}
    settings = next(item for item in payload['plugins'] if item['id'] == 'settings_plugin')
    assert settings['configured'] is False and settings['compatible'] is True

    response = save(client, 'settings_plugin', payload['revision'], ranking=True,
                    settings={'label': 'Created', 'api_key': 'created-secret'})
    assert response.status_code == 200, response.text
    on_disk = json.loads(host.config.read_text(encoding='utf8'))
    assert on_disk['settings_plugin']['ranking'] is True
    assert on_disk['settings_plugin']['settings']['label'] == 'Created'

    revision = client.get('/api/sakura/plugins').json()['revision']
    response = save(client, 'legacy_plugin', revision, settings={})
    assert response.status_code == 422
    assert '插件不兼容' in response.json()['detail']


def test_json_object_editor_hides_values_and_merges_updates(client, host):
    add_settings_plugin(host)
    add_json_plugin(host)
    seed_config(host)
    detail = get_detail(client, 'json_plugin')
    assert detail['settings_schema'] is None
    assert detail['sensitive'] == []
    assert detail['settings'] == {}
    assert detail['settings_hidden'] is True
    assert detail['settings_summary']['field_count'] == 3
    assert detail['settings_summary']['types'] == {'string': 3}
    assert 'json-secret-token' not in json.dumps(detail)
    assert 'https://example.invalid/chart' not in json.dumps(detail)
    listing = client.get('/api/sakura/plugins').json()
    assert 'json-secret-token' not in json.dumps(listing)

    response = client.put('/api/sakura/plugins/json_plugin', json={
        'revision': detail['revision'], 'ranking': False, 'settings_mode': 'replace',
        'settings': {'feed': 'https://example.invalid/replaced'},
    })
    assert response.status_code == 422
    assert '只能合并' in response.json()['detail']
    unchanged = json.loads(host.config.read_text(encoding='utf8'))['json_plugin']['settings']
    assert unchanged == {'feed': 'https://example.invalid/chart', 'note': 'old',
                         'token': 'json-secret-token'}

    revision = get_detail(client, 'json_plugin')['revision']
    response = client.put('/api/sakura/plugins/json_plugin', json={
        'revision': revision, 'ranking': False, 'settings_mode': 'merge',
        'settings': {'note': 'updated'},
    })
    assert response.status_code == 200, response.text
    assert 'json-secret-token' not in json.dumps(response.json())
    stored = json.loads(host.config.read_text(encoding='utf8'))
    assert stored['json_plugin']['settings'] == {
        'feed': 'https://example.invalid/chart', 'note': 'updated',
        'token': 'json-secret-token',
    }
    assert stored['settings_plugin']['settings']['api_key'] == 'old-secret'
    assert stored['other_plugin'] == {'metadata': True, 'settings': {'token': 'other-secret'}}

    revision = get_detail(client, 'json_plugin')['revision']
    response = client.put('/api/sakura/plugins/json_plugin', json={
        'revision': revision, 'ranking': False, 'settings_mode': 'merge',
        'settings': {'token': 'new-json-token'},
    })
    assert response.status_code == 200, response.text
    assert 'new-json-token' not in json.dumps(response.json())
    stored = json.loads(host.config.read_text(encoding='utf8'))['json_plugin']['settings']
    assert stored == {'feed': 'https://example.invalid/chart', 'note': 'updated',
                      'token': 'new-json-token'}

    marker = hashlib.sha256(b'new-json-token').hexdigest()[:8]
    described = host.describe('json_plugin')
    assert described['boards'][0]['name'] == f'JSON-{marker} · Board'
    refreshed = get_detail(client, 'json_plugin')
    assert 'new-json-token' not in json.dumps(refreshed)
    assert refreshed['settings'] == {} and refreshed['settings_hidden'] is True


def test_stale_revision_is_rejected(client, host):
    add_settings_plugin(host)
    seed_config(host)
    revision = get_detail(client)['revision']
    assert save(client, 'settings_plugin', revision, ranking=True, settings={'label': 'One'}).status_code == 200
    response = save(client, 'settings_plugin', revision, ranking=True, settings={'label': 'Two'})
    assert response.status_code == 409
    assert '刷新' in response.json()['detail']

    current = get_detail(client)['revision']
    assert save(client, 'settings_plugin', current, ranking=True, settings={'label': 'Two'}).status_code == 200


def test_admin_only_and_login_required(host, monkeypatch):
    add_settings_plugin(host)
    seed_config(host)
    monkeypatch.setattr(discovery_api, 'plugin_host', host)
    app = FastAPI()
    app.include_router(discovery_api.router)

    anonymous = TestClient(app)
    assert anonymous.get('/api/sakura/plugins').status_code == 401
    assert anonymous.put('/api/sakura/plugins/settings_plugin', json={'revision': ''}).status_code == 401

    app.dependency_overrides[current_user] = lambda: {'username': 'bob', 'role': 'operator'}
    operator = TestClient(app)
    assert operator.get('/api/sakura/plugins').status_code == 403
    assert operator.put('/api/sakura/plugins/settings_plugin', json={'revision': ''}).status_code == 403
