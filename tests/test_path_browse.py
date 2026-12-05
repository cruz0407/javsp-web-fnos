"""容器路径浏览（目录枚举）的单元测试。"""
from __future__ import annotations

import tempfile
import time
import unittest
from pathlib import Path

from javsp_web.path_browse import PathBrowseError, browse_directory

VIDEO_EXTS = {".mp4", ".mkv"}


class PathBrowseTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        (self.root / "movies").mkdir()
        video = self.root / "movies" / "ABC-123.mp4"
        video.write_bytes(b"x" * 2048)
        (self.root / "movies" / "notes.txt").write_text("n", encoding="utf-8")
        (self.root / "photos").mkdir()

    def test_lists_dirs_first_and_video_metadata(self):
        data = browse_directory(self.root, "/", VIDEO_EXTS)
        self.assertEqual(data["path"], "/")
        self.assertIsNone(data["parent"])
        names = [entry["name"] for entry in data["entries"]]
        self.assertEqual(names, ["movies", "photos"])
        data = browse_directory(self.root, "/movies", VIDEO_EXTS)
        entries = {entry["name"]: entry for entry in data["entries"]}
        self.assertIn("ABC-123.mp4", entries)
        self.assertNotIn("notes.txt", entries)
        self.assertEqual(entries["ABC-123.mp4"]["kind"], "file")
        self.assertEqual(entries["ABC-123.mp4"]["size"], 2048)
        self.assertIsInstance(entries["ABC-123.mp4"]["mtime"], int)
        self.assertEqual(data["parent"], "/")

    def test_enter_directory_returns_its_children_and_parent(self):
        data = browse_directory(self.root, "/movies", VIDEO_EXTS)
        self.assertEqual(data["parent"], "/")
        self.assertEqual(data["entries"][0]["kind"], "file")

    def test_escape_attempt_rejected(self):
        with self.assertRaises(PathBrowseError):
            browse_directory(self.root, "/../etc", VIDEO_EXTS)

    def test_missing_directory_rejected(self):
        with self.assertRaises(PathBrowseError):
            browse_directory(self.root, "/nope", VIDEO_EXTS)

    def test_file_path_rejected(self):
        with self.assertRaises(PathBrowseError):
            browse_directory(self.root, "/movies/ABC-123.mp4", VIDEO_EXTS)

    def test_entries_expose_scraped_flag(self):
        (self.root / "movies" / "movie.nfo").write_text("<movie><title>Test title</title></movie>", encoding="utf-8")
        mixed = self.root / "mixed"
        mixed.mkdir()
        (mixed / "MIX-001.mp4").write_bytes(b"x")
        (mixed / "MIX-001.nfo").write_text("<movie><title>Old</title></movie>", encoding="utf-8")
        (mixed / "MIX-002.mp4").write_bytes(b"x")
        data = browse_directory(self.root, "/movies", VIDEO_EXTS)
        entries = {entry["name"]: entry for entry in data["entries"]}
        self.assertTrue(entries["ABC-123.mp4"]["scraped"])
        root_data = browse_directory(self.root, "/", VIDEO_EXTS)
        dirs = {entry["name"]: entry for entry in root_data["entries"]}
        self.assertTrue(dirs["movies"]["scraped"])
        self.assertEqual(dirs["movies"]["unscraped"], 0)
        self.assertFalse(dirs["photos"]["scraped"])
        self.assertEqual(dirs["photos"]["unscraped"], 0)
        self.assertTrue(dirs["mixed"]["scraped"])
        self.assertEqual(dirs["mixed"]["unscraped"], 1)

    def test_mtime_is_recent(self):
        data = browse_directory(self.root, "/movies", VIDEO_EXTS)
        entry = next(item for item in data["entries"] if item["name"] == "ABC-123.mp4")
        self.assertLessEqual(abs(entry["mtime"] - int(time.time())), 120)


if __name__ == "__main__":
    unittest.main()
