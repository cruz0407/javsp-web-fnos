"""Deterministic scheduling tests: no sleeping and no real NAS writes."""
import unittest
import tempfile
from pathlib import Path
from unittest.mock import patch, Mock

from javsp_web.fnos_bridge.config import BridgeSettings
from javsp_web.fnos_bridge.manager import BridgeManager


class AutomationTests(unittest.TestCase):
    def setUp(self):
        from javsp_web import storage
        self.data = tempfile.TemporaryDirectory()
        self.addCleanup(self.data.cleanup)
        self.enterContext(patch.object(storage, 'DATA_DIR', Path(self.data.name)))
        self.bridge = BridgeManager()
        self.bridge._settings = BridgeSettings.defaults()
        self.bridge._settings.enabled = False

    def test_default_and_string_setting_roundtrip(self):
        self.assertTrue(self.bridge.settings().auto_sync_after_scrape)
        self.assertFalse(self.bridge.settings().merged({'auto_sync_after_scrape': 'false'}).auto_sync_after_scrape)

    def test_cron_does_not_fire_at_thirty_second_poll_boundary(self):
        self.bridge._settings.enabled = True
        self.bridge._next_run = 1000
        with patch.object(self.bridge, 'run_now') as run:
            self.assertEqual(self.bridge._tick(100), 30)
            run.assert_not_called()
            self.bridge._tick(999)
            run.assert_not_called()
            run.return_value = {'started': True}
            self.bridge._tick(1000)
            run.assert_called_once()
            self.assertGreater(self.bridge._next_run, 1000)

    def test_completions_are_coalesced_after_quiet_window(self):
        with patch('javsp_web.fnos_bridge.manager.time.time', return_value=100):
            self.assertTrue(self.bridge.notify_scrape_completed())
        with patch('javsp_web.fnos_bridge.manager.time.time', return_value=120):
            self.bridge.notify_scrape_completed()
        self.assertEqual(self.bridge.status()['auto_sync_due_ts'], 150)
        with patch.object(self.bridge, 'run_now', return_value={'started': True}) as run:
            self.bridge._tick(149)
            run.assert_not_called()
            self.bridge._tick(150)
            run.assert_called_once()
        self.assertFalse(self.bridge.status()['auto_sync_pending'])

    def test_busy_sync_keeps_pending_completion(self):
        self.bridge._auto_sync_due = 100
        with patch.object(self.bridge, 'run_now', return_value={'started': False}):
            self.bridge._tick(101)
        self.assertTrue(self.bridge.status()['auto_sync_pending'])
        with patch.object(self.bridge, 'run_now', return_value={'started': True}):
            self.bridge._tick(102)
        self.assertFalse(self.bridge.status()['auto_sync_pending'])

    def test_new_completion_during_sync_start_is_not_lost(self):
        self.bridge._auto_sync_due = 100
        def start(*args, **kwargs):
            with patch('javsp_web.fnos_bridge.manager.time.time', return_value=110):
                self.bridge.notify_scrape_completed()
            return {'started': True}
        with patch.object(self.bridge, 'run_now', side_effect=start):
            self.bridge._tick(101)
        self.assertEqual(self.bridge.status()['auto_sync_due_ts'], 140)

    def test_resume_deadline_runs_resume_mode(self):
        self.bridge._resume_due = 100
        self.bridge._resume_scope = 'full'
        with patch.object(self.bridge, 'run_now', return_value={'started': True}) as run:
            self.bridge._tick(101)
        run.assert_called_once_with(mode='resume', scope='full')
        self.assertFalse(self.bridge.status()['resume_pending'])

    def test_auto_sync_passes_only_queued_batch_paths(self):
        self.bridge._batch_paths = {'/media/A/movie.nfo'}
        self.bridge._auto_sync_due = 100
        with patch.object(self.bridge, 'run_now', return_value={'started': True}) as run:
            self.bridge._tick(101)
        run.assert_called_once_with(mode='scrape-batch', paths=['/media/A/movie.nfo'])
        self.assertEqual(self.bridge._batch_paths, set())

    def test_disabled_completion_sync_does_not_schedule(self):
        self.bridge._settings.auto_sync_after_scrape = False
        self.assertFalse(self.bridge.notify_scrape_completed())
        self.assertFalse(self.bridge.status()['auto_sync_pending'])

    def test_only_successful_scrape_notifies_bridge(self):
        from javsp_web.tasks import _notify_fnos_after_scrape
        with patch('javsp_web.fnos_bridge.manager.manager.notify_scrape_completed') as notify:
            for status in ('failed', 'cancelled', 'queued'):
                _notify_fnos_after_scrape({'status': status})
            _notify_fnos_after_scrape({'status': 'succeeded', 'task_type': 'scan'})
            notify.assert_not_called()
            _notify_fnos_after_scrape({'status': 'succeeded', 'task_type': 'scrape'})
            notify.assert_called_once()

    def test_notification_failure_does_not_fail_scrape(self):
        from javsp_web.tasks import _notify_fnos_after_scrape
        with patch('javsp_web.fnos_bridge.manager.manager.notify_scrape_completed', side_effect=OSError('offline')):
            with self.assertLogs(level='ERROR'):
                _notify_fnos_after_scrape({'status': 'succeeded'})

    def test_real_completion_path_persists_success_before_notifying(self):
        from javsp_web import tasks
        events = []
        process = Mock(stdout=[])
        process.wait.return_value = 0
        record = {'id':'automation-hook', 'status':'queued', 'config_path':'test.yml', 'input_directory':'/video/test'}
        with tempfile.TemporaryDirectory() as folder:
            with patch.object(tasks,'DATA_DIR',Path(folder)), patch.object(tasks,'_persist',side_effect=lambda task: events.append(task['status'])), \
                 patch.object(tasks,'_task_progress',return_value={}), patch.object(tasks,'get_cookiecloud_settings',return_value={}), \
                 patch.object(tasks.subprocess,'Popen',return_value=process), patch.object(tasks.threading,'Thread'), \
                 patch('javsp_web.fnos_bridge.manager.manager.notify_scrape_completed',side_effect=lambda *args, **kwargs:events.append('notified')):
                tasks._run_task(record)
        self.assertEqual(record['status'],'succeeded')
        self.assertEqual(events[-2:],['succeeded','notified'])

    def test_cron_rejects_six_fields(self):
        self.assertTrue(self.bridge.settings().merged({'cron': '0 5 2 * * *'}).validate())


if __name__ == '__main__':
    unittest.main()
