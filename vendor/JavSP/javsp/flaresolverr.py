"""Optional browser fallback for explicit Cloudflare challenges on HTML GETs."""
import contextlib
import contextvars
import logging
import os
import re
import threading
from urllib.parse import urlsplit, urlunsplit

import requests

from javsp.network_budget import bounded_request, remaining_seconds, network_deadline, deadline_sleep
from javsp.web.exceptions import SiteBlocked, BrowserChallengeError, WebsiteError, CredentialError, SitePermissionError

logger = logging.getLogger(__name__)
DEFAULT_URL = 'http://flaresolverr:8191/v1'
MAX_WAIT_SECONDS = 60
SERVICE_OVERHEAD_SECONDS = 15
_manual_state = threading.local()
# In-process callers (plot copy, discovery) must pass their own task capability
# instead of writing os.environ, which would leak one task's token to another.
_manual_capability = contextvars.ContextVar('javsp_manual_browser', default=None)
# Scrape aggregation may defer a JavLibrary manual session until every other
# enabled source has failed; the gate is scoped to that crawler thread/round.
_manual_deferral = contextvars.ContextVar('javsp_manual_deferral', default=None)


def manual_capability():
    """The task-scoped capability for this call, else the worker's environment."""
    override = _manual_capability.get()
    if override is not None:
        return override
    return {'url': os.environ.get('JAVSP_MANUAL_BROWSER_URL', ''),
            'token': os.environ.get('JAVSP_MANUAL_BROWSER_TOKEN', '')}


@contextlib.contextmanager
def use_manual_browser(environment):
    """Scope one registered token to this thread's crawler call; no global state."""
    value = None
    if environment:
        value = {'url': str(environment.get('JAVSP_MANUAL_BROWSER_URL') or ''),
                 'token': str(environment.get('JAVSP_MANUAL_BROWSER_TOKEN') or '')}
    token = _manual_capability.set(value)
    try:
        yield
    finally:
        _manual_capability.reset(token)


@contextlib.contextmanager
def defer_manual_verification(gate):
    """Ask ``gate()`` before creating a manual browser session."""
    token = _manual_deferral.set(gate)
    try:
        yield
    finally:
        _manual_deferral.reset(token)


def service_url(value):
    value = str(value or '').strip() or os.environ.get('FLARESOLVERR_URL', '').strip() or DEFAULT_URL
    try:
        parsed = urlsplit(value)
        if (parsed.scheme not in ('http', 'https') or not parsed.hostname or not parsed.port and parsed.netloc.endswith(':')
                or parsed.username is not None or parsed.password is not None or parsed.query or parsed.fragment):
            raise ValueError
    except ValueError:
        raise ValueError('FlareSolverr 地址需为 HTTP(S)，不能包含账号、密码、查询参数或片段') from None
    path = parsed.path.rstrip('/')
    if not path.endswith('/v1'):
        path += '/v1'
    return urlunsplit((parsed.scheme, parsed.netloc, path, '', ''))


def browser_proxy_url(value):
    value = str(value or '').strip()
    if not value:
        return ''
    try:
        parsed = urlsplit(value)
        if (parsed.scheme not in ('http', 'socks4', 'socks5') or not parsed.hostname or not parsed.port
                or parsed.username is not None or parsed.password is not None or parsed.path not in ('', '/')
                or parsed.query or parsed.fragment):
            raise ValueError
    except ValueError:
        raise ValueError('浏览器代理需为 http/socks4/socks5 地址与端口；此接口不支持认证代理') from None
    return value.rstrip('/')


def is_challenge(response):
    if response.status_code == 429:
        return False
    if str(response.headers.get('cf-mitigated', '')).lower() == 'challenge':
        return True
    if response.status_code not in (200, 403, 503):
        return False
    sample = response.text[:256_000].lower()
    return bool(re.search(r'<title[^>]*>\s*(?:just a moment|attention required)', sample)
                and any(marker in sample for marker in ('cloudflare', 'cf-chl', '/cdn-cgi/challenge-platform/')))


