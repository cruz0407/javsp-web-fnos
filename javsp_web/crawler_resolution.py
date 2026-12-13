"""Resolve a crawler name that exists as both a bundled and a user file.

The data directory is mounted read-write, so a user file can silently shadow a
newer bundled crawler with the same name.  This module owns the single answer
used by the source catalog, presets, copy chain, probes and crawler tests:

* an explicit version choice always wins;
* every un-explicit same-name conflict uses the bundled version whenever that
  version is loadable, regardless of the custom file's age, origin or whether
  the name is currently in use;
* a persisted non-explicit decision is recomputed under the current policy, so
  an old automatic custom choice cannot shadow a newer bundled build;
* only a missing or disabled bundled version falls back to custom, with a
  visible warning; explicit choices never silently switch.

No path or credential is returned to the browser; only basenames, short
SHA-256 fingerprints and safe reasons are exposed.
"""
from __future__ import annotations

import hashlib
import json
import os
import sys
import threading
from collections import OrderedDict
from pathlib import Path
from stat import S_ISREG
from typing import Iterable, Mapping

CHOICE_BUILT_IN = "built_in"
CHOICE_CUSTOM = "custom"
SOURCE_CHOICES_ENV = "JAVSP_WEB_SOURCE_CHOICES"

# Byte-identical bundled builds previously shipped to the NAS.  The values are
# documented in docs/reports/sakuramedia-artwork-fallback.md and were re-read
# from data/crawlers on 2026-12-12.  Only files matching these hashes may be
# treated as an unmodified old distribution; name suffixes and mtimes are not
# evidence.
LEGACY_DISTRIBUTION_SHA256: dict[str, frozenset[str]] = {
    "airavfix": frozenset({"b47e05d7d3ac50b028b5b43d160d8c9c710decb23e22e39ba30708933251348d"}),
    "jabusfix": frozenset({"c7845c5e43c81c2c300c52c83783075f2f5c59516bfda2c9b330ce2502f0c86e"}),
    "jav321fix": frozenset({"1ea488daec1ed32fbb6465947d28f3a1c0e8ec5ddcf21bae0c1ccd854e76f278"}),
    "javdbfix": frozenset({"2499bce54e11ace916433bdc56b742c20e4dd4c1c02ac9c5022749311bf681c0"}),
    "javlibfix": frozenset({"05926c88303b6c9402c4173ea6e917ba18025f8cefc43bb94707d81c0c4b63f1"}),
}

_shadow_warned: set[str] = set()

# One identity-validated result per version file.  A task resolves the same
# built-in/custom pair in ensure_same_name_decisions and again in
# source_choice_map; without this each file is read four times (hashed and
# AST-scanned, twice each).  The identity is the file itself, never mtime and
# size alone: a staged file renamed over the target keeps both values, so the
# signature also carries the device, inode and a change marker that a write
# bumps even when the caller restores the old mtime.
_VERSION_CACHE: OrderedDict[str, tuple[tuple[int, ...], dict]] = OrderedDict()
_VERSION_CACHE_LOCK = threading.RLock()
_VERSION_INFLIGHT: dict[str, threading.Lock] = {}
_VERSION_CACHE_LIMIT = 256
_WINDOWS_FILE_INFO = None

_FILE_READ_ATTRIBUTES = 0x0080
_FILE_SHARE_ALL = 0x0007
_OPEN_EXISTING = 3


def reset_version_cache() -> None:
    """Drop cached version facts (tests and explicit reloads only)."""
    with _VERSION_CACHE_LOCK:
        _VERSION_CACHE.clear()
        _VERSION_INFLIGHT.clear()


def invalidate_version(path: Path | None) -> None:
    """Force the next lookup of ``path`` to read and hash it again."""
    if path is None:
        return
    key = _version_key(Path(path))
    with _VERSION_CACHE_LOCK:
        _VERSION_CACHE.pop(key, None)


