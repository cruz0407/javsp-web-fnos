# pyright: reportMissingImports=false
#!/usr/bin/env python3
"""Record P2 site golden JSON files from the current vendor Python crawlers.

This script replays the committed local HTML/JSON fixtures through
vendor/JavSP/javsp/web/{prestige,fanza,fc2}.py with requests patched to return
fixture bodies. It needs no external network; Go CI only consumes the committed
golden files. Run from the repository root:

    python go/internal/crawler/sites/testdata/record_python_goldens.py
"""
from __future__ import annotations

import json
import sys
from pathlib import Path
from types import SimpleNamespace
from urllib.parse import urlencode

import requests

ROOT = Path(__file__).resolve().parents[5]
VENDOR = ROOT / "vendor" / "JavSP"
sys.path.insert(0, str(VENDOR))
TESTDATA = Path(__file__).resolve().parent

from javsp.datatype import MovieInfo  # noqa: E402


def fixture(relative: str) -> str:
    return (TESTDATA / relative).read_text(encoding="utf-8")


def response(url: str, body: str = "", status: int = 200, content_type: str = "text/html; charset=utf-8") -> requests.Response:
    reply = requests.Response()
    reply.status_code = status
    reply.url = url
    reply.encoding = "utf-8"
    reply._content = body.encode("utf-8")
    reply.headers["Content-Type"] = content_type
    return reply


def write_golden(relative: str, movie: MovieInfo) -> None:
    path = TESTDATA / relative
    path.parent.mkdir(parents=True, exist_ok=True)
    # Re-serialize through json.loads to guarantee valid UTF-8 JSON.
    payload = json.dumps(json.loads(str(movie)), ensure_ascii=False, indent=2) + "\n"
    path.write_text(payload, encoding="utf-8")
    print(f"recorded {relative}")


def record_prestige() -> None:
    import javsp.web.prestige as prestige

    url = "https://www.prestige-av.com/goods/goods_detail.php?sku=ABP-647"
    html = fixture("prestige/detail.html")

    def fake_request_get(target, cookies=None, timeout=None, delay_raise=False):
        assert target == url, target
        assert cookies == {"__age_auth__": "true"}, cookies
        assert delay_raise is True
        return response(target, html)

    original = prestige.request_get
    prestige.request_get = fake_request_get
    try:
        movie = MovieInfo("ABP-647")
        prestige.parse_data(movie)
        write_golden("prestige/ABP-647.json", movie)
    finally:
        prestige.request_get = original


def record_fanza_catalog() -> None:
    import javsp.web.fanza as fanza

    cid = "abc00123"
    catalog_text = fixture("fanza/catalog.json")
    expected_payload = json.dumps({"query": fanza._CATALOG_QUERY, "variables": {"id": cid}})

    def fake_get(target, delay_raise=False):
        assert target == f"{fanza.base_url}/digital/videoa/-/detail/=/cid={cid}/", target
        assert delay_raise is True
        return response(f"https://video.dmm.co.jp/av/content/?id={cid}", "", 200)

    def fake_post(target, data, delay_raise=False):
        assert target == fanza._CATALOG_URL, target
        assert data == expected_payload, (data, expected_payload)
        assert delay_raise is True
        return response(target, catalog_text, 200, "application/json; charset=utf-8")

    original_get = fanza.request.get
    original_post = fanza.api_request.post
    fanza.request.get = fake_get
    fanza.api_request.post = fake_post
    try:
        movie = MovieInfo(cid=cid)
        fanza.parse_data(movie)
        write_golden(f"fanza/{cid}.json", movie)
    finally:
        fanza.request.get = original_get
        fanza.api_request.post = original_post


def record_fanza_legacy_videoa() -> None:
    import javsp.web.fanza as fanza

    cid = "legacyv001"
    url = f"{fanza.base_url}/digital/videoa/-/detail/=/cid={cid}/"
    html = fixture("fanza/legacy_videoa.html")
    original_get = fanza.request.get
    original_cfg = fanza.Cfg
    fanza.Cfg = lambda: SimpleNamespace(crawler=SimpleNamespace(hardworking=False))

    def fake_get(target, delay_raise=False):
        assert target == url, target
        assert delay_raise is True
        return response(target, html)

    fanza.request.get = fake_get
    try:
        movie = MovieInfo(cid=cid)
        fanza.parse_data(movie)
        write_golden(f"fanza/{cid}.json", movie)
    finally:
        fanza.request.get = original_get
        fanza.Cfg = original_cfg


def record_fanza_legacy_videoa_hardworking() -> None:
    import javsp.web.fanza as fanza

    cid = "legacyv001"
    url = f"{fanza.base_url}/digital/videoa/-/detail/=/cid={cid}/"
    player_url = f"{fanza.base_url}/service/digitalapi/-/html5_player/=/cid={cid}"
    html = fixture("fanza/legacy_videoa.html")
    player_html = fixture("fanza/player.html")
    calls = []
    original_get = fanza.request.get
    original_cfg = fanza.Cfg
    fanza.Cfg = lambda: SimpleNamespace(crawler=SimpleNamespace(hardworking=True))

    def fake_get(target, delay_raise=False):
        calls.append(target)
        if target == url:
            assert delay_raise is True
            return response(target, html)
        if target == player_url:
            return response(target, player_html)
        raise AssertionError(f"unexpected fanza player URL: {target}")

    fanza.request.get = fake_get
    try:
        movie = MovieInfo(cid=cid)
        fanza.parse_data(movie)
        write_golden(f"fanza/{cid}-hardworking.json", movie)
        print("  fanza hardworking request order:")
        for call in calls:
            print("   ", call)
    finally:
        fanza.request.get = original_get
        fanza.Cfg = original_cfg


