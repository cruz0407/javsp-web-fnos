#!/usr/bin/env python3
"""Half-Go phase 2 — file-page source separation benchmark (isolated fixture).

Why this script exists
----------------------
The field cgroup showed file=567.52 MiB (active_file=554.13) on a 305-film
library. That proves file pages dominate, not which files caused them. This
harness measures each source stage separately with a fresh server process and
a fresh copy of the app data directory:

    startup         empty start on a prebuilt index (no user requests)
    list            GET /api/tasks?view=overview only
    browse30        open 30 different detail pages (+ first-screen images,
                    exactly like the browser: detail, backdrop 768, cover
                    thumb, preview, preview/status, playback, fanart 0..5)
    browse30_warm   restart a new process on the SAME data copy (warm app
                    cache, cold process)
    index           fresh data WITHOUT image-search.sqlite3 -> full scan
    preview         generate preview.jpg for 2 real test videos (ffmpeg)

Every stage gets its own data copy; the synthetic media tree is read-only and
shared (like 209). On Linux the script drops ONLY the synthetic fixture's own
page cache with posix_fadvise(POSIX_FADV_DONTNEED) before each stage (allowed
private one-off synthetic files; never real media, never global drop_caches).
That is opt-out via --no-drop-fixture-cache.

Two distinct measurements are reported and never conflated:

  * file pages (Linux cgroup v2 only): /sys/fs/cgroup/memory.current and
    memory.stat (anon/file/kernel/active_file/inactive_file/shmem). On Windows
    these stay null, because Windows has no cgroup file accounting here.
  * logical read accounting (both platforms): Go's opt-in readtrace endpoint
    (/debug/readstats, categories) plus process-tree read syscall counters
    (Linux /proc/<pid>/io rchar/syscr; Windows GetProcessIoCounters, verified
    cache-inclusive). These count read calls/bytes, NOT resident pages.

For true per-stage file-page attribution run one stage inside one isolated
container/cgroup (`--stages browse30`); `--all` (default) also works and
fadvise-drops the synthetic fixture between stages, but file pages from process
memory (anon) and kernel stay charged to the same cgroup.

Usage (repo root):
  python scripts/bench_halfgo_filepages.py --seed-only \
      --work /tmp/halfgo2 --films 30 --stills 12
  python scripts/bench_halfgo_filepages.py --work /tmp/halfgo2 \
      --go-binary /tmp/javsp-go.exe \
      --stages startup,list,browse30,browse30_warm,index,preview \
      --idle-seconds 60 --json /tmp/halfgo2/run.json --report /tmp/halfgo2/run.md
  python scripts/bench_halfgo_filepages.py --self-test

Linux/container (full 10-minute idle, cgroup v2):
  python3 scripts/bench_halfgo_filepages.py --work /work --films 30 --stills 12 \
      --go-binary /tmp/javsp-go --stages startup,list,browse30,browse30_warm,index,preview \
      --idle-seconds 600 --json /work/run.json --report /work/run.md
"""
from __future__ import annotations

import argparse
import contextlib
import http.client
import json
import math
import os
import shutil
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
import urllib.parse
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

SEED_SOURCE = r'''
import hashlib
import json
import os
import random
import shutil
import subprocess
import sys
from pathlib import Path

from PIL import Image, ImageDraw

root = Path(sys.argv[1])          # fixture root
repo = Path(sys.argv[2])
films = int(sys.argv[3])
stills = int(sys.argv[4])
width = int(sys.argv[5])
height = int(sys.argv[6])
ffmpeg = sys.argv[7]

if root.exists():
    shutil.rmtree(root)
data = root / "data"
media = root / "media"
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
config = data / "config.yml"
config.write_text(config.read_text(encoding="utf-8").replace("\r\n", "\n"), encoding="utf-8")


def photo(path, size, seed, quality=86):
    """Fast deterministic photo-like JPEG (noise tile resized + shapes)."""
    rng = random.Random(seed)
    w, h = size
    tile = Image.frombytes("RGB", (96, 96), rng.randbytes(96 * 96 * 3))
    image = tile.resize((w, h), Image.BICUBIC)
    draw = ImageDraw.Draw(image)
    base = (rng.randrange(30, 220), rng.randrange(30, 220), rng.randrange(30, 220))
    image = Image.blend(image, Image.new("RGB", (w, h), base), 0.35)
    draw = ImageDraw.Draw(image)
    for _ in range(4):
        x0, y0 = rng.randrange(w), rng.randrange(h)
        x1, y1 = rng.randrange(w), rng.randrange(h)
        draw.ellipse((min(x0, x1), min(y0, y1), max(x0, x1), max(y0, y1)),
                     fill=(rng.randrange(256), rng.randrange(256), rng.randrange(256)))
    path.parent.mkdir(parents=True, exist_ok=True)
    image.save(path, format="JPEG", quality=quality)


catalog = []
for index in range(films):
    code = f"FP-{index:03d}"
    folder = media / code
    folder.mkdir(parents=True)
    video = folder / f"{code}.mp4"
    if index < 2:
        # real playable video so preview generation runs real ffmpeg
        subprocess.run([ffmpeg, "-loglevel", "error", "-y", "-f", "lavfi",
                        "-i", f"testsrc=size=320x240:rate=24:duration=6",
                        "-pix_fmt", "yuv420p", str(video)], check=True)
    else:
        rng = random.Random(1000 + index)
        video.write_bytes(bytes(rng.randrange(256) for _ in range(64 * 1024)) * 8)
    (folder / f"{code}.nfo").write_text(
        '<?xml version="1.0" encoding="UTF-8" standalone="yes" ?>\n'
        f'<movie><title>Film {index}</title><num>{code}</num>'
        f'<uniqueid type="num" default="true">{code}</uniqueid>'
        f'<plot>plot {index}</plot><runtime>120</runtime></movie>\n', encoding="utf-8")
    photo(folder / "poster.jpg", (600, 900), 2000 + index)
    photo(folder / "fanart.jpg", (1280, 720), 3000 + index)
    if index >= 2:
        photo(folder / "preview.jpg", (1280, 720), 4000 + index)
    still_files = []
    for still in range(stills):
        target = folder / "extrafanart" / f"{still + 1:02d}.jpg"
        # every third film carries one byte-identical duplicate to exercise dedup
        if index % 3 == 0 and still == stills - 1 and still > 0:
            shutil.copyfile(folder / "extrafanart" / f"{still:02d}.jpg", target)
        else:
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
    task_id = hashlib.sha256(("filepages-" + code).encode()).hexdigest()[:12]
    record = {
        "id": task_id, "status": "succeeded", "task_type": None,
        "input_directory": str(video), "input_files": [str(video)],
        "title": f"Film {index}", "name": f"Film {index}",
        "created_at": "2026-11-29T05:36:22.000000+08:00",
        "started_at": "2026-11-29T05:39:20.000000+08:00",
        "finished_at": "2026-11-29T05:39:58.000000+08:00",
        "updated_at": "2026-11-29T05:39:59.000000+08:00",
        "added_at": "2026-11-29T05:39:58.000000+08:00",
        "cover_count": 1, "fanart_count": stills, "return_code": 0,
        "source": "manual", "size_bytes": stat.st_size,
        "file_name": video.name, "progress": {
            "metadata": {"dvdid": code, "title": f"Film {index}"},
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
                    "video": str(video), "stills": len(still_files),
                    "has_preview": index >= 2})

total_media = sum(p.stat().st_size for p in media.rglob("*") if p.is_file())
print(json.dumps({"root": str(root), "media": str(media), "films": catalog,
                  "total_media_bytes": total_media}, ensure_ascii=False))
'''


