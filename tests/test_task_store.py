import copy
from collections import deque
from contextlib import closing
import concurrent.futures
import json
import os
import sqlite3
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import Mock, patch

import requests

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp_web import storage, tasks, task_store, artwork


class TaskStoreTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.folder = Path(self.temp.name)
        old = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(old):
                self.enterContext(patch.object(storage, name, self.folder / value.relative_to(old)))
        self.enterContext(patch.object(tasks, 'DATA_DIR', self.folder))
        self.enterContext(patch.object(tasks, '_TASK_COVERS_DIR', self.folder / 'task-covers'))
        self.enterContext(patch.object(tasks, '_logs', {}))
        self.enterContext(patch.object(artwork, 'DATA_DIR', self.folder))

    def item(self, task_id='one', status='succeeded', **kw):
        return dict(id=task_id, created_at='2026-09-23T12:00:00+00:00', status=status,
                    input_directory=str(self.folder / (task_id + '.mp4')), file_name=task_id,
                    size_bytes=1024**3, log_tail=['JAVSP_PROGRESS ' + json.dumps({'stage': 'metadata', 'title': task_id, 'dvdid': 'ABC-123'})], **kw)

    def test_workspace_status_counts_are_global_despite_pagination_and_filter(self):
        task_store.upsert_many([self.item('queue','queued'),self.item('work','running'),self.item('bad','failed'),
                                self.item('stopped','cancelled'),self.item('done','succeeded')])
        result=task_store.page(limit=1,status='failed')
        self.assertEqual(result['metrics']['executing'],1)
        self.assertEqual(result['metrics']['queued'],1)
        self.assertEqual(result['metrics']['failed'],1)
        self.assertEqual(result['metrics']['cancelled'],1)
        self.assertEqual(result['metrics']['succeeded'],1)
        self.assertEqual(result['metrics']['running'],2)
        self.assertEqual(result['metrics']['total'],5)

    def test_copy_task_summaries_keep_or_recover_the_film_title(self):
        stored = self.item('copy-stored', status='failed', task_type='copy',
                           title='旧影片标题', name='补简介：DEMO-001.mp4')
        stored['log_tail'] = []
        linked = self.item('copy-linked', status='failed', task_type='copy',
                           title='', name='补简介：DEMO-002.mp4', library_id='film-linked')
        linked['log_tail'] = []
        task_store.upsert_many([stored, linked])
        # Mimic summaries written before #201: title vanished from summary only.
        with task_store.connection() as db:
            db.execute("UPDATE tasks SET summary=json_set(summary,'$.title','') "
                       "WHERE id IN ('copy-stored','copy-linked')")
            db.execute("INSERT OR REPLACE INTO library_films(id,summary,payload) VALUES(?,?,?)",
                       ('film-linked',
                        json.dumps({'title': '关联影片标题'}, ensure_ascii=False),
                        json.dumps({'id': 'film-linked', 'title': '',
                                    'input_directory': str(self.folder / 'media')},
                                   ensure_ascii=False)))
        page = {item['id']: item for item in task_store.page(limit=12, view='all')['items']}
        self.assertEqual(page['copy-stored']['title'], '旧影片标题')
        self.assertEqual(page['copy-linked']['title'], '关联影片标题')
        summaries = {item['id']: item for item in task_store.summaries() if item['id'] in page}
        self.assertEqual(summaries['copy-stored']['title'], '旧影片标题')
        self.assertEqual(summaries['copy-linked']['title'], '关联影片标题')
        self.assertEqual(tasks.get_task('copy-stored')['title'], '旧影片标题')
        self.assertEqual(tasks.get_task('copy-linked')['title'], '关联影片标题')

    def client(self):
        from fastapi.testclient import TestClient
        with patch('threading.Thread.start'):
            from javsp_web import server
        self.server = server
        self.enterContext(patch.dict(server.app.dependency_overrides, {server.current_user: lambda: {'username': 'test', 'role': 'admin'}}))
        client = TestClient(server.app)
        self.addCleanup(client.close)
        return client

    def test_detail_reads_durable_artwork_snapshots_before_scan_finishes(self):
        from PIL import Image

        record = self.item(status='running')
        tasks._persist(record)
        client = self.client()
        url = '/api/tasks/one'
        final_cover = self.folder / 'cover.png'
        final_poster = self.folder / 'poster.png'
        Image.new('RGB', (20, 20), 'red').save(final_poster)
        output = dict(stage='output', save_dir=str(self.folder), fanart_file=str(final_cover),
                      poster_file=str(final_poster), live_images=True)
        tasks._capture_task_artwork_event(record, 'JAVSP_PROGRESS ' + json.dumps(output))
        tasks._persist(record)
        self.assertEqual(client.get(url).json()['cover_count'], 0)
        # The library/detail route keeps the poster already on disk while the
        # task runs; only the workbench stays strict.
        self.assertEqual(client.get(url + '/cover/0?scope=task').status_code, 404)
        self.assertEqual(client.get(url + '/cover/0').content, final_poster.read_bytes())
        stills = self.folder / 'extrafanart'
        stills.mkdir()
        Image.new('RGB', (20, 20), 'green').save(stills / '0.png')
        self.assertEqual(client.get(url + '/fanart/0').status_code, 404)

        def publish(kind, name, color):
            path = (self.folder if kind == 'cover' else stills) / name
            Image.new('RGB', (20, 20), color).save(path)
            line = 'JAVSP_PROGRESS ' + json.dumps(dict(stage='images', status='completed', kind=kind, path=str(path)))
            self.assertTrue(tasks._capture_task_artwork_event(record, line))
            tasks._persist(record)
            return path.read_bytes()

        cover = publish('cover', 'poster.png', 'blue')
        early = client.get(url)
        self.assertEqual(early.headers['Cache-Control'], 'no-store')
        self.assertEqual((early.json()['cover_count'], early.json()['fanart_count']), (1, 0))
        self.assertEqual(client.get(url + '/cover/0').content, cover)

        first = publish('fanart', '0.png', 'green')
        between = client.get(url).json()
        self.assertEqual((between['cover_count'], between['fanart_count']), (1, 1))
        self.assertNotEqual(between['updated_at'], early.json()['updated_at'])
        self.assertEqual(client.get(url + '/fanart/0').content, first)
        self.assertEqual(client.get(url + '/fanart/1').status_code, 404)

        last = publish('fanart', '2.png', 'purple')
        self.assertEqual(client.get(url).json()['fanart_count'], 2)
        self.assertEqual(client.get(url + '/fanart/1').content, last)

        tasks._capture_task_artwork_event(record, 'JAVSP_PROGRESS {"stage":"movie","status":"completed"}')
        record['status'] = 'succeeded'
        tasks._persist(record)
        self.assertEqual(client.get(url + '/cover/0').content, final_poster.read_bytes())
        self.assertEqual(client.get(url + '/fanart/0').content, first)
        self.assertEqual(client.get(url + '/fanart/1').content, last)

    def test_running_task_poster_scope_keeps_workbench_strict_and_library_has_fallback(self):
        from PIL import Image

        poster = self.folder / 'poster.jpg'
        fanart = self.folder / 'fanart.jpg'
        still = self.folder / 'extrafanart' / '0.jpg'
        still.parent.mkdir()
        Image.new('RGB', (420, 600), 'blue').save(poster)
        Image.new('RGB', (640, 360), 'green').save(fanart)
        Image.new('RGB', (1200, 675), 'red').save(still)
        poster.unlink()
        record = self.item(status='running', image_output={
            'save_dir': str(self.folder), 'poster_file': str(poster), 'fanart_file': str(fanart)},
            live_artwork={'cover': [str(fanart)], 'fanart': [str(still)]})
        record['log_tail'].append('JAVSP_PROGRESS ' + json.dumps(dict(
            stage='images', kind='cover', status='completed', done=1, total=1, path=str(fanart))))
        storage.upsert_task(record)
        client = self.client()
        url = '/api/tasks/one'
        movie = {'id': 'media-example', 'progress': {'output': {'save_dir': str(self.folder)},
                                                     'metadata': {'dvdid': 'ABC-123'}}}

        self.assertEqual(client.get(url).json()['cover_count'], 0)
        self.assertIsNone(tasks.get_cover_path('one', 0))
        self.assertIsNone(tasks.get_cover_path('one', 0, include_existing=True))
        # The workbench slot never borrows the downloaded fanart nor the media server.
        with patch.object(self.server, 'catalog_movies', side_effect=AssertionError('no library lookup')), \
                patch.object(self.server, 'catalog_image', side_effect=AssertionError('no media fallback')):
            self.assertEqual(client.get(url + '/cover/0?scope=task').status_code, 404)
        media_cover = Mock(content=b'MEDIA-COVER', headers={'Content-Type': 'image/jpeg'})
        with patch.object(self.server, 'catalog_movies', return_value=([movie], [])), \
                patch.object(self.server, 'catalog_image', return_value=media_cover):
            response = client.get(url + '/cover/0')
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.content, media_cover.content)

        Image.new('RGB', (420, 600), 'blue').save(poster)
        self.assertIsNone(tasks.get_cover_path('one', 0), 'stale fanart live path is never a poster')
        self.assertEqual(tasks.get_cover_path('one', 0, include_existing=True), poster)
        self.assertEqual(client.get(url + '/cover/0').content, poster.read_bytes())
        record['live_artwork']['cover'] = [str(poster)]
        storage.upsert_task(record)
        detail = client.get(url).json()
        self.assertEqual(detail['cover_count'], 1)
        self.assertEqual(tasks.get_cover_path('one', 0), poster)
        response = client.get(url + '/cover/0')
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.content, poster.read_bytes())

    def test_backdrop_serves_configured_fanart_only_and_requires_login(self):
        from PIL import Image
        from fastapi.testclient import TestClient
        with patch('threading.Thread.start'):
            from javsp_web import server

        folder = self.folder / 'backdrop'
        gallery = folder / 'extrafanart'
        gallery.mkdir(parents=True)
        poster = folder / 'poster.jpg'
        fanart = folder / 'fanart.jpg'
        still = gallery / '0.jpg'
        Image.new('RGB', (42, 60), 'red').save(poster)
        Image.new('RGB', (64, 36), 'green').save(fanart)
        Image.new('RGB', (120, 68), 'blue').save(still)
        storage.save_tasks([self.item(image_output={
            'save_dir': str(folder), 'poster_file': str(poster), 'fanart_file': str(fanart),
        })])

        with TestClient(server.app) as anonymous:
            self.assertEqual(anonymous.get('/api/tasks/one/backdrop').status_code, 401)

        client = self.client()
        response = client.get('/api/tasks/one/backdrop')
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.content, fanart.read_bytes())
        self.assertEqual(response.headers['Cache-Control'], 'private, no-cache')
        self.assertNotEqual(response.content, poster.read_bytes())
        self.assertNotEqual(response.content, still.read_bytes())
        self.assertEqual(client.get('/api/tasks/one/fanart/0').content, still.read_bytes())

        fanart.unlink()
        self.assertEqual(client.get('/api/tasks/one/backdrop').status_code, 404)

        Image.new('RGB', (64, 36), 'green').save(fanart)
        record = self.item()
        record['log_tail'] = ['JAVSP_PROGRESS ' + json.dumps({
            'stage': 'output', 'save_dir': str(folder), 'fanart_file': str(fanart), 'poster_file': str(poster),
        })]
        storage.save_tasks([record])
        self.assertEqual(tasks.get_backdrop_path('one'), fanart)
        self.assertEqual(client.get('/api/tasks/one/backdrop').content, fanart.read_bytes())

    def test_fanart_derivative_widths_keep_auth_etag_and_originals(self):
        from PIL import Image
        from fastapi.testclient import TestClient
        with patch('threading.Thread.start'):
            from javsp_web import server

        folder = self.folder / 'derivatives'
        gallery = folder / 'extrafanart'
        gallery.mkdir(parents=True)
        fanart = folder / 'fanart.jpg'
        still = gallery / '0.jpg'
        small = gallery / '1.jpg'
        Image.new('RGB', (1600, 900), 'green').save(fanart)
        Image.new('RGB', (1200, 675), 'blue').save(still)
        Image.new('RGB', (320, 180), 'purple').save(small)
        storage.save_tasks([self.item(image_output={
            'save_dir': str(folder), 'fanart_file': str(fanart),
            'poster_file': str(folder / 'poster.jpg')})])

        with TestClient(server.app) as anonymous:
            self.assertEqual(anonymous.get('/api/tasks/one/backdrop?width=768').status_code, 401)

        client = self.client()
        original = client.get('/api/tasks/one/backdrop')
        self.assertEqual(original.content, fanart.read_bytes())
        small_width = client.get('/api/tasks/one/backdrop?width=768')
        large_width = client.get('/api/tasks/one/backdrop?width=1280')
        for response, width in ((small_width, 768), (large_width, 1280)):
            self.assertEqual(response.status_code, 200)
            self.assertEqual(response.headers['Cache-Control'], 'private, no-cache')
            import io
            with Image.open(io.BytesIO(response.content)) as image:
                self.assertEqual(image.size, (width, width * 9 // 16))
        self.assertNotEqual(small_width.content, large_width.content)
        self.assertNotEqual(small_width.headers['etag'], large_width.headers['etag'])
        self.assertEqual(client.get('/api/tasks/one/backdrop?width=768',
                                    headers={'If-None-Match': small_width.headers['etag']}).status_code, 304)

        import io
        still_width = client.get('/api/tasks/one/fanart/0?width=320')
        with Image.open(io.BytesIO(still_width.content)) as image:
            self.assertEqual(image.size, (320, 180))
        self.assertNotEqual(still_width.content, still.read_bytes())
        # A source narrower than the tier is served at its own size, never upscaled.
        with Image.open(io.BytesIO(client.get('/api/tasks/one/fanart/1?width=1280').content)) as image:
            self.assertEqual(image.size, (320, 180))
        self.assertEqual(client.get('/api/tasks/one/backdrop?width=100').status_code, 400)

        Image.new('RGB', (1600, 900), 'red').save(fanart)
        fresh = client.get('/api/tasks/one/backdrop?width=768', headers={'If-None-Match': small_width.headers['etag']})
        self.assertEqual(fresh.status_code, 200)
        self.assertNotEqual(fresh.headers['etag'], small_width.headers['etag'])

    def test_derivative_respects_exif_orientation_and_source_pixel_limit(self):
        from PIL import Image

        path = self.folder / 'portrait.jpg'
        image = Image.new('RGB', (1600, 900), 'orange')
        exif = image.getexif()
        exif[274] = 6
        image.save(path, exif=exif)
        request = Mock(headers={})
        response = artwork.image_response(path, request, width=768)
        import io
        with Image.open(io.BytesIO(response.body)) as rendered:
            self.assertEqual(rendered.size, (432, 768))

        with patch.object(artwork, '_MAX_SOURCE_PIXELS', 100):
            fallback = artwork.image_response(path, request, width=480)
        self.assertEqual(Path(fallback.path), path)

    def test_derivative_cache_is_bounded(self):
        from PIL import Image

        path = self.folder / 'wide.jpg'
        Image.new('RGB', (2600, 1200), 'green').save(path)
        request = Mock(headers={})
        with patch.object(artwork, '_CACHE_MAX_FILES', 1), patch.object(artwork, '_CACHE_MAX_BYTES', 1 << 30):
            for width in (320, 480, 768, 1280):
                artwork.image_response(path, request, width=width)
            thumbnails = list((self.folder / 'thumbnails').glob('*.jpg'))
            self.assertEqual(len(thumbnails), 1)

    def test_json_import_backup_and_deleted_history_does_not_reappear(self):
        record = self.item()
        content = json.dumps([record], ensure_ascii=False)
        storage.TASKS_FILE.write_text(content, encoding='utf-8')
        self.assertEqual(storage.load_tasks(), [record | {'source': 'manual'}])
        self.assertEqual((self.folder / 'tasks.pre-sqlite.json').read_text(encoding='utf-8'), content)
        self.assertTrue(storage.delete_task_record('one'))
        task_store._ready.discard(str(storage.TASKS_DB_FILE.resolve()))
        self.assertEqual(storage.load_tasks(), [])
        self.assertEqual(storage.TASKS_FILE.read_text(encoding='utf-8'), content)

    def test_invalid_json_does_not_mark_import_complete(self):
        storage.TASKS_FILE.write_text('{broken', encoding='utf-8')
        with self.assertRaises(ValueError):
            storage.load_tasks()
        storage.TASKS_FILE.write_text(json.dumps([self.item()]), encoding='utf-8')
        self.assertEqual(len(storage.load_tasks()), 1)

    def test_playback_api_returns_links_and_reports_missing_items(self):
        client = self.client()
        storage.save_tasks([self.item()])
        links = [{'name': 'Jellyfin', 'url': 'https://play.test/web/#/details?id=film'}]
        with patch.object(self.server, 'playback_links', return_value=links) as resolve:
            self.assertEqual(client.get('/api/tasks/one/playback').json(), {'links': links})
            self.assertEqual(resolve.call_args.args[0]['id'], 'one')
        with patch.object(self.server, 'playback_links', return_value=[]):
            self.assertEqual(client.get('/api/tasks/one/playback').status_code, 404)
        self.assertEqual(client.get('/api/tasks/missing/playback').status_code, 404)

    def _fnos_playback(self, rows, *, files=(), folder='/video/ABC-123', base_url=''):
        db_path = self.folder / 'trim snapshot.db'
        with closing(sqlite3.connect(db_path)) as db, db:
            db.execute('CREATE TABLE item (guid TEXT PRIMARY KEY, type TEXT, path TEXT, title TEXT)')
            db.executemany('INSERT INTO item VALUES (?, ?, ?, ?)', rows)
        self.enterContext(patch.dict(os.environ, JAVSP_FNOS_TRIM_DB=str(db_path),
                                     JAVSP_FNOS_PATH_MAP='/video=/host,/video/special=/special',
                                     JAVSP_FNOS_WEB_URL=base_url, JAVSP_FNOS_BRIDGE_ENABLED='0'))
        task = self.item(file_organizer={'organized_files': list(files)})
        if folder:
            task['log_tail'].append('JAVSP_PROGRESS ' + json.dumps({'stage': 'output', 'save_dir': folder}))
        storage.save_tasks([task])
        return self.client()

    def test_fnos_movie_exact_path_precedes_other_versions_and_trim_query_is_read_only(self):
        client = self._fnos_playback([
            ('a' * 32, 'Movie', '/special/ABC-123/organized.mp4', '影片'),
            ('b' * 32, 'Movie', '/special/ABC-123/ABC-123-alt.mp4', '同番号版本'),
        ], files=['/video/special/ABC-123/organized.mp4'], folder='/video/special/ABC-123')
        db_path = self.folder / 'trim snapshot.db'
        before = db_path.read_bytes()
        response = client.get('/api/tasks/one/playback', headers={'host': 'nas.test:8091'})
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json(), {'links': [
            {'name': '飞牛影视', 'item': '影片', 'url': 'http://nas.test:5666/v/video/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'},
        ]})
        self.assertEqual(db_path.read_bytes(), before)

    def test_fnos_episode_exact_path_uses_configured_https_port(self):
        client = self._fnos_playback([
            ('b' * 32, 'Episode', '/host/ABC-123/episode.mkv', '第 1 集'),
        ], files=[r'\video\ABC-123\episode.mkv'], base_url='https://tv.example.test:8443/')
        response = client.get('/api/tasks/one/playback')
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json()['links'][0]['url'],
                         'https://tv.example.test:8443/v/video/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb')

    def test_fnos_folder_match_uses_full_code_or_equal_title_and_ignores_other_directories(self):
        client = self._fnos_playback([
            ('c' * 32, 'Movie', '/host/ABC-123/site@ABC_123.mp4', 'another title'),
            ('d' * 32, 'Movie', '/host/ABC-123/ABC-1234.mp4', 'one more'),
            ('e' * 32, 'Movie', '/host/ABC-123/nested/ABC-123.mp4', 'one'),
            ('f' * 32, 'Movie', '/host/ABC-123-alt/ABC-123.mp4', 'one'),
            ('1' * 32, 'Directory', '/host/ABC-123', 'one'),
        ])
        headers = {'host': '[::1]:8091'}
        response = client.get('/api/tasks/one/playback', headers=headers)
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json()['links'][0]['url'], 'http://[::1]:5666/v/video/cccccccccccccccccccccccccccccccc')

        with closing(sqlite3.connect(self.folder / 'trim snapshot.db')) as db, db:
            db.execute("UPDATE item SET path='/host/ABC-123/renamed.mp4', title='  One ' WHERE guid=?", ('c' * 32,))
        updated = client.get('/api/tasks/one/playback', headers=headers).json()['links'][0]
        self.assertEqual(updated['url'], response.json()['links'][0]['url'])
        self.assertEqual(updated['item'], 'One')

    def test_fnos_playback_from_indexed_catalog_detail(self):
        db_path = self.folder / 'trim snapshot.db'
        with closing(sqlite3.connect(db_path)) as db, db:
            db.execute('CREATE TABLE item (guid TEXT PRIMARY KEY, type TEXT, path TEXT, title TEXT)')
            db.execute('INSERT INTO item VALUES (?, ?, ?, ?)', (
                'a' * 32, 'Movie', '/host/ABC-123/ABC-123.mp4', '影片',
            ))
        self.enterContext(patch.dict(os.environ, JAVSP_FNOS_TRIM_DB=str(db_path),
                                     JAVSP_FNOS_PATH_MAP='/video=/host', JAVSP_FNOS_WEB_URL='',
                                     JAVSP_FNOS_BRIDGE_ENABLED='0'))
        task_store.catalog_discovery({
            'id': 'indexed-test', 'status': 'succeeded',
            'input_directory': '/video/ABC-123/ABC-123.mp4',
            'input_files': ['/video/ABC-123/ABC-123.mp4'],
            'progress': {'metadata': {'dvdid': 'ABC-123'}, 'output': {'save_dir': '/video/ABC-123'}},
        })
        response = self.client().get('/api/tasks/indexed-test/playback', headers={'host': 'nas.test:8091'})
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json(), {'links': [
            {'name': '飞牛影视', 'item': '影片', 'url': 'http://nas.test:5666/v/video/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'},
        ]})

    def test_fnos_playback_reports_missing_database_and_mount_path(self):
        missing = self.folder / 'missing-trimmedia.db'
        self.enterContext(patch.dict(os.environ, JAVSP_FNOS_TRIM_DB=str(missing),
                                     JAVSP_FNOS_PATH_MAP='/video=/host', JAVSP_FNOS_WEB_URL='',
                                     JAVSP_FNOS_BRIDGE_ENABLED='0'))
        storage.save_tasks([self.item()])
        response = self.client().get('/api/tasks/one/playback')
        self.assertEqual(response.status_code, 404)
        detail = response.json()['detail']
        self.assertIn(str(missing), detail)
        self.assertIn('/trim/db', detail)
        self.assertIn('trim.media/database', detail)

    def test_fnos_returns_404_for_ambiguous_folder_and_exact_paths(self):
        client = self._fnos_playback([
            ('a' * 32, 'Movie', '/host/ABC-123/renamed.mp4', 'ABC-123'),
            ('b' * 32, 'Episode', '/host/ABC-123/second.mp4', 'one'),
        ], files=['/video/ABC-123/old.mp4'])
        for duplicate_exact in (False, True):
            if duplicate_exact:
                with closing(sqlite3.connect(self.folder / 'trim snapshot.db')) as db, db:
                    db.execute("UPDATE item SET path='/host/ABC-123/old.mp4'")
            response = client.get('/api/tasks/one/playback')
            self.assertEqual(response.status_code, 404)
            self.assertIn('多', response.json()['detail'])

    def test_fnos_does_not_match_directory_or_unrelated_movie(self):
        client = self._fnos_playback([
            ('a' * 32, 'Directory', '/host/ABC-123/old.mp4', 'ABC-123'),
            ('b' * 32, 'Video', '/host/ABC-123/old.mp4', 'ABC-123'),
            ('c' * 32, 'Movie', '/host/ABC-123/unrelated.mp4', '另一个影片'),
            ('d' * 32, 'Movie', '/elsewhere/ABC-123.mp4', 'one'),
        ], files=['/video/ABC-123/old.mp4'])
        response = client.get('/api/tasks/one/playback')
        self.assertEqual(response.status_code, 404)
        self.assertIn('飞牛影视', response.json()['detail'])

    def test_fnos_rejects_url_with_secrets_without_echoing_them(self):
        client = self._fnos_playback([
            ('a' * 32, 'Movie', '/host/ABC-123/actual.mp4', 'one'),
        ], files=['/video/ABC-123/actual.mp4'], base_url='https://user:secret@tv.test/?token=secret')
        response = client.get('/api/tasks/one/playback')
        self.assertEqual(response.status_code, 404)
        self.assertIn('JAVSP_FNOS_WEB_URL', response.json()['detail'])
        self.assertNotIn('secret', response.text)

    def test_bound_media_link_takes_precedence_over_a_matching_fnos_item(self):
        client = self._fnos_playback([
            ('a' * 32, 'Movie', '/host/ABC-123/actual.mp4', 'one'),
        ], files=['/video/ABC-123/actual.mp4'])
        links = [{'name': 'Jellyfin', 'url': 'https://play.test/web/#/details?id=film'}]
        with patch.object(self.server, 'playback_links', return_value=links):
            self.assertEqual(client.get('/api/tasks/one/playback').json(), {'links': links})

    def test_replaced_outputs_do_not_offer_destructive_restore(self):
        original, organized = self.folder / 'original.mp4', self.folder / 'organized.mp4'
        organized.write_bytes(b'video')
        record = self.item(file_organizer={'original_files': [str(original)], 'organized_files': [str(organized)],
                                          'generated_files': [], 'preexisting_output': True, 'replaced_existing': True})
        storage.save_tasks([record])
        self.assertFalse(tasks.get_task('one')['restore_available'])
        self.assertFalse(tasks.restore_task_files('one'))
        self.assertTrue(organized.exists())

    def test_duplicate_ids_abort_import(self):
        storage.TASKS_FILE.write_text(json.dumps([self.item(), self.item()]), encoding='utf-8')
        with self.assertRaisesRegex(ValueError, '重复'):
            storage.load_tasks()

    def test_row_update_logs_separation_and_concurrent_writes(self):
        records = [self.item(str(i)) for i in range(20)]
        storage.save_tasks(records)
        with concurrent.futures.ThreadPoolExecutor(max_workers=4) as pool:
            list(pool.map(storage.upsert_task, [record | {'error': record['id']} for record in records]))
        self.assertEqual(len(storage.load_tasks()), 20)
        for record in storage.load_tasks():
            self.assertEqual(record['error'], record['id'])
        with task_store.connection() as db:
            self.assertNotIn('log_tail', json.loads(db.execute('SELECT payload FROM tasks LIMIT 1').fetchone()[0]))
            self.assertEqual(db.execute('SELECT count(*) FROM task_logs').fetchone()[0], 20)
        storage.delete_task_record('1')
        with task_store.connection() as db:
            self.assertEqual(db.execute('SELECT count(*) FROM task_logs').fetchone()[0], 19)

    def test_global_filters_before_pagination_and_queue_order(self):
        records = [self.item(str(i), source='manual') for i in range(120)]
        records[110]['metadata_override'] = {'title': 'Hidden unique title', 'actress': ['Alice']}
        records[111]['status'] = 'running'
        records[111]['created_at'] = '2020-01-01T00:00:00Z'
        storage.save_tasks(records)
        result = tasks.list_task_summaries(10, 0, view='manual')
        self.assertEqual(result['items'][0]['id'], '111')
        self.assertEqual(result['total'], 120)
        result = tasks.list_task_summaries(10, 0, view='manual', query='alice', field='actress')
        self.assertEqual([item['id'] for item in result['items']], ['110'])
        self.assertEqual(tasks.list_task_summaries(10, 0, size_min=1025)['total'], 0)
        self.assertEqual(tasks.list_task_summaries(10, 0, date_from='2026-01-01T00:00:00Z')['total'], 119)
        self.assertEqual(tasks.list_task_summaries(10, 9999)['offset'], 110)

    def test_overview_groups_before_paginating_and_global_metrics(self):
        records = [self.item(str(i), image_sources={'cover_urls': ['https://example.test/cover']}) for i in range(30)]
        for record in records[:3]:
            record['image_output'] = {'save_dir': '/shared', 'fanart_file': '/shared/fanart.jpg'}
        records[1]['status'] = 'failed'
        records.append(self.item('active', status='queued'))
        storage.save_tasks(records)
        result = tasks.list_task_summaries(10, 0, view='overview')
        self.assertEqual(result['total'], 28)
        self.assertEqual(result['metrics']['total'], 31)
        self.assertEqual(result['metrics']['running'], 1)
        pages = [tasks.list_task_summaries(10, offset, view='overview')['items'] for offset in (0, 10, 20)]
        combined = [item for page in pages for item in page]
        self.assertEqual(len(combined), 28)
        group = next(item for item in combined if len(item['task_ids']) == 3)
        self.assertEqual(set(group['task_ids']), {'0', '1', '2'})
        self.assertEqual(group['status'], 'succeeded')

    def test_overview_cover_groups_aggregate_film_representatives_and_filter_walls(self):
        records = [self.item(str(i), image_sources={'cover_urls': ['https://example.test/cover']}) for i in range(6)]
        details = [(['Alice', 'Bea'], 'S1', '2024-01-02', 'D:\\Media\\JAV\\A'), (['Alice'], 'S1', '2023-05-06', 'D:/Media/JAV/B'),
                   ('Bea', 'Moodyz', '2023', '/other/C'), ([], '', 'unknown', '/media/jav/D'), (['Alice'], 'S1', '2024-03-04', '/shared'),
                   (['Alice'], 'S1', '2024-03-04', '/shared')]
        for record, (actress, producer, date, folder) in zip(records, details):
            record['metadata_override'] = {'title': record['id'], 'actress': actress, 'producer': producer, 'publish_date': date, 'dvdid': 'ABC-' + record['id']}
            record['image_output'] = {'save_dir': folder, 'fanart_file': folder + '/fanart.jpg'}
        storage.save_tasks(records)
        actress = task_store.overview_groups('actress')
        self.assertEqual(actress['all']['count'], 5)
        self.assertEqual([(item['name'], item['count']) for item in actress['groups']], [('Alice', 3), ('Bea', 2), ('未知女优', 1)])
        self.assertEqual([item['key'] for item in task_store.overview_groups('year')['groups']], ['2024', '2023', ''])
        self.assertEqual([item['name'] for item in task_store.overview_groups('producer', query='mood')['groups']], ['Moodyz'])
        libraries = [{'key': 'srv:lib', 'name': '影片', 'roots': ['d:/media/jav']}, {'key': 'srv:empty', 'name': '空库', 'roots': ['/nowhere']}]
        grouped = task_store.overview_groups('library', libraries=libraries)
        self.assertEqual([(item['name'], item['count']) for item in grouped['groups']], [('影片', 2), ('空库', 0)])
        wall = lambda **filters: {item['id'] for item in tasks.list_task_summaries(20, 0, view='overview', **filters)['items']}
        self.assertEqual(wall(group_by='actress', group='Alice'), {'0', '1', '4'})
        self.assertEqual(wall(group_by='actress', group='Bea'), {'0', '2'})
        self.assertEqual(wall(group_by='actress', group=''), {'3'})
        self.assertEqual(wall(group_by='year', group='2023'), {'1', '2'})
        self.assertEqual(wall(group_by='year', group=''), {'3'})
        self.assertEqual(wall(group_by='library', group='srv:lib', group_roots=['D:/Media/JAV']), {'0', '1'})
        self.assertEqual(wall(group_by='library', group='x', group_roots=[]), set())
        client = self.client()
        with patch.object(self.server, 'overview_libraries', return_value=libraries):
            response = client.get('/api/tasks/overview-groups', params={'by': 'library'})
            self.assertEqual(response.status_code, 200)
            self.assertTrue(response.json()['libraries_available'])
            self.assertEqual(response.json()['groups'][0]['count'], 2)
            self.assertEqual(client.get('/api/tasks/overview-groups', headers={'If-None-Match': response.headers['etag']}, params={'by': 'library'}).status_code, 304)
            items = client.get('/api/tasks', params={'view': 'overview', 'limit': 20, 'group_by': 'library', 'group': 'srv:lib'}).json()['items']
            self.assertEqual({item['id'] for item in items}, {'0', '1'})
        with patch.object(self.server, 'overview_libraries', return_value=[]):
            payload = client.get('/api/tasks/overview-groups', params={'by': 'library'}).json()
            self.assertEqual((payload['by'], payload['libraries_available']), ('library', False))

    def test_metadata_update_and_detail_touch_one_record(self):
        storage.save_tasks([self.item('one'), self.item('two')])
        with patch.object(tasks, 'save_tasks', side_effect=AssertionError('full rewrite')), patch.object(tasks, 'load_tasks', wraps=storage.load_tasks) as load:
            tasks.update_task_metadata('one', {'title': 'Updated'}, False)
            self.assertEqual(tasks.get_task('one')['title'], 'Updated')
            load.assert_called_once_with({'one'})
        self.assertEqual(tasks.get_task('two')['title'], 'two')

    def test_library_search_filters_before_pagination_without_losing_group_members(self):
        records = [self.item(str(i), image_sources={'cover_urls': ['https://example.test/cover']}) for i in range(30)]
        for record in records[25:28]:
            record['image_output'] = {'save_dir': '/shared', 'fanart_file': '/shared/fanart.jpg'}
            record['metadata_override'] = {'title': 'Quiet Garden', 'actress': ['Alice'], 'dvdid': 'XYZ-987'}
        storage.save_tasks(records)
        for query in ('quiet garden', 'ALICE', 'XYZ-987'):
            result = tasks.list_task_summaries(10, 0, view='overview', query=query)
            self.assertEqual(result['total'], 1)
            self.assertEqual(len(result['items']), 1)
            self.assertEqual(set(result['items'][0]['task_ids']), {'25', '26', '27'})
            self.assertEqual(result['metrics']['total'], 30)
        self.assertEqual(tasks.list_task_summaries(10, 0, view='overview', query='absent')['total'], 0)

    def test_cover_lookup_never_loads_history_or_logs_for_new_records(self):
        from PIL import Image
        path = self.folder / 'poster.jpg'
        Image.new('RGB', (800, 1200)).save(path)
        storage.upsert_task(self.item(image_output={'poster_file': str(path), 'fanart_file': str(path), 'save_dir': str(self.folder)}))
        with patch.object(tasks, 'load_tasks', side_effect=AssertionError('full read')), patch.object(tasks, '_task_progress', side_effect=AssertionError('log parse')):
            self.assertEqual(tasks.get_cover_path('one', 0), path)

    def artwork_record(self, extension='.png', generated=True):
        from PIL import Image
        output = {key: str(self.folder / name) for key, name in
                  [('fanart_file', 'custom-fanart.jpg'), ('poster_file', 'custom-poster.jpg')]}
        output['save_dir'] = str(self.folder)
        actual = [self.folder / ('custom-' + role + extension) for role in ('fanart', 'poster')]
        for path in actual:
            Image.new('RGB', (24, 36), 'red').save(path)
        record = self.item(image_output=output, image_sources={'cover_urls': ['https://example.test/cover']},
                           file_organizer={'generated_files': list(map(str, actual)) if generated else []})
        record['log_tail'].append('JAVSP_PROGRESS ' + json.dumps(dict(stage='images', kind='cover', done=1, total=1, status='completed')))
        return record, actual

    def test_actual_extensions_and_custom_names_reach_details_and_cover_api(self):
        client = self.client()
        for extension, generated in [('.png', True), ('.jpeg', False), ('.webp', False), ('.PNG', True)]:
            with self.subTest(extension=extension):
                record, actual = self.artwork_record(extension, generated)
                storage.upsert_task(record)
                detail = client.get('/api/tasks/one').json()
                self.assertEqual(detail['cover_count'], 1)
                self.assertEqual(Path(detail['progress']['output']['poster_file']), actual[1])
                self.assertFalse(detail['image_retry_available'])
                self.assertEqual(tasks.get_cover_path('one', 0), actual[1])
                self.assertEqual(client.get('/api/tasks/one/cover/0').status_code, 200)
                self.assertEqual(client.get('/api/tasks/one/cover/0?thumbnail=true').status_code, 200)
                self.assertEqual(client.get('/api/tasks?limit=10&view=overview').json()['items'][0]['cover_count'], 1)
                for path in actual:
                    path.unlink()

    def test_media_cover_falls_back_to_matching_local_artwork(self):
        from PIL import Image

        cover = self.folder / 'poster.jpg'
        Image.new('RGB', (20, 20), 'red').save(cover)
        storage.upsert_task(self.item('one', image_output={
            'poster_file': str(cover), 'fanart_file': str(cover), 'save_dir': str(self.folder)}))
        client = self.client()
        media = {'id': 'media-example', 'progress': {'output': {'save_dir': str(self.folder)}}}
        with patch.object(self.server, 'catalog_task', return_value=media), \
             patch.object(self.server, 'catalog_image', side_effect=requests.RequestException('offline')):
            response = client.get('/api/tasks/media-example/cover/0')
            thumbnail = client.get('/api/tasks/media-example/cover/0?thumbnail=true')
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.content, cover.read_bytes())
        self.assertEqual(thumbnail.status_code, 200)
        self.assertIn('no-cache', response.headers['cache-control'])

    def test_local_cover_falls_back_to_bound_media_image_and_revalidates(self):
        record = self.item('one')
        record['log_tail'].append('JAVSP_PROGRESS ' + json.dumps({'stage': 'output', 'save_dir': str(self.folder)}))
        storage.upsert_task(record)
        client = self.client()
        media = {'id': 'media-example', 'progress': {'output': {'save_dir': '/remote/movies'}}}
        image = Mock(content=b'media-cover', headers={'Content-Type': 'image/jpeg'})
        with patch.object(self.server, 'get_cover_path', return_value=None), \
             patch.object(self.server, 'list_path_mappings', return_value=[
                 {'source_path': '/remote/movies', 'target_path': str(self.folder).replace('\\', '/')}]), \
             patch.object(self.server, 'catalog_movies', return_value=([media], [])), \
             patch.object(self.server, 'catalog_image', return_value=image) as fetch:
            response = client.get('/api/tasks/one/cover/0')
            cached = client.get('/api/tasks/one/cover/0', headers={'If-None-Match': response.headers['etag']})
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.content, b'media-cover')
        self.assertEqual(response.headers['cache-control'], 'private, no-cache')
        self.assertEqual(cached.status_code, 304)
        self.assertEqual(fetch.call_args.args[:2], ('media-example', 'cover'))

    def legacy_artwork_record(self):
        record, actual = self.artwork_record()
        storage.upsert_task(record)
        with task_store.connection() as db:
            summary = json.loads(db.execute('SELECT summary FROM tasks WHERE id=?', ('one',)).fetchone()[0])
            summary.update(cover_count=0, image_retry_available=True)
            db.execute('UPDATE tasks SET summary=? WHERE id=?', (task_store._dump(summary), 'one'))
        return record, actual

    def test_history_repair_updates_cached_overview_without_changing_logs(self):
        record, actual = self.legacy_artwork_record()
        with patch.object(tasks, '_progress_from_logs', side_effect=AssertionError('history log scan')):
            self.assertEqual(task_store.repair_artwork_paths(), 1)
        persisted = storage.get_task_record('one')
        self.assertEqual(persisted['log_tail'], record['log_tail'])
        self.assertEqual(persisted['image_output']['poster_file'], str(actual[1]))
        summary = tasks.list_task_summaries(10, view='overview')['items'][0]
        self.assertEqual(summary['cover_count'], 1)
        self.assertFalse(summary['image_retry_available'])
        self.assertEqual(summary['progress']['metadata']['title'], 'one')
        with patch.object(tasks, '_resolved_image_output', side_effect=AssertionError('repeat scan')):
            self.assertEqual(task_store.repair_artwork_paths(), 0)

    def test_missing_artwork_is_not_reported_available_and_never_scans_other_movies(self):
        record, actual = self.artwork_record()
        for path in actual:
            path.unlink()
        storage.upsert_task(record)
        with patch.object(Path, 'rglob', side_effect=AssertionError('recursive mount scan')):
            self.assertIsNone(tasks.get_cover_path('one', 0))
        detail = tasks.get_task('one')
        self.assertEqual(detail['cover_count'], 0)
        self.assertTrue(detail['image_retry_available'])
        task_store.repair_artwork_paths()
        self.assertEqual(tasks.list_task_summaries(10)['items'][0]['cover_count'], 0)

    def test_success_without_cover_event_does_not_invent_download_progress(self):
        storage.upsert_task(self.item())
        detail = tasks.get_task('one')
        self.assertEqual(detail['progress']['images']['cover_done'], 0)
        self.assertEqual(detail['cover_count'], 0)

    def test_finished_task_with_no_original_urls_offers_enabled_artwork_fallback(self):
        output = {name: str(self.folder / f'{name}.jpg') for name in ('fanart_file', 'poster_file')}
        output['save_dir'] = str(self.folder)
        config = self.folder / 'task.yml'
        record = self.item(config_path=str(config), image_output=output, image_sources={})
        record['log_tail'].append('JAVSP_PROGRESS ' + json.dumps({'stage': 'metadata', 'dvdid': 'ABC-001'}))
        storage.upsert_task(record)
        client = self.client()
        for enabled in (True, False):
            with self.subTest(enabled=enabled):
                config.write_text(f'summarizer:\n  cover:\n    sakura_fallback: {str(enabled).lower()}\n', encoding='utf-8')
                detail = client.get('/api/tasks/one').json()
                self.assertIs(detail['image_retry_available'], enabled)

    def test_history_repair_does_not_block_polling_on_a_slow_mount(self):
        import threading
        self.legacy_artwork_record()
        entered, release = threading.Event(), threading.Event()
        resolve = tasks._resolved_image_output
        def slow(task, output=None):
            if task['id'] == 'one':
                entered.set()
                if not release.wait(5):
                    raise AssertionError('test did not release mount')
            return resolve(task, output)
        with patch.object(tasks, '_resolved_image_output', side_effect=slow), concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
            future = pool.submit(task_store.repair_artwork_paths)
            try:
                self.assertTrue(entered.wait(2))
                self.assertEqual(tasks.list_task_summaries(10)['total'], 1)
                storage.upsert_task(self.item('independent', status='queued'))
            finally:
                release.set()
            self.assertEqual(future.result(timeout=5), 1)

    def test_history_repair_does_not_resurrect_concurrently_deleted_task(self):
        self.legacy_artwork_record()
        resolve = tasks._resolved_image_output
        def deleting(task):
            storage.delete_task_record(task['id'])
            return resolve(task)
        with patch.object(tasks, '_resolved_image_output', side_effect=deleting):
            self.assertEqual(task_store.repair_artwork_paths(), 0)
        self.assertIsNone(storage.get_task_record('one'))

    def test_existing_jpg_wins_over_stale_generated_png(self):
        from PIL import Image
        record, _ = self.artwork_record()
        jpg = self.folder / 'custom-poster.jpg'
        Image.new('RGB', (24, 36)).save(jpg)
        storage.upsert_task(record)
        self.assertEqual(tasks.get_cover_path('one', 0), jpg)

    def test_update_api_exposes_cached_check_and_worker_status(self):
        self.enterContext(patch.dict(os.environ, {'JAVSP_WEB_RELEASE_LABEL': 'v1.1.36'}))
        client = self.client()
        from javsp_web import updater
        storage.save_update_settings({'experience_program': False})
        updater.write_state('check', {'channel': 'stable', 'current': updater.current_version(), 'available': True, 'target': '1.1.37'})
        with patch.object(updater, 'capability', return_value={'supported': True}), patch.object(updater, 'job', return_value={'status': 'pulling', 'message': '正在拉取目标镜像'}):
            response = client.get('/api/update')
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json()['result']['target'], '1.1.37')
        self.assertEqual(response.json()['job']['status'], 'pulling')

    def test_joining_experience_program_applies_immediately_without_auto_update(self):
        self.enterContext(patch.dict(os.environ, {'JAVSP_WEB_RELEASE_LABEL': 'v1.1.36'}))
        client = self.client()
        from javsp_web import updater
        storage.save_update_settings({'experience_program': False, 'auto_update': False})
        with patch.object(updater, 'apply', return_value={'status': 'scheduled', 'target': 'bata.20260924044117'}) as apply:
            response = client.put('/api/update/settings', json={'experience_program': True, 'auto_update': False})
        self.assertEqual(response.status_code, 200)
        self.assertTrue(response.json()['settings']['experience_program'])
        self.assertEqual(response.json()['activation']['status'], 'scheduled')
        apply.assert_called_once_with()

    def test_joining_experience_program_reports_install_error_and_keeps_setting(self):
        self.enterContext(patch.dict(os.environ, {'JAVSP_WEB_RELEASE_LABEL': 'v1.1.36'}))
        client = self.client()
        from javsp_web import updater
        storage.save_update_settings({'experience_program': False})
        with patch.object(updater, 'apply', side_effect=updater.UpdateError('需要手动更新镜像')):
            response = client.put('/api/update/settings', json={'experience_program': True})
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json()['activation_error'], '需要手动更新镜像')
        self.assertTrue(storage.get_update_settings()['experience_program'])

    def test_leaving_experience_program_installs_stable_and_preserves_opt_out_on_failure(self):
        self.enterContext(patch.dict(os.environ, {'JAVSP_WEB_RELEASE_LABEL': 'bata.20261011000000'}))
        client = self.client()
        from javsp_web import updater
        for failure in (False, True):
            storage.save_update_settings({'experience_program': True, 'auto_update': False})
            with patch.object(updater, 'apply', return_value={'status': 'scheduled', 'target': '1.1.40'},
                              side_effect=updater.UpdateError('正在刮削') if failure else None) as apply:
                response = client.put('/api/update/settings', json={'experience_program': False, 'auto_update': False})
            self.assertEqual(response.status_code, 200)
            self.assertFalse(response.json()['settings']['experience_program'])
            self.assertEqual(response.json()['channel'], 'stable')
            self.assertEqual(storage.get_update_settings()['experience_program'], False)
            apply.assert_called_once_with()
            if failure:
                self.assertEqual(response.json()['activation_error'], '正在刮削')
            else:
                self.assertEqual(response.json()['activation']['target'], '1.1.40')
            self.assertFalse(client.get('/api/update').json()['settings']['experience_program'])

    def test_cookiecloud_interval_manual_sync_and_shared_snapshot(self):
        from javsp_web import cookiecloud
        self.enterContext(patch.object(cookiecloud, '_snapshot', {}))
        client = self.client()
        body = {'enabled': True, 'server_url': 'https://cloud.test', 'uuid': 'test', 'password': 'private-password',
                'sync_interval_minutes': 12}
        response = client.put('/api/cookiecloud', json=body)
        self.assertEqual(response.status_code, 200, response.text)
        self.assertEqual(response.json()['sync_interval_minutes'], 12)
        self.assertNotIn('private-password', response.text)
        self.assertEqual(client.get('/api/cookiecloud').json()['sync_interval_minutes'], 12)
        for invalid in (0, 1441):
            self.assertEqual(client.put('/api/cookiecloud', json=body | {'sync_interval_minutes': invalid}).status_code, 422)
        with patch.object(cookiecloud, 'fetch_cookiecloud', return_value={'example.com': {'session': 'private-value'}}) as fetch:
            result = client.post('/api/cookiecloud/sync')
            self.assertEqual(result.status_code, 200, result.text)
            self.assertTrue(result.json()['sync']['last_sync_at'])
            self.assertNotIn('private-value', result.text)
            self.assertEqual(tasks._image_cookiecloud_cookies('https://example.com/cover.jpg'), {'session': 'private-value'})
            fetch.assert_called_once()
        client.put('/api/cookiecloud', json=body | {'enabled': False})
        self.assertEqual(client.post('/api/cookiecloud/sync').status_code, 400)
        self.assertFalse(client.get('/api/cookiecloud').json()['sync']['next_sync_at'])

    def test_cookiecloud_connection_test_does_not_change_active_snapshot(self):
        from javsp_web import cookiecloud
        self.enterContext(patch.object(cookiecloud, '_snapshot', {}))
        client = self.client()
        body = {'enabled': True, 'server_url': 'https://cloud.test', 'uuid': 'test', 'password': 'private-password'}
        client.put('/api/cookiecloud', json=body)
        with patch.object(self.server, 'fetch_cookiecloud', return_value={'example.com': {'session': 'test-only'}}):
            result = client.post('/api/cookiecloud/test', json=body | {'uuid': 'unsaved'})
        self.assertEqual(result.status_code, 200)
        self.assertEqual(client.get('/api/cookiecloud').json()['uuid'], 'test')
        self.assertFalse(cookiecloud.sync_status()['last_sync_at'])

    def test_api_page_etag_thumbnail_and_version(self):
        client = self.client()
        from PIL import Image
        path = self.folder / 'poster.jpg'
        Image.new('RGB', (800, 1200), 'red').save(path)
        storage.upsert_task(self.item(image_output={'poster_file': str(path), 'fanart_file': str(path), 'save_dir': str(self.folder)}))
        response = client.get('/api/tasks?limit=10&view=manual')
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json()['total'], 1)
        self.assertEqual(client.get('/api/tasks?limit=10&view=manual', headers={'If-None-Match': response.headers['etag']}).status_code, 304)
        cover = client.get('/api/tasks/one/cover/0?thumbnail=true')
        self.assertEqual(cover.status_code, 200)
        import io
        with Image.open(io.BytesIO(cover.content)) as image:
            self.assertLessEqual(image.width, 360)
            self.assertLessEqual(image.height, 540)
        self.assertEqual(client.get('/api/tasks/one/cover/0?thumbnail=true', headers={'If-None-Match': cover.headers['etag']}).status_code, 304)
        Image.new('RGB', (801, 1200), 'blue').save(path)
        fresh = client.get('/api/tasks/one/cover/0?thumbnail=true', headers={'If-None-Match': cover.headers['etag']})
        self.assertEqual(fresh.status_code, 200)
        self.assertNotEqual(fresh.headers['etag'], cover.headers['etag'])
        with patch.object(self.server, 'RELEASE_LABEL', 'vv1.1.37'):
            runtime = client.get('/api/runtime').json()
            self.assertEqual(runtime['version'], '1.1.37')
            self.assertEqual(runtime['app_version'], '1.1.37')
        asset = client.get('/assets/javsp-logo.png?v=' + self.server.ASSET_VERSION)
        self.assertIn('immutable', asset.headers['cache-control'])
        self.assertNotIn('immutable', client.get('/assets/javsp-logo.png?v=wrong').headers['cache-control'])
        self.assertIn('/assets/next/app.css', client.get('/login').text)

    def test_cover_width_derivative_keeps_requested_width(self):
        client = self.client()
        from PIL import Image
        import io
        path = self.folder / 'poster.jpg'
        Image.new('RGB', (800, 1200), 'red').save(path)
        storage.upsert_task(self.item(image_output={'poster_file': str(path), 'fanart_file': str(path), 'save_dir': str(self.folder)}))
        wide = client.get('/api/tasks/one/cover/0?width=480')
        self.assertEqual(wide.status_code, 200)
        with Image.open(io.BytesIO(wide.content)) as image:
            self.assertEqual((image.width, image.height), (480, 720))
        bad = client.get('/api/tasks/one/cover/0?width=333')
        self.assertEqual(bad.status_code, 400)
        self.assertEqual(bad.json()['detail'], '图片尺寸无效')

    def test_pending_dispatch_respects_batch_and_uses_fixed_workers(self):
        records = [self.item('a', status='queued', batch_id='batch1', task_concurrency=1),
                   self.item('b', status='queued', batch_id='batch1', task_concurrency=1),
                   self.item('c', status='queued', batch_id='batch2', task_concurrency=1)]
        with patch.object(tasks, '_pending_tasks', deque()), patch.object(tasks, '_worker_threads', []), \
             patch.object(tasks, '_worker_batches', {}), patch.object(tasks.threading, 'Thread') as thread:
            for record in records:
                tasks._enqueue_task(record)
            self.assertEqual(thread.call_count, tasks._GLOBAL_TASK_LIMIT)
            self.assertEqual(tasks._take_pending_task()[0]['id'], 'a')
            self.assertEqual(tasks._take_pending_task()[0]['id'], 'c')
            self.assertIsNone(tasks._take_pending_task())
            tasks._worker_batches['batch1'] = 0
            self.assertEqual(tasks._take_pending_task()[0]['id'], 'b')

    def test_worker_releases_reservation_when_persistence_fails(self):
        record = self.item(status='queued')
        class StopWorker(BaseException):
            pass
        with patch.object(tasks, '_worker_batches', {'batch': 1}), \
             patch.object(tasks, '_take_pending_task', side_effect=[(record, 'batch'), StopWorker]), \
             patch.object(tasks, '_run_task', side_effect=OSError('disk error')), \
             patch.object(tasks, '_persist', side_effect=OSError('disk error')), \
             patch.object(tasks.logging, 'exception'):
            with self.assertRaises(StopWorker):
                tasks._task_worker()
            self.assertEqual(tasks._worker_batches, {})

    def test_bulk_insert_is_atomic(self):
        storage.upsert_task(self.item('existing'))
        with self.assertRaises(KeyError):
            task_store.upsert_many([self.item('new'), {}])
        self.assertEqual([item['id'] for item in storage.load_tasks()], ['existing'])

    def test_rollback_export_preserves_raw_logs_and_never_overwrites(self):
        from scripts.export_task_history import export
        records = [self.item('one'), self.item('two')]
        task_store.upsert_many(records)
        destination = self.folder / 'rollback.json'
        self.assertEqual(export(storage.TASKS_DB_FILE, destination), 2)
        self.assertEqual(json.loads(destination.read_text(encoding='utf-8')), records)
        with self.assertRaises(FileExistsError):
            export(storage.TASKS_DB_FILE, destination)

    def test_detail_series_and_raw_actress_values_come_from_the_task_event(self):
        record = self.item('series-event')
        record['log_tail'].append('JAVSP_PROGRESS ' + json.dumps({
            'stage': 'metadata', 'dvdid': 'ABC-123', 'title': '系列标题',
            'actress': ['Alice', 'Bea & 花子', ' 铃村 爱 '], 'series': '示例系列 / 第一弹',
        }, ensure_ascii=False))
        storage.save_tasks([record])
        metadata = self.client().get('/api/tasks/series-event').json()['progress']['metadata']
        self.assertEqual(metadata['series'], '示例系列 / 第一弹')
        self.assertEqual(metadata['actress'], ['Alice', 'Bea & 花子', ' 铃村 爱 '])

    def test_detail_without_series_stays_nullable_and_never_guesses_from_title(self):
        record = self.item('no-series')
        record['log_tail'] = ['JAVSP_PROGRESS ' + json.dumps({
            'stage': 'metadata', 'dvdid': 'ABC-123', 'title': '标题里提到系列但不提供系列字段', 'actress': ['Alice'],
        }, ensure_ascii=False)]
        storage.save_tasks([record])
        metadata = self.client().get('/api/tasks/no-series').json()['progress']['metadata']
        self.assertNotIn('series', metadata)
        self.assertEqual(metadata['actress'], ['Alice'])

    def test_media_detail_exposes_series_and_raw_actress_without_rewriting_them(self):
        item = {'id': 'media-demo', 'progress': {'metadata': {
            'series': '系列 / 第一弹', 'actress': [' Alice ', 'Bea & 花子']}}}
        client = self.client()
        with patch.object(self.server, 'catalog_task', return_value=item):
            metadata = client.get('/api/tasks/media-demo').json()['progress']['metadata']
        self.assertEqual(metadata['series'], '系列 / 第一弹')
        self.assertEqual(metadata['actress'], [' Alice ', 'Bea & 花子'])

    def test_legacy_detail_reads_series_from_its_existing_nfo(self):
        folder = self.folder / 'legacy-series'
        folder.mkdir()
        (folder / 'movie.nfo').write_text(
            '<movie><title>旧影片</title><set><name>旧系列</name></set></movie>', encoding='utf-8')
        record = self.item('legacy-series', image_output={'save_dir': str(folder)})
        storage.save_tasks([record])
        metadata = self.client().get('/api/tasks/legacy-series').json()['progress']['metadata']
        self.assertEqual(metadata['series'], '旧系列')

    def test_detail_reports_existing_nfo_file_without_task_records(self):
        folder = self.folder / 'nfo-present'
        folder.mkdir()
        nfo = folder / 'nfo-present.nfo'
        nfo.write_text('<movie><title>已有资料</title></movie>', encoding='utf-8')
        storage.save_tasks([self.item('nfo-present', image_output={'save_dir': str(folder)})])
        detail = self.client().get('/api/tasks/nfo-present').json()
        self.assertEqual(detail['nfo_status'], 'present')
        self.assertEqual(detail['nfo_file'], str(nfo))

    def test_detail_distinguishes_missing_nfo_from_unreadable_folder(self):
        folder = self.folder / 'nfo-missing'
        folder.mkdir()
        client = self.client()
        storage.save_tasks([self.item('nfo-missing', image_output={'save_dir': str(folder)})])
        detail = client.get('/api/tasks/nfo-missing').json()
        self.assertEqual(detail['nfo_status'], 'missing')
        self.assertNotIn('nfo_file', detail)
        storage.save_tasks([self.item('nfo-unknown', image_output={'save_dir': str(self.folder / 'unmapped')})])
        detail = client.get('/api/tasks/nfo-unknown').json()
        self.assertEqual(detail['nfo_status'], 'unknown')
        self.assertNotIn('nfo_file', detail)

    def test_detail_accepts_movie_nfo_and_case_insensitive_names(self):
        folder = self.folder / 'nfo-naming'
        folder.mkdir()
        nfo = folder / 'MOVIE.NFO'
        nfo.write_text('<movie><title>电影</title></movie>', encoding='utf-8')
        storage.save_tasks([self.item('nfo-naming', image_output={'save_dir': str(folder)})])
        detail = self.client().get('/api/tasks/nfo-naming').json()
        self.assertEqual(detail['nfo_status'], 'present')
        self.assertEqual(detail['nfo_file'], str(nfo))

    def test_multiple_unrelated_nfos_are_not_claimed_as_this_film(self):
        folder = self.folder / 'nfo-ambiguous'
        folder.mkdir()
        for name in ('other.nfo', 'another.nfo'):
            (folder / name).write_text('<movie><title>其他</title></movie>', encoding='utf-8')
        storage.save_tasks([self.item('nfo-ambiguous', image_output={'save_dir': str(folder)})])
        detail = self.client().get('/api/tasks/nfo-ambiguous').json()
        self.assertEqual(detail['nfo_status'], 'unknown')
        self.assertNotIn('nfo_file', detail)

    def test_nfo_presence_treats_unreadable_folder_as_unknown(self):
        folder = Mock()
        folder.is_dir.return_value = True
        folder.iterdir.side_effect = PermissionError('mounted folder is not readable')
        with patch.object(tasks, '_metadata_folder', return_value=folder):
            self.assertEqual(tasks._nfo_presence({'input_directory': '/video/ABC-123.mp4'}), ('unknown', ''))

    def test_detail_keeps_legacy_generated_nfo_record_after_the_file_is_gone(self):
        folder = self.folder / 'nfo-legacy'
        folder.mkdir()
        nfo = folder / 'old.nfo'
        nfo.write_text('<movie><title>旧资料</title></movie>', encoding='utf-8')
        record = self.item('nfo-legacy', image_output={'save_dir': str(folder)},
                           file_organizer={'generated_files': [str(nfo)]})
        storage.save_tasks([record])
        client = self.client()
        self.assertEqual(client.get('/api/tasks/nfo-legacy').json()['nfo_status'], 'present')
        nfo.unlink()
        detail = client.get('/api/tasks/nfo-legacy').json()
        self.assertEqual(detail['nfo_status'], 'missing')
        self.assertEqual(detail['file_organizer']['generated_files'], [str(nfo)])

    def test_detail_reports_nfo_after_task_history_is_cleared(self):
        folder = self.folder / 'nfo-catalog'
        folder.mkdir()
        (folder / 'nfo-catalog.nfo').write_text('<movie><title>影片</title></movie>', encoding='utf-8')
        storage.save_tasks([self.item('nfo-catalog', image_output={'save_dir': str(folder)})])
        client = self.client()
        self.assertEqual(client.get('/api/tasks/nfo-catalog').json()['nfo_status'], 'present')
        storage.save_tasks([])
        self.assertEqual(client.get('/api/tasks/nfo-catalog').json()['nfo_status'], 'present')

    def test_actress_group_keys_use_the_exact_trimmed_name_without_alias_merging(self):
        names = {'a': ['Alice', 'Bea & 花子'], 'b': ['Alice / 爱丽丝'], 'c': ['  Alice  '], 'd': []}
        records = []
        for record_id, actress in names.items():
            record = self.item(record_id, image_sources={'cover_urls': ['https://example.test/cover']})
            record['metadata_override'] = {'title': record_id, 'actress': actress}
            records.append(record)
        storage.save_tasks(records)
        groups = task_store.overview_groups('actress')
        self.assertEqual({group['key']: group['count'] for group in groups['groups']},
                         {'Alice': 2, 'Bea & 花子': 1, 'Alice / 爱丽丝': 1, '': 1})
        wall = tasks.list_task_summaries(20, 0, view='overview', group_by='actress', group='Bea & 花子')
        self.assertEqual([item['id'] for item in wall['items']], ['a'])
        response = self.client().get('/api/tasks/overview-groups', params={'by': 'actress'}).json()
        by_key = {group['key']: group['count'] for group in response['groups']}
        self.assertEqual(by_key, {'Alice': 2, 'Bea & 花子': 1, 'Alice / 爱丽丝': 1, '': 1})

    def test_series_group_keys_use_the_number_prefix_without_merging_similar_prefixes(self):
        values = {
            'a': ('CJOD-522', '旧系列甲', '放映室'),
            'b': ('cjod-001', '海岸系列', '北岸制作'),
            'c': ('CJODE-001', '海岸系列', '放映室'),
            'd': ('ABC2-009', '', ''),
            'e': ('123-456', '旧系列乙', '放映室'),
            'f': ('  CJOD-777  ', '海底系列', ''),
        }
        records = []
        for record_id, (dvdid, series, producer) in values.items():
            record = self.item(record_id, image_sources={'cover_urls': ['https://example.test/cover']})
            record['log_tail'] = ['JAVSP_PROGRESS ' + json.dumps({
                'stage': 'metadata', 'title': record_id, 'dvdid': dvdid,
                'series': series, 'producer': producer}, ensure_ascii=False)]
            records.append(record)
        storage.save_tasks(records)
        groups = task_store.overview_groups('series')
        self.assertEqual({group['key']: group['count'] for group in groups['groups']},
                         {'CJOD': 3, 'CJODE': 1, 'ABC': 1})
        self.assertTrue(all(group['name'] == group['key'] for group in groups['groups']))
        self.assertTrue(all(group['producer'] == '' for group in groups['groups']))
        for prefix, expected in (('CJOD', {'a', 'b', 'f'}), ('cjod', {'a', 'b', 'f'}),
                                 ('CJODE', {'c'}), ('ABC', {'d'})):
            wall = tasks.list_task_summaries(20, 0, view='overview', group_by='series', group=prefix)
            self.assertEqual({item['id'] for item in wall['items']}, expected)
        self.assertEqual(tasks.list_task_summaries(
            20, 0, view='overview', group_by='series', group='CJODX')['items'], [])
        response = self.client().get('/api/tasks/overview-groups', params={
            'by': 'series', 'group': 'CJOD'}).json()
        self.assertEqual([(group['key'], group['count']) for group in response['groups']], [('CJOD', 3)])
        # The rule is a presentation/grouping rule; raw NFO/log series stays untouched.
        metadata = self.client().get('/api/tasks/a').json()['progress']['metadata']
        self.assertEqual(metadata['series'], '旧系列甲')

    def test_recovery_only_changes_interrupted_records(self):
        task_store.upsert_many([self.item('done'), self.item('interrupted', status='running')])
        with patch.object(tasks, '_enqueue_task') as enqueue:
            self.assertEqual(tasks.recover_interrupted_tasks(), 1)
            self.assertEqual(enqueue.call_args.args[0]['id'], 'interrupted')
        self.assertEqual(storage.get_task_record('done')['status'], 'succeeded')
        self.assertEqual(storage.get_task_record('interrupted')['status'], 'queued')
        self.assertNotIn('done', tasks._logs)

    def test_recovery_idempotency_is_scoped_to_each_task_store(self):
        with patch.object(tasks, '_enqueue_task') as enqueue:
            task_store.upsert_many([self.item('interrupted', status='running')])
            self.assertEqual(tasks.recover_interrupted_tasks(), 1)
            # A second restart in the same store must not enqueue the task again.
            self.assertEqual(tasks.recover_interrupted_tasks(), 0)
            self.assertEqual(enqueue.call_count, 1)
            # The same ID in another data directory is a different interrupted task.
            with patch.object(storage, 'TASKS_DB_FILE', self.folder / 'other-state' / 'tasks.db'):
                task_store.upsert_many([self.item('interrupted', status='running')])
                self.assertEqual(tasks.recover_interrupted_tasks(), 1)
            self.assertEqual(enqueue.call_count, 2)


if __name__ == '__main__':
    unittest.main()
