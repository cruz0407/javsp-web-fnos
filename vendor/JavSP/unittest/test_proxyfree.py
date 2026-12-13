import os
import sys

import pytest

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(__file__), '..')))
from javsp.web import proxyfree
from javsp.web.proxyfree import _choose_one, get_proxy_free_url


def test_get_url():
    assert get_proxy_free_url('javlib') != ''
    assert get_proxy_free_url('javdb') != ''


def test_get_url_with_prefer():
    prefer_url = 'https://www.baidu.com'
    assert prefer_url == get_proxy_free_url('javlib', prefer_url)


def test_choose_one_empty_list():
    assert _choose_one([]) == ''


def test_choose_one_none():
    # 抓取函数在页面结构变化时曾返回 None，不能把它当成可迭代对象
    assert _choose_one(None) == ''


def test_choose_one_single(monkeypatch):
    monkeypatch.setattr(proxyfree, 'is_connectable', lambda url, timeout=3: url == 'https://one.example')
    assert _choose_one(['https://one.example']) == 'https://one.example'


def test_choose_one_multiple_skips_dead(monkeypatch):
    seen = []

    def probe(url, timeout=3):
        seen.append((url, timeout))
        return url == 'https://second.example'

    monkeypatch.setattr(proxyfree, 'is_connectable', probe)
    urls = ['https://first.example', 'https://second.example']
    assert _choose_one(urls) == 'https://second.example'
    # 按顺序探测，每次连接测试都有 5 秒预算，不会无限等待
    assert seen == [('https://first.example', 5), ('https://second.example', 5)]


def test_all_candidates_timeout(monkeypatch):
    # is_connectable 把超时当作不可连接，全部超时的代理源必须退化为空字符串
    monkeypatch.setattr(proxyfree, 'is_connectable', lambda url, timeout=3: False)
    assert _choose_one(['https://slow1.example', 'https://slow2.example']) == ''


def test_source_exception_returns_empty(monkeypatch):
    def boom():
        raise OSError('network down')

    monkeypatch.setattr(proxyfree, '_get_javlib_urls', boom)
    assert get_proxy_free_url('javlib') == ''


def test_prefer_url_timeout_falls_back(monkeypatch):
    monkeypatch.setattr(proxyfree, '_get_javlib_urls', lambda: ['https://mirror.example'])

    def probe(url, timeout=3):
        return url == 'https://mirror.example'

    monkeypatch.setattr(proxyfree, 'is_connectable', probe)
    assert get_proxy_free_url('javlib', 'https://stale.example') == 'https://mirror.example'


def test_unknown_site_raises():
    with pytest.raises(Exception, match='proxy-free url'):
        get_proxy_free_url('no_such_site')


if __name__ == "__main__":
    print(get_proxy_free_url('javlib'))