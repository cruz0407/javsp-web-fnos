from pathlib import Path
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
            {'id': 'valid', 'progress': {'metadata': {'dvdid': 'abc_001'}}},
            {'id': 'wrong', 'progress': {'metadata': {'dvdid': 'anything ABC-1'}}},
            {'id': 'missing', 'title': 'ABC-1'},
        ])
        self.assertEqual(inventory.mark(rows[0])['film_id'], 'valid')
        self.assertFalse(inventory.mark(rows[1])['owned'])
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