def _version_key(path: Path) -> str:
    return os.path.normcase(os.path.abspath(str(path)))


def _windows_api():
    """Lazily bind the one API that exposes NTFS change time."""
    global _WINDOWS_FILE_INFO
    if _WINDOWS_FILE_INFO is None:
        try:
            import ctypes
            from ctypes import wintypes

            kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
            class _BasicInfo(ctypes.Structure):
                _fields_ = [
                    ("creation", ctypes.c_longlong),
                    ("access", ctypes.c_longlong),
                    ("write", ctypes.c_longlong),
                    ("change", ctypes.c_longlong),
                    ("attributes", wintypes.DWORD),
                ]
            kernel32.GetFileInformationByHandleEx.argtypes = [
                wintypes.HANDLE, ctypes.c_int, ctypes.c_void_p, wintypes.DWORD]
            kernel32.GetFileInformationByHandleEx.restype = wintypes.BOOL
            kernel32.CreateFileW.restype = wintypes.HANDLE
            kernel32.CreateFileW.argtypes = [
                wintypes.LPCWSTR, wintypes.DWORD, wintypes.DWORD, wintypes.LPVOID,
                wintypes.DWORD, wintypes.DWORD, wintypes.HANDLE]
            kernel32.CloseHandle.argtypes = [wintypes.HANDLE]
            _WINDOWS_FILE_INFO = (ctypes, wintypes, kernel32, _BasicInfo)
        except (ImportError, AttributeError, OSError):
            _WINDOWS_FILE_INFO = False
    return _WINDOWS_FILE_INFO or None


def _change_time(handle: int | None = None, path: Path | None = None) -> int | None:
    """Return the NTFS change time, which a write bumps even if mtime is restored.

    ``st_ctime_ns`` on Windows is the creation time, so it cannot prove freshness
    by itself.  If the API or the filesystem does not provide change time the
    caller must not cache anything.
    """
    if os.name != "nt":
        return None
    api = _windows_api()
    if api is None:
        return None
    ctypes, wintypes, kernel32, basic_info = api
    close = False
    if handle is None:
        handle = kernel32.CreateFileW(str(path), _FILE_READ_ATTRIBUTES, _FILE_SHARE_ALL,
                                      None, _OPEN_EXISTING, 0, None)
        if not handle or ctypes.c_void_p(handle).value == ctypes.c_void_p(-1).value:
            return None
        close = True
    try:
        info = basic_info()
        if not kernel32.GetFileInformationByHandleEx(
                handle, 0, ctypes.byref(info), ctypes.sizeof(info)):
            return None
        return int(info.change) or None
    finally:
        if close:
            kernel32.CloseHandle(handle)


def _version_identity(path: Path) -> tuple[str, tuple[int, ...] | None] | None:
    """Return the cache key and the identity that validates any cached facts."""
    try:
        info = os.stat(path)
    except OSError:
        return None
    if not S_ISREG(info.st_mode):
        return None
    if os.name == "nt":
        change = _change_time(path=path)
    else:
        change = int(info.st_ctime_ns)
    signature = None
    if change is not None:
        signature = (int(info.st_dev), int(info.st_ino), int(info.st_size),
                     int(info.st_mtime_ns), change)
    return _version_key(path), signature


def _version_source(path: Path) -> tuple[tuple[int, ...] | None, bytes] | None:
    """Read one regular file once; the same bytes feed the hash and the AST scan."""
    try:
        with Path(path).open("rb") as stream:
            info = os.fstat(stream.fileno())
            if not S_ISREG(info.st_mode):
                return None
            if os.name == "nt":
                import msvcrt

                change = _change_time(handle=msvcrt.get_osfhandle(stream.fileno()))
            else:
                change = int(info.st_ctime_ns)
            data = stream.read()
    except OSError:
        return None
    signature = None
    if change is not None:
        signature = (int(info.st_dev), int(info.st_ino), int(info.st_size),
                     int(info.st_mtime_ns), change)
    return signature, data


