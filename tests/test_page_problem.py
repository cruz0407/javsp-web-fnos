"""A page that already rendered its content must not wait for a hidden login form.

JavDB ships a closed Bulma auth modal (``div.modal`` -> ``display:none``) whose
password inputs are still present in ``page_source``.  Judging interaction from
raw HTML therefore kept a fully loaded ranking page in ``waiting`` forever.
"""
import os
import shutil
import tempfile
import threading
import time
import unittest
from functools import partial
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest.mock import patch
from javsp_web import browser_manager
from javsp_web.browser_manager import page_problem

URL = 'https://javdb.com/rankings/movies?p=daily&t=censored&locale=en'


def _chrome_binary():
    for candidate in (os.environ.get('JAVSP_GOOGLE_CHROMIUM'), shutil.which('chromium'),
                      shutil.which('chromium-browser'), shutil.which('google-chrome'), shutil.which('chrome'),
                      r'C:\Program Files\Google\Chrome\Application\chrome.exe',
                      r'C:\Program Files (x86)\Google\Chrome\Application\chrome.exe',
                      '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'):
        if candidate and os.path.exists(candidate):
            return candidate
    return None


def _create_driver(mobile=False):
    from selenium import webdriver
    from selenium.webdriver.chrome.options import Options
    binary = _chrome_binary()
    if not binary:
        raise unittest.SkipTest('Chromium 不可用')
    options = Options(); options.binary_location = binary
    for argument in ('--headless=new', '--no-sandbox', '--disable-dev-shm-usage', '--disable-gpu',
                     '--window-size=1440,900', '--lang=en-US'):
        options.add_argument(argument)
    if mobile:
        options.add_experimental_option('mobileEmulation', {
            'deviceMetrics': {'width': 390, 'height': 844, 'pixelRatio': 3},
            'userAgent': ('Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 '
                          '(KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1')})
    try:
        return webdriver.Chrome(options=options)
    except Exception as exc:  # Selenium Manager offline, no driver binary, ...
        raise unittest.SkipTest(f'Chromium 不可用: {exc}') from None


