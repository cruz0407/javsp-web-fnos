"""Item 211 isolated stability-audit tests: half-Go (origin/main) vs py-final.

Read-only audit harness. Each test seeds a real-library-shaped fixture (media
tree + NFO + trimmedia.db + data/*.json + tasks.db + fnos_sync_state.db) twice,
starts the Go binary built from the current checkout next to the Python server
from an isolated ``origin/py-final`` archive, and compares responses and final
side effects. Outbound network is blocked with a refused proxy so every probe
stays local.

Requirements:
  * a Python interpreter with this repository's requirements (FastAPI/uvicorn);
  * a Go toolchain on PATH (or JAVSP_GO_BINARY pointing at a built binary);
  * origin/py-final in the local git repository (or JAVSP_211_PY_FINAL).

Run:
  python -m pytest -q tests/test_211_halfgo_stability.py

Tests named ``test_red_*`` reproduce high-risk differences that are defects on
the current half-Go baseline; they are expected to fail until the listed fix
lands. The remaining tests pass and guard intentional differences / parity.
"""
from __future__ import annotations

import base64
import contextlib
import http.cookiejar
import io
import json
import os
import shutil
import socket
import sqlite3
import subprocess
import sys
import tarfile
import tempfile
import time
import unittest
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parent.parent
CACHE = Path(tempfile.gettempdir()) / "javsp-211-audit"
ITEM_COLUMNS = [
    "guid", "type", "path", "title", "original_title", "sort_title", "overview",
    "runtime", "release_date", "adult", "status", "fetch_status", "nfo_path",
    "content_ratings", "update_time", "posters", "backdrops", "poster_width",
    "poster_height", "poster_type", "poster_height_width_try", "backdrop_width",
    "backdrop_height", "backdrop_height_width_try",
]
NFO_TEMPLATE = """<?xml version="1.0" encoding="UTF-8"?>
<movie>
  <title>Audit Fixture</title>
  <originaltitle>AUDIT FIXTURE</originaltitle>
  <uniqueid type="num" default="true">{code}</uniqueid>
  <plot>Audit plot</plot>
  <runtime>120</runtime>
  <premiered>2026-01-02</premiered>
  <genre>Drama</genre>
  <actor><name>Actor</name></actor>
</movie>
"""
PNG_1X1 = base64.b64decode(
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")
JPEG_1X1 = base64.b64decode(
    "/9j/4AAQSkZJRgABAQAAAQABAAD/2wBDAP//////////////////////////////////////////////////////////////////////////////////////wgALCAABAAEBAREA/8QAFBABAAAAAAAAAAAAAAAAAAAAAP/aAAgBAQABPxA=")

PY_FINAL_CACHE: Path | None = None
GO_BINARY_CACHE: Path | None = None


# ---------------------------------------------------------------------------
# Environment discovery / process helpers
# ---------------------------------------------------------------------------

def _clean_env() -> dict:
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(("JAVSP_", "PYTHONPATH"))}
    env.update({
        "PYTHONUTF8": "1",
        "JAVSP_WEB_DOCKER": "0",
        "JAVSP_FNOS_RUN_ON_START": "0",
        "JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE": "0",
        # Isolation: any accidental outbound request fails fast (connection refused).
        "HTTP_PROXY": "http://127.0.0.1:9",
        "HTTPS_PROXY": "http://127.0.0.1:9",
        "ALL_PROXY": "http://127.0.0.1:9",
        "NO_PROXY": "127.0.0.1,localhost",
        "no_proxy": "127.0.0.1,localhost",
    })
    return env


def _py_final_root() -> Path:
    global PY_FINAL_CACHE
    if PY_FINAL_CACHE is not None and PY_FINAL_CACHE.exists():
        return PY_FINAL_CACHE
    override = os.environ.get("JAVSP_211_PY_FINAL")
    if override and (Path(override) / "javsp_web" / "server.py").exists():
        PY_FINAL_CACHE = Path(override)
        return PY_FINAL_CACHE
    target = CACHE / "py-final"
    if not (target / "javsp_web" / "server.py").exists():
        git = shutil.which("git")
        if not git:
            raise unittest.SkipTest("git not available to extract origin/py-final")
        result = subprocess.run([git, "-C", str(ROOT), "archive", "origin/py-final"],
                                capture_output=True)
        if result.returncode != 0:
            raise unittest.SkipTest("origin/py-final not available: "
                                    + result.stderr.decode("utf-8", "replace")[:200])
        target.mkdir(parents=True, exist_ok=True)
        with tarfile.open(fileobj=io.BytesIO(result.stdout)) as archive:
            try:
                archive.extractall(target, filter="data")
            except TypeError:  # older Python without extraction filter
                archive.extractall(target)
    PY_FINAL_CACHE = target
    return target


def _find_go() -> str | None:
    found = shutil.which("go")
    if found:
        return found
    names = ["go.exe", "go"] if os.name == "nt" else ["go"]
    candidates = []
    for base in (Path.home() / "go" / "pkg" / "mod" / "golang.org", Path.home() / "go-sdk",
                 Path.home() / "tools"):
        if not base.exists():
            continue
        for name in names:
            candidates.extend(sorted(base.glob(f"**/bin/{name}")))
    if candidates:
        go = candidates[-1]
        root = go.parent.parent
        os.environ.setdefault("GOROOT", str(root))
        os.environ.setdefault("GOTOOLCHAIN", "local")
        os.environ.setdefault("GOPROXY", "off")
        os.environ.setdefault("GOFLAGS", "-mod=mod")
        return str(go)
    return None


