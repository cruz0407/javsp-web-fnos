from __future__ import annotations

import time
import os
import socket
import struct
import re
import hashlib
import threading
from urllib.parse import quote
from urllib.parse import urlencode, urlsplit, urlunsplit

import requests

from .storage import list_media_servers, list_path_mappings


def _docker_host_gateway() -> str | None:
    """Return Docker's current bridge gateway without relying on a DNS alias."""
    try:
        with open("/proc/net/route", encoding="ascii") as routes:
            for line in routes.readlines()[1:]:
                fields = line.split()
                if len(fields) >= 3 and fields[1] == "00000000":
                    return socket.inet_ntoa(struct.pack("<L", int(fields[2], 16)))
    except (OSError, ValueError, struct.error):
        return None
    return None


def _service_url(server: dict) -> str:
    """Resolve Docker-local localhost to the container's host bridge gateway."""
    value = str(server.get("url") or "").strip().rstrip("/")
    in_docker = os.path.exists("/.dockerenv") or os.environ.get("JAVSP_WEB_DOCKER") == "1"
    parsed = urlsplit(value)
    if not in_docker or parsed.hostname not in {"127.0.0.1", "localhost", "::1"}:
        return value
    host = _docker_host_gateway() or "host.docker.internal"
    if parsed.port:
        host = f"{host}:{parsed.port}"
    return urlunsplit((parsed.scheme, host, parsed.path, parsed.query, parsed.fragment)).rstrip("/")


def _headers(server: dict) -> dict[str, str]:
    key = str(server.get("api_key") or "").strip()
    headers = {"Accept": "application/json"}
    if key:
        headers["X-Emby-Token"] = key
        if server.get("type") == "jellyfin":
            headers["Authorization"] = ('MediaBrowser Client="JavSP Web", Device="Server", '
                                        'DeviceId="javsp-web", Version="1.0", Token="' + key.replace('"', '') + '"')
    return headers


def _params(server: dict, **params: object) -> dict[str, object]:
    return dict(params)


def normalize_path(value) -> str:
    """Compare server and local paths without separators, trailing slashes or case."""
    return str(value).replace("\\", "/").rstrip("/").casefold()


def connection_error(exc: Exception) -> str:
    if isinstance(exc, requests.HTTPError) and exc.response is not None:
        status = exc.response.status_code
        reason = {401: "认证未通过，请确认密钥属于当前服务器且未被撤销", 403: "密钥没有读取媒体库的权限"}.get(status, "请检查服务地址与权限")
        return f"HTTP {status}：{reason}"
    if isinstance(exc, requests.Timeout):
        return "请求超时，请检查服务地址与网络"
    return "无法读取媒体服务器，请检查地址、网络及返回数据"


def sync_media_server(server: dict) -> dict:
    libraries = [str(value) for value in (server.get("libraries") or []) if str(value).strip()]
    targets = libraries or [None]
    for library_id in targets:
        params = _params(server)
        if library_id:
            params["LibraryId"] = library_id
        response = requests.post(f"{_service_url(server)}/Library/Refresh", params=params, headers=_headers(server), timeout=30)
        response.raise_for_status()
    return {"id": server["id"], "name": server["name"], "ok": True, "message": "媒体库扫描已启动"}


def list_media_libraries(server: dict) -> list[dict]:
    response = requests.get(
        f"{_service_url(server)}/Library/VirtualFolders",
        params=_params(server),
        headers=_headers(server),
        timeout=20,
    )
    if response.status_code in (401, 403) and server.get("type") == "jellyfin":
        response = requests.get(f"{_service_url(server)}/Library/MediaFolders", headers=_headers(server), timeout=20)
    response.raise_for_status()
    libraries = []
    data = response.json() or []
    for item in data.get("Items", []) if isinstance(data, dict) else data:
        if not isinstance(item, dict):
            continue
        libraries.append({"id": str(item.get("ItemId") or item.get("Id") or item.get("Name") or ""), "name": str(item.get("Name") or item.get("CollectionType") or "未命名媒体库"),
                          "locations": list(item.get("Locations") or ([item["Path"]] if item.get("Path") else []))})
    return [item for item in libraries if item["id"]]


