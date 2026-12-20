"""Overview combines the durable local catalog with bound media libraries."""
import collections
import hashlib
import json
import os
import re
import sqlite3
import threading
from pathlib import Path
from . import media, task_store
from .scrape_status import VIDEO_EXTENSIONS
from .series_prefix import series_prefix
from .timeutils import timestamp
from .avatars import avatar_directory
# Records that never represent a film on their own and never set its entry order.
_AUXILIARY_TASK_TYPES = {'copy', 'preview', 'artwork_repair', 'actor_backfill'}
# The merged collection is immutable once built: requests read it and copy only the
# page they return. It is replaced whenever the catalog, the media-server cache or
# the path/library configuration changes, and is never handed to a mutation path.
_COLLECTION_CACHE: collections.OrderedDict = collections.OrderedDict()
_COLLECTION_CACHE_CAPACITY = 8
_COLLECTION_LOCK = threading.Lock()
_COLLECTION_BUILDING: dict = {}
_COLLECTION_WAIT_SECONDS = 120.0
_COLLABORATORS = (task_store.catalog, task_store.delete_catalog_entries, task_store.catalog_revision,
                  media.catalog_movies, media.catalog_revision, media.list_path_mappings)


_COLLECTION_STATS = collections.Counter()

# One availability pass at a time per collection generation: requests that arrive
# while the pass runs share its result, while a later request still re-checks, so
# an external deletion is visible on the next request without a TTL.
_CHECK_INFLIGHT: dict = {}
_COLLECTION_GENERATION = 0

# Statistical checks release the GIL, so a large collection validates its paths on
# a small shared pool instead of one request thread; the result is identical.
_STAT_POOL = None
_STAT_POOL_LOCK = threading.Lock()
_STAT_POOL_WORKERS = 4
_STAT_PARALLEL_MIN = 512

# Assembled responses keyed by generation, permissions, configuration and the
# request parameters. Bounded because every entry holds its serialised payload.
_RESPONSE_CACHE: collections.OrderedDict = collections.OrderedDict()
_RESPONSE_CACHE_CAPACITY = 64
_RESPONSE_LOCK = threading.Lock()


class _Collection:
    """One immutable merged collection plus the indexes requests reuse.

    `paths` holds the normalised video paths the availability check judges (None
    when a film is never judged), in the same order as `items`. `orders`, `keys`
    and `groups` are filled lazily under `lock`; `items` never changes.
    """

    __slots__ = ('items', 'errors', 'paths', 'generation', 'lock', 'orders', 'keys',
                 'groups', 'everything', 'under', 'ids', 'added', 'updated', 'first', 'publish', 'search')

    def __init__(self, items, errors, paths):
        self.items = items
        self.errors = errors
        self.paths = paths
        self.generation = 0
        self.lock = threading.Lock()
        self.orders = {}
        self.keys = {}
        self.groups = {}
        self.everything = None
        self.under = {}
        self.ids = tuple(str(item.get('id') or '') for item in items)
        self.added = tuple(timestamp(item.get('added_at')) for item in items)
        self.updated = tuple(timestamp(item.get('updated_at')) for item in items)
        self.first = tuple(item.get('_first_at') for item in items)
        self.publish = tuple(str(item.get('progress', {}).get('metadata', {}).get('publish_date') or '')
                             for item in items)
        self.search = None


class _Check:
    __slots__ = ('event', 'result', 'waiters')

    def __init__(self):
        self.event = threading.Event()
        self.result = None
        self.waiters = 0


class _Response:
    __slots__ = ('result', 'etag', 'payload')

    def __init__(self, result):
        self.result = result
        self.etag = None
        self.payload = None


def clear_collection_cache():
    global _COLLECTION_GENERATION
    with _COLLECTION_LOCK:
        _COLLECTION_CACHE.clear()
        for check in _CHECK_INFLIGHT.values():
            check.event.set()
        _CHECK_INFLIGHT.clear()
        _COLLECTION_GENERATION += 1
    with _RESPONSE_LOCK:
        _RESPONSE_CACHE.clear()


def cache_stats():
    """Hit/miss/build counters for the merged collection cache (diagnostics only)."""
    with _COLLECTION_LOCK:
        return dict(_COLLECTION_STATS)


def reset_cache_stats():
    with _COLLECTION_LOCK:
        _COLLECTION_STATS.clear()


def _cache_available():
    """Cache only while the collaborators are the real implementations (not test doubles)."""
    current = (task_store.catalog, task_store.delete_catalog_entries, task_store.catalog_revision,
               media.catalog_movies, media.catalog_revision, media.list_path_mappings)
    return all(original is candidate for original, candidate in zip(_COLLABORATORS, current))


def _video_path(path):
    return os.path.splitext(path)[1].lower() in VIDEO_EXTENSIONS


