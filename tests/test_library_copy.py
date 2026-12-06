"""Saving DMM copy for durable library records without a live scrape task."""
from __future__ import annotations

import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch
from xml.etree import ElementTree as ET

from fastapi import FastAPI
from fastapi.testclient import TestClient

from javsp_web import copy_translate, manual_copy, movie_copy, movie_copy_api, storage, task_store, tasks
from javsp_web.auth import current_user


def dmm_copy(title="日本語タイトル", plot="日本語の紹介"):
    return {"code": "SHKD-916", "source": "dmm",
            "source_url": "https://video.dmm.co.jp/av/content/?id=shkd00916",
            "original": {"title": title, "plot": plot}}


class LibraryCopyTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.folder = Path(temporary.name)
        old = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(old):
                self.enterContext(patch.object(storage, name, self.folder / value.relative_to(old)))
        self.enterContext(patch.object(tasks, 'DATA_DIR', self.folder))
        self.enterContext(patch.object(tasks, '_logs', {}))
        self.media = self.folder / 'media'
        self.media.mkdir()
        self.video = self.media / 'SHKD-916.mp4'
        self.video.write_bytes(b'video')
        self.nfo = self.media / 'SHKD-916.nfo'
        self.nfo.write_text(
            '<?xml version="1.0" encoding="UTF-8"?>\n'
            '<movie>\n'
            '  <title>抓取标题</title>\n'
            '  <plot>抓取简介</plot>\n'
            '  <originaltitle>日本語タイトル</originaltitle>\n'
            '  <originalplot>日本語の紹介</originalplot>\n'
            '  <uniqueid type="num" default="true">SHKD-916</uniqueid>\n'
            '  <director>留存的导演</director>\n'
            '</movie>', encoding='utf-8')
        self.film_id = 'indexed-shkd916'
        task_store.catalog_discovery({
            'id': self.film_id, 'status': 'succeeded', 'input_directory': str(self.video),
            'input_files': [str(self.video)], 'title': '抓取标题', 'cover_count': 0, 'fanart_count': 0,
            'progress': {'metadata': {'dvdid': 'SHKD-916', 'title': '抓取标题', 'plot': '抓取简介',
                                      'actress': ['演员A'], 'producer': '片商'},
                         'output': {'save_dir': str(self.media)}},
        })
        self.fetch = self.enterContext(patch.object(movie_copy, 'fetch_copy', return_value=dmm_copy()))
        self.client = self.enterContext(self.make_client({'username': 'editor', 'role': 'operator'}))

    def make_client(self, user):
        app = FastAPI()
        app.include_router(movie_copy_api.router)
        if user is not None:
            app.dependency_overrides[current_user] = lambda: user
        client = TestClient(app)
        self.addCleanup(client.close)
        return client

    def nfo_values(self):
        root = ET.parse(self.nfo).getroot()
        return {name: root.findtext(name) for name in ('title', 'plot', 'originaltitle', 'originalplot', 'director')}

    def detail(self):
        return task_store.catalog_detail(self.film_id)

    def test_indexed_library_saves_title_to_record_and_nfo_without_task(self):
        response = self.client.put(f'/api/tasks/{self.film_id}/copy', json={'title': '手工标题'})
        self.assertEqual(response.status_code, 200, response.text)
        data = response.json()
        self.assertEqual(data['target'], 'library')
        self.assertEqual(data['film_id'], self.film_id)
        self.assertEqual(data['dvdid'], 'SHKD-916')
        self.assertTrue(data['nfo_path'].endswith('SHKD-916.nfo'))
        detail = self.detail()
        self.assertEqual(detail['progress']['metadata']['title'], '手工标题')
        self.assertEqual(detail['progress']['metadata']['plot'], '抓取简介')
        self.assertEqual(detail['metadata_override']['title'], '手工标题')
        values = self.nfo_values()
        self.assertEqual(values['title'], '手工标题')
        self.assertEqual(values['plot'], '抓取简介')
        self.assertEqual(values['originaltitle'], '日本語タイトル')
        self.assertEqual(values['originalplot'], '日本語の紹介')
        self.assertEqual(values['director'], '留存的导演')
        self.assertEqual(manual_copy.get('SHKD-916'), {
            'title': '手工标题', 'updated_at': manual_copy.get('SHKD-916')['updated_at'],
        })

    def test_indexed_library_plot_only_updates_plot_and_nfo(self):
        response = self.client.put(f'/api/tasks/{self.film_id}/copy', json={'plot': '手工简介'})
        self.assertEqual(response.status_code, 200, response.text)
        detail = self.detail()
        self.assertEqual((detail['progress']['metadata']['title'], detail['progress']['metadata']['plot']),
                         ('抓取标题', '手工简介'))
        values = self.nfo_values()
        self.assertEqual((values['title'], values['plot']), ('抓取标题', '手工简介'))
        self.assertEqual((values['originaltitle'], values['originalplot']),
                         ('日本語タイトル', '日本語の紹介'))
        self.assertEqual(manual_copy.get('SHKD-916').get('plot'), '手工简介')
        self.assertNotIn('title', manual_copy.get('SHKD-916'))

    def test_old_task_history_cleaned_still_saves_through_library_record(self):
        record = {
            'id': 'SHKD-916', 'status': 'succeeded', 'input_directory': str(self.video),
            'input_files': [str(self.video)], 'file_name': self.video.name, 'size_bytes': self.video.stat().st_size,
            'created_at': '2026-12-07T00:00:00+00:00', 'image_output': {'save_dir': str(self.media)},
            'file_organizer': {'organized_files': [str(self.video)], 'generated_files': [str(self.nfo)]},
            'log_tail': ['JAVSP_PROGRESS ' + json.dumps({
                'stage': 'metadata', 'dvdid': 'SHKD-916', 'title': '抓取标题', 'plot': '抓取简介',
            }, ensure_ascii=False)],
        }
        storage.save_tasks([record])
        storage.delete_task_record('SHKD-916')
        self.assertIsNone(storage.get_task_record('SHKD-916'))
        self.assertIsNotNone(task_store.catalog_detail('SHKD-916'))
        response = self.client.put('/api/tasks/SHKD-916/copy', json={'title': '旧任务后手工标题'})
        self.assertEqual(response.status_code, 200, response.text)
        self.assertEqual(response.json()['target'], 'library')
        self.assertEqual(task_store.catalog_detail('SHKD-916')['progress']['metadata']['title'], '旧任务后手工标题')
        self.assertEqual(self.nfo_values()['title'], '旧任务后手工标题')

    def test_live_task_copy_save_writes_nfo_and_reports_target(self):
        folder = self.folder / 'live'
        folder.mkdir()
        video = folder / 'TASK-001.mp4'
        video.write_bytes(b'video')
        nfo = folder / 'TASK-001.nfo'
        nfo.write_text('<movie><title>旧标题</title><plot>旧简介</plot>'
                       '<originaltitle>旧日文标题</originaltitle><originalplot>旧日文简介</originalplot></movie>',
                       encoding='utf-8')
        storage.save_tasks([{
            'id': 'live-task', 'status': 'succeeded', 'input_directory': str(video),
            'input_files': [str(video)], 'file_name': video.name, 'size_bytes': video.stat().st_size,
            'created_at': '2026-12-07T00:00:00+00:00', 'image_output': {'save_dir': str(folder)},
            'file_organizer': {'organized_files': [str(video)], 'generated_files': [str(nfo)]},
            'log_tail': ['JAVSP_PROGRESS ' + json.dumps({
                'stage': 'metadata', 'dvdid': 'TASK-001', 'title': '旧标题', 'plot': '旧简介',
            }, ensure_ascii=False)],
        }])
        response = self.client.put('/api/tasks/live-task/copy', json={'title': '任务手工标题'})
        self.assertEqual(response.status_code, 200, response.text)
        data = response.json()
        self.assertEqual(data['target'], 'task')
        self.assertEqual(data['nfo_path'], str(nfo))
        root = ET.parse(nfo).getroot()
        self.assertEqual(root.findtext('title'), '任务手工标题')
        self.assertEqual(root.findtext('plot'), '旧简介')
        self.assertEqual(root.findtext('originaltitle'), '旧日文标题')
        self.assertEqual(root.findtext('originalplot'), '旧日文简介')
        self.assertEqual(manual_copy.get('TASK-001').get('title'), '任务手工标题')

    def test_running_task_returns_actionable_error_instead_of_missing_task(self):
        storage.save_tasks([{
            'id': 'running-film', 'status': 'running', 'input_directory': str(self.video),
            'created_at': '2026-12-07T00:00:00+00:00',
        }])
        response = self.client.put('/api/tasks/running-film/copy', json={'title': '手工标题'})
        self.assertEqual(response.status_code, 400)
        self.assertIn('任务仍在运行', response.json()['detail'])
        self.assertNotIn('任务不存在', response.json()['detail'])

    def test_translation_failure_returns_real_reason_and_allows_untranslated_save(self):
        with patch.object(copy_translate, 'translate_values_with_engines',
                          return_value=(None, '标题：google: 请求超时；简介：mymemory: 服务不可用', '')):
            preview = self.client.post(f'/api/tasks/{self.film_id}/copy/fetch', json={'translate': True})
        self.assertEqual(preview.status_code, 200, preview.text)
        data = preview.json()
        self.assertIsNone(data['translated'])
        self.assertEqual(data['original']['title'], '日本語タイトル')
        self.assertIn('google', data['translation_error'])
        self.assertIn('mymemory', data['translation_error'])
        saved = self.client.put(f'/api/tasks/{self.film_id}/copy', json=data['original'])
        self.assertEqual(saved.status_code, 200, saved.text)
        self.assertEqual(task_store.catalog_detail(self.film_id)['progress']['metadata']['title'], '日本語タイトル')

    def test_translation_success_previews_chinese_with_default_engine_order(self):
        with patch.object(copy_translate, 'translate_values_with_engines',
                          return_value=({'title': '中文标题', 'plot': '中文简介'}, '', 'google / mymemory')) as translate:
            preview = self.client.post(f'/api/tasks/{self.film_id}/copy/fetch', json={'translate': True})
        self.assertEqual(preview.status_code, 200, preview.text)
        self.assertEqual(preview.json()['translated'], {'title': '中文标题', 'plot': '中文简介'})
        self.assertEqual(preview.json()['translation_error'], '')
        self.assertEqual(preview.json()['translation_engine'], 'google / mymemory')
        self.assertEqual(preview.json()['translation_engines'], ['google', 'mymemory'])
        self.assertEqual(translate.call_args.args[3], copy_translate.DEFAULT_ENGINES)

    def test_film_detail_uses_related_preset_engine_order(self):
        storage.save_preset({'id': 'ordered', 'name': '有序梯队', 'mode': 'form', 'form': {
            'translator': {'translation_engines': [{'name': 'mymemory'}, {'name': 'google'}],
                           'fields': {'title': True, 'plot': True}},
        }})
        ordered_id = 'indexed-ordered'
        task_store.catalog_discovery({
            'id': ordered_id, 'status': 'succeeded', 'input_directory': str(self.video),
            'preset_id': 'ordered', 'title': '抓取标题',
            'progress': {'metadata': {'dvdid': 'SHKD-916', 'title': '抓取标题', 'plot': '抓取简介'},
                         'output': {'save_dir': str(self.media)}},
        })
        with patch.object(copy_translate, 'translate_values_with_engines',
                          return_value=({'title': '中文标题'}, '', 'mymemory')) as translate:
            response = self.client.post(f'/api/tasks/{ordered_id}/copy/fetch', json={'translate': True})
        self.assertEqual(response.status_code, 200, response.text)
        self.assertEqual(translate.call_args.args[3], [{'name': 'mymemory'}, {'name': 'google'}])
        self.assertEqual(response.json()['translation_engines'], ['mymemory', 'google'])

    def test_library_existing_copy_reports_manual_fields_after_save(self):
        self.client.put(f'/api/tasks/{self.film_id}/copy', json={'plot': '手工简介'})
        preview = self.client.post(f'/api/tasks/{self.film_id}/copy/fetch', json={})
        existing = preview.json()['existing']
        self.assertTrue(existing['manual'])
        self.assertEqual((existing['title'], existing['plot']), ('抓取标题', '手工简介'))


if __name__ == '__main__':
    unittest.main()
