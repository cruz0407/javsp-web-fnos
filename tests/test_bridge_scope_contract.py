"""Isolated contract repro for discovery auto-verification through the Go bridge.

No network, no real Chromium and no credentials: the loopback bridge HTTP
server, the Python BrowserManager fetch loop and the Go registry's scope match
rule run in-process against scripted pages.

Context: production runs the Go web process with the Python browser bridge
(docker-entrypoint-go.sh does not set JAVSP_BROWSER_ENGINE=go). Go's
VerificationRegistry.scopeSession matches a live browser session by the scope
name it registered ("discovery:<random>"). The bridge used to receive only the
token and labelled the session "go-<sha256(token)[:16]>", so Go never observed
phase / viewable / needs_interaction / session_id and an interactive challenge
could never be opened from the verification notice.
"""
import hashlib
import http.client
import importlib.machinery
import importlib.util
import json
import threading
import time
import unittest
from pathlib import Path

from javsp_web import browser_manager

ROOT = Path(__file__).resolve().parent.parent


def _load_bridge():
    path = ROOT / 'scripts' / 'go_browser_bridge.py'
    assert path.is_file(), path
    spec = importlib.util.spec_from_loader(
        'go_browser_bridge', importlib.machinery.SourceFileLoader('go_browser_bridge', str(path)))
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


BRIDGE = _load_bridge()

CHALLENGE = (
    '<html><head><title>Just a moment...</title></head>'
    '<body>Verify you are human</body></html>'
)
BOARD = (
    '<html><body><div class="movie-list"><div class="item">'
    '<a class="box" href="/v/first" title="Verified"><div class="video-title">'
    '<strong>ABC-001</strong></div></a></div></div></body></html>'
)


class ScriptedDriver:
    """No Selenium: scripted pages plus the compact _PAGE_STATE_JS dict."""

    def __init__(self, pages, state):
        self.pages = list(pages)
        self.current_url = 'about:blank'
        self.gets = []
        self.closed = False
        self.refreshes = 0
        self._reads = 0
        self.state = dict(state)

    def get(self, url):
        self.gets.append(url)
        self.current_url = url
        self._reads = 0

    @property
    def page_source(self):
        page = self.pages[min(self._reads, len(self.pages) - 1)]
        self._reads += 1
        return page

    def execute_script(self, script):
        if 'cf-turnstile' in script:
            return dict(self.state)
        return False  # the password probe finds no visible password field

    def add_cookie(self, cookie):
        return None

    def refresh(self):
        self.refreshes += 1

    def quit(self):
        self.closed = True


INTERACTIVE_STATE = {
    'ready': 'complete', 'title': 'Just a moment...',
    'text': 'Verify you are human', 'resources': 3,
    'interactive': True, 'controls': ['iframe'],
}
LOADING_STATE = {
    'ready': 'complete', 'title': 'Just a moment...',
    'text': 'Just a moment', 'resources': 1,
    'interactive': False, 'controls': [],
}


def _request(port, method, path, payload=None):
    connection = http.client.HTTPConnection('127.0.0.1', port, timeout=5)
    try:
        body = None
        headers = {}
        if payload is not None:
            body = json.dumps(payload).encode('utf-8')
            headers['Content-Type'] = 'application/json'
        connection.request(method, path, body=body, headers=headers)
        response = connection.getresponse()
        raw = response.read()
        data = json.loads(raw.decode('utf-8')) if raw else None
        return response.status, data
    finally:
        connection.close()


def _post(port, path, payload) -> dict:
    data = _request(port, 'POST', path, payload)[1]
    return data if isinstance(data, dict) else {}


def _get(port, path) -> tuple[int, dict]:
    status, data = _request(port, 'GET', path)
    return status, data if isinstance(data, dict) else {}


def _delete(port, path) -> dict:
    data = _request(port, 'DELETE', path)[1]
    return data if isinstance(data, dict) else {}


