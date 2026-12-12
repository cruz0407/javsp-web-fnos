"""Choose the primary wide artwork and report its real geometry.

Different sites return different aspect ratios.  The primary cover is the image
the metadata source actually serves; it must win even when another site offers
a taller or larger replacement.  Candidates are only rejected when they are too
small to be useful or are not landscape at all.  No ratio is treated as
"standard", and nothing here resizes pixels.
"""
from __future__ import annotations

import hashlib
import re
from pathlib import Path
from urllib.parse import urlsplit

from PIL import Image, ImageOps

MIN_USEFUL_WIDTH = 640
MIN_USEFUL_HEIGHT = 360
MIN_SOURCE_SIDE = 120
MAX_PROBES = 8

_PACKAGE_SUFFIX = re.compile(r'pl\.(?:jpe?g|png|webp)$', re.IGNORECASE)


def source_kind(url: str) -> str:
    """Classify a cover URL by the site that produced it."""
    parts = urlsplit(str(url or ''))
    host = (parts.hostname or '').lower()
    path = parts.path.lower()
    if host in {'pics.dmm.co.jp', 'pics.dmm.com'} or host.endswith('.dmm.co.jp') or host.endswith('.dmm.com'):
        if _PACKAGE_SUFFIX.search(path):
            return 'dmm_package'
        return 'dmm'
    if 'jdbstatic' in host or 'javdb' in host:
        return 'javdb'
    if any(name in host for name in ('javbus', 'jav321', 'avsox', 'javlib', 'airav')):
        return 'metadata_site'
    return 'other'


def geometry(width: int, height: int) -> dict:
    ratio = width / height
    area = width * height
    usable = (width >= MIN_USEFUL_WIDTH and height >= MIN_USEFUL_HEIGHT
              and width >= MIN_SOURCE_SIDE and height >= MIN_SOURCE_SIDE and area >= 160 * 90)
    accepted = usable and width > height
    insufficient = width < MIN_USEFUL_WIDTH or height < MIN_USEFUL_HEIGHT
    reasons = []
    if width <= height:
        reasons.append(f'比例 {ratio:.2f} 不是横版')
    if not usable:
        reasons.append(f'分辨率 {width}×{height} 过低或接近缩略图')
    elif insufficient:
        reasons.append(f'源图尺寸不足（{width}×{height}），保留原始像素不放大')
    return {
        'ratio': ratio,
        'preferred': bool(accepted),
        'accepted': bool(accepted),
        'insufficient': bool(insufficient),
        'nonstandard': bool(not accepted),
        'reason': '；'.join(reasons),
    }


def probe(url: str, path: Path | str, *, order: int = 0) -> dict:
    """Measure one downloaded candidate and return its selection metadata."""
    path = Path(path)
    with Image.open(path) as source:
        image = ImageOps.exif_transpose(source)
        width, height = image.size
    height = max(1, int(height))
    width = max(1, int(width))
    shape = geometry(width, height)
    return {
        'url': str(url),
        'path': str(path),
        'width': width,
        'height': height,
        'ratio': round(shape['ratio'], 4),
        'kind': source_kind(url),
        'preferred': shape['preferred'],
        'standard': shape['accepted'],
        'accepted': shape['accepted'],
        'insufficient': shape['insufficient'],
        'nonstandard': shape['nonstandard'],
        'reason': shape['reason'],
        'score': width * height,
        'order': order,
    }


def choose(candidates: list[dict]) -> dict | None:
    """Keep the first usable landscape in source order.

    Source order is the metadata source's own preference; later candidates
    must not replace a valid primary image merely because they have a different
    aspect ratio.  Tiny or portrait candidates are skipped when possible.
    """
    values = sorted((value for value in candidates if value), key=lambda value: value.get('order', 0))
    if not values:
        return None
    return next((value for value in values if value.get('accepted')), values[0])


def ordered_urls(urls) -> list[str]:
    """Deduplicate while preserving the metadata source's candidate order."""
    seen = set()
    values = []
    for url in urls:
        if not url or url in seen:
            continue
        seen.add(url)
        values.append(str(url))
    return values


def short_hash(path: Path | str) -> str:
    digest = hashlib.sha256()
    with Path(path).open('rb') as stream:
        for chunk in iter(lambda: stream.read(256 * 1024), b''):
            digest.update(chunk)
    return digest.hexdigest()[:12]


def describe(url: str | None, path: Path | str, *, manual: bool = False) -> dict:
    """Public task metadata for the fanart actually written to disk."""
    value = probe(str(url or ''), path)
    value.pop('path', None)
    value.pop('score', None)
    value.pop('order', None)
    value['sha12'] = short_hash(path)
    value['manual'] = bool(manual)
    if manual:
        value['kind'] = 'manual'
        value['standard'] = True
        value['accepted'] = True
    return value
