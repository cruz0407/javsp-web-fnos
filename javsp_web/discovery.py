"""Public chart adapters and strict catalog-number matching."""
from datetime import UTC, date, datetime
from pathlib import Path
import re
import threading
import time
import unicodedata
from urllib.parse import urlencode, urljoin, urlsplit

from lxml import etree, html
import requests

from . import javranking, storage
from .sakura_host import PluginError

JAVDB = 'https://javdb.com'
FC2 = 'https://adult.contents.fc2.com'
JAVDATABASE = 'https://www.javdatabase.com'
PERIODS = ('daily', 'weekly', 'monthly')
ACTOR_ID = re.compile(r'[A-Za-z0-9]{2,32}')
SOURCES = (
    {'id': 'javdb', 'name': 'JavDB · 有码', 'periods': PERIODS},
    {'id': 'fc2', 'name': 'FC2 内容市场', 'periods': PERIODS},
) + tuple(javranking.SOURCES)
TTL = 3600


class SourceError(ValueError):
    def __init__(self, message, status=None):
        super().__init__(message)
        self.status = status


class RankingSelectionError(SourceError):
    pass


def normalize_actor_name(value):
    if not isinstance(value, str):
        return ''
    return unicodedata.normalize('NFKC', value).strip()


def normalize_code(value):
    if not isinstance(value, str):
        return None
    value = unicodedata.normalize('NFKC', value).strip().upper()
    match = re.fullmatch(r'FC2[-_ ]*(?:PPV[-_ ]*)?(\d{5,8})', value, re.ASCII)
    if match:
        return 'FC2-' + match[1]
    if value.startswith('FC2'):
        return None
    if re.fullmatch(r'[NK]\d{4}|RED[01]\d{2}|SKY[0-3]\d{2}|EX00[01]\d', value, re.ASCII):
        return value
    match = re.fullmatch(
        r'([A-Z][A-Z0-9]{1,19}|\d{1,4}[A-Z]{2,12}|\d{6}|HEYDOUGA[-_ ]\d{4})[-_ ](\d{1,8}|S\d{2,3}|\d{2,5}Z)',
        value, re.ASCII,
    ) or re.fullmatch(r'([A-Z]{2,20})(\d{1,8})', value, re.ASCII)
    return f'{match[1].replace("_", "-").replace(" ", "-")}-{match[2]}' if match else None


def utc_time(timestamp):
    return datetime.fromtimestamp(timestamp, UTC).isoformat(timespec='seconds')


def fetch_html(url):
    host = urlsplit(url).netloc
    try:
        with requests.get(url, timeout=(4, 8), allow_redirects=False, stream=True,
                          headers={'Accept': 'text/html', 'Accept-Language': 'en,ja;q=0.8'}) as response:
            if response.status_code != 200:
                if response.headers.get('Location') in ('/login', JAVDB + '/login'):
                    raise SourceError(f'{host} 要求登录，当前无法读取公开搜索', response.status_code)
                raise SourceError(f'{host} 返回 HTTP {response.status_code}', response.status_code)
            if 'text/html' not in response.headers.get('Content-Type', '').lower():
                raise SourceError(f'{host} 未返回 HTML')
            content = bytearray()
            for part in response.iter_content(65536):
                content.extend(part)
                if len(content) > 2 * 1024 * 1024:
                    raise SourceError(f'{host} 响应超出限制')
            return content.decode('utf-8', errors='replace')
    except requests.RequestException as exc:
        raise SourceError(f'无法读取 {host}（{type(exc).__name__}）') from exc


def document(content):
    try:
        return html.fromstring(content, parser=html.HTMLParser(encoding='utf-8', no_network=True))
    except (etree.ParserError, ValueError) as exc:
        raise SourceError('来源没有返回可解析的页面') from exc


def has_class(name):
    return f'contains(concat(" ", normalize-space(@class), " "), " {name} ")'


def _safe_cover(base, value, domain):
    if not value:
        return ''
    url = urljoin(base, value)
    try:
        parts = urlsplit(url)
    except ValueError:
        return ''
    host = parts.hostname or ''
    if parts.scheme == 'https' and not parts.username and not parts.password and (host == domain or host.endswith('.' + domain)):
        return url
    return ''


def _unique(rows):
    seen = set()
    result = []
    for row in rows:
        if row['code'] not in seen:
            seen.add(row['code'])
            result.append(row)
    return result


def _source_date(value):
    if re.fullmatch(r'\d{4}-\d{2}-\d{2}', value):
        try:
            return date.fromisoformat(value).isoformat()
        except ValueError:
            pass
    return ''