class BridgeScopeContractTests(unittest.TestCase):
    def setUp(self):
        self.drivers = []
        self.lock = threading.Lock()
        self.manager = browser_manager.BrowserManager(
            driver_factory=self._factory, desktop_lock=self.lock)
        self._saved_manager = BRIDGE.browser_manager
        BRIDGE.browser_manager = self.manager  # type: ignore[attr-defined]
        BRIDGE._BRIDGE_TOKENS.clear()
        self.server = BRIDGE.make_server('127.0.0.1', 0)
        self.port = int(self.server.server_address[1])
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    def tearDown(self):
        self.manager.shutdown()
        self.server.shutdown()
        self.server.server_close()
        self.thread.join(timeout=5)
        BRIDGE.browser_manager = self._saved_manager  # type: ignore[attr-defined]
        BRIDGE._BRIDGE_TOKENS.clear()

    def _factory(self, proxy):
        raise AssertionError('factory must be replaced per test')

    def _use_driver(self, pages, state):
        driver = ScriptedDriver(pages, state)
        self.drivers.append(driver)
        self.manager.driver_factory = lambda proxy: driver
        return driver

    @staticmethod
    def _go_scope_match(session, scope):
        """Go's discovery.VerificationRegistry.scopeSession equality."""
        return session.get('scope') == scope

    def _wait_session(self, predicate, timeout=5.0):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            for session in self.manager.status():
                if predicate(session):
                    return session
            time.sleep(0.02)
        self.fail(f'session condition not reached: {self.manager.status()}')

    def test_legacy_go_payload_hides_the_waiting_session_from_go(self):
        # A challenge that shows a visible verification control: Cloudflare
        # wants the operator (or a click). The browser sits in phase=waiting
        # with needs_interaction=true while the Go record stays blind.
        self._use_driver([CHALLENGE], INTERACTIVE_STATE)
        scope = 'discovery:' + 'a' * 24
        # Go's ScopeManager owns the token; the bridge process never saw a
        # Python scope record for it before ensure_scope runs.
        capability = 'bridge-legacy-capability'
        # Exact Go HTTPBrowserBackend payload before the fix: no scope field.
        reply = _post(self.port, '/internal/browser/fetch', {
            'token': capability, 'url': 'https://www.javdb.com/rankings/weekly',
            'timeout': 30, 'cookies': {}, 'proxy': '',
        })
        self.assertTrue(reply['job_id'])
        session = self._wait_session(
            lambda item: item.get('phase') == 'waiting' and item.get('needs_interaction'))
        expected_hash = 'go-' + hashlib.sha256(capability.encode('utf-8')).hexdigest()[:16]
        self.assertEqual(session['scope'], expected_hash)
        self.assertFalse(self._go_scope_match(session, scope),
                         'token-derived bridge label must not match the verification scope')
        # Go therefore reports state=waiting with empty phase/session_id and
        # needs_interaction=false: no "在验证中心打开" entry for the operator.
        self.assertEqual(session['needs_interaction'], True)
        self.assertTrue(session['viewable'])
        _delete(self.port, f'/internal/browser/sessions/{session["id"]}')

    def test_scoped_go_payload_surfaces_the_session_and_closes_by_scope(self):
        self._use_driver([CHALLENGE], INTERACTIVE_STATE)
        scope = 'discovery:' + 'b' * 24
        capability = 'bridge-scoped-capability'
        reply = _post(self.port, '/internal/browser/fetch', {
            'token': capability, 'url': 'https://www.javdb.com/rankings/weekly',
            'timeout': 30, 'cookies': {}, 'proxy': '', 'scope': scope,
        })
        self.assertTrue(reply['job_id'])
        session = self._wait_session(
            lambda item: item.get('phase') == 'waiting' and item.get('needs_interaction'))
        self.assertEqual(session['scope'], scope)
        self.assertTrue(self._go_scope_match(session, scope))
        self.assertTrue(session['needs_interaction'])
        # CloseScope(rec.Scope) now closes the browser session by name, without
        # waiting for the 30s token probe reaper.
        _post(self.port, '/internal/browser/scopes/close', {'scope': scope})
        closed = self._wait_session(lambda item: item['id'] == session['id']
                                    and item.get('phase') in ('ended', 'failed'))
        self.assertEqual(closed['terminal_reason'], 'scope_closed')

    def test_challenge_that_clears_by_itself_completes_without_interaction(self):
        # Control: when the challenge page really resolves to the board, the
        # same bridge job finishes with the page (no operator needed).
        self._use_driver([CHALLENGE, BOARD], LOADING_STATE)
        scope = 'discovery:' + 'c' * 24
        capability = 'bridge-autopass-capability'
        reply = _post(self.port, '/internal/browser/fetch', {
            'token': capability, 'url': 'https://www.javdb.com/rankings/weekly',
            'timeout': 30, 'cookies': {}, 'proxy': '', 'scope': scope,
        })
        job_id = reply['job_id']
        deadline = time.monotonic() + 5
        state = {}
        while time.monotonic() < deadline:
            status, state = _get(
                self.port, f'/internal/browser/result/{job_id}?token={capability}')
            self.assertEqual(status, 200)
            if state.get('state') != 'pending':
                break
            time.sleep(0.02)
        self.assertEqual(state.get('state'), 'done', state)
        result = state['result']
        self.assertEqual(result['status'], 200)
        self.assertIn('ABC-001', result['response'])


    def test_static_challenge_without_controls_stalls_into_waiting(self):
        # Category (c)-shaped local control: the browser gets a challenge page
        # that never changes and shows no operable control (Cloudflare refuses
        # the automated browser). PageWatch keeps loading until
        # CHALLENGE_NO_PROGRESS_WINDOW, then reports stalled -> phase=waiting.
        # With the scope contract fixed an operator can open the window; without
        # it the Go record never shows this state.
        saved_window = browser_manager.CHALLENGE_NO_PROGRESS_WINDOW
        browser_manager.CHALLENGE_NO_PROGRESS_WINDOW = 0.3
        self.addCleanup(setattr, browser_manager, 'CHALLENGE_NO_PROGRESS_WINDOW', saved_window)
        driver = self._use_driver([CHALLENGE], LOADING_STATE)
        scope = 'discovery:' + 'd' * 24
        capability = 'bridge-stalled-capability'
        reply = _post(self.port, '/internal/browser/fetch', {
            'token': capability, 'url': 'https://www.missav.example/rankings/daily',
            'timeout': 20, 'cookies': {}, 'proxy': '', 'scope': scope,
        })
        self.assertTrue(reply['job_id'])
        session = self._wait_session(
            lambda item: item.get('phase') == 'waiting' and item.get('needs_interaction'),
            timeout=5.0)
        self.assertEqual(session['scope'], scope)
        self.assertEqual(driver._reads > 1, True, 'the watch polled the static page')
        result = _delete(self.port, f'/internal/browser/sessions/{session["id"]}')
        self.assertTrue(result.get('ok'))

    def test_bridge_scope_normalization_falls_back_to_token_hash(self):
        self.manager.driver_factory = lambda proxy: ScriptedDriver([BOARD], LOADING_STATE)
        BRIDGE.ensure_scope('scope-capability', 'discovery:valid-scope')
        self.assertEqual(self.manager.scopes['scope-capability']['scope'], 'discovery:valid-scope')
        # A control character is not a valid scope label; the existing record
        # is kept and a fresh token falls back to the token-derived label.
        BRIDGE.ensure_scope('scope-capability', 'bad\x01scope')
        self.assertEqual(self.manager.scopes['scope-capability']['scope'], 'discovery:valid-scope')
        BRIDGE.ensure_scope('fallback-capability', '')
        self.assertEqual(self.manager.scopes['fallback-capability']['scope'],
                         BRIDGE._bridge_scope_label('fallback-capability'))


if __name__ == '__main__':
    unittest.main()
