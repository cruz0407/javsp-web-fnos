"""Offline coverage for selecting MissAV as a plot-only copy source."""
from __future__ import annotations

import os
import sys
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import requests
import yaml

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp.config import Cfg  # noqa: E402
from javsp.crawler_sources import built_in_paths  # noqa: E402
from javsp.datatype import MovieInfo  # noqa: E402
from javsp.web import missavfix  # noqa: E402
from javsp.web.exceptions import WrongCodeError  # noqa: E402
from javsp_web import copy_crawlers, movie_copy  # noqa: E402

DETAIL = (ROOT / 'tests/fixtures/site-adapt/missav-detail.html').read_text(encoding='utf-8')


def response(url, body, status=200):
    reply = requests.Response()
    reply.status_code = status
    reply.url = url
    reply._content = body.encode('utf-8')
    reply.encoding = 'utf-8'
    return reply


class MissavCopyRegistrationTests(unittest.TestCase):
    def test_copy_catalog_exposes_missavfix_and_accepts_missav_alias(self):
        built_ins = built_in_paths()
        self.assertIn('missavfix', built_ins)
        self.assertEqual(copy_crawlers.resolve_copy_crawlers(['missav', 'dmm', 'missavfix', '']),
                         ['missavfix', 'dmm'])
        self.assertEqual(copy_crawlers.resolve_copy_crawlers(None), ['dmm', 'jav321'])
        self.assertEqual(copy_crawlers.source_label('missavfix'), 'MissAV（修复版）')
        sources = copy_crawlers.list_copy_sources(built_ins, {}, set())
        by_name = {item['name']: item for item in sources}
        self.assertEqual(by_name['missavfix']['label'], 'MissAV（修复版）')
        self.assertEqual(by_name['missavfix']['kind'], 'fix')
        self.assertTrue(by_name['missavfix']['available'])
        self.assertTrue(by_name['missavfix']['copy_capable'])

    def test_describe_accepts_missavfix_after_dmm_and_keeps_order(self):
        built_ins = built_in_paths()
        described = copy_crawlers.describe_copy_sources(['dmm', 'missav'], built_ins, {}, set())
        names = [item['name'] for item in described['details']]
        self.assertEqual(names, ['dmm', 'missavfix'])
        self.assertEqual(described['warnings'], [])
        self.assertFalse(described['all_unavailable'])

    def test_default_preset_and_base_config_do_not_force_missav(self):
        config = yaml.safe_load((ROOT / 'vendor/JavSP/config.yml').read_text(encoding='utf-8'))
        active = set().union(*config['crawler']['selection'].values())
        self.assertNotIn('missavfix', active)
        payload = dict(config)
        payload['network'] = {**config['network'], 'proxy_free': {**config['network']['proxy_free'], 'missav': 'https://missav.ws'}}
        parsed = Cfg.model_validate(payload).network.proxy_free
        self.assertEqual(str(parsed['missav']).rstrip('/'), 'https://missav.ws')

    def test_wrong_code_exception_maps_to_copy_wrong_code_status(self):
        self.assertEqual(movie_copy._exception_status(WrongCodeError('other film')), 'wrong_code')
        self.assertEqual(copy_crawlers.attempt_status_label('wrong_code'), '返回了其他番号')


