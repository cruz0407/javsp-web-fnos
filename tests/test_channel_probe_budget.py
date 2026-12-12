"""Controlled HTTP probes for the two-layer channel-health budget."""
from __future__ import annotations

import os
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest.mock import patch

import yaml

from javsp_web import source_health, storage


TITLE = 'BUDGET-001 Real Title'


class _Target(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def _send(self, status: int, body: str, headers: dict | None = None):
        payload = body.encode('utf-8')
        self.send_response(status)
        for name, value in (headers or {}).items():
            self.send_header(name, value)
        self.send_header('Content-Type', 'text/html; charset=utf-8')
        self.send_header('Content-Length', str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def do_GET(self):
        if self.path == '/slow':
            time.sleep(0.5)
            self._send(200, f'<html><title>{TITLE}</title></html>')
        elif self.path == '/too-slow':
            time.sleep(3.5)
            self._send(200, f'<html><title>{TITLE}</title></html>')
        elif self.path == '/fail':
            self._send(500, '<html><title>broken</title></html>')
        elif self.path == '/challenge':
            self._send(403, '<html><title>Just a moment...</title><p>cloudflare</p></html>',
                       {'cf-mitigated': 'challenge'})
        else:
            self._send(404, '<html><title>missing</title></html>')


class ProbeBudgetIntegrationTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = ThreadingHTTPServer(('127.0.0.1', 0), _Target)
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()
        cls.base_url = f'http://127.0.0.1:{cls.server.server_port}'

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()
        cls.thread.join(timeout=2)

    def setUp(self):
        self.addCleanup(patch.stopall)
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        previous = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(previous):
                patch.object(storage, name, root / value.relative_to(previous)).start()
        source_health.reset_all()
        self.crawlers = storage.CUSTOM_CRAWLERS_DIR
        self.crawlers.mkdir(parents=True, exist_ok=True)
        (self.crawlers / 'probefixture.py').write_text(
            'import os\n'
            'from javsp.web.base import request_get, resp2html\n'
            'def parse_data(movie):\n'
            '    response = request_get(os.environ["PROBE_FIXTURE_URL"])\n'
            '    html = resp2html(response)\n'
            '    movie.title = (html.xpath("//title/text()") or [""])[0].strip()\n',
            encoding='utf-8',
        )
        config = yaml.safe_load((storage.VENDOR_DIR / 'config.yml').read_text(encoding='utf-8'))
        config['network'].update({
            'timeout': 'PT3S', 'retry': 1, 'flaresolverr_enabled': False,
            'manual_browser_enabled': False,
        })
        config['crawler']['selection']['normal'] = ['probefixture']
        self.config = storage.DATA_DIR / 'probe.yml'
        self.config.parent.mkdir(parents=True, exist_ok=True)
        self.config.write_text(yaml.safe_dump(config, allow_unicode=True), encoding='utf-8')
        self.addCleanup(patch.stopall)

    def probe(self, path: str, *, deadline: float = 3, force: bool = True,
              timeout: float = 3) -> dict:
        with patch.dict(os.environ, {'PROBE_FIXTURE_URL': self.base_url + path}):
            return source_health.probe_source(
                'probefixture', config_path=self.config, timeout=timeout, deadline=deadline,
                force=force,
            )

    def test_slow_but_successful_request_is_healthy(self):
        started = time.monotonic()
        row = self.probe('/slow')
        self.assertLess(time.monotonic() - started, 3)
        self.assertEqual(row['status'], 'ok')
        self.assertEqual(row['breaker'], 'closed')

    def test_probe_budget_exhaustion_is_inconclusive_not_timeout(self):
        started = time.monotonic()
        row = self.probe('/too-slow')
        self.assertGreaterEqual(time.monotonic() - started, 2.9)
        self.assertEqual(row['status'], 'inconclusive')
        self.assertIn('预算', row['reason'])
        self.assertEqual(row['consecutive_failures'], 0)
        self.assertEqual(row['breaker'], 'closed')

    def test_budget_exhaustion_does_not_clear_an_open_breaker(self):
        for _ in range(source_health.FAILURE_THRESHOLD):
            self.probe('/fail')
        before = source_health.overview(include_inactive=True)
        before = next(item for item in before if item['source'] == 'probefixture')
        self.assertEqual(before['breaker'], 'open')
        self.assertEqual(before['consecutive_failures'], 2)

        row = self.probe('/too-slow')
        self.assertEqual(row['status'], 'inconclusive')
        self.assertEqual(row['breaker'], 'open')
        self.assertEqual(row['consecutive_failures'], 2)
        self.assertTrue(source_health.is_skipped('probefixture'))

    def test_real_upstream_failures_still_trip_and_success_recovers(self):
        for _ in range(source_health.FAILURE_THRESHOLD):
            self.probe('/fail')
        tripped = next(item for item in source_health.overview(include_inactive=True)
                       if item['source'] == 'probefixture')
        self.assertEqual(tripped['status'], 'http_error')
        self.assertEqual(tripped['breaker'], 'open')
        self.assertTrue(source_health.is_skipped('probefixture'))

        recovered = self.probe('/slow')
        self.assertEqual(recovered['status'], 'ok')
        self.assertEqual(recovered['breaker'], 'closed')
        self.assertEqual(recovered['consecutive_failures'], 0)
        self.assertFalse(source_health.is_skipped('probefixture'))

    def test_challenge_response_is_a_real_failure_not_inconclusive(self):
        row = self.probe('/challenge')
        self.assertEqual(row['status'], 'challenge_required')
        self.assertEqual(row['consecutive_failures'], 1)
        self.assertEqual(row['breaker'], 'closed')

    def test_child_reports_the_full_budget_and_timing_layers(self):
        with patch.dict(os.environ, {'PROBE_FIXTURE_URL': self.base_url + '/slow'}):
            result = source_health._default_runner(
                'probefixture', self.config, 3, 3)
        self.assertEqual(result['status'], 'ok')
        self.assertEqual(result['budget_ms'], 3000)
        self.assertEqual(result['request_timeout_ms'], 3000)
        self.assertEqual(result['service_wait_ms'], 0)
        self.assertEqual(result['stage'], 'done')
        self.assertEqual(result['sample'], 'IPX-001')
        self.assertTrue(result['module_path'].endswith('probefixture.py'))
        self.assertEqual(len(result['module_sha256']), 64)

    def test_explicit_request_timeout_is_a_channel_failure_not_budget(self):
        config = yaml.safe_load(self.config.read_text(encoding='utf-8'))
        config['network']['timeout'] = 'PT1S'
        self.config.write_text(yaml.safe_dump(config, allow_unicode=True), encoding='utf-8')
        started = time.monotonic()
        row = self.probe('/too-slow', deadline=6, timeout=1)
        self.assertLess(time.monotonic() - started, 4)
        self.assertEqual(row['status'], 'timeout')
        self.assertEqual(row['stage'], 'crawl')
        self.assertEqual(row['consecutive_failures'], 1)
        self.assertEqual(row['breaker'], 'closed')


if __name__ == '__main__':
    unittest.main()