# ---------------------------------------------------------------------------
# small helpers
# ---------------------------------------------------------------------------

def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def pct(values, p):
    ordered = sorted(values)
    if not ordered:
        return None
    rank = max(0, min(len(ordered) - 1, math.ceil(p / 100 * len(ordered)) - 1))
    return round(ordered[rank], 2)


def summarize_times(values):
    if not values:
        return {"n": 0}
    return {"n": len(values), "p50_ms": pct(values, 50), "p95_ms": pct(values, 95),
            "max_ms": round(max(values), 2)}


def http_request(port, method, path, cookie="", body=None, timeout=30):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=timeout)
    headers = {"Accept": "application/json"}
    if cookie:
        headers["Cookie"] = cookie
    payload = None
    if body is not None:
        payload = json.dumps(body).encode("utf-8")
        headers["Content-Type"] = "application/json"
    started = time.perf_counter()
    try:
        conn.request(method, path, body=payload, headers=headers)
        resp = conn.getresponse()
        raw = resp.read()
        elapsed = (time.perf_counter() - started) * 1000
        set_cookie = resp.getheader("Set-Cookie", "")
        return resp.status, raw, dict(resp.getheaders()), set_cookie, elapsed
    except Exception as error:  # noqa: BLE001 - reported as status 0
        elapsed = (time.perf_counter() - started) * 1000
        return 0, b"", {}, "", elapsed
    finally:
        conn.close()


def login(port):
    status, raw, _headers, cookie, elapsed = http_request(
        port, "POST", "/api/auth/login", body={"username": "admin", "password": "admin"})
    if status != 200:
        raise RuntimeError(f"login failed: status={status} body={raw[:200]!r}")
    if not cookie:
        raise RuntimeError("login returned no Set-Cookie")
    return cookie.split(";", 1)[0], elapsed


# ---------------------------------------------------------------------------
# process / cgroup / io sampling
# ---------------------------------------------------------------------------

class ProcessSampler:
    """Logical read counters for the server process tree (NOT file pages)."""

    def __init__(self, pid):
        self.root = pid
        self.child_seen = {}     # pid -> last (syscr, rchar, read_bytes, write_bytes)
        self.child_totals = {"ops": 0, "chars": 0, "disk_bytes": 0}
        self.is_windows = os.name == "nt"
        self.psutil = None
        if self.is_windows:
            try:
                import psutil
                self.psutil = psutil
            except ImportError:
                self.psutil = None
        self.mode = "windows_getprocessiocounters" if self.psutil else "none"

    def _read_proc_io(self, pid):
        try:
            with open(f"/proc/{pid}/io", "r", encoding="ascii") as handle:
                values = {}
                for line in handle:
                    key, _, raw = line.partition(":")
                    try:
                        values[key.strip()] = int(raw.strip())
                    except ValueError:
                        values[key.strip()] = 0
            return {
                "ops": values.get("syscr", 0),
                "chars": values.get("rchar", 0),
                "disk_bytes": values.get("read_bytes", 0),
                "write_chars": values.get("wchar", 0),
                "write_disk_bytes": values.get("write_bytes", 0),
            }
        except OSError:
            return None

    def _windows_io(self, proc):
        try:
            c = proc.io_counters()
            return {"ops": c.read_count, "chars": c.read_bytes, "disk_bytes": 0,
                    "write_chars": c.write_bytes, "write_disk_bytes": 0}
        except Exception:  # noqa: BLE001
            return None

    def _pids(self):
        if self.is_windows:
            if self.psutil is None:
                return [self.root]
            try:
                proc = self.psutil.Process(self.root)
                return [self.root] + [p.pid for p in proc.children(recursive=True)]
            except Exception:  # noqa: BLE001
                return [self.root]
        pids = [self.root]
        try:
            for entry in os.listdir("/proc"):
                if not entry.isdigit():
                    continue
                try:
                    with open(f"/proc/{entry}/stat", "r", encoding="ascii", errors="ignore") as handle:
                        stat = handle.read()
                    ppid = int(stat.rsplit(")", 1)[1].split()[1])
                except (OSError, ValueError, IndexError):
                    continue
                if ppid in pids or ppid == self.root:
                    pids.append(int(entry))
        except OSError:
            pass
        return pids

    def memory_snapshot(self):
        """Process-tree RSS/private (Windows WS/Private; Linux VmRSS/RssAnon)."""
        if self.is_windows:
            if self.psutil is None:
                return None
            try:
                proc = self.psutil.Process(self.root)
                procs = [proc] + proc.children(recursive=True)
            except Exception:  # noqa: BLE001
                return None
            rss = private = peak = 0
            for item in procs:
                try:
                    info = item.memory_info()
                    rss += getattr(info, "rss", 0) or 0
                    private += getattr(info, "private", 0) or 0
                except Exception:  # noqa: BLE001
                    continue
                try:
                    peak += getattr(item.memory_info(), "peak_wset", 0) or 0
                except Exception:  # noqa: BLE001
                    continue
            return {"tree_rss": rss, "tree_private": private, "tree_peak_sum": peak}
        rss = anon = fileback = peak = 0
        for pid in self._pids():
            try:
                with open(f"/proc/{pid}/status", "r", encoding="ascii", errors="ignore") as handle:
                    for line in handle:
                        if line.startswith("VmRSS:"):
                            rss += int(line.split()[1]) * 1024
                        elif line.startswith("RssAnon:"):
                            anon += int(line.split()[1]) * 1024
                        elif line.startswith("RssFile:"):
                            fileback += int(line.split()[1]) * 1024
                        elif line.startswith("VmHWM:"):
                            peak += int(line.split()[1]) * 1024
            except (OSError, ValueError):
                continue
        return {"tree_rss": rss, "tree_anon": anon, "tree_file": fileback, "tree_hwm_sum": peak}

    def snapshot(self):
        """Current totals: main process + tracked exited children."""
        main = None
        if self.is_windows:
            if self.psutil is not None:
                try:
                    main = self._windows_io(self.psutil.Process(self.root))
                except Exception:  # noqa: BLE001
                    main = None
            if main is not None:
                try:
                    proc = self.psutil.Process(self.root)
                    for child in proc.children(recursive=True):
                        io = self._windows_io(child)
                        if io:
                            prev = self.child_seen.get(child.pid)
                            if prev and io["chars"] >= prev["chars"] and io["ops"] >= prev["ops"]:
                                self.child_totals["ops"] += io["ops"] - prev["ops"]
                                self.child_totals["chars"] += io["chars"] - prev["chars"]
                            elif prev is None:
                                self.child_totals["ops"] += io["ops"]
                                self.child_totals["chars"] += io["chars"]
                            self.child_seen[child.pid] = io
                except Exception:  # noqa: BLE001
                    pass
        else:
            main = self._read_proc_io(self.root)
            if main is not None and main.get("parent") is None:
                pass
            # snapshot children too (ffmpeg/ffprobe are short-lived); add their
            # cumulative counters as they disappear.
            for pid in self._pids():
                if pid == self.root:
                    continue
                io = self._read_proc_io(pid)
                if not io:
                    continue
                prev = self.child_seen.get(pid)
                if prev and io["chars"] >= prev["chars"] and io["ops"] >= prev["ops"]:
                    self.child_totals["ops"] += io["ops"] - prev["ops"]
                    self.child_totals["chars"] += io["chars"] - prev["chars"]
                    self.child_totals["disk_bytes"] += io["disk_bytes"] - prev["disk_bytes"]
                elif prev is None:
                    self.child_totals["ops"] += io["ops"]
                    self.child_totals["chars"] += io["chars"]
                    self.child_totals["disk_bytes"] += io["disk_bytes"]
                self.child_seen[pid] = io
        if main is None:
            return None
        # main + children still alive tracked separately would double count;
        # child_seen holds their last counts, report as tree total + ffmpeg-ish
        return {"main": main, "child_accumulated": dict(self.child_totals),
                "memory": self.memory_snapshot()}


