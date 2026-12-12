"""Reproducible fnOS sync (trim.media) benchmark on an isolated synthetic library.

Builds 1000 films across several media roots plus a fake trim.media SQLite database,
then runs the real bridge pipeline: full sync, unchanged incremental replay (must write
nothing), one changed NFO, batch scope for explicit paths, dry run, and the scrape-event
enqueue. Counts SQL statements, write statements, commits, directory listings, stats and
open calls per phase. No fnOS, no network, no production database.

    python scripts/benchmark_fnos.py --films 1000 --dirs 4 --output docs/perf/154/fnos-before.json
    python scripts/benchmark_fnos.py --compare before.json after.json
"""
from __future__ import annotations

import argparse
import builtins
import collections
import json
import os
from pathlib import Path
import platform
import sqlite3
import statistics
import subprocess
import sys
import tempfile
import time
import random
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

_counts = collections.Counter()
_counting = False
_originals: dict = {}
_WRITE_PREFIXES = ('INSERT', 'UPDATE', 'DELETE', 'REPLACE')

ITEM_COLUMNS = [
    "guid", "type", "path", "title", "original_title", "sort_title", "overview",
    "runtime", "release_date", "adult", "status", "fetch_status", "nfo_path",
    "content_ratings", "update_time", "posters", "backdrops", "poster_width",
    "poster_height", "poster_type", "poster_height_width_try", "backdrop_width",
    "backdrop_height", "backdrop_height_width_try",
]


def _trace(statement):
    if not _counting:
        return
    _counts['sql'] += 1
    if statement.lstrip().upper().startswith(_WRITE_PREFIXES):
        _counts['sql_write'] += 1


def _install_counters():
    if _originals:
        return
    _originals['Path.stat'] = Path.stat
    _originals['os.stat'] = os.stat
    _originals['os.scandir'] = os.scandir
    _originals['os.listdir'] = os.listdir
    _originals['open'] = builtins.open
    _originals['connect'] = sqlite3.connect

    class CountingConnection(sqlite3.Connection):
        def commit(self):
            if _counting:
                _counts['commit'] += 1
            return super().commit()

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

    def connect(*args, **kwargs):
        kwargs['factory'] = CountingConnection
        db = _originals['connect'](*args, **kwargs)
        db.set_trace_callback(_trace)
        return db

    sqlite3.connect = connect


def _cpu_now(process):
    if process is not None:
        times = process.cpu_times()
        return times.user + times.system
    return time.process_time()


class Phase:
    def __init__(self, name, call, iterations=1):
        self.name, self.call, self.iterations = name, call, iterations
        self.samples: list[dict] = []

    def run(self):
        self.call()
        try:
            import psutil
            process = psutil.Process()
        except ImportError:
            process = None
        global _counting
        wall, cpu, rss = [], [], []
        counts = collections.Counter()
        result = None
        for _ in range(self.iterations):
            _counts.clear()
            if process is not None:
                base_rss = process.memory_info().rss
            start_wall, start_cpu = time.perf_counter(), _cpu_now(process)
            _counting = True
            try:
                result = self.call()
            finally:
                _counting = False
            cpu.append((_cpu_now(process) - start_cpu) * 1000)
            wall.append((time.perf_counter() - start_wall) * 1000)
            if process is not None:
                rss.append(process.memory_info().rss - base_rss)
            sample = {'wall_ms': round(wall[-1], 2), 'cpu_ms': round(cpu[-1], 2),
                      'sql': _counts.get('sql', 0), 'sql_write': _counts.get('sql_write', 0),
                      'commits': _counts.get('commit', 0), 'listdir': _counts.get('listdir', 0),
                      'stat': _counts.get('path_stat', 0) + _counts.get('os_stat', 0),
                      'open': _counts.get('open', 0)}
            if isinstance(result, dict):
                sample.update({key: result.get(key) for key in
                               ('found', 'updated', 'skipped', 'failed', 'unchanged')})
            self.samples.append(sample)
            counts.update(_counts)
        wall.sort()
        return {
            'iterations': self.iterations,
            'median_ms': round(statistics.median(wall), 2),
            'p95_ms': round(wall[min(len(wall) - 1, int(round(0.95 * (len(wall) - 1))))], 2),
            'max_ms': round(wall[-1], 2),
            'cpu_mean_ms': round(statistics.mean(cpu), 2),
            'rss_delta_median_kb': round(statistics.median(rss) / 1024, 1) if rss else None,
            'sql_per_call': round(counts['sql'] / self.iterations, 1),
            'sql_write_per_call': round(counts['sql_write'] / self.iterations, 1),
            'commits_per_call': round(counts['commit'] / self.iterations, 1),
            'listdir_per_call': round(counts['listdir'] / self.iterations, 1),
            'scandir_per_call': round(counts['scandir'] / self.iterations, 1),
            'stat_per_call': round((counts['path_stat'] + counts['os_stat']) / self.iterations, 1),
            'open_per_call': round(counts['open'] / self.iterations, 1),
            'range_ms': [round(wall[0], 2), round(wall[-1], 2)],
            'samples': self.samples,
        }


