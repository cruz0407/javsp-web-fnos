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
    "njav": "NJav", "prestige": "Prestige", "arzon": "Arzon", "arzon_iv": "Arzon IV",
}
_COPY_CAPABLE_BUILT_INS = frozenset({
    "airav", "airavfix", "arzon", "arzon_iv", "dl_getchu", "fanza", "gyutto",
    "jav321", "jav321fix", "mgstage", "njav", "prestige",
})


def source_label(name: str) -> str:
    return _LEGACY.get(name, {}).get("label") or CRAWLER_LABELS.get(name) or name


def _kind(name: str, kind: str) -> str:
    if kind == "custom":
        return "custom"
    return "fix" if name.endswith("fix") or name == "jabusfix" else "built_in"


def source_supports_copy(path: Path) -> bool:
    """Read registrations without executing user code.

    Custom crawlers commonly assign ``movie.plot`` directly or through a
    ``setattr(movie, 'plot', ...)`` tuple/loop.  Both appear as an attribute or
    a string constant in the module AST.
    """
    try:
        tree = ast.parse(path.read_text(encoding="utf-8"))
    except (OSError, SyntaxError, UnicodeDecodeError):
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
        if not name or name in seen:
            continue
        seen.add(name)
        result.append(name)
    return result


def list_copy_sources(built_ins: dict[str, Path], custom: dict[str, Path],
                      disabled: Iterable[str]) -> list[dict]:
    """Return every selectable source plus unavailable entries with a reason."""
    disabled = set(disabled)
    entries: list[dict] = []
    seen: set[str] = set()

    def add(name: str, *, label: str, kind: str, available: bool,
            copy_capable: bool, reason: str = "") -> None:
        if name in seen:
            return
        seen.add(name)
        entries.append({
            "name": name, "label": label, "kind": kind,
            "available": available, "copy_capable": copy_capable, "reason": reason,
        })

    for name, details in _LEGACY.items():
        add(name, label=details["label"], kind=details["kind"], available=True,
            copy_capable=True)

    for name in built_ins:
        if name in custom:
            continue
        available = name not in disabled
        add(name, label=CRAWLER_LABELS.get(name, name), kind=_kind(name, "built_in"),
            available=available, copy_capable=name in _COPY_CAPABLE_BUILT_INS,
            reason="" if available else "已在资料来源中停用")

    for name, path in custom.items():
        add(name, label=CRAWLER_LABELS.get(name, name), kind="custom", available=True,
            copy_capable=source_supports_copy(path))

    for name in sorted(disabled):
        if name in built_ins and name not in custom:
            add(name, label=CRAWLER_LABELS.get(name, name), kind=_kind(name, "built_in"),
                available=False, copy_capable=name in _COPY_CAPABLE_BUILT_INS,
                reason="已在资料来源中停用")
    return entries
