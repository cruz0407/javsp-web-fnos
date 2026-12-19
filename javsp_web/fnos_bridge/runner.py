"""同步执行：扫描 NFO → 写入飞牛影视数据库。"""
from __future__ import annotations

import bisect
import hashlib
import json
import os
from pathlib import Path
import time
from functools import cache
from typing import Callable

from . import nfo as nfo_parser
from . import pins
from . import state as sync_state
from .config import BridgeSettings
from .trimdb import TrimDB
from .video_match import AMBIGUOUS, folder_mixed, match_video
from ..scrape_status import internal_media_path
from ..storage import VENDOR_DIR

LogFn = Callable[[str], None]
IMAGE_EXTS = (".jpg", ".jpeg", ".png", ".webp", ".bmp")
# Upper bound on newly discovered (unregistered) NFOs handled in one incremental
# round; a persisted cursor rotates through any larger backlog across rounds.
DISCOVERY_LIMIT = 50


@cache
def _actor_aliases():
    path = VENDOR_DIR / "data" / "actress_alias.json"
    try:
        groups = json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return {}
    owners = {}
    for canonical, aliases in groups.items():
        for name in (canonical, *aliases):
            if name:
                owners.setdefault(name, set()).add(canonical)
    result = {}
    for canonical, aliases in groups.items():
        if owners[canonical] != {canonical}:
            continue
        names = tuple(name for name in dict.fromkeys(aliases)
                      if name != canonical and owners.get(name) == {canonical})
        for name in (canonical, *names):
            result[name] = (canonical, names)
    return result


def _find_local_image(directory: str, stems: list[str], names: frozenset | None = None) -> str:
    for stem in stems:
        for ext in IMAGE_EXTS:
            name = stem + ext
            candidate = os.path.join(directory, name)
            if (name in names) if names is not None else os.path.isfile(candidate):
                return candidate
    return ""


def _find_local_fanart(directory: str, names: frozenset | None = None) -> str:
    direct = _find_local_image(directory, ["fanart", "background", "backdrop"], names)
    if direct:
        return direct
    for sub in ("extrafanart", "extrathumbs"):
        subdir = os.path.join(directory, sub)
        if os.path.isdir(subdir):
            for name in sorted(os.listdir(subdir)):
                if name.lower().endswith(IMAGE_EXTS):
                    return os.path.join(subdir, name)
    return ""


def _artwork_relative(guid: str, kind: str, version: int | None = 0) -> str:
    """Target path for one artwork; the registry version changes the path.

    fnOS and browsers cache thumbnails by relative path, so two different
    posters must never share ``poster-<guid>.webp``. ``version=0`` keeps the
    legacy fixed name only long enough for the next sync to migrate it.
    """
    return pins.relative(guid, kind, int(version or 0))


def _file_marker(path: str) -> list | None:
    """Cheap identity for a source/target file: size and nanosecond mtime."""
    try:
        stat = os.stat(path)
    except OSError:
        return None
    return [int(stat.st_size), int(stat.st_mtime_ns)]


def _file_digest(path: str) -> str:
    digest = hashlib.sha256()
    try:
        with open(path, "rb") as handle:
            for chunk in iter(lambda: handle.read(1024 * 1024), b""):
                digest.update(chunk)
    except OSError:
        return ""
    return digest.hexdigest()


def _artwork_target(img_root: str, relative: str) -> str:
    return os.path.join(img_root, relative.lstrip("/\\"))


def _artwork_target_marker(img_root: str, relative: str) -> list | None:
    return _file_marker(_artwork_target(img_root, relative))


def _write_webp(source: str, img_root: str, relative: str, quality: int = 90) -> tuple[int, int] | None:
    try:
        from PIL import Image
    except ImportError:
        return None
    target = _artwork_target(img_root, relative)
    temporary = "%s.%d.tmp" % (target, os.getpid())
    try:
        os.makedirs(os.path.dirname(target), exist_ok=True)
        with Image.open(source) as image:
            image = image.convert("RGB")
            image.save(temporary, "WEBP", quality=quality, method=4)
            size = image.size
        # A failed/partial encode must never leave a file that looks like a valid poster.
        os.replace(temporary, target)
        return size
    except Exception:  # noqa: BLE001 - 单张图片失败由调用方记录并重试
        try:
            os.remove(temporary)
        except OSError:
            pass
        return None


ARTWORK_COLUMNS = {"poster": "posters", "fanart": "backdrops"}


def _artwork_reference(db: TrimDB, guid: str, kind: str, relative: str) -> bool:
    """True while the item row still points at the exact WebP file we wrote."""
    column = ARTWORK_COLUMNS[kind]
    if not db.has_column("item", column):
        return True
    row = db.conn.execute("SELECT %s FROM item WHERE guid = ?" % column, (guid,)).fetchone()
    return bool(row) and str(row[0] or "") == relative


def _artwork_in_use(db: TrimDB, kind: str, relative: str) -> bool:
    """True while any item row still displays this exact artwork path."""
    column = ARTWORK_COLUMNS[kind]
    if not db.has_column("item", column):
        return False
    row = db.conn.execute("SELECT 1 FROM item WHERE %s = ? LIMIT 1" % column,
                          (relative,)).fetchone()
    return row is not None


def _artwork_version(guid: str, kind: str, digest: str, stored: dict) -> int:
    """Pick the version to display for this source.

    The registry pin wins while its recorded source digest still matches: a
    force refresh may deliberately point at the same bytes under a newer URL,
    and a full sync must not drag it back. A matching stored stamp survives a
    state file that lost the registry; changed content always advances.
    """
    stored_rel = str(stored.get("rel") or "")
    stored_version = pins.version_of(guid, kind, stored_rel) or 0
    pin = pins.entry(guid, kind)
    pin_version = pins.version_of(guid, kind, str(pin.get("rel") or "")) or 0
    pin_digest = str(pin.get("source_sha256") or "")
    if stored_version and pins.pinned(guid, kind, stored_rel, digest):
        # A newer stamp that the registry missed (failed registry write)
        # still wins; never regress a live URL.
        return max(pin_version, stored_version)
    if pin_version and (not pin_digest or pin_digest == digest):
        return pin_version
    if stored_version and stored.get("hash") == digest:
        return stored_version
    return pins.next_version(guid, kind, floor=max(stored_version, pin_version))