def _nfo(index: int) -> str:
    code = f'ABC-{index:05}'
    actors = ''.join(f'<actor><name>Actress {index % 120}</name></actor>' for _ in range(3))
    genres = ''.join(f'<genre>Genre {suffix}</genre>' for suffix in ('A', 'B', 'C'))
    return (f'<?xml version="1.0" encoding="utf-8"?>\n<movie><title>Title {index}</title>'
            f'<originaltitle>Original {index}</originaltitle><plot>Plot {index}</plot>'
            f'<num>{code}</num><uniqueid type="num">{code}</uniqueid>'
            f'<premiered>20{10 + index % 15}-01-01</premiered><runtime>{100 + index % 40}</runtime>'
            f'{genres}{actors}<studio>Studio {index % 30}</studio></movie>\n')


def build_media(root: Path, films: int, directories: int) -> list[Path]:
    """Create the media tree once; a marker file makes later runs reuse it."""
    marker = root / '.built'
    if marker.is_file():
        return [root / f'volume{number}' for number in range(directories)]
    from PIL import Image
    roots = []
    for number in range(directories):
        (root / f'volume{number}').mkdir(parents=True, exist_ok=True)
        roots.append(root / f'volume{number}')
    for index in range(films):
        base = roots[index % directories]
        code = f'ABC-{index:05}'
        folder = base / f'cat{index % 7}' / code
        folder.mkdir(parents=True, exist_ok=True)
        video = folder / f'{code}.mp4'
        video.write_bytes(f'video {index}'.encode())
        aged = time.time() - 3600
        os.utime(video, (aged, aged))
        (folder / f'{code}.nfo').write_text(_nfo(index), encoding='utf-8')
        Image.new('RGB', (64, 96), '#3050a0').save(folder / 'poster.jpg', 'JPEG', quality=80)
        Image.new('RGB', (96, 64), '#a05030').save(folder / 'fanart.jpg', 'JPEG', quality=80)
    marker.write_text(str(films), encoding='utf-8')
    return roots


def create_trim_db(path: Path, films: int, directories: int, media_root: Path, host_root: str) -> None:
    from PIL import Image
    con = sqlite3.connect(path)
    con.execute("CREATE TABLE item (%s)" % ", ".join("%s TEXT" % name for name in ITEM_COLUMNS))
    con.execute("CREATE TABLE person (guid TEXT, lan TEXT, name TEXT, original_name TEXT, "
                "know_for_department TEXT, gender TEXT, profile_path TEXT, create_time TEXT, update_time TEXT)")
    con.execute('CREATE TABLE item_person (item_guid TEXT, person_guid TEXT, role TEXT, job TEXT, "order" TEXT, department TEXT)')
    con.execute("CREATE TABLE item_tag (item_guid TEXT, tag TEXT, type TEXT, PRIMARY KEY (item_guid, tag, type))")
    rows = []
    for index in range(films):
        code = f'ABC-{index:05}'
        relative = f'/volume{index % directories}/cat{index % 7}/{code}/{code}.mp4'
        rows.append((f'guid-{index:05}', 'Video', host_root + relative, code))
    con.executemany("INSERT INTO item (guid,type,path,title) VALUES (?,?,?,?)", rows)
    con.commit()
    con.close()
    del Image


PHASE_ITERATIONS = 1
ONLY_PHASES: tuple[str, ...] = ()


