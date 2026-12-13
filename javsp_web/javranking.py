"""JavRanking public Markdown boards.

Upstream reference: InkiChang/sakuramedia_javranking v1.3.2
(commit b7640cc3732e0cca8a1eb930b17e8fdae6c481c4).  The public Markdown pages
declare the board slug, rank, catalogue number and video link.  Each board's
HTML page embeds the film cards as JSON with the public cover URL; the awarded
board only publishes video IDs, so its detail pages carry both the catalogue
number and the cover.

Only numbers, titles and public cover URLs are read here.  Organising,
downloading and metadata completion stay in the existing task pipeline.
"""
from datetime import UTC, datetime
from html.parser import HTMLParser
import json
from pathlib import Path
import re
import unicodedata
from threading import RLock
from concurrent.futures import ThreadPoolExecutor, as_completed
import time
from urllib.parse import urlsplit
from uuid import uuid4

from croniter import croniter
import requests

from . import storage
from .timeutils import local_now

SITE = 'https://javranking.cc/zh-hans/'
BASE = SITE + 'rankings/'
INDEX_URL = BASE + 'index.md'
# Site-level Hall of Fame page: /zh-hans/most-awarded-videos (not /rankings/*).
AWARDED = 'most-awarded-videos'
TOP_COUNT = 100
PERIOD = 'all'
DEFAULT_CRON = '20 4 * * 1'
DETAIL_DELAY = 0.35
DETAIL_WORKERS = 6
LIMIT = 2 * 1024 * 1024
USER_AGENT = 'JavSP-Web-JavRanking/1.0'
# The directory publishes one board per month as dmm-monthly-YYYY-MM.
MONTHLY_SOURCE = 'javranking_dmm_monthly'
MONTHLY_BOARD = 'dmm_monthly'
MONTHLY_NAME = 'JavRanking · DMM 月度热销'
MONTHLY_MIN_ITEMS = 80
MONTHS_TTL = 3600
_MONTH = re.compile(r'(\d{4})-(\d{2})', re.ASCII)
_MONTH_LINK = re.compile(r'dmm-monthly-(\d{4})-(\d{2})\.md', re.ASCII)

# Slugs, sizes and ordering come from the upstream plugin source; the source
# IDs follow this repository's `javranking_<list>` convention.
BOARDS = (
    {'list': 'dmm_weekly', 'slug': 'dmm-weekly', 'name': 'DMM 本周热销',
     'title': 'JavRanking · DMM 本周热销', 'min_items': 70},
    {'list': 'weekly_hot', 'slug': 'javranking-hottest-top250-weekly', 'name': 'JavRanking 本周热播',
     'title': 'JavRanking · 本周热播', 'min_items': 200},
    {'list': 'javlibrary', 'slug': 'javlibrary-top250', 'name': 'JavLibrary TOP250',
     'title': 'JavRanking · JavLibrary TOP250', 'min_items': 200},
    {'list': 'awarded', 'slug': AWARDED, 'name': '全站神作总榜 TOP 100',
     'title': 'JavRanking · 神作 TOP100', 'min_items': TOP_COUNT},
)
BOARD_BY_SLUG = {board['slug']: board for board in BOARDS}
BOARD_BY_ID = {f'javranking_{board["list"]}': board for board in BOARDS}
SOURCES = tuple({'id': f'javranking_{board["list"]}', 'name': board['title'],
                 'periods': (PERIOD,), 'default_period': PERIOD} for board in BOARDS)
MIN_ITEMS = {board['list']: board['min_items'] for board in BOARDS}

