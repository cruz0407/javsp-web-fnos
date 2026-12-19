"""#164 B: 飞牛同步的重复写入、目标漂移与旧海报修复。

这些用例直接统计飞牛影视库的业务 SQL 与图片复制次数，并用独立 SQLite
（以及独立状态库目录）复现，不接触生产库。
"""
from __future__ import annotations

import io
import os
import sqlite3
import tempfile
import threading
import unittest
from contextlib import closing, contextmanager
from pathlib import Path
from unittest.mock import patch

from fastapi import FastAPI
from fastapi.testclient import TestClient
from PIL import Image

from javsp_web import fnos_bridge_api, storage
from javsp_web.auth import current_user
from javsp_web.fnos_bridge import config as bridge_config
from javsp_web.fnos_bridge import runner as bridge_runner
from javsp_web.fnos_bridge import state as sync_state
from javsp_web.fnos_bridge import trimdb as sync_trimdb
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
  <title>{title}</title>
  <originaltitle>ORIG {code}</originaltitle>
  <uniqueid type="num" default="true">{code}</uniqueid>
  <plot>{code} 的简介</plot>
  <runtime>120</runtime>
  <premiered>2026-01-02</premiered>
  <genre>剧情</genre>
  <actor><name>演员一</name></actor>
</movie>
"""

WRITE_WORDS = {"INSERT", "UPDATE", "DELETE", "REPLACE"}


def create_db(path: Path) -> None:
    connection = sqlite3.connect(path)
    connection.execute("CREATE TABLE item (%s)" % ", ".join("%s TEXT" % name for name in ITEM_COLUMNS))
    connection.execute(
        "CREATE TABLE person (guid TEXT, lan TEXT, name TEXT, original_name TEXT,"
        " know_for_department TEXT, gender TEXT, profile_path TEXT,"
        " create_time TEXT, update_time TEXT)")
    connection.execute(
        'CREATE TABLE item_person (item_guid TEXT, person_guid TEXT, role TEXT,'
        ' job TEXT, "order" TEXT, department TEXT)')
    connection.execute(
        "CREATE TABLE item_tag (item_guid TEXT, tag TEXT, type TEXT,"
        " PRIMARY KEY (item_guid, tag, type))")
    connection.commit()
    connection.close()


class FnosWriteTests(unittest.TestCase):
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
            overwrite=True,
            sync_subtitles=False,
            plot_backfill_enabled=False,
        )
        from javsp_web.fnos_bridge.manager import manager as global_manager
        self.enterContext(patch.object(global_manager, "_settings", self.settings))
        self.movies: dict[str, tuple[Path, Path]] = {}

    # ---------- 夹具 ----------

    def add_movie(self, name: str, *, poster=(200, 30, 30)) -> Path:
        folder = self.media / name
        folder.mkdir()
        (folder / f"{name}.mp4").write_bytes(b"video-" + name.encode())
        code = "TEST-%03d" % (len(self.movies) + 1)
        (folder / "movie.nfo").write_text(
            NFO.format(title=f"标题 {name}", code=code), encoding="utf-8")
        Image.new("RGB", (60, 90), poster).save(folder / "poster.jpg", "JPEG")
        Image.new("RGB", (120, 60), (30, 200, 30)).save(folder / "fanart.jpg", "JPEG")
        connection = sqlite3.connect(self.db)
        try:
            connection.execute(
                "INSERT INTO item (guid,type,path,title) VALUES (?,?,?,?)",
                (f"guid-{name}", "Video", f"/host/{name}/{name}.mp4", f"旧 {name}"))
            connection.execute(
                "INSERT INTO item (guid,type,path,title) VALUES (?,?,?,?)",
                (f"guid-dir-{name}", "Directory", f"/host/{name}", f"旧目录 {name}"))
            connection.commit()
        finally:
            connection.close()
        self.movies[name] = (folder, folder / "movie.nfo")
        return folder

    def fetch(self, query, params=()):
        connection = sqlite3.connect(self.db)
        connection.row_factory = sqlite3.Row
        try:
            return connection.execute(query, params).fetchall()
        finally:
            connection.close()

    def item(self, guid: str) -> dict:
        rows = self.fetch("SELECT * FROM item WHERE guid=?", (guid,))
        return dict(rows[0]) if rows else {}

    def run_sync(self, mode="manual", **kwargs) -> dict:
        return run_once(self.settings, lambda _: None, mode=mode, **kwargs)

    def baseline(self) -> dict:
        return self.run_sync(mode="full")

    def snapshot(self) -> dict:
        tables = {
            "item": self.fetch("SELECT * FROM item ORDER BY guid"),
            "person": self.fetch("SELECT * FROM person ORDER BY guid"),
            "item_person": self.fetch("SELECT * FROM item_person ORDER BY item_guid, person_guid"),
            "item_tag": self.fetch("SELECT * FROM item_tag ORDER BY item_guid, tag"),
        }
        rows = {table: [dict(row) for row in values] for table, values in tables.items()}
        files = {}
        for path in sorted(self.img.rglob("*.webp")):
            files[str(path.relative_to(self.img))] = (path.read_bytes(), path.stat().st_mtime_ns)
        return {"rows": rows, "files": files,
                "entries": sorted((row["key"], row["status"], row["artwork"])
                                  for row in sync_state.entries())}

    @contextmanager
    def trace_business(self):
        """Record only real writes (INSERT/UPDATE/DELETE/REPLACE) to the fnOS DB."""
        writes: list[str] = []
        database = str(self.db)
        real_connect = sqlite3.connect

        def traced_connect(path, *args, **kwargs):
            connection = real_connect(path, *args, **kwargs)
            if str(path) == database:
                def record(statement):
                    text = " ".join(str(statement).split())
                    if text and text.split(" ", 1)[0].upper() in WRITE_WORDS:
                        writes.append(text)

                connection.set_trace_callback(record)
            return connection

        with patch.object(sqlite3, "connect", side_effect=traced_connect):
            yield writes

    @contextmanager
    def trace_copies(self):
        copies: list[str] = []
        real_write = bridge_runner._write_webp

        def tracked(*args, **kwargs):
            result = real_write(*args, **kwargs)
            if result:
                copies.append(str(args[2] if len(args) > 2 else kwargs.get("relative")))
            return result

        with patch.object(bridge_runner, "_write_webp", side_effect=tracked):
            yield copies

    @staticmethod
    def copied_kinds(copies: list[str]) -> list[str]:
        return [Path(path).name.split("-", 1)[0] for path in copies]

    def assertPixel(self, guid: str, expected, message: str = "") -> None:
        pixel = self.webp_pixel(guid)
        self.assertTrue(all(abs(a - b) <= 8 for a, b in zip(pixel, expected)),
                        "%s（实际 %s）" % (message, pixel))

    def webp_pixel(self, guid: str, kind: str = "poster"):
        relative = self.item(guid)["posters" if kind == "poster" else "backdrops"]
        target = self.img / relative.lstrip("/")
        with Image.open(target) as image:
            return image.convert("RGB").getpixel((0, 0))

    def assert_zero_writes(self, mode="full", **kwargs):
        before = self.snapshot()
        with self.trace_business() as writes, self.trace_copies() as copies:
            summary = self.run_sync(mode=mode, **kwargs)
        self.assertEqual(writes, [], "同数据同步不得产生业务 SQL")
        self.assertEqual(copies, [], "同数据同步不得复制图片")
        self.assertEqual(self.snapshot(), before)
        return summary

    # ---------- 常规幂等 ----------

    def test_second_full_sync_walks_but_writes_nothing(self):
        self.add_movie("A")
        first = self.baseline()
        self.assertEqual((first["found"], first["updated"]), (1, 1))
        self.assertEqual(len(self.fetch("SELECT guid FROM item WHERE posters IS NOT NULL")), 2)
        real_collect = bridge_runner.collect_nfo_files
        walked: list[int] = []

        def collect(*args, **kwargs):
            result = real_collect(*args, **kwargs)
            walked.append(len(result))
            return result

        with patch.object(bridge_runner, "collect_nfo_files", side_effect=collect):
            second = self.assert_zero_writes(mode="full")

        self.assertEqual(walked, [1], "全库模式仍必须遍历媒体目录")
        self.assertEqual((second["found"], second["updated"]), (1, 1))
        self.assertEqual(len(sync_state.entries()), 1)
        self.assertEqual(len(self.fetch("SELECT guid FROM item")), 2)
        self.assertEqual(len(self.fetch("SELECT * FROM item_tag")), 1)
        self.assertEqual(len(self.fetch("SELECT * FROM item_person")), 1)

    def test_incremental_after_full_is_a_no_op_and_rewrites_nothing(self):
        self.add_movie("A")
        self.baseline()
        real_collect = bridge_runner.collect_nfo_files
        walked: list[int] = []

        def collect(*args, **kwargs):
            result = real_collect(*args, **kwargs)
            walked.append(len(result))
            return result

        with patch.object(bridge_runner, "collect_nfo_files", side_effect=collect):
            summary = self.assert_zero_writes(mode="manual")
        self.assertEqual(walked, [1], "增量只做一次轻量发现，不重复处理已登记条目")
        self.assertEqual(
            (summary["scope"], summary["found"], summary["updated"], summary["discovered"]),
            ("incremental", 0, 0, 0))

    def test_single_movie_change_touches_only_that_movie(self):
        self.add_movie("A")
        self.add_movie("B")
        self.baseline()
        folder_a, nfo_a = self.movies["A"]
        b_before = self.item("guid-B")
        nfo_a.write_text(nfo_a.read_text(encoding="utf-8").replace("标题 A", "改后的 A"),
                         encoding="utf-8")
        Image.new("RGB", (60, 90), (30, 30, 210)).save(folder_a / "poster.jpg", "JPEG")

        with self.trace_business() as writes, self.trace_copies() as copies:
            summary = self.run_sync(mode="manual")

        self.assertEqual((summary["found"], summary["updated"]), (1, 1))
        self.assertEqual(self.copied_kinds(copies), ["poster"], "只应重写变更的封面，背景图不动")
        self.assertTrue(all("guid-A" in statement or "guid-dir-A" in statement
                            for statement in writes), writes)
        self.assertEqual(self.item("guid-B"), b_before)
        self.assertEqual(self.item("guid-dir-B")["posters"], b_before["posters"])
        self.assertEqual(self.item("guid-A")["title"], "改后的 A")
        self.assertPixel("guid-A", (30, 30, 210), "新封面应为蓝色")

        self.assert_zero_writes(mode="manual")

    # ---------- 目标缺失 / 漂移 ----------

    def test_missing_target_file_is_repaired_without_a_signature_change(self):
        self.add_movie("A")
        self.baseline()
        target = next(self.img.rglob("poster-*.webp"))
        target.unlink()
        self.assertTrue(sync_state.signature(
            str(self.movies["A"][1]), self.settings.media_exts),
            "NFO 签名本身不会因为飞牛图片目录缺失而变化")

        with self.trace_business() as writes, self.trace_copies() as copies:
            summary = self.run_sync(mode="manual")

        self.assertEqual((summary["found"], summary["updated"]), (1, 1))
        self.assertEqual(len(copies), 1, "缺失的封面必须重建")
        self.assertTrue(target.is_file())
        self.assertEqual(self.item("guid-A")["posters"], self.item("guid-dir-A")["posters"])
        self.assertTrue(any("posters" in statement for statement in writes))

        self.assert_zero_writes(mode="manual")

    def test_directory_reference_drift_is_repaired_without_copying_the_image(self):
        self.add_movie("A")
        self.baseline()
        connection = sqlite3.connect(self.db)
        try:
            connection.execute("UPDATE item SET posters='' WHERE guid='guid-dir-A'")
            connection.commit()
        finally:
            connection.close()

        with self.trace_copies() as copies:
            summary = self.run_sync(mode="manual")

        self.assertEqual(summary["updated"], 1)
        self.assertEqual(copies, [], "文件仍在时必须复用，不得重新编码")
        self.assertEqual(self.item("guid-dir-A")["posters"], self.item("guid-A")["posters"])

        self.assert_zero_writes(mode="manual")

    def test_new_item_guid_is_repaired_to_the_new_target(self):
        self.add_movie("A")
        self.baseline()
        old_poster = self.item("guid-A")["posters"]
        connection = sqlite3.connect(self.db)
        try:
            connection.execute("UPDATE item SET guid='guid-A2' WHERE guid='guid-A'")
            connection.commit()
        finally:
            connection.close()

        summary = self.run_sync(mode="manual")

        self.assertEqual(summary["updated"], 1)
        row = self.item("guid-A2")
        self.assertTrue(row["posters"].rsplit("/", 1)[-1].startswith("poster-guid-A2-"), row["posters"])
        self.assertNotEqual(row["posters"], old_poster)
        self.assertEqual(self.item("guid-dir-A")["posters"], row["posters"])
        pixel = self.webp_pixel("guid-A2")
        self.assertTrue(all(abs(a - b) <= 8 for a, b in zip(pixel, (200, 30, 30))), pixel)
        self.assertTrue((self.img / row["posters"].lstrip("/")).is_file())

        self.assert_zero_writes(mode="manual")

    # ---------- 图片写入失败 ----------

    def test_webp_failure_is_not_marked_as_success_and_retries(self):
        self.add_movie("A")
        self.baseline()
        folder, _ = self.movies["A"]
        Image.new("RGB", (60, 90), (250, 10, 10)).save(folder / "poster.jpg", "JPEG")

        with patch.object(bridge_runner, "_write_webp", return_value=None):
            failed = self.run_sync(mode="manual")

        self.assertEqual((failed["failed"], failed["updated"]), (1, 0))
        self.assertEqual(sync_state.pending_count(), 1)
        self.assertEqual(sync_state.pending_entries()[0]["attempts"], 1)
        self.assertEqual(sync_state.entries()[0]["status"], "failed")

        retried = self.run_sync(mode="manual")
        self.assertEqual((retried["failed"], retried["updated"]), (0, 1))
        self.assertEqual(sync_state.pending_count(), 0)
        self.assertPixel("guid-A", (250, 10, 10), "重试后必须是新封面")

        self.assert_zero_writes(mode="manual")

    def test_same_size_same_mtime_poster_change_is_repaired_by_full_sync(self):
        folder = self.media / "A"
        folder.mkdir()
        (folder / "A.mp4").write_bytes(b"video-A")
        nfo = folder / "movie.nfo"
        nfo.write_text(NFO.format(title="标题 A", code="TEST-001"), encoding="utf-8")
        connection = sqlite3.connect(self.db)
        try:
            connection.execute(
                "INSERT INTO item (guid,type,path,title) VALUES (?,?,?,?)",
                ("guid-A", "Video", "/host/A/A.mp4", "旧 A"))
            connection.commit()
        finally:
            connection.close()
        first = io.BytesIO()
        Image.new("RGB", (40, 60), (10, 10, 10)).save(first, "PNG")
        second = io.BytesIO()
        Image.new("RGB", (40, 60), (240, 240, 240)).save(second, "PNG")
        payload = first.getvalue()
        replacement = second.getvalue()
        length = max(len(payload), len(replacement))
        image = folder / "poster.png"
        image.write_bytes(payload + b"\0" * (length - len(payload)))
        stamp = image.stat().st_mtime_ns
        self.baseline()

        image.write_bytes(replacement + b"\0" * (length - len(replacement)))
        os.utime(image, ns=(stamp, stamp))
        self.assertEqual(image.stat().st_size, length)
        self.assertEqual(image.stat().st_mtime_ns, stamp)

        with self.trace_copies() as copies:
            summary = self.run_sync(mode="full")

        self.assertEqual(summary["updated"], 1)
        self.assertEqual(self.copied_kinds(copies), ["poster"], "内容哈希要识别同名同尺寸的旧图")
        self.assertGreater(self.webp_pixel("guid-A")[0], 180, "必须换成实际新图")

        self.assert_zero_writes(mode="full")

    # ---------- 自动触发 ----------

    def test_scrape_completion_updates_artwork_incrementally_once(self):
        self.add_movie("A")
        self.add_movie("B")
        self.baseline()
        folder_a, _ = self.movies["A"]
        b_before = self.item("guid-B")
        Image.new("RGB", (60, 90), (10, 220, 10)).save(folder_a / "poster.jpg", "JPEG")

        bridge = BridgeManager()
        bridge._settings = self.settings
        self.assertTrue(bridge.notify_scrape_completed([str(folder_a)]))
        self.assertEqual(sync_state.pending_count(), 1)

        with self.trace_copies() as copies:
            summary = self.run_sync(mode="scrape-batch", paths=[str(folder_a)])

        self.assertEqual((summary["scope"], summary["updated"]), ("batch", 1))
        self.assertEqual(self.copied_kinds(copies), ["poster"])
        self.assertEqual(sync_state.pending_count(), 0)
        self.assertEqual(self.item("guid-B"), b_before)
        self.assertPixel("guid-A", (10, 220, 10), "自动触发后飞牛应拿到新封面")

        self.assert_zero_writes(mode="scrape-batch", paths=[str(folder_a)])

    # ---------- 并发点击 ----------

    def test_concurrent_manual_runs_are_serialized(self):
        bridge = BridgeManager()
        bridge._settings = self.settings
        started = threading.Event()
        release = threading.Event()
        calls: list[int] = []

        def blocking_run(*args, **kwargs):
            calls.append(1)
            started.set()
            release.wait(5)
            return {"found": 0, "updated": 0, "skipped": 0, "failed": 0, "results": []}

        with patch("javsp_web.fnos_bridge.manager.run_once", side_effect=blocking_run):
            first = bridge.run_now(mode="full")
            self.assertTrue(first["started"])
            self.assertTrue(started.wait(5))
            second = bridge.run_now(mode="full")
            self.assertFalse(second["started"])
            release.set()
            bridge.wait_idle(5)

        self.assertEqual(len(calls), 1, "并发点击只能启动一次同步")


def build_status_client() -> TestClient:
    app = FastAPI()
    app.include_router(fnos_bridge_api.router)
    app.dependency_overrides[current_user] = lambda: {"username": "admin", "role": "admin"}
    return TestClient(app)


class StatusPollingTests(unittest.TestCase):
    """GET /status 是纯只读查询：轮询不得启动、恢复或入队任何批次。"""

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.data = Path(temporary.name)
        self.enterContext(patch.object(storage, "DATA_DIR", self.data))
        self.settings = bridge_config.BridgeSettings(
            enabled=True,
            media_dirs=[],
            path_map={},
            trim_db=str(self.data / "trimmedia.db"),
            trim_img_dir=str(self.data / "img"),
            cron="5 2 * * *",
            backup_db=False,
        )
        self.bridge = BridgeManager()
        self.bridge._settings = self.settings
        self.addCleanup(self.bridge.stop)
        self.enterContext(patch.object(fnos_bridge_api, "manager", self.bridge))
        self.client = build_status_client()

    def poll(self, times: int = 1, *, expect_resume: bool = False) -> None:
        for _ in range(times):
            response = self.client.get("/api/fnos-bridge/status")
            self.assertEqual(response.status_code, 200)
            payload = response.json()
            self.assertEqual(payload["resume_pending"], expect_resume, "轮询不得自行安排恢复")
            self.assertFalse(payload["syncing"], "轮询不得启动同步")

    def batches(self) -> list[dict]:
        path = sync_state.state_path()
        if not path.exists():
            return []
        connection = sqlite3.connect(path)
        try:
            connection.row_factory = sqlite3.Row
            return [dict(row) for row in connection.execute("SELECT * FROM batches ORDER BY started_at")]
        finally:
            connection.close()

    def test_hundred_status_polls_create_nothing(self):
        with patch("javsp_web.fnos_bridge.manager.run_once",
                   side_effect=AssertionError("轮询不得启动同步")) as run:
            self.poll(100)
        run.assert_not_called()
        self.assertEqual(self.batches(), [])
        self.assertFalse(sync_state.state_path().exists(), "轮询不应创建增量状态库")
        self.assertFalse(self.bridge._started, "轮询不得触发进程级启动")
        self.assertIsNone(self.bridge._thread, "轮询不得拉起调度线程")

    def test_polling_leaves_a_running_batch_running(self):
        """A live batch must stay running while the page polls every second."""
        batch_id = sync_state.begin_batch("full", "full", 3)
        before = sync_state.state_path().stat().st_mtime_ns
        with patch("javsp_web.fnos_bridge.manager.run_once",
                   side_effect=AssertionError("轮询不得启动同步")) as run:
            for _ in range(100):
                response = self.client.get("/api/fnos-bridge/status")
                self.assertEqual(response.status_code, 200)
                payload = response.json()
                self.assertFalse(payload["resume_pending"], "轮询不得安排恢复")
        run.assert_not_called()
        rows = self.batches()
        self.assertEqual([(row["id"], row["status"]) for row in rows], [(batch_id, "running")],
                         "轮询不得把正在运行的批次标成中断")
        self.assertEqual(sync_state.state_path().stat().st_mtime_ns, before,
                         "轮询不得写状态库")

    def test_real_interrupted_batch_recovers_once_per_process(self):
        sync_state.begin_batch("full", "full", 3)
        fresh = BridgeManager()
        fresh._settings = self.settings
        self.addCleanup(fresh.stop)
        real_recover = sync_state.recover_interrupted
        with patch.object(sync_state, "recover_interrupted", wraps=real_recover) as recover, \
                patch.object(fresh, "run_now", return_value={"started": False}) as run:
            fresh.start()
            first_due = fresh._resume_due
            fresh.start()
            fresh.start()
            run.assert_not_called()
        self.assertEqual(recover.call_count, 1, "同一进程只允许恢复一次中断批次")
        self.assertEqual([row["status"] for row in self.batches()], ["interrupted"])
        self.assertIsNotNone(first_due)
        self.assertEqual(fresh._resume_due, first_due, "重复启动不得重排恢复时间")
        with patch.object(fresh, "run_now", return_value={"started": True}) as run:
            fresh._tick(first_due + 1)
        run.assert_called_once_with(mode="resume", scope="full")
        self.assertFalse(fresh.status()["resume_pending"])
        self.assertEqual(len(self.batches()), 1, "恢复不得新建批次")

    def test_concurrent_tabs_and_startup_recover_once(self):
        errors: list[BaseException] = []

        def tab() -> None:
            try:
                client = build_status_client()
                deadline = 0
                for _ in range(20):
                    response = client.get("/api/fnos-bridge/status")
                    deadline += response.status_code
                if deadline != 4000:
                    errors.append(AssertionError("状态码 %s" % deadline))
            except BaseException as exc:  # noqa: BLE001 - 汇总到主线程断言
                errors.append(exc)

        tabs = [threading.Thread(target=tab) for _ in range(5)]
        for thread in tabs:
            thread.start()
        for thread in tabs:
            thread.join(30)
        self.assertEqual(errors, [])
        self.assertEqual(self.batches(), [])
        self.assertFalse(sync_state.state_path().exists())
        self.assertFalse(self.bridge._started)

        sync_state.begin_batch("full", "full", 2)
        fresh = BridgeManager()
        fresh._settings = self.settings
        self.addCleanup(fresh.stop)
        real_recover = sync_state.recover_interrupted
        with patch.object(sync_state, "recover_interrupted", wraps=real_recover) as recover, \
                patch.object(fresh, "run_now", return_value={"started": True}) as run:
            starters = [threading.Thread(target=fresh.start) for _ in range(8)]
            for thread in starters:
                thread.start()
            for thread in starters:
                thread.join(30)
            run.assert_not_called()
        self.assertEqual(recover.call_count, 1, "并发启动只允许恢复一次")
        self.assertEqual([row["status"] for row in self.batches()], ["interrupted"])
        self.assertIsNotNone(fresh._resume_due)

        with patch.object(fnos_bridge_api, "manager", fresh):
            self.poll(50, expect_resume=True)
        self.assertEqual(len(self.batches()), 1, "多标签轮询不得新增批次")


if __name__ == "__main__":
    unittest.main()