def _safe_service_detail(data, limit=160):
    """Keep a short control-plane detail without URLs or credential values."""
    if not isinstance(data, dict):
        return ''
    value = data.get('detail')
    if not isinstance(value, str):
        return ''
    value = re.sub(r'[\x00-\x1f\x7f]+', ' ', value)
    value = re.sub(r'[a-zA-Z][a-zA-Z0-9+.-]*://\S+', '<url>', value)
    value = re.sub(
        r'(?i)\b([a-z0-9_-]*(?:token|secret|session|passwd|password|auth|cookie|key)[a-z0-9_-]*)=([^&\s;,]+)',
        r'\1=<redacted>', value)
    value = re.sub(r'\s+', ' ', value).strip()
    return value[:limit]


def _service_error(response, challenge_errors=False, service='flaresolverr'):
    """Map a service error without echoing cookies, target URLs or proxy credentials."""
    try:
        data = response.json()
    except (ValueError, TypeError):
        data = None
    if service == 'manual':
        detail = _safe_service_detail(data)
        if detail:
            return WebsiteError(f'人工验证服务：{detail}')
        if response.status_code in (401, 403):
            return WebsiteError('人工验证任务令牌无效或已过期，请重新开始任务')
        if response.status_code == 404:
            return WebsiteError('人工验证请求不存在、已过期或任务不匹配')
        if response.status_code == 503:
            return WebsiteError('人工验证浏览器不可用；请检查 Web 面板的人工验证组件')
        return WebsiteError(f'人工验证服务 HTTP {response.status_code}，请检查 Web 面板人工验证状态')
    message = data.get('message') if isinstance(data, dict) else ''
    if challenge_errors and isinstance(message, str) and 'challenge' in message.casefold():
        if 'timeout' in message.casefold():
            return BrowserChallengeError('FlareSolverr 在设定的浏览器等待时间内未通过站点挑战；请提高“浏览器等待秒数”或改用其他数据源')
        return BrowserChallengeError('FlareSolverr 未能通过站点挑战；请检查服务日志或改用其他数据源')
    return WebsiteError(f'FlareSolverr 服务 HTTP {response.status_code}，请检查地址和容器状态')


def _service_call(method, endpoint, challenge_errors=False, service='flaresolverr', **kwargs):
    """Do not leak service body, cookies or proxy credentials in exceptions."""
    failure_message = (
        '人工验证服务连接失败、超时或响应无效；请检查 Web 面板的人工验证窗口或稍后重试'
        if service == 'manual' else
        'FlareSolverr 连接失败、超时或响应无效；请检查配套容器、地址与 Docker 网络')
    try:
        with requests.Session() as client:
            client.trust_env = False
            response = bounded_request(getattr(client, method), endpoint, allow_redirects=False, **kwargs)
        if response.status_code != 200:
            raise _service_error(response, challenge_errors, service)
        data = response.json()
        if not isinstance(data, dict):
            raise ValueError
        return data
    except WebsiteError:
        raise
    except (requests.RequestException, ValueError, TypeError):
        raise WebsiteError(failure_message) from None


def _cf_cookie_passthrough_enabled():
    return os.environ.get('JAVSP_CF_COOKIE_PASSTHROUGH', '1').strip().lower() not in ('0', 'false', 'off', 'no')


def _payload_cookies(url, cookies):
    """Bind cookies to the original host; only CookieCloud metadata carries clearance."""
    target = urlsplit(url)
    result = []
    for name, entry in (cookies or {}).items():
        metadata = entry if isinstance(entry, dict) else None
        value = str(metadata.get('value') if metadata is not None else entry)
        lowered = str(name).lower()
        if lowered == '_cfuvid' or lowered.startswith('__cf_chl'):
            continue
        if lowered in ('cf_clearance', '__cf_bm'):
            if metadata is None or not _cf_cookie_passthrough_enabled():
                continue
        item = {'name': str(name), 'value': value, 'domain': target.hostname, 'path': '/'}
        if metadata is not None:
            domain = str(metadata.get('domain') or '').strip().lower()
            bare = domain.lstrip('.')
            if bare and (target.hostname == bare or target.hostname.endswith('.' + bare)):
                item['domain'] = domain
            path = str(metadata.get('path') or '/')
            if path.startswith('/'):
                item['path'] = path
        result.append(item)
    return result


