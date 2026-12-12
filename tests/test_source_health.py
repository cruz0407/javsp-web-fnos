"""渠道健康状态机、分类与熔断单元测试。"""
from __future__ import annotations

import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch

import requests

from javsp_web import source_health, storage
from javsp_web.source_health import FAILURE_THRESHOLD


def _event(name: str, status: str, *, health_status: str = '', reason: str = '',
           elapsed_ms: int | None = None) -> dict:
    event = {
        'stage': 'crawler',
        'name': f'javsp.web.{name}',
        'status': status,
        'health_status': health_status,
        'reason': reason,
    }
    if elapsed_ms is not None:
        event['elapsed_ms'] = elapsed_ms
    return event


class ChannelHealthClassificationTests(unittest.TestCase):
    def setUp(self):
        self.rules = source_health._health_rules()

    def classify(self, exc):
        return self.rules.classify_exception(exc)

    def test_movie_not_found_and_duplicate_are_healthy(self):
        from javsp.web.exceptions import MovieDuplicateError, MovieNotFoundError

        self.assertEqual(self.classify(MovieNotFoundError('avsox', 'IPX-001')), 'not_found')
        self.assertEqual(self.classify(MovieDuplicateError('avsox', 'IPX-001', 2)), 'duplicate')

    def test_site_condition_evidence(self):
        from javsp.web.exceptions import SiteBlocked

        cases = {
            'ip_banned': 'Error 1005: has banned the autonomous system number (ASN) your IP address is in',
            'geo_blocked': 'JavDB: 403 禁止访问: 站点屏蔽了来自日本地区的IP地址，请使用其他地区的代理服务器',
            'challenge_required': '403 Forbidden: 无法通过CloudFlare检测',
            'client_rendered': '站点已改为纯前端渲染，静态抓取取不到数据',
            'source_defunct': '站点已失效，页面不再提供番号详情',
        }
        for expected, reason in cases.items():
            with self.subTest(expected):
                self.assertEqual(self.classify(SiteBlocked(reason)), expected)

    def test_generic_block_and_credential_errors(self):
        from javsp.web.exceptions import CredentialError, SiteBlocked

        self.assertEqual(self.classify(SiteBlocked('403 Forbidden')), 'blocked')
        self.assertEqual(self.classify(CredentialError('Cookies 已过期')), 'credential_error')

    def test_transport_and_parse_errors(self):
        self.assertEqual(self.classify(requests.exceptions.ReadTimeout('slow')), 'timeout')
        self.assertEqual(self.classify(requests.exceptions.SSLError('certificate expired')), 'tls_error')
        self.assertEqual(self.classify(IndexError('xpath')), 'invalid_response')
        self.assertEqual(self.classify(RuntimeError('unexpected')), 'other')

    def test_truncated_body_is_a_network_failure_not_other(self):
        import http.client

        import urllib3

        self.assertEqual(
            self.classify(urllib3.exceptions.ProtocolError('Connection broken: IncompleteRead')),
            'network_error',
        )
        self.assertEqual(self.classify(http.client.IncompleteRead(b'')), 'network_error')

    def test_browser_challenge_failure_is_manual_verification_not_generic_block(self):
        from javsp.web.exceptions import BrowserChallengeError

        self.assertEqual(
            self.classify(BrowserChallengeError(
                'FlareSolverr 在设定的浏览器等待时间内未通过站点挑战；请提高浏览器等待秒数')),
            'challenge_required',
        )

    def test_http_403_body_is_classified_only_from_evidence(self):
        response = requests.Response()
        response.status_code = 403
        response.headers['cf-mitigated'] = 'challenge'
        response._content = b'<html>Just a moment...</html>'
        error = requests.HTTPError('403', response=response)
        self.assertEqual(self.classify(error), 'challenge_required')

        generic = requests.Response()
        generic.status_code = 403
        generic._content = b'<html>forbidden</html>'
        self.assertEqual(self.classify(requests.HTTPError('403', response=generic)), 'blocked')


class ChannelHealthStateTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.addCleanup(patch.stopall)
        previous = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(previous):
                patch.object(storage, name, self.root / value.relative_to(previous)).start()
        source_health.reset_all()

    def tearDown(self):
        source_health.stop_scheduler()

    def record_failures(self, source: str = 'avsox', count: int = FAILURE_THRESHOLD):
        for _ in range(count):
            source_health.note_crawler_event(
                _event(source, 'failed', health_status='timeout', reason='请求超时'),
            )

    def row(self, source: str = 'avsox') -> dict:
        return next(row for row in source_health.overview(include_inactive=True)
                    if row['source'] == source)

    def test_two_channel_failures_trip_the_breaker(self):
        self.record_failures(count=1)
        row = self.row()
        self.assertEqual(row['breaker'], 'closed')
        self.assertEqual(row['consecutive_failures'], 1)
        self.assertFalse(source_health.is_skipped('avsox'))

        self.record_failures(count=1)
        row = self.row()
        self.assertEqual(row['breaker'], 'open')
        self.assertEqual(row['consecutive_failures'], 2)
        self.assertGreater(row['cooldown_remaining'], 0)
        self.assertTrue(source_health.is_skipped('avsox'))
        self.assertIn('avsox', source_health.skipped_sources())

    def test_single_movie_not_found_does_not_trip(self):
        for _ in range(3):
            source_health.note_crawler_event(
                _event('avsox', 'not_found', reason='未找到影片'),
            )
        row = self.row()
        self.assertEqual(row['status'], 'not_found')
        self.assertEqual(row['consecutive_failures'], 0)
        self.assertEqual(row['breaker'], 'closed')
        self.assertFalse(source_health.is_skipped('avsox'))

    def test_parse_failure_does_not_trip(self):
        for _ in range(3):
            source_health.note_crawler_event(
                _event('avsox', 'failed', health_status='invalid_response', reason='页面结构变化'),
            )
        row = self.row()
        self.assertEqual(row['status'], 'invalid_response')
        self.assertEqual(row['consecutive_failures'], 0)
        self.assertEqual(row['breaker'], 'closed')

    def test_cooldown_trial_success_closes_the_breaker(self):
        self.record_failures()
        state = source_health._ensure_state()
        state['sources']['avsox']['opened_at'] = time.time() - 3600
        calls = []

        def runner(source, timeout):
            calls.append(source)
            return {'status': 'ok', 'reason': '', 'status_code': 200, 'elapsed_ms': 12}

        row = source_health.probe_source('avsox', runner=runner)
        self.assertEqual(calls, ['avsox'])
        self.assertEqual(row['breaker'], 'closed')
        self.assertEqual(row['consecutive_failures'], 0)
        self.assertEqual(row['status'], 'ok')
        self.assertFalse(source_health.is_skipped('avsox'))

    def test_inconclusive_probe_does_not_trip_or_clear_a_closed_breaker(self):
        self.record_failures(count=1)
        row = source_health.probe_source(
            'avsox',
            runner=lambda source, timeout: {
                'status': 'inconclusive', 'reason': '探活预算不足，未判定', 'status_code': 0,
            },
            force=True,
        )
        self.assertEqual(row['status'], 'inconclusive')
        self.assertEqual(row['consecutive_failures'], 1)
        self.assertEqual(row['breaker'], 'closed')
        self.assertFalse(source_health.is_skipped('avsox'))

    def test_inconclusive_probe_keeps_an_open_breaker_and_defers_the_trial(self):
        self.record_failures()
        state = source_health._ensure_state()
        state['sources']['avsox']['opened_at'] = time.time() - 3600
        row = source_health.probe_source(
            'avsox',
            runner=lambda source, timeout: {
                'status': 'inconclusive', 'reason': '探活进程超时，未判定', 'status_code': 0,
            },
            force=True,
        )
        self.assertEqual(row['status'], 'inconclusive')
        self.assertEqual(row['breaker'], 'open')
        self.assertEqual(row['consecutive_failures'], 2)
        self.assertGreater(row['cooldown_remaining'], 0)
        self.assertTrue(source_health.is_skipped('avsox'))
        self.assertIn('探活进程超时', source_health.skip_details()['avsox'])

    def concurrent_trial(self, result):
        from concurrent.futures import ThreadPoolExecutor
        import threading

        self.record_failures()
        state = source_health._ensure_state()
        state['sources']['avsox']['opened_at'] = time.time() - 3600
        calls = []
        count_lock = threading.Lock()
        started = threading.Event()
        release = threading.Event()
        barrier = threading.Barrier(8)

        def runner(source, timeout):
            with count_lock:
                calls.append(source)
            started.set()
            release.wait(3)
            return result

        def run():
            barrier.wait()
            return source_health.probe_source('avsox', runner=runner, force=False)

        with ThreadPoolExecutor(max_workers=8) as pool:
            futures = [pool.submit(run) for _ in range(8)]
            self.assertTrue(started.wait(2))
            release.set()
            rows = [future.result(timeout=10) for future in futures]
        self.assertEqual(calls, ['avsox'])
        self.assertEqual({row['source'] for row in rows}, {'avsox'})
        self.assertEqual({row['probe_samples'] for row in rows}, {1})
        return self.row('avsox')

    def test_concurrent_expired_trial_success_probes_once(self):
        row = self.concurrent_trial({'status': 'ok', 'reason': '', 'status_code': 200, 'elapsed_ms': 9})
        self.assertEqual(row['breaker'], 'closed')
        self.assertEqual(row['consecutive_failures'], 0)
        self.assertEqual(row['status'], 'ok')

    def test_concurrent_expired_trial_failure_probes_once(self):
        row = self.concurrent_trial({'status': 'timeout', 'reason': '仍超时', 'status_code': 0, 'elapsed_ms': 9})
        self.assertEqual(row['breaker'], 'open')
        self.assertEqual(row['consecutive_failures'], 3)
        self.assertEqual(row['status'], 'timeout')

    def test_recent_trial_result_is_reused_until_a_forced_probe(self):
        self.record_failures()
        state = source_health._ensure_state()
        state['sources']['avsox']['opened_at'] = time.time() - 3600
        calls = []

        def runner(source, timeout):
            calls.append(source)
            return {'status': 'ok', 'reason': '', 'status_code': 200, 'elapsed_ms': 9}

        source_health.probe_source('avsox', runner=runner, force=False)
        reused = source_health.probe_source('avsox', runner=runner, force=False)
        self.assertEqual(calls, ['avsox'])
        self.assertEqual(reused['probe_samples'], 1)
        source_health.probe_source('avsox', runner=runner, force=True)
        self.assertEqual(calls, ['avsox', 'avsox'])

    def test_cooldown_trial_failure_reopens_with_longer_cooldown(self):
        self.record_failures()
        state = source_health._ensure_state()
        state['sources']['avsox']['opened_at'] = time.time() - 3600
        row = source_health.probe_source(
            'avsox', runner=lambda source, timeout: {
                'status': 'timeout', 'reason': '仍超时', 'status_code': 0, 'elapsed_ms': 30,
            },
        )
        self.assertEqual(row['breaker'], 'open')
        self.assertEqual(row['consecutive_failures'], 3)
        self.assertGreater(row['cooldown_seconds'], 60)

    def test_probe_is_not_run_before_cooldown_elapses(self):
        self.record_failures()
        calls = []
        row = source_health.probe_source(
            'avsox', runner=lambda source, timeout: calls.append(source) or {'status': 'ok'},
        )
        self.assertEqual(calls, [])
        self.assertEqual(row['breaker'], 'open')

    def test_skip_details_name_the_actual_channel_failure(self):
        self.record_failures()
        details = source_health.skip_details()
        self.assertIn('已熔断', details['avsox'])
        self.assertIn('请求超时', details['avsox'])

    def test_manual_reset_clears_breaker_and_counters(self):
        self.record_failures()
        row = source_health.reset_source('avsox')
        self.assertEqual(row['status'], 'unchecked')
        self.assertEqual(row['breaker'], 'closed')
        self.assertEqual(row['consecutive_failures'], 0)
        self.assertFalse(source_health.is_skipped('avsox'))

    def test_permanent_unusable_status_is_always_skipped(self):
        for _ in range(1):
            source_health.note_crawler_event(
                _event('avsox', 'failed', health_status='client_rendered', reason='前端渲染'),
            )
        row = self.row()
        self.assertEqual(row['status'], 'client_rendered')
        self.assertFalse(row['usable'])
        self.assertTrue(source_health.is_skipped('avsox'))

    def test_state_survives_a_reload(self):
        self.record_failures()
        source_health._state = None
        source_health._state_path = None
        row = self.row()
        self.assertEqual(row['consecutive_failures'], 2)
        self.assertEqual(row['breaker'], 'open')

    def test_skip_file_tracks_the_tripped_sources(self):
        self.record_failures()
        import json

        self.assertEqual(json.loads(source_health.skip_file().read_text(encoding='utf-8')), ['avsox'])

    def test_recovery_removes_the_source_from_state_and_skip_file(self):
        import json

        self.record_failures()
        state = source_health._ensure_state()
        state['sources']['avsox']['opened_at'] = time.time() - 3600
        source_health.probe_source(
            'avsox',
            runner=lambda source, timeout: {'status': 'ok', 'reason': '', 'elapsed_ms': 5},
            force=True,
        )
        self.assertEqual(self.row()['breaker'], 'closed')
        self.assertEqual(json.loads(source_health.skip_file().read_text(encoding='utf-8')), [])

    def test_probe_subprocess_emits_a_result(self):
        config = Path(storage.VENDOR_DIR) / 'config.yml'
        result = source_health._default_runner('no_such_source', config.resolve(), 3)
        self.assertEqual(result['status'], 'source_defunct')
        self.assertIn('无法加载渠道模块', result['reason'])

    def test_probe_config_keeps_the_solver_wait_and_skips_manual_handoff(self):
        from javsp_web import tasks

        preset = {'network': {
            'flaresolverr_enabled': True, 'flaresolverr_timeout': 60,
            'manual_browser_enabled': True, 'manual_browser_timeout': 180,
        }, 'crawler': {}}
        with patch.object(tasks, '_preset_config_data', return_value=(preset, {})):
            data = source_health._probe_config_data(timeout=20)
        self.assertEqual(data['network']['flaresolverr_timeout'], 60)
        self.assertEqual(data['network']['timeout'], 'PT20S')
        self.assertFalse(data['network']['manual_browser_enabled'])
        self.assertEqual(data['crawler']['sleep_after_scraping'], 'PT0S')

    def test_probe_deadline_uses_the_configured_browser_wait(self):
        config = {'network': {'flaresolverr_enabled': True, 'flaresolverr_timeout': 60,
                              'timeout': 'PT10S'}}
        self.assertEqual(source_health._probe_deadline(config, 20), 170)
        config['network']['flaresolverr_timeout'] = 25
        self.assertEqual(source_health._probe_deadline(config, 20), 100)
        self.assertEqual(source_health._probe_deadline(
            {'network': {'flaresolverr_enabled': False, 'flaresolverr_timeout': 60}}, 20), 20)
        self.assertEqual(source_health._probe_deadline(None, 20), 20)

    def test_probe_subprocess_budget_includes_the_browser_wait(self):
        import json
        import subprocess

        completed = subprocess.CompletedProcess(
            args=[], returncode=0, stderr='',
            stdout=source_health.PROBE_MARKER + json.dumps({
                'status': 'ok', 'reason': '', 'status_code': 200, 'elapsed_ms': 58_000,
            }) + '\n',
        )
        with patch.object(source_health.subprocess, 'run', return_value=completed) as run:
            result = source_health._default_runner('javlibfix', Path('probe.yml'), 20, 170)
        self.assertEqual(result['status'], 'ok')
        self.assertEqual(run.call_args.kwargs['timeout'], 185)

    def test_probe_subprocess_timeout_reports_the_full_budget(self):
        import subprocess

        expired = subprocess.TimeoutExpired(cmd='probe', timeout=185)
        with patch.object(source_health.subprocess, 'run', side_effect=expired):
            result = source_health._default_runner('javlibfix', Path('probe.yml'), 20, 170)
        self.assertEqual(result['status'], 'inconclusive')
        self.assertEqual(result['stage'], 'parent_timeout')
        self.assertEqual(result['budget_ms'], 170_000)
        self.assertEqual(result['parent_timeout_ms'], 185_000)
        self.assertEqual(result['request_timeout_ms'], 20_000)
        self.assertGreaterEqual(result['elapsed_ms'], 0)
        self.assertIn('170', result['reason'])

    def test_child_exit_without_a_result_is_inconclusive(self):
        import subprocess

        completed = subprocess.CompletedProcess(args=[], returncode=1, stderr='boom', stdout='')
        with patch.object(source_health.subprocess, 'run', return_value=completed):
            result = source_health._default_runner('javlibfix', Path('probe.yml'), 20, 170)
        self.assertEqual(result['status'], 'inconclusive')
        self.assertEqual(result['stage'], 'child_exit')
        self.assertIn('boom', result['reason'])

    def test_unreadable_probe_config_is_inconclusive(self):
        with patch.object(source_health, '_probe_config_data', side_effect=RuntimeError('bad config')):
            row = source_health.probe_source('avsox', force=True)
        self.assertEqual(row['status'], 'inconclusive')
        self.assertEqual(row['stage'], 'config')
        self.assertEqual(row['breaker'], 'closed')
        self.assertEqual(row['consecutive_failures'], 0)
        self.assertIn('bad config', row['reason'])
        self.assertFalse(source_health.is_skipped('avsox'))

    def test_probe_result_records_module_sample_and_timing_layers(self):
        row = source_health.probe_source(
            'avsox',
            runner=lambda source, timeout: {
                'status': 'ok', 'reason': '', 'status_code': 200, 'elapsed_ms': 0,
                'stage': 'done', 'sample': 'IPX-001',
                'module_path': 'C:/data/crawlers/avsox.py',
                'module_sha256': 'a' * 64,
                'request_timeout_ms': 20_000, 'service_wait_ms': 60_000,
            },
            force=True,
        )
        self.assertEqual(row['elapsed_ms'], 0)
        self.assertEqual(row['stage'], 'done')
        self.assertEqual(row['sample'], 'IPX-001')
        self.assertEqual(row['module_path'], 'C:/data/crawlers/avsox.py')
        self.assertEqual(row['module_sha256'], 'a' * 64)
        self.assertEqual(row['request_timeout_ms'], 20_000)
        self.assertEqual(row['service_wait_ms'], 60_000)
        self.assertGreater(row['budget_ms'], 0)

    def test_a_later_event_without_timing_does_not_keep_the_old_elapsed(self):
        source_health.note_crawler_event(
            _event('avsox', 'failed', health_status='timeout', reason='请求超时', elapsed_ms=1234),
        )
        self.assertEqual(self.row()['elapsed_ms'], 1234)
        source_health.note_crawler_event(
            _event('avsox', 'failed', health_status='timeout', reason='请求超时'),
        )
        self.assertIsNone(self.row()['elapsed_ms'])
        source_health.note_crawler_event(
            _event('avsox', 'success', reason='', elapsed_ms=0),
        )
        self.assertEqual(self.row()['elapsed_ms'], 0)

    def test_persisted_half_open_trial_is_restored_to_open_on_reload(self):
        self.record_failures()
        state = source_health._ensure_state()
        state['sources']['avsox']['breaker'] = 'half_open'
        state['sources']['avsox']['opened_at'] = time.time() - 3600
        source_health._persist_locked()
        source_health._state = None
        source_health._state_path = None
        row = self.row()
        self.assertEqual(row['breaker'], 'open')
        self.assertEqual(row['cooldown_remaining'], 0)
        self.assertTrue(source_health.is_skipped('avsox'))

    def test_probe_all_passes_the_same_extended_deadline_to_every_caller(self):
        import tempfile

        captured = []
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        row = {'source': 'avsox', 'severity': 0}

        def fake_probe(source, **kwargs):
            captured.append(kwargs)
            return row

        with patch.object(source_health, '_probe_config_data', return_value={
                'network': {'flaresolverr_enabled': True, 'flaresolverr_timeout': 60},
                'crawler': {}}), \
                patch.object(source_health, '_write_probe_config',
                             return_value=(Path(directory.name) / 'probe.yml', directory)), \
                patch.object(source_health, 'probe_source', side_effect=fake_probe):
            source_health.probe_all(['avsox'], timeout=20)
        self.assertEqual(captured[0]['deadline'], 170)
        self.assertEqual(captured[0]['timeout'], 20)


