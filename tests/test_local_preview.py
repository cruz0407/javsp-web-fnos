"""Film preview collage: metadata header, 40 frames, timestamps and API contract."""
from __future__ import annotations

import io
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest.mock import patch

from PIL import Image
from fastapi.testclient import TestClient

from javsp_web import local_preview as preview
from javsp_web import server, tasks
from javsp_web.local_preview import (
    FRAME_COLUMNS, FRAME_WIDTH, HEADER_HEIGHT, MAX_FRAMES, PreviewError, PreviewResult,
)

FFMPEG = shutil.which('ffmpeg')
requires_ffmpeg = unittest.skipIf(not FFMPEG, 'ffmpeg is not installed')


def video(path: Path, source: str, *extra: str, audio: bool = False) -> Path:
    command = [FFMPEG, '-nostdin', '-hide_banner', '-loglevel', 'error', '-f', 'lavfi', '-i', source]
    if audio:
        command += ['-f', 'lavfi', '-i', 'sine=frequency=440:duration=6', '-shortest', '-c:a', 'aac']
    command += [*extra, '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p', '-y', str(path)]
    subprocess.run(command, check=True, timeout=120, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    return path


def task_for(video_path: Path, *, task_id: str = 'film-preview') -> dict:
    return {
        'id': task_id, 'status': 'succeeded', 'task_type': 'scrape',
        'input_directory': str(video_path), 'input_files': [str(video_path)],
        'progress': {'output': {'save_dir': str(video_path.parent)}},
    }


def wait_until(predicate, timeout: float = 8.0) -> bool:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if predicate():
            return True
        time.sleep(0.02)
    return predicate()


def flat_image(path: Path, mode: str, value, size=(64, 36)) -> Path:
    Image.new(mode, size, value).save(path)
    return path


def split_image(path: Path, left, right, size=(64, 36)) -> Path:
    image = Image.new('RGB', size, left)
    image.paste(Image.new('RGB', (size[0] // 2, size[1]), right), (size[0] // 2, 0))
    image.save(path)
    return path


def checker_image(path: Path, low, high, size=(64, 36)) -> Path:
    image = Image.new('RGB', size, low)
    square = Image.new('RGB', (size[0] // 8, size[1] // 2), high)
    for index in range(4):
        image.paste(square, (index * size[0] // 4, 0))
    image.save(path)
    return path


def broken_image(path: Path) -> Path:
    path.write_bytes(b'not an image')
    return path


def cmyk_black_image(path: Path) -> Path:
    Image.new('RGB', (64, 36), 'black').convert('CMYK').save(path, 'JPEG')
    return path


class PreviewTestCase(unittest.TestCase):
    def setUp(self):
        self.folder = Path(self.enterContext(tempfile.TemporaryDirectory(prefix='film-preview-')))
        self.data_dir = self.folder / 'data'
        self._previous_data = preview.DATA_DIR
        preview.DATA_DIR = self.data_dir
        preview._task_locks.clear()
        self.addCleanup(self._restore)

    def _restore(self):
        for thread in list(preview._active.values()):
            thread.join(timeout=10)
        preview._active.clear()
        preview._task_locks.clear()
        preview.DATA_DIR = self._previous_data

    def assert_collage(self, path: Path, *, frames: int = MAX_FRAMES,
                       columns: int = FRAME_COLUMNS) -> None:
        self.assertTrue(path.is_file())
        expected = preview.collage_size(columns, frames)[:2]
        with Image.open(path) as image:
            self.assertEqual(image.size, expected)
            self.assertEqual(image.format, 'JPEG')
            image.load()
        self.assertGreaterEqual(frames, 1)


@requires_ffmpeg
class MetadataTests(PreviewTestCase):
    def test_header_metadata_has_every_rendered_field(self):
        clip = video(self.folder / 'ABC-123.mp4', 'testsrc2=size=640x360:rate=24:duration=8', audio=True)
        metadata, has_video = preview.video_metadata(clip)
        self.assertTrue(has_video)
        for key in ('filename', 'size', 'size_label', 'resolution', 'frame_rate', 'fps_label',
                    'video_codec', 'audio_codec', 'duration', 'duration_label'):
            self.assertIn(key, metadata)
            self.assertNotIn(metadata[key], ('', None))
        self.assertEqual(metadata['filename'], 'ABC-123.mp4')
        self.assertEqual(metadata['resolution'], '640x360')
        self.assertEqual(metadata['fps_label'], '24')
        self.assertEqual(metadata['video_codec'], 'H.264')
        self.assertEqual(metadata['audio_codec'], 'AAC')
        self.assertRegex(metadata['duration_label'], r'^00:00:\d{2}$')
        self.assertGreater(metadata['size'], 0)

    def test_audio_missing_is_reported_as_none(self):
        clip = video(self.folder / 'ABC-124.mp4', 'testsrc2=size=320x180:rate=10:duration=4')
        metadata, _ = preview.video_metadata(clip)
        self.assertEqual(metadata['audio_codec'], '无')

    def test_timestamp_labels_are_clock_values(self):
        self.assertEqual(preview._timestamp(0), '00:00:00')
        self.assertEqual(preview._timestamp(3661), '01:01:01')


@requires_ffmpeg
class CollageTests(PreviewTestCase):
    def test_long_video_has_forty_frames_four_columns_and_timestamps(self):
        clip = video(self.folder / 'ABC-200.mp4', 'testsrc2=size=640x360:rate=4:duration=90')
        item = task_for(clip, task_id='long-1')
        drawn = []
        original = preview._draw_timestamp

        def record(draw, x, y, timestamp):
            drawn.append((x, y, timestamp))
            return original(draw, x, y, timestamp)

        with patch.object(preview, '_draw_timestamp', record):
            result = preview.generate('long-1', item, force=True)

        self.assertEqual(result.status, 'done')
        self.assertEqual(result.frames_total, 40)
        self.assertEqual(result.frames_done, 40)
        self.assertGreaterEqual(result.frames_total, 1)
        self.assertLessEqual(result.frames_total, MAX_FRAMES)
        path = Path(result.path)
        self.assertEqual(path, self.folder / 'preview.jpg')
        self.assert_collage(path)
        self.assertEqual(len(drawn), 40)
        expected_x = {index * FRAME_WIDTH for index in range(FRAME_COLUMNS)}
        self.assertEqual({x for x, _, _ in drawn}, expected_x)
        expected_height = preview.collage_size(FRAME_COLUMNS, 40)[1]
        self.assertTrue(all(HEADER_HEIGHT <= y < expected_height for _, y, _ in drawn))
        timestamps = [timestamp for _, _, timestamp in drawn]
        self.assertEqual(timestamps, sorted(timestamps))
        self.assertGreater(timestamps[0], 0)
        self.assertLess(timestamps[-1], 90)
        self.assertGreater(timestamps[-1] - timestamps[0], 70)

    def test_two_column_layout_is_supported(self):
        clip = video(self.folder / 'ABC-208.mp4', 'testsrc2=size=320x180:rate=4:duration=20')
        drawn = []
        original = preview._draw_timestamp

        def record(draw, x, y, timestamp):
            drawn.append((x, y))
            return original(draw, x, y, timestamp)

        with patch.object(preview, '_draw_timestamp', record):
            result = preview.generate('two-col-1', task_for(clip, task_id='two-col-1'),
                                      force=True, columns=2)
        self.assertEqual(result.columns, 2)
        self.assertEqual({x for x, _ in drawn}, {0, FRAME_WIDTH})
        self.assert_collage(Path(result.path), frames=result.frames_done, columns=2)
        with Image.open(result.path) as image:
            self.assertEqual(image.width, 2 * FRAME_WIDTH)

    def test_short_video_uses_fewer_than_forty_frames(self):
        clip = video(self.folder / 'ABC-201.mp4', 'testsrc2=size=320x180:rate=4:duration=20')
        result = preview.generate('short-1', task_for(clip, task_id='short-1'), force=True)
        self.assertLess(result.frames_total, 40)
        self.assertEqual(result.frames_done, result.frames_total)
        self.assert_collage(Path(result.path), frames=result.frames_done)

    def test_static_video_keeps_one_distinct_frame(self):
        clip = video(self.folder / 'ABC-202.mp4', 'color=c=gray:size=320x180:rate=2:duration=60')
        result = preview.generate('static-1', task_for(clip, task_id='static-1'), force=True)
        self.assertEqual(result.frames_done, 1)
        self.assertGreater(result.frames_total, 1)
        self.assert_collage(Path(result.path), frames=1)

    def test_black_intro_frames_are_skipped(self):
        clip = self.folder / 'ABC-203.mp4'
        subprocess.run([FFMPEG, '-nostdin', '-hide_banner', '-loglevel', 'error',
                        '-f', 'lavfi', '-i', 'color=c=black:size=320x180:rate=2:duration=30',
                        '-f', 'lavfi', '-i', 'testsrc2=size=320x180:rate=2:duration=30',
                        '-filter_complex', '[0:v][1:v]concat=n=2:v=1:a=0[v]', '-map', '[v]',
                        '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p', '-y', str(clip)],
                       check=True, timeout=120, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        result = preview.generate('black-1', task_for(clip, task_id='black-1'), force=True)
        self.assertGreater(result.frames_done, 0)
        self.assertLess(result.frames_done, result.frames_total)
        self.assert_collage(Path(result.path), frames=result.frames_done)

    def test_regenerate_reuses_current_and_force_rebuilds(self):
        clip = video(self.folder / 'ABC-204.mp4', 'testsrc2=size=320x180:rate=4:duration=20')
        item = task_for(clip, task_id='regen-1')
        calls = []
        original = preview._compose

        def counting(frames, metadata, target, columns=preview.FRAME_COLUMNS):
            calls.append(len(frames))
            return original(frames, metadata, target, columns)

        with patch.object(preview, '_compose', counting):
            first = preview.generate('regen-1', item, force=False)
            second = preview.generate('regen-1', item, force=False)
            third = preview.generate('regen-1', item, force=True)
        self.assertFalse(first.reused)
        self.assertTrue(second.reused)
        self.assertEqual(len(calls), 2)
        self.assertFalse(third.reused)
        self.assert_collage(Path(third.path), frames=third.frames_done)

    def test_regeneration_is_not_reported_as_a_manual_preview(self):
        clip = video(self.folder / 'ABC-206.mp4', 'testsrc2=size=320x180:rate=4:duration=20')
        item = task_for(clip, task_id='regen-2')
        preview.generate('regen-2', item, force=True)
        with patch.object(preview, '_background'):
            self.assertTrue(preview.queue('regen-2', item, force=True, columns=2))
        state = preview._load_state('regen-2')
        self.assertEqual(state['status'], 'pending')
        self.assertTrue(state['output_digest'])
        status = preview.public_status('regen-2', item)
        # The generated preview.jpg still exists while the replacement runs; it
        # must not be served as an external manual preview with 0/0 frames.
        self.assertEqual(status['status'], 'pending')
        self.assertEqual((status['frames_done'], status['frames_total']), (0, 0))
        self.assertEqual(status['columns'], 2)

    def test_source_change_invalidates_cached_preview(self):
        clip = video(self.folder / 'ABC-205.mp4', 'testsrc2=size=320x180:rate=4:duration=20')
        item = task_for(clip, task_id='invalidate-1')
        result = preview.generate('invalidate-1', item, force=True)
        self.assertEqual(preview.public_status('invalidate-1', item)['status'], 'done')
        self.assertIsNotNone(preview.preview_path('invalidate-1', item))

        stat = clip.stat()
        os.utime(clip, ns=(stat.st_atime_ns, stat.st_mtime_ns + 1_000_000_000))
        status = preview.public_status('invalidate-1', item)
        self.assertEqual(status['status'], 'missing')
        self.assertEqual((status['frames_done'], status['frames_total']), (0, 0))
        self.assertIsNone(preview.preview_path('invalidate-1', item))

        rebuilt = preview.generate('invalidate-1', item, force=True)
        self.assertEqual(preview.public_status('invalidate-1', item)['status'], 'done')
        self.assert_collage(Path(rebuilt.path), frames=rebuilt.frames_done)

    def test_manual_preview_is_never_overwritten(self):
        clip = video(self.folder / 'ABC-206.mp4', 'testsrc2=size=320x180:rate=4:duration=20')
        manual = self.folder / 'preview.jpg'
        manual.write_bytes(b'manual-preview')
        result = preview.generate('manual-1', task_for(clip, task_id='manual-1'), force=True)
        self.assertEqual(manual.read_bytes(), b'manual-preview')
        self.assertNotEqual(Path(result.path), manual)
        self.assertEqual(Path(result.path).parent, self.data_dir / 'preview-cache')
        self.assert_collage(Path(result.path), frames=result.frames_done)
        self.assertEqual(preview.preview_path('manual-1', task_for(clip, task_id='manual-1')), Path(result.path))

    def test_replaced_output_preview_is_not_overwritten(self):
        clip = video(self.folder / 'ABC-209.mp4', 'testsrc2=size=320x180:rate=4:duration=20')
        item = task_for(clip, task_id='replace-1')
        first = preview.generate('replace-1', item, force=True)
        output = Path(first.path)
        self.assertEqual(output, self.folder / 'preview.jpg')
        output.write_bytes(b'user-replaced')
        rebuilt = preview.generate('replace-1', item, force=True)
        self.assertEqual(output.read_bytes(), b'user-replaced')
        self.assertEqual(Path(rebuilt.path).parent, self.data_dir / 'preview-cache')
        self.assert_collage(Path(rebuilt.path), frames=rebuilt.frames_done)

    def test_missing_video_reports_failure_state(self):
        item = task_for(self.folder / 'missing.mp4', task_id='missing-1')
        with self.assertRaisesRegex(PreviewError, '未找到可用的本地视频'):
            preview.generate('missing-1', item, force=True)
        status = preview.public_status('missing-1', item)
        self.assertEqual(status['status'], 'failed')
        self.assertIn('未找到可用的本地视频', status['error'])

    def test_missing_ffmpeg_is_a_user_facing_failure(self):
        clip = video(self.folder / 'ABC-207.mp4', 'testsrc2=size=320x180:rate=4:duration=20')
        item = task_for(clip, task_id='noffmpeg-1')
        with patch.object(preview, '_binary', side_effect=PreviewError('未找到 ffprobe，请先安装 ffmpeg 后重试（Docker 镜像已内置）')):
            with self.assertRaisesRegex(PreviewError, 'Docker 镜像已内置'):
                preview.generate('noffmpeg-1', item, force=True)
        status = preview.public_status('noffmpeg-1', item)
        self.assertEqual(status['status'], 'failed')
        self.assertIn('ffmpeg', status['error'])


@requires_ffmpeg
class PathAndIdentityTests(PreviewTestCase):
    def test_resolves_organized_input_and_indexed_video_paths(self):
        first = video(self.folder / 'ABC-300.mp4', 'testsrc2=size=320x180:rate=4:duration=4')
        second = video(self.folder / 'ABC-301.mp4', 'testsrc2=size=320x180:rate=4:duration=4')
        organized = {'input_directory': str(self.folder), 'input_files': [str(first)],
                     'file_organizer': {'organized_files': [str(second)]}}
        self.assertEqual(preview.resolve_video(organized), second)
        indexed = {'id': 'indexed-abc', 'task_type': 'scrape', 'input_directory': str(first)}
        self.assertEqual(preview.resolve_video(indexed), first)

    def test_media_library_paths_use_mappings_and_the_cache(self):
        first = video(self.folder / 'ABC-302.mp4', 'testsrc2=size=320x180:rate=4:duration=4')
        media = {'id': 'media-abc', 'task_type': 'media', 'input_directory': '/remote/library/ABC-302.mp4',
                 'progress': {'output': {'save_dir': '/remote/library'}}}
        with patch('javsp_web.media._local_roots', return_value=[str(first)]):
            self.assertEqual(preview.resolve_video(media), first)
        self.assertIsNone(preview.output_directory(media, first))

    def test_shared_folder_keeps_previews_per_task_id(self):
        first = video(self.folder / 'ABC-303.mp4', 'testsrc2=size=320x180:rate=4:duration=20')
        second = video(self.folder / 'ABC-304.mp4', 'testsrc2=size=320x180:rate=4:duration=20')
        one = preview.generate('shared-1', task_for(first, task_id='shared-1'), force=True)
        two = preview.generate('shared-2', task_for(second, task_id='shared-2'), force=True)
        self.assertNotEqual(one.path, two.path)
        self.assertEqual(Path(one.path).parent, self.data_dir / 'preview-cache')
        self.assertEqual(Path(two.path).parent, self.data_dir / 'preview-cache')
        self.assert_collage(Path(one.path), frames=one.frames_done)
        self.assert_collage(Path(two.path), frames=two.frames_done)


@requires_ffmpeg
class QueueTests(PreviewTestCase):
    def test_concurrent_queue_runs_once_per_task(self):
        clip = video(self.folder / 'ABC-400.mp4', 'testsrc2=size=320x180:rate=4:duration=4')
        item = task_for(clip, task_id='queued-1')
        started, release = threading.Event(), threading.Event()
        calls = []

        def fake_generate(task_id, item, *, force=True, log=None, **kwargs):
            calls.append(task_id)
            started.set()
            release.wait(5)
            return PreviewResult('done', 1, 1, str(self.folder / 'preview.jpg'))

        with patch.object(preview, 'generate', fake_generate):
            self.assertTrue(preview.queue('queued-1', item, force=True))
            self.assertTrue(started.wait(5))
            self.assertFalse(preview.queue('queued-1', item, force=True))
            release.set()
            self.assertTrue(wait_until(lambda: 'queued-1' not in preview._active))
        self.assertEqual(calls, ['queued-1'])

    def test_post_scrape_queue_failure_keeps_scrape_success(self):
        task = {'id': 'scrape-ok', 'status': 'succeeded', 'task_type': 'scrape',
                'input_directory': str(self.folder / 'ABC-401.mp4')}
        with patch('javsp_web.local_preview.queue', side_effect=RuntimeError('boom')):
            tasks._queue_local_preview(task)
        self.assertEqual(task['status'], 'succeeded')
        with patch('javsp_web.local_preview.queue', return_value=True):
            tasks._queue_local_preview(task)
        self.assertIn('影片预览图已加入后台生成队列', tasks._logs['scrape-ok'])
        tasks._logs.pop('scrape-ok', None)


@requires_ffmpeg
class RecoveryTests(PreviewTestCase):
    def test_valid_interrupted_state_becomes_done(self):
        clip = video(self.folder / 'ABC-450.mp4', 'testsrc2=size=320x180:rate=4:duration=4')
        item = task_for(clip, task_id='recover-1')
        result = preview.generate('recover-1', item, force=True)
        state = preview._load_state('recover-1')
        preview._write_state('recover-1', {**state, 'status': 'running', 'stage': 'extract'})
        with patch.object(preview, '_resolve_item', return_value=item):
            preview._recover_one(preview._state_path('recover-1'))
        self.assertEqual(preview._load_state('recover-1')['status'], 'done')
        self.assertEqual(preview.preview_path('recover-1', item), Path(result.path))

    def test_stale_interrupted_state_is_queued_again(self):
        clip = video(self.folder / 'ABC-451.mp4', 'testsrc2=size=320x180:rate=4:duration=4')
        item = task_for(clip, task_id='recover-2')
        source = preview._source_record(clip)
        preview._write_state('recover-2', {
            'status': 'running', 'stage': 'extract', 'frames_done': 3, 'frames_total': 10,
            'source': source, 'task_fingerprint': preview.task_fingerprint(item),
            'target': str(self.folder / 'missing-preview.jpg'), 'owner': 'generated',
        })
        with patch.object(preview, '_resolve_item', return_value=item), \
                patch.object(preview, 'queue', return_value=True) as queued:
            preview._recover_one(preview._state_path('recover-2'))
        queued.assert_called_once()
        self.assertEqual(queued.call_args.args[0], 'recover-2')


class FrameQualityTests(unittest.TestCase):
    """The black-frame rule shared by the preview and the FC2 stills paths."""

    def setUp(self):
        self.folder = Path(self.enterContext(tempfile.TemporaryDirectory(prefix='frame-quality-')))
        from javsp_web import local_stills

        self.stills = local_stills

    def cases(self):
        return [
            ('pure_black', lambda folder: flat_image(folder / 'a.png', 'RGB', (0, 0, 0)), True),
            ('mean_12_flat', lambda folder: flat_image(folder / 'b.png', 'L', 12), True),
            ('mean_13_flat', lambda folder: flat_image(folder / 'c.png', 'L', 13), True),
            ('mean_28_flat', lambda folder: flat_image(folder / 'd.png', 'L', 28), True),
            ('mean_29_flat', lambda folder: flat_image(folder / 'e.png', 'L', 29), False),
            ('mean_12_textured', lambda folder: split_image(folder / 'f.png', (0, 0, 0), (24, 24, 24)), True),
            ('mean_16_textured', lambda folder: split_image(folder / 'g.png', (0, 0, 0), (32, 32, 32)), False),
            ('dark_scene', lambda folder: checker_image(folder / 'h.png', (40, 40, 40), (90, 90, 90)), False),
            ('palette_black', lambda folder: flat_image(folder / 'i.png', 'P', 0), True),
            ('rgba_dark', lambda folder: flat_image(folder / 'j.png', 'RGBA', (20, 20, 20, 255)), True),
            ('cmyk_black', lambda folder: cmyk_black_image(folder / 'k.jpg'), True),
            ('broken', lambda folder: broken_image(folder / 'l.png'), True),
        ]

    def test_black_frame_thresholds_agree_on_both_paths(self):
        for name, build, expected in self.cases():
            with self.subTest(case=name):
                path = build(self.folder)
                self.assertEqual(preview.black_frame(path), expected)
                self.assertEqual(self.stills.black_frame(path), expected)

    def test_missing_frame_counts_as_black_on_both_paths(self):
        missing = self.folder / 'missing.png'
        self.assertTrue(preview.black_frame(missing))
        self.assertTrue(self.stills.black_frame(missing))

    def test_both_paths_share_one_frame_quality_implementation(self):
        from javsp_web import frame_quality

        self.assertIs(preview.black_frame, frame_quality.black_frame)
        self.assertIs(self.stills.black_frame, frame_quality.black_frame)

    def test_frame_quality_import_does_not_initialise_ffmpeg(self):
        code = ('import sys, javsp_web.frame_quality as quality; '
                "assert 'javsp_web.ffmpeg_hwaccel' not in sys.modules, sorted(sys.modules); "
                "assert 'javsp_web.local_preview' not in sys.modules; "
                "assert 'javsp_web.local_stills' not in sys.modules; "
                'assert quality.black_frame')
        result = subprocess.run([sys.executable, '-c', code],
                                cwd=str(Path(__file__).resolve().parents[1]),
                                capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_accept_frame_keeps_the_same_segments_on_both_paths(self):
        from javsp_web.artwork_validation import StillDuplicates

        builders = [
            ('001', lambda folder: flat_image(folder / '001.png', 'RGB', (0, 0, 0))),
            ('002', lambda folder: checker_image(folder / '002.png', (40, 40, 40), (90, 90, 90))),
            ('003', lambda folder: Path(shutil.copyfile(folder / '002.png', folder / '003.png'))),
            ('004', lambda folder: flat_image(folder / '004.png', 'RGB', (20, 20, 20))),
            ('005', lambda folder: checker_image(folder / '005.png', (10, 10, 10), (200, 200, 200))),
            ('006', lambda folder: broken_image(folder / '006.png')),
        ]
        preview_folder = self.folder / 'preview'
        stills_folder = self.folder / 'stills'
        preview_folder.mkdir()
        stills_folder.mkdir()

        preview_accepted = []
        seen = StillDuplicates()
        for index, (_, build) in enumerate(builders, start=1):
            preview._accept_frame(build(preview_folder), float(index), seen, preview_accepted)

        stills_accepted = []
        seen = StillDuplicates()
        for _, build in builders:
            self.stills._accept_frame(build(stills_folder), seen, stills_accepted)

        preview_segments = [int(round(timestamp)) for _, timestamp in preview_accepted]
        stills_segments = [int(path.stem) for path in stills_accepted]
        self.assertEqual(preview_segments, [2, 5])
        self.assertEqual(stills_segments, preview_segments)
        self.assertEqual(sorted(path.name for path in preview_folder.iterdir()), ['002.png', '005.png'])
        self.assertEqual(sorted(path.name for path in stills_folder.iterdir()), ['002.png', '005.png'])

    def test_preview_keeps_forty_frames_for_long_and_fewer_for_short_clips(self):
        self.assertEqual(preview.frame_total(120), 40)
        self.assertEqual(preview.frame_total(6000), 40)
        self.assertEqual(preview.frame_total(20), 8)
        self.assertEqual(preview.frame_total(1), 1)


@requires_ffmpeg
class PreviewApiTests(PreviewTestCase):
    def setUp(self):
        super().setUp()
        self.client = TestClient(server.app)
        previous = dict(server.app.dependency_overrides)
        self.addCleanup(lambda: (server.app.dependency_overrides.clear(),
                                server.app.dependency_overrides.update(previous)))
        self.clip = video(self.folder / 'ABC-500.mp4', 'testsrc2=size=320x180:rate=4:duration=20')
        self.item = task_for(self.clip, task_id='api-1')

    def login(self):
        server.app.dependency_overrides[server.current_user] = lambda: {'username': 'operator', 'role': 'operator'}

    def test_authentication_is_required(self):
        server.app.dependency_overrides.pop(server.current_user, None)
        self.assertEqual(self.client.get('/api/tasks/api-1/preview').status_code, 401)
        self.assertEqual(self.client.get('/api/tasks/api-1/preview/status').status_code, 401)
        self.assertEqual(self.client.post('/api/tasks/api-1/preview').status_code, 401)

    def test_missing_task_returns_404(self):
        self.login()
        with patch.object(server, '_film_detail', return_value=None):
            self.assertEqual(self.client.get('/api/tasks/nope/preview').status_code, 404)
            self.assertEqual(self.client.get('/api/tasks/nope/preview/status').status_code, 404)
            self.assertEqual(self.client.post('/api/tasks/nope/preview').status_code, 404)

    def test_unknown_preview_returns_404(self):
        self.login()
        with patch.object(server, '_film_detail', return_value=self.item):
            self.assertEqual(self.client.get('/api/tasks/api-1/preview').status_code, 404)
            status = self.client.get('/api/tasks/api-1/preview/status')
        self.assertEqual(status.status_code, 200)
        self.assertEqual(status.json()['status'], 'missing')

    def test_generated_preview_is_served_as_jpeg_and_reported_on_detail(self):
        generated = preview.generate('api-1', self.item, force=True)
        self.login()
        with patch.object(server, '_film_detail', return_value=self.item), \
                patch.object(preview, 'queue', return_value=True):
            response = self.client.get('/api/tasks/api-1/preview')
            status = self.client.get('/api/tasks/api-1/preview/status')
            detail = self.client.get('/api/tasks/api-1')
            queued = self.client.post('/api/tasks/api-1/preview')
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.headers['content-type'], 'image/jpeg')
        with Image.open(io.BytesIO(response.content)) as image:
            self.assertEqual(image.size, preview.collage_size(FRAME_COLUMNS, generated.frames_done)[:2])
            image.load()
        self.assertEqual(status.json()['status'], 'done')
        self.assertEqual(status.json()['frames_total'], generated.frames_total)
        self.assertEqual(status.json()['frames_done'], generated.frames_done)
        self.assertEqual(detail.json()['preview_status'], 'done')
        self.assertEqual(detail.json()['frames_done'], generated.frames_done)
        self.assertEqual(detail.json()['frames_total'], generated.frames_total)
        self.assertEqual(queued.status_code, 202)
        self.assertEqual(queued.json(), {'status': 'queued'})
