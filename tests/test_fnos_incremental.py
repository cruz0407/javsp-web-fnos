"""飞牛增量同步：基线、变更检测、批次、失败重试、恢复与 dry-run。"""
from __future__ import annotations

import sqlite3
import tempfile
import time
import unittest
import xml.etree.ElementTree as ET
from contextlib import closing
from pathlib import Path
from unittest.mock import patch

from javsp_web import manual_copy, movie_copy, storage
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
  <uniqueid type="num" default="true">ABC-000</uniqueid>
  <plot>测试简介</plot>
  <runtime>120</runtime>
  <premiered>2026-01-02</premiered>
  <genre>剧情</genre>
  <actor><name>测试演员</name></actor>
</movie>
"""


FETCHED_PLOT = {
    "code": "TEST-001", "source": "dmm",
    "source_url": "https://video.dmm.co.jp/av/content/?id=test00001",
    "original": {"plot": "日本語の紹介"},
}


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
            plot_backfill_enabled=False,
        )
        from javsp_web.fnos_bridge.manager import manager as global_manager
        self.enterContext(patch.object(global_manager, "_settings", self.settings))
        self.movies = {}
        self.codes = {}

    def add_movie(self, name: str, subtitle: str = "", code: str = "") -> Path:
        folder = self.media / name
        folder.mkdir()
        video = folder / f"{name}.mp4"
        video.write_bytes(b"video-" + name.encode())
        code = code or "TEST-%03d" % (len(self.movies) + 1)
        nfo = folder / "movie.nfo"
        nfo.write_text(NFO.replace("测试标题", f"标题 {name}").replace("ABC-000", code), encoding="utf-8")
        if subtitle:
            (folder / f"{name}.srt").write_text(subtitle, encoding="utf-8")
        add_item(self.db, f"guid-{name}", f"/host/{name}/{name}.mp4", f"旧 {name}")
        self.movies[name] = (folder, video, nfo)
        self.codes[name] = code
        return folder

    @staticmethod
    def strip_plot(nfo: Path) -> None:
        nfo.write_text(nfo.read_text(encoding="utf-8").replace("  <plot>测试简介</plot>\n", ""), encoding="utf-8")

    def overview(self, name: str):
        rows = self.fetch("SELECT overview FROM item WHERE guid=?", (f"guid-{name}",))
        return rows[0]["overview"] if rows else None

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

    def test_unchanged_missing_plot_is_backfilled_and_written_to_fnos_same_run(self):
        self.add_movie("A")
        _, _, nfo = self.movies["A"]
        self.strip_plot(nfo)
        self.baseline()
        self.assertIsNone(self.overview("A"))
        self.settings.auto_sync_after_scrape = False
        self.settings.plot_backfill_enabled = True

        with patch("javsp_web.movie_copy.fetch_copy", return_value=FETCHED_PLOT) as fetch, \
             patch("javsp_web.copy_translate.translate_values_with_engines",
                   return_value=({"plot": "中文简介"}, "", "google")) as translate:
            summary = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(summary["scope"], "incremental")
        self.assertEqual(summary["found"], 1)
        self.assertEqual(summary["plot_backfill_total"], 1)
        self.assertEqual(summary["plot_backfilled"], 1)
        self.assertEqual(summary["plot_backfill_failed"], 0)
        self.assertEqual(summary["failed"], 0)
        self.assertEqual(summary["pending_after"], 0)
        fetch.assert_called_once_with(self.codes["A"], preset_id="default")
        translate.assert_called_once()

        root = ET.parse(nfo).getroot()
        self.assertEqual(root.findtext("title"), "标题 A")
        self.assertEqual(root.findtext("originaltitle"), "TEST TITLE")
        self.assertEqual(root.findtext("plot"), "中文简介")
        self.assertEqual(root.findtext("originalplot"), "日本語の紹介")
        self.assertEqual(self.overview("A"), "中文简介")

    def test_existing_plot_and_outline_are_not_treated_as_missing(self):
        self.add_movie("A")
        self.add_movie("B")
        _, _, nfo_b = self.movies["B"]
        self.strip_plot(nfo_b)
        nfo_b.write_text(nfo_b.read_text(encoding="utf-8").replace(
            "</movie>", "  <outline>大纲简介</outline>\n</movie>"), encoding="utf-8")
        self.baseline()
        self.settings.plot_backfill_enabled = True

        with patch("javsp_web.movie_copy.fetch_copy") as fetch, \
             patch("javsp_web.copy_translate.translate_values_with_engines") as translate:
            summary = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(summary["plot_backfill_total"], 0)
        self.assertEqual(summary["plot_backfilled"], 0)
        fetch.assert_not_called()
        translate.assert_not_called()
        root_b = ET.parse(nfo_b).getroot()
        self.assertIsNone(root_b.findtext("plot"))
        self.assertEqual(root_b.findtext("outline"), "大纲简介")
        self.assertEqual(self.overview("B"), "大纲简介")

    def test_manual_plot_marker_is_protected(self):
        self.add_movie("A")
        _, _, nfo = self.movies["A"]
        self.strip_plot(nfo)
        self.baseline()
        manual_copy.update(self.codes["A"], None, {"plot": "人工简介"})
        self.settings.plot_backfill_enabled = True

        with patch("javsp_web.movie_copy.fetch_copy", side_effect=AssertionError("must not overwrite manual plot")) as fetch:
            summary = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(summary["plot_backfill_total"], 0)
        fetch.assert_not_called()
        self.assertIsNone(ET.parse(nfo).getroot().findtext("plot"))
        self.assertEqual(manual_copy.get(self.codes["A"]).get("plot"), "人工简介")

    def test_plot_fetch_failure_records_reason_retries_and_continues(self):
        self.add_movie("A")
        self.add_movie("B")
        for name in ("A", "B"):
            self.strip_plot(self.movies[name][2])
        self.baseline()
        self.settings.plot_backfill_enabled = True

        def fake_fetch(code, **_kwargs):
            if code == self.codes["A"]:
                raise movie_copy.CopyError(movie_copy.NOT_FOUND)
            return FETCHED_PLOT

        with patch("javsp_web.movie_copy.fetch_copy", side_effect=fake_fetch), \
             patch("javsp_web.copy_translate.translate_values_with_engines",
                   return_value=({"plot": "中文简介"}, "", "google")):
            first = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(first["plot_backfilled"], 1)
        self.assertEqual(first["plot_backfill_failed"], 1)
        self.assertEqual(first["failed"], 1)
        self.assertEqual(sync_state.pending_count(), 1)
        self.assertTrue(any(movie_copy.NOT_FOUND in str(item) for item in first["results"]))
        self.assertIsNone(ET.parse(self.movies["A"][2]).getroot().findtext("plot"))
        self.assertEqual(ET.parse(self.movies["B"][2]).getroot().findtext("plot"), "中文简介")
        self.assertEqual(self.overview("B"), "中文简介")

        with patch("javsp_web.movie_copy.fetch_copy", return_value=FETCHED_PLOT), \
             patch("javsp_web.copy_translate.translate_values_with_engines",
                   return_value=({"plot": "中文简介"}, "", "google")):
            second = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(second["plot_backfilled"], 1)
        self.assertEqual(second["failed"], 0)
        self.assertEqual(sync_state.pending_count(), 0)
        self.assertEqual(ET.parse(self.movies["A"][2]).getroot().findtext("plot"), "中文简介")
        self.assertEqual(self.overview("A"), "中文简介")

    def test_plot_translation_failure_keeps_nfo_empty_and_retries(self):
        self.add_movie("A")
        _, _, nfo = self.movies["A"]
        self.strip_plot(nfo)
        self.baseline()
        self.settings.plot_backfill_enabled = True

        with patch("javsp_web.movie_copy.fetch_copy", return_value=FETCHED_PLOT), \
             patch("javsp_web.copy_translate.translate_values_with_engines",
                   return_value=(None, "翻译服务暂时不可用", "")):
            first = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(first["plot_backfilled"], 0)
        self.assertEqual(first["plot_backfill_failed"], 1)
        self.assertEqual(sync_state.pending_count(), 1)
        self.assertIsNone(ET.parse(nfo).getroot().findtext("plot"))
        self.assertIsNone(self.overview("A"))

        with patch("javsp_web.movie_copy.fetch_copy", return_value=FETCHED_PLOT), \
             patch("javsp_web.copy_translate.translate_values_with_engines",
                   return_value=({"plot": "中文简介"}, "", "google")):
            second = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(second["plot_backfilled"], 1)
        self.assertEqual(second["failed"], 0)
        self.assertEqual(ET.parse(nfo).getroot().findtext("plot"), "中文简介")
        self.assertEqual(self.overview("A"), "中文简介")
        self.assertEqual(sync_state.pending_count(), 0)

    def test_plot_backfill_limit_is_per_run_and_continues_next_increment(self):
        for name in ("A", "B", "C"):
            self.add_movie(name)
            self.strip_plot(self.movies[name][2])
        self.baseline()
        self.settings.plot_backfill_enabled = True
        self.settings.plot_backfill_limit = 2

        with patch("javsp_web.movie_copy.fetch_copy", return_value=FETCHED_PLOT), \
             patch("javsp_web.copy_translate.translate_values_with_engines",
                   return_value=({"plot": "中文简介"}, "", "google")):
            first = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(first["plot_backfill_total"], 3)
        self.assertEqual(first["plot_backfill_planned"], 2)
        self.assertEqual(first["plot_backfilled"], 2)
        remaining = [name for name in ("A", "B", "C")
                     if ET.parse(self.movies[name][2]).getroot().findtext("plot") is None]
        self.assertEqual(len(remaining), 1)

        with patch("javsp_web.movie_copy.fetch_copy", return_value=FETCHED_PLOT), \
             patch("javsp_web.copy_translate.translate_values_with_engines",
                   return_value=({"plot": "中文简介"}, "", "google")):
            second = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(second["plot_backfilled"], 1)
        self.assertTrue(all(ET.parse(self.movies[name][2]).getroot().findtext("plot") == "中文简介"
                            for name in ("A", "B", "C")))

    def test_plot_backfill_timeout_marks_failure_and_continues(self):
        self.add_movie("A")
        self.add_movie("B")
        for name in ("A", "B"):
            self.strip_plot(self.movies[name][2])
        self.baseline()
        self.settings.plot_backfill_enabled = True
        self.settings.plot_backfill_timeout = 0.1

        def slow_fetch(code, **_kwargs):
            if code == self.codes["A"]:
                time.sleep(0.3)
                raise movie_copy.CopyError(movie_copy.TIMEOUT)
            return FETCHED_PLOT

        with patch("javsp_web.movie_copy.fetch_copy", side_effect=slow_fetch), \
             patch("javsp_web.copy_translate.translate_values_with_engines",
                   return_value=({"plot": "中文简介"}, "", "google")):
            summary = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(summary["plot_backfilled"], 1)
        self.assertEqual(summary["plot_backfill_failed"], 1)
        self.assertEqual(sync_state.pending_count(), 1)
        self.assertIsNone(ET.parse(self.movies["A"][2]).getroot().findtext("plot"))
        self.assertEqual(ET.parse(self.movies["B"][2]).getroot().findtext("plot"), "中文简介")

    def test_dry_run_reports_plot_backfill_without_network_or_writes(self):
        self.add_movie("A")
        _, _, nfo = self.movies["A"]
        self.strip_plot(nfo)
        self.baseline()
        self.settings.plot_backfill_enabled = True
        before = nfo.read_bytes()
        pending_before = sync_state.pending_count()

        with patch("javsp_web.movie_copy.fetch_copy", side_effect=AssertionError("dry-run must not fetch")), \
             patch("javsp_web.copy_translate.translate_values_with_engines",
                   side_effect=AssertionError("dry-run must not translate")):
            summary = run_once(self.settings, lambda _: None, dry_run=True, mode="manual")

        self.assertTrue(summary["dry_run"])
        self.assertEqual(summary["plot_backfill_total"], 1)
        self.assertEqual(summary["plot_backfill_planned"], 1)
        self.assertEqual(summary["plot_backfilled"], 0)
        self.assertEqual(summary["plot_backfill_samples"], ["A"])
        self.assertTrue(any(item["status"] == "待补抓" for item in summary["results"]))
        self.assertEqual(nfo.read_bytes(), before)
        self.assertIsNone(self.overview("A"))
        self.assertEqual(sync_state.pending_count(), pending_before)

    def test_plot_backfill_disabled_does_not_scan_or_fetch(self):
        self.add_movie("A")
        _, _, nfo = self.movies["A"]
        self.strip_plot(nfo)
        self.baseline()

        with patch("javsp_web.movie_copy.fetch_copy", side_effect=AssertionError("disabled must not fetch")) as fetch:
            summary = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(summary["plot_backfill_total"], 0)
        self.assertEqual(summary["plot_backfilled"], 0)
        fetch.assert_not_called()
        self.assertIsNone(ET.parse(nfo).getroot().findtext("plot"))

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
