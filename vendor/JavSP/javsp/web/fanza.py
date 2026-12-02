"""从fanza抓取数据"""
import re
import json
import logging
from datetime import datetime, timedelta, timezone
from typing import Dict, List
from urllib.parse import urlencode, urlsplit, urlunsplit


from javsp.web.base import Request, resp2html
from javsp.web.exceptions import *
from javsp.config import Cfg
from javsp.datatype import MovieInfo
from javsp.web.parsing import artwork_url


logger = logging.getLogger(__name__)
base_url = 'https://www.dmm.co.jp'
# 初始化Request实例（要求携带已通过R18认证的cookies，否则会被重定向到认证页面）
request = Request()
request.cookies = {'age_check_done': '1'}
request.headers['Accept-Language'] = 'ja,en-US;q=0.9'

_CATALOG_URL = 'https://api.video.dmm.co.jp/graphql'
_VIDEO_HOST = 'video.dmm.co.jp'
_JST = timezone(timedelta(hours=9))
api_request = Request()
api_request.headers.update({'Content-Type': 'application/json', 'Accept': 'application/json',
                            'Origin': f'https://{_VIDEO_HOST}', 'Referer': f'https://{_VIDEO_HOST}/'})
_CATALOG_QUERY = '''query JavSPProduct($id: ID!) {
  ppvContent(id: $id) {
    id title description makerReleasedAt duration
    maker { name }
    label { name }
    series { name }
    actresses { name }
    directors { name }
    genres { id name }
    packageImage { largeUrl mediumUrl }
    sampleImages { imageUrl }
  }
}'''
_LEGACY_DETAIL = re.compile(r'^/([^/]+)/([^/]+)/-/detail/=/cid=([^/]+)/?$')
_LIMITED_STATUS = (401, 403, 429)


_PRODUCT_PRIORITY = {'digital': 10, 'mono': 5, 'monthly': 2, 'rental': 1}
_TYPE_PRIORITY = {'videoa': 10, 'anime': 8, 'nikkatsu': 6, 'doujin': 4, 'dvd': 3, 'ppr': 2, 'paradisetv': 1}
def sort_search_result(result: List[Dict]):
    """排序搜索结果"""
    scores = {i['url']:(_PRODUCT_PRIORITY.get(i['product'], 0), _TYPE_PRIORITY.get(i['type'], 0)) for i in result}
    sorted_result = sorted(result, key=lambda x:scores[x['url']], reverse=True)
    return sorted_result


def get_urls_of_cid(cid: str) -> List[Dict]:
    """Sort legacy pages containing the requested CID only."""
    query = urlencode({'redirect': 1, 'enc': 'UTF-8', 'category': '', 'searchstr': cid, 'commit.x': 0, 'commit.y': 0})
    r = request.get(f'{base_url}/search/?{query}', delay_raise=True)
    if r.status_code == 404:
        raise MovieNotFoundError(__name__, cid)
    html = resp2html_wrapper(r)
    matches = {}
    host = urlsplit(base_url).hostname
    for url in html.xpath("//ul[@id='list']/li/div/p/a/@href"):
        parsed = urlsplit(url)
        match = _LEGACY_DETAIL.fullmatch(parsed.path)
        if not match or parsed.hostname != host or match[3].casefold() != cid.casefold():
            continue
        detail = urlunsplit((parsed.scheme, parsed.netloc, parsed.path.rstrip('/') + '/', '', ''))
        matches[detail] = {'product': match[1], 'type': match[2], 'url': detail}
    if not matches:
        raise MovieNotFoundError(__name__, cid)
    return sort_search_result(list(matches.values()))


def resp2html_wrapper(resp):
    if resp.status_code in _LIMITED_STATUS or urlsplit(resp.url).path.startswith(('/age_check/', '/login/')):
        raise SiteBlocked('FANZA 请求受限，请检查访问地区和年龄验证状态')
    resp.raise_for_status()
    html = resp2html(resp)
    if 'not available in your region' in html.text_content():
        raise SiteBlocked('FANZA不允许从当前IP所在地区访问，请检查你的网络和代理服务器设置')
    return html


