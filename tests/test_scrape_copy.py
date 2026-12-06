"""Scrape-time DMM/FANZA copy fetch, translation, NFO and preset coverage."""
from __future__ import annotations

import ast
import json
import logging
import os
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace as NS
from unittest.mock import Mock, patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp.datatype import MovieInfo
from javsp.nfo import write_nfo
from javsp_web import ai, ai_translate, movie_copy, storage, task_logs, tasks


class ApplyCopyTests(unittest.TestCase):
    def setUp(self):
        self.info = MovieInfo('TEST-001')
        self.info.title = '旧标题'
        self.info.plot = '旧简介'

    def test_fetch_success_replaces_only_supplied_copy_without_translating(self):
        fetched = {
            'code': 'TEST-001', 'source': 'dmm',
            'source_url': 'https://video.dmm.co.jp/av/content/?id=test00001',
            'original': {'title': '日本語タイトル', 'plot': '日本語の紹介'},
        }
        with patch.object(movie_copy, 'fetch_copy', return_value=fetched) as fetch:
            result = movie_copy.apply_to_info(self.info, 'TEST-001', network={'timeout': 10})
        self.assertEqual(result['status'], 'success')
        self.assertFalse(result['translated'])
        self.assertEqual((result['title'], result['plot']), ('日本語タイトル', '日本語の紹介'))
        self.assertEqual((self.info.title, self.info.plot), ('日本語タイトル', '日本語の紹介'))
        self.assertIsNone(self.info.ori_title)
        fetch.assert_called_once_with('TEST-001', network={'timeout': 10})

    def test_empty_plot_keeps_the_crawler_plot(self):
        fetched = {'code': 'TEST-001', 'source': 'dmm', 'source_url': '',
                   'original': {'title': '日本語タイトル', 'plot': ''}}
        with patch.object(movie_copy, 'fetch_copy', return_value=fetched):
            result = movie_copy.apply_to_info(self.info, 'TEST-001')
        self.assertEqual(result['status'], 'success')
        self.assertEqual(self.info.title, '日本語タイトル')
        self.assertEqual(self.info.plot, '旧简介')

    def test_missing_source_copy_is_reported_without_changing_metadata(self):
        with patch.object(movie_copy, 'fetch_copy', side_effect=movie_copy.CopyError(movie_copy.MISSING_TITLE)):
            result = movie_copy.apply_to_info(self.info, 'TEST-001')
        self.assertEqual(result['status'], 'failed')
        self.assertEqual(result['error'], movie_copy.MISSING_TITLE)
        self.assertEqual((self.info.title, self.info.plot), ('旧标题', '旧简介'))

    def test_missing_code_and_unexpected_errors_stay_safe(self):
        with patch.object(movie_copy, 'fetch_copy') as fetch:
            result = movie_copy.apply_to_info(self.info, '')
        self.assertEqual(result['error'], movie_copy.NO_CODE)
        fetch.assert_not_called()
        with patch.object(movie_copy, 'fetch_copy', side_effect=RuntimeError('sk-private-upstream')):
            result = movie_copy.apply_to_info(self.info, 'TEST-001')
        self.assertEqual(result['status'], 'failed')
        self.assertNotIn('sk-private', result['error'])
        self.assertEqual(result['error'], movie_copy.FETCH_FAILED)

    def test_translation_failure_keeps_japanese_and_reports_safe_error(self):
        fetched = {'code': 'TEST-001', 'source': 'dmm', 'source_url': '',
                   'original': {'title': '日本語タイトル', 'plot': '日本語の紹介'}}
        with patch.object(movie_copy, 'fetch_copy', return_value=fetched), \
             patch.object(ai_translate, 'translate_movie', side_effect=ai.AIError('未启用 AI 刮削')) as translate:
            result = movie_copy.apply_to_info(self.info, 'TEST-001', translate=True)
        self.assertEqual(result['status'], 'translation_failed')
        self.assertIn('未启用 AI 刮削', result['error'])
        self.assertEqual((self.info.title, self.info.plot), ('日本語タイトル', '日本語の紹介'))
        self.assertFalse(hasattr(self.info, 'ori_plot'))
        translate.assert_called_once()

    def test_translation_success_preserves_japanese_as_original(self):
        fetched = {'code': 'TEST-001', 'source': 'dmm', 'source_url': '',
                   'original': {'title': '日本語タイトル', 'plot': '日本語の紹介'}}

        def translate(info, fields):
            self.assertTrue(fields.title and fields.plot)
            info.ori_title, info.title = info.title, '中文标题'
            info.ori_plot, info.plot = info.plot, '中文简介'

        with patch.object(movie_copy, 'fetch_copy', return_value=fetched), \
             patch.object(ai_translate, 'translate_movie', side_effect=translate) as run:
            result = movie_copy.apply_to_info(self.info, 'TEST-001', translate=True)
        self.assertEqual(result['status'], 'translated')
        self.assertTrue(result['translated'])
        self.assertEqual((self.info.title, self.info.plot), ('中文标题', '中文简介'))
        self.assertEqual((self.info.ori_title, self.info.ori_plot), ('日本語タイトル', '日本語の紹介'))
        run.assert_called_once()

    def test_fetched_title_replaces_stale_crawler_original_and_break_metadata(self):
        self.info.ori_title = '旧的原始标题'
        self.info.title_break = ['旧']
        self.info.ori_title_break = ['旧']
        fetched = {'code': 'TEST-001', 'source': 'dmm', 'source_url': '',
                   'original': {'title': '日本語タイトル', 'plot': '日本語の紹介'}}
        with patch.object(movie_copy, 'fetch_copy', return_value=fetched):
            movie_copy.apply_to_info(self.info, 'TEST-001')
        self.assertEqual(self.info.title, '日本語タイトル')
        self.assertIsNone(self.info.ori_title)
        self.assertFalse(hasattr(self.info, 'title_break'))
        self.assertFalse(hasattr(self.info, 'ori_title_break'))


