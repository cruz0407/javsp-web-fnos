"""Fetch the Japanese plot for a film number.

DMM/FANZA is the primary source. When the catalog has no matching item or the
item has no description, the same code is checked against jav321's Japanese
description. Only the plot is requested; the title stays owned by normal
scraping. Failures carry short, user-facing messages; upstream bodies and
credentials are never returned.
"""
from __future__ import annotations

import contextlib
import html
import re
import threading
from urllib.parse import quote

import requests
import yaml

from .config_merge import merge_config as _merge
from .discovery import normalize_code

GRAPHQL_URL = "https://api.video.dmm.co.jp/graphql"
CONTENT_URL = "https://video.dmm.co.jp/av/content/?id={cid}"
HEADERS = {"Content-Type": "application/json", "Accept": "application/json",
           "User-Agent": "JavSP-Web/1.0 (DMM copy preview)"}
JAV321_SEARCH_URL = "https://www.jav321.com/search"
JAV321_HEADERS = {"User-Agent": "JavSP-Web/1.0 (jav321 plot fallback)",
                  "Accept-Language": "ja,en;q=0.8"}
# jav321 keeps the description in a later col-md-12 row, after the video player.
# The player script also sits in a col-md-12 row, so exclude ad/player scripts and
# read nested text rather than direct text only.
JAV321_PLOT = (
    "((//div[contains(concat(' ', normalize-space(@class), ' '), ' panel-body ')])[1]"
    "//div[contains(concat(' ', normalize-space(@class), ' '), ' col-md-12 ')]"
    "[not(contains(string(.), 'adsbyjuicy'))][not(descendant::script)][not(descendant::video)]"
    "[normalize-space(.)!=''])[last()]"
)