def _prune_artwork_versions(db: TrimDB, img_root: str, guid: str, kind: str,
                            keep: str) -> None:
    """Delete this item's older WebP files once no row references them.

    Versioned names are what makes fnOS reload a changed poster, but every
    re-scrape would otherwise leave one file behind forever. Only the exact
    ``<kind>-<guid>`` family is touched, and only after the rows point at
    ``keep``; files still referenced by any row are retained.
    """
    if db.dry_run or not keep:
        return
    directory = os.path.dirname(_artwork_target(img_root, keep))
    prefix = "%s-%s" % (kind, guid)
    try:
        names = os.listdir(directory)
    except OSError:
        return
    head = keep[:keep.rfind("/") + 1]
    for name in names:
        if not name.endswith(".webp") or not (
                name == prefix + ".webp" or name.startswith(prefix + "-")):
            continue
        relative = head + name
        if relative == keep or _artwork_in_use(db, kind, relative):
            continue
        try:
            os.remove(os.path.join(directory, name))
        except OSError:
            continue


def sync_artwork(db: TrimDB, item_guid: str, directory: str, settings: BridgeSettings, log: LogFn,
                 names: frozenset | None = None, previous: dict | None = None,
                 verify: bool = False) -> tuple[int, dict, list[str]]:
    """Write artwork under the film's version lock so refresh cannot race it."""
    with pins.film_lock(item_guid):
        return _sync_artwork(db, item_guid, directory, settings, log, names, previous, verify)


def _sync_artwork(db: TrimDB, item_guid: str, directory: str, settings: BridgeSettings, log: LogFn,
                  names: frozenset | None = None, previous: dict | None = None,
                  verify: bool = False) -> tuple[int, dict, list[str]]:
    """把目录里的 poster/fanart 写进飞牛影视图片目录并更新数据库。

    Returns ``(written, stamps, errors)``. ``stamps`` records what the DB now
    references (source hash, target marker, item/directory refs) so a later run
    can prove it is unchanged without encoding or copying the image again.
    ``errors`` names kinds that could not be written; the caller must not mark
    the film as succeeded, otherwise a transient failure would never retry.
    """
    if not settings.sync_artwork:
        return 0, {}, []
    poster = _find_local_image(directory, ["poster", "cover"], names)
    fanart = _find_local_fanart(directory, names)
    if not poster and not fanart:
        return 0, {}, []
    if db.dry_run:
        _log_lines(log, "[dry-run] %s 将写入封面/背景" % os.path.basename(directory))
        return (1 if (poster or fanart) else 0), {}, []
    previous = previous if isinstance(previous, dict) else {}
    stamps: dict[str, dict] = {}
    infos: dict[str, tuple] = {}
    rewritten: set[str] = set()
    errors: list[str] = []
    written = 0
    for kind, source, quality in (("poster", poster, 90), ("fanart", fanart, 88)):
        if not source:
            continue
        marker = _file_marker(source)
        if marker is None:
            errors.append(kind)
            continue
        stored = previous.get(kind)
        stored = stored if isinstance(stored, dict) else {}
        if stored.get("src") == marker and not verify and stored.get("hash"):
            digest = str(stored["hash"])
        else:
            digest = _file_digest(source)
        if not digest:
            # Without a content identity two different posters could be
            # mistaken for the same source; leave the row pending instead.
            errors.append(kind)
            continue
        version = _artwork_version(item_guid, kind, digest, stored)
        relative = _artwork_relative(item_guid, kind, version)
        target_marker = _artwork_target_marker(settings.trim_img_dir, relative)
        if (stored.get("rel") == relative and stored.get("hash") == digest
                and stored.get("tgt") == target_marker
                and stored.get("w") and stored.get("h")):
            stamps[kind] = {**stored, "src": marker, "ver": str(version)}
            infos[kind] = (relative, int(stored["w"]), int(stored["h"]))
            continue
        size = _write_webp(source, settings.trim_img_dir, relative, quality=quality)
        if not size:
            errors.append(kind)
            continue
        info = {"rel": relative, "w": int(size[0]), "h": int(size[1]), "src": marker,
                "hash": digest, "ver": str(version),
                "tgt": _artwork_target_marker(settings.trim_img_dir, relative)}
        stamps[kind] = info
        infos[kind] = (relative, info["w"], info["h"])
        rewritten.add(kind)
        written += 1
    if not infos:
        return written, stamps, errors
    references = [item_guid]
    for member in db.items_for_directory(db.to_host_path(directory)):
        if member["guid"] not in references:
            references.append(member["guid"])
    for reference in references:
        poster_info = infos.get("poster")
        if poster_info and "poster" not in rewritten \
                and _artwork_reference(db, reference, "poster", poster_info[0]):
            poster_info = None
        fanart_info = infos.get("fanart")
        if fanart_info and "fanart" not in rewritten \
                and _artwork_reference(db, reference, "fanart", fanart_info[0]):
            fanart_info = None
        if poster_info or fanart_info:
            db.update_artwork(reference, poster=poster_info, fanart=fanart_info)
    for stamp in stamps.values():
        stamp["refs"] = list(references)
    for kind, info in infos.items():
        stamp = stamps[kind]
        version = int(stamp.get("ver") or 0)
        digest = str(stamp.get("hash") or "")
        pinned = pins.entry(item_guid, kind)
        if (pinned.get("rel") != info[0] or pinned.get("version") != version
                or pinned.get("source_sha256") != digest):
            pins.remember(item_guid, kind, {
                "rel": info[0],
                "version": version,
                "source_sha256": digest,
                "width": int(info[1]),
                "height": int(info[2]),
                "updated_at": int(time.time()),
            })
        _prune_artwork_versions(db, settings.trim_img_dir, item_guid, kind, info[0])
    return written, stamps, errors


def _log_lines(log: LogFn, message: str, level: str = "INFO") -> None:
    log(f"[{level}] {message}")


def _video_candidates(media_exts: list[str],
                      entries: list[tuple[str, bool, bool]]) -> list[tuple[str, bool]]:
    """视频扩展名的候选及其是否真实文件；目录快照已给出文件类型，不再逐个 stat。"""
    extensions = {str(item).lower() for item in media_exts}
    return [(name, True) for name, is_file, _ in entries
            if is_file and os.path.splitext(name)[1].lower() in extensions]