def _go_binary() -> Path:
    global GO_BINARY_CACHE
    if GO_BINARY_CACHE is not None and GO_BINARY_CACHE.exists():
        return GO_BINARY_CACHE
    override = os.environ.get("JAVSP_GO_BINARY")
    if override and Path(override).exists():
        GO_BINARY_CACHE = Path(override)
        return GO_BINARY_CACHE
    target = CACHE / ("javsp-go" + (".exe" if os.name == "nt" else ""))
    if target.exists():
        GO_BINARY_CACHE = target
        return target
    go = _find_go()
    if not go:
        raise unittest.SkipTest("Go toolchain not found (set JAVSP_GO_BINARY or add go to PATH)")
    target.parent.mkdir(parents=True, exist_ok=True)
    subprocess.run([go, "build", "-o", str(target), "."], cwd=str(ROOT / "go"),
                   env=os.environ.copy(), check=True, capture_output=True)
    GO_BINARY_CACHE = target
    return target


def _free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def _stop_process(proc: subprocess.Popen | None) -> None:
    if proc is None:
        return
    if proc.poll() is None:
        try:
            proc.terminate()
            proc.wait(timeout=5)
        except Exception:
            try:
                proc.kill()
            except Exception:
                pass
    if os.name == "nt":
        subprocess.run(["taskkill", "/F", "/T", "/PID", str(proc.pid)],
                       capture_output=True)


class Client:
    """Cookie-jar HTTP client that never uses a proxy (loopback only)."""

    def __init__(self, port: int):
        self.port = port
        self.jar = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(
            urllib.request.ProxyHandler({}),
            urllib.request.HTTPCookieProcessor(self.jar),
        )

    def request(self, method: str, path: str, body=None, timeout: float = 25.0):
        headers = {}
        data = None
        if body is not None:
            data = json.dumps(body, ensure_ascii=False).encode("utf-8")
            headers["Content-Type"] = "application/json"
        request = urllib.request.Request(
            f"http://127.0.0.1:{self.port}{path}", data=data, headers=headers, method=method)
        try:
            response = self.opener.open(request, timeout=timeout)
            return response.status, response.read(), dict(response.headers)
        except urllib.error.HTTPError as error:
            return error.code, error.read(), dict(error.headers)

    def json(self, method: str, path: str, body=None,
             timeout: float = 25.0) -> tuple[int, Any, dict]:
        status, raw, headers = self.request(method, path, body, timeout)
        try:
            payload: Any = json.loads(raw.decode("utf-8"))
        except ValueError:
            payload = raw.decode("utf-8", "replace")
        return status, payload, headers


# ---------------------------------------------------------------------------
# Fixture seeding (real-library shape)
# ---------------------------------------------------------------------------

def _write_media(root: Path, codes: list[tuple[str, str]]) -> dict:
    """Create media/<code>/<code>.mp4|.nfo|poster|fanart. code->(filename_code)."""
    media = root / "media"
    media.mkdir(parents=True, exist_ok=True)
    videos = {}
    for folder_name, code in codes:
        folder = media / folder_name
        folder.mkdir(parents=True, exist_ok=True)
        video = folder / f"{code}.mp4"
        video.write_bytes(b"fixture-video-" + code.encode("ascii"))
        (folder / f"{code}.nfo").write_text(NFO_TEMPLATE.format(code=code), encoding="utf-8")
        (folder / "poster.png").write_bytes(PNG_1X1)
        (folder / "fanart.jpg").write_bytes(JPEG_1X1)
        videos[code] = video
    return videos


def _create_trim_db(path: Path, rows: list[dict] | None = None) -> None:
    db = sqlite3.connect(path)
    db.executescript(f"""
        CREATE TABLE item ({", ".join(name + " TEXT" for name in ITEM_COLUMNS)});
        CREATE TABLE person (guid TEXT, lan TEXT, name TEXT, original_name TEXT,
            know_for_department TEXT, gender TEXT, profile_path TEXT, create_time TEXT, update_time TEXT);
        CREATE TABLE item_person (item_guid TEXT, person_guid TEXT, role TEXT, job TEXT,
            "order" TEXT, department TEXT);
        CREATE TABLE item_tag (item_guid TEXT, tag TEXT, type TEXT, PRIMARY KEY (item_guid, tag, type));
    """)
    for row in rows or []:
        columns = list(row)
        db.execute(f"INSERT INTO item ({', '.join(columns)}) VALUES ({', '.join('?' * len(columns))})",
                   [row[column] for column in columns])
    db.commit()
    db.close()


