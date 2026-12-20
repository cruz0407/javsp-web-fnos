#!/usr/bin/env python3
"""210 — cold detail / still-slice benchmark (local, isolated fixture).

Reproduces the shape the 卡顿 HAR recorded for one film detail page and
measures it against a freshly seeded media library, on a Go (or Python)
server process started from a clean data dir:

  * cold first screen — fresh process, empty derivative cache, one film page
    fired over a 6-slot connection pool (the browser's HTTP/1.1 per-host
    limit): detail, backdrop, cover thumbnail, preview, preview/status,
    playback and fanart/0..5 at width=320 (the six visible still slices);
  * hot second click — the same URLs again once everything is warm;
  * 304 — conditional revalidation of the same image URLs;
  * second open — the same image URLs with the *other* version string
    (`v` from the list summary vs `v` from the detail payload), which is what
    the HAR showed re-downloading nine identical images per film.

Every request records queue time (waiting for a connection slot), TTFB and
total time, so queueing is reported separately from server time. A status 0
(aborted) request never counts as a success.

The fixture mirrors the HAR's library rows: one succeeded task per film in the
tasks table (payload + summary), a movie folder with video + NFO + poster +
fanart + preview and N extrafanart stills at the requested resolution.

Usage (repository root):
    python scripts/bench_cold_detail.py --films 6 --rounds 3 \
        --go-binary /tmp/javsp-go.exe --report /tmp/cold-detail.json
"""
from __future__ import annotations

import argparse
import contextlib
import http.client
import http.cookiejar
import json
import math
import os
import queue
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

