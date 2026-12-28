#!/usr/bin/env python3
"""Item 189 (B11) whole process-tree memory comparison: Python vs Go.

Both stacks are started one after the other on the same runner, with the same
fixture copies, the same loopback port sequence and the *same container-like
process composition* as the shipped entrypoints:

* Python stack: ``python -m javsp_web.browser_manager --desktop-supervisor``
  (Xvfb/x11vnc) + ``python -m uvicorn javsp_web.server:app`` (browser sessions
  run in-process, exactly like ``docker-entrypoint.sh`` + ``javsp_web.server``).
* Go stack: the same desktop supervisor + ``scripts/go_browser_bridge.py``
  (the Python manual-browser session owner started by
  ``docker-entrypoint-go.sh``) + ``./javsp-go``.

Unlike ``scripts/bench_perf_compare.py`` (which only watches the main
process' ``/proc/<pid>/status`` VmRSS/VmHWM), this harness walks ``/proc`` for
the **whole stack tree** - every descendant of the stack processes plus every
process that shares the stack's process group - and samples the summed RSS
every 0.2 s.  That tree includes the processes either stack spawns when doing
real work: ``python -m javsp`` scrape children, the manual-browser session
(Chromium + ChromeDriver + the browser reaper wrapper), ffmpeg/ffprobe and the
desktop display (Xvfb).

Workload (identical HTTP calls for both stacks, fully local, no internet):

1. local scan task over the shared 1000-film fixture directory (main process
   work, NFO/poster/fanart reported as complete so no scrape children spawn);
2. a scrape task for one FC2 film served by the harness' own loopback mock
   site: the first plain-HTTP request receives a Cloudflare-looking challenge
   (title ``Just a moment...``), so ``python -m javsp`` hands the page to the
   manual-browser path and a real Chromium session (Xvfb + ChromeDriver)
   renders the movie page and returns it;
3. ``POST /api/tasks/{id}/stills/generate`` (ffmpeg frame extraction);
4. ``POST /api/tasks/{id}/preview`` (ffmpeg preview collage, polled to done).

Idle = after start + login + image-search pause + CPU quiet + settle; Peak =
maximum of the 0.2 s tree-RSS samples over the whole load window.

Usage::

    python scripts/bench_tree_memory.py --fixtures perf-fixtures \\
        --go-binary ./javsp-go --python python \\
        --report tree-out/tree-memory.md --json tree-out/tree-memory.json
    python scripts/bench_tree_memory.py --self-test
"""
from __future__ import annotations

import argparse
import contextlib
import http.client
import io
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import unquote, urlsplit

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(Path(__file__).resolve().parent))
import bench_perf_compare as perf

SAMPLE_INTERVAL_SECONDS = 0.2
# ffmpeg runs from stills/preview are short lived; sample 4x faster while
# those phases run so the child is observed in both trees.
FFMPEG_SAMPLE_INTERVAL_SECONDS = 0.05
IDLE_SETTLE_SECONDS = 5.0
IDLE_SAMPLES = 3
CRAWLER_NAME = 'mocklocal'
VIDEO_CODE = 'FC2-PPV-1234567'
VIDEO_DURATION_SECONDS = 32
STILLS_COUNT = 8
PREVIEW_COLUMNS = 4
MAX_CMDLINE = 220
TASK_TIMEOUT_SECONDS = 300.0

ROLE_ORDER = [
    'main', 'desktop-supervisor', 'browser-bridge', 'javsp-worker',
    'chromedriver', 'browser-reaper', 'chromium', 'xvfb', 'x11vnc',
    'ffmpeg', 'ffprobe', 'python-other', 'other',
]
ROLE_LABELS = {
    'main': '主服务',
    'desktop-supervisor': '桌面守护 (browser_manager --desktop-supervisor)',
    'browser-bridge': 'Python 浏览器桥 (go_browser_bridge.py)',
    'javsp-worker': '刮削子进程 (python -m javsp)',
    'chromedriver': 'ChromeDriver',
    'browser-reaper': '浏览器 reaper 包装 (python -m browser_reaper)',
    'chromium': 'Chromium/Chrome',
    'xvfb': 'Xvfb',
    'x11vnc': 'x11vnc',
    'ffmpeg': 'ffmpeg',
    'ffprobe': 'ffprobe',
    'python-other': '其它 Python 进程',
    'other': '其它',
}
REQUIRED_WORKLOAD_ROLES = ('javsp-worker', 'chromium', 'chromedriver')
STACK_REQUIRED_ROLES = {
    'python': ('main', 'desktop-supervisor', 'xvfb'),
    'go': ('main', 'desktop-supervisor', 'browser-bridge', 'xvfb'),
}

CHALLENGE_HTML = (
    '<!DOCTYPE html><html><head><meta charset="utf-8"><title>Just a moment...</title></head>'
    '<body><h1>Checking your browser before accessing this site</h1>'
    '<p>This process is automatic. Your browser will redirect to your requested content shortly.</p>'
    '<script src="/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1"></script></body></html>'
)
MOVIE_HTML = (
    '<!DOCTYPE html><html><head><meta charset="utf-8"><title>Mock Movie {code}</title></head>'
    '<body><div class="container"><h3 class="title">Mock Title {code}</h3>'
    '<p class="code">{code}</p>'
    '<p class="plot">Local fixture movie page served by the item 189 B11 benchmark site.</p>'
    '</div></body></html>'
)
CRAWLER_SOURCE = '''"""Local mock crawler for the item 189 B11 process-tree memory benchmark.

Written through PUT /api/crawler-config/custom (never committed to data/).  It
only talks to the benchmark's own loopback fixture site so both stacks spawn a
real `python -m javsp` child whose crawl triggers the manual-browser session.
"""
from javsp.web.base import get_html
from javsp.web.exceptions import MovieNotFoundError

BASE_URL = {base_url!r}


def parse_data(movie):
    url = '{{0}}/search/{{1}}'.format(BASE_URL, movie.dvdid)
    html = get_html(url)
    titles = html.xpath("//h3[@class='title']/text()")
    if not titles:
        raise MovieNotFoundError(__name__, movie.dvdid)
    movie.url = url
    movie.title = str(titles[0]).strip()
    movie.plot = 'Local fixture plot for %s' % movie.dvdid
    movie.cover = BASE_URL + '/img/poster.jpg'
    movie.big_cover = BASE_URL + '/img/poster.jpg'
    movie.preview_pics = [BASE_URL + '/img/still-1.jpg',
                          BASE_URL + '/img/still-2.jpg',
                          BASE_URL + '/img/still-3.jpg']
    movie.actress = ['Mock Actress']
    movie.publish_date = '2026-01-01'
    movie.duration = '120'
    movie.producer = 'Mock Studio'
    movie.genre = ['Mock Genre']
    movie.uncensored = False
'''


# --------------------------------------------------------------------------- small helpers

def response_text(response) -> str:
    try:
        return response.body.decode('utf-8', 'replace')
    except AttributeError:
        return str(response)


def iso_from_epoch(epoch: float) -> str:
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(epoch))


def mb(value) -> float | None:
    if value is None:
        return None
    return round(value / 1e6, 2)


def mib(value) -> float | None:
    if value is None:
        return None
    return round(value / 1048576.0, 2)


def fmt_mib(value) -> str:
    return '—' if value is None else f'{mib(value):.1f}'


def fmt_seconds(value) -> str:
    return '—' if value is None else f'{value:.2f}s'


def delta_pct(python_value, go_value):
    """Positive means Go uses less than Python (same sign convention as B8)."""
    if python_value is None or go_value is None or python_value <= 0:
        return None
    return round((python_value - go_value) / python_value * 100.0, 1)


def fmt_delta(value) -> str:
    if value is None:
        return '—'
    return f'{value:+.1f}%'


def tail_file(path: Path, limit: int = 3000) -> str:
    try:
        return path.read_text(encoding='utf-8', errors='replace')[-limit:]
    except OSError:
        return ''


# --------------------------------------------------------------------------- /proc tree sampling

def classify_role(comm: str, cmdline: str) -> tuple[str, str]:
    """Map one process to a stable role (and an optional sub-detail)."""
    name = (comm or '').strip().lower()
    text = cmdline or ''
    low = text.lower()
    if 'go_browser_bridge.py' in low:
        return 'browser-bridge', ''
    if 'javsp_web.browser_manager' in low and 'desktop-supervisor' in low:
        return 'desktop-supervisor', ''
    if 'javsp_web.browser_reaper' in low:
        return 'browser-reaper', ''
    if 'javsp_web.server' in low and ('uvicorn' in low or 'javsp_web.server:app' in low):
        return 'main', ''
    if name == 'javsp-go' or re.search(r'(^|/)javsp-go(\s|$)', low):
        return 'main', ''
    if re.search(r'(^|\s)-m\s+javsp(\s|$)', low):
        return 'javsp-worker', ''
    if name == 'xvfb':
        return 'xvfb', ''
    if name == 'x11vnc':
        return 'x11vnc', ''
    if name in ('chromedriver', 'chromium-driver'):
        return 'chromedriver', ''
    if name in ('chromium', 'chromium-browser', 'chrome', 'google-chrome', 'google-chrome-stable'):
        match = re.search(r'--type=([a-z0-9_-]+)', text)
        return 'chromium', (match.group(1) if match else 'browser')
    if name.startswith('chrome_crashpad'):
        return 'chromium', 'crashpad'
    if name == 'ffmpeg':
        return 'ffmpeg', ''
    if name == 'ffprobe':
        return 'ffprobe', ''
    if name.startswith(('python', 'pypy')):
        return 'python-other', ''
    return 'other', ''


def _proc_status_rss(pid: int, proc_root: str = '/proc'):
    try:
        text = Path(f'{proc_root}/{pid}/status').read_text(encoding='utf-8', errors='replace')
    except OSError:
        return None, None
    rss = hwm = None
    for line in text.splitlines():
        if line.startswith('VmRSS:'):
            rss = perf._kb_to_bytes(line.split(':', 1)[1])
        elif line.startswith('VmHWM:'):
            hwm = perf._kb_to_bytes(line.split(':', 1)[1])
    return rss, hwm


def _proc_cmdline(pid: int, proc_root: str = '/proc') -> str:
    try:
        raw = Path(f'{proc_root}/{pid}/cmdline').read_bytes()
    except OSError:
        return ''
    text = raw.replace(b'\0', b' ').decode('utf-8', 'replace').strip()
    return text[:MAX_CMDLINE]


