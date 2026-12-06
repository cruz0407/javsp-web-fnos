"""Fetch Japanese DMM/FANZA copy for a film number.

Only the title and plot are requested. Failures carry short, user-facing
messages; upstream bodies and configured credentials are never returned.
"""
from __future__ import annotations

import html
import re
from urllib.parse import quote

import requests

from .discovery import normalize_code

GRAPHQL_URL = "https://api.video.dmm.co.jp/graphql"
CONTENT_URL = "https://video.dmm.co.jp/av/content/?id={cid}"
HEADERS = {"Content-Type": "application/json", "Accept": "application/json",
           "User-Agent": "JavSP-Web/1.0 (DMM copy preview)"}

DETAIL_QUERY = (
    "query JavSPWebCopy($id: ID!) { ppvContent(id: $id) {"
    " id title description makerContentId } }"
)
SEARCH_QUERY = (
    "query JavSPWebCopySearch($limit: Int!, $sort: ContentSearchPPVSort!, $queryWord: String)"
    " { legacySearchPPV(limit: $limit, sort: $sort, queryWord: $queryWord)"
    " { result { contents { id } } } }"
)
SEARCH_LIMIT = 30
DETAIL_ATTEMPTS = 3

INVALID_CODE = "番号格式无法识别，请先补充正确的番号。"
NOT_FOUND = "DMM/FANZA 未找到这个番号，请核对番号后重试。"
BLOCKED = "DMM/FANZA 暂时拒绝访问，请稍后重试。"
UNAVAILABLE = "DMM/FANZA 服务暂时不可用，请稍后重试。"
TIMEOUT = "DMM/FANZA 请求超时，请检查网络或代理后重试。"
NETWORK = "无法连接 DMM/FANZA，请检查网络或代理后重试。"
PARSE = "DMM/FANZA 返回的数据无法解析，请稍后重试。"
MISSING_TITLE = "DMM/FANZA 返回的详情缺少标题，未生成预览。"
NO_CODE = "影片缺少番号，无法抓取 DMM/FANZA 文案。"
FETCH_FAILED = "DMM/FANZA 文案抓取失败，已保留原有资料。"
TRANSLATION_FAILED = "文案翻译失败，已保留日文原文。"

_CODE = re.compile(r"^(\d{1,4})?([A-Z][A-Z0-9]{1,19})-(\d{1,8}|S\d{2,3}|\d{2,5}Z)$", re.ASCII)
_DURATION = re.compile(r"^P(?:T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+(?:\.\d+)?)S)?)$", re.I)


class CopyError(ValueError):
    """A safe message the browser may show without upstream details."""


def _parts(code: str):
    matched = _CODE.fullmatch(code)
    if not matched:
        return None
    digits, letters, number = matched.groups()
    serial = re.fullmatch(r"(\d+)([A-Z]*)", number, re.ASCII)
    if not serial:
        return None
    return digits or "", letters, serial.group(1), serial.group(2)


def _guessed_cid(code: str) -> str:
    parts = _parts(code)
    if not parts:
        return ""
    digits, letters, number, suffix = parts
    return f"{digits}{letters.lower()}{int(number):05d}{suffix.lower()}"


def _same_code(left: str, right: str) -> bool:
    first, second = _parts(left), _parts(right)
    if not first or not second:
        return normalize_code(left) == normalize_code(right)
    return (first[0] == second[0] and first[1] == second[1]
            and int(first[2]) == int(second[2]) and first[3] == second[3])


def _cid_matches(code: str, cid) -> bool:
    parts = _parts(code)
    text = str(cid or "").lower()
    if not parts or not text:
        return False
    digits, letters, number, suffix = parts
    if digits:
        if not text.startswith(digits):
            return False
        text = text[len(digits):]
    elif not text.startswith(letters.lower()):
        # Maker prefixes are carried only by the catalogue id (h_1721fkos..., 48midv...).
        text = re.sub(r"^(?:h_\d+|\d+)", "", text)
    if not text.startswith(letters.lower()):
        return False
    serial = re.fullmatch(r"(\d+)([a-z]*)", text[len(letters):])
    if not serial:
        return False
    return int(serial.group(1)) == int(number) and serial.group(2) == suffix.lower()


