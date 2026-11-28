import unittest
import os
from unittest.mock import patch
import test_task_scans as fixtures
from javsp_web import storage, tasks, task_scans, task_store


class DailyWorkflowTests(unittest.TestCase):
    setUp=fixtures.ScanTests.setUp
    files=fixtures.ScanTests.files

    def test_same_active_scan_is_reused_without_filesystem_io(self):
        path=str(self.root/'offline')
        task_store.load()
        with patch('pathlib.Path.exists',side_effect=AssertionError('mount I/O')):
            first=task_scans.submit_scan(path,'default',skip_scraped=True)
            second=task_scans.submit_scan(path,'default',skip_scraped=True)
        self.assertEqual(first['id'],second['id'])
        self.enqueue.assert_called_once()

    def test_single_manifest_and_typed_path_share_scan_scope(self):
        file=str(self.root/'movie.mp4')
        first=task_scans.submit_scan(file,input_files=[file])
        again=task_scans.submit_scan(file)
        self.assertEqual(first['id'],again['id'])

    def test_explicit_part_manifest_does_not_replace_typed_whole_movie_scope(self):
        part,other=self.files('ABC-123-CD1.mp4','ABC-123-CD2.mp4')
        first=task_scans.submit_scan(str(part),input_files=[str(part)])
        whole=task_scans.submit_scan(str(part))
        self.assertNotEqual(first['id'],whole['id'])

    def test_overlapping_scans_only_commit_one_task_for_same_file(self):
        paths=self.files('ABC-123.mp4','XYZ-789.mp4')
        a=task_scans.submit_scan(str(paths[0]),input_files=[str(paths[0])])
        b=task_scans.submit_scan(str(paths[0].parent))
        task_scans.run_scan(a);task_scans.run_scan(b)
        children=[r for r in storage.load_tasks() if r.get('task_type')!='scan']
        self.assertEqual(len(children),2)
        self.assertEqual(storage.get_task_record(b['id'])['scan']['skipped_active'],1)

    def test_batch_retry_preserves_manifest_and_preset_and_is_idempotent(self):
        storage.save_preset({'id':'special','name':'special','mode':'form','form':{}})
        paths=self.files('ABC-123-CD1.mp4','ABC-123-CD2.mp4')
        record={'id':'failed-original','status':'failed','input_directory':str(paths[0]),'input_files':list(map(str,paths)),'preset_id':'special','task_type':'scrape','created_at':'2026-11-04'}
        task_store.upsert(record)
        result=self.client.post('/api/tasks/retry-batch',json={'ids':['failed-original']})
        self.assertEqual(result.status_code,202,result.text)
        created=result.json()['tasks'][0]
        self.assertEqual(created['input_files'],list(map(str,paths)))
        self.assertEqual(created['preset_id'],'special')
        self.assertFalse(created['skip_scraped'])
        self.assertEqual(created['retry_of'],'failed-original')
        again=self.client.post('/api/tasks/retry-batch',json={'ids':['failed-original']})
        self.assertEqual(again.json()['count'],0)
        self.assertEqual(len(again.json()['skipped']),1)
        self.assertEqual(storage.get_task_record('failed-original')['status'],'failed')

    def test_batch_retry_skips_running_success_busy_missing_and_media(self):
        task_store.upsert_many([{'id':i,'status':status,'task_type':kind,'input_directory':'/fixture','preset_id':'default','image_retry_running':busy} for i,status,kind,busy in [('running','running','scrape',False),('success','succeeded','scrape',False),('busy','failed','scrape',True),('media','failed','media',False)]])
        result=self.client.post('/api/tasks/retry-batch',json={'ids':['running','success','busy','media','missing']})
        self.assertEqual(result.status_code,202,result.text)
        self.assertEqual(result.json()['count'],0)
        self.assertEqual(len(result.json()['skipped']),5)
        self.assertEqual(self.client.post('/api/tasks/retry-batch',json={'ids':['x']*51}).status_code,422)

    def test_retry_does_not_claim_an_existing_scan_uses_original_preset(self):
        storage.save_preset({'id':'original','name':'original','mode':'form','form':{}})
        task_store.upsert({'id':'bad','status':'failed','input_directory':'/fixture','preset_id':'original'})
        active=task_scans.submit_scan('/fixture','different',skip_scraped=True)
        result=self.client.post('/api/tasks/retry-batch',json={'ids':['bad']}).json()
        self.assertEqual(result['count'],0)
        self.assertIn(active['id'],result['skipped'][0]['reason'])

    def test_sync_schedule_creation_also_excludes_active_files(self):
        file=self.files('ABC-123.mp4')[0]
        first=tasks.create_tasks(str(file))
        second=tasks.create_tasks(str(file),source='schedule')
        self.assertEqual(len(first),1)
        self.assertEqual(second,[])

    def test_cancelled_live_process_keeps_file_reserved(self):
        from javsp_web.task_actions import filter_active_children
        path='/fixture/movie.mp4'
        task_store.upsert({'id':'exiting','status':'cancelled','input_directory':path})
        with patch.dict(tasks._processes,{'exiting':object()}):
            kept,skipped=filter_active_children([{'id':'new','input_directory':path}])
        self.assertEqual(kept,[])
        self.assertEqual(len(skipped),1)

    def test_original_retry_targets_failed_children_not_successful_scan(self):
        storage.save_preset({'id':'original','name':'original','mode':'form','form':{}})
        task_store.upsert_many([
            {'id':'origin','status':'failed','task_type':'scan','input_directory':'/fixture','retry_task_id':'scan'},
            {'id':'scan','status':'succeeded','task_type':'scan','input_directory':'/fixture'},
            {'id':'failed-child','status':'failed','batch_id':'scan','input_directory':'/fixture/fail.mp4','input_files':['/fixture/fail.mp4'],'preset_id':'original'},
            {'id':'good-child','status':'succeeded','batch_id':'scan','input_directory':'/fixture/good.mp4'},
        ])
        result=self.client.post('/api/tasks/retry-batch',json={'ids':['origin']}).json()
        self.assertEqual(result['count'],1)
        self.assertEqual(result['tasks'][0]['input_files'],[os.path.abspath('/fixture/fail.mp4')])
        self.assertEqual(result['tasks'][0]['preset_id'],'original')
        again=self.client.post('/api/tasks/retry-batch',json={'ids':['origin']}).json()
        self.assertEqual(again['count'],0)

    def test_deleted_preset_does_not_silently_fall_back_on_bulk_retry(self):
        task_store.upsert({'id':'bad-preset','status':'failed','input_directory':'/fixture','preset_id':'deleted'})
        result=self.client.post('/api/tasks/retry-batch',json={'ids':['bad-preset']}).json()
        self.assertEqual(result['count'],0)
        self.assertIn('预设已删除',result['skipped'][0]['reason'])

    def test_selected_status_checks_only_exact_files(self):
        a,b=self.files('ABC-123.mp4','XYZ-789.mp4')
        b.with_suffix('.nfo').write_text('<movie><title>Test title</title></movie>')
        response=self.client.post('/api/scrape-status',json={'path':str(a),'input_files':[str(a),str(b)]})
        self.assertEqual(response.status_code,200,response.text)
        self.assertEqual(response.json()['total'],2)
        self.assertEqual(response.json()['scraped'],1)

    def test_all_api_submissions_default_to_skip_scraped(self):
        response=self.client.post('/api/tasks',json={'input_directory':'/fixture'})
        self.assertEqual(response.status_code,202,response.text)
        self.assertTrue(response.json()['tasks'][0]['skip_scraped'])

    def test_successful_image_repair_notifies_sync_after_persist(self):
        order=[]
        record={'id':'images','status':'succeeded','image_retry_running':True}
        progress={'image_sources':{},'output':{'fanart_file':str(self.root/'fanart.jpg')}}
        with patch.object(tasks,'_append_task_event'),patch.object(tasks,'_persist',side_effect=lambda t:order.append('saved')),patch.object(tasks,'_notify_fnos_after_scrape',side_effect=lambda t:order.append('notified')):
            tasks._retry_task_images(record,progress)
        self.assertEqual(order,['saved','notified'])

    def test_failed_image_repair_never_notifies_sync(self):
        record={'id':'images','status':'succeeded','image_retry_running':True}
        progress={'image_sources':{'cover_urls':['test-url']},'output':{'fanart_file':str(self.root/'fanart.jpg')}}
        with patch.object(tasks,'_append_task_event'),patch.object(tasks,'_persist'),patch.object(tasks,'_download_retry_image',side_effect=OSError('offline')),patch.object(tasks,'_notify_fnos_after_scrape') as notify:
            tasks._retry_task_images(record,progress)
        notify.assert_not_called()


