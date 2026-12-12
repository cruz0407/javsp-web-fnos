"""Crop a poster from the primary artwork without imposing an aspect ratio.

The project's existing poster width is 378 px (the default cropper produced
378×538 from a 538 px tall fanart).  Keep that width and use the source's full
height, so an 800×438 source becomes 378×438 and an 800×538 source becomes
378×538.  The crop is right-aligned, matching the existing cropper and the
common package-art subject position.  Never resize or pad.
"""
from __future__ import annotations

from PIL import Image

POSTER_WIDTH = 378


def crop_poster(image: Image.Image, *, width: int = POSTER_WIDTH) -> Image.Image:
    source_width, source_height = image.size
    if source_width <= 0 or source_height <= 0:
        raise ValueError('横版主图尺寸无效')
    target_width = max(1, min(source_width, int(width)))
    left = source_width - target_width
    return image.crop((left, 0, left + target_width, source_height))
