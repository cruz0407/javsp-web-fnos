"""Offline contracts for the site parsers touched by the #162-D crawler sweep."""
import sys
import unittest
from pathlib import Path
from unittest.mock import patch

import requests
from lxml import html as lxml_html

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))
from javsp.datatype import MovieInfo  # noqa: E402
from javsp.web import avwiki, javdb, javdbfix  # noqa: E402


def response(url, body, status=200):
    reply = requests.Response()
    reply.status_code = status
    reply.url = url
    reply._content = body.encode('utf-8')
    reply.encoding = 'utf-8'
    return reply


AVWIKI_DETAIL = '''<html><body>
<header><div><a class="image-link-border">
  <img src="https://img.example.test/ABC-123.jpg"
       srcset="https://img.example.test/ABC-123-small.jpg 300w, https://img.example.test/ABC-123-large.jpg 600w">
</a></div></header>
<section class="article-body">
  <div><p>【ABC-123】Sample title</p></div>
  <dl class="dltable">
    <dt>メーカー</dt><dd><a>Maker</a></dd>
    <dt>AV女優名</dt><dd><a>Actor A</a><a>Actor B</a></dd>
    <dt>メーカー品番</dt><dd>ABC-123</dd>
    <dt>シリーズ</dt><dd><a>Series</a></dd>
    <dt>配信開始日</dt><dd>2020-01-01</dd>
  </dl>
</section>
</body></html>'''

AVWIKI_DETAIL_MINIMAL = '''<html><body>
<header><div><a class="image-link-border"><img src="https://img.example.test/XYZ-456.jpg"></a></div></header>
<section class="article-body">
  <div><p>【XYZ-456】Second title</p></div>
  <dl class="dltable">
    <dt>メーカー</dt><dd><a>Other Maker</a></dd>
    <dt>メーカー品番</dt><dd>XYZ-456</dd>
  </dl>
</section>
</body></html>'''


class AvWikiTests(unittest.TestCase):
    def parse(self, avid, markup):
        with patch.object(avwiki, 'request_get', return_value=response(f'https://av-wiki.test/{avid}', markup)):
            movie = MovieInfo(avid)
            avwiki.parse_data(movie)
        return movie

    def test_detail_without_citation_element_still_parses(self):
        movie = self.parse('ABC-123', AVWIKI_DETAIL)
        self.assertEqual(movie.title, 'Sample title')
        self.assertEqual(movie.cover, 'https://img.example.test/ABC-123-large.jpg')
        self.assertEqual(movie.dvdid, 'ABC-123')
        self.assertEqual(movie.producer, 'Maker')
        self.assertEqual(movie.actress, ['Actor A', 'Actor B'])
        self.assertEqual(movie.serial, 'Series')
        self.assertEqual(movie.publish_date, '2020-01-01')
        self.assertFalse(movie.uncensored)

    def test_src_only_cover_and_missing_optional_rows(self):
        movie = self.parse('XYZ-456', AVWIKI_DETAIL_MINIMAL)
        self.assertEqual(movie.title, 'Second title')
        self.assertEqual(movie.cover, 'https://img.example.test/XYZ-456.jpg')
        self.assertIsNone(movie.serial)
        self.assertIsNone(movie.publish_date)


def javdb_search(avid='ABC-123'):
    return (
        '<html><body><div class="movie-list">'
        f'<div class="video-title"><strong>{avid}</strong></div>'
        f'<a class="box" href="/v/{avid.lower()}"></a>'
        '</div></body></html>'
    )


def javdb_detail(actor_row, avid='ABC-123'):
    return f'''<html><body><section><div><div class="video-detail">
  <h2><strong class="current-title">{avid} Sample title</strong></h2>
  <img class="video-cover" src="https://img.example.test/{avid}.jpg">
  <nav class="panel movie-panel-info">
    <div><span>{avid}</span></div>
    <div><strong>日期:</strong><span>2020-01-01</span></div>
    <div><strong>時長:</strong><span>120分鍾</span></div>
    <div><strong>片商:</strong><span>Maker</span></div>
    {actor_row}
  </nav>
</div></div></section></body></html>'''


class JavDbLegacyTests(unittest.TestCase):
    def parse(self, detail):
        movie = MovieInfo('ABC-123')
        with patch.object(javdb, 'base_url', 'https://javdb.test'), \
                patch.object(javdb, 'get_html_wrapper',
                             side_effect=[lxml_html.fromstring(javdb_search()), lxml_html.fromstring(detail)]):
            javdb.parse_data(movie)
        return movie

    def test_actor_list_without_gender_markers_is_kept(self):
        movie = self.parse(javdb_detail('<div><strong>演員:</strong><span><a>Actor A</a><a>Actor B</a></span></div>'))
        self.assertEqual(movie.actress, ['Actor A', 'Actor B'])
        self.assertEqual((movie.title, movie.duration, movie.producer), ('Sample title', '120', 'Maker'))

    def test_gender_markers_pair_with_the_actor_that_follows(self):
        movie = self.parse(javdb_detail(
            '<div><strong>演員:</strong><span><a>Actor A</a><strong>♀</strong>'
            '<a>Actor B</a><strong>♂</strong></span></div>'))
        self.assertEqual(movie.actress, ['Actor A'])

    def test_missing_actor_field_is_optional(self):
        movie = self.parse(javdb_detail(''))
        self.assertIsNone(movie.actress)
        self.assertEqual(movie.title, 'Sample title')


JDBFIX_SEARCH = (
    '<html><body><div class="movie-list">'
    '<a class="box" href="/v/xyz456"><div class="video-title"><strong>XYZ-456</strong></div></a>'
    '</div></body></html>'
)


def javdbfix_detail(actor_row):
    return f'''<html><body><div class="video-detail">
  <nav class="panel movie-panel-info">
    <p><strong>番號:</strong><span>XYZ-456</span></p>
    <p><strong>日期:</strong><span>2020-01-01</span></p>
    {actor_row}
  </nav>
  <h2 class="current-title">XYZ-456 Sample title</h2>
  <img class="video-cover" src="/cover.jpg">
</div></body></html>'''


class JavDbFixTests(unittest.TestCase):
    def parse(self, detail):
        movie = MovieInfo('XYZ-456')
        search = 'https://javdb.test/search?q=XYZ-456'
        with patch.object(javdbfix, 'base_url', 'https://javdb.test'), \
                patch.object(javdbfix, 'create_request', return_value=javdbfix.request), \
                patch.object(javdbfix.request, 'get', side_effect=[
                    response(search, JDBFIX_SEARCH),
                    response('https://javdb.test/v/xyz456', detail),
                ]):
            javdbfix.parse_data(movie)
        return movie

    def test_actor_list_without_gender_markers_is_kept(self):
        movie = self.parse(javdbfix_detail(
            '<p><strong>演員:</strong><span><a>Actor A</a><a>Actor B</a></span></p>'))
        self.assertEqual(movie.actress, ['Actor A', 'Actor B'])
        self.assertEqual(movie.title, 'Sample title')

    def test_gender_markers_still_select_only_the_female_actor(self):
        movie = self.parse(javdbfix_detail(
            '<p><strong>演員:</strong><span><a>Actor A</a><strong>♀</strong>'
            '<a>Actor B</a><strong>♂</strong></span></p>'))
        self.assertEqual(movie.actress, ['Actor A'])


if __name__ == '__main__':
    unittest.main()