def _identity_matches(code: str, item: dict) -> bool:
    maker = normalize_code(item.get("makerContentId") or "")
    if maker:
        return _same_code(maker, code)
    cid = str(item.get("id") or "").lower()
    if cid == _guessed_cid(code):
        return True
    return _cid_matches(code, cid)


def _clean_text(value) -> str:
    if not isinstance(value, str):
        return ""
    text = re.sub(r"<br\s*/?>", "\n", value, flags=re.I)
    return html.unescape(text).strip()


def _network(preset_id: str) -> dict:
    try:
        from .tasks import _preset_config_data

        config, _ = _preset_config_data(preset_id or "default")
    except Exception:
        try:
            from .config_validation import load_base_config

            config = load_base_config()
        except Exception:
            config = {}
    network = config.get("network") if isinstance(config, dict) else None
    return network if isinstance(network, dict) else {}


def _timeout(network: dict) -> float:
    value = network.get("timeout")
    if isinstance(value, (int, float)):
        seconds = float(value)
    elif isinstance(value, str):
        matched = _DURATION.fullmatch(value.strip())
        if not matched:
            return 15.0
        hours, minutes, seconds_value = matched.groups()
        seconds = int(hours or 0) * 3600 + int(minutes or 0) * 60 + float(seconds_value or 0)
    else:
        return 15.0
    return max(4.0, min(30.0, seconds))


def _proxies(network: dict) -> dict[str, str] | None:
    server = str(network.get("proxy_server") or "").strip()
    return {"http": server, "https": server} if server else None


def _graphql(query: str, variables: dict, network: dict) -> dict:
    try:
        response = requests.post(GRAPHQL_URL, json={"query": query, "variables": variables},
                                 headers=HEADERS, proxies=_proxies(network),
                                 timeout=_timeout(network))
    except requests.Timeout as exc:
        raise CopyError(TIMEOUT) from exc
    except requests.RequestException as exc:
        raise CopyError(NETWORK) from exc
    if response.status_code in (401, 403, 429):
        raise CopyError(BLOCKED)
    if response.status_code >= 500:
        raise CopyError(UNAVAILABLE)
    if response.status_code != 200:
        raise CopyError(PARSE)
    try:
        payload = response.json()
    except ValueError as exc:
        raise CopyError(PARSE) from exc
    data = payload.get("data") if isinstance(payload, dict) else None
    if not isinstance(data, dict):
        raise CopyError(PARSE)
    return data


def _content(cid: str, network: dict) -> dict | None:
    item = _graphql(DETAIL_QUERY, {"id": cid}, network).get("ppvContent")
    return item if isinstance(item, dict) and item.get("id") else None


def _search_cids(code: str, network: dict) -> list[str]:
    parts = _parts(code)
    if not parts:
        return []
    _, letters, number, suffix = parts
    data = _graphql(SEARCH_QUERY, {
        "limit": SEARCH_LIMIT, "sort": "RELEASE_DATE",
        "queryWord": f"{letters} {number}{suffix}",
    }, network)
    result = (data.get("legacySearchPPV") or {}).get("result") if isinstance(data, dict) else None
    contents = result.get("contents") if isinstance(result, dict) else None
    if not isinstance(contents, list):
        return []
    return [str(row["id"]) for row in contents
            if isinstance(row, dict) and row.get("id") and _cid_matches(code, row.get("id"))]


def _copy_of(code: str, item: dict) -> dict:
    title = _clean_text(item.get("title"))
    if not title:
        raise CopyError(MISSING_TITLE)
    plot = _clean_text(item.get("description"))
    cid = str(item.get("id") or "")
    return {
        "code": code,
        "source": "dmm",
        "source_url": CONTENT_URL.format(cid=quote(cid, safe="")),
        "original": {"title": title, "plot": plot},
    }