class PageProblemHtmlTests(unittest.TestCase):
    def test_declaratively_hidden_password_fields_are_not_login(self):
        hidden = {
            'display-none': '<div style="display:none"><input type="password" name="password"></div>',
            'display-none-spaced': '<div style="display : none !important"><input type="password"></div>',
            'visibility-hidden': '<div style="visibility:hidden"><input type="password"></div>',
            'visibility-collapse': '<div style="visibility:collapse"><input type="password"></div>',
            'opacity-zero': '<div style="opacity:0"><input type="password"></div>',
            'zero-size': '<input type="password" style="width:0;height:0;padding:0;border:0">',
            'hidden-attribute': '<div hidden><input type="password"></div>',
            'aria-hidden': '<div aria-hidden="true"><input type="password"></div>',
            'inert': '<div inert><input type="password"></div>',
            'template': '<template><input type="password" name="password"></template>',
            'script-string': '<script>var form = \'<input type="password" name="password">\';</script>',
            'noscript': '<noscript><input type="password" name="password"></noscript>',
        }
        for name, body in hidden.items():
            with self.subTest(name):
                self.assertEqual(page_problem(URL, f'<html><body>{body}</body></html>'), '')

    def test_visible_password_form_is_login(self):
        html = ('<html><title>Rankings</title><body><form action="/session">'
                '<input type="text" name="email"><input type="password" name="password"></form></body></html>')
        self.assertEqual(page_problem(URL, html), 'login')

    def test_uppercase_and_quoted_password_type_is_login(self):
        self.assertEqual(page_problem(URL, "<html><body><INPUT TYPE='PASSWORD' NAME='password'></body></html>"), 'login')

    def test_live_visible_password_wins_over_static_candidate(self):
        self.assertEqual(page_problem(URL, '<html><body><input type="password"></body></html>',
                                      lambda: False), '')
        self.assertEqual(page_problem(URL, '<html><body><p>rankings</p></body></html>',
                                      lambda: True), 'login')

    def test_unreadable_live_probe_stays_waiting(self):
        def broken(): raise RuntimeError('navigating')
        self.assertEqual(page_problem(URL, '<html><body><input type="password"></body></html>', broken), 'login')

    def test_challenge_empty_and_loading_are_classified(self):
        self.assertEqual(page_problem(URL, '<html><title>Just a moment...</title></html>'), 'challenge')
        self.assertEqual(page_problem(URL, '<html><title>Attention Required! | Cloudflare</title></html>'), 'challenge')
        self.assertEqual(page_problem(URL, ''), 'empty')
        self.assertEqual(page_problem(URL, '   \n  '), 'empty')
        self.assertEqual(page_problem('data:text/html,<p>x', '<html></html>'), 'empty')
        loading = '<html><title>Loading…</title><body><div class="skeleton"></div></body></html>'
        self.assertEqual(page_problem(URL, loading), '')

    def test_localized_challenge_document_is_still_a_challenge(self):
        # f101w serves the same interstitial with a Chinese title, so title
        # text cannot be the only signal; the document markers must decide.
        localized = ('<html><head><title>请稍候…</title></head><body>'
                     '<script>window._cf_chl_opt={cvId:"3"};</script>'
                     '<div id="challenge-stage">正在验证…</div></body></html>')
        self.assertEqual(page_problem('https://www.f101w.com/cn/vl_bestrated.php?mode=1&page=1', localized),
                         'challenge')
        normal = ('<html><head><title>Daily censored movies ranking</title>'
                  '<script>var u="/cdn-cgi/challenge-platform/scripts/jsd/main.js";'
                  'document.head.appendChild(document.createElement("script")).src=u;</script>'
                  '</head><body><h3 class="main-title">Rankings</h3></body></html>')
        self.assertEqual(page_problem('https://javdb.com/rankings/movies', normal), '')

    def test_login_paths_still_require_interaction(self):
        for path in ('/login', '/signin', '/sign_in', '/users/sign_in', '/doc/driver-verify', '/pay', '/subscribe'):
            with self.subTest(path):
                self.assertEqual(page_problem('https://javdb.com' + path, '<html></html>'), 'login')


