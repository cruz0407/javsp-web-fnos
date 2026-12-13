import copy
import io
import json
import unittest

import requests
from pathlib import Path
from unittest.mock import patch
from PIL import Image

from javsp_web import library, media, storage, tasks
from scripts.sync_gfriends import catalog_from_tree
from tests import test_media
from tests import test_task_store


class CatalogTests(unittest.TestCase):
    response = test_media.MediaTests.response
    def setUp(self):
        test_media.MediaTests.setUp(self)
        media.clear_catalog_cache()
        self.addCleanup(media.clear_catalog_cache)

    def test_movie_pagination_and_selection_include_unscraped_films(self):
        libraries = [{'id': 'movies', 'name': 'Movies', 'locations': []}, {'id': 'unbound', 'name': 'Other', 'locations': []}]
        def upstream(url, **kwargs):
            offset = kwargs['params']['StartIndex']
            batch = [{'Id': str(i), 'Name': f'ABC-{i:04}', 'Path': f'/media/ABC-{i:04}/video.mkv',
                      'ImageTags': {'Primary': 'tag'}, 'People': [{'Type': 'Actor', 'Name': 'Alice'}]} for i in range(offset, min(offset + 1000, 1003))]
            return self.response({'Items': batch, 'TotalRecordCount': 1003})
        with patch.object(media, 'list_media_servers', return_value=[self.server]), \
             patch.object(media, 'list_media_libraries', return_value=libraries), patch.object(media.requests, 'get', side_effect=upstream) as get:
            movies, errors = media.catalog_movies()
            self.assertEqual(len(movies), 1003)
            self.assertEqual(errors, [])
            self.assertEqual(movies[0]['progress']['metadata']['actress'], ['Alice'])
            self.assertEqual(movies[0]['cover_count'], 1)
            self.assertEqual(media.catalog_movies()[0], movies)
            self.assertEqual(get.call_count, 2)
            self.assertTrue(all(call.kwargs['params']['ParentId'] == 'movies' for call in get.call_args_list))

    def test_identifier_fallback_with_different_container_paths(self):
        libraries = [{'id': 'movies', 'name': 'Movies', 'locations': ['/server/movies']}]
        with patch.object(media, 'list_media_servers', return_value=[self.server]), patch.object(media, 'list_path_mappings', return_value=[]), \
             patch.object(media, 'list_media_libraries', return_value=libraries), \
             patch.object(media.requests, 'get', side_effect=[self.response({'Items': [{'Id': '42', 'Path': '/server/movies/ABC123.mkv'}]}), self.response({'Id': 'real'})]):
            result = media.playback_links({'input_directory': '/container/output/ABC-123', 'progress': {'metadata': {'dvdid': 'ABC-123'}}})
            self.assertIn('id=42', result[0]['url'])

    def test_media_reference_plays_without_filename_or_path_matching(self):
        libraries = [{'id': 'movies', 'name': 'Movies', 'locations': []}]
        task = {'media_reference': {'server_id': self.server['id'], 'library_id': 'movies', 'item_id': '42'}, 'input_directory': '/arbitrary.mkv'}
        with patch.object(media, 'list_media_servers', return_value=[self.server]), patch.object(media, 'list_path_mappings', return_value=[]), \
             patch.object(media, 'list_media_libraries', return_value=libraries), patch.object(media.requests, 'get', return_value=self.response({'Id': 'real'})) as get:
            self.assertIn('id=42', media.playback_links(task)[0]['url'])
            self.assertEqual(get.call_count, 1)

    def test_failed_catalog_read_exposes_error_instead_of_silent_empty(self):
        with patch.object(media, 'list_media_servers', return_value=[self.server]), patch.object(media, 'list_media_libraries', side_effect=requests.ConnectionError()):
            movies, errors = media.catalog_movies()
            self.assertEqual(movies, [])
            self.assertIn('Cinema', errors[0])

    def test_unreachable_media_server_keeps_local_film_and_exposes_warning(self):
        storage.save_tasks([{'id': 'local-only', 'created_at': '2026-09-23T12:00:00+00:00',
                             'status': 'succeeded', 'input_directory': '/media/local-only.mp4',
                             'file_name': 'local-only', 'size_bytes': 1024,
                             'log_tail': ['JAVSP_PROGRESS ' + json.dumps(
                                 {'stage': 'metadata', 'title': 'local-only', 'dvdid': 'ABC-123'})]}])
        libraries = [{'key': 'local-config-id:movies', 'name': 'Movies',
                      'server': 'Cinema', 'roots': ['/media/movies']}]
        with patch.object(media, 'list_media_servers', return_value=[self.server]), \
             patch.object(media, 'list_media_libraries', side_effect=requests.ConnectionError('down')), \
             patch.object(media, 'list_path_mappings', return_value=[]):
            page = library.overview_page(24, 0, libraries)
        self.assertIn('local-only', [item['id'] for item in page['items']])
        self.assertEqual(len(page['warnings']), 1)
        self.assertIn('Cinema', page['warnings'][0])