def _record_time(item):
    for name in ('finished_at', 'updated_at', 'created_at'):
        value = timestamp(item.get(name))
        if value is not None:
            return value
    return None


def _merge_times(target, item):
    """Keep the first entry across versions while tracking the latest update."""
    added = [value for value in (target.get('added_at'), item.get('added_at')) if value]
    if added:
        target['added_at'] = min(added, key=lambda value: timestamp(value) or float('inf'))
    first = [value for value in (target.get('_first_at'), _record_time(item)) if value is not None]
    if first:
        target['_first_at'] = min(first)
    updated = [value for value in (target.get('updated_at'), item.get('updated_at')) if value]
    if updated:
        target['updated_at'] = max(updated, key=lambda value: timestamp(value) or float('-inf'))


def studio_prefix(identifier):
    match = re.search(r'(?<![A-Za-z])[A-Za-z]+', str(identifier or ''))
    return match[0].upper() if match else ''


def _keys(item, by, libraries):
    if by == 'producer':
        return [studio_prefix(item.get('progress', {}).get('metadata', {}).get('dvdid'))]
    if by == 'library':
        return list(dict.fromkeys((item.get('library_keys') or []) + task_store._group_values(item, by, libraries)))
    return task_store._group_values(item, by, libraries)


def _folder(item):
    return task_store.normalize_path(item.get('progress', {}).get('output', {}).get('save_dir'))


def _identifier(item):
    value = str(item.get('progress', {}).get('metadata', {}).get('dvdid') or '').strip().upper()
    fc2 = re.fullmatch(r'FC2[-_ ]*(?:PPV[-_ ]*)?(\d+)', value)
    return 'FC2-' + fc2[1] if fc2 else value


def _mount_relative(folder):
    # Ignore only one container mount component, retaining category and the full
    # film directory. A bare ID or filename is insufficient evidence of identity.
    if not folder.startswith('/') or folder.startswith('//'):
        return ''
    parts = folder.strip('/').split('/')
    return '/'.join(parts[1:]) if len(parts) >= 4 and all(parts) else ''


def _merge_keys(item, movie):
    item['library_keys'] = list(dict.fromkeys((item.get('library_keys') or []) + (movie.get('library_keys') or [])))
    references = [movie.get('media_reference'), *(movie.get('media_references') or [])]
    for reference in references:
        if not reference:
            continue
        item.setdefault('media_reference', reference)
        refs = item.setdefault('media_references', [item['media_reference']])
        if reference not in refs:
            refs.append(reference)


def _file_keys(item, mappings=()):
    """Concrete video files are the film identity; folders are only a fallback.

    A request asks for the same item several times (grouping, joining, remote merge);
    the memo key is the mappings object itself, which is one tuple per request.
    """
    cached = item.get('_file_keys')
    if cached is not None and cached[0] is mappings:
        return cached[1]
    values = item.get('_video_paths')
    if values is None and item.get('task_type') == 'media':
        values = [item.get('input_directory')]
    keys = set()
    for value in [*(values or []), *(item.get('_original_paths') or [])]:
        path = str(value or '').strip()
        if not path:
            continue
        candidates = media._local_roots(path, mappings) if item.get('task_type') == 'media' else (path,)
        for candidate in candidates:
            normalized = task_store.normalize_path(candidate)
            if normalized and _video_path(normalized):
                keys.add(normalized)
    item['_file_keys'] = (mappings, keys)
    return keys


def _source_keys(item):
    return {normalized for value in item.get('_original_paths') or []
            if str(value or '').strip() and _video_path(normalized := task_store.normalize_path(value))}


def _film_mergeable(first, second, mappings, same_folder=False):
    """Merge on a shared file, or only when path evidence cannot separate versions."""
    first_files, second_files = _file_keys(first, mappings), _file_keys(second, mappings)
    if not first_files or not second_files or first_files & second_files:
        return True
    if same_folder:
        return False
    first_sources, second_sources = _source_keys(first), _source_keys(second)
    if first_sources and second_sources:
        # Different source videos are different versions even with the same number.
        return bool(first_sources & second_sources)
    # A renamed output folder keeps the video's file name; two versions in one
    # folder do not, so only the former can join a repeated-scrape history key.
    return bool({Path(path).name for path in first_files} & {Path(path).name for path in second_files})


def _merge_film(target, item):
    _merge_keys(target, item)
    _merge_times(target, item)
    target['task_ids'] = list(dict.fromkeys([*(target.get('task_ids') or []), *(item.get('task_ids') or []), item['id']]))
    paths = list(dict.fromkeys((target.get('_video_paths') or []) + (item.get('_video_paths') or [])))
    if paths:
        target['_video_paths'] = paths
        target.pop('_file_keys', None)
    originals = list(dict.fromkeys((target.get('_original_paths') or []) + (item.get('_original_paths') or [])))
    if originals:
        target['_original_paths'] = originals
    target['cover_count'] = max(int(target.get('cover_count') or 0), int(item.get('cover_count') or 0))