def _cache_lookup(key: str, signature: tuple[int, ...] | None) -> dict | None:
    if signature is None:
        return None
    with _VERSION_CACHE_LOCK:
        entry = _VERSION_CACHE.get(key)
        if entry is None or entry[0] != signature:
            return None
        _VERSION_CACHE.move_to_end(key)
        return dict(entry[1])


def _cache_store(key: str, signature: tuple[int, ...] | None, facts: dict) -> None:
    if signature is None:
        return
    with _VERSION_CACHE_LOCK:
        _VERSION_CACHE[key] = (signature, dict(facts))
        _VERSION_CACHE.move_to_end(key)
        while len(_VERSION_CACHE) > _VERSION_CACHE_LIMIT:
            _VERSION_CACHE.popitem(last=False)


def _flight_lock(key: str) -> threading.Lock:
    with _VERSION_CACHE_LOCK:
        flight = _VERSION_INFLIGHT.get(key)
        if flight is None:
            flight = threading.Lock()
            _VERSION_INFLIGHT[key] = flight
        return flight


def _finish_flight(key: str, flight: threading.Lock) -> None:
    with _VERSION_CACHE_LOCK:
        if _VERSION_INFLIGHT.get(key) is flight:
            del _VERSION_INFLIGHT[key]
    flight.release()


def _file_version(path: Path) -> dict | None:
    """Hash and copy-scan one regular file, reusing facts while its identity holds."""
    identity = _version_identity(path)
    if identity is None:
        return None
    key, signature = identity
    cached = _cache_lookup(key, signature)
    if cached is not None:
        return cached
    flight = _flight_lock(key)
    if not flight.acquire(blocking=False):
        # Another thread is already reading this file; wait for it, then use
        # its result.  Unrelated files never wait on this.
        flight.acquire()
        flight.release()
        cached = _cache_lookup(key, signature)
        if cached is not None:
            return cached
        return _read_version(path, key)
    try:
        return _read_version(path, key)
    finally:
        _finish_flight(key, flight)


def _read_version(path: Path, key: str) -> dict | None:
    source = _version_source(path)
    if source is None:
        return None
    signature, data = source
    digest = hashlib.sha256(data).hexdigest()
    facts = {
        "exists": True,
        "copy_capable": _copy_capable(path, data),
        "sha256": digest,
        "short_sha256": digest[:12],
    }
    _cache_store(key, signature, facts)
    return dict(facts)


class CrawlerUnavailable(ValueError):
    """The resolved version cannot be loaded; callers must not pick another."""


def file_sha256(path: Path | None) -> str:
    if path is None:
        return ""
    digest = hashlib.sha256()
    try:
        with Path(path).open("rb") as stream:
            for chunk in iter(lambda: stream.read(1024 * 1024), b""):
                digest.update(chunk)
    except OSError:
        return ""
    return digest.hexdigest()


def short_sha256(value: str) -> str:
    return value[:12] if value else ""


def is_legacy_distribution(name: str, digest: str) -> bool:
    return bool(digest) and digest in LEGACY_DISTRIBUTION_SHA256.get(name, frozenset())


def _version(name: str, path: Path | None, *, built_in: bool, disabled: Iterable[str]) -> dict:
    details = _file_version(Path(path)) if path is not None else None
    exists = details is not None
    unavailable = built_in and name in set(disabled)
    reason = ""
    if not exists:
        reason = "文件不存在"
    elif unavailable:
        reason = "内置版本已在资料来源中停用"
    result = details or {
        "exists": False,
        "copy_capable": False,
        "sha256": "",
        "short_sha256": "",
    }
    result["available"] = exists and not unavailable
    result["reason"] = reason
    return result


def _copy_capable(path: Path | None, raw: bytes | None = None) -> bool:
    if path is None:
        return False
    from .copy_crawlers import source_supports_copy

    return source_supports_copy(Path(path), raw)