def _javdb_movies(page, ranked=False):
    rows = []
    for position, card in enumerate(page.xpath(f'//*[{has_class("movie-list")}]/*[{has_class("item")}]'), 1):
        links = card.xpath('./a')
        if not links:
            continue
        link = links[0]
        href = link.get('href', '')
        code = normalize_code(link.xpath(f'normalize-space(.//*[{has_class("video-title")}]/strong)'))
        title = link.get('title', '').strip()
        if not code or not title or not re.fullmatch(r'/v/[A-Za-z0-9]+', href):
            continue
        row = {'code': code, 'title': title, 'source': 'javdb', 'source_url': JAVDB + href,
               'cover': _safe_cover(JAVDB, link.xpath(f'string(.//*[{has_class("cover")}]//img/@src)'), 'jdbstatic.com'),
               'released_at': _source_date(link.xpath(f'normalize-space(.//*[{has_class("meta")}])'))}
        if ranked:
            row['rank'] = position
        rows.append(row)
    if not rows and not page.xpath(f'//*[{has_class("empty-message")}]'):
        raise SourceError('JavDB 页面结构改变或没有可识别的影片')
    return _unique(rows)


def parse_javdb(content, ranked=False):
    page = document(content)
    if ranked and not page.xpath(f'//h3[{has_class("main-title")}]'):
        raise SourceError('JavDB 未返回排行榜页面')
    return _javdb_movies(page, ranked)


def parse_fc2(content):
    page = document(content)
    rows = []
    for card in page.xpath(f'//*[{has_class("c-ranklist-110")}]'):
        position = card.xpath(f'normalize-space(.//*[{has_class("c-ranklabel-120")} or {has_class("c-ranklabel-121")}]/text())')
        cover_link = card.xpath(f'.//*[{has_class("c-ranklist-110_tmb")}]/a[img]')
        if not position.isascii() or not position.isdecimal() or not cover_link:
            continue
        rank = int(position)
        href = cover_link[0].get('href', '')
        match = re.fullmatch(r'/article_search\.php\?id=(\d{5,8})', href, re.ASCII)
        if not match or rank < 1:
            continue
        title = next((text for link in card.xpath('.//a') if link.get('href') == href and not link.xpath('./img')
                      if (text := link.xpath('normalize-space(.)'))), '')
        if title:
            rows.append({'rank': rank, 'code': 'FC2-' + match[1], 'title': title, 'source': 'fc2',
                         'source_url': FC2 + href, 'released_at': '',
                         'cover': _safe_cover(FC2, cover_link[0].xpath('string(img/@src)'), 'fc2.com')})
    if not rows:
        raise SourceError('FC2 未返回可识别的作品排行榜')
    return _unique(sorted(rows, key=lambda row: row['rank']))


def parse_javdb_actors(content):
    """Parse JavDB actor search results; the actor-box class wraps the link."""
    page = document(content)
    containers = page.xpath('//*[@id="actors"]')
    if not containers:
        if page.xpath('//form[contains(@action, "/login") or contains(@action, "/auth")]') or \
                page.xpath('//script[contains(., "challenge-platform")]'):
            raise SourceError('JavDB 要求登录或浏览器验证，当前无法读取公开演员搜索')
        raise SourceError('JavDB 未返回演员搜索结果页面')
    container = containers[0]
    links = container.xpath(f'.//a[starts-with(@href, "/actors/")][ancestor-or-self::*[{has_class("actor-box")}]]')
    items = {}
    for link in links:
        path = urlsplit(link.get('href', '')).path
        actor_id = path.removeprefix('/actors/').strip('/')
        label = link.xpath('normalize-space(.//strong)') or link.xpath('normalize-space(.)')
        if ACTOR_ID.fullmatch(actor_id) and label:
            items.setdefault(actor_id, {'id': actor_id, 'name': label, 'url': JAVDB + path})
    if not items and not container.xpath(f'.//*[{has_class("empty-message")}]'):
        raise SourceError('JavDB 演员搜索页面结构改变或没有可识别的演员')
    return list(items.values())


def ranking_url(source, period):
    if source == 'javdb':
        return f'{JAVDB}/rankings/movies?p={period}&t=censored&locale=en'
    if source == 'fc2':
        return f'{FC2}/ranking/article/{period}'
    board = javranking.BOARD_BY_ID.get(source)
    return javranking.board_page_url(board) if board else ''


