"""Dump the overview surface for a fixed fixture so a baseline and a candidate can be diffed.

The output is canonical JSON: ids, order, totals, group membership and warnings. Run it in
both worktrees on the same commit-independent fixture and compare the bytes.

    python scripts/check_overview_equivalence.py --output /tmp/overview.json
"""
from __future__ import annotations

import argparse
import importlib.util
import json
import os
from pathlib import Path
import sys
import tempfile
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))


def load_benchmark():
    spec = importlib.util.spec_from_file_location('benchmark_library', ROOT / 'scripts' / 'benchmark_library.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--films', type=int, default=84)
    parser.add_argument('--output', type=Path)
    args = parser.parse_args()
    counter = load_benchmark()
    fixture = counter.build(args.films)
    folder, libraries = fixture['folder'], fixture['libraries']
    import importlib
    bridge = importlib.import_module('javsp_web.fnos_bridge.manager')
    from javsp_web import library

    def page(**kwargs):
        result = library.overview_page(kwargs.pop('limit', 24), kwargs.pop('offset', 0), libraries, **kwargs)
        return {'ids': [item['id'] for item in result['items']], 'total': result['total'],
                'offset': result['offset'], 'limit': result['limit'],
                'warnings': result['warnings']}

    def groups(**kwargs):
        result = library.overview_groups(kwargs.pop('by', 'all'), kwargs.pop('offset', 0),
                                         kwargs.pop('limit', 24), kwargs.pop('query', ''), libraries, **kwargs)
        return {'keys': [{'key': group['key'], 'count': group['count'],
                          'covers': [cover['id'] for cover in group['covers']]} for group in result['groups']],
                'total': result['total'], 'all': result['all']['count'], 'warnings': result['warnings']}

    from types import SimpleNamespace
    with patch.object(bridge.manager, 'settings', return_value=SimpleNamespace(media_dirs=[str(fixture['media_root'])])):
        dump = {
            'page_1': page(),
            'page_2': page(offset=24),
            'page_last': page(offset=60),
            'page_sorted_added': page(sort='added_at'),
            'page_sorted_asc': page(direction='asc'),
            'page_query': page(query='Title 1'),
            'page_group_actress': page(group_by='actress', group='Actress 3'),
            'page_query_empty': page(query='no such film'),
            'groups_all': groups(),
            'groups_library': groups(by='library'),
            'groups_actress': groups(by='actress'),
            'groups_actress_all': groups(by='actress', actress_scope='all'),
            'groups_year': groups(by='year'),
            'groups_producer': groups(by='producer', limit=50),
        }
    fixture['fake'].stop()
    text = json.dumps(dump, ensure_ascii=False, indent=2, sort_keys=True) + '\n'
    if args.output:
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(text, encoding='utf-8')
    else:
        print(text)


if __name__ == '__main__':
    main()