"""Frame usability rule shared by the preview and the local-still extractors.

Deliberately free of FFmpeg setup: each generator keeps its own sampling
strategy, cache keys, batch size and hardware-decoder fallback, and only agrees
on which candidate image counts as a black or flat dark frame.
"""
from __future__ import annotations

from pathlib import Path

from PIL import Image, ImageStat

BLACK_MEAN = 12.0
BLACK_FLAT_MEAN = 28.0
FLAT_DEVIATION = 3.0


def black_frame(path: Path) -> bool:
    """True for black, near-black and flat dark frames; unreadable frames count as black."""
    try:
        with Image.open(path) as image:
            gray = image.convert('L')
    except (OSError, ValueError):
        return True
    stats = ImageStat.Stat(gray)
    mean = float(stats.mean[0]) if stats.mean else 0.0
    deviation = float(stats.stddev[0]) if stats.stddev else 0.0
    return mean <= BLACK_MEAN or (deviation <= FLAT_DEVIATION and mean <= BLACK_FLAT_MEAN)