from datetime import UTC, datetime
import json
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

from fastapi import FastAPI
from fastapi.testclient import TestClient

from javsp_web import discovery, discovery_api, javranking, storage, task_store
from javsp_web.auth import SESSION_COOKIE, create_session


def markdown(slug, rows, title='榜单'):
    lines = [f'# {title}', '', f'Canonical HTML: {javranking.BASE}{slug}/',
             '更新于: 2026-01-02T03:04:05.000Z', '', '## 完整榜单', '',
             '| Rank | Code | Title | Video |', '| ---: | --- | --- | --- |']
    for rank, code, name, video in rows:
        name = name if name is not None else ''
        video = f'[查看榜单]({javranking.SITE}videos/{video}/)' if video else ''
        lines.append(f'| {rank} | {code} | {name} | {video} |')
    return '\n'.join(lines) + '\n'


def awarded_markdown(ids):
    return (f'# 全站神作总榜 TOP 100\n\nCanonical HTML: {javranking.SITE}{javranking.AWARDED}/\n\n'
            + f'- [算法]({javranking.SITE}algorithm.md)\n'
            + '\n'.join(f'- [作品]({javranking.SITE}videos/{key}/)' for key in ids) + '\n')


def detail(code, cover=''):
    script = f'<script type="application/ld+json">{json.dumps({"@type": "Movie", "image": cover})}</script>' if cover else ''
    return f'<html><p class="video-code">{code}</p>{script}</html>'


def board_page(covers):
    films = [{'code': code, 'coverUrl': cover} for code, cover in covers.items()]
    return (f'<html><script type="application/json" data-films-json>'
            f'{json.dumps(films, ensure_ascii=False)}</script></html>')