def measure(films: int, directories: int, fixtures: Path):
    media_root = fixtures / f'media-{films}'
    roots = build_media(media_root, films, directories)
    host_root = '/host/media'
    work = Path(tempfile.mkdtemp(prefix=f'javsp-fnos-bench-{films}-'))
    data = work / 'data'
    data.mkdir()
    trim_db = work / 'trimmedia.db'
    create_trim_db(trim_db, films, directories, media_root, host_root)
    img_dir = work / 'img'
    img_dir.mkdir()
    from javsp_web import storage
    from javsp_web.fnos_bridge import config as bridge_config
    from javsp_web.fnos_bridge import runner, state as sync_state
    settings = bridge_config.BridgeSettings(
        enabled=True, media_dirs=[str(root) for root in roots],
        path_map={str(media_root): host_root}, trim_db=str(trim_db), trim_img_dir=str(img_dir),
        download_actor_images=False, backup_db=False, sync_artwork=False,
    )
    log_lines = []
    log = log_lines.append
    summary = {}

    def reset_targets():
        """A cold target: fresh trim database and empty sync state for the measured full sync."""
        for suffix in ('', '-wal', '-shm'):
            Path(str(trim_db) + suffix).unlink(missing_ok=True)
        create_trim_db(trim_db, films, directories, media_root, host_root)
        state_file = sync_state.state_path()
        for suffix in ('', '-wal', '-shm'):
            Path(str(state_file) + suffix).unlink(missing_ok=True)

    def full():
        reset_targets()
        summary['full'] = runner.run_once(settings, log, mode='full', scope='full')
        return summary['full']

    def incremental():
        summary['incremental'] = runner.run_once(settings, log, mode='manual')
        return summary['incremental']

    def batch():
        folders = [str(path.parent) for path in sorted(media_root.rglob('*.nfo'))[:50]
                   if path.parent.name.startswith('ABC-')]
        # Force real updates: drop their cursors first (the reset is part of the measured cost).
        for folder in folders:
            nfo = Path(folder) / (Path(folder).name + '.nfo')
            sync_state.forget(sync_state.key(nfo))
        summary['batch'] = runner.run_once(settings, log, mode='scrape-batch', scope='batch', paths=folders)
        return summary['batch']

    def dry():
        summary['dry'] = runner.run_once(settings, log, mode='full', scope='full', dry_run=True)
        return summary['dry']

    def enqueue():
        folders = [str(path.parent) for path in sorted(media_root.rglob('*.nfo'))[:200]]
        return sync_state.enqueue(folders)

    change_counter = [0]

    def one_change():
        nfo = sorted(media_root.rglob('*.nfo'))[0]
        original = nfo.read_text(encoding='utf-8')
        change_counter[0] += 1
        try:
            nfo.write_text(original + f'<!--{change_counter[0]}-->', encoding='utf-8')
            summary['change'] = runner.run_once(settings, log, mode='manual')
        finally:
            nfo.write_text(original, encoding='utf-8')

    _install_counters()
    with patch.object(storage, 'DATA_DIR', data):
        report = {'fixture': {'films': films, 'directories': directories, 'roots': [str(root) for root in roots]},
                  'phases': {}}
        selected = set(ONLY_PHASES) if ONLY_PHASES else {
            'full_first', 'incremental_nochange', 'incremental_one_change', 'batch_paths_50', 'dry_run_full', 'enqueue_200'}
        if 'full_first' in selected:
            report['phases']['full_first'] = Phase('full_first', full, PHASE_ITERATIONS).run()
        if 'incremental_nochange' in selected:
            report['phases']['incremental_nochange'] = Phase('incremental_nochange', incremental).run()
        if 'incremental_one_change' in selected:
            report['phases']['incremental_one_change'] = Phase('incremental_one_change', one_change).run()
        if 'batch_paths_50' in selected:
            report['phases']['batch_paths_50'] = Phase('batch_paths_50', batch).run()
        if 'dry_run_full' in selected:
            report['phases']['dry_run_full'] = Phase('dry_run_full', dry).run()
        if 'enqueue_200' in selected:
            report['phases']['enqueue_200'] = Phase('enqueue_200', enqueue).run()
        report['counts'] = {name: {key: value.get(key) for key in ('found', 'updated', 'skipped', 'failed', 'unchanged')}
                            for name, value in summary.items()}
        if 'incremental' in report['counts']:
            report['counts']['incremental']['writes'] = report['phases'].get(
                'incremental_nochange', {}).get('sql_write_per_call')
            report['counts']['incremental']['commits'] = report['phases'].get(
                'incremental_nochange', {}).get('commits_per_call')
    return report, work


