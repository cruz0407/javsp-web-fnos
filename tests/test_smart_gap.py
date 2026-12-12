"""Smart scan gap planning: local completeness, only-missing repairs, previews."""
from __future__ import annotations

import os
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch

from PIL import Image

from javsp_web import incremental, local_preview, manual_copy, media_index, storage, task_actions, task_store, tasks

NFO = """<?xml version="1.0" encoding="UTF-8"?>
<movie>
  <title>标题保留</title>
  <uniqueid type="num" default="true">SHKD-916</uniqueid>
</movie>
"""
NFO_WITH_PLOT = NFO.replace('</movie>', '  <plot>已有简介</plot>\n</movie>')


class SmartGapTests(unittest.TestCase):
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
        storage.save_preset({
            'id': 'copy-on', 'name': 'copy-on', 'mode': 'form',
            'form': {
                'scanner': {'minimum_size': '10B'},
                'copywriting': {'fetch': True, 'translate': False},
                'translator': {'translation_engines': [{'name': 'google'}]},
            },
        })
        self.make_stable()

    def make_stable(self):
        stamp = time.time() - 3600
        for path in self.media.iterdir():
            if path.is_file():
                os.utime(path, (stamp, stamp))

    def prepare(self, *, preset='copy-on', skip=True, decisions=None):
        decisions = decisions if decisions is not None else []
        return tasks._prepare_tasks(str(self.media), preset, skip_scraped=skip,
                                    on_decision=decisions.append, review_guard=False), decisions

    def test_complete_film_is_skipped_with_reason(self):
        self.nfo.write_text(NFO_WITH_PLOT, encoding='utf-8')
        decisions = []
        with self.assertRaises(tasks.AllScrapedError):
            self.prepare(decisions=decisions)
        self.assertEqual(decisions[0]['state'], 'complete')
        self.assertEqual(decisions[0]['gaps'], [])
        self.assertEqual(decisions[0]['actions'], ['跳过'])
        self.assertIn('跳过', decisions[0]['reason'])

    def test_missing_preview_creates_only_a_local_preview_task(self):
        self.nfo.write_text(NFO_WITH_PLOT, encoding='utf-8')
        (self.media / 'preview.jpg').unlink()
        prepared, decisions = self.prepare()
        self.assertEqual(len(prepared), 1)
        task = prepared[0]
        self.assertEqual(task['task_type'], 'preview')
        self.assertEqual(task['input_files'], [str(self.video)])
        self.assertTrue(task['preview_gap'])
        self.assertIn('不联网', task['log_tail'][0])
        self.assertEqual(decisions[0]['state'], 'preview')
        self.assertEqual(decisions[0]['gaps'], ['预览'])
        self.assertIn('本地生成预览', decisions[0]['actions'][0])

    def test_preview_task_reports_success_and_failure(self):
        self.nfo.write_text(NFO_WITH_PLOT, encoding='utf-8')
        (self.media / 'preview.jpg').unlink()
        task = self.prepare()[0][0]
        with patch.object(local_preview, 'generate',
                          return_value=local_preview.PreviewResult('done', 40, 40, str(self.media / 'cache.jpg'))):
            tasks._run_preview_task(task)
        self.assertEqual(task['status'], 'succeeded')
        self.assertTrue(any('本地预览图已生成' in line for line in task['log_tail']))
        task['status'] = 'queued'
        with patch.object(local_preview, 'generate', side_effect=local_preview.PreviewError('未找到 ffmpeg')):
            tasks._run_preview_task(task)
        self.assertEqual(task['status'], 'failed')
        self.assertIn('ffmpeg', task['error'])

    def test_copy_task_queues_missing_preview_after_writing_plot(self):
        (self.media / 'preview.jpg').unlink()
        prepared, _ = self.prepare()
        task = prepared[0]
        self.assertEqual(task['task_type'], 'copy')
        self.assertTrue(task['preview_gap'])
        fetched = {'code': 'SHKD-916', 'source': 'dmm', 'source_url': '',
                   'original': {'plot': '日本語の紹介'}}
        with patch('javsp_web.movie_copy.fetch_copy', return_value=fetched), \
             patch.object(local_preview, 'queue', return_value=True) as queue:
            tasks._run_copy_task(task)
        self.assertEqual(task['status'], 'succeeded')
        queue.assert_called_once()
        self.assertEqual(queue.call_args.args[0], task['id'])
        self.assertTrue(any('不联网' in line for line in task['log_tail']))

    def test_missing_nfo_starts_a_normal_scrape_not_a_preview_repair(self):
        self.nfo.unlink()
        prepared, decisions = self.prepare()
        self.assertEqual(len(prepared), 1)
        self.assertNotIn(prepared[0].get('task_type'), ('preview', 'copy', 'artwork_repair'))
        self.assertEqual(decisions[0]['state'], 'new')
        self.assertIn('NFO', decisions[0]['gaps'])

    def test_missing_image_repairs_artwork_and_attaches_preview_gap(self):
        self.nfo.write_text(NFO_WITH_PLOT, encoding='utf-8')
        decision = incremental.Inspector().classify(self.video)
        media_index.save({
            **media_index.lookup(self.video),
            'artwork': {'cover_urls': ['https://example.test/cover'], 'preview_pics': [],
                        'fanart_file': str(self.media / 'fanart.jpg'),
                        'poster_file': str(self.media / 'poster.jpg'), 'save_dir': str(self.media)},
        })
        (self.media / 'poster.jpg').unlink()
        prepared, decisions = self.prepare()
        self.assertEqual(len(prepared), 1)
        self.assertEqual(prepared[0]['task_type'], 'artwork_repair')
        self.assertFalse(prepared[0]['preview_gap'])
        self.assertEqual(decisions[0]['gaps'], ['海报'])
        (self.media / 'preview.jpg').unlink()
        prepared, decisions = self.prepare()
        self.assertEqual(len(prepared), 1)
        self.assertEqual(prepared[0]['task_type'], 'artwork_repair')
        self.assertTrue(prepared[0]['preview_gap'])
        self.assertEqual(decisions[0]['gaps'], ['海报', '预览'])

    def test_combined_image_plot_and_preview_gaps_share_one_child(self):
        self.nfo.write_text(NFO, encoding='utf-8')
        incremental.Inspector().classify(self.video)
        media_index.save({
            **media_index.lookup(self.video),
            'artwork': {'cover_urls': ['https://example.test/cover'], 'preview_pics': [],
                        'fanart_file': str(self.media / 'fanart.jpg'),
                        'poster_file': str(self.media / 'poster.jpg'), 'save_dir': str(self.media)},
        })
        (self.media / 'poster.jpg').unlink()
        (self.media / 'preview.jpg').unlink()
        prepared, decisions = self.prepare()
        self.assertEqual(len(prepared), 1)
        task = prepared[0]
        self.assertEqual(task['task_type'], 'artwork_repair')
        self.assertTrue(task['copy_gap'])
        self.assertTrue(task['preview_gap'])
        self.assertEqual(decisions[0]['gaps'], ['海报', '简介', '预览'])
        self.assertEqual(decisions[0]['actions'][0], '补齐缺失图片')
        self.assertIn('补抓简介', decisions[0]['actions'][1])
        self.assertEqual(decisions[0]['actions'][2], '本地生成预览（不联网）')

        fetched = {'code': 'SHKD-916', 'source': 'dmm', 'source_url': '',
                   'original': {'plot': '日本語の紹介'}}

        def repair_succeeds(record, check=None):
            record.update(status='succeeded', error=None)

        with patch('javsp_web.artwork_repair.run', side_effect=repair_succeeds),              patch('javsp_web.movie_copy.fetch_copy', return_value=fetched),              patch.object(local_preview, 'queue', return_value=True) as queue:
            tasks._run_task(task)
        self.assertEqual(task['status'], 'succeeded')
        self.assertIn('日本語の紹介', self.nfo.read_text(encoding='utf-8'))
        queue.assert_called_once()
        self.assertEqual(queue.call_args.args[0], task['id'])
        self.assertFalse(queue.call_args.kwargs['force'])

    def test_shared_folder_checks_each_identity_and_never_shares_preview(self):
        second = self.media / 'DEF-456.mp4'
        second.write_bytes(b'y' * 64)
        os.utime(second, (time.time() - 3600, time.time() - 3600))
        self.nfo.write_text(NFO_WITH_PLOT, encoding='utf-8')
        (self.media / 'DEF-456.nfo').write_text(NFO_WITH_PLOT.replace('SHKD-916', 'DEF-456'), encoding='utf-8')
        for stem in ('SHKD-916', 'DEF-456'):
            for kind in ('poster', 'fanart'):
                Image.new('RGB', (80, 80), '#654321').save(self.media / f'{stem}-{kind}.jpg')
        prepared, decisions = self.prepare()
        self.assertEqual({task['task_type'] for task in prepared}, {'preview'})
        self.assertEqual(len(prepared), 2)
        self.assertEqual({Path(task['input_files'][0]).name for task in prepared},
                         {'SHKD-916.mp4', 'DEF-456.mp4'})
        self.assertTrue(all(decision['gaps'] == ['预览'] for decision in decisions))

    def test_readonly_folder_reports_missing_gaps_without_writing_tasks(self):
        (self.media / 'preview.jpg').unlink()
        self.nfo.unlink()
        with patch.object(incremental.Inspector, 'writable', staticmethod(lambda folder: False)):
            decisions = []
            with self.assertRaises(tasks.AllScrapedError):
                self.prepare(decisions=decisions)
        self.assertEqual(decisions[0]['state'], 'review')
        self.assertTrue(decisions[0]['readonly'])
        self.assertIn('目录只读', decisions[0]['reason'])
        self.assertIn('NFO', decisions[0]['gaps'])

    def test_readonly_plot_gap_is_a_skip_not_a_failed_copy_task(self):
        self.nfo.write_text(NFO, encoding='utf-8')
        with patch.object(incremental.Inspector, 'writable', staticmethod(lambda folder: False)):
            decisions = []
            with self.assertRaises(tasks.AllScrapedError):
                self.prepare(decisions=decisions)
        self.assertEqual(decisions[0]['state'], 'review')
        self.assertTrue(decisions[0]['readonly'])
        self.assertIn('目录只读', decisions[0]['reason'])
        self.assertEqual(decisions[0]['gaps'], ['简介'])

    def test_manual_plot_is_protected_and_skipped(self):
        manual_copy.update('SHKD-916', None, {'plot': '人工简介'})
        decisions = []
        with self.assertRaises(tasks.AllScrapedError):
            self.prepare(decisions=decisions)
        self.assertEqual(decisions[0]['state'], 'complete')
        self.assertTrue(decisions[0]['manual_plot'])
        self.assertIn('人工简介已保护', decisions[0]['reason'])
        self.assertEqual(decisions[0]['actions'], ['跳过'])

    def test_plan_decisions_list_gaps_without_creating_tasks(self):
        second = self.root / 'second'
        second.mkdir()
        video = second / 'DEF-456.mp4'
        video.write_bytes(b'y' * 64)
        os.utime(video, (time.time() - 3600, time.time() - 3600))
        self.nfo.write_text(NFO_WITH_PLOT, encoding='utf-8')
        (second / 'DEF-456.nfo').write_text(NFO_WITH_PLOT.replace('SHKD-916', 'DEF-456'), encoding='utf-8')
        for name in ('poster.jpg', 'fanart.jpg'):
            Image.new('RGB', (80, 80), '#654321').save(second / name)
        with patch.object(tasks, 'create_task', side_effect=AssertionError('plan must not create tasks')), \
             patch.object(media_index, 'save', side_effect=AssertionError('plan must stay read-only')), \
             patch.object(media_index, 'scan_cache', side_effect=AssertionError('plan must not write scan cache')):
            decisions = tasks._plan_decisions(str(self.root), 'copy-on')
        self.assertEqual(len(decisions), 2)
        self.assertEqual(sum(decision['state'] in ('new', 'copy', 'repair', 'preview') for decision in decisions), 1)
        by_name = {decision['name']: decision for decision in decisions}
        self.assertEqual(by_name['SHKD-916.mp4']['gaps'], [])
        self.assertEqual(by_name['DEF-456.mp4']['state'], 'preview')
        self.assertEqual(by_name['DEF-456.mp4']['gaps'], ['预览'])
        self.assertEqual(by_name['DEF-456.mp4']['actions'], ['本地生成预览（不联网）'])

    def test_complete_plan_creates_no_child_and_no_scan(self):
        self.nfo.write_text(NFO_WITH_PLOT, encoding='utf-8')
        with patch.object(tasks, '_enqueue_task') as enqueue:
            task = tasks.create_gap_plan(str(self.media), 'copy-on')
            self.assertEqual(task['status'], 'queued')
            self.assertEqual(task['gap_plan']['phase'], 'queued')
            self.assertEqual(enqueue.call_count, 1)
        with patch.object(tasks, '_enqueue_task') as enqueue:
            tasks.run_gap_plan(task)
        enqueue.assert_not_called()
        parent = storage.get_task_record(task['id'])
        self.assertEqual(parent['task_type'], 'gap')
        self.assertEqual(parent['status'], 'succeeded')
        self.assertEqual(parent['gap_batch']['created_tasks'], 0)
        self.assertEqual(parent['gap_batch']['skipped_complete'], 1)
        self.assertEqual(parent['gap_plan']['phase'], 'done')
        self.assertEqual([item for item in storage.load_tasks() if item.get('batch_id') == task['id'] and item['id'] != task['id']], [])
        self.assertEqual([item for item in storage.load_tasks() if item.get('task_type') == 'scan'], [])

    def test_background_plan_creates_repair_children_and_reuses_the_active_row(self):
        self.nfo.write_text(NFO_WITH_PLOT, encoding='utf-8')
        preview_only = self.root / 'preview-only'
        preview_only.mkdir()
        preview_video = preview_only / 'PREV-002.mp4'
        preview_video.write_bytes(b'p' * 64)
        (preview_only / 'PREV-002.nfo').write_text(NFO_WITH_PLOT.replace('SHKD-916', 'PREV-002'), encoding='utf-8')
        for name in ('poster.jpg', 'fanart.jpg'):
            Image.new('RGB', (80, 80), '#223344').save(preview_only / name)
        copy_only = self.root / 'copy-only'
        copy_only.mkdir()
        copy_video = copy_only / 'COPY-003.mp4'
        copy_video.write_bytes(b'c' * 64)
        (copy_only / 'COPY-003.nfo').write_text(NFO.replace('SHKD-916', 'COPY-003'), encoding='utf-8')
        for name in ('poster.jpg', 'fanart.jpg', 'preview.jpg'):
            Image.new('RGB', (80, 80), '#334455').save(copy_only / name)
        new_only = self.root / 'new-only'
        new_only.mkdir()
        (new_only / 'NEW-004.mp4').write_bytes(b'n' * 64)
        for folder in (preview_only, copy_only, new_only):
            for path in folder.iterdir():
                if path.is_file():
                    os.utime(path, (time.time() - 3600, time.time() - 3600))

        with patch.object(tasks, '_enqueue_task') as enqueue:
            plan = tasks.create_gap_plan(str(self.root), 'copy-on')
        self.assertFalse(plan['reused'])
        self.assertEqual(plan['status'], 'queued')
        with patch.object(tasks, '_enqueue_task') as enqueue:
            reused = tasks.create_gap_plan(str(self.root), 'copy-on')
        self.assertTrue(reused['reused'])
        self.assertEqual(reused['id'], plan['id'])
        enqueue.assert_not_called()

        with patch.object(tasks, '_enqueue_task') as enqueue:
            tasks.run_gap_plan(plan)
        self.assertEqual(enqueue.call_count, 3)
        parent = storage.get_task_record(plan['id'])
        self.assertEqual(parent['task_type'], 'gap')
        self.assertEqual(parent['status'], 'succeeded')
        self.assertEqual(parent['gap_batch']['total_films'], 4)
        self.assertEqual(parent['gap_batch']['created_tasks'], 3)
        self.assertEqual(parent['gap_batch']['skipped_complete'], 1)
        self.assertIn('直接创建 3 个修复子任务', parent['gap_batch']['message'])
        children = [item for item in storage.load_tasks() if item.get('batch_id') == plan['id'] and item['id'] != plan['id']]
        self.assertEqual(len(children), 3)
        self.assertNotIn('scan', {child.get('task_type', 'scrape') for child in children})
        self.assertEqual({child.get('task_type', 'scrape') for child in children},
                         {'scrape', 'copy', 'preview'})
        with patch.object(tasks, '_enqueue_task') as enqueue_again:
            reused_after_done = tasks.create_gap_plan(str(self.root), 'copy-on')
        self.assertFalse(reused_after_done['reused'])
        self.assertNotEqual(reused_after_done['id'], plan['id'])

    def test_cancelled_plan_never_creates_children(self):
        with patch.object(tasks, '_enqueue_task'):
            task = tasks.create_gap_plan(str(self.media), 'copy-on')
        self.assertTrue(tasks.cancel_task(task['id']))
        with patch.object(tasks, '_enqueue_task') as enqueue:
            tasks.run_gap_plan(task)
        enqueue.assert_not_called()
        record = storage.get_task_record(task['id'])
        self.assertEqual(record['status'], 'cancelled')
        self.assertIn('未创建修复子任务', record['gap_plan']['message'])
        self.assertEqual([item for item in storage.load_tasks()
                          if item.get('batch_id') == task['id'] and item['id'] != task['id']], [])

    def test_failed_plan_keeps_a_readable_failure_on_the_row(self):
        missing = self.root / 'gone'
        missing.mkdir()
        with patch.object(tasks, '_enqueue_task'):
            task = tasks.create_gap_plan(str(missing), 'copy-on')
        missing.rmdir()
        tasks.run_gap_plan(task)
        record = storage.get_task_record(task['id'])
        self.assertEqual(record['status'], 'failed')
        self.assertIn('智能计划失败', record['error'])
        self.assertIn('输入路径不存在', record['gap_plan']['message'])
        self.assertEqual([item for item in storage.load_tasks()
                          if item.get('batch_id') == task['id'] and item['id'] != task['id']], [])

    def test_plan_with_an_explicit_file_list_does_not_block_its_own_children(self):
        with patch.object(tasks, '_enqueue_task'):
            task = tasks.create_gap_plan(str(self.video), 'copy-on', [str(self.video)])
        with patch.object(tasks, '_enqueue_task') as enqueue:
            tasks.run_gap_plan(task)
        parent = storage.get_task_record(task['id'])
        self.assertEqual(parent['status'], 'succeeded')
        self.assertEqual(parent['gap_batch']['created_tasks'], 1)
        self.assertEqual(enqueue.call_count, 1)

    def test_retry_of_a_failed_plan_creates_another_plan_not_a_full_scan(self):
        missing = self.root / 'gone-retry'
        missing.mkdir()
        with patch.object(tasks, '_enqueue_task'):
            task = tasks.create_gap_plan(str(missing), 'copy-on')
        missing.rmdir()
        tasks.run_gap_plan(task)
        self.assertEqual(storage.get_task_record(task['id'])['status'], 'failed')
        with patch.object(tasks, '_enqueue_task') as enqueue:
            result = task_actions.retry_batch([task['id']])
        self.assertEqual(result['count'], 1)
        retry = result['tasks'][0]
        self.assertEqual(retry['task_type'], 'gap')
        self.assertIsNotNone(retry['gap_plan'])
        self.assertEqual(retry['gap_plan']['phase'], 'queued')
        self.assertEqual(storage.get_task_record(task['id'])['retry_task_id'], retry['id'])
        enqueue.assert_called_once()
        self.assertFalse(any(item.get('task_type') == 'scan' for item in storage.load_tasks()))

    def test_plan_row_summary_exposes_background_progress(self):
        with patch.object(tasks, '_enqueue_task'):
            task = tasks.create_gap_plan(str(self.media), 'copy-on')
        tasks.run_gap_plan(task)
        summary = next(item for item in tasks.list_task_summaries(limit=20)['items']
                       if item['id'] == task['id'])
        self.assertEqual(summary['gap_plan']['phase'], 'done')
        self.assertEqual(summary['gap_plan']['checked'], 1)
        detail = tasks.get_task(task['id'])
        self.assertEqual(detail['gap_batch']['created_tasks'], 1)
        self.assertEqual(detail['gap_plan']['created'], 1)

    def test_retry_of_preview_child_clones_preview_instead_of_scanning(self):
        task_store.upsert({'id': 'preview-failed', 'task_type': 'preview', 'status': 'failed',
                           'name': '补预览：SHKD-916.mp4', 'file_name': 'SHKD-916.mp4',
                           'input_directory': str(self.video), 'input_files': [str(self.video)],
                           'preset_id': 'copy-on', 'preset_name': 'copy-on', 'batch_id': 'batch-1',
                           'created_at': '2026-12-12T00:00:00+08:00', 'error': 'ffmpeg 失败'})
        with patch.object(tasks, '_enqueue_task') as enqueue:
            result = task_actions.retry_batch(['preview-failed'])
        self.assertEqual(result['count'], 1)
        clone = result['tasks'][0]
        self.assertEqual(clone['task_type'], 'preview')
        self.assertEqual(clone['input_files'], [str(self.video)])
        self.assertEqual(clone['batch_id'], 'batch-1')
        self.assertEqual(clone['retry_of'], 'preview-failed')
        enqueue.assert_called_once()
        self.assertEqual(storage.get_task_record('preview-failed')['retry_task_id'], clone['id'])

    def test_plan_and_prepare_reject_a_folder_without_video(self):
        empty = self.root / 'empty'
        empty.mkdir()
        with self.assertRaises(tasks.NoScrapeTasksError):
            tasks._plan_decisions(str(empty))


if __name__ == '__main__':
    unittest.main()
