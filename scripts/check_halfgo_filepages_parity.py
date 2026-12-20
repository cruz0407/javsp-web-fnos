#!/usr/bin/env python3
"""Half-Go phase 2 — response/bytes/search-index/preview parity check.

Runs the baseline and changed Go binaries against identical copies of the
synthetic fixture and compares:

  * every film page request (detail JSON bytes, backdrop/cover/preview/fanart
    slices: status, Content-Type, Content-Length, ETag, Last-Modified,
    Cache-Control, Accept-Ranges, body sha256) on cold first pass and hot
    second pass;
  * conditional revalidation (If-None-Match -> 304) for detail, fanart and
    backdrop;
  * image-search query response for a fixture still (search index integrity);
  * preview generation output (status + preview.jpg sha256) for the two real
    test videos.

Optionally compares two image-search SQLite databases row-for-row
(--index-db-base / --index-db-opt) and reports row digest equality.

Usage:
  python scripts/check_halfgo_filepages_parity.py \
      --fixture-work /tmp/halfgo2 --base /tmp/javsp-go-base.exe \
      --opt /tmp/javsp-go-opt.exe --work /tmp/halfgo2-parity \
      --json /tmp/halfgo2-parity/parity.json
"""
from __future__ import annotations

import argparse
import contextlib
import datetime
import hashlib
import http.client
import json
import shutil
import sqlite3
import sys
import time
from pathlib import Path
from types import SimpleNamespace

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import bench_halfgo_filepages as bfp  # noqa: E402


def raw_request(port, method, path, cookie="", body=None, content_type=None,
                headers_extra=None, timeout=60):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=timeout)
    headers = {}
    if cookie:
        headers["Cookie"] = cookie
    if content_type:
        headers["Content-Type"] = content_type
    if headers_extra:
        headers.update(headers_extra)
    started = time.perf_counter()
    try:
        conn.request(method, path, body=body, headers=headers)
        resp = conn.getresponse()
        raw = resp.read()
        elapsed = (time.perf_counter() - started) * 1000
        return resp.status, raw, dict(resp.getheaders()), elapsed
    finally:
        conn.close()


def header_map(headers):
    return {k.lower(): v for k, v in headers.items()}


def normalize_now(value, now=None):
    """Normalize wall-clock timestamps written during the run (collection.auto.updated_at)."""
    now = now or datetime.datetime.now(datetime.timezone.utc)
    if isinstance(value, dict):
        return {k: normalize_now(v, now) for k, v in value.items()}
    if isinstance(value, list):
        return [normalize_now(v, now) for v in value]
    if isinstance(value, str) and ("T" in value or "-" in value) and len(value) >= 19:
        try:
            stamp = datetime.datetime.fromisoformat(value.replace("Z", "+00:00"))
            if stamp.tzinfo is not None and abs((stamp - now).total_seconds()) <= 300:
                return "<NOW>"
        except ValueError:
            pass
    return value


def capture_page(server, film, extra_headers=None):
    out = {}
    for label, method, path, _body in bfp.detail_page_requests(film):
        status, raw, headers, _ = raw_request(
            server.port, method, path, cookie=server.cookie,
            headers_extra=extra_headers)
        hm = header_map(headers)
        digest = None
        if status == 200:
            if label == "detail":
                normalized = normalize_now(normalize_paths(json.loads(raw.decode("utf-8")), server.data))
                raw_norm = json.dumps(normalized, ensure_ascii=False, sort_keys=True).encode("utf-8")
                digest = hashlib.sha256(raw_norm).hexdigest()
            else:
                digest = hashlib.sha256(raw).hexdigest()
        out[label] = {
            "status": status,
            "sha256": digest,
            "len": len(raw) if status == 200 else None,
            "content_type": hm.get("content-type"),
            "content_length": hm.get("content-length"),
            "etag": hm.get("etag"),
            "last_modified": hm.get("last-modified"),
            "cache_control": hm.get("cache-control"),
            "accept_ranges": hm.get("accept-ranges"),
            "content_encoding": hm.get("content-encoding"),
        }
    return out


def make_args(work: Path, fixture_work: Path):
    return SimpleNamespace(
        work=str(work), worklog_dir=work, films=30, stills=12, width=1920,
        height=1080, go_binary="", idle_seconds=0, no_drop_fixture_cache=False,
        cgroup_dir="/sys/fs/cgroup",
    )