_CODE = re.compile(r'[A-Z0-9][A-Z0-9._+ -]{0,63}', re.ASCII)
_AWARDED_LINK = re.compile(r'^- \[.+\]\(' + re.escape(SITE) + r'videos/([0-9]{1,12})/\)\s*$')
_VIDEO_LINK = re.compile(re.escape(SITE) + r'videos/[0-9]{1,12}/')
_VIDEO_ID = re.compile(r'videos/([0-9]{1,12})/', re.ASCII)
_COVER_HOSTS = ('static.javranking.cc', 'jdbstatic.com')
_COVER_PATH = re.compile(r'/video/cover/[0-9]{1,12}\.(?:webp|jpe?g|png)', re.ASCII)
_JDB_COVER_PATH = re.compile(r'/covers/[A-Za-z0-9._/-]+\.(?:webp|jpe?g|png)', re.ASCII)
_FILMS_JSON = re.compile(r'data-films-json>(.*?)</script>', re.S)
_LD_JSON = re.compile(r'<script[^>]+type="application/ld\+json"[^>]*>(.*?)</script>', re.S | re.I)


class JavRankingError(ValueError):
    """The public board could not be read or failed its sanity checks."""


def source_id(board):
    return board.get('source') or f'javranking_{board["list"]}'


def month_period(value):
    """Return a strict YYYY-MM period, or None for anything else."""
    if not isinstance(value, str):
        return None
    match = _MONTH.fullmatch(value)
    if not match:
        return None
    year, month = int(match[1]), int(match[2])
    if not 2000 <= year <= 2100 or not 1 <= month <= 12:
        return None
    return f'{year:04d}-{month:02d}'


def monthly_slug(period):
    value = month_period(period)
    if not value:
        raise JavRankingError('DMM 月度榜单周期无效')
    return f'dmm-monthly-{value}'


def monthly_from_slug(slug):
    prefix = 'dmm-monthly-'
    return month_period(slug[len(prefix):]) if isinstance(slug, str) and slug.startswith(prefix) else None


def monthly_board(period):
    value = month_period(period)
    if not value:
        raise JavRankingError('DMM 月度榜单周期无效')
    return {'list': MONTHLY_BOARD, 'source': MONTHLY_SOURCE, 'slug': f'dmm-monthly-{value}',
            'name': MONTHLY_NAME, 'min_items': MONTHLY_MIN_ITEMS}


def board_url(board):
    # The awarded board is a site-level page, not one of /rankings/*.
    prefix = SITE if board['list'] == 'awarded' else BASE
    return f'{prefix}{board["slug"]}.md'


def board_page_url(board):
    prefix = SITE if board['list'] == 'awarded' else BASE
    return f'{prefix}{board["slug"]}/'


def parse_month_index(content):
    """Return the published YYYY-MM boards, newest first."""
    if f'Canonical HTML: {BASE}' not in (line.strip() for line in content.splitlines()):
        raise JavRankingError('未收到 JavRanking 榜单目录')
    months = set()
    for match in _MONTH_LINK.finditer(content):
        period = month_period(f'{match[1]}-{match[2]}')
        if period:
            months.add(period)
    if not months:
        raise JavRankingError('JavRanking 目录未列出 DMM 月度榜单')
    return tuple(sorted(months, reverse=True))


class MonthlyCatalog:
    """Discover the published monthly boards without breaking cached periods.

    ``fetch`` is optional: it is supplied by the application, while focused
    tests and older callers can keep the catalog offline. A successful listing
    is persisted so a blocked directory page still advertises every month that
    already has a cached board.
    """

    def __init__(self, path=None, *, fetch=None, clock=time.time, ttl=MONTHS_TTL):
        self.path = Path(path) if path is not None else None
        self.fetch = fetch
        self.clock = clock
        self.ttl = ttl
        self.lock = RLock()
        self._known = None
        self._checked = 0.0

    def _saved(self):
        if self.path is None:
            return (), 0.0
        raw = storage._read_json(self.path, {})
        if not isinstance(raw, dict) or not isinstance(raw.get('months'), list):
            return (), 0.0
        months = tuple(sorted({period for value in raw['months'] if (period := month_period(value))},
                              reverse=True))
        checked = raw.get('timestamp')
        if not isinstance(checked, (int, float)) or isinstance(checked, bool):
            checked = 0.0
        return months, float(checked)

    def _store(self, months, timestamp):
        if self.path is None:
            return
        try:
            storage._write_json(self.path, {'timestamp': timestamp, 'months': list(months)})
        except OSError:
            # A read-only data directory keeps discovery in memory only.
            pass

    def months(self, *, refresh=False):
        with self.lock:
            if self._known is None:
                self._known, self._checked = self._saved()
            now = self.clock()
            if self.fetch is None or (not refresh and now < self._checked + self.ttl):
                return self._known or ()
            try:
                found = fetch_month_index(self.fetch)
            except JavRankingError:
                # Do not retry a blocked directory on every ranking request.
                self._checked = now
                return self._known or ()
            self._known = found
            self._checked = now
            self._store(found, now)
            return found

    @staticmethod
    def latest(months, today=None):
        """Prefer the current calendar month, else the newest published month."""
        if not months:
            return ''
        current = (today or local_now()).strftime('%Y-%m')
        return current if current in months else months[0]