class CgroupSampler:
    """Linux cgroup v2 file-page accounting; returns None on Windows."""

    FIELDS = ("anon", "file", "active_file", "inactive_file", "shmem", "kernel",
              "kernel_stack", "pagetables", "slab", "sock", "file_mapped",
              "file_dirty", "file_writeback")

    def __init__(self, directory="/sys/fs/cgroup"):
        self.dir = Path(directory)
        self.available = (self.dir / "memory.current").is_file() and (self.dir / "memory.stat").is_file()
        self.note = ""
        self.is_root = False
        if not self.available:
            self.note = "no cgroup v2 memory.current/memory.stat on this host"
            return
        try:
            self.is_root = Path("/proc/self/cgroup").read_text(encoding="utf-8").strip() == "0::/"
        except OSError:
            self.is_root = False
            self.note = "container/namespace cgroup (values are the container's cgroup)"

    def read(self):
        if not self.available:
            return None
        try:
            current = int((self.dir / "memory.current").read_text(encoding="ascii").strip())
        except (OSError, ValueError):
            return None
        stat = {}
        try:
            for line in (self.dir / "memory.stat").read_text(encoding="ascii").splitlines():
                key, _, raw = line.partition(" ")
                if key in self.FIELDS:
                    try:
                        stat[key] = int(raw.strip())
                    except ValueError:
                        stat[key] = 0
        except OSError:
            pass
        peak = None
        try:
            peak = int((self.dir / "memory.peak").read_text(encoding="ascii").strip())
        except (OSError, ValueError):
            peak = None
        out = {"memory_current": current, "memory_peak": peak, **stat}
        out["working_set_est"] = current - (stat.get("inactive_file") or 0)
        return out


def _b(x):
    return None if x is None else round(x / (1024 * 1024), 2)


def sample_bytes(sample):
    if not sample:
        return None
    return {k: _b(v) for k, v in sample.items() if isinstance(v, (int, float))}


# ---------------------------------------------------------------------------
# fixture + server
# ---------------------------------------------------------------------------

class Fixture:
    def __init__(self, work: Path, args):
        self.work = work
        self.fixture = work / "fixture"
        self.manifest_path = work / "fixture-manifest.json"
        self.manifest = json.loads(self.manifest_path.read_text(encoding="utf-8")) if self.manifest_path.is_file() else None
        self.args = args

    def seed(self, force=False):
        if self.manifest and not force and (Path(self.manifest["media"])).is_dir():
            return self.manifest
        env = {k: v for k, v in os.environ.items() if not k.startswith(("JAVSP_", "PYTHONPATH"))}
        env["PYTHONUTF8"] = "1"
        started = time.perf_counter()
        result = subprocess.run(
            [sys.executable, "-c", SEED_SOURCE, str(self.fixture), str(ROOT),
             str(self.args.films), str(self.args.stills), str(self.args.width),
             str(self.args.height), shutil.which("ffmpeg") or "ffmpeg"],
            cwd=ROOT, env=env, capture_output=True, text=True, timeout=3600)
        if result.returncode != 0:
            raise RuntimeError(f"fixture seed failed:\n{result.stdout}\n{result.stderr}")
        payload = json.loads(result.stdout.strip().splitlines()[-1])
        payload["seed_seconds"] = round(time.perf_counter() - started, 1)
        self.manifest_path.write_text(json.dumps(payload, ensure_ascii=False), encoding="utf-8")
        self.manifest = payload
        print(f"[seed] {len(payload['films'])} films x {self.args.stills} stills "
              f"{self.args.width}x{self.args.height} "
              f"({payload['total_media_bytes'] / 1048576:.1f} MiB media) "
              f"in {payload['seed_seconds']}s", flush=True)
        return payload


