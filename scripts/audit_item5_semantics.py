"""Emit normalized item-5 semantics for a baseline and candidate tree.

Sections, all synthetic and isolated in temporary data directories:

- ``scan``: scan decisions, gap kinds and task-state counts, reused from
  ``check_semantics_equivalence.py`` (mount loss included).
- ``fnos_disconnect``: incremental/full sync while the configured media root is
  renamed away; known rows and the baseline must survive until the root returns.
- ``media_unreachable``: media-server catalog failure with an already cached
  snapshot and a local task film: the local film and the last remote snapshot
  stay visible, and the page carries a warning.

Run it once per tree, then combine the two JSON files:

    python scripts/audit_item5_semantics.py --repo . --label candidate --output after.json
    python scripts/audit_item5_semantics.py --repo ../baseline --label baseline --output before.json
    python scripts/audit_item5_semantics.py --combine before.json after.json --output item5-semantics.json
"""
from __future__ import annotations

import argparse
import json
import os
import platform
import subprocess
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
CHILD_SECTIONS = ("scan", "fnos_disconnect", "media_unreachable")


def _run(command: list[str], repo: Path) -> None:
    env = dict(os.environ)
    env["PYTHONPATH"] = str(repo) + os.pathsep + env.get("PYTHONPATH", "")
    subprocess.run(command, cwd=repo, env=env, check=True)


def _git(repo: Path, *args: str) -> str:
    return subprocess.run(["git", "-C", str(repo), *args], check=True, capture_output=True,
                          text=True).stdout.strip()


def scan_section(repo: Path, films: int, dirs: int, stills: int) -> dict:
    output = Path(tempfile.mkdtemp(prefix="item5-scan-")) / "scan.json"
    _run([sys.executable, str(repo / "scripts" / "check_semantics_equivalence.py"),
          "--section", "scan", "--films", str(films), "--dirs", str(dirs),
          "--stills", str(stills), "--child-output", str(output)], repo)
    raw = json.loads(output.read_text(encoding="utf-8"))
    first = raw["first"]
    states = raw["states"]
    missing_kinds = raw["missing_kinds"]
    return {
        "fixture": raw["fixture"],
        "rows": len(first),
        "states": states,
        "state_total": sum(states.values()),
        "missing_kinds": missing_kinds,
        "missing_total": sum(missing_kinds.values()),
        "films_with_gaps": sum(1 for row in first if row["missing_kinds"]),
        "same_twice": raw["same_twice"],
        "mount_lost": raw["mount_lost"],
        "sample": first[:3],
        "checks": {
            "all_rows_have_a_state": sum(states.values()) == len(first),
            "same_twice": raw["same_twice"],
            "mount_lost_is_not_empty": bool(raw["mount_lost"].get("raised")),
            "mount_lost_reports_error": "输入路径不存在" in str(raw["mount_lost"].get("raised")),
        },
    }


def fnos_section() -> dict:
    from javsp_web.fnos_bridge import config as bridge_config
    from javsp_web.fnos_bridge import state as sync_state
    from javsp_web.fnos_bridge.runner import run_once
    from tests.test_fnos_incremental import NFO, add_item, create_db

    root = Path(tempfile.mkdtemp(prefix="item5-fnos-"))
    media = root / "media"
    media.mkdir()
    images = root / "images"
    images.mkdir()
    database = root / "trimmedia.db"
    create_db(database)
    settings = bridge_config.BridgeSettings(
        enabled=True,
        media_dirs=[str(media)],
        path_map={str(media): "/host"},
        trim_db=str(database),
        trim_img_dir=str(images),
        cron="5 2 * * *",
        download_actor_images=False,
        backup_db=False,
        plot_backfill_enabled=False,
    )
    for name in ("A", "B"):
        folder = media / name
        folder.mkdir()
        (folder / f"{name}.mp4").write_bytes(b"video-" + name.encode())
        nfo = folder / "movie.nfo"
        nfo.write_text(NFO.replace("测试标题", f"标题 {name}").replace("ABC-000", f"TEST-{name}"),
                       encoding="utf-8")
        add_item(database, f"guid-{name}", f"/host/{name}/{name}.mp4", f"旧 {name}")

    def normalize(value: str) -> str:
        return value.replace(str(media), "<media>")

    def snapshot(summary, logs):
        stats = sync_state.stats()
        return {
            "scope": summary["scope"],
            "found": summary["found"],
            "updated": summary["updated"],
            "unchanged": summary["unchanged"],
            "failed": summary["failed"],
            "error": normalize(summary["error"]),
            "known": stats["known"],
            "pending": stats["pending"],
            "retry": stats["retry"],
            "baseline_entries": stats["baseline_entries"],
            "entries": sorted(f"{Path(row['nfo_path']).parent.name}/{Path(row['nfo_path']).name}"
                              for row in sync_state.entries()),
            "log_samples": [normalize(line) for line in logs
                            if "不可达" in line or "移出增量队列" in line or "保留增量记录" in line][-4:],
        }

    logs: list[str] = []
    first = snapshot(run_once(settings, logs.append, mode="full"), logs)
    offline = media.with_name(media.name + "-offline")
    media.rename(offline)
    try:
        logs_during: list[str] = []
        during = snapshot(run_once(settings, logs_during.append, mode="manual"), logs_during)
        logs_full: list[str] = []
        full_down = snapshot(run_once(settings, logs_full.append, mode="full"), logs_full)
    finally:
        offline.rename(media)
    logs_restored: list[str] = []
    restored = snapshot(run_once(settings, logs_restored.append, mode="manual"), logs_restored)
    return {
        "fixture": {"films": 2, "roots": 1},
        "baseline": first,
        "disconnected_incremental": during,
        "disconnected_full": full_down,
        "restored": restored,
        "checks": {
            "incremental_kept_entries": during["known"] == first["known"] == 2,
            "incremental_reported_unreachable": "不可达" in during["error"],
            "full_kept_baseline": full_down["baseline_entries"] == first["baseline_entries"] == 2,
            "restore_resumes_without_rewriting": restored["found"] == 0 and restored["unchanged"] == 2,
        },
    }


