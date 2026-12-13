"""Measure preview/stills/FFmpeg work for the J route (NAS v2).

Counts the FFprobe, FFmpeg and hardware-initialisation process spawns that the
preview and FC2-stills paths make for the same inputs, plus wall clock, CPU and
peak memory.  The same script produces the baseline and the candidate JSON, so
both must run against the same fixture directory: frame timestamps are seeded
from task id + source path, and the per-frame SHA256 list is only comparable
when the fixture paths and bytes are identical.

    python tests/perf_j_preview.py --help
    python tests/perf_j_preview.py --tag baseline --out docs/.../J/baseline.json
    python tests/perf_j_preview.py --tag candidate --only preview_long_40
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
import random
import shutil
import statistics
import subprocess
import sys
import tempfile
import threading
import time
import unittest.mock
from typing import Callable

ROOT = Path(__file__).resolve().parents[1]
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

import psutil  # noqa: E402

from javsp_web import ffmpeg_hwaccel, local_preview, local_stills  # noqa: E402

FIXTURES = ROOT / 'tests' / '.perf-j-fixtures'
FFMPEG = shutil.which('ffmpeg')
FFPROBE = shutil.which('ffprobe')
SAMPLE_INTERVAL = 0.01


# ---------------------------------------------------------------------------
# Fixtures


def _encode(path: Path, command: list[str], timeout: float = 300.0) -> None:
    subprocess.run([FFMPEG, '-nostdin', '-hide_banner', '-loglevel', 'error', *command, '-y', str(path)],
                   check=True, timeout=timeout, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def _fixture(name: str, build: Callable[[Path], None]) -> Path:
    FIXTURES.mkdir(parents=True, exist_ok=True)
    path = FIXTURES / name
    if not path.is_file() or path.stat().st_size <= 0:
        path.parent.mkdir(parents=True, exist_ok=True)
        build(path)
    return path


def _plain(source: str, rate: int = 24) -> Callable[[Path], None]:
    return lambda path: _encode(path, ['-f', 'lavfi', '-i', source, '-c:v', 'libx264',
                                      '-preset', 'ultrafast', '-pix_fmt', 'yuv420p'])


def _corrupt(path: Path) -> None:
    rng = random.Random(20261213)
    path.write_bytes(bytes(rng.getrandbits(8) for _ in range(2 * 1024 * 1024)))


def _black_then_moving(path: Path) -> None:
    _encode(path, ['-f', 'lavfi', '-i', 'color=c=black:size=640x360:rate=24:duration=30',
                   '-f', 'lavfi', '-i', 'testsrc2=size=640x360:rate=24:duration=30',
                   '-filter_complex', '[0:v][1:v]concat=n=2:v=1:a=0[v]', '-map', '[v]',
                   '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p'])


def _long_gop(path: Path) -> None:
    _encode(path, ['-f', 'lavfi', '-i', 'testsrc2=size=640x360:rate=24:duration=120',
                   '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p',
                   '-g', '288', '-keyint_min', '288', '-sc_threshold', '0', '-bf', '0'])


def fixtures() -> dict[str, Path]:
    if not FFMPEG:
        raise SystemExit('ffmpeg is not installed')
    return {
        'long': _fixture('film_long_120.mp4', _plain('testsrc2=size=640x360:rate=24:duration=120')),
        'black': _fixture('film_black_60.mp4', _black_then_moving),
        'gop': _fixture('film_gop_120.mp4', _long_gop),
        'short': _fixture('film_short_12.mp4', _plain('testsrc2=size=640x360:rate=24:duration=12')),
        'corrupt': _fixture('corrupt.mp4', _corrupt),
        'fc2': _fixture('fc2_a/FC2-PPV-1234567.mp4', _plain('testsrc2=size=320x180:rate=24:duration=90')),
        'fc2b': _fixture('fc2_b/FC2-PPV-2222222.mp4', _plain('testsrc2=size=640x360:rate=24:duration=90')),
        'fc2c': _fixture('fc2_c/FC2-PPV-3333333.mp4', _plain('testsrc2=size=320x180:rate=24:duration=60')),
        'dup_a': _fixture('dup_a/ABC-123.mp4', _plain('testsrc2=size=320x180:rate=24:duration=30')),
        'dup_b': _fixture('dup_b/ABC-123.mp4', _plain('testsrc2=size=640x360:rate=24:duration=30')),
    }


# ---------------------------------------------------------------------------
# Process accounting


class Meter:
    """Counts ffprobe/ffmpeg spawns (and hw init) and samples child CPU/RSS."""

    def __init__(self) -> None:
        self.records: list[dict] = []
        self._real_run = subprocess.run
        self._real_popen = subprocess.Popen
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None
        self._cpu: dict[int, float] = {}
        self._rss: dict[int, int] = {}
        self._known: set[int] = set()

    # -- counting ---------------------------------------------------------
    def _install(self) -> None:
        meter = self

        def run(command, *args, **kwargs):
            meter._record(command)
            return meter._real_run(command, *args, **kwargs)

        subprocess.run = run

    def unhook(self) -> None:
        subprocess.run = self._real_run

    def _record(self, command) -> None:
        if not isinstance(command, (list, tuple)) or not command:
            return
        values = [str(part) for part in command]
        exe = Path(values[0]).name.lower()
        kind = 'ffprobe' if 'ffprobe' in exe else 'ffmpeg' if 'ffmpeg' in exe else 'other'
        if kind == 'other':
            return
        self.records.append({'kind': kind, 'hw_init': '-init_hw_device' in values,
                             'hwaccel': '-hwaccel' in values})

    # -- sampling ---------------------------------------------------------
    def _loop(self) -> None:
        me = psutil.Process()
        while not self._stop.wait(SAMPLE_INTERVAL):
            try:
                children = me.children(recursive=True)
            except psutil.Error:
                continue
            for child in children:
                try:
                    times = child.cpu_times()
                    self._cpu[child.pid] = times.user + times.system
                    self._rss[child.pid] = max(self._rss.get(child.pid, 0), child.memory_info().rss)
                    self._known.add(child.pid)
                except psutil.Error:
                    continue

    def start(self) -> None:
        self.records.clear()
        self._cpu.clear()
        self._rss.clear()
        self._known.clear()
        self._install()
        self._stop.clear()
        self._thread = threading.Thread(target=self._loop, name='perf-j-sampler', daemon=True)
        self._thread.start()

    def stop(self) -> dict:
        self._stop.set()
        if self._thread is not None:
            self._thread.join(5)
            self._thread = None
        self.unhook()
        counts = {'ffprobe': 0, 'ffmpeg': 0, 'ffmpeg_hw_init': 0}
        for record in self.records:
            counts[record['kind']] += 1
            if record['kind'] == 'ffmpeg' and record['hw_init']:
                counts['ffmpeg_hw_init'] += 1
        return {
            'ffprobe_calls': counts['ffprobe'],
            'ffmpeg_calls': counts['ffmpeg'],
            'hw_init_calls': counts['ffmpeg_hw_init'],
            'child_cpu_s': round(sum(self._cpu.values()), 3),
            'child_peak_rss_mb': round(max(self._rss.values(), default=0) / 1048576, 1),
            'children_seen': len(self._known),
        }


def _sha256(path: Path) -> str:
    digest = hashlib.sha256()
    with Path(path).open('rb') as stream:
        for block in iter(lambda: stream.read(1 << 20), b''):
            digest.update(block)
    return digest.hexdigest()


def _peak_rss_mb() -> float:
    return round(psutil.Process().memory_info().peak_wset / 1048576, 1)


def _item(video: Path, task_id: str, *, fc2: bool = False) -> dict:
    item = {
        'id': task_id, 'status': 'succeeded', 'task_type': 'scrape',
        'input_directory': str(video), 'input_files': [str(video)],
        'progress': {'output': {'save_dir': str(video.parent)}},
    }
    if fc2:
        item['progress']['metadata'] = {'dvdid': 'FC2-1234567'}
    return item


class Harness:
    def __init__(self, repeat: int) -> None:
        self.repeat = repeat
        self.meter = Meter()
        self.work = Path(tempfile.mkdtemp(prefix='perf-j-work-'))
        self.previous_data = local_preview.DATA_DIR
        local_preview.DATA_DIR = self.work / 'data'
        local_preview._task_locks.clear()

    def close(self) -> None:
        for thread in list(local_preview._active.values()):
            thread.join(timeout=20)
        local_preview._active.clear()
        local_preview._task_locks.clear()
        local_preview.DATA_DIR = self.previous_data
        ffmpeg_hwaccel.reset()
        shutil.rmtree(self.work, ignore_errors=True)

    def measure(self, action: Callable[[], dict]) -> dict:
        """Run ``action`` once per repeat under the process meter."""
        runs = []
        for _ in range(self.repeat):
            ffmpeg_hwaccel.reset()
            baseline_rss = _peak_rss_mb()
            self.meter.start()
            started, cpu_started = time.perf_counter(), time.process_time()
            try:
                detail = action() or {}
            finally:
                wall = time.perf_counter() - started
                cpu_self = time.process_time() - cpu_started
                sampled = self.meter.stop()
            runs.append({'wall_s': round(wall, 3), 'self_cpu_s': round(cpu_self, 3),
                         'peak_rss_mb': round(max(_peak_rss_mb(), baseline_rss), 1), **sampled,
                         **detail})
        return _aggregate(runs)


def _aggregate(runs: list[dict]) -> dict:
    metrics = {}
    for key, value in runs[0].items():
        if isinstance(value, bool) or not isinstance(value, (int, float)):
            continue
        values = [run[key] for run in runs]
        metrics[key] = {'median': round(statistics.median(values), 3),
                        'min': min(values), 'max': max(values)}
    detail = {key: value for key, value in runs[0].items() if key not in metrics}
    repeatable = [key for key, value in detail.items() if isinstance(value, (list, dict))]
    stable = all(json.dumps(run.get(key), sort_keys=True) == json.dumps(runs[0].get(key), sort_keys=True)
                 for key in repeatable for run in runs)
    return {'samples': len(runs), 'metrics': metrics, 'detail': detail, 'stable': stable,
            'runs': runs}


# ---------------------------------------------------------------------------
# Scenarios


def _preview_scenario(name: str, key: str, task_id: str):
    def run(harness: Harness, clips: dict[str, Path]) -> dict:
        clip = clips[key]
        captured: list[str] = []

        def compose(frames, metadata, target, columns=local_preview.FRAME_COLUMNS):
            captured.extend(_sha256(path) for path, _ in frames)
            return original(frames, metadata, target, columns)

        original = local_preview._compose
        with unittest.mock.patch.object(local_preview, '_compose', compose):
            def action() -> dict:
                captured.clear()
                # Generated output must not become an input of the next repeat.
                (clip.parent / local_preview.PREVIEW_NAME).unlink(missing_ok=True)
                try:
                    result = local_preview.generate(task_id, _item(clip, task_id), force=True)
                except local_preview.PreviewError as exc:
                    return {'status': 'failed', 'error': str(exc), 'frame_hashes': []}
                return {'status': result.status, 'frames': result.frames_done,
                        'frames_total': result.frames_total,
                        'output': _sha256(Path(result.path)),
                        'frame_hashes': list(captured)}
            return {'name': name, 'result': harness.measure(action)}
    return run


def scenario_preview_long(harness, clips):
    return _preview_scenario('preview_long_40', 'long', 'perf-long')(harness, clips)


def scenario_preview_black(harness, clips):
    return _preview_scenario('preview_black_intro', 'black', 'perf-black')(harness, clips)


def scenario_preview_gop(harness, clips):
    return _preview_scenario('preview_long_gop', 'gop', 'perf-gop')(harness, clips)


def scenario_preview_short(harness, clips):
    return _preview_scenario('preview_short', 'short', 'perf-short')(harness, clips)


def scenario_preview_corrupt(harness, clips):
    return _preview_scenario('preview_corrupt', 'corrupt', 'perf-corrupt')(harness, clips)


def scenario_same_file_preview_and_stills(harness, clips):
    clip = clips['fc2']
    item = _item(clip, 'perf-both', fc2=True)
    stills_dir = clip.parent / 'extrafanart'
    hashes: dict[str, list[str]] = {}
    original_compose = local_preview._compose

    def compose(frames, metadata, target, columns=local_preview.FRAME_COLUMNS):
        hashes['preview'] = [_sha256(path) for path, _ in frames]
        return original_compose(frames, metadata, target, columns)

    def action() -> dict:
        hashes.clear()
        shutil.rmtree(stills_dir, ignore_errors=True)
        (clip.parent / local_preview.PREVIEW_NAME).unlink(missing_ok=True)
        preview_error: list[str] = []

        def run_preview():
            try:
                hashes['output'] = [_sha256(Path(local_preview.generate('perf-both', item, force=True).path))]
            except local_preview.PreviewError as exc:
                preview_error.append(str(exc))

        with unittest.mock.patch.object(local_preview, '_compose', compose):
            first = threading.Thread(target=run_preview, name='perf-preview')
            first.start()
            stills = local_stills.generate(item, 8, rng=random.Random(7171))
            first.join(30)
        files = sorted(path.name for path in stills_dir.glob('fc2local-*.jpg'))
        return {'status': 'failed' if preview_error else 'done',
                'stills': stills.generated, 'stills_files': files,
                'stills_hashes': [_sha256(stills_dir / name) for name in files],
                'frame_hashes': hashes.get('preview') or [],
                'output': (hashes.get('output') or [''])[0]}
    return {'name': 'preview_plus_stills_same_file', 'result': harness.measure(action)}


def scenario_stills_two_films(harness, clips):
    def action() -> dict:
        first, second = _item(clips['fc2'], 'perf-s1', fc2=True), _item(clips['fc2c'], 'perf-s2', fc2=True)
        for task in (first, second):
            shutil.rmtree(stills_dir(task), ignore_errors=True)
        results: dict[str, object] = {}
        errors: dict[str, str] = {}

        def run(task, key, seed):
            try:
                results[key] = local_stills.generate(task, 8, rng=random.Random(seed))
            except Exception as exc:  # noqa: BLE001 - the bench reports, never hides
                errors[key] = f'{type(exc).__name__}: {exc}'

        threads = [threading.Thread(target=run, args=(task, key, seed))
                   for task, key, seed in ((first, 'a', 8101), (second, 'b', 8102))]
        started = time.perf_counter()
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join(180)
        elapsed = time.perf_counter() - started
        folder = stills_dir(second)
        files = sorted(path.name for path in folder.glob('fc2local-*.jpg'))
        return {'stills_a': getattr(results.get('a'), 'generated', -1),
                'stills_b': getattr(results.get('b'), 'generated', -1),
                'errors': [errors[key] for key in sorted(errors)],
                'parallel_elapsed_s': round(elapsed, 3),
                'stills_files': files,
                'stills_hashes': [_sha256(folder / name) for name in files]}
    return {'name': 'stills_two_films_parallel', 'result': harness.measure(action)}


def stills_dir(task: dict) -> Path:
    return Path(task['progress']['output']['save_dir']) / 'extrafanart'


def scenario_stills_same_gallery(harness, clips):
    clip = clips['fc2b']
    item = _item(clip, 'perf-same', fc2=True)
    folder = clip.parent / 'extrafanart'

    def action() -> dict:
        shutil.rmtree(folder, ignore_errors=True)
        results: list[object] = []
        errors: list[str] = []

        def run(seed):
            try:
                results.append(local_stills.generate(item, 8, rng=random.Random(seed)))
            except Exception as exc:  # noqa: BLE001 - the bench reports, never hides
                errors.append(str(exc))

        threads = [threading.Thread(target=run, args=(seed,)) for seed in (8201, 8202, 8203)]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join(120)
        manifest = folder / local_stills.MANIFEST_NAME
        payload = json.loads(manifest.read_text(encoding='utf-8')) if manifest.is_file() else {}
        files = sorted(path.name for path in folder.glob('fc2local-*.jpg'))
        return {'errors': errors, 'returned': len(results),
                'generated': sorted(getattr(result, 'generated', -1) for result in results),
                'manifest_count': payload.get('count'),
                'manifest_files': payload.get('files'),
                'files': files,
                'stills_hashes': [_sha256(folder / name) for name in files]}
    return {'name': 'stills_same_gallery_concurrent', 'result': harness.measure(action)}


def scenario_queue_dedupe(harness, clips):
    clip = clips['dup_a']
    item = _item(clip, 'perf-queue')

    def action() -> dict:
        calls: list[str] = []
        (clip.parent / local_preview.PREVIEW_NAME).unlink(missing_ok=True)
        original = local_preview.generate

        def counting(task_id, item, *, force=True, log=None, **kwargs):
            calls.append(task_id)
            return original(task_id, item, force=force, log=log, **kwargs)

        with unittest.mock.patch.object(local_preview, 'generate', counting):
            accepted = [local_preview.queue('perf-queue', item, force=True) for _ in range(3)]
            deadline = time.monotonic() + 60
            while 'perf-queue' in local_preview._active and time.monotonic() < deadline:
                time.sleep(0.02)
        output = local_preview.preview_path('perf-queue', item)
        return {'queued_flags': accepted, 'generate_calls': len(calls),
                'output': _sha256(output) if output else ''}
    return {'name': 'queue_dedupe', 'result': harness.measure(action)}


def scenario_same_name(harness, clips):
    def action() -> dict:
        for key in ('dup_a', 'dup_b'):
            (clips[key].parent / local_preview.PREVIEW_NAME).unlink(missing_ok=True)
        one = local_preview.generate('perf-dup-a', _item(clips['dup_a'], 'perf-dup-a'), force=True)
        two = local_preview.generate('perf-dup-b', _item(clips['dup_b'], 'perf-dup-b'), force=True)
        first, second = Path(one.path), Path(two.path)
        return {'distinct_paths': str(first) != str(second),
                'distinct_bytes': _sha256(first) != _sha256(second),
                'outputs': [_sha256(first), _sha256(second)],
                'frames': [one.frames_done, two.frames_done]}
    return {'name': 'preview_same_name_two_dirs', 'result': harness.measure(action)}


SCENARIOS: dict[str, Callable[[Harness, dict[str, Path]], dict]] = {
    'preview_long_40': scenario_preview_long,
    'preview_black_intro': scenario_preview_black,
    'preview_long_gop': scenario_preview_gop,
    'preview_short': scenario_preview_short,
    'preview_corrupt': scenario_preview_corrupt,
    'preview_plus_stills_same_file': scenario_same_file_preview_and_stills,
    'stills_two_films_parallel': scenario_stills_two_films,
    'stills_same_gallery_concurrent': scenario_stills_same_gallery,
    'queue_dedupe': scenario_queue_dedupe,
    'preview_same_name_two_dirs': scenario_same_name,
}


def environment() -> dict:
    return {
        'fixtures': str(FIXTURES),
        'python': platform.python_version(),
        'platform': platform.system(),
        'cpu_count': os.cpu_count(),
        'ffmpeg': (ffmpeg_hwaccel._ffmpeg_version(FFMPEG) if FFMPEG else ''),
        'hwaccel_mode': ffmpeg_hwaccel.current_mode(),
        'hwaccel_effective': ffmpeg_hwaccel.detect(ffmpeg=FFMPEG).name if FFMPEG else 'none',
        'sample_interval_ms': round(SAMPLE_INTERVAL * 1000, 1),
    }


def anonymise(payload: dict) -> dict:
    text = json.dumps(payload, ensure_ascii=False, sort_keys=True)
    for prefix, label in ((str(FIXTURES), '<fixtures>'), (str(ROOT), '<repo>')):
        text = text.replace(prefix.replace('\\', '\\\\'), label)
        text = text.replace(prefix, label)
    for value in (os.environ.get('USERNAME'), os.environ.get('USER')):
        if value:
            text = text.replace(value, '<user>')
    return json.loads(text)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description='Measure J-route preview/stills FFprobe, FFmpeg and hardware-init work.',
        epilog='Fixtures live in tests/.perf-j-fixtures and must stay identical between the '
               'baseline and candidate runs so per-frame SHA256 lists are comparable.')
    parser.add_argument('--tag', default='candidate', help='label stored in the JSON (baseline|candidate)')
    parser.add_argument('--out', help='write the anonymous JSON to this path')
    parser.add_argument('--repeat', type=int, default=3, help='runs per scenario (default 3)')
    parser.add_argument('--only', help='comma separated scenario names')
    parser.add_argument('--list', action='store_true', help='print the scenario names and exit')
    parser.add_argument('--fixtures', default=str(ROOT / 'tests' / '.perf-j-fixtures'),
                        help='fixture directory shared by the baseline and candidate runs')
    args = parser.parse_args(argv)

    if args.list:
        print('\n'.join(SCENARIOS))
        return 0
    selected = [name.strip() for name in (args.only or '').split(',') if name.strip()] or list(SCENARIOS)
    unknown = [name for name in selected if name not in SCENARIOS]
    if unknown:
        parser.error(f'unknown scenario(s): {", ".join(unknown)}')

    global FIXTURES
    FIXTURES = Path(args.fixtures).resolve()
    clips = fixtures()
    harness = Harness(max(1, args.repeat))
    payload = {'tag': args.tag, 'environment': environment(), 'scenarios': {}}
    try:
        for name in selected:
            started = time.perf_counter()
            scenario = SCENARIOS[name](harness, clips)
            payload['scenarios'][name] = scenario['result']
            print(f'{name}: {time.perf_counter() - started:.1f}s', file=sys.stderr)
    finally:
        harness.close()

    body = anonymise(payload)
    if args.out:
        target = Path(args.out)
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(json.dumps(body, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
        print(f'wrote {target}', file=sys.stderr)
    else:
        print(json.dumps(body, ensure_ascii=False, indent=2))
    return 0


if __name__ == '__main__':
    raise SystemExit(main())