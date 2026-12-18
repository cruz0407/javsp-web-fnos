from pathlib import Path
import json
import os
import tempfile
import unittest
import time
from types import SimpleNamespace
from unittest.mock import patch

from fastapi import FastAPI
from fastapi.testclient import TestClient

from javsp_web import discovery, discovery_api, storage, subscriptions, task_store
from javsp_web.auth import SESSION_COOKIE, create_session


def fc2_movie(rank, identifier, title):
    href = f'/article_search.php?id={identifier}'
    label_class = 'c-ranklabel-121' if rank <= 3 else 'c-ranklabel-120'
    return (f'<div class="c-ranklist-110"><div class="c-ranklist-110_tmb"><span class="{label_class}">{rank}</span>'
            f'<a href="{href}"><img src="//contents-thumbnail2.fc2.com/cover.jpg"></a></div>'
            f'<div><a href="{href}">{title}</a></div></div>')


def missav_card(code, title, cover='https://d.surrit.com/covers/card.jpg'):
    slug = code.lower()
    href = f'https://missav.live/en/{slug}'
    return (f'<div class="thumbnail group"><div><a href="{href}" alt="{slug}">'
            f'<img data-src="{cover}" src="data:image/png;base64,placeholder"></a></div>'
            f'<div class="my-2 text-sm text-nord4 truncate"><a class="text-secondary group-hover:text-primary" '
            f'href="{href}" alt="{slug}">{title}</a></div></div>')


def javlibrary_page(*items):
    return ('<html><div class="videothumblist"><div class="videos">' + ''.join(items) + '</div></div></html>')


def javlibrary_item(code, title, key, cover='https://pics.dmm.co.jp/cover.jpg'):
    identifier = f'<div class="id">{code}</div>' if code is not None else ''
    label = f'<div class="title">{title}</div>' if title is not None else ''
    path = f'./{key}.html' if key else ''
    return f'<div class="video" id="vid_{key or "missing"}"><a href="{path}">{identifier}{label}<img src="{cover}" /></a></div>'


def html_response(content, status=200, headers=None):
    class Response:
        def __init__(self):
            self.status_code = status
            self.headers = {'Content-Type': 'text/html; charset=utf-8', **(headers or {})}

        def __enter__(self):
            return self

        def __exit__(self, *_):
            return False

        def iter_content(self, _size):
            yield content.encode('utf-8')

    return Response()


def movie(code, title, key, date='2026-06-01'):
    return f'<div class="item"><a class="box" href="/v/{key}" title="{title}"><div class="cover"><img src="https://c0.jdbstatic.com/covers/{key}.jpg"></div><div class="video-title"><strong>{code}</strong></div><div class="meta">{date}</div></a></div>'


def board(*items):
    return '<html><h3 class="main-title">Rankings</h3><div class="movie-list">' + ''.join(items) + '</div></html>'


def actor_search(*actors):
    cards = ''.join(
        f'<div class="box actor-box"><a href="/actors/{key}" title="{name}, {name}"><figure class="image">'
        f'<img class="avatar" src="https://c0.jdbstatic.com/avatars/av/{key}.jpg"></figure><strong>{name}</strong></a></div>'
        for key, name in actors)
    return ('<html><h2 class="section-title">Search</h2><div id="actors" class="actors">'
            + (cards or '<div class="empty-message">暫無內容</div>') + '</div></html>')


