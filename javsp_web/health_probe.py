"""Run one real crawler probe in an isolated process.

Invoked by :mod:`javsp_web.source_health`.  The process uses the same crawler
``parse_data`` entry point as a scrape, but never scans or writes media files.
"""
from __future__ import annotations

import argparse
import json
import os
import sys
import time
from pathlib import Path


MARKER = 'JAVSP_HEALTH '
CID_SOURCES = frozenset({'fanza'})
SAMPLE_BY_SOURCE = {
    'fc2': 'FC2-718323',
    'fc2ppvdb': 'FC2-718323',
    'dl_getchu': 'GETCHU-12345',
    'gyutto': 'GYUTTO-12345',
    'fanza': 'ipx00120',
    'mgstage': 'ABF-001',
    'prestige': 'ABF-001',
}
DEFAULT_SAMPLE = 'IPX-001'


def _emit(payload: dict) -> None:
    print(MARKER + json.dumps(payload, ensure_ascii=False), flush=True)


def _ensure_vendor_path() -> Path:
    root = Path(__file__).resolve().parent.parent
    vendor = Path(os.environ.get('JAVSP_VENDOR_DIR', root / 'vendor' / 'JavSP'))
    if str(vendor) not in sys.path:
        sys.path.insert(0, str(vendor))
    return vendor


def _apply_source_choice(source: str) -> None:
    """Probe the same built-in/custom version that a task would load."""
    try:
        from javsp_web import storage
        from javsp_web.crawler_resolution import (decisions_from_settings,
                                                 ensure_same_name_decisions,
                                                 source_choice_map)
        from javsp_web.crawler_sources import built_in_paths, custom_paths
        from javsp_web.storage import VENDOR_DIR

        built_ins = built_in_paths(VENDOR_DIR / 'javsp' / 'web')
        custom = custom_paths(storage.CUSTOM_CRAWLERS_DIR)
        disabled = storage.get_disabled_built_in_crawlers()
        ensure_same_name_decisions(built_ins, custom, disabled, in_use={source})
        choices = source_choice_map([source], built_ins, custom, disabled,
                                    decisions=decisions_from_settings(), in_use={source})
        os.environ['JAVSP_WEB_SOURCE_CHOICES'] = json.dumps(choices, ensure_ascii=False, sort_keys=True)
    except Exception:  # noqa: BLE001 - probe keeps its legacy loader on resolution failure
        pass


def main() -> None:
    parser = argparse.ArgumentParser(add_help=False)
    parser.add_argument('-c', '--config')
    parser.add_argument('--source', required=True)
    parser.add_argument('--sample')
    parser.add_argument('--timeout', type=float, default=20.0)
    args, _ = parser.parse_known_args()
    source = str(args.source).strip()
    sample = (args.sample or SAMPLE_BY_SOURCE.get(source, DEFAULT_SAMPLE)).strip()
    _ensure_vendor_path()
    _apply_source_choice(source)

    started = time.perf_counter()
    status = 'other'
    reason = ''
    status_code = 0
    try:
        from javsp.config import Cfg

        Cfg()
        from javsp.crawler_sources import custom_directory, custom_paths, load_crawler
        from javsp.datatype import MovieInfo
        from javsp.web.health import classify_exception, sanitize_reason

        try:
            module = load_crawler(source, custom_paths(custom_directory()).get(source))
        except (ImportError, ModuleNotFoundError) as exc:
            status = 'source_defunct'
            reason = sanitize_reason(f'无法加载渠道模块: {type(exc).__name__}: {exc}')
        else:
            movie = MovieInfo(cid=sample) if source in CID_SOURCES else MovieInfo(sample)
            try:
                module.parse_data(movie)
                title = str(getattr(movie, 'title', '') or '').strip()
                if title and title.upper() != sample.upper():
                    status = 'ok'
                else:
                    status = 'invalid_response'
                    reason = '未解析出有效标题（可能是壳页/跳转页）'
            except BaseException as exc:  # noqa: BLE001 - report every crawler failure
                status = classify_exception(exc)
                reason = sanitize_reason(f'{type(exc).__name__}: {exc}')
                response = getattr(exc, 'response', None)
                code = getattr(response, 'status_code', 0)
                status_code = code if isinstance(code, int) else 0
    except BaseException as exc:  # noqa: BLE001 - config/import failure is still reported
        status = 'other'
        reason = f'{type(exc).__name__}: {exc}'
    _emit({
        'status': status,
        'reason': reason,
        'status_code': status_code,
        'source': source,
        'sample': sample,
        'elapsed_ms': int((time.perf_counter() - started) * 1000),
    })


if __name__ == '__main__':
    main()
