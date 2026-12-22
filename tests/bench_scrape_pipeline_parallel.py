#!/usr/bin/env python3
"""Deterministic 5-film scrape critical-path measurement fixture.

Runs the real `RunNormalMode` orchestration from `vendor/JavSP/javsp/__main__.py`
(AST-extracted like tests/test_core_pipeline.py) with injected, fixed latencies
for every stage that touches the network, CPU or disk in production:

  crawler sources (parallel threads, matching parallel_crawler),
  subtitle sync (existing ThreadPoolExecutor), translation (engine chain),
  cover download, poster crop/process, stills download + duplicate feature
  processing, NFO write and file organization.

No network, no NAS, no real media, no credentials: every download is served
from a generated local image with the real javsp.web.base.download() atomic /
transaction path.  All stages record start/end timestamps so the fixture can
report per-stage wall time, per-film completion time, batch total and the peak
concurrency of every resource pool.

Usage:
  python tests/bench_scrape_pipeline_parallel.py --label baseline
  python tests/bench_scrape_pipeline_parallel.py --json out.json --label candidate
"""
import argparse
import ast
import json
import logging
import os
import sys
import tempfile
import threading
import time
from pathlib import Path
from types import SimpleNamespace as NS
from unittest.mock import Mock, patch

from PIL import Image

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp.datatype import Movie, MovieInfo  # noqa: E402
from javsp.nfo import write_nfo  # noqa: E402
from javsp.web.base import download as download_image  # noqa: E402

CRAWL_SOURCE_DELAYS = (0.30, 0.28, 0.22, 0.20, 0.18, 0.15)

DEFAULTS = NS(
    films=5,
    stills=6,
    crawl=CRAWL_SOURCE_DELAYS,
    summary=0.01,
    translate=0.20,
    subtitle=0.15,
    cover=0.15,
    poster=0.10,
    still=0.08,
    still_interval=0.05,
    nfo=0.02,
    organize=0.02,
    move=False,
    copy=False,
    broken_still=None,
)


class Timeline:
    """Thread-safe stage interval recorder."""

    def __init__(self):
        self.events = []
        self.lock = threading.Lock()

    def add(self, film, stage, category, start, end):
        with self.lock:
            self.events.append({
                'film': film, 'stage': stage, 'category': category,
                'start': start, 'end': end,
            })

    def peak(self, category=None, film=None):
        events = [e for e in self.events
                  if (category is None or e['category'] == category)
                  and (film is None or e['film'] == film)]
        points = []
        for event in events:
            points.append((event['start'], 1))
            points.append((event['end'], -1))
        # starts before ends at the same instant, then count
        points.sort(key=lambda p: (p[0], -p[1]))
        current = best = 0
        for _, delta in points:
            current += delta
            best = max(best, current)
        return best

    def wall(self, category=None, film=None):
        events = [e for e in self.events
                  if (category is None or e['category'] == category)
                  and (film is None or e['film'] == film)]
        if not events:
            return 0.0
        return max(e['end'] for e in events) - min(e['start'] for e in events)

    def busy(self, stage=None, category=None):
        events = [e for e in self.events
                  if (stage is None or e['stage'] == stage)
                  and (category is None or e['category'] == category)]
        return sum(e['end'] - e['start'] for e in events)


