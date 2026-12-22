"""Regression tests for the bounded intra-film scrape parallelism.

Covers the 2026-12 single-film scrape stage optimisation:
  * still downloads run in a bounded pool (env JAVSP_STILL_DOWNLOAD_WORKERS,
    default 2, clamp 1..4) and keep the configured scrap_interval between
    request starts,
  * the duplicate verdict and publish order stay deterministic (candidate
    index order) even when downloads finish out of order,
  * cover download / poster processing overlap with the still gallery,
  * failures stay per-still, existing files are skipped and a failed cover or
    poster rolls the whole transaction back without leaving partials.
"""
import ast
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


class Meter:
    """Records stage intervals and in-flight download concurrency."""

    def __init__(self):
        self.events = []
        self.lock = threading.Lock()
        self.active = {}
        self.peak = {}

    def enter(self, kind):
        with self.lock:
            self.active[kind] = self.active.get(kind, 0) + 1
            self.peak[kind] = max(self.peak.get(kind, 0), self.active[kind])

    def leave(self, kind):
        with self.lock:
            self.active[kind] -= 1

    def record(self, stage, start, end, **extra):
        with self.lock:
            self.events.append({'stage': stage, 'start': start, 'end': end, **extra})

    def overlaps(self, first, second):
        firsts = [e for e in self.events if e['stage'] == first]
        seconds = [e for e in self.events if e['stage'] == second]
        return any(a['start'] < b['end'] and b['start'] < a['end'] for a in firsts for b in seconds)


