#!/usr/bin/env python3
"""Lab 226 — Linux isolated-cgroup v2 file-cache measurement (synthetic fixture).

Runs one version binary (A=3911c8dc, B=4fe168a8, C=c67b5680) against private
synthetic fixture copies, in a dedicated cgroup v2 subtree created for this
process. Every stage's server process (and children) join a scenario cgroup
via a shell wrapper that writes its own PID to cgroup.procs before exec; the
benchmark harness, fixture generation, HTTP client and mincore scanner stay
outside the measured cgroup.

Measured per scenario ("existing": prebuilt image-search.sqlite3 built by A;
"new": fresh index build by the version under test):
  * cgroup v2 memory.current / memory.stat (anon, file, active_file,
    inactive_file, shmem, kernel, slab, sock, ...), memory.events,
    memory.pressure, cpu.stat, io.stat, memory.peak if available;
  * per-category resident file pages via mincore over the scenario's private
    fixture files (original_still/poster/fanart/preview, thumbnail_cache,
    thumbnail_meta, index_db, decision_cache, database, video, font copy);
    mmap+mincore does not fault pages into the measured cgroup;
  * process-tree PSS/RSS/VmHWM (smaps_rollup/status), CPU ticks, /proc/io
    (rchar/syscr logical reads and read_bytes storage) sampled in a monitor
    thread (children such as ffmpeg accumulated);
  * stage latency p50/p95/max, statuses, preview bytes SHA256;
  * idle 600 seconds (60/300/600s checkpoints) with the last server alive,
    then post-stop cgroup snapshot.

Before any measurement a self-test proves first-touch accounting: a private
file is written and its page cache dropped (mincore == 0), then read by a child
in a fresh cgroup; the child's cgroup file bytes must match the file size, a
sibling cgroup must stay at 0, and fadvise(DONTNEED) must drop the charge.

Refuses to produce conclusions if cgroup v2 isolation/first-touch self-test
fails (prints SELFTEST_FAILED and exits nonzero).
"""
from __future__ import annotations

import argparse
import contextlib
import ctypes
import datetime
import hashlib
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
import threading
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
import bench_halfgo_filepages as bfp  # noqa: E402

PAGE = 4096
VERSIONS = {
    "A": "3911c8dc483a27d1342624ab1fb07f7cd0da03fc",
    "B": "4fe168a8",
    "C": "c67b5680",
    "D": "b0609f9488c23f2db7e2792c179dee985383d403",
}
FONT_CANDIDATES = [
    "/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
    "/usr/share/fonts/opentype/noto/NotoSansCJK-Bold.ttc",
    "/usr/share/fonts/truetype/noto/NotoSansCJK-Regular.ttc",
    "/usr/share/fonts/truetype/noto/NotoSansCJK-Bold.ttc",
    "/usr/share/fonts/truetype/wqy/wqy-zenhei.ttc",
    "/usr/share/fonts/truetype/wqy/wqy-microhei.ttc",
    "/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
]

LIBC = ctypes.CDLL("libc.so.6", use_errno=True)
LIBC.mmap.restype = ctypes.c_void_p
LIBC.mmap.argtypes = [ctypes.c_void_p, ctypes.c_size_t, ctypes.c_int, ctypes.c_int, ctypes.c_int, ctypes.c_long]
LIBC.munmap.restype = ctypes.c_int
LIBC.munmap.argtypes = [ctypes.c_void_p, ctypes.c_size_t]
LIBC.mincore.restype = ctypes.c_int
LIBC.mincore.argtypes = [ctypes.c_void_p, ctypes.c_size_t, ctypes.c_void_p]
PROT_READ = 1
MAP_SHARED = 1


def eprint(*args):
    print(*args, file=sys.stderr, flush=True)


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as fh:
        for block in iter(lambda: fh.read(1 << 20), b""):
            h.update(block)
    return h.hexdigest()


# ---------------------------------------------------------------------------
# mincore / fadvise (private fixture files only)
# ---------------------------------------------------------------------------

def mincore_resident_bytes(path):
    """Resident page-cache bytes for one file (pages * 4096; no page faults)."""
    try:
        fd = os.open(str(path), os.O_RDONLY)
    except OSError:
        return 0
    try:
        size = os.fstat(fd).st_size
        if size <= 0:
            return 0
        addr = LIBC.mmap(None, size, PROT_READ, MAP_SHARED, fd, 0)
        if addr == ctypes.c_void_p(-1).value or addr is None:
            return 0
        try:
            pages = (size + PAGE - 1) // PAGE
            vec = (ctypes.c_ubyte * pages)()
            rc = LIBC.mincore(ctypes.c_void_p(addr), ctypes.c_size_t(size), ctypes.cast(vec, ctypes.c_void_p))
            if rc != 0:
                return 0
            return sum(1 for i in range(pages) if vec[i] & 1) * PAGE
        finally:
            LIBC.munmap(ctypes.c_void_p(addr), ctypes.c_size_t(size))
    finally:
        os.close(fd)


def fadvise_drop_file(path):
    """Drop one private fixture file's page cache (POSIX_FADV_DONTNEED)."""
    fd = None
    writable = False
    try:
        try:
            fd = os.open(str(path), os.O_RDWR)
            writable = True
        except OSError:
            fd = os.open(str(path), os.O_RDONLY)
        if writable:
            with contextlib.suppress(OSError):
                os.fsync(fd)
        os.posix_fadvise(fd, 0, 0, os.POSIX_FADV_DONTNEED)
        return True
    except OSError:
        return False
    finally:
        if fd is not None:
            with contextlib.suppress(OSError):
                os.close(fd)


def category(path, fixture_dir, font_copy):
    p = str(path).replace("\\", "/").lower()
    base = os.path.basename(p)
    ext = os.path.splitext(base)[1]
    if font_copy is not None and path == font_copy:
        return "font"
    if ext in (".ttf", ".otf", ".ttc"):
        return "font"
    if ext in (".mp4", ".mkv", ".avi", ".mov", ".ts", ".webm", ".m2ts", ".flv", ".wmv", ".rmvb", ".iso"):
        return "video"
    if "/thumbnails/" in p:
        return "thumbnail_meta" if base.endswith(".revision") else "thumbnail_cache"
    if "still-decisions" in base:
        return "decision_cache"
    if "image-search" in base:
        return "index_db"
    if ext in (".db", ".sqlite", ".sqlite3") or base.endswith(("-wal", "-shm", "-journal")):
        return "database"
    if ext in (".jpg", ".jpeg", ".png", ".webp", ".bmp", ".gif"):
        if "/extrafanart/" in p:
            return "original_still"
        if base.startswith("preview"):
            return "original_preview"
        if "poster" in base or "cover" in base:
            return "original_poster"
        if "fanart" in base or "backdrop" in base:
            return "original_fanart"
        return "image_other"
    return "other"


