"""Poster size: project standard 378 px wide, actual main-image height.

378 is the project's existing poster width (the legacy ``_t66y_poster`` target
and ``DefaultCropper`` for a 538-high fanart).  For ordinary sources the height
follows the real main image and the crop is right-aligned, never resized or
padded: 800×538 becomes 378×538, 1280×720 becomes 378×720.

The common DMM landscape 800×438 is the one exception.  It is centred on a
pure-black 800×538 canvas first (50 px top and bottom), then cropped exactly
like the standard 800×538 fanart (right-aligned 378×538).  No other size is
padded, stretched or forced to a fixed ratio.
"""
from __future__ import annotations

from PIL import Image

POSTER_WIDTH = 378
STANDARD_SIZE = (800, 538)
DMM_LANDSCAPE_SIZE = (800, 438)
PADDING_COLOR = (0, 0, 0)


def poster_policy() -> dict:
    return {'mode': 'A', 'kind': 'fixed_width', 'value': POSTER_WIDTH}


def poster_canvas_size(width: int, height: int) -> tuple[int, int]:
    """Return the editing canvas size; only the 800×438 DMM image grows."""
    width, height = max(1, int(width)), max(1, int(height))
    return STANDARD_SIZE if (width, height) == DMM_LANDSCAPE_SIZE else (width, height)


def prepare_poster(image: Image.Image) -> Image.Image:
    """Centre an 800×438 source on the 800×538 black canvas used for cropping.

    Every other size is returned unchanged so callers never stretch, crop or
    pad images outside this explicit DMM branch.
    """
    width, height = image.size
    if (width, height) != DMM_LANDSCAPE_SIZE:
        return image
    if image.mode != 'RGB':
        image = image.convert('RGB')
    canvas = Image.new('RGB', STANDARD_SIZE, PADDING_COLOR)
    canvas.paste(image, (0, (STANDARD_SIZE[1] - height) // 2))
    return canvas


def poster_size(width: int, height: int) -> tuple[int, int]:
    width, height = max(1, int(width)), max(1, int(height))
    canvas_width, canvas_height = poster_canvas_size(width, height)
    return min(canvas_width, POSTER_WIDTH), canvas_height


def crop_poster(image: Image.Image) -> Image.Image:
    source_width, source_height = image.size
    if source_width <= 0 or source_height <= 0:
        raise ValueError('横版主图尺寸无效')
    prepared = prepare_poster(image)
    source_width, source_height = prepared.size
    target_width = min(source_width, POSTER_WIDTH)
    left = source_width - target_width
    return prepared.crop((left, 0, left + target_width, source_height))
