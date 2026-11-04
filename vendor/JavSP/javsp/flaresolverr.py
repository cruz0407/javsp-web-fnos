"""Optional browser fallback for explicit Cloudflare challenges on HTML GETs."""
import logging
import os
import re
from urllib.parse import urlsplit, urlunsplit

import requests

from javsp.network_budget import bounded_request, remaining_seconds
from javsp.web.exceptions import SiteBlocked, WebsiteError, CredentialError, SitePermissionError

logger = logging.getLogger(__name__)
DEFAULT_URL = 'http://flaresolverr:8191/v1'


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


def _service_call(method, endpoint, **kwargs):
    """Do not leak service body, cookies or proxy credentials in exceptions."""
    try:
        with requests.Session() as client:
            client.trust_env = False
            response = bounded_request(getattr(client, method), endpoint, allow_redirects=False, **kwargs)
        if response.status_code != 200:
            raise WebsiteError(f'FlareSolverr 服务 HTTP {response.status_code}，请检查地址和容器状态')
        data = response.json()
        if not isinstance(data, dict):
            raise ValueError
        return data
    except WebsiteError:
        raise
    except (requests.RequestException, ValueError, TypeError):
        raise WebsiteError('FlareSolverr 连接失败、超时或响应无效；请检查配套容器、地址与 Docker 网络') from None


def solve(url, endpoint, timeout_seconds=20, browser_proxy='', cookies=None):
    endpoint = service_url(endpoint)
    proxy = browser_proxy_url(browser_proxy)
    target = urlsplit(url)
    if target.scheme not in ('http', 'https') or not target.hostname or target.username is not None:
        raise WebsiteError('FlareSolverr 目标地址无效')
    seconds = min(max(5, min(25, int(timeout_seconds))), remaining_seconds(30) - 2)
    if seconds < 1:
        raise WebsiteError('FlareSolverr 剩余抓取时间不足，已停止浏览器请求')
    payload = {'cmd': 'request.get', 'url': url, 'maxTimeout': int(seconds * 1000)}
    # FlareSolverr navigates before adding these cookies. Bind the original
    # host explicitly so a redirect cannot install login cookies on another host.
    login_cookies = [{'name': name, 'value': value, 'domain': target.hostname, 'path': '/'} for name, value in (cookies or {}).items()
                     if name.lower() not in ('cf_clearance', '__cf_bm', '_cfuvid')
                     and not name.lower().startswith('__cf_chl')]
    if login_cookies:
        payload['cookies'] = login_cookies
    if proxy:
        payload['proxy'] = {'url': proxy}
    data = _service_call('post', endpoint, timeout=seconds + 2, json=payload)
    if data.get('status') != 'ok':
        raise SiteBlocked('FlareSolverr 未取得可用页面；请检查服务日志或使用其他数据源')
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
        raise SiteBlocked('FlareSolverr 返回的页面仍被拦截或验证未完成，未交给影片解析器')
    logger.info('FlareSolverr 已取得浏览器页面，继续解析')
    return result


def fallback(response, url, network, cookies):
    if getattr(network, 'flaresolverr_enabled', False) is not True or not is_challenge(response):
        return response
    logger.info('检测到 Cloudflare 挑战，尝试 FlareSolverr 浏览器备用请求')
    return solve(url, getattr(network, 'flaresolverr_url', ''),
                 getattr(network, 'flaresolverr_timeout', 20),
                 getattr(network, 'flaresolverr_proxy', ''), cookies)


def health(endpoint):
    endpoint = service_url(endpoint)
    data = _service_call('get', endpoint.removesuffix('/v1') + '/', timeout=5)
    if data.get('msg') != 'FlareSolverr is ready!' or not isinstance(data.get('version'), str):
        raise WebsiteError('目标服务未返回 FlareSolverr 就绪状态，请检查服务地址')
    return {'ok': True, 'version': data['version'][:80]}
