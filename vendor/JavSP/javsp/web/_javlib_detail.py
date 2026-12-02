"""Detail and result-list parsing shared by the two JavLibrary network adapters."""
import re
from posixpath import splitext
from urllib.parse import urljoin, urlsplit

from javsp.web.base import _IMAGE_SUFFIXES
from javsp.web.exceptions import MovieDuplicateError, MovieNotFoundError, WebsiteError
from javsp.web.parsing import artwork_url, class_xpath, first


def select_detail_url(html, page_url, requested):
    cards = html.xpath(f"//div[{class_xpath('video')}][@id]/a[@href]")
    matches = {}
    for card in cards:
        number = card.xpath(f"normalize-space(div[{class_xpath('id')}])")
        if number.casefold() == requested.casefold():
            matches.setdefault(urljoin(page_url, card.get('href')), card.get('title', ''))
    if not matches:
        if not cards and not html.xpath("//*[@id='videos']"):
            raise WebsiteError('JavLibrary: 页面缺少搜索结果和影片区域')
        raise MovieNotFoundError('JavLibrary', requested)
    if len(matches) == 1:
        return next(iter(matches))
    if len(matches) == 2:
        dvd = [url for url, title in matches.items() if not re.search(r'ブルーレイディスク|blu[ -]?ray', title, re.I)]
        if len(dvd) == 1:
            return dvd[0]
    raise MovieDuplicateError('JavLibrary', requested, len(matches), list(matches))


def _gallery(container, page_url):
    seen = {}
    for node in container.xpath(f".//div[{class_xpath('previewthumbs')}]//a[@href or .//img[@src]]"
                                f" | .//div[{class_xpath('previewthumbs')}]//img[@src and not(ancestor::a)]"):
        if node.tag == 'a':
            full = artwork_url(node.get('href'), page_url)
            if full and splitext(urlsplit(full).path)[1].lower() in _IMAGE_SUFFIXES:
                seen[full] = None
                continue
            images = node.xpath('.//img/@src')
        else:
            images = (node.get('src'),)
        for image in images:
            url = artwork_url(image, page_url)
            if url:
                seen[url] = None
    return list(seen) or None


def parse_detail(movie, html, page_url, permanent_url):
    container = first(html, "//div[@id='rightcolumn']")
    info = first(container, ".//div[@id='video_info']") if container is not None else None
    if info is None:
        raise WebsiteError('JavLibrary: 页面缺少影片详情区域')
    dvdid = info.xpath(f"normalize-space(div[@id='video_id']//td[{class_xpath('text')}])")
    title = container.xpath('normalize-space(.//h3/a)')
    if not dvdid or not title:
        raise WebsiteError('JavLibrary: 详情页缺少番号或标题')
    if dvdid.casefold() != movie.dvdid.strip().casefold():
        raise WebsiteError('JavLibrary: 返回番号与查询不匹配，未采用该影片资料')

    parsed = urlsplit(page_url)
    movie.url = permanent_url + parsed.path + ('?' + parsed.query if parsed.query else '')
    movie.dvdid = dvdid
    movie.title = re.sub(r'^' + re.escape(dvdid) + r'(?=\s|$)', '', title, count=1, flags=re.I).strip()
    movie.cover = artwork_url(first(container, ".//img[@id='video_jacket_img']/@src"), page_url)
    movie.preview_pics = _gallery(container, page_url)
    date = info.xpath("normalize-space(div[@id='video_date']//td[@class='text'])")
    if date and date != '0000-00-00':
        movie.publish_date = date
    duration = re.search(r'\d+', info.xpath("normalize-space(div[@id='video_length']//span[@class='text'])"))
    if duration:
        movie.duration = duration.group()
    for attr, css in (('director', 'director'), ('producer', 'maker'), ('publisher', 'label'), ('score', 'score')):
        tag = f".//span[@class='{css}']" + ('' if attr == 'score' else '/a')
        value = info.xpath(f'normalize-space({tag})')
        if value:
            setattr(movie, attr, value.strip('()') if attr == 'score' else value)
    movie.genre = [text.strip() for text in info.xpath(".//span[@class='genre']/a/text()") if text.strip()]
    movie.actress = [text.strip() for text in info.xpath(".//span[@class='star']/a/text()") if text.strip()]
