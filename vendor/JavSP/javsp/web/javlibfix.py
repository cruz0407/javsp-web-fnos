"""JavLibrary v4：配套公共 FlareSolverr、CookieCloud 与 NAS 人工验证。

需使用已更新的 javsp-web-fnos。在实际使用的预设“网络”开启 FlareSolverr，
按需开启人工接管。无需在脚本内另填服务地址或复制 Cookie。
"""
import logging
from urllib.parse import urlencode, urlsplit, urlunsplit

import requests

from javsp.config import Cfg, CrawlerID
from javsp.datatype import MovieInfo
from javsp.flaresolverr import is_challenge
from javsp.web._javlib_detail import parse_detail, select_detail_url
from javsp.web.base import Request, resp2html
from javsp.web.exceptions import CrawlerError, CredentialError, BrowserChallengeError, SiteBlocked, SitePermissionError, WebsiteError

logger = logging.getLogger(__name__)
permanent_url = 'https://www.javlibrary.com'
base_url = permanent_url
request = Request(use_scraper=True)
request.headers['Accept-Language'] = 'zh-TW,zh;q=0.9,zh-CN;q=0.8,en;q=0.5'


def candidate_urls(url):
    """优先当前有效入口/主站；仅连接错误时回退配置镜像。"""
    parsed = urlsplit(url)
    configured = str(Cfg().network.proxy_free.get(CrawlerID.javlib) or '').strip()
    roots = [base_url, permanent_url, configured]
    result = [url]
    for root in roots:
        target = urlsplit(root)
        if target.scheme not in ('http', 'https') or not target.hostname or target.username is not None:
            continue
        candidate = urlunsplit((target.scheme, target.netloc, parsed.path, parsed.query, ''))
        if candidate not in result:
            result.append(candidate)
    return result


def get_page(url):
    """公共 Request 负责自动/人工验证、域名 Cookie 和有限等待预算。"""
    global base_url
    failures = []
    for candidate in candidate_urls(url):
        try:
            response = request.get(candidate, delay_raise=True)
        except BrowserChallengeError as exc:
            failures.append(f'{urlsplit(candidate).hostname}: {exc}')
            continue
        except (CredentialError, SitePermissionError, SiteBlocked, WebsiteError):
            raise  # 不吞掉取消、站点权限或非挑战类故障
        except requests.RequestException as exc:
            failures.append(f'{urlsplit(candidate).hostname}: {type(exc).__name__}')
            continue
        if response.status_code == 429:
            raise SiteBlocked('[javlibfix-v4] HTTP 429，站点限流，停止重试')
        if is_challenge(response):
            raise SiteBlocked('[javlibfix-v4] 仍返回 CF 挑战，请检查测试预设的 FlareSolverr 或人工接管设置')
        if not 200 <= response.status_code < 300:
            raise WebsiteError(f'[javlibfix-v4] 网站返回 HTTP {response.status_code}')
        if not response.content.strip():
            raise WebsiteError('[javlibfix-v4] 网站返回空页面')
        path = urlsplit(response.url).path.lower().rstrip('/')
        if path in ('/login', '/signin', '/users/sign_in', '/doc/driver-verify'):
            raise CredentialError('[javlibfix-v4] 返回登录/年龄确认页，请检查对应域名登录状态')
        if path in ('/pay', '/subscribe', '/payments'):
            raise SitePermissionError('[javlibfix-v4] 返回订阅或权限页面')
        html = resp2html(response)
        if html.xpath("//input[translate(@type,'PASSWORD','password')='password']"):
            raise CredentialError('[javlibfix-v4] 返回登录表单，未作为影片页面解析')
        final = urlsplit(response.url)
        base_url = urlunsplit((final.scheme, final.netloc, '', '', ''))
        return response, html
    raise WebsiteError('[javlibfix-v4] 主站和配置镜像均未取得可用页面：' + ' | '.join(failures))


def parse_data(movie: MovieInfo):
    """请求 JavLibrary 搜索或详情，再校验和提取影片资料。"""
    requested = movie.dvdid.strip()
    search_url = base_url.rstrip('/') + '/cn/vl_searchbyid.php?' + urlencode({'keyword': requested})
    response, html = get_page(search_url)
    if not html.xpath("//div[@id='video_info']"):
        response, html = get_page(select_detail_url(html, response.url, requested))
    parse_detail(movie, html, response.url, permanent_url)


if __name__ == '__main__':
    logging.basicConfig(level=logging.INFO)
    movie = MovieInfo('SSNI-497')
    try:
        parse_data(movie)
        print(movie)
    except CrawlerError as exc:
        logger.error('%s', exc)
