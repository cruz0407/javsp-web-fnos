#!/usr/bin/env python3
"""Item 209 — reconcile two read-only container snapshots.

Parses the key=value output of ``scripts/container_cgroup_snapshot.sh`` for
the Python (8090) and Go (8092) containers and prints the same-instant
working-set reconciliation instead of summing RSS:

    cgroup working set = anon + file + kernel + sock (+ residual)
    sum(RSS)           = sum(PSS) + shared pages counted once per sharer
    residual           = working_set - (anon + file + kernel + sock)

Unattributed residual is reported as-is; it is never folded into a leak
claim. Missing fields (e.g. no cgroup, old kernel without smaps_rollup)
render as ``n/a``.

Usage::

    python3 scripts/reconcile_container_snapshots.py py-sample.txt go-sample.txt \\
        [--json out.json]
    python3 scripts/reconcile_container_snapshots.py --self-test
"""
from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

MIB = 1024.0 * 1024.0
CGROUP_COMPS = ('anon', 'file', 'kernel', 'sock')


def parse_snapshot(text: str) -> dict:
    data = {'fields': {}, 'procs': [], 'tree': None}
    for raw in text.splitlines():
        line = raw.strip()
        if not line or line.startswith('#'):
            continue
        tokens = line.split()
        if tokens[0] == 'proc':
            row = {}
            for token in tokens[1:]:
                key, _, value = token.partition('=')
                row[key] = value
            data['procs'].append(row)
            continue
        if tokens[0] == 'tree':
            row = {}
            for token in tokens[1:]:
                key, _, value = token.partition('=')
                row[key] = int(value) if value.lstrip('-').isdigit() else value
            data['tree'] = row
            continue
        key, sep, value = line.partition('=')
        if not sep:
            continue
        value = value.strip()
        data['fields'][key] = int(value) if value.lstrip('-').isdigit() else value
    return data


def _int(value):
    return value if isinstance(value, int) else None


def account(snapshot: dict) -> dict:
    fields = snapshot['fields']
    tree = snapshot['tree'] or {}

    def stat(key):
        return _int(fields.get(f'cgroup_memory_stat_{key}'))

    ws = _int(fields.get('cgroup_memory_current'))
    comps = {key: stat(key) for key in CGROUP_COMPS}
    known = {key: value for key, value in comps.items() if value is not None}
    component_sum = sum(known.values()) if known else None
    residual = None
    if ws is not None and component_sum is not None:
        residual = ws - component_sum
    rss_sum = _int(tree.get('rss_sum'))
    pss_sum = _int(tree.get('pss_sum'))
    dirty_sum = _int(tree.get('private_dirty_sum'))
    return {
        'label': fields.get('label'),
        'timestamp_utc': fields.get('timestamp_utc'),
        'hostname': fields.get('hostname'),
        'root_pid': fields.get('root_pid'),
        'cgroup_version': fields.get('cgroup_version'),
        'cgroup_path': fields.get('cgroup_path'),
        'working_set': ws,
        'cgroup_peak': _int(fields.get('cgroup_memory_peak')),
        'anon': comps['anon'], 'file': comps['file'],
        'kernel': comps['kernel'], 'sock': comps['sock'],
        'slab': stat('slab'), 'shmem': stat('shmem'),
        'kernel_stack': stat('kernel_stack'),
        'file_dirty': stat('file_dirty'), 'file_writeback': stat('file_writeback'),
        'component_sum': component_sum,
        'residual': residual,
        'pss_sum': pss_sum,
        'private_dirty_sum': dirty_sum,
        'rss_sum': rss_sum,
        'rss_minus_pss': (rss_sum - pss_sum) if (rss_sum is not None and pss_sum is not None) else None,
        'process_count': len(snapshot['procs']),
        'tree_line': tree,
        'oom': _int(fields.get('cgroup_memory_events_oom')),
        'oom_kill': _int(fields.get('cgroup_memory_events_oom_kill')),
        'raw_fields': fields,
    }


