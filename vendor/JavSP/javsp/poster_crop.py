"""Poster size: project standard 378 px wide, actual main-image height.

378 is the project's existing poster width (the legacy ``_t66y_poster`` target
and ``DefaultCropper`` for a 538-high fanart).  For ordinary sources the height
follows the real main image and the crop is right-aligned, never resized or
padded: 800×538 becomes 378×538, 1280×720 becomes 378×720.

Short landscape sources (width >= 800 and height < 538) use the standard
800×538 canvas instead: the original pixels are centred without scaling
(vertical black padding; a centred 800 px horizontal window when wider than
800), then the standard right-aligned 378×538 crop is applied.  This is a
size/shape rule only; no title or film ID participates.  Sources at or above
538 high, narrower than 800, and already-standard 800×538 are unchanged.
"""
from __future__ import annotations

from PIL import Image

POSTER_WIDTH = 378
STANDARD_SIZE = (800, 538)
MIN_LANDSCAPE_WIDTH = STANDARD_SIZE[0]
MAX_LANDSCAPE_HEIGHT = STANDARD_SIZE[1]  # exclusive
PADDING_COLOR = (0, 0, 0)


def poster_policy() -> dict:
    return {'mode': 'A', 'kind': 'fixed_width', 'value': POSTER_WIDTH}


def poster_pad_required(width: int, height: int) -> bool:
    """True for short landscape images that fit the standard canvas rule.

    The predicate is deliberately numeric: at least 800 px wide and shorter
    than the standard 538 px height.  Standard 800×538, tall/portrait and
    narrow sources never enter the branch.
    """
    return int(width) >= MIN_LANDSCAPE_WIDTH and int(height) < MAX_LANDSCAPE_HEIGHT


def poster_canvas_size(width: int, height: int) -> tuple[int, int]:
    """Return the editing canvas size for a source image."""
    width, height = max(1, int(width)), max(1, int(height))
    return STANDARD_SIZE if poster_pad_required(width, height) else (width, height)


def prepare_poster(image: Image.Image) -> Image.Image:
    """Place a short landscape source on the 800×538 black canvas.

    Widths above 800 are downscaled proportionally to 800 wide; the whole
    frame is kept (no left/right crop) and never stretched.  The resized or
    original 800-wide image is centred vertically with black padding.  All
    other sizes are returned unchanged, so the function is idempotent for its
    own 800×538 output.
    """
    width, height = image.size
    if not poster_pad_required(width, height):
        return image
    if image.mode != 'RGB':
        image = image.convert('RGB')
    if width > STANDARD_SIZE[0]:
        scaled_height = max(1, (height * STANDARD_SIZE[0] + width // 2) // width)
        image = image.resize((STANDARD_SIZE[0], scaled_height), Image.Resampling.LANCZOS)
        width, height = image.size
    canvas = Image.new('RGB', STANDARD_SIZE, PADDING_COLOR)
    canvas.paste(image, ((STANDARD_SIZE[0] - width) // 2,
                         (STANDARD_SIZE[1] - height) // 2))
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
