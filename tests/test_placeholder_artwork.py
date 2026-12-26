import io
import json
import sys
import tempfile
import unittest
from pathlib import Path
from datetime import timedelta
from types import SimpleNamespace as NS
from unittest.mock import Mock, patch
from PIL import Image
import requests

ROOT=Path(__file__).resolve().parents[1];sys.path.insert(0,str(ROOT/'vendor/JavSP'))
sys.path.insert(0,str(ROOT/'tests'))
from javsp.web import base
from test_cover_progress import STILL_SCENARIOS,still_image_bytes

FIXTURE=ROOT/'tests/fixtures/dmm-now-printing.jpg'


def response(data,url):
    r=requests.Response();r.status_code=200;r.url=url;r.raw=io.BytesIO(data);return r


class PlaceholderTests(unittest.TestCase):
    def setUp(self):
        from javsp_web import tasks
        self.folder=Path(self.enterContext(tempfile.TemporaryDirectory()));self.target=self.folder/'0.png'
        self.enterContext(patch.object(base,'Cfg',return_value=NS(network=NS(timeout=timedelta(seconds=5)))))
        self.enterContext(patch.object(base,'read_proxy',return_value={}))
        self.enterContext(patch.object(tasks, '_is_public_image_url', return_value=True))

    def test_200_redirect_placeholder_is_rejected_before_replacing_destination(self):
        self.target.write_bytes(b'previous')
        r=response(FIXTURE.read_bytes(),'https://pics.dmm.com/mono/movie/n/now_printing/now_printing.jpg')
        with patch.object(base.requests,'get',return_value=r),self.assertRaisesRegex(ValueError,'占位'):
            base.download('https://pics.dmm.co.jp/digital/video/mide00307/mide00307jp-1.jpg',str(self.target))
        self.assertEqual(self.target.read_bytes(),b'previous')

    def test_placeholder_body_at_ordinary_url_is_rejected(self):
        r=response(FIXTURE.read_bytes(),'https://cdn.example.test/image123.jpg')
        with patch.object(base.requests,'get',return_value=r),self.assertRaisesRegex(ValueError,'占位'):
            base.download('https://cdn.example.test/image123.jpg',str(self.target))
        self.assertFalse(self.target.exists())

    def test_renamed_and_resized_placeholder_is_not_a_valid_incremental_image(self):
        from javsp_web.incremental import valid_image
        for size in ((90,122),(180,244)):
            with Image.open(FIXTURE) as image:image.resize(size).save(self.target,format='PNG')
            self.assertFalse(valid_image(self.target))
        with Image.open(FIXTURE) as image:image.resize((180,244)).save(self.target,format='JPEG',quality=60)
        self.assertFalse(valid_image(self.target))

    def test_small_legitimate_image_is_not_rejected_for_its_size_or_color(self):
        from javsp_web.incremental import valid_image
        Image.new('RGB',(90,122),'white').save(self.target)
        self.assertTrue(valid_image(self.target))

    def test_web_retry_rejects_placeholder_and_preserves_old_image(self):
        from javsp_web import tasks
        self.target.write_bytes(b'old')
        r=response(FIXTURE.read_bytes(),'https://cdn.example.test/image.jpg')
        with patch.object(tasks.requests,'get',return_value=r),self.assertRaisesRegex(ValueError,'占位'):
            tasks._download_retry_image('https://cdn.example.test/image.jpg',self.target)
        self.assertEqual(self.target.read_bytes(),b'old')

    def test_known_url_is_removed_before_network_download(self):
        from javsp.artwork_validation import candidate_url
        self.assertIsNone(candidate_url('https://pics.dmm.com/mono/movie/n/now_printing/now_printing.jpg'))
        self.assertEqual(candidate_url('http://pics.dmm.co.jp//digital/video/mide00307/mide00307jp-1.jpg'),'https://pics.dmm.co.jp/digital/video/mide00307/mide00307jp-1.jpg')

    def test_gallery_keeps_cover_position_and_filters_foreign_and_duplicate_stills(self):
        from lxml.html import fromstring
        from javsp.web.jav321 import artwork_candidates
        html=fromstring('''<div><div class="col-xs-12 col-md-12"><p>
          <a><img class="img-responsive" src="/now_printing.jpg" /></a>
          <a><img class="img-responsive" src="/noimage.jpg" data-original="http://pics.dmm.co.jp//digital/video/mide00307/mide00307jp-1.jpg" /></a>
          <a><img class="img-responsive" src="https://pics.dmm.co.jp/digital/video/mide00307/mide00307jp-1.jpg" /></a>
          <a><img class="img-responsive" src="https://pics.dmm.co.jp/digital/video/other001/other001jp-1.jpg" /></a>
        </p></div><div class="sidebar"><img src="/unrelated.jpg" /></div></div>''')
        cover,stills=artwork_candidates(html,'mide00307')
        self.assertIsNone(cover)
        self.assertEqual(stills,['https://pics.dmm.co.jp/digital/video/mide00307/mide00307jp-1.jpg'])

    def test_existing_placeholder_is_hidden_without_deleting_it(self):
        from javsp_web import tasks
        folder=self.folder/'extrafanart';folder.mkdir()
        bad=folder/'0.jpg';bad.write_bytes(FIXTURE.read_bytes())
        good=folder/'1.jpg';Image.new('RGB',(32,48),'blue').save(good)
        duplicate = folder / '2.jpg'
        Image.new('RGB', (64, 96), 'blue').save(duplicate, quality=35)
        self.assertEqual(tasks._fanart_paths(str(self.folder)),[good])
        self.assertTrue(bad.exists())
        self.assertTrue(duplicate.exists())

    def test_retry_discards_duplicate_without_overwriting_existing_still(self):
        from javsp_web import tasks

        existing = self.folder / 'existing.jpg'
        Image.new('RGB', (32, 48), 'blue').save(existing)
        destination = self.folder / 'new.jpg'
        response = Mock(headers={'Content-Type': 'image/jpeg'}, history=[], url='https://example.test/still.jpg')
        response.iter_content.return_value = [existing.read_bytes()]
        seen_stills = tasks.StillDuplicates()
        seen_stills.add(existing)
        with patch.object(tasks.requests, 'get', return_value=response):
            self.assertFalse(tasks._download_retry_image('https://example.test/still.jpg', destination,
                                                        seen_stills=seen_stills))
        self.assertTrue(existing.is_file())
        self.assertFalse(destination.exists())

    def test_retry_fills_one_missing_index_from_the_next_crawler_group(self):
        from javsp_web import tasks

        folder = self.folder / 'library'
        gallery = folder / 'extrafanart'
        gallery.mkdir(parents=True)
        Image.new('RGB', (32, 48), 'blue').save(gallery / '0.png')
        Image.new('RGB', (800, 538), 'blue').save(folder / 'fanart.jpg')
        Image.new('RGB', (800, 538), 'blue').save(folder / 'poster.jpg')
        broken, backup = 'https://primary.test/broken.jpg', 'https://backup.test/still.jpg'
        valid = io.BytesIO()
        Image.new('RGB', (32, 48), 'red').save(valid, format='JPEG')
        calls = []

        def fetch(url, **kwargs):
            calls.append(url)
            response = Mock(url=url, history=[], headers={'Content-Type': 'image/jpeg'})
            response.iter_content.return_value = [valid.getvalue() if url == backup else b'invalid image']
            return response

        task = {'id': 'retry-groups', 'input_directory': str(folder), 'image_retry_running': True}
        progress = {'image_sources': {
            'preview_pics': ['https://primary.test/existing.jpg', broken],
            'preview_pic_groups': [
                {'source': 'primary', 'urls': ['https://primary.test/existing.jpg', broken]},
                {'source': 'backup', 'urls': [backup, 'https://backup.test/unused.jpg']},
            ]},
            'output': {'save_dir': str(folder), 'fanart_file': str(folder / 'fanart.jpg'),
                       'poster_file': str(folder / 'poster.jpg')}}
        try:
            with patch.object(tasks.requests, 'get', side_effect=fetch), patch.object(tasks, '_persist'), \
                    patch.object(tasks, '_remember_media_after_success'), patch.object(tasks, '_notify_fnos_after_scrape'):
                tasks._retry_task_images(task, progress)
        finally:
            tasks._logs.pop(task['id'], None)
        self.assertEqual(calls, [broken, backup])
        self.assertTrue((gallery / '1.png').is_file())
        self.assertEqual(task['image_sources']['preview_pics'],
                         ['https://primary.test/existing.jpg', backup])
        self.assertEqual(tasks._task_progress(task, [])['images']['fanart_done'], 2)

    def test_retry_replaces_an_unselected_flat_list_with_the_first_group(self):
        from javsp_web import tasks

        folder = self.folder / 'flat-retry'
        gallery = folder / 'extrafanart'
        gallery.mkdir(parents=True)
        Image.new('RGB', (32, 48), 'blue').save(gallery / '0.png')
        Image.new('RGB', (800, 538), 'blue').save(folder / 'fanart.jpg')
        Image.new('RGB', (800, 538), 'blue').save(folder / 'poster.jpg')
        first = ['https://first.test/existing.jpg', 'https://first.test/broken.jpg']
        second = ['https://second.test/still.jpg', 'https://second.test/unused.jpg']
        valid = io.BytesIO()
        Image.new('RGB', (32, 48), 'red').save(valid, format='JPEG')
        calls = []

        def fetch(url, **kwargs):
            calls.append(url)
            response = Mock(url=url, history=[], headers={'Content-Type': 'image/jpeg'})
            response.iter_content.return_value = [valid.getvalue() if url == second[0] else b'invalid image']
            return response

        task = {'id': 'retry-flat', 'input_directory': str(folder), 'image_retry_running': True}
        progress = {'image_sources': {
            'preview_pics': first + second,
            'preview_pic_groups': [{'source': 'first', 'urls': first}, {'source': 'second', 'urls': second}]},
            'output': {'save_dir': str(folder), 'fanart_file': str(folder / 'fanart.jpg'),
                       'poster_file': str(folder / 'poster.jpg')}}
        try:
            with patch.object(tasks.requests, 'get', side_effect=fetch), patch.object(tasks, '_persist'), \
                    patch.object(tasks, '_remember_media_after_success'), patch.object(tasks, '_notify_fnos_after_scrape'):
                tasks._retry_task_images(task, progress)
        finally:
            tasks._logs.pop(task['id'], None)
        self.assertEqual(calls, [first[1], second[0]])
        self.assertEqual(task['image_sources']['preview_pics'], [first[0], second[0]])
        self.assertTrue((gallery / '1.png').is_file())
        self.assertFalse((gallery / '0.png').with_name('2.png').exists())

    def test_retry_uses_only_the_first_group_from_a_flat_candidate_payload(self):
        from javsp_web import tasks

        folder = self.folder / 'flat-60'
        gallery = folder / 'extrafanart'
        gallery.mkdir(parents=True)
        Image.new('RGB', (800, 538), 'blue').save(folder / 'fanart.jpg')
        Image.new('RGB', (800, 538), 'blue').save(folder / 'poster.jpg')
        first = [f'https://first.test/still-{index}.jpg' for index in range(20)]
        second = [f'https://second.test/still-{index}.jpg' for index in range(20)]
        third = [f'https://third.test/still-{index}.jpg' for index in range(20)]
        calls = []

        def fetch(url, **kwargs):
            calls.append(url)
            response = Mock(url=url, history=[], headers={'Content-Type': 'image/jpeg'})
            if url in second:
                data = io.BytesIO()
                Image.new('RGB', (32, 48), (second.index(url) * 9 % 256, 40, 40)).save(data, format='JPEG')
                response.iter_content.return_value = [data.getvalue()]
            else:
                response.iter_content.return_value = [b'invalid image']
            return response

        task = {'id': 'retry-flat-60', 'input_directory': str(folder), 'image_retry_running': True}
        progress = {'image_sources': {
            'preview_pics': first + second + third,
            'preview_pic_groups': [{'source': 'first', 'urls': first},
                                   {'source': 'second', 'urls': second},
                                   {'source': 'third', 'urls': third}]},
            'output': {'save_dir': str(folder), 'fanart_file': str(folder / 'fanart.jpg'),
                       'poster_file': str(folder / 'poster.jpg')}}
        try:
            with patch.object(tasks.requests, 'get', side_effect=fetch), patch.object(tasks, '_persist'), \
                    patch.object(tasks, '_remember_media_after_success'), patch.object(tasks, '_notify_fnos_after_scrape'):
                tasks._retry_task_images(task, progress)
        finally:
            tasks._logs.pop(task['id'], None)
        self.assertEqual(calls, first + second)
        self.assertFalse(set(calls) & set(third))
        self.assertEqual(len(list(gallery.glob('*.png'))), 20)
        self.assertEqual(task['image_sources']['preview_pics'], second)

    def test_retry_adopts_a_shorter_second_group_without_false_failures(self):
        from javsp_web import tasks

        folder = self.folder / 'short-second'
        gallery = folder / 'extrafanart'
        gallery.mkdir(parents=True)
        Image.new('RGB', (800, 538), 'blue').save(folder / 'fanart.jpg')
        Image.new('RGB', (800, 538), 'blue').save(folder / 'poster.jpg')
        first = [f'https://first.test/broken-{index}.jpg' for index in range(5)]
        second = [f'https://second.test/still-{index}.jpg' for index in range(3)]
        third = [f'https://third.test/still-{index}.jpg' for index in range(3)]
        calls = []

        def fetch(url, **kwargs):
            calls.append(url)
            response = Mock(url=url, history=[], headers={'Content-Type': 'image/jpeg'})
            if url in second:
                data = io.BytesIO()
                Image.new('RGB', (32, 48), (second.index(url) * 70 % 256, 40, 40)).save(data, format='JPEG')
                response.iter_content.return_value = [data.getvalue()]
            else:
                response.iter_content.return_value = [b'invalid image']
            return response

        task = {'id': 'retry-short-second', 'input_directory': str(folder), 'image_retry_running': True}
        progress = {'image_sources': {
            'preview_pics': first,
            'preview_pic_groups': [{'source': 'first', 'urls': first},
                                   {'source': 'second', 'urls': second},
                                   {'source': 'third', 'urls': third}]},
            'output': {'save_dir': str(folder), 'fanart_file': str(folder / 'fanart.jpg'),
                       'poster_file': str(folder / 'poster.jpg')}}
        try:
            with patch.object(tasks.requests, 'get', side_effect=fetch), patch.object(tasks, '_persist'), \
                    patch.object(tasks, '_remember_media_after_success'), patch.object(tasks, '_notify_fnos_after_scrape'):
                tasks._retry_task_images(task, progress)
            self.assertEqual(calls, first + second)
            self.assertFalse(set(calls) & set(third))
            images = tasks._task_progress(task, [])['images']
            self.assertEqual((images['fanart_done'], images['fanart_total']), (3, 3))
            self.assertEqual((images['fanart_failures'], images['errors'], images['failed']), ([], [], False))
            self.assertEqual(sorted(images['fanart_results']), ['1', '2', '3'])
            self.assertEqual(task['image_sources']['preview_pics'], second)
            self.assertEqual(len(list(gallery.glob('*.png'))), 3)
            calls.clear()
            with patch.object(tasks.requests, 'get', side_effect=fetch), patch.object(tasks, '_persist'), \
                    patch.object(tasks, '_remember_media_after_success'), patch.object(tasks, '_notify_fnos_after_scrape'):
                tasks._retry_task_images(task, {'image_sources': task['image_sources'],
                                                'output': progress['output']})
            self.assertEqual(calls, [])
            images = tasks._task_progress(task, [])['images']
            self.assertEqual((images['fanart_done'], images['fanart_total']), (3, 3))
        finally:
            tasks._logs.pop(task['id'], None)

    def test_retry_skips_a_group_with_no_new_urls_and_uses_the_next(self):
        from javsp_web import tasks

        folder = self.folder / 'zero-call-group'
        gallery = folder / 'extrafanart'
        gallery.mkdir(parents=True)
        Image.new('RGB', (800, 538), 'blue').save(folder / 'fanart.jpg')
        Image.new('RGB', (800, 538), 'blue').save(folder / 'poster.jpg')
        first = [f'https://mirror.test/broken-{index}.jpg' for index in range(5)]
        third = [f'https://third.test/still-{index}.jpg' for index in range(3)]
        calls = []

        def fetch(url, **kwargs):
            calls.append(url)
            response = Mock(url=url, history=[], headers={'Content-Type': 'image/jpeg'})
            if url in third:
                data = io.BytesIO()
                Image.new('RGB', (32, 48), (third.index(url) * 70 % 256, 40, 40)).save(data, format='JPEG')
                response.iter_content.return_value = [data.getvalue()]
            else:
                response.iter_content.return_value = [b'invalid image']
            return response

        task = {'id': 'retry-zero-group', 'input_directory': str(folder), 'image_retry_running': True}
        progress = {'image_sources': {
            'preview_pics': first,
            'preview_pic_groups': [{'source': 'first', 'urls': first},
                                   {'source': 'mirror', 'urls': list(first)},
                                   {'source': 'third', 'urls': third}]},
            'output': {'save_dir': str(folder), 'fanart_file': str(folder / 'fanart.jpg'),
                       'poster_file': str(folder / 'poster.jpg')}}
        try:
            with patch.object(tasks.requests, 'get', side_effect=fetch), patch.object(tasks, '_persist'), \
                    patch.object(tasks, '_remember_media_after_success'), patch.object(tasks, '_notify_fnos_after_scrape'):
                tasks._retry_task_images(task, progress)
        finally:
            tasks._logs.pop(task['id'], None)
        self.assertEqual(calls, first + third)
        self.assertEqual(task['image_sources']['preview_pics'], third)
        images = tasks._task_progress(task, [])['images']
        self.assertEqual((images['fanart_done'], images['fanart_total']), (3, 3))
        self.assertEqual((images['fanart_failures'], images['errors'], images['failed']), ([], [], False))

    def test_retry_keeps_candidate_results_after_log_rotation(self):
        from javsp_web import tasks

        folder = self.folder / 'extrafanart'
        folder.mkdir()
        existing = folder / '0.png'
        Image.new('RGB', (32, 48), 'blue').save(existing)
        urls = ['https://example.test/duplicate.png', 'https://example.test/broken.png']
        response = Mock(headers={'Content-Type': 'image/png'}, history=[], url=urls[1])
        response.iter_content.return_value = [b'invalid image']
        output = {'save_dir': str(self.folder), 'fanart_file': str(self.target)}
        task = {'id': 'retry-outcomes', 'input_directory': str(self.folder), 'image_retry_running': True}
        try:
            with patch.object(tasks.requests, 'get', return_value=response) as fetch, patch.object(tasks, '_persist'), \
                    patch.object(tasks, '_remember_media_after_success'), patch.object(tasks, '_notify_fnos_after_scrape'):
                tasks._retry_task_images(task, {'image_sources': {'preview_pics': urls}, 'output': output})
            self.assertEqual([call.args[0] for call in fetch.call_args_list], [urls[1]])
            images = tasks._task_progress(task, [])['images']
            self.assertEqual(images.get('fanart_total'), 2)
            self.assertEqual({key: result['status'] for key, result in images['fanart_results'].items()},
                             {'1': 'completed', '2': 'failed'})
            self.assertTrue(images['fanart_results']['2']['error'])
            self.assertEqual(list(folder.iterdir()), [existing])
        finally:
            tasks._logs.pop(task['id'], None)

    def run_web_stills_scenario(self, scenario, folder, preview):
        from javsp_web import tasks
        gallery=folder/'extrafanart';gallery.mkdir(exist_ok=True)
        outcomes=scenario['outcomes'];calls=[]

        def fetch(url,**kwargs):
            calls.append(url)
            outcome=outcomes.get(url,'ok')
            body=b'invalid image' if outcome=='fail' else still_image_bytes(url if outcome=='ok' else outcome[1])
            response=Mock(url=url,history=[],headers={'Content-Type':'image/jpeg'})
            response.iter_content.return_value=[body]
            return response

        task={'id':f"scenario-{scenario['name']}",'input_directory':str(folder),'image_retry_running':True}
        if scenario.get('stills_enabled') is False:
            config=folder/'config.yml'
            config.write_text('summarizer:\n  extra_fanarts:\n    enabled: false\n',encoding='utf-8')
            task['config_path']=str(config)
        progress={'image_sources':{'preview_pics':list(preview),
                                   'preview_pic_groups':[dict(group) for group in scenario['groups']]},
                  'output':{'save_dir':str(folder),'fanart_file':str(folder/'fanart.jpg'),
                            'poster_file':str(folder/'poster.jpg')}}
        try:
            with patch.object(tasks.requests,'get',side_effect=fetch),patch.object(tasks,'_persist'),\
                    patch.object(tasks,'_remember_media_after_success'),patch.object(tasks,'_notify_fnos_after_scrape'):
                tasks._retry_task_images(task,progress)
        finally:
            tasks._logs.pop(task['id'],None)
        events=[json.loads(line.split('JAVSP_PROGRESS ',1)[1]) for line in task['log_tail']
                if line.startswith('JAVSP_PROGRESS ')]
        running=next(event['total'] for event in events
                     if event.get('stage')=='image_retry' and event.get('status')=='running')
        images=tasks._task_progress(task,[])['images']
        return {'calls':calls,'total':images['fanart_total'],'done':images['fanart_done'],
                'failed':sorted(images['fanart_failures']),
                'duplicates':sum(1 for result in images['fanart_results'].values() if result['status']=='duplicate'),
                'preview':list(task['image_sources']['preview_pics']),'running':running}

    def test_shared_stills_scenario_table_matches_core(self):
        for scenario in STILL_SCENARIOS:
            with self.subTest(scenario=scenario['name']),tempfile.TemporaryDirectory() as temporary:
                folder=Path(temporary)
                gallery=folder/'extrafanart';gallery.mkdir()
                for index in range(scenario['existing']):
                    (gallery/f'{index}.png').write_bytes(still_image_bytes(scenario['preview'][index]))
                trace=self.run_web_stills_scenario(scenario,folder,scenario['preview'])
                expected={key:value for key,value in scenario['expect'].items() if key!='retry_calls'}
                self.assertEqual({key:trace[key] for key in expected},expected)
                for position in trace['failed']:
                    self.assertFalse((gallery/f'{position-1}.png').is_file(),scenario['name'])
                self.assertEqual(len(list(gallery.glob('*.png'))),trace['done'],scenario['name'])
                retried=self.run_web_stills_scenario(scenario,folder,trace['preview'])
                self.assertEqual(len(retried['calls']),scenario['expect']['retry_calls'])
                self.assertEqual((retried['total'],retried['done']),(trace['total'],trace['done']))
                self.assertEqual((retried['failed'],retried['duplicates']),
                                 (trace['failed'],trace['duplicates']))

    def test_image_retry_running_event_counts_the_selected_candidates(self):
        expected={'fpre-251-20-22-20':20,'five-failures-then-shorter-group':5,
                  'disabled-stills-request-nothing':0}
        for scenario in STILL_SCENARIOS:
            if scenario['name'] not in expected:
                continue
            with self.subTest(scenario=scenario['name']),tempfile.TemporaryDirectory() as temporary:
                folder=Path(temporary)
                trace=self.run_web_stills_scenario(scenario,folder,scenario['preview'])
                self.assertEqual(trace['running'],expected[scenario['name']])

    def test_failed_images_are_not_counted_by_legacy_final_progress(self):
        import json
        from javsp_web import tasks
        events=[{'stage':'images','kind':'fanart','done':0,'total':2,'status':'failed','current':1,'error':'占位图'},
                {'stage':'images','kind':'fanart','done':1,'total':2,'status':'failed','current':2,'error':'占位图'},
                {'stage':'images','kind':'fanart','done':2,'total':2}]
        progress=tasks._progress_from_logs(['JAVSP_PROGRESS '+json.dumps(e) for e in events])
        self.assertEqual(progress['images']['fanart_done'],0)

    def test_detail_corrects_old_placeholder_count_and_keeps_disk_untouched(self):
        from javsp_web import tasks
        folder=self.folder/'extrafanart';folder.mkdir()
        bad=folder/'0.jpg';bad.write_bytes(FIXTURE.read_bytes())
        task={'id':'old','status':'succeeded','input_directory':str(self.folder),
              'fanart_count':1,'progress':{'output':{'save_dir':str(self.folder),'fanart_file':str(self.target)},
              'images':{'fanart_done':1,'fanart_total':1,'fanart_failures':[],'errors':[]},'stages':{'images':{}}}}
        with patch.object(tasks,'list_tasks',return_value=[task]):
            result=tasks.get_task('old')
        self.assertEqual(result['fanart_count'],0)
        self.assertTrue(result['progress']['images']['failed'])
        self.assertIn('占位',result['progress']['images']['errors'][0]['error'])
        self.assertTrue(bad.exists())

    def test_existing_poster_survives_failed_cover_download_in_summary(self):
        import json
        from javsp_web import tasks

        poster = self.folder / 'poster.jpg'
        Image.new('RGB', (32, 48), 'blue').save(poster)
        event = {'stage': 'images', 'kind': 'cover', 'status': 'failed', 'error': '占位图'}
        record = {'id': 'retained-poster', 'status': 'succeeded', 'input_directory': str(self.folder),
                  'image_output': {'save_dir': str(self.folder), 'poster_file': str(poster)},
                  'log_tail': ['JAVSP_PROGRESS ' + json.dumps(event)]}
        summary = tasks.summary_for_storage(record)
        self.assertEqual(summary['cover_count'], 1)
        self.assertFalse(summary['progress']['images']['failed'])
        self.assertEqual(summary['progress']['stages']['images']['percent'], 100)


if __name__=='__main__':unittest.main()
