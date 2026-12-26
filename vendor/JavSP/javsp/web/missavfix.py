"""从 MissAV 详情页抓取横版 fanart（cover）与简介（plot）。

可选修复版来源，默认不进入任何刮削/文案预设。站点只提供封面横图与简介，
不提供剧照：本模块从不写入 ``preview_pics`` / ``preview_pic_groups``。

Cloudflare 挑战优先使用项目现有 CookieCloud 注入（按请求域名匹配
``missav.live`` / ``missav.ws`` 及其子域），不绕过验证；没有有效 Cookie 时
按镜像（.ws / .live）回退，仍失败则交给现有 FlareSolverr/人工验证语义
（仅当预设显式开启），最后如实报错。错误信息不含 Cookie 值或原始 HTML。
"""
from __future__ import annotations

import logging
import os
import re
import unicodedata
from html import unescape
from urllib.parse import urljoin, urlsplit, urlunsplit

import requests

from javsp.config import Cfg, CrawlerID
from javsp.cookiecloud import cookie_entries_for_url
from javsp.datatype import MovieInfo
from javsp.flaresolverr import fallback as browser_fallback
from javsp.flaresolverr import is_challenge, manual_page
from javsp.network_budget import bounded_request
from javsp.web.base import Request, _browser_cookies, resp2html
from javsp.web.exceptions import (
    BrowserChallengeError,
    CredentialError,
    MovieNotFoundError,
    SiteBlocked,
    WebsiteError,
    WrongCodeError,
)
from javsp.web.parsing import artwork_url

logger = logging.getLogger(__name__)

permanent_url = 'https://missav.live'
base_url = permanent_url
# 已知入口；优先使用 network.proxy_free.missav（默认 missav.live），其余作镜像回退。
KNOWN_ROOTS = ('https://missav.live', 'https://missav.ws')
# 只对这些域名（含子域）发送 CookieCloud Cookie 与解析页面。
ALLOWED_HOSTS = ('missav.live', 'missav.ws')
# 页面 fanart 只接受这些图片宿主（含子域），避免把未知小图当作 cover。
IMAGE_HOSTS = ('surrit.com', 'missav.live', 'missav.ws')
MAX_REDIRECTS = 4
MAX_PLOT_CHARS = 4000
MAX_TITLE_CHARS = 500
_CF_COOKIE_NAMES = frozenset(('cf_clearance', '__cf_bm'))
_NON_FANART_RE = re.compile(
    r'(?:^|[/_.-])(?:poster|thumb|thumbnail|preview|sample|still|small|mini)(?:[/_.-]|$)', re.I)
_LOGIN_PATHS = ('/login', '/signin', '/sign_in', '/users/sign_in', '/doc/driver-verify',
                '/age_check', '/age-check', '/age_verification')
_CODE_TOKEN_RE = re.compile(r'[A-Za-z0-9]+(?:[-_][A-Za-z0-9]+)+')
_CODE_COMPACT_RE = re.compile(r'(?<![A-Za-z0-9])[A-Za-z]{2,10}\d{1,8}(?![A-Za-z0-9])')
_SITE_SUFFIX_RE = re.compile(r'(?:\s*[-–—|｜:：]\s*|\s+)MissAV(?:\.(?:ws|live))?\s*$', re.I)

# 保持单一 UA；Cloudflare cf_clearance 与 UA/出口 IP 绑定，两个域名共用同一会话头。
request = Request()
request.headers['Accept'] = 'text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8'
request.headers['Accept-Language'] = 'zh-CN,zh;q=0.9,zh-TW;q=0.8,en;q=0.6,ja;q=0.5'


def normalize_code(value) -> str | None:
    """把番号规范化为大写带连字符形式；无法识别时返回 None。"""
    if not isinstance(value, str):
        return None
    value = unicodedata.normalize('NFKC', value).strip().upper()
    if not value:
        return None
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


def _slug(code: str) -> str:
    if code.startswith('FC2-'):
        return 'fc2-ppv-' + code.split('-', 1)[1]
    return code.lower()


def _allowed_host(host) -> bool:
    host = str(host or '').strip().lower().rstrip('.')
    return any(host == root or host.endswith('.' + root) for root in ALLOWED_HOSTS)


def _allowed_image_host(host) -> bool:
    host = str(host or '').strip().lower().rstrip('.')
    return any(host == root or host.endswith('.' + root) for root in IMAGE_HOSTS)


