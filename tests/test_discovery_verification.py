import threading
import time
import unittest
from datetime import datetime
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest.mock import patch

from fastapi import FastAPI
from fastapi.testclient import TestClient

from javsp_web import discovery, discovery_api, storage, task_store
from javsp_web.auth import SESSION_COOKIE, create_session


def html_response(content='', status=200, extra=None):
    class Response:
        status_code = status
        headers = {'Content-Type': 'text/html; charset=utf-8', **(extra or {})}

        def __enter__(self):
            return self

        def __exit__(self, *_):
            return False

        def iter_content(self, _size):
            yield content.encode('utf-8')

    return Response()


def movie(code, title, key):
    return (f'<div class="item"><a class="box" href="/v/{key}" title="{title}"><div class="cover">'
            f'<img src="https://c0.jdbstatic.com/covers/{key}.jpg"></div>'
            f'<div class="video-title"><strong>{code}</strong></div></a></div>')


def board(*items):
    return '<html><h3 class="main-title">Rankings</h3><div class="movie-list">' + ''.join(items) + '</div></html>'


def javlibrary_page(codes):
    cards = ''.join(
        f'<div class="video" id="{code}"><a href="./{code}.html"><div class="id">{code}</div>'
        f'<div class="title">{code} title</div>'
        f'<img src="https://pics.dmm.co.jp/{code}.jpg"></a></div>' for code in codes)
    return f'<html><div class="videothumblist"><div class="videos">{cards}</div></div></html>'


def missav_page(codes):
    cards = ''.join(
        f'<div class="thumbnail group"><a href="/cn/{code}" alt="{code}">'
        f'<img data-src="https://surrit.com/{code}.jpg"></a>'
        f'<div class="text-secondary">{code} title</div></div>' for code in codes)
    return f'<html><body><div class="row">{cards}</div></body></html>'


class FakeManager:
    def __init__(self):
        self.scope = ''
        self.token = ''
        self.url = ''
        self.cookies = None
        self.payload = None
        self.error = ''
        self.error_code = ''
        self.pending = False
        self.starts = 0
        self.finished = threading.Event()
        self.cancelled = []
        self.closed = []

    def register_scope(self, scope, timeout=180):
        self.scope = scope
        self.token = 'worker-token'
        return {'JAVSP_MANUAL_BROWSER_TOKEN': self.token}

    def start(self, token, url, timeout, cookies, proxy):
        self.starts += 1
        self.url, self.cookies = url, cookies
        return {'job_id': 'job-1'}

    def status(self):
        if not self.scope:
            return []
        return [{'id': 'session-1', 'scope': self.scope, 'host': 'javdb.com',
                 'status': 'waiting', 'expires_at': time.time() + 300}]

    def result(self, token, job_id):
        if self.error:
            self.finished.set()
            return {'state': 'error', 'error': self.error, 'error_code': self.error_code}
        if self.pending:
            return {'state': 'pending'}
        self.finished.set()
        return {'state': 'done', 'result': self.payload}

    def cancel(self, session_id):
        self.cancelled.append(session_id)
        self.finished.set()
        return True

    def close_scope(self, scope):
        self.closed.append(scope)


class MissavFakeManager(FakeManager):
    """Serves the verified MissAV first page and fails the continuation page."""

    def __init__(self, page):
        super().__init__()
        self.page = page
        self.jobs = {}
        self.starts = []

    def start(self, token, url, timeout, cookies, proxy):
        job_id = f'job-{len(self.jobs) + 1}'
        self.starts.append(url)
        self.jobs[job_id] = url
        return {'job_id': job_id}

    def result(self, token, job_id):
        url = self.jobs[job_id]
        if 'page=2' in url:
            return {'state': 'error', 'error': '后续榜单页面读取失败'}
        return {'state': 'done', 'result': {'status': 200, 'url': url, 'response': self.page}}


