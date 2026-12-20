#!/usr/bin/env python3
"""Isolated cross-service E2E: real Guangyapan integration HTTP server (fake
cloud) + JavSP Go download manager (dlmgr) via TestCrossServiceE2E.

Usage:
  python tests/e2e_dlmgr_guangyapan.py --guangyapan <guangyapan-repo> [--files 1|2]

No network, NAS, real accounts or real magnets are used: everything runs on
127.0.0.1 with temporary directories.
"""
import argparse
import json
import os
import secrets
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from http.server import ThreadingHTTPServer

TOKEN = os.environ.get("E2E_INTEGRATION_TOKEN") or secrets.token_hex(16)


def load_guangyapan(repo):
    repo = os.path.abspath(repo)
    if repo not in sys.path:
        sys.path.insert(0, repo)
    from guangyapan.integration import IntegrationManager, hash_token  # noqa: E402  # type: ignore[import-not-found]
    from guangyapan.web_server import RequestHandler  # noqa: E402  # type: ignore[import-not-found]
    return IntegrationManager, hash_token, RequestHandler


class CloudAndDownloads:
    """Fake Guangyapan cloud + fake local transfer worker."""

    def __init__(self, config_path, allowed_roots, token_hash, file_count):
        self.config_path = config_path
        self.config = {
            "integration": {
                "enabled": True,
                "token_hash": token_hash,
                "allowed_roots": allowed_roots,
                "stability_seconds": 0,
                "max_attempts": 3,
                "reconcile_interval_seconds": 60,
            }
        }
        self.file_count = file_count
        self.lock = threading.Lock()
        self.tasks = []
        self.children = {}
        self.downloads = {}
        self._seq = 0
        self._cloud_files = []
        for idx in range(file_count):
            name = f"E2E-{idx + 1:03d}.mp4"
            size = 10 + idx
            self._cloud_files.append({"fileName": name, "fileSize": size})

    def resolve_res(self, url):
        return {"btResInfo": {"fileName": "E2E Pack", "subfiles": [
            {"fileIndex": idx, "fileName": item["fileName"], "fileSize": item["fileSize"]}
            for idx, item in enumerate(self._cloud_files)
        ]}}

    def cloud_add_magnet(self, magnet, parent_id="", file_indexes=None, new_name=None):
        with self.lock:
            self._seq += 1
            task_id = f"cloud-e2e-{self._seq}"
            self.tasks.append({"taskId": task_id, "created": time.time(), "done": False, "multi": self.file_count > 1})
            return {"code": 0, "data": {"taskId": task_id}}

    def list_cloud_tasks(self, page=0, page_size=100):
        with self.lock:
            now = time.time()
            for task in self.tasks:
                if not task["done"] and now - task["created"] >= 0.2:
                    task["done"] = True
                    if task["multi"]:
                        folder_id = f"folder-{task['taskId']}"
                        task.update({"status": 2, "resType": 2, "fileId": folder_id, "fileName": "E2E Pack"})
                        self.children[folder_id] = [
                            {"fileId": f"{folder_id}-f{idx}", "fileName": item["fileName"], "resType": 1, "fileSize": item["fileSize"]}
                            for idx, item in enumerate(self._cloud_files)
                        ]
                    else:
                        item = self._cloud_files[0]
                        task.update({"status": 2, "resType": 1, "fileId": f"file-{task['taskId']}",
                                     "fileName": item["fileName"], "fileSize": item["fileSize"]})
            items = self.tasks[page * page_size:(page + 1) * page_size]
            visible = []
            for task in items:
                visible.append({k: v for k, v in task.items() if k in ("taskId", "status", "resType", "fileId", "fileName", "fileSize")})
            return {"list": visible, "total": len(self.tasks)}

    def list_all_files(self, parent_id=""):
        with self.lock:
            return list(self.children.get(parent_id, []))

    # ---- fake local downloads (FileDownloader stand-in) ----
    def start_download_task(self, file_id, file_name, target_dir=None, file_size=0):
        with self.lock:
            self._seq += 1
            task_id = f"dl-{self._seq}"
            path = os.path.join(target_dir or "", file_name)
            task = {"taskId": task_id, "fileId": file_id, "fileName": file_name, "status": "downloading",
                    "path": path, "targetDir": target_dir, "fileSize": file_size, "percent": 0, "error": None}
            self.downloads[task_id] = task

        def worker():
            time.sleep(0.15)
            try:
                os.makedirs(os.path.dirname(path), exist_ok=True)
                with open(path, "wb") as handle:
                    handle.write(b"x" * max(1, int(file_size or 1)))
                with self.lock:
                    self.downloads[task_id]["status"] = "completed"
                    self.downloads[task_id]["percent"] = 100
            except Exception as exc:  # pragma: no cover
                with self.lock:
                    self.downloads[task_id]["status"] = "failed"
                    self.downloads[task_id]["error"] = str(exc)

        threading.Thread(target=worker, daemon=True).start()
        return task_id

    def get_downloads_snapshot(self):
        with self.lock:
            return {key: dict(value) for key, value in self.downloads.items()}

    def cancel_download_task(self, task_id):
        with self.lock:
            task = self.downloads.get(task_id)
            if task:
                task["status"] = "cancelled"
        return True


