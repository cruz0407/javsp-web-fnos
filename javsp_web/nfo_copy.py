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

    Creates a minimal movie NFO only when the target does not exist.  An
    existing file that cannot be read/parsed or is not a movie root is left
    byte-for-byte untouched and a ``ValueError`` is raised so callers report
    ``nfo_error`` instead of silently replacing the old metadata.
    """
    target = Path(path)
    target.parent.mkdir(parents=True, exist_ok=True)
    try:
        tree = ET.parse(target)
    except FileNotFoundError:
        root = ET.Element("movie")
        tree = ET.ElementTree(root)
        if dvdid:
            ET.SubElement(root, "uniqueid", {"type": "num", "default": "true"}).text = dvdid
    except (OSError, ET.ParseError) as exc:
        raise ValueError("NFO 已存在但无法读取或解析，已保留原文件") from exc
    else:
        root = tree.getroot()
        if root.tag != "movie":
            raise ValueError("NFO 根节点不是 movie，已保留原文件")
    for tag in ("plot", "originalplot"):
        if tag in values:
            replace_text(root, tag, str(values[tag]))
    ET.indent(tree, space="  ")
    temporary = target.with_suffix(target.suffix + ".tmp")
    tree.write(temporary, encoding="utf-8", xml_declaration=True)
    temporary.replace(target)
    return target
