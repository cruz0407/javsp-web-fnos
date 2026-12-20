"""Offline coverage for the #215 smart-scrape actor backfill fetch chain."""
from __future__ import annotations

import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp_web import actor_fetch, movie_copy, storage


class ActorSourceSelectionTests(unittest.TestCase):
    def test_normal_group_is_preferred_and_deduped(self):
        config = {'crawler': {'selection': {'normal': ['javdbfix', 'javbus', 'javdbfix'], 'fc2': ['fc2']}}}
        self.assertEqual(actor_fetch.resolve_actor_crawlers(config, 'SMRA-006'), ['javdbfix', 'javbus'])

    def test_detected_group_wins_then_falls_back_to_normal(self):
        config = {'crawler': {'selection': {'normal': ['javdbfix'], 'fc2': ['fc2']}}}
        self.assertEqual(actor_fetch.resolve_actor_crawlers(config, 'FC2-PPV-1234567'), ['fc2'])
        self.assertEqual(actor_fetch.resolve_actor_crawlers(config, 'SMRA-006'), ['javdbfix'])

    def test_missing_group_falls_back_to_normal(self):
        config = {'crawler': {'selection': {'normal': ['javdbfix'], 'cid': []}}}
        self.assertEqual(actor_fetch.resolve_actor_crawlers(config, 'SMRA-006'), ['javdbfix'])

    def test_empty_configuration_has_no_sources(self):
        self.assertEqual(actor_fetch.resolve_actor_crawlers({}, 'SMRA-006'), [])
        self.assertEqual(actor_fetch.resolve_actor_crawlers({'crawler': {'selection': {'normal': []}}}, 'SMRA-006'), [])


class ActorFetchChainTests(unittest.TestCase):
    def setUp(self):
        self.config = {'crawler': {'selection': {'normal': ['first', 'second']}}}

    def fetched(self, source='second', names=('演员甲', '演员乙'), code='SMRA-006'):
        return {'code': code, 'source': source, 'source_url': 'https://example.test/x',
                'actress': list(names), 'source_version': {'choice': 'built_in'}, 'attempts': []}

    def test_first_source_empty_falls_through_to_second(self):
        calls = []

        def fake(name, code, network, config, manual=None):
            calls.append(name)
            if name == 'first':
                raise actor_fetch.ActorFetchError(actor_fetch.EMPTY_ACTRESS, status='empty_actress')
            return self.fetched()

        with patch.object(actor_fetch, '_crawler_actors', fake):
            result = actor_fetch.fetch_actors('SMRA-006', config=self.config)
        self.assertEqual(calls, ['first', 'second'])
        self.assertEqual(result['actress'], ['演员甲', '演员乙'])
        self.assertEqual(result['source'], 'second')
        self.assertEqual(result['attempts'][0]['status'], 'empty_actress')
        self.assertEqual(result['attempts'][1]['status'], 'success')

    def test_wrong_code_and_ambiguous_never_return_actors(self):
        def fake(name, code, network, config, manual=None):
            if name == 'first':
                raise actor_fetch.ActorFetchError(actor_fetch.WRONG_CODE, status='wrong_code')
            raise actor_fetch.ActorFetchError(actor_fetch.AMBIGUOUS, status='ambiguous')

        with patch.object(actor_fetch, '_crawler_actors', fake), \
                self.assertRaises(actor_fetch.ActorFetchError) as caught:
            actor_fetch.fetch_actors('SMRA-006', config=self.config)
        self.assertEqual(str(caught.exception), actor_fetch.AMBIGUOUS)
        self.assertEqual([row['status'] for row in caught.exception.attempts], ['wrong_code', 'ambiguous'])

    def test_timeout_reason_wins_over_empty(self):
        def fake(name, code, network, config, manual=None):
            if name == 'first':
                raise actor_fetch.ActorFetchError(actor_fetch.EMPTY_ACTRESS, status='empty_actress')
            raise actor_fetch.ActorFetchError(actor_fetch.TIMEOUT, status='timeout')

        with patch.object(actor_fetch, '_crawler_actors', fake), \
                self.assertRaises(actor_fetch.ActorFetchError) as caught:
            actor_fetch.fetch_actors('SMRA-006', config=self.config)
        self.assertEqual(str(caught.exception), actor_fetch.TIMEOUT)

    def test_no_configured_source_raises(self):
        with self.assertRaises(actor_fetch.ActorFetchError) as caught:
            actor_fetch.fetch_actors('SMRA-006', config={'crawler': {'selection': {'normal': []}}})
        self.assertEqual(str(caught.exception), actor_fetch.NO_SOURCE)

    def test_invalid_code_raises(self):
        with self.assertRaises(actor_fetch.ActorFetchError) as caught:
            actor_fetch.fetch_actors('', config=self.config)
        self.assertEqual(str(caught.exception), actor_fetch.INVALID_CODE)


