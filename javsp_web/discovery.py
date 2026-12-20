"""Public chart adapters and strict catalog-number matching."""
from datetime import UTC, date, datetime
from pathlib import Path
import os
import re
import threading
import time
import unicodedata
from urllib.parse import parse_qs, urlencode, urljoin, urlsplit, urlunsplit

from lxml import etree, html
import requests

from . import storage
from .cookiecloud import CookieCloudError, cookie_entry, cookie_value, get_synced_cookies
from .sakura_host import PluginError

JAVDB = 'https://javdb.com'
FC2 = 'https://adult.contents.fc2.com'
JAVDATABASE = 'https://www.javdatabase.com'
MISSAV = 'https://missav.live'
JAVLIBRARY = 'https://www.f101w.com'
JAVLIBRARY_HOSTS = ('f101w.com', 'javlibrary.com')
# CookieCloud values only ever reach the request; never log or return them.
BROWSER_USER_AGENT = ('Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 '
                      '(KHTML, like Gecko) Chrome/115.0.0.0 Safari/537.36')
BROWSER_HEADERS = {
    'User-Agent': BROWSER_USER_AGENT,
    'Accept': 'text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8',
    'Accept-Language': 'zh-CN,zh;q=0.9,en;q=0.8',
}
PERIODS = ('daily', 'weekly', 'monthly')
JAVLIBRARY_PERIODS = ('monthly', 'all')
MISSAV_HOT = {'daily': 'today-hot', 'weekly': 'weekly-hot', 'monthly': 'monthly-hot'}
JAVLIBRARY_BOARDS = {'javlibrary_top': 'vl_bestrated.php', 'javlibrary_wanted': 'vl_mostwanted.php'}
JAVLIBRARY_MODES = {'monthly': 1, 'all': 2}
RANKING_SOURCE_PERIODS = {
    'javdb': PERIODS,
    'fc2': PERIODS,
    'more_hot': PERIODS,
    'javlibrary_top': JAVLIBRARY_PERIODS,
    'javlibrary_wanted': JAVLIBRARY_PERIODS,
}
ACTOR_ID = re.compile(r'[A-Za-z0-9]{2,32}')
SOURCES = (
    {'id': 'javdb', 'name': 'JavDB · 有码', 'periods': PERIODS, 'default_period': 'daily'},
    {'id': 'fc2', 'name': 'FC2 内容市场', 'periods': PERIODS, 'default_period': 'daily'},
    {'id': 'more_hot', 'name': 'MissAV · 热门', 'periods': PERIODS, 'default_period': 'daily'},
    {'id': 'javlibrary_top', 'name': 'JavLibrary · 高评价', 'periods': JAVLIBRARY_PERIODS,
     'default_period': 'monthly'},
    {'id': 'javlibrary_wanted', 'name': 'JavLibrary · 最想要', 'periods': JAVLIBRARY_PERIODS,
     'default_period': 'monthly'},
)
RANKING_PAGE_SIZE = {'more_hot': 12, 'javlibrary_top': 25, 'javlibrary_wanted': 25}
RANKING_MAX_PAGES = {'more_hot': 9, 'javlibrary_top': 25, 'javlibrary_wanted': 25}
RANKING_MAX_ITEMS = {'more_hot': 100}
RANKING_BUDGET = 25.0
TTL = 3600
# Sources whose board is assembled from more than one page. A verified
# challenge recovery therefore stores an independent first-page snapshot
# instead of replacing the last complete board.
PAGED_SOURCES = ('more_hot', 'javlibrary_top', 'javlibrary_wanted')
# Cloudflare injects ``cdn-cgi/challenge-platform/...`` JS detection into
# normal pages as well; only a challenge document itself may match here.
CHALLENGE_MARKERS = re.compile(
    r'<title[^>]*>\s*(?:just a moment|checking your browser|verifying you are human)'
    r'|\b_?cf_chl_opt\b|cf-chl-(?:browser|verify|running)'
    r'|enable javascript and cookies to continue'
    # Localized Cloudflare security-check / block interstitials (f101w NAS
    # egress serves the Chinese wording; health.go already recognizes them)
    # and the Turnstile control text ("Verify you are human" / 确认您是真人).
    r'|verify you are human|确认您是真人'
    r'|正在进行安全验证|验证您不是自动程序|安全服务防护恶意自动程序',
    re.IGNORECASE,
)


class SourceError(ValueError):
    def __init__(self, message, status=None, code=''):
        super().__init__(message)
        self.status = status
        self.code = code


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


def _is_javlibrary(hostname):
    return any(hostname == domain or hostname.endswith('.' + domain)
               for domain in JAVLIBRARY_HOSTS)


_CF_COOKIE_NAMES = frozenset(('cf_clearance', '__cf_bm'))


def _cf_cookie_passthrough_enabled():
    return os.environ.get('JAVSP_CF_COOKIE_PASSTHROUGH', '1').strip().lower() not in ('0', 'false', 'off', 'no')


def _usable_cookie(name):
    """Cloudflare clearance is opt-out; in-progress challenge state always drops."""
    lowered = name.lower()
    if lowered == '_cfuvid' or lowered.startswith('__cf_chl'):
        return False
    if lowered in _CF_COOKIE_NAMES:
        return _cf_cookie_passthrough_enabled()
    return True


