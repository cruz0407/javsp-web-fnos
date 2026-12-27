"""CookieCloud cookie bridge for a single JavSP worker process."""
import json
import os
import time
from pathlib import Path
from urllib.parse import urlsplit


_cached_path = None
_cached_mtime = None
_cached_cookies = {}


def _cookie_value(entry):
    if isinstance(entry, dict):
        value = entry.get("value")
        return "" if value is None else str(value)
    return "" if entry is None else str(entry)


def _normalize_entry(domain_key, name, entry):
    host = str(domain_key or "").strip().lstrip(".").lower()
    if isinstance(entry, dict):
        raw_domain = str(entry.get("domain") or domain_key or host).strip().lower()
        raw_expires = entry.get("expires")
        if raw_expires is None:
            raw_expires = entry.get("expirationDate")
        expires = None
        if raw_expires is not None and not isinstance(raw_expires, bool):
            try:
                number = float(raw_expires)
                expires = int(number) if number.is_integer() else number
            except (TypeError, ValueError):
                expires = None
            if expires is not None and expires <= 0:
                expires = None
        same_site = entry.get("sameSite")
        return {
            "value": _cookie_value(entry),
            "domain": raw_domain or host,
            "path": str(entry.get("path") or "/"),
            "expires": expires,
            "secure": bool(entry.get("secure")),
            "httpOnly": bool(entry.get("httpOnly")),
            "sameSite": str(same_site) if same_site is not None else None,
        }
    return {
        "value": str(entry),
        "domain": str(domain_key or host),
        "path": "/",
        "expires": None,
        "secure": False,
        "httpOnly": False,
        "sameSite": None,
    }


def _load_cookies():
    global _cached_path, _cached_mtime, _cached_cookies
    path_text = os.environ.get("JAVSP_COOKIECLOUD_FILE", "")
    if not path_text:
        return {}
    path = Path(path_text)
    try:
        mtime = path.stat().st_mtime_ns
    except OSError:
        return {}
    if _cached_path == path and _cached_mtime == mtime:
        return _cached_cookies
    try:
        loaded = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        loaded = {}
    normalized = {}
    if isinstance(loaded, dict):
        for domain, values in loaded.items():
            if not isinstance(values, dict):
                continue
            host = str(domain).strip().lstrip(".").lower()
            cookies = {}
            for name, entry in values.items():
                name = str(name)
                if name and entry is not None:
                    cookies[name] = _normalize_entry(domain, name, entry)
            if host and cookies:
                normalized[host] = cookies
    _cached_path, _cached_mtime, _cached_cookies = path, mtime, normalized
    return normalized


def cookie_entries_for_url(url):
    """Return CookieCloud cookies with metadata whose domain matches *url*."""
    host = (urlsplit(url).hostname or "").lower()
    if not host:
        return {}
    matches = [(domain, cookies) for domain, cookies in _load_cookies().items() if host == domain or host.endswith("." + domain)]
    result = {}
    for _, cookies in sorted(matches, key=lambda item: len(item[0])):
        result.update({name: dict(entry) for name, entry in cookies.items()})
    return result


def cf_cookie_passthrough_enabled():
    return os.environ.get('JAVSP_CF_COOKIE_PASSTHROUGH', '1').strip().lower() not in ('0', 'false', 'off', 'no')


def request_cookie_entries(url):
    """Select snapshot metadata for one HTTP hop, not a redirect chain."""
    target = urlsplit(url)
    host, path = target.hostname or '', target.path or '/'
    now = time.time()
    result = {}
    for name, entry in cookie_entries_for_url(url).items():
        domain = entry['domain'].lower().lstrip('.')
        if not domain or not (host == domain or host.endswith('.' + domain)):
            continue
        scope = entry['path']
        if path != scope and not path.startswith(scope.rstrip('/') + '/'):
            continue
        if entry['secure'] and target.scheme != 'https':
            continue
        if entry['expires'] is not None and not entry['expires'] > now:
            continue
        key = name.lower()
        if key == '_cfuvid' or key.startswith('__cf_chl'):
            continue
        if key in ('cf_clearance', '__cf_bm') and not cf_cookie_passthrough_enabled():
            continue
        result[name] = entry
    return result


def request_cookies(entries, defaults=None):
    # Script defaults are not a source of CF credentials, even when passthrough is on.
    result = {name: value for name, value in (defaults or {}).items()
              if name.lower() not in ('_cfuvid', 'cf_clearance', '__cf_bm')
              and not name.lower().startswith('__cf_chl')}
    result.update({name: entry['value'] for name, entry in entries.items()})
    return result


def cookies_for_url(url):
    """Return CookieCloud cookies whose domain matches *url* as flat values."""
    return {name: _cookie_value(entry) for name, entry in cookie_entries_for_url(url).items()}
