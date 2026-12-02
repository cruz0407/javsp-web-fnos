"""Shared subscriptions, persisted in the JavSP data directory."""
from concurrent.futures import ThreadPoolExecutor
import json
import logging
from threading import RLock
import time
from uuid import uuid4

from . import storage
from .discovery import SourceError, utc_time

CHECK_INTERVAL = 6 * 3600
logger = logging.getLogger(__name__)


class Subscriptions:
    def __init__(self, path, catalog, *, clock=time.time):
        self.path = path
        self.catalog = catalog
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

    def _refresh(self, selected):
        try:
            for key, row in selected.items():
                with self.lock:
                    current = self._read().get(key)
                    if not current or current['paused']:
                        continue
                try:
                    if row['kind'] == 'actor':
                        _, found = self.catalog.actor(row['value'])
                    else:
                        found = self.catalog.film(row['value'])
                except SourceError as exc:
                    changes = {'last_result': 'error', 'last_error': str(exc)}
                else:
                    items = {item['code']: item for item in row['items']}
                    items.update((item['code'], item) for item in found)
                    changes = {'items': sorted(items.values(), key=lambda item: (item['released_at'], item['code']), reverse=True),
                               'last_result': 'ok' if found else 'empty', 'last_error': ''}
                with self.lock:
                    records = self._read()
                    current = records.get(key)
                    if current is not None:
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
    return {**{key: value for key, value in row.items() if key not in ('items', 'last_checked')},
            'last_checked_at': utc_time(checked) if checked is not None else None,
            'refreshing': row['id'] in pending,
            'items': [inventory.mark(item) for item in row['items']]}
