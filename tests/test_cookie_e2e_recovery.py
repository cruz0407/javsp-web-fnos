"""Real Chromium/app recovery checks for the 171-C cookie fixture.

Each case starts a verification through the product API, lets a real isolated
browser receive the fixture's challenge page, and performs the operator click
inside that browser. Nothing logs Cookie values, tokens or page bodies. The
browser profile is private per driver and the fixture is local.
"""
from __future__ import annotations

import os
import shutil
import socket
import tempfile
import threading
import time
import unittest
from pathlib import Path

import requests
import uvicorn

ROOT = Path(__file__).resolve().parents[1]
_TEMP_ROOT = tempfile.TemporaryDirectory(prefix='javsp-cookie-recovery-')
os.environ.update({
    'JAVSP_WEB_DATA_DIR': _TEMP_ROOT.name,
    'JAVSP_VENDOR_DIR': str(ROOT / 'vendor' / 'JavSP'),
    'JAVSP_FNOS_BRIDGE_ENABLED': '0',
    'JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE': '0',
    'JAVSP_FNOS_MEDIA_DIRS': ':',
    'JAVSP_FNOS_PATH_MAP': '',
    'JAVSP_WEB_HEALTH_AUTO_PROBE': '0',
})

from javsp_web import browser_manager, discovery, discovery_api, storage

_ROOTS_MATCH = Path(storage.DATA_DIR).resolve() == Path(_TEMP_ROOT.name).resolve()
manager = browser_manager.manager


def free_port() -> int:
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        return sock.getsockname()[1]


def chrome_binary():
    return (os.environ.get('JAVSP_GOOGLE_CHROMIUM') or shutil.which('chromium')
            or shutil.which('chromium-browser') or shutil.which('google-chrome')
            or (r'C:\Program Files\Google\Chrome\Application\chrome.exe'
                if os.path.exists(r'C:\Program Files\Google\Chrome\Application\chrome.exe') else ''))