SEED_SOURCE = r'''
import hashlib
import json
import os
import random
import sys
from pathlib import Path

from PIL import Image, ImageDraw

root = Path(sys.argv[1])
repo = Path(sys.argv[2])
films = int(sys.argv[3])
stills = int(sys.argv[4])
width = int(sys.argv[5])
height = int(sys.argv[6])
diverge = int(sys.argv[7])
data = root / "data"
media = root / "media"
if root.exists():
    import shutil as _sh
    _sh.rmtree(root)
data.mkdir(parents=True)
media.mkdir(parents=True)

os.environ["JAVSP_WEB_DATA_DIR"] = str(data)
os.environ["JAVSP_VENDOR_DIR"] = str(repo / "vendor" / "JavSP")
os.environ["JAVSP_FNOS_BRIDGE_ENABLED"] = "0"
os.environ["JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE"] = "0"
os.environ["JAVSP_FNOS_RUN_ON_START"] = "0"
sys.path.insert(0, str(repo))

from javsp_web import media_index, storage, task_store  # noqa: E402

storage.ensure_seed_data()
config_text = (data / "config.yml").read_text(encoding="utf-8").replace("\r\n", "\n")
(data / "config.yml").write_text(config_text, encoding="utf-8")


def photo(path, size, seed, quality=88):
    """Photo-like deterministic JPEG: seeded noise tile + gradients + shapes."""
    rng = random.Random(seed)
    w, h = size
    tile = Image.new("RGB", (128, 128))
    pixels = tile.load()
    base = (rng.randrange(40, 200), rng.randrange(40, 200), rng.randrange(40, 200))
    for y in range(128):
        for x in range(128):
            pixels[x, y] = (
                (base[0] + x * 60 // 128 + rng.randrange(48)) % 256,
                (base[1] + y * 60 // 128 + rng.randrange(48)) % 256,
                (base[2] + (x + y) * 40 // 256 + rng.randrange(48)) % 256,
            )
    image = tile.resize((w, h), Image.BILINEAR)
    draw = ImageDraw.Draw(image)
    for _ in range(6):
        x0, y0 = rng.randrange(w), rng.randrange(h)
        x1, y1 = rng.randrange(w), rng.randrange(h)
        draw.ellipse((min(x0, x1), min(y0, y1), max(x0, x1), max(y0, y1)),
                     fill=(rng.randrange(256), rng.randrange(256), rng.randrange(256)))
    path.parent.mkdir(parents=True, exist_ok=True)
    image.save(path, format="JPEG", quality=quality)


catalog = []
for index in range(films):
    code = f"CD-{index:03d}"
    folder = media / code
    folder.mkdir(parents=True)
    video = folder / f"{code}.mp4"
    rng = random.Random(1000 + index)
    video.write_bytes(bytes(rng.randrange(256) for _ in range(64 * 1024)) * 8)
    (folder / f"{code}.nfo").write_text(
        "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\" ?>\n"
        f"<movie><title>影片 {index}</title><num>{code}</num>"
        f"<uniqueid type=\"num\" default=\"true\">{code}</uniqueid>"
        f"<plot>剧情简介 {index}。</plot><runtime>120</runtime></movie>\n",
        encoding="utf-8")
    photo(folder / "poster.jpg", (600, 900), 2000 + index)
    photo(folder / "fanart.jpg", (1280, 720), 3000 + index)
    photo(folder / "preview.jpg", (1280, 720), 4000 + index)
    still_files = []
    for still in range(stills):
        target = folder / "extrafanart" / f"{still + 1:02d}.jpg"
        photo(target, (width, height), 5000 + index * 64 + still)
        still_files.append(str(target))
    stat = video.stat()
    fingerprint = media_index.fingerprint(video)
    artwork = {"fanart_file": str(folder / "fanart.jpg"),
               "poster_file": str(folder / "poster.jpg"),
               "preview_pics": still_files}
    media_index.save({"path": media_index.key(video), "size": stat.st_size,
                      "mtime_ns": stat.st_mtime_ns, "identity": code,
                      "fingerprint": fingerprint, "nfo": str(folder / f"{code}.nfo"),
                      "artwork": artwork})
    task_id = hashlib.sha256(("cold-detail-" + code).encode()).hexdigest()[:12]
    record = {
        "id": task_id, "status": "succeeded", "task_type": None,
        "input_directory": str(video), "input_files": [str(video)],
        "title": f"影片 {index}", "name": f"影片 {index}",
        "created_at": "2026-11-29T05:36:22.000000+08:00",
        "started_at": "2026-11-29T05:39:20.000000+08:00",
        "finished_at": "2026-11-29T05:39:58.000000+08:00",
        "updated_at": "2026-11-29T05:39:59.000000+08:00",
        "added_at": "2026-11-29T05:39:58.000000+08:00",
        "cover_count": 1, "fanart_count": stills, "return_code": 0,
        "source": "manual", "size_bytes": stat.st_size,
        "file_name": video.name, "progress": {
            "metadata": {"dvdid": code, "title": f"影片 {index}"},
            "output": {"save_dir": str(folder), "poster_file": str(folder / "poster.jpg"),
                       "fanart_file": str(folder / "fanart.jpg")},
            "images": {"cover_done": 1, "fanart_done": stills},
        },
        "image_output": {"save_dir": str(folder), "poster_file": str(folder / "poster.jpg"),
                         "fanart_file": str(folder / "fanart.jpg")},
        "artwork_override": {"cover": [str(folder / "poster.jpg")]},
    }
    task_store.upsert(record)
    catalog.append({"id": task_id, "code": code, "folder": str(folder),
                    "stills": len(still_files), "video": str(video),
                    "fanart_count": stills})

# Production shape of the list/detail version flip: the overview merges every
# library_films row of the same film group and reports the newest `updated_at`
# (library._merge_times), while the detail reads the card's own row/payload.
# A sibling task row (a preview/repair child task: same folder, newer stamp)
# therefore makes the list newer than the detail for the same film id.
bumped = []
if diverge > 0:
    sibling_stamp = "2026-12-12T18:16:31.000000+08:00"
    for entry in catalog[:diverge]:
        sibling_id = hashlib.sha256(("sibling-" + entry["id"]).encode()).hexdigest()[:12]
        sibling = {
            "id": sibling_id, "status": "succeeded", "task_type": "preview",
            "input_directory": entry["video"], "input_files": [entry["video"]],
            "title": f"预览 {entry['code']}", "name": f"预览 {entry['code']}",
            "created_at": "2026-12-12T18:16:00.000000+08:00",
            "started_at": "2026-12-12T18:16:10.000000+08:00",
            "finished_at": "2026-12-12T18:16:30.000000+08:00",
            "updated_at": sibling_stamp,
            "cover_count": 0, "fanart_count": 0, "return_code": 0, "source": "manual",
            "progress": {"output": {"save_dir": entry["folder"]}},
        }
        task_store.upsert(sibling)
        bumped.append(sibling_id)

with task_store.connection() as db:
    db.execute("INSERT OR IGNORE INTO task_store_meta VALUES('cold_detail_fixture','1')")

print(json.dumps({"root": str(root), "media": str(media), "films": catalog,
                  "bumped": bumped}, ensure_ascii=False))
'''


