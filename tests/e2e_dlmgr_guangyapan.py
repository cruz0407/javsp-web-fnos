#!/usr/bin/env python3
"""Isolated end-to-end test for the JavSP download manager pairing flow.

Starts a self-contained fake Guangyapan HTTP service (pairing requests,
admin-approval simulation, credential-protected job API, fake cloud download,
client revoke) and runs JavSP's Go test against it with the real tasks.db
scan reconciliation.

No real Guangyapan repository, network, NAS, cloud accounts or magnets are
used: everything runs on 127.0.0.1 with temporary directories.

Usage:
  python tests/e2e_dlmgr_guangyapan.py [--files 1|2]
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

CLIENT_ID = "javsp-e2e-client"
CLIENT_NAME = "JavSP"
CREDENTIAL_PREFIX = "E2E-CREDENTIAL"
MAGNET = "magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567&dn=E2E-Pack"


class FakeGuangyapan:
    """Thread-safe in-memory fake of the pairing + integration HTTP contract."""

    def __init__(self, root_dir, file_count):
        self.root_dir = root_dir.rstrip("/")
        self.file_count = file_count
        self.lock = threading.Lock()
        self.credential = f"{CREDENTIAL_PREFIX}-" + secrets.token_hex(8)
        self.credential_valid = False
        self.approved_dir = ""
        self.pair_requests = {}
        self.pair_order = []
        self.jobs = {}
        self.job_order = {}
        self.revoked_clients = []
        self.pair_seq = 0
        self.job_seq = 0

    # ---- helpers (call with lock held) ----
    def _job_view(self, record):
        now = time.time()
        if record["status"] == "cloud_pending" and now - record["created"] >= 0.15:
            record["status"] = "cloud_done"
        if record["status"] == "cloud_done" and now - record["created"] >= 0.30:
            record["status"] = "downloading"
            record["progress"] = {
                "completed_files": 0, "verified_files": 0,
                "total_files": len(record["file_names"]), "percent": 10,
            }
        if record["status"] == "downloading" and now - record["created"] >= 0.45:
            landing = record["landing_dir"]
            files = []
            try:
                os.makedirs(landing, exist_ok=True)
                for idx, name in enumerate(record["file_names"]):
                    size = 16 + idx
                    path = landing.rstrip("/") + "/" + name
                    with open(path, "wb") as handle:
                        handle.write(b"x" * size)
                    files.append({
                        "file_id": f"f{idx + 1}",
                        "file_name": name,
                        "size": size,
                        "path": path,
                        "state": "verified",
                        "verified_size": size,
                    })
                record["files"] = files
                record["status"] = "local_done"
                record["progress"] = {
                    "completed_files": len(files), "verified_files": len(files),
                    "total_files": len(files), "percent": 100,
                }
            except OSError as exc:  # pragma: no cover
                record["status"] = "failed"
                record["last_error"] = str(exc)
        return {
            "job_id": record["job_id"],
            "idempotency_key": record["idempotency_key"],
            "name": record["name"],
            "status": record["status"],
            "cloud_task_id": record["cloud_task_id"],
            "target_dir": record["target_dir"],
            "landing_dir": record["landing_dir"],
            "attempts": record["attempts"],
            "last_error": record["last_error"],
            "can_retry": record["status"] == "failed",
            "created_at": record["created"],
            "updated_at": record["updated"],
            "quarantine_dir": "",
            "progress": record["progress"],
            "files": record["files"],
        }

    # ---- HTTP ----
    def handle(self, handler):
        parsed = urllib.parse.urlparse(handler.path)
        path = parsed.path
        method = handler.command
        content_len = int(handler.headers.get("Content-Length") or 0)
        raw_body = handler.rfile.read(content_len) if content_len else b""
        try:
            body = json.loads(raw_body.decode("utf-8")) if raw_body else {}
        except ValueError:
            body = {}

        if method == "POST" and path == "/api/integration/pair/requests":
            self._start_pair(handler, body)
            return
        if method == "GET" and path.startswith("/api/integration/pair/requests/"):
            self._poll_pair(handler, path.rsplit("/", 1)[-1])
            return

        # Everything else requires the pairing-issued credential.
        if handler.headers.get("X-Integration-Token") != self.credential or not self.credential_valid:
            self._json(handler, 401, {"error": "未授权", "code": "unauthorized"})
            return

        if method == "GET" and path == "/api/integration/health":
            self._json(handler, 200, {"enabled": True, "version": "fake-e2e", "api": "guangyapan-download-integration/v1"})
            return
        if method == "POST" and path == "/api/integration/jobs":
            self._create_job(handler, body)
            return
        if method == "GET" and path.startswith("/api/integration/jobs/"):
            self._get_job(handler, path.rsplit("/", 1)[-1])
            return
        if method == "POST" and path.startswith("/api/integration/jobs/") and path.endswith("/retry"):
            self._retry_job(handler, path.split("/")[-2])
            return
        if method == "POST" and path.startswith("/api/integration/jobs/") and path.endswith("/cancel"):
            self._cancel_job(handler, path.split("/")[-2])
            return
        if method == "POST" and path == "/api/integration/clients/self/revoke":
            self._revoke(handler, CLIENT_ID)
            return
        if method == "DELETE" and path.startswith("/api/integration/clients/"):
            self._revoke(handler, path.rsplit("/", 1)[-1])
            return
        if method == "POST" and path.startswith("/api/integration/clients/") and path.endswith("/revoke"):
            self._revoke(handler, path.split("/")[-2])
            return
        self._json(handler, 404, {"error": "接口不存在", "code": "not_found"})

    def _start_pair(self, handler, body):
        client_name = str(body.get("client_name") or "")
        client_version = str(body.get("client_version") or "")
        proposed = str(body.get("proposed_dir") or "").rstrip("/")
        if client_name != CLIENT_NAME or not client_version or not proposed.startswith(("/", "C:/", "c:/")):
            self._json(handler, 400, {"error": "配对请求字段无效", "code": "bad_request"})
            return
        with self.lock:
            self.pair_seq += 1
            request_id = f"e2e-pair-{self.pair_seq}"
            poll_token = secrets.token_urlsafe(18)
            expires_at = int(time.time()) + 300
            self.pair_requests[request_id] = {
                "request_id": request_id, "poll_token": poll_token, "proposed_dir": proposed,
                "status": "pending", "consumed": False, "expires_at": expires_at,
            }
            self.pair_order.append(request_id)
        # Simulate the Guangyapan administrator approving shortly after the
        # request appears in the admin page.
        threading.Timer(0.25, self._approve_pair, args=(request_id,)).start()
        self._json(handler, 200, {"request_id": request_id, "poll_token": poll_token,
                                  "expires_at": expires_at, "status": "pending"})

    def _approve_pair(self, request_id):
        with self.lock:
            record = self.pair_requests.get(request_id)
            if not record or record["status"] != "pending":
                return
            record["status"] = "approved"
            self.approved_dir = record["proposed_dir"]
            self.credential_valid = True

    def _poll_pair(self, handler, request_id):
        with self.lock:
            record = self.pair_requests.get(request_id)
            if not record:
                self._json(handler, 404, {"error": "配对请求不存在", "code": "not_found"})
                return
            if handler.headers.get("X-Pair-Token") != record["poll_token"]:
                self._json(handler, 403, {"error": "无效的配对凭据", "code": "forbidden"})
                return
            if record["status"] == "pending":
                self._json(handler, 200, {"status": "pending", "expires_at": record["expires_at"]})
                return
            if record["status"] == "approved" and not record["consumed"]:
                record["consumed"] = True
                record["status"] = "consumed"
                payload = {
                    "status": "approved",
                    "request_id": request_id,
                    "client_id": CLIENT_ID,
                    "client_name": CLIENT_NAME,
                    "credential": self.credential,
                    "approved_dir": self.approved_dir,
                    "target_dir": self.approved_dir,
                }
                self._json(handler, 200, payload)
                return
            if record["status"] == "rejected":
                self._json(handler, 403, {"error": record.get("message") or "已拒绝", "code": "rejected"})
                return
            if record["status"] == "expired":
                self._json(handler, 410, {"error": record.get("message") or "已过期", "code": "expired"})
                return
            self._json(handler, 410, {"error": "配对请求已被使用", "code": "consumed"})

    def _create_job(self, handler, body):
        target_dir = str(body.get("target_dir") or "").rstrip("/")
        if not self.approved_dir or target_dir != self.approved_dir:
            self._json(handler, 403, {"error": "目标目录不在批准范围内", "code": "forbidden"})
            return
        key = str(body.get("idempotency_key") or "")
        with self.lock:
            for existing in self.job_order.values():
                if existing["idempotency_key"] == key:
                    self._json(handler, 200, {"job": self._job_view(existing), "deduplicated": True})
                    return
            self.job_seq += 1
            job_id = f"gy-e2e-{self.job_seq}"
            landing = target_dir + "/" + job_id
            record = {
                "job_id": job_id,
                "idempotency_key": key,
                "name": str(body.get("name") or "E2E"),
                "status": "cloud_pending",
                "cloud_task_id": f"cloud-{self.job_seq}",
                "target_dir": target_dir,
                "landing_dir": landing,
                "attempts": 0,
                "last_error": "",
                "created": time.time(),
                "updated": time.time(),
                "progress": {"completed_files": 0, "verified_files": 0,
                             "total_files": self.file_count, "percent": 0},
                "file_names": [f"E2E-{idx + 1:03d}.mp4" for idx in range(self.file_count)],
                "files": [],
                "order": {},
            }
            self.job_order[job_id] = record
            view = self._job_view(record)
        self._json(handler, 201, {"job": view, "deduplicated": False})

    def _get_job(self, handler, job_id):
        with self.lock:
            record = self.job_order.get(job_id)
            if not record:
                self._json(handler, 404, {"error": "作业不存在", "code": "not_found"})
                return
            view = self._job_view(record)
        self._json(handler, 200, {"job": view})

    def _retry_job(self, handler, job_id):
        with self.lock:
            record = self.job_order.get(job_id)
            if not record:
                self._json(handler, 404, {"error": "作业不存在", "code": "not_found"})
                return
            record["status"] = "downloading"
            record["last_error"] = ""
            record["attempts"] += 1
            record["created"] = time.time()
            view = self._job_view(record)
        self._json(handler, 200, {"job": view})

    def _cancel_job(self, handler, job_id):
        with self.lock:
            record = self.job_order.get(job_id)
            if not record:
                self._json(handler, 404, {"error": "作业不存在", "code": "not_found"})
                return
            record["status"] = "cancelled"
            view = self._job_view(record)
        self._json(handler, 200, {"job": view})

    def _revoke(self, handler, client_id):
        if handler.headers.get("X-Integration-Token") != self.credential or not self.credential_valid:
            self._json(handler, 401, {"error": "未授权", "code": "unauthorized"})
            return
        with self.lock:
            self.revoked_clients.append(client_id)
            if client_id == CLIENT_ID:
                self.credential_valid = False
        self._json(handler, 200, {"ok": True})

    @staticmethod
    def _json(handler, status, payload):
        data = json.dumps(payload).encode("utf-8")
        handler.send_response(status)
        handler.send_header("Content-Type", "application/json")
        handler.send_header("Content-Length", str(len(data)))
        handler.end_headers()
        handler.wfile.write(data)


def make_handler(fake):
    from http.server import BaseHTTPRequestHandler

    class RequestHandler(BaseHTTPRequestHandler):
        def do_GET(self):  # noqa: N802
            fake.handle(self)

        def do_POST(self):  # noqa: N802
            fake.handle(self)

        def do_DELETE(self):  # noqa: N802
            fake.handle(self)

        def log_message(self, *args, **kwargs):  # silence request logs; credentials never logged
            pass

    return RequestHandler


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
        with urllib.request.urlopen(request, timeout=10) as response:  # noqa: S310  # loopback only
            return response.status, json.loads(response.read().decode("utf-8"))
    except urllib.error.HTTPError as exc:
        return exc.code, json.loads(exc.read().decode("utf-8"))


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--guangyapan", default=None, help="ignored; kept for old invocations (fake service is used)")
    parser.add_argument("--files", type=int, default=1, choices=(1, 2))
    parser.add_argument("--javsp-repo", default=os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    args = parser.parse_args()

    tmp = tempfile.mkdtemp(prefix="e2e-dlmgr-")
    shared_root = os.path.join(tmp, "video").replace("\\", "/")
    os.makedirs(shared_root, exist_ok=True)
    scan_out = os.path.join(tmp, "scans.jsonl")
    fake = FakeGuangyapan(shared_root, args.files)
    server = ThreadingHTTPServer(("127.0.0.1", 0), make_handler(fake))  # type: ignore[arg-type]
    threading.Thread(target=server.serve_forever, daemon=True).start()
    base = f"http://127.0.0.1:{server.server_address[1]}"

    try:
        # negative: health without credential is rejected
        status, _ = http_json("GET", base + "/api/integration/health")
        assert status == 401, status
        status, _ = http_json("GET", base + "/api/integration/health", headers={"X-Integration-Token": "wrong"})
        assert status == 401, status

        go = find_go()
        env = dict(os.environ)
        env.update({
            "PATH": os.path.dirname(go) + os.pathsep + env.get("PATH", ""),
            "DLMGR_E2E_URL": base,
            "DLMGR_E2E_LOCAL_ROOT": shared_root,
            "DLMGR_E2E_SERVICE_ROOT": shared_root,
            "DLMGR_E2E_MAGNET": MAGNET,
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

        with fake.lock:
            assert len(fake.pair_requests) == 1, fake.pair_requests
            pair = next(iter(fake.pair_requests.values()))
            assert pair["proposed_dir"] == shared_root.rstrip("/"), pair
            assert pair["consumed"], pair
            assert fake.approved_dir == shared_root.rstrip("/") + "", fake.approved_dir
            assert len(fake.job_order) == 1, fake.job_order
            job = next(iter(fake.job_order.values()))
            assert job["status"] == "local_done", job
            assert job["target_dir"] == shared_root.rstrip("/"), job["target_dir"]
            assert job["landing_dir"] == job["target_dir"] + "/" + job["job_id"], job
            assert len(job["files"]) == args.files, job["files"]
            assert CLIENT_ID in fake.revoked_clients, fake.revoked_clients
            assert not fake.credential_valid, "credential should be revoked after disconnect"
        with open(scan_out, encoding="utf-8") as handle:
            scan_lines = [line for line in handle.read().splitlines() if line.strip()]
        assert len(scan_lines) == 1, scan_lines
        record = json.loads(scan_lines[0])
        assert len(record["files"]) == args.files, record
        assert record["preset"] == "default", record
        print(f"E2E OK: files={args.files} job={job['job_id']} scrapes=1 scanned={record['files']} pairing=approved+revoked")
    finally:
        server.shutdown()
        server.server_close()
        shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    main()
