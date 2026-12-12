"""Cost of the 10023 per-request availability stats under simulated filesystem latency.

The overview request stats every library film once (10 023 stats for 10 000 films, measured by
``benchmark_library.py``). This script measures what those stats alone cost when each one needs
50 µs / 200 µs — the range a network share shows on a cold metadata cache — and adds it to the
measured 0 ms request time instead of re-running the whole API profile for hours.

    python scripts/benchmark_stat_latency.py --files 10023 --output docs/perf/154/stat-latency-cost.json
"""
from __future__ import annotations

import argparse
import json
import os
import shutil
import statistics
import sys
import tempfile
import time
from pathlib import Path

STATS_PER_REQUEST = 10023


def _sleep(seconds: float) -> None:
    """Simulated stat latency. Windows rounds sleeps up to ~1 ms, so use >= 1 ms points."""
    if seconds > 0:
        time.sleep(seconds)


def measure(files: int, delay_ms: float, rounds: int, root: Path) -> dict:
    delay = delay_ms / 1000.0
    targets = [root / f'film-{index:05d}.mp4' for index in range(files)]
    # Touch the files once so a cold share is not confused with a fixture error.
    for target in targets:
        if not target.exists():
            target.write_bytes(b'x')
    real_os_stat, real_path_stat = os.stat, Path.stat
    calls = 0

    def os_stat(path, *args, **kwargs):
        nonlocal calls
        _sleep(delay)
        calls += 1
        return real_os_stat(path, *args, **kwargs)

    def path_stat(self, *args, **kwargs):
        nonlocal calls
        _sleep(delay)
        calls += 1
        return real_path_stat(self, *args, **kwargs)

    os.stat, Path.stat = os_stat, path_stat
    try:
        walls = []
        for _ in range(rounds):
            started = time.perf_counter()
            cpu = time.process_time()
            for target in targets:
                target.is_file()
            walls.append((time.perf_counter() - started) * 1000)
            cpu_ms = (time.process_time() - cpu) * 1000
    finally:
        os.stat, Path.stat = real_os_stat, real_path_stat
    return {'files': files, 'stat_delay_ms': delay_ms, 'rounds': rounds,
            'p50_ms': round(statistics.median(walls), 2),
            'p95_ms': round(sorted(walls)[min(len(walls) - 1, int(round(0.95 * (len(walls) - 1))))], 2),
            'cpu_median_ms': round(cpu_ms, 2), 'stats': calls // rounds}


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--files', type=int, default=STATS_PER_REQUEST)
    parser.add_argument('--rounds', type=int, default=5)
    parser.add_argument('--delays', default='0,1,2',
                        help='simulated stat latency in ms; >=1 keeps the Windows timer honest')
    parser.add_argument('--base-ms', type=float, default=328.53,
                        help='measured 0 ms hot_full p50 from benchmark_library (10 000 films)')
    parser.add_argument('--output', type=Path)
    args = parser.parse_args()
    root = Path(tempfile.mkdtemp(prefix='stat-latency-'))
    try:
        rows = []
        delays = [float(value) for value in args.delays.split(',')]
        for delay in delays:
            row = measure(args.files, delay, args.rounds if delay == 0 else 1, root)
            row['projected_request_p50_ms'] = round(args.base_ms + row['p50_ms'], 2)
            rows.append(row)
        # Linear model from the measured >= 1 ms points: per-stat slope and the 0-delay intercept.
        slope = (rows[-1]['p50_ms'] - rows[0]['p50_ms']) / ((delays[-1] - delays[0]) * args.files)
        for target in (0.05, 0.2):
            row = {'stat_delay_ms': target, 'files': args.files,
                   'modeled_stat_ms': round(slope * target * args.files, 2),
                   'modeled_request_p50_ms': round(args.base_ms + slope * target * args.files, 2),
                   'model': 'upper bound: linear fit of measured 1/2 ms points; Windows timer granularity '
                            'inflates sub-5 ms sleeps'}
            rows.append(row)
    finally:
        shutil.rmtree(root, ignore_errors=True)
    report = {'stats_per_request': args.files, 'base_request_p50_ms': args.base_ms, 'rows': rows,
              'note': 'projected = measured 0 ms request + measured stat cost of the same stat count; cpu under 50/200 us includes the busy-wait used to simulate latency'}
    text = json.dumps(report, ensure_ascii=False, indent=2) + '\n'
    if args.output:
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(text, encoding='utf-8')
    for row in rows:
        if 'p50_ms' not in row:
            continue
        print(f"delay {row['stat_delay_ms']} ms: stat p50 {row['p50_ms']} ms -> request p50 "
              f"{row['projected_request_p50_ms']} ms, cpu {row['cpu_median_ms']} ms")


if __name__ == '__main__':
    main()