"""Discovery normal-access priority, stale challenge entries and verification races."""
import json
import threading
import time
import unittest
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest.mock import patch

from fastapi import FastAPI
from fastapi.testclient import TestClient

from javsp_web import discovery, discovery_api, storage, task_store
from javsp_web.auth import SESSION_COOKIE, create_session


def movie(code, title, key):
    return (f'<div class="item"><a class="box" href="/v/{key}" title="{title}"><div class="cover">'
            f'<img src="https://c0.jdbstatic.com/covers/{key}.jpg"></div>'
            f'<div class="video-title"><strong>{code}</strong></div></a></div>')


def board(*items):
    return ('<html><head><title>Daily censored movies ranking</title></head>'
            '<body><h3 class="main-title">Rankings</h3><div class="movie-list">'
            + ''.join(items) + '</div></body></html>')


# Cloudflare's JS detection runs on normal pages too: it injects a script and a
# hidden iframe but is not a challenge document.
RESIDUAL_SCRIPT = ('<script>(function(){var u="/cdn-cgi/challenge-platform/scripts/jsd/main.js";'
                   'var a=document.createElement("script");a.src=u;'
                   'document.getElementsByTagName("head")[0].appendChild(a)})();</script>')


def normal_page(*items):
    return board(*items).replace('<body>', '<body>' + RESIDUAL_SCRIPT)


def challenge_page():
    return ('<html><head><title>Just a moment...</title></head><body>'
            '<div id="challenge-stage"></div>'
            '<script>window._cf_chl_opt={cvId:"x"}</script></body></html>')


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


class RankingCachePriorityTest(unittest.TestCase):
    def test_residual_challenge_script_on_a_normal_ranking_is_not_a_challenge(self):
        content = normal_page(movie('ABC-001', 'First', 'first'))
        self.assertFalse(discovery.is_challenge_page(content))
        with patch.object(discovery, '_cookiecloud_cookies', return_value=({}, '')), \
                patch.object(discovery.requests, 'get',
                             return_value=html_response(content)):
            text = discovery.fetch_html('https://javdb.com/rankings/movies?p=daily')
        rows = discovery.parse_javdb(text, ranked=True)
        self.assertEqual([row['code'] for row in rows], ['ABC-001'])

    def test_real_challenge_document_is_still_reported_as_a_challenge(self):
        with patch.object(discovery, '_cookiecloud_cookies', return_value=({}, '')), \
                patch.object(discovery.requests, 'get',
                             return_value=html_response(challenge_page())):
            with self.assertRaises(discovery.SourceError) as context:
                discovery.fetch_html('https://javdb.com/rankings/movies?p=daily')
        self.assertEqual(context.exception.code, 'challenge')

    def test_empty_body_is_reported_separately_from_a_challenge(self):
        with patch.object(discovery, '_cookiecloud_cookies', return_value=({}, '')), \
                patch.object(discovery.requests, 'get', return_value=html_response('   ')):
            with self.assertRaises(discovery.SourceError) as context:
                discovery.fetch_html('https://javdb.com/rankings/movies?p=daily')
        self.assertEqual(context.exception.code, 'empty')
        self.assertNotIn('人机验证', str(context.exception))

    def test_an_inflight_normal_failure_does_not_overwrite_a_newer_verified_board(self):
        with TemporaryDirectory() as temp:
            entered = threading.Event()
            release = threading.Event()

            def blocked(_):
                entered.set()
                release.wait(5)
                raise discovery.SourceError('javdb.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）',
                                            403, 'challenge')

            cache = discovery.RankingCache(Path(temp) / 'cache.json', blocked,
                                           clock=lambda: 10000, ttl=60)
            cache.import_items('javdb', 'daily',
                               [{'code': 'OLD-001', 'rank': 1, 'title': 'Old', 'source_url': '', 'cover': ''}],
                               url=discovery.ranking_page_url('javdb', 'daily'), scope='full')
            result = []
            worker = threading.Thread(target=lambda: result.append(cache.get('javdb', 'daily', refresh=True)))
            worker.start()
            self.assertTrue(entered.wait(2))
            cache.import_verified('javdb', 'daily', normal_page(movie('NEW-001', 'New', 'new')),
                                  url=discovery.ranking_page_url('javdb', 'daily'), page=1)
            release.set()
            worker.join(3)
            self.assertFalse(worker.is_alive())
            self.assertEqual([row['code'] for row in result[0]['items']], ['NEW-001'])
            self.assertFalse(result[0]['stale'])
            stored = json.loads((Path(temp) / 'cache.json').read_text(encoding='utf8'))
            self.assertEqual([row['code'] for row in stored['javdb:daily']['items']], ['NEW-001'])
            self.assertEqual(stored['javdb:daily'].get('error'), '')
            self.assertEqual(stored['javdb:daily'].get('import_origin'), 'verification')

    def test_a_stale_challenge_entry_retries_normal_http_before_serving_it(self):
        with TemporaryDirectory() as temp:
            clock = [1000]
            cache = discovery.RankingCache(Path(temp) / 'cache.json',
                                           lambda _: normal_page(movie('OLD-001', 'Old', 'old')),
                                           clock=lambda: clock[0], ttl=3600)

            def challenge(_):
                raise discovery.SourceError('javdb.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）',
                                            403, 'challenge')

            first = cache.get('javdb', 'daily')
            cache.fetch = challenge
            stale = cache.get('javdb', 'daily', refresh=True)
            self.assertTrue(stale['stale'])
            self.assertEqual(stale['items'], first['items'])

            # The failure throttle is over; a normal request must win again
            # instead of serving the stored challenge for the whole TTL.
            clock[0] += 61
            cache.fetch = lambda _: normal_page(movie('NEW-001', 'New', 'new'))
            recovered = cache.get('javdb', 'daily')
            self.assertFalse(recovered['stale'])
            self.assertEqual([row['code'] for row in recovered['items']], ['NEW-001'])


