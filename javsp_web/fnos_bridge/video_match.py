"""纯片库匹配：目录候选 → NFO 对应的正片；不做任何文件系统访问。"""
from __future__ import annotations

import os
from dataclasses import dataclass

from ..scrape_status import movie_file_key

EXACT = "exact"
SINGLE = "single"
AMBIGUOUS = "ambiguous"
MISSING = "missing"

AMBIGUOUS_REASON = "目录内有多部影片，无法确定此 NFO 的对应视频；请使用同名 NFO 或每部影片独立目录"


@dataclass(frozen=True)
class VideoMatch:
    """一个 NFO 的正片匹配结果；videos 已按文件名排序，跨枚举顺序稳定。"""

    kind: str
    videos: tuple[str, ...] = ()
    reason: str = ""

    @property
    def representative(self) -> str:
        return self.videos[0] if self.videos else ""


def _name(value) -> str:
    return os.path.basename(str(value))


def _stem(value) -> str:
    return os.path.splitext(_name(value))[0]


def match_video(base_name: str, candidates) -> VideoMatch:
    """按 NFO 基名（调用方已去掉扩展名的 stem）从候选里选正片。

    候选是 (路径或文件名, 是否真实文件)。调用方只去一次扩展名：这里不能再
    ``splitext``，否则 ``ABC-123.1080p`` 这样的多点 stem 会被剥成 ``ABC-123``，
    错选同目录的 ``ABC-123.mp4``。同名（忽略大小写）优先；否则只接受
    movie_file_key 唯一的整组候选，这样 CD1/CD2 等同片分段可共用一份 NFO。
    多部影片且无同名时不猜。
    """
    files = sorted(
        (str(name) for name, is_file in candidates if is_file),
        key=lambda item: (_name(item).casefold(), _name(item)),
    )
    if not files:
        return VideoMatch(MISSING, reason="目录内没有真实视频文件")
    base = _name(base_name).casefold()
    exact = [name for name in files if _stem(name).casefold() == base]
    if exact:
        return VideoMatch(EXACT, tuple(exact))
    if len({movie_file_key(name) for name in files}) == 1:
        return VideoMatch(SINGLE, tuple(files))
    return VideoMatch(AMBIGUOUS, reason=AMBIGUOUS_REASON)


def folder_mixed(candidates) -> bool:
    """目录里是否有不止一部影片；伪装成视频扩展名的目录不算。"""
    return len({movie_file_key(name) for name, is_file in candidates if is_file}) > 1