def _cf_cookie_passthrough_enabled() -> bool:
    return os.environ.get('JAVSP_CF_COOKIE_PASSTHROUGH', '1').strip().lower() not in ('0', 'false', 'off', 'no')


def _origin(value) -> str:
    try:
        parsed = urlsplit(str(value or '').strip())
    except ValueError:
        return ''
    if parsed.scheme not in ('http', 'https') or not parsed.hostname or parsed.username is not None:
        return ''
    if not _allowed_host(parsed.hostname):
        return ''
    return urlunsplit((parsed.scheme, parsed.netloc, '', '', ''))


def _configured_root() -> str:
    try:
        network = Cfg().network
        proxy_free = getattr(network, 'proxy_free', None) or {}
        value = None
        if hasattr(proxy_free, 'get'):
            value = proxy_free.get(getattr(CrawlerID, 'missav', 'missav'))
            if value is None:
                value = proxy_free.get('missav')
        return _origin(value)
    except Exception:  # noqa: BLE001 - a broken config falls back to known roots
        return ''


def _candidate_roots() -> list[str]:
    roots: list[str] = []
    for root in (_configured_root(), *KNOWN_ROOTS):
        origin = _origin(root)
        if origin and origin not in roots:
            roots.append(origin)
    return roots


def _cookiecloud_cookies(url: str) -> dict[str, str]:
    """CookieCloud cookies for one URL, matching discovery's safe filtering.

    Always drops in-progress challenge cookies (``_cfuvid`` / ``__cf_chl*``);
    keeps ``cf_clearance`` / ``__cf_bm`` only while
    ``JAVSP_CF_COOKIE_PASSTHROUGH`` is enabled (default). Host matching is done
    by ``cookie_entries_for_url`` so ``missav.ws`` never receives
    ``missav.live`` cookies and vice versa.
    """
    result: dict[str, str] = {}
    for name, entry in cookie_entries_for_url(url).items():
        lowered = str(name).lower()
        if lowered == '_cfuvid' or lowered.startswith('__cf_chl'):
            continue
        if lowered in _CF_COOKIE_NAMES and not _cf_cookie_passthrough_enabled():
            continue
        value = entry.get('value') if isinstance(entry, dict) else entry
        if value is None:
            continue
        result[str(name)] = str(value)
    return result


def _network():
    try:
        return Cfg().network
    except Exception:  # noqa: BLE001 - tests and standalone usage may not load config
        return None


def _request_candidate(url: str):
    """同站重定向手动跟随；跨站重定向在发送 Cookie 前停止。"""
    current = url
    network = _network()
    for _ in range(MAX_REDIRECTS + 1):
        parsed = urlsplit(current)
        if parsed.scheme not in ('http', 'https') or not _allowed_host(parsed.hostname):
            raise WebsiteError('[missavfix] 跳转到非 MissAV 域名，已停止请求以保护 Cookie')
        manual = None
        if network is not None:
            manual = manual_page(current, network, _browser_cookies(current, request.cookies))
        if manual is not None:
            response = manual
        else:
            cookies = {**_cookiecloud_cookies(current), **request.cookies}
            response = bounded_request(
                requests.get, current, headers=request.headers, proxies=request.proxies,
                cookies=cookies, timeout=request.timeout, allow_redirects=False,
            )
        if not getattr(response, 'url', None):
            response.url = current
        if response.status_code in (301, 302, 303, 307, 308):
            location = response.headers.get('Location')
            if not location:
                raise WebsiteError(f'[missavfix] 站点返回 HTTP {response.status_code} 但缺少跳转地址')
            target = urljoin(current, location)
            target_parsed = urlsplit(target)
            if target_parsed.scheme not in ('http', 'https') or not _allowed_host(target_parsed.hostname):
                raise WebsiteError('[missavfix] 跳转到非 MissAV 域名，已停止请求以保护 Cookie')
            current = target
            continue
        return response
    raise WebsiteError('[missavfix] 页面跳转次数过多')


def _clean_text(value, limit: int = 0) -> str:
    if not isinstance(value, str):
        return ''
    text = unescape(value)
    text = re.sub(r'<br\s*/?>', ' ', text, flags=re.I)
    text = re.sub(r'<[^>]+>', ' ', text)
    text = ' '.join(text.split())
    return text[:limit] if limit > 0 else text


