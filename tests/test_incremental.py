import tempfile
import os
import time
import unittest
from pathlib import Path
from unittest.mock import patch
from PIL import Image
from javsp_web import storage


class IncrementalTests(unittest.TestCase):
    def setUp(self):
        self.root=Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.enterContext(patch.object(storage,'DATA_DIR',self.root/'state'))
        self.enterContext(patch.object(storage,'TASKS_DB_FILE',self.root/'state'/'tasks.db'))
        self.enterContext(patch.object(storage,'TASKS_FILE',self.root/'state'/'tasks.json'))
        self.folder=self.root/'movies';self.folder.mkdir()
        self.video=self.folder/'ABC-123.mp4';self.video.write_bytes(b'x'*300000);os.utime(self.video,(time.time()-60,time.time()-60))

    def nfo(self,text='<movie><title>Title</title><uniqueid type="num">ABC-123</uniqueid></movie>'):
        path=self.folder/'movie.nfo';path.write_text(text,encoding='utf-8');return path

    def images(self):
        for name in ('poster.jpg','fanart.jpg','preview.jpg'):Image.new('RGB',(10,10)).save(self.folder/name)

    def decide(self):
        from javsp_web.incremental import Inspector
        return Inspector().classify(self.video)

    def test_new_empty_broken_and_conflicting_nfo(self):
        self.assertEqual(self.decide()['state'],'new')
        for text in ('<movie/>','broken','<movie><title>T</title><uniqueid type="num">XYZ-789</uniqueid></movie>','<!DOCTYPE movie><movie><title>T</title></movie>'):
            self.nfo(text);self.assertEqual(self.decide()['state'],'review',text)

    def test_valid_metadata_requires_images_and_no_source_needs_review(self):
        self.nfo();self.assertEqual(self.decide()['state'],'review')
        self.images();self.assertEqual(self.decide()['state'],'complete')

    def test_index_survives_task_deletion_and_unchanged_skips_hashing(self):
        from javsp_web import media_index
        self.nfo();self.images();self.assertEqual(self.decide()['state'],'complete')
        self.assertIsNotNone(media_index.lookup(self.video))
        with patch.object(media_index,'fingerprint',side_effect=AssertionError('unnecessary video reads')):
            self.assertEqual(self.decide()['state'],'complete')

    def test_scan_cache_skips_unchanged_nfo_and_rechecks_an_edit(self):
        from javsp_web.incremental import Inspector
        self.nfo(); self.images()
        self.assertEqual(Inspector().classify_group([self.video], cached=True)['state'], 'complete')
        with patch.object(Inspector, 'metadata', side_effect=AssertionError('NFO reopened')):
            self.assertEqual(Inspector().classify_group([self.video], cached=True)['state'], 'complete')
        self.nfo('<movie><title>Changed</title><uniqueid type="num">XYZ-789</uniqueid></movie>')
        self.assertEqual(Inspector().classify_group([self.video], cached=True)['state'], 'review')

    def test_cache_hit_restores_missing_catalog_entry(self):
        from javsp_web import task_store
        from javsp_web.incremental import Inspector

        self.nfo(); self.images()
        Inspector().classify_group([self.video], cached=True)
        film_id = task_store.catalog()['items'][0]['id']
        task_store.delete_catalog_entries([film_id])
        with patch.object(Inspector, 'classify', side_effect=AssertionError('full scan on cache hit')):
            Inspector().classify_group([self.video], cached=True)
        self.assertIsNotNone(task_store.catalog_detail(film_id))

    def test_file_replacement_is_review_even_with_valid_nfo(self):
        self.nfo();self.images();self.decide()
        self.video.write_bytes(b'z'*300000);os.utime(self.video,(time.time()-30,time.time()-30))
        self.assertEqual(self.decide()['state'],'review')

    def test_move_fingerprint_is_only_hint_and_identity_still_checked(self):
        self.nfo();self.images();self.decide()
        renamed=self.folder/'ABC-123-renamed.mp4';self.video.rename(renamed)
        from javsp_web.incremental import Inspector
        self.assertEqual(Inspector().classify(renamed)['state'],'complete')
        self.nfo('<movie><title>T</title><uniqueid type="num">XYZ-789</uniqueid></movie>')
        self.assertEqual(Inspector().classify(renamed)['state'],'review')

    def test_nfo_series_is_kept_in_the_indexed_catalog_metadata(self):
        from javsp_web import task_store
        self.nfo('<movie><title>Title</title><uniqueid type="num">ABC-123</uniqueid>'
                 '<set><name>旧系列</name></set><actor><name>Alice</name></actor></movie>')
        self.images()
        from javsp_web.incremental import Inspector
        self.assertEqual(Inspector().classify_group([self.video], cached=True)['state'], 'complete')
        film_id = task_store.catalog()['items'][0]['id']
        metadata = task_store.catalog_detail(film_id)['progress']['metadata']
        self.assertEqual(metadata['series'], '旧系列')
        self.assertEqual(metadata['actress'], ['Alice'])

    def test_trusted_sources_allow_missing_only_repair(self):
        from javsp_web import media_index
        self.nfo();self.images();self.decide()
        row=media_index.lookup(self.video)
        row['artwork']={'cover_urls':['https://example.test/cover'],'preview_pics':[],'fanart_file':str(self.folder/'fanart.jpg'),'poster_file':str(self.folder/'poster.jpg'),'save_dir':str(self.folder)}
        media_index.save(row)
        (self.folder/'poster.jpg').unlink()
        decision=self.decide();self.assertEqual(decision['state'],'repair');self.assertEqual(len(decision['missing']),1)

    def test_generic_nfo_never_claims_other_movie_in_mixed_folder(self):
        self.nfo();self.images();(self.folder/'XYZ-789.mp4').write_bytes(b'video')
        self.assertEqual(self.decide()['state'],'review')

    def test_mixed_folder_cannot_share_generic_artwork_even_with_exact_nfos(self):
        (self.folder/'ABC-123.nfo').write_text('<movie><title>A</title></movie>')
        second=self.folder/'XYZ-789.mp4';second.write_bytes(b'video');os.utime(second,(time.time()-60,time.time()-60))
        (self.folder/'XYZ-789.nfo').write_text('<movie><title>B</title></movie>')
        self.images()
        self.assertEqual(self.decide()['state'],'review')

    def test_unrelated_same_name_sidecar_does_not_block_a_new_video(self):
        second=self.folder/'XYZ-789.mp4';second.write_bytes(b'video')
        (self.folder/'XYZ-789.nfo').write_text('<movie><title>Other</title></movie>')
        self.assertEqual(self.decide()['state'],'new')

    def test_scan_availability_records_missing_poster_and_existing_stills(self):
        from javsp_web.incremental import Inspector

        self.nfo(); self.images()
        (self.folder / 'poster.jpg').unlink()
        gallery = self.folder / 'extrafanart'
        gallery.mkdir()
        Image.new('RGB', (32, 48), 'blue').save(gallery / 'still.jpg')
        result = Inspector().classify_group([self.video], cached=True)
        self.assertEqual(result['availability'], {'nfo': True, 'title': True, 'plot': False, 'poster': False, 'fanart': True, 'stills': 1, 'preview': True})

    def test_valid_gallery_needs_no_numbered_still_repair(self):
        from javsp_web import media_index

        self.nfo(); self.images(); self.decide()
        record = media_index.lookup(self.video)
        record['artwork'] = {'fanart_file': str(self.folder / 'fanart.jpg'),
                             'poster_file': str(self.folder / 'poster.jpg'),
                             'preview_pics': ['https://example.test/still']}
        media_index.save(record)
        gallery = self.folder / 'extrafanart'
        gallery.mkdir()
        (gallery / 'existing.jpg').write_bytes(b'broken image')
        self.assertEqual(self.decide()['state'], 'repair')
        Image.new('RGB', (32, 48), 'blue').save(gallery / 'existing.jpg')
        self.assertEqual(self.decide()['state'], 'complete')

    def test_repair_obeys_disabled_extra_fanart_preset(self):
        from javsp_web import media_index
        from javsp_web.artwork_repair import repair
        self.nfo();self.images();self.decide()
        row=media_index.lookup(self.video);row['artwork']={'cover_urls':['https://example.test/cover'],'preview_pics':['https://example.test/still'],'fanart_file':str(self.folder/'fanart.jpg'),'poster_file':str(self.folder/'poster.jpg'),'save_dir':str(self.folder)};media_index.save(row)
        (self.folder/'poster.jpg').unlink()
        with patch('javsp_web.tasks._download_retry_image',side_effect=AssertionError('disabled extra image downloaded')):
            repair([str(self.video)],lambda:None,{'summarizer':{'extra_fanarts':{'enabled':False}}})
        self.assertFalse((self.folder/'extrafanart').exists())

    def test_multipart_group_has_one_decision_and_preserves_all_parts(self):
        self.video.unlink();self.nfo();self.images()
        parts=[self.folder/'ABC-123-CD1.mp4',self.folder/'ABC-123-CD2.mp4']
        for part in parts:
            part.write_bytes(b'x'*40);os.utime(part,(time.time()-60,time.time()-60))
        from javsp_web.incremental import Inspector
        result=Inspector().classify_group(parts)
        self.assertEqual(result['state'],'complete')
        self.assertEqual(len(result['files']),2)

    def test_repair_never_overwrites_valid_images_or_moves_media(self):
        from javsp_web import media_index
        from javsp_web.artwork_repair import repair
        self.nfo();self.images();self.decide()
        row=media_index.lookup(self.video)
        row['artwork']={'cover_urls':['https://example.test/cover'],'preview_pics':[],'fanart_file':str(self.folder/'fanart.jpg'),'poster_file':str(self.folder/'poster.jpg'),'save_dir':str(self.folder)}
        media_index.save(row);(self.folder/'poster.jpg').unlink()
        original=(self.folder/'fanart.jpg').read_bytes();video=self.video.read_bytes();nfo=(self.folder/'movie.nfo').read_bytes()
        with patch('javsp_web.tasks._download_retry_image',side_effect=AssertionError('existing fanart usable')):
            repair([str(self.video)],lambda:None)
        self.assertEqual((self.folder/'fanart.jpg').read_bytes(),original)
        self.assertEqual(self.video.read_bytes(),video);self.assertEqual((self.folder/'movie.nfo').read_bytes(),nfo)
        self.assertEqual(self.decide()['state'],'complete')

    def test_placeholder_cover_and_still_do_not_stop_other_stills(self):
        from javsp_web import media_index
        from javsp_web.artwork_repair import repair

        self.nfo(); self.images(); self.decide()
        row = media_index.lookup(self.video)
        row['artwork'] = {'cover_urls': ['cover'], 'preview_pics': ['bad', 'good'],
                          'fanart_file': str(self.folder / 'fanart.jpg'),
                          'poster_file': str(self.folder / 'poster.jpg')}
        media_index.save(row)
        (self.folder / 'fanart.jpg').unlink()

        def download(url, target):
            if url != 'good':
                raise ValueError('图片源返回占位图（NOW PRINTING / 无图片），未保存')
            Image.new('RGB', (32, 48), 'blue').save(target)

        with patch('javsp_web.tasks._download_retry_image', side_effect=download):
            repair([str(self.video)], lambda: None)
        self.assertTrue((self.folder / 'extrafanart' / '1.png').is_file())


    def test_recent_write_and_active_job_defer(self):
        os.utime(self.video,None)
        self.assertEqual(self.decide()['state'],'deferred')
        os.utime(self.video,(time.time()-60,time.time()-60))
        with patch('javsp_web.task_actions.active_records',return_value=[{'id':'active','input_directory':str(self.video),'status':'queued'}]):
            self.assertEqual(self.decide()['state'],'deferred')

    def test_directory_is_enumerated_once_per_inspection(self):
        self.nfo();self.images()
        from javsp_web.incremental import Inspector
        inspector=Inspector()
        original=os.scandir
        calls=[]
        def read(path):calls.append(path);return original(path)
        with patch('javsp_web.incremental.os.scandir',read):
            inspector.classify(self.video);inspector.classify(self.video)
        self.assertEqual(calls.count(self.folder),1)

    def test_utf16_entity_declaration_is_rejected(self):
        path=self.nfo();path.write_bytes('<!DOCTYPE movie [<!ENTITY x "oops">]><movie><title>&x;</title></movie>'.encode('utf-16'))
        self.assertEqual(self.decide()['state'],'review')

    def test_index_remains_after_success_task_cleanup(self):
        from javsp_web import media_index,task_store,tasks
        self.nfo();self.images();self.decide()
        old=storage.DATA_DIR
        with patch.object(storage,'TASKS_DB_FILE',old/'tasks.db'),patch.object(storage,'TASKS_FILE',old/'tasks.json'):
            task_store.upsert({'id':'finished','status':'succeeded','input_directory':str(self.video)})
            self.assertEqual(tasks.clear_completed_tasks()['deleted'],1)
        self.assertIsNotNone(media_index.lookup(self.video))

    def test_successful_output_registers_sources_even_with_recent_mtime(self):
        from javsp_web import media_index
        self.nfo();self.images();os.utime(self.video,None)
        media_index.remember_task({'status':'succeeded','input_files':[str(self.video)],'image_sources':{'cover_urls':['https://example.test/a'],'preview_pics':[]},'image_output':{'save_dir':str(self.folder),'fanart_file':str(self.folder/'fanart.jpg'),'poster_file':str(self.folder/'poster.jpg')}})
        row=media_index.lookup(self.video)
        self.assertEqual(row['artwork']['cover_urls'],['https://example.test/a'])

    def test_outside_artwork_target_is_never_repaired(self):
        from javsp_web import media_index
        self.nfo();self.images();self.decide()
        row=media_index.lookup(self.video);row['artwork']={'fanart_file':str(self.root/'outside.jpg'),'poster_file':str(self.folder/'poster.jpg'),'cover_urls':['https://example.test/cover']};media_index.save(row)
        self.assertEqual(self.decide()['state'],'review')


