#!/usr/bin/env python3
"""Item 189 stage B·B5 shadow parity harness.

Runs the Go binary and the Python server side by side on two isolated clones of
one deterministic fixture data directory (the media tree is shared read-only so
image ETags, which hash the resolved path plus mtime/size, are comparable) and
walks the key read paths plus a small write-path sample.

Assertion tiers (plan §10):

* ``byte``    ETag / JSON payload / original image bytes / trimmedia read
              payload / data JSON and SQLite side effects. Byte-identical.
* ``visual``  Derived JPEG artwork (Pillow LANCZOS vs Go CatmullRom). Status,
              ETag, dimensions and cache markers must match; pixels are allowed
              to differ within a small mean-absolute-error threshold.
* ``feature`` Image-search v2: readiness/counts, query result identity and
              score tolerance (Go computes ``pixel-hash-v2`` while the current
              Python server still computes ``pixel-hash-v1``; v2 is the
              documented model upgrade), index logical contents and thumbnails.

The harness prints a concise table and writes a full JSON diff report with
``--report``. It exits 1 when any gating check fails (all tiers unless noted).
Auxiliary read paths (known shape gaps etc.) are reported but marked
``gating: false`` so the core gate stays actionable while still being honest
about every comparison performed.

Usage (from the repository root)::

    python scripts/shadow_compare.py --report /tmp/shadow-report.json
    python scripts/shadow_compare.py --go-binary go/javsp-go-linux-amd64 \\
        --work-dir /tmp/b5-shadow --keep

The Go binary is built automatically from ``go/`` when ``--go-binary`` is
omitted. ``CGO_ENABLED=1`` plus ``libwebp-dev`` is only required for WebP
encoding tests; this harness compares artwork derivatives and image-search
behaviour and runs with a CGO_ENABLED=0 binary too.

Prerequisite: run with a Python interpreter that has this repository's
requirements installed (Pillow, FastAPI, uvicorn, ...). Use ``--python`` when
the interpreter running the harness differs from the server interpreter.
"""
from __future__ import annotations

import argparse
import base64
import hashlib
import http.cookiejar
import io
import json
import os
import platform
import re
import shutil
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
TIERS = ("byte", "visual", "feature")
VISUAL_MAE_THRESHOLD = 3.0
FEATURE_SCORE_TOLERANCE = 0.05
ISO_NOW_WINDOW_SECONDS = 6 * 3600


# ---------------------------------------------------------------------------
# Fixture seeding (runs in a subprocess with javsp_web importable)
# ---------------------------------------------------------------------------

SEED_SOURCE = r'''
import hashlib
import io
import json
import os
import sqlite3
import sys
from pathlib import Path

from PIL import Image, ImageDraw

root = Path(sys.argv[1])
repo = Path(sys.argv[2])
data = root / "data"
media = root / "media"
if root.exists():
    import shutil
    shutil.rmtree(root)
data.mkdir(parents=True)
media.mkdir(parents=True)


def write_bytes(path, payload):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(payload)


def write_json(path, value, *, indent=2):
    write_bytes(path, json.dumps(value, ensure_ascii=False, indent=indent).encode("utf-8"))


def picture(path, size, variant, fmt):
    width, height = size
    image = Image.new("RGB", size, "#15234c" if variant == 0 else "#f4c834")
    draw = ImageDraw.Draw(image)
    if variant == 0:
        draw.ellipse((13, 21, min(width - 1, 153), min(height - 1, 177)), fill="#ea9c34")
        draw.polygon([(32, min(height - 1, 345)), (min(width - 1, 180), 90),
                      (min(width - 1, 246), min(height - 1, 280))], fill="#209d69")
    else:
        draw.rectangle((min(width - 1, 125), min(height - 1, 170),
                        min(width - 1, 244), min(height - 1, 354)), fill="#6c144c")
        draw.line((5, 20, min(width - 1, 208), 112), fill="#ed2424", width=13)
    path.parent.mkdir(parents=True, exist_ok=True)
    image.save(path, format=fmt)


film1 = media / "FIX-001"
film2 = media / "FIX-002"
for film in (film1, film2):
    film.mkdir(parents=True)
    (film / f"{film.name}.mp4").write_bytes(f"video-fixture-{film.name}".encode())
picture(film1 / "poster.png", (600, 900), 0, "PNG")
picture(film1 / "fanart.jpg", (1280, 720), 0, "JPEG")
picture(film1 / "extrafanart" / "1.jpg", (640, 360), 1, "JPEG")
picture(film1 / "extrafanart" / "2.jpg", (640, 360), 0, "JPEG")
picture(film2 / "poster.jpg", (800, 538), 1, "JPEG")
picture(film2 / "fanart.jpg", (1280, 720), 1, "JPEG")
(film1 / "FIX-001.nfo").write_text(
    "<movie><title>午夜信号</title><num>FIX-001</num></movie>\n", encoding="utf-8")

# Shared trimmedia SQLite fixture (read-only parity checks).
trim = root / "trimmedia.db"
conn = sqlite3.connect(trim)
conn.executescript("""
CREATE TABLE item (guid TEXT PRIMARY KEY, title TEXT, overview TEXT, path TEXT,
                   runtime INTEGER, adult INTEGER, update_time INTEGER);
CREATE TABLE person (guid TEXT, name TEXT, original_name TEXT);
CREATE TABLE item_person (item_guid TEXT, person_guid TEXT);
CREATE TABLE item_tag (item_guid TEXT, tag TEXT);
INSERT INTO item VALUES ('a','Alpha',NULL,'/nas/FIX-001.mp4',145,0,1),
                        ('b','Beta','','/nas/FIX-002.mp4',120,1,1);
INSERT INTO person VALUES ('p','Actor',NULL),('q','Actress','原名');
INSERT INTO item_person VALUES ('a','p'),('b','q');
INSERT INTO item_tag VALUES ('a','Drama');
""")
conn.commit()
conn.close()

os.environ["JAVSP_WEB_DATA_DIR"] = str(data)
os.environ["JAVSP_VENDOR_DIR"] = str(repo / "vendor" / "JavSP")
os.environ["JAVSP_FNOS_BRIDGE_ENABLED"] = "0"
os.environ["JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE"] = "0"
os.environ["JAVSP_FNOS_RUN_ON_START"] = "0"
sys.path.insert(0, str(repo))

from javsp_web import media_index, storage, task_store  # noqa: E402

storage.ensure_seed_data()

# Normalize the seeded YAML/JSON to LF so Windows/CI checkouts do not add CRLF
# rotation noise to byte comparisons. Both servers read the same fixture files.
config_text = (data / "config.yml").read_text(encoding="utf-8").replace("\r\n", "\n")
write_bytes(data / "config.yml", config_text.encode("utf-8"))
import yaml  # noqa: E402
presets = json.loads((data / "presets.json").read_text(encoding="utf-8"))
for preset in presets:
    if preset.get("id") == "default":
        preset["content"] = config_text
        preset["form"] = yaml.safe_load(config_text) or {}
write_json(data / "presets.json", presets)

# Deterministic profile identity so GET /api/profile does not lazily generate
# per-instance random values (both implementations persist on first read).
users = json.loads((data / "users.json").read_text(encoding="utf-8"))
for user in users:
    if user.get("username") == "admin":
        user.update(
            display_name="演练用户",
            avatar_id="",
            comment_token="fixture-comment-token-0000000000000000000000000000000000000",
            identity_ready=False,
            comment_username="",
        )
write_json(data / "users.json", users)

settings = {
    "enabled": False,
    "auto_sync_after_scrape": False,
    "plot_backfill_enabled": False,
    "media_dirs": [str(media)],
    "path_map": {},
    "trim_db": str(trim),
    "trim_img_dir": str(root / "img"),
    "cron": "5 2 * * *",
    "schedule_mode": "incremental",
    "overwrite": True,
    "backup_db": True,
    "download_actor_images": False,
    "sync_artwork": False,
    "sync_subtitles": False,
    "proxy": "",
    "http_timeout": 25,
    "max_img_bytes": 8388608,
    "media_exts": [".mp4", ".mkv"],
}
write_json(data / "fnos_bridge.json", settings)
write_bytes(data / "path-mappings.json", b'{"mappings":[]}')


def task_record(task_id, film, code, title, poster, fanart, stills, duration, genre):
    folder = str(film)
    video = str(film / (code + ".mp4"))
    metadata_event = {
        "stage": "metadata", "dvdid": code, "title": title, "duration": duration,
        "genre": genre, "actress": ["演员甲"], "producer": "片商甲",
        "publish_date": "2026-01-01",
    }
    output_event = {
        "stage": "output", "save_dir": folder, "poster_file": str(poster),
        "fanart_file": str(fanart),
    }
    progress = {
        "stages": {
            "concurrent": {"percent": 100, "done": 1, "total": 1},
            "summary": {"percent": 100, "done": 1, "total": 1},
            "images": {"percent": 100, "done": 1, "total": 1},
        },
        "crawlers": {},
        "crawler_details": {},
        "metadata": {"dvdid": code, "title": title, "duration": duration, "genre": genre,
                     "actress": ["演员甲"], "producer": "片商甲", "publish_date": "2026-01-01"},
        "images": {"cover_done": 1, "cover_status": "done", "fanart_done": len(stills),
                   "fanart_total": len(stills), "fanart_status": "done",
                   "fanart_failures": [], "failed": False, "errors": []},
        "subtitles": {},
        "output": {"save_dir": folder, "poster_file": str(poster), "fanart_file": str(fanart)},
    }
    return {
        "id": task_id, "task_type": "scrape", "status": "succeeded",
        "created_at": "2026-01-02T03:04:05+08:00",
        "started_at": "2026-01-02T03:04:06+08:00",
        "finished_at": "2026-01-02T03:04:07+08:00",
        "updated_at": "2026-01-02T03:04:08+08:00",
        "preset_id": "default", "preset_name": "默认配置", "source": "manual",
        "input_directory": video, "input_files": [video],
        "file_name": Path(video).name, "size_bytes": Path(video).stat().st_size,
        "title": title, "error": "", "return_code": 0,
        "progress": progress,
        "image_output": {"save_dir": folder, "poster_file": str(poster), "fanart_file": str(fanart)},
        "metadata_override": {"title": title, "dvdid": code},
        "log_tail": [
            "JAVSP_PROGRESS " + json.dumps(metadata_event, ensure_ascii=False),
            "JAVSP_PROGRESS " + json.dumps(output_event, ensure_ascii=False),
            f"metadata: 100% {title}",
            "images: 100% done",
        ],
        "fanart_count": len(stills),
        "file_organizer": {"organized_files": [video], "generated_files": []},
    }


stills1 = [str(film1 / "extrafanart" / "1.jpg"), str(film1 / "extrafanart" / "2.jpg")]
task_store.upsert(task_record("task-alpha", film1, "FIX-001", "午夜信号",
                              film1 / "poster.png", film1 / "fanart.jpg", stills1, 145, ["Drama"]))
task_store.upsert(task_record("task-beta", film2, "FIX-002", "黄色房间",
                              film2 / "poster.jpg", film2 / "fanart.jpg", [], 320, []))

# media_index evidence: real video fingerprint so the image index keeps film 1.
with media_index.connection() as db:
    db.execute("CREATE TABLE IF NOT EXISTS media (path TEXT PRIMARY KEY,size INTEGER,identity TEXT,payload TEXT)")
    db.execute("CREATE TABLE IF NOT EXISTS scan_cache (scope TEXT PRIMARY KEY, signature TEXT, decision TEXT)")
    db.execute("CREATE TABLE IF NOT EXISTS files (path TEXT PRIMARY KEY, size INTEGER, mtime_ns INTEGER, ctime_ns INTEGER, ok INTEGER, checked_at INTEGER)")
    video1 = film1 / "FIX-001.mp4"
    payload = {"path": str(video1), "size": video1.stat().st_size,
               "fingerprint": media_index.fingerprint(video1)}
    db.execute("INSERT OR REPLACE INTO media VALUES (?,?,?,?)",
               (media_index.key(video1), video1.stat().st_size, "FIX-001",
                json.dumps(payload, ensure_ascii=False, separators=(",", ":"))))
    db.execute("INSERT OR REPLACE INTO files VALUES (?,?,?,?,?,?)",
               (str(film1 / "poster.png"), 1, 2, 3, 1, 1700000000))

from javsp_web.fnos_bridge import state as sync_state  # noqa: E402
with sync_state.connection() as db:
    db.execute("INSERT OR REPLACE INTO meta VALUES ('baseline','1')")
    db.execute(
        "INSERT OR REPLACE INTO entries(key,nfo_path,video_path,item_guid,signature,status,mode,updated_at,error,artwork) "
        "VALUES (?,?,?,?,?,?,?,?,?,?)",
        (sync_state.key(film1 / "FIX-001.nfo"), str(film1 / "FIX-001.nfo"),
         str(film1 / "FIX-001.mp4"), "a", "sig1", "success", "full", 1700000000.0, "", ""),
    )
print(json.dumps({"fixture": str(root), "media": str(media), "trim_db": str(trim)}))
'''


