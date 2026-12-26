"""Regression tests for 270 audit fixes F1 (task secrets), F3 (image SSRF), F4 (file modes)."""
from __future__ import annotations

import io
import json
import os
import stat
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import yaml
from fastapi.testclient import TestClient
from PIL import Image

from javsp_web import artwork_repair, storage, tasks

PROXY = "http://user:proxy-pass-7731@proxy.local:8080"
ENGINES = [{
    "name": "openai",
    "api_key": "sk-translate-9911",
    "app_id": "baidu-app-5521",
    "url": "https://api.example.com/v1?api_key=query-key-6612&model=x",
}]
SECRETS = ["proxy-pass-7731", "sk-translate-9911", "baidu-app-5521", "query-key-6612"]


class TaskDetailRedactionTests(unittest.TestCase):
    def setUp(self):
        directory = self.enterContext(tempfile.TemporaryDirectory(prefix="f1-task-secrets-"))
        previous = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(previous):
                self.enterContext(patch.object(storage, name, Path(directory) / value.relative_to(previous)))
        storage.ensure_seed_data()
        self.folder = Path(directory) / "media"
        self.folder.mkdir()
        self.video = self.folder / "TEST-001.mp4"
        self.video.write_bytes(b"video")
        self.nfo = self.folder / "TEST-001.nfo"
        self.nfo.write_text("<movie><title>Fixture</title></movie>", encoding="utf-8")
        self.config_data = {
            "copywriting": {"fetch": True, "translate": True, "copy_crawlers": ["dmm"]},
            "translator": {"translation_engines": ENGINES},
            "network": {"proxy_server": PROXY, "retry": 3},
        }
        decision = {"nfo": str(self.nfo), "identity": "TEST-001", "nfo_title": "Fixture", "reason": "fixture"}
        copy_task = tasks._make_copy_task(
            [str(self.video)], decision, "preset-secret", {"name": "Secret preset"},
            "batch-1", "manual", None, self.config_data)
        repair_task = artwork_repair.make_task(
            [str(self.video)], "preset-secret", "batch-1", "manual",
            {"reason": "补图", "artwork": {"fanart_file": str(self.folder / "fanart.jpg"),
                                          "poster_file": str(self.folder / "poster.jpg")}},
            self.config_data)
        for key in ("nfo_file", "dvdid", "title", "copywriting_enabled", "copywriting_translate",
                    "copy_crawlers", "translation_engines", "network", "library_id",
                    "preset_id", "preset_name"):
            repair_task[key] = copy_task.get(key)
        repair_task["copy_gap"] = True
        crawler_test = {
            "id": "crawler-test-secret", "task_type": "crawler_test", "name": "单源测试",
            "file_name": "TEST-001", "input_directory": "", "size_bytes": 0, "status": "queued",
            "created_at": "2026-01-01T00:00:00+00:00", "source": "crawler_test",
            "preset_id": "preset-secret", "preset_name": "Secret preset",
            "network": self.config_data["network"], "log_tail": [],
        }
        actor_backfill = {
            "id": "actor-backfill-secret", "task_type": "actor_backfill", "name": "补演员",
            "file_name": "TEST-001.mp4", "input_directory": str(self.folder), "size_bytes": 5,
            "status": "queued", "created_at": "2026-01-01T00:00:00+00:00", "source": "manual",
            "preset_id": "preset-secret", "preset_name": "Secret preset",
            "network": self.config_data["network"],
            "translation_engines": ENGINES, "log_tail": [],
        }
        self.tasks_by_type = {
            "copy": copy_task,
            "artwork_repair": repair_task,
            "crawler_test": crawler_test,
            "actor_backfill": actor_backfill,
        }
        for task in self.tasks_by_type.values():
            storage.upsert_task(task)
        from javsp_web import server

        self.server = server
        self.client = self.enterContext(TestClient(server.app))
        previous_overrides = dict(server.app.dependency_overrides)
        self.addCleanup(lambda: (server.app.dependency_overrides.clear(),
                                server.app.dependency_overrides.update(previous_overrides)))

    def as_role(self, role):
        self.server.app.dependency_overrides[self.server.current_user] = lambda: {"username": role, "role": role}

    def assert_no_secret(self, text):
        for secret in SECRETS:
            self.assertNotIn(secret, text)

    def test_operator_task_details_are_redacted_for_every_task_type(self):
        self.as_role("operator")
        for task_type, record in self.tasks_by_type.items():
            with self.subTest(task_type=task_type):
                response = self.client.get(f"/api/tasks/{record['id']}")
                self.assertEqual(response.status_code, 200, response.text)
                self.assert_no_secret(response.text)
                body = response.json()
                if body.get("network"):
                    self.assertEqual(body["network"]["proxy_server"], "http://********@proxy.local:8080")
                    self.assertEqual(body["network"]["retry"], 3)
                if body.get("translation_engines"):
                    engine = body["translation_engines"][0]
                    self.assertEqual(engine["api_key"], "********")
                    self.assertEqual(engine["app_id"], "********")
                    self.assertIn("api_key=********", engine["url"])
                    self.assertIn("model=x", engine["url"])
                    self.assertEqual(engine["name"], "openai")

    def test_admin_task_detail_keeps_worker_credentials(self):
        self.as_role("admin")
        record = self.tasks_by_type["copy"]
        response = self.client.get(f"/api/tasks/{record['id']}")
        self.assertEqual(response.status_code, 200, response.text)
        text = response.text
        for secret in SECRETS:
            self.assertIn(secret, text)