# ---------------------------------------------------------------------------
# timing helpers
# ---------------------------------------------------------------------------

def percentile(values, p):
    ordered = sorted(values)
    if not ordered:
        return 0.0
    rank = max(0, min(len(ordered) - 1, math.ceil(p / 100 * len(ordered)) - 1))
    return ordered[rank]


def stats(values):
    if not values:
        return {"n": 0}
    return {"n": len(values), "p50": round(percentile(values, 50), 1),
            "p95": round(percentile(values, 95), 1), "max": round(max(values), 1),
            "mean": round(sum(values) / len(values), 1)}


def process_cpu_ms(pid):
    """Total CPU time (user+kernel) of a process, in ms.

    The audit host runs other work, so wall clock alone cannot attribute a
    change to this build; the server's own CPU time can.
    """
    if pid is None:
        return None
    try:
        if os.name == "nt":
            import ctypes
            from ctypes import wintypes

            kernel32 = ctypes.windll.kernel32
            handle = kernel32.OpenProcess(0x1000, False, pid)  # PROCESS_QUERY_LIMITED_INFORMATION
            if not handle:
                return None
            try:
                creation = wintypes.FILETIME()
                exit_time = wintypes.FILETIME()
                kernel = wintypes.FILETIME()
                user = wintypes.FILETIME()
                if not kernel32.GetProcessTimes(handle, ctypes.byref(creation), ctypes.byref(exit_time),
                                                ctypes.byref(kernel), ctypes.byref(user)):
                    return None
                def to_100ns(ft):
                    return (ft.dwHighDateTime << 32) | ft.dwLowDateTime

                return (to_100ns(kernel) + to_100ns(user)) / 10000.0
            finally:
                kernel32.CloseHandle(handle)
        stat = Path(f"/proc/{pid}/stat").read_text(encoding="utf-8").split()
        ticks = int(stat[13]) + int(stat[14])
        return ticks * 1000.0 / os.sysconf("SC_CLK_TCK")
    except Exception:  # noqa: BLE001 - measurement aid only
        return None


def pin_process_to_cores(pid, cores):
    """Pin a process (and its threads) to the top `cores` logical CPUs.

    The audit host runs other work at the same time; pinning the measured
    process to a defined core set keeps the A/B comparable. Returns the affinity
    mask that was applied, or None when pinning is unsupported.
    """
    if not cores or pid is None:
        return None
    try:
        if os.name == "nt":
            import ctypes

            kernel32 = ctypes.windll.kernel32
            total = int(os.cpu_count() or 0)
            if total <= 0:
                return None
            wanted = max(1, min(int(cores), total))
            mask = ((1 << wanted) - 1) << (total - wanted)
            handle = kernel32.OpenProcess(0x0200, False, pid)  # PROCESS_SET_INFORMATION
            if not handle:
                return None
            try:
                if not kernel32.SetProcessAffinityMask(handle, ctypes.c_size_t(mask)):
                    return None
                return mask
            finally:
                kernel32.CloseHandle(handle)
        allowed = sorted(os.sched_getaffinity(0))
        if not allowed:
            return None
        wanted = max(1, min(int(cores), len(allowed)))
        chosen = set(allowed[-wanted:])
        os.sched_setaffinity(pid, chosen)
        return sorted(chosen)
    except Exception:  # noqa: BLE001 - measurement aid only
        return None


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


# ---------------------------------------------------------------------------
# HTTP client with an emulated browser connection pool
# ---------------------------------------------------------------------------

