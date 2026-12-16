"""B1: session phases, exclusive desktop ownership, reuse window and terminal records."""
import asyncio
import json
import threading
import time
import unittest
from unittest.mock import patch

from javsp_web import browser_manager

CHALLENGE = '<html><title>Just a moment...</title><body>cloudflare</body></html>'
NORMAL = '<html><title>Film</title><body>Film metadata</body></html>'
PUBLIC_FIELDS = {
    'id', 'scope', 'host', 'status', 'expires_at', 'phase', 'viewable',
    'needs_interaction', 'stage_started_at', 'phase_deadline', 'total_deadline',
    'terminal_reason', 'terminal_at',
}


class Driver:
    def __init__(self, page=NORMAL, cookies=None, refresh=0):
        self.current_url = 'about:blank'
        self.page_source = page
        self.cookies = []
        self.gets = []
        self.refreshes = 0
        self.closed = False
        self._refresh = refresh
        self.seed_cookies = cookies
        self.quit_gate = None

    def get(self, url):
        self.gets.append(url)
        self.current_url = url

    def add_cookie(self, cookie):
        self.cookies.append(cookie)

    def refresh(self):
        self.refreshes += 1
        self.current_url = self.current_url

    def quit(self):
        self.closed = True
        if self.quit_gate is not None:
            self.quit_gate.set()


