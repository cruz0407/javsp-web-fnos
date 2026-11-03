"""账号级路径历史存储的单元测试。"""
from __future__ import annotations

import json
import os
import tempfile
import unittest
from pathlib import Path

from javsp_web import path_history, storage


class PathHistoryTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.data = Path(temporary.name)
        self._original = storage.DATA_DIR
        storage.DATA_DIR = self.data
        self.addCleanup(setattr, storage, "DATA_DIR", self._original)

    def test_record_and_load(self):
        record = path_history.record_path("alice", "scrape", "/video/A")
        self.assertEqual(record["last"], "/video/A")
        self.assertEqual(record["recent"], ["/video/A"])
        histories = path_history.load_history("alice")
        self.assertEqual(histories["scrape"]["last"], "/video/A")

    @unittest.skipUnless(os.name == 'posix', 'POSIX mode bits are not supported by Windows')
    def test_history_file_permissions(self):
        path_history.record_path('alice', 'scrape', '/video/A')
        self.assertEqual(path_history.history_path().stat().st_mode & 0o777, 0o600)

    def test_recent_is_deduped_and_ordered(self):
        for path in ("/a", "/b", "/c", "/a"):
            path_history.record_path("alice", "scrape", path)
        record = path_history.load_history("alice")["scrape"]
        self.assertEqual(record["last"], "/a")
        self.assertEqual(record["recent"], ["/a", "/c", "/b"])

    def test_recent_limited_to_five(self):
        for index in range(8):
            path_history.record_path("alice", "scrape", f"/d{index}")
        self.assertEqual(len(path_history.load_history("alice")["scrape"]["recent"]), 5)

    def test_accounts_are_isolated(self):
        path_history.record_path("alice", "scrape", "/alice")
        path_history.record_path("bob", "scrape", "/bob")
        self.assertEqual(path_history.load_history("alice")["scrape"]["last"], "/alice")
        self.assertEqual(path_history.load_history("bob")["scrape"]["last"], "/bob")
        self.assertEqual(path_history.load_history("carol"), {})

    def test_invalid_key_rejected(self):
        with self.assertRaises(path_history.HistoryError):
            path_history.record_path("alice", "evil", "/x")
        with self.assertRaises(path_history.HistoryError):
            path_history.record_path("alice", "scrape", "")
        with self.assertRaises(path_history.HistoryError):
            path_history.record_path("", "scrape", "/x")

    def test_corrupted_file_degrades_to_empty(self):
        path_history.history_path().parent.mkdir(parents=True, exist_ok=True)
        path_history.history_path().write_text("not-json{", encoding="utf-8")
        self.assertEqual(path_history.load_history("alice"), {})
        record = path_history.record_path("alice", "scrape", "/ok")
        self.assertEqual(record["last"], "/ok")
        payload = json.loads(path_history.history_path().read_text(encoding="utf-8"))
        self.assertEqual(payload["alice"]["scrape"]["last"], "/ok")


if __name__ == "__main__":
    unittest.main()