def solve(url, endpoint, timeout_seconds=60, browser_proxy='', cookies=None):
    endpoint = service_url(endpoint)
    proxy = browser_proxy_url(browser_proxy)
    target = urlsplit(url)
    if target.scheme not in ('http', 'https') or not target.hostname or target.username is not None:
        raise WebsiteError('FlareSolverr 目标地址无效')
    limit = max(5, min(MAX_WAIT_SECONDS, int(timeout_seconds)))
    seconds = min(limit, remaining_seconds(limit + 2) - 2)
    if seconds < 1:
        raise WebsiteError('FlareSolverr 剩余抓取时间不足，已停止浏览器请求')
    payload = {'cmd': 'request.get', 'url': url, 'maxTimeout': int(seconds * 1000)}
    browser_cookies = _payload_cookies(url, cookies)
    if browser_cookies:
        payload['cookies'] = browser_cookies
    if proxy:
        payload['proxy'] = {'url': proxy}
    data = _service_call('post', endpoint, challenge_errors=True, timeout=seconds + SERVICE_OVERHEAD_SECONDS, json=payload)
    if data.get('status') != 'ok':
        raise BrowserChallengeError('FlareSolverr 未取得可用页面；请检查服务日志或使用其他数据源')
    solution = data.get('solution')
    if not isinstance(solution, dict):
        raise WebsiteError('FlareSolverr 响应缺少页面结果')
    body, status, final_url = solution.get('response'), solution.get('status'), solution.get('url')
    if (not isinstance(body, str) or not body.strip() or not isinstance(status, int)
            or isinstance(status, bool) or not isinstance(final_url, str)):
        raise WebsiteError('FlareSolverr 返回空页面或无效结果')
    final = urlsplit(final_url)
    if final.scheme not in ('http', 'https') or not final.hostname or final.username is not None:
        raise WebsiteError('FlareSolverr 返回无效页面地址')
    path = final.path.lower().rstrip('/')
    if path in ('/login', '/signin', '/sign_in', '/users/sign_in', '/doc/driver-verify'):
        raise CredentialError('浏览器返回登录或年龄确认页，请更新对应域名 Cookie 或完成站点验证')
    if path in ('/pay', '/payments', '/subscribe'):
        raise SitePermissionError('浏览器返回订阅或权限页面，当前账号无法读取影片资料')
    result = requests.Response()
    result.url, result.status_code, result.encoding = final_url, status, 'utf-8'
    result._content, result._content_consumed = body.encode('utf-8'), True
    result.headers['Content-Type'] = 'text/html; charset=utf-8'
    if status == 429:
        raise SiteBlocked('FlareSolverr 访问目标网站受到限流（HTTP 429），停止重试')
    if not 200 <= status < 300 or is_challenge(result):
        raise BrowserChallengeError('FlareSolverr 返回的页面仍被拦截或验证未完成，未交给影片解析器')
    logger.info('FlareSolverr 已取得浏览器页面，继续解析')
    return result


def fallback(response, url, network, cookies):
    if not is_challenge(response):
        return response
    if getattr(network, 'flaresolverr_enabled', False) is True:
        logger.info('检测到 Cloudflare 挑战，尝试 FlareSolverr 浏览器备用请求')
        try:
            return solve(url, getattr(network, 'flaresolverr_url', ''),
                         getattr(network, 'flaresolverr_timeout', 60),
                         getattr(network, 'flaresolverr_proxy', ''), cookies)
        except (SiteBlocked, WebsiteError, ValueError, requests.RequestException):
            if getattr(network, 'manual_browser_enabled', False) is not True: raise
    if getattr(network, 'manual_browser_enabled', False) is True:
        return manual_solve(url, network, cookies)
    return response


