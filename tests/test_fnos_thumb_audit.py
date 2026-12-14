"""飞牛 400px 展示图巡检：红测 → 定向刷新、正常压缩、权限、并发、失败与轮巡。

只用合成图片、临时 SQLite、临时目录与本地回环 HTTP 服务，不连接 NAS/飞牛，
不触发真实同步，不含任何真实影片信息。
"""
from __future__ import annotations

import io
import json
import os
import sqlite3
import tempfile
import threading
import time
import unittest
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest.mock import patch

from PIL import Image, ImageDraw

from javsp_web import storage
from javsp_web.fnos_bridge import audit, config as bridge_config, pins, refresh
from javsp_web.fnos_bridge import state as sync_state
from javsp_web.fnos_bridge.runner import run_once
from tests.test_fnos_bridge import NFO, create_db

FILM_GUID = "a" * 32
DIR_GUID = "b" * 32
SHARED_GUID = "d" * 32
OTHER_GUID = "e" * 32


def make_picture(color, size=(400, 600), accent=(240, 240, 240)):
    """Cheap synthetic poster with shapes so WebP/JPEG compression differs slightly."""
    image = Image.new("RGB", size, color)
    draw = ImageDraw.Draw(image)
    width, height = size
    draw.rectangle([0, 0, width // 2, height // 3], fill=accent)
    draw.ellipse([width // 4, height // 2, width * 3 // 4, height], fill=color)
    draw.line([0, height - 1, width, 0], fill=accent, width=max(2, width // 60))
    return image


class Fixture(unittest.TestCase):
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
        self.cache = self.root / "cache"
        self.cache.mkdir()
        self.enterContext(patch.object(refresh, "DEFAULT_CACHE_DIRS", (str(self.root / "no-default-cache"),)))
        self.enterContext(patch.dict(os.environ, {"JAVSP_FNOS_TRIM_CACHE_DIR": str(self.cache)}))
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
            sync_subtitles=False,
        )
        self.rows([
            (FILM_GUID, "Video", "/host/ABC-123/ABC-123.mp4", "", "合成影片"),
            (DIR_GUID, "Directory", "/host/ABC-123", "", "合成影片"),
        ])
        self.source = self.folder / "poster.png"
        make_picture((200, 30, 30)).save(self.source, "PNG")
        self.logs: list[str] = []

    def rows(self, values):
        con = sqlite3.connect(self.db)
        con.execute("DELETE FROM item")
        for guid, kind, path, posters, title in values:
            con.execute(
                "INSERT INTO item (guid,type,path,title,posters) VALUES (?,?,?,?,?)",
                (guid, kind, path, title, posters),
            )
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

    def update_time(self, guid=FILM_GUID):
        return self.fetch("SELECT update_time FROM item WHERE guid=?", (guid,))[0]["update_time"]

    def versioned_poster_files(self):
        return sorted(
            str(path.relative_to(self.img)).replace(os.sep, "/")
            for path in self.img.rglob("poster-*.webp")
        )

    def write_display(self, image, guid=FILM_GUID, fmt="WEBP", quality=80, suffix="400"):
        path = self.cache / ("thumb-%s-%s.webp" % (guid, suffix))
        image.save(path, fmt, quality=quality)
        return path

    def display_from_source(self, fmt="JPEG", quality=70, size=(400, 600), crop=None, suffix="400"):
        image = Image.open(self.source).convert("RGB")
        if crop:
            image = image.crop(crop)
        if image.size != size:
            image = image.resize(size, Image.Resampling.LANCZOS)
        return self.write_display(image, fmt=fmt, quality=quality, suffix=suffix)

    def baseline(self):
        summary = run_once(self.settings, self.logs.append, mode="full")
        self.assertEqual(summary["failed"], 0)
        return summary

    def target_pixels(self, relative):
        with Image.open(self.target(relative)) as image:
            return image.convert("RGB").getpixel((350, 100))

    def write_real_cache(self, image, relative, width=400, quality=80):
        basename = os.path.basename(relative)
        directory = self.cache / os.path.dirname(relative).lstrip("/")
        directory.mkdir(parents=True, exist_ok=True)
        path = directory / ("%s.%d.0.-1" % (basename, width))
        image.save(path, "WEBP", quality=quality)
        return path

    def write_real_stale_cache(self, relative):
        return self.write_real_cache(
            make_picture((30, 200, 30), size=(400, 520)), relative)

    def write_real_fresh_cache(self, relative):
        image = Image.open(self.source).convert("RGB")
        return self.write_real_cache(image, relative)

    def snapshot(self, *paths):
        values = {}
        for path in paths:
            path = Path(path)
            stat = path.stat()
            values[str(path)] = (stat.st_mtime_ns, path.read_bytes())
        return values


class StaleDisplayTests(Fixture):
    def test_unchanged_sync_detects_stale_400px_display_and_refreshes_one_film(self):
        self.baseline()
        before = self.poster()
        before_file = self.target(before)
        self.assertTrue(before_file.is_file())
        self.assertEqual(self.poster(DIR_GUID), before)
        stale = self.write_display(make_picture((30, 200, 30)))

        summary = run_once(self.settings, self.logs.append, mode="manual")

        self.assertEqual(summary["found"], 0, "资料与签名未变，必须仍进入展示图巡检")
        counts = summary["thumb_audit"]
        self.assertEqual(counts["checked"], 1)
        self.assertEqual(counts["detected"], 1)
        self.assertEqual(counts["refreshed"], 1)
        self.assertEqual(counts["failed"], 0)
        self.assertEqual(counts["unverified"], 0)
        self.assertEqual(summary["thumb_detected"], 1)
        self.assertEqual(summary["thumb_refreshed"], 1)
        self.assertEqual(summary["thumb_failed"], 0)
        self.assertEqual(summary["thumb_unverified"], 0)

        after = self.poster()
        self.assertNotEqual(after, before, "确证旧展示图后必须换版本路径")
        self.assertEqual(self.poster(DIR_GUID), after, "目录行和共享引用必须一起迁移")
        self.assertFalse(before_file.exists(), "无人引用的旧目标图必须清理")
        self.assertFalse(stale.exists(), "旧 400px 展示图缓存只应在确证 stale 后清理")
        self.assertEqual(len(self.versioned_poster_files()), 1)
        red, green, _ = self.target_pixels(after)
        self.assertGreater(red, green + 50, "刷新后的目标 WebP 必须是当前源海报（红色）")
        self.assertTrue(any("展示图巡检" in line for line in self.logs))

    def test_full_scope_covers_all_existing_stock(self):
        rows = [
            (FILM_GUID, "Video", "/host/ABC-123/ABC-123.mp4", "", "合成影片"),
            (DIR_GUID, "Directory", "/host/ABC-123", "", "合成影片"),
        ]
        extra = []
        for index in range(4):
            folder = self.media / ("FILM-%02d" % index)
            folder.mkdir()
            (folder / "movie.nfo").write_text(NFO, encoding="utf-8")
            (folder / ("FILM-%02d.mp4" % index)).write_bytes(b"video")
            guid = ("%02d" % (index + 1)) * 16
            make_picture((200 - index * 20, 30 + index * 20, 50)).save(folder / "poster.png", "PNG")
            rows.append((guid, "Video", "/host/%s/%s.mp4" % (folder.name, folder.name), "", "影片 %d" % index))
            extra.append(guid)
        self.rows(rows)
        self.baseline()
        # 每部影片都放一张旧展示图：全库必须全部检查并刷新，不受轮巡上限影响。
        self.write_display(make_picture((30, 200, 30)))
        stale_files = []
        for index, guid in enumerate(extra):
            stale = self.cache / ("thumb-%s-400.webp" % guid)
            make_picture((30, 200 - index * 20, 30)).save(stale, "WEBP", quality=80)
            stale_files.append(stale)
        with patch.object(audit, "AUDIT_BATCH_LIMIT", 1):
            summary = run_once(self.settings, self.logs.append, mode="full")
        counts = summary["thumb_audit"]
        self.assertEqual(counts["checked"], 5)
        self.assertEqual(counts["detected"], 5)
        self.assertEqual(counts["refreshed"], 5)
        self.assertEqual(counts["failed"], 0)
        self.assertTrue(all(not path.exists() for path in stale_files))
        self.assertFalse((self.cache / ("thumb-%s-400.webp" % FILM_GUID)).exists())

    def test_normal_compression_and_crop_are_fresh_with_zero_writes(self):
        self.baseline()
        display = self.display_from_source(fmt="JPEG", quality=45)
        cropped = self.display_from_source(
            fmt="WEBP", quality=55, size=(400, 400),
            crop=(0, 100, 400, 500), suffix="400crop",
        )
        target = self.target(self.poster())
        before = {
            "display": (display.stat().st_mtime_ns, display.read_bytes()),
            "cropped": (cropped.stat().st_mtime_ns, cropped.read_bytes()),
            "target": (target.stat().st_mtime_ns, target.read_bytes()),
            "update_time": self.update_time(),
            "files": self.versioned_poster_files(),
        }
        pending = sync_state.pending_count()

        summary = run_once(self.settings, self.logs.append, mode="full")

        counts = summary["thumb_audit"]
        self.assertEqual(counts["detected"], 0, "正常重压缩/裁剪不能被当作旧图")
        self.assertEqual(counts["refreshed"], 0)
        self.assertEqual(counts["failed"], 0)
        self.assertEqual(counts["unverified"], 0)
        self.assertGreaterEqual(counts["fresh"], 1)
        self.assertEqual(display.stat().st_mtime_ns, before["display"][0])
        self.assertEqual(display.read_bytes(), before["display"][1])
        self.assertEqual(cropped.read_bytes(), before["cropped"][1])
        self.assertEqual(target.stat().st_mtime_ns, before["target"][0])
        self.assertEqual(target.read_bytes(), before["target"][1])
        self.assertEqual(self.update_time(), before["update_time"])
        self.assertEqual(self.versioned_poster_files(), before["files"])
        self.assertEqual(sync_state.pending_count(), pending)

        again = run_once(self.settings, self.logs.append, mode="full")
        self.assertEqual(again["thumb_audit"]["detected"], 0)
        self.assertEqual(again["thumb_audit"]["refreshed"], 0)
        self.assertEqual(target.stat().st_mtime_ns, before["target"][0])
        self.assertEqual(display.read_bytes(), before["display"][1])
        self.assertEqual(sync_state.pending_count(), pending)

    def test_second_sync_same_data_zero_refresh_and_zero_content_write(self):
        self.baseline()
        self.write_display(make_picture((30, 200, 30)))
        first = run_once(self.settings, self.logs.append, mode="manual")
        self.assertEqual(first["thumb_audit"]["refreshed"], 1)
        current = self.poster()
        target = self.target(current)
        update_time = self.update_time()
        mtime = target.stat().st_mtime_ns
        files = self.versioned_poster_files()

        second = run_once(self.settings, self.logs.append, mode="manual")

        self.assertEqual(second["thumb_audit"]["detected"], 0)
        self.assertEqual(second["thumb_audit"]["refreshed"], 0)
        self.assertEqual(second["thumb_audit"]["fresh"], 0)
        self.assertEqual(second["thumb_audit"]["unverified"], 1, "当前 rel 无 400px 缓存必须计未验证")
        self.assertEqual(self.poster(), current)
        self.assertEqual(self.update_time(), update_time)
        self.assertEqual(target.stat().st_mtime_ns, mtime)
        self.assertEqual(target.read_bytes()[:4], b"RIFF")
        self.assertEqual(self.versioned_poster_files(), files)
        self.assertEqual(list(self.cache.glob("*%s*" % FILM_GUID)), [])

    def test_isolated_http_thumbnail_is_actually_updated(self):
        self.baseline()
        self.write_display(make_picture((30, 200, 30)))
        db_path = str(self.db)
        cache_dir = self.cache
        img_dir = self.img
        guid = FILM_GUID

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):  # noqa: N802
                if not self.path.startswith("/thumbnail/"):
                    self.send_error(404)
                    return
                con = sqlite3.connect(db_path)
                try:
                    row = con.execute("SELECT posters FROM item WHERE guid=?", (guid,)).fetchone()
                finally:
                    con.close()
                relative = str(row[0] or "") if row else ""
                cached = sorted(cache_dir.glob("*%s*" % guid))
                if cached:
                    data = cached[0].read_bytes()
                else:
                    with Image.open(img_dir / relative.lstrip("/")) as image:
                        image = image.convert("RGB")
                        image.thumbnail((400, 600), Image.Resampling.LANCZOS)
                        buffer = io.BytesIO()
                        image.save(buffer, "JPEG", quality=80)
                        data = buffer.getvalue()
                self.send_response(200)
                self.send_header("Content-Type", "image/jpeg")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def log_message(self, *_args):
                return

        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        url = "http://127.0.0.1:%d/thumbnail/%s" % (server.server_address[1], guid)

        with urllib.request.urlopen(url) as response:
            with Image.open(io.BytesIO(response.read())) as old_image:
                self.assertEqual(old_image.size, (400, 600))
        old_r, old_g, _ = old_image.convert("RGB").getpixel((350, 100))
        self.assertGreater(old_g, old_r + 50, "刷新前返回的是旧绿色展示图")

        summary = run_once(self.settings, self.logs.append, mode="manual")
        self.assertEqual(summary["thumb_audit"]["refreshed"], 1)

        with urllib.request.urlopen(url) as response:
            with Image.open(io.BytesIO(response.read())) as new_image:
                new_r, new_g, _ = new_image.convert("RGB").getpixel((350, 100))
                self.assertEqual(new_image.size, (400, 600))
        self.assertGreater(new_r, new_g + 50, "刷新后实际返回的缩略图必须是新红色海报")


class SafetyAndFailureTests(Fixture):
    def test_unreadable_or_uncertain_display_returns_cannot_detect_without_refresh(self):
        self.baseline()
        before = self.poster()
        corrupt = self.cache / ("thumb-%s-400.webp" % FILM_GUID)
        corrupt.write_bytes(b"not-an-image")

        result = audit.run(self.settings, self.logs.append, scope="full")

        self.assertEqual(result["detected"], 0)
        self.assertEqual(result["refreshed"], 0)
        self.assertEqual(result["failed"], 0)
        self.assertEqual(result["unverified"], 1)
        detail = result["items"][0]
        self.assertEqual(detail["status"], "unverified")
        self.assertIn("无法检测", detail["reason"])
        self.assertEqual(self.poster(), before)
        self.assertTrue(corrupt.is_file())

    def test_permission_error_is_unverified(self):
        self.baseline()
        before = self.poster()
        display = self.write_display(make_picture((30, 200, 30)))
        original_open = Image.open

        def guarded_open(path, *args, **kwargs):
            if Path(path) == display:
                raise PermissionError("permission denied")
            return original_open(path, *args, **kwargs)

        with patch.object(audit.Image, "open", side_effect=guarded_open):
            result = audit.run(self.settings, self.logs.append, scope="full")

        self.assertEqual(result["detected"], 0)
        self.assertEqual(result["refreshed"], 0)
        self.assertEqual(result["unverified"], 1)
        self.assertIn("无法检测", result["items"][0]["reason"])
        self.assertEqual(self.poster(), before)
        self.assertTrue(display.is_file())

    def test_uncertain_difference_is_unverified_and_not_refreshed(self):
        self.baseline()
        before = self.poster()
        source = Image.open(self.source).convert("RGB")
        old = Image.new("RGB", source.size, (30, 200, 30))
        blended = Image.blend(source, old, 0.16)
        display = self.write_display(blended)
        result = audit.run(self.settings, self.logs.append, scope="full")
        self.assertEqual(result["detected"], 0)
        self.assertEqual(result["refreshed"], 0)
        self.assertEqual(result["unverified"], 1)
        self.assertIn("无法检测", result["items"][0]["reason"])
        self.assertIn("不足以确证", result["items"][0]["reason"])
        self.assertEqual(self.poster(), before)
        self.assertTrue(display.is_file())

    def test_unreadable_cache_directory_is_unverified_and_does_not_skip_rotation(self):
        self.baseline()
        before = self.poster()
        display = self.write_display(make_picture((30, 200, 30)))
        with patch("javsp_web.fnos_bridge.audit.os.scandir", side_effect=PermissionError("denied")):
            result = audit.run(self.settings, self.logs.append, scope="full")
        self.assertEqual(result["detected"], 0)
        self.assertEqual(result["refreshed"], 0)
        self.assertEqual(result["unverified"], 1)
        self.assertIn("无法检测", result["items"][0]["reason"])
        self.assertIn("缓存目录不可读", result["items"][0]["reason"])
        self.assertEqual(self.poster(), before)
        self.assertTrue(display.is_file())

    def test_unmounted_cache_reports_unverified_cannot_detect(self):
        self.baseline()
        with patch.dict(os.environ, {"JAVSP_FNOS_TRIM_CACHE_DIR": ""}):
            result = audit.run(self.settings, self.logs.append, scope="full")
            status = audit.status()
        self.assertEqual(result["detected"], 0)
        self.assertEqual(result["refreshed"], 0)
        self.assertEqual(result["fresh"], 0)
        self.assertEqual(result["unverified"], 1)
        self.assertEqual(result["concurrent_skip"], 0)
        self.assertFalse(result["cache"]["mounted"])
        self.assertFalse(result["cache"]["unreadable"])
        self.assertIn("配置提示", result["cache"]["note"])
        self.assertIn("JAVSP_FNOS_TRIM_CACHE_DIR", result["cache"]["config_hint"])
        self.assertIn("无法检测", result["items"][0]["reason"])
        self.assertIn("配置提示", result["items"][0]["reason"])
        self.assertEqual(status["batch_limit"], audit.AUDIT_BATCH_LIMIT)
        self.assertEqual(status["max_attempts"], audit.MAX_REFRESH_ATTEMPTS)
        self.assertIn("fresh_mae", status["thresholds"])
        self.assertFalse(status["cache_available"])
        self.assertIn("JAVSP_FNOS_TRIM_CACHE_DIR", status["config_hint"])

    def test_missing_cache_directory_marks_every_checked_film_unverified(self):
        self.baseline()
        missing = self.root / "missing-cache"
        with patch.dict(os.environ, {"JAVSP_FNOS_TRIM_CACHE_DIR": str(missing)}):
            result = audit.run(self.settings, self.logs.append, scope="full")
        self.assertEqual(result["checked"], 1)
        self.assertEqual(result["checked"], result["unverified"])
        self.assertEqual(result["fresh"], 0)
        self.assertEqual(result["detected"], 0)
        self.assertEqual(result["refreshed"], 0)
        self.assertEqual(result["failed"], 0)
        self.assertEqual(result["concurrent_skip"], 0)
        self.assertFalse(result["cache"]["mounted"])
        self.assertIn("JAVSP_FNOS_TRIM_CACHE_DIR", result["cache"]["config_hint"])
        self.assertTrue(all(item["status"] == "unverified" for item in result["items"]))
        self.assertTrue(all("未挂载" in item["reason"] for item in result["items"]))
        log_text = "\n".join(self.logs)
        self.assertIn("配置提示", log_text)

    def test_missing_current_rel_cache_is_unverified_not_fresh(self):
        self.baseline()
        poster = self.poster()
        update_time = self.update_time()
        files = self.versioned_poster_files()
        self.assertEqual(list(self.cache.iterdir()), [])

        result = audit.run(self.settings, self.logs.append, scope="full")

        self.assertEqual(result["checked"], 1)
        self.assertEqual(result["fresh"], 0, "没有当前 rel 的 400px 缓存不能计为正常")
        self.assertEqual(result["unverified"], 1)
        self.assertEqual(result["detected"], 0)
        self.assertEqual(result["refreshed"], 0)
        self.assertEqual(result["failed"], 0)
        self.assertEqual(result["concurrent_skip"], 0)
        item = result["items"][0]
        self.assertEqual(item["status"], "unverified")
        self.assertIn("当前 rel", item["reason"])
        self.assertIn("400px", item["reason"])
        self.assertEqual(self.poster(), poster)
        self.assertEqual(self.update_time(), update_time)
        self.assertEqual(self.versioned_poster_files(), files)

    def test_readonly_cache_refreshes_without_claiming_cache_purge(self):
        self.baseline()
        before = self.poster()
        display = self.write_display(make_picture((30, 200, 30)))
        with patch.object(refresh.os, "remove", side_effect=PermissionError("read-only file system")):
            result = audit.run(self.settings, self.logs.append, scope="full")
        self.assertEqual(result["detected"], 1)
        self.assertEqual(result["refreshed"], 1)
        self.assertEqual(result["failed"], 0)
        self.assertEqual(result["unverified"], 0)
        self.assertEqual(result["fresh"], 0)
        self.assertEqual(result["concurrent_skip"], 0)
        self.assertEqual(result["items"][0]["status"], "refreshed")
        self.assertNotEqual(self.poster(), before, "只读缓存不能阻止版本化路径刷新")
        self.assertTrue(display.is_file(), "只读缓存里的旧文件不能被假定已删除")
        self.assertTrue(self.target(self.poster()).is_file())
        self.assertEqual(self.poster(), result["items"][0]["target"])

    def test_concurrent_audits_refresh_only_once(self):
        self.baseline()
        self.write_display(make_picture((30, 200, 30)))
        before = self.poster()
        barrier = threading.Barrier(2)
        results: list[dict] = []
        errors: list[BaseException] = []
        original = refresh._encode_webp

        def slow_encode(*args, **kwargs):
            time.sleep(0.15)
            return original(*args, **kwargs)

        def worker():
            try:
                barrier.wait(5)
                results.append(audit.run(self.settings, self.logs.append, scope="full"))
            except BaseException as exc:  # noqa: BLE001
                errors.append(exc)

        with patch.object(refresh, "_encode_webp", side_effect=slow_encode):
            threads = [threading.Thread(target=worker) for _ in range(2)]
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join(20)

        self.assertEqual(errors, [])
        self.assertEqual(sum(item["refreshed"] for item in results), 1, "并发巡检只能刷新一次")
        self.assertEqual(sum(item["detected"] for item in results), 1)
        self.assertNotEqual(self.poster(), before)
        self.assertEqual(len(self.versioned_poster_files()), 1)
        self.assertEqual(list(self.cache.glob("*%s*" % FILM_GUID)), [])

    def test_concurrent_row_update_is_explicit_concurrent_skip(self):
        self.baseline()
        display = self.write_display(make_picture((30, 200, 30)))
        ready = threading.Event()
        release = threading.Event()

        class GateLock:
            def __enter__(self):
                ready.set()
                release.wait(5)
                return self

            def __exit__(self, *_exc):
                return False

        gate = GateLock()
        holder: dict = {}

        def worker():
            holder["result"] = audit.run(self.settings, self.logs.append, scope="full")

        with patch.object(audit.pins, "film_lock", return_value=gate):
            thread = threading.Thread(target=worker)
            thread.start()
            self.assertTrue(ready.wait(5), "巡检必须在等待影片锁前读取旧引用")
            new_rel = "/5e/ca/poster-%s-v99.webp" % FILM_GUID
            con = sqlite3.connect(self.db)
            con.execute("UPDATE item SET posters = ? WHERE guid = ?", (new_rel, FILM_GUID))
            con.commit()
            con.close()
            release.set()
            thread.join(10)

        result = holder["result"]
        self.assertEqual(result["checked"], 1)
        self.assertEqual(result["concurrent_skip"], 1)
        self.assertEqual(result["unverified"], 1)
        self.assertEqual(result["fresh"], 0)
        self.assertEqual(result["detected"], 0)
        self.assertEqual(result["refreshed"], 0)
        item = result["items"][0]
        self.assertEqual(item["status"], "unverified")
        self.assertTrue(item["concurrent_skip"])
        self.assertIn("并发跳过", item["reason"])
        self.assertEqual(item["target"], new_rel)
        self.assertTrue(display.is_file(), "并发跳过不能删除其它任务正在处理的缓存")

    def test_vanished_cache_between_scan_and_decode_is_explicit_concurrent_skip(self):
        self.baseline()
        poster = self.poster()
        display = self.write_display(make_picture((30, 200, 30)))
        original = audit._display_candidates

        def vanishing(files, guid, relative):
            found = original(files, guid, relative)
            for entry in found:
                os.unlink(entry["path"])
            return found

        with patch.object(audit, "_display_candidates", side_effect=vanishing):
            result = audit.run(self.settings, self.logs.append, scope="full")

        self.assertEqual(result["concurrent_skip"], 1)
        self.assertEqual(result["unverified"], 1)
        self.assertEqual(result["fresh"], 0)
        self.assertEqual(result["detected"], 0)
        self.assertEqual(result["refreshed"], 0)
        item = result["items"][0]
        self.assertEqual(item["status"], "unverified")
        self.assertTrue(item["concurrent_skip"])
        self.assertIn("并发跳过", item["reason"])
        self.assertEqual(item["display"][0]["status"], "concurrent_skip")
        self.assertFalse(display.exists())
        self.assertEqual(self.poster(), poster)

    def test_refresh_failure_is_reported_and_retry_succeeds_later(self):
        self.baseline()
        before = self.poster()
        before_bytes = self.target(before).read_bytes()
        display = self.write_display(make_picture((30, 200, 30)))
        files = self.versioned_poster_files()

        with patch.object(refresh, "_apply_references", side_effect=refresh.RefreshError("数据库繁忙", 503)):
            failed = audit.run(self.settings, self.logs.append, scope="full")

        self.assertEqual(failed["detected"], 1)
        self.assertEqual(failed["refreshed"], 0, "刷新失败不能误报成功")
        self.assertEqual(failed["failed"], 1)
        self.assertEqual(failed["unverified"], 0)
        self.assertEqual(self.poster(), before)
        self.assertEqual(self.target(before).read_bytes(), before_bytes)
        self.assertEqual(self.versioned_poster_files(), files, "失败回滚必须清理新版本文件")
        self.assertTrue(display.is_file(), "刷新失败前不能删除展示图缓存")

        recovered = audit.run(self.settings, self.logs.append, scope="full")

        self.assertEqual(recovered["detected"], 1)
        self.assertEqual(recovered["refreshed"], 1)
        self.assertEqual(recovered["failed"], 0)
        self.assertNotEqual(self.poster(), before)
        self.assertFalse(display.exists())

    def test_retry_limit_stops_repeated_failed_refreshes(self):
        self.baseline()
        before = self.poster()
        self.write_display(make_picture((30, 200, 30)))
        calls = 0

        def always_fail(*_args, **_kwargs):
            nonlocal calls
            calls += 1
            raise refresh.RefreshError("数据库繁忙", 503)

        with patch.object(refresh, "_apply_references", side_effect=always_fail):
            results = [audit.run(self.settings, self.logs.append, scope="full") for _ in range(4)]

        self.assertEqual(calls, audit.MAX_REFRESH_ATTEMPTS, "失败刷新必须限次重试")
        self.assertTrue(all(item["failed"] == 1 and item["refreshed"] == 0 for item in results))
        self.assertTrue(all(item["detected"] == 1 for item in results))
        self.assertIn("上限", results[-1]["items"][0]["reason"])
        self.assertEqual(self.poster(), before)

    def test_manual_external_and_shared_references_are_protected(self):
        marker = self.folder / refresh.MANUAL_MARKER
        marker.write_text('{"manual": true}', encoding="utf-8")
        source_bytes = self.source.read_bytes()
        self.baseline()
        self.write_display(make_picture((30, 200, 30)))

        # 共享引用：另一个影片行仍指向同一路径，必须一起迁移；外部海报行不能被改写。
        con = sqlite3.connect(self.db)
        con.execute("INSERT INTO item (guid,type,path,title,posters) VALUES (?,?,?,?,?)",
                    (SHARED_GUID, "Video", "/host/OTHER/other.mp4", "共享", self.poster()))
        con.execute("INSERT INTO item (guid,type,path,title,posters) VALUES (?,?,?,?,?)",
                    (OTHER_GUID, "Video", "/host/OTHER/foreign.mp4", "外部", "/zz/yy/poster-foreign.webp"))
        con.commit()
        con.close()
        foreign_file = self.img / "zz/yy/poster-foreign.webp"
        foreign_file.parent.mkdir(parents=True, exist_ok=True)
        foreign_file.write_bytes(b"foreign")

        result = audit.run(self.settings, self.logs.append, scope="full")

        self.assertEqual(result["refreshed"], 1)
        self.assertEqual(self.poster(SHARED_GUID), self.poster(FILM_GUID))
        self.assertEqual(self.poster(OTHER_GUID), "/zz/yy/poster-foreign.webp")
        self.assertEqual(foreign_file.read_bytes(), b"foreign")
        self.assertTrue(marker.is_file())
        self.assertEqual(json.loads(marker.read_text(encoding="utf-8")), {"manual": True})
        self.assertEqual(self.source.read_bytes(), source_bytes, "手工图源文件不能被改写")

        # 外部海报本身：即使有旧展示图缓存也不能定向刷新或删除缓存。
        current = self.poster(FILM_GUID)
        con = sqlite3.connect(self.db)
        con.execute("UPDATE item SET posters='/custom/manual-poster.webp' WHERE guid=?", (FILM_GUID,))
        con.commit()
        con.close()
        external_display = self.write_display(make_picture((30, 200, 30)))
        protected = audit.run(self.settings, self.logs.append, scope="full")
        self.assertEqual(protected["detected"], 0)
        self.assertEqual(protected["refreshed"], 0)
        self.assertEqual(protected["protected"], 1)
        self.assertIn("外部/手动海报", protected["items"][0]["reason"])
        self.assertEqual(self.poster(FILM_GUID), "/custom/manual-poster.webp")
        self.assertTrue(external_display.is_file())
        self.assertNotEqual(current, "/custom/manual-poster.webp")


class RealCacheNamingTests(Fixture):
    def test_old_fixed_cache_only_is_unverified_with_zero_writes(self):
        self.baseline()
        current = self.poster()
        self.assertEqual(pins.version_of(FILM_GUID, "poster", current), 1)
        fixed = self.write_real_stale_cache(pins.relative(FILM_GUID, "poster", 0))
        # Other widths are not 400px display candidates.
        other_width = self.write_real_cache(
            make_picture((30, 200, 30)), current, width=540)
        target = self.target(current)
        before_files = self.versioned_poster_files()
        before = self.snapshot(fixed, other_width, target)
        update_time = self.update_time()

        result = audit.run(self.settings, self.logs.append, scope="full")

        self.assertEqual(result["checked"], 1)
        self.assertEqual(result["fresh"], 0)
        self.assertEqual(result["detected"], 0)
        self.assertEqual(result["refreshed"], 0)
        self.assertEqual(result["failed"], 0)
        self.assertEqual(result["unverified"], 1)
        self.assertEqual(result["address_changed"], 0)
        self.assertEqual(result["display_verified"], 0)
        item = result["items"][0]
        self.assertEqual(item["status"], "unverified")
        self.assertIn("当前 rel", item["reason"])
        self.assertIn("400px", item["reason"])
        self.assertIn("待生成", item["reason"])
        self.assertEqual(item["display"], [])
        self.assertEqual(len(item["legacy_display"]), 1)
        self.assertIn("poster-%s.webp.400.0.-1" % FILM_GUID, item["legacy_display"][0])
        self.assertEqual(self.poster(), current)
        self.assertEqual(self.update_time(), update_time)
        self.assertEqual(self.versioned_poster_files(), before_files)
        self.assertEqual(self.snapshot(fixed, other_width, target), before)

    def test_old_fixed_and_correct_current_v1_coexist_is_fresh_without_refresh(self):
        self.baseline()
        current = self.poster()
        fixed = self.write_real_stale_cache(pins.relative(FILM_GUID, "poster", 0))
        fresh = self.write_real_fresh_cache(current)
        fanart = self.write_real_cache(
            make_picture((30, 200, 30)), pins.relative(FILM_GUID, "fanart", 0))
        target = self.target(current)
        before_files = self.versioned_poster_files()
        before = self.snapshot(fixed, fresh, fanart, target)
        update_time = self.update_time()

        result = audit.run(self.settings, self.logs.append, scope="full")

        self.assertEqual(result["detected"], 0)
        self.assertEqual(result["refreshed"], 0)
        self.assertEqual(result["unverified"], 0)
        self.assertEqual(result["fresh"], 1)
        self.assertEqual(result["display_verified"], 1)
        self.assertEqual(result["address_changed"], 0)
        item = result["items"][0]
        self.assertEqual(item["status"], "fresh")
        self.assertTrue(item["display_verified"])
        self.assertEqual(
            [entry["path"] for entry in item["display"]],
            [fresh.relative_to(self.cache).as_posix()],
            "只比对当前 v1 的真实缓存，旧固定名与 fanart 不能参与判定",
        )
        self.assertEqual(len(item["legacy_display"]), 1)
        self.assertEqual(self.poster(), current)
        self.assertEqual(self.update_time(), update_time)
        self.assertEqual(self.versioned_poster_files(), before_files)
        self.assertEqual(self.snapshot(fixed, fresh, fanart, target), before)

    def test_v1_stale_refreshes_to_v2_retains_old_cache_and_never_versions_again(self):
        self.baseline()
        v1 = self.poster()
        v1_cache = self.write_real_stale_cache(v1)
        cache_before = self.snapshot(v1_cache)

        with patch.object(refresh.os, "remove", side_effect=PermissionError("read-only cache")):
            first = audit.run(self.settings, self.logs.append, scope="full")

        self.assertEqual(first["detected"], 1)
        self.assertEqual(first["refreshed"], 1)
        self.assertEqual(first["failed"], 0)
        self.assertEqual(first["unverified"], 0)
        self.assertEqual(first["address_changed"], 1)
        self.assertEqual(first["display_verified"], 0)
        item = first["items"][0]
        self.assertEqual(item["status"], "refreshed")
        self.assertTrue(item["address_changed"])
        self.assertFalse(item["display_verified"])
        self.assertEqual(item["display_status"], "unverified")
        self.assertIn("待生成", item["display_reason"])
        self.assertTrue(item["refresh"]["url_changed"])
        self.assertTrue(item["refresh"]["address_changed"])
        self.assertFalse(item["refresh"]["display_verified"])
        v2 = self.poster()
        self.assertNotEqual(v2, v1)
        self.assertEqual(pins.version_of(FILM_GUID, "poster", v2), 2)
        self.assertTrue(self.target(v2).is_file())
        self.assertEqual(self.snapshot(v1_cache), cache_before, "只读/保留的旧缓存不能被删")
        version_files = self.versioned_poster_files()

        for _ in range(2):
            again = audit.run(self.settings, self.logs.append, scope="full")
            self.assertEqual(again["detected"], 0)
            self.assertEqual(again["refreshed"], 0)
            self.assertEqual(again["fresh"], 0)
            self.assertEqual(again["unverified"], 1)
            self.assertEqual(again["address_changed"], 0)
            self.assertEqual(again["display_verified"], 0)
            detail = again["items"][0]
            self.assertEqual(detail["status"], "unverified")
            self.assertFalse(detail["display_verified"])
            self.assertEqual(detail["display_status"], "unverified")
            self.assertIn("当前 rel", detail["reason"])
            self.assertIn("待生成", detail["reason"])
            self.assertIn(v1_cache.name, detail["legacy_display"][0])
            self.assertEqual(self.poster(), v2, "旧 v1 缓存残留不能继续推动换版")
            self.assertEqual(self.versioned_poster_files(), version_files)
            self.assertEqual(self.snapshot(v1_cache), cache_before)

        # fnOS 随后生成新版本缓存：读取验证后才算 display_verified，仍不换版。
        v2_cache = self.write_real_fresh_cache(v2)
        verified = audit.run(self.settings, self.logs.append, scope="full")
        self.assertEqual(verified["detected"], 0)
        self.assertEqual(verified["refreshed"], 0)
        self.assertEqual(verified["fresh"], 1)
        self.assertEqual(verified["display_verified"], 1)
        self.assertEqual(verified["address_changed"], 0)
        self.assertEqual(verified["unverified"], 0)
        self.assertEqual(self.poster(), v2)
        self.assertEqual(verified["items"][0]["display"][0]["path"],
                         v2_cache.relative_to(self.cache).as_posix())

    def test_real_suffix_read_failure_is_unverified_with_zero_writes(self):
        self.baseline()
        current = self.poster()
        cache = self.write_real_stale_cache(current)
        before = self.snapshot(cache, self.target(current))
        update_time = self.update_time()
        original_open = Image.open

        def guarded_open(path, *args, **kwargs):
            if Path(path) == cache:
                raise PermissionError("permission denied")
            return original_open(path, *args, **kwargs)

        with patch.object(audit.Image, "open", side_effect=guarded_open):
            result = audit.run(self.settings, self.logs.append, scope="full")

        self.assertEqual(result["detected"], 0)
        self.assertEqual(result["refreshed"], 0)
        self.assertEqual(result["unverified"], 1)
        self.assertEqual(result["address_changed"], 0)
        self.assertEqual(result["display_verified"], 0)
        self.assertEqual(result["items"][0]["display"][0]["status"], "unreadable")
        self.assertIn("无法检测", result["items"][0]["reason"])
        self.assertEqual(self.poster(), current)
        self.assertEqual(self.update_time(), update_time)
        self.assertEqual(self.snapshot(cache, self.target(current)), before)

    def test_real_suffix_same_guid_other_shard_and_other_guid_are_isolated(self):
        self.baseline()
        current = self.poster()
        stale = self.write_real_stale_cache(current)
        other_shard_fixed = self.write_real_stale_cache(
            "/zz/yy/poster-%s.webp" % FILM_GUID)
        other_cache = self.write_real_stale_cache(pins.relative(OTHER_GUID, "poster", 1))
        other_before = self.snapshot(other_shard_fixed, other_cache)

        with patch.object(refresh.os, "remove", side_effect=PermissionError("read-only cache")):
            result = audit.run(self.settings, self.logs.append, scope="full")

        self.assertEqual(result["checked"], 1, "不同 GUID 的缓存不能变成额外巡检对象")
        self.assertEqual(result["detected"], 1)
        self.assertEqual(result["refreshed"], 1)
        self.assertEqual(result["address_changed"], 1)
        item = result["items"][0]
        self.assertEqual(
            [entry["path"] for entry in item["display"]],
            [stale.relative_to(self.cache).as_posix()],
            "同 GUID 其它分片的旧固定名不能参与当前 rel 判定",
        )
        self.assertEqual(len(item["legacy_display"]), 1)
        self.assertIn("zz/yy/", item["legacy_display"][0])
        self.assertEqual(pins.version_of(FILM_GUID, "poster", self.poster()), 2)
        self.assertEqual(self.snapshot(other_shard_fixed, other_cache), other_before,
                         "不同 GUID 与同 GUID 其它缓存都不能被本片刷新改动")

    def test_real_suffix_concurrent_audits_generate_only_one_new_version(self):
        self.baseline()
        before = self.poster()
        self.write_real_stale_cache(before)
        barrier = threading.Barrier(2)
        results: list[dict] = []
        errors: list[BaseException] = []
        original = refresh._encode_webp

        def slow_encode(*args, **kwargs):
            time.sleep(0.15)
            return original(*args, **kwargs)

        def worker():
            try:
                barrier.wait(5)
                results.append(audit.run(self.settings, self.logs.append, scope="full"))
            except BaseException as exc:  # noqa: BLE001
                errors.append(exc)

        with patch.object(refresh, "_encode_webp", side_effect=slow_encode):
            threads = [threading.Thread(target=worker) for _ in range(2)]
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join(20)

        self.assertEqual(errors, [])
        self.assertEqual(sum(item["refreshed"] for item in results), 1)
        self.assertEqual(sum(item["detected"] for item in results), 1)
        self.assertEqual(sum(item["address_changed"] for item in results), 1)
        self.assertEqual(sum(item["display_verified"] for item in results), 0)
        self.assertNotEqual(self.poster(), before)
        self.assertEqual(pins.version_of(FILM_GUID, "poster", self.poster()), 2)
        self.assertEqual(len(self.versioned_poster_files()), 1)


class RotationAndBudgetTests(Fixture):
    def add_movies(self, count):
        guids = []
        for index in range(count):
            folder = self.media / ("MOVIE-%02d" % index)
            folder.mkdir()
            (folder / "movie.nfo").write_text(NFO, encoding="utf-8")
            (folder / ("MOVIE-%02d.mp4" % index)).write_bytes(b"video")
            guid = ("%02x" % (index + 1)) * 16
            make_picture((180 - index * 5, 40 + index * 5, 80)).save(folder / "poster.png", "PNG")
            guids.append(guid)
        rows = [
            (FILM_GUID, "Video", "/host/ABC-123/ABC-123.mp4", "", "合成影片"),
            (DIR_GUID, "Directory", "/host/ABC-123", "", "合成影片"),
        ]
        for index, guid in enumerate(guids):
            rows.append((guid, "Video", "/host/MOVIE-%02d/MOVIE-%02d.mp4" % (index, index), "", "影片 %d" % index))
        self.rows(rows)
        return guids

    def test_incremental_rotation_is_bounded_and_never_misses_stale_display(self):
        guids = self.add_movies(4)
        self.baseline()
        # 4 部影片共 5 条记录；按 guid 排序最后一部放旧展示图。
        ordered = sorted([FILM_GUID] + guids)
        target_guid = ordered[-1]
        before_target = self.poster(target_guid)
        stale = self.write_display(make_picture((30, 200, 30)), guid=target_guid)
        self.assertEqual(sync_state.pending_count(), 0)
        checked_guids = []

        with patch.object(audit, "AUDIT_BATCH_LIMIT", 2):
            runs = [run_once(self.settings, self.logs.append, mode="manual") for _ in range(3)]

        for summary in runs:
            counts = summary["thumb_audit"]
            self.assertLessEqual(counts["checked"], 2, "增量/自动同步每轮巡检数量必须有界")
            self.assertEqual(summary["found"], 0, "资料/签名未变时也必须执行轮巡")
            self.assertEqual(sync_state.pending_count(), 0, "无变化巡检不能写入同步待处理队列")
            checked_guids.extend(
                item["guid"] for item in counts["items"] if item.get("status") != "protected"
            )
        self.assertEqual(set(checked_guids), set([FILM_GUID] + guids), "多轮轮巡不能漏检任何影片")
        self.assertEqual([run["thumb_audit"]["detected"] for run in runs], [0, 0, 1])
        self.assertEqual([run["thumb_audit"]["refreshed"] for run in runs], [0, 0, 1])
        self.assertFalse(stale.exists())
        self.assertNotEqual(self.poster(target_guid), before_target)
        self.assertTrue(self.target(self.poster(target_guid)).is_file())

        # 同一数据再同步：零刷新。
        with patch.object(audit, "AUDIT_BATCH_LIMIT", 2):
            again = [run_once(self.settings, self.logs.append, mode="manual") for _ in range(3)]
        self.assertEqual(sum(run["thumb_audit"]["refreshed"] for run in again), 0)

    def test_audit_performance_budget_on_bounded_batch(self):
        guids = self.add_movies(11)
        self.baseline()
        for guid in guids:
            self.write_display(make_picture((30, 200, 30)), guid=guid)
        with patch.object(audit, "AUDIT_BATCH_LIMIT", 4):
            started = time.perf_counter()
            with patch.object(audit, "_decode_image", wraps=audit._decode_image) as decoded:
                result = audit.run(self.settings, self.logs.append, scope="incremental")
            elapsed = time.perf_counter() - started

        self.assertEqual(result["checked"], 4)
        self.assertLessEqual(decoded.call_count, 4 * 3, "每部影片最多解码源图/目标图/一张展示图")
        self.assertLess(elapsed, 5.0, "有界巡检必须在性能预算内完成")
        self.assertLess(result["duration"], 5.0)


if __name__ == "__main__":
    unittest.main()
