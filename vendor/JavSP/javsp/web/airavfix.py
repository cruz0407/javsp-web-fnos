"""从 airav.io 抓取数据。"""
import re
import logging
from html import unescape

from javsp.web.base import Request
from javsp.web.exceptions import *
from javsp.config import Cfg
from javsp.datatype import MovieInfo


# 初始化 Request 实例
request = Request(use_scraper=True)
request.headers['Accept-Language'] = 'zh-TW,zh;q=0.9'
request.timeout = 20

logger = logging.getLogger(__name__)
base_url = 'https://airav.io'


def search_movie(dvdid):
    """通过搜索番号获取指定影片在网站上的编号。"""
    page = 0
    count = 1
    result = []
    while len(result) < count:
        url = f'{base_url}/api/video/list?lang=zh-TW&lng=zh-TW&search={dvdid}&page={page}'
        r = request.get(url).json()
        if r['result']:
            result.extend(r['result'])
            count = r['count']
            page += 1
        else:
            break

    if not result:
        raise MovieNotFoundError(__name__, dvdid)

    result.sort(key=lambda x: x['barcode'])
    target = dvdid.replace('-', '_')
    for item in result:
        barcode = item['barcode'].replace('-', '_')
        if target in barcode:
            return item['barcode']
    raise MovieNotFoundError(__name__, dvdid, result)


def parse_data(movie: MovieInfo):
    """解析指定番号的影片数据。"""
    # 使用繁体数据，尽量保持女优名等与其他站点一致。
    url = f'{base_url}/api/video/barcode/{movie.dvdid}?lng=zh-TW'
    resp = request.get(url).json()

    # 仅数字类型番号尝试搜索，避免匹配到错误影片。
    if resp['count'] == 0 and re.match(r'\d{6}[-_]\d{2,3}', movie.dvdid):
        barcode = search_movie(movie.dvdid)
        if barcode:
            url = f'{base_url}/api/video/barcode/{barcode}?lng=zh-TW'
            resp = request.get(url).json()
    if resp['count'] == 0:
        raise MovieNotFoundError(__name__, movie.dvdid, resp)

    data = resp['result']
    dvdid = data['barcode']
    movie.dvdid = dvdid
    movie.url = base_url + '/video/' + dvdid
    movie.plot = unescape(data['description']) or None
    movie.cover = data['img_url']
    movie.genre = [i['name'] for i in data['tags']]
    movie.title = unescape(data['name'])
    movie.actress = [i['name'] for i in data['actors']]
    movie.publish_date = data['publish_date']
    movie.preview_pics = data['images'] or []
    if data['factories']:
        movie.producer = data['factories'][0]['name']

    if Cfg().crawler.hardworking:
        # 使用 API 返回的番号。
        video_url = f"{base_url}/api/video/getVideoMedia?barcode={dvdid}&vid={data['vid']}"
        resp = request.get(video_url).json()
        if 'data' in resp:
            movie.preview_video = resp['data'].get('url')

    # 这些版本的标题、简介和标签可能不准确。
    for keyword in ('馬賽克破壞版', '馬賽克破解版', '無碼流出版'):
        if movie.title and keyword in movie.title:
            movie.title = None
            movie.genre = []
        if movie.plot and keyword in movie.plot:
            movie.plot = None
            movie.genre = []
        if not any([movie.title, movie.plot, movie.genre]):
            break


if __name__ == '__main__':
    import pretty_errors
    pretty_errors.configure(display_link=True)
    logger.root.handlers[1].level = logging.DEBUG

    movie = MovieInfo('DSAD-938')
    try:
        parse_data(movie)
        print(movie)
    except CrawlerError as e:
        logger.error(e, exc_info=1)
