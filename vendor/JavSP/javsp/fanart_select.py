"""Choose a real landscape fanart source instead of a wide poster crop.

The scraper receives several cover URLs from different sites.  Their file names
say little about geometry, so candidates are downloaded once, measured and
scored.  The policy is generic: a 3:2 landscape is preferred, other landscape
ratios are accepted with a non-standard marker, and portrait crops, avatars or
1.75+ wide covers never become standard fanart.  Nothing here resizes pixels.
"""
from __future__ import annotations

import hashlib
import re
from pathlib import Path
from urllib.parse import urlsplit

from PIL import Image, ImageOps

IDEAL_RATIO = 3 / 2
TARGET_RATIO_MIN = 1.45
TARGET_RATIO_MAX = 1.55
MIN_LANDSCAPE_RATIO = 1.2
MAX_STANDARD_RATIO = 1.75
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


def source_rank(url: str) -> int:
    """Higher is tried earlier; DMM package art is the canonical wide fanart."""
    return {
        'dmm_package': 80,
        'dmm': 50,
        'metadata_site': 25,
        'other': 20,
        'javdb': 5,
    }[source_kind(url)]


def geometry(width: int, height: int) -> dict:
    ratio = width / height
    area = width * height
    preferred_ratio = TARGET_RATIO_MIN <= ratio <= TARGET_RATIO_MAX
    usable = (width >= MIN_USEFUL_WIDTH and height >= MIN_USEFUL_HEIGHT
              and width >= MIN_SOURCE_SIDE and height >= MIN_SOURCE_SIDE and area >= 160 * 90)
    accepted = usable and MIN_LANDSCAPE_RATIO <= ratio <= MAX_STANDARD_RATIO
    insufficient = width < MIN_USEFUL_WIDTH or height < MIN_USEFUL_HEIGHT
    reasons = []
    if ratio < MIN_LANDSCAPE_RATIO:
        reasons.append(f'比例 {ratio:.2f} 不是横版')
    elif ratio > MAX_STANDARD_RATIO:
        reasons.append(f'比例 {ratio:.2f} 高于标准横版上限 {MAX_STANDARD_RATIO:.2f}')
    if not usable:
        reasons.append(f'分辨率 {width}×{height} 过低或接近缩略图')
    elif insufficient:
        reasons.append(f'源图尺寸不足（{width}×{height}），保留原始像素不放大')
    return {
        'ratio': ratio,
        'preferred': bool(preferred_ratio and usable),
        'accepted': bool(accepted),
        'insufficient': bool(insufficient),
        'nonstandard': bool(not (preferred_ratio and usable)),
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
    kind = source_kind(url)
    area = width * height
    score = source_rank(url)
    score += min(45, round(area / 20000))
    score -= round(abs(shape['ratio'] - IDEAL_RATIO) * 40)
    if not shape['preferred']:
        score -= 12
    if not shape['accepted']:
        score -= 120
    if shape['insufficient']:
        score -= 25
    return {
        'url': str(url),
        'path': str(path),
        'width': width,
        'height': height,
        'ratio': round(shape['ratio'], 4),
        'kind': kind,
        'preferred': shape['preferred'],
        'standard': shape['accepted'],
        'accepted': shape['accepted'],
        'insufficient': shape['insufficient'],
        'nonstandard': shape['nonstandard'],
        'reason': shape['reason'],
        'score': score,
        'order': order,
    }


def choose(candidates: list[dict]) -> dict | None:
    """Prefer 3:2 landscape, then other usable landscape, then any fallback."""
    values = [value for value in candidates if value]
    if not values:
        return None
    groups = (
        [value for value in values if value.get('preferred')],
        [value for value in values if value.get('accepted')],
        [value for value in values if value.get('ratio', 0) >= MIN_LANDSCAPE_RATIO],
        values,
    )
    pool = next((group for group in groups if group), values)
    return max(pool, key=lambda value: (
        value.get('score', 0), value.get('width', 0) * value.get('height', 0), -value.get('order', 0),
    ))


def ordered_urls(urls) -> list[str]:
    """Deduplicate while moving DMM package art ahead of poster-like covers."""
    seen = set()
    values = []
    for url in urls:
        if not url or url in seen:
            continue
        seen.add(url)
        values.append(str(url))
    return sorted(values, key=lambda url: -source_rank(url))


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
