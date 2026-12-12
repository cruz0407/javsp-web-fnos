"""Same-name built-in/custom version resolution and loader cache."""
from __future__ import annotations

import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp_web import copy_crawlers, crawler_resolution, storage


def write(path: Path, marker: str) -> Path:
    path.write_text(
        'def parse_data(movie):\n'
        f'    movie.plot = {marker!r}\n'
        f'    movie.marker = {marker!r}\n',
        encoding='utf-8')
    return path


class SourceResolutionTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.built = self.root / 'built'
        self.custom = self.root / 'custom'
        self.built.mkdir()
        self.custom.mkdir()
        self.built_path = write(self.built / 'javdbfix.py', 'built-in')
        self.custom_path = write(self.custom / 'javdbfix.py', 'custom')
        self.built = {'javdbfix': self.built_path}
        self.custom = {'javdbfix': self.custom_path}
        self.digest = crawler_resolution.file_sha256(self.custom_path)

    def resolve(self, **kwargs):
        return crawler_resolution.resolve_source(
            'javdbfix', self.built, self.custom, kwargs.pop('disabled', ()), **kwargs)

    def test_verifiable_old_distribution_follows_the_bundled_crawler(self):
        with patch.dict(crawler_resolution.LEGACY_DISTRIBUTION_SHA256,
                        {'javdbfix': frozenset({self.digest})}):
            result = self.resolve()
        self.assertEqual(result['choice'], 'built_in')
        self.assertEqual(result['origin'], 'legacy_distributed')
        self.assertTrue(result['available'])
        self.assertIn('旧版', result['warning'])

    def test_unverifiable_new_conflict_defaults_to_built_in(self):
        result = self.resolve()
        self.assertEqual(result['choice'], 'built_in')
        self.assertEqual(result['origin'], 'default_built_in')

    def test_unverifiable_conflict_in_use_keeps_the_current_custom_file(self):
        result = self.resolve(in_use=True)
        self.assertEqual(result['choice'], 'custom')
        self.assertEqual(result['origin'], 'preserved_current')
        self.assertIn('切换', result['warning'])

    def test_explicit_choice_wins_and_missing_version_does_not_fall_back(self):
        explicit_custom = {'choice': 'custom', 'explicit': True}
        self.assertEqual(self.resolve(decision=explicit_custom)['choice'], 'custom')
        self.custom_path.unlink()
        missing = self.resolve(decision=explicit_custom)
        self.assertFalse(missing['available'])
        self.assertIn('不存在', missing['reason'])
        self.assertEqual(missing['choice'], 'custom')
        only_built_in = crawler_resolution.resolve_source(
            'javdbfix', self.built, {}, (), decision=explicit_custom)
        self.assertFalse(only_built_in['available'])
        self.assertIn('不存在', only_built_in['reason'])
        self.assertEqual(only_built_in['choice'], 'custom')
        only_custom = crawler_resolution.source_choice_map(
            ['javdbfix'], {}, self.custom, (),
            decisions={'javdbfix': {'choice': 'built_in', 'explicit': True}}, in_use={'javdbfix'})
        self.assertEqual(only_custom, {'javdbfix': 'built_in'})

    def test_disabled_bundled_version_falls_back_only_for_automatic_choice(self):
        automatic = self.resolve(disabled={'javdbfix'})
        self.assertEqual(automatic['choice'], 'custom')
        self.assertEqual(automatic['origin'], 'auto_custom_built_in_unavailable')
        explicit = self.resolve(disabled={'javdbfix'},
                                decision={'choice': 'built_in', 'explicit': True})
        self.assertFalse(explicit['available'])
        self.assertIn('停用', explicit['reason'])

    def test_catalog_and_copy_description_show_both_versions(self):
        sources = copy_crawlers.list_copy_sources(
            self.built, self.custom, (), in_use={'javdbfix'})
        entry = next(item for item in sources if item['name'] == 'javdbfix')
        self.assertTrue(entry['conflict'])
        self.assertEqual(entry['effective'], 'custom')
        self.assertTrue(entry['versions']['built_in']['exists'])
        self.assertTrue(entry['versions']['custom']['exists'])
        self.assertNotEqual(entry['short_sha256'], '')
        described = copy_crawlers.describe_copy_sources(
            ['javdbfix'], self.built, self.custom, ())
        self.assertEqual(described['details'][0]['effective'], 'custom')
        self.assertFalse(described['all_unavailable'])

    def test_loader_reloads_edited_custom_file_and_honours_built_in_choice(self):
        from javsp.crawler_sources import load_crawler

        first = crawler_resolution.load_effective_crawler(
            'javdbfix', self.built, self.custom, (), in_use=True)
        self.assertEqual(first.parse_data.__globals__['__name__'], 'javdbfix')
        write(self.custom_path, 'custom-v2')
        second = crawler_resolution.load_effective_crawler(
            'javdbfix', self.built, self.custom, (), in_use=True)
        self.assertIsNot(first, second)
        from javsp.datatype import MovieInfo

        movie = MovieInfo('TEST-001')
        second.parse_data(movie)
        self.assertEqual(movie.plot, 'custom-v2')

        os.environ['JAVSP_WEB_SOURCE_CHOICES'] = json.dumps({'javdbfix': 'built_in'})
        self.addCleanup(os.environ.pop, 'JAVSP_WEB_SOURCE_CHOICES', None)
        built_module = load_crawler('javdbfix', self.custom_path)
        self.assertNotEqual(Path(built_module.__file__), self.custom_path)
        self.assertEqual(Path(built_module.__file__),
                         Path(sys.modules['javsp.web.javdbfix'].__file__))


class StorageDecisionTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.built = {'javdbfix': self.root / 'built' / 'javdbfix.py'}
        self.custom = {'javdbfix': self.root / 'custom' / 'javdbfix.py'}
        self.built['javdbfix'].parent.mkdir()
        self.custom['javdbfix'].parent.mkdir()
        write(self.built['javdbfix'], 'built-in')
        write(self.custom['javdbfix'], 'custom')
        self.addCleanup(patch.stopall)
        for name in ('CRAWLER_SETTINGS_FILE', 'DATA_DIR'):
            patch.object(storage, name, self.root / 'crawler-settings.json'
                         if name == 'CRAWLER_SETTINGS_FILE' else self.root).start()

    def test_auto_decision_is_persisted_once_and_explicit_choice_is_kept(self):
        warnings = crawler_resolution.ensure_same_name_decisions(
            self.built, self.custom, (), in_use={'javdbfix'})
        self.assertTrue(warnings)
        choices = storage.get_same_name_choices()
        self.assertEqual(choices['javdbfix']['choice'], 'custom')
        storage.save_same_name_choice('javdbfix', {
            'choice': 'built_in', 'explicit': True, 'origin': 'explicit'})
        crawler_resolution.ensure_same_name_decisions(
            self.built, self.custom, (), in_use={'javdbfix'})
        self.assertEqual(storage.get_same_name_choices()['javdbfix']['choice'], 'built_in')
        self.assertTrue(storage.get_same_name_choices()['javdbfix']['explicit'])

    def test_retired_and_same_site_messages_keep_effective_order(self):
        from javsp.crawler_sources import migrate_selection

        built = {'javdbfix': self.built['javdbfix'], 'javlibfix': self.built['javdbfix'],
                 'javlib': self.built['javdbfix']}
        selection = {'normal': ['javdb', 'javlibfix', 'javlib', 'missing']}
        filtered, warnings = migrate_selection(
            selection, built, self.custom, set(), choices={'javdbfix': 'custom'})
        self.assertEqual(filtered['normal'], ['javdbfix', 'javlibfix'])
        self.assertTrue(any('同一站点' in warning for warning in warnings))


if __name__ == '__main__':
    unittest.main()
