"""Offline tests for the five bundled CookieCloud-only crawlers."""
import json
import os
import sys
import tempfile
import unittest
from importlib import import_module
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import requests

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'vendor/JavSP'))
load_crawler = import_module('javsp.crawler_sources').load_crawler
base = import_module('javsp.web.base')
javdbfix = load_crawler('javdbfix')
errors = import_module('javsp.web.exceptions')
CredentialError, SiteBlocked, WebsiteError = errors.CredentialError, errors.SiteBlocked, errors.WebsiteError

URL = 'https://one.example.test/path?private'
OTHER = 'https://other.test/path'


def page(status=200, body='<html>fixture</html>', url=URL):
    r = requests.Response()
    r.url, r.status_code, r.encoding = url, status, 'utf-8'
    r._content = body.encode()
    return r


class CookieOnlyTests(unittest.TestCase):
    def setUp(self):
        folder = self.enterContext(tempfile.TemporaryDirectory())
        path = Path(folder) / 'snapshot.json'
        path.write_text(json.dumps({'example.test': {
            'ok': 'fixture', 'expired': {'value': 'private', 'expires': 1},
            'wrong': {'value': 'private', 'domain': 'unrelated.test'},
            'path': {'value': 'private', 'path': '/pat'},
            'secure': {'value': 'fixture', 'secure': True},
            '_cfuvid': 'private', '__cf_chl_x': 'private', 'cf_clearance': 'fixture', '__cf_bm': 'fixture'},
            'other.test': {'other': 'fixture'}}))
        self.enterContext(patch.dict(os.environ, JAVSP_COOKIECLOUD_FILE=str(path), JAVSP_CF_COOKIE_PASSTHROUGH='1'))
        self.fetch = self.enterContext(patch.object(base, 'bounded_request'))
        self.manual = self.enterContext(patch.object(base, 'manual_page', return_value=None))
        self.browser = self.enterContext(patch.object(base, 'browser_fallback'))
        self.addCleanup(self.manual.assert_not_called)
        self.addCleanup(self.browser.assert_not_called)

    def test_redirect_reselects_domain_and_keeps_user_agent(self):
        redirect = page(302)
        redirect.headers['Location'] = OTHER
        self.fetch.side_effect = [redirect, page(url=OTHER)]
        req = base.Request(cookiecloud_only=True)
        req.cookies.update({'default': 'fixture', '__cf_chl_local': 'private', '_cfuvid': 'private'})
        req.get(URL)
        first, second = self.fetch.call_args_list
        self.assertFalse(first.kwargs['allow_redirects'])
        self.assertEqual(set(first.kwargs['cookies']), {'ok', 'secure', 'cf_clearance', '__cf_bm', 'default'})
        self.assertEqual(set(second.kwargs['cookies']), {'other'})
        for call in (first, second):
            self.assertEqual(call.kwargs['headers']['User-Agent'], base.headers['User-Agent'])

    def test_disabled_passthrough_and_secure(self):
        os.environ['JAVSP_CF_COOKIE_PASSTHROUGH'] = 'off'
        self.fetch.return_value = page()
        req = base.Request(cookiecloud_only=True)
        req.cookies['cf_clearance'] = 'private'
        req.get(URL.replace('https:', 'http:'))
        self.assertEqual(set(self.fetch.call_args.kwargs['cookies']), {'ok'})

    def test_challenge_never_enters_browser_or_returns_page(self):
        network = base.Cfg().network.model_copy(update={'manual_browser_enabled': True, 'flaresolverr_enabled': False})
        with patch.object(base, 'Cfg', return_value=SimpleNamespace(network=network)):
            for name in ('javlib', 'jabusfix', 'javdbfix', 'jav321fix', 'airavfix'):
                with self.subTest(name=name):
                    req = load_crawler(name).request
                    self.fetch.return_value = page(403, '<title>Just a moment</title>cloudflare private')
                    with self.assertRaisesRegex(SiteBlocked, 'CookieCloud') as caught:
                        req.get(URL, delay_raise=True)
                    self.assertNotRegex(str(caught.exception), 'private|FlareSolverr|人工|fixture')
        self.fetch.return_value = page()
        self.fetch.return_value.headers['cf-mitigated'] = 'challenge'
        with self.assertRaisesRegex(SiteBlocked, '缺失|过期'):
            req.post('https://missing.test', {})

    def test_javlibfix_no_window_if_disabled_or_no_challenge(self):
        req = load_crawler('javlibfix').request
        manual = self.enterContext(patch('javsp.flaresolverr.manual_solve'))
        network = base.Cfg().network.model_copy(update={'manual_browser_enabled': True, 'flaresolverr_enabled': True})
        with patch.object(base, 'Cfg', return_value=SimpleNamespace(network=network)):
            for status in (200, 403, 429, 503):
                self.fetch.return_value = page(status)
                self.assertEqual(req.get(URL, delay_raise=True).status_code, status)
        with patch.object(base, 'Cfg', return_value=SimpleNamespace(network=SimpleNamespace(manual_browser_enabled=False))):
            self.fetch.return_value = page(403, '<title>Just a moment</title>cloudflare')
            with self.assertRaisesRegex(SiteBlocked, 'CookieCloud'):
                req.get(URL)
        manual.assert_not_called()

    def test_javlibfix_window_receives_only_scoped_snapshot_metadata(self):
        req = load_crawler('javlibfix').request
        manual = self.enterContext(patch('javsp.flaresolverr.manual_solve', return_value=page()))
        network = base.Cfg().network.model_copy(update={'manual_browser_enabled': True, 'flaresolverr_enabled': True})
        self.fetch.return_value = page(403, '<title>Just a moment</title>cloudflare')
        with patch.object(base, 'Cfg', return_value=SimpleNamespace(network=network)):
            req.get(URL)
        self.fetch.assert_called_once()
        manual.assert_called_once()
        entries = manual.call_args.args[2]
        self.assertEqual(set(entries), set(self.fetch.call_args.kwargs['cookies']))
        self.assertEqual(entries['cf_clearance']['domain'], 'example.test')

    def test_enabled_legacy_services_are_not_used_either(self):
        network = base.Cfg().network.model_copy(update={'manual_browser_enabled': True, 'flaresolverr_enabled': True})
        self.fetch.return_value = page(503, '<title>Just a moment</title>cloudflare')
        with patch.object(base, 'Cfg', return_value=SimpleNamespace(network=network)), \
                self.assertRaisesRegex(SiteBlocked, 'UA'):
            base.Request(cookiecloud_only=True).get(URL)
        self.fetch.assert_called_once()

    def test_challenge_stops_before_search_and_mirror_retries(self):
        self.fetch.return_value = page(200, '<title>Attention required</title>cf-chl')
        for name in ('javlibfix', 'jabusfix', 'jav321fix'):
            self.fetch.reset_mock()
            with self.subTest(name=name), self.assertRaises(SiteBlocked):
                load_crawler(name).parse_data(SimpleNamespace(dvdid='TEST-001'))
            self.fetch.assert_called_once()

    def test_post_redirect_changes_to_get_without_forwarding_search(self):
        redirect = page(303)
        redirect.headers['Location'] = OTHER
        self.fetch.side_effect = [redirect, page(url=OTHER)]
        base.Request(cookiecloud_only=True).post(URL, {'query': 'private'})
        first, second = self.fetch.call_args_list
        self.assertIs(first.args[0], requests.post)
        self.assertIs(second.args[0], requests.get)
        self.assertNotIn('data', second.kwargs)
        self.assertEqual(set(second.kwargs['cookies']), {'other'})

    def test_db_unrecognized_search_is_not_a_success_or_a_challenge(self):
        self.fetch.return_value = page(body='<title>private</title><div>fixture</div>')
        with patch.object(javdbfix, 'base_url', URL), self.assertRaises(WebsiteError) as caught:
            javdbfix.parse_data(SimpleNamespace(dvdid='TEST-001'))
        self.assertNotRegex(str(caught.exception), 'private|fixture|TEST-001')
        self.fetch.assert_called_once()

    def test_db_rebuild_then_mirror_and_exhaustion(self):
        self.enterContext(patch.object(javdbfix, 'candidate_urls', return_value=[URL, OTHER]))
        self.enterContext(patch.object(javdbfix, 'base_url', URL))
        self.fetch.side_effect = [requests.Timeout(), page(503), page(url=OTHER)]
        javdbfix.get_html_wrapper(URL)
        self.assertEqual(self.fetch.call_count, 3)
        self.assertEqual(set(self.fetch.call_args.kwargs['cookies']), {'other'})
        self.fetch.reset_mock()
        self.fetch.side_effect = [page(body=' ')] * 4
        with self.assertRaisesRegex(WebsiteError, '空响应') as caught:
            javdbfix.get_html_wrapper(URL)
        self.assertNotIn('private', str(caught.exception))
        self.assertEqual(self.fetch.call_count, 4)

    def test_db_terminal_errors_stop_immediately(self):
        for response, kind in [(page(429), SiteBlocked), (page(403), SiteBlocked),
                               (page(url='https://one.example.test/login'), CredentialError),
                               (page(404), WebsiteError), (WebsiteError('fixture'), WebsiteError),
                               (page(503, '<title>Just a moment</title>cloudflare'), SiteBlocked)]:
            self.fetch.reset_mock()
            self.fetch.side_effect = [response]
            with self.assertRaises(kind):
                javdbfix.get_html_wrapper(URL)
            self.assertEqual(self.fetch.call_count, 1)