class Reply:
    __slots__ = ("status", "headers", "body", "queue_ms", "ttfb_ms", "total_ms", "error")

    def __init__(self):
        self.status = 0
        self.headers = {}
        self.body = b""
        self.queue_ms = 0.0
        self.ttfb_ms = 0.0
        self.total_ms = 0.0
        self.error = ""


class Pool:
    """N-slot per-host connection pool (browser HTTP/1.1 limit = 6)."""

    def __init__(self, port, cookie, slots=6):
        self.port = port
        self.cookie = cookie
        self.slots = slots
        self.lock = threading.Lock()
        self.inflight = 0
        self.peak = 0

    def _request(self, path, headers) -> Reply:
        reply = Reply()
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=60)
        try:
            request_headers = {"Cookie": self.cookie, "Accept": "*/*"}
            request_headers.update(headers or {})
            started = time.perf_counter()
            conn.request("GET", path, headers=request_headers)
            response = conn.getresponse()
            reply.ttfb_ms = (time.perf_counter() - started) * 1000
            reply.status = response.status
            reply.headers = {k.lower(): v for k, v in response.getheaders()}
            reply.body = response.read()
            reply.total_ms = (time.perf_counter() - started) * 1000
        except Exception as error:  # noqa: BLE001 - an aborted request is not a success
            reply.error = repr(error)
            reply.status = 0
        finally:
            with contextlib.suppress(Exception):
                conn.close()
        return reply

    def run(self, requests, slots=None, slice_limit=0):
        """Fire (label, path, headers) items through `slots` workers.

        Requests enter the queue in list order and each slot takes the next one
        as soon as it is free, so `queue_ms` is the browser's `blocked` phase.
        `slice_limit` additionally caps how many still-slice requests (labels
        starting with "fanart") may be in flight at once — the 210 frontend
        scheduling candidate.
        """
        slots = slots or self.slots
        slice_slots = threading.Semaphore(slice_limit) if slice_limit else None
        pending: queue.Queue = queue.Queue()
        for item in requests:
            pending.put(item)
        results = {}

        def worker():
            while True:
                try:
                    label, path, headers = pending.get_nowait()
                except queue.Empty:
                    return
                gated = slice_slots is not None and label.startswith("fanart")
                if gated and slice_slots is not None:
                    slice_slots.acquire()
                enqueued = time.perf_counter()
                with self.lock:
                    self.inflight += 1
                    self.peak = max(self.peak, self.inflight)
                reply = self._request(path, headers)
                reply.queue_ms = (time.perf_counter() - enqueued) * 1000 - reply.total_ms
                with self.lock:
                    self.inflight -= 1
                results[label] = reply
                if gated and slice_slots is not None:
                    slice_slots.release()

        threads = [threading.Thread(target=worker) for _ in range(min(slots, max(1, len(requests))))]
        started = time.perf_counter()
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join()
        wall = (time.perf_counter() - started) * 1000
        return results, wall


def login(port):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=30)
    body = json.dumps({"username": "admin", "password": "admin"}).encode()
    conn.request("POST", "/api/auth/login", body=body, headers={"Content-Type": "application/json"})
    response = conn.getresponse()
    response.read()
    cookie = ""
    for key, value in response.getheaders():
        if key.lower() == "set-cookie":
            cookie = value.split(";", 1)[0]
    conn.close()
    return response.status, cookie


def get_json(port, cookie, path):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=60)
    conn.request("GET", path, headers={"Cookie": cookie})
    response = conn.getresponse()
    payload = response.read()
    status = response.status
    headers = {k.lower(): v for k, v in response.getheaders()}
    conn.close()
    return status, headers, payload


# ---------------------------------------------------------------------------
# fixture + server
# ---------------------------------------------------------------------------

