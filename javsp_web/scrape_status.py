"""NFO 对应关系和智能增量检查接口；保留资料有效标记供路径浏览使用。"""
from __future__ import annotations

import os
import re
import xml.etree.ElementTree as ET
from pathlib import Path

VIDEO_EXTENSIONS = {
    ".3gp", ".avi", ".f4v", ".flv", ".iso", ".m2ts", ".m4v", ".mkv", ".mov",
    ".mp4", ".mpeg", ".rm", ".rmvb", ".ts", ".vob", ".webm", ".wmv", ".strm", ".mpg",
}


def internal_media_path(path) -> bool:
    """Uncommitted/recovery evidence must never be scanned or synchronized as media."""
    return any(part.startswith(('.javsp-txn-','.javsp-backup-')) for part in Path(path).parts)


def movie_file_key(path: Path | str) -> str:
    """Conservatively group explicit CD/part suffixes, never strip movie IDs."""
    return re.sub(r'(?i)[ ._-]+(?:cd|part|pt|p)[ ._-]*\d+$', '', Path(path).stem).casefold()


def nfo_for_video(video: Path | str, files: list[Path] | None = None) -> Path | None:
    """返回该视频对应的已存在 NFO；没有则返回 None。

    优先同名 NFO。movie.nfo / 自定义命名仅在目录属于同一部影片时兜底，
    防止混合目录里一份 NFO 导致所有新影片被跳过。
    """
    path = Path(video)
    folder = path.parent
    try:
        exact = path.with_suffix('.nfo')
        if exact.is_file():
            return exact
        if files is None:
            files = [item for item in folder.iterdir() if item.is_file()]
    except OSError:
        return None
    nfos = sorted((item for item in files if item.suffix.lower() == '.nfo'), key=lambda item: item.name.casefold())
    for item in nfos:
        if item.stem.casefold() == path.stem.casefold():
            return item
    videos = [item for item in files if item.suffix.lower() in VIDEO_EXTENSIONS or item.suffix.lower() == path.suffix.lower()]
    if not videos or {movie_file_key(item) for item in videos} != {movie_file_key(path)}:
        return None
    return next((item for item in nfos if item.name.casefold() == 'movie.nfo'), nfos[0] if nfos else None)


def is_scraped(video: Path | str) -> bool:
    from .incremental import Inspector,identity
    try:
        nfo=nfo_for_video(video)
        if not nfo:return False
        meta=Inspector().metadata(nfo)
        expected=identity(Path(video).stem)
        return not(expected and meta['identity'] and expected!=meta['identity'])
    except (OSError,ValueError,ET.ParseError):
        # XML/permission errors are never proof of completed metadata.
        return False


def directory_scrape_summary(directory: Path | str, video_extensions: set[str] | None = None) -> tuple[int, int]:
    """返回目录直属视频的（已刮削数，未刮削数）。混合目录仍有未刮削视频时不会被隐藏。"""
    extensions = VIDEO_EXTENSIONS if video_extensions is None else video_extensions
    try:
        videos = [item for item in Path(directory).iterdir() if item.is_file() and item.suffix.casefold() in extensions]
    except OSError:
        return 0, 0
    scraped = sum(1 for item in videos if is_scraped(item))
    return scraped, len(videos) - scraped


def directory_scraped(directory: Path | str) -> bool:
    """目录里是否至少有一个 NFO（用于在路径浏览器里标记影片文件夹）。"""
    return directory_scrape_summary(directory)[0] > 0


def _video_files(target: Path) -> tuple[list[Path], str | None]:
    if target.is_file():
        return ([target], None) if target.suffix.lower() in VIDEO_EXTENSIONS else ([], "不是视频文件")
    if not target.is_dir():
        return [], "路径不存在"
    files: list[Path] = []
    try:
        for item in target.rglob("*"):
            if not internal_media_path(item) and item.suffix.lower() in VIDEO_EXTENSIONS and item.is_file():
                files.append(item)
    except OSError as exc:
        return [], "无法读取目录：%s" % exc
    files.sort(key=lambda item: str(item).lower())
    return files, None


def inspect(path: str | Path, input_files: list[str] | None = None, config: dict | None = None) -> dict:
    """扫描一个文件或目录，返回每个视频的刮削状态与汇总。"""
    target = Path(os.path.abspath(os.path.expanduser(str(path))))
    if input_files is None:
        files, error = _video_files(target)
    else:
        files=list(dict.fromkeys(Path(os.path.abspath(os.path.expanduser(p))) for p in input_files))
        if any(internal_media_path(p) or p.suffix.lower() not in VIDEO_EXTENSIONS or not p.is_file() for p in files):
            raise ValueError('所选文件不存在或不是支持的视频文件，请重新选择。')
        error=None
    from .incremental import Inspector
    from collections import Counter
    inspector=Inspector(config)
    items=[inspector.classify(video) for video in files]
    scraped = sum(1 for item in items if item["scraped"])
    return {
        "path": str(target),
        "is_dir": target.is_dir(),
        "error": error or "",
        "total": len(items),
        "scraped": scraped,
        "unscraped": len(items) - scraped,
        "items": items,
        "counts":dict(Counter(item['state'] for item in items)),
        "algorithm":"smart-incremental-v1",
    }