# ---------------------------------------------------------------------------
# Generic helpers
# ---------------------------------------------------------------------------


def sha256_hex(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def dump_json(value) -> str:
    return json.dumps(value, ensure_ascii=False, indent=2)


def iso_now() -> str:
    return time.strftime("%Y-%m-%dT%H:%M:%S%z")


def header(headers: dict, name: str) -> str | None:
    return headers.get(name.lower())


def base_content_type(value: str | None) -> str:
    return (value or "").split(";", 1)[0].strip().lower()


ISO_RE = re.compile(
    r"^\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?$"
)


def _within_now_window(value: str) -> bool:
    import datetime
    try:
        cleaned = value.replace("Z", "+00:00")
        parsed = datetime.datetime.fromisoformat(cleaned)
        if parsed.tzinfo is None:
            parsed = parsed.replace(tzinfo=datetime.timezone.utc)
        return abs(parsed.timestamp() - time.time()) <= ISO_NOW_WINDOW_SECONDS
    except (ValueError, OverflowError):
        return False


def normalize_value(value, now: float):
    if isinstance(value, dict):
        return {key: normalize_value(item, now) for key, item in value.items()}
    if isinstance(value, list):
        return [normalize_value(item, now) for item in value]
    if isinstance(value, bytes):
        return {"__bytes__": base64.b64encode(value).decode("ascii")}
    if isinstance(value, str) and ISO_RE.match(value) and _within_now_window(value):
        return "<NOW>"
    if isinstance(value, (int, float)) and not isinstance(value, bool):
        if abs(float(value) - now) <= ISO_NOW_WINDOW_SECONDS:
            return "<NOW_EPOCH>"
    if isinstance(value, float):
        if value != value:
            return "<NaN>"
        if value in (float("inf"), float("-inf")):
            return "<Inf>" if value > 0 else "<-Inf>"
    return value


def canonical_json(value) -> str:
    return json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(",", ":"))


def _redump(payload) -> str:
    return json.dumps(payload, ensure_ascii=False, separators=(",", ":"))


def normalize_runtime_text(text: str) -> str:
    """B6 triage — documented platform identity for GET /api/runtime.

    Containerised runs report deployment="docker" on both sides. A native Go
    binary reports "exe" (the compiled-binary analogue of Python's frozen
    IS_FROZEN "exe"), while Python run from source reports "python"; that label
    names the runtime and is not a parity defect. Only the non-container
    deployment label is normalised; the `docker` boolean stays exact.
    """
    try:
        payload = json.loads(text)
    except ValueError:
        return text
    if isinstance(payload, dict) and not payload.get("docker"):
        payload["deployment"] = "<native>"
    return _redump(payload)


def normalize_task_detail_text(text: str) -> str:
    """B6 triage — Python's own detail payload ordering is non-deterministic.

    tasks._task_progress builds progress.output with a set comprehension, so
    its key order follows PYTHONHASHSEED. Sort that single dict on both sides;
    every other byte, including all other key orders, is compared strictly.
    """
    try:
        payload = json.loads(text)
    except ValueError:
        return text
    progress = payload.get("progress") if isinstance(payload, dict) else None
    if isinstance(progress, dict) and isinstance(progress.get("output"), dict):
        progress["output"] = {key: progress["output"][key] for key in sorted(progress["output"])}
    return _redump(payload)


def normalize_fnos_status_text(text: str) -> str:
    """B6 triage — accepted runtime-state differences for the fnos bridge.

    Log timestamps are wall clock. The bridge startup notice/`running` reflect
    the always-on Python bridge thread, while the harness starts the Go binary
    with -no-scheduler so its fnos tick loop (and only that) is not started.
    enabled (the persisted setting), syncing, settings, last_run, next_run*,
    incremental, preflight and thumb_audit_status are all compared exactly.
    """
    try:
        payload = json.loads(text)
    except ValueError:
        return text
    if isinstance(payload, dict):
        logs = payload.get("logs_tail")
        if isinstance(logs, list):
            normalized = []
            for line in logs:
                if isinstance(line, str) and "飞牛同步调度器已启动" in line:
                    continue
                normalized.append(re.sub(r"^\d{2}:\d{2}:\d{2} ", "<TS> ", line) if isinstance(line, str) else line)
            payload["logs_tail"] = normalized
        if isinstance(payload.get("running"), bool):
            payload["running"] = "<scheduler-loop>"
    return _redump(payload)