def fetch_month_index(fetch=None):
    return parse_month_index((fetch or fetch_markdown)(INDEX_URL))


def _read_text(url, accept):
    try:
        with requests.get(url, timeout=(4, 10), allow_redirects=False, stream=True,
                          headers={'Accept': accept, 'User-Agent': USER_AGENT}) as response:
            if response.status_code != 200:
                raise JavRankingError(f'JavRanking 返回 HTTP {response.status_code}')
            content_type = response.headers.get('Content-Type', '').lower()
            if accept == 'text/markdown' and 'markdown' not in content_type and 'text/plain' not in content_type:
                raise JavRankingError('JavRanking 未返回 Markdown 页面')
            if accept == 'text/html' and 'text/html' not in content_type:
                raise JavRankingError('JavRanking 未返回影片详情页面')
            content = bytearray()
            for part in response.iter_content(65536):
                content.extend(part)
                if len(content) > LIMIT:
                    raise JavRankingError('JavRanking 响应超出限制')
            return content.decode('utf-8-sig')
    except requests.RequestException as exc:
        host = urlsplit(url).netloc or 'JavRanking'
        raise JavRankingError(f'无法读取 {host}（{type(exc).__name__}）') from exc


def fetch_markdown(url):
    return _read_text(url, 'text/markdown')


def fetch_html(url):
    return _read_text(url, 'text/html')


def cover_url(value):
    """Accept only the public cover files used by the board's own cards."""
    if not isinstance(value, str) or not value:
        return ''
    try:
        parts = urlsplit(value)
    except ValueError:
        return ''
    host = parts.hostname or ''
    if parts.scheme != 'https' or parts.username or parts.password:
        return ''
    if any(host == allowed or host.endswith('.' + allowed) for allowed in _COVER_HOSTS):
        if _COVER_PATH.fullmatch(parts.path) or _JDB_COVER_PATH.fullmatch(parts.path):
            return value
    return ''


def parse_board_covers(content):
    """Map video IDs and catalogue numbers to the covers embedded in a board page.

    The page publishes the same cards as a JSON array.  Video IDs are the
    stable key because some boards publish a number with different leading
    zeros in the table and the cards.  A missing or changed payload only means
    no covers, never a failed board.
    """
    match = _FILMS_JSON.search(content)
    if not match:
        return {}
    try:
        films = json.loads(match.group(1))
    except ValueError:
        return {}
    if not isinstance(films, list):
        return {}
    covers = {}
    for film in films:
        if not isinstance(film, dict):
            continue
        cover = cover_url(film.get('coverUrl'))
        if not cover:
            continue
        video_id = film.get('videoId')
        if isinstance(video_id, int) and not isinstance(video_id, bool) and video_id > 0:
            covers[str(video_id)] = cover
        code = normalize_number(film.get('code'))
        if code:
            covers[code] = cover
    return covers


