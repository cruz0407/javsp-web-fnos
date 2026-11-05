import importlib.util
import sys
import unittest
from datetime import timedelta
from pathlib import Path
from types import SimpleNamespace as NS
from unittest.mock import patch
import requests

ROOT=Path(__file__).resolve().parents[1]
sys.path.insert(0,str(ROOT/'vendor/JavSP'))
from javsp import config, datatype, flaresolverr
from javsp.web import base

SEARCH='<html><title>Search</title><div class="movie-list"><a class="box" href="/v/test"><div class="video-title"><strong>TEST-001</strong> Card title</div><img src="/cover.jpg"></a></div></html>'
DETAIL='<html><title>Film</title><div class="video-detail"><h2 class="current-title">TEST-001 Film title</h2><img class="video-cover" src="/cover.jpg"><div class="movie-panel-info"><div><strong>番號:</strong><span>TEST-001</span></div><div><strong>日期:</strong><span>2020-01-02</span></div></div></div></html>'


def response(body,url='https://javdb.test/search?q=TEST-001',status=200):
    result=requests.Response();result.url=url;result.status_code=status;result.encoding='utf-8'
    result._content=body.encode();result._content_consumed=True;return result


class PairedCrawlerTests(unittest.TestCase):
    def setUp(self):
        self.network=NS(timeout=timedelta(seconds=10),proxy_server=None,proxy_free={config.CrawlerID.javdb:'https://javdb.test'},flaresolverr_enabled=False,manual_browser_enabled=False)
        self.enterContext(patch.object(config,'Cfg',return_value=NS(network=self.network)))
        self.enterContext(patch.object(base,'Cfg',return_value=NS(network=self.network)))
        self.enterContext(patch.object(datatype,'GenreMap',return_value=NS(map=lambda items:items)))
        spec=importlib.util.spec_from_file_location('paired_javdb',ROOT/'examples/crawlers/javdbfix_v5.py')
        self.module=importlib.util.module_from_spec(spec);spec.loader.exec_module(self.module)

    def test_search_and_details_use_shared_request_and_preserve_parser(self):
        with patch.object(self.module.request,'get',side_effect=[response(SEARCH),response(DETAIL,'https://javdb.test/v/test')]) as get:
            movie=datatype.MovieInfo('TEST-001');self.module.parse_data(movie)
        self.assertEqual(movie.title,'Film title')
        self.assertEqual(movie.cover,'https://javdb.test/cover.jpg')
        self.assertEqual(movie.publish_date,'2020-01-02')
        self.assertEqual(get.call_count,2)

    def test_core_manual_fallback_is_used_in_both_search_and_detail(self):
        self.network.manual_browser_enabled=True
        challenge=response('<title>Just a moment...</title>cloudflare',status=403)
        challenge.headers['cf-mitigated']='challenge'
        with patch.object(base,'bounded_request',return_value=challenge),patch.object(flaresolverr,'manual_solve',side_effect=[response(SEARCH),response(DETAIL,'https://javdb.test/v/test')]) as manual:
            movie=datatype.MovieInfo('TEST-001');self.module.parse_data(movie)
        self.assertEqual(movie.title,'Film title');self.assertEqual(manual.call_count,2)

    def test_manual_cancellation_is_not_swallowed_as_another_mirror_retry(self):
        from javsp.web.exceptions import SiteBlocked
        with patch.object(self.module.request,'get',side_effect=SiteBlocked('人工验证已取消')) as get:
            with self.assertRaisesRegex(SiteBlocked,'已取消'):
                self.module.parse_data(datatype.MovieInfo('TEST-001'))
        self.assertEqual(get.call_count,1)


if __name__=='__main__':unittest.main()
