#!/usr/bin/env python3
"""Item 189·P12/P13 real-data detail regression gate (media-library shaped fixture).

Cures the "synthetic-fixture fake test" gap: the fixture is a media library as
the NAS sees it — ``media_index`` holds the films, the ``tasks`` table is empty,
and every film lives in its own directory with an NFO, poster, fanart, preview
and an ``extrafanart`` still gallery. The durable ``library_films`` rows are the
``indexed-`` discovery records the incremental scan writes (same shape as
``incremental.index_discovery``), so ``GET /api/tasks/{id}`` walks the exact
``get_task -> catalog_detail`` cold path the NAS measured 40x slow on.

189·P13 completes the NAS shape: the fixture also ships a trim media library
(``trimmedia.db`` + ``img/``, exported through the same ``JAVSP_FNOS_TRIM_*``
environment the production container carries) in which every 5th film exists
with DIFFERENT poster/backdrop artwork. Both stacks must keep resolving
fanart/backdrop/cover from the movie folder (local directory first) and must
never serve the trim library's artwork for that film.

189·P14 adds the library-survival gates: the fixture also seeds the comparable
``media_index.scan_cache`` verdicts a previous scan wrote (one ``complete``
decision per film folder), and the gate asserts that a directory ctime/mtime
change expires that cached signature while the library stays non-empty and
detail plus the four artwork routes still answer 200 — and that an EMPTY media
root (the NAS ``/video`` bad-bind shape) never deletes the durable
``library_films`` rows.

For every film the gate drives four states — cold (first touch), hot (repeat),
second hit (repeat after hot) and If-None-Match conditional — across seven
endpoints (detail / preview / fanart/0 / fanart/0?v=1 / backdrop / cover/0 /
cover/0?thumbnail=true) on BOTH stacks against the SAME fixture, and asserts:

* status parity, byte parity and JSON key-order parity for the artwork originals
  (fanart, versioned fanart, backdrop, cover) and the preview; the derived
  ``cover?thumbnail=true`` JPEG carries status + ETag + decoded-dimension
  parity because Go's stdlib encoder cannot reproduce libjpeg bytes;
* repeat/conditional timings are per-film batch means (``--second-rounds``),
  because a single Windows sample is bimodal at the 15.6ms timer tick;
* timing gates: cold detail p50(GO) <= 1.5 x p50(PY), hot detail p50(GO) <=
  p50(PY), 304 conditional revalidation p50(GO) <= 1.5 x p50(PY) on the image
  endpoints, 304 conditional revalidation p50(GO) <= 20ms on the fanart /
  backdrop / cover endpoints, hot second-hit p50(GO) <= p50(PY), and a mixed
  scenario where 6 concurrent fanart 304 revalidations must keep the preview
  request's queueing delay under 200ms. ``--skip-timing`` keeps the parity gate
  on platforms without the fast (cgo libjpeg-turbo) decoder; CI runs the full
  gate.

189·193 adds the cold-process first-paint gate (``cold_first_gate``): fresh GO
and Python processes on identical data copies with no derivative cache fire
detail + fanart/0..5?width=320 at the same instant (the detail view's cold
burst) and assert Go wall <= PY * 1.2 with every single Go request <= 250ms,
plus status / detail-JSON / ETag / dimension parity.

Usage (repository root, interpreter with requirements.txt installed)::

    python scripts/detail_gate.py --films 99 --report /tmp/detail-gate.json
    python scripts/detail_gate.py --films 24 --go-binary go/javsp-go.exe --keep

The Go binary is built from ``go/`` when ``--go-binary`` is omitted.
"""
from __future__ import annotations

import argparse
import contextlib
import io
import json
import math
import os
import platform
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path
from urllib.parse import quote

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))

import shadow_compare as sc  # noqa: E402  (Harness/Client/Report reuse)

ENDPOINTS = ("detail", "preview", "stills", "stills_v", "backdrop", "cover", "cover_thumb")
# Image endpoints answer a conditional (If-None-Match) revalidation with 304:
# the browser revalidates every fanart/cover URL on each detail paint, so this
# is the path the NAS HAR showed queueing the preview request (~1s UI stall).
IMAGE_ENDPOINTS = ("stills", "stills_v", "backdrop", "cover", "cover_thumb")
# The three endpoints the 189·P13 NAS incident broke (fanart / backdrop /
# cover): their 304 revalidation also carries an absolute budget, because a
# warm stat-keyed answer must stay in the single-digit millisecond range.
P13_IMAGE_ENDPOINTS = ("stills", "stills_v", "backdrop", "cover", "cover_thumb")
REVALIDATE_BUDGET_MS = 20.0
# `cover/0?thumbnail=true` is a derived JPEG: Go encodes with the stdlib JPEG
# writer while Python uses libjpeg (quality=82, optimize=True), so the pixel
# payload matches (same box) but the compressed bytes cannot. Its parity gate
# compares status + ETag + decoded dimensions; the unboxed artwork endpoints
# (stills / stills_v / backdrop / cover / preview) stay byte-exact.
THUMBNAIL_ENDPOINTS = ("cover_thumb",)
COLD_FACTOR = 1.5
# 189·P14: the endpoints the NAS incident broke when /video was mounted empty
# (library became empty, so detail and the artwork routes answered 404).
P14_ARTWORK_ENDPOINTS = (("stills", "/fanart/0"), ("backdrop", "/backdrop"),
                         ("cover", "/cover/0"), ("preview", "/preview"))
# 189·P15: a cold GO process must serve a derivative that the Python stack
# wrote into data/thumbnails/<cache_key>.jpg(+.revision) in milliseconds, and
# Python must read a derivative GO wrote (mutual cache recognition).
CROSS_CACHE_BUDGET_MS = 50.0
CROSS_CACHE_VERSION = "p15-cross-v1"
# 189·193: cold-process first paint. The detail view asks detail + fanart/0..5
# (width=320) at the same instant on a process that has decoded nothing yet;
# the NAS HAR measured Go detail 1089ms and fanart/0..5 496 / 1060-1112ms
# against ~0.76s for the whole burst on Python. Gate: Go wall <= PY * 1.2 and
# every single Go request <= 250ms.
COLD_FIRST_FACTOR = 1.2
COLD_FIRST_CONCURRENCY = 6
COLD_FIRST_SINGLE_BUDGET_MS = 250.0
COLD_FIRST_SETTLE_SECONDS = 0.3
# 189·194: restart startup. A cold Go process starts the image-search index
# scan in the background while the first overview request arrives. The NAS
# measured the first overview at 12.8s — exactly the scan duration — because
# the scan held tasks.db's single connection for its whole run (the same
# initialization blocked concurrent detail + fanart at ~13.5s). The gate
# simulates slow media stat with JAVSP_LIBRARY_STAT_LATENCY_MS and asserts the
# first overview <= 2s and every concurrent detail/fanart request <= 500ms
# while the background scan is still building.
STARTUP_OVERVIEW_BUDGET_MS = 2000.0
STARTUP_CONCURRENT_BUDGET_MS = 500.0
STARTUP_STAT_LATENCY_ENV = "JAVSP_LIBRARY_STAT_LATENCY_MS"
STARTUP_STAT_LATENCY_MS = "1"
# The per-file suffixes incremental.Inspector._SIGNATURE_SUFFIXES hashes into a
# directory signature (video + nfo + image extensions).
SIGNATURE_SUFFIXES = {
    ".3gp", ".avi", ".f4v", ".flv", ".iso", ".m2ts", ".m4v", ".mkv", ".mov",
    ".mp4", ".mpeg", ".rm", ".rmvb", ".ts", ".vob", ".webm", ".wmv", ".strm",
    ".mpg", ".nfo", ".jpg", ".jpeg", ".png", ".webp",
}


def directory_signature(folder: Path):
    """The entries list incremental.Inspector.directory_signature builds."""
    entries = []
    for directory in (folder, folder / "extrafanart"):
        if not directory.is_dir():
            if directory == folder:
                raise FileNotFoundError(str(directory))
            continue
        for child in directory.iterdir():
            if not child.is_file() or child.suffix.casefold() not in SIGNATURE_SUFFIXES:
                continue
            stat = child.stat()
            entries.append([str(directory), child.name, stat.st_size,
                            stat.st_mtime_ns, stat.st_ctime_ns])
    return sorted(entries)


def scan_cache_signature(folder: Path) -> str:
    """media_index.scan_cache signature (version 4, extra fanarts on)."""
    return json.dumps([4, True, directory_signature(folder)])
# 304 revalidation (warm cache hit) budget vs Python: the same stat-keyed
# freshness proof, so parity+50% covers Windows timer jitter.
REVALIDATE_FACTOR = 1.5
# Preview queueing budget under 6 concurrent fanart revalidations (HAR: six
# fanart 304s filled the browser's connection pool and the preview waited 1s).
MIXED_CONCURRENCY = 6
MIXED_QUEUE_BUDGET_MS = 200.0
MIXED_FILMS = 12


# ---------------------------------------------------------------------------
# Fixture seeding: media-library shape (media_index films, empty tasks table,
# per-film directory + NFO + poster/fanart/preview + extrafanart stills).
# ---------------------------------------------------------------------------

