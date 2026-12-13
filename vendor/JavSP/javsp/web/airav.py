"""airav 抓取入口（已退役，兼容保留）。

生产入口为 :mod:`javsp.web.airavfix`；本模块仅转发，确保仍按旧模块名
导入的调用方与测试使用同一套解析实现。
"""
from javsp.web.airavfix import (  # noqa: F401
    base_url,
    parse_data,
    permanent_url,
    request,
    search_movie,
)
