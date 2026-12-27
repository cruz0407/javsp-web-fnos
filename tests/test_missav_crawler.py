"""Offline contracts for the optional MissAV fix crawler (neutral fixtures only)."""
from __future__ import annotations

import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import requests
import yaml

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp.crawler_sources import OPTIONAL_FIX_CRAWLERS, built_in_paths  # noqa: E402
from javsp.datatype import MovieInfo  # noqa: E402
from javsp.web import health, missavfix  # noqa: E402
from javsp.web.exceptions import (  # noqa: E402
    BrowserChallengeError,
    CredentialError,
    MovieNotFoundError,
    SiteBlocked,
    WebsiteError,
    WrongCodeError,
)

FIXTURES = ROOT / 'tests/fixtures/site-adapt'
DETAIL = (FIXTURES / 'missav-detail.html').read_text(encoding='utf-8')
CHALLENGE_BODY = '<html><head><title>Just a moment...</title></head><body>challenge</body></html>'


def response(url, body, status=200, headers=None):
    reply = requests.Response()
    reply.status_code = status
    reply.url = url
    reply._content = body.encode('utf-8')
    reply.encoding = 'utf-8'
    if headers:
        reply.headers.update(headers)
    return reply


def challenge(url):
    return response(url, CHALLENGE_BODY, 403, {'cf-mitigated': 'challenge'})