def scan_residency(fixture_dir, font_copy):
    """Category -> {files, size_bytes, resident_bytes} via mincore."""
    out = {}
    roots = [fixture_dir]
    for root in roots:
        if not root.exists():
            continue
        for path in sorted(root.rglob("*")):
            if not path.is_file() or path.is_symlink():
                continue
            cat = category(path, fixture_dir, font_copy)
            size = path.stat().st_size
            resident = mincore_resident_bytes(path)
            entry = out.setdefault(cat, {"files": 0, "size_bytes": 0, "resident_bytes": 0})
            entry["files"] += 1
            entry["size_bytes"] += size
            entry["resident_bytes"] += resident
    if font_copy is not None and font_copy.is_file():
        cat = "font"
        entry = out.setdefault(cat, {"files": 0, "size_bytes": 0, "resident_bytes": 0})
        entry["files"] += 1
        entry["size_bytes"] += font_copy.stat().st_size
        entry["resident_bytes"] += mincore_resident_bytes(font_copy)
    return {k: v for k, v in sorted(out.items()) if v["size_bytes"] > 0}


def drop_private_fixture(fixture_dir, font_copy):
    files = 0
    dropped_bytes = 0
    failed = 0
    targets = []
    for path in sorted(fixture_dir.rglob("*")):
        if path.is_file() and not path.is_symlink():
            targets.append(path)
    if font_copy is not None and font_copy.is_file():
        targets.append(font_copy)
    for path in targets:
        size = path.stat().st_size
        files += 1
        dropped_bytes += size
        if not fadvise_drop_file(path):
            failed += 1
    time.sleep(0.1)
    resident_total = sum(v["resident_bytes"] for v in scan_residency(fixture_dir, font_copy).values())
    return {"files": files, "size_bytes": dropped_bytes, "failed": failed,
            "resident_bytes_after_drop": resident_total, "cold_ok": resident_total == 0}


# ---------------------------------------------------------------------------
# cgroup v2
# ---------------------------------------------------------------------------

class Cgroup:
    def __init__(self, path: Path):
        self.path = Path(path)

    def _int(self, name):
        with contextlib.suppress(OSError, ValueError):
            return int((self.path / name).read_text().strip())
        return None

    def _kv(self, name):
        out = {}
        with contextlib.suppress(OSError):
            for line in (self.path / name).read_text().splitlines():
                parts = line.split()
                if len(parts) >= 2:
                    try:
                        out[parts[0]] = int(parts[1])
                    except ValueError:
                        continue
        return out

    def _io_stat(self):
        totals = {}
        with contextlib.suppress(OSError):
            for line in (self.path / "io.stat").read_text().splitlines():
                for token in line.split()[1:]:
                    if "=" not in token:
                        continue
                    key, value = token.split("=", 1)
                    try:
                        totals[key] = totals.get(key, 0) + int(value)
                    except ValueError:
                        continue
        return totals

    def snapshot(self):
        stat = self._kv("memory.stat")
        events = self._kv("memory.events")
        cpu = self._kv("cpu.stat")
        io = self._io_stat()
        pressure = {}
        with contextlib.suppress(OSError):
            for line in (self.path / "memory.pressure").read_text().splitlines():
                parts = line.split()
                if len(parts) >= 2 and parts[0] in ("some", "full"):
                    vals = {}
                    for token in parts[1:]:
                        if "=" in token:
                            k, v = token.split("=", 1)
                            with contextlib.suppress(ValueError):
                                vals[k] = float(v)
                    pressure[parts[0]] = vals
        return {
            "memory_current": self._int("memory.current"),
            "memory_peak": self._int("memory.peak"),
            "memory_max": (self.path / "memory.max").read_text().strip()
            if (self.path / "memory.max").exists() else None,
            "stat": stat,
            "events": events,
            "pressure": pressure,
            "cpu_usage_usec": cpu.get("usage_usec"),
            "io": io,
        }


def setup_cgroup_lab():
    root = Path("/sys/fs/cgroup")
    if not (root / "cgroup.controllers").is_file():
        raise RuntimeError("cgroup v2 not mounted at /sys/fs/cgroup")
    controllers = (root / "cgroup.controllers").read_text().split()
    if "memory" not in controllers:
        raise RuntimeError(f"cgroup v2 memory controller unavailable: {controllers}")
    sub = (root / "cgroup.subtree_control").read_text().split()
    if "memory" not in sub and "+memory" not in sub:
        try:
            (root / "cgroup.subtree_control").write_text("+memory")
        except OSError as error:
            raise RuntimeError(f"cannot enable memory in root subtree_control: {error}")
    base = root / f"lab226-{os.getpid()}-{int(time.time())}"
    base.mkdir()
    try:
        (base / "cgroup.subtree_control").write_text("+memory")
    except OSError as error:
        raise RuntimeError(f"cannot enable memory in lab cgroup subtree_control: {error}")
    if not (base / "memory.current").is_file():
        raise RuntimeError("created cgroup has no memory.current")
    return base


def new_scenario_cgroup(lab_base: Path, name: str):
    path = lab_base / name
    path.mkdir()
    if not (path / "memory.current").is_file():
        raise RuntimeError(f"scenario cgroup {path} lacks memory.current (controller not delegated)")
    return Cgroup(path)


def cgroup_rel_path(cg: Cgroup):
    return "/" + str(cg.path.relative_to("/sys/fs/cgroup")).replace("\\", "/")


# ---------------------------------------------------------------------------
# process launch inside cgroup / process tree sampling
# ---------------------------------------------------------------------------

def launch_in_cgroup(cmd, env, cg: Cgroup, log_lines):
    procs = str(cg.path / "cgroup.procs")
    wrapped = ["/bin/sh", "-c", 'echo $$ > "$1"; shift; exec "$@"', "sh", procs] + cmd
    proc = subprocess.Popen(wrapped, cwd=str(ROOT), env=env, stdout=subprocess.PIPE,
                            stderr=subprocess.STDOUT, text=True, bufsize=1)

    def reader():
        try:
            for line in proc.stdout:
                log_lines.append(line.rstrip("\n"))
                if len(log_lines) > 400:
                    del log_lines[:100]
        except Exception:  # noqa: BLE001
            pass

    threading.Thread(target=reader, daemon=True).start()
    return proc


def pids_of_tree(root_pid):
    pids = [root_pid]
    try:
        entries = [e for e in os.listdir("/proc") if e.isdigit()]
    except OSError:
        return pids
    children = {}
    for entry in entries:
        try:
            with open(f"/proc/{entry}/stat", "r", encoding="ascii", errors="ignore") as fh:
                stat = fh.read()
            ppid = int(stat.rsplit(")", 1)[1].split()[1])
        except (OSError, ValueError, IndexError):
            continue
        children.setdefault(ppid, []).append(int(entry))
    stack = [root_pid]
    while stack:
        current = stack.pop()
        for child in children.get(current, []):
            pids.append(child)
            stack.append(child)
    return pids


