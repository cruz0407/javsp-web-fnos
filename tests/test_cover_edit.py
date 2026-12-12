"""Manual poster rotation/crop/restore and scraper protection."""
from __future__ import annotations

import hashlib
import io
import json
import sys
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from PIL import Image, ImageDraw

from javsp_web import cover_edit, fanart_edit, media, tasks
from tests import test_task_store

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor' / 'JavSP'))

from javsp.organization import manual_cover_protected as vendor_manual_cover_protected
from javsp.organization import manual_fanart_preserved as vendor_manual_fanart_preserved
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

    def test_poster_editor_crops_from_fanart_then_restores_the_old_poster(self):
        folder, poster = self.poster('from-fanart', size=(400, 600))
        original_poster = poster.read_bytes()
        fanart = folder / 'fanart.jpg'
        image = Image.new('RGB', (800, 538), 'red')
        ImageDraw.Draw(image).rectangle((400, 0, 800, 538), fill='green')
        image.save(fanart)
        original_fanart = fanart.read_bytes()
        task = self.record('from-fanart', poster)
        task['image_output']['fanart_file'] = str(fanart)
        task['image_sources'] = {'cover_urls': [], 'preview_pics': []}
        tasks._persist(task)
        context = cover_edit.context_for('from-fanart', tasks.get_task('from-fanart'))

        poster_info = cover_edit.info(context)
        self.assertTrue(poster_info['fanart_available'])
        fanart_info = cover_edit.info(context, 'fanart')
        self.assertTrue(fanart_info['editable'])
        self.assertEqual((fanart_info['width'], fanart_info['height']), (800, 538))
        self.assertEqual(fanart_info['edit_source'], 'fanart')
        self.assertIn('/backdrop', fanart_info['urls']['cover'])

        saved = cover_edit.save(context, 0, {'x': 0.55, 'y': 0, 'width': 0.45, 'height': 1}, 'fanart')
        self.assertEqual((saved['width'], saved['height']), (360, 538))
        self.assertTrue(saved['manual_cover']['enabled'])
        self.assertEqual(saved['manual_cover']['source'], 'fanart')
        with Image.open(poster) as image:
            self.assertEqual(image.size, (360, 538))
            self.assertGreater(image.getpixel((0, 0))[1], image.getpixel((0, 0))[0])
        self.assertEqual(fanart.read_bytes(), original_fanart)
        marker = json.loads((folder / cover_edit.MANUAL_MARKER).read_text(encoding='utf-8'))
        self.assertEqual(marker['source'], 'fanart')
        self.assertEqual((marker['source_width'], marker['source_height']), (800, 538))

        restored = cover_edit.restore(cover_edit.context_for('from-fanart', tasks.get_task('from-fanart')))
        self.assertTrue(restored['restored'])
        self.assertEqual(poster.read_bytes(), original_poster)
        self.assertFalse((folder / cover_edit.MANUAL_MARKER).exists())

    def test_poster_from_dmm_800x438_fanart_pads_once_and_keeps_the_standard_crop(self):
        folder, poster, fanart, _ = self.wide('dmm-pad')
        original_poster = poster.read_bytes()
        original_fanart = fanart.read_bytes()
        context = cover_edit.context_for('dmm-pad', tasks.get_task('dmm-pad'))

        info = cover_edit.info(context, 'fanart')
        self.assertTrue(info['editable'])
        self.assertEqual((info['width'], info['height']), (800, 538))
        self.assertIn('/cover/edit/prepared?source=fanart', info['urls']['edit'])
        self.assertEqual(info['target_mode'], 'fixed_width')
        self.assertEqual(info['target_value'], 378)

        prepared, media_type = cover_edit.prepared(context, 'fanart')
        self.assertEqual(media_type, 'image/jpeg')
        with Image.open(io.BytesIO(prepared)) as image:
            self.assertEqual(image.size, (800, 538))
            self.assertEqual(image.getpixel((0, 0)), (0, 0, 0))
            self.assertEqual(image.getpixel((799, 537)), (0, 0, 0))
            self.assertNotEqual(image.getpixel((799, 50)), (0, 0, 0))
        preview = cover_edit.preview(context, 0, None, 'fanart')
        self.assertEqual((preview['width'], preview['height']), (378, 538))

        saved = cover_edit.save(context, 0, None, 'fanart')
        self.assertEqual((saved['width'], saved['height']), (378, 538))
        self.assertNotIn('edit', saved['urls'])
        with Image.open(poster) as image:
            self.assertEqual(image.size, (378, 538))
            self.assertEqual(image.getpixel((0, 0)), (0, 0, 0))
            self.assertLessEqual(max(image.getpixel((377, 49))), 8)
            self.assertGreater(max(image.getpixel((377, 50))), 8)
            self.assertGreater(max(image.getpixel((377, 487))), 8)
            self.assertLessEqual(max(image.getpixel((377, 488))), 8)
            # Right-aligned standard box keeps the subject drawn on the right.
            self.assertNotEqual(image.getpixel((200, 100)), (0, 0, 0))
        self.assertEqual(fanart.read_bytes(), original_fanart)

        # Saving the already padded 378×538 poster must not pad or crop again.
        again_context = cover_edit.context_for('dmm-pad', tasks.get_task('dmm-pad'))
        again_info = cover_edit.info(again_context)
        self.assertEqual((again_info['width'], again_info['height']), (378, 538))
        self.assertNotIn('edit', again_info['urls'])
        again = cover_edit.save(again_context, 0, None)
        self.assertEqual((again['width'], again['height']), (378, 538))
        with Image.open(poster) as image:
            self.assertEqual(image.size, (378, 538))
            self.assertLessEqual(max(image.getpixel((0, 49))), 8)
            self.assertGreater(max(image.getpixel((0, 50))), 8)
            self.assertLessEqual(max(image.getpixel((0, 488))), 8)

        restored = cover_edit.restore(cover_edit.context_for('dmm-pad', tasks.get_task('dmm-pad')))
        self.assertTrue(restored['restored'])
        self.assertEqual(poster.read_bytes(), original_poster)
        self.assertEqual(fanart.read_bytes(), original_fanart)

    def test_wide_short_fanart_uses_the_same_canvas_rule(self):
        folder, poster, fanart, _ = self.wide('wide-short', size=(1200, 500))
        original_fanart = fanart.read_bytes()
        context = cover_edit.context_for('wide-short', tasks.get_task('wide-short'))

        info = cover_edit.info(context, 'fanart')
        self.assertEqual((info['width'], info['height']), (800, 538))
        self.assertIn('/cover/edit/prepared?source=fanart', info['urls']['edit'])
        preview = cover_edit.preview(context, 0, None, 'fanart')
        self.assertEqual((preview['width'], preview['height']), (378, 538))

        saved = cover_edit.save(context, 0, None, 'fanart')
        self.assertEqual((saved['width'], saved['height']), (378, 538))
        with Image.open(poster) as image:
            self.assertEqual(image.size, (378, 538))
            self.assertEqual(image.getpixel((0, 0)), (0, 0, 0))
            self.assertEqual(image.getpixel((0, 537)), (0, 0, 0))
            self.assertNotEqual(image.getpixel((200, 269)), (0, 0, 0))
        self.assertEqual(fanart.read_bytes(), original_fanart)

        again = cover_edit.context_for('wide-short', tasks.get_task('wide-short'))
        again_info = cover_edit.info(again)
        self.assertEqual((again_info['width'], again_info['height']), (378, 538))
        self.assertNotIn('edit', again_info['urls'])
        self.assertEqual(cover_edit.save(again, 0, None)['height'], 538)
        self.assertEqual(fanart.read_bytes(), original_fanart)

    def test_retry_rebuild_pads_the_dmm_fanart_without_touching_the_source(self):
        folder, poster, fanart, _ = self.wide('retry-pad')
        original_fanart = fanart.read_bytes()
        tasks._rebuild_retry_poster(fanart, poster)
        with Image.open(poster) as image:
            self.assertEqual(image.size, (378, 538))
            self.assertEqual(image.getpixel((0, 0)), (0, 0, 0))
            self.assertEqual(image.getpixel((0, 537)), (0, 0, 0))
            self.assertNotEqual(image.getpixel((200, 100)), (0, 0, 0))
        self.assertEqual(fanart.read_bytes(), original_fanart)

    def test_clockwise_and_counter_clockwise_rotation_keep_quadrant_orientation(self):
        folder, poster = self.poster('right')
        context = self.context('right', poster)
        right = cover_edit.save(context, 90, None)
        self.assertEqual((right['width'], right['height']), (378, 400))
        with Image.open(poster) as image:
            self.assertEqual(image.size, (378, 400))
            # Original bottom-left blue becomes the new top-left after 90° CW.
            red, green, blue = image.convert('RGB').getpixel((5, 5))
            self.assertGreater(blue, 240)
            self.assertLess(max(red, green), 8)

        folder, poster = self.poster('left')
        context = self.context('left', poster)
        left = cover_edit.save(context, -90, None)
        self.assertEqual((left['width'], left['height']), (378, 400))
        with Image.open(poster) as image:
            # Original top-right green becomes the new top-left after 90° CCW.
            red, green, blue = image.convert('RGB').getpixel((5, 5))
            self.assertGreater(green, 110)
            self.assertLess(max(red, blue), 8)

    def test_crop_preview_and_save_keep_the_requested_freeform_size(self):
        folder, poster = self.poster('crop', size=(600, 600))
        context = self.context('crop', poster)
        preview = cover_edit.preview(context, 0, {'x': 0, 'y': 0, 'width': 0.4, 'height': 0.4})
        self.assertEqual((preview['width'], preview['height']), (240, 240))
        self.assertTrue(preview['preview'].startswith('data:image/jpeg;base64,'))
        saved = cover_edit.save(context, 0, {'x': 0, 'y': 0, 'width': 0.4, 'height': 0.4})
        self.assertEqual((saved['width'], saved['height']), (240, 240))
        with Image.open(poster) as image:
            self.assertEqual(image.size, (240, 240))
            red, green, blue = image.convert('RGB').getpixel((5, 5))
            self.assertGreater(red, 240)
            self.assertLess(max(green, blue), 8)

    def test_reset_direction_previews_the_unrotated_frame(self):
        folder, poster = self.poster('reset')
        context = self.context('reset', poster)
        preview = cover_edit.preview(context, 0, None)
        self.assertEqual((preview['width'], preview['height']), (378, 600))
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
        self.assertEqual((payload['width'], payload['height']), (378, 400))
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
        self.assertEqual((result['width'], result['height']), (378, 600))
        self.assertEqual(tasks.get_task('png')['image_output']['poster_file'], str(output))
        self.assertEqual(poster.read_bytes(), original)
        cover_edit.restore(cover_edit.context_for('png', tasks.get_task('png')))
        self.assertEqual(poster.read_bytes(), original)
        self.assertFalse(output.exists())
        self.assertEqual(tasks.get_task('png')['image_output']['poster_file'], str(poster))

    def test_poster_editor_disables_the_fanart_source_when_no_fanart_exists(self):
        folder, poster = self.poster('no-fanart')
        context = self.context('no-fanart', poster)
        info = cover_edit.info(context)
        self.assertFalse(info['fanart_available'])
        fanart = cover_edit.info(context, 'fanart')
        self.assertFalse(fanart['editable'])
        self.assertIn('横版主图', fanart['reason'])

    def test_poster_editor_flags_a_portrait_fanart_source(self):
        folder, poster = self.poster('portrait-fanart')
        fanart = folder / 'fanart.jpg'
        Image.new('RGB', (400, 600), 'green').save(fanart)
        task = self.record('portrait-fanart', poster)
        task['image_output']['fanart_file'] = str(fanart)
        tasks._persist(task)
        info = cover_edit.info(cover_edit.context_for('portrait-fanart', tasks.get_task('portrait-fanart')), 'fanart')
        self.assertTrue(info['editable'])
        self.assertTrue(info['nonstandard'])
        self.assertIn('不是横版', info['warning'])

    def test_marker_with_a_missing_backup_can_still_be_edited(self):
        folder, poster = self.poster('lost-backup')
        current = poster.read_bytes()
        (folder / cover_edit.MANUAL_MARKER).write_text(json.dumps({
            'version': 1, 'backup': 'poster.original.jpg', 'poster': 'poster.jpg',
            'original_poster': 'poster.jpg',
        }), encoding='utf-8')
        context = self.context('lost-backup', poster)
        info = cover_edit.info(context)
        self.assertTrue(info['manual'])
        self.assertFalse(info['backup'])
        self.assertTrue(info['backup_missing'])
        saved = cover_edit.save(context, 90, None)
        self.assertTrue(saved['backup'])
        self.assertTrue((folder / 'poster.original.jpg').is_file())
        self.assertNotEqual(poster.read_bytes(), current)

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
        self.assertEqual((saved['width'], saved['height']), (378, 400))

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
            self.assertEqual((saved['width'], saved['height']), (378, 400))
            self.assertTrue(saved['manual'])
            self.assertEqual(len(writes), 1)
            with Image.open(io.BytesIO(writes[-1])) as image:
                self.assertEqual(image.size, (378, 400))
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

    def wide(self, name='wide', size=(800, 438)):
        folder, poster = self.poster(name)
        fanart = folder / 'fanart.jpg'
        image = Image.new('RGB', size, '#223344')
        draw = ImageDraw.Draw(image)
        width, height = size
        draw.rectangle((0, 0, width // 2, height // 2), fill='red')
        draw.ellipse((width * .55, height * .1, width * .9, height * .55), fill='green')
        image.save(fanart)
        task = self.record(name, poster)
        task['image_output']['fanart_file'] = str(fanart)
        task['image_sources'] = {
            'cover_urls': ['https://c0.jdbstatic.com/covers/yx/yxd6zX.jpg',
                           'https://pics.dmm.co.jp/digital/video/snos00017/snos00017pl.jpg'],
            'preview_pics': [],
        }
        tasks._persist(task)
        return folder, poster, fanart, task

    def test_repeated_saves_keep_one_backup_and_the_original_hash(self):
        folder, poster = self.poster('repeat')
        original_digest = hashlib.sha256(poster.read_bytes()).hexdigest()
        cover_edit.save(self.context('repeat', poster), 90, None)
        first = poster.read_bytes()
        saved = cover_edit.save(cover_edit.context_for('repeat', tasks.get_task('repeat')), 180, None)
        self.assertTrue(saved['backup'])
        self.assertNotEqual(poster.read_bytes(), first)
        backup = folder / 'poster.original.jpg'
        self.assertEqual(hashlib.sha256(backup.read_bytes()).hexdigest(), original_digest)
        self.assertEqual([path.name for path in folder.glob('poster.original*')], ['poster.original.jpg'])

    def test_poster_and_fanart_markers_never_overwrite_each_other(self):
        folder, poster, fanart, _ = self.wide('both-markers')
        original_poster = poster.read_bytes()
        original_fanart = fanart.read_bytes()
        cover_edit.save(cover_edit.context_for('both-markers', tasks.get_task('both-markers')), 0, None)
        edited_poster = poster.read_bytes()
        fanart_saved = fanart_edit.save(
            fanart_edit.context_for('both-markers', tasks.get_task('both-markers')), 0, None, 1.5)
        self.assertTrue(fanart_saved['manual'])
        edited_fanart = fanart.read_bytes()
        self.assertNotEqual(edited_fanart, original_fanart)
        self.assertEqual(poster.read_bytes(), edited_poster)
        self.assertTrue(vendor_manual_poster_preserved(folder, poster))
        self.assertTrue(vendor_manual_fanart_preserved(folder, fanart))
        cover_marker = json.loads((folder / cover_edit.MANUAL_MARKER).read_text(encoding='utf-8'))
        fanart_marker = json.loads((folder / fanart_edit.MANUAL_MARKER).read_text(encoding='utf-8'))
        self.assertEqual(cover_marker['poster'], poster.name)
        self.assertEqual(fanart_marker['fanart'], fanart.name)
        self.assertNotEqual(cover_marker['backup'], fanart_marker['backup'])

        cover_edit.restore(cover_edit.context_for('both-markers', tasks.get_task('both-markers')))
        self.assertEqual(poster.read_bytes(), original_poster)
        self.assertFalse((folder / cover_edit.MANUAL_MARKER).exists())
        self.assertTrue((folder / fanart_edit.MANUAL_MARKER).is_file())
        self.assertEqual(fanart.read_bytes(), edited_fanart)

        fanart_edit.restore(fanart_edit.context_for('both-markers', tasks.get_task('both-markers')))
        self.assertEqual(fanart.read_bytes(), original_fanart)
        self.assertFalse((folder / fanart_edit.MANUAL_MARKER).exists())

    def test_rescrape_keeps_both_manual_files_and_markers(self):
        folder, poster, fanart, _ = self.wide('rescrape')
        cover_edit.save(cover_edit.context_for('rescrape', tasks.get_task('rescrape')), 0, None)
        fanart_edit.save(fanart_edit.context_for('rescrape', tasks.get_task('rescrape')), 0, None, 1.5)
        poster_bytes, fanart_bytes = poster.read_bytes(), fanart.read_bytes()
        task = tasks.get_task('rescrape')
        progress = {'image_sources': {'cover_urls': task['image_sources']['cover_urls'], 'preview_pics': [],
                                      'fanart_source': dict(task['image_sources']['fanart_source'])},
                    'output': {'save_dir': str(folder), 'poster_file': str(poster), 'fanart_file': str(fanart)}}
        with patch.object(tasks, '_download_retry_image', side_effect=AssertionError('must not download')):
            tasks._retry_task_images(task, progress)
        self.assertEqual(poster.read_bytes(), poster_bytes)
        self.assertEqual(fanart.read_bytes(), fanart_bytes)
        self.assertTrue((folder / cover_edit.MANUAL_MARKER).is_file())
        self.assertTrue((folder / fanart_edit.MANUAL_MARKER).is_file())

    def test_marker_write_failure_rolls_back_the_poster_and_backup(self):
        folder, poster = self.poster('rollback')
        original = poster.read_bytes()
        context = self.context('rollback', poster)
        failure = cover_edit.CoverEditError('人工调整标记写入失败：磁盘已满', 400)
        with patch.object(cover_edit, '_write_marker', side_effect=failure):
            with self.assertRaises(cover_edit.CoverEditError):
                cover_edit.save(context, 90, None)
        self.assertEqual(poster.read_bytes(), original)
        self.assertFalse((folder / cover_edit.MANUAL_MARKER).exists())
        self.assertFalse((folder / 'poster.original.jpg').exists())

    def test_fanart_marker_write_failure_rolls_back_the_fanart(self):
        folder, poster, fanart, _ = self.wide('rollback-fanart')
        original = fanart.read_bytes()
        context = fanart_edit.context_for('rollback-fanart', tasks.get_task('rollback-fanart'))
        failure = cover_edit.CoverEditError('人工横版主图标记写入失败：磁盘已满', 400)
        with patch.object(fanart_edit, '_write_marker', side_effect=failure):
            with self.assertRaises(cover_edit.CoverEditError):
                fanart_edit.save(context, 0, None, 1.5)
        self.assertEqual(fanart.read_bytes(), original)
        self.assertFalse((folder / fanart_edit.MANUAL_MARKER).exists())
        self.assertFalse((folder / 'fanart.original.jpg').exists())

    def test_atomic_write_failure_keeps_the_previous_poster(self):
        folder, poster = self.poster('atomic')
        original = poster.read_bytes()
        with patch.object(cover_edit.os, 'replace', side_effect=OSError('disk full')):
            with self.assertRaises(cover_edit.CoverEditError):
                cover_edit._atomic_bytes(poster, b'new bytes')
        self.assertEqual(poster.read_bytes(), original)
        self.assertEqual([path.name for path in folder.iterdir() if path.name.startswith('.javsp-cover-')], [])

    def test_manual_fanart_keeps_backup_marker_and_records_source(self):
        folder, poster, fanart, _ = self.wide('wide')
        original = fanart.read_bytes()
        context = fanart_edit.context_for('wide', tasks.get_task('wide'))
        info = fanart_edit.info(context)
        self.assertTrue(info['editable'])
        self.assertEqual((info['width'], info['height']), (800, 438))
        self.assertFalse(info['nonstandard'])
        self.assertEqual(info['warning'], '')
        self.assertIn('/backdrop', info['urls']['cover'])
        saved = fanart_edit.save(context, 0, None, 1.5)
        self.assertTrue(saved['manual'])
        self.assertAlmostEqual(saved['width'] / saved['height'], 1.5, places=2)
        self.assertLessEqual(saved['width'], 800)
        self.assertEqual((folder / 'fanart.original.jpg').read_bytes(), original)
        marker = folder / fanart_edit.MANUAL_MARKER
        payload = json.loads(marker.read_text(encoding='utf-8'))
        self.assertEqual(payload['backup'], 'fanart.original.jpg')
        self.assertAlmostEqual(payload['ratio'], 1.5, places=2)
        self.assertTrue(vendor_manual_fanart_preserved(folder, fanart))
        stored = tasks.get_task('wide')
        self.assertTrue(stored['manual_fanart']['enabled'])
        self.assertEqual(stored['image_sources']['fanart_source']['kind'], 'manual')
        self.assertEqual(stored['image_output']['fanart_file'], str(fanart))
        restored = fanart_edit.restore(fanart_edit.context_for('wide', tasks.get_task('wide')))
        self.assertTrue(restored['restored'])
        self.assertFalse(restored['manual'])
        self.assertFalse(restored['backup'])
        self.assertEqual(fanart.read_bytes(), original)
        self.assertFalse(marker.exists())
        self.assertNotIn('manual_fanart', tasks.get_task('wide'))
        self.assertNotIn('fanart_source', tasks.get_task('wide')['image_sources'])

    def test_manual_fanart_accepts_arbitrary_source_geometry_without_upscaling(self):
        cases = {
            (800, 450): '',
            (640, 480): '',
            (320, 180): '尺寸不足',
            (400, 600): '不是横版',
        }
        for (width, height), warning in cases.items():
            name = f'wide-{width}x{height}'
            with self.subTest(size=(width, height)):
                folder, poster, fanart, _ = self.wide(name, size=(width, height))
                original = fanart.read_bytes()
                context = fanart_edit.context_for(name, tasks.get_task(name))
                info = fanart_edit.info(context)
                self.assertEqual((info['width'], info['height']), (width, height))
                self.assertIn(warning, info['warning'])
                self.assertEqual(info['nonstandard'], bool(warning))
                saved = fanart_edit.save(context, 90 if height > width else 0, None, 1.5)
                self.assertAlmostEqual(saved['width'] / saved['height'], 1.5, places=2)
                rotated = (height, width) if height > width else (width, height)
                self.assertLessEqual(saved['width'], rotated[0])
                self.assertLessEqual(saved['height'], rotated[1])
                self.assertTrue(saved['manual'])
                self.assertEqual((folder / 'fanart.original.jpg').read_bytes(), original)
                self.assertNotEqual(fanart.read_bytes(), original)

    def test_candidate_selection_uses_pl_and_restore_returns_original(self):
        folder, poster, fanart, _ = self.wide('pick')
        original = fanart.read_bytes()
        pl = io.BytesIO()
        Image.new('RGB', (800, 538), 'green').save(pl, 'JPEG')
        javdb = io.BytesIO()
        Image.new('RGB', (800, 438), 'red').save(javdb, 'JPEG')

        def fetch(url, proxies):
            return SimpleNamespace(content=(pl if 'pl.jpg' in url else javdb).getvalue())

        context = fanart_edit.context_for('pick', tasks.get_task('pick'))
        with patch.object(tasks, '_request_public_image', side_effect=fetch):
            listing = fanart_edit.candidates(context)
        self.assertTrue(listing['items'])
        recommended = next(item for item in listing['items'] if item['recommended'])
        self.assertIn('pl.jpg', recommended['url'])
        self.assertEqual((recommended['width'], recommended['height']), (800, 538))
        with patch.object(tasks, '_request_public_image', side_effect=fetch):
            selected = fanart_edit.select(context, recommended['token'])
        self.assertTrue(selected['selected'])
        self.assertEqual((selected['width'], selected['height']), (800, 538))
        saved = fanart_edit.save(context, 0, None, 1.5)
        self.assertAlmostEqual(saved['width'] / saved['height'], 1.5, places=2)
        self.assertLessEqual(saved['width'], 800)
        self.assertLessEqual(saved['height'], 538)
        fanart_edit.restore(fanart_edit.context_for('pick', tasks.get_task('pick')))
        self.assertEqual(fanart.read_bytes(), original)

    def test_media_fanart_write_failure_is_explicit(self):
        original = io.BytesIO()
        Image.new('RGB', (800, 538), 'magenta').save(original, 'JPEG')
        media_task = {'id': 'media-2', 'task_type': 'media', 'status': 'succeeded',
                      'progress': {'metadata': {'dvdid': 'SNOS-017'}}}
        current = {'content': original.getvalue()}

        def catalog_image(task_id, kind, index=0, content=None, **kwargs):
            if content is not None:
                raise OSError('read only media server')
            return SimpleNamespace(content=current['content'], headers={'Content-Type': 'image/jpeg'})

        with patch.object(media, 'catalog_image', side_effect=catalog_image):
            context = fanart_edit.context_for('media-2', media_task)
            info = fanart_edit.info(context)
            self.assertTrue(info['editable'])
            self.assertEqual((info['width'], info['height']), (800, 538))
            with self.assertRaises(cover_edit.CoverEditError) as error:
                fanart_edit.save(context, 0, None, 1.5)
        self.assertIn('媒体库横版主图写入失败', str(error.exception))

    def test_http_contract_fanart_edit_rotate_crop_save_original_restore(self):
        folder, poster, fanart, _ = self.wide('http-fanart')
        original = fanart.read_bytes()
        client = self.client()
        base = '/api/tasks/http-fanart/cover/edit/fanart'
        info = client.get(base)
        self.assertEqual(info.status_code, 200, info.text)
        self.assertTrue(info.json()['editable'])
        self.assertEqual(info.json()['height'], 438)
        preview = client.post(base + '/crop', json={
            'rotation': 0, 'ratio': 1.5, 'crop': {'x': 0, 'y': 0, 'width': 0.8, 'height': 0.8},
        })
        self.assertEqual(preview.status_code, 200, preview.text)
        self.assertAlmostEqual(preview.json()['width'] / preview.json()['height'], 1.5, places=2)
        saved = client.post(base + '/save', json={
            'rotation': 90, 'ratio': 1.5, 'crop': {'x': 0.05, 'y': 0.05, 'width': 0.8, 'height': 0.8},
        })
        self.assertEqual(saved.status_code, 200, saved.text)
        body = saved.json()
        self.assertTrue(body['ok'])
        self.assertTrue(body['manual'])
        self.assertAlmostEqual(body['width'] / body['height'], 1.5, places=2)
        self.assertEqual(client.get(base + '/original').content, original)
        self.assertEqual(client.get(body['urls']['cover']).status_code, 200)
        restored = client.post(base + '/restore')
        self.assertEqual(restored.status_code, 200, restored.text)
        self.assertTrue(restored.json()['restored'])
        self.assertEqual(fanart.read_bytes(), original)
        self.assertFalse((folder / fanart_edit.MANUAL_MARKER).exists())

    def test_image_retry_never_downloads_over_a_manual_fanart(self):
        folder, poster, fanart, _ = self.wide('retry-fanart')
        original = fanart.read_bytes()
        (folder / fanart_edit.MANUAL_MARKER).write_text('{}', encoding='utf-8')
        task = tasks.get_task('retry-fanart')
        source = {'url': 'https://c0.jdbstatic.com/covers/yx/yxd6zX.jpg', 'width': 800, 'height': 438,
                  'ratio': 1.8265, 'kind': 'javdb', 'standard': True, 'accepted': True,
                  'preferred': True, 'insufficient': False, 'nonstandard': False,
                  'sha12': 'preview', 'reason': ''}
        task['image_sources']['fanart_source'] = dict(source)
        tasks._persist(task)
        progress = {'image_sources': {'cover_urls': task['image_sources']['cover_urls'],
                                      'preview_pics': [], 'fanart_source': source},
                    'output': {'save_dir': str(folder), 'fanart_file': str(fanart),
                               'poster_file': str(poster)}}
        with patch.object(tasks, '_download_retry_image', side_effect=AssertionError('must not download')):
            tasks._retry_task_images(task, progress)
        self.assertEqual(fanart.read_bytes(), original)
        self.assertTrue((folder / fanart_edit.MANUAL_MARKER).is_file())
        self.assertEqual(tasks.get_task('retry-fanart')['image_sources']['fanart_source']['nonstandard'], False)

    def test_http_contract_prepared_canvas_for_the_dmm_fanart(self):
        folder, poster, fanart, _ = self.wide('http-pad')
        original_fanart = fanart.read_bytes()
        client = self.client()
        base = '/api/tasks/http-pad/cover/edit'
        info = client.get(base + '?source=fanart')
        self.assertEqual(info.status_code, 200, info.text)
        self.assertEqual((info.json()['width'], info.json()['height']), (800, 538))
        prepared = client.get(info.json()['urls']['edit'])
        self.assertEqual(prepared.status_code, 200)
        self.assertEqual(prepared.headers['content-type'], 'image/jpeg')
        with Image.open(io.BytesIO(prepared.content)) as image:
            self.assertEqual(image.size, (800, 538))
            self.assertEqual(image.getpixel((0, 0)), (0, 0, 0))
        saved = client.post(base + '/save', json={'rotation': 0, 'source': 'fanart'})
        self.assertEqual(saved.status_code, 200, saved.text)
        self.assertEqual((saved.json()['width'], saved.json()['height']), (378, 538))
        self.assertEqual(fanart.read_bytes(), original_fanart)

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
        self.assertEqual(preview_size, (378, 400))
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
        self.assertEqual((body['width'], body['height']), (480, 320))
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
