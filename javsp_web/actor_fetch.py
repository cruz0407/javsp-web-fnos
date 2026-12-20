"""Fetch verified actress names for one existing film (#215 actor backfill).

Only the actress field is requested: the smart scrape creates an
``actor_backfill`` child for an otherwise complete film whose NFO carries no
``<actor>`` tag, and this module answers that child's one-shot sidecar.

The chain reuses the preset's configured source selection and each source's own
parser (including the JavDB actor gender handling), verifies the returned film
identity against the requested code, and refuses to return anything when the
source is missing, ambiguous, timed out or unverifiable. Failures carry short
user-facing messages; upstream bodies and credentials are never returned.
"""
from __future__ import annotations

from . import movie_copy as _copy

DEPENDENCY = "依赖的 Python sidecar 返回异常。"
NO_CODE = "影片缺少番号，无法补录演员。"
NO_SOURCE = "预设未配置可补录演员的来源。"
INVALID_CODE = "番号格式无法识别，无法补录演员。"
NOT_FOUND = "来源未找到这个番号，未补录演员。"
EMPTY_ACTRESS = "来源返回的详情没有演员，未补录演员。"
WRONG_CODE = "返回的番号与目标不一致，未补录演员。"
AMBIGUOUS = "来源返回多个同名候选，无法精确匹配，未补录演员。"
TIMEOUT = "来源请求超时，未补录演员。"
UNVERIFIED = "来源返回的演员资料校验失败，未补录演员。"
MAX_ACTORS = 100
MAX_NAME_LENGTH = 80


class ActorFetchError(ValueError):
    """A safe message the task log may show without upstream details."""

    def __init__(self, message: str, attempts: list[dict] | None = None, status: str = "failed") -> None:
        super().__init__(message)
        self.attempts = list(attempts or [])
        self.status = status


def _actor_names(value) -> list[str]:
    """Trim, reject implausible names and dedupe while keeping source order."""
    names: list[str] = []
    for raw in value or []:
        if not isinstance(raw, str):
            continue
        name = " ".join(raw.split())
        if not name or len(name) > MAX_NAME_LENGTH:
            continue
        if any(marker in name for marker in ("<", ">", "\x00", "\n", "\r")):
            continue
        if name not in names:
            names.append(name)
    return names


def _detect_group(config: dict | None, code: str) -> str:
    if not code:
        return ""
    try:
        with _copy._scoped_crawler_config(config):
            from javsp.avid import guess_av_type

            return str(guess_av_type(str(code)) or "")
    except Exception:  # noqa: BLE001 - group detection only orders the sources
        return ""


def resolve_actor_crawlers(config: dict | None, code: str = "") -> list[str]:
    """Return the preset's configured sources for this film's media type.

    ``crawler.selection`` is grouped by media type.  The detected group wins,
    then the fallback ``normal`` group, then the remaining groups sorted by id,
    so a preset with only a custom group still works.  An empty list means the
    preset cannot supply actors at all.
    """
    crawler = config.get("crawler") if isinstance(config, dict) else None
    selection = crawler.get("selection") if isinstance(crawler, dict) else None
    if not isinstance(selection, dict) or not selection:
        return []
    order: list[str] = []
    group = _detect_group(config, code)
    if group:
        order.append(group)
    if "normal" not in order:
        order.append("normal")
    order.extend(sorted(str(key) for key in selection if key not in order))
    for key in order:
        raw = selection.get(key)
        if not isinstance(raw, list):
            continue
        names: list[str] = []
        for item in raw:
            name = str(item or "").strip()
            if name and name not in names:
                names.append(name)
        if names:
            return names
    return []


def _crawler_status(exc: BaseException) -> str:
    name = type(exc).__name__
    if name == "MovieDuplicateError":
        return "ambiguous"
    if name == "MovieNotFoundError":
        return "not_found"
    return _copy._exception_status(exc)