def collect_nfo_files(media_dirs: list[str], media_exts: list[str]) -> list[str]:
    """Collect matched sidecars, including multiple movies in a flat folder.

    Mirrors ``nfo_for_video`` per directory but folds the reverse lookup into one
    pass: exact stems are checked once, and the movie.nfo fallback only needs the
    group of video keys, not a fresh full-file scan per video.
    """
    from ..scrape_status import VIDEO_EXTENSIONS
    from ..scrape_status import movie_file_key

    extensions = {str(item).lower() for item in media_exts}
    selected: set[str] = set()
    for root_dir in media_dirs:
        if not os.path.isdir(root_dir):
            continue
        for current, dirs, files in os.walk(root_dir):
            dirs[:]=[name for name in dirs if not internal_media_path(os.path.join(current,name))]
            if internal_media_path(current):continue
            dirs[:] = [name for name in dirs if not name.startswith('.')]
            if os.path.basename(current).startswith('.'):
                continue
            nfos = sorted((name for name in files if name.lower().endswith('.nfo')), key=str.casefold)
            if not nfos:
                continue
            file_set = set(files)
            video_names = [name for name in files if os.path.splitext(name)[1].lower() in VIDEO_EXTENSIONS]
            video_keys = {movie_file_key(name) for name in video_names}
            extra_keys: dict[str, set] = {}
            movie_nfo = next((name for name in nfos if name.casefold() == 'movie.nfo'), nfos[0])
            by_stem = {}
            for name in nfos:
                by_stem.setdefault(os.path.splitext(name)[0].casefold(), name)
            matches = set()
            for name in files:
                suffix = os.path.splitext(name)[1].lower()
                if suffix not in extensions:
                    continue
                exact_name = os.path.splitext(name)[0] + '.nfo'
                if exact_name in file_set or os.path.isfile(os.path.join(current, exact_name)):
                    matches.add(os.path.join(current, exact_name))
                    continue
                fallback = by_stem.get(os.path.splitext(name)[0].casefold())
                if fallback is None:
                    keys = video_keys
                    if suffix not in VIDEO_EXTENSIONS:
                        if suffix not in extra_keys:
                            extra_keys[suffix] = {movie_file_key(other) for other in files
                                                  if os.path.splitext(other)[1].lower() == suffix}
                        keys = video_keys | extra_keys[suffix]
                    if len(keys) == 1:
                        fallback = movie_nfo
                if fallback:
                    matches.add(os.path.join(current, fallback))
            # Keep ambiguous/unmatched NFOs visible as skipped results.
            selected.update(matches or {os.path.join(current, name) for name in nfos})
    return sorted(selected)


def _unreachable_roots(media_dirs: list[str]) -> list[str]:
    """Configured roots that are not mounted right now (not the same as an empty folder)."""
    return [str(root) for root in media_dirs if root and not os.path.isdir(root)]


def _inside_root(path: str, roots: list[str]) -> bool:
    target = os.path.normcase(os.path.abspath(str(path)))
    for root in roots:
        base = os.path.normcase(os.path.abspath(str(root)))
        try:
            if os.path.commonpath([target, base]) == base:
                return True
        except ValueError:
            continue
    return False


def handle_nfo(db: TrimDB, nfo_path: str, media_exts: list[str], settings: BridgeSettings | None = None,
               log: LogFn | None = None, cache: dict | None = None, previous_artwork: dict | None = None,
               verify_artwork: bool = False) -> tuple[str, str, str, str, dict]:
    meta = nfo_parser.parse(nfo_path)
    if not meta:
        return "解析失败", "NFO 解析失败", "", "", {}

    directory = os.path.dirname(nfo_path)
    base_name = os.path.splitext(os.path.basename(nfo_path))[0]
    # One directory snapshot serves the video match, the mixed-folder test and the artwork lookup.
    entries = sync_state.directory_entries(directory, cache)
    if entries is None:
        entries = [(name, os.path.isfile(os.path.join(directory, name)),
                    os.path.isdir(os.path.join(directory, name)))
                   for name in os.listdir(directory)]
    names = frozenset(name for name, _, _ in entries)
    candidates = _video_candidates(media_exts, entries)
    match = match_video(base_name, candidates)
    videos = [os.path.join(directory, name) for name in match.videos]
    mixed = folder_mixed(candidates)
    if match.kind == AMBIGUOUS:
        return "跳过", match.reason, "", "", {}
    item = None
    matched_video = videos[0] if len(videos) == 1 else ""
    for video in videos:
        item = db.find_item_for_video(video, allow_directory=not mixed)
        if item:
            matched_video = video
            break
    if not item and not mixed:
        item = db.find_item_any_by_dir(directory)
    if not item:
        return "跳过", "飞牛影视里还没有这个条目", matched_video, "", {}

    meta["nfo_path"] = nfo_path
    cast = {}
    for actor in meta["actors"]:
        name = actor["name"]
        identity = _actor_aliases().get(name, (name, ()))
        if identity not in cast or not cast[identity]:
            cast[identity] = actor["thumb"]

    # The small per-film writes share one commit; avatar downloads keep their own
    # commit point so a slow image fetch never holds the write lock open.
    with db.deferred():
        changed = db.update_item(item["guid"], meta)
        linked = set()
        for (name, aliases), thumb in cast.items():
            person_guid = db.ensure_person(name, thumb, aliases=aliases, item_guid=item["guid"])
            if person_guid and person_guid not in linked:
                db.link_person(item["guid"], person_guid, len(linked))
                if aliases:
                    db.prune_actor_alias_links(item["guid"], person_guid, (name, *aliases))
                linked.add(person_guid)
        tags = db.set_tags(item["guid"], meta["genres"])
    artwork = 0
    artwork_stamp: dict = {}
    artwork_errors: list[str] = []
    if settings is not None and log is not None and not mixed:
        try:
            artwork, artwork_stamp, artwork_errors = sync_artwork(
                db, item["guid"], directory, settings, log, names,
                previous=previous_artwork, verify=verify_artwork)
        except Exception as exc:  # noqa: BLE001
            artwork_errors = [str(exc)]
            _log_lines(log, "封面同步失败（%s）：%s" % (os.path.basename(directory), exc), "WARN")
    if artwork_errors:
        detail = "字段 %d，演员 %d，标签 %d，图片写入失败：%s" % (
            changed, len(linked), tags, "、".join(artwork_errors))
        if mixed:
            detail += "（多影片目录，跳过无法对应的通用封面/背景图）"
        return "失败", detail, matched_video, item["guid"], {}
    detail = "字段 %d，演员 %d，标签 %d，图片 %d" % (changed, len(linked), tags, artwork)
    if mixed:
        detail += "（多影片目录，跳过无法对应的通用封面/背景图）"
    return "完成", detail, matched_video, item["guid"], artwork_stamp


MODE_LABELS = {
    "manual": "手动增量",
    "full": "全库",
    "scheduled": "定时",
    "scrape-batch": "刮削批次",
    "resume": "恢复批次",
}


def _rotate_discovery(keys: list[str], cursor: str, limit: int) -> tuple[list[str], str]:
    """Pick at most ``limit`` new keys after the stored cursor, wrapping once.

    Returns ``(selected, next_cursor)``; an empty next cursor means this round
    covered the remaining new keys. Rotation keeps a large unregistered backlog
    from making one incremental round arbitrarily long.
    """
    ordered = sorted(keys)
    if limit <= 0 or len(ordered) <= limit:
        return ordered, ""
    start = 0
    if cursor:
        start = bisect.bisect_right(ordered, cursor)
        if start >= len(ordered):
            start = 0
    selected = ordered[start:start + limit]
    if len(selected) < limit:
        selected = selected + ordered[:limit - len(selected)]
    return selected, selected[-1]


