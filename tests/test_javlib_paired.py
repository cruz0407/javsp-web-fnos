"""Synthetic JavLibrary pages through the real shared Request boundary."""
import importlib.util
import sys
import unittest
from datetime import timedelta
from pathlib import Path
from types import SimpleNamespace as NS
from unittest.mock import patch
import requests

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))
from javsp import config, datatype, flaresolverr
from javsp.web import base

SEARCH = '''<html><title>Search</title><div id="videos">
<div class="video" id="bad"><a href="?v=bad">missing id</a></div>
<div class="video" id="found"><a href="?v=movie"><div class="id">TEST-001</div></a></div>
</div></html>'''
DETAIL = '''<html><title>Film</title><body><section><div id="rightcolumn">
<div><h3><a>TEST-001 Film title</a></h3></div><img id="video_jacket_img" src="/cover.jpg">
<div id="video_info"><div id="video_id"><td class="text">TEST-001</td></div></div>
</div></section></body></html>'''


def response(body, url='https://www.javlibrary.com/cn/vl_searchbyid.php?keyword=TEST-001', status=200):
    item=requests.Response();item.url=url;item.status_code=status;item.encoding='utf-8'
    item._content=body.encode();item._content_consumed=True
    return item


class PairedLibraryTests(unittest.TestCase):
    def setUp(self):
        self.network=NS(timeout=timedelta(seconds=10),proxy_server=None,
            proxy_free={config.CrawlerID.javlib:'https://mirror.test'},flaresolverr_enabled=True,
            flaresolverr_url='http://flaresolverr:8191/v1',flaresolverr_timeout=20,
            flaresolverr_proxy='',manual_browser_enabled=False)
        self.enterContext(patch.object(config,'Cfg',return_value=NS(network=self.network)))
        self.enterContext(patch.object(base,'Cfg',return_value=NS(network=self.network)))
        spec=importlib.util.spec_from_file_location('paired_javlib',ROOT/'examples/crawlers/javlibfix_v4.py')
        self.script=importlib.util.module_from_spec(spec);spec.loader.exec_module(self.script)

    def test_flare_solver_html_is_parsed_and_missing_optional_fields_are_allowed(self):
        challenge=response('<title>Just a moment...</title>cloudflare',status=403)
        challenge.headers['cf-mitigated']='challenge'
        with patch.object(base,'bounded_request',return_value=challenge),patch.object(flaresolverr,'solve',return_value=response(DETAIL)) as solve:
            movie=datatype.MovieInfo('TEST-001');self.script.parse_data(movie)
        self.assertEqual(movie.title,'Film title')
        self.assertEqual(movie.cover,'https://www.javlibrary.com/cover.jpg')
        self.assertEqual(solve.call_count,1)

    def test_search_and_details_share_request_and_resolve_relative_url(self):
        with patch.object(self.script.request,'get',side_effect=[response(SEARCH),response(DETAIL,'https://www.javlibrary.com/cn/?v=movie')]) as get:
            movie=datatype.MovieInfo('TEST-001');self.script.parse_data(movie)
        self.assertEqual(get.call_args.args[0],'https://www.javlibrary.com/cn/vl_searchbyid.php?v=movie')
        self.assertEqual(movie.title,'Film title')

    def test_ssl_failure_uses_mirror_without_disabling_certificate_verification(self):
        with patch.object(self.script.request,'get',side_effect=[requests.exceptions.SSLError('secret'),response(DETAIL,'https://mirror.test/cn/?v=movie')]) as get:
            movie=datatype.MovieInfo('TEST-001');self.script.parse_data(movie)
        self.assertEqual(get.call_args_list[0].args[0].split('/')[2],'www.javlibrary.com')
        self.assertEqual(get.call_args.args[0].split('/')[2],'mirror.test')

    def test_cancel_and_rate_limit_never_restart_at_another_mirror(self):
        from javsp.web.exceptions import SiteBlocked
        with patch.object(self.script.request,'get',side_effect=SiteBlocked('人工验证已取消')) as get:
            with self.assertRaisesRegex(SiteBlocked,'已取消'):self.script.parse_data(datatype.MovieInfo('TEST-001'))
        self.assertEqual(get.call_count,1)
        with patch.object(self.script.request,'get',return_value=response('limited',status=429)) as get:
            with self.assertRaisesRegex(SiteBlocked,'429'):self.script.parse_data(datatype.MovieInfo('TEST-001'))
        self.assertEqual(get.call_count,1)

    def test_browser_challenge_failure_tries_configured_mirror(self):
        from javsp.web.exceptions import BrowserChallengeError
        with patch.object(self.script,'Cfg',return_value=NS(network=self.network)), \
                patch.object(self.script.request,'get',side_effect=[
                    BrowserChallengeError('solver challenge failed'),
                    response(DETAIL,'https://mirror.test/cn/?v=movie')]) as get:
            movie=datatype.MovieInfo('TEST-001');self.script.parse_data(movie)
        self.assertEqual(get.call_count,2)
        self.assertEqual(get.call_args_list[1].args[0].split('/')[2],'mirror.test')
        self.assertEqual(movie.title,'Film title')

    def test_wrong_movie_and_unexpected_page_are_explicit_errors(self):
        from javsp.web.exceptions import WebsiteError
        for html,reason in [(DETAIL.replace('TEST-001','OTHER-002'),'不匹配'),('<html><title>Unknown</title></html>','搜索结果')]:
            with patch.object(self.script.request,'get',return_value=response(html)):
                with self.assertRaisesRegex(WebsiteError,reason):self.script.parse_data(datatype.MovieInfo('TEST-001'))

    def test_duplicate_identifiers_are_not_silently_selected(self):
        from javsp.web.exceptions import MovieDuplicateError
        duplicate=SEARCH.replace('</div></html>','<div class="video" id="again"><a href="?v=another"><div class="id">TEST-001</div></a></div></div></html>')
        with patch.object(self.script.request,'get',return_value=response(duplicate)):
            with self.assertRaises(MovieDuplicateError):self.script.parse_data(datatype.MovieInfo('TEST-001'))

    def test_manual_fallback_remains_compatible_when_automatic_solver_fails(self):
        from javsp.web.exceptions import WebsiteError
        self.network.manual_browser_enabled=True
        challenge=response('<title>Just a moment...</title>cloudflare',status=403)
        challenge.headers['cf-mitigated']='challenge'
        with patch.object(base,'bounded_request',return_value=challenge),patch.object(flaresolverr,'solve',side_effect=WebsiteError('automatic failed')),patch.object(flaresolverr,'manual_solve',return_value=response(DETAIL)) as manual:
            movie=datatype.MovieInfo('TEST-001');self.script.parse_data(movie)
        self.assertEqual(movie.title,'Film title');self.assertEqual(manual.call_count,1)


if __name__=='__main__':unittest.main()