class _Response:
    def __init__(self, data):
        self._data = data
        self.status_code = 200
        self.headers = {"Content-Type": "image/jpeg"}
        self.content = b"image"

    def json(self):
        return self._data

    def raise_for_status(self):
        return None


def media_section() -> dict:
    import json as json_module
    from unittest.mock import patch

    import requests

    from javsp_web import library, media, storage

    storage.save_tasks([{
        "id": "local-only", "created_at": "2026-09-23T12:00:00+00:00", "status": "succeeded",
        "input_directory": "/media/local-only.mp4", "file_name": "local-only", "size_bytes": 1024,
        "log_tail": ["JAVSP_PROGRESS " + json_module.dumps(
            {"stage": "metadata", "title": "local-only", "dvdid": "ABC-123"})],
    }])
    server = {"id": "local-config-id", "name": "Cinema", "type": "jellyfin",
              "url": "http://media.test:8096", "api_key": "test-secret", "libraries": ["movies"]}
    libraries = [{"id": "movies", "name": "Movies", "locations": ["/media/movies"]}]
    page_libraries = [{"key": "local-config-id:movies", "name": "Movies", "server": "Cinema",
                       "roots": ["/media/movies"]}]
    item = {"Id": "movie-1", "Name": "Remote", "Path": "/media/movies/ABC-123/video.mkv"}

    def upstream(url, **kwargs):
        return _Response({"Items": [item], "TotalRecordCount": 1})

    def collect(page):
        ids = [entry["id"] for entry in page["items"]]
        return {"total": page["total"], "items": ids,
                "local": "local-only" in ids, "remote": any(value.startswith("media-") for value in ids),
                "warnings": page["warnings"]}

    media.clear_catalog_cache()
    library.clear_collection_cache()
    with patch.object(media, "list_media_servers", return_value=[server]), \
         patch.object(media, "list_media_libraries", return_value=libraries), \
         patch.object(media, "list_path_mappings", return_value=[]), \
         patch.object(media.requests, "get", side_effect=upstream):
        before = collect(library.overview_page(24, 0, page_libraries))

    key = media._film_key(server)
    media._FILM_CACHE[key] = (0, *media._FILM_CACHE[key][1:])
    library.clear_collection_cache()
    with patch.object(media, "list_media_servers", return_value=[server]), \
         patch.object(media, "list_media_libraries", side_effect=requests.ConnectionError("down")), \
         patch.object(media, "list_path_mappings", return_value=[]):
        during = collect(library.overview_page(24, 0, page_libraries))

    media.clear_catalog_cache()
    library.clear_collection_cache()
    with patch.object(media, "list_media_servers", return_value=[server]), \
         patch.object(media, "list_media_libraries", return_value=libraries), \
         patch.object(media, "list_path_mappings", return_value=[]), \
         patch.object(media.requests, "get", side_effect=upstream):
        after = collect(library.overview_page(24, 0, page_libraries))
    return {
        "fixture": {"local_films": 1, "remote_films": 1, "servers": 1},
        "before": before,
        "unreachable": during,
        "restored": after,
        "checks": {
            "local_library_retained": during["local"],
            "last_remote_snapshot_retained": during["remote"],
            "warning_exposed": len(during["warnings"]) == 1 and "Cinema" in during["warnings"][0],
            "warning_does_not_leak_secret": all("test-secret" not in line for line in during["warnings"]),
            "restored_matches_first_read": after == before,
        },
    }


