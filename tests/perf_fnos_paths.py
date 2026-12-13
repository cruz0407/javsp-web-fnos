"""飞牛路径 I/O 基线/候选测量：enqueue、目录枚举、签名、反查、1000 片与 50 条增量。

只使用 state/runner 的公开函数，基线提交与候选提交运行同一份脚本。
   python tests/perf_fnos_paths.py --out docs/superpowers/reports/2026-12-13-nas-v2/H/baseline.json
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import sqlite3
import statistics
import sys
import tempfile
import time
from contextlib import contextmanager
from pathlib import Path
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

from javsp_web import storage  # noqa: E402
from javsp_web.fnos_bridge import config as bridge_config  # noqa: E402
from javsp_web.fnos_bridge import state as sync_state  # noqa: E402
from javsp_web.fnos_bridge.runner import collect_nfo_files, run_once  # noqa: E402

FILMS = 1000
PER_DIR = 100
INCREMENTAL = 50

NFO = """<?xml version="1.0" encoding="UTF-8"?>
<movie>
  <title>{title}</title>
  <originaltitle>{title}</originaltitle>
  <uniqueid type="num" default="true">{code}</uniqueid>
  <plot>简介 {code}</plot>
  <runtime>120</runtime>
  <premiered>2026-01-02</premiered>
  <genre>剧情</genre>