class JavRankingParseTest(unittest.TestCase):
    def test_four_board_samples_keep_slug_source_rank_and_identity(self):
        samples = {
            'dmm-weekly': [(1, 'ABC-001', 'First', '1'), (2, 'DEF-002', 'Second', '2')],
            'javranking-hottest-top250-weekly': [(1, 'GHI-003', 'Hot', '3')],
            'javlibrary-top250': [(1, 'JKL-004', 'Rated', '4')],
        }
        for slug, rows in samples.items():
            with self.subTest(slug=slug):
                parsed = javranking.parse_table(markdown(slug, rows), slug)
                self.assertEqual([(row['rank'], row['code']) for row in parsed],
                                 [(row[0], row[1]) for row in rows])
                self.assertEqual(parsed[0]['source'],
                                 javranking.source_id(javranking.BOARD_BY_SLUG[slug]))
                self.assertEqual(parsed[0]['source_url'], f'{javranking.SITE}videos/{rows[0][3]}/')

    def test_normalizes_and_deduplicates_without_renumbering(self):
        body = markdown('dmm-weekly', [
            (1, 'ＡＢＣ＿００１', 'Full width', '10'),
            (3, 'ABC001', 'Duplicate', '11'),
            (4, 'XYZ-9', '', None),
            (7, 'DEF-2', 'Second', '12'),
        ])
        rows = javranking.parse_table(body, 'dmm-weekly')
        self.assertEqual([(row['rank'], row['code'], row['title']) for row in rows],
                         [(1, 'ABC-001', 'Full width'), (4, 'XYZ-9', 'XYZ-9'), (7, 'DEF-2', 'Second')])
        self.assertEqual(rows[1]['source_url'], f'{javranking.BASE}dmm-weekly/')
        self.assertEqual(rows[0]['source'], 'javranking_dmm_weekly')

    def test_missing_canonical_or_header_and_empty_tables_fail_closed(self):
        with self.assertRaisesRegex(javranking.JavRankingError, '未收到该榜'):
            javranking.parse_table('| Rank | Code |\n| --- | --- |', 'dmm-weekly')
        canonical = f'Canonical HTML: {javranking.BASE}dmm-weekly/\n'
        with self.assertRaisesRegex(javranking.JavRankingError, '未找到'):
            javranking.parse_table(canonical, 'dmm-weekly')
        empty = canonical + '| Rank | Code | Title | Video |\n| --- | --- | --- | --- |\n'
        with self.assertRaisesRegex(javranking.JavRankingError, '榜单为空'):
            javranking.parse_table(empty, 'dmm-weekly')
        too_many_invalid = canonical + ('| Rank | Code | Title | Video |\n| --- | --- | --- | --- |\n'
                                        '| 1 | ABC-001 | Ok | |\n| 2 | invalid | Bad | |\n')
        with self.assertRaisesRegex(javranking.JavRankingError, '无效番号超过一成'):
            javranking.parse_table(too_many_invalid, 'dmm-weekly')

    def test_board_minimum_rejects_truncated_response(self):
        board = javranking.BOARD_BY_ID['javranking_dmm_weekly']
        body = markdown('dmm-weekly', [(1, 'ABC-001', 'Only', '1')])
        with self.assertRaisesRegex(javranking.JavRankingError, '至少 70'):
            javranking.fetch_board(board, lambda _: body)

    def test_board_covers_come_from_the_public_films_json(self):
        cover = 'https://static.javranking.cc/video/cover/12.webp'
        page = board_page({'ABC-001': cover, 'BAD-002': 'https://evil.example/cover.webp'})
        self.assertEqual(javranking.parse_board_covers(page), {'ABC-001': cover})
        self.assertEqual(javranking.parse_board_covers('<html></html>'), {})
        self.assertEqual(javranking.parse_board_covers('<html><script data-films-json>[</script></html>'), {})
        self.assertEqual(javranking.parse_board_covers(
            '<script data-films-json>[{"code":"ABC-001","coverUrl":"http://static.javranking.cc/video/cover/1.webp"}]</script>'), {})
        self.assertEqual(javranking.parse_board_covers(
            '<script data-films-json>[{"code":"ABC-001","coverUrl":"https://static.javranking.cc/video/other/x.webp"}]</script>'), {})
        jdb = 'https://c0.jdbstatic.com/covers/x8/X8N5.jpg'
        self.assertEqual(javranking.parse_board_covers(
            f'<script data-films-json>[{{"videoId":928,"code":"MEK-008","coverUrl":"{jdb}"}}]</script>'),
            {'928': jdb, 'MEK-008': jdb})

        board = javranking.BOARD_BY_ID['javranking_dmm_weekly']
        body = markdown('dmm-weekly', [(1, 'ABC-001', 'First', '12'), (2, 'DEF-002', 'Second', '13')])
        requested = []

        def cover_fetch(url):
            requested.append(url)
            return page

        rows = javranking.fetch_board(board, lambda _: body, minimum=2, cover_fetch=cover_fetch)
        self.assertEqual(requested, [javranking.board_page_url(board)])
        self.assertEqual([row['cover'] for row in rows], [cover, ''])

        def blocked(_):
            raise javranking.JavRankingError('JavRanking 返回 HTTP 503')

        rows = javranking.fetch_board(board, lambda _: body, minimum=2, cover_fetch=blocked)
        self.assertEqual([row['cover'] for row in rows], ['', ''])

    def test_awarded_ids_and_details_are_cached_and_ordered(self):
        ids = [str(index) for index in range(1, 101)]
        pages = {'markdown': awarded_markdown(ids), 'details': [], 'urls': []}
        with tempfile.TemporaryDirectory() as temp:
            cache_file = Path(temp) / 'awarded.json'

            def fetch_md(url):
                pages['urls'].append(url)
                return pages['markdown']

            def fetch_detail(url):
                pages['urls'].append(url)
                key = int(url.rstrip('/').split('/')[-1])
                pages['details'].append(key)
                return detail(f'AAA-{key:03}', f'https://static.javranking.cc/video/cover/{key}.webp')

            items = javranking.fetch_awarded_items(fetch_md, fetch_detail, cache_file, sleep=lambda _: None)
            self.assertEqual(pages['urls'][0], f'{javranking.SITE}{javranking.AWARDED}.md')
            self.assertEqual(set(pages['urls'][1:]),
                             {f'{javranking.SITE}videos/{key}/' for key in ids})
            self.assertEqual(javranking.board_page_url(javranking.BOARD_BY_ID['javranking_awarded']),
                             f'{javranking.SITE}{javranking.AWARDED}/')
            self.assertEqual(len(items), 100)
            self.assertEqual([(items[0]['rank'], items[0]['code']), (items[-1]['rank'], items[-1]['code'])],
                             [(1, 'AAA-001'), (100, 'AAA-100')])
            self.assertEqual([items[0]['cover'], items[-1]['cover']],
                             ['https://static.javranking.cc/video/cover/1.webp',
                              'https://static.javranking.cc/video/cover/100.webp'])
            self.assertEqual(len(pages['details']), 100)
            pages['markdown'] = awarded_markdown(['100', *ids[:99]])
            items = javranking.fetch_awarded_items(fetch_md, fetch_detail, cache_file, sleep=lambda _: None)
            self.assertEqual(items[0]['code'], 'AAA-100')
            self.assertEqual(items[0]['cover'], 'https://static.javranking.cc/video/cover/100.webp')
            self.assertEqual(len(pages['details']), 100)
            # The previous plugin cache stored only the code string; the next
            # run must fetch the cover once and rewrite the entry as a mapping.
            pages['markdown'] = awarded_markdown(ids)
            cache_file.write_text(json.dumps({key: f'AAA-{int(key):03}' for key in ids}), encoding='utf-8')
            pages['details'].clear()
            items = javranking.fetch_awarded_items(fetch_md, fetch_detail, cache_file, sleep=lambda _: None)
            self.assertEqual(len(pages['details']), 100)
            self.assertEqual(items[0]['cover'], 'https://static.javranking.cc/video/cover/1.webp')
            stored = json.loads(cache_file.read_text(encoding='utf-8'))
            self.assertEqual(stored['1'], {'code': 'AAA-001', 'cover': 'https://static.javranking.cc/video/cover/1.webp'})
            pages['markdown'] = awarded_markdown(ids[:99])
            with self.assertRaisesRegex(javranking.JavRankingError, '链接数量异常'):
                javranking.fetch_awarded_items(fetch_md, fetch_detail, cache_file, sleep=lambda _: None)

    def test_awarded_board_uses_site_level_pages_and_caches(self):
        ids = [str(index) for index in range(1, 101)]
        urls = []

        def fetch_md(url):
            urls.append(url)
            return awarded_markdown(ids)

        def fetch_detail(url):
            urls.append(url)
            key = int(url.rstrip('/').split('/')[-1])
            return detail(f'AAA-{key:03}')

        with tempfile.TemporaryDirectory() as temp:
            with patch.object(javranking, 'DETAIL_DELAY', 0):
                provider = javranking.JavRankingProvider(
                    Path(temp) / 'javranking-awarded.json',
                    fetch_md=fetch_md, fetch_detail=fetch_detail)
                cache = discovery.RankingCache(
                    Path(temp) / 'rankings-cache.json', providers=[provider], clock=lambda: 10000)
                chart = cache.get('javranking_awarded', 'all')
        self.assertEqual(chart['source_url'], f'{javranking.SITE}{javranking.AWARDED}/')
        self.assertEqual([(row['rank'], row['code']) for row in chart['items'][:2]],
                         [(1, 'AAA-001'), (2, 'AAA-002')])
        self.assertEqual(urls[0], f'{javranking.SITE}{javranking.AWARDED}.md')
        self.assertEqual(set(urls[1:]), {f'{javranking.SITE}videos/{key}/' for key in ids})
        self.assertEqual(len(urls), 101)

    def test_awarded_detail_without_number_fails_closed(self):
        ids = [str(index) for index in range(1, 101)]

        def broken(url):
            if url.rstrip('/').endswith('/50'):
                return '<p class="video-code"></p>'
            return detail('AAA-' + url.rstrip('/').split('/')[-1])

        with tempfile.TemporaryDirectory() as temp:
            with self.assertRaisesRegex(javranking.JavRankingError, '缺少唯一有效番号'):
                javranking.fetch_awarded_items(lambda _: awarded_markdown(ids), broken,
                                               Path(temp) / 'awarded.json', sleep=None)


class JavRankingCacheTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.path = Path(self.temp.name) / 'rankings-cache.json'
        self.valid = markdown('dmm-weekly', [(1, 'ABC-001', 'First', '1'), (3, 'DEF-2', 'Second', '2')])

    def cache(self, pages, clock=lambda: 10000, **kwargs):
        replacement = patch.dict(javranking.MIN_ITEMS, {'dmm_weekly': 1})
        replacement.start()
        self.addCleanup(replacement.stop)

        def fetch(_):
            page = pages.pop(0)
            if isinstance(page, Exception):
                raise page
            return page

        provider = javranking.JavRankingProvider(fetch_md=fetch, fetch_detail=lambda _: '',
                                                 fetch_page=lambda _: '')
        return discovery.RankingCache(self.path, providers=[provider],
                                      clock=clock, ttl=60, **kwargs)

    def test_cache_hit_ttl_and_timeout_or_empty_response_keep_last_success(self):
        now = [10000]
        pages = [self.valid, '', javranking.JavRankingError('JavRanking 返回 HTTP 504')]
        cache = self.cache(pages, clock=lambda: now[0])
        first = cache.get('javranking_dmm_weekly', 'all')
        self.assertEqual([(row['rank'], row['code']) for row in first['items']], [(1, 'ABC-001'), (3, 'DEF-2')])
        stored = json.loads(self.path.read_text(encoding='utf-8'))['javranking_dmm_weekly:all']
        self.assertEqual((stored['source'], stored['period']), ('javranking_dmm_weekly', 'all'))
        now[0] += 59
        self.assertEqual(cache.get('javranking_dmm_weekly', 'all'), first)
        now[0] += 1
        empty = cache.get('javranking_dmm_weekly', 'all')
        self.assertTrue(empty['stale'])
        self.assertIn('未收到该榜', empty['error'])
        self.assertEqual(empty['items'], first['items'])
        self.assertEqual(empty['fetched_at'], first['fetched_at'])
        timeout = cache.get('javranking_dmm_weekly', 'all', refresh=True)
        self.assertTrue(timeout['stale'])
        self.assertIn('504', timeout['error'])
        self.assertEqual(timeout['items'], first['items'])

        def blocked(_):
            raise javranking.JavRankingError('JavRanking 返回 HTTP 504')

        provider = javranking.JavRankingProvider(fetch_md=blocked, fetch_detail=lambda _: '')
        restarted = discovery.RankingCache(self.path, providers=[provider],
                                           clock=lambda: now[0], ttl=0)
        stale = restarted.get('javranking_dmm_weekly', 'all')
        self.assertTrue(stale['stale'])
        self.assertIn('504', stale['error'])
        self.assertEqual(stale['items'], first['items'])

    def test_provider_seam_exposes_four_sources_and_all_use_shared_cache(self):
        with patch.dict(javranking.MIN_ITEMS, {'dmm_weekly': 1, 'weekly_hot': 1, 'javlibrary': 1, 'awarded': 1}):
            def fetch_md(url):
                if url.endswith(javranking.AWARDED + '.md'):
                    return awarded_markdown([str(index) for index in range(1, 101)])
                slug = url.rsplit('/', 1)[-1].removesuffix('.md')
                return markdown(slug, [(1, 'ABC-001', 'First', '1')])

            def fetch_detail(url):
                key = url.rstrip('/').split('/')[-1]
                return detail('AAA-' + key, f'https://static.javranking.cc/video/cover/{key}.webp')

            provider = javranking.JavRankingProvider(
                fetch_md=fetch_md, fetch_detail=fetch_detail,
                fetch_page=lambda _: board_page(
                    {'ABC-001': 'https://static.javranking.cc/video/cover/501.webp'}))
            cache = discovery.RankingCache(self.path, providers=[provider], clock=lambda: 10000)
            sources = {item['id']: item for item in cache.sources()}
            self.assertEqual([source for source in sources if source.startswith('javranking_')],
                             [f'javranking_{board["list"]}' for board in javranking.BOARDS])
            for board in javranking.BOARDS:
                source = f'javranking_{board["list"]}'
                self.assertEqual(sources[source]['periods'], ('all',))
                self.assertEqual(sources[source]['default_period'], 'all')
                chart = cache.get(source, None)
                self.assertEqual((chart['source'], chart['period']), (source, 'all'))
                self.assertEqual(chart['source_url'], javranking.board_page_url(board))
                self.assertEqual(len(chart['items']), 100 if board['list'] == 'awarded' else 1)
                self.assertTrue(chart['items'][0]['cover'].startswith(
                    'https://static.javranking.cc/video/cover/'))

    def test_unknown_period_is_rejected_before_fetch(self):
        cache = self.cache([])
        with self.assertRaises(discovery.RankingSelectionError):
            cache.get('javranking_dmm_weekly', 'weekly')


