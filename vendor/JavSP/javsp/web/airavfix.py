"""从 airav.io 抓取数据。

2026-10 起 airav.wiki 已迁移到 airav.io，旧 JSON API
（/api/video/barcode/{番号}）返回 404；新站是服务端渲染 HTML：
  - 搜索页 /search_result?kw={番号}
  - 详情页 /video?hid={站内 ID}
因此必须先按番号搜索，再从搜索结果定位站内 ID，最后解析详情页。
"""
import logging
import re
from html import unescape
from urllib.parse import quote, urljoin

from javsp.web.base import Request, resp2html
from javsp.web.exceptions import *
from javsp.config import Cfg
from javsp.datatype import MovieInfo
from javsp.web.parsing import artwork_url


# 新站无 Cloudflare 挑战，实测单次响应 <1.5s；保留 20 秒下限容忍偶发慢响应。
request = Request()
request.headers['Accept-Language'] = 'zh-TW,zh;q=0.9'
request.timeout = max(20, Cfg().network.timeout.total_seconds())

logger = logging.getLogger(__name__)
base_url = 'https://airav.io'
permanent_url = base_url

# 番号形态：ABC-123 / FC2-PPV-1234567 / 012717_472 / 1pondo_012717_472
_DVDID_RE = re.compile(r'[A-Za-z0-9]+(?:[-_][A-Za-z0-9]+)+')
_DATE_RE = re.compile(r'\d{4}-\d{2}-\d{2}')
_MOSAIC_KEYWORDS = ('馬賽克破壞版', '馬賽克破解版', '無碼流出版')
# 搜索页可能返回多个近似结果；限制进入详情页核对的候选数。
_MAX_DETAIL_CANDIDATES = 8


def _fetch(url, dvdid):
    """请求并解析 HTML，显式区分 404、封禁和站点故障。"""
    response = request.get(url, delay_raise=True)
    if response.status_code == 404:
        raise MovieNotFoundError(__name__, dvdid)
    if response.status_code in (401, 403, 429):
        raise SiteBlocked(f'airav: 请求被拒绝，status={response.status_code}, url={response.url}')
    if response.status_code >= 400:
        raise WebsiteError(f'airav: 非预期状态码 {response.status_code}，url={response.url}')
    return resp2html(response)


def _norm_id(value):
    return (value or '').strip().upper().replace('_', '-')


def _id_matches(candidate, target):
    """番号可能是站内别名（如 site_ABC-123）。

    沿用旧 API 的包含匹配，但要求目标前是分隔符或目标以数字开头，
    避免把 PRED-096 误当成 RED-096 这类不同番号。
    """
    normalized = _norm_id(candidate)
    wanted = _norm_id(target)
    if not normalized or not wanted:
        return False
    if normalized == wanted:
        return True
    start = normalized.find(wanted)
    while start != -1:
        if start == 0 or not normalized[start - 1].isalnum() or wanted[0].isdigit():
            return True
        start = normalized.find(wanted, start + 1)
    return False


def _pick_dvdid(html, target=None):
    """从详情页取番号，并校验是否与目标一致。"""
    structured = html.xpath("//div[contains(@class, 'info-list')]//li/span/text()")
    for text in structured:
        match = _DVDID_RE.search(unescape(text or '').strip())
        if match:
            dvdid = match.group(0)
            if target and not _id_matches(dvdid, target):
                continue
            return dvdid
    for text in html.xpath("//div[contains(@class, 'video-title')]/h1/text()"):
        match = _DVDID_RE.search(unescape(text or '').strip())
        if not match:
            continue
        dvdid = match.group(0)
        if target and not _id_matches(dvdid, target):
            continue
        return dvdid
    return ''


def _card_dvdid(card):
    """从搜索结果卡片标题中取番号（仅用于优先选择详情页）。"""
    title = unescape(' '.join(''.join(card.xpath('.//h5//text()')).split()))
    match = _DVDID_RE.search(title)
    return match.group(0) if match else ''