def _normalize_decision(decision: Mapping | None) -> dict:
    if not isinstance(decision, Mapping):
        return {}
    choice = str(decision.get("choice") or "")
    if choice not in {CHOICE_BUILT_IN, CHOICE_CUSTOM}:
        return {}
    result = dict(decision)
    result["choice"] = choice
    result["explicit"] = bool(decision.get("explicit"))
    return result


def resolve_source(name: str, built_ins: Mapping[str, Path], custom: Mapping[str, Path],
                   disabled: Iterable[str] = (), *, decision: Mapping | None = None) -> dict:
    """Return the one effective file for ``name`` and why it was chosen."""
    disabled = set(disabled)
    built_path = built_ins.get(name)
    custom_path = custom.get(name)
    built = _version(name, built_path, built_in=True, disabled=disabled)
    user = _version(name, custom_path, built_in=False, disabled=())
    conflict = bool(built_path and custom_path)
    stored = _normalize_decision(decision)
    explicit = bool(stored.get("explicit"))
    # An automatic decision is only a historical record.  Recompute it so a
    # previous custom default cannot outlive the policy that produced it.
    choice = stored.get("choice", "") if explicit else ""
    origin = "only_custom" if custom_path and not built_path else (
        "only_built_in" if built_path and not custom_path else "")
    warning = ""
    reason = ""

    if not conflict:
        if explicit:
            # An explicit version that disappeared must fail loudly, not fall
            # through to the only remaining file.
            if choice == CHOICE_CUSTOM and not custom_path:
                available, path = False, None
                reason = "已选择自定义版本，但文件不存在"
            elif choice == CHOICE_BUILT_IN and not built_path:
                available, path = False, None
                reason = "已选择内置版本，但文件不存在"
            elif choice == CHOICE_CUSTOM:
                available, path = user["available"], custom_path
                reason = user["reason"]
            else:
                available, path = built["available"], built_path
                reason = built["reason"]
            origin = "explicit"
        elif custom_path:
            choice, available, path = CHOICE_CUSTOM, user["available"], custom_path
            reason = user["reason"]
        elif built_path:
            choice, available, path = CHOICE_BUILT_IN, built["available"], built_path
            reason = built["reason"]
        else:
            choice, available, path = "", False, None
            reason = "未注册或文件缺失"
    else:
        if explicit:
            origin = "explicit"
            if choice == CHOICE_BUILT_IN:
                path, available = built_path, built["available"]
                reason = built["reason"]
            else:
                path, available = custom_path, user["available"]
                reason = user["reason"]
        elif built["available"]:
            choice, origin = CHOICE_BUILT_IN, "default_built_in"
            path, available = built_path, True
            if built["sha256"] and built["sha256"] == user["sha256"]:
                origin = "identical"
                warning = "自定义文件与内置版本字节相同，使用内置版本。"
            elif is_legacy_distribution(name, user["sha256"]):
                origin = "legacy_distributed"
                warning = "自定义文件是随旧版分发的未修改副本，默认使用镜像内置版本；可在资料来源中切换。"
            else:
                warning = "检测到同名自定义脚本，默认使用镜像内置版本；可在资料来源中切换。"
        elif user["available"]:
            choice, origin = CHOICE_CUSTOM, "auto_custom_built_in_unavailable"
            path, available = custom_path, True
            warning = "内置版本已停用或缺失，自动使用自定义版本；内置版本不会被重新启用。"
        else:
            choice, origin = CHOICE_BUILT_IN, "default_built_in"
            path, available = built_path, False
            reason = built["reason"] or "内置版本不可用"
    if available:
        reason = ""
    result = {
        "name": name,
        "conflict": conflict,
        "choice": choice,
        "explicit": explicit,
        "origin": origin,
        "available": bool(available and path),
        "effective_path": str(path) if path else "",
        "reason": reason,
        "warning": warning,
        "built_in": built,
        "custom": user,
    }
    return result


