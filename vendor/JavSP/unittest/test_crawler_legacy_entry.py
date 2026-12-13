"""Retired javbus/airav module names must use the enabled fixed parsers."""
from __future__ import annotations

import sys
from pathlib import Path
from unittest.mock import patch

import requests

ROOT = Path(__file__).resolve().parents[3]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp.datatype import MovieInfo
from javsp.web import airav, airavfix, javbus, jabusfix

FIXTURES = ROOT / 'tests/fixtures/site-adapt'


def fixture(name: str) -> str:
    return (FIXTURES / name).read_text(encoding='utf-8')


def response(url: str, body: str) -> requests.Response:
    reply = requests.Response()
    reply.status_code = 200
    reply.url = url
    reply._content = body.encode('utf-8')
    reply.encoding = 'utf-8'
    return reply


def test_javbus_legacy_entry_parses_with_fixed_implementation():
    assert javbus.parse_data is jabusfix.parse_data
    assert javbus.parse_clean_data is jabusfix.parse_clean_data

    movie = MovieInfo('ABC-123')
    url = jabusfix.base_url.rstrip('/') + '/ABC-123'
    body = fixture('javbus-legacy-ABC-123.html')
    with patch.object(jabusfix.request, 'get', return_value=response(url, body)):
        javbus.parse_clean_data(movie)

    assert (movie.dvdid, movie.title) == ('ABC-123', 'Legacy title')
    assert movie.duration == '80'
    assert movie.genre == ['Drama', 'Uncensored']
    assert movie.genre_id is None
    assert movie.actress == ['Actor A', 'Actor B']
    host = jabusfix.base_url.rstrip('/')
    assert movie.preview_pics == [
        host + '/pics/sample/abc-1.jpg',
        host + '/pics/sample/abc-2.jpg',
    ]


def test_airav_legacy_entry_parses_with_fixed_implementation():
    assert airav.parse_data is airavfix.parse_data
    assert airav.search_movie is airavfix.search_movie

    movie = MovieInfo('XYZ-456')
    host = airavfix.base_url
    search = fixture('airav-search-legacy-XYZ-456.html')
    detail = fixture('airav-detail-legacy-XYZ-456.html')
    with patch.object(airavfix.request, 'get', side_effect=[
            response(host + '/search_result?kw=XYZ-456', search),
            response(host + '/video?hid=hid-xyz', detail)]):
        airav.parse_data(movie)

    assert (movie.dvdid, movie.title, movie.plot) == ('site_XYZ-456', 'Legacy title', 'Legacy plot')
    assert movie.genre == ['Drama', 'HD']
    assert movie.actress == ['Actor A']
    assert movie.producer == 'Studio A'
    assert movie.publish_date == '2026-01-02'
