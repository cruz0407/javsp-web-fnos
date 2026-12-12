from __future__ import annotations

import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from fastapi import FastAPI
from fastapi.testclient import TestClient

from javsp_web import copy_crawlers, server
from javsp_web.auth import current_user


class CopyCrawlerCatalogTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.custom = self.root / 'crawlers'
        self.custom.mkdir()
        self.custom.joinpath('plot_custom.py').write_text(
            'def parse_data(movie):\n    movie.plot = "简介"\n', encoding='utf-8')
        self.custom.joinpath('title_only.py').write_text(
            'def parse_data(movie):\n    movie.title = "标题"\n', encoding='utf-8')
        self.custom_paths = {path.stem: path for path in self.custom.glob('*.py')}
        self.built_ins = {
            'airavfix': self.root / 'airavfix.py',
            'jav321fix': self.root / 'jav321fix.py',
            'javlibfix': self.root / 'javlibfix.py',
            'fanza': self.root / 'fanza.py',
        }
        for name, path in self.built_ins.items():
            body = 'def parse_data(movie):\n    movie.plot = "内置简介"\n' if name in {'jav321fix', 'fanza'} \
                else 'def parse_data(movie):\n    movie.title = "内置标题"\n'
            path.write_text(body, encoding='utf-8')

    def test_legacy_defaults_and_saved_order(self):
        self.assertEqual(copy_crawlers.resolve_copy_crawlers(None), ['dmm', 'jav321'])
        self.assertEqual(copy_crawlers.resolve_copy_crawlers(['airavfix', 'dmm', 'airavfix', '']),
                         ['airavfix', 'dmm'])
        self.assertEqual(copy_crawlers.resolve_copy_crawlers([]), [])

    def test_catalog_includes_available_fix_custom_and_disabled_entries(self):
        sources = copy_crawlers.list_copy_sources(self.built_ins, self.custom_paths, {'airavfix', 'javlibfix'})
        by_name = {item['name']: item for item in sources}
        self.assertEqual(by_name['dmm']['kind'], 'legacy')
        self.assertEqual(by_name['dmm']['label'], 'DMM/FANZA')
        self.assertEqual(by_name['jav321']['kind'], 'legacy')
        self.assertTrue(by_name['jav321fix']['available'])
        self.assertTrue(by_name['jav321fix']['copy_capable'])
        self.assertEqual(by_name['jav321fix']['kind'], 'fix')
        self.assertFalse(by_name['airavfix']['available'])
        self.assertIn('停用', by_name['airavfix']['reason'])
        self.assertTrue(by_name['plot_custom']['copy_capable'])
        self.assertFalse(by_name['title_only']['copy_capable'])
        self.assertEqual(by_name['title_only']['kind'], 'custom')
        self.assertFalse(by_name['javlibfix']['copy_capable'])

    def test_endpoint_shares_the_same_catalog_for_all_signed_in_users(self):
        from javsp_web import storage

        with patch.object(server, 'CUSTOM_CRAWLERS_DIR', self.custom), \
             patch.object(storage, 'CRAWLER_SETTINGS_FILE', self.root / 'crawler-settings.json'), \
             patch.object(server, '_built_in_crawler_paths', return_value=self.built_ins), \
             patch.object(server, 'get_disabled_built_in_crawlers', return_value={'airavfix'}):
            app = FastAPI()
            app.include_router(server.app.router)
            app.dependency_overrides[current_user] = lambda: {'username': 'editor', 'role': 'operator'}
            client = TestClient(app)
            self.addCleanup(client.close)
            response = client.get('/api/copy-crawlers')
        self.assertEqual(response.status_code, 200)
        data = response.json()
        self.assertEqual(data['defaults'], ['dmm', 'jav321'])
        by_name = {item['name']: item for item in data['sources']}
        self.assertTrue(by_name['jav321fix']['available'])
        self.assertFalse(by_name['airavfix']['available'])
        self.assertTrue(by_name['plot_custom']['copy_capable'])

    def test_config_validation_accepts_selected_order_and_an_explicit_empty_list(self):
        from javsp_web.config_validation import load_base_config, validate_config_data

        for value in (['airavfix', 'dmm'], []):
            config = load_base_config()
            config['copywriting'] = {'fetch': True, 'translate': False, 'copy_crawlers': value}
            validate_config_data(config)


if __name__ == '__main__':
    unittest.main()