class FakeResponse:
    def __init__(self, status_code=200, headers=None, body=b"", url=""):
        self.status_code = status_code
        self.headers = headers or {}
        self.url = url
        self.history = []
        self.is_redirect = False
        self._body = body
        self.closed = False

    def raise_for_status(self):
        if self.status_code >= 400:
            raise OSError(f"HTTP {self.status_code}")

    def iter_content(self, chunk_size=1):
        if self._body:
            yield self._body

    def close(self):
        self.closed = True


class ImageRetrySsrfTests(unittest.TestCase):
    def setUp(self):
        self.folder = Path(self.enterContext(tempfile.TemporaryDirectory(prefix="f3-image-ssrf-")))
        self.target = self.folder / "0.png"

    def test_loopback_private_and_link_local_are_rejected_without_fetching(self):
        urls = [
            "http://127.0.0.1:18080/internal.png",
            "http://10.0.0.1/internal.png",
            "http://192.168.1.10/internal.png",
            "http://169.254.169.254/latest/meta-data/",
            "http://[::1]/internal.png",
            "http://[fe80::1]/internal.png",
        ]
        for url in urls:
            with self.subTest(url=url), patch.object(tasks.requests, "get") as fetch:
                with self.assertRaises(ValueError):
                    tasks._download_retry_image(url, self.target)
                fetch.assert_not_called()
                self.assertFalse(self.target.exists())

    def test_redirect_to_private_address_is_blocked_before_the_second_hop(self):
        redirect = FakeResponse(302, {"Location": "http://127.0.0.1:18080/internal.png"})
        with patch.object(tasks.requests, "get", return_value=redirect) as fetch, \
                self.assertRaises(ValueError):
            tasks._download_retry_image("http://93.184.216.34/public.png", self.target)
        self.assertEqual(fetch.call_count, 1)
        self.assertFalse(fetch.call_args.kwargs["allow_redirects"])
        self.assertTrue(redirect.closed)
        self.assertFalse(self.target.exists())

    def test_public_image_download_keeps_working_without_auto_redirects(self):
        image = io.BytesIO()
        Image.new("RGB", (64, 96), "blue").save(image, format="PNG")
        response = FakeResponse(200, {"Content-Type": "image/png"}, image.getvalue(),
                                "http://93.184.216.34/public.png")
        with patch.object(tasks.requests, "get", return_value=response) as fetch:
            self.assertTrue(tasks._download_retry_image("http://93.184.216.34/public.png", self.target))
        self.assertTrue(self.target.is_file())
        self.assertFalse(fetch.call_args.kwargs["allow_redirects"])
        self.assertTrue(fetch.call_args.kwargs["stream"])


@unittest.skipIf(os.name == "nt", "POSIX file modes are not meaningful on Windows")
class CredentialFileModeTests(unittest.TestCase):
    def setUp(self):
        directory = self.enterContext(tempfile.TemporaryDirectory(prefix="f4-modes-"))
        self.root = Path(directory)
        previous = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(previous):
                self.enterContext(patch.object(storage, name, self.root / value.relative_to(previous)))
        self.enterContext(patch.object(tasks, "DATA_DIR", self.root))

    def assert_private(self, path):
        self.assertTrue(Path(path).is_file(), path)
        self.assertEqual(stat.S_IMODE(Path(path).stat().st_mode), 0o600, path)

    def test_seed_and_credential_json_files_are_private(self):
        storage.ensure_seed_data()
        for path in (storage.USERS_FILE, storage.CONFIG_FILE, storage.PRESETS_FILE):
            self.assert_private(path)
        storage.save_downloaders([{"id": "q", "url": "http://q.local", "username": "u", "password": "p"}])
        storage.save_media_servers([{"id": "m", "name": "M", "type": "emby", "url": "http://m.local", "api_key": "k"}])
        storage.save_cookiecloud_settings({"enabled": True, "server_url": "https://cc.local", "uuid": "u",
                                           "password": "secret"})
        storage.write_config(yaml.safe_dump({"network": {"proxy_server": PROXY}}))
        storage.upsert_task({"id": "perm-task", "status": "queued", "created_at": "2026-01-01T00:00:00+00:00"})
        for path in (storage.QBITTORRENT_FILE, storage.MEDIA_SERVERS_FILE,
                     storage.COOKIECLOUD_FILE, storage.CONFIG_FILE, storage.TASKS_DB_FILE):
            self.assert_private(path)

    def test_existing_world_readable_file_is_tightened_on_replace(self):
        target = self.root / "users.json"
        target.write_text("[]", encoding="utf-8")
        os.chmod(target, 0o644)
        storage.write_private_text(target, "[]")
        self.assert_private(target)

    def test_task_snapshot_and_cookie_snapshot_are_private(self):
        config_path, _ = tasks._build_task_config(
            "perm-task", str(self.root), "default", snapshot=({"scanner": {}}, {"name": "P"}))
        self.assert_private(config_path)
        cookie_file = self.root / "task-cookiecloud" / "perm-task.json"
        storage.write_private_text(cookie_file, json.dumps({"example.test": {"a": "b"}}))
        self.assert_private(cookie_file)


if __name__ == "__main__":
    unittest.main()
