"""容器内目录枚举（供「浏览容器路径」使用）。

安全边界：所有返回路径都必须是 root 之内解析后的真实路径。
"""
from __future__ import annotations

import os
from pathlib import Path

from .scrape_status import directory_scrape_summary, is_scraped


class PathBrowseError(RuntimeError):
    """浏览失败（消息可直接展示给用户）。"""


def _resolve_within(root: Path, target: Path) -> Path:
    resolved = target.resolve()
    try:
        resolved.relative_to(root)
    except ValueError as exc:
        raise PathBrowseError("路径超出可浏览范围") from exc
    return resolved


def browse_directory(root: Path | str, requested: str, video_extensions: set[str]) -> dict:
    """返回目录条目：文件夹 + 视频文件（含 size/mtime）。

    requested 是容器内绝对路径；返回的 path/parent 也都是容器内绝对路径。
    """
    root = Path(root).resolve()
    requested = str(requested or "/").strip() or "/"
    candidate = root if requested == "/" else (root / requested.lstrip("/"))
    try:
        current = _resolve_within(root, candidate)
    except OSError as exc:
        raise PathBrowseError("无法访问该路径：%s" % exc) from exc
    if not current.exists() or not current.is_dir():
        raise PathBrowseError("目录不存在或不可访问")

    try:
        children = sorted(current.iterdir(), key=lambda item: (not item.is_dir(), item.name.casefold()))
    except OSError as exc:
        raise PathBrowseError("无法读取目录：%s" % exc) from exc

    def display(resolved_path: Path) -> str:
        if resolved_path == root:
            return "/"
        return "/" + resolved_path.relative_to(root).as_posix()

    entries: list[dict] = []
    for item in children:
        try:
            resolved = _resolve_within(root, item)
        except (OSError, PathBrowseError):
            continue
        try:
            is_dir = resolved.is_dir()
        except OSError:
            continue
        if is_dir:
            scraped, unscraped = directory_scrape_summary(resolved, video_extensions)
            entries.append({"name": item.name, "path": display(resolved), "kind": "directory", "size": 0,
                            "mtime": _mtime(resolved), "scraped": scraped > 0, "unscraped": unscraped})
        elif resolved.is_file() and resolved.suffix.lower() in video_extensions:
            try:
                size = resolved.stat().st_size
            except OSError:
                size = 0
            entries.append({"name": item.name, "path": display(resolved), "kind": "file", "size": size,
                            "mtime": _mtime(resolved), "scraped": is_scraped(resolved)})

    parent = None
    if current != root:
        parent_path = current.parent
        parent = "/" if parent_path == root else display(parent_path)
    return {"path": display(current), "parent": parent, "entries": entries}


def _mtime(path: Path) -> int:
    try:
        return int(path.stat().st_mtime)
    except OSError:
        return 0