class JavRankingSyncTest(unittest.TestCase):
    class Cache:
        def __init__(self, fail=()):
            self.calls = []
            self.fail = set(fail)

        def get(self, source, period, refresh=False):
            self.calls.append((source, period, refresh))
            if source in self.fail:
                raise discovery.SourceError('来源超时')
            return {'items': [{'code': 'ABC-001', 'rank': 1}], 'stale': False, 'error': ''}

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.path = Path(self.temp.name) / 'schedule.json'

    def test_disabled_and_non_matching_cron_submit_nothing(self):
        cache = self.Cache()
        sync = javranking.JavRankingSync(self.path, cache, clock=lambda: 1000)
        sync.configure(False, '20 4 * * 1')
        self.assertIsNone(sync.tick(datetime(2026, 12, 7, 4, 20, tzinfo=UTC)))
        sync.configure(True, '20 4 * * 1')
        self.assertIsNone(sync.tick(datetime(2026, 12, 7, 4, 21, tzinfo=UTC)))
        self.assertEqual(cache.calls, [])

    def test_cron_claim_runs_four_boards_once_per_minute(self):
        cache = self.Cache()
        sync = javranking.JavRankingSync(self.path, cache, clock=lambda: 1000)
        sync.configure(True, '20 4 * * 1')
        future = sync.tick(datetime(2026, 12, 7, 4, 20, tzinfo=UTC))
        self.assertIsNotNone(future)
        result = future.result(timeout=3)
        self.assertEqual(len(result['results']), 4)
        self.assertEqual([call[0] for call in cache.calls], [source['id'] for source in javranking.SOURCES])
        self.assertIsNone(sync.tick(datetime(2026, 12, 7, 4, 20, tzinfo=UTC)))
        settings = sync.settings()
        self.assertTrue(settings['enabled'])
        self.assertTrue(settings['last_run_at'])
        self.assertIn('已刷新 4/4', settings['last_result'])

    def test_manual_refresh_keeps_other_boards_when_one_fails(self):
        cache = self.Cache(fail={'javranking_awarded'})
        sync = javranking.JavRankingSync(self.path, cache, clock=lambda: 1000)
        self.assertTrue(sync.refresh_all())
        result = sync.wait(timeout=3)
        self.assertEqual(len(result['results']), 3)
        self.assertIn('javranking_awarded', result['errors'])
        self.assertIn('来源超时', sync.settings()['last_failed'][0])

    def test_invalid_cron_is_rejected(self):
        sync = javranking.JavRankingSync(self.path, self.Cache())
        with self.assertRaisesRegex(ValueError, 'Cron 表达式无效'):
            sync.configure(True, '* * *')


