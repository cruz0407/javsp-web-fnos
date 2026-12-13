"""The isolated acceptance fixture itself must classify and run headless-first.

The desktop part of route E runs in the container image; this test keeps the
fixture honest on any machine: the challenge document is a challenge for the
production classifier, the recovered board parses, and the discovery API turns
the fixture's 403 into the same verification offer the UI shows.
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

ROOT = Path(__file__).resolve().parents[1]


def free_port() -> int:
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        return sock.getsockname()[1]


class ManualAcceptanceFixtureTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.port = free_port()
        cls.base = f'http://127.0.0.1:{cls.port}'
        cls.temp = tempfile.TemporaryDirectory(prefix='javsp-accept-test-')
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
            raise RuntimeError('acceptance fixture did not start')
        cls.session = requests.Session()
        login = cls.session.post(cls.base + '/api/auth/login',
                                 json={'username': 'accept-admin', 'password': 'accept-pass'}, timeout=5)
        assert login.status_code == 200, login.text

    @classmethod
    def tearDownClass(cls):
        cls.process.terminate()
        try:
            cls.process.wait(timeout=10)
        finally:
            cls.temp.cleanup()

    def test_challenge_then_board(self):
        first = requests.get(self.base + '/__verify/rankings?p=monthly', timeout=5)
        self.assertEqual(first.status_code, 403)
        self.assertEqual(first.headers.get('cf-mitigated'), 'challenge')
        self.assertIn('Just a moment', first.text)
        self.assertIn('/cdn-cgi/challenge-platform/', first.text)
        from javsp_web import discovery
        self.assertTrue(discovery.is_challenge_page(first.text))
        original = requests.get(self.base + '/__verify/rankings?p=monthly', timeout=5,
                                cookies={'accept_ok': 'rankings'})
        self.assertEqual(original.status_code, 200)
        rows = discovery.parse_javdb(original.text, ranked=True)
        self.assertEqual([row['code'] for row in rows], ['SHKD-916'])
        original_url = discovery.ranking_page_url
        discovery.ranking_page_url = lambda source, period, page=1: (
            f'{self.base}/__verify/rankings?p={period}')
        try:
            self.assertTrue(discovery.verified_url_matches(
                'javdb', 'monthly', 1, self.base + '/__verify/rankings?p=monthly'))
        finally:
            discovery.ranking_page_url = original_url
        with self.assertRaises(discovery.SourceError):
            discovery.parse_ranking_page('javdb', 'monthly', first.text)

    def test_film_fixture_matches_the_crawler_extractor(self):
        page = requests.get(self.base + '/__verify/plain/SHKD-916', timeout=5)
        self.assertEqual(page.status_code, 200)
        match = __import__('re').search(
            r'<div id="accept-plot" data-code="([^"]+)">([^<]+)</div>', page.text)
        self.assertIsNotNone(match, 'the acceptance crawler regex must match its own fixture')
        self.assertEqual(match.group(1), 'SHKD-916')
        self.assertIn('同步简介', match.group(2))

    def test_discovery_api_offers_the_verification_entry(self):
        response = self.session.get(self.base + '/api/discovery/rankings',
                                    params={'source': 'javdb', 'period': 'monthly'}, timeout=10)
        self.assertEqual(response.status_code, 200, response.text)
        chart = response.json()
        self.assertEqual(chart['error_code'], 'challenge')
        self.assertTrue(chart['verification']['available'])
        self.assertEqual(chart['verification']['host'], f'127.0.0.1')
        self.assertIn('/__verify/rankings', chart['verification']['url'])

    def test_copy_fixture_requires_admin_and_a_valid_code(self):
        anonymous = requests.post(self.base + '/__accept/copy', json={'code': 'SHKD-916'}, timeout=5)
        self.assertEqual(anonymous.status_code, 401)
        invalid = self.session.post(self.base + '/__accept/copy', json={'code': '../etc'}, timeout=5)
        self.assertEqual(invalid.status_code, 422)
        started = self.session.post(self.base + '/__accept/copy',
                                    json={'code': 'SHKD-916', 'source': 'plainfix'}, timeout=5)
        self.assertEqual(started.status_code, 200, started.text)
        task_id = started.json()['task_id']
        record = self.session.get(f'{self.base}/__accept/task/{task_id}', timeout=5)
        self.assertEqual(record.status_code, 200)
        self.assertEqual(record.json()['task_type'], 'copy')
        self.assertTrue(Path(record.json()['input_directory'], 'SHKD-916.nfo').is_file())

    def test_acceptance_state_is_administrator_only(self):
        anonymous = requests.get(self.base + '/__accept/state', timeout=5)
        self.assertEqual(anonymous.status_code, 401)
        state = self.session.get(self.base + '/__accept/state', timeout=5)
        self.assertEqual(state.status_code, 200)
        self.assertEqual(set(state.json()) >= {'sessions', 'desktop', 'nfo'}, True)


if __name__ == '__main__':
    unittest.main()