class MissavCrawlerTests(unittest.TestCase):
    def setUp(self):
        self.enterContext(patch.object(missavfix, 'IMAGE_HOSTS', ('img.example.test',)))
        self.network = SimpleNamespace(
            proxy_free={'missav': 'https://missav.live'},
            flaresolverr_enabled=False,
            manual_browser_enabled=False,
        )
        self.config = SimpleNamespace(network=self.network)
        self.enterContext(patch.object(missavfix, 'Cfg', return_value=self.config))
        self.enterContext(patch('javsp.flaresolverr.manual_solve', side_effect=AssertionError))
        self.enterContext(patch('javsp.flaresolverr.solve', side_effect=AssertionError))
        self.enterContext(patch.dict(os.environ, {}, clear=False))
        os.environ.pop('JAVSP_COOKIECLOUD_FILE', None)
        os.environ.pop('JAVSP_CF_COOKIE_PASSTHROUGH', None)

    def fetch(self, outcomes):
        calls = []

        def fake(method, url, **kwargs):
            calls.append((url, kwargs))
            outcome = outcomes.pop(0)
            if isinstance(outcome, Exception):
                raise outcome
            return outcome
        return calls, patch.object(missavfix, 'bounded_request', side_effect=fake)

    def parse(self, outcomes, code='SAMPLE-001'):
        calls, patcher = self.fetch(outcomes)
        movie = MovieInfo(code)
        with patcher:
            missavfix.parse_data(movie)
        return movie, calls

    def test_detail_parses_title_plot_fanart_without_stills(self):
        url = 'https://missav.live/cn/sample-001'
        movie, calls = self.parse([response(url, DETAIL)])
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0][0], url)
        self.assertEqual(movie.dvdid, 'SAMPLE-001')
        self.assertEqual(movie.title, 'Synthetic title')
        self.assertEqual(movie.plot, 'Synthetic plot & details for SAMPLE-001.')
        self.assertEqual(movie.cover, 'https://img.example.test/fanart/sample-001.jpg')
        self.assertEqual(movie.url, url)
        self.assertIsNone(movie.preview_pics)
        self.assertIsNone(movie.preview_pic_groups)

    def test_title_falls_back_to_title_tag_and_strips_site_suffix_and_code(self):
        fixture = (DETAIL
                   .replace('<meta property="og:title" content="SAMPLE-001 Synthetic title - MissAV">', '')
                   .replace('<h1>SAMPLE-001 Synthetic title</h1>', ''))
        # <title> still carries the site suffix and duplicate code.
        movie, _ = self.parse([response('https://missav.live/cn/sample-001', fixture)])
        self.assertEqual(movie.title, 'Synthetic title')

    def test_title_handles_bracket_duplicate_code_and_html_entities(self):
        fixture = (DETAIL
                   .replace('<h1>SAMPLE-001 Synthetic title</h1>', '<h1>【SAMPLE-001】 A &amp; B title</h1>')
                   .replace('content="SAMPLE-001 Synthetic title - MissAV"', 'content="【SAMPLE-001】 A &amp; B title - MissAV"')
                   .replace('<title>SAMPLE-001 Synthetic title - MissAV</title>', '<title>missav</title>'))
        movie, _ = self.parse([response('https://missav.live/cn/sample-001', fixture)])
        self.assertEqual(movie.title, 'A & B title')

    def test_url_normalization_handles_lowercase_and_fc2(self):
        self.assertEqual(missavfix.normalize_code(' nmsl-026 '), 'NMSL-026')
        self.assertEqual(missavfix.normalize_code('FC2-PPV-1234567'), 'FC2-1234567')
        self.assertEqual(missavfix._slug('FC2-1234567'), 'fc2-ppv-1234567')
        movie, calls = self.parse(
            [response('https://missav.live/cn/sample-001', DETAIL)], code='sample-001')
        self.assertEqual(calls[0][0], 'https://missav.live/cn/sample-001')
        self.assertEqual(movie.dvdid, 'SAMPLE-001')

    def test_wrong_code_by_url_or_canonical_is_rejected_without_partial_metadata(self):
        cases = [
            response('https://missav.live/cn/other-002', DETAIL.replace('sample-001', 'other-002').replace('SAMPLE-001', 'OTHER-002')),
            response('https://missav.live/cn/sample-001', DETAIL.replace(
                '<link rel="canonical" href="https://missav.live/cn/sample-001">',
                '<link rel="canonical" href="https://missav.live/cn/other-002">')),
        ]
        for outcome in cases:
            with self.subTest(url=outcome.url):
                movie = MovieInfo('SAMPLE-001')
                calls, patcher = self.fetch([outcome, outcome])
                with patcher, self.assertRaises(WrongCodeError):
                    missavfix.parse_data(movie)
                self.assertIsNone(movie.title)
                self.assertIsNone(movie.cover)
                self.assertIsNone(movie.plot)

    def test_missing_title_is_a_parse_error(self):
        fixture = (DETAIL
                   .replace('<title>SAMPLE-001 Synthetic title - MissAV</title>', '<title>MissAV</title>')
                   .replace('<meta property="og:title" content="SAMPLE-001 Synthetic title - MissAV">', '')
                   .replace('<h1>SAMPLE-001 Synthetic title</h1>', ''))
        outcome = response('https://missav.live/cn/sample-001', fixture)
        calls, patcher = self.fetch([outcome, outcome])
        with patcher, self.assertRaises(WebsiteError):
            missavfix.parse_data(MovieInfo('SAMPLE-001'))

    def test_404_on_a_mirror_is_not_found(self):
        outcome = response('https://missav.live/cn/sample-001', 'missing', 404)
        calls, patcher = self.fetch([outcome, outcome])
        with patcher, self.assertRaises(MovieNotFoundError):
            missavfix.parse_data(MovieInfo('SAMPLE-001'))

    def test_single_not_found_mirror_does_not_mask_other_mirror_timeout(self):
        for order in ((404, 'timeout'), ('timeout', 404)):
            with self.subTest(order=order):
                outcomes = []
                for kind in order:
                    if kind == 404:
                        outcomes.append(response('https://missav.live/cn/sample-001', 'missing', 404))
                    else:
                        outcomes.append(requests.exceptions.ReadTimeout('mirror timeout'))
                calls, patcher = self.fetch(outcomes)
                with patcher, self.assertRaises(requests.exceptions.ReadTimeout):
                    missavfix.parse_data(MovieInfo('SAMPLE-001'))
                self.assertEqual(len(calls), 2)

    def test_single_not_found_mirror_does_not_mask_other_mirror_challenge(self):
        for order in ((404, 'challenge'), ('challenge', 404)):
            with self.subTest(order=order):
                outcomes = []
                for kind in order:
                    if kind == 404:
                        outcomes.append(response('https://missav.live/cn/sample-001', 'missing', 404))
                    else:
                        outcomes.append(challenge('https://missav.live/cn/sample-001'))
                calls, patcher = self.fetch(outcomes)
                with patcher, self.assertRaises(BrowserChallengeError) as caught:
                    missavfix.parse_data(MovieInfo('SAMPLE-001'))
                self.assertIn('CookieCloud', str(caught.exception))
                self.assertEqual(len(calls), 2)

    def test_twitter_fallback_image_uses_its_own_width_and_height(self):
        base = (DETAIL
                .replace('  <meta property="og:image" content="https://img.example.test/fanart/sample-001.jpg">\n', '')
                .replace('  <meta property="og:image:width" content="1280">\n', '')
                .replace('  <meta property="og:image:height" content="720">\n', ''))
        landscape = base.replace('</head>', (
            '  <meta name="twitter:image" content="https://img.example.test/fanart/sample-001.jpg">\n'
            '  <meta name="twitter:image:width" content="1280">\n'
            '  <meta name="twitter:image:height" content="720">\n</head>'))
        movie, _ = self.parse([response('https://missav.live/cn/sample-001', landscape)])
        self.assertEqual(movie.cover, 'https://img.example.test/fanart/sample-001.jpg')

        portrait = base.replace('</head>', (
            '  <meta name="twitter:image" content="https://img.example.test/fanart/sample-001.jpg">\n'
            '  <meta name="twitter:image:width" content="360">\n'
            '  <meta name="twitter:image:height" content="640">\n</head>'))
        movie, _ = self.parse([response('https://missav.live/cn/sample-001', portrait)])
        self.assertIsNone(movie.cover)

        property_style = base.replace('</head>', (
            '  <meta name="twitter:image" content="https://img.example.test/fanart/sample-001.jpg">\n'
            '  <meta property="twitter:image:width" content="360">\n'
            '  <meta property="twitter:image:height" content="640">\n</head>'))
        movie, _ = self.parse([response('https://missav.live/cn/sample-001', property_style)])
        self.assertIsNone(movie.cover)

    def test_403_challenge_without_cookiecloud_is_reported_safely_after_both_mirrors(self):
        first = challenge('https://missav.live/cn/sample-001')
        second = challenge('https://missav.ws/cn/sample-001')
        calls, patcher = self.fetch([first, second])
        with patcher, self.assertRaises(BrowserChallengeError) as caught:
            missavfix.parse_data(MovieInfo('SAMPLE-001'))
        self.assertEqual([call[0] for call in calls],
                         ['https://missav.live/cn/sample-001', 'https://missav.ws/cn/sample-001'])
        message = str(caught.exception)
        self.assertIn('CookieCloud', message)
        self.assertIn('cf_clearance', message)
        self.assertIn('未提供任务快照', message)
        self.assertNotIn('Just a moment', message)
        self.assertNotIn('challenge', message)

    def test_plain_403_and_429_have_distinct_outcomes(self):
        forbidden = response('https://missav.live/cn/sample-001', '<html>forbidden</html>', 403)
        calls, patcher = self.fetch([forbidden, forbidden])
        with patcher, self.assertRaises(SiteBlocked):
            missavfix.parse_data(MovieInfo('SAMPLE-001'))
        self.assertEqual(len(calls), 2)
        limited = response('https://missav.live/cn/sample-001', 'slow down', 429)
        calls, patcher = self.fetch([limited])
        with patcher, self.assertRaises(SiteBlocked) as caught:
            missavfix.parse_data(MovieInfo('SAMPLE-001'))
        self.assertEqual(len(calls), 1)
        self.assertIn('429', str(caught.exception))

    def test_5xx_falls_back_to_the_other_mirror_or_reports_http_error(self):
        broken = response('https://missav.live/cn/sample-001', 'server error', 503)
        ok = response('https://missav.ws/cn/sample-001', DETAIL.replace(
            '<link rel="canonical" href="https://missav.live/cn/sample-001">',
            '<link rel="canonical" href="https://missav.ws/cn/sample-001">'))
        movie, calls = self.parse([broken, ok])
        self.assertEqual([call[0] for call in calls],
                         ['https://missav.live/cn/sample-001', 'https://missav.ws/cn/sample-001'])
        self.assertEqual((movie.title, movie.cover), ('Synthetic title', 'https://img.example.test/fanart/sample-001.jpg'))
        calls, patcher = self.fetch([broken, broken])
        with patcher, self.assertRaises(WebsiteError):
            missavfix.parse_data(MovieInfo('SAMPLE-001'))

    def test_timeout_and_network_errors_keep_their_exception_type(self):
        calls, patcher = self.fetch([requests.exceptions.ReadTimeout('timeout'), requests.exceptions.ReadTimeout('timeout')])
        with patcher, self.assertRaises(requests.exceptions.ReadTimeout):
            missavfix.parse_data(MovieInfo('SAMPLE-001'))
        calls, patcher = self.fetch([
            requests.exceptions.ConnectionError('network'),
            requests.exceptions.ConnectionError('network'),
        ])
        with patcher, self.assertRaises(requests.exceptions.ConnectionError):
            missavfix.parse_data(MovieInfo('SAMPLE-001'))

    def test_detail_with_navigation_login_dialog_is_not_a_login_page(self):
        url = 'https://missav.live/dm123/cn/sample-001'
        dialog = '<div role="dialog"><form><input type="PASSWORD"></form></div>'
        body = DETAIL.replace('<body>', '<body><nav><a href="/login">Login</a></nav>' + dialog * 6)
        movie, calls = self.parse([response(url, body)])
        self.assertEqual(len(calls), 1)
        self.assertTrue(movie.title and movie.plot and movie.cover)
        self.assertFalse(movie.preview_pics)

        # A challenge header still takes precedence over complete detail metadata.
        calls, patcher = self.fetch([response(url, body, 200, {'cf-mitigated': 'challenge'}),
                                     challenge('https://missav.ws/cn/sample-001')])
        with patcher, self.assertRaises(BrowserChallengeError):
            missavfix.parse_data(MovieInfo('SAMPLE-001'))
        self.assertEqual(len(calls), 2)

    def test_login_reasons_survive_other_mirror_challenge(self):
        live = 'https://missav.live/cn/sample-001'
        ws = 'https://missav.ws/cn/sample-001'
        dialog_html = '<dialog><input type="password"></dialog>'
        for path, status, body, reason in (
            ('/cn/sample-001', 401, DETAIL, 'login_401'),
            ('/dm123/cn/login', 200, DETAIL, 'login_path'),
            ('/cn/age-check', 200, DETAIL, 'age_path'),
            ('/cn/sample-001', 200, dialog_html, 'login_password'),
            ('/cn/sample-001', 200, DETAIL + '<form><input type="password"></form>', 'login_password'),
        ):
            with self.subTest(reason=reason, path=path):
                outcomes = [response(live, '', 302, {'Location': path})] if path != '/cn/sample-001' else []
                outcomes.extend([response('https://missav.live' + path, body, status), challenge(ws)])
                calls, patcher = self.fetch(outcomes)
                with patcher, self.assertRaises(BrowserChallengeError) as caught:
                    missavfix.parse_data(MovieInfo('SAMPLE-001'))
                self.assertIn('missav.live：' + reason, str(caught.exception))
                self.assertNotIn('sample-001', str(caught.exception))
                self.assertEqual(calls[-1][0], ws)

    def test_login_or_age_page_is_not_parsed_as_a_movie(self):
        login = response('https://missav.live/login', '<html><body><input type="password"></body></html>')
        calls, patcher = self.fetch([login, login])
        with patcher, self.assertRaises(CredentialError):
            missavfix.parse_data(MovieInfo('SAMPLE-001'))

    def test_empty_plot_and_empty_cover_leave_fields_unset(self):
        fixture = (DETAIL
                   .replace('<meta property="og:description" content="Synthetic plot &amp; details   for SAMPLE-001.">', '')
                   .replace('<meta name="description" content="Example fallback description">', '')
                   .replace('<meta property="og:image" content="https://img.example.test/fanart/sample-001.jpg">', ''))
        movie, _ = self.parse([response('https://missav.live/cn/sample-001', fixture)])
        self.assertEqual(movie.title, 'Synthetic title')
        self.assertIsNone(movie.plot)
        self.assertIsNone(movie.cover)
        self.assertIsNone(movie.preview_pics)

    def test_portrait_or_poster_like_image_is_not_used_as_fanart(self):
        portrait = (DETAIL
                    .replace('<meta property="og:image:width" content="1280">', '<meta property="og:image:width" content="720">')
                    .replace('<meta property="og:image:height" content="720">', '<meta property="og:image:height" content="1280">'))
        movie, _ = self.parse([response('https://missav.live/cn/sample-001', portrait)])
        self.assertIsNone(movie.cover)
        poster = (DETAIL
                  .replace('<meta property="og:image:width" content="1280">', '')
                  .replace('<meta property="og:image:height" content="720">', '')
                  .replace('https://img.example.test/fanart/sample-001.jpg', 'https://img.example.test/poster/sample-001.jpg'))
        movie, _ = self.parse([response('https://missav.live/cn/sample-001', poster)])
        self.assertIsNone(movie.cover)

    def test_untrusted_image_host_is_not_used_as_cover(self):
        fixture = DETAIL.replace('https://img.example.test/fanart/sample-001.jpg', 'https://tracker.example.test/x.jpg')
        movie, _ = self.parse([response('https://missav.live/cn/sample-001', fixture)])
        self.assertIsNone(movie.cover)
        with patch.object(missavfix, 'IMAGE_HOSTS', ('surrit.com', 'missav.live', 'missav.ws')):
            self.assertTrue(missavfix._allowed_image_host('d.surrit.com'))
            self.assertFalse(missavfix._allowed_image_host('img.example.test'))

    def test_same_host_redirect_is_followed_and_foreign_redirect_stops_before_cookies(self):
        redirect = response('https://missav.live/cn/sample-001', '', 301, {'Location': '/dm170/cn/sample-001'})
        final = response('https://missav.live/dm170/cn/sample-001', DETAIL)
        movie, calls = self.parse([redirect, final])
        self.assertEqual([call[0] for call in calls],
                         ['https://missav.live/cn/sample-001', 'https://missav.live/dm170/cn/sample-001'])
        self.assertEqual(movie.title, 'Synthetic title')
        foreign = response('https://missav.live/cn/sample-001', '', 302, {'Location': 'https://evil.example/cn/sample-001'})
        calls, patcher = self.fetch([foreign, foreign])
        with patcher, self.assertRaises(WebsiteError):
            missavfix.parse_data(MovieInfo('SAMPLE-001'))
        self.assertEqual([call[0] for call in calls],
                         ['https://missav.live/cn/sample-001', 'https://missav.ws/cn/sample-001'])
        self.assertNotIn('evil.example', str(calls))

    def test_invalid_code_is_rejected_before_any_network_request(self):
        calls, patcher = self.fetch([])
        with patcher, self.assertRaises(MovieNotFoundError):
            missavfix.parse_data(MovieInfo('???'))
        self.assertEqual(calls, [])

    def test_discovery_request_contract_and_mirror_boundary(self):
        # Same contract as Go TestFetchMoreHTMLRequestsShape (except scoped cookies).
        self.network.proxy_free['missav'] = 'https://missav.ws'
        live = 'https://missav.live/cn/sample-001'
        ws = 'https://missav.ws/cn/sample-001'
        headers = {
            'Accept': 'text/html', 'Accept-Language': 'en,ja;q=0.8',
            'User-Agent': 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 '
                          '(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
            'Accept-Encoding': 'gzip, deflate',
        }
        for target in ('https://missav.ws/other', 'http://missav.live/other',
                       'https://missav.live:8080/other', 'https://outside.test/other'):
            with self.subTest(target=target), patch.object(missavfix.request, 'timeout', 12):
                calls, patcher = self.fetch([response(live, '', 302, {'Location': target}), challenge(ws)])
                with patcher, self.assertRaises(BrowserChallengeError) as caught:
                    missavfix.parse_data(MovieInfo('SAMPLE-001'))
                self.assertEqual([url for url, _ in calls], [live, ws])
                self.assertIn('missav.ws：', str(caught.exception))
                self.assertIn('missav.live：error', str(caught.exception))
                self.assertNotIn('/other', str(caught.exception))
                for _, kwargs in calls:
                    self.assertEqual(kwargs['headers'], headers)
                    self.assertEqual(kwargs['timeout'], (4, 8))
                    self.assertFalse(kwargs['allow_redirects'])
                    self.assertEqual(kwargs['cookies'], {})

    def test_challenge_header_stops_redirect_and_keeps_explicit_proxy(self):
        live = 'https://missav.live/cn/sample-001'
        ws = 'https://missav.ws/cn/sample-001'
        proxy = {'https': 'http://proxy.invalid'}
        calls, patcher = self.fetch([response(live, '', 302, {'Location': '/next', 'cf-mitigated': 'challenge'}),
                                     response(ws, '', 404)])
        with patcher, patch.object(missavfix.request, 'proxies', proxy), self.assertRaises(BrowserChallengeError):
            missavfix.parse_data(MovieInfo('SAMPLE-001'))
        self.assertEqual([url for url, _ in calls], [live, ws])
        self.assertTrue(all(kwargs['proxies'] == proxy for _, kwargs in calls))

    def test_discovery_hop_limit_and_shorter_configured_timeout(self):
        url = 'https://missav.live/cn/sample-001'
        calls, patcher = self.fetch([response(url, '', 302, {'Location': url})] * 5)
        with patcher, patch.object(missavfix.request, 'timeout', 2), self.assertRaises(WebsiteError):
            missavfix._request_candidate(url)
        self.assertEqual(len(calls), 4)
        self.assertEqual(calls[0][1]['timeout'], (2, 2))

    def test_cookiecloud_cookies_are_selected_per_mirror_domain(self):
        with tempfile.TemporaryDirectory() as directory:
            cookie_file = Path(directory) / 'cookies.json'
            cookie_file.write_text(json.dumps({
                'missav.ws': {
                    'cf_clearance': {'value': 'synthetic-ws-clearance', 'domain': '.missav.ws'},
                    '__cf_bm': 'synthetic-ws-bm',
                    'session': 'synthetic-ws-session',
                    '_cfuvid': 'synthetic-ws-tracker',
                    '__cf_chl_2': 'synthetic-ws-state',
                },
                'missav.live': {
                    'cf_clearance': 'synthetic-live-clearance',
                    '__cf_bm': 'synthetic-live-bm',
                    'session': 'synthetic-live-session',
                },
                'unrelated.test': {'cf_clearance': 'synthetic-foreign'},
            }), encoding='utf-8')
            with patch.object(missavfix, 'Cfg', return_value=SimpleNamespace(network=SimpleNamespace(
                    proxy_free={'missav': 'https://missav.ws'},
                    flaresolverr_enabled=False, manual_browser_enabled=False))), \
                    patch.dict(os.environ, {'JAVSP_COOKIECLOUD_FILE': str(cookie_file)}):
                live_challenge = challenge('https://missav.live/cn/sample-001')
                ws_detail = response('https://missav.ws/cn/sample-001', DETAIL)
                calls, patcher = self.fetch([live_challenge, ws_detail])
                with patcher:
                    movie = MovieInfo('SAMPLE-001')
                    missavfix.parse_data(movie)
        self.assertEqual([call[0] for call in calls],
                         ['https://missav.live/cn/sample-001', 'https://missav.ws/cn/sample-001'])
        live_cookies = calls[0][1]['cookies']
        ws_cookies = calls[1][1]['cookies']
        self.assertEqual(ws_cookies, {
            'cf_clearance': 'synthetic-ws-clearance',
            '__cf_bm': 'synthetic-ws-bm',
            'session': 'synthetic-ws-session',
        })
        self.assertEqual(live_cookies, {
            'cf_clearance': 'synthetic-live-clearance',
            '__cf_bm': 'synthetic-live-bm',
            'session': 'synthetic-live-session',
        })
        self.assertNotIn('_cfuvid', ws_cookies)
        self.assertNotIn('__cf_chl_2', ws_cookies)
        self.assertNotIn('synthetic-foreign', str(calls))
        self.assertEqual(calls[0][1]['headers']['User-Agent'], calls[1][1]['headers']['User-Agent'])
        self.assertEqual(movie.title, 'Synthetic title')

    def test_cookiecloud_passthrough_switch_controls_clearance_only(self):
        with tempfile.TemporaryDirectory() as directory:
            cookie_file = Path(directory) / 'cookies.json'
            cookie_file.write_text(json.dumps({
                'missav.live': {
                    'cf_clearance': 'synthetic-live-clearance',
                    '__cf_bm': 'synthetic-live-bm',
                    'session': 'synthetic-live-session',
                },
            }), encoding='utf-8')
            env = {'JAVSP_COOKIECLOUD_FILE': str(cookie_file), 'JAVSP_CF_COOKIE_PASSTHROUGH': '0'}
            with patch.dict(os.environ, env):
                calls, patcher = self.fetch([response('https://missav.live/cn/sample-001', DETAIL)])
                with patcher:
                    missavfix.parse_data(MovieInfo('SAMPLE-001'))
        self.assertEqual(calls[0][1]['cookies'], {'session': 'synthetic-live-session'})

    def test_stale_cookiecloud_cookie_reports_expired_or_mismatched_without_values(self):
        with tempfile.TemporaryDirectory() as directory:
            cookie_file = Path(directory) / 'cookies.json'
            cookie_file.write_text(json.dumps({
                'missav.live': {'cf_clearance': 'synthetic-stale-clearance'},
                'missav.ws': {'cf_clearance': 'synthetic-stale-ws'},
            }), encoding='utf-8')
            with patch.dict(os.environ, {'JAVSP_COOKIECLOUD_FILE': str(cookie_file)}):
                first = challenge('https://missav.live/cn/sample-001')
                second = challenge('https://missav.ws/cn/sample-001')
                calls, patcher = self.fetch([first, second])
                with patcher, self.assertRaises(BrowserChallengeError) as caught:
                    missavfix.parse_data(MovieInfo('SAMPLE-001'))
        message = str(caught.exception)
        self.assertIn('CookieCloud', message)
        self.assertIn('过期', message)
        self.assertNotIn('synthetic-stale', message)
        self.assertNotIn('Just a moment', message)

    def test_challenge_never_uses_browser_even_when_enabled(self):
        self.network.manual_browser_enabled = self.network.flaresolverr_enabled = True
        os.environ['JAVSP_CF_COOKIE_PASSTHROUGH'] = '0'
        with patch.object(missavfix, 'manual_page', create=True, side_effect=AssertionError), \
                patch.object(missavfix, 'browser_fallback', create=True, side_effect=AssertionError), \
                self.assertRaisesRegex(BrowserChallengeError, '透传已关闭'):
            self.parse([challenge(root) for root in missavfix.KNOWN_ROOTS])

    def test_redirect_uses_only_scoped_snapshot_and_final_host_for_challenge(self):
        live = 'https://missav.live/cn/sample-001'
        target = 'https://sub.missav.ws/cn/sample-001'
        snapshot = {
            'missav.live': {'cf_clearance': 'synthetic', 'live': '1'},
            'missav.ws': {'ws': '1', 'cf_clearance': {'value': 'synthetic', 'expires': 1},
                          'other': {'value': '1', 'path': '/elsewhere'},
                          'wrong': {'value': '1', 'domain': 'missav.live'}},
            'sub.missav.ws': {'sub': '1', '__cf_bm': '1'},
        }
        ws = 'https://missav.ws/cn/sample-001'
        calls, patcher = self.fetch([response(live, '', 404),
                                     response(ws, '', 302, {'Location': target}), challenge(target)])
        with tempfile.TemporaryDirectory() as directory, patcher, \
                patch.object(missavfix.request, 'cookies', {'legacy': '1'}):
            path = Path(directory) / 'snapshot.json'
            path.write_text(json.dumps(snapshot), encoding='utf-8')
            os.environ['JAVSP_COOKIECLOUD_FILE'] = str(path)
            with self.assertRaises(BrowserChallengeError) as caught:
                missavfix.parse_data(MovieInfo('SAMPLE-001'))
        self.assertEqual(calls[2][0], target)
        self.assertEqual(calls[0][1]['cookies'], {'cf_clearance': 'synthetic', 'live': '1'})
        self.assertEqual(calls[2][1]['cookies'], {'ws': '1', 'sub': '1', '__cf_bm': '1'})
        self.assertEqual(calls[1][1]['cookies'], {'ws': '1'})
        self.assertIn('sub.missav.ws', str(caught.exception))
        self.assertIn('缺失或已过期', str(caught.exception))
        self.assertIn('missav.live：not_found', str(caught.exception))
        self.assertNotIn('synthetic', str(caught.exception))

    def test_registration_and_default_selection_boundaries(self):
        self.assertIn('missavfix', built_in_paths())
        self.assertIn('missavfix', OPTIONAL_FIX_CRAWLERS)
        config = yaml.safe_load((ROOT / 'vendor/JavSP/config.yml').read_text(encoding='utf-8'))
        active = set().union(*config['crawler']['selection'].values())
        self.assertNotIn('missavfix', active)
        self.assertEqual(config['network']['proxy_free']['missav'], 'https://missav.live')
        from javsp.config import Cfg

        payload = yaml.safe_load((ROOT / 'vendor/JavSP/config.yml').read_text(encoding='utf-8'))
        payload['network']['proxy_free']['missav'] = 'https://missav.ws'
        parsed = Cfg.model_validate(payload).network.proxy_free
        self.assertEqual(str(parsed['missav']).rstrip('/'), 'https://missav.ws')

    def test_health_classifies_wrong_code_as_invalid_response(self):
        self.assertEqual(health.classify_exception(WrongCodeError('wrong page')), 'invalid_response')
        self.assertEqual(health.classify_exception(BrowserChallengeError('challenge')), 'challenge_required')

    def test_merge_keeps_existing_cover_and_stills_when_missav_has_only_fanart_and_plot(self):
        import javsp.__main__ as main
        from javsp.datatype import Movie

        cfg = SimpleNamespace(
            summarizer=SimpleNamespace(title=SimpleNamespace(remove_trailing_actor_name=False)),
            crawler=SimpleNamespace(respect_site_avid=False, use_javdb_cover='fallback',
                                    normalize_actress_name=False, required_keys=['cover', 'title']),
        )
        existing = MovieInfo('SAMPLE-001')
        existing.dvdid = 'SAMPLE-001'
        existing.title = 'Existing title'
        existing.cover = 'https://img.example.test/existing-cover.jpg'
        existing.preview_pics = ['https://img.example.test/existing-still.jpg']
        missav = MovieInfo('SAMPLE-001')
        missav.dvdid = 'SAMPLE-001'
        missav.title = 'MissAV title'
        missav.cover = 'https://img.example.test/fanart.jpg'
        missav.plot = 'Synthetic plot'
        movie = Movie('SAMPLE-001')
        with patch.object(main, 'Cfg', return_value=cfg):
            main.info_summary(movie, {'existing': existing, 'missavfix': missav})
        info = movie.info
        self.assertEqual(info.cover, 'https://img.example.test/existing-cover.jpg')
        self.assertEqual(info.covers, ['https://img.example.test/existing-cover.jpg',
                                       'https://img.example.test/fanart.jpg'])
        self.assertEqual(info.preview_pics, ['https://img.example.test/existing-still.jpg'])
        self.assertEqual(info.plot, 'Synthetic plot')


if __name__ == '__main__':
    unittest.main()