def fetch_copy(code: str, preset_id: str = "default", network: dict | None = None) -> dict:
    """Look up DMM's official Japanese title and plot for one film number."""
    normalized = normalize_code(code)
    if not normalized:
        raise CopyError(INVALID_CODE)
    if network is None:
        network = _network(preset_id)
    tried: set[str] = set()
    guessed = _guessed_cid(normalized)
    if guessed:
        tried.add(guessed)
        item = _content(guessed, network)
        if item is not None and _identity_matches(normalized, item):
            return _copy_of(normalized, item)
    for cid in _search_cids(normalized, network)[:DETAIL_ATTEMPTS]:
        if cid in tried:
            continue
        tried.add(cid)
        item = _content(cid, network)
        if item is not None and _identity_matches(normalized, item):
            return _copy_of(normalized, item)
    raise CopyError(NOT_FOUND)


def _failed_result(error: str) -> dict:
    return {"status": "failed", "source": "", "source_url": "", "title": "", "plot": "",
            "translated": False, "error": error}


def _apply_original(info, original: dict) -> dict[str, bool]:
    """Replace only fields DMM supplied, retaining Japanese as the new source text."""
    applied: dict[str, bool] = {}
    title = str(original.get("title") or "").strip()
    plot = str(original.get("plot") or "").strip()
    if title:
        info.title = title
        applied["title"] = True
        # The fetched Japanese title replaces any crawler-provided original text.
        if hasattr(info, "ori_title"):
            info.ori_title = None
        for attr in ("title_break", "ori_title_break"):
            if hasattr(info, attr):
                delattr(info, attr)
    if plot:
        info.plot = plot
        applied["plot"] = True
        if hasattr(info, "ori_plot"):
            delattr(info, "ori_plot")
    return applied


def apply_to_info(info, code: str, network: dict | None = None, translate: bool = False, engines=None) -> dict:
    """Apply DMM/FANZA copy during a scrape without failing the movie on errors.

    Returns a compact, credential-free result for task progress and logs.
    """
    if not str(code or "").strip():
        return _failed_result(NO_CODE)
    try:
        fetched = fetch_copy(code, network=network)
    except CopyError as exc:
        return _failed_result(str(exc))
    except Exception:
        return _failed_result(FETCH_FAILED)
    original = fetched.get("original") if isinstance(fetched, dict) else None
    if not isinstance(original, dict):
        return _failed_result(PARSE)
    applied = _apply_original(info, original)
    result = {
        "status": "success",
        "source": str(fetched.get("source") or "dmm"),
        "source_url": str(fetched.get("source_url") or ""),
        "title": str(original.get("title") or "").strip(),
        "plot": str(original.get("plot") or "").strip(),
        "translated": False,
        "error": "",
    }
    if not translate:
        return result
    if not applied:
        return {**result, "status": "skipped", "error": "没有可翻译的日文文案。"}
    from . import copy_translate

    fields = {name: original.get(name) for name in applied if isinstance(original.get(name), str) and original.get(name).strip()}
    chain = engines if engines is not None else copy_translate.DEFAULT_ENGINES
    try:
        translated, error, used = copy_translate.translate_values_with_engines(
            code, getattr(info, 'actress', None) or [], fields, chain)
    except Exception:
        return {**result, "status": "translation_failed", "error": TRANSLATION_FAILED}
    if not translated:
        return {**result, "status": "translation_failed", "error": error or TRANSLATION_FAILED}
    for name, value in translated.items():
        if name == 'title':
            if getattr(info, 'ori_title', None) is None:
                info.ori_title = str(original.get('title') or '')
            info.title = value
        elif name == 'plot':
            if not hasattr(info, 'ori_plot'):
                info.ori_plot = str(original.get('plot') or '')
            info.plot = value
    return {**result, "status": "translated", "translated": True, "error": error, "translation_engine": used}
