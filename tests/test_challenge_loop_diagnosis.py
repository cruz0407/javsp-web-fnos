"""Cloudflare challenge loop diagnosis: JavSP never reloads the page itself,
and a challenge page that reloads itself is not counted as progress.

The fixture reproduces the reported f101w symptom without any external network
or credentials: a Cloudflare-shaped challenge document whose Turnstile script
fails (connection closed) and whose own script reloads the page, so the
rendered state (Ray ID text, resources) keeps changing. Structured events only
record time, URL host, HTTP status, resource failure category, challenge state,
navigation and whether JavSP triggered a retry — never page text.
"""
import threading
import time
import unittest
from unittest.mock import patch
from urllib.parse import urlsplit

from javsp_web import browser_manager
from javsp_web.discovery import is_challenge_page

TARGET = 'https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1'
LOOP_PAGE = (
    '<!doctype html><html><head><meta charset="utf-8"><title>Just a moment...</title>'
    '<script>window._cf_chl_opt={cvId:"3"};</script></head><body>'
    '<h2>正在进行安全验证</h2><p>本站使用安全服务防护恶意自动程序</p>'
    '<p>陷入循环? 请进行故障排查 Ray ID: fixture-0</p>'
    '<script src="/turnstile/api.js"></script>'
    '<script>setTimeout(function(){location.reload();},700);</script>'
    '</body></html>'
)
NORMAL = '<html><head><title>Film</title></head><body>Film metadata</body></html>'


class LoopDriver:
    """Simulates one browser page that keeps reloading itself.

    Each simulated reload gets a new performance.timeOrigin and a new Ray ID in
    the rendered text, exactly like Cloudflare's own retry loop. JavSP only
    calls get(url) once; the reloads come from the page itself.
    """

    def __init__(self, reload_every=0.12, limit=10.0):
        self.current_url = 'about:blank'
        self.page_source = LOOP_PAGE
        self.gets = []
        self.refreshes = 0
        self.closed = False
        self.started = time.monotonic()
        self.reload_every = reload_every
        self.limit = limit
        self.normal_at = None
        self.events = []

    def get(self, url):
        self.gets.append(url)
        self.current_url = url
        self.events.append({
            't': round(time.monotonic() - self.started, 3),
            'host': urlsplit(url).netloc, 'http_status': 403,
            'resource_failure': None, 'challenge': 'challenge',
            'navigation': 'javsp:get', 'retry': False,
        })

    def add_cookie(self, cookie):
        pass

    def refresh(self):
        self.refreshes += 1
        self.events.append({
            't': round(time.monotonic() - self.started, 3), 'host': 'www.f101w.com',
            'http_status': None, 'resource_failure': None, 'challenge': 'challenge',
            'navigation': 'javsp:refresh', 'retry': True,
        })

    def quit(self):
        self.closed = True

    def generation(self):
        elapsed = time.monotonic() - self.started
        return min(int(elapsed / self.reload_every), int(self.limit / self.reload_every))

    @property
    def current_page(self):
        return NORMAL if self.normal_at and time.monotonic() >= self.normal_at else self.page_source

    def execute_script(self, script, *args):
        if 'performance' not in script:
            return False
        gen = self.generation()
        return {
            'ready': 'loading' if gen % 2 else 'complete',
            'title': 'Just a moment...',
            # A new Ray ID on every reload: naive progress detection churns.
            'text': f'正在进行安全验证 陷入循环? 请进行故障排查 Ray ID: fixture-{gen}',
            'resources': 3 + (gen % 4),
            'interactive': False,
            'controls': [],
            'time_origin': 1_700_000_000_000 + gen,
        }


