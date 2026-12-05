"""飞牛增量同步：基线、变更检测、批次、失败重试、恢复与 dry-run。"""
from __future__ import annotations

import sqlite3
import tempfile
import unittest
from contextlib import closing
from pathlib import Path
from unittest.mock import patch

from javsp_web import storage
from javsp_web.fnos_bridge import config as bridge_config
from javsp_web.fnos_bridge import state as sync_state
from javsp_web.fnos_bridge.manager import BridgeManager
from javsp_web.fnos_bridge.runner import run_once

ITEM_COLUMNS = [
    "guid", "type", "path", "title", "original_title", "sort_title", "overview",
    "runtime", "release_date", "adult", "status", "fetch_status", "nfo_path",
    "content_ratings", "update_time", "posters", "backdrops", "poster_width",
    "poster_height", "poster_type", "poster_height_width_try", "backdrop_width",
    "backdrop_height", "backdrop_height_width_try",
]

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


def create_db(path: Path) -> None:
    con = sqlite3.connect(path)
    con.execute("CREATE TABLE item (%s)" % ", ".join("%s TEXT" % name for name in ITEM_COLUMNS))
    con.execute("CREATE TABLE person (guid TEXT, lan TEXT, name TEXT, original_name TEXT, know_for_department TEXT, gender TEXT, profile_path TEXT, create_time TEXT, update_time TEXT)")
    con.execute('CREATE TABLE item_person (item_guid TEXT, person_guid TEXT, role TEXT, job TEXT, "order" TEXT, department TEXT)')
    con.execute("CREATE TABLE item_tag (item_guid TEXT, tag TEXT, type TEXT, PRIMARY KEY (item_guid, tag, type))")
    con.commit()
    con.close()


def add_item(path: Path, guid: str, video_path: str, title: str = "旧标题") -> None:
    con = sqlite3.connect(path)
    con.execute("INSERT INTO item (guid,type,path,title) VALUES (?,?,?,?)", (guid, "Video", video_path, title))
    con.commit()
    con.close()


class IncrementalSyncTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.data = self.root / "data"
        self.data.mkdir()
        self.enterContext(patch.object(storage, "DATA_DIR", self.data))
        self.media = self.root / "media"
        self.media.mkdir()
        self.img = self.root / "img"
        self.img.mkdir()
        self.db = self.root / "trimmedia.db"
        create_db(self.db)
        self.settings = bridge_config.BridgeSettings(
            enabled=True,
            media_dirs=[str(self.media)],
            path_map={str(self.media): "/host"},
            trim_db=str(self.db),
            trim_img_dir=str(self.img),
            cron="5 2 * * *",
            download_actor_images=False,
            backup_db=False,
        )
        from javsp_web.fnos_bridge.manager import manager as global_manager
        self.enterContext(patch.object(global_manager, "_settings", self.settings))
        self.movies = {}

    def add_movie(self, name: str, subtitle: str = "") -> Path:
        folder = self.media / name
        folder.mkdir()
        video = folder / f"{name}.mp4"
        video.write_bytes(b"video-" + name.encode())
        nfo = folder / "movie.nfo"
        nfo.write_text(NFO.replace("测试标题", f"标题 {name}"), encoding="utf-8")
        if subtitle:
            (folder / f"{name}.srt").write_text(subtitle, encoding="utf-8")
        add_item(self.db, f"guid-{name}", f"/host/{name}/{name}.mp4", f"旧 {name}")
        self.movies[name] = (folder, video, nfo)
        return folder

    def baseline(self) -> dict:
        return run_once(self.settings, lambda _: None, mode="full")

    def fetch(self, query, params=()):
        con = sqlite3.connect(self.db)
        con.row_factory = sqlite3.Row
        try:
            return con.execute(query, params).fetchall()
        finally:
            con.close()

    def test_first_incremental_builds_baseline_then_unchanged_never_walks(self):
        self.add_movie("A")
        first = run_once(self.settings, lambda _: None, mode="manual")
        self.assertTrue(first["auto_full"])
        self.assertEqual(first["scope"], "full")
        self.assertTrue(first["baseline_created"])
        self.assertEqual(first["updated"], 1)
        self.assertGreater(sync_state.baseline_at(), 0)

        with patch("javsp_web.fnos_bridge.runner.collect_nfo_files", side_effect=AssertionError("incremental must not walk")):
            second = run_once(self.settings, lambda _: None, mode="manual")
        self.assertEqual(second["scope"], "incremental")
        self.assertEqual(second["found"], 0)
        self.assertEqual(second["updated"], 0)
        self.assertEqual(second["checked"], 1)
        self.assertEqual(second["unchanged"], 1)
        self.assertEqual(second["mode"], "manual")

    def test_scrape_batch_without_baseline_builds_it_with_one_full_run(self):
        self.add_movie("A")
        summary = run_once(self.settings, lambda _: None, mode="scrape-batch",
                           paths=[str(self.movies["A"][2])])
        self.assertTrue(summary["auto_full"])
        self.assertEqual(summary["scope"], "full")
        self.assertTrue(summary["baseline_created"])
        self.assertEqual(summary["updated"], 1)

    def test_scrape_batch_processes_only_the_batch_even_when_other_entries_changed(self):
        self.add_movie("A")
        self.add_movie("B")
        self.baseline()
        for name in ("A", "B"):
            _, _, nfo = self.movies[name]
            nfo.write_text(nfo.read_text(encoding="utf-8").replace(f"标题 {name}", f"新 {name}"), encoding="utf-8")
        summary = run_once(self.settings, lambda _: None, mode="scrape-batch",
                           paths=[str(self.movies["B"][2])])
        self.assertEqual(summary["scope"], "batch")
        self.assertEqual(summary["found"], 1)
        self.assertEqual([item["name"] for item in summary["results"]], ["B"])
        titles = {row["guid"]: row["title"] for row in self.fetch("SELECT guid,title FROM item")}
        self.assertNotEqual(titles["guid-B"], "旧 B")
        self.assertEqual(titles["guid-A"], "标题 A")
        self.assertEqual(sync_state.pending_count(), 0)

    def test_metadata_artwork_and_subtitle_changes_trigger_incremental(self):
        from PIL import Image

        self.add_movie("A")
        self.baseline()
        folder, video, nfo = self.movies["A"]
        nfo.write_text(nfo.read_text(encoding="utf-8").replace("标题 A", "改后的资料"), encoding="utf-8")
        Image.new("RGB", (60, 90), (200, 30, 30)).save(folder / "poster.jpg", "JPEG")
        (folder / "A.srt").write_text("1\n00:00:01,000 --> 00:00:02,000\n你好\n", encoding="utf-8")
        with patch("javsp_web.subtitles._refresh", return_value=1) as refresh:
            summary = run_once(self.settings, lambda _: None, mode="manual")
        self.assertEqual(summary["scope"], "incremental")
        self.assertEqual(summary["found"], 1)
        self.assertEqual(summary["updated"], 1)
        refresh.assert_called_once()
        self.assertEqual([str(item) for item in refresh.call_args.args[0]], [str(video)])
        self.assertEqual(self.fetch("SELECT title FROM item WHERE guid='guid-A'")[0]["title"], "改后的资料")
        self.assertEqual(len(list(self.img.rglob("poster-*.webp"))), 1)

    def test_failed_entry_is_retried_alone_and_interrupted_batch_resumes(self):
        self.add_movie("A")
        self.add_movie("B")
        self.baseline()
        _, _, nfo_a = self.movies["A"]
        nfo_a.write_text("<movie><title>broken", encoding="utf-8")
        failed = run_once(self.settings, lambda _: None, mode="manual")
        self.assertEqual(failed["found"], 1)
        self.assertEqual(failed["failed"], 1)
        self.assertEqual([item["name"] for item in failed["results"]], ["A"])
        self.assertEqual(sync_state.pending_count(), 1)
        self.assertEqual(sync_state.stats()["retry"], 1)

        # Simulate a process that died with a running batch still recorded.
        sync_state.begin_batch("manual", "incremental", 1)
        interrupted = sync_state.recover_interrupted()
        self.assertEqual(interrupted["scope"], "incremental")

        nfo_a.write_text(NFO.replace("测试标题", "修复后"), encoding="utf-8")
        resumed = run_once(self.settings, lambda _: None, mode="resume", scope="incremental", resumed=True)
        self.assertEqual(resumed["found"], 1)
        self.assertEqual(resumed["updated"], 1)
        self.assertEqual([item["name"] for item in resumed["results"]], ["A"])
        self.assertTrue(resumed["resumed"])
        self.assertEqual(sync_state.pending_count(), 0)

    def test_dry_run_reports_without_writing_db_state_or_queue(self):
        self.add_movie("A")
        self.baseline()
        _, _, nfo = self.movies["A"]
        nfo.write_text(nfo.read_text(encoding="utf-8").replace("标题 A", "试运行资料"), encoding="utf-8")
        sync_state.enqueue([str(nfo)], "scrape")
        dry = run_once(self.settings, lambda _: None, dry_run=True, mode="scrape-batch", paths=[str(nfo)])
        self.assertTrue(dry["dry_run"])
        self.assertEqual(dry["updated"], 1)
        self.assertEqual(self.fetch("SELECT title FROM item WHERE guid='guid-A'")[0]["title"], "标题 A")
        self.assertEqual(sync_state.pending_count(), 1)

        real = run_once(self.settings, lambda _: None, mode="scrape-batch", paths=[str(nfo)])
        self.assertEqual(real["updated"], 1)
        self.assertEqual(self.fetch("SELECT title FROM item WHERE guid='guid-A'")[0]["title"], "试运行资料")
        self.assertEqual(sync_state.pending_count(), 0)

    def test_dry_run_keeps_stale_queue_for_the_real_run(self):
        self.add_movie("A")
        self.baseline()
        _, _, nfo = self.movies["A"]
        sync_state.enqueue([str(nfo)], "scrape")
        dry = run_once(self.settings, lambda _: None, dry_run=True, mode="manual")
        self.assertEqual(dry["found"], 0)
        self.assertEqual(sync_state.pending_count(), 1)
        real = run_once(self.settings, lambda _: None, mode="manual")
        self.assertEqual(real["found"], 0)
        self.assertEqual(sync_state.pending_count(), 0)

    def test_full_sync_still_available_and_rebuilds_baseline(self):
        self.add_movie("A")
        self.baseline()
        self.add_movie("B")
        full = run_once(self.settings, lambda _: None, mode="full")
        self.assertEqual(full["scope"], "full")
        self.assertEqual(full["found"], 2)
        self.assertEqual(full["updated"], 2)
        self.assertTrue(full["baseline_created"])
        self.assertEqual(sync_state.stats()["known"], 2)

    def test_scheduled_mode_honors_configured_scope(self):
        self.add_movie("A")
        self.baseline()
        incremental = run_once(self.settings, lambda _: None, mode="scheduled")
        self.assertEqual(incremental["scope"], "incremental")
        self.settings.schedule_mode = "full"
        scheduled_full = run_once(self.settings, lambda _: None, mode="scheduled")
        self.assertEqual(scheduled_full["scope"], "full")
        self.assertEqual(scheduled_full["found"], 1)

    def test_subtitle_refresh_never_walks_the_library(self):
        from javsp_web import subtitles
        from javsp_web.fnos_bridge.trimdb import TrimDB

        self.add_movie("A", subtitle="1\n00:00:00,000 --> 00:00:01,000\n你好\n")
        folder, video, _ = self.movies["A"]
        with patch.object(Path, "rglob", side_effect=AssertionError("must not walk")), \
             patch.object(TrimDB, "register_subtitles", return_value=1) as register:
            self.assertEqual(subtitles.refresh_fnos_subtitles([video]), "飞牛字幕已登记 1 条")
            register.assert_called_once()
            self.assertTrue(any(str(video) == str(pair[0]) for pair in register.call_args.args[0]))
        with patch.object(Path, "rglob", side_effect=AssertionError("must not walk")):
            self.assertIn("未指定影片范围", subtitles.refresh_fnos_subtitles(None))

    def test_notify_queues_paths_even_when_auto_sync_is_disabled(self):
        self.add_movie("A")
        self.baseline()
        self.settings.auto_sync_after_scrape = False
        bridge = BridgeManager()
        bridge._settings = self.settings
        folder = self.movies["A"][0]
        self.assertFalse(bridge.notify_scrape_completed([str(folder)]))
        self.assertEqual(sync_state.pending_count(), 1)
        _, _, nfo = self.movies["A"]
        nfo.write_text(nfo.read_text(encoding="utf-8").replace("标题 A", "关闭自动同步后"), encoding="utf-8")
        summary = run_once(self.settings, lambda _: None, mode="manual")
        self.assertEqual(summary["updated"], 1)


if __name__ == "__main__":
    unittest.main()
