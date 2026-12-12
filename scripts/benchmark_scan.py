"""Reproducible local scan / incremental benchmark on a synthetic multi-directory library.

Builds an isolated data directory and a real media tree (videos, NFOs, posters, fanart,
extrafanart, previews with deliberate gaps), then times the incremental stages the scan
actually runs: directory discovery, the plan pass (discover + group + classify), the
steady repeat scan (scan cache hits), and a pass after one still per film changed.
Counts SQL statements, filesystem calls and peak RSS. No NAS, no network, no production data.

    python scripts/benchmark_scan.py --films 1000 --dirs 4 --output docs/perf/154/scan-before.json
    python scripts/benchmark_scan.py --compare before.json after.json
"""
from __future__ import annotations

import argparse
import builtins
import collections
import json
import os
from pathlib import Path
import platform
import random
import sqlite3
import statistics
import subprocess
import sys
import tempfile
import time
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

_counts = collections.Counter()
_counting = False
_originals: dict = {}


def _install_filesystem_counters():
    if _originals:
        return
    _originals['Path.stat'] = Path.stat
    _originals['os.stat'] = os.stat
    _originals['os.scandir'] = os.scandir
    _originals['os.listdir'] = os.listdir
    _originals['open'] = builtins.open

    def wrap(name, function):
        def wrapper(*args, **kwargs):
            if _counting:
                _counts[name] += 1
            return function(*args, **kwargs)
        return wrapper

    Path.stat = wrap('path_stat', _originals['Path.stat'])
    os.stat = wrap('os_stat', _originals['os.stat'])
    os.scandir = wrap('scandir', _originals['os.scandir'])
    os.listdir = wrap('listdir', _originals['os.listdir'])
    builtins.open = wrap('open', _originals['open'])


def _install_sql_counter():
    if 'connect' in _originals:
        return
    _originals['connect'] = sqlite3.connect

    def connect(*args, **kwargs):
        db = _originals['connect'](*args, **kwargs)
        db.set_trace_callback(lambda _statement: _counts.update(['sql']) if _counting else None)
        return db

    sqlite3.connect = connect


def _cpu_now(process):
    if process is not None:
        times = process.cpu_times()
        return times.user + times.system
    return time.process_time()


class Phase:
    def __init__(self, name, call, iterations):
        self.name, self.call, self.iterations = name, call, iterations

    def run(self):
        for _ in range(1):
            self.call()
        try:
            import psutil
            process = psutil.Process()
        except ImportError:
            process = None
        global _counting
        wall, cpu, rss = [], [], []
        counts = collections.Counter()
        for _ in range(self.iterations):
            _counts.clear()
            if process is not None:
                base_rss = process.memory_info().rss
            start_wall, start_cpu = time.perf_counter(), _cpu_now(process)
            _counting = True
            try:
                self.call()
            finally:
                _counting = False
            cpu.append((_cpu_now(process) - start_cpu) * 1000)
            wall.append((time.perf_counter() - start_wall) * 1000)
            if process is not None:
                rss.append(process.memory_info().rss - base_rss)
            counts.update(_counts)
        wall.sort()
        return {
            'iterations': self.iterations,
            'median_ms': round(statistics.median(wall), 2),
            'p95_ms': round(wall[min(len(wall) - 1, int(round(0.95 * (len(wall) - 1))))], 2),
            'min_ms': round(wall[0], 2), 'max_ms': round(wall[-1], 2),
            'cpu_mean_ms': round(statistics.mean(cpu), 2),
            'samples_ms': [round(value, 1) for value in wall],
            'rss_delta_median_kb': round(statistics.median(rss) / 1024, 1) if rss else None,
            'sql_per_call': round(counts['sql'] / self.iterations, 1),
            'scandir_per_call': round(counts['scandir'] / self.iterations, 1),
            'listdir_per_call': round(counts['listdir'] / self.iterations, 1),
            'path_stat_per_call': round(counts['path_stat'] / self.iterations, 1),
            'os_stat_per_call': round(counts['os_stat'] / self.iterations, 1),
            'open_per_call': round(counts['open'] / self.iterations, 1),
        }


def _write_jpeg(path: Path, color: str) -> None:
    from PIL import Image
    Image.new('RGB', (64, 96), color).save(path, 'JPEG', quality=80)


