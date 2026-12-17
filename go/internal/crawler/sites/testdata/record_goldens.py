#!/usr/bin/env python3
"""Record Python-vendor golden MovieInfo JSON for the P1 site fixtures.

The Go providers replay the same stored HTML fixtures through httptest and are
compared field-by-field with these goldens.  This script never touches the
network: every vendor crawler is driven against files under this directory by
patching its HTTP entry points.  Fixtures captured from live pages were
trimmed of scripts/styles/ads (parser-relevant DOM preserved); offline fixtures
reproduce the legacy fixture shape for sites whose live pages are blocked,
parked, or defunct (see P0 golden_manifest.json).

Usage:
    PYTHONPATH=vendor/JavSP python go/internal/crawler/sites/testdata/record_goldens.py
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

MovieInfo = importlib.import_module("javsp.datatype").MovieInfo

FIX = HERE
OUT = HERE / "golden"
P0_GOLD = ROOT / "go/internal/provider/testdata/golden"


def doc_from(path: Path, url: str, encoding: str = "utf-8"):
    text = path.read_bytes().decode(encoding, errors="replace")
    tree = LH.fromstring(text)
    tree.make_links_absolute(url, resolve_base_href=True)
    return tree


def response(url: str, content: bytes, status: int = 200, encoding: str | None = None):
    reply = requests.Response()
    reply.status_code = status
    reply.url = url
    reply._content = content
    if encoding:
        reply.encoding = encoding
    return reply


def save(name: str, movie, p0_name: str | None = None):
    payload = str(movie)
    data = json.loads(payload)
    if p0_name:
        p0_path = P0_GOLD / p0_name
        if p0_path.exists():
            try:
                with p0_path.open(encoding="utf-8") as handle:
                    want = json.load(handle)
            except (OSError, ValueError) as exc:
                raise SystemExit(f"{name}: cannot read {p0_name}: {exc}") from exc
            diffs = [(k, data.get(k), want[k]) for k in want if data.get(k) != want[k]]
            if diffs:
                raise SystemExit(f"{name}: differs from {p0_name}: {diffs[:5]}")
    OUT.mkdir(parents=True, exist_ok=True)
    try:
        (OUT / f"{name}.json").write_text(payload + "\n", encoding="utf-8")
    except OSError as exc:
        raise SystemExit(f"{name}: cannot write golden: {exc}") from exc
    print("golden", name, "ok", "p0-match" if p0_name else "")


# --- jav321fix -------------------------------------------------------------
jav321 = importlib.import_module("javsp.web.jav321fix")


def record_jav321fix():
    for case, avid, html_name, p0 in [
        ("DCV-137", "DCV-137", "dcv-137.html", "DCV-137 (jav321).json"),
        ("IPX-177", "IPX-177", "ipx-177.html", "IPX-177 (jav321).json"),
    ]:
        doc = doc_from(FIX / "jav321fix" / html_name, "https://www.jav321.com/search")
        movie = MovieInfo(avid)
        with patch.object(jav321, "post_html", return_value=doc):
            jav321.parse_data(movie)
        save(f"jav321fix_{case}", movie, p0)


# --- airavfix --------------------------------------------------------------
airav = importlib.import_module("javsp.web.airavfix")


def record_airavfix():
    host = "https://airav.io"
    for case, avid, search_name, detail_name, p0 in [
        ("IPX-177", "IPX-177", "ipx-177-search.html", "ipx-177-detail.html", "IPX-177 (airav).json"),
    ]:
        search = response(
            f"{host}/search_result?kw={avid}",
            (FIX / "airavfix" / search_name).read_bytes(),
            encoding="utf-8",
        )
        detail = response(
            f"{host}/video?hid=153388",
            (FIX / "airavfix" / detail_name).read_bytes(),
            encoding="utf-8",
        )
        movie = MovieInfo(avid)
        with patch.object(airav.request, "get", side_effect=[search, detail]):
            airav.parse_data(movie)
        save(f"airavfix_{case}", movie, p0)


# --- avsox -----------------------------------------------------------------
avsox = importlib.import_module("javsp.web.avsox")


def record_avsox():
    base = "https://avsox.click/"
    for case, avid, search_name, detail_name, detail_path in [
        ("082713-417", "082713-417", "082713-417-search.html", "082713-417-detail.html", "/cn/movie/082713-417"),
        ("FC2-238629", "FC2-238629", "fc2-238629-search.html", "fc2-238629-detail.html", "/cn/movie/fc2-238629"),
    ]:
        search_url = f"{base}tw/search/{avid.replace('FC2-', 'FC2-PPV-') if avid.startswith('FC2-') else avid}"
        search_doc = doc_from(FIX / "avsox" / search_name, search_url)
        detail_url = f"{base.rstrip('/')}{detail_path}"
        detail_doc = doc_from(FIX / "avsox" / detail_name, detail_url)
        movie = MovieInfo(avid)
        with patch.object(avsox, "base_url", base), \
                patch.object(avsox, "get_html", side_effect=[search_doc, detail_doc]):
            avsox.parse_data(movie)
        save(f"avsox_{case}", movie, None)


# --- avwiki ----------------------------------------------------------------
avwiki = importlib.import_module("javsp.web.avwiki")


def record_avwiki():
    for case, avid, html_name, p0 in [
        ("300MIUM-1001", "300MIUM-1001", "300mium-1001.html", "300MIUM-1001 (avwiki).json"),
        ("SSIS-698", "SSIS-698", "ssis-698.html", "SSIS-698 (avwiki).json"),
    ]:
        movie = MovieInfo(avid)
        reply = response(f"https://av-wiki.net/{avid}", (FIX / "avwiki" / html_name).read_bytes(), encoding="utf-8")
        with patch.object(avwiki, "request_get", return_value=reply):
            avwiki.parse_data(movie)
        save(f"avwiki_{case}", movie, p0)


# --- dl_getchu -------------------------------------------------------------
dl_getchu = importlib.import_module("javsp.web.dl_getchu")


def record_dl_getchu():
    for case, avid, html_name, p0 in [
        ("GETCHU-4049233", "GETCHU-4049233", "getchu-4049233.html", "GETCHU-4049233 (dl_getchu).json"),
        ("GETCHU-4052694", "GETCHU-4052694", "getchu-4052694.html", "GETCHU-4052694 (dl_getchu).json"),
    ]:
        getchu_id = avid.split("-")[1]
        url = f"https://dl.getchu.com/i/item{getchu_id}"
        reply = response(url, (FIX / "dl_getchu" / html_name).read_bytes(), encoding="euc-jp")
        movie = MovieInfo(avid)
        with patch.object(dl_getchu, "request_get", return_value=reply):
            dl_getchu.parse_data(movie)
        save(f"dl_getchu_{case}", movie, p0)


# --- gyutto ----------------------------------------------------------------
gyutto = importlib.import_module("javsp.web.gyutto")


def record_gyutto():
    url = "http://gyutto.com/i/item266923?select_uaflag=1"
    reply = response(url, (FIX / "gyutto" / "gyutto-266923.html").read_bytes(), encoding="euc-jp")
    movie = MovieInfo("GYUTTO-266923")
    with patch.object(gyutto, "request_get", return_value=reply):
        gyutto.parse_data(movie)
    save("gyutto_GYUTTO-266923", movie, "GYUTTO-266923 (gyutto).json")


# --- arzon / arzon_iv ------------------------------------------------------
arzon = importlib.import_module("javsp.web.arzon")
arzon_iv = importlib.import_module("javsp.web.arzon_iv")


def record_arzon():
    movie = MovieInfo("SONE-273")
    search = response("https://www.arzon.jp/itemlist.html?t=&m=all&s=&q=SONE-273",
                      (FIX / "arzon" / "sone-273-search.html").read_bytes(), encoding="utf-8")
    detail = response("https://www.arzon.jp/item_1782451.html",
                      (FIX / "arzon" / "sone-273-detail.html").read_bytes(), encoding="utf-8")
    with patch.object(arzon, "get_cookie", return_value={"adc": "1"}), \
            patch.object(arzon, "request_get", side_effect=[search, detail]):
        arzon.parse_data(movie)
    save("arzon_SONE-273", movie, None)

    movie = MovieInfo("SHMO-031")
    search = response("https://www.arzon.jp/imagelist.html?q=SHMO-031",
                      (FIX / "arzon_iv" / "shmo-031-search.html").read_bytes(), encoding="utf-8")
    detail = response("https://www.arzon.jp/image_1176276.html",
                      (FIX / "arzon_iv" / "shmo-031-detail.html").read_bytes(), encoding="utf-8")
    with patch.object(arzon_iv, "get_cookie", return_value={"adc": "1"}), \
            patch.object(arzon_iv, "request_get", side_effect=[search, detail]):
        arzon_iv.parse_data(movie)
    save("arzon_iv_SHMO-031", movie, None)


# --- fc2fan ----------------------------------------------------------------
fc2fan = importlib.import_module("javsp.web.fc2fan")


def record_fc2fan():
    url = "https://fc2club.top/html/FC2-1879420.html"
    reply = response(url, (FIX / "fc2fan" / "fc2-1879420.html").read_bytes(), encoding="utf-8")
    movie = MovieInfo("FC2-1879420")
    with patch.object(fc2fan, "use_local_mirror", False), \
            patch.object(fc2fan.requests, "get", return_value=reply):
        fc2fan.parse_data(movie)
    save("fc2fan_FC2-1879420", movie, None)


# --- fc2ppvdb --------------------------------------------------------------
fc2ppvdb = importlib.import_module("javsp.web.fc2ppvdb")


def record_fc2ppvdb():
    url = "https://fc2ppvdb.com/articles/4497837"
    doc = doc_from(FIX / "fc2ppvdb" / "fc2-4497837.html", url)
    movie = MovieInfo("FC2-4497837")
    with patch.object(fc2ppvdb, "get_html", return_value=doc):
        fc2ppvdb.parse_data(movie)
    save("fc2ppvdb_FC2-4497837", movie, None)


# --- javmenu ---------------------------------------------------------------
javmenu = importlib.import_module("javsp.web.javmenu")


def record_javmenu():
    for case, html_name, p0 in [
        ("FC2-718323", "fc2-718323.html", "FC2-718323 (javmenu).json"),
        ("IPX-177", "ipx-177.html", "IPX-177 (javmenu).json"),
        ("FC2-1899973", "fc2-1899973.html", "FC2-1899973 (javmenu).json"),
        ("FC2-2764073", "fc2-2764073.html", "FC2-2764073 (javmenu).json"),
    ]:
        url = f"https://mrzyx.xyz/{case}"
        reply = response(url, (FIX / "javmenu" / html_name).read_bytes(), encoding="utf-8")
        movie = MovieInfo(case)
        with patch.object(javmenu.request, "get", return_value=reply):
            javmenu.parse_data(movie)
        save(f"javmenu_{case}", movie, p0)


# --- njav ------------------------------------------------------------------
njav = importlib.import_module("javsp.web.njav")


def record_njav():
    search_url = "https://njav.tv/ja/search?keyword=012023_002"
    detail_url = "https://njav.tv/ja/v/012023-002"
    search_doc = doc_from(FIX / "njav" / "012023_002-search.html", search_url)
    detail_doc = doc_from(FIX / "njav" / "012023_002-detail.html", detail_url)
    movie = MovieInfo("012023_002")
    with patch.object(njav, "get_html", side_effect=[search_doc, detail_doc]):
        njav.parse_data(movie)
    save("njav_012023_002", movie, None)


# --- mgstage ---------------------------------------------------------------
mgstage = importlib.import_module("javsp.web.mgstage")


def record_mgstage():
    sample_responses = {
        "ABP-647": "https://sample.mgstage.com/sample/prestige/abp/647/ABP-647.ism/request?uid=XXX&pid=XXX",
        "SIRO-4718": "https://sample.mgstage.com/sample/shirouto/siro/4718/siro-4718_20211118T152801.ism/request?uid=XXX&pid=XXX",
    }
    for case, html_name in [("ABP-647", "abp-647.html"), ("SIRO-4718", "siro-4718.html")]:
        detail_url = f"https://www.mgstage.com/product/product_detail/{case}/"
        detail_reply = response(detail_url, (FIX / "mgstage" / html_name).read_bytes(), encoding="utf-8")

        def fake_get(url, delay_raise=False, _case=case, _detail=detail_reply):
            if "sampleRespons.php" in url:
                return response(url, json.dumps({"url": sample_responses[_case]}).encode("utf-8"), encoding="utf-8")
            return _detail

        movie = MovieInfo(case)
        with patch.object(mgstage.request, "get", side_effect=fake_get):
            mgstage.parse_data(movie)
        save(f"mgstage_{case}", movie, None)


if __name__ == "__main__":
    for record in (
        record_jav321fix, record_airavfix, record_avsox, record_avwiki,
        record_dl_getchu, record_gyutto, record_arzon, record_fc2fan,
        record_fc2ppvdb, record_javmenu, record_njav, record_mgstage,
    ):
        record()
