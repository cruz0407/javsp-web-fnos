"""Turn a wide fanart source into a 2:3 poster without rotating it.

A landscape package cover must be cropped, never rotated into a portrait: a
rotated cover shows sideways artwork and is not a valid poster.  DMM package
art puts the main subject on the right, so that source is anchored right; all
other landscapes are centre-cropped.  Portrait sources are centre-cropped to
2:3 as well, so the poster slot always has the same aspect ratio.
"""
from __future__ import annotations

from PIL import Image

COVER_RATIO = 2 / 3


def crop_poster(image: Image.Image, *, source: str | None = None, align: str | None = None) -> Image.Image:
    width, height = image.size
    if width <= 0 or height <= 0:
        raise ValueError('横版主图尺寸无效')
    if width / height >= 1.2:
        target_width = min(width, max(1, round(height * COVER_RATIO)))
        target_height = height
        if align is None:
            from javsp.fanart_select import source_kind

            align = 'right' if source_kind(source or '') == 'dmm_package' else 'center'
        left = width - target_width if align == 'right' else (width - target_width) // 2
        top = 0
    else:
        target_width = width
        target_height = min(height, max(1, round(width / COVER_RATIO)))
        left = 0
        top = (height - target_height) // 2
    return image.crop((left, top, left + target_width, top + target_height))