def _create_fnos_state(path: Path, *, baseline_at: float | None = None,
                       batches: list[tuple] | None = None) -> None:
    db = sqlite3.connect(path)
    db.executescript("""
        CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
        CREATE TABLE IF NOT EXISTS entries (key TEXT PRIMARY KEY, nfo_path TEXT NOT NULL,
            video_path TEXT NOT NULL DEFAULT '', item_guid TEXT NOT NULL DEFAULT '',
            signature TEXT NOT NULL, status TEXT NOT NULL, mode TEXT NOT NULL DEFAULT '',
            updated_at REAL NOT NULL, error TEXT NOT NULL DEFAULT '', artwork TEXT NOT NULL DEFAULT '');
        CREATE TABLE IF NOT EXISTS pending (key TEXT PRIMARY KEY, nfo_path TEXT NOT NULL,
            reason TEXT NOT NULL, added_at REAL NOT NULL, attempts INTEGER NOT NULL DEFAULT 0,
            last_error TEXT NOT NULL DEFAULT '');
        CREATE TABLE IF NOT EXISTS batches (id TEXT PRIMARY KEY, mode TEXT NOT NULL,
            scope TEXT NOT NULL, status TEXT NOT NULL, started_at REAL NOT NULL,
            finished_at REAL, total INTEGER NOT NULL DEFAULT 0, updated INTEGER NOT NULL DEFAULT 0,
            skipped INTEGER NOT NULL DEFAULT 0, failed INTEGER NOT NULL DEFAULT 0,
            resumed INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '');
    """)
    if baseline_at is not None:
        db.execute("INSERT OR REPLACE INTO meta VALUES ('baseline_at', ?)", (str(baseline_at),))
        db.execute("INSERT OR REPLACE INTO meta VALUES ('baseline_entries','0')")
    for batch in batches or []:
        db.execute("INSERT OR REPLACE INTO batches (id,mode,scope,status,started_at,total) "
                   "VALUES (?,?,?,?,?,?)", batch)
    db.commit()
    db.close()


TASK_SEED_SCRIPT = r"""
import json, os, sys
from pathlib import Path

data = Path(os.environ["JAVSP_WEB_DATA_DIR"])
spec_path = Path(sys.argv[1])
from javsp_web import storage, task_store

storage.ensure_seed_data()
for item in json.loads(spec_path.read_text(encoding="utf-8")):
    task_store.upsert(item)
"""


def _task_record(task_id: str, folder: Path, code: str) -> dict:
    video = str(folder / f"{code}.mp4")
    poster = str(folder / "poster.png")
    fanart = str(folder / "fanart.jpg")
    return {
        "id": task_id, "task_type": "scrape", "status": "succeeded",
        "created_at": "2026-01-02T03:04:05+08:00",
        "started_at": "2026-01-02T03:04:06+08:00",
        "finished_at": "2026-01-02T03:04:07+08:00",
        "updated_at": "2026-01-02T03:04:08+08:00",
        "preset_id": "default", "preset_name": "Default", "source": "manual",
        "input_directory": video, "input_files": [video], "file_name": Path(video).name,
        "size_bytes": Path(video).stat().st_size, "title": code, "error": "", "return_code": 0,
        "progress": {
            "stages": {"concurrent": {"percent": 100, "done": 1, "total": 1},
                       "summary": {"percent": 100, "done": 1, "total": 1},
                       "images": {"percent": 100, "done": 1, "total": 1}},
            "crawlers": {}, "crawler_details": {},
            "metadata": {"dvdid": code, "title": code, "duration": 120},
            "images": {"cover_done": 1, "cover_status": "done", "fanart_done": 1,
                       "fanart_total": 1, "fanart_status": "done", "failed": False, "errors": []},
            "subtitles": {},
            "output": {"save_dir": str(folder), "poster_file": poster, "fanart_file": fanart},
        },
        "image_output": {"save_dir": str(folder), "poster_file": poster, "fanart_file": fanart},
        "metadata_override": {"title": code, "dvdid": code},
        "log_tail": ["metadata: 100% " + code, "images: 100% done"],
        "fanart_count": 1,
        "file_organizer": {"organized_files": [video], "generated_files": []},
    }


def _seed_data_side(root: Path, py_final: Path, side: str, fnos_settings: dict,
                    *, extra_tasks: list[dict] | None = None,
                    trim_rows: list[dict] | None = None) -> None:
    """Create one side's isolated data + media copies and seed tasks/library."""
    side_root = root / side
    if side_root.exists():
        shutil.rmtree(side_root)
    (side_root / "data").mkdir(parents=True)
    (side_root / "img").mkdir(parents=True)
    videos = _write_media(side_root, [("FIX-001", "FIX-001"), ("FIX-002", "FIX-002")])
    _create_trim_db(side_root / "trimmedia.db", trim_rows)
    folder1 = videos["FIX-001"].parent
    folder2 = videos["FIX-002"].parent
    records = [
        _task_record("task-alpha", folder1, "FIX-001"),
        _task_record("task-beta", folder2, "FIX-002"),
    ]
    records.extend(extra_tasks or [])
    spec_file = side_root / "task-spec.json"
    spec_file.write_text(json.dumps(records, ensure_ascii=False), encoding="utf-8")
    env = _clean_env()
    env.update({
        "JAVSP_WEB_DATA_DIR": str(side_root / "data"),
        "JAVSP_VENDOR_DIR": str(ROOT / "vendor" / "JavSP"),
    })
    result = subprocess.run([sys.executable, "-c", TASK_SEED_SCRIPT, str(spec_file)],
                            cwd=str(py_final), env=env, capture_output=True, text=True,
                            timeout=120)
    if result.returncode != 0:
        raise RuntimeError(f"seed failed: {result.stdout}\n{result.stderr}")
    settings = dict(fnos_settings)
    settings["media_dirs"] = [str(side_root / "media")]
    settings["trim_db"] = str(side_root / "trimmedia.db")
    settings["trim_img_dir"] = str(side_root / "img")
    (side_root / "data" / "fnos_bridge.json").write_text(
        json.dumps(settings, ensure_ascii=False), encoding="utf-8")
    _create_fnos_state(side_root / "data" / "fnos_sync_state.db")