class CopyNfoTests(unittest.TestCase):
    def test_nfo_keeps_translated_copy_and_japanese_originals(self):
        info = MovieInfo('TEST-001')
        info.title = '中文标题'
        info.nfo_title = 'TEST-001 中文标题'
        info.plot = '中文简介'
        info.ori_title = '日本語タイトル'
        info.ori_plot = '日本語の紹介'
        info.genre = []
        config = NS(summarizer=NS(
            nfo=NS(custom_genres_fields=[], custom_tags_fields=[]),
            default=NS(title='未知标题', actress='未知演员', series='未知系列', director='未知导演',
                       producer='未知制作商', publisher='未知发行商'),
            censor_options_representation=['无码', '有码', '未知'],
        ))
        with tempfile.TemporaryDirectory() as folder, patch('javsp.nfo.Cfg', return_value=config):
            path = Path(folder) / 'movie.nfo'
            write_nfo(info, path)
            text = path.read_text(encoding='utf-8')
        self.assertIn('<title>TEST-001 中文标题</title>', text)
        self.assertIn('<originaltitle>日本語タイトル</originaltitle>', text)
        self.assertIn('<plot>中文简介</plot>', text)
        self.assertIn('<originalplot>日本語の紹介</originalplot>', text)


class CopyPipelineTests(unittest.TestCase):
    def run_pipeline(self, copywriting, apply_result=None, apply_error=None):
        config = NS(
            translator=NS(ai_enabled=False, engine=None),
            copywriting=copywriting,
            network=NS(proxy_server=None, timeout=NS(total_seconds=lambda: 10)),
            crawler=NS(selection={'normal': ['test']}, ai_enabled=False, required_keys=['title']),
            summarizer=NS(extra_fanarts=NS(enabled=False), download_subtitles=False, move_files=False,
                          cover=NS(highres=False, sakura_fallback=False),
                          path=NS(hard_link=False), nfo=NS(custom_genres_fields=[], custom_tags_fields=[])),
        )
        info = NS(dvdid='TEST-001', cid=None, title='旧标题', plot='旧简介', actress=[], director=None,
                  producer=None, publisher=None, publish_date=None, big_covers=[], covers=[], preview_pics=[])
        movie = NS(files=[], dvdid='TEST-001', cid=None, data_src='normal', info=info)
        events = []
        output = Mock(side_effect=OSError('stop at output boundary'))
        namespace = dict(
            os=os, Cfg=lambda: config, logger=logging.getLogger('copy-pipeline-test'),
            tqdm=lambda *args, **kwargs: args[0] if args else Mock(), progress_enabled=lambda: True,
            progress_event=lambda stage, **values: events.append((stage, values)),
            parallel_crawler=Mock(return_value={'test': object()}), info_summary=Mock(return_value=True),
            fallback_media_type_id=lambda: 'normal', translate_movie_info=Mock(return_value=True),
            generate_names=output,
        )
        namespace['download_cover'] = Mock(return_value=None)
        tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        function = next(node for node in tree.body if isinstance(node, ast.FunctionDef) and node.name == 'RunNormalMode')
        exec(compile(ast.Module(body=[function], type_ignores=[]), 'copy-worker-test', 'exec'), namespace)
        with patch.object(movie_copy, 'apply_to_info', return_value=apply_result,
                          side_effect=apply_error) as apply:
            with self.assertRaises(RuntimeError):
                namespace['RunNormalMode']([movie])
        return events, output, apply

    def test_fetch_failure_is_recorded_and_the_movie_continues(self):
        result = {'status': 'failed', 'source': '', 'source_url': '', 'title': '', 'plot': '',
                  'translated': False, 'error': movie_copy.NOT_FOUND}
        events, output, apply = self.run_pipeline(NS(fetch=True, translate=False), apply_result=result)
        self.assertEqual([values['status'] for stage, values in events if stage == 'copy'], ['running', 'failed'])
        output.assert_called_once()
        apply.assert_called_once()

    def test_translation_failure_is_recorded_and_the_movie_continues(self):
        result = {'status': 'translation_failed', 'source': 'dmm', 'source_url': 'https://video.dmm.co.jp/',
                  'title': '日本語タイトル', 'plot': '', 'translated': False, 'error': '翻译失败，已保留日文原文。'}
        events, output, _ = self.run_pipeline(NS(fetch=True, translate=True), apply_result=result)
        self.assertEqual([values['status'] for stage, values in events if stage == 'copy'],
                         ['running', 'translation_failed'])
        self.assertTrue(any(values.get('error') for stage, values in events if stage == 'copy'))
        output.assert_called_once()

    def test_disabled_copywriting_runs_no_extra_stage(self):
        events, output, apply = self.run_pipeline(NS(fetch=False, translate=True))
        self.assertFalse(any(stage == 'copy' for stage, _ in events))
        apply.assert_not_called()
        output.assert_called_once()