class JavRankingApiTest(unittest.TestCase):
    class Rankings:
        def __init__(self):
            self.calls = []

        def sources(self):
            return list(discovery.SOURCES) + list(javranking.SOURCES)

        def source_periods(self, source):
            declared = next((item for item in self.sources() if item['id'] == source), None)
            return tuple(declared.get('periods') or ()) if declared else ()

        def chart_url(self, source, period):
            return discovery.ranking_url(source, period)

        def get(self, source, period, refresh=False):
            if source in javranking.BOARD_BY_ID and period not in (None, 'all'):
                raise discovery.RankingSelectionError('不支持的榜单周期')
            self.calls.append((source, period, refresh))
            return {'source': source, 'period': period or 'all',
                    'source_url': discovery.ranking_url(source, period or 'all'),
                    'stale': False, 'fetched_at': '2026-12-06T00:00:00+00:00', 'ttl_seconds': 3600,
                    'error': None, 'items': [{'code': 'ABC-001', 'title': 'First',
                                              'cover': 'https://static.javranking.cc/video/cover/1.webp',
                                              'source': source, 'source_url': '', 'released_at': ''}]}

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        root = Path(self.temp.name)
        for key in ('DATA_DIR', 'USERS_FILE', 'CONFIG_FILE', 'TASKS_FILE', 'TASKS_DB_FILE',
                    'PRESETS_FILE', 'CUSTOM_CRAWLERS_DIR'):
            value = root if key == 'DATA_DIR' else root / getattr(storage, key).name
            patcher = patch.object(storage, key, value)
            patcher.start()
            self.addCleanup(patcher.stop)
        from javsp_web.fnos_bridge.manager import manager
        settings = patch.object(manager, 'settings', return_value=SimpleNamespace(media_dirs=[]))
        settings.start()
        self.addCleanup(settings.stop)
        self.rankings = self.Rankings()
        self.sync = javranking.JavRankingSync(root / 'schedule.json', self.rankings, clock=lambda: 1000)
        for key, value in (('rankings', self.rankings), ('javranking_sync', self.sync)):
            patcher = patch.object(discovery_api, key, value)
            patcher.start()
            self.addCleanup(patcher.stop)
        app = FastAPI()
        app.include_router(discovery_api.router)
        self.client = TestClient(app)
        self.addCleanup(self.client.close)
        storage.upsert_user('operator', 'fixture-only', 'operator')
        storage.upsert_user('admin2', 'fixture-only', 'admin')
        self.operator = create_session(storage.find_user('operator'))
        self.admin = create_session(storage.find_user('admin2'))

    def sign_in(self, token):
        self.client.cookies.set(SESSION_COOKIE, token)

    def test_sources_list_and_owned_ranking_items(self):
        self.assertEqual(self.client.get('/api/discovery/sources').status_code, 401)
        self.sign_in(self.operator)
        sources = self.client.get('/api/discovery/sources').json()['sources']
        self.assertEqual([source['id'] for source in sources if source['id'].startswith('javranking_')],
                         [f'javranking_{board["list"]}' for board in javranking.BOARDS])
        self.assertTrue(all(source['periods'] == ['all'] and source['default_period'] == 'all'
                            for source in sources if source['id'].startswith('javranking_')))
        task_store.catalog_discovery({'id': 'local', 'created_at': '2026-06-02', 'cover_count': 1,
                                      'progress': {'metadata': {'dvdid': 'abc_001'}}})
        chart = self.client.get('/api/discovery/rankings',
                                params={'source': 'javranking_dmm_weekly', 'period': 'all'}).json()
        self.assertEqual(chart['items'][0]['code'], 'ABC-001')
        self.assertTrue(chart['items'][0]['owned'])
        self.assertEqual(chart['items'][0]['film_id'], 'local')
        self.assertEqual(chart['items'][0]['cover'], '/api/tasks/local/cover/0?thumbnail=true')
        self.assertEqual(chart['items'][0]['source_cover'],
                         'https://static.javranking.cc/video/cover/1.webp')
        self.assertEqual(chart['items'][0]['backdrop'], '/api/tasks/local/backdrop')
        self.assertEqual(self.rankings.calls[-1], ('javranking_dmm_weekly', 'all', False))
        refreshed = self.client.get('/api/discovery/rankings',
                                    params={'source': 'javranking_dmm_weekly', 'period': 'all',
                                            'refresh': 'true'})
        self.assertEqual(refreshed.status_code, 200)
        self.assertTrue(self.rankings.calls[-1][2])
        self.assertEqual(self.client.get('/api/discovery/rankings',
                                         params={'source': 'javranking_dmm_weekly',
                                                 'period': 'weekly'}).status_code, 422)

    def test_schedule_is_admin_only_and_manual_refresh_starts_work(self):
        self.sign_in(self.operator)
        self.assertEqual(self.client.get('/api/discovery/javranking/schedule').status_code, 403)
        self.assertEqual(self.client.put('/api/discovery/javranking/schedule',
                                         json={'enabled': True, 'cron': '20 4 * * 1'}).status_code, 403)
        self.assertEqual(self.client.post('/api/discovery/javranking/refresh').status_code, 202)
        self.sync.wait(timeout=3)
        self.assertEqual(self.client.get('/api/discovery/javranking/schedule').status_code, 403)
        self.sign_in(self.admin)
        schedule = self.client.put('/api/discovery/javranking/schedule',
                                   json={'enabled': True, 'cron': '20 4 * * 1'}).json()
        self.assertTrue(schedule['enabled'])
        self.assertEqual(schedule['cron'], '20 4 * * 1')
        self.assertEqual(self.client.put('/api/discovery/javranking/schedule',
                                         json={'enabled': True, 'cron': '* * *'}).status_code, 400)
        self.assertEqual(self.client.post('/api/discovery/javranking/refresh').status_code, 202)
        self.sync.wait(timeout=3)
        self.assertEqual(len(self.sync.cache.calls), 8)


if __name__ == '__main__':
    unittest.main()