class LibraryIntegrationTests(unittest.TestCase):
    setUp = test_task_store.TaskStoreTests.setUp
    item = test_task_store.TaskStoreTests.item
    def test_local_film_survives_clearing_task_history(self):
        storage.save_tasks([self.item()])
        with patch.object(media, 'catalog_movies', return_value=([], [])):
            before = library.overview_page(24, 0, [])['items']
            self.assertEqual(len(before), 1)
            storage.save_tasks([])
            self.assertEqual(library.overview_page(24, 0, [])['items'], before)
            from fastapi import Response
            from javsp_web.server import task
            detail = task(before[0]['id'], Response(), {})
            self.assertEqual(detail['progress']['metadata'], before[0]['progress']['metadata'])

    def test_media_series_groups_use_the_number_prefix_and_do_not_merge_similar_prefixes(self):
        def film(film_id, dvdid, series, producer):
            return {'id': f'media-{film_id}', 'task_type': 'media', 'title': film_id, 'cover_count': 0,
                    'library_keys': ['s:l'], 'progress': {'metadata': {
                        'dvdid': dvdid, 'series': series, 'producer': producer}}}
        films = [film('1', 'CJOD-522', '海岸系列', '放映室'),
                 film('2', 'cjod-001', '北岸系列', '北岸制作'),
                 film('3', 'CJODE-001', '海岸系列', '放映室'),
                 film('4', 'ABC2-009', '', ''),
                 film('5', '123-456', '旧系列', '放映室'),
                 film('6', '  CJOD-777  ', '海底系列', ''),
                 {'id': 'media-7', 'task_type': 'media', 'title': 'missing', 'cover_count': 0,
                  'library_keys': ['s:l'], 'progress': {'metadata': {'producer': '放映室'}}}]
        with patch.object(media, 'catalog_movies', return_value=(films, [])):
            groups = library.overview_groups('series', 0, 12, '', [])
            exact = library.overview_groups('series', 0, 12, '', [], group='CJOD')
            lower = library.overview_groups('series', 0, 12, '', [], group='cjod')
            page = library.overview_page(24, 0, [], group_by='series', group='CJOD')
            lower_page = library.overview_page(24, 0, [], group_by='series', group='cjod')
            similar_page = library.overview_page(24, 0, [], group_by='series', group='CJODE')
            empty_page = library.overview_page(24, 0, [], group_by='series', group='CJODX')
        self.assertEqual({(group['name'], group['producer']): group['count'] for group in groups['groups']},
                         {('CJOD', ''): 3, ('CJODE', ''): 1, ('ABC', ''): 1})
        self.assertEqual((exact['total'], exact['groups'][0]['count']), (1, 3))
        self.assertEqual((lower['total'], lower['groups'][0]['count']), (1, 3))
        self.assertEqual({item['id'] for item in page['items']}, {'media-1', 'media-2', 'media-6'})
        self.assertEqual({item['id'] for item in lower_page['items']}, {'media-1', 'media-2', 'media-6'})
        self.assertEqual(similar_page['total'], 1)
        self.assertEqual(empty_page['total'], 0)

    def test_deleted_video_disappears_from_local_library_totals(self):
        from types import SimpleNamespace
        from javsp_web import task_store

        for name in ('IPZ-921', 'ABC-123'):
            folder = self.folder / name
            folder.mkdir()
            video = folder / f'{name}.mp4'
            video.touch()
            task_store.catalog_discovery({'id': name, 'input_directory': str(video),
                'progress': {'output': {'save_dir': str(folder)}, 'metadata': {'dvdid': name}}})
        settings = SimpleNamespace(media_dirs=[str(self.folder)])
        with patch('javsp_web.fnos_bridge.manager.manager.settings', return_value=settings), \
             patch.object(media, 'catalog_movies', return_value=([], [])):
            self.assertEqual(library.overview_page(24, 0, [])['total'], 2)
            (self.folder / 'IPZ-921' / 'IPZ-921.mp4').unlink()
            page = library.overview_page(24, 0, [])
            self.assertEqual(page['total'], 1)
            self.assertEqual(page['items'][0]['id'], 'ABC-123')
            self.assertEqual(library.overview_groups('all', 0, 12, '', [])['all']['count'], 1)
            self.assertIsNone(task_store.catalog_detail('IPZ-921'))
            self.assertIsNotNone(task_store.catalog_detail('ABC-123'))

    def test_duplicate_library_records_dedupe_on_read_without_losing_detail(self):
        from types import SimpleNamespace
        from javsp_web import task_store

        video = self.folder / 'ABC-123.mp4'
        video.touch()
        record = {'status': 'succeeded', 'input_directory': str(video), 'input_files': [str(video)],
                  'progress': {'output': {'save_dir': str(self.folder)},
                               'metadata': {'dvdid': 'ABC-123'}}}
        for film_id in ('indexed-duplicate', 'scrape'):
            task_store.catalog_discovery({'id': film_id, **record})
        settings = SimpleNamespace(media_dirs=[str(self.folder)])
        with patch('javsp_web.fnos_bridge.manager.manager.settings', return_value=settings), \
             patch.object(media, 'catalog_movies', return_value=([], [])):
            page = library.overview_page(24, 0, [])
        self.assertEqual(page['total'], 1)
        self.assertEqual(set(page['items'][0]['task_ids']), {'indexed-duplicate', 'scrape'})
        self.assertIsNotNone(task_store.catalog_detail('indexed-duplicate'))
        self.assertIsNotNone(task_store.catalog_detail('scrape'))

    def test_indexed_scan_at_original_path_merges_with_organized_task(self):
        from types import SimpleNamespace
        from javsp_web import task_store

        incoming = self.folder / 'incoming'
        incoming.mkdir()
        original = incoming / 'ABC-123.mp4'
        original.touch()
        folder = self.folder / 'media' / 'ABC-123'
        folder.mkdir(parents=True)
        organized = folder / 'ABC-123.mp4'
        organized.touch()
        logs = [self.item()['log_tail'][0],
                'JAVSP_PROGRESS ' + json.dumps({'stage': 'output', 'save_dir': str(folder)})]
        task = self.item('scrape',
                         file_organizer={'original_files': [str(original)], 'organized_files': [str(organized)]})
        task['input_directory'] = str(original)
        task['log_tail'] = logs
        task_store.upsert(task)
        task_store.catalog_discovery({'id': 'indexed-scan', 'status': 'succeeded',
                                      'input_directory': str(original), 'input_files': [str(original)],
                                      'progress': {'output': {'save_dir': str(folder)},
                                                   'metadata': {'dvdid': 'ABC-123'}}})
        settings = SimpleNamespace(media_dirs=[str(self.folder)])
        with patch('javsp_web.fnos_bridge.manager.manager.settings', return_value=settings), \
             patch.object(media, 'catalog_movies', return_value=([], [])):
            page = library.overview_page(24, 0, [])
        self.assertEqual(page['total'], 1)
        self.assertEqual(set(page['items'][0]['task_ids']), {'scrape', 'indexed-scan'})
        self.assertIsNotNone(task_store.catalog_detail('indexed-scan'))
        self.assertIsNotNone(task_store.catalog_detail('scrape'))

    def test_completed_scrape_persists_stills_without_progress_events(self):
        from javsp_web import task_store

        gallery = self.folder / 'extrafanart'
        gallery.mkdir()
        Image.new('RGB', (32, 48), 'blue').save(gallery / '0.jpg')
        task_store.upsert(self.item(status='succeeded', image_output={
            'save_dir': str(self.folder), 'fanart_file': str(self.folder / 'fanart.jpg'),
        }))
        self.assertEqual(task_store.summaries()[0]['fanart_count'], 1)
        self.assertEqual(task_store.record('one', logs=False)['fanart_count'], 1)
        self.assertEqual(task_store.catalog_detail('one')['fanart_count'], 1)

    def test_indexed_film_serves_existing_stills_without_task_history(self):
        from javsp_web import task_store

        film = self.folder / 'ABC-123.mp4'
        gallery = self.folder / 'extrafanart'
        gallery.mkdir()
        still = gallery / '0.jpg'
        Image.new('RGB', (32, 48), 'blue').save(still)
        (self.folder / 'ABC-123.zh.srt').write_text('subtitle', encoding='utf-8')
        task_store.catalog_discovery({'id': 'indexed-gallery', 'status': 'succeeded',
            'input_directory': str(film), 'fanart_count': 0,
            'progress': {'output': {'save_dir': str(self.folder)}}})
        detail = tasks.get_task('indexed-gallery')
        self.assertEqual(detail['fanart_count'], 1)
        self.assertEqual(tasks.get_fanart_path('indexed-gallery', 0), still)
        self.assertEqual(detail['subtitle_files'], ['ABC-123.zh.srt'])
        self.assertEqual(task_store.catalog_detail('indexed-gallery')['fanart_count'], 1)


    def test_catalog_repair_and_deletion_work_after_task_history_is_cleared(self):
        from javsp_web import task_store

        film = str(self.folder / 'ABC-123.mp4')
        for film_id in ('indexed-duplicate', 'scrape'):
            task_store.catalog_discovery({'id': film_id, 'input_directory': film, 'input_files': [film],
                'progress': {'output': {'save_dir': str(self.folder)}, 'metadata': {'dvdid': 'ABC-123'}}})
        self.assertEqual(task_store.repair_catalog(), 1)
        self.assertEqual(task_store.repair_catalog(), 0)
        self.assertEqual(task_store.delete_catalog_entries(['scrape']), 1)
        self.assertEqual(task_store.catalog()['items'], [])

    def test_catalog_counts_and_prefix_filters_with_no_scrape_history(self):
        libraries = [{'key': 's:l', 'name': 'Movies', 'roots': []}]
        film = {'id': 'media-42', 'title': 'A film', 'cover_count': 0, 'library_keys': ['s:l'],
                'progress': {'metadata': {'dvdid': 'SSIS-123', 'producer': 'Not the prefix', 'actress': ['Alice']}}}
        with patch.object(media, 'catalog_movies', return_value=([film], [])):
            groups = library.overview_groups('library', 0, 12, '', libraries)
            self.assertEqual(groups['groups'][0]['count'], 1)
            groups = library.overview_groups('producer', 0, 12, '', libraries)
            self.assertEqual(groups['groups'][0]['name'], 'SSIS')
            self.assertEqual(library.overview_page(24, 0, libraries, group_by='producer', group='SSIS')['total'], 1)
            self.assertEqual(library.overview_page(24, 0, libraries, group_by='library', group='s:l')['total'], 1)

    def test_overview_drops_a_video_deleted_after_the_collection_was_cached(self):
        import importlib
        from types import SimpleNamespace
        from javsp_web import task_store

        video = self.folder / 'ABC-123.mp4'
        video.write_bytes(b'x')
        for film_id in ('indexed-one', 'indexed-two'):
            task_store.catalog_discovery({'id': film_id, 'status': 'succeeded', 'input_directory': str(video),
                'input_files': [str(video)], 'progress': {'output': {'save_dir': str(self.folder)},
                'metadata': {'dvdid': 'ABC-123'}}})
        bridge = importlib.import_module('javsp_web.fnos_bridge.manager')
        with patch.object(bridge.manager, 'settings', return_value=SimpleNamespace(media_dirs=[str(self.folder)])):
            self.assertEqual(library.overview_page(24, 0, [])['total'], 1)
            # Second request is served from the cached collection.
            self.assertEqual(library.overview_page(24, 0, [])['total'], 1)
            video.unlink()
            self.assertEqual(library.overview_page(24, 0, [])['total'], 0)
        self.assertEqual(task_store.catalog()['items'], [])

    def test_artwork_add_replace_remove_updates_counts_and_keeps_backups(self):
        self.folder.joinpath('movie').mkdir()
        storage.save_tasks([self.item(image_output={'save_dir': str(self.folder / 'movie')})])
        buffer = io.BytesIO()
        Image.new('RGB', (30, 40), 'red').save(buffer, 'PNG')
        content = buffer.getvalue()
        for kind, getter, count in [('cover', tasks.get_cover_path, 'cover_count'), ('fanart', tasks.get_fanart_path, 'fanart_count')]:
            tasks.edit_task_artwork('one', kind, -1, content)
            first = getter('one', 0)
            self.assertTrue(first.is_file())
            tasks.edit_task_artwork('one', kind, 0, content)
            self.assertEqual(tasks.get_task('one')[count], 1)
            self.assertEqual(tasks.list_task_summaries(24)['items'][0][count], 1)
            tasks.edit_task_artwork('one', kind, 0, delete=True)
            self.assertIsNone(getter('one', 0))
            self.assertEqual(tasks.get_task('one')[count], 0)
            self.assertTrue(list(first.parent.joinpath('.javsp-artwork-backup').glob('*')))
        self.assertEqual(library.overview_page(24, 0, [])['total'], 1)

    def test_removing_replacement_cover_does_not_count_preserved_original(self):
        folder = self.folder / 'movie'
        folder.mkdir()
        original = folder / 'poster.png'
        Image.new('RGB', (30, 40), 'red').save(original)
        storage.save_tasks([self.item(image_output={
            'save_dir': str(folder), 'poster_file': str(original), 'fanart_file': str(folder / 'fanart.jpg'),
        })])
        with io.BytesIO() as replacement:
            Image.new('RGB', (42, 60), 'blue').save(replacement, 'PNG')
            tasks.edit_task_artwork('one', 'cover', 0, replacement.getvalue())
        with Image.open(tasks.get_cover_path('one', 0)) as image:
            self.assertEqual(image.size, (42, 60))
        tasks.edit_task_artwork('one', 'cover', 0, delete=True)
        self.assertTrue(original.is_file())
        self.assertIsNone(tasks.get_cover_path('one', 0))
        self.assertEqual(tasks.get_task('one')['cover_count'], 0)
        self.assertEqual(tasks.list_task_summaries(24)['items'][0]['cover_count'], 0)