if __name__ == '__main__':
    unittest.main()


class ChannelHealthBoundaryTests(unittest.TestCase):
    def setUp(self):
        self.output = self.enterContext(__import__('contextlib').redirect_stdout(__import__('io').StringIO()))
        self.enterContext(patch.dict('os.environ', JAVSP_PROGRESS='1'))
        self.addCleanup(patch.stopall)

    def load_parallel(self, parsers, selection=None):
        import ast
        import logging
        import sys
        import threading
        from datetime import timedelta
        from types import SimpleNamespace
        from unittest.mock import patch as mock_patch

        from javsp import progress
        from javsp.web import exceptions

        class FakeMovieInfo:
            def __init__(self, movie):
                self.dvdid = movie if isinstance(movie, str) else movie.dvdid
                self.cid = None
                self.title = None
                self.url = None
                self.genre = []

        config = SimpleNamespace(
            crawler=SimpleNamespace(selection=selection or {'normal': list(parsers)}),
            network=SimpleNamespace(retry=1, timeout=timedelta(seconds=1)),
        )
        modules = {f'javsp.web.{name}': SimpleNamespace(parse_data=parser)
                   for name, parser in parsers.items()}
        self.enterContext(mock_patch.dict(sys.modules, modules))
        namespace = dict(
            Movie=object, MovieInfo=FakeMovieInfo, List=list, threading=threading,
            time=time, sys=sys, requests=requests, tqdm=type('UnusedTqdm', (), {}),
            logger=logging.getLogger('health-boundary-test'), Cfg=lambda: config,
            progress_event=progress.emit, progress_enabled=progress.enabled,
            fallback_media_type_id=lambda: 'normal',
            is_cid_media_type=lambda value: value == 'cid',
        )
        namespace.update({name: getattr(exceptions, name) for name in exceptions.__all__})
        path = Path(__file__).resolve().parents[1] / 'vendor/JavSP/javsp/__main__.py'
        tree = ast.parse(path.read_text(encoding='utf-8'))
        function = next(node for node in tree.body
                        if isinstance(node, ast.FunctionDef) and node.name == 'parallel_crawler')
        exec(compile(ast.Module(body=[function], type_ignores=[]), 'parallel_crawler', 'exec'), namespace)
        return namespace['parallel_crawler']

    def events(self):
        from javsp import progress
        import json
        return [json.loads(line.removeprefix(progress.EVENT_PREFIX))
                for line in self.output.getvalue().splitlines()
                if line.startswith(progress.EVENT_PREFIX)]

    def test_parallel_crawler_skips_tripped_source_without_calling_parser(self):
        called = []

        def blocked(info):
            called.append('one')

        def healthy(info):
            info.title = 'ok'

        self.enterContext(patch.dict('os.environ', JAVSP_WEB_SKIP_SOURCES='["one"]'))
        crawl = self.load_parallel({'one': blocked, 'two': healthy})
        movie = type('Movie', (), {'dvdid': 'TEST-001', 'cid': None, 'data_src': 'normal'})()
        result = crawl(movie)
        self.assertEqual(called, [])
        self.assertEqual(list(result), ['two'])
        self.assertTrue(any(event.get('name') == 'javsp.web.one'
                            and event.get('status') == 'skipped' for event in self.events()))

    def test_parallel_crawler_reports_the_actual_skip_reason(self):
        def blocked(info):
            raise AssertionError('skipped source must not run')

        def healthy(info):
            info.title = 'ok'

        self.enterContext(patch.dict('os.environ', JAVSP_WEB_SKIP_SOURCES='["one"]',
                                     JAVSP_WEB_SKIP_REASONS='{"one": "已熔断，等待冷却：请求超时"}'))
        crawl = self.load_parallel({'one': blocked, 'two': healthy})
        movie = type('Movie', (), {'dvdid': 'TEST-001', 'cid': None, 'data_src': 'normal'})()
        crawl(movie)
        skipped = next(event for event in self.events() if event.get('status') == 'skipped')
        self.assertEqual(skipped['reason'], '已熔断，等待冷却：请求超时')

    def test_parallel_crawler_reads_the_refreshed_skip_file(self):
        called = []

        def blocked(info):
            called.append('one')

        def healthy(info):
            info.title = 'ok'

        skip = Path(tempfile.mkdtemp()) / 'skip.json'
        skip.write_text('["one"]', encoding='utf-8')
        self.enterContext(patch.dict('os.environ', JAVSP_WEB_SKIP_FILE=str(skip)))
        crawl = self.load_parallel({'one': blocked, 'two': healthy})
        movie = type('Movie', (), {'dvdid': 'TEST-001', 'cid': None, 'data_src': 'normal'})()
        result = crawl(movie)
        self.assertEqual(called, [])
        self.assertEqual(list(result), ['two'])

    def test_wrapper_emits_classified_health_status(self):
        import ast
        import logging
        import threading
        from types import SimpleNamespace

        from javsp.web import exceptions

        path = Path(__file__).resolve().parents[1] / 'vendor/JavSP/javsp/__main__.py'
        tree = ast.parse(path.read_text(encoding='utf-8'))
        parallel = next(node for node in tree.body
                        if isinstance(node, ast.FunctionDef) and node.name == 'parallel_crawler')
        wrapper = next(node for node in parallel.body
                       if isinstance(node, ast.FunctionDef) and node.name == 'wrapper')
        events = []
        namespace = dict(
            logging=logging, threading=threading, logger=logging.getLogger('wrapper-health-test'),
            tqdm=type('DummyTqdm', (), {}), tqdm_bar=None,
            progress_enabled=lambda: True,
            progress_event=lambda stage, **fields: events.append(fields),
            mark_crawler_complete=lambda key: None,
            event_scope=SimpleNamespace(accepting=lambda: True),
        )
        namespace.update({name: getattr(exceptions, name) for name in exceptions.__all__})
        exec(compile(ast.Module(body=[wrapper], type_ignores=[]), 'wrapper', 'exec'), namespace)
        info = type('Info', (), {'dvdid': 'TEST-001', 'cid': None})()
        namespace['wrapper'](lambda info: (_ for _ in ()).throw(
            exceptions.SiteBlocked('403 Forbidden: 无法通过CloudFlare检测')), info, 1, 'one')
        self.assertEqual(events[-1]['status'], 'failed')
        self.assertEqual(events[-1]['health_status'], 'challenge_required')