class FakeManager:
    def __init__(self):
        self.scope = ''
        self.token = ''
        self.starts = 0
        self.closed = []
        self.cancelled = []
        self.payload = None
        self.error = ''
        self.release = threading.Event()
        self.hold = False
        self.start_delay = 0
        self.lock = threading.Lock()
        self.session_id = 'session-1'

    def register_scope(self, scope, timeout=180):
        self.scope = scope
        self.token = 'worker-token'
        return {'JAVSP_MANUAL_BROWSER_TOKEN': self.token}

    def start(self, token, url, timeout, cookies, proxy):
        with self.lock:
            self.starts += 1
        if self.start_delay:
            time.sleep(self.start_delay)
        return {'job_id': f'job-{self.starts}'}

    def status(self):
        return [{'id': self.session_id, 'scope': self.scope, 'host': 'javdb.com',
                 'status': 'waiting', 'expires_at': time.time() + 300}]

    def result(self, token, job_id):
        if self.error:
            raise ValueError(self.error)
        if (self.payload is None or self.hold) and not self.release.is_set():
            return {'state': 'pending'}
        if self.error:
            raise ValueError(self.error)
        return {'state': 'done', 'result': self.payload}

    def cancel(self, session_id):
        self.cancelled.append(session_id)
        self.release.set()
        return True

    def close_scope(self, scope):
        self.closed.append(scope)


