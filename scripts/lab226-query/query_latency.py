#!/usr/bin/env python3
"""Batch-1 release gate: image-search query tail latency, main vs candidate.

Same machine, same fixture, same prebuilt index content (main builds the db,
the candidate reuses a byte-copy of it with image-search-settings.json
{"enabled": true}). Both servers run at the same time and every measured round
queries both with the same image, alternating which binary goes first to cancel
ordering/thermal bias. All response bodies must be byte-identical.

Warmup rounds are discarded; two measured blocks (reverse in-round order)
report p50/p95/p99/max per binary and the candidate/main p95 ratio.
Exit 1 when a response differs, a request fails, or the candidate p95 is more
than 10% slower than main.
"""
from __future__ import annotations

import argparse
import contextlib
import datetime
import hashlib
import http.client
import json
import os
import shutil
import subprocess
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
sys.path.insert(0, str(ROOT / "scripts" / "lab226"))
import linux_filepages as lf  # noqa: E402


class PlainServer:
    def __init__(self, binary: Path, data_dir: Path, extra_env=None):
        self.binary = binary
        self.data_dir = data_dir
        self.extra_env = extra_env or {}
        self.port = lf.free_port()
        self.proc = None
        self.cookie = ""
        self.log_lines = []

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
        env.update(self.extra_env)
        version = (ROOT / "VERSION").read_text().strip() if (ROOT / "VERSION").is_file() else "dev"
        cmd = [str(self.binary), "-data-dir", str(self.data_dir),
               "-web-dir", str(ROOT / "javsp_web" / "web"),
               "-vendor-dir", str(ROOT / "vendor" / "JavSP"),
               "-novnc-dir", str(self.data_dir.parent / "novnc"),
               "-version", version, "-no-scheduler", "-no-task-workers"]
        self.proc = subprocess.Popen(cmd, cwd=str(ROOT), env=env, stdout=subprocess.PIPE,
                                     stderr=subprocess.STDOUT, text=True, bufsize=1)

        def reader():
            try:
                for line in self.proc.stdout:
                    self.log_lines.append(line.rstrip("\n"))
                    if len(self.log_lines) > 400:
                        del self.log_lines[:100]
            except Exception:  # noqa: BLE001
                pass

        import threading
        threading.Thread(target=reader, daemon=True).start()
        self.wait_ready_login()
        return self

    def wait_ready_login(self, timeout=90):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if self.proc.poll() is not None:
                raise RuntimeError(f"server exited {self.proc.returncode}: {self.log_lines[-20:]}")
            status, _, _, _ = lf.http_json(self.port, "GET", "/health", timeout=2)
            if status == 200:
                break
            time.sleep(0.05)
        else:
            raise RuntimeError(f"server health timeout: {self.log_lines[-20:]}")
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=10)
        try:
            conn.request("POST", "/api/auth/login",
                         body=json.dumps({"username": "admin", "password": "admin"}).encode(),
                         headers={"Content-Type": "application/json"})
            resp = conn.getresponse()
            resp.read()
            cookie = resp.getheader("Set-Cookie", "")
            if resp.status != 200 or not cookie:
                raise RuntimeError(f"login failed: {resp.status}")
            self.cookie = cookie.split(";", 1)[0]
        finally:
            conn.close()
        return self

    def wait_index_ready(self, timeout=600):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if self.proc.poll() is not None:
                raise RuntimeError(f"server exited waiting index: {self.proc.returncode}: {self.log_lines[-20:]}")
            status, raw, _, _ = lf.http_json(self.port, "GET", "/api/image-search/status", cookie=self.cookie, timeout=5)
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


def query(port, cookie, body):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=60)
    started = time.perf_counter()
    try:
        conn.request("POST", "/api/image-search/query", body=body,
                     headers={"Accept": "application/json", "Cookie": cookie,
                              "Content-Type": "image/jpeg"})
        resp = conn.getresponse()
        raw = resp.read()
        elapsed = (time.perf_counter() - started) * 1000
        return resp.status, raw, elapsed
    except Exception:  # noqa: BLE001
        return 0, b"", (time.perf_counter() - started) * 1000
    finally:
        conn.close()


