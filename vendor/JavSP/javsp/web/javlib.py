"""从JavLibrary抓取数据"""
import logging
from urllib.parse import urlencode, urlsplit


from javsp.web.base import Request, read_proxy, resp2html
from javsp.web._javlib_detail import parse_detail, select_detail_url
from javsp.web.proxyfree import get_proxy_free_url
from javsp.config import Cfg, CrawlerID
from javsp.datatype import  MovieInfo


# 初始化Request实例
request = Request(use_scraper=True)

logger = logging.getLogger(__name__)
permanent_url = 'https://www.javlibrary.com'
base_url = ''


def init_network_cfg():
    """设置合适的代理模式和base_url"""
    request.timeout = 5
    proxy_free_url = get_proxy_free_url('javlib')
    urls = [str(Cfg().network.proxy_free[CrawlerID.javlib]), permanent_url]
    if proxy_free_url and proxy_free_url not in urls:
        urls.insert(1, proxy_free_url)
    # 使用代理容易触发IUAM保护，先尝试不使用代理访问
    proxy_cfgs = [{}, read_proxy()] if Cfg().network.proxy_server else [{}]
    for proxies in proxy_cfgs:
        request.proxies = proxies
        for url in urls:
            if proxies == {} and url == permanent_url:
                continue
            try:
                resp = request.get(url, delay_raise=True)
                if resp.status_code == 200:
                    request.timeout = Cfg().network.timeout.seconds
                    return url
            except Exception as e:
                logger.debug(f"Fail to connect to '{url}': {e}")
    logger.warning('无法绕开JavLib的反爬机制')
    request.timeout = Cfg().network.timeout.seconds
    return permanent_url


# TODO: 发现JavLibrary支持使用cid搜索，会直接跳转到对应的影片页面，也许可以利用这个功能来做cid到dvdid的转换
def parse_data(movie: MovieInfo):
    """解析指定番号的影片数据"""
    global base_url
    if not base_url:
        base_url = init_network_cfg()
        logger.debug(f"JavLib网络配置: {base_url}, proxy={request.proxies}")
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