_LIBRARY_CACHE: dict[str, tuple[float, list[dict]]] = {}
_LIBRARY_CACHE_SECONDS = 300
_LIBRARY_FAILURE_SECONDS = 60
# One failed read is remembered for the same short window: an offline server
# must not make every detail open wait for its timeout again.
_LIBRARY_FAILURES: dict[str, tuple[float, Exception]] = {}


def _local_roots(root: str, mappings: list[dict]) -> list[str]:
    """Translate a media-server library path into the paths JavSP writes to."""
    normalize = lambda value: str(value or "").replace("\\", "/").rstrip("/")
    root = normalize(root)
    roots = [root] if root else []
    for mapping in mappings:
        remote, local = normalize(mapping.get("source_path")), normalize(mapping.get("target_path"))
        if remote and local and (root.casefold() == remote.casefold() or root.casefold().startswith(remote.casefold() + "/")):
            roots.append(local + root[len(remote):])
    return list(dict.fromkeys(roots))


def _server_key(server: dict) -> str:
    """Cache key for one media-server configuration; any settings change is a new key."""
    return "|".join([str(server.get("id")), str(server.get("url")), str(server.get("api_key")),
                     ",".join(map(str, server.get("libraries") or []))])


def _server_libraries(server: dict) -> list[dict]:
    """Library list for one server, cached for the overview and playback reads.

    A failed refresh re-raises when nothing is cached, so the page keeps the
    existing connection diagnostics; with a previous good list it serves that
    list for the short failure window instead of blanking every play entry.
    """
    key = _server_key(server)
    cached = _LIBRARY_CACHE.get(key)
    if cached and cached[0] > time.monotonic():
        return cached[1]
    failure = _LIBRARY_FAILURES.get(key)
    if failure and failure[0] > time.monotonic():
        raise failure[1]
    try:
        libraries = list_media_libraries(server)
        _LIBRARY_CACHE[key] = (time.monotonic() + _LIBRARY_CACHE_SECONDS, libraries)
        _LIBRARY_FAILURES.pop(key, None)
        return libraries
    except (OSError, ValueError, requests.RequestException) as exc:
        _LIBRARY_FAILURES[key] = (time.monotonic() + _LIBRARY_FAILURE_SECONDS, exc)
        if not cached:
            raise
        _LIBRARY_CACHE[key] = (time.monotonic() + _LIBRARY_FAILURE_SECONDS, cached[1])
        return cached[1]


def overview_libraries() -> list[dict]:
    """Selected media libraries with local folder roots, cached to keep overview polling cheap."""
    mappings = list_path_mappings()
    result = []
    for server in list_media_servers():
        if not server.get("url") or not server.get("api_key"):
            continue
        try:
            libraries = _server_libraries(server)
        except (OSError, ValueError, requests.RequestException):
            libraries = []
        selected = set(server.get("libraries") or [])
        for library in libraries:
            if selected and library["id"] not in selected:
                continue
            roots = [local for root in library.get("locations") or [] for local in _local_roots(root, mappings)]
            result.append({"key": f"{server['id']}:{library['id']}", "name": library["name"], "server": server.get("name", ""), "roots": roots})
    return result


_PLAYBACK_CACHE: dict[tuple, tuple[float, list[dict]]] = {}
_PLAYBACK_CACHE_SECONDS = 60.0
# A film that the library does not have yet must be searched again soon, so a
# fresh scrape shows up without waiting for a cache expiry.
_PLAYBACK_MISS_SECONDS = 15.0
_PLAYBACK_CACHE_LIMIT = 512
_SERVER_INFO_CACHE: dict[str, tuple[float, str]] = {}
_SERVER_INFO_SECONDS = 300.0