class SyncHistoryTests(unittest.TestCase):
    def setUp(self):
        import tempfile
        from pathlib import Path
        self.root=Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.enterContext(patch.object(storage,'DATA_DIR',self.root))

    def test_history_restores_and_caps_details(self):
        from javsp_web.fnos_bridge.manager import BridgeManager
        from javsp_web.fnos_bridge import history
        run={'dry_run':False,'updated':250,'failed':0,'finished_at':1,'results':[{'name':str(i),'status':'完成','detail':'ok'} for i in range(250)]}
        for i in range(22):history.append_run({**run,'finished_at':i+1})
        bridge=BridgeManager()
        records=bridge.history()
        self.assertEqual(len(records),20)
        self.assertEqual(records[0]['finished_at'],22)
        self.assertEqual(len(records[0]['results']),200)
        self.assertEqual(records[0]['results_total'],250)
        self.assertEqual(bridge.status()['last_run']['finished_at'],22)

    def test_successful_and_failed_runs_persist_without_breaking_result(self):
        from javsp_web.fnos_bridge.manager import BridgeManager
        bridge=BridgeManager()
        with patch('javsp_web.fnos_bridge.manager.run_once',return_value={'updated':1,'failed':0,'finished_at':1,'results':[]}):
            result=bridge.run_now(block=True)
        self.assertEqual(result['updated'],1)
        self.assertEqual(BridgeManager().history()[0]['updated'],1)
        with patch('javsp_web.fnos_bridge.manager.run_once',side_effect=OSError('offline')):
            bridge.run_now(block=True)
        self.assertIn('offline',BridgeManager().history()[0]['error'])

    def test_history_failure_is_reported_but_sync_remains_success(self):
        from javsp_web.fnos_bridge.manager import BridgeManager
        bridge=BridgeManager()
        with patch('javsp_web.fnos_bridge.manager.run_once',return_value={'updated':1,'failed':0,'results':[]}),patch('javsp_web.fnos_bridge.history.append_run',side_effect=OSError('disk full')):
            result=bridge.run_now(block=True)
        self.assertEqual(result['updated'],1)
        self.assertTrue(any('历史' in line and 'disk full' in line for line in bridge.logs()))

    def test_manual_sync_requests_subtitle_refresh_but_dry_run_does_not(self):
        from javsp_web.fnos_bridge.manager import BridgeManager

        bridge = BridgeManager()
        with patch('javsp_web.fnos_bridge.manager.run_once', side_effect=lambda *a, **kw: {'found': 0}), \
             patch('javsp_web.subtitles._refresh', return_value=1) as refresh:
            bridge.run_now(block=True, dry_run=True, refresh_subtitles=True)
            bridge.run_now(block=True)
            refresh.assert_not_called()
            bridge.run_now(block=True, refresh_subtitles=True)
            refresh.assert_called_once_with()
        self.assertTrue(any('飞牛字幕已登记 1 条' in line for line in bridge.logs()))
