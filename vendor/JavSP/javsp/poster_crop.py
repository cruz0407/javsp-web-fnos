"""Poster size: project standard 378 px wide, actual main-image height.

378 is the project's existing poster width (the legacy ``_t66y_poster`` target
and ``DefaultCropper`` for a 538-high fanart).  Height follows the real main
image, so 800×438 becomes 378×438 and 800×538 becomes 378×538.  The crop is
right-aligned and never resized or padded.
"""
from __future__ import annotations

from PIL import Image

POSTER_WIDTH = 378


def poster_policy() -> dict:
    return {'mode': 'A', 'kind': 'fixed_width', 'value': POSTER_WIDTH}


def poster_size(width: int, height: int) -> tuple[int, int]:
    width, height = max(1, int(width)), max(1, int(height))
    return min(width, POSTER_WIDTH), height


def crop_poster(image: Image.Image) -> Image.Image:
    source_width, source_height = image.size
    if source_width <= 0 or source_height <= 0:
        raise ValueError('横版主图尺寸无效')
    target_width = min(source_width, POSTER_WIDTH)
    left = source_width - target_width
    return image.crop((left, 0, left + target_width, source_height))
