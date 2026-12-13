"""飞牛封面刷新链路：重刮/补刮后仍显示旧海报的触发链。

只用合成媒体与临时 SQLite，不访问 NAS、不触发真实同步、不含任何凭据。
测试分两类：
- 绿测锁定已经正确的事件时序（完成后入队、按入队路径增量同步、二次同步不重复写、
  全库同步可修复存量旧图）；
- 红测固定当前会留下旧海报的缺陷（写入失败被吞、目标缺失不再补、同名同尺寸改图被
  当成未变更、只匹配到目录条目时影片行仍指向旧图）。修复由飞牛写入一路完成。
"""
from __future__ import annotations

import hashlib
import os
import sqlite3
import tempfile
import time
import unittest
from contextlib import closing
from pathlib import Path
from unittest.mock import patch

from PIL import Image

from javsp_web import storage
from javsp_web.fnos_bridge import config as bridge_config
from javsp_web.fnos_bridge import runner
from javsp_web.fnos_bridge import state as sync_state
from javsp_web.fnos_bridge.manager import BridgeManager
from javsp_web.fnos_bridge.runner import run_once
from javsp_web.fnos_bridge.trimdb import TrimDB

ITEM_COLUMNS = [
    "guid", "type", "path", "title", "original_title", "sort_title", "overview",
    "runtime", "release_date", "adult", "status", "fetch_status", "nfo_path",
    "content_ratings", "update_time", "posters", "backdrops", "poster_width",
    "poster_height", "poster_type", "poster_height_width_try", "backdrop_width",
    "backdrop_height", "backdrop_height_width_try",
]

NFO = """<?xml version="1.0" encoding="UTF-8"?>
<movie>
  <title>合成标题</title>
  <originaltitle>SYNTHETIC</originaltitle>
  <plot>合成简介</plot>
  <runtime>120</runtime>
  <premiered>2026-01-02</premiered>
  <genre>合成类型</genre>
</movie>
"""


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


