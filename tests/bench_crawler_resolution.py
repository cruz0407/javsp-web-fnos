"""Measure repeated crawler-version resolution inside one task snapshot.

The Web worker resolves a same-name built-in/custom choice twice before a task
starts: once in ``ensure_same_name_decisions`` and again in
``source_choice_map``.  This benchmark uses disposable synthetic files and
counts content reads, hashed bytes and AST copy scans separately, so the numbers
do not touch real crawlers or a user data directory.

Usage:
    python tests/bench_crawler_resolution.py --conflicts 8 --tasks 3 --json
"""
from __future__ import annotations

import argparse
import json
import sys
import tempfile
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp_web import crawler_resolution


def _source_text() -> str:
    candidate = ROOT / 'vendor/JavSP/javsp/web/avsox.py'
    return candidate.read_text(encoding='utf-8')


def _build(root: Path, conflicts: int) -> tuple[dict[str, Path], dict[str, Path]]:
    built_dir, custom_dir = root / 'built', root / 'custom'
    built_dir.mkdir(parents=True)
    custom_dir.mkdir(parents=True)
    source = _source_text()
    built, custom = {}, {}
    for index in range(conflicts):
        name = f'bench{index}'
        built[name] = built_dir / f'{name}.py'
        custom[name] = custom_dir / f'{name}.py'
        built[name].write_text(source, encoding='utf-8')
        custom[name].write_text(source + '\n# custom copy\n', encoding='utf-8')
    return built, custom


def _reset_cache() -> None:
    reset = getattr(crawler_resolution, 'reset_version_cache', None)
    if reset is not None:
        reset()


def _counted(module):
    # One ``_version_source`` call is one file open plus one content read; the
    # bytes it returns feed the hash and the AST scan, so the three counters
    # separate real disk reads from hashing and parsing.
    counters = {'file_reads': 0, 'hash_bytes': 0, 'ast_scans': 0}
    original_source = module._version_source
    original_copy = module._copy_capable

    def source_counted(path):
        result = original_source(path)
        if result is not None:
            counters['file_reads'] += 1
            counters['hash_bytes'] += len(result[1])
        return result

    def copy_counted(path, raw=None):
        counters['ast_scans'] += 1
        return original_copy(path, raw)

    module._version_source = source_counted
    module._copy_capable = copy_counted
    return counters, lambda: (setattr(module, '_version_source', original_source),
                              setattr(module, '_copy_capable', original_copy))


def run(conflicts: int, tasks: int) -> dict:
    directory = tempfile.TemporaryDirectory(prefix='crawler-resolution-')
    try:
        built, custom = _build(Path(directory.name), conflicts)
        names = sorted(built)
        rows = []
        _reset_cache()
        for task in range(tasks):
            counters, restore = _counted(crawler_resolution)
            started = time.perf_counter()
            try:
                crawler_resolution.ensure_same_name_decisions(built, custom, ())
                choices = crawler_resolution.source_choice_map(names, built, custom, ())
            finally:
                restore()
            elapsed = (time.perf_counter() - started) * 1000
            rows.append({
                'task': task,
                'cold': task == 0,
                'choices': len(choices),
                'file_reads': counters['file_reads'],
                'hash_bytes': counters['hash_bytes'],
                'ast_scans': counters['ast_scans'],
                'unique_files': conflicts * 2,
                'duplicate_reads': max(0, counters['file_reads'] - conflicts * 2),
                'ms': round(elapsed, 2),
            })
        return {
            'conflicts': conflicts,
            'tasks': tasks,
            'cached_resolution_available': hasattr(crawler_resolution, 'reset_version_cache'),
            'rows': rows,
        }
    finally:
        directory.cleanup()


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--conflicts', type=int, default=8,
                        help='number of same-name built-in/custom pairs (default: 8)')
    parser.add_argument('--tasks', type=int, default=3,
                        help='number of task snapshots to resolve (default: 3)')
    parser.add_argument('--json', action='store_true', help='print one JSON document')
    args = parser.parse_args()
    if args.conflicts < 1 or args.tasks < 1:
        parser.error('--conflicts and --tasks must be positive')
    result = run(args.conflicts, args.tasks)
    if args.json:
        print(json.dumps(result, ensure_ascii=False, indent=2))
        return
    print(f"conflicts={result['conflicts']} cached={result['cached_resolution_available']}")
    for row in result['rows']:
        print(f"task={row['task']} cold={row['cold']} file_reads={row['file_reads']} "
              f"hash_bytes={row['hash_bytes']} ast_scans={row['ast_scans']} "
              f"duplicates={row['duplicate_reads']} ms={row['ms']}")


if __name__ == '__main__':
    main()