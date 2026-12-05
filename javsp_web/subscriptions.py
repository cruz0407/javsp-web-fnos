"""Shared subscriptions, persisted in the JavSP data directory."""
from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
import json
import logging
from threading import RLock
import time
from uuid import uuid4

from . import storage
from .discovery import SourceError, normalize_code, utc_time
from .sakura_host import PluginError

CHECK_INTERVAL = 6 * 3600
logger = logging.getLogger(__name__)


class Subscriptions:
    def __init__(self, path, catalog, *, clock=time.time, plugin_host=None):
        self.path = path
        self.catalog = catalog
        self.plugin_host = plugin_host
        self.clock = clock
        self.lock = RLock()
        self.queue = ThreadPoolExecutor(max_workers=1, thread_name_prefix='subscription-refresh')
        self._future = None
        self._pending = frozenset()

    def _read(self):
        try:
            return json.loads(self.path.read_text(encoding='utf-8'))
        except FileNotFoundError:
            return {}

    def snapshot(self):
        with self.lock:
            return self._read(), self._pending

    def create(self, kind, value, name, url=''):
        with self.lock:
            records = self._read()
            if any(row['kind'] == kind and row['value'] == value for row in records.values()):
                return None
            row = {'id': uuid4().hex, 'kind': kind, 'value': value, 'name': name, 'source_url': url,
                   'paused': False, 'created_at': utc_time(self.clock()), 'last_checked': None,
                   'last_result': 'unchecked', 'last_error': '', 'items': []}
            records[row['id']] = row
            storage._write_json(self.path, records)
            return row

    def modify(self, subscription_id, *, paused=None):
        with self.lock:
            records = self._read()
            row = records.get(subscription_id)
            if row is None:
                return None
            if paused is None:
                del records[subscription_id]
            else:
                row['paused'] = paused
            storage._write_json(self.path, records)
            return row

    def enqueue(self, *, due_only=False):
        with self.lock:
            if self._future is not None and not self._future.done():
                return self._future
            now = self.clock()
            selected = {key: row for key, row in self._read().items() if not row['paused'] and (
                not due_only or row['last_checked'] is None or now >= row['last_checked'] + CHECK_INTERVAL
            )}
            if not selected:
                return None
            self._pending = frozenset(selected)
            self._future = self.queue.submit(self._refresh, selected)
            return self._future

    def _actor_plugins(self, row):
        if self.plugin_host is None:
            return [], {}, []
        enabled = self.plugin_host.enabled('actor_movies')
        if not enabled:
            return [], {}, []
        # Older records may keep JavDB's comma-separated alias label; the
        # plugin contract expects one unambiguous display name.
        name = row['name'].split(',')[0].split('，')[0].strip() or row['name']
        groups = storage._read_json(self.catalog.alias_file, {})
        matches = [(primary, aliases) for primary, aliases in groups.items() if name == primary or name in aliases]
        aliases = []
        if len(matches) == 1:
            primary, matching = matches[0]
            aliases = list(dict.fromkeys(item for item in (primary, *matching) if item != name))[:128]
        digest = sha256(('javdb:' + row['value']).encode()).digest()
        actor = {'actor_id': int.from_bytes(digest[:7], 'big') or 1, 'name': name, 'alias_names': aliases}
        items, statuses, errors = [], {}, []
        for plugin in enabled:
            try:
                page = self.plugin_host.actor(plugin, actor)
            except PluginError as exc:
                if exc.code != 'empty':
                    errors.append(str(exc))
                continue
            # Store the last consumed cursor with the results for this run. An
            # API 18 cursor cannot be reused in a later invocation.
            statuses[plugin] = {'cursor': page['cursor'], 'pages': page['pages'],
                                'last_success': utc_time(self.clock())}
            for number in page['numbers']:
                code = normalize_code(number)
                if code:
                    items.append({'code': code, 'title': code, 'source': f'sakura.{plugin}',
                                  'source_url': '', 'released_at': '', 'cover': ''})
        return items, statuses, errors

    def _refresh(self, selected):
        try:
            for key, row in selected.items():
                with self.lock:
                    current = self._read().get(key)
                    if not current or current['paused']:
                        continue
                errors, found = [], []
                try:
                    if row['kind'] == 'actor':
                        _, found = self.catalog.actor(row['value'])
                    else:
                        found = self.catalog.film(row['value'])
                except SourceError as exc:
                    errors.append(str(exc))
                items = {item['code']: item for item in row['items']}
                items.update((item['code'], item) for item in found)
                statuses = {}
                if row['kind'] == 'actor':
                    plugin_items, statuses, plugin_errors = self._actor_plugins(row)
                    for item in plugin_items:
                        items.setdefault(item['code'], item)
                    errors.extend(plugin_errors)
                else:
                    plugin_items = []
                changes = {'items': sorted(items.values(), key=lambda item: (item['released_at'], item['code']), reverse=True),
                           'last_result': 'ok' if found or plugin_items else 'error' if errors else 'empty',
                           'last_error': '；'.join(errors)}
                with self.lock:
                    records = self._read()
                    current = records.get(key)
                    if current is not None and not current['paused']:
                        if statuses:
                            current.setdefault('plugin_actor_sync', {}).update(statuses)
                        current.update(changes, last_checked=self.clock())
                        storage._write_json(self.path, records)
                    self._pending = self._pending - {key}
        except (OSError, ValueError):
            logger.exception('无法刷新订阅记录')
            raise
        finally:
            with self.lock:
                self._pending = frozenset()


def public_row(row, inventory, pending):
    checked = row['last_checked']
    return {**{key: value for key, value in row.items() if key not in ('items', 'last_checked', 'plugin_actor_sync')},
            'last_checked_at': utc_time(checked) if checked is not None else None,
            'refreshing': row['id'] in pending,
            'items': [inventory.mark(item) for item in row['items']]}