class Server:
    def __init__(self, binary: Path, data: Path, args, extra_env=None, diag=False):
        self.binary = binary
        self.data = data
        self.args = args
        self.extra_env = extra_env or {}
        self.port = free_port()
        self.diag_port = free_port() if diag else 0
        self.proc = None
        self.log = None
        self.output = None
        self.sampler = None
        self.cookie = ""
        self.version = (ROOT / "VERSION").read_text(encoding="utf-8").strip() if (ROOT / "VERSION").is_file() else "dev"

    def start(self, wait_ready=False):
        env = {k: v for k, v in os.environ.items() if not k.startswith(("JAVSP_", "PYTHONPATH"))}
        env.update({
            "JAVSP_WEB_DATA_DIR": str(self.data),
            "JAVSP_WEB_PORT": str(self.port),
            "JAVSP_WEB_HOST": "127.0.0.1",
            "JAVSP_VENDOR_DIR": str(ROOT / "vendor" / "JavSP"),
            "JAVSP_FNOS_BRIDGE_ENABLED": "0",
            "JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE": "0",
            "JAVSP_FNOS_RUN_ON_START": "0",
            "JAVSP_WEB_DOCKER": "0",
            "PYTHONUTF8": "1",
        })
        if self.diag_port:
            env["JAVSP_GO_DIAG_ADDR"] = f"127.0.0.1:{self.diag_port}"
            env["JAVSP_READ_TRACE"] = "1"
        for item in getattr(self.args, "extra_env", []) or []:
            key, sep, value = item.partition("=")
            if sep:
                env[key] = value
        env.update(self.extra_env)
        self.log = open(self.args.worklog_dir / f"server-{self.port}.log", "wb")
        command = [str(self.binary), "-data-dir", str(self.data),
                   "-web-dir", str(ROOT / "javsp_web" / "web"),
                   "-vendor-dir", str(ROOT / "vendor" / "JavSP"),
                   "-novnc-dir", str(self.data.parent / "novnc"),
                   "-version", self.version, "-no-scheduler", "-no-task-workers"]
        self.proc = subprocess.Popen(command, cwd=ROOT, env=env, stdout=self.log,
                                     stderr=subprocess.STDOUT)
        self.sampler = ProcessSampler(self.proc.pid)
        self.process_start_io = self.sampler.snapshot()
        deadline = time.monotonic() + 60
        while True:
            try:
                status, _, _, _, _ = http_request(self.port, "GET", "/health", timeout=2)
                if status == 200:
                    break
            except OSError:
                pass
            if time.monotonic() > deadline:
                raise RuntimeError(f"server did not become healthy on port {self.port}")
            time.sleep(0.1)
        self.cookie, _ = login(self.port)
        if wait_ready:
            self.wait_index_ready()
        return self

    def wait_index_ready(self, timeout=900):
        deadline = time.monotonic() + timeout
        while True:
            status, raw, _, _, _ = http_request(self.port, "GET", "/api/image-search/status",
                                                cookie=self.cookie, timeout=5)
            try:
                state = json.loads(raw)
            except ValueError:
                state = {}
            if status == 200 and state.get("ready"):
                return state
            if time.monotonic() > deadline:
                raise RuntimeError(f"image index not ready: {state}")
            time.sleep(0.2)

    def readstats(self):
        if not self.diag_port:
            return None
        status, raw, _, _, _ = http_request(self.diag_port, "GET", "/debug/readstats")
        if status != 200:
            return None
        try:
            return json.loads(raw)
        except ValueError:
            return None

    def memstats(self):
        if not self.diag_port:
            return None
        status, raw, _, _, _ = http_request(self.diag_port, "GET", "/debug/memstats")
        if status != 200:
            return None
        try:
            return json.loads(raw)
        except ValueError:
            return None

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
            self.log = None


# ---------------------------------------------------------------------------
# requests per stage
# ---------------------------------------------------------------------------

def detail_page_requests(film, v_param=""):
    base = f"/api/tasks/{film['id']}"
    v = ("&v=" + urllib.parse.quote(v_param)) if v_param else ""
    out = [
        ("detail", "GET", base, None),
        ("backdrop", "GET", f"{base}/backdrop?width=768{v}", None),
        ("cover_thumb", "GET", f"{base}/cover/0?thumbnail=true{v}", None),
        ("preview", "GET", f"{base}/preview{v}", None),
        ("preview_status", "GET", f"{base}/preview/status", None),
        ("playback", "GET", f"{base}/playback", None),
    ]
    for index in range(6):
        out.append((f"fanart_{index}", "GET", f"{base}/fanart/{index}?width=320{v}", None))
    return out


def run_requests(server, requests):
    timings = {}
    statuses = {}
    for label, method, path, body in requests:
        status, raw, _headers, _cookie, elapsed = http_request(
            server.port, method, path, cookie=server.cookie, body=body, timeout=60)
        timings.setdefault(label, []).append(elapsed)
        statuses.setdefault(label, []).append(status)
        if status == 0:
            raise RuntimeError(f"request failed (status 0): {label} {path}")
    return timings, statuses


# ---------------------------------------------------------------------------
# stage runner
# ---------------------------------------------------------------------------