def _discover_new(settings: BridgeSettings, extensions: list[str], known_keys: set[str],
                  pending_keys: set[str], mutate: bool) -> tuple[list[dict], int]:
    """Find NFOs on disk that are absent from entries and pending.

    Incremental used to trust recorded entries only, so an NFO written by another
    tool (or one whose state row was lost) stayed a raw fnOS Video until a manual
    full sync. ``collect_nfo_files`` is the same matcher full mode uses (exact
    stem, movie.nfo fallback, mixed-folder rules), so a discovered entry resolves
    to the same video and result as full mode. Already registered entries are
    excluded, and a bounded cursor caps how many new entries one round handles.
    """
    media_dirs = [item for item in settings.media_dirs if item]
    if not media_dirs:
        return [], 0
    fresh: dict[str, str] = {}
    for path in collect_nfo_files(media_dirs, extensions):
        entry_key = sync_state.key(path)
        if entry_key in known_keys or entry_key in pending_keys:
            continue
        fresh[entry_key] = path
    cursor = sync_state.discovery_cursor()
    if not fresh:
        if mutate and cursor:
            # A previous round left a backlog cursor; the backlog is gone now.
            sync_state.set_discovery_cursor("")
        return [], 0
    selected, next_cursor = _rotate_discovery(list(fresh), cursor, DISCOVERY_LIMIT)
    if mutate and next_cursor != cursor:
        sync_state.set_discovery_cursor(next_cursor)
    rows = [{"key": entry_key, "nfo_path": fresh[entry_key], "video_path": "",
             "reason": "discovered", "discovered": True}
            for entry_key in selected]
    return rows, max(0, len(fresh) - len(rows))


def _candidates(settings: BridgeSettings, mode: str, scope: str, paths, log: LogFn,
                mutate: bool = True, signatures: dict | None = None) -> tuple[list[dict], int, int, list[dict]]:
    """Resolve this run's NFO set.

    Incremental stats known entries and runs one bounded directory discovery for
    unregistered NFOs; full walks everything; batch stays on its explicit paths.
    """
    extensions = [item.lower() for item in settings.media_exts]
    if scope == "full":
        nfo_files = collect_nfo_files([item for item in settings.media_dirs if item], extensions)
        return ([{"key": sync_state.key(path), "nfo_path": path, "video_path": "", "reason": "full"}
                 for path in nfo_files], len(nfo_files), 0, [])

    if scope == "batch":
        if paths:
            rows = sync_state.for_paths(paths, extensions, "scrape-batch", signatures)
        else:
            rows = [{**row, "video_path": row.get("video_path", "")} for row in sync_state.pending_entries()]
        known = {row["key"]: row for row in sync_state.entries()}
        candidates = []
        unchanged = 0
        for row in rows:
            stored = known.get(row["key"])
            if stored and stored["status"] != "failed":
                current = sync_state.signature(row["nfo_path"], extensions, signatures)
                if current and current == stored["signature"]:
                    if not _artwork_changed(settings, stored, row["nfo_path"]):
                        if mutate:
                            sync_state.clear_pending(row["key"])
                        unchanged += 1
                        continue
                    # Content changed under an unchanged signature: force a real
                    # write instead of trusting the stored artwork stamp.
                    row = {**row, "reason": "artwork", "verify_artwork": True}
            candidates.append(row)
        batch_known = {row["key"]: known[row["key"]] for row in rows if row["key"] in known}
        return candidates, 0, unchanged, list(batch_known.values())

    known = sync_state.scan_entries(extensions, signatures)
    changed = [row for row in known if row["current_signature"] != row["signature"]]
    pending = sync_state.pending_entries()
    candidates: dict[str, dict] = {}
    unchanged = max(0, len(known) - len(changed))
    known_by_key = {row["key"]: row for row in known}
    for row in pending:
        stored = known_by_key.get(row["key"])
        verify_artwork = False
        if stored and stored["status"] != "failed":
            current = stored["current_signature"]
            if current and current == stored["signature"]:
                if not _artwork_changed(settings, stored, row["nfo_path"]):
                    if mutate:
                        sync_state.clear_pending(row["key"])
                    unchanged += 1
                    continue
                verify_artwork = True
        candidates[row["key"]] = {**row, "nfo_path": row["nfo_path"],
                                  "reason": row.get("reason") or "retry",
                                  "verify_artwork": verify_artwork}
    for row in changed:
        if row["key"] not in candidates:
            candidates[row["key"]] = {**row, "nfo_path": row["nfo_path"],
                                      "video_path": row.get("video_path", ""), "reason": "changed"}
    discovered, discovered_remaining = _discover_new(
        settings, extensions, set(known_by_key), {row["key"] for row in pending}, mutate)
    for row in discovered:
        candidates.setdefault(row["key"], row)
    if discovered:
        _log_lines(log, "发现 %d 条未登记的新 NFO（不在增量记录/待处理队列），本次处理 %d 条%s" % (
            len(discovered) + discovered_remaining, len(discovered),
            "，其余 %d 条留待后续轮次" % discovered_remaining if discovered_remaining else ""))
    if changed:
        _log_lines(log, "检测到 %d 条已知条目变更，%d 条待重试/待处理" % (len(changed), len(pending)))
    return list(candidates.values()), len(known), unchanged, known


def _signature_or_previous(nfo_path: str, extensions: list[str], previous: str,
                           signatures: dict | None = None) -> str:
    current = sync_state.signature(nfo_path, extensions, signatures)
    return current or previous


def _nfo_name(nfo_path: str) -> str:
    return os.path.basename(os.path.dirname(nfo_path)) or os.path.basename(nfo_path)


def _overview_probe(settings: BridgeSettings) -> TrimDB | None:
    """Open the fnOS database read-only for overview detection; never writes."""
    try:
        return TrimDB(
            settings.trim_db, settings.trim_img_dir, dry_run=True, backup=False,
            proxy=settings.proxy, overwrite=settings.overwrite, download_images=False,
            http_timeout=settings.http_timeout, max_img_bytes=settings.max_img_bytes,
            path_map=settings.path_map,
        ).open()
    except Exception:  # noqa: BLE001 - regular candidates still report the real DB error
        return None


def _overview_for_item(db: TrimDB, guid: str):
    item = db.conn.execute("SELECT overview FROM item WHERE guid=?", (guid,)).fetchone()
    return str(item["overview"] or "") if item else None