SEED_SOURCE = r'''
import hashlib
import json
import os
import random
import sqlite3
import sys
from pathlib import Path

from PIL import Image, ImageDraw

root = Path(sys.argv[1])
repo = Path(sys.argv[2])
films = int(sys.argv[3])
data = root / "data"
media = root / "media"
if root.exists():
    import shutil
    shutil.rmtree(root)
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


def photo(path, size, seed, quality=85):
    """Photo-like deterministic JPEG: seeded noise tile + gradients + shapes.

    Flat synthetic fills decode unrealistically fast; noise and gradients keep
    the Huffman/IDCT workload representative of real artwork. The per-pixel
    loop only touches a 128x128 tile; the upscale is C-speed.
    """
    rng = random.Random(seed)
    width, height = size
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
    image = tile.resize((width, height), Image.BILINEAR)
    draw = ImageDraw.Draw(image)
    for _ in range(6):
        x0, y0 = rng.randrange(width), rng.randrange(height)
        x1, y1 = rng.randrange(width), rng.randrange(height)
        draw.ellipse((min(x0, x1), min(y0, y1), max(x0, x1), max(y0, y1)),
                     fill=(rng.randrange(256), rng.randrange(256), rng.randrange(256)))
    path.parent.mkdir(parents=True, exist_ok=True)
    image.save(path, format="JPEG", quality=quality)


STILL_SIZES = [(640, 360), (960, 540), (1280, 720), (800, 538)]
catalog = []
records = []
for index in range(films):
    code = f"P12-{index:03d}"
    folder = media / code
    folder.mkdir(parents=True)
    video = folder / f"{code}.mp4"
    rng = random.Random(1000 + index)
    video.write_bytes(bytes(rng.randrange(256) for _ in range(64 * 1024)) * 16)
    still_count = 4 + index % 9
    series = "" if index % 3 == 0 else f"系列 {index % 7}"
    nfo = (
        "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\" ?>\n"
        f"<movie><title>影片 {index}</title><num>{code}</num>"
        f"<uniqueid type=\"num\" default=\"true\">{code}</uniqueid>"
        f"<set><name>{series or f'系列 {index % 7}'}</name></set>"
        "<actor><name>演员甲</name></actor><actor><name>演员乙</name></actor>"
        f"<studio>片商 {index % 5}</studio><premiered>2026-01-{index % 28 + 1:02d}</premiered>"
        f"<plot>剧情简介 {index}。</plot><runtime>120</runtime></movie>\n"
    )
    (folder / f"{code}.nfo").write_text(nfo, encoding="utf-8")
    photo(folder / "poster.jpg", (600, 900), 2000 + index)
    photo(folder / "fanart.jpg", (1280, 720), 3000 + index)
    photo(folder / "preview.jpg", (1280, 720), 4000 + index)
    stills = []
    for still in range(still_count):
        target = folder / "extrafanart" / f"{still + 1}.jpg"
        photo(target, STILL_SIZES[(index + still) % len(STILL_SIZES)],
              5000 + index * 32 + still)
        stills.append(str(target))
    if index % 4 == 0:
        (folder / f"{code}.srt").write_text("1\n00:00:01,000 --> 00:00:02,000\n字幕\n",
                                            encoding="utf-8")
    stat = video.stat()
    fingerprint = media_index.fingerprint(video)
    artwork = {"fanart_file": str(folder / "fanart.jpg"),
               "poster_file": str(folder / "poster.jpg"),
               "preview_pics": stills}
    media_index.save({"path": media_index.key(video), "size": stat.st_size,
                      "mtime_ns": stat.st_mtime_ns, "identity": code,
                      "fingerprint": fingerprint, "nfo": str(folder / f"{code}.nfo"),
                      "artwork": artwork})
    film_id = "indexed-" + hashlib.sha256(media_index.key(video).encode()).hexdigest()[:24]
    # Same record shape as incremental.index_discovery (no task_type, no
    # image_output, artwork_override.cover only, progress.output.save_dir).
    item = {
        "id": film_id, "status": "succeeded", "input_directory": str(video),
        "input_files": [str(video)], "title": f"影片 {index}", "cover_count": 1,
        "fanart_count": still_count,
        "artwork_override": {"cover": [str(folder / "poster.jpg")]},
        "progress": {"metadata": {"dvdid": code, "title": f"影片 {index}",
                     "actress": ["演员甲", "演员乙"], "producer": f"片商 {index % 5}",
                     "publish_date": f"2026-01-{index % 28 + 1:02d}", "series": series},
                     "output": {"save_dir": str(folder)}},
    }
    records.append(item)
    catalog.append({"id": film_id, "code": code, "folder": str(folder),
                    "stills": still_count, "video": str(video)})

# NAS-shaped trim media library (189·P13): the container mounts /trim/db with
# trimmedia.db and /trim/img with the artwork it references. Every 5th film
# also exists in that library with a DIFFERENT poster/backdrop, so the gate can
# prove the local movie folder wins over the trim library (local directory
# first).
trim_img = root / "img"
trim_img.mkdir(parents=True, exist_ok=True)
(root / "trim-cache").mkdir(parents=True, exist_ok=True)
trim_db_path = root / "trimmedia.db"
if trim_db_path.exists():
    trim_db_path.unlink()
trim = sqlite3.connect(trim_db_path)
trim.executescript("""
CREATE TABLE `item` (`guid` text, `trim_id` text, `type` text, `title` text,
  `posters` text, `poster_width` integer DEFAULT 0, `poster_height` integer DEFAULT 0,
  `backdrops` text, `backdrop_width` integer DEFAULT 0, `backdrop_height` integer DEFAULT 0,
  `path` text, `dir` text, `filename` text, `create_time` integer, `update_time` integer,
  PRIMARY KEY (`guid`));
CREATE TABLE `item_media` (`guid` text, `item_guid` text NOT NULL, `dir` text DEFAULT "",
  `path` text NOT NULL, `size` integer, `can_play` integer DEFAULT 1,
  `type` integer NOT NULL DEFAULT 1, `sort_num` integer DEFAULT 0, `mod_time` integer,
  PRIMARY KEY (`guid`));
""")
trim_entries = {}
for index, entry in enumerate(catalog):
    if index % 5 != 0:
        continue
    code = entry["code"]
    folder = Path(entry["folder"])
    video = Path(entry["video"])
    guid = hashlib.sha256(code.encode()).hexdigest()[:32]
    digest = hashlib.sha256(("trim-" + code).encode()).hexdigest()
    poster_rel = f"/{digest[:2]}/{digest[2:4]}/{digest[4:36]}.jpg"
    backdrop_rel = f"/{digest[4:6]}/{digest[6:8]}/{digest[8:40]}.jpg"
    trim_poster = trim_img / poster_rel.lstrip("/")
    trim_backdrop = trim_img / backdrop_rel.lstrip("/")
    photo(trim_poster, (500, 750), 90000 + index)
    photo(trim_backdrop, (1600, 900), 91000 + index)
    trim.execute(
        "INSERT INTO item(guid, trim_id, type, title, posters, poster_width, poster_height,"
        " backdrops, backdrop_width, backdrop_height, path, dir, filename, create_time,"
        " update_time) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
        (guid, f"tm{index}", "Movie", f"影片 {index}", poster_rel, 500, 750,
         backdrop_rel, 1600, 900, str(folder), str(folder.parent), video.name,
         1790000000, 1790000000))
    stat = video.stat()
    trim.execute(
        "INSERT INTO item_media(guid, item_guid, dir, path, size, type, mod_time)"
        " VALUES (?,?,?,?,?,1,?)",
        (hashlib.sha256(("media-" + code).encode()).hexdigest()[:32], guid,
         str(folder), str(video), stat.st_size, int(stat.st_mtime)))
    trim_entries[entry["id"]] = {"poster": str(trim_poster), "backdrop": str(trim_backdrop)}
trim.commit()
trim.close()
for entry in catalog:
    extra = trim_entries.get(entry["id"])
    entry["poster"] = str(Path(entry["folder"]) / "poster.jpg")
    entry["fanart"] = str(Path(entry["folder"]) / "fanart.jpg")
    entry["trim_poster"] = extra["poster"] if extra else None
    entry["trim_backdrop"] = extra["backdrop"] if extra else None

task_store.catalog_discovery_many(records)
# 189·P14 NAS shape: media_index.db already carries the scan_cache verdicts a
# previous scan wrote (one complete decision per film folder), so a directory
# ctime/mtime change expires a real cached signature instead of an empty table.
from javsp_web import incremental as incremental_module  # noqa: E402

scan_inspector = incremental_module.Inspector()
for entry in catalog:
    folder = Path(entry["folder"])
    video = Path(entry["video"])
    signature = json.dumps([4, True, scan_inspector.directory_signature(folder)])
    scope = json.dumps(sorted([media_index.key(video)]))
    decision = {
        "path": str(video), "name": video.name, "state": "complete",
        "label": "已完成", "reason": "NFO 有效且对应影片，所需图片完整，跳过",
        "metadata_valid": True, "nfo": str(folder / f"{entry['code']}.nfo"),
        "missing": [], "files": [str(video)],
        "availability": {"nfo": True, "title": True, "plot": True, "poster": True,
                         "fanart": True, "stills": True, "preview": True, "subtitles": 0},
        "gaps": [], "actions": [], "readonly": True, "preview_missing": False,
        "manual_plot": False,
    }
    media_index.scan_cache(scope, signature, decision)
    entry["scan_scope"] = scope
    entry["scan_signature"] = signature
# Deterministic added_at: discovery stamps now_iso(); pin it so both stacks
# compare byte-identical payloads without a <NOW> normaliser.
fixed = "2026-12-01T00:00:00+08:00"
with task_store.connection() as db:
    for row in db.execute("SELECT id, summary, payload FROM library_films").fetchall():
        summary = json.loads(row["summary"])
        payload = json.loads(row["payload"])
        summary["added_at"] = fixed
        payload["added_at"] = fixed
        db.execute("UPDATE library_films SET summary=?, payload=? WHERE id=?",
                   (json.dumps(summary, ensure_ascii=False, separators=(",", ":")),
                    json.dumps(payload, ensure_ascii=False, separators=(",", ":")),
                    row["id"]))
    db.execute("UPDATE film_added SET added_at=?", (fixed,))
    tasks_rows = db.execute("SELECT COUNT(*) FROM tasks").fetchone()[0]
    assert tasks_rows == 0, "fixture must keep the tasks table empty"

settings = {
    "enabled": False, "auto_sync_after_scrape": False, "plot_backfill_enabled": False,
    "media_dirs": [str(media)], "path_map": {}, "trim_db": str(root / "trimmedia.db"),
    "trim_img_dir": str(root / "img"), "cron": "5 2 * * *",
    "schedule_mode": "incremental", "overwrite": True, "backup_db": True,
    "download_actor_images": False, "sync_artwork": False, "sync_subtitles": False,
    "proxy": "", "http_timeout": 25, "max_img_bytes": 8388608,
    "media_exts": [".mp4", ".mkv"],
}
(data / "fnos_bridge.json").write_text(json.dumps(settings, ensure_ascii=False, indent=2),
                                       encoding="utf-8")
(data / "path-mappings.json").write_text('{"mappings":[]}', encoding="utf-8")
print(json.dumps({"fixture": str(root), "media": str(media),
                  "trim_db": str(root / "trimmedia.db"),
                  "trim_img_dir": str(root / "img"), "films": catalog},
                 ensure_ascii=False))
'''


def _image_search_state(response) -> str:
    """The image-search index state string (``building``/``ready``/...) from a
    /api/image-search/status HTTP response; ``<status N>`` when unreadable."""
    try:
        payload = json.loads(response.body.decode("utf-8"))
        return str(payload.get("state"))
    except (ValueError, AttributeError, UnicodeDecodeError):
        return f"<status {getattr(response, 'status', '?')}>"


