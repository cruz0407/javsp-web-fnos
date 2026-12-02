"""Offline response shapes observed in public same-site metadata."""
import sys
import json
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))
from javsp.crawler_sources import load_crawler
from javsp.datatype import MovieInfo
from javsp.web.exceptions import MovieDuplicateError, MovieNotFoundError, SiteBlocked, WebsiteError
from test_official_crawlers import response


class JavBusTests(unittest.TestCase):
    def setUp(self):
        self.site = load_crawler('jabusfix')
        self.url = 'https://www.javbus.com/en/ABC-001'
        self.detail = '''<div class="container"><h3>ABC-001 Example</h3>
          <a class="bigImage" href="/poster.jpg"><img src="/poster.jpg"></a>
          <div id="sample-waterfall"><a href="/sample.jpg"></a><a href="/sample.jpg#copy"></a></div>
          <div class="col-md-3 info"><p><span>ID:</span><span>ABC-001</span></p>
          <p><span>Length:</span>74min</p><p><span>Studio:</span><a>Example studio</a></p></div></div>'''

    def parse(self, movie, detail):
        with patch.object(self.site.request, 'get', return_value=response(self.url, detail)):
            self.site.parse_data(movie)

    def test_english_id_with_optional_date_missing(self):
        movie = MovieInfo('abc-001')
        self.parse(movie, self.detail)
        self.assertEqual((movie.dvdid, movie.title, movie.publish_date, movie.duration, movie.producer),
                         ('ABC-001', 'Example', None, '74', 'Example studio'))
        self.assertEqual(movie.cover, 'https://www.javbus.com/poster.jpg')
        self.assertEqual(movie.preview_pics, ['https://www.javbus.com/sample.jpg'])

    def test_wrong_detail_does_not_publish_metadata(self):
        movie = MovieInfo('ABC-001')
        wrong = self.detail.replace('ID:', '識別碼:').replace('<span>ABC-001</span>', '<span>ABC-0010</span>')
        with self.assertRaises(MovieNotFoundError):
            self.parse(movie, wrong)
        self.assertEqual((movie.title, movie.cover), (None, None))

    def test_matching_detail_without_poster_still_returns_gallery(self):
        movie = MovieInfo('ABC-001')
        self.parse(movie, self.detail.replace('<a class="bigImage" href="/poster.jpg"><img src="/poster.jpg"></a>', ''))
        self.assertIsNone(movie.cover)
        self.assertEqual(movie.preview_pics, ['https://www.javbus.com/sample.jpg'])


class JavLibraryTests(unittest.TestCase):
    host = 'https://library.example.test'
    detail = '''<html><body><div><div id="rightcolumn"><div><h3><a>ABC-001 Example</a></h3></div>
      <img id="video_jacket_img" src="//cdn.example.test/jacket.jpg">
      <div id="video_info"><div id="video_id"><table><tr><td class="text">ABC-001</td></tr></table></div></div>
      <div class="previewthumbs"><a href="/full.jpg"><img src="/small.jpg"></a>
      <a href="/full.jpg#copy"><img src="/smaller.jpg"></a>
      <a href="/external-listing"><img src="/fallback.jpg"></a><img src="/standalone.jpg"></div></div></div></body></html>'''

    def parse(self, name, movie, *responses):
        crawler = load_crawler(name)
        with patch.object(crawler, 'base_url', self.host), patch.object(crawler.request, 'get', side_effect=responses) as fetch:
            crawler.parse_data(movie)
            return [r.args[0] for r in fetch.call_args_list]

    def test_both_variants_extract_gallery_at_the_matching_detail(self):
        for name in ('javlib', 'javlibfix'):
            with self.subTest(name=name):
                movie = MovieInfo('abc-001')
                self.parse(name, movie, response(self.host + '/cn/?v=valid', self.detail))
                self.assertEqual(movie.title, 'Example')
                self.assertEqual(movie.cover, 'https://cdn.example.test/jacket.jpg')
                self.assertEqual(movie.preview_pics, [self.host + '/full.jpg', self.host + '/fallback.jpg',
                                                       self.host + '/standalone.jpg'])

    def test_default_source_rejects_an_exact_card_linking_to_a_wrong_detail(self):
        search = '<div class="video" id="vid"><a href="?v=wrong" title="Example"><div class="id">ABC-001</div></a></div>'
        movie = MovieInfo('ABC-001')
        with self.assertRaises(WebsiteError):
            self.parse('javlib', movie, response(self.host + '/cn/vl_searchbyid.php?keyword=ABC-001', search),
                       response(self.host + '/cn/?v=wrong', self.detail.replace('ABC-001', 'ABC-0010')))
        self.assertIsNone(movie.title)

    def test_both_variants_prefer_the_only_exact_non_bluray(self):
        cards = '''<div id="videos">
          <div class="video" id="prefix"><a href="./?v=prefix" title="different"><div class="id">ABC-0010</div></a></div>
          <div class="video" id="bluray"><a href="./?v=bluray" title="Example ブルーレイディスク"><div class="id">ABC-001</div></a></div>
          <div class="video" id="valid"><a href="./?v=valid" title="Example DVD"><div class="id">ABC-001</div></a></div></div>'''
        search = self.host + '/cn/vl_searchbyid.php?keyword=ABC-001'
        detail = self.host + '/cn/?v=valid'
        for name in ('javlib', 'javlibfix'):
            with self.subTest(name=name):
                movie = MovieInfo('ABC-001')
                urls = self.parse(name, movie, response(search, cards), response(detail, self.detail))
                self.assertEqual((urls, movie.title), ([search, detail], 'Example'))
                with self.assertRaises(MovieDuplicateError):
                    self.parse(name, MovieInfo('ABC-001'), response(search, cards.replace('ブルーレイディスク', 'DVD')))