class MissavCopyChainTests(unittest.TestCase):
    def setUp(self):
        self.network = SimpleNamespace(
            proxy_free={'missav': 'https://missav.live'},
            flaresolverr_enabled=False,
            manual_browser_enabled=False,
        )
        self.config = SimpleNamespace(network=self.network)
        self.enterContext(patch.object(missavfix, 'Cfg', return_value=self.config))
        self.enterContext(patch('javsp.flaresolverr.manual_solve', side_effect=AssertionError))
        self.enterContext(patch('javsp.flaresolverr.solve', side_effect=AssertionError))
        self.enterContext(patch.object(missavfix, 'IMAGE_HOSTS', ('img.example.test',)))
        self.enterContext(patch.dict(os.environ, {}, clear=False))
        os.environ.pop('JAVSP_COOKIECLOUD_FILE', None)
        os.environ.pop('JAVSP_CF_COOKIE_PASSTHROUGH', None)

    def fetch_copy(self, outcomes, crawlers=('missavfix',)):
        calls = []

        def fake(method, url, **kwargs):
            calls.append(url)
            outcome = outcomes.pop(0)
            if isinstance(outcome, Exception):
                raise outcome
            return outcome

        with patch.object(missavfix, 'bounded_request', side_effect=fake):
            result = movie_copy.fetch_copy('SAMPLE-001', network={}, crawlers=list(crawlers), config={})
        return result, calls

    def test_copy_chain_reads_only_the_plot_and_keeps_existing_artwork(self):
        detail_url = 'https://missav.live/cn/sample-001'
        result, calls = self.fetch_copy([response(detail_url, DETAIL)])
        self.assertEqual(calls, [detail_url])
        self.assertEqual(result['source'], 'missavfix')
        self.assertEqual(result['source_url'], detail_url)
        self.assertEqual(result['original'], {'plot': 'Synthetic plot & details for SAMPLE-001.'})
        self.assertEqual(result.attempts[0]['status'], 'success')
        self.assertEqual(result.attempts[0]['label'], 'MissAV（修复版）')
        info = MovieInfo('SAMPLE-001')
        info.title = 'Existing title'
        info.cover = 'https://img.example.test/existing-cover.jpg'
        info.preview_pics = ['https://img.example.test/existing-still.jpg']
        with patch.object(missavfix, 'bounded_request', return_value=response(detail_url, DETAIL)):
            applied = movie_copy.apply_to_info(info, 'SAMPLE-001', network={}, crawlers=['missavfix'], config={})
        self.assertEqual(applied['status'], 'success')
        self.assertEqual(applied['source'], 'missavfix')
        self.assertEqual(info.plot, 'Synthetic plot & details for SAMPLE-001.')
        self.assertEqual(info.title, 'Existing title')
        self.assertEqual(info.cover, 'https://img.example.test/existing-cover.jpg')
        self.assertEqual(info.preview_pics, ['https://img.example.test/existing-still.jpg'])

    def test_empty_plot_is_not_success_and_next_source_wins(self):
        empty = (DETAIL
                 .replace('<meta property="og:description" content="Synthetic plot &amp; details   for SAMPLE-001.">', '')
                 .replace('<meta name="description" content="Example fallback description">', ''))
        detail_url = 'https://missav.live/cn/sample-001'
        fallback = {'code': 'SAMPLE-001', 'source': 'jav321', 'source_url': 'https://www.jav321.com/video/sample001',
                    'original': {'plot': 'Fallback plot'}}

        def fake(method, url, **kwargs):
            return response(detail_url, empty)

        with patch.object(missavfix, 'bounded_request', side_effect=fake), \
                patch.object(movie_copy, '_jav321_plot', return_value=fallback):
            result = movie_copy.fetch_copy('SAMPLE-001', network={}, crawlers=['missavfix', 'jav321'], config={})
        self.assertEqual(result['source'], 'jav321')
        self.assertEqual(result['original'], {'plot': 'Fallback plot'})
        self.assertEqual(result.attempts[0]['source'], 'missavfix')
        self.assertEqual(result.attempts[0]['result'], 'empty_plot')
        self.assertIn('未返回简介', result.attempts[0]['reason'])
        self.assertEqual(result.attempts[1]['status'], 'success')

    def test_wrong_code_from_missav_is_rejected_and_recorded(self):
        wrong = response('https://missav.live/cn/other-002',
                         DETAIL.replace('sample-001', 'other-002').replace('SAMPLE-001', 'OTHER-002'))
        fallback = {'code': 'SAMPLE-001', 'source': 'jav321', 'source_url': 'https://www.jav321.com/video/sample001',
                    'original': {'plot': 'Fallback plot'}}

        def fake(method, url, **kwargs):
            return wrong

        with patch.object(missavfix, 'bounded_request', side_effect=fake), \
                patch.object(movie_copy, '_jav321_plot', return_value=fallback):
            result = movie_copy.fetch_copy('SAMPLE-001', network={}, crawlers=['missavfix', 'jav321'], config={})
        self.assertEqual(result['source'], 'jav321')
        self.assertEqual(result.attempts[0]['result'], 'wrong_code')
        self.assertIn('番号', result.attempts[0]['reason'])

    def test_mixed_mirror_not_found_and_timeout_is_reported_as_timeout(self):
        for order in ((404, 'timeout'), ('timeout', 404)):
            with self.subTest(order=order):
                outcomes = []
                for kind in order:
                    if kind == 404:
                        outcomes.append(response('https://missav.live/cn/sample-001', 'missing', 404))
                    else:
                        outcomes.append(requests.exceptions.ReadTimeout('mirror timeout'))

                def fake(method, url, **kwargs):
                    outcome = outcomes.pop(0)
                    if isinstance(outcome, Exception):
                        raise outcome
                    return outcome

                with patch.object(missavfix, 'bounded_request', side_effect=fake), \
                        self.assertRaises(movie_copy.CopyError) as caught:
                    movie_copy.fetch_copy('SAMPLE-001', network={}, crawlers=['missavfix'], config={})
                self.assertEqual(caught.exception.status, 'timeout')
                self.assertEqual(caught.exception.attempts[0]['result'], 'timeout')

    def test_blocked_missav_attempt_is_classified(self):
        self.network.manual_browser_enabled = True

        def fake_response_with_header(method, url, **kwargs):
            self.assertEqual(kwargs['cookies'], {'cf_clearance': 'synthetic'})
            reply = response(url, '<html>Just a moment...</html>', 403)
            reply.headers['cf-mitigated'] = 'challenge'
            return reply

        entries = {'cf_clearance': {'value': 'synthetic'}}
        with patch.object(missavfix, 'request_cookie_entries', return_value=entries), \
                patch.object(missavfix, 'bounded_request', side_effect=fake_response_with_header), \
                self.assertRaises(movie_copy.CopyError) as caught:
            movie_copy.fetch_copy('SAMPLE-001', network={}, crawlers=['missavfix'], config={})
        self.assertEqual(caught.exception.attempts[0]['result'], 'blocked')
        self.assertIn('CookieCloud', str(caught.exception))
        self.assertIn('出口 IP', str(caught.exception))
        self.assertNotIn('synthetic', str(caught.exception))


if __name__ == '__main__':
    unittest.main()