class DiscoveryVerificationTest(unittest.TestCase):
    def test_challenge_login_rate_limit_forbidden_offline_and_unindexed_are_distinct(self):
        cases = (
            (html_response('', 403, {'cf-mitigated': 'challenge'}), 'challenge'),
            (html_response('<html><title>Just a moment...</title></html>', 403), 'challenge'),
            (html_response('<html><title>Just a moment...</title></html>', 200), 'challenge'),
            (html_response('<html><title>Attention Required!</title></html>', 403), 'forbidden'),
            (html_response('', 429), 'rate_limit'),
            (html_response('', 302, {'Location': '/login'}), 'login'),
            (html_response('', 403), 'forbidden'),
            (html_response('', 404), 'not_indexed'),
        )
        with patch.object(discovery, '_cookiecloud_cookies', return_value=({}, '')), \
                patch.object(discovery.storage, 'get_cookiecloud_settings', return_value={'enabled': False}):
            for response, expected in cases:
                with self.subTest(expected, status=response.status_code):
                    with patch.object(discovery.requests, 'get', return_value=response):
                        with self.assertRaises(discovery.SourceError) as context:
                            discovery.fetch_html('https://javdb.com/rankings/movies?p=weekly')
                    self.assertEqual(context.exception.code, expected)

    def test_offline_is_not_reported_as_a_site_challenge(self):
        with patch.object(discovery, '_cookiecloud_cookies', return_value=({}, '')), \
                patch.object(discovery.requests, 'get',
                             side_effect=discovery.requests.ConnectionError('no network')):
            with self.assertRaises(discovery.SourceError) as context:
                discovery.fetch_html('https://javdb.com/rankings/movies?p=weekly')
        self.assertEqual(context.exception.code, 'offline')
        self.assertNotIn('人机验证', str(context.exception))

    def test_challenge_refresh_keeps_last_good_items_and_never_stores_the_challenge_page(self):
        with TemporaryDirectory() as temp:
            pages = [board(movie('ABC-001', 'First', 'first'))]
            cache = discovery.RankingCache(Path(temp) / 'cache.json', lambda _: pages.pop(0),
                                           clock=lambda: 10000, ttl=60)

            def challenge(_):
                raise discovery.SourceError('javdb.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）',
                                            403, 'challenge')

            first = cache.get('javdb', 'weekly')
            cache.fetch = challenge
            stale = cache.get('javdb', 'weekly', refresh=True)
            self.assertTrue(stale['stale'])
            self.assertEqual(stale['error_code'], 'challenge')
            self.assertEqual(stale['items'], first['items'])
            stored = (Path(temp) / 'cache.json').read_text(encoding='utf8')
            self.assertIn('ABC-001', stored)
            self.assertNotIn('Just a moment', stored)
            self.assertNotIn('challenge-platform', stored)

    def test_verified_import_accepts_only_the_requested_source_period_and_page(self):
        with TemporaryDirectory() as temp:
            cache = discovery.RankingCache(Path(temp) / 'cache.json',
                                           lambda _: self.fail('network must not be used'),
                                           clock=lambda: 10000, ttl=60)
            content = board(movie('ABC-001', 'First', 'first'))
            chart = cache.import_verified('javdb', 'weekly', content,
                                          url='https://javdb.com/rankings/movies?p=weekly&t=censored', page=1)
            self.assertEqual([row['code'] for row in chart['items']], ['ABC-001'])
            self.assertEqual(cache.get('javdb', 'weekly')['items'], chart['items'])
            for url in ('https://other.test/rankings/movies?p=weekly',
                        'https://javdb.com/rankings/movies?p=monthly'):
                with self.assertRaisesRegex(discovery.SourceError, '来源、周期或页码|不一致'):
                    cache.import_verified('javdb', 'weekly', content, url=url, page=1)
            with self.assertRaisesRegex(discovery.SourceError, '人机验证'):
                cache.import_verified('javdb', 'weekly', '<title>Just a moment...</title>',
                                      url='https://javdb.com/rankings/movies?p=weekly', page=1)
            self.assertEqual(cache.get('javdb', 'weekly')['items'], chart['items'])

    def test_verified_multi_page_source_writes_a_snapshot_without_replacing_the_complete_board(self):
        with TemporaryDirectory() as temp:
            cache = discovery.RankingCache(Path(temp) / 'cache.json', lambda _: '', clock=lambda: 10000, ttl=60)
            complete = {'timestamp': 9000, 'items': [{'code': 'OLD-001', 'rank': 1}],
                        'url': 'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1',
                        'source': 'javlibrary_top', 'period': 'monthly', 'is_complete': True}
            (Path(temp) / 'cache.json').write_text(
                '{"javlibrary_top:monthly": ' + __import__('json').dumps(complete) + '}', encoding='utf8')
            page = ('<html><div class="videothumblist"><div class="videos"><div class="video" id="v">'
                    '<a href="./a.html"><div class="id">NEW-001</div><img src="https://pics.dmm.co.jp/x.jpg"></a>'
                    '</div></div></div></html>')
            cache.import_verified('javlibrary_top', 'monthly', page,
                                  url='https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1', page=1)
            self.assertEqual(cache.peek('javlibrary_top', 'monthly')['items'][0]['code'], 'OLD-001')
            snapshot = cache.first_page('javlibrary_top', 'monthly')
            self.assertEqual(snapshot['items'][0]['code'], 'NEW-001')
            self.assertFalse(snapshot['is_complete'])
            self.assertEqual(snapshot['import_origin'], 'verification')
            with self.assertRaisesRegex(discovery.SourceError, '只支持榜单首页'):
                cache.import_verified('javlibrary_top', 'monthly', page,
                                      url='https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=2', page=2)

    def test_slow_verified_read_does_not_hold_the_cache_lock(self):
        with TemporaryDirectory() as temp:
            entered = threading.Event()
            release = threading.Event()

            def slow(_):
                entered.set()
                release.wait(5)
                return board(movie('ABC-001', 'First', 'first'))

            cache = discovery.RankingCache(Path(temp) / 'cache.json', slow, clock=lambda: 10000, ttl=60)
            worker = threading.Thread(target=lambda: cache.get('javdb', 'weekly'))
            worker.start()
            self.assertTrue(entered.wait(2))
            started = time.monotonic()
            self.assertIsNone(cache.peek('javdb', 'weekly'))
            self.assertLess(time.monotonic() - started, .5)
            release.set()
            worker.join(3)
            self.assertFalse(worker.is_alive())


    def test_verified_restore_clears_same_round_failure_and_keeps_newer_round_failure(self):
        url = discovery.ranking_page_url('more_hot', 'daily', 1)

        def challenge(_):
            raise discovery.SourceError('MissAV 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）',
                                        403, 'challenge')

        for page_read_at, expect_error in ((260.0, False), (120.0, True)):
            with self.subTest(page_read_at=page_read_at), TemporaryDirectory() as temp:
                now = [100.0]
                cache = discovery.RankingCache(Path(temp) / 'cache.json', challenge,
                                               clock=lambda now=now: now[0], ttl=3600)
                cache.import_items('more_hot', 'daily',
                                   [{'rank': 1, 'code': 'OLD-001', 'title': 'Old'}], url=url, scope='full')
                now[0] = 150
                self.assertEqual(cache.get('more_hot', 'daily', refresh=True)['error_code'], 'challenge')
                now[0] = 300
                chart = cache.import_verified('more_hot', 'daily', missav_page(['NEW-001']), url=url,
                                              page=1, not_before=200, page_read_at=page_read_at)
                self.assertEqual(chart['import_scope'], 'first_page')
                complete = cache.peek('more_hot', 'daily')
                self.assertEqual([row['code'] for row in complete['items']], ['OLD-001'])
                cleared = (complete['error'] == '' and complete['error_code'] == ''
                           and not complete['stale'])
                self.assertEqual(cleared, not expect_error)
                snapshot = cache.first_page('more_hot', 'daily')
                self.assertEqual([row['code'] for row in snapshot['items']], ['NEW-001'])
                self.assertEqual(snapshot['error_code'], '')

    def test_verified_board_keeps_a_newer_round_failure_as_snapshot(self):
        url = discovery.ranking_page_url('more_hot', 'daily', 1)

        def challenge(_):
            raise discovery.SourceError('MissAV 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）',
                                        403, 'challenge')

        rows = [{'rank': 1, 'code': 'NEW-001', 'title': 'New', 'source': 'more_hot'}]
        for page_read_at, scope in ((260.0, 'full'), (120.0, 'first_page')):
            with self.subTest(page_read_at=page_read_at), TemporaryDirectory() as temp:
                now = [100.0]
                cache = discovery.RankingCache(Path(temp) / 'cache.json', challenge,
                                               clock=lambda now=now: now[0], ttl=3600)
                cache.import_items('more_hot', 'daily',
                                   [{'rank': 1, 'code': 'OLD-001', 'title': 'Old'}], url=url, scope='full')
                now[0] = 150
                self.assertEqual(cache.get('more_hot', 'daily', refresh=True)['error_code'], 'challenge')
                now[0] = 300
                chart = cache.import_verified_board('more_hot', 'daily', rows, url=url,
                                                    not_before=200, page_read_at=page_read_at)
                self.assertEqual(chart['import_scope'], scope)
                complete = cache.peek('more_hot', 'daily')
                if scope == 'full':
                    self.assertEqual(complete['error_code'], '')
                    self.assertEqual([row['code'] for row in complete['items']], ['NEW-001'])
                else:
                    # A refresh failed after the browser read: that newer round
                    # failure stays and the verified rows remain available.
                    self.assertEqual(complete['error_code'], 'challenge')
                    self.assertEqual([row['code'] for row in complete['items']], ['OLD-001'])
                    snapshot = cache.first_page('more_hot', 'daily')
                    self.assertEqual([row['code'] for row in snapshot['items']], ['NEW-001'])