def _cookiecloud_cookies(url):
    """Return (domain-matched cookie metadata, user-facing absence reason).

    The shared CookieCloud snapshot is filtered by the target host, so a cookie
    for another site is never attached to this request. With
    ``JAVSP_CF_COOKIE_PASSTHROUGH`` enabled the CookieCloud-sourced
    ``cf_clearance``/``__cf_bm`` pair is kept together with its browser
    metadata; in-progress challenge cookies are always excluded. Error text
    names the host, never a cookie value.
    """
    settings = storage.get_cookiecloud_settings(include_password=True)
    if not settings.get('enabled'):
        return {}, '未启用 CookieCloud，无法携带站点登录 Cookie'
    try:
        collection = get_synced_cookies(settings)
    except CookieCloudError:
        return {}, 'CookieCloud 同步失败，未携带站点登录 Cookie'
    host = (urlsplit(url).hostname or '').lower()
    cookies = {}
    for domain, values in sorted(collection.items(), key=lambda item: len(item[0])):
        domain = str(domain).strip().lstrip('.').lower()
        if domain and (host == domain or host.endswith('.' + domain)):
            for name, entry in values.items():
                name = str(name)
                if _usable_cookie(name):
                    cookies[name] = cookie_entry(domain, name, entry)
    if not cookies:
        return {}, f'CookieCloud 中没有 {host} 的常规登录 Cookie'
    return cookies, ''


def is_challenge_page(content):
    return bool(CHALLENGE_MARKERS.search((content or '')[:256_000]))


def _read_html(response, host):
    if 'text/html' not in response.headers.get('Content-Type', '').lower():
        raise SourceError(f'{host} 未返回 HTML', code='parse')
    content = bytearray()
    for part in response.iter_content(65536):
        content.extend(part)
        if len(content) > 2 * 1024 * 1024:
            raise SourceError(f'{host} 响应超出限制', code='parse')
    text = content.decode('utf-8', errors='replace')
    if not text.strip():
        raise SourceError(f'{host} 返回空页面', code='empty')
    if is_challenge_page(text):
        # Some Cloudflare deployments return 200 with the challenge document.
        raise SourceError(f'{host} 返回 Cloudflare 人机验证页（未自动绕过）', 403, 'challenge')
    return text


def _response_problem(response, host, hostname):
    status = response.status_code
    location = response.headers.get('Location', '')
    if location in ('/login', JAVDB + '/login') or (status in (401, 302) and '/login' in location):
        return SourceError(f'{host} 要求登录，当前无法读取公开搜索', status, 'login')
    sample = ''
    if status == 403:
        try:
            sample = b''.join(response.iter_content(65536)).decode('utf-8', errors='replace')[:256_000]
        except Exception:
            sample = ''
    challenge = (response.headers.get('cf-mitigated', '').lower() == 'challenge'
                 or (status == 403 and is_challenge_page(sample)))
    if challenge:
        suffix = '（Cloudflare 人机验证，未自动绕过）'
        if _is_javlibrary(hostname):
            suffix += '；站点要求人工完成验证后才能继续读取'
        return SourceError(f'{host} 返回 HTTP 403{suffix}', status, 'challenge')
    if status == 429:
        return SourceError(f'{host} 返回 HTTP 429（来源站限流，请稍后重试）', status, 'rate_limit')
    if status in (401, 302, 303):
        return SourceError(f'{host} 要求登录，当前无法读取公开搜索', status, 'login')
    if status == 404:
        return SourceError(f'{host} 返回 HTTP 404（来源站未收录）', status, 'not_indexed')
    if status >= 500:
        return SourceError(f'{host} 返回 HTTP {status}（来源站暂不可用）', status, 'unavailable')
    return SourceError(f'{host} 返回 HTTP {status}（站点拒绝访问）', status, 'forbidden')


def fetch_html(url):
    parsed = urlsplit(url)
    hostname = parsed.hostname or ''
    host = parsed.netloc
    cookies, cookie_note = _cookiecloud_cookies(url)
    request_cookies = {name: cookie_value(entry) for name, entry in cookies.items()}
    headers = dict(BROWSER_HEADERS)
    if _is_javlibrary(hostname):
        headers['Referer'] = f'{parsed.scheme}://{parsed.netloc}/cn/'
    try:
        with requests.get(url, timeout=(4, 8), allow_redirects=False, stream=True,
                          headers=headers, cookies=request_cookies) as response:
            if response.status_code != 200:
                problem = _response_problem(response, host, hostname)
                if problem.code == 'challenge' and _is_javlibrary(hostname):
                    hint = cookie_note or f'已携带 CookieCloud 匹配 {hostname} 的常规登录 Cookie，站点仍要求验证'
                    raise SourceError(f'{problem}；{hint}', problem.status, problem.code) from None
                raise problem
            return _read_html(response, host)
    except requests.RequestException as exc:
        raise SourceError(f'无法读取 {host}（{type(exc).__name__}）', code='offline') from exc


def document(content):
    try:
        return html.fromstring(content, parser=html.HTMLParser(encoding='utf-8', no_network=True))
    except (etree.ParserError, ValueError) as exc:
        raise SourceError('来源没有返回可解析的页面') from exc


def has_class(name):
    return f'contains(concat(" ", normalize-space(@class), " "), " {name} ")'


def _safe_url(base, value, domains):
    if not value:
        return ''
    url = urljoin(base, value)
    try:
        parts = urlsplit(url)
    except ValueError:
        return ''
    host = parts.hostname or ''
    allowed = (domains,) if isinstance(domains, str) else domains
    if (parts.scheme == 'https' and not parts.username and not parts.password
            and any(host == domain or host.endswith('.' + domain) for domain in allowed)):
        return url
    return ''


def _safe_cover(base, value, domain):
    return _safe_url(base, value, domain)


_POSTER_NAME = re.compile(r'(.+)ps\.jpg$', re.IGNORECASE)