def _server_identity(server: dict) -> str:
    """The media server's own id: stable until the server is reinstalled."""
    key = _server_key(server)
    cached = _SERVER_INFO_CACHE.get(key)
    if cached and cached[0] > time.monotonic():
        return cached[1]
    response = requests.get(f"{_service_url(server)}/System/Info", headers=_headers(server), timeout=20)
    response.raise_for_status()
    value = str(response.json().get("Id") or "")
    _SERVER_INFO_CACHE[key] = (time.monotonic() + _SERVER_INFO_SECONDS, value)
    return value


def _playback_entries(server: dict, paths: list[str], identifier: str,
                      reference: dict | None) -> list[dict]:
    """Resolve one server's matching items; repeat detail reads reuse the answer.

    The memo covers the whole per-server resolution (library list included), so a
    second detail open of the same film makes no upstream call at all. A miss is
    kept for a shorter window: a fresh scrape must show up without waiting for
    the full expiry, and ``clear_catalog_cache`` drops it immediately.
    """
    key = (_server_key(server), tuple(paths), identifier, str((reference or {}).get('item_id') or ''))
    cached = _PLAYBACK_CACHE.get(key)
    if cached and cached[0] > time.monotonic():
        return [dict(entry) for entry in cached[1]]
    selected = set(server.get("libraries") or [])
    libraries = _server_libraries(server)
    matched = [library for library in libraries if (not selected or library["id"] in selected)
               and any(path == normalize_path(root) or path.startswith(normalize_path(root) + "/")
                       for path in paths for root in library.get("locations", []) if root)]
    if reference:
        matched = [library for library in libraries if library['id'] == reference.get('library_id')
                   and (not selected or library['id'] in selected)]
    elif not matched and identifier:
        matched = [library for library in libraries if not selected or library['id'] in selected]
    entries = []
    identity = ''
    for library in matched:
        item_id = str((reference or {}).get('item_id') or '')
        if not item_id:
            response = requests.get(f"{_service_url(server)}/Items", headers=_headers(server),
                                    params={"ParentId": library["id"], "Recursive": "true", "IncludeItemTypes": "Movie",
                                            "SearchTerm": identifier, "Fields": "Path,ProviderIds", "Limit": 100},
                                    timeout=20)
            response.raise_for_status()
            items = response.json().get("Items", [])
            exact = [item for item in items if normalize_path(item.get("Path") or "").rsplit("/", 1)[0] in paths]
            if not exact and identifier:
                token = re.compile(r"(?<![a-z0-9])" + re.escape(identifier).replace(r'\-', r'[-_ ]?') + r"(?![a-z0-9])", re.I)
                exact = [item for item in items if token.search(str(item.get("Path") or '') + ' ' + str(item.get('Name') or ''))]
            if len(exact) != 1 or not exact[0].get("Id"):
                continue
            item_id = str(exact[0]["Id"])
        identity = identity or _server_identity(server)
        entries.append({"library_name": library["name"], "item_id": item_id, "server_info_id": identity})
    if len(_PLAYBACK_CACHE) >= _PLAYBACK_CACHE_LIMIT:
        _PLAYBACK_CACHE.pop(next(iter(_PLAYBACK_CACHE)))
    _PLAYBACK_CACHE[key] = (time.monotonic() + (_PLAYBACK_CACHE_SECONDS if entries else _PLAYBACK_MISS_SECONDS),
                            [dict(entry) for entry in entries])
    return entries


