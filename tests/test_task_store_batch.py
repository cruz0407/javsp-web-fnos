"""Batch selection and active-task reads for the task store (route D)."""
from contextlib import contextmanager
import json
from pathlib import Path
import sys
import tempfile
import threading
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp_web import artwork_repair, storage, task_actions, task_scans, task_store, tasks


class TaskStoreBatchTests(unittest.TestCase):
    def setUp(self):
        folder = self.enterContext(tempfile.TemporaryDirectory())
        self.root = Path(folder)
        old = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(old):
                self.enterContext(patch.object(storage, name, self.root / 'state' / value.relative_to(old)))
        self.enterContext(patch.object(tasks, 'DATA_DIR', self.root / 'state'))
        self.enterContext(patch.object(tasks, '_logs', {}))
        self.enterContext(patch.object(tasks, '_processes', {}))
        self.enterContext(patch.object(tasks, '_cancelled_tasks', set()))
        self.enterContext(patch.object(artwork_repair, 'running_jobs', set()))

    def record(self, task_id, status='cancelled', created_at='2026-12-01T00:00:00Z', **extra):
        video = self.root / 'mount' / f'{task_id}.mp4'
        video.parent.mkdir(parents=True, exist_ok=True)
        video.write_bytes(b'video-' + task_id.encode())
        return {
            'id': task_id, 'status': status, 'created_at': created_at,
            'input_directory': str(video), 'input_files': [str(video)],
            'file_name': f'{task_id}.mp4', 'preset_id': 'default', 'task_type': 'scrape',
            'finished_at': created_at, **extra,
        }

    def test_selection_across_pages_clears_38_of_39_and_keeps_the_last(self):
        dates = [f'2026-12-01T00:{index:02d}:00Z' for index in range(39)]
        cancelled = [self.record(f'cancelled-{index:02d}', created_at=dates[index]) for index in range(39)]
        task_store.upsert_many(cancelled + [self.record('done', 'succeeded', '2026-12-02T00:00:00Z')])

        snapshot = task_store.selection(status='cancelled')
        self.assertEqual(snapshot['total'], 39)
        self.assertTrue(all(item['clearable'] for item in snapshot['items']))
        chosen = [item['id'] for item in snapshot['items'][:-1]]
        first_page = task_store.page(limit=12, status='cancelled')
        self.assertEqual((first_page['total'], len(first_page['items'])), (39, 12))

        result = task_store.delete_selected(chosen)
        self.assertEqual(len(result['deleted_ids']), 38)
        self.assertEqual(set(result['deleted_ids']), set(chosen))
        self.assertEqual(result['skipped'], [])

        remaining = task_store.selection(status='cancelled')
        self.assertEqual([item['id'] for item in remaining['items']], ['cancelled-00'])
        page = task_store.page(limit=12, offset=24, status='cancelled')
        self.assertEqual((page['total'], page['offset'], len(page['items'])), (1, 0, 1))
        self.assertEqual(page['items'][0]['id'], 'cancelled-00')

    def test_sixty_one_selected_rows_clear_in_two_batches_and_duplicates_are_ignored(self):
        records = [self.record(f'row-{index:02d}') for index in range(61)]
        task_store.upsert_many(records)
        ids = [item['id'] for item in records]

        first = task_store.delete_selected(ids[:50])
        second = task_store.delete_selected(ids[50:] + [ids[50], ids[50]])
        self.assertEqual((len(first['deleted_ids']), len(second['deleted_ids'])), (50, 11))
        self.assertEqual(set(first['deleted_ids']) | set(second['deleted_ids']), set(ids))
        self.assertEqual(task_store.selection()['total'], 0)

        repeated = task_store.delete_selected(ids)
        self.assertEqual(repeated['deleted_ids'], [])
        self.assertTrue(all('不存在' in item['reason'] for item in repeated['skipped']))

    def test_clear_revalidates_payload_after_reading_the_committed_summary(self):
        task_store.upsert_many([
            self.record('busy', 'cancelled', image_retry_running=False),
            self.record('media', 'cancelled', task_type='scrape'),
        ])
        # Simulate a stale summary: selection reads these flags, the delete boundary
        # must still re-read the payload before removing a row.
        with task_store.connection() as db:
            payload = json.loads(db.execute("SELECT payload FROM tasks WHERE id='busy'").fetchone()[0])
            payload['image_retry_running'] = True
            db.execute('UPDATE tasks SET payload=? WHERE id=?', (json.dumps(payload), 'busy'))
            payload = json.loads(db.execute("SELECT payload FROM tasks WHERE id='media'").fetchone()[0])
            payload['task_type'] = 'media'
            db.execute('UPDATE tasks SET payload=? WHERE id=?', (json.dumps(payload), 'media'))

        result = task_store.delete_selected(['busy', 'media'])
        self.assertEqual(result['deleted_ids'], [])
        reasons = {item['id']: item['reason'] for item in result['skipped']}
        # The write boundary rejected both rows even though the committed summary
        # looked idle; neither flag nor task type may be trusted without revalidation.
        self.assertIn('状态已变化', reasons['busy'])
        self.assertIn('状态已变化', reasons['media'])
        self.assertEqual(set(task_store.selection()['items'][0]), {'id', 'status', 'retryable', 'clearable'})

    def test_active_records_returns_only_active_rows_with_scope_fields(self):
        archive = [self.record(f'archive-{index:03d}', 'succeeded') for index in range(300)]
        running = self.record('running-one', 'running', input_files=['/mount/A.mp4'],
                              file_organizer={'organized_files': ['/mount/A.mp4']},
                              gap_plan={'phase': 'scan', 'checked': 1, 'total': 2})
        flagged = self.record('flagged-one', 'succeeded', image_retry_running=True,
                              input_files=['/mount/B.mp4'])
        task_store.upsert_many(archive + [running, flagged])
        with patch.dict(tasks._processes, {'stopping': object()}):
            task_store.upsert(self.record('stopping', 'cancelled', input_directory='/mount/C.mp4'))
            active = {item['id']: item for item in task_actions.active_records()}
        self.assertEqual(set(active), {'running-one', 'flagged-one', 'stopping'})
        self.assertEqual(active['running-one']['input_files'], ['/mount/A.mp4'])
        self.assertEqual(active['running-one']['file_organizer'], {'organized_files': ['/mount/A.mp4']})
        self.assertEqual(active['running-one']['gap_plan'], {'phase': 'scan', 'checked': 1, 'total': 2})
        self.assertEqual(active['running-one']['preset_id'], 'default')
        self.assertEqual(active['stopping']['status'], 'cancelled')
        self.assertNotIn('archive-000', active)

    def test_active_records_releases_the_task_lock_during_its_database_read(self):
        task_store.upsert(self.record('running-one', 'running'))
        real_connection = task_store.connection
        reading = threading.Event()
        release = threading.Event()
        failures = []

        @contextmanager
        def slow_connection():
            reading.set()
            release.wait(5)
            with real_connection() as db:
                yield db

        def run():
            try:
                task_actions.active_records()
            except Exception as exc:  # pragma: no cover - surfaced below
                failures.append(exc)

        with patch.object(task_store, 'connection', slow_connection):
            worker = threading.Thread(target=run)
            worker.start()
            self.assertTrue(reading.wait(5))
            acquired = tasks._lock.acquire(timeout=0.2)
            try:
                self.assertTrue(acquired, 'active task reads must not hold the task lock during database I/O')
            finally:
                if acquired:
                    tasks._lock.release()
                release.set()
                worker.join(5)
        self.assertEqual(failures, [])

    def test_repeated_retry_ids_create_one_scan(self):
        task_store.upsert(self.record('failed-one', 'failed', finished_at='2026-12-01T00:00:00Z'))
        with patch('javsp_web.storage.get_preset', return_value={'id': 'default'}), \
                patch.object(task_scans, 'submit_scan', return_value={'id': 'scan-new', 'status': 'queued'}) as submit:
            result = task_actions.retry_batch(['failed-one', 'failed-one'])
        self.assertEqual(result['count'], 1)
        self.assertEqual(result['tasks'], [{'id': 'scan-new', 'status': 'queued'}])
        self.assertEqual(submit.call_count, 1)
        self.assertEqual(task_store.record('failed-one')['retry_task_id'], 'scan-new')

    def test_catalog_metrics_cache_is_scoped_to_each_task_store(self):
        task_store.upsert_many([self.record('one', 'succeeded'), self.record('two', 'failed')])
        self.assertEqual(task_store.catalog_metrics()['total'], 2)
        with patch.object(storage, 'TASKS_DB_FILE', self.root / 'other-state' / 'tasks.db'):
            task_store.upsert_many([self.record('other', 'queued')])
            self.assertEqual(task_store.catalog_metrics()['total'], 1)
        self.assertEqual(task_store.catalog_metrics()['total'], 2)


if __name__ == '__main__':
    unittest.main()