def search_movie(dvdid):
    """按番号搜索，返回 (详情页地址, 站内番号, 已取回详情页或 None)。"""
    query = dvdid
    if query.upper().startswith('FC2-'):
        # 该站以 FC2-PPV-xxxxx 收录；若未收录会如实报未找到。
        query = 'FC2-PPV-' + query[4:]
    url = f'{base_url}/search_result?kw={quote(query)}'
    html = _fetch(url, dvdid)

    candidates = []
    for card in html.xpath("//div[contains(@class, 'oneVideo')]"):
        href = (card.xpath(".//a[contains(@href, '/video?hid=')]/@href") or [''])[0]
        if not href:
            continue
        href = urljoin(base_url, href)
        card_id = _card_dvdid(card)
        if card_id and _id_matches(card_id, query):
            return href, card_id, None
        if href not in candidates:
            candidates.append(href)

    # 搜索卡片没有番号时逐个进入详情页核对，避免把近似番号当成目标。
    for href in candidates[:_MAX_DETAIL_CANDIDATES]:
        detail = _fetch(href, dvdid)
        found = _pick_dvdid(detail, query)
        if found:
            return href, found, detail
    raise MovieNotFoundError(__name__, dvdid, candidates)


def parse_data(movie: MovieInfo):
    """解析指定番号的影片数据。"""
    requested = (getattr(movie, 'dvdid', '') or '').strip()
    if not requested:
        raise MovieNotFoundError(__name__, '(空番号)')

    detail_url, dvdid, html = search_movie(requested)
    if html is None:
        html = _fetch(detail_url, dvdid)

    title = unescape(' '.join(' '.join(html.xpath("//div[contains(@class, 'video-title')]//h1//text()")).split()))
    if not title:
        raise WebsiteError('airav: 详情页未取到标题（页面结构可能已改变）')
    title = re.sub(r'^' + re.escape(dvdid) + r'(?=\s|$)', '', title, count=1, flags=re.I).strip()
    if not title:
        raise WebsiteError('airav: 详情页标题缺少番号后的文字')

    cover = artwork_url(
        (html.xpath("//div[contains(@class, 'video-lazy-poster')]//img/@src") or [None])[0],
        detail_url,
    ) or artwork_url(
        (html.xpath("//meta[@property='og:image']/@content") or [None])[0],
        detail_url,
    )
    plot = unescape(' '.join(' '.join(html.xpath("//div[contains(@class, 'video-info')]//p//text()")).split()))
    date_text = ' '.join(html.xpath("//div[contains(@class, 'video-item')]//div[contains(@class, 'me-4')]//text()"))
    date_match = _DATE_RE.search(date_text)

    actress = []
    for node in html.xpath("//a[contains(@href, '/actor?id=')]"):
        name = unescape(' '.join(''.join(node.itertext()).split()))
        if name and '一覽' not in name and name not in actress:
            actress.append(name)

    genre = [unescape(' '.join(''.join(node.itertext()).split()))
             for node in html.xpath("//a[contains(@href, '/tag?tid=')]")]
    genre = list(dict.fromkeys(item for item in genre if item))
    factory = [unescape(' '.join(''.join(node.itertext()).split()))
               for node in html.xpath("//a[contains(@href, '/tag?fid=')]")]
    factory = [item for item in factory if item]

    movie.dvdid = dvdid
    movie.url = detail_url
    movie.title = title
    movie.cover = cover
    movie.plot = plot or None
    movie.genre = genre
    movie.actress = actress
    if factory:
        movie.producer = factory[0]
    # 2026-12 实测：视频页日期与已知发行日期一致（IPZZ-989/SSNI-497），可作为发行日期；
    # 页面没有剧照列表，preview_pics 留空交给其它来源。
    if date_match:
        movie.publish_date = date_match.group(0)

    # 站点会把部分影片标记为'馬賽克破壞版'等，这些影片的标题、简介和标签不再准确。
    for keyword in _MOSAIC_KEYWORDS:
        if movie.title and keyword in movie.title:
            movie.title = None
            movie.genre = []
        if movie.plot and keyword in movie.plot:
            movie.plot = None
            movie.genre = []


if __name__ == '__main__':
    import pretty_errors

    pretty_errors.configure(display_link=True)
    logger.root.handlers[1].level = logging.DEBUG

    movie = MovieInfo('IPZZ-989')
    try:
        parse_data(movie)
        print(movie)
    except CrawlerError as e:
        logger.error(e, exc_info=1)
