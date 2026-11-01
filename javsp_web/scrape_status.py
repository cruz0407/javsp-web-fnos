"""判定影片是否已经刮削过（以磁盘上的 NFO 为准）。"""
from __future__ import annotations

import os
from pathlib import Path

VIDEO_EXTENSIONS = {
    ".3gp", ".avi", ".f4v", ".flv", ".iso", ".m2ts", ".m4v", ".mkv", ".mov",
    ".mp4", ".mpeg", ".rm", ".rmvb", ".ts", ".vob", ".webm", ".wmv", ".strm", ".mpg",
}


def nfo_for_video(video: Path | str) -> Path | None:
    """返回该视频对应的已存在 NFO；没有则返回 None。

    优先同目录 `movie.nfo`、与视频同名的 `.nfo`，最后尝试目录内任意 `.nfo`
    （JavSP 的 nfo.basename_pattern 可配置，所以兜底扫一次）。
    """
    path = Path(video)
    folder = path.parent
    candidates = [folder / "movie.nfo", path.with_suffix(".nfo")]
    for candidate in candidates:
        try:
            if candidate.is_file():
                return candidate
        except OSError:
            continue
    try:
        others = sorted(
            (item for item in folder.glob("*.nfo") if item.is_file()),
            key=lambda item: item.name.lower(),
        )
    except OSError:
        others = []
    return others[0] if others else None


def is_scraped(video: Path | str) -> bool:
    return nfo_for_video(video) is not None


def directory_scraped(directory: Path | str) -> bool:
    """目录里是否至少有一个 NFO（用于在路径浏览器里标记影片文件夹）。"""
    try:
        return any(item.is_file() for item in Path(directory).glob("*.nfo"))
    except OSError:
        return False


def _video_files(target: Path) -> tuple[list[Path], str | None]:
    if target.is_file():
        return ([target], None) if target.suffix.lower() in VIDEO_EXTENSIONS else ([], "不是视频文件")
    if not target.is_dir():
        return [], "路径不存在"
    files: list[Path] = []
    try:
        for item in target.rglob("*"):
            if item.suffix.lower() in VIDEO_EXTENSIONS and item.is_file():
                files.append(item)
    except OSError as exc:
        return [], "无法读取目录：%s" % exc
    files.sort(key=lambda item: str(item).lower())
    return files, None


def inspect(path: str | Path) -> dict:
    """扫描一个文件或目录，返回每个视频的刮削状态与汇总。"""
    target = Path(os.path.abspath(os.path.expanduser(str(path))))
    files, error = _video_files(target)
    items = []
    for video in files:
        nfo = nfo_for_video(video)
        items.append({"name": video.name, "path": str(video), "scraped": nfo is not None, "nfo": str(nfo) if nfo else ""})
    scraped = sum(1 for item in items if item["scraped"])
    return {
        "path": str(target),
        "is_dir": target.is_dir(),
        "error": error or "",
        "total": len(items),
        "scraped": scraped,
        "unscraped": len(items) - scraped,
        "items": items,
    }