def wide_cover_source(url):
    """Return the wide sibling of a portrait ``ps.jpg`` source poster.

    JavLibrary's ranking cards carry DMM's small portrait ``<id>ps.jpg``
    package image, while the site's wide cards show the ``<id>pl.jpg`` jacket
    next to it: the same transform the laosiji userscript applies (``ps.jpg``
    at the end of the path, query and hash preserved, case-insensitive).  Only
    the same-directory pair is derivable: the legacy ``<id>ps/<id>ps.jpg``
    layout redirects to a no-image stub, and any other scheme, credentialed
    URL or name is left untouched (empty).
    """
    if not url:
        return ''
    try:
        parts = urlsplit(url)
    except ValueError:
        return ''
    if parts.scheme != 'https' or parts.username or parts.password:
        return ''
    folder, _, name = parts.path.rpartition('/')
    match = _POSTER_NAME.fullmatch(name)
    if not match or folder.rsplit('/', 1)[-1].casefold() == name.rsplit('.', 1)[0].casefold():
        return ''
    wide = match[1] + 'pl.jpg'
    return urlunsplit((parts.scheme, parts.netloc, f'{folder}/{wide}', parts.query, parts.fragment))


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


def _javlibrary_movies(page, source, offset=0):
    cards = page.xpath(f'//*[{has_class("videos")}]/*[{has_class("video")}]')
    if not cards:
        cards = page.xpath(f'//*[{has_class("videothumblist")}]//*[{has_class("video")}]')
    rows = []
    for position, card in enumerate(cards, 1):
        code = normalize_code(card.xpath(f'normalize-space(.//*[{has_class("id")}])'))
        if not code:
            continue
        link = card.xpath('./a[1]') or card.xpath('.//a[1]')
        href = link[0].get('href', '') if link else ''
        title = card.xpath(f'normalize-space(.//*[{has_class("title")}])') or code
        rows.append({
            'rank': offset + position, 'code': code, 'title': title, 'source': source,
            'source_url': _safe_url(JAVLIBRARY + '/cn/', href, ('f101w.com',)),
            'cover': _safe_cover(JAVLIBRARY + '/cn/', card.xpath('string(.//img/@src)'),
                                 ('f101w.com', 'dmm.co.jp')),
            'released_at': '',
        })
    return _unique(rows)


def parse_javlibrary(content, source='javlibrary_top', offset=0):
    return _javlibrary_movies(document(content), source, offset)


def _missav_movies(page, source, offset=0):
    cards = page.xpath(f'//*[{has_class("thumbnail")} and {has_class("group")}]')
    rows = []
    for position, card in enumerate(cards, 1):
        links = card.xpath('.//a[@alt]')
        code = next((value for link in links
                     if (value := normalize_code(link.get('alt')))), None)
        if not code:
            continue
        href = next((link.get('href', '') for link in links
                     if normalize_code(link.get('alt')) == code), '')
        title = (card.xpath(f'normalize-space(.//*[{has_class("text-secondary")}])')
                 or card.xpath('normalize-space(.//*[contains(@class, "truncate")])')
                 or card.xpath('normalize-space(.//img/@alt)') or code)
        cover = card.xpath('string(.//img/@data-src)') or card.xpath('string(.//img/@src)')
        rows.append({
            'rank': offset + position, 'code': code, 'title': title, 'source': source,
            'source_url': _safe_url(MISSAV, href, 'missav.live'),
            'cover': _safe_cover(MISSAV, cover, ('surrit.com', 'missav.live')),
            'released_at': '',
        })
    return _unique(rows)


def parse_more_hot(content, source='more_hot', offset=0):
    return _missav_movies(document(content), source, offset)


def ranking_page_url(source, period, page=1):
    if source == 'javdb':
        return f'{JAVDB}/rankings/movies?p={period}&t=censored&locale=en'
    if source == 'fc2':
        return f'{FC2}/ranking/article/{period}'
    if source == 'more_hot' and period in MISSAV_HOT:
        # MissAV's Chinese locale is its default (the site redirects to
        # /dm<id>/cn/...); the previous en locale was challenged more often.
        return f'{MISSAV}/cn/{MISSAV_HOT[period]}' + (f'?page={page}' if page > 1 else '')
    if source in JAVLIBRARY_BOARDS and period in JAVLIBRARY_MODES:
        return f'{JAVLIBRARY}/cn/{JAVLIBRARY_BOARDS[source]}?&mode={JAVLIBRARY_MODES[period]}&page={page}'
    return ''

def ranking_url(source, period):
    return ranking_page_url(source, period)


def fetch_more_html(url):
    """MissAV sends a per-session ``dm*`` redirect; follow only same-site hops."""
    headers = {
        'Accept': 'text/html', 'Accept-Language': 'en,ja;q=0.8',
        'User-Agent': 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 '
                      '(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
    }
    for _ in range(4):
        host = urlsplit(url).hostname or ''
        if host != 'missav.live' and not host.endswith('.missav.live'):
            raise SourceError('MissAV 跳转到未知地址')
        try:
            with requests.get(url, timeout=(4, 8), allow_redirects=False, stream=True,
                              headers=headers) as response:
                if response.status_code in (301, 302, 303, 307, 308):
                    location = response.headers.get('Location')
                    if not location:
                        raise SourceError(f'MissAV 返回 HTTP {response.status_code} 且没有跳转地址',
                                          response.status_code)
                    url = urljoin(url, location)
                    continue
                if response.status_code != 200:
                    problem = _response_problem(response, 'MissAV', urlsplit(url).hostname or '')
                    raise SourceError(str(problem), problem.status,
                                      problem.code or ('forbidden' if response.status_code != 429 else 'rate_limit'))
                return _read_html(response, 'MissAV')
        except requests.RequestException as exc:
            raise SourceError(f'无法读取 MissAV（{type(exc).__name__}）', code='offline') from exc
    raise SourceError('MissAV 跳转次数过多')