class PosterRefreshTests(unittest.TestCase):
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
        self.video.write_bytes(b"video-" + b"synthetic")
        self.nfo = self.folder / "movie.nfo"
        self.nfo.write_text(NFO, encoding="utf-8")
        self.img = self.root / "img"
        self.img.mkdir()
        self.db = self.root / "trimmedia.db"
        create_db(self.db)
        self.reset_items()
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

    # ---------- 夹具 ----------

    def reset_items(self, rows=None) -> None:
        con = sqlite3.connect(self.db)
        con.execute("DELETE FROM item")
        for guid, kind, path in rows or [
            ("guid-film", "Video", "/host/ABC-123/ABC-123.mp4"),
            ("guid-dir", "Directory", "/host/ABC-123"),
        ]:
            con.execute("INSERT INTO item (guid,type,path,title) VALUES (?,?,?,?)",
                        (guid, kind, path, "旧标题"))
        con.commit()
        con.close()

    def fetch(self, query, params=()):
        con = sqlite3.connect(self.db)
        con.row_factory = sqlite3.Row
        try:
            return con.execute(query, params).fetchall()
        finally:
            con.close()

    def poster_ref(self, guid: str) -> str:
        row = self.fetch("SELECT posters FROM item WHERE guid=?", (guid,))
        return str(row[0]["posters"] or "") if row else ""

    def target(self, relative: str) -> Path:
        return self.img / relative.lstrip("/")

    def write_image(self, name: str, color, size=(60, 90), fmt="PNG", mtime_ns=None) -> Path:
        path = self.folder / name
        Image.new("RGB", size, color).save(path, fmt)
        if mtime_ns is not None:
            stamp = os.stat(path)
            os.utime(path, ns=(stamp.st_atime_ns, mtime_ns))
        return path

    def reference(self, source: Path, quality=90):
        """当前写入器对 source 的预期产物：返回 (sha256, 解码像素)。"""
        folder = Path(tempfile.mkdtemp(dir=self.root))
        runner._write_webp(str(source), str(folder), "/ref.webp", quality=quality)
        produced = folder / "ref.webp"
        data = produced.read_bytes()
        with Image.open(produced) as image:
            pixels = image.convert("RGB").tobytes()
        return hashlib.sha256(data).hexdigest(), pixels

    def target_state(self, relative: str):
        path = self.target(relative)
        self.assertTrue(path.is_file(), "封面文件不存在：%s" % relative)
        data = path.read_bytes()
        with Image.open(path) as image:
            pixels = image.convert("RGB").tobytes()
        return hashlib.sha256(data).hexdigest(), pixels, path.stat().st_mtime_ns

    def assert_target_matches(self, guid: str, source: Path):
        expected_hash, expected_pixels = self.reference(source)
        actual_hash, actual_pixels, _ = self.target_state(self.poster_ref(guid))
        self.assertEqual(actual_pixels, expected_pixels,
                         "飞牛图片内容与当前海报源不一致（旧图残留）")
        self.assertEqual(actual_hash, expected_hash)

    def run_sync(self, **kwargs):
        return run_once(self.settings, lambda _: None, **kwargs)

    def baseline(self):
        return self.run_sync(mode="full")

    def entry_signature(self) -> str:
        rows = {str(row["nfo_path"]): row for row in sync_state.entries()}
        return str(rows[str(self.nfo.absolute())]["signature"])

    # ---------- 绿测：时序与增量 ----------

    def test_rescrape_refreshes_target_and_directory_reference(self):
        poster = self.write_image("poster.png", (200, 30, 30))
        self.baseline()
        first_ref = self.poster_ref("guid-film")
        first_hash, _, _ = self.target_state(first_ref)
        self.assertEqual(self.poster_ref("guid-dir"), first_ref)

        self.write_image("poster.png", (30, 200, 30))
        sync_state.enqueue([str(self.video)], "scrape")
        summary = self.run_sync(mode="scrape-batch", paths=[str(self.video)])

        self.assertEqual(summary["found"], 1)
        self.assertEqual(summary["updated"], 1)
        second_ref = self.poster_ref("guid-film")
        second_hash, _, _ = self.target_state(second_ref)
        self.assertNotEqual(first_hash, second_hash)
        self.assert_target_matches("guid-film", poster)
        self.assertEqual(self.poster_ref("guid-dir"), second_ref,
                         "影片行与目录行必须引用同一张新封面")
        self.assertEqual(sync_state.pending_count(), 0)

    def test_scrape_enqueue_does_not_advance_baseline_before_sync(self):
        poster = self.write_image("poster.png", (200, 30, 30))
        self.baseline()
        before = self.entry_signature()

        self.write_image("poster.png", (30, 200, 30))
        bridge = BridgeManager()
        bridge._settings = self.settings
        self.assertTrue(bridge.notify_scrape_completed([str(self.video)]))
        self.assertEqual(sync_state.pending_count(), 1)
        self.assertEqual(self.entry_signature(), before,
                         "入队只排队，不能提前把成功签名写成新状态")

        with patch.object(bridge, "run_now", return_value={"started": True}) as run_now:
            bridge._tick(time.time() + 31)
        run_now.assert_called_once_with(mode="scrape-batch", paths=[str(self.video)])

        summary = self.run_sync(mode="scrape-batch", paths=[str(self.video)])
        self.assertEqual(summary["updated"], 1)
        self.assert_target_matches("guid-film", poster)
        self.assertEqual(sync_state.pending_count(), 0)

    def test_repeated_batch_does_not_rewrite_unchanged_target(self):
        poster = self.write_image("poster.png", (200, 30, 30))
        self.baseline()
        reference = self.poster_ref("guid-film")
        _, _, before = self.target_state(reference)

        sync_state.enqueue([str(self.video)], "scrape")
        first = self.run_sync(mode="scrape-batch", paths=[str(self.video)])
        _, _, middle = self.target_state(reference)
        sync_state.enqueue([str(self.video)], "scrape")
        second = self.run_sync(mode="scrape-batch", paths=[str(self.video)])
        _, _, after = self.target_state(reference)

        self.assertEqual(first["found"], 0)
        self.assertEqual(second["found"], 0)
        self.assertEqual(before, middle)
        self.assertEqual(middle, after, "未变更的封面不应重复编码/写入")
        self.assert_target_matches("guid-film", poster)
        self.assertEqual(sync_state.pending_count(), 0)

    def test_full_sync_repairs_stale_and_missing_target(self):
        poster = self.write_image("poster.png", (200, 30, 30))
        self.baseline()
        reference = self.poster_ref("guid-film")
        old_hash, _, _ = self.target_state(reference)

        self.write_image("poster.png", (30, 200, 30))
        # 复现存量的旧图：数据库引用有效，但目标文件仍是上一版内容。
        self.target(reference).write_bytes(b"stale-old-webp")
        self.run_sync(mode="full")
        self.assert_target_matches("guid-film", poster)
        current = self.poster_ref("guid-film")
        self.assertNotEqual(current, reference)

        self.target(current).unlink()
        self.run_sync(mode="full")
        _, _, repaired = self.target_state(current)
        self.assert_target_matches("guid-film", poster)
        self.assertNotEqual(old_hash, self.target_state(current)[0])
        self.assertEqual(self.poster_ref("guid-dir"), current)

    def test_artwork_repair_completion_updates_film_incrementally(self):
        self.baseline()
        self.assertEqual(len(list(self.img.rglob("*.webp"))), 0)
        self.assertEqual(self.poster_ref("guid-film"), "")

        poster = self.write_image("poster.png", (200, 30, 30))
        bridge = BridgeManager()
        bridge._settings = self.settings
        self.assertTrue(bridge.notify_scrape_completed([str(self.video)]))
        with patch.object(bridge, "run_now", return_value={"started": True}) as run_now:
            bridge._tick(time.time() + 31)
        run_now.assert_called_once_with(mode="scrape-batch", paths=[str(self.video)])

        first = self.run_sync(mode="scrape-batch", paths=[str(self.video)])
        self.assertEqual(first["updated"], 1)
        self.assert_target_matches("guid-film", poster)
        first_hash = self.target_state(self.poster_ref("guid-film"))[0]

        self.write_image("poster.png", (30, 200, 30), mtime_ns=time.time_ns() + 10_000_000_000)
        bridge.notify_scrape_completed([str(self.video)])
        second = self.run_sync(mode="scrape-batch", paths=[str(self.video)])
        self.assertEqual(second["updated"], 1)
        self.assert_target_matches("guid-film", poster)
        self.assertNotEqual(first_hash, self.target_state(self.poster_ref("guid-film"))[0])

    def test_repair_and_copy_completions_notify_the_film_path(self):
        from javsp_web import tasks

        for task_type in ("artwork_repair", "copy"):
            with patch("javsp_web.fnos_bridge.manager.manager.notify_scrape_completed") as notify:
                tasks._notify_fnos_after_scrape({
                    "status": "succeeded",
                    "task_type": task_type,
                    "input_files": [str(self.video)],
                })
            notify.assert_called_once_with([str(self.video)])

    def test_signature_cache_is_scoped_to_one_run(self):
        poster = self.write_image("poster.png", (200, 30, 30))
        extensions = self.settings.media_exts
        cache: dict = {}
        first = sync_state.signature(str(self.nfo), extensions, cache)

        self.write_image("poster.png", (30, 200, 30), mtime_ns=time.time_ns() + 10_000_000_000)
        current = sync_state.signature(str(self.nfo), extensions, cache)
        cached = sync_state.signature(str(self.nfo), extensions, cache)
        self.assertEqual(cached, current, "同一轮内允许复用签名")
        self.assertNotEqual(first, current)

        self.write_image("poster.png", (30, 30, 200), mtime_ns=time.time_ns() + 20_000_000_000)
        self.assertNotEqual(sync_state.signature(str(self.nfo), extensions, cache), current,
                            "目录时间戳变化会让同一轮缓存失效，不能隐藏新写入")
        self.assertNotEqual(sync_state.signature(str(self.nfo), extensions), current,
                            "下一轮必须重新计算，不能用上一轮缓存")

    # ---------- 红测：旧海报触发链 ----------

    def test_same_size_same_mtime_rescrape_replaces_old_poster(self):
        """重刮写回同名同尺寸图片且时间戳未变时，入队事件不能被签名相等吞掉。"""
        self.write_image("poster.png", (200, 30, 30))
        self.baseline()
        first_ref = self.poster_ref("guid-film")
        first_hash, _, _ = self.target_state(first_ref)
        original = os.stat(self.folder / "poster.png")

        second = self.write_image("poster.png", (30, 200, 30))
        self.assertEqual(second.stat().st_size, original.st_size,
                         "夹具必须生成同尺寸文件")
        os.utime(second, ns=(original.st_atime_ns, original.st_mtime_ns))

        sync_state.enqueue([str(self.video)], "scrape")
        summary = self.run_sync(mode="scrape-batch", paths=[str(self.video)])

        self.assertEqual(summary["updated"], 1,
                         "显式入队的重刮事件必须真正写一次，而不是清队列后跳过")
        self.assert_target_matches("guid-film", second)
        self.assertNotEqual(first_hash, self.target_state(self.poster_ref("guid-film"))[0])

    def test_failed_webp_write_keeps_entry_retryable(self):
        """_write_webp 失败被吞后，不应把条目记成已同步。"""
        self.write_image("poster.png", (200, 30, 30))
        self.baseline()
        reference = self.poster_ref("guid-film")
        old_hash, _, _ = self.target_state(reference)

        poster = self.write_image("poster.png", (30, 200, 30),
                                  mtime_ns=time.time_ns() + 10_000_000_000)
        with patch.object(Image.Image, "save", side_effect=OSError("disk full")):
            sync_state.enqueue([str(self.video)], "scrape")
            first = self.run_sync(mode="scrape-batch", paths=[str(self.video)])
        self.assertEqual(first["updated"], 0,
                         "封面写入失败时不能报告完成")
        self.assertGreaterEqual(sync_state.pending_count(), 1,
                                "写入失败必须保留重试队列")
        self.assertEqual(self.target_state(reference)[0], old_hash)

        retry = self.run_sync(mode="manual")
        self.assertEqual(retry["updated"], 1)
        self.assert_target_matches("guid-film", poster)
        current = self.poster_ref("guid-film")
        self.assertNotEqual(current, reference)
        self.assertNotEqual(self.target_state(current)[0], old_hash)
        self.assertFalse(self.target(reference).exists(), "旧版本目标图应被清理")

    def test_failed_db_artwork_update_keeps_entry_retryable(self):
        """图片已写出但数据库引用写入失败时，也不能把条目记成已同步。"""
        self.baseline()
        self.assertEqual(self.poster_ref("guid-film"), "")

        poster = self.write_image("poster.png", (30, 200, 30),
                                  mtime_ns=time.time_ns() + 10_000_000_000)
        with patch.object(TrimDB, "update_artwork",
                          side_effect=sqlite3.OperationalError("database is locked")):
            sync_state.enqueue([str(self.video)], "scrape")
            first = self.run_sync(mode="scrape-batch", paths=[str(self.video)])
        self.assertEqual(first["updated"], 0,
                         "数据库封面引用写入失败时不能报告完成")
        self.assertGreaterEqual(sync_state.pending_count(), 1)

        retry = self.run_sync(mode="manual")
        self.assertEqual(retry["updated"], 1)
        self.assert_target_matches("guid-film", poster)

    def test_missing_target_is_repaired_by_incremental_sync(self):
        """飞牛图片目录里的目标文件被清理后，现有签名不会让增量同步永远跳过。"""
        poster = self.write_image("poster.png", (200, 30, 30))
        self.baseline()
        reference = self.poster_ref("guid-film")
        self.target(reference).unlink()

        summary = self.run_sync(mode="manual")

        self.assertEqual(summary["found"], 1,
                         "引用仍在但目标文件缺失时必须重新补齐")
        self.assert_target_matches("guid-film", poster)

    def test_stale_video_row_follows_directory_reference(self):
        """只匹配到目录条目时，同目录影片行的旧封面引用也必须一起更新。"""
        self.reset_items(rows=[
            ("guid-dir", "Directory", "/host/ABC-123"),
            ("guid-video", "Video", "/host/ABC-123/OLD-NAME.mp4"),
        ])
        con = sqlite3.connect(self.db)
        con.execute("UPDATE item SET posters='/aa/bb/poster-old.webp'")
        con.commit()
        con.close()
        poster = self.write_image("poster.png", (200, 30, 30))

        summary = self.run_sync(mode="full")

        self.assertEqual(summary["updated"], 1)
        directory_ref = self.poster_ref("guid-dir")
        self.assertTrue(directory_ref)
        self.assertEqual(self.poster_ref("guid-video"), directory_ref,
                         "影片行仍指向旧封面路径")
        self.assert_target_matches("guid-dir", poster)
        self.assert_target_matches("guid-video", poster)


if __name__ == "__main__":
    unittest.main()