def _media_record(item, mappings):
    """Drop records that only describe an auxiliary task and no actual video."""
    if item.get('media_reference') or _file_keys(item, mappings):
        return True
    if item.get('task_type') in _AUXILIARY_TASK_TYPES:
        return False
    return bool(_folder(item) or _identifier(item))


def _local_collection(local, mappings):
    ordered = sorted(local, key=lambda item: (
        not (item.get('task_type') in _AUXILIARY_TASK_TYPES),
        not str(item.get('id') or '').startswith('indexed-'),
        item.get('status') == 'succeeded',
        str(item.get('created_at') or ''), str(item.get('id') or '')), reverse=True)
    parent = list(range(len(ordered)))

    def find(index):
        while parent[index] != index:
            parent[index] = parent[parent[index]]
            index = parent[index]
        return index

    def union(first, second):
        first, second = find(first), find(second)
        if first != second:
            parent[second] = first

    files, folders, histories = {}, {}, {}
    for index, item in enumerate(ordered):
        for key in _file_keys(item, mappings):
            if key in files:
                union(index, files[key])
            else:
                files[key] = index
        folder, identifier = _folder(item), _identifier(item)
        if folder and identifier:
            folders.setdefault((folder, identifier), []).append(index)
            source = task_store.normalize_path(item.get('input_directory'))
            if source:
                key = (source, item.get('preset_id') or item.get('preset_name'), identifier, folder.rsplit('/', 1)[0])
                histories.setdefault(key, []).append(index)

    def join(bucket, same_folder):
        anchor, pathless = None, []
        for index in bucket:
            if _file_keys(ordered[index], mappings):
                if anchor is None:
                    anchor = index
                elif _film_mergeable(ordered[anchor], ordered[index], mappings, same_folder):
                    union(anchor, index)
            else:
                pathless.append(index)
        base = anchor if anchor is not None else next(iter(bucket), None)
        for index in pathless:
            if base is not None:
                union(base, index)

    for bucket in folders.values():
        join(bucket, True)
    for bucket in histories.values():
        join(bucket, False)

    groups = {}
    for index, item in enumerate(ordered):
        groups.setdefault(find(index), []).append(item)
    items, aliases = [], {}
    for members in groups.values():
        representative = members[0]
        _merge_times(representative, representative)
        for member in members[1:]:
            _merge_film(representative, member)
        representative['task_ids'] = list(dict.fromkeys([*(representative.get('task_ids') or []),
                                                         *(member['id'] for member in members)]))
        if _media_record(representative, mappings):
            items.append(representative)
            aliases[representative['id']] = {folder for member in members if (folder := _folder(member))}
    return items, aliases


def _merge_remote(items, aliases, remote, mappings):
    by_id = {item['id']: item for item in items}
    paths, relative, files, seen_remote, seen_files, occupied = {}, {}, {}, {}, {}, {}
    for item in items:
        for folder in aliases[item['id']]:
            paths.setdefault(folder, set()).add(item['id'])
            suffix = _mount_relative(folder)
            if suffix and _identifier(item):
                relative.setdefault((_identifier(item), suffix), set()).add(item['id'])
        for key in _file_keys(item, mappings):
            files.setdefault(key, set()).add(item['id'])
    for raw in remote:
        # Shallow copy: the cached media records stay untouched, only lists the merge
        # appends to are duplicated.
        movie = dict(raw)
        if movie.get('library_keys') is not None:
            movie['library_keys'] = list(movie['library_keys'])
        if movie.get('media_references') is not None:
            movie['media_references'] = list(movie['media_references'])
        ref = movie.get('media_reference') or {}
        remote_key = (ref.get('server_id'), ref.get('item_id'))
        if all(remote_key) and remote_key in seen_remote:
            _merge_keys(seen_remote[remote_key], movie)
            continue
        movie_files = _file_keys(movie, mappings)
        target = next((seen_files[key] for key in movie_files if key in seen_files), None)
        same_file = target is not None
        if target is None:
            file_matches = {film_id for key in movie_files for film_id in files.get(key, set())}
            if len(file_matches) == 1:
                target = by_id[next(iter(file_matches))]
                same_file = True
        folder = _folder(movie)
        if target is None:
            matches = set()
            for candidate in media._local_roots(folder, mappings):
                matches.update(paths.get(task_store.normalize_path(candidate), set()))
            if not matches and _identifier(movie):
                matches = relative.get((_identifier(movie), _mount_relative(folder)), set())
            target = by_id[next(iter(matches))] if len(matches) == 1 else None
        if target is not None:
            current = target.get('media_reference') or {}
            slot = (target['id'], ref.get('server_id'), folder)
            if ((not same_file and current and current.get('server_id') != ref.get('server_id'))
                    or (not same_file and slot in occupied and occupied[slot] != ref.get('item_id'))
                    or (_identifier(target) and _identifier(movie) and _identifier(target) != _identifier(movie))
                    or not _film_mergeable(target, movie, mappings)):
                target = None
        if target is None:
            target = movie
            items.append(target)
        else:
            occupied[slot] = ref.get('item_id')
        _merge_keys(target, movie)
        _merge_times(target, movie)
        for key in movie_files:
            seen_files[key] = target
        if all(remote_key):
            seen_remote[remote_key] = target
    return items


