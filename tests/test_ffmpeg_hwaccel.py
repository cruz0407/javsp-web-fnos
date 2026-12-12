"""FFmpeg hardware decode: auto probing, explicit backends, software fallback."""
from __future__ import annotations

import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import threading
import time
import unittest
from unittest.mock import patch

from PIL import Image, ImageChops, ImageStat

from javsp_web import ffmpeg_hwaccel as hw
from javsp_web import local_preview as preview
from javsp_web.ffmpeg_hwaccel import Decoder

FFMPEG = shutil.which('ffmpeg')
requires_ffmpeg = unittest.skipIf(not FFMPEG, 'ffmpeg is not installed')


def completed(returncode: int = 0, stdout: bytes = b'', stderr: bytes = b'') -> subprocess.CompletedProcess:
    return subprocess.CompletedProcess([], returncode, stdout, stderr)


def jpeg(path: Path, size: tuple[int, int] = (8, 8), color: int = 90) -> None:
    Image.new('RGB', size, (color, color, color)).save(path, 'JPEG')


class Recorder:
    """Records every command and lets each test answer it."""

    def __init__(self, handler):
        self.handler = handler
        self.commands: list[list[str]] = []

    def __call__(self, command, *, timeout):
        self.commands.append(list(command))
        return self.handler(command, timeout)

    def containing(self, flag: str) -> list[list[str]]:
        return [command for command in self.commands if flag in command]