class ActorCrawlerModuleTests(unittest.TestCase):
    """Runs a real (temp) custom crawler through _crawler_actors."""

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        previous = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(previous):
                self.enterContext(patch.object(storage, name, root / value.relative_to(previous)))
        self.crawlers = storage.CUSTOM_CRAWLERS_DIR
        self.crawlers.mkdir(parents=True, exist_ok=True)
        self.config = {'crawler': {'selection': {'normal': ['actorsfar']}},
                       'network': {'timeout': 'PT4S', 'retry': 1, 'proxy_server': ''}}

    def write_crawler(self, name, body):
        (self.crawlers / f'{name}.py').write_text(body, encoding='utf-8')

    def test_matching_crawler_returns_sanitized_actors(self):
        self.write_crawler(
            'actorsgood',
            'def parse_data(movie):\n'
            '    movie.dvdid = "SMRA-006"\n'
            '    movie.url = "https://example.test/detail"\n'
            '    movie.actress = [" 演员甲 ", "演员甲", "", "演员乙", "x" * 200]\n',
        )
        result = actor_fetch.fetch_actors('SMRA-006', config=self.config, crawlers=['actorsgood'])
        self.assertEqual(result['actress'], ['演员甲', '演员乙'])
        self.assertEqual(result['source'], 'actorsgood')

    def test_crawler_returning_another_film_is_rejected(self):
        self.write_crawler(
            'actorswrong',
            'def parse_data(movie):\n'
            '    movie.dvdid = "OTHER-999"\n'
            '    movie.actress = ["演员甲"]\n',
        )
        with self.assertRaises(actor_fetch.ActorFetchError) as caught:
            actor_fetch.fetch_actors('SMRA-006', config=self.config, crawlers=['actorswrong'])
        self.assertIn(actor_fetch.WRONG_CODE, str(caught.exception))

    def test_ambiguous_crawler_result_is_rejected(self):
        self.write_crawler(
            'actorsdup',
            'from javsp.web.exceptions import MovieDuplicateError\n'
            'def parse_data(movie):\n'
            '    raise MovieDuplicateError(__name__, movie.dvdid, 2)\n',
        )
        with self.assertRaises(actor_fetch.ActorFetchError) as caught:
            actor_fetch.fetch_actors('SMRA-006', config=self.config, crawlers=['actorsdup'])
        self.assertIn(actor_fetch.AMBIGUOUS, str(caught.exception))

    def test_male_only_or_empty_actress_is_not_written(self):
        self.write_crawler(
            'actorsempty',
            'def parse_data(movie):\n'
            '    movie.dvdid = "SMRA-006"\n'
            '    movie.actress = []\n',
        )
        with self.assertRaises(actor_fetch.ActorFetchError) as caught:
            actor_fetch.fetch_actors('SMRA-006', config=self.config, crawlers=['actorsempty'])
        self.assertEqual(str(caught.exception), actor_fetch.EMPTY_ACTRESS)

    def test_unregistered_source_is_reported_without_guessing(self):
        with self.assertRaises(actor_fetch.ActorFetchError) as caught:
            actor_fetch.fetch_actors('SMRA-006', config=self.config, crawlers=['missingcrawler'])
        self.assertIn('未注册或文件缺失', str(caught.exception))

    def test_legacy_dmm_and_jav321_are_not_actor_sources(self):
        with self.assertRaises(actor_fetch.ActorFetchError) as caught:
            actor_fetch.fetch_actors('SMRA-006', config=self.config, crawlers=['dmm'])
        self.assertIn('不提供演员资料', str(caught.exception))
        self.assertEqual(caught.exception.attempts[0]['status'], 'unavailable')


class ActorCopyHelperReuseTests(unittest.TestCase):
    def test_same_film_accepts_maker_prefix_and_rejects_neighbour(self):
        self.assertTrue(movie_copy._same_film('300MIUM-1457', 'MIUM-1457'))
        self.assertFalse(movie_copy._same_film('300MIUM-1436', '300MIUM-1437'))


if __name__ == '__main__':
    unittest.main()
