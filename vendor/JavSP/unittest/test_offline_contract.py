"""Independent offline contracts for fixed crawler responses.

The live ``test_crawlers.py`` suite still runs against the public sites and its
results stay separate.  These cases replay fixed bodies from
``tests/fixtures/site-adapt`` so a parser regression is visible without a
network dependency or a fixture rewrite.
"""
from __future__ import annotations

import json
import sys
from pathlib import Path
from unittest.mock import patch

import requests

ROOT = Path(__file__).resolve().parents[3]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp.crawler_sources import load_crawler
from javsp.datatype import MovieInfo
from javsp.web import health

FIXTURES = ROOT / 'tests/fixtures/site-adapt'


def fixture(name: str) -> str:
    return (FIXTURES / name).read_text(encoding='utf-8')


def response(url: str, value) -> requests.Response:
    reply = requests.Response()
    reply.status_code = 200
    reply.url = url
    reply._content = (json.dumps(value) if isinstance(value, dict) else value).encode('utf-8')
    reply.encoding = 'utf-8'
    return reply


def test_fixed_javbus_detail_contract():
    module = load_crawler('jabusfix')
    url = module.base_url.rstrip('/') + '/ABC-001'
    movie = MovieInfo('ABC-001')
    with patch.object(module.request, 'get',
                      return_value=response(url, fixture('javbus-detail.html'))) as fetch:
        module.parse_data(movie)
    assert fetch.call_count == 1
    assert (movie.dvdid, movie.title) == ('ABC-001', 'Example title')
    assert movie.cover == 'https://www.javbus.com/pics/cover/abc_b.jpg'
    assert movie.preview_pics == ['https://www.javbus.com/pics/sample/abc-1.jpg',
                                  'https://www.javbus.com/pics/sample/abc-2.jpg']


def test_fixed_airav_search_and_detail_contract():
    module = load_crawler('airavfix')
    host = module.base_url
    movie = MovieInfo('ABC-001')
    with patch.object(module.request, 'get', side_effect=[
            response(host + '/search_result?kw=ABC-001', fixture('airav-search.html')),
            response(host + '/video?hid=hid-abc', fixture('airav-detail.html'))]) as fetch:
        module.parse_data(movie)
    assert [call.args[0] for call in fetch.call_args_list] == [
        host + '/search_result?kw=ABC-001', host + '/video?hid=hid-abc']
    assert (movie.dvdid, movie.title, movie.plot) == ('ABC-001', 'Example title', 'Example plot')
    assert movie.cover == 'https://airav.io/storage/cover/big/hid-abc.jpg'


def test_fixed_403_bodies_are_classified_from_evidence():
    challenge = requests.Response()
    challenge.status_code = 403
    challenge.headers['cf-mitigated'] = 'challenge'
    challenge._content = b'<html>Just a moment...</html>'
    generic = requests.Response()
    generic.status_code = 403
    generic._content = b'<html>forbidden</html>'
    assert health.classify_exception(requests.HTTPError('403', response=challenge)) == 'challenge_required'
    assert health.classify_exception(requests.HTTPError('403', response=generic)) == 'blocked'