"""Private conditional image responses and bounded-size cover/fanart derivatives."""
import hashlib
import os
from collections.abc import Mapping
from pathlib import Path
import threading
import uuid

from fastapi.responses import FileResponse, Response
from PIL import Image, ImageOps

from .storage import DATA_DIR

# Per-derivative single flight; generation no longer serialises the whole filmstrip.
_flights: "dict[str, threading.Event]" = {}
_flights_lock = threading.Lock()
_prune_lock = threading.Lock()

# The only widths the API accepts: poster covers keep their 360x540 box, while
# wide fanart and stills use explicit viewport/DPR tiers so cached derivatives
# stay bounded and cannot be requested at arbitrary sizes.
DERIVATIVE_WIDTHS = frozenset({320, 480, 768, 1280})
_COVER_BOX = (360, 540)
_MAX_SOURCE_PIXELS = 60_000_000
_CACHE_MAX_FILES = 4096
_CACHE_MAX_BYTES = 512 * 1024 * 1024


def _derivative_box(thumbnail: bool, width: int | None, portrait: bool = False) -> tuple[int, int] | None:
    if width is not None:
        if width not in DERIVATIVE_WIDTHS:
            raise ValueError('unsupported derivative width')
        if portrait:
            # Portrait posters (/cover with width) keep the requested width as
            # the output width by allowing a taller box; a square box shrinks a
            # 7:10 cover to 0.7x the requested width.
            return width, width * 3 // 2
        # A square box bounds both dimensions while keeping the requested width
        # as the ceiling for landscape fanart and stills.
        return width, width
    return _COVER_BOX if thumbnail else None


def _cache_key(path: Path, width: int | None, resolved: str | None = None,
               version: str = '') -> str:
    key = hashlib.sha256((resolved or str(path.resolve())).encode()).hexdigest()
    if version:
        # A browser cache-busting token also keys the derivative, so two
        # versions of the same path never share a thumbnail file.
        key += '-' + hashlib.sha256(version.encode()).hexdigest()[:16]
    return f'{key}-{width}' if width is not None else key


def _write_marker(folder: Path, marker: Path, revision: str) -> None:
    temp = folder / (marker.name + '.' + uuid.uuid4().hex + '.tmp')
    try:
        temp.write_text(revision, encoding='ascii')
        os.replace(temp, marker)
    finally:
        temp.unlink(missing_ok=True)


def _flight(key: str) -> tuple[threading.Event, bool]:
    """Return the event for a derivative and whether this caller owns its generation."""
    with _flights_lock:
        event = _flights.get(key)
        if event is not None:
            return event, False
        event = _flights[key] = threading.Event()
        return event, True


def _finish_flight(key: str, event: threading.Event) -> None:
    with _flights_lock:
        if _flights.get(key) is event:
            _flights.pop(key, None)
    event.set()


def _prune(folder: Path, keep: Path) -> None:
    """Drop the oldest derivatives once the on-disk cache exceeds its budget."""
    entries: list[tuple[float, int, Path]] = []
    for item in folder.glob('*.jpg'):
        try:
            stat = item.stat()
        except OSError:
            continue
        entries.append((stat.st_mtime, stat.st_size, item))
    count, total = len(entries), sum(size for _, size, _ in entries)
    if count <= _CACHE_MAX_FILES and total <= _CACHE_MAX_BYTES:
        return
    for _, size, item in sorted(entries):
        if count <= _CACHE_MAX_FILES and total <= _CACHE_MAX_BYTES:
            break
        if item == keep:
            continue
        try:
            item.unlink()
        except OSError:
            continue
        item.with_suffix('.revision').unlink(missing_ok=True)
        count -= 1
        total -= size


def _write_derivative(source: Path, target: Path, marker: Path, revision: str,
                      box: tuple[int, int]) -> bool:
    """Write one JPEG derivative atomically. False means the source is too large to process."""
    folder = target.parent
    width, height = box
    temp = folder / (target.stem + '.' + uuid.uuid4().hex + '.tmp')
    try:
        with Image.open(source) as original:
            if original.width * original.height > _MAX_SOURCE_PIXELS:
                return False
            image = ImageOps.exif_transpose(original)
            image.thumbnail((width, height))
            image.convert('RGB').save(temp, 'JPEG', quality=82, optimize=True)
        os.replace(temp, target)
        _write_marker(folder, marker, revision)
        with _prune_lock:
            _prune(folder, target)
        return True
    except (OSError, ValueError, Image.DecompressionBombError):
        return False
    finally:
        temp.unlink(missing_ok=True)


def invalidate_derivatives(path: Path) -> None:
    """Drop cached thumbnail/derivative entries after the source image changed."""
    folder = DATA_DIR / 'thumbnails'
    base = _cache_key(Path(path), None)
    # Versioned derivatives (and the pre-version layout) all share this base;
    # removing them together prevents old thumbnails from accumulating.
    for item in folder.glob(base + '*'):
        item.unlink(missing_ok=True)


def image_response(path: Path, request, thumbnail: bool = False, width: int | None = None,
                   portrait: bool = False):
    stat = path.stat()
    resolved = str(path.resolve())
    box = _derivative_box(thumbnail, width, portrait)
    spec = f'w{width}' if width is not None else str(thumbnail)
    params = getattr(request, 'query_params', None)
    version = str(params.get('v') or '') if isinstance(params, Mapping) else ''
    # The caller's artwork version changes whenever the task that owns this
    # image is re-scraped or edited. It must participate in the ETag and the
    # derivative key: a replacement can preserve name, byte size and mtime.
    revision = hashlib.sha256(
        f'{resolved}:{stat.st_mtime_ns}:{stat.st_size}:{spec}:{version}'.encode()).hexdigest()
    etag = '"' + revision + '"'
    headers = {'Cache-Control': 'private, no-cache', 'ETag': etag}
    if etag in request.headers.get('if-none-match', '').split(', ') or request.headers.get('if-none-match') == '*':
        return Response(status_code=304, headers=headers)
    if box is not None:
        folder = DATA_DIR / 'thumbnails'
        key = _cache_key(path, width, resolved, version)
        target = folder / (key + '.jpg')
        marker = folder / (key + '.revision')
        folder.mkdir(parents=True, exist_ok=True)

        def cached() -> bool:
            if not target.exists():
                return False
            try:
                current = marker.read_text(encoding='ascii') if marker.exists() else None
            except (OSError, UnicodeDecodeError):
                current = None
            return current == revision

        if not cached():
            event, owner = _flight(key)
            if not owner:
                # Another request is generating this exact derivative; share its result.
                event.wait(timeout=8.0)
            if owner or not cached():
                try:
                    if not cached() and not _write_derivative(path, target, marker, revision, box):
                        return FileResponse(path, headers=headers)
                finally:
                    if owner:
                        _finish_flight(key, event)
        # Reading the small derivative avoids a concurrent replacement during response streaming.
        return Response(target.read_bytes(), media_type='image/jpeg', headers=headers)
    return FileResponse(path, headers=headers)
