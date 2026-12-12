"""Measure the local image index against original, isolated synthetic media."""
import argparse
import io
import json
import os
from pathlib import Path
import random
import statistics
import sys
import tempfile
import time

from PIL import Image, ImageDraw


def peak_rss():
    if sys.platform == 'win32':
        import ctypes
        from ctypes import wintypes

        class Counters(ctypes.Structure):
            _fields_ = [('size', wintypes.DWORD), ('faults', wintypes.DWORD)] + [
                (name, ctypes.c_size_t) for name in ('peak', 'rss', 'paged_peak', 'paged',
                                                    'nonpaged_peak', 'nonpaged', 'pagefile', 'pagefile_peak')]

        counters = Counters()
        counters.size = ctypes.sizeof(counters)
        process = ctypes.WinDLL('kernel32').GetCurrentProcess
        process.restype = wintypes.HANDLE
        query = ctypes.WinDLL('psapi').GetProcessMemoryInfo
        query.argtypes = (wintypes.HANDLE, ctypes.POINTER(Counters), wintypes.DWORD)
        if not query(process(), ctypes.byref(counters), counters.size):
            raise ctypes.WinError()
        return counters.peak
    import resource
    return resource.getrusage(resource.RUSAGE_SELF).ru_maxrss * (1 if sys.platform == 'darwin' else 1024)


def generate(path, rng, size):
    def color():
        return tuple(rng.randrange(256) for _ in range(3))

    image = Image.new('RGB', size, color())
    draw = ImageDraw.Draw(image)
    for _ in range(28):
        x, y = rng.randrange(size[0]), rng.randrange(size[1])
        draw.ellipse((x, y, x + rng.randrange(6, 190), y + rng.randrange(6, 190)), fill=color())
    image.save(path, 'JPEG', quality=88)


def benchmark(root, count):
    from javsp_web.image_search import ImageIndex
    from javsp_web.task_store import catalog_discovery

    rng = random.Random(824)
    built = (root / '.built').is_file()
    for i in range(count):
        folder = root / f'film-{i:05}'
        gallery = folder / 'extrafanart'
        video = folder / 'film.mp4'
        if not built:
            gallery.mkdir(parents=True, exist_ok=True)
            video.write_bytes(f'synthetic video {i}'.encode() * 8192)
        catalog_discovery({'id': f'film-{i:05}', 'title': f'Film {i}', 'input_files': [str(video)]})
        if not built:
            generate(folder / 'poster.jpg', rng, (420, 600))
            generate(folder / 'fanart.jpg', rng, (640, 360))
            for j in range(2):
                generate(gallery / f'{j}.jpg', rng, (640, 360))
    if not built:
        (root / '.built').write_text(str(count), encoding='utf-8')
    upload = (root / 'film-00000' / 'poster.jpg').read_bytes()
    resized = io.BytesIO()
    with Image.open(io.BytesIO(upload)) as image:
        image.resize((252, 360)).save(resized, 'JPEG', quality=40)
    negative = io.BytesIO()
    Image.new('RGB', (420, 600), 'green').save(negative, 'JPEG')
    index = ImageIndex(root / 'data' / 'image-search.sqlite3')
    baseline_rss = peak_rss()
    start = time.perf_counter()
    index.scan()
    cold = time.perf_counter() - start
    start = time.perf_counter()
    index.scan()
    incremental = time.perf_counter() - start
    samples = []
    for i in range(45):
        image = (upload, resized.getvalue(), negative.getvalue())[i % 3]
        start = time.perf_counter()
        hits = index.search(image, 'image/jpeg')
        samples.append((time.perf_counter() - start) * 1000)
        assert (hits and hits[0]['film_id'] == 'film-00000') if i % 3 < 2 else hits == []
    result = {'films': count, 'images': index.status()['images'], 'cold_seconds': round(cold, 3),
              'unchanged_seconds': round(incremental, 3), 'peak_rss_bytes': peak_rss(), 'baseline_peak_rss_bytes': baseline_rss,
              'query_p50_ms': round(statistics.median(samples), 2), 'query_p95_ms': round(sorted(samples)[42], 2),
              'sqlite_bytes': index.path.stat().st_size}
    assert result['images'] == count * 4
    print(json.dumps(result, indent=2))


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--films', type=int, default=60)
    parser.add_argument('--root', type=Path, help='reuse one fixture directory between runs')
    args = parser.parse_args()
    if args.films < 1:
        parser.error('--films must be positive')
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
    if args.root:
        root = args.root
        root.mkdir(parents=True, exist_ok=True)
        os.environ['JAVSP_WEB_DATA_DIR'] = str(root / 'data')
        benchmark(root, args.films)
    else:
        with tempfile.TemporaryDirectory(prefix='javsp-image-search-') as folder:
            root = Path(folder)
            os.environ['JAVSP_WEB_DATA_DIR'] = str(root / 'data')
            benchmark(root, args.films)
