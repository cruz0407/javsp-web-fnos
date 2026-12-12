"""Gyutto optional fields and error-page handling."""
from __future__ import annotations

import sys
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp.datatype import MovieInfo
from javsp.web import gyutto
from javsp.web.exceptions import WebsiteError

FIXTURES = Path(__file__).parent / 'fixtures' / 'gyutto'


def response(body: str, status: int = 200) -> Mock:
    value = Mock(status_code=status, url='https://gyutto.com/i/item266923')
    value.text = body
    value.content = body.encode('euc-jp')
    value.encoding = 'euc-jp'
    value.apparent_encoding = 'euc-jp'
    return value


class GyuttoParseTests(unittest.TestCase):
    def parse(self, name: str, status: int = 200):
        body = FIXTURES.joinpath(name).read_text(encoding='utf-8')
        with patch.object(gyutto, 'request_get', return_value=response(body, status)):
            movie = MovieInfo('GYUTTO-266923')
            gyutto.parse_data(movie)
            return movie

    def test_normal_page_parses_optional_fields_and_artwork(self):
        movie = self.parse('normal.html')
        self.assertEqual(movie.title, 'テスト作品 タイトル')
        self.assertEqual(movie.producer, 'テストサークル')
        self.assertEqual(movie.genre, ['ジャンルA', 'ジャンルB'])
        self.assertEqual(movie.publish_date, '2024-01-02')
        self.assertEqual(movie.plot, 'これはテスト用のあらすじです。')
        self.assertEqual(movie.cover, 'https://gyutto.com/cover.jpg')
        self.assertEqual(movie.preview_pics, ['https://gyutto.com/cover.jpg',
                                              'https://gyutto.com/p1.jpg',
                                              'https://gyutto.com/p2.jpg'])

    def test_partial_page_leaves_missing_optional_fields_untouched(self):
        movie = self.parse('partial.html')
        self.assertEqual(movie.title, '部分項目だけの作品')
        self.assertEqual(movie.producer, 'サークルB')
        self.assertIsNone(movie.genre)
        self.assertIsNone(movie.publish_date)

    def test_error_page_fails_instead_of_publishing_a_success(self):
        with self.assertRaises(WebsiteError):
            self.parse('error.html')

    def test_http_403_is_blocked_and_404_is_not_found(self):
        from javsp.web.exceptions import MovieNotFoundError, SiteBlocked

        body = FIXTURES.joinpath('normal.html').read_text(encoding='utf-8')
        with patch.object(gyutto, 'request_get', return_value=response(body, 403)):
            with self.assertRaises(SiteBlocked):
                gyutto.parse_data(MovieInfo('GYUTTO-266923'))
        with patch.object(gyutto, 'request_get', return_value=response(body, 404)):
            with self.assertRaises(MovieNotFoundError):
                gyutto.parse_data(MovieInfo('GYUTTO-266923'))


if __name__ == '__main__':
    unittest.main()