class DetectionTests(unittest.TestCase):
    def setUp(self):
        hw.reset()
        self.addCleanup(hw.reset)

    def test_none_never_runs_a_probe(self):
        recorder = Recorder(lambda command, timeout: self.fail('probe must not run'))
        with patch.object(hw, '_run', recorder):
            decoder = hw.detect(ffmpeg='/usr/bin/ffmpeg',
                                environ={hw.ENV_NAME: 'none'}, force=True)
        self.assertEqual((decoder.requested, decoder.name), ('none', 'none'))
        self.assertFalse(decoder.is_hardware)
        self.assertEqual(recorder.commands, [])

    def test_aliases_and_unknown_values_stay_software(self):
        recorder = Recorder(lambda command, timeout: self.fail('probe must not run'))
        with patch.object(hw, '_run', recorder):
            self.assertEqual(hw.detect(ffmpeg='/ffmpeg', environ={hw.ENV_NAME: 'off'}, force=True).name,
                             'none')
            unknown = hw.detect(ffmpeg='/ffmpeg', environ={hw.ENV_NAME: 'nvenc'}, force=True)
        self.assertEqual(unknown.name, 'none')
        self.assertIn('不支持的硬件解码策略', unknown.reason)
        self.assertEqual(recorder.commands, [])

    def test_default_is_auto_and_probes_the_first_working_backend(self):
        init = []

        def handler(command, timeout):
            if '-hwaccels' in command:
                return completed(stdout=b'Hardware acceleration methods:\nvaapi\ncuda\n')
            if '-init_hw_device' in command:
                init.append(command[command.index('-init_hw_device') + 1])
                return completed(1 if 'vaapi' in init[-1] else 0,
                                 stderr=b'Cannot open device' if 'vaapi' in init[-1] else b'')
            return completed(1)

        with patch.object(hw, '_run', side_effect=handler), \
                patch.object(hw, '_auto_order', return_value=('vaapi', 'cuda')), \
                patch.object(hw, '_device_prereq', return_value=('', '')):
            decoder = hw.detect(ffmpeg='/usr/bin/ffmpeg', environ={}, force=True)
        self.assertEqual(decoder.requested, 'auto')
        self.assertEqual(decoder.name, 'cuda')
        self.assertEqual(init, ['vaapi=javsp_probe', 'cuda=javsp_probe'])

    def test_explicit_vaapi_passes_the_render_node(self):
        recorder = Recorder(lambda command, timeout: completed(
            stdout=b'vaapi\n' if '-hwaccels' in command else b''))
        with patch.object(hw, '_run', recorder), \
                patch.object(hw, '_device_prereq', return_value=('/dev/dri/renderD128', '')):
            decoder = hw.detect(ffmpeg='/usr/bin/ffmpeg',
                                environ={hw.ENV_NAME: 'vaapi'}, force=True)
        self.assertEqual(decoder.name, 'vaapi')
        self.assertEqual(decoder.device, '/dev/dri/renderD128')
        init = recorder.containing('-init_hw_device')[0]
        self.assertIn('vaapi=javsp_probe:/dev/dri/renderD128', init)
        self.assertEqual(hw.input_args(decoder), ['-hwaccel', 'vaapi',
                                                  '-hwaccel_device', '/dev/dri/renderD128'])

    def test_missing_docker_device_keeps_software(self):
        recorder = Recorder(lambda command, timeout: completed(stdout=b'vaapi\nqsv\n'))
        with patch.object(hw, '_run', recorder), \
                patch.object(hw, '_device_prereq', return_value=('', '未发现 /dev/dri/renderD* 设备')):
            decoder = hw.detect(ffmpeg='/usr/bin/ffmpeg',
                                environ={hw.ENV_NAME: 'auto'}, force=True)
        self.assertEqual(decoder.name, 'none')
        self.assertIn('/dev/dri', decoder.reason)
        self.assertEqual(recorder.containing('-init_hw_device'), [])

    def test_missing_render_node_stays_in_auto_reason_after_cuda(self):
        """The cuda fallback must not hide the Intel render-node hint."""

        def prereq(name):
            if name in {'vaapi', 'qsv'}:
                return '', '未发现 /dev/dri/renderD* 设备（Docker 需要 --device /dev/dri）'
            return '', '未发现 NVIDIA 设备（Docker 需要 --gpus all 或 --device nvidia.com/gpu=all）'

        recorder = Recorder(lambda command, timeout: completed(stdout=b'vaapi\nqsv\ncuda\n'))
        with patch.object(hw, '_run', recorder), \
                patch.object(hw, '_auto_order', return_value=('vaapi', 'qsv', 'cuda')), \
                patch.object(hw, '_device_prereq', side_effect=prereq):
            decoder = hw.detect(ffmpeg='/usr/bin/ffmpeg',
                                environ={hw.ENV_NAME: 'auto'}, force=True)
        self.assertEqual(decoder.name, 'none')
        self.assertIn('/dev/dri/renderD', decoder.reason)
        self.assertIn('NVIDIA', decoder.reason)
        self.assertEqual(decoder.reason.count('未发现 /dev/dri/renderD'), 1)
        self.assertEqual(recorder.containing('-init_hw_device'), [])

    def test_failed_device_init_falls_back_to_software(self):
        def handler(command, timeout):
            if '-hwaccels' in command:
                return completed(stdout=b'cuda\n')
            return completed(1, stderr=b'Cannot load libcuda.so.1')

        with patch.object(hw, '_run', side_effect=handler), \
                patch.object(hw, '_device_prereq', return_value=('', '')):
            decoder = hw.detect(ffmpeg='/usr/bin/ffmpeg',
                                environ={hw.ENV_NAME: 'cuda'}, force=True)
        self.assertEqual(decoder.name, 'none')
        self.assertIn('libcuda', decoder.reason)
        self.assertFalse(decoder.is_hardware)

    def test_concurrent_first_use_probes_once(self):
        lock = threading.Lock()
        counts = {'hwaccels': 0, 'init': 0}

        def handler(command, timeout):
            with lock:
                if '-hwaccels' in command:
                    counts['hwaccels'] += 1
                else:
                    counts['init'] += 1
            if '-hwaccels' in command:
                time.sleep(0.05)
                return completed(stdout=b'vaapi\n')
            return completed()

        results: list[Decoder] = []
        with patch.object(hw, '_run', side_effect=handler), \
                patch.object(hw, '_device_prereq', return_value=('/dev/dri/renderD128', '')):
            threads = [threading.Thread(target=lambda: results.append(
                hw.detect(ffmpeg='/usr/bin/ffmpeg', environ={hw.ENV_NAME: 'vaapi'})))
                for _ in range(8)]
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join(10)
        self.assertEqual(len(results), 8)
        self.assertEqual({result.name for result in results}, {'vaapi'})
        self.assertEqual(counts, {'hwaccels': 1, 'init': 1})


