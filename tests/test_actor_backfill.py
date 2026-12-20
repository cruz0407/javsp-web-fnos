"""Safe actor backfill and partial-edit NFO preservation for existing records."""
from __future__ import annotations

import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch
from xml.etree import ElementTree as ET

from javsp_web import storage, task_store, tasks


def nfo_actors(path: Path) -> list[str]:
    root = ET.parse(path).getroot()  # noqa: S314
    return [str(node.findtext('name') or '').strip() for node in root.findall('actor')]


def nfo_fields(path: Path) -> dict[str, str]:
    root = ET.parse(path).getroot()  # noqa: S314
    return {tag: str(root.findtext(tag) or '') for tag in
            ('title', 'plot', 'originaltitle', 'originalplot', 'director', 'studio', 'premiered', 'set/name')}


class ActorBackfillTests(unittest.TestCase):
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

    def make_record(self, code='SMRA-006', *, actors=None, progress_actors=None, director='导演甲', plot='',
                    metadata_override=None):
        video = self.media / f'{code}.mp4'
        video.write_bytes(b'video')
        nfo = self.media / f'{code}.nfo'
        actor_xml = ''.join(f'  <actor><name>{name}</name></actor>\n' for name in (actors or []))
        plot_xml = f'  <plot>{plot}</plot>\n' if plot else ''
        nfo.write_text(
            '<?xml version="1.0" encoding="UTF-8"?>\n'
            '<movie>\n'
            '  <title>原始标题</title>\n'
            + plot_xml +
            '  <originaltitle>原始日文标题</originaltitle>\n'
            '  <originalplot>原始日文简介</originalplot>\n'
            f'  <director>{director}</director>\n'
            '  <studio>片商甲</studio>\n'
            f'  <premiered>2026-11-07</premiered>\n'
            '  <set><name>SMRA</name></set>\n'
            f'  <uniqueid type="num" default="true">{code}</uniqueid>\n'
            + actor_xml +
            '  <tag>保留标签</tag>\n'
            '</movie>', encoding='utf-8')
        task_id = 'task-' + code
        event = {'stage': 'metadata', 'dvdid': code, 'title': '原始标题',
                 'plot': plot or None, 'director': director, 'producer': '片商甲',
                 'publish_date': '2026-11-07', 'series': 'SMRA', 'genre': ['剧情']}
        record = {
            'id': task_id, 'task_type': 'scrape', 'status': 'succeeded',
            'created_at': '2026-12-10T00:00:00+00:00',
            'input_directory': str(video), 'input_files': [str(video)],
            'file_name': video.name, 'size_bytes': video.stat().st_size,
            'log_tail': ['JAVSP_PROGRESS ' + json.dumps(event, ensure_ascii=False)],
            'image_output': {'save_dir': str(self.media)},
            'file_organizer': {'organized_files': [str(video)], 'generated_files': [str(nfo)]},
        }
        if progress_actors:
            event['actress'] = list(progress_actors)
            record['log_tail'] = ['JAVSP_PROGRESS ' + json.dumps(event, ensure_ascii=False)]
        if metadata_override is not None:
            record['metadata_override'] = dict(metadata_override)
        return task_id, video, nfo, record

    def test_partial_title_edit_preserves_existing_nfo_actors_and_fields(self):
        task_id, _, nfo, record = self.make_record(actors=['Old Actor'], plot='原有简介')
        storage.save_tasks([record])
        result = tasks.update_task_metadata(task_id, {'title': '人工标题'}, True)
        self.assertEqual(result['metadata']['title'], '人工标题')
        self.assertEqual(nfo_actors(nfo), ['Old Actor'])
        fields = nfo_fields(nfo)
        self.assertEqual(fields['title'], '人工标题')
        self.assertEqual(fields['plot'], '原有简介')
        self.assertEqual(fields['director'], '导演甲')
        self.assertEqual(fields['studio'], '片商甲')
        self.assertEqual(fields['set/name'], 'SMRA')

    def test_partial_actor_backfill_updates_nfo_and_detail_without_rescrape(self):
        task_id, _, nfo, record = self.make_record(plot='原有简介')
        storage.save_tasks([record])
        self.assertNotIn('actress', tasks.get_task(task_id)['progress']['metadata'])
        result = tasks.update_task_metadata(task_id, {'actress': ['演员甲', '演员乙']}, True)
        self.assertEqual(result['metadata']['actress'], ['演员甲', '演员乙'])
        self.assertEqual(nfo_actors(nfo), ['演员甲', '演员乙'])
        detail = tasks.get_task(task_id)
        self.assertEqual(detail['progress']['metadata']['actress'], ['演员甲', '演员乙'])
        self.assertTrue(detail.get('metadata_override'))
        fields = nfo_fields(nfo)
        self.assertEqual(fields['title'], '原始标题')
        self.assertEqual(fields['plot'], '原有简介')

    def test_manual_title_and_plot_are_not_overwritten_by_actor_backfill(self):
        task_id, _, nfo, record = self.make_record(
            plot='抓取简介', metadata_override={'title': '人工标题', 'plot': '人工简介'})
        storage.save_tasks([record])
        tasks.update_task_metadata(task_id, {'actress': ['演员甲']}, True)
        fields = nfo_fields(nfo)
        self.assertEqual(fields['title'], '人工标题')
        self.assertEqual(fields['plot'], '人工简介')
        self.assertEqual(nfo_actors(nfo), ['演员甲'])
        detail = tasks.get_task(task_id)
        self.assertEqual(detail['progress']['metadata']['title'], '人工标题')
        self.assertEqual(detail['progress']['metadata']['plot'], '人工简介')

    def test_source_missing_record_stays_empty_when_only_title_is_edited(self):
        task_id, _, nfo, record = self.make_record(plot='')
        storage.save_tasks([record])
        tasks.update_task_metadata(task_id, {'title': '新标题'}, True)
        self.assertEqual(nfo_actors(nfo), [])
        self.assertNotIn('actress', tasks.get_task(task_id)['progress']['metadata'])

    def test_explicit_empty_actor_list_clears_nfo_actors(self):
        task_id, _, nfo, record = self.make_record(actors=['演员甲', '演员乙'])
        storage.save_tasks([record])
        tasks.update_task_metadata(task_id, {'actress': []}, True)
        self.assertEqual(nfo_actors(nfo), [])

    def test_library_only_old_record_can_be_backfilled_safely(self):
        task_id, _, nfo, record = self.make_record(plot='旧任务简介')
        film_id = 'indexed-old-1'
        item = {
            'id': film_id, 'task_type': 'scrape', 'status': 'succeeded',
            'input_directory': record['input_directory'], 'input_files': record['input_files'],
            'title': '原始标题', 'cover_count': 1, 'fanart_count': 1,
            'image_output': record['image_output'],
            'file_organizer': record['file_organizer'],
            'progress': {
                'metadata': {'dvdid': 'SMRA-006', 'title': '原始标题', 'plot': '旧任务简介',
                             'producer': '片商甲', 'publish_date': '2026-11-07'},
                'output': {'save_dir': str(self.media)},
            },
        }
        task_store.catalog_discovery(item)
        self.assertIsNone(storage.get_task_record(film_id))
        result = tasks.update_task_metadata(film_id, {'actress': ['演员甲']}, True)
        self.assertEqual(result['metadata']['actress'], ['演员甲'])
        self.assertEqual(nfo_actors(nfo), ['演员甲'])
        detail = task_store.catalog_detail(film_id)
        self.assertEqual(detail['progress']['metadata']['actress'], ['演员甲'])
        self.assertEqual(detail['progress']['metadata']['title'], '原始标题')
        self.assertEqual(detail['progress']['metadata']['plot'], '旧任务简介')
        self.assertEqual(nfo_fields(nfo)['title'], '原始标题')

    def test_old_detail_without_actor_key_fills_matching_nfo_actors(self):
        task_id, _, nfo, record = self.make_record(actors=['旧演员甲', '旧演员乙'], plot='旧简介')
        storage.save_tasks([record])
        detail = tasks.get_task(task_id)
        self.assertEqual(detail['progress']['metadata']['actress'], ['旧演员甲', '旧演员乙'])
        self.assertEqual(detail['progress']['metadata']['series'], 'SMRA')

    def test_nfo_actor_fallback_keeps_manual_actress_override(self):
        task_id, _, nfo, record = self.make_record(
            actors=['旧演员甲'], metadata_override={'actress': ['人工演员']})
        storage.save_tasks([record])
        detail = tasks.get_task(task_id)
        self.assertEqual(detail['progress']['metadata']['actress'], ['人工演员'])

    def test_nfo_actor_fallback_ignores_mismatched_uniqueid(self):
        task_id, _, nfo, record = self.make_record(actors=['旧演员甲'])
        text = nfo.read_text(encoding='utf-8').replace('>SMRA-006<', '>OTHER-001<')
        nfo.write_text(text, encoding='utf-8')
        storage.save_tasks([record])
        self.assertNotIn('actress', tasks.get_task(task_id)['progress']['metadata'])

    def test_clear_title_still_removes_title_tag(self):
        task_id, _, nfo, record = self.make_record(actors=['演员甲'])
        storage.save_tasks([record])
        tasks.update_task_metadata(task_id, {'title': ''}, True)
        root = ET.parse(nfo).getroot()  # noqa: S314
        self.assertIsNone(root.find('title'))
        self.assertEqual(nfo_actors(nfo), ['演员甲'])


if __name__ == '__main__':
    unittest.main()
