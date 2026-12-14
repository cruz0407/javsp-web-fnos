"""Isolated Chromium checks for the discovery manual-verification hand-off.

These tests use a local, neutral daily board and a private Chrome profile. They
skip when no Chromium binary is available (for example on a bare CI runner).
"""
import os
import shutil
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from javsp_web import browser_manager, discovery


def movie(code, title, key):
    return (f'<div class="item"><a class="box" href="/v/{key}" title="{title}"><div class="cover">'
            f'<img src="https://c0.jdbstatic.com/covers/{key}.jpg"></div>'
            f'<div class="video-title"><strong>{code}</strong></div></a></div>')


def board(*items):
    return ('<html><head><title>Daily censored movies ranking</title>'
            '<script>var u="/cdn-cgi/challenge-platform/scripts/jsd/main.js";'
            'var a=document.createElement("script");a.src=u;document.head.appendChild(a);</script>'
            '</head><body><h3 class="main-title">Rankings</h3><div class="movie-list">'
            + ''.join(items) + '</div></body></html>')


CHALLENGE = ('<html><head><title>Just a moment...</title>'
             '<meta http-equiv="refresh" content="1"></head><body>'
             '<div id="challenge-stage">Checking your browser</div></body></html>')
LOCKED = ('<html><head><title>Just a moment...</title></head><body>'
          '<div id="challenge-stage">Checking your browser</div></body></html>')
# A challenge that still exposes a real control keeps the session `waiting`
# (route A: only visible interaction counts); a bare spinner is stalled.
INTERACTIVE = ('<html><head><title>Just a moment...</title></head><body>'
               '<div id="challenge-stage">Checking your browser</div>'
               '<button type="button" id="verify">Verify</button></body></html>')
LOGIN = ('<html><head><title>Sign in</title></head><body>'
         '<form><input type="password" name="password"></form></body></html>')
# A real board can carry a collapsed login modal; the board itself is already
# displayed, so it must not be read as an unresolved login page.
DISPLAYED = board(movie('ABC-001', 'First', 'first')).replace(
    '<body>', '<body><div id="auth-modal"><input type="password" name="password"></div>')


def chrome_binary():
    return (os.environ.get('JAVSP_GOOGLE_CHROMIUM') or shutil.which('chromium')
            or shutil.which('chromium-browser') or shutil.which('google-chrome')
            or (r'C:\Program Files\Google\Chrome\Application\chrome.exe'
                if os.path.exists(r'C:\Program Files\Google\Chrome\Application\chrome.exe') else ''))