class StageRunner:
    def __init__(self, args, fixture: Fixture):
        self.args = args
        self.fixture = fixture
        self.binary = Path(args.go_binary)
        self.work = Path(args.work)
        self.cgroup = CgroupSampler(getattr(args, "cgroup_dir", "/sys/fs/cgroup"))
        self.drop_supported = hasattr(os, "posix_fadvise")
        self.stage_dirs = {}

    def fresh_data(self, stage):
        source = self.fixture.fixture / "data"
        target = self.work / "stages" / stage / "data"
        if target.parent.exists():
            shutil.rmtree(target.parent)
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copytree(source, target)
        return target

    def data_after_previous(self, stage, previous_stage):
        prev = self.stage_dirs.get(previous_stage)
        if prev is None:
            return self.fresh_data(stage)
        target = self.work / "stages" / stage / "data"
        if target.parent.exists():
            shutil.rmtree(target.parent)
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copytree(prev, target)
        return target

    def drop_fixture_cache(self):
        """Drop ONLY this synthetic fixture's own page cache (Linux, private)."""
        if not self.drop_supported or self.args.no_drop_fixture_cache:
            return {"dropped_files": 0, "note": "not dropped (platform or --no-drop-fixture-cache)"}
        count = 0
        total = 0
        roots = [self.fixture.fixture]
        for path in self.work.glob("stages/*/data"):
            roots.append(path)
        for root in roots:
            if not root.exists():
                continue
            for file in root.rglob("*"):
                if not file.is_file():
                    continue
                try:
                    size = file.stat().st_size
                    with open(file, "rb") as handle:
                        os.posix_fadvise(handle.fileno(), 0, 0, os.POSIX_FADV_DONTNEED)
                    count += 1
                    total += size
                except OSError:
                    continue
        return {"dropped_files": count, "dropped_bytes": total,
                "note": "posix_fadvise(POSIX_FADV_DONTNEED) on synthetic fixture files only"}

    def sample_cgroup(self):
        return self.cgroup.read()

    def run_stage(self, stage):
        data = self.fresh_data(stage) if stage != "browse30_warm" else self.data_after_previous(stage, "browse30")
        self.stage_dirs[stage] = data
        if stage == "index":
            for name in ("image-search.sqlite3", "image-search.sqlite3-wal", "image-search.sqlite3-shm"):
                with contextlib.suppress(OSError):
                    (data / name).unlink()
        extra_env = {}
        if stage == "index":
            extra_env["JAVSP_IMAGESEARCH_SCAN_LATENCY_MS"] = "0"
        drop_info = self.drop_fixture_cache()
        cg_before = self.sample_cgroup()
        server = Server(self.binary, data, self.args, extra_env=extra_env, diag=True)
        wait_ready = stage in ("startup", "list", "browse30", "browse30_warm", "preview")
        started = time.perf_counter()
        server.start(wait_ready=False)
        if stage == "index":
            # the full index scan starts immediately; include the scan in the
            # measured load window (it is the index stage's whole point).
            load_start = time.perf_counter()
            io_start = server.sampler.snapshot()
            stats_start = server.readstats()
            cg_start = self.sample_cgroup()
            ready_state = server.wait_index_ready()
        else:
            ready_state = server.wait_index_ready()
            load_start = time.perf_counter()
            io_start = server.sampler.snapshot()
            stats_start = server.readstats()
            cg_start = self.sample_cgroup()
        process_start_io = self._io_totals(getattr(server, "process_start_io", None))
        io_start_totals = self._io_totals(io_start)
        timings = {}
        statuses = {}
        extra = {"index_state": {k: ready_state.get(k) for k in
                                 ("state", "ready", "images", "films", "skipped", "scanned_films")}}
        peak_cg = self._merge_cg(cg_start)
        peak_io = self._io_totals(io_start)
        peak_mem = self._mem_of(io_start)
        sample_stop = time.monotonic() + 0.8
        try:
            if stage in ("list",):
                plan = [("overview", "GET", "/api/tasks?view=overview&limit=30&offset=0", None)] * 3
                timings, statuses = run_requests(server, plan)
            elif stage in ("browse30", "browse30_warm"):
                films = self.fixture.manifest["films"][: self.args.films]
                for film in films:
                    page = detail_page_requests(film)
                    t, s = run_requests(server, page)
                    for k, v in t.items():
                        timings.setdefault(k, []).extend(v)
                    for k, v in s.items():
                        statuses.setdefault(k, []).extend(v)
                    cg_now = self.sample_cgroup()
                    peak_cg = self._merge_cg(peak_cg, cg_now)
                    snap_now = server.sampler.snapshot()
                    peak_io = self._io_max(peak_io, self._io_totals(snap_now))
                    peak_mem = _mem_max(peak_mem, self._mem_of(snap_now))
            elif stage == "preview":
                targets = [f for f in self.fixture.manifest["films"] if not f.get("has_preview", True)][:2]
                for film in targets:
                    status, raw, _, _, elapsed = http_request(
                        server.port, "POST", f"/api/tasks/{film['id']}/preview",
                        cookie=server.cookie, body={}, timeout=30)
                    timings.setdefault("preview_queue", []).append(elapsed)
                    statuses.setdefault("preview_queue", []).append(status)
                    deadline = time.monotonic() + 120
                    while True:
                        status, raw, _, _, _ = http_request(
                            server.port, "GET", f"/api/tasks/{film['id']}/preview/status",
                            cookie=server.cookie, timeout=10)
                        try:
                            state = json.loads(raw)
                        except ValueError:
                            state = {}
                        if state.get("status") in ("done", "failed", "missing") or state.get("ready"):
                            break
                        if time.monotonic() > deadline:
                            break
                        time.sleep(0.2)
                        peak_cg = self._merge_cg(peak_cg, self.sample_cgroup())
                        snap_now = server.sampler.snapshot()
                    peak_io = self._io_max(peak_io, self._io_totals(snap_now))
                    peak_mem = _mem_max(peak_mem, self._mem_of(snap_now))
                    extra.setdefault("preview", {})[film["code"]] = state.get("status")
                    status, raw, _, _, elapsed = http_request(
                        server.port, "GET", f"/api/tasks/{film['id']}/preview",
                        cookie=server.cookie, timeout=30)
                    timings.setdefault("preview_image", []).append(elapsed)
                    statuses.setdefault("preview_image", []).append(status)
            elif stage in ("startup",):
                # no user requests; idle observation covers empty start
                pass
            elif stage == "index":
                pass
        finally:
            load_end = time.perf_counter()
            io_end = server.sampler.snapshot()
            stats_end = server.readstats()
            cg_end = self.sample_cgroup()
            peak_cg = self._merge_cg(peak_cg, cg_end)
            peak_io = self._io_max(peak_io, self._io_totals(io_end))
            peak_mem = _mem_max(peak_mem, self._mem_of(io_end))
            mem_after_load = self._mem_of(io_end)
            idle_series = []
            idle_start = time.perf_counter()
            idle_deadline = idle_start + self.args.idle_seconds
            idle_step = max(1.0, min(30.0, self.args.idle_seconds / 10.0)) if self.args.idle_seconds > 0 else 0
            while self.args.idle_seconds > 0 and time.perf_counter() < idle_deadline:
                time.sleep(min(idle_step, max(0.0, idle_deadline - time.perf_counter())))
                cg = self.sample_cgroup()
                io_now = server.sampler.snapshot()
                peak_io = self._io_max(peak_io, self._io_totals(io_now))
                peak_mem = _mem_max(peak_mem, self._mem_of(io_now))
                idle_series.append({
                    "t_s": round(time.perf_counter() - load_end, 1),
                    "cgroup": sample_bytes(cg),
                    "io": self._io_totals(io_now),
                    "mem": sample_bytes(self._mem_of(io_now)),
                })
            cg_steady = self.sample_cgroup()
            io_steady = server.sampler.snapshot()
            stats_steady = server.readstats()
            mem_steady = server.memstats()
            mem_steady_proc = self._mem_of(io_steady)
            server.stop()
        return {
            "stage": stage,
            "drop_cache": drop_info,
            "cgroup_available": self.cgroup.available,
            "cgroup_note": self.cgroup.note,
            "cgroup_is_host_root": self.cgroup.is_root,
            "server_start_to_ready_s": round(load_start - started, 2),
            "load_seconds": round(load_end - load_start, 2),
            "idle_seconds": self.args.idle_seconds,
            "cgroup": {
                "before": sample_bytes(cg_before),
                "start": sample_bytes(cg_start),
                "peak": sample_bytes(peak_cg),
                "after_load": sample_bytes(cg_end),
                "steady": sample_bytes(cg_steady),
                "idle_series": idle_series,
            },
            "io_logical_read": {
                "start": self._io_totals(io_start),
                "after_load": self._io_totals(io_end),
                "peak": peak_io,
                "steady": self._io_totals(io_steady),
                "note": ("Windows GetProcessIoCounters read ops/bytes; observed cache-inclusive; "
                         "counts read syscalls, NOT resident file pages") if os.name == "nt" else
                        ("/proc/<pid>/io syscr/rchar (logical read syscalls/bytes) + read_bytes "
                         "(storage); counts read() bytes, NOT resident file pages"),
            },
            "readtrace": {
                "start": stats_start,
                "after_load": stats_end,
                "steady": stats_steady,
                "delta": _readtrace_delta(stats_start, stats_end),
            },
            "go_memstats_steady": mem_steady,
            "startup_read": _io_delta(process_start_io, io_start_totals),
            "process_memory": {
                "start": sample_bytes(self._mem_of(io_start)),
                "peak": sample_bytes(peak_mem),
                "after_load": sample_bytes(mem_after_load),
                "steady": sample_bytes(mem_steady_proc),
                "note": ("Windows psutil tree RSS/Private (Working Set / Private Bytes); "
                         "not a file-page measurement") if os.name == "nt" else
                        ("Linux tree VmRSS/RssAnon/RssFile; not a cgroup file-page measurement")},
            "extra": extra,
            "timings_ms": {k: summarize_times(v) for k, v in timings.items()},
            "statuses": {k: sorted(set(v)) for k, v in statuses.items()},
        }

    def _merge_cg(self, *samples):
        merged = {}
        for sample in samples:
            if not sample:
                continue
            for key, value in sample.items():
                if isinstance(value, (int, float)):
                    if key not in merged or value > merged[key]:
                        merged[key] = value
        return merged or None

    def _mem_of(self, snap):
        return _mem_of(snap)

    def _io_totals(self, snap):
        if not snap:
            return None
        main = snap["main"]
        child = snap["child_accumulated"]
        return {
            "main_ops": main["ops"], "main_chars": main["chars"],
            "main_disk_bytes": main["disk_bytes"], "main_write_chars": main.get("write_chars", 0),
            "child_ops": child["ops"], "child_chars": child["chars"],
            "child_disk_bytes": child["disk_bytes"],
            "total_ops": main["ops"] + child["ops"],
            "total_chars": main["chars"] + child["chars"],
            "total_disk_bytes": main["disk_bytes"] + child["disk_bytes"],
        }

    def _io_max(self, a, b):
        if not a:
            return b
        if not b:
            return a
        out = dict(a)
        for key, value in b.items():
            if isinstance(value, (int, float)):
                out[key] = max(out.get(key, 0), value)
        return out