class E2EApp:
    def __init__(self, client):
        self.client = client
        self.integration = None

    def start_download_task(self, file_id, file_name, target_dir=None, file_size=0):
        return self.client.start_download_task(file_id, file_name, target_dir=target_dir, file_size=file_size)

    def get_downloads_snapshot(self):
        return self.client.get_downloads_snapshot()

    def cancel_download_task(self, task_id):
        return self.client.cancel_download_task(task_id)

    def log(self, level, category, message, details=None):
        print(f"[guangyapan:{level}] {message} {details or ''}", flush=True)


def find_go():
    env = os.environ.get("GO_BIN")
    if env and os.path.exists(env):
        return env
    candidate = shutil.which("go")
    if candidate:
        return candidate
    raise SystemExit("go binary not found; add go to PATH or set GO_BIN")


def http_json(method, url, headers=None, body=None):
    parsed = urllib.parse.urlparse(url)
    if parsed.scheme not in ("http", "https") or parsed.hostname not in ("127.0.0.1", "localhost"):
        raise ValueError(f"refusing non-local URL: {url}")
    data = json.dumps(body).encode("utf-8") if body is not None else None
    hdrs = dict(headers or {})
    if data is not None:
        hdrs["Content-Type"] = "application/json"
    request = urllib.request.Request(url, data=data, headers=hdrs, method=method)
    try:
        with urllib.request.urlopen(request, timeout=10) as response:  # noqa: S310  # local loopback only
            return response.status, json.loads(response.read().decode("utf-8"))
    except urllib.error.HTTPError as exc:
        return exc.code, json.loads(exc.read().decode("utf-8"))


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--guangyapan", default=os.environ.get("GUANGYAPAN_REPO", "../guangyapan-fnos"))
    parser.add_argument("--files", type=int, default=1, choices=(1, 2))
    parser.add_argument("--javsp-repo", default=os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    args = parser.parse_args()

    IntegrationManager, hash_token, RequestHandler = load_guangyapan(args.guangyapan)
    tmp = tempfile.mkdtemp(prefix="e2e-dlmgr-")
    local_root = os.path.join(tmp, "guangya").replace("\\", "/")
    os.makedirs(local_root, exist_ok=True)
    config_path = os.path.join(tmp, "config.json")
    cloud = CloudAndDownloads(config_path, [local_root], hash_token(TOKEN), args.files)
    app = E2EApp(cloud)
    app.integration = IntegrationManager(app, version="1.2.18")
    scan_out = os.path.join(tmp, "scans.jsonl")

    class QuietHandler(RequestHandler):
        def log_message(self, *a, **k):
            pass

    QuietHandler.app = app
    server = ThreadingHTTPServer(("127.0.0.1", 0), QuietHandler)  # type: ignore[arg-type]
    threading.Thread(target=server.serve_forever, daemon=True).start()
    base = f"http://127.0.0.1:{server.server_address[1]}"

    try:
        # auth negative + whitelist negative on the real service HTTP surface
        status, _ = http_json("GET", base + "/api/integration/health")
        assert status == 401, status
        status, _ = http_json("GET", base + "/api/integration/health", headers={"X-Integration-Token": TOKEN})
        assert status == 200, status
        status, body = http_json("POST", base + "/api/integration/jobs",
                                 headers={"X-Integration-Token": TOKEN},
                                 body={"magnet": "magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567",
                                       "target_dir": "/etc"})
        assert status == 403 and body.get("code") == "forbidden", (status, body)

        go = find_go()
        env = dict(os.environ)
        env.update({
            "PATH": os.path.dirname(go) + os.pathsep + env.get("PATH", ""),
            "DLMGR_E2E_URL": base,
            "DLMGR_E2E_TOKEN": TOKEN,
            "DLMGR_E2E_LOCAL_ROOT": local_root,
            "DLMGR_E2E_SERVICE_ROOT": local_root,
            "DLMGR_E2E_MAGNET": "magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567&dn=E2E-Pack",
            "DLMGR_E2E_EXPECT_FILES": str(args.files),
            "DLMGR_E2E_SCAN_OUT": scan_out,
        })
        go_dir = os.path.join(args.javsp_repo, "go")
        result = subprocess.run([go, "test", "./internal/dlmgr", "-run", "TestCrossServiceE2E", "-count=1", "-v"],
                                cwd=go_dir, env=env, capture_output=True, text=True, encoding="utf-8", errors="replace")
        sys.stdout.write(result.stdout)
        sys.stderr.write(result.stderr)
        if result.returncode != 0:
            raise SystemExit(result.returncode)

        jobs = app.integration.list_jobs()
        assert len(jobs) == 1, jobs
        job = jobs[0]
        assert job["status"] == "local_done", job
        assert len(job["files"]) == args.files, job["files"]
        for item in job["files"]:
            assert item["state"] == "verified" and item["path"], item
            assert os.path.isfile(item["path"]) and os.path.getsize(item["path"]) > 0, item["path"]
        assert not job["quarantine_dir"], job["quarantine_dir"]
        assert os.path.isfile(os.path.join(os.path.dirname(config_path), "integration_jobs.json"))
        with open(scan_out, encoding="utf-8") as handle:
            scan_lines = [line for line in handle.read().splitlines() if line.strip()]
        assert len(scan_lines) == 1, scan_lines
        record = json.loads(scan_lines[0])
        assert len(record["files"]) == args.files, record
        assert record["preset"] == "default", record
        print(f"E2E OK: files={args.files} job={job['job_id']} scrapes=1 scanned={record['files']}")
    finally:
        server.shutdown()
        server.server_close()
        shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    main()
