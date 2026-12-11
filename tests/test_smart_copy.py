"""Smart/full scrape coverage for plot-only DMM copy tasks."""
from __future__ import annotations

import json
import os
import tempfile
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

    def save_preset(self, preset_id, *, fetch=True, translate=False, engines=None, crawlers=None):
        copywriting = {'fetch': fetch, 'translate': translate}
        if crawlers is not None:
            copywriting['copy_crawlers'] = crawlers
        storage.save_preset({
            'id': preset_id, 'name': preset_id, 'mode': 'form',
            'form': {
                'scanner': {'minimum_size': '10B'},
                'copywriting': copywriting,
                'translator': {'translation_engines': engines or [{'name': 'google'}, {'name': 'mymemory'}],
                               'fields': {'title': True, 'plot': True}},
            },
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

    def nfo_values(self):
        root = ET.parse(self.nfo).getroot()
        return {name: root.findtext(name) for name in ('title', 'plot', 'originaltitle', 'originalplot')}


if __name__ == '__main__':
    unittest.main()
