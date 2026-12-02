"""从 JavBus 抓取数据"""

import logging
from urllib.parse import urlsplit, urljoin

from javsp.web.base import Request, resp2html
from javsp.web.exceptions import *
from javsp.config import Cfg, CrawlerID
from javsp.datatype import MovieInfo, GenreMap
from javsp.chromium import get_browsers_cookies
from javsp.web.mirrors import get_with_mirror_fallback


logger = logging.getLogger(__name__)
genre_map = GenreMap('data/genre_javbus.csv')

permanent_url = 'https://www.javbus.com'

if Cfg().network.proxy_server is not None:
    base_url = permanent_url
else:
    base_url = str(Cfg().network.proxy_free[CrawlerID.javbus])


def create_request(cookies=None):
    """创建独立请求实例，更换 Cookie 时重新创建。"""
    req = Request(use_scraper=True)
    req.headers['Accept-Language'] = (
        'zh-TW,zh;q=0.9,zh-CN;q=0.8,en;q=0.5'
    )

    if cookies is not None:
        # 沿用你提供的 JavDB 模块中的赋值方式。
        req.cookies = cookies

    return req


request = create_request()


def get_site_host(site):
    """兼容 site 为域名或完整 URL 的情况。"""
    value = str(site or '').strip().lstrip('.')
    if not value:
        return ''

    if '://' not in value and not value.startswith('//'):
        value = 'https://' + value

    return (urlsplit(value).hostname or '').lower()


def get_javbus_cookies_pool():
    """从现有 Cookie 来源读取 JavBus 对应的凭据。"""
    try:
        items = get_browsers_cookies()
    except Exception as exc:
        raise CredentialError(
            f'JavBus: 无法读取浏览器或 CookieCloud 的 Cookie：{exc}'
        ) from exc

    # 允许 JavBus 主域名和配置中的镜像域名。
    allowed_hosts = {'javbus.com', get_site_host(base_url)}
    allowed_hosts.discard('')

    pool = []

    for item in items or []:
        site_host = get_site_host(item.get('site'))

        matches_site = any(
            site_host == host or site_host.endswith('.' + host)
            for host in allowed_hosts
        )

        # 不把其他站点（例如 JavDB）的 Cookie 用于 JavBus。
        if matches_site and item.get('cookies'):
            pool.append(item)

    logger.debug('JavBus: 找到 %d 组候选 Cookie', len(pool))
    return pool


def is_verification_page(response, html):
    """识别年龄确认页和登录页。"""
    path = urlsplit(response.url).path.lower()

    if (
        '/doc/driver-verify' in path
        or path.rstrip('/') == '/login'
        or path.startswith('/login/')
    ):
        return True

    title = ' '.join(
        html.xpath('/html/head/title/text()')
    ).lower()

    return 'age verification' in title


def get_html_wrapper(url, dvdid):
    """请求影片页面，遇到验证页时尝试更换 Cookie。"""
    global request

    # 每次调用只加载一次 Cookie，并逐个尝试，避免无限重试。
    cookies_pool = None

    while True:
        response = get_with_mirror_fallback(
            request.get,
            url,
            base_url,
            permanent_url,
            delay_raise=True,
        )

        for index, item in enumerate([*response.history, response]):
            logger.debug(
                'JavBus 响应[%d]: status=%s url=%s bytes=%d',
                index,
                item.status_code,
                item.url,
                len(item.content),
            )

        if response.status_code == 404:
            raise MovieNotFoundError(__name__, dvdid)

        if response.status_code in (401, 403, 429):
            raise SiteBlocked(
                f'JavBus: 请求被拒绝，'
                f'status={response.status_code}, url={response.url}'
            )

        if response.status_code >= 400:
            raise WebsiteError(
                f'JavBus: 非预期状态码 '
                f'{response.status_code}，url={response.url}'
            )

        # 解析最终响应，不再直接解析历史中的 302 响应。
        if not response.content.strip():
            raise WebsiteError(
                f'JavBus: 收到空响应，'
                f'status={response.status_code}, url={response.url}'
            )

        html = resp2html(response)

        page_title = html.xpath('/html/head/title/text()')
        if page_title and page_title[0].startswith(
            '404 Page Not Found!'
        ):
            raise MovieNotFoundError(__name__, dvdid)

        if not is_verification_page(response, html):
            return html, response.url

        logger.debug(
            'JavBus: 请求进入确认页，准备更换 Cookie：%s',
            response.url,
        )

        if cookies_pool is None:
            cookies_pool = get_javbus_cookies_pool()

        if not cookies_pool:
            raise CredentialError(
                'JavBus: 未找到可用的 JavBus Cookie，'
                '或所有候选 Cookie 均未能通过确认页。'
                '请先在浏览器完成年龄确认并同步 CookieCloud；'
                '同时确认 get_browsers_cookies() 支持读取 JavBus 域名。'
            )

        item = cookies_pool.pop()

        # 与 JavDB 的处理方式一致：
        # 更换 Cookie 时创建新的 Request 实例。
        request = create_request(item['cookies'])

        # 只记录来源，不记录 Cookie 内容。
        logger.debug(
            'JavBus: 尝试 Cookie 来源 profile=%s, site=%s',
            item.get('profile', 'unknown'),
            item.get('site', 'unknown'),
        )

        # 下一轮继续请求最初的影片 URL。