def json_diff(left, right, limit: int = 40, prefix: str = "") -> list[str]:
    """Return a bounded list of human-readable JSON differences."""
    out: list[str] = []

    def walk(a, b, path):
        if len(out) >= limit:
            return
        if type(a) is not type(b):
            out.append(f"{path}: type {type(a).__name__} != {type(b).__name__} "
                       f"({repr(a)[:100]} != {repr(b)[:100]})")
            return
        if isinstance(a, dict):
            for key in sorted(set(a) | set(b)):
                if len(out) >= limit:
                    return
                if key not in a:
                    out.append(f"only python has {path}.{key}")
                elif key not in b:
                    out.append(f"only go has {path}.{key}")
                else:
                    walk(a[key], b[key], f"{path}.{key}")
        elif isinstance(a, list):
            if len(a) != len(b):
                out.append(f"{path}: len {len(a)} != {len(b)}")
            for index, (x, y) in enumerate(zip(a, b)):
                walk(x, y, f"{path}[{index}]")
        elif a != b:
            out.append(f"{path}: {repr(a)[:160]} != {repr(b)[:160]}")

    walk(left, right, prefix)
    return out


def sqlite_dump(path: Path, now: float) -> dict:
    if not path.exists():
        return {}
    connection = sqlite3.connect(f"file:{path}?mode=ro", uri=True)
    connection.row_factory = sqlite3.Row
    try:
        tables = [row[0] for row in connection.execute(
            "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name")]
        dump: dict[str, list] = {}
        for table in tables:
            rows = []
            for row in connection.execute(f'SELECT * FROM "{table}"'):
                rows.append(normalize_value({key: row[key] for key in row.keys()}, now))
            dump[table] = sorted(rows, key=canonical_json)
        return dump
    finally:
        connection.close()


def sqlite_logical_rows(path: Path, query: str) -> list:
    if not path.exists():
        return []
    connection = sqlite3.connect(f"file:{path}?mode=ro", uri=True)
    try:
        return [list(row) for row in connection.execute(query)]
    finally:
        connection.close()


def db_delta(before: dict, after: dict) -> dict:
    tables = sorted(set(before) | set(after))
    delta = {}
    for table in tables:
        old = {canonical_json(row): row for row in before.get(table, [])}
        new = {canonical_json(row): row for row in after.get(table, [])}
        added = [new[key] for key in sorted(set(new) - set(old))]
        removed = [old[key] for key in sorted(set(old) - set(new))]
        if added or removed:
            delta[table] = {"added": added, "removed": removed}
    return delta


def text_replace_data_dirs(text: str, data_dirs: list[Path]) -> str:
    for path in data_dirs:
        variants = {
            str(path),
            str(path).replace("\\", "/"),
            json.dumps(str(path), ensure_ascii=False)[1:-1],
            json.dumps(str(path).replace("\\", "/"), ensure_ascii=False)[1:-1],
        }
        for variant in sorted(variants, key=len, reverse=True):
            if variant:
                text = text.replace(variant, "<DATA_DIR>")
    return text


def normalize_mapping_ids(value):
    if isinstance(value, dict):
        out = {}
        for key, item in value.items():
            if key == "id" and isinstance(item, str) and re.fullmatch(r"[0-9a-f]{12}", item):
                out[key] = "<ID>"
            else:
                out[key] = normalize_mapping_ids(item)
        return out
    if isinstance(value, list):
        return [normalize_mapping_ids(item) for item in value]
    return value


TIME_LINE = re.compile(r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}")
HEX_JSON_ID = re.compile(r'"id":\s*"[0-9a-f]{12}"')


def normalize_data_json_text(text: str, *, mapping_ids: bool = False) -> str:
    text = text.replace("\r\n", "\n")
    if mapping_ids:
        text = HEX_JSON_ID.sub('"id": "<ID>"', text)
    return text


def normalize_data_json_value(value, now: float, *, mapping_ids: bool = False):
    value = normalize_value(value, now)
    if mapping_ids:
        value = normalize_mapping_ids(value)
    return value


# ---------------------------------------------------------------------------
# HTTP client
# ---------------------------------------------------------------------------


class Response:
    def __init__(self, status: int, headers: dict, body: bytes):
        self.status = status
        self.headers = {str(k).lower(): str(v) for k, v in headers.items()}
        self.body = body

    def header(self, name: str):
        return self.headers.get(name.lower())


class Client:
    def __init__(self, port: int):
        self.port = port
        self.jar = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(
            urllib.request.ProxyHandler({}),
            urllib.request.HTTPCookieProcessor(self.jar),
        )

    def request(self, method: str, path: str, *, body=None, headers=None, raw=False,
                timeout: float = 20.0) -> Response:
        request_headers = dict(headers or {})
        data = None
        if body is not None:
            if raw:
                data = body
            else:
                data = json.dumps(body, ensure_ascii=False).encode("utf-8")
                request_headers.setdefault("Content-Type", "application/json")
        request = urllib.request.Request(
            f"http://127.0.0.1:{self.port}{path}", data=data,
            headers=request_headers, method=method)
        try:
            response = self.opener.open(request, timeout=timeout)
        except urllib.error.HTTPError as error:
            response = error
        with response:
            payload = response.read()
            return Response(int(response.status or 0), dict(response.headers), payload)

    def json(self, method: str, path: str, *, body=None, headers=None, raw=False) -> Response:
        return self.request(method, path, body=body, headers=headers, raw=raw)

    def login(self) -> Response:
        return self.json("POST", "/api/auth/login", body={"username": "admin", "password": "admin"})


# ---------------------------------------------------------------------------
# Report and checks
# ---------------------------------------------------------------------------


class Report:
    def __init__(self):
        self.checks: list[dict] = []
        self.notes: list[str] = []

    def add(self, tier: str, name: str, passed: bool, *, gating: bool = True,
            skipped: bool = False, details: dict | None = None):
        status = "skip" if skipped else ("pass" if passed else "fail")
        check = {
            "tier": tier,
            "name": name,
            "gating": gating,
            "status": status,
            "details": details or {},
        }
        self.checks.append(check)
        return check

    def note(self, text: str):
        self.notes.append(text)

    def summary(self) -> dict:
        result = {"pass": 0, "fail": 0, "skip": 0, "gating_fail": 0, "gating_skip": 0}
        for check in self.checks:
            result[check["status"]] += 1
            if check["gating"] and check["status"] == "fail":
                result["gating_fail"] += 1
            if check["gating"] and check["status"] == "skip":
                result["gating_skip"] += 1
        return result

    def exit_code(self) -> int:
        return 1 if self.summary()["gating_fail"] else 0

    def print_summary(self, stream=sys.stdout):
        for check in self.checks:
            marker = {"pass": "PASS", "fail": "FAIL", "skip": "SKIP"}[check["status"]]
            gate = "" if check["gating"] else " (non-gating)"
            print(f"[{marker}] {check['tier']:<7} {check['name']}{gate}", file=stream)
            if check["status"] != "pass":
                details = check["details"]
                diffs = details.get("diffs") or []
                for line in diffs[:8]:
                    print(f"        {line}", file=stream)
                if details.get("reason"):
                    print(f"        {details['reason']}", file=stream)
        summary = self.summary()
        print("\nSummary: " + json.dumps(summary, ensure_ascii=False), file=stream)


