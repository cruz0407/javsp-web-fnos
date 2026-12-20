"""JavDB 解析兼容版：使用项目内置 CookieCloud，避免空 XPath 列表越界。"""
import logging
import re
from urllib.parse import urljoin, urlsplit, urlunsplit, urlencode

from javsp.web.base import Request, resp2html
from javsp.cookiecloud import cookies_for_url
from javsp.web.exceptions import (
    CrawlerError, CredentialError, MovieDuplicateError, MovieNotFoundError,
    SiteBlocked, SitePermissionError, WebsiteError,
)
from javsp.config import Cfg, CrawlerID
from javsp.datatype import MovieInfo, GenreMap


logger = logging.getLogger(__name__)
genre_map = GenreMap('data/genre_javdb.csv')
# 沿用此项目内置 javdb.py 的请求入口。
permanent_url = 'https://javdb.com'


def select_base_url():
    if Cfg().network.proxy_server is not None:
        return permanent_url
    configured = str(Cfg().network.proxy_free[CrawlerID.javdb] or '').strip()
    parsed = urlsplit(configured)
    if (
        parsed.scheme not in ('http', 'https')
        or not parsed.hostname
    ):
        return permanent_url
    return configured.rstrip('/')


base_url = select_base_url()
request = Request(use_scraper=True)
request.headers['Accept-Language'] = (
    'zh-CN,zh;q=0.9,zh-TW;q=0.8,en-US;q=0.7,en;q=0.6,ja;q=0.5'
)


def class_xpath(tag, name):
    return (
        f".//{tag}[contains(concat(' ', normalize-space(@class), ' '),"
        f" ' {name} ')]"
    )


def text(node):
    return ' '.join(''.join(node.itertext()).split()) if node is not None else ''


def first(node, expression):
    values = node.xpath(expression)
    return values[0] if values else None


def require(node, expression, field, url):
    value = first(node, expression)
    if value is None:
        title = ' '.join(node.xpath('//title/text()'))
        raise WebsiteError(
            f'[javdbfix-v3] 缺少{field}，url={url}，页面标题={title!r}'
        )
    return value


def create_request(previous=None):
    """沿用 JavBus 的 scraper 与重建会话思路，保留原有网络设置。"""
    req = Request(use_scraper=True)
    if previous is not None:
        req.headers.update(previous.headers)
        req.proxies = previous.proxies
        req.timeout = previous.timeout
    req.headers['Accept-Language'] = 'zh-TW,zh;q=0.9,zh-CN;q=0.8,en;q=0.5'
    # CookieCloud 由 Request 按每次请求的域名自动注入。
    # 不把某个域名的 Cookie 显式复制到其他镜像。
    return req


def candidate_urls(url):
    parsed = urlsplit(url)
    configured = str(Cfg().network.proxy_free[CrawlerID.javdb] or '').strip()
    roots = [base_url, configured, permanent_url, 'https://javdb.com']
    result = [url]
    for root in roots:
        target = urlsplit(root or '')
        if target.scheme != 'https' or not target.hostname:
            continue
        candidate = urlunsplit((target.scheme, target.netloc, parsed.path, parsed.query, ''))
        if candidate not in result:
            result.append(candidate)
    return result


