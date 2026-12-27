"""网络请求的统一接口"""
import os
import sys
import time
import tempfile
import logging
import requests
import contextlib
from urllib.parse import urljoin, urlsplit
import cloudscraper
import lxml.html
from tqdm import tqdm
from lxml import etree
from lxml.html.clean import Cleaner
from requests.models import Response


from javsp.config import Cfg
from javsp.artwork_validation import validate_image, check_response_artwork
from javsp.cookiecloud import (cookie_entries_for_url, cookies_for_url, request_cookie_entries,
                               request_cookies, cf_cookie_passthrough_enabled)
from javsp.flaresolverr import fallback as browser_fallback, manual_page, is_challenge
from javsp.progress import enabled as progress_enabled
from javsp.network_budget import bounded_request, network_deadline, check_deadline, request_timeout, response_chunks
from javsp.web.exceptions import *


__all__ = ['Request', 'get_html', 'post_html', 'request_get', 'resp2html', 'is_connectable', 'download', 'get_resp_text', 'read_proxy']


headers = {'User-Agent': 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/115.0.0.0 Safari/537.36'}

logger = logging.getLogger(__name__)
# 删除js脚本相关的tag，避免网页检测到没有js运行环境时强行跳转，影响调试
cleaner = Cleaner(kill_tags=['script', 'noscript'])

def _browser_cookies(url, extra=None):
    """Browser fallback/worker payload: CookieCloud metadata plus explicit cookies."""
    entries = cookie_entries_for_url(url)
    for name, value in cookies_for_url(url).items():
        if name not in entries:
            entries[name] = value
    for name, value in (extra or {}).items():
        entries[str(name)] = value
    return entries


def read_proxy():
    if Cfg().network.proxy_server is None:
        return {}
    else:
        proxy = str(Cfg().network.proxy_server)
        return {'http': proxy, 'https': proxy}

# 与网络请求相关的功能汇总到一个模块中以方便处理，但是不同站点的抓取器又有自己的需求（针对不同网站
# 需要使用不同的UA、语言等）。每次都传递参数很麻烦，而且会面临函数参数越加越多的问题。因此添加这个
# 处理网络请求的类，它带有默认的属性，但是也可以在各个抓取器模块里进行进行定制
class Request():
    """作为网络请求出口并支持各个模块定制功能"""
    def __init__(self, use_scraper=False, *, cookiecloud_only=False, manual_on_challenge=False) -> None:
        if cookiecloud_only and manual_on_challenge:
            raise ValueError('CookieCloud-only 不允许人工验证')
        self.manual_on_challenge = manual_on_challenge
        self._use_snapshot = cookiecloud_only or manual_on_challenge
        # 必须使用copy()，否则各个模块对headers的修改都将会指向本模块中定义的headers变量，导致只有最后一个对headers的修改生效
        self.headers = headers.copy()
        self.cookies = {}

        self.proxies = read_proxy()
        self.timeout = Cfg().network.timeout.total_seconds()
        if self._use_snapshot or not use_scraper:
            self.scraper = None
            self.__get = requests.get
            self.__post = requests.post
            self.__head = requests.head
        else:
            self.scraper = cloudscraper.create_scraper()
            self.__get = self._scraper_monitor(self.scraper.get)
            self.__post = self._scraper_monitor(self.scraper.post)
            self.__head = self._scraper_monitor(self.scraper.head)

    def _scraper_monitor(self, func):
        """监控cloudscraper的工作状态，遇到不支持的Challenge时尝试退回常规的requests请求"""
        def wrapper(*args, **kw):
            try:
                return func(*args, **kw)
            except (requests.exceptions.SSLError, requests.exceptions.Timeout):
                raise
            except Exception as e:
                check_deadline()
                kw['timeout'] = request_timeout(kw.get('timeout', self.timeout))
                logger.debug(f"无法通过CloudFlare检测: '{e}', 尝试退回常规的requests请求")
                if func == self.scraper.get:
                    return requests.get(*args, **kw)
                else:
                    return requests.post(*args, **kw)
        return wrapper

    def _snapshot_request(self, method, url, delay_raise, data=None):
        # A flat requests cookie dict otherwise follows redirects to unrelated hosts.
        origin = urlsplit(url)[:2]
        with network_deadline(self.timeout):
            for _ in range(6):
                target = urlsplit(url)
                if target.scheme not in ('http', 'https') or not target.hostname or target.username is not None:
                    raise WebsiteError('无效的站点地址')
                defaults = self.cookies if target[:2] == origin else {}
                entries = request_cookie_entries(url)
                snapshot = request_cookies(entries, defaults)
                response = bounded_request(
                    method, url, headers=self.headers, proxies=self.proxies,
                    cookies=snapshot, timeout=self.timeout,
                    allow_redirects=False, **({'data': data} if data is not None else {}))
                if is_challenge(response):
                    # Only JavLibrary opts in. Never invoke the legacy solve/fallback chain.
                    if self.manual_on_challenge and method == requests.get:
                        network = Cfg().network
                        if getattr(network, 'manual_browser_enabled', False) is True:
                            break
                    if not cf_cookie_passthrough_enabled():
                        reason = 'CF Cookie 透传已禁用'
                    elif not snapshot.get('cf_clearance'):
                        reason = '该域验证 Cookie 缺失或已过期'
                    else:
                        reason = '该域验证 Cookie 未获接受，请核对有效期、UA 和出口 IP'
                    raise SiteBlocked(f'CF 挑战：{reason}；请检查 CookieCloud 同步')
                if not response.is_redirect:
                    if not delay_raise:
                        response.raise_for_status()
                    return response
                url = urljoin(url, response.headers['Location'])
                if response.status_code in (301, 302, 303) and method != requests.head:
                    method, data = requests.get, None
                elif data is not None and urlsplit(url)[:2] != origin:
                    raise WebsiteError('拒绝跨站重发请求数据')
            else:
                raise WebsiteError('站点重定向次数过多')

        # The operator window has its own timeout under the outer scrape deadline,
        # not the short HTTP redirect budget. No retry on cancellation or timeout.
        from javsp.flaresolverr import manual_solve
        try:
            return manual_solve(url, network, entries)
        except requests.Timeout:
            raise WebsiteError('人工验证等待超时') from None

    def get(self, url, delay_raise=False):
        if self._use_snapshot:
            return self._snapshot_request(self.__get, url, delay_raise)
        cookies = {**cookies_for_url(url), **self.cookies}
        browser_cookies = _browser_cookies(url, self.cookies)
        manual = manual_page(url, Cfg().network, browser_cookies)
        if manual is not None: return manual
        r = bounded_request(self.__get, url,
                      headers=self.headers,
                      proxies=self.proxies,
                      cookies=cookies,
                      timeout=self.timeout)
        r = browser_fallback(r, url, Cfg().network, browser_cookies)
        if not delay_raise:
            r.raise_for_status()
        return r

    def post(self, url, data, delay_raise=False):
        if self._use_snapshot:
            return self._snapshot_request(self.__post, url, delay_raise, data)
        cookies = {**cookies_for_url(url), **self.cookies}
        r = bounded_request(self.__post, url,
                      data=data,
                      headers=self.headers,
                      proxies=self.proxies,
                      cookies=cookies,
                      timeout=self.timeout)
        if not delay_raise:
            r.raise_for_status()
        return r

    def head(self, url, delay_raise=True):
        if self._use_snapshot:
            return self._snapshot_request(self.__head, url, delay_raise)
        cookies = {**cookies_for_url(url), **self.cookies}
        r = bounded_request(self.__head, url,
                      headers=self.headers,
                      proxies=self.proxies,
                      cookies=cookies,
                      timeout=self.timeout)
        if not delay_raise:
            r.raise_for_status()
        return r

    def get_html(self, url):
        r = self.get(url)
        html = resp2html(r)
        return html


class DownloadProgressBar(tqdm):
    def update_to(self, b=1, bsize=1, tsize=None):
        if tsize is not None:
            self.total = tsize
        self.update(b * bsize - self.n)


def request_get(url, cookies={}, timeout=None, delay_raise=False):
    """获取指定url的原始请求"""
    if timeout is None:
        timeout = Cfg().network.timeout.total_seconds()
    browser_cookies = _browser_cookies(url, cookies)
    manual = manual_page(url, Cfg().network, browser_cookies)
    if manual is not None: return manual
    
    r = bounded_request(requests.get, url, headers=headers, proxies=read_proxy(), cookies={**cookies_for_url(url), **cookies}, timeout=timeout)
    r = browser_fallback(r, url, Cfg().network, browser_cookies)
    if not delay_raise:
        if r.status_code == 403 and b'>Just a moment...<' in r.content:
            raise SiteBlocked(f"403 Forbidden: 无法通过CloudFlare检测: {url}")
        else:
            r.raise_for_status()
    return r


def request_post(url, data, cookies={}, timeout=None, delay_raise=False):
    """向指定url发送post请求"""
    if timeout is None:
        timeout = Cfg().network.timeout.total_seconds()
    r = bounded_request(requests.post, url, data=data, headers=headers, proxies=read_proxy(), cookies={**cookies_for_url(url), **cookies}, timeout=timeout)
    if not delay_raise:
        r.raise_for_status()
    return r


def get_resp_text(resp: Response, encoding=None):
    """提取Response的文本"""
    if encoding:
        resp.encoding = encoding
    else:
        resp.encoding = resp.apparent_encoding
    return resp.text


def get_html(url, encoding='utf-8'):
    """使用get方法访问指定网页并返回经lxml解析后的document"""
    resp = request_get(url)
    text = get_resp_text(resp, encoding=encoding)
    html = lxml.html.fromstring(text)
    html.make_links_absolute(url, resolve_base_href=True)
    # 清理功能仅应在需要的时候用来调试网页（如prestige），否则可能反过来影响调试（如JavBus）
    # html = cleaner.clean_html(html)
    if hasattr(sys, 'javsp_debug_mode'):
        lxml.html.open_in_browser(html, encoding=encoding)  # for develop and debug
    return html


def resp2html(resp, encoding='utf-8') -> lxml.html.HtmlComment:
    """将request返回的response转换为经lxml解析后的document"""
    text = get_resp_text(resp, encoding=encoding)
    html = lxml.html.fromstring(text)
    html.make_links_absolute(resp.url, resolve_base_href=True)
    # html = cleaner.clean_html(html)
    if hasattr(sys, 'javsp_debug_mode'):
        lxml.html.open_in_browser(html, encoding=encoding)  # for develop and debug
    return html


def post_html(url, data, encoding='utf-8', cookies={}):
    """使用post方法访问指定网页并返回经lxml解析后的document"""
    resp = request_post(url, data, cookies=cookies)
    return parse_post_html(resp, url, encoding)


def parse_post_html(resp, url, encoding='utf-8'):
    text = get_resp_text(resp, encoding=encoding)
    html = lxml.html.fromstring(text)
    # jav321提供ed2k形式的资源链接，其中的非ASCII字符可能导致转换失败，因此要先进行处理
    ed2k_tags = html.xpath("//a[starts-with(@href,'ed2k://')]")
    for tag in ed2k_tags:
        tag.attrib['ed2k'], tag.attrib['href'] = tag.attrib['href'], ''
    html.make_links_absolute(url, resolve_base_href=True)
    for tag in ed2k_tags:
        tag.attrib['href'] = tag.attrib['ed2k']
        tag.attrib.pop('ed2k')
    # html = cleaner.clean_html(html)
    # lxml.html.open_in_browser(html, encoding=encoding)  # for develop and debug
    return html


def dump_xpath_node(node, filename=None):
    """将xpath节点dump到文件"""
    if not filename:
        filename = node.tag + '.html'
    with open(filename, 'wt', encoding='utf-8') as f:
        content = etree.tostring(node, pretty_print=True).decode('utf-8')
        f.write(content)


def is_connectable(url, timeout=3):
    """测试与指定url的连接"""
    try:
        r = bounded_request(requests.get, url, headers=headers, timeout=timeout)
        return True
    except requests.exceptions.RequestException as e:
        logger.debug(f"Not connectable: {url}\n" + repr(e))
        return False


# Covers and preview images are small; updater archives also use this interface.
MAX_IMAGE_BYTES = 32 * 1024 * 1024
MAX_DOWNLOAD_BYTES = 512 * 1024 * 1024
DOWNLOAD_DEADLINE = 120
_IMAGE_SUFFIXES = {'.jpg', '.jpeg', '.png', '.webp', '.gif', '.bmp', '.avif', '.tif', '.tiff'}


def _validate_download(path, destination):
    if os.path.splitext(os.fspath(destination))[1].lower() in _IMAGE_SUFFIXES:
        validate_image(path, min_side=8)


def _download_limit(destination):
    return MAX_IMAGE_BYTES if os.path.splitext(os.fspath(destination))[1].lower() in _IMAGE_SUFFIXES else MAX_DOWNLOAD_BYTES


@contextlib.contextmanager
def _download_target(destination, *, transaction=None, accept=None):
    directory = os.path.dirname(os.path.abspath(destination))
    if transaction is not None:
        with transaction.image_partial(destination) as temporary:
            with temporary.open('wb') as stream:
                yield stream, temporary
            _validate_download(temporary, destination)
            check_deadline()
            if accept is None or accept(temporary):
                transaction.publish_image(temporary, destination)
        return
    descriptor, temporary = tempfile.mkstemp(prefix='.javsp-download-', suffix='.part', dir=directory)
    try:
        with os.fdopen(descriptor, 'wb') as stream:
            yield stream, temporary
        _validate_download(temporary, destination)
        check_deadline()
        os.replace(temporary, destination)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


def urlretrieve(url, filename=None, reporthook=None, headers=None, *, transaction=None, accept=None):
    """Download completely and validate before replacing a destination."""
    request_headers = dict(headers or {})
    if 'arzon' in url:
        request_headers['Referer'] = 'https://www.arzon.jp/'
    limit = _download_limit(filename)
    with network_deadline(DOWNLOAD_DEADLINE):
        timeout = request_timeout(Cfg().network.timeout.total_seconds())
        with contextlib.closing(requests.get(url, headers=request_headers, proxies=read_proxy(),
                                            timeout=timeout, stream=True)) as response:
            response.raise_for_status()
            if os.path.splitext(os.fspath(filename))[1].lower() in _IMAGE_SUFFIXES:
                check_response_artwork(response, url)
            size = int(response.headers.get('Content-Length', -1))
            if size > limit:
                raise ValueError('Download exceeds maximum allowed size')
            with _download_target(filename, transaction=transaction, accept=accept) as (stream, temporary):
                total = 0
                if reporthook:
                    reporthook(0, 1, size)
                for chunk in response_chunks(response, limit):
                    stream.write(chunk)
                    total += len(chunk)
                    if reporthook:
                        reporthook(total, 1, size)
                if size >= 0 and not response.headers.get('Content-Encoding') and total != size:
                    raise ValueError('Incomplete download')


def download(url, output_path, desc=None, *, transaction=None, accept=None):
    """Download remote resources or copy fc2fan mirror files atomically."""
    if not url.startswith(('http://', 'https://')):
        start_time = time.monotonic()
        with network_deadline(DOWNLOAD_DEADLINE):
            limit = _download_limit(output_path)
            with open(url, 'rb') as source, _download_target(output_path, transaction=transaction, accept=accept) as (target, temporary):
                filesize = 0
                while True:
                    check_deadline()
                    chunk = source.read(64 * 1024)
                    if not chunk:
                        break
                    filesize += len(chunk)
                    if filesize > limit:
                        raise ValueError('Download exceeds maximum allowed size')
                    target.write(chunk)
        elapsed = max(time.monotonic() - start_time, 1e-9)
        return {'total': filesize, 'elapsed': elapsed, 'rate': filesize / elapsed}
    if not desc:
        desc = url.split('/')[-1]
    referrer = headers.copy()
    referrer['referer'] = url[:url.find('/', 8)+1]
    with DownloadProgressBar(unit='B', unit_scale=True,
                             disable=progress_enabled(), miniters=1, desc=desc, leave=False) as progress:
        urlretrieve(url, filename=output_path, reporthook=progress.update_to, headers=referrer,
                    transaction=transaction, accept=accept)
        return {key: progress.format_dict[key] for key in ('total', 'elapsed', 'rate')}


def open_in_chrome(url, new=0, autoraise=True):
    """使用指定的Chrome Profile打开url，便于调试"""
    import subprocess
    chrome = R'C:\Program Files\Google\Chrome\Application\chrome.exe'
    subprocess.run(f'"{chrome}" --profile-directory="Profile 2" {url}', shell=True)

import webbrowser
webbrowser.open = open_in_chrome


if __name__ == "__main__":
    import pretty_errors
    pretty_errors.configure(display_link=True)
    download('https://www.javbus.com/pics/cover/6n54_b.jpg', 'cover.jpg')
