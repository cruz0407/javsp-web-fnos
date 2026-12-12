import io
import json
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

from PIL import Image

from javsp_web import storage, tasks
# Imported only for its setUp/helpers. Referencing the module keeps pytest from
# collecting the whole TaskStoreTests suite a second time in this module.
from tests import test_task_store


class MissingCoverTests(unittest.TestCase):
    setUp = test_task_store.TaskStoreTests.setUp
    item = test_task_store.TaskStoreTests.item
    client = test_task_store.TaskStoreTests.client

    def seed(self, task_id='one', **values):
        input_directory = values.pop('input_directory', None)
        record = self.item(task_id, **values)
        if input_directory is not None:
            record['input_directory'] = input_directory
        storage.save_tasks([record])
        return record

    def images(self, folder: Path, *, poster=True, fanart=True):
        folder.mkdir(parents=True, exist_ok=True)
        video = folder / 'ABC-123.mp4'
        video.write_bytes(b'video')
        poster_path = folder / 'poster.jpg'
        fanart_path = folder / 'fanart.jpg'
        if poster:
            Image.new('RGB', (42, 60), 'blue').save(poster_path)
        if fanart:
            Image.new('RGB', (160, 90), 'green').save(fanart_path)
        return video, poster_path, fanart_path

    def test_fanart_only_still_serves_library_backdrop(self):
        video, poster, fanart = self.images(self.folder / 'fanart-only', poster=False)
        self.seed(input_directory=str(video), image_output={
            'save_dir': str(video.parent), 'poster_file': str(poster), 'fanart_file': str(fanart)})
        client = self.client()
        self.assertEqual(client.get('/api/tasks/one/cover/0').status_code, 404)
        response = client.get('/api/tasks/one/backdrop')
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.content, fanart.read_bytes())
        self.assertEqual(tasks.get_task('one')['cover_count'], 0)

    def test_stale_poster_extension_is_found_for_list_and_detail(self):
        video, poster, fanart = self.images(self.folder / 'poster-only', fanart=False)
        stale = poster
        poster = poster.with_suffix('.png')
        Image.new('RGB', (42, 60), 'purple').save(poster)
        stale.unlink()
        self.assertFalse(stale.exists())
        self.seed(input_directory=str(video), image_output={
            'save_dir': str(video.parent), 'poster_file': str(stale),
            'fanart_file': str(video.parent / 'missing-fanart.jpg')})
        client = self.client()
        response = client.get('/api/tasks/one/cover/0')
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.content, poster.read_bytes())
        self.assertEqual(client.get('/api/tasks/one/backdrop').status_code, 404)
        self.assertEqual(tasks.get_task('one')['cover_count'], 1)

    def test_missing_both_returns_404_for_stable_placeholder(self):
        video, poster, fanart = self.images(self.folder / 'none', poster=False, fanart=False)
        self.seed(input_directory=str(video), image_output={
            'save_dir': str(video.parent), 'poster_file': str(poster), 'fanart_file': str(fanart)})
        client = self.client()
        self.assertEqual(client.get('/api/tasks/one/cover/0').status_code, 404)
        self.assertEqual(client.get('/api/tasks/one/backdrop').status_code, 404)

    def test_media_server_cover_and_backdrop_fill_local_gaps(self):
        video, poster, fanart = self.images(self.folder / 'media-gap', poster=False, fanart=False)
        self.seed(status='running', input_directory=str(video), image_output={
            'save_dir': str(video.parent), 'poster_file': str(poster), 'fanart_file': str(fanart)})
        movie = {'id': 'media-example', 'progress': {'output': {'save_dir': str(video.parent)},
                                                     'metadata': {'dvdid': 'ABC-123'}}}

        def jpeg(size, color):
            buffer = io.BytesIO()
            Image.new('RGB', size, color).save(buffer, 'JPEG', quality=92)
            return buffer.getvalue()

        payloads = {'cover': jpeg((420, 600), '#2f6fdf'), 'fanart': jpeg((1280, 720), '#d98c2f')}

        def catalog_image(task_id, kind, index=0, **kwargs):
            return Mock(content=payloads[kind], headers={'Content-Type': 'image/jpeg'})

        client = self.client()
        with patch.object(self.server, 'catalog_movies', return_value=([movie], [])), \
                patch.object(self.server, 'catalog_image', side_effect=catalog_image):
            cover = client.get('/api/tasks/one/cover/0')
            backdrop = client.get('/api/tasks/one/backdrop')
        self.assertEqual((cover.status_code, cover.content), (200, payloads['cover']))
        self.assertEqual((backdrop.status_code, backdrop.content), (200, payloads['fanart']))
        with Image.open(io.BytesIO(cover.content)) as image:
            self.assertEqual(image.size, (420, 600))
        with Image.open(io.BytesIO(backdrop.content)) as image:
            self.assertEqual(image.size, (1280, 720))
        self.assertNotEqual(cover.content, backdrop.content)
        # Workbench strictness is unchanged.
        self.assertEqual(client.get('/api/tasks/one/cover/0?scope=task').status_code, 404)

    def test_media_server_failure_returns_404_not_a_broken_image(self):
        import requests

        video, poster, fanart = self.images(self.folder / 'media-fail', poster=False, fanart=False)
        self.seed(input_directory=str(video), image_output={
            'save_dir': str(video.parent), 'poster_file': str(poster), 'fanart_file': str(fanart)})
        movie = {'id': 'media-example', 'progress': {'output': {'save_dir': str(video.parent)}}}
        response = Mock(status_code=500)
        response.raise_for_status.side_effect = requests.HTTPError('upstream 500', response=response)
        client = self.client()
        with patch.object(self.server, 'catalog_movies', return_value=([movie], [])), \
                patch.object(self.server, 'catalog_image', side_effect=requests.HTTPError('upstream 500', response=response)):
            self.assertEqual(client.get('/api/tasks/one/cover/0').status_code, 404)
            self.assertEqual(client.get('/api/tasks/one/backdrop').status_code, 404)

    def test_media_lookup_uses_identifier_for_shared_folders(self):
        video, poster, fanart = self.images(self.folder / 'shared', poster=False, fanart=False)
        self.seed(input_directory=str(video), progress={'metadata': {'dvdid': 'ABC-123'}}, image_output={
            'save_dir': str(video.parent), 'poster_file': str(poster), 'fanart_file': str(fanart)})
        movies = [
            {'id': 'media-a', 'progress': {'output': {'save_dir': str(video.parent)}, 'metadata': {'dvdid': 'AAA-111'}}},
            {'id': 'media-b', 'progress': {'output': {'save_dir': str(video.parent)}, 'metadata': {'dvdid': 'ABC-123'}}},
        ]
        seen = []
        buffer = io.BytesIO()
        Image.new('RGB', (420, 600), '#a33b6f').save(buffer, 'JPEG', quality=92)
        payload = buffer.getvalue()

        def catalog_image(task_id, kind, index=0, **kwargs):
            seen.append((task_id, kind))
            return Mock(content=payload, headers={'Content-Type': 'image/jpeg'})

        client = self.client()
        with patch.object(self.server, 'catalog_movies', return_value=(movies, [])), \
                patch.object(self.server, 'catalog_image', side_effect=catalog_image):
            response = client.get('/api/tasks/one/cover/0')
        self.assertEqual(response.content, payload)
        with Image.open(io.BytesIO(response.content)) as image:
            self.assertEqual(image.size, (420, 600))
        self.assertEqual(seen, [('media-b', 'cover')])


    def test_adjacent_fanart_recovers_a_stale_backdrop_record(self):
        video, poster, fanart = self.images(self.folder / 'fanart-stale', poster=False)
        missing = video.parent / 'missing-fanart.jpg'
        self.seed(input_directory=str(video), image_output={
            'save_dir': str(video.parent), 'poster_file': str(poster), 'fanart_file': str(missing)})
        client = self.client()
        response = client.get('/api/tasks/one/backdrop')
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.content, fanart.read_bytes())

    def test_shared_video_folder_requires_stem_specific_fanart(self):
        folder = self.folder / 'shared-videos'
        folder.mkdir()
        a = folder / 'AAA-111.mp4'
        b = folder / 'BBB-222.mp4'
        a.write_bytes(b'a')
        b.write_bytes(b'b')
        generic = folder / 'fanart.jpg'
        own = folder / 'AAA-111-fanart.jpg'
        Image.new('RGB', (160, 90), 'green').save(generic)
        self.seed(input_directory=str(a), image_output={
            'save_dir': str(folder), 'poster_file': str(folder / 'poster.jpg'),
            'fanart_file': str(folder / 'missing-fanart.jpg')})
        client = self.client()
        self.assertEqual(client.get('/api/tasks/one/backdrop').status_code, 404)
        Image.new('RGB', (160, 90), 'blue').save(own)
        self.assertEqual(client.get('/api/tasks/one/backdrop').content, own.read_bytes())

    def test_shared_folder_never_lends_another_films_poster(self):
        root = self.folder / 'shared-local'
        a = root / 'AAA-111'
        b = root / 'BBB-222'
        a.mkdir(parents=True)
        b.mkdir(parents=True)
        video = a / 'AAA-111.mp4'
        video.write_bytes(b'video')
        Image.new('RGB', (42, 60), 'red').save(b / 'poster.jpg')
        self.seed(input_directory=str(video), image_output={
            'save_dir': str(root), 'poster_file': str(a / 'poster.jpg'), 'fanart_file': str(a / 'fanart.jpg')})
        client = self.client()
        self.assertEqual(client.get('/api/tasks/one/cover/0').status_code, 404)
        Image.new('RGB', (42, 60), 'blue').save(a / 'poster.jpg')
        self.assertEqual(client.get('/api/tasks/one/cover/0').content, (a / 'poster.jpg').read_bytes())


if __name__ == '__main__':
    unittest.main()