def proc_mem_info(pid):
    out = {}
    with contextlib.suppress(OSError):
        for line in open(f"/proc/{pid}/status", "r", encoding="ascii", errors="ignore"):
            if line.startswith(("VmRSS:", "RssAnon:", "RssFile:", "VmHWM:", "Threads:")):
                key, _, rest = line.partition(":")
                val = rest.strip().split()
                if val:
                    try:
                        out[key] = int(val[0]) * (1024 if key != "Threads" else 1)
                    except ValueError:
                        pass
    with contextlib.suppress(OSError):
        for line in open(f"/proc/{pid}/smaps_rollup", "r", encoding="ascii", errors="ignore"):
            if line.startswith(("Pss:", "Private_Dirty:", "Private_Clean:", "Pss_Anon:", "Pss_File:")):
                key, _, rest = line.partition(":")
                val = rest.strip().split()
                if val:
                    try:
                        out[key] = int(val[0]) * 1024
                    except ValueError:
                        pass
    return out


def proc_io(pid):
    out = {}
    with contextlib.suppress(OSError):
        for line in open(f"/proc/{pid}/io", "r", encoding="ascii", errors="ignore"):
            key, _, raw = line.partition(":")
            with contextlib.suppress(ValueError):
                out[key] = int(raw.strip())
    return out


def proc_cpu_ticks(pid):
    try:
        with open(f"/proc/{pid}/stat", "r", encoding="ascii", errors="ignore") as fh:
            stat = fh.read()
        fields = stat.rsplit(")", 1)[1].split()
        return int(fields[11]) + int(fields[12])
    except (OSError, ValueError, IndexError):
        return 0


class TreeMonitor:
    """Samples cgroup v2 + process tree (RSS/PSS/CPU/IO) during a stage."""

    def __init__(self, cg: Cgroup, pid: int, interval=0.2):
        self.cg = cg
        self.pid = pid
        self.interval = interval
        self.stop_evt = threading.Event()
        self.peak = {}
        self.child_io = {"ops": 0, "chars": 0, "disk": 0, "wchars": 0, "wdisk": 0}
        self.child_seen = {}
        self.child_cpu_ticks = 0
        self.child_cpu_seen = {}
        self.mem_peak = {}
        self.thread = threading.Thread(target=self._loop, daemon=True)
        self.clk = os.sysconf("SC_CLK_TCK")

    def start(self):
        self.thread.start()

    def stop(self):
        self.stop_evt.set()
        self.thread.join(timeout=2)

    def _sample_tree(self):
        pids = pids_of_tree(self.pid)
        mem = {}
        for pid in pids:
            info = proc_mem_info(pid)
            if pid == self.pid:
                mem = info
                continue
            for k, v in info.items():
                mem[k] = mem.get(k, 0) + v
            io = proc_io(pid)
            if io:
                prev = self.child_seen.get(pid)
                cur = {"ops": io.get("syscr", 0), "chars": io.get("rchar", 0),
                       "disk": io.get("read_bytes", 0), "wchars": io.get("wchar", 0),
                       "wdisk": io.get("write_bytes", 0)}
                if prev is None:
                    self.child_io["ops"] += cur["ops"]; self.child_io["chars"] += cur["chars"]
                    self.child_io["disk"] += cur["disk"]; self.child_io["wchars"] += cur["wchars"]
                    self.child_io["wdisk"] += cur["wdisk"]
                elif cur["chars"] >= prev["chars"] and cur["ops"] >= prev["ops"]:
                    self.child_io["ops"] += cur["ops"] - prev["ops"]
                    self.child_io["chars"] += cur["chars"] - prev["chars"]
                    self.child_io["disk"] += max(0, cur["disk"] - prev["disk"])
                    self.child_io["wchars"] += cur["wchars"] - prev["wchars"]
                    self.child_io["wdisk"] += max(0, cur["wdisk"] - prev["wdisk"])
                self.child_seen[pid] = cur
            ticks = proc_cpu_ticks(pid)
            prev_ticks = self.child_cpu_seen.get(pid, 0)
            if ticks > prev_ticks:
                self.child_cpu_ticks += ticks - prev_ticks
            self.child_cpu_seen[pid] = ticks
        return mem

    def _loop(self):
        while not self.stop_evt.is_set():
            try:
                snap = self.cg.snapshot()
                stat = snap.get("stat", {})
                vals = {
                    "memory_current": snap.get("memory_current") or 0,
                    "file": stat.get("file", 0),
                    "active_file": stat.get("active_file", 0),
                    "inactive_file": stat.get("inactive_file", 0),
                    "anon": stat.get("anon", 0),
                    "kernel": stat.get("kernel", 0),
                    "shmem": stat.get("shmem", 0),
                }
                for k, v in vals.items():
                    self.peak[k] = max(self.peak.get(k, 0), v)
                mem = self._sample_tree()
                for k, v in mem.items():
                    if isinstance(v, (int, float)):
                        self.mem_peak[k] = max(self.mem_peak.get(k, 0), v)
            except Exception:  # noqa: BLE001
                pass
            self.stop_evt.wait(self.interval)

    def tree_totals(self):
        pids = pids_of_tree(self.pid)
        main_io = proc_io(self.pid)
        mem = {}
        for pid in pids:
            info = proc_mem_info(pid)
            if pid == self.pid:
                mem = info
            else:
                for k, v in info.items():
                    mem[k] = mem.get(k, 0) + v
        main_ticks = proc_cpu_ticks(self.pid)
        io = {
            "main_rchar": main_io.get("rchar", 0), "main_syscr": main_io.get("syscr", 0),
            "main_read_bytes": main_io.get("read_bytes", 0),
            "main_wchar": main_io.get("wchar", 0), "main_write_bytes": main_io.get("write_bytes", 0),
            "child_ops": self.child_io["ops"], "child_chars": self.child_io["chars"],
            "child_disk_bytes": self.child_io["disk"], "child_wchars": self.child_io["wchars"],
            "total_ops": main_io.get("syscr", 0) + self.child_io["ops"],
            "total_chars": main_io.get("rchar", 0) + self.child_io["chars"],
            "total_disk_bytes": main_io.get("read_bytes", 0) + self.child_io["disk"],
            "main_write_chars": main_io.get("wchar", 0) + self.child_io["wchars"],
            "main_write_disk_bytes": main_io.get("write_bytes", 0) + self.child_io["wdisk"],
        }
        cpu_seconds = (main_ticks + self.child_cpu_ticks) / self.clk
        return {"memory": mem, "io": io, "cpu_seconds": round(cpu_seconds, 3)}


# ---------------------------------------------------------------------------
# HTTP / server
# ---------------------------------------------------------------------------

def http_json(port, method, path, cookie="", body=None, timeout=60):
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
        return resp.status, raw, dict(resp.getheaders()), elapsed
    except Exception:  # noqa: BLE001
        return 0, b"", {}, (time.perf_counter() - started) * 1000
    finally:
        conn.close()


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


