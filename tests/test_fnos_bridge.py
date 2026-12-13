"""飞牛同步（内嵌 fnos-nfo-bridge）的单元测试。"""
from __future__ import annotations

import json
import sqlite3
import tempfile
import unittest
from contextlib import closing
from unittest.mock import patch
from pathlib import Path

from javsp_web.fnos_bridge import config as bridge_config
from javsp_web.fnos_bridge.runner import run_once

ITEM_COLUMNS = [
    "guid", "type", "path", "title", "original_title", "sort_title", "overview",
    "runtime", "release_date", "adult", "status", "fetch_status", "nfo_path",
    "content_ratings", "update_time", "posters", "backdrops", "poster_width",
    "poster_height", "poster_type", "poster_height_width_try", "backdrop_width",
    "backdrop_height", "backdrop_height_width_try",
]


def create_db(path: Path) -> None:
    con = sqlite3.connect(path)
    con.execute("CREATE TABLE item (%s)" % ", ".join("%s TEXT" % name for name in ITEM_COLUMNS))
    con.execute("CREATE TABLE person (guid TEXT, lan TEXT, name TEXT, original_name TEXT, know_for_department TEXT, gender TEXT, profile_path TEXT, create_time TEXT, update_time TEXT)")
    con.execute('CREATE TABLE item_person (item_guid TEXT, person_guid TEXT, role TEXT, job TEXT, "order" TEXT, department TEXT)')
    con.execute("CREATE TABLE item_tag (item_guid TEXT, tag TEXT, type TEXT, PRIMARY KEY (item_guid, tag, type))")
    con.commit()
    con.close()


NFO = """<?xml version="1.0" encoding="UTF-8"?>
<movie>
  <title>测试标题</title>
  <originaltitle>TEST TITLE</originaltitle>
  <plot>测试简介</plot>
  <runtime>120</runtime>
  <premiered>2026-01-02</premiered>
  <genre>剧情</genre>
  <actor><name>测试演员</name></actor>
</movie>
"""


class BridgeRunnerTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.media = self.root / "media"
        self.movie = self.media / "ABC-123"
        self.movie.mkdir(parents=True)
        (self.movie / "ABC-123.mp4").write_bytes(b"v" * 16)
        (self.movie / "movie.nfo").write_text(NFO, encoding="utf-8")
        from javsp_web import storage
        self.data = self.root / "data"
        self.data.mkdir()
        self.enterContext(patch.object(storage, "DATA_DIR", self.data))
        self.img = self.root / "img"
        self.img.mkdir()
        self.db = self.root / "trimmedia.db"
        create_db(self.db)
        con = sqlite3.connect(self.db)
        con.execute("INSERT INTO item (guid,type,path,title) VALUES (?,?,?,?)", ("guid-1", "Video", "/host/media/ABC-123/ABC-123.mp4", "ABC-123"))
        con.commit()
        con.close()
        self.settings = bridge_config.BridgeSettings(
            enabled=True,
            media_dirs=[str(self.media)],
            path_map={str(self.media): "/host/media"},
            trim_db=str(self.db),
            trim_img_dir=str(self.img),
            cron="5 2 * * *",
            download_actor_images=False,
            backup_db=False,
        )

    def fetch(self, query, params=()):
        con = sqlite3.connect(self.db)
        con.row_factory = sqlite3.Row
        try:
            return con.execute(query, params).fetchall()
        finally:
            con.close()

    def test_run_updates_item_and_links_actor(self):
        logs: list[str] = []
        summary = run_once(self.settings, logs.append)
        self.assertEqual(summary["found"], 1)
        self.assertEqual(summary["updated"], 1)
        self.assertEqual(summary["failed"], 0)
        row = self.fetch("SELECT title, original_title, overview, runtime, nfo_path FROM item WHERE guid = 'guid-1'")[0]
        self.assertEqual(row["title"], "测试标题")
        self.assertEqual(row["overview"], "测试简介")
        self.assertEqual(row["nfo_path"], str(self.movie / "movie.nfo"))
        actors = self.fetch("SELECT name FROM person")
        self.assertEqual([item["name"] for item in actors], ["测试演员"])
        links = self.fetch("SELECT COUNT(*) AS c FROM item_person")[0]["c"]
        self.assertEqual(links, 1)
        tags = [item["tag"] for item in self.fetch("SELECT tag FROM item_tag")]
        self.assertIn("剧情", tags)
        self.assertTrue(any("同步结束" in line for line in logs))

    def test_missing_database_error_names_mount(self):
        self.settings.trim_db = str(self.root / "missing.db")
        summary = run_once(self.settings, lambda _: None)
        self.assertIn("数据库不存在", summary["error"])
        self.assertIn("/trim/db", summary["error"])
        self.assertIn("trim.media/database", summary["error"])

    def test_actor_aliases_share_one_link_on_repeated_sync(self):
        (self.movie / "movie.nfo").write_text(NFO.replace(
            "<actor><name>测试演员</name></actor>",
            "<actor><name>桃乃木香奈</name></actor>"
            "<actor><name>桃乃木かな</name></actor>"
            "<actor><name>测试演员</name></actor>",
        ), encoding="utf-8")
        for _ in range(2):
            self.assertEqual(run_once(self.settings, lambda _: None)["updated"], 1)
            self.assertEqual([row[0] for row in self.fetch(
                'SELECT name FROM item_person JOIN person ON person.guid = person_guid ORDER BY "order"'
            )], ["桃乃木かな", "测试演员"])
            self.assertEqual(len(self.fetch("SELECT guid FROM person")), 2)

    def test_reuses_existing_alias_and_prefers_existing_movie_link(self):
        nfo = self.movie / "movie.nfo"
        nfo.write_text(NFO.replace("测试演员", "桃乃木かな"), encoding="utf-8")
        with closing(sqlite3.connect(self.db)) as con, con:
            con.execute("INSERT INTO person (guid,name) VALUES ('existing','桃乃木香奈')")
        for add_canonical in (False, True):
            if add_canonical:
                with closing(sqlite3.connect(self.db)) as con, con:
                    con.execute("INSERT INTO person (guid,name) VALUES ('other','桃乃木かな')")
            self.assertEqual(run_once(self.settings, lambda _: None)["updated"], 1)
            self.assertEqual([row[0] for row in self.fetch("SELECT person_guid FROM item_person")], ["existing"])
            self.assertEqual(len(self.fetch("SELECT guid FROM person")), 1 + add_canonical)

    def test_resync_converges_old_actor_links_without_removing_other_credits(self):
        nfo = self.movie / "movie.nfo"
        old_nfo = NFO.replace("<actor><name>测试演员</name></actor>",
                              "<actor><name>桃乃木香奈</name></actor>"
                              "<actor><name>桃乃木かな</name></actor>"
                              "<actor><name>同名演员</name></actor>"
                              "<director>ZAMPA</director>")
        nfo.write_text(old_nfo, encoding="utf-8")
        with closing(sqlite3.connect(self.db)) as con, con:
            con.executemany("INSERT INTO person (guid,name) VALUES (?,?)", [
                ("alias", "桃乃木香奈"), ("canonical", "桃乃木かな"),
                ("director", "ZAMPA"), ("namesake-1", "同名演员"),
                ("namesake-2", "同名演员"),
            ])
            con.executemany('INSERT INTO item_person VALUES (?,?,?,?,?,?)', [
                ("guid-1", "alias", "", "Actor", 0, ""),
                ("guid-1", "canonical", "", "Actor", 1, ""),
                ("guid-1", "director", "", "Director", 2, ""),
                ("guid-1", "alias", "", "Writer", 3, ""),
                ("guid-1", "namesake-1", "", "Actor", 4, ""),
                ("guid-1", "namesake-2", "", "Actor", 5, ""),
                ("guid-2", "alias", "", "Actor", 0, ""),
                ("guid-2", "canonical", "", "Actor", 1, ""),
            ])
        self.settings.backup_db = True
        self.assertEqual(run_once(self.settings, lambda _: None, dry_run=True)["updated"], 1)
        self.assertEqual(len(self.fetch("SELECT * FROM item_person")), 8)
        self.assertEqual(list(self.root.glob("*.bak")), [])
        for attempt in range(2):
            if attempt:
                with closing(sqlite3.connect(self.db)) as con, con:
                    for operation in ("INSERT", "UPDATE", "DELETE"):
                        con.execute(f"CREATE TRIGGER no_repeat_{operation} BEFORE {operation} ON item_person "
                                    "BEGIN SELECT RAISE(ABORT, 'repeated cast write'); END")
            self.assertEqual(run_once(self.settings, lambda _: None)["updated"], 1)
            if not attempt:
                backup, = self.root.glob("*.bak")
            self.assertEqual([tuple(row) for row in self.fetch(
                'SELECT item_guid, person_guid, job, name, "order" FROM item_person '
                'JOIN person ON person.guid = person_guid ORDER BY item_guid, "order"'
            )], [
                ("guid-1", "canonical", "Actor", "桃乃木かな", "1"),
                ("guid-1", "director", "Director", "ZAMPA", "2"),
                ("guid-1", "alias", "Writer", "桃乃木香奈", "3"),
                ("guid-1", "namesake-1", "Actor", "同名演员", "4"),
                ("guid-1", "namesake-2", "Actor", "同名演员", "5"),
                ("guid-2", "alias", "Actor", "桃乃木香奈", "0"),
                ("guid-2", "canonical", "Actor", "桃乃木かな", "1"),
            ])
            self.assertEqual(len(self.fetch("SELECT guid FROM person")), 5)
            self.assertEqual(nfo.read_text(encoding="utf-8"), old_nfo)
        with closing(sqlite3.connect(backup)) as con:
            self.assertEqual(con.execute(
                "SELECT person_guid, job FROM item_person WHERE item_guid = 'guid-1' "
                "AND person_guid = 'alias' ORDER BY job"
            ).fetchall(), [("alias", "Actor"), ("alias", "Writer")])

    def test_resync_preserves_alias_group_with_same_name_different_guids(self):
        (self.movie / "movie.nfo").write_text(NFO.replace("测试演员", "桃乃木かな"), encoding="utf-8")
        with closing(sqlite3.connect(self.db)) as con, con:
            for order, (guid, name) in enumerate([
                ("alias", "桃乃木香奈"), ("canonical-1", "桃乃木かな"), ("canonical-2", "桃乃木かな"),
            ]):
                con.execute("INSERT INTO person (guid, name) VALUES (?, ?)", (guid, name))
                con.execute('INSERT INTO item_person VALUES (?, ?, ?, ?, ?, ?)',
                            ("guid-1", guid, "", "Actor", order, ""))
        self.assertEqual(run_once(self.settings, lambda _: None)["updated"], 1)
        self.assertEqual([row[0] for row in self.fetch('SELECT person_guid FROM item_person ORDER BY "order"')],
                         ["alias", "canonical-1", "canonical-2"])

    def test_dry_run_does_not_write(self):
        summary = run_once(self.settings, lambda line: None, dry_run=True)
        self.assertTrue(summary["dry_run"])
        self.assertEqual(summary["updated"], 1)
        row = self.fetch("SELECT title FROM item WHERE guid = 'guid-1'")[0]
        self.assertEqual(row["title"], "ABC-123")
        self.assertEqual(self.fetch("SELECT COUNT(*) AS c FROM person")[0]["c"], 0)

    def test_artwork_copied_and_linked_in_db(self):
        from PIL import Image

        Image.new("RGB", (60, 90), (200, 30, 30)).save(self.movie / "poster.jpg", "JPEG")
        Image.new("RGB", (120, 60), (30, 30, 200)).save(self.movie / "fanart.jpg", "JPEG")
        con = sqlite3.connect(self.db)
        host_dir = '/host/media/' + self.movie.relative_to(self.media).as_posix()
        con.execute("INSERT INTO item (guid,type,path,title) VALUES (?,?,?,?)", ("dir-1", "Directory", host_dir, "ABC-123"))
        con.commit()
        con.close()
        summary = run_once(self.settings, lambda line: None)
        self.assertEqual(summary["updated"], 1)
        poster_files = list((self.img).rglob("poster-*.webp"))
        fanart_files = list((self.img).rglob("fanart-*.webp"))
        self.assertEqual(len(poster_files), 1)
        self.assertEqual(len(fanart_files), 1)
        row = self.fetch("SELECT posters, backdrops, poster_width, poster_height FROM item WHERE guid = 'guid-1'")[0]
        self.assertTrue(row["posters"].rsplit("/", 1)[-1].startswith("poster-guid-1-"))
        self.assertTrue(row["backdrops"].rsplit("/", 1)[-1].startswith("fanart-guid-1-"))
        self.assertEqual((int(row["poster_width"]), int(row["poster_height"])), (60, 90))
        directory = self.fetch("SELECT posters FROM item WHERE guid = 'dir-1'")[0]
        self.assertEqual(directory["posters"], row["posters"])

    def test_artwork_skipped_when_disabled(self):
        from PIL import Image

        Image.new("RGB", (40, 60), (10, 200, 10)).save(self.movie / "poster.jpg", "JPEG")
        self.settings.sync_artwork = False
        run_once(self.settings, lambda line: None)
        self.assertEqual(list(self.img.rglob("*.webp")), [])

    def test_skip_when_item_missing(self):
        con = sqlite3.connect(self.db)
        con.execute("DELETE FROM item")
        con.commit()
        con.close()
        summary = run_once(self.settings, lambda line: None)
        self.assertEqual(summary["found"], 1)
        self.assertEqual(summary["updated"], 0)
        self.assertEqual(summary["skipped"], 1)

    def test_flat_folder_syncs_both_movies_by_matching_sidecars(self):
        (self.movie / 'movie.nfo').unlink()
        (self.movie / 'ABC-123.nfo').write_text(NFO, encoding='utf-8')
        (self.movie / 'XYZ-789.mp4').write_bytes(b'video')
        (self.movie / 'XYZ-789.nfo').write_text(NFO.replace('测试标题', '另一部影片'), encoding='utf-8')
        con = sqlite3.connect(self.db)
        con.execute('INSERT INTO item (guid,type,path,title) VALUES (?,?,?,?)', ('guid-2','Video','/host/media/ABC-123/XYZ-789.mp4','XYZ-789'))
        con.commit(); con.close()
        summary = run_once(self.settings, lambda line: None)
        self.assertEqual(summary['updated'], 2)
        titles = [row['title'] for row in self.fetch('SELECT title FROM item ORDER BY guid')]
        self.assertEqual(titles, ['测试标题', '另一部影片'])

    def test_generic_nfo_does_not_update_an_arbitrary_movie_in_mixed_folder(self):
        (self.movie / 'XYZ-789.mp4').write_bytes(b'video')
        summary = run_once(self.settings, lambda line: None)
        self.assertEqual(summary['updated'], 0)
        self.assertEqual(self.fetch("SELECT title FROM item WHERE guid='guid-1'")[0]['title'], 'ABC-123')

    def test_multipart_movie_with_generic_nfo_still_syncs(self):
        (self.movie / 'ABC-123.mp4').unlink()
        (self.movie / 'ABC-123-CD1.mp4').write_bytes(b'video')
        (self.movie / 'ABC-123-CD2.mp4').write_bytes(b'video')
        con = sqlite3.connect(self.db)
        con.execute('INSERT INTO item (guid,type,path,title) VALUES (?,?,?,?)', ('multipart','Directory','/host/media/ABC-123','old'))
        con.commit(); con.close()
        summary = run_once(self.settings, lambda line: None)
        self.assertEqual(summary['updated'], 1)
        self.assertEqual(self.fetch("SELECT title FROM item WHERE guid='multipart'")[0]['title'], '测试标题')

    def test_flat_folder_never_overwrites_a_shared_directory_item(self):
        (self.movie / 'movie.nfo').unlink()
        (self.movie / 'ABC-123.nfo').write_text(NFO, encoding='utf-8')
        (self.movie / 'XYZ-789.mp4').write_bytes(b'video')
        (self.movie / 'XYZ-789.nfo').write_text(NFO, encoding='utf-8')
        con=sqlite3.connect(self.db)
        con.execute('DELETE FROM item')
        con.execute('INSERT INTO item (guid,type,path,title) VALUES (?,?,?,?)',('shared','Directory','/host/media/ABC-123','folder'))
        con.commit();con.close()
        summary=run_once(self.settings,lambda line:None)
        self.assertEqual(summary['updated'],0)
        self.assertEqual(summary['skipped'],2)
        row=self.fetch("SELECT title,type FROM item WHERE guid='shared'")[0]
        self.assertEqual((row['title'],row['type']),('folder','Directory'))

    def test_flat_folder_does_not_share_an_ambiguous_poster(self):
        from PIL import Image
        (self.movie / 'movie.nfo').unlink()
        (self.movie / 'ABC-123.nfo').write_text(NFO,encoding='utf-8')
        (self.movie / 'XYZ-789.mp4').write_bytes(b'video')
        Image.new('RGB',(40,60),(40,80,100)).save(self.movie / 'poster.jpg')
        run_once(self.settings,lambda line:None)
        self.assertEqual(list(self.img.rglob('*.webp')),[])

    def test_missing_media_dir_reports_zero(self):
        self.settings.media_dirs = [str(self.root / "nope")]
        summary = run_once(self.settings, lambda line: None)
        self.assertEqual(summary["found"], 0)

    def test_backup_preserves_live_wal_contents(self):
        from javsp_web.fnos_bridge.trimdb import TrimDB
        writer = sqlite3.connect(self.db)
        self.addCleanup(writer.close)
        writer.execute('PRAGMA journal_mode=WAL')
        writer.execute('INSERT INTO item (guid,type,path,title) VALUES (?,?,?,?)', ('wal-row','Video','/other','WAL title'))
        writer.commit()
        with TrimDB(str(self.db), str(self.img), backup=True) as db:
            db.update_item('guid-1', {'title':'new'})
        backups = list(self.root.glob('trimmedia.db.nfo-bridge-*.bak'))
        self.assertEqual(len(backups),1)
        with closing(sqlite3.connect(backups[0])) as backup:
            row = backup.execute("SELECT title FROM item WHERE guid='wal-row'").fetchone()
            self.assertIsNotNone(row, 'backup must include committed WAL pages')
            self.assertEqual(row[0],'WAL title')

    def test_backup_failure_stops_metadata_write(self):
        from javsp_web.fnos_bridge.trimdb import TrimDB
        with TrimDB(str(self.db),str(self.img),backup=True) as db:
            with patch('javsp_web.fnos_bridge.trimdb.sqlite3.connect',side_effect=sqlite3.OperationalError('disk full')):
                with self.assertRaisesRegex(RuntimeError,'备份失败'):
                    db.update_item('guid-1',{'title':'must not be saved'})
        self.assertEqual(self.fetch("SELECT title FROM item WHERE guid='guid-1'")[0]['title'],'ABC-123')