FNO_SETTINGS_BASE = {
    "enabled": False, "auto_sync_after_scrape": False, "plot_backfill_enabled": False,
    "path_map": {}, "cron": "5 2 * * *", "schedule_mode": "incremental",
    "overwrite": True, "backup_db": False, "download_actor_images": False,
    "sync_artwork": False, "sync_subtitles": False, "proxy": "",
    "http_timeout": 10, "max_img_bytes": 8388608, "media_exts": [".mp4", ".mkv"],
}


class Servers:
    """Starts the Go binary and the py-final Python server on two data clones."""

    def __init__(self, work: Path, *, go_args: tuple[str, ...] = ("-no-scheduler",),
                 go_env: dict | None = None, py_env: dict | None = None,
                 with_bridge: bool = False):
        self.work = work
        self.go_args = list(go_args)
        self.go_env = go_env or {}
        self.py_env = py_env or {}
        self.with_bridge = with_bridge
        self.procs: list[subprocess.Popen] = []
        self.go: Any = None
        self.py: Any = None
        self.bridge_port: int | None = None
        self.go_log = work / "go-server.log"
        self.py_log = work / "py-server.log"

    def __enter__(self):
        py_final = _py_final_root()
        go_binary = _go_binary()
        go_port = _free_port()
        py_port = _free_port()
        if self.with_bridge:
            self.bridge_port = _free_port()
            env = _clean_env()
            env.update({
                "JAVSP_WEB_DATA_DIR": str(self.work / "go" / "data"),
                "JAVSP_BROWSER_BRIDGE_PORT": str(self.bridge_port),
                "JAVSP_WEB_PORT": str(go_port),
                "JAVSP_VENDOR_DIR": str(ROOT / "vendor" / "JavSP"),
            })
            self.procs.append(subprocess.Popen(
                [sys.executable, str(ROOT / "scripts" / "go_browser_bridge.py")],
                cwd=str(ROOT), env=env, stdout=open(self.work / "bridge.log", "wb"),
                stderr=subprocess.STDOUT))
        env = _clean_env()
        env.update({
            "JAVSP_WEB_DATA_DIR": str(self.work / "go" / "data"),
            "JAVSP_WEB_PORT": str(go_port), "JAVSP_WEB_HOST": "127.0.0.1",
            "JAVSP_VENDOR_DIR": str(ROOT / "vendor" / "JavSP"),
            "JAVSP_FNOS_BRIDGE_ENABLED": "0",
        })
        env.update(self.go_env)
        if self.bridge_port:
            env["JAVSP_MANUAL_BROWSER_URL"] = f"http://127.0.0.1:{self.bridge_port}"
        self.procs.append(subprocess.Popen(
            [str(go_binary), "-data-dir", str(self.work / "go" / "data"),
             "-web-dir", str(ROOT / "javsp_web" / "web"),
             "-vendor-dir", str(ROOT / "vendor" / "JavSP"),
             "-novnc-dir", str(self.work / "novnc"), "-version", "1.1.43", *self.go_args],
            cwd=str(ROOT), env=env, stdout=open(self.go_log, "wb"), stderr=subprocess.STDOUT))
        py_env = _clean_env()
        py_env.update({
            "JAVSP_WEB_DATA_DIR": str(self.work / "py" / "data"),
            "JAVSP_WEB_PORT": str(py_port), "JAVSP_WEB_HOST": "127.0.0.1",
            "JAVSP_VENDOR_DIR": str(ROOT / "vendor" / "JavSP"),
            "JAVSP_FNOS_BRIDGE_ENABLED": "0",
        })
        py_env.update(self.py_env)
        self.procs.append(subprocess.Popen(
            [sys.executable, "-m", "uvicorn", "javsp_web.server:app",
             "--host", "127.0.0.1", "--port", str(py_port)],
            cwd=str(py_final), env=py_env, stdout=open(self.py_log, "wb"),
            stderr=subprocess.STDOUT))
        if self.bridge_port:
            self._wait_health(f"http://127.0.0.1:{self.bridge_port}/health")
        self.go = Client(go_port)
        self.py = Client(py_port)
        for label, client, port in (("go", self.go, go_port), ("py", self.py, py_port)):
            self._wait_ready(client, label, port)
        return self

    def _wait_health(self, url: str, timeout: float = 45.0) -> None:
        deadline = time.monotonic() + timeout
        while True:
            try:
                with urllib.request.urlopen(url, timeout=2) as response:
                    if response.status == 200:
                        return
            except Exception:
                pass
            if time.monotonic() > deadline:
                raise RuntimeError(f"unhealthy: {url}")
            time.sleep(0.1)

    def _wait_ready(self, client: Client, label: str, port: int) -> None:
        deadline = time.monotonic() + 45
        while True:
            try:
                status, _, _ = client.request("GET", "/health", timeout=2)
                if status == 200:
                    break
            except Exception:
                pass
            if time.monotonic() > deadline:
                raise RuntimeError(f"{label} server did not become healthy on {port}")
            time.sleep(0.15)
        status, _, _ = client.request("POST", "/api/auth/login",
                                      {"username": "admin", "password": "admin"})
        if status != 200:
            raise RuntimeError(f"{label} login failed: {status}")

    def __exit__(self, exc_type, exc, tb):
        for proc in reversed(self.procs):
            _stop_process(proc)
        return False


