"""Task-level bindings for the two paths the first D report left unsupported.

A single-source crawler test owns a queryable task id instead of an anonymous
``crawler-test-<uuid>`` scope, and plot copy borrows the same per-task
capability without writing ``os.environ``.
"""
from __future__ import annotations

import json
import os
import tempfile
import threading
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from fastapi.testclient import TestClient

from javsp_web import movie_copy, server, storage, task_store, tasks

NFO = """<?xml version="1.0" encoding="UTF-8"?>
<movie>
  <title>标题保留</title>
  <uniqueid type="num" default="true">SHKD-916</uniqueid>
</movie>
"""


def isolated_storage(test: unittest.TestCase) -> Path:
    directory = Path(test.enterContext(tempfile.TemporaryDirectory()))
    previous = storage.DATA_DIR
    for name, value in list(vars(storage).items()):
        if isinstance(value, Path) and value.is_relative_to(previous):
            test.enterContext(patch.object(storage, name, directory / value.relative_to(previous)))
    storage.ensure_seed_data()
    return directory


class CrawlerTestTaskTests(unittest.TestCase):
    def setUp(self):
        self.root = isolated_storage(self)
        overrides = dict(server.app.dependency_overrides)
        self.addCleanup(lambda: (server.app.dependency_overrides.clear(),
                                 server.app.dependency_overrides.update(overrides)))
        server.app.dependency_overrides[server.current_user] = lambda: {'username': 'admin', 'role': 'admin'}
        self.client = self.enterContext(TestClient(server.app))
        storage.save_preset({'id': 'manual', 'name': 'manual', 'mode': 'form', 'form': {'network': {
            'manual_browser_enabled': True, 'manual_browser_timeout': 60}}})
        storage.save_preset({'id': 'plain', 'name': 'plain', 'mode': 'form', 'form': {'network': {}}})

    def test_manual_test_creates_a_task_bound_to_the_scope_and_removes_it(self):
        from javsp_web.browser_manager import manager

        observed = {}

        def run(args, **kwargs):
            token = kwargs['env'].get('JAVSP_MANUAL_BROWSER_TOKEN', '')
            observed['scope'] = manager._scope(token) if token else ''
            observed['task'] = tasks.get_task('crawler-test-live')
            return SimpleNamespace(stdout=(server._CRAWLER_TEST_MARKER + json.dumps(
                {'crawler': 'javdbfix', 'input_value': 'TEST-001', 'data': {}, 'error': ''})).encode())

        with patch.object(server.subprocess, 'run', side_effect=run), \
                patch.dict(os.environ, {}, clear=False):
            os.environ.pop('JAVSP_MANUAL_BROWSER_TOKEN', None)
            result = self.client.post('/api/crawler-config/test', json={
                'name': 'javdbfix', 'input_value': 'TEST-001', 'preset_id': 'manual',
                'task_id': 'crawler-test-live'})

        self.assertEqual(result.status_code, 200)
        self.assertEqual(result.json()['task_id'], 'crawler-test-live')
        self.assertEqual(observed['scope'], 'crawler-test-live')
        self.assertEqual(observed['task']['task_type'], 'crawler_test')
        self.assertEqual(observed['task']['status'], 'running')
        self.assertTrue(observed['task']['manual_verification']['supported'])
        self.assertTrue(observed['task']['manual_verification']['enabled'])
        self.assertNotIn('JAVSP_MANUAL_BROWSER_TOKEN', os.environ,
                         'the capability stays in the child process, never in os.environ')
        self.assertIsNone(storage.get_task_record('crawler-test-live'))

    def test_running_test_task_stays_queryable_from_another_request(self):
        started, release = threading.Event(), threading.Event()
        responses = []

        def run(args, **kwargs):
            started.set()
            release.wait(10)
            return SimpleNamespace(stdout=(server._CRAWLER_TEST_MARKER + json.dumps(
                {'data': {}, 'error': ''})).encode())

        with patch.object(server.subprocess, 'run', side_effect=run):
            worker = threading.Thread(target=lambda: responses.append(self.client.post(
                '/api/crawler-config/test', json={'name': 'javdbfix', 'input_value': 'TEST-001',
                                                  'preset_id': 'manual', 'task_id': 'crawler-test-resume'})))
            worker.start()
            try:
                self.assertTrue(started.wait(10))
                detail = self.client.get('/api/tasks/crawler-test-resume')
                self.assertEqual(detail.status_code, 200)
                payload = detail.json()
                self.assertEqual(payload['task_type'], 'crawler_test')
                self.assertTrue(payload['manual_verification']['supported'])
                self.assertTrue(payload['manual_verification']['enabled'])
            finally:
                release.set()
                worker.join(10)
        self.assertEqual(len(responses), 1)
        self.assertEqual(responses[0].status_code, 200)

    def test_disabled_preset_offers_no_session_for_the_test_task(self):
        def run(args, **kwargs):
            self.assertNotIn('JAVSP_MANUAL_BROWSER_TOKEN', kwargs['env'])
            observed['task'] = tasks.get_task('crawler-test-plain')
            return SimpleNamespace(stdout=(server._CRAWLER_TEST_MARKER + json.dumps(
                {'data': {}, 'error': ''})).encode())

        observed = {}
        with patch.object(server.subprocess, 'run', side_effect=run):
            result = self.client.post('/api/crawler-config/test', json={
                'name': 'javdbfix', 'input_value': 'TEST-001', 'preset_id': 'plain',
                'task_id': 'crawler-test-plain'})
        self.assertEqual(result.status_code, 200)
        self.assertFalse(observed['task']['manual_verification']['enabled'])
        self.assertIn('设置 → 预设 → 网络', observed['task']['manual_verification']['hint'])

    def test_existing_task_id_is_rejected_instead_of_overwritten(self):
        task_store.upsert({'id': 'crawler-test-taken', 'created_at': '2026-12-13T00:00:00+08:00',
                           'status': 'succeeded', 'task_type': 'scrape', 'name': 'real'})
        result = self.client.post('/api/crawler-config/test', json={
            'name': 'javdbfix', 'input_value': 'TEST-001', 'preset_id': 'manual',
            'task_id': 'crawler-test-taken'})
        self.assertEqual(result.status_code, 409)
        self.assertEqual(storage.get_task_record('crawler-test-taken')['name'], 'real')

    def test_operator_cannot_start_a_test_task(self):
        server.app.dependency_overrides[server.current_user] = lambda: {'username': 'op', 'role': 'operator'}
        result = self.client.post('/api/crawler-config/test', json={
            'name': 'javdbfix', 'input_value': 'TEST-001', 'preset_id': 'manual'})
        self.assertEqual(result.status_code, 403)


