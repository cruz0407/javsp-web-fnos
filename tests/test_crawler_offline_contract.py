"""Offline contracts for crawler aggregation, plugin fallback and probe dedup."""
from __future__ import annotations

import ast
import json
import logging
import sys
import unittest
from contextlib import ExitStack
from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp.datatype import Movie, MovieInfo
from javsp.web import health
from javsp_web import source_health
from javsp_web.sakura_host import PluginError


def load_info_summary():
    """Load the production aggregator without starting the CLI."""
    tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
    node = next(item for item in tree.body
                if isinstance(item, ast.FunctionDef) and item.name == 'info_summary')
    config = SimpleNamespace(
        summarizer=SimpleNamespace(title=SimpleNamespace(remove_trailing_actor_name=False)),
        crawler=SimpleNamespace(respect_site_avid=False, normalize_actress_name=False,
                                use_javdb_cover='fallback', required_keys=['title', 'cover']),
    )
    namespace = {'Movie': Movie, 'MovieInfo': MovieInfo, 'Dict': dict,
                 'Cfg': lambda: config, 'logger': logging.getLogger('offline-contract')}
    exec(compile(ast.Module(body=[node], type_ignores=[]), 'info_summary', 'exec'), namespace)
    return namespace['info_summary']


def make_movie():
    movie = Movie('TEST-001')
    movie.__dict__.update(hard_sub=False, uncensored=False)
    return movie


def stills(prefix: str, count: int) -> list[str]:
    return [f'https://cdn.example.test/{prefix}/{index}.jpg' for index in range(count)]


class AggregationContractTests(unittest.TestCase):
    def setUp(self):
        self.info_summary = load_info_summary()

    def test_configured_order_wins_and_later_sources_only_fill_gaps(self):
        movie = make_movie()
        first = MovieInfo('TEST-001')
        first.title = 'first title'
        first.cover = 'https://cdn.example.test/first-cover.jpg'
        second = MovieInfo('TEST-001')
        second.title = 'second title'
        second.cover = 'https://cdn.example.test/second-cover.jpg'
        second.duration = '90'
        third = MovieInfo('TEST-001')
        third.producer = 'Third studio'
        self.info_summary(movie, {'source_a': first, 'source_b': second, 'source_c': third})
        self.assertEqual(movie.info.title, 'first title')
        self.assertEqual(movie.info.cover, 'https://cdn.example.test/first-cover.jpg')
        self.assertEqual(movie.info.duration, '90')
        self.assertEqual(movie.info.producer, 'Third studio')
        self.assertEqual(movie.info.field_sources['title'], ['source_a'])
        self.assertEqual(movie.info.field_sources['duration'], ['source_b'])
        self.assertEqual(movie.info.field_sources['producer'], ['source_c'])

    def test_fpre_251_first_group_keeps_twenty_in_source_order(self):
        movie = make_movie()
        sources = {}
        for name, prefix in (('source_a', 'first'), ('source_b', 'second'), ('source_c', 'third')):
            info = MovieInfo('TEST-001')
            info.title = name
            info.cover = f'https://cdn.example.test/{prefix}/cover.jpg'
            info.preview_pics = stills(prefix, 20)
            sources[name] = info
        self.info_summary(movie, sources)
        self.assertEqual([group['source'] for group in movie.info.preview_pic_groups],
                         ['source_a', 'source_b', 'source_c'])
        self.assertEqual([len(group['urls']) for group in movie.info.preview_pic_groups],
                         [20, 20, 20])
        self.assertEqual(len(movie.info.preview_pics), 60)

    def test_all_sources_empty_fails_instead_of_publishing_defaults(self):
        movie = make_movie()
        with self.assertRaisesRegex(ValueError, '所有数据源均未取得必需字段'):
            self.info_summary(movie, {'source_a': MovieInfo('TEST-001')})


class PluginFallbackContractTests(unittest.TestCase):
    def test_failed_plugin_never_blocks_the_next_enabled_plugin(self):
        from javsp_web import sakura_scrape

        class Host:
            def enabled(self, capability):
                self.assertion = capability
                return ('broken', 'working')

            def movie(self, plugin_id, number):
                from contextlib import contextmanager

                if plugin_id == 'broken':
                    raise PluginError('plugin_error', plugin_id)

                @contextmanager
                def delivery():
                    with TemporaryDirectory() as directory:
                        cover = Path(directory) / '0.jpg'
                        cover.write_bytes(b'image')
                        yield {
                            'title': 'Working title', 'summary': 'Working plot',
                            'maker_name': 'Maker', 'director_name': 'Director',
                            'series_name': 'Series', 'release_date': '2020-01-01',
                            'duration_minutes': 90, 'actors': [], 'tags': [],
                            'source_url': 'https://example.test/TEST-001',
                            'cover_image_path': str(cover), 'plot_image_paths': [],
                        }
                    return

                return delivery()

        host = Host()
        events = []
        with patch.object(sakura_scrape, 'configured_host', lambda: host):
            with ExitStack() as assets:
                found, stage = sakura_scrape.collect(
                    Movie('TEST-001'), assets,
                    lambda stage, **fields: events.append((stage, fields)))
                self.assertIsNotNone(stage)
        self.assertEqual(list(found), ['sakura.working'])
        self.assertEqual(found['sakura.working'].title, 'Working title')
        self.assertEqual([event[1]['status'] for event in events],
                         ['running', 'failed', 'running', 'success'])
        self.assertEqual(events[0][1]['name'], 'sakura.broken')
        self.assertNotIn('no raw output', str(events[1][1]['reason']))

    def test_reason_redaction_keeps_diagnostics_without_urls_or_secrets(self):
        reason = ('GET https://user:pass@example.test/path?token=secret-value failed from '
                  'http://10.2.3.4:8080 proxy=host=\'private.example.test\', port=3128 '
                  'session=abc123')
        safe = health.sanitize_reason(reason)
        self.assertNotIn('secret-value', safe)
        self.assertNotIn('user:pass', safe)
        self.assertNotIn('10.2.3.4', safe)
        self.assertNotIn('private.example.test', safe)
        self.assertIn('failed', safe)
        self.assertLessEqual(len(safe), 180)


class ProbeDedupContractTests(unittest.TestCase):
    def test_probe_all_normalises_duplicate_spellings_before_requesting(self):
        calls = []

        def fake_probe(source, **kwargs):
            calls.append(source)
            return {'source': source, 'severity': 0}

        with patch.object(source_health, '_probe_config_data', return_value={'network': {}, 'crawler': {}}), \
                patch.object(source_health, '_write_probe_config',
                             return_value=(Path('probe.yml'), None)), \
                patch.object(source_health, 'probe_source', side_effect=fake_probe):
            rows = source_health.probe_all(
                ['avsox', 'javsp.web.avsox', 'web.avsox', 'invalid name'], runner=lambda *_: {})
        self.assertEqual(calls, ['avsox'])
        self.assertEqual([row['source'] for row in rows], ['avsox'])


if __name__ == '__main__':
    unittest.main()