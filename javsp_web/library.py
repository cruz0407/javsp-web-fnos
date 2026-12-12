"""Overview combines the durable local catalog with bound media libraries."""
import collections
import os
import re
import threading
from pathlib import Path
from . import media, task_store
from .scrape_status import VIDEO_EXTENSIONS
from .series_prefix import series_prefix
from .timeutils import timestamp
from .avatars import avatar_directory
# Records that never represent a film on their own and never set its entry order.
_AUXILIARY_TASK_TYPES = {'copy', 'preview', 'artwork_repair'}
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


def clear_collection_cache():
    with _COLLECTION_LOCK:
        _COLLECTION_CACHE.clear()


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


def _missing_films(items, paths):
    """Films the availability check would drop, using the same rules and one stat per path."""
    from .fnos_bridge.manager import manager

    roots = _media_roots(manager.settings().media_dirs)
    if not roots:
        return []
    seen = {}
    gone = []
    for item, values in zip(items, paths):
        judged = _judged_paths(values, roots)
        if judged is not None and all(_gone(path, seen) for path in judged):
            gone.append(item['id'])
    return gone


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
    items, metrics, errors, _ = _collection_entry(libraries)
    return items, metrics, errors


def _collection_entry(libraries):
    mappings = tuple(media.list_path_mappings())
    if not _cache_available():
        items, errors, paths = _build_collection(libraries, mappings)
        return items, task_store.catalog_metrics(), errors, paths
    signature = _signature(libraries, mappings)
    with _COLLECTION_LOCK:
        entry = _COLLECTION_CACHE.get(signature)
        _COLLECTION_STATS['hit' if entry is not None else 'miss'] += 1
        if entry is not None:
            _COLLECTION_CACHE.move_to_end(signature)
    if entry is not None:
        if not _missing_films(entry[0], entry[2]):
            return (entry[0], task_store.catalog_metrics(), entry[1], entry[2])
        # A video disappeared: rebuild so the record is deleted exactly once.
        with _COLLECTION_LOCK:
            _COLLECTION_CACHE.pop(signature, None)
    return _build_shared_collection(libraries, mappings, signature)


def _build_shared_collection(libraries, mappings, signature):
    """One build per signature: concurrent identical requests wait for the first."""
    with _COLLECTION_LOCK:
        entry = _COLLECTION_CACHE.get(signature)
        if entry is not None:
            return (entry[0], task_store.catalog_metrics(), entry[1], entry[2])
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
            return (entry[0], task_store.catalog_metrics(), entry[1], entry[2])
        built = _build_collection(libraries, mappings)
        return (built[0], task_store.catalog_metrics(), built[1], built[2])
    try:
        result = _build_collection(libraries, mappings)
        # Deleting vanished records during the build changes the revision again.
        stored = _signature(libraries, mappings)
        with _COLLECTION_LOCK:
            _COLLECTION_CACHE[stored] = result
            _COLLECTION_CACHE.move_to_end(stored)
            while len(_COLLECTION_CACHE) > _COLLECTION_CACHE_CAPACITY:
                _COLLECTION_CACHE.popitem(last=False)
            if stored != signature:
                _COLLECTION_CACHE.pop(signature, None)
        return (result[0], task_store.catalog_metrics(), result[1], result[2])
    finally:
        with _COLLECTION_LOCK:
            _COLLECTION_BUILDING.pop(signature, None)
        waiting.set()


def _build_collection(libraries, mappings):
    with _COLLECTION_LOCK:
        _COLLECTION_STATS['build'] += 1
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
    return items, errors, paths


