"""Run the five production parsers against offline response fixtures."""
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import requests
import yaml
from lxml import html

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))
from javsp.crawler_sources import built_in_paths, load_crawler, migrate_selection
from javsp.datatype import MovieInfo
from javsp.web.exceptions import CredentialError, MovieNotFoundError, SiteBlocked


FIXTURES = ROOT / 'tests/fixtures/site-adapt'


def fixture(name):
    return (FIXTURES / name).read_text(encoding='utf-8')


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
        # avsox 搜索页已失效，不再进入新默认；脚本仍保留供旧预设与自定义源使用。
        self.assertNotIn('avsox', active)
        self.assertIn('avsox', built_ins)
        legacy, _ = migrate_selection({'normal': ['avsox']}, built_ins, {}, set())
        self.assertEqual(legacy, {'normal': ['avsox']})
        old = {'normal': ['javbus', 'javlibfix', 'javlib', 'jabusfix'], 'fc2': ['javlib', 'javlibfix']}
        selected, warnings = migrate_selection(old, built_ins, {}, set())
        self.assertEqual(selected, {'normal': ['jabusfix', 'javlibfix'], 'fc2': ['javlib']})
        self.assertEqual(migrate_selection(selected, built_ins, {}, set()), (selected, []))
        self.assertTrue(any('javlib' in warning and 'javlibfix' in warning for warning in warnings))

    def test_jabusfix_parses_poster_and_gallery(self):
        mod = load_crawler('jabusfix')
        markup = fixture('javbus-detail.html')
        url = mod.base_url.rstrip('/') + '/ABC-001'
        movie = MovieInfo('ABC-001')
        with patch.object(mod.request, 'get', return_value=response(url, markup)) as fetch:
            mod.parse_data(movie)
        self.assertEqual(fetch.call_count, 1)
        self.assertEqual(movie.title, 'Example title')
        self.assertEqual(movie.cover, 'https://www.javbus.com/pics/cover/abc_b.jpg')
        self.assertEqual(movie.preview_pics, ['https://www.javbus.com/pics/sample/abc-1.jpg',
                                             'https://www.javbus.com/pics/sample/abc-2.jpg'])
        self.assertEqual((movie.dvdid, movie.publish_date, movie.duration), ('ABC-001', '2026-01-02', '80'))
        self.assertEqual((movie.genre, movie.actress), (['Drama', 'Uncensored'], ['Actor A', 'Actor B']))
        self.assertEqual(movie.actress_pics, {'Actor A': 'https://www.javbus.com/pics/actress/a.jpg'})
        self.assertTrue(movie.uncensored)
        self.assertEqual((movie.director, movie.producer, movie.publisher, movie.serial),
                         ('Director A', 'Studio A', 'Label A', 'Series A'))

    def test_jabusfix_uses_age_cookie_and_searches_exact_card_after_404(self):
        mod = load_crawler('jabusfix')
        host = mod.permanent_url
        detail_url = host + '/ABC-001'
        search_url = host + '/search/ABC-001'
        movie = MovieInfo('abc-001')
        with patch.object(mod.request, 'get', side_effect=[
                response(detail_url, '<html><head><title>404 Page Not Found!</title></head></html>'),
                response(search_url, fixture('javbus-search.html')),
                response(detail_url, fixture('javbus-detail.html'))]) as fetch:
            mod.parse_data(movie)
        self.assertEqual([call.args[0] for call in fetch.call_args_list],
                         [host + '/abc-001', host + '/search/abc-001', host + '/ABC-001'])
        self.assertEqual((movie.dvdid, movie.title), ('ABC-001', 'Example title'))
        self.assertEqual(mod.create_request().cookies, {'dv': '1'})
        self.assertEqual(mod.create_request({'age': 'confirmed'}).cookies,
                         {'dv': '1', 'age': 'confirmed'})

    def test_jabusfix_search_matches_number_without_separator(self):
        mod = load_crawler('jabusfix')
        host = mod.permanent_url
        with patch.object(mod.request, 'get', return_value=response(
                host + '/search/ABC001', fixture('javbus-search.html'))):
            self.assertEqual(mod.search_movie('ABC001'), host + '/ABC-001')

    def test_jabusfix_reports_blocked_and_timeout(self):
        mod = load_crawler('jabusfix')
        host = mod.permanent_url
        blocked = requests.Response()
        blocked.status_code = 403
        blocked.url = host + '/ABC-001'
        blocked._content = b'blocked'
        with patch.object(mod.request, 'get', return_value=blocked), self.assertRaises(SiteBlocked):
            mod.parse_data(MovieInfo('ABC-001'))
        with patch.object(mod.request, 'get', side_effect=requests.exceptions.ReadTimeout('timeout')), \
                self.assertRaises(requests.exceptions.ReadTimeout):
            mod.parse_data(MovieInfo('ABC-001'))

    def test_jabusfix_falls_back_from_parked_mirror_to_official(self):
        mod = load_crawler('jabusfix')
        mirror = 'https://mirror.example.test'
        parked = '<html><head><title>Redirecting...</title></head><body>Loading</body></html>'
        with patch.object(mod, 'base_url', mirror), patch.object(mod.request, 'get', side_effect=[
                response(mirror + '/ABC-001', parked),
                response(mod.permanent_url + '/ABC-001', fixture('javbus-detail.html'))]) as fetch:
            movie = MovieInfo('ABC-001')
            mod.parse_data(movie)
        self.assertEqual([call.args[0] for call in fetch.call_args_list],
                         [mirror + '/ABC-001', mod.permanent_url + '/ABC-001'])
        self.assertEqual(movie.title, 'Example title')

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
        self.assertEqual([call.kwargs['cookies'] for call in fetch.call_args_list],
                         [{'dv': '1'}, {'dv': '1', **rejected}, {'dv': '1', **signed_in}])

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
                         [(mirror + '/ABC-001', {'scope': 'mirror', 'dv': '1'}),
                          (official + '/ABC-001', {'scope': 'official', 'dv': '1'})])

    def test_legacy_snapshot_mirror_defaults_preserve_configured_mirrors(self):
        from javsp.config import Cfg, CrawlerID

        payload = yaml.safe_load((ROOT / 'vendor/JavSP/config.yml').read_text(encoding='utf-8'))
        payload['network']['proxy_free'] = {'javlib': 'https://library.example.test'}
        parsed = Cfg.model_validate(payload).network.proxy_free
        self.assertEqual(str(parsed[CrawlerID.javbus]), 'https://www.javbus.com/')
        self.assertEqual(str(parsed[CrawlerID.javdb]), 'https://javdb.com/')
        payload['network']['proxy_free']['javbus'] = 'https://custom.example.test'
        self.assertEqual(str(Cfg.model_validate(payload).network.proxy_free[CrawlerID.javbus]), 'https://custom.example.test/')

    def test_javdbfix_uses_matching_card_and_publishes_detail_images(self):
        mod = load_crawler('javdbfix')
        host = mod.base_url
        search = '<div class="movie-list"><a class="box" href="/v/test"><div class="video-title"><strong>ABC-001</strong> Test title</div></a></div>'
        detail = '''<html><div class="video-detail"><div class="movie-panel-info"><p><strong>番號:</strong><span>ABC-001</span></p></div>
          <h2 class="current-title">ABC-001 Test title</h2><img class="video-cover" src="/cover.jpg">
          <a data-fancybox="gallery" href="/cover.jpg"></a>
          <a data-fancybox="gallery" href="/samples/abc_l_0.jpg"></a>
          <a data-fancybox="gallery" href="/still.jpg"></a></div></html>'''
        movie = MovieInfo('ABC-001')
        with patch.object(mod, 'create_request', return_value=mod.request), patch.object(mod.request, 'get',
                side_effect=[response(host + '/search?q=ABC-001', search), response(host + '/v/test', detail)]) as fetch:
            mod.parse_data(movie)
        self.assertEqual([c.args[0].split(host)[1] for c in fetch.call_args_list], ['/search?q=ABC-001', '/v/test'])
        self.assertEqual((movie.title, movie.cover, movie.preview_pics), ('Test title', host + '/cover.jpg', [host + '/still.jpg']))

    def test_javdbfix_skips_parked_mirror_and_uses_next_candidate(self):
        mod = load_crawler('javdbfix')
        host = mod.permanent_url
        parked = '<html><head><title>Redirecting...</title></head><body>Loading</body></html>'
        search = '<div class="movie-list"><a class="box" href="/v/test"><div class="video-title"><strong>ABC-001</strong> Test title</div></a></div>'
        detail = '''<html><div class="video-detail"><div class="movie-panel-info"><p><strong>番號:</strong><span>ABC-001</span></p></div>
          <h2 class="current-title">ABC-001 Test title</h2></div></html>'''
        movie = MovieInfo('ABC-001')
        with patch.object(mod, 'base_url', 'https://mirror.example.test'), \
                patch.object(mod, 'create_request', return_value=mod.request), \
                patch.object(mod.request, 'get', side_effect=[
                    response('https://mirror.example.test/search?q=ABC-001', parked),
                    response('https://mirror.example.test/search?q=ABC-001', parked),
                    response(host + '/search?q=ABC-001', search),
                    response(host + '/v/test', detail)]) as fetch:
            mod.parse_data(movie)
        self.assertEqual(movie.title, 'Test title')
        self.assertEqual([call.args[0].split('?')[0] for call in fetch.call_args_list],
                         ['https://mirror.example.test/search', 'https://mirror.example.test/search',
                          host + '/search', host + '/v/test'])

    def test_javlibfix_accepts_exact_direct_detail_without_optional_fields(self):
        mod = load_crawler('javlibfix')
        detail = '''<div id="rightcolumn"><h3><a>ABC-001 Test title</a></h3>
          <img id="video_jacket_img" src="//cdn.example.test/cover.jpg">
          <div id="video_info"><div id="video_id"><table><tr><td class="text">ABC-001</td></tr></table></div></div></div>'''
        movie = MovieInfo('ABC-001')
        with patch.object(mod.request, 'get', return_value=response(mod.permanent_url + '/cn/?v=test', detail)):
            mod.parse_data(movie)
        self.assertEqual((movie.title, movie.cover, movie.preview_pics), ('Test title', 'https://cdn.example.test/cover.jpg', None))

    def test_airavfix_searches_exact_card_then_parses_detail(self):
        mod = load_crawler('airavfix')
        host = mod.base_url
        movie = MovieInfo('ABC-001')
        with patch.object(mod.request, 'get', side_effect=[
                response(host + '/search_result?kw=ABC-001', fixture('airav-search.html')),
                response(host + '/video?hid=hid-abc', fixture('airav-detail.html'))]) as fetch:
            mod.parse_data(movie)
        self.assertEqual([call.args[0] for call in fetch.call_args_list],
                         [host + '/search_result?kw=ABC-001', host + '/video?hid=hid-abc'])
        self.assertEqual((movie.dvdid, movie.title, movie.plot), ('ABC-001', 'Example title', 'Example plot'))
        self.assertEqual(movie.cover, 'https://airav.io/storage/cover/big/hid-abc.jpg')
        self.assertEqual((movie.publish_date, movie.genre, movie.actress, movie.producer),
                         ('2026-01-02', ['Drama', 'HD'], ['Actor A'], 'Studio A'))
        self.assertIsNone(movie.preview_pics)

    def test_airavfix_checks_detail_when_search_cards_have_no_number(self):
        mod = load_crawler('airavfix')
        host = mod.base_url
        search = '<div class="oneVideo"><a href="/video?hid=hid-abc"><h5>Example title</h5></a></div>'
        with patch.object(mod.request, 'get', side_effect=[
                response(host + '/search_result?kw=ABC-001', search),
                response(host + '/video?hid=hid-abc', fixture('airav-detail.html'))]) as fetch:
            movie = MovieInfo('ABC-001')
            mod.parse_data(movie)
        self.assertEqual([call.args[0] for call in fetch.call_args_list],
                         [host + '/search_result?kw=ABC-001', host + '/video?hid=hid-abc'])
        self.assertEqual((movie.dvdid, movie.title), ('ABC-001', 'Example title'))

    def test_airavfix_reports_missing_and_blocked(self):
        mod = load_crawler('airavfix')
        host = mod.base_url
        url = host + '/search_result?kw=ABC-001'
        with patch.object(mod.request, 'get', return_value=response(url, '<html>沒有結果</html>')), \
                self.assertRaises(MovieNotFoundError):
            mod.parse_data(MovieInfo('ABC-001'))
        blocked = requests.Response()
        blocked.status_code = 403
        blocked.url = url
        blocked._content = b'blocked'
        with patch.object(mod.request, 'get', return_value=blocked), self.assertRaises(SiteBlocked):
            mod.parse_data(MovieInfo('ABC-001'))

    def test_airavfix_leaves_optional_fields_empty(self):
        mod = load_crawler('airavfix')
        host = mod.base_url
        search = '<div class="oneVideo"><a href="/video?hid=hid-abc"><h5>ABC-001 Example</h5></a></div>'
        detail = ('<div class="video-title"><h1>ABC-001 Example</h1></div>'
                  '<div class="info-list"><ul><li>番號：<span>ABC-001</span></li></ul></div>')
        with patch.object(mod.request, 'get', side_effect=[
                response(host + '/search_result?kw=ABC-001', search),
                response(host + '/video?hid=hid-abc', detail)]):
            movie = MovieInfo('ABC-001')
            mod.parse_data(movie)
        self.assertEqual((movie.title, movie.cover, movie.plot, movie.publish_date),
                         ('Example', None, None, None))
        self.assertEqual((movie.genre, movie.actress, movie.producer, movie.preview_pics),
                         ([], [], None, None))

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