class OverviewDeduplicationTests(unittest.TestCase):
    def film(self, id, folder, source=None, identifier='ABC-123', created='2026-10-19'):
        film = {'id': id, 'created_at': created, 'status': 'succeeded', 'cover_count': 1,
                'progress': {'metadata': {'dvdid': identifier}, 'output': {'save_dir': folder}}}
        if source:
            film.update(input_directory=source, preset_id='p', task_ids=[id])
        else:
            film.update(task_type='media', library_keys=['server:movies'],
                        media_reference={'server_id': 'server', 'library_id': 'movies', 'item_id': id})
        return film

    def record(self, id, folder, path, identifier, task_type='', created='2026-10-19', original=None):
        item = {'id': id, 'created_at': created, 'status': 'succeeded', 'cover_count': 1,
                'input_directory': path, 'progress': {'metadata': {'dvdid': identifier},
                                                       'output': {'save_dir': folder}}}
        item['_video_paths'] = [path] if path else []
        item['_original_paths'] = [original] if original else []
        if task_type:
            item['task_type'] = task_type
        return item

    def remote(self, id, path, identifier, folder=None):
        return {'id': id, 'created_at': '2026-10-19', 'status': 'succeeded', 'cover_count': 1,
                'task_type': 'media', 'input_directory': path,
                'media_reference': {'server_id': 'server', 'library_id': 'movies', 'item_id': id},
                'library_keys': ['server:movies'],
                'progress': {'metadata': {'dvdid': identifier},
                             'output': {'save_dir': path.rsplit('/', 1)[0] if folder is None else folder}}}

    def apply(self, local, remote, mappings=None):
        with patch.object(library.task_store, 'catalog', return_value={'items': local, 'metrics': {'total': 7}}), \
             patch.object(library.media, 'catalog_movies', return_value=(remote, [])), \
             patch.object(library.media, 'list_path_mappings', return_value=mappings or []), \
             patch.object(library, '_available_local_items', side_effect=lambda items, deleted: iter(items)):
            return library._collection([])

    def test_seventy_six_films_plus_fifty_five_duplicate_records_show_seventy_six(self):
        local, remote, extras = [], [], []
        for index in range(76):
            identifier = f'ABC-{index + 1:03}'
            folder = f'/video/movies/cat/{identifier}'
            path = f'{folder}/{identifier}.mp4'
            original = f'/download/{identifier}/{identifier}.mp4' if index < 10 else None
            local.append(self.record(f'film-{index + 1}', folder, path, identifier, original=original))
        for index in range(10):  # indexed raw-path records for films already organized
            identifier = f'ABC-{index + 1:03}'
            local.append(self.record(f'indexed-{index}', f'/download/{identifier}',
                                     f'/download/{identifier}/{identifier}.mp4', identifier))
            extras.append(f'indexed-{index}')
        for index in range(10, 22):  # repeated scrape of the same concrete file
            identifier = f'ABC-{index + 1:03}'
            folder = f'/video/movies/cat/{identifier}'
            rescrape = self.record(f'rescrape-{index}', folder, f'{folder}/{identifier}.mp4', identifier)
            rescrape.update(input_directory=f'/download/{identifier}-again/{identifier}.mp4', preset_id='again')
            local.append(rescrape)
            extras.append(f'rescrape-{index}')
        for index in range(22, 27):  # plot-only copy task pointing at the film
            identifier = f'ABC-{index + 1:03}'
            folder = f'/video/movies/cat/{identifier}'
            local.append(self.record(f'copy-{index}', '', f'{folder}/{identifier}.mp4', identifier, 'copy'))
            extras.append(f'copy-{index}')
        for index in range(27, 32):  # legacy copy task with task history only
            local.append(self.record(f'copy-{index}', '', '', f'ABC-{index + 1:03}', 'copy'))
            extras.append(f'copy-{index}')
        for index in range(32, 36):  # artwork repair pointing at the film
            identifier = f'ABC-{index + 1:03}'
            folder = f'/video/movies/cat/{identifier}'
            local.append(self.record(f'repair-{index}', folder, f'{folder}/{identifier}.mp4', '', 'artwork_repair'))
            extras.append(f'repair-{index}')
        for index in range(36, 40):  # legacy repair task with no video identity
            local.append(self.record(f'repair-{index}', f'/video/movies/cat/ABC-{index + 1:03}', '', '', 'artwork_repair'))
            extras.append(f'repair-{index}')
        for index in range(40, 50):  # one media-server item per local film
            identifier = f'ABC-{index + 1:03}'
            remote.append(self.remote(f'media-{index}', f'/media/movies/cat/{identifier}/{identifier}.mp4', identifier, folder=''))
            extras.append(f'media-{index}')
        for index in range(40, 45):  # the same media file returned again as a second item
            identifier = f'ABC-{index + 1:03}'
            remote.append(self.remote(f'media-{index}b', f'/media/movies/cat/{identifier}/{identifier}.mp4', identifier, folder=''))
            extras.append(f'media-{index}b')
        self.assertEqual(len(local) + len(remote), 131)
        self.assertEqual(len(set(extras)), 55)
        libraries = [{'key': 'server:movies', 'name': 'Movies', 'roots': ['/video']}]
        with patch.object(library.task_store, 'catalog', return_value={'items': local, 'metrics': {}}), \
             patch.object(library.media, 'catalog_movies', return_value=(remote, [])), \
             patch.object(library.media, 'list_path_mappings',
                          return_value=[{'source_path': '/media', 'target_path': '/video'}]), \
             patch.object(library, '_available_local_items', side_effect=lambda items, deleted: iter(items)), \
             patch.object(library, '_collection_rules', return_value={}), \
             patch('javsp_web.collection.enrich_items', side_effect=lambda items, rules=None: items):
            items, _, _ = library._collection([])
            page = library.overview_page(100, 0, libraries)
            first = library.overview_page(12, 0, libraries)
            last = library.overview_page(12, 72, libraries)
            searched = library.overview_page(100, 0, libraries, query='ABC-007')
            grouped = library.overview_page(100, 0, libraries, group_by='library', group='server:movies')
            groups = library.overview_groups('all', 0, 12, '', libraries)
            library_groups = library.overview_groups('library', 0, 12, '', libraries)
        self.assertEqual(len(items), 76)
        self.assertEqual(page['total'], 76)
        self.assertEqual(len(page['items']), 76)
        self.assertEqual((first['total'], len(first['items']), first['offset']), (76, 12, 0))
        self.assertEqual((last['total'], len(last['items']), last['offset']), (76, 4, 72))
        self.assertEqual(searched['total'], 1)
        self.assertEqual(grouped['total'], 76)
        self.assertEqual(groups['all']['count'], 76)
        self.assertEqual(library_groups['groups'][0]['count'], 76)
        merged = next(item for item in page['items'] if item['id'] == 'film-1')
        self.assertIn('indexed-0', merged['task_ids'])

    def test_same_number_with_different_files_stays_two_versions(self):
        first = self.record('first', '/video/movies/cat/ABC-123', '/video/movies/cat/ABC-123/ABC-123.mp4',
                            'ABC-123', original='/download/ABC-123.mp4')
        second = self.record('second', '/video/movies/cat/ABC-123', '/video/movies/cat/ABC-123/ABC-123-cd2.mp4',
                             'ABC-123', original='/download/ABC-123-cd2.mp4')
        items, _, _ = self.apply([first, second], [])
        self.assertEqual(len(items), 2)
        self.assertEqual({item['id'] for item in items}, {'first', 'second'})

    def test_same_number_in_different_folders_with_different_sources_stays_two_versions(self):
        first = self.record('first', '/video/movies/one/ABC-123', '/video/movies/one/ABC-123/ABC-123.mp4',
                            'ABC-123', original='/download/a/ABC-123.mp4')
        second = self.record('second', '/video/movies/two/ABC-123', '/video/movies/two/ABC-123/ABC-123.mp4',
                             'ABC-123', original='/download/b/ABC-123.mp4')
        items, _, _ = self.apply([first, second], [])
        self.assertEqual(len(items), 2)

    def test_same_path_duplicate_records_merge_to_one(self):
        first = self.record('first', '/video/movies/cat/ABC-123', '/video/movies/cat/ABC-123/ABC-123.mp4', 'ABC-123')
        second = self.record('second', '/video/movies/cat/ABC-123', '/video/movies/cat/ABC-123/ABC-123.mp4', 'ABC-123')
        items, _, _ = self.apply([first, second], [])
        self.assertEqual(len(items), 1)
        self.assertEqual(set(items[0]['task_ids']), {'first', 'second'})

    def test_media_item_and_task_record_for_the_same_file_count_once(self):
        local = self.record('task', '/video/movies/cat/ABC-123', '/video/movies/cat/ABC-123/ABC-123.mp4', 'ABC-123')
        movie = self.remote('media', '/media/movies/cat/ABC-123/ABC-123.mp4', 'ABC-123')
        items, _, _ = self.apply([local], [movie], [{'source_path': '/media', 'target_path': '/video'}])
        self.assertEqual(len(items), 1)
        self.assertEqual(items[0]['id'], 'task')
        self.assertEqual(items[0]['media_reference']['item_id'], 'media')
        self.assertEqual(items[0]['task_ids'], ['task'])

    def test_media_item_matches_the_version_with_its_exact_file(self):
        first = self.record('first', '/video/movies/cat/ABC-123', '/video/movies/cat/ABC-123/ABC-123.mp4', 'ABC-123')
        second = self.record('second', '/video/movies/cat/ABC-123', '/video/movies/cat/ABC-123/ABC-123-cd2.mp4', 'ABC-123')
        movie = self.remote('media', '/media/movies/cat/ABC-123/ABC-123-cd2.mp4', 'ABC-123')
        items, _, _ = self.apply([first, second], [movie], [{'source_path': '/media', 'target_path': '/video'}])
        self.assertEqual(len(items), 2)
        merged = next(item for item in items if item.get('media_reference'))
        self.assertEqual(merged['id'], 'second')

    def test_legacy_records_without_files_keep_the_existing_mount_prefix_merge(self):
        local = self.film('scrape', '/video/movies/category/ABC-123', '/download/ABC-123.strm')
        remote = self.film('media', '/media/movies/category/ABC-123')
        self.assertEqual(len(self.collect([local], [remote])), 1)

    def collect(self, local, remote, mappings=None):
        self.local_before = copy.deepcopy(local)
        self.remote_before = copy.deepcopy(remote)
        with patch.object(library.task_store, 'catalog', return_value={'items': local, 'metrics': {'total': 7}}), \
             patch.object(library.media, 'catalog_movies', return_value=(remote, [])), \
             patch.object(library.media, 'list_path_mappings', return_value=mappings or []):
            result = library._collection([])
        self.assertEqual(local, self.local_before)
        self.assertEqual(remote, self.remote_before)
        return result[0]

    def test_mount_prefix_only_difference_merges_history_with_media(self):
        local = self.film('scrape', '/video/movies/category/ABC-123', '/download/ABC-123.strm')
        remote = self.film('media', '/media/movies/category/ABC-123')
        items = self.collect([local], [remote])
        self.assertEqual(len(items), 1)
        self.assertEqual(items[0]['id'], 'scrape')
        self.assertEqual(items[0]['media_reference']['item_id'], 'media')
        self.assertEqual(items[0]['library_keys'], ['server:movies'])

    def test_same_source_title_and_fc2_alias_changes_keep_one_card_and_all_history(self):
        new = self.film('new', '/video/movies/category/FC2-1234567-new title', '/download/same.strm', 'FC2-1234567')
        old = self.film('old', '/video/movies/category/FC2-PPV-1234567-old title', '/download/same.strm', 'FC2-PPV-1234567', '2026-10-18')
        old['task_ids'] = ['old', 'older']
        movies = [self.film('new-media', '/media/movies/category/FC2-1234567-new title', identifier='FC2-1234567'),
                  self.film('old-media', '/media/movies/category/FC2-PPV-1234567-old title', identifier='FC2-1234567')]
        items = self.collect([new, old], movies)
        self.assertEqual(len(items), 1)
        self.assertEqual(items[0]['id'], 'new')
        self.assertEqual(set(items[0]['task_ids']), {'new', 'old', 'older'})
        self.assertEqual(len(items[0]['media_references']), 2)

    def test_different_sources_categories_presets_and_identifiers_stay_separate(self):
        a = self.film('a', '/video/movies/one/ABC-123', '/download/a.strm')
        b = self.film('b', '/video/movies/two/ABC-123', '/download/b.strm')
        c = self.film('c', '/media/movies/three/ABC-123')
        self.assertEqual(len(self.collect([a,b], [c])), 3)
        b['input_directory'] = a['input_directory']; b['preset_id'] = 'other'
        self.assertEqual(len(self.collect([a,b], [])), 2)
        remote = self.film('different', '/media/movies/one/ABC-123', identifier='OTHER-123')
        self.assertEqual(len(self.collect([a], [remote])), 2)

    def test_ambiguous_relative_path_and_multiple_servers_do_not_collapse_editions(self):
        a = self.film('a', '/disk1/movies/category/ABC-123', '/download/a.strm')
        b = self.film('b', '/disk2/movies/category/ABC-123', '/download/b.strm')
        remote = self.film('media', '/media/movies/category/ABC-123')
        self.assertEqual(len(self.collect([a,b], [remote])), 3)
        other = copy.deepcopy(remote); other['id'] = 'other'; other['media_reference']['server_id'] = 'other'
        self.assertEqual(len(self.collect([a], [remote,other])), 2)

    def test_overlapping_explicit_mappings_do_not_count_one_match_twice(self):
        local = self.film('a', '/video/movies/category/ABC-123', '/download/a.strm')
        remote = self.film('media', '/video/movies/category/ABC-123')
        mappings = [{'source_path':'/video', 'target_path':'/video'}]
        self.assertEqual(len(self.collect([local], [remote], mappings)), 1)

    def test_different_media_items_in_one_folder_are_kept(self):
        local = self.film('local', '/video/movies/category/ABC-123', '/download/ABC-123.strm')
        first = self.film('part-one', '/media/movies/category/ABC-123')
        second = self.film('part-two', '/media/movies/category/ABC-123')
        self.assertEqual(len(self.collect([local], [first, second])), 2)

    def test_same_source_with_different_output_parent_remains_separate(self):
        a = self.film('a', '/video/movies/one/ABC-123', '/download/ABC-123.strm')
        b = self.film('b', '/video/movies/two/ABC-123', '/download/ABC-123.strm')
        self.assertEqual(len(self.collect([a,b], [])), 2)

    def test_merge_happens_before_paging_and_updates_library_counts(self):
        local = self.film('scrape', '/video/movies/category/ABC-123', '/download/ABC-123.strm')
        remote = self.film('media', '/media/movies/category/ABC-123')
        with patch.object(library.task_store, 'catalog', return_value={'items':[local], 'metrics':{}}), \
             patch.object(library.media, 'catalog_movies', return_value=([remote], [])), \
             patch.object(library.media, 'list_path_mappings', return_value=[]):
            page = library.overview_page(1, 0, [], group_by='library', group='server:movies')
            groups = library.overview_groups('all', 0, 12, '', [])
        self.assertEqual(page['total'], 1)
        self.assertEqual(len(page['items']), 1)
        self.assertEqual(groups['all']['count'], 1)

    def test_duplicate_remote_item_from_overlapping_libraries_merges_library_keys(self):
        a = self.film('a', '/media/movies/category/ABC-123')
        b = copy.deepcopy(a); b['id'] = 'b'; b['library_keys'] = ['server:other']; b['media_reference']['library_id'] = 'other'
        items = self.collect([], [a,b])
        self.assertEqual(len(items), 1)
        self.assertEqual(set(items[0]['library_keys']), {'server:movies','server:other'})