def _mem_of(snap):
    if not snap:
        return None
    mem = snap.get("memory") if isinstance(snap, dict) else None
    if not mem:
        return None
    return dict(mem)


def _mem_max(a, b):
    if not a:
        return b
    if not b:
        return a
    out = dict(a)
    for key, value in b.items():
        if isinstance(value, (int, float)):
            out[key] = max(out.get(key, 0), value)
    return out


def _mem_totals(snap):
    return _mem_of(snap)


def _io_delta(start, end):
    if not start or not end:
        return None
    return {key: end.get(key, 0) - start.get(key, 0)
            for key in ("total_ops", "total_chars", "total_disk_bytes",
                        "main_ops", "main_chars", "child_ops", "child_chars")}


def _readtrace_delta(start, end):
    if not start or not end:
        return None
    def diff(a, b):
        out = {"ops": b.get("ops", 0) - a.get("ops", 0),
               "bytes": b.get("bytes", 0) - a.get("bytes", 0)}
        return out
    cats = {}
    for name in sorted(set(start.get("by_category", {})) | set(end.get("by_category", {}))):
        cats[name] = diff(start["by_category"].get(name, {}), end["by_category"].get(name, {}))
    return {"total": diff(start.get("total", {}), end.get("total", {})),
            "by_category": {k: v for k, v in cats.items() if v["ops"] or v["bytes"]}}


# ---------------------------------------------------------------------------
# fixture preparation (prebuilt image index)
# ---------------------------------------------------------------------------

def prepare_prebuilt(args, fixture: Fixture):
    """Build the image-search.sqlite3 once with the binary under test, then copy
    the resulting data dir back as fixture/data so non-index stages start on an
    incrementally unchanged index (no image content reads from the scan)."""
    marker = fixture.fixture / "data" / "image-search.sqlite3"
    if marker.is_file() and not args.reseed:
        return "prebuilt index already present"
    work = Path(args.work)
    prep = work / "prepare-data"
    if prep.exists():
        shutil.rmtree(prep)
    shutil.copytree(fixture.fixture / "data", prep)
    server = Server(Path(args.go_binary), prep, args, diag=False)
    server.start(wait_ready=False)
    try:
        state = server.wait_index_ready()
    finally:
        server.stop()
    # copy finished index back into fixture/data, replacing it
    shutil.rmtree(fixture.fixture / "data")
    shutil.copytree(prep, fixture.fixture / "data")
    return {"index_state": state.get("state"), "images": state.get("images"),
            "films": state.get("films")}


# ---------------------------------------------------------------------------
# report
# ---------------------------------------------------------------------------

