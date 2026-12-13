from concurrent.futures import ThreadPoolExecutor
from datetime import UTC, datetime
import json
from pathlib import Path
import tempfile
import time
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


def month_index(months):
    lines = ['# 榜单目录', '', f'Canonical HTML: {javranking.BASE}', '']
    for period in months:
        lines.append(f'- [DMM]({javranking.BASE}dmm-monthly-{period}/) · '
                     f'Markdown: {javranking.BASE}dmm-monthly-{period}.md')
    return '\n'.join(lines) + '\n'


def monthly_markdown(period, rows):
    return markdown(f'dmm-monthly-{period}', rows)


class JavRankingMonthlyTest(unittest.TestCase):
    def test_directory_detects_valid_months_and_ignores_invalid_entries(self):
        index = month_index(['2026-11', '2026-10', '2025-12', '2026-13', '2024-00', '2026-11'])
        self.assertEqual(javranking.parse_month_index(index), ('2026-11', '2026-10', '2025-12'))
        self.assertEqual(javranking.parse_month_index(
            f'Canonical HTML: {javranking.BASE}\n- {javranking.BASE}dmm-monthly-2027-01.md\n'),
            ('2027-01',))
        with self.assertRaisesRegex(javranking.JavRankingError, '未收到'):
            javranking.parse_month_index('- dmm-monthly-2026-11.md')
        with self.assertRaisesRegex(javranking.JavRankingError, '未列出'):
            javranking.parse_month_index(f'Canonical HTML: {javranking.BASE}\n')
        for invalid in ('2026-1', '2026-13', '2026-00', '1999-12', '2101-01', '2026/11', '', None):
            with self.subTest(value=invalid):
                self.assertIsNone(javranking.month_period(invalid))

    def test_monthly_table_uses_its_source_and_keeps_published_ranks(self):
        body = monthly_markdown('2026-10', [
            (1, 'MON-001', 'First', '11'),
            (3, 'MON-003', 'Third', '12'),
            (100, 'MON-100', 'Last', '13'),
        ])
        rows = javranking.parse_table(body, 'dmm-monthly-2026-10')
        self.assertEqual([(row['rank'], row['code']) for row in rows],
                         [(1, 'MON-001'), (3, 'MON-003'), (100, 'MON-100')])
        self.assertEqual({row['source'] for row in rows}, {javranking.MONTHLY_SOURCE})
        self.assertEqual(rows[1]['source_url'], f'{javranking.SITE}videos/12/')
        with self.assertRaisesRegex(javranking.JavRankingError, '未收到该榜'):
            javranking.parse_table(body, 'dmm-monthly-2026-11')

    def test_monthly_fetch_uses_board_urls_minimum_and_covers(self):
        body = monthly_markdown('2026-11', [
            (1, 'MON-001', 'First', '11'), (2, 'MON-002', 'Second', '12')])
        cover = 'https://static.javranking.cc/video/cover/12.webp'
        requested = []

        def fetch_md(url):
            requested.append(url)
            return body

        def fetch_page(url):
            requested.append(url)
            return board_page({'MON-001': cover})

        with patch.object(javranking, 'MONTHLY_MIN_ITEMS', 2):
            rows = javranking.fetch_items(javranking.MONTHLY_SOURCE, '2026-11', fetch_md,
                                          lambda _: '', None, fetch_page)
        self.assertEqual(requested, [f'{javranking.BASE}dmm-monthly-2026-11.md',
                                     f'{javranking.BASE}dmm-monthly-2026-11/'])
        self.assertEqual([row['cover'] for row in rows], [cover, ''])
        with patch.object(javranking, 'MONTHLY_MIN_ITEMS', 3), \
                self.assertRaisesRegex(javranking.JavRankingError, '至少 3'):
            javranking.fetch_items(javranking.MONTHLY_SOURCE, '2026-11', lambda _: body)
        with self.assertRaisesRegex(javranking.JavRankingError, '周期无效'):
            javranking.fetch_items(javranking.MONTHLY_SOURCE, '2026-13', lambda _: body)

    def test_provider_registers_months_and_cache_keys_use_source_period(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            index = month_index(['2026-11', '2026-10'])
            bodies = {'2026-11': monthly_markdown('2026-11', [
                          (1, 'MON-001', 'First', '11'), (2, 'MON-002', 'Second', '12')]),
                      '2026-10': monthly_markdown('2026-10', [(1, 'OLD-001', 'First', '13')])}
            calls = []

            def fetch_md(url):
                calls.append(url)
                if url.endswith('index.md'):
                    return index
                return bodies[url.rsplit('dmm-monthly-', 1)[-1].split('.md')[0]]

            provider = javranking.JavRankingProvider(
                fetch_md=fetch_md, fetch_page=lambda _: '', months_fetch=fetch_md,
                months_path=root / 'months.json', clock=lambda: 10000)
            with patch.object(javranking, 'MONTHLY_MIN_ITEMS', 1):
                cache = discovery.RankingCache(root / 'rankings-cache.json', providers=[provider],
                                               clock=lambda: 10000, ttl=60)
                sources = {item['id']: item for item in cache.sources()}
                self.assertEqual(sources[javranking.MONTHLY_SOURCE]['periods'], ('2026-11', '2026-10'))
                self.assertEqual(sources[javranking.MONTHLY_SOURCE]['default_period'], '2026-11')
                chart = cache.get(javranking.MONTHLY_SOURCE, None)
                self.assertEqual((chart['period'], chart['source_url']),
                                 ('2026-11', f'{javranking.BASE}dmm-monthly-2026-11/'))
                self.assertEqual([(row['rank'], row['code']) for row in chart['items']],
                                 [(1, 'MON-001'), (2, 'MON-002')])
                stored = json.loads((root / 'rankings-cache.json').read_text(encoding='utf-8'))
                self.assertIn('javranking_dmm_monthly:2026-11', stored)
                self.assertEqual(stored['javranking_dmm_monthly:2026-11']['period'], '2026-11')
                with self.assertRaises(discovery.RankingSelectionError):
                    cache.get(javranking.MONTHLY_SOURCE, '2026-09')
                with self.assertRaises(discovery.RankingSelectionError):
                    cache.get(javranking.MONTHLY_SOURCE, '2026-13')
            with self.assertRaisesRegex(discovery.SourceError, '没有该月份'):
                provider.fetch(javranking.MONTHLY_SOURCE, '2026-09')
            self.assertEqual(provider.url(javranking.MONTHLY_SOURCE, '2026-10'),
                             f'{javranking.BASE}dmm-monthly-2026-10/')
            self.assertEqual(provider.url(javranking.MONTHLY_SOURCE, '2026-13'), '')
            self.assertIn(f'{javranking.BASE}index.md', calls)

    def test_catalog_persists_months_and_caches_directory_failures(self):
        now = [10000]
        pages = [month_index(['2026-11', '2026-10']), javranking.JavRankingError('目录不可用')]
        calls = []

        def fetch(_):
            calls.append(1)
            page = pages.pop(0) if pages else javranking.JavRankingError('目录不可用')
            if isinstance(page, Exception):
                raise page
            return page

        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / 'months.json'
            catalog = javranking.MonthlyCatalog(path, fetch=fetch, clock=lambda: now[0], ttl=60)
            self.assertEqual(catalog.months(), ('2026-11', '2026-10'))
            self.assertEqual(json.loads(path.read_text(encoding='utf-8'))['months'],
                             ['2026-11', '2026-10'])
            now[0] += 61
            self.assertEqual(catalog.months(), ('2026-11', '2026-10'))
            self.assertEqual(len(calls), 2)
            now[0] += 1
            self.assertEqual(catalog.months(), ('2026-11', '2026-10'))
            self.assertEqual(len(calls), 2)
            # A fresh process reuses the saved listing without touching the directory.
            restarted = javranking.MonthlyCatalog(path, fetch=lambda _: (_ for _ in ()).throw(
                AssertionError('目录不应被请求')), clock=lambda: 10001, ttl=60)
            self.assertEqual(restarted.months(), ('2026-11', '2026-10'))

    def test_latest_month_prefers_current_and_handles_cross_year_and_gaps(self):
        latest = javranking.MonthlyCatalog.latest
        self.assertEqual(latest(('2027-01', '2026-12'), datetime(2027, 1, 5)), '2027-01')
        self.assertEqual(latest(('2026-12', '2026-11'), datetime(2027, 2, 5)), '2026-12')
        self.assertEqual(latest(('2026-10', '2026-08'), datetime(2026, 12, 5)), '2026-10')
        self.assertEqual(latest((), datetime(2026, 12, 5)), '')

    def test_concurrent_monthly_reads_fetch_the_board_once(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            index = month_index(['2026-11'])
            body = monthly_markdown('2026-11', [(1, 'MON-001', 'First', '11')])
            counts = {'index': 0, 'month': 0}

            def fetch_md(url):
                if url.endswith('index.md'):
                    counts['index'] += 1
                    return index
                counts['month'] += 1
                time.sleep(0.05)
                return body

            provider = javranking.JavRankingProvider(
                fetch_md=fetch_md, fetch_page=lambda _: '', months_fetch=fetch_md,
                months_path=root / 'months.json', clock=lambda: 10000)
            with patch.object(javranking, 'MONTHLY_MIN_ITEMS', 1):
                cache = discovery.RankingCache(root / 'rankings-cache.json', providers=[provider],
                                               clock=lambda: 10000, ttl=60)

                def read(_):
                    chart = cache.get(javranking.MONTHLY_SOURCE, '2026-11')
                    return [(row['rank'], row['code']) for row in chart['items']]

                with ThreadPoolExecutor(max_workers=6) as pool:
                    results = list(pool.map(read, range(6)))
            self.assertEqual(results, [[(1, 'MON-001')]] * 6)
            self.assertEqual(counts, {'index': 1, 'month': 1})
            stored = json.loads((root / 'rankings-cache.json').read_text(encoding='utf-8'))
            self.assertIn('javranking_dmm_monthly:2026-11', stored)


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
            self.assertEqual([source for source in sources if source.startswith('javranking_')
                              and source != javranking.MONTHLY_SOURCE],
                             [f'javranking_{board["list"]}' for board in javranking.BOARDS])
            self.assertEqual(sources[javranking.MONTHLY_SOURCE]['periods'], ())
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

    def test_scheduler_refreshes_only_the_current_or_latest_month(self):
        cache = self.Cache()
        pages = [month_index(['2026-11', '2026-10'])]
        catalog = javranking.MonthlyCatalog(None, fetch=lambda _: pages[-1], clock=lambda: 1000)
        sync = javranking.JavRankingSync(self.path, cache, clock=lambda: 1000, monthly=catalog)
        sync.configure(True, '20 4 * * 1')
        with patch.object(javranking, 'local_now',
                          return_value=datetime(2026, 12, 14, 4, 20, tzinfo=UTC)):
            result = sync.tick(datetime(2026, 12, 14, 4, 20, tzinfo=UTC)).result(timeout=3)
        self.assertEqual([call for call in cache.calls if call[0] == javranking.MONTHLY_SOURCE],
                         [(javranking.MONTHLY_SOURCE, '2026-11', True)])
        self.assertNotIn((javranking.MONTHLY_SOURCE, '2026-10', True), cache.calls)
        self.assertEqual(len(result['results']), 5)
        self.assertIn('已刷新 5/5', result['message'])

        pages.append(month_index(['2027-01', '2026-12', '2026-11']))
        cache.calls.clear()
        with patch.object(javranking, 'local_now',
                          return_value=datetime(2027, 1, 11, 4, 20, tzinfo=UTC)):
            sync.tick(datetime(2027, 1, 11, 4, 20, tzinfo=UTC)).result(timeout=3)
        self.assertEqual([call for call in cache.calls if call[0] == javranking.MONTHLY_SOURCE],
                         [(javranking.MONTHLY_SOURCE, '2027-01', True)])

        cache.calls.clear()
        pages.append(month_index(['2026-10', '2026-08']))
        held = javranking.MonthlyCatalog(None, fetch=lambda _: pages[-1], clock=lambda: 1000)
        missing = javranking.JavRankingSync(self.path, cache, clock=lambda: 1000, monthly=held)
        missing.configure(True, '20 4 * * 1')
        with patch.object(javranking, 'local_now',
                          return_value=datetime(2027, 2, 8, 4, 20, tzinfo=UTC)):
            missing.tick(datetime(2027, 2, 8, 4, 20, tzinfo=UTC)).result(timeout=3)
        self.assertEqual([call for call in cache.calls if call[0] == javranking.MONTHLY_SOURCE],
                         [(javranking.MONTHLY_SOURCE, '2026-10', True)])


class JavRankingApiTest(unittest.TestCase):
    class Rankings:
        def __init__(self):
            self.calls = []

        def sources(self):
            return list(discovery.SOURCES) + list(javranking.SOURCES) + [
                {'id': javranking.MONTHLY_SOURCE, 'name': javranking.MONTHLY_NAME,
                 'periods': ('2026-11', '2026-10'), 'default_period': '2026-11'}]

        def source_periods(self, source):
            declared = next((item for item in self.sources() if item['id'] == source), None)
            return tuple(declared.get('periods') or ()) if declared else ()

        def chart_url(self, source, period):
            return discovery.ranking_url(source, period)

        def get(self, source, period, refresh=False):
            if source in javranking.BOARD_BY_ID and period not in (None, 'all'):
                raise discovery.RankingSelectionError('不支持的榜单周期')
            if source == javranking.MONTHLY_SOURCE and period not in (None, '2026-11', '2026-10'):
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
        self.assertEqual([source['id'] for source in sources if source['id'].startswith('javranking_')
                          and source['id'] != javranking.MONTHLY_SOURCE],
                         [f'javranking_{board["list"]}' for board in javranking.BOARDS])
        self.assertTrue(all(source['periods'] == ['all'] and source['default_period'] == 'all'
                            for source in sources if source['id'].startswith('javranking_')
                            and source['id'] != javranking.MONTHLY_SOURCE))
        monthly = next(source for source in sources if source['id'] == javranking.MONTHLY_SOURCE)
        self.assertEqual((monthly['periods'], monthly['default_period']),
                         (['2026-11', '2026-10'], '2026-11'))
        self.assertEqual(self.client.get('/api/discovery/rankings',
                                         params={'source': javranking.MONTHLY_SOURCE,
                                                 'period': '2026-10'}).status_code, 200)
        self.assertEqual(self.rankings.calls[-1], (javranking.MONTHLY_SOURCE, '2026-10', False))
        self.assertEqual(self.client.get('/api/discovery/rankings',
                                         params={'source': javranking.MONTHLY_SOURCE,
                                                 'period': '2026-09'}).status_code, 422)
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