def playback_links(task: dict, include_targets: bool = False) -> list[dict]:
    """Match output paths to selected libraries, then resolve the server's item page."""
    output = (task.get("progress") or {}).get("output") or {}
    folder = str(output.get("save_dir") or task.get("input_directory") or "")
    identifier = str(((task.get("progress") or {}).get("metadata") or {}).get("dvdid") or "")
    paths = [normalize_path(folder)]
    for value in (task.get('file_organizer') or {}).get('organized_files') or []:
        parent = normalize_path(value).rsplit('/', 1)[0]
        if parent:
            paths.append(parent)
    for mapping in list_path_mappings():
        local, remote = normalize_path(mapping.get("target_path")), normalize_path(mapping.get("source_path"))
        if local and (paths[0] == local or paths[0].startswith(local + "/")):
            paths.append(remote + paths[0][len(local):])
    links = []
    for server in list_media_servers():
        external = urlsplit(str(server.get("external_url") or server.get('url') or "").strip())
        if external.scheme not in ("http", "https") or not external.netloc:
            continue
        base_path = external.path.rstrip("/")
        for suffix in ("/web/index.html", "/web"):
            if base_path.endswith(suffix):
                base_path = base_path[:-len(suffix)]
                break
        base = urlunsplit((external.scheme, external.netloc, base_path, "", ""))
        reference = task.get('media_reference') or {}
        if reference and reference.get('server_id') != server['id']:
            continue
        for entry in _playback_entries(server, paths, identifier, reference):
            query = urlencode({"id": entry["item_id"], "serverId": entry["server_info_id"]})
            if server.get("type") == "jellyfin":
                url = base + "/web/#/details?" + query
            else:
                url = base + "/web/index.html#!/item?" + query
            link = {"name": server["name"] + " · " + entry["library_name"], "url": url}
            if include_targets:
                link.update({"server_id": server["id"], "session_server_id": entry["server_info_id"],
                             "item_id": entry["item_id"], "server": server})
            links.append(link)
    if not include_targets:
        return [{key: value for key, value in link.items() if key in {"name", "url"}} for link in links]
    return links


def media_sessions(task: dict) -> list[dict]:
    sessions = []
    seen = set()
    for target in playback_links(task, include_targets=True):
        server = target['server']
        response = requests.get(f"{_service_url(server)}/Sessions", params={"activeWithinSeconds": 900}, headers=_headers(server), timeout=20)
        response.raise_for_status()
        for item in response.json() or []:
            capabilities = item.get('Capabilities') or {}
            if item.get('SupportsRemoteControl') is False or capabilities.get('SupportsMediaControl') is False:
                continue
            playable = capabilities.get('PlayableMediaTypes') or item.get('PlayableMediaTypes') or []
            if playable and 'Video' not in playable:
                continue
            key = (target["server_id"], item.get('Id'))
            if key in seen: continue
            seen.add(key)
            sessions.append({"server_id": target["server_id"], "item_id": target["item_id"], "server_name": target["name"],
                             "session_id": item.get('Id'), "client": item.get('Client') or '', "device_name": item.get('DeviceName') or '',
                             "user_name": item.get('UserName') or '', "last_activity": item.get('LastActivityDate')})
    return [item for item in sessions if item.get('session_id')]


def seek_media(task: dict, server_id: str, session_id: str, seconds: int) -> None:
    targets = [target for target in playback_links(task, include_targets=True) if target['server_id'] == server_id]
    targets = list({(target['server_id'], target['item_id']): target for target in targets}.values())
    if len(targets) != 1:
        raise ValueError('媒体库影片匹配不唯一')
    target = targets[0]; server = target['server']
    sessions = media_sessions(task)
    if not any(item['server_id'] == server_id and item['session_id'] == session_id for item in sessions):
        raise ValueError('播放器会话不存在、已离线或无远程控制权限')
    if seconds < 0 or seconds > 7 * 24 * 3600:
        raise ValueError('播放时间超出允许范围')
    params = {'playCommand': 'PlayNow', 'itemIds': target['item_id'], 'startPositionTicks': seconds * 10_000_000}
    response = requests.post(f"{_service_url(server)}/Sessions/{quote(session_id, safe='')}/Playing", params=params, headers=_headers(server), timeout=20)
    response.raise_for_status()


