"""Offline regressions for actual cover filenames emitted by the scraper."""
import ast
import logging
import os
from pathlib import Path
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import Mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from PIL import Image
from javsp_web import tasks


class CoverProgressTests(unittest.TestCase):
    def test_landscape_crop_is_rotated_clockwise(self):
        tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        function = next(node for node in tree.body if isinstance(node, ast.FunctionDef) and node.name == 'process_poster')
        config = SimpleNamespace(summarizer=SimpleNamespace(cover=SimpleNamespace(
            crop=SimpleNamespace(on_id_pattern=[]), add_label=False)))
        namespace = dict(Movie=object, Image=Image, Cfg=lambda: config,
                         get_cropper=lambda _: SimpleNamespace(crop=lambda image: image.crop((0, 0, 2, 2))))
        exec(compile(ast.Module(body=[function], type_ignores=[]), 'poster-test', 'exec'), namespace)
        with tempfile.TemporaryDirectory() as temporary:
            source = Path(temporary) / 'fanart.png'
            target = Path(temporary) / 'poster.png'
            image = Image.new('RGB', (17, 10), 'black')
            image.putpixel((0, 0), (255, 0, 0))
            image.save(source)
            movie = SimpleNamespace(info=SimpleNamespace(uncensored=False, label='TEST-001'),
                                    data_src='normal', fanart_file=source, poster_file=target)
            namespace['process_poster'](movie)
            with Image.open(target) as poster:
                self.assertEqual(poster.size, (10, 17))
                self.assertEqual(poster.getpixel((9, 0)), (255, 0, 0))
            Image.new('RGB', (16, 10), 'black').save(source)
            namespace['process_poster'](movie)
            with Image.open(target) as poster:
                self.assertEqual(poster.size, (2, 2))

    def run_scraper(self, folder, extension, poster_error=False, move_files=False, preview_pics=None):
        from javsp.datatype import Movie
        (folder / 'TEST-001.mp4').write_bytes(b'video')
        info = SimpleNamespace(dvdid='TEST-001', cid=None, title='Test', actress=[], director=None,
                               producer=None, publisher=None, publish_date=None, big_covers=[],
                               covers=['https://example.test/cover'], preview_pics=[], cover=None)
        info.preview_pics = preview_pics or []
        movie = SimpleNamespace(files=[str(folder / 'TEST-001.mp4')], dvdid='TEST-001', cid=None,
                                data_src='normal', info=info, save_dir=str(folder),
                                fanart_file=str(folder / 'fanart.jpg'), poster_file=str(folder / 'poster.jpg'),
                                nfo_file=str(folder / 'movie.nfo'), new_paths=[], rename_files=Mock(),
                                prepare_organization=Mock(return_value=True), organization_preexisting=False,
                                organization_replaced=False)
        movie.basename='TEST-001';movie.part_numbers=[]
        movie.organization_paths=lambda:Movie.organization_paths(movie)
        movie.organization_conflicts=lambda dst:Movie.organization_conflicts(movie,dst)
        config = SimpleNamespace(translator=SimpleNamespace(engine=None),
                                 summarizer=SimpleNamespace(cover=SimpleNamespace(highres=False),
                                     extra_fanarts=SimpleNamespace(enabled=bool(preview_pics), scrap_interval=SimpleNamespace(total_seconds=lambda: 0)), move_files=move_files, existing_file_policy='never',
                                     path=SimpleNamespace(hard_link=False)),
                                 crawler=SimpleNamespace(selection={'normal': []}))
        events = []
        def download_cover(*args, **kwargs):
            path = Path(args[1]).with_suffix(extension)
            Image.new('RGB', (24, 36), 'blue').save(path)
            return info.covers[0], str(path)
        def process_poster(movie):
            self.assertFalse(any(stage == 'images' and event.get('status') == 'completed'
                                 for stage, event in events))
            if poster_error:
                raise OSError('poster write failed')
            with Image.open(movie.fanart_file) as image:
                image.save(movie.poster_file)
        namespace = dict(os=os, Cfg=lambda: config, logger=logging.getLogger('cover-test'),
                         tqdm=lambda *args, **kwargs: args[0] if args else Mock(),
                         progress_enabled=lambda: True,
                         progress_event=lambda stage, **kwargs: events.append((stage, kwargs)),
                         fallback_media_type_id=lambda: 'normal', parallel_crawler=lambda *args: [info],
                         info_summary=lambda *args: True, generate_names=lambda *args: None,
                         download_cover=download_cover, process_poster=process_poster, write_nfo=Mock())
        from javsp.web.base import download
        from javsp.image import valid_pic, get_pic_size
        namespace.update(download=download, valid_pic=valid_pic, get_pic_size=get_pic_size,
                         get_fmt_size=lambda *args: 'test', time=SimpleNamespace(sleep=lambda _: None,
                         strftime=lambda *args: '', gmtime=lambda *args: None))
        tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        function = next(node for node in tree.body if isinstance(node, ast.FunctionDef) and node.name == 'RunNormalMode')
        exec(compile(ast.Module(body=[function], type_ignores=[]), 'RunNormalMode', 'exec'), namespace)
        if poster_error:
            with self.assertRaises(RuntimeError):
                namespace['RunNormalMode']([movie])
        else:
            self.assertEqual(namespace['RunNormalMode']([movie]), [movie])
        return events

    def test_actual_paths_are_persisted_before_completion_with_or_without_move(self):
        import json
        for extension in ('.png', '.jpg', '.webp'):
            for move_files in (False, True):
                with self.subTest(extension=extension, move_files=move_files), tempfile.TemporaryDirectory() as temporary:
                    folder = Path(temporary)
                    events = self.run_scraper(folder, extension, move_files=move_files)
                    completed = next(i for i, (stage, event) in enumerate(events)
                                     if stage == 'images' and event.get('status') == 'completed')
                    output = [event for stage, event in events[:completed] if stage == 'output'][-1]
                    self.assertEqual(output['poster_file'], str(folder / ('poster' + extension)))
                    self.assertEqual(output['fanart_file'], str(folder / ('fanart' + extension)))
                    record = {}
                    for stage, event in events:
                        tasks._capture_task_artwork_event(record, 'JAVSP_PROGRESS ' + json.dumps(event | {'stage': stage}))
                    self.assertEqual(record['image_output'], output)
                    self.assertTrue(Path(output['poster_file']).is_file())

    def test_poster_failure_never_reports_completed_cover(self):
        with tempfile.TemporaryDirectory() as temporary:
            events = self.run_scraper(Path(temporary), '.png', poster_error=True)
        statuses = [event['status'] for stage, event in events if stage == 'images' and event.get('kind') == 'cover']
        self.assertEqual(statuses, ['downloading', 'failed'])

    def test_placeholder_samples_emit_failures_without_success_count(self):
        fixture = ROOT / 'tests/fixtures/dmm-now-printing.jpg'
        with tempfile.TemporaryDirectory() as temporary:
            events = self.run_scraper(Path(temporary), '.png', preview_pics=[str(fixture), str(fixture)])
            self.assertEqual(list(Path(temporary).glob('extrafanart/*')), [])
        images = [event for stage, event in events if stage == 'images' and event.get('kind') == 'fanart']
        self.assertEqual([event['current'] for event in images if event.get('status') == 'failed'], [1, 2])
        self.assertTrue(all(event.get('done') == 0 for event in images))


    def test_identical_stills_from_distinct_sources_publish_once(self):
        with tempfile.TemporaryDirectory() as temporary, tempfile.TemporaryDirectory() as sources:
            first, second = Path(sources) / 'first.jpg', Path(sources) / 'second.jpg'
            Image.new('RGB', (32, 48), 'blue').save(first)
            second.write_bytes(first.read_bytes())
            recompressed = Path(sources) / 'small.webp'
            distinct = Path(sources) / 'other.jpg'
            Image.new('RGB', (64, 96), 'blue').save(recompressed, quality=45)
            Image.new('RGB', (32, 48), 'red').save(distinct)
            folder = Path(temporary)
            self.run_scraper(folder, '.png', preview_pics=list(map(str, (first, second, recompressed, distinct))))
            self.assertEqual(len(list(folder.glob('extrafanart/*'))), 2)


if __name__ == '__main__':
    unittest.main()