def pct(values, p):
    ordered = sorted(values)
    if not ordered:
        return None
    rank = max(0, min(len(ordered) - 1, int(-(-p / 100.0 * len(ordered) // 1)) - 1))
    return round(ordered[rank], 2)


def stats(values):
    if not values:
        return {"n": 0}
    return {"n": len(values), "p50_ms": pct(values, 50), "p95_ms": pct(values, 95),
            "p99_ms": pct(values, 99), "max_ms": round(max(values), 2),
            "mean_ms": round(sum(values) / len(values), 2)}


def main(argv=None):
    p = argparse.ArgumentParser()
    p.add_argument("--main-bin", required=True)
    p.add_argument("--cand-bin", required=True)
    p.add_argument("--main-sha", required=True)
    p.add_argument("--cand-sha", required=True)
    p.add_argument("--work", required=True)
    p.add_argument("--out", required=True)
    p.add_argument("--films", type=int, default=30)
    p.add_argument("--stills", type=int, default=12)
    p.add_argument("--width", type=int, default=1920)
    p.add_argument("--height", type=int, default=1080)
    p.add_argument("--warmup-rounds", type=int, default=20)
    p.add_argument("--rounds-per-block", type=int, default=120)
    args = p.parse_args(argv)
    work = Path(args.work)
    work.mkdir(parents=True, exist_ok=True)
    out_path = Path(args.out)
    out_path.parent.mkdir(parents=True, exist_ok=True)
    payload = {
        "meta": {
            "generated_utc": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
            "main_sha": args.main_sha, "cand_sha": args.cand_sha,
            "main_bin_sha256": lf.sha256_file(args.main_bin),
            "cand_bin_sha256": lf.sha256_file(args.cand_bin),
            "kernel": os.uname().release, "cpu_count": os.cpu_count(),
            "fixture": {"films": args.films, "stills": args.stills,
                        "width": args.width, "height": args.height},
            "warmup_rounds": args.warmup_rounds,
            "rounds_per_block": args.rounds_per_block,
            "design": "same fixture + same prebuilt index content; main and candidate servers "
                      "alive simultaneously; each round queries both with the same poster image, "
                      "alternating which binary is first; 2 blocks with reversed in-round order",
        },
        "blocks": [], "warmup": {}, "identical_responses": 0, "mismatches": [],
    }
    servers = []
    try:
        fixture = work / "fixture"
        print(f"[seed] {fixture}", flush=True)
        manifest = lf.seed_fixture(fixture, args.films, args.stills, args.width, args.height)
        data_main = fixture / "data"
        for name in ("image-search.sqlite3", "image-search.sqlite3-wal", "image-search.sqlite3-shm",
                     "image-search.sqlite3-journal", "image-search-settings.json",
                     "still-decisions.sqlite3", "still-decisions.sqlite3-wal", "still-decisions.sqlite3-shm"):
            with contextlib.suppress(OSError):
                (data_main / name).unlink()
        # 1) main builds the index for this exact media fixture.
        print("[prebuild] main builds index", flush=True)
        builder = PlainServer(Path(args.main_bin), data_main)
        builder.launch()
        state = builder.wait_index_ready(timeout=900)
        builder.stop()
        time.sleep(0.3)
        payload["meta"]["prebuild_state"] = {k: state.get(k) for k in
                                             ("state", "ready", "images", "films", "skipped", "scanned_films")}
        db = data_main / "image-search.sqlite3"
        payload["meta"]["index_db_sha256"] = lf.sha256_file(db) if db.is_file() else None
        payload["meta"]["index_db_bytes"] = db.stat().st_size if db.is_file() else None

        # 2) candidate gets a byte-copy of the same data dir + explicit enable.
        data_cand = work / "data-candidate"
        if data_cand.exists():
            shutil.rmtree(data_cand)
        shutil.copytree(data_main, data_cand)
        (data_cand / "image-search-settings.json").write_text(
            json.dumps({"enabled": True}), encoding="utf-8")
        payload["meta"]["candidate_settings"] = json.loads(
            (data_cand / "image-search-settings.json").read_text(encoding="utf-8"))
        payload["meta"]["candidate_index_db_sha256_before"] = lf.sha256_file(data_cand / "image-search.sqlite3")

        # 3) both servers alive at the same time, same machine.
        main_srv = PlainServer(Path(args.main_bin), data_main).launch()
        servers.append(main_srv)
        main_state = main_srv.wait_index_ready(timeout=900)
        cand_srv = PlainServer(Path(args.cand_bin), data_cand).launch()
        servers.append(cand_srv)
        cand_state = cand_srv.wait_index_ready(timeout=900)
        payload["meta"]["main_state"] = {k: main_state.get(k) for k in
                                         ("state", "ready", "images", "films", "skipped", "scanned_films")}
        payload["meta"]["cand_state"] = {k: cand_state.get(k) for k in
                                         ("state", "ready", "images", "films", "skipped", "scanned_films")}

        posters = [Path(f["folder"]) / "poster.jpg" for f in manifest["films"]]
        images = [p.read_bytes() for p in posters if p.is_file()]
        if not images:
            raise RuntimeError("no query images in fixture")
        payload["meta"]["query_images"] = len(images)

        def one_pair(index, main_first):
            body = images[index % len(images)]
            order = (("main", main_srv), ("cand", cand_srv)) if main_first else \
                    (("cand", cand_srv), ("main", main_srv))
            results = {}
            for label, srv in order:
                status, raw, ms = query(srv.port, srv.cookie, body)
                results[label] = (status, raw, ms)
            return results

        # warmup (discarded)
        warm = {"main": [], "cand": []}
        for round_index in range(args.warmup_rounds):
            res = one_pair(round_index, round_index % 2 == 0)
            for label in ("main", "cand"):
                warm[label].append(res[label][2])
        payload["warmup"] = {label: stats(values) for label, values in warm.items()}

        measured = {"main": [], "cand": []}
        per_block = []
        for block_index in range(2):
            block = {"block": block_index + 1, "main": [], "cand": []}
            for round_index in range(args.rounds_per_block):
                main_first = (round_index % 2 == 0) if block_index == 0 else (round_index % 2 == 1)
                res = one_pair((block_index * args.rounds_per_block + round_index), main_first)
                m_status, m_raw, m_ms = res["main"]
                c_status, c_raw, c_ms = res["cand"]
                block["main"].append(m_ms)
                block["cand"].append(c_ms)
                measured["main"].append(m_ms)
                measured["cand"].append(c_ms)
                if m_status != 200 or c_status != 200:
                    payload["mismatches"].append({"round": round_index, "block": block_index + 1,
                                                  "kind": "status", "main": m_status, "cand": c_status})
                elif m_raw != c_raw:
                    payload["mismatches"].append({
                        "round": round_index, "block": block_index + 1, "kind": "body",
                        "main_sha": hashlib.sha256(m_raw).hexdigest(), "cand_sha": hashlib.sha256(c_raw).hexdigest(),
                        "main_len": len(m_raw), "cand_len": len(c_raw)})
                else:
                    payload["identical_responses"] += 1
            per_block.append({"block": block_index + 1,
                              "main": stats(block["main"]), "cand": stats(block["cand"])})
        payload["blocks"] = per_block
        payload["measured"] = {label: stats(values) for label, values in measured.items()}
        main_p95 = payload["measured"]["main"]["p95_ms"]
        cand_p95 = payload["measured"]["cand"]["p95_ms"]
        ratio = (cand_p95 / main_p95) if main_p95 else None
        payload["comparison"] = {
            "main_p95_ms": main_p95, "cand_p95_ms": cand_p95,
            "cand_over_main_p95": round(ratio, 4) if ratio else None,
            "cand_slower_pct": round((ratio - 1) * 100, 2) if ratio else None,
            "gate": "cand p95 <= main p95 * 1.10 and all responses identical",
        }
        ok = (not payload["mismatches"]) and ratio is not None and ratio <= 1.10
        payload["verdict"] = "PASS" if ok else "FAIL"
        out_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")
        print(json.dumps({"verdict": payload["verdict"], "comparison": payload["comparison"],
                          "identical_responses": payload["identical_responses"],
                          "mismatches": len(payload["mismatches"])}, ensure_ascii=False), flush=True)
        return 0 if ok else 1
    finally:
        for srv in servers:
            with contextlib.suppress(Exception):
                srv.stop()


if __name__ == "__main__":
    sys.exit(main())