def fresh_data(fixture_work: Path, work: Path, side: str):
    target = work / f"{side}-data"
    if target.exists():
        shutil.rmtree(target)
    shutil.copytree(fixture_work / "fixture" / "data", target)
    return target


def run_side(binary: Path, fixture_work: Path, work: Path, side: str, args):
    data = fresh_data(fixture_work, work, side)
    server = bfp.Server(binary, data, args, diag=False)
    server.start(wait_ready=False)
    try:
        index_state = server.wait_index_ready()
        manifest = json.loads((fixture_work / "fixture-manifest.json").read_text(encoding="utf-8"))
        # Lab 226: the first side's previews step writes preview.jpg into the
        # shared fixture media tree, so the second side would see a preview
        # that did not exist for the first side's cold capture. Reset the
        # intentionally-missing preview files before each side (synthetic
        # fixture only) so both sides start from the same media state.
        for film in manifest["films"]:
            if not film.get("has_preview", True):
                with contextlib.suppress(OSError):
                    (Path(film["folder"]) / "preview.jpg").unlink()
        pages_cold = {}
        pages_hot = {}
        revalidate = {}
        for film in manifest["films"]:
            pages_cold[film["id"]] = capture_page(server, film)
            pages_hot[film["id"]] = capture_page(server, film)
        # conditional revalidation: detail / fanart_0 / backdrop
        sample_film = manifest["films"][0]
        for label, path in (
                ("detail", f"/api/tasks/{sample_film['id']}"),
                ("fanart_0", f"/api/tasks/{sample_film['id']}/fanart/0?width=320"),
                ("backdrop", f"/api/tasks/{sample_film['id']}/backdrop?width=768")):
            etag = pages_cold[sample_film["id"]][label]["etag"]
            if etag:
                status, raw, headers, _ = raw_request(
                    server.port, "GET", path, cookie=server.cookie,
                    headers_extra={"If-None-Match": etag})
                revalidate[label] = {"status": status, "len": len(raw),
                                     "content_type": header_map(headers).get("content-type")}
        # image-search query: upload one still as raw body
        still = Path(sample_film["folder"]) / "extrafanart" / "02.jpg"
        status, raw, headers, _ = raw_request(
            server.port, "POST", "/api/image-search/query", cookie=server.cookie,
            body=still.read_bytes(), content_type="image/jpeg")
        try:
            query_payload = json.loads(raw.decode("utf-8"))
        except ValueError:
            query_payload = {"raw": raw[:200].decode("utf-8", "replace")}
        query = {"status": status, "payload": normalize_paths(query_payload, data)}
        # preview generation on 2 films without preview.jpg
        previews = {}
        for film in [f for f in manifest["films"] if not f.get("has_preview", True)][:2]:
            status, raw, _, _ = raw_request(
                server.port, "POST", f"/api/tasks/{film['id']}/preview",
                cookie=server.cookie, body=b"{}", content_type="application/json")
            deadline = time.monotonic() + 120
            state = {}
            while time.monotonic() < deadline:
                status, raw, _, _ = raw_request(
                    server.port, "GET", f"/api/tasks/{film['id']}/preview/status",
                    cookie=server.cookie)
                try:
                    state = json.loads(raw)
                except ValueError:
                    state = {}
                if state.get("status") in ("done", "failed", "missing") or state.get("ready"):
                    break
                time.sleep(0.2)
            status, raw, headers, _ = raw_request(
                server.port, "GET", f"/api/tasks/{film['id']}/preview",
                cookie=server.cookie)
            previews[film["id"]] = {
                "status": status,
                "sha256": hashlib.sha256(raw).hexdigest() if status == 200 else None,
                "len": len(raw) if status == 200 else None,
                "terminal_status": state.get("status"),
            }
        return {
            "index_status": {k: index_state.get(k) for k in
                             ("state", "ready", "images", "films", "skipped", "scanned_films")},
            "pages_cold": pages_cold,
            "pages_hot": pages_hot,
            "revalidate": revalidate,
            "query": query,
            "previews": previews,
        }
    finally:
        server.stop()


def normalize_paths(value, data_dir):
    text = json.dumps(value, ensure_ascii=False, sort_keys=True)
    text = text.replace(str(data_dir), "<DATA>")
    return json.loads(text)


