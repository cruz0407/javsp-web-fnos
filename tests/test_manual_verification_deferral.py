"""JavLibrary manual verification is deferred until other scrape sources fail.

The tests drive the real ``parallel_crawler`` dispatcher and the real
``flaresolverr.manual_solve`` poller against an in-process loopback endpoint.
Only neutral mock identifiers and synthetic HTML are used.
"""
from __future__ import annotations

import ast
import json
import logging
import os
import sys
import threading
import time
import unittest
from datetime import timedelta
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from importlib import import_module
from pathlib import Path
from types import SimpleNamespace
from typing import Any
from unittest.mock import patch

import requests

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))
flaresolverr = import_module('javsp.flaresolverr')
exceptions = import_module('javsp.web.exceptions')


class FakeMovieInfo:
    def __init__(self, movie):
        if isinstance(movie, str):
            self.dvdid, self.cid = movie, None
        else:
            self.dvdid = movie.dvdid
            self.cid = getattr(movie, 'cid', None)
        self.title = None
        self.url = None
        self.genre = []


class ManualEndpoint:
    """Loopback stand-in for the Web manual-browser endpoints."""

    def __init__(self):
        self.lock = threading.Lock()
        self.fetches = []
        self.polls = 0
        self.hold = False
        self.error = ''
        self.release = threading.Event()
        self.fetch_event = threading.Event()
        self.other_failed = threading.Event()
        outer = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, format, *args):
                pass

            def _reply(self, payload):
                body = json.dumps(payload).encode('utf-8')
                self.send_response(200)
                self.send_header('Content-Type', 'application/json')
                self.send_header('Content-Length', str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def do_POST(self):
                if self.path != '/api/manual-browser/internal/fetch':
                    self.send_response(404)
                    self.end_headers()
                    return
                size = int(self.headers.get('Content-Length') or 0)
                payload = json.loads(self.rfile.read(size) or b'{}')
                with outer.lock:
                    outer.fetches.append({
                        'url': str(payload.get('url') or ''),
                        'after_failure': outer.other_failed.is_set(),
                    })
                    job = f'job-{len(outer.fetches)}'
                    outer.fetch_event.set()
                self._reply({'job_id': job})

            def do_GET(self):
                if not self.path.startswith('/api/manual-browser/internal/result/'):
                    self.send_response(404)
                    self.end_headers()
                    return
                with outer.lock:
                    outer.polls += 1
                    url = outer.fetches[-1]['url'] if outer.fetches else ''
                    error = outer.error
                    hold = outer.hold
                if hold and not outer.release.is_set():
                    self._reply({'state': 'pending'})
                    return
                if error:
                    self._reply({'state': 'error', 'error': error})
                    return
                self._reply({'state': 'done', 'result': {
                    'status': 200, 'url': url,
                    'response': '<html><title>Mock film</title></html>',
                }})

        self.server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    @property
    def url(self):
        return f'http://127.0.0.1:{self.server.server_port}/api/manual-browser/internal/fetch'

    def close(self):
        self.release.set()
        self.server.shutdown()
        self.server.server_close()
        self.thread.join(timeout=2)


class DeferralTests(unittest.TestCase):
    def setUp(self):
        self.endpoint = ManualEndpoint()
        self.addCleanup(self.endpoint.close)
        self.enterContext(patch.dict(os.environ, {
            'JAVSP_PROGRESS': '1',
            'JAVSP_MANUAL_BROWSER_URL': self.endpoint.url,
            'JAVSP_MANUAL_BROWSER_TOKEN': 'mock-token',
            'JAVSP_WEB_SKIP_SOURCES': '[]',
            'JAVSP_WEB_SKIP_REASONS': '{}',
            'JAVSP_WEB_SKIP_FILE': '',
        }))
        self.enterContext(patch.object(flaresolverr, 'deadline_sleep',
                                       lambda seconds: time.sleep(min(float(seconds), .01))))

    def load_crawler(self, parsers, *, selection=None, retry=1, timeout=5.0,
                     manual_timeout=5, manual_enabled=True, modules=None):
        events = []
        selection = selection or {'normal': list(parsers)}
        network = SimpleNamespace(
            retry=retry, timeout=timedelta(seconds=timeout),
            flaresolverr_enabled=False, manual_browser_enabled=manual_enabled,
            manual_browser_timeout=manual_timeout,
        )
        config = SimpleNamespace(crawler=SimpleNamespace(selection=selection), network=network)
        loaded = {f'javsp.web.{name}': SimpleNamespace(parse_data=parser)
                  for name, parser in parsers.items()}
        if modules is None:
            self.enterContext(patch.dict(sys.modules, loaded))
        else:
            modules.update(loaded)
        namespace: dict[str, Any] = {
            'Movie': object, 'MovieInfo': FakeMovieInfo, 'List': list, 'threading': threading,
            'time': time, 'sys': sys, 'requests': requests, 'tqdm': type('UnusedTqdm', (), {}),
            'logger': logging.getLogger('manual-deferral-test'), 'logging': logging,
            'Cfg': lambda: config,
            'progress_event': lambda stage, **fields: events.append({'stage': stage, **fields}),
            'progress_enabled': lambda: False,
            'fallback_media_type_id': lambda: 'normal',
            'is_cid_media_type': lambda value: value == 'cid',
        }
        namespace.update({name: getattr(exceptions, name) for name in exceptions.__all__})
        tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        function = next(node for node in tree.body
                        if isinstance(node, ast.FunctionDef) and node.name == 'parallel_crawler')
        # Only the checked-in dispatcher is loaded; importing the entire CLI starts application setup.
        exec(compile(ast.Module(body=[function], type_ignores=[]), 'parallel_crawler', 'exec'), namespace)  # noqa: S102
        return namespace['parallel_crawler'], events

    def network(self):
        return SimpleNamespace(manual_browser_enabled=True, manual_browser_timeout=5,
                               flaresolverr_proxy='')

    def movie(self, code='ABC-123'):
        return SimpleNamespace(dvdid=code, cid=None, data_src='normal')

    def manual_parser(self, code='ABC-123', entered=None):
        def parse(info):
            if entered is not None:
                entered.set()
            response = flaresolverr.manual_solve(
                f'https://www.javlibrary.com/cn/mock/{code}', self.network(), {})
            info.title = f'manual {code}'
            info.url = response.url
        return parse

    def crawler_events(self, events, source='javlibfix'):
        return [event for event in events
                if event.get('stage') == 'crawler' and event.get('name') == f'javsp.web.{source}']

    def test_other_source_success_never_creates_manual_verification_or_blocks(self):
        entered = threading.Event()
        other_started = threading.Event()
        release = threading.Event()
        self.addCleanup(release.set)

        def other(info):
            other_started.set()
            release.wait(5)
            info.title = 'other success'

        crawl, events = self.load_crawler(
            {'javlibfix': self.manual_parser(entered=entered), 'other': other})
        result = {}
        worker = threading.Thread(target=lambda: result.update(crawl(self.movie())))
        worker.start()
        self.assertTrue(other_started.wait(2))
        self.assertFalse(entered.wait(.15))
        self.assertEqual(self.endpoint.fetches, [], 'manual verification must stay deferred')
        self.assertTrue(worker.is_alive(), 'JavLibrary must wait for the other source decision')
        release.set()
        worker.join(3)
        self.assertFalse(worker.is_alive())
        self.assertEqual(list(result), ['other'])
        self.assertEqual(result['other'].title, 'other success')
        self.assertEqual(self.endpoint.fetches, [], 'no browser session may be requested')
        statuses = [(event.get('status'), event.get('reason', ''))
                    for event in self.crawler_events(events)]
        self.assertIn(('skipped', '其他来源已成功，跳过 JavLibrary 兜底'), statuses)

    def test_late_successful_source_after_a_failure_skips_manual_verification(self):
        entered = threading.Event()
        release = threading.Event()
        self.addCleanup(release.set)

        def early_failure(info):
            raise exceptions.WebsiteError('mock source failure')

        def late_success(info):
            release.wait(5)
            info.title = 'late success'

        crawl, events = self.load_crawler({
            'javlibfix': self.manual_parser(entered=entered),
            'early': early_failure,
            'late': late_success,
        })
        result = {}
        worker = threading.Thread(target=lambda: result.update(crawl(self.movie())))
        worker.start()
        self.assertFalse(entered.wait(.15))
        self.assertEqual(self.endpoint.fetches, [])
        release.set()
        worker.join(3)
        self.assertFalse(worker.is_alive())
        self.assertEqual(list(result), ['late'])
        self.assertEqual(result['late'].title, 'late success')
        self.assertEqual(self.endpoint.fetches, [])

    def test_all_sources_failing_allows_delayed_manual_verification(self):
        entered = threading.Event()
        release = threading.Event()
        self.addCleanup(release.set)

        def other_failure(info):
            release.wait(5)
            self.endpoint.other_failed.set()
            raise exceptions.WebsiteError('mock source failure')

        crawl, events = self.load_crawler({
            'javlibfix': self.manual_parser(entered=entered),
            'other': other_failure,
        })
        result = {}
        worker = threading.Thread(target=lambda: result.update(crawl(self.movie())))
        worker.start()
        self.assertFalse(entered.wait(.15))
        self.assertEqual(self.endpoint.fetches, [], 'manual verification must wait for all sources')
        release.set()
        worker.join(3)
        self.assertFalse(worker.is_alive())
        self.assertEqual(list(result), ['javlibfix'])
        self.assertEqual(result['javlibfix'].title, 'manual ABC-123')
        self.assertEqual(len(self.endpoint.fetches), 1)
        self.assertTrue(self.endpoint.fetches[0]['after_failure'],
                        'manual verification must start only after the other source failed')

    def test_all_sources_failing_keeps_manual_reason_and_retry_triggers_it_again(self):
        def other_failure(info):
            raise exceptions.WebsiteError('mock source failure')

        self.endpoint.error = '人工验证等待超时'
        crawl, events = self.load_crawler({
            'javlibfix': self.manual_parser(),
            'other': other_failure,
        })
        first = crawl(self.movie())
        self.assertEqual(first, {})
        self.assertEqual(len(self.endpoint.fetches), 1)
        failed = [event for event in self.crawler_events(events)
                  if event.get('status') == 'failed']
        self.assertEqual([event.get('reason') for event in failed], ['人工验证等待超时'])

        self.endpoint.error = ''
        second = crawl(self.movie())
        self.assertEqual(list(second), ['javlibfix'])
        self.assertEqual(second['javlibfix'].title, 'manual ABC-123')
        self.assertEqual(len(self.endpoint.fetches), 2,
                         'a retried scrape must request manual verification again')

    def test_single_javlibrary_source_requests_manual_verification_without_waiting(self):
        self.endpoint.hold = True
        entered = threading.Event()
        crawl, _ = self.load_crawler(
            {'javlibfix': self.manual_parser(entered=entered)},
            selection={'normal': ['javlibfix']})
        result = {}
        worker = threading.Thread(target=lambda: result.update(crawl(self.movie())))
        worker.start()
        self.assertTrue(entered.wait(2))
        self.assertTrue(self.endpoint.fetch_event.wait(2),
                        'single-source scrape must create its manual request immediately')
        self.assertTrue(worker.is_alive(), 'single-source scrape waits for the manual result')
        self.assertEqual(result, {})
        self.endpoint.release.set()
        worker.join(3)
        self.assertFalse(worker.is_alive())
        self.assertEqual(list(result), ['javlibfix'])
        self.assertEqual(result['javlibfix'].title, 'manual ABC-123')
        self.assertEqual(len(self.endpoint.fetches), 1)

    def test_no_javlibrary_parser_runs_after_success_even_for_old_presets(self):
        calls = []

        def javlib(info):
            calls.append('started')
            info.title = 'javlib plain result'

        def other(info):
            info.title = 'other plain result'

        for name in ('javlibfix', 'javlib'):
            crawl, events = self.load_crawler({name: javlib, 'other': other})
            result = crawl(self.movie())
            self.assertEqual(list(result), ['other'])
            self.assertEqual([e['status'] for e in self.crawler_events(events, name)], ['skipped'])
        self.assertEqual(calls, [])
        self.assertEqual(self.endpoint.fetches, [])

    def test_repeated_movies_in_one_task_use_independent_deferral_gates(self):
        first_seen = {}

        def other(info):
            if info.dvdid == 'OLD-001':
                info.title = 'first success'
            else:
                raise exceptions.WebsiteError('mock source failure')

        def javlib(info):
            response = flaresolverr.manual_solve(
                f'https://www.javlibrary.com/cn/mock/{info.dvdid}', self.network(), {})
            first_seen[info.dvdid] = response.url
            info.title = f'manual {info.dvdid}'

        crawl, _ = self.load_crawler({'javlibfix': javlib, 'other': other})
        first = crawl(self.movie('OLD-001'))
        self.assertEqual(list(first), ['other'])
        self.assertEqual(self.endpoint.fetches, [])

        second = crawl(self.movie('OLD-002'))
        self.assertEqual(list(second), ['javlibfix'])
        self.assertEqual(second['javlibfix'].title, 'manual OLD-002')
        self.assertEqual(len(self.endpoint.fetches), 1)

    def test_concurrent_rounds_do_not_cross_gates_or_results(self):
        entered_a = threading.Event()
        modules = {}

        def javlib(info):
            if info.dvdid == 'ABC-100':
                entered_a.set()
            response = flaresolverr.manual_solve(
                f'https://www.javlibrary.com/cn/mock/{info.dvdid}', self.network(), {})
            info.title = f'manual {info.dvdid}'
            info.url = response.url

        def other_a(info):
            entered_a.wait(.1)
            info.title = 'round A success'

        def other_b(info):
            raise exceptions.WebsiteError('mock source failure')

        crawl_a, events_a = self.load_crawler(
            {'javlibfix': javlib, 'other_a': other_a},
            selection={'normal': ['javlibfix', 'other_a']}, modules=modules)
        crawl_b, events_b = self.load_crawler(
            {'javlibfix': javlib, 'other_b': other_b},
            selection={'normal': ['javlibfix', 'other_b']}, modules=modules)
        self.enterContext(patch.dict(sys.modules, modules))
        results_a, results_b = {}, {}
        thread_a = threading.Thread(target=lambda: results_a.update(crawl_a(self.movie('ABC-100'))))
        thread_b = threading.Thread(target=lambda: results_b.update(crawl_b(self.movie('ABC-200'))))
        thread_a.start()
        thread_b.start()
        thread_a.join(3)
        thread_b.join(3)
        self.assertFalse(thread_a.is_alive())
        self.assertFalse(thread_b.is_alive())
        self.assertEqual(list(results_a), ['other_a'])
        self.assertEqual(results_a['other_a'].title, 'round A success')
        self.assertEqual(list(results_b), ['javlibfix'])
        self.assertEqual(results_b['javlibfix'].title, 'manual ABC-200')
        self.assertEqual(len(self.endpoint.fetches), 1)
        self.assertTrue(self.endpoint.fetches[0]['url'].endswith('/ABC-200'))
        self.assertIn('skipped', [event.get('status') for event in self.crawler_events(events_a)])
        self.assertIn('success', [event.get('status') for event in self.crawler_events(events_b)])

    def test_round_end_while_waiting_never_creates_a_late_manual_session(self):
        release = threading.Event()
        self.addCleanup(release.set)

        def other(info):
            release.wait(5)
            info.title = 'too late'

        with patch.object(flaresolverr, 'manual_budget', lambda network, base: base):
            crawl, events = self.load_crawler({
                'javlibfix': self.manual_parser(),
                'other': other,
            }, timeout=.3, manual_timeout=30)
            started = time.monotonic()
            result = crawl(self.movie())
            self.assertLess(time.monotonic() - started, 1.5)
        self.assertEqual(result, {})
        self.assertEqual(self.endpoint.fetches, [])
        release.set()
        time.sleep(.2)
        self.assertEqual(self.endpoint.fetches, [],
                         'a late worker must not create a manual session after the round ended')
        statuses = [event.get('status') for event in self.crawler_events(events)]
        self.assertNotIn('success', statuses)
        self.assertIn('timeout', statuses)
        skipped = [event.get('reason', '') for event in self.crawler_events(events)
                   if event.get('status') == 'skipped']
        self.assertTrue(all('抓取时间已用完' in reason for reason in skipped))

    def test_skipped_and_unavailable_sources_do_not_block_last_source(self):
        def ordinary(info):
            raise AssertionError('health-skipped source must not run')

        def library(info):
            info.title = 'fallback'

        crawl, events = self.load_crawler({'javlibfix': library, 'ordinary': ordinary},
            selection={'normal': ['javlibfix', 'missing', 'ordinary']})
        with patch.dict(os.environ, JAVSP_WEB_SKIP_SOURCES='["ordinary"]'):
            self.assertEqual(list(crawl(self.movie())), ['javlibfix'])
        self.assertEqual([e['status'] for e in self.crawler_events(events, 'ordinary')], ['skipped'])

    def test_real_javlibfix_uses_snapshot_then_task_window_only_after_failure(self):
        base = import_module('javsp.web.base')
        javlibfix = import_module('javsp.web.javlibfix')
        network = self.network()
        network.flaresolverr_enabled = True
        network.proxy_free = {}
        cfg = SimpleNamespace(network=network)
        challenge = requests.Response()
        challenge.status_code = 403
        challenge.headers['cf-mitigated'] = 'challenge'
        challenge._content = b'fixture'

        def other(info):
            self.endpoint.other_failed.set()
            raise exceptions.WebsiteError('fixture')

        def library(info):
            response, _ = javlibfix.get_page('https://library.example.test/mock')
            info.title = 'fixture'
            info.url = response.url

        crawl, _ = self.load_crawler({'javlibfix': library, 'other': other})
        with patch.object(base, 'Cfg', return_value=cfg), patch.object(javlibfix, 'Cfg', return_value=cfg), \
                patch.object(javlibfix.request, 'timeout', 1), \
                patch.object(javlibfix, 'base_url', 'https://library.example.test'), \
                patch.object(base, 'bounded_request', return_value=challenge) as direct, \
                patch.object(flaresolverr, 'solve') as solver, patch.dict(os.environ, JAVSP_COOKIECLOUD_FILE=''):
            result = crawl(self.movie())
            self.assertEqual(list(result), ['javlibfix'])
            self.assertEqual(len(self.endpoint.fetches), 1)
            self.assertTrue(self.endpoint.fetches[0]['after_failure'])
            self.endpoint.error = '人工验证已取消'
            self.assertEqual(crawl(self.movie()), {})
            self.assertEqual(len(self.endpoint.fetches), 2)
            self.assertEqual(direct.call_count, 2)
            solver.assert_not_called()

    def test_task_scope_cancellation_removes_waiting_manual_session_and_jobs(self):
        BrowserManager = import_module('javsp_web.browser_manager').BrowserManager

        class ChallengeDriver:
            def __init__(self):
                self.current_url = 'https://www.javlibrary.com/'
                self.page_source = '<html><title>Just a moment...</title>cloudflare</html>'
                self.closed = False

            def get(self, url):
                self.current_url = url

            def quit(self):
                self.closed = True

        drivers = []

        def factory(proxy):
            driver = ChallengeDriver()
            drivers.append(driver)
            return driver

        manager = BrowserManager(driver_factory=factory, desktop_lock=threading.Lock())
        self.addCleanup(manager.shutdown)
        env = manager.register_scope('scrape-179', 30)
        token = env['JAVSP_MANUAL_BROWSER_TOKEN']
        job = manager.start(token, 'https://www.javlibrary.com/', 30, {}, '')
        deadline = time.monotonic() + 2
        while time.monotonic() < deadline:
            if any(row['status'] == 'waiting' for row in manager.status()):
                break
            time.sleep(.01)
        waiting = next(row for row in manager.status() if row['status'] == 'waiting')
        self.assertTrue(manager.browser_active(waiting['id']))
        manager.close_scope('scrape-179')
        self.assertFalse(manager.browser_active(waiting['id']))
        self.assertEqual(manager.jobs, {})
        self.assertEqual(manager.scopes, {})
        self.assertTrue(drivers[0].closed)
        with self.assertRaises(ValueError):
            manager.result(token, job['job_id'])
        self.assertFalse(any(row.get('status') == 'waiting' for row in manager.status()))


if __name__ == '__main__':
    unittest.main()