class BridgeTimezoneTests(unittest.TestCase):
    def test_next_run_uses_shanghai_timezone(self):
        from datetime import datetime
        from zoneinfo import ZoneInfo

        from javsp_web.fnos_bridge.manager import next_run_timestamp

        zone = ZoneInfo("Asia/Shanghai")
        now = datetime(2026, 11, 1, 3, 0, tzinfo=zone).timestamp()
        result = datetime.fromtimestamp(next_run_timestamp("5 2 * * *", now), zone)
        self.assertEqual(result, datetime(2026, 11, 2, 2, 5, tzinfo=zone))

    def test_next_run_for_interval_cron(self):
        from datetime import datetime
        from zoneinfo import ZoneInfo

        from javsp_web.fnos_bridge.manager import next_run_timestamp

        zone = ZoneInfo("Asia/Shanghai")
        now = datetime(2026, 11, 1, 13, 7, tzinfo=zone).timestamp()
        result = datetime.fromtimestamp(next_run_timestamp("*/30 * * * *", now), zone)
        self.assertEqual(result, datetime(2026, 11, 1, 13, 30, tzinfo=zone))


class BridgeSettingsTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.data = Path(temporary.name)
        from javsp_web import storage

        self._original = storage.DATA_DIR
        storage.DATA_DIR = self.data
        self.addCleanup(setattr, storage, "DATA_DIR", self._original)

    def test_roundtrip_and_validation(self):
        settings = bridge_config.BridgeSettings.defaults()
        settings.cron = "*/30 * * * *"
        bridge_config.save_settings(settings)
        loaded = bridge_config.load_settings()
        self.assertEqual(loaded.cron, "*/30 * * * *")
        self.assertEqual(loaded.validate(), [])

    def test_invalid_cron_detected(self):
        settings = bridge_config.BridgeSettings.defaults()
        settings.cron = "not-a-cron"
        self.assertTrue(settings.validate())

    def test_merged_parses_string_fields(self):
        settings = bridge_config.BridgeSettings.defaults()
        merged = settings.merged({"media_dirs": "/video:/downloads", "path_map": "/video=/host/media"})
        self.assertEqual(merged.media_dirs, ["/video", "/downloads"])
        self.assertEqual(merged.path_map, {"/video": "/host/media"})

    def test_schedule_mode_defaults_to_incremental_and_validates(self):
        settings = bridge_config.BridgeSettings.defaults()
        self.assertEqual(settings.schedule_mode, "incremental")
        self.assertEqual(settings.merged({"schedule_mode": "FULL"}).schedule_mode, "full")
        self.assertEqual(settings.merged({"schedule_mode": "everything"}).validate(), ["定时同步范围只能是增量或全库"])


if __name__ == "__main__":
    unittest.main()