PAGES = {
    'closed_modal.html': '''<!doctype html><html><head><meta charset="utf-8">
<title>Daily censored movies ranking | JavDB</title>
<style>body{margin:0;font-family:sans-serif}.modal{display:none;position:fixed;inset:0}
.modal.is-active{display:flex;align-items:center;justify-content:center}
.movie-list{display:block}</style></head><body>
<h3 class="main-title">Daily censored movies ranking</h3>
<div class="movie-list"><div class="item"><a href="/v/ABCD-001" title="Film">ABCD-001</a></div></div>
<div class="modal auth-modal" id="auth-modal"><div class="modal-card"><form action="/login">
<input type="text" name="email" aria-label="Username or Email">
<input type="password" name="password" required aria-label="Password">
<button type="submit">Sign in</button></form></div></div>
</body></html>''',
    'open_modal.html': '''<!doctype html><html><head><meta charset="utf-8"><title>Rankings</title>
<style>body{margin:0}.modal{display:none;position:fixed;inset:0}
.modal.is-active{display:flex;align-items:center;justify-content:center}
.modal-card{background:#fff;padding:24px;width:320px}</style></head><body>
<h3 class="main-title">Rankings</h3>
<div class="modal auth-modal is-active"><div class="modal-card"><form action="/login">
<input type="text" name="email" aria-label="Email">
<input type="password" name="password" required aria-label="Password">
<button type="submit">Sign in</button></form></div></div>
</body></html>''',
    'visibility_hidden.html': '''<!doctype html><html><body><h3>Rankings</h3>
<div style="visibility:hidden"><form><input type="password" name="password"></form></div></body></html>''',
    'zero_size.html': '''<!doctype html><html><body><h3>Rankings</h3>
<form class="offscreen"><input type="password" name="password" style="width:0;height:0;padding:0;border:0"></form>
</body></html>''',
    'aria_hidden.html': '''<!doctype html><html><body><h3>Rankings</h3>
<div aria-hidden="true"><form><input type="password" name="password"></form></div></body></html>''',
    'template.html': '''<!doctype html><html><body><h3>Rankings</h3>
<template><form><input type="password" name="password"></form></template></body></html>''',
    'iframe_hidden.html': '''<!doctype html><html><body><h3>Rankings</h3>
<iframe style="display:none" srcdoc="&lt;input type=password name=password&gt;"></iframe></body></html>''',
    'iframe_visible.html': '''<!doctype html><html><body><h3>Rankings</h3>
<iframe style="width:400px;height:200px;border:0" srcdoc="&lt;form&gt;&lt;input type=password name=password&gt;&lt;/form&gt;"></iframe></body></html>''',
    'real_login.html': '''<!doctype html><html><head><title>Sign in</title></head><body>
<form action="/session"><input type="text" name="email"><input type="password" name="password" required>
<button type="submit">Sign in</button></form></body></html>''',
    'unstyled_modal.html': '''<!doctype html><html><head><title>Daily ranking</title></head><body>
<h3 class="main-title">Daily Ranking</h3>
<div class="movie-list">''' + ('<div class="item"><a href="/v/ABCD-001" title="Film">ABCD-001</a></div>' * 20) + '''</div>
<div style="height:2000px"></div>
<div class="modal auth-modal" id="auth-modal"><div class="modal-card"><form action="/login">
<input type="text" name="email" aria-label="Email">
<input type="password" name="password" required aria-label="Password">
<button type="submit">Sign in</button></form></div></div>
</body></html>''',
    'empty.html': '<!doctype html><html><head><title>Loading…</title></head><body></body></html>',
    'spinner.html': '''<!doctype html><html><head><meta charset="utf-8">
<title>Just a moment...</title></head><body>
<div class="main-wrapper"><h1>www.site.test</h1>
<h2>Performing security verification</h2>
<p>This website uses a security service to protect against malicious bots.</p>
<input type="hidden" name="cf-turnstile-response">
<a href="https://www.cloudflare.com/privacypolicy/">Privacy</a></div>
</body></html>''',
    'spinner_normal_after.html': '''<!doctype html><html><head><meta charset="utf-8">
<title>Just a moment...</title></head><body>
<h2>Performing security verification</h2>
<input type="hidden" name="cf-turnstile-response">
<script>
setTimeout(() => {
  document.title = 'Daily ranking';
  document.body.innerHTML = '<h3 class="main-title">Daily Ranking</h3>' +
    '<div class="movie-list"><div class="item"><a href="/v/ABCD-001">ABCD-001</a></div></div>';
}, 400);
</script></body></html>''',
    'spinner_interactive_after.html': '''<!doctype html><html><head><meta charset="utf-8">
<title>Just a moment...</title></head><body>
<h2>Performing security verification</h2>
<input type="hidden" name="cf-turnstile-response">
<script>
setTimeout(() => {
  const button = document.createElement('button');
  button.textContent = 'Verify you are human';
  document.body.appendChild(button);
}, 400);
setTimeout(() => {
  document.title = 'Daily ranking';
  document.body.innerHTML = '<h3 class="main-title">Daily Ranking</h3>' +
    '<div class="movie-list"><div class="item"><a href="/v/ABCD-001">ABCD-001</a></div></div>';
}, 2500);
</script></body></html>''',
    'spinner_changing.html': '''<!doctype html><html><head><meta charset="utf-8">
<title>Just a moment...</title></head><body>
<h2 id="progress">Performing security verification 0</h2>
<p>This website uses a security service to protect against malicious bots.</p>
<input type="hidden" name="cf-turnstile-response">
<script>
let tick = 0;
setInterval(() => {
  tick += 1;
  document.getElementById('progress').textContent = 'Performing security verification ' + tick;
}, 500);
setTimeout(() => {
  document.title = 'Daily ranking';
  document.body.innerHTML = '<h3 class="main-title">Daily Ranking</h3>' +
    '<div class="movie-list"><div class="item"><a href="/v/ABCD-001">ABCD-001</a></div></div>';
}, 32000);
</script></body></html>''',
    'spinner_progressing_long.html': '''<!doctype html><html><head><meta charset="utf-8">
<title>Just a moment...</title></head><body>
<h2 id="progress">Performing security verification 0</h2>
<p>This website uses a security service to protect against malicious bots.</p>
<input type="hidden" name="cf-turnstile-response">
<script>
let tick = 0;
setInterval(() => {
  tick += 1;
  document.getElementById('progress').textContent = 'Performing security verification ' + tick;
}, 300);
setTimeout(() => {
  document.title = 'Daily ranking';
  document.body.innerHTML = '<h3 class="main-title">Daily Ranking</h3>' +
    '<div class="movie-list"><div class="item"><a href="/v/ABCD-001">ABCD-001</a></div></div>';
}, 1200);
</script></body></html>''',
}