def _nfo(index: int) -> str:
    code = f'ABC-{index:05}'
    return (f'<?xml version="1.0" encoding="utf-8"?>\n<movie><title>Title {index}</title>'
            f'<plot>Plot {index}</plot><num>{code}</num><uniqueid type="num">{code}</uniqueid>'
            f'<set><name>Series {index % 40}</name></set>'
            f'<studio>Studio {index % 30}</studio><premiered>20{10 + index % 15}-01-01</premiered>'
            f'<actor><name>Actress {index % 120}</name></actor></movie>\n')


def build(films: int, directories: int, stills: int, seed: int = 154):
    random.seed(seed)
    folder = Path(tempfile.mkdtemp(prefix=f'javsp-scan-bench-{films}-'))
    os.environ['JAVSP_WEB_DATA_DIR'] = str(folder / 'data')
    os.environ['JAVSP_VENDOR_DIR'] = str(ROOT / 'vendor/JavSP')
    from javsp_web import storage
    if not storage.DATA_DIR.is_relative_to(folder):
        raise RuntimeError(f'refusing to benchmark outside the temporary directory: {storage.DATA_DIR}')
    roots = []
    for number in range(directories):
        root = folder / 'media' / f'volume{number}'
        root.mkdir(parents=True)
        roots.append(root)
    gaps = {'missing_poster': 0, 'missing_preview': 0, 'corrupt_still': 0, 'missing_nfo': 0}
    for index in range(films):
        root = roots[index % directories]
        code = f'ABC-{index:05}'
        film = root / f'cat{index % 7}' / code
        film.mkdir(parents=True, exist_ok=True)
        video = film / f'{code}.mp4'
        video.write_bytes(b'x')
        # Stable for the 15 second incremental stability window.
        aged = time.time() - 3600
        os.utime(video, (aged, aged))
        if index % 100 == 97:
            gaps['missing_nfo'] += 1
        else:
            (film / f'{code}.nfo').write_text(_nfo(index), encoding='utf-8')
        if index % 10 == 9:
            gaps['missing_poster'] += 1
        else:
            _write_jpeg(film / 'poster.jpg', '#3050a0')
        _write_jpeg(film / 'fanart.jpg', '#a05030')
        if index % 20 == 19:
            gaps['missing_preview'] += 1
        else:
            _write_jpeg(film / 'preview.jpg', '#204020')
        gallery = film / 'extrafanart'
        gallery.mkdir()
        for still in range(stills):
            target = gallery / f'{still}.jpg'
            if index % 50 == 49 and still == 0:
                target.write_bytes(b'not an image')
                gaps['corrupt_still'] += 1
            else:
                _write_jpeg(target, '#606060')
    return {'folder': folder, 'roots': roots, 'gaps': gaps}


def _scanner(config):
    from javsp.config import Cfg
    return Cfg.model_validate(config).scanner


def _groups(tasks, config, roots):
    from javsp_web.scrape_status import internal_media_path
    from javsp.multipart import group_files
    videos, stats = [], {}
    for root in roots:
        found, counters = tasks._discover_videos(root, None, _scanner(config), False, internal_media_path,
                                                 lambda *_args: None)
        videos.extend(found)
        stats.update(counters)
    videos.sort(key=lambda item: str(item).lower())
    return group_files(videos, _scanner(config)), stats


