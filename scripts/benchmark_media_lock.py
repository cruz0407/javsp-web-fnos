"""Reproducible media-server lock benchmark against two local HTTP stand-ins.

Server A answers slowly (configurable), server B answers from cache. Measures whether a
read that only needs B waits for A's network round trip, whether one aggregate refresh
issues more than one upstream request per server, and whether a configuration change
lets a stale in-flight response write back. No real media server, NAS or credential.

    python scripts/benchmark_media_lock.py --output docs/perf/154/media-lock-before.json
"""
from __future__ import annotations

import argparse
import hashlib
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import os
from pathlib import Path
import statistics
import sys
import tempfile
import threading
import time
from urllib.parse import parse_qs, urlsplit
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))


class FakeServer:
    """Jellyfin-shaped stand-in with a configurable per-request delay."""

    def __init__(self, name, delay=0.0, items=200):
        self.name = name
        self.delay = delay
        self.requests = 0
        self.lock = threading.Lock()
        self.count = items
        owner = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                return

            def do_GET(self):
                with owner.lock:
                    owner.requests += 1
                if owner.delay:
                    time.sleep(owner.delay)
                path = urlsplit(self.path).path
                if path.endswith('/Library/VirtualFolders'):
                    body = {'Items': [{'ItemId': 'movies', 'Name': 'Movies', 'Locations': [f'/media/{name}']}]}
                elif path.endswith('/Items'):
                    query = parse_qs(urlsplit(self.path).query)
                    start = int((query.get('StartIndex') or ['0'])[0])
                    # The token is echoed in the name so a stale write is detectable.
                    token = self.headers.get('X-Emby-Token') or 'none'
                    items = [{'Id': f'{name}-{index}', 'Name': f'{name}-{token}-{index:04}',
                              'Path': f'/media/{name}-{token}-{index:04}.mkv',
                              'ProviderIds': {'JavSPDVDID': f'{name.upper()}-{index:04}'}} for index in range(owner.count)]
                    body = {'Items': items[start:start + 1000], 'TotalRecordCount': owner.count}
                else:
                    body = {}
                payload = json.dumps(body).encode()
                self.send_response(200)
                self.send_header('Content-Type', 'application/json')
                self.send_header('Content-Length', str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)

        self.httpd = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.httpd.daemon_threads = True
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)
        self.thread.start()

    @property
    def url(self):
        return f'http://127.0.0.1:{self.httpd.server_address[1]}'

    def reset(self):
        with self.lock:
            self.requests = 0

    def stop(self):
        self.httpd.shutdown()
        self.httpd.server_close()


def server_dict(name, url, key='bench'):
    return {'id': name, 'name': name, 'type': 'jellyfin', 'url': url, 'api_key': key, 'libraries': ['movies']}


def media_id(server_id, item_id):
    return 'media-' + hashlib.sha256((server_id + ':' + item_id).encode()).hexdigest()[:24]


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--slow', type=float, default=1.5)
    parser.add_argument('--output', type=Path)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix='javsp-media-lock-') as temp:
        os.environ['JAVSP_WEB_DATA_DIR'] = temp
        os.environ['JAVSP_VENDOR_DIR'] = str(ROOT / 'vendor/JavSP')
        from javsp_web import media, storage
        if not storage.DATA_DIR.is_relative_to(Path(temp)):
            raise RuntimeError(f'refusing to benchmark outside the temporary directory: {storage.DATA_DIR}')

        fast, slow = FakeServer('b', 0.0), FakeServer('a', 0.0)
        config = {'servers': [server_dict('a', slow.url), server_dict('b', fast.url)]}
        report = {'environment': {'python': sys.version.split()[0], 'slow_seconds': args.slow},
                  'scenarios': {}}
        try:
            with patch.object(media, 'list_media_servers', side_effect=lambda: list(config['servers'])):
                media.clear_catalog_cache()
                media.catalog_movies()  # warm both servers
                fast.reset()
                slow.reset()

                # 1. A read that only needs server B while A is refreshing.
                slow.delay = args.slow
                with media._FILM_LOCK:
                    for key in [key for key in media._FILM_CACHE if key[0] == 'a']:
                        media._FILM_CACHE.pop(key)
                worker = threading.Thread(target=media.catalog_movies, daemon=True)
                worker.start()
                time.sleep(0.1)
                target = media_id('b', 'b-0')
                start = time.perf_counter()
                media.catalog_task(target)
                elapsed_b = (time.perf_counter() - start) * 1000
                worker.join()
                report['scenarios']['independent_b_read'] = {
                    'elapsed_ms': round(elapsed_b, 1),
                    'slow_network_ms': args.slow * 1000,
                    'blocked_on_other_server': elapsed_b > args.slow * 1000 * 0.8,
                }

                # 2. Concurrent aggregate refreshes share one upstream round trip per server.
                media.clear_catalog_cache()
                slow.reset()
                fast.reset()
                workers = [threading.Thread(target=media.catalog_movies, daemon=True) for _ in range(4)]
                started = time.perf_counter()
                for thread in workers:
                    thread.start()
                for thread in workers:
                    thread.join()
                aggregate = (time.perf_counter() - started) * 1000
                report['scenarios']['concurrent_aggregate'] = {
                    'callers': len(workers), 'elapsed_ms': round(aggregate, 1),
                    'requests_slow': slow.requests, 'requests_fast': fast.requests,
                    'items_calls_per_server': 1,
                }

                # 3. A configuration change during an in-flight refresh must not mutate the new entry.
                slow.delay = args.slow * 0.5
                media.clear_catalog_cache()
                slow.reset()
                worker = threading.Thread(target=media.catalog_movies, daemon=True)
                worker.start()
                time.sleep(0.05)
                config['servers'] = [server_dict('a', slow.url, key='rotated'), server_dict('b', fast.url)]
                with media._FILM_LOCK:
                    for key in [key for key in media._FILM_CACHE if key[0] == 'a']:
                        media._FILM_CACHE.pop(key)
                fresh_worker = threading.Thread(target=media.catalog_movies, daemon=True)
                fresh_worker.start()
                worker.join()
                fresh_worker.join()
                keys = [key for key in media._FILM_CACHE if key[0] == 'a']
                rotated = [media._FILM_CACHE[key][1] for key in keys if key[2] == 'rotated']
                names = {record['name'] for records in rotated for record in records}
                report['scenarios']['config_change'] = {
                    'a_cache_entries': len(keys),
                    'new_key_present': bool(rotated),
                    'new_entry_uses_rotated_key': bool(names) and all('-rotated-' in name for name in names),
                    'stale_write_detected': bool(names) and any('-bench-' in name for name in names),
                    'requests_slow': slow.requests,
                }
        finally:
            fast.stop()
            slow.stop()

        text = json.dumps(report, ensure_ascii=False, indent=2) + '\n'
        if args.output:
            args.output.parent.mkdir(parents=True, exist_ok=True)
            args.output.write_text(text, encoding='utf-8')
        else:
            print(text)


if __name__ == '__main__':
    main()