class IncrementalScanTests(unittest.TestCase):
    def setUp(self):
        import test_task_scans
        test_task_scans.ScanTests.setUp(self)

    def movie(self,name,nfo=None,images=False):
        folder=self.root/name;folder.mkdir();video=folder/(name+'.mp4');video.write_bytes(b'x'*100)
        os.utime(video,(time.time()-60,time.time()-60))
        if nfo:(folder/'movie.nfo').write_text(nfo)
        if images:
            for kind in ('poster','fanart','preview'):Image.new('RGB',(10,10)).save(folder/(kind+'.jpg'))
        return video

    def test_scan_mixes_new_complete_review_and_repair(self):
        from javsp_web import tasks,task_scans,media_index
        from javsp_web.incremental import Inspector
        new=self.movie('ABC-123')
        done=self.movie('DEF-456','<movie><title>Done</title></movie>',True)
        bad=self.movie('XYZ-789','<movie/>')
        repair=self.movie('GHI-321','<movie><title>Repair</title></movie>',True)
        Inspector().classify(repair)
        row=media_index.lookup(repair);row['artwork']={'cover_urls':['https://example.test/cover'],'preview_pics':[],'fanart_file':str(repair.parent/'fanart.jpg'),'poster_file':str(repair.parent/'poster.jpg'),'save_dir':str(repair.parent)};media_index.save(row)
        (repair.parent/'poster.jpg').unlink()
        scan=task_scans.submit_scan(str(self.root),skip_scraped=True);task_scans.run_scan(scan)
        saved=storage.get_task_record(scan['id'])
        self.assertEqual(saved['status'],'succeeded')
        self.assertEqual(saved['scan']['incremental_counts'],{'new':1,'complete':1,'review':1,'repair':1})
        children=[t for t in storage.load_tasks() if t['id']!=scan['id']]
        self.assertEqual(len(children),2)
        self.assertEqual(sum(t.get('task_type')=='artwork_repair' for t in children),1)
        scrape=next(t for t in children if t.get('task_type')!='artwork_repair')
        import yaml
        self.assertFalse(yaml.safe_load(Path(scrape['config_path']).read_text(encoding='utf-8'))['scanner']['skip_nfo_dir'])

    def test_scan_queues_indexed_video_after_nfo_is_removed(self):
        from javsp_web import tasks
        from javsp_web.incremental import Inspector

        video = self.movie('ABC-123', '<movie><title>Original</title></movie>', True)
        self.assertEqual(Inspector().classify(video)['state'], 'complete')
        (video.parent / 'movie.nfo').unlink()
        prepared = tasks._prepare_tasks(str(video), skip_scraped=True)
        self.assertEqual([task['input_files'] for task in prepared], [[str(video)]])

    def test_force_mode_processes_invalid_existing_nfo(self):
        from javsp_web import tasks
        video=self.movie('ABC-123','<movie/>')
        prepared=tasks._prepare_tasks(str(video),skip_scraped=False)
        self.assertEqual(len(prepared),1)
        self.assertNotEqual(prepared[0].get('task_type'),'artwork_repair')

    def test_cancelled_running_repair_cannot_be_deleted_until_exit(self):
        from javsp_web import tasks,task_store,artwork_repair
        record={'id':'repair-stop','task_type':'artwork_repair','status':'queued','input_directory':'/fixture','input_files':['/fixture'],'log_tail':[]}
        task_store.upsert(record)
        def blocked(*args):
            self.assertTrue(tasks.cancel_task(record['id']))
            self.assertFalse(tasks.delete_task(record['id']))
            args[1]()
        with patch.object(artwork_repair,'repair',side_effect=blocked):artwork_repair.run(record)
        self.assertEqual(storage.get_task_record(record['id'])['status'],'cancelled')
        self.assertTrue(tasks.delete_task(record['id']))
        self.assertIsNone(storage.get_task_record(record['id']))

    def test_queued_incremental_scrape_rechecks_metadata_before_start(self):
        from javsp_web import tasks,task_store
        video=self.movie('ABC-123')
        record=tasks._prepare_tasks(str(video),skip_scraped=True)[0];task_store.upsert(record)
        (video.parent/'movie.nfo').write_text('<movie/>')
        with patch.object(tasks.subprocess,'Popen',side_effect=AssertionError('unsafe scraper start')):
            tasks._run_task(record)
        self.assertEqual(storage.get_task_record(record['id'])['incremental_outcome'],'review')

    def test_ambiguous_copies_are_reported_without_blocking_other_new_movie(self):
        from javsp_web import tasks
        video=self.movie('ABC-123')
        duplicate=video.parent/'ABC-123-copy.mp4';duplicate.write_bytes(b'x'*100);os.utime(duplicate,(time.time()-60,time.time()-60))
        other=self.movie('DEF-456')
        decisions=[]
        prepared=tasks._prepare_tasks(str(self.root),skip_scraped=True,on_decision=decisions.append)
        self.assertEqual(len(prepared),1)
        self.assertEqual(prepared[0]['input_files'],[str(other)])
        self.assertTrue(any(d['state']=='review' for d in decisions))

if __name__=='__main__':unittest.main()