def measure(films, directories, stills, iterations):
    fixture = build(films, directories, stills)
    roots, folder = fixture['roots'], fixture['folder']
    from javsp_web import tasks, storage, media_index, task_store
    from javsp_web.incremental import Inspector
    from javsp_web.scrape_status import internal_media_path

    _install_filesystem_counters()
    _install_sql_counter()
    config, preset = tasks._preset_config_data('default')
    # The synthetic videos are tiny; only the configured size threshold changes.
    config.setdefault('scanner', {})['minimum_size'] = 1
    groups, video_stats = _groups(tasks, config, roots)

    def inspector():
        candidate_records, candidate_identities = media_index.candidates_for(
            [Path(path) for paths in groups for path in paths])
        return Inspector(config, include_active=False, stat_cache=dict(video_stats),
                         media_records=media_index.records_for([Path(p) for paths in groups for p in paths]),
                         legacy_records=media_index.legacy_evidence_for([Path(p) for paths in groups for p in paths]),
                         candidate_records=candidate_records, candidate_identities=candidate_identities,
                         batch_validations=True, batch_index=True)

    def classify(cached):
        scan = inspector()
        decisions = [scan.classify_group(paths, cached=cached, learn=True) for paths in groups]
        scan.flush_index()
        scan.flush_validations()
        return decisions

    def clear_scan_cache():
        with media_index.connection() as db:
            db.execute('DELETE FROM scan_cache')

    def plan():
        tasks._prepare_tasks(str(roots[0]), 'default', skip_scraped=True, plan_only=True)

    # Warm the index exactly like a first scan does, then measure the repeat scan.
    classify(True)
    clear_scan_cache()
    classify(True)

    def changed():
        # One still per film changes: every group signature changes, the cached
        # decision cannot be reused, so the full local check runs again.
        for paths in groups:
            still = Path(paths[0]).parent / 'extrafanart' / '0.jpg'
            try:
                data = still.read_bytes()
            except OSError:
                continue
            still.write_bytes(data + b'\0')
        return classify(True)

    with patch.object(tasks, '_preset_config_data', return_value=(config, preset)):
        report = {
            'fixture': {'films': films, 'directories': directories, 'stills': stills,
                        'groups': len(groups), 'gaps': fixture['gaps']},
            'phases': {
                'discover': Phase('discover', lambda: _groups(tasks, config, roots), iterations).run(),
                'plan_scan': Phase('plan_scan', plan, max(3, iterations // 2)).run(),
                'steady_scan': Phase('steady_scan', lambda: classify(True), iterations).run(),
                'changed_scan': Phase('changed_scan', changed, max(3, iterations // 2)).run(),
                'full_check': Phase('full_check', lambda: classify(False), max(2, iterations // 3)).run(),
            },
        }
    import shutil
    shutil.rmtree(folder, ignore_errors=True)
    return report


def environment():
    binary = ''
    try:
        binary = subprocess.run(['ffmpeg', '-version'], capture_output=True, text=True).stdout.splitlines()[0]
    except (OSError, IndexError):
        pass
    return {'python': platform.python_version(), 'platform': platform.platform(), 'sqlite': sqlite3.sqlite_version,
            'cpu_count': os.cpu_count(), 'ffmpeg': binary,
            'commit': subprocess.run(['git', 'rev-parse', 'HEAD'], capture_output=True, text=True, cwd=ROOT).stdout.strip(),
            'data_dir': 'tempfile', 'media': 'synthetic 1-byte videos + 64x96 JPEGs', 'external_network': 'none'}


def compare(baseline, candidate):
    baseline = baseline.get('phases') and baseline or baseline['runs'][0]
    candidate = candidate.get('phases') and candidate or candidate['runs'][0]
    lines = ['| phase | before p50/p95 ms | after p50/p95 ms | delta p50 | SQL before/after | scandir before/after | stat before/after | open before/after |',
             '| --- | --- | --- | --- | --- | --- | --- | --- |']
    for name, before in baseline['phases'].items():
        after = candidate['phases'].get(name)
        if not after:
            continue
        delta = (after['median_ms'] - before['median_ms']) / before['median_ms'] * 100 if before['median_ms'] else 0.0
        stat_before = before['path_stat_per_call'] + before['os_stat_per_call']
        stat_after = after['path_stat_per_call'] + after['os_stat_per_call']
        lines.append(f"| {name} | {before['median_ms']}/{before['p95_ms']} | {after['median_ms']}/{after['p95_ms']} | {delta:+.1f}% | "
                     f"{before['sql_per_call']}/{after['sql_per_call']} | {before['scandir_per_call']}/{after['scandir_per_call']} | "
                     f"{stat_before}/{stat_after} | {before['open_per_call']}/{after['open_per_call']} |")
    return '\n'.join(lines)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--films', type=int, default=1000)
    parser.add_argument('--dirs', type=int, default=4)
    parser.add_argument('--stills', type=int, default=6)
    parser.add_argument('--iterations', type=int, default=6)
    parser.add_argument('--output', type=Path)
    parser.add_argument('--compare', nargs=2, type=Path, metavar=('BASELINE', 'CANDIDATE'))
    args = parser.parse_args()
    if args.compare:
        print(compare(json.loads(args.compare[0].read_text(encoding='utf-8')),
                      json.loads(args.compare[1].read_text(encoding='utf-8'))))
        return
    report = {'environment': environment(), 'method': __doc__.strip().splitlines()[0],
              'runs': [measure(args.films, args.dirs, args.stills, args.iterations)]}
    text = json.dumps(report, ensure_ascii=False, indent=2) + '\n'
    if args.output:
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(text, encoding='utf-8')
    else:
        print(text)


if __name__ == '__main__':
    main()