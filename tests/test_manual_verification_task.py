import logging
import tempfile
import unittest
from pathlib import Path

import yaml

from javsp_web import manual_verification_task as state, task_store, tasks
from tests import test_core_crawler_deadline, test_task_store


def write_config(folder: Path, network: dict, name: str = 'task.yml') -> Path:
    path = folder / name
    path.write_text(yaml.safe_dump({'network': network}), encoding='utf-8')
    return path


class TimeoutTests(unittest.TestCase):
    def test_timeout_matches_registered_scope_bounds(self):
        self.assertEqual(state.clamp_timeout(30), 30)
        self.assertEqual(state.clamp_timeout(240), 240)
        self.assertEqual(state.clamp_timeout(300), 300)
        self.assertEqual(state.clamp_timeout(29), 30)
        self.assertEqual(state.clamp_timeout(301), 300)
        self.assertEqual(state.clamp_timeout('240'), 240)
        self.assertEqual(state.clamp_timeout(None), state.DEFAULT_TIMEOUT)
        self.assertEqual(state.clamp_timeout('slow'), state.DEFAULT_TIMEOUT)


class SupportTests(unittest.TestCase):
    def test_only_scrape_tasks_wait_for_manual_verification(self):
        self.assertTrue(state.describe({'id': 'a', 'task_type': 'scrape'})['supported'])
        legacy = state.describe({'id': 'b'})
        self.assertTrue(legacy['supported'], 'tasks without a task_type are scrape tasks')

    def test_unsupported_kinds_state_their_limit(self):
        for kind in ('preview', 'scan', 'gap', 'artwork_repair', 'unexpected'):
            result = state.describe({'id': kind, 'task_type': kind})
            self.assertFalse(result['supported'], kind)
            self.assertTrue(result['reason'], kind)
            self.assertNotIn('http', result['reason'].lower(), 'the reason names no site or URL')

    def test_copy_and_single_source_test_own_a_task_scope(self):
        for kind in ('copy', 'crawler_test'):
            result = state.describe({'id': kind, 'task_type': kind})
            self.assertTrue(result['supported'], kind)
            self.assertEqual(result['reason'], '', kind)

    def test_gap_children_stay_supported_while_the_batch_does_not(self):
        child = state.describe({'id': 'child', 'task_type': 'scrape', 'gap_batch': 'batch'})
        self.assertTrue(child['supported'], '智能补漏只创建刮削子任务，子任务各自等待验证')
        batch = state.describe({'id': 'batch', 'task_type': 'gap', 'gap_plan': {}})
        self.assertFalse(batch['supported'])
        self.assertIn('子任务', batch['reason'])


class NetworkOptionTests(unittest.TestCase):
    def setUp(self):
        self.folder = Path(self.enterContext(tempfile.TemporaryDirectory()))

    def test_disabled_preset_points_at_the_settings_location(self):
        path = write_config(self.folder, {'manual_browser_enabled': False})
        result = state.describe({'id': 'a', 'config_path': str(path)})
        self.assertFalse(result['enabled'])
        self.assertIn('设置 → 预设 → 网络', result['hint'])
        self.assertEqual(result['timeout'], state.DEFAULT_TIMEOUT)

    def test_enabled_preset_passes_timeout_and_drops_hint(self):
        path = write_config(self.folder, {'manual_browser_enabled': True, 'manual_browser_timeout': 900})
        result = state.describe({'id': 'a', 'config_path': str(path)})
        self.assertTrue(result['enabled'])
        self.assertEqual(result['timeout'], 300)
        self.assertEqual(result['hint'], '')

    def test_changed_snapshot_is_reread_without_mutating_the_task(self):
        path = write_config(self.folder, {'manual_browser_enabled': True, 'manual_browser_timeout': 60})
        task = {'id': 'a', 'config_path': str(path)}
        before = dict(task)
        self.assertTrue(state.describe(task)['enabled'])
        write_config(self.folder, {'manual_browser_enabled': False, 'manual_browser_timeout': 60})
        self.assertFalse(state.describe(task)['enabled'])
        self.assertEqual(task, before, 'the adapter must not rewrite the task snapshot')

    def test_missing_or_broken_config_is_off_instead_of_raising(self):
        missing = self.folder / 'missing.yml'
        self.assertFalse(state.describe({'config_path': str(missing)})['enabled'])
        broken = self.folder / 'broken.yml'
        broken.write_text('network: [not: a map', encoding='utf-8')
        self.assertFalse(state.describe({'config_path': str(broken)})['enabled'])

    def test_in_memory_network_is_used_when_no_snapshot_exists(self):
        result = state.describe({'task_type': 'copy', 'network': {'manual_browser_enabled': True}})
        self.assertTrue(result['enabled'])

    def test_description_never_carries_tokens_urls_or_cookies(self):
        path = write_config(self.folder, {'manual_browser_enabled': True})
        result = state.describe({'id': 'a', 'config_path': str(path), 'input_directory': 'https://site.test/secret'})
        self.assertEqual(set(result), {'supported', 'reason', 'enabled', 'timeout', 'hint'})


