"""F03: operators can use presets but never read credentials stored in configuration."""
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import yaml
from fastapi.testclient import TestClient

from javsp_web import server, storage, tasks

SECRETS = ['proxy-pass-7731', 'sk-translate-9911', 'cookie-value-4410', 'baidu-app-5521', 'query-key-6612', 'global-pass-8842']


class ConfigAccessTests(unittest.TestCase):
    def setUp(self):
        directory = self.enterContext(tempfile.TemporaryDirectory(prefix='f03-config-'))
        previous = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(previous):
                self.enterContext(patch.object(storage, name, Path(directory) / value.relative_to(previous)))
        storage.ensure_seed_data()
        storage.write_config(yaml.safe_dump({
            'network': {'proxy_server': 'socks5://global:global-pass-8842@127.0.0.1:1080'},
        }))
        storage.save_preset({'id': 'form-secret', 'name': '表单预设', 'mode': 'form', 'task_concurrency': 2, 'form': {
            'network': {'proxy_server': 'http://user:proxy-pass-7731@proxy.local:8080'},
            'translator': {'engine': {'name': 'openai', 'url': 'https://api.example.com/v1?api_key=query-key-6612&model=x',
                                      'api_key': 'sk-translate-9911'}},
            'crawler': {'cookies': {'javdb': '_jdb_session=cookie-value-4410'}},
        }})
        storage.save_preset({'id': 'yaml-secret', 'name': 'YAML 预设', 'mode': 'yaml', 'content': yaml.safe_dump({
            'translator': {'engine': {'name': 'baidu', 'app_id': 'baidu-app-5521', 'api_key': 'sk-translate-9911'}},
            'network': {'retry': 5},
        })})
        self.client = self.enterContext(TestClient(server.app))
        previous_overrides = dict(server.app.dependency_overrides)
        self.addCleanup(lambda: (server.app.dependency_overrides.clear(), server.app.dependency_overrides.update(previous_overrides)))

    def as_role(self, role):
        server.app.dependency_overrides[server.current_user] = lambda: {'username': role, 'role': role}

    def assert_no_secret(self, text):
        for secret in SECRETS:
            self.assertNotIn(secret, text)

    def test_operator_preset_list_is_redacted_but_usable(self):
        self.as_role('operator')
        response = self.client.get('/api/presets')
        self.assertEqual(response.status_code, 200)
        self.assert_no_secret(response.text)
        presets = {item['id']: item for item in response.json()}
        self.assertEqual({'default', 'form-secret', 'yaml-secret'} <= set(presets), True)
        form = presets['form-secret']
        self.assertTrue(form['redacted'])
        self.assertEqual(form['name'], '表单预设')
        self.assertEqual(form['task_concurrency'], 2)
        self.assertEqual(form['form_values']['network']['proxy_server'], 'http://********@proxy.local:8080')
        self.assertEqual(form['form_values']['translator']['engine']['api_key'], '********')
        self.assertIn('api_key=********', form['form_values']['translator']['engine']['url'])
        self.assertIn('model=x', form['form_values']['translator']['engine']['url'])
        self.assertEqual(form['form_values']['crawler']['cookies']['javdb'], '********')
        # Non-secret settings stay visible so operators can understand a preset.
        self.assertEqual(presets['yaml-secret']['form_values']['network']['retry'], 5)
        self.assertEqual(yaml.safe_load(presets['yaml-secret']['content'])['translator']['engine']['name'], 'baidu')
        # Inherited global config secrets are masked as well.
        self.assertEqual(presets['yaml-secret']['form_values']['network']['proxy_server'], 'socks5://********@127.0.0.1:1080')

    def test_custom_fix_is_discoverable_and_switchable_with_built_in_default(self):
        self.as_role('admin')
        source = 'def parse_data(movie):\n    movie.title = "Custom title"\n'
        with patch.object(server, 'CUSTOM_CRAWLERS_DIR', storage.CUSTOM_CRAWLERS_DIR):
            names = self.client.get('/api/crawler-config/names').json()['crawlers']
            self.assertFalse({'javdbfix_v5', 'javlibfix_v4'} & {item['name'] for item in names})
            (storage.CUSTOM_CRAWLERS_DIR / 'javdbfix.py').write_text(source, encoding='utf-8')
            storage.ensure_seed_data()
            names = self.client.get('/api/crawler-config/names').json()['crawlers']
            entry = next(item for item in names if item['name'] == 'javdbfix')
            self.assertEqual(entry['kind'], 'built_in')
            self.assertTrue(entry['conflict'])
            self.assertTrue(entry['custom']['exists'])
            self.assertEqual(sum(item['name'] == 'javdbfix' for item in names), 1)
            response = self.client.get('/api/crawler-config/javdbfix')
            self.assertEqual(response.status_code, 200)
            self.assertNotEqual(response.json()['source'], source)
            self.assertEqual(response.json()['effective'], 'built_in')
            switched = self.client.put('/api/crawler-config/javdbfix/version', json={'choice': 'custom'})
            self.assertEqual(switched.status_code, 200)
            self.assertEqual(self.client.get('/api/crawler-config/javdbfix').json()['source'], source)
            switched = self.client.put('/api/crawler-config/javdbfix/version', json={'choice': 'auto'})
            self.assertEqual(switched.status_code, 200)
            response = self.client.get('/api/crawler-config/javdbfix')
            self.assertNotEqual(response.json()['source'], source)
            self.assertEqual(response.json()['effective'], 'built_in')

    def test_legacy_preset_migrates_in_order_without_changing_saved_yaml(self):
        self.as_role('admin')
        names = ['jav321', 'javlib', 'javbus', 'jabusfix', 'airav', 'javdb', 'javlib']
        expected = ['jav321fix', 'javlib', 'jabusfix', 'airavfix', 'javdbfix']
        content = yaml.safe_dump({'crawler': {'selection': {'normal': names}}})
        storage.save_preset({'id': 'old', 'name': 'Old', 'mode': 'yaml', 'content': content})
        for name in expected:
            (storage.CUSTOM_CRAWLERS_DIR / f'{name}.py').write_text('def parse_data(movie): pass\n', encoding='utf-8')
        preview = next(item for item in self.client.get('/api/presets').json() if item['id'] == 'old')
        runtime, _ = tasks._preset_config_data('old')
        self.assertEqual(runtime['crawler']['selection']['normal'], expected)
        self.assertEqual(preview['form_values']['crawler']['selection']['normal'], expected)
        with patch.object(tasks, 'DATA_DIR', storage.DATA_DIR):
            snapshot, _ = tasks._build_task_config('test-migration', '.', 'old')
        self.assertEqual(yaml.safe_load(snapshot.read_text(encoding='utf-8'))['crawler']['selection']['normal'], expected)
        converted = self.client.post('/api/presets/convert', json={'mode': 'yaml', 'content': preview['content']}).json()
        self.assertEqual(converted['form']['crawler']['selection']['normal'], expected)
        self.assertEqual(storage.get_preset('old')['content'], content)

    def test_new_catalog_retires_original_names_without_site_settings(self):
        self.as_role('admin')
        retired = {'airav', 'jav321', 'javbus', 'javdb'}
        available = {entry['name'] for entry in self.client.get('/api/crawlers').json()['crawlers']}
        self.assertTrue({'javlib', 'avsox', 'fanza'} <= available)
        self.assertFalse(retired & available)
        defaults = yaml.safe_load((storage.VENDOR_DIR / 'config.yml').read_text(encoding='utf-8'))
        self.assertFalse(retired & set().union(*defaults['crawler']['selection'].values()))

    def test_disabled_sources_are_filtered_in_legacy_preset_and_conversion(self):
        self.as_role('admin')
        disabled = {'airav', 'jav321', 'javbus', 'javdb'}
        storage.save_disabled_built_in_crawlers(disabled | {'jabusfix', 'javdbfix', 'airavfix', 'jav321fix'})
        config = {'crawler': {'selection': {'normal': [*sorted(disabled), 'javlibfix']}}}
        content = yaml.safe_dump(config)
        storage.save_preset({'id': 'old', 'name': 'Old', 'mode': 'yaml', 'content': content})
        runtime, _ = tasks._preset_config_data('old')
        self.assertEqual(runtime['crawler']['selection']['normal'], ['javlibfix'])
        for path in ('/api/crawlers', '/api/crawler-config', '/api/crawler-config/names'):
            result = self.client.get(path).json()
            self.assertEqual(set(result['retired_crawlers']), disabled)
            self.assertFalse(disabled & set(result['disabled_built_ins']))
            self.assertFalse(disabled & {item['name'] for item in result['crawlers']})
        for name in disabled:
            self.assertEqual(self.client.get(f'/api/crawler-config/{name}').status_code, 404)
            request = {'name': name, 'preset_id': 'old', 'input_value': 'TEST-001'}
            self.assertEqual(self.client.post('/api/crawler-config/test', json=request).status_code, 404)
        legacy = next(item for item in self.client.get('/api/presets').json() if item['id'] == 'old')
        self.assertEqual(legacy['form_values']['crawler']['selection']['normal'], ['javlibfix'])
        self.assertEqual(yaml.safe_load(legacy['content'])['crawler']['selection']['normal'], ['javlibfix'])
        self.assertTrue(any('javbus' in warning and 'jabusfix' in warning for warning in legacy['crawler_warnings']))
        self.assertEqual(storage.get_preset('old')['content'], content)
        for mode, payload in [('yaml', {'content': content}), ('form', {'form': config})]:
            converted = self.client.post('/api/presets/convert', json={'mode': mode, **payload})
            self.assertEqual(converted.status_code, 200)
            data = converted.json()
            result = data['form'] if mode == 'yaml' else yaml.safe_load(data['content'])
            self.assertEqual(result['crawler']['selection']['normal'], ['javlibfix'])
            saved = self.client.post('/api/presets', json={'name': mode, 'mode': mode, **payload})
            self.assertEqual(saved.status_code, 200)
            record = storage.get_preset(saved.json()['id'])
            result = record['form'] if mode == 'form' else yaml.safe_load(record['content'])
            self.assertEqual(result['crawler']['selection']['normal'], ['javlibfix'])
            updated = self.client.put(f"/api/presets/{record['id']}", json={'name': mode, 'mode': mode, **payload})
            self.assertEqual(updated.status_code, 200)
            self.assertEqual(updated.json()['form_values']['crawler']['selection']['normal'], ['javlibfix'])

    def test_copywriting_settings_save_convert_and_import_export(self):
        self.as_role('admin')
        form = {'copywriting': {'fetch': True, 'translate': True, 'copy_crawlers': ['dmm', 'jav321']}}
        saved = self.client.post('/api/presets', json={'name': '文案预设', 'mode': 'form', 'form': form, 'task_concurrency': 1})
        self.assertEqual(saved.status_code, 200, saved.text)
        preset_id = saved.json()['id']
        self.assertEqual(saved.json()['form_values']['copywriting'], {'fetch': True, 'translate': True, 'copy_crawlers': ['dmm', 'jav321']})
        exported = self.client.post('/api/presets/convert', json={'mode': 'form', 'form': form})
        self.assertEqual(exported.status_code, 200)
        self.assertEqual(yaml.safe_load(exported.json()['content'])['copywriting'], {'fetch': True, 'translate': True, 'copy_crawlers': ['dmm', 'jav321']})
        imported = self.client.post('/api/presets/convert', json={'mode': 'yaml', 'content': exported.json()['content']})
        self.assertEqual(imported.status_code, 200)
        self.assertEqual(imported.json()['form']['copywriting'], {'fetch': True, 'translate': True, 'copy_crawlers': ['dmm', 'jav321']})
        copied = self.client.post('/api/presets', json={'name': '导入副本', 'mode': 'yaml',
                                                        'content': exported.json()['content']})
        self.assertEqual(copied.status_code, 200, copied.text)
        self.assertEqual(copied.json()['form_values']['copywriting'], {'fetch': True, 'translate': True, 'copy_crawlers': ['dmm', 'jav321']})
        runtime, _ = tasks._preset_config_data(copied.json()['id'])
        self.assertEqual(runtime['copywriting'], {'fetch': True, 'translate': True, 'copy_crawlers': ['dmm', 'jav321']})
        updated = self.client.put(f'/api/presets/{preset_id}', json={
            'name': '文案预设', 'mode': 'form', 'form': {'copywriting': {'fetch': True, 'translate': False, 'copy_crawlers': ['dmm', 'jav321']}},
            'task_concurrency': 1})
        self.assertEqual(updated.status_code, 200, updated.text)
        self.assertEqual(updated.json()['form_values']['copywriting'], {'fetch': True, 'translate': False, 'copy_crawlers': ['dmm', 'jav321']})
        # Operators may read the non-secret copy choices, but never save presets.
        self.as_role('operator')
        presets = {item['id']: item for item in self.client.get('/api/presets').json()}
        self.assertEqual(presets[preset_id]['form_values']['copywriting'], {'fetch': True, 'translate': False, 'copy_crawlers': ['dmm', 'jav321']})
        self.assertFalse(presets[preset_id].get('redacted') and 'copywriting' not in presets[preset_id]['form_values'])
        self.assertEqual(self.client.put(f'/api/presets/{preset_id}', json={
            'name': 'x', 'mode': 'form', 'form': form}).status_code, 403)
        # Existing presets without the section inherit the disabled defaults.
        default = presets['default']
        self.assertEqual(default['form_values']['copywriting'], {'fetch': False, 'translate': False, 'copy_crawlers': ['dmm', 'jav321']})
        self.as_role('admin')
        invalid = self.client.post('/api/presets', json={
            'name': '缺少抓取', 'mode': 'form', 'form': {'copywriting': {'fetch': False, 'translate': True}}})
        self.assertEqual(invalid.status_code, 400)
        self.assertIn('先启用抓取', invalid.text)

    def test_translation_engine_chain_migrates_old_presets_and_round_trips(self):
        self.as_role('admin')
        fields = {'title': True, 'plot': True}
        storage.save_preset({'id': 'old-google', 'name': '旧 Google', 'mode': 'form', 'form': {
            'translator': {'engine': {'name': 'google'}, 'fields': fields}}})
        storage.save_preset({'id': 'old-off', 'name': '旧关闭', 'mode': 'form', 'form': {
            'translator': {'engine': None, 'fields': fields}}})
        storage.save_preset({'id': 'old-yaml', 'name': '旧 YAML', 'mode': 'yaml', 'content': yaml.safe_dump({
            'translator': {'engine': {'name': 'mymemory'}, 'fields': fields}})})
        expected = {'old-google': ['google'], 'old-off': [], 'old-yaml': ['mymemory']}
        for preset_id, names in expected.items():
            with self.subTest(preset_id=preset_id):
                runtime, _ = tasks._preset_config_data(preset_id)
                self.assertEqual([item['name'] for item in runtime['translator']['translation_engines']], names)
                preview = next(item for item in self.client.get('/api/presets').json() if item['id'] == preset_id)
                self.assertEqual([item['name'] for item in preview['form_values']['translator']['translation_engines']], names)
        converted = self.client.post('/api/presets/convert', json={
            'mode': 'yaml', 'content': storage.get_preset('old-yaml')['content']})
        self.assertEqual([item['name'] for item in converted.json()['form']['translator']['translation_engines']],
                         ['mymemory'])
        form = {'translator': {'translation_engines': [{'name': 'mymemory'}, {'name': 'google'}],
                               'fields': fields}}
        saved = self.client.post('/api/presets', json={'name': '新梯队', 'mode': 'form', 'form': form})
        self.assertEqual(saved.status_code, 200, saved.text)
        self.assertEqual([item['name'] for item in saved.json()['form_values']['translator']['translation_engines']],
                         ['mymemory', 'google'])
        runtime, _ = tasks._preset_config_data(saved.json()['id'])
        self.assertEqual([item['name'] for item in runtime['translator']['translation_engines']],
                         ['mymemory', 'google'])
        exported = self.client.post('/api/presets/convert', json={'mode': 'form', 'form': form}).json()
        self.assertEqual([item['name'] for item in yaml.safe_load(exported['content'])['translator']['translation_engines']],
                         ['mymemory', 'google'])
        imported = self.client.post('/api/presets/convert', json={
            'mode': 'yaml', 'content': exported['content']}).json()
        self.assertEqual([item['name'] for item in imported['form']['translator']['translation_engines']],
                         ['mymemory', 'google'])

    def test_operator_cannot_read_raw_config_or_crawler_source(self):
        self.as_role('operator')
        self.assertEqual(self.client.get('/api/config').status_code, 403)
        self.assertEqual(self.client.get('/api/crawler-config/javbus').status_code, 403)
        names = self.client.get('/api/crawler-config/names')
        self.assertEqual(names.status_code, 200)
        self.assertNotIn('source', json.dumps(names.json()))

    def test_operator_convert_does_not_reveal_base_config(self):
        self.as_role('operator')
        reply = self.client.post('/api/presets/convert', json={'mode': 'yaml', 'content': 'network:\n  retry: 4\n'})
        self.assertEqual(reply.status_code, 200)
        self.assert_no_secret(reply.text)
        self.assertEqual(reply.json()['form']['network']['retry'], 4)
        reply = self.client.post('/api/presets/convert', json={'mode': 'form', 'form': {'network': {'retry': 3}}})
        self.assertEqual(reply.status_code, 200)
        self.assert_no_secret(reply.text)

    def test_operator_cannot_write_presets_or_config(self):
        self.as_role('operator')
        self.assertEqual(self.client.put('/api/config', json={'content': 'a: 1'}).status_code, 403)
        self.assertEqual(self.client.post('/api/presets', json={'name': 'x', 'mode': 'form', 'form': {}}).status_code, 403)

    def test_admin_still_reads_full_configuration(self):
        self.as_role('admin')
        presets = self.client.get('/api/presets')
        self.assertIn('sk-translate-9911', presets.text)
        self.assertIn('proxy-pass-7731', presets.text)
        self.assertNotIn('redacted', presets.text)
        config = self.client.get('/api/config')
        self.assertEqual(config.status_code, 200)
        self.assertIn('global-pass-8842', config.text)
        self.assertEqual(self.client.get('/api/crawler-config/javlib').status_code, 200)

    def test_redaction_helpers(self):
        value = {'cookies': {'a': ['x', {'b': 'y'}]}, 'enabled': True, 'token': None, 'password': '', 'retry': 3}
        self.assertEqual(server._redact_config(value), {'cookies': {'a': ['********', {'b': '********'}]}, 'enabled': True,
                                                       'token': None, 'password': '', 'retry': 3})
        self.assertEqual(server._redacted_yaml('not: [valid'), '')
        self.assertEqual(server._redacted_yaml('- list'), '')


if __name__ == '__main__':
    unittest.main()
