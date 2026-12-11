"""Manual poster rotation/crop/restore and scraper protection."""
from __future__ import annotations

import io
import json
import sys
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from PIL import Image, ImageDraw

from javsp_web import cover_edit, media, tasks
from tests import test_task_store

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor' / 'JavSP'))

from javsp.organization import manual_cover_protected as vendor_manual_cover_protected
from javsp.organization import manual_poster_preserved as vendor_manual_poster_preserved


class CoverEditTests(unittest.TestCase):
    item = test_task_store.TaskStoreTests.item
    client = test_task_store.TaskStoreTests.client

    def setUp(self):
        test_task_store.TaskStoreTests.setUp(self)
        self.enterContext(patch.object(cover_edit, 'DATA_DIR', self.folder))

    def poster(self, name='one', size=(400, 600), suffix='.jpg'):
        folder = self.folder / name
        folder.mkdir()
        poster = folder / ('poster' + suffix)
        image = Image.new('RGB', size, 'red')
        draw = ImageDraw.Draw(image)
        width, height = size
        draw.rectangle((width // 2, 0, width, height // 2), fill='green')
        draw.rectangle((0, height // 2, width // 2, height), fill='blue')
        draw.rectangle((width // 2, height // 2, width, height), fill='yellow')
        image.save(poster)
        return folder, poster

    def record(self, name='one', poster=None, status='succeeded'):
        poster = poster or (self.folder / name / 'poster.jpg')
        task = self.item(name, status=status)
        task.update(input_directory=str(self.folder / name / f'{name}.mp4'),
                    image_output={'save_dir': str(poster.parent), 'poster_file': str(poster)},
                    artwork_override={'cover': [str(poster)]})
        return task

    def context(self, name='one', poster=None, status='succeeded'):
        poster = poster or (self.folder / name / 'poster.jpg')
        task = self.record(name, poster, status)
        tasks._persist(task)
        return cover_edit.context_for(name, tasks.get_task(name))

    def test_editor_info_names_source_dimensions_backup_and_manual_state(self):
        folder, poster = self.poster()
        task = self.record('one', poster)
        tasks._persist(task)
        context = cover_edit.context_for('one', tasks.get_task('one'))
        info = cover_edit.info(context)
        self.assertTrue(info['editable'])
        self.assertEqual((info['width'], info['height']), (400, 600))
        self.assertEqual((info['original_width'], info['original_height']), (400, 600))
        self.assertFalse(info['manual'])
        self.assertFalse(info['backup'])
        self.assertEqual(info['source'], 'local')
        self.assertIn('/cover/0', info['urls']['cover'])
        self.assertIn('thumbnail=true', info['urls']['thumbnail'])

    def test_clockwise_and_counter_clockwise_rotation_keep_quadrant_orientation(self):
        folder, poster = self.poster('right')
        context = self.context('right', poster)
        right = cover_edit.save(context, 90, None)
        self.assertAlmostEqual(right['width'] / right['height'], 2 / 3, places=3)
        with Image.open(poster) as image:
            self.assertAlmostEqual(image.width / image.height, 2 / 3, places=3)
            # Original bottom-left blue becomes the new top-left after 90° CW.
            red, green, blue = image.convert('RGB').getpixel((5, 5))
            self.assertGreater(blue, 240)
            self.assertLess(max(red, green), 8)

        folder, poster = self.poster('left')
        context = self.context('left', poster)
        left = cover_edit.save(context, -90, None)
        self.assertAlmostEqual(left['width'] / left['height'], 2 / 3, places=3)
        with Image.open(poster) as image:
            # Original top-right green becomes the new top-left after 90° CCW.
            red, green, blue = image.convert('RGB').getpixel((5, 5))
            self.assertGreater(green, 110)
            self.assertLess(max(red, blue), 8)

    def test_crop_preview_and_save_are_always_two_by_three(self):
        folder, poster = self.poster('crop', size=(600, 600))
        context = self.context('crop', poster)
        preview = cover_edit.preview(context, 0, {'x': 0, 'y': 0, 'width': 0.4, 'height': 0.4})
        self.assertEqual((preview['width'], preview['height']), (160, 240))
        self.assertTrue(preview['preview'].startswith('data:image/jpeg;base64,'))
        saved = cover_edit.save(context, 0, {'x': 0, 'y': 0, 'width': 0.4, 'height': 0.4})
        self.assertEqual((saved['width'], saved['height']), (160, 240))
        with Image.open(poster) as image:
            self.assertEqual(image.size, (160, 240))
            red, green, blue = image.convert('RGB').getpixel((5, 5))
            self.assertGreater(red, 240)
            self.assertLess(max(green, blue), 8)

    def test_reset_direction_previews_the_unrotated_frame(self):
        folder, poster = self.poster('reset')
        context = self.context('reset', poster)
        preview = cover_edit.preview(context, 0, None)
        self.assertEqual((preview['width'], preview['height']), (400, 600))
        self.assertEqual(preview['rotation'], 0)

    def test_save_backs_up_once_marks_manual_and_places_sidecar(self):
        folder, poster = self.poster('backup')
        original = poster.read_bytes()
        context = self.context('backup', poster)
        result = cover_edit.save(context, 90, None)
        self.assertTrue(result['manual'])
        self.assertTrue(result['backup'])
        backup = folder / 'poster.original.jpg'
        self.assertEqual(backup.read_bytes(), original)
        marker = folder / cover_edit.MANUAL_MARKER
        self.assertTrue(marker.is_file())
        self.assertTrue(vendor_manual_cover_protected(folder))
        payload = json.loads(marker.read_text(encoding='utf-8'))
        self.assertEqual(payload['backup'], 'poster.original.jpg')
        self.assertAlmostEqual(payload['width'] / payload['height'], 2 / 3, places=3)
        stored = tasks.get_task('backup')
        self.assertTrue(stored['manual_cover']['enabled'])
        self.assertEqual(stored['artwork_override']['cover'], [str(poster)])
        self.assertEqual(stored['cover_count'], 1)
        # A second edit must not replace the original backup.
        cover_edit.save(cover_edit.context_for('backup', tasks.get_task('backup')), 180, None)
        self.assertEqual(backup.read_bytes(), original)

    def test_restore_returns_original_bytes_and_clears_marker(self):
        folder, poster = self.poster('restore')
        original = poster.read_bytes()
        context = self.context('restore', poster)
        cover_edit.save(context, 90, {'x': 0.1, 'y': 0.1, 'width': 0.6, 'height': 0.6})
        self.assertNotEqual(poster.read_bytes(), original)
        restored = cover_edit.restore(cover_edit.context_for('restore', tasks.get_task('restore')))
        self.assertTrue(restored['restored'])
        self.assertFalse(restored['manual'])
        self.assertFalse(restored['backup'])
        self.assertEqual(poster.read_bytes(), original)
        self.assertFalse((folder / cover_edit.MANUAL_MARKER).exists())
        self.assertFalse((folder / 'poster.original.jpg').exists())
        self.assertNotIn('manual_cover', tasks.get_task('restore'))

    def test_png_poster_is_saved_as_jpeg_and_restore_removes_derived_output(self):
        folder, poster = self.poster('png', suffix='.png')
        original = poster.read_bytes()
        context = self.context('png', poster)
        result = cover_edit.save(context, 0, None)
        output = folder / 'poster.jpg'
        self.assertTrue(output.is_file())
        self.assertEqual(result['path'], str(output))
        self.assertEqual((result['width'], result['height']), (400, 600))
        self.assertEqual(tasks.get_task('png')['image_output']['poster_file'], str(output))
        self.assertEqual(poster.read_bytes(), original)
        cover_edit.restore(cover_edit.context_for('png', tasks.get_task('png')))
        self.assertEqual(poster.read_bytes(), original)
        self.assertFalse(output.exists())
        self.assertEqual(tasks.get_task('png')['image_output']['poster_file'], str(poster))

    def test_read_only_folder_is_reported_with_a_recovery_action(self):
        folder, poster = self.poster('readonly')
        context = self.context('readonly', poster)
        with patch.object(cover_edit.os, 'access', return_value=False):
            info = cover_edit.info(context)
        self.assertFalse(info['editable'])
        self.assertIn('不可写', info['reason'])
        self.assertIn('本地刮削记录', info['reason'])

    def test_exif_orientation_is_honoured_before_rotation(self):
        folder = self.folder / 'exif'
        folder.mkdir()
        poster = folder / 'poster.jpg'
        image = Image.new('RGB', (400, 600), 'red')
        exif = Image.Exif()
        exif[274] = 6  # Rotate 90° CW when displayed.
        image.save(poster, exif=exif)
        context = self.context('exif', poster)
        info = cover_edit.info(context)
        self.assertEqual((info['width'], info['height']), (600, 400))
        saved = cover_edit.save(context, 0, None)
        self.assertAlmostEqual(saved['width'] / saved['height'], 2 / 3, places=3)

    def test_broken_image_reports_a_clear_error(self):
        folder, poster = self.poster('broken')
        poster.write_bytes(b'not an image')
        context = self.context('broken', poster)
        info = cover_edit.info(context)
        self.assertFalse(info['editable'])
        self.assertIn('图片', info['reason'])

    def test_media_server_cover_is_backed_up_edited_and_restored(self):
        original = io.BytesIO()
        Image.new('RGB', (400, 600), 'magenta').save(original, 'JPEG')
        media_task = {'id': 'media-1', 'task_type': 'media', 'status': 'succeeded',
                      'progress': {'metadata': {'dvdid': 'ABC-123'}}}
        writes = []
        current = {'content': original.getvalue()}

        def catalog_image(task_id, kind, index=0, content=None, **kwargs):
            if content is not None:
                writes.append(content)
                current['content'] = content
                return SimpleNamespace(content=b'', headers={})
            return SimpleNamespace(content=current['content'], headers={'Content-Type': 'image/jpeg'})

        with patch.object(media, 'catalog_image', side_effect=catalog_image):
            context = cover_edit.context_for('media-1', media_task)
            info = cover_edit.info(context)
            self.assertTrue(info['editable'])
            self.assertEqual((info['width'], info['height']), (400, 600))
            saved = cover_edit.save(context, 90, None)
            self.assertAlmostEqual(saved['width'] / saved['height'], 2 / 3, places=3)
            self.assertTrue(saved['manual'])
            self.assertEqual(len(writes), 1)
            with Image.open(io.BytesIO(writes[-1])) as image:
                self.assertAlmostEqual(image.width / image.height, 2 / 3, places=3)
            restored = cover_edit.restore(cover_edit.context_for('media-1', media_task))
            self.assertTrue(restored['restored'])
            self.assertEqual(len(writes), 2)
            self.assertEqual(writes[-1], original.getvalue())
            self.assertEqual((restored['width'], restored['height']), (400, 600))

    def test_vendor_guard_keeps_only_a_valid_marked_poster(self):
        folder, poster = self.poster('guard')
        self.assertFalse(vendor_manual_poster_preserved(folder, poster))
        (folder / cover_edit.MANUAL_MARKER).write_text('{}', encoding='utf-8')
        self.assertTrue(vendor_manual_poster_preserved(folder, poster))
        poster.write_bytes(b'broken')
        self.assertFalse(vendor_manual_poster_preserved(folder, poster))

    def test_image_retry_never_downloads_over_a_manual_poster(self):
        folder, poster = self.poster('retry')
        original = poster.read_bytes()
        (folder / cover_edit.MANUAL_MARKER).write_text('{}', encoding='utf-8')
        fanart = folder / 'fanart.jpg'
        fanart.write_bytes(poster.read_bytes())
        task = self.record('retry', poster)
        tasks._persist(task)
        progress = {'image_sources': {'cover_urls': ['https://example.test/cover.jpg'],
                                      'preview_pics': []},
                    'output': {'save_dir': str(folder), 'poster_file': str(poster),
                               'fanart_file': str(fanart)}}
        with patch.object(tasks, '_download_retry_image', side_effect=AssertionError('must not download')):
            tasks._retry_task_images(task, progress)
        self.assertEqual(poster.read_bytes(), original)
        self.assertFalse(task['image_retry_running'])

    def test_http_contract_edit_rotate_crop_save_original_restore(self):
        folder, poster = self.poster('http')
        tasks._persist(self.record('http', poster))
        client = self.client()
        base = '/api/tasks/http/cover/edit'
        info = client.get(base)
        self.assertEqual(info.status_code, 200, info.text)
        self.assertTrue(info.json()['editable'])
        preview = client.post(base + '/rotate', json={'rotation': 90})
        self.assertEqual(preview.status_code, 200, preview.text)
        preview_size = (preview.json()['width'], preview.json()['height'])
        self.assertAlmostEqual(preview_size[0] / preview_size[1], 2 / 3, places=3)
        self.assertEqual(preview.json()['rotation'], 90)
        preview = client.post(base + '/crop', json={
            'rotation': 0, 'crop': {'x': 0, 'y': 0, 'width': 0.8, 'height': 0.8},
        })
        self.assertEqual(preview.status_code, 200, preview.text)
        saved = client.post(base + '/save', json={
            'rotation': 90, 'crop': {'x': 0.05, 'y': 0.05, 'width': 0.8, 'height': 0.8},
        })
        self.assertEqual(saved.status_code, 200, saved.text)
        body = saved.json()
        self.assertTrue(body['ok'])
        self.assertTrue(body['manual'])
        self.assertAlmostEqual(body['width'] / body['height'], 2 / 3, places=3)
        original = client.get(base + '/original')
        self.assertEqual(original.status_code, 200)
        with Image.open(io.BytesIO(original.content)) as image:
            self.assertEqual(image.size, (400, 600))
        self.assertEqual(client.get(body['urls']['cover']).status_code, 200)
        restored = client.post(base + '/restore')
        self.assertEqual(restored.status_code, 200, restored.text)
        self.assertTrue(restored.json()['restored'])
        with Image.open(poster) as image:
            self.assertEqual(image.size, (400, 600))
