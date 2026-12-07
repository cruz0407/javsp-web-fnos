"""Plot-only copy tasks expose their linked film's existing artwork read-only."""
from __future__ import annotations

import unittest

from PIL import Image

from javsp_web import task_store, tasks
from tests import test_task_store


class CopyTaskArtworkTests(unittest.TestCase):
    setUp = test_task_store.TaskStoreTests.setUp
    item = test_task_store.TaskStoreTests.item
    client = test_task_store.TaskStoreTests.client

    def film(self, film_id: str, video, poster, stills=(), *, override_stills=True):
        override = {'cover': [str(poster)]}
        if stills and override_stills:
            override['fanart'] = [str(path) for path in stills]
        task_store.catalog_discovery({
            'id': film_id, 'status': 'succeeded', 'input_directory': str(video),
            'input_files': [str(video)], 'title': film_id, 'cover_count': 1,
            'fanart_count': len(stills), 'artwork_override': override,
            'progress': {'metadata': {'dvdid': video.stem}, 'output': {'save_dir': str(video.parent)}},
        })

    def copy_task(self, task_id: str, status: str, library_id: str = 'indexed-a'):
        video = self.folder / 'ABC-123.mp4'
        task = self.item(task_id, status=status, task_type='copy', library_id=library_id,
                         progress={'metadata': {'dvdid': 'ABC-123', 'title': '标题'}})
        task.update(input_directory=str(video), input_files=[str(video)], file_name=video.name)
        return task

    def test_all_states_read_the_linked_film_and_leave_its_record_untouched(self):
        video = self.folder / 'ABC-123.mp4'
        video.write_bytes(b'video')
        poster = self.folder / 'ABC-123-poster.jpg'
        Image.new('RGB', (20, 30), 'red').save(poster)
        stills = [self.folder / f'ABC-123-still-{index}.jpg' for index in range(2)]
        for index, path in enumerate(stills):
            Image.new('RGB', (32, 18), ('blue', 'yellow')[index]).save(path)
        self.film('indexed-a', video, poster, stills)
        before = task_store.catalog_artwork_record('indexed-a')

        for status in ('queued', 'running', 'succeeded'):
            task_store.upsert(self.copy_task('copy-a', status))
            detail = tasks.get_task('copy-a')
            self.assertEqual(detail['linked_film_id'], 'indexed-a')
            self.assertEqual(detail['linked_film_status'], 'available')
            self.assertEqual(detail['linked_cover_count'], 1)
            self.assertEqual(detail['linked_fanart_count'], 2)
            self.assertEqual(detail['cover_count'], 0)
            self.assertEqual(detail['fanart_count'], 0)

        self.assertEqual(task_store.catalog_artwork_record('indexed-a'), before)

    def test_detail_and_image_routes_serve_the_linked_film_artwork(self):
        video = self.folder / 'ABC-123.mp4'
        video.write_bytes(b'video')
        poster = self.folder / 'ABC-123-poster.jpg'
        Image.new('RGB', (20, 30), 'red').save(poster)
        still = self.folder / 'ABC-123-still.jpg'
        Image.new('RGB', (32, 18), 'blue').save(still)
        self.film('indexed-a', video, poster, [still])
        task_store.upsert(self.copy_task('copy-a', 'queued'))

        client = self.client()
        detail = client.get('/api/tasks/copy-a').json()
        self.assertEqual(detail['linked_film_id'], 'indexed-a')
        self.assertEqual(detail['linked_cover_count'], 1)
        self.assertEqual(detail['linked_fanart_count'], 1)
        self.assertEqual(client.get('/api/tasks/indexed-a/cover/0').status_code, 200)
        self.assertEqual(client.get('/api/tasks/indexed-a/fanart/0').status_code, 200)

    def test_same_directory_films_keep_their_own_poster_and_stills_by_link_id(self):
        video_a = self.folder / 'ABC-123.mp4'
        video_b = self.folder / 'XYZ-456.mp4'
        video_a.write_bytes(b'a')
        video_b.write_bytes(b'b')
        poster_a = self.folder / 'ABC-123-poster.jpg'
        poster_b = self.folder / 'XYZ-456-poster.jpg'
        Image.new('RGB', (20, 30), 'red').save(poster_a)
        Image.new('RGB', (20, 30), 'green').save(poster_b)
        still_a = self.folder / 'ABC-123-still.jpg'
        still_b = self.folder / 'XYZ-456-still.jpg'
        Image.new('RGB', (32, 18), 'blue').save(still_a)
        Image.new('RGB', (32, 18), 'yellow').save(still_b)
        self.film('indexed-a', video_a, poster_a, [still_a])
        self.film('indexed-b', video_b, poster_b, [still_b])
        task_store.upsert(self.copy_task('copy-a', 'queued', 'indexed-a'))
        task_store.upsert(self.copy_task('copy-b', 'queued', 'indexed-b'))

        client = self.client()
        self.assertEqual(client.get('/api/tasks/indexed-a/cover/0').content, poster_a.read_bytes())
        self.assertEqual(client.get('/api/tasks/indexed-b/cover/0').content, poster_b.read_bytes())
        self.assertEqual(tasks.get_fanart_path('indexed-a', 0), still_a)
        self.assertEqual(tasks.get_fanart_path('indexed-b', 0), still_b)
        self.assertEqual(tasks.get_task('copy-a')['linked_fanart_count'], 1)
        self.assertEqual(tasks.get_task('copy-b')['linked_fanart_count'], 1)

    def test_missing_link_reports_a_placeholder_reason(self):
        task_store.upsert(self.copy_task('copy-missing', 'queued', 'indexed-gone'))
        detail = tasks.get_task('copy-missing')
        self.assertEqual(detail['linked_film_status'], 'missing')
        self.assertIn('不存在', detail['linked_film_reason'])
        self.assertEqual(detail.get('linked_cover_count'), None)

        task_store.upsert(self.copy_task('copy-legacy', 'queued', ''))
        detail = tasks.get_task('copy-legacy')
        self.assertEqual(detail['linked_film_status'], 'missing')
        self.assertIn('未记录', detail['linked_film_reason'])

    def test_linked_stills_fall_back_to_the_film_gallery(self):
        gallery = self.folder / 'extrafanart'
        gallery.mkdir()
        for index, color in enumerate(('blue', 'yellow', 'green')):
            Image.new('RGB', (32, 18), color).save(gallery / f'{index}.jpg')
        video = self.folder / 'ABC-123.mp4'
        video.write_bytes(b'video')
        poster = self.folder / 'ABC-123-poster.jpg'
        Image.new('RGB', (20, 30), 'red').save(poster)
        self.film('indexed-a', video, poster)
        task_store.upsert(self.copy_task('copy-a', 'running'))

        detail = tasks.get_task('copy-a')
        self.assertEqual(detail['linked_fanart_count'], 3)


if __name__ == '__main__':
    unittest.main()
