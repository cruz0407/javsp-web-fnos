import unittest
from unittest.mock import patch
import test_fnos_database as fixtures

connection = fixtures.connection


class DatabaseDeleteTests(unittest.TestCase):
    setUp = fixtures.DatabaseEditorTests.setUp

    def preview(self,table='item',key='a'):
        result=self.client.get('/api/fnos-bridge/database/delete-preview',params={'table':table,'key':key})
        self.assertEqual(result.status_code,200,result.text)
        return result.json()

    def remove(self,plan):
        return self.client.request('DELETE','/api/fnos-bridge/database/record',json={k:plan[k] for k in ('table','key','revision')})

    def seed_relations(self):
        with connection(self.path) as conn:
            conn.execute('CREATE TABLE item_tag (item_guid TEXT, tag TEXT)')
            conn.executescript("INSERT INTO item_person VALUES ('a','p'),('b','p'); INSERT INTO item_tag VALUES ('a','tag-a'),('b','tag-b');")

    def test_deletes_only_target_and_its_links_and_keeps_media_and_backup(self):
        self.seed_relations()
        files=[self.root/name for name in ('a.mp4','a.nfo','poster.jpg')]
        for f in files:f.write_bytes(b'original')
        plan=self.preview()
        self.assertTrue(plan['allowed'])
        self.assertEqual(sum(r['count'] for r in plan['related']),2)
        result=self.remove(plan)
        self.assertEqual(result.status_code,200,result.text)
        with connection(self.path) as conn:
            self.assertEqual(conn.execute('SELECT guid FROM item').fetchall(),[('b',)])
            self.assertEqual(conn.execute('SELECT * FROM item_person').fetchall(),[('b','p')])
            self.assertEqual(conn.execute('SELECT * FROM item_tag').fetchall(),[('b','tag-b')])
            self.assertEqual(conn.execute("SELECT name FROM person WHERE guid='p'").fetchone(),('Actor',))
        with connection(result.json()['backup']) as conn:
            self.assertEqual(conn.execute('SELECT COUNT(*) FROM item').fetchone()[0],2)
            self.assertEqual(conn.execute('SELECT COUNT(*) FROM item_person').fetchone()[0],2)
        self.assertTrue(all(f.read_bytes()==b'original' for f in files))

    def test_person_removes_links_but_preserves_movies(self):
        self.seed_relations()
        result=self.remove(self.preview('person','p'))
        self.assertEqual(result.status_code,200,result.text)
        with connection(self.path) as conn:
            self.assertEqual(conn.execute('SELECT COUNT(*) FROM item').fetchone()[0],2)
            self.assertEqual(conn.execute('SELECT COUNT(*) FROM item_person').fetchone()[0],0)

    def test_relation_change_and_row_change_are_conflicts(self):
        self.seed_relations()
        plan=self.preview()
        with connection(self.path) as conn:conn.execute("UPDATE item_tag SET tag='different' WHERE item_guid='a'")
        self.assertEqual(self.remove(plan).status_code,409)
        plan=self.preview()
        with connection(self.path) as conn:conn.execute("UPDATE item SET title='external' WHERE guid='a'")
        self.assertEqual(self.remove(plan).status_code,409)

    def test_unknown_references_and_child_items_block_deletion(self):
        with connection(self.path) as conn:
            conn.executescript("CREATE TABLE watch_state (item_guid TEXT); INSERT INTO watch_state VALUES ('a'); ALTER TABLE item ADD COLUMN parent_guid TEXT; UPDATE item SET parent_guid='b' WHERE guid='a';")
        plan=self.preview()
        self.assertFalse(plan['allowed'])
        self.assertIn('watch_state',str(plan['blocked']))
        self.assertEqual(self.remove(plan).status_code,409)
        parent=self.preview(key='b')
        self.assertFalse(parent['allowed'])

    def test_declared_foreign_key_to_unknown_column_and_delete_trigger_block(self):
        with connection(self.path) as conn:
            conn.executescript("CREATE TABLE extra (ref TEXT REFERENCES item(guid) ON DELETE CASCADE); INSERT INTO extra VALUES ('a');")
        self.assertFalse(self.preview()['allowed'])
        with connection(self.path) as conn:
            conn.executescript("DELETE FROM extra; CREATE TRIGGER dangerous_delete AFTER DELETE ON item BEGIN DELETE FROM person; END;")
        self.assertFalse(self.preview()['allowed'])
        self.assertEqual(self.remove(self.preview()).status_code,409)

    def test_backup_failure_sync_and_admin_protection(self):
        from javsp_web.fnos_bridge import database
        from javsp_web.auth import current_user
        plan=self.preview()
        self.manager._syncing=True
        self.assertEqual(self.remove(plan).status_code,409)
        self.manager._syncing=False
        with patch.object(database,'backup_database',side_effect=OSError('disk full')):
            self.assertEqual(self.remove(plan).status_code,503)
        with connection(self.path) as conn:self.assertEqual(conn.execute('SELECT COUNT(*) FROM item').fetchone()[0],2)
        self.app.dependency_overrides[current_user]=lambda:{'username':'operator','role':'operator'}
        self.assertEqual(self.remove(plan).status_code,403)
        self.assertEqual(self.client.get('/api/fnos-bridge/database/delete-preview?table=item&key=a').status_code,403)

    def test_known_links_with_foreign_keys_are_cleaned_in_transaction(self):
        with connection(self.path) as conn:
            conn.executescript("DROP TABLE item_person; CREATE TABLE item_person (item_guid TEXT REFERENCES item(guid),person_guid TEXT); INSERT INTO item_person VALUES ('a','p'),('b','p');")
        result=self.remove(self.preview())
        self.assertEqual(result.status_code,200,result.text)
        with connection(self.path) as conn:self.assertEqual(conn.execute('PRAGMA foreign_key_check').fetchall(),[])

    def test_readonly_table_and_duplicate_guid_never_delete(self):
        self.assertEqual(self.client.get('/api/fnos-bridge/database/delete-preview?table=item_person&key=a').status_code,400)
        self.assertEqual(self.client.get('/api/fnos-bridge/database/delete-preview?table=person&key=duplicate').status_code,409)

if __name__=='__main__':unittest.main()
