"""Resolve a crawler name that exists as both a bundled and a user file.

The data directory is mounted read-write, so a user file can silently shadow a
newer bundled crawler with the same name.  This module owns the single answer
used by the source catalog, presets, copy chain, probes and crawler tests:

* an explicit version choice always wins;
* a user file whose bytes match a verifiably distributed older build follows
  the bundled crawler;
* an unverifiable same-name file keeps the previous behaviour (custom) for a
  name already in use, and is reported as switchable;
* a brand-new same-name file defaults to the bundled crawler.

No path or credential is returned to the browser; only basenames, short
SHA-256 fingerprints and safe reasons are exposed.
"""
from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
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
    exists = bool(path and Path(path).is_file())
    digest = file_sha256(path) if exists else ""
    unavailable = built_in and name in set(disabled)
    reason = ""
    if not exists:
        reason = "文件不存在"
    elif unavailable:
        reason = "内置版本已在资料来源中停用"
    return {
        "exists": exists,
        "available": exists and not unavailable,
        "copy_capable": _copy_capable(path) if exists else False,
        "sha256": digest,
        "short_sha256": short_sha256(digest),
        "reason": reason,
    }


def _copy_capable(path: Path | None) -> bool:
    if path is None:
        return False
    from .copy_crawlers import source_supports_copy

    return source_supports_copy(Path(path))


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
                   disabled: Iterable[str] = (), *, decision: Mapping | None = None,
                   in_use: bool = False) -> dict:
    """Return the one effective file for ``name`` and why it was chosen."""
    disabled = set(disabled)
    built_path = built_ins.get(name)
    custom_path = custom.get(name)
    built = _version(name, built_path, built_in=True, disabled=disabled)
    user = _version(name, custom_path, built_in=False, disabled=())
    conflict = bool(built_path and custom_path)
    stored = _normalize_decision(decision)
    choice = stored.get("choice", "")
    explicit = bool(stored.get("explicit"))
    origin = "only_custom" if custom_path and not built_path else (
        "only_built_in" if built_path and not custom_path else "")
    warning = ""
    reason = ""

    if not conflict:
        if stored and explicit:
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
        if stored:
            recorded = str(stored.get("custom_sha256") or "")
            if not explicit and recorded and user["sha256"] and recorded != user["sha256"]:
                stored = {}
            choice = stored.get("choice", "")
            explicit = bool(stored.get("explicit"))
        legacy = is_legacy_distribution(name, user["sha256"]) or (
            bool(stored) and stored.get("origin") == "legacy_distributed"
            and is_legacy_distribution(name, user["sha256"]))
        identical = bool(built["sha256"] and built["sha256"] == user["sha256"])
        if not choice:
            if identical:
                choice, origin = CHOICE_BUILT_IN, "identical"
                warning = "自定义文件与内置版本字节相同，使用内置版本。"
            elif legacy:
                choice, origin = CHOICE_BUILT_IN, "legacy_distributed"
                warning = "自定义文件是随旧版分发的未修改副本，已跟随内置更新版本；可在资料来源中改回自定义版本。"
            elif in_use:
                choice, origin = CHOICE_CUSTOM, "preserved_current"
                warning = "同名自定义脚本无法确认来源，暂时保留当前自定义版本；可在资料来源中切换到内置版本。"
            else:
                choice, origin = CHOICE_BUILT_IN, "default_built_in"
                warning = "检测到同名自定义脚本，默认使用内置版本；可在资料来源中切换。"
        elif stored:
            origin = str(stored.get("origin") or ("explicit" if explicit else "stored"))
            if explicit:
                reason = ""
            else:
                warning = str(stored.get("warning") or "")
        if choice == CHOICE_BUILT_IN:
            if built["available"]:
                path, available = built_path, True
            elif not explicit and user["available"]:
                choice, origin = CHOICE_CUSTOM, "auto_custom_built_in_unavailable"
                path, available = custom_path, True
                warning = "内置版本已停用或缺失，自动选择保留的自定义版本；内置版本不会被重新启用。"
            else:
                path, available = built_path, False
                reason = built["reason"] or "内置版本不可用"
        else:
            path, available = custom_path, user["available"]
            if not explicit or not available:
                reason = user["reason"] or "自定义版本不可用"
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
                      decisions: Mapping[str, Mapping] | None = None,
                      in_use: Iterable[str] | None = None) -> dict[str, str]:
    decisions = decisions or {}
    in_use = set(in_use or ())
    result: dict[str, str] = {}
    for name in names:
        if name not in custom and name not in built_ins:
            continue
        resolution = resolve_source(name, built_ins, custom, disabled,
                                    decision=decisions.get(name), in_use=name in in_use)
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