def batch_mean(values):
    """Mean of one film's repeat batch.

    A single sample on Windows is bimodal: an answer that completes in ~1ms
    still waits for the 15.6ms timer tick whenever the client's wakeup lands
    on the wrong side of it. Both stacks pay the same penalty, but the median
    of three samples is a coin flip between "1ms" and "16ms" modes, so the
    repeat gates aggregate the batch mean instead (the additive penalty is
    diluted identically on both sides).
    """
    return sum(values) / len(values) if values else 0.0


def percentile(values, p):
    ordered = sorted(values)
    if not ordered:
        return 0.0
    rank = max(0, min(len(ordered) - 1, math.ceil(p / 100 * len(ordered)) - 1))
    return ordered[rank]


def seed_fixture(root: Path, repo: Path, python: str, films: int, reuse: bool = False):
    fixture = root / "fixture"
    manifest = fixture / "gate-manifest.json"
    if reuse and manifest.is_file():
        try:
            payload = json.loads(manifest.read_text(encoding="utf-8"))
            return fixture, Path(payload["media"]), Path(payload["trim_db"]), payload["films"]
        except (OSError, ValueError, KeyError):
            pass  # unreadable manifest: reseed below
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(("JAVSP_", "PYTHONPATH"))}
    env["PYTHONUTF8"] = "1"
    try:
        if fixture.exists():
            shutil.rmtree(fixture)
        result = subprocess.run(
            [python, "-c", SEED_SOURCE, str(fixture), str(repo), str(films)],
            cwd=repo, env=env, capture_output=True, text=True, timeout=900)
    except (OSError, subprocess.SubprocessError) as error:
        raise RuntimeError(f"fixture seed failed: {error!r}") from error
    if result.returncode != 0:
        raise RuntimeError(f"fixture seed failed:\n{result.stdout}\n{result.stderr}")
    try:
        payload = json.loads(result.stdout.strip().splitlines()[-1])
    except (ValueError, IndexError) as error:
        raise RuntimeError(f"fixture seed produced no manifest: {error!r}") from error
    with contextlib.suppress(OSError):
        manifest.write_text(json.dumps(payload, ensure_ascii=False), encoding="utf-8")
    return fixture, Path(payload["media"]), Path(payload["trim_db"]), payload["films"]


# ---------------------------------------------------------------------------
# Parity helpers
# ---------------------------------------------------------------------------

def key_order(value, prefix=""):
    """Recursive insertion-order key sequences (json.loads preserves order)."""
    out = []
    if isinstance(value, dict):
        for key, item in value.items():
            out.append(f"{prefix}.{key}")
            out.extend(key_order(item, f"{prefix}.{key}"))
    elif isinstance(value, list):
        for index, item in enumerate(value):
            out.extend(key_order(item, f"{prefix}[{index}]"))
    return out


def normalize_detail(text: str, data_dirs: list[Path]) -> str:
    normalized = sc.text_replace_data_dirs(text, data_dirs)
    return sc.normalize_task_detail_text(normalized)


def normalize_now(value, now):
    """Order-preserving <NOW> window normaliser (shadow_compare semantics).

    collection.auto.updated_at stamps the wall clock of the first enrich; the
    two stacks are requested seconds apart, so timestamps inside the run
    window are runtime state, not a parity defect. Key order is preserved.
    """
    if isinstance(value, dict):
        return {key: normalize_now(item, now) for key, item in value.items()}
    if isinstance(value, list):
        return [normalize_now(item, now) for item in value]
    if isinstance(value, str) and sc.ISO_RE.match(value) and sc._within_now_window(value):
        return "<NOW>"
    if (isinstance(value, (int, float)) and not isinstance(value, bool)
            and abs(float(value) - now) <= sc.ISO_NOW_WINDOW_SECONDS):
        return "<NOW_EPOCH>"
    return value


def compare_json(go_body: bytes, py_body: bytes, go_dirs, py_dirs):
    diffs = []
    go_text = normalize_detail(go_body.decode("utf-8"), go_dirs)
    py_text = normalize_detail(py_body.decode("utf-8"), py_dirs)
    if go_text != py_text:
        try:
            go_value, py_value = json.loads(go_text), json.loads(py_text)
        except ValueError:
            return ["body is not JSON on one side"], None
        now = time.time()
        go_value = normalize_now(go_value, now)
        py_value = normalize_now(py_value, now)
        go_text = json.dumps(go_value, ensure_ascii=False, separators=(",", ":"))
        py_text = json.dumps(py_value, ensure_ascii=False, separators=(",", ":"))
        if go_text != py_text:
            diffs.extend(sc.json_diff(go_value, py_value, prefix="detail"))
        go_keys, py_keys = key_order(go_value), key_order(py_value)
        if go_keys != py_keys:
            first = next((i for i, (a, b) in enumerate(zip(go_keys, py_keys, strict=False))
                          if a != b), min(len(go_keys), len(py_keys)))
            diffs.append(f"key order diverges at {first}: "
                         f"go={go_keys[first:first + 3]} py={py_keys[first:first + 3]}")
    return diffs, go_text


# ---------------------------------------------------------------------------
# Gate runner
# ---------------------------------------------------------------------------

class GateHarness(sc.Harness):
    """shadow_compare harness with a larger image-index readiness budget.

    The background index is throttled on both stacks (~1s/film); a 99-film
    media library needs more than shadow_compare's 90s startup window. The NAS
    shape is completed with the trim media library environment (JAVSP_FNOS_TRIM_*
    pointing at the fixture's trimmedia.db / img / cache, exactly like the
    production container).
    """

    def __init__(self, root, repo, go_binary, python, media, trim_db, report):
        super().__init__(root, repo, go_binary, python, media, trim_db, report)
        self.extra_env = {
            "JAVSP_FNOS_MEDIA_DIRS": str(media),
            "JAVSP_FNOS_TRIM_DB": str(trim_db),
            "JAVSP_FNOS_TRIM_IMG_DIR": str(trim_db.parent / "img"),
            "JAVSP_FNOS_TRIM_CACHE_DIR": str(trim_db.parent / "trim-cache"),
        }

    def wait_ready(self):
        deadline = time.monotonic() + 45
        last = ""
        for side, client in (("go", self.go_client), ("py", self.py_client)):
            while True:
                try:
                    response = client.request("GET", "/health")
                    if response.status == 200:
                        break
                    last = f"{side} health={response.status} {response.body[:200]!r}"
                except Exception as error:  # noqa: BLE001 - booting
                    last = f"{side} {error!r}"
                if time.monotonic() > deadline:
                    raise RuntimeError(f"server did not become healthy: {last}")
                time.sleep(0.15)
            response = client.login()
            if response.status != 200:
                raise RuntimeError(
                    f"{side} login failed: {response.status} {response.body[:300]!r}")
        deadline = time.monotonic() + 420
        for side, client in (("go", self.go_client), ("py", self.py_client)):
            while True:
                response = client.request("GET", "/api/image-search/status")
                try:
                    payload = json.loads(response.body)
                except (ValueError, UnicodeDecodeError):
                    payload = {}
                if response.status == 200 and payload.get("ready"):
                    break
                last = f"{side} image-search={payload or response.body[:160]!r}"
                if time.monotonic() > deadline:
                    raise RuntimeError(f"image index did not become ready: {last}")
                time.sleep(0.5)
        time.sleep(0.05)


def image_dimensions(data: bytes):
    """(width, height) of a JPEG/PNG payload, or None when it cannot decode."""
    try:
        from PIL import Image as _Image
        with _Image.open(io.BytesIO(data)) as img:
            return img.size
    except Exception:  # noqa: BLE001 - an undecodable body is a gate failure
        return None


