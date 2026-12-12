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

from javsp.datatype import Movie, MovieInfo
from javsp.nfo import write_nfo
from javsp_web import copy_translate, manual_copy, movie_copy, storage, task_logs, tasks


class ApplyCopyTests(unittest.TestCase):
    def setUp(self):
        self.info = MovieInfo('TEST-001')
        self.info.title = '旧标题'
        self.info.plot = '旧简介'

    def test_fetch_success_replaces_only_the_plot_without_translating(self):
        fetched = {
            'code': 'TEST-001', 'source': 'dmm',
            'source_url': 'https://video.dmm.co.jp/av/content/?id=test00001',
            'original': {'title': '日本語タイトル', 'plot': '日本語の紹介'},
        }
        with patch.object(movie_copy, 'fetch_copy', return_value=fetched) as fetch:
            result = movie_copy.apply_to_info(self.info, 'TEST-001', network={'timeout': 10})
        self.assertEqual(result['status'], 'success')
        self.assertFalse(result['translated'])
        self.assertEqual(result['plot'], '日本語の紹介')
        self.assertNotIn('title', result)
        self.assertEqual((self.info.title, self.info.plot), ('旧标题', '日本語の紹介'))
        self.assertIsNone(self.info.ori_title)
        fetch.assert_called_once_with('TEST-001', network={'timeout': 10})

    def test_empty_plot_keeps_the_crawler_plot(self):
        fetched = {'code': 'TEST-001', 'source': 'dmm', 'source_url': '',
                   'original': {'plot': ''}}
        with patch.object(movie_copy, 'fetch_copy', return_value=fetched):
            result = movie_copy.apply_to_info(self.info, 'TEST-001')
        self.assertEqual(result['status'], 'success')
        self.assertEqual((self.info.title, self.info.plot), ('旧标题', '旧简介'))

    def test_missing_source_plot_is_reported_without_changing_metadata(self):
        with patch.object(movie_copy, 'fetch_copy', side_effect=movie_copy.CopyError(movie_copy.MISSING_PLOT)):
            result = movie_copy.apply_to_info(self.info, 'TEST-001')
        self.assertEqual(result['status'], 'failed')
        self.assertEqual(result['error'], movie_copy.MISSING_PLOT)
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

    def test_translation_failure_keeps_japanese_plot_and_reports_safe_error(self):
        fetched = {'code': 'TEST-001', 'source': 'dmm', 'source_url': '',
                   'original': {'plot': '日本語の紹介'}}
        with patch.object(movie_copy, 'fetch_copy', return_value=fetched), \
             patch.object(copy_translate, 'translate_values_with_engines',
                          return_value=(None, 'google: 请求超时；mymemory: 服务不可用', '')) as translate:
            result = movie_copy.apply_to_info(self.info, 'TEST-001', translate=True)
        self.assertEqual(result['status'], 'translation_failed')
        self.assertIn('google', result['error'])
        self.assertEqual((self.info.title, self.info.plot), ('旧标题', '日本語の紹介'))
        self.assertFalse(hasattr(self.info, 'ori_plot'))
        self.assertEqual(translate.call_args.args[2], {'plot': '日本語の紹介'})

    def test_translation_success_preserves_japanese_plot_as_original(self):
        fetched = {'code': 'TEST-001', 'source': 'dmm', 'source_url': '',
                   'original': {'plot': '日本語の紹介'}}
        with patch.object(movie_copy, 'fetch_copy', return_value=fetched), \
             patch.object(copy_translate, 'translate_values_with_engines',
                          return_value=({'plot': '中文简介'}, '', 'google')) as run:
            result = movie_copy.apply_to_info(self.info, 'TEST-001', translate=True)
        self.assertEqual(result['status'], 'translated')
        self.assertTrue(result['translated'])
        self.assertEqual((self.info.title, self.info.plot), ('旧标题', '中文简介'))
        self.assertEqual(self.info.ori_plot, '日本語の紹介')
        self.assertIsNone(self.info.ori_title)
        self.assertEqual(run.call_args.args[2], {'plot': '日本語の紹介'})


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
        movie = NS(files=[], dvdid='TEST-001', cid=None, data_src='normal', info=info,
                   fanart_file=None, poster_file=None)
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
        self.assertEqual(copy['plot'], '日本語の紹介')
        self.assertTrue(copy['translated'])
        text = '\n'.join(task_logs.log_text(task_logs.build_log_entries(lines, 'succeeded')))
        self.assertIn('影片简介 · 已写入中文简介并保留日文原文', text)

    def test_failed_copy_stage_keeps_a_readable_reason(self):
        lines = [self.event(status='failed', error=movie_copy.MISSING_PLOT)]
        text = '\n'.join(task_logs.log_text(task_logs.build_log_entries(lines, 'succeeded')))
        self.assertIn('简介抓取失败', text)
        self.assertIn('缺少简介', text)

    def test_manual_override_wins_over_automated_copy(self):
        lines = [
            self.event(status='translated', plot='日本語の紹介', translated=True),
            'JAVSP_PROGRESS ' + json.dumps({'stage': 'metadata', 'dvdid': 'TEST-001', 'title': '中文标题',
                                             'plot': '中文简介', 'actress': ['演员A']}, ensure_ascii=False),
        ]
        task = {'metadata_override': {'title': '手工标题', 'plot': '手工简介'}, 'image_output': {}}
        progress = tasks._task_progress(task, lines)
        self.assertEqual((progress['metadata']['title'], progress['metadata']['plot']), ('手工标题', '手工简介'))
        self.assertEqual(progress['copy']['plot'], '日本語の紹介')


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
        self.assertEqual(old.get('copywriting'), {'fetch': False, 'translate': False, 'copy_crawlers': ['dmm', 'jav321']})
        storage.save_preset({'id': 'new', 'name': '新预设', 'mode': 'form',
                             'form': {'copywriting': {'fetch': True, 'translate': True}}, 'content': ''})
        new, _ = tasks._preset_config_data('new')
        self.assertEqual(new.get('copywriting'), {'fetch': True, 'translate': True, 'copy_crawlers': ['dmm', 'jav321']})
        source = self.folder / 'input'
        source.mkdir()
        config_path, _ = tasks._build_task_config('task-one', str(source), 'new')
        import yaml
        written = yaml.safe_load(config_path.read_text(encoding='utf-8'))
        self.assertEqual(written['copywriting'], {'fetch': True, 'translate': True, 'copy_crawlers': ['dmm', 'jav321']})
        old_path, _ = tasks._build_task_config('task-two', str(source), 'old')
        self.assertEqual(yaml.safe_load(old_path.read_text(encoding='utf-8'))['copywriting'],
                         {'fetch': False, 'translate': False, 'copy_crawlers': ['dmm', 'jav321']})

    def test_manual_and_scheduled_tasks_share_the_preset_copywriting(self):
        import yaml
        storage.save_preset({'id': 'new', 'name': '新预设', 'mode': 'form',
                             'form': {'copywriting': {'fetch': True, 'translate': True},
                                      'translator': {'translation_engines': [
                                          {'name': 'mymemory'}, {'name': 'google'}]}},
                             'content': ''})
        source = self.folder / 'input'
        source.mkdir()
        manual = tasks.create_task(str(source), 'new', _defer=True)
        scheduled = tasks.create_task(str(source), 'new', source='schedule',
                                     schedule_id='schedule-one', _defer=True)
        for task, task_source in ((manual, 'manual'), (scheduled, 'schedule')):
            self.assertEqual(task['source'], task_source)
            written = yaml.safe_load(Path(task['config_path']).read_text(encoding='utf-8'))
            self.assertEqual(written['copywriting'], {'fetch': True, 'translate': True, 'copy_crawlers': ['dmm', 'jav321']})
            self.assertEqual([item['name'] for item in written['translator']['translation_engines']],
                             ['mymemory', 'google'])

    def test_yaml_presets_without_copywriting_remain_valid(self):
        storage.save_preset({'id': 'yaml-old', 'name': '旧 YAML', 'mode': 'yaml',
                             'form': {}, 'content': 'network:\n  retry: 4\n'})
        config, _ = tasks._preset_config_data('yaml-old')
        self.assertEqual(config['network']['retry'], 4)
        self.assertEqual(config['copywriting'], {'fetch': False, 'translate': False, 'copy_crawlers': ['dmm', 'jav321']})

    def test_saved_copy_crawler_order_survives_read_and_task_config(self):
        import yaml
        storage.save_preset({'id': 'ordered', 'name': '顺序', 'mode': 'form',
                             'form': {'copywriting': {'fetch': True, 'copy_crawlers': ['airavfix', 'dmm', 'jav321']}}})
        config, _ = tasks._preset_config_data('ordered')
        self.assertEqual(config['copywriting']['copy_crawlers'], ['airavfix', 'dmm', 'jav321'])
        source = self.folder / 'input'
        source.mkdir()
        task = tasks.create_task(str(source), 'ordered', _defer=True)
        written = yaml.safe_load(Path(task['config_path']).read_text(encoding='utf-8'))
        self.assertEqual(written['copywriting']['copy_crawlers'], ['airavfix', 'dmm', 'jav321'])
        self.assertEqual(task['copy_crawlers'], ['airavfix', 'dmm', 'jav321'])

    def test_old_nfo_code_recovers_the_numeric_prefix_from_the_video_name(self):
        self.assertEqual(tasks._copy_code_for('MIUM-1436', '300MIUM-1436.mp4'), '300MIUM-1436')
        self.assertEqual(tasks._copy_code_for('300MIUM-1436', '300MIUM-1436-C.mp4'), '300MIUM-1436')
        self.assertEqual(tasks._copy_code_for('', '300MIUM-1436.mp4'), '300MIUM-1436')
        self.assertEqual(tasks._copy_code_for('SHKD-916', '300MIUM-1436.mp4'), 'SHKD-916')

    def test_explicit_empty_copy_crawler_list_is_preserved(self):
        storage.save_preset({'id': 'empty', 'name': '空', 'mode': 'form',
                             'form': {'copywriting': {'fetch': True, 'copy_crawlers': []}}})
        config, _ = tasks._preset_config_data('empty')
        self.assertEqual(config['copywriting']['copy_crawlers'], [])
        self.assertEqual(tasks._copy_crawler_names(config), [])


class ManualCopyProtectionTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        old = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(old):
                self.enterContext(patch.object(storage, name, self.root / value.relative_to(old)))
        self.enterContext(patch.object(tasks, 'DATA_DIR', self.root))
        self.enterContext(patch.object(tasks, '_logs', {}))
        self.media = self.root / 'media'
        self.media.mkdir()

    def make_task(self, identity, title, plot):
        video = self.media / (identity + '.mp4')
        video.write_bytes(b'video')
        nfo = self.media / (identity + '.nfo')
        nfo.write_text(
            '<?xml version="1.0" encoding="UTF-8"?>\n'
            '<movie>\n'
            '  <title>' + title + '</title>\n'
            '  <plot>' + plot + '</plot>\n'
            '  <originaltitle>初回日文标题</originaltitle>\n'
            '  <originalplot>初回日文简介</originalplot>\n'
            '  <uniqueid type="num" default="true">' + identity + '</uniqueid>\n'
            '</movie>', encoding='utf-8')
        task_id = 'manual-' + identity
        record = {
            'id': task_id, 'status': 'succeeded', 'input_directory': str(video), 'input_files': [str(video)],
            'file_name': video.name, 'size_bytes': video.stat().st_size,
            'created_at': '2026-12-07T00:00:00+00:00',
            'log_tail': ['JAVSP_PROGRESS ' + json.dumps({
                'stage': 'metadata', 'dvdid': identity, 'title': title, 'plot': plot,
            }, ensure_ascii=False)],
            'image_output': {'save_dir': str(self.media)},
            'file_organizer': {'organized_files': [str(video)], 'generated_files': [str(nfo)]},
        }
        return task_id, video, nfo, record

    def nfo_values(self, path):
        from xml.etree import ElementTree as ET
        root = ET.parse(path).getroot()
        return {name: root.findtext(name) for name in ('title', 'plot', 'originaltitle', 'originalplot')}

    def run_pipeline(self, identity, video, nfo):
        config = NS(
            translator=NS(ai_enabled=False, engine=None),
            copywriting=NS(fetch=True, translate=True),
            network=NS(proxy_server=None, timeout=NS(total_seconds=lambda: 10)),
            crawler=NS(selection={'normal': ['test']}, ai_enabled=False, required_keys=['title']),
            summarizer=NS(
                extra_fanarts=NS(enabled=False), download_subtitles=False, move_files=False,
                existing_file_policy='never', cover=NS(highres=False, sakura_fallback=False),
                path=NS(hard_link=False), nfo=NS(custom_genres_fields=[], custom_tags_fields=[]),
                default=NS(title='未知标题', actress='未知演员', series='未知系列', director='未知导演',
                           producer='未知制作商', publisher='未知发行商'),
                censor_options_representation=['无码', '有码', '未知'],
            ),
        )
        info = MovieInfo(identity)
        info.title, info.plot = '新翻译标题', '旧抓取简介'
        info.ori_title = '新日文标题'
        info.covers, info.big_covers, info.preview_pics = [], [], []
        movie = Movie(identity)
        movie.files = [str(video)]
        movie.basename = identity
        movie.save_dir = str(self.media)
        movie.nfo_file = str(nfo)
        movie.fanart_file = str(self.media / 'fanart.jpg')
        movie.poster_file = str(self.media / 'poster.jpg')
        movie.info = info
        events = []

        def fake_apply(target, code, network=None, translate=False, engines=None):
            target.plot = '新翻译简介'
            target.ori_plot = '新日文简介'
            return {'status': 'translated', 'source': 'dmm',
                    'source_url': 'https://video.dmm.co.jp/av/content/?id=test00001',
                    'plot': '新日文简介', 'translated': True, 'error': ''}

        def generate_names(target):
            target.info.nfo_title = target.info.title

        namespace = dict(
            os=os, Cfg=lambda: config, logger=logging.getLogger('manual-copy-e2e'),
            tqdm=lambda *args, **kwargs: args[0] if args else Mock(), progress_enabled=lambda: True,
            progress_event=lambda stage, **values: events.append((stage, values)),
            parallel_crawler=Mock(return_value={'test': object()}), info_summary=Mock(return_value=True),
            fallback_media_type_id=lambda: 'normal', translate_movie_info=Mock(return_value=True),
            generate_names=generate_names, download_cover=Mock(return_value=None),
            process_poster=Mock(), write_nfo=write_nfo,
        )
        tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        function = next(node for node in tree.body if isinstance(node, ast.FunctionDef) and node.name == 'RunNormalMode')
        exec(compile(ast.Module(body=[function], type_ignores=[]), 'manual-copy-e2e', 'exec'), namespace)
        with patch.object(movie_copy, 'apply_to_info', side_effect=fake_apply), \
             patch('javsp.nfo.Cfg', return_value=config), \
             patch.dict(os.environ, {'JAVSP_WEB_DATA_DIR': str(self.root)}):
            namespace['RunNormalMode']([movie])
        return events

    def detail_metadata(self, identity, video, nfo, events):
        log_tail = [
            'JAVSP_PROGRESS ' + json.dumps({'stage': stage, **values}, ensure_ascii=False)
            for stage, values in events
        ]
        task_id = 'rescrape-' + identity
        storage.save_tasks([{
            'id': task_id, 'status': 'succeeded', 'input_directory': str(video), 'input_files': [str(video)],
            'file_name': video.name, 'size_bytes': video.stat().st_size,
            'created_at': '2026-12-07T01:00:00+00:00', 'log_tail': log_tail,
            'image_output': {'save_dir': str(self.media)},
            'file_organizer': {'organized_files': [str(video)], 'generated_files': [str(nfo)]},
        }])
        return tasks.get_task(task_id)['progress']['metadata']

    def test_manual_title_survives_rescrape_while_plot_and_japanese_originals_update(self):
        task_id, video, nfo, record = self.make_task('TEST-001', '抓取标题', '抓取简介')
        identity = 'TEST-001'
        storage.save_tasks([record])
        tasks.update_task_metadata(task_id, {
            'dvdid': 'TEST-001', 'title': '手工标题', 'plot': '抓取简介',
        }, True)
        self.assertEqual(manual_copy.get('TEST-001').get('title'), '手工标题')
        self.assertNotIn('plot', manual_copy.get('TEST-001'))
        before = self.nfo_values(nfo)
        self.assertEqual((before['originaltitle'], before['originalplot']), ('初回日文标题', '初回日文简介'))
        events = self.run_pipeline(identity, video, nfo)
        values = self.nfo_values(nfo)
        self.assertEqual(values['title'], '手工标题')
        self.assertEqual(values['plot'], '新翻译简介')
        self.assertEqual(values['originaltitle'], '新日文标题')
        self.assertEqual(values['originalplot'], '新日文简介')
        metadata = next(values for stage, values in reversed(events) if stage == 'metadata')
        self.assertEqual((metadata['title'], metadata['plot']), ('手工标题', '新翻译简介'))
        detail = self.detail_metadata(identity, video, nfo, events)
        self.assertEqual((detail['title'], detail['plot']), (values['title'], values['plot']))
        self.assertTrue(any(stage == 'notice' and '人工编辑' in item.get('message', '')
                            for stage, item in events))

    def test_manual_plot_survives_rescrape_while_title_and_japanese_originals_update(self):
        task_id, video, nfo, record = self.make_task('TEST-002', '抓取标题', '抓取简介')
        identity = 'TEST-002'
        storage.save_tasks([record])
        tasks.update_task_metadata(task_id, {
            'dvdid': 'TEST-002', 'title': '抓取标题', 'plot': '手工简介',
        }, True)
        self.assertEqual(manual_copy.get('TEST-002').get('plot'), '手工简介')
        self.assertNotIn('title', manual_copy.get('TEST-002'))
        before = self.nfo_values(nfo)
        self.assertEqual((before['originaltitle'], before['originalplot']), ('初回日文标题', '初回日文简介'))
        events = self.run_pipeline(identity, video, nfo)
        values = self.nfo_values(nfo)
        self.assertEqual(values['title'], '新翻译标题')
        self.assertEqual(values['plot'], '手工简介')
        self.assertEqual(values['originaltitle'], '新日文标题')
        self.assertEqual(values['originalplot'], '新日文简介')
        metadata = next(values for stage, values in reversed(events) if stage == 'metadata')
        self.assertEqual((metadata['title'], metadata['plot']), ('新翻译标题', '手工简介'))
        detail = self.detail_metadata(identity, video, nfo, events)
        self.assertEqual((detail['title'], detail['plot']), (values['title'], values['plot']))

    def test_copy_save_marks_only_plot_and_never_title(self):
        task_id, _, _, record = self.make_task('TEST-004', '抓取标题', '抓取简介')
        storage.save_tasks([record])
        tasks.update_task_copy(task_id, {'plot': '只改简介'})
        self.assertEqual(manual_copy.get('TEST-004'), {
            'plot': '只改简介', 'updated_at': manual_copy.get('TEST-004')['updated_at'],
        })
        self.assertNotIn('title', manual_copy.get('TEST-004'))
        self.assertEqual(tasks.get_task(task_id)['progress']['metadata']['title'], '抓取标题')

    def test_old_task_override_is_backfilled_and_survives_restart(self):
        _, _, _, record = self.make_task('TEST-003', '抓取标题', '抓取简介')
        record['metadata_override'] = {'dvdid': 'TEST-003', 'title': '旧手工标题', 'plot': '旧手工简介'}
        storage.save_tasks([record])
        self.assertFalse(manual_copy.get('TEST-003'))
        tasks._backfill_manual_copy()
        self.assertEqual(manual_copy.get('TEST-003')['title'], '旧手工标题')
        self.assertEqual(manual_copy.get('TEST-003')['plot'], '旧手工简介')
        self.assertTrue((storage.DATA_DIR / 'manual-copy.json').is_file())
        # The marker is read from disk, not from process memory.
        self.assertEqual(manual_copy.get('TEST-003')['title'], '旧手工标题')


if __name__ == '__main__':
    unittest.main()