def _mib(value):
    return None if value is None else round(value / MIB, 2)


def reconcile(py_snapshot: dict, go_snapshot: dict) -> dict:
    py = account(py_snapshot)
    go = account(go_snapshot)

    def delta(key):
        a, b = py.get(key), go.get(key)
        return b - a if (a is not None and b is not None) else None

    return {
        'python': py,
        'go': go,
        'delta_go_minus_python': {
            key: delta(key) for key in (
                'working_set', 'anon', 'file', 'kernel', 'sock', 'slab', 'shmem',
                'residual', 'pss_sum', 'private_dirty_sum', 'rss_sum', 'rss_minus_pss',
                'component_sum', 'process_count')
        },
        'identity': ('working_set = anon + file + kernel + sock + residual; '
                     'sum(RSS) = sum(PSS) + shared pages counted per sharer; '
                     'unattributed residual is kept, not treated as a leak'),
    }


def _cell(value):
    if value is None:
        return 'n/a'
    if isinstance(value, (int, float)):
        return f'{_mib(value):.2f}' if abs(value) > 4096 else str(value)
    return str(value)


def render(result: dict) -> str:
    py, go = result['python'], result['go']
    lines = ['# 209 两容器同刻只读对账（单位 MiB，除计数字段）', '']
    lines.append(f"- Python: label=`{py.get('label')}` 时间=`{py.get('timestamp_utc')}` root_pid=`{py.get('root_pid')}` "
                 f"cgroup=v{py.get('cgroup_version')} 进程数={py.get('process_count')}")
    lines.append(f"- Go: label=`{go.get('label')}` 时间=`{go.get('timestamp_utc')}` root_pid=`{go.get('root_pid')}` "
                 f"cgroup=v{go.get('cgroup_version')} 进程数={go.get('process_count')}")
    lines.append('')
    lines.append('| 指标 (MiB) | Python | Go | Δ(Go−Py) |')
    lines.append('| --- | ---: | ---: | ---: |')
    rows = [
        ('cgroup working_set', 'working_set'),
        ('cgroup anon', 'anon'),
        ('cgroup file', 'file'),
        ('cgroup kernel', 'kernel'),
        ('cgroup sock', 'sock'),
        ('cgroup slab', 'slab'),
        ('cgroup shmem', 'shmem'),
        ('cgroup 组成合计 anon+file+kernel+sock', 'component_sum'),
        ('cgroup 残差 working_set−组成', 'residual'),
        ('Σ 进程 PSS', 'pss_sum'),
        ('Σ 进程 Private_Dirty', 'private_dirty_sum'),
        ('Σ 进程 RSS（重复计共享页）', 'rss_sum'),
        ('ΣRSS−ΣPSS（共享页重复计数）', 'rss_minus_pss'),
    ]
    for label, key in rows:
        lines.append(f"| {label} | {_cell(py.get(key))} | {_cell(go.get(key))} | "
                     f"{_cell(result['delta_go_minus_python'].get(key))} |")
    lines.append('')
    if py.get('residual') is not None or go.get('residual') is not None:
        lines.append(f"- 保留未解释残差：Python {_cell(py.get('residual'))} MiB，Go {_cell(go.get('residual'))} MiB"
                     f"（残差=working_set−anon−file−kernel−sock；含 kernel_stack/页表等未列项与记账边界）。")
    lines.append('- 口径：同一挂钟时刻各取一次；RSS 合计会按共享者重复计入共享页，不能用“相加 RSS”推断 fork 共享或堆泄漏；'
                 'PSS 按共享者分摊，cgroup working set 含未映射到进程的 page cache 与内核占用。')
    return '\n'.join(lines) + '\n'