def _overview_for_row(db: TrimDB, row: dict):
    guid = str(row.get("item_guid") or "")
    if guid:
        overview = _overview_for_item(db, guid)
        if overview is not None:
            return overview
    video = str(row.get("video_path") or "")
    if video and os.path.isfile(video):
        item = db.find_item_for_video(video, allow_directory=True)
        if item:
            return _overview_for_item(db, item["guid"])
    directory = os.path.dirname(str(row.get("nfo_path") or ""))
    item = db.find_item_any_by_dir(directory) if directory else None
    return _overview_for_item(db, item["guid"]) if item else None


def _overview_missing_targets(settings: BridgeSettings, known: list[dict],
                              candidates: list[dict]) -> tuple[list[dict], list[dict]]:
    """Batch-find empty fnOS overviews, then read NFOs only for those films."""
    if not settings.plot_backfill_enabled:
        return [], []
    known_by_key = {row["key"]: row for row in known if row.get("key")}
    candidate_by_key = {
        row["key"]: {**known_by_key.get(row["key"], {}), **row}
        for row in candidates if row.get("key")
    }
    rows = {**known_by_key, **candidate_by_key}
    if not rows:
        return [], []
    db = _overview_probe(settings)
    if db is None:
        return [], []
    if not db.has_column("item", "overview"):
        db.close()
        return [], []
    guid_to_keys: dict[str, list[str]] = {}
    path_to_keys: dict[str, list[str]] = {}
    try:
        for entry_key, row in rows.items():
            guid = str(row.get("item_guid") or "")
            if guid:
                guid_to_keys.setdefault(guid, []).append(entry_key)
            video = str(row.get("video_path") or "")
            if video:
                path_to_keys.setdefault(db.to_host_path(video), []).append(entry_key)
        if not guid_to_keys and not path_to_keys:
            return [], []
        item_rows = []

        def query_ids(column: str, keys) -> None:
            values = list(keys)
            for start in range(0, len(values), 400):
                chunk = values[start:start + 400]
                item_rows.extend(db.conn.execute(
                    "SELECT guid, path FROM item WHERE "
                    "(overview IS NULL OR trim(overview)='') AND "
                    + column + " IN (" + ",".join("?" for _ in chunk) + ")",
                    tuple(chunk),
                ).fetchall())

        query_ids("guid", guid_to_keys)
        query_ids("path", path_to_keys)
    except Exception:  # noqa: BLE001 - a probe failure must not break other sync paths
        db.close()
        return [], []
    empty_item: dict[str, str] = {}
    for item in item_rows:
        for entry_key in guid_to_keys.get(str(item["guid"]), ()):
            empty_item[entry_key] = str(item["guid"])
        for entry_key in path_to_keys.get(str(item["path"]), ()):
            empty_item.setdefault(entry_key, str(item["guid"]))
    if not empty_item:
        db.close()
        return [], []
    missing: list[dict] = []
    try:
        for entry_key in sorted(empty_item):
            row = rows[entry_key]
            nfo_path = str(row.get("nfo_path") or "")
            if not nfo_path or not os.path.isfile(nfo_path):
                continue
            meta = nfo_parser.parse(nfo_path)
            plot = str((meta or {}).get("plot") or "").strip()
            if not plot:
                continue
            missing.append({**row, "plot": plot, "overview_guid": empty_item[entry_key]})
    finally:
        try:
            db.close()
        except Exception:  # noqa: BLE001
            pass
    targets = [{**row, "reason": "overview", "overview_backfill": True, "overview_only": True}
               for row in missing if row["key"] not in candidate_by_key]
    return targets, missing


def _stored_artwork(entry: dict) -> dict:
    try:
        value = json.loads(entry.get("artwork") or "{}")
    except (TypeError, ValueError):
        return {}
    return value if isinstance(value, dict) else {}


def _artwork_changed(settings: BridgeSettings, entry: dict, nfo_path: str) -> bool:
    """True when the written WebP no longer matches the artwork source.

    An explicit rescrape can rewrite a poster with the same name, size and
    mtime (copy2/rsync/timestamp-preserving tools), so the media signature stays
    equal while the pixels differ. Compare content hashes instead of trusting
    the signature; the stamp records the hash and target marker of the run that
    actually wrote the file, so an untouched image stays a no-op.
    """
    if not settings.sync_artwork:
        return False
    stored = _stored_artwork(entry)
    directory = os.path.dirname(nfo_path)
    sources = (("poster", _find_local_image(directory, ["poster", "cover"])),
               ("fanart", _find_local_fanart(directory)))
    for kind, source in sources:
        if not source:
            continue
        stamp = stored.get(kind)
        if not isinstance(stamp, dict):
            # No record of what was written (entries from before artwork stamps,
            # or artwork sync was off): the target cannot be proven current.
            return True
        marker = _file_marker(source)
        if marker is None or marker != stamp.get("src"):
            # Signature would have caught a stat change; nothing to add here.
            continue
        digest = _file_digest(source)
        if digest and digest != stamp.get("hash"):
            return True
        relative = str(stamp.get("rel") or "")
        if not relative or _artwork_target_marker(settings.trim_img_dir, relative) != stamp.get("tgt"):
            return True
        guid = str(entry.get("item_guid") or "")
        if guid:
            version = pins.version_of(guid, kind, relative)
            if version is None or version == 0:
                # Pre-version stamps point at the fixed name; migrate once so
                # a path-level thumbnail cache can never keep the old pixels.
                return True
            pin_rel = str(pins.entry(guid, kind).get("rel") or "")
            if pin_rel and pin_rel != relative:
                return True
    return False


def _same_path(left: str, right: str) -> bool:
    return os.path.normcase(str(left)) == os.path.normcase(str(right))