def get_html_wrapper(url):
    """JavBus 风格的镜像回退与会话重建，使用 Docker 内置 CookieCloud。"""
    global request, base_url
    url = urljoin(base_url.rstrip('/') + '/', url)
    failures = []
    for candidate in candidate_urls(url):
        # 每个域名至多两次请求：初次访问、一次全新会话。
        request = create_request(request)
        for attempt in range(2):
            if attempt:
                request = create_request(request)
            try:
                response = request.get(candidate, delay_raise=True)
            except Exception as exc:
                failures.append(f'{candidate}: 请求异常({type(exc).__name__})')
                logger.debug('JavDB 请求异常', exc_info=True)
                break
            cookie_names = sorted(cookies_for_url(candidate))
            if response.status_code == 429:
                raise SiteBlocked(
                    f'[javdbfix-v3] JavDB: HTTP 429 请求频率限制，'
                    f'停止重试；url={response.url}'
                )
            html = None
            title = ''
            if response.content.strip():
                try:
                    html = resp2html(response)
                    title = ' '.join(html.xpath('//title/text()'))[:200]
                except Exception as exc:
                    failures.append(f'{candidate}: 页面解析异常({type(exc).__name__})')
                    break
            challenge = (
                response.status_code in (403, 503)
                or response.headers.get('cf-mitigated', '').lower() == 'challenge'
                or title.lower().strip().startswith(('just a moment', 'attention required', 'redirecting'))
            )
            if challenge:
                failures.append(
                    f'{candidate}: 第{attempt + 1}次 HTTP {response.status_code}；'
                    f'cf-mitigated={response.headers.get("cf-mitigated", "")}；'
                    f'页面标题={title!r}；Cookie名称={cookie_names}'
                )
                continue
            path = urlsplit(response.url).path.lower()
            if path.rstrip('/') == '/login' or path.startswith('/login/'):
                raise CredentialError(
                    f'JavDB: 返回登录页，请检查该域名 CookieCloud 同步；url={response.url}'
                )
            if path.rstrip('/').split('/')[-1] in ('pay', 'payments', 'subscribe'):
                raise SitePermissionError(f'JavDB: 返回权限页面，url={response.url}')
            if response.status_code >= 400:
                raise WebsiteError(f'JavDB: HTTP {response.status_code}，url={response.url}')
            if html is None:
                raise WebsiteError(f'JavDB: 收到空响应，url={response.url}')
            if html.xpath("//form[contains(@action, '/login')]//input[@type='password']"):
                raise CredentialError(f'JavDB: 返回登录表单，url={response.url}')
            final = urlsplit(response.url)
            base_url = urlunsplit((final.scheme, final.netloc, '', '', ''))
            return html
    raise SiteBlocked(
        '[javdbfix-v3] scraper、重建会话和候选镜像均未取得页面。详情：'
        + ' | '.join(failures)
    )


def field_node(info, labels):
    """按字段标签找对应值，兼容空白及全角冒号。"""
    for label in info.xpath('.//strong'):
        label_text = text(label).rstrip(':：').strip()
        if label_text in labels:
            sibling = label.getnext()
            if sibling is not None:
                return sibling
    return None


def field_text(info, labels):
    return text(field_node(info, labels))


def set_score(movie, value):
    match = re.search(r'(?<!\d)([0-5](?:\.\d+)?)\s*(?:分|/\s*5)', value)
    if match:
        score = float(match.group(1))
        if 0 <= score <= 5:
            movie.score = f'{score * 2:.2f}'


def parse_card(movie, box, url):
    """详情页受限时，读取搜索卡片已有的信息；评分和日期允许缺失。"""
    movie.url = url
    title_node = first(box, class_xpath('div', 'video-title'))
    title = box.get('title') or text(title_node)
    movie.title = title.replace(movie.dvdid, '', 1).strip()
    image = first(box, './/img/@src') or first(box, './/img/@data-src')
    if image:
        movie.cover = urljoin(url, image)
    meta = first(box, class_xpath('div', 'meta'))
    date = re.search(r'\d{4}-\d{2}-\d{2}', text(meta))
    if date:
        movie.publish_date = date.group(0)
    score = first(box, class_xpath('*', 'score'))
    set_score(movie, text(score))


def actor_gender(actor):
    """Return female/male when the page labels an actor, else empty.

    Current JavDB actor links carry actor-female/actor-male classes; older
    fixtures and pages use a following <strong>♀/♂</strong> marker.  Pages
    without any gender marker still keep every actor name.
    """
    classes = set((actor.get('class') or '').split())
    if 'actor-female' in classes:
        return 'female'
    if 'actor-male' in classes:
        return 'male'
    marker = actor.getnext()
    if marker is not None and marker.tag == 'strong':
        label = text(marker)
        if '♀' in label:
            return 'female'
        if '♂' in label:
            return 'male'
    return ''


