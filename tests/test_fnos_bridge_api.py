"""「飞牛同步」页面与 API 的测试。"""
from __future__ import annotations

import json
import tempfile
import unittest
from pathlib import Path

from fastapi import FastAPI
from fastapi.testclient import TestClient

from javsp_web import fnos_bridge_api, storage
from javsp_web.auth import current_user
from javsp_web.fnos_bridge.manager import manager


def build_client() -> TestClient:
    app = FastAPI()
    app.include_router(fnos_bridge_api.router)
    app.dependency_overrides[current_user] = lambda: {"username": "admin", "role": "admin"}
    return TestClient(app)


class BridgeApiTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.data = Path(temporary.name)
        self._original_data = storage.DATA_DIR
        storage.DATA_DIR = self.data
        manager._settings = None
        manager.stop()
        self.client = build_client()
        self.addCleanup(self._restore)

    def _restore(self):
        manager.stop()
        manager._settings = None
        storage.DATA_DIR = self._original_data

    def test_page_renders(self):
        response = self.client.get("/fnos-bridge", follow_redirects=False)
        self.assertEqual(response.status_code, 307)
        self.assertEqual(response.headers['location'], '/#fnos-bridge')

    def test_default_page_is_react_and_classic_keeps_sync_feedback(self):
        from javsp_web.server import classic_page, index_page
        self.assertTrue(str(index_page().path).endswith('next.html'))
        html = classic_page().body.decode()
        self.assertIn('data-panel="fnos-bridge"', html)
        self.assertIn('id="bridge-action-message"', html)
        self.assertIn('id="bridge-after-scrape"', html)
        self.assertNotIn('__FNOS_BRIDGE_PANEL__', html)
        self.assertNotIn('__ASSET_VERSION__', html)
        self.assertIn('/assets/fnos-bridge.js?v=', html)

    def test_status_returns_settings_and_preflight(self):
        response = self.client.get("/api/fnos-bridge/status")
        self.assertEqual(response.status_code, 200)
        payload = response.json()
        self.assertIn("running", payload)
        self.assertIn("settings", payload)
        self.assertIn("preflight", payload)
        self.assertIn("trim_db", payload["preflight"])

    def test_invalid_cron_rejected(self):
        response = self.client.put("/api/fnos-bridge/config", json={"settings": {"cron": "bad cron"}})
        self.assertEqual(response.status_code, 400)
        self.assertIn("cron", response.json()["detail"])

    def test_save_config_roundtrip(self):
        response = self.client.put(
            "/api/fnos-bridge/config",
            json={"settings": {"cron": "*/30 * * * *", "trim_db": "/tmp/does-not-exist.db"}},
        )
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json()["settings"]["cron"], "*/30 * * * *")
        saved = json.loads((self.data / "fnos_bridge.json").read_text(encoding="utf-8"))
        self.assertEqual(saved["cron"], "*/30 * * * *")

    def test_logs_endpoint(self):
        manager.log("[INFO] 单元测试日志")
        response = self.client.get("/api/fnos-bridge/logs?limit=10")
        self.assertEqual(response.status_code, 200)
        self.assertTrue(any("单元测试日志" in line for line in response.json()["logs"]))

    def test_run_endpoint_starts_sync(self):
        manager.wait_idle(5)
        response = self.client.post("/api/fnos-bridge/run", json={"dry_run": True})
        self.assertEqual(response.status_code, 200)
        self.assertTrue(response.json()["started"])
        manager.wait_idle(30)
        status = self.client.get("/api/fnos-bridge/status").json()
        self.assertIsNotNone(status["last_run"])


if __name__ == "__main__":
    unittest.main()
