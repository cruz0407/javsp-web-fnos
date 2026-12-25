"""Copy-source registry shared by presets, the copy chain, and the UI.

``dmm`` and ``jav321`` are the two built-in plot readers that existed before
presets could choose copy sources.  Every other name is a registered crawler
(built-in, fix, or custom) whose ``parse_data`` writes a plot.
"""
from __future__ import annotations

import ast
from pathlib import Path
from typing import Iterable

DEFAULT_COPY_CRAWLERS = ("dmm", "jav321")
_LEGACY = {
    "dmm": {"label": "DMM/FANZA", "kind": "legacy"},
    "jav321": {"label": "Jav321（内置简介）", "kind": "legacy"},
}
CRAWLER_LABELS = {
    "airav": "AirAV", "airavfix": "AirAV（修复版）", "avsox": "Avsox", "avwiki": "AVWiki",
    "dl_getchu": "DL Getchu", "fanza": "FANZA", "fc2": "FC2", "fc2fan": "FC2Fan",
    "fc2ppvdb": "FC2PPVDB", "gyutto": "Gyutto", "jabusfix": "JavBus（修复版）",
    "jav321": "Jav321", "jav321fix": "Jav321（修复版）", "javbus": "JavBus",
    "javdb": "JavDB", "javdbfix": "JavDB（修复版）", "javlib": "JavLibrary",
    "javlibfix": "JavLibrary（修复版）", "javmenu": "JavMenu", "mgstage": "MGStage",
    "missavfix": "MissAV（修复版）",
    "njav": "NJav", "prestige": "Prestige", "arzon": "Arzon", "arzon_iv": "Arzon IV",
}
# Saved presets may spell the copy source as ``missav``; it resolves to the built-in fix.
COPY_SOURCE_ALIASES = {"missav": "missavfix"}
_COPY_CAPABLE_BUILT_INS = frozenset({
    "airav", "airavfix", "arzon", "arzon_iv", "dl_getchu", "fanza", "gyutto",
    "jav321", "jav321fix", "mgstage", "missavfix", "njav", "prestige",
})


def source_label(name: str) -> str:
    return _LEGACY.get(name, {}).get("label") or CRAWLER_LABELS.get(name) or name


def _kind(name: str, kind: str) -> str:
    if kind == "custom":
        return "custom"
    return "fix" if name.endswith("fix") or name == "jabusfix" else "built_in"


def source_supports_copy(path: Path, raw: bytes | None = None) -> bool:
    """Read registrations without executing user code.

    Custom crawlers commonly assign ``movie.plot`` directly or through a
    ``setattr(movie, 'plot', ...)`` tuple/loop.  Both appear as an attribute or
    a string constant in the module AST.  ``raw`` lets a caller that already
    read the file hand over the same bytes instead of reading it again.
    """
    try:
        if raw is None:
            raw = Path(path).read_bytes()
        tree = ast.parse(raw.decode("utf-8"))
    except (OSError, SyntaxError, UnicodeDecodeError, ValueError):
        return False
    for node in ast.walk(tree):
        if isinstance(node, ast.Attribute) and node.attr == "plot":
            return True
        if isinstance(node, ast.Constant) and node.value == "plot":
            return True
    return False


def resolve_copy_crawlers(value: object) -> list[str]:
    """Keep saved order, drop blanks and duplicates; ``None`` means legacy."""
    if value is None:
        return list(DEFAULT_COPY_CRAWLERS)
    if isinstance(value, str):
        value = [value]
    if not isinstance(value, (list, tuple)):
        return list(DEFAULT_COPY_CRAWLERS)
    result: list[str] = []
    seen: set[str] = set()
    for item in value:
        if not isinstance(item, str):
            continue
        name = item.strip()
        name = COPY_SOURCE_ALIASES.get(name, name)
        if not name or name in seen:
            continue
        seen.add(name)
        result.append(name)
    return result


ATTEMPT_SUCCESS = "success"
ATTEMPT_EMPTY = "empty"
ATTEMPT_FAILED = "failed"