class Bench:
    def __init__(self, args):
        self.args = args
        self.root = Path(args.work or tempfile.mkdtemp(prefix="cold-detail-"))
        self.manifest = None
        self.go_binary = Path(args.go_binary) if args.go_binary else None
        self.proc = None
        self.log = None
        self.port = 0
        self.cookie = ""
        self.version = (ROOT / "VERSION").read_text(encoding="utf-8").strip()

    # -- fixture -----------------------------------------------------------
    def seed(self):
        fixture = self.root / "fixture"
        manifest = fixture / "bench-manifest.json"
        if self.args.reuse and manifest.is_file():
            self.manifest = json.loads(manifest.read_text(encoding="utf-8"))
            return self.manifest
        env = {k: v for k, v in os.environ.items() if not k.startswith(("JAVSP_", "PYTHONPATH"))}
        env["PYTHONUTF8"] = "1"
        started = time.perf_counter()
        result = subprocess.run(
            [sys.executable, "-c", SEED_SOURCE, str(fixture), str(ROOT),
             str(self.args.films), str(self.args.stills), str(self.args.width),
             str(self.args.height), str(self.args.diverge)],
            cwd=ROOT, env=env, capture_output=True, text=True, timeout=1800)
        if result.returncode != 0:
            raise RuntimeError(f"fixture seed failed:\n{result.stdout}\n{result.stderr}")
        payload = json.loads(result.stdout.strip().splitlines()[-1])
        fixture.mkdir(parents=True, exist_ok=True)
        manifest.write_text(json.dumps(payload, ensure_ascii=False), encoding="utf-8")
        self.manifest = payload
        print(f"[seed] {len(payload['films'])} films x {self.args.stills} stills "
              f"{self.args.width}x{self.args.height} in {time.perf_counter() - started:.1f}s",
              flush=True)
        return payload

    # -- server ------------------------------------------------------------
    def start(self, side="go"):
        data = self.root / f"{side}-data"
        if data.exists():
            shutil.rmtree(data)
        shutil.copytree(self.root / "fixture" / "data", data)
        self.port = free_port()
        base_env = {k: v for k, v in os.environ.items() if not k.startswith(("JAVSP_", "PYTHONPATH"))}
        env = dict(base_env)
        env.update({
            "JAVSP_WEB_DATA_DIR": str(data),
            "JAVSP_WEB_PORT": str(self.port),
            "JAVSP_WEB_HOST": "127.0.0.1",
            "JAVSP_VENDOR_DIR": str(ROOT / "vendor" / "JavSP"),
            "JAVSP_FNOS_BRIDGE_ENABLED": "0",
            "JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE": "0",
            "JAVSP_FNOS_RUN_ON_START": "0",
            "JAVSP_WEB_DOCKER": "0",
            "PYTHONUTF8": "1",
        })
        if self.args.gomaxprocs:
            env["GOMAXPROCS"] = str(self.args.gomaxprocs)
        self.log = (self.root / f"{side}-server.log").open("wb")
        if side == "go":
            if self.go_binary is None:
                raise RuntimeError("--go-binary is required for the Go stack")
            command = [str(self.go_binary), "-data-dir", str(data),
                       "-web-dir", str(ROOT / "javsp_web" / "web"),
                       "-vendor-dir", str(ROOT / "vendor" / "JavSP"),
                       "-novnc-dir", str(self.root / "novnc"),
                       "-version", self.version, "-no-scheduler", "-no-task-workers"]
        else:
            command = [sys.executable, "-m", "uvicorn", "javsp_web.server:app",
                       "--host", "127.0.0.1", "--port", str(self.port)]
        self.proc = subprocess.Popen(command, cwd=ROOT, env=env, stdout=self.log,
                                     stderr=subprocess.STDOUT)
        self.affinity_mask = pin_process_to_cores(self.proc.pid, getattr(self.args, "cores", 0))
        deadline = time.monotonic() + 60
        while True:
            try:
                status, _, _ = get_json(self.port, "", "/health")
                if status == 200:
                    break
            except OSError:
                pass
            if time.monotonic() > deadline:
                raise RuntimeError(f"{side} server did not become healthy")
            time.sleep(0.1)
        status, self.cookie = login(self.port)
        if status != 200:
            raise RuntimeError(f"{side} login failed: {status}")
        if self.args.wait_index:
            deadline = time.monotonic() + 600
            while True:
                status, _, payload = get_json(self.port, self.cookie, "/api/image-search/status")
                try:
                    state = json.loads(payload)
                except ValueError:
                    state = {}
                if status == 200 and state.get("ready"):
                    break
                if time.monotonic() > deadline:
                    raise RuntimeError("image index did not become ready")
                time.sleep(0.25)
        return self

    def stop(self):
        if self.proc and self.proc.poll() is None:
            self.proc.terminate()
            try:
                self.proc.wait(timeout=8)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait(timeout=5)
        if self.log:
            self.log.close()
        self.proc = None


