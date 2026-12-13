"""获取各个网站的免代理地址"""
import re
import sys
from urllib.parse import urlsplit

from javsp.web.base import is_connectable, get_html


def get_proxy_free_url(site_name: str, prefer_url=None) -> str:
    """获取指定网站的免代理地址
    Args:
        site_name (str): 站点名称
        prefer_url (str, optional): 优先测试此url是否可用
    Returns:
        str: 指定站点的免代理地址（失败时为空字符串）
    """
    if prefer_url and is_connectable(prefer_url, timeout=5):
        return prefer_url
    # 当prefer_url不可用时，尝试自动获取指定网站的免代理地址
    site_name = site_name.lower()
    func_name = f'_get_{site_name}_urls'
    get_funcs = [i for i in dir(sys.modules[__name__]) if i.startswith('_get_')]
    if func_name in get_funcs:
        get_urls = getattr(sys.modules[__name__], func_name)
        try:
            urls = get_urls()
            return _choose_one(urls)
        except:
            return ''
    else:
        raise Exception("Dont't know how to get proxy-free url for " + site_name)


def _choose_one(urls) -> str:
    for url in urls or []:
        if url and is_connectable(url, timeout=5):
            return url
    return ''


def _get_avsox_urls() -> list:
    html = get_html('https://tellme.pw/avsox')
    urls = html.xpath('//h4/strong/a/@href')
    return urls


def _get_javbus_urls() -> list:
    html = get_html('https://www.javbus.one/')
    text = html.text_content()
    urls = re.findall(r'防屏蔽地址：(https://(?:[\d\w][-\d\w]{1,61}[\d\w]\.){1,2}[a-z]{2,})', text, re.I | re.A)
    return urls


def _get_javlib_urls() -> list:
    html = get_html('https://github.com/javlibcom')
    # GitHub 会改动这个 div 上的附加 class（如 mb-3 -> tmp-mb-3），只认语义 class
    divs = html.xpath("//div[contains(concat(' ', normalize-space(@class), ' '), ' user-profile-bio ')]")
    if not divs:
        return []
    match = re.search(r'[\w\.]+', divs[0].text_content(), re.A)
    if not match:
        return []
    return [f'https://www.{match.group(0)}.com']


def _get_javdb_urls() -> list:
    # jav524.app 已不再提供 /js/index，改为读取官网页脚公布的「最新域名 / 永久域名」
    html = get_html('https://javdb.com')
    urls = []
    for href in html.xpath("//nav[contains(@class, 'sub-header')]//a/@href"):
        if not isinstance(href, str) or not href.startswith('https://'):
            continue
        host = urlsplit(href).hostname or ''
        # 页脚同时列出 App 专用域名，它们不是网页端刮削地址
        if host.startswith('app.') or 'javdb' not in host or href in urls:
            continue
        urls.append(href)
    return urls


if __name__ == "__main__":
    print('javdb:\t', _get_javdb_urls())
    print('javlib:\t', _get_javlib_urls())
