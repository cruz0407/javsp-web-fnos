#!/usr/bin/env python3
"""Lab 226 follow-up: natural idle (no post-start eviction, no restarts).

ONLY the "existing" scenario, ONE server process for the whole sequence:
  startup -> list -> browse30 -> browse30_again_same_process -> preview ->
  idle 600s (no user requests; periodic image-index rescans remain enabled).
Private fixture files are fadvise-dropped ONCE before server launch (cold
self-check); afterwards there is no drop, no restart, no pressure/limit.
Every stage and idle checkpoint records PID + /proc starttime (continuity),
cgroup v2 memory.stat/events/pressure, mincore category residency, video
residency, process IO/CPU/PSS and index status/last_finished_at.
"""
from __future__ import annotations

import argparse
import contextlib
import datetime
import hashlib
import json
import os
import stat
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
sys.path.insert(0, str(ROOT / "scripts" / "lab226"))
import bench_halfgo_filepages as bfp  # noqa: E402
import linux_filepages as lf  # noqa: E402


def proc_starttime(pid):
    try:
        with open(f"/proc/{pid}/stat", "r", encoding="ascii", errors="ignore") as fh:
            return fh.read().rsplit(")", 1)[1].split()[19]
    except (OSError, IndexError):
        return None


def tree_mem(pid):
    out = {}
    for p in lf.pids_of_tree(pid):
        info = lf.proc_mem_info(p)
        for k, v in info.items():
            if isinstance(v, (int, float)):
                out[k] = out.get(k, 0) + v
    return out


def capture_index_status(server):
    try:
        st, raw, _, _ = lf.http_json(server.port, "GET", "/api/image-search/status",
                                     cookie=server.cookie, timeout=3)
        if st == 200:
            return json.loads(raw)
    except Exception:  # noqa: BLE001
        pass
    return None


def index_digest(data):
    if not data:
        return ""
    return f"{data.get('state')}|{data.get('scanned_films')}|{data.get('skipped')}|{data.get('last_finished_at')}"


