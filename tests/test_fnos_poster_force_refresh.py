"""按影片定向强刷飞牛海报：版本路径、引用保护、回滚、并发与同步不回退。"""
from __future__ import annotations

import hashlib
import json
import os
import sqlite3
import tempfile
import threading
import unittest
import urllib.error
import urllib.request
from functools import partial
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
from io import BytesIO
from pathlib import Path
from unittest.mock import patch

from PIL import Image

from javsp_web import fnos_bridge_api, storage
from javsp_web.auth import current_user
from javsp_web.fnos_bridge import config as bridge_config
from javsp_web.fnos_bridge import refresh as poster_refresh
from javsp_web.fnos_bridge import runner
from javsp_web.fnos_bridge import state as sync_state
from javsp_web.fnos_bridge.manager import manager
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
  <title>合成影片</title>
  <originaltitle>SYNTHETIC</originaltitle>
  <plot>合成简介</plot>
  <runtime>120</runtime>
  <premiered>2026-01-02</premiered>
  <genre>合成类型</genre>
</movie>
"""
FILM_GUID = "a" * 32
DIR_GUID = "b" * 32
OTHER_GUID = "c" * 32


def create_db(path: Path) -> None:
    con = sqlite3.connect(path)
    con.execute("CREATE TABLE item (%s)" % ", ".join("%s TEXT" % name for name in ITEM_COLUMNS))
    con.execute("CREATE TABLE person (guid TEXT, lan TEXT, name TEXT, original_name TEXT, "
                "know_for_department TEXT, gender TEXT, profile_path TEXT, create_time TEXT, update_time TEXT)")
    con.execute('CREATE TABLE item_person (item_guid TEXT, person_guid TEXT, role TEXT, job TEXT, '
                '"order" TEXT, department TEXT)')
    con.execute("CREATE TABLE item_tag (item_guid TEXT, tag TEXT, type TEXT, "
                "PRIMARY KEY (item_guid, tag, type))")
    con.commit()
    con.close()


class Fixture(unittest.TestCase):
    """Synthetic film folder, fnOS database and image root; no NAS, no network."""

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.data = self.root / "data"
        self.data.mkdir()
        self._data = storage.DATA_DIR
        storage.DATA_DIR = self.data
        self.addCleanup(self._restore_storage)
        self.media = self.root / "media"
        self.folder = self.media / "ABC-123"
        self.folder.mkdir(parents=True)
        self.video = self.folder / "ABC-123.mp4"
        self.video.write_bytes(b"video-synthetic")
        self.nfo = self.folder / "movie.nfo"
        self.nfo.write_text(NFO, encoding="utf-8")
        self.img = self.root / "img"
        self.img.mkdir()
        self.db = self.root / "trimmedia.db"
        create_db(self.db)
        self.legacy = runner._artwork_relative(FILM_GUID, "poster")
        self.legacy_file = self.img / self.legacy.lstrip("/")
        self.legacy_file.parent.mkdir(parents=True)
        self.write_source((200, 30, 30))
        Image.new("RGB", (60, 90), (200, 30, 30)).save(self.legacy_file, "WEBP")
        self.rows([
            (FILM_GUID, "Video", "/host/ABC-123/ABC-123.mp4", self.legacy),
            (DIR_GUID, "Directory", "/host/ABC-123", self.legacy),
            (OTHER_GUID, "Video", "/host/ABC-123/OLD-NAME.mp4", "/zz/yy/poster-foreign.webp"),
        ])
        self.settings = bridge_config.BridgeSettings(
            enabled=True,
            media_dirs=[str(self.media)],
            path_map={str(self.folder): "/host/ABC-123"},
            trim_db=str(self.db),
            trim_img_dir=str(self.img),
            cron="5 2 * * *",
            download_actor_images=False,
            backup_db=False,
            plot_backfill_enabled=False,
            sync_subtitles=False,
        )
        manager._settings = self.settings
        self.addCleanup(self._restore_manager)
        self.task = {
            "id": "task-1",
            "progress": {"output": {"save_dir": str(self.folder)},
                         "metadata": {"dvdid": "ABC-123", "title": "合成影片"}},
            "file_organizer": {"organized_files": [str(self.video)]},
            "input_directory": str(self.folder),
        }
        self._resolve = patch.object(poster_refresh, "resolve_film", side_effect=lambda _id: self.task)
        self._resolve.start()
        self.addCleanup(self._resolve.stop)
        self._dirs = patch.object(poster_refresh, "DEFAULT_CACHE_DIRS", (str(self.root / "no-cache"),))
        self._dirs.start()
        self.addCleanup(self._dirs.stop)
        self._env = patch.dict(os.environ, {"JAVSP_FNOS_TRIM_CACHE_DIR": ""})
        self._env.start()
        self.addCleanup(self._env.stop)

    def _restore_storage(self):
        storage.DATA_DIR = self._data

    def _restore_manager(self):
        manager._settings = None

    def write_source(self, color, size=(60, 90), name="poster.jpg"):
        path = self.folder / name
        Image.new("RGB", size, color).save(path, "JPEG", quality=95)
        return path

    def rows(self, values):
        con = sqlite3.connect(self.db)
        con.execute("DELETE FROM item")
        for guid, kind, path, posters in values:
            con.execute("INSERT INTO item (guid,type,path,title,posters) VALUES (?,?,?,?,?)",
                        (guid, kind, path, "合成影片", posters))
        con.commit()
        con.close()

    def fetch(self, query, params=()):
        con = sqlite3.connect(self.db)
        con.row_factory = sqlite3.Row
        try:
            return con.execute(query, params).fetchall()
        finally:
            con.close()

    def poster(self, guid=FILM_GUID):
        rows = self.fetch("SELECT posters FROM item WHERE guid=?", (guid,))
        return str(rows[0]["posters"] or "") if rows else ""

    def target(self, relative):
        return self.img / relative.lstrip("/")

    def versioned_files(self):
        import re as _re
        pattern = _re.compile(r"poster-.+-v\d+\.webp$")
        return sorted(str(path.relative_to(self.img)).replace(os.sep, "/")
                      for path in self.img.rglob("poster-*.webp") if pattern.search(path.name))


class ForceRefreshTests(Fixture):
    def test_refresh_changes_url_to_new_versioned_file(self):
        before = self.poster()
        result = poster_refresh.refresh("task-1")

        self.assertTrue(result["ok"])
        self.assertTrue(result["poster"]["url_changed"])
        self.assertNotEqual(result["poster"]["rel"], before)
        self.assertEqual(result["poster"]["version"], 1)
        self.assertTrue(result["poster"]["rel"].endswith("-v1.webp"))
        self.assertEqual(self.poster(FILM_GUID), result["poster"]["rel"])
        self.assertEqual(self.poster(DIR_GUID), result["poster"]["rel"])
        self.assertEqual(result["poster"]["bytes"], self.target(result["poster"]["rel"]).stat().st_size)
        self.assertEqual(result["poster"]["sha256"],
                         hashlib.sha256(self.target(result["poster"]["rel"]).read_bytes()).hexdigest())
        self.assertFalse(self.target(before).exists(), "提交后无人引用的旧图应删除")
        self.assertTrue(result["old_file_removed"])
        self.assertIn(FILM_GUID, result["references"])
        self.assertIn(DIR_GUID, result["references"])

    def test_same_image_refresh_still_gets_a_new_url(self):
        first = poster_refresh.refresh("task-1")
        second = poster_refresh.refresh("task-1")

        self.assertNotEqual(first["poster"]["rel"], second["poster"]["rel"])
        self.assertEqual(second["poster"]["version"], 2)
        self.assertEqual(first["poster"]["sha256"], second["poster"]["sha256"],
                         "同一张源图重新编码应得到相同字节，但 URL 必须改变")
        self.assertTrue(second["poster"]["url_changed"])
        self.assertFalse(self.target(first["poster"]["rel"]).exists(),
                         "上一版本在无人引用后清理")

    def test_a_b_a_reuses_bytes_but_not_the_url(self):
        first = poster_refresh.refresh("task-1")
        self.write_source((30, 200, 30))
        second = poster_refresh.refresh("task-1")
        self.write_source((200, 30, 30))
        third = poster_refresh.refresh("task-1")

        self.assertEqual(first["poster"]["sha256"], third["poster"]["sha256"])
        self.assertNotEqual(first["poster"]["sha256"], second["poster"]["sha256"])
        self.assertNotEqual(first["poster"]["rel"], third["poster"]["rel"])
        self.assertEqual(third["poster"]["version"], 3)
        self.assertEqual(self.poster(), third["poster"]["rel"])
        self.assertEqual(self.poster(DIR_GUID), third["poster"]["rel"])

    def test_shared_reference_and_foreign_poster_are_protected(self):
        con = sqlite3.connect(self.db)
        con.execute("INSERT INTO item (guid,type,path,title,posters) VALUES (?,?,?,?,?)",
                    ("d" * 32, "Video", "/host/Other/other.mp4", "共享", self.legacy))
        con.commit()
        con.close()

        result = poster_refresh.refresh("task-1")

        self.assertEqual(self.poster("d" * 32), result["poster"]["rel"],
                         "共享旧路径的行必须一起指向新文件")
        self.assertEqual(self.poster(OTHER_GUID), "/zz/yy/poster-foreign.webp",
                         "指向其它图片的条目不能被改写")
        self.assertIn(OTHER_GUID, result["skipped"])
        self.assertEqual(result["references"], [FILM_GUID, DIR_GUID, "d" * 32])

    def test_foreign_film_poster_blocks_refresh(self):
        con = sqlite3.connect(self.db)
        con.execute("UPDATE item SET posters='/custom/manual-poster.webp' WHERE guid=?", (FILM_GUID,))
        con.commit()
        con.close()

        with self.assertRaises(poster_refresh.RefreshError) as caught:
            poster_refresh.refresh("task-1")

        self.assertEqual(caught.exception.status, 409)
        self.assertIn("外部/手动海报", str(caught.exception))
        self.assertEqual(self.legacy_file.read_bytes()[:4], b"RIFF")
        self.assertEqual(self.versioned_files(), [])

    def test_directory_only_foreign_poster_blocks_refresh(self):
        self.rows([
            (FILM_GUID, "Video", "/host/ABC-123/ABC-123.mp4", ""),
            (DIR_GUID, "Directory", "/host/ABC-123", "/custom/dir-poster.webp"),
        ])
        with self.assertRaises(poster_refresh.RefreshError) as caught:
            poster_refresh.refresh("task-1")
        self.assertEqual(caught.exception.status, 409)
        self.assertEqual(self.poster(DIR_GUID), "/custom/dir-poster.webp")
        self.assertEqual(self.versioned_files(), [])

    def test_manual_cover_marker_is_reported_and_source_untouched(self):
        marker = self.folder / poster_refresh.MANUAL_MARKER
        marker.write_text("{}", encoding="utf-8")
        original = (self.folder / "poster.jpg").read_bytes()

        result = poster_refresh.refresh("task-1")

        self.assertTrue(result["manual"])
        self.assertEqual((self.folder / "poster.jpg").read_bytes(), original)
        self.assertTrue(marker.is_file())
        self.assertEqual(poster_refresh.inspect("task-1")["manual"], True)

    def test_commit_failure_rolls_back_and_keeps_the_old_image(self):
        old_bytes = self.legacy_file.read_bytes()
        with patch.object(poster_refresh, "_apply_references",
                          side_effect=poster_refresh.RefreshError("数据库繁忙", 503)):
            with self.assertRaises(poster_refresh.RefreshError):
                poster_refresh.refresh("task-1")

        self.assertEqual(self.poster(), self.legacy)
        self.assertEqual(self.poster(DIR_GUID), self.legacy)
        self.assertEqual(self.legacy_file.read_bytes(), old_bytes)
        self.assertEqual(self.versioned_files(), [], "失败时新文件必须清理")

    def test_encode_failure_leaves_the_database_untouched(self):
        with patch.object(poster_refresh, "_encode_webp", side_effect=OSError("disk full")):
            with self.assertRaises(OSError):
                poster_refresh.refresh("task-1")

        self.assertEqual(self.poster(), self.legacy)
        self.assertEqual(self.poster(DIR_GUID), self.legacy)
        self.assertTrue(self.legacy_file.is_file())
        self.assertEqual(list(self.img.rglob("*.tmp")), [])

    def test_concurrent_refresh_is_serialized_and_monotonic(self):
        results, errors = [], []

        def worker():
            try:
                results.append(poster_refresh.refresh("task-1"))
            except Exception as exc:  # noqa: BLE001 - surfaced below
                errors.append(exc)

        threads = [threading.Thread(target=worker) for _ in range(2)]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join(20)

        self.assertEqual(errors, [])
        self.assertEqual(sorted(item["poster"]["version"] for item in results), [1, 2])
        self.assertEqual(self.poster(), max(results, key=lambda item: item["poster"]["version"])["poster"]["rel"])
        registry = json.loads((self.data / poster_refresh.VERSIONS_FILE).read_text(encoding="utf-8"))
        self.assertEqual(registry[FILM_GUID]["poster"]["version"], 2)
        self.assertEqual(registry[FILM_GUID]["version"], 2, "注册表保留扁平字段兼容读取")
        self.assertEqual(len(self.versioned_files()), 1, "只保留当前引用的版本")

    def test_missing_cache_mount_reports_a_detection_boundary(self):
        result = poster_refresh.refresh("task-1")

        self.assertFalse(result["cache"]["mounted"])
        self.assertEqual(result["cache"]["invalidated"], 0)
        self.assertEqual(result["mechanism"], "versioned_path")
        self.assertTrue(any("没有读取或删除缓存" in value for value in result["boundary"]))
        self.assertTrue(result["cache"]["note"])
        self.assertFalse(result["cache"]["supported"])

    def test_mounted_cache_purges_only_this_film(self):
        cache = self.root / "cache"
        cache.mkdir()
        mine = cache / ("thumb-%s-400.webp" % FILM_GUID)
        other = cache / ("thumb-%s-400.webp" % ("e" * 32))
        mine.write_bytes(b"old-400")
        other.write_bytes(b"old-400")
        with patch.dict(os.environ, {"JAVSP_FNOS_TRIM_CACHE_DIR": str(cache)}):
            result = poster_refresh.refresh("task-1")

        self.assertTrue(result["cache"]["mounted"])
        self.assertTrue(result["cache"]["supported"])
        self.assertEqual(result["cache"]["invalidated"], 1)
        self.assertEqual(result["mechanism"], "targeted_cache+versioned_path")
        self.assertFalse(mine.exists())
        self.assertTrue(other.is_file())

    def test_missing_database_returns_an_explicit_boundary(self):
        self.settings.trim_db = str(self.root / "missing.db")
        with self.assertRaises(poster_refresh.RefreshError) as caught:
            poster_refresh.refresh("task-1")
        self.assertEqual(caught.exception.status, 503)
        self.assertIn("数据库不存在", str(caught.exception))

    def test_inspect_is_read_only_and_reports_version(self):
        result = poster_refresh.refresh("task-1")
        status = poster_refresh.inspect("task-1")
        self.assertEqual(status["poster"]["version"], 1)
        self.assertEqual(status["poster"]["rel"], self.poster())
        self.assertFalse(status["reverted"])
        self.assertFalse(status["cache"]["mounted"])
        self.assertTrue(self.target(result["poster"]["rel"]).is_file())


class SyncNoRevertTests(Fixture):
    """Official bridge chain (166-B) stays untouched; the default next sync keeps the pin."""

    def baseline(self):
        summary = run_once(self.settings, lambda _: None, mode="full")
        self.assertEqual(summary["updated"], 1)
        self.assertNotEqual(self.poster(FILM_GUID), self.legacy,
                            "同步写入链也必须使用版本化路径")
        return summary

    def test_incremental_sync_keeps_the_versioned_url(self):
        self.baseline()
        result = poster_refresh.refresh("task-1")
        versioned = result["poster"]["rel"]
        stored = {row["nfo_path"]: json.loads(row["artwork"] or "{}")
                  for row in sync_state.entries()}
        self.assertEqual(stored[str(self.nfo.absolute())]["poster"]["rel"], versioned)

        summary = run_once(self.settings, lambda _: None, mode="manual")

        self.assertEqual(summary["found"], 0)
        self.assertEqual(self.poster(FILM_GUID), versioned)
        self.assertTrue(self.target(versioned).is_file())

    def test_scrape_batch_with_unchanged_signature_keeps_the_versioned_url(self):
        self.baseline()
        result = poster_refresh.refresh("task-1")
        versioned = result["poster"]["rel"]
        sync_state.enqueue([str(self.video)], "scrape")

        summary = run_once(self.settings, lambda _: None, mode="scrape-batch", paths=[str(self.video)])

        self.assertEqual(summary["found"], 0)
        self.assertEqual(summary["unchanged"], 1)
        self.assertEqual(self.poster(FILM_GUID), versioned)

    def test_full_sync_keeps_the_versioned_url(self):
        self.baseline()
        result = poster_refresh.refresh("task-1")
        versioned = result["poster"]["rel"]

        run_once(self.settings, lambda _: None, mode="full")

        self.assertEqual(self.poster(FILM_GUID), versioned,
                         "全库同步不能把强刷 pin 改回固定/旧路径")
        self.assertEqual(self.poster(DIR_GUID), versioned)
        status = poster_refresh.inspect("task-1")
        self.assertFalse(status["reverted"])
        self.assertEqual(status["pin"]["rel"], versioned)
        self.assertTrue(self.target(versioned).is_file())

    def test_source_change_after_refresh_advances_the_version(self):
        self.baseline()
        result = poster_refresh.refresh("task-1")
        versioned = result["poster"]["rel"]

        self.write_source((30, 200, 30))
        run_once(self.settings, lambda _: None, mode="full")

        current = self.poster(FILM_GUID)
        self.assertNotEqual(current, versioned, "源图变化后同步也必须换 URL")
        self.assertEqual(self.poster(DIR_GUID), current)
        self.assertFalse(self.target(versioned).exists(), "无人引用的旧版本应清理")
        self.assertEqual(self.versioned_files(), [current.lstrip("/")])
        status = poster_refresh.inspect("task-1")
        self.assertFalse(status["reverted"])
        self.assertEqual(status["pin"]["rel"], current)

    def test_full_sync_restores_the_pin_without_a_stamp(self):
        self.baseline()
        result = poster_refresh.refresh("task-1")
        versioned = result["poster"]["rel"]
        con = sqlite3.connect(sync_state.state_path())
        con.execute("UPDATE entries SET artwork='{}'")
        con.commit()
        con.close()

        run_once(self.settings, lambda _: None, mode="full")

        self.assertEqual(self.poster(FILM_GUID), versioned,
                         "写入戳丢失时也必须从注册表恢复强刷 pin")
        self.assertEqual(self.poster(DIR_GUID), versioned)
        self.assertEqual(self.versioned_files(), [versioned.lstrip("/")],
                         "恢复 pin 不能新建版本文件")

    def test_scheduled_full_sync_keeps_the_pin(self):
        self.settings.schedule_mode = "full"
        self.baseline()
        result = poster_refresh.refresh("task-1")
        versioned = result["poster"]["rel"]

        run_once(self.settings, lambda _: None, mode="scheduled")

        self.assertEqual(self.poster(FILM_GUID), versioned)
        self.assertEqual(self.versioned_files(), [versioned.lstrip("/")])

    def test_real_http_request_serves_the_new_bytes(self):
        self.baseline()
        result = poster_refresh.refresh("task-1")
        relative = result["poster"]["rel"]

        handler = partial(SimpleHTTPRequestHandler, directory=str(self.img))
        server = ThreadingHTTPServer(("127.0.0.1", 0), handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        base = "http://127.0.0.1:%d" % server.server_address[1]

        with urllib.request.urlopen(base + relative) as response:
            body = response.read()
        with Image.open(BytesIO(body)) as image:
            self.assertEqual(image.size, (60, 90))
        self.assertEqual(hashlib.sha256(body).hexdigest(), result["poster"]["sha256"])
        with self.assertRaises(urllib.error.HTTPError) as caught:
            urllib.request.urlopen(base + self.legacy)
        self.assertEqual(caught.exception.code, 404)


def build_client(role="admin"):
    from fastapi import FastAPI
    from fastapi.testclient import TestClient

    app = FastAPI()
    app.include_router(fnos_bridge_api.router)
    app.dependency_overrides[current_user] = lambda: {"username": role, "role": role}
    return TestClient(app)


class PosterRefreshApiTests(Fixture):
    def test_status_requires_login(self):
        from fastapi import FastAPI
        from fastapi.testclient import TestClient

        app = FastAPI()
        app.include_router(fnos_bridge_api.router)
        client = TestClient(app)
        response = client.get("/api/fnos-bridge/poster/status", params={"task_id": "task-1"})
        self.assertEqual(response.status_code, 401)

    def test_operator_can_refresh_and_read_status(self):
        client = build_client("operator")
        status = client.get("/api/fnos-bridge/poster/status", params={"task_id": "task-1"})
        self.assertEqual(status.status_code, 200)
        self.assertEqual(status.json()["poster"]["rel"], self.legacy)

        response = client.post("/api/fnos-bridge/poster/refresh", json={"task_id": "task-1"})
        self.assertEqual(response.status_code, 200)
        payload = response.json()
        self.assertTrue(payload["poster"]["url_changed"])
        self.assertEqual(self.poster(), payload["poster"]["rel"])

    def test_viewer_cannot_refresh(self):
        client = build_client("user")
        status = client.get("/api/fnos-bridge/poster/status", params={"task_id": "task-1"})
        self.assertEqual(status.status_code, 200)
        response = client.post("/api/fnos-bridge/poster/refresh", json={"task_id": "task-1"})
        self.assertEqual(response.status_code, 403)
        self.assertEqual(self.poster(), self.legacy)

    def test_missing_task_id_is_rejected(self):
        response = build_client().post("/api/fnos-bridge/poster/refresh", json={})
        self.assertEqual(response.status_code, 400)

    def test_refresh_error_maps_to_http_status(self):
        self.settings.trim_db = str(self.root / "missing.db")
        response = build_client().post("/api/fnos-bridge/poster/refresh", json={"task_id": "task-1"})
        self.assertEqual(response.status_code, 503)
        self.assertIn("数据库不存在", response.json()["detail"])


if __name__ == "__main__":
    unittest.main()