class FrameCommandTests(unittest.TestCase):
    def setUp(self):
        self.folder = Path(self.enterContext(tempfile.TemporaryDirectory(prefix='hwaccel-')))
        self.video = self.folder / 'clip.mp4'
        self.video.write_bytes(b'not-a-real-video')
        self.target = self.folder / 'frame.jpg'
        hw.reset()
        self.addCleanup(hw.reset)

    def test_software_command_is_unchanged(self):
        command = hw.frame_command('/ffmpeg', self.video, 12.5, self.target, 'scale=320:180',
                                   Decoder(requested='none', name='none'))
        self.assertEqual(command, [
            '/ffmpeg', '-nostdin', '-hide_banner', '-loglevel', 'error', '-ss', '12.500',
            '-i', str(self.video), '-frames:v', '1', '-an', '-sn', '-vf', 'scale=320:180',
            '-q:v', '3', '-y', str(self.target)])

    def test_hardware_flags_are_input_options(self):
        decoder = Decoder(requested='vaapi', name='vaapi', device='/dev/dri/renderD128')
        command = hw.frame_command('/ffmpeg', self.video, 2.0, self.target, 'scale=320:180', decoder)
        self.assertEqual(command[command.index('-hwaccel') + 1], 'vaapi')
        self.assertLess(command.index('-hwaccel'), command.index('-i'))
        self.assertLess(command.index('-hwaccel_device'), command.index('-i'))
        self.assertEqual(command[command.index('-q:v') + 1], '3')

    def test_hardware_failure_retries_software_and_disables_hardware(self):
        def handler(command, timeout):
            if '-hwaccel' in command:
                return completed(1, stderr=b'No device available')
            jpeg(self.target)
            return completed()

        recorder = Recorder(handler)
        decoder = Decoder(requested='vaapi', name='vaapi', device='/dev/dri/renderD128')
        with patch.object(hw, '_run', recorder):
            self.assertTrue(hw.extract_frame('/ffmpeg', self.video, 2.0, self.target,
                                             'scale=320:180', timeout=5, decoder=decoder))
            # The degraded cache must answer without another capability probe.
            after = hw.detect(ffmpeg='/ffmpeg', environ={hw.ENV_NAME: 'vaapi'})
        self.assertEqual(len(recorder.commands), 2)
        self.assertIn('-hwaccel', recorder.commands[0])
        self.assertNotIn('-hwaccel', recorder.commands[1])
        self.assertEqual(after.name, 'none')
        self.assertIn('回退软件解码', after.reason)
        self.assertTrue(self.target.is_file())

    def test_corrupt_hardware_output_retries_software(self):
        attempts = []

        def handler(command, timeout):
            attempts.append(command)
            if len(attempts) == 1:
                self.target.write_bytes(b'not a jpeg')
                return completed()  # success exit code, unusable bytes
            jpeg(self.target)
            return completed()

        recorder = Recorder(handler)
        decoder = Decoder(requested='cuda', name='cuda')
        with patch.object(hw, '_run', recorder):
            self.assertTrue(hw.extract_frame('/ffmpeg', self.video, 2.0, self.target,
                                             'scale=320:180', timeout=5, decoder=decoder))
        self.assertEqual(len(recorder.commands), 2)
        self.assertEqual(recorder.commands[0][recorder.commands[0].index('-hwaccel') + 1], 'cuda')
        self.assertNotIn('-hwaccel', recorder.commands[1])
        with Image.open(self.target) as image:
            self.assertEqual(image.size, (8, 8))

    def test_zero_byte_hardware_output_retries_software(self):
        attempts = []

        def handler(command, timeout):
            attempts.append(command)
            if len(attempts) == 1:
                return completed()  # exit 0 but no file
            jpeg(self.target)
            return completed()

        with patch.object(hw, '_run', Recorder(handler)):
            self.assertTrue(hw.extract_frame('/ffmpeg', self.video, 2.0, self.target,
                                             'scale=320:180', timeout=5,
                                             decoder=Decoder(requested='d3d11va', name='d3d11va')))
        self.assertEqual(len(attempts), 2)

    def test_software_failure_is_not_retried(self):
        recorder = Recorder(lambda command, timeout: completed(1, stderr=b'boom'))
        with patch.object(hw, '_run', recorder):
            self.assertFalse(hw.extract_frame('/ffmpeg', self.video, 2.0, self.target,
                                              'scale=320:180', timeout=5,
                                              decoder=Decoder(requested='none', name='none')))
        self.assertEqual(len(recorder.commands), 1)
        self.assertFalse(self.target.exists())