def render_report(payload):
    lines = ["# 半 Go 文件页来源分阶段测量", ""]
    meta = payload.get("meta", {})
    lines.append(f"- 生成时间（UTC）：`{meta.get('generated_utc')}`")
    lines.append(f"- 平台：`{meta.get('platform')}` · Python `{meta.get('python')}`")
    lines.append(f"- 夹具：{meta.get('films')} 部 × {meta.get('stills')} 剧照 "
                 f"{meta.get('width')}×{meta.get('height')}，媒体合计 "
                 f"{meta.get('total_media_bytes', 0) / 1048576:.1f} MiB")
    lines.append(f"- Go 二进制：`{meta.get('go_binary')}`，sha256 `{meta.get('go_binary_sha256', '')}`")
    cg_avail = meta.get("cgroup_available")
    if cg_avail:
        lines.append("- 文件页口径：Linux cgroup v2 `memory.current`/`memory.stat`（"
                     "`cgroup` 字段，单位 MiB；`working_set_est = current - inactive_file`）。")
    else:
        lines.append("- 文件页口径：**不可用**（本机无 cgroup v2；`cgroup` 全为 null）。"
                     "本表只报告逻辑读盘计数（readtrace + 进程 IO 计数），**明确不冒充文件页**。")
    lines.append("")
    lines.append("## 分阶段结果")
    lines.append("")
    lines.append("| 阶段 | 就绪 s | 负载 s | 启动读 MiB | 负载读 ops | 负载读 MiB | 进程累计峰值读 MiB | "
                 "cgroup 峰值 current/file/active/inactive (MiB) | 稳态 current/file/active/inactive (MiB) |")
    lines.append("| --- | ---: | ---: | ---: | ---: | ---: | ---: | --- | --- |")
    for stage in payload.get("stages", []):
        name = stage["stage"]
        io = stage.get("io_logical_read", {})
        start = io.get("start") or {}
        end = io.get("after_load") or {}
        peak = io.get("peak") or {}
        d_ops = (end.get("total_ops", 0) - start.get("total_ops", 0)) if end and start else None
        d_bytes = (end.get("total_chars", 0) - start.get("total_chars", 0)) if end and start else None
        peak_bytes = peak.get("total_chars") if peak else None
        cg = stage.get("cgroup", {})
        def cg_tuple(sample):
            if not sample:
                return "—"
            def m(key):
                value = sample.get(key)
                return "—" if value is None else f"{value:.1f}"
            return (f"cur={m('memory_current')} file={m('file')} "
                    f"active={m('active_file')} inact={m('inactive_file')}")
        d_ops_txt = str(d_ops) if d_ops is not None else "—"
        d_mib = f"{(d_bytes / 1048576):.2f}" if d_bytes is not None else "—"
        peak_mib = f"{(peak_bytes / 1048576):.2f}" if peak_bytes is not None else "—"
        startup = stage.get("startup_read") or {}
        startup_mib = f"{(startup.get('total_chars', 0) / 1048576):.2f}" if startup else "—"
        lines.append(
            f"| {name} | {stage.get('server_start_to_ready_s')} | {stage.get('load_seconds')} | "
            f"{startup_mib} | {d_ops_txt} | {d_mib} | {peak_mib} | "
            f"{cg_tuple(cg.get('peak'))} | {cg_tuple(cg.get('steady'))} |")
    lines.append("")
    if any((stage.get("process_memory") or {}).get("peak") for stage in payload.get("stages", [])):
        lines.append("## 进程内存代理（Working Set/Private，MiB；不是文件页）")
        lines.append("")
        lines.append("| 阶段 | 负载峰值 RSS | 负载峰值 Private | 负载后 RSS | 稳态 RSS |")
        lines.append("| --- | ---: | ---: | ---: | ---: |")
        for stage in payload.get("stages", []):
            pm = stage.get("process_memory") or {}
            def m(sample, key):
                if not sample or sample.get(key) is None:
                    return "—"
                return f"{sample[key] / 1048576:.1f}"
            lines.append(f"| {stage['stage']} | {m(pm.get('peak'), 'tree_rss')} | "
                         f"{m(pm.get('peak'), 'tree_private')} | "
                         f"{m(pm.get('after_load'), 'tree_rss')} | "
                         f"{m(pm.get('steady'), 'tree_rss')} |")
        lines.append("")
    lines.append("## 逻辑读盘分类（readtrace，负载窗口增量）")
    lines.append("")
    lines.append("| 阶段 | 总 ops | 总字节 MiB | 分类（ops / MiB） |")
    lines.append("| --- | ---: | ---: | --- |")
    for stage in payload.get("stages", []):
        delta = (stage.get("readtrace") or {}).get("delta")
        if not delta:
            lines.append(f"| {stage['stage']} | — | — | 未启用或端点不可用 |")
            continue
        total = delta.get("total", {})
        cats = ", ".join(f"{k}={v['ops']}/{v['bytes'] / 1048576:.2f}"
                         for k, v in sorted(delta.get("by_category", {}).items()))
        lines.append(f"| {stage['stage']} | {total.get('ops')} | "
                     f"{total.get('bytes', 0) / 1048576:.2f} | {cats} |")
    lines.append("")
    lines.append("## 延迟（ms）")
    lines.append("")
    lines.append("| 阶段 | 端点 | n | p50 | p95 | max |")
    lines.append("| --- | --- | ---: | ---: | ---: | ---: |")
    for stage in payload.get("stages", []):
        for name, stats in sorted(stage.get("timings_ms", {}).items()):
            lines.append(f"| {stage['stage']} | {name} | {stats.get('n')} | "
                         f"{stats.get('p50_ms')} | {stats.get('p95_ms')} | {stats.get('max_ms')} |")
    lines.append("")
    lines.append("## 局限")
    lines.append("")
    for note in payload.get("limitations", []):
        lines.append(f"- {note}")
    lines.append("")
    return "\n".join(lines)


def render_compare(baseline, current):
    lines = ["", "## 前后对照（同一夹具/访问顺序/空闲设置）", "",
             "| 阶段 | 指标 | 基线 | 改动后 | 差值 |", "| --- | --- | ---: | ---: | ---: |"]
    def index_by_stage(payload):
        return {stage["stage"]: stage for stage in payload.get("stages", [])}
    base, cur = index_by_stage(baseline), index_by_stage(current)
    for name in sorted(set(base) | set(cur)):
        b, c = base.get(name), cur.get(name)
        if not b or not c:
            lines.append(f"| {name} | 存在性 | {'有' if b else '无'} | {'有' if c else '无'} | — |")
            continue
        def load_io(stage):
            io = stage.get("io_logical_read", {})
            a, e = io.get("start") or {}, io.get("after_load") or {}
            if not a or not e:
                return None
            return (e.get("total_ops", 0) - a.get("total_ops", 0),
                    e.get("total_chars", 0) - a.get("total_chars", 0))
        def add_row(label, bv, cv, fmt="{:.2f}"):
            if bv is None or cv is None:
                btxt = ctxt = "—"
                diff = "—"
            else:
                btxt, ctxt = fmt.format(bv), fmt.format(cv)
                diff = fmt.format(cv - bv)
            lines.append(f"| {name} | {label} | {btxt} | {ctxt} | {diff} |")
        bi, ci = load_io(b), load_io(c)
        add_row("负载读 MiB", None if not bi else bi[1] / 1048576,
                None if not ci else ci[1] / 1048576)
        add_row("负载读 ops", None if not bi else bi[0], None if not ci else ci[0], "{:.0f}")
        add_row("负载秒", b.get("load_seconds"), c.get("load_seconds"))
        for ep in ("detail", "backdrop", "cover_thumb", "fanart_0", "preview_image"):
            bs = (b.get("timings_ms") or {}).get(ep) or {}
            cs = (c.get("timings_ms") or {}).get(ep) or {}
            if bs.get("n") and cs.get("n"):
                add_row(f"{ep} p95 ms", bs.get("p95_ms"), cs.get("p95_ms"))
    lines.append("")
    return "\n".join(lines)


# ---------------------------------------------------------------------------
# self-test
# ---------------------------------------------------------------------------

