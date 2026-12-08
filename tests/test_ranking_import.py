import json
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch

from fastapi import FastAPI
from fastapi.testclient import TestClient

from javsp_web import discovery, discovery_api, storage
from javsp_web.auth import SESSION_COOKIE, create_session


def item(index, prefix='ABC'):
    return {'rank': index, 'code': f'{prefix}-{index:03d}', 'title': f'第 {index} 名',
            'source_url': f'/cn/vl_detail.php?id={index}', 'cover': 'https://pics.dmm.co.jp/cover.jpg'}


def items(prefix='ABC', count=25):
    return [item(index, prefix) for index in range(1, count + 1)]


class RankingImportTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        root = Path(self.temp.name)
        for name in ('DATA_DIR', 'USERS_FILE', 'CONFIG_FILE', 'TASKS_FILE', 'TASKS_DB_FILE',
                     'PRESETS_FILE', 'CUSTOM_CRAWLERS_DIR'):
            value = root if name == 'DATA_DIR' else root / getattr(storage, name).name
            patcher = patch.object(storage, name, value)
            patcher.start()
            self.addCleanup(patcher.stop)
        storage.upsert_user('admin', 'fixture-only', 'admin')
        storage.upsert_user('editor', 'fixture-only', 'operator')
        storage.upsert_user('viewer', 'fixture-only', 'viewer')
        self.admin = create_session(storage.find_user('admin'))
        self.editor = create_session(storage.find_user('editor'))
        self.viewer = create_session(storage.find_user('viewer'))
        self.cache_file = root / 'rankings-cache.json'
        self.rankings = discovery.RankingCache(self.cache_file, lambda _: '', clock=lambda: 20000)
        patcher = patch.object(discovery_api, 'rankings', self.rankings)
        patcher.start()
        self.addCleanup(patcher.stop)
        with discovery_api._ranking_import_lock:
            discovery_api._ranking_imports.clear()
        self.addCleanup(lambda: discovery_api._ranking_imports.clear())
        app = FastAPI()
        app.include_router(discovery_api.router)
        self.client = TestClient(app)
        self.addCleanup(self.client.close)

    def sign_in(self, token):
        self.client.cookies.set(SESSION_COOKIE, token)

    def request(self, source='javlibrary_top', period='monthly', token=None):
        if token is not None:
            self.sign_in(token)
        response = self.client.post('/api/discovery/rankings/import-requests',
                                    json={'source': source, 'period': period})
        return response

    def body(self, token, source='javlibrary_top', period='monthly', page_url=None, rows=None,
             import_scope='first_page', page=1):
        return {'token': token, 'source': source, 'period': period,
                'page_url': page_url or f'https://www.f101w.com/cn/'
                                        f'{"vl_bestrated.php" if source == "javlibrary_top" else "vl_mostwanted.php"}'
                                        f'?&mode={1 if period == "monthly" else 2}&page=1',
                'import_scope': import_scope, 'page': page,
                'items': items() if rows is None else rows}

    def stored(self):
        return json.loads(self.cache_file.read_text(encoding='utf8'))

    def status(self, created):
        return self.client.get('/api/discovery/rankings/import-status/' + created['request_id'])

    def cancel(self, created):
        return self.client.post('/api/discovery/rankings/import-cancel', json={'token': created['token']})

    def first_page(self, source='javlibrary_top', period='monthly'):
        return self.client.get('/api/discovery/rankings/first-page',
                               params={'source': source, 'period': period}).json()

    def seed_complete(self, prefix, count=250, period='monthly'):
        return self.rankings.import_items('javlibrary_top', period, items(prefix, count),
                                          url='https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1',
                                          scope='full')

    def test_editor_first_page_writes_an_independent_partial_snapshot(self):
        self.assertEqual(self.client.post('/api/discovery/rankings/import-requests',
                                          json={'source': 'javlibrary_top', 'period': 'monthly'}).status_code, 401)
        self.assertEqual(self.client.post('/api/discovery/rankings/import',
                                          json=self.body('x' * 43)).status_code, 401)
        self.sign_in(self.viewer)
        self.assertEqual(self.request().status_code, 403)
        self.assertEqual(self.request(token=self.editor).status_code, 201)
        created = self.request(token=self.editor).json()
        self.assertEqual((created['source'], created['period']), ('javlibrary_top', 'monthly'))
        self.assertNotIn('page_url', created)
        self.assertNotIn(created['token'], created['source_url'])
        self.assertEqual(created['ttl_seconds'], discovery_api.RANKING_IMPORT_TTL)

        status = self.status(created)
        self.assertEqual(status.status_code, 200)
        self.assertEqual(status.json()['state'], 'pending')

        imported = self.client.post('/api/discovery/rankings/import',
                                    json=self.body(created['token'], page_url=created['source_url']))
        self.assertEqual(imported.status_code, 200, imported.text)
        payload = imported.json()
        self.assertEqual((payload['source'], payload['period'], payload['count']),
                         ('javlibrary_top', 'monthly', 25))
        self.assertEqual((payload['import_scope'], payload['page'], payload['imported_count'],
                          payload['total_items'], payload['is_complete']),
                         ('first_page', 1, 25, 25, False))
        self.assertTrue(payload['imported_at'])

        stored = self.stored()
        self.assertEqual(set(stored), {'javlibrary_top:monthly:first_page'})
        entry = stored['javlibrary_top:monthly:first_page']
        self.assertEqual((entry['import_scope'], entry['imported_page'], entry['imported_count'],
                          entry['total_items'], entry['is_complete'], entry['import_origin']),
                         ('first_page', 1, 25, 25, False, 'browser'))
        self.assertEqual([row['code'] for row in entry['items']], [f'ABC-{index:03d}' for index in range(1, 26)])
        self.assertEqual(entry['items'][0]['source_url'], 'https://www.f101w.com/cn/vl_detail.php?id=1')
        self.assertEqual(entry['items'][0]['cover'], 'https://pics.dmm.co.jp/cover.jpg')
        self.assertIsNone(self.rankings.peek('javlibrary_top', 'monthly'), 'no complete board is fabricated')
        chart = self.rankings.first_page('javlibrary_top', 'monthly')
        self.assertEqual((chart['import_scope'], chart['is_complete'], chart['imported_at']),
                         ('first_page', False, payload['imported_at']))
        view = self.first_page()
        self.assertEqual((view['snapshot']['items'][0]['code'], view['complete']), ('ABC-001', None))

        status = self.status(created).json()
        self.assertEqual((status['state'], status['count'], status['imported_at']),
                         ('used', 25, payload['imported_at']))
        snapshot = self.cache_file.read_bytes()
        replay = self.client.post('/api/discovery/rankings/import',
                                  json=self.body(created['token'], page_url=created['source_url']))
        self.assertEqual(replay.status_code, 410)
        self.assertEqual(self.cache_file.read_bytes(), snapshot)

    def test_cancel_requires_the_creating_session_and_invalidates_the_token(self):
        self.sign_in(self.editor)
        created = self.request().json()
        self.sign_in(self.admin)
        self.assertEqual(self.cancel(created).status_code, 200)
        self.sign_in(self.editor)
        self.assertEqual(self.status(created).status_code, 200)
        self.assertEqual(self.cancel(created).status_code, 200)
        self.assertEqual(self.status(created).status_code, 404)
        self.assertEqual(self.client.post('/api/discovery/rankings/import',
                                          json=self.body(created['token'], page_url=created['source_url']))
                         .status_code, 404)
        self.assertEqual(self.cache_file.exists(), False)

    def test_month_and_total_first_page_snapshots_stay_separate(self):
        self.sign_in(self.editor)
        monthly = self.request(period='monthly').json()
        total = self.request(source='javlibrary_wanted', period='all').json()
        self.assertEqual(self.client.post('/api/discovery/rankings/import',
                                          json=self.body(monthly['token'], page_url=monthly['source_url'],
                                                         rows=items('MON'))).status_code, 200)
        self.assertEqual(self.client.post('/api/discovery/rankings/import',
                                          json=self.body(total['token'], source='javlibrary_wanted',
                                                         period='all', page_url=total['source_url'],
                                                         rows=items('ALL'))).status_code, 200)
        stored = self.stored()
        self.assertEqual(set(stored), {'javlibrary_top:monthly:first_page', 'javlibrary_wanted:all:first_page'})
        self.assertEqual(stored['javlibrary_top:monthly:first_page']['items'][0]['code'], 'MON-001')
        self.assertEqual(stored['javlibrary_wanted:all:first_page']['items'][0]['code'], 'ALL-001')
        self.assertEqual(stored['javlibrary_top:monthly:first_page']['url'],
                         'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1')
        self.assertEqual(stored['javlibrary_wanted:all:first_page']['url'],
                         'https://www.f101w.com/cn/vl_mostwanted.php?&mode=2&page=1')

    def test_first_page_does_not_touch_a_complete_board_and_full_import_replaces_it(self):
        old = self.seed_complete('OLD', 250)
        complete_before = self.stored()['javlibrary_top:monthly']
        self.sign_in(self.editor)
        created = self.request().json()
        imported = self.client.post('/api/discovery/rankings/import',
                                    json=self.body(created['token'], page_url=created['source_url'],
                                                   rows=items('NEW'))).json()
        self.assertEqual((imported['import_scope'], imported['total_items'], imported['is_complete']),
                         ('first_page', 25, False))
        stored = self.stored()
        self.assertEqual(set(stored), {'javlibrary_top:monthly', 'javlibrary_top:monthly:first_page'})
        self.assertEqual(stored['javlibrary_top:monthly'], complete_before,
                         'first-page import leaves every complete snapshot field untouched')
        self.assertEqual([row['code'] for row in stored['javlibrary_top:monthly']['items']],
                         [f'OLD-{index:03d}' for index in range(1, 251)])
        self.assertEqual(stored['javlibrary_top:monthly']['items'][29]['code'], 'OLD-030',
                         'old complete rank 30 stays at position 30')
        snapshot = stored['javlibrary_top:monthly:first_page']
        self.assertEqual(snapshot['items'][4]['code'], 'NEW-005', 'new first-page rank 5 keeps its new order')
        self.assertEqual((snapshot['total_items'], snapshot['is_complete']), (25, False))

        view = self.first_page()
        self.assertEqual(view['snapshot']['items'][4]['code'], 'NEW-005')
        self.assertEqual(view['complete']['items'][29]['code'], 'OLD-030')
        self.assertEqual(view['complete']['total_items'], 250)
        self.assertEqual(view['complete']['fetched_at'], old['fetched_at'])

        full_created = self.request(token=self.editor).json()
        full = self.client.post('/api/discovery/rankings/import',
                                json=self.body(full_created['token'], page_url=full_created['source_url'],
                                               rows=items('FULL', 250), import_scope='full', page=None))
        self.assertEqual(full.status_code, 200, full.text)
        full_payload = full.json()
        self.assertEqual((full_payload['import_scope'], full_payload['page'], full_payload['imported_count'],
                          full_payload['total_items'], full_payload['is_complete']),
                         ('full', None, 250, 250, True))
        stored = self.stored()
        self.assertEqual(set(stored), {'javlibrary_top:monthly'})
        self.assertEqual(len(stored['javlibrary_top:monthly']['items']), 250)
        self.assertEqual(stored['javlibrary_top:monthly']['items'][0]['code'], 'FULL-001')
        self.assertEqual(stored['javlibrary_top:monthly']['is_complete'], True)
        self.assertIsNone(self.first_page()['snapshot'], 'full import supersedes the partial snapshot')
        self.assertEqual(self.rankings.peek('javlibrary_top', 'monthly')['items'][29]['code'], 'FULL-030')

    def test_wrong_period_domain_board_page_and_count_keep_both_snapshots(self):
        old = self.seed_complete('OLD', 25)
        snapshot = self.cache_file.read_bytes()
        self.sign_in(self.editor)
        created = self.request().json()
        token = created['token']
        bad = [
            self.body(token, period='all', page_url='https://www.f101w.com/cn/vl_bestrated.php?&mode=2&page=1'),
            self.body(token, page_url='https://www.f101w.com/cn/vl_bestrated.php?&mode=2&page=1'),
            self.body(token, page_url='https://evil.example/cn/vl_bestrated.php?&mode=1&page=1'),
            self.body(token, page_url='https://www.f101w.com/cn/vl_mostwanted.php?&mode=1&page=1'),
            self.body(token, page_url='https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=2'),
            self.body(token, rows=items()[:19]),
            self.body(token, page=2),
        ]
        for payload in bad:
            with self.subTest(payload=(payload['page_url'], payload.get('page'))):
                response = self.client.post('/api/discovery/rankings/import', json=payload)
                self.assertEqual(response.status_code, 422, response.text)
                self.assertEqual(self.cache_file.read_bytes(), snapshot)
        status = self.status(created).json()
        self.assertEqual(status['state'], 'pending')
        self.assertEqual(self.rankings.peek('javlibrary_top', 'monthly')['imported_at'], old['imported_at'])
        self.assertIsNone(self.rankings.first_page('javlibrary_top', 'monthly'))
        self.assertEqual(self.client.post('/api/discovery/rankings/import',
                                          json=self.body(token, page_url=created['source_url'])).status_code, 200)
        self.assertEqual(self.rankings.first_page('javlibrary_top', 'monthly')['items'][0]['code'], 'ABC-001')
        self.assertEqual(self.rankings.peek('javlibrary_top', 'monthly')['items'][0]['code'], 'OLD-001')

    def test_expired_unknown_and_other_session_tokens_are_rejected_without_cache_change(self):
        self.seed_complete('OLD', 25)
        snapshot = self.cache_file.read_bytes()
        self.sign_in(self.editor)
        created = self.request().json()
        with discovery_api._ranking_import_lock:
            discovery_api._ranking_imports[created['token']]['expires_at'] = time.time() - 1
        expired = self.client.post('/api/discovery/rankings/import',
                                   json=self.body(created['token'], page_url=created['source_url']))
        self.assertEqual(expired.status_code, 410)
        self.assertEqual(self.cache_file.read_bytes(), snapshot)
        self.assertEqual(self.status(created).json()['state'], 'expired')

        self.sign_in(self.admin)
        fresh = self.request(token=self.admin).json()
        self.sign_in(self.editor)
        other_session = self.client.post('/api/discovery/rankings/import',
                                         json=self.body(fresh['token'], page_url=fresh['source_url']))
        self.assertEqual(other_session.status_code, 404)
        self.assertEqual(self.client.post('/api/discovery/rankings/import',
                                          json=self.body('x' * 43)).status_code, 404)
        self.assertEqual(self.cache_file.read_bytes(), snapshot)
        self.rankings.import_items('javlibrary_top', 'monthly', items('NEW'), url='https://www.f101w.com/cn/new',
                                   scope='full')
        self.assertEqual(self.rankings.peek('javlibrary_top', 'monthly')['items'][0]['code'], 'NEW-001')

    def test_item_format_order_duplicates_and_role_are_validated(self):
        self.seed_complete('OLD', 25)
        snapshot = self.cache_file.read_bytes()
        self.sign_in(self.editor)
        created = self.request().json()
        duplicate = items()
        duplicate[3]['code'] = duplicate[0]['code']
        wrong_order = items()
        wrong_order[0]['rank'] = 2
        bad = [
            [{'rank': 1, 'code': 'not a code', 'title': ''}] + items()[1:],
            duplicate,
            wrong_order,
            items(count=201),
        ]
        for rows in bad:
            response = self.client.post('/api/discovery/rankings/import',
                                        json=self.body(created['token'], page_url=created['source_url'], rows=rows))
            self.assertEqual(response.status_code, 422, response.text)
            self.assertEqual(self.cache_file.read_bytes(), snapshot)

        self.sign_in(self.viewer)
        denied = self.client.post('/api/discovery/rankings/import',
                                  json=self.body(created['token'], page_url=created['source_url']))
        self.assertEqual(denied.status_code, 403)
        self.assertEqual(self.status(created).status_code, 403)
        self.assertEqual(self.cache_file.read_bytes(), snapshot)

    def test_first_page_api_keeps_owned_cover_and_jump_after_import(self):
        self.sign_in(self.editor)
        created = self.request().json()
        rows = items()
        self.assertEqual(self.client.post('/api/discovery/rankings/import',
                                          json=self.body(created['token'], page_url=created['source_url'],
                                                         rows=rows)).status_code, 200)
        owned = discovery.Inventory([{'id': 'owned-1', 'cover_count': 1,
                                      'progress': {'metadata': {'dvdid': 'ABC-001'}}}])
        with patch.object(discovery_api, 'inventory', lambda: owned):
            chart = self.first_page()
        first = chart['snapshot']['items'][0]
        self.assertEqual((first['code'], first['owned'], first['film_id']),
                         ('ABC-001', True, 'owned-1'))
        self.assertEqual(first['source_cover'], 'https://pics.dmm.co.jp/cover.jpg')
        self.assertEqual(first['cover'], '/api/tasks/owned-1/cover/0?thumbnail=true')
        self.assertEqual(first['backdrop'], '/api/tasks/owned-1/backdrop')
        self.assertEqual(first['source_url'], 'https://www.f101w.com/cn/vl_detail.php?id=1')
        self.assertEqual((chart['snapshot']['import_scope'], chart['snapshot']['is_complete']),
                         ('first_page', False))
        self.assertIsNone(chart['complete'])

    def test_javlibrary_domain_and_orders_are_accepted(self):
        self.sign_in(self.editor)
        created = self.request(source='javlibrary_top', period='all').json()
        page_url = 'https://www.javlibrary.com/cn/vl_bestrated.php?&mode=2&page=1'
        response = self.client.post('/api/discovery/rankings/import',
                                    json=self.body(created['token'], period='all', page_url=page_url))
        self.assertEqual(response.status_code, 200, response.text)
        snapshot = self.rankings.first_page('javlibrary_top', 'all')
        self.assertEqual((snapshot['source'], snapshot['period'], snapshot['items'][0]['code']),
                         ('javlibrary_top', 'all', 'ABC-001'))
        self.assertEqual(self.client.post('/api/discovery/rankings/import',
                                          json=self.body(created['token'], period='all',
                                                         page_url=page_url)).status_code, 410)


if __name__ == '__main__':
    unittest.main()