def _json_ld_cover(content):
    for match in _LD_JSON.finditer(content):
        try:
            data = json.loads(match.group(1))
        except ValueError:
            continue
        stack = [data]
        while stack:
            node = stack.pop()
            if isinstance(node, dict):
                image = node.get('image')
                if isinstance(image, str):
                    cover = cover_url(image)
                    if cover:
                        return cover
                elif isinstance(image, dict):
                    cover = cover_url(image.get('url'))
                    if cover:
                        return cover
                stack.extend(node.values())
            elif isinstance(node, list):
                stack.extend(node)
    return ''


def valid_code(value):
    return isinstance(value, str) and bool(_CODE.fullmatch(value)) and any(char.isdigit() for char in value)


def normalize_number(value):
    """Normalise a board number with the shared discovery identity rules."""
    raw = unicodedata.normalize('NFKC', value).strip().upper() if isinstance(value, str) else ''
    if not valid_code(raw):
        return None
    from .discovery import normalize_code
    return normalize_code(raw) or raw


def parse_table(content, slug):
    """Return ranked rows from one public Markdown board.

    Rows keep the published rank (gaps included).  Duplicate numbers collapse
    to the highest published position.  Missing title/video cells fall back to
    the number and the public board URL instead of dropping the row.
    """
    board = BOARD_BY_SLUG.get(slug)
    if board:
        source = source_id(board)
    elif monthly_from_slug(slug):
        source = MONTHLY_SOURCE
    else:
        source = f'javranking_{slug}'
    lines = content.splitlines()
    canonical = f'Canonical HTML: {BASE}{slug}/'
    if canonical not in (line.strip() for line in lines):
        raise JavRankingError(f'{slug}: 未收到该榜的 Markdown 页面')
    header = next((index for index, line in enumerate(lines)
                   if [cell.strip() for cell in line.strip().strip('|').split('|')][:2] == ['Rank', 'Code']), None)
    if header is None or header + 1 >= len(lines) or \
            not re.match(r'^\|\s*:?-+:?\s*\|', lines[header + 1].strip()):
        raise JavRankingError(f'{slug}: 未找到 Rank / Code 榜单表')
    rows = []
    skipped = 0
    for line in lines[header + 2:]:
        if not line.strip():
            break
        if not line.lstrip().startswith('|'):
            break
        cells = [cell.strip() for cell in line.strip().strip('|').split('|')]
        if len(cells) < 2 or not cells[0].isascii() or not cells[0].isdecimal():
            raise JavRankingError(f'{slug}: 榜单行格式变化')
        rank = int(cells[0])
        if rank < 1:
            raise JavRankingError(f'{slug}: 非法名次')
        code = normalize_number(cells[1])
        if not code:
            # Some DMM products carry a descriptive name instead of an identifier.
            skipped += 1
            continue
        title = cells[2] if len(cells) > 2 and cells[2] else code
        match = _VIDEO_LINK.search(line)
        rows.append({'rank': rank, 'code': code, 'title': title, 'source': source,
                     'source_url': match.group(0) if match else f'{BASE}{slug}/',
                     'cover': '', 'released_at': ''})
    if not rows:
        raise JavRankingError(f'{slug}: 榜单为空，取消更新')
    if skipped * 10 > len(rows) + skipped:
        raise JavRankingError(f'{slug}: 无效番号超过一成，取消更新')
    rows.sort(key=lambda row: row['rank'])
    seen = set()
    result = []
    for row in rows:
        if row['code'] not in seen:
            seen.add(row['code'])
            result.append(row)
    return result