def manual_solve(url, network, cookies):
    gate = _manual_deferral.get()
    if gate is not None:
        gate()
    capability = manual_capability()
    endpoint = capability['url']
    token = capability['token']
    parsed = urlsplit(endpoint)
    if (not token or parsed.scheme not in ('http', 'https') or parsed.hostname != '127.0.0.1'
            or parsed.path != '/api/manual-browser/internal/fetch'):
        raise WebsiteError('人工验证需要在更新后的 Web 面板任务或爬虫测试中运行')
    # Direct-TLS deployments call the same process over loopback. The callback
    # certificate may target the public hostname, so local verification is off.
    local = {'verify': False} if parsed.scheme == 'https' else {}
    seconds = min(int(getattr(network, 'manual_browser_timeout', 180)), remaining_seconds(310) - 5)
    if seconds < 1: raise WebsiteError('剩余任务时间不足，无法等待人工验证')
    headers = {'X-Javsp-Browser-Token': token}
    logger.info('自动验证未取得页面，等待人工验证；请在 Web 面板打开验证窗口')
    with network_deadline(seconds + 5):
        data = _service_call('post', endpoint, timeout=5, headers=headers, service='manual', **local, json={
            'url': url, 'timeout': seconds, 'cookies': cookies,
            'proxy': getattr(network, 'flaresolverr_proxy', '')})
        job_id = data.get('job_id')
        if not isinstance(job_id, str) or not re.fullmatch(r'[\w-]+', job_id):
            raise WebsiteError('人工验证服务未返回请求编号')
        while True:
            data = _service_call('get', endpoint.removesuffix('/fetch') + '/result/' + job_id, timeout=5, headers=headers, service='manual', **local)
            if data.get('state') == 'error':
                raise SiteBlocked(str(data.get('error') or '人工验证失败'))
            if data.get('state') == 'done':
                result = data.get('result') or {}
                body, final_url = result.get('response'), result.get('url')
                if not isinstance(body, str) or not body.strip() or not isinstance(final_url, str):
                    raise WebsiteError('人工验证未返回有效页面')
                final = urlsplit(final_url)
                if final.scheme not in ('http', 'https') or not final.hostname: raise WebsiteError('人工验证返回无效网址')
                if final.hostname.casefold() != urlsplit(url).hostname.casefold():
                    raise SiteBlocked('人工验证跳转到其他网站，已停止解析以隔离登录 Cookie')
                response = requests.Response()
                response.status_code = 200; response.url = final_url; response.encoding = 'utf-8'
                response._content = body.encode('utf-8'); response._content_consumed = True
                if is_challenge(response): raise SiteBlocked('人工验证仍未完成')
                _manual_state.verified = (token, urlsplit(url).hostname)
                logger.info('人工验证完成，使用原浏览器页面继续解析')
                return response
            if data.get('state') != 'pending': raise WebsiteError('人工验证服务状态无效')
            deadline_sleep(.5)


def manual_budget(network, base):
    if getattr(network, 'manual_browser_enabled', False) is True:
        return base + 2 * (int(getattr(network, 'manual_browser_timeout', 180)) + 5)
    return base


def manual_page(url, network, cookies):
    """After handoff, read subsequent pages in this crawler's same browser."""
    key = (manual_capability()['token'], urlsplit(url).hostname)
    if getattr(network, 'manual_browser_enabled', False) is True and getattr(_manual_state, 'verified', None) == key:
        return manual_solve(url, network, cookies)
    return None


def health(endpoint):
    endpoint = service_url(endpoint)
    data = _service_call('get', endpoint.removesuffix('/v1') + '/', timeout=5)
    if data.get('msg') != 'FlareSolverr is ready!' or not isinstance(data.get('version'), str):
        raise WebsiteError('目标服务未返回 FlareSolverr 就绪状态，请检查服务地址')
    return {'ok': True, 'version': data['version'][:80]}