def _media_roots(dirs):
    """Configured media roots, matched case-insensitively like Path.is_relative_to."""
    roots = []
    for value in dirs or []:
        path = Path(str(value or ''))
        if path.is_absolute() and path.is_dir():
            roots.append(os.path.normcase(os.path.normpath(str(path))))
    return roots


def _judged_paths(values, roots):
    """Video paths this item is judged by, or None when it must be kept unconditionally."""
    values = [str(value).strip() for value in values or [] if str(value or '').strip()]
    if not values:
        return None
    judged = []
    for value in values:
        path = os.path.normcase(os.path.normpath(value))
        if not _video_path(path) or not any(path == root or path.startswith(root + os.sep) for root in roots):
            return None
        judged.append(path)
    return judged


def _gone(path, cache):
    cached = cache.get(path)
    if cached is None:
        try:
            os.stat(path)
            cached = False
        except FileNotFoundError:
            cached = True
        except OSError:
            cached = False
        cache[path] = cached
    return cached


def _available_local_items(items, deleted_ids):
    from .fnos_bridge.manager import manager

    roots = _media_roots(manager.settings().media_dirs)
    seen = {}
    for item in items:
        judged = _judged_paths(item.get('_video_paths') or [], roots)
        if judged is None or not all(_gone(path, seen) for path in judged):
            yield item
        else:
            deleted_ids.append(item['id'])


def _prepare_paths(paths):
    """Normalise judged video paths once per build; None keeps a film unconditionally.

    The same rules as `_judged_paths` minus the configured roots, which are
    re-read per request because the media configuration can rotate at runtime.
    """
    prepared = []
    for values in paths:
        cleaned = [str(value).strip() for value in values or [] if str(value or '').strip()]
        normalized = tuple(os.path.normcase(os.path.normpath(value)) for value in cleaned)
        prepared.append(normalized if normalized and all(map(_video_path, normalized)) else None)
    return tuple(prepared)


def _under_roots(paths, roots, separators):
    return all(any(path == root or path.startswith(separator) for root, separator in zip(roots, separators))
               for path in paths)


def _media_roots_now():
    from .fnos_bridge.manager import manager

    return _media_roots(manager.settings().media_dirs)


def _under_index(entry):
    """Per-film "lies under a configured media root" flags, cached per root set."""
    roots = _media_roots_now()
    if not roots:
        return None
    key = tuple(roots)
    with entry.lock:
        cached = entry.under.get(key)
    if cached is not None:
        return cached
    separators = tuple(root + os.sep for root in roots)
    under = tuple(False if judged is None else _under_roots(judged, roots, separators)
                  for judged in entry.paths)
    with entry.lock:
        if len(entry.under) >= 2:
            entry.under.clear()
        entry.under[key] = under
    return under


def _missing_range(items, paths, under, start, end):
    seen = {}
    gone = []
    for index in range(start, end):
        if not under[index]:
            continue
        missing = True
        for path in paths[index]:
            present = seen.get(path)
            if present is None:
                try:
                    os.stat(path)
                    present = False
                except FileNotFoundError:
                    present = True
                except OSError:
                    present = False
                seen[path] = present
            if not present:
                missing = False
                break
        if missing:
            gone.append(items[index]['id'])
    return gone


def _stat_pool():
    global _STAT_POOL
    with _STAT_POOL_LOCK:
        if _STAT_POOL is None:
            from concurrent.futures import ThreadPoolExecutor

            _STAT_POOL = ThreadPoolExecutor(max_workers=_STAT_POOL_WORKERS,
                                            thread_name_prefix='library-stat')
        return _STAT_POOL


def _missing_films(items, paths, under=None):
    """Films the availability check would drop, using the same rules and one stat per path."""
    if under is None:
        roots = _media_roots_now()
        if not roots:
            return []
        separators = tuple(root + os.sep for root in roots)
        under = tuple(False if judged is None else _under_roots(judged, roots, separators)
                      for judged in paths)
    total = len(items)
    if total < _STAT_PARALLEL_MIN:
        return _missing_range(items, paths, under, 0, total)
    size = (total + _STAT_POOL_WORKERS - 1) // _STAT_POOL_WORKERS
    ranges = [(start, min(start + size, total)) for start in range(0, total, size)]
    parts = _stat_pool().map(lambda bounds: _missing_range(items, paths, under, *bounds), ranges)
    return [film_id for part in parts for film_id in part]


