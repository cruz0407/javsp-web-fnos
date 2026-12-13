"""Behaviour locks for the merged-library request cache and its reuse rules.

The fixture keeps the real collection cache enabled (the collaborators are stable
callables for the lifetime of one fixture, exactly like the production modules),
so these tests exercise cache hits, invalidation and payload reuse rather than a
fresh build per call.
"""
import contextlib
import hashlib
import json
import threading
import time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from javsp_web import collection, library, media, task_store
from tests import test_task_store


def _film(index, root: Path):
    number = f'ABC-{index:04d}'
    video = root / f'{number}.mp4'
    return {
        'id': number,
        'task_type': 'scrape',
        'status': 'succeeded',
        'created_at': f'2026-01-{index % 28 + 1:02d}T10:00:00+08:00',
        'finished_at': f'2026-01-{index % 28 + 1:02d}T10:05:00+08:00',
        'updated_at': f'2026-02-{index % 27 + 1:02d}T11:00:00+08:00',
        'input_directory': str(video),
        'file_name': video.name,
        'size_bytes': 1024,
        'cover_count': 0,
        '_video_paths': [str(video)],
        '_original_paths': [],
        'library_keys': [],
        'progress': {'output': {'save_dir': str(root / number)}, 'metadata': {
            'dvdid': number,
            'title': f'Fixture film {number}',
            'actress': [f'Actress {index % 7:02d}'],
            'producer': f'Studio {index % 3:02d}',
            'publish_date': f'2025-{index % 12 + 1:02d}-15',
            'series': f'PRD-{index % 11:03d}',
        }},
    }


class Fixture:
    """Synthetic catalog plus media-server stub with mutable revisions."""

    def __init__(self, folder: Path, count=40):
        self.root = folder / 'library'
        self.root.mkdir(parents=True, exist_ok=True)
        self.items = [_film(index, self.root) for index in range(count)]
        for item in self.items:
            Path(item['_video_paths'][0]).touch()
        self.revision = 0
        self.movies = []
        self.errors = []
        self.mappings = []
        self.media_dirs = [str(self.root)]

    def film(self, index):
        item = _film(index, self.root)
        Path(item['_video_paths'][0]).touch()
        return item

    def add(self, index=None):
        index = len(self.items) if index is None else index
        item = self.film(index)
        self.items = [*self.items, item]
        self.revision += 1
        return item

    def remove_file(self, item):
        """External deletion: the file vanishes, the catalog record survives."""
        Path(item['_video_paths'][0]).unlink()

    def delete_entries(self, ids):
        ids = set(ids)
        self.items = [item for item in self.items if item['id'] not in ids]
        self.revision += 1
        return len(ids)

    @property
    def libraries(self):
        return [{'key': 'bench:movies', 'name': 'Bench', 'roots': [str(self.root)]}]

    @contextlib.contextmanager
    def installed(self):
        settings = lambda: SimpleNamespace(media_dirs=list(self.media_dirs))
        patches = [
            patch.object(task_store, 'catalog', lambda: {'items': list(self.items), 'metrics': {}}),
            patch.object(task_store, 'delete_catalog_entries', self.delete_entries),
            patch.object(task_store, 'catalog_revision', lambda: ('fixture', self.revision)),
            patch.object(task_store, 'catalog_metrics', lambda: {'total': len(self.items)}),
            patch.object(media, 'catalog_movies', lambda: (list(self.movies), list(self.errors))),
            patch.object(media, 'catalog_revision', lambda: self.revision),
            patch.object(media, 'list_path_mappings', lambda: list(self.mappings)),
            patch('javsp_web.fnos_bridge.manager.manager.settings', settings),
        ]
        for patcher in patches:
            patcher.start()
        original = library._COLLABORATORS
        library._COLLABORATORS = (task_store.catalog, task_store.delete_catalog_entries,
                                  task_store.catalog_revision, media.catalog_movies,
                                  media.catalog_revision, media.list_path_mappings)
        library.clear_collection_cache()
        library.reset_cache_stats()
        try:
            yield self
        finally:
            library._COLLABORATORS = original
            library.clear_collection_cache()
            for patcher in patches:
                patcher.stop()


