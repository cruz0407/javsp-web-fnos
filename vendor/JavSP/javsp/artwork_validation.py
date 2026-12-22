"""Shared artwork checks, independent of crawler configuration and the web app."""
import re
from functools import lru_cache
from hashlib import file_digest
import threading
from pathlib import Path
from urllib.parse import unquote, urljoin, urlsplit, urlunsplit

from PIL import Image, ImageChops, ImageOps, ImageStat


class PlaceholderImageError(ValueError):
    pass


# 16x16 luminance reference of DMM's generic NOW PRINTING image (90x122).
# Match the known artwork, never merely a small size or a flat/bright image.
_DMM_REFERENCE = bytes.fromhex(
    'fffffffffffffffffffffffffffffffffff1e4e6e5e4e4e4e5e6e5e5e5e5f8ffffe8dadcdcdfdfdfdedbdcdcdcdaf2ffffe9dcdce4f5f2f3f3e3dcdddfdcf3ffffe9dddde6f4f2f2f3eeeae0dfddf3ffffebdfe0e8f5f3f3f3f3f6e9dfdff4ffffece1e2eaf5f4f4f4f4f4ebe1e1f5ffffeee5e5edf5f4f4f4f3f4eee5e4f6ffffefe7e8edf0f0efefeff0ede8e7f6fffff2eaebecefefefefefefedebeaf8fffff4edeeeee6e6e4e5e5e5edeeedf9fffff5f3f4f7d8cbd1d8c7d3f7f4f2fafffff8e2e2e2e8e4e5e3e8e4e8e2ecfcfffffad8dbd0ddd3dadfddd5d6d2e3fefefffdfefefdfcfefdfdfcfefefdfcfeffffffffffffffffffffffffffffffffff'
)


def _placeholder_url(url):
    path = unquote(urlsplit(str(url)).path).lower()
    return bool(re.search(r'(?:^|/)(?:now[_-]?printing|no[_-]?image|image[_-]not[_-]found)(?:[./_-]|$)', path))


def candidate_url(url, base_url=None):
    if not isinstance(url, str) or not url.strip():
        return None
    url = urljoin(base_url, url.strip()) if base_url else url.strip()
    if _placeholder_url(url):
        return None
    parts = urlsplit(url)
    if parts.scheme in ('http', 'https'):
        scheme = 'https' if parts.hostname in ('pics.dmm.co.jp', 'pics.dmm.com') else parts.scheme
        return urlunsplit((scheme, parts.netloc, re.sub('/+', '/', parts.path), parts.query, ''))
    return url  # Local mirrors are supported by the core downloader.


def check_response_artwork(response, original_url):
    urls = [original_url, getattr(response, 'url', '')]
    urls.extend(getattr(item, 'url', '') for item in (getattr(response, 'history', None) or []))
    if any(_placeholder_url(url) for url in urls):
        raise PlaceholderImageError('图片源返回占位图（NOW PRINTING / 无图片），未保存')
    content_type = response.headers.get('Content-Type', '')
    if isinstance(content_type, str):
        kind = content_type.partition(';')[0].strip().lower()
        if kind and kind != 'application/octet-stream' and not kind.startswith('image/'):
            raise ValueError('图片地址返回了非图片内容')


def _known_placeholder(image):
    if abs(image.width / image.height - 90 / 122) > 0.015:
        return False
    sample = image.convert('L').resize((16, 16), Image.Resampling.LANCZOS).tobytes()
    return sum(abs(a - b) for a, b in zip(sample, _DMM_REFERENCE)) / 256 <= 2.5


def validate_image(path, *, min_side=1):
    with Image.open(path) as image:
        image.verify()
    with Image.open(path) as image:
        if image.width * image.height > 64_000_000:
            raise ValueError('图片超过 6400 万像素')
        if min(image.size) < min_side:
            raise ValueError('图片尺寸过小')
        image.load()
        if _known_placeholder(image):
            raise PlaceholderImageError('图片内容为占位图（NOW PRINTING），未作为有效图片使用')


def valid_artwork(path):
    try:
        validate_image(path)
    except (OSError, ValueError, SyntaxError, Image.DecompressionBombError):
        return False
    return True


@lru_cache(maxsize=2048)
def _cached_placeholder(path, size, mtime_ns, ctime_ns):
    try:
        validate_image(path)
    except PlaceholderImageError:
        return True
    except (OSError, ValueError, SyntaxError, Image.DecompressionBombError):
        pass
    return False


def is_placeholder(path):
    """Ignore only recognized placeholders; don't change unrelated legacy files."""
    try:
        path = Path(path)
        stat = path.stat()
        return _cached_placeholder(str(path.resolve()), stat.st_size, stat.st_mtime_ns, stat.st_ctime_ns)
    except OSError:
        return False


@lru_cache(maxsize=512)
def _still_signature(path, size, mtime_ns, ctime_ns):
    with path.open('rb') as stream:
        digest = file_digest(stream, 'sha256').digest()
        stream.seek(0)
        try:
            with Image.open(stream) as image:
                if image.width * image.height <= 64_000_000:
                    image = ImageOps.exif_transpose(image)
                    aspect = image.width / image.height
                    thumbnail = image.convert('RGB').resize((32, 32), Image.Resampling.LANCZOS)
                    return digest, aspect, thumbnail
        except (OSError, ValueError, SyntaxError, Image.DecompressionBombError):
            pass
    return digest, 0, None


def still_signature(path):
    """Digest, aspect and 32px thumbnail of one still (cached per file state)."""
    path = Path(path)
    stat = path.stat()
    return _still_signature(path, stat.st_size, stat.st_mtime_ns, stat.st_ctime_ns)


class StillDuplicates:
    def __init__(self):
        self.digests = set()
        self.samples = []
        # Bounded still downloads run add() concurrently. The CPU signature
        # (decode + 32px thumbnail) is computed outside the lock; only the
        # digest/sample decision mutates state under it, so the gallery verdict
        # stays deterministic while image feature work overlaps across workers.
        self._lock = threading.Lock()

    def add(self, path):
        """Return true when the file is distinct within this gallery."""
        path = Path(path)
        digest, aspect, thumbnail = still_signature(path)
        with self._lock:
            if digest in self.digests:
                return False
            self.digests.add(digest)
            if thumbnail is not None:
                for ratio, previous in self.samples:
                    if abs(ratio - aspect) > 0.01 * max(ratio, aspect):
                        continue
                    difference = ImageChops.difference(previous, thumbnail)
                    if max(ImageStat.Stat(difference).rms) <= 3 and max(hi for _, hi in difference.getextrema()) <= 24:
                        return False
                self.samples.append((aspect, thumbnail))
            return True
