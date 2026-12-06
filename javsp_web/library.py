"""Overview combines the durable local catalog with bound media libraries."""
import re
import copy
from pathlib import Path
from . import media, task_store
from .series_prefix import series_prefix
from .avatars import avatar_directory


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
    item['library_keys'] = list(dict.fromkeys(item.get('library_keys', []) + movie.get('library_keys', [])))
    reference = movie.get('media_reference')
    if reference:
        item.setdefault('media_reference', reference)
        refs = item.setdefault('media_references', [item['media_reference']])
        if reference not in refs:
            refs.append(reference)


def _available_local_items(items, deleted_ids):
    from .fnos_bridge.manager import manager
    from .scrape_status import VIDEO_EXTENSIONS

    roots = [root for path in manager.settings().media_dirs if (root := Path(path)).is_absolute() and root.is_dir()]
    missing = {}
    for item in items:
        paths = [Path(path) for path in item.pop('_video_paths', []) if path]
        if not paths or any(path.suffix.lower() not in VIDEO_EXTENSIONS or
                            not any(path.is_relative_to(root) for root in roots) for path in paths):
            yield item
            continue
        for path in paths:
            if path not in missing:
                try:
                    path.stat()
                    missing[path] = False
                except FileNotFoundError:
                    missing[path] = True
                except OSError:
                    missing[path] = False
        if not all(missing[path] for path in paths):
            yield item
        else:
            deleted_ids.append(item['id'])


def local_catalog(*, copy_items=False):
    local = task_store.catalog()
    deleted_ids = []
    items = copy.deepcopy(local['items']) if copy_items else local['items']
    items = list(_available_local_items(items, deleted_ids))
    if deleted_ids:
        task_store.delete_catalog_entries(deleted_ids)
    return items, local['metrics']


def _collection(libraries):
    local, metrics = local_catalog(copy_items=True)
    remote, errors = media.catalog_movies()
    items, aliases, histories = [], {}, {}
    recorded = {}
    for item in local:
        if item['id'].startswith('indexed-'):
            recorded.setdefault((_folder(item), _identifier(item)), []).append(item['id'])
    stored = {(_folder(item), _identifier(item)) for item in local if not item['id'].startswith('indexed-')}
    # Repeated scrapes of the same input and preset can rename the output folder
    # after translation. Keep one representative and every task ID/folder alias.
    for item in sorted(local, key=lambda x: (x.get('status') == 'succeeded', str(x.get('created_at') or ''), str(x.get('id') or '')), reverse=True):
        if item['id'].startswith('indexed-') and _identifier(item) and (_folder(item), _identifier(item)) in stored:
            continue
        if not item.get('task_ids'):
            item['task_ids'] = [item['id']]
        if not item['id'].startswith('indexed-') and _identifier(item):
            item['task_ids'] += recorded.get((_folder(item), _identifier(item)), [])
        folder, identifier = _folder(item), _identifier(item)
        source = task_store.normalize_path(item.get('input_directory'))
        key = (source, item.get('preset_id') or item.get('preset_name'), identifier, folder.rsplit('/', 1)[0])
        existing = histories.get(key) if source and folder and identifier else None
        if existing is not None:
            existing['task_ids'] = list(dict.fromkeys(existing.get('task_ids', [existing['id']]) + item.get('task_ids', [item['id']])))
            aliases[existing['id']].add(folder)
        else:
            items.append(item)
            aliases[item['id']] = {folder} if folder else set()
            if source and folder and identifier:
                histories[key] = item
    paths, relative = {}, {}
    by_id = {item['id']: item for item in items}
    for item in items:
        for folder in aliases[item['id']]:
            paths.setdefault(folder, set()).add(item['id'])
            suffix = _mount_relative(folder)
            if suffix and _identifier(item):
                relative.setdefault((_identifier(item), suffix), set()).add(item['id'])
    mappings, seen_remote, occupied = media.list_path_mappings(), {}, {}
    for movie in copy.deepcopy(remote):
        ref = movie.get('media_reference') or {}
        remote_key = (ref.get('server_id'), ref.get('item_id'))
        if all(remote_key) and remote_key in seen_remote:
            _merge_keys(seen_remote[remote_key], movie)
            continue
        folder = _folder(movie)
        matches = set()
        for candidate in media._local_roots(folder, mappings):
            matches.update(paths.get(task_store.normalize_path(candidate), set()))
        if not matches and _identifier(movie):
            matches = relative.get((_identifier(movie), _mount_relative(folder)), set())
        target = by_id[next(iter(matches))] if len(matches) == 1 else None
        if target is not None:
            current = target.get('media_reference') or {}
            slot = (target['id'], ref.get('server_id'), folder)
            if ((current and current.get('server_id') != ref.get('server_id'))
                    or (slot in occupied and occupied[slot] != ref.get('item_id'))
                    or (_identifier(target) and _identifier(movie) and _identifier(target) != _identifier(movie))):
                target = None
        if target is None:
            target = movie
            items.append(target)
        else:
            occupied[slot] = ref.get('item_id')
        _merge_keys(target, movie)
        if all(remote_key):
            seen_remote[remote_key] = target
    return items, metrics, errors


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
    if group_by:
        key = series_prefix(group) if group_by == 'series' else group
        items = [item for item in items if key and key in _keys(item, group_by, libraries)]
    if query:
        needle = query.casefold()
        items = [item for item in items if needle in ' '.join(str(value) for value in [
            item.get('input_directory'), item.get('title'), item.get('progress', {}).get('metadata')]).casefold()]
    items.sort(key=lambda item: str(item.get('progress', {}).get('metadata', {}).get('publish_date') or '') if sort == 'publish_date'
               else str(item.get('created_at') or ''), reverse=direction != 'asc')
    # A collection filter needs every candidate judged; the unfiltered path judges
    # only the visible page so a large remote library stays a single cheap read.
    from .collection import enrich_items
    if collection:
        enrich_items(items)
        items = [item for item in items if item.get('collection', {}).get('state') == collection]
    total = len(items)
    offset = min(offset, max(0, ((total - 1) // limit) * limit))
    page = items[offset:offset + limit]
    if not collection:
        enrich_items(page)
    return {'items': page, 'total': total, 'limit': limit, 'offset': offset, 'metrics': metrics, 'warnings': errors,
            'collection_rules': _collection_rules()}


def _collection_rules():
    from .collection import rules_public

    return rules_public()