def self_test():
    assert summarize_times([1, 2, 3, 4, 5])["p50_ms"] == 3.0
    assert summarize_times([10, 20])["p95_ms"] == 20.0
    assert _b(1024 * 1024) == 1.0
    delta = _readtrace_delta(
        {"total": {"ops": 1, "bytes": 10},
         "by_category": {"original_still": {"ops": 1, "bytes": 10}}},
        {"total": {"ops": 3, "bytes": 50},
         "by_category": {"original_still": {"ops": 2, "bytes": 40},
                         "thumbnail_cache": {"ops": 1, "bytes": 10}}})
    assert delta["total"] == {"ops": 2, "bytes": 40}
    assert delta["by_category"]["original_still"]["ops"] == 1
    assert delta["by_category"]["thumbnail_cache"]["bytes"] == 10
    # report rendering must tolerate missing cgroup (Windows) and present cgroup
    payload = {
        "meta": {"generated_utc": "x", "platform": "test", "python": "3",
                 "films": 1, "stills": 1, "width": 1, "height": 1,
                 "total_media_bytes": 0, "go_binary": "x", "go_binary_sha256": "",
                 "cgroup_available": False},
        "stages": [{"stage": "startup", "server_start_to_ready_s": 0.1,
                    "load_seconds": 0.0,
                    "io_logical_read": {"start": {"total_ops": 0, "total_chars": 0},
                                        "after_load": {"total_ops": 1, "total_chars": 100},
                                        "peak": {"total_chars": 100}},
                    "cgroup": {"peak": None, "steady": None},
                    "readtrace": {"delta": {"total": {"ops": 1, "bytes": 100},
                                            "by_category": {"original_still": {"ops": 1, "bytes": 100}}}},
                    "timings_ms": {}}],
        "limitations": [],
    }
    text = render_report(payload)
    assert "文件页口径" in text and "startup" in text
    print("SELF-TEST OK")


# ---------------------------------------------------------------------------
# main
# ---------------------------------------------------------------------------

def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--work", default="", help="fixture/work directory")
    parser.add_argument("--go-binary", default="")
    parser.add_argument("--films", type=int, default=30)
    parser.add_argument("--stills", type=int, default=12)
    parser.add_argument("--width", type=int, default=1920)
    parser.add_argument("--height", type=int, default=1080)
    parser.add_argument("--stages", default="startup,list,browse30,browse30_warm,index,preview")
    parser.add_argument("--idle-seconds", type=float, default=60.0)
    parser.add_argument("--cgroup-dir", default="/sys/fs/cgroup",
                        help="cgroup v2 directory to sample (container cgroup)")
    parser.add_argument("--no-drop-fixture-cache", action="store_true")
    parser.add_argument("--seed-only", action="store_true")
    parser.add_argument("--reseed", action="store_true")
    parser.add_argument("--prepare-index", action="store_true",
                        help="build fixture/data/image-search.sqlite3 once and return")
    parser.add_argument("--skip-prepare-index", action="store_true")
    parser.add_argument("--json", default="")
    parser.add_argument("--report", default="")
    parser.add_argument("--compare", default="", help="baseline run.json to diff against")
    parser.add_argument("--extra-env", action="append", default=[],
                        help="KEY=VALUE environment override for the server under test")
    parser.add_argument("--self-test", action="store_true")
    args = parser.parse_args(argv)
    if args.self_test:
        self_test()
        return 0

    import datetime
    import hashlib
    work = Path(args.work or tempfile.mkdtemp(prefix="halfgo2-"))
    work.mkdir(parents=True, exist_ok=True)
    args.worklog_dir = work
    fixture = Fixture(work, args)
    if args.reseed:
        fixture.manifest = None
        with contextlib.suppress(OSError):
            fixture.manifest_path.unlink()
    manifest = fixture.seed(force=args.reseed)
    if args.seed_only:
        return 0
    if not args.go_binary:
        raise SystemExit("--go-binary is required")
    binary = Path(args.go_binary).resolve()
    sha = hashlib.sha256(binary.read_bytes()).hexdigest()
    if args.prepare_index or not args.skip_prepare_index:
        prepared = prepare_prebuilt(args, fixture)
        print(f"[prepare] prebuilt index: {prepared}", flush=True)
    if args.prepare_index:
        return 0

    runner = StageRunner(args, fixture)
    stages_out = []
    for stage in [s.strip() for s in args.stages.split(",") if s.strip()]:
        print(f"[stage] {stage} ...", flush=True)
        result = runner.run_stage(stage)
        stages_out.append(result)
        io = result["io_logical_read"]
        start, end = io.get("start") or {}, io.get("after_load") or {}
        delta = ((end.get("total_chars", 0) - start.get("total_chars", 0))
                 if end and start else None)
        print(f"[stage] {stage} done: load={result['load_seconds']}s "
              f"read_bytes={(delta or 0) / 1048576:.2f} MiB", flush=True)

    payload = {
        "meta": {
            "generated_utc": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
            "platform": f"{os.name} {sys.platform}",
            "python": sys.version.split()[0],
            "films": len(manifest["films"]), "stills": args.stills,
            "width": args.width, "height": args.height,
            "total_media_bytes": manifest.get("total_media_bytes"),
            "go_binary": str(binary), "go_binary_sha256": sha,
            "cgroup_available": runner.cgroup.available,
            "cgroup_note": runner.cgroup.note,
            "idle_seconds": args.idle_seconds,
        },
        "stages": stages_out,
        "limitations": [
            "逻辑读盘计数（readtrace）统计 read syscall 次数与字节，包含命中 page cache 的读取，"
            "不等于 cgroup file 文件页；Windows 上 cgroup 文件页不可测，字段为 null。",
            "Windows 上进程 IO 计数来自 GetProcessIoCounters（read_count/read_bytes），"
            "本机实测缓存命中也会计数；ffmpeg/ffprobe 等子进程按轮询累积，短于轮询间隔的读取可能漏计。",
            "browse30 夹具为 30 部 × 12 张 1920×1080 合成剧照（每第三部含 1 张字节相同副本），"
            "不是 NAS 全库；视频为 6s testsrc 合成片，不是长视频。",
            "cgroup v2 文件页只在 Linux 容器/隔离 cgroup 内有效；主机 root cgroup 读数是整机值，"
            "不能归因给本进程。每阶段建议在独立容器/cgroup 内单跑（--stages X）以避免跨阶段共享页污染。",
            "fixture 的 page cache 在 Linux 上按文件 posix_fadvise(DONTNEED) 清除（仅合成私有文件）；"
            "Windows 无法清除 page cache，但本次报告不使用文件页口径。",
        ],
    }
    if args.json:
        Path(args.json).write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")
    text = render_report(payload)
    if args.compare:
        baseline_payload = json.loads(Path(args.compare).read_text(encoding="utf-8"))
        text += render_compare(baseline_payload, payload)
    if args.report:
        Path(args.report).write_text(text, encoding="utf-8")
    print(text)
    return 0


if __name__ == "__main__":
    sys.exit(main())