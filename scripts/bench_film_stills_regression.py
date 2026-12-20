#!/usr/bin/env python3
"""210 — film still strip regression runner (local, isolated fixture).

Seeds a media library whose films carry a sibling task row with a newer
`updated_at` (so the library list and the film detail disagree on the artwork
version exactly like production), starts a cold Go server and runs
`tests/film_stills_regression_browser.cjs` against the built frontend.

    python scripts/bench_film_stills_regression.py --films 30 --stills 12 \
        --go-binary /tmp/javsp-go.exe --report /tmp/stills.json

Exit code 0 means every scenario passed (flip / scroll / hot / rapid 30 films /
concurrency limit); non-zero prints the failing assertions.
"""
from __future__ import annotations

import argparse
import json
import os
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))

import bench_cold_detail as bench  # noqa: E402


def run(args):
    work = Path(args.work) if args.work else Path(tempfile.mkdtemp(prefix="stills-regression-"))
    seed = argparse.Namespace(
        films=args.films, stills=args.stills, width=args.width, height=args.height,
        diverge=args.films, work=str(work), reuse=args.reuse, go_binary=args.go_binary,
        cores=args.cores, gomaxprocs=args.gomaxprocs, wait_index=False, side="go",
        slots=6, report="", web_dir=args.web_dir,
    )
    harness = bench.Bench(seed)
    harness.seed()
    harness.start("go")
    out_path = work / "stills.json"
    env = dict(os.environ)
    env["PLAYWRIGHT_MODULE"] = str(ROOT / "frontend" / "node_modules" / "playwright")
    command = [args.node or "node", str(ROOT / "tests" / "film_stills_regression_browser.cjs"),
               "--url", f"http://127.0.0.1:{harness.port}",
               "--films", str(args.films), "--stills", str(args.stills),
               "--concurrency", str(args.concurrency),
               "--timeout-ms", str(args.timeout_ms), "--out", str(out_path)]
    stdout_lines: list[str] = []
    stderr_lines: list[str] = []
    proc = subprocess.Popen(command, cwd=ROOT, env=env, stdout=subprocess.PIPE,
                            stderr=subprocess.PIPE, text=True, encoding="utf-8", errors="replace")
    try:
        stdout, stderr = proc.communicate(timeout=args.timeout)
        stdout_lines.append(stdout or "")
        stderr_lines.append(stderr or "")
    except subprocess.TimeoutExpired:
        proc.kill()
        out, err = proc.communicate()
        stdout_lines.append(out or "")
        stderr_lines.append((err or "") + f"\n[runner] timeout after {args.timeout}s\n")
        print(f"[runner] node regression timeout after {args.timeout}s", file=sys.stderr)
    finally:
        harness.stop()
    stdout_text = "".join(stdout_lines)
    stderr_text = "".join(stderr_lines)
    print(stdout_text[-6000:])
    if stderr_text.strip():
        print(stderr_text[-3000:], file=sys.stderr)
    report = {"exit": proc.returncode, "stdout": stdout_text[-6000:], "stderr": stderr_text[-3000:]}
    log_path = work / "go-server.log"
    if log_path.is_file():
        report["server_log_tail"] = log_path.read_text(encoding="utf-8", errors="replace")[-2000:]
    if out_path.is_file():
        try:
            report["browser"] = json.loads(out_path.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            report["browser"] = None
    if args.report:
        Path(args.report).write_text(json.dumps(report, ensure_ascii=False, indent=2), encoding="utf-8")
        print(f"report: {args.report}")
    if not args.keep_work:
        try:
            shutil.rmtree(work, ignore_errors=True)
        except OSError:
            pass
    return 0 if proc.returncode == 0 else 1


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--films", type=int, default=30)
    parser.add_argument("--stills", type=int, default=12)
    parser.add_argument("--width", type=int, default=1280)
    parser.add_argument("--height", type=int, default=720)
    parser.add_argument("--concurrency", type=int, default=2)
    parser.add_argument("--timeout-ms", type=int, default=8000)
    parser.add_argument("--timeout", type=int, default=900)
    parser.add_argument("--cores", type=int, default=0)
    parser.add_argument("--gomaxprocs", type=int, default=0)
    parser.add_argument("--go-binary", default="")
    parser.add_argument("--web-dir", default="")
    parser.add_argument("--node", default="")
    parser.add_argument("--work", default="")
    parser.add_argument("--reuse", action="store_true")
    parser.add_argument("--keep-work", action="store_true")
    parser.add_argument("--report", default="")
    args = parser.parse_args(argv)
    return run(args)


if __name__ == "__main__":
    sys.exit(main())