def read_proc_table(proc_root: str = '/proc') -> dict:
    """Return {pid: {pid, ppid, pgrp, comm, rss, hwm, cmdline}} skipping zombies."""
    table = {}
    try:
        names = os.listdir(proc_root)
    except OSError:
        return table
    for name in names:
        if not name.isdigit():
            continue
        pid = int(name)
        try:
            raw = Path(f'{proc_root}/{pid}/stat').read_text(encoding='utf-8', errors='replace')
        except OSError:
            continue
        end = raw.rfind(')')
        start = raw.find('(')
        if end <= start:
            continue
        comm = raw[start + 1:end]
        fields = raw[end + 2:].split()
        if len(fields) < 3:
            continue
        if fields[0] == 'Z':
            continue
        try:
            ppid = int(fields[1])
            pgrp = int(fields[2])
        except ValueError:
            continue
        rss, hwm = _proc_status_rss(pid, proc_root)
        if rss is None:
            continue
        table[pid] = {
            'pid': pid, 'ppid': ppid, 'pgrp': pgrp, 'comm': comm,
            'rss': rss, 'hwm': hwm, 'cmdline': _proc_cmdline(pid, proc_root),
        }
    return table


def _safe_int(value):
    try:
        return int(value)
    except (TypeError, ValueError):
        return None


def tree_members(table: dict, root_pids, pgids, exclude=()) -> set:
    """PIDs in the stack tree: root PIDs, their descendants and the process group."""
    children = {}
    for pid, info in table.items():
        children.setdefault(info.get('ppid'), []).append(pid)
    roots = {pid for pid in (_safe_int(item) for item in root_pids) if pid}
    groups = {pgid for pgid in (_safe_int(item) for item in pgids) if pgid}
    selected = set()
    stack = []
    for pid, info in table.items():
        if (pid in roots or info.get('pgrp') in groups) and pid not in selected:
            selected.add(pid)
            stack.append(pid)
    while stack:
        pid = stack.pop()
        for child in children.get(pid, ()):
            if child not in selected:
                selected.add(child)
                stack.append(child)
    for pid in exclude:
        number = _safe_int(pid)
        if number is not None:
            selected.discard(number)
    return selected


def capture_tree(root_pids, pgids, table: dict | None = None) -> dict:
    """One snapshot: summed RSS plus the per-process breakdown of the tree."""
    table = read_proc_table() if table is None else table
    members = tree_members(table, root_pids, pgids, exclude=(os.getpid(),))
    processes = []
    roles = {}
    for pid in sorted(members):
        info = table.get(pid)
        if not info:
            continue
        role, detail = classify_role(info.get('comm', ''), info.get('cmdline', ''))
        rss = int(info.get('rss') or 0)
        entry = {
            'pid': pid, 'ppid': info.get('ppid'), 'pgrp': info.get('pgrp'),
            'role': role, 'detail': detail, 'comm': info.get('comm', ''),
            'rss': rss, 'hwm': info.get('hwm'), 'cmdline': info.get('cmdline', ''),
        }
        processes.append(entry)
        roles[role] = roles.get(role, 0) + rss
    return {
        't': time.time(), 'total': sum(item['rss'] for item in processes),
        'count': len(processes), 'processes': processes, 'roles': roles,
    }


class TreeSampler(threading.Thread):
    """Sample the stack tree RSS every ``interval`` seconds and keep the peak."""

    def __init__(self, root_pids, pgids, interval: float = SAMPLE_INTERVAL_SECONDS):
        super().__init__(daemon=True, name='tree-memory-sampler')
        self.root_pids = list(root_pids)
        self.pgids = list(pgids)
        self.interval = interval
        self.stop_event = threading.Event()
        self.lock = threading.Lock()
        self.samples = []
        self.peak = {'total': -1, 'snapshot': None}
        self.role_peaks = {}
        self.observed_roles = set()
        self.marks = {}
        self.errors = []
        self.started_at = time.time()
        self.finished_at = None

    def run(self):
        if self.started_at is None:
            self.started_at = time.time()
        while not self.stop_event.is_set():
            self.sample_once()
            self.stop_event.wait(self.interval)
        self.finished_at = time.time()

    def sample_once(self):
        try:
            snapshot = capture_tree(self.root_pids, self.pgids)
        except Exception as exc:  # noqa: BLE001 - recorded, never silent
            with self.lock:
                self.errors.append(f'{type(exc).__name__}: {exc}')
            return
        snapshot['t_rel'] = round(time.time() - (self.started_at or time.time()), 3)
        with self.lock:
            self.samples.append({
                't_rel': snapshot['t_rel'], 'total': snapshot['total'],
                'count': snapshot['count'], 'roles': dict(snapshot['roles']),
            })
            if snapshot['total'] > self.peak['total']:
                self.peak = {'total': snapshot['total'], 'snapshot': snapshot}
            for role, rss in snapshot['roles'].items():
                if rss > self.role_peaks.get(role, -1):
                    self.role_peaks[role] = rss
            self.observed_roles.update(snapshot['roles'])

    def mark(self, label: str):
        with self.lock:
            self.marks[label] = {
                't_rel': round(time.time() - (self.started_at or time.time()), 3),
                'observed_roles': sorted(self.observed_roles),
                'role_peaks': dict(self.role_peaks),
                'processes': self.peak['snapshot']['count'] if self.peak['snapshot'] else 0,
            }

    def stop(self):
        self.stop_event.set()
        if self.is_alive():
            self.join(timeout=5)
        return self


def measure_idle(root_pids, pgids, samples: int = IDLE_SAMPLES, interval: float = 0.5) -> dict:
    snapshots = []
    for _ in range(max(1, samples)):
        snapshots.append(capture_tree(root_pids, pgids))
        time.sleep(interval)
    totals = [item['total'] for item in snapshots]
    median_total = perf.percentile(totals, 50)
    closest = min(snapshots, key=lambda item: abs(item['total'] - median_total))
    return {
        'samples': totals,
        'median_total': median_total,
        'snapshot': closest,
        'sampled_at': iso_from_epoch(time.time()),
    }


# --------------------------------------------------------------------------- loopback mock site

class MockSite:
    """Loopback fixture site: challenge for plain HTTP, movie page for Chromium."""

    def __init__(self, images: dict, challenge: bool = True):
        self.images = dict(images)
        self.challenge = bool(challenge)
        self.counters = {'challenge': 0, 'page': 0, 'image': 0, 'other': 0}
        self._lock = threading.Lock()
        site = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = 'HTTP/1.1'
            server_version = 'JavspMockSite/1.0'

            def log_message(self, format, *args):
                return

            def _send(self, status: int, content_type: str, payload: bytes):
                self.send_response(status)
                self.send_header('Content-Type', content_type)
                self.send_header('Content-Length', str(len(payload)))
                self.send_header('Cache-Control', 'no-store')
                self.end_headers()
                if self.command != 'HEAD':
                    self.wfile.write(payload)

            def do_HEAD(self):
                self.do_GET()

            def do_GET(self):
                path = unquote(urlsplit(self.path).path)
                if path.startswith(('/search/', '/movie/')):
                    code = path.rsplit('/', 1)[-1]
                    # Real Chromium navigations carry Sec-Fetch-Mode; plain
                    # requests from `python -m javsp` never do.
                    if not site.challenge or self.headers.get('Sec-Fetch-Mode'):
                        site.bump('page')
                        self._send(200, 'text/html; charset=utf-8',
                                   MOVIE_HTML.format(code=code).encode('utf-8'))
                    else:
                        site.bump('challenge')
                        self._send(403, 'text/html; charset=utf-8', CHALLENGE_HTML.encode('utf-8'))
                elif path.startswith('/img/'):
                    payload = site.images.get(path[len('/img/'):])
                    if payload is None:
                        self._send(404, 'text/plain; charset=utf-8', b'not found')
                    else:
                        site.bump('image')
                        self._send(200, 'image/jpeg', payload)
                elif path == '/favicon.ico':
                    self._send(204, 'image/x-icon', b'')
                else:
                    site.bump('other')
                    self._send(404, 'text/plain; charset=utf-8', b'not found')

        class Server(ThreadingHTTPServer):
            daemon_threads = True
            allow_reuse_address = True

        self.server = Server(('127.0.0.1', 0), Handler)
        self.port = self.server.server_address[1]
        self.base_url = f'http://127.0.0.1:{self.port}'
        self.thread = threading.Thread(target=self.server.serve_forever,
                                       kwargs={'poll_interval': 0.1},
                                       daemon=True, name='mock-site')
        self.thread.start()

    def bump(self, key: str):
        with self._lock:
            self.counters[key] = self.counters.get(key, 0) + 1

    def snapshot(self) -> dict:
        with self._lock:
            return dict(self.counters)

    def delta(self, before: dict) -> dict:
        after = self.snapshot()
        return {key: after.get(key, 0) - before.get(key, 0) for key in after}

    def close(self):
        with contextlib.suppress(Exception):
            self.server.shutdown()
            self.server.server_close()
        self.thread.join(timeout=3)