def _repair_candidates(settings: BridgeSettings, known: list[dict],
                       processed: set[str]) -> list[dict]:
    """Unchanged rows whose fnOS target or artwork drifted out of date.

    A signature only describes the NFO and its siblings. The DB target can be
    re-created by fnOS (new guid), the image file can be pruned, and the item
    columns can point at an older image while the signature stays identical.
    Those rows must be re-synced instead of being skipped.
    """
    rows = [row for row in known
            if row.get("key") not in processed and row.get("status") == "succeeded"]
    if not rows:
        return []
    db = _overview_probe(settings)
    if db is None:
        return []
    wanted = ["guid", "path"] + [column for column in ("posters", "backdrops")
                                 if db.has_column("item", column)]
    by_guid: dict[str, dict] = {}
    try:
        guids = {str(row.get("item_guid") or "") for row in rows if row.get("item_guid")}
        for row in rows:
            for stamp in _stored_artwork(row).values():
                if isinstance(stamp, dict):
                    guids.update(str(ref) for ref in (stamp.get("refs") or ()) if ref)
        guids = sorted(guids)
        for start in range(0, len(guids), 400):
            chunk = guids[start:start + 400]
            for item in db.conn.execute(
                    "SELECT %s FROM item WHERE guid IN (%s)"
                    % (", ".join('"%s"' % column for column in wanted),
                       ",".join("?" for _ in chunk)), tuple(chunk)):
                by_guid[str(item["guid"])] = dict(item)
    except Exception:  # noqa: BLE001 - repair probing must not break the sync
        db.close()
        return []
    repairs: list[dict] = []
    try:
        for row in rows:
            problems: list[str] = []
            guid = str(row.get("item_guid") or "")
            item = by_guid.get(guid) if guid else None
            if guid and item is None:
                problems.append("条目已变更")
            elif item is not None:
                nfo_path = str(row.get("nfo_path") or "")
                candidates = [str(row.get("video_path") or "")]
                if nfo_path:
                    candidates.append(os.path.dirname(nfo_path))
                expected = [db.to_host_path(path) for path in candidates if path]
                if expected and not any(_same_path(item.get("path"), path) for path in expected):
                    problems.append("目标路径变化")
            for kind, stamp in _stored_artwork(row).items():
                if not isinstance(stamp, dict) or kind not in ARTWORK_COLUMNS:
                    continue
                relative = str(stamp.get("rel") or "")
                if not relative or not os.path.isfile(_artwork_target(settings.trim_img_dir, relative)):
                    problems.append("%s 文件缺失" % kind)
                if guid:
                    version = pins.version_of(guid, kind, relative)
                    if version is None or version == 0:
                        problems.append("%s 路径版本待迁移" % kind)
                    else:
                        pin_rel = str(pins.entry(guid, kind).get("rel") or "")
                        if pin_rel and pin_rel != relative:
                            problems.append("%s 与强刷版本不一致" % kind)
                references = stamp.get("refs") or ([guid] if guid else [])
                for reference in references:
                    target = by_guid.get(str(reference))
                    if target is None:
                        problems.append("%s 引用目标缺失" % kind)
                        break
                    if not _artwork_reference(db, str(reference), kind, relative):
                        problems.append("%s 引用不符" % kind)
                        break
            if problems:
                repairs.append({**row, "reason": "repair", "repair": "、".join(problems)})
    finally:
        try:
            db.close()
        except Exception:  # noqa: BLE001
            pass
    return repairs


def _run_thumb_audit(settings: BridgeSettings, summary: dict, log: LogFn,
                     scope: str, dry_run: bool) -> dict:
    """Run the display-thumbnail audit as part of every sync path.

    A metadata sync can legitimately have zero candidates while a historical
    400px display image is stale, so this phase runs even on the no-change
    early return. Full scope audits all known films; incremental/automatic runs
    walk a bounded persistent rotation so no film is skipped forever.
    """
    try:
        from . import audit as thumb_audit

        result = thumb_audit.run(settings, log, scope=scope, dry_run=dry_run)
    except Exception as exc:  # noqa: BLE001 - audit failure must not hide metadata sync result
        result = {
            "scope": scope, "dry_run": bool(dry_run), "checked": 0, "fresh": 0,
            "detected": 0, "planned": 0, "refreshed": 0, "failed": 0,
            "unverified": 0, "concurrent_skip": 0, "protected": 0, "items": [], "reasons": {},
            "cache": {"mounted": False, "unreadable": False, "config_hint": "",
                      "note": "展示图巡检异常"},
            "duration": 0.0, "error": str(exc),
        }
        _log_lines(log, "飞牛 400px 展示图巡检失败：%s" % exc, "WARN")
    summary["thumb_audit"] = result
    summary["thumb_detected"] = int(result.get("detected") or 0)
    summary["thumb_refreshed"] = int(result.get("refreshed") or 0)
    summary["thumb_failed"] = int(result.get("failed") or 0)
    summary["thumb_unverified"] = int(result.get("unverified") or 0)
    summary["thumb_concurrent_skip"] = int(result.get("concurrent_skip") or 0)
    if result.get("checked") and (
            result.get("detected") or result.get("failed") or result.get("unverified")):
        _log_lines(log, "飞牛 400px 展示图巡检（%s）：检查 %d，检测 %d，刷新 %d，失败 %d，未能验证 %d，并发跳过 %d" % (
            "全库" if scope == "full" else "轮巡",
            int(result.get("checked") or 0), int(result.get("detected") or 0),
            int(result.get("refreshed") or 0), int(result.get("failed") or 0),
            int(result.get("unverified") or 0), int(result.get("concurrent_skip") or 0)))
    return result