_EMPTY_STATUSES = frozenset({"not_found", "empty_plot", "wrong_code", "missing_plot"})
_FAILURE_STATUSES = frozenset({
    "timeout", "blocked", "unavailable", "manual_verification", "network_error",
    "parse_error", "http_error", "failed", "invalid",
})
_ATTEMPT_LABELS = {
    "not_found": "未收录", "empty_plot": "同片无简介", "wrong_code": "返回了其他番号",
    "missing_plot": "详情缺少简介", "timeout": "请求超时", "blocked": "站点拒绝访问",
    "unavailable": "服务暂不可用", "manual_verification": "需要人工验证",
    "network_error": "无法连接", "parse_error": "页面解析异常", "http_error": "请求失败",
    "invalid": "请求无法执行", "failed": "抓取失败", "skipped": "未命中",
    "success": "已采用",
}


def attempt_status_label(status: str) -> str:
    return _ATTEMPT_LABELS.get(str(status or ""), "已跳过")


_ATTEMPT_SUGGESTIONS = {
    "not_found": "换用其他来源或手动补简介",
    "empty_plot": "换用其他来源或手动补简介",
    "missing_plot": "换用其他来源或手动补简介",
    "wrong_code": "核对番号与来源页面是否一致",
    "timeout": "检查网络、代理或稍后重试",
    "network_error": "检查网络、代理或稍后重试",
    "blocked": "检查站点访问限制、代理出口或 CookieCloud 登录",
    "manual_verification": "在资料来源或任务中完成人工验证后重试",
    "unavailable": "检查所选版本是否存在或已停用",
    "parse_error": "站点页面可能改版，请查看运行日志",
    "http_error": "稍后重试或换用其他来源",
    "failed": "查看运行日志中的来源错误",
}


def attempt_suggestion(status: str) -> str:
    return _ATTEMPT_SUGGESTIONS.get(str(status or ""), "")


def attempt_result(attempt: dict) -> str:
    """Classified outcome for new records; old records only have status."""
    value = str(attempt.get("result") or "").strip() if isinstance(attempt, dict) else ""
    if value:
        return value
    status = str(attempt.get("status") or "") if isinstance(attempt, dict) else ""
    return status or "skipped"


def attempt_bucket(value: str) -> str:
    if value == ATTEMPT_SUCCESS:
        return ATTEMPT_SUCCESS
    if value in _EMPTY_STATUSES or value in {"skipped", ""}:
        return ATTEMPT_EMPTY
    return ATTEMPT_FAILED


def summarize_attempts(attempts: object) -> dict:
    """Separate “no plot anywhere” from sources that actually failed."""
    rows = [item for item in attempts or [] if isinstance(item, dict)]
    success = [item for item in rows if attempt_bucket(attempt_result(item)) == ATTEMPT_SUCCESS]
    empty = [item for item in rows if attempt_bucket(attempt_result(item)) == ATTEMPT_EMPTY]
    failed = [item for item in rows if attempt_bucket(attempt_result(item)) == ATTEMPT_FAILED]
    if not rows:
        kind = "no_sources"
    elif success:
        kind = "success"
    elif failed and empty:
        kind = "mixed_failure"
    elif failed:
        kind = "request_failed"
    else:
        kind = "all_empty"
    return {
        "kind": kind,
        "total": len(rows),
        "success": len(success),
        "empty": len(empty),
        "failed": len(failed),
        "success_source": str(success[-1].get("source") or "") if success else "",
        "empty_sources": [str(item.get("source") or "") for item in empty],
        "failed_sources": [str(item.get("source") or "") for item in failed],
        "suggestions": list(dict.fromkeys(
            str(item.get("suggestion") or "") for item in rows
            if isinstance(item, dict) and item.get("suggestion"))),
    }


