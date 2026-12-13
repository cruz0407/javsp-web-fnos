"""A page that already rendered its content must not wait for a hidden login form.

JavDB ships a closed Bulma auth modal (``div.modal`` -> ``display:none``) whose
password inputs are still present in ``page_source``.  Judging interaction from
raw HTML therefore kept a fully loaded ranking page in ``waiting`` forever.
"""
import os
import shutil
import tempfile
import threading
import unittest
from functools import partial
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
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
    def _fetch(self, driver, timeout=2):
        manager = browser_manager.BrowserManager(driver_factory=lambda proxy: driver,
                                                 desktop_lock=threading.Lock())
        self.addCleanup(manager.shutdown)
        env = manager.register_scope('page-problem')
        token = env['JAVSP_MANUAL_BROWSER_TOKEN']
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
        with self.assertRaisesRegex(ValueError, '超时'):
            self._fetch(driver, timeout=0.3)
        self.assertTrue(driver.closed)


if __name__ == '__main__':
    unittest.main()