def _missing_shared(entry):
    """One stat pass shared by the requests that arrive while it runs.

    A later request starts a new pass, so an external deletion is noticed without
    a TTL. Failures are never shared; a waiter whose owner failed checks itself.
    """
    generation = entry.generation
    with _COLLECTION_LOCK:
        check = _CHECK_INFLIGHT.get(generation)
        owner = check is None
        if owner:
            check = _Check()
            _CHECK_INFLIGHT[generation] = check
        else:
            check.waiters += 1
    if not owner:
        check.event.wait(timeout=_COLLECTION_WAIT_SECONDS)
        with _COLLECTION_LOCK:
            result = check.result
            check.waiters -= 1
            if check.waiters <= 0:
                _CHECK_INFLIGHT.pop(generation, None)
        if result is not None:
            _COLLECTION_STATS['check_reuse'] += 1
            return result
        # The owner failed: run this request's own check rather than caching a failure.
        _COLLECTION_STATS['check_run'] += 1
        return _missing_films(entry.items, entry.paths, _under_index(entry))
    try:
        _COLLECTION_STATS['check_run'] += 1
        check.result = _missing_films(entry.items, entry.paths, _under_index(entry))
        return check.result
    finally:
        with _COLLECTION_LOCK:
            check.event.set()
            if check.waiters <= 0:
                _CHECK_INFLIGHT.pop(generation, None)


_COPIED_LISTS = ('_video_paths', '_original_paths', 'library_keys', 'media_references', 'task_ids')


def _copy_film(item):
    """Shallow copy with the lists the merge appends to duplicated (no deep copy)."""
    copied = dict(item)
    for name in _COPIED_LISTS:
        value = copied.get(name)
        if isinstance(value, list):
            copied[name] = list(value)
    return copied


def local_catalog():
    local = task_store.catalog()
    deleted_ids = []
    items = list(_available_local_items(local['items'], deleted_ids))
    if deleted_ids:
        task_store.delete_catalog_entries(deleted_ids)
    return items, local['metrics']


def _signature(libraries, mappings):
    return (task_store.catalog_revision(), media.catalog_revision(),
            tuple((str(library.get('key')), tuple(str(root) for root in library.get('roots') or []))
                  for library in libraries or []),
            tuple((str(mapping.get('source_path')), str(mapping.get('target_path'))) for mapping in mappings))


def _collection(libraries):
    """Movies merged with bound media libraries, reused while its inputs are unchanged.

    The returned items are shared and read-only; callers copy anything they modify.
    """
    entry, metrics = _collection_entry(libraries)
    return entry.items, metrics, entry.errors


def _collection_entry(libraries):
    """The merged collection plus the current workspace metrics."""
    mappings = tuple(media.list_path_mappings())
    metrics = task_store.catalog_metrics()
    if not _cache_available():
        return _build_collection(libraries, mappings), metrics
    signature = _signature(libraries, mappings)
    with _COLLECTION_LOCK:
        entry = _COLLECTION_CACHE.get(signature)
        _COLLECTION_STATS['hit' if entry is not None else 'miss'] += 1
        if entry is not None:
            _COLLECTION_CACHE.move_to_end(signature)
    if entry is not None:
        if not _missing_shared(entry):
            return entry, metrics
        # A video disappeared: rebuild so the record is deleted exactly once.
        with _COLLECTION_LOCK:
            if _COLLECTION_CACHE.get(signature) is entry:
                _COLLECTION_CACHE.pop(signature, None)
    return _build_shared_collection(libraries, mappings, signature), metrics


def _build_shared_collection(libraries, mappings, signature):
    """One build per signature: concurrent identical requests wait for the first."""
    with _COLLECTION_LOCK:
        entry = _COLLECTION_CACHE.get(signature)
        if entry is not None:
            return entry
        waiting = _COLLECTION_BUILDING.get(signature)
        owner = waiting is None
        if owner:
            waiting = threading.Event()
            _COLLECTION_BUILDING[signature] = waiting
    if not owner:
        waiting.wait(timeout=_COLLECTION_WAIT_SECONDS)
        with _COLLECTION_LOCK:
            entry = _COLLECTION_CACHE.get(signature)
        if entry is not None:
            return entry
        return _build_collection(libraries, mappings)
    try:
        entry = _build_collection(libraries, mappings)
        # Deleting vanished records during the build changes the revision again.
        stored = _signature(libraries, mappings)
        with _COLLECTION_LOCK:
            _COLLECTION_CACHE[stored] = entry
            _COLLECTION_CACHE.move_to_end(stored)
            while len(_COLLECTION_CACHE) > _COLLECTION_CACHE_CAPACITY:
                _COLLECTION_CACHE.popitem(last=False)
            if stored != signature:
                _COLLECTION_CACHE.pop(signature, None)
        return entry
    finally:
        with _COLLECTION_LOCK:
            _COLLECTION_BUILDING.pop(signature, None)
        waiting.set()


