"""从 JavBus 抓取数据"""

import logging
from urllib.parse import urlsplit, urljoin

from javsp.web.base import Request, resp2html
from javsp.web.exceptions import *
from javsp.config import Cfg, CrawlerID
from javsp.datatype import MovieInfo, GenreMap
from javsp.web.mirrors import get_with_mirror_fallback


logger = logging.getLogger(__name__)
genre_map = GenreMap('data/genre_javbus.csv')

permanent_url = 'https://www.javbus.com'

if Cfg().network.proxy_server is not None:
    base_url = permanent_url
else:
    base_url = str(Cfg().network.proxy_free.get(CrawlerID.javbus) or permanent_url)


request = Request(use_scraper=True)
request.headers['Accept-Language'] = 'zh-TW,zh;q=0.9,zh-CN;q=0.8,en;q=0.5'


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
    """Use the shared request's domain-scoped CookieCloud and mirror support."""
    response = get_with_mirror_fallback(request.get, url, base_url, permanent_url, delay_raise=True)
    if response.status_code == 404:
        raise MovieNotFoundError(__name__, dvdid)
    if response.status_code in (401, 403, 429):
        raise SiteBlocked(f'JavBus: 请求被拒绝，status={response.status_code}, url={response.url}')
    if response.status_code >= 400 or not response.content.strip():
        raise WebsiteError(f'JavBus: 请求未取得影片页面，status={response.status_code}, url={response.url}')
    html = resp2html(response)
    titles = html.xpath('/html/head/title/text()')
    if titles and titles[0].startswith('404 Page Not Found!'):
        raise MovieNotFoundError(__name__, dvdid)
    if is_verification_page(response, html):
        raise CredentialError('JavBus: 站点仍要求年龄确认或登录，请检查当前访问域名的 CookieCloud 设置。')
    return html, response.url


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