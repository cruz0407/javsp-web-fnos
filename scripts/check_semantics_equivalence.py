"""Dump normalized scan/library semantics for a baseline and a candidate build to diff.

Three sections, all on synthetic fixtures in temporary directories:
- ``scan_decisions``: every film group's state, label, missing kinds, availability flags and
  local NFO/title facts, plus aggregate state and gap counts.
- ``scan_mount_lost``: the same grouping after the media root disappears; the scan must report
  the films as unavailable instead of silently treating the library as empty.
- ``library_mount_lost``: overview totals and catalog row counts before/after a configured media
  root vanishes: records must be retained (no deletion on a disconnected mount).

    python scripts/check_semantics_equivalence.py --output /tmp/semantics.json
"""
from __future__ import annotations

import argparse
import importlib.util
import json
import os
from pathlib import Path
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))


def _load(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def scan_section(films: int, directories: int, stills: int) -> dict:
    scan = _load('benchmark_scan', ROOT / 'scripts' / 'benchmark_scan.py')
    fixture = scan.build(films, directories, stills)
    roots = fixture['roots']
    from javsp_web import tasks, storage, media_index
    from unittest.mock import patch

    data_dir = storage.DATA_DIR
    config, preset = tasks._preset_config_data('default')
    config.setdefault('scanner', {})['minimum_size'] = 1

    def decisions():
        collected = []
        with patch.object(tasks, '_preset_config_data', return_value=(config, preset)):
            for root in roots:
                collected.extend(tasks._prepare_tasks(str(root), 'default', skip_scraped=True, plan_only=True))
        return collected

    first = decisions()
    # Second pass in the same process exercises the cached/indexed path.
    second = decisions()

    def normalize(items):
        rows = []
        for item in items:
            files = item.get('files') or []
            rows.append({
                'group': sorted(Path(path).name for path in files),
                'state': item.get('state'),
                'label': item.get('label'),
                'missing_kinds': sorted(item.get('missing_kinds') or []),
                'missing_count': len(item.get('missing') or []),
                'availability': item.get('availability') or {},
                'metadata_valid': bool(item.get('metadata_valid')),
                'readonly': bool(item.get('readonly')),
                'preview_missing': bool(item.get('preview_missing')),
                'has_nfo': bool(item.get('nfo')),
                'nfo_title': item.get('nfo_title') or '',
            })
        rows.sort(key=lambda row: row['group'])
        return rows

    states = {}
    kinds = {}
    for item in first:
        states[item.get('state')] = states.get(item.get('state'), 0) + 1
        for kind in item.get('missing_kinds') or []:
            kinds[kind] = kinds.get(kind, 0) + 1
    section = {'fixture': {'films': films, 'directories': directories, 'stills': stills},
               'first': normalize(first), 'second': normalize(second),
               'states': dict(sorted(states.items())), 'missing_kinds': dict(sorted(kinds.items())),
               'same_twice': normalize(first) == normalize(second)}

    # Mount loss: the root disappears; the scan must not report a clean empty library.
    moved = roots[0].with_name(roots[0].name + '-offline')
    roots[0].rename(moved)
    try:
        try:
            lost = decisions()
            section['mount_lost'] = {'raised': '', 'decisions': normalize(lost)}
        except Exception as exc:  # noqa: BLE001 - the message itself is the evidence
            section['mount_lost'] = {'raised': type(exc).__name__ + ': ' + str(exc), 'decisions': []}
        with media_index.connection() as db:
            section['mount_lost']['media_index_rows'] = db.execute('SELECT COUNT(*) FROM media').fetchone()[0]
    finally:
        moved.rename(roots[0])
    return section


def library_section(films: int) -> dict:
    bench = _load('benchmark_library', ROOT / 'scripts' / 'benchmark_library.py')
    fixture = bench.build(films)
    from javsp_web import library, media, storage
    from types import SimpleNamespace
    import importlib
    from unittest.mock import patch

    bridge = importlib.import_module('javsp_web.fnos_bridge.manager')
    media_root = fixture['media_root']
    media.clear_catalog_cache()
    with patch.object(bridge.manager, 'settings', return_value=SimpleNamespace(media_dirs=[str(media_root)])):
        library.clear_collection_cache()
        before = library.overview_page(500, 0, [], sort='added_at')
        moved = media_root.with_name(media_root.name + '-offline')
        media_root.rename(moved)
        try:
            library.clear_collection_cache()
            during = library.overview_page(500, 0, [], sort='added_at')
        finally:
            moved.rename(media_root)
    from javsp_web import task_store
    catalog = task_store.catalog()['items']
    library.clear_collection_cache()
    with patch.object(bridge.manager, 'settings', return_value=SimpleNamespace(media_dirs=[str(media_root)])):
        after = library.overview_page(500, 0, [], sort='added_at')
    fixture['fake'].stop()
    return {
        'before_total': before['total'], 'during_total': during['total'], 'after_total': after['total'],
        'catalog_rows_after': len(catalog),
        'retained_ids': sorted(item['id'] for item in catalog)[:5],
        'same_items_after_restore': [item['id'] for item in before['items']] == [item['id'] for item in after['items']],
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--films', type=int, default=200)
    parser.add_argument('--dirs', type=int, default=2)
    parser.add_argument('--stills', type=int, default=4)
    parser.add_argument('--library-films', type=int, default=200)
    parser.add_argument('--section', choices=['all', 'scan', 'library'], default='all', help=argparse.SUPPRESS)
    parser.add_argument('--output', type=Path)
    parser.add_argument('--child-output', type=Path, help=argparse.SUPPRESS)
    args = parser.parse_args()
    if args.section != 'all':
        # Each section gets its own data directory before javsp_web.storage is imported.
        with tempfile.TemporaryDirectory(prefix='javsp-semantics-') as temp:
            os.environ['JAVSP_WEB_DATA_DIR'] = str(Path(temp) / 'data')
            section = {'scan': lambda: scan_section(args.films, args.dirs, args.stills),
                       'library': lambda: library_section(args.library_films)}[args.section]()
        text = json.dumps(section, ensure_ascii=False, indent=2, sort_keys=True) + '\n'
        if args.child_output:
            args.child_output.parent.mkdir(parents=True, exist_ok=True)
            args.child_output.write_text(text, encoding='utf-8')
        else:
            print(text)
        return
    import subprocess
    report = {}
    with tempfile.TemporaryDirectory(prefix='javsp-semantics-out-') as out:
        for name in ('scan', 'library'):
            target = Path(out) / f'{name}.json'
            subprocess.run([sys.executable, str(Path(__file__)), '--section', name, '--films', str(args.films),
                            '--dirs', str(args.dirs), '--stills', str(args.stills),
                            '--library-films', str(args.library_films), '--child-output', str(target)], check=True)
            report[name] = json.loads(target.read_text(encoding='utf-8'))
    text = json.dumps(report, ensure_ascii=False, indent=2, sort_keys=True) + '\n'
    if args.output:
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(text, encoding='utf-8')
    else:
        print(text)


if __name__ == '__main__':
    main()