def _sample_image(value, cid):
    url = artwork_url(value)
    if not url:
        return None
    parts = urlsplit(url)
    # The catalog's numbered Digital Video thumbnails have corresponding full-size jp-N assets.
    prefix = f'/pics_dig/digital/video/{cid}/{cid}'
    match = re.fullmatch(re.escape(prefix) + r'(-[0-9]+\.jpg)', parts.path)
    if parts.hostname == 'awsimgsrc.dmm.co.jp' and match:
        return parts._replace(path=f'{prefix}jp{match[1]}').geturl()
    return url


def _parse_catalog(movie, cid):
    payload = json.dumps({'query': _CATALOG_QUERY, 'variables': {'id': cid}})
    response = api_request.post(_CATALOG_URL, payload, delay_raise=True)
    if response.status_code in _LIMITED_STATUS:
        raise SiteBlocked(f'FANZA 目录请求受限（HTTP {response.status_code}）')
    response.raise_for_status()
    try:
        result = response.json()
    except ValueError as exc:
        raise WebsiteError('FANZA 目录没有返回 JSON') from exc
    data = result.get('data') if isinstance(result, dict) else None
    if not isinstance(data, dict) or 'ppvContent' not in data or result.get('errors'):
        raise WebsiteError('FANZA 目录返回错误或缺少详情字段')
    item = data['ppvContent']
    if item is None:
        raise MovieNotFoundError(__name__, cid)
    if not isinstance(item, dict) or item.get('id') != cid:
        raise WebsiteError('FANZA 详情 CID 与查询不匹配')
    title = item.get('title')
    if not isinstance(title, str) or not title.strip():
        raise WebsiteError('FANZA 详情缺少标题')

    released_at = item.get('makerReleasedAt')
    if released_at:
        released = datetime.fromisoformat(released_at.replace('Z', '+00:00'))
        movie.publish_date = (released.astimezone(_JST) if released.tzinfo else released).date().isoformat()
    duration = item.get('duration')
    if isinstance(duration, int) and duration > 0:
        movie.duration = str(duration // 60)
    package = item.get('packageImage') or {}
    movie.big_cover = artwork_url(package.get('largeUrl'))
    movie.cover = artwork_url(package.get('mediumUrl')) or movie.big_cover
    samples = (_sample_image(sample.get('imageUrl'), cid) for sample in item.get('sampleImages') or () if sample)
    movie.preview_pics = list(dict.fromkeys(url for url in samples if url))
    movie.plot = item.get('description')
    movie.producer = (item.get('maker') or {}).get('name')
    movie.publisher = (item.get('label') or {}).get('name')
    movie.serial = (item.get('series') or {}).get('name')
    movie.actress = [actor['name'] for actor in item.get('actresses') or () if actor and actor.get('name')]
    movie.director = next((actor['name'] for actor in item.get('directors') or () if actor and actor.get('name')), None)
    genres = [genre for genre in item.get('genres') or () if genre and genre.get('name') and genre.get('id')]
    movie.genre = [genre['name'] for genre in genres]
    movie.genre_id = [genre['id'] for genre in genres]
    movie.cid = cid
    movie.title = title.strip()
    movie.uncensored = False
    movie.url = f'https://{_VIDEO_HOST}/av/content/?' + urlencode({'id': cid})


def _parse_detail(movie, response, cid, parse_legacy):
    final = urlsplit(response.url)
    if final.hostname == _VIDEO_HOST and final.path.rstrip('/') == '/av/content':
        if response.status_code in _LIMITED_STATUS:
            raise SiteBlocked(f'FANZA 详情请求受限（HTTP {response.status_code}）')
        response.raise_for_status()
        _parse_catalog(movie, cid)
        return
    html = resp2html_wrapper(response)
    number = html.xpath("normalize-space(//td[text()='品番：']/following-sibling::td[1])")
    if not number or number.casefold() != cid:
        raise WebsiteError('FANZA 旧版详情缺少 CID 或与查询不匹配')
    parse_legacy(movie, html)
    movie.url = response.url


def parse_data(movie: MovieInfo):
    """Use the official catalog when the legacy detail URL redirects to the new player site."""
    cid = movie.cid.strip().lower()
    default_url = f'{base_url}/digital/videoa/-/detail/=/cid={cid}/'
    response = request.get(default_url, delay_raise=True)
    if response.status_code != 404:
        _parse_detail(movie, response, cid, parse_videoa_page)
        return
    last_error = None
    for candidate in get_urls_of_cid(cid):
        parse_legacy = globals().get(f"parse_{candidate['type']}_page")
        if parse_legacy is None:
            continue
        response = request.get(candidate['url'], delay_raise=True)
        if response.status_code == 404:
            continue
        try:
            _parse_detail(movie, response, cid, parse_legacy)
            return
        except MovieNotFoundError:
            continue
        except (WebsiteError, IndexError) as exc:
            last_error = exc
            logger.debug('无法解析 FANZA 候选 %s', candidate['url'], exc_info=True)
    if last_error is not None:
        raise WebsiteError(f'FANZA: 无法解析 CID {cid} 的候选详情') from last_error
    raise MovieNotFoundError(__name__, cid)


def parse_videoa_page(movie: MovieInfo, html):
    """解析AV影片的页面布局"""
    title = html.xpath("//div[@class='hreview']/h1/text()")[0]
    # 注意: 浏览器在渲染时会自动加上了'tbody'字段，但是原始html网页中并没有，因此xpath解析时还是要按原始网页的来
    container = html.xpath("//table[@class='mg-b12']/tr/td")[0]
    cover = container.xpath("//div[@id='sample-video']/a/@href")[0]
    # 采用'配信開始日'作为发布日期: https://www.zhihu.com/question/57513172/answer/153219083
    date_tag = container.xpath("//td[text()='配信開始日：']/following-sibling::td/text()")
    if date_tag:
        movie.publish_date = date_tag[0].strip().replace('/', '-')
    duration_str = container.xpath("//td[text()='収録時間：']/following-sibling::td/text()")[0].strip()
    match = re.search(r'\d+', duration_str)
    if match:
        movie.duration = match.group(0)
    # 女优、导演、系列：字段不存在时，匹配将得到空列表。暂未发现有名字不显示在a标签中的情况
    actress = container.xpath("//span[@id='performer']/a/text()")
    director_tag = container.xpath("//td[text()='監督：']/following-sibling::td/a/text()")
    if director_tag:
        movie.director = director_tag[0].strip()
    serial_tag = container.xpath("//td[text()='シリーズ：']/following-sibling::td/a/text()")
    if serial_tag:
        movie.serial = serial_tag[0].strip()
    producer_tag = container.xpath("//td[text()='メーカー：']/following-sibling::td/a/text()")
    if producer_tag:
        movie.producer = producer_tag[0].strip()
    # label: 大意是某个系列策划用同样的番号，例如ABS打头的番号label是'ABSOLUTELY PERFECT'，暂时用不到
    # label_tag = container.xpath("//td[text()='レーベル：']/following-sibling::td/a/text()")
    # if label_tag:
    #     label = label_tag[0].strip()
    # fanza会把促销信息也写进genre……因此要根据tag指向的链接类型进行筛选
    genre_tags = container.xpath("//td[text()='ジャンル：']/following-sibling::td/a[contains(@href,'?keyword=') or contains(@href,'article=keyword')]")
    genre, genre_id = [], []
    for tag in genre_tags:
        genre.append(tag.text.strip())
        genre_id.append(tag.get('href').split('=')[-1].strip('/'))
    cid = container.xpath("//td[text()='品番：']/following-sibling::td/text()")[0].strip()
    plot = container.xpath("//div[contains(@class, 'mg-b20 lh4')]/text()")[0].strip()
    preview_pics = container.xpath("//a[@name='sample-image']/img/@src")
    score_tag = container.xpath("//p[@class='d-review__average']/strong/text()")
    if score_tag:
        match = re.search(r'\d+', score_tag[0].strip())
        if match:
            score = float(match.group()) * 2
            movie.score = f'{score:.2f}'
    else:
        score_img = container.xpath("//td[text()='平均評価：']/following-sibling::td/img/@src")[0]
        movie.score = int(score_img.split('/')[-1].split('.')[0]) # 00, 05 ... 50
    
    if Cfg().crawler.hardworking:
        # 预览视频是动态加载的，不在静态网页中
        video_url = f'{base_url}/service/digitalapi/-/html5_player/=/cid={movie.cid}'
        html2 = request.get_html(video_url)
        # 目前用到js脚本的地方不多，所以不使用专门的js求值模块，先用正则提取文本然后用json解析数据
        script = html2.xpath("//script[contains(text(),'getElementById(\"dmmplayer\")')]/text()")[0].strip()
        match = re.search(r'\{.*\}', script)
        # 主要是为了捕捉json.loads的异常，但是也借助try-except判断是否正则表达式是否匹配
        try:
            data = json.loads(match.group())
            video_url = data.get('src')
            if video_url and video_url.startswith('//'):
                video_url = 'https:' + video_url
            movie.preview_video = video_url
        except Exception as e:
            logger.debug('解析视频地址时异常: ' + repr(e))

    movie.cid = cid
    movie.title = title
    movie.cover = cover
    movie.actress = actress
    movie.genre = genre
    movie.genre_id = genre_id
    movie.plot = plot
    movie.preview_pics = preview_pics
    movie.uncensored = False    # 服务器在日本且面向日本国内公开发售，不会包含无码片


def parse_anime_page(movie: MovieInfo, html):
    """解析动画影片的页面布局"""
    title = html.xpath("//h1[@id='title']/text()")[0]
    container = html.xpath("//table[@class='mg-b12']/tr/td")[0]
    cover = container.xpath("//img[@name='package-image']/@src")[0]
    date_str = container.xpath("//td[text()='発売日：']/following-sibling::td/text()")[0].strip()
    publish_date = date_str.replace('/', '-')
    duration_tag = container.xpath("//td[text()='収録時間：']/following-sibling::td/text()")
    if duration_tag:
        movie.duration = duration_tag[0].strip().replace('分', '')
    serial_tag = container.xpath("//td[text()='シリーズ：']/following-sibling::td/a/text()")
    if serial_tag:
        movie.serial = serial_tag[0].strip()
    producer_tag = container.xpath("//td[text()='メーカー：']/following-sibling::td/a/text()")
    if producer_tag:
        movie.producer = producer_tag[0].strip()
    genre_tags = container.xpath("//td[text()='ジャンル：']/following-sibling::td/a[contains(@href,'article=keyword')]")
    genre, genre_id = [], []
    for tag in genre_tags:
        genre.append(tag.text.strip())
        genre_id.append(tag.get('href').split('=')[-1].strip('/'))
    cid = container.xpath("//td[text()='品番：']/following-sibling::td/text()")[0].strip()
    plot = container.xpath("//div[@class='mg-b20 lh4']/p")[0].text_content().strip()
    preview_pics = container.xpath("//a[@name='sample-image']/img/@data-lazy")
    score_img = container.xpath("//td[text()='平均評価：']/following-sibling::td/img/@src")[0]
    score = int(score_img.split('/')[-1].split('.')[0]) # 00, 05 ... 50

    movie.cid = cid
    movie.title = title
    movie.cover = cover
    movie.publish_date = publish_date
    movie.genre = genre
    movie.genre_id = genre_id
    movie.plot = plot
    movie.score = f'{score/5:.2f}'  # 转换为10分制
    movie.preview_pics = preview_pics
    movie.uncensored = False    # 服务器在日本且面向日本国内公开发售，不会包含无码片


# parse_dvd_page = parse_videoa_page    # 118wtktabf067
parse_ppr_page = parse_videoa_page
parse_nikkatsu_page = parse_videoa_page
parse_doujin_page = parse_anime_page


if __name__ == "__main__":
    import pretty_errors
    pretty_errors.configure(display_link=True)
    logger.root.handlers[1].level = logging.DEBUG

    movie = MovieInfo(cid='d_aisoft3356')
    try:
        parse_data(movie)
        print(movie)
    except CrawlerError as e:
        logger.error(e, exc_info=1)