def _meta_content(html, property_name: str, *, attr: str = 'property') -> str:
    return html.xpath(f"string((//meta[@{attr}='{property_name}']/@content)[1])")


def _code_pattern(code: str) -> str:
    if code.startswith('FC2-'):
        number = re.escape(code.split('-', 1)[1])
        return r'FC2(?:[\s_-]*PPV)?[\s_-]*' + number
    parts = [re.escape(part) for part in code.split('-')]
    return r'[\s_-]*'.join(parts)


def _clean_title(raw: str, code: str) -> str:
    text = _clean_text(raw)
    if not text:
        return ''
    for _ in range(2):
        stripped = _SITE_SUFFIX_RE.sub('', text).strip()
        if stripped == text:
            break
        text = stripped
    if text.casefold() in {'missav', 'missav.ws', 'missav.live', 'www.missav.live', 'www.missav.ws'}:
        return ''
    pattern = r'(?<![A-Za-z0-9])' + _code_pattern(code) + r'(?![A-Za-z0-9])'
    text = re.sub(r'^[\[\(【（]?\s*' + pattern + r'\s*[\]\)】）]?\s*[-–—_:：|｜]?\s*', '', text, count=1, flags=re.I)
    text = re.sub(r'\s*[-–—_:：|｜]\s*' + pattern + r'\s*$', '', text, count=1, flags=re.I)
    text = text.strip(' -–—_|｜:：')
    if not text or text.casefold() == code.casefold():
        return ''
    return text[:MAX_TITLE_CHARS]


def _title_texts(html) -> list[str]:
    values: list[str] = []
    for value in (
        _meta_content(html, 'og:title'),
        _meta_content(html, 'twitter:title', attr='name'),
        *(_clean_text(' '.join(node.itertext())) for node in html.xpath('//h1')),
        html.xpath('string(//title)'),
    ):
        text = _clean_text(value)
        if text:
            values.append(text)
    return list(dict.fromkeys(values))


def _extract_title(html, code: str) -> str:
    for raw in _title_texts(html):
        title = _clean_title(raw, code)
        if title:
            return title
    return ''


def _extract_plot(html) -> str:
    for value in (
        _meta_content(html, 'og:description'),
        _meta_content(html, 'description', attr='name'),
        _meta_content(html, 'twitter:description', attr='name'),
    ):
        plot = _clean_text(value, MAX_PLOT_CHARS)
        if plot:
            return plot
    return ''


def _image_dimensions(html, prop: str) -> tuple[int, int]:
    prefix = 'og:image' if prop == 'og:image' else 'twitter:image'

    def read(suffix: str) -> str:
        # OpenGraph dimensions use property=; Twitter cards commonly use
        # name= (and some mirrors use property=), so check both.
        value = _meta_content(html, prefix + suffix, attr='property')
        return value or _meta_content(html, prefix + suffix, attr='name')

    try:
        return int(read(':width')), int(read(':height'))
    except (TypeError, ValueError):
        return 0, 0


def _extract_cover(html, page_url: str) -> str | None:
    for prop, attr in (('og:image', 'property'), ('twitter:image', 'name')):
        raw = _meta_content(html, prop, attr=attr)
        if not raw:
            continue
        url = artwork_url(raw, page_url)
        if not url:
            continue
        parsed = urlsplit(url)
        if parsed.scheme not in ('http', 'https') or parsed.username is not None:
            continue
        if not _allowed_image_host(parsed.hostname):
            continue
        width, height = _image_dimensions(html, prop)
        if width and height:
            # 明确给出尺寸时必须为横图，避免把竖版 poster 当 fanart。
            if width <= height or width < 320:
                continue
            return url
        # 没有尺寸信息时只接受来源宿主可信且路径不像 poster/缩略图的地址。
        if _NON_FANART_RE.search(unescape(parsed.path)):
            continue
        return url
    return None


def _code_from_url(value: str, base: str = None) -> str | None:
    if not value:
        return None
    try:
        absolute = urljoin(base, value.strip()) if base else value.strip()
        parsed = urlsplit(absolute)
    except ValueError:
        return None
    if parsed.scheme not in ('http', 'https') or not _allowed_host(parsed.hostname):
        return None
    segments = [segment for segment in parsed.path.split('/') if segment]
    if not segments:
        return None
    return normalize_code(segments[-1])


