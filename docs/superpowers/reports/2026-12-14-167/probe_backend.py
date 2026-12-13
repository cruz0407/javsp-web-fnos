"""#167 integration probe against a real backend.

Start the merged tree first, e.g.

    JAVSP_WEB_DATA_DIR=C:/tmp/167data python -m uvicorn javsp_web.server:app \
        --host 127.0.0.1 --port 8791

then run

    python docs/superpowers/reports/2026-12-14-167/probe_backend.py http://127.0.0.1:8791
"""
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import sys
import time

import requests

BASE = (sys.argv[1] if len(sys.argv) > 1 else 'http://127.0.0.1:8791').rstrip('/')
MONTHLY = 'javranking_dmm_monthly'


def session():
    handle = requests.Session()
    reply = handle.post(f'{BASE}/api/auth/login',
                        json={'username': 'admin', 'password': 'admin'}, timeout=60)
    reply.raise_for_status()
    return handle


def board(handle, period, refresh=False, timeout=900):
    started = time.time()
    reply = handle.get(f'{BASE}/api/discovery/rankings',
                       params={'source': MONTHLY, 'period': period, 'refresh': str(refresh).lower()},
                       timeout=timeout)
    elapsed = round(time.time() - started, 2)
    try:
        data = reply.json()
    except ValueError:
        data = {}
    return {
        'period': period,
        'status': reply.status_code,
        'seconds': elapsed,
        'detail': data.get('detail'),
        'items': len(data.get('items') or []),
        'is_complete': data.get('is_complete'),
        'stale': data.get('stale'),
        'fetched_at': data.get('fetched_at'),
        'source_url': data.get('source_url'),
        'first_codes': [item['code'] for item in (data.get('items') or [])[:5]],
        'missing_ranks': sorted(set(range(1, max((item['rank'] for item in data.get('items') or []), default=0) + 1))
                                - {item['rank'] for item in data.get('items') or []})[:12],
    }


def main():
    handle = session()
    evidence = {'base': BASE}
    sources = handle.get(f'{BASE}/api/discovery/sources', timeout=300).json()['sources']
    evidence['sources'] = [{'id': item['id'], 'periods': len(item['periods']),
                            'first': item['periods'][:5], 'default': item.get('default_period')}
                           for item in sources]
    evidence['monthly'] = next(item for item in evidence['sources'] if item['id'] == MONTHLY)

    evidence['boards'] = [board(handle, period) for period in ('2026-11', '2026-10', '2025-12')]
    evidence['rejected'] = [board(handle, period) for period in
                            ('2026-09', '2026-12', '2026-13', '2026-1', '2026/10', '1999-12', '')]

    cached = board(handle, '2026-10')
    again = board(handle, '2026-10')
    refreshed = board(handle, '2026-10', True)
    evidence['cache'] = {
        'cached_seconds': [cached['seconds'], again['seconds']],
        'repeat_same_fetched_at': cached['fetched_at'] == again['fetched_at'],
        'refresh_seconds': refreshed['seconds'],
        'refresh_changed_fetched_at': refreshed['fetched_at'] != again['fetched_at'],
        'refresh_items': refreshed['items'],
    }

    def cold(period):
        return board(session(), period)

    with ThreadPoolExecutor(6) as pool:
        same = list(pool.map(cold, ['2025-08'] * 6))
    with ThreadPoolExecutor(6) as pool:
        split = list(pool.map(cold, ['2025-07', '2025-06'] * 3))
    evidence['concurrency'] = {
        'same_month': {'period': '2025-08',
                       'statuses': [item['status'] for item in same],
                       'distinct_fetched_at': len({item['fetched_at'] for item in same}),
                       'counts': sorted({item['items'] for item in same})},
        'two_months': {period: {'distinct_fetched_at': len({item['fetched_at'] for item in split if item['period'] == period}),
                                'counts': sorted({item['items'] for item in split if item['period'] == period})}
                       for period in ('2025-07', '2025-06')},
    }

    old = {}
    for source in ('javranking_weekly_hot', 'javranking_javlibrary', 'javranking_dmm_weekly'):
        started = time.time()
        reply = handle.get(f'{BASE}/api/discovery/rankings',
                           params={'source': source, 'period': 'all'}, timeout=900)
        data = reply.json()
        old[source] = {'status': reply.status_code, 'seconds': round(time.time() - started, 2),
                       'items': len(data.get('items') or []), 'detail': data.get('detail'),
                       'source_url': data.get('source_url')}
    evidence['old_sources'] = old
    evidence['cache']['keys_after_run'] = [key for key in json.load(open(evidence_cache(handle), encoding='utf-8'))
                                           if key.startswith('javranking')]

    created = handle.post(f'{BASE}/api/subscriptions', json={'kind': 'film', 'value': 'SNOS-461'}, timeout=120)
    evidence['subscription'] = {
        'create_status': created.status_code,
        'list': handle.get(f'{BASE}/api/subscriptions', timeout=120).json(),
        'after_month_switch': handle.get(f'{BASE}/api/subscriptions', timeout=120).json(),
    }
    print(json.dumps(evidence, ensure_ascii=False, indent=2))


def evidence_cache(handle):
    # The server keeps the cache under JAVSP_WEB_DATA_DIR; probes run on the same host.
    return str(Path(os.environ.get('JAVSP_WEB_DATA_DIR', 'C:/tmp/167data')) / 'rankings-cache.json')


if __name__ == '__main__':
    main()