_FILM_CACHE: dict[tuple, tuple[float, list[dict], list[str]]] = {}
# Guards only the cache dictionaries; network reads happen outside the lock so one
# slow server cannot serialise reads of another, already cached, server.
_FILM_LOCK = threading.RLock()
_FILM_FETCHING: dict[tuple, threading.Event] = {}
_FILM_CACHE_LIMIT = 8
# A refresh that another thread already started is honoured for one server timeout.
_FILM_WAIT_SECONDS = 65.0
_FILM_VERSION = 0


def catalog_revision() -> int:
    """Bumped whenever the cached media catalog is replaced or cleared."""
    return _FILM_VERSION


def _bump_catalog_revision() -> None:
    global _FILM_VERSION
    _FILM_VERSION += 1


def clear_catalog_cache():
    with _FILM_LOCK:
        _FILM_CACHE.clear()
        _LIBRARY_CACHE.clear()
        _PLAYBACK_CACHE.clear()
        _SERVER_INFO_CACHE.clear()
        _LIBRARY_FAILURES.clear()
        _bump_catalog_revision()


def _film_key(server: dict) -> tuple:
    return (server['id'], server['url'], server['api_key'], tuple(map(str, server.get('libraries') or [])))


def _movie_summary(server, library, item):
    path = str(item.get('Path') or '').replace('\\', '/')
    title = str(item.get('Name') or '')
    identifier_text = path.rsplit('/', 1)[-1] + ' ' + title + ' ' + path.rsplit('/', 2)[-2] if '/' in path else path + ' ' + title
    match = re.search(r'(?<![A-Za-z0-9])([A-Za-z]{2,12})[-_ ]?(\d{2,8})(?!\d)', identifier_text)
    identifier = str((item.get('ProviderIds') or {}).get('JavSPDVDID') or ((match[1].upper() + '-' + match[2]) if match else ''))
    fc2 = re.search(r'\bFC2[-_ ]*(?:PPV[-_ ]*)?(\d{4,9})\b', identifier_text, re.I)
    if fc2 and not (item.get('ProviderIds') or {}).get('JavSPDVDID'):
        identifier = 'FC2-' + fc2[1]
    metadata = {'dvdid': identifier, 'title': title,
                'plot': str(item.get('Overview') or ''),
                'actress': [p['Name'] for p in item.get('People') or [] if p.get('Type') == 'Actor' and p.get('Name')],
                'director': ' / '.join(p['Name'] for p in item.get('People') or [] if p.get('Type') == 'Director' and p.get('Name')),
                'producer': ' / '.join(s['Name'] for s in item.get('Studios') or [] if s.get('Name')),
                'publisher': str((item.get('ProviderIds') or {}).get('JavSPPublisher') or ''),
                'series': str(item.get('SeriesName') or '').strip(),
                'publish_date': str(item.get('PremiereDate') or item.get('ProductionYear') or '')[:10]}
    key = hashlib.sha256((str(server['id']) + ':' + str(item['Id'])).encode()).hexdigest()[:24]
    return {'id': 'media-' + key, 'name': title, 'title': title, 'file_name': path.rsplit('/', 1)[-1] or title,
            'input_directory': path, 'status': 'succeeded', 'source': 'media', 'task_type': 'media',
            'created_at': item.get('DateCreated') or '', 'added_at': item.get('DateCreated') or '',
            'updated_at': item.get('DateLastSaved') or '',
            'preset_name': server.get('name', '') + ' · ' + library['name'],
            'cover_count': int(bool((item.get('ImageTags') or {}).get('Primary'))),
            'fanart_count': len(item.get('BackdropImageTags') or []), 'log_entries': [], 'log_tail': [],
            'media_reference': {'server_id': server['id'], 'library_id': library['id'], 'item_id': str(item['Id'])},
            'library_keys': [str(server['id']) + ':' + library['id']],
            'progress': {'metadata': metadata, 'output': {'save_dir': path.rsplit('/', 1)[0] if '/' in path else ''}, 'images': {}}}


