"""Offline SakuraMedia-style image fallback regressions."""
import io
import sys
import unittest
from pathlib import Path
from unittest.mock import patch

import requests
from PIL import Image

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))


class SakuraArtworkTests(unittest.TestCase):
    def test_identifier_equality_is_not_a_substring_and_preserves_digits(self):
        from javsp.sakura_artwork import same_movie_number

        for expected, actual in [('abc-001', 'ＡＢＣ＿００１'), ('FC2-123456', 'fc2 ppv 123456')]:
            with self.subTest(expected=expected, actual=actual):
                self.assertTrue(same_movie_number(expected, actual))
        for actual in ('ABC-0010', 'XXABC-001', 'ABC-01', 'ABC-001-A', 'ABC/001', '', None):
            with self.subTest(actual=actual):
                self.assertFalse(same_movie_number('ABC-001', actual))

    def test_exact_search_then_detail_with_lazy_cover_and_still_priority(self):
        from javsp.sakura_artwork import SakuraArtwork

        calls = []
        cdn = 'https://jp.netcdn.space/'
        results = [{'movieFanHao': 'ABC-0010', 'movieId': 'unrelated'},
                   {'movieFanHao': 'ABC_001', 'movieId': 'bad-detail'},
                   {'movieFanHao': 'ABC-001', 'movieId': 'first'},
                   {'movieFanHao': 'ABC-001', 'movieId': 'second'}]
        details = {'bad-detail': {'movieFanHao': 'ABC-002', 'posterLarge': cdn + 'incorrect.jpg'},
                   'first': {'movieFanHao': 'abc001', 'posterLarge': cdn + 'cover.jpg',
                             'sampleLarge': [cdn + 'still.jpg', 'http://localhost/still.jpg']},
                   'second': {'movieFanHao': 'ABC-001', 'posterLarge': cdn + 'cover-alt.jpg',
                              'sampleLarge': [cdn + 'still.jpg', cdn + 'still-alt.jpg']}}

        def fetch(endpoint, query):
            calls.append((endpoint, query))
            return results if endpoint == 'search' else details[query['code']]

        artwork = SakuraArtwork('ABC-001', fetch=fetch)
        covers = artwork.urls('cover')
        self.assertEqual(calls, [])
        self.assertEqual(next(covers), cdn + 'cover.jpg')
        self.assertEqual([query.get('code') for _, query in calls], [None, 'bad-detail', 'first'])
        self.assertEqual(list(artwork.urls('stills')), [cdn + 'still.jpg', cdn + 'still-alt.jpg'])
        self.assertEqual(list(covers), [cdn + 'cover-alt.jpg'])
        self.assertEqual([query.get('code') for _, query in calls], [None, 'bad-detail', 'first', 'second'])

    def test_http_uses_the_public_search_and_detail_request_shapes(self):
        import json
        from javsp.sakura_artwork import SakuraArtwork

        def response(data):
            result = requests.Response()
            result.status_code = 200
            result._content = data
            result._content_consumed = True
            return result

        search = [{'movieId': 'detail', 'movieFanHao': 'ABC-001'}]
        detail = {'movieFanHao': 'ABC-001', 'posterLarge': 'https://jp.netcdn.space/cover.jpg'}
        with patch('requests.get', return_value=response(b'<meta name="csrf-token" content="anonymous-fixture">')) as get, \
                patch('requests.post', side_effect=[response(json.dumps({'code': 200, 'data': data}).encode())
                                                  for data in (search, detail)]) as post:
            self.assertEqual(list(SakuraArtwork('ABC-001').urls('cover')), [detail['posterLarge']])
        self.assertEqual(get.call_args.args, ('https://avmoo.shop/',))
        self.assertEqual([(call.args[0].rsplit('/', 1)[1], call.kwargs['json']) for call in post.call_args_list],
                         [('search', [{'search': 'ABC-001', 'lang': 'cn'}, 60, 1]), ('getMovie', ['detail', 'cn'])])
        self.assertTrue(all(call.kwargs['headers']['X-CSRF-Token'] == 'anonymous-fixture' for call in post.call_args_list))

    def test_image_validation_rejects_challenges_invalid_pixels_and_tiny_images(self):
        from tempfile import TemporaryDirectory
        from javsp.web import base

        with TemporaryDirectory() as directory:
            target = Path(directory) / 'artwork.png'
            pixels = io.BytesIO()
            Image.new('RGB', (32, 48), 'blue').save(pixels, format='PNG')
            tiny = io.BytesIO()
            Image.new('RGB', (1, 1), 'blue').save(tiny, format='PNG')
            for kind, content in [('text/html', pixels.getvalue()), ('image/png', tiny.getvalue()),
                                  ('image/png', b'<html>verify</html>'), ('image/png', pixels.getvalue()[:32]),
                                  ('image/jpeg', (ROOT / 'tests/fixtures/dmm-now-printing.jpg').read_bytes())]:
                with self.subTest(kind=kind, size=len(content)):
                    response = requests.Response()
                    response.status_code = 200
                    response.headers['Content-Type'] = kind
                    response.raw = io.BytesIO(content)
                    with patch.object(base.requests, 'get', return_value=response), self.assertRaises((OSError, ValueError)):
                        base.download('https://jp.netcdn.space/artwork.png', target)
                    self.assertFalse(target.exists())

    def test_core_cover_tries_primary_then_fallback_and_keeps_existing_file(self):
        import ast
        import logging
        import os
        from tempfile import TemporaryDirectory
        from types import SimpleNamespace as NS
        from javsp.organization import OrganizationTransaction
        from javsp.web import base

        tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        functions = [node for node in tree.body if isinstance(node, ast.FunctionDef)
                     and node.name in {'download_cover', 'get_pic_path'}]
        config = NS(network=NS(retry=1), summarizer=NS(cover=NS(google_search_fallback=False)))
        namespace = dict(os=os, requests=requests, Image=Image, download=base.download,
                         logger=logging.getLogger('sakura-cover-test'), Cfg=lambda: config)
        exec(compile(ast.Module(body=functions, type_ignores=[]), 'sakura-cover-fixture', 'exec'), namespace)
        with TemporaryDirectory() as directory:
            root = Path(directory)
            png = root / 'source.png'
            Image.new('RGB', (32, 48), 'green').save(png)
            calls = []

            def download(url, target, **kwargs):
                calls.append(url)
                if url != 'https://jp.netcdn.space/correct.png':
                    raise ValueError('not a valid image')
                return base.download(str(png), target, **kwargs)

            namespace['download'] = download
            primary = ['https://primary.test/cover.jpg']
            highres = ['https://primary.test/highres.jpg']
            fallback = ['https://jp.netcdn.space/incorrect.jpg', 'https://jp.netcdn.space/correct.png']
            cover = root / 'fanart.jpg'
            with OrganizationTransaction(root, 'always') as transaction:
                result = namespace['download_cover'](primary, str(cover), highres, transaction=transaction, fallback=iter(fallback))
                transaction.commit()
            self.assertEqual(calls, primary + highres + fallback)
            self.assertEqual(result, (fallback[-1], str(root / 'fanart.png')))
            calls.clear()
            with OrganizationTransaction(root, 'always') as transaction:
                self.assertEqual(namespace['download_cover'](primary, result[1], highres,
                                                              transaction=transaction, fallback=iter(fallback)), (None, result[1]))
            self.assertEqual(calls, [])

    def test_retry_fills_only_missing_images_and_keeps_live_paths_and_history(self):
        from tempfile import TemporaryDirectory
        from javsp.sakura_artwork import SakuraArtwork
        from javsp_web import tasks

        with TemporaryDirectory() as directory:
            folder = Path(directory)
            gallery = folder / 'extrafanart'
            gallery.mkdir()
            existing = gallery / '0.png'
            Image.new('RGB', (32, 48), 'blue').save(existing)
            fanart, poster = folder / 'fanart.jpg', folder / 'poster.jpg'
            config = folder / 'task.yml'
            config.write_text('{}', encoding='utf-8')
            cover = 'https://primary.test/cover.jpg'
            original_stills = ['https://primary.test/0.jpg', 'https://primary.test/1.jpg', 'https://primary.test/2.jpg']
            cdn = 'https://jp.netcdn.space/'
            artwork = SakuraArtwork('ABC-001', fetch=lambda ep, _:
                [{'movieId': 'a', 'movieFanHao': 'ABC-001'}] if ep == 'search' else {
                    'movieFanHao': 'ABC_001', 'posterLarge': cdn + 'bad.jpg', 'posterSmall': cdn + 'cover.jpg',
                    'sampleLarge': [cdn + 'bad-still.jpg', cdn + 'still.jpg'],
                })
            task = {'id': 'sakura-artwork', 'input_directory': directory, 'config_path': str(config),
                    'image_retry_running': True}
            progress = {'metadata': {'dvdid': 'ABC-001'},
                        'image_sources': {'cover_urls': [cover], 'preview_pics': original_stills},
                        'output': {'fanart_file': str(fanart), 'poster_file': str(poster), 'save_dir': directory}}
            sent = []
            colors = {cdn + 'cover.jpg': 'green', cdn + 'still.jpg': 'yellow', original_stills[2]: 'red'}

            def serve(url, **kwargs):
                sent.append(url)
                if url == original_stills[1]:
                    self.assertTrue(fanart.is_file() and poster.is_file())
                if url == cdn + 'bad-still.jpg':
                    self.assertTrue((gallery / '2.png').is_file())
                data = io.BytesIO()
                if url in colors:
                    Image.new('RGB', (32, 48), colors[url]).save(data, format='JPEG')
                    data.seek(0)
                else:
                    data.write(b'not an image')
                    data.seek(0)
                response = requests.Response()
                response.status_code = 200
                response.url = url
                response.headers['Content-Type'] = 'image/jpeg' if url in colors else 'text/html'
                response.raw = data
                return response

            published = []

            def record(item):
                published.extend(path for paths in item.get('live_artwork', {}).values() for path in paths)

            with patch.dict(tasks._logs), patch.object(tasks, 'SakuraArtwork', return_value=artwork), \
                    patch.object(tasks, '_is_public_image_url', return_value=True), \
                    patch.object(tasks.requests, 'get', side_effect=serve), patch.object(tasks, '_persist', side_effect=record):
                tasks._retry_task_images(task, progress)
                self.assertEqual(sent, [cover, cdn + 'bad.jpg', cdn + 'cover.jpg', original_stills[1],
                                        original_stills[2], cdn + 'bad-still.jpg', cdn + 'still.jpg'])
                self.assertEqual(task['image_sources']['preview_pics'], [original_stills[0], cdn + 'still.jpg', original_stills[2]])
                self.assertEqual(set(published), {str(poster), str(existing), str(gallery / '1.png'), str(gallery / '2.png')})
                self.assertEqual(tasks._task_progress(task, [])['images']['fanart_done'], 3)
                sent.clear()
                tasks._retry_task_images(task, {**progress, 'image_sources': task['image_sources']})
                self.assertEqual(sent, [])


if __name__ == '__main__':
    unittest.main()