def fetch_board(board, fetch=fetch_markdown, *, minimum=None, cover_fetch=None):
    items = parse_table(fetch(board_url(board)), board['slug'])
    limit = MIN_ITEMS.get(board['list'], 1) if minimum is None else minimum
    if len(items) < limit:
        raise JavRankingError(f'{board["name"]} 仅抓到 {len(items)} 个番号（至少 {limit} 个），拒绝覆盖已有榜单')
    if cover_fetch is not None:
        # Covers are an enhancement: a blocked or changed HTML page must not
        # discard a valid board, so the rows simply keep their empty cover.
        try:
            covers = parse_board_covers(cover_fetch(board_page_url(board)))
        except JavRankingError:
            covers = {}
        for item in items:
            match = _VIDEO_ID.search(item['source_url'])
            item['cover'] = (covers.get(match.group(1), '') if match else '') or covers.get(item['code'], '')
    return items


class VideoCodeParser(HTMLParser):
    def __init__(self):
        super().__init__()
        self.capture = None
        self.codes = []

    def handle_starttag(self, tag, attrs):
        if tag == 'p' and 'video-code' in (dict(attrs).get('class') or '').split():
            self.capture = []

    def handle_data(self, data):
        if self.capture is not None:
            self.capture.append(data)

    def handle_endtag(self, tag):
        if tag == 'p' and self.capture is not None:
            self.codes.append(''.join(self.capture).strip().upper())
            self.capture = None


def parse_video_detail(content):
    """Return the catalogue number and public cover of one awarded detail page."""
    parser = VideoCodeParser()
    parser.feed(content)
    parser.close()
    if len(parser.codes) != 1 or not valid_code(parser.codes[0]):
        raise JavRankingError('神作榜影片详情缺少唯一有效番号，保留旧榜')
    return parser.codes[0], _json_ld_cover(content)


def parse_video_code(content):
    return parse_video_detail(content)[0]


def parse_awarded_ids(content):
    lines = content.splitlines()
    if f'Canonical HTML: {SITE}{AWARDED}/' not in (line.strip() for line in lines):
        raise JavRankingError('未收到全站神作总榜的 Markdown 页面')
    ids = []
    for line in lines:
        match = _AWARDED_LINK.fullmatch(line.strip())
        if match:
            ids.append(match.group(1))
    if len(ids) != TOP_COUNT or len(set(ids)) != TOP_COUNT:
        raise JavRankingError(f'神作榜链接数量异常（{len(ids)} 条），保留旧榜')
    return ids


def _awarded_cache(path):
    """Load video ID -> {code, cover}; legacy caches only stored the code string.

    A legacy entry keeps ``cover=None`` so the next run fetches the cover once,
    while an empty string records a checked page that publishes no cover.
    """
    saved = storage._read_json(path, {}) if path is not None else {}
    if not isinstance(saved, dict):
        return {}
    cache = {}
    for key, value in saved.items():
        if not isinstance(key, str):
            continue
        if isinstance(value, str):
            if valid_code(value):
                cache[key] = {'code': value, 'cover': None}
        elif isinstance(value, dict) and valid_code(value.get('code')):
            cache[key] = {'code': value['code'], 'cover': cover_url(value.get('cover'))}
    return cache


def fetch_awarded_items(fetch_md=fetch_markdown, fetch_detail=fetch_html, cache_path=None,
                        *, sleep=time.sleep):
    """Resolve the awarded board's 100 video IDs through their public detail pages."""
    ids = parse_awarded_ids(fetch_md(f'{SITE}{AWARDED}.md'))
    cache = _awarded_cache(cache_path)
    missing = [key for key in ids if key not in cache or cache[key]['cover'] is None]
    if missing:
        def resolve(key):
            if sleep is not None:
                sleep(DETAIL_DELAY)
            code, cover = parse_video_detail(fetch_detail(f'{SITE}videos/{key}/'))
            return key, {'code': code, 'cover': cover}

        # Bounded parallel requests keep the first sync usable; 6 workers is
        # roughly the same request rate as upstream's 0.35s sequential delay.
        with ThreadPoolExecutor(max_workers=DETAIL_WORKERS,
                                thread_name_prefix='javranking-detail') as pool:
            futures = [pool.submit(resolve, key) for key in missing]
            for future in as_completed(futures):
                key, entry = future.result()
                cache[key] = entry
                if cache_path is not None:
                    try:
                        storage._write_json(cache_path, cache)
                    except OSError:
                        # Same fallback as upstream: keep this run in memory when
                        # the plugin/data directory is not writable.
                        cache_path = None
    items = []
    seen = set()
    for rank, key in enumerate(ids, 1):
        entry = cache[key]
        code = normalize_number(entry['code'])
        if not code:
            raise JavRankingError(f'神作榜影片 {key} 的番号无效，保留旧榜')
        if code in seen:
            raise JavRankingError('神作榜番号有重复，保留旧榜')
        seen.add(code)
        items.append({'rank': rank, 'code': code, 'title': code, 'source': 'javranking_awarded',
                      'source_url': f'{SITE}videos/{key}/', 'cover': entry['cover'] or '',
                      'released_at': ''})
    limit = MIN_ITEMS['awarded']
    if len(items) < limit:
        raise JavRankingError(f'{BOARD_BY_ID["javranking_awarded"]["name"]} 仅抓到 {len(items)} 个番号'
                              f'（至少 {limit} 个），拒绝覆盖已有榜单')
    return items