def _paged_ranking(source, period, fetch, parser, *, allow_partial=True):
    items = []
    seen = set()
    page_size = RANKING_PAGE_SIZE[source]
    deadline = time.monotonic() + RANKING_BUDGET
    for page in range(1, RANKING_MAX_PAGES[source] + 1):
        if page > 1 and time.monotonic() > deadline:
            if not allow_partial:
                raise SourceError('JavLibrary 分页抓取超时，保留上次完整榜单')
            break
        try:
            content = fetch(ranking_page_url(source, period, page))
        except SourceError:
            # A partially fetched JavLibrary board must not replace a complete
            # cached one; only MissAV keeps older partial-pagination behavior.
            if page == 1 or not allow_partial:
                raise
            break
        rows = [row for row in parser(content, source, (page - 1) * page_size)
                if row['code'] not in seen]
        if not rows:
            break
        items.extend(rows)
        seen.update(row['code'] for row in rows)
    items = _unique(items)
    if not items:
        raise SourceError(f'{dict((item["id"], item["name"]) for item in SOURCES).get(source, source)}'
                          ' 未返回可识别的排行榜')
    return items[:RANKING_MAX_ITEMS.get(source, len(items))]


def parse_ranking_page(source, period, content, page=1, *, allow_empty=False):
    """Parse one already-fetched board page without doing any network I/O."""
    if page < 1:
        raise RankingSelectionError('榜单页码无效')
    if is_challenge_page(content):
        raise SourceError('来源返回的仍是人机验证页，未写入缓存', 403, 'challenge')
    if source == 'javdb':
        rows = parse_javdb(content, ranked=True)
    elif source == 'fc2':
        rows = parse_fc2(content)
    elif source == 'more_hot':
        rows = parse_more_hot(content, source, (page - 1) * RANKING_PAGE_SIZE[source])
    elif source in JAVLIBRARY_BOARDS:
        rows = parse_javlibrary(content, source, (page - 1) * RANKING_PAGE_SIZE[source])
    else:
        raise RankingSelectionError('该来源不支持人工验证恢复')
    if not rows and not allow_empty:
        raise SourceError(f'{dict((item["id"], item["name"]) for item in SOURCES).get(source, source)}'
                          ' 未返回可识别的榜单', code='not_indexed')
    return rows


def verified_url_matches(source, period, page, url):
    """Only the requested source, period and page may feed a verified write."""
    parsed = urlsplit(url)
    expected = urlsplit(ranking_page_url(source, period, page))
    if (parsed.scheme not in ('http', 'https') or parsed.username is not None
            or parsed.password is not None or parsed.hostname != expected.hostname):
        return False
    actual_path = parsed.path.rstrip('/')
    if source == 'more_hot':
        # MissAV serves the board under a per-session mirror prefix
        # (/dm170/cn/weekly-hot); that is the same page as /cn/weekly-hot.
        prefix = re.fullmatch(r'/dm\d+(/.+)', actual_path)
        if prefix:
            actual_path = prefix.group(1).rstrip('/')
    if actual_path != expected.path.rstrip('/'):
        return False
    query = parse_qs(parsed.query, keep_blank_values=True)
    if source == 'javdb':
        return query.get('p', [''])[0] == period
    if source == 'fc2':
        return True
    if source == 'more_hot':
        pages = query.get('page')
        if page == 1:
            return not pages or pages[0] in ('', '1')
        return pages == [str(page)]
    if source in JAVLIBRARY_BOARDS:
        return (query.get('mode', [''])[0] == str(JAVLIBRARY_MODES[period])
                and query.get('page', [''])[0] == str(page))
    return False


def fetch_ranking(source, period, fetch=fetch_html):
    if source == 'javdb':
        return parse_javdb(fetch(ranking_url(source, period)), ranked=True)
    if source == 'fc2':
        return parse_fc2(fetch(ranking_url(source, period)))
    if source == 'more_hot':
        return _paged_ranking(source, period, fetch_more_html if fetch is fetch_html else fetch, parse_more_hot)
    if source in JAVLIBRARY_BOARDS:
        return _paged_ranking(source, period, fetch, parse_javlibrary, allow_partial=False)
    raise RankingSelectionError('未知或未启用的榜单来源')


class RankingProvider:
    """Backend feed contract for additional built-in rankings.

    ``sources`` returns dictionaries with ``id``, ``name`` and ``periods`` (and
    an optional ``default_period``). ``fetch`` returns rows with at least a
    ``code``; ``rank``, ``title``, ``source_url`` and ``cover`` are optional.
    The shared cache, API and UI then treat these sources like built-in ones.
    """

    def sources(self):
        return ()

    def fetch(self, source, period):
        raise NotImplementedError

    def url(self, source, period):
        return ''