# ---------------------------------------------------------------------------
# scenarios
# ---------------------------------------------------------------------------

def page_requests(film, v_param):
    """One film detail page's request list, in the order the browser issues it."""
    base = f"/api/tasks/{film['id']}"
    version = urllib.parse.quote(v_param or "")

    def url(path, **params):
        query = "&".join(f"{key}={value}" for key, value in params.items())
        return f"{path}?{query}"

    requests = [
        ("detail", base, None),
        ("backdrop", url(f"{base}/backdrop", width=768, v=version), None),
        ("cover", url(f"{base}/cover/0", thumbnail="true", v=version), None),
        ("preview", url(f"{base}/preview", v=f"{version}-0"), None),
        ("preview_status", f"{base}/preview/status", None),
        ("playback", f"{base}/playback", None),
    ]
    for index in range(6):
        requests.append((f"fanart{index}",
                         url(f"{base}/fanart/{index}", width=320, v=version), None))
    return requests


def summarize(results, wall):
    routes = {}
    for label, reply in results.items():
        key = "fanart" if label.startswith("fanart") else label
        routes.setdefault(key, []).append(reply)
    out = {"wall_ms": round(wall, 1), "routes": {}}
    for key, replies in routes.items():
        out["routes"][key] = {
            "status": sorted({r.status for r in replies}),
            "queue": stats([r.queue_ms for r in replies]),
            "ttfb": stats([r.ttfb_ms for r in replies]),
            "total": stats([r.total_ms for r in replies]),
            "bytes": sum(len(r.body) for r in replies),
        }
    all_replies = list(results.values())
    out["all"] = {
        "status": sorted({r.status for r in all_replies}),
        "ttfb": stats([r.ttfb_ms for r in all_replies]),
        "total": stats([r.total_ms for r in all_replies]),
        "queue": stats([r.queue_ms for r in all_replies]),
    }
    return out


# Detail-page scheduling policies. "all" is today's behaviour: twelve requests
# enter the 6-slot browser pool at once in DOM order. "priority" is the 210
# candidate: detail + first-screen images (backdrop, poster) first, then the
# below-the-fold still slices two at a time, so the detail fetch and the hero
# are never queued behind six slice decodes.
FIRST_SCREEN = ("detail", "backdrop", "cover", "preview", "preview_status", "playback")
SLICE_LIMIT = 2


def measure_page(pool, film, v_param, slots, tag, sched="all"):
    requests = page_requests(film, v_param)
    if sched == "all":
        results, wall = pool.run(requests, slots=slots)
    else:
        # Same request order and the same 6 browser connections, but the still
        # slices are admitted two at a time (FilmStills' admission queue).
        results, wall = pool.run(requests, slots=slots, slice_limit=SLICE_LIMIT)
    summary = summarize(results, wall)
    summary["tag"] = tag
    summary["sched"] = sched
    return summary, results


