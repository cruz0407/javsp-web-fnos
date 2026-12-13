"""Two plot-copy tasks run side by side, each with its own preset config.

A source waiting for manual verification holds its task open for up to the
preset's wait; the second task must keep running and must never be charged the
first task's wait, config, or failure.  The stub serves the internal manual
browser endpoint so the wait is a real ``manual_solve`` poll, not a sleep.
"""
from __future__ import annotations

import json
import os
import re
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from javsp_web import movie_copy, storage, tasks

NFO = """<?xml version="1.0" encoding="UTF-8"?>
<movie>
  <title>保留标题 {code}</title>
  <uniqueid type="num" default="true">{code}</uniqueid>
</movie>
"""

FILM = '<html><body><div id="accept-plot" data-code="{code}">隔离验收简介：{code}</div></body></html>'


class ManualStub:
    """Loopback stand-in for the internal manual-browser fetch/result API."""

    def __init__(self):
        self.jobs: dict[str, dict] = {}
        self.counter = 0
        self.lock = threading.Lock()
        self.started = threading.Event()
        stub = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):  # silence the test log
                pass

            def _send(self, payload):
                body = json.dumps(payload).encode('utf-8')
                self.send_response(200)
                self.send_header('Content-Type', 'application/json')
                self.send_header('Content-Length', str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def do_POST(self):
                if self.path != '/api/manual-browser/internal/fetch':
                    self.send_response(404)
                    self.end_headers()
                    return
                length = int(self.headers.get('Content-Length') or 0)
                request = json.loads(self.rfile.read(length) or b'{}')
                with stub.lock:
                    stub.counter += 1
                    job_id = f'job-{stub.counter}'
                    code = re.search(r'([A-Z]{2,6}-\d{2,5})', str(request.get('url') or '')).group(1)
                    stub.jobs[job_id] = {'url': request['url'], 'code': code, 'state': 'pending'}
                stub.started.set()
                self._send({'job_id': job_id})

            def do_GET(self):
                matched = re.fullmatch(r'/api/manual-browser/internal/result/(job-\d+)', self.path)
                if not matched:
                    self.send_response(404)
                    self.end_headers()
                    return
                with stub.lock:
                    job = dict(stub.jobs[matched.group(1)])
                if job['state'] == 'pending':
                    self._send({'state': 'pending'})
                elif job['state'] == 'error':
                    self._send({'state': 'error', 'error': job['error']})
                else:
                    self._send({'state': 'done', 'result': {
                        'response': FILM.format(code=job['code']),
                        'url': f'http://127.0.0.1:{stub.port}/__verify/film/{job["code"]}'}})

            def do_DELETE(self):
                self.send_response(404)
                self.end_headers()

        self.server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.server.daemon_threads = True
        self.port = self.server.server_address[1]
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def base(self) -> str:
        return f'http://127.0.0.1:{self.port}'

    def finish(self, state: str, error: str = '') -> None:
        with self.lock:
            for job in self.jobs.values():
                if job['state'] == 'pending':
                    job['state'], job['error'] = state, error
                    break

    def pending_codes(self) -> list[str]:
        with self.lock:
            return [job['code'] for job in self.jobs.values() if job['state'] == 'pending']

    def close(self) -> None:
        self.server.shutdown()
        self.server.server_close()


def isolated_storage(test: unittest.TestCase) -> Path:
    directory = Path(test.enterContext(tempfile.TemporaryDirectory()))
    previous = storage.DATA_DIR
    for name, value in list(vars(storage).items()):
        if isinstance(value, Path) and value.is_relative_to(previous):
            test.enterContext(patch.object(storage, name, directory / value.relative_to(previous)))
    storage.ensure_seed_data()
    return directory


def crawler(parse):
    return type('FakeCrawler', (), {'parse_data': staticmethod(parse)})()


class CopyConcurrencyTests(unittest.TestCase):
    def setUp(self):
        self.stub = ManualStub()
        self.addCleanup(self.stub.close)
        self.root = isolated_storage(self)
        self.enterContext(patch.dict(os.environ, {
            'JAVSP_WEB_DATA_DIR': str(self.root), 'JAVSP_WEB_PORT': str(self.stub.port)}))
        tasks._cancelled_tasks.clear()
        tasks._deleted_tasks.clear()
        tasks._logs.clear()
        self.configs = {
            'preset-a': {'network': {'proxy_server': 'http://127.0.0.1:8118'}},
            'preset-b': {'network': {'proxy_server': 'http://127.0.0.1:9119'}},
        }
        self.enterContext(patch.object(movie_copy, '_copy_config',
                                       side_effect=lambda preset_id: self.configs[preset_id]))
        self.seen: dict[str, str] = {}

    def media(self, code: str) -> tuple[Path, Path, Path]:
        folder = self.root / 'media' / code
        folder.mkdir(parents=True, exist_ok=True)
        video = folder / f'{code}.mp4'
        video.write_bytes(b'x')
        nfo = folder / f'{code}.nfo'
        nfo.write_text(NFO.format(code=code), encoding='utf-8')
        return folder, video, nfo

    def task(self, task_id: str, code: str, crawler: str, preset: str) -> dict:
        folder, video, nfo = self.media(code)
        return {
            'id': task_id, 'task_type': 'copy', 'status': 'queued',
            'name': f'补简介：{code}.mp4', 'file_name': f'{code}.mp4',
            'input_directory': str(folder), 'input_files': [str(video)],
            'dvdid': code, 'preset_id': preset, 'copy_crawlers': [crawler],
            'nfo_file': str(nfo), 'network': {'manual_browser_enabled': True,
                                              'manual_browser_timeout': 120},
            'log_tail': [],
        }

    def waiting_parse(self, movie):
        from javsp.config import Cfg
        from javsp.flaresolverr import manual_solve

        self.seen['waiting'] = str(Cfg().network.proxy_server or '')
        network = SimpleNamespace(manual_browser_enabled=True, manual_browser_timeout=120,
                                  flaresolverr_enabled=False, flaresolverr_url='',
                                  flaresolverr_timeout=30, flaresolverr_proxy='')
        page = manual_solve(f'{self.stub.base()}/__verify/film/{movie.dvdid}', network, {})
        match = re.search(r'<div id="accept-plot" data-code="([^"]+)">([^<]+)</div>', page.text)
        movie.dvdid, movie.plot, movie.url = match.group(1), match.group(2), page.url

    def plain_parse(self, movie):
        from javsp.config import Cfg

        self.seen['plain'] = str(Cfg().network.proxy_server or '')
        movie.dvdid, movie.plot = movie.dvdid, f'第二任务简介 {movie.dvdid}'
        movie.url = f'{self.stub.base()}/__verify/plain/{movie.dvdid}'

    def run_tasks(self, *items):
        threads, failures = [], {}

        def run(task):
            try:
                tasks._run_copy_task(task)
            except BaseException as exc:  # keep a crashed fixture thread visible
                failures[task['id']] = repr(exc)

        for task in items:
            thread = threading.Thread(target=run, args=(task,), daemon=True)
            thread.start()
            threads.append(thread)
        return threads, failures

    def test_second_task_runs_while_the_first_waits_for_manual_verification(self):
        first = self.task('copy-a', 'SHKD-916', 'airavfix', 'preset-a')
        second = self.task('copy-b', 'ABCD-123', 'javbus', 'preset-b')
        with patch('javsp.crawler_sources.load_crawler', side_effect=lambda name, path:
                   crawler(self.waiting_parse if name == 'airavfix' else self.plain_parse)):
            first_thread, _ = self.run_tasks(first)
            self.assertTrue(self.stub.started.wait(15), 'the first task never reached the wait')
            second_thread, failures = self.run_tasks(second)
            second_thread[0].join(20)

            self.assertFalse(second_thread[0].is_alive(),
                             'the second copy task was blocked by the first task\'s manual wait')
            self.assertEqual(failures, {})
            self.assertTrue(first_thread[0].is_alive(), 'the first task must still be waiting')
            self.assertEqual(first['status'], 'running')
            self.assertEqual(self.stub.pending_codes(), ['SHKD-916'])

            self.stub.finish('done')
            first_thread[0].join(20)
            self.assertFalse(first_thread[0].is_alive())

        self.assertEqual(first['status'], 'succeeded', first.get('error'))
        self.assertEqual(second['status'], 'succeeded', second.get('error'))
        self.assertIn('8118', self.seen['waiting'])
        self.assertIn('9119', self.seen['plain'])
        self.assertIn('隔离验收简介：SHKD-916', Path(first['nfo_file']).read_text(encoding='utf-8'))
        self.assertIn('第二任务简介 ABCD-123', Path(second['nfo_file']).read_text(encoding='utf-8'))

    def test_timeout_and_cancel_never_pollute_the_other_task(self):
        for label, state, error, expected in (
                ('timeout', 'error', '人工验证等待超时', 'failed'),
                ('cancel', 'done', '', 'cancelled')):
            with self.subTest(label):
                self.stub.started.clear()
                code = 'SHKD-916' if label == 'timeout' else 'WRNG-321'
                first = self.task(f'copy-{label}-a', code, 'airavfix', 'preset-a')
                second = self.task(f'copy-{label}-b', 'ABCD-123', 'javbus', 'preset-b')
                with patch('javsp.crawler_sources.load_crawler', side_effect=lambda name, path:
                           crawler(self.waiting_parse if name == 'airavfix' else self.plain_parse)):
                    first_thread, _ = self.run_tasks(first)
                    self.assertTrue(self.stub.started.wait(15))
                    second_thread, failures = self.run_tasks(second)
                    second_thread[0].join(20)
                    self.assertEqual(failures, {})
                    self.assertEqual(second['status'], 'succeeded', second.get('error'))
                    if label == 'cancel':
                        tasks._cancelled_tasks.add(first['id'])
                        self.stub.finish('done')
                    else:
                        self.stub.finish(state, error)
                    first_thread[0].join(20)
                self.assertFalse(first_thread[0].is_alive())
                self.assertEqual(first['status'], expected, first.get('error'))
                nfo = Path(first['nfo_file']).read_text(encoding='utf-8')
                self.assertNotIn('隔离验收简介', nfo)
                self.assertIn('第二任务简介 ABCD-123',
                              Path(second['nfo_file']).read_text(encoding='utf-8'))


if __name__ == '__main__':
    unittest.main()