def parse_data(movie: MovieInfo):
    search_url = base_url.rstrip('/') + '/search?' + urlencode({'q': movie.dvdid})
    html = get_html_wrapper(search_url)
    matches, found_ids = [], []
    # 从同一个卡片同时读取番号和链接，防止两个列表错位。
    for box in html.xpath(class_xpath('a', 'box') + '[@href]'):
        id_node = first(box, class_xpath('div', 'video-title') + '//strong')
        value = text(id_node)
        if value:
            found_ids.append(value)
        if value.casefold() == movie.dvdid.strip().casefold():
            matches.append(box)

    if not matches:
        listing = html.xpath(class_xpath('*', 'movie-list'))
        if not listing and not found_ids:
            title = ' '.join(html.xpath('//title/text()'))
            raise WebsiteError(
                f'[javdbfix-v3] 缺少搜索结果区域，url={search_url}，页面标题={title!r}'
            )
        raise MovieNotFoundError(__name__, movie.dvdid, found_ids)
    if len(matches) > 1:
        raise MovieDuplicateError(__name__, movie.dvdid, len(matches))
    box = matches[0]
    new_url = urljoin(html.base_url or search_url, box.get('href'))
    try:
        detail = get_html_wrapper(new_url)
    except (CredentialError, SitePermissionError):
        parse_card(movie, box, new_url)
        return

    container = require(detail, class_xpath('div', 'video-detail'), '详情区域', new_url)
    info = require(container, class_xpath('*', 'movie-panel-info'), '影片信息区域', new_url)
    title_node = require(container, class_xpath('*', 'current-title'), '影片标题', new_url)
    title = text(title_node)
    if not title:
        raise WebsiteError(f'[javdbfix-v3] 影片标题为空，url={new_url}')
    dvdid = field_text(info, ('番號', '番号', '識別碼')) or movie.dvdid
    movie.dvdid = dvdid
    parsed = urlsplit(new_url)
    movie.url = urlunsplit(('https', 'javdb.com', parsed.path, parsed.query, ''))
    movie.title = title.replace(dvdid, '', 1).strip()
    image = first(container, class_xpath('img', 'video-cover') + '/@src')
    if image:
        movie.cover = urljoin(new_url, image)
    original = first(container, class_xpath('*', 'origin-title'))
    if text(original):
        movie.ori_title = text(original)
    date = field_text(info, ('日期', '發行日期', '发行日期'))
    if date and date != '0000-00-00':
        movie.publish_date = date
    duration = field_text(info, ('時長', '时长', '長度'))
    minutes = re.search(r'\d+', duration)
    movie.duration = minutes.group(0) if minutes else None
    for attr, labels in (
        ('director', ('導演', '导演')),
        ('producer', ('片商', '賣家', '卖家')),
        ('publisher', ('發行', '发行')),
        ('serial', ('系列',)),
    ):
        value = field_text(info, labels)
        if value:
            setattr(movie, attr, value)
    score = first(info, class_xpath('*', 'score-stars'))
    if score is not None:
        set_score(movie, text(score) + ' ' + (score.tail or ''))

    movie.genre, movie.genre_id = [], []
    genres = field_node(info, ('類別', '类别'))
    if genres is not None:
        for tag in genres.xpath('.//a[@href]'):
            href = tag.get('href')
            genre_id = href.rstrip('/').split('/')[-1]
            movie.genre.append(text(tag))
            movie.genre_id.append(genre_id)
            subsite = genre_id.split('?')[0]
            if subsite in ('uncensored', 'tags'):
                movie.uncensored = subsite == 'uncensored'

    movie.actress = []
    actors = field_node(info, ('演員', '演员'))
    if actors is not None:
        entries = [(actor_gender(actor), text(actor)) for actor in actors.xpath('.//a')]
        has_gender = any(gender for gender, _ in entries)
        for gender, name in entries:
            if not name or (has_gender and gender != 'female'):
                continue
            if name not in movie.actress:
                movie.actress.append(name)
    # The gallery includes the cover and its 0-index thumbnail; neither is a still.
    gallery = (urljoin(new_url, href) for href in container.xpath(".//a[@data-fancybox='gallery']/@href"))
    movie.preview_pics = [
        url for url in gallery
        if url != movie.cover and not re.search(r'_l_0\.(?:jpe?g|png|webp)(?:\?|$)', urlsplit(url).path, re.I)
    ]
    video = first(container, ".//video[@id='preview-video']/source/@src")
    if video:
        movie.preview_video = urljoin(new_url, video)
    movie.magnet = [
        href.replace('[javdb.com]', '')
        for href in container.xpath(".//a[starts-with(@href, 'magnet:')]/@href")
    ]


def parse_clean_data(movie: MovieInfo):
    parse_data(movie)
    genre_ids = getattr(movie, 'genre_id', None)
    if genre_ids and not genre_ids[0].startswith('fc2?'):
        movie.genre_norm = genre_map.map(genre_ids)
        movie.genre_id = None


if __name__ == '__main__':
    logging.basicConfig(level=logging.DEBUG)
    movie = MovieInfo('SONE-436')
    try:
        parse_clean_data(movie)
        print(movie)
    except Exception:
        logger.exception('[javdbfix-v3] 抓取失败')