def environment():
    try:
        binary = subprocess.run(['ffmpeg', '-version'], capture_output=True, text=True).stdout.splitlines()[0]
    except (OSError, IndexError):
        binary = ''
    branch = subprocess.run(['git', 'rev-parse', '--abbrev-ref', 'HEAD'], capture_output=True, text=True, cwd=ROOT).stdout.strip()
    dirty = bool(subprocess.run(['git', 'status', '--porcelain', '--untracked-files=no'],
                                capture_output=True, text=True, cwd=ROOT).stdout.strip())
    return {'python': platform.python_version(), 'platform': platform.platform(), 'sqlite': sqlite3.sqlite_version,
            'branch': branch, 'dirty_tracked': dirty,
            'cpu_count': os.cpu_count(), 'ffmpeg': binary,
            'commit': subprocess.run(['git', 'rev-parse', 'HEAD'], capture_output=True, text=True, cwd=ROOT).stdout.strip(),
            'data_dir': 'tempfile', 'media': 'synthetic 1000 tiny videos + NFO + JPEG', 'external_network': 'none'}


def compare(baseline, candidate):
    baseline = baseline.get('phases') and baseline or baseline['runs'][0]
    candidate = candidate.get('phases') and candidate or candidate['runs'][0]
    lines = ['| phase | before p50/p95 ms | after p50/p95 ms | delta p50 | SQL before/after | write SQL | commits | listdir | stat |',
             '| --- | --- | --- | --- | --- | --- | --- | --- | --- |']
    for name, before in baseline['phases'].items():
        after = candidate['phases'].get(name)
        if not after:
            continue
        delta = (after['median_ms'] - before['median_ms']) / before['median_ms'] * 100 if before['median_ms'] else 0.0
        lines.append(f"| {name} | {before['median_ms']}/{before['p95_ms']} | {after['median_ms']}/{after['p95_ms']} | {delta:+.1f}% | "
                     f"{before['sql_per_call']}/{after['sql_per_call']} | {before['sql_write_per_call']}/{after['sql_write_per_call']} | "
                     f"{before['commits_per_call']}/{after['commits_per_call']} | "
                     f"{before['listdir_per_call']}/{after['listdir_per_call']} | {before['stat_per_call']}/{after['stat_per_call']} |")
    return '\n'.join(lines)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--films', type=int, default=1000)
    parser.add_argument('--iterations', type=int, default=1, help='measured full-sync repetitions')
    parser.add_argument('--only', default='', help='comma separated phases, e.g. full_first')
    parser.add_argument('--dirs', type=int, default=4)
    parser.add_argument('--fixtures', type=Path, default=Path(tempfile.gettempdir()) / 'javsp-fnos-fixtures-154')
    parser.add_argument('--output', type=Path)
    parser.add_argument('--compare', nargs=2, type=Path, metavar=('BASELINE', 'CANDIDATE'))
    args = parser.parse_args()
    global PHASE_ITERATIONS, ONLY_PHASES
    PHASE_ITERATIONS = max(0, args.iterations)
    ONLY_PHASES = tuple(name.strip() for name in args.only.split(',') if name.strip())
    if args.compare:
        print(compare(json.loads(args.compare[0].read_text(encoding='utf-8')),
                      json.loads(args.compare[1].read_text(encoding='utf-8'))))
        return
    random.seed(154)
    report, work = measure(args.films, args.dirs, args.fixtures)
    payload = {'environment': environment(), 'method': __doc__.strip().splitlines()[0], 'runs': [report]}
    text = json.dumps(payload, ensure_ascii=False, indent=2) + '\n'
    if args.output:
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(text, encoding='utf-8')
    else:
        print(text)
    import shutil
    shutil.rmtree(work, ignore_errors=True)


if __name__ == '__main__':
    main()