class Harness:
    def __init__(self, root: Path, repo: Path, go_binary: Path, python: str,
                 media: Path, trim_db: Path, report: Report):
        self.root = root
        self.repo = repo
        self.go_binary = go_binary
        self.python = python
        self.media = media
        self.trim_db = trim_db
        self.report = report
        self.now = time.time()
        self.go_data = root / "go-data"
        self.py_data = root / "py-data"
        self.go_client: Client = Client(0)
        self.py_client: Client = Client(0)
        self.go_proc = None
        self.py_proc = None
        self.go_log = root / "go-server.log"
        self.py_log = root / "py-server.log"
        self.go_data_dirs = [self.go_data]
        self.py_data_dirs = [self.py_data]
        self.baseline = {}
        # Per-gate environment overrides merged on top of the base env for
        # both stacks (e.g. detail_gate's NAS-shaped JAVSP_FNOS_TRIM_* paths).
        self.extra_env = {}

    # -- normalize per side ------------------------------------------------
    def normalize_http_text(self, side: str, text: str, extra=None) -> str:
        dirs = self.go_data_dirs if side == "go" else self.py_data_dirs
        normalized = text_replace_data_dirs(text, dirs)
        if extra is not None:
            normalized = extra(normalized)
        return normalized

    # -- process lifecycle -------------------------------------------------
    def start(self):
        for label, data in (("go", self.go_data), ("py", self.py_data)):
            if data.exists():
                shutil.rmtree(data)
            shutil.copytree(self.root / "fixture" / "data", data)
        go_port = free_port()
        py_port = free_port()
        base_env = {key: value for key, value in os.environ.items()
                    if not key.startswith(("JAVSP_", "PYTHONPATH"))}

        def env_for(data: Path, port: int) -> dict:
            values = dict(base_env)
            values.update({
                "JAVSP_WEB_DATA_DIR": str(data),
                "JAVSP_WEB_PORT": str(port),
                "JAVSP_WEB_HOST": "127.0.0.1",
                "JAVSP_VENDOR_DIR": str(self.repo / "vendor" / "JavSP"),
                "JAVSP_FNOS_BRIDGE_ENABLED": "0",
                "JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE": "0",
                "JAVSP_FNOS_RUN_ON_START": "0",
                "JAVSP_WEB_DOCKER": "0",
                "PYTHONUTF8": "1",
            })
            values.update(self.extra_env)
            return values

        version = (self.repo / "VERSION").read_text(encoding="utf-8").strip()
        go_out = self.go_log.open("wb")
        py_out = self.py_log.open("wb")
        self._go_out = go_out
        self._py_out = py_out
        self.go_proc = subprocess.Popen(
            [str(self.go_binary), "-data-dir", str(self.go_data),
             "-web-dir", str(self.repo / "javsp_web" / "web"),
             "-vendor-dir", str(self.repo / "vendor" / "JavSP"),
             "-novnc-dir", str(self.root / "novnc"),
             "-version", version, "-no-scheduler", "-no-task-workers"],
            cwd=self.repo, env=env_for(self.go_data, go_port),
            stdout=go_out, stderr=subprocess.STDOUT)
        self.py_proc = subprocess.Popen(
            [self.python, "-m", "uvicorn", "javsp_web.server:app",
             "--host", "127.0.0.1", "--port", str(py_port)],
            cwd=self.repo, env=env_for(self.py_data, py_port),
            stdout=py_out, stderr=subprocess.STDOUT)
        self.go_client = Client(go_port)
        self.py_client = Client(py_port)
        try:
            self.wait_ready()
        except BaseException:
            self.stop()
            raise

    def wait_ready(self):
        deadline = time.monotonic() + 45
        last = ""
        for side, client in (("go", self.go_client), ("py", self.py_client)):
            while True:
                try:
                    response = client.request("GET", "/health")
                    if response.status == 200:
                        break
                    last = f"{side} health={response.status} {response.body[:200]!r}"
                except Exception as error:  # noqa: BLE001 - connection refused while booting
                    last = f"{side} {error!r}"
                if time.monotonic() > deadline:
                    raise RuntimeError(f"server did not become healthy: {last}")
                time.sleep(0.15)
            response = client.login()
            if response.status != 200:
                raise RuntimeError(
                    f"{side} login failed: {response.status} {response.body[:300]!r}")
        # Wait for both image indexes to finish their initial scan.
        deadline = time.monotonic() + 90
        for side, client in (("go", self.go_client), ("py", self.py_client)):
            while True:
                response = client.request("GET", "/api/image-search/status")
                try:
                    payload = json.loads(response.body)
                except (ValueError, UnicodeDecodeError):
                    payload = {}
                if response.status == 200 and payload.get("ready"):
                    break
                last = f"{side} image-search={payload or response.body[:160]!r}"
                if time.monotonic() > deadline:
                    raise RuntimeError(f"image index did not become ready: {last}")
                time.sleep(0.2)
        # Give both statuses a stable timestamp after readiness.
        time.sleep(0.05)

    def stop(self):
        for proc, log in ((self.go_proc, self.go_log), (self.py_proc, self.py_log)):
            if proc is None:
                continue
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=8)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait(timeout=5)
        for stream in (getattr(self, "_go_out", None), getattr(self, "_py_out", None)):
            if stream is not None:
                stream.close()

    def log_tail(self, path: Path, limit: int = 4000) -> str:
        if not path.exists():
            return ""
        return path.read_text(encoding="utf-8", errors="replace")[-limit:]

    # -- request pair ------------------------------------------------------
    def pair(self, method: str, path: str, *, body=None, headers=None, raw=False):
        base_headers = {"Accept-Encoding": "identity"}
        if headers:
            base_headers.update(headers)
        go = self.go_client.request(method, path, body=body, headers=base_headers, raw=raw)
        py = self.py_client.request(method, path, body=body, headers=base_headers, raw=raw)
        return go, py

    def _compare_headers(self, go: Response, py: Response, *, check_etag: bool) -> dict:
        details = {}
        go_ct, py_ct = base_content_type(go.header("content-type")), base_content_type(py.header("content-type"))
        details["content_type"] = {"go": go_ct, "python": py_ct}
        details["cache_control"] = {"go": go.header("cache-control"), "python": py.header("cache-control")}
        if check_etag:
            details["etag"] = {"go": go.header("etag"), "python": py.header("etag")}
        return details

    def http_check(self, name: str, method: str, path: str, *, tier: str = "byte",
                   gating: bool = True, body=None, headers=None, raw=False,
                   check_etag: bool = False, check_304: bool = False,
                   semantic: bool = False, extra_text_norm=None,
                   normalize_obj=None, windows_revision_skip: bool = False):
        go, py = self.pair(method, path, body=body, headers=headers, raw=raw)
        details = {
            "method": method, "path": path,
            "status": {"go": go.status, "python": py.status},
            "bytes": {"go": len(go.body), "python": len(py.body)},
            "sha256": {"go": sha256_hex(go.body), "python": sha256_hex(py.body)},
        }
        details.update(self._compare_headers(go, py, check_etag=check_etag))
        diffs: list[str] = []
        if go.status != py.status:
            diffs.append(f"status {go.status} != {py.status}")
        text_go = go.body.decode("utf-8", errors="replace")
        text_py = py.body.decode("utf-8", errors="replace")
        norm_go = self.normalize_http_text("go", text_go, extra_text_norm)
        norm_py = self.normalize_http_text("python", text_py, extra_text_norm)
        byte_equal = norm_go == norm_py
        details["byte_equal"] = byte_equal
        go_json = py_json = None
        try:
            go_json = json.loads(norm_go)
            py_json = json.loads(norm_py)
        except (ValueError, UnicodeDecodeError):
            pass
        if normalize_obj is not None:
            if go_json is not None:
                go_json = normalize_obj(go_json)
            if py_json is not None:
                py_json = normalize_obj(py_json)
            if go_json is not None or py_json is not None:
                byte_equal = canonical_json(go_json) == canonical_json(py_json)
                details["byte_equal"] = byte_equal
        json_equal = None
        if go_json is not None and py_json is not None:
            json_equal = canonical_json(go_json) == canonical_json(py_json)
            details["json_equal"] = json_equal
            if not json_equal:
                diffs.extend(json_diff(go_json, py_json, prefix="body"))
        elif go_json is not None or py_json is not None:
            diffs.append("one response is JSON and the other is not")
        if go.status == py.status and not byte_equal and not semantic:
            # Include a short raw preview to make byte-level ordering diffs visible.
            start = next((i for i, (a, b) in enumerate(zip(norm_go, norm_py)) if a != b),
                         min(len(norm_go), len(norm_py)))
            details["first_diff_at"] = start
            details["preview"] = {"go": norm_go[max(0, start - 60):start + 120],
                                  "python": norm_py[max(0, start - 60):start + 120]}
            diffs.append(f"payload bytes differ at offset {start} "
                         f"(go {len(go.body)} B, python {len(py.body)} B)")
        if go.status == py.status and semantic and json_equal is False:
            diffs.append("JSON semantics differ")
        if check_etag:
            go_etag, py_etag = go.header("etag"), py.header("etag")
            if go_etag != py_etag:
                diffs.append(f"ETag {go_etag!r} != {py_etag!r}")
            elif not go_etag:
                diffs.append("both responses are missing ETag")
        if check_304:
            etag = go.header("etag") or py.header("etag")
            if etag:
                go304 = self.go_client.request(method, path, headers={"If-None-Match": etag})
                py304 = self.py_client.request(method, path, headers={"If-None-Match": etag})
                details["conditional_304"] = {
                    "go_status": go304.status, "python_status": py304.status,
                    "go_body": len(go304.body), "python_body": len(py304.body),
                    "go_etag": go304.header("etag"), "python_etag": py304.header("etag"),
                }
                if go304.status != 304 or py304.status != 304:
                    diffs.append(f"304 mismatch go={go304.status} python={py304.status}")
                if go304.body or py304.body:
                    diffs.append("304 response carried a body")
                if go304.header("etag") != py304.header("etag"):
                    diffs.append("304 ETag mismatch")
            else:
                diffs.append("no ETag to send If-None-Match")
        # Content-Type / Cache-Control must match for HTTP parity.
        if details["content_type"]["go"] != details["content_type"]["python"]:
            diffs.append(f"Content-Type {details['content_type']} ")
        if details["cache_control"]["go"] != details["cache_control"]["python"]:
            diffs.append(f"Cache-Control {details['cache_control']}")

        if windows_revision_skip and sys.platform.startswith("win") and diffs and go_json is not None and py_json is not None:
            # trimmedia revisions hash st_dev/st_ino; Python os.stat and Go's
            # GetFileInformationByHandle expose different identities on Windows.
            stripped_go = json.loads(re.sub(r'"revision":\s*"[0-9a-f]+"', '"revision":"<REV>"',
                                            json.dumps(go_json, ensure_ascii=False)))
            stripped_py = json.loads(re.sub(r'"revision":\s*"[0-9a-f]+"', '"revision":"<REV>"',
                                            json.dumps(py_json, ensure_ascii=False)))
            if canonical_json(stripped_go) == canonical_json(stripped_py):
                details["reason"] = ("revision differs only by Windows st_dev/st_ino identity; "
                                     "strict equality is enforced on Linux")
                details["diffs"] = diffs
                return self.report.add(tier, name, True, gating=gating, skipped=True, details=details)
        if diffs:
            details["diffs"] = diffs
        passed = go.status == py.status and not diffs
        return self.report.add(tier, name, passed, gating=gating, details=details)

    def original_image_check(self, name: str, path: str, *, gating: bool = True):
        go, py = self.pair("GET", path)
        details = {
            "path": path,
            "status": {"go": go.status, "python": py.status},
            "bytes": {"go": len(go.body), "python": len(py.body)},
            "sha256": {"go": sha256_hex(go.body), "python": sha256_hex(py.body)},
            "etag": {"go": go.header("etag"), "python": py.header("etag")},
            "content_type": {"go": base_content_type(go.header("content-type")),
                             "python": base_content_type(py.header("content-type"))},
            "cache_control": {"go": go.header("cache-control"), "python": py.header("cache-control")},
        }
        diffs = []
        if go.status != py.status:
            diffs.append(f"status {go.status} != {py.status}")
        if go.body != py.body:
            diffs.append("original image bytes differ")
        if go.header("etag") != py.header("etag"):
            diffs.append(f"ETag {go.header('etag')} != {py.header('etag')}")
        if details["content_type"]["go"] != details["content_type"]["python"]:
            diffs.append(f"Content-Type {details['content_type']}")
        if details["cache_control"]["go"] != details["cache_control"]["python"]:
            diffs.append(f"Cache-Control {details['cache_control']}")
        etag = go.header("etag")
        if etag:
            go304 = self.go_client.request("GET", path, headers={"If-None-Match": etag})
            py304 = self.py_client.request("GET", path, headers={"If-None-Match": etag})
            details["conditional_304"] = {
                "go_status": go304.status, "python_status": py304.status,
                "go_body": len(go304.body), "python_body": len(py304.body),
            }
            if go304.status != 304 or py304.status != 304 or go304.body or py304.body:
                diffs.append(f"If-None-Match not 304/empty: {details['conditional_304']}")
        if diffs:
            details["diffs"] = diffs
        return self.report.add("byte", name, not diffs, gating=gating, details=details)

    def visual_image_check(self, name: str, path: str, *, gating: bool = True,
                           threshold: float = VISUAL_MAE_THRESHOLD):
        from PIL import Image, ImageChops, ImageStat

        go, py = self.pair("GET", path)
        details = {
            "path": path,
            "status": {"go": go.status, "python": py.status},
            "bytes": {"go": len(go.body), "python": len(py.body)},
            "sha256": {"go": sha256_hex(go.body), "python": sha256_hex(py.body)},
            "etag": {"go": go.header("etag"), "python": py.header("etag")},
            "content_type": {"go": base_content_type(go.header("content-type")),
                             "python": base_content_type(py.header("content-type"))},
            "threshold_mae": threshold,
        }
        diffs = []
        if go.status != py.status:
            diffs.append(f"status {go.status} != {py.status}")
        if details["content_type"]["go"] != details["content_type"]["python"]:
            diffs.append(f"Content-Type {details['content_type']}")
        if go.header("etag") != py.header("etag"):
            diffs.append(f"ETag {go.header('etag')} != {py.header('etag')}")
        if go.status == 200 and py.status == 200:
            try:
                image_go = Image.open(io.BytesIO(go.body)).convert("RGB")
                image_py = Image.open(io.BytesIO(py.body)).convert("RGB")
                details["dimensions"] = {"go": list(image_go.size), "python": list(image_py.size)}
                if image_go.size != image_py.size:
                    diffs.append(f"dimensions {image_go.size} != {image_py.size}")
                else:
                    stat = ImageStat.Stat(ImageChops.difference(image_go, image_py))
                    mae = sum(stat.mean) / 3.0
                    max_channel = max(extrema[1] for extrema in stat.extrema)
                    details["mae"] = round(mae, 6)
                    details["max_channel_delta"] = max_channel
                    if mae > threshold:
                        diffs.append(f"MAE {mae:.4f} > {threshold}")
            except Exception as error:  # noqa: BLE001 - image decode failure is a gate failure
                diffs.append(f"image decode failed: {error!r}")
        etag = go.header("etag")
        if etag:
            go304 = self.go_client.request("GET", path, headers={"If-None-Match": etag})
            py304 = self.py_client.request("GET", path, headers={"If-None-Match": etag})
            details["conditional_304"] = {
                "go_status": go304.status, "python_status": py304.status,
                "go_body": len(go304.body), "python_body": len(py304.body),
            }
            if go304.status != 304 or py304.status != 304 or go304.body or py304.body:
                diffs.append("If-None-Match not 304/empty")
        if diffs:
            details["diffs"] = diffs
        return self.report.add("visual", name, not diffs, gating=gating, details=details)

    # -- snapshots ---------------------------------------------------------
    def snapshot_all(self) -> dict:
        return {
            "go": {
                "tasks": sqlite_dump(self.go_data / "tasks.db", self.now),
                "media_index": sqlite_dump(self.go_data / "media_index.db", self.now),
                "fnos_sync_state": sqlite_dump(self.go_data / "fnos_sync_state.db", self.now),
                "trimmedia": sqlite_dump(self.trim_db, self.now),
                "data_json": {
                    path.name: path.read_bytes().decode("utf-8", errors="replace")
                    for path in sorted(self.go_data.glob("*.json"))
                },
            },
            "py": {
                "tasks": sqlite_dump(self.py_data / "tasks.db", self.now),
                "media_index": sqlite_dump(self.py_data / "media_index.db", self.now),
                "fnos_sync_state": sqlite_dump(self.py_data / "fnos_sync_state.db", self.now),
                "trimmedia": sqlite_dump(self.trim_db, self.now),
                "data_json": {
                    path.name: path.read_bytes().decode("utf-8", errors="replace")
                    for path in sorted(self.py_data.glob("*.json"))
                },
            },
        }

    def compare_db_delta(self, name: str, before: dict, after: dict, key: str):
        go_delta = db_delta(before["go"][key], after["go"][key])
        py_delta = db_delta(before["py"][key], after["py"][key])
        equal = canonical_json(go_delta) == canonical_json(py_delta)
        details = {"side_effect": key, "go_delta": go_delta, "python_delta": py_delta}
        if not equal:
            details["diffs"] = json_diff(go_delta, py_delta, prefix="delta")
        return self.report.add("byte", name, equal, gating=True, details=details)

    def compare_data_json(self, name: str, before: dict, after: dict, files: list[str],
                          *, mapping_ids_for: set[str] | None = None):
        mapping_ids_for = mapping_ids_for or set()
        go_files = after["go"]["data_json"]
        py_files = after["py"]["data_json"]
        details = {}
        diffs = []
        for filename in files:
            go_text = normalize_data_json_text(go_files.get(filename, ""), mapping_ids=filename in mapping_ids_for)
            py_text = normalize_data_json_text(py_files.get(filename, ""), mapping_ids=filename in mapping_ids_for)
            entry = {
                "bytes": {"go": len(go_text.encode()), "python": len(py_text.encode())},
                "byte_equal": go_text == py_text,
            }
            if go_text != py_text:
                try:
                    go_val = json.loads(go_text)
                    py_val = json.loads(py_text)
                    go_val = normalize_data_json_value(go_val, self.now, mapping_ids=filename in mapping_ids_for)
                    py_val = normalize_data_json_value(py_val, self.now, mapping_ids=filename in mapping_ids_for)
                    semantic = canonical_json(go_val) == canonical_json(py_val)
                    entry["semantic_equal"] = semantic
                    if not semantic:
                        diffs.extend(f"{filename}{line}" for line in json_diff(go_val, py_val))
                    else:
                        diffs.append(f"{filename}: JSON semantics equal but formatting/CRLF differs")
                except ValueError as error:
                    diffs.append(f"{filename}: not JSON ({error})")
                    entry["semantic_equal"] = False
            details[filename] = entry
        # Also record files present on only one side.
        only_go = sorted(set(go_files) - set(py_files))
        only_py = sorted(set(py_files) - set(go_files))
        if only_go or only_py:
            details["only"] = {"go": only_go, "python": only_py}
            diffs.append(f"data JSON file set differs: go-only={only_go} python-only={only_py}")
        if diffs:
            details["diffs"] = diffs
        passed = not any(not entry.get("byte_equal", False) for entry in details.values()
                         if isinstance(entry, dict))
        # On Windows Python text-mode writes CRLF; accept semantic equality there
        # and record the line-ending note instead of a false byte failure.
        if not passed and sys.platform.startswith("win"):
            passed = not any(entry.get("semantic_equal") is False
                             for entry in details.values() if isinstance(entry, dict))
            if passed:
                self.report.note("Windows data/*.json compared after CRLF normalization "
                                 "(Python text-mode json.dump writes CRLF on Windows).")
        return self.report.add("byte", name, passed, gating=True, details=details)

    # -- write step --------------------------------------------------------
    def record_write(self, name: str, method: str, path: str, body, *,
                     tier: str = "byte", gating: bool = True,
                     normalize_text=None, normalize_obj=None, db_keys=()):
        before = self.snapshot_all() if db_keys else {}
        go, py = self.pair(method, path, body=body)
        details = {
            "method": method, "path": path,
            "status": {"go": go.status, "python": py.status},
            "body": {"go": go.body.decode("utf-8", errors="replace")[:500],
                     "python": py.body.decode("utf-8", errors="replace")[:500]},
        }
        diffs = []
        if go.status != py.status:
            diffs.append(f"status {go.status} != {py.status}")
        go_text = self.normalize_http_text("go", go.body.decode("utf-8", errors="replace"), normalize_text)
        py_text = self.normalize_http_text("python", py.body.decode("utf-8", errors="replace"), normalize_text)
        byte_equal = go_text == py_text
        if normalize_obj is not None:
            try:
                go_obj = normalize_obj(json.loads(go_text))
                py_obj = normalize_obj(json.loads(py_text))
                byte_equal = canonical_json(go_obj) == canonical_json(py_obj)
                if not byte_equal:
                    diffs.extend(json_diff(go_obj, py_obj, prefix="body"))
            except ValueError:
                pass
        details["byte_equal"] = byte_equal
        if not byte_equal:
            diffs.append("write response payload differs")
        if diffs:
            details["diffs"] = diffs
        self.report.add(tier, name, go.status == py.status and not diffs, gating=gating, details=details)
        after = self.snapshot_all() if db_keys else {}
        for key in db_keys:
            self.compare_db_delta(f"{name} · {key} side effect", before, after, key)
        return before, after

    def compare_unchanged_db(self, name: str, baseline: dict, final: dict, key: str):
        go_before, go_after = baseline["go"][key], final["go"][key]
        py_before, py_after = baseline["py"][key], final["py"][key]
        go_delta = db_delta(go_before, go_after)
        py_delta = db_delta(py_before, py_after)
        cross_equal = canonical_json(go_after) == canonical_json(py_after)
        details = {
            "side_effect": key,
            "go_delta": go_delta,
            "python_delta": py_delta,
            "cross_snapshot_equal": cross_equal,
        }
        diffs = []
        if go_delta or py_delta:
            diffs.append("unexpected database mutation during shadow run")
        if not cross_equal:
            # Startup migrations may add meta keys; report the difference without
            # treating it as a write side effect if both deltas are empty.
            details["snapshot_diffs"] = json_diff(go_after, py_after, prefix="db")
            diffs.append("snapshots differ between sides (baseline/startup difference)")
        if diffs:
            details["diffs"] = diffs
        return self.report.add("byte", name, not diffs, gating=True, details=details)

    # -- test flows --------------------------------------------------------
    def run_read_paths(self):
        # Explicit byte-level reads.
        self.http_check("GET /health", "GET", "/health", tier="byte")
        self.http_check("GET /api/public-info", "GET", "/api/public-info", tier="byte")
        self.http_check("GET /api/config", "GET", "/api/config", tier="byte")
        self.http_check("GET /api/library/collection/rules (default)", "GET",
                        "/api/library/collection/rules", tier="byte")
        self.http_check("GET /api/path-mappings (default)", "GET",
                        "/api/path-mappings", tier="byte")
        self.http_check("GET /api/tasks?view=overview (payload+ETag+304)", "GET",
                        "/api/tasks?view=overview", tier="byte",
                        check_etag=True, check_304=True)
        self.http_check("GET /api/tasks/overview-groups?by=library (payload+ETag+304)", "GET",
                        "/api/tasks/overview-groups?by=library", tier="byte",
                        check_etag=True, check_304=True)
        self.http_check("GET /api/tasks/overview-groups?by=actress (payload+ETag+304)", "GET",
                        "/api/tasks/overview-groups?by=actress", tier="byte",
                        check_etag=True, check_304=True)

        # Original artwork bytes + ETag/304 (payload byte-level).
        self.original_image_check("GET cover/0 original bytes", "/api/tasks/task-alpha/cover/0")
        self.original_image_check("GET fanart/0 original bytes", "/api/tasks/task-alpha/fanart/0")
        self.original_image_check("GET backdrop original bytes", "/api/tasks/task-alpha/backdrop")
        self.http_check("GET missing cover 404 detail", "GET",
                        "/api/tasks/task-alpha/cover/9", tier="byte")

        # trimmedia read paths (byte-level).
        self.http_check("GET trimmedia tables", "GET",
                        "/api/fnos-bridge/database/tables", tier="byte")
        self.http_check("GET trimmedia rows item", "GET",
                        "/api/fnos-bridge/database/rows?table=item", tier="byte")
        self.http_check("GET trimmedia rows person", "GET",
                        "/api/fnos-bridge/database/rows?table=person", tier="byte")
        self.http_check("GET trimmedia rows item_person", "GET",
                        "/api/fnos-bridge/database/rows?table=item_person&q=", tier="byte")
        self.http_check("GET trimmedia rows search", "GET",
                        "/api/fnos-bridge/database/rows?table=item&q=Alpha", tier="byte")
        self.http_check("GET trimmedia record", "GET",
                        "/api/fnos-bridge/database/record?table=item&key=a", tier="byte",
                        windows_revision_skip=True)
        self.http_check("GET trimmedia delete-preview", "GET",
                        "/api/fnos-bridge/database/delete-preview?table=item&key=a", tier="byte",
                        windows_revision_skip=True)

        # Visual-tier derived images.
        self.visual_image_check("GET cover/0?thumbnail=true&v=rev1 (derived JPEG)",
                                "/api/tasks/task-alpha/cover/0?thumbnail=true&v=rev1")
        self.visual_image_check("GET fanart/0?width=480 (derived JPEG)",
                                "/api/tasks/task-alpha/fanart/0?width=480")

        # Auxiliary read paths: compared and reported, not gating the core gate.
        auxiliary = [
            ("GET /api/tasks?view=all (no limit)", "/api/tasks?view=all"),
            ("GET /api/tasks?view=all&limit=50", "/api/tasks?view=all&limit=50"),
            ("GET /api/tasks/selection", "/api/tasks/selection"),
            ("GET /api/tasks/task-alpha/children", "/api/tasks/task-alpha/children"),
            ("GET /api/presets", "/api/presets"),
            ("GET /api/fnos-bridge/config", "/api/fnos-bridge/config"),
            ("GET /api/path/options", "/api/path/options"),
            ("GET /api/profile", "/api/profile"),
        ]
        for label, path in auxiliary:
            self.http_check(label, "GET", path, tier="byte", gating=False)
        # B6 triage: narrow, documented normalisers for accepted platform/runtime
        # differences; every field they do not name stays byte-compared.
        self.report.note(
            "B6 triage normalisers: /api/runtime non-docker deployment label (native exe vs "
            "python source); /api/tasks/{id} progress.output key order (Python set iteration is "
            "hash-seed dependent); /api/fnos-bridge/status wall-clock log timestamps and the "
            "bridge scheduler-loop state (Go runs with -no-scheduler in this harness).")
        self.http_check("GET /api/runtime", "GET", "/api/runtime", tier="byte", gating=False,
                        extra_text_norm=normalize_runtime_text)
        self.http_check("GET /api/tasks/task-alpha (detail)", "GET", "/api/tasks/task-alpha", tier="byte",
                        gating=False, extra_text_norm=normalize_task_detail_text)
        self.http_check("GET /api/fnos-bridge/status", "GET", "/api/fnos-bridge/status", tier="byte",
                        gating=False, extra_text_norm=normalize_fnos_status_text)

    def compare_visual_caches(self):
        go_dir, py_dir = self.go_data / "thumbnails", self.py_data / "thumbnails"
        go_files = sorted(path.name for path in go_dir.glob("*")) if go_dir.exists() else []
        py_files = sorted(path.name for path in py_dir.glob("*")) if py_dir.exists() else []
        go_revisions = {path.name: path.read_text(encoding="ascii", errors="replace")
                        for path in sorted(go_dir.glob("*.revision"))} if go_dir.exists() else {}
        py_revisions = {path.name: path.read_text(encoding="ascii", errors="replace")
                        for path in sorted(py_dir.glob("*.revision"))} if py_dir.exists() else {}
        details = {
            "go_files": go_files, "python_files": py_files,
            "go_revisions": go_revisions, "python_revisions": py_revisions,
        }
        diffs = []
        if go_files != py_files:
            diffs.append(f"derivative cache files differ: go={go_files} python={py_files}")
        if go_revisions != py_revisions:
            diffs.append("derivative revision markers differ")
        if diffs:
            details["diffs"] = diffs
        self.report.add("visual", "derived image cache key/revision markers",
                        not diffs, gating=True, details=details)

    def image_search_check(self):
        # Status: counts and Go v2 model. Python still reports v1 by design.
        go = self.go_client.request("GET", "/api/image-search/status")
        py = self.py_client.request("GET", "/api/image-search/status")
        details: dict[str, object] = {"status": {"go": go.status, "python": py.status}}
        diffs: list[str] = []
        try:
            go_payload = json.loads(go.body)
            py_payload = json.loads(py.body)
        except (ValueError, UnicodeDecodeError):
            go_payload, py_payload = {}, {}
            diffs.append("status payload is not JSON")
        details["go"] = go_payload
        details["python"] = py_payload
        for key in ("ready", "images", "films", "skipped", "scanned_films"):
            if go_payload.get(key) != py_payload.get(key):
                diffs.append(f"{key}: go={go_payload.get(key)!r} python={py_payload.get(key)!r}")
        if go_payload.get("model", {}).get("id") != "pixel-hash-v2":
            diffs.append(f"Go model id = {go_payload.get('model')} (want pixel-hash-v2)")
        if py_payload.get("model", {}).get("id") not in ("pixel-hash-v1", "pixel-hash-v2"):
            diffs.append(f"unexpected Python model id = {py_payload.get('model')}")
        details["model_upgrade"] = {
            "go": go_payload.get("model", {}).get("id"),
            "python": py_payload.get("model", {}).get("id"),
            "expected": "Go pixel-hash-v2; current Python server pixel-hash-v1",
        }
        if diffs:
            details["diffs"] = diffs
        self.report.add("feature", "image-search status/counts/model", not diffs,
                        gating=True, details=details)

        poster = (self.media / "FIX-001" / "poster.png").read_bytes()
        from PIL import Image
        buffer = io.BytesIO()
        Image.open(io.BytesIO(poster)).resize((300, 450)).save(buffer, "JPEG", quality=60)
        variant = buffer.getvalue()
        unrelated_image = Image.new("RGB", (200, 300), "#00ff00")
        for index in range(40):
            unrelated_image.putpixel((index, index), (255, 0, 0))
        buffer = io.BytesIO()
        unrelated_image.save(buffer, "PNG")
        unrelated = buffer.getvalue()

        def query(name: str, content: bytes, mime: str, *, expect_match: bool):
            go_resp = self.go_client.request("POST", "/api/image-search/query", body=content,
                                             headers={"Content-Type": mime}, raw=True)
            py_resp = self.py_client.request("POST", "/api/image-search/query", body=content,
                                             headers={"Content-Type": mime}, raw=True)
            details: dict[str, object] = {
                "status": {"go": go_resp.status, "python": py_resp.status},
                "bytes": {"go": len(go_resp.body), "python": len(py_resp.body)},
            }
            diffs: list[str] = []
            if go_resp.status != py_resp.status:
                diffs.append(f"status {go_resp.status} != {py_resp.status}")
            go_results = py_results = []
            try:
                go_results = json.loads(go_resp.body).get("results", [])
                py_results = json.loads(py_resp.body).get("results", [])
            except (ValueError, UnicodeDecodeError):
                diffs.append("query response is not JSON")
            details["go_results"] = go_results
            details["python_results"] = py_results
            if len(go_results) != len(py_results):
                diffs.append(f"result count {len(go_results)} != {len(py_results)}")
            for position, (left, right) in enumerate(zip(go_results, py_results)):
                for key in ("film_id", "kind", "title", "code", "detail_url", "file_label", "image_url"):
                    if left.get(key) != right.get(key):
                        diffs.append(f"result[{position}].{key}: {left.get(key)!r} != {right.get(key)!r}")
                left_score, right_score = left.get("score", 0), right.get("score", 0)
                if abs(float(left_score) - float(right_score)) > FEATURE_SCORE_TOLERANCE:
                    diffs.append(f"result[{position}].score {left_score} vs {right_score} "
                                 f"exceeds tolerance {FEATURE_SCORE_TOLERANCE}")
                if expect_match and float(left_score) <= 0.82:
                    diffs.append(f"result[{position}].score {left_score} <= 0.82")
            if expect_match and not go_results:
                diffs.append("expected a match, got empty results")
            if not expect_match and (go_results or py_results):
                diffs.append("expected no match, got results")
            if diffs:
                details["diffs"] = diffs
            self.report.add("feature", name, not diffs, gating=True, details=details)
            return go_results, py_results

        exact_go, exact_py = query("image-search query exact poster", poster, "image/png", expect_match=True)
        query("image-search query resized/recompressed variant", variant, "image/jpeg", expect_match=True)
        query("image-search query unrelated image", unrelated, "image/png", expect_match=False)

        # Thumbnail of the first exact match: compare dimensions and pixels.
        if exact_go and exact_py:
            go_url, py_url = exact_go[0].get("image_url"), exact_py[0].get("image_url")
            if go_url == py_url and go_url:
                self.thumbnail_check("image-search thumbnail", go_url)
            else:
                self.report.add("feature", "image-search thumbnail", False, gating=True,
                                details={"diffs": [f"image_url differs: {go_url} != {py_url}"]})

        # Logical index contents (ignore feature blobs: v1 vs v2 differ by design).
        def index_rows(data_dir: Path):
            path = data_dir / "image-search.sqlite3"
            rows = sqlite_logical_rows(
                path, "SELECT film_id, kind, path FROM images ORDER BY film_id, kind, path")
            bindings = sqlite_logical_rows(
                path, "SELECT film_id, digest FROM video_bindings ORDER BY film_id, digest")
            return {"images": rows, "video_bindings": bindings}

        go_rows = index_rows(self.go_data)
        py_rows = index_rows(self.py_data)
        details: dict[str, object] = {"go": go_rows, "python": py_rows}
        diffs: list[str] = []
        if canonical_json(go_rows) != canonical_json(py_rows):
            diffs.extend(json_diff(go_rows, py_rows, prefix="index"))
        if diffs:
            details["diffs"] = diffs
        self.report.add("feature", "image-search index logical contents", not diffs,
                        gating=True, details=details)

    def thumbnail_check(self, name: str, path: str):
        from PIL import Image, ImageChops, ImageStat
        go, py = self.pair("GET", path)
        go_ct = base_content_type(go.header("content-type"))
        py_ct = base_content_type(py.header("content-type"))
        details: dict[str, object] = {
            "path": path,
            "status": {"go": go.status, "python": py.status},
            "bytes": {"go": len(go.body), "python": len(py.body)},
            "content_type": {"go": go_ct, "python": py_ct},
        }
        diffs: list[str] = []
        if go.status != py.status:
            diffs.append(f"status {go.status} != {py.status}")
        if go_ct != py_ct:
            diffs.append("thumbnail content-type differs")
        if go.status == 200 and py.status == 200:
            try:
                go_img = Image.open(io.BytesIO(go.body)).convert("RGB")
                py_img = Image.open(io.BytesIO(py.body)).convert("RGB")
                details["dimensions"] = {"go": list(go_img.size), "python": list(py_img.size)}
                if go_img.size != py_img.size:
                    diffs.append("thumbnail dimensions differ")
                else:
                    mae = sum(ImageStat.Stat(ImageChops.difference(go_img, py_img)).mean) / 3.0
                    details["mae"] = round(mae, 6)
                    if mae > VISUAL_MAE_THRESHOLD:
                        diffs.append(f"thumbnail MAE {mae:.4f} > {VISUAL_MAE_THRESHOLD}")
            except Exception as error:  # noqa: BLE001
                diffs.append(f"thumbnail decode failed: {error!r}")
        if diffs:
            details["diffs"] = diffs
        self.report.add("feature", name, not diffs, gating=True, details=details)

    def run_writes(self, baseline: dict):
        before = self.snapshot_all()

        body = {
            "duration_threshold_minutes": 200,
            "number_features": ["OFJE", "FIX"],
            "suffix_number_features": ["-S"],
            "tag_names": ["Drama"],
        }
        self.record_write("PUT /api/library/collection/rules", "PUT",
                          "/api/library/collection/rules", body, db_keys=("tasks",))
        self.http_check("GET /api/library/collection/rules (after write)", "GET",
                        "/api/library/collection/rules", tier="byte")
        self.http_check("GET /api/tasks?view=overview (after rules change; ETag/304)", "GET",
                        "/api/tasks?view=overview", tier="byte", check_etag=True, check_304=True)

        self.record_write("POST /api/library/collection/recompute", "POST",
                          "/api/library/collection/recompute", None, db_keys=("tasks",))
        self.record_write("PUT /api/tasks/task-alpha/collection", "PUT",
                          "/api/tasks/task-alpha/collection", {"manual": "collection"},
                          db_keys=("tasks",))

        fnos_body = {
            "settings": {
                "cron": "10 3 * * *",
                "media_dirs": [str(self.media)],
                "trim_db": str(self.trim_db),
                "trim_img_dir": str(self.root / "fixture" / "img"),
            }
        }
        self.record_write("PUT /api/fnos-bridge/config (response)", "PUT",
                          "/api/fnos-bridge/config", fnos_body, tier="byte", gating=False)

        mapping_body = {"mappings": [{"source_path": "/video", "target_path": "/vol1/video"}]}
        self.record_write(
            "PUT /api/path-mappings", "PUT", "/api/path-mappings", mapping_body, tier="byte",
            gating=True, normalize_obj=normalize_mapping_ids)

        after = self.snapshot_all()
        self.compare_data_json(
            "data/*.json side effects (collection-rules/fnos_bridge/path-mappings)", before, after,
            ["collection-rules.json", "fnos_bridge.json", "path-mappings.json"],
            mapping_ids_for={"path-mappings.json"})
        self.compare_db_delta("tasks.db side effects (all writes)", before, after, "tasks")
        self.compare_unchanged_db("media_index.db unchanged", baseline, after, "media_index")
        self.compare_unchanged_db("fnos_sync_state.db unchanged", baseline, after, "fnos_sync_state")
        self.compare_unchanged_db("trimmedia.db unchanged (read-only)", baseline, after, "trimmedia")