class RankingCache:
    def __init__(self, path, fetch=fetch_html, *, clock=time.time, ttl=TTL, plugin_host=None, providers=()):
        self.path = path
        self.fetch = fetch
        self.clock = clock
        self.ttl = ttl
        self.plugin_host = plugin_host
        self.providers = tuple(providers)
        self.locks = tuple(threading.Lock() for _ in range(16))
        self.file_lock = threading.Lock()
        self.failures = {}
        self.inflight = {}
        self.generations = {}

    def _provided(self, source):
        if source in RANKING_SOURCE_PERIODS:
            return None, None
        for provider in self.providers:
            for item in provider.sources():
                if item.get('id') == source:
                    return provider, item
        return None, None

    def source_periods(self, source):
        provider, declared = self._provided(source)
        if declared is not None:
            return tuple(declared.get('periods') or ())
        return RANKING_SOURCE_PERIODS.get(source, ())

    def chart_url(self, source, period):
        provider, _ = self._provided(source)
        if provider is not None and hasattr(provider, 'url'):
            return provider.url(source, period)
        return ranking_url(source, period)

    def sources(self):
        sources = list(SOURCES)
        seen = {item['id'] for item in sources}
        for provider in self.providers:
            for item in provider.sources():
                if item.get('id') not in seen:
                    seen.add(item['id'])
                    sources.append(item)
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

    @staticmethod
    def _provider_items(raw, source):
        rows = []
        seen = set()
        for position, value in enumerate(raw or (), 1):
            if isinstance(value, str):
                fields = {}
                code = normalize_code(value)
            elif isinstance(value, dict):
                fields = value
                code = normalize_code(value.get('code'))
            else:
                continue
            if not code or code in seen:
                continue
            seen.add(code)
            rank = fields.get('rank')
            if not isinstance(rank, int) or isinstance(rank, bool) or rank < 1:
                rank = position
            rows.append({'code': code, 'rank': rank, 'title': str(fields.get('title') or code),
                         'source': source, 'source_url': str(fields.get('source_url') or ''),
                         'cover': str(fields.get('cover') or ''), 'released_at': str(fields.get('released_at') or '')})
        return _unique(rows)

    def get(self, source, period, *, refresh=False):
        plugin = None
        provider, declared = self._provided(source)
        if declared is not None:
            periods = tuple(declared.get('periods') or ())
            if not periods:
                raise RankingSelectionError('榜单来源没有可用周期')
            period = declared.get('default_period') or periods[0] if period is None else period
            if period not in periods:
                raise RankingSelectionError('不支持的榜单周期')
        elif source in RANKING_SOURCE_PERIODS:
            periods = RANKING_SOURCE_PERIODS[source]
            period = periods[0] if period is None else period
            if period not in periods:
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
        url = self.chart_url(source, period)
        lock = self.locks[hash(key) % len(self.locks)]
        # The network read (and any manual-verification pause) must never hold
        # a cache lock. Only the short entry/inflight bookkeeping does.
        while True:
            with lock:
                with self.file_lock:
                    stored = storage._read_json(self.path, {})
                entry = stored.get(cache_key)
                snapshot = stored.get(self._first_key(source, period)) if source in PAGED_SOURCES else None
                generation = self.generations.get(cache_key, 0)
                snapshot_generation = self.generations.get(self._first_key(source, period), 0)
                base_timestamp = entry.get('timestamp') if isinstance(entry, dict) else None
                now = self.clock()
                failure = self.failures.get(key)
                error = entry.get('error', '') if entry else ''
                code = entry.get('error_code', '') if entry else ''
                if not refresh and failure and now < failure[0] + 60:
                    error = failure[1]
                    code = failure[2]
                    if not entry:
                        raise SourceError(error, code=code)
                    return self._view(source, period, url, entry, error, code)
                # A stored failure keeps the old board only for the short
                # throttle window; after that a normal request must be tried
                # again instead of serving the old challenge for the full TTL.
                last_attempt = entry.get('last_attempt') if error and entry else None
                if not refresh and error and isinstance(last_attempt, (int, float)) \
                        and not isinstance(last_attempt, bool) and now < last_attempt + 60:
                    return self._view(source, period, url, entry, error, code)
                elif not refresh and entry and not error and now < entry['timestamp'] + self.ttl:
                    return self._view(source, period, url, entry, error)
                if (not refresh and isinstance(snapshot, dict)
                        and snapshot.get('import_origin') == 'verification'
                        and not snapshot.get('error')
                        and isinstance(snapshot.get('timestamp'), (int, float))
                        and not isinstance(snapshot.get('timestamp'), bool)
                        and now < snapshot['timestamp'] + self.ttl):
                    # A verified first page is already the freshest available
                    # data; do not issue a second cookie-less request while it
                    # is valid. The previous complete board is never overwritten.
                    if isinstance(entry, dict):
                        return self._view(source, period, url, entry, error, code)
                    return self._view(source, period, snapshot.get('url') or url, snapshot, '')
                waiting = self.inflight.get(key)
                if waiting is None:
                    waiting = self.inflight[key] = threading.Event()
                    break
            waiting.wait(timeout=30)
        def newer_write(*, include_snapshot=False):
            current_generation = self.generations.get(cache_key, 0)
            with self.file_lock:
                stored_now = storage._read_json(self.path, {})
            current = stored_now.get(cache_key)
            latest_snapshot = (stored_now.get(self._first_key(source, period))
                               if source in PAGED_SOURCES else None)
            current_timestamp = current.get('timestamp') if isinstance(current, dict) else None
            changed = current_generation != generation
            if (isinstance(current_timestamp, (int, float)) and not isinstance(current_timestamp, bool)
                    and isinstance(base_timestamp, (int, float)) and not isinstance(base_timestamp, bool)
                    and current_timestamp > base_timestamp):
                changed = True
            if not changed and current is not None and base_timestamp is None:
                changed = True
            if (include_snapshot and source in PAGED_SOURCES
                    and self.generations.get(self._first_key(source, period), 0) != snapshot_generation):
                changed = True
            return (current, changed, latest_snapshot)

        try:
            try:
                if plugin:
                    result = self.plugin_host.ranking(*plugin, period, cached=bool(entry), force=refresh)
                    numbers = result['numbers']
                    if numbers is None and entry:
                        return self._view(source, period, url, entry, error, code)
                    items = []
                    seen = set()
                    for rank, value in enumerate(numbers or (), 1):
                        item_code = normalize_code(value)
                        if item_code and item_code not in seen:
                            seen.add(item_code)
                            items.append({'code': item_code, 'rank': rank, 'title': item_code, 'source': source,
                                      'source_url': '', 'cover': '', 'released_at': ''})
                    if not items:
                        raise PluginError('empty', plugin[0])
                elif provider is not None:
                    result = provider.fetch(source, period)
                    if isinstance(result, tuple) and len(result) == 2 and isinstance(result[1], str):
                        result, url = result
                    items = self._provider_items(result, source)
                    if not items:
                        raise SourceError(f"{declared.get('name') or source} 未返回可识别的排行榜",
                                          code='not_indexed')
                else:
                    items = fetch_ranking(source, period, self.fetch)
            except (SourceError, PluginError) as exc:
                if isinstance(exc, PluginError) and exc.code == 'invalid_period':
                    raise RankingSelectionError(str(exc)) from exc
                with lock:
                    current, changed, latest_snapshot = newer_write(include_snapshot=True)
                    if changed and isinstance(current, dict):
                        return self._view(source, period, current.get('url') or url, current,
                                          current.get('error') or '', current.get('error_code') or '')
                    if (changed and isinstance(latest_snapshot, dict)
                            and latest_snapshot.get('import_origin') == 'verification'
                            and not latest_snapshot.get('error')):
                        return self._view(source, period, latest_snapshot.get('url') or url,
                                          latest_snapshot, '')
                    error = str(exc)
                    code = exc.code if isinstance(exc, SourceError) else ''
                    self.failures[key] = (self.clock(), error, code)
                    if not isinstance(current, dict):
                        if isinstance(exc, SourceError):
                            raise
                        raise SourceError(error) from exc
                    # Keep the last successful items/timestamp and record the
                    # failed attempt beside them, so restarts and later reads
                    # still explain why the board is stale.
                    entry = {**current, 'error': error, 'error_code': code, 'last_attempt': self.clock()}
                    self._put(cache_key, entry)
                    return self._view(source, period, url, entry, error, code)
            else:
                with lock:
                    current, changed, _ = newer_write()
                    if changed and isinstance(current, dict):
                        return self._view(source, period, current.get('url') or url, current,
                                          current.get('error') or '', current.get('error_code') or '')
                    error = ''
                    code = ''
                    entry = {'timestamp': self.clock(), 'items': items, 'url': url,
                             'source': source, 'period': period, 'is_complete': True,
                             'error': '', 'error_code': ''}
                    self._put(cache_key, entry)
                    self._drop_first_page(source, period)
                    self.failures.pop(key, None)
                    return self._view(source, period, url, entry, error, code)
        finally:
            with lock:
                self.inflight.pop(key, None)
                waiting.set()

    def _validated_rows(self, source, period, rows):
        """Reject a parsed page with no usable rows or rows from another source."""
        if not isinstance(rows, list) or not rows:
            raise SourceError(
                f'{dict((item["id"], item["name"]) for item in SOURCES).get(source, source)}'
                ' 未返回可识别的榜单', code='not_indexed')
        seen = set()
        clean = []
        for row in rows:
            if not isinstance(row, dict):
                continue
            code = normalize_code(row.get('code'))
            declared = row.get('source')
            if not code or (declared and declared != source) or code in seen:
                continue
            seen.add(code)
            clean.append({**row, 'code': code})
        if not clean:
            raise SourceError('验证页面没有可识别的有效榜单条目，未写入缓存', code='not_indexed')
        return clean

    def verified_page_rows(self, source, period, content, *, url, page=1, allow_empty=False):
        """Validate one page returned by the manual browser without writing it."""
        if source not in RANKING_SOURCE_PERIODS:
            raise RankingSelectionError('该来源不支持人工验证恢复')
        if period not in self.source_periods(source):
            raise RankingSelectionError('不支持的榜单周期')
        if page < 1:
            raise RankingSelectionError('榜单页码无效')
        if not verified_url_matches(source, period, page, url):
            raise SourceError('验证页面与请求的来源、周期或页码不一致，未写入缓存', code='page')
        rows = parse_ranking_page(source, period, content, page, allow_empty=allow_empty)
        if rows or not allow_empty:
            return self._validated_rows(source, period, rows)
        return []

    def import_verified(self, source, period, content, *, url, page=1, not_before=None,
                        page_read_at=None, operation_id=''):
        """Store what the administrator actually verified, never the challenge page.

        Multi-page boards keep the last complete cache untouched and write an
        independent first-page snapshot, mirroring the existing browser import,
        and drop a challenge failure recorded before the verified page was read
        (same round). A failure recorded after that read is a newer round and
        stays on the complete board.
        """
        if page != 1:
            raise SourceError('人工验证当前只支持榜单首页，后续页请稍后重试', code='page')
        rows = self.verified_page_rows(source, period, content, url=url, page=page)
        now = self.clock()
        if page_read_at is None:
            page_read_at = now
        cache_key = ':'.join((source, period))
        entry = {'timestamp': now, 'items': rows, 'url': url, 'source': source, 'period': period,
                 'imported_at': now, 'import_origin': 'verification', 'imported_page': page,
                 'imported_count': len(rows), 'total_items': len(rows), 'error': '', 'error_code': ''}
        if operation_id:
            entry['operation_id'] = operation_id
        with self.locks[hash((source, period)) % len(self.locks)]:
            if not_before is not None:
                current = self._stored_timestamp_locked(source, period)
                if current is not None and current > not_before:
                    return self._stored_view_locked(source, period, url)
            stored = self._stored_failure(source, period)
            newer_failure = self._failure_outranks_read(stored, page_read_at)
            if source in PAGED_SOURCES:
                entry.update(import_scope='first_page', is_complete=False)
                self._put(self._first_key(source, period), entry)
                self._clear_superseded_failure(source, period, page_read_at)
            else:
                entry.update(import_scope='full', is_complete=True)
                if newer_failure and isinstance(stored, dict):
                    if stored.get('error'):
                        entry['error'] = stored['error']
                    if stored.get('error_code'):
                        entry['error_code'] = stored['error_code']
                    if isinstance(stored.get('last_attempt'), (int, float)):
                        entry['last_attempt'] = stored['last_attempt']
                self._put(cache_key, entry)
                self._drop_first_page(source, period)
            if not newer_failure:
                self.failures.pop((source, period), None)
        return self._view(source, period, url, entry,
                          entry.get('error') or '', entry.get('error_code') or '')

    def import_verified_board(self, source, period, rows, *, url, page_url=None, not_before=None,
                              page_read_at=None, operation_id=''):
        """Store a complete board assembled from verified pages in one browser."""
        if source not in RANKING_SOURCE_PERIODS:
            raise RankingSelectionError('该来源不支持人工验证恢复')
        if period not in self.source_periods(source):
            raise RankingSelectionError('不支持的榜单周期')
        if not verified_url_matches(source, period, 1, url):
            raise SourceError('验证页面与请求的来源、周期或页码不一致，未写入缓存', code='page')
        clean = self._validated_rows(source, period, rows)
        now = self.clock()
        if page_read_at is None:
            page_read_at = now
        cache_key = ':'.join((source, period))
        entry = {'timestamp': now, 'items': clean, 'url': page_url or url, 'source': source,
                 'period': period, 'imported_at': now, 'import_origin': 'verification',
                 'imported_page': 1, 'import_scope': 'full', 'imported_count': len(clean),
                 'total_items': len(clean), 'is_complete': True, 'error': '', 'error_code': ''}
        if operation_id:
            entry['operation_id'] = operation_id
        with self.locks[hash((source, period)) % len(self.locks)]:
            if not_before is not None:
                current = self._stored_timestamp_locked(source, period)
                if current is not None and current > not_before:
                    return self._stored_view_locked(source, period, url)
            if self._failure_outranks_read(self._stored_failure(source, period), page_read_at):
                # A refresh failed after the browser read these pages: that round
                # is newer, so the complete entry keeps its failure and the
                # verified rows stay available as the independent snapshot.
                entry.update(import_scope='first_page', is_complete=False)
                self._put(self._first_key(source, period), entry)
                return self._view(source, period, url, entry, '')
            self._put(cache_key, entry)
            self._drop_first_page(source, period)
            self.failures.pop((source, period), None)
        return self._view(source, period, url, entry, '')

    def _stored_failure(self, source, period):
        """The complete board's recorded refresh failure, if any."""
        key = ':'.join((source, period))
        with self.file_lock:
            entry = storage._read_json(self.path, {}).get(key)
        if not isinstance(entry, dict):
            return None
        if not entry.get('error') and not entry.get('error_code'):
            return None
        return entry

    @staticmethod
    def _failure_outranks_read(entry, page_read_at):
        """True when the stored failure was recorded after the verified page read."""
        if not isinstance(entry, dict) or page_read_at is None:
            return False
        last_attempt = entry.get('last_attempt')
        return (isinstance(last_attempt, (int, float)) and not isinstance(last_attempt, bool)
                and last_attempt > page_read_at)

    def _clear_superseded_failure(self, source, period, page_read_at):
        """Drop the complete board's failure when the verified read is newer.

        The caller holds this board's cache lock. A failure recorded after the
        verified read is a newer refresh round and stays.
        """
        key = ':'.join((source, period))
        with self.file_lock:
            all_entries = storage._read_json(self.path, {})
            entry = all_entries.get(key)
            if not isinstance(entry, dict):
                return
            if not entry.get('error') and not entry.get('error_code'):
                return
            if self._failure_outranks_read(entry, page_read_at):
                return
            updated = {k: v for k, v in entry.items()
                       if k not in ('error', 'error_code', 'last_attempt')}
            updated['error'] = ''
            updated['error_code'] = ''
            all_entries[key] = updated
            storage._write_json(self.path, all_entries)
            self.generations[key] = self.generations.get(key, 0) + 1

    @staticmethod
    def _first_key(source, period):
        return f'{source}:{period}:first_page'

    def stored_timestamp(self, source, period):
        """Newest board or first-page snapshot timestamp, without network I/O."""
        with self.file_lock:
            entries = storage._read_json(self.path, {})
        stamps = []
        for key in (':'.join((source, period)), self._first_key(source, period)):
            entry = entries.get(key)
            if isinstance(entry, dict):
                value = entry.get('timestamp')
                if isinstance(value, (int, float)) and not isinstance(value, bool):
                    stamps.append(value)
        return max(stamps) if stamps else None

    def first_page(self, source, period):
        """Return the browser first-page snapshot without touching the complete board."""
        if period not in self.source_periods(source):
            raise RankingSelectionError('不支持的榜单周期')
        with self.file_lock:
            entry = storage._read_json(self.path, {}).get(self._first_key(source, period))
        if not isinstance(entry, dict):
            return None
        return self._view(source, period, entry.get('url') or '', entry, entry.get('error') or '')

    def peek(self, source, period):
        """Return the cached complete board without fetching or changing it."""
        if period not in self.source_periods(source):
            raise RankingSelectionError('不支持的榜单周期')
        with self.file_lock:
            entry = storage._read_json(self.path, {}).get(':'.join((source, period)))
        if not isinstance(entry, dict):
            return None
        return self._view(source, period, entry.get('url') or '', entry, entry.get('error') or '')

    def import_items(self, source, period, items, *, url, imported_by='', scope='full', page=1):
        """Store a browser capture without ever merging page 1 into a complete board.

        ``first_page`` writes an independent snapshot used by the UI's new-order
        view. ``full`` writes the complete board and drops the partial snapshot.
        """
        if period not in self.source_periods(source):
            raise RankingSelectionError('不支持的榜单周期')
        if scope not in ('first_page', 'full'):
            raise RankingSelectionError('不支持的导入范围')
        if scope == 'first_page' and page != 1:
            raise RankingSelectionError('首页回传必须使用第 1 页')
        rows = self._provider_items(items, source)
        if not rows:
            raise SourceError('导入榜单没有可识别的番号')
        now = self.clock()
        key = (source, period)
        cache_key = ':'.join(key)
        entry = {'timestamp': now, 'items': rows, 'url': url, 'source': source, 'period': period,
                 'imported_at': now, 'import_origin': 'browser', 'import_scope': scope,
                 'imported_page': 1 if scope == 'first_page' else None,
                 'imported_count': len(rows), 'total_items': len(rows),
                 'is_complete': scope == 'full'}
        if imported_by:
            entry['imported_by'] = imported_by
        with self.locks[hash(key) % len(self.locks)]:
            if scope == 'first_page':
                self._put(self._first_key(source, period), entry)
            else:
                self._put(cache_key, entry)
                self._drop_first_page(source, period)
                self.failures.pop(key, None)
        return self._view(source, period, url, entry, '')

    def _drop_first_page(self, source, period):
        key = self._first_key(source, period)
        with self.file_lock:
            all_entries = storage._read_json(self.path, {})
            if key in all_entries:
                all_entries.pop(key, None)
                storage._write_json(self.path, all_entries)

    def _stored_timestamp_locked(self, source, period):
        with self.file_lock:
            entries = storage._read_json(self.path, {})
        stamps = []
        for key in (':'.join((source, period)), self._first_key(source, period)):
            entry = entries.get(key)
            if isinstance(entry, dict):
                value = entry.get('timestamp')
                if isinstance(value, (int, float)) and not isinstance(value, bool):
                    stamps.append(value)
        return max(stamps) if stamps else None

    def _stored_view_locked(self, source, period, url):
        cache_key = ':'.join((source, period))
        with self.file_lock:
            entries = storage._read_json(self.path, {})
        entry = entries.get(cache_key)
        if not isinstance(entry, dict):
            entry = entries.get(self._first_key(source, period))
        if not isinstance(entry, dict):
            return None
        return self._view(source, period, entry.get('url') or url, entry,
                          entry.get('error') or '', entry.get('error_code') or '')

    def _put(self, key, entry):
        with self.file_lock:
            all_entries = storage._read_json(self.path, {})
            all_entries[key] = entry
            storage._write_json(self.path, all_entries)
            self.generations[key] = self.generations.get(key, 0) + 1

    def _view(self, source, period, url, entry, error, error_code=''):
        failed_at = utc_time(entry['last_attempt']) if error and entry.get('last_attempt') else None
        imported_at = utc_time(entry['imported_at']) if entry.get('imported_at') else None
        complete = entry.get('is_complete')
        if complete is None:
            complete = entry.get('import_origin') != 'browser'
        version = imported_at or utc_time(entry['timestamp'])
        return {'source': source, 'period': period, 'source_url': entry.get('url') or url, 'stale': bool(error),
                'fetched_at': utc_time(entry['timestamp']), 'failed_at': failed_at, 'ttl_seconds': self.ttl,
                'version': version, 'operation_id': entry.get('operation_id') or '',
                'imported_at': imported_at, 'import_origin': entry.get('import_origin') or '',
                'import_scope': entry.get('import_scope') or '',
                'imported_page': entry.get('imported_page'), 'imported_count': entry.get('imported_count'),
                'total_items': entry.get('total_items', len(entry['items'])), 'is_complete': bool(complete),
                'error': error, 'error_code': error_code or entry.get('error_code') or '',
                'items': entry['items'],}