class _QuietHandler(SimpleHTTPRequestHandler):
    def log_message(self, *args):
        pass


class PageProblemChromiumTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temp = tempfile.TemporaryDirectory()
        for name, body in PAGES.items():
            Path(cls.temp.name, name).write_text(body, encoding='utf-8')
        handler = partial(_QuietHandler, directory=cls.temp.name)
        cls.server = ThreadingHTTPServer(('127.0.0.1', 0), handler)
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()
        cls.base = f'http://127.0.0.1:{cls.server.server_address[1]}/'
        cls.driver = _create_driver()
        cls.mobile = _create_driver(mobile=True)

    @classmethod
    def tearDownClass(cls):
        for driver in (cls.driver, cls.mobile):
            try: driver.quit()
            except Exception: pass
        cls.server.shutdown(); cls.server.server_close(); cls.temp.cleanup()

    def _open(self, name, driver=None):
        driver = driver or self.driver
        driver.get(self.base + name)
        return self.base + name

    def _problem(self, name, driver=None):
        url = self._open(name, driver)
        return page_problem(url, (driver or self.driver).page_source,
                            lambda: browser_manager.has_visible_password(driver or self.driver))

    def test_closed_auth_modal_on_rankings_is_not_login(self):
        self.assertEqual(self._problem('closed_modal.html'), '')

    def test_open_auth_modal_is_login(self):
        self.assertEqual(self._problem('open_modal.html'), 'login')

    def test_non_visible_password_boxes_are_not_login(self):
        for name in ('visibility_hidden.html', 'zero_size.html', 'aria_hidden.html', 'template.html',
                     'iframe_hidden.html', 'unstyled_modal.html', 'empty.html'):
            with self.subTest(name):
                self.assertEqual(self._problem(name), '')

    def test_visible_password_inside_same_origin_iframe_is_login(self):
        self.assertEqual(self._problem('iframe_visible.html'), 'login')

    def test_real_login_form_is_login(self):
        self.assertEqual(self._problem('real_login.html'), 'login')

    def test_desktop_and_mobile_render_the_same_verdicts(self):
        self._open('closed_modal.html', self.mobile)
        self.assertEqual(page_problem(self.base + 'closed_modal.html', self.mobile.page_source,
                                      lambda: browser_manager.has_visible_password(self.mobile)), '')
        self._open('open_modal.html', self.mobile)
        self.assertEqual(page_problem(self.base + 'open_modal.html', self.mobile.page_source,
                                      lambda: browser_manager.has_visible_password(self.mobile)), 'login')

    @unittest.skipUnless(_chrome_binary(), 'Chromium 不可用')
    def test_live_probe_does_not_count_hidden_password_boxes(self):
        self._open('closed_modal.html')
        self.assertFalse(browser_manager.has_visible_password(self.driver))
        self._open('open_modal.html')
        self.assertTrue(browser_manager.has_visible_password(self.driver))

    def _browser_manager(self):
        driver = _create_driver()
        manager = browser_manager.BrowserManager(driver_factory=lambda proxy: driver,
                                                 desktop_lock=threading.Lock())
        self.addCleanup(manager.shutdown)
        env = manager.register_scope('desktop-spinner')
        self.addCleanup(manager.close_scope, 'desktop-spinner')
        return manager, env['JAVSP_MANUAL_BROWSER_TOKEN'], driver

    def test_stalled_spinner_enters_manual_waiting_and_releases_desktop_on_skip(self):
        manager, token, driver = self._browser_manager()
        results, errors = [], []

        def fetch():
            try:
                results.append(manager.fetch(token, self.base + 'spinner.html', 20, {}, ''))
            except ValueError as exc:
                errors.append(str(exc))

        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', .4):
            worker = threading.Thread(target=fetch, daemon=True)
            worker.start()
            session = None
            deadline = time.monotonic() + 5
            while time.monotonic() < deadline and session is None:
                session = next((item for item in manager.status() if item['phase'] == 'waiting'), None)
                if session is None:
                    time.sleep(.02)
            self.assertIsNotNone(session)
            self.assertTrue(session['needs_interaction'])
            self.assertTrue(session['viewable'])
            self.assertTrue(manager.browser_active(session['id']))
            manager.cancel(session['id'])
            worker.join(5)
        self.assertFalse(worker.is_alive())
        self.assertTrue(errors and '已取消' in errors[0])
        self.assertIsNone(manager.driver)
        self.assertEqual(manager.status()[-1]['terminal_reason'], 'cancelled')
        self.assertEqual([item for item in manager.status() if item['phase'] not in ('ended', 'failed')], [])
        self.assertTrue(manager.operation.acquire(blocking=False)); manager.operation.release()
        self.assertTrue(manager.desktop_lock.acquire(blocking=False)); manager.desktop_lock.release()

    def test_spinner_that_turns_normal_is_not_reported_as_interaction(self):
        manager, token, _ = self._browser_manager()
        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', 1.2):
            result = manager.fetch(token, self.base + 'spinner_normal_after.html', 6, {}, '')
        self.assertIn('movie-list', result['response'])

    def test_spinner_that_turns_interactive_exposes_desktop_then_succeeds(self):
        manager, token, _ = self._browser_manager()
        results, errors = [], []
        def fetch():
            try:
                results.append(manager.fetch(token, self.base + 'spinner_interactive_after.html', 8, {}, ''))
            except ValueError as exc:
                errors.append(str(exc))
        worker = threading.Thread(target=fetch)
        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', 1.0):
            worker.start()
            try:
                deadline = time.monotonic() + 5
                waiting = None
                while time.monotonic() < deadline and waiting is None:
                    waiting = next((item for item in manager.status() if item['status'] == 'waiting'), None)
                    if waiting is None:
                        time.sleep(.02)
                self.assertIsNotNone(waiting)
                self.assertTrue(manager.browser_active(waiting['id']))
                worker.join(8)
                self.assertFalse(worker.is_alive())
                self.assertEqual(errors, [])
                self.assertIn('movie-list', results[0]['response'])
            finally:
                manager.close_scope('desktop-spinner')
                worker.join(8)
        self.assertIsNone(manager.driver)

    def test_spinner_timeout_and_cancel_release_the_desktop(self):
        manager, token, _ = self._browser_manager()
        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', 5), \
             patch.object(browser_manager, 'MANUAL_FALLBACK_SECONDS', .6), \
             patch.object(browser_manager, 'MANUAL_FALLBACK_MIN_BUDGET', 0.0):
            with self.assertRaisesRegex(ValueError, '超时'):
                manager.fetch(token, self.base + 'spinner.html', .4, {}, '')
        self.assertEqual(manager.status()[-1]['terminal_reason'], 'timeout')
        self.assertIsNone(manager.driver)

        manager2, token2, _ = self._browser_manager()
        errors = []
        def fetch():
            try:
                manager2.fetch(token2, self.base + 'spinner.html', 8, {}, '')
            except ValueError as exc:
                errors.append(str(exc))
        worker = threading.Thread(target=fetch)
        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', 5):
            worker.start()
            try:
                deadline = time.monotonic() + 5
                session = None
                while time.monotonic() < deadline and session is None:
                    session = next((item for item in manager2.status() if item['status'] == 'opening'), None)
                    if session is None:
                        time.sleep(.02)
                self.assertIsNotNone(session)
                manager2.cancel(session['id'])
                worker.join(5)
                self.assertFalse(worker.is_alive())
                self.assertIn('已取消', errors[0])
            finally:
                manager2.close_scope('desktop-spinner')
                worker.join(5)
        self.assertIsNone(manager2.driver)
        self.assertTrue(manager2.operation.acquire(blocking=False)); manager2.operation.release()

    def test_static_challenge_offers_manual_waiting_without_early_failure(self):
        manager, token, _ = self._browser_manager()
        results, errors = [], []

        def fetch():
            try:
                results.append(manager.fetch(token, self.base + 'spinner.html', 20, {}, ''))
            except ValueError as exc:
                errors.append(str(exc))

        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', 1):
            worker = threading.Thread(target=fetch, daemon=True)
            worker.start()
            session = None
            deadline = time.monotonic() + 5
            while time.monotonic() < deadline and session is None:
                session = next((item for item in manager.status() if item['phase'] == 'waiting'), None)
                if session is None:
                    time.sleep(.02)
            self.assertIsNotNone(session)
            self.assertTrue(session['needs_interaction'])
            self.assertTrue(session['viewable'])
            self.assertTrue(manager.browser_active(session['id']))
            manager.cancel(session['id'])
            worker.join(3)
        self.assertFalse(worker.is_alive())
        self.assertTrue(errors)
        self.assertEqual(manager.status()[-1]['terminal_reason'], 'cancelled')

    def test_changing_challenge_survives_past_thirty_seconds_until_it_finishes(self):
        manager, token, _ = self._browser_manager()
        started = time.monotonic()
        result = manager.fetch(token, self.base + 'spinner_changing.html', 300, {}, '')
        self.assertGreaterEqual(time.monotonic() - started, 30.0)
        self.assertEqual(result['status'], 200)
        self.assertIn('movie-list', result['response'])

    def test_truly_stuck_challenge_offers_manual_waiting(self):
        manager, token, _ = self._browser_manager()
        errors = []

        def fetch():
            try:
                manager.fetch(token, self.base + 'spinner.html', 10, {}, '')
            except ValueError as exc:
                errors.append(str(exc))

        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', .3):
            worker = threading.Thread(target=fetch, daemon=True)
            worker.start()
            try:
                session = None
                deadline = time.monotonic() + 5
                while time.monotonic() < deadline and session is None:
                    session = next((item for item in manager.status() if item['phase'] == 'waiting'), None)
                    if session is None:
                        time.sleep(.02)
                self.assertIsNotNone(session)
                self.assertTrue(session['needs_interaction'])
                self.assertTrue(session['viewable'])
                self.assertTrue(manager.browser_active(session['id']))
            finally:
                for item in manager.status():
                    if item['phase'] not in ('ended', 'failed'):
                        manager.cancel(item['id'])
                worker.join(3)
        self.assertFalse(worker.is_alive())

    def test_quick_auto_challenge_never_prompts_manual_state(self):
        manager, token, _ = self._browser_manager()
        results, phases = [], []

        def fetch():
            results.append(manager.fetch(token, self.base + 'spinner_normal_after.html', 5, {}, ''))

        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', 3):
            worker = threading.Thread(target=fetch, daemon=True)
            worker.start()
            deadline = time.monotonic() + 5
            while worker.is_alive() and time.monotonic() < deadline:
                phases.extend(item['phase'] for item in manager.status())
                time.sleep(.02)
            worker.join(3)
        self.assertFalse(worker.is_alive())
        self.assertIn('movie-list', results[0]['response'])
        self.assertNotIn('waiting', phases)
        self.assertNotIn('failed', phases)

    def test_progressing_challenge_stays_loading_past_old_manual_threshold(self):
        manager, token, _ = self._browser_manager()
        results, phases = [], []

        def fetch():
            results.append(manager.fetch(token, self.base + 'spinner_progressing_long.html', 10, {}, ''))

        worker = threading.Thread(target=fetch, daemon=True)
        worker.start()
        deadline = time.monotonic() + 10
        while worker.is_alive() and time.monotonic() < deadline:
            phases.extend((item['phase'], item['needs_interaction']) for item in manager.status())
            time.sleep(.05)
        worker.join(10)
        self.assertFalse(worker.is_alive())
        self.assertIn('movie-list', results[0]['response'])
        self.assertNotIn(('waiting', True), phases)
        self.assertFalse(any(needs for phase, needs in phases if phase in ('opening', 'verifying')),
                         'an auto-solving challenge never asks for interaction')

    def test_exhausted_challenge_budget_hands_over_to_manual_then_times_out(self):
        manager, token, _ = self._browser_manager()
        errors = []

        def fetch():
            try:
                manager.fetch(token, self.base + 'spinner_changing.html', .5, {}, '')
            except ValueError as exc:
                errors.append(str(exc))

        with patch.object(browser_manager, 'MANUAL_FALLBACK_SECONDS', .6), \
             patch.object(browser_manager, 'MANUAL_FALLBACK_MIN_BUDGET', 0.0), \
             patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', 5):
            worker = threading.Thread(target=fetch, daemon=True)
            worker.start()
            session = None
            deadline = time.monotonic() + 3
            while time.monotonic() < deadline and session is None:
                session = next((item for item in manager.status() if item['phase'] == 'waiting'), None)
                if session is None:
                    time.sleep(.02)
            self.assertIsNotNone(session)
            self.assertTrue(session['needs_interaction'])
            worker.join(8)
        self.assertFalse(worker.is_alive())
        self.assertTrue(errors and '超时' in errors[0])
        self.assertEqual(manager.status()[0]['terminal_reason'], 'timeout')