def _build_collection(libraries, mappings):
    global _COLLECTION_GENERATION
    local, _ = local_catalog()
    remote, errors = media.catalog_movies()
    items, aliases = _local_collection([_copy_film(item) for item in local], mappings)
    items = _merge_remote(items, aliases, remote, mappings)
    # Availability needs the concrete paths on every request; responses never carry them.
    paths = []
    for item in items:
        paths.append(item.pop('_video_paths', None) or [])
        item.pop('_original_paths', None)
        item.pop('_file_keys', None)
        item.setdefault('added_at', '')
        item.setdefault('updated_at', '')
    entry = _Collection(items, errors, _prepare_paths(paths))
    with _COLLECTION_LOCK:
        _COLLECTION_STATS['build'] += 1
        _COLLECTION_GENERATION += 1
        entry.generation = _COLLECTION_GENERATION
    return entry


def _libraries_key(libraries):
    return tuple((str(library.get('key')), str(library.get('name')),
                  tuple(str(root) for root in library.get('roots') or []))
                 for library in libraries or [])


def _metrics_key(metrics):
    return json.dumps(metrics or {}, sort_keys=True, ensure_ascii=False, default=str)


def _judgment_key():
    """Fingerprint of the collection judgments a page embeds, or None when unknown.

    A missing table means no page has been judged yet; the request then runs
    without the response cache instead of guessing.
    """
    try:
        with task_store.connection() as db:
            row = db.execute("SELECT count(*), coalesce(max(updated_at), ''), "
                             "coalesce(sum(length(manual_state)), 0) FROM film_collection").fetchone()
    except sqlite3.Error:
        return None
    return (row[0], row[1], row[2])


def _ordered(entry, sort, direction):
    """Immutable entry order per (sort, direction), computed once per collection."""
    key = (sort, direction != 'asc')
    with entry.lock:
        order = entry.orders.get(key)
    if order is not None:
        return order
    if sort == 'publish_date':
        order = tuple(sorted(range(len(entry.items)), key=entry.publish.__getitem__,
                             reverse=direction != 'asc'))
    else:
        descending = direction != 'asc'
        recorded = entry.updated if sort == 'updated_at' else entry.added
        fallback = None if sort == 'updated_at' else entry.first
        keys = []
        for index, value in enumerate(recorded):
            stamp = value if value is not None else (fallback[index] if fallback else None)
            if stamp is None:
                keys.append((2, 0.0, entry.ids[index]))
            else:
                keys.append((0 if value is not None else 1, -stamp if descending else stamp,
                             entry.ids[index]))
        order = tuple(sorted(range(len(keys)), key=keys.__getitem__))
    with entry.lock:
        if len(entry.orders) >= 6:
            entry.orders.clear()
        entry.orders[key] = order
    return order


def _search_index(entry):
    """Lower-cased query haystacks, built only when a request actually searches."""
    with entry.lock:
        cached = entry.search
    if cached is not None:
        return cached
    search = tuple(' '.join(str(value) for value in [
        item.get('input_directory'), item.get('title'), item.get('progress', {}).get('metadata')]).casefold()
        for item in entry.items)
    with entry.lock:
        entry.search = search
    return search


def _group_key_index(entry, by, libraries):
    """Per-film group keys, computed once per (grouping, bound libraries)."""
    key = (by, _libraries_key(libraries) if by == 'library' else ())
    with entry.lock:
        cached = entry.keys.get(key)
    if cached is not None:
        return cached
    keys = tuple(tuple(_keys(item, by, libraries)) for item in entry.items)
    with entry.lock:
        if len(entry.keys) >= 8:
            entry.keys.clear()
        entry.keys[key] = keys
    return keys


def _everything(entry):
    with entry.lock:
        cached = entry.everything
    if cached is not None:
        return cached
    covers = []
    for item in entry.items:
        cover = task_store._cover_ref(item) if item.get('cover_count') else None
        if cover and len(covers) < 9:
            covers.append(cover)
    value = {'count': len(entry.items), 'covers': covers}
    with entry.lock:
        entry.everything = value
    return value


_REAL_AVATAR_DIRECTORY = avatar_directory
_AVATAR_CACHE = None


def _portraits(directory):
    """Only the fields a group header needs, keyed by trimmed name (last id wins)."""
    portraits = {}
    for portrait in directory.values():
        if portrait.get('source') != 'gfriends':
            continue
        name = str(portrait.get('name') or '').strip()
        if name:
            portraits[name] = portrait['id']
    return portraits


