"""Run the five production parsers against offline response fixtures."""
import json
import os
import sys
import tempfile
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

    def test_jabusfix_parses_poster_and_gallery(self):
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

    def test_jabusfix_reports_age_confirmation_and_login_without_browser_profiles(self):
        mod = load_crawler('jabusfix')
        url = mod.base_url.rstrip('/') + '/ABC-001'
        for final_url, page in ((url, '<html><head><title>Age Verification</title></head></html>'),
                                (mod.permanent_url + '/login', '<html><head><title>Login</title></head></html>')):
            with self.subTest(final_url=final_url), patch.dict(os.environ), \
                    patch.object(mod.request, 'get', return_value=response(final_url, page)) as fetch:
                os.environ.pop('LOCALAPPDATA', None)
                with self.assertRaisesRegex(CredentialError, '未找到可用'):
                    mod.parse_data(MovieInfo('ABC-001'))
                fetch.assert_called_once_with(url, delay_raise=True)

    def test_jabusfix_retries_with_filtered_browser_cookie_pool(self):
        mod = load_crawler('jabusfix')
        url = mod.base_url.rstrip('/') + '/ABC-001'
        signed_in = {'age': 'confirmed'}
        rejected = {'age': 'rejected'}
        entries = [{'site': 'www.javbus.com', 'cookies': signed_in},
                   {'site': 'javbus.com', 'cookies': rejected},
                   {'site': 'unrelated.test', 'cookies': {'session': 'foreign'}}]
        responses = [response(mod.permanent_url + '/doc/driver-verify', '<html>verify</html>'),
                     response(mod.permanent_url + '/login', '<html>login</html>'),
                     response(url, '<html><head><title>Movie</title></head></html>')]
        with patch.object(mod, 'request', mod.create_request()), \
                patch.object(mod, 'get_browsers_cookies', return_value=entries), \
                patch('javsp.web.base.bounded_request', side_effect=responses) as fetch:
            _, final_url = mod.get_html_wrapper(url, 'ABC-001')
        self.assertEqual(final_url, url)
        self.assertEqual([call.args[1] for call in fetch.call_args_list], [url, url, url])
        self.assertEqual([call.kwargs['cookies'] for call in fetch.call_args_list], [{}, rejected, signed_in])

    def test_jabusfix_selects_cookiecloud_cookies_for_each_mirror_host(self):
        mod = load_crawler('jabusfix')
        mirror, official = 'https://mirror.example.test', mod.permanent_url
        with tempfile.TemporaryDirectory() as directory:
            cookies = Path(directory) / 'cookies.json'
            cookies.write_text(json.dumps({'mirror.example.test': {'scope': 'mirror'},
                                           'javbus.com': {'scope': 'official'}}), encoding='utf-8')
            with patch.dict(os.environ, JAVSP_COOKIECLOUD_FILE=str(cookies)), \
                    patch.object(mod, 'base_url', mirror), patch.object(mod, 'request', mod.create_request()), \
                    patch('javsp.web.base.bounded_request', side_effect=[requests.exceptions.SSLError('TLS fixture'),
                        response(official + '/ABC-001', '<html><head><title>Movie</title></head></html>')]) as fetch:
                _, final_url = mod.get_html_wrapper(mirror + '/ABC-001', 'ABC-001')
        self.assertEqual(final_url, official + '/ABC-001')
        self.assertEqual([(call.args[1], call.kwargs['cookies']) for call in fetch.call_args_list],
                         [(mirror + '/ABC-001', {'scope': 'mirror'}), (official + '/ABC-001', {'scope': 'official'})])

    def test_legacy_snapshot_mirror_defaults_preserve_configured_mirrors(self):
        from javsp.config import Cfg, CrawlerID

        payload = yaml.safe_load((ROOT / 'vendor/JavSP/config.yml').read_text(encoding='utf-8'))
        payload['network']['proxy_free'] = {'javlib': 'https://library.example.test'}
        parsed = Cfg.model_validate(payload).network.proxy_free
        self.assertEqual(str(parsed[CrawlerID.javbus]), 'https://www.javbus.com/')
        self.assertEqual(str(parsed[CrawlerID.javdb]), 'https://javdb575.com/')
        payload['network']['proxy_free']['javbus'] = 'https://custom.example.test'
        self.assertEqual(str(Cfg.model_validate(payload).network.proxy_free[CrawlerID.javbus]), 'https://custom.example.test/')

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

    def test_jav321fix_reads_the_plot_row_after_the_video_player(self):
        mod = load_crawler('jav321fix')
        page = html.fromstring((ROOT / 'tests/fixtures/plot-fallback/jav321-MIDE-307.html').read_text(encoding='utf-8'))
        movie = MovieInfo('MIDE-307')
        with patch.object(mod, 'post_html', return_value=page):
            mod.parse_data(movie)
        self.assertEqual(movie.plot, 'MIDE-307 の日本語あらすじ（フィクスチャ）。')

    def test_jav321fix_leaves_an_empty_description_empty(self):
        mod = load_crawler('jav321fix')
        page = html.fromstring((ROOT / 'tests/fixtures/plot-fallback/jav321-MIUM-1457.html').read_text(encoding='utf-8'))
        movie = MovieInfo('MIUM-1457')
        with patch.object(mod, 'post_html', return_value=page):
            mod.parse_data(movie)
        self.assertIsNone(movie.plot)