def source_choice_map(names: Iterable[str], built_ins: Mapping[str, Path],
                      custom: Mapping[str, Path], disabled: Iterable[str] = (), *,
                      decisions: Mapping[str, Mapping] | None = None) -> dict[str, str]:
    decisions = decisions or {}
    result: dict[str, str] = {}
    for name in names:
        if name not in custom and name not in built_ins:
            continue
        resolution = resolve_source(name, built_ins, custom, disabled,
                                    decision=decisions.get(name))
        if resolution["choice"]:
            result[name] = resolution["choice"]
    return result


def source_choices_env(**kwargs) -> str:
    return json.dumps(source_choice_map(**kwargs), ensure_ascii=False, sort_keys=True)


def decisions_from_settings() -> dict[str, dict]:
    from . import storage

    try:
        return storage.get_same_name_choices()
    except (OSError, ValueError, TypeError):
        return {}


def _reset_breaker(name: str) -> None:
    try:
        from . import source_health

        source_health.reset_source(name)
    except Exception:  # noqa: BLE001 - health state must not block resolution
        pass


def ensure_same_name_decisions(built_ins: Mapping[str, Path], custom: Mapping[str, Path],
                               disabled: Iterable[str] = ()) -> list[str]:
    """Migrate automatic decisions and force a fresh probe on version changes.

    Explicit user choices are never overwritten.  A stored non-explicit choice
    is recomputed: the bundled version wins whenever it is loadable.  The
    affected same-name breaker is reset when the effective version changes (or
    when an old implicit custom choice is migrated for the first time), never
    the whole health table.
    """
    from . import storage

    disabled = set(disabled)
    decisions = storage.get_same_name_choices()
    warnings: list[str] = []
    changed = False
    for name in sorted(set(built_ins) & set(custom)):
        stored = decisions.get(name) or {}
        resolution = resolve_source(name, built_ins, custom, disabled, decision=stored)
        choice = resolution["choice"]
        if not choice:
            continue
        built_digest = resolution["built_in"]["sha256"]
        custom_digest = resolution["custom"]["sha256"]
        effective = resolution["built_in"] if choice == CHOICE_BUILT_IN else resolution["custom"]
        effective_digest = effective["sha256"]
        if resolution["explicit"]:
            updated = {
                **stored,
                "built_in_sha256": built_digest,
                "custom_sha256": custom_digest,
                "effective_sha256": effective_digest,
            }
            if all(stored.get(key) == updated[key] for key in
                   ("built_in_sha256", "custom_sha256", "effective_sha256")):
                continue
            previous_digest = str(stored.get("effective_sha256") or "")
            try:
                storage.save_same_name_choice(name, updated)
            except (OSError, ValueError):
                continue
            decisions[name] = updated
            changed = True
            if effective["available"] and previous_digest and previous_digest != effective_digest:
                _reset_breaker(name)
            continue
        previous_choice = str(stored.get("choice") or "")
        previous_digest = str(stored.get("effective_sha256") or "")
        updated = {
            "choice": choice,
            "explicit": False,
            "origin": resolution["origin"],
            "built_in_sha256": built_digest,
            "custom_sha256": custom_digest,
            "effective_sha256": effective_digest,
            "warning": resolution["warning"],
        }
        if stored and all(stored.get(key) == updated[key] for key in
                          ("choice", "origin", "built_in_sha256", "custom_sha256",
                           "effective_sha256", "warning")):
            continue
        try:
            storage.save_same_name_choice(name, updated)
        except (OSError, ValueError):
            continue
        decisions[name] = updated
        changed = True
        version_changed = (previous_choice and previous_choice != choice) or (
            previous_digest and previous_digest != effective_digest)
        if effective["available"] and (version_changed or not stored):
            _reset_breaker(name)
        if updated.get("warning"):
            warnings.append(updated["warning"])
    if changed:
        try:
            storage.mark_same_name_migration()
        except (OSError, ValueError):
            pass
    return warnings