def child_main(args) -> int:
    repo = Path(args.repo).resolve()
    sys.path.insert(0, str(repo))
    data = tempfile.TemporaryDirectory(prefix="item5-data-")
    os.environ["JAVSP_WEB_DATA_DIR"] = str(Path(data.name) / "data")
    os.environ["JAVSP_VENDOR_DIR"] = str(repo / "vendor" / "JavSP")
    if args.section == "scan":
        section = scan_section(repo, args.films, args.dirs, args.stills)
    elif args.section == "fnos_disconnect":
        section = fnos_section()
    else:
        section = media_section()
    text = json.dumps(section, ensure_ascii=False, indent=2, sort_keys=True) + "\n"
    Path(args.child_output).parent.mkdir(parents=True, exist_ok=True)
    Path(args.child_output).write_text(text, encoding="utf-8")
    data.cleanup()
    return 0


def collect(repo: Path, args) -> dict:
    report = {
        "schema": 1,
        "label": args.label,
        "repo": str(repo),
        "commit": _git(repo, "rev-parse", "HEAD"),
        "environment": {"python": platform.python_version(), "platform": platform.platform()},
    }
    out = Path(tempfile.mkdtemp(prefix="item5-out-"))
    for name in CHILD_SECTIONS:
        target = out / f"{name}.json"
        _run([sys.executable, str(Path(__file__).resolve()), "--repo", str(repo),
              "--section", name, "--films", str(args.films), "--dirs", str(args.dirs),
              "--stills", str(args.stills), "--child-output", str(target)], repo)
        report[name] = json.loads(target.read_text(encoding="utf-8"))
    return report


def combine(before: dict, after: dict) -> dict:
    scan_equal = before["scan"] == after["scan"]
    media_equal = before["media_unreachable"] == after["media_unreachable"]
    before_fnos = before["fnos_disconnect"]
    after_fnos = after["fnos_disconnect"]
    return {
        "schema": 1,
        "baseline_commit": before["commit"],
        "candidate_commit": after["commit"],
        "scan_equal": scan_equal,
        "task_state_summary_equal": (before["scan"]["states"] == after["scan"]["states"]
                                     and before["scan"]["missing_kinds"] == after["scan"]["missing_kinds"]),
        "media_unreachable_equal": media_equal,
        "fnos_disconnect": {
            "baseline_incremental_known": before_fnos["disconnected_incremental"]["known"],
            "candidate_incremental_known": after_fnos["disconnected_incremental"]["known"],
            "baseline_full_baseline_entries": before_fnos["disconnected_full"]["baseline_entries"],
            "candidate_full_baseline_entries": after_fnos["disconnected_full"]["baseline_entries"],
            "retention_fixed": (before_fnos["disconnected_incremental"]["known"] < 2
                                and after_fnos["disconnected_incremental"]["known"] == 2),
        },
        "checks": {
            "scan_unchanged": scan_equal,
            "media_semantics_unchanged": media_equal,
            "candidate_fnos_checks": after_fnos["checks"],
            "candidate_media_checks": after["media_unreachable"]["checks"],
        },
        "baseline": before,
        "candidate": after,
    }


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--repo", type=Path, default=ROOT)
    parser.add_argument("--label", default="candidate")
    parser.add_argument("--output", type=Path)
    parser.add_argument("--section", choices=CHILD_SECTIONS, help=argparse.SUPPRESS)
    parser.add_argument("--child-output", type=Path, help=argparse.SUPPRESS)
    parser.add_argument("--films", type=int, default=120)
    parser.add_argument("--dirs", type=int, default=2)
    parser.add_argument("--stills", type=int, default=4)
    parser.add_argument("--combine", nargs=2, metavar=("BEFORE", "AFTER"),
                        help="combine two single-tree outputs into one report")
    args = parser.parse_args()
    if args.section:
        return child_main(args)
    if args.combine:
        before = json.loads(Path(args.combine[0]).read_text(encoding="utf-8"))
        after = json.loads(Path(args.combine[1]).read_text(encoding="utf-8"))
        report = combine(before, after)
    else:
        report = collect(Path(args.repo).resolve(), args)
    text = json.dumps(report, ensure_ascii=False, indent=2, sort_keys=True) + "\n"
    if args.output:
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(text, encoding="utf-8")
    else:
        print(text)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())