#!/usr/bin/env python3
# isort: skip_file
# pyright: reportMissingImports=false
"""Record Python-vendor error semantics for the 13 P1 sites (offline, no network).

For each site the vendor parse_data is driven against controlled fake HTTP
responses (404 / 403 / 429 / 500 / empty / structure-change / login / challenge /
redirect-home). The exception type, message and web.health.classify_exception
result are recorded to error_semantics.json so the Go error tests assert the
exact Kind + health vocabulary Python produces. Messages are health vocabulary /
URLs / avids only (no explicit content).

Usage:
    PYTHONPATH=vendor/JavSP python go/internal/crawler/sites/testdata/record_error_semantics.py
"""
from __future__ import annotations

import importlib
import json
import sys
from pathlib import Path
from unittest.mock import patch

import requests
from lxml import html as LH

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[4]
VENDOR = ROOT / "vendor" / "JavSP"
sys.path.insert(0, str(VENDOR))

from javsp.datatype import MovieInfo  # noqa: E402
from javsp.web.health import classify_exception  # noqa: E402
from javsp.web import exceptions as EX  # noqa: E402
from javsp.web import base as B  # noqa: E402

OUT = HERE / "error_semantics.json"

CF_BODY = b"<html><head><title>Just a moment...</title></head><body>Enable JavaScript and cookies to continue</body></html>"
LOGIN_BODY = b"<html><body><form action='/login'><input type='password' name='pw'></form></body></html>"
STRUCT_BODY = b"<html><head><title>ok</title></head><body><div>nothing relevant here</div></body></html>"
EMPTY_BODY = b""

HTTP_SCENARIOS = [
    ("http_404", 404, b"<html>nf</html>"),
    ("http_403", 403, b"<html>fb</html>"),
    ("http_429", 429, b"<html>rl</html>"),
    ("http_500", 500, b"<html>se</html>"),
    ("challenge_403", 403, CF_BODY),
    ("empty_200", 200, EMPTY_BODY),
    ("structure_200", 200, STRUCT_BODY),
]

RESULTS = {}


def resp(url, content=b"", status=200, encoding=None, history=None):
    r = requests.Response()
    r.status_code = status
    r.url = url
    r._content = content
    if encoding:
        r.encoding = encoding
    r.history = history or []
    return r


def doc(content, url, encoding="utf-8"):
    text = content.decode(encoding, errors="replace") if isinstance(content, bytes) else content
    tree = LH.fromstring(text)
    tree.make_links_absolute(url, resolve_base_href=True)
    return tree


def outcome(parse, movie):
    try:
        parse(movie)
        return {"exc": None, "message": "", "health": "ok"}
    except Exception as e:  # noqa: BLE001 - record whatever Python raises
        return {"exc": type(e).__name__, "message": str(e), "health": classify_exception(e)}


def raising_request_get(status, body):
    def fake(url, cookies=None, timeout=None, delay_raise=False):
        r = resp(url, body, status)
        if not delay_raise:
            if r.status_code == 403 and b">Just a moment...<" in r.content:
                raise EX.SiteBlocked(f"403 Forbidden: 无法通过CloudFlare检测: {url}")
            r.raise_for_status()
        return r
    return fake


def raising_request_post(status, body):
    def fake(url, data, cookies=None, timeout=None, delay_raise=False):
        r = resp(url, body, status)
        if not delay_raise:
            r.raise_for_status()
        return r
    return fake


def rec_jav321():
    mod = importlib.import_module("javsp.web.jav321fix")
    s = {}
    for name, status, body in HTTP_SCENARIOS:
        with patch.object(B, "request_post", side_effect=raising_request_post(status, body)), \
                patch.object(B, "request_get", side_effect=raising_request_get(status, body)):
            s[name] = outcome(mod.parse_data, MovieInfo("IPX-177"))
    RESULTS["jav321fix"] = s


def rec_request_get_delay(modname, avid, url, encoding="utf-8", extra=()):
    mod = importlib.import_module(modname)
    s = {}
    scenarios = list(HTTP_SCENARIOS) + list(extra)
    for name, status, body in scenarios:
        with patch.object(mod, "request_get", return_value=resp(url, body, status, encoding=encoding)):
            s[name] = outcome(mod.parse_data, MovieInfo(avid))
    RESULTS[modname.split(".")[-1]] = s


def rec_get_html(modname, avid):
    mod = importlib.import_module(modname)
    s = {}
    for name, status, body in HTTP_SCENARIOS:
        with patch.object(B, "request_get", side_effect=raising_request_get(status, body)):
            s[name] = outcome(mod.parse_data, MovieInfo(avid))
    RESULTS[modname.split(".")[-1]] = s


