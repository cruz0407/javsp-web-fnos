"""刮削状态判定与检查清单的单元测试。"""
from __future__ import annotations

import tempfile
import os
import time
from unittest.mock import patch
from javsp_web import storage
import unittest
from pathlib import Path

from javsp_web import scrape_status


class ScrapeStatusTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.addCleanup(patch.stopall)
        patch.object(storage,'DATA_DIR',self.root/'state').start()
        self.scraped_dir = self.root / "ABC-123"
        self.new_dir = self.root / "DEF-456"
        self.scraped_dir.mkdir()
        self.new_dir.mkdir()
        self.scraped_video = self.scraped_dir / "ABC-123.mp4"
        self.new_video = self.new_dir / "DEF-456.mp4"
        self.scraped_video.write_bytes(b"v" * 32)
        self.new_video.write_bytes(b"v" * 32)
        for video in (self.scraped_video,self.new_video):os.utime(video,(time.time()-60,time.time()-60))
        (self.scraped_dir / "movie.nfo").write_text("<movie><title>Test title</title></movie>", encoding="utf-8")
        (self.scraped_dir / "poster.jpg").write_bytes(b"p")

    def test_movie_nfo_marks_scraped(self):
        self.assertTrue(scrape_status.is_scraped(self.scraped_video))
        self.assertFalse(scrape_status.is_scraped(self.new_video))

    def test_same_name_nfo_marks_scraped(self):
        (self.new_dir / "DEF-456.nfo").write_text("<movie><title>Test title</title></movie>", encoding="utf-8")
        self.assertTrue(scrape_status.is_scraped(self.new_video))

    def test_flat_folder_does_not_skip_other_movies(self):
        second = self.new_dir / 'XYZ-789.mp4'
        second.write_bytes(b'video')
        (self.new_dir / 'DEF-456.nfo').write_text('<movie><title>Test title</title></movie>')
        self.assertTrue(scrape_status.is_scraped(self.new_video))
        self.assertFalse(scrape_status.is_scraped(second))

    def test_generic_nfo_is_ambiguous_in_a_mixed_folder(self):
        (self.new_dir / 'XYZ-789.mp4').write_bytes(b'video')
        (self.new_dir / 'movie.nfo').write_text('<movie><title>Test title</title></movie>')
        self.assertFalse(scrape_status.is_scraped(self.new_video))

    def test_multipart_movie_can_share_nfo(self):
        self.new_video.unlink()
        first = self.new_dir / 'DEF-456-CD1.mp4'
        second = self.new_dir / 'DEF-456-CD2.mp4'
        first.write_bytes(b'video'); second.write_bytes(b'video')
        (self.new_dir / 'DEF-456-CD1.nfo').write_text('<movie><title>Test title</title></movie>')
        self.assertTrue(scrape_status.is_scraped(second))

    def test_custom_nfo_name_marks_scraped(self):
        (self.new_dir / "custom-info.nfo").write_text("<movie><title>Test title</title></movie>", encoding="utf-8")
        self.assertTrue(scrape_status.is_scraped(self.new_video))

    def test_inspect_directory_counts(self):
        (self.new_dir / "poster.jpg").write_bytes(b"p")
        data = scrape_status.inspect(self.root)
        self.assertEqual(data["total"], 2)
        self.assertEqual(data["scraped"], 1)
        self.assertEqual(data["unscraped"], 1)
        names = {item["name"]: item["scraped"] for item in data["items"]}
        self.assertTrue(names["ABC-123.mp4"])
        self.assertFalse(names["DEF-456.mp4"])

    def test_inspect_single_file(self):
        data = scrape_status.inspect(self.scraped_video)
        self.assertEqual(data["total"], 1)
        self.assertEqual(data["scraped"], 1)

    def test_inspect_missing_path(self):
        data = scrape_status.inspect(self.root / "nope")
        self.assertEqual(data["total"], 0)
        self.assertTrue(data["error"])

    def test_inspect_non_video_file(self):
        text = self.root / "notes.txt"
        text.write_text("x", encoding="utf-8")
        data = scrape_status.inspect(text)
        self.assertEqual(data["total"], 0)
        self.assertIn("不是视频", data["error"])

    def test_directory_scraped_flag(self):
        self.assertTrue(scrape_status.directory_scraped(self.scraped_dir))
        self.assertFalse(scrape_status.directory_scraped(self.new_dir))

    def test_directory_scrape_summary_counts_mixed_folder(self):
        second = self.new_dir / "XYZ-789.mp4"
        second.write_bytes(b"video")
        self.assertEqual(scrape_status.directory_scrape_summary(self.scraped_dir), (1, 0))
        self.assertEqual(scrape_status.directory_scrape_summary(self.new_dir), (0, 2))
        (self.new_dir / "DEF-456.nfo").write_text("<movie><title>Test title</title></movie>", encoding="utf-8")
        self.assertEqual(scrape_status.directory_scrape_summary(self.new_dir), (1, 1))


if __name__ == "__main__":
    unittest.main()
