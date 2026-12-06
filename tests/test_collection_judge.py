import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from javsp_web import collection, library, media, storage, task_store, tasks, artwork


def metadata_event(dvdid=None, duration=None, tags=None, title='fixture'):
    metadata = {'title': title}
    if dvdid:
        metadata['dvdid'] = dvdid
    if duration is not None:
        metadata['duration'] = duration
    if tags:
        metadata['genre'] = tags
    return 'JAVSP_PROGRESS ' + json.dumps({'stage': 'metadata', **metadata}, ensure_ascii=False)


class CollectionRuleTests(unittest.TestCase):
    def test_upstream_default_rules_and_boundaries(self):
        self.assertEqual(collection.evaluate({'duration': '300'})['state'], collection.COLLECTION)
        self.assertEqual(collection.evaluate({'duration': 299})['state'], collection.NOT_COLLECTION)
        self.assertEqual(collection.evaluate({'dvdid': 'OFJE-546', 'duration': 60})['rule'], 'number_prefix')
        self.assertEqual(collection.evaluate({'dvdid': 'cjob-001'})['rule'], 'number_prefix')
        self.assertEqual(collection.evaluate({'dvdid': 'abc-123', 'duration': '1:30'})['state'], collection.NOT_COLLECTION)
        self.assertEqual(collection.evaluate({})['state'], collection.UNJUDGED)
        self.assertEqual(collection.RULES.public(), {
            'duration_threshold_minutes': 300,
            'number_features': ['OFJE', 'DVAJ', 'CJOB', 'REBD'],
            'suffix_number_features': [],
            'tag_names': [],
        })

    def test_suffix_and_tag_rules_are_normalized_exact_matches(self):
        rules = collection.Rules(suffix_number_features=('-V',), tag_names=('VR', '4時間以上作品'))
        self.assertEqual(collection.evaluate({'dvdid': 'STAR-600-V'}, rules)['rule'], 'number_suffix')
        self.assertEqual(collection.evaluate({'dvdid': 'STAR-600-v'}, rules)['state'], collection.COLLECTION)
        self.assertEqual(collection.evaluate({'dvdid': 'ABC-1', 'tags': [' vr ']}, rules)['rule'], 'tag')
        self.assertEqual(collection.evaluate({'dvdid': 'ABC-1', 'genre': ['剧情', '4時間以上作品']}, rules)['state'], collection.COLLECTION)
        self.assertEqual(collection.evaluate({'dvdid': 'ABC-1', 'tags': ['VR2']}, rules)['state'], collection.NOT_COLLECTION)


class CollectionStorageTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.folder = Path(self.temp.name)
        old = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(old):
                self.enterContext(patch.object(storage, name, self.folder / value.relative_to(old)))
        self.enterContext(patch.object(tasks, 'DATA_DIR', self.folder))
        self.enterContext(patch.object(tasks, '_TASK_COVERS_DIR', self.folder / 'task-covers'))
        self.enterContext(patch.object(tasks, '_logs', {}))
        self.enterContext(patch.object(artwork, 'DATA_DIR', self.folder))
        self.enterContext(patch.object(media, 'catalog_movies', return_value=([], [])))
        self.enterContext(patch('javsp_web.fnos_bridge.manager.manager.settings',
                                return_value=SimpleNamespace(media_dirs=[])))

    def item(self, task_id, number='ABC-001', duration=120, tags=None, folder=None):
        folder = Path(folder or self.folder / task_id)
        folder.mkdir(parents=True, exist_ok=True)
        video = folder / f'{number}.mp4'
        video.write_bytes(b'fixture')
        return {
            'id': task_id, 'created_at': '2026-12-01T00:00:00+00:00', 'status': 'succeeded',
            'input_directory': str(video), 'file_name': video.name, 'size_bytes': 1,
            'file_organizer': {'organized_files': [str(video)]},
            'log_tail': [metadata_event(number, duration, tags, task_id),
                         'JAVSP_PROGRESS ' + json.dumps({'stage': 'output', 'save_dir': str(folder)})],
        }

    def page(self, **kwargs):
        return library.overview_page(24, 0, [], **kwargs)

    def test_old_records_are_judged_lazily_and_never_rewrite_metadata(self):
        task_store.upsert(self.item('collection', duration=420))
        task_store.upsert(self.item('short', duration=118))
        task_store.upsert(self.item('unknown', number=None, duration=None))
        before = task_store.catalog_detail('collection')
        with task_store.connection() as db:
            self.assertEqual(db.execute('SELECT count(*) FROM film_collection').fetchone()[0], 0)
        result = self.page()
        states = {item['id']: item['collection']['state'] for item in result['items']}
        self.assertEqual(states, {'collection': 'collection', 'short': 'not_collection', 'unknown': 'unjudged'})
        after = task_store.catalog_detail('collection')
        self.assertEqual(before['progress']['metadata'], after['progress']['metadata'])
        self.assertNotIn('collection', before)
        self.assertEqual(self.page()['total'], 3)

    def test_collection_filter_preserves_pagination(self):
        task_store.upsert(self.item('a-collection', duration=420))
        task_store.upsert(self.item('b-collection', number='OFJE-546', duration=60))
        task_store.upsert(self.item('c-short', duration=118))
        page = library.overview_page(1, 0, [], collection='collection')
        second = library.overview_page(1, 1, [], collection='collection')
        self.assertEqual((page['total'], len(page['items']), second['total'], len(second['items'])), (2, 1, 2, 1))
        self.assertEqual({page['items'][0]['id'], second['items'][0]['id']}, {'a-collection', 'b-collection'})
        self.assertEqual(library.overview_page(24, 0, [], collection='not_collection')['total'], 1)
        self.assertEqual(library.overview_page(24, 0, [], collection='unjudged')['total'], 0)

    def test_manual_decision_survives_rescrape_recompute_and_restore(self):
        task_store.upsert(self.item('first', duration=118))
        item = self.page()['items'][0]
        self.assertEqual(item['collection']['state'], collection.NOT_COLLECTION)
        manual = collection.set_manual(item, collection.COLLECTION)
        self.assertEqual((manual['state'], manual['source'], manual['manual']), ('collection', 'manual', 'collection'))
        # A re-scrape creates a new task ID in the same output folder.
        task_store.upsert(self.item('second', duration=118, folder=self.folder / 'first'))
        rescraped = next(row for row in self.page()['items'] if row['id'] == 'second')
        self.assertEqual((rescraped['collection']['state'], rescraped['collection']['source']), ('collection', 'manual'))
        self.assertEqual(collection.recompute_all(), 2)
        rescraped = next(row for row in self.page()['items'] if row['id'] == 'second')
        self.assertEqual((rescraped['collection']['state'], rescraped['collection']['source']), ('collection', 'manual'))
        restored = collection.set_manual(rescraped, None)
        self.assertEqual((restored['state'], restored['source'], restored['manual']), ('not_collection', 'auto', None))

    def test_tag_only_rule_uses_configured_names_and_records_rule(self):
        task_store.upsert(self.item('tag-only', number='ABC-777', duration=118, tags=['剧情', 'VR 合集']))
        initial = self.page()['items'][0]['collection']
        self.assertEqual((initial['state'], initial['rule']), (collection.NOT_COLLECTION, 'duration'))
        rules = collection.save_rules({'tag_names': [' VR 合集 ']})
        self.assertEqual(rules.tag_names, ('VR 合集',))
        collection.recompute_all()
        judged = self.page()['items'][0]['collection']
        self.assertEqual((judged['state'], judged['source'], judged['rule']), (collection.COLLECTION, 'auto', 'tag'))
        self.assertEqual(judged['auto']['state'], collection.COLLECTION)
        self.assertIn('标签命中 vr 合集', judged['reason'])
        with task_store.connection() as db:
            row = db.execute("SELECT auto_state,auto_rule FROM film_collection").fetchone()
        self.assertEqual(tuple(row), ('collection', 'tag'))
        # The rules file is durable; a cold cache still loads the configured tag.
        collection._RULES_CACHE = None
        self.assertEqual(collection.load_rules().tag_names, ('VR 合集',))

    def test_manual_not_collection_survives_recompute_reindex_and_restart(self):
        task_store.upsert(self.item('manual', duration=400))
        item = self.page()['items'][0]
        self.assertEqual(item['collection']['state'], collection.COLLECTION)
        collection.set_manual(item, collection.NOT_COLLECTION)
        indexed = self.item('indexed-manual', duration=400, folder=self.folder / 'manual')
        indexed['progress'] = {'metadata': {'dvdid': 'ABC-001', 'duration': 400},
                               'output': {'save_dir': str(self.folder / 'manual')}}
        self.assertEqual(collection.film_key(indexed), collection.film_key(item))
        self.assertEqual(collection.enrich_items([indexed])[0]['collection']['state'], collection.NOT_COLLECTION)
        collection.recompute_items([indexed])
        self.assertEqual(self.page()['items'][0]['collection']['state'], collection.NOT_COLLECTION)
        # New rules and a full recompute still keep the manual decision.
        collection.save_rules({'duration_threshold_minutes': 500, 'number_features': []})
        self.assertEqual(collection.recompute_all(), 1)
        after_rules = self.page()['items'][0]['collection']
        self.assertEqual((after_rules['state'], after_rules['source']), (collection.NOT_COLLECTION, 'manual'))
        # A separate process reads the persisted SQLite row, proving restart persistence.
        db_path = self.folder / 'tasks.db'
        code = ("import sqlite3,sys;"
                "print(sqlite3.connect(sys.argv[1]).execute("
                "'SELECT manual_state FROM film_collection').fetchone()[0])")
        output = subprocess.check_output([sys.executable, '-c', code, str(db_path)], text=True).strip()
        self.assertEqual(output, collection.NOT_COLLECTION)

    def test_automatic_judgment_updates_only_automatic_fields(self):
        task_store.upsert(self.item('first', duration=118))
        item = self.page()['items'][0]
        collection.set_manual(item, collection.COLLECTION)
        # Recompute must not touch the manual decision, even when metadata changes.
        changed = dict(item, progress={**item['progress'], 'metadata': {'dvdid': 'ABC-001', 'duration': 400}})
        collection.recompute_items([changed])
        current = self.page()['items'][0]['collection']
        self.assertEqual((current['state'], current['source'], current['manual']), ('collection', 'manual', 'collection'))
        self.assertEqual(current['auto']['state'], 'collection')
        self.assertEqual(current['auto']['reason'], '时长 400 分钟 ≥ 300 分钟')