def ensure_same_name_decisions(built_ins: Mapping[str, Path], custom: Mapping[str, Path],
                               disabled: Iterable[str] = (), *, in_use: Iterable[str] = ()) -> list[str]:
    """Persist compatibility decisions once and clear stale version breakers.

    Explicit user choices are never overwritten.  Automatic decisions are
    refreshed when the custom file changes.  Only the affected same-name source
    breaker is reset, never the whole health table.
    """
    from . import storage

    disabled = set(disabled)
    in_use = set(in_use)
    decisions = storage.get_same_name_choices()
    warnings: list[str] = []
    changed = False
    for name in sorted(set(built_ins) & set(custom)):
        stored = decisions.get(name) or {}
        resolution = resolve_source(name, built_ins, custom, disabled, decision=stored,
                                    in_use=name in in_use)
        if resolution["explicit"]:
            continue
        choice = resolution["choice"]
        current_digest = resolution["custom"]["sha256"]
        if not choice:
            continue
        recorded = str(stored.get("custom_sha256") or "")
        if stored and stored.get("choice") == choice and recorded == current_digest:
            continue
        if not stored and resolution["origin"] not in {"legacy_distributed", "preserved_current", "default_built_in"}:
            continue
        updated = {
            "choice": choice,
            "explicit": False,
            "origin": resolution["origin"],
            "custom_sha256": current_digest,
            "warning": resolution["warning"],
        }
        try:
            storage.save_same_name_choice(name, updated)
        except (OSError, ValueError):
            continue
        decisions[name] = updated
        changed = True
        if resolution["origin"] in {"legacy_distributed", "preserved_current"}:
            try:
                from . import source_health

                source_health.reset_source(name)
            except Exception:  # noqa: BLE001 - health state must not block resolution
                pass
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
                       decisions: Mapping[str, Mapping] | None = None,
                       in_use: Iterable[str] = ()) -> list[str]:
    """Explain why a name disabled by version resolution is not effective."""
    decisions = decisions or {}
    in_use = set(in_use)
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
                                    decision=decisions.get(name), in_use=name in in_use)
        if resolution["available"]:
            continue
        reason = resolution["reason"] or "不可用"
        warnings.append(f"爬虫 {name} 选择的版本不可用（{reason}），已在 {'、'.join(group_by_name[name])} 中跳过。")
    return warnings


def load_effective_crawler(name: str, built_ins: Mapping[str, Path], custom: Mapping[str, Path],
                           disabled: Iterable[str] = (), *, decision: Mapping | None = None,
                           in_use: bool = True):
    """Load exactly the version the catalog reports, never a shadowing file."""
    resolution = resolve_source(name, built_ins, custom, disabled, decision=decision,
                                in_use=in_use)
    if not resolution["available"]:
        raise CrawlerUnavailable(f"来源 {name} 当前选择的版本不可用：{resolution['reason'] or '文件缺失'}")
    from javsp.crawler_sources import load_crawler

    custom_path = Path(resolution["effective_path"]) if resolution["choice"] == CHOICE_CUSTOM else None
    module = load_crawler(name, custom_path)
    version = resolution["built_in"] if resolution["choice"] == CHOICE_BUILT_IN else resolution["custom"]
    module.__javsp_source_choice__ = resolution["choice"]
    module.__javsp_source_sha256__ = version.get("sha256", "")
    return module


def source_status(name: str, built_ins: Mapping[str, Path], custom: Mapping[str, Path],
                  disabled: Iterable[str] = (), *, decision: Mapping | None = None,
                  in_use: bool = False) -> dict:
    resolution = resolve_source(name, built_ins, custom, disabled, decision=decision,
                                in_use=in_use)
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