@requires_ffmpeg
class RealExtractionTests(unittest.TestCase):
    def setUp(self):
        self.folder = Path(self.enterContext(tempfile.TemporaryDirectory(prefix='hwaccel-real-')))
        self.clip = self.folder / 'ABC-900.mp4'
        subprocess.run([FFMPEG, '-nostdin', '-hide_banner', '-loglevel', 'error',
                        '-f', 'lavfi', '-i', 'testsrc2=size=320x180:rate=4:duration=4',
                        '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p',
                        '-y', str(self.clip)], check=True, timeout=120,
                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        hw.reset()
        self.addCleanup(hw.reset)

    def extract(self, name: str, decoder: Decoder) -> Path:
        target = self.folder / name
        self.assertTrue(hw.extract_frame(FFMPEG, self.clip, 2.0, target,
                                         'scale=320:180', timeout=20, decoder=decoder))
        with Image.open(target) as image:
            image.load()
            self.assertEqual(image.size, (320, 180))
        return target

    def test_hardware_output_matches_software(self):
        software = self.extract('soft.jpg', Decoder(requested='none', name='none'))
        decoder = hw.detect(ffmpeg=FFMPEG, environ={hw.ENV_NAME: 'auto'}, force=True)
        if not decoder.is_hardware:
            self.skipTest(f'本机无可用硬件解码：{decoder.reason}')
        hardware = self.extract('hw.jpg', decoder)
        with Image.open(software) as left, Image.open(hardware) as right:
            difference = ImageChops.difference(left.convert('RGB'), right.convert('RGB'))
            mean = sum(ImageStat.Stat(difference).mean) / 3
        self.assertLess(mean, 5.0, f'{decoder.name} 解出的画面与软解不一致')

    def test_preview_collage_is_identical_with_auto_and_none(self):
        previous = preview.DATA_DIR
        preview.DATA_DIR = self.folder / 'data'
        preview._task_locks.clear()
        self.addCleanup(lambda: (preview._task_locks.clear(), setattr(preview, 'DATA_DIR', previous)))
        item = {'id': 'hw-preview', 'status': 'succeeded', 'task_type': 'scrape',
                'input_directory': str(self.clip), 'input_files': [str(self.clip)],
                'progress': {'output': {'save_dir': str(self.folder)}}}
        with patch.dict(os.environ, {hw.ENV_NAME: 'none'}):
            soft = preview.generate('hw-preview', item, force=True)
            soft_image = Image.open(soft.path)
            soft_size = soft_image.size
            soft_image.close()
            soft_bytes = Path(soft.path).read_bytes()
        with patch.dict(os.environ, {hw.ENV_NAME: 'auto'}):
            auto = preview.generate('hw-preview', item, force=True)
            with Image.open(auto.path) as image:
                auto_size = image.size
        self.assertEqual((auto.frames_total, auto.frames_done), (soft.frames_total, soft.frames_done))
        self.assertEqual(auto_size, soft_size)
        self.assertGreater(len(soft_bytes), 0)


if __name__ == '__main__':
    unittest.main()
