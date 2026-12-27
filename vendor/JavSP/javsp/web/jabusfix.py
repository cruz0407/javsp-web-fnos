"""从 JavBus 抓取数据"""

import logging
import re
from urllib.parse import urlsplit, urljoin

from javsp.web.base import Request, resp2html
from javsp.web.exceptions import *
from javsp.config import Cfg, CrawlerID
from javsp.datatype import MovieInfo, GenreMap
from javsp.web.mirrors import get_with_mirror_fallback
from javsp.web.parsing import artwork_url, artwork_urls, class_xpath, first


logger = logging.getLogger(__name__)
genre_map = GenreMap('data/genre_javbus.csv')

permanent_url = 'https://www.javbus.com'

# 2026-12 实测：不带年龄确认 Cookie 会 302 到 /doc/driver-verify；
# 携带站点内置的 dv=1 可直接取得详情页和搜索页，无需登录态。
AGE_COOKIES = {'dv': '1'}

if Cfg().network.proxy_server is not None:
    base_url = permanent_url
else:
    base_url = str(Cfg().network.proxy_free[CrawlerID.javbus])


request = Request(cookiecloud_only=True)
request.headers['Accept-Language'] = 'zh-TW,zh;q=0.9,zh-CN;q=0.8,en;q=0.5'
request.cookies = dict(AGE_COOKIES)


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
    response = get_with_mirror_fallback(request.get, url, base_url, permanent_url, delay_raise=True)
    if response.status_code == 404:
        raise MovieNotFoundError(__name__, dvdid)
    if response.status_code in (401, 403, 429):
        raise SiteBlocked(f'JavBus: 请求被拒绝，HTTP {response.status_code}')
    if response.status_code >= 400:
        raise WebsiteError(f'JavBus: 非预期状态码 {response.status_code}')
    if not response.content.strip():
        raise WebsiteError('JavBus: 收到空响应')
    html = resp2html(response)
    page_title = html.xpath('/html/head/title/text()')
    if page_title and page_title[0].startswith('404 Page Not Found!'):
        raise MovieNotFoundError(__name__, dvdid)
    if is_verification_page(response, html):
        raise CredentialError('JavBus: 返回确认或登录页，请检查对应域名的 CookieCloud 同步')
    return html, response.url


def is_detail_page(html):
    """判断页面是否包含影片标题和信息区域。"""
    return first(html, f"//div[{class_xpath('container')}][h3 and .//div[{class_xpath('info')}]]") is not None


def _normalize_id(value):
    return re.sub(r'[-_\s]', '', value or '').casefold()


def search_movie(dvdid, host=None):
    """按番号搜索并返回完全匹配的详情页地址。"""
    host = (host or base_url).rstrip('/')
    url = f'{host}/search/{dvdid}'
    html, page_url = get_html_wrapper(url, dvdid)

    # 搜索页有时会直接重定向到唯一的影片详情页。
    if is_detail_page(html):
        return page_url

    target = dvdid.strip().casefold()
    normalized = _normalize_id(dvdid)
    found = []
    normalized_url = None
    for box in html.xpath("//a[contains(@class, 'movie-box')]"):
        dates = [' '.join(text.split()) for text in box.xpath('.//date/text()')]
        found.extend(text for text in dates if text)
        href = box.get('href')
        if not href:
            continue
        if any(text.casefold() == target for text in dates):
            return urljoin(page_url, href)
        if normalized_url is None and any(_normalize_id(text) == normalized for text in dates):
            normalized_url = urljoin(page_url, href)
    if normalized_url is not None:
        return normalized_url
    raise MovieNotFoundError(__name__, dvdid, found)


def parse_data(movie: MovieInfo):
    """抓取并解析指定番号的数据，结果更新到 movie。"""
    dvdid = movie.dvdid
    hosts = [base_url]
    if base_url.rstrip('/') != permanent_url.rstrip('/'):
        hosts.append(permanent_url)

    errors = []
    html = page_url = None
    for host in hosts:
        url = f'{host.rstrip("/")}/{dvdid}'
        try:
            html, page_url = get_html_wrapper(url, dvdid)
        except MovieNotFoundError as exc:
            # 详情页不存在时再按番号搜索；可覆盖番号大小写或站点别名差异。
            errors.append(exc)
            try:
                detail_url = search_movie(dvdid, host)
                html, page_url = get_html_wrapper(detail_url, dvdid)
            except (SiteBlocked, CredentialError):
                raise
            except CrawlerError as search_exc:
                errors.append(search_exc)
                continue
        except (SiteBlocked, CredentialError):
            raise
        except CrawlerError as exc:
            errors.append(exc)
            continue

        if is_detail_page(html):
            break
        errors.append(WebsiteError('JavBus: 页面缺少影片标题或信息区域'))
        html = None

    if html is None:
        # 最后一个来源的真实故障优先于前面的“未找到”，便于定位 403/验证页。
        if errors and not isinstance(errors[-1], MovieNotFoundError):
            raise errors[-1]
        raise MovieNotFoundError(__name__, dvdid, errors[-1] if errors else None)

    container = first(html, f"//div[{class_xpath('container')}][h3 and .//div[{class_xpath('info')}]]")
    info = first(container, f".//div[{class_xpath('info')}]")

    def field(chinese, english):
        labels = info.xpath('p/span[normalize-space()=$zh or normalize-space()=$en]', zh=chinese, en=english)
        if not labels:
            return ''
        label = labels[0]
        value = label.getnext()
        return ((label.tail or '') + (''.join(value.itertext()) if value is not None else '')).strip()

    dvdid = field('識別碼:', 'ID:')
    if not dvdid:
        raise WebsiteError('JavBus: 详情页缺少番号')
    if _normalize_id(dvdid) != _normalize_id(movie.dvdid):
        raise MovieNotFoundError(__name__, movie.dvdid)
    title = re.sub(r'^' + re.escape(dvdid) + r'(?=\s|$)', '',
                   container.xpath('normalize-space(h3[1])'), count=1, flags=re.I).strip()
    if not title:
        raise WebsiteError('JavBus: 详情页缺少影片标题')

    cover_tag = first(container, f".//a[{class_xpath('bigImage')}]")
    cover = None
    if cover_tag is not None:
        cover = artwork_url(first(cover_tag, 'img/@src'), page_url) or artwork_url(cover_tag.get('href'), page_url)
    preview_pics = artwork_urls(container.xpath(".//div[@id='sample-waterfall']/a/@href"), page_url)
    publish_date = field('發行日期:', 'Release Date:')
    duration = re.fullmatch(r'([0-9]+)\s*(?:分鐘|min)?', field('長度:', 'Length:'))

    for zh, en, attr in (('導演:', 'Director:', 'director'), ('製作商:', 'Studio:', 'producer'),
                         ('發行商:', 'Label:', 'publisher'), ('系列:', 'Series:', 'serial')):
        value = field(zh, en)
        if value:
            setattr(movie, attr, value)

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
    movie.title = title
    movie.cover = cover
    movie.preview_pics = preview_pics

    if publish_date and publish_date != '0000-00-00':
        movie.publish_date = publish_date

    if duration and int(duration[1]):
        movie.duration = duration[1]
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