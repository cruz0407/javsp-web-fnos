#!/usr/bin/env python3
"""Render the image-size comparison table from `image_audit.py` JSON files.

    python scripts/image_audit_compare.py baseline.json candidate.json [optional.json]

Prints GitHub-flavoured markdown: the three size figures, the layer diff and the
shared layers between the default and optional images, build/incremental timings
and the failed checks. Kept separate from the audit so the report can be
regenerated from the recorded JSON instead of retyped.
"""
from __future__ import annotations

import json
import sys


def load(path: str) -> dict:
    with open(path, encoding='utf-8') as handle:
        return json.load(handle)


def mb(value) -> str:
    if value is None:
        return '—'
    return f'{value / 1e6:.1f} MB'


def pct(before, after) -> str:
    if not before or after is None:
        return '—'
    return f'{(after - before) / before * 100:+.1f}%'


def sizes_table(baseline: dict, candidate: dict, optional: dict | None) -> None:
    rows = [('compressed OCI', 'compressed_bytes'), ('local store', 'store_bytes'),
            ('uncompressed layers', 'uncompressed_bytes'), ('installed files', 'installed_bytes')]
    print('| metric | baseline | candidate | delta |')
    print('| --- | --- | --- | --- |')
    for label, key in rows:
        base = baseline['sizes'].get(key)
        cand = candidate['sizes'].get(key)
        print(f'| {label} | {mb(base)} | {mb(cand)} | {pct(base, cand)} |')
    print(f"| layers | {baseline['image']['layer_count']} | {candidate['image']['layer_count']} | "
          f"{candidate['image']['layer_count'] - baseline['image']['layer_count']:+d} |")
    print(f"| full build | {baseline['build']['first_build_seconds']:.0f} s | "
          f"{candidate['build']['first_build_seconds']:.0f} s | |")
    print(f"| build context | {mb(baseline['context']['bytes'])} / {baseline['context']['files']} files | "
          f"{mb(candidate['context']['bytes'])} / {candidate['context']['files']} files | {pct(baseline['context']['bytes'], candidate['context']['bytes'])} |")
    for label, data in (('baseline', baseline), ('candidate', candidate)):
        inc = data.get('incremental') or {}
        if inc:
            print(f"| source-only rebuild ({label}) | {inc['build_seconds']:.0f} s, "
                  f"+{mb(inc.get('new_layer_compressed_bytes'))}, {inc['shared_layer_count']} shared layers | | |")
    if optional:
        print(f"| optional no-browser | — | {mb(optional['sizes'].get('compressed_bytes'))} "
              f"({pct(baseline['sizes'].get('compressed_bytes'), optional['sizes'].get('compressed_bytes'))}) | |")


def layer_table(candidate: dict) -> None:
    print('| # | compressed | uncompressed | layer |')
    print('| --- | --- | --- | --- |')
    for index, layer in enumerate(candidate.get('oci', {}).get('layers', [])):
        created = (layer.get('created_by') or '').replace('|', '\\|')
        uncompressed = f"{layer.get('uncompressed_bytes', 0) / 1e6:.1f} MB"
        print(f"| {index} | {layer['compressed_bytes'] / 1e6:.2f} MB | {uncompressed} | `{created[:140]}` |")


def shared_layers(baseline: dict, candidate: dict, optional: dict | None) -> None:
    base = set(baseline['image']['layer_digests'])
    cand = set(candidate['image']['layer_digests'])
    print(f'- baseline ∩ candidate: {len(base & cand)} layers shared of {len(base)} / {len(cand)}')
    print(f'- candidate-only: {len(cand - base)} layers, baseline-only: {len(base - cand)} layers')
    if optional:
        opt = set(optional['image']['layer_digests'])
        print(f'- candidate ∩ optional: {len(cand & opt)} layers shared; the optional image adds '
              f'{len(opt - cand)} and skips {len(cand - opt)}')
        shared_bytes = sum(layer['compressed_bytes'] for layer in candidate.get('oci', {}).get('layers', [])
                           if layer['digest'] in opt)
        print(f'- shared compressed payload between default and optional: {shared_bytes / 1e6:.1f} MB')


def checks_table(documents: dict[str, dict]) -> None:
    names = sorted({name for data in documents.values() for name in data['probe']['checks']})
    print('| check | ' + ' | '.join(documents) + ' |')
    print('| --- | ' + ' | '.join('---' for _ in documents) + ' |')
    for name in names:
        cells = []
        for data in documents.values():
            entry = data['probe']['checks'].get(name)
            if not entry:
                cells.append('—')
                continue
            detail = entry['detail'][:60].replace('|', '\\|')
            cells.append(f"{entry['status']} {detail}".strip())
        print(f'| {name} | ' + ' | '.join(cells) + ' |')
    for label, data in documents.items():
        failed = data['verification']['required_failed']
        print(f"- {label}: required checks {'PASS' if not failed else 'FAIL ' + '; '.join(failed)}")


def main(argv: list[str]) -> int:
    if len(argv) < 3:
        print(__doc__)
        return 2
    baseline = load(argv[1])
    candidate = load(argv[2])
    optional = load(argv[3]) if len(argv) > 3 else None
    print(f"baseline: `{baseline['commit'][:12]}` target=`{baseline['target']}`\n")
    print(f"candidate: `{candidate['commit'][:12]}` target=`{candidate['target']}`\n")
    sizes_table(baseline, candidate, optional)
    print()
    shared_layers(baseline, candidate, optional)
    print()
    print('### candidate layers\n')
    layer_table(candidate)
    print()
    documents = {'baseline': baseline, 'candidate': candidate}
    if optional:
        documents['optional'] = optional
    print('### functional checks\n')
    checks_table(documents)
    return 0


if __name__ == '__main__':
    raise SystemExit(main(sys.argv))