class RankingCache:
    def __init__(self, path, fetch=fetch_html, *, clock=time.time, ttl=TTL, plugin_host=None,
                 javranking_fetch=None, javranking_detail=None):
        self.path = path
        self.fetch = fetch
        self.clock = clock
        self.ttl = ttl
        self.plugin_host = plugin_host
        self.javranking_fetch = javranking_fetch or javranking.fetch_markdown
        self.javranking_detail = javranking_detail or javranking.fetch_html
        self.locks = tuple(threading.Lock() for _ in range(16))
        self.file_lock = threading.Lock()
        self.failures = {}

    def sources(self):
        sources = list(SOURCES)
        if self.plugin_host is not None:
            for plugin in self.plugin_host.enabled('ranking'):
                try:
                    boards = self.plugin_host.describe(plugin)['boards']
                except PluginError:
                    continue
                for board in boards:
                    source = f"sakura.{plugin}.{board['source']}.{board['board']}"
                    sources.append({'id': source, 'name': board['name'], 'periods': board['periods'],
                                    'default_period': board['default_period']})
        return sources

    def get(self, source, period, *, refresh=False):
        plugin = None
        javranking_board = javranking.BOARD_BY_ID.get(source)
        if javranking_board is not None:
            period = javranking.PERIOD if period is None else period
            if period != javranking.PERIOD:
                raise RankingSelectionError('不支持的榜单周期')
        elif source in ('javdb', 'fc2'):
            period = 'daily' if period is None else period
            if period not in PERIODS:
                raise RankingSelectionError('不支持的榜单周期')
        else:
            parts = source.split('.')
            if (len(parts) != 4 or parts[0] != 'sakura' or self.plugin_host is None
                    or parts[1] not in self.plugin_host.enabled('ranking')
                    or any(not re.fullmatch(r'[a-z][a-z0-9_]{0,63}', part) for part in parts[1:])):
                raise RankingSelectionError('未知或未启用的榜单来源')
            plugin = parts[1:]
            if period is None:
                try:
                    boards = self.plugin_host.describe(plugin[0])['boards']
                except PluginError as exc:
                    raise SourceError(str(exc)) from exc
                board = next((item for item in boards if [item['source'], item['board']] == plugin[1:]), None)
                if board is None:
                    raise RankingSelectionError('未知的插件榜单')
                period = board['default_period']
        key = (source, period)
        cache_key = ':'.join(key)  # source IDs cannot contain ':'.
        url = ranking_url(source, period)
        with self.locks[hash(key) % len(self.locks)]:
            with self.file_lock:
                entry = storage._read_json(self.path, {}).get(cache_key)
            now = self.clock()
            failure = self.failures.get(key)
            error = entry.get('error', '') if entry else ''
            if not refresh and failure and now < failure[0] + 60:
                error = failure[1]
                if not entry:
                    raise SourceError(error)
            elif not refresh and entry and now < entry['timestamp'] + self.ttl:
                pass
            else:
                try:
                    if plugin:
                        result = self.plugin_host.ranking(*plugin, period, cached=bool(entry), force=refresh)
                        numbers = result['numbers']
                        if numbers is None and entry:
                            return self._view(source, period, url, entry, error)
                        items = []
                        seen = set()
                        for rank, value in enumerate(numbers or (), 1):
                            code = normalize_code(value)
                            if code and code not in seen:
                                seen.add(code)
                                items.append({'code': code, 'rank': rank, 'title': code, 'source': source,
                                              'source_url': '', 'cover': '', 'released_at': ''})
                        if not items:
                            raise PluginError('empty', plugin[0])
                    elif javranking_board is not None:
                        items = javranking.fetch_items(
                            source, self.javranking_fetch, self.javranking_detail,
                            Path(self.path).with_name('javranking-awarded.json'))
                    else:
                        content = self.fetch(url)
                        items = parse_javdb(content, ranked=True) if source == 'javdb' else parse_fc2(content)
                except (SourceError, PluginError, javranking.JavRankingError) as exc:
                    if isinstance(exc, PluginError) and exc.code == 'invalid_period':
                        raise RankingSelectionError(str(exc)) from exc
                    error = str(exc)
                    self.failures[key] = (self.clock(), error)
                    if not entry:
                        if isinstance(exc, SourceError):
                            raise
                        raise SourceError(error) from exc
                    if plugin:
                        entry = {**entry, 'error': error}
                        self._put(cache_key, entry)
                else:
                    error = ''
                    entry = {'timestamp': self.clock(), 'items': items,
                             'source': source, 'period': period}
                    self._put(cache_key, entry)
                    self.failures.pop(key, None)
            return self._view(source, period, url, entry, error)

    def _put(self, key, entry):
        with self.file_lock:
            all_entries = storage._read_json(self.path, {})
            all_entries[key] = entry
            storage._write_json(self.path, all_entries)

    def _view(self, source, period, url, entry, error):
        return {'source': source, 'period': period, 'source_url': url, 'stale': bool(error),
                'fetched_at': utc_time(entry['timestamp']), 'ttl_seconds': self.ttl,
                'error': error, 'items': entry['items']}


