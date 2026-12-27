"""从 jav321 抓取数据。"""
import logging
import re
from urllib.parse import urljoin, urlsplit

from requests.exceptions import RequestException
from urllib3.exceptions import HTTPError as Urllib3HTTPError

from javsp.web.base import Request, parse_post_html
from javsp.web.exceptions import CrawlerError, MovieNotFoundError, SiteBlocked
from javsp.datatype import MovieInfo
from javsp.artwork_validation import candidate_url

logger = logging.getLogger(__name__)
base_url = 'https://www.jav321.com'
request = Request(cookiecloud_only=True)
get_html = request.get_html


def post_html(url, data):
    return parse_post_html(request.post(url, data), url)


def artwork_candidates(html, cid):
    nodes = html.xpath("//div[@class='col-xs-12 col-md-12']/p/a/img[@class='img-responsive']")
    if not nodes:
        nodes = html.xpath("//div/div/div[@class='col-md-3']/img[@onerror and @class='img-responsive']")
    cover, stills, seen = None, [], set()
    for index, node in enumerate(nodes):
        url = next((u for key in ('data-original', 'data-src', 'src')
                    if (u := candidate_url(node.get(key), base_url))), None)
        if not url or url in seen:
            continue
        match = re.search(r'/video/([^/]+)/', url)
        if match and match[1].casefold() != cid.casefold():
            continue
        seen.add(url)
        if index == 0:
            cover = url
        else:
            stills.append(url)
    return cover, stills


def field(info, label):
    return info.xpath("string((.//b[normalize-space(.)=$name]/following-sibling::node()[1][self::text()])[1])", name=label).strip().lstrip(':：').strip()


def detail_fields(html):
    title = html.xpath("normalize-space((//div[contains(concat(' ',normalize-space(@class),' '),' panel-heading ')]/h3)[1])")
    info = next(iter(html.xpath("//div[contains(concat(' ',normalize-space(@class),' '),' col-md-9 ')][.//b[normalize-space(.)='品番']]")), None)
    return title, info, field(info, '品番') if info is not None else ''


def find_detail(requested_id):
    try:
        html = post_html(f'{base_url}/search', data={'sn': requested_id})
        urls = html.xpath("//link[@rel='canonical']/@href | //meta[@property='og:url']/@content | //ul[contains(concat(' ', normalize-space(@class), ' '), ' dropdown-menu ')]/li/a/@href")
        if getattr(html, 'base_url', None):
            urls.append(html.base_url)
        title, info, dvdid = detail_fields(html)
        paths = [urlsplit(u).path.rstrip('/') for u in urls]
        for url, path in zip(urls, paths):
            match = re.fullmatch(r'/video/([^/]+)', path)
            if match and title and dvdid.casefold() == requested_id.casefold():
                return html, url, match[1], title, info, dvdid
        if '/search' in paths and not dvdid:
            raise MovieNotFoundError(__name__, requested_id)
        raise ValueError(f'jav321 {requested_id}：搜索响应中没有匹配的影片详情')
    except SiteBlocked:
        raise
    except (OSError, RequestException, Urllib3HTTPError, CrawlerError, ValueError) as search_error:
        failures = [f"POST /search：{type(search_error).__name__}"]
        match = re.fullmatch(r'([a-z0-9]+)[-_]([0-9]{1,8})', requested_id, re.IGNORECASE)
        if match:
            prefix, number = match.groups()
            candidates = dict.fromkeys((prefix.lower() + number.zfill(5), prefix.lower() + number))
            for cid in candidates:
                url = f'{base_url}/video/{cid}'
                try:
                    html = get_html(url)
                except SiteBlocked:
                    raise
                except (OSError, RequestException, Urllib3HTTPError, CrawlerError) as detail_error:
                    failures.append(f"GET 详情：{type(detail_error).__name__}")
                    continue
                title, info, dvdid = detail_fields(html)
                if title and dvdid.casefold() == requested_id.casefold():
                    return html, url, cid, title, info, dvdid
                failures.append('GET 详情：缺少标题或品番不匹配')
        if any(isinstance(search_error, cls) for cls in (OSError, RequestException, Urllib3HTTPError)) or len(failures) > 1:
            raise ValueError('jav321 抓取失败（' + '；'.join(failures) + '）') from None
        raise


def parse_data(movie: MovieInfo):
    html, url, cid, title, info, dvdid = find_detail(movie.dvdid.strip())
    movie.url = urljoin(base_url, url)
    movie.cid, movie.dvdid, movie.title = cid, dvdid.upper(), title
    for attr, value in (
        ('producer', info.xpath("string((a[contains(@href,'/company/')])[1])")),
        ('serial', info.xpath("string((a[contains(@href,'/series/')])[1])")),
        ('publish_date', field(info, '配信開始日')),
        ('preview_video', html.xpath('string((//video/source/@src)[1])')),
        ('plot', html.xpath(
            "string((//div[contains(concat(' ',normalize-space(@class),' '),' panel-body ')][1]"
            "//div[contains(concat(' ',normalize-space(@class),' '),' col-md-12 ')]"
            "[normalize-space(text())!=''])[last()])")),
    ):
        if value.strip():
            setattr(movie, attr, value.strip())
    duration = re.search(r'\d+', field(info, '収録時間'))
    if duration:
        movie.duration = duration[0]
    rating = info.xpath("string((.//b[normalize-space(.)='平均評価']/following-sibling::img[1]/@data-original)[1])")
    score = re.search(r'/(\d+)\.gif(?:[?#]|$)', rating)
    if score:
        movie.score = str(int(score[1]) / 5)
    movie.actress, movie.actress_pics = [], {}
    for image in html.xpath("//div[@class='thumbnail']/a[contains(@href,'/star/')]/img"):
        name = (image.tail or '').strip()
        if name:
            movie.actress.append(name)
            movie.actress_pics[name] = image.get('src')
    movie.genre, movie.genre_id = [], []
    for tag in info.xpath("a[contains(@href,'/genre/')]"):
        match = re.search(r'/genre/([^/]+)', urlsplit(tag.get('href')).path)
        if match:
            movie.genre.append(tag.text)
            movie.genre_id.append(match[1])
    cover, movie.preview_pics = artwork_candidates(html, cid)
    if cover:
        movie.cover = cover


if __name__ == '__main__':
    logging.basicConfig(level=logging.DEBUG)
    movie = MovieInfo('SCUTE-1177')
    try:
        parse_data(movie)
        print(movie)
    except (CrawlerError, ValueError):
        logger.exception('jav321 测试失败')