class PageWatchTests(unittest.TestCase):
    spinner = {'ready': 'complete', 'title': 'Just a moment...',
               'text': 'Performing security verification', 'resources': 3, 'interactive': False}

    def test_static_spinner_waits_patiently_then_stalls_after_the_no_progress_window(self):
        watch = browser_manager._PageWatch()
        self.assertEqual(watch.observe('challenge', self.spinner, 0), 'loading')
        self.assertEqual(watch.observe('challenge', self.spinner, 10.1), 'loading',
                         'elapsed challenge time alone never prompts the operator')
        self.assertEqual(watch.observe('challenge', self.spinner, 119.9), 'loading',
                         'UC auto-solving needs roughly two minutes of patience')
        self.assertEqual(watch.observe('challenge', self.spinner, 149.9), 'loading')
        self.assertEqual(watch.observe('challenge', self.spinner, 150.1), 'stalled')

    def test_challenge_with_ongoing_progress_has_no_fixed_cap(self):
        watch = browser_manager._PageWatch(deadline=300.0)
        for tick in range(120):
            state = dict(self.spinner, resources=tick + 1)
            self.assertEqual(watch.observe('challenge', state, float(tick)), 'loading')

    def test_challenge_with_loading_document_stays_loading(self):
        watch = browser_manager._PageWatch()
        state = dict(self.spinner, ready='loading')
        self.assertEqual(watch.observe('challenge', state, 0), 'loading')
        self.assertEqual(watch.observe('challenge', state, 40), 'loading')

    def test_truly_stuck_challenge_after_patience_window_is_stalled(self):
        watch = browser_manager._PageWatch()
        with patch.object(browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', .5):
            self.assertEqual(watch.observe('challenge', self.spinner, 0), 'loading')
            self.assertEqual(watch.observe('challenge', self.spinner, .4), 'loading')
            self.assertEqual(watch.observe('challenge', self.spinner, .6), 'stalled')

    def test_exhausted_budget_reports_manual_fallback(self):
        watch = browser_manager._PageWatch(deadline=5.0)
        state = dict(self.spinner, resources=1)
        self.assertEqual(watch.observe('challenge', state, 0.0), 'loading')
        self.assertEqual(watch.observe('challenge', state, 5.1), 'manual')

    def test_visible_control_is_interaction_and_no_probe_keeps_waiting(self):
        watch = browser_manager._PageWatch()
        self.assertEqual(watch.observe('challenge', dict(self.spinner, interactive=True), 0), 'interactive')
        self.assertEqual(watch.observe('challenge', None, 0), 'interactive')

    def test_empty_page_loading_then_stalled(self):
        watch = browser_manager._PageWatch()
        with patch.object(browser_manager, 'EMPTY_STALL_AFTER', .5):
            self.assertEqual(watch.observe('empty', {'ready': 'loading'}, 0), 'loading')
            self.assertEqual(watch.observe('empty', None, 0), 'loading')
            self.assertEqual(watch.observe('empty', None, .6), 'empty-stalled')


class Driver:
    def __init__(self, page_source):
        self.current_url = 'https://site.test/'
        self.page_source = page_source
        self.cookies = []
        self.closed = False
    def get(self, url): self.current_url = url
    def add_cookie(self, cookie): self.cookies.append(cookie)
    def refresh(self): pass
    def quit(self): self.closed = True


class _LiveDriver(Driver):
    def __init__(self, page_source, visible):
        super().__init__(page_source)
        self.visible = visible
    def execute_script(self, script, *args): return self.visible


class BrowserFetchPageProblemTests(unittest.TestCase):
    def _manager(self, driver):
        manager = browser_manager.BrowserManager(driver_factory=lambda proxy: driver,
                                                 desktop_lock=threading.Lock())
        self.addCleanup(manager.shutdown)
        token = manager.register_scope('page-problem')['JAVSP_MANUAL_BROWSER_TOKEN']
        return manager, token

    def _fetch(self, driver, timeout=2):
        manager, token = self._manager(driver)
        return manager, manager.fetch(token, 'https://site.test/rankings', timeout, {}, '')

    def test_fetch_accepts_rankings_page_with_hidden_login_form(self):
        html = ('<html><title>Rankings</title><body><div class="movie-list">film</div>'
                '<div style="display:none"><input type="password" name="password"></div></body></html>')
        driver = _LiveDriver(html, visible=False)
        _, result = self._fetch(driver)
        self.assertIn('movie-list', result['response'])

    def test_fetch_still_waits_for_a_visible_login_form(self):
        html = ('<html><title>Rankings</title><body>'
                '<form><input type="password" name="password"></form></body></html>')
        driver = _LiveDriver(html, visible=True)
        manager, token = self._manager(driver)
        with self.assertRaisesRegex(ValueError, '超时'):
            manager.fetch(token, 'https://site.test/rankings', 0.3, {}, '')
        self.assertTrue(driver.closed)

    def test_persistent_page_read_failure_is_a_connection_error(self):
        class BrokenRead(Driver):
            @property
            def page_source(self):
                raise RuntimeError('no such window')
            @page_source.setter
            def page_source(self, value):
                pass
        driver = BrokenRead('<html></html>')
        manager, token = self._manager(driver)
        with patch.object(browser_manager, 'READ_FAILURE_GRACE', .2):
            with self.assertRaisesRegex(ValueError, '连接'):
                manager.fetch(token, 'https://site.test/rankings', 2, {}, '')
        self.assertTrue(driver.closed)
        self.assertEqual([item for item in manager.status() if item['phase'] not in ('ended', 'failed')], [])

    def test_initial_navigation_failure_is_reported_as_connection_error(self):
        class BrokenGet(Driver):
            def get(self, url):
                raise RuntimeError('net::ERR_NAME_NOT_RESOLVED')
        driver = BrokenGet('<html></html>')
        manager, token = self._manager(driver)
        with self.assertRaisesRegex(ValueError, '连接异常'):
            manager.fetch(token, 'https://site.test/rankings', 2, {}, '')
        self.assertTrue(driver.closed)
        self.assertEqual([item for item in manager.status() if item['phase'] not in ('ended', 'failed')], [])


if __name__ == '__main__':
    unittest.main()