def overview_groups(by, offset, limit, query, libraries, actress_scope='existing', group=''):
    items, metrics, errors = _collection(libraries)
    names = {lib['key']: lib['name'] for lib in libraries}
    groups = {lib['key']: {'key': lib['key'], 'name': lib['name'], 'count': 0, 'covers': []} for lib in libraries} if by == 'library' else {}
    everything = {'count': len(items), 'covers': []}
    for item in items:
        cover = task_store._cover_ref(item) if item.get('cover_count') else None
        if cover and len(everything['covers']) < 9:
            everything['covers'].append(cover)
        for key in _keys(item, by, libraries):
            entry = groups.setdefault(key, task_store.group_entry(by, key, names))
            entry['count'] += 1
            if cover and len(entry['covers']) < 9:
                entry['covers'].append(cover)
    if by == 'actress':
        for portrait in avatar_directory().values():
            if portrait.get('source') != 'gfriends':
                continue
            name = str(portrait.get('name') or '').strip()
            if not name:
                continue
            if actress_scope == 'all':
                groups.setdefault(name, {'key': name, 'name': name, 'count': 0, 'covers': []})
            if name in groups:
                groups[name]['avatar_id'] = portrait['id']
    values = list(groups.values()) if by != 'all' else []
    if by == 'year':
        values.sort(key=lambda group: group['key'], reverse=True)
    elif by != 'library':
        values.sort(key=lambda group: (not group['key'], -group['count'], group['name'].casefold(),
                                       str(group.get('producer') or '').casefold()))
    if group:
        key = series_prefix(group) if by == 'series' else group
        values = [value for value in values if key and value['key'] == key]
    if query:
        values = [group for group in values if query.casefold() in group['name'].casefold()]
    total = len(values)
    offset = min(offset, max(0, ((total - 1) // limit) * limit))
    return {'by': by, 'groups': values[offset:offset + limit], 'total': total, 'offset': offset, 'limit': limit,
            'all': everything, 'metrics': metrics, 'warnings': errors, 'libraries_available': bool(libraries)}


def overview_page(limit, offset, libraries, group_by='', group='', query='', sort='created_at', direction='desc',
                  collection=''):
    items, metrics, errors = _collection(libraries)
    # The shared collection is read-only, so ordering and enriched pages use its copies.
    items = list(items)
    if group_by:
        key = series_prefix(group) if group_by == 'series' else group
        items = [item for item in items if key and key in _keys(item, group_by, libraries)]
    if query:
        needle = query.casefold()
        items = [item for item in items if needle in ' '.join(str(value) for value in [
            item.get('input_directory'), item.get('title'), item.get('progress', {}).get('metadata')]).casefold()]
    if sort == 'publish_date':
        items.sort(key=lambda item: str(item.get('progress', {}).get('metadata', {}).get('publish_date') or ''),
                   reverse=direction != 'asc')
    else:
        # Entry order is the persisted first library record; a re-scrape only
        # updates metadata. Undated histories keep a stable, evidence-based order
        # after every dated film instead of following the newest task.
        descending = direction != 'asc'

        def order(item):
            recorded = timestamp(item.get('added_at')) if sort != 'updated_at' else timestamp(item.get('updated_at'))
            known = recorded is not None
            stamp = recorded if known else (item.get('_first_at') if sort != 'updated_at' else None)
            if stamp is None:
                return (2, 0.0, str(item.get('id') or ''))
            return (0 if known else 1, -stamp if descending else stamp, str(item.get('id') or ''))

        items.sort(key=order)
    # A collection filter needs every candidate judged; the unfiltered path judges
    # only the visible page so a large remote library stays a single cheap read.
    from .collection import enrich_items
    if collection:
        items = [dict(item) for item in items]
        enrich_items(items)
        items = [item for item in items if item.get('collection', {}).get('state') == collection]
    total = len(items)
    offset = min(offset, max(0, ((total - 1) // limit) * limit))
    page = []
    for item in items[offset:offset + limit]:
        entry = dict(item)
        entry.pop('_first_at', None)
        entry.pop('_video_paths', None)
        entry.pop('_original_paths', None)
        page.append(entry)
    if not collection:
        enrich_items(page)
    return {'items': page, 'total': total, 'limit': limit, 'offset': offset, 'metrics': metrics, 'warnings': errors,
            'collection_rules': _collection_rules()}


def _collection_rules():
    from .collection import rules_public

    return rules_public()