def _crawler_actors(name: str, code: str, network: dict, config: dict | None,
                    manual: dict | None = None) -> dict:
    """Run one registered crawler's own parser and keep only matching actress
    names. Mirrors movie_copy._crawler_copy for the actress field."""
    from .crawler_resolution import (
        CrawlerUnavailable,
        decisions_from_settings,
        load_effective_crawler,
    )
    from .crawler_sources import RETIRED_CRAWLERS, built_in_paths, custom_paths
    from .storage import CUSTOM_CRAWLERS_DIR, VENDOR_DIR, get_disabled_built_in_crawlers

    replacement = RETIRED_CRAWLERS.get(name)
    if replacement:
        name = replacement
    custom = custom_paths(CUSTOM_CRAWLERS_DIR)
    built_in = built_in_paths(VENDOR_DIR / "javsp" / "web")
    if name not in custom and name not in built_in:
        raise ActorFetchError(f"来源 {name} 未注册或文件缺失", status="unavailable")
    try:
        with _copy._scoped_crawler_config(config):
            # A crawler reads Cfg() while its module is imported, so serialize
            # the import; parse_data itself stays outside the lock.
            with _copy._crawler_import_lock:
                module = load_effective_crawler(
                    name, built_in, custom, get_disabled_built_in_crawlers(),
                    decision=decisions_from_settings().get(name))
            request = getattr(module, "request", None)
            if request is not None:
                request.proxies = _copy._proxies(network)
                request.timeout = _copy._timeout(network)
            api_request = getattr(module, "api_request", None)
            if api_request is not None:
                api_request.proxies = _copy._proxies(network)
                api_request.timeout = _copy._timeout(network)
            from javsp.datatype import MovieInfo

            movie = MovieInfo(code)
            if manual:
                from javsp.flaresolverr import use_manual_browser

                with use_manual_browser(manual):
                    module.parse_data(movie)
            else:
                module.parse_data(movie)
    except ActorFetchError:
        raise
    except CrawlerUnavailable as exc:
        raise ActorFetchError(str(exc), status="unavailable") from exc
    except Exception as exc:
        try:
            from javsp.web.health import sanitize_reason

            reason = sanitize_reason(f"{type(exc).__name__}: {exc}") or type(exc).__name__
        except Exception:  # noqa: BLE001 - the attempt log must survive a bad health module
            reason = type(exc).__name__
        status = _crawler_status(exc)
        if status == "ambiguous":
            raise ActorFetchError(f"来源 {name} {AMBIGUOUS}", status=status) from exc
        if status == "not_found":
            raise ActorFetchError(f"来源 {name} 未收录这个番号", status=status) from exc
        raise ActorFetchError(f"来源 {name} 抓取失败：{reason}", status=status) from exc
    returned = str(getattr(movie, "dvdid", "") or "")
    if returned and not _copy._same_film(returned.strip(), code):
        raise ActorFetchError(f"来源 {name} {WRONG_CODE}", status="wrong_code")
    names = _actor_names(getattr(movie, "actress", None))
    if not names:
        raise ActorFetchError(f"来源 {name} {EMPTY_ACTRESS}", status="empty_actress")
    if len(names) > MAX_ACTORS:
        raise ActorFetchError(f"来源 {name} 返回的演员数量异常，未补录", status="unverified")
    return {
        "code": code,
        "source": name,
        "source_url": str(getattr(movie, "url", "") or ""),
        "actress": names,
        "source_version": {
            "choice": str(getattr(module, "__javsp_source_choice__", "") or ""),
            "short_sha256": str(getattr(module, "__javsp_source_sha256__", "") or "")[:12],
        },
    }


def fetch_actors(code: str, preset_id: str = "default", network: dict | None = None,
                 crawlers: list[str] | None = None, config: dict | None = None,
                 manual: dict | None = None) -> dict:
    """Try the preset's configured sources in order until verified actors match.

    Raises ActorFetchError (carrying attempt rows) when no source returns a
    matching, non-empty actress list. Nothing is guessed from partial or
    ambiguous results.
    """
    from .discovery import normalize_code

    normalized = normalize_code(str(code or ""))
    if not normalized:
        raise ActorFetchError(INVALID_CODE)
    if config is None:
        config = _copy._copy_config(preset_id)
    if crawlers is None:
        crawlers = resolve_actor_crawlers(config, normalized)
    else:
        crawlers = [str(name).strip() for name in crawlers if str(name or "").strip()]
    if not crawlers:
        raise ActorFetchError(NO_SOURCE)
    if network is None:
        network_value = (config or {}).get("network", {})
        network = network_value if isinstance(network_value, dict) else {}
    attempts: list[dict] = []
    errors: list[str] = []
    statuses: list[str] = []
    for name in crawlers:
        label = name
        try:
            if name in ("dmm", "jav321"):
                # The copy chain's legacy fetchers only return a plot; the
                # crawler modules below are the ones that own actor parsing.
                raise ActorFetchError(f"来源 {name} 不提供演员资料", status="unavailable")
            fetched = _crawler_actors(name, normalized, network, config, manual)
        except ActorFetchError as exc:
            reason = str(exc)
            status = exc.status
            errors.append(reason)
            statuses.append(status)
            attempts.append(_copy._attempt_row(name, label, status, reason, status=status))
            continue
        except Exception as exc:  # noqa: BLE001 - one source must not stop the chain
            reason = type(exc).__name__
            errors.append(reason)
            statuses.append("failed")
            attempts.append(_copy._attempt_row(name, label, "failed", reason, status="failed"))
            continue
        attempts.append(_copy._attempt_row(name, label, "success", "", status="success",
                                           version=fetched.get("source_version")))
        fetched["attempts"] = attempts
        return fetched
    if any(status == "ambiguous" for status in statuses):
        preferred = AMBIGUOUS
    elif any(status == "timeout" for status in statuses):
        preferred = TIMEOUT
    elif statuses and all(status in ("not_found", "empty_actress") for status in statuses):
        preferred = EMPTY_ACTRESS if any(status == "empty_actress" for status in statuses) else NOT_FOUND
    else:
        preferred = next((error for error in errors if error != NOT_FOUND), errors[0] if errors else NOT_FOUND)
    raise ActorFetchError(preferred, attempts=attempts)
