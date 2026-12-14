"""飞牛 400px 展示图巡检与定向刷新。

同步写入链只能证明源图和目标 WebP 一致；飞牛按路径/条目缓存的 400px
展示图可能仍是历史旧图，而且它不改变媒体目录签名或写入戳。本模块在同步时
按有界轮巡（全库同步覆盖全部条目）解码源图、目标 WebP 和展示图，用尺寸、
裁剪与压缩容差比较内容，只对确证为旧图的影片复用现有版本路径/影片锁/事务/
回滚/缓存清理执行一次定向刷新。

不可读、未挂载缓存或差异不足以确证时明确返回“无法检测”及原因，不写库、
不删除缓存、不刷新。内部轮巡游标与失败重试计数保存在独立状态文件，不写
生产影视库。
"""
from __future__ import annotations

import hashlib
import json
import os
import re
import tempfile
import threading
import time
from pathlib import Path

from PIL import Image, ImageChops, ImageStat

from .. import storage
from . import pins, refresh
from . import state as sync_state

AUDIT_FILE = "fnos_thumb_audit.json"
AUDIT_BATCH_LIMIT = 8
MAX_REFRESH_ATTEMPTS = 3
FRESH_MAE = 8.0
STALE_MAE = 22.0
COMPARE_SIDE = 96
CACHE_MAX_DEPTH = 3
DISPLAY_EXTS = {".webp", ".jpg", ".jpeg", ".png", ".bmp"}
_DISPLAY_NAME = re.compile(
    r"^(?P<stem>.+?\.(?:webp|jpe?g|png|bmp))(?:\.(?P<width>\d+)(?:\..*)?)?$", re.IGNORECASE)
_NON_POSTER_PREFIXES = ("fanart-", "act-")
CACHE_CONFIG_HINT = (
    "配置提示：请只读挂载飞牛缩略图缓存目录（/vol2/trim.media/cache/img -> /trim/cache:ro），"
    "或设置环境变量 JAVSP_FNOS_TRIM_CACHE_DIR 指向该缓存目录后重新巡检。"
)
CONCURRENT_SKIP_ROW_REASON = "无法检测：并发跳过（等待影片锁期间封面引用已被其他任务更新）"
CONCURRENT_SKIP_FILE_REASON = "无法检测：并发跳过（展示图缓存已在扫描后被其他任务清理）"

_state_lock = threading.RLock()


def state_path() -> Path:
    return Path(storage.DATA_DIR) / AUDIT_FILE


# ---------- 状态与锁 ----------


def _empty_state() -> dict:
    return {"version": 1, "cursor": "", "failures": {}}


def _normalize_state(payload) -> dict:
    state = _empty_state()
    if isinstance(payload, dict):
        state["cursor"] = str(payload.get("cursor") or "")
        failures = payload.get("failures")
        if isinstance(failures, dict):
            state["failures"] = {
                str(guid): dict(value)
                for guid, value in failures.items()
                if isinstance(value, dict)
            }
    return state


def _load_state() -> dict:
    try:
        payload = json.loads(state_path().read_text(encoding="utf-8") or "{}")
    except (OSError, ValueError):
        return _empty_state()
    return _normalize_state(payload)


def _save_state(state: dict) -> None:
    path = state_path()
    path.parent.mkdir(parents=True, exist_ok=True)
    handle, temporary = tempfile.mkstemp(dir=path.parent, prefix=".fnos-thumb-audit-", suffix=".tmp")
    try:
        with os.fdopen(handle, "w", encoding="utf-8") as stream:
            json.dump(state, stream, ensure_ascii=False, indent=2, sort_keys=True)
        try:
            os.chmod(temporary, 0o600)
        except OSError:
            pass
        os.replace(temporary, path)
    except OSError:
        try:
            os.unlink(temporary)
        except OSError:
            pass
        raise


