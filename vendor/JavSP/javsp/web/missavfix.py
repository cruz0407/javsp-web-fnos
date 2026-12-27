"""从 MissAV 详情页抓取横版 fanart（cover）与简介（plot）。

可选修复版来源，默认不进入任何刮削/文案预设。站点只提供封面横图与简介，
不提供剧照：本模块从不写入 ``preview_pics`` / ``preview_pic_groups``。

每跳仅从任务 CookieCloud 快照按域注入（missav.live / missav.ws 及其子域）。
遇挑战按镜像回退，仍失败则脱敏提示同步，不调用人工验证或 FlareSolverr。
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
from javsp.cookiecloud import cf_cookie_passthrough_enabled, request_cookie_entries, request_cookies
from javsp.datatype import MovieInfo
from javsp.flaresolverr import is_challenge
from javsp.network_budget import bounded_request
from javsp.web.base import Request, resp2html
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
# 发现页只访问 .live；配置的合法入口与 .ws 作为独立的后备镜像。
KNOWN_ROOTS = ('https://missav.live', 'https://missav.ws')
# 只对这些域名（含子域）发送 CookieCloud Cookie 与解析页面。
ALLOWED_HOSTS = ('missav.live', 'missav.ws')
# 页面 fanart 只接受这些图片宿主（含子域），避免把未知小图当作 cover。
IMAGE_HOSTS = ('surrit.com', 'missav.live', 'missav.ws')
MAX_HOPS = 4
MAX_PLOT_CHARS = 4000
MAX_TITLE_CHARS = 500
_NON_FANART_RE = re.compile(
    r'(?:^|[/_.-])(?:poster|thumb|thumbnail|preview|sample|still|small|mini)(?:[/_.-]|$)', re.I)
_LOGIN_PATHS = ('/login', '/signin', '/sign_in', '/users/sign_in')
_AGE_PATHS = ('/doc/driver-verify', '/age_check', '/age-check', '/age_verification', '/age-verification')
_CODE_TOKEN_RE = re.compile(r'[A-Za-z0-9]+(?:[-_][A-Za-z0-9]+)+')
_CODE_COMPACT_RE = re.compile(r'(?<![A-Za-z0-9])[A-Za-z]{2,10}\d{1,8}(?![A-Za-z0-9])')
_SITE_SUFFIX_RE = re.compile(r'(?:\s*[-–—|｜:：]\s*|\s+)MissAV(?:\.(?:ws|live))?\s*$', re.I)

# 与 discovery.Client.FetchMoreHTML 保持一致；详情页另按每跳 URL 选择任务快照。
request = Request(cookiecloud_only=True)
request.headers = {
    'Accept': 'text/html',
    'Accept-Language': 'en,ja;q=0.8',
    'User-Agent': 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 '
                  '(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
    'Accept-Encoding': 'gzip, deflate',
}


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


def _origin(value) -> str:
    try:
        parsed = urlsplit(str(value or '').strip())
        if parsed.scheme != 'https' or parsed.port not in (None, 443) or parsed.username is not None:
            return ''
    except ValueError:
        return ''
    host = parsed.hostname or ''
    if not re.fullmatch(r'[a-z0-9.-]+', host) or not _allowed_host(host):
        return ''
    return urlunsplit(('https', host.rstrip('.'), '', '', ''))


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
    for root in (permanent_url, _configured_root(), *KNOWN_ROOTS):
        origin = _origin(root)
        if origin and origin not in roots:
            roots.append(origin)
    return roots


def _request_candidate(url: str):
    """同站重定向手动跟随；跨站重定向在发送 Cookie 前停止。"""
    current = url
    site = None
    for _ in range(MAX_HOPS):
        origin = _origin(current)
        if not origin:
            raise WebsiteError('[missavfix] 跳转到非 MissAV 域名或不安全地址，已停止请求以保护 Cookie')
        host = urlsplit(origin).hostname or ''
        if site is None:
            site = next(root for root in ALLOWED_HOSTS if host == root or host.endswith('.' + root))
        elif host != site and not host.endswith('.' + site):
            raise WebsiteError('[missavfix] 不跟随跨镜像跳转，改用独立入口')
        cookies = request_cookies(request_cookie_entries(current))
        response = bounded_request(
            requests.get, current, headers=request.headers, proxies=request.proxies,
            cookies=cookies, timeout=(min(4, request.timeout), min(8, request.timeout)),
            allow_redirects=False,
        )
        if not getattr(response, 'url', None):
            response.url = current
        if response.status_code in (301, 302, 303, 307, 308) and not is_challenge(response):
            location = response.headers.get('Location')
            if not location:
                raise WebsiteError(f'[missavfix] 站点返回 HTTP {response.status_code} 但缺少跳转地址')
            try:
                current = urljoin(current, location)
            except ValueError:
                raise WebsiteError('[missavfix] 跳转地址无效') from None
            continue
        return response, urlsplit(current).hostname, bool(cookies.get('cf_clearance'))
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


def _challenge_error(challenge_attempts, attempts) -> BrowserChallengeError:
    details = []
    for host, clearance in dict.fromkeys(challenge_attempts):
        if not cf_cookie_passthrough_enabled():
            reason = 'JAVSP_CF_COOKIE_PASSTHROUGH 透传已关闭'
        elif clearance:
            reason = '已携带 cf_clearance 仍被挑战，可能已过期或与 UA/出口 IP 不匹配'
        elif not os.environ.get('JAVSP_COOKIECLOUD_FILE'):
            reason = '未提供任务快照，未携带 cf_clearance'
        else:
            reason = 'cf_clearance 缺失或已过期，请核对域名与路径匹配'
        details.append(f'{host}：{reason}')
    # 只列入口和固定分类，不把请求路径、响应或底层异常放进诊断。
    others = [f'{urlsplit(url).hostname}：{kind}' for kind, url in attempts if kind != 'challenge']
    if others:
        details.append('其他入口：' + '、'.join(others))
    return BrowserChallengeError('MissAV Cloudflare 验证；请检查 CookieCloud 同步后重试；' + '；'.join(details))


def _login_reason(response, html, requested: str) -> str:
    path = urlsplit(response.url).path.lower().rstrip('/')
    # 同站跳转可能添加镜像和语言前缀，如 /dm123/cn/login。
    path = re.sub(r'^(?:/dm\d+)?(?:/[a-z]{2}(?:-[a-z]{2})?)?(?=/)', '', path)
    for paths, reason in ((_LOGIN_PATHS, 'login_path'), (_AGE_PATHS, 'age_path')):
        if any(path == item or path.startswith(item + '/') for item in paths):
            return reason
    fields = html.xpath("//input[translate(@type,'PASSWORD','password')='password']") if html is not None else []
    if not fields:
        return ''
    # 只忽略附属导航或弹窗里的密码框，且须有独立的影片证据；请求 URL 本身不算。
    ancillary = "ancestor::*[self::nav or self::header or self::dialog or @role='dialog' or @hidden or @aria-hidden='true']"
    if (all(field.xpath(ancillary) for field in fields)
            and requested in _title_codes(_title_texts(html))
            and _canonical_url(html, response.url, requested)
            and (_extract_plot(html) or _extract_cover(html, response.url))):
        return ''
    return 'login_password'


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
            response, host, clearance = _request_candidate(url)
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
            challenge_attempts.append((host, clearance))
            attempts.append(('challenge', url))
            continue
        if status == 401:
            credential = CredentialError('[missavfix] HTTP 401 站点要求登录，未作为影片页面解析')
            attempts.append(('login_401', url))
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
        reason = _login_reason(response, html, requested)
        if reason:
            credential = CredentialError(f'[missavfix] 返回登录或年龄确认页（{reason}），未作为影片页面解析')
            attempts.append((reason, url))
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
        raise _challenge_error(challenge_attempts, attempts)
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