def run_bench(args):
    bench = Bench(args)
    manifest = bench.seed()
    films = manifest["films"]
    report = {"scenario": "cold-detail", "films": len(films), "stills": args.stills,
              "sched": args.sched, "diverge": args.diverge,
              "cores": args.cores, "affinity_mask": getattr(bench, "affinity_mask", None),
              "still_size": [args.width, args.height], "slots": args.slots,
              "gomaxprocs": args.gomaxprocs or "default", "rounds": [], "sides": {}}

    sides = ["go"] if args.side == "go" else (["py"] if args.side == "py" else ["go", "py"])
    for side in sides:
        bench.start(side)
        pool = Pool(bench.port, bench.cookie, slots=args.slots)
        side_report = {"cold": [], "hot": [], "revalidate": [], "second_open": [],
                       "overview_poll": [], "list": []}
        list_path = "/api/tasks?view=overview&limit=12&offset=0&sort=added_at&direction=desc"
        started = time.perf_counter()
        status, list_headers, body = get_json(bench.port, bench.cookie, list_path)
        side_report["list"].append({"status": status, "total_ms": round((time.perf_counter() - started) * 1000, 1)})
        list_items = {}
        list_etag = list_headers.get("etag", "")
        if status == 200:
            for entry in json.loads(body).get("items", []):
                if entry.get("id"):
                    list_items[entry["id"]] = entry
        for round_index, film in enumerate(films[:args.rounds]):
            list_version = (list_items.get(film["id"]) or {}).get("updated_at", "")
            # cold film page + the overview poll that runs while it loads
            poll_done = threading.Event()
            poll_replies = []

            def poll_loop(done=poll_done, replies=poll_replies, path=list_path,
                          etag=list_etag, cookie=bench.cookie, port=bench.port):
                while not done.is_set():
                    started = time.perf_counter()
                    reply = Reply()
                    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=60)
                    try:
                        conn.request("GET", path, headers={
                            "Cookie": cookie, "If-None-Match": etag} if etag else {"Cookie": cookie})
                        response = conn.getresponse()
                        reply.ttfb_ms = (time.perf_counter() - started) * 1000
                        reply.status = response.status
                        reply.headers = {k.lower(): v for k, v in response.getheaders()}
                        reply.body = response.read()
                        reply.total_ms = (time.perf_counter() - started) * 1000
                    except Exception as error:  # noqa: BLE001
                        reply.error = repr(error)
                    finally:
                        with contextlib.suppress(Exception):
                            conn.close()
                    replies.append(reply)
                    time.sleep(0.4)

            monitor = threading.Thread(target=poll_loop, daemon=True)
            if round_index == 0:
                monitor.start()
            server_pid = bench.proc.pid if bench.proc is not None else None
            cpu_before = process_cpu_ms(server_pid)
            cold, cold_results = measure_page(pool, film, list_version, args.slots,
                                              f"cold-{round_index}", sched=args.sched)
            cpu_after = process_cpu_ms(server_pid)
            cold["server_cpu_ms"] = (None if cpu_before is None or cpu_after is None
                                     else round(cpu_after - cpu_before, 1))
            poll_done.set()
            if round_index == 0:
                monitor.join(timeout=5)
                side_report["overview_poll"].append({
                    "during": "cold", "n": len(poll_replies),
                    "status": sorted({r.status for r in poll_replies}),
                    "ttfb": stats([r.ttfb_ms for r in poll_replies]),
                })
            side_report["cold"].append(cold)
            detail_version = ""
            detail_reply = cold_results.get("detail")
            if detail_reply is not None and detail_reply.status == 200:
                with contextlib.suppress(ValueError):
                    detail_version = json.loads(detail_reply.body).get("updated_at", "")
            side_report.setdefault("versions", []).append({
                "film": film["code"], "list": list_version, "detail": detail_version,
                "agree": list_version == detail_version,
            })
            hot, hot_results = measure_page(pool, film, list_version, args.slots,
                                            f"hot-{round_index}", sched=args.sched)
            side_report["hot"].append(hot)
            conditional = []
            for label, path, _ in page_requests(film, list_version):
                if label in ("detail", "preview_status", "playback"):
                    continue
                etag = hot_results[label].headers.get("etag", "")
                conditional.append((label, path, {"If-None-Match": etag}))
            revalidated, wall = pool.run(conditional, slots=args.slots)
            side_report["revalidate"].append(summarize(revalidated, wall))
            # second open: same images, the detail payload's version string
            if detail_version and detail_version != list_version:
                flipped, _ = measure_page(pool, film, detail_version, args.slots,
                                          f"flip-{round_index}", sched=args.sched)
                side_report["second_open"].append(flipped)
        bench.stop()
        report["sides"][side] = side_report
    return report, bench


