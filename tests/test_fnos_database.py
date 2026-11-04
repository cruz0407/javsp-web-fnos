import sqlite3
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch
from contextlib import contextmanager

from fastapi import FastAPI
from fastapi.testclient import TestClient

from javsp_web import fnos_bridge_api, storage
from javsp_web.auth import current_user
from javsp_web.fnos_bridge.config import BridgeSettings
from javsp_web.fnos_bridge.manager import BridgeManager


@contextmanager
def connection(path):
    conn = sqlite3.connect(path)
    try:
        with conn:
            yield conn
    finally:
        conn.close()


class DatabaseEditorTests(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.path = self.root / 'trim.db'
        with connection(self.path) as conn:
            conn.executescript('''
                CREATE TABLE item (guid TEXT PRIMARY KEY, title TEXT, overview TEXT, path TEXT, runtime INTEGER, adult INTEGER, update_time INTEGER);
                CREATE TABLE person (guid TEXT, name TEXT, original_name TEXT);
                CREATE TABLE item_person (item_guid TEXT, person_guid TEXT);
                CREATE TABLE "odd\"table" ("odd\"column" TEXT, binary BLOB);
                INSERT INTO item VALUES ('a','Alpha',NULL,'/nas/a.mp4',90,0,1),('b','Beta','','/nas/b.mp4',120,1,1);
                INSERT INTO person VALUES ('p','Actor',NULL),('duplicate','one',NULL),('duplicate','two',NULL);
                INSERT INTO "odd\"table" VALUES ('100%_value',x'00ff');
            '''.replace('odd"table', 'odd""table').replace('odd"column', 'odd""column'))
        self.manager = BridgeManager()
        self.manager._settings = BridgeSettings(trim_db=str(self.path), backup_db=False)
        self.enterContext(patch.object(storage, 'DATA_DIR', self.root / 'app'))
        self.enterContext(patch.object(fnos_bridge_api, 'manager', self.manager))
        app = FastAPI()
        app.include_router(fnos_bridge_api.router)
        app.dependency_overrides[current_user] = lambda: {'username':'test', 'role':'admin'}
        self.app = app
        self.client = TestClient(app)

    def record(self, key='a', table='item'):
        response = self.client.get('/api/fnos-bridge/database/record', params={'table':table, 'key':key})
        self.assertEqual(response.status_code, 200, response.text)
        return response.json()

    def save(self, changes, record=None, table='item', key='a'):
        record = record or self.record(key, table)
        return self.client.patch('/api/fnos-bridge/database/record', json={'table':table,'key':key,'revision':record['revision'],'changes':changes})

    def test_tables_real_schema_and_search_paging_sort(self):
        response = self.client.get('/api/fnos-bridge/database/tables')
        self.assertEqual(response.status_code, 200)
        self.assertIn('item_person', [t['name'] for t in response.json()['tables']])
        params = {'table':'item','limit':1,'sort':'title','direction':'desc'}
        first = self.client.get('/api/fnos-bridge/database/rows',params=params).json()
        self.assertEqual(first['total'],2)
        self.assertEqual(first['rows'][0]['values']['title'],'Beta')
        second = self.client.get('/api/fnos-bridge/database/rows',params={**params,'offset':1}).json()
        self.assertEqual(second['rows'][0]['values']['title'],'Alpha')
        result = self.client.get('/api/fnos-bridge/database/rows',params={'table':'item','q':'Alpha'}).json()
        self.assertEqual(result['total'],1)

    def test_admin_and_auth_required(self):
        self.app.dependency_overrides[current_user] = lambda:{'username':'operator','role':'operator'}
        for method,path in [('get','tables'),('get','rows?table=item'),('get','record?table=item&key=a'),('patch','record')]:
            self.assertEqual(getattr(self.client,method)('/api/fnos-bridge/database/'+path).status_code,403)
        self.app.dependency_overrides.clear()
        self.assertEqual(self.client.get('/api/fnos-bridge/database/tables').status_code,401)

    def test_save_forces_backup_and_preserves_other_fields(self):
        result = self.save({'title':'Edited','overview':'','runtime':100})
        self.assertEqual(result.status_code,200,result.text)
        self.assertTrue(result.json()['backup'])
        with connection(self.path) as conn:
            self.assertEqual(conn.execute("SELECT title,overview,runtime,path FROM item WHERE guid='a'").fetchone(),('Edited','',100,'/nas/a.mp4'))
        backup = Path(result.json()['backup'])
        with connection(backup) as conn:
            self.assertEqual(conn.execute("SELECT title,overview FROM item WHERE guid='a'").fetchone(),('Alpha',None))
        self.assertTrue(any('item' in line and 'title' in line for line in self.manager.logs()))

    def test_stale_and_database_switch_rejected(self):
        original = self.record()
        with connection(self.path) as conn:
            conn.execute("UPDATE item SET title='External change' WHERE guid='a'")
        self.assertEqual(self.save({'title':'Lost update'},original).status_code,409)
        other = self.root/'other.db'
        with connection(self.path) as source, connection(other) as target:
            source.backup(target)
        fresh = self.record()
        self.manager._settings.trim_db = str(other)
        self.assertEqual(self.save({'title':'Wrong database'},fresh).status_code,409)

    def test_forbidden_and_invalid_fields_are_atomic(self):
        for changes in [{'title':'No','path':'elsewhere'},{'guid':'changed'},{'runtime':-1},{'runtime':'NaN'},{'adult':2},{'unknown':1}]:
            response=self.save(changes)
            self.assertEqual(response.status_code,400,response.text)
        self.assertEqual(self.record()['values']['title'],'Alpha')
        self.assertEqual(list((self.root/'app').glob('**/*.bak')),[])

    def test_ambiguous_guid_and_readonly_tables(self):
        self.assertEqual(self.client.get('/api/fnos-bridge/database/record?table=person&key=duplicate').status_code,409)
        response = self.client.get('/api/fnos-bridge/database/rows?table=item_person')
        self.assertEqual(response.status_code,200)
        self.assertFalse(response.json()['editable'])
        self.assertEqual(self.save({'item_guid':'new'}, {'revision':'x'},table='item_person').status_code,400)

    def test_schema_names_literal_search_and_blob(self):
        response = self.client.get('/api/fnos-bridge/database/rows',params={'table':'odd"table','q':'%_'})
        self.assertEqual(response.status_code,200,response.text)
        self.assertEqual(response.json()['total'],1)
        self.assertIn('BLOB',response.json()['rows'][0]['values']['binary'])
        self.assertEqual(self.client.get('/api/fnos-bridge/database/rows',params={'table':'item; DROP TABLE item;'}).status_code,400)
        self.assertEqual(self.client.get('/api/fnos-bridge/database/rows',params={'table':'item','sort':'title;DROP'}).status_code,400)

    def test_sync_and_backup_failure_block_writes(self):
        original=self.record()
        self.manager._syncing=True
        self.assertEqual(self.save({'title':'No'},original).status_code,409)
        self.manager._syncing=False
        from javsp_web.fnos_bridge import database
        with patch.object(database,'backup_database',side_effect=OSError('disk full')):
            response=self.save({'title':'No'},original)
        self.assertEqual(response.status_code,503,response.text)
        self.assertEqual(self.record()['values']['title'],'Alpha')

    def test_missing_file_not_created_and_noop_no_backup(self):
        response=self.save({'title':'Alpha'})
        self.assertEqual(response.status_code,200,response.text)
        self.assertIsNone(response.json()['backup'])
        missing=self.root/'absent.db'
        self.manager._settings.trim_db=str(missing)
        self.assertEqual(self.client.get('/api/fnos-bridge/database/tables').status_code,400)
        self.assertFalse(missing.exists())

    def test_wal_backup_and_null_roundtrip(self):
        with connection(self.path) as conn:
            conn.execute('PRAGMA journal_mode=WAL')
            conn.execute("UPDATE item SET title='WAL title' WHERE guid='a'")
            conn.commit()
            result=self.save({'overview':None,'title':'After WAL'})
            self.assertEqual(result.status_code,200,result.text)
            with connection(result.json()['backup']) as backup:
                self.assertEqual(backup.execute("SELECT title FROM item WHERE guid='a'").fetchone()[0],'WAL title')

    def test_oversized_and_blob_metadata_are_not_editable_truncated_originals(self):
        with connection(self.path) as conn:
            conn.execute("UPDATE item SET overview=?,title=? WHERE guid='a'",('x'*100001,b'opaque'))
        result=self.record()
        columns={c['name']:c for c in result['columns']}
        self.assertFalse(columns['overview']['editable'])
        self.assertFalse(columns['title']['editable'])
        self.assertTrue(columns['runtime']['editable'])

if __name__ == '__main__':
    unittest.main()