class CacheCase(unittest.TestCase):
    setUp = test_task_store.TaskStoreTests.setUp

    @contextlib.contextmanager
    def fixture(self, count=40):
        with Fixture(self.folder, count).installed() as fixture:
            yield fixture

    def page_json(self, **kwargs):
        return library.overview_page_json(24, 0, self.libraries, **kwargs)

    @property
    def libraries(self):
        return [{'key': 'bench:movies', 'name': 'Bench', 'roots': [str(self.folder / 'library')]}]

    def test_conditional_payload_and_etag_match_the_server_serialization(self):
        with self.fixture() as fixture:
            result = library.overview_page(24, 0, self.libraries)
            etag, payload = library.overview_page_json(24, 0, self.libraries)
            expected = json.dumps(result, ensure_ascii=False, separators=(',', ':')).encode('utf-8')
            self.assertEqual(payload, expected)
            self.assertEqual(etag, 'W/"' + hashlib.sha256(expected).hexdigest() + '"')
            groups = library.overview_groups('actress', 0, 24, '', self.libraries)
            group_etag, group_payload = library.overview_groups_json('actress', 0, 24, '', self.libraries)
            self.assertEqual(group_payload, json.dumps(groups, ensure_ascii=False,
                                                       separators=(',', ':')).encode('utf-8'))
            self.assertEqual(group_etag, 'W/"' + hashlib.sha256(group_payload).hexdigest() + '"')

    def test_repeated_identical_requests_reuse_the_assembled_payload(self):
        with self.fixture():
            first = self.page_json()
            second = self.page_json()
            self.assertEqual(first, second)
            self.assertIs(first[1], second[1])
            stats = library.cache_stats()
            self.assertGreaterEqual(stats['page_reuse'], 1)

    def test_assembly_runs_once_per_generation_and_sort(self):
        with self.fixture() as fixture:
            counter = {'timestamps': 0}
            real = library.timestamp

            def counting(value):
                counter['timestamps'] += 1
                return real(value)

            with patch.object(library, 'timestamp', counting):
                for _ in range(3):
                    self.page_json()
                page = library.overview_page(24, 0, self.libraries)
                for offset in (3, 6):
                    library.overview_page(3, offset, self.libraries)
            # One build parses each film's timestamps; requests add none.
            self.assertLessEqual(counter['timestamps'], len(fixture.items) * 8)

    def test_concurrent_identical_requests_share_one_availability_pass(self):
        with self.fixture():
            library.overview_page_json(24, 0, self.libraries)  # warm the collection, not the check
            real = library._missing_films
            calls = []
            lock = threading.Lock()

            def slow(items, paths, *args):
                with lock:
                    calls.append(1)
                time.sleep(0.05)
                return real(items, paths, *args)

            barrier = threading.Barrier(3)
            results = []

            def request():
                barrier.wait()
                results.append(self.page_json())

            with patch.object(library, '_missing_films', slow):
                threads = [threading.Thread(target=request) for _ in range(3)]
                for thread in threads:
                    thread.start()
                for thread in threads:
                    thread.join()
            self.assertEqual(len(calls), 1)
            self.assertEqual(len({etag for etag, _ in results}), 1)
            self.assertGreaterEqual(library.cache_stats().get('check_reuse', 0), 2)

    def test_external_deletion_and_addition_invalidate_the_cached_payload(self):
        with self.fixture() as fixture:
            before_etag, _ = self.page_json()
            expected = len(fixture.items) - 1
            fixture.remove_file(fixture.items[0])
            after_etag, payload = self.page_json()
            result = json.loads(payload)
            self.assertNotEqual(before_etag, after_etag)
            self.assertEqual(result['total'], expected)
            self.assertNotIn(fixture.items[0]['id'], [item['id'] for item in result['items']])

            fixture.add(40)
            added_etag, added_payload = self.page_json()
            self.assertNotEqual(after_etag, added_etag)
            self.assertEqual(json.loads(added_payload)['total'], len(fixture.items))

    def test_rename_and_revision_rotation_replace_the_payload(self):
        with self.fixture() as fixture:
            before_etag, _ = self.page_json()
            item = fixture.items[-1]
            old = Path(item['_video_paths'][0])
            renamed = old.with_name('ABC-9999.mp4')
            old.rename(renamed)
            item['_video_paths'] = [renamed]
            item['input_directory'] = str(renamed)
            fixture.revision += 1
            after_etag, payload = self.page_json()
            self.assertNotEqual(before_etag, after_etag)
            self.assertEqual(json.loads(payload)['total'], len(fixture.items))

    def test_media_server_failure_and_recovery_stay_out_of_the_payload_cache(self):
        with self.fixture() as fixture:
            healthy_etag, healthy = self.page_json()
            self.assertEqual(json.loads(healthy)['warnings'], [])
            fixture.errors = ['Cinema 连接失败']
            fixture.revision += 1
            failed_etag, failed = self.page_json()
            self.assertNotEqual(healthy_etag, failed_etag)
            self.assertEqual(json.loads(failed)['warnings'], ['Cinema 连接失败'])
            fixture.errors = []
            fixture.revision += 1
            recovered_etag, recovered = self.page_json()
            self.assertEqual(json.loads(recovered)['warnings'], [])
            self.assertEqual(recovered_etag, healthy_etag)

    def test_library_configuration_rotation_rebuilds_groups(self):
        with self.fixture() as fixture:
            first_etag, first = library.overview_groups_json('library', 0, 24, '', self.libraries)
            rotated = [{'key': 'other:movies', 'name': 'Other',
                        'roots': [str(fixture.root)]}]
            second_etag, second = library.overview_groups_json('library', 0, 24, '', rotated)
            self.assertNotEqual(first_etag, second_etag)
            self.assertEqual(json.loads(second)['groups'][0]['key'], 'other:movies')
            self.assertEqual(json.loads(first)['groups'][0]['key'], 'bench:movies')

    def test_manual_collection_change_invalidates_the_page_etag(self):
        with self.fixture() as fixture:
            before_etag, before = self.page_json()
            item = json.loads(before)['items'][0]
            collection.set_manual(item, collection.COLLECTION)
            after_etag, after = self.page_json()
            self.assertNotEqual(before_etag, after_etag)
            changed = next(entry for entry in json.loads(after)['items'] if entry['id'] == item['id'])
            self.assertEqual(changed['collection']['state'], collection.COLLECTION)

    def test_collection_rule_change_invalidates_the_page_etag(self):
        with self.fixture():
            before_etag, _ = self.page_json()
            collection.save_rules({'duration_threshold_minutes': 120})
            after_etag, payload = self.page_json()
            self.assertNotEqual(before_etag, after_etag)
            self.assertEqual(json.loads(payload)['collection_rules']['duration_threshold_minutes'], 120)

    def test_page_slices_match_the_fully_sorted_list_for_every_sort(self):
        with self.fixture() as fixture:
            for sort in ('added_at', 'updated_at', 'publish_date'):
                for direction in ('asc', 'desc'):
                    full = library.overview_page(1000, 0, self.libraries, sort=sort,
                                                 direction=direction)
                    ids = [item['id'] for item in full['items']]
                    for offset in (0, 7, 14):
                        page = library.overview_page(7, offset, self.libraries, sort=sort,
                                                     direction=direction)
                        self.assertEqual([item['id'] for item in page['items']], ids[offset:offset + 7])

    def test_group_pagination_matches_the_full_group_list(self):
        with self.fixture():
            full = library.overview_groups('actress', 0, 1000, '', self.libraries)
            expected = [(group['key'], group['count']) for group in full['groups']]
            for offset in (0, 3, 6):
                page = library.overview_groups('actress', offset, 3, '', self.libraries)
                self.assertEqual([(group['key'], group['count']) for group in page['groups']],
                                 expected[offset:offset + 3])
            searched = library.overview_groups('actress', 0, 1000, 'actress 0', self.libraries)
            self.assertTrue(all('actress 0' in group['name'].casefold()
                                for group in searched['groups']))

    def test_response_cache_is_bounded_and_exceptions_are_not_cached(self):
        with self.fixture():
            capacity = library._RESPONSE_CACHE_CAPACITY
            for index in range(capacity * 2):
                self.page_json(query=f'film ABC-{index:04d}')
            self.assertLessEqual(len(library._RESPONSE_CACHE), capacity)
            expected = self.page_json(query='film ABC-0001')

            real = collection.enrich_items

            def explode(items, rules=None):
                raise RuntimeError('assembly failed')

            with patch('javsp_web.collection.enrich_items', explode):
                with self.assertRaises(RuntimeError):
                    library.overview_page_json(24, 0, self.libraries, query='never-cached')
            self.assertEqual(self.page_json(query='film ABC-0001'), expected)

    def test_a_request_that_lost_its_generation_does_not_serve_stale_payload(self):
        with self.fixture() as fixture:
            real = collection.enrich_items

            def change_during_assembly(items, rules=None):
                fixture.add()
                return real(items, rules)

            with patch('javsp_web.collection.enrich_items', change_during_assembly):
                library.overview_page_json(24, 0, self.libraries)
            result = json.loads(library.overview_page_json(24, 0, self.libraries)[1])
            self.assertEqual(result['total'], len(fixture.items))


if __name__ == '__main__':
    unittest.main()