"""从JavLibrary抓取数据"""
import logging
from urllib.parse import urlencode, urlsplit


from javsp.web.base import Request, resp2html
from javsp.web._javlib_detail import parse_detail, select_detail_url
from javsp.config import Cfg, CrawlerID
from javsp.datatype import  MovieInfo


# 初始化Request实例
request = Request(cookiecloud_only=True)

logger = logging.getLogger(__name__)
permanent_url = 'https://www.javlibrary.com'
base_url = ''


def init_network_cfg():
    """旧预设仍可选择 javlib；不再预探测多个入口或切换代理。"""
    network = Cfg().network
    if network.proxy_server:
        return permanent_url
    return str(network.proxy_free.get(CrawlerID.javlib) or permanent_url)


# TODO: 发现JavLibrary支持使用cid搜索，会直接跳转到对应的影片页面，也许可以利用这个功能来做cid到dvdid的转换
def parse_data(movie: MovieInfo):
    """解析指定番号的影片数据"""
    global base_url
    if not base_url:
        base_url = init_network_cfg()
    requested = movie.dvdid.strip()
    url = base_url.rstrip('/') + '/cn/vl_searchbyid.php?' + urlencode({'keyword': requested})
    resp = request.get(url)
    html = resp2html(resp)
    if not html.xpath("//div[@id='video_info']"):
        final = urlsplit(resp.url)
        if resp.history and final.netloc != urlsplit(base_url).netloc:
            base_url = f'{final.scheme}://{final.netloc}'
            logger.warning(f"请将配置文件中的JavLib免代理地址更新为: {base_url}")
            resp = request.get(base_url + '/cn/vl_searchbyid.php?' + urlencode({'keyword': requested}))
            html = resp2html(resp)
        if not html.xpath("//div[@id='video_info']"):
            resp = request.get(select_detail_url(html, resp.url, requested))
            html = resp2html(resp)
    parse_detail(movie, html, resp.url, permanent_url)


if __name__ == "__main__":
    import pretty_errors
    pretty_errors.configure(display_link=True)
    base_url = permanent_url
    movie = MovieInfo('IPX-177')
    try:
        parse_data(movie)
        print(movie)
    except CrawlerError as e:
        print(e)
