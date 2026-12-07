"""Update only plot fields in an existing Kodi/Emby NFO.

The normal scrape owns title/originaltitle. This helper is shared by the manual
copy editor and the fnOS incremental plot backfill so both write the same way.
"""
from __future__ import annotations

import xml.etree.ElementTree as ET
from pathlib import Path


def replace_text(root: ET.Element, tag: str, value: str) -> None:
    """Set one text tag, keeping the first node and dropping duplicates."""
    matches = list(root.findall(tag))
    if value:
        target = matches[0] if matches else ET.SubElement(root, tag)
        target.text = value
        for extra in matches[1:]:
            root.remove(extra)
    else:
        for match in matches:
            root.remove(match)


def write_copy_nfo(path, values: dict[str, str], dvdid: str = "") -> Path:
    """Write plot/originalplot and leave every other NFO field untouched.

    Creates a minimal movie NFO when the target is missing or unreadable; callers
    that must preserve an existing NFO should check first.
    """
    target = Path(path)
    target.parent.mkdir(parents=True, exist_ok=True)
    try:
        tree = ET.parse(target)
        root = tree.getroot()
        if root.tag != "movie":
            raise ValueError("NFO 根节点不是 movie")
    except (OSError, ET.ParseError, ValueError):
        root = ET.Element("movie")
        tree = ET.ElementTree(root)
        if dvdid:
            ET.SubElement(root, "uniqueid", {"type": "num", "default": "true"}).text = dvdid
    for tag in ("plot", "originalplot"):
        if tag in values:
            replace_text(root, tag, str(values[tag]))
    ET.indent(tree, space="  ")
    temporary = target.with_suffix(target.suffix + ".tmp")
    tree.write(temporary, encoding="utf-8", xml_declaration=True)
    temporary.replace(target)
    return target