class ChallengeLoopTests(unittest.TestCase):
    def setUp(self):
        self.manager = browser_manager.BrowserManager(
            driver_factory=lambda proxy: self.driver, desktop_lock=threading.Lock())
        self.addCleanup(self.manager.shutdown)
        self.token = self.manager.register_scope('discovery:fixture')['JAVSP_MANUAL_BROWSER_TOKEN']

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

    def test_self_reloading_challenge_is_stalled_and_never_reloaded_by_javsp(self):
        self.assertTrue(is_challenge_page(LOOP_PAGE))
        self.driver = LoopDriver()
        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', .35):
            job = self.manager.start(self.token, TARGET, 4, {}, '')['job_id']
            session = self._wait(lambda: next(
                (item for item in self._active()
                 if item['phase'] == 'waiting' and item['needs_interaction']), None), timeout=3)
            self.assertEqual(session['phase'], 'waiting')
            self.assertTrue(session['needs_interaction'])
            self.assertTrue(session['viewable'])
            # The operator can still take over the page and cancel/timeout it.
            self.manager.cancel(session['id'])
            self._wait(lambda: self.manager.result(self.token, job)['state'] == 'error')
        state = self.manager.result(self.token, job)
        self.assertEqual(state['error_code'], 'cancelled')
        # JavSP did not navigate again or reload: the loop came from the page.
        self.assertEqual(self.driver.gets, [TARGET])
        self.assertEqual(self.driver.refreshes, 0)
        self.assertFalse(any(event['retry'] for event in self.driver.events))
        # Structured events stay redaction-safe: no page text/title/cookies.
        for event in self.driver.events:
            self.assertEqual(set(event), {
                't', 'host', 'http_status', 'resource_failure', 'challenge', 'navigation', 'retry'})
            self.assertNotIn('正在进行安全验证', str(event))
        terminal = next(item for item in self.manager.status() if item['id'] == session['id'])
        self.assertEqual(terminal['phase'], 'ended')
        self.assertFalse(terminal['viewable'])
        self.assertFalse(terminal['needs_interaction'])
        self._wait(lambda: self.driver.closed)

    def test_within_document_progress_is_still_not_treated_as_stalled(self):
        class ProgressDriver(LoopDriver):
            def execute_script(self, script, *args):
                if 'performance' not in script:
                    return False
                elapsed = time.monotonic() - self.started
                return {
                    'ready': 'complete', 'title': 'Just a moment...',
                    'text': 'Performing security verification',
                    'resources': 3 + int(elapsed * 20),
                    'interactive': False, 'controls': [],
                    # Same document: genuine automatic progress.
                    'time_origin': 1_700_000_000_000,
                }

        self.driver = ProgressDriver()
        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', .4):
            job = self.manager.start(self.token, TARGET, 4, {}, '')['job_id']
            phases = []
            deadline = time.monotonic() + 1.0
            while time.monotonic() < deadline:
                phases.extend(item['phase'] for item in self._active())
                time.sleep(.02)
            self.assertNotIn('waiting', phases)
            self.manager.cancel(self._wait(lambda: self._active())[0]['id'])
            self._wait(lambda: self.manager.result(self.token, job)['state'] == 'error')
        self.assertEqual(self.driver.refreshes, 0)
        self.assertEqual(self.driver.gets, [TARGET])

    def test_new_document_does_not_refresh_progress_window(self):
        watch = browser_manager._PageWatch(deadline=1000.0)
        now = 0.0
        stalled_at = None
        for index in range(800):
            state = {
                'ready': 'complete', 'title': 'Just a moment...',
                'text': f'正在进行安全验证 Ray ID: fixture-{index}',
                'resources': 3 + (index % 4), 'interactive': False,
                'time_origin': 1_700_000_000_000 + index,
            }
            if watch.observe('challenge', state, now) == 'stalled' and stalled_at is None:
                stalled_at = now
            now += .25
        self.assertIsNotNone(stalled_at)
        self.assertGreaterEqual(stalled_at, browser_manager.CHALLENGE_NO_PROGRESS_WINDOW)
        self.assertLess(stalled_at, browser_manager.CHALLENGE_NO_PROGRESS_WINDOW + 5)


if __name__ == '__main__':
    unittest.main()