class FanzaTests(unittest.TestCase):
    cdn = 'https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/48midv00010/'

    def setUp(self):
        self.site = load_crawler('fanza')
        self.detail_url = 'https://video.dmm.co.jp/av/content/?id=48midv00010'
        self.item = {'id': '48midv00010', 'makerContentId': 'MIDV-010', 'title': 'Example',
                     'duration': 5340, 'makerReleasedAt': None, 'maker': {'name': 'Studio'},
                     'packageImage': {'largeUrl': self.cdn + '48midv00010pl.jpg',
                                      'mediumUrl': self.cdn + '48midv00010ps.jpg'},
                     'sampleImages': [{'imageUrl': self.cdn + '48midv00010-1.jpg'},
                                      {'imageUrl': self.cdn + '48midv00010-1.jpg#copy'},
                                      {'imageUrl': self.cdn + '48midv00010-2.jpg'}]}

    def parse(self, movie, payload):
        api = 'https://api.video.dmm.co.jp/graphql'
        with patch.object(self.site.request, 'get', return_value=response(self.detail_url, '<html></html>')), \
                patch.object(self.site.api_request, 'post', return_value=response(api, payload)) as fetch:
            self.site.parse_data(movie)
            return fetch.call_args

    def test_migrated_detail_preserves_cid_and_ranks_catalog_artwork(self):
        movie = MovieInfo(cid='48midv00010')
        call = self.parse(movie, {'data': {'ppvContent': self.item}})
        self.assertEqual(call.args[0], 'https://api.video.dmm.co.jp/graphql')
        self.assertEqual((movie.cid, movie.title, movie.duration, movie.publish_date, movie.producer),
                         ('48midv00010', 'Example', '89', None, 'Studio'))
        self.assertEqual((movie.big_cover, movie.cover), (self.cdn + '48midv00010pl.jpg', self.cdn + '48midv00010ps.jpg'))
        self.assertEqual(movie.preview_pics, [self.cdn + '48midv00010jp-1.jpg', self.cdn + '48midv00010jp-2.jpg'])
        self.assertEqual(json.loads(call.args[1])['variables'], {'id': '48midv00010'})

    def test_missing_primary_cover_and_other_sample_paths_keep_catalog_urls(self):
        movie = MovieInfo(cid='48MIDV00010')
        other = 'https://pics.dmm.co.jp/digital/video/48midv00010/other.jpg'
        self.item['sampleImages'] = [{'imageUrl': other}]
        self.item['packageImage']['largeUrl'] = None
        self.item['makerReleasedAt'] = '2021-02-18T15:00:00Z'
        self.parse(movie, {'data': {'ppvContent': self.item}})
        self.assertEqual((movie.cid, movie.publish_date, movie.big_cover, movie.cover, movie.preview_pics),
                         ('48midv00010', '2021-02-19', None, self.cdn + '48midv00010ps.jpg', [other]))

    def test_legacy_search_keeps_only_exact_cid_and_tries_next_candidate(self):
        root = 'https://www.dmm.co.jp'
        default = root + '/digital/videoa/-/detail/=/cid=48midv00010/'
        first = root + '/digital/anime/-/detail/=/cid=48midv00010/'
        second = root + '/mono/nikkatsu/-/detail/=/cid=48midv00010/'
        foreign = root + '/digital/videoa/-/detail/=/cid=48midv000100/'
        search = '<ul id="list">' + ''.join(f'<li><div><p><a href="{url}">Example</a></p></div></li>'
                                          for url in (second, first + '?ad=1', first, foreign)) + '</ul>'
        missing = response(default, '<html>Missing</html>')
        missing.status_code = 404
        wrong = response(first, '<table><tr><td>品番：</td><td>48midv000100</td></tr></table>')
        api = 'https://api.video.dmm.co.jp/graphql'
        movie = MovieInfo(cid='48midv00010')
        with patch.object(self.site.request, 'get', side_effect=[missing, response(root + '/search/', search),
                wrong, response(self.detail_url, '<html></html>')]) as fetch, \
                patch.object(self.site.api_request, 'post', return_value=response(api, {'data': {'ppvContent': self.item}})):
            self.site.parse_data(movie)
        self.assertEqual([call.args[0] for call in fetch.call_args_list][2:], [first, second])
        self.assertEqual((movie.cid, movie.title), ('48midv00010', 'Example'))

    def test_wrong_cid_with_same_maker_number_is_not_a_match(self):
        movie = MovieInfo(cid='48midv00010')
        self.item['id'] = 'midv00010'
        with self.assertRaises(WebsiteError):
            self.parse(movie, {'data': {'ppvContent': self.item}})
        self.assertEqual((movie.cid, movie.title), ('48midv00010', None))

    def test_null_and_graphql_errors_have_distinct_outcomes(self):
        for payload, expected in (({'data': {'ppvContent': None}}, MovieNotFoundError),
                                  ({'errors': [{'message': 'fixture error'}], 'data': {'ppvContent': None}}, WebsiteError),
                                  ({'data': {}}, WebsiteError)):
            with self.subTest(payload=payload), self.assertRaises(expected):
                self.parse(MovieInfo(cid='48midv00010'), payload)

    def test_age_gate_is_not_parsed_as_a_product(self):
        url = 'https://www.dmm.co.jp/age_check/=/?rurl=fixture'
        with patch.object(self.site.request, 'get', return_value=response(url, '<html><title>年齢認証 - FANZA</title></html>')), \
                self.assertRaises(SiteBlocked):
            self.site.parse_data(MovieInfo(cid='48midv00010'))