class CopyProgressTests(unittest.TestCase):
    def event(self, **values):
        return 'JAVSP_PROGRESS ' + json.dumps({'stage': 'copy', **values}, ensure_ascii=False)

    def test_copy_stage_result_and_failure_are_parsed_and_logged(self):
        lines = [
            self.event(status='running'),
            self.event(status='translated', source='dmm', source_url='https://video.dmm.co.jp/av/content/?id=test00001',
                       title='日本語タイトル', plot='日本語の紹介', translated=True),
        ]
        progress = tasks._progress_from_logs(lines)
        copy = progress['copy']
        self.assertEqual(copy['status'], 'translated')
        self.assertEqual(copy['title'], '日本語タイトル')
        self.assertTrue(copy['translated'])
        text = '\n'.join(task_logs.log_text(task_logs.build_log_entries(lines, 'succeeded')))
        self.assertIn('影片文案 · 已写入中文译文并保留日文原文', text)

    def test_failed_copy_stage_keeps_a_readable_reason(self):
        lines = [self.event(status='failed', error=movie_copy.MISSING_TITLE)]
        text = '\n'.join(task_logs.log_text(task_logs.build_log_entries(lines, 'succeeded')))
        self.assertIn('文案抓取失败', text)
        self.assertIn('缺少标题', text)

    def test_manual_override_wins_over_automated_copy(self):
        lines = [
            self.event(status='translated', title='日本語タイトル', plot='日本語の紹介', translated=True),
            'JAVSP_PROGRESS ' + json.dumps({'stage': 'metadata', 'dvdid': 'TEST-001', 'title': '中文标题',
                                             'plot': '中文简介', 'actress': ['演员A']}, ensure_ascii=False),
        ]
        task = {'metadata_override': {'title': '手工标题', 'plot': '手工简介'}, 'image_output': {}}
        progress = tasks._task_progress(task, lines)
        self.assertEqual((progress['metadata']['title'], progress['metadata']['plot']), ('手工标题', '手工简介'))
        self.assertEqual(progress['copy']['title'], '日本語タイトル')


class CopyPresetTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.folder = Path(self.temporary.name)
        self.enterContext(patch.object(storage, 'DATA_DIR', self.folder))
        self.enterContext(patch.object(tasks, 'DATA_DIR', self.folder))
        self.enterContext(patch.object(tasks, '_logs', {}))
        for name in ('PRESETS_FILE', 'CONFIG_FILE', 'TASKS_FILE'):
            self.enterContext(patch.object(storage, name, self.folder / name.lower()))

    def test_old_presets_get_disabled_copywriting_and_new_presets_flow_into_task_config(self):
        storage.save_preset({'id': 'old', 'name': '旧预设', 'mode': 'form', 'form': {}, 'content': ''})
        old, _ = tasks._preset_config_data('old')
        self.assertEqual(old.get('copywriting'), {'fetch': False, 'translate': False})
        storage.save_preset({'id': 'new', 'name': '新预设', 'mode': 'form',
                             'form': {'copywriting': {'fetch': True, 'translate': True}}, 'content': ''})
        new, _ = tasks._preset_config_data('new')
        self.assertEqual(new.get('copywriting'), {'fetch': True, 'translate': True})
        source = self.folder / 'input'
        source.mkdir()
        config_path, _ = tasks._build_task_config('task-one', str(source), 'new')
        import yaml
        written = yaml.safe_load(config_path.read_text(encoding='utf-8'))
        self.assertEqual(written['copywriting'], {'fetch': True, 'translate': True})
        old_path, _ = tasks._build_task_config('task-two', str(source), 'old')
        self.assertEqual(yaml.safe_load(old_path.read_text(encoding='utf-8'))['copywriting'],
                         {'fetch': False, 'translate': False})

    def test_manual_and_scheduled_tasks_share_the_preset_copywriting(self):
        import yaml
        storage.save_preset({'id': 'new', 'name': '新预设', 'mode': 'form',
                             'form': {'copywriting': {'fetch': True, 'translate': True}}, 'content': ''})
        source = self.folder / 'input'
        source.mkdir()
        manual = tasks.create_task(str(source), 'new', _defer=True)
        scheduled = tasks.create_task(str(source), 'new', source='schedule',
                                     schedule_id='schedule-one', _defer=True)
        for task, task_source in ((manual, 'manual'), (scheduled, 'schedule')):
            self.assertEqual(task['source'], task_source)
            written = yaml.safe_load(Path(task['config_path']).read_text(encoding='utf-8'))
            self.assertEqual(written['copywriting'], {'fetch': True, 'translate': True})

    def test_yaml_presets_without_copywriting_remain_valid(self):
        storage.save_preset({'id': 'yaml-old', 'name': '旧 YAML', 'mode': 'yaml',
                             'form': {}, 'content': 'network:\n  retry: 4\n'})
        config, _ = tasks._preset_config_data('yaml-old')
        self.assertEqual(config['network']['retry'], 4)
        self.assertEqual(config['copywriting'], {'fetch': False, 'translate': False})


if __name__ == '__main__':
    unittest.main()