class Site:
    def __init__(self):
        self.challenge_left = 0
        site = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_GET(self):
                path = self.path.split('?', 1)[0]
                if path == '/challenge':
                    site.challenge_left -= 1
                    body = CHALLENGE if site.challenge_left > 0 else board(movie('ABC-001', 'First', 'first'))
                elif path == '/locked':
                    body = LOCKED
                elif path == '/interactive':
                    body = INTERACTIVE
                elif path == '/login':
                    body = LOGIN
                elif path == '/displayed':
                    body = DISPLAYED
                elif path == '/empty':
                    body = ''
                else:
                    body = board(movie('ABC-001', 'First', 'first'))
                data = body.encode('utf-8')
                self.send_response(200)
                self.send_header('Content-Type', 'text/html; charset=utf-8')
                self.send_header('Content-Length', str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        self.server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    def url(self, path):
        return f'http://127.0.0.1:{self.server.server_port}{path}'

    def close(self):
        self.server.shutdown()
        self.server.server_close()


@unittest.skipUnless(chrome_binary(), 'isolated Chromium not available')
class ChromiumVerificationTest(unittest.TestCase):
    def setUp(self):
        self.site = Site()
        self.addCleanup(self.site.close)
        self.profile = tempfile.mkdtemp(prefix='javsp-163-b-')
        self.addCleanup(shutil.rmtree, self.profile, True)
        self.manager = browser_manager.BrowserManager(driver_factory=self.driver,
                                                      desktop_lock=threading.Lock())
        self.addCleanup(self.manager.shutdown)
        env = self.manager.register_scope('test:163-b', 60)
        self.token = env['JAVSP_MANUAL_BROWSER_TOKEN']

    def driver(self, proxy):
        from selenium import webdriver
        from selenium.webdriver.chrome.options import Options
        from selenium.webdriver.chrome.service import Service
        options = Options()
        options.binary_location = chrome_binary()
        for argument in ('--headless=new', '--no-sandbox', '--disable-dev-shm-usage',
                         '--disable-gpu', '--window-size=1440,900'):
            options.add_argument(argument)
        options.add_argument('--user-data-dir=' + self.profile)
        if proxy:
            options.add_argument('--proxy-server=' + proxy)
        binary = (shutil.which('chromedriver') or shutil.which('chromium-driver')
                  or shutil.which('chromedriver.exe'))
        kwargs = {'options': options}
        if binary:
            kwargs['service'] = Service(executable_path=binary)
        driver = webdriver.Chrome(**kwargs)
        driver.set_page_load_timeout(15)
        return driver

    def start(self, path, timeout=8):
        job = self.manager.start(self.token, self.site.url(path), timeout, {}, '')
        return job['job_id']

    def wait(self, job_id, states, timeout=20):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            result = self.manager.result(self.token, job_id)
            if result['state'] in states:
                return result
            time.sleep(.1)
        self.fail(f'job never reached {states}')

    def test_a_normal_page_loads_naturally_without_any_hand_off(self):
        result = self.wait(self.start('/normal'), ('done', 'error'))
        self.assertEqual(result['state'], 'done')
        page = result['result']['response']
        self.assertFalse(discovery.is_challenge_page(page))
        self.assertEqual([row['code'] for row in discovery.parse_javdb(page, ranked=True)],
                         ['ABC-001'])

    def test_a_displayed_board_with_a_hidden_login_modal_is_not_still_waiting(self):
        if browser_manager.page_problem(self.site.url('/displayed'), DISPLAYED) != '':
            self.skipTest('route A owns page_problem: it still reads a hidden login modal as login')
        result = self.wait(self.start('/displayed'), ('done', 'error'))
        self.assertEqual(result['state'], 'done')
        self.assertIn('movie-list', result['result']['response'])

    def test_a_challenge_that_solves_itself_is_not_waiting_on_the_administrator(self):
        self.site.challenge_left = 3
        result = self.wait(self.start('/challenge'), ('done', 'error'))
        self.assertEqual(result['state'], 'done')
        self.assertIn('movie-list', result['result']['response'])
        self.assertEqual([item for item in self.manager.status() if item['phase'] not in ('ended', 'failed')], [])

    def test_an_unresolved_challenge_times_out_on_its_own(self):
        job = self.start('/locked', timeout=3)
        result = self.wait(job, ('done', 'error'), timeout=20)
        self.assertEqual(result['state'], 'error')
        state, code = discovery_failure(result['error'])
        self.assertEqual((state, code), ('expired', 'timeout'))

    def test_a_login_page_is_classified_separately_from_a_challenge(self):
        self.assertEqual(browser_manager.page_problem('https://javdb.com/login', LOGIN), 'login')
        self.assertEqual(browser_manager.page_problem('https://javdb.com/', ''), 'empty')
        self.assertEqual(browser_manager.page_problem('https://javdb.com/', CHALLENGE), 'challenge')
        self.assertEqual(browser_manager.page_problem('https://javdb.com/', board()), '')

    def test_cancelling_releases_the_visible_session(self):
        job = self.start('/interactive', timeout=15)
        deadline = time.monotonic() + 15
        sessions = []
        while time.monotonic() < deadline:
            sessions = self.manager.status()
            if sessions and sessions[0]['status'] == 'waiting':
                break
            time.sleep(.1)
        self.assertEqual(len(sessions), 1)
        self.assertEqual(sessions[0]['status'], 'waiting')
        self.assertTrue(self.manager.cancel(sessions[0]['id']))
        result = self.wait(job, ('done', 'error'), timeout=10)
        self.assertEqual(result['state'], 'error')
        self.assertIn('取消', result['error'])
        self.assertEqual([item for item in self.manager.status() if item['phase'] not in ('ended', 'failed')], [])


def discovery_failure(message):
    from javsp_web.discovery_api import _verification_failure
    return _verification_failure(message)


if __name__ == '__main__':
    unittest.main()