class DiscoveryRankingTest(unittest.TestCase):
    def test_strict_identity_and_rank_positions_survive_invalid_rows_and_duplicates(self):
        invalid = movie('ABC-001 extra', 'Invalid', 'bad')
        rows = discovery.parse_javdb(board(invalid, movie('ＡＢＣ＿００１', 'First', 'first'),
                                           movie('ABC-001', 'Duplicate', 'duplicate'),
                                           movie('ABC-1', 'Different', 'different')), ranked=True)
        self.assertEqual([(r['rank'], r['code'], r['title']) for r in rows],
                         [(2, 'ABC-001', 'First'), (4, 'ABC-1', 'Different')])
        self.assertEqual(discovery.normalize_code('fc2-ppv 123456'), 'FC2-123456')
        self.assertEqual(discovery.normalize_code('ABC001'), 'ABC-001')
        self.assertIsNone(discovery.normalize_code('ABC-001.mp4'))
        self.assertIsNone(discovery.normalize_code('001ABC00001'))
        inventory = discovery.Inventory([
            {'id': 'valid', 'cover_count': 1, 'progress': {'metadata': {'dvdid': 'abc_001'}}},
            {'id': 'wrong', 'progress': {'metadata': {'dvdid': 'anything ABC-1'}}},
            {'id': 'missing', 'title': 'ABC-1'},
        ])
        marked = inventory.mark(rows[0])
        self.assertEqual(marked['film_id'], 'valid')
        self.assertEqual(marked['cover'], '/api/tasks/valid/cover/0?thumbnail=true')
        self.assertEqual(marked['source_cover'], 'https://c0.jdbstatic.com/covers/first.jpg')
        self.assertEqual(marked['backdrop'], '/api/tasks/valid/backdrop')
        upstream = inventory.mark({**rows[0], 'cover': 'https://static.javranking.cc/video/cover/9.webp'})
        self.assertEqual(upstream['cover'], '/api/tasks/valid/cover/0?thumbnail=true')
        self.assertEqual(upstream['source_cover'], 'https://static.javranking.cc/video/cover/9.webp')
        self.assertFalse(inventory.mark(rows[1])['owned'])
        self.assertEqual(inventory.mark(rows[1])['backdrop'], '')
        unowned = inventory.mark({'code': 'XYZ-1', 'cover': 'https://static.javranking.cc/video/cover/9.webp'})
        self.assertEqual((unowned['owned'], unowned['cover'], unowned['source_cover'], unowned['backdrop']),
                         (False, 'https://static.javranking.cc/video/cover/9.webp',
                          'https://static.javranking.cc/video/cover/9.webp', ''))
        self.assertIsNone(discovery.normalize_code('FC2-123'))
        self.assertIsNone(discovery.normalize_code('FC2123'))

    def test_fc2_uses_explicit_rank_and_article_identity(self):
        rows = discovery.parse_fc2(fc2_movie(7, '1234567', 'Duplicate') + fc2_movie(2, '1234567', 'First') +
                                  fc2_movie(1, '7654321', 'Leader') + fc2_movie(3, 'x99999', 'Invalid') +
                                  fc2_movie(8, '8888888', 'Lower ranked'))
        self.assertEqual([(row['rank'], row['code'], row['title']) for row in rows],
                         [(1, 'FC2-7654321', 'Leader'), (2, 'FC2-1234567', 'First'), (8, 'FC2-8888888', 'Lower ranked')])
        self.assertEqual(rows[0]['source_url'], 'https://adult.contents.fc2.com/article_search.php?id=7654321')
        self.assertEqual(rows[0]['cover'], 'https://contents-thumbnail2.fc2.com/cover.jpg')

    def test_ttl_failure_and_stale_cache_persist_without_renumbering(self):
        with tempfile.TemporaryDirectory() as temp:
            now = [10000]
            pages = [board(movie('ABC-001', 'First', 'first')), '<html>Challenge</html>']
            cachefile = Path(temp) / 'cache.json'
            cache = discovery.RankingCache(cachefile, lambda _: pages.pop(0), clock=lambda: now[0], ttl=60)
            first = cache.get('javdb', 'weekly')
            now[0] += 59
            self.assertEqual(cache.get('javdb', 'weekly'), first)
            now[0] += 1
            stale = cache.get('javdb', 'weekly')
            self.assertTrue(stale['stale'])
            self.assertEqual(stale['fetched_at'], first['fetched_at'])
            self.assertEqual(stale['items'], first['items'])
            self.assertTrue(stale['error'])
            def blocked(_):
                raise discovery.SourceError('HTTP 403')
            restarted = discovery.RankingCache(cachefile, blocked, clock=lambda: now[0], ttl=60)
            self.assertEqual(restarted.get('javdb', 'weekly')['items'], first['items'])
            with self.assertRaisesRegex(discovery.SourceError, '403'):
                restarted.get('javdb', 'daily')

    def test_failed_forced_refresh_marks_following_reads_stale(self):
        with tempfile.TemporaryDirectory() as temp:
            pages = [board(movie('ABC-001', 'First', 'first')), '<html>Challenge</html>']
            cache = discovery.RankingCache(Path(temp) / 'cache.json', lambda _: pages.pop(0), clock=lambda: 10000)
            self.assertFalse(cache.get('javdb', 'weekly')['stale'])
            self.assertTrue(cache.get('javdb', 'weekly', refresh=True)['stale'])
            self.assertTrue(cache.get('javdb', 'weekly')['stale'])

    def test_more_hot_and_javlibrary_parse_public_shapes(self):
        more = ('<nav><a href="/en/today-hot" alt="next">Today</a></nav>'
                + missav_card('ABC-001', 'First')
                + '<div class="thumbnail group"><a href="/en/nav" alt="next"><img data-src="x"></a></div>'
                + missav_card('ABC-001', 'Duplicate')
                + missav_card('ABC-002', '', cover=''))
        more_rows = discovery.parse_more_hot(more)
        self.assertEqual([(row['rank'], row['code']) for row in more_rows], [(1, 'ABC-001'), (4, 'ABC-002')])
        self.assertEqual(more_rows[0]['source'], 'more_hot')
        self.assertEqual(more_rows[0]['source_url'], 'https://missav.live/en/abc-001')
        self.assertEqual(more_rows[0]['cover'], 'https://d.surrit.com/covers/card.jpg')
        self.assertIn('First', more_rows[0]['title'])
        self.assertEqual(more_rows[1]['cover'], '')

        library = javlibrary_page(javlibrary_item('SNOS-145', 'Top', 'a'), javlibrary_item('SAVR-01185', 'Second', 'b'),
                                  javlibrary_item(None, 'Missing id', 'c'), javlibrary_item('SNOS-145', 'Duplicate', 'd'),
                                  javlibrary_item('BAD-1', None, 'e', cover='https://evil.example/x.jpg'))
        library_rows = discovery.parse_javlibrary(library, 'javlibrary_top')
        self.assertEqual([(row['rank'], row['code']) for row in library_rows],
                         [(1, 'SNOS-145'), (2, 'SAVR-01185'), (5, 'BAD-1')])
        self.assertEqual(library_rows[0]['source_url'], 'https://www.f101w.com/cn/a.html')
        self.assertEqual(library_rows[2]['title'], 'BAD-1')
        self.assertEqual(library_rows[2]['cover'], '')
        self.assertEqual(discovery.parse_javlibrary(javlibrary_page(javlibrary_item('SNOS-145', 'Top', 'a')),
                                                     'javlibrary_top', offset=25)[0]['rank'], 26)

    def test_more_hot_url_uses_cn_locale_and_accepts_dm_mirror_prefix(self):
        self.assertEqual(discovery.ranking_page_url('more_hot', 'weekly'), 'https://missav.live/cn/weekly-hot')
        self.assertEqual(discovery.ranking_page_url('more_hot', 'daily', 2),
                         'https://missav.live/cn/today-hot?page=2')
        self.assertTrue(discovery.verified_url_matches(
            'more_hot', 'weekly', 1, 'https://missav.live/cn/weekly-hot'))
        self.assertTrue(discovery.verified_url_matches(
            'more_hot', 'weekly', 1, 'https://missav.live/dm170/cn/weekly-hot'))
        self.assertTrue(discovery.verified_url_matches(
            'more_hot', 'weekly', 2, 'https://missav.live/dm170/cn/weekly-hot?page=2'))
        self.assertFalse(discovery.verified_url_matches(
            'more_hot', 'weekly', 1, 'https://missav.live/dm170/en/weekly-hot'))
        self.assertFalse(discovery.verified_url_matches(
            'more_hot', 'weekly', 1, 'https://missav.live/en/weekly-hot'))

    def test_ranking_cards_derive_wide_dmm_jacket_for_portrait_posters(self):
        poster = 'https://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459/h_068mxgs1459ps.jpg'
        wide = 'https://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459/h_068mxgs1459pl.jpg'
        self.assertEqual(discovery.wide_cover_source(poster), wide)
        self.assertEqual(discovery.wide_cover_source(poster + '?1750000000'), wide + '?1750000000')
        self.assertEqual(discovery.wide_cover_source(poster + '?1750000000#top'), wide + '?1750000000#top')
        self.assertEqual(discovery.wide_cover_source(poster.replace('ps.jpg', 'PS.JPG')), wide)
        self.assertEqual(discovery.wide_cover_source('https://pics.dmm.co.jp/digital/video/snos00017/snos00017ps.jpg'),
                         'https://pics.dmm.co.jp/digital/video/snos00017/snos00017pl.jpg')
        self.assertEqual(discovery.wide_cover_source('https://www.f101w.com/cn/h_068mxgs1459ps.jpg'),
                         'https://www.f101w.com/cn/h_068mxgs1459pl.jpg')
        self.assertEqual(discovery.wide_cover_source(wide), '')
        self.assertEqual(discovery.wide_cover_source('http://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459/h_068mxgs1459ps.jpg'), '')
        self.assertEqual(discovery.wide_cover_source(
            'https://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459ps/h_068mxgs1459ps.jpg'), '')
        self.assertEqual(discovery.wide_cover_source('https://user:secret@pics.dmm.co.jp/h_068mxgs1459ps.jpg'), '')
        self.assertEqual(discovery.wide_cover_source('https://c0.jdbstatic.com/covers/first.jpg'), '')
        self.assertEqual(discovery.wide_cover_source('https://static.javranking.cc/video/cover/9.webp'), '')
        self.assertEqual(discovery.wide_cover_source(''), '')
        inventory = discovery.Inventory([{'id': 'owned-1', 'cover_count': 1,
                                         'progress': {'metadata': {'dvdid': 'ABC-001'}}}])
        unowned = inventory.mark({'rank': 1, 'code': 'ABC-002', 'cover': poster, 'source': 'javlibrary_top'})
        self.assertEqual((unowned['cover'], unowned['source_cover'], unowned['source_fanart']),
                         (poster, poster, wide))
        owned = inventory.mark({'rank': 1, 'code': 'ABC-001', 'cover': poster, 'source': 'javlibrary_top'})
        self.assertEqual((owned['cover'], owned['source_cover'], owned['source_fanart'], owned['backdrop']),
                         ('/api/tasks/owned-1/cover/0?thumbnail=true', poster, wide,
                          '/api/tasks/owned-1/backdrop'))
        already_wide = inventory.mark({'rank': 1, 'code': 'ABC-003', 'cover': wide, 'source': 'javlibrary_top'})
        self.assertEqual((already_wide['source_cover'], already_wide['source_fanart']), (wide, ''))

    def test_shared_provider_seam_uses_same_sources_periods_and_cache(self):
        class Feed(discovery.RankingProvider):
            def sources(self):
                return ({'id': 'javranking_demo', 'name': 'JavRanking Demo', 'periods': ('weekly', 'all'),
                         'default_period': 'weekly'},)

            def fetch(self, source, period):
                return [{'code': 'abc_001', 'title': 'First', 'rank': 4}, 'ABC-002', {'code': 'ABC-001'}]

            def url(self, source, period):
                return 'https://example.test/javranking/' + period

        with tempfile.TemporaryDirectory() as temp:
            cache = discovery.RankingCache(Path(temp) / 'cache.json', lambda _: '', providers=[Feed()], clock=lambda: 100)
            sources = {item['id']: item for item in cache.sources()}
            self.assertEqual(set(sources) >= {'javdb', 'fc2', 'more_hot', 'javlibrary_top', 'javlibrary_wanted',
                                              'javranking_demo'}, True)
            chart = cache.get('javranking_demo', None)
            self.assertEqual(chart['period'], 'weekly')
            self.assertEqual(chart['source_url'], 'https://example.test/javranking/weekly')
            self.assertEqual([(row['rank'], row['code']) for row in chart['items']], [(4, 'ABC-001'), (2, 'ABC-002')])
            self.assertEqual(json.loads((Path(temp) / 'cache.json').read_text())['javranking_demo:weekly']['items'],
                             chart['items'])
            with self.assertRaises(discovery.RankingSelectionError):
                cache.get('javranking_demo', 'monthly')

    def test_new_sources_paginate_partially_and_keep_stale_on_failure(self):
        def more(url):
            if 'page=2' in url:
                raise discovery.SourceError('MissAV 超时')
            return missav_card('ABC-001', 'First') + missav_card('ABC-002', 'Second')

        self.assertEqual([(row['rank'], row['code']) for row in discovery.fetch_ranking('more_hot', 'weekly', more)],
                         [(1, 'ABC-001'), (2, 'ABC-002')])

        def library(url):
            if 'page=2' in url:
                raise discovery.SourceError('JavLibrary 超时')
            return javlibrary_page(javlibrary_item('ABC-001', 'First', 'a'), javlibrary_item('ABC-002', 'Second', 'b'))

        with self.assertRaisesRegex(discovery.SourceError, 'JavLibrary 超时'):
            discovery.fetch_ranking('javlibrary_wanted', 'all', library)

        with tempfile.TemporaryDirectory() as temp:
            now = [10000]
            complete = [True]

            def javlibrary(url):
                if 'page=2' in url and not complete[0]:
                    raise discovery.SourceError('www.f101w.com 返回 HTTP 403', 403)
                if 'page=2' in url:
                    return javlibrary_page(javlibrary_item('ABC-003', 'Third', 'c'))
                if 'page=3' in url:
                    return javlibrary_page()
                return javlibrary_page(javlibrary_item('ABC-001', 'First', 'a'),
                                       javlibrary_item('ABC-002', 'Second', 'b'))

            cache_file = Path(temp) / 'library.json'
            cache = discovery.RankingCache(cache_file, javlibrary, clock=lambda: now[0], ttl=60)
            complete_board = cache.get('javlibrary_top', 'monthly')
            self.assertEqual([row['code'] for row in complete_board['items']],
                             ['ABC-001', 'ABC-002', 'ABC-003'])
            complete[0] = False
            partial = cache.get('javlibrary_top', 'monthly', refresh=True)
            self.assertTrue(partial['stale'])
            self.assertEqual(partial['items'], complete_board['items'])
            self.assertIn('403', partial['error'])
            self.assertEqual(json.loads(cache_file.read_text())['javlibrary_top:monthly']['items'],
                             complete_board['items'])

        with tempfile.TemporaryDirectory() as temp:
            now = [10000]
            healthy = [True]

            def fetch(url):
                if 'page=2' in url:
                    return missav_card('ABC-003', 'Second page')
                if not healthy[0]:
                    raise discovery.SourceError('HTTP 403')
                return missav_card('ABC-001', 'First')

            cache = discovery.RankingCache(Path(temp) / 'cache.json', fetch, clock=lambda: now[0], ttl=60)
            first = cache.get('more_hot', 'daily')
            self.assertEqual([(row['rank'], row['code']) for row in first['items']], [(1, 'ABC-001'), (13, 'ABC-003')])
            healthy[0] = False
            now[0] += 61
            stale = cache.get('more_hot', 'daily', refresh=True)
            self.assertTrue(stale['stale'])
            self.assertEqual(stale['items'], first['items'])
            self.assertIn('403', stale['error'])
            self.assertEqual(json.loads((Path(temp) / 'cache.json').read_text())['more_hot:daily']['items'], first['items'])

    def test_javlibrary_403_keeps_month_cache_and_all_period_stays_independent(self):
        class Challenge:
            status_code = 403
            headers = {'cf-mitigated': 'challenge', 'Server': 'cloudflare', 'Content-Type': 'text/html'}

            def __enter__(self):
                return self

            def __exit__(self, *_):
                return False

        challenge = Challenge()
        with patch.object(discovery.requests, 'get', return_value=challenge) as get:
            with self.assertRaisesRegex(discovery.SourceError, 'Cloudflare 人机验证') as context:
                discovery.fetch_html('https://www.f101w.com/cn/vl_bestrated.php?mode=1&page=1')
        self.assertEqual(context.exception.status, 403)
        self.assertIn('f101w.com', str(context.exception))
        self.assertEqual(get.call_args.args[0], 'https://www.f101w.com/cn/vl_bestrated.php?mode=1&page=1')

        with tempfile.TemporaryDirectory() as temp:
            cache_file = Path(temp) / 'cache.json'
            now = [10000]
            healthy = [True]

            def fetch(_):
                if not healthy[0]:
                    raise discovery.SourceError(
                        'www.f101w.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）', 403)
                return javlibrary_page(javlibrary_item('ABC-001', 'First', 'a'),
                                       javlibrary_item('ABC-002', 'Second', 'b'))

            cache = discovery.RankingCache(cache_file, fetch, clock=lambda: now[0], ttl=60)
            first = cache.get('javlibrary_top', 'monthly')
            self.assertEqual([(row['rank'], row['code']) for row in first['items']],
                             [(1, 'ABC-001'), (2, 'ABC-002')])
            healthy[0] = False
            now[0] += 61
            stale = cache.get('javlibrary_top', 'monthly')
            self.assertTrue(stale['stale'])
            self.assertEqual(stale['items'], first['items'])
            self.assertEqual(stale['fetched_at'], first['fetched_at'])
            self.assertTrue(stale['failed_at'])
            self.assertIn('403', stale['error'])
            self.assertIn('Cloudflare', stale['error'])

            with self.assertRaisesRegex(discovery.SourceError, '403'):
                cache.get('javlibrary_top', 'all')
            stored = json.loads(cache_file.read_text(encoding='utf8'))
            self.assertEqual(stored['javlibrary_top:monthly']['items'], first['items'])
            self.assertEqual(discovery.utc_time(stored['javlibrary_top:monthly']['timestamp']), first['fetched_at'])
            self.assertIn('403', stored['javlibrary_top:monthly']['error'])
            self.assertNotIn('javlibrary_top:all', stored)

            def blocked(_):
                raise discovery.SourceError('www.f101w.com 返回 HTTP 403', 403)

            restarted = discovery.RankingCache(cache_file, blocked, clock=lambda: now[0], ttl=60)
            recovered = restarted.get('javlibrary_top', 'monthly')
            self.assertEqual(recovered['items'], first['items'])
            self.assertEqual(recovered['fetched_at'], first['fetched_at'])
            self.assertIn('403', recovered['error'])
            with self.assertRaisesRegex(discovery.SourceError, '403'):
                restarted.get('javlibrary_top', 'all')

    def test_javlibrary_requests_use_domain_matched_cookiecloud_and_browser_headers(self):
        calls = []

        def get(url, **kwargs):
            calls.append((url, kwargs))
            return html_response('<html></html>')

        clearance = {'value': 'challenge-value', 'domain': '.f101w.com', 'path': '/',
                     'expires': 1893456000, 'secure': True, 'httpOnly': True,
                     'sameSite': 'no_restriction'}
        bot = {'value': 'bot-value', 'domain': '.f101w.com', 'path': '/',
               'expires': 1893456000, 'secure': True, 'httpOnly': True, 'sameSite': 'no_restriction'}
        collection = {
            'f101w.com': {'session': 'secret-value', 'theme': 'dark',
                          'cf_clearance': clearance, '__cf_bm': bot,
                          '_cfuvid': {'value': 'tracking', 'domain': '.f101w.com', 'path': '/'},
                          '__cf_chl_2': 'challenge-state'},
            'www.f101w.com': {'uid': 'specific-value'},
            'evilf101w.com': {'wrong': 'must-not-send'},
            'javlibrary.com': {'official': 'other-site'},
        }
        with patch.object(discovery.storage, 'get_cookiecloud_settings',
                          return_value={'enabled': True}), \
                patch.object(discovery, 'get_synced_cookies', return_value=collection), \
                patch.object(discovery.requests, 'get', side_effect=get):
            discovery.fetch_html('https://www.f101w.com/cn/vl_bestrated.php?mode=1&page=1')
            discovery.fetch_html('https://www.javlibrary.com/cn/vl_mostwanted.php?mode=2&page=1')
            cookies, note = discovery._cookiecloud_cookies(
                'https://www.f101w.com/cn/vl_bestrated.php?mode=1&page=1')

        mirror_headers = calls[0][1]['headers']
        self.assertEqual(calls[0][1]['cookies'],
                         {'session': 'secret-value', 'theme': 'dark', 'uid': 'specific-value',
                          'cf_clearance': 'challenge-value', '__cf_bm': 'bot-value'})
        self.assertEqual(cookies['cf_clearance']['domain'], '.f101w.com')
        self.assertEqual(cookies['cf_clearance']['path'], '/')
        self.assertEqual(cookies['cf_clearance']['expires'], 1893456000)
        self.assertIs(cookies['cf_clearance']['secure'], True)
        self.assertIs(cookies['cf_clearance']['httpOnly'], True)
        self.assertEqual(cookies['cf_clearance']['sameSite'], 'no_restriction')
        self.assertEqual(note, '')
        self.assertEqual(mirror_headers['User-Agent'], discovery.BROWSER_USER_AGENT)
        self.assertEqual(mirror_headers['Accept-Language'], 'zh-CN,zh;q=0.9,en;q=0.8')
        self.assertEqual(mirror_headers['Referer'], 'https://www.f101w.com/cn/')
        self.assertEqual(calls[1][1]['cookies'], {'official': 'other-site'})
        self.assertEqual(calls[1][1]['headers']['Referer'], 'https://www.javlibrary.com/cn/')

        with patch.dict(os.environ, {'JAVSP_CF_COOKIE_PASSTHROUGH': '0'}), \
                patch.object(discovery.storage, 'get_cookiecloud_settings',
                             return_value={'enabled': True}), \
                patch.object(discovery, 'get_synced_cookies', return_value=collection), \
                patch.object(discovery.requests, 'get', side_effect=get):
            discovery.fetch_html('https://www.f101w.com/cn/vl_bestrated.php?mode=1&page=1')
        self.assertEqual(calls[-1][1]['cookies'],
                         {'session': 'secret-value', 'theme': 'dark', 'uid': 'specific-value'})

    def test_javlibrary_403_explains_cookiecloud_state_without_exposing_values(self):
        url = 'https://www.f101w.com/cn/vl_bestrated.php?mode=1&page=1'
        challenge = html_response('', status=403, headers={'cf-mitigated': 'challenge',
                                                           'Server': 'cloudflare'})
        cases = (
            ({'enabled': False}, {}, '未启用 CookieCloud'),
            ({'enabled': True}, {}, 'CookieCloud 中没有 www.f101w.com 的常规登录 Cookie'),
            ({'enabled': True}, {'f101w.com': {'cf_clearance': 'challenge-value'}}, '站点仍要求验证'),
            ({'enabled': True}, {'f101w.com': {'session': 'secret-value'}}, '站点仍要求验证'),
            ({'enabled': True}, None, 'CookieCloud 同步失败'),
        )
        for settings, collection, expected in cases:
            with self.subTest(expected):
                sync = (patch.object(discovery, 'get_synced_cookies', return_value=collection)
                        if collection is not None else
                        patch.object(discovery, 'get_synced_cookies',
                                     side_effect=discovery.CookieCloudError('private detail')))
                with patch.object(discovery.storage, 'get_cookiecloud_settings', return_value=settings), \
                        sync, patch.object(discovery.requests, 'get', return_value=challenge):
                    with self.assertRaises(discovery.SourceError) as context:
                        discovery.fetch_html(url)
                message = str(context.exception)
                self.assertIn('Cloudflare', message)
                self.assertIn(expected, message)
                self.assertNotIn('secret-value', message)
                self.assertNotIn('private detail', message)
        with patch.dict(os.environ, {'JAVSP_CF_COOKIE_PASSTHROUGH': '0'}), \
                patch.object(discovery.storage, 'get_cookiecloud_settings', return_value={'enabled': True}), \
                patch.object(discovery, 'get_synced_cookies',
                             return_value={'f101w.com': {'cf_clearance': 'challenge-value'}}), \
                patch.object(discovery.requests, 'get', return_value=challenge):
            with self.assertRaises(discovery.SourceError) as context:
                discovery.fetch_html(url)
        self.assertIn('没有 www.f101w.com 的常规登录 Cookie', str(context.exception))
        self.assertNotIn('challenge-value', str(context.exception))

    def test_cookiecloud_403_keeps_stale_items_without_writing_cookie_values(self):
        page = javlibrary_page(javlibrary_item('ABC-001', 'First', 'a'),
                               javlibrary_item('ABC-002', 'Second', 'b'))
        challenge = html_response('', status=403, headers={'cf-mitigated': 'challenge',
                                                           'Server': 'cloudflare'})
        responses = [html_response(page), html_response('<html></html>'), challenge]
        with tempfile.TemporaryDirectory() as temp:
            now = [10000]
            cache_file = Path(temp) / 'cache.json'
            cache = discovery.RankingCache(cache_file, discovery.fetch_html,
                                           clock=lambda: now[0], ttl=60)
            with patch.object(discovery.storage, 'get_cookiecloud_settings',
                              return_value={'enabled': True}), \
                    patch.object(discovery, 'get_synced_cookies',
                                 return_value={'f101w.com': {'session': 'secret-value'}}), \
                    patch.object(discovery.requests, 'get', side_effect=responses) as get:
                first = cache.get('javlibrary_top', 'monthly')
                self.assertEqual(get.call_args.kwargs['cookies'], {'session': 'secret-value'})
                now[0] += 61
                stale = cache.get('javlibrary_top', 'monthly', refresh=True)

            self.assertTrue(stale['stale'])
            self.assertEqual(stale['items'], first['items'])
            self.assertEqual(stale['fetched_at'], first['fetched_at'])
            self.assertIn('403', stale['error'])
            self.assertIn('站点仍要求验证', stale['error'])
            self.assertNotIn('secret-value', stale['error'])
            stored = cache_file.read_text(encoding='utf8')
            self.assertEqual(json.loads(stored)['javlibrary_top:monthly']['items'], first['items'])
            self.assertNotIn('secret-value', stored)

    def test_single_film_with_gated_search_uses_only_verified_detail(self):
        url = 'https://www.javdatabase.com/movies/abc-123/'
        fc2_url = 'https://adult.contents.fc2.com/article/1234567/'
        pages = {
            url: f'<link rel="canonical" href="{url}"><meta property="og:title" content="ABC-123"><h1>Catalog title</h1>',
            fc2_url: f'<meta property="og:url" content="{fc2_url}"><meta property="og:title" content="FC2 title">',
        }

        def fetch(dest):
            if dest not in pages:
                raise discovery.SourceError('登录限制', 302)
            return pages[dest]

        catalog = discovery.WebCatalog(fetch)
        self.assertEqual([(r['title'], r['source_url']) for r in catalog.film('ABC-123')], [('Catalog title', url)])
        self.assertEqual([(r['title'], r['source_url']) for r in catalog.film('FC2-1234567')], [('FC2 title', fc2_url)])
        pages[url] = pages[url].replace('ABC-123', 'ABC-124')
        with self.assertRaises(discovery.SourceError):
            catalog.film('ABC-123')


class SubscriptionApiTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        root = Path(self.temp.name)
        for key in ('DATA_DIR', 'USERS_FILE', 'CONFIG_FILE', 'TASKS_FILE', 'TASKS_DB_FILE', 'PRESETS_FILE', 'CUSTOM_CRAWLERS_DIR'):
            value = root if key == 'DATA_DIR' else root / getattr(storage, key).name
            p = patch.object(storage, key, value)
            p.start()
            self.addCleanup(p.stop)
        self.fetch = discovery.WebCatalog(self.source)
        self.store = subscriptions.Subscriptions(root / 'subscriptions.json', self.fetch)
        self.addCleanup(self.store.queue.shutdown)
        self.pages = {}
        from javsp_web.fnos_bridge.manager import manager
        settings = patch.object(manager, 'settings', return_value=SimpleNamespace(media_dirs=[]))
        settings.start()
        self.addCleanup(settings.stop)
        chart_cache = discovery.RankingCache(root / 'rankings-cache.json', self.source)
        for key, value in [('subscriptions', self.store), ('catalog', self.fetch), ('rankings', chart_cache)]:
            p = patch.object(discovery_api, key, value)
            p.start()
            self.addCleanup(p.stop)
        app = FastAPI()
        app.include_router(discovery_api.router)
        self.client = TestClient(app)
        self.addCleanup(self.client.close)
        storage.upsert_user('operator', 'fixture-only', 'operator')
        self.token = create_session(storage.find_user('operator'))

    def source(self, url):
        from urllib.parse import parse_qs, urlsplit
        parsed = urlsplit(url)
        if parsed.path == '/search':
            return self.pages.get(parse_qs(parsed.query)['q'][0], actor_search())
        if parsed.path.startswith('/cn/vl_'):
            raise discovery.SourceError(
                'www.f101w.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）', 403)
        if parsed.path in self.pages:
            return self.pages[parsed.path]
        raise discovery.SourceError('HTTP 404', 404)

    def sign_in(self):
        self.client.cookies.set(SESSION_COOKIE, self.token)

    def wait_for_refresh(self):
        deadline = time.monotonic() + 2
        while self.client.get('/api/subscriptions').json()['refreshing']:
            self.assertLess(time.monotonic(), deadline)
            time.sleep(0.01)

    def test_discovery_partial_failure_and_cross_section_deduplication(self):
        self.sign_in()
        task_store.catalog_discovery({'id': 'local', 'created_at': '2026-06-02', 'progress': {'metadata': {'dvdid': 'ABC-001'}}})
        task_store.catalog_discovery({'id': 'recent', 'created_at': '2026-06-03', 'progress': {'metadata': {'dvdid': 'CDZ-004'}}})
        self.assertEqual(self.client.get('/api/discovery/rankings').status_code, 502)
        failed = self.client.get('/api/discovery').json()
        self.assertEqual([item['code'] for item in failed['local']], ['CDZ-004', 'ABC-001'])
        self.assertTrue(failed['ranking']['error'])
        self.assertIsNone(failed['ranking']['fetched_at'])
        self.pages['/rankings/movies'] = board(movie('ABC-001', 'Local copy', 'local'), movie('ABC-002', 'Chart only', 'chart'))
        chart = self.client.get('/api/discovery/rankings?refresh=true').json()
        self.assertTrue(chart['items'][0]['owned'])
        self.assertEqual(chart['items'][0]['source_cover'], 'https://c0.jdbstatic.com/covers/local.jpg')
        self.assertEqual(chart['items'][0]['backdrop'], '/api/tasks/local/backdrop')
        feed = self.client.get('/api/discovery').json()
        self.assertEqual([item['rank'] for item in feed['ranking']['items']], [2])

    def test_authentication_duplicate_refresh_inventory_transition_and_old_data(self):
        self.assertEqual(self.client.get('/api/subscriptions').status_code, 401)
        self.assertEqual(self.client.get('/api/discovery/rankings').status_code, 401)
        self.assertEqual(self.client.post('/api/subscriptions/refresh').status_code, 401)
        self.sign_in()
        legacy = storage.TASKS_FILE.read_bytes()
        self.assertEqual(self.client.get('/api/subscriptions').json()['items'], [])
        self.assertEqual(self.client.post('/api/subscriptions', json={'kind': 'film', 'value': 'ABC-001.txt'}).status_code, 422)
        self.pages['ABC-001'] = '<h2 class="section-title">Search</h2>' + board(movie('ABC-002', 'Wrong', 'other'), movie('ABC-001', 'Right', 'right'))
        response = self.client.post('/api/subscriptions', json={'kind': 'film', 'value': ' ａｂｃ＿００１ '})
        self.assertEqual(response.status_code, 201)
        endpoint = '/api/subscriptions/' + response.json()['id']
        self.assertEqual(self.client.post('/api/subscriptions', json={'kind': 'film', 'value': 'ABC001'}).status_code, 409)
        discovery_api.schedule_tick()
        self.wait_for_refresh()
        status = self.client.get(endpoint).json()
        self.assertEqual(status['last_result'], 'ok')
        self.assertTrue(status['last_checked_at'])
        self.assertEqual([(r['code'], r['owned']) for r in status['items']], [('ABC-001', False)])
        task_store.catalog_discovery({'id': 'indexed-match', 'progress': {'metadata': {'dvdid': 'ABC-001'}}})
        self.assertEqual(self.client.get(endpoint).json()['items'][0]['film_id'], 'indexed-match')
        self.pages['ABC-001'] = '<html>Challenge</html>'
        self.assertEqual(self.client.post('/api/subscriptions/refresh').status_code, 202)
        self.wait_for_refresh()
        status = self.client.get(endpoint).json()
        self.assertEqual(status['last_result'], 'error')
        self.assertTrue(status['last_error'])
        self.assertEqual(status['items'][0]['film_id'], 'indexed-match')
        self.assertEqual(self.client.patch(endpoint, json={'paused': True}).json()['paused'], True)
        self.assertIsNone(self.store.enqueue())
        self.assertEqual(self.client.delete(endpoint).status_code, 200)
        self.assertEqual(self.client.get(endpoint).status_code, 404)
        self.assertEqual(storage.TASKS_FILE.read_bytes(), legacy)

    def test_more_rankings_sources_and_owned_jump(self):
        self.sign_in()
        task_store.catalog_discovery({'id': 'owned-more', 'created_at': '2026-06-04',
                                      'progress': {'metadata': {'dvdid': 'ABC-001'}}})
        cache_file = Path(self.temp.name) / 'rankings-cache.json'
        cache_file.write_text(json.dumps({
            'more_hot:daily': {'timestamp': time.time(), 'items': [
                {'rank': 2, 'code': 'ABC-001', 'title': '', 'source': 'more_hot',
                 'source_url': '', 'cover': '', 'released_at': ''},
                {'rank': 3, 'code': 'ABC-002', 'title': 'Chart only', 'source': 'more_hot',
                 'source_url': 'https://missav.live/en/abc-002', 'cover': '', 'released_at': ''}]},
            'javlibrary_top:monthly': {'timestamp': time.time(), 'items': [
                {'rank': 1, 'code': 'ABC-002', 'title': 'Top', 'source': 'javlibrary_top',
                 'source_url': 'https://www.f101w.com/cn/a.html', 'cover': '', 'released_at': ''}]},
            'javlibrary_wanted:all': {'timestamp': time.time(), 'items': [
                {'rank': 4, 'code': 'ABC-001', 'title': 'Wanted', 'source': 'javlibrary_wanted',
                 'source_url': 'https://www.f101w.com/cn/b.html', 'cover': '', 'released_at': ''}]},
        }, ensure_ascii=False), encoding='utf8')
        ids = {row['id'] for row in self.client.get('/api/discovery/sources').json()['sources']}
        self.assertEqual(ids >= {'more_hot', 'javlibrary_top', 'javlibrary_wanted'}, True)
        hot = self.client.get('/api/discovery/rankings', params={'source': 'more_hot', 'period': 'daily'}).json()
        self.assertEqual((hot['source'], hot['period']), ('more_hot', 'daily'))
        self.assertEqual([(row['rank'], row['code'], row['film_id']) for row in hot['items']],
                         [(2, 'ABC-001', 'owned-more'), (3, 'ABC-002', None)])
        self.assertEqual(self.client.get('/api/discovery/rankings',
                                         params={'source': 'javlibrary_wanted', 'period': 'all'}).json()['items'][0]['film_id'],
                         'owned-more')
        self.assertEqual(self.client.get('/api/discovery/rankings',
                                         params={'source': 'javlibrary_top', 'period': 'daily'}).status_code, 422)

    def test_javlibrary_ranking_api_exposes_wide_source_fanart(self):
        self.sign_in()
        poster = 'https://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459/h_068mxgs1459ps.jpg'
        cache_file = Path(self.temp.name) / 'rankings-cache.json'
        cache_file.write_text(json.dumps({'javlibrary_top:monthly': {'timestamp': time.time(), 'items': [
            {'rank': 1, 'code': 'MXGS-1459', 'title': 'Top', 'source': 'javlibrary_top',
             'source_url': 'https://www.f101w.com/cn/a.html', 'cover': poster, 'released_at': ''}]}}),
            encoding='utf8')
        item = self.client.get('/api/discovery/rankings',
                               params={'source': 'javlibrary_top', 'period': 'monthly'}).json()['items'][0]
        self.assertEqual(item['cover'], poster)
        self.assertEqual(item['source_cover'], poster)
        self.assertEqual(item['source_fanart'],
                         'https://pics.dmm.co.jp/mono/movie/adult/h_068mxgs1459/h_068mxgs1459pl.jpg')

    def test_fc2_ranking_api_keeps_source_fanart_empty(self):
        # FC2 contents-thumbnail2 covers have no derivable wide sibling; appending
        # _fanart produces a 404 that the CDN answers with a placeholder image,
        # so every ranking card rendered the placeholder watermark (Bug B).
        self.sign_in()
        cover = ('https://contents-thumbnail2.fc2.com/w356/storage202000.contents.fc2.com/'
                 'file/286/28519270/1797564585.58.jpg')
        cache_file = Path(self.temp.name) / 'rankings-cache.json'
        cache_file.write_text(json.dumps({'fc2:daily': {'timestamp': time.time(), 'items': [
            {'rank': 1, 'code': 'FC2-5025035', 'title': 'FC2 card', 'source': 'fc2',
             'source_url': 'https://adult.contents.fc2.com/article/5025035/', 'cover': cover,
             'released_at': ''}]}}), encoding='utf8')
        item = self.client.get('/api/discovery/rankings',
                               params={'source': 'fc2', 'period': 'daily'}).json()['items'][0]
        self.assertEqual(item['cover'], cover)
        self.assertEqual(item['source_cover'], cover)
        self.assertEqual(item['source_fanart'], '')

    def test_javlibrary_403_returns_stale_month_and_explicit_missing_total(self):
        self.sign_in()
        task_store.catalog_discovery({'id': 'owned-library', 'created_at': '2026-06-05',
                                      'progress': {'metadata': {'dvdid': 'ABC-001'}}})
        cache_file = Path(self.temp.name) / 'rankings-cache.json'
        cached_item = {'rank': 1, 'code': 'ABC-001', 'title': 'Cached top', 'source': 'javlibrary_top',
                       'source_url': 'https://www.f101w.com/cn/a.html', 'cover': '', 'released_at': ''}
        cache_file.write_text(json.dumps({
            'javlibrary_top:monthly': {'timestamp': time.time() - 7200,
                                       'url': 'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1',
                                       'source': 'javlibrary_top', 'period': 'monthly',
                                       'items': [cached_item]},
        }, ensure_ascii=False), encoding='utf8')
        monthly = self.client.get('/api/discovery/rankings',
                                  params={'source': 'javlibrary_top', 'period': 'monthly'})
        self.assertEqual(monthly.status_code, 200)
        chart = monthly.json()
        self.assertTrue(chart['stale'])
        self.assertIn('403', chart['error'])
        self.assertIn('Cloudflare', chart['error'])
        self.assertTrue(chart['fetched_at'])
        self.assertTrue(chart['failed_at'])
        self.assertEqual([(row['code'], row['film_id']) for row in chart['items']],
                         [('ABC-001', 'owned-library')])

        total = self.client.get('/api/discovery/rankings',
                                 params={'source': 'javlibrary_top', 'period': 'all'})
        self.assertEqual(total.status_code, 502)
        self.assertIn('403', total.json()['detail'])

        stored = json.loads(cache_file.read_text(encoding='utf8'))
        self.assertEqual(stored['javlibrary_top:monthly']['items'], [cached_item])
        self.assertNotIn('javlibrary_top:all', stored)

    def test_actor_alias_and_same_name_distinct_source_id(self):
        self.sign_in()
        alias_file = Path(self.temp.name) / 'aliases.json'
        alias_file.write_text('{"Canonical": ["Alias"], "Other": ["Ambiguous"], "Third": ["Ambiguous"]}', encoding='utf8')
        self.fetch.alias_file = alias_file
        self.pages['Canonical'] = actor_search(('A1', 'Canonical'), ('B2', 'Canonical'))
        for key in ('A1', 'B2'):
            label = 'Canonical, Alias' if key == 'A1' else 'Canonical'
            self.pages[f'/actors/{key}'] = f'<h2><span class="actor-section-name">{label}</span></h2>' + board(movie(f'ABC-00{1 if key == "A1" else 2}', 'Catalog item', key))
        self.assertEqual(self.client.get('/api/subscriptions/actors', params={'query': 'Alias'}).status_code, 200)
        candidates = self.client.get('/api/subscriptions/actors', params={'query': 'Alias'}).json()['items']
        self.assertEqual([(row['id'], row['name']) for row in candidates], [('A1', 'Canonical'), ('B2', 'Canonical')])
        self.assertEqual([row['id'] for row in self.client.get('/api/subscriptions/actors', params={'query': ' Ａｌｉａｓ '}).json()['items']],
                         ['A1', 'B2'])
        self.assertEqual(self.client.get('/api/subscriptions/actors', params={'query': 'Nobody'}).json()['items'], [])
        self.pages['Broken'] = '<html><body>Sign in</body></html>'
        self.assertEqual(self.client.get('/api/subscriptions/actors', params={'query': 'Broken'}).status_code, 502)
        self.assertEqual(self.client.get('/api/subscriptions/actors', params={'query': 'Ambiguous'}).status_code, 422)
        for key in ('A1', 'B2'):
            created = self.client.post('/api/subscriptions', json={'kind': 'actor', 'value': key})
            self.assertEqual(created.status_code, 201)
            self.assertEqual(created.json()['name'], 'Canonical')
        self.assertEqual(self.client.post('/api/subscriptions', json={'kind': 'actor', 'value': 'A1'}).status_code, 409)
        self.assertEqual(self.client.post('/api/subscriptions', json={'kind': 'actor', 'value': 'Canonical'}).status_code, 422)
        self.store.enqueue(due_only=True).result(timeout=3)
        self.assertEqual({row['value']: row['items'][0]['code'] for row in self.client.get('/api/subscriptions').json()['items']},
                         {'A1': 'ABC-001', 'B2': 'ABC-002'})


if __name__ == '__main__':
    unittest.main()
