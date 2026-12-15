"""Isolated cookie-challenge fixture checks for 171-C.

The fixture is a local test station, not a real site. It only issues the
same-site HttpOnly session cookie after an explicit operator form POST, and
serves the round-marked JavLibrary board/page 2 only to a valid session. No
test here exports Cookie values, tokens or page bodies.
"""
from __future__ import annotations

import json
import socket
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

import requests

from javsp_web import discovery

ROOT = Path(__file__).resolve().parents[1]


def free_port() -> int:
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        return sock.getsockname()[1]


class CookieFixtureTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.port = free_port()
        cls.base = f'http://127.0.0.1:{cls.port}'
        cls.temp = tempfile.TemporaryDirectory(prefix='javsp-cookie-fixture-')
        cls.process = subprocess.Popen(
            [sys.executable, 'tests/manual_acceptance_app.py', '--port', str(cls.port),
             '--host', '127.0.0.1', '--data-dir', cls.temp.name],
            cwd=ROOT, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
        deadline = time.monotonic() + 40
        while time.monotonic() < deadline:
            try:
                if requests.get(cls.base + '/health', timeout=1).ok:
                    break
            except requests.RequestException:
                pass
            if cls.process.poll() is not None:
                raise RuntimeError(cls.process.stderr.read().decode('utf-8', 'replace'))
            time.sleep(.2)
        else:
            cls.process.kill()
            raise RuntimeError('cookie fixture did not start')
        cls.admin = requests.Session()
        login = cls.admin.post(cls.base + '/api/auth/login',
                               json={'username': 'accept-admin', 'password': 'accept-pass'}, timeout=5)
        assert login.status_code == 200, login.text

    @classmethod
    def tearDownClass(cls):
        cls.process.terminate()
        try:
            cls.process.wait(timeout=10)
        finally:
            cls.temp.cleanup()

    def setUp(self):
        response = self.admin.post(self.base + '/__cookie/scenario',
                                   json={'scenario': 'normal', 'reset': True}, timeout=5)
        self.assertEqual(response.status_code, 200, response.text)

    def station(self):
        response = self.admin.get(self.base + '/__cookie/state', timeout=5)
        self.assertEqual(response.status_code, 200, response.text)
        return response.json()

    def test_old_board_is_preseeded_and_initial_read_stays_challenge(self):
        chart = self.admin.get(self.base + '/api/discovery/rankings',
                               params={'source': 'javlibrary_top', 'period': 'monthly'},
                               timeout=10).json()
        self.assertEqual(chart['error_code'], 'challenge')
        self.assertTrue(chart['stale'])
        self.assertTrue(chart['verification']['available'])
        self.assertEqual([row['code'] for row in chart['items'][:2]], ['OLD-001', 'OLD-002'])
        state = self.station()
        self.assertEqual(state['complete_first'], 'OLD-001')
        self.assertEqual(state['complete_count'], 25)
        self.assertEqual(state['snapshot_count'], 0)
        self.assertTrue(any(event['cookie_state'] == 'missing' and event['status'] == 403
                            for event in state['events']),
                        'the initial read must hit the station without a cookie')

    def test_stall_no_control_scenario_is_a_challenge_without_actionable_controls(self):
        response = self.admin.post(self.base + '/__cookie/scenario',
                                   json={'scenario': 'stall_no_control', 'reset': True}, timeout=5)
        self.assertEqual(response.status_code, 200, response.text)
        page = self.admin.get(self.base + '/__cookie/rankings?mode=1&page=1', timeout=5)
        self.assertEqual(page.status_code, 403)
        self.assertEqual(page.headers.get('cf-mitigated'), 'challenge')
        self.assertTrue(discovery.is_challenge_page(page.text))
        for marker in ('<button', '<form', 'type="password"', '<select', '<textarea'):
            self.assertNotIn(marker, page.text.lower())
        state = self.station()
        self.assertEqual(state['events'][-1]['note'], 'stall_no_control')

    def test_only_the_operator_click_issues_an_httponly_same_site_cookie(self):
        session = requests.Session()
        challenge = session.get(self.base + '/__cookie/rankings?mode=1&page=1', timeout=5)
        self.assertEqual(challenge.status_code, 403)
        self.assertEqual(challenge.headers.get('cf-mitigated'), 'challenge')
        self.assertNotIn('Set-Cookie', challenge.headers)
        self.assertIn('Just a moment', challenge.text)
        self.assertTrue(discovery.is_challenge_page(challenge.text))
        self.assertIn('/__cookie/accept', challenge.text)

        click = session.post(self.base + '/__cookie/accept', allow_redirects=False, timeout=5)
        self.assertEqual(click.status_code, 303)
        cookie_header = click.headers.get('Set-Cookie', '')
        self.assertIn('HttpOnly', cookie_header)
        self.assertIn('SameSite=lax', cookie_header)
        self.assertTrue(click.headers.get('Location', '').endswith('/__cookie/rankings?mode=1&page=1'))

        page1 = session.get(click.headers['Location'], timeout=5)
        self.assertEqual(page1.status_code, 200, page1.text[:200])
        marker = self.station()['marker']
        rows = discovery.parse_ranking_page('javlibrary_top', 'monthly', page1.text, 1)
        self.assertEqual(len(rows), 25)
        self.assertEqual(rows[0]['code'], f'R{marker}-001')
        self.assertEqual(rows[-1]['code'], f'R{marker}-025')
        self.assertIn(marker, rows[0]['title'])

        page2 = session.get(self.base + '/__cookie/rankings?mode=1&page=2', timeout=5)
        self.assertEqual(page2.status_code, 200)
        rows2 = discovery.parse_ranking_page('javlibrary_top', 'monthly', page2.text, 2)
        self.assertEqual((rows2[0]['code'], rows2[-1]['code']),
                         (f'R{marker}-026', f'R{marker}-050'))
        page3 = session.get(self.base + '/__cookie/rankings?mode=1&page=3', timeout=5)
        self.assertEqual(page3.status_code, 200)
        self.assertEqual(discovery.parse_javlibrary(page3.text, 'javlibrary_top', 50), [])

        state = self.station()
        self.assertGreaterEqual(state['clicks'], 1)
        self.assertEqual([(event['page'], event['cookie_state'], event['status'])
                          for event in state['events'][-3:]],
                         [(1, 'valid', 200), (2, 'valid', 200), (3, 'valid', 200)])
        # State/evidence never includes the HttpOnly session value or page body.
        cookie_value = session.cookies.get('jv_round_session')
        self.assertTrue(cookie_value)
        serialized = json.dumps(state, ensure_ascii=False)
        self.assertNotIn(cookie_value, serialized)
        self.assertNotIn('videothumblist', serialized)

    def test_missing_invalid_expired_and_still_challenge_requests_never_return_a_board(self):
        for scenario, expected in (
            ('reject_cookie', 'invalid'),
            ('expired_cookie', 'expired'),
            ('still_challenge', 'valid'),
        ):
            with self.subTest(scenario):
                self.admin.post(self.base + '/__cookie/scenario',
                                json={'scenario': scenario, 'reset': True}, timeout=5)
                session = requests.Session()
                first = session.get(self.base + '/__cookie/rankings?mode=1&page=1', timeout=5)
                self.assertEqual(first.status_code, 403)
                click = session.post(self.base + '/__cookie/accept', allow_redirects=False, timeout=5)
                self.assertEqual(click.status_code, 303)
                page = session.get(click.headers['Location'], timeout=5)
                self.assertEqual(page.status_code, 403)
                self.assertEqual(page.headers.get('cf-mitigated'), 'challenge')
                event = self.station()['events'][-1]
                self.assertEqual((event['page'], event['status']), (1, 403))
                if scenario != 'still_challenge':
                    self.assertEqual(event['cookie_state'], expected)
                self.assertNotIn('videothumblist', page.text)

    def test_empty_board_and_expired_second_page_keep_the_old_complete_board(self):
        session = requests.Session()
        self.admin.post(self.base + '/__cookie/scenario',
                        json={'scenario': 'empty', 'reset': True}, timeout=5)
        click = session.post(self.base + '/__cookie/accept', allow_redirects=False, timeout=5)
        empty = session.get(click.headers['Location'], timeout=5)
        self.assertEqual(empty.status_code, 200)
        self.assertEqual(discovery.parse_javlibrary(empty.text, 'javlibrary_top', 0), [])
        self.assertIn('videothumblist', empty.text)

        session = requests.Session()
        self.admin.post(self.base + '/__cookie/scenario',
                        json={'scenario': 'expire_after_first', 'reset': True}, timeout=5)
        click = session.post(self.base + '/__cookie/accept', allow_redirects=False, timeout=5)
        page1 = session.get(click.headers['Location'], timeout=5)
        self.assertEqual(page1.status_code, 200)
        page2 = session.get(self.base + '/__cookie/rankings?mode=1&page=2', timeout=5)
        self.assertEqual(page2.status_code, 403)
        self.assertEqual(page2.headers.get('cf-mitigated'), 'challenge')
        self.assertEqual(self.station()['complete_first'], 'OLD-001')

    def test_page_two_requires_the_same_valid_session(self):
        anonymous = requests.get(self.base + '/__cookie/rankings?mode=1&page=2', timeout=5)
        self.assertEqual(anonymous.status_code, 403)
        self.assertEqual(anonymous.headers.get('cf-mitigated'), 'challenge')
        session = requests.Session()
        click = session.post(self.base + '/__cookie/accept', allow_redirects=False, timeout=5)
        self.assertEqual(click.status_code, 303)
        page2 = session.get(self.base + '/__cookie/rankings?mode=1&page=2', timeout=5)
        self.assertEqual(page2.status_code, 200)
        marker = self.station()['marker']
        rows2 = discovery.parse_ranking_page('javlibrary_top', 'monthly', page2.text, 2)
        self.assertEqual(rows2[0]['code'], f'R{marker}-026')


if __name__ == '__main__':
    unittest.main()