def _merge_state(cursor: str | None, failure_updates: dict[str, dict | None]) -> None:
    """Merge this run's cursor and failure updates with concurrent writers."""
    with _state_lock:
        current = _load_state()
        merged = json.loads(json.dumps(current))
        if cursor is not None:
            merged["cursor"] = cursor
        failures = merged.setdefault("failures", {})
        for guid, value in failure_updates.items():
            if value is None:
                failures.pop(guid, None)
            else:
                failures[guid] = value
        if merged != current:
            _save_state(merged)


# ---------- 缓存边界与发现 ----------


def cache_boundary() -> dict:
    dirs = refresh._cache_dirs()
    checked = []
    probe_errors: list[dict] = []
    for path in dirs:
        item = {"path": path, "exists": os.path.isdir(path)}
        if item["exists"]:
            try:
                with os.scandir(path):
                    pass
                item["readable"] = True
            except PermissionError as exc:
                item["readable"] = False
                item["error"] = "权限不足：%s" % (str(exc) or exc.__class__.__name__)
                probe_errors.append({"path": path, "error": item["error"]})
            except OSError as exc:
                item["readable"] = False
                item["error"] = str(exc) or exc.__class__.__name__
                probe_errors.append({"path": path, "error": item["error"]})
        checked.append(item)
    mounted = [item["path"] for item in checked if item["exists"]]
    unreadable = any(item["exists"] and item.get("readable") is False for item in checked)
    if not mounted:
        note = (
            "未挂载飞牛缩略图缓存目录（%s），无法检测 400px 展示图，未读取或删除任何缓存。%s"
            % ("或".join(item["path"] for item in checked) or "无候选路径", CACHE_CONFIG_HINT)
        )
    elif unreadable:
        note = (
            "飞牛缩略图缓存目录不可读：%s；无法检测 400px 展示图。%s"
            % ("；".join(item["error"] for item in probe_errors[:3]), CACHE_CONFIG_HINT)
        )
    else:
        note = "已挂载飞牛展示图缓存目录，可按需解码比对 400px 展示图。"
    return {
        "mounted": bool(mounted),
        "checked": checked,
        "files": 0,
        "errors": probe_errors[:10],
        "unreadable": unreadable,
        "config_hint": "" if (mounted and not unreadable) else CACHE_CONFIG_HINT,
        "note": note,
    }


def _scan_cache(boundary: dict) -> tuple[list[dict], dict, list[dict]]:
    mounted = [item["path"] for item in boundary["checked"] if item["exists"]]
    files: list[dict] = []
    errors: list[dict] = []
    for root in mounted:
        stack = [(root, 0)]
        while stack:
            current, depth = stack.pop()
            try:
                with os.scandir(current) as iterator:
                    entries = list(iterator)
            except PermissionError as exc:
                errors.append({"path": current, "error": "权限不足：%s" % exc})
                continue
            except OSError as exc:
                errors.append({"path": current, "error": str(exc)})
                continue
            for entry in entries:
                try:
                    if entry.is_symlink():
                        continue
                    if entry.is_dir(follow_symlinks=False):
                        if depth < CACHE_MAX_DEPTH:
                            stack.append((entry.path, depth + 1))
                        continue
                    if not entry.is_file(follow_symlinks=False):
                        continue
                    match = _DISPLAY_NAME.match(entry.name)
                    if not match:
                        continue
                    width_text = match.group("width")
                    width = int(width_text) if width_text else None
                    if width is not None and width != 400:
                        continue
                    files.append({
                        "path": entry.path,
                        "name": entry.name.casefold(),
                        "stem": match.group("stem").casefold(),
                        "width": width,
                        "relative": os.path.relpath(entry.path, root).replace(os.sep, "/"),
                    })
                except OSError:
                    continue
    files.sort(key=lambda item: item["path"])
    boundary = dict(boundary)
    boundary["files"] = len(files)
    boundary["errors"] = errors[:10]
    boundary["unreadable"] = bool(errors)
    if errors:
        boundary["config_hint"] = CACHE_CONFIG_HINT
        boundary["note"] = "部分缓存目录不可读：%s；%s" % (
            "；".join(item["error"] for item in errors[:3]), CACHE_CONFIG_HINT)
    return files, boundary, errors


