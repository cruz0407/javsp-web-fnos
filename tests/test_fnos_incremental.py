"""飞牛增量同步：基线、变更检测、批次、失败重试、恢复与 dry-run。"""
from __future__ import annotations

import os
import sqlite3
import tempfile
import unittest
import xml.etree.ElementTree as ET
from contextlib import closing, contextmanager
from pathlib import Path
from unittest.mock import patch

from javsp_web import storage
from javsp_web.fnos_bridge import config as bridge_config
from javsp_web.fnos_bridge import runner as runner_module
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
        old_data = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(old_data):
                self.enterContext(patch.object(storage, name, self.data / value.relative_to(old_data)))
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

    def test_first_incremental_builds_baseline_then_unchanged_does_not_resync(self):
        self.add_movie("A")
        first = run_once(self.settings, lambda _: None, mode="manual")
        self.assertTrue(first["auto_full"])
        self.assertEqual(first["scope"], "full")
        self.assertTrue(first["baseline_created"])
        self.assertEqual(first["updated"], 1)
        self.assertGreater(sync_state.baseline_at(), 0)

        walked: list[int] = []
        real_collect = runner_module.collect_nfo_files

        def collect(*args, **kwargs):
            result = real_collect(*args, **kwargs)
            walked.append(len(result))
            return result

        with patch("javsp_web.fnos_bridge.runner.collect_nfo_files", side_effect=collect):
            second = run_once(self.settings, lambda _: None, mode="manual")
        self.assertEqual(walked, [1], "增量轻量发现遍历一次媒体目录，但不重复处理已登记条目")
        self.assertEqual(second["scope"], "incremental")
        self.assertEqual(second["found"], 0)
        self.assertEqual(second["updated"], 0)
        self.assertEqual(second["discovered"], 0)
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

    def trace_state_writes(self):
        writes = []
        real_connection = sync_state.connection
        write_words = {"INSERT", "UPDATE", "DELETE", "REPLACE", "CREATE", "DROP", "ALTER"}

        @contextmanager
        def traced():
            with real_connection() as conn:
                def record(statement):
                    text = " ".join(str(statement).split())
                    if text and text.split(" ", 1)[0].upper() in write_words:
                        writes.append(text)

                conn.set_trace_callback(record)
                yield conn

        return writes, patch.object(sync_state, "connection", traced)

    def test_unchanged_incremental_and_dry_run_write_no_state(self):
        self.add_movie("A")
        self.baseline()
        writes, traced = self.trace_state_writes()
        with traced:
            summary = run_once(self.settings, lambda _: None, mode="manual")
        self.assertEqual((summary["found"], summary["updated"], summary["unchanged"]), (0, 0, 1))
        self.assertEqual(writes, [])

        _, _, nfo = self.movies["A"]
        nfo.write_text(nfo.read_text(encoding="utf-8").replace("标题 A", "试运行资料"), encoding="utf-8")
        writes, traced = self.trace_state_writes()
        with traced:
            dry = run_once(self.settings, lambda _: None, dry_run=True, mode="manual")
        self.assertEqual((dry["found"], dry["updated"]), (1, 1))
        self.assertEqual(writes, [])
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

    def add_multi_dot_versions(self) -> tuple[Path, Path, Path]:
        folder = self.media / "ABC-123"
        folder.mkdir()
        plain = folder / "ABC-123.mp4"
        plain.write_bytes(b"plain")
        multi = folder / "ABC-123.1080p.mp4"
        multi.write_bytes(b"multi-dot")
        nfo = folder / "ABC-123.1080p.nfo"
        nfo.write_text(NFO.replace("ABC-000", "ABC-123"), encoding="utf-8")
        add_item(self.db, "guid-plain", "/host/ABC-123/ABC-123.mp4", "旧 plain")
        add_item(self.db, "guid-multi", "/host/ABC-123/ABC-123.1080p.mp4", "旧 multi")
        return folder, multi, nfo

    def test_multi_dot_nfo_syncs_only_the_full_stem_version(self):
        _, _, nfo = self.add_multi_dot_versions()

        summary = run_once(self.settings, lambda _: None, mode="full")

        self.assertEqual((summary["found"], summary["updated"], summary["skipped"]),
                         (1, 1, 0))
        titles = {row["guid"]: row["title"] for row in self.fetch("SELECT guid,title FROM item")}
        self.assertEqual(titles["guid-multi"], "测试标题")
        self.assertEqual(titles["guid-plain"], "旧 plain")
        entries = sync_state.entries()
        self.assertEqual(len(entries), 1)
        self.assertTrue(entries[0]["video_path"].endswith("ABC-123.1080p.mp4"))
        self.assertTrue(os.path.isfile(nfo))

    def test_incremental_signature_follows_only_the_full_stem_version(self):
        _, multi, nfo = self.add_multi_dot_versions()
        ext = self.settings.media_exts
        before = sync_state.signature(str(nfo), ext)

        # The sibling without the multi-dot stem must not enter this entry's signature.
        (nfo.parent / "ABC-123.mp4").write_bytes(b"plain-changed")
        self.assertEqual(sync_state.signature(str(nfo), ext), before)

        multi.write_bytes(b"multi-dot-changed")
        self.assertNotEqual(sync_state.signature(str(nfo), ext), before)

    def test_incremental_ignores_the_sibling_but_syncs_the_full_stem_version(self):
        _, multi, nfo = self.add_multi_dot_versions()
        self.baseline()
        plain = nfo.parent / "ABC-123.mp4"

        plain.write_bytes(b"plain-changed-again")
        unchanged = run_once(self.settings, lambda _: None, mode="manual")
        self.assertEqual((unchanged["found"], unchanged["updated"]), (0, 0))

        multi.write_bytes(b"multi-dot-changed-again")
        changed = run_once(self.settings, lambda _: None, mode="manual")
        self.assertEqual((changed["found"], changed["updated"]), (1, 1))
        titles = {row["guid"]: row["title"] for row in self.fetch("SELECT guid,title FROM item")}
        self.assertEqual(titles["guid-multi"], "测试标题")
        self.assertEqual(titles["guid-plain"], "旧 plain")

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

    def set_overview(self, name: str, value) -> None:
        con = sqlite3.connect(self.db)
        con.execute("UPDATE item SET overview=? WHERE guid=?", (value, f"guid-{name}"))
        con.commit()
        con.close()

    def item_row(self, name: str) -> dict:
        rows = self.fetch("SELECT overview, update_time FROM item WHERE guid=?", (f"guid-{name}",))
        return dict(rows[0]) if rows else {}

    def full_item_row(self, name: str) -> dict:
        rows = self.fetch("SELECT * FROM item WHERE guid=?", (f"guid-{name}",))
        return dict(rows[0]) if rows else {}

    def test_unchanged_nfo_plot_backfills_only_missing_fnos_overview(self):
        self.add_movie("A")
        _, _, nfo = self.movies["A"]
        self.baseline()
        self.set_overview("A", None)
        before_nfo = nfo.read_bytes()
        before_item = self.full_item_row("A")
        self.settings.plot_backfill_enabled = True
        from javsp_web.fnos_bridge import runner as runner_module

        real_parse = runner_module.nfo_parser.parse
        seen: list[str] = []

        def tracked_parse(path):
            seen.append(str(path))
            return real_parse(path)

        with patch("javsp_web.movie_copy.fetch_copy", side_effect=AssertionError("sync must not fetch DMM")), \
             patch("javsp_web.copy_translate.translate_values_with_engines",
                   side_effect=AssertionError("sync must not translate")), \
             patch("javsp_web.fnos_bridge.runner.nfo_parser.parse", side_effect=tracked_parse):
            first = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(first["scope"], "incremental")
        self.assertEqual(first["found"], 1)
        self.assertEqual(first["plot_backfill_total"], 1)
        self.assertEqual(first["plot_backfill_planned"], 1)
        self.assertEqual(first["plot_backfilled"], 1)
        self.assertEqual(first["plot_backfill_failed"], 0)
        self.assertEqual(first["failed"], 0)
        self.assertEqual(first["pending_after"], 0)
        self.assertEqual(self.overview("A"), "测试简介")
        self.assertEqual(nfo.read_bytes(), before_nfo)
        self.assertIn("已只补同步飞牛影视 overview", first["results"][0]["detail"])
        self.assertEqual(first["plot_backfill_samples"], ["A"])
        self.assertEqual(seen, [str(nfo)])

        after_item = self.full_item_row("A")
        changed = {key for key in before_item if before_item[key] != after_item[key]}
        self.assertEqual(changed, {"overview"})
        written = self.item_row("A")

        seen.clear()
        with patch("javsp_web.fnos_bridge.runner.nfo_parser.parse", side_effect=tracked_parse):
            second = run_once(self.settings, lambda _: None, mode="manual")
        self.assertEqual(second["scope"], "incremental")
        self.assertEqual(second["found"], 0)
        self.assertEqual(second["updated"], 0)
        self.assertEqual(second["plot_backfill_planned"], 0)
        self.assertEqual(second["plot_backfilled"], 0)
        self.assertEqual(second["pending_after"], 0)
        self.assertEqual(self.item_row("A"), written)
        self.assertEqual(seen, [])

    def test_only_movies_with_missing_fnos_overview_are_selected(self):
        self.add_movie("A")
        self.add_movie("B")
        self.baseline()
        self.set_overview("A", None)
        nfo_a = self.movies["A"][2]
        before_item = self.full_item_row("A")
        consistent = self.full_item_row("B")
        self.settings.plot_backfill_enabled = True
        from javsp_web.fnos_bridge import runner as runner_module

        real_parse = runner_module.nfo_parser.parse
        seen: list[str] = []

        def tracked_parse(path):
            seen.append(str(path))
            return real_parse(path)

        with patch("javsp_web.fnos_bridge.runner.nfo_parser.parse", side_effect=tracked_parse):
            summary = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(summary["found"], 1)
        self.assertEqual([item["name"] for item in summary["results"]], ["A"])
        self.assertEqual(self.overview("A"), "测试简介")
        self.assertEqual(self.full_item_row("B"), consistent)
        self.assertEqual(seen, [str(nfo_a)])
        changed = {key for key in before_item
                   if before_item[key] != self.full_item_row("A")[key]}
        self.assertEqual(changed, {"overview"})

    def test_existing_fnos_overview_is_not_overwritten(self):
        self.add_movie("A")
        self.baseline()
        self.set_overview("A", "人工简介")
        self.settings.plot_backfill_enabled = True

        summary = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(summary["found"], 0)
        self.assertEqual(summary["updated"], 0)
        self.assertEqual(self.overview("A"), "人工简介")

    def test_overview_update_rechecks_empty_to_protect_concurrent_manual_plot(self):
        self.add_movie("A")
        _, _, nfo = self.movies["A"]
        self.baseline()
        self.set_overview("A", None)
        before = nfo.read_bytes()
        self.settings.plot_backfill_enabled = True
        from javsp_web.fnos_bridge.trimdb import TrimDB

        real_update = TrimDB.update_overview_if_empty

        def update_after_manual_write(db, guid, overview):
            con = sqlite3.connect(self.db)
            con.execute("UPDATE item SET overview=? WHERE guid=?", ("人工简介", guid))
            con.commit()
            con.close()
            return real_update(db, guid, overview)

        with patch.object(TrimDB, "update_overview_if_empty", autospec=True,
                          side_effect=update_after_manual_write):
            summary = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(summary["updated"], 0)
        self.assertEqual(summary["plot_backfilled"], 0)
        self.assertEqual(summary["plot_backfill_skipped"], 1)
        self.assertEqual(summary["skipped"], 1)
        self.assertEqual(self.overview("A"), "人工简介")
        self.assertEqual(nfo.read_bytes(), before)

    def test_overview_sync_failure_retries_and_keeps_other_movies(self):
        for name in ("A", "B", "C"):
            self.add_movie(name)
        self.baseline()
        self.set_overview("A", None)
        self.set_overview("C", None)
        consistent = self.full_item_row("B")
        self.settings.plot_backfill_enabled = True
        from javsp_web.fnos_bridge.trimdb import TrimDB

        real_update = TrimDB.update_overview_if_empty

        def update_with_failure(db, guid, overview):
            if guid == "guid-A":
                raise RuntimeError("db locked")
            return real_update(db, guid, overview)

        with patch.object(TrimDB, "update_overview_if_empty", autospec=True,
                          side_effect=update_with_failure):
            first = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(first["plot_backfilled"], 1)
        self.assertEqual(first["plot_backfill_failed"], 1)
        self.assertEqual(first["failed"], 1)
        pending = sync_state.pending_entries()[0]
        self.assertEqual(pending["attempts"], 1)
        self.assertEqual(pending["reason"], "overview")
        self.assertIsNone(self.overview("A"))
        self.assertEqual(self.overview("C"), "测试简介")
        self.assertEqual(self.full_item_row("B"), consistent)

        second = run_once(self.settings, lambda _: None, mode="manual")
        self.assertEqual(second["plot_backfilled"], 1)
        self.assertEqual(second["failed"], 0)
        self.assertEqual(sync_state.pending_count(), 0)
        self.assertEqual(self.overview("A"), "测试简介")

    def test_dry_run_reports_missing_overview_without_writes(self):
        self.add_movie("A")
        _, _, nfo = self.movies["A"]
        self.baseline()
        self.set_overview("A", None)
        before = nfo.read_bytes()
        pending_before = sync_state.pending_count()
        self.settings.plot_backfill_enabled = True

        with patch("javsp_web.movie_copy.fetch_copy", side_effect=AssertionError("sync must not fetch DMM")), \
             patch("javsp_web.copy_translate.translate_values_with_engines",
                   side_effect=AssertionError("sync must not translate")):
            summary = run_once(self.settings, lambda _: None, dry_run=True, mode="manual")

        self.assertTrue(summary["dry_run"])
        self.assertEqual(summary["plot_backfill_total"], 1)
        self.assertEqual(summary["plot_backfill_planned"], 1)
        self.assertEqual(summary["plot_backfilled"], 0)
        self.assertEqual(summary["plot_backfill_samples"], ["A"])
        self.assertIsNone(self.overview("A"))
        self.assertEqual(nfo.read_bytes(), before)
        self.assertEqual(sync_state.pending_count(), pending_before)

    def test_scheduled_incremental_backfills_missing_overview(self):
        self.add_movie("A")
        self.baseline()
        self.set_overview("A", None)
        self.settings.plot_backfill_enabled = True

        summary = run_once(self.settings, lambda _: None, mode="scheduled")

        self.assertEqual(summary["scope"], "incremental")
        self.assertEqual(summary["plot_backfilled"], 1)
        self.assertEqual(self.overview("A"), "测试简介")

    def test_outline_is_treated_as_existing_plot_for_overview_sync(self):
        self.add_movie("A")
        _, _, nfo = self.movies["A"]
        self.strip_plot(nfo)
        nfo.write_text(nfo.read_text(encoding="utf-8").replace(
            "</movie>", "  <outline>大纲简介</outline>\n</movie>"), encoding="utf-8")
        self.baseline()
        self.set_overview("A", None)
        self.settings.plot_backfill_enabled = True

        summary = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(summary["plot_backfilled"], 1)
        self.assertEqual(self.overview("A"), "大纲简介")

    def test_plot_backfill_disabled_skips_missing_overview(self):
        self.add_movie("A")
        self.baseline()
        self.set_overview("A", None)

        summary = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(summary["found"], 0)
        self.assertEqual(summary["plot_backfilled"], 0)
        self.assertIsNone(self.overview("A"))

    def test_disconnected_media_root_keeps_entries_and_resumes_after_restore(self):
        self.add_movie("A")
        self.baseline()
        self.assertEqual(sync_state.stats()["known"], 1)
        moved = self.media.with_name(self.media.name + "-offline")
        self.media.rename(moved)
        logs = []
        try:
            summary = run_once(self.settings, logs.append, mode="manual")
            self.assertEqual(summary["failed"], 1)
            self.assertIn("媒体目录不可达", summary["error"])
            self.assertEqual(sync_state.stats()["known"], 1)
            self.assertEqual(len(sync_state.entries()), 1)
            self.assertEqual(sync_state.entries()[0]["nfo_path"], str(self.movies["A"][2].absolute()))
        finally:
            moved.rename(self.media)
        self.assertTrue(any("保留增量记录" in line for line in logs))

        restored = run_once(self.settings, lambda _: None, mode="manual")
        self.assertEqual(restored["scope"], "incremental")
        self.assertEqual(restored["found"], 0)
        self.assertEqual(restored["unchanged"], 1)
        self.assertEqual(restored["failed"], 0)
        self.assertEqual(sync_state.stats()["known"], 1)

    def test_full_sync_on_disconnected_root_keeps_baseline(self):
        self.add_movie("A")
        self.baseline()
        moved = self.media.with_name(self.media.name + "-offline")
        self.media.rename(moved)
        try:
            summary = run_once(self.settings, lambda _: None, mode="full")
        finally:
            moved.rename(self.media)
        self.assertEqual(summary["found"], 0)
        self.assertIn("媒体目录不可达", summary["error"])
        stats = sync_state.stats()
        self.assertEqual(stats["known"], 1)
        self.assertEqual(stats["baseline_entries"], 1)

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

    # ---------- 片库识别：候选匹配 ----------

    def add_item_row(self, guid: str, item_path: str, title: str = "旧标题",
                     kind: str = "Video") -> None:
        con = sqlite3.connect(self.db)
        con.execute("INSERT INTO item (guid,type,path,title) VALUES (?,?,?,?)",
                    (guid, kind, item_path, title))
        con.commit()
        con.close()

    def titles(self) -> dict:
        return {row["guid"]: row["title"] for row in self.fetch("SELECT guid,title FROM item")}

    def only_entry(self) -> dict:
        rows = sync_state.entries()
        self.assertEqual(len(rows), 1)
        return rows[0]

    def write_nfo(self, folder: Path, name: str, title: str, code: str) -> Path:
        nfo = folder / name
        nfo.write_text(NFO.replace("测试标题", title).replace("ABC-000", code),
                       encoding="utf-8")
        return nfo

    def test_same_name_ignoring_case_wins_in_a_flat_folder(self):
        self.add_movie("A")
        self.baseline()
        folder = self.media / "flat"
        folder.mkdir()
        (folder / "abc-123.mp4").write_bytes(b"lower")
        (folder / "XYZ-789.mp4").write_bytes(b"other")
        nfo = self.write_nfo(folder, "ABC-123.nfo", "大小写同名", "ABC-123")
        self.add_item_row("guid-lower", "/host/flat/abc-123.mp4", "旧 lower")
        self.add_item_row("guid-xyz", "/host/flat/XYZ-789.mp4", "旧 xyz")

        summary = run_once(self.settings, lambda _: None, mode="scrape-batch",
                           paths=[str(folder)])

        self.assertEqual(summary["scope"], "batch")
        self.assertEqual(summary["updated"], 1)
        titles = self.titles()
        self.assertEqual(titles["guid-lower"], "大小写同名")
        self.assertEqual(titles["guid-xyz"], "旧 xyz")
        entries = {row["nfo_path"]: row for row in sync_state.entries()}
        self.assertEqual(entries[str(nfo.absolute())]["video_path"],
                         str((folder / "abc-123.mp4").absolute()))

    def test_directory_named_like_the_nfo_is_never_the_video(self):
        folder = self.media / "hijack"
        folder.mkdir()
        (folder / "ABC-123.mp4").write_bytes(b"real")
        (folder / "movie.mp4").mkdir()
        self.write_nfo(folder, "movie.nfo", "伪视频目录", "ABC-123")
        self.add_item_row("guid-real", "/host/hijack/ABC-123.mp4", "旧 real")

        summary = run_once(self.settings, lambda _: None, mode="full")

        self.assertEqual(summary["updated"], 1)
        self.assertEqual(self.titles()["guid-real"], "伪视频目录")
        self.assertEqual(self.only_entry()["video_path"],
                         str((folder / "ABC-123.mp4").absolute()))

    def test_pretend_video_directory_does_not_make_the_folder_mixed(self):
        from PIL import Image

        folder = self.media / "artwork"
        folder.mkdir()
        (folder / "ABC-123.mp4").write_bytes(b"real")
        (folder / "ZZZ-000.mp4").mkdir()
        self.write_nfo(folder, "ABC-123.nfo", "单片封面", "ABC-123")
        Image.new("RGB", (40, 60), (90, 30, 160)).save(folder / "poster.jpg", "JPEG")
        self.add_item_row("guid-art", "/host/artwork/ABC-123.mp4", "旧 art")

        summary = run_once(self.settings, lambda _: None, mode="full")

        self.assertEqual(summary["updated"], 1)
        self.assertEqual(len(list(self.img.rglob("poster-*.webp"))), 1)
        self.assertTrue(self.fetch("SELECT posters FROM item WHERE guid='guid-art'")[0]["posters"])

    def test_same_name_file_is_the_write_target_among_parts(self):
        folder = self.media / "exact"
        folder.mkdir()
        (folder / "ABC-123 CD1.mp4").write_bytes(b"part1")
        (folder / "ABC-123.mp4").write_bytes(b"whole")
        self.write_nfo(folder, "ABC-123.nfo", "同名正片", "ABC-123")
        self.add_item_row("guid-exact", "/host/exact/ABC-123.mp4", "旧 exact")
        self.add_item_row("guid-part", "/host/exact/ABC-123 CD1.mp4", "旧 part")

        summary = run_once(self.settings, lambda _: None, mode="full")

        self.assertEqual(summary["updated"], 1)
        titles = self.titles()
        self.assertEqual(titles["guid-exact"], "同名正片")
        self.assertEqual(titles["guid-part"], "旧 part")
        self.assertEqual(self.only_entry()["video_path"],
                         str((folder / "ABC-123.mp4").absolute()))

    def test_multipart_group_still_finds_the_registered_part(self):
        folder = self.media / "parts"
        folder.mkdir()
        (folder / "ABC-123 CD1.mp4").write_bytes(b"part1")
        (folder / "ABC-123 CD2.mp4").write_bytes(b"part2")
        self.write_nfo(folder, "movie.nfo", "分片影片", "ABC-123")
        self.add_item_row("guid-cd2", "/host/parts/ABC-123 CD2.mp4", "旧 cd2")

        summary = run_once(self.settings, lambda _: None, mode="full")

        self.assertEqual(summary["updated"], 1)
        self.assertEqual(self.titles()["guid-cd2"], "分片影片")
        self.assertEqual(self.only_entry()["video_path"],
                         str((folder / "ABC-123 CD2.mp4").absolute()))

    def test_enumeration_order_cannot_switch_the_written_file(self):
        first = self.media / "same1"
        second = self.media / "same2"
        first.mkdir()
        second.mkdir()
        (first / "ABC-123.mp4").write_bytes(b"one")
        (first / "ABC-123.mkv").write_bytes(b"one-mkv")
        (second / "ABC-123.mkv").write_bytes(b"two-mkv")
        (second / "ABC-123.mp4").write_bytes(b"two")
        self.write_nfo(first, "ABC-123.nfo", "同名多文件一", "ABC-123")
        self.write_nfo(second, "ABC-123.nfo", "同名多文件二", "ABC-123")
        for folder in (first, second):
            for suffix in (".mp4", ".mkv"):
                self.add_item_row("guid-%s%s" % (folder.name, suffix[1:]),
                                  "/host/%s/ABC-123%s" % (folder.name, suffix), "旧 " + folder.name)
        real_listdir = os.listdir

        def reversed_listdir(path):
            return list(reversed(real_listdir(path)))

        with patch("javsp_web.fnos_bridge.runner.os.listdir", side_effect=reversed_listdir):
            summary = run_once(self.settings, lambda _: None, mode="full")

        self.assertEqual(summary["updated"], 2)
        entries = sync_state.entries()
        self.assertEqual({Path(row["video_path"]).name for row in entries}, {"ABC-123.mkv"})
        titles = self.titles()
        self.assertEqual(titles["guid-same1mkv"], "同名多文件一")
        self.assertEqual(titles["guid-same2mkv"], "同名多文件二")
        self.assertEqual(titles["guid-same1mp4"], "旧 same1")
        self.assertEqual(titles["guid-same2mp4"], "旧 same2")

    def test_ambiguous_folder_is_skipped_with_a_reason_and_no_write(self):
        folder = self.media / "ambiguous"
        folder.mkdir()
        (folder / "ABC-123.mp4").write_bytes(b"a")
        (folder / "XYZ-789.mp4").write_bytes(b"b")
        self.write_nfo(folder, "movie.nfo", "通用资料", "ABC-123")
        self.add_item_row("guid-a", "/host/ambiguous/ABC-123.mp4", "旧 a")
        self.add_item_row("guid-b", "/host/ambiguous/XYZ-789.mp4", "旧 b")

        summary = run_once(self.settings, lambda _: None, mode="full")

        self.assertEqual((summary["updated"], summary["skipped"]), (0, 1))
        self.assertIn("多部影片", summary["results"][0]["detail"])
        self.assertEqual(self.titles(), {"guid-a": "旧 a", "guid-b": "旧 b"})
        self.assertEqual(self.only_entry()["video_path"], "")

    def test_unreadable_folder_fails_then_recovers_without_duplicates(self):
        self.add_movie("A")
        self.baseline()
        folder, video, nfo = self.movies["A"]
        before_item = self.full_item_row("A")
        before_counts = dict(self.fetch(
            "SELECT (SELECT COUNT(*) FROM person) AS people,"
            " (SELECT COUNT(*) FROM item_person) AS links")[0])
        real_listdir = os.listdir
        real_scandir = os.scandir
        real_iterdir = Path.iterdir

        def denied(path):
            return os.path.normcase(str(path)) == os.path.normcase(str(folder))

        def denied_listdir(path):
            if denied(path):
                raise PermissionError(13, "Permission denied")
            return real_listdir(path)

        def denied_scandir(path):
            if denied(path):
                raise PermissionError(13, "Permission denied")
            return real_scandir(path)

        def denied_iterdir(entry):
            if denied(entry):
                raise PermissionError(13, "Permission denied")
            return real_iterdir(entry)

        with patch("os.scandir", side_effect=denied_scandir), \
             patch("javsp_web.fnos_bridge.runner.os.listdir", side_effect=denied_listdir), \
             patch.object(Path, "iterdir", autospec=True, side_effect=denied_iterdir):
            failed = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual((failed["failed"], failed["updated"]), (1, 0))
        self.assertEqual(sync_state.pending_count(), 1)
        self.assertEqual(sync_state.stats()["known"], 1)
        self.assertEqual(self.full_item_row("A"), before_item)

        recovered = run_once(self.settings, lambda _: None, mode="manual")
        self.assertEqual((recovered["updated"], recovered["failed"]), (1, 0))
        self.assertEqual(sync_state.pending_count(), 0)
        self.assertEqual(self.titles()["guid-A"], "标题 A")
        self.assertEqual(dict(self.fetch(
            "SELECT (SELECT COUNT(*) FROM person) AS people,"
            " (SELECT COUNT(*) FROM item_person) AS links")[0]), before_counts)
        self.assertEqual(sync_state.entries()[0]["video_path"], str(video.absolute()))

    def test_partial_unmount_keeps_entries_and_restore_does_not_rewrite(self):
        self.add_movie("A")
        second = self.root / "media2"
        second.mkdir()
        self.settings.media_dirs = [str(self.media), str(second)]
        self.settings.path_map = {str(self.media): "/host", str(second): "/host2"}
        folder = second / "B"
        folder.mkdir()
        (folder / "B.mp4").write_bytes(b"b")
        self.write_nfo(folder, "B.nfo", "标题 B", "BBB-000")
        self.add_item_row("guid-B", "/host2/B/B.mp4", "旧 B")
        self.baseline()
        self.assertEqual(sync_state.stats()["known"], 2)
        a_before = self.full_item_row("A")
        b_before = self.full_item_row("B")

        offline = second.with_name(second.name + "-offline")
        second.rename(offline)
        try:
            summary = run_once(self.settings, lambda _: None, mode="manual")
        finally:
            offline.rename(second)

        self.assertEqual((summary["scope"], summary["updated"], summary["failed"]),
                         ("incremental", 0, 1))
        self.assertIn("媒体目录不可达", summary["results"][0]["detail"])
        self.assertEqual(sync_state.stats()["known"], 2)
        self.assertEqual(self.full_item_row("A"), a_before)
        self.assertEqual(self.full_item_row("B"), b_before)

        restored = run_once(self.settings, lambda _: None, mode="manual")
        self.assertEqual((restored["found"], restored["unchanged"], restored["failed"]),
                         (0, 2, 0))
        self.assertEqual(self.full_item_row("A"), a_before)
        self.assertEqual(self.full_item_row("B"), b_before)

    def test_empty_folder_and_nfo_only_directory_keep_their_rules(self):
        (self.media / "empty").mkdir()
        folder = self.media / "nfo-only"
        folder.mkdir()
        self.write_nfo(folder, "movie.nfo", "仅目录条目", "ABC-123")
        self.add_item_row("guid-dir", "/host/nfo-only", "旧目录", kind="Directory")

        summary = run_once(self.settings, lambda _: None, mode="full")

        self.assertEqual((summary["found"], summary["updated"]), (1, 1))
        self.assertEqual(self.titles()["guid-dir"], "仅目录条目")

    # ---------- 片库识别：含点完整同名 ----------

    def add_dotted_versions(self) -> tuple[Path, Path]:
        folder = self.media / "ABC-123"
        folder.mkdir()
        (folder / "ABC-123.mp4").write_bytes(b"plain")
        (folder / "ABC-123.1080p.mp4").write_bytes(b"multi-dot")
        nfo = folder / "ABC-123.1080p.nfo"
        nfo.write_text(NFO.replace("ABC-000", "ABC-123"), encoding="utf-8")
        self.add_item_row("guid-plain", "/host/ABC-123/ABC-123.mp4", "旧 plain")
        self.add_item_row("guid-multi", "/host/ABC-123/ABC-123.1080p.mp4", "旧 multi")
        return folder, nfo

    def test_dotted_stem_writes_the_full_name_version_under_reversed_listdir(self):
        folder, _ = self.add_dotted_versions()
        real_listdir = os.listdir

        def reversed_listdir(path):
            return list(reversed(real_listdir(path)))

        with patch("javsp_web.fnos_bridge.runner.os.listdir", side_effect=reversed_listdir):
            summary = run_once(self.settings, lambda _: None, mode="full")

        self.assertEqual((summary["updated"], summary["skipped"]), (1, 0))
        titles = self.titles()
        self.assertEqual(titles["guid-multi"], "测试标题")
        self.assertEqual(titles["guid-plain"], "旧 plain")
        self.assertEqual(self.only_entry()["video_path"],
                         str((folder / "ABC-123.1080p.mp4").absolute()))

    def test_state_signature_and_representative_ignore_directory_order(self):
        folder, nfo = self.add_dotted_versions()
        ext = self.settings.media_exts
        expected_video = str((folder / "ABC-123.1080p.mp4").absolute())
        expected_signature = sync_state.signature(str(nfo), ext)
        real_iterdir = Path.iterdir

        def reversed_iterdir(entry):
            return iter(list(reversed(list(real_iterdir(entry)))))

        with patch.object(Path, "iterdir", autospec=True, side_effect=reversed_iterdir):
            self.assertEqual(sync_state.signature(str(nfo), ext), expected_signature)
            self.assertEqual(sync_state._video_for_nfo(str(nfo), ext), expected_video)

    def test_movie_nfo_between_dotted_versions_is_ambiguous(self):
        folder = self.media / "ambiguous-dotted"
        folder.mkdir()
        (folder / "ABC-123.mp4").write_bytes(b"plain")
        (folder / "ABC-123.1080p.mp4").write_bytes(b"multi-dot")
        self.write_nfo(folder, "movie.nfo", "通用资料", "ABC-123")
        self.add_item_row("guid-plain", "/host/ambiguous-dotted/ABC-123.mp4", "旧 plain")
        self.add_item_row("guid-multi", "/host/ambiguous-dotted/ABC-123.1080p.mp4", "旧 multi")

        summary = run_once(self.settings, lambda _: None, mode="full")

        self.assertEqual((summary["updated"], summary["skipped"]), (0, 1))
        self.assertIn("多部影片", summary["results"][0]["detail"])
        self.assertEqual(self.titles(),
                         {"guid-plain": "旧 plain", "guid-multi": "旧 multi"})
        self.assertEqual(self.only_entry()["video_path"], "")


    # ---------- 增量发现：磁盘上有 NFO 但不在 entries/pending ----------

    def reset_item_to_raw_video(self, name: str) -> None:
        con = sqlite3.connect(self.db)
        con.execute(
            "UPDATE item SET type='Video', fetch_status='3', status='', posters=NULL,"
            " backdrops=NULL, title=?, overview='', nfo_path=NULL WHERE guid=?",
            (f"原始 Video {name}", f"guid-{name}"))
        con.commit()
        con.close()

    def test_incremental_discovers_unregistered_nfo_and_corrects_raw_video_row(self):
        """FPRE-131 形状：movie.nfo + 单视频已在磁盘，state 没记录，飞牛行仍是 Video。"""
        from PIL import Image

        self.add_movie("FPRE-131")
        self.baseline()
        self.assertEqual(sync_state.stats()["known"], 1)
        folder, video, nfo = self.movies["FPRE-131"]
        sync_state.forget(sync_state.key(str(nfo.absolute())))
        self.assertEqual(sync_state.stats()["known"], 0)
        self.reset_item_to_raw_video("FPRE-131")
        Image.new("RGB", (60, 90), (200, 30, 30)).save(folder / "poster.jpg", "JPEG")
        Image.new("RGB", (120, 60), (30, 200, 30)).save(folder / "fanart.jpg", "JPEG")
        logs = []

        summary = run_once(self.settings, logs.append, mode="manual")

        self.assertEqual(summary["scope"], "incremental")
        self.assertEqual((summary["discovered"], summary["found"], summary["updated"],
                          summary["skipped"], summary["failed"]), (1, 1, 1, 0, 0))
        row = self.full_item_row("FPRE-131")
        self.assertEqual(row["type"], "Movie")
        self.assertEqual(str(row["fetch_status"]), "1")
        self.assertEqual(str(row["status"]), "Released")
        self.assertEqual(row["title"], "标题 FPRE-131")
        self.assertTrue(row["posters"].endswith(".webp"))
        self.assertTrue(row["backdrops"].endswith(".webp"))
        self.assertEqual(len(list(self.img.rglob("poster-*.webp"))), 1)
        self.assertEqual(len(list(self.img.rglob("fanart-*.webp"))), 1)
        entries = sync_state.entries()
        self.assertEqual(len(entries), 1)
        self.assertEqual(entries[0]["nfo_path"], str(nfo.absolute()))
        self.assertEqual(entries[0]["status"], "succeeded")
        self.assertEqual(entries[0]["video_path"], str(video.absolute()))
        self.assertTrue(any("发现 1 条未登记的新 NFO" in line for line in logs))
        self.assertTrue(any("新发现的未登记 NFO" in item["detail"]
                            for item in summary["results"]))

        again = run_once(self.settings, lambda _: None, mode="manual")
        self.assertEqual((again["discovered"], again["found"], again["updated"]), (0, 0, 0))
        self.assertEqual(self.full_item_row("FPRE-131"), row)
        self.assertEqual(len(sync_state.entries()), 1)

    def test_incremental_discovery_is_bounded_and_rotates_with_cursor(self):
        self.add_movie("A")
        self.baseline()
        for name in ("N1", "N2", "N3"):
            self.add_movie(name)
        self.assertEqual(sync_state.stats()["known"], 1)

        with patch.object(runner_module, "DISCOVERY_LIMIT", 2):
            first = run_once(self.settings, lambda _: None, mode="manual")
            self.assertEqual((first["scope"], first["discovered"], first["updated"]),
                             ("incremental", 2, 2))
            self.assertEqual(len(first["results"]), 2)
            self.assertTrue(sync_state.discovery_cursor(), "剩余新条目应留游标供后续轮次")
            self.assertEqual(sync_state.stats()["known"], 3)

            second = run_once(self.settings, lambda _: None, mode="manual")
            self.assertEqual((second["discovered"], second["updated"]), (1, 1))
            self.assertEqual(sync_state.discovery_cursor(), "")
            self.assertEqual(sync_state.stats()["known"], 4)

            third = run_once(self.settings, lambda _: None, mode="manual")
            self.assertEqual((third["discovered"], third["found"], third["updated"]),
                             (0, 0, 0))

        processed = sorted({item["name"] for item in first["results"]}
                           | {item["name"] for item in second["results"]})
        self.assertEqual(processed, ["N1", "N2", "N3"])
        entries = {Path(row["nfo_path"]).parent.name for row in sync_state.entries()}
        self.assertEqual(entries, {"A", "N1", "N2", "N3"})
        self.assertEqual(self.titles()["guid-N3"], "标题 N3")

    def test_scrape_batch_does_not_process_unregistered_nfo(self):
        self.add_movie("A")
        self.baseline()
        self.add_movie("B")

        summary = run_once(self.settings, lambda _: None, mode="scrape-batch",
                           paths=[str(self.movies["A"][2])])

        self.assertEqual((summary["scope"], summary["discovered"], summary["found"]),
                         ("batch", 0, 0))
        self.assertEqual(self.titles()["guid-B"], "旧 B")
        self.assertEqual(sync_state.stats()["known"], 1)

        full = run_once(self.settings, lambda _: None, mode="full")
        self.assertEqual((full["scope"], full["found"], full["updated"]), ("full", 2, 2))
        self.assertEqual(self.titles()["guid-B"], "标题 B")

    def test_discovered_nfo_without_fnos_item_is_skipped_and_not_marked_succeeded(self):
        self.add_movie("A")
        self.baseline()
        folder = self.media / "GHOST"
        folder.mkdir()
        (folder / "GHOST.mp4").write_bytes(b"video-ghost")
        self.write_nfo(folder, "movie.nfo", "无飞牛条目", "GHOST-001")
        logs = []

        summary = run_once(self.settings, logs.append, mode="manual")

        self.assertEqual((summary["discovered"], summary["found"], summary["updated"],
                          summary["skipped"], summary["failed"]), (1, 1, 0, 1, 0))
        skipped = [row for row in sync_state.entries()
                   if row["nfo_path"] == str((folder / "movie.nfo").absolute())]
        self.assertEqual(len(skipped), 1)
        self.assertEqual(skipped[0]["status"], "skipped")
        self.assertIn("飞牛影视里还没有这个条目", summary["results"][0]["detail"])
        self.assertTrue(any("[跳过] GHOST" in line for line in logs))
        self.assertTrue(any("新发现的未登记 NFO" in item["detail"]
                            for item in summary["results"]))

        again = run_once(self.settings, lambda _: None, mode="manual")
        self.assertEqual((again["discovered"], again["found"], again["updated"]), (0, 0, 0))

    def test_discovered_broken_nfo_marks_failure_and_retries_from_pending(self):
        self.add_movie("A")
        self.baseline()
        folder = self.media / "BROKEN"
        folder.mkdir()
        (folder / "BROKEN.mp4").write_bytes(b"video-broken")
        nfo = folder / "movie.nfo"
        nfo.write_text("<movie><title>坏", encoding="utf-8")
        add_item(self.db, "guid-broken", "/host/BROKEN/BROKEN.mp4", "旧 broken")

        failed = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual((failed["discovered"], failed["found"], failed["updated"],
                          failed["failed"]), (1, 1, 0, 1))
        broken = [row for row in sync_state.entries()
                  if row["nfo_path"] == str(nfo.absolute())]
        self.assertEqual(len(broken), 1)
        self.assertEqual(broken[0]["status"], "failed")
        self.assertEqual(sync_state.pending_count(), 1)
        self.assertEqual(sync_state.stats()["retry"], 1)

        nfo.write_text(NFO.replace("测试标题", "修好后").replace("ABC-000", "BROKEN-001"),
                       encoding="utf-8")
        fixed = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual((fixed["discovered"], fixed["found"], fixed["updated"],
                          fixed["failed"]), (0, 1, 1, 0))
        self.assertEqual(
            self.fetch("SELECT title FROM item WHERE guid='guid-broken'")[0]["title"], "修好后")
        self.assertEqual(sync_state.pending_count(), 0)

    def test_dry_run_discovers_unregistered_nfo_without_state_or_db_writes(self):
        self.add_movie("A")
        self.baseline()
        self.add_movie("B")
        writes, traced = self.trace_state_writes()

        with traced:
            dry = run_once(self.settings, lambda _: None, dry_run=True, mode="manual")

        self.assertTrue(dry["dry_run"])
        self.assertEqual((dry["discovered"], dry["found"], dry["updated"]), (1, 1, 1))
        self.assertEqual(writes, [])
        self.assertEqual(sync_state.discovery_cursor(), "")
        self.assertEqual(self.titles()["guid-B"], "旧 B")
        self.assertEqual(len(sync_state.entries()), 1)


if __name__ == "__main__":
    unittest.main()