class Harness:
    label = 'bench'

    def __init__(self, cfg):
        self.cfg = cfg
        self.timeline = Timeline()
        self._lock = threading.Lock()
        self._counter = 0
        self.root = Path(tempfile.mkdtemp(prefix='bench-scrape-'))
        self.current_film = threading.local()

    # ---- helpers -------------------------------------------------------
    def film_of(self):
        return getattr(self.current_film, 'name', 'unknown')

    def record(self, stage, category, start, end, film=None):
        self.timeline.add(film or self.film_of(), stage, category, start, end)

    def sleep(self, seconds):
        if seconds > 0:
            time.sleep(seconds)

    def uid(self):
        with self._lock:
            self._counter += 1
            return self._counter

    def asset(self, color):
        path = self.root / f'asset-{self.uid()}.png'
        Image.new('RGB', (32, 32), color).save(path)
        return path

    def config(self):
        cfg = self.cfg
        network = NS(proxy_server=None, timeout=NS(total_seconds=lambda: 10), retry=1,
                     flaresolverr_enabled=False, flaresolverr_timeout=60)
        crawler = NS(selection={'normal': [f'src{i}' for i in range(len(cfg.crawl))]},
                     ai_enabled=False, ai_fallback_only=True,
                     required_keys=['cover', 'title'],
                     sleep_after_scraping=NS(total_seconds=lambda: 0))
        summarizer = NS(
            existing_file_policy='never',
            move_files=cfg.move,
            cover=NS(highres=True, sakura_fallback=False),
            extra_fanarts=NS(enabled=True, scrap_interval=NS(total_seconds=lambda: cfg.still_interval)),
            path=NS(hard_link=False),
            download_subtitles=True,
            nfo=NS(custom_genres_fields=[], custom_tags_fields=[]),
        )
        translator = NS(engine='google', ai_enabled=False, translation_engines=['google', 'mymemory'])
        copywriting = NS(fetch=cfg.copy, copy_crawlers=['dmm', 'jav321'])
        return NS(network=network, crawler=crawler, summarizer=summarizer,
                  translator=translator, copywriting=copywriting)

    def make_movie(self, index):
        name = f'SYN-{index:03d}'
        film_dir = self.root / f'film-{index}'
        film_dir.mkdir(parents=True, exist_ok=True)
        incoming = film_dir / 'incoming'
        incoming.mkdir(exist_ok=True)
        source = incoming / f'{name}.mp4'
        source.write_bytes(b'video')
        movie = Movie(name)
        movie.files = [str(source)]
        movie.basename = name
        movie.save_dir = str(incoming)
        for field, fname in [('nfo_file', 'movie.nfo'), ('fanart_file', 'fanart.jpg'),
                             ('poster_file', 'poster.jpg')]:
            setattr(movie, field, str(incoming / fname))
        info = MovieInfo(name)
        info.title = f'Title {name}'
        info.nfo_title = f'Title {name}'
        info.covers = [f'https://img.test/{name}-cover.jpg']
        info.big_covers = [f'https://img.test/{name}-big-cover.jpg']
        info.preview_pics = [f'https://img.test/{name}-still-{i}.jpg' for i in range(self.cfg.stills)]
        info.get_info_dic = lambda: {'title': info.title}
        movie.info = info
        return movie, source, incoming, info

    def stubs(self, namespace, movies):
        cfg = self.cfg
        harness = self

        def parallel_crawler(movie, tqdm_bar=None):
            film = movie.dvdid
            threads = []
            film_start = time.perf_counter()
            harness.current_film.name = film

            def source(worker, delay):
                t0 = time.perf_counter()
                harness.sleep(delay)
                harness.record('crawl-source', 'crawl', t0, time.perf_counter(), film=film)

            for worker, delay in enumerate(cfg.crawl):
                th = threading.Thread(target=source, args=(worker, delay), daemon=True)
                th.start()
                threads.append(th)
            for th in threads:
                th.join()
            harness.record('crawl', 'crawl', film_start, time.perf_counter(), film=film)
            return {'stub': movie.info}

        def info_summary(movie, all_info, artwork=None):
            start = time.perf_counter()
            harness.sleep(cfg.summary)
            harness.record('summary', 'cpu', start, time.perf_counter())
            return True

        def translate(info):
            start = time.perf_counter()
            harness.sleep(cfg.translate)
            info.nfo_title = 'T:' + info.nfo_title
            harness.record('translate', 'network', start, time.perf_counter())
            return True

        def download(url, output_path, desc=None, *, transaction=None, accept=None):
            film = harness.film_of()
            start = time.perf_counter()
            if 'cover' in url:
                harness.sleep(cfg.cover)
            else:
                harness.sleep(cfg.still)
            if cfg.broken_still and url.endswith(f'still-{cfg.broken_still}.jpg'):
                harness.record('still-download', 'image-download', start, time.perf_counter(), film=film)
                raise OSError('still unavailable')
            asset = harness.asset(((harness.uid() * 47) % 255, (harness.uid() * 89) % 255, 30))
            download_image(str(asset), output_path, transaction=transaction, accept=accept)
            harness.record('cover-download' if 'cover' in url else 'still-download',
                           'image-download', start, time.perf_counter(), film=film)
            return {'total': 1}

        def download_cover(covers, target, big_covers=(), dvdid=None, *, transaction, fallback=()):
            url = covers[0]
            start = time.perf_counter()
            harness.sleep(cfg.cover)
            asset = harness.asset((200, 30, 30) if (harness.uid() % 2) else (30, 200, 30))
            download_image(str(asset), target, transaction=transaction)
            harness.record('cover-download', 'image-download', start, time.perf_counter())
            return url, target

        def process_poster(movie, output=None):
            start = time.perf_counter()
            harness.sleep(cfg.poster)
            if output is None:
                raise OSError('poster output required')
            with Image.open(movie.fanart_file) as image:
                image.save(output, format='JPEG')
            harness.record('poster', 'image-cpu', start, time.perf_counter())

        def writer(info, path):
            start = time.perf_counter()
            harness.sleep(cfg.nfo)
            harness.record('nfo', 'cpu', start, time.perf_counter())
            return write_nfo(info, path)

        def generate_names(movie):
            start = time.perf_counter()
            harness.sleep(cfg.summary)
            harness.record('names', 'cpu', start, time.perf_counter())

        namespace.update(
            os=os,
            Cfg=lambda: harness.config(),
            logger=logging.getLogger('bench-scrape'),
            tqdm=lambda *a, **kw: a[0] if a else Mock(),
            progress_enabled=lambda: True,
            progress_event=lambda stage, **values: None,
            fallback_media_type_id=lambda: 'normal',
            parallel_crawler=parallel_crawler,
            info_summary=info_summary,
            generate_names=generate_names,
            download_cover=download_cover,
            process_poster=process_poster,
            write_nfo=writer,
            translate_movie_info=translate,
            download=download,
            get_fmt_size=str,
            get_pic_size=lambda path: (32, 32),
            time=NS(sleep=harness.sleep, strftime=lambda *_: '', gmtime=lambda _: None,
                    perf_counter=time.perf_counter, monotonic=time.monotonic),
        )

    # ---- runner --------------------------------------------------------
    def run(self):
        cfg = self.cfg
        namespace = {}
        self.stubs(namespace, None)
        tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        node = next(n for n in tree.body if isinstance(n, ast.FunctionDef) and n.name == 'RunNormalMode')
        exec(compile(ast.Module(body=[node], type_ignores=[]), 'RunNormalMode', 'exec'), namespace)

        movies = []
        for index in range(1, cfg.films + 1):
            movie, source, incoming, info = self.make_movie(index)
            movies.append(movie)

        def sync_subtitles(movies, *, staging=None, diagnostics=False):
            start = time.perf_counter()
            self.sleep(cfg.subtitle)
            self.record('subtitle', 'network', start, time.perf_counter(),
                        film=self.film_of())
            return []

        def publish_subtitles(staging, files):
            return None

        film_times = []
        started = time.perf_counter()
        with patch.dict(os.environ, {'JAVSP_WEB_DATA_DIR': str(self.root)}), \
             patch('javsp_web.subtitles.sync_subtitles', side_effect=sync_subtitles), \
             patch('javsp_web.subtitles.publish_subtitles', side_effect=publish_subtitles), \
             patch('javsp.nfo.Cfg', return_value=self.config()):
            original_run = namespace['RunNormalMode']

            def timed(movie_files):
                for movie in movie_files:
                    self.current_film.name = movie.dvdid
                    t0 = time.perf_counter()
                    original_run([movie])
                    t1 = time.perf_counter()
                    film_times.append({'film': movie.dvdid, 'start': t0, 'end': t1, 'duration': t1 - t0})

            run_normal_mode = timed
            run_normal_mode(movies)
        total = time.perf_counter() - started

        stages = {}
        for event in self.timeline.events:
            stages.setdefault(event['stage'], {'count': 0, 'busy': 0.0, 'wall': 0.0})
        for stage in stages:
            events = [e for e in self.timeline.events if e['stage'] == stage]
            stages[stage]['count'] = len(events)
            stages[stage]['busy'] = sum(e['end'] - e['start'] for e in events)
            stages[stage]['wall'] = max(e['end'] for e in events) - min(e['start'] for e in events)

        categories = ['crawl', 'image-download', 'image-cpu', 'network']
        peaks = {cat: self.timeline.peak(cat) for cat in categories}

        return {
            'label': self.label,
            'config': {k: (list(v) if isinstance(v, tuple) else v) for k, v in vars(self.cfg).items()},
            'batch_total': total,
            'films': film_times,
            'stages': stages,
            'peaks': peaks,
            'events': len(self.timeline.events),
        }