def _needles(guid: str, relative: str) -> set[str]:
    guid = str(guid or "")
    values = {guid.casefold(), guid.replace("-", "").casefold()}
    stem = os.path.splitext(os.path.basename(str(relative or "")))[0].casefold()
    if stem:
        values.add(stem)
    if guid:
        values.add(("poster-%s" % guid).casefold())
    return {value for value in values if len(value) >= 4}


def _display_candidates(files: list[dict], guid: str, relative: str) -> list[dict]:
    needles = _needles(guid, relative)
    current = os.path.basename(str(relative or "")).casefold()
    selected: list[dict] = []
    for item in files:
        if item.get("width") is not None:
            # Real fnOS cache names mirror the target basename: <basename>.<width>.<...>.
            # Only the current version's exact basename is authoritative; legacy
            # fixed names and other versions are historical leftovers.
            if current and item.get("stem") == current:
                selected.append(item)
            continue
        name = item["name"]
        if name.startswith(_NON_POSTER_PREFIXES):
            continue
        if needles and any(needle in name for needle in needles):
            selected.append(item)
    return selected


def _legacy_display_candidates(files: list[dict], guid: str, relative: str) -> list[dict]:
    current = os.path.basename(str(relative or "")).casefold()
    needles = _needles(guid, relative)
    legacy: list[dict] = []
    for item in files:
        if item.get("width") is None:
            continue
        stem = item.get("stem") or ""
        if not current or stem == current:
            continue
        if stem.startswith("poster-") and needles and any(needle in stem for needle in needles):
            legacy.append(item)
    return legacy


# ---------- 解码与内容比对 ----------


def _decode_image(path: str) -> Image.Image:
    with Image.open(path) as image:
        image.load()
        return image.convert("RGB")


def _load_image(path: str, label: str) -> tuple[Image.Image | None, str]:
    try:
        image = _decode_image(path)
    except PermissionError as exc:
        return None, "无法检测：%s不可读（权限不足）：%s" % (label, exc)
    except Exception as exc:  # noqa: BLE001 - unreadable/corrupt file is a detection boundary
        return None, "无法检测：%s无法解码：%s" % (label, exc)
    if not image.size or image.size[0] <= 0 or image.size[1] <= 0:
        return None, "无法检测：%s尺寸无效" % label
    return image, ""


def _small_size(size: tuple[int, int]) -> tuple[int, int]:
    width, height = max(1, int(size[0])), max(1, int(size[1]))
    scale = min(1.0, float(COMPARE_SIDE) / max(width, height))
    return max(1, int(round(width * scale))), max(1, int(round(height * scale)))