def list_copy_sources(built_ins: dict[str, Path], custom: dict[str, Path],
                      disabled: Iterable[str], *, decisions: dict[str, dict] | None = None) -> list[dict]:
    """Return every selectable source plus unavailable entries with a reason.

    A same-name built-in/custom pair stays one entry: the UI shows both
    versions, the effective choice and a switch action instead of hiding the
    bundled file as before.
    """
    from .crawler_resolution import resolve_source

    disabled = set(disabled)
    decisions = decisions or {}
    entries: list[dict] = []
    seen: set[str] = set()

    def add(name: str, **payload) -> None:
        if name in seen:
            return
        seen.add(name)
        entries.append({"name": name, "label": source_label(name), **payload})

    for name, details in _LEGACY.items():
        add(name, kind=details["kind"], available=True, copy_capable=True, reason="",
            effective="legacy", conflict=False, explicit=False, warning="", origin="legacy",
            short_sha256="", versions={})

    known = set(built_ins) | set(custom)
    for name in sorted(known | (disabled & known)):
        if name in _LEGACY:
            continue
        resolution = resolve_source(name, built_ins, custom, disabled,
                                    decision=decisions.get(name))
        versions = {"built_in": dict(resolution["built_in"]), "custom": dict(resolution["custom"])}
        effective = resolution["choice"]
        copy_capable = True if effective == "legacy" else bool(
            versions.get(effective, {}).get("copy_capable"))
        available = resolution["available"]
        reason = resolution["reason"]
        if not available and name in disabled and name not in custom:
            reason = "已在资料来源中停用"
        add(name, kind=_kind(name, effective or "built_in") if effective != "custom" else "custom",
            available=available, copy_capable=copy_capable, reason=reason,
            effective=effective, conflict=resolution["conflict"],
            explicit=resolution["explicit"], warning=resolution["warning"],
            origin=resolution["origin"], short_sha256=versions.get(effective, {}).get("short_sha256", ""),
            versions=versions)

    return entries


def describe_copy_sources(value: object, built_ins: dict[str, Path], custom: dict[str, Path],
                          disabled: Iterable[str], *, decisions: dict[str, dict] | None = None) -> dict:
    """Explain a saved copy chain without changing its order."""
    from .crawler_resolution import resolve_source

    disabled = set(disabled)
    decisions = decisions or {}
    details: list[dict] = []
    warnings: list[str] = []
    for name in resolve_copy_crawlers(value):
        if name in _LEGACY:
            details.append({"name": name, "label": source_label(name), "kind": "legacy",
                            "available": True, "copy_capable": True, "effective": "legacy",
                            "reason": "", "warning": "", "short_sha256": "", "conflict": False})
            continue
        resolution = resolve_source(name, built_ins, custom, disabled,
                                    decision=decisions.get(name))
        versions = {"built_in": resolution["built_in"], "custom": resolution["custom"]}
        effective = resolution["choice"]
        copy_capable = bool(versions.get(effective, {}).get("copy_capable"))
        available = resolution["available"]
        reason = resolution["reason"]
        if not available:
            reason = reason or "当前选择的版本不可用"
            warnings.append(f"文案来源 {name} 不可用：{reason}")
        if resolution["warning"]:
            warnings.append(f"文案来源 {name}：{resolution['warning']}")
        if available and not copy_capable:
            warnings.append(f"文案来源 {name} 当前版本的代码未写入 plot，运行时会跳过。")
        details.append({
            "name": name, "label": source_label(name), "kind": "custom" if effective == "custom" else _kind(name, "built_in"),
            "available": available, "copy_capable": copy_capable, "effective": effective,
            "reason": reason, "warning": resolution["warning"], "conflict": resolution["conflict"],
            "short_sha256": versions.get(effective, {}).get("short_sha256", ""),
            "versions": {key: {field: item[field] for field in ("exists", "available", "copy_capable", "short_sha256", "reason")}
                         for key, item in versions.items()},
        })
    available_count = sum(1 for item in details if item["available"] and item["copy_capable"])
    return {
        "details": details,
        "warnings": list(dict.fromkeys(warnings)),
        "all_unavailable": bool(details) and available_count == 0,
    }