def print_report(result):
    print(f"== {result['label']} ==")
    print(f"films={result['config']['films']} batch_total={result['batch_total']:.3f}s")
    print('per-film completion: ' + ', '.join(
        f"{f['film']}={f['duration']:.3f}s" for f in result['films']))
    print('stages (count / wall / busy):')
    for stage, data in sorted(result['stages'].items()):
        print(f"  {stage:<15} n={data['count']:<3} wall={data['wall']:.3f}s busy={data['busy']:.3f}s")
    print('peak concurrency: ' + ', '.join(f'{k}={v}' for k, v in result['peaks'].items()))


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--label', default='baseline')
    parser.add_argument('--json', default='')
    parser.add_argument('--films', type=int, default=DEFAULTS.films)
    parser.add_argument('--stills', type=int, default=DEFAULTS.stills)
    parser.add_argument('--still-interval', type=float, default=DEFAULTS.still_interval)
    parser.add_argument('--still', type=float, default=DEFAULTS.still)
    parser.add_argument('--cover', type=float, default=DEFAULTS.cover)
    parser.add_argument('--poster', type=float, default=DEFAULTS.poster)
    parser.add_argument('--translate', type=float, default=DEFAULTS.translate)
    parser.add_argument('--crawl', type=float, default=None,
                        help='per-source crawl delay (default: fixed source list)')
    parser.add_argument('--nfo', type=float, default=DEFAULTS.nfo)
    parser.add_argument('--broken-still', type=int, default=None)
    parser.add_argument('--move', action='store_true')
    args = parser.parse_args()

    cfg = NS(**vars(DEFAULTS))
    for key in ('films', 'stills', 'still_interval', 'still', 'cover', 'poster', 'translate', 'nfo'):
        setattr(cfg, key, getattr(args, key))
    if args.crawl is not None:
        cfg.crawl = tuple(args.crawl for _ in CRAWL_SOURCE_DELAYS)
    cfg.broken_still = args.broken_still
    cfg.move = args.move

    harness = Harness(cfg)
    harness.label = args.label
    result = harness.run()

    print_report(result)
    if args.json:
        Path(args.json).write_text(json.dumps(result, indent=2, ensure_ascii=False), encoding='utf-8')


if __name__ == '__main__':
    main()