class StageServer:
    def __init__(self, binary: Path, data_dir: Path, cg: Cgroup, font_copy=None, extra_env=None):
        self.binary = binary
        self.data_dir = data_dir
        self.cg = cg
        self.font_copy = font_copy
        self.extra_env = extra_env or {}
        self.port = free_port()
        self.proc = None
        self.log_lines = []
        self.cookie = ""
        self.cgroup_member = None

    def launch(self):
        env = {k: v for k, v in os.environ.items() if not k.startswith(("JAVSP_", "PYTHONPATH"))}
        env.update({
            "JAVSP_WEB_DATA_DIR": str(self.data_dir),
            "JAVSP_WEB_PORT": str(self.port),
            "JAVSP_WEB_HOST": "127.0.0.1",
            "JAVSP_VENDOR_DIR": str(ROOT / "vendor" / "JavSP"),
            "JAVSP_FNOS_BRIDGE_ENABLED": "0",
            "JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE": "0",
            "JAVSP_FNOS_RUN_ON_START": "0",
            "JAVSP_WEB_DOCKER": "0",
            "PYTHONUTF8": "1",
        })
        if self.font_copy is not None:
            env["JAVSP_PREVIEW_FONT"] = str(self.font_copy)
        env.update(self.extra_env)
        version = (ROOT / "VERSION").read_text().strip() if (ROOT / "VERSION").is_file() else "dev"
        cmd = [str(self.binary), "-data-dir", str(self.data_dir),
               "-web-dir", str(ROOT / "javsp_web" / "web"),
               "-vendor-dir", str(ROOT / "vendor" / "JavSP"),
               "-novnc-dir", str(self.data_dir.parent / "novnc"),
               "-version", version, "-no-scheduler", "-no-task-workers"]
        self.proc = launch_in_cgroup(cmd, env, self.cg, self.log_lines)
        expected = cgroup_rel_path(self.cg)
        deadline = time.monotonic() + 5.0
        self.cgroup_member = ""
        while time.monotonic() < deadline:
            try:
                self.cgroup_member = Path(f"/proc/{self.proc.pid}/cgroup").read_text().strip()
            except OSError:
                self.cgroup_member = ""
            if expected in self.cgroup_member:
                break
            if self.proc.poll() is not None:
                break
            time.sleep(0.02)
        if expected not in self.cgroup_member:
            raise RuntimeError(f"server pid {self.proc.pid} not in target cgroup: "
                               f"{self.cgroup_member!r} expected {expected!r}")
        return self

    def wait_ready_login(self, timeout=60):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if self.proc.poll() is not None:
                tail = "\n".join(self.log_lines[-30:])
                raise RuntimeError(f"server exited {self.proc.returncode}: {tail}")
            status, _, _, _ = http_json(self.port, "GET", "/health", timeout=2)
            if status == 200:
                break
            time.sleep(0.05)
        else:
            tail = "\n".join(self.log_lines[-30:])
            raise RuntimeError(f"server health timeout: {tail}")
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=10)
        try:
            conn.request("POST", "/api/auth/login",
                         body=json.dumps({"username": "admin", "password": "admin"}).encode(),
                         headers={"Content-Type": "application/json"})
            resp = conn.getresponse()
            resp.read()
            cookie = resp.getheader("Set-Cookie", "")
            if resp.status != 200 or not cookie:
                raise RuntimeError(f"login failed: {resp.status} cookie={cookie!r}")
            self.cookie = cookie.split(";", 1)[0]
        finally:
            conn.close()
        return self

    def wait_index_ready(self, timeout=900):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if self.proc.poll() is not None:
                tail = "\n".join(self.log_lines[-30:])
                raise RuntimeError(f"server exited while waiting index: {self.proc.returncode}: {tail}")
            status, raw, _, _ = http_json(self.port, "GET", "/api/image-search/status",
                                          cookie=self.cookie, timeout=5)
            try:
                state = json.loads(raw)
            except ValueError:
                state = {}
            if status == 200 and state.get("ready"):
                return state
            time.sleep(0.15)
        raise RuntimeError("image index did not become ready")

    def stop(self):
        if self.proc and self.proc.poll() is None:
            self.proc.terminate()
            try:
                self.proc.wait(timeout=8)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait(timeout=5)
        self.proc = None


# ---------------------------------------------------------------------------
# fixture
# ---------------------------------------------------------------------------

def seed_fixture(fixture_dir: Path, films: int, stills: int, width: int, height: int):
    if fixture_dir.exists():
        shutil.rmtree(fixture_dir)
    fixture_dir.parent.mkdir(parents=True, exist_ok=True)
    env = {k: v for k, v in os.environ.items() if not k.startswith(("JAVSP_", "PYTHONPATH"))}
    env["PYTHONUTF8"] = "1"
    ffmpeg = shutil.which("ffmpeg")
    if not ffmpeg:
        raise RuntimeError("ffmpeg not found")
    result = subprocess.run(
        [sys.executable, "-c", bfp.SEED_SOURCE, str(fixture_dir), str(ROOT),
         str(films), str(stills), str(width), str(height), ffmpeg],
        cwd=str(ROOT), env=env, capture_output=True, text=True, timeout=1200)
    if result.returncode != 0:
        raise RuntimeError(f"seed failed: {result.stdout}\n{result.stderr}")
    manifest = json.loads(result.stdout.strip().splitlines()[-1])
    return manifest


def find_font_copy(fixture_dir: Path):
    for candidate in FONT_CANDIDATES:
        p = Path(candidate)
        if p.is_file() and p.stat().st_size > 0:
            target_dir = fixture_dir.parent / "private-font"
            target_dir.mkdir(exist_ok=True)
            target = target_dir / p.name
            if not target.exists():
                shutil.copyfile(p, target)
            return target, p
    return None, None


# ---------------------------------------------------------------------------
# stage execution
# ---------------------------------------------------------------------------

def summary_times(values):
    return bfp.summarize_times(values)



def db_counts(data_dir: Path):
    out = {}
    for label, name, query in (
            ("image_search_rows", "image-search.sqlite3", "SELECT count(*) FROM images"),
            ("video_bindings", "image-search.sqlite3", "SELECT count(*) FROM video_bindings"),
            ("still_decision_rows", "still-decisions.sqlite3", "SELECT count(*) FROM still_decisions")):
        path = data_dir / name
        if not path.is_file():
            out[label] = 0
            continue
        try:
            conn = sqlite3.connect(f"file:{path}?mode=ro", uri=True)
            out[label] = conn.execute(query).fetchone()[0]
            conn.close()
        except Exception:  # noqa: BLE001
            out[label] = None
    return out



def manifest_video_paths(manifest):
    out = []
    for film in manifest.get("films", []):
        video = film.get("video")
        if video:
            out.append(Path(video))
    return out


def video_resident_bytes(paths):
    return sum(mincore_resident_bytes(p) for p in paths if p.is_file())