def free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def build_go_binary(repo: Path, work_dir: Path) -> Path:
    go = shutil.which("go")
    if not go:
        names = ["go.exe", "go"] if sys.platform.startswith("win") else ["go"]
        for directory in (Path.home() / "go-sdk" / "go" / "bin",
                          Path.home() / "tools" / "go" / "bin",
                          Path("/usr/local/go/bin")):
            candidate = next((directory / name for name in names if (directory / name).exists()), None)
            if candidate is not None:
                go = str(candidate)
                break
    if not go:
        raise RuntimeError("go not found in PATH; pass --go-binary or install Go 1.22")
    target = work_dir / ("javsp-go" + (".exe" if sys.platform.startswith("win") else ""))
    print(f"Building Go binary: {go} -> {target}", file=sys.stderr)
    subprocess.run([go, "build", "-o", str(target), "."], cwd=repo / "go", check=True)
    return target


def seed_fixture(root: Path, repo: Path, python: str):
    fixture = root / "fixture"
    if fixture.exists():
        shutil.rmtree(fixture)
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(("JAVSP_", "PYTHONPATH"))}
    env["PYTHONUTF8"] = "1"
    result = subprocess.run(
        [python, "-c", SEED_SOURCE, str(fixture), str(repo)],
        cwd=repo, env=env, capture_output=True, text=True, timeout=180)
    if result.returncode != 0:
        raise RuntimeError(f"fixture seed failed:\n{result.stdout}\n{result.stderr}")
    payload = json.loads(result.stdout.strip().splitlines()[-1])
    return fixture, Path(payload["media"]), Path(payload["trim_db"])


