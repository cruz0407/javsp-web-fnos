"""从https://gyutto.com/官网抓取数据"""
import logging
import time

from javsp.web.base import resp2html, request_get
from javsp.web.exceptions import *
from javsp.datatype import MovieInfo

logger = logging.getLogger(__name__)

# https://dl.gyutto.com/i/item266923
base_url = 'http://gyutto.com'
base_encode = 'euc-jp'

def get_movie_title(html):
    container = html.xpath("//h1")
    if not container:
        raise WebsiteError('gyutto: 页面缺少标题，可能是错误页')
    title = ' '.join(''.join(container[0].itertext()).split())
    if not title:
        raise WebsiteError('gyutto: 页面标题为空，可能是错误页')
    return title

def get_movie_img(html, index = 1):
    images = []
    container = html.xpath("//a[@class='highslide']/img")
    if len(container) > 0:
        if index == 0:
            return container[0].get('src')
        
        for row in container:
            images.append(row.get('src'))

    return images

def parse_data(movie: MovieInfo):
    """解析指定番号的影片数据"""
    # 去除番号中的'gyutto'字样
    id_uc = movie.dvdid.upper()
    if not id_uc.startswith('GYUTTO-'):
        raise ValueError('Invalid gyutto number: ' + movie.dvdid)
    gyutto_id = id_uc.replace('GYUTTO-', '')
    # 抓取网页
    url = f'{base_url}/i/item{gyutto_id}?select_uaflag=1'
    r = request_get(url, delay_raise=True)
    if r.status_code in (401, 403, 429):
        raise SiteBlocked('Gyutto 拒绝请求，请检查访问地区或稍后重试')
    if r.status_code == 404:
        raise MovieNotFoundError(__name__, movie.dvdid)
    if r.status_code >= 500:
        raise WebsiteError(f'gyutto: 服务暂时不可用（HTTP {r.status_code}）')
    html = resp2html(r, base_encode)
    container = html.xpath("//dl[@class='BasicInfo clearfix']")
    if not container:
        raise WebsiteError('gyutto: 页面缺少详情信息，可能是错误页或站点改版')
    title = get_movie_title(html)

    producer = genre = publish_date = None
    for row in container:
        key = row.xpath(".//dt/text()")
        if not key:
            continue
        label = str(key[0]).strip()
        if label == "サークル":
            names = row.xpath(".//dd/a/text()")
            producer = ''.join(str(name).strip() for name in names) or None
        elif label == "ジャンル":
            genre = [str(name).strip() for name in row.xpath(".//dd/a/text()") if str(name).strip()]
        elif label == "配信開始日":
            date_str = ''.join(str(value).strip() for value in row.xpath(".//dd/text()"))
            if date_str:
                try:
                    publish_date = time.strftime("%Y-%m-%d", time.strptime(date_str, "%Y年%m月%d日"))
                except ValueError:
                    logger.warning('gyutto: 无法解析发行日期 %r', date_str)

    plot_nodes = html.xpath("//div[@class='unit_DetailLead']/p/text()")
    plot = str(plot_nodes[0]).strip() if plot_nodes else ''
    cover = get_movie_img(html, 0)
    previews = get_movie_img(html)

    movie.title = title
    movie.cover = cover
    movie.preview_pics = previews
    movie.dvdid = id_uc
    movie.url = url
    if producer:
        movie.producer = producer
    if genre:
        movie.genre = genre
    if publish_date:
        movie.publish_date = publish_date
    if plot:
        movie.plot = plot

if __name__ == "__main__":
    import pretty_errors

    pretty_errors.configure(display_link=True)
    logger.root.handlers[1].level = logging.DEBUG
    movie = MovieInfo('gyutto-266923')

    try:
        parse_data(movie)
        print(movie)
    except CrawlerError as e:
        logger.error(e, exc_info=1)