class Inventory:
    def __init__(self, catalog):
        self.entries = {}
        self.recent = []
        for item in sorted(catalog, key=lambda row: (row.get('created_at') or '', row['id']), reverse=True):
            metadata = (item.get('progress') or {}).get('metadata') or {}
            code = normalize_code(metadata.get('dvdid'))
            if not code:
                continue
            film_id = item['id']
            if code not in self.entries:
                self.entries[code] = film_id
                self.recent.append(self.mark({'code': code, 'title': metadata.get('title') or item.get('title') or code,
                                             'cover': f'/api/tasks/{film_id}/cover/0?thumbnail=true' if item.get('cover_count') else '',
                                             'source': 'local', 'added_at': item.get('created_at') or ''}))

    def mark(self, item):
        film_id = self.entries.get(item['code'])
        return {**item, 'film_id': film_id, 'owned': bool(film_id)}


class WebCatalog:
    def __init__(self, fetch=fetch_html):
        self.fetch = fetch
        self.alias_file = Path(storage.VENDOR_DIR) / 'data' / 'actress_alias.json'

    def _search(self, value, kind):
        url = JAVDB + '/search?' + urlencode({'q': value, 'f': kind, 'locale': 'en'})
        page = document(self.fetch(url))
        if not page.xpath(f'//h2[{has_class("section-title")}]'):
            raise SourceError('JavDB 未返回搜索结果页面')
        return page

    def film(self, code):
        if code.startswith('FC2-'):
            url = FC2 + '/article/' + code[4:] + '/'
            return self._film_detail(code, url, 'fc2')

        try:
            rows = _javdb_movies(self._search(code, 'all'))
        except SourceError as exc:
            search_error = exc
        else:
            matching = [row for row in rows if row['code'] == code]
            if matching:
                return matching
            search_error = None
        fallback = self._film_detail(code, f'{JAVDATABASE}/movies/{code.lower()}/', 'javdatabase')
        if not fallback and search_error:
            raise search_error
        return fallback

    def _film_detail(self, code, url, source):
        try:
            page = document(self.fetch(url))
        except SourceError as exc:
            if exc.status == 404:
                return []
            raise

        def property_value(name):
            return page.xpath('normalize-space(//meta[@property=$property]/@content)', property=name)

        if source == 'fc2':
            canonical = property_value('og:url')
            title = property_value('og:title')
            image_domain = 'fc2.com'
            valid_code = True  # FC2 identifies the work by its canonical article ID below.
        else:
            canonical = page.xpath('normalize-space(//link[@rel="canonical"]/@href)')
            title = page.xpath('normalize-space(//h1)')
            image_domain = 'dmm.co.jp'
            valid_code = normalize_code(property_value('og:title')) == code
        if canonical != url or not valid_code or not title:
            raise SourceError(f'{urlsplit(url).hostname} 未返回与订阅番号一致的作品详情')
        return [{'code': code, 'title': title, 'source': source, 'source_url': url, 'released_at': '',
                 'cover': _safe_cover(url, property_value('og:image'), image_domain)}]

    def actors(self, query):
        query = normalize_actor_name(query)
        if not query:
            return []
        groups = storage._read_json(self.alias_file, {})
        canonical = [name for name, aliases in groups.items()
                     if query == normalize_actor_name(name)
                     or any(query == normalize_actor_name(alias) for alias in aliases)]
        if len(canonical) > 1:
            raise ValueError('这个别名指向多人，请搜索各自的演员名或输入 JavDB 演员链接')
        names = [normalize_actor_name(canonical[0])] if canonical else []
        names = list(dict.fromkeys(name for name in (*names, query) if name))
        items = {}
        for name in names:
            url = JAVDB + '/search?' + urlencode({'q': name, 'f': 'actor', 'locale': 'zh'})
            for item in parse_javdb_actors(self.fetch(url)):
                items.setdefault(item['id'], item)
        return list(items.values())

    def actor(self, actor_id):
        url = JAVDB + '/actors/' + actor_id
        page = document(self.fetch(url + '?locale=zh&vst=1'))
        label = page.xpath(f'normalize-space(//h2//span[{has_class("actor-section-name")}])')
        name = next((part.strip() for part in re.split(r'[,，]', label) if part.strip()), '')
        if not name:
            raise SourceError('JavDB 未返回该演员的身份信息')
        return {'id': actor_id, 'name': name, 'url': url}, _javdb_movies(page)