def _canonical_url(html, final_url: str, requested: str) -> str:
    for value in (
        html.xpath("string((//link[@rel='canonical']/@href)[1])"),
        _meta_content(html, 'og:url'),
    ):
        candidate = urljoin(final_url, value.strip()) if value and value.strip() else ''
        if not candidate:
            continue
        parsed = urlsplit(candidate)
        if parsed.scheme in ('http', 'https') and _allowed_host(parsed.hostname):
            if _code_from_url(candidate) == requested:
                return candidate
    return ''


def _title_codes(texts) -> list[str]:
    codes: list[str] = []
    for text in texts:
        for token in _CODE_TOKEN_RE.findall(text or ''):
            code = normalize_code(token)
            if code and code not in codes:
                codes.append(code)
        for token in _CODE_COMPACT_RE.findall(text or ''):
            code = normalize_code(token)
            if code and code not in codes:
                codes.append(code)
    return codes


def _validate_code(html, final_url: str, final_host: str, requested: str, title_texts) -> None:
    if not _allowed_host(final_host):
        raise WebsiteError('[missavfix] 页面域名不属于 MissAV，未解析')
    canonical_code = _code_from_url(html.xpath("string((//link[@rel='canonical']/@href)[1])"), final_url)
    og_url_code = _code_from_url(_meta_content(html, 'og:url'), final_url)
    evidence = [canonical_code] if canonical_code else ([og_url_code] if og_url_code else [])
    if evidence and requested not in evidence:
        raise WrongCodeError(f'[missavfix] 页面规范地址对应其他番号，目标 {requested}')
    url_code = _code_from_url(final_url)
    if url_code:
        if url_code != requested:
            raise WrongCodeError(f'[missavfix] 页面地址对应其他番号，目标 {requested}')
        return
    if evidence:
        return
    title_codes = _title_codes(title_texts)
    if requested in title_codes:
        return
    if title_codes:
        raise WrongCodeError(f'[missavfix] 页面标题对应其他番号，目标 {requested}')
    raise WebsiteError('[missavfix] 无法从页面地址或标题确认目标番号')


def _parse_page(html, final_url: str, requested: str) -> dict:
    final_host = (urlsplit(final_url).hostname or '').lower()
    title_texts = _title_texts(html)
    _validate_code(html, final_url, final_host, requested, title_texts)
    title = _extract_title(html, requested)
    if not title:
        raise WebsiteError('[missavfix] 详情页缺少可用标题，可能是页面结构变化或错误页')
    plot = _extract_plot(html)
    cover = _extract_cover(html, final_url)
    canonical = _canonical_url(html, final_url, requested)
    return {
        'dvdid': requested,
        'title': title,
        'plot': plot or None,
        'cover': cover,
        'url': canonical or final_url,
    }


def _challenge_error(challenge_attempts) -> BrowserChallengeError:
    hosts = sorted({urlsplit(url).hostname or '' for url, _, _ in challenge_attempts if url})
    names = '、'.join(hosts) or 'missav.live、missav.ws'
    if any(clearance for _, _, clearance in challenge_attempts):
        return BrowserChallengeError(
            f'MissAV 返回 Cloudflare 人机验证；已携带 CookieCloud 中 {names} 的 Cookie，'
            '但未通过验证，cf_clearance 可能已过期或与当前出口 IP/UA 不匹配，请更新 CookieCloud 后重试'
        )
    return BrowserChallengeError(
        f'MissAV 要求 Cloudflare 人机验证；CookieCloud 未提供 {names} 的有效 cf_clearance/__cf_bm'
        '（或 JAVSP_CF_COOKIE_PASSTHROUGH 已关闭），请同步或更新 CookieCloud 后重试'
    )


def _is_login_page(response, html) -> bool:
    path = urlsplit(response.url).path.lower().rstrip('/')
    if any(path == item or path.startswith(item + '/') for item in _LOGIN_PATHS):
        return True
    return bool(html is not None and html.xpath("//input[translate(@type,'PASSWORD','password')='password']"))


