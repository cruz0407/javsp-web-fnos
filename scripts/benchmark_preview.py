"""Reproducible 40-frame preview / stills extraction benchmark on synthetic videos.

Encodes local fixtures with FFmpeg (short clip and a long-GOP 15 minute clip), then runs
the real local_preview.generate pipeline with software decoding while counting FFmpeg
launches, FFmpeg wall/CPU time and the resulting collage digest. No NAS, no hardware
decoder, no production data.

    python scripts/benchmark_preview.py --output docs/perf/154/preview-before.json
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
from pathlib import Path
import psutil
import statistics
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))


def encode(target: Path, seconds: int, size: str, gop: int) -> None:
    if target.is_file() and target.stat().st_size > 0:
        return
    target.parent.mkdir(parents=True, exist_ok=True)
    subprocess.run(['ffmpeg', '-nostdin', '-hide_banner', '-loglevel', 'error', '-y',
                    '-f', 'lavfi', '-i', f'testsrc2=size={size}:rate=24:duration={seconds}',
                    '-c:v', 'libx264', '-preset', 'ultrafast', '-crf', '28', '-g', str(gop),
                    '-pix_fmt', 'yuv420p', str(target)], check=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--repeats', type=int, default=3)
    parser.add_argument('--fixtures', type=Path,
                        default=Path(tempfile.gettempdir()) / 'javsp-preview-fixtures-154',
                        help='stable fixture directory so collage digests compare across builds')
    parser.add_argument('--output', type=Path)
    args = parser.parse_args()
    fixtures = [('short', 180, '640x360', 48), ('long_gop', 900, '1280x720', 600)]
    with tempfile.TemporaryDirectory(prefix='javsp-preview-bench-') as temp:
        folder = Path(temp)
        os.environ['JAVSP_WEB_DATA_DIR'] = str(folder / 'data')
        os.environ['JAVSP_VENDOR_DIR'] = str(ROOT / 'vendor/JavSP')
        from javsp_web import ffmpeg_hwaccel, local_preview, storage
        if not storage.DATA_DIR.is_relative_to(folder):
            raise RuntimeError(f'refusing to benchmark outside the temporary directory: {storage.DATA_DIR}')
        ffmpeg_hwaccel.set_mode('none')
        stats = {'launches': 0, 'wall': 0.0, 'cpu': 0.0}
        original_run = ffmpeg_hwaccel._run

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

        ffmpeg_hwaccel._run = measured_run
        report = {'environment': {'python': sys.version.split()[0], 'repeats': args.repeats,
                                  'decoder': 'software (ffmpeg_hwaccel.set_mode("none"))',
                                  'ffmpeg': subprocess.run(['ffmpeg', '-version'], capture_output=True, text=True
                                                           ).stdout.splitlines()[0],
                'fixtures': str(args.fixtures),
                                  'frames_config': {'max_frames': local_preview.MAX_FRAMES,
                                                    'columns': local_preview.FRAME_COLUMNS,
                                                    'size': f'{local_preview.FRAME_WIDTH}x{local_preview.FRAME_HEIGHT}'}},
                  'videos': []}
        parent = psutil.Process()
        try:
            for name, seconds, size, gop in fixtures:
                video = args.fixtures / f'{name}.mp4'
                encode(video, seconds, size, gop)
                item = {'id': name, 'input_directory': str(video), 'status': 'succeeded',
                        'progress': {'metadata': {'dvdid': name.upper(), 'title': name}, 'output': {}}}
                runs = []
                for _ in range(args.repeats):
                    stats.update(launches=0, wall=0.0, cpu=0.0)
                    base_cpu = parent.cpu_times()
                    started = time.perf_counter()
                    result = local_preview.generate(name, item, force=True, log=lambda _message: None)
                    wall = (time.perf_counter() - started) * 1000
                    after_cpu = parent.cpu_times()
                    digest = hashlib.sha256(Path(result.path).read_bytes()).hexdigest()[:16]
                    runs.append({'wall_ms': round(wall, 1),
                                 'ffmpeg_wall_ms': round(stats['wall'] * 1000, 1),
                                 'ffmpeg_cpu_ms': round(stats['cpu'] * 1000, 1),
                                 'parent_cpu_ms': round(((after_cpu.user + after_cpu.system) -
                                                         (base_cpu.user + base_cpu.system)) * 1000, 1),
                                 'launches': stats['launches'],
                                 'frames': result.frames_done, 'total': result.frames_total,
                                 'collage_bytes': Path(result.path).stat().st_size,
                                 'collage_digest': digest})
                report['videos'].append({
                    'name': name, 'seconds': seconds, 'size': size, 'gop': gop,
                    'frames': runs[0]['frames'], 'total': runs[0]['total'],
                    'fixture_bytes': video.stat().st_size, 'fixture_mtime_ns': video.stat().st_mtime_ns,
                    'median_wall_ms': round(statistics.median(run['wall_ms'] for run in runs), 1),
                    'median_ffmpeg_cpu_ms': round(statistics.median(run['ffmpeg_cpu_ms'] for run in runs), 1),
                    'digests': sorted({run['collage_digest'] for run in runs}),
                    'runs': runs,
                })
        finally:
            ffmpeg_hwaccel._run = original_run
        text = json.dumps(report, ensure_ascii=False, indent=2) + '\n'
        if args.output:
            args.output.parent.mkdir(parents=True, exist_ok=True)
            args.output.write_text(text, encoding='utf-8')
        else:
            print(text)


if __name__ == '__main__':
    main()