@contextlib.contextmanager
def fixture_pair(name: str, *, go_args: tuple[str, ...] = ("-no-scheduler",),
                 with_bridge: bool = False):
    root = CACHE / "work" / name
    if root.exists():
        shutil.rmtree(root, ignore_errors=True)
    root.mkdir(parents=True, exist_ok=True)
    yield root


def _seed_both(root: Path, fnos_settings: dict | None = None,
               *, extra_tasks: list[dict] | None = None,
               trim_rows: list[dict] | None = None) -> None:
    py_final = _py_final_root()
    settings = dict(FNO_SETTINGS_BASE)
    settings.update(fnos_settings or {})
    for side in ("go", "py"):
        _seed_data_side(root, py_final, side, settings, extra_tasks=extra_tasks,
                        trim_rows=trim_rows)


# ---------------------------------------------------------------------------
# Tests
# ---------------------------------------------------------------------------

class StabilityAuditTests(unittest.TestCase):
    maxDiff = None

    def _library_rows(self, side_data: Path) -> int:
        db = sqlite3.connect(side_data / "tasks.db")
        try:
            return db.execute("SELECT COUNT(*) FROM library_films").fetchone()[0]
        finally:
            db.close()

    def test_clear_batch_skipped_array_matches_py_final(self):
        """Control 206: clear-batch skipped is [{id,reason}], never a number."""
        with fixture_pair("clear-batch") as root:
            _seed_both(root)
            with Servers(root) as servers:
                # Inserted after startup so the Python restart recovery pass
                # (correctly) does not rewrite these statuses first; this test
                # isolates the clear-batch contract itself.
                rows = [
                    ("clear-me", "cancelled", "scrape", {}),
                    ("running-x", "running", "scrape", {}),
                    ("queued-x", "queued", "scrape", {}),
                    ("busy-x", "failed", "scrape", {"image_retry_running": True}),
                    ("media-x", "failed", "media", {}),
                ]
                for side in ("go", "py"):
                    db = sqlite3.connect(root / side / "data" / "tasks.db")
                    for task_id, status, task_type, extra in rows:
                        payload = {"id": task_id, "status": status, "task_type": task_type,
                                   "created_at": "2026-12-01T00:00:00+00:00",
                                   "updated_at": "2026-12-01T00:00:00+00:00", **extra}
                        summary = {"id": task_id, "status": status, "task_type": task_type,
                                   "created_at": "2026-12-01T00:00:00+00:00", **extra}
                        db.execute("INSERT OR REPLACE INTO tasks VALUES (?,?,?,?,?,?)",
                                   (task_id, "2026-12-01T00:00:00+00:00",
                                    json.dumps(payload, ensure_ascii=False),
                                    json.dumps(summary, ensure_ascii=False), status, None))
                    db.commit()
                    db.close()
                ids = ["clear-me", "missing", "running-x", "busy-x", "media-x", "queued-x"]
                go_status, go_payload, _ = servers.go.json(
                    "POST", "/api/tasks/clear-batch", {"ids": ids})
                py_status, py_payload, _ = servers.py.json(
                    "POST", "/api/tasks/clear-batch", {"ids": ids})
                self.assertEqual(go_status, 200)
                self.assertEqual(py_status, 200)
                self.assertEqual(go_payload, py_payload)
                self.assertEqual(go_payload["deleted"], 1)
                self.assertEqual(go_payload["deleted_ids"], ["clear-me"])
                self.assertIsInstance(go_payload["skipped"], list)
                self.assertTrue(go_payload["skipped"])
                for entry in go_payload["skipped"]:
                    self.assertEqual(set(entry), {"id", "reason"})
                    self.assertIsInstance(entry["reason"], str)
                for side in ("go", "py"):
                    db = sqlite3.connect(root / side / "data" / "tasks.db")
                    remaining = db.execute("SELECT id FROM tasks ORDER BY id").fetchall()
                    db.close()
                    self.assertNotIn(("clear-me",), remaining)

    def test_cancel_and_delete_queued_task_matches_py_final(self):
        """Cancel contract: queued/running cancel 200, repeat 400, delete cancelled 200."""
        with fixture_pair("task-cancel") as root:
            _seed_both(root)
            with Servers(root) as servers:
                for side in ("go", "py"):
                    db = sqlite3.connect(root / side / "data" / "tasks.db")
                    for task_id, status in (("cancel-q", "queued"), ("cancel-r", "running")):
                        payload = {"id": task_id, "status": status, "task_type": "scrape",
                                   "created_at": "2026-01-01T00:00:00+00:00",
                                   "input_files": [], "log_tail": ["before"], "progress": {}}
                        summary = {"id": task_id, "status": status, "task_type": "scrape",
                                   "created_at": "2026-01-01T00:00:00+00:00"}
                        db.execute("INSERT OR REPLACE INTO tasks VALUES (?,?,?,?,?,?)",
                                   (task_id, "2026-01-01T00:00:00+00:00",
                                    json.dumps(payload, ensure_ascii=False),
                                    json.dumps(summary, ensure_ascii=False), status, None))
                    db.commit()
                    db.close()
                for label, client in (("go", servers.go), ("py", servers.py)):
                    for task_id in ("cancel-q", "cancel-r", "missing"):
                        status, body, _ = client.json("POST", f"/api/tasks/{task_id}/cancel")
                        expected = 200 if task_id != "missing" else 400
                        self.assertEqual(status, expected, (label, task_id, body))
                    status, body, _ = client.json("POST", "/api/tasks/cancel-q/cancel")
                    self.assertEqual(status, 400)
                    status, body, _ = client.json("DELETE", "/api/tasks/cancel-q")
                    self.assertEqual((status, body), (200, {"ok": True}))
                for side in ("go", "py"):
                    db = sqlite3.connect(root / side / "data" / "tasks.db")
                    rows = db.execute(
                        "SELECT id,status FROM tasks WHERE id LIKE 'cancel-%' ORDER BY id").fetchall()
                    db.close()
                    self.assertEqual(rows, [("cancel-r", "cancelled")])

    def test_empty_mount_keeps_library_go_enhancement_not_rolled_back(self):
        """Control P14: empty media root must not wipe durable library in Go.

        py-final (the old Python line) deletes every library_films row; the Go
        fix is an intentional enhancement and must not regress to old behavior.
        """
        with fixture_pair("empty-mount") as root:
            _seed_both(root)
            for side in ("go", "py"):
                media = root / side / "media"
                media.rename(root / side / "media.real")
                media.mkdir()
            with Servers(root) as servers:
                go_status, go_payload, _ = servers.go.json("GET", "/api/tasks?view=overview")
                py_status, py_payload, _ = servers.py.json("GET", "/api/tasks?view=overview")
                self.assertEqual(go_status, 200)
                self.assertEqual(py_status, 200)
                self.assertTrue(go_payload["items"], "Go lost the library on an empty mount")
                self.assertEqual(len(go_payload["items"]), 2)
                self.assertEqual(self._library_rows(root / "go" / "data"), 2)
                # Documented py-final baseline behavior (the bug P14 fixed).
                self.assertEqual(py_payload["items"], [])
                self.assertEqual(self._library_rows(root / "py" / "data"), 0)
                # Mount restored: Go serves the same durable films again.
                for side in ("go", "py"):
                    media = root / side / "media"
                    shutil.rmtree(media)
                    (root / side / "media.real").rename(media)
                go_status, go_payload, _ = servers.go.json("GET", "/api/tasks?view=overview")
                self.assertEqual(go_status, 200)
                self.assertEqual(len(go_payload["items"]), 2)
                self.assertEqual(self._library_rows(root / "go" / "data"), 2)

    def test_red_restart_recovers_interrupted_tasks_go(self):
        """Defect: Go startup never calls Manager.RecoverInterruptedTasks.

        Expected RED on half-Go 6d84604d; fixed when wire.New (or manager start)
        runs recovery like Python server.py:132 recover_interrupted_tasks().
        """
        with fixture_pair("task-recovery") as root:
            _seed_both(root)
            for side in ("go", "py"):
                db = sqlite3.connect(root / side / "data" / "tasks.db")
                for task_id, status in (("resume-running", "running"),
                                        ("resume-queued", "queued")):
                    payload = {"id": task_id, "status": status, "task_type": "gap",
                               "created_at": "2026-01-01T00:00:00+00:00",
                               "started_at": "2026-01-01T00:00:01+00:00" if status == "running" else None,
                               "input_directory": str(root / "nonexistent-dir"),
                               "input_files": [], "log_tail": ["before crash"], "progress": {},
                               "gap_plan": {"phase": "queued"}}
                    summary = {"id": task_id, "status": status, "task_type": "gap",
                               "created_at": "2026-01-01T00:00:00+00:00"}
                    db.execute("INSERT OR REPLACE INTO tasks VALUES (?,?,?,?,?,?)",
                               (task_id, "2026-01-01T00:00:00+00:00",
                                json.dumps(payload, ensure_ascii=False),
                                json.dumps(summary, ensure_ascii=False), status, None))
                db.commit()
                db.close()
            with Servers(root, go_env={"JAVSP_WEB_TASK_WORKERS": "1"},
                         py_env={"JAVSP_WEB_TASK_WORKERS": "1"}) as servers:
                time.sleep(0.6)

                def records(side: str) -> dict:
                    db = sqlite3.connect(root / side / "data" / "tasks.db")
                    out = {}
                    for task_id, _status, payload in db.execute(
                            "SELECT id,status,payload FROM tasks WHERE id LIKE 'resume-%'"):
                        out[task_id] = (_status, json.loads(payload))
                    db.close()
                    return out

                py_records = records("py")
                self.assertEqual(py_records["resume-running"][1].get("recovery_count"), 1)
                self.assertIsNotNone(py_records["resume-running"][1].get("recovered_at"))
                go_records = records("go")
                for task_id in ("resume-running", "resume-queued"):
                    status, payload = go_records[task_id]
                    self.assertEqual(payload.get("recovery_count"), 1,
                                     f"Go did not recover {task_id}: status={status} payload={payload}")
                    self.assertIsNotNone(payload.get("recovered_at"))
                    self.assertNotEqual(status, "running")

    def test_red_fnos_bridge_recovers_interrupted_batch_and_keeps_history(self):
        """Defect: Go fnos bridge lacks startup recovery and durable history.

        Python BridgeManager.start() recovers an interrupted batch (resume_pending
        true) and appends data/fnos_sync_history.json; Go returns resume_pending
        false, leaves the batch running, and /history is always [].
        Expected RED on half-Go 6d84604d.
        """
        with fixture_pair("fnos-recovery") as root:
            settings = dict(FNO_SETTINGS_BASE)
            settings.update({"enabled": True, "cron": "5 2 * * *"})
            _seed_both(root, settings)
            for side in ("go", "py"):
                _create_fnos_state(root / side / "data" / "fnos_sync_state.db",
                                   baseline_at=time.time(),
                                   batches=[("b-crash", "manual", "incremental", "running",
                                             time.time() - 100, 2)])
            with Servers(root, go_args=(),
                         go_env={"JAVSP_FNOS_BRIDGE_ENABLED": "1"},
                         py_env={"JAVSP_FNOS_BRIDGE_ENABLED": "1"}) as servers:
                results = {}
                for label, client in (("go", servers.go), ("py", servers.py)):
                    status, payload, _ = client.json("GET", "/api/fnos-bridge/status")
                    self.assertEqual(status, 200)
                    db = sqlite3.connect(root / label / "data" / "fnos_sync_state.db")
                    batch = db.execute(
                        "SELECT status FROM batches WHERE id='b-crash'").fetchone()
                    db.close()
                    results[label] = (payload.get("resume_pending"),
                                      batch[0] if batch else None)
                    status, run_payload, _ = client.json(
                        "POST", "/api/fnos-bridge/run",
                        {"dry_run": True, "mode": "incremental"})
                    self.assertEqual(status, 200, run_payload)
                    deadline = time.monotonic() + 20
                    last_run = None
                    while time.monotonic() < deadline:
                        _, status_payload, _ = client.json("GET", "/api/fnos-bridge/status")
                        last_run = status_payload.get("last_run")
                        if not status_payload.get("syncing") and last_run:
                            break
                        time.sleep(0.1)
                    self.assertIsNotNone(last_run)
                    _, history_payload, _ = client.json("GET", "/api/fnos-bridge/history")
                    self.assertGreaterEqual(len(history_payload.get("runs", [])), 1,
                                            f"{label} history empty after a real dry run")
                # py-final baseline: recovered + resume pending.
                self.assertEqual(results["py"], (True, "interrupted"))
                # Go must also recover the interrupted batch.
                self.assertEqual(results["go"], (True, "interrupted"))

    def test_fn_incr_discover_matches_py_final(self):
        """Control 203/208: unregistered NFO is discovered and its raw Video row corrected."""
        with fixture_pair("fnos-discover") as root:
            py_final = _py_final_root()
            settings = dict(FNO_SETTINGS_BASE)
            settings.update({"enabled": True, "sync_artwork": False})
            for side in ("go", "py"):
                side_root = root / side
                (side_root / "data").mkdir(parents=True, exist_ok=True)
                (side_root / "img").mkdir(parents=True, exist_ok=True)
                _write_media(side_root, [("FPRE-131", "FPRE-131")])
                media = side_root / "media"
                row = {
                    "guid": "guid-FPRE-131", "type": "Video",
                    "path": "/host/FPRE-131/FPRE-131.mp4",
                    "title": "audit raw video", "status": "", "fetch_status": "3",
                    "overview": "", "nfo_path": "",
                }
                _create_trim_db(side_root / "trimmedia.db", [row])
                spec = side_root / "task-spec.json"
                spec.write_text("[]", encoding="utf-8")
                env = _clean_env()
                env.update({"JAVSP_WEB_DATA_DIR": str(side_root / "data"),
                            "JAVSP_VENDOR_DIR": str(ROOT / "vendor" / "JavSP")})
                subprocess.run([sys.executable, "-c", TASK_SEED_SCRIPT, str(spec)],
                               cwd=str(py_final), env=env, capture_output=True, check=True)
                side_settings = dict(settings)
                side_settings.update({
                    "media_dirs": [str(media)],
                    "path_map": {str(media): "/host"},
                    "trim_db": str(side_root / "trimmedia.db"),
                    "trim_img_dir": str(side_root / "img"),
                })
                (side_root / "data" / "fnos_bridge.json").write_text(
                    json.dumps(side_settings, ensure_ascii=False), encoding="utf-8")
                _create_fnos_state(side_root / "data" / "fnos_sync_state.db",
                                   baseline_at=time.time())
            with Servers(root, go_env={"JAVSP_FNOS_BRIDGE_ENABLED": "1"},
                         py_env={"JAVSP_FNOS_BRIDGE_ENABLED": "1"}) as servers:
                observed = {}
                for label, client in (("go", servers.go), ("py", servers.py)):
                    status, run_body, _ = client.json(
                        "POST", "/api/fnos-bridge/run", {"mode": "incremental"})
                    self.assertEqual(status, 200, run_body)
                    last_run = None
                    deadline = time.monotonic() + 25
                    while time.monotonic() < deadline:
                        _, status_payload, _ = client.json("GET", "/api/fnos-bridge/status")
                        last_run = status_payload.get("last_run")
                        if not status_payload.get("syncing") and last_run:
                            break
                        time.sleep(0.1)
                    self.assertIsNotNone(last_run)
                    run = last_run or {}
                    db = sqlite3.connect(root / label / "trimmedia.db")
                    db.row_factory = sqlite3.Row
                    item = dict(db.execute(
                        "SELECT * FROM item WHERE guid='guid-FPRE-131'").fetchone())
                    db.close()
                    sd = sqlite3.connect(root / label / "data" / "fnos_sync_state.db")
                    entries = [list(r) for r in sd.execute(
                        "SELECT nfo_path,video_path,item_guid,status FROM entries")]
                    sd.close()
                    replace = str(root / label)
                    observed[label] = {
                        "summary": {key: run.get(key) for key in
                                    ("scope", "found", "updated", "skipped", "failed", "discovered")},
                        "row": {key: (str(item[key]).replace(replace, "<ROOT>")
                                      if item[key] is not None else None)
                                for key in ("type", "status", "fetch_status", "title",
                                            "overview", "nfo_path")},
                        "entries": [str(value).replace(replace, "<ROOT>") for row in entries
                                    for value in row],
                    }
                self.assertEqual(observed["go"], observed["py"])
                self.assertEqual(observed["go"]["summary"]["discovered"], 1)
                self.assertEqual(observed["go"]["summary"]["updated"], 1)
                self.assertEqual(observed["go"]["row"]["type"], "Movie")
                self.assertEqual(observed["go"]["row"]["status"], "Released")
                self.assertEqual(observed["go"]["row"]["fetch_status"], "1")
                self.assertEqual(observed["go"]["row"]["nfo_path"],
                                 "<ROOT>\\media\\FPRE-131\\FPRE-131.nfo")
                self.assertEqual(observed["go"]["entries"][3], "succeeded")

    def test_route_surfaces_and_browser_bridge_characterization(self):
        """Positive parity (G1/manual-browser/preview) + documented gaps (G12/G7)."""
        with fixture_pair("routes") as root:
            _seed_both(root)
            with Servers(root, with_bridge=True) as servers:
                # G1 fix: channel-health full known-source snapshot is byte-identical.
                go_health = servers.go.request("GET", "/api/channel-health?include_inactive=true")
                py_health = servers.py.request("GET", "/api/channel-health?include_inactive=true")
                self.assertEqual(go_health[0], 200)
                self.assertEqual(py_health[0], 200)

                def normalize_health(raw: bytes) -> str:
                    payload = json.loads(raw.decode("utf-8"))
                    if isinstance(payload, dict):
                        payload.pop("generated_at", None)
                    return json.dumps(payload, ensure_ascii=False, sort_keys=True)

                self.assertEqual(normalize_health(go_health[1]), normalize_health(py_health[1]))
                # Real bridge: Go proxies the Python browser session owner.
                go_sessions = servers.go.request("GET", "/api/manual-browser")
                py_sessions = servers.py.request("GET", "/api/manual-browser")
                self.assertEqual(go_sessions[0], 200)
                self.assertEqual(py_sessions[0], 200)
                self.assertEqual(go_sessions[1], py_sessions[1])
                for method, suffix in (("DELETE", ""), ("POST", "/extend"), ("POST", "/refresh")):
                    path = f"/api/manual-browser/missing-session{suffix}"
                    go_resp = servers.go.request(method, path)
                    py_resp = servers.py.request(method, path)
                    self.assertEqual(go_resp[0], py_resp[0], path)
                    self.assertEqual(go_resp[1], py_resp[1], path)
                # Preview status/missing parity.
                go_prev = servers.go.request("GET", "/api/tasks/task-alpha/preview/status")
                py_prev = servers.py.request("GET", "/api/tasks/task-alpha/preview/status")
                self.assertEqual(go_prev[1], py_prev[1])
                go_img = servers.go.request("GET", "/api/tasks/task-alpha/preview")
                py_img = servers.py.request("GET", "/api/tasks/task-alpha/preview")
                self.assertEqual((go_img[0], go_img[1]), (py_img[0], py_img[1]))
                # G12 intentional retirement: Go 410 + header vs py-final live 200.
                go_sakura = servers.go.request("GET", "/api/sakura/plugins")
                py_sakura = servers.py.request("GET", "/api/sakura/plugins")
                self.assertEqual(go_sakura[0], 410)
                go_headers = {key.lower(): value for key, value in go_sakura[2].items()}
                self.assertEqual(go_headers.get("x-javsp-retired"), "sakura")
                self.assertEqual(py_sakura[0], 200)
                # G7 known gap: Go seam fails fast instead of trying the crawler bridge.
                go_copy = servers.go.json("POST", "/api/tasks/task-alpha/copy/fetch", {})
                py_copy = servers.py.json("POST", "/api/tasks/task-alpha/copy/fetch", {})
                self.assertEqual(go_copy[0], 502)
                self.assertEqual(py_copy[0], 502)
                self.assertIn("未配置文案抓取服务", go_copy[1]["detail"])
                self.assertNotEqual(go_copy[1]["detail"], py_copy[1]["detail"])

    def test_har_redacted_stats_when_requested(self):
        """Optional: redacted HAR summary (only when JAVSP_211_HAR is set)."""
        har_path = os.environ.get("JAVSP_211_HAR")
        if not har_path or not Path(har_path).is_file():
            self.skipTest("JAVSP_211_HAR not set")
        payload = json.loads(Path(har_path).read_text(encoding="utf-8"))
        entries = payload["log"]["entries"]
        self.assertEqual(len(entries), 426)
        statuses = {}
        for entry in entries:
            statuses[entry["response"]["status"]] = statuses.get(entry["response"]["status"], 0) + 1
        self.assertEqual(statuses.get(304), 75)
        self.assertEqual(statuses.get(0), 5)
        self.assertNotIn("http://", json.dumps(statuses))


if __name__ == "__main__":
    unittest.main()