def record_fanza_legacy_anime() -> None:
    import javsp.web.fanza as fanza

    cid = "legacyd002"
    default_url = f"{fanza.base_url}/digital/videoa/-/detail/=/cid={cid}/"
    search_prefix = f"{fanza.base_url}/search/?"
    expected_query = urlencode({
        "redirect": 1, "enc": "UTF-8", "category": "",
        "searchstr": cid, "commit.x": 0, "commit.y": 0,
    })
    videoa_candidate = f"{fanza.base_url}/digital/videoa/-/detail/=/cid={cid}/"
    doujin_candidate = f"{fanza.base_url}/digital/doujin/-/detail/=/cid={cid}/"
    search_html = fixture("fanza/legacy_search.html")
    anime_html = fixture("fanza/legacy_anime.html")
    calls = []
    original_get = fanza.request.get
    original_cfg = fanza.Cfg
    fanza.Cfg = lambda: SimpleNamespace(crawler=SimpleNamespace(hardworking=False))

    def fake_get(target, delay_raise=False):
        calls.append(target)
        if target in (default_url, videoa_candidate):
            return response(target, "", 404)
        if target.startswith(search_prefix):
            assert target == f"{fanza.base_url}/search/?{expected_query}", target
            return response(target, search_html)
        if target == doujin_candidate:
            return response(target, anime_html)
        raise AssertionError(f"unexpected fanza legacy URL: {target}")

    fanza.request.get = fake_get
    try:
        movie = MovieInfo(cid=cid)
        fanza.parse_data(movie)
        write_golden(f"fanza/{cid}.json", movie)
        print("  fanza legacy request order:")
        for call in calls:
            print("   ", call)
    finally:
        fanza.request.get = original_get
        fanza.Cfg = original_cfg


def record_fc2_stars() -> None:
    import javsp.web.fc2 as fc2

    url = "https://adult.contents.fc2.com/article/718323/"
    html = fixture("fc2/article.html")
    original_get = fc2.request_get
    original_cfg = fc2.Cfg
    fc2.Cfg = lambda: SimpleNamespace(crawler=SimpleNamespace(hardworking=False))

    def fake_request_get(target, cookies=None, timeout=None, delay_raise=False):
        assert target == url, target
        assert delay_raise is True
        return response(target, html)

    fc2.request_get = fake_request_get
    try:
        movie = MovieInfo("FC2-718323")
        fc2.parse_data(movie)
        write_golden("fc2/FC2-718323.json", movie)
    finally:
        fc2.request_get = original_get
        fc2.Cfg = original_cfg


def record_fc2_hardworking() -> None:
    import javsp.web.fc2 as fc2
    import lxml.html

    url = "https://adult.contents.fc2.com/article/718323/"
    review_url = "https://adult.contents.fc2.com/article/718323/review"
    sample_url = "https://adult.contents.fc2.com/api/v2/videos/718323/sample?key=samplekey123"
    article_html = fixture("fc2/article.html")
    review_html = fixture("fc2/review.html")
    sample_json = fixture("fc2/sample.json")
    calls = []
    original_get = fc2.request_get
    original_get_html = fc2.get_html
    original_cfg = fc2.Cfg
    fc2.Cfg = lambda: SimpleNamespace(crawler=SimpleNamespace(hardworking=True))

    def fake_request_get(target, cookies=None, timeout=None, delay_raise=False):
        calls.append(target)
        if target == url:
            assert delay_raise is True
            return response(target, article_html)
        if target == sample_url:
            return response(target, sample_json, 200, "application/json; charset=utf-8")
        raise AssertionError(f"unexpected fc2 URL: {target}")

    def fake_get_html(target):
        calls.append(target)
        assert target == review_url, target
        return lxml.html.fromstring(review_html)

    fc2.request_get = fake_request_get
    fc2.get_html = fake_get_html
    try:
        movie = MovieInfo("FC2-718323")
        fc2.parse_data(movie)
        write_golden("fc2/FC2-718323-hardworking.json", movie)
        print("  fc2 hardworking request order:")
        for call in calls:
            print("   ", call)
    finally:
        fc2.request_get = original_get
        fc2.get_html = original_get_html
        fc2.Cfg = original_cfg


def main() -> None:
    record_prestige()
    record_fanza_catalog()
    record_fanza_legacy_videoa()
    record_fanza_legacy_videoa_hardworking()
    record_fanza_legacy_anime()
    record_fc2_stars()
    record_fc2_hardworking()


if __name__ == "__main__":
    main()