def _fetch_server_movies(server: dict) -> tuple[list[dict] | None, list[str]]:
    """Enumerate one server's bound libraries. ``None`` records mean the read failed."""
    records, failures = [], []
    try:
        selected = set(map(str, server.get('libraries') or []))
        for library in list_media_libraries(server):
            if selected and library['id'] not in selected:
                continue
            offset = 0
            while True:
                response = requests.get(f'{_service_url(server)}/Items', headers=_headers(server), timeout=30,
                    params={'ParentId': library['id'], 'Recursive': 'true', 'IncludeItemTypes': 'Movie',
                            'Fields': 'Path,People,Studios,DateCreated,DateLastSaved,ProviderIds,Overview',
                            'StartIndex': offset, 'Limit': 1000, 'EnableTotalRecordCount': 'true'})
                response.raise_for_status()
                data = response.json()
                batch = data.get('Items') or []
                records.extend(_movie_summary(server, library, item) for item in batch if item.get('Id'))
                offset += len(batch)
                if not batch or ('TotalRecordCount' in data and offset >= int(data['TotalRecordCount'])) or ('TotalRecordCount' not in data and len(batch) < 1000):
                    break
    except (OSError, ValueError, requests.RequestException) as exc:
        failures.append(server.get('name', '媒体服务器') + '：' + connection_error(exc))
        return None, failures
    return records, failures


def _store_film_records(key: tuple, records: list[dict], failures: list[str]) -> None:
    with _FILM_LOCK:
        _FILM_CACHE[key] = (time.monotonic() + (60 if failures else 300), records, failures)
        while len(_FILM_CACHE) > _FILM_CACHE_LIMIT:
            _FILM_CACHE.pop(next(iter(_FILM_CACHE)))
        _bump_catalog_revision()


def _film_records(server: dict, key: tuple) -> tuple[list[dict], list[str]]:
    """Cached read for one server; at most one refresh per configuration at a time."""
    started_here = False
    with _FILM_LOCK:
        cached = _FILM_CACHE.get(key)
        if cached and cached[0] > time.monotonic():
            return cached[1], cached[2]
        previous = cached
        event = _FILM_FETCHING.get(key)
        if event is None:
            event = threading.Event()
            _FILM_FETCHING[key] = event
            started_here = True
    if not started_here:
        event.wait(timeout=_FILM_WAIT_SECONDS)
        with _FILM_LOCK:
            cached = _FILM_CACHE.get(key)
            if cached and cached[0] > time.monotonic():
                return cached[1], cached[2]
            if _FILM_FETCHING.get(key) is event:
                # The owner died or timed out; take over instead of blocking forever.
                _FILM_FETCHING.pop(key, None)
        return _film_records(server, key)
    try:
        records, failures = _fetch_server_movies(server)
        if records is None:
            # A failed read keeps the last good snapshot, never an empty library.
            _store_film_records(key, previous[1] if previous else [], failures)
            return previous[1] if previous else [], failures
        _store_film_records(key, records, failures)
        return records, failures
    finally:
        with _FILM_LOCK:
            if _FILM_FETCHING.get(key) is event:
                _FILM_FETCHING.pop(key, None)
        event.set()


def catalog_movies():
    """Read every bound library, including films never scraped by this app."""
    movies, errors = [], []
    for server in list_media_servers():
        if not server.get('url') or not server.get('api_key'):
            continue
        records, failures = _film_records(server, _film_key(server))
        movies.extend(records)
        errors.extend(failures)
    return movies, errors