DETAIL_QUERY = (
    "query JavSPWebCopy($id: ID!) { ppvContent(id: $id) {"
    " id description makerContentId } }"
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
MISSING_PLOT = "DMM/FANZA 返回的详情缺少简介，未生成预览。"
NO_CODE = "影片缺少番号，无法抓取 DMM/FANZA 简介。"
FETCH_FAILED = "文案简介抓取失败，已保留原有资料。"
TRANSLATION_FAILED = "简介翻译失败，已保留日文原文。"
NO_SOURCE = "预设未选择任何文案爬虫，未抓取简介。"
EMPTY_PLOT = "未返回简介"
WRONG_CODE = "返回的番号与目标不一致"
JAV321_NOT_FOUND = "Jav321 未收录这个番号。"
JAV321_NO_PLOT = "Jav321 的同片详情没有简介。"
JAV321_WRONG_CODE = "Jav321 返回的番号与目标不一致。"
JAV321_TIMEOUT = "Jav321 请求超时，请检查网络或代理后重试。"
JAV321_BLOCKED = "Jav321 暂时拒绝访问或要求人工验证，请稍后重试。"
JAV321_UNAVAILABLE = "Jav321 服务暂时不可用，请稍后重试。"
JAV321_PARSE = "Jav321 返回的页面无法解析，请稍后重试。"
JAV321_NETWORK = "无法连接 Jav321，请检查网络或代理后重试。"

_CODE = re.compile(r"^(\d{1,4})?([A-Z][A-Z0-9]{1,19})-(\d{1,8}|S\d{2,3}|\d{2,5}Z)$", re.ASCII)
_DURATION = re.compile(r"^P(?:T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+(?:\.\d+)?)S)?)$", re.I)


class CopyError(ValueError):
    """A safe message the browser may show without upstream details."""

    def __init__(self, message: str, attempts: list[dict] | None = None,
                 status: str = "failed", reason: str = "") -> None:
        super().__init__(message)
        self.attempts = list(attempts or [])
        self.status = status
        self.reason = reason or message


class CopyResult(dict):
    """A normal result dict that also carries the source attempt log."""

    def __init__(self, *args, attempts: list[dict] | None = None, **kwargs) -> None:
        super().__init__(*args, **kwargs)
        self.attempts = list(attempts or [])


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


def _exception_status(exc: BaseException) -> str:
    if isinstance(exc, requests.Timeout):
        return "timeout"
    if isinstance(exc, requests.RequestException):
        return "network_error"
    name = type(exc).__name__
    if name in {"TimeoutError", "ReadTimeout", "ConnectTimeout"}:
        return "timeout"
    if name in {"SiteBlocked", "SitePermissionError", "CredentialError", "BrowserChallengeError"}:
        return "blocked" if name != "CredentialError" else "manual_verification"
    if name == "MovieNotFoundError":
        return "not_found"
    if name == "WrongCodeError":
        return "wrong_code"
    if name == "WebsiteError":
        return "parse_error"
    return "failed"


def _same_code(left: str, right: str) -> bool:
    first, second = _parts(left), _parts(right)
    if not first or not second:
        return normalize_code(left) == normalize_code(right)
    return (first[0] == second[0] and first[1] == second[1]
            and int(first[2]) == int(second[2]) and first[3] == second[3])


def _same_film(left: str, right: str) -> bool:
    """Same series+episode even when one side omits a numeric maker prefix.

    ``300MIUM-1457`` and jav321's ``MIUM-1457`` are the same film, while
    ``300MIUM-1437`` must not match ``300MIUM-1436``.
    """
    left = normalize_code(left) or str(left or "").strip().upper()
    right = normalize_code(right) or str(right or "").strip().upper()
    if _same_code(left, right):
        return True
    first, second = _parts(left), _parts(right)
    if not first or not second:
        return normalize_code(left) == normalize_code(right)
    return (not first[0] or not second[0]) and (
        first[1] == second[1] and int(first[2]) == int(second[2]) and first[3] == second[3])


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


def _copy_config(preset_id: str) -> dict:
    try:
        from .tasks import _preset_config_data

        config, _ = _preset_config_data(preset_id or "default")
    except Exception:
        try:
            from .config_validation import load_base_config

            config = load_base_config()
        except Exception:
            config = {}
    return config if isinstance(config, dict) else {}


def _network(preset_id: str) -> dict:
    network = _copy_config(preset_id).get("network")
    return network if isinstance(network, dict) else {}


_crawler_import_lock = threading.Lock()


@contextlib.contextmanager
def _scoped_crawler_config(config: dict | None):
    """Run one crawler with the preset's own network/crawler configuration.

    The bundled core reads ``Cfg()`` from module globals.  Copy-only tasks run
    inside the web server, so bind that name to the preset for this task's
    thread only; the process-wide singleton is never swapped and no lock is
    held while the source runs, so a second copy task keeps working while the
    first waits for manual verification.
    """
    if not isinstance(config, dict) or not config:
        yield
        return
    from confz import EnvSource, FileSource
    from confz.config_source import FileFormat
    from javsp.config import scoped_config

    from .config_validation import load_base_config

    merged = _merge(load_base_config(), config)
    payload = yaml.safe_dump(merged, allow_unicode=True, sort_keys=False).encode("utf-8")
    sources = [
        FileSource(file=payload, format=FileFormat.YAML),
        EnvSource(prefix="JAVSP_", allow_all=True),
    ]
    with scoped_config(sources):
        yield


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
    plot = _clean_text(item.get("description"))
    if not plot:
        raise CopyError(MISSING_PLOT)
    cid = str(item.get("id") or "")
    return {
        "code": code,
        "source": "dmm",
        "source_url": CONTENT_URL.format(cid=quote(cid, safe="")),
        "original": {"plot": plot},
    }


def _dmm_copy(normalized: str, network: dict) -> dict:
    tried: set[str] = set()
    matched_without_plot = False
    guessed = _guessed_cid(normalized)
    # Some catalogue ids carry a leading digit (SMRA-006 -> 2smra00006) that is
    # not part of the printed code.  Content identity is still verified below.
    candidates = [cid for cid in (guessed, f"2{guessed}" if guessed else "") if cid]
    for cid in candidates:
        if cid in tried:
            continue
        tried.add(cid)
        item = _content(cid, network)
        if item is None or not _identity_matches(normalized, item):
            continue
        try:
            return _copy_of(normalized, item)
        except CopyError as exc:
            if str(exc) != MISSING_PLOT:
                raise
            matched_without_plot = True
    for cid in _search_cids(normalized, network)[:DETAIL_ATTEMPTS]:
        if cid in tried:
            continue
        tried.add(cid)
        item = _content(cid, network)
        if item is None or not _identity_matches(normalized, item):
            continue
        try:
            return _copy_of(normalized, item)
        except CopyError as exc:
            if str(exc) != MISSING_PLOT:
                raise
            matched_without_plot = True
    raise CopyError(MISSING_PLOT if matched_without_plot else NOT_FOUND)


def _jav321_plot(code: str, network: dict) -> dict | None:
    """Return jav321's description, classifying every failure separately.

    Timeout, HTTP status, challenge/login, parse errors, not-found, a different
    film and a matching film without a plot are distinct statuses.  They are
    raised as ``CopyError`` so the chain records them, then continues with the
    next source without hiding the earlier attempts.
    """
    try:
        response = requests.post(
            JAV321_SEARCH_URL, data={"sn": code}, headers=JAV321_HEADERS,
            proxies=_proxies(network), timeout=_timeout(network), allow_redirects=True,
        )
    except requests.Timeout as exc:
        raise CopyError(JAV321_TIMEOUT, status="timeout") from exc
    except requests.RequestException as exc:
        raise CopyError(JAV321_NETWORK, status="network_error") from exc
    status = int(getattr(response, "status_code", 0) or 0)
    if status in (404, 410):
        raise CopyError(JAV321_NOT_FOUND, status="not_found")
    if status in (401, 403, 429):
        raise CopyError(JAV321_BLOCKED, status="blocked")
    if status >= 500:
        raise CopyError(JAV321_UNAVAILABLE, status="unavailable")
    if status != 200:
        raise CopyError(JAV321_PARSE, status="http_error", reason=f"HTTP {status}")
    try:
        from lxml import html as lxml_html

        document = lxml_html.fromstring(response.content)
    except Exception as exc:
        raise CopyError(JAV321_PARSE, status="parse_error") from exc
    try:
        number = document.xpath(
            "string((//b[normalize-space(.)='品番']/following-sibling::text())[1])"
        ).strip().lstrip(':：').strip()
        if not number:
            raise CopyError(JAV321_PARSE, status="parse_error", reason="未找到详情品番，可能是错误页")
        if not _same_film(number, code):
            raise CopyError(JAV321_WRONG_CODE, status="wrong_code")
        nodes = document.xpath(JAV321_PLOT)
        plot = _clean_text(' '.join(' '.join(nodes[0].itertext()).split())) if nodes else ''
        if not plot:
            raise CopyError(JAV321_NO_PLOT, status="empty_plot")
    except CopyError:
        raise
    except Exception as exc:
        raise CopyError(JAV321_PARSE, status="parse_error") from exc
    return {
        "code": code,
        "source": "jav321",
        "source_url": str(response.url or ""),
        "original": {"plot": plot},
    }


def _dmm_status(message: str) -> str:
    if message == MISSING_PLOT:
        return "missing_plot"
    if message == NOT_FOUND:
        return "not_found"
    if message == TIMEOUT:
        return "timeout"
    if message == BLOCKED:
        return "blocked"
    if message == UNAVAILABLE:
        return "unavailable"
    if message == PARSE:
        return "parse_error"
    if message == NETWORK:
        return "network_error"
    return "failed"


def _source_error_status(name: str, exc: CopyError) -> str:
    if name == "dmm":
        return _dmm_status(str(exc))
    return str(getattr(exc, "status", "") or "failed")


def _crawler_copy(name: str, code: str, network: dict, config: dict | None,
                  manual: dict | None = None) -> dict:
    """Run one registered crawler's own parser and keep only a matching plot.

    ``manual`` is this copy task's registered browser capability.  It is scoped
    to the call through ``use_manual_browser`` so concurrent copy tasks never
    share ``os.environ`` tokens or each other's desktop.
    """
    from .crawler_resolution import (CrawlerUnavailable, decisions_from_settings,
                                     load_effective_crawler)
    from .crawler_sources import RETIRED_CRAWLERS, built_in_paths, custom_paths
    from .storage import CUSTOM_CRAWLERS_DIR, VENDOR_DIR, get_disabled_built_in_crawlers

    replacement = RETIRED_CRAWLERS.get(name)
    if replacement:
        name = replacement
    custom = custom_paths(CUSTOM_CRAWLERS_DIR)
    built_in = built_in_paths(VENDOR_DIR / "javsp" / "web")
    if name not in custom and name not in built_in:
        raise CopyError(f"来源 {name} 未注册或文件缺失", status="unavailable")
    try:
        with _scoped_crawler_config(config):
            # A crawler reads Cfg() while its module is imported, so serialize
            # the import; parse_data itself stays outside the lock.
            with _crawler_import_lock:
                module = load_effective_crawler(
                    name, built_in, custom, get_disabled_built_in_crawlers(),
                    decision=decisions_from_settings().get(name))
            request = getattr(module, "request", None)
            if request is not None:
                request.proxies = _proxies(network)
                request.timeout = _timeout(network)
            api_request = getattr(module, "api_request", None)
            if api_request is not None:
                api_request.proxies = _proxies(network)
                api_request.timeout = _timeout(network)
            from javsp.datatype import MovieInfo

            movie = MovieInfo(code)
            if manual:
                from javsp.flaresolverr import use_manual_browser

                with use_manual_browser(manual):
                    module.parse_data(movie)
            else:
                module.parse_data(movie)
    except CopyError:
        raise
    except CrawlerUnavailable as exc:
        raise CopyError(str(exc), status="unavailable") from exc
    except Exception as exc:
        try:
            from javsp.web.health import sanitize_reason

            reason = sanitize_reason(f"{type(exc).__name__}: {exc}") or type(exc).__name__
        except Exception:
            reason = type(exc).__name__
        raise CopyError(f"来源 {name} 抓取失败：{reason}", status=_exception_status(exc)) from exc
    returned = normalize_code(str(getattr(movie, "dvdid", "") or ""))
    if returned and not _same_film(returned, code):
        raise CopyError(f"来源 {name} {WRONG_CODE}", status="wrong_code")
    plot = _clean_text(getattr(movie, "plot", None))
    if not plot:
        raise CopyError(f"来源 {name} {EMPTY_PLOT}", status="empty_plot")
    return {
        "code": code,
        "source": name,
        "source_url": str(getattr(movie, "url", "") or ""),
        "original": {"plot": plot},
        "source_version": {
            "choice": str(getattr(module, "__javsp_source_choice__", "") or ""),
            "short_sha256": str(getattr(module, "__javsp_source_sha256__", "") or "")[:12],
        },
    }


def _source_config(crawlers: list[str], preset_id: str, config: dict | None) -> dict | None:
    if config is not None:
        return config
    if not any(name not in ("dmm", "jav321") for name in crawlers):
        return None
    return _copy_config(preset_id)


def _source_version(name: str) -> dict:
    if name in ("dmm", "jav321"):
        return {"choice": "legacy", "short_sha256": ""}
    try:
        from .crawler_resolution import decisions_from_settings, resolve_source
        from .crawler_sources import built_in_paths, custom_paths
        from .storage import CUSTOM_CRAWLERS_DIR, VENDOR_DIR, get_disabled_built_in_crawlers

        resolution = resolve_source(
            name, built_in_paths(VENDOR_DIR / "javsp" / "web"), custom_paths(CUSTOM_CRAWLERS_DIR),
            get_disabled_built_in_crawlers(),
            decision=decisions_from_settings().get(name))
        version = resolution["built_in"] if resolution["choice"] == "built_in" else resolution["custom"]
        return {"choice": resolution["choice"], "short_sha256": version.get("short_sha256", "")}
    except Exception:  # noqa: BLE001 - the attempt log must survive a bad settings file
        return {}


def _attempt_row(source: str, label: str, result: str, reason: str,
                 status: str = "skipped", version: dict | None = None) -> dict:
    from .copy_crawlers import attempt_suggestion

    return {"source": source, "label": label, "status": status, "result": result,
            "reason": reason, "suggestion": attempt_suggestion(result),
            "version": version or _source_version(source)}


def fetch_copy(code: str, preset_id: str = "default", network: dict | None = None,
               crawlers: list[str] | None = None, config: dict | None = None,
               manual: dict | None = None) -> dict:
    """Try the preset's copy sources in order until a matching plot is found."""
    from .copy_crawlers import DEFAULT_COPY_CRAWLERS, resolve_copy_crawlers, source_label

    normalized = normalize_code(code)
    if not normalized:
        raise CopyError(INVALID_CODE)
    if crawlers is None:
        loaded = config if config is not None else _copy_config(preset_id)
        copywriting = loaded.get("copywriting") if isinstance(loaded, dict) else None
        value = copywriting.get("copy_crawlers") if isinstance(copywriting, dict) else None
        crawlers = resolve_copy_crawlers(value) if value is not None else list(DEFAULT_COPY_CRAWLERS)
    else:
        crawlers = resolve_copy_crawlers(crawlers)
    if not crawlers:
        raise CopyError(NO_SOURCE)
    if network is None:
        network = (config or _network(preset_id)).get("network", {})
        network = network if isinstance(network, dict) else {}
    config = _source_config(crawlers, preset_id, config)
    attempts: list[dict] = []
    errors: list[str] = []
    for name in crawlers:
        label = source_label(name)
        try:
            if name == "dmm":
                fetched = _dmm_copy(normalized, network)
            elif name == "jav321":
                fetched = _jav321_plot(normalized, network)
                if fetched is None:
                    attempts.append(_attempt_row(name, label, "not_found", "未命中或不可用"))
                    errors.append(NOT_FOUND)
                    continue
            else:
                fetched = _crawler_copy(name, normalized, network, config, manual)
        except CopyError as exc:
            reason = str(exc)
            result = _source_error_status(name, exc)
            # jav321 keeps the original DMM outcome as the final chain error;
            # its classified reason survives on the attempt row.
            errors.append(NOT_FOUND if name == "jav321" and result in {
                "not_found", "empty_plot", "wrong_code", "missing_plot"} else reason)
            attempts.append(_attempt_row(name, label, result, reason))
            continue
        except Exception as exc:  # noqa: BLE001 - one source must not stop the chain
            reason = type(exc).__name__
            errors.append(reason)
            attempts.append(_attempt_row(name, label, _exception_status(exc), reason))
            continue
        attempts.append(_attempt_row(name, label, "success", "", status="success",
                                     version=fetched.get("source_version")))
        return CopyResult(fetched, attempts=attempts)
    preferred = next((error for error in errors if error not in (NOT_FOUND, MISSING_PLOT)),
                     errors[0] if errors else NOT_FOUND)
    raise CopyError(preferred, attempts)


def _failed_result(error: str, attempts: list[dict] | None = None) -> dict:
    from .copy_crawlers import summarize_attempts

    result = {"status": "failed", "source": "", "source_url": "", "plot": "",
              "translated": False, "error": error}
    if attempts:
        result["attempts"] = attempts
        result["attempt_summary"] = summarize_attempts(attempts)
    return result


def _apply_original(info, original: dict) -> dict[str, bool]:
    """Replace the plot only, keeping the normally scraped title untouched."""
    plot = str(original.get("plot") or "").strip()
    if not plot:
        return {}
    info.plot = plot
    if hasattr(info, "ori_plot"):
        delattr(info, "ori_plot")
    return {"plot": True}


def apply_to_info(info, code: str, network: dict | None = None, translate: bool = False, engines=None,
                  crawlers: list[str] | None = None, config: dict | None = None) -> dict:
    """Apply the preset's copy sources without failing the movie on errors.

    Returns a compact, credential-free result for task progress and logs.
    """
    if not str(code or "").strip():
        return _failed_result(NO_CODE)
    kwargs = {"network": network}
    if crawlers is not None:
        kwargs["crawlers"] = crawlers
    if config is not None:
        kwargs["config"] = config
    try:
        fetched = fetch_copy(code, **kwargs)
    except CopyError as exc:
        return _failed_result(str(exc), getattr(exc, "attempts", None))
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
        "plot": str(original.get("plot") or "").strip(),
        "translated": False,
        "error": "",
        "source_version": fetched.get("source_version") or {},
    }
    attempts = getattr(fetched, "attempts", None)
    if attempts:
        from .copy_crawlers import summarize_attempts

        result["attempts"] = attempts
        result["attempt_summary"] = summarize_attempts(attempts)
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
    if 'plot' in translated:
        if not hasattr(info, 'ori_plot'):
            info.ori_plot = str(original.get('plot') or '')
        info.plot = translated['plot']
    return {**result, "status": "translated", "translated": True, "error": error, "translation_engine": used}