class FC2Tests(unittest.TestCase):
    url = 'https://adult.contents.fc2.com/article/4996298/'
    original = 'https://storage201000.contents.fc2.com/file/poster.jpg'
    thumb = 'https://contents-thumbnail2.fc2.com/w276/storage201000.contents.fc2.com/file/poster.jpg'
    first_still = 'https://contents-thumbnail2.fc2.com/w1280/storage201000.contents.fc2.com/file/sample.jpg'

    def setUp(self):
        self.site = load_crawler('fc2')
        self.detail = f'''<html><head><meta property="og:url" content="{self.url}">
          <meta property="og:image" content="{self.original}"></head><body>
          <div class="items_article_left"><div class="items_article_headerInfo"><h3>Example</h3></div>
          <div class="items_article_MainitemThumb"><span><img src="{self.thumb}"></span></div>
          <ul data-feed="sample-images"><li><a href="{self.first_still}"></a></li>
          <li><a href="{self.first_still}#copy"></a></li></ul></div></body></html>'''

    def parse(self, movie, markup):
        with patch.object(self.site, 'request_get', return_value=response(self.url, markup)), \
                patch.object(self.site, 'Cfg', return_value=SimpleNamespace(crawler=SimpleNamespace(hardworking=False))):
            self.site.parse_data(movie)

    def test_canonical_og_cover_is_distinct_from_the_first_still(self):
        movie = MovieInfo('fc2-ppv-4996298')
        self.parse(movie, self.detail)
        self.assertEqual((movie.dvdid, movie.big_cover, movie.cover, movie.preview_pics),
                         ('FC2-4996298', self.original, self.thumb, [self.first_still]))

    def test_rejects_wrong_product_even_when_final_request_url_matches(self):
        movie = MovieInfo('FC2-4996298')
        with self.assertRaises(MovieNotFoundError):
            self.parse(movie, self.detail.replace('/article/4996298/', '/article/49962980/'))
        self.assertIsNone(movie.title)

    def test_soft_not_found_is_a_not_found(self):
        with self.assertRaises(MovieNotFoundError):
            self.parse(MovieInfo('FC2-9999999'), '<html><title>找不到您要找的商品 | FC2電子市場</title></html>')


if __name__ == '__main__':
    unittest.main()