def catalog_task(task_id):
    """One media film by id; cached servers are searched before any refresh starts."""
    if not task_id.startswith('media-'):
        return None
    targets = [(server, _film_key(server)) for server in list_media_servers()
               if server.get('url') and server.get('api_key')]
    for _, key in targets:
        with _FILM_LOCK:
            cached = _FILM_CACHE.get(key)
            cached = cached if cached and cached[0] > time.monotonic() else None
        if cached:
            found = next((item for item in cached[1] if item['id'] == task_id), None)
            if found is not None:
                return found
    for server, key in targets:
        records, _ = _film_records(server, key)
        found = next((item for item in records if item['id'] == task_id), None)
        if found is not None:
            return found
    return None


def _catalog_target(task_id):
    task = catalog_task(task_id)
    if not task:
        raise ValueError('媒体库影片不存在或已取消绑定')
    ref = task['media_reference']
    server = next(item for item in list_media_servers() if item['id'] == ref['server_id'])
    return task, server, f"{_service_url(server)}/Items/{quote(ref['item_id'], safe='')}"


def catalog_image(task_id, kind, index=0, content=None, delete=False, thumbnail=False):
    task, server, base = _catalog_target(task_id)
    role = 'Primary' if kind == 'cover' else 'Backdrop'
    url = base + '/Images/' + role
    if content is None:
        url += '/' + str(index)
    headers = _headers(server)
    if delete:
        response = requests.delete(url, headers=headers, timeout=20)
    elif content is not None:
        headers['Content-Type'] = 'image/jpeg'
        response = requests.post(url + ('/' + str(index) if index >= 0 else ''), headers=headers,
                                 data=content, timeout=30)
    else:
        size = {'MaxWidth': 360, 'MaxHeight': 540} if thumbnail and kind == 'cover' else {'MaxWidth': 1200}
        response = requests.get(url, headers=headers, params=size, timeout=20)
    response.raise_for_status()
    if delete or content is not None:
        clear_catalog_cache()
    return response


def update_catalog_metadata(task_id, values):
    task, server, url = _catalog_target(task_id)
    response = requests.get(f'{_service_url(server)}/Items', headers=_headers(server), timeout=20,
                            params={'Ids': task['media_reference']['item_id'], 'Fields': 'People,Studios,ProviderIds,Overview,Genres,Tags,PremiereDate'})
    response.raise_for_status()
    items = response.json().get('Items') or []
    if len(items) != 1:
        raise ValueError('媒体库影片不存在')
    item = items[0]
    if 'actress' in values or 'director' in values:
        people = [p for p in item.get('People') or [] if p.get('Type') not in ('Actor', 'Director')]
        people += [{'Name': name, 'Type': 'Actor'} for name in values.get('actress') or []]
        if values.get('director'):
            people.append({'Name': values['director'], 'Type': 'Director'})
        item['People'] = people
    if 'title' in values:
        item['Name'] = values.get('title') or ''
    if 'plot' in values:
        item['Overview'] = values.get('plot') or ''
    if 'producer' in values:
        item['Studios'] = [{'Name': values['producer']}] if values.get('producer') else []
    if 'publish_date' in values:
        item['PremiereDate'] = values.get('publish_date') or None
    provider = item.setdefault('ProviderIds', {})
    if 'dvdid' in values:
        provider['JavSPDVDID'] = values.get('dvdid') or ''
    if 'publisher' in values:
        provider['JavSPPublisher'] = values.get('publisher') or ''
    response = requests.post(url, headers=_headers(server), json=item, timeout=30)
    response.raise_for_status()
    clear_catalog_cache()
    return {'metadata': values, 'nfo_path': ''}


def update_catalog_copy(task_id, values):
    """Update only the confirmed copy fields on a media-server movie."""
    return update_catalog_metadata(task_id, values)


def auto_sync_media_servers() -> None:
    for server in list_media_servers():
        if not server.get("auto_scan"):
            continue
        try:
            delay = max(0, min(86400, int(server.get("auto_scan_delay", 0) or 0)))
            if delay:
                time.sleep(delay)
            sync_media_server(server)
        except (OSError, requests.RequestException):
            continue
