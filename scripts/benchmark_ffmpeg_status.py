"""Measure the FFmpeg health probe used by the settings/health page.

Counts the FFmpeg processes a single ``status()`` call spawns and how many the page needs
over repeated polls. No hardware decoder is required; device probes report what this host has.

    python scripts/benchmark_ffmpeg_status.py --calls 20 --output docs/perf/154/ffmpeg-status-after.json
"""
from __future__ import annotations

import argparse
import json
import statistics
import subprocess
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--calls', type=int, default=20)
    parser.add_argument('--output', type=Path)
    args = parser.parse_args()
    from javsp_web import ffmpeg_hwaccel as hw
    launches = []
    original = hw._run

    def counted(command, *, timeout):
        launches.append(tuple(command[:3]))
        return original(command, timeout=timeout)

    hw._run = counted
    try:
        hw.reset()
        first_wall = []
        per_call = []
        for _ in range(args.calls):
            launches.clear()
            start = time.perf_counter()
            payload = hw.status()
            first_wall.append((time.perf_counter() - start) * 1000)
            per_call.append(len(launches))
        detect_wall = []
        for _ in range(3):
            start = time.perf_counter()
            hw.detect(force=True)
            detect_wall.append((time.perf_counter() - start) * 1000)
    finally:
        hw._run = original
        hw.reset()
    report = {
        'ffmpeg': subprocess.run(['ffmpeg', '-version'], capture_output=True, text=True).stdout.splitlines()[0],
        'calls': args.calls,
        'status_first_ms': round(first_wall[0], 2),
        'status_repeat_median_ms': round(statistics.median(first_wall[1:]), 2),
        'status_repeat_max_ms': round(max(first_wall[1:]), 2),
        'ffmpeg_launches_per_status': per_call,
        'launches_after_first': per_call[1] if len(per_call) > 1 else 0,
        'total_launches': sum(per_call),
        'detect_force_median_ms': round(statistics.median(detect_wall), 2),
        'backends': [{key: item[key] for key in ('name', 'listed', 'ready', 'reason')}
                     for item in payload['backends']],
        'effective': payload['effective'],
    }
    text = json.dumps(report, ensure_ascii=False, indent=2) + '\n'
    if args.output:
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(text, encoding='utf-8')
    else:
        print(text)


if __name__ == '__main__':
    main()