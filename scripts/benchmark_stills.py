"""Reproducible FC2 local-stills benchmark on a synthetic video.

Runs the real local_stills.generate pipeline with a fixed RNG seed so the chosen
timestamps, the produced frames and their SHA-256 are comparable between builds.
Counts FFmpeg launches, FFmpeg wall/CPU and parent CPU. No NAS, no network.

    python scripts/benchmark_stills.py --output docs/perf/154/stills-before.json
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
from pathlib import Path
import psutil
import random
import statistics
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))


def fixture(folder: Path) -> Path:
    target = folder / 'fc2-FC2-1234567.mp4'
    if target.is_file() and target.stat().st_size > 0:
        return target
    folder.mkdir(parents=True, exist_ok=True)
    subprocess.run(['ffmpeg', '-nostdin', '-hide_banner', '-loglevel', 'error', '-y',
                    '-f', 'lavfi', '-i', 'testsrc2=size=640x360:rate=24:duration=180',
                    '-c:v', 'libx264', '-preset', 'ultrafast', '-crf', '28', '-g', '48',
                    '-pix_fmt', 'yuv420p', str(target)], check=True)
    return target


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--repeats', type=int, default=3)
    parser.add_argument('--count', type=int, default=8)
    parser.add_argument('--fixtures', type=Path, default=Path(tempfile.gettempdir()) / 'javsp-preview-fixtures-154')
    parser.add_argument('--output', type=Path)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix='javsp-stills-bench-') as temp:
        work = Path(temp)
        os.environ['JAVSP_WEB_DATA_DIR'] = str(work / 'data')
        os.environ['JAVSP_VENDOR_DIR'] = str(ROOT / 'vendor/JavSP')
        from javsp_web import ffmpeg_hwaccel, local_stills, storage
        if not storage.DATA_DIR.is_relative_to(work):
            raise RuntimeError(f'refusing to benchmark outside the temporary directory: {storage.DATA_DIR}')
        video = fixture(args.fixtures)
        output = work / 'film'
        output.mkdir(parents=True, exist_ok=True)
        task = {'id': 'fc2-bench', 'status': 'succeeded', 'task_type': 'scrape',
                'input_directory': str(video), 'input_files': [str(video)],
                'progress': {'metadata': {'dvdid': 'FC2-1234567', 'title': 'bench'}, 'output': {'save_dir': str(output)}}}
        stats = {'launches': 0, 'wall': 0.0, 'cpu': 0.0}
        original_run = local_stills._run
        original_frame_run = ffmpeg_hwaccel._run

        def measured_run(command, *, timeout):
            started = time.perf_counter()
            flags = getattr(subprocess, 'CREATE_NO_WINDOW', 0)
            process = subprocess.Popen(command, stdout=subprocess.PIPE, stderr=subprocess.PIPE, creationflags=flags)
            child = None
            try:
                child = psutil.Process(process.pid)
            except psutil.Error:
                pass
            cpu = 0.0
            while process.poll() is None:
                if child is not None:
                    try:
                        times = child.cpu_times()
                        cpu = max(cpu, times.user + times.system)
                    except psutil.Error:
                        child = None
                time.sleep(0.01)
            out, err = process.communicate()
            stats['launches'] += 1
            stats['wall'] += time.perf_counter() - started
            stats['cpu'] += cpu
            return subprocess.CompletedProcess(command, process.returncode, out, err)

        local_stills._run = measured_run
        ffmpeg_hwaccel._run = measured_run
        parent = psutil.Process()
        report = {'environment': {'python': sys.version.split()[0], 'repeats': args.repeats,
                                  'count': args.count, 'fixtures': str(args.fixtures),
                                  'fixture_bytes': video.stat().st_size,
                                  'ffmpeg': subprocess.run(['ffmpeg', '-version'], capture_output=True, text=True
                                                           ).stdout.splitlines()[0]},
                  'runs': []}
        try:
            gallery = output / 'extrafanart'
            for _ in range(args.repeats):
                for item in list(gallery.glob('fc2local-*')) + list(gallery.glob('*.tmp')):
                    item.unlink(missing_ok=True)
                (gallery / '.fc2-local-stills.json').unlink(missing_ok=True)
                stats.update(launches=0, wall=0.0, cpu=0.0)
                base = parent.cpu_times()
                started = time.perf_counter()
                result = local_stills.generate(task, args.count, rng=random.Random(154),
                                               log=lambda _message: None)
                wall = (time.perf_counter() - started) * 1000
                after = parent.cpu_times()
                names = sorted(path.name for path in gallery.glob('fc2local-*.jpg'))
                digests = [hashlib.sha256((gallery / name).read_bytes()).hexdigest()[:16] for name in names]
                report['runs'].append({'wall_ms': round(wall, 1),
                                       'ffmpeg_wall_ms': round(stats['wall'] * 1000, 1),
                                       'ffmpeg_cpu_ms': round(stats['cpu'] * 1000, 1),
                                       'parent_cpu_ms': round(((after.user + after.system) - (base.user + base.system)) * 1000, 1),
                                       'launches': stats['launches'], 'generated': result.generated,
                                       'skipped': result.skipped, 'names': names, 'digests': digests})
        finally:
            local_stills._run = original_run
            ffmpeg_hwaccel._run = original_frame_run
        first = report['runs'][0]
        report['median_wall_ms'] = round(statistics.median(run['wall_ms'] for run in report['runs']), 1)
        report['median_ffmpeg_cpu_ms'] = round(statistics.median(run['ffmpeg_cpu_ms'] for run in report['runs']), 1)
        report['stable_digests'] = len({tuple(run['digests']) for run in report['runs']}) == 1
        report['digest_sample'] = first['digests']
        text = json.dumps(report, ensure_ascii=False, indent=2) + '\n'
        if args.output:
            args.output.parent.mkdir(parents=True, exist_ok=True)
            args.output.write_text(text, encoding='utf-8')
        else:
            print(text)


if __name__ == '__main__':
    main()