def run_pipeline(root,
                 stills=4,
                 still_delay=0.0,
                 cover_delay=0.0,
                 poster_delay=0.0,
                 interval=0.0,
                 workers=None,
                 broken=None,
                 duplicate_of=None,
                 still_colors=None,
                 cover_fail=False,
                 poster_fail=False,
                 fail_after_stills=False,
                 move=False,
                 existing=()):
    """Run the real RunNormalMode over one synthetic film with latency stubs."""
    root = Path(root)
    incoming = root / 'incoming'
    incoming.mkdir(parents=True, exist_ok=True)
    source = incoming / 'TEST-001.mp4'
    source.write_bytes(b'video')
    output = root / 'output' if move else incoming
    output.mkdir(exist_ok=True)
    gallery = output / 'extrafanart'
    gallery.mkdir(exist_ok=True)
    for index in existing:
        Image.new('RGB', (32, 48), (10 + index, 120, 40)).save(gallery / f'{index}.png')
    movie = Movie('TEST-001')
    movie.files = [str(source)]
    movie.basename = 'TEST-001'
    movie.save_dir = str(output)
    for field, name in [('nfo_file', 'movie.nfo'), ('fanart_file', 'fanart.jpg'), ('poster_file', 'poster.jpg')]:
        setattr(movie, field, str(output / name))
    info = MovieInfo('TEST-001')
    info.title = 'New title'
    info.nfo_title = 'New title'
    info.covers = ['https://example.test/cover']
    info.big_covers = []
    info.preview_pics = [f'https://example.test/still-{index}.jpg' for index in range(stills)]
    info.get_info_dic = lambda: {'title': info.title}
    movie.info = info

    meter = Meter()
    colors = still_colors or {}

    def color_for(url):
        if url in colors:
            return colors[url]
        digest = abs(hash(url))
        return (digest % 200 + 20, (digest // 200) % 200 + 20, (digest // 40000) % 200 + 20)

    def config():
        return NS(
            network=NS(proxy_server=None, timeout=NS(total_seconds=lambda: 10), retry=1),
            crawler=NS(selection={'normal': []}, ai_enabled=False, ai_fallback_only=True,
                       required_keys=['cover', 'title'], sleep_after_scraping=NS(total_seconds=lambda: 0)),
            summarizer=NS(existing_file_policy='never', move_files=move,
                          cover=NS(highres=False, sakura_fallback=False),
                          extra_fanarts=NS(enabled=True, scrap_interval=NS(total_seconds=lambda: interval)),
                          path=NS(hard_link=False), download_subtitles=False,
                          nfo=NS(custom_genres_fields=[], custom_tags_fields=[])),
            translator=NS(engine=None, ai_enabled=False, translation_engines=[]),
            copywriting=NS(fetch=False, copy_crawlers=[]),
        )

    assets = root / 'assets'
    assets.mkdir(exist_ok=True)
    start_times = []
    start_lock = threading.Lock()

    def asset_for(url):
        path = assets / ('asset-' + str(abs(hash(url))) + '.png')
        if not path.is_file():
            Image.new('RGB', (32, 48), color_for(url)).save(path)
        return path

    def download(url, destination, desc=None, *, transaction=None, accept=None):
        with start_lock:
            start_times.append(time.perf_counter())
        meter.enter('download')
        start = time.perf_counter()
        delay = still_delay
        if duplicate_of and url in duplicate_of:
            delay = duplicate_of[url][1]
        time.sleep(delay)
        meter.record('still', start, time.perf_counter(), url=url)
        meter.leave('download')
        if url == broken or (broken is not None and url.endswith(f'still-{broken}.jpg')):
            raise OSError('still unavailable')
        return download_image(str(asset_for(url)), destination, **({'transaction': transaction} if transaction else {}))

    def download_cover(covers, target, big_covers=(), dvdid=None, *, transaction, fallback=()):
        meter.enter('cover')
        start = time.perf_counter()
        time.sleep(cover_delay)
        if cover_fail:
            meter.record('cover', start, time.perf_counter())
            meter.leave('cover')
            raise OSError('cover unavailable')
        asset = assets / 'cover.png'
        Image.new('RGB', (32, 48), (200, 30, 30)).save(asset)
        download_image(str(asset), target, transaction=transaction)
        meter.record('cover', start, time.perf_counter())
        meter.leave('cover')
        return covers[0], target

    def process_poster(movie_obj, output=None):
        meter.enter('poster')
        start = time.perf_counter()
        time.sleep(poster_delay)
        if poster_fail:
            meter.record('poster', start, time.perf_counter())
            meter.leave('poster')
            raise OSError('poster failed')
        if output is None:
            raise OSError('poster output required')
        with Image.open(movie_obj.fanart_file) as image:
            image.save(output, format='JPEG')
        meter.record('poster', start, time.perf_counter())
        meter.leave('poster')

    nfo_writes = []

    def writer(movie_info, path):
        nfo_writes.append(Path(path).read_text(encoding='utf-8') if Path(path).exists() else '')
        meter.record('nfo', time.perf_counter(), time.perf_counter())
        if fail_after_stills:
            raise OSError('nfo write failed')
        return write_nfo(movie_info, path)

    namespace = dict(
        os=os, Cfg=config, logger=logging.getLogger('scrape-parallel'),
        tqdm=lambda *a, **kw: a[0] if a else Mock(),
        progress_enabled=lambda: True,
        progress_event=lambda stage, **values: meter.record(stage, time.perf_counter(), time.perf_counter(), **values),
        fallback_media_type_id=lambda: 'normal',
        parallel_crawler=lambda *a: {'stub': info},
        info_summary=lambda *a: True,
        generate_names=lambda *a: None,
        download_cover=download_cover,
        process_poster=process_poster,
        write_nfo=writer,
        translate_movie_info=lambda *a: True,
        download=download,
        get_fmt_size=str,
        get_pic_size=lambda path: (32, 48),
        time=NS(sleep=time.sleep, strftime=lambda *_: '', gmtime=lambda _: None,
                perf_counter=time.perf_counter, monotonic=time.monotonic),
        __name__='RunNormalMode',
    )
    tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
    node = next(n for n in tree.body if isinstance(n, ast.FunctionDef) and n.name == 'RunNormalMode')
    exec(compile(ast.Module(body=[node], type_ignores=[]), 'RunNormalMode', 'exec'), namespace)

    env = {}
    if workers is not None:
        env['JAVSP_STILL_DOWNLOAD_WORKERS'] = str(workers)
    elif 'JAVSP_STILL_DOWNLOAD_WORKERS' in os.environ:
        env['JAVSP_STILL_DOWNLOAD_WORKERS'] = ''  # inherit only what the test sets
    started = time.perf_counter()
    error = None
    try:
        with patch.dict(os.environ, env), \
                patch('javsp.nfo.Cfg', return_value=config()):
            namespace['RunNormalMode']([movie])
    except Exception as exc:  # noqa: BLE001 - tests assert on the failure path
        error = exc
    elapsed = time.perf_counter() - started
    published = sorted(path.name for path in gallery.iterdir()) if gallery.is_dir() else []
    return NS(root=root, output=output, gallery=gallery, source=source, movie=movie, meter=meter,
              start_times=start_times, nfo_writes=nfo_writes, elapsed=elapsed, error=error,
              published=published, events=meter.events)


def test_bounded_still_pool_overlaps_downloads_but_never_exceeds_cap():
    with tempfile.TemporaryDirectory() as temporary:
        result = run_pipeline(temporary, stills=4, still_delay=0.08, workers=2)
        assert result.error is None
        assert result.meter.peak.get('download') == 2, result.meter.peak
        assert result.meter.peak.get('download') <= 2
        assert sorted(result.published) == ['0.png', '1.png', '2.png', '3.png']
        # Serial 4 x 0.08s would be >= 0.32s; two slots halve the download wall.
        assert result.elapsed < 0.08 * 4, result.elapsed
        # Published bytes are the validated download, never re-encoded.
        for index in range(4):
            url = f'https://example.test/still-{index}.jpg'
            asset = result.root / 'assets' / ('asset-' + str(abs(hash(url))) + '.png')
            assert (result.gallery / f'{index}.png').read_bytes() == asset.read_bytes()


def test_env_workers_one_keeps_downloads_serial():
    with tempfile.TemporaryDirectory() as temporary:
        result = run_pipeline(temporary, stills=3, still_delay=0.03, workers=1)
        assert result.error is None
        assert result.meter.peak.get('download') == 1, result.meter.peak
        assert sorted(result.published) == ['0.png', '1.png', '2.png']


def test_scrap_interval_paces_request_starts_while_downloads_overlap():
    with tempfile.TemporaryDirectory() as temporary:
        interval = 0.05
        result = run_pipeline(temporary, stills=4, still_delay=0.08, interval=interval, workers=2)
        assert result.error is None
        starts = sorted(result.start_times)
        gaps = [b - a for a, b in zip(starts, starts[1:])]
        assert all(gap >= interval * 0.8 for gap in gaps), gaps
        # Overlap still happens: the first two downloads are in flight together.
        assert result.meter.peak.get('download') == 2, result.meter.peak
        # No trailing interval sleep after the last request finished.
        assert result.elapsed < interval * len(starts) + 0.08 * 2, result.elapsed


def test_duplicate_verdict_stays_in_candidate_index_order_when_downloads_finish_out_of_order():
    with tempfile.TemporaryDirectory() as temporary:
        # Position 0 is the slow one; position 1 returns the same bytes faster.
        # The previous serial loop accepted position 0 and marked 1 duplicate.
        result = run_pipeline(
            temporary, stills=3, still_delay=0.01, workers=2,
            still_colors={'https://example.test/still-0.jpg': (11, 22, 33),
                          'https://example.test/still-1.jpg': (11, 22, 33),
                          'https://example.test/still-2.jpg': (44, 55, 66)},
            duplicate_of={'https://example.test/still-0.jpg': ('https://example.test/still-0.jpg', 0.12),
                          'https://example.test/still-1.jpg': ('https://example.test/still-0.jpg', 0.0)})
        assert result.error is None
        assert result.published == ['0.png', '2.png'], result.published
        preview = result.movie.info.preview_pics
        assert preview == ['https://example.test/still-0.jpg',
                           'https://example.test/still-1.jpg',
                           'https://example.test/still-2.jpg'], preview
        duplicates = [e for e in result.events if e.get('stage') == 'images'
                      and e.get('status') == 'duplicate']
        assert [e['current'] for e in duplicates] == [2], duplicates
        assert result.meter.peak.get('download') == 2


def test_cover_poster_overlap_with_still_gallery():
    with tempfile.TemporaryDirectory() as temporary:
        result = run_pipeline(temporary, stills=4, still_delay=0.06, cover_delay=0.12,
                              poster_delay=0.08, workers=2)
        assert result.error is None
        assert result.meter.overlaps('cover', 'still'), result.events
        # Cover+poster (0.20s) overlapped the still gallery instead of preceding it.
        assert result.elapsed < 0.12 + 0.08 + 0.06 * 4, result.elapsed
        assert (result.output / 'poster.jpg').is_file()
        assert sorted(result.published) == ['0.png', '1.png', '2.png', '3.png']


def test_existing_stills_are_skipped_and_failures_do_not_block_nfo():
    with tempfile.TemporaryDirectory() as temporary:
        result = run_pipeline(temporary, stills=3, existing=(0,), still_delay=0.01,
                              broken='https://example.test/still-1.jpg', workers=2)
        assert result.error is None
        called = {e.get('url') for e in result.events if e.get('stage') == 'still'}
        assert 'https://example.test/still-0.jpg' not in called, called
        assert sorted(result.published) == ['0.png', '2.png'], result.published
        failures = [e for e in result.events if e.get('stage') == 'images'
                    and e.get('status') == 'failed']
        assert [e['current'] for e in failures] == [2], failures
        assert result.nfo_writes, 'NFO must still be written when one still fails'
        assert (result.output / 'movie.nfo').is_file()
        assert list(result.output.rglob('*.part')) == []


def test_poster_failure_keeps_stills_and_metadata_like_before():
    with tempfile.TemporaryDirectory() as temporary:
        result = run_pipeline(temporary, stills=3, still_delay=0.01, poster_fail=True, workers=2)
        assert result.error is None
        cover_states = [e.get('status') for e in result.events
                        if e.get('stage') == 'images' and e.get('kind') == 'cover']
        assert cover_states == ['downloading', 'failed'], cover_states
        # A failed poster never blocks the still gallery, NFO or the final files.
        assert sorted(result.published) == ['0.png', '1.png', '2.png'], result.published
        assert (result.output / 'movie.nfo').is_file()
        assert list(result.output.rglob('*.part')) == []
        assert list(result.output.glob('.javsp-txn-*')) == []


def test_transaction_failure_rolls_back_published_stills_and_stage():
    with tempfile.TemporaryDirectory() as temporary:
        result = run_pipeline(temporary, stills=3, still_delay=0.01, workers=2, fail_after_stills=True)
        assert result.error is not None
        assert result.published == [], result.published
        assert list(result.output.rglob('*.part')) == []
        assert list(result.output.glob('.javsp-txn-*')) == []
        assert not (result.output / 'movie.nfo').exists()