@unittest.skipUnless(chrome_binary(), 'isolated Chromium not available')
@unittest.skipUnless(_ROOTS_MATCH, 'run this isolated browser suite in its own pytest process')
class CookieRecoveryBrowserTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.port = free_port()
        cls.base = f'http://127.0.0.1:{cls.port}'
        cls.temp = _TEMP_ROOT
        cls.profiles = []
        os.environ['MANUAL_ACCEPTANCE_BASE'] = cls.base
        from tests.manual_acceptance_app import make_app
        cls.app = make_app(cls.port, Path(cls.temp.name))
        cls.server = uvicorn.Server(uvicorn.Config(cls.app, host='127.0.0.1', port=cls.port,
                                                   log_level='warning'))
        cls.thread = threading.Thread(target=cls.server.run, daemon=True)
        cls.thread.start()
        deadline = time.monotonic() + 30
        while time.monotonic() < deadline:
            try:
                if requests.get(cls.base + '/health', timeout=1).ok:
                    break
            except requests.RequestException:
                pass
            time.sleep(.1)
        else:
            raise RuntimeError('cookie recovery fixture did not start')

        binary = chrome_binary()

        def headless_driver(proxy):
            from selenium import webdriver
            from selenium.webdriver.chrome.options import Options
            from selenium.webdriver.chrome.service import Service
            options = Options()
            options.binary_location = binary
            for argument in ('--headless=new', '--no-sandbox', '--disable-dev-shm-usage',
                             '--disable-gpu', '--window-size=1440,900'):
                options.add_argument(argument)
            profile = tempfile.mkdtemp(prefix='javsp-cookie-driver-')
            cls.profiles.append(profile)
            options.add_argument('--user-data-dir=' + profile)
            if proxy:
                options.add_argument('--proxy-server=' + proxy)
            driver_binary = (shutil.which('chromedriver') or shutil.which('chromium-driver')
                             or shutil.which('chromedriver.exe'))
            kwargs = {'options': options}
            if driver_binary:
                kwargs['service'] = Service(executable_path=driver_binary)
            driver = webdriver.Chrome(**kwargs)
            driver.set_page_load_timeout(15)
            return driver

        manager.driver_factory = headless_driver
        discovery_api.manual_manager = manager
        cls.admin = requests.Session()
        cls.admin2 = requests.Session()
        for session, username in ((cls.admin, 'accept-admin'), (cls.admin2, 'accept-admin2')):
            login = session.post(cls.base + '/api/auth/login',
                                 json={'username': username, 'password': 'accept-pass'}, timeout=5)
            assert login.status_code == 200, login.text

    @classmethod
    def tearDownClass(cls):
        cls.server.should_exit = True
        cls.thread.join(timeout=5)
        for profile in cls.profiles:
            shutil.rmtree(profile, True)

    def tearDown(self):
        # Stop any verification the test failed to finish and let the single
        # browser lease return before the next case resets the fixture.
        with discovery_api._ranking_verification_lock:
            records = list(discovery_api._ranking_verifications.values())
        for record in records:
            if record['state'] not in discovery_api._RANKING_VERIFICATION_TERMINAL:
                try:
                    self.admin.delete(self.base + '/api/discovery/rankings/verification/'
                                      + record['id'], timeout=5)
                except requests.RequestException:
                    record['cancel'].set()
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline and manager.status():
            time.sleep(.1)
        try:
            self.admin.post(self.base + '/__cookie/scenario',
                            json={'scenario': 'normal', 'reset': True}, timeout=5)
        except requests.RequestException:
            pass

    def reset(self, scenario='normal', keep_sessions=False):
        response = self.admin.post(self.base + '/__cookie/scenario',
                                   json={'scenario': scenario, 'reset': True,
                                         'keep_sessions': keep_sessions}, timeout=5)
        self.assertEqual(response.status_code, 200, response.text)
        return self.admin.get(self.base + '/__cookie/state', timeout=5).json()

    def station(self):
        response = self.admin.get(self.base + '/__cookie/state', timeout=5)
        self.assertEqual(response.status_code, 200, response.text)
        return response.json()

    def start(self, session=None):
        response = (session or self.admin).post(self.base + '/api/discovery/rankings/verification',
                                                json={'source': 'javlibrary_top', 'period': 'monthly', 'confirmed': True},
                                                timeout=5)
        self.assertEqual(response.status_code, 202, response.text)
        return response.json()['id']

    def wait_waiting(self, verification_id=None, timeout=20):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            state = self.admin.get(self.base + '/__accept/state', timeout=5).json()
            rows = state.get('sessions') or []
            if any(row.get('status') == 'waiting' and str(row.get('scope', '')).startswith('discovery:')
                   for row in rows):
                return True
            if verification_id:
                current = self.admin.get(self.base + '/api/discovery/rankings/verification/'
                                         + verification_id, timeout=5).json()
                if current.get('state') in ('failed', 'expired', 'cancelled'):
                    self.fail(f"verification ended before waiting: {current.get('state')}:"
                              f"{current.get('error_code')}:{str(current.get('error'))[:160]}")
            time.sleep(.1)
        rows = self.admin.get(self.base + '/__accept/state', timeout=5).json().get('verification') or []
        self.fail(f'verification session never reached waiting: {rows}')

    def wait_terminal(self, verification_id, timeout=25):
        deadline = time.monotonic() + timeout
        last = None
        while time.monotonic() < deadline:
            last = self.admin.get(self.base + '/api/discovery/rankings/verification/'
                                  + verification_id, timeout=5).json()
            if last['state'] in ('done', 'failed', 'expired', 'cancelled'):
                return last
            time.sleep(.1)
        self.fail(f'verification never reached terminal: {last}')

    def operator_click(self):
        deadline = time.monotonic() + 15
        while time.monotonic() < deadline:
            driver = manager.driver
            if driver is not None:
                try:
                    driver.find_element('id', 'cookie-accept').click()
                    return
                except Exception:
                    pass
            time.sleep(.1)
        self.fail('operator click target was not available in the remote browser')

    def wait_clicks(self, count=1, timeout=10):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if self.station()['clicks'] >= count:
                return
            time.sleep(.1)
        self.fail('fixture operator click was not observed')

    def assert_round_written(self, state, marker):
        prefix = f'R{marker}-'
        full = (state['complete_first'].startswith(prefix) and state['complete_count'] == 50)
        partial = (state['snapshot_first'].startswith(prefix) and state['snapshot_count'] == 25
                   and state['complete_first'] == 'OLD-001' and state['complete_count'] == 25)
        self.assertTrue(full or partial,
                        f'round {marker} must be written as full 50 or a partial 25 snapshot, '
                        f'got complete={state["complete_count"]} snapshot={state["snapshot_count"]}')

    def old_board_intact(self, marker):
        state = self.station()
        self.assertEqual(state['complete_first'], 'OLD-001')
        self.assertEqual(state['complete_count'], 25)
        self.assertEqual(state['snapshot_count'], 0, f'no round {marker} snapshot may be written')
        chart = self.admin.get(self.base + '/api/discovery/rankings',
                               params={'source': 'javlibrary_top', 'period': 'monthly'},
                               timeout=10).json()
        self.assertEqual([row['code'] for row in chart['items'][:2]], ['OLD-001', 'OLD-002'])

    def test_invalid_expired_and_still_challenge_keep_old_board_and_retry(self):
        for scenario in ('reject_cookie', 'expired_cookie', 'still_challenge'):
            with self.subTest(scenario):
                state = self.reset(scenario)
                vid = self.start()
                self.wait_waiting()
                self.operator_click()
                self.wait_clicks()
                time.sleep(.4)
                self.old_board_intact(state['marker'])
                cancelled = self.admin.delete(self.base + '/api/discovery/rankings/verification/'
                                              + vid, timeout=5).json()
                self.assertEqual(cancelled['state'], 'cancelled')
                retry = self.start()
                self.assertNotEqual(retry, vid)
                self.wait_waiting()
                self.assertEqual(self.admin.delete(self.base + '/api/discovery/rankings/verification/'
                                                   + retry, timeout=5).json()['state'], 'cancelled')

    def test_empty_page_and_connection_drop_fail_then_retry_succeeds(self):
        state = self.reset('empty')
        vid = self.start()
        self.wait_waiting()
        self.operator_click()
        terminal = self.wait_terminal(vid)
        self.assertEqual(terminal['state'], 'failed')
        self.assertEqual(terminal['error_code'], 'not_indexed')
        self.old_board_intact(state['marker'])

        state = self.reset('connection_drop')
        vid = self.start()
        self.wait_waiting()
        self.operator_click()
        terminal = self.wait_terminal(vid)
        self.assertEqual(terminal['state'], 'failed')
        self.assertIn(terminal['error_code'], ('verify_failed', 'not_indexed', 'empty'))
        self.old_board_intact(state['marker'])

        state = self.reset('normal')
        vid = self.start()
        self.wait_waiting()
        self.operator_click()
        terminal = self.wait_terminal(vid)
        self.assertEqual(terminal['state'], 'done', terminal)
        after = self.station()
        self.assert_round_written(after, state['marker'])
        if after['complete_first'].startswith(f"R{state['marker']}-"):
            self.assertEqual(after['complete_count'], 50)
            self.assertEqual(after['snapshot_count'], 0)
        else:
            self.assertEqual(after['complete_first'], 'OLD-001',
                             'a partial first page must not overwrite the complete board')

    def test_cancel_before_click_and_cancelled_delayed_response_never_write(self):
        state = self.reset('normal')
        vid = self.start()
        self.wait_waiting()
        cancelled = self.admin.delete(self.base + '/api/discovery/rankings/verification/'
                                      + vid, timeout=5).json()
        self.assertEqual(cancelled['state'], 'cancelled')
        self.assertEqual(self.station()['clicks'], 0)
        self.old_board_intact(state['marker'])

        state = self.reset('delay')
        vid = self.start()
        self.wait_waiting()
        self.operator_click()
        self.wait_clicks()
        cancelled = self.admin.delete(self.base + '/api/discovery/rankings/verification/'
                                      + vid, timeout=5).json()
        self.assertEqual(cancelled['state'], 'cancelled')
        time.sleep(1.6)
        self.assertEqual(self.station()['snapshot_count'], 0)
        self.old_board_intact(state['marker'])
        terminal = self.admin.get(self.base + '/api/discovery/rankings/verification/'
                                  + vid, timeout=5).json()
        self.assertEqual(terminal['state'], 'cancelled')

    def test_cross_user_cookie_isolation_and_board_switch_late_result(self):
        # Admin 1 completes a real verification; the fixture keeps its issued
        # sessions across the next reset to detect a browser context reused by
        # another administrator.
        first = self.reset('normal')
        vid = self.start()
        self.wait_waiting()
        self.operator_click()
        self.assertEqual(self.wait_terminal(vid)['state'], 'done')
        self.assert_round_written(self.station(), first['marker'])

        second = self.reset('normal', keep_sessions=True)
        vid2 = self.start(self.admin2)
        self.wait_waiting()
        self.assertEqual(self.station()['clicks'], 0, 'admin2 must not receive admin1 cookie automatically')
        events = self.station()['events']
        self.assertTrue(any(event['cookie_state'] == 'missing' and event['status'] == 403
                            for event in events),
                        'admin2 must start from a cookie-less challenge')
        self.assertEqual(self.station()['snapshot_count'], 0)
        self.assertEqual(self.admin2.delete(self.base + '/api/discovery/rankings/verification/'
                                            + vid2, timeout=5).json()['state'], 'cancelled')

        # A pending JavLibrary verification completes late while JavDB daily
        # is the active board; the other board must stay untouched.
        state = self.reset('normal')
        vid3 = self.start()
        self.wait_waiting()
        javdb_before = self.admin.get(self.base + '/api/discovery/rankings',
                                      params={'source': 'javdb', 'period': 'daily'}, timeout=10).json()
        self.assertEqual(javdb_before['error_code'], 'challenge')
        self.operator_click()
        self.assertEqual(self.wait_terminal(vid3)['state'], 'done')
        self.assert_round_written(self.station(), state['marker'])
        javdb_after = self.admin.get(self.base + '/api/discovery/rankings',
                                     params={'source': 'javdb', 'period': 'daily'}, timeout=10).json()
        self.assertEqual(javdb_after['error_code'], 'challenge')
        self.assertFalse(any(str(row.get('code', '')).startswith(f"R{state['marker']}-")
                             for row in javdb_after.get('items') or []))


if __name__ == '__main__':
    unittest.main()
