"""J route: one probe per file revision, bounded stills parallelism, one hardware probe.

Behaviour locks for the shared FFprobe cache, the per-gallery stills lock and the
single-flight hardware capability probe.  The preview + stills pair is the
post-scrape path where both jobs touch the same video at the same moment.
"""
from __future__ import annotations

import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import threading
import time
import unittest
from unittest.mock import patch

from PIL import Image

from javsp_web import ffmpeg_hwaccel as hw
from javsp_web import local_preview, local_stills
from javsp_web.local_preview import PreviewError
from javsp_web.local_stills import LocalStillsError

FFMPEG = shutil.which('ffmpeg')
requires_ffmpeg = unittest.skipIf(not FFMPEG, 'ffmpeg is not installed')


def video(path: Path, source: str, *extra: str) -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    command = [FFMPEG, '-nostdin', '-hide_banner', '-loglevel', 'error', '-f', 'lavfi', '-i', source,
               *extra, '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p', '-y', str(path)]
    subprocess.run(command, check=True, timeout=180, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    return path


def scraped_task(video_path: Path, task_id: str = 'film-j', *, fc2: bool = False) -> dict:
    item = {
        'id': task_id, 'status': 'succeeded', 'task_type': 'scrape',
        'input_directory': str(video_path), 'input_files': [str(video_path)],
        'progress': {'output': {'save_dir': str(video_path.parent)}},
    }
    if fc2:
        item['progress']['metadata'] = {'dvdid': 'FC2-1234567'}
    return item


class SpawnCounter:
    """Counts FFprobe/FFmpeg processes spawned by any module in this process."""

    def __init__(self) -> None:
        self.commands: list[tuple[str, list[str]]] = []
        self._real = subprocess.run
        self._patch = None

    def __enter__(self) -> 'SpawnCounter':
        counter = self

        def run(command, *args, **kwargs):
            if isinstance(command, (list, tuple)) and command:
                exe = Path(str(command[0])).name.lower()
                kind = 'ffprobe' if 'ffprobe' in exe else 'ffmpeg' if 'ffmpeg' in exe else ''
                if kind:
                    counter.commands.append((kind, [str(part) for part in command]))
            return counter._real(command, *args, **kwargs)

        self._patch = patch.object(subprocess, 'run', run)
        self._patch.start()
        return self

    def __exit__(self, *exc) -> None:
        self._patch.stop()

    def count(self, kind: str) -> int:
        return sum(1 for recorded, _ in self.commands if recorded == kind)

    def of(self, kind: str) -> list[list[str]]:
        return [command for recorded, command in self.commands if recorded == kind]


class JTestCase(unittest.TestCase):
    def setUp(self) -> None:
        self.folder = Path(self.enterContext(tempfile.TemporaryDirectory(prefix='j-preview-work-')))
        self._previous_data = local_preview.DATA_DIR
        local_preview.DATA_DIR = self.folder / 'data'
        local_preview._task_locks.clear()
        hw.reset()
        self.addCleanup(self._restore)

    def _restore(self) -> None:
        for thread in list(local_preview._active.values()):
            thread.join(timeout=20)
        local_preview._active.clear()
        local_preview._task_locks.clear()
        local_preview.DATA_DIR = self._previous_data
        hw.reset()


class ProbeReuseTests(JTestCase):
    """Same file revision + same parameters share one FFprobe process."""

    @requires_ffmpeg
    def test_preview_and_stills_share_one_probe_sequentially(self):
        clip = video(self.folder / 'FC2-PPV-1234567.mp4',
                     'testsrc2=size=320x180:rate=24:duration=40')
        item = scraped_task(clip, fc2=True)
        with SpawnCounter() as counter:
            local_preview.generate('share-1', item, force=True)
            local_stills.generate(item, 8)
        self.assertEqual(counter.count('ffprobe'), 1, counter.of('ffprobe'))

    @requires_ffmpeg
    def test_preview_and_stills_share_one_probe_when_started_together(self):
        clip = video(self.folder / 'FC2-PPV-7654321.mp4',
                     'testsrc2=size=320x180:rate=24:duration=40')
        item = scraped_task(clip, fc2=True)
        errors: list[BaseException] = []

        def run_preview() -> None:
            try:
                local_preview.generate('share-2', item, force=True)
            except BaseException as exc:  # noqa: BLE001 - the test reports it
                errors.append(exc)

        with SpawnCounter() as counter:
            thread = threading.Thread(target=run_preview)
            thread.start()
            stills = local_stills.generate(item, 8)
            thread.join(120)
        self.assertEqual(errors, [])
        self.assertEqual(stills.generated, 8)
        self.assertEqual(counter.count('ffprobe'), 1, counter.of('ffprobe'))

    @requires_ffmpeg
    def test_unchanged_file_is_probed_once_across_both_modules(self):
        clip = video(self.folder / 'ABC-123.mp4', 'testsrc2=size=320x180:rate=24:duration=40')
        with SpawnCounter() as counter:
            first, has_video = local_preview.video_metadata(clip)
            duration, stills_video = local_stills._probe(clip)
        self.assertEqual(counter.count('ffprobe'), 1)
        self.assertTrue(has_video and stills_video)
        self.assertAlmostEqual(duration, first['duration'], places=3)

    @requires_ffmpeg
    def test_rewritten_file_is_probed_again(self):
        clip = video(self.folder / 'ABC-124.mp4', 'testsrc2=size=320x180:rate=24:duration=40')
        with SpawnCounter() as counter:
            local_preview.video_metadata(clip)
            local_stills._probe(clip)
            self.assertEqual(counter.count('ffprobe'), 1)
            stat = clip.stat()
            with clip.open('ab') as stream:
                stream.write(b'\0')
            os.utime(clip, ns=(stat.st_atime_ns, stat.st_mtime_ns + 1_000_000_000))
            local_preview.video_metadata(clip)
            local_stills._probe(clip)
        # One probe for the new revision; the other module reuses it.
        self.assertEqual(counter.count('ffprobe'), 2)

    def test_failed_probe_is_never_cached(self):
        corrupt = self.folder / 'corrupt.mp4'
        corrupt.write_bytes(b'\x00\x01\x02 not a video')
        with SpawnCounter() as counter:
            with self.assertRaises(PreviewError):
                local_preview.video_metadata(corrupt)
            with self.assertRaises(LocalStillsError):
                local_stills._probe(corrupt)
        self.assertEqual(counter.count('ffprobe'), 2)

    def test_both_paths_report_the_same_probe_failure_text(self):
        corrupt = self.folder / 'broken.mp4'
        corrupt.write_bytes(b'definitely not a video')
        with self.assertRaises(PreviewError) as preview_error:
            local_preview.video_metadata(corrupt)
        with self.assertRaises(LocalStillsError) as stills_error:
            local_stills._probe(corrupt)
        self.assertEqual(str(preview_error.exception), str(stills_error.exception))
        self.assertTrue(str(preview_error.exception).startswith('无法读取视频信息：'))

    @requires_ffmpeg
    def test_failed_preview_probe_keeps_the_user_facing_reason(self):
        clip = video(self.folder / 'ABC-125.mp4', 'testsrc2=size=320x180:rate=24:duration=40')
        item = scraped_task(clip, 'no-probe')
        with patch.object(local_preview, '_binary',
                          side_effect=PreviewError('未找到 ffprobe，请先安装 ffmpeg 后重试（Docker 镜像已内置）')):
            with self.assertRaisesRegex(PreviewError, 'Docker 镜像已内置'):
                local_preview.generate('no-probe', item, force=True)
        self.assertEqual(local_preview.public_status('no-probe', item)['status'], 'failed')


class StillsParallelismTests(JTestCase):
    """Different galleries run side by side; one gallery never installs twice."""

    def test_two_galleries_reach_the_probe_together(self):
        first = self.folder / 'a' / 'FC2-PPV-1111111.mp4'
        second = self.folder / 'b' / 'FC2-PPV-2222222.mp4'
        for clip in (first, second):
            clip.parent.mkdir(parents=True, exist_ok=True)
            clip.write_bytes(b'placeholder')
        barrier = threading.Barrier(2, timeout=5)
        seen: list[str] = []

        def probe(video, timeout=20.0):
            seen.append(Path(video).parent.name)
            barrier.wait()
            raise LocalStillsError('probe-barrier')

        failures: list[BaseException] = []

        def run(item: dict) -> None:
            try:
                local_stills.generate(item, 8)
            except BaseException as exc:  # noqa: BLE001 - asserted below
                failures.append(exc)

        with patch.object(local_stills, '_probe', probe):
            threads = [threading.Thread(target=run, args=(scraped_task(clip, str(index), fc2=True),))
                       for index, clip in enumerate((first, second))]
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join(20)
        self.assertEqual(sorted(seen), ['a', 'b'])
        self.assertEqual(sorted(str(exc) for exc in failures), ['probe-barrier', 'probe-barrier'])

    def test_one_gallery_never_installs_over_another_request(self):
        clip = self.folder / 'FC2-PPV-3333333.mp4'
        clip.write_bytes(b'placeholder')
        item = scraped_task(clip, 'gallery-1', fc2=True)
        folder = clip.parent / 'extrafanart'
        folder.mkdir(parents=True)
        manual = folder / '0.png'
        Image.new('RGB', (640, 360), (30, 90, 150)).save(manual)
        manual_bytes = manual.read_bytes()
        overlap: list[int] = []
        active: list[int] = []
        inside = threading.Lock()
        original_install = local_stills._install

        def install(*args, **kwargs):
            with inside:
                active.append(1)
                overlap.append(len(active))
            try:
                time.sleep(0.03)
                return original_install(*args, **kwargs)
            finally:
                with inside:
                    active.pop()

        def extract(video_path, frames, *, timeout):
            for index, (_, target) in enumerate(frames):
                Image.new('RGB', (320, 180), (40 + index * 25, 90, 150)).save(target)
            return [True] * len(frames)

        results: list[object] = []
        errors: list[BaseException] = []

        def run() -> None:
            try:
                results.append(local_stills.generate(item, 8))
            except BaseException as exc:  # noqa: BLE001 - the test reports it
                errors.append(exc)

        with patch.object(local_stills, '_probe', lambda video, timeout=20.0: (60.0, True)), \
                patch.object(local_stills, '_extract_frames', extract), \
                patch.object(local_stills, '_install', install):
            threads = [threading.Thread(target=run) for _ in range(2)]
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join(60)

        self.assertEqual(errors, [])
        self.assertEqual(max(overlap), 1)
        self.assertEqual(manual.read_bytes(), manual_bytes)
        manifest = json.loads((folder / local_stills.MANIFEST_NAME).read_text(encoding='utf-8'))
        installed = sorted(path.name for path in folder.glob('fc2local-*.jpg'))
        self.assertEqual(installed, manifest['files'])
        self.assertEqual(len(installed), 8)
        self.assertEqual(sorted(getattr(result, 'generated', -1) for result in results), [0, 8])
        self.assertEqual([path for path in folder.iterdir() if path.name.startswith('.fc2local-')], [])

    def test_failed_stills_job_leaves_no_partial_state_and_retry_works(self):
        clip = self.folder / 'FC2-PPV-4444444.mp4'
        clip.write_bytes(b'placeholder')
        item = scraped_task(clip, 'gallery-2', fc2=True)
        folder = clip.parent / 'extrafanart'
        with patch.object(local_stills, '_probe', lambda video, timeout=20.0: (60.0, True)), \
                patch.object(local_stills, '_extract_frames', lambda *args, **kwargs: [False] * len(args[1])):
            with self.assertRaisesRegex(LocalStillsError, '未能从视频中提取有效画面'):
                local_stills.generate(item, 8)
        self.assertEqual([path.name for path in folder.iterdir()] if folder.is_dir() else [], [])

        def extract(video_path, frames, *, timeout):
            for index, (_, target) in enumerate(frames):
                Image.new('RGB', (320, 180), (60 + index * 20, 120, 160)).save(target)
            return [True] * len(frames)

        with patch.object(local_stills, '_probe', lambda video, timeout=20.0: (60.0, True)), \
                patch.object(local_stills, '_extract_frames', extract):
            result = local_stills.generate(item, 8)
        self.assertEqual(result.generated, 8)


class HardwareProbeTests(unittest.TestCase):
    """The health snapshot is polled concurrently; each capability probe runs once."""

    def setUp(self) -> None:
        hw.reset()
        self.addCleanup(hw.reset)

    @staticmethod
    def completed(returncode: int = 0, stdout: bytes = b'', stderr: bytes = b'') -> subprocess.CompletedProcess:
        return subprocess.CompletedProcess([], returncode, stdout, stderr)

    def test_concurrent_status_spawns_each_probe_once(self):
        counts: dict[str, int] = {}
        lock = threading.Lock()

        def count(key: str) -> None:
            with lock:
                counts[key] = counts.get(key, 0) + 1

        def handler(command, timeout):
            if '-hwaccels' in command:
                count('hwaccels')
                time.sleep(0.05)
                return self.completed(stdout=b'Hardware acceleration methods:\nvaapi\ncuda\n')
            if '-init_hw_device' not in command:
                return self.completed(stdout=b'ffmpeg version test-build')
            init = command[command.index('-init_hw_device') + 1]
            count(init.split('=')[0])
            time.sleep(0.02)
            if init.startswith('vaapi'):
                return self.completed()
            return self.completed(1, stderr=b'Cannot load libcuda.so.1')

        results: list[dict] = []
        with patch.object(hw, '_run', side_effect=handler), \
                patch.object(hw, '_device_prereq', return_value=('', '')), \
                patch.object(hw, '_auto_order', return_value=('vaapi', 'cuda')):
            threads = [threading.Thread(target=lambda: results.append(hw.status(environ={})))
                       for _ in range(8)]
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join(30)

        self.assertEqual(len(results), 8)
        self.assertEqual({result['effective']['name'] for result in results}, {'vaapi'})
        # One capability list, one working backend probe, one probe of the backend
        # that is listed but unusable.  Eight pollers must not multiply them.
        self.assertEqual(counts.get('hwaccels'), 1)
        self.assertEqual(counts.get('vaapi'), 1)
        self.assertEqual(counts.get('cuda'), 1)


class PreviewQueueTests(JTestCase):
    """Three near-simultaneous requests for one task generate one collage."""

    @requires_ffmpeg
    def test_concurrent_requests_generate_once(self):
        clip = video(self.folder / 'ABC-400.mp4', 'testsrc2=size=320x180:rate=24:duration=20')
        item = scraped_task(clip, 'queue-j')
        accepted = [local_preview.queue('queue-j', item, force=True) for _ in range(3)]
        deadline = time.monotonic() + 120
        while 'queue-j' in local_preview._active and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertEqual(sorted(accepted), [False, False, True])
        output = local_preview.preview_path('queue-j', item)
        self.assertIsNotNone(output)
        self.assertEqual(local_preview._load_state('queue-j')['status'], 'done')

    @requires_ffmpeg
    def test_same_name_in_two_folders_stays_separate(self):
        first = video(self.folder / 'one' / 'ABC-123.mp4', 'testsrc2=size=320x180:rate=24:duration=20')
        second = video(self.folder / 'two' / 'ABC-123.mp4', 'smptebars=size=320x180:rate=24:duration=20')
        left = local_preview.generate('same-a', scraped_task(first, 'same-a'), force=True)
        right = local_preview.generate('same-b', scraped_task(second, 'same-b'), force=True)
        self.assertNotEqual(left.path, right.path)
        self.assertNotEqual(Path(left.path).read_bytes(), Path(right.path).read_bytes())
        with Image.open(left.path) as image:
            image.load()
        with Image.open(right.path) as image:
            image.load()


if __name__ == '__main__':
    unittest.main()