class VerificationPriorityTest(unittest.TestCase):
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
        self.clock = [10000]
        self.pages = {}
        self.cache = discovery.RankingCache(root / 'rankings-cache.json', self.fetch,
                                            clock=lambda: self.clock[0], ttl=60)
        for key, value in (('rankings', self.cache), ('_cookiecloud_cookies', lambda url: ({}, ''))):
            handle = patch.object(discovery_api, key, value)
            handle.start()
            self.addCleanup(handle.stop)
        self.manager = FakeManager()
        for key, value in (('manual_manager', self.manager),):
            handle = patch.object(discovery_api, key, value)
            handle.start()
            self.addCleanup(handle.stop)
        with discovery_api._ranking_verification_lock:
            discovery_api._ranking_verifications.clear()
        self.addCleanup(self._clear_verifications)
        app = FastAPI()
        app.include_router(discovery_api.router)
        self.client = TestClient(app)
        self.addCleanup(self.client.close)
        storage.upsert_user('admin', 'fixture-only', 'admin')
        self.admin = create_session(storage.find_user('admin'))
        task_store.catalog_discovery({'id': 'owned', 'progress': {'metadata': {'dvdid': 'ABC-001'}}})

    def _clear_verifications(self):
        with discovery_api._ranking_verification_lock:
            for record in discovery_api._ranking_verifications.values():
                record['cancel'].set()
                record['state'] = 'cancelled'
            discovery_api._ranking_verifications.clear()
        time.sleep(.2)

    def fetch(self, _url):
        page = self.pages.get('page')
        if isinstance(page, Exception):
            raise page
        if page is None:
            raise discovery.SourceError('javdb.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）',
                                        403, 'challenge')
        return page

    def sign_in(self):
        self.client.cookies.set(SESSION_COOKIE, self.admin)

    def start(self):
        self.sign_in()
        return self.client.post('/api/discovery/rankings/verification',
                                json={'source': 'javdb', 'period': 'daily', 'confirmed': True})

    def wait_state(self, request_id, states, timeout=4):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            data = self.client.get('/api/discovery/rankings/verification/' + request_id).json()
            if data['state'] in states:
                return data
            time.sleep(.01)
        self.fail(f'verification never reached {states}: {data}')

    def test_a_normal_page_shows_no_verification_entry(self):
        self.sign_in()
        self.pages['page'] = normal_page(movie('ABC-001', 'First', 'first'))
        chart = self.client.get('/api/discovery/rankings',
                                params={'source': 'javdb', 'period': 'daily'}).json()
        self.assertNotIn('verification', chart)
        self.assertFalse(chart['stale'])
        self.assertEqual([row['code'] for row in chart['items']], ['ABC-001'])

    def test_login_empty_timeout_permission_and_cancel_keep_distinct_codes(self):
        cases = (('站点要求登录后继续', 'login', 'failed'),
                 ('浏览器返回空页面', 'empty', 'failed'),
                 ('人工验证等待超时', 'timeout', 'expired'),
                 ('站点返回订阅或权限页面', 'permission', 'failed'),
                 ('人工验证已取消', 'cancelled', 'cancelled'))
        for message, code, state in cases:
            with self.subTest(message):
                self.manager.error = message
                self.manager.payload = None
                started = self.start().json()
                status = self.wait_state(started['id'], ('failed', 'expired', 'cancelled'))
                self.assertEqual(status['state'], state)
                self.assertEqual(status['error_code'], code)

    def test_an_unexpected_restore_failure_never_leaves_the_verification_waiting(self):
        self.manager.payload = {'status': 200, 'url': discovery.ranking_url('javdb', 'daily'),
                                'response': normal_page(movie('ABC-001', 'First', 'first'))}
        with patch.object(discovery_api.rankings, 'import_verified',
                          side_effect=RuntimeError('disk full')):
            started = self.start().json()
            status = self.wait_state(started['id'], ('failed', 'expired', 'cancelled'))
        self.assertEqual(status['state'], 'failed')
        self.assertEqual(status['error_code'], 'verify_failed')

    def test_a_late_verified_page_does_not_overwrite_a_newer_normal_fetch(self):
        self.manager.payload = {'status': 200, 'url': discovery.ranking_url('javdb', 'daily'),
                                'response': normal_page(movie('OLD-001', 'Old', 'old'))}
        self.manager.hold = True
        started = self.start().json()
        self.clock[0] += 5
        self.pages['page'] = normal_page(movie('NEW-001', 'New', 'new'))
        # A read that bypasses the API (for example a background refresh) wins
        # before the browser job returns its older page.
        self.assertEqual([row['code'] for row in self.cache.get('javdb', 'daily')['items']],
                         ['NEW-001'])

        self.manager.release.set()
        status = self.wait_state(started['id'], ('done',))
        self.assertEqual(status['state'], 'done')
        chart = self.client.get('/api/discovery/rankings',
                                params={'source': 'javdb', 'period': 'daily'}).json()
        self.assertEqual([row['code'] for row in chart['items']], ['NEW-001'])

    def test_a_cancelled_verification_never_writes_the_page_that_arrives_later(self):
        self.manager.payload = {'status': 200, 'url': discovery.ranking_url('javdb', 'daily'),
                                'response': normal_page(movie('ABC-001', 'First', 'first'))}
        self.manager.hold = True
        started = self.start().json()
        reply = self.client.delete('/api/discovery/rankings/verification/' + started['id'])
        self.assertEqual(reply.json()['state'], 'cancelled')
        self.manager.release.set()
        time.sleep(.6)
        chart = self.client.get('/api/discovery/rankings',
                                params={'source': 'javdb', 'period': 'daily'}).json()
        self.assertEqual(chart['error_code'], 'challenge')
        self.assertEqual(chart['items'], [])

    def test_concurrent_starts_open_only_one_browser_for_the_same_source_and_period(self):
        self.manager.start_delay = .3
        body = discovery_api.RankingVerificationBody(source='javdb', period='daily', confirmed=True)

        def launch():
            return discovery_api.start_ranking_verification(body)

        with ThreadPoolExecutor(max_workers=2) as pool:
            replies = [future.result(timeout=4) for future in (pool.submit(launch), pool.submit(launch))]
        self.assertEqual(self.manager.starts, 1)
        self.assertEqual({reply['id'] for reply in replies}, {replies[0]['id']})

    def test_cancel_while_starting_closes_unpublished_scope(self):
        started, release = threading.Event(), threading.Event()
        start = self.manager.start

        def delayed(*args):
            started.set()
            release.wait(4)
            return start(*args)

        body = discovery_api.RankingVerificationBody(source='javdb', period='daily', confirmed=True)
        with patch.object(self.manager, 'start', delayed), ThreadPoolExecutor(max_workers=1) as pool:
            future = pool.submit(discovery_api.start_ranking_verification, body)
            self.assertTrue(started.wait(3))
            joined = discovery_api.start_ranking_verification(body)
            discovery_api.cancel_ranking_verification(joined['id'])
            release.set()
            self.assertEqual(future.result(timeout=4)['state'], 'cancelled')
        self.assertEqual(self.manager.closed, [self.manager.scope])

    def test_a_normal_success_closes_the_waiting_verification(self):
        started = self.start().json()
        self.pages['page'] = normal_page(movie('ABC-001', 'First', 'first'))
        self.clock[0] += 5
        chart = self.client.get('/api/discovery/rankings',
                                params={'source': 'javdb', 'period': 'daily'}).json()
        self.assertFalse(chart['stale'])
        status = self.wait_state(started['id'], ('done', 'cancelled', 'expired', 'failed'))
        self.assertEqual(status['state'], 'done')
        self.assertIn(self.manager.scope, self.manager.closed)

    def test_the_verified_page_is_imported_once_and_served_from_cache(self):
        self.manager.payload = {'status': 200, 'url': discovery.ranking_url('javdb', 'daily'),
                                'response': normal_page(movie('ABC-001', 'First', 'first'))}
        with patch.object(discovery_api.rankings, 'import_verified',
                          wraps=self.cache.import_verified) as imported:
            started = self.start().json()
            status = self.wait_state(started['id'], ('done',))
            self.assertEqual(status['state'], 'done')
            time.sleep(.5)
            self.assertEqual(imported.call_count, 1)
        chart = self.client.get('/api/discovery/rankings',
                                params={'source': 'javdb', 'period': 'daily'}).json()
        self.assertEqual([(row['code'], row['film_id']) for row in chart['items']],
                         [('ABC-001', 'owned')])
        self.assertFalse(chart['stale'])


if __name__ == '__main__':
    unittest.main()