def run_once(settings: BridgeSettings, log: LogFn, dry_run: bool = False, *,
             mode: str = "full", scope: str | None = None, paths=None, resumed: bool = False) -> dict:
    """执行一次同步；mode=manual/scheduled/scrape-batch/full，返回结构化结果。"""
    started = time.time()
    mode = "manual" if mode == "incremental" else (mode or "full")
    if scope is None:
        scope = {"full": "full", "scrape-batch": "batch"}.get(
            mode, "full" if mode == "scheduled" and settings.schedule_mode == "full" else "incremental")
    state_stats = sync_state.stats()
    summary = {
        "dry_run": bool(dry_run),
        "mode": mode,
        "mode_label": MODE_LABELS.get(mode, mode),
        "scope": scope,
        "resumed": bool(resumed),
        "baseline_created": False,
        "auto_full": False,
        "checked": 0,
        "unchanged": 0,
        "pending_before": state_stats["pending"],
        "pending_after": state_stats["pending"],
        "subtitles": 0,
        "batch_id": "",
        "started_at": time.time(),
        "finished_at": None,
        "duration": 0.0,
        "found": 0,
        "updated": 0,
        "skipped": 0,
        "failed": 0,
        "discovered": 0,
        "plot_backfill_total": 0,
        "plot_backfill_planned": 0,
        "plot_backfilled": 0,
        "plot_backfill_failed": 0,
        "plot_backfill_skipped": 0,
        "plot_backfill_samples": [],
        "results": [],
        "error": "",
        "thumb_audit": {},
        "thumb_detected": 0,
        "thumb_refreshed": 0,
        "thumb_failed": 0,
        "thumb_unverified": 0,
        "thumb_concurrent_skip": 0,
    }
    if scope != "full" and not state_stats["baseline_at"]:
        scope = "full"
        summary["scope"] = scope
        summary["auto_full"] = True
        _log_lines(log, "尚无增量基线，本次自动执行一次全库同步并建立基线", "WARN")

    media_dirs = [item for item in settings.media_dirs if item]
    unreachable = _unreachable_roots(media_dirs)
    if media_dirs and len(unreachable) == len(media_dirs):
        # A disconnected mount is not an empty library: keep entries/pending so a
        # reconnect resumes the same baseline instead of rebuilding it from zero.
        summary["error"] = "媒体目录不可达：%s" % "、".join(unreachable)
        summary["failed"] = int(state_stats["known"])
        _log_lines(log, summary["error"] + "；已保留增量记录，恢复挂载后重试", "ERROR")
        _run_thumb_audit(settings, summary, log, scope, dry_run)
        summary["pending_after"] = sync_state.pending_count()
        summary["finished_at"] = time.time()
        summary["duration"] = round(time.time() - started, 2)
        return summary
    _log_lines(log, "开始%s同步（范围：%s）媒体目录 %s" % (
        MODE_LABELS.get(mode, mode),
        {"full": "全库", "batch": "本批刮削路径", "incremental": "增量"}.get(scope, scope),
        ", ".join(media_dirs) or "(未配置)"),
    )
    if settings.path_map:
        for container, host in settings.path_map.items():
            _log_lines(log, "路径映射：%s → %s" % (container, host))

    extensions = [item.lower() for item in settings.media_exts]
    signatures: dict = {}
    candidates, checked, unchanged, known = _candidates(settings, mode, scope, paths, log,
                                                        mutate=not dry_run, signatures=signatures)
    summary["checked"] = checked
    summary["unchanged"] = unchanged
    if unreachable:
        _log_lines(log, "部分媒体目录不可达：%s；其条目保留，恢复挂载后再同步" % "、".join(unreachable), "WARN")

    missing = [row for row in candidates if not os.path.isfile(row["nfo_path"])]
    for row in missing:
        candidates.remove(row)
        name = os.path.basename(os.path.dirname(row["nfo_path"])) or os.path.basename(row["nfo_path"])
        if _inside_root(row["nfo_path"], unreachable):
            # Only one of several roots is gone: retain its rows, but keep processing
            # the entries that still live on a reachable mount.
            summary["failed"] += 1
            _log_lines(log, "[失败] %s：媒体目录不可达，保留增量记录等待恢复" % name, "ERROR")
            summary["results"].append({"name": name, "status": "失败",
                                       "detail": "媒体目录不可达，保留增量记录等待恢复"})
            continue
        sync_state.forget(row["key"])
        summary["failed"] += 1
        _log_lines(log, "[失败] %s：NFO 已不存在，已移出增量队列" % name, "ERROR")
        summary["results"].append({"name": name, "status": "失败", "detail": "NFO 已不存在，已移出增量队列"})

    stored_entries = {row["key"]: row for row in sync_state.entries()}
    summary["discovered"] = sum(1 for row in candidates if row.get("discovered"))
    repairs = _repair_candidates(settings, known, {row["key"] for row in candidates})
    if repairs:
        _log_lines(log, "检测到 %d 条飞牛目标/图片漂移，加入本次修复" % len(repairs))
        candidates.extend(repairs)

    # A discovered entry gets the full handle_nfo path (including plot), so it
    # never needs the overview-only backfill pass (that would parse it twice).
    overview_targets, overview_missing = _overview_missing_targets(
        settings, known, [row for row in candidates if not row.get("discovered")]
    ) if scope == "incremental" else ([], [])
    missing_by_key = {row["key"]: row for row in overview_missing}
    changed_keys = {row["key"] for row in known
                    if row.get("current_signature") != row.get("signature")}
    for candidate in candidates:
        row = missing_by_key.get(candidate.get("key"))
        if not row:
            continue
        candidate["overview_backfill"] = True
        candidate["plot"] = row.get("plot")
        candidate["overview_guid"] = row.get("overview_guid")
        if candidate.get("reason") == "overview" and candidate["key"] not in changed_keys:
            candidate["overview_only"] = True
    candidates.extend(overview_targets)
    summary["plot_backfill_total"] = len(overview_missing)
    summary["plot_backfill_planned"] = len(overview_missing)
    summary["plot_backfill_samples"] = [_nfo_name(row["nfo_path"]) for row in overview_missing[:5]]
    if overview_missing:
        _log_lines(log, "检测到 %d 条 NFO 有简介但飞牛影视 overview 为空，本批只补同步这些条目%s" % (
            len(overview_missing),
            "（样本：%s）" % "、".join(summary["plot_backfill_samples"]) if summary["plot_backfill_samples"] else ""))

    summary["found"] = len(candidates)
    if not candidates:
        _log_lines(log, "没有需要同步的变更" if scope != "full" else "没有找到 NFO 文件")
        if scope == "full" and not dry_run:
            sync_state.record_baseline(0)
            summary["baseline_created"] = True
        _run_thumb_audit(settings, summary, log, scope, dry_run)
        summary["pending_after"] = sync_state.pending_count()
        summary["finished_at"] = time.time()
        summary["duration"] = round(time.time() - started, 2)
        return summary

    batch_id = "" if dry_run else sync_state.begin_batch(
        mode, scope, len(candidates), resumed=resumed)
    summary["batch_id"] = batch_id
    _log_lines(log, "本次处理 %d 条%s" % (summary["found"], "（试运行）" if dry_run else ""))

    try:
        db = TrimDB(
            settings.trim_db,
            settings.trim_img_dir,
            dry_run=dry_run,
            backup=settings.backup_db,
            proxy=settings.proxy,
            overwrite=settings.overwrite,
            download_images=settings.download_actor_images,
            http_timeout=settings.http_timeout,
            max_img_bytes=settings.max_img_bytes,
            path_map=settings.path_map,
        ).open()
        _log_lines(log, "已连接飞牛影视数据库：%s" % settings.trim_db)
    except Exception as exc:  # noqa: BLE001
        _log_lines(log, "打开数据库失败：%s" % exc, "ERROR")
        summary["error"] = "打开数据库失败：%s" % exc
        summary["failed"] += summary["found"]
        _run_thumb_audit(settings, summary, log, scope, dry_run)
        summary["finished_at"] = time.time()
        summary["duration"] = round(time.time() - started, 2)
        if batch_id:
            sync_state.finish_batch(batch_id, summary)
        return summary

    handled_videos: dict[str, str] = {}
    pending_success: list[tuple] = []

    def flush_success() -> None:
        if pending_success:
            sync_state.mark_success_many(pending_success, mode)
            pending_success.clear()

    try:
        for candidate in candidates:
            nfo_path = candidate["nfo_path"]
            entry_key = candidate["key"]
            previous_signature = candidate.get("signature", "")
            name = os.path.basename(os.path.dirname(nfo_path)) or os.path.basename(nfo_path)
            overview_backfill = bool(candidate.get("overview_backfill"))
            discovered = bool(candidate.get("discovered"))
            stored = stored_entries.get(entry_key, {})
            previous_artwork = _stored_artwork(stored)
            if candidate.get("overview_only"):
                plot = str(candidate.get("plot") or "").strip()
                guid = str(candidate.get("overview_guid") or "")
                if not plot or not guid:
                    summary["skipped"] += 1
                    summary["plot_backfill_skipped"] += 1
                    detail = "缺少可补同步的简介或飞牛条目"
                    _log_lines(log, "[跳过] %s：%s" % (name, detail), "WARN")
                    summary["results"].append({"name": name, "status": "跳过", "detail": detail})
                    continue
                if dry_run:
                    summary["updated"] += 1
                    detail = "试运行：将只补同步飞牛影视 overview（NFO 未变）"
                    _log_lines(log, "[试运行] %s → %s" % (name, detail))
                    summary["results"].append({"name": name, "status": "完成", "detail": detail})
                    continue
                try:
                    written = db.update_overview_if_empty(guid, plot)
                except Exception as exc:  # noqa: BLE001
                    summary["failed"] += 1
                    summary["plot_backfill_failed"] += 1
                    sync_state.mark_failure(entry_key, nfo_path, str(exc), reason="overview")
                    _log_lines(log, "[失败] %s：补同步飞牛简介失败：%s" % (name, exc), "ERROR")
                    summary["results"].append({"name": name, "status": "失败",
                                               "detail": "补同步飞牛简介失败：%s" % exc})
                    continue
                current_signature = _signature_or_previous(nfo_path, extensions, previous_signature, signatures)
                video = str(candidate.get("video_path") or "")
                sync_state.mark_success(entry_key, nfo_path, video, guid, current_signature, mode,
                                        str(stored.get("artwork") or ""))
                if written:
                    summary["updated"] += 1
                    summary["plot_backfilled"] += 1
                    detail = "已只补同步飞牛影视 overview（NFO 未变）"
                    _log_lines(log, "[完成] %s → %s" % (name, detail))
                    summary["results"].append({"name": name, "status": "完成", "detail": detail})
                else:
                    summary["skipped"] += 1
                    summary["plot_backfill_skipped"] += 1
                    detail = "飞牛简介已存在，未覆盖"
                    _log_lines(log, "[跳过] %s → %s" % (name, detail))
                    summary["results"].append({"name": name, "status": "跳过", "detail": detail})
                continue
            try:
                status, detail, video, item_guid, artwork_stamp = handle_nfo(
                    db, nfo_path, extensions, settings, log, signatures,
                    previous_artwork=previous_artwork,
                    verify_artwork=scope == "full" or bool(candidate.get("verify_artwork")))
            except Exception as exc:  # noqa: BLE001
                summary["failed"] += 1
                if overview_backfill:
                    summary["plot_backfill_failed"] += 1
                summary["results"].append({"name": name, "status": "失败", "detail": str(exc)})
                _log_lines(log, "[失败] %s：%s" % (name, exc), "ERROR")
                if not dry_run:
                    sync_state.mark_failure(entry_key, nfo_path, str(exc))
                continue
            current_signature = _signature_or_previous(nfo_path, extensions, previous_signature, signatures)
            if status == "完成":
                summary["updated"] += 1
                if overview_backfill and not dry_run:
                    summary["plot_backfilled"] += 1
                if video:
                    handled_videos[video] = video
                if discovered:
                    detail = str(detail) + "；新发现的未登记 NFO"
                if overview_backfill:
                    detail = str(detail) + "；已补同步飞牛影视缺失简介"
                _log_lines(log, "[完成] %s → 已更新（%s）" % (name, detail))
                if not dry_run:
                    artwork = json.dumps(artwork_stamp, ensure_ascii=False, sort_keys=True,
                                         separators=(",", ":")) if artwork_stamp else str(
                        stored.get("artwork") or "")
                    pending_success.append((entry_key, nfo_path, video, item_guid, current_signature,
                                            artwork))
                    if len(pending_success) >= 50:
                        flush_success()
            elif status == "跳过":
                summary["skipped"] += 1
                if overview_backfill:
                    summary["plot_backfill_skipped"] += 1
                if discovered:
                    detail = str(detail) + "；新发现的未登记 NFO"
                _log_lines(log, "[跳过] %s → %s" % (name, detail))
                if not dry_run:
                    sync_state.mark_skipped(entry_key, nfo_path, video, current_signature, mode)
            else:
                summary["failed"] += 1
                if overview_backfill:
                    summary["plot_backfill_failed"] += 1
                if discovered:
                    detail = str(detail) + "；新发现的未登记 NFO"
                _log_lines(log, "[失败] %s：%s" % (name, detail), "ERROR")
                if not dry_run:
                    sync_state.mark_failure(entry_key, nfo_path, detail)
            summary["results"].append({"name": name, "status": status, "detail": detail})
    finally:
        if not dry_run and pending_success:
            try:
                flush_success()
            except Exception as exc:  # noqa: BLE001 - reported below by the batch summary
                _log_lines(log, "同步进度写入失败：%s" % exc, "WARN")
        try:
            db.close()
        except Exception:  # noqa: BLE001
            pass

    _run_thumb_audit(settings, summary, log, scope, dry_run)

    if not dry_run and settings.sync_subtitles and handled_videos:
        from ..subtitles import refresh_fnos_subtitles

        try:
            message = refresh_fnos_subtitles(list(handled_videos))
        except Exception as exc:  # noqa: BLE001 - metadata sync already succeeded
            message = "飞牛字幕刷新失败：%s" % exc
        try:
            summary["subtitles"] = int(message.split("登记 ", 1)[1].split(" 条", 1)[0]) if "登记 " in message else 0
        except (IndexError, ValueError):
            summary["subtitles"] = 0
        _log_lines(log, message, "WARN" if message.startswith("飞牛字幕刷新失败") else "INFO")

    if scope == "full" and not dry_run:
        sync_state.record_baseline(len(candidates))
        summary["baseline_created"] = True

    summary["pending_after"] = sync_state.pending_count()
    if batch_id:
        sync_state.finish_batch(batch_id, summary)
    summary["finished_at"] = time.time()
    summary["duration"] = round(time.time() - started, 2)
    _log_lines(
        log,
        "同步结束（%s/%s）：成功 %d（补简介 %d），跳过 %d，失败 %d，用时 %.2f 秒"
        % (summary["mode_label"], "全库" if scope == "full" else ("本批" if scope == "batch" else "增量"),
           summary["updated"], summary["plot_backfilled"], summary["skipped"],
           summary["failed"], summary["duration"]),
    )
    return summary