def diff_maps(a, b, path="", out=None):
    if out is None:
        out = []
    if type(a) is not type(b):
        out.append(f"{path}: type {type(a).__name__} != {type(b).__name__}")
        return out
    if isinstance(a, dict):
        for key in sorted(set(a) | set(b)):
            if key not in a or key not in b:
                out.append(f"{path}.{key}: missing on one side")
                continue
            diff_maps(a[key], b[key], f"{path}.{key}", out)
    elif isinstance(a, list):
        if len(a) != len(b):
            out.append(f"{path}: length {len(a)} != {len(b)}")
        for i, (x, y) in enumerate(zip(a, b, strict=False)):
            diff_maps(x, y, f"{path}[{i}]", out)
    elif a != b:
        out.append(f"{path}: {a!r} != {b!r}")
    return out


def sqlite_index_digest(db_path: Path):
    if not db_path.is_file():
        return {"exists": False}
    conn = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
    try:
        images = conn.execute(
            "SELECT id,film_id,kind,path,stamp,digest,ratio,gradient,colors FROM images ORDER BY id").fetchall()
        bindings = conn.execute("SELECT film_id,digest FROM video_bindings ORDER BY film_id").fetchall()
        h = hashlib.sha256()
        for row in images:
            h.update(repr(row).encode("utf-8"))
        hb = hashlib.sha256()
        for row in bindings:
            hb.update(repr(row).encode("utf-8"))
        return {"exists": True, "image_rows": len(images), "images_digest": h.hexdigest(),
                "bindings": len(bindings), "bindings_digest": hb.hexdigest()}
    finally:
        conn.close()


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--fixture-work", required=True,
                        help="work dir with fixture/ and fixture-manifest.json")
    parser.add_argument("--base", required=True)
    parser.add_argument("--opt", required=True)
    parser.add_argument("--work", required=True)
    parser.add_argument("--json", default="")
    parser.add_argument("--index-db-base", default="")
    parser.add_argument("--index-db-opt", default="")
    args = parser.parse_args(argv)
    work = Path(args.work)
    work.mkdir(parents=True, exist_ok=True)
    fixture_work = Path(args.fixture_work)
    sargs = make_args(work, fixture_work)
    sides = {}
    for side, binary in (("base", Path(args.base)), ("opt", Path(args.opt))):
        print(f"[parity] running {side} ({binary.name}) ...", flush=True)
        sides[side] = run_side(binary, fixture_work, work, side, sargs)
    diffs = diff_maps(sides["base"], sides["opt"], "parity")
    payload = {
        "base_binary": args.base,
        "opt_binary": args.opt,
        "diff_count": len(diffs),
        "diffs": diffs[:200],
        "index_status_equal": sides["base"]["index_status"] == sides["opt"]["index_status"],
        "query_equal": sides["base"]["query"] == sides["opt"]["query"],
        "previews_equal": sides["base"]["previews"] == sides["opt"]["previews"],
        "revalidate_equal": sides["base"]["revalidate"] == sides["opt"]["revalidate"],
        "pages_equal": sides["base"]["pages_cold"] == sides["opt"]["pages_cold"]
        and sides["base"]["pages_hot"] == sides["opt"]["pages_hot"],
        "index_status": {"base": sides["base"]["index_status"], "opt": sides["opt"]["index_status"]},
        "previews": {"base": sides["base"]["previews"], "opt": sides["opt"]["previews"]},
        "revalidate": {"base": sides["base"]["revalidate"], "opt": sides["opt"]["revalidate"]},
    }
    if args.index_db_base and args.index_db_opt:
        base_index = sqlite_index_digest(Path(args.index_db_base))
        opt_index = sqlite_index_digest(Path(args.index_db_opt))
        payload["index_db"] = {"base": base_index, "opt": opt_index,
                               "equal": base_index == opt_index}
    if args.json:
        Path(args.json).write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")
    print(json.dumps({k: v for k, v in payload.items() if k not in ("diffs",)}, ensure_ascii=False, indent=2))
    if diffs:
        print("DIFFS:")
        for line in diffs[:50]:
            print(" ", line)
        return 1
    print("PARITY OK")
    return 0


if __name__ == "__main__":
    sys.exit(main())