class TaskDetailTests(unittest.TestCase):
    setUp = test_task_store.TaskStoreTests.setUp
    item = test_task_store.TaskStoreTests.item

    def test_detail_payload_carries_the_task_scope_view(self):
        path = write_config(self.folder, {'manual_browser_enabled': True, 'manual_browser_timeout': 45})
        task_store.upsert(self.item('scrape-a', status='running', config_path=str(path)))
        detail = tasks.get_task('scrape-a')
        self.assertEqual(detail['manual_verification'],
                         {'supported': True, 'reason': '', 'enabled': True, 'timeout': 45, 'hint': ''})

    def test_detail_marks_plot_copy_tasks_supported(self):
        task_store.upsert(self.item('copy-a', status='running', task_type='copy',
                                     network={'manual_browser_enabled': True, 'manual_browser_timeout': 45}))
        detail = tasks.get_task('copy-a')
        self.assertEqual(detail['manual_verification'],
                         {'supported': True, 'reason': '', 'enabled': True, 'timeout': 45, 'hint': ''})

    def test_detail_marks_single_source_tests_supported(self):
        task_store.upsert(self.item('crawler-test-a', status='running', task_type='crawler_test',
                                     network={'manual_browser_enabled': False}))
        detail = tasks.get_task('crawler-test-a')
        self.assertTrue(detail['manual_verification']['supported'])
        self.assertFalse(detail['manual_verification']['enabled'])
        self.assertIn('设置 → 预设 → 网络', detail['manual_verification']['hint'])


class SecondSourceTests(test_core_crawler_deadline.CrawlerDeadlineTests):
    """A waited-out or skipped source is one failed crawler, not a failed round."""

    def test_cancelled_verification_leaves_the_same_film_to_other_sources(self):
        def blocked(info):
            raise test_core_crawler_deadline.exceptions.SiteBlocked('人工验证已取消')

        def second(info):
            info.title = 'second source'
            info.url = 'https://second.test/ABC-001'

        run = self.load_crawler({'blocked': blocked, 'second': second})
        run.__globals__['logging'] = logging
        result = run(self.movie())
        self.assertEqual(list(result), ['second'])
        self.assertEqual(result['second'].title, 'second source')
        statuses = {(event.get('name', '').split('.')[-1], event.get('status'))
                    for event in self.events() if event.get('stage') == 'crawler'}
        self.assertIn(('blocked', 'failed'), statuses)
        self.assertIn(('second', 'success'), statuses)


class ReadOnlyAdapterTests(unittest.TestCase):
    def test_describing_a_task_touches_no_file_in_its_folder(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            config = write_config(root, {'manual_browser_enabled': True})
            video = root / 'ABC-123.mp4'
            video.write_bytes(b'video')
            before = sorted((path.name, path.stat().st_mtime_ns) for path in root.iterdir())
            for _ in range(2):
                state.describe({'id': 'a', 'config_path': str(config), 'input_directory': str(root)})
            self.assertEqual(before, sorted((path.name, path.stat().st_mtime_ns) for path in root.iterdir()))


if __name__ == '__main__':
    unittest.main()