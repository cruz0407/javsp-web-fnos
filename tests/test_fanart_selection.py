"""Real SNOS-017-style fanart source selection and retry regressions."""
from __future__ import annotations

import ast
import json
import os
import shutil
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock, patch

from PIL import Image, ImageDraw

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
sys.path.insert(0, str(ROOT / 'vendor' / 'JavSP'))

from javsp import fanart_select
from javsp.organization import OrganizationTransaction
from javsp_web import tasks

SNOS_DMM = 'https://pics.dmm.co.jp/digital/video/snos00017/snos00017pl.jpg'
SNOS_JAVDB = 'https://c0.jdbstatic.com/covers/yx/yxd6zX.jpg'


def scene(size):
    image = Image.new('RGB', size, '#223344')
    draw = ImageDraw.Draw(image)
    width, height = size
    draw.rectangle((0, 0, width // 2, height // 2), fill='#d94f4f')
    draw.ellipse((width * .55, height * .1, width * .9, height * .55), fill='#4fd9a0')
    draw.polygon([(0, height), (width * .4, height * .45), (width, height)], fill='#31527a')
    return image


class FanartSelectionTests(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.folder = self.root / 'SNOS-017'
        self.folder.mkdir()
        self.pl = self.folder / 'pl.jpg'
        self.javdb = self.folder / 'javdb.jpg'
        scene((800, 538)).save(self.pl, quality=91)
        scene((800, 438)).save(self.javdb, quality=91)
        self.files = {SNOS_DMM: self.pl, SNOS_JAVDB: self.javdb}

    def download_cover(self):
        tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        functions = [node for node in tree.body if isinstance(node, ast.FunctionDef)
                     and node.name in {'download_cover', 'get_pic_path'}]
        config = SimpleNamespace(network=SimpleNamespace(retry=1),
                                 summarizer=SimpleNamespace(cover=SimpleNamespace(google_search_fallback=False)))
        namespace = dict(os=os, requests=__import__('requests'), Image=Image,
                         logger=__import__('logging').getLogger('fanart-select-test'), Cfg=lambda: config)
        exec(compile(ast.Module(body=functions, type_ignores=[]), 'fanart-select', 'exec'), namespace)
        calls = []

        def download(url, target, **kwargs):
            calls.append(url)
            if url not in self.files:
                raise ValueError('not a fixture')
            shutil.copyfile(self.files[url], target)

        namespace['download'] = download
        return namespace, calls

    def test_primary_cover_preserves_source_order(self):
        namespace, calls = self.download_cover()
        target = self.folder / 'fanart.jpg'
        with OrganizationTransaction(self.folder, 'always') as transaction:
            result = namespace['download_cover']([SNOS_JAVDB], str(target), [SNOS_DMM], transaction=transaction)
            transaction.commit()
        self.assertEqual(result[0], SNOS_JAVDB)
        self.assertEqual(result[1], str(self.folder / 'fanart.jpg'))
        with Image.open(target) as image:
            self.assertEqual(image.size, (800, 438))
        self.assertEqual(calls, [SNOS_JAVDB, SNOS_DMM], 'all bounded candidates are measured')

    def test_800x438_is_accepted_without_a_standard_ratio(self):
        namespace, _ = self.download_cover()
        target = self.folder / 'only.jpg'
        with OrganizationTransaction(self.folder, 'always') as transaction:
            result = namespace['download_cover']([SNOS_JAVDB], str(target), [], transaction=transaction)
            transaction.commit()
        self.assertEqual(result[0], SNOS_JAVDB)
        with Image.open(target) as image:
            self.assertEqual(image.size, (800, 438))
        described = fanart_select.describe(SNOS_JAVDB, target)
        self.assertTrue(described['standard'])
        self.assertFalse(described['nonstandard'])
        self.assertEqual(described['reason'], '')
        self.assertEqual(described['kind'], 'javdb')

    def test_probe_keeps_every_usable_landscape_and_never_upscales(self):
        pl = fanart_select.probe(SNOS_DMM, self.pl)
        javdb = fanart_select.probe(SNOS_JAVDB, self.javdb)
        self.assertTrue(pl['standard'])
        self.assertFalse(pl['insufficient'])
        self.assertTrue(javdb['standard'])
        self.assertFalse(javdb['nonstandard'])
        self.assertEqual(fanart_select.choose([javdb, pl])['url'], SNOS_JAVDB)
        self.assertEqual(fanart_select.choose([pl, javdb])['url'], SNOS_DMM)

    def test_geometry_is_driven_by_real_pixels_not_an_aspect_ratio(self):
        fixtures = {
            'primary_800x438': ((800, 438), True, True, False),
            'standard_800x538': ((800, 538), True, True, False),
            'wide_16x9': ((800, 450), True, True, False),
            'four_three': ((640, 480), True, True, False),
            'portrait': ((400, 600), False, False, True),
            'low_res': ((320, 180), False, False, True),
        }
        values = []
        for name, (size, standard, preferred, nonstandard) in fixtures.items():
            path = self.folder / f'{name}.jpg'
            scene(size).save(path)
            value = fanart_select.probe(f'https://example.test/{name}.jpg', path)
            values.append(value)
            with self.subTest(name=name):
                self.assertEqual(value['standard'], standard)
                self.assertEqual(value['preferred'], preferred)
                self.assertEqual(value['nonstandard'], nonstandard)
        self.assertTrue(next(item for item in values if item['url'].endswith('/low_res.jpg'))['insufficient'])
        self.assertFalse(next(item for item in values if item['url'].endswith('/primary_800x438.jpg'))['insufficient'])
        chosen = fanart_select.choose([value for value in values if 'portrait' not in value['url']])
        self.assertEqual(chosen['url'], 'https://example.test/primary_800x438.jpg')
        self.assertAlmostEqual(chosen['ratio'], 1.8265, places=2)
        fallback = fanart_select.choose([next(item for item in values if item['url'].endswith('/portrait.jpg'))])
        self.assertEqual(fallback['url'], 'https://example.test/portrait.jpg')
        self.assertFalse(fallback['standard'])
        self.assertIn('不是横版', fallback['reason'])

    def test_source_order_beats_area_and_previous_source_rank(self):
        larger = self.folder / 'larger.jpg'
        scene((1000, 667)).save(larger)
        probe = fanart_select.probe('https://example.test/larger.jpg', larger, order=1)
        package = fanart_select.probe(SNOS_DMM, self.pl, order=0)
        self.assertEqual(fanart_select.choose([probe, package])['url'], SNOS_DMM)
        self.assertEqual(fanart_select.choose([fanart_select.probe(SNOS_JAVDB, self.javdb, order=0), package])['url'],
                         SNOS_JAVDB)

    def test_retry_keeps_a_valid_800x438_primary_cover(self):
        fanart = self.folder / 'fanart.jpg'
        shutil.copyfile(self.javdb, fanart)
        poster = self.folder / 'poster.jpg'
        Image.new('RGB', (378, 438), 'blue').save(poster)
        source = fanart_select.describe(SNOS_JAVDB, fanart)
        self.assertTrue(source['standard'])
        task = {'id': 'snos017-retry', 'status': 'succeeded', 'log_tail': [],
                'input_directory': str(self.folder / 'SNOS-017.mp4'), 'config_path': '',
                'image_sources': {'cover_urls': [SNOS_JAVDB, SNOS_DMM], 'preview_pics': [],
                                  'fanart_source': source}}
        progress = {'image_sources': {'cover_urls': [SNOS_JAVDB, SNOS_DMM], 'preview_pics': [],
                                      'fanart_source': source},
                    'output': {'save_dir': str(self.folder), 'fanart_file': str(fanart),
                               'poster_file': str(poster)}}
        with patch.object(tasks, '_download_retry_image', side_effect=AssertionError('valid primary must not be replaced')):
            tasks._retry_task_images(task, progress)
        with Image.open(fanart) as image:
            self.assertEqual(image.size, (800, 438))

    def test_retry_replaces_a_non_primary_800x538_with_the_primary_800x438(self):
        fanart = self.folder / 'fanart.jpg'
        shutil.copyfile(self.pl, fanart)
        poster = self.folder / 'poster.jpg'
        Image.new('RGB', (378, 538), 'blue').save(poster)
        source = fanart_select.describe(SNOS_DMM, fanart)
        self.assertTrue(source['standard'])
        task = {'id': 'snos017-primary', 'status': 'succeeded', 'log_tail': [],
                'input_directory': str(self.folder / 'SNOS-017.mp4'), 'config_path': '',
                'image_sources': {'cover_urls': [SNOS_JAVDB, SNOS_DMM], 'preview_pics': [],
                                  'fanart_source': source}}
        progress = {'image_sources': {'cover_urls': [SNOS_JAVDB, SNOS_DMM], 'preview_pics': [],
                                      'fanart_source': source},
                    'output': {'save_dir': str(self.folder), 'fanart_file': str(fanart),
                               'poster_file': str(poster)}}

        def download(url, target, **kwargs):
            shutil.copyfile(self.files[url], target)
            return True

        with patch.object(tasks, '_download_retry_image', side_effect=download), \
                patch.object(tasks, '_persist'), \
                patch.object(tasks, '_remember_media_after_success'), \
                patch.object(tasks, '_notify_fnos_after_scrape'):
            tasks._retry_task_images(task, progress)
        with Image.open(fanart) as image:
            self.assertEqual(image.size, (800, 438))
        with Image.open(poster) as image:
            self.assertEqual(image.size, (378, 538))
            self.assertEqual(image.getpixel((0, 0)), (0, 0, 0))
        stored = task['image_sources']['fanart_source']
        self.assertEqual((stored['url'], stored['width'], stored['height']), (SNOS_JAVDB, 800, 438))

    def test_retry_improves_a_low_resolution_cover_but_never_overwrites_a_manual_poster(self):
        fanart = self.folder / 'fanart.jpg'
        scene((320, 180)).save(fanart)
        poster = self.folder / 'poster.jpg'
        Image.new('RGB', (378, 438), 'blue').save(poster)
        poster_bytes = poster.read_bytes()
        (self.folder / '.javsp-manual-cover.json').write_text('{}', encoding='utf-8')
        source = fanart_select.describe(SNOS_DMM, fanart)
        self.assertTrue(source['insufficient'])
        task = {'id': 'snos017-manual', 'status': 'succeeded', 'log_tail': [],
                'input_directory': str(self.folder / 'SNOS-017.mp4'), 'config_path': '',
                'image_sources': {'cover_urls': [SNOS_JAVDB, SNOS_DMM], 'preview_pics': [],
                                  'fanart_source': source}}
        progress = {'image_sources': {'cover_urls': [SNOS_JAVDB, SNOS_DMM], 'preview_pics': [],
                                      'fanart_source': source},
                    'output': {'save_dir': str(self.folder), 'fanart_file': str(fanart),
                               'poster_file': str(poster)}}

        def download(url, target, **kwargs):
            shutil.copyfile(self.files[url], target)
            return True

        with patch.object(tasks, '_download_retry_image', side_effect=download), \
                patch.object(tasks, '_persist'), \
                patch.object(tasks, '_remember_media_after_success'), \
                patch.object(tasks, '_notify_fnos_after_scrape'):
            tasks._retry_task_images(task, progress)
        with Image.open(fanart) as image:
            self.assertEqual(image.size, (800, 438))
        self.assertEqual(poster.read_bytes(), poster_bytes, 'manual poster must keep its bytes')
        self.assertTrue((self.folder / '.javsp-manual-cover.json').is_file())

    def test_retry_publishes_package_image_and_records_source(self):
        fanart = self.folder / 'fanart.jpg'
        poster = self.folder / 'poster.jpg'
        task = {'id': 'snos017', 'status': 'succeeded', 'log_tail': [],
                'input_directory': str(self.folder / 'SNOS-017.mp4'), 'config_path': ''}
        progress = {
            'image_sources': {'cover_urls': [SNOS_JAVDB, SNOS_DMM], 'preview_pics': []},
            'output': {'save_dir': str(self.folder), 'fanart_file': str(fanart), 'poster_file': str(poster)},
        }
        writes = []

        def download(url, target, **kwargs):
            writes.append(url)
            shutil.copyfile(self.files[url], target)
            return True

        with patch.object(tasks, '_download_retry_image', side_effect=download), \
                patch.object(tasks, '_persist'), \
                patch.object(tasks, '_remember_media_after_success'), \
                patch.object(tasks, '_notify_fnos_after_scrape'):
            tasks._retry_task_images(task, progress)
        with Image.open(fanart) as image:
            self.assertEqual(image.size, (800, 438))
        with Image.open(poster) as image:
            self.assertEqual(image.size, (378, 538))
        stored = task['image_sources']['fanart_source']
        self.assertEqual((stored['url'], stored['width'], stored['height']), (SNOS_JAVDB, 800, 438))
        self.assertEqual(len(stored['sha12']), 12)
        self.assertFalse(stored['insufficient'])
        self.assertIn(SNOS_JAVDB, writes)
        self.assertFalse(any(path.name.endswith('.part') for path in self.folder.iterdir()))


if __name__ == '__main__':
    unittest.main()