def _crop_boxes(source_size: tuple[int, int], target_ratio: float) -> list[tuple[str, tuple[int, int, int, int]]]:
    width, height = source_size
    if width <= 0 or height <= 0 or target_ratio <= 0:
        return []
    boxes: list[tuple[str, tuple[int, int, int, int]]] = [("fit", (0, 0, width, height))]
    if width / height > target_ratio:
        new_width = max(1, min(width, int(round(height * target_ratio))))
        offsets = [("center", (width - new_width) // 2), ("left", 0), ("right", width - new_width)]
        for name, left in offsets:
            boxes.append((name, (left, 0, left + new_width, height)))
    elif width / height < target_ratio:
        new_height = max(1, min(height, int(round(width / target_ratio))))
        offsets = [("center", (height - new_height) // 2), ("top", 0), ("bottom", height - new_height)]
        for name, top in offsets:
            boxes.append((name, (0, top, width, top + new_height)))
    unique = []
    seen = set()
    for name, box in boxes:
        if box not in seen:
            seen.add(box)
            unique.append((name, box))
    return unique


def _mae(left: Image.Image, right: Image.Image) -> float:
    difference = ImageChops.difference(left, right)
    return sum(ImageStat.Stat(difference).mean) / 3.0


def _best_mae(source: Image.Image, reference: Image.Image) -> tuple[float, str]:
    """Compare two decoded images after matching reference dimensions and crop."""
    size = _small_size(reference.size)
    target = reference.resize(size, Image.Resampling.LANCZOS)
    ratio = reference.size[0] / max(1, reference.size[1])
    best = (float("inf"), "")
    for name, box in _crop_boxes(source.size, ratio):
        try:
            candidate = source.crop(box).resize(size, Image.Resampling.LANCZOS)
        except Exception:  # noqa: BLE001 - invalid crop falls back to other candidates
            continue
        score = _mae(target, candidate)
        if score < best[0]:
            best = (score, name)
    return best


def _compare_images(source: Image.Image, target: Image.Image, display: Image.Image,
                    source_target: tuple[float, str] | None = None) -> tuple[str, str, dict]:
    width, height = display.size
    if min(width, height) < 8 or max(width, height) > 8192:
        return "unverified", "无法检测：展示图尺寸异常（%dx%d）" % (width, height), {}
    source_target_mae, source_target_crop = source_target or _best_mae(source, target)
    display_source_mae, display_source_crop = _best_mae(source, display)
    display_target_mae, _display_target_crop = _best_mae(target, display)
    metrics = {
        "source_size": list(source.size),
        "target_size": list(target.size),
        "display_size": [width, height],
        "source_target_mae": round(source_target_mae, 3),
        "display_source_mae": round(display_source_mae, 3),
        "display_target_mae": round(display_target_mae, 3),
        "crop": display_source_crop,
        "target_crop": source_target_crop,
    }
    if source_target_mae >= STALE_MAE:
        return "stale", "目标 WebP 与源图内容不一致（差异 %.1f）" % source_target_mae, metrics
    if source_target_mae > FRESH_MAE:
        if display_source_mae >= STALE_MAE:
            return "stale", "目标 WebP 不确定且展示图与源图明显不一致（差异 %.1f）" % display_source_mae, metrics
        return "unverified", "无法检测：目标 WebP 与源图差异不足以确证（%.1f）" % source_target_mae, metrics
    if display_source_mae <= FRESH_MAE:
        return "fresh", "", metrics
    if display_source_mae >= STALE_MAE:
        return "stale", "展示图与当前源图/目标不一致（差异 %.1f）" % display_source_mae, metrics
    return "unverified", "无法检测：展示图与源图差异不足以确证旧图（%.1f）" % display_source_mae, metrics


# ---------- 条目与轮巡 ----------


def _films(entries: list[dict]) -> list[dict]:
    films: dict[str, dict] = {}
    for entry in sorted(entries, key=lambda row: (str(row.get("item_guid") or ""),
                                                  str(row.get("nfo_path") or ""))):
        guid = str(entry.get("item_guid") or "").strip()
        if not guid or not entry.get("nfo_path"):
            continue
        if entry.get("status") not in (None, "", "succeeded"):
            continue
        films.setdefault(guid, {"guid": guid, "entry": entry})
    return [films[guid] for guid in sorted(films)]


def _select(films: list[dict], scope: str, limit: int | None, state: dict) -> tuple[list[dict], str, bool, bool]:
    if scope == "full":
        return list(films), "", bool(state.get("cursor")), False
    batch = int(limit if limit is not None else AUDIT_BATCH_LIMIT)
    if len(films) <= max(1, batch):
        return list(films), "", bool(state.get("cursor")), False
    cursor = str(state.get("cursor") or "")
    start = 0
    if cursor:
        for index, film in enumerate(films):
            if film["guid"] > cursor:
                start = index
                break
    selected = [films[(start + offset) % len(films)] for offset in range(batch)]
    new_cursor = selected[-1]["guid"]
    return selected, new_cursor, new_cursor != cursor, True


def _fingerprint(source: str, target_relative: str, target_path: str,
                 candidates: list[dict]) -> str:
    def marker(path: str):
        try:
            stat = os.stat(path)
            return [int(stat.st_size), int(stat.st_mtime_ns)]
        except OSError:
            return None
    payload = {
        "source": [source, marker(source)],
        "target": [target_relative, marker(target_path)],
        "display": [[item["relative"], marker(item["path"])] for item in candidates],
    }
    return hashlib.sha256(json.dumps(payload, ensure_ascii=False, sort_keys=True).encode()).hexdigest()


# ---------- 单影片巡检 ----------


def _record_reason(result: dict, reason: str) -> None:
    key = reason.split("（", 1)[0].strip() or "未知"
    reasons = result.setdefault("reasons", {})
    reasons[key] = int(reasons.get(key, 0)) + 1


def _append_item(result: dict, item: dict) -> None:
    if len(result["items"]) < 100:
        result["items"].append(item)


def _load_row(db, guid: str):
    try:
        return db.conn.execute("SELECT * FROM item WHERE guid = ?", (guid,)).fetchone()
    except Exception:  # noqa: BLE001 - database boundary reported by caller
        return None


def _row_posters(row) -> str:
    if row is None:
        return ""
    keys = set(row.keys())
    return str(row["posters"] or "") if "posters" in keys else ""


def _unverified_result(result: dict, item: dict, reason: str, *,
                       concurrent_skip: bool = False) -> None:
    result["unverified"] += 1
    if concurrent_skip:
        result["concurrent_skip"] += 1
    item.update(status="unverified", reason=reason, concurrent_skip=bool(concurrent_skip),
                display_status="unverified", display_verified=False, display_reason=reason)
    _record_reason(result, reason)
    _append_item(result, item)


def _audit_locked(film: dict, settings, db, files: list[dict], result: dict,
                  state: dict, dry_run: bool, log, scan_errors: list[dict] | None = None,
                  pre_posters: str | None = None) -> dict | None:
    """One film under its version lock; returns a failure update (None clears it)."""
    from .runner import _find_local_image

    guid = film["guid"]
    entry = film["entry"]
    folder = Path(str(entry.get("nfo_path") or "")).parent
    item = {
        "key": str(entry.get("key") or ""),
        "guid": guid,
        "name": os.path.basename(str(folder)) or guid,
        "status": "",
        "reason": "",
        "source": "",
        "target": "",
        "manual": False,
        "display": [],
        "legacy_display": [],
        "concurrent_skip": False,
        "address_changed": False,
        "display_verified": False,
        "display_status": "",
        "display_reason": "",
    }
    row = _load_row(db, guid)
    if row is None:
        _unverified_result(result, item, "无法检测：飞牛条目不存在")
        return None
    keys = set(row.keys())
    posters = str(row["posters"] or "") if "posters" in keys else ""
    item["target"] = posters
    if pre_posters is not None and posters != pre_posters:
        _unverified_result(result, item, CONCURRENT_SKIP_ROW_REASON, concurrent_skip=True)
        return None
    if not posters:
        _unverified_result(result, item, "无法检测：飞牛条目没有封面引用")
        return None
    if pins.version_of(guid, "poster", posters) is None:
        result["protected"] += 1
        item.update(status="protected", reason="外部/手动海报，已跳过")
        _append_item(result, item)
        return None

    source = _find_local_image(str(folder), ["poster", "cover"])
    item["source"] = os.path.basename(source) if source else ""
    item["manual"] = refresh._manual_marker(folder)
    if not source or not os.path.isfile(source):
        _unverified_result(result, item, "无法检测：源图缺失")
        return None
    target_path = os.path.join(settings.trim_img_dir, posters.lstrip("/\\"))
    if not os.path.isfile(target_path):
        _unverified_result(result, item, "无法检测：目标 WebP 缺失")
        return None

    source_image, source_error = _load_image(source, "源图")
    if source_error:
        _unverified_result(result, item, source_error)
        return None
    target_image, target_error = _load_image(target_path, "目标 WebP")
    if target_error:
        _unverified_result(result, item, target_error)
        return None

    candidates = _display_candidates(files, guid, posters)
    legacy = _legacy_display_candidates(files, guid, posters)
    item["legacy_display"] = [entry["relative"] for entry in legacy]
    if not candidates:
        if scan_errors:
            reason = "无法检测：缓存目录不可读（%s）" % "；".join(
                str(error.get("error") or "") for error in scan_errors[:3])
            _unverified_result(result, item, reason)
            return None
        reason = "无法检测：当前 rel 的 400px 展示图缓存不存在（待生成/未验证）"
        if legacy:
            reason += "；仅发现 %d 个历史残留缓存" % len(legacy)
        _unverified_result(result, item, reason)
        return None

    stale_reason = ""
    uncertain_reason = ""
    concurrent_reason = ""
    source_target = _best_mae(source_image, target_image)
    for candidate in candidates:
        if not os.path.isfile(candidate["path"]):
            concurrent_reason = concurrent_reason or CONCURRENT_SKIP_FILE_REASON
            item["display"].append({
                "path": candidate["relative"],
                "status": "concurrent_skip",
                "reason": CONCURRENT_SKIP_FILE_REASON,
            })
            continue
        display, display_error = _load_image(candidate["path"], "展示图")
        if display_error:
            if not os.path.isfile(candidate["path"]):
                concurrent_reason = concurrent_reason or CONCURRENT_SKIP_FILE_REASON
                item["display"].append({
                    "path": candidate["relative"],
                    "status": "concurrent_skip",
                    "reason": CONCURRENT_SKIP_FILE_REASON,
                })
                continue
            uncertain_reason = uncertain_reason or display_error
            item["display"].append({
                "path": candidate["relative"],
                "status": "unreadable",
                "reason": display_error,
            })
            continue
        verdict, reason, metrics = _compare_images(source_image, target_image, display, source_target)
        detail = {"path": candidate["relative"], "status": verdict, **metrics}
        if reason:
            detail["reason"] = reason
        item["display"].append(detail)
        if verdict == "stale" and not stale_reason:
            stale_reason = reason
        elif verdict == "unverified" and not uncertain_reason:
            uncertain_reason = reason

    if not stale_reason:
        if concurrent_reason:
            _unverified_result(result, item, concurrent_reason, concurrent_skip=True)
            return None
        if uncertain_reason:
            _unverified_result(result, item, uncertain_reason)
            return None
        if scan_errors:
            reason = "无法检测：缓存目录不可读（%s）" % "；".join(
                str(error.get("error") or "") for error in scan_errors[:3])
            _unverified_result(result, item, reason)
            return None
        result["fresh"] += 1
        result["display_verified"] += 1
        item.update(status="fresh", reason="展示图与当前源图/目标一致", concurrent_skip=False,
                    address_changed=False, display_verified=True, display_status="verified",
                    display_reason="")
        _append_item(result, item)
        return None

    result["detected"] += 1
    item["reason"] = stale_reason
    if dry_run:
        result["planned"] += 1
        item.update(status="stale", address_changed=False, display_verified=False,
                    display_status="unverified", display_reason="试运行未刷新")
        _append_item(result, item)
        return None

    failure = state.get("failures", {}).get(guid)
    failure = failure if isinstance(failure, dict) else {}
    fingerprint = _fingerprint(source, posters, target_path, candidates)
    attempts = int(failure.get("attempts") or 0) if failure.get("fingerprint") == fingerprint else 0
    if attempts >= MAX_REFRESH_ATTEMPTS:
        result["failed"] += 1
        reason = "刷新失败已达重试上限（%d 次）：%s" % (
            MAX_REFRESH_ATTEMPTS, str(failure.get("error") or ""))
        item.update(status="failed", reason=reason)
        _record_reason(result, reason)
        _append_item(result, item)
        return {**failure, "fingerprint": fingerprint, "attempts": attempts}

    match = {
        "guid": guid,
        "path": str(row["path"] or "") if "path" in keys else "",
        "title": str(row["title"] or "") if "title" in keys else "",
    }
    label = os.path.basename(str(folder)) or guid
    try:
        refreshed = refresh._refresh_locked(
            db, settings, label, match, folder, source, bool(item["manual"]))
    except refresh.RefreshError as exc:
        if exc.status == 409 and "外部/手动海报" in str(exc):
            result["protected"] += 1
            item.update(status="protected", reason=str(exc))
            _append_item(result, item)
            return None
        message = str(exc)
        result["failed"] += 1
        item.update(status="failed", reason="刷新失败：%s" % message)
        _record_reason(result, item["reason"])
        _append_item(result, item)
        log("[WARN] 飞牛展示图定向刷新失败（%s）：%s" % (item["name"], message))
        return {"attempts": attempts + 1, "error": message, "fingerprint": fingerprint,
                "updated_at": time.time()}
    except Exception as exc:  # noqa: BLE001 - failure must stay recoverable and counted
        message = str(exc) or exc.__class__.__name__
        result["failed"] += 1
        item.update(status="failed", reason="刷新失败：%s" % message)
        _record_reason(result, item["reason"])
        _append_item(result, item)
        log("[WARN] 飞牛展示图定向刷新失败（%s）：%s" % (item["name"], message))
        return {"attempts": attempts + 1, "error": message, "fingerprint": fingerprint,
                "updated_at": time.time()}

    result["refreshed"] += 1
    poster = refreshed.get("poster") if isinstance(refreshed.get("poster"), dict) else {}
    address_changed = bool(poster.get("url_changed"))
    display_reason = "待生成/未验证：已更换新版地址，尚未读取新 400px 展示图缓存"
    if address_changed:
        result["address_changed"] += 1
    item.update(
        status="refreshed",
        reason="%s；地址已更换，新 400px 展示图待生成/未验证" % stale_reason,
        target=str(poster.get("rel") or item["target"]),
        address_changed=address_changed,
        display_verified=False,
        display_status="unverified",
        display_reason=display_reason,
        refresh={
            "rel": str(poster.get("rel") or ""),
            "version": poster.get("version"),
            "width": poster.get("width"),
            "height": poster.get("height"),
            "url_changed": address_changed,
            "address_changed": address_changed,
            "display_verified": False,
            "old_file_removed": bool(refreshed.get("old_file_removed")),
            "references": list(refreshed.get("references") or ()),
        },
    )
    _append_item(result, item)
    log("[INFO] 飞牛 400px 展示图定向刷新（%s）：%s → %s" % (
        item["name"], posters, str(poster.get("rel") or "")))
    return None


def status() -> dict:
    """Read-only audit metadata for API/page wiring; never writes state files."""
    state = _load_state()
    boundary = cache_boundary()
    failures = state.get("failures") if isinstance(state.get("failures"), dict) else {}
    return {
        "cache": boundary,
        "cache_available": bool(boundary.get("mounted") and not boundary.get("unreadable")),
        "config_hint": boundary.get("config_hint") or "",
        "cursor": str(state.get("cursor") or ""),
        "retry_failures": {
            str(guid): {
                "attempts": int(value.get("attempts") or 0),
                "error": str(value.get("error") or ""),
                "updated_at": value.get("updated_at"),
            }
            for guid, value in failures.items() if isinstance(value, dict)
        },
        "batch_limit": AUDIT_BATCH_LIMIT,
        "max_attempts": MAX_REFRESH_ATTEMPTS,
        "thresholds": {"fresh_mae": FRESH_MAE, "stale_mae": STALE_MAE},
    }


def _empty_item(film: dict) -> dict:
    entry = film["entry"]
    folder = Path(str(entry.get("nfo_path") or "")).parent
    return {
        "key": str(entry.get("key") or ""),
        "guid": film["guid"],
        "name": os.path.basename(str(folder)) or film["guid"],
        "status": "",
        "reason": "",
        "source": "",
        "target": "",
        "manual": False,
        "display": [],
        "legacy_display": [],
        "concurrent_skip": False,
        "address_changed": False,
        "display_verified": False,
        "display_status": "",
        "display_reason": "",
    }


def _mark_all_unverified(result: dict, selected: list[dict], reason: str) -> None:
    for film in selected:
        result["checked"] += 1
        _unverified_result(result, _empty_item(film), reason)


# ---------- 入口 ----------


def run(settings, log=None, *, scope: str = "incremental", dry_run: bool = False,
        limit: int | None = None, entries: list[dict] | None = None) -> dict:
    """Audit display thumbnails and refresh only confirmed stale films.

    ``scope="full"`` covers every known entry (existing stock). Incremental and
    automatic runs walk a persistent sorted cursor in bounded batches so every
    film is eventually checked without scanning the whole library each round.
    """
    started = time.perf_counter()
    log = log or (lambda _message: None)
    scope = "full" if scope == "full" else "incremental"
    all_entries = list(sync_state.entries()) if entries is None else list(entries)
    films = _films(all_entries)
    state = _load_state()
    boundary = cache_boundary()
    selected, new_cursor, cursor_changed, partial = _select(films, scope, limit, state)
    result = {
        "scope": scope,
        "dry_run": bool(dry_run),
        "disabled": not bool(getattr(settings, "sync_artwork", True)),
        "checked": 0,
        "fresh": 0,
        "detected": 0,
        "planned": 0,
        "refreshed": 0,
        "address_changed": 0,
        "display_verified": 0,
        "failed": 0,
        "unverified": 0,
        "concurrent_skip": 0,
        "protected": 0,
        "items": [],
        "reasons": {},
        "cache": boundary,
        "rotation": {
            "total": len(films),
            "selected": len(selected),
            "partial": bool(partial),
            "next_cursor": new_cursor,
        },
        "duration": 0.0,
    }
    if result["disabled"]:
        result["cache"] = {**boundary, "note": "封面同步已关闭，未执行展示图巡检。"}
        result["duration"] = round(time.perf_counter() - started, 4)
        return result
    if not selected:
        result["duration"] = round(time.perf_counter() - started, 4)
        return result

    if not boundary["mounted"]:
        reason = "无法检测：未挂载飞牛缩略图缓存目录；%s" % CACHE_CONFIG_HINT
        log("[WARN] %s" % boundary["note"])
        _mark_all_unverified(result, selected, reason)
        result["duration"] = round(time.perf_counter() - started, 4)
        return result
    if boundary.get("unreadable"):
        reason = "无法检测：缓存目录不可读（%s）" % "；".join(
            str(error.get("error") or "") for error in boundary.get("errors", [])[:3])
        log("[WARN] %s" % boundary["note"])
        _mark_all_unverified(result, selected, reason)
        result["duration"] = round(time.perf_counter() - started, 4)
        return result

    files, boundary, scan_errors = _scan_cache(boundary)
    result["cache"] = boundary
    if scan_errors:
        reason = "无法检测：缓存目录不可读（%s）" % "；".join(
            str(error.get("error") or "") for error in scan_errors[:3])
        log("[WARN] %s" % boundary["note"])
        _mark_all_unverified(result, selected, reason)
        result["duration"] = round(time.perf_counter() - started, 4)
        return result

    db = None
    failure_updates: dict[str, dict | None] = {}
    try:
        try:
            db = refresh._connection(settings)
        except Exception as exc:  # noqa: BLE001 - report database boundary per item
            reason = "无法检测：飞牛数据库不可用：%s" % exc
            _mark_all_unverified(result, selected, reason)
            result["duration"] = round(time.perf_counter() - started, 4)
            return result

        for film in selected:
            guid = film["guid"]
            before = _load_row(db, guid)
            pre_posters = _row_posters(before) if before is not None else None
            lock = pins.film_lock(guid)
            with lock:
                failure_updates[guid] = _audit_locked(
                    film, settings, db, files, result, state, dry_run, log, scan_errors,
                    pre_posters=pre_posters)
            result["checked"] += 1

        if not dry_run:
            cursor_update = None
            # Never advance the rotation cursor past unreadable cache directories,
            # otherwise those films would be silently skipped after a remount.
            if not scan_errors:
                if cursor_changed:
                    cursor_update = new_cursor
                elif scope == "full" and state.get("cursor"):
                    cursor_update = ""
            updates = {guid: value for guid, value in failure_updates.items()
                       if (value is None and guid in state.get("failures", {}))
                       or value is not None}
            _merge_state(cursor_update, updates)
    finally:
        if db is not None:
            try:
                db.close()
            except Exception:  # noqa: BLE001 - connection close must not hide results
                pass

    result["duration"] = round(time.perf_counter() - started, 4)
    return result
