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

    def test_default_page_is_react_and_legacy_classic_redirects(self):
        from javsp_web.server import classic_page, index_page
        self.assertTrue(str(index_page().path).endswith('next.html'))
        html = classic_page().body.decode()
        self.assertIn("location.replace('/#'", html)
        self.assertIn("'fnos-bridge': '/fnos-bridge'", html)
        self.assertNotIn('data-panel="fnos-bridge"', html)
        self.assertNotIn('__FNOS_BRIDGE_PANEL__', html)

    def test_status_returns_settings_and_preflight(self):
        response = self.client.get("/api/fnos-bridge/status")
        self.assertEqual(response.status_code, 200)
        payload = response.json()
        self.assertIn("running", payload)
        self.assertIn("settings", payload)
        self.assertIn("preflight", payload)
        self.assertIn("trim_db", payload["preflight"])
        self.assertIn("incremental", payload)
        self.assertFalse(payload["resume_pending"])
        self.assertEqual(payload["settings"]["schedule_mode"], "incremental")
        original = manager.status
        manager.status = lambda: {"last_run": {"thumb_audit": {"checked": 2, "cache": {"mounted": False}}}}
        try:
            wired = self.client.get("/api/fnos-bridge/status").json()
        finally:
            manager.status = original
        self.assertEqual(wired["thumb_audit_status"]["checked"], 2)
        self.assertFalse(wired["thumb_audit_status"]["cache"]["mounted"])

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

    def test_plot_backfill_setting_roundtrip(self):
        defaults = self.client.get("/api/fnos-bridge/config").json()["settings"]
        self.assertTrue(defaults["plot_backfill_enabled"])

        response = self.client.put("/api/fnos-bridge/config", json={"settings": {
            "plot_backfill_enabled": False,
        }})
        self.assertEqual(response.status_code, 200)
        saved = json.loads((self.data / "fnos_bridge.json").read_text(encoding="utf-8"))
        self.assertFalse(saved["plot_backfill_enabled"])

    def test_operator_cannot_read_fnox_proxy_credentials(self):
        proxy = "http://user:fnox-pass-7731@proxy.invalid:8080"
        response = self.client.put("/api/fnos-bridge/config", json={"settings": {"proxy": proxy}})
        self.assertEqual(response.status_code, 200, response.text)
        self.assertIn("fnox-pass-7731", response.text)
        saved = json.loads((self.data / "fnos_bridge.json").read_text(encoding="utf-8"))
        self.assertEqual(saved["proxy"], proxy)

        def as_role(role):
            self.client.app.dependency_overrides[current_user] = lambda: {"username": role, "role": role}

        as_role("operator")
        config = self.client.get("/api/fnos-bridge/config")
        status = self.client.get("/api/fnos-bridge/status")
        for reply in (config, status):
            self.assertEqual(reply.status_code, 200, reply.text)
            self.assertNotIn("fnox-pass-7731", reply.text)
            self.assertEqual(reply.json()["settings"]["proxy"], "http://********@proxy.invalid:8080")
        updated = self.client.put("/api/fnos-bridge/config", json={
            "settings": {"proxy": "http://other:fnox-pass-7731@proxy.invalid:9090"}})
        self.assertEqual(updated.status_code, 200, updated.text)
        self.assertNotIn("fnox-pass-7731", updated.text)
        self.assertEqual(updated.json()["settings"]["proxy"], "http://********@proxy.invalid:9090")
        # The worker still receives the full value; admins still read it.
        saved = json.loads((self.data / "fnos_bridge.json").read_text(encoding="utf-8"))
        self.assertIn("fnox-pass-7731", saved["proxy"])
        as_role("admin")
        admin = self.client.get("/api/fnos-bridge/config")
        self.assertIn("fnox-pass-7731", admin.text)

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


class BridgeRunModeTests(unittest.TestCase):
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

    def test_run_defaults_to_incremental_and_rejects_unknown_mode(self):
        manager.wait_idle(30)
        invalid = self.client.post("/api/fnos-bridge/run", json={"mode": "everything"})
        self.assertEqual(invalid.status_code, 400)
        response = self.client.post("/api/fnos-bridge/run", json={})
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json()["mode"], "manual")
        self.assertEqual(response.json()["scope"], "incremental")
        manager.wait_idle(30)

    def test_run_accepts_explicit_full_mode(self):
        manager.wait_idle(30)
        response = self.client.post("/api/fnos-bridge/run", json={"mode": "full", "dry_run": True})
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json()["mode"], "full")
        self.assertEqual(response.json()["scope"], "full")
        manager.wait_idle(30)
