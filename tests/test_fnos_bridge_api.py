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
        response = self.client.get("/fnos-bridge")
        self.assertEqual(response.status_code, 200)
        self.assertIn("飞牛同步", response.text)
        self.assertIn("/api/fnos-bridge/status", response.text)
        self.assertNotIn("__ASSET_VERSION__", response.text)  # 占位符应已被替换为资源版本
        self.assertIn("?v=", response.text)

    def test_page_has_instant_sync_feedback(self):
        response = self.client.get("/fnos-bridge")
        self.assertIn("同步完成：成功", response.text)
        self.assertIn("setButtonBusy", response.text)
        self.assertIn("next_run_ts", response.text)
        self.assertIn("pendingRun", response.text)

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