class Inventory:
    def __init__(self, catalog):
        self.entries = {}
        self.covers = {}
        self.recent = []
        for item in sorted(catalog, key=lambda row: (row.get('created_at') or '', row['id']), reverse=True):
            metadata = (item.get('progress') or {}).get('metadata') or {}
            code = normalize_code(metadata.get('dvdid'))
            if not code:
                continue
            film_id = item['id']
            if code not in self.entries:
                self.entries[code] = film_id
                cover = f'/api/tasks/{film_id}/cover/0?thumbnail=true' if item.get('cover_count') else ''
                if cover:
                    self.covers[code] = cover
                self.recent.append(self.mark({'code': code, 'title': metadata.get('title') or item.get('title') or code,
                                             'cover': cover, 'source': 'local',
                                             'added_at': item.get('created_at') or ''}))

    def mark(self, item):
        film_id = self.entries.get(item['code'])
        # Keep the upstream ranking image separate from the owned local poster:
        # catalog cards prefer the wide backdrop, then this source image, and
        # only then show a placeholder. The local thumbnail remains `cover` for
        # portrait contexts that still use it.
        source_cover = item.get('cover') or ''
        cover = self.covers.get(item['code']) or source_cover
        backdrop = f'/api/tasks/{film_id}/backdrop' if film_id else ''
        # The wide ranking card shows the feed's own wide fanart when the
        # source poster has a derivable sibling; the portrait poster stays as
        # `source_cover` for the fallback and for every portrait card.
        return {**item, 'cover': cover, 'source_cover': source_cover,
                'source_fanart': wide_cover_source(source_cover), 'backdrop': backdrop,
                'film_id': film_id, 'owned': bool(film_id)}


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
