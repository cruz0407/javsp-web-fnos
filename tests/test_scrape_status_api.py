"""刮削状态检查 API 的测试。"""
from __future__ import annotations

import tempfile
import os
import time
from unittest.mock import patch
from javsp_web import storage
import unittest
from pathlib import Path

from fastapi import FastAPI
from fastapi.testclient import TestClient

from javsp_web import scrape_status_api
from javsp_web.auth import current_user


def build_client(user: dict | None = None) -> TestClient:
    app = FastAPI()
    app.include_router(scrape_status_api.router)
    if user is not None:
        app.dependency_overrides[current_user] = lambda: user
    return TestClient(app)


class ScrapeStatusApiTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.addCleanup(patch.stopall)
        patch.object(storage,'DATA_DIR',self.root/'state').start()
        done = self.root / "ABC-123"
        new = self.root / "DEF-456"
        done.mkdir()
        new.mkdir()
        (done / "ABC-123.mp4").write_bytes(b"v" * 16)
        (new / "DEF-456.mp4").write_bytes(b"v" * 16)
        (done / "movie.nfo").write_text("<movie><title>Test title</title></movie>", encoding="utf-8")
        for video in self.root.rglob('*.mp4'):os.utime(video,(time.time()-60,time.time()-60))
        self.client = build_client({"username": "alice", "role": "admin"})

    def test_requires_login(self):
        anonymous = build_client(None)
        self.assertEqual(anonymous.post("/api/scrape-status", json={"path": str(self.root)}).status_code, 401)

    def test_counts_scraped_and_unscraped(self):
        response = self.client.post("/api/scrape-status", json={"path": str(self.root)})
        self.assertEqual(response.status_code, 200)
        data = response.json()
        self.assertEqual(data["total"], 2)
        self.assertEqual(data["scraped"], 1)
        self.assertEqual(data["unscraped"], 1)
        self.assertEqual(data["error"], "")

    def test_missing_path_rejected(self):
        self.assertEqual(self.client.post("/api/scrape-status", json={}).status_code, 400)

    def test_nonexistent_path_returns_error(self):
        data = self.client.post("/api/scrape-status", json={"path": str(self.root / "nope")}).json()
        self.assertTrue(data["error"])
        self.assertEqual(data["total"], 0)


if __name__ == "__main__":
    unittest.main()
