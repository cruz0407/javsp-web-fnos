#!/usr/bin/env python3
"""Re-record crawler golden fixtures with the current vendor Python crawlers.

The bundled vendor/JavSP/unittest/data fixtures predate the 2026-10 airav.io
migration and the 2026-12 JavBus age-cookie change.  This script drives the
current Python implementation for every fixture id/crawler pair and writes the
fresh `str(MovieInfo)` output to go/internal/provider/testdata/golden/ plus a
manifest with per-case outcomes.  It needs network access; Go CI consumes the
committed testdata only (zero external network).

Usage:
    python go/internal/provider/testdata/record_python_goldens.py [--only airavfix] [--jobs 4]
"""
from __future__ import annotations

import argparse
import concurrent.futures
import json
import re
import sys
import threading
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[4]
VENDOR = ROOT / 'vendor' / 'JavSP'
sys.path.insert(0, str(VENDOR))

from javsp.crawler_sources import load_crawler  # noqa: E402
from javsp.datatype import MovieInfo  # noqa: E402

OLD_DIR = VENDOR / 'unittest' / 'data'
OUT_DIR = Path(__file__).resolve().parent / 'golden'
MODULE_ALIASES = {'javbus': 'jabusfix', 'airav': 'airavfix', 'jav321': 'jav321fix'}
_NAME_RE = re.compile(r'^(.*) \(([^()]+)\)\.json$')
_LOAD_LOCK = threading.Lock()
_LOADED = {}


def load_module(name: str):
    with _LOAD_LOCK:
        if name not in _LOADED:
            _LOADED[name] = load_crawler(name)
        return _LOADED[name]


def record_one(name: str):
    match = _NAME_RE.match(name)
    if not match:
        return {'file': name, 'ok': False, 'error_kind': 'InvalidName', 'error': 'unparsable fixture name'}
    avid, crawler = match.group(1), match.group(2)
    module_name = MODULE_ALIASES.get(crawler, crawler)
    started = time.time()
    try:
        module = load_module(module_name)
        info = MovieInfo(cid=avid) if crawler == 'fanza' else MovieInfo(avid)
        module.parse_data(info)
        if not info.title and not info.cover:
            raise ValueError('parser produced neither title nor cover')
        payload = str(info)
        # Validate round-trip through json to guarantee valid UTF-8 JSON.
        json.loads(payload)
        (OUT_DIR / name).write_text(payload + '\n', encoding='utf-8')
        return {'file': name, 'crawler': crawler, 'module': module_name, 'avid': avid,
                'ok': True, 'elapsed': round(time.time() - started, 2)}
    except Exception as exc:  # noqa: BLE001 - recording manifest captures every outcome
        return {'file': name, 'crawler': crawler, 'module': module_name, 'avid': avid,
                'ok': False, 'error_kind': type(exc).__name__, 'error': str(exc)[:300],
                'elapsed': round(time.time() - started, 2)}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--only', action='append', default=[])
    parser.add_argument('--jobs', type=int, default=4)
    args = parser.parse_args()
    OUT_DIR.mkdir(parents=True, exist_ok=True)
    names = sorted(path.name for path in OLD_DIR.glob('*.json'))
    if args.only:
        names = [name for name in names if any(token in name for token in args.only)]
    results = []
    with concurrent.futures.ThreadPoolExecutor(max_workers=max(1, args.jobs)) as pool:
        for result in pool.map(record_one, names):
            results.append(result)
            print(('OK  ' if result.get('ok') else 'FAIL'), result['file'],
                  result.get('error_kind', ''), result.get('error', ''), flush=True)
    manifest = {
        'generated_by': 'go/internal/provider/testdata/record_python_goldens.py',
        'vendor_baseline': 'vendor/JavSP current working tree',
        'count': len(results),
        'ok': sum(1 for item in results if item.get('ok')),
        'results': results,
    }
    (OUT_DIR.parent / 'golden_manifest.json').write_text(
        json.dumps(manifest, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    print(f"recorded {manifest['ok']}/{manifest['count']}")


if __name__ == '__main__':
    main()