def rec_airav():
    mod = importlib.import_module("javsp.web.airavfix")
    url = "https://airav.io/search_result?kw=IPX-177"
    s = {}
    scenarios = HTTP_SCENARIOS + [("login_200", 200, LOGIN_BODY)]
    for name, status, body in scenarios:
        with patch.object(mod.request, "get", return_value=resp(url, body, status)):
            s[name] = outcome(mod.parse_data, MovieInfo("IPX-177"))
    RESULTS["airavfix"] = s


def rec_arzon(modname, avid, search_url):
    mod = importlib.import_module(modname)
    s = {}
    scenarios = HTTP_SCENARIOS + [("no_results_200", 200, b"<html><body><h2>no link</h2></body></html>")]
    for name, status, body in scenarios:
        with patch.object(mod, "get_cookie", return_value={"adc": "1"}), \
                patch.object(mod, "request_get", return_value=resp(search_url, body, status)):
            s[name] = outcome(mod.parse_data, MovieInfo(avid))
    RESULTS[modname.split(".")[-1]] = s


def rec_fc2fan():
    mod = importlib.import_module("javsp.web.fc2fan")
    url = "https://fc2club.top/html/FC2-1879420.html"
    s = {}
    for name, status, body in HTTP_SCENARIOS:
        with patch.object(mod, "use_local_mirror", False), \
                patch.object(mod.requests, "get", return_value=resp(url, body, status)):
            s[name] = outcome(mod.parse_data, MovieInfo("FC2-1879420"))
    RESULTS["fc2fan"] = s


def rec_javmenu():
    mod = importlib.import_module("javsp.web.javmenu")
    url = "https://mrzyx.xyz/IPX-177"
    s = {}
    scenarios = [
        ("http_404", 404, b"<html>nf</html>"), ("http_403", 403, b"<html>fb</html>"),
        ("http_429", 429, b"<html>rl</html>"), ("http_500", 500, b"<html>se</html>"),
        ("challenge_200", 200, CF_BODY), ("empty_200", 200, EMPTY_BODY),
        ("structure_200", 200, STRUCT_BODY), ("login_200", 200, LOGIN_BODY),
    ]
    for name, status, body in scenarios:
        with patch.object(mod.request, "get", side_effect=raising_request_get(status, body)):
            s[name] = outcome(mod.parse_data, MovieInfo("IPX-177"))
    home = resp("https://mrzyx.xyz/", b"<html>home</html>", 200, history=[resp(url, b"", 302)])
    with patch.object(mod.request, "get", return_value=home):
        s["redirect_home"] = outcome(mod.parse_data, MovieInfo("IPX-177"))
    RESULTS["javmenu"] = s


def rec_mgstage():
    mod = importlib.import_module("javsp.web.mgstage")
    url = "https://www.mgstage.com/product/product_detail/IPX-177/"
    s = {}
    scenarios = [
        ("http_403", 403, b"<html>fb</html>"), ("http_404", 404, b"<html>nf</html>"),
        ("http_429", 429, b"<html>rl</html>"), ("http_500", 500, b"<html>se</html>"),
        ("empty_200", 200, EMPTY_BODY), ("structure_200", 200, STRUCT_BODY),
    ]
    for name, status, body in scenarios:
        with patch.object(mod.request, "get", return_value=resp(url, body, status)):
            s[name] = outcome(mod.parse_data, MovieInfo("IPX-177"))
    home = resp("https://www.mgstage.com/", b"<html>home</html>", 200, history=[resp(url, b"", 302)])
    with patch.object(mod.request, "get", return_value=home):
        s["redirect_home"] = outcome(mod.parse_data, MovieInfo("IPX-177"))
    RESULTS["mgstage"] = s


def main():
    rec_jav321()
    rec_airav()
    rec_get_html("javsp.web.avsox", "082713-417")
    rec_get_html("javsp.web.fc2ppvdb", "FC2-4497837")
    rec_get_html("javsp.web.njav", "012023_002")
    rec_request_get_delay("javsp.web.avwiki", "SSIS-698", "https://av-wiki.net/SSIS-698")
    rec_request_get_delay("javsp.web.dl_getchu", "GETCHU-4049233", "https://dl.getchu.com/i/item4049233", encoding="euc-jp")
    rec_request_get_delay("javsp.web.gyutto", "GYUTTO-266923", "http://gyutto.com/i/item266923?select_uaflag=1", encoding="euc-jp")
    rec_arzon("javsp.web.arzon", "SONE-273", "https://www.arzon.jp/itemlist.html?t=&m=all&s=&q=SONE-273")
    rec_arzon("javsp.web.arzon_iv", "SHMO-031", "https://www.arzon.jp/imagelist.html?q=SHMO-031")
    rec_fc2fan()
    rec_javmenu()
    rec_mgstage()
    OUT.write_text(json.dumps(RESULTS, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    for site, scenarios in RESULTS.items():
        for name, o in scenarios.items():
            print(f"{site:12s} {name:16s} exc={o['exc']!s:24s} health={o['health']}")


if __name__ == "__main__":
    main()
