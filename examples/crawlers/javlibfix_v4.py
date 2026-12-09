"""JavLibrary v4：配套公共 FlareSolverr、CookieCloud 与 NAS 人工验证。

需使用已更新的 javsp-web-fnos。在实际使用的预设“网络”开启 FlareSolverr，
按需开启人工接管。无需在脚本内另填服务地址或复制 Cookie。
"""
import logging
import re
from urllib.parse import urljoin, urlencode, urlsplit, urlunsplit

import requests

from javsp.config import Cfg, CrawlerID
from javsp.datatype import MovieInfo
from javsp.flaresolverr import is_challenge
from javsp.web.base import Request, resp2html
from javsp.web.exceptions import (
    CrawlerError, CredentialError, MovieDuplicateError, MovieNotFoundError,
    BrowserChallengeError, SiteBlocked, SitePermissionError, WebsiteError,
)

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


def first_text(node, expression, default=''):
    values = node.xpath(expression)
    return str(values[0]).strip() if values else default


def parse_data(movie: MovieInfo):
    """保留编号匹配与非蓝光选择，缺失可选字段不使整部影片失败。"""
    requested = movie.dvdid.strip()
    search_url = base_url.rstrip('/') + '/cn/vl_searchbyid.php?' + urlencode({'keyword': requested})
    response, html = get_page(search_url)
    new_url = response.url
    if not html.xpath("//div[@id='video_info']"):
        cards = html.xpath("//div[contains(concat(' ', normalize-space(@class), ' '), ' video ')][@id]/a[@href]")
        matches = []
        for card in cards:
            value = first_text(card, "div[contains(concat(' ', normalize-space(@class), ' '), ' id ')]/text()")
            if value.casefold() == requested.casefold():
                matches.append(card)
        if not matches:
            if not html.xpath("//*[@id='videos']") and not cards:
                raise WebsiteError('[javlibfix-v4] 页面缺少搜索结果和影片区域，可能为验证页或网站布局变化')
            raise MovieNotFoundError(__name__, requested)
        urls = [urljoin(response.url, card.get('href')) for card in matches]
        if len(matches) == 2:
            non_bluray = [card for card in matches if not re.search(r'ブルーレイディスク|blu[ -]?ray', card.get('title') or '', re.I)]
            if len(non_bluray) == 1:
                selected = non_bluray[0]
            else:
                raise MovieDuplicateError(__name__, requested, len(matches), urls)
        elif len(matches) == 1:
            selected = matches[0]
        else:
            raise MovieDuplicateError(__name__, requested, len(matches), urls)
        response, html = get_page(urljoin(response.url, selected.get('href')))
        new_url = response.url

    containers = html.xpath("//div[@id='rightcolumn']")
    infos = html.xpath("//div[@id='video_info']")
    if not containers or not infos:
        raise WebsiteError('[javlibfix-v4] 页面缺少影片详情区域')
    container, info = containers[0], infos[0]
    title = first_text(container, './/h3/a/text()')
    cover = first_text(container, ".//img[@id='video_jacket_img']/@src")
    dvdid = first_text(info, "div[@id='video_id']//td[contains(concat(' ', normalize-space(@class), ' '), ' text ')]/text()")
    if not title or not cover or not dvdid:
        raise WebsiteError('[javlibfix-v4] 详情页缺少番号、标题或封面')
    if dvdid.casefold() != requested.casefold():
        raise WebsiteError('[javlibfix-v4] 返回番号与查询不匹配，未采用该影片资料')
    movie.dvdid = dvdid
    parsed = urlsplit(new_url)
    movie.url = permanent_url + parsed.path + ('?' + parsed.query if parsed.query else '')
    movie.title = re.sub(re.escape(dvdid), '', title, count=1, flags=re.I).strip()
    movie.cover = urljoin(new_url, cover)
    date = first_text(info, "div[@id='video_date']//td[@class='text']/text()")
    if date and date != '0000-00-00':
        movie.publish_date = date
    duration = first_text(info, "div[@id='video_length']//span[@class='text']/text()")
    minutes = re.search(r'\d+', duration)
    if minutes:
        movie.duration = minutes.group(0)
    for attr, css in (('director', 'director'), ('producer', 'maker'), ('publisher', 'label'), ('score', 'score')):
        expression = f".//span[@class='{css}']/text()" if attr == 'score' else f".//span[@class='{css}']/a/text()"
        value = first_text(info, expression)
        if value:
            setattr(movie, attr, value.strip('()') if attr == 'score' else value)
    movie.genre = [value.strip() for value in info.xpath(".//span[@class='genre']/a/text()") if value.strip()]
    movie.actress = [value.strip() for value in info.xpath(".//span[@class='star']/a/text()") if value.strip()]


if __name__ == '__main__':
    logging.basicConfig(level=logging.INFO)
    movie = MovieInfo('SSNI-497')
    try:
        parse_data(movie)
        print(movie)
    except CrawlerError as exc:
        logger.error('%s', exc)