def render(report):
    lines = ["", "== 210 cold-detail benchmark ==",
             f"films={report['films']} stills={report['stills']} size={report['still_size']} "
             f"slots={report['slots']} gomaxprocs={report['gomaxprocs']}"]
    for side, data in report["sides"].items():
        lines.append(f"-- {side} --")
        versions = data.get("versions", [])
        disagree = [v for v in versions if not v["agree"]]
        lines.append(f"   version agree: {len(versions) - len(disagree)}/{len(versions)}"
                     f" disagree={len(disagree)}")
        for entry in data.get("list", []):
            lines.append(f"   list: status={entry['status']} {entry['total_ms']}ms")
        for entry in data.get("overview_poll", []):
            ttfb = entry["ttfb"]
            lines.append(f"   overview poll during {entry['during']}: n={entry['n']} status={entry['status']} "
                         f"ttfb p50={ttfb.get('p50')} p95={ttfb.get('p95')}")
        for name in ("cold", "hot", "revalidate", "second_open"):
            entries = data.get(name) or []
            if not entries:
                lines.append(f"   {name}: (no divergent version in this run)")
                continue
            walls = [e["wall_ms"] for e in entries]
            ttfbs, detail_ttfb, fanart_total = [], [], []
            statuses = set()
            duplicate_bytes = 0
            for e in entries:
                statuses.update(e["all"]["status"])
                for route, payload in e["routes"].items():
                    ttfbs.extend([payload["ttfb"].get("p50", 0)])
                    if route == "detail":
                        detail_ttfb.append(payload["ttfb"]["p50"])
                    if route == "fanart":
                        fanart_total.append(payload["total"].get("p95", 0))
                    duplicate_bytes += payload["bytes"]
            cpu = [e["server_cpu_ms"] for e in entries if e.get("server_cpu_ms") is not None]
            cpu_note = f"| server cpu p50={percentile(cpu, 50):.1f} p95={percentile(cpu, 95):.1f} " if cpu else ""
            lines.append(f"   {name}: wall p50={percentile(walls, 50):.1f} p95={percentile(walls, 95):.1f} {cpu_note}"
                         f"| detail ttfb p50={percentile(detail_ttfb, 50):.1f} "
                         f"p95={percentile(detail_ttfb, 95):.1f} "
                         f"| fanart total p95={percentile(fanart_total, 95):.1f} "
                         f"| status={sorted(statuses)} bytes={duplicate_bytes}")
    return "\n".join(lines)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--films", type=int, default=6)
    parser.add_argument("--rounds", type=int, default=3, help="films measured per scenario")
    parser.add_argument("--stills", type=int, default=12)
    parser.add_argument("--width", type=int, default=1280)
    parser.add_argument("--height", type=int, default=720)
    parser.add_argument("--slots", type=int, default=6, help="simulated browser connections")
    parser.add_argument("--sched", choices=("all", "priority"), default="all",
                        help="detail-page request scheduling policy under test")
    parser.add_argument("--diverge", type=int, default=0,
                        help="films whose list summary updated_at is newer than the detail payload")
    parser.add_argument("--go-binary", default="")
    parser.add_argument("--side", choices=("go", "py", "both"), default="go")
    parser.add_argument("--gomaxprocs", type=int, default=0)
    parser.add_argument("--work", default="", help="fixture/work directory (reused with --reuse)")
    parser.add_argument("--reuse", action="store_true")
    parser.add_argument("--keep-work", action="store_true")
    parser.add_argument("--cores", type=int, default=0,
                        help="pin the measured server process to the top N logical CPUs (0 = off)")
    parser.add_argument("--wait-index", action="store_true", default=True)
    parser.add_argument("--no-wait-index", dest="wait_index", action="store_false")
    parser.add_argument("--report", default="")
    args = parser.parse_args(argv)

    report, bench = run_bench(args)
    print(render(report))
    if args.report:
        Path(args.report).write_text(json.dumps(report, ensure_ascii=False, indent=2), encoding="utf-8")
        print(f"\nreport: {args.report}")
    if not args.keep_work and not args.work:
        shutil.rmtree(bench.root, ignore_errors=True)
    return 0


if __name__ == "__main__":
    sys.exit(main())
