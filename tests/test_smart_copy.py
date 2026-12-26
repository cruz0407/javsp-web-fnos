"""Smart/full scrape coverage for plot-only DMM copy tasks."""
from __future__ import annotations

import json
import os
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest.mock import patch
from xml.etree import ElementTree as ET

from PIL import Image

from javsp_web import copy_translate, manual_copy, movie_copy, storage, task_store, tasks

NFO = """<?xml version="1.0" encoding="UTF-8"?>
<movie>
  <title>标题保留</title>
  <uniqueid type="num" default="true">SHKD-916</uniqueid>
</movie>
"""
NFO_WITH_PLOT = NFO.replace('</movie>', '  <plot>已有简介</plot>\n</movie>')


class SmartCopyTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        old = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(old):
                self.enterContext(patch.object(storage, name, self.root / value.relative_to(old)))
        self.enterContext(patch.object(tasks, 'DATA_DIR', self.root))
        self.enterContext(patch.object(tasks, '_logs', {}))
        self.media = self.root / 'media'
        self.media.mkdir()
        self.video = self.media / 'SHKD-916.mp4'
        self.video.write_bytes(b'x' * 64)
        self.nfo = self.media / 'SHKD-916.nfo'
        self.nfo.write_text(NFO, encoding='utf-8')
        for name in ('poster.jpg', 'fanart.jpg', 'preview.jpg'):
            Image.new('RGB', (80, 80), '#123456').save(self.media / name)
        self.enterContext(patch.dict(os.environ, {'JAVSP_WEB_DATA_DIR': str(self.root)}))
        self.save_preset('copy-on', fetch=True, translate=False)
        self.save_preset('copy-off', fetch=False, translate=False)
        self.save_preset('copy-translate', fetch=True, translate=True)
        self.make_stable()

    def make_stable(self):
        stamp = time.time() - 3600
        for path in self.media.iterdir():
            os.utime(path, (stamp, stamp))

    def save_preset(self, preset_id, *, fetch=True, translate=False, engines=None, crawlers=None, network=None):
        copywriting = {'fetch': fetch, 'translate': translate}
        if crawlers is not None:
            copywriting['copy_crawlers'] = crawlers
        form = {
            'scanner': {'minimum_size': '10B'},
            'copywriting': copywriting,
            'translator': {'translation_engines': engines or [{'name': 'google'}, {'name': 'mymemory'}],
                           'fields': {'title': True, 'plot': True}},
        }
        if network is not None:
            form['network'] = network
        storage.save_preset({
            'id': preset_id, 'name': preset_id, 'mode': 'form',
            'form': form,
        })

    def prepare(self, preset='copy-on', *, skip=True, source='manual', schedule_id=None, decisions=None):
        decisions = decisions if decisions is not None else []
        return tasks._prepare_tasks(str(self.media), preset, skip_scraped=skip, source=source,
                                    schedule_id=schedule_id, on_decision=decisions.append,
                                    review_guard=False)

    def test_smart_scan_creates_plot_only_copy_task_for_existing_nfo(self):
        decisions = []
        prepared = self.prepare('copy-on', decisions=decisions)
        self.assertEqual(len(prepared), 1)
        task = prepared[0]
        self.assertEqual(task['task_type'], 'copy')
        self.assertEqual(task['dvdid'], 'SHKD-916')
        self.assertEqual(task['nfo_file'], str(self.nfo))
        self.assertTrue(task['copywriting_enabled'])
        self.assertEqual(decisions[0]['state'], 'copy')
        self.assertIn('NFO 缺少简介', decisions[0]['reason'])
        self.assertEqual(task['source'], 'manual')

    def test_smart_scan_preset_off_reports_skip_reason_without_task(self):
        decisions = []
        with self.assertRaises(tasks.AllScrapedError):
            self.prepare('copy-off', decisions=decisions)
        self.assertEqual(decisions[0]['state'], 'complete')
        self.assertIn('预设未开启简介抓取', decisions[0]['reason'])

    def test_explicit_empty_copier_list_skips_copy_with_reason(self):
        self.save_preset('copy-empty', fetch=True, translate=False, crawlers=[])
        decisions = []
        with self.assertRaises(tasks.AllScrapedError):
            self.prepare('copy-empty', decisions=decisions)
        self.assertEqual(decisions[0]['state'], 'complete')
        self.assertIn('文案爬虫列表为空', decisions[0]['reason'])

    def test_copy_task_recovers_the_numeric_prefix_from_the_video_name(self):
        task = self.prepare()[0]
        task['file_name'] = '300MIUM-1436.mp4'
        task['dvdid'] = 'MIUM-1436'
        self.nfo.write_text(NFO.replace('SHKD-916', '300MIUM-1436'), encoding='utf-8')
        fetched = {'code': '300MIUM-1436', 'source': 'dmm', 'source_url': '',
                   'original': {'plot': '日本語の紹介'}}
        with patch.object(movie_copy, 'fetch_copy', return_value=fetched) as fetch:
            tasks._run_copy_task(task)
        self.assertEqual(fetch.call_args.args[0], '300MIUM-1436')
        self.assertEqual(self.nfo_values()['plot'], '日本語の紹介')

    def test_old_mium_manual_plot_is_protected_after_prefix_recovery(self):
        task = self.prepare()[0]
        task['file_name'] = '300MIUM-1436.mp4'
        task['dvdid'] = 'MIUM-1436'
        manual_copy.update('MIUM-1436', None, {'plot': '人工简介'})
        with patch.object(movie_copy, 'fetch_copy') as fetch:
            tasks._run_copy_task(task)
        fetch.assert_not_called()
        self.assertEqual(task['status'], 'succeeded')
        self.assertTrue(any('人工简介已保护' in line for line in task['log_tail']))

    def test_copy_task_rejects_the_wrong_mium_episode_and_keeps_existing_plot(self):
        task = self.prepare()[0]
        task['file_name'] = '300MIUM-1436.mp4'
        task['dvdid'] = 'MIUM-1436'
        self.nfo.write_text(NFO.replace('</movie>', '  <plot>既有简介</plot>\n</movie>'), encoding='utf-8')
        with patch.object(movie_copy, 'fetch_copy',
                          side_effect=movie_copy.CopyError('来源返回的番号与目标不一致')):
            tasks._run_copy_task(task)
        self.assertEqual(task['status'], 'failed')
        self.assertEqual(self.nfo_values()['plot'], '既有简介')

    def test_smart_scan_with_plot_present_reports_complete_and_skips(self):
        self.nfo.write_text(NFO_WITH_PLOT, encoding='utf-8')
        self.make_stable()
        decisions = []
        with self.assertRaises(tasks.AllScrapedError):
            self.prepare('copy-on', decisions=decisions)
        self.assertEqual(decisions[0]['state'], 'complete')
        self.assertIn('NFO 简介已存在', decisions[0]['reason'])

    def test_smart_scan_respects_manual_plot_marker(self):
        manual_copy.update('SHKD-916', None, {'plot': '人工简介'})
        decisions = []
        with self.assertRaises(tasks.AllScrapedError):
            self.prepare('copy-on', decisions=decisions)
        self.assertIn('人工简介已保护', decisions[0]['reason'])

    def test_copy_task_writes_plot_and_originalplot_without_title_change(self):
        task = self.prepare()[0]
        fetched = {'code': 'SHKD-916', 'source': 'dmm',
                   'source_url': 'https://video.dmm.co.jp/av/content/?id=shkd00916',
                   'original': {'plot': '日本語の紹介'}}
        with patch.object(movie_copy, 'fetch_copy', return_value=fetched):
            tasks._run_copy_task(task)
        values = self.nfo_values()
        self.assertEqual(values['title'], '标题保留')
        self.assertEqual(values['plot'], '日本語の紹介')
        self.assertEqual(values['originalplot'], '日本語の紹介')
        self.assertEqual(task['status'], 'succeeded')
        self.assertEqual(task['progress']['copy']['status'], 'success')
        detail = tasks.get_task(task['id'])
        self.assertEqual(detail['progress']['metadata']['plot'], '日本語の紹介')

    def test_copy_task_queues_fnos_after_writing_plot(self):
        task = self.prepare()[0]
        fetched = {'code': 'SHKD-916', 'source': 'dmm', 'source_url': '',
                   'original': {'plot': '日本語の紹介'}}
        with patch.object(movie_copy, 'fetch_copy', return_value=fetched), \
             patch.object(tasks, '_notify_fnos_after_scrape') as notify:
            tasks._run_copy_task(task)
        notify.assert_called_once_with(task)
        self.assertEqual(self.nfo_values()['plot'], '日本語の紹介')

    def test_copy_task_updates_library_catalog_plot_without_title_change(self):
        task = self.prepare()[0]
        task_store.catalog_discovery({
            'id': task['library_id'], 'status': 'succeeded', 'input_directory': str(self.video),
            'input_files': [str(self.video)], 'title': '标题保留',
            'progress': {'metadata': {'dvdid': 'SHKD-916', 'title': '标题保留', 'plot': ''},
                         'output': {'save_dir': str(self.media)}},
        })
        fetched = {'code': 'SHKD-916', 'source': 'dmm', 'source_url': '',
                   'original': {'plot': '日本語の紹介'}}
        with patch.object(movie_copy, 'fetch_copy', return_value=fetched):
            tasks._run_copy_task(task)
        detail = task_store.catalog_detail(task['library_id'])
        self.assertEqual(detail['progress']['metadata']['title'], '标题保留')
        self.assertEqual(detail['progress']['metadata']['plot'], '日本語の紹介')

    def test_translation_failure_keeps_japanese_plot_and_reports_reason(self):
        task = self.prepare('copy-translate')[0]
        fetched = {'code': 'SHKD-916', 'source': 'dmm', 'source_url': '',
                   'original': {'plot': '日本語の紹介'}}
        with patch.object(movie_copy, 'fetch_copy', return_value=fetched), \
             patch.object(copy_translate, 'translate_values_with_engines',
                          return_value=(None, 'google: 请求超时；mymemory: 服务不可用', '')):
            tasks._run_copy_task(task)
        values = self.nfo_values()
        self.assertEqual(values['title'], '标题保留')
        self.assertEqual(values['plot'], '日本語の紹介')
        self.assertEqual(values['originalplot'], '日本語の紹介')
        self.assertEqual(task['status'], 'succeeded')
        self.assertEqual(task['progress']['copy']['status'], 'translation_failed')
        self.assertIn('google', task['progress']['copy']['error'])

    def test_fetch_failure_marks_copy_task_failed_with_reason(self):
        task = self.prepare()[0]
        with patch.object(movie_copy, 'fetch_copy', side_effect=movie_copy.CopyError(movie_copy.NOT_FOUND)):
            tasks._run_copy_task(task)
        self.assertEqual(task['status'], 'failed')
        self.assertIn('未找到', task['error'])
        self.assertEqual(task['progress']['copy']['status'], 'failed')
        self.assertEqual(self.nfo_values()['title'], '标题保留')
        self.assertIsNone(self.nfo_values()['plot'])

    def test_full_scan_creates_normal_task_with_copywriting_config(self):
        tasks._logs.clear()
        prepared = self.prepare('copy-on', skip=False)
        self.assertEqual(len(prepared), 1)
        task = prepared[0]
        self.assertEqual(task.get('task_type', 'scrape'), 'scrape')
        self.assertTrue(task['copywriting_enabled'])
        config = Path(task['config_path']).read_text(encoding='utf-8')
        self.assertIn('copywriting:', config)
        self.assertIn('fetch: true', config)

    def test_scheduled_copy_task_keeps_source_and_schedule_id(self):
        task = self.prepare('copy-on', source='schedule', schedule_id='schedule-1')[0]
        self.assertEqual(task['task_type'], 'copy')
        self.assertEqual(task['source'], 'schedule')
        self.assertEqual(task['schedule_id'], 'schedule-1')

    def test_full_pipeline_rewrite_updates_only_plot_in_existing_nfo(self):
        task = {
            'id': 'full-task', 'status': 'succeeded', 'task_type': 'scrape',
            'input_directory': str(self.video), 'input_files': [str(self.video)],
            'image_output': {'save_dir': str(self.media)},
            'file_organizer': {'generated_files': [str(self.nfo)]},
            'progress': {'copy': {'status': 'translated', 'plot': '日本語の紹介'},
                         'metadata': {'dvdid': 'SHKD-916', 'title': '标题保留', 'plot': '中文简介'}},
        }
        with patch.object(tasks, '_logs', {'full-task': []}):
            tasks._rewrite_copy_plot_after_scrape(task)
        values = self.nfo_values()
        self.assertEqual(values['title'], '标题保留')
        self.assertEqual(values['plot'], '中文简介')
        self.assertEqual(values['originalplot'], '日本語の紹介')

    def test_dual_nfo_folder_writes_only_the_nfo_bound_to_the_task_video(self):
        folder = self.root / 'dual'
        folder.mkdir()
        for name in ('SHKD-917.mp4', 'SHKD-918.mp4'):
            (folder / name).write_bytes(b'x' * 64)
        nfo_a = folder / 'SHKD-918.nfo'
        nfo_b = folder / 'SHKD-917.nfo'
        nfo_a.write_text('<?xml version="1.0" encoding="UTF-8"?>\n<movie>\n'
                         '  <title>甲标题</title>\n  <plot>甲已有简介</plot>\n'
                         '  <uniqueid type="num">SHKD-918</uniqueid>\n</movie>\n', encoding='utf-8')
        nfo_b.write_text('<?xml version="1.0" encoding="UTF-8"?>\n<movie>\n'
                         '  <title>乙标题</title>\n'
                         '  <uniqueid type="num">SHKD-917</uniqueid>\n</movie>\n', encoding='utf-8')
        for stem in ('SHKD-917', 'SHKD-918'):
            for suffix in ('poster.jpg', 'fanart.jpg'):
                Image.new('RGB', (80, 80), '#123456').save(folder / f'{stem}-{suffix}')
        stamp = time.time() - 3600
        for path in folder.iterdir():
            os.utime(path, (stamp, stamp))
        prepared = tasks._prepare_tasks(str(folder), 'copy-on', skip_scraped=True, source='manual',
                                        on_decision=lambda decision: None, review_guard=False)
        copy_tasks = [item for item in prepared if item['task_type'] == 'copy']
        self.assertEqual(len(copy_tasks), 1)
        task = copy_tasks[0]
        self.assertEqual(task['nfo_file'], str(nfo_b))
        before_a = nfo_a.read_bytes()
        fetched = {'code': 'SHKD-917', 'source': 'dmm', 'source_url': '',
                   'original': {'plot': '乙新简介'}}
        with patch.object(movie_copy, 'fetch_copy', return_value=fetched), \
             patch.object(tasks, '_notify_fnos_after_scrape'):
            tasks._run_copy_task(task)
        self.assertEqual(task['status'], 'succeeded')
        self.assertEqual(nfo_a.read_bytes(), before_a)
        root_b = ET.parse(nfo_b).getroot()
        self.assertEqual(root_b.findtext('title'), '乙标题')
        self.assertEqual(root_b.findtext('plot'), '乙新简介')
        self.assertEqual(task['progress']['metadata']['title'], '乙标题')

    def test_write_refuses_an_nfo_bound_to_another_film(self):
        folder = self.root / 'bound'
        folder.mkdir()
        video = folder / 'SHKD-917.mp4'
        other = folder / 'SHKD-918.mp4'
        video.write_bytes(b'x' * 64)
        other.write_bytes(b'x' * 64)
        nfo_a = folder / 'SHKD-918.nfo'
        nfo_a.write_text('<?xml version="1.0" encoding="UTF-8"?>\n<movie>\n'
                         '  <title>甲标题</title>\n  <plot>甲已有简介</plot>\n'
                         '  <uniqueid type="num">SHKD-918</uniqueid>\n</movie>\n', encoding='utf-8')
        task = {'id': 'bound', 'status': 'succeeded', 'input_directory': str(video),
                'input_files': [str(video)], 'nfo_file': str(nfo_a), 'dvdid': 'SHKD-917'}
        before = nfo_a.read_bytes()
        _, error = tasks._write_copy_nfo(task, {'plot': '新简介'}, 'SHKD-917')
        self.assertTrue(error)
        self.assertEqual(nfo_a.read_bytes(), before)

    def test_copy_write_preserves_unparseable_or_wrong_root_nfo(self):
        task = {'id': 'broken', 'status': 'succeeded', 'input_directory': str(self.video),
                'input_files': [str(self.video)], 'nfo_file': str(self.nfo), 'dvdid': 'SHKD-916'}
        truncated = ('<?xml version="1.0" encoding="UTF-8"?>\n<movie>\n'
                     '  <title>旧标题</title>\n  <plot>旧简介</plot>\n  <actor><name>演员甲</name>')
        self.nfo.write_text(truncated, encoding='utf-8')
        before = self.nfo.read_bytes()
        _, error = tasks._write_copy_nfo(task, {'plot': '新简介'}, 'SHKD-916')
        self.assertTrue(error)
        self.assertEqual(self.nfo.read_bytes(), before)
        self.nfo.write_text('<notmovie><title>旧标题</title><plot>旧简介</plot></notmovie>', encoding='utf-8')
        before = self.nfo.read_bytes()
        _, error = tasks._write_copy_nfo(task, {'plot': '新简介'}, 'SHKD-916')
        self.assertTrue(error)
        self.assertEqual(self.nfo.read_bytes(), before)
        # A valid existing NFO still updates in place.
        valid = '<?xml version="1.0" encoding="UTF-8"?>\n<movie>\n' \
                '  <title>旧标题</title>\n  <plot>旧简介</plot>\n' \
                '  <uniqueid type="num">SHKD-916</uniqueid>\n</movie>\n'
        self.nfo.write_text(valid, encoding='utf-8')
        _, error = tasks._write_copy_nfo(task, {'plot': '新简介'}, 'SHKD-916')
        self.assertEqual(error, '')
        self.assertEqual(self.nfo_values()['plot'], '新简介')
        # Missing target is created with the task film id.
        created = self.media / 'NEW-001.nfo'
        new_video = self.media / 'NEW-001.mp4'
        new_video.write_bytes(b'x' * 64)
        new_task = {'id': 'new', 'status': 'succeeded', 'input_directory': str(new_video),
                    'input_files': [str(new_video)], 'nfo_file': str(created), 'dvdid': 'NEW-001'}
        _, error = tasks._write_copy_nfo(new_task, {'plot': '新建简介'}, 'NEW-001')
        self.assertEqual(error, '')
        root = ET.parse(created).getroot()
        self.assertEqual(root.findtext('plot'), '新建简介')
        self.assertEqual(root.findtext('uniqueid'), 'NEW-001')

    def test_cancel_during_translation_blocks_write_and_success(self):
        task = self.prepare('copy-translate')[0]
        storage.save_tasks([task])
        started, release = threading.Event(), threading.Event()
        fetched = {'code': 'SHKD-916', 'source': 'dmm', 'source_url': '',
                   'original': {'plot': '日本語の紹介'}}

        def translate(*args, **kwargs):
            started.set()
            release.wait(5)
            return {'plot': '中文简介'}, '', 'google'

        with patch.object(movie_copy, 'fetch_copy', return_value=fetched), \
             patch.object(copy_translate, 'translate_values_with_engines', side_effect=translate), \
             patch.object(tasks, '_notify_fnos_after_scrape') as notify:
            worker = threading.Thread(target=tasks._run_copy_task, args=(task,))
            worker.start()
            try:
                self.assertTrue(started.wait(5))
                self.assertTrue(tasks.cancel_task(task['id']))
            finally:
                release.set()
                worker.join(5)
        self.assertFalse(worker.is_alive())
        self.assertEqual(task['status'], 'cancelled')
        self.assertIsNone(self.nfo_values()['plot'])
        notify.assert_not_called()

    def test_queued_copy_task_keeps_preset_snapshot_after_preset_changes(self):
        from types import SimpleNamespace

        network_a = {'proxy_free': {'missav': 'https://mirror-a.example.test'},
                     'timeout': 'PT9S', 'proxy_server': 'http://proxy-a.example.test:8080'}
        network_b = {'proxy_free': {'missav': 'https://mirror-b.example.test'},
                     'timeout': 'PT25S', 'proxy_server': 'http://proxy-b.example.test:9090'}
        self.save_preset('snapshot', fetch=True, translate=False, crawlers=['missavfix'], network=network_a)
        task = self.prepare('snapshot')[0]
        self.assertEqual(task['copy_crawlers'], ['missavfix'])
        self.save_preset('snapshot', fetch=True, translate=False, crawlers=['missavfix'], network=network_b)
        seen = {}
        module = SimpleNamespace(request=SimpleNamespace(proxies=None, timeout=None))

        def parse(movie):
            from javsp.config import Cfg

            seen['root'] = Cfg().network.proxy_free.get('missav')
            seen['timeout'] = module.request.timeout
            seen['proxies'] = module.request.proxies
            movie.dvdid = 'SHKD-916'
            movie.plot = '抓取简介'
            movie.url = ''

        module.parse_data = parse
        with patch('javsp_web.crawler_resolution.load_effective_crawler', return_value=module), \
             patch.object(tasks, '_notify_fnos_after_scrape'):
            tasks._run_copy_task(task)
        self.assertEqual(task['status'], 'succeeded')
        self.assertEqual(str(seen['root']).rstrip('/'), 'https://mirror-a.example.test')
        self.assertEqual(seen['timeout'], 9.0)
        self.assertEqual(seen['proxies'], {'http': 'http://proxy-a.example.test:8080',
                                           'https': 'http://proxy-a.example.test:8080'})

    def test_auto_backfill_keeps_library_plot_out_of_manual_override(self):
        task = self.prepare()[0]
        task_store.catalog_discovery({
            'id': task['library_id'], 'status': 'succeeded', 'input_directory': str(self.video),
            'input_files': [str(self.video)], 'title': '标题保留',
            'progress': {'metadata': {'dvdid': 'SHKD-916', 'title': '标题保留', 'plot': ''},
                         'output': {'save_dir': str(self.media)}},
        })
        fetched = {'code': 'SHKD-916', 'source': 'dmm', 'source_url': '',
                   'original': {'plot': '日本語の紹介'}}
        with patch.object(movie_copy, 'fetch_copy', return_value=fetched), \
             patch.object(tasks, '_notify_fnos_after_scrape'):
            tasks._run_copy_task(task)
        self.assertEqual(task['status'], 'succeeded')
        detail = task_store.catalog_detail(task['library_id'])
        self.assertEqual(detail['progress']['metadata']['plot'], '日本語の紹介')
        self.assertNotIn('plot', detail.get('metadata_override') or {})
        manual = tasks.update_film_copy(task['library_id'], {'plot': '手工简介'})
        self.assertIsNotNone(manual)
        detail = task_store.catalog_detail(task['library_id'])
        self.assertEqual(detail['metadata_override']['plot'], '手工简介')

    def nfo_values(self):
        root = ET.parse(self.nfo).getroot()
        return {name: root.findtext(name) for name in ('title', 'plot', 'originaltitle', 'originalplot')}


if __name__ == '__main__':
    unittest.main()