def fetch_items(source, period=PERIOD, fetch_md=fetch_markdown, fetch_detail=fetch_html, cache_path=None,
                cover_fetch=None):
    if source == MONTHLY_SOURCE:
        board = monthly_board(period)
        return fetch_board(board, fetch_md, minimum=MONTHLY_MIN_ITEMS, cover_fetch=cover_fetch)
    board = BOARD_BY_ID[source]
    if board['list'] == 'awarded':
        return fetch_awarded_items(fetch_md, fetch_detail, cache_path)
    return fetch_board(board, fetch_md, cover_fetch=cover_fetch)


class JavRankingProvider:
    """Feed contract consumed by the shared RankingCache provider seam."""

    def __init__(self, cache_path=None, *, fetch_md=None, fetch_detail=None, fetch_page=None,
                 months_path=None, months_fetch=None, clock=time.time, months_ttl=MONTHS_TTL):
        self.cache_path = Path(cache_path) if cache_path is not None else None
        self.fetch_md = fetch_md or fetch_markdown
        self.fetch_detail = fetch_detail or fetch_html
        self.fetch_page = fetch_page or fetch_html
        # ``months_fetch`` is opt-in so focused tests never touch the directory.
        self.catalog = MonthlyCatalog(months_path, fetch=months_fetch, clock=clock, ttl=months_ttl)

    def sources(self):
        months = self.catalog.months()
        return (*SOURCES, {'id': MONTHLY_SOURCE, 'name': MONTHLY_NAME, 'periods': months,
                           'default_period': months[0] if months else ''})

    def url(self, source, period):
        if source == MONTHLY_SOURCE:
            return board_page_url(monthly_board(period)) if month_period(period) else ''
        board = BOARD_BY_ID.get(source)
        return board_page_url(board) if board else ''

    def fetch(self, source, period):
        try:
            if source == MONTHLY_SOURCE:
                if period not in self.catalog.months():
                    raise JavRankingError('DMM 月度榜单没有该月份')
                return fetch_items(source, period, self.fetch_md, self.fetch_detail, self.cache_path,
                                   self.fetch_page)
            return fetch_items(source, PERIOD, self.fetch_md, self.fetch_detail, self.cache_path,
                               self.fetch_page)
        except JavRankingError as exc:
            from .discovery import SourceError
            raise SourceError(str(exc)) from exc