def main(argv=None) -> int:
    try:
        import PIL  # noqa: F401 - required by both fixture seeding and image decodes
    except ImportError:
        print("shadow_compare.py requires Pillow in the running Python interpreter; "
              "install requirements.txt or launch with the project's Python.", file=sys.stderr)
        return 2
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--repo-root", type=Path, default=ROOT)
    parser.add_argument("--go-binary", type=Path, default=None,
                        help="prebuilt Go binary; otherwise build from go/")
    parser.add_argument("--python", default=sys.executable)
    parser.add_argument("--work-dir", type=Path, default=None,
                        help="keep fixture and logs here (default: temporary directory)")
    parser.add_argument("--keep", action="store_true",
                        help="keep the temporary workspace after the run")
    parser.add_argument("--report", type=Path, default=None,
                        help="write the JSON diff report to this path")
    args = parser.parse_args(argv)
    repo = args.repo_root.resolve()
    if args.work_dir:
        root = args.work_dir.resolve()
        root.mkdir(parents=True, exist_ok=True)
        keep = True
    else:
        root = Path(tempfile.mkdtemp(prefix="javsp-shadow-"))
        keep = args.keep
    report = Report()
    harness = None
    try:
        fixture, media, trim_db = seed_fixture(root, repo, args.python)
        go_binary = args.go_binary.resolve() if args.go_binary else build_go_binary(repo, root)
        harness = Harness(root, repo, go_binary, args.python, media, trim_db, report)
        print(f"Fixture: {fixture}", file=sys.stderr)
        print(f"Go binary: {go_binary}", file=sys.stderr)
        harness.start()
        # Snapshot after both servers are up and their image indexes are ready.
        baseline = harness.snapshot_all()
        harness.baseline = baseline
        harness.run_read_paths()
        harness.image_search_check()
        harness.run_writes(baseline)
        harness.compare_visual_caches()
        harness.stop()
    except BaseException as error:  # noqa: BLE001 - keep logs and report on failure
        report.note(f"harness aborted: {error!r}")
        if harness is not None:
            report.note("go server log tail: " + harness.log_tail(harness.go_log, 2000))
            report.note("python server log tail: " + harness.log_tail(harness.py_log, 2000))
        report.print_summary()
        payload = {
            "tool": "scripts/shadow_compare.py",
            "generated_at": iso_now(),
            "platform": platform.platform(),
            "repo_root": str(repo),
            "go_binary": str(harness.go_binary) if harness else None,
            "notes": report.notes,
            "summary": report.summary(),
            "checks": report.checks,
        }
        if args.report:
            args.report.parent.mkdir(parents=True, exist_ok=True)
            args.report.write_text(dump_json(payload), encoding="utf-8")
        if harness is not None:
            harness.stop()
        if harness is not None and (args.work_dir or keep):
            print(f"Workspace kept: {root}", file=sys.stderr)
        elif not args.work_dir:
            shutil.rmtree(root, ignore_errors=True)
        return 2
    finally:
        if harness is not None:
            harness.stop()

    report.print_summary()
    assert harness is not None
    payload = {
        "tool": "scripts/shadow_compare.py",
        "generated_at": iso_now(),
        "platform": platform.platform(),
        "repo_root": str(repo),
        "go_binary": str(harness.go_binary),
        "work_dir": str(root),
        "notes": report.notes,
        "summary": report.summary(),
        "tiers": {tier: {
            "pass": sum(1 for c in report.checks if c["tier"] == tier and c["status"] == "pass"),
            "fail": sum(1 for c in report.checks if c["tier"] == tier and c["status"] == "fail"),
            "skip": sum(1 for c in report.checks if c["tier"] == tier and c["status"] == "skip"),
        } for tier in TIERS},
        "checks": report.checks,
    }
    if args.report:
        args.report.parent.mkdir(parents=True, exist_ok=True)
        args.report.write_text(dump_json(payload), encoding="utf-8")
        print(f"Report written: {args.report}", file=sys.stderr)
    if not(args.work_dir or keep):
        shutil.rmtree(root, ignore_errors=True)
    else:
        print(f"Workspace kept: {root}", file=sys.stderr)
    return report.exit_code()


if __name__ == "__main__":
    sys.exit(main())