class Gate:
    def __init__(self, harness: sc.Harness, catalog: list, report: sc.Report,
                 skip_timing: bool, hot_rounds: int, second_rounds: int = 3):
        self.h = harness
        self.catalog = catalog
        self.report = report
        self.skip_timing = skip_timing
        self.hot_rounds = hot_rounds
        self.second_rounds = max(1, second_rounds)
        self.timings = {endpoint: {state: {"go": [], "py": []}
                                   for state in ("cold", "hot", "second", "conditional")}
                        for endpoint in ENDPOINTS}
        self.parity_failures = []
        self.conditional_status = []
        self.mixed_samples = []

    def timed(self, client, path, headers=None):
        start = time.perf_counter()
        response = client.request("GET", path, headers=headers)
        elapsed = (time.perf_counter() - start) * 1000
        return response, elapsed

    def check_pair(self, name, endpoint, state, go, py, *, is_json,
                   byte_parity=True, check_dimensions=False):
        diffs = []
        extra = {}
        if go.status != py.status:
            diffs.append(f"status go={go.status} py={py.status}")
        if is_json:
            json_diffs, _ = compare_json(go.body, py.body,
                                         self.h.go_data_dirs, self.h.py_data_dirs)
            diffs.extend(json_diffs)
        elif byte_parity:
            if go.body != py.body:
                diffs.append(f"image bytes differ: go={len(go.body)} py={len(py.body)}")
        elif check_dimensions:
            # Derived JPEGs: the encoder differs (stdlib Go vs libjpeg), so the
            # pixel geometry is the comparable identity instead of the bytes.
            go_dims, py_dims = image_dimensions(go.body), image_dimensions(py.body)
            extra["dimensions"] = {"go": go_dims, "py": py_dims}
            if go.status == 200 and (go_dims is None or py_dims is None
                                     or go_dims != py_dims):
                diffs.append(f"derived image dimensions go={go_dims} py={py_dims}")
        go_etag, py_etag = go.header("etag"), py.header("etag")
        if go_etag != py_etag:
            diffs.append(f"etag go={go_etag} py={py_etag}")
        passed = not diffs
        if not passed:
            self.parity_failures.append({"name": name, "diffs": diffs})
        details = {"endpoint": endpoint, "state": state,
                   "status": {"go": go.status, "py": py.status},
                   "bytes": {"go": len(go.body), "py": len(py.body)},
                   "diffs": diffs}
        details.update(extra)
        self.report.add("byte", name, passed, gating=True, details=details)
        return passed

    def run_film(self, film):
        film_id = film["id"]
        paths = {
            "detail": f"/api/tasks/{film_id}",
            "preview": f"/api/tasks/{film_id}/preview",
            "stills": f"/api/tasks/{film_id}/fanart/0",
            "stills_v": f"/api/tasks/{film_id}/fanart/0?v=1",
            "backdrop": f"/api/tasks/{film_id}/backdrop",
            "cover": f"/api/tasks/{film_id}/cover/0",
            "cover_thumb": f"/api/tasks/{film_id}/cover/0?thumbnail=true",
        }
        for endpoint in ENDPOINTS:
            path = paths[endpoint]
            is_json = endpoint == "detail"
            derived = endpoint in THUMBNAIL_ENDPOINTS
            pair = {"is_json": is_json, "byte_parity": not derived,
                    "check_dimensions": derived}
            # Cold: first touch of this film on both freshly started stacks.
            go, go_ms = self.timed(self.h.go_client, path)
            py, py_ms = self.timed(self.h.py_client, path)
            self.timings[endpoint]["cold"]["go"].append(go_ms)
            self.timings[endpoint]["cold"]["py"].append(py_ms)
            self.check_pair(f"{film['code']} {endpoint} cold", endpoint, "cold",
                            go, py, **pair)
            # Hot: repeat rounds; keep the per-film median for the gate.
            go_hot, py_hot = [], []
            for _ in range(self.hot_rounds):
                go, ms = self.timed(self.h.go_client, path)
                go_hot.append(ms)
                py, ms = self.timed(self.h.py_client, path)
                py_hot.append(ms)
            self.timings[endpoint]["hot"]["go"].append(percentile(go_hot, 50))
            self.timings[endpoint]["hot"]["py"].append(percentile(py_hot, 50))
            self.check_pair(f"{film['code']} {endpoint} hot", endpoint, "hot",
                            go, py, **pair)
            # Second hit: dedicated repeats after the hot rounds.
            self.run_second_hit(film, endpoint, path, is_json)
            # Conditional: If-None-Match with the hot ETag (detail has no ETag
            # and must stay 200 on both sides; image endpoints must 304).
            # Batch mean of ``second_rounds`` pairs, like the second-hit gate:
            # a single sample per film is dominated by Windows timer jitter.
            etag = py.header("etag") or go.header("etag") or 'W/"gate-conditional"'
            headers = {"If-None-Match": etag}
            go_cond, py_cond = [], []
            for _ in range(self.second_rounds):
                go, go_ms = self.timed(self.h.go_client, path, headers)
                go_cond.append(go_ms)
                py, py_ms = self.timed(self.h.py_client, path, headers)
                py_cond.append(py_ms)
                if endpoint in IMAGE_ENDPOINTS:
                    self.conditional_status.append({"film": film["code"], "endpoint": endpoint,
                                                    "go": go.status, "py": py.status})
            self.timings[endpoint]["conditional"]["go"].append(batch_mean(go_cond))
            self.timings[endpoint]["conditional"]["py"].append(batch_mean(py_cond))
            conditional_pair = dict(pair)
            conditional_pair["is_json"] = is_json and go.status == 200
            self.check_pair(f"{film['code']} {endpoint} conditional", endpoint,
                            "conditional", go, py, **conditional_pair)

    def run_second_hit(self, film, endpoint, path, is_json):
        """Dedicated repeat rounds after the hot rounds: the second-hit gate.

        A warm cache must answer a repeat as fast as the first hot hit -- the
        NAS defect was a repeat getting *slower* (re-decode/re-scan per
        request). The median of ``second_rounds`` pairs is kept per film.
        """
        go_second, py_second = [], []
        go, py = None, None
        for _ in range(self.second_rounds):
            go, ms = self.timed(self.h.go_client, path)
            go_second.append(ms)
            py, ms = self.timed(self.h.py_client, path)
            py_second.append(ms)
        self.timings[endpoint]["second"]["go"].append(batch_mean(go_second))
        self.timings[endpoint]["second"]["py"].append(batch_mean(py_second))
        derived = endpoint in THUMBNAIL_ENDPOINTS
        self.check_pair(f"{film['code']} {endpoint} second", endpoint, "second",
                        go, py, is_json=is_json, byte_parity=not derived,
                        check_dimensions=derived)

    def mixed_concurrency(self):
        """6 concurrent fanart 304 revalidations must not queue the preview.

        HAR root cause: the detail paint revalidates six fanart URLs at once;
        while those six were in flight the preview request waited ~1s. The
        gate measures the preview's queueing delay above its own unloaded
        p50 on the Go stack and budgets 200ms.
        """
        films = self.catalog[:MIXED_FILMS]
        if not films:
            return
        clients = []
        for _ in range(MIXED_CONCURRENCY + 1):
            client = sc.Client(self.h.go_client.port)
            response = client.login()
            if response.status != 200:
                raise RuntimeError(f"mixed-concurrency login failed: {response.status}")
            clients.append(client)
        preview_client = clients[0]
        fanart_clients = clients[1:]
        for film in films:
            preview_path = f"/api/tasks/{film['id']}/preview"
            still_count = max(1, int(film.get("stills", 1)))
            # Warm both routes plus collect the ETags the browser would send.
            etags = []
            for index in range(min(MIXED_CONCURRENCY, still_count)):
                path = f"/api/tasks/{film['id']}/fanart/{index}"
                response = fanart_clients[0].request("GET", path)
                if response.status != 200:
                    break
                etags.append((path, response.header("etag") or '*'))
            if not etags:
                continue
            # Unloaded preview baseline (median of 3).
            warm = [self.timed(preview_client, preview_path)[1] for _ in range(3)]
            baseline = percentile(warm, 50)
            barrier = threading.Barrier(len(etags) + 1)
            responses = {}

            def revalidate(client, path, etag, gate=barrier, out=responses):
                gate.wait()
                out[path] = client.request("GET", path, headers={"If-None-Match": etag})

            def preview(target=preview_path, gate=barrier, out=responses):
                gate.wait()
                out["preview"] = self.timed(preview_client, target)

            threads = [threading.Thread(target=revalidate, args=(client, path, etag))
                       for client, (path, etag) in zip(fanart_clients, etags, strict=False)]
            threads.append(threading.Thread(target=preview))
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join()
            loaded_response, loaded_ms = responses["preview"]
            queue = max(0.0, loaded_ms - baseline)
            not_modified = sum(1 for path, _ in etags
                               if responses[path].status == 304)
            self.mixed_samples.append({
                "film": film["code"], "fanart_304": not_modified,
                "fanart_requests": len(etags), "preview_status": loaded_response.status,
                "preview_baseline_ms": round(baseline, 2),
                "preview_loaded_ms": round(loaded_ms, 2),
                "preview_queue_ms": round(queue, 2),
            })

    def local_first_checks(self):
        """NAS shape: the local movie directory wins over the trim media library.

        Every 5th fixture film also exists in the fixture's trimmedia.db (with a
        different poster/backdrop under the trim image root). Both stacks must
        keep resolving fanart/backdrop/cover from the movie folder and never
        serve the trim library's artwork for the same film.
        """
        films = [film for film in self.catalog if film.get("trim_poster")]
        failures = []
        checked = 0
        for film in films:
            folder = Path(film["folder"])
            local_poster = (folder / "poster.jpg").read_bytes()
            local_fanart = (folder / "fanart.jpg").read_bytes()
            local_still = (folder / "extrafanart" / "1.jpg").read_bytes()
            trim_poster = Path(film["trim_poster"]).read_bytes()
            trim_backdrop = Path(film["trim_backdrop"]).read_bytes()
            if local_poster == trim_poster or local_fanart == trim_backdrop:
                failures.append({"film": film["code"],
                                 "diffs": ["fixture local and trim artwork are identical"]})
                continue
            requests = (
                ("cover", f"/api/tasks/{film['id']}/cover/0", local_poster, trim_poster),
                ("backdrop", f"/api/tasks/{film['id']}/backdrop", local_fanart, trim_backdrop),
                ("fanart", f"/api/tasks/{film['id']}/fanart/0", local_still, None),
            )
            for side, client in (("go", self.h.go_client), ("py", self.h.py_client)):
                for label, path, expect_local, expect_trim in requests:
                    response = client.request("GET", path)
                    diffs = []
                    if response.status != 200:
                        diffs.append(f"status {response.status}")
                    elif expect_trim is not None and response.body == expect_trim:
                        diffs.append("served trim library artwork instead of the local file")
                    elif response.body != expect_local:
                        diffs.append(
                            f"bytes differ from the local file "
                            f"({len(response.body)} vs {len(expect_local)})")
                    checked += 1
                    if diffs:
                        failures.append({"film": film["code"], "side": side,
                                         "endpoint": label, "diffs": diffs})
        self.report.add(
            "byte",
            "local movie folder wins over the trim library (fanart/backdrop/cover)",
            not failures,
            gating=True,
            details={"films": len(films), "requests": checked,
                     "failures": failures[:10]},
        )
        return not failures

    def overview_count(self, client):
        """Films the library serves (GET /api/tasks/overview-groups -> all.count)."""
        response = client.request("GET", "/api/tasks/overview-groups", timeout=120)
        if response.status != 200:
            return None, response
        try:
            payload = json.loads(response.body or b"{}")
        except (ValueError, UnicodeDecodeError):
            payload = {}
        node = payload.get("all") or {}
        return int(node.get("count") or 0), response

    def stored_scan_signatures(self, data_dir: Path) -> dict:
        """scope -> signature rows of media_index.scan_cache in one data dir."""
        db_path = data_dir / "media_index.db"
        if not db_path.is_file():
            return {}
        connection = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
        try:
            rows = connection.execute("SELECT scope, signature FROM scan_cache").fetchall()
        except sqlite3.Error:
            return {}
        finally:
            connection.close()
        return dict(rows)

    def p14_library_gate(self):
        """189·P14 NAS regression: the library must survive a media-root change.

        NAS shape: media_index.db carries the scan_cache verdicts a previous scan
        wrote (one complete decision per film folder) while the durable
        library_films rows are the indexed- discovery records. On the NAS one
        overview request with /video mounted empty judged every film gone and
        deleted all 305 durable rows, so the library stayed empty even after
        the mount was fixed.

        The gate changes two film folders (a file written and removed inside the
        folder plus an NFO touch -> directory ctime/mtime move), which expires
        the cached directory signature, and asserts the scan_cache row is stale,
        the library is still non-empty on both stacks with equal counts, and
        detail plus the four artwork routes still answer 200.
        """
        expected = len(self.catalog)
        films = self.catalog[:2]
        if not films:
            self.report.add("byte", "P14 library survives a media-root change", True,
                            gating=False, skipped=True,
                            details={"reason": "empty fixture"})
            return True
        before = {}
        for side, client in (("go", self.h.go_client), ("py", self.h.py_client)):
            before[side], _ = self.overview_count(client)
        stale = {}
        failures = []
        for side, data_dir in (("go", self.h.go_data), ("py", self.h.py_data)):
            stored = self.stored_scan_signatures(data_dir)
            warm_rows = {film["scan_scope"]: film["scan_signature"] for film in films
                         if film.get("scan_scope")}
            if not warm_rows:
                failures.append({"side": side, "diffs": ["fixture has no scan_cache rows"]})
                continue
            for scope, signature in warm_rows.items():
                if stored.get(scope) != signature:
                    failures.append({"side": side, "scope": scope[:48],
                                     "diffs": ["seeded scan_cache row missing"]})
            for film in films:
                folder = Path(film["folder"])
                stored_signature = stored.get(film["scan_scope"], "")
                probe = folder / ".p14-probe"
                probe.write_text("x", encoding="utf-8")
                probe.unlink()
                nfo = folder / f"{film['code']}.nfo"
                if nfo.is_file():
                    stamp = time.time() + 2
                    os.utime(nfo, (stamp, stamp))
                fresh = scan_cache_signature(folder)
                stale[film["code"]] = fresh != stored_signature
                if not stale[film["code"]]:
                    failures.append({"side": side, "film": film["code"],
                                     "diffs": ["directory ctime/mtime change did not "
                                               "expire the cached signature"]})
        after = {}
        for side, client in (("go", self.h.go_client), ("py", self.h.py_client)):
            after[side], _ = self.overview_count(client)
        if before["go"] != expected or before["py"] != expected:
            failures.append({"diffs": [f"library before = {before}, want {expected}"],
                             "expected": expected, "before": before})
        if after["go"] != before["go"] or after["py"] != before["py"]:
            failures.append({"diffs": [f"library changed after the media-root move: "
                                        f"before={before} after={after}"]})
        if after["go"] in (None, 0) or after["py"] in (None, 0):
            failures.append({"diffs": [f"library emptied after the media-root move: {after}"]})
        film = films[0]
        endpoints = {"detail": f"/api/tasks/{film['id']}"}
        for label, suffix in P14_ARTWORK_ENDPOINTS:
            endpoints[label] = f"/api/tasks/{film['id']}{suffix}"
        for side, client in (("go", self.h.go_client), ("py", self.h.py_client)):
            for label, path in endpoints.items():
                response = client.request("GET", path, timeout=120)
                if response.status != 200:
                    failures.append({"side": side, "endpoint": label,
                                     "status": response.status,
                                     "diffs": [f"{label} answered {response.status} after the "
                                               f"media-root move"]})
        passed = not failures
        self.report.add("byte", "P14 library survives a media-root ctime/mtime change "
                                "(scan_cache expired, detail + artwork 200)",
                        passed, gating=True,
                        details={"films": expected, "touched": [f["code"] for f in films],
                                 "scan_cache_stale": stale, "before": before, "after": after,
                                 "failures": failures[:10]})
        return passed

    def empty_root_library_gate(self):
        """189·P14: an empty media root (bad /video bind) must not wipe the library.

        NAS incident: /video was bound to the wrong slot source, so every judged
        path stat'ed ENOENT; one overview request deleted all 305 durable
        library_films rows and the library stayed empty even after the mount was
        fixed. The gate starts the Go binary on a copy of the fixture data with
        its media root pointing at an EMPTY directory and asserts the library is
        still served and the durable rows are still there.
        """
        expected = len(self.catalog)
        work = self.h.root / "p14-empty-root"
        empty_root = work / "video"
        data = work / "data"
        if work.exists():
            try:
                shutil.rmtree(work)
            except OSError as error:
                print(f"stale empty-root workspace not removed: {error!r}", file=sys.stderr)
        empty_root.mkdir(parents=True)
        shutil.copytree(self.h.root / "fixture" / "data", data)
        # Rewrite the copied catalog so the films sit under the EMPTY root
        # (NAS: library_films paths were /video/... while /video was bound to an
        # empty source). Only the prefix inside the stored JSON text changes, so
        # it is replaced in its JSON-escaped form (Windows separators are
        # doubled inside a JSON string).
        media_prefix = json.dumps(str(self.h.media))[1:-1]
        empty_prefix = json.dumps(str(empty_root))[1:-1]
        try:
            connection = sqlite3.connect(str(data / "tasks.db"))
            try:
                rows = connection.execute(
                    "SELECT id, summary, payload FROM library_films").fetchall()
                for film_id, summary, payload in rows:
                    connection.execute(
                        "UPDATE library_films SET summary=?, payload=? WHERE id=?",
                        (summary.replace(media_prefix, empty_prefix),
                         payload.replace(media_prefix, empty_prefix), film_id))
                connection.commit()
            finally:
                connection.close()
        except sqlite3.Error as error:
            failures_prefix = [{"diffs": [f"catalog rewrite failed: {error}"]}]
        else:
            failures_prefix = []
        settings_path = data / "fnos_bridge.json"
        try:
            settings = json.loads(settings_path.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            settings = {}
        settings["media_dirs"] = [str(empty_root)]
        settings_path.write_text(json.dumps(settings, ensure_ascii=False, indent=2),
                                 encoding="utf-8")
        port = sc.free_port()
        env = {key: value for key, value in os.environ.items()
               if not key.startswith(("JAVSP_", "PYTHONPATH"))}
        env.update({
            "JAVSP_WEB_DATA_DIR": str(data),
            "JAVSP_WEB_PORT": str(port),
            "JAVSP_WEB_HOST": "127.0.0.1",
            "JAVSP_VENDOR_DIR": str(self.h.repo / "vendor" / "JavSP"),
            "JAVSP_FNOS_BRIDGE_ENABLED": "0",
            "JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE": "0",
            "JAVSP_FNOS_RUN_ON_START": "0",
            "JAVSP_WEB_DOCKER": "0",
            "JAVSP_FNOS_MEDIA_DIRS": str(empty_root),
            "PYTHONUTF8": "1",
        })
        log = work / "go-server.log"
        version = (self.h.repo / "VERSION").read_text(encoding="utf-8").strip()
        process = None
        failures = list(failures_prefix)
        served = None
        try:
            with log.open("wb") as out:
                process = subprocess.Popen(
                    [str(self.h.go_binary), "-data-dir", str(data),
                     "-web-dir", str(self.h.repo / "javsp_web" / "web"),
                     "-vendor-dir", str(self.h.repo / "vendor" / "JavSP"),
                     "-novnc-dir", str(self.h.root / "novnc"),
                     "-version", version, "-no-scheduler", "-no-task-workers"],
                    cwd=self.h.repo, env=env, stdout=out, stderr=subprocess.STDOUT)
            client = sc.Client(port)
            deadline = time.monotonic() + 60
            ready = False
            last = ""
            while time.monotonic() < deadline and process.poll() is None:
                try:
                    response = client.request("GET", "/health")
                    if response.status == 200:
                        ready = True
                        break
                    last = f"health={response.status} {response.body[:200]!r}"
                except Exception as error:  # noqa: BLE001 - booting
                    last = repr(error)
                time.sleep(0.2)
            if not ready:
                failures.append({"diffs": [f"empty-root Go server did not become healthy: {last}"]})
            else:
                login = client.login()
                if login.status != 200:
                    failures.append({"diffs": [f"empty-root login {login.status}"]})
                else:
                    served, _ = self.overview_count(client)
                    if served != expected:
                        failures.append({"diffs": [f"empty media root served {served} films, "
                                                   f"want {expected}"]})
        finally:
            if process is not None:
                process.terminate()
                with contextlib.suppress(Exception):
                    process.wait(timeout=15)
        durable = None
        try:
            connection = sqlite3.connect(str(data / "tasks.db"))
            try:
                durable = connection.execute("SELECT COUNT(*) FROM library_films").fetchone()[0]
            finally:
                connection.close()
        except sqlite3.Error as error:
            failures.append({"diffs": [f"tasks.db unreadable: {error}"]})
        if durable != expected:
            failures.append({"diffs": [f"empty media root deleted durable rows: "
                                       f"{durable} of {expected}"]})
        passed = not failures
        self.report.add("byte", "P14 empty media root (bad /video mount) keeps the library "
                                "(overview + durable library_films)",
                        passed, gating=True,
                        details={"films": expected, "served": served, "durable": durable,
                                 "failures": failures[:10]})
        return passed

    # -- 189·P15 cross-stack derivative cache -------------------------------
    def _cross_env(self, data_dir: Path, port: int) -> dict:
        h = self.h
        values = {key: value for key, value in os.environ.items()
                  if not key.startswith(("JAVSP_", "PYTHONPATH"))}
        values.update({
            "JAVSP_WEB_DATA_DIR": str(data_dir),
            "JAVSP_WEB_PORT": str(port),
            "JAVSP_WEB_HOST": "127.0.0.1",
            "JAVSP_VENDOR_DIR": str(h.repo / "vendor" / "JavSP"),
            "JAVSP_FNOS_BRIDGE_ENABLED": "0",
            "JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE": "0",
            "JAVSP_FNOS_RUN_ON_START": "0",
            "JAVSP_WEB_DOCKER": "0",
            "PYTHONUTF8": "1",
        })
        values.update(h.extra_env)
        return values

    def _start_cross_server(self, kind: str, data_dir: Path, work: Path, tag: str,
                            pause_scan: bool = True):
        h = self.h
        port = sc.free_port()
        log_path = work / f"{kind}-{tag}.log"
        out = log_path.open("wb")
        env = self._cross_env(data_dir, port)
        if kind == "go":
            version = (h.repo / "VERSION").read_text(encoding="utf-8").strip()
            cmd = [str(h.go_binary), "-data-dir", str(data_dir),
                   "-web-dir", str(h.repo / "javsp_web" / "web"),
                   "-vendor-dir", str(h.repo / "vendor" / "JavSP"),
                   "-novnc-dir", str(h.root / "novnc"),
                   "-version", version, "-no-scheduler", "-no-task-workers"]
        else:
            cmd = [h.python, "-m", "uvicorn", "javsp_web.server:app",
                   "--host", "127.0.0.1", "--port", str(port)]
        proc = subprocess.Popen(cmd, cwd=h.repo, env=env, stdout=out, stderr=subprocess.STDOUT)
        client = sc.Client(port)
        deadline = time.monotonic() + 90
        last = ""
        try:
            while time.monotonic() < deadline and proc.poll() is None:
                try:
                    response = client.request("GET", "/health")
                    if response.status == 200:
                        break
                    last = f"health={response.status} {response.body[:160]!r}"
                except Exception as error:  # noqa: BLE001 - booting
                    last = repr(error)
                time.sleep(0.15)
            else:
                raise RuntimeError(f"{kind} cross server did not become healthy: {last}")
            response = client.login()
            if response.status != 200:
                raise RuntimeError(f"{kind} cross login failed: {response.status}")
            if pause_scan:
                # Stop the background image-index scan before timing the first
                # artwork hit so CPU contention cannot masquerade as cache work.
                with contextlib.suppress(Exception):
                    client.request("POST", "/api/image-search/pause", body={"paused": True})
        except BaseException:
            self._stop_cross_proc(proc, out)
            raise
        return proc, out, client

    @staticmethod
    def _stop_cross_proc(proc, out):
        if proc is not None and proc.poll() is None:
            proc.terminate()
            with contextlib.suppress(Exception):
                proc.wait(timeout=10)
            if proc.poll() is None:
                proc.kill()
                with contextlib.suppress(Exception):
                    proc.wait(timeout=5)
        if out is not None:
            with contextlib.suppress(Exception):
                out.close()

    @staticmethod
    def _thumbnail_snapshot(data_dir: Path) -> dict:
        folder = data_dir / "thumbnails"
        if not folder.is_dir():
            return {}
        return {child.name: (child.stat().st_size, child.stat().st_mtime_ns)
                for child in folder.iterdir() if child.is_file()}

    def cross_cache_gate(self):
        """PY writes a derivative, GO reads it (cold, <=50ms), and vice versa."""
        h = self.h
        work = h.root / "cross-cache"
        if work.exists():
            with contextlib.suppress(OSError):
                shutil.rmtree(work)
        work.mkdir(parents=True, exist_ok=True)
        film = next((entry for entry in self.catalog if entry.get("stills", 0) > 0), None)
        if film is None:
            self.report.add("byte", "P15 cross-cache derivative recognition", False,
                            gating=True, details={"reason": "fixture has no film with stills"})
            return {"passed": False}
        film_id = film["id"]
        version_q = quote(CROSS_CACHE_VERSION, safe="")
        fanart_path = f"/api/tasks/{film_id}/fanart/0?width=320&v={version_q}"
        backdrop_path = f"/api/tasks/{film_id}/backdrop?width=768&v={version_q}"
        cover_path = f"/api/tasks/{film_id}/cover/0?thumbnail=true&v={version_q}"
        reverse_path = f"/api/tasks/{film_id}/fanart/0?width=480&v={version_q}"
        py_proc = py_out = go_proc = go_out = py_proc2 = py_out2 = None
        summary = {"budget_ms": CROSS_CACHE_BUDGET_MS, "film": film["code"]}
        try:
            # Phase 1: the Python stack writes its derivative cache.
            py_data = work / "py-data"
            shutil.copytree(h.root / "fixture" / "data", py_data)
            py_proc, py_out, py_client = self._start_cross_server("py", py_data, work, "write")
            py_responses = {}
            for name, path in (("fanart", fanart_path), ("backdrop", backdrop_path),
                               ("cover", cover_path)):
                response = py_client.request("GET", path)
                py_responses[name] = response
            py_files = self._thumbnail_snapshot(py_data)
            py_generated = (all(response.status == 200 for response in py_responses.values())
                            and sum(1 for name in py_files if name.endswith(".jpg")) >= 3)
            self._stop_cross_proc(py_proc, py_out)
            py_proc = py_out = None

            # Phase 2: copy the PY data dir and start a COLD GO process on it.
            go_data = work / "go-data"
            shutil.copytree(py_data, go_data)
            before = self._thumbnail_snapshot(go_data)
            go_proc, go_out, go_client = self._start_cross_server("go", go_data, work, "read")
            # Warm only the server's task-store/library connection with a list
            # call (no artwork route, no gallery decode); the fanart request
            # below is still the first touch of the PY-written derivative cache.
            with contextlib.suppress(Exception):
                go_client.request("GET", "/api/tasks?limit=1")
            fanart = py_responses["fanart"]
            start = time.perf_counter()
            first = go_client.request("GET", fanart_path)
            first_ms = (time.perf_counter() - start) * 1000
            after = self._thumbnail_snapshot(go_data)
            bytes_ok = first.status == 200 and first.body == fanart.body
            etag_ok = first.header("etag") == fanart.header("etag")
            untouched = before == after
            budget_ok = first_ms <= CROSS_CACHE_BUDGET_MS
            details = {
                "endpoint": fanart_path, "status": first.status,
                "first_hit_ms": round(first_ms, 2), "budget_ms": CROSS_CACHE_BUDGET_MS,
                "bytes": {"go": len(first.body), "py": len(fanart.body)},
                "sha256": {"go": sc.sha256_hex(first.body), "py": sc.sha256_hex(fanart.body)},
                "etag": {"go": first.header("etag"), "py": fanart.header("etag")},
                "py_derivatives": len(py_files), "go_left_cache_untouched": untouched,
                "py_generated": py_generated,
            }
            passed = (py_generated and bytes_ok and etag_ok and untouched and budget_ok)
            self.report.add("byte",
                            f"P15 cross-cache PY->GO first hit <= {CROSS_CACHE_BUDGET_MS:.0f}ms "
                            "(fanart/0 w320 served from PY derivative)",
                            passed, gating=True, details=details)
            # Backdrop width + cover thumbnail also come back byte-identical
            # from the same PY-written cache (one check each, same cold process).
            extra_ok = True
            extra_details = {}
            for name, path in (("backdrop", backdrop_path), ("cover", cover_path)):
                response = go_client.request("GET", path)
                expected = py_responses[name]
                ok = (response.status == 200 and response.body == expected.body
                      and response.header("etag") == expected.header("etag"))
                extra_details[name] = {
                    "status": response.status,
                    "bytes": {"go": len(response.body), "py": len(expected.body)},
                    "etag_equal": response.header("etag") == expected.header("etag"),
                }
                extra_ok = extra_ok and ok
            self.report.add("byte",
                            "P15 cross-cache PY->GO reads backdrop w768 + cover thumbnail derivatives",
                            extra_ok, gating=True, details=extra_details)

            # Phase 3: GO writes a derivative the Python stack never saw.
            go_written = go_client.request("GET", reverse_path)
            after_write = self._thumbnail_snapshot(go_data)
            go_wrote = go_written.status == 200 and after_write != after
            self._stop_cross_proc(go_proc, go_out)
            go_proc = go_out = None

            py_data2 = work / "py-data-reverse"
            shutil.copytree(go_data, py_data2)
            py_proc2, py_out2, py_client2 = self._start_cross_server(
                "py", py_data2, work, "reverse")
            reverse = py_client2.request("GET", reverse_path)
            reverse_ok = (go_wrote and reverse.status == 200
                          and reverse.body == go_written.body
                          and reverse.header("etag") == go_written.header("etag"))
            self.report.add("byte",
                            "P15 cross-cache GO-written derivative readable by PY "
                            "(fanart/0 w480 byte-identical, not regenerated)",
                            reverse_ok, gating=True,
                            details={
                                "endpoint": reverse_path,
                                "go_status": go_written.status, "py_status": reverse.status,
                                "bytes": {"go": len(go_written.body), "py": len(reverse.body)},
                                "sha256": {"go": sc.sha256_hex(go_written.body),
                                           "py": sc.sha256_hex(reverse.body)},
                                "go_wrote_new_cache": go_wrote,
                                "etag": {"go": go_written.header("etag"),
                                         "py": reverse.header("etag")},
                            })
            self._stop_cross_proc(py_proc2, py_out2)
            py_proc2 = py_out2 = None
            summary.update({
                "passed": bool(passed and extra_ok and reverse_ok),
                "first_hit_ms": round(first_ms, 2),
                "py_derivatives": len(py_files),
                "go_left_cache_untouched": untouched,
                "bytes_ok": bytes_ok,
                "etag_ok": etag_ok,
                "extra_ok": extra_ok,
                "reverse_ok": reverse_ok,
                "go_wrote_new_cache": go_wrote,
            })
        except BaseException as error:  # noqa: BLE001 - record as a gating failure
            summary.update({"passed": False, "error": repr(error)})
            self.report.add("byte", "P15 cross-cache derivative recognition", False,
                            gating=True, details={"reason": repr(error)})
        finally:
            for proc, out in ((py_proc, py_out), (go_proc, go_out),
                              (py_proc2, py_out2)):
                self._stop_cross_proc(proc, out)
        self.cross_summary = summary
        return summary

    # -- 189·193 cold-process first paint -----------------------------------
    def _cold_first_burst(self, port: int, film_id: str, count: int) -> dict:
        """Fire detail + fanart/0..count-1?width=320 together from a barrier.

        One client (own cookie jar) per request: the browser opens one
        connection per URL, so all seven requests must hit the server at the
        same instant. Returns the per-path (response, elapsed_ms) pairs and the
        wall time from the barrier release to the last response.
        """
        paths = [f"/api/tasks/{film_id}"]
        paths += [f"/api/tasks/{film_id}/fanart/{index}?width=320"
                  for index in range(count)]
        clients = []
        for _ in paths:
            client = sc.Client(port)
            if client.login().status != 200:
                raise RuntimeError(f"cold-first login failed on port {port}")
            clients.append(client)
        outcomes: dict[str, tuple] = {}
        barrier = threading.Barrier(len(paths) + 1)

        def fire(path, client, gate=barrier, out=outcomes):
            gate.wait()
            start = time.perf_counter()
            response = client.request("GET", path, timeout=120)
            out[path] = (response, (time.perf_counter() - start) * 1000)

        threads = [threading.Thread(target=fire, args=(path, client))
                   for path, client in zip(paths, clients, strict=False)]
        for thread in threads:
            thread.start()
        wall_start = time.perf_counter()
        barrier.wait()
        for thread in threads:
            thread.join()
        wall_ms = (time.perf_counter() - wall_start) * 1000
        return {"paths": paths, "outcomes": outcomes, "wall_ms": wall_ms}

    def cold_first_gate(self):
        """189·193: cold process first paint (detail + 6 fanart w320) at once.

        The NAS HAR showed a cold Go process answering detail in 1089ms and
        fanart/0..5 in 496ms / 1060-1112ms where Python answered the same burst
        in ~0.76s. Root cause: the detail classify and EVERY fanart/{index>0}
        request decoded the whole still gallery (6 requests x 17 stills = 102
        pure-Go decodes). This gate starts a fresh Go process and a fresh
        Python process on identical data copies without a derivative cache,
        fires the same seven requests at the same instant on each stack, and
        asserts:

        * Go wall <= PY wall * 1.2;
        * every single Go request <= 250ms;
        * status 200 on all seven routes, detail JSON parity, and ETag +
          decoded-dimension parity for the derived fanart JPEGs (Go's stdlib
          encoder differs from libjpeg, the pixels do not).
        """
        h = self.h
        film = max(self.catalog, key=lambda entry: entry.get("stills", 0))
        count = min(COLD_FIRST_CONCURRENCY, int(film.get("stills", 0)))
        name = ("cold process first paint (detail + 6 fanart w320 concurrent, "
                "GO<=PY*1.2, single<=250ms)")
        summary = {"film": film["code"], "concurrency": count,
                   "stills": int(film.get("stills", 0)),
                   "factor": COLD_FIRST_FACTOR,
                   "single_budget_ms": COLD_FIRST_SINGLE_BUDGET_MS}
        if self.skip_timing:
            self.report.add("byte", name, True, gating=False, skipped=True,
                            details={"reason": "--skip-timing", "summary": summary})
            summary.update({"passed": True, "skipped": True})
            self.cold_first_summary = summary
            return summary
        if count < 2:
            self.report.add("byte", name, False, gating=True,
                            details={"reason": "fixture has no film with >= 2 stills"})
            summary.update({"passed": False, "error": "no film with stills"})
            self.cold_first_summary = summary
            return summary
        work = h.root / "cold-first-paint"
        if work.exists():
            with contextlib.suppress(OSError):
                shutil.rmtree(work)
        work.mkdir(parents=True, exist_ok=True)
        bursts = {}
        current = None
        try:
            for kind in ("go", "py"):
                data = work / f"{kind}-data"
                shutil.copytree(h.root / "fixture" / "data", data)
                proc, out, client = self._start_cross_server(kind, data, work, "coldfirst")
                current = (proc, out)
                time.sleep(COLD_FIRST_SETTLE_SECONDS)
                bursts[kind] = self._cold_first_burst(client.port, film["id"], count)
                self._stop_cross_proc(proc, out)
                current = None
            go, py = bursts["go"], bursts["py"]
            failures = []
            for path in go["paths"]:
                go_response, _ = go["outcomes"][path]
                py_response, _ = py["outcomes"][path]
                if go_response.status != py_response.status or go_response.status != 200:
                    failures.append(f"{path}: status go={go_response.status} "
                                    f"py={py_response.status}")
            detail_path = go["paths"][0]
            detail_diffs, _ = compare_json(go["outcomes"][detail_path][0].body,
                                           py["outcomes"][detail_path][0].body,
                                           [work / "go-data"], [work / "py-data"])
            failures.extend(f"detail: {diff}" for diff in detail_diffs)
            for path in go["paths"][1:]:
                go_response, _ = go["outcomes"][path]
                py_response, _ = py["outcomes"][path]
                if go_response.header("etag") != py_response.header("etag"):
                    failures.append(f"{path}: etag go={go_response.header('etag')} "
                                    f"py={py_response.header('etag')}")
                go_dims, py_dims = (image_dimensions(go_response.body),
                                    image_dimensions(py_response.body))
                if go_dims is None or go_dims != py_dims:
                    failures.append(f"{path}: derived dims go={go_dims} py={py_dims}")
            go_times = [go["outcomes"][path][1] for path in go["paths"]]
            py_times = [py["outcomes"][path][1] for path in py["paths"]]
            wall_ok = go["wall_ms"] <= py["wall_ms"] * COLD_FIRST_FACTOR
            single_ok = max(go_times) <= COLD_FIRST_SINGLE_BUDGET_MS
            if not wall_ok:
                failures.append(f"wall go={go['wall_ms']:.1f}ms > "
                                f"py={py['wall_ms']:.1f}ms * {COLD_FIRST_FACTOR}")
            if not single_ok:
                failures.append(f"slowest go request {max(go_times):.1f}ms > "
                                f"{COLD_FIRST_SINGLE_BUDGET_MS:.0f}ms")
            summary.update({
                "passed": not failures,
                "failures": failures[:10],
                "wall_ok": wall_ok,
                "single_ok": single_ok,
                "go_wall_ms": round(go["wall_ms"], 2),
                "py_wall_ms": round(py["wall_ms"], 2),
                "go_detail_ms": round(go["outcomes"][detail_path][1], 2),
                "go_fanart_ms": [round(go["outcomes"][path][1], 2)
                                 for path in go["paths"][1:]],
                "go_slowest_ms": round(max(go_times), 2),
                "py_detail_ms": round(py["outcomes"][detail_path][1], 2),
                "py_fanart_ms": [round(py["outcomes"][path][1], 2)
                                 for path in py["paths"][1:]],
                "py_slowest_ms": round(max(py_times), 2),
            })
            self.report.add("byte", name, not failures, gating=True, details=summary)
        except BaseException as error:  # noqa: BLE001 - record as a gating failure
            summary.update({"passed": False, "error": repr(error)})
            self.report.add("byte", name, False, gating=True,
                            details={"reason": repr(error)})
        finally:
            if current is not None:
                self._stop_cross_proc(*current)
        self.cold_first_summary = summary
        return summary

    # -- 189·194 restart startup ---------------------------------------------
    def _startup_burst(self, port: int, film_id: str, count: int) -> dict:
        """Fire the first overview + detail + fanart/0..count-1?width=320 at once.

        One client (own cookie jar) per request, all released from a barrier:
        the overview is the request the NAS measured at 12.8s and the detail /
        fanart burst is what queued behind the same initialization (~13.5s).
        """
        paths = ["/api/tasks/overview-groups?by=all", f"/api/tasks/{film_id}"]
        paths += [f"/api/tasks/{film_id}/fanart/{index}?width=320"
                  for index in range(count)]
        clients = []
        for _ in paths:
            client = sc.Client(port)
            if client.login().status != 200:
                raise RuntimeError(f"startup-gate login failed on port {port}")
            clients.append(client)
        status_client = sc.Client(port)
        if status_client.login().status != 200:
            raise RuntimeError(f"startup-gate status login failed on port {port}")
        before = status_client.request("GET", "/api/image-search/status")
        outcomes: dict[str, tuple] = {}
        barrier = threading.Barrier(len(paths) + 1)

        def fire(path, client, gate=barrier, out=outcomes):
            gate.wait()
            start = time.perf_counter()
            response = client.request("GET", path, timeout=180)
            out[path] = (response, (time.perf_counter() - start) * 1000)

        threads = [threading.Thread(target=fire, args=(path, client))
                   for path, client in zip(paths, clients, strict=False)]
        for thread in threads:
            thread.start()
        wall_start = time.perf_counter()
        barrier.wait()
        for thread in threads:
            thread.join()
        wall_ms = (time.perf_counter() - wall_start) * 1000
        after = status_client.request("GET", "/api/image-search/status")
        return {"paths": paths, "outcomes": outcomes, "wall_ms": wall_ms,
                "state_before": _image_search_state(before),
                "state_after": _image_search_state(after)}

    def startup_overview_gate(self):
        """189·194: first overview after a restart must not wait for initialization.

        Starts a fresh Go process on a fixture copy whose image-search index
        has to be built from scratch (the background scan keeps running for
        tens of seconds) and immediately fires the first overview together
        with detail + fanart/0..5?width=320. Slow media stat is simulated with
        JAVSP_LIBRARY_STAT_LATENCY_MS. Asserts:

        * first overview <= 2000ms;
        * every concurrent detail/fanart request <= 500ms;
        * all routes answer 200 and the background scan is still ``building``
          while those requests were served (the overview did not wait for it).
        """
        h = self.h
        film = max(self.catalog, key=lambda entry: entry.get("stills", 0))
        count = min(COLD_FIRST_CONCURRENCY, int(film.get("stills", 0)))
        name = ("restart first overview <=2s + detail/fanart <=500ms while the "
                "image-search scan is building (slow stat)")
        summary = {"film": film["code"], "concurrency": count,
                   "overview_budget_ms": STARTUP_OVERVIEW_BUDGET_MS,
                   "concurrent_budget_ms": STARTUP_CONCURRENT_BUDGET_MS,
                   "stat_latency_ms": STARTUP_STAT_LATENCY_MS}
        if self.skip_timing:
            self.report.add("byte", name, True, gating=False, skipped=True,
                            details={"reason": "--skip-timing", "summary": summary})
            summary.update({"passed": True, "skipped": True})
            self.startup_summary = summary
            return summary
        if count < 1:
            self.report.add("byte", name, False, gating=True,
                            details={"reason": "fixture has no film with stills"})
            summary.update({"passed": False, "error": "no film with stills"})
            self.startup_summary = summary
            return summary
        work = h.root / "startup-overview"
        if work.exists():
            with contextlib.suppress(OSError):
                shutil.rmtree(work)
        with contextlib.suppress(OSError):
            work.mkdir(parents=True, exist_ok=True)
        current = None
        previous_env = dict(h.extra_env)
        try:
            h.extra_env[STARTUP_STAT_LATENCY_ENV] = STARTUP_STAT_LATENCY_MS
            data = work / "go-data"
            shutil.copytree(h.root / "fixture" / "data", data)
            proc, out, client = self._start_cross_server(
                "go", data, work, "startup", pause_scan=False)
            current = (proc, out)
            burst = self._startup_burst(client.port, film["id"], count)
            self._stop_cross_proc(proc, out)
            current = None
            failures = []
            for path in burst["paths"]:
                response, _ = burst["outcomes"][path]
                if response.status != 200:
                    failures.append(f"{path}: status={response.status}")
            overview_path = burst["paths"][0]
            overview_ms = burst["outcomes"][overview_path][1]
            first_view = burst["outcomes"][overview_path][0]
            if not first_view.body:
                failures.append("overview body is empty")
            others = [burst["outcomes"][path][1] for path in burst["paths"][1:]]
            slowest = max(others) if others else 0.0
            if overview_ms > STARTUP_OVERVIEW_BUDGET_MS:
                failures.append(f"first overview {overview_ms:.1f}ms > "
                                f"{STARTUP_OVERVIEW_BUDGET_MS:.0f}ms")
            if slowest > STARTUP_CONCURRENT_BUDGET_MS:
                failures.append(f"slowest concurrent detail/fanart {slowest:.1f}ms > "
                                f"{STARTUP_CONCURRENT_BUDGET_MS:.0f}ms")
            if burst["state_after"] != "building":
                failures.append(
                    "image-search state after the burst = "
                    f"{burst['state_after']!r}, want 'building' (the scan must still "
                    "be running: requests must not wait for initialization)")
            summary.update({
                "passed": not failures,
                "failures": failures[:10],
                "overview_ms": round(overview_ms, 2),
                "detail_ms": round(burst["outcomes"][burst["paths"][1]][1], 2),
                "fanart_ms": [round(burst["outcomes"][path][1], 2)
                              for path in burst["paths"][2:]],
                "slowest_concurrent_ms": round(slowest, 2),
                "wall_ms": round(burst["wall_ms"], 2),
                "image_search_state_before": burst["state_before"],
                "image_search_state_after": burst["state_after"],
            })
            self.report.add("byte", name, not failures, gating=True, details=summary)
        except BaseException as error:  # noqa: BLE001 - record as a gating failure
            summary.update({"passed": False, "error": repr(error)})
            self.report.add("byte", name, False, gating=True,
                            details={"reason": repr(error)})
        finally:
            h.extra_env.clear()
            h.extra_env.update(previous_env)
            if current is not None:
                self._stop_cross_proc(*current)
        self.startup_summary = summary
        return summary

    def timing_gates(self):
        summary = {}
        for endpoint in ENDPOINTS:
            for state in ("cold", "hot", "second", "conditional"):
                go = self.timings[endpoint][state]["go"]
                py = self.timings[endpoint][state]["py"]
                if not go and not py:
                    continue
                summary[f"{endpoint}_{state}"] = {
                    "go_p50_ms": round(percentile(go, 50), 2),
                    "go_p95_ms": round(percentile(go, 95), 2),
                    "py_p50_ms": round(percentile(py, 50), 2),
                    "py_p95_ms": round(percentile(py, 95), 2),
                    "films": len(go),
                }
        cold = summary["detail_cold"]
        hot = summary["detail_hot"]
        cold_ok = cold["go_p50_ms"] <= COLD_FACTOR * cold["py_p50_ms"]
        hot_ok = hot["go_p50_ms"] <= hot["py_p50_ms"]
        # 304 conditional revalidation: a warm cache hit must stay within 1.5x
        # Python (the NAS regression was 47x: 725ms GO vs 15ms PY).
        revalidate = {endpoint: summary.get(f"{endpoint}_conditional")
                      for endpoint in IMAGE_ENDPOINTS}
        revalidate_ok = all(
            entry is not None
            and entry["go_p50_ms"] <= REVALIDATE_FACTOR * entry["py_p50_ms"]
            for entry in revalidate.values())
        # Absolute warm-304 budget for the three endpoints 189·P13 re-verified
        # on the NAS (fanart/backdrop/cover): a stat-keyed answer is single-digit
        # milliseconds, so the p50 must stay under the 20ms budget.
        p13_revalidate = {endpoint: summary.get(f"{endpoint}_conditional")
                          for endpoint in P13_IMAGE_ENDPOINTS}
        revalidate_budget_ok = all(
            entry is not None and entry["go_p50_ms"] <= REVALIDATE_BUDGET_MS
            for entry in p13_revalidate.values())
        # Hot second hit: a repeat must be no slower than Python on every route.
        second = {endpoint: summary.get(f"{endpoint}_second") for endpoint in ENDPOINTS}
        second_ok = all(entry is not None and entry["go_p50_ms"] <= entry["py_p50_ms"]
                        for entry in second.values())
        # 304 semantics: every image conditional request must answer 304.
        missed = [sample for sample in self.conditional_status
                  if sample["go"] != 304 or sample["py"] != 304]
        queues = [sample["preview_queue_ms"] for sample in self.mixed_samples]
        mixed = {
            "films": len(self.mixed_samples),
            "concurrent_fanart": MIXED_CONCURRENCY,
            "fanart_304_all": sum(1 for sample in self.mixed_samples
                                  if sample["fanart_304"] == sample["fanart_requests"]),
            "preview_queue_p50_ms": round(percentile(queues, 50), 2),
            "preview_queue_p95_ms": round(percentile(queues, 95), 2),
            "preview_queue_max_ms": round(max(queues), 2) if queues else 0.0,
            "budget_ms": MIXED_QUEUE_BUDGET_MS,
            "samples": self.mixed_samples,
        }
        mixed_ok = bool(queues) and mixed["preview_queue_p50_ms"] <= MIXED_QUEUE_BUDGET_MS
        second_only = {
            "endpoint_second_p50_ms": second,
            "conditional_revalidation": revalidate,
            "conditional_revalidation_budget": p13_revalidate,
            "conditional_budget_ms": REVALIDATE_BUDGET_MS,
            "conditional_status_mismatches": missed[:10],
            "mixed_concurrency": mixed,
        }
        if self.skip_timing:
            self.report.add("byte", "timing gates (--skip-timing)", True, gating=False,
                            details={"reason": "timing not gated on this platform",
                                     "summary": summary})
        else:
            self.report.add("byte", f"cold detail p50 GO<=PY*{COLD_FACTOR}", cold_ok,
                            gating=True, details=cold)
            self.report.add("byte", "hot detail p50 GO<=PY", hot_ok, gating=True,
                            details=hot)
            self.report.add("byte",
                            f"304 revalidation p50 GO<=PY*{REVALIDATE_FACTOR} "
                            "(fanart/backdrop/cover)",
                            revalidate_ok, gating=True, details=revalidate)
            self.report.add("byte",
                            f"304 revalidation p50 GO<={REVALIDATE_BUDGET_MS:.0f}ms "
                            "(fanart/backdrop/cover)",
                            revalidate_budget_ok, gating=True, details=p13_revalidate)
            self.report.add("byte", "hot second-hit p50 GO<=PY (all routes)", second_ok,
                            gating=True, details=second)
            self.report.add("byte", "image conditional requests answer 304 on both stacks",
                            not missed, gating=True, details={"mismatches": missed[:10],
                                                              "checked": len(self.conditional_status)})
            self.report.add("byte",
                            f"preview queueing p50 <= {MIXED_QUEUE_BUDGET_MS:.0f}ms under "
                            f"{MIXED_CONCURRENCY} concurrent fanart 304s",
                            mixed_ok, gating=True, details=mixed)
        summary["gates"] = second_only
        return summary


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--repo-root", type=Path, default=ROOT)
    parser.add_argument("--films", type=int, default=99)
    parser.add_argument("--hot-rounds", type=int, default=5)
    parser.add_argument("--second-rounds", type=int, default=5,
                        help="repeat rounds behind the second-hit/304 gates")
    parser.add_argument("--skip-mixed", action="store_true",
                        help="skip the 6-concurrent fanart+preview scenario")
    parser.add_argument("--go-binary", type=Path, default=None)
    parser.add_argument("--python", default=sys.executable)
    parser.add_argument("--work-dir", type=Path, default=None)
    parser.add_argument("--keep", action="store_true")
    parser.add_argument("--report", type=Path, default=None)
    parser.add_argument("--skip-timing", action="store_true",
                        help="parity-only run (platforms without the cgo fast decoder)")
    parser.add_argument("--reuse-fixture", action="store_true",
                        help="reuse the work-dir fixture when its manifest exists")
    args = parser.parse_args(argv)
    repo = args.repo_root.resolve()
    if args.work_dir:
        root = args.work_dir.resolve()
        root.mkdir(parents=True, exist_ok=True)
        keep = True
    else:
        root = Path(tempfile.mkdtemp(prefix="javsp-detail-gate-"))
        keep = args.keep
    report = sc.Report()
    harness = None
    gate = None
    gate_summary = {}
    catalog = []
    try:
        fixture, media, trim_db, catalog = seed_fixture(root, repo, args.python, args.films,
                                                        reuse=args.reuse_fixture)
        go_binary = args.go_binary.resolve() if args.go_binary else sc.build_go_binary(repo, root)
        harness = GateHarness(root, repo, go_binary, args.python, media, trim_db, report)
        print(f"Fixture: {fixture} ({len(catalog)} films)", file=sys.stderr)
        print(f"Go binary: {go_binary}", file=sys.stderr)
        harness.start()
        gate = Gate(harness, catalog, report, args.skip_timing, args.hot_rounds,
                    args.second_rounds)
        for film in catalog:
            gate.run_film(film)
        gate.local_first_checks()
        gate.p14_library_gate()
        gate.empty_root_library_gate()
        if not args.skip_mixed:
            gate.mixed_concurrency()
        gate_summary = gate.timing_gates()
        harness.stop()
        cross_summary = gate.cross_cache_gate()
        gate_summary["cross_cache"] = cross_summary
        cold_first_summary = gate.cold_first_gate()
        gate_summary["cold_first"] = cold_first_summary
        startup_summary = gate.startup_overview_gate()
        gate_summary["startup_overview"] = startup_summary
    except BaseException as error:  # noqa: BLE001
        report.note(f"gate aborted: {error!r}")
        if harness is not None:
            report.note("go server log tail: " + harness.log_tail(harness.go_log, 2000))
            report.note("python server log tail: " + harness.log_tail(harness.py_log, 2000))
        for note in report.notes:
            print(note[:3000], file=sys.stderr)
        report.print_summary()
        if harness is not None:
            harness.stop()
        if not (args.work_dir or keep):
            shutil.rmtree(root, ignore_errors=True)
        return 2
    finally:
        if harness is not None:
            harness.stop()

    report.print_summary()
    payload = {
        "tool": "scripts/detail_gate.py",
        "generated_at": sc.iso_now(),
        "platform": platform.platform(),
        "repo_root": str(repo),
        "go_binary": str(harness.go_binary) if harness else None,
        "films": len(catalog),
        "skip_timing": args.skip_timing,
        "timing": gate_summary,
        "cross_cache": getattr(gate, "cross_summary", None) if gate else None,
        "cold_first": getattr(gate, "cold_first_summary", None) if gate else None,
        "startup_overview": getattr(gate, "startup_summary", None) if gate else None,
        "parity_failures": gate.parity_failures if gate else [],
        "notes": report.notes,
        "summary": report.summary(),
        "checks": report.checks,
    }
    if args.report:
        try:
            args.report.parent.mkdir(parents=True, exist_ok=True)
            args.report.write_text(sc.dump_json(payload), encoding="utf-8")
            print(f"Report written: {args.report}", file=sys.stderr)
        except OSError as error:
            print(f"report write failed: {error!r}", file=sys.stderr)
    if gate:
        try:
            print(json.dumps(payload["timing"], ensure_ascii=False, indent=2))
        except (ValueError, TypeError) as error:
            print(f"timing summary render failed: {error!r}", file=sys.stderr)
    if not (args.work_dir or keep):
        with contextlib.suppress(OSError):
            shutil.rmtree(root)
    else:
        print(f"Workspace kept: {root}", file=sys.stderr)
    return report.exit_code()


if __name__ == "__main__":
    raise SystemExit(main())