def main(argv=None):
    p = argparse.ArgumentParser()
    p.add_argument("--version", required=True, choices=["A", "D"])
    p.add_argument("--bin-target", required=True)
    p.add_argument("--bin-a", required=True)
    p.add_argument("--work", required=True)
    p.add_argument("--out", required=True)
    p.add_argument("--films", type=int, default=30)
    p.add_argument("--stills", type=int, default=12)
    p.add_argument("--width", type=int, default=1920)
    p.add_argument("--height", type=int, default=1080)
    p.add_argument("--idle-seconds", type=float, default=600)
    args = p.parse_args(argv)
    work = Path(args.work)
    work.mkdir(parents=True, exist_ok=True)
    out_path = Path(args.out)
    out_path.parent.mkdir(parents=True, exist_ok=True)
    payload = {
        "meta": {
            "generated_utc": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
            "version": args.version, "commit": lf.VERSIONS[args.version],
            "bin_target": str(Path(args.bin_target).resolve()),
            "bin_target_sha256": lf.sha256_file(args.bin_target),
            "bin_a_sha256": lf.sha256_file(args.bin_a),
            "kernel": os.uname().release, "python": sys.version.split()[0],
            "cpu_count": os.cpu_count(), "idle_seconds": args.idle_seconds,
            "mode": "natural_idle_existing_single_process_no_drop_after_cold",
            "fixture": {"films": args.films, "stills": args.stills, "width": args.width, "height": args.height},
            "selftest": None,
        },
        "stages": [], "idle": {}, "pids": [], "drops_after_cold": [],
        "limitations": [
            "Only existing scenario, one server process, no drop/restart/limit after pre-launch cold self-check.",
            "Private fixture fadvise drop happens only once before launch (pre_cold self-check), as required for cold start.",
            "Parallel independent runner per version (A and D jobs); wall/CPU/latency noisy; detail n=30 per browse stage, preview n=2.",
            "Periodic image-index rescan every 300s remains enabled; idle is not pure idle (video fingerprint reads recorded).",
            "Local active_file was ~0 in the previous run; record raw active/inactive/shmem.",
        ],
    }
    try:
        lab_base = lf.setup_cgroup_lab()
        st = lf.selftest(lab_base, work / "selftest")
        payload["meta"]["selftest"] = st
        print(f"[selftest] ok={st['ok']}", flush=True)
        if not st["ok"]:
            payload["meta"]["error"] = "SELFTEST_FAILED"
            out_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")
            return 2
        cg = lf.new_scenario_cgroup(lab_base, "existing")
        sc = lf.Scenario("existing", work, cg, Path(args.bin_target), Path(args.bin_a),
                         films=args.films, stills=args.stills, width=args.width,
                         height=args.height, idle_seconds=args.idle_seconds)
        print(f"[prepare] {sc.fixture}", flush=True)
        sc.prepare()
        pre_cold = sc.pre_cold()
        payload["meta"]["pre_cold"] = pre_cold
        manifest = sc.manifest
        video_paths = lf.manifest_video_paths(manifest)
        payload["meta"]["videos"] = {"count": len(video_paths),
                                     "total_bytes": sum(p.stat().st_size for p in video_paths if p.is_file()),
                                     "resident_bytes_after_pre_cold": lf.video_resident_bytes(video_paths)}
        payload["meta"]["media_index_rows"] = lf.media_index_rows(sc.data_dir)
        payload["meta"]["font_copy"] = str(sc.font_copy) if sc.font_copy else None
        payload["meta"]["font_source"] = str(sc.font_source) if sc.font_source else None
        payload["meta"]["cgroup_lab"] = str(lab_base)
        payload["meta"]["self_cgroup"] = Path("/proc/self/cgroup").read_text().strip()

        def snap_state(word=None):
            s = cg.snapshot()
            res = lf.scan_residency(sc.fixture, sc.font_copy)
            return {"t_s": None if word is None else word, "cgroup": s, "residency": res,
                    "video_resident_bytes": lf.video_resident_bytes(video_paths),
                    "unaccounted_file_bytes": lf._unaccounted(s, res)}

        def compact_state(state):
            c = state["cgroup"]; stat = c.get("stat", {})
            keys = ["anon", "file", "active_file", "inactive_file", "shmem", "kernel", "slab",
                    "file_mapped", "file_dirty", "file_writeback", "pagetables", "sock"]
            return {
                "t_s": state.get("t_s"),
                "memory_current": c.get("memory_current"), "memory_peak": c.get("memory_peak"),
                "memory_max": c.get("memory_max"),
                "stat_raw": {k: stat.get(k) for k in keys if k in stat},
                "events": c.get("events"), "pressure": c.get("pressure"),
                "cpu_usage_usec": c.get("cpu_usage_usec"),
                "residency_raw": state["residency"],
                "video_resident_bytes": state["video_resident_bytes"],
                "unaccounted_file_bytes": state["unaccounted_file_bytes"],
            }

        def segment(name, fn, t_origin, before_state, pid, starttime, rec_extra=None):
            pid_ok = proc_starttime(pid) == starttime
            mon = lf.TreeMonitor(cg, pid)
            io_before = None
            mon.start()
            io_before = mon.tree_totals()
            t0 = time.perf_counter()
            timings, statuses, extra = fn()
            elapsed = time.perf_counter() - t0
            time.sleep(0.25)
            mon.stop()
            io_after = mon.tree_totals()
            after = snap_state()
            pid_end = proc_starttime(pid) == starttime
            result = {
                "stage": name,
                "t_from_start_s": round(t0 - t_origin, 3),
                "duration_s": round(elapsed, 3),
                "pid": pid, "pid_same_starttime": bool(pid_ok and pid_end),
                "cgroup_before": compact_state(before_state),
                "cgroup_after": compact_state(after),
                "cgroup_delta": lf._cg_delta(before_state["cgroup"], after["cgroup"]),
                "cgroup_peak": lf._peak_view(mon.peak, after["cgroup"]),
                "process_memory_peak": mon.mem_peak,
                "process_memory_after": io_after.get("memory", {}),
                "io_delta": lf._io_delta(io_before.get("io", {}), io_after.get("io", {})),
                "cpu_seconds": round(io_after.get("cpu_seconds", 0) - io_before.get("cpu_seconds", 0), 3),
                "timings_ms": {k: lf.summary_times(v) for k, v in timings.items()},
                "statuses": {k: sorted(set(v)) for k, v in statuses.items()},
                "extra": extra,
            }
            if rec_extra:
                result.update(rec_extra)
            return result, after

        # launch once; same process through idle
        pid0 = None
        starttime0 = None
        t_origin = time.perf_counter()
        server = lf.StageServer(sc.binary, sc.data_dir, cg, font_copy=sc.font_copy)
        before0 = snap_state()
        server.launch()
        pid0 = server.proc.pid
        starttime0 = proc_starttime(pid0)
        mon = lf.TreeMonitor(cg, pid0)
        mon.start()
        t_launch = time.perf_counter()
        server.wait_ready_login()
        ready_state = server.wait_index_ready(timeout=900)
        time.sleep(0.25)
        mon.stop()
        after0 = snap_state()
        stage_startup = {
            "stage": "startup",
            "t_from_start_s": 0.0,
            "duration_s": round(time.perf_counter() - t_launch, 3),
            "pid": pid0, "pid_same_starttime": proc_starttime(pid0) == starttime0,
            "cgroup_before": compact_state(before0),
            "cgroup_after": compact_state(after0),
            "cgroup_delta": lf._cg_delta(before0["cgroup"], after0["cgroup"]),
            "cgroup_peak": lf._peak_view(mon.peak, after0["cgroup"]),
            "process_memory_peak": mon.mem_peak,
            "process_memory_after": mon.tree_totals().get("memory", {}),
            "io_delta": lf._io_delta({}, mon.tree_totals().get("io", {})),
            "cpu_seconds": round(mon.tree_totals().get("cpu_seconds", 0), 3),
            "timings_ms": {},
            "statuses": {},
            "extra": {"index_state": {k: ready_state.get(k) for k in
                                      ("state", "ready", "images", "films", "skipped", "scanned_films")}},
        }
        payload["stages"].append(stage_startup)
        payload["pids"].append({"point": "startup", "pid": pid0, "starttime": starttime0})
        print(f"[stage] startup file={lf._peak_view(mon.peak, after0['cgroup']).get('file')} pid={pid0}", flush=True)
        cur_state = after0
        t_before = time.perf_counter()

        def overview_stage():
            timings, statuses = {}, {}
            for _ in range(3):
                stc, _, _, elapsed = lf.http_json(server.port, "GET",
                                                  "/api/tasks?view=overview&limit=30&offset=0",
                                                  cookie=server.cookie)
                timings.setdefault("overview", []).append(elapsed)
                statuses.setdefault("overview", []).append(stc)
            return timings, statuses, {}

        def browse_stage():
            timings, statuses = {}, {}
            for film in manifest["films"]:
                for label, method, path, body in bfp.detail_page_requests(film):
                    stc, raw, _, elapsed = lf.http_json(server.port, method, path,
                                                        cookie=server.cookie, body=body, timeout=60)
                    timings.setdefault(label, []).append(elapsed)
                    statuses.setdefault(label, []).append(stc)
                    if stc == 0:
                        raise RuntimeError(f"request failed status 0: {label} {path}")
            return timings, statuses, {}

        def preview_stage():
            timings, statuses = {}, {}
            extra = {"preview": {}}
            targets = [f for f in manifest["films"] if not f.get("has_preview", True)][:2]
            for film in targets:
                stc, _, _, elapsed = lf.http_json(server.port, "POST", f"/api/tasks/{film['id']}/preview",
                                                  cookie=server.cookie, body={}, timeout=30)
                timings.setdefault("preview_queue", []).append(elapsed)
                statuses.setdefault("preview_queue", []).append(stc)
                deadline = time.monotonic() + 180
                state = {}
                while time.monotonic() < deadline:
                    stc, raw, _, elapsed = lf.http_json(server.port, "GET",
                                                        f"/api/tasks/{film['id']}/preview/status",
                                                        cookie=server.cookie)
                    timings.setdefault("preview_status", []).append(elapsed)
                    statuses.setdefault("preview_status", []).append(stc)
                    try:
                        state = json.loads(raw)
                    except ValueError:
                        state = {}
                    if state.get("status") in ("done", "failed", "missing") or state.get("ready"):
                        break
                    time.sleep(0.2)
                stc, raw, _, elapsed = lf.http_json(server.port, "GET", f"/api/tasks/{film['id']}/preview",
                                                    cookie=server.cookie)
                timings.setdefault("preview_image", []).append(elapsed)
                statuses.setdefault("preview_image", []).append(stc)
                extra["preview"][film["code"]] = {"status_code": stc,
                                                  "terminal": state.get("status") if state else None,
                                                  "length": len(raw) if stc == 200 else None,
                                                  "sha256": hashlib.sha256(raw).hexdigest() if stc == 200 else None}
            return timings, statuses, extra

        for name, fn in (("list", overview_stage), ("browse30", browse_stage),
                         ("browse30_again_same_process", browse_stage), ("preview", preview_stage)):
            result, cur_state = segment(name, fn, t_origin, cur_state, pid0, starttime0)
            payload["stages"].append(result)
            payload["pids"].append({"point": name, "pid": pid0,
                                    "starttime": proc_starttime(pid0),
                                    "pid_same": proc_starttime(pid0) == starttime0})
            print(f"[stage] {name} dur={result['duration_s']} file={result['cgroup_after']['stat_raw'].get('file')} pid_ok={result['pid_same_starttime']}", flush=True)
            with contextlib.suppress(Exception):
                out_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")

        # natural idle: no user requests, no drop, no restart, no pressure
        idle_total = args.idle_seconds
        if idle_total >= 600:
            cp_targets = [0, 60, 300, 600]
        elif idle_total >= 60:
            cp_targets = [0, int(idle_total // 3), int(2 * idle_total // 3), int(idle_total)]
        else:
            cp_targets = sorted({0, max(1, int(idle_total / 3)), max(2, int(2 * idle_total / 3)), int(idle_total)})
        cp_targets = sorted(set(cp_targets))

        def idle_sample(t_s):
            state = snap_state()
            data = compact_state(state)
            data.update({
                "t_s": round(t_s, 2),
                "pid": pid0,
                "pid_same_starttime": proc_starttime(pid0) == starttime0,
                "process_memory": tree_mem(pid0),
                "process_io": lf.proc_io(pid0),
                "process_cpu_ticks": lf.proc_cpu_ticks(pid0),
                "index_status": capture_index_status(server),
            })
            return data

        idle_start = time.perf_counter()
        checkpoints = []
        series = []
        next_sample = 0.0
        cp_idx = 0
        print(f"[idle] start {idle_total}s", flush=True)
        while True:
            elapsed = time.perf_counter() - idle_start
            if cp_idx < len(cp_targets) and elapsed >= cp_targets[cp_idx]:
                cp = idle_sample(elapsed)
                cp["t_target"] = cp_targets[cp_idx]
                checkpoints.append(cp)
                payload["pids"].append({"point": f"idle_{cp_targets[cp_idx]}", "pid": pid0,
                                        "starttime": proc_starttime(pid0),
                                        "pid_same": proc_starttime(pid0) == starttime0})
                print(f"[idle] checkpoint t={cp_targets[cp_idx]} actual={elapsed:.1f} file={cp['stat_raw'].get('file')} cur={cp['memory_current']} pid_ok={cp['pid_same_starttime']}", flush=True)
                cp_idx += 1
                with contextlib.suppress(Exception):
                    out_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")
            if elapsed >= idle_total and cp_idx >= len(cp_targets):
                break
            if elapsed >= next_sample:
                st = snap_state()
                c = st["cgroup"]; stat = c.get("stat", {})
                idx = capture_index_status(server)
                series.append({
                    "t_s": round(elapsed, 2),
                    "memory_current": c.get("memory_current"),
                    "file": stat.get("file"), "active_file": stat.get("active_file"),
                    "inactive_file": stat.get("inactive_file"), "shmem": stat.get("shmem"),
                    "anon": stat.get("anon"), "kernel": stat.get("kernel"),
                    "video_resident_bytes": st["video_resident_bytes"],
                    "main_rchar": lf.proc_io(pid0).get("rchar"),
                    "main_read_bytes": lf.proc_io(pid0).get("read_bytes"),
                    "cpu_usage_usec": c.get("cpu_usage_usec"),
                    "pid_same_starttime": proc_starttime(pid0) == starttime0,
                    "index_state": index_digest(idx),
                    "index_status": idx,
                })
                next_sample = elapsed + 5.0
            time.sleep(0.2)
        # ensure a 600s checkpoint exists even if loop stopped at threshold edge
        if not any(cp.get("t_target") == cp_targets[-1] for cp in checkpoints):
            cp = idle_sample(time.perf_counter() - idle_start)
            cp["t_target"] = cp_targets[-1]
            checkpoints.append(cp)
        # post-idle still same process; then stop
        pre_stop = snap_state()
        pids_before_stop = proc_starttime(pid0) == starttime0
        server.stop()
        time.sleep(0.2)
        post_stop = snap_state()
        payload["idle"] = {
            "duration_seconds": idle_total,
            "checkpoints": checkpoints,
            "series_points": len(series),
            "series": series,
            "pre_stop": compact_state(pre_stop),
            "pids_before_stop_same": pids_before_stop,
            "post_stop_cgroup": compact_state(post_stop),
        }
        payload["pids"].append({"point": "pre_stop", "pid": pid0, "starttime": proc_starttime(pid0) if pids_before_stop else None,
                                "pid_same": pids_before_stop})
        payload["pid_continuous"] = all(x.get("pid_same", x.get("pid_same_starttime", True)) for x in payload["pids"])
        payload["meta"]["generated_utc_end"] = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        out_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")
        print(f"[done] pid_continuous={payload['pid_continuous']}", flush=True)
        return 0
    except Exception as error:  # noqa: BLE001
        payload["meta"]["error"] = repr(error)
        payload["meta"]["generated_utc_end"] = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        out_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")
        raise


if __name__ == "__main__":
    sys.exit(main())