def migration_warnings(selection: Mapping, names: Iterable[str],
                       built_ins: Mapping[str, Path], custom: Mapping[str, Path],
                       disabled: Iterable[str] = (), *,
                       decisions: Mapping[str, Mapping] | None = None) -> list[str]:
    """Explain why a name disabled by version resolution is not effective."""
    decisions = decisions or {}
    warnings: list[str] = []
    group_by_name: dict[str, list[str]] = {}
    for group, values in selection.items():
        if not isinstance(values, list):
            continue
        for value in values:
            if isinstance(value, str) and value.strip():
                group_by_name.setdefault(value.strip(), []).append(str(group))
    for name in names:
        if name not in group_by_name:
            continue
        resolution = resolve_source(name, built_ins, custom, disabled,
                                    decision=decisions.get(name))
        if resolution["available"]:
            continue
        reason = resolution["reason"] or "不可用"
        warnings.append(f"爬虫 {name} 选择的版本不可用（{reason}），已在 {'、'.join(group_by_name[name])} 中跳过。")
    return warnings


def load_effective_crawler(name: str, built_ins: Mapping[str, Path], custom: Mapping[str, Path],
                           disabled: Iterable[str] = (), *, decision: Mapping | None = None):
    """Load exactly the version the catalog reports, never a shadowing file."""
    resolution = resolve_source(name, built_ins, custom, disabled, decision=decision)
    if not resolution["available"]:
        raise CrawlerUnavailable(f"来源 {name} 当前选择的版本不可用：{resolution['reason'] or '文件缺失'}")
    from javsp.crawler_sources import load_crawler

    custom_path = Path(resolution["effective_path"]) if resolution["choice"] == CHOICE_CUSTOM else None
    version = resolution["built_in"] if resolution["choice"] == CHOICE_BUILT_IN else resolution["custom"]
    digest = version.get("sha256", "")
    if custom_path is not None:
        module = sys.modules.get(name)
        if (module is not None and getattr(module, "__file__", None) == str(custom_path)
                and getattr(module, "__javsp_source_sha256__", None) != digest):
            # The loader stamps a custom module with mtime and size, which a
            # same-stamp rewrite does not change.  The resolved digest is the
            # authority, so drop the stale module and let the loader execute it.
            sys.modules.pop(name, None)
    module = load_crawler(name, custom_path)
    module.__javsp_source_choice__ = resolution["choice"]
    module.__javsp_source_sha256__ = digest
    return module


def source_status(name: str, built_ins: Mapping[str, Path], custom: Mapping[str, Path],
                  disabled: Iterable[str] = (), *, decision: Mapping | None = None) -> dict:
    resolution = resolve_source(name, built_ins, custom, disabled, decision=decision)
    return {
        "name": name,
        "conflict": resolution["conflict"],
        "choice": resolution["choice"],
        "explicit": resolution["explicit"],
        "origin": resolution["origin"],
        "available": resolution["available"],
        "reason": resolution["reason"],
        "warning": resolution["warning"],
        "built_in": resolution["built_in"],
        "custom": resolution["custom"],
    }


def shadow_warning(name: str) -> None:
    """Log a same-name conflict once per process, without the filesystem path."""
    if name in _shadow_warned:
        return
    _shadow_warned.add(name)
    import logging

    logging.getLogger(__name__).info("检测到同名爬虫脚本 %s，已按版本选择规则解析", name)


def reset_shadow_warnings() -> None:
    _shadow_warned.clear()


def environment_choices() -> dict[str, str]:
    try:
        value = json.loads(os.environ.get(SOURCE_CHOICES_ENV, "{}"))
    except (TypeError, ValueError):
        return {}
    if not isinstance(value, dict):
        return {}
    return {str(key): str(choice) for key, choice in value.items()
            if choice in {CHOICE_BUILT_IN, CHOICE_CUSTOM}}