class CollectionApiTests(unittest.TestCase):
    setUp = CollectionStorageTests.setUp
    item = CollectionStorageTests.item

    def client(self, role='operator'):
        from fastapi.testclient import TestClient
        with patch('threading.Thread.start'):
            from javsp_web import server
        self.server = server
        self.enterContext(patch.dict(server.app.dependency_overrides,
                                     {server.current_user: lambda: {'username': 'test', 'role': role}}))
        client = TestClient(server.app)
        self.addCleanup(client.close)
        return client

    def test_anonymous_requests_are_rejected(self):
        from fastapi.testclient import TestClient
        with patch('threading.Thread.start'):
            from javsp_web import server
        task_store.upsert(self.item('first', duration=118))
        with TestClient(server.app) as anonymous:
            self.assertEqual(anonymous.put('/api/tasks/first/collection', json={'manual': 'collection'}).status_code, 401)
            self.assertEqual(anonymous.post('/api/tasks/first/collection/recompute').status_code, 401)
            self.assertEqual(anonymous.post('/api/library/collection/recompute').status_code, 401)
            self.assertEqual(anonymous.get('/api/library/collection/rules').status_code, 401)

    def test_operators_can_mark_override_and_restore(self):
        task_store.upsert(self.item('first', duration=118))
        client = self.client('operator')
        detail = client.get('/api/tasks/first').json()
        self.assertEqual(detail['collection']['state'], 'not_collection')
        response = client.put('/api/tasks/first/collection', json={'manual': 'collection'})
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json()['collection']['source'], 'manual')
        self.assertEqual(client.get('/api/tasks/first').json()['collection']['state'], 'collection')
        self.assertEqual(client.post('/api/tasks/first/collection/recompute').json()['collection']['state'], 'collection')
        self.assertEqual(client.post('/api/library/collection/recompute').json()['updated'], 1)
        self.assertEqual(client.put('/api/tasks/first/collection', json={'manual': None}).json()['collection']['source'], 'auto')
        self.assertEqual(client.put('/api/tasks/first/collection', json={'manual': 'bad'}).status_code, 422)
        self.assertEqual(client.put('/api/tasks/missing/collection', json={'manual': 'collection'}).status_code, 404)
        self.assertEqual(client.get('/api/library/collection/rules').json()['duration_threshold_minutes'], 300)

    def test_admin_saves_tag_rules_and_tag_only_film_is_collection(self):
        task_store.upsert(self.item('tag-only', number='ABC-777', duration=118, tags=['剧情', 'VR 合集']))
        client = self.client('admin')
        self.assertEqual(client.get('/api/tasks/tag-only').json()['collection']['state'], 'not_collection')
        response = client.put('/api/library/collection/rules', json={'tag_names': ['VR 合集']})
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json()['rules']['tag_names'], ['VR 合集'])
        self.assertEqual(client.get('/api/library/collection/rules').json()['tag_names'], ['VR 合集'])
        judged = client.post('/api/tasks/tag-only/collection/recompute').json()['collection']
        self.assertEqual((judged['state'], judged['rule']), ('collection', 'tag'))
        detail = client.get('/api/tasks/tag-only').json()['collection']
        self.assertEqual((detail['state'], detail['auto']['rule']), ('collection', 'tag'))
        self.assertEqual(client.put('/api/library/collection/rules', json={'tag_names': ['']}).status_code, 200)
        self.assertEqual(client.put('/api/library/collection/rules', json={'duration_threshold_minutes': 0}).status_code, 422)
        self.assertEqual(client.put('/api/library/collection/rules', json={'tag_names': ['x' * 201]}).status_code, 400)
        self.assertEqual(client.get('/api/library/collection/rules').json()['tag_names'], [])

    def test_operator_cannot_update_collection_rules(self):
        client = self.client('operator')
        self.assertEqual(client.get('/api/library/collection/rules').status_code, 200)
        self.assertEqual(client.put('/api/library/collection/rules', json={'tag_names': ['VR']}).status_code, 403)

    def test_library_filter_parameter_is_typed_and_filtered(self):
        task_store.upsert(self.item('collection', duration=420))
        task_store.upsert(self.item('short', duration=118))
        client = self.client()
        page = client.get('/api/tasks', params={'view': 'overview', 'collection': 'collection'}).json()
        self.assertEqual([item['id'] for item in page['items']], ['collection'])
        self.assertEqual(page['collection_rules']['number_features'], ['OFJE', 'DVAJ', 'CJOB', 'REBD'])
        self.assertEqual(client.get('/api/tasks', params={'view': 'overview', 'collection': 'bad'}).status_code, 422)


if __name__ == '__main__':
    unittest.main()