class Fc2CrawlerTests(unittest.TestCase):
    def test_japanese_delisted_page_is_not_found_not_structure_error(self):
        mod = load_crawler('fc2')
        url = 'https://adult.contents.fc2.com/article/2526023/'
        page = ('<html><head><title>お探しの商品が見つかりませんでした | '
                'FC2コンテンツマーケット</title></head><body></body></html>')
        movie = MovieInfo('FC2-2526023')
        with patch.object(mod, 'request_get', return_value=response(url, page)) as fetch:
            with self.assertRaises(MovieNotFoundError):
                mod.parse_data(movie)
        self.assertEqual(fetch.call_args.args[0], url)
        self.assertEqual((movie.title, movie.cover), (None, None))


class JavMenuCrawlerTests(unittest.TestCase):
    page = '''<html><body><div class="col-md-9 px-1 px-md-0">
      <h1> FC2-2498047 Observed title 免費AV在線看 </h1>
      <div class="single-video">{cover}</div>
      <div class="card-body"><div class="d-flex"><span>番號: </span><a>FC2</a><span>-2498047</span></div>
        <div class="d-flex"><span>發佈於: </span><span>2021-12-08</span></div>
        <div class="d-flex"><span>時長: </span><span>92分鐘</span></div>
        <div class="d-flex"><span>女優: </span><div><a>Actress</a></div></div></div>
      <a data-fancybox="gallery" href="https://cdn.example.test/still.jpg"></a>
      </div></body></html>'''

    def parse(self, cover):
        mod = load_crawler('javmenu')
        url = 'https://mrzyx.xyz/FC2-2498047'
        movie = MovieInfo('FC2-2498047')
        with patch.object(mod.request, 'get', return_value=response(url, self.page.format(cover=cover))):
            mod.parse_data(movie)
        return movie

    def test_layout_with_changed_padding_and_image_cover_parses(self):
        movie = self.parse('<img src="https://cdn.example.test/cover.jpg">')
        self.assertEqual((movie.dvdid, movie.title, movie.cover, movie.publish_date, movie.duration, movie.actress),
                         ('FC2-2498047', 'Observed title', 'https://cdn.example.test/cover.jpg',
                          '2021-12-08', '92', ['Actress']))
        self.assertEqual(movie.preview_pics, ['https://cdn.example.test/still.jpg'])

    def test_video_poster_cover_still_parses(self):
        movie = self.parse('<video poster=" https://cdn.example.test/poster.jpg "></video>')
        self.assertEqual(movie.cover, 'https://cdn.example.test/poster.jpg')


if __name__ == '__main__':
    unittest.main()
