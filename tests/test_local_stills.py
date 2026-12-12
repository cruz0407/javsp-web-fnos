"""FC2 local frame extraction: segmentation, filtering, naming and idempotency."""
from __future__ import annotations

import json
from pathlib import Path
import random
import re
import shutil
import subprocess
import tempfile
import unittest

from PIL import Image
from fastapi.testclient import TestClient

from javsp_web import local_preview, local_stills, server
from javsp_web.local_stills import (
    MANIFEST_NAME, LocalStillsError, LocalStillsResult, generate, normalize_fc2, settings, task_fc2_code,
)

FFMPEG = shutil.which('ffmpeg')
requires_ffmpeg = unittest.skipIf(not FFMPEG, 'ffmpeg is not installed')


def video(path: Path, source: str, *extra: str) -> Path:
    command = [FFMPEG, '-nostdin', '-hide_banner', '-loglevel', 'error', '-f', 'lavfi', '-i', source,
               *extra, '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p', '-y', str(path)]
    subprocess.run(command, check=True, timeout=120, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    return path


def task_for(video_path: Path, *, identifier: str = 'FC2-PPV-1234567') -> dict:
    return {
        'id': 'fc2-test', 'status': 'succeeded', 'task_type': 'scrape',
        'input_directory': str(video_path), 'input_files': [str(video_path)],
        'progress': {'metadata': {'dvdid': identifier}, 'output': {'save_dir': str(video_path.parent)}},
    }


def gallery(task: dict) -> Path:
    return Path(task['progress']['output']['save_dir']) / 'extrafanart'


class FC2IdentifierTests(unittest.TestCase):
    def test_accepts_fc2_ppv_and_fc2_with_mixed_separators(self):
        self.assertEqual(normalize_fc2('FC2-PPV-1234567'), 'FC2-1234567')
        self.assertEqual(normalize_fc2('FC2_123456'), 'FC2-123456')
        self.assertEqual(normalize_fc2('fc2 ppv 7654321'), 'FC2-7654321')
        self.assertEqual(normalize_fc2('[FC2-PPV-1234567] title.mp4'), 'FC2-1234567')
        self.assertIsNone(normalize_fc2('ABC-123'))
        self.assertIsNone(normalize_fc2('FC2 平台介绍'))

    def test_task_identity_prefers_metadata_then_input_name(self):
        self.assertEqual(task_fc2_code({'progress': {'metadata': {'dvdid': 'FC2-7654321'}}}), 'FC2-7654321')
        self.assertEqual(task_fc2_code({'input_directory': '/media/FC2-PPV-765432'}), 'FC2-765432')
        self.assertIsNone(task_fc2_code({'progress': {'metadata': {'dvdid': 'ABC-123'}}}))

    def test_base_config_publishes_the_opt_in_defaults(self):
        from javsp_web.config_validation import load_base_config, validate_config_data

        base = load_base_config()
        self.assertEqual(base['summarizer']['fc2_stills'], {'enabled': False, 'count': 8})
        validate_config_data(base)

    def test_old_preset_without_section_stays_disabled(self):
        with tempfile.TemporaryDirectory() as folder:
            config = Path(folder) / 'config.yml'
            config.write_text('summarizer:\n  extra_fanarts:\n    enabled: true\n', encoding='utf-8')
            self.assertEqual(settings({'config_path': str(config)}), (False, 8))
            self.assertEqual(settings({}), (False, 8))
            config.write_text('summarizer:\n  fc2_stills:\n    enabled: true\n    count: 6\n', encoding='utf-8')
            self.assertEqual(settings({'config_path': str(config)}), (True, 6))
            config.write_text('summarizer:\n  fc2_stills:\n    enabled: true\n    count: 99\n', encoding='utf-8')
            self.assertEqual(settings({'config_path': str(config)}), (True, 24))


@requires_ffmpeg
class FC2LocalStillsTests(unittest.TestCase):
    def setUp(self):
        self.folder = Path(self.enterContext(tempfile.TemporaryDirectory(prefix='fc2-local-stills-')))
        self.video = video(self.folder / 'FC2-PPV-1234567.mp4',
                           'testsrc2=size=320x180:rate=2:duration=90')
        self.task = task_for(self.video)

    def test_long_video_defaults_to_eight_and_keeps_existing_stills(self):
        gallery(self.task).mkdir(parents=True)
        existing = gallery(self.task) / '0.png'
        Image.new('RGB', (640, 360), (30, 90, 150)).save(existing)
        original = existing.read_bytes()

        result = generate(self.task, 8)

        self.assertFalse(result.reused)
        self.assertEqual(result.generated, 8)
        self.assertEqual(result.skipped, 0)
        self.assertEqual(existing.read_bytes(), original)
        managed = sorted(path.name for path in gallery(self.task).glob('fc2local-*.jpg'))
        self.assertEqual(managed, [f'fc2local-{index:03d}.jpg' for index in range(1, 9)])
        self.assertEqual(result.total, 9)
        manifest = json.loads((gallery(self.task) / MANIFEST_NAME).read_text(encoding='utf-8'))
        self.assertEqual(manifest['count'], 8)
        self.assertEqual(manifest['files'], managed)

    def test_custom_count_and_rerun_is_idempotent(self):
        first = generate(self.task, 8)
        second = generate(self.task, 8)
        self.assertFalse(first.reused)
        self.assertTrue(second.reused)
        self.assertEqual(second.generated, 0)
        self.assertEqual(len(list(gallery(self.task).glob('fc2local-*.jpg'))), 8)

        changed = generate(self.task, 5)
        self.assertFalse(changed.reused)
        self.assertEqual(changed.generated, 5)
        self.assertEqual(len(list(gallery(self.task).glob('fc2local-*.jpg'))), 5)

    def test_black_frames_are_skipped_without_failing_the_batch(self):
        black = self.folder / 'FC2-PPV-2222222.mp4'
        # Build one 120s video whose first half is black and second half is moving.
        subprocess.run([FFMPEG, '-nostdin', '-hide_banner', '-loglevel', 'error',
                        '-f', 'lavfi', '-i', 'color=c=black:size=320x180:rate=2:duration=60',
                        '-f', 'lavfi', '-i', 'testsrc2=size=320x180:rate=2:duration=60',
                        '-filter_complex', '[0:v][1:v]concat=n=2:v=1:a=0[v]', '-map', '[v]',
                        '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p', '-y', str(black)],
                       check=True, timeout=120, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        task = task_for(black)
        result = generate(task, 8)
        self.assertGreater(result.skipped, 0)
        self.assertGreater(result.generated, 0)
        self.assertEqual(result.generated + result.skipped, 8)

    def test_identical_frames_are_reduced_to_one(self):
        static = self.folder / 'FC2-PPV-3333333.mp4'
        video(static, 'color=c=gray:size=320x180:rate=2:duration=60')
        result = generate(task_for(static), 8)
        self.assertEqual(result.generated, 1)
        self.assertEqual(result.skipped, 7)

    def test_short_and_audio_only_videos_raise_clear_errors(self):
        short = video(self.folder / 'FC2-PPV-4444444.mp4',
                      'testsrc2=size=320x180:rate=2:duration=10')
        with self.assertRaisesRegex(LocalStillsError, '短于'):
            generate(task_for(short), 8)

        audio = self.folder / 'FC2-PPV-5555555.mp4'
        subprocess.run([FFMPEG, '-nostdin', '-hide_banner', '-loglevel', 'error', '-f', 'lavfi',
                        '-i', 'sine=frequency=440:duration=5', '-c:a', 'aac', '-y', str(audio)],
                       check=True, timeout=60, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        with self.assertRaisesRegex(LocalStillsError, '画面轨道'):
            generate(task_for(audio), 8)

    def test_non_fc2_is_rejected_before_ffmpeg(self):
        other = self.video.with_name('ABC-123.mp4')
        self.video.rename(other)
        task = task_for(other, identifier='ABC-123')
        with self.assertRaisesRegex(LocalStillsError, '仅 FC2'):
            generate(task, 8)
        self.assertFalse(gallery(task).exists())

    def test_missing_video_reports_the_real_problem(self):
        self.video.unlink()
        with self.assertRaisesRegex(LocalStillsError, '未找到本地视频'):
            generate(self.task, 8)


class LocalStillsApiTests(unittest.TestCase):
    def setUp(self):
        from unittest.mock import patch

        self.client = TestClient(server.app)
        previous = dict(server.app.dependency_overrides)
        self.addCleanup(lambda: (server.app.dependency_overrides.clear(), server.app.dependency_overrides.update(previous)))
        server.app.dependency_overrides[server.current_user] = lambda: {'username': 'operator', 'role': 'operator'}
        self.item = {'id': 'film-1', 'status': 'succeeded', 'task_type': 'scrape',
                     'progress': {'metadata': {'dvdid': 'FC2-123456'}, 'output': {'save_dir': '/media/film'}}}
        self.patch = patch.object(server, '_film_detail', return_value=self.item)
        self.patch.start()
        self.addCleanup(self.patch.stop)

    def test_non_fc2_and_media_records_are_rejected(self):
        self.item['progress']['metadata']['dvdid'] = 'ABC-123'
        response = self.client.post('/api/tasks/film-1/stills/generate')
        self.assertEqual(response.status_code, 400)
        self.assertIn('仅 FC2', response.json()['detail'])

        self.item.update(task_type='media', progress={'metadata': {'dvdid': 'FC2-123456'}})
        response = self.client.post('/api/tasks/media-1/stills/generate')
        self.assertEqual(response.status_code, 400)
        self.assertIn('媒体库影片', response.json()['detail'])

    def test_fc2_record_returns_generated_count(self):
        from unittest.mock import patch

        with (
            patch('javsp_web.local_stills.generate', return_value=LocalStillsResult(
                generated=8, reused=False, folder='/media/film/extrafanart', total=9, message='已生成 8 张本地剧照')),
            patch('javsp_web.task_store.update_fanart_count') as update,
        ):
            response = self.client.post('/api/tasks/film-1/stills/generate')
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json()['count'], 9)
        self.assertEqual(response.json()['message'], '已生成 8 张本地剧照')
        update.assert_called_once_with('film-1', 9)


@requires_ffmpeg
class CrossPathFrameTests(unittest.TestCase):
    """The FC2 stills and the film preview must agree on what a usable frame is."""

    def setUp(self):
        self.folder = Path(self.enterContext(tempfile.TemporaryDirectory(prefix='fc2-cross-')))
        self._previous_data = local_preview.DATA_DIR
        local_preview.DATA_DIR = self.folder / 'data'
        local_preview._task_locks.clear()
        self.addCleanup(self._restore)

    def _restore(self):
        for thread in list(local_preview._active.values()):
            thread.join(timeout=10)
        local_preview._active.clear()
        local_preview._task_locks.clear()
        local_preview.DATA_DIR = self._previous_data

    def preview_run(self, clip: Path) -> tuple[object, list[str]]:
        item = task_for(clip, identifier='FC2-1234567')
        logs: list[str] = []
        try:
            return local_preview.generate('fc2-test', item, force=True, log=logs.append), logs
        except local_preview.PreviewError as exc:
            return exc, logs

    def assert_same_rejection(self, clip: Path) -> None:
        with self.assertRaises(LocalStillsError) as stills_error:
            generate(task_for(clip), 8)
        failure, _ = self.preview_run(clip)
        self.assertIsInstance(failure, local_preview.PreviewError)
        self.assertEqual(str(stills_error.exception), str(failure))
        self.assertIn('未能从视频中提取有效画面', str(failure))

    def test_pure_black_video_is_rejected_with_the_same_reason_on_both_paths(self):
        clip = video(self.folder / 'FC2-PPV-6666666.mp4', 'color=c=black:size=320x180:rate=2:duration=30')
        self.assert_same_rejection(clip)

    def test_flat_dark_video_counts_as_black_on_both_paths(self):
        clip = video(self.folder / 'FC2-PPV-6666667.mp4',
                     'color=c=0x141414:size=320x180:rate=2:duration=30')
        self.assert_same_rejection(clip)

    def test_dark_textured_scene_is_kept_on_both_paths(self):
        clip = video(self.folder / 'FC2-PPV-6666668.mp4',
                     'testsrc2=size=320x180:rate=2:duration=30', '-vf', 'eq=brightness=-0.4')
        stills = generate(task_for(clip), 8)
        self.assertEqual((stills.generated, stills.skipped), (8, 0))
        preview_result, logs = self.preview_run(clip)
        self.assertEqual(preview_result.status, 'done')
        self.assertEqual(preview_result.frames_done, preview_result.frames_total)
        self.assertNotIn('跳过', logs[-1])

    def test_half_black_video_summaries_skip_the_same_span_on_both_paths(self):
        clip = self.folder / 'FC2-PPV-6666669.mp4'
        subprocess.run([FFMPEG, '-nostdin', '-hide_banner', '-loglevel', 'error',
                        '-f', 'lavfi', '-i', 'color=c=black:size=320x180:rate=2:duration=15',
                        '-f', 'lavfi', '-i', 'testsrc2=size=320x180:rate=2:duration=15',
                        '-filter_complex', '[0:v][1:v]concat=n=2:v=1:a=0[v]', '-map', '[v]',
                        '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p', '-y', str(clip)],
                       check=True, timeout=120, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        stills = generate(task_for(clip), 8)
        self.assertEqual(stills.generated + stills.skipped, 8)
        self.assertGreaterEqual(stills.skipped, 3)
        self.assertGreaterEqual(stills.generated, 3)
        self.assertIn('未生成', stills.message)

        preview_result, logs = self.preview_run(clip)
        match = re.search(r'(\d+)/(\d+) 帧(?:，(\d+) 段跳过)', logs[-1])
        self.assertIsNotNone(match, logs[-1])
        self.assertEqual(int(match[1]), preview_result.frames_done)
        self.assertEqual(int(match[2]), preview_result.frames_total)
        self.assertGreaterEqual(int(match[3]), 1)
        self.assertEqual(int(match[1]) + int(match[3]), int(match[2]))

    def test_sampling_windows_cover_the_same_segments_on_both_paths(self):
        for duration, total in ((30.0, 8), (30.0, 13), (90.0, 40), (300.0, 8)):
            with self.subTest(duration=duration, total=total):
                margin = max(2.0, min(60.0, duration * 0.05))
                self.assertEqual(local_preview._range(duration), (margin, duration - margin))
                start, end = local_preview._range(duration)
                width = (end - start) / total
                for index in (0, total // 2, total - 1):
                    left, right = start + index * width, start + (index + 1) * width
                    for module, factor in ((local_preview, 0.2), (local_stills, 0.15)):
                        points = module._pick_points(start, end, index, total, random.Random(7))
                        self.assertEqual(len(points), 4)
                        inset = min(width * factor, 1.0)
                        for value in points:
                            self.assertGreaterEqual(value, left + inset - 1e-9)
                            self.assertLessEqual(value, right - inset + 1e-9)


class FC2PostProcessTests(unittest.TestCase):
    def setUp(self):
        from javsp_web import tasks

        self.tasks = tasks
        self.folder = Path(self.enterContext(tempfile.TemporaryDirectory(prefix='fc2-post-')))
        self.config = self.folder / 'config.yml'
        self.task = {'id': 'fc2-task', 'status': 'succeeded', 'task_type': 'scrape',
                     'config_path': str(self.config),
                     'progress': {'metadata': {'dvdid': 'FC2-123456'}, 'output': {'save_dir': str(self.folder)}}}

    def write(self, enabled=True, count=8):
        self.config.write_text('summarizer:\n  fc2_stills:\n'
                               f'    enabled: {str(enabled).lower()}\n    count: {count}\n', encoding='utf-8')

    def test_enabled_fc2_generates_and_keeps_scrape_success(self):
        from unittest.mock import patch

        self.write()
        with patch('javsp_web.local_stills.generate', return_value=LocalStillsResult(
                generated=8, reused=False, folder=str(self.folder), total=8, message='已生成 8 张本地剧照')) as generate:
            self.tasks._generate_fc2_local_stills(self.task)
        self.assertEqual(self.task['status'], 'succeeded')
        generate.assert_called_once()
        self.assertIn('已生成 8 张本地剧照', self.tasks._logs['fc2-task'])

    def test_disabled_and_non_fc2_skip_without_running_ffmpeg(self):
        from unittest.mock import patch

        self.write(enabled=False)
        with patch('javsp_web.local_stills.generate') as generate:
            self.tasks._generate_fc2_local_stills(self.task)
        generate.assert_not_called()

        self.write(enabled=True)
        self.task['progress']['metadata']['dvdid'] = 'ABC-123'
        self.task['input_directory'] = str(self.folder / 'ABC-123.mp4')
        with patch('javsp_web.local_stills.generate') as generate:
            self.tasks._generate_fc2_local_stills(self.task)
        generate.assert_not_called()

    def test_extraction_errors_are_logged_and_never_fail_the_scrape(self):
        from unittest.mock import patch

        self.write()
        with patch('javsp_web.local_stills.generate', side_effect=LocalStillsError('未找到本地视频文件')):
            self.tasks._generate_fc2_local_stills(self.task)
        self.assertEqual(self.task['status'], 'succeeded')
        self.assertIn('FC2 本地剧照未生成：未找到本地视频文件', self.tasks._logs['fc2-task'])