def self_test() -> int:
    py_text = (
        'format=halfgo209-container-snapshot-v1\n'
        'timestamp_utc=2026-12-19T00:00:00Z\n'
        'label=python:py\nroot_pid=10\ncgroup_version=2\ncgroup_path=/sys/fs/cgroup\n'
        'cgroup_memory_current=209715200\n'
        'cgroup_memory_stat_anon=104857600\n'
        'cgroup_memory_stat_file=52428800\n'
        'cgroup_memory_stat_kernel=10485760\n'
        'cgroup_memory_stat_sock=1048576\n'
        'cgroup_memory_stat_slab=5242880\n'
        'proc pid=10 ppid=1 role=main name=python rss=125829120 pss=100663296 private_dirty=96468992 threads=22 cpu_ticks=100\n'
        'proc pid=11 ppid=10 role=child name=ffmpeg rss=31457280 pss=26214400 private_dirty=20000000 threads=4 cpu_ticks=10\n'
        'tree procs=2 rss_sum=157286400 pss_sum=126877696 private_dirty_sum=116468992 rss_anon_sum=0 rss_file_sum=0 vmhwm_sum=0 cpu_ticks_sum=110\n'
    )
    go_text = (
        'format=halfgo209-container-snapshot-v1\n'
        'timestamp_utc=2026-12-19T00:00:00Z\n'
        'label=go:go\nroot_pid=20\ncgroup_version=2\ncgroup_path=/sys/fs/cgroup\n'
        'cgroup_memory_current=178257920\n'
        'cgroup_memory_stat_anon=104857600\n'
        'cgroup_memory_stat_file=31457280\n'
        'cgroup_memory_stat_kernel=10485760\n'
        'cgroup_memory_stat_sock=131072\n'
        'proc pid=20 ppid=1 role=main name=javsp-go rss=120000000 pss=96000000 private_dirty=90000000 threads=17 cpu_ticks=50\n'
        'tree procs=1 rss_sum=120000000 pss_sum=96000000 private_dirty_sum=90000000 rss_anon_sum=0 rss_file_sum=0 vmhwm_sum=0 cpu_ticks_sum=50\n'
    )
    failures = []
    py = parse_snapshot(py_text)
    go = parse_snapshot(go_text)
    result = reconcile(py, go)
    if result['python']['working_set'] != 209715200 or result['go']['working_set'] != 178257920:
        failures.append('working_set parse')
    if result['python']['residual'] != 209715200 - (104857600 + 52428800 + 10485760 + 1048576):
        failures.append(f"residual {result['python']['residual']}")
    if result['python']['rss_minus_pss'] != 157286400 - 126877696:
        failures.append('rss_minus_pss')
    if result['delta_go_minus_python']['working_set'] != 178257920 - 209715200:
        failures.append('delta')
    if 'cgroup 残差' not in render(result):
        failures.append('render')
    # Missing cgroup fields must degrade to None/n/a, never crash.
    bare = reconcile(parse_snapshot('root_pid=1\n'), parse_snapshot('root_pid=2\n'))
    if bare['python']['working_set'] is not None or not render(bare):
        failures.append('missing fields')
    if failures:
        print('SELF-TEST FAILED')
        for item in failures:
            print(' -', item)
        return 1
    print('SELF-TEST OK')
    return 0


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('python_snapshot', nargs='?')
    parser.add_argument('go_snapshot', nargs='?')
    parser.add_argument('--json', default='')
    parser.add_argument('--self-test', action='store_true')
    args = parser.parse_args(argv)
    if args.self_test:
        return self_test()
    if not args.python_snapshot or not args.go_snapshot:
        parser.error('python_snapshot and go_snapshot files are required')
    py = parse_snapshot(Path(args.python_snapshot).read_text(encoding='utf-8', errors='replace'))
    go = parse_snapshot(Path(args.go_snapshot).read_text(encoding='utf-8', errors='replace'))
    result = reconcile(py, go)
    print(render(result))
    if args.json:
        Path(args.json).write_text(json.dumps(result, ensure_ascii=False, indent=1), encoding='utf-8')
    return 0


if __name__ == '__main__':
    raise SystemExit(main())