def media_index_rows(data_dir: Path):
    path = data_dir / "media_index.db"
    if not path.is_file():
        return 0
    try:
        conn = sqlite3.connect(f"file:{path}?mode=ro", uri=True)
        rows = conn.execute("SELECT count(*) FROM media").fetchone()[0]
        conn.close()
        return rows
    except Exception:  # noqa: BLE001
        return None


class Scenario:
    def __init__(self, name, work: Path, cg: Cgroup, version_binary: Path, bin_a: Path,
                 films=30, stills=12, width=1920, height=1080, idle_seconds=600):
        self.name = name
        self.work = work
        self.fixture = work / name / "fixture"
        self.cg = cg
        self.binary = version_binary
        self.bin_a = bin_a
        self.films = films
        self.stills = stills
        self.width = width
        self.height = height
        self.idle_seconds = idle_seconds
        self.manifest = None
        self.font_copy = None
        self.font_source = None
        self.data_dir = None
        self.stages = []
        self.drops = []

    def prepare(self):
        self.work.mkdir(parents=True, exist_ok=True)
        self.manifest = seed_fixture(self.fixture, self.films, self.stills, self.width, self.height)
        self.data_dir = self.fixture / "data"
        self.font_copy, self.font_source = find_font_copy(self.fixture)
        if self.name == "existing":
            # Prebuilt index built by version A on this exact media copy (no still decisions).
            prep = self.dir_prep()
            self._prebuild_index(prep)

    def dir_prep(self):
        return self.work / self.name / "prep"

    def _prebuild_index(self, prep_dir):
        """Build image-search.sqlite3 with version A on this exact media copy.

        Runs in the harness cgroup (not measured); afterwards the scenario
        pre-cold pass drops these private files' page cache so the measured
        cgroup starts clean."""
        data = self.data_dir
        for name in ("image-search.sqlite3", "image-search.sqlite3-wal", "image-search.sqlite3-shm",
                     "still-decisions.sqlite3", "still-decisions.sqlite3-wal", "still-decisions.sqlite3-shm"):
            with contextlib.suppress(OSError):
                (data / name).unlink()
        port = free_port()
        env = {k: v for k, v in os.environ.items() if not k.startswith(("JAVSP_", "PYTHONPATH"))}
        env.update({
            "JAVSP_WEB_DATA_DIR": str(data), "JAVSP_WEB_PORT": str(port),
            "JAVSP_WEB_HOST": "127.0.0.1", "JAVSP_VENDOR_DIR": str(ROOT / "vendor" / "JavSP"),
            "JAVSP_FNOS_BRIDGE_ENABLED": "0", "JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE": "0",
            "JAVSP_FNOS_RUN_ON_START": "0", "JAVSP_WEB_DOCKER": "0", "PYTHONUTF8": "1",
        })
        version = (ROOT / "VERSION").read_text().strip() if (ROOT / "VERSION").is_file() else "dev"
        cmd = [str(self.bin_a), "-data-dir", str(data),
               "-web-dir", str(ROOT / "javsp_web" / "web"),
               "-vendor-dir", str(ROOT / "vendor" / "JavSP"),
               "-novnc-dir", str(self.fixture / "novnc"),
               "-version", version, "-no-scheduler", "-no-task-workers"]
        proc = subprocess.Popen(cmd, cwd=str(ROOT), env=env, stdout=subprocess.DEVNULL,
                                stderr=subprocess.DEVNULL)
        try:
            deadline = time.monotonic() + 900
            while time.monotonic() < deadline:
                if proc.poll() is not None:
                    raise RuntimeError(f"prebuild server exited {proc.returncode}")
                status, _, _, _ = http_json(port, "GET", "/health", timeout=2)
                if status == 200:
                    break
                time.sleep(0.05)
            else:
                raise RuntimeError("prebuild server health timeout")
            conn = http.client.HTTPConnection("127.0.0.1", port, timeout=10)
            try:
                conn.request("POST", "/api/auth/login",
                             body=json.dumps({"username": "admin", "password": "admin"}).encode(),
                             headers={"Content-Type": "application/json"})
                resp = conn.getresponse(); resp.read()
                cookie = resp.getheader("Set-Cookie", "").split(";", 1)[0]
                if resp.status != 200 or not cookie:
                    raise RuntimeError(f"prebuild login failed: {resp.status}")
            finally:
                conn.close()
            while time.monotonic() < deadline:
                if proc.poll() is not None:
                    raise RuntimeError(f"prebuild server exited {proc.returncode}")
                status, raw, _, _ = http_json(port, "GET", "/api/image-search/status", cookie=cookie, timeout=5)
                try:
                    state = json.loads(raw)
                except ValueError:
                    state = {}
                if status == 200 and state.get("ready"):
                    return state
                time.sleep(0.15)
            raise RuntimeError("prebuild index timeout")
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=8)
                except subprocess.TimeoutExpired:
                    proc.kill(); proc.wait(timeout=5)

    def pre_cold(self):
        dropped = drop_private_fixture(self.fixture, self.font_copy)
        self.drops.append({"when": "before_scenario", **dropped})
        return dropped

    def drop_between(self, label):
        before = self.cg.snapshot()
        dropped = drop_private_fixture(self.fixture, self.font_copy)
        after = self.cg.snapshot()
        event = {"when": label, "cgroup_before": before, "cgroup_after": after, **dropped}
        self.drops.append(event)
        return event

    def _start_and_run(self, stage_name, fn, keep_running=False, index_stage=False, drop_label=None):
        cg_before = self.cg.snapshot()
        res_before = scan_residency(self.fixture, self.font_copy)
        server = StageServer(self.binary, self.data_dir, self.cg, font_copy=self.font_copy)
        started = time.perf_counter()
        server.launch()
        monitor = TreeMonitor(self.cg, server.proc.pid)
        monitor.start()
        io_before = monitor.tree_totals()
        try:
            server.wait_ready_login()
            extra = {}
            ready_state = server.wait_index_ready(timeout=900)
            extra["index_state"] = {k: ready_state.get(k) for k in
                                    ("state", "ready", "images", "films", "skipped", "scanned_films")}
            if index_stage:
                extra.update(db_counts(self.data_dir))
            ready_s = time.perf_counter() - started
            load_start = time.perf_counter() if not index_stage else started
            timings = {}
            statuses = {}
            extra.update(fn(server, timings, statuses) or {})
            load_end = time.perf_counter()
            if index_stage:
                load_seconds = time.perf_counter() - started
            else:
                load_seconds = load_end - load_start
            time.sleep(0.25)
            monitor.stop()
            io_after = monitor.tree_totals()
            cg_after = self.cg.snapshot()
            res_after = scan_residency(self.fixture, self.font_copy)
            result = {
                "stage": stage_name,
                "ready_seconds": round(ready_s, 3),
                "load_seconds": round(load_seconds, 3),
                "total_seconds": round(time.perf_counter() - started, 3),
                "cgroup_member": server.cgroup_member.splitlines()[0] if server.cgroup_member else "",
                "cgroup_before": cg_before,
                "cgroup_after": cg_after,
                "cgroup_peak": _peak_view(monitor.peak, cg_after),
                "cgroup_delta": _cg_delta(cg_before, cg_after),
                "residency_before": res_before,
                "residency_after": res_after,
                "residency_delta": _res_delta(res_before, res_after),
                "unaccounted_file_bytes": _unaccounted(cg_after, res_after),
                "io_delta": _io_delta(io_before.get("io", {}), io_after.get("io", {})),
                "cpu_seconds": round(io_after.get("cpu_seconds", 0) - io_before.get("cpu_seconds", 0), 3),
                "process_memory_peak": monitor.mem_peak,
                "process_memory_after": io_after.get("memory", {}),
                "timings_ms": {k: summary_times(v) for k, v in timings.items()},
                "statuses": {k: sorted(set(v)) for k, v in statuses.items()},
                "extra": extra,
            }
        except Exception:
            monitor.stop()
            server.stop()
            raise
        if keep_running:
            return result, server, monitor, res_after
        server.stop()
        time.sleep(0.1)
        result["cgroup_post_stop"] = self.cg.snapshot()
        result["residency_post_stop"] = scan_residency(self.fixture, self.font_copy)
        return result, None, None, None

    def run(self):
        self.stages = []
        # pre-cold verify
        drop = self.pre_cold()
        video_paths = manifest_video_paths(self.manifest)
        scenario_meta = {"name": self.name, "pre_cold": drop,
                         "fixture_manifest": {k: self.manifest.get(k) for k in ("total_media_bytes",)},
                         "videos": {"count": len(video_paths),
                                    "total_bytes": sum(p.stat().st_size for p in video_paths if p.is_file()),
                                    "resident_bytes_after_pre_cold": video_resident_bytes(video_paths)},
                         "media_index_rows": media_index_rows(self.data_dir),
                         "font_source": str(self.font_source) if self.font_source else None,
                         "font_copy": str(self.font_copy) if self.font_copy else None}
        cg_start = self.cg.snapshot()
        manifest = self.manifest

        def overview_stage(server, timings, statuses):
            for _ in range(3):
                status, _, _, elapsed = http_json(server.port, "GET",
                                                  "/api/tasks?view=overview&limit=30&offset=0",
                                                  cookie=server.cookie)
                timings.setdefault("overview", []).append(elapsed)
                statuses.setdefault("overview", []).append(status)
            return {}

        def browse_stage(server, timings, statuses):
            for film in manifest["films"]:
                for label, method, path, body in bfp.detail_page_requests(film):
                    status, raw, _, elapsed = http_json(server.port, method, path, cookie=server.cookie,
                                                        body=body, timeout=60)
                    timings.setdefault(label, []).append(elapsed)
                    statuses.setdefault(label, []).append(status)
                    if status == 0:
                        raise RuntimeError(f"request failed status 0: {label} {path}")
            return {}

        def preview_stage(server, timings, statuses):
            out = {"preview": {}}
            targets = [f for f in manifest["films"] if not f.get("has_preview", True)][:2]
            for film in targets:
                status, _, _, elapsed = http_json(server.port, "POST", f"/api/tasks/{film['id']}/preview",
                                                  cookie=server.cookie, body={}, timeout=30)
                timings.setdefault("preview_queue", []).append(elapsed)
                statuses.setdefault("preview_queue", []).append(status)
                deadline = time.monotonic() + 180
                state = {}
                while time.monotonic() < deadline:
                    status, raw, _, elapsed = http_json(server.port, "GET",
                                                        f"/api/tasks/{film['id']}/preview/status",
                                                        cookie=server.cookie)
                    timings.setdefault("preview_status", []).append(elapsed)
                    statuses.setdefault("preview_status", []).append(status)
                    try:
                        state = json.loads(raw)
                    except ValueError:
                        state = {}
                    if state.get("status") in ("done", "failed", "missing") or state.get("ready"):
                        break
                    time.sleep(0.2)
                status, raw, _, elapsed = http_json(server.port, "GET", f"/api/tasks/{film['id']}/preview",
                                                    cookie=server.cookie)
                timings.setdefault("preview_image", []).append(elapsed)
                statuses.setdefault("preview_image", []).append(status)
                out["preview"][film["code"]] = {
                    "status_code": status,
                    "terminal": state.get("status") if state else None,
                    "length": len(raw) if status == 200 else None,
                    "sha256": hashlib.sha256(raw).hexdigest() if status == 200 else None,
                }
            return out

        if self.name == "existing":
            # startup: wait ready only
            res, _, _, _ = self._start_and_run("startup", lambda s, t, st: {})
            self.stages.append(res)
            res, _, _, _ = self._start_and_run("list", overview_stage)
            self.stages.append(res)
            res, _, _, _ = self._start_and_run("browse30", browse_stage)
            self.stages.append(res)
            res, _, _, _ = self._start_and_run("browse30_warm", browse_stage)
            self.stages.append(res)
            self.drop_between("before_reclaimed")
            res, _, _, _ = self._start_and_run("browse30_reclaimed", browse_stage)
            self.stages.append(res)
            res, server, monitor, res_after = self._start_and_run("preview", preview_stage, keep_running=True)
            self.stages.append(res)
        else:
            res, _, _, _ = self._start_and_run("index", lambda s, t, st: {}, index_stage=True)
            self.stages.append(res)
            res, _, _, _ = self._start_and_run("browse30", browse_stage)
            self.stages.append(res)
            res, _, _, _ = self._start_and_run("browse30_warm", browse_stage)
            self.stages.append(res)
            self.drop_between("before_reclaimed")
            res, _, _, _ = self._start_and_run("browse30_reclaimed", browse_stage)
            self.stages.append(res)
            res, server, monitor, res_after = self._start_and_run("preview", preview_stage, keep_running=True)
            self.stages.append(res)

        # idle with the preview server still alive
        idle = self._observe_idle(server, manifest_video_paths(self.manifest))
        server.stop()
        time.sleep(0.2)
        idle["post_stop_cgroup"] = self.cg.snapshot()
        idle["post_stop_residency"] = scan_residency(self.fixture, self.font_copy)
        idle["post_stop_unaccounted_file_bytes"] = _unaccounted(idle["post_stop_cgroup"], idle["post_stop_residency"])
        return {"scenario": self.name, "meta": scenario_meta,
                "cgroup_start": cg_start, "stages": self.stages,
                "drops": self.drops, "idle": idle}

    def _observe_idle(self, server, video_paths):
        total = self.idle_seconds
        if total <= 0:
            return {"duration_seconds": 0, "checkpoints": [], "series": []}
        if total >= 600:
            checkpoints = [60, 300, 600]
        elif total >= 60:
            checkpoints = sorted({int(total // 3), int(2 * total // 3), int(total)})
        else:
            checkpoints = sorted({max(1, total / 3), max(2, 2 * total / 3), total})
        start = time.perf_counter()
        series = []
        cps = []
        next_sample = 0.0
        monitor = TreeMonitor(self.cg, server.proc.pid, interval=0.5)
        monitor.start()
        try:
            while True:
                elapsed = time.perf_counter() - start
                if elapsed >= total:
                    break
                if elapsed >= next_sample:
                    snap = self.cg.snapshot()
                    stat = snap.get("stat", {})
                    tree = monitor.tree_totals()
                    idx_state = ""
                    with contextlib.suppress(Exception):
                        st, raw, _, _ = http_json(server.port, "GET", "/api/image-search/status",
                                                  cookie=server.cookie, timeout=3)
                        if st == 200:
                            payload = json.loads(raw)
                            idx_state = f"{payload.get('last_finished_at')}|{payload.get('scanned_films')}|{payload.get('skipped')}"
                    series.append({
                        "t_s": round(elapsed, 1),
                        "memory_current": snap.get("memory_current"),
                        "file": stat.get("file"), "active_file": stat.get("active_file"),
                        "inactive_file": stat.get("inactive_file"),
                        "anon": stat.get("anon"), "kernel": stat.get("kernel"),
                        "shmem": stat.get("shmem"),
                        "cpu_usage_usec": snap.get("cpu_usage_usec"),
                        "video_resident": video_resident_bytes(video_paths),
                        "tree_pss": tree["memory"].get("Pss"),
                        "tree_rss": tree["memory"].get("VmRSS"),
                        "main_rchar": tree["io"].get("main_rchar"),
                        "main_read_bytes": tree["io"].get("main_read_bytes"),
                        "main_syscr": tree["io"].get("main_syscr"),
                        "index_state": idx_state,
                    })
                    next_sample = elapsed + (5.0 if total >= 60 else 1.0)
                for cp in checkpoints:
                    if elapsed >= cp and not any(c.get("t_target") == cp for c in cps):
                        snap = self.cg.snapshot()
                        res = scan_residency(self.fixture, self.font_copy)
                        tree = monitor.tree_totals()
                        idx_status = None
                        with contextlib.suppress(Exception):
                            st, raw, _, _ = http_json(server.port, "GET", "/api/image-search/status",
                                                      cookie=server.cookie, timeout=3)
                            if st == 200:
                                idx_status = json.loads(raw)
                        cps.append({
                            "t_target": cp,
                            "t_actual": round(elapsed, 2),
                            "cgroup": snap,
                            "residency": res,
                            "video_resident": video_resident_bytes(video_paths),
                            "index_status": idx_status,
                            "unaccounted_file_bytes": _unaccounted(snap, res),
                            "process": tree,
                        })
                time.sleep(0.2)
            # final snapshot at end
            snap = self.cg.snapshot()
            res = scan_residency(self.fixture, self.font_copy)
            tree = monitor.tree_totals()
            idx_status = None
            with contextlib.suppress(Exception):
                st, raw, _, _ = http_json(server.port, "GET", "/api/image-search/status",
                                          cookie=server.cookie, timeout=3)
                if st == 200:
                    idx_status = json.loads(raw)
            cps.append({"t_target": total, "t_actual": round(time.perf_counter() - start, 2),
                        "cgroup": snap, "residency": res,
                        "video_resident": video_resident_bytes(video_paths),
                        "index_status": idx_status,
                        "unaccounted_file_bytes": _unaccounted(snap, res),
                        "process": tree})
        finally:
            monitor.stop()
        return {"duration_seconds": total, "checkpoints": cps, "series": series}


def _peak_view(peak, final):
    out = {k: peak.get(k) for k in ("memory_current", "file", "active_file", "inactive_file",
                                    "anon", "kernel", "shmem")}
    if final.get("memory_peak") is not None:
        out["memory_peak_cgroup"] = final["memory_peak"]
    return out


def _cg_delta(before, after):
    out = {}
    for k in ("memory_current",):
        if before.get(k) is not None and after.get(k) is not None:
            out[k] = after[k] - before[k]
    for key in ("file", "active_file", "inactive_file", "anon", "kernel", "shmem",
                "file_dirty", "file_writeback", "slab", "sock", "file_mapped", "pagetables"):
        b = before.get("stat", {}).get(key)
        a = after.get("stat", {}).get(key)
        if a is not None:
            out[key] = a - (b or 0)
    if before.get("cpu_usage_usec") is not None and after.get("cpu_usage_usec") is not None:
        out["cpu_usage_usec"] = after["cpu_usage_usec"] - before["cpu_usage_usec"]
    io_b = before.get("io", {})
    io_a = after.get("io", {})
    out["io_read_bytes"] = sum(io_a.values()) - sum(io_b.values()) if io_a else None
    for k in set(io_a) | set(io_b):
        if k.startswith("read_bytes") or k.startswith("write_bytes") or k.startswith("rbytes") or k.startswith("wbytes"):
            out["io_" + k] = io_a.get(k, 0) - io_b.get(k, 0)
    ev_b = before.get("events", {})
    ev_a = after.get("events", {})
    if ev_a:
        out["events_delta"] = {k: ev_a.get(k, 0) - ev_b.get(k, 0) for k in ev_a}
    return out


def _res_delta(before, after):
    out = {}
    for cat in sorted(set(before) | set(after)):
        b = before.get(cat, {}).get("resident_bytes", 0)
        a = after.get(cat, {}).get("resident_bytes", 0)
        out[cat] = {"resident_before": b, "resident_after": a, "delta": a - b}
    return out


def _unaccounted(cg_snap, res):
    file_bytes = cg_snap.get("stat", {}).get("file")
    if file_bytes is None:
        return None
    fixture_res = sum(v["resident_bytes"] for v in res.values())
    return {"cgroup_file": file_bytes, "fixture_resident": fixture_res,
            "other_file": file_bytes - fixture_res}


def _io_delta(before, after):
    if not before or not after:
        return {"note": "missing io samples"}
    out = {}
    for key in ("main_rchar", "main_syscr", "main_read_bytes", "main_wchar", "main_write_bytes",
                "child_ops", "child_chars", "child_disk_bytes", "child_wchars",
                "total_ops", "total_chars", "total_disk_bytes",
                "main_write_chars", "main_write_disk_bytes"):
        out[key] = after.get(key, 0) - before.get(key, 0)
    return out


# ---------------------------------------------------------------------------
# self-test: isolated cgroup + first-touch accounting + mincore + drop
# ---------------------------------------------------------------------------

def selftest(lab_base: Path, work: Path):
    work.mkdir(parents=True, exist_ok=True)
    cg = new_scenario_cgroup(lab_base, "selftest")
    sibling = new_scenario_cgroup(lab_base, "selftest-sibling")
    target = work / "selftest-privat.bin"
    size = 32 * 1024 * 1024
    with open(target, "wb") as fh:
        chunk = b"lab226-selftest-" * 65536  # 1 MiB
        for _ in range(size // len(chunk)):
            fh.write(chunk)
        fh.flush()
        os.fsync(fh.fileno())
    # drop pages written by the harness
    fadvise_drop_file(target)
    time.sleep(0.1)
    resident_before = mincore_resident_bytes(target)
    cg_before = cg.snapshot()
    sib_before = sibling.snapshot()

    # child in the isolated cgroup reads the private file
    helper = (
        "import sys\n"
        f"p={str(target)!r}\n"
        "with open(p,'rb') as f:\n"
        "    data=f.read()\n"
        "print('bytes', len(data))\n"
        "print('cgroup', open('/proc/self/cgroup').read().strip())\n"
    )
    procs = str(cg.path / "cgroup.procs")
    wrapped = ["/bin/sh", "-c", 'echo $$ > "$1"; shift; exec "$@"', "sh", procs,
               sys.executable, "-c", helper]
    started = time.perf_counter()
    out = subprocess.run(wrapped, capture_output=True, text=True, timeout=60)
    child_elapsed = round(time.perf_counter() - started, 3)
    time.sleep(0.2)
    resident_after_read = mincore_resident_bytes(target)
    cg_after = cg.snapshot()
    sib_after = sibling.snapshot()
    # drop and verify charge released
    fadvise_drop_file(target)
    time.sleep(0.3)
    resident_after_drop = mincore_resident_bytes(target)
    cg_after_drop = cg.snapshot()
    sib_after_drop = sibling.snapshot()

    file_before = cg_before.get("stat", {}).get("file", 0)
    file_after = cg_after.get("stat", {}).get("file", 0)
    file_drop = cg_after_drop.get("stat", {}).get("file", 0)
    sib_file = sib_after.get("stat", {}).get("file", 0) - sib_before.get("stat", {}).get("file", 0)
    result = {
        "target_size": size,
        "child_exit": out.returncode,
        "child_stdout": out.stdout.strip().splitlines()[:4],
        "child_stderr": out.stderr.strip()[-300:],
        "child_elapsed_s": child_elapsed,
        "cgroup_expected_rel": cgroup_rel_path(cg),
        "member_ok": cgroup_rel_path(cg) in out.stdout,
        "mincore_before_read": resident_before,
        "mincore_after_read": resident_after_read,
        "mincore_after_drop": resident_after_drop,
        "cgroup_file_before": file_before,
        "cgroup_file_after_read": file_after,
        "cgroup_file_delta_after_read": file_after - file_before,
        "cgroup_file_after_drop": file_drop,
        "cgroup_current_after_read": cg_after.get("memory_current"),
        "sibling_file_delta_after_read": sib_file,
        "sibling_memory_current": sib_after.get("memory_current"),
        "events_after_read": cg_after.get("events"),
        "checks": {
            "member_ok": cgroup_rel_path(cg) in out.stdout,
            "child_exit_zero": out.returncode == 0,
            "mincore_cold_before": resident_before == 0,
            "mincore_first_touch": resident_after_read >= int(size * 0.9),
            "cgroup_first_touch": file_after - file_before >= int(size * 0.9),
            "sibling_not_charged": sib_file == 0,
            "drop_releases": resident_after_drop == 0 and (file_drop - file_before) <= (1 << 20),
        },
    }
    result["ok"] = all(result["checks"].values())
    return result


# ---------------------------------------------------------------------------
# main
# ---------------------------------------------------------------------------

def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True, choices=sorted(VERSIONS))
    parser.add_argument("--bin-target", required=True)
    parser.add_argument("--bin-a", required=True)
    parser.add_argument("--work", required=True)
    parser.add_argument("--out", required=True)
    parser.add_argument("--films", type=int, default=30)
    parser.add_argument("--stills", type=int, default=12)
    parser.add_argument("--width", type=int, default=1920)
    parser.add_argument("--height", type=int, default=1080)
    parser.add_argument("--idle-seconds", type=float, default=600)
    parser.add_argument("--selftest-only", action="store_true")
    args = parser.parse_args(argv)

    work = Path(args.work)
    work.mkdir(parents=True, exist_ok=True)
    out_path = Path(args.out)
    out_path.parent.mkdir(parents=True, exist_ok=True)
    started_utc = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    payload = {
        "meta": {
            "generated_utc": started_utc,
            "version": args.version,
            "commit": VERSIONS[args.version],
            "bin_target": str(Path(args.bin_target).resolve()),
            "bin_target_sha256": sha256_file(args.bin_target),
            "bin_a_sha256": sha256_file(args.bin_a),
            "kernel": os.uname().release,
            "python": sys.version.split()[0],
            "cpu_count": os.cpu_count(),
            "idle_seconds": args.idle_seconds,
            "fixture": {"films": args.films, "stills": args.stills,
                        "width": args.width, "height": args.height},
            "selftest": None,
            "limitations": [],
        },
        "scenarios": {},
    }
    try:
        lab_base = setup_cgroup_lab()
        payload["meta"]["cgroup_lab"] = str(lab_base)
        payload["meta"]["self_cgroup"] = Path("/proc/self/cgroup").read_text().strip()
        st = selftest(lab_base, work / "selftest")
        payload["meta"]["selftest"] = st
        print(f"[selftest] ok={st['ok']} checks={st['checks']}", flush=True)
        if not st["ok"]:
            payload["meta"]["error"] = "SELFTEST_FAILED: refusing to report file-page conclusions"
            out_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")
            eprint("SELFTEST_FAILED: refusing to report file-page conclusions")
            return 2
        if args.selftest_only:
            out_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")
            return 0
        for scenario_name in ("existing", "new"):
            cg = new_scenario_cgroup(lab_base, scenario_name)
            scenario = Scenario(scenario_name, work, cg, Path(args.bin_target), Path(args.bin_a),
                                films=args.films, stills=args.stills, width=args.width,
                                height=args.height, idle_seconds=args.idle_seconds)
            print(f"[scenario] {scenario_name}: preparing fixture + cgroup {cg.path}", flush=True)
            scenario.prepare()
            result = scenario.run()
            payload["scenarios"][scenario_name] = result
            # checkpoint write after each scenario
            out_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")
            print(f"[scenario] {scenario_name} done; stages={len(result['stages'])}", flush=True)
            for stage in result["stages"]:
                print(f"  {stage['stage']}: load={stage['load_seconds']}s "
                      f"file={stage['cgroup_after'].get('stat', {}).get('file')} "
                      f"delta_file={stage['cgroup_delta'].get('file')}", flush=True)
        payload["meta"]["generated_utc_end"] = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        out_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")
        return 0
    except SystemExit:
        raise
    except Exception as error:  # noqa: BLE001
        payload["meta"]["error"] = repr(error)
        payload["meta"]["generated_utc_end"] = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        out_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")
        raise


if __name__ == "__main__":
    sys.exit(main())