class VerificationApiTest(unittest.TestCase):
    def setUp(self):
        self.temp = TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        root = Path(self.temp.name)
        for key in ('DATA_DIR', 'USERS_FILE', 'CONFIG_FILE', 'TASKS_FILE', 'TASKS_DB_FILE',
                    'PRESETS_FILE', 'CUSTOM_CRAWLERS_DIR'):
            value = root if key == 'DATA_DIR' else root / getattr(storage, key).name
            handle = patch.object(storage, key, value)
            handle.start()
            self.addCleanup(handle.stop)
        self.cache = discovery.RankingCache(root / 'rankings-cache.json', self.fetch,
                                            clock=lambda: 10000, ttl=60)
        for key, value in (('rankings', self.cache), ('_cookiecloud_cookies', lambda url: ({}, ''))):
            handle = patch.object(discovery_api, key, value)
            handle.start()
            self.addCleanup(handle.stop)
        self.manager = FakeManager()
        handle = patch.object(discovery_api, 'manual_manager', self.manager)
        handle.start()
        self.addCleanup(handle.stop)
        app = FastAPI()
        app.include_router(discovery_api.router)
        self.client = TestClient(app)
        self.addCleanup(self.client.close)
        storage.upsert_user('admin', 'fixture-only', 'admin')
        storage.upsert_user('operator', 'fixture-only', 'operator')
        self.admin = create_session(storage.find_user('admin'))
        self.operator = create_session(storage.find_user('operator'))
        task_store.catalog_discovery({'id': 'owned', 'progress': {'metadata': {'dvdid': 'ABC-001'}}})

    def fetch(self, _url):
        raise discovery.SourceError('javdb.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）',
                                    403, 'challenge')

    def sign_in(self, token):
        self.client.cookies.set(SESSION_COOKIE, token)

    def wait_state(self, request_id, states, timeout=3):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            data = self.client.get('/api/discovery/rankings/verification/' + request_id).json()
            if data['state'] in states:
                return data
            time.sleep(.01)
        self.fail(f'verification never reached {states}: {data}')

    def test_challenge_reports_a_distinct_entry_without_waiting_for_the_browser(self):
        self.sign_in(self.admin)
        chart = self.client.get('/api/discovery/rankings',
                                params={'source': 'javdb', 'period': 'weekly'})
        self.assertEqual(chart.status_code, 200)
        body = chart.json()
        self.assertEqual(body['error_code'], 'challenge')
        self.assertEqual(body['verification']['host'], 'javdb.com')
        self.assertEqual(body['verification']['url'], discovery.ranking_url('javdb', 'weekly'))
        self.assertNotIn('auto', body['verification'])
        self.assertNotIn('id', body['verification'])
        self.assertEqual(self.manager.starts, 0, 'a plain read never starts the browser')
        self.assertEqual(body['items'], [])

    def confirm(self, chart):
        info = chart['verification']
        self.assertEqual(info['state'], 'pending_confirmation')
        self.assertNotIn('id', info)
        response = self.client.post('/api/discovery/rankings/verification', json={
            'source': info['source'], 'period': info['period'], 'confirmed': True})
        self.assertEqual(response.status_code, 202)
        return response.json()['id']

    def test_requires_explicit_confirmation(self):
        self.sign_in(self.admin)
        for extra in ({}, {'confirmed': False}, {'confirmed': 'true'}, {'confirmed': 1}):
            response = self.client.post('/api/discovery/rankings/verification', json={
                'source': 'javdb', 'period': 'weekly', **extra})
            self.assertEqual(response.status_code, 422)
        self.assertEqual(self.manager.starts, 0)

    def test_confirmed_challenge_starts_patient_browser_with_cookiecloud_cookies(self):
        self.sign_in(self.admin)
        cookies = {'cf_clearance': {'value': 'fixture-clearance', 'domain': '.f101w.com', 'path': '/'}}
        self.manager.payload = {'status': 200, 'url': discovery.ranking_url('javdb', 'weekly'),
                                'response': board(movie('ABC-001', 'Verified', 'first'))}
        with patch.object(discovery_api, '_cookiecloud_cookies', return_value=(cookies, '')):
            response = self.client.get('/api/discovery/rankings',
                                       params={'source': 'javdb', 'period': 'weekly', 'refresh': 'true'})
        self.assertEqual(response.status_code, 200)
        body = response.json()
        self.assertEqual(body['error_code'], 'challenge')
        verification = body['verification']
        self.assertTrue(verification['available'])
        self.assertEqual(self.manager.starts, 0)
        with patch.object(discovery_api, '_cookiecloud_cookies', return_value=(cookies, '')):
            request_id = self.confirm(body)
        self.assertEqual(self.manager.starts, 1)
        self.assertEqual(self.manager.url, discovery.ranking_url('javdb', 'weekly'))
        self.assertEqual(self.manager.cookies, cookies)
        status = self.wait_state(request_id, ('done',))
        self.assertEqual(status['state'], 'done')
        chart = self.client.get('/api/discovery/rankings',
                                params={'source': 'javdb', 'period': 'weekly'}).json()
        self.assertEqual([row['code'] for row in chart['items']], ['ABC-001'])

    def test_auto_refresh_keeps_the_cached_board_and_reuses_one_verification_record(self):
        self.sign_in(self.admin)
        self.cache.import_items(
            'javdb', 'weekly',
            [{'rank': 1, 'code': 'OLD-001', 'title': 'Old', 'source_url': '', 'cover': ''}],
            url=discovery.ranking_url('javdb', 'weekly'), scope='full')
        self.manager.pending = True
        first = self.client.get('/api/discovery/rankings',
                                params={'source': 'javdb', 'period': 'weekly', 'refresh': 'true'}).json()
        self.assertTrue(first['stale'])
        self.assertEqual([row['code'] for row in first['items']], ['OLD-001'])
        request_id = self.confirm(first)
        second = self.client.get('/api/discovery/rankings',
                                 params={'source': 'javdb', 'period': 'weekly', 'refresh': 'true'}).json()
        self.assertEqual(second['verification']['id'], request_id)
        self.assertEqual(self.manager.starts, 1, 'a repeated refresh joins the active browser session')
        self.client.delete('/api/discovery/rankings/verification/' + request_id)

    def test_more_hot_auto_partial_restore_clears_same_round_challenge_error(self):
        self.sign_in(self.admin)
        url = discovery.ranking_page_url('more_hot', 'daily', 1)
        self.cache.import_items(
            'more_hot', 'daily', [{'rank': 1, 'code': 'OLD-001', 'title': 'Old'}],
            url=url, scope='full')
        manager = MissavFakeManager(missav_page(['NEW-001', 'NEW-002']))
        handle = patch.object(discovery_api, 'manual_manager', manager)
        handle.start()
        self.addCleanup(handle.stop)
        first = self.client.get('/api/discovery/rankings',
                                params={'source': 'more_hot', 'period': 'daily', 'refresh': 'true'}).json()
        self.assertEqual(first['error_code'], 'challenge')
        self.assertEqual([row['code'] for row in first['items']], ['OLD-001'])
        status = self.wait_state(self.confirm(first), ('done',))
        self.assertEqual(status['import_scope'], 'first_page')
        self.assertEqual(status['error_code'], 'partial')
        self.assertTrue(status['error'])
        chart = self.client.get('/api/discovery/rankings',
                                params={'source': 'more_hot', 'period': 'daily'}).json()
        self.assertEqual(chart['error_code'], '')
        self.assertFalse(chart['stale'])
        self.assertEqual([row['code'] for row in chart['items']], ['OLD-001'])
        snapshots = self.client.get('/api/discovery/rankings/first-page',
                                    params={'source': 'more_hot', 'period': 'daily'}).json()
        self.assertEqual([row['code'] for row in snapshots['snapshot']['items']], ['NEW-001', 'NEW-002'])

    def test_more_hot_auto_timeout_keeps_old_board_challenge_and_retry_path(self):
        self.sign_in(self.admin)
        url = discovery.ranking_page_url('more_hot', 'daily', 1)
        self.cache.import_items(
            'more_hot', 'daily', [{'rank': 1, 'code': 'OLD-001', 'title': 'Old'}],
            url=url, scope='full')
        self.manager.error = '人工验证等待超时'
        self.manager.error_code = 'timeout'
        first = self.client.get('/api/discovery/rankings',
                                params={'source': 'more_hot', 'period': 'daily', 'refresh': 'true'}).json()
        self.assertEqual(first['error_code'], 'challenge')
        self.assertEqual([row['code'] for row in first['items']], ['OLD-001'])
        request_id = self.confirm(first)
        status = self.wait_state(request_id, ('expired',))
        self.assertEqual(status['error_code'], 'timeout')
        self.assertEqual(status['terminal_reason'], 'timeout')
        chart = self.client.get('/api/discovery/rankings',
                                params={'source': 'more_hot', 'period': 'daily'}).json()
        self.assertEqual(chart['error_code'], 'challenge')
        self.assertEqual([row['code'] for row in chart['items']], ['OLD-001'])
        snapshots = self.client.get('/api/discovery/rankings/first-page',
                                    params={'source': 'more_hot', 'period': 'daily'}).json()
        self.assertIsNone(snapshots['snapshot'])
        self.assertEqual(self.manager.starts, 1, 'a plain read never starts another session')
        self.manager.error = ''
        self.manager.error_code = ''
        self.manager.pending = True
        retry = self.client.get('/api/discovery/rankings',
                                params={'source': 'more_hot', 'period': 'daily', 'refresh': 'true'}).json()
        self.assertEqual(self.manager.starts, 1)
        retry_id = self.confirm(retry)
        self.assertNotEqual(retry_id, request_id)
        self.assertEqual(self.manager.starts, 2)
        self.client.delete('/api/discovery/rankings/verification/' + retry_id)

    def test_operator_refresh_challenge_does_not_start_a_browser(self):
        self.sign_in(self.operator)
        response = self.client.get('/api/discovery/rankings',
                                   params={'source': 'javdb', 'period': 'weekly', 'refresh': 'true'})
        self.assertEqual(response.status_code, 200)
        body = response.json()
        self.assertEqual(body['error_code'], 'challenge')
        self.assertNotIn('auto', body.get('verification', {}))
        self.assertNotIn('id', body.get('verification', {}))
        self.assertEqual(self.manager.scope, '')
        self.assertEqual(self.manager.starts, 0)

    def test_browser_unavailable_only_matters_after_confirmation(self):
        self.sign_in(self.admin)
        with patch.object(self.manager, 'start', side_effect=RuntimeError('browser unavailable')) as start:
            response = self.client.get('/api/discovery/rankings',
                                       params={'source': 'javdb', 'period': 'weekly', 'refresh': 'true'})
            start.assert_not_called()
            self.assertEqual(self.start_weekly().status_code, 409)
            start.assert_called_once()
        self.assertEqual(response.status_code, 200)
        body = response.json()
        self.assertEqual(body['error_code'], 'challenge')
        self.assertTrue(body['verification']['available'])
        self.assertNotIn('auto', body['verification'])
        self.assertNotIn('id', body['verification'])

    def test_operator_cannot_start_read_or_cancel_verification(self):
        self.sign_in(self.operator)
        self.assertEqual(self.client.post('/api/discovery/rankings/verification',
                                          json={'source': 'javdb', 'period': 'weekly', 'confirmed': True}).status_code, 403)
        self.assertEqual(self.client.get('/api/discovery/rankings/verification/anything').status_code, 403)
        self.assertEqual(self.client.delete('/api/discovery/rankings/verification/anything').status_code, 403)

    def test_unsupported_source_cannot_launch_an_arbitrary_browser_page(self):
        self.sign_in(self.admin)
        self.assertEqual(self.client.post('/api/discovery/rankings/verification',
                                          json={'source': 'evil', 'period': 'weekly', 'confirmed': True}).status_code, 422)
        self.assertEqual(self.manager.closed, [])

    def start_weekly(self):
        return self.client.post('/api/discovery/rankings/verification',
                                json={'source': 'javdb', 'period': 'weekly', 'confirmed': True})

    def test_admin_verification_parses_the_same_site_page_and_then_serves_it_from_cache(self):
        self.sign_in(self.admin)
        self.manager.payload = {'status': 200, 'url': discovery.ranking_url('javdb', 'weekly'),
                                'response': board(movie('ABC-001', 'Verified', 'first'))}
        started = self.start_weekly()
        self.assertEqual(started.status_code, 202)
        request_id = started.json()['id']
        self.assertEqual(started.json()['operation_id'], request_id)
        self.assertEqual(started.json()['page'], 1)
        self.assertTrue(started.json()['started_at'])
        self.assertEqual(self.manager.url, discovery.ranking_url('javdb', 'weekly'))
        status = self.wait_state(request_id, ('done',))
        self.assertEqual(status['state'], 'done')
        self.assertEqual(status['operation_id'], request_id)
        self.assertEqual(status['session_id'], 'session-1')
        self.assertEqual(status['import_scope'], 'full')
        self.assertIn(self.manager.scope, self.manager.closed)
        chart = self.client.get('/api/discovery/rankings',
                                params={'source': 'javdb', 'period': 'weekly'}).json()
        self.assertEqual([(row['code'], row['film_id']) for row in chart['items']],
                         [('ABC-001', 'owned')])
        self.assertEqual(chart['operation_id'], request_id)
        self.assertEqual(chart['version'], status['version'])
        self.assertFalse(chart['stale'])
        stored = (Path(self.temp.name) / 'rankings-cache.json').read_text(encoding='utf8')
        self.assertIn('ABC-001', stored)
        self.assertNotIn('challenge', stored.lower())

    def test_verification_cancelled_by_admin_releases_the_scope(self):
        self.sign_in(self.admin)
        self.manager.pending = True
        started = self.start_weekly().json()
        self.client.get('/api/discovery/rankings/verification/' + started['id'])
        reply = self.client.delete('/api/discovery/rankings/verification/' + started['id'])
        self.assertEqual(reply.status_code, 200)
        self.assertEqual(reply.json()['state'], 'cancelled')
        self.assertEqual(self.manager.cancelled, ['session-1'])
        self.assertIn(self.manager.scope, self.manager.closed)

    def test_expired_verification_keeps_the_previous_board_and_reports_the_failure(self):
        self.sign_in(self.admin)
        (Path(self.temp.name) / 'rankings-cache.json').write_text(
            '{"javdb:weekly": {"timestamp": 9000, "items": [{"code": "OLD-001", "rank": 1}],'
            ' "url": "https://javdb.com/rankings/movies?p=weekly", "source": "javdb",'
            ' "period": "weekly", "is_complete": true}}', encoding='utf8')
        self.manager.error = '人工验证请求不存在、已过期或任务不匹配'
        started = self.start_weekly().json()
        status = self.wait_state(started['id'], ('expired', 'failed'))
        self.assertIn(status['state'], ('expired', 'failed'))
        chart = self.client.get('/api/discovery/rankings',
                                params={'source': 'javdb', 'period': 'weekly'}).json()
        self.assertEqual([row['code'] for row in chart['items']], ['OLD-001'])
        self.assertTrue(chart['stale'])

    def test_site_stall_and_desktop_failure_reasons_stay_distinct_and_retry_succeeds(self):
        self.sign_in(self.admin)
        old = ('{"javdb:weekly": {"timestamp": 9000, "items": [{"code": "OLD-001", "rank": 1}],'
               ' "url": "https://javdb.com/rankings/movies?p=weekly", "source": "javdb",'
               ' "period": "weekly", "is_complete": true}}')
        cases = (
            ('stalled', '站点安全验证一直没有可操作控件', 'stalled'),
            ('connection_lost', '无法读取浏览器页面，连接可能已中断', 'connection'),
            ('browser_error', '人工验证浏览器启动或操作失败，请检查容器浏览器环境', 'browser_error'),
        )
        for raw_code, message, expected_code in cases:
            with self.subTest(raw_code):
                (Path(self.temp.name) / 'rankings-cache.json').write_text(old, encoding='utf8')
                self.manager.error = message
                self.manager.error_code = raw_code
                started = self.start_weekly().json()
                status = self.wait_state(started['id'], ('failed',))
                self.assertEqual(status['state'], 'failed')
                self.assertEqual(status['error_code'], expected_code)
                self.assertEqual(status['terminal_reason'], expected_code)
                self.assertTrue(status['error'])
                chart = self.client.get('/api/discovery/rankings',
                                        params={'source': 'javdb', 'period': 'weekly'}).json()
                self.assertEqual([row['code'] for row in chart['items']], ['OLD-001'])
                self.assertTrue(chart['stale'])
        self.manager.error = ''
        self.manager.error_code = ''
        self.manager.payload = {'status': 200, 'url': discovery.ranking_url('javdb', 'weekly'),
                                'response': board(movie('ABC-001', 'Verified', 'first'))}
        retry = self.start_weekly().json()
        status = self.wait_state(retry['id'], ('done',))
        self.assertEqual(status['state'], 'done')
        chart = self.client.get('/api/discovery/rankings',
                                params={'source': 'javdb', 'period': 'weekly'}).json()
        self.assertEqual([row['code'] for row in chart['items']], ['ABC-001'])
        self.assertFalse(chart['stale'])

    def test_continue_wait_updates_verification_expiry_from_session(self):
        self.sign_in(self.admin)
        self.manager.pending = True
        expires = [time.time() + 60]

        def status():
            return [{'id': 'session-ext', 'scope': self.manager.scope, 'host': 'javdb.com',
                     'status': 'waiting', 'phase': 'waiting', 'viewable': True,
                     'needs_interaction': True, 'expires_at': expires[0]}]

        self.manager.status = status
        started = self.start_weekly()
        self.assertEqual(started.status_code, 202)
        request_id = started.json()['id']
        first = self.wait_state(request_id, ('verifying',))
        before = datetime.fromisoformat(first['expires_at']).timestamp()
        expires[0] = time.time() + 400
        updated = None
        deadline = time.monotonic() + 2
        while time.monotonic() < deadline:
            data = self.client.get('/api/discovery/rankings/verification/' + request_id).json()
            if datetime.fromisoformat(data['expires_at']).timestamp() > before + 50:
                updated = data
                break
            time.sleep(.02)
        self.assertIsNotNone(updated)
        self.assertTrue(updated['needs_interaction'])
        self.assertEqual(updated['session_id'], 'session-ext')
        self.client.delete('/api/discovery/rankings/verification/' + request_id)

    def test_opening_session_is_reported_viewable_without_needing_interaction(self):
        self.sign_in(self.admin)
        self.manager.pending = True
        def status():
            return [{'id': 'session-opening', 'scope': self.manager.scope, 'host': 'javdb.com',
                     'status': 'opening', 'phase': 'opening', 'viewable': True,
                     'needs_interaction': False, 'expires_at': time.time() + 300}]
        self.manager.status = status
        started = self.start_weekly().json()
        status = self.wait_state(started['id'], ('verifying',))
        self.assertEqual(status['phase'], 'opening')
        self.assertTrue(status['viewable'])
        self.assertFalse(status['needs_interaction'])
        self.assertEqual(status['session_id'], 'session-opening')
        self.client.delete('/api/discovery/rankings/verification/' + started['id'])

    def test_url_mismatch_from_the_browser_is_rejected_without_writing(self):
        self.sign_in(self.admin)
        self.manager.payload = {'status': 200, 'url': 'https://other.test/rankings/movies?p=weekly',
                                'response': board(movie('ABC-001', 'Wrong site', 'first'))}
        started = self.start_weekly().json()
        status = self.wait_state(started['id'], ('failed',))
        self.assertEqual(status['error_code'], 'page')
        self.assertFalse((Path(self.temp.name) / 'rankings-cache.json').exists())


