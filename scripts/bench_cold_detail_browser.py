#!/usr/bin/env python3
"""210 — browser-side cold detail measurement (Playwright/Chromium driver).

Seeds the same real-shape fixture as scripts/bench_cold_detail.py, starts a cold
Go server pinned to a fixed core set (`--cores`), and lets Chromium drive the
built frontend through the 卡顿 HAR scenario: library grid -> click a film card
-> hot second click -> full reload (304 revalidation). The browser itself
reports the phases an HTTP client cannot: queueing (Chrome's `blocked`) vs
server TTFB vs content download, plus the peak number of concurrent API
requests (the browser's per-host connection limit).

Usage:
    python scripts/bench_cold_detail_browser.py --films 3 --diverge 2 \
        --cores 4 --go-binary /tmp/javsp-go.exe --report /tmp/browser.json
"""
from __future__ import annotations

import argparse
import json
import os
import shutil
import subprocess
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))

import bench_cold_detail as bench  # noqa: E402


def percentile(values, p):
    ordered = sorted(values)
    if not ordered:
        return 0.0
    rank = max(0, min(len(ordered) - 1, int(round((len(ordered) - 1) * p / 100))))
    return ordered[rank]


def run(args):
    work = Path(args.work) if args.work else Path(bench.tempfile.mkdtemp(prefix="cold-detail-browser-"))
    seed_args = argparse.Namespace(
        films=args.films, stills=args.stills, width=args.width, height=args.height,
        diverge=args.diverge, work=str(work), reuse=args.reuse,
        go_binary=args.go_binary, cores=args.cores, gomaxprocs=args.gomaxprocs,
        wait_index=False, side="go", slots=6, report="",
    )
    harness = bench.Bench(seed_args)
    harness.seed()
    harness.start("go")
    cpu_start = bench.process_cpu_ms(harness.proc.pid)

    out_path = work / "browser.json"
    command = [args.node or "node", str(ROOT / "scripts" / "cold_detail_browser.cjs"),
               "--url", f"http://127.0.0.1:{harness.port}",
               "--user", "admin", "--pass", "admin",
               "--films", str(args.films), "--settle-ms", str(args.settle_ms),
               "--out", str(out_path)]
    env = dict(os.environ)
    env["PLAYWRIGHT_MODULE"] = str(ROOT / "frontend" / "node_modules" / "playwright")
    started = time.perf_counter()
    browser_run = subprocess.run(command, cwd=ROOT, env=env, capture_output=True, text=True,
                                 timeout=args.timeout, encoding="utf-8", errors="replace")
    elapsed = time.perf_counter() - started
    cpu_end = bench.process_cpu_ms(harness.proc.pid)
    harness.stop()

    report = {
        "films": args.films, "stills": args.stills, "size": [args.width, args.height],
        "diverge": args.diverge, "cores": args.cores,
        "affinity_mask": getattr(harness, "affinity_mask", None),
        "server_cpu_ms": None if cpu_start is None or cpu_end is None else round(cpu_end - cpu_start, 1),
        "elapsed_s": round(elapsed, 1),
        "browser_exit": browser_run.returncode,
        "browser_stderr": (browser_run.stderr or "")[-2000:] if browser_run.returncode else "",
    }
    if out_path.is_file():
        report["browser"] = json.loads(out_path.read_text(encoding="utf-8"))
    print(render(report))
    if args.report:
        Path(args.report).write_text(json.dumps(report, ensure_ascii=False, indent=2), encoding="utf-8")
        print(f"report: {args.report}")
    if not args.keep_work:
        shutil.rmtree(work, ignore_errors=True)
    return 0 if browser_run.returncode == 0 else 1


def summarize_rounds(report):
    rounds = (report.get("browser") or {}).get("rounds") or []
    out = {}
    for name in ("cold", "hot", "reload"):
        rows = [entry[name] for entry in rounds if name in entry]
        if not rows:
            continue
        out[name] = {
            "n": len(rows),
            "detail_stalled": [max(row["detail"]["stalled"] or [0]) for row in rows],
            "detail_ttfb": [max(row["detail"]["ttfb"] or [0]) for row in rows],
            "fanart_n": [row["fanart"]["n"] for row in rows],
            "fanart_ttfb_p50": [row["fanart"]["ttfb_p50"] for row in rows],
            "fanart_ttfb_p95": [row["fanart"]["ttfb_p95"] for row in rows],
            "peak_concurrency": [row["peak_api_concurrency"] for row in rows],
            "statuses": [row["statuses"] for row in rows],
            "api_requests": [row["requests"] for row in rows],
            "first_screen_ms": [round(row["first_screen_complete_ms"], 1) for row in rows],
            "api_bytes": [row.get("api_bytes", 0) for row in rows],
        }
    return out


def render(report):
    lines = ["", "== 210 browser cold-detail ==",
             f"films={report['films']} stills={report['stills']} size={report['size']} "
             f"diverge={report['diverge']} cores={report['cores']} mask={report['affinity_mask']} "
             f"server_cpu_ms={report['server_cpu_ms']} browser_exit={report['browser_exit']}"]
    if report.get("browser_stderr"):
        lines.append("  stderr: " + report["browser_stderr"].splitlines()[-1][:200])
    for name, data in summarize_rounds(report).items():
        lines.append(f"  {name}: detail_ttfb={data['detail_ttfb']} detail_stalled={data['detail_stalled']}")
        lines.append(f"        detail_ttfb p50={percentile(data['detail_ttfb'], 50):.1f} "
                     f"p95={percentile(data['detail_ttfb'], 95):.1f} "
                     f"| stalled p95={percentile(data['detail_stalled'], 95):.1f}")
        lines.append(f"        fanart_n={data['fanart_n']} fanart_ttfb_p50={data['fanart_ttfb_p50']} "
                     f"fanart_ttfb_p95={data['fanart_ttfb_p95']}")
        lines.append(f"        peak_concurrency={data['peak_concurrency']} api_requests={data['api_requests']}")
        lines.append(f"        statuses={data['statuses']} api_bytes={data['api_bytes']}")
        lines.append(f"        first_screen_ms={data['first_screen_ms']}")
    return "\n".join(lines)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--films", type=int, default=3)
    parser.add_argument("--stills", type=int, default=12)
    parser.add_argument("--width", type=int, default=1280)
    parser.add_argument("--height", type=int, default=720)
    parser.add_argument("--diverge", type=int, default=0)
    parser.add_argument("--cores", type=int, default=0, help="pin the Go server to the top N logical CPUs")
    parser.add_argument("--gomaxprocs", type=int, default=0)
    parser.add_argument("--go-binary", default="")
    parser.add_argument("--node", default="")
    parser.add_argument("--settle-ms", type=int, default=1200)
    parser.add_argument("--timeout", type=int, default=600)
    parser.add_argument("--timeout-ms", type=int, default=30000)
    parser.add_argument("--work", default="")
    parser.add_argument("--reuse", action="store_true")
    parser.add_argument("--keep-work", action="store_true")
    parser.add_argument("--report", default="")
    args = parser.parse_args(argv)
    return run(args)


if __name__ == "__main__":
    sys.exit(main())