class JavRankingSync:
    """Configurable weekly sync compatible with the existing scheduler thread."""

    def __init__(self, path, cache, *, clock=time.time, executor=None, monthly=None):
        self.path = Path(path)
        self.cache = cache
        self.clock = clock
        self.lock = RLock()
        self.executor = executor or ThreadPoolExecutor(max_workers=1, thread_name_prefix='javranking-sync')
        self.monthly = monthly
        self._future = None

    def _read(self):
        raw = storage._read_json(self.path, {})
        return raw if isinstance(raw, dict) else {}

    def _write(self, **changes):
        with self.lock:
            raw = self._read()
            raw.update(changes)
            storage._write_json(self.path, raw)
            return raw

    def settings(self):
        with self.lock:
            raw = self._read()
            future = self._future
            refreshing = bool(future is not None and not future.done())
        enabled = bool(raw.get('enabled', False))
        cron = str(raw.get('cron') or DEFAULT_CRON)
        next_run = None
        if enabled and croniter.is_valid(cron):
            try:
                next_run = croniter(cron, local_now()).get_next(datetime).isoformat(timespec='minutes')
            except (TypeError, ValueError, KeyError):
                next_run = None
        return {'enabled': enabled, 'cron': cron, 'refreshing': refreshing,
                'last_run_key': str(raw.get('last_run_key') or ''),
                'last_run_at': str(raw.get('last_run_at') or '') or None,
                'last_result': str(raw.get('last_result') or ''),
                'last_failed': raw.get('last_failed') if isinstance(raw.get('last_failed'), list) else [],
                'next_run_at': next_run}

    def configure(self, enabled, cron):
        cron = (cron or DEFAULT_CRON).strip()
        if not croniter.is_valid(cron):
            raise ValueError('Cron 表达式无效，请使用标准五段格式，例如：20 4 * * 1')
        self._write(enabled=bool(enabled), cron=cron)
        return self.settings()

    def tick(self, now=None):
        """Submit the four-board refresh once per matching cron minute."""
        now = now or local_now()
        with self.lock:
            raw = self._read()
            if not raw.get('enabled'):
                return None
            cron = str(raw.get('cron') or DEFAULT_CRON)
            try:
                due = croniter.match(cron, now)
            except (TypeError, ValueError, KeyError):
                return None
            if not due:
                return None
            key = now.strftime('%Y-%m-%dT%H:%M')
            if raw.get('last_run_key') == key:
                return None
            if self._future is not None and not self._future.done():
                return None
            raw['last_run_key'] = key
            storage._write_json(self.path, raw)
            self._future = self.executor.submit(self._run, key)
            return self._future

    def refresh_all(self):
        """Start a manual four-board refresh; returns False when one is running."""
        with self.lock:
            if self._future is not None and not self._future.done():
                return False
            self._future = self.executor.submit(self._run, f'manual-{uuid4().hex}')
            return True

    def wait(self, timeout=None):
        with self.lock:
            future = self._future
        return future.result(timeout) if future is not None else None

    def _run(self, key):
        targets = [(source_id(board), PERIOD) for board in BOARDS]
        errors = {}
        if self.monthly is not None:
            months = self.monthly.months(refresh=True)
            period = self.monthly.latest(months)
            if period:
                # The scheduler refreshes one month, never every cached month.
                targets.append((MONTHLY_SOURCE, period))
            else:
                errors[MONTHLY_SOURCE] = 'JavRanking 目录未列出 DMM 月度榜单'
        results = {}
        for source, period in targets:
            try:
                chart = self.cache.get(source, period, refresh=True)
            except Exception as exc:  # noqa: BLE001 - one board must not stop the others
                errors[source] = str(exc) or exc.__class__.__name__
            else:
                results[source] = {'items': len(chart.get('items') or []),
                                   'stale': bool(chart.get('stale')),
                                   'error': chart.get('error') or ''}
        summary = f'已刷新 {len(results)}/{len(targets)} 个榜单'
        if errors:
            summary += '；失败：' + '；'.join(f'{key}：{value}' for key, value in errors.items())
        timestamp = datetime.fromtimestamp(self.clock(), UTC).isoformat(timespec='seconds')
        self._write(last_run_at=timestamp, last_result=summary,
                    last_failed=[f'{key}：{value}' for key, value in errors.items()])
        return {'key': key, 'results': results, 'errors': errors, 'message': summary}
