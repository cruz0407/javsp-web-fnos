"""path-history API 的测试（按账号隔离、鉴权、校验）。"""
from __future__ import annotations

import tempfile
import unittest
from pathlib import Path

from fastapi import FastAPI
from fastapi.testclient import TestClient

from javsp_web import path_history_api, storage
from javsp_web.auth import current_user


def build_client(user: dict | None = None) -> TestClient:
    app = FastAPI()
    app.include_router(path_history_api.router)
    if user is not None:
        app.dependency_overrides[current_user] = lambda: user
    return TestClient(app)


class PathHistoryApiTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.data = Path(temporary.name)
        self._original = storage.DATA_DIR
        storage.DATA_DIR = self.data
        self.addCleanup(setattr, storage, "DATA_DIR", self._original)
        self.client = build_client({"username": "alice", "role": "admin"})

    def test_requires_login(self):
        anonymous = build_client(None)
        self.assertEqual(anonymous.get("/api/path-history").status_code, 401)
        self.assertEqual(anonymous.put("/api/path-history", json={"key": "scrape", "path": "/a"}).status_code, 401)

    def test_get_returns_histories(self):
        self.client.put("/api/path-history", json={"key": "scrape", "path": "/video/A"})
        payload = self.client.get("/api/path-history").json()
        self.assertIn("histories", payload)
        self.assertEqual(payload["histories"]["scrape"]["last"], "/video/A")

    def test_put_returns_record_and_persists(self):
        response = self.client.put("/api/path-history", json={"key": "scrape", "path": "/video/B"})
        self.assertEqual(response.status_code, 200)
        record = response.json()
        self.assertEqual(record["last"], "/video/B")
        self.assertEqual(record["recent"], ["/video/B"])
        stored = self.client.get("/api/path-history").json()["histories"]["scrape"]
        self.assertEqual(stored["last"], "/video/B")

    def test_invalid_key_rejected(self):
        response = self.client.put("/api/path-history", json={"key": "evil", "path": "/x"})
        self.assertEqual(response.status_code, 400)

    def test_accounts_isolated_via_api(self):
        self.client.put("/api/path-history", json={"key": "scrape", "path": "/alice"})
        bob = build_client({"username": "bob", "role": "admin"})
        self.assertEqual(bob.get("/api/path-history").json()["histories"], {})


if __name__ == "__main__":
    unittest.main()