class BrowserSessionTests(unittest.TestCase):
    def setUp(self):
        self.drivers = []
        self.desktop_lock = threading.Lock()
        self.manager = browser_manager.BrowserManager(
            driver_factory=self._factory, desktop_lock=self.desktop_lock)
        self.addCleanup(self.manager.shutdown)
        self.token = self.manager.register_scope('session-test')['JAVSP_MANUAL_BROWSER_TOKEN']

    def _factory(self, proxy):
        driver = Driver()
        self.drivers.append(driver)
        return driver

    def _active(self):
        return [item for item in self.manager.status() if item['phase'] not in ('ended', 'failed')]

    def _wait(self, predicate, timeout=3):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            value = predicate()
            if value:
                return value
            time.sleep(.01)
        self.fail('condition not reached')

    def _fetch_error(self, token, url, timeout: float = 2.0):
        errors = []
        def run():
            try:
                self.manager.fetch(token, url, timeout, {}, '')
            except ValueError as exc:
                errors.append(str(exc))
        worker = threading.Thread(target=run, daemon=True)
        worker.start()
        return worker, errors

    def test_slow_opening_exposes_owned_viewer_and_other_source_is_queued(self):
        gate = threading.Event()
        entered = threading.Event()
        first = Driver(page=CHALLENGE)
        first.quit_gate = gate
        def slow_get(url):
            entered.set()
            gate.wait(5)
            Driver.get(first, url)
        first.get = slow_get
        other = Driver()
        drivers = [first, other]
        def factory(proxy):
            driver = drivers.pop(0)
            self.drivers.append(driver)
            return driver
        self.manager.driver_factory = factory
        second_token = self.manager.register_scope('other-source')['JAVSP_MANUAL_BROWSER_TOKEN']
        first_errors = []
        first_worker = threading.Thread(
            target=lambda: self._quiet(self.token, 'https://site.test/', first_errors), daemon=True)
        first_worker.start()
        self.assertTrue(entered.wait(2))
        opening = self._active()
        self.assertEqual(len(opening), 1)
        opening = opening[0]
        self.assertEqual(set(opening), PUBLIC_FIELDS)
        self.assertEqual(opening['phase'], 'opening')
        self.assertEqual(opening['status'], 'opening')
        self.assertTrue(opening['viewable'], 'the browser window can be watched while loading')
        self.assertFalse(opening['needs_interaction'], 'slow loading never auto-prompts for input')
        self.assertTrue(self.manager.browser_active(opening['id']))
        self.assertEqual(opening['terminal_reason'], '')
        self.assertEqual(opening['terminal_at'], 0.0)
        self.assertLessEqual(opening['stage_started_at'], opening['phase_deadline'])
        self.assertLessEqual(opening['phase_deadline'], opening['total_deadline'])

        second_errors = []
        second_worker = threading.Thread(target=lambda: self._quiet(
            second_token, 'https://other.test/', second_errors), daemon=True)
        second_worker.start()
        self._wait(lambda: len(self._active()) == 2)
        queued = next(item for item in self._active() if item['scope'] == 'other-source')
        self.assertEqual(queued['phase'], 'queued')
        self.assertEqual(queued['status'], 'queued')
        self.assertFalse(queued['viewable'])
        self.assertFalse(queued['needs_interaction'])
        self.assertFalse(self.manager.browser_active(queued['id']))

        self.manager.cancel(opening['id'])
        gate.set()
        first_worker.join(3)
        second_worker.join(3)
        self.assertFalse(first_worker.is_alive())
        self.assertFalse(second_worker.is_alive())
        self.assertEqual(second_errors, [])
        self.assertTrue(first.closed)
        self.assertFalse(other.closed)
        terminal = next(item for item in self.manager.status() if item['id'] == opening['id'])
        self.assertEqual(terminal['phase'], 'ended')
        self.assertEqual(terminal['terminal_reason'], 'cancelled')
        self.assertFalse(terminal['viewable'])
        # The successful second session keeps its same-site context until the
        # caller closes the scope; then the shared desktop is released at once.
        self.manager.close_scope('other-source')
        self.assertTrue(other.closed)
        self.assertTrue(self.desktop_lock.acquire(blocking=False))
        self.desktop_lock.release()

    def _quiet(self, token, url, errors):
        try:
            self.manager.fetch(token, url, 3, {}, '')
        except ValueError as exc:
            errors.append(str(exc))

    def test_slow_driver_start_is_starting_and_never_viewable(self):
        gate = threading.Event()
        entered = threading.Event()
        def factory(proxy):
            entered.set()
            gate.wait(3)
            driver = Driver(page=CHALLENGE)
            self.drivers.append(driver)
            return driver
        self.manager.driver_factory = factory
        worker, errors = self._fetch_error(self.token, 'https://site.test/', 3)
        self.assertTrue(entered.wait(2))
        active = self._active()
        self.assertEqual(len(active), 1)
        self.assertEqual(active[0]['phase'], 'starting')
        self.assertEqual(active[0]['status'], 'opening')
        self.assertFalse(active[0]['viewable'])
        self.assertFalse(active[0]['needs_interaction'])
        self.assertFalse(self.manager.browser_active(active[0]['id']))
        gate.set()
        self._wait(lambda: next(
            (item for item in self._active() if item['phase'] == 'waiting'), None))
        self.manager.cancel(self._active()[0]['id'])
        worker.join(3)
        self.assertFalse(worker.is_alive())
        self.assertTrue(errors)

    def test_reused_browser_is_never_queued_and_keeps_same_site_context(self):
        gate = threading.Event()
        entered = threading.Event()
        class SecondBlock(Driver):
            def get(self, url):
                self.gets.append(url)
                if len(self.gets) == 2:
                    entered.set()
                    gate.wait(3)
                self.current_url = url
        driver = SecondBlock()
        self.manager.driver_factory = lambda proxy: driver
        first = self.manager.fetch(self.token, 'https://site.test/search', 2, {'session': 'acct'}, '')
        self.assertIn('Film metadata', first['response'])
        self.assertEqual(len(driver.cookies), 1)
        self.assertEqual(driver.refreshes, 0)
        second_result = []
        def second_fetch():
            try:
                second_result.append(self.manager.fetch(
                    self.token, 'https://site.test/detail', 2, {'session': 'acct'}, ''))
            except ValueError as exc:
                second_result.append(str(exc))
        worker = threading.Thread(target=second_fetch, daemon=True)
        worker.start()
        self.assertTrue(entered.wait(2))
        active = self._active()
        self.assertEqual(len(active), 1)
        self.assertNotEqual(active[0]['phase'], 'queued')
        self.assertEqual(active[0]['phase'], 'opening')
        self.assertTrue(active[0]['viewable'])
        self.assertTrue(self.manager.browser_active(active[0]['id']))
        self.assertEqual(len(driver.cookies), 1)
        self.assertEqual(driver.refreshes, 0)
        gate.set()
        worker.join(3)
        self.assertFalse(worker.is_alive())
        self.assertIn('Film metadata', second_result[0]['response'])
        self.assertEqual(len(driver.gets), 2)

    def test_progressing_challenge_never_prompts_the_operator(self):
        class ProgressDriver(Driver):
            def __init__(self):
                super().__init__(page=CHALLENGE)
                self.normal_at = time.monotonic() + 1.0
                self.started = time.monotonic()

            @property
            def page_source(self):
                return NORMAL if time.monotonic() >= self.normal_at else CHALLENGE

            @page_source.setter
            def page_source(self, value):
                pass

            def execute_script(self, script, *args):
                if 'performance' not in script:
                    return False
                # UC/Cloudflare auto-solving keeps the rendered signature moving.
                return {'ready': 'complete', 'title': 'Just a moment...',
                        'text': 'Performing security verification',
                        'resources': 3 + int((time.monotonic() - self.started) * 20),
                        'interactive': False, 'controls': []}

        self.manager.driver_factory = lambda proxy: ProgressDriver()
        phases, needs, results = [], [], []

        def fetch():
            results.append(self.manager.fetch(self.token, 'https://site.test/', 4, {}, ''))

        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', 5):
            worker = threading.Thread(target=fetch, daemon=True)
            worker.start()
            deadline = time.monotonic() + 4
            while worker.is_alive() and time.monotonic() < deadline:
                phases.extend(item['phase'] for item in self._active())
                needs.extend(item['needs_interaction'] for item in self._active())
                time.sleep(.02)
            worker.join(4)
        self.assertFalse(worker.is_alive())
        self.assertIn('Film metadata', results[0]['response'])
        self.assertNotIn('waiting', phases)
        self.assertFalse(any(needs), 'auto-solving never sets needs_interaction')

    def test_stuck_challenge_enters_manual_waiting_without_visible_controls(self):
        class ChallengeDriver(Driver):
            def execute_script(self, script, *args):
                return {'ready': 'complete', 'title': 'Just a moment...',
                        'text': 'Performing security verification', 'resources': 3,
                        'interactive': False, 'controls': []}

        driver = ChallengeDriver(page=CHALLENGE)
        self.manager.driver_factory = lambda proxy: driver
        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', .15):
            worker, errors = self._fetch_error(self.token, 'https://site.test/', 4)
            session = self._wait(lambda: next(
                (item for item in self._active() if item['phase'] == 'waiting'), None))
            self.assertTrue(session['needs_interaction'])
            self.assertTrue(session['viewable'])
            self.assertTrue(self.manager.browser_active(session['id']))
            self.manager.cancel(session['id'])
            worker.join(3)
        self.assertFalse(worker.is_alive())
        self.assertTrue(errors)

    def test_quick_auto_challenge_never_enters_manual_waiting(self):
        class QuickDriver(Driver):
            def __init__(self):
                super().__init__(page=CHALLENGE)
                self.normal_at = time.monotonic() + .15

            @property
            def page_source(self):
                return NORMAL if time.monotonic() >= self.normal_at else CHALLENGE

            @page_source.setter
            def page_source(self, value):
                pass

            def execute_script(self, script, *args):
                if 'performance' not in script:
                    return False
                return {'ready': 'complete', 'title': 'Just a moment...',
                        'text': 'Performing security verification', 'resources': 3,
                        'interactive': False, 'controls': []}

        self.manager.driver_factory = lambda proxy: QuickDriver()
        phases, results = [], []

        def fetch():
            results.append(self.manager.fetch(self.token, 'https://site.test/', 3, {}, ''))

        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', 5):
            worker = threading.Thread(target=fetch, daemon=True)
            worker.start()
            deadline = time.monotonic() + 3
            while worker.is_alive() and time.monotonic() < deadline:
                phases.extend(item['phase'] for item in self._active())
                time.sleep(.02)
            worker.join(3)
        self.assertFalse(worker.is_alive())
        self.assertIn('Film metadata', results[0]['response'])
        self.assertNotIn('waiting', phases)

    def test_exhausted_challenge_budget_enters_manual_waiting_then_times_out(self):
        class ProgressDriver(Driver):
            def __init__(self):
                super().__init__(page=CHALLENGE)
                self.started = time.monotonic()

            def execute_script(self, script, *args):
                if 'performance' not in script:
                    return False
                return {'ready': 'complete', 'title': 'Just a moment...',
                        'text': 'Performing security verification',
                        'resources': 3 + int((time.monotonic() - self.started) * 20),
                        'interactive': False, 'controls': []}

        self.manager.driver_factory = lambda proxy: ProgressDriver()
        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', 5), \
             patch.object(browser_manager, 'MANUAL_FALLBACK_SECONDS', .6), \
             patch.object(browser_manager, 'MANUAL_FALLBACK_MIN_BUDGET', 0.0):
            worker, errors = self._fetch_error(self.token, 'https://site.test/', .4)
            session = self._wait(lambda: next(
                (item for item in self._active() if item['phase'] == 'waiting'), None))
            self.assertTrue(session['needs_interaction'])
            self.assertTrue(session['viewable'])
            worker.join(8)
        self.assertFalse(worker.is_alive())
        self.assertTrue(errors and '超时' in errors[0])
        terminal = next(item for item in self.manager.status() if item['id'] == session['id'])
        self.assertEqual(terminal['terminal_reason'], 'timeout')

    def test_prompted_challenge_timeout_is_not_extended_by_auto_fallback(self):
        class InteractiveDriver(Driver):
            def execute_script(self, script, *args):
                if 'performance' not in script:
                    return False
                return {'ready': 'complete', 'title': 'Just a moment...',
                        'text': 'Performing security verification',
                        'resources': 3, 'interactive': True, 'controls': ['button']}

        self.manager.driver_factory = lambda proxy: InteractiveDriver(page=CHALLENGE)
        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', 5), \
             patch.object(browser_manager, 'MANUAL_FALLBACK_SECONDS', 1.2), \
             patch.object(browser_manager, 'MANUAL_FALLBACK_MIN_BUDGET', 0.0):
            started = time.monotonic()
            worker, errors = self._fetch_error(self.token, 'https://site.test/', .4)
            session = self._wait(lambda: next(
                (item for item in self._active() if item['phase'] == 'waiting'), None))
            self.assertTrue(session['needs_interaction'])
            worker.join(3)
            elapsed = time.monotonic() - started
        self.assertFalse(worker.is_alive())
        self.assertTrue(errors and '超时' in errors[0])
        self.assertLess(elapsed, 1.0,
                        'a wait already shown to the operator must time out, not get an extra 120s fallback')
        terminal = next(item for item in self.manager.status() if item['id'] == session['id'])
        self.assertEqual(terminal['phase'], 'failed')
        self.assertEqual(terminal['terminal_reason'], 'timeout')

    def test_stalled_wait_timeout_is_not_extended_by_auto_fallback(self):
        class StuckDriver(Driver):
            def execute_script(self, script, *args):
                if 'performance' not in script:
                    return False
                return {'ready': 'complete', 'title': 'Just a moment...',
                        'text': 'Performing security verification',
                        'resources': 3, 'interactive': False, 'controls': []}

        self.manager.driver_factory = lambda proxy: StuckDriver(page=CHALLENGE)
        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', .1), \
             patch.object(browser_manager, 'MANUAL_FALLBACK_SECONDS', 1.2), \
             patch.object(browser_manager, 'MANUAL_FALLBACK_MIN_BUDGET', 0.0):
            started = time.monotonic()
            worker, errors = self._fetch_error(self.token, 'https://site.test/', .4)
            session = self._wait(lambda: next(
                (item for item in self._active() if item['phase'] == 'waiting'), None))
            self.assertTrue(session['needs_interaction'])
            worker.join(3)
            elapsed = time.monotonic() - started
        self.assertFalse(worker.is_alive())
        self.assertTrue(errors and '超时' in errors[0])
        self.assertLess(elapsed, 1.0,
                        'a stalled wait already shown to the operator keeps its deadline')
        terminal = next(item for item in self.manager.status() if item['id'] == session['id'])
        self.assertEqual(terminal['phase'], 'failed')
        self.assertEqual(terminal['terminal_reason'], 'timeout')

    def test_refresh_restarts_progress_window_and_recovers(self):
        class RefreshDriver(Driver):
            def __init__(self):
                super().__init__(page=CHALLENGE)
                self.normal_at = None

            @property
            def page_source(self):
                return NORMAL if self.normal_at and time.monotonic() >= self.normal_at else CHALLENGE

            @page_source.setter
            def page_source(self, value):
                pass

            def execute_script(self, script, *args):
                if 'performance' not in script:
                    return False
                return {'ready': 'complete', 'title': 'Just a moment...',
                        'text': 'Performing security verification', 'resources': 3,
                        'interactive': False, 'controls': []}

            def refresh(self):
                super().refresh()
                self.normal_at = time.monotonic() + .65

        driver = RefreshDriver()
        self.manager.driver_factory = lambda proxy: driver
        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', 1.0):
            job = self.manager.start(self.token, 'https://site.test/', 4, {}, '')['job_id']
            opening = self._wait(lambda: next(
                (item for item in self._active() if item['phase'] == 'opening'), None))
            time.sleep(.4)
            refreshed = self.manager.refresh(opening['id'])
            self.assertEqual(refreshed['id'], opening['id'])
            self._wait(lambda: self.manager.result(self.token, job)['state'] == 'done', timeout=4)
        state = self.manager.result(self.token, job)
        self.assertEqual(state['state'], 'done')
        self.assertEqual(driver.refreshes, 1)
        self.assertIn('Film metadata', state['result']['response'])

    def test_continue_wait_extends_deadline_and_restarts_progress_window(self):
        class ExtendDriver(Driver):
            def __init__(self):
                super().__init__(page=CHALLENGE)
                self.normal_at = None

            @property
            def page_source(self):
                return NORMAL if self.normal_at and time.monotonic() >= self.normal_at else CHALLENGE

            @page_source.setter
            def page_source(self, value):
                pass

            def execute_script(self, script, *args):
                if 'performance' not in script:
                    return False
                return {'ready': 'complete', 'title': 'Just a moment...',
                        'text': 'Performing security verification', 'resources': 3,
                        'interactive': False, 'controls': []}

        driver = ExtendDriver()
        self.manager.driver_factory = lambda proxy: driver
        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', .7):
            job = self.manager.start(self.token, 'https://site.test/', .8, {}, '')['job_id']
            opening = self._wait(lambda: next(
                (item for item in self._active() if item['phase'] == 'opening'), None))
            before_expires = opening['expires_at']
            before_total = opening['total_deadline']
            time.sleep(.3)
            driver.normal_at = time.monotonic() + .6
            extended = self.manager.extend(opening['id'])
            self.assertAlmostEqual(extended['expires_at'] - before_expires, 120.0, delta=.01)
            self.assertAlmostEqual(extended['total_deadline'] - before_total, 120.0, delta=.01)
            self._wait(lambda: self.manager.result(self.token, job)['state'] == 'done', timeout=4)
        state = self.manager.result(self.token, job)
        self.assertEqual(state['state'], 'done')
        self.assertIn('Film metadata', state['result']['response'])

    def test_continue_wait_is_bounded_per_session(self):
        class ChallengeDriver(Driver):
            def execute_script(self, script, *args):
                return {'ready': 'complete', 'title': 'Just a moment...',
                        'text': 'Performing security verification', 'resources': 3,
                        'interactive': False, 'controls': []}

        self.manager.driver_factory = lambda proxy: ChallengeDriver(page=CHALLENGE)
        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', 5):
            job = self.manager.start(self.token, 'https://site.test/', 30, {}, '')['job_id']
            opening = self._wait(lambda: next(
                (item for item in self._active() if item['phase'] == 'opening'), None))
            start = opening['expires_at']
            first = self.manager.extend(opening['id'])
            second = self.manager.extend(opening['id'])
            self.assertAlmostEqual(first['expires_at'] - start, 120.0, delta=.01)
            self.assertAlmostEqual(second['expires_at'] - start, 240.0, delta=.01)
            with self.assertRaisesRegex(ValueError, '最长|上限'):
                self.manager.extend(opening['id'])
            self.assertIsNone(self.manager.refresh('missing-session'))
            self.assertIsNone(self.manager.extend('missing-session'))
            self.manager.cancel(opening['id'])
            self._wait(lambda: self.manager.result(self.token, job)['state'] == 'error')
        self.assertEqual(self.manager.result(self.token, job)['error_code'], 'cancelled')

    def test_stuck_challenge_enters_manual_waiting_while_real_failures_keep_codes(self):
        class NonInteractiveDriver(Driver):
            def __init__(self):
                super().__init__(page=CHALLENGE)
                self.normal = False

            @property
            def page_source(self):
                return NORMAL if self.normal else CHALLENGE

            @page_source.setter
            def page_source(self, value):
                pass

            def execute_script(self, script, *args):
                if 'performance' not in script:
                    return False
                return {'ready': 'complete', 'title': 'Just a moment...',
                        'text': 'Performing security verification challenge',
                        'resources': 3, 'interactive': False, 'controls': []}

        gate = threading.Event()
        entered = threading.Event()
        driver = NonInteractiveDriver()
        def slow_get(url):
            entered.set()
            gate.wait(3)
            driver.current_url = url
        driver.get = slow_get
        self.manager.driver_factory = lambda proxy: driver
        job = self.manager.start(self.token, 'https://site.test/rankings', 5, {}, '')['job_id']
        self.assertTrue(entered.wait(2))
        opening = self._active()[0]
        self.assertEqual(opening['phase'], 'opening')
        self.assertTrue(opening['viewable'])
        self.assertTrue(self.manager.browser_active(opening['id']))
        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', .1):
            gate.set()
            waiting = self._wait(lambda: next(
                (item for item in self._active() if item['phase'] == 'waiting'), None))
            self.assertTrue(waiting['needs_interaction'])
            self.assertEqual(self.manager.result(self.token, job)['state'], 'pending')
            driver.normal = True
            self.manager.refresh(waiting['id'])
            self._wait(lambda: self.manager.result(self.token, job)['state'] == 'done')
        done = self.manager.result(self.token, job)
        self.assertIn('Film metadata', done['result']['response'])
        terminal = next(item for item in self.manager.status() if item['id'] == opening['id'])
        self.assertEqual(terminal['phase'], 'ended')
        self.assertEqual(terminal['terminal_reason'], 'completed')
        self.assertFalse(terminal['viewable'])

        class BrokenRead(NonInteractiveDriver):
            @property
            def page_source(self):
                raise RuntimeError('no such window')
            @page_source.setter
            def page_source(self, value):
                pass

        desktop_token = self.manager.register_scope('desktop-failure')['JAVSP_MANUAL_BROWSER_TOKEN']
        self.manager.driver_factory = lambda proxy: BrokenRead()
        with patch.object(browser_manager, 'READ_FAILURE_GRACE', .1):
            job2 = self.manager.start(desktop_token, 'https://site.test/rankings', 5, {}, '')['job_id']
            self._wait(lambda: self.manager.result(desktop_token, job2)['state'] == 'error')
        failed = self.manager.result(desktop_token, job2)
        self.assertEqual(failed.get('error_code'), 'connection_lost')
        self.assertIn('连接', failed.get('error', ''))

        start_token = self.manager.register_scope('start-failure')['JAVSP_MANUAL_BROWSER_TOKEN']
        self.manager.driver_factory = lambda proxy: (_ for _ in ()).throw(
            ValueError('人工验证需要容器的 Chromium/noVNC 远程浏览器环境'))
        job3 = self.manager.start(start_token, 'https://site.test/rankings', 5, {}, '')['job_id']
        self._wait(lambda: self.manager.result(start_token, job3)['state'] == 'error')
        self.assertEqual(self.manager.result(start_token, job3).get('error_code'), 'browser_start')

    def test_success_refunds_attempt_but_failed_attempts_are_capped(self):
        with patch.object(self.manager, 'fetch', return_value={'status': 200, 'url': 'https://site.test/', 'response': 'ok'}):
            for _ in range(3):
                job = self.manager.start(self.token, 'https://site.test/', 30, {}, '')['job_id']
                self._wait(lambda: self.manager.result(self.token, job)['state'] == 'done')
        other = self.manager.register_scope('failing')['JAVSP_MANUAL_BROWSER_TOKEN']
        with patch.object(self.manager, 'fetch', side_effect=ValueError('站点失败')):
            jobs = [self.manager.start(other, 'https://site.test/', 30, {}, '')['job_id'] for _ in range(2)]
            for job in jobs:
                self._wait(lambda: self.manager.result(other, job)['state'] == 'error')
            with self.assertRaisesRegex(ValueError, '次数已用完'):
                self.manager.start(other, 'https://site.test/', 30, {}, '')

    def test_cross_scope_and_cross_host_never_reuse_context(self):
        other = self.manager.register_scope('other-user')['JAVSP_MANUAL_BROWSER_TOKEN']
        self.manager.fetch(self.token, 'https://site.test/a', 2, {'session': 'account-a'}, '')
        self.manager.fetch(other, 'https://site.test/a', 2, {'session': 'account-b'}, '')
        self.assertEqual(len(self.drivers), 2)
        self.assertTrue(self.drivers[0].closed)
        self.manager.fetch(other, 'https://second.test/', 2, {'session': 'account-b'}, '')
        self.assertEqual(len(self.drivers), 3)
        self.assertTrue(self.drivers[1].closed)

    def test_terminal_record_is_redacted_short_lived_and_bounded(self):
        result = self.manager.fetch(
            self.token, 'https://site.test/private?ticket=URLSECRET', 2,
            {'session': 'COOKIESECRET'}, '')
        self.assertNotIn('cookies', result)
        self.assertNotIn('COOKIESECRET', json.dumps(result))
        terminal = next(item for item in self.manager.status() if item['scope'] == 'session-test')
        self.assertEqual(set(terminal), PUBLIC_FIELDS)
        self.assertEqual(terminal['phase'], 'ended')
        self.assertEqual(terminal['terminal_reason'], 'completed')
        self.assertGreater(terminal['terminal_at'], 0)
        self.assertFalse(terminal['viewable'])
        self.assertFalse(terminal['needs_interaction'])
        encoded = json.dumps(terminal)
        for secret in (self.token, 'URLSECRET', 'COOKIESECRET', 'Film metadata'):
            self.assertNotIn(secret, encoded)
        with self.manager.lock:
            self.manager.terminals[terminal['id']]['terminal_at'] = time.time() - 61
        self.assertEqual(self.manager.status(), [])

        with patch.object(browser_manager, 'TERMINAL_LIMIT', 2):
            self.manager.close_scope('session-test')
            for index in range(3):
                scope = f'bounded-{index}'
                token = self.manager.register_scope(scope)['JAVSP_MANUAL_BROWSER_TOKEN']
                self.manager.fetch(token, 'https://site.test/', 2, {}, '')
            with self.manager.lock:
                self.assertLessEqual(len(self.manager.terminals), 2)

    def test_cancel_timeout_and_close_scope_release_desktop_and_keep_reason(self):
        self.manager.driver_factory = lambda proxy: self._challenge_driver()
        worker, errors = self._fetch_error(self.token, 'https://site.test/', 3)
        session = self._wait(lambda: next((item for item in self._active() if item['phase'] == 'waiting'), None))
        self.assertTrue(self.manager.browser_active(session['id']))
        with patch('javsp_web.vnc_proxy.hub.revoke') as revoke:
            self.assertTrue(self.manager.cancel(session['id']))
            revoke.assert_called_with(session['id'])
        self.assertFalse(self.manager.browser_active(session['id']))
        terminal = next(item for item in self.manager.status() if item['id'] == session['id'])
        self.assertEqual(terminal['phase'], 'ended')
        self.assertEqual(terminal['terminal_reason'], 'cancelled')
        worker.join(3)
        self.assertFalse(worker.is_alive())
        self.assertTrue(errors)
        self.assertTrue(self.drivers[0].closed)
        self.assertTrue(self.desktop_lock.acquire(blocking=False))
        self.desktop_lock.release()

        timed = self.manager.register_scope('timeout-scope')['JAVSP_MANUAL_BROWSER_TOKEN']
        with self.assertRaisesRegex(ValueError, '超时'):
            self.manager.fetch(timed, 'https://site.test/', .05, {}, '')
        terminal = next(item for item in self.manager.status() if item['scope'] == 'timeout-scope')
        self.assertEqual(terminal['phase'], 'failed')
        self.assertEqual(terminal['terminal_reason'], 'timeout')
        self.assertTrue(self.desktop_lock.acquire(blocking=False))
        self.desktop_lock.release()

        closed = self.manager.register_scope('close-scope')['JAVSP_MANUAL_BROWSER_TOKEN']
        worker, errors = self._fetch_error(closed, 'https://site.test/', 3)
        session = self._wait(lambda: next((item for item in self._active() if item['scope'] == 'close-scope'), None))
        self.manager.close_scope('close-scope')
        worker.join(3)
        self.assertFalse(worker.is_alive())
        terminal = next(item for item in self.manager.status() if item['id'] == session['id'])
        self.assertEqual(terminal['phase'], 'ended')
        self.assertEqual(terminal['terminal_reason'], 'scope_closed')
        with self.assertRaisesRegex(ValueError, '任务|令牌'):
            self.manager.fetch(closed, 'https://site.test/', 2, {}, '')
        self.assertTrue(self.desktop_lock.acquire(blocking=False))
        self.desktop_lock.release()

    def test_idle_reuse_window_releases_desktop_promptly(self):
        with patch.object(browser_manager, 'IDLE_REUSE_SECONDS', .1):
            self.manager.fetch(self.token, 'https://site.test/', 2, {}, '')
        self.assertFalse(self.drivers[0].closed)
        self._wait(lambda: self.drivers[0].closed, timeout=2)
        self.assertTrue(self.desktop_lock.acquire(blocking=False))
        self.desktop_lock.release()

    def test_other_source_evicts_idle_driver_without_waiting_for_reuse_ttl(self):
        self.manager.fetch(self.token, 'https://site.test/', 2, {}, '')
        other = self.manager.register_scope('second-source')['JAVSP_MANUAL_BROWSER_TOKEN']
        worker = threading.Thread(
            target=lambda: self.manager.fetch(other, 'https://other.test/', 2, {}, ''), daemon=True)
        started = time.monotonic()
        worker.start()
        worker.join(1.5)
        self.assertFalse(worker.is_alive())
        self.assertLess(time.monotonic() - started, 1.5)
        self.assertTrue(self.drivers[0].closed)
        self.assertEqual(len(self.drivers), 2)

    def test_owner_switch_revokes_previous_viewer_and_new_session_becomes_viewable(self):
        self.manager.driver_factory = lambda proxy: self._challenge_driver()
        first_token = self.token
        worker, errors = self._fetch_error(first_token, 'https://site.test/', 3)
        first = self._wait(lambda: next((item for item in self._active() if item['phase'] == 'waiting'), None))
        second_token = self.manager.register_scope('second-waiting')['JAVSP_MANUAL_BROWSER_TOKEN']
        second_worker, second_errors = self._fetch_error(second_token, 'https://site.test/', 3)
        second = self._wait(lambda: next((item for item in self._active() if item['scope'] == 'second-waiting'), None))
        self.assertTrue(self.manager.browser_active(first['id']))
        self.assertFalse(self.manager.browser_active(second['id']))
        self.assertFalse(second['viewable'])
        with patch('javsp_web.vnc_proxy.hub.revoke') as revoke:
            self.manager.cancel(first['id'])
            revoke.assert_called_once_with(first['id'])
        worker.join(3)
        current = self._wait(lambda: next(
            (item for item in self._active()
             if item['scope'] == 'second-waiting' and item['phase'] == 'waiting'), None))
        self.assertTrue(current['viewable'])
        self.assertTrue(current['needs_interaction'])
        self.assertTrue(self.manager.browser_active(current['id']))
        first_terminal = next(item for item in self.manager.status() if item['id'] == first['id'])
        self.assertFalse(first_terminal['viewable'])
        self.manager.cancel(current['id'])
        second_worker.join(3)
        self.assertTrue(errors)

    def _challenge_driver(self):
        driver = Driver(page=CHALLENGE)
        self.drivers.append(driver)
        return driver


