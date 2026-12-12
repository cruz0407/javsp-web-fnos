"""Reproducible derivative (thumbnail/lightbox) benchmark: cold grid, warm hits, full cache.

Writes real JPEGs, clears the derivative cache, then measures image_response for a stills
grid with 1 and 5 concurrent clients, plus a single new derivative while the on-disk cache
is at its size limit. No browser, no network.

    python scripts/benchmark_thumbnails.py --output docs/perf/154/thumbnails-before.json
"""
from __future__ import annotations

import argparse
import os
from pathlib import Path
import statistics
import sys
import tempfile
import threading
import time
import json

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))


class Request:
    def __init__(self):
        self.headers = {}


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--images', type=int, default=20)
    parser.add_argument('--limit-files', type=int, default=4000)
    parser.add_argument('--output', type=Path)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix='javsp-thumbs-bench-') as temp:
        folder = Path(temp)
        os.environ['JAVSP_WEB_DATA_DIR'] = str(folder / 'data')
        from javsp_web import artwork, storage
        from PIL import Image
        if not storage.DATA_DIR.is_relative_to(folder):
            raise RuntimeError(f'refusing to benchmark outside the temporary directory: {storage.DATA_DIR}')
        sources = []
        for index in range(args.images):
            path = folder / f'still-{index:03}.jpg'
            Image.new('RGB', (1280, 720), (index * 7 % 255, 90, 140)).save(path, 'JPEG', quality=88)
            sources.append(path)

        def reset_cache():
            cache = storage.DATA_DIR / 'thumbnails'
            if cache.is_dir():
                for item in cache.iterdir():
                    item.unlink(missing_ok=True)

        def timed(call):
            start = time.perf_counter()
            response = call()
            return (time.perf_counter() - start) * 1000, len(getattr(response, 'body', b'') or b'')

        report = {'environment': {'python': sys.version.split()[0], 'images': args.images,
                                  'width': 480, 'derivative_cache_limit': artwork._CACHE_MAX_FILES},
                  'scenarios': {}}
        reset_cache()
        grid = [timed(lambda path=path: artwork.image_response(path, Request(), width=480)) for path in sources]
        report['scenarios']['cold_sequential_grid'] = {
            'requests': len(grid), 'total_ms': round(sum(item[0] for item in grid), 1),
            'median_ms': round(statistics.median(item[0] for item in grid), 2),
            'p95_ms': round(sorted(item[0] for item in grid)[max(0, int(0.95 * len(grid)) - 1)], 2),
            'bytes': sum(item[1] for item in grid),
        }
        warm = [timed(lambda path=path: artwork.image_response(path, Request(), width=480)) for path in sources]
        report['scenarios']['warm_sequential_grid'] = {
            'requests': len(warm), 'total_ms': round(sum(item[0] for item in warm), 1),
            'median_ms': round(statistics.median(item[0] for item in warm), 2),
        }
        reset_cache()
        results = []
        lock = threading.Lock()

        def worker(items):
            for path in items:
                elapsed, _ = timed(lambda path=path: artwork.image_response(path, Request(), width=480))
                with lock:
                    results.append(elapsed)

        threads = [threading.Thread(target=worker, args=(sources[index::5],)) for index in range(5)]
        started = time.perf_counter()
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join()
        total = (time.perf_counter() - started) * 1000
        results.sort()
        report['scenarios']['cold_5_clients'] = {
            'requests': len(results), 'wall_ms': round(total, 1),
            'median_ms': round(statistics.median(results), 2),
            'p95_ms': round(results[max(0, int(0.95 * len(results)) - 1)], 2),
        }
        # On-disk cache at the limit: one more derivative must not rescan everything.
        cache = storage.DATA_DIR / 'thumbnails'
        cache.mkdir(parents=True, exist_ok=True)
        for index in range(args.limit_files):
            (cache / f'filler-{index:05}.jpg').write_bytes(b'x' * 512)
        reset_cache_key = folder / 'cold-final.jpg'
        Image.new('RGB', (1280, 720), (10, 20, 30)).save(reset_cache_key, 'JPEG', quality=88)
        elapsed, _ = timed(lambda: artwork.image_response(reset_cache_key, Request(), width=480))
        report['scenarios']['new_derivative_with_full_cache'] = {
            'requests': 1, 'ms': round(elapsed, 1), 'filler_files': args.limit_files,
        }
        text = json.dumps(report, ensure_ascii=False, indent=2) + '\n'
        if args.output:
            args.output.parent.mkdir(parents=True, exist_ok=True)
            args.output.write_text(text, encoding='utf-8')
        else:
            print(text)


if __name__ == '__main__':
    main()