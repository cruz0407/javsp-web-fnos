import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch
from javsp_web import storage, tasks, task_store


class CompletedCleanupTests(unittest.TestCase):
    def setUp(self):
        folder=self.enterContext(tempfile.TemporaryDirectory())
        self.root=Path(folder)
        old=storage.DATA_DIR
        for name,value in list(vars(storage).items()):
            if isinstance(value,Path) and value.is_relative_to(old):
                self.enterContext(patch.object(storage,name,self.root/'state'/value.relative_to(old)))
        self.enterContext(patch.object(tasks,'DATA_DIR',self.root/'state'))

    def record(self,id,status='succeeded',**extra):
        return {'id':id,'status':status,'created_at':'2026-11-04T00:00:00Z','input_directory':str(self.root/(id+'.mp4')),'file_name':id+'.mp4',**extra}

    def test_only_completed_idle_records_removed_and_media_untouched(self):
        video=self.root/'done.mp4';video.write_bytes(b'original video')
        nfo=self.root/'done.nfo';nfo.write_text('<movie/>')
        task_store.upsert_many([self.record('done'),self.record('failed','failed'),self.record('active','running'),self.record('waiting','queued'),self.record('images',image_retry_running=True)])
        result=tasks.clear_completed_tasks()
        self.assertEqual(result['deleted_ids'],['done'])
        self.assertEqual(result['deleted'],1)
        self.assertEqual(result['skipped'],1)
        self.assertEqual({item['id'] for item in storage.load_tasks()},{'failed','active','waiting','images'})
        self.assertEqual(video.read_bytes(),b'original video')
        self.assertEqual(nfo.read_text(),'<movie/>')

    def test_rechecks_state_after_snapshot(self):
        task_store.upsert_many([self.record('changed','running')])
        with patch.object(task_store,'completed_ids',return_value=['changed']):
            result=tasks.clear_completed_tasks()
        self.assertEqual(result['deleted'],0)
        self.assertEqual(result['skipped'],1)
        self.assertEqual(storage.get_task_record('changed')['status'],'running')

    def test_endpoint_uses_global_snapshot(self):
        from fastapi.testclient import TestClient
        with patch('threading.Thread.start'):
            from javsp_web import server
        self.enterContext(patch.dict(server.app.dependency_overrides,{server.current_user:lambda:{'username':'test','role':'admin'}}))
        task_store.upsert_many([self.record('one'),self.record('two'),self.record('bad','failed')])
        with TestClient(server.app) as client:
            response=client.post('/api/tasks/completed/clear')
        self.assertEqual(response.status_code,200)
        self.assertEqual(response.json()['deleted'],2)
        self.assertIsNotNone(storage.get_task_record('bad'))

    def test_failed_cleanup_keeps_active_and_catalog_records(self):
        from fastapi.testclient import TestClient
        with patch('threading.Thread.start'):
            from javsp_web import server
        self.enterContext(patch.dict(server.app.dependency_overrides, {server.current_user: lambda: {'username': 'test'}}))
        task_store.upsert_many([self.record('bad', 'failed'), self.record('done'),
                                self.record('repair', 'failed', image_retry_running=True), self.record('queued', 'queued')])
        task_store.catalog_discovery({'id': 'bad'})
        with TestClient(server.app) as client:
            response = client.post('/api/tasks/failed/clear')
        self.assertEqual(response.json(), {'deleted': 1, 'deleted_ids': ['bad'], 'skipped': 1})
        self.assertEqual({row['id'] for row in storage.load_tasks()}, {'done', 'repair', 'queued'})
        self.assertIsNotNone(task_store.catalog_artwork_record('bad'))