</movie>
"""

ITEM_COLUMNS = [
    "guid", "type", "path", "title", "original_title", "sort_title", "overview",
    "runtime", "release_date", "adult", "status", "fetch_status", "nfo_path",
    "content_ratings", "update_time", "posters", "backdrops", "poster_width",
    "poster_height", "poster_type", "poster_height_width_try", "backdrop_width",
    "backdrop_height", "backdrop_height_width_try",
]


class Probe:
    def __init__(self):
        self.counts = {name: 0 for name in (
            "scandir", "listdir", "walk", "stat", "nfo_reads",
            "sql", "sql_write", "sql_count")}

    def reset(self):
        for name in self.counts:
            self.counts[name] = 0

    def sql(self, statement):
        text = " ".join(str(statement).split())
        if not text:
            return
        self.counts["sql"] += 1
        word = text.split(" ", 1)[0].upper()
        if word in {"INSERT", "UPDATE", "DELETE", "REPLACE", "CREATE", "DROP", "ALTER"}:
            self.counts["sql_write"] += 1
        if word == "SELECT" and "COUNT(" in text.upper():
            self.counts["sql_count"] += 1


def _wrap(func, name, probe):
    def counted(*args, **kwargs):
        probe.counts[name] += 1
        return func(*args, **kwargs)
    return counted


@contextmanager
def instrument(probe):
    real_connect = sqlite3.connect
    real_read_bytes = Path.read_bytes

    def connect(*args, **kwargs):
        conn = real_connect(*args, **kwargs)
        conn.set_trace_callback(probe.sql)
        return conn

    def read_bytes(path):
        probe.counts["nfo_reads"] += 1
        return real_read_bytes(path)

    with patch("os.scandir", _wrap(os.scandir, "scandir", probe)), \
            patch("os.listdir", _wrap(os.listdir, "listdir", probe)), \
            patch("os.walk", _wrap(os.walk, "walk", probe)), \
            patch("os.stat", _wrap(os.stat, "stat", probe)), \
            patch.object(Path, "read_bytes", read_bytes), \
            patch("sqlite3.connect", connect):
        yield probe


def timed(call, reps=3):
    samples = []
    for _ in range(reps):
        started = time.perf_counter()
        call()
        samples.append(time.perf_counter() - started)
    return {"median_ms": round(statistics.median(samples) * 1000, 2),
            "samples_ms": [round(item * 1000, 2) for item in samples]}


def build_media(root: Path) -> Path:
    media = root / "media"
    media.mkdir()
    stamp = 1_700_000_000_000_000_000
    for folder_index in range(FILMS // PER_DIR):
        folder = media / ("flat-%02d" % folder_index)
        folder.mkdir()
        created = [folder / "poster.jpg"]
        created[0].write_bytes(b"poster")
        for offset in range(PER_DIR):
            code = "FILM-%04d" % (folder_index * PER_DIR + offset + 1)
            video = folder / f"{code}.mp4"
            video.write_bytes(b"video-" + code.encode())
            nfo = folder / f"{code}.nfo"
            nfo.write_text(NFO.format(title="标题 " + code, code=code), encoding="utf-8")
            subtitle = folder / f"{code}.srt"
            subtitle.write_text("1\n00:00:01,000 --> 00:00:02,000\n字幕\n", encoding="utf-8")
            created.extend((video, nfo, subtitle))
        # Fixed metadata keeps the signature fingerprint comparable between runs.
        for step, path in enumerate(created):
            os.utime(path, ns=(stamp + step, stamp + step))
    return media


def media_dirs(media: Path) -> list[Path]:
    return sorted(path for path in media.iterdir() if path.is_dir())


def build_trim_db(path: Path, media: Path) -> None:
    con = sqlite3.connect(path)
    con.execute("CREATE TABLE item (%s)" % ", ".join("%s TEXT" % name for name in ITEM_COLUMNS))
    con.execute("CREATE TABLE person (guid TEXT, lan TEXT, name TEXT, original_name TEXT, "
                "know_for_department TEXT, gender TEXT, profile_path TEXT, create_time TEXT, update_time TEXT)")
    con.execute('CREATE TABLE item_person (item_guid TEXT, person_guid TEXT, role TEXT, job TEXT, '
                '"order" TEXT, department TEXT)')
    con.execute("CREATE TABLE item_tag (item_guid TEXT, tag TEXT, type TEXT, PRIMARY KEY (item_guid, tag, type))")
    rows = []
    for folder in media_dirs(media):
        for nfo in sorted(folder.glob("*.nfo")):
            code = nfo.stem
            rows.append(("guid-" + code, "Video", "/host/%s/%s.mp4" % (folder.name, code),
                         "旧 " + code))
    con.executemany("INSERT INTO item (guid,type,path,title) VALUES (?,?,?,?)", rows)
    con.commit()
    con.close()


def settings_for(media: Path, trim_db: Path, img: Path) -> bridge_config.BridgeSettings:
    return bridge_config.BridgeSettings(
        enabled=True,
        media_dirs=[str(media)],
        path_map={str(media): "/host"},
        trim_db=str(trim_db),
        trim_img_dir=str(img),
        backup_db=False,
        download_actor_images=False,
        sync_artwork=False,
        sync_subtitles=False,
        plot_backfill_enabled=False,
        overwrite=True,
    )


def wipe_state() -> None:
    for suffix in ("", "-wal", "-shm"):
        Path(str(sync_state.state_path()) + suffix).unlink(missing_ok=True)


def digest(values) -> str:
    return hashlib.sha256("\n".join(values).encode("utf-8")).hexdigest()


def run() -> dict:
    temporary = tempfile.TemporaryDirectory()
    try:
        root = Path(temporary.name)
        media = build_media(root)
        img = root / "img"
        img.mkdir()
        trim_db = root / "trimmedia.db"
        build_trim_db(trim_db, media)
        settings = settings_for(media, trim_db, img)
        data = root / "data"
        data.mkdir()
        storage.DATA_DIR = data
        extensions = [item.lower() for item in settings.media_exts]
        flat = media_dirs(media)[0]
        nfos = sorted(flat.glob("*.nfo"))
        all_nfos = sorted(media.glob("*/*.nfo"))
        videos = sorted(flat.glob("*.mp4"))
        probe = Probe()
        result = {}

        # 1. 全库：一次真实 run_once，建立 entries/基线。
        wipe_state()
        summary = run_once(settings, lambda _: None, mode="full")
        result["full_sync"] = {
            "found": summary["found"], "updated": summary["updated"],
            "failed": summary["failed"], "seconds": summary["duration"],
        }
        result["fingerprint"] = {
            "collect": digest(sorted(
                os.path.relpath(path, media)
                for path in collect_nfo_files([str(media)], extensions))),
            "signatures": digest(sorted(
                "%s:%s" % (os.path.relpath(row["nfo_path"], media), row["current_signature"])
                for row in sync_state.scan_entries(extensions, {}))),
        }

        # 2. 无变化扫描：同一份 1000 条已知条目，单轮缓存。
        result["scan_1000"] = timed(
            lambda: sync_state.scan_entries(extensions, {}), reps=3)
        probe.reset()
        with instrument(probe):
            sync_state.scan_entries(extensions, {})
        result["scan_1000"]["io"] = dict(probe.counts)

        # 3. 50 条增量：修改 50 个 NFO 后手动增量。
        for nfo in all_nfos[::len(all_nfos) // INCREMENTAL][:INCREMENTAL]:
            nfo.write_text(nfo.read_text(encoding="utf-8").replace("标题 ", "增量 "), encoding="utf-8")
        started = time.perf_counter()
        incremental = run_once(settings, lambda _: None, mode="manual")
        result["incremental_50"] = {
            "found": incremental["found"], "updated": incremental["updated"],
            "unchanged": incremental["unchanged"], "failed": incremental["failed"],
            "ms": round((time.perf_counter() - started) * 1000, 2),
        }
        result["fingerprint"]["for_paths"] = digest(sorted(
            "%s:%s" % (os.path.relpath(row["nfo_path"], media),
                       os.path.relpath(row["video_path"], media) if row["video_path"] else "")
            for row in sync_state.for_paths([str(path) for path in videos], extensions)))

        # 4. 同目录重复 enqueue（目录 + 目录下的视频文件，模拟 organized_files）。
        wipe_state()
        batch = [str(flat)] + [str(path) for path in videos[::10]]
        probe.reset()
        with instrument(probe):
            inserted = [sync_state.enqueue(batch, "scrape") for _ in range(5)]
        pending = sync_state.pending_entries()
        first = {row["key"]: row for row in pending}
        time.sleep(0.02)
        sync_state.enqueue([str(flat)], "retry")
        after = {row["key"]: row for row in sync_state.pending_entries()}
        result["enqueue_repeat"] = {
            "returns": inserted,
            "pending": len(pending),
            "io": dict(probe.counts),
            "added_at_stable": all(first[key]["added_at"] == after[key]["added_at"] for key in first),
            "reason_stable": all(first[key]["reason"] == after[key]["reason"] for key in first),
        }
        result["fingerprint"]["enqueue"] = digest(sorted(
            "%s:%s" % (os.path.relpath(row["nfo_path"], media), row["reason"])
            for row in pending))

        # 5. 视频反查：100 个显式视频路径 → 对应 NFO 与代表片。
        probe.reset()
        with instrument(probe):
            rows = sync_state.for_paths([str(path) for path in videos], extensions)
        result["for_paths_100"] = {
            "rows": len(rows),
            "with_video": sum(1 for row in rows if row["video_path"]),
            "io": dict(probe.counts),
            "ms": round(timed(
                lambda: sync_state.for_paths([str(path) for path in videos], extensions),
                reps=1)["median_ms"], 2),
        }
        return result
    finally:
        temporary.cleanup()


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--out", required=True)
    args = parser.parse_args()
    result = run()
    target = Path(args.out)
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(json.dumps(result, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(json.dumps(result, ensure_ascii=False, indent=2))


if __name__ == "__main__":
    main()