def make_site_images() -> dict:
    """Small deterministic JPEG artwork served by the mock site."""
    from PIL import Image, ImageDraw

    def render(size, background, first, second):
        width, height = size
        image = Image.new('RGB', size, background)
        draw = ImageDraw.Draw(image)
        draw.ellipse((width // 8, height // 8, width // 2, height // 2), fill=first)
        draw.rectangle((width // 2, height // 2, width - width // 8, height - height // 8), fill=second)
        buffer = io.BytesIO()
        image.save(buffer, format='JPEG', quality=80)
        return buffer.getvalue()

    return {
        'poster.jpg': render((800, 1200), '#15234c', '#ea9c34', '#209d69'),
        'fanart.jpg': render((800, 450), '#f4c834', '#6c144c', '#ed2424'),
        'still-1.jpg': render((640, 360), '#203050', '#209d69', '#ea9c34'),
        'still-2.jpg': render((640, 360), '#305020', '#ed2424', '#ea9c34'),
        'still-3.jpg': render((640, 360), '#502030', '#dddddd', '#209d69'),
    }


# --------------------------------------------------------------------------- fixture helpers

def make_shared_video(target: Path) -> Path:
    target.parent.mkdir(parents=True, exist_ok=True)
    if target.is_file() and target.stat().st_size > 0:
        return target
    ffmpeg = shutil.which('ffmpeg')
    if not ffmpeg:
        raise RuntimeError('ffmpeg is required to build the local fixture video')
    command = [
        ffmpeg, '-nostdin', '-hide_banner', '-loglevel', 'error', '-y',
        '-f', 'lavfi', '-i',
        f'testsrc2=size=640x360:rate=24:duration={VIDEO_DURATION_SECONDS}',
        '-c:v', 'libx264', '-preset', 'ultrafast', '-crf', '32', '-g', '48',
        '-pix_fmt', 'yuv420p', str(target),
    ]
    done = subprocess.run(command, capture_output=True, text=True, timeout=180, check=False)
    if done.returncode != 0 or not target.is_file():
        raise RuntimeError(f'ffmpeg fixture video failed: {done.stderr[-600:]}')
    return target


def prepare_scan_tree(media_source: Path, target: Path, preview_jpeg: bytes) -> Path:
    """Per-stack copy of the shared media tree with preview.jpg present.

    The B8 fixture films carry NFO + poster + fanart; the incremental scan
    treats a film without ``preview.jpg`` as "缺预览" and would queue one
    offline ffmpeg preview task per film.  Writing the harness' own preview
    image into each film folder makes every film classify as complete, so the
    scan step measures the scan itself (0 child tasks) on both stacks.
    """
    if target.exists():
        shutil.rmtree(target)
    shutil.copytree(media_source, target)
    for folder in sorted(item for item in target.iterdir() if item.is_dir()):
        preview = folder / 'preview.jpg'
        if not preview.exists():
            preview.write_bytes(preview_jpeg)
    return target


def browser_binaries() -> dict:
    """Resolve Chromium/Chrome + ChromeDriver exactly like the CI job records them."""
    chrome = (os.environ.get('JAVSP_GOOGLE_CHROMIUM') or '').strip()
    if not chrome:
        for name in ('google-chrome', 'google-chrome-stable', 'chromium', 'chromium-browser'):
            found = shutil.which(name)
            if found:
                chrome = found
                break
    driver = (os.environ.get('JAVSP_GOOGLE_CHROMEDRIVER') or '').strip()
    if not driver:
        found = shutil.which('chromedriver')
        if found:
            driver = found
        else:
            webdriver_dir = (os.environ.get('CHROMEWEBDRIVER') or '').strip()
            candidate = Path(webdriver_dir) / 'chromedriver' if webdriver_dir else None
            if candidate and candidate.is_file():
                driver = str(candidate)
    def version(binary):
        if not binary:
            return None
        try:
            done = subprocess.run([binary, '--version'], capture_output=True, text=True, timeout=20, check=False)
        except (OSError, subprocess.SubprocessError):
            return None
        text = (done.stdout or '') + ' ' + (done.stderr or '')
        lines = [line.strip() for line in text.splitlines() if line.strip()]
        return (lines[0][:120] if lines else None)
    return {
        'chrome': chrome or None, 'chrome_version': version(chrome),
        'chromedriver': driver or None, 'chromedriver_version': version(driver),
        'ffmpeg': shutil.which('ffmpeg'),
        'ffmpeg_version': version(shutil.which('ffmpeg')),
        'xvfb': shutil.which('Xvfb'),
    }


def stack_environment(*, repo: Path, data_dir: Path, port: int, display: str,
                      python: str, bridge_port: int | None = None) -> dict:
    env = perf.server_environment(data_dir, port, repo)
    # Loopback-only benchmark: never inherit a runner proxy for local requests.
    for key in list(env):
        if key.lower() in ('http_proxy', 'https_proxy', 'all_proxy', 'no_proxy'):
            env.pop(key, None)
    env.update({
        'DISPLAY': display,
        'JAVSP_GOOGLE_BROWSER_VNC': '1',
        # The benchmark runs the stock Ubuntu ChromeDriver; the binary patcher in
        # undetected-chromedriver is bypassed for both stacks (browser_uc.enabled()
        # supports this env switch) so the session owner is the same in both trees.
        'JAVSP_BROWSER_UC': '0',
        'JAVSP_PYTHON': python,
        'JAVSP_WEB_PORT': str(port),
        'JAVSP_WEB_HOST': '127.0.0.1',
        'JAVSP_WEB_DOCKER': '0',
        'JAVSP_WEB_HEALTH_AUTO_PROBE': '0',
        'PYTHONUTF8': '1',
    })
    chrome = (os.environ.get('JAVSP_GOOGLE_CHROMIUM') or '').strip()
    driver = (os.environ.get('JAVSP_GOOGLE_CHROMEDRIVER') or '').strip()
    if chrome:
        env['JAVSP_GOOGLE_CHROMIUM'] = chrome
    if driver:
        env['JAVSP_GOOGLE_CHROMEDRIVER'] = driver
    if bridge_port:
        env['JAVSP_BROWSER_BRIDGE_PORT'] = str(bridge_port)
    return env


class StackProcesses:
    """All processes of one stack run in one process group, like a container."""

    def __init__(self, logs_dir: Path, stack: str):
        self.stack = stack
        self.logs_dir = logs_dir
        self.entries = []  # [{name, proc, handle, log_path}]
        self.pgid = None

    def spawn(self, name: str, command: list[str], *, env: dict, cwd: Path, log_name: str):
        log_path = self.logs_dir / f'{self.stack}-{log_name}.log'
        log_path.parent.mkdir(parents=True, exist_ok=True)
        handle = log_path.open('wb')
        if self.pgid is None:
            # process_group=0 makes the child its own group leader inside the
            # harness session (no new session), so the companions can join it.
            proc = subprocess.Popen(command, process_group=0, cwd=str(cwd), env=env,
                                    stdout=handle, stderr=subprocess.STDOUT)
            self.pgid = proc.pid
        else:
            proc = subprocess.Popen(command, process_group=self.pgid, cwd=str(cwd), env=env,
                                    stdout=handle, stderr=subprocess.STDOUT)
        self.entries.append({'name': name, 'proc': proc, 'handle': handle,
                             'log_path': log_path})
        return proc

    def root_pids(self) -> list[int]:
        return [entry['proc'].pid for entry in self.entries if entry['proc'].poll() is None]

    def pgids(self) -> list[int]:
        return [self.pgid] if self.pgid else []

    def find(self, name: str):
        for entry in self.entries:
            if entry['name'] == name:
                return entry['proc']
        return None

    def log_path(self, name: str) -> Path | None:
        for entry in self.entries:
            if entry['name'] == name:
                return entry['log_path']
        return None

    def stop(self):
        # Terminate the main process first so it can reap its own children,
        # then the companions, then anything still left in the process group.
        for name in ('main', 'bridge', 'desktop'):
            proc = self.find(name)
            if proc is not None and proc.poll() is None:
                with contextlib.suppress(OSError):
                    proc.terminate()
                with contextlib.suppress(subprocess.TimeoutExpired):
                    proc.wait(timeout=8)
        for entry in self.entries:
            proc = entry['proc']
            if proc.poll() is None:
                with contextlib.suppress(OSError):
                    proc.kill()
                with contextlib.suppress(subprocess.TimeoutExpired):
                    proc.wait(timeout=5)
        if self.pgid:
            # Chromium helpers and the browser reaper's ChromeDriver run in
            # their own session (start_new_session), so walk /proc once more
            # and terminate every descendant of this stack's process group.
            for signal_number in (15, 9):
                table = read_proc_table()
                members = tree_members(table, [self.pgid], [self.pgid],
                                       exclude=(os.getpid(),))
                if not members:
                    break
                for pid in members:
                    with contextlib.suppress(OSError, ProcessLookupError):
                        os.kill(pid, signal_number)
                time.sleep(0.5 if signal_number == 15 else 0.2)
        for entry in self.entries:
            with contextlib.suppress(OSError):
                entry['handle'].close()


def wait_bridge(port: int, proc, log_path: Path, timeout: float = 60.0) -> bool:
    deadline = time.perf_counter() + timeout
    while time.perf_counter() < deadline:
        if proc.poll() is not None:
            raise RuntimeError(f'browser bridge exited with {proc.returncode}: {tail_file(log_path)}')
        try:
            connection = http.client.HTTPConnection('127.0.0.1', port, timeout=1.0)
            connection.request('GET', '/health')
            response = connection.getresponse()
            payload = json.loads(response.read() or b'{}')
            connection.close()
            if response.status == 200 and payload.get('status') == 'ok':
                return True
        except (OSError, ValueError, http.client.HTTPException):
            pass
        time.sleep(0.1)
    raise RuntimeError(f'browser bridge /health not ready within {timeout:.0f}s: {tail_file(log_path)}')


# --------------------------------------------------------------------------- HTTP workload

def api_json(client, method: str, path: str, body=None, expect=(200,)):
    response = client.request(method, path, body=body)
    if response.status not in expect:
        detail = response_text(response)[:600]
        raise RuntimeError(f'{method} {path} -> HTTP {response.status}: {detail}')
    try:
        return response.json()
    except ValueError:
        return None


def configure_load(client, data_dir: Path, mock_base: str, *, manual_browser: bool = True) -> dict:
    """Install the local mock crawler and point the default preset at it."""
    source = CRAWLER_SOURCE.format(base_url=mock_base)
    saved = api_json(client, 'PUT', '/api/crawler-config/custom',
                     {'name': CRAWLER_NAME, 'source': source})
    import yaml

    config_path = Path(data_dir) / 'config.yml'
    config = yaml.safe_load(config_path.read_text(encoding='utf-8')) or {}
    scanner = config.setdefault('scanner', {})
    scanner['minimum_size'] = '0 B'
    scanner['strm_ignore_minimum_size'] = False
    network = config.setdefault('network', {})
    network.update({
        'proxy_server': None,
        'retry': 1,
        'timeout': 'PT10S',
        'flaresolverr_enabled': False,
        'manual_browser_enabled': bool(manual_browser),
        'manual_browser_timeout': 60,
    })
    crawler = config.setdefault('crawler', {})
    crawler['selection'] = {
        'normal': [CRAWLER_NAME], 'fc2': [CRAWLER_NAME], 'cid': [CRAWLER_NAME],
        'getchu': [CRAWLER_NAME], 'gyutto': [CRAWLER_NAME],
    }
    crawler.update({
        'hardworking': False,
        'respect_site_avid': False,
        'sleep_after_scraping': 'PT0S',
        'required_keys': ['cover', 'title'],
    })
    summarizer = config.setdefault('summarizer', {})
    summarizer['move_files'] = False
    summarizer['download_subtitles'] = False
    summarizer.setdefault('cover', {})['highres'] = False
    summarizer.setdefault('extra_fanarts', {}).update({'enabled': True, 'scrap_interval': 'PT0S'})
    summarizer.setdefault('fc2_stills', {}).update({'enabled': False})
    translator = config.setdefault('translator', {})
    translator['ai_enabled'] = False
    translator['engine'] = None

    content = yaml.safe_dump(config, allow_unicode=True, sort_keys=False)
    presets = api_json(client, 'GET', '/api/presets') or []
    default = next((item for item in presets if item.get('id') == 'default'), None)
    if default is None:
        raise RuntimeError('default preset not found: GET /api/presets')
    updated = api_json(client, 'PUT', '/api/presets/default', {
        'name': default.get('name') or '默认配置',
        'mode': 'yaml',
        'content': content,
        'task_concurrency': 1,
    })
    return {
        'crawler_saved': saved,
        'preset_warnings': (updated or {}).get('crawler_warnings') or [],
        'preset_mode': 'yaml',
    }


def wait_task(client, task_id: str, timeout: float = TASK_TIMEOUT_SECONDS) -> dict:
    deadline = time.perf_counter() + timeout
    last = None
    while time.perf_counter() < deadline:
        item = api_json(client, 'GET', f'/api/tasks/{task_id}')
        if isinstance(item, dict):
            last = item
            if item.get('status') in ('succeeded', 'failed', 'cancelled'):
                return item
        time.sleep(0.25)
    raise TimeoutError(f'task {task_id} did not finish within {timeout:.0f}s: {json.dumps(last, ensure_ascii=False)[:800]}')


def submit_task(client, input_directory: str, *, input_files=None, skip_scraped: bool = True) -> dict:
    body = {'input_directory': str(input_directory), 'preset_id': 'default',
            'skip_scraped': bool(skip_scraped)}
    if input_files:
        body['input_files'] = [str(item) for item in input_files]
    payload = api_json(client, 'POST', '/api/tasks', body, expect=(202,)) or {}
    tasks = payload.get('tasks') or []
    if not tasks:
        raise RuntimeError(f'POST /api/tasks returned no task: {payload}')
    return tasks[0]


def task_children(client, task_id: str) -> list:
    payload = api_json(client, 'GET', f'/api/tasks/{task_id}/children') or {}
    return list(payload.get('items') or [])


def wait_preview(client, task_id: str, timeout: float = TASK_TIMEOUT_SECONDS) -> dict:
    deadline = time.perf_counter() + timeout
    last = {}
    while time.perf_counter() < deadline:
        last = api_json(client, 'GET', f'/api/tasks/{task_id}/preview/status') or {}
        if last.get('status') in ('done', 'failed', 'missing'):
            return last
        time.sleep(0.25)
    return {**last, 'timeout': True}


def run_workload(client, *, media_dir: Path, load_dir: Path, video: Path,
                 sampler: TreeSampler) -> dict:
    phases = {}
    # ① local scan task over the 1000-film fixture (all films already scraped).
    started = time.perf_counter()
    scan_task = submit_task(client, str(media_dir), skip_scraped=True)
    scan_done = wait_task(client, scan_task['id'])
    scan_logs = scan_done.get('log_tail') or scan_done.get('logs') or []
    phases['scan'] = {
        'task_id': scan_task['id'],
        'status': scan_done.get('status'),
        'seconds': round(time.perf_counter() - started, 2),
        'created_tasks': ((scan_done.get('scan') or {}).get('created_tasks')),
        'discovered_files': ((scan_done.get('scan') or {}).get('discovered_files')),
        'message': ((scan_done.get('scan') or {}).get('message') or '')[:200],
        'error': scan_done.get('error'),
        'log_tail': [str(line) for line in list(scan_logs)[-20:]],
    }
    sampler.mark('after_scan')

    # ② scrape task: spawns `python -m javsp`, which hits the mock challenge
    # and opens the manual-browser session (Chromium + ChromeDriver + Xvfb).
    started = time.perf_counter()
    scrape_scan = submit_task(client, str(video), input_files=[str(video)], skip_scraped=False)
    scrape_scan_done = wait_task(client, scrape_scan['id'])
    children = task_children(client, scrape_scan['id'])
    scrape_child = next((item for item in children if item.get('task_type') in (None, 'scrape')), None)
    child_id = None
    child_done = {}
    if scrape_child is not None:
        child_id = scrape_child.get('id')
        child_done = wait_task(client, str(child_id))
    child_logs = (child_done or {}).get('log_tail') or (child_done or {}).get('logs') or []
    phases['scrape'] = {
        'scan_task_id': scrape_scan['id'],
        'scan_status': scrape_scan_done.get('status'),
        'child_id': child_id,
        'children': len(children),
        'status': (child_done or {}).get('status'),
        'return_code': (child_done or {}).get('return_code'),
        'seconds': round(time.perf_counter() - started, 2),
        'message': ((scrape_scan_done.get('scan') or {}).get('message') or '')[:200],
        'error': (child_done or {}).get('error'),
        'child_log_tail': [str(line) for line in list(child_logs)[-60:]],
    }
    sampler.mark('after_scrape')

    if child_id:
        # ③ ffmpeg stills (synchronous request; one ffmpeg run extracts the
        # requested frames).  Sampling speeds up while ffmpeg children run.
        sampler.interval = FFMPEG_SAMPLE_INTERVAL_SECONDS
        started = time.perf_counter()
        stills_response = client.request(
            'POST', f'/api/tasks/{child_id}/stills/generate?count={STILLS_COUNT}')
        try:
            stills_body = stills_response.json()
        except ValueError:
            stills_body = None
        phases['stills'] = {
            'status_code': stills_response.status,
            'seconds': round(time.perf_counter() - started, 2),
            'body': stills_body if isinstance(stills_body, dict)
                    else {'raw': response_text(stills_response)[:300]},
        }
        sampler.mark('after_stills')

        # ④ ffmpeg preview collage (queued, polled to done).
        started = time.perf_counter()
        queued = api_json(client, 'POST', f'/api/tasks/{child_id}/preview?columns={PREVIEW_COLUMNS}',
                          expect=(202,))
        status = wait_preview(client, str(child_id))
        phases['preview'] = {
            'status_code': 202,
            'status': status.get('status'),
            'seconds': round(time.perf_counter() - started, 2),
            'frames_done': status.get('frames_done'),
            'frames_total': status.get('frames_total'),
            'error': status.get('error'),
            'queued': queued,
        }
        sampler.mark('after_preview')
        sampler.interval = SAMPLE_INTERVAL_SECONDS
    else:
        phases['stills'] = {'status_code': None, 'error': 'no scrape child task'}
        phases['preview'] = {'status_code': None, 'error': 'no scrape child task'}
    return phases


# --------------------------------------------------------------------------- stack measurement

def measure_stack(stack: str, *,
                  fixtures_manifest_entry: dict, fixtures_root: Path,
                  go_binary: Path | None, python: str, repo: Path,
                  work_dir: Path, logs_dir: Path, display: str, port: int,
                  video_source: Path, mock_site: MockSite, version: str) -> dict:
    started = time.time()
    result = {'stack': stack, 'started_at': iso_from_epoch(started), 'errors': [], 'phases': {}}
    run_root = work_dir / f'run-{stack}'
    if run_root.exists():
        shutil.rmtree(run_root)
    run_root.mkdir(parents=True)
    fixture_data = fixtures_root / fixtures_manifest_entry['data_dir']
    media_dir = fixtures_root / fixtures_manifest_entry['media_dir']
    data_dir = run_root / 'data'
    perf.copy_data(fixture_data, data_dir)
    load_dir = run_root / 'load' / VIDEO_CODE
    load_dir.mkdir(parents=True, exist_ok=True)
    video = load_dir / f'{VIDEO_CODE}.mp4'
    shutil.copy2(video_source, video)
    # The incremental inspector defers videos written in the last 15 s
    # ("等待稳定"); backdate the copy so the forced-rescan guard sees a stable
    # library file in both stacks.
    older = time.time() - 3600
    os.utime(video, (older, older))
    scan_dir = prepare_scan_tree(media_dir, run_root / 'scan-media', mock_site.images['poster.jpg'])
    bridge_port = None
    if stack == 'go':
        bridge_port = perf.free_port()
        while bridge_port == port:
            bridge_port = perf.free_port()

    env = stack_environment(repo=repo, data_dir=data_dir, port=port, display=display,
                            python=python, bridge_port=bridge_port)
    procs = StackProcesses(logs_dir, stack)
    sampler = None
    client = None
    site_before = mock_site.snapshot()
    try:
        # --- launch: desktop supervisor, (Go only) browser bridge, main server
        desktop = [python, '-m', 'javsp_web.browser_manager', '--desktop-supervisor']
        desktop_env = {**env, 'JAVSP_XDESKTOP_CONTROL': f'/tmp/javsp-xdesktop-{stack}.sock'}
        procs.spawn('desktop', desktop, env=desktop_env, cwd=repo, log_name='desktop')

        if stack == 'go':
            if go_binary is None or not Path(go_binary).is_file():
                raise RuntimeError(f'--go-binary must point at an existing binary: {go_binary}')
            bridge_env = {**env, 'JAVSP_MANUAL_BROWSER_URL': f'http://127.0.0.1:{bridge_port}'}
            bridge = procs.spawn('bridge', [python, str(repo / 'scripts' / 'go_browser_bridge.py')],
                                 env=bridge_env, cwd=repo, log_name='bridge')
            wait_bridge(bridge_port, bridge, procs.log_path('bridge'))
            main_env = {**env, 'JAVSP_MANUAL_BROWSER_URL': f'http://127.0.0.1:{bridge_port}'}
            main_command = [
                str(go_binary),
                '-data-dir', str(data_dir),
                '-web-dir', str(repo / 'javsp_web' / 'web'),
                '-vendor-dir', str(repo / 'vendor' / 'JavSP'),
                '-novnc-dir', str(run_root / 'novnc'),
                '-python', python,
                '-version', version,
            ]
        else:
            main_env = env
            main_command = [
                python, '-m', 'uvicorn', 'javsp_web.server:app',
                '--host', '127.0.0.1', '--port', str(port),
            ]
        started_at = time.perf_counter()
        main = procs.spawn('main', main_command, env=main_env, cwd=repo, log_name='main')
        start_ms = perf.wait_health(port, main, procs.log_path('main'), started_at, 180.0)
        result['start_ms'] = round(start_ms, 2)
        result['port'] = port
        result['bridge_port'] = bridge_port
        result['display'] = display

        client = perf.Client(port, timeout=300.0)
        login = perf.login(client)
        if not login.get('ok'):
            raise RuntimeError(f'login failed: {login} log={tail_file(procs.log_path("main"))}')
        result['login'] = login
        result['pause'] = perf.pause_image_search(client)
        result['cpu_quiet'] = perf.wait_cpu_quiet(main.pid)

        result['configure'] = configure_load(client, data_dir, mock_site.base_url)

        # --- idle: start + login + quiet + settle
        time.sleep(IDLE_SETTLE_SECONDS)
        idle = measure_idle(procs.root_pids(), procs.pgids())
        result['idle'] = {
            'samples': idle['samples'],
            'median_total': idle['median_total'],
            'snapshot': idle['snapshot'],
            'sampled_at': idle['sampled_at'],
            'settle_seconds': IDLE_SETTLE_SECONDS,
        }

        # --- peak: 0.2 s tree sampling during the whole local workload
        sampler = TreeSampler(procs.root_pids(), procs.pgids(), SAMPLE_INTERVAL_SECONDS)
        sampler.sample_once()
        sampler.start()
        try:
            result['phases'] = run_workload(client, media_dir=scan_dir, load_dir=load_dir,
                                            video=video, sampler=sampler)
        finally:
            sampler.stop()
        peak_snapshot = sampler.peak['snapshot'] or {'t': time.time(), 'total': 0, 'count': 0,
                                                     'processes': [], 'roles': {}}
        def browser_free(sample):
            roles = sample.get('roles') or {}
            return int(sample.get('total') or 0) - int(roles.get('chromium') or 0) - int(roles.get('chromedriver') or 0)
        ex_browser_peak = max(sampler.samples, key=browser_free, default=None)
        result['peak'] = {
            'total': sampler.peak['total'],
            'samples': len(sampler.samples),
            'interval_seconds': SAMPLE_INTERVAL_SECONDS,
            'duration_seconds': round((sampler.finished_at or time.time()) - (sampler.started_at or time.time()), 2),
            'snapshot': peak_snapshot,
            'excluding_browser': browser_free(ex_browser_peak) if ex_browser_peak else None,
            'excluding_browser_snapshot': ex_browser_peak,
            'series': sampler.samples,
        }
        result['role_peaks'] = {role: rss for role, rss in sorted(
            sampler.role_peaks.items(), key=lambda pair: -pair[1])}
        result['observed_roles'] = sorted(sampler.observed_roles)
        result['marks'] = sampler.marks
        result['sampler_errors'] = list(sampler.errors)
        result['mock_site'] = mock_site.delta(site_before)

        # --- expectations / assertions (recorded, never hidden)
        phases = result['phases']
        checks = {
            'scan_succeeded': phases.get('scan', {}).get('status') == 'succeeded',
            'scrape_succeeded': phases.get('scrape', {}).get('status') == 'succeeded',
            'scrape_child_created': bool(phases.get('scrape', {}).get('child_id')),
            'stills_ok': bool((phases.get('stills', {}).get('body') or {}).get('ok')) if isinstance(phases.get('stills', {}).get('body'), dict) else False,
            'preview_done': phases.get('preview', {}).get('status') == 'done',
            'challenge_served': result['mock_site'].get('challenge', 0) >= 1,
            'browser_fetched_page': result['mock_site'].get('page', 0) >= 1,
            'images_downloaded': result['mock_site'].get('image', 0) >= 3,
        }
        observed = set(result['observed_roles'])
        for role in STACK_REQUIRED_ROLES[stack]:
            checks[f'role_{role}'] = role in observed
        for role in REQUIRED_WORKLOAD_ROLES:
            checks[f'workload_role_{role}'] = role in observed
        result['checks'] = checks
        result['ok'] = all(checks.values())
        if not result['ok']:
            result['errors'].append('failed checks: ' + ', '.join(
                name for name, passed in checks.items() if not passed))
        # Keep the per-sample series out of the idle/peak markdown, the JSON
        # keeps it but capped so the artifact stays readable.
        if len(result['peak']['series']) > 1500:
            step = max(1, len(result['peak']['series']) // 1500)
            result['peak']['series'] = result['peak']['series'][::step]
    except Exception as exc:  # noqa: BLE001 - recorded in the report and exit code
        result['errors'].append(f'{type(exc).__name__}: {exc}')
        result['ok'] = False
        main_log = procs.log_path('main')
        if main_log:
            result['main_log_tail'] = tail_file(main_log)
        bridge_log = procs.log_path('bridge')
        if bridge_log:
            result['bridge_log_tail'] = tail_file(bridge_log)
    finally:
        if client is not None:
            client.close()
        if sampler is not None and sampler.is_alive():
            sampler.stop()
        # Keep the worker's own diagnostic logs + generated task configs in
        # the artifact so a failed child can be diagnosed from CI alone.
        for folder_name, suffix in (('task-logs', 'tasklog'), ('task-config', 'taskconfig')):
            folder = run_root / 'data' / folder_name
            if not folder.is_dir():
                continue
            for path in sorted(folder.iterdir()):
                if path.is_file():
                    with contextlib.suppress(OSError):
                        shutil.copy2(path, logs_dir / f'{stack}-{suffix}-{path.name}')
        procs.stop()
        result['finished_at'] = iso_from_epoch(time.time())
        result['elapsed_seconds'] = round(time.time() - started, 2)
        perf.wait_port_closed(port, timeout=20.0)
        if bridge_port:
            perf.wait_port_closed(bridge_port, timeout=10.0)
    return result


# --------------------------------------------------------------------------- report

def compare_stacks(results: dict) -> dict:
    comparison = {}
    for stack in ('python', 'go'):
        entry = results.get(stack)
        if not entry:
            continue
        comparison[stack] = {
            'ok': bool(entry.get('ok')),
            'idle_total': (entry.get('idle') or {}).get('median_total'),
            'idle_count': ((entry.get('idle') or {}).get('snapshot') or {}).get('count'),
            'peak_total': (entry.get('peak') or {}).get('total'),
            'peak_ex_browser': (entry.get('peak') or {}).get('excluding_browser'),
            'peak_count': ((entry.get('peak') or {}).get('snapshot') or {}).get('count'),
            'start_ms': entry.get('start_ms'),
        }
    py = comparison.get('python') or {}
    go = comparison.get('go') or {}
    if py and go:
        comparison['delta'] = {
            'idle_pct': delta_pct(py.get('idle_total'), go.get('idle_total')),
            'peak_pct': delta_pct(py.get('peak_total'), go.get('peak_total')),
            'peak_ex_browser_pct': delta_pct(py.get('peak_ex_browser'), go.get('peak_ex_browser')),
            'idle_bytes': (py.get('idle_total') or 0) - (go.get('idle_total') or 0),
            'peak_bytes': (py.get('peak_total') or 0) - (go.get('peak_total') or 0),
            'peak_ex_browser_bytes': (py.get('peak_ex_browser') or 0) - (go.get('peak_ex_browser') or 0),
        }
    return comparison


def _process_rows(processes: list) -> list[str]:
    rows = []
    for item in sorted(processes, key=lambda entry: -int(entry.get('rss') or 0)):
        role = item.get('role') or 'other'
        detail = item.get('detail') or ''
        label = ROLE_LABELS.get(role, role) + (f' [{detail}]' if detail else '')
        rows.append(
            f"| {label} | `{item.get('comm') or ''}` | {item.get('pid')} | {item.get('ppid')} | "
            f"{fmt_mib(item.get('rss'))} | {fmt_mib(item.get('hwm'))} | "
            f"`{(item.get('cmdline') or '')[:110]}` |"
        )
    return rows


def render_markdown(document: dict) -> str:
    lines = []
    add = lines.append
    results = document.get('results') or {}
    py = results.get('python') or {}
    go = results.get('go') or {}
    comparison = document.get('comparison') or {}
    delta = comparison.get('delta') or {}
    env = document.get('environment') or {}
    add('## B11 整体进程树内存（含子进程）：Python vs Go 同 runner 实测')
    add('')
    add(f"- 生成时间：`{document.get('generated_at')}`；item `189-B11`；"
        f"顺序：`{' → '.join(document.get('stack_order') or [])}`（同 runner、同夹具、同端口先后跑，先退出并确认端口释放再启动下一个）")
    add(f"- 版本：Python `{env.get('python') or '—'}`；Go `{env.get('go') or '—'}`；"
        f"Chromium/Chrome：`{env.get('browser', {}).get('chrome') or '—'}`（`{env.get('browser', {}).get('chrome_version') or '—'}`）；"
        f"ChromeDriver：`{env.get('browser', {}).get('chromedriver') or '—'}`（`{env.get('browser', {}).get('chromedriver_version') or '—'}`）；"
        f"ffmpeg：`{env.get('browser', {}).get('ffmpeg_version') or '—'}`")
    add(f"- 夹具：`{document.get('fixture', {}).get('size')}` 部影片（`{document.get('fixture', {}).get('media_dir')}`）；"
        f"负载影片 `{VIDEO_CODE}.mp4`（{VIDEO_DURATION_SECONDS}s 合成视频）；采样间隔 `{SAMPLE_INTERVAL_SECONDS}s`；"
        f"空闲 = 启动 + 登录 + 暂停图搜 + CPU 静默 + 静默 {IDLE_SETTLE_SECONDS:.0f}s 后取 {IDLE_SAMPLES} 次中位；"
        "高峰 = 整个本地负载期间（scan → scrape/人工验证浏览器 → stills → preview）0.2s 采样最大值。")
    add('')

    # --- headline table
    add('### 1. 关键对照：整棵进程树 RSS 合计')
    add('')
    add('| 指标 | Python 现版 | Go 优化版 | Go 相对 Python |')
    add('| --- | ---: | ---: | ---: |')
    py_idle = (py.get('idle') or {}).get('median_total')
    go_idle = (go.get('idle') or {}).get('median_total')
    py_peak = (py.get('peak') or {}).get('total')
    go_peak = (go.get('peak') or {}).get('total')
    add(f"| 空闲树 RSS 合计（MiB） | {fmt_mib(py_idle)} | {fmt_mib(go_idle)} | "
        f"{fmt_delta(delta.get('idle_pct'))}（{(delta.get('idle_bytes') or 0) / 1048576.0:+.1f} MiB） |")
    add(f"| 高峰树 RSS 合计（MiB） | {fmt_mib(py_peak)} | {fmt_mib(go_peak)} | "
        f"{fmt_delta(delta.get('peak_pct'))}（{(delta.get('peak_bytes') or 0) / 1048576.0:+.1f} MiB） |")
    py_ratio = f'{py_peak / py_idle:.2f}x' if py_peak and py_idle else '—'
    go_ratio = f'{go_peak / go_idle:.2f}x' if go_peak and go_idle else '—'
    add(f"| 高峰 / 空闲 倍率 | {py_ratio} | {go_ratio} | — |")
    py_ex = (py.get('peak') or {}).get('excluding_browser')
    go_ex = (go.get('peak') or {}).get('excluding_browser')
    add(f"| 高峰树 RSS · 不含 Chromium/ChromeDriver（MiB） | {fmt_mib(py_ex)} | {fmt_mib(go_ex)} | "
        f"{fmt_delta(delta.get('peak_ex_browser_pct'))}（{(delta.get('peak_ex_browser_bytes') or 0) / 1048576.0:+.1f} MiB） |")
    add(f"| 空闲进程数 | {((py.get('idle') or {}).get('snapshot') or {}).get('count', '—')} | "
        f"{((go.get('idle') or {}).get('snapshot') or {}).get('count', '—')} | — |")
    add(f"| 高峰进程数 | {((py.get('peak') or {}).get('snapshot') or {}).get('count', '—')} | "
        f"{((go.get('peak') or {}).get('snapshot') or {}).get('count', '—')} | — |")
    add(f"| 高峰采样数（{SAMPLE_INTERVAL_SECONDS}s 基础间隔 + ffmpeg 阶段 {FFMPEG_SAMPLE_INTERVAL_SECONDS}s） | {(py.get('peak') or {}).get('samples', '—')} | "
        f"{(go.get('peak') or {}).get('samples', '—')} | — |")
    add(f"| 冷启动到 /health 200（ms） | {py.get('start_ms', '—')} | {go.get('start_ms', '—')} | — |")
    add('')

    # --- workload results
    add('### 2. 负载步骤与结果（两栈同一组 HTTP 调用）')
    add('')
    add('| 步骤 | Python | Go |')
    add('| --- | --- | --- |')
    def phase_cell(entry, key):
        phase = (entry.get('phases') or {}).get(key) or {}
        if key == 'scan':
            return f"{phase.get('status') or '—'} · {fmt_seconds(phase.get('seconds'))} · 创建子任务 {phase.get('created_tasks', '—')}"
        if key == 'scrape':
            return (f"{phase.get('status') or '—'} · {fmt_seconds(phase.get('seconds'))} · "
                    f"子任务 {phase.get('children', '—')} 个（`{phase.get('child_id') or '—'}`）")
        if key == 'stills':
            body = phase.get('body') if isinstance(phase.get('body'), dict) else {}
            return (f"HTTP {phase.get('status_code', '—')} · {fmt_seconds(phase.get('seconds'))} · "
                    f"generated={body.get('generated', '—')} reused={body.get('reused', '—')} count={body.get('count', '—')}"
                    + (f" · {body.get('message')}" if body.get('message') else ''))
        if key == 'preview':
            return (f"{phase.get('status') or '—'} · {fmt_seconds(phase.get('seconds'))} · "
                    f"frames {phase.get('frames_done', '—')}/{phase.get('frames_total', '—')}"
                    + (f" · {phase.get('error')}" if phase.get('error') else ''))
        return '—'
    add(f"| ① 本地 scan（1000 部，已刮削） | {phase_cell(py, 'scan')} | {phase_cell(go, 'scan')} |")
    add(f"| ② scrape（`python -m javsp` + 人工验证浏览器） | {phase_cell(py, 'scrape')} | {phase_cell(go, 'scrape')} |")
    add(f"| ③ stills（ffmpeg 抽帧） | {phase_cell(py, 'stills')} | {phase_cell(go, 'stills')} |")
    add(f"| ④ preview（ffmpeg 拼图） | {phase_cell(py, 'preview')} | {phase_cell(go, 'preview')} |")
    add('')

    # --- role coverage / assertions
    add('### 3. 子进程角色覆盖与断言')
    add('')
    add('| 角色 | Python 是否观测到 | Go 是否观测到 | 说明 |')
    add('| --- | :---: | :---: | --- |')
    py_obs = set(py.get('observed_roles') or [])
    go_obs = set(go.get('observed_roles') or [])
    for role in ROLE_ORDER:
        if role in ('python-other', 'other'):
            continue
        add(f"| {ROLE_LABELS.get(role, role)} | {'✅' if role in py_obs else '—'} | "
            f"{'✅' if role in go_obs else '—'} | `{role}` |")
    add('')
    def checks_cell(entry):
        checks = entry.get('checks') or {}
        if not checks:
            return '—'
        failed = [name for name, passed in checks.items() if not passed]
        return '全部通过' if not failed else '失败: ' + ', '.join(failed)
    add(f"- Python 断言：{checks_cell(py)}")
    add(f"- Go 断言：{checks_cell(go)}")
    add(f"- 本地 mock 站点请求计数（challenge/page/image）：Python `{py.get('mock_site')}`；Go `{go.get('mock_site')}`")
    add('')

    # --- idle breakdown
    add('### 4. 空闲逐进程明细（启动 + 登录 + 暂停 + 静默后）')
    add('')
    for stack, entry in (('Python', py), ('Go', go)):
        snapshot = (entry.get('idle') or {}).get('snapshot') or {}
        add(f"**{stack}** 空闲合计 **{fmt_mib((entry.get('idle') or {}).get('median_total'))} MiB**"
            f"（{snapshot.get('count', 0)} 个进程，采样 {', '.join(fmt_mib(v) + ' MiB' for v in (entry.get('idle') or {}).get('samples') or [])}）")
        add('')
        add('| 角色 | comm | PID | PPID | RSS (MiB) | HWM (MiB) | 命令行 |')
        add('| --- | --- | ---: | ---: | ---: | ---: | --- |')
        lines.extend(_process_rows(snapshot.get('processes') or []))
        add('')

    # --- peak breakdown
    add('### 5. 高峰逐进程明细（树 RSS 最大采样时刻的快照）')
    add('')
    for stack, entry in (('Python', py), ('Go', go)):
        snapshot = (entry.get('peak') or {}).get('snapshot') or {}
        add(f"**{stack}** 高峰合计 **{fmt_mib((entry.get('peak') or {}).get('total'))} MiB**"
            f"（{snapshot.get('count', 0)} 个进程，采样 {(entry.get('peak') or {}).get('samples', 0)} 次，窗口 "
            f"{fmt_seconds((entry.get('peak') or {}).get('duration_seconds'))}）")
        add('')
        add('| 角色 | comm | PID | PPID | RSS (MiB) | HWM (MiB) | 命令行 |')
        add('| --- | --- | ---: | ---: | ---: | ---: | --- |')
        lines.extend(_process_rows(snapshot.get('processes') or []))
        add('')

    # --- role peaks
    add('### 6. 各角色高峰 RSS（0.2s 采样窗口内每个角色取最大）')
    add('')
    add('| 角色 | Python (MiB) | Go (MiB) | 说明 |')
    add('| --- | ---: | ---: | --- |')
    py_roles = py.get('role_peaks') or {}
    go_roles = go.get('role_peaks') or {}
    role_notes = {
        'main': 'Python = uvicorn 主进程（内含 browser_manager）；Go = javsp-go 二进制',
        'desktop-supervisor': '两栈相同：`python -m javsp_web.browser_manager --desktop-supervisor`',
        'browser-bridge': '仅 Go：`python scripts/go_browser_bridge.py`（人工验证会话仍在 Python）',
        'javsp-worker': '两栈相同：任务队列 spawn 的 `python -m javsp -c …`',
        'chromedriver': '两栈相同：人工验证会话的 ChromeDriver（reaper 包装）',
        'browser-reaper': '两栈相同：`python -m javsp_web.browser_reaper` 子收割进程',
        'chromium': '两栈相同：Chromium/Chrome 主进程 + renderer/GPU/zygote 助手',
        'xvfb': '两栈相同：desktop-supervisor 启动的 Xvfb',
        'x11vnc': '两栈相同：仅打开远程桌面时启动（基准不打开）',
        'ffmpeg': '两栈相同：stills/preview 抽帧 + 拼图',
        'ffprobe': '两栈相同：stills/preview 时长/流探测',
        'python-other': '其它 Python 进程',
        'other': '其它进程',
    }
    for role in ROLE_ORDER:
        if role not in py_roles and role not in go_roles:
            continue
        add(f"| {ROLE_LABELS.get(role, role)} | {fmt_mib(py_roles.get(role))} | {fmt_mib(go_roles.get(role))} | "
            f"{role_notes.get(role, '')} |")
    add('')

    # --- caveats
    add('### 7. 口径与边界')
    add('')
    add('- **进程树口径**：`/proc/<pid>/stat` + `/proc/<pid>/status` 遍历；栈成员 = 已启动的栈根进程（桌面守护 / 桥 / 主服务）'
        '+ 它们按 PGID 的进程组成员 + 所有按 PPID 的子孙进程（递归，覆盖 `browser_reaper` 用 `start_new_session` 另起的 '
        'ChromeDriver/Chromium）；排除基准进程自身；跳过僵尸进程。基础每 0.2s 采样一次（stills/preview 的 ffmpeg 阶段提速到 0.05s 以捕获短命子进程），取树内进程 VmRSS 之和。')
    add('- **RSS 合计会重复计入共享页**（Chromium 多进程共享库/内存、fork 后 Python 共享页）；这是"整棵树 RSS 合计"的固有口径'
        '（与 PSS 不同），绝对值偏保守；同一 run 内两栈对比可比，报告同时给出每进程 RSS 与 VmHWM 便于复核。')
    add('- **两栈进程构成如实对齐容器入口**：Python 栈 = `browser_manager --desktop-supervisor` + `uvicorn javsp_web.server:app`'
        '（浏览器会话在主进程内，无桥）；Go 栈 = 同一桌面守护 + `scripts/go_browser_bridge.py` + `javsp-go`（人工验证会话仍由 '
        'Python 桥拥有，对应 `docker-entrypoint-go.sh`）。因此 Go 树天然多一个 Python 桥进程；两栈的 Xvfb、Chromium、ChromeDriver、'
        '`python -m javsp`、ffmpeg/ffprobe 子进程完全相同。')
    add('- **负载一致性**：两栈在同一 runner、同一夹具副本、同一随机端口先后跑；负载完全由 HTTP API 驱动且不依赖外网：'
        '① 1000 部已刮削夹具的本地 scan（不产生子任务）；② 1 部 `FC2-PPV-1234567.mp4` 的 scrape 任务，mock 站点对普通 HTTP '
        '返回 Cloudflare 形态挑战页（`Just a moment...`），`python -m javsp` 因此走人工验证路径打开 Chromium 会话，'
        'Chromium 请求（带 `Sec-Fetch-Mode`）获得正常影片页后返回；③ `stills/generate`（ffmpeg 抽帧）；④ `/preview`（ffmpeg 拼图）。')
    add('- **浏览器环境**：两栈均设 `JAVSP_GOOGLE_BROWSER_VNC=1`（有头 Chromium 跑在 Xvfb 上）、`JAVSP_BROWSER_UC=0`'
        '（跳过 undetected-chromedriver 的二进制补丁副本，Runner 上直接使用系统 Chrome/Chromium + 配套 ChromeDriver，两栈一致），'
        '`JAVSP_GOOGLE_CHROMIUM`/`JAVSP_GOOGLE_CHROMEDRIVER` 指向 CI 实际解析到的二进制并在上表记录版本；'
        '`network.manual_browser_timeout=60`、`retry=1`、`timeout=PT10S`、`sleep_after_scraping=PT0S`、`move_files=false`、'
        '`download_subtitles=false` 等预设项两栈完全相同。')
    add('- **不覆盖的进程**：浏览器进程/ffmpeg 子进程在两栈是同一份实现（Python），它们的绝对内存由 Chromium/ffmpeg 版本决定；'
        '本表的价值是把"主服务 + 全部子进程"作为一个整体对比，并如实列出两栈各自因架构差异多/少的进程（Go 的浏览器桥）。')
    add('- **高峰组成的解读**：整棵树的高峰主要来自 Chromium 子树（约 1.1–1.2 GiB，renderer/GPU/zygote 助手），两栈运行的是同一份 '
        'Chromium + 相同页面；Chrome 自身分配的 run-to-run 波动（数十 MiB）与两栈差异同量级，因此同时给出"不含 Chromium/ChromeDriver"的'
        '高峰合计（主服务 + 桥 + javsp 子进程 + 桌面守护/Xvfb + reaper + ffmpeg + 其它）用于隔离语言/架构差异。')
    add('- **时间窗口差异**：两栈顺序运行，Runner 上后台系统进程与页缓存状态会有抖动；结论以同 run 内相对对照 + 倍数为主。')
    add('')
    return '\n'.join(lines) + '\n'


def environment_document(runner_spec_path: Path | None, browser: dict, go_version: str | None,
                         repo: Path) -> dict:
    doc = perf.environment_document(runner_spec_path)
    runner_spec = doc.get('runner_spec') or {}

    def version(cmd):
        try:
            done = subprocess.run(cmd, capture_output=True, text=True, timeout=15, check=False)
        except (OSError, subprocess.SubprocessError):
            return None
        lines = [line.strip() for line in (done.stdout or done.stderr or '').splitlines() if line.strip()]
        return lines[0][:120] if lines else None
    doc.update({
        'python': sys.version.split()[0],
        'ffmpeg': version(['ffmpeg', '-version']),
        'xvfb': shutil.which('Xvfb'),
        'go': runner_spec.get('go') or go_version,
        'browser': browser,
        'browser_env': {
            'javsp_browser_uc': '0',
            'javsp_google_browser_vnc': '1',
        },
        'repo_version': (repo / 'VERSION').read_text(encoding='utf-8').strip()
        if (repo / 'VERSION').is_file() else None,
    })
    return doc


# --------------------------------------------------------------------------- orchestration

def run_benchmark(args) -> tuple[dict, int]:
    fixtures = args.fixtures.resolve()
    manifest_path = fixtures / 'manifest.json'
    try:
        manifest = json.loads(manifest_path.read_text(encoding='utf-8'))
    except (OSError, ValueError) as exc:
        raise SystemExit(f'cannot read fixture manifest {manifest_path}: {exc}') from exc
    sizes = args.sizes or sorted(int(key) for key in (manifest.get('sizes') or {}))
    if not sizes:
        raise SystemExit('fixture manifest has no sizes')
    size = str(sizes[0])
    entry = (manifest.get('sizes') or {}).get(size)
    if not entry:
        raise SystemExit(f'fixture size {size} missing from {manifest_path}')
    if not Path(fixtures / entry['data_dir']).is_dir():
        raise SystemExit(f'fixture data dir missing: {fixtures / entry["data_dir"]}')
    if not Path(fixtures / entry['media_dir']).is_dir():
        raise SystemExit(f'fixture media dir missing: {fixtures / entry["media_dir"]}')
    if not sys.platform.startswith('linux') or not Path('/proc/self/stat').exists():
        raise SystemExit('bench_tree_memory.py reads /proc and therefore only runs on Linux (use --self-test locally)')

    work_dir = args.work_dir.resolve() if args.work_dir else Path(tempfile.mkdtemp(prefix='javsp-tree-'))
    work_dir.mkdir(parents=True, exist_ok=True)
    with contextlib.suppress(OSError):
        Path('/tmp/.X11-unix').mkdir(parents=True, exist_ok=True)
    logs_dir = args.log_dir.resolve() if args.log_dir else work_dir / 'logs'
    logs_dir.mkdir(parents=True, exist_ok=True)
    go_binary = args.go_binary.resolve() if args.go_binary else None
    stacks = [part.strip() for part in args.stacks.split(',') if part.strip()]
    if 'go' in stacks and (go_binary is None or not go_binary.is_file()):
        raise SystemExit(f'--go-binary must point at an existing binary for the go stack: {go_binary}')
    version = ''
    with contextlib.suppress(OSError):
        version = (ROOT / 'VERSION').read_text(encoding='utf-8').strip()

    browser = browser_binaries()
    if not browser.get('chrome') or not browser.get('chromedriver'):
        raise SystemExit(f'Chromium/Chrome + ChromeDriver are required for the manual-browser load: {browser}')
    if not browser.get('ffmpeg'):
        raise SystemExit('ffmpeg is required for the fixture video/stills/preview load')
    video_source = make_shared_video(work_dir / 'shared' / f'{VIDEO_CODE}.mp4')
    mock_site = MockSite(make_site_images())
    go_version = None
    if go_binary and go_binary.is_file():
        with contextlib.suppress(OSError, subprocess.SubprocessError, IndexError):
            usage = subprocess.run([str(go_binary), '-h'], capture_output=True, text=True,
                                   timeout=10, check=False).stderr
            go_version = next(line for line in usage.splitlines() if line.strip())

    results = {}
    failed = False
    display_base = args.display_base
    port = args.port or perf.free_port()
    try:
        for index, stack in enumerate(stacks):
            display = f':{display_base - (index % 4)}'
            print(f'[tree] running stack={stack} port={port} display={display}', file=sys.stderr, flush=True)
            entry_result = measure_stack(
                stack, fixtures_manifest_entry=entry, fixtures_root=fixtures,
                go_binary=go_binary, python=args.python, repo=ROOT,
                work_dir=work_dir, logs_dir=logs_dir, display=display, port=port,
                video_source=video_source, mock_site=mock_site, version=version,
            )
            results[stack] = entry_result
            if not entry_result.get('ok'):
                failed = True
            print(f"[tree] finished stack={stack} ok={entry_result.get('ok')} "
                  f"idle={fmt_mib((entry_result.get('idle') or {}).get('median_total'))}MiB "
                  f"peak={fmt_mib((entry_result.get('peak') or {}).get('total'))}MiB "
                  f"errors={entry_result.get('errors')}", file=sys.stderr, flush=True)
            time.sleep(1.0)
    finally:
        mock_site.close()

    document = {
        'schema': 1,
        'item': '189-B11',
        'generated_at': perf.iso_utc(),
        'stack_order': stacks,
        'environment': environment_document(args.runner_spec, browser, go_version, ROOT),
        'fixture': {
            'size': int(size),
            'media_dir': entry.get('media_dir'),
            'data_dir': entry.get('data_dir'),
            'films': entry.get('films'),
            'media_files': entry.get('media_files'),
            'media_tree_sha256': entry.get('media_tree_sha256'),
            'data_tree_sha256': entry.get('data_tree_sha256'),
            'video': f'{VIDEO_CODE}.mp4',
            'video_seconds': VIDEO_DURATION_SECONDS,
            'manifest_generator_sha256': manifest.get('generator_sha256'),
        },
        'method': {
            'sample_interval_seconds': SAMPLE_INTERVAL_SECONDS,
            'idle_settle_seconds': IDLE_SETTLE_SECONDS,
            'idle_samples': IDLE_SAMPLES,
            'stills_count': STILLS_COUNT,
            'preview_columns': PREVIEW_COLUMNS,
            'port': port,
            'display_base': display_base,
            'stacks': stacks,
            'bullets': [
                '同一 runner 内按顺序启动两栈（同端口、先退出并确认端口释放）；两栈使用同一夹具副本与同一 loopback mock 站点，全程不访问外网。',
                '进程树 = 桌面守护 + 桥(仅 Go) + 主服务 的进程组成员及其全部子孙进程；每 0.2s 采样 `/proc` VmRSS 求和并记录逐进程明细。',
                ('空闲 = 启动到 /health 200 + 登录 + 暂停图搜 + /proc CPU 静默 + 静默 5s 后 3 次采样的中位数；'
                 '高峰 = 负载窗口内树合计最大采样（0.2s 间隔，stills/preview 的 ffmpeg 阶段提速到 0.05s）。'),
                '负载：① 1000 部夹具 scan（已刮削，0 子任务）；② 1 部 FC2 影片 scrape（mock 站点挑战 → 人工验证浏览器会话 → 正常影片页）；③ stills/generate（ffmpeg 抽帧）；④ /preview（ffmpeg 拼图并轮询到 done）。',
                '两栈浏览器环境一致：有头 Chromium 跑在 Xvfb 上（JAVSP_GOOGLE_BROWSER_VNC=1），JAVSP_BROWSER_UC=0；二进制路径/版本记录在环境段。',
                ('本轮 Go 构建包含 go/internal/tasks/queue.go 的 sidecar env parity 修复（缺键时 JAVSP_WEB_DISABLED_BUILT_INS 恒为 JSON 数组、'
                 'PYTHONPATH 含仓库根）；夹具不再写 `crawler-settings.json` 种子、栈环境不再注入 `PYTHONPATH`，'
                 '两栈按默认状态执行（修复前后对照见报告 §10）。'),
                ('B10（目录级 stat 快照缓存 + 抽帧任务级 VAAPI 批量）已在本轮 Go 构建内；本夹具为每片独立目录（JavSP 默认布局），'
                 '每片仍需一次新鲜度 stat，stat 缓存收益主要体现在共享目录大库布局；本表按布局说明，不把跨布局收益计入。'),
            ],
        },
        'results': results,
        'comparison': compare_stacks(results),
        'command': ' '.join(sys.argv),
    }
    if args.json_path:
        args.json_path.parent.mkdir(parents=True, exist_ok=True)
        args.json_path.write_text(json.dumps(document, ensure_ascii=False, indent=2) + '\n',
                                  encoding='utf-8')
    markdown = render_markdown(document)
    if args.report:
        args.report.parent.mkdir(parents=True, exist_ok=True)
        args.report.write_text(markdown, encoding='utf-8')
    print(markdown)
    return document, (1 if failed else 0)


# --------------------------------------------------------------------------- self-test

def self_test() -> int:
    failures = []

    def check(name, condition, detail=''):
        if condition:
            print(f'self-test ok   {name}')
        else:
            failures.append(name)
            print(f'self-test FAIL {name}: {detail}')

    # 1. role classification
    cases = [
        ('python3', 'python -m uvicorn javsp_web.server:app --host 127.0.0.1 --port 8090', 'main'),
        ('javsp-go', '/tmp/javsp-go -data-dir /tmp/data -web-dir web', 'main'),
        ('python3', 'python -m javsp_web.browser_manager --desktop-supervisor', 'desktop-supervisor'),
        ('python3', 'python scripts/go_browser_bridge.py', 'browser-bridge'),
        ('python3', 'python -m javsp -c /tmp/task.yml', 'javsp-worker'),
        ('python3', 'python -m javsp_web.browser_reaper -- /usr/bin/chromedriver --port=9515', 'browser-reaper'),
        ('chromedriver', '/usr/bin/chromedriver --port=9515', 'chromedriver'),
        ('chrome', '/opt/google/chrome/chrome --type=renderer --lang=zh-CN', 'chromium'),
        ('Xvfb', 'Xvfb :97 -screen 0 1440x900x24 -ac', 'xvfb'),
        ('ffmpeg', 'ffmpeg -ss 3 -i in.mp4 out.jpg', 'ffmpeg'),
        ('ffprobe', 'ffprobe -v error -print_format json in.mp4', 'ffprobe'),
    ]
    for comm, cmdline, expected in cases:
        role, _detail = classify_role(comm, cmdline)
        check(f'role {expected} <- {cmdline[:48]}', role == expected, f'got {role}')

    # 2. tree membership across PGID boundary + descendant of a new session
    table = {
        10: {'pid': 10, 'ppid': 1, 'pgrp': 10, 'comm': 'python3', 'rss': 100, 'hwm': 120, 'cmdline': 'desktop'},
        11: {'pid': 11, 'ppid': 10, 'pgrp': 10, 'comm': 'Xvfb', 'rss': 50, 'hwm': 60, 'cmdline': 'Xvfb :97'},
        20: {'pid': 20, 'ppid': 1, 'pgrp': 10, 'comm': 'javsp-go', 'rss': 300, 'hwm': 400, 'cmdline': 'javsp-go'},
        21: {'pid': 21, 'ppid': 20, 'pgrp': 20, 'comm': 'python3', 'rss': 200, 'hwm': 250, 'cmdline': 'python -m javsp -c x'},
        22: {'pid': 22, 'ppid': 21, 'pgrp': 22, 'comm': 'chromedriver', 'rss': 70, 'hwm': 90, 'cmdline': 'chromedriver'},
        23: {'pid': 23, 'ppid': 22, 'pgrp': 22, 'comm': 'chrome', 'rss': 500, 'hwm': 520, 'cmdline': 'chrome --type=browser'},
        99: {'pid': 99, 'ppid': 1, 'pgrp': 99, 'comm': 'python3', 'rss': 999, 'hwm': 999, 'cmdline': 'unrelated'},
    }
    members = tree_members(table, [10, 20], [10], exclude=(os.getpid(),))
    check('tree includes process-group member + descendants across new sessions',
          members == {10, 11, 20, 21, 22, 23}, f'got {sorted(members)}')
    check('tree excludes unrelated processes', 99 not in members)
    snapshot = capture_tree([10, 20], [10], table=table)
    check('tree RSS sum matches members', snapshot['total'] == 100 + 50 + 300 + 200 + 70 + 500,
          f"got {snapshot['total']}")
    check('roles aggregated', snapshot['roles'].get('chromium') == 500 and snapshot['roles'].get('xvfb') == 50,
          f"got {snapshot['roles']}")

    # 3. mock site: challenge for plain HTTP, clean page for browser navigation
    site = MockSite(make_site_images())
    try:
        import http.client as http_client
        def fetch(path, headers=None):
            connection = http_client.HTTPConnection('127.0.0.1', site.port, timeout=5)
            connection.request('GET', path, headers=headers or {})
            response = connection.getresponse()
            body = response.read()
            connection.close()
            return response.status, body
        status, body = fetch(f'/search/{VIDEO_CODE}', headers={'User-Agent': 'python-requests/2'})
        check('plain request gets Cloudflare-like challenge',
              status == 403 and b'Just a moment' in body and b'/cdn-cgi/challenge-platform/' in body,
              f'status={status} body={body[:80]!r}')
        status, body = fetch(f'/search/{VIDEO_CODE}', headers={'Sec-Fetch-Mode': 'navigate'})
        text = body.decode('utf-8')
        check('browser navigation gets movie page',
              status == 200 and VIDEO_CODE in text and 'Just a moment' not in text,
              f'status={status} body={text[:80]!r}')
        status, body = fetch('/img/poster.jpg')
        check('image endpoint serves JPEG', status == 200 and body[:2] == b'\xff\xd8', f'status={status}')
        check('mock site counters', site.snapshot().get('challenge') == 1 and site.snapshot().get('page') == 1,
              f'got {site.snapshot()}')

        # 4. crawler source template renders and is valid Python with parse_data
        source = CRAWLER_SOURCE.format(base_url=site.base_url)
        compile(source, f'{CRAWLER_NAME}.py', 'exec')
        check('crawler source defines parse_data', 'def parse_data(movie):' in source)
        check('crawler source embeds mock base url', site.base_url in source)

        # 5. report rendering with synthetic document
        synthetic = {
            'generated_at': perf.iso_utc(), 'stack_order': ['python', 'go'],
            'environment': {'python': '3.12.0', 'go': 'go1.22', 'browser': {}},
            'fixture': {'size': 1000, 'media_dir': 'media-1000'},
            'results': {
                'python': {
                    'ok': True, 'start_ms': 800.0, 'observed_roles': ['main', 'xvfb', 'chromium'],
                    'idle': {'median_total': 120 * 1048576, 'samples': [120 * 1048576],
                             'snapshot': {'count': 2, 'processes': [
                                 {'role': 'main', 'comm': 'python3', 'pid': 1, 'ppid': 0,
                                  'rss': 100 * 1048576, 'hwm': 110 * 1048576, 'cmdline': 'uvicorn'},
                             ]}},
                    'peak': {'total': 400 * 1048576, 'samples': 10, 'duration_seconds': 2.0,
                             'snapshot': {'count': 3, 'processes': [
                                 {'role': 'chromium', 'detail': 'browser', 'comm': 'chrome', 'pid': 3, 'ppid': 2,
                                  'rss': 200 * 1048576, 'hwm': 210 * 1048576, 'cmdline': 'chrome --type=browser'},
                             ]}},
                    'role_peaks': {'main': 100 * 1048576, 'chromium': 200 * 1048576},
                    'phases': {'scan': {'status': 'succeeded', 'seconds': 1.0, 'created_tasks': 0},
                               'scrape': {'status': 'succeeded', 'seconds': 2.0, 'children': 1, 'child_id': 'abc'},
                               'stills': {'status_code': 200, 'seconds': 1.0, 'body': {'ok': True, 'generated': 4}},
                               'preview': {'status': 'done', 'seconds': 1.0, 'frames_done': 8, 'frames_total': 8}},
                    'checks': {'scan_succeeded': True}, 'mock_site': {'challenge': 1, 'page': 1, 'image': 4},
                },
                'go': {
                    'ok': True, 'start_ms': 20.0, 'observed_roles': ['main', 'browser-bridge', 'xvfb', 'chromium'],
                    'idle': {'median_total': 80 * 1048576, 'samples': [80 * 1048576],
                             'snapshot': {'count': 2, 'processes': []}},
                    'peak': {'total': 350 * 1048576, 'samples': 10, 'duration_seconds': 2.0,
                             'snapshot': {'count': 3, 'processes': []}},
                    'role_peaks': {'main': 40 * 1048576, 'browser-bridge': 60 * 1048576},
                    'phases': {'scan': {'status': 'succeeded', 'seconds': 0.5, 'created_tasks': 0},
                               'scrape': {'status': 'succeeded', 'seconds': 1.5, 'children': 1, 'child_id': 'def'},
                               'stills': {'status_code': 200, 'seconds': 0.8, 'body': {'ok': True, 'generated': 4}},
                               'preview': {'status': 'done', 'seconds': 0.8, 'frames_done': 8, 'frames_total': 8}},
                    'checks': {'scan_succeeded': True}, 'mock_site': {'challenge': 1, 'page': 1, 'image': 4},
                },
            },
        }
        synthetic['comparison'] = compare_stacks(synthetic['results'])
        markdown = render_markdown(synthetic)
        check('markdown has headline table', '| 空闲树 RSS 合计（MiB） |' in markdown
              and '| 高峰树 RSS 合计（MiB） |' in markdown)
        check('markdown lists per-process breakdown', '`chrome --type=browser`' in markdown)
        check('markdown lists role coverage', 'Python 浏览器桥 (go_browser_bridge.py)' in markdown)
        check('markdown has caveats section', '### 7. 口径与边界' in markdown)
        check('delta computed', synthetic['comparison']['delta']['idle_pct'] == 33.3,
              f"got {synthetic['comparison']['delta']}")
    finally:
        site.close()

    if failures:
        print(f'self-test: {len(failures)} failure(s): {failures}', file=sys.stderr)
        return 1
    print('self-test: all checks passed')
    return 0


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--fixtures', type=Path, help='fixture root from gen_perf_fixture.py')
    parser.add_argument('--sizes', type=int, nargs='+', default=None, help='fixture sizes (default: manifest)')
    parser.add_argument('--go-binary', type=Path, help='path to the built javsp-go binary')
    parser.add_argument('--python', default=sys.executable, help='python interpreter for the servers/bridge')
    parser.add_argument('--work-dir', type=Path, default=None)
    parser.add_argument('--log-dir', type=Path, default=None)
    parser.add_argument('--report', type=Path, help='write Markdown report')
    parser.add_argument('--json', type=Path, dest='json_path', help='write JSON report')
    parser.add_argument('--runner-spec', type=Path, help='JSON runner specification (same shape as B8)')
    parser.add_argument('--stacks', default='python,go')
    parser.add_argument('--port', type=int, default=None, help='loopback port reused sequentially (default: free)')
    parser.add_argument('--display-base', type=int, default=97, help='first X display number (:97, :96, …)')
    parser.add_argument('--self-test', action='store_true', help='run internal checks (works on any OS)')
    args = parser.parse_args(argv)
    if args.self_test:
        return self_test()
    if not args.fixtures:
        raise SystemExit('--fixtures is required (or use --self-test)')
    _, exit_code = run_benchmark(args)
    return exit_code


if __name__ == '__main__':
    raise SystemExit(main())