def parse_data(movie: MovieInfo):
    """抓取并解析指定番号的数据，结果更新到 movie。"""
    url = f'{base_url.rstrip("/")}/{movie.dvdid}'
    html, page_url = get_html_wrapper(url, movie.dvdid)

    containers = html.xpath(
        "//div[contains(concat(' ', normalize-space(@class), ' '),"
        " ' container ')]"
    )

    # 查找实际包含影片标题、封面和信息区域的容器。
    container = None
    for candidate in containers:
        if (
            candidate.xpath('./h3')
            and candidate.xpath(".//a[@class='bigImage']/img")
            and candidate.xpath(
                ".//div[contains(concat(' ', "
                "normalize-space(@class), ' '), ' info ')]"
            )
        ):
            container = candidate
            break

    if container is None:
        page_title = html.xpath('/html/head/title/text()')
        raise WebsiteError(
            f'JavBus: 页面缺少影片标题、封面或信息区域：'
            f'{page_url}，标题={page_title!r}'
        )

    title = ''.join(
        container.xpath('./h3[1]//text()')
    ).strip()

    cover = container.xpath(
        ".//a[@class='bigImage']/img/@src"
    )[0]

    preview_pics = container.xpath(
        ".//div[@id='sample-waterfall']/a/@href"
    )

    info = container.xpath(
        ".//div[contains(concat(' ', normalize-space(@class), ' '),"
        " ' info ')]"
    )[0]

    dvdid = info.xpath(
        "p/span[text()='識別碼:']"
    )[0].getnext().text.strip()

    publish_date = (
        info.xpath("p/span[text()='發行日期:']")[0].tail or ''
    ).strip()

    duration = (
        info.xpath("p/span[text()='長度:']")[0].tail or ''
    ).replace('分鐘', '').strip()

    # 导演、制作商、发行商、系列。
    optional_fields = (
        ('導演:', 'director'),
        ('製作商:', 'producer'),
        ('發行商:', 'publisher'),
        ('系列:', 'serial'),
    )

    for label, attr in optional_fields:
        tags = info.xpath('p/span[text()=$label]', label=label)
        if tags:
            node = tags[0].getnext()
            if node is not None:
                text = ''.join(node.itertext()).strip()
                if text:
                    setattr(movie, attr, text)

    # 类别及类别 ID。
    genre_tags = info.xpath(
        ".//span[@class='genre']/label/a"
    )
    genre, genre_id = [], []
    movie.uncensored = False

    for tag in genre_tags:
        tag_url = tag.get('href') or ''
        pre_id = urlsplit(tag_url).path.rstrip('/').split('/')[-1]
        genre.append(''.join(tag.itertext()).strip())

        if 'uncensored' in tag_url:
            movie.uncensored = True
            genre_id.append('uncensored-' + pre_id)
        else:
            genre_id.append(pre_id)

    # 演员及头像。
    actress, actress_pics = [], {}
    actress_tags = html.xpath(
        "//a[@class='avatar-box']/div/img"
    )

    for tag in actress_tags:
        name = tag.get('title')
        pic_url = tag.get('src')

        if not name:
            continue

        actress.append(name)

        if pic_url and not pic_url.endswith('nowprinting.gif'):
            actress_pics[name] = urljoin(page_url, pic_url)

    # 更新影片信息。
    movie.dvdid = dvdid
    movie.url = f'{permanent_url}/{dvdid}'
    movie.title = title.replace(dvdid, '', 1).strip()
    movie.cover = urljoin(page_url, cover)
    movie.preview_pics = [
        urljoin(page_url, pic) for pic in preview_pics
    ]

    if publish_date and publish_date != '0000-00-00':
        movie.publish_date = publish_date

    movie.duration = (
        duration if duration.isdigit() and int(duration) else None
    )
    movie.genre = genre
    movie.genre_id = genre_id
    movie.actress = actress
    movie.actress_pics = actress_pics


def parse_clean_data(movie: MovieInfo):
    """解析影片数据并清洗类别。"""
    parse_data(movie)
    movie.genre_norm = genre_map.map(movie.genre_id)
    movie.genre_id = None


if __name__ == '__main__':
    import pretty_errors

    pretty_errors.configure(display_link=True)

    logging.basicConfig(level=logging.DEBUG)
    logging.getLogger().setLevel(logging.DEBUG)

    movie = MovieInfo('SSNI-497')

    try:
        parse_clean_data(movie)
        print(movie)
    except CrawlerError:
        logger.exception('JavBus: 抓取 %s 失败', movie.dvdid)