class _FakeReader:
    def __init__(self, gate):
        self.gate = gate
    async def read(self, size):
        await self.gate.wait()
        return b''


class _FakeWriter:
    def __init__(self, events):
        self.events = events
        self.closed = False
    def write(self, data):
        pass
    async def drain(self):
        pass
    def close(self):
        if not self.closed:
            self.closed = True
            self.events.append('writer-close')
    async def wait_closed(self):
        pass


class _FakeWebSocket:
    def __init__(self, name, events):
        self.name = name
        self.events = events
        self.accepted = False
        self.closed = False
        self.inbox = asyncio.Queue()
    async def accept(self):
        self.accepted = True
        self.events.append(('accept', self.name))
    async def close(self, code=1000):
        if self.closed:
            return
        self.closed = True
        self.events.append(('close', code))
        self.inbox.put_nowait({'type': 'websocket.disconnect'})
    async def receive(self):
        return await self.inbox.get()
    async def send_bytes(self, payload):
        self.events.append('send')


class ForwardVncPermissionTests(unittest.IsolatedAsyncioTestCase):
    async def test_permission_loss_during_ensure_desktop_never_connects_or_accepts(self):
        from javsp_web.vnc_proxy import DesktopHub, forward_vnc
        events = []
        state = {'ok': True}
        ws = _FakeWebSocket('A', events)
        async def ensure_desktop(timeout=12):
            state['ok'] = False
            return True
        with patch('javsp_web.vnc_proxy.ensure_desktop', side_effect=ensure_desktop), \
                patch('javsp_web.vnc_proxy.asyncio.open_connection') as connect:
            await forward_vnc(ws, lambda: state['ok'], 'A', desktop_hub=DesktopHub())
            connect.assert_not_called()
        self.assertFalse(ws.accepted)
        self.assertTrue(ws.closed)

    async def test_permission_loss_while_opening_vnc_closes_before_accept(self):
        from javsp_web.vnc_proxy import DesktopHub, forward_vnc
        events = []
        state = {'ok': True}
        ws = _FakeWebSocket('A', events)
        gate = asyncio.Event()
        writer = _FakeWriter(events)
        async def open_connection(host, port):
            state['ok'] = False
            return _FakeReader(gate), writer
        with patch('javsp_web.vnc_proxy.ensure_desktop', return_value=True), \
                patch('javsp_web.vnc_proxy.asyncio.open_connection', side_effect=open_connection):
            await forward_vnc(ws, lambda: state['ok'], 'A', desktop_hub=DesktopHub())
        self.assertFalse(ws.accepted)
        self.assertTrue(ws.closed)
        self.assertTrue(writer.closed)

    async def test_cross_session_switch_closes_previous_before_new_accept(self):
        from javsp_web.vnc_proxy import DesktopHub, forward_vnc
        hub = DesktopHub()
        events = []
        gate = asyncio.Event()
        writers = []
        async def open_connection(host, port):
            writer = _FakeWriter(events)
            writers.append(writer)
            return _FakeReader(gate), writer
        first = _FakeWebSocket('A', events)
        second = _FakeWebSocket('B', events)
        with patch('javsp_web.vnc_proxy.ensure_desktop', return_value=True), \
                patch('javsp_web.vnc_proxy.asyncio.open_connection', side_effect=open_connection):
            first_task = asyncio.create_task(forward_vnc(first, lambda: True, 'A', desktop_hub=hub))
            deadline = time.monotonic() + 2
            while not first.accepted and time.monotonic() < deadline:
                await asyncio.sleep(.01)
            self.assertTrue(first.accepted)
            second_task = asyncio.create_task(forward_vnc(second, lambda: True, 'B', desktop_hub=hub))
            deadline = time.monotonic() + 2
            while not second.accepted and time.monotonic() < deadline:
                await asyncio.sleep(.01)
            self.assertTrue(second.accepted)
            self.assertTrue(first.closed)
            self.assertLess(events.index(('close', 1008)), events.index(('accept', 'B')))
            self.assertLess(events.index('writer-close'), events.index(('accept', 'B')))
            await asyncio.wait_for(first_task, 2)
            gate.set()
            await asyncio.wait_for(second_task, 2)
        self.assertIsNone(hub.current)
        self.assertTrue(writers[0].closed)


if __name__ == '__main__':
    unittest.main()
