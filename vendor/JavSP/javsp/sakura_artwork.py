"""Independent AVMOO image lookup for SakuraMedia-style missing-artwork fallback."""
import logging
import re
import threading
import unicodedata
from urllib.parse import urlsplit

from lxml import html

import requests

logger = logging.getLogger(__name__)
_SITE = 'https://avmoo.shop'
_API = _SITE + '/jav/data/api/'
_USER_AGENT = 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/115.0.0.0 Safari/537.36'
_HEADERS = {'User-Agent': _USER_AGENT, 'X-Requested-With': 'XMLHttpRequest', 'Origin': _SITE, 'Referer': _SITE + '/'}
_TIMEOUT = (4, 8)
_CDN = 'jp.netcdn.space'
_MAX_MATCHES = 5


def _number(value):
    if not isinstance(value, str):
        return ''
    value = unicodedata.normalize('NFKC', value).strip().upper()
    if not re.fullmatch(r'[A-Z0-9][A-Z0-9\s_-]*', value):
        return ''
    value = re.sub(r'[\s_-]+', '', value)
    return re.sub(r'^FC2PPV(?=\d+$)', 'FC2', value)


def same_movie_number(expected, actual):
    number = _number(expected)
    return bool(number and number == _number(actual))


def _image_url(value):
    if not isinstance(value, str):
        return None
    try:
        url = urlsplit(value)
        if url.scheme == 'https' and url.netloc == _CDN and url.path:
            return value
    except ValueError:
        pass
    return None


class SakuraArtwork:
    """One ordered, lazy lookup per movie, replayable separately for cover and stills."""

    def __init__(self, movie_number, *, proxies=None, fetch=None):
        self.movie_number = movie_number
        self.proxies = proxies
        self.fetch = fetch or self._fetch
        self._csrf = None
        self._pages = self._matched_pages()
        self._matched = []
        # Cover and stills listing can be requested concurrently (image stage
        # overlap); both replay the lazily fetched matched details in order.
        self._lock = threading.RLock()

    def _detail_at(self, index):
        with self._lock:
            while len(self._matched) <= index:
                detail = next(self._pages, None)
                if detail is None:
                    return None
                self._matched.append(detail)
            return self._matched[index]

    def _fetch(self, endpoint, query):
        if self._csrf is None:
            with requests.get(_SITE + '/', proxies=self.proxies, timeout=_TIMEOUT,
                              headers={'User-Agent': _USER_AGENT}) as response:
                response.raise_for_status()
                tokens = html.fromstring(response.content).xpath('//meta[@name="csrf-token"]/@content')
                if not tokens:
                    raise ValueError('AVMOO 页面缺少请求令牌')
                self._csrf = ({**_HEADERS, 'X-CSRF-Token': tokens[0]}, response.cookies)
        headers, cookies = self._csrf
        arguments = [query, 60, 1] if endpoint == 'search' else [query['code'], query['lang']]
        with requests.post(_API + endpoint, json=arguments, proxies=self.proxies, timeout=_TIMEOUT,
                           headers=headers, cookies=cookies, allow_redirects=False) as response:
            response.raise_for_status()
            data = response.json()
        if not isinstance(data, dict) or data.get('code') != 200:
            raise ValueError('AVMOO 元数据接口返回错误')
        return data.get('data')

    def _matched_pages(self):
        if not _number(self.movie_number):
            return
        try:
            results = self.fetch('search', {'search': self.movie_number, 'lang': 'cn'})
        except (requests.RequestException, ValueError, html.etree.ParserError) as exc:
            logger.debug('AVMOO 图片搜索失败：%s', type(exc).__name__)
            return
        if not isinstance(results, list):
            return
        ids = set()
        for item in results:
            if not isinstance(item, dict) or not same_movie_number(self.movie_number, item.get('movieFanHao')):
                continue
            code = item.get('movieId')
            if not isinstance(code, str) or not re.fullmatch(r'[A-Za-z0-9_-]{1,64}', code) or code in ids:
                continue
            ids.add(code)
            try:
                detail = self.fetch('getMovie', {'code': code, 'lang': 'cn'})
                if isinstance(detail, dict) and same_movie_number(self.movie_number, detail.get('movieFanHao')):
                    yield detail
            except (requests.RequestException, ValueError) as exc:
                logger.debug('AVMOO 图片详情失败：%s', type(exc).__name__)
            if len(ids) >= _MAX_MATCHES:
                return

    def urls(self, kind):
        seen = set()
        for index in range(_MAX_MATCHES):
            detail = self._detail_at(index)
            if detail is None:
                return
            if kind == 'cover':
                candidates = (detail.get('posterLarge'), detail.get('posterSmall'))
            else:
                candidates = detail.get('sampleLarge')
                if not isinstance(candidates, list):
                    continue
            for value in candidates:
                url = _image_url(value)
                if url and url not in seen:
                    seen.add(url)
                    yield url