def _fetch_detail(requested: str):
    """按配置入口与已知镜像取详情页，分类每一种失败。"""
    attempts = []
    challenge_attempts = []
    not_found_roots = 0
    wrong_code = None
    blocked = None
    credential = None
    last_error = None
    last_timeout = None
    last_network = None
    roots = _candidate_roots()
    for root in roots:
        url = f'{root}/cn/{_slug(requested)}'
        try:
            response = _request_candidate(url)
        except requests.Timeout as exc:
            last_timeout = exc
            attempts.append(('timeout', url))
            continue
        except requests.RequestException as exc:
            last_network = exc
            attempts.append(('network', url))
            continue
        except (SiteBlocked, CredentialError, WebsiteError) as exc:
            last_error = exc
            attempts.append(('error', url))
            continue
        status = int(getattr(response, 'status_code', 0) or 0)
        if status in (404, 410):
            not_found_roots += 1
            attempts.append(('not_found', url))
            continue
        if status == 429:
            raise SiteBlocked('[missavfix] HTTP 429 请求频率限制，已停止重试')
        if is_challenge(response):
            clearance = bool(set(_cookiecloud_cookies(url)) & _CF_COOKIE_NAMES)
            challenge_attempts.append((url, response, clearance))
            attempts.append(('challenge', url))
            continue
        if status == 401:
            credential = CredentialError('[missavfix] 站点要求登录，未作为影片页面解析')
            attempts.append(('login', url))
            continue
        if status == 403:
            blocked = SiteBlocked('[missavfix] 站点返回 HTTP 403 拒绝访问')
            attempts.append(('blocked', url))
            continue
        if status >= 400:
            last_error = WebsiteError(f'[missavfix] 站点返回 HTTP {status}')
            attempts.append(('http', url))
            continue
        if not response.content.strip():
            last_error = WebsiteError('[missavfix] 站点返回空页面')
            attempts.append(('empty', url))
            continue
        html = resp2html(response)
        if _is_login_page(response, html):
            credential = CredentialError('[missavfix] 返回登录或年龄确认页，未作为影片页面解析')
            attempts.append(('login', url))
            continue
        try:
            return _parse_page(html, response.url, requested), response
        except WrongCodeError as exc:
            wrong_code = exc
            attempts.append(('wrong_code', url))
            continue
        except MovieNotFoundError:
            not_found_roots += 1
            attempts.append(('not_found', url))
            continue
        except WebsiteError as exc:
            last_error = exc
            attempts.append(('parse', url))
            continue
    # Only an explicit not-found on every candidate mirror means the film is
    # absent; a single 404 must not hide another mirror's timeout, challenge
    # or block status.
    if (roots and not_found_roots == len(roots)
            and not (wrong_code is not None or challenge_attempts or blocked is not None
                     or credential is not None or last_timeout is not None
                     or last_network is not None or last_error is not None)):
        raise MovieNotFoundError(__name__, requested)
    if wrong_code is not None:
        raise wrong_code
    if challenge_attempts:
        network = _network()
        if network is not None and (
            getattr(network, 'flaresolverr_enabled', False) is True
            or getattr(network, 'manual_browser_enabled', False) is True
        ):
            url, response, _ = challenge_attempts[0]
            solved = browser_fallback(response, url, network, _browser_cookies(url, request.cookies))
            if solved is not None and not is_challenge(solved) and 200 <= solved.status_code < 300:
                html = resp2html(solved)
                return _parse_page(html, solved.url, requested), solved
            raise _challenge_error(challenge_attempts)
        raise _challenge_error(challenge_attempts)
    if blocked is not None:
        raise blocked
    if credential is not None:
        raise credential
    if last_timeout is not None:
        raise last_timeout
    if last_network is not None:
        raise last_network
    if last_error is not None:
        raise last_error
    raise WebsiteError('[missavfix] 未取得可用详情页')


def parse_data(movie: MovieInfo):
    requested = normalize_code(str(getattr(movie, 'dvdid', '') or '').strip())
    if not requested:
        raise MovieNotFoundError(__name__, str(getattr(movie, 'dvdid', '') or '(空番号)'))
    parsed, response = _fetch_detail(requested)
    movie.dvdid = parsed['dvdid']
    movie.title = parsed['title']
    movie.url = parsed['url']
    movie.plot = parsed['plot']
    if parsed['cover']:
        movie.cover = parsed['cover']
    # 站点没有剧照：preview_pics / preview_pic_groups 保持未设置，避免覆盖其他来源。


if __name__ == '__main__':
    logging.basicConfig(level=logging.DEBUG)
    movie = MovieInfo('SAMPLE-001')
    try:
        parse_data(movie)
        print(movie)
    except Exception as exc:  # noqa: BLE001 - manual debugging entry
        logger.error('%s', exc)
