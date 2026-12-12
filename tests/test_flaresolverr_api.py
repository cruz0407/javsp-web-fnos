import json
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import yaml
from fastapi.testclient import TestClient
from javsp_web import server, storage
sys.path.insert(0, str(storage.VENDOR_DIR))


class BrowserApiTests(unittest.TestCase):
    def setUp(self):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        previous = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(previous):
                self.enterContext(patch.object(storage, name, directory / value.relative_to(previous)))
        storage.ensure_seed_data()
        overrides = dict(server.app.dependency_overrides)
        self.addCleanup(lambda: (server.app.dependency_overrides.clear(), server.app.dependency_overrides.update(overrides)))
        server.app.dependency_overrides[server.current_user] = lambda: {'username':'admin','role':'admin'}
        self.client = self.enterContext(TestClient(server.app))

    def test_diagnostic_requires_administrator(self):
        server.app.dependency_overrides[server.current_user] = lambda: {'username':'op','role':'operator'}
        self.assertEqual(self.client.post('/api/presets/network/flaresolverr-test', json={}).status_code, 403)

    def test_admin_can_test_unsaved_service_endpoint(self):
        from javsp import flaresolverr
        with patch.object(flaresolverr, 'health', return_value={'ok':True,'version':'test'}) as health:
            result = self.client.post('/api/presets/network/flaresolverr-test', json={'url':'http://solver:8191'})
        self.assertEqual(result.status_code, 200)
        self.assertEqual(result.json()['version'], 'test')
        health.assert_called_once_with('http://solver:8191/v1')

    def test_service_endpoint_credentials_are_rejected_without_echo(self):
        result = self.client.post('/api/presets/network/flaresolverr-test', json={'url':'http://user:TOPSECRET@solver:8191'})
        self.assertEqual(result.status_code, 400)
        self.assertNotIn('TOPSECRET', result.text)

    def test_crawler_test_uses_chosen_preset_configuration(self):
        storage.save_preset({'id':'browser','name':'browser','mode':'form','form':{'network':{
            'flaresolverr_enabled':True,'flaresolverr_url':'http://solver:8191/v1','flaresolverr_timeout':15}}})
        captured = {}
        def run(args, **kwargs):
            captured.update(yaml.safe_load(Path(args[args.index('-c', 3) + 1]).read_text(encoding='utf-8')))
            return SimpleNamespace(stdout=(server._CRAWLER_TEST_MARKER + json.dumps({'data':{},'error':''})).encode())
        with patch.object(server.subprocess, 'run', side_effect=run):
            result = self.client.post('/api/crawler-config/test', json={'name':'javdbfix','input_value':'TEST-001','preset_id':'browser'})
        self.assertEqual(result.status_code, 200)
        self.assertTrue(captured['network']['flaresolverr_enabled'])
        self.assertEqual(captured['network']['flaresolverr_timeout'], 15)

    def test_unknown_test_preset_is_reported(self):
        result = self.client.post('/api/crawler-config/test', json={'name':'javdb','input_value':'TEST-001','preset_id':'missing'})
        self.assertEqual(result.status_code, 404)

    def test_crawler_test_budget_accounts_for_browser_wait(self):
        storage.save_preset({'id':'browser-budget','name':'browser-budget','mode':'form','form':{'network':{
            'flaresolverr_enabled':True,'flaresolverr_url':'http://solver:8191/v1','flaresolverr_timeout':60}}})
        captured={}
        def run(args,**kwargs):
            captured.update(kwargs)
            return SimpleNamespace(stdout=(server._CRAWLER_TEST_MARKER+json.dumps({'data':{},'error':''})).encode())
        with patch.object(server.subprocess,'run',side_effect=run):
            result=self.client.post('/api/crawler-config/test',json={'name':'javdbfix','input_value':'TEST-001','preset_id':'browser-budget'})
        self.assertEqual(result.status_code,200)
        self.assertEqual(captured['timeout'],240)

    def test_manual_test_receives_capability_and_extended_bounded_timeout_then_revokes(self):
        from javsp_web.browser_manager import manager
        storage.save_preset({'id':'manual','name':'manual','mode':'form','form':{'network':{
            'manual_browser_enabled':True,'manual_browser_timeout':60}}})
        captured={}
        def run(args,**kwargs):
            captured.update(kwargs)
            return SimpleNamespace(stdout=(server._CRAWLER_TEST_MARKER+json.dumps({'data':{},'error':''})).encode())
        with patch.object(server.subprocess,'run',side_effect=run):
            result=self.client.post('/api/crawler-config/test',json={'name':'javdbfix','input_value':'TEST-001','preset_id':'manual'})
        self.assertEqual(result.status_code,200)
        self.assertEqual(captured['timeout'],220)
        token=captured['env']['JAVSP_MANUAL_BROWSER_TOKEN']
        with self.assertRaises(ValueError):manager._scope(token)


if __name__ == '__main__': unittest.main()