class PagedFakeManager(FakeManager):
    """Browser jobs return one board page per URL and record each same-scope read."""
    def __init__(self, pages, failure_page=None):
        super().__init__()
        self.pages = pages
        self.failure_page = failure_page
        self.starts = []
        self.jobs = {}

    def start(self, token, url, timeout, cookies, proxy):
        page = 1
        if 'page=' in url:
            page = int(url.rsplit('page=', 1)[1].split('&', 1)[0])
        job_id = f'job-{len(self.jobs) + 1}'
        self.starts.append((page, url, token, dict(cookies or {}), proxy))
        self.jobs[job_id] = page
        return {'job_id': job_id}

    def result(self, token, job_id):
        page = self.jobs[job_id]
        if page == self.failure_page:
            return {'state': 'error', 'error': '后续榜单页面再次要求人工验证，已停止续取'}
        url = discovery.ranking_page_url('javlibrary_top', 'monthly', page)
        return {'state': 'done', 'result': {'status': 200, 'url': url,
                                           'response': self.pages.get(page, javlibrary_page([]))}}


class PagedVerificationTest(unittest.TestCase):
    def setUp(self):
        self.temp = TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        root = Path(self.temp.name)
        for key in ('DATA_DIR', 'USERS_FILE', 'CONFIG_FILE', 'TASKS_FILE', 'TASKS_DB_FILE',
                    'PRESETS_FILE', 'CUSTOM_CRAWLERS_DIR'):
            value = root if key == 'DATA_DIR' else root / getattr(storage, key).name
            handle = patch.object(storage, key, value)
            handle.start()
            self.addCleanup(handle.stop)
        self.fetch_calls = []

        def fetch(url):
            self.fetch_calls.append(url)
            raise discovery.SourceError('www.f101w.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）',
                                        403, 'challenge')

        self.clock = [10000]
        self.cache = discovery.RankingCache(root / 'rankings-cache.json', fetch,
                                            clock=lambda: self.clock[0], ttl=3600)
        for key, value in (('rankings', self.cache), ('_cookiecloud_cookies', lambda url: ({}, ''))):
            handle = patch.object(discovery_api, key, value)
            handle.start()
            self.addCleanup(handle.stop)
        with discovery_api._ranking_verification_lock:
            discovery_api._ranking_verifications.clear()
        self.addCleanup(self._clear)
        app = FastAPI()
        app.include_router(discovery_api.router)
        self.client = TestClient(app)
        self.addCleanup(self.client.close)
        storage.upsert_user('admin', 'fixture-only', 'admin')
        self.admin = create_session(storage.find_user('admin'))
        task_store.catalog_discovery({'id': 'owned', 'progress': {'metadata': {'dvdid': 'NEW-001'}}})

    def _clear(self):
        with discovery_api._ranking_verification_lock:
            for record in discovery_api._ranking_verifications.values():
                record['cancel'].set()
                record['state'] = 'cancelled'
            discovery_api._ranking_verifications.clear()
        time.sleep(.2)

    def seed_old(self):
        self.cache.import_items(
            'javlibrary_top', 'monthly',
            [{'code': 'OLD-001', 'rank': 1, 'title': 'Old', 'source_url': '', 'cover': ''}],
            url=discovery.ranking_page_url('javlibrary_top', 'monthly', 1), scope='full')

    def start(self, manager):
        handle = patch.object(discovery_api, 'manual_manager', manager)
        handle.start()
        self.addCleanup(handle.stop)
        self.client.cookies.set(SESSION_COOKIE, self.admin)
        started = self.client.post('/api/discovery/rankings/verification',
                                   json={'source': 'javlibrary_top', 'period': 'monthly', 'confirmed': True})
        self.assertEqual(started.status_code, 202)
        return started.json()['id']

    def wait_state(self, request_id, states, timeout=3):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            data = self.client.get('/api/discovery/rankings/verification/' + request_id).json()
            if data['state'] in states:
                return data
            time.sleep(.01)
        self.fail(f'verification never reached {states}: {data}')

    def test_paged_verification_continues_in_the_same_browser_and_replaces_the_complete_board(self):
        self.seed_old()
        first = [f'NEW-{index:03d}' for index in range(1, 26)]
        second = [f'NEW-{index:03d}' for index in range(101, 126)]
        manager = PagedFakeManager({1: javlibrary_page(first), 2: javlibrary_page(second)})
        request_id = self.start(manager)
        status = self.wait_state(request_id, ('done', 'failed', 'partial'))
        self.assertEqual(status['state'], 'done')
        self.assertEqual(status['error_code'], '')
        self.assertEqual(status['import_scope'], 'full')
        version = status['version']
        self.assertTrue(version)
        self.assertEqual([item[0] for item in manager.starts], [1, 2, 3])
        self.assertEqual(len({item[2] for item in manager.starts}), 1)
        self.assertIn(manager.scope, manager.closed)
        chart = self.client.get('/api/discovery/rankings',
                                params={'source': 'javlibrary_top', 'period': 'monthly'}).json()
        self.assertEqual(chart['items'][0]['code'], 'NEW-001')
        self.assertEqual(chart['items'][-1]['code'], 'NEW-125')
        self.assertTrue(chart['is_complete'])
        self.assertEqual(chart['import_origin'], 'verification')
        self.assertEqual(chart['import_scope'], 'full')
        self.assertEqual(chart['operation_id'], status['operation_id'])
        self.assertEqual(chart['version'], version)
        snapshots = self.client.get('/api/discovery/rankings/first-page',
                                    params={'source': 'javlibrary_top', 'period': 'monthly'}).json()
        self.assertIsNone(snapshots['snapshot'])
        self.assertEqual(len(snapshots['complete']['items']), 50)
        self.assertEqual(self.fetch_calls, [])

    def test_incomplete_continuation_keeps_old_complete_and_serves_the_new_snapshot_without_a_second_request(self):
        self.seed_old()
        first = [f'NEW-{index:03d}' for index in range(1, 26)]
        manager = PagedFakeManager({1: javlibrary_page(first)}, failure_page=2)
        request_id = self.start(manager)
        status = self.wait_state(request_id, ('done', 'failed'))
        self.assertEqual(status['state'], 'done')
        self.assertEqual(status['error_code'], 'partial')
        self.assertEqual(status['import_scope'], 'first_page')
        self.assertIn(manager.scope, manager.closed)
        snapshots = self.client.get('/api/discovery/rankings/first-page',
                                    params={'source': 'javlibrary_top', 'period': 'monthly'}).json()
        self.assertEqual(snapshots['snapshot']['items'][0]['code'], 'NEW-001')
        self.assertFalse(snapshots['snapshot']['is_complete'])
        self.assertEqual(snapshots['complete']['items'][0]['code'], 'OLD-001')
        chart = self.client.get('/api/discovery/rankings',
                                params={'source': 'javlibrary_top', 'period': 'monthly'}).json()
        self.assertEqual(chart['items'][0]['code'], 'OLD-001')
        self.assertEqual(self.fetch_calls, [])
        stored = (Path(self.temp.name) / 'rankings-cache.json').read_text(encoding='utf8')
        self.assertIn('OLD-001', stored)
        self.assertIn('NEW-001', stored)

    def test_verified_import_rejects_other_paths_wrong_pages_and_invalid_rows(self):
        with TemporaryDirectory() as temp:
            cache = discovery.RankingCache(Path(temp) / 'cache.json', lambda _: '', clock=lambda: 10000, ttl=60)
            content = board(movie('ABC-001', 'First', 'first'))
            for url in ('https://javdb.com/other?p=weekly',
                        'https://javdb.com/rankings/movies?p=monthly'):
                with self.assertRaises(discovery.SourceError):
                    cache.import_verified('javdb', 'weekly', content, url=url, page=1)
            with self.assertRaises(discovery.SourceError):
                cache.import_verified('javdb', 'weekly', content,
                                      url='https://javdb.com/rankings/movies?p=weekly', page=2)
            with self.assertRaises(discovery.SourceError):
                cache.import_verified('javlibrary_top', 'monthly', javlibrary_page([]),
                                      url=discovery.ranking_page_url('javlibrary_top', 'monthly', 1), page=1)
            with self.assertRaises(discovery.SourceError):
                cache.import_verified('javlibrary_top', 'monthly', javlibrary_page(['BAD']),
                                      url=discovery.ranking_page_url('javlibrary_top', 'monthly', 1), page=1)
            with self.assertRaises(discovery.SourceError):
                cache.import_verified_board(
                    'javlibrary_top', 'monthly',
                    [{'code': 'X', 'source': 'javdb', 'rank': 1}],
                    url=discovery.ranking_page_url('javlibrary_top', 'monthly', 1))


if __name__ == '__main__':
    unittest.main()
