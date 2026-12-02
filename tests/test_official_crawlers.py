"""Run the five production parsers against offline response fixtures."""
import json
import sys
import unittest
from pathlib import Path
from types import SimpleNamespace as NS
from unittest.mock import patch

import requests
import yaml
from lxml import html

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))
from javsp.crawler_sources import built_in_paths, load_crawler, migrate_selection
from javsp.datatype import MovieInfo
from javsp.web.exceptions import CredentialError, MovieNotFoundError


def response(url, value):
    reply = requests.Response()
    reply.status_code = 200
    reply.url = url
    reply._content = (json.dumps(value) if isinstance(value, dict) else value).encode('utf-8')
    reply.encoding = 'utf-8'
    return reply


class OfficialCrawlerTests(unittest.TestCase):
    def test_default_and_opt_in_sources_follow_site_priority(self):
        built_ins = built_in_paths()
        names = {'jabusfix', 'javlibfix', 'javdbfix', 'airavfix', 'jav321fix'}
        self.assertTrue(names <= built_ins.keys())
        defaults = yaml.safe_load((ROOT / 'vendor/JavSP/config.yml').read_text(encoding='utf-8'))
        active = set().union(*defaults['crawler']['selection'].values())
        self.assertTrue({'jabusfix', 'javdbfix', 'jav321fix', 'javlib'} <= active)
        self.assertFalse(active & {'airavfix', 'javlibfix', 'javbus', 'javdb', 'jav321', 'airav'})
        old = {'normal': ['javbus', 'javlibfix', 'javlib', 'jabusfix'], 'fc2': ['javlib', 'javlibfix']}
        selected, warnings = migrate_selection(old, built_ins, {}, set())
        self.assertEqual(selected, {'normal': ['jabusfix', 'javlibfix'], 'fc2': ['javlib']})
        self.assertEqual(migrate_selection(selected, built_ins, {}, set()), (selected, []))
        self.assertTrue(any('javlib' in warning and 'javlibfix' in warning for warning in warnings))

    def test_jabusfix_parses_poster_and_gallery_and_reports_confirmation(self):
        mod = load_crawler('jabusfix')
        markup = '''<html><div class="container"><h3>ABC-001 Test title</h3>
          <a class="bigImage"><img src="/cover.jpg"></a>
          <div id="sample-waterfall"><a href="/still.jpg"></a></div>
          <div class="info"><p><span>識別碼:</span><span>ABC-001</span></p>
          <p><span>發行日期:</span>2026-01-01</p><p><span>長度:</span>80分鐘</p></div></div></html>'''
        url = mod.base_url.rstrip('/') + '/ABC-001'
        movie = MovieInfo('ABC-001')
        with patch.object(mod.request, 'get', return_value=response(url, markup)) as fetch:
            mod.parse_data(movie)
        self.assertEqual(fetch.call_count, 1)
        self.assertEqual(movie.title, 'Test title')
        self.assertTrue(movie.cover.endswith('/cover.jpg'))
        self.assertTrue(movie.preview_pics[0].endswith('/still.jpg'))
        confirmation = response(url, '<html><head><title>Age Verification</title></head></html>')
        with patch.object(mod.request, 'get', return_value=confirmation) as fetch:
            with self.assertRaises(CredentialError):
                mod.parse_data(MovieInfo('ABC-001'))
            self.assertEqual(fetch.call_count, 1)

    def test_javdbfix_uses_matching_card_and_publishes_detail_images(self):
        mod = load_crawler('javdbfix')
        host = mod.base_url
        search = '<div class="movie-list"><a class="box" href="/v/test"><div class="video-title"><strong>ABC-001</strong> Test title</div></a></div>'
        detail = '''<html><div class="video-detail"><div class="movie-panel-info"><p><strong>番號:</strong><span>ABC-001</span></p></div>
          <h2 class="current-title">ABC-001 Test title</h2><img class="video-cover" src="/cover.jpg">
          <a data-fancybox="gallery" href="/still.jpg"></a></div></html>'''
        movie = MovieInfo('ABC-001')
        with patch.object(mod, 'create_request', return_value=mod.request), patch.object(mod.request, 'get',
                side_effect=[response(host + '/search?q=ABC-001', search), response(host + '/v/test', detail)]) as fetch:
            mod.parse_data(movie)
        self.assertEqual([c.args[0].split(host)[1] for c in fetch.call_args_list], ['/search?q=ABC-001', '/v/test'])
        self.assertEqual((movie.title, movie.cover, movie.preview_pics), ('Test title', host + '/cover.jpg', [host + '/still.jpg']))

    def test_javlibfix_accepts_exact_direct_detail_without_optional_fields(self):
        mod = load_crawler('javlibfix')
        detail = '''<div id="rightcolumn"><h3><a>ABC-001 Test title</a></h3>
          <img id="video_jacket_img" src="//cdn.example.test/cover.jpg">
          <div id="video_info"><div id="video_id"><table><tr><td class="text">ABC-001</td></tr></table></div></div></div>'''
        movie = MovieInfo('ABC-001')
        with patch.object(mod.request, 'get', return_value=response(mod.permanent_url + '/cn/?v=test', detail)):
            mod.parse_data(movie)
        self.assertEqual((movie.title, movie.cover, movie.preview_pics), ('Test title', 'https://cdn.example.test/cover.jpg', None))

    def test_airavfix_keeps_gallery_and_reports_missing_number(self):
        mod = load_crawler('airavfix')
        payload = {'count': 1, 'result': {'barcode': 'ABC-001', 'name': 'Test title', 'description': '',
                   'tags': [], 'actors': [], 'factories': [], 'publish_date': '2026-01-01',
                   'img_url': 'https://cdn.example.test/cover.jpg', 'images': ['https://cdn.example.test/still.jpg']}}
        url = mod.base_url + '/api/video/barcode/ABC-001?lng=zh-TW'
        movie = MovieInfo('ABC-001')
        with patch.object(mod, 'Cfg', return_value=NS(crawler=NS(hardworking=False))), \
                patch.object(mod.request, 'get', return_value=response(url, payload)):
            mod.parse_data(movie)
        self.assertEqual((movie.title, movie.cover, movie.preview_pics), ('Test title', payload['result']['img_url'], payload['result']['images']))
        with patch.object(mod.request, 'get', return_value=response(url, {'count': 0})), self.assertRaises(MovieNotFoundError):
            mod.parse_data(MovieInfo('ABC-001'))

    def test_jav321fix_parses_confirmed_match_and_skips_foreign_images(self):
        mod = load_crawler('jav321fix')
        page = html.fromstring('''<html><head><link rel="canonical" href="https://www.jav321.com/video/abc00001"></head>
          <div class="panel-heading"><h3>Test title</h3></div><div class="col-md-9"><b>品番</b>: ABC-001</div>
          <div class="col-xs-12 col-md-12"><p>
          <a><img class="img-responsive" src="https://cdn.example.test/video/abc00001/cover.jpg"></a>
          <a><img class="img-responsive" src="https://cdn.example.test/video/other/still.jpg"></a>
          <a><img class="img-responsive" src="https://cdn.example.test/video/abc00001/still.jpg"></a>
          </p></div></html>''')
        movie = MovieInfo('ABC-001')
        with patch.object(mod, 'post_html', return_value=page) as fetch:
            mod.parse_data(movie)
        self.assertEqual(fetch.call_args.kwargs['data'], {'sn': 'ABC-001'})
        self.assertEqual((movie.title, movie.cover, movie.preview_pics), ('Test title',
                         'https://cdn.example.test/video/abc00001/cover.jpg', ['https://cdn.example.test/video/abc00001/still.jpg']))


if __name__ == '__main__':
    unittest.main()