class GfriendsTests(unittest.TestCase):
    def test_actress_scope_pages_full_directory_with_counts_outside_current_page(self):
        films = [{'id':'f1','progress':{'metadata':{'actress':['Zelda']}}}]
        catalog = {'a':{'id':'a','name':'Alice','source':'gfriends'},
                   'z':{'id':'z','name':'Zelda','source':'gfriends'}}
        entry = library._Collection(films, [], (None,))
        with patch.object(library, '_collection_entry', return_value=(entry, {})), \
             patch('javsp_web.library.avatar_directory', return_value=catalog, create=True):
            first = library.overview_groups('actress', 0, 1, '', [], actress_scope='all')
            second = library.overview_groups('actress', 1, 1, '', [], actress_scope='all')
            existing = library.overview_groups('actress', 0, 12, '', [], actress_scope='existing')
        self.assertEqual(first['total'], 2)
        self.assertEqual(len(first['groups']), 1)
        self.assertEqual(first['groups'][0]['name'], 'Zelda')
        self.assertEqual(first['groups'][0]['count'], 1)
        self.assertEqual(first['groups'][0]['avatar_id'], 'z')
        self.assertEqual(second['groups'][0]['name'], 'Alice')
        self.assertEqual(second['groups'][0]['count'], 0)
        self.assertEqual([g['name'] for g in existing['groups']], ['Zelda'])

    def test_actress_directory_works_without_films_and_searches_before_paging(self):
        catalog = {name:{'id':name,'name':name,'source':'gfriends'} for name in ['Alice','Bea']}
        entry = library._Collection([], [], ())
        with patch.object(library, '_collection_entry', return_value=(entry, {})), \
             patch('javsp_web.library.avatar_directory', return_value=catalog, create=True):
            result = library.overview_groups('actress', 0, 1, 'bea', [], actress_scope='all')
        self.assertEqual(result['total'], 1)
        self.assertEqual(result['groups'][0]['key'], 'Bea')
        self.assertEqual(result['groups'][0]['count'], 0)

    def test_aliases_use_the_highest_quality_provider_and_safe_urls(self):
        result = catalog_from_tree({'Content': {'A': {'Alice.jpg': 'Alice.jpg?t=1'}, 'Best Quality': {'Alice.jpg': 'AI-Fix-Alice.jpg?t=2', '爱丽丝.jpg': 'AI-Fix-Alice.jpg?t=2', '../bad.jpg': '../bad.jpg'}}})
        self.assertEqual(len(result), 2)
        self.assertEqual(result[0]['url'], result[1]['url'])
        self.assertIn('/Best%20Quality/AI-Fix-Alice.jpg?t=2', result[0]['url'])
        self.assertEqual(len(result[0]['id']), 16)


