import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from javsp_web import manual_copy, storage, task_store, tasks


class BatchSelectionTests(unittest.TestCase):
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
        with patch('threading.Thread.start'):
            from javsp_web import server
        self.server = server
        self.enterContext(patch.dict(server.app.dependency_overrides, {
            server.current_user: lambda: {'username': 'test', 'role': 'admin'},
        }))
        from fastapi.testclient import TestClient
        self.client = TestClient(server.app)
        self.addCleanup(self.client.close)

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

    def seed_42(self):
        cancelled = [self.record(f'cancelled-{index:02d}', 'cancelled',
                                 f'2026-12-01T00:{index:02d}:00Z') for index in range(39)]
        others = [
            self.record('done-one', 'succeeded', '2026-12-02T00:00:00Z'),
            self.record('failed-one', 'failed', '2026-12-02T01:00:00Z'),
            self.record('running-one', 'running', '2026-12-02T02:00:00Z'),
        ]
        task_store.upsert_many(cancelled + others)
        return [item['id'] for item in cancelled]

    def selection(self, **params):
        return self.client.get('/api/tasks/selection', params={'view': 'all', **params}).json()

    def test_snapshot_covers_all_pages_and_clear_only_selected(self):
        cancelled = self.seed_42()
        self.assertEqual(len(cancelled), 39)
        page = self.client.get('/api/tasks', params={'view': 'all', 'limit': 12, 'status': 'cancelled'}).json()
        self.assertEqual((page['total'], len(page['items'])), (39, 12))
        snapshot = self.selection(status='cancelled')
        self.assertEqual(snapshot['total'], 39)
        self.assertEqual({item['id'] for item in snapshot['items']}, set(cancelled))
        self.assertTrue(all(item['clearable'] for item in snapshot['items']))

        chosen = cancelled[:-1]
        result = self.client.post('/api/tasks/clear-batch', json={'ids': chosen}).json()
        self.assertEqual(result['deleted'], 38)
        self.assertEqual(set(result['deleted_ids']), set(chosen))
        self.assertEqual(result['skipped'], [])

        remaining = self.selection(status='cancelled')
        self.assertEqual([item['id'] for item in remaining['items']], [cancelled[-1]])
        statuses = {item['id']: item['status'] for item in self.selection()['items']}
        self.assertEqual(statuses, {cancelled[-1]: 'cancelled', 'done-one': 'succeeded',
                                    'failed-one': 'failed', 'running-one': 'running'})

    def test_selection_uses_committed_keyword_and_reports_zero_results(self):
        task_store.upsert_many([
            self.record('coast-cancelled', 'cancelled', '2026-12-01T00:00:00Z',
                        file_name='海岸 001.mp4', input_directory=str(self.root / '海岸 001.mp4')),
            self.record('coast-running', 'running', '2026-12-01T01:00:00Z',
                        file_name='海岸 002.mp4', input_directory=str(self.root / '海岸 002.mp4')),
            self.record('other-cancelled', 'cancelled', '2026-12-01T02:00:00Z'),
        ])
        page = self.client.get('/api/tasks', params={'view': 'all', 'limit': 12, 'query': '海岸'}).json()
        snapshot = self.selection(query='海岸')
        self.assertEqual(page['total'], 2)
        self.assertEqual([item['id'] for item in snapshot['items']], ['coast-running', 'coast-cancelled'])
        self.assertEqual(self.selection(query='海岸', status='cancelled')['total'], 1)
        self.assertEqual(self.selection(query='不存在')['total'], 0)
        empty = self.client.get('/api/tasks', params={'view': 'all', 'limit': 12, 'query': '不存在'}).json()
        self.assertEqual(empty['total'], 0)

    def test_clear_revalidates_live_busy_media_and_changed_rows(self):
        task_store.upsert_many([
            self.record('changed', 'running'),
            self.record('busy', 'failed', image_retry_running=True),
            self.record('media', 'failed', task_type='media'),
            self.record('queued', 'queued'),
            self.record('clearable', 'cancelled'),
        ])
        result = self.client.post('/api/tasks/clear-batch',
                                  json={'ids': ['changed', 'busy', 'media', 'queued', 'clearable', 'missing']}).json()
        self.assertEqual(result['deleted_ids'], ['clearable'])
        reasons = {item['id']: item['reason'] for item in result['skipped']}
        self.assertIn('执行中或排队中', reasons['changed'])
        self.assertIn('正在补图', reasons['busy'])
        self.assertIn('影片库记录', reasons['media'])
        self.assertIn('执行中或排队中', reasons['queued'])
        self.assertIn('不存在', reasons['missing'])
        self.assertEqual({item['id'] for item in self.selection()['items']},
                         {'changed', 'busy', 'media', 'queued'})

    def test_clear_batch_rejects_more_than_fifty_without_silent_truncation(self):
        response = self.client.post('/api/tasks/clear-batch', json={'ids': [f'id-{index}' for index in range(51)]})
        self.assertEqual(response.status_code, 422)
        response = self.client.post('/api/tasks/clear-batch', json={'ids': []})
        self.assertEqual(response.status_code, 422)

    def test_operator_can_clear_and_anonymous_is_rejected(self):
        task_store.upsert_many([self.record('one', 'cancelled'), self.record('two', 'cancelled')])
        self.enterContext(patch.dict(self.server.app.dependency_overrides, {
            self.server.current_user: lambda: {'username': 'operator', 'role': 'operator'},
        }))
        response = self.client.post('/api/tasks/clear-batch', json={'ids': ['one']})
        self.assertEqual(response.status_code, 200, response.text)
        self.assertEqual(response.json()['deleted_ids'], ['one'])
        self.enterContext(patch.dict(self.server.app.dependency_overrides, {}, clear=True))
        self.assertEqual(self.client.post('/api/tasks/clear-batch', json={'ids': ['two']}).status_code, 401)
        self.assertEqual(self.client.get('/api/tasks/selection').status_code, 401)

    def test_last_page_clear_clamps_pagination(self):
        cancelled = self.seed_42()
        self.client.post('/api/tasks/clear-batch', json={'ids': cancelled[36:]})
        page = self.client.get('/api/tasks', params={
            'view': 'all', 'limit': 12, 'offset': 36, 'status': 'cancelled',
        }).json()
        self.assertEqual((page['total'], page['offset'], len(page['items'])), (36, 24, 12))
        refreshed = self.client.get('/api/tasks', params={'view': 'all', 'limit': 12, 'status': 'cancelled'}).json()
        self.assertEqual(refreshed['metrics']['cancelled'], 36)

    def test_clear_keeps_library_identity_files_preset_manual_copy_and_children(self):
        video = self.root / 'mount' / 'ABC-123.mp4'
        video.parent.mkdir(parents=True, exist_ok=True)
        video.write_bytes(b'original-video')
        nfo = video.with_suffix('.nfo')
        nfo.write_text('<movie/>')
        storage.save_preset({'id': 'default', 'name': '默认预设', 'mode': 'form', 'form': {}})
        manual_copy.update('ABC-123', values={'title': '人工标题'})
        parent = {'id': 'scan-parent', 'status': 'succeeded', 'created_at': '2026-12-01T00:00:00Z',
                  'task_type': 'scan', 'input_directory': str(video.parent), 'file_name': 'scan-parent',
                  'finished_at': '2026-12-01T00:00:00Z'}
        task_store.upsert(parent)
        task_store.upsert_many([self.record('ABC-123', 'succeeded', '2026-12-01T01:00:00Z',
                                            task_type='scrape', batch_id='scan-parent',
                                            metadata_override={'title': '人工标题'})])
        video.write_bytes(b'original-video')
        task_store.upsert_many([self.record('child-unselected', 'failed', '2026-12-01T02:00:00Z',
                                            batch_id='scan-parent')])
        with task_store.connection() as db:
            added_before = db.execute('SELECT film_key, added_at FROM film_added ORDER BY film_key').fetchall()
        self.assertTrue(added_before)

        result = self.client.post('/api/tasks/clear-batch', json={'ids': ['scan-parent', 'ABC-123']}).json()
        self.assertEqual(set(result['deleted_ids']), {'scan-parent', 'ABC-123'})

        self.assertIsNotNone(storage.get_task_record('child-unselected'))
        self.assertEqual(video.read_bytes(), b'original-video')
        self.assertEqual(nfo.read_text(), '<movie/>')
        self.assertIsNotNone(storage.get_preset('default'))
        self.assertEqual(manual_copy.get('ABC-123')['title'], '人工标题')
        catalog = task_store.catalog()
        self.assertEqual([item['id'] for item in catalog['items']], ['ABC-123'])
        with task_store.connection() as db:
            self.assertEqual([tuple(row) for row in db.execute('SELECT film_key, added_at FROM film_added').fetchall()],
                             [tuple(row) for row in added_before])
            self.assertEqual(db.execute('SELECT count(*) FROM library_films').fetchone()[0], 1)

    def test_terminal_smart_plan_record_is_clearable(self):
        task_store.upsert_many([self.record('plan', 'failed', task_type='gap',
                                            gap_plan={'phase': 'done', 'checked': 3, 'total': 3})])
        result = self.client.post('/api/tasks/clear-batch', json={'ids': ['plan']}).json()
        self.assertEqual(result['deleted_ids'], ['plan'])
        self.assertEqual(task_store.record('plan'), None)


if __name__ == '__main__':
    unittest.main()