def _avatar_catalog():
    """Full actress portraits plus the identity of the file they came from."""
    if avatar_directory is not _REAL_AVATAR_DIRECTORY:
        return _portraits(avatar_directory()), ('patched', id(avatar_directory))
    path = Path(__file__).parent / 'web' / 'assets' / 'avatar-catalog.json'
    try:
        stat = path.stat()
    except OSError:
        return {}, ('missing',)
    stamp = (stat.st_mtime_ns, stat.st_size)
    global _AVATAR_CACHE
    cached = _AVATAR_CACHE
    if cached is not None and cached[0] == stamp:
        return cached[1], stamp
    portraits = _portraits(avatar_directory())
    _AVATAR_CACHE = (stamp, portraits)
    return portraits, stamp


def _sort_group_values(values, by):
    if by == 'year':
        values.sort(key=lambda group: group['key'], reverse=True)
    elif by != 'library':
        values.sort(key=lambda group: (not group['key'], -group['count'], group['name'].casefold(),
                                       str(group.get('producer') or '').casefold()))
    return values


def _group_snapshot(entry, by, libraries):
    """All groups of one grouping, sorted; the 'all' scope adds portraits per request."""
    avatars, stamp = _avatar_catalog() if by == 'actress' else ({}, ())
    key = (by, _libraries_key(libraries) if by == 'library' else (), stamp)
    with entry.lock:
        cached = entry.groups.get(key)
    if cached is not None:
        return cached, _everything(entry), stamp
    names = {library['key']: library['name'] for library in libraries}
    groups = {library['key']: {'key': library['key'], 'name': library['name'], 'count': 0, 'covers': []}
              for library in libraries} if by == 'library' else {}
    if by != 'all':
        keys = _group_key_index(entry, by, libraries)
        for index, item in enumerate(entry.items):
            cover = task_store._cover_ref(item) if item.get('cover_count') else None
            for group_key in keys[index]:
                group = groups.setdefault(group_key, task_store.group_entry(by, group_key, names))
                group['count'] += 1
                if cover and len(group['covers']) < 9:
                    group['covers'].append(cover)
    if by == 'actress':
        for name, avatar_id in avatars.items():
            if name in groups:
                groups[name]['avatar_id'] = avatar_id
    values = tuple(_sort_group_values(list(groups.values()), by) if by != 'all' else ())
    with entry.lock:
        if len(entry.groups) >= 6:
            entry.groups.clear()
        entry.groups[key] = values
    return values, _everything(entry), stamp


def _actress_values(values):
    """Every portrait becomes a group; portraits the collection already has keep their count."""
    portraits, _ = _avatar_catalog()
    merged = list(values)
    known = {group['key'] for group in merged}
    extras = []
    for name, avatar_id in portraits.items():
        if name in known:
            continue
        known.add(name)
        extras.append({'key': name, 'name': name, 'count': 0, 'covers': [], 'avatar_id': avatar_id})
    merged.extend(extras)
    return _sort_group_values(merged, 'actress')


def _response(key, build, kind):
    """Assembled response for one request key, reused together with its payload."""
    if key is not None:
        with _RESPONSE_LOCK:
            response = _RESPONSE_CACHE.get(key)
            if response is not None:
                _RESPONSE_CACHE.move_to_end(key)
                _COLLECTION_STATS[kind + '_reuse'] += 1
        if response is not None:
            return response
    _COLLECTION_STATS[kind + '_build'] += 1
    response = _Response(build())
    if key is not None:
        with _RESPONSE_LOCK:
            _RESPONSE_CACHE[key] = response
            _RESPONSE_CACHE.move_to_end(key)
            while len(_RESPONSE_CACHE) > _RESPONSE_CACHE_CAPACITY:
                _RESPONSE_CACHE.popitem(last=False)
    return response


def _json_parts(response):
    if response.payload is None:
        payload = json.dumps(response.result, ensure_ascii=False, separators=(',', ':')).encode('utf-8')
        response.payload = payload
        response.etag = 'W/"' + hashlib.sha256(payload).hexdigest() + '"'
    return response.etag, response.payload


def _page_film(item):
    entry = dict(item)
    entry.pop('_first_at', None)
    entry.pop('_video_paths', None)
    entry.pop('_original_paths', None)
    return entry


def _page_result(entry, metrics, libraries, rules, limit, offset, group_by, group, query, sort, direction,
                 collection_filter):
    order = _ordered(entry, sort, direction)
    keys = _group_key_index(entry, group_by, libraries) if group_by else None
    filter_key = (series_prefix(group) if group_by == 'series' else group) if group_by else None
    needle = query.casefold() if query else ''
    search = _search_index(entry) if needle else None
    matched = []
    for index in order:
        if keys is not None and (not filter_key or filter_key not in keys[index]):
            continue
        if search is not None and needle not in search[index]:
            continue
        matched.append(index)
    from .collection import enrich_items
    if collection_filter:
        items = [_page_film(entry.items[index]) for index in matched]
        enrich_items(items)
        items = [item for item in items if item.get('collection', {}).get('state') == collection_filter]
        total = len(items)
        offset = min(offset, max(0, ((total - 1) // limit) * limit))
        page = items[offset:offset + limit]
    else:
        total = len(matched)
        offset = min(offset, max(0, ((total - 1) // limit) * limit))
        page = [_page_film(entry.items[index]) for index in matched[offset:offset + limit]]
        enrich_items(page)
    return {'items': page, 'total': total, 'limit': limit, 'offset': offset, 'metrics': metrics,
            'warnings': entry.errors, 'collection_rules': rules}


def _rules_key(rules):
    return json.dumps(rules, sort_keys=True, ensure_ascii=False, default=str)


def _page_key(entry, metrics, libraries, scope, judgments, rules, params):
    return ('page', scope, entry.generation, judgments, _libraries_key(libraries),
            _metrics_key(metrics), _rules_key(rules), params)


def _page_entry(limit, offset, libraries, group_by, group, query, sort, direction, collection_filter, scope):
    entry, metrics = _collection_entry(libraries)
    params = (limit, offset, group_by, group, query, sort, direction, collection_filter)
    rules = _collection_rules()
    judgments = _judgment_key() if _cache_available() else None
    key = (_page_key(entry, metrics, libraries, scope, judgments, rules, params)
           if judgments is not None else None)

    if key is not None:
        with _RESPONSE_LOCK:
            response = _RESPONSE_CACHE.get(key)
            if response is not None:
                _RESPONSE_CACHE.move_to_end(key)
                _COLLECTION_STATS['page_reuse'] += 1
        if response is not None:
            return response
    _COLLECTION_STATS['page_build'] += 1
    result = _page_result(entry, metrics, libraries, rules, limit, offset, group_by, group, query, sort,
                          direction, collection_filter)
    response = _Response(result)
    # Enrichment may have written judgment rows; key the stored page by what it shows.
    after = _judgment_key() if _cache_available() else None
    if after is not None:
        _store_response(_page_key(entry, metrics, libraries, scope, after, rules, params), response)
    return response


def _store_response(key, response):
    with _RESPONSE_LOCK:
        _RESPONSE_CACHE[key] = response
        _RESPONSE_CACHE.move_to_end(key)
        while len(_RESPONSE_CACHE) > _RESPONSE_CACHE_CAPACITY:
            _RESPONSE_CACHE.popitem(last=False)
    return response


def overview_page(limit, offset, libraries, group_by='', group='', query='', sort='created_at', direction='desc',
                  collection='', scope=''):
    return _page_entry(limit, offset, libraries, group_by, group, query, sort, direction, collection,
                       scope).result


def overview_page_json(limit, offset, libraries, group_by='', group='', query='', sort='created_at',
                       direction='desc', collection='', scope=''):
    """Weak ETag and UTF-8 payload, identical to the server's json.dumps + sha256."""
    return _json_parts(_page_entry(limit, offset, libraries, group_by, group, query, sort, direction,
                                   collection, scope))


def overview_groups(by, offset, limit, query, libraries, actress_scope='existing', group='', scope=''):
    return _groups_entry(by, offset, limit, query, libraries, actress_scope, group, scope).result


def overview_groups_json(by, offset, limit, query, libraries, actress_scope='existing', group='', scope=''):
    return _json_parts(_groups_entry(by, offset, limit, query, libraries, actress_scope, group, scope))


def _groups_entry(by, offset, limit, query, libraries, actress_scope, group, scope):
    entry, metrics = _collection_entry(libraries)
    values, everything, stamp = _group_snapshot(entry, by, libraries)
    key = ('groups', scope, entry.generation, _libraries_key(libraries), _metrics_key(metrics),
           by, offset, limit, query, actress_scope, group, stamp)

    def build():
        selected = list(values)
        if by == 'actress' and actress_scope == 'all':
            selected = _actress_values(values)
        if group:
            wanted = series_prefix(group) if by == 'series' else group
            selected = [value for value in selected if wanted and value['key'] == wanted]
        if query:
            needle = query.casefold()
            selected = [value for value in selected if needle in value['name'].casefold()]
        total = len(selected)
        start = min(offset, max(0, ((total - 1) // limit) * limit))
        return {'by': by, 'groups': selected[start:start + limit], 'total': total, 'offset': start,
                'limit': limit, 'all': everything, 'metrics': metrics, 'warnings': entry.errors,
                'libraries_available': bool(libraries)}

    return _response(key, build, 'group')


def _collection_rules():
    from .collection import rules_public

    return rules_public()