class LibraryAddedTimeTests(unittest.TestCase):
    """First entry is durable: later tasks may update metadata but never the order."""
    setUp = test_task_store.TaskStoreTests.setUp

    def film(self, task_id, number, when, *, task_type=None, folder=None, file_name=None):
        folder = Path(folder or self.folder / number)
        folder.mkdir(parents=True, exist_ok=True)
        video = folder / (file_name or f'{number}.mp4')
        video.touch()
        record = {
            'id': task_id, 'status': 'succeeded', 'created_at': when, 'finished_at': when,
            'input_directory': str(video), 'file_name': video.name, 'size_bytes': 1,
            'file_organizer': {'organized_files': [str(video)]},
            'log_tail': ['JAVSP_PROGRESS ' + json.dumps({'stage': 'metadata', 'title': number, 'dvdid': number}),
                         'JAVSP_PROGRESS ' + json.dumps({'stage': 'output', 'save_dir': str(folder)})],
        }
        if task_type:
            record['task_type'] = task_type
        return record

    def wall(self, **kwargs):
        from types import SimpleNamespace

        with patch.object(library.media, 'catalog_movies', return_value=([], [])), \
             patch.object(library.media, 'list_path_mappings', return_value=[]), \
             patch('javsp_web.fnos_bridge.manager.manager.settings',
                   return_value=SimpleNamespace(media_dirs=[str(self.folder)])):
            return library.overview_page(24, 0, [], **kwargs)

    def order(self, **kwargs):
        return [item['id'] for item in self.wall(**kwargs)['items']]

    def test_rescrape_preview_copy_plot_edit_cleanup_and_index_keep_entry_order(self):
        from javsp_web import task_store

        task_store.upsert(self.film('a', 'ABC-001', '2026-01-01T10:00:00+08:00'))
        task_store.upsert(self.film('b', 'ABC-002', '2026-01-02T10:00:00+08:00'))
        first = self.wall()['items']
        self.assertEqual([item['id'] for item in first], ['b', 'a'])
        self.assertEqual({item['id']: item['added_at'] for item in first},
                         {'a': '2026-01-01T10:00:00+08:00', 'b': '2026-01-02T10:00:00+08:00'})

        # Re-scrape, preview and copy of A, then a manual plot edit.
        task_store.upsert(self.film('a2', 'ABC-001', '2026-01-03T10:00:00+08:00'))
        task_store.upsert(self.film('a-preview', 'ABC-001', '2026-01-04T10:00:00+08:00', task_type='preview'))
        task_store.upsert(self.film('a-copy', 'ABC-001', '2026-01-05T10:00:00+08:00', task_type='copy'))
        self.assertTrue(task_store.update_catalog_copy('a2', {'plot': '手工简介'}))
        page = self.wall()
        self.assertEqual([item['id'] for item in page['items']], ['b', 'a2'])
        merged = page['items'][1]
        self.assertEqual(merged['added_at'], '2026-01-01T10:00:00+08:00')
        self.assertEqual(set(merged['task_ids']), {'a', 'a2', 'a-preview', 'a-copy'})
        self.assertNotEqual(merged['updated_at'], merged['added_at'])

        # A genuinely new film still sorts first.
        task_store.upsert(self.film('c', 'ABC-003', '2026-01-06T10:00:00+08:00'))
        self.assertEqual(self.order(), ['c', 'b', 'a2'])

        # Clearing task history and rebuilding the index keep entry times and order.
        storage.save_tasks([])
        self.assertEqual(self.order(), ['c', 'b', 'a2'])
        task_store.repair_catalog()
        self.assertEqual(self.order(), ['c', 'b', 'a2'])
        folder = self.folder / 'ABC-002'
        video = folder / 'ABC-002.mp4'
        task_store.catalog_discovery({'id': 'indexed-b', 'status': 'succeeded', 'input_directory': str(video),
                                      'input_files': [str(video)],
                                      'progress': {'metadata': {'dvdid': 'ABC-002'},
                                                   'output': {'save_dir': str(folder)}, 'images': {}}})
        page = self.wall()
        self.assertEqual([item['id'] for item in page['items']], ['c', 'b', 'a2'])
        self.assertEqual(page['items'][1]['added_at'], '2026-01-02T10:00:00+08:00')

    def test_same_number_on_different_files_keeps_separate_entry_times(self):
        from javsp_web import task_store

        folder = self.folder / 'ABC-009'
        task_store.upsert(self.film('first', 'ABC-009', '2026-02-01T10:00:00+08:00', folder=folder,
                                    file_name='ABC-009.mp4'))
        task_store.upsert(self.film('second', 'ABC-009', '2026-02-02T10:00:00+08:00', folder=folder,
                                    file_name='ABC-009-cd2.mp4'))
        page = self.wall()
        self.assertEqual(page['total'], 2)
        self.assertEqual(sorted(item['added_at'] for item in page['items']),
                         ['2026-02-01T10:00:00+08:00', '2026-02-02T10:00:00+08:00'])

    def test_migration_recovers_successful_records_and_never_guesses_task_creation(self):
        from javsp_web import task_store

        task_store.upsert(self.film('a', 'ABC-001', '2026-01-01T10:00:00+08:00'))
        task_store.upsert(self.film('b', 'ABC-002', '2026-01-02T10:00:00+08:00'))
        folder = self.folder / 'ABC-003'
        folder.mkdir(parents=True, exist_ok=True)
        video = folder / 'ABC-003.mp4'
        video.touch()
        task_store.catalog_discovery({'id': 'indexed-c', 'status': 'succeeded', 'input_directory': str(video),
                                      'input_files': [str(video)],
                                      'progress': {'output': {'save_dir': str(folder)}}})
        with task_store.connection() as db:
            # Restore the pre-fix database shape: durable records without entry state.
            db.execute('DELETE FROM film_added')
            db.execute("DELETE FROM task_store_meta WHERE key='film_added_v1'")
            for row in db.execute('SELECT id,summary FROM library_films').fetchall():
                summary = json.loads(row['summary'])
                summary.pop('added_at', None)
                db.execute('UPDATE library_films SET summary=? WHERE id=?',
                           (json.dumps(summary, ensure_ascii=False), row['id']))
            counts = task_store.migrate_film_added(db)
            self.assertEqual((counts['groups'], counts['recovered'], counts['unrecovered']), (3, 2, 1))
            self.assertEqual(task_store.migrate_film_added(db), counts)
            stored = dict(db.execute('SELECT film_key,added_at FROM film_added'))
            self.assertTrue(any(value for value in stored.values()))
            self.assertEqual(sum(1 for value in stored.values() if not value), 1)
        page = self.wall()
        self.assertEqual([item['id'] for item in page['items']], ['b', 'a', 'indexed-c'])
        self.assertEqual(page['items'][-1]['added_at'], '')
        with task_store.connection() as db:
            self.assertEqual(task_store.rollback_film_added(db), 2)
            self.assertEqual(db.execute('SELECT count(*) FROM film_added').fetchone()[0], 0)
            self.assertNotIn('added_at', json.loads(db.execute(
                "SELECT summary FROM library_films WHERE id='a'").fetchone()[0]))

    def test_overview_api_returns_entry_and_update_times(self):
        from types import SimpleNamespace

        from fastapi.testclient import TestClient
        from javsp_web import task_store

        task_store.upsert(self.film('a', 'ABC-001', '2026-01-01T10:00:00+08:00'))
        task_store.upsert(self.film('b', 'ABC-002', '2026-01-02T10:00:00+08:00'))
        with patch('threading.Thread.start'):
            from javsp_web import server
        self.enterContext(patch.dict(server.app.dependency_overrides,
                                     {server.current_user: lambda: {'username': 'test', 'role': 'admin'}}))
        self.enterContext(patch.object(server, 'overview_libraries', return_value=[]))
        client = TestClient(server.app)
        self.addCleanup(client.close)
        with patch.object(library.media, 'catalog_movies', return_value=([], [])), \
             patch.object(library.media, 'list_path_mappings', return_value=[]), \
             patch('javsp_web.fnos_bridge.manager.manager.settings',
                   return_value=SimpleNamespace(media_dirs=[str(self.folder)])):
            result = client.get('/api/tasks', params={'view': 'overview', 'sort': 'added_at',
                                                      'direction': 'desc', 'limit': 24}).json()
            legacy = client.get('/api/tasks', params={'view': 'overview', 'sort': 'created_at',
                                                      'direction': 'desc', 'limit': 24}).json()
        self.assertEqual([item['id'] for item in result['items']], ['b', 'a'])
        self.assertEqual(result['items'][1]['added_at'], '2026-01-01T10:00:00+08:00')
        self.assertIn('updated_at', result['items'][1])
        self.assertEqual([item['id'] for item in legacy['items']], ['b', 'a'])


if __name__ == '__main__':
    unittest.main()