class CopyScopeTests(unittest.TestCase):
    def setUp(self):
        self.root = isolated_storage(self)
        self.enterContext(patch.object(tasks, 'DATA_DIR', self.root))
        self.enterContext(patch.object(tasks, '_logs', {}))
        self.media = self.root / 'media'
        self.media.mkdir()
        self.video = self.media / 'SHKD-916.mp4'
        self.video.write_bytes(b'x' * 64)
        self.nfo = self.media / 'SHKD-916.nfo'
        self.nfo.write_text(NFO, encoding='utf-8')
        self.enterContext(patch.dict(os.environ, {'JAVSP_WEB_DATA_DIR': str(self.root)}))

    def task(self, **kw):
        task = {
            'id': 'copy-binding', 'task_type': 'copy', 'status': 'queued',
            'name': '补简介：SHKD-916.mp4', 'file_name': 'SHKD-916.mp4',
            'input_directory': str(self.media), 'input_files': [str(self.video)],
            'dvdid': 'SHKD-916', 'preset_id': 'default',
            'copy_crawlers': ['airavfix'], 'nfo_file': str(self.nfo),
            'network': {'manual_browser_enabled': True, 'manual_browser_timeout': 45},
            'log_tail': [],
        }
        task.update(kw)
        return task

    def values(self):
        from xml.etree import ElementTree as ET

        return ET.parse(self.nfo).getroot()

    def test_copy_task_registers_its_own_scope_and_revokes_it(self):
        from javsp_web.browser_manager import manager

        captured = {}

        def fetch(code, **kwargs):
            capability = kwargs['manual']
            token = capability['JAVSP_MANUAL_BROWSER_TOKEN']
            captured['scope'] = manager._scope(token)
            captured['endpoint'] = capability['JAVSP_MANUAL_BROWSER_URL']
            return {'code': code, 'source': 'airavfix', 'source_url': '',
                    'original': {'plot': '日本語の紹介'}}

        task = self.task()
        with patch.object(movie_copy, 'fetch_copy', side_effect=fetch):
            tasks._run_copy_task(task)

        self.assertEqual(captured['scope'], task['id'])
        self.assertTrue(captured['endpoint'].endswith('/api/manual-browser/internal/fetch'))
        self.assertEqual(task['status'], 'succeeded')
        self.assertEqual(self.values().findtext('plot'), '日本語の紹介')
        with self.assertRaises(ValueError):
            manager._scope(captured['scope'])

    def test_disabled_preset_passes_no_capability(self):
        task = self.task(network={'manual_browser_enabled': False})
        seen = {}

        def fetch(code, **kwargs):
            seen['manual'] = kwargs['manual']
            return {'code': code, 'source': 'airavfix', 'source_url': '',
                    'original': {'plot': '日本語の紹介'}}

        with patch.object(movie_copy, 'fetch_copy', side_effect=fetch):
            tasks._run_copy_task(task)
        self.assertIsNone(seen['manual'])
        self.assertEqual(task['status'], 'succeeded')

    def test_waiting_timeout_does_not_publish_a_partial_plot(self):
        task = self.task()
        error = movie_copy.CopyError('人工验证等待超时', status='blocked')
        with patch.object(movie_copy, 'fetch_copy', side_effect=error):
            tasks._run_copy_task(task)
        self.assertEqual(task['status'], 'failed')
        self.assertEqual(self.values().findtext('plot'), None)

    def test_cancel_before_fetch_never_calls_the_source(self):
        task = self.task()
        tasks._cancelled_tasks.add(task['id'])
        with patch.object(movie_copy, 'fetch_copy') as fetch:
            tasks._run_copy_task(task)
        fetch.assert_not_called()
        self.assertEqual(task['status'], 'cancelled')
        self.assertEqual(self.values().findtext('plot'), None)

    def test_cancel_during_fetch_keeps_the_existing_nfo(self):
        task = self.task()

        def fetch(code, **kwargs):
            tasks._cancelled_tasks.add(task['id'])
            return {'code': code, 'source': 'airavfix', 'source_url': '',
                    'original': {'plot': '日本語の紹介'}}

        with patch.object(movie_copy, 'fetch_copy', side_effect=fetch):
            tasks._run_copy_task(task)
        self.assertEqual(task['status'], 'cancelled')
        self.assertEqual(self.values().findtext('plot'), None)
        self.assertFalse(any('已补抓' in line for line in task['log_tail']))

    def test_wrong_film_is_never_written(self):
        task = self.task()
        error = movie_copy.CopyError('来源返回的番号与目标不一致', status='wrong_code')
        with patch.object(movie_copy, 'fetch_copy', side_effect=error):
            tasks._run_copy_task(task)
        self.assertEqual(task['status'], 'failed')
        self.assertEqual(self.values().findtext('plot'), None)

    def test_first_source_timeout_leaves_the_second_source_to_write(self):
        from javsp.web.exceptions import SiteBlocked

        def module(parse):
            return type('FakeCrawler', (), {'parse_data': staticmethod(parse)})()

        def blocked(movie):
            raise SiteBlocked('人工验证等待超时')

        def matched(movie):
            movie.dvdid, movie.plot, movie.url = 'SHKD-916', '第二来源简介', 'https://second.test/SHKD-916'

        task = self.task(copy_crawlers=['airavfix', 'javbus'])
        with patch('javsp.crawler_sources.load_crawler',
                   side_effect=lambda name, path: module(blocked if name == 'airavfix' else matched)):
            tasks._run_copy_task(task)
        self.assertEqual(task['status'], 'succeeded')
        self.assertEqual(self.values().findtext('plot'), '第二来源简介')
        self.assertEqual(task['progress']['copy']['source'], 'jabusfix')


if __name__ == '__main__':
    unittest.main()