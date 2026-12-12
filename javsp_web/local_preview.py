"""Build one film preview collage from a local video with FFmpeg.

Frames are sampled evenly across the title, avoiding the opening/closing
credits, black frames and near-duplicates.  The result is a fixed 5x8 JPEG
collage (1600x1440) so the frontend never has to deal with variable geometry.

Writable film folders get ``preview.jpg``; read-only or media-library films use
``data/preview-cache`` keyed by task id and the source file revision.  A preview
file that this module did not create is never overwritten.
"""
from __future__ import annotations

from dataclasses import dataclass
from functools import lru_cache
import hashlib
import json
import logging
import os
from pathlib import Path
import random
import re
import shutil
import subprocess
import tempfile
import threading
import time
import uuid

from PIL import Image, ImageDraw, ImageFont, ImageStat

from . import ffmpeg_hwaccel
from .artwork_validation import StillDuplicates
from .scrape_status import VIDEO_EXTENSIONS
from .storage import DATA_DIR
from .timeutils import now_iso

MAX_FRAMES = 40
# Default layout only. The collage is laid out from the requested column count,
# so 2x20, 4x10 or 5x8 all work; the frontend scales the image freely.
FRAME_COLUMNS = 4
FRAME_WIDTH = 320
FRAME_HEIGHT = 180
HEADER_HEIGHT = 132
COLLAGE_WIDTH = FRAME_COLUMNS * FRAME_WIDTH
COLLAGE_HEIGHT = HEADER_HEIGHT + ((MAX_FRAMES + FRAME_COLUMNS - 1) // FRAME_COLUMNS) * FRAME_HEIGHT
PREVIEW_NAME = 'preview.jpg'
JPEG_QUALITY = 85
MIN_SPACING_SECONDS = 2.0
# First attempts of neighbouring frames share one FFmpeg process; retries stay single.
_FRAME_BATCH = 8
FRAME_ATTEMPTS = 4
DEFAULT_BUDGET_SECONDS = 300.0
STATE_VERSION = 1
_CACHE_DIR_NAME = 'preview-cache'
_STATE_DIR_NAME = 'state'
_BLACK_MEAN = 12.0
_BLACK_FLAT_MEAN = 28.0
_CANVAS_COLOR = (18, 18, 18)
_HEADER_COLOR = (14, 14, 14)
_HEADER_TEXT = (238, 238, 238)
_HEADER_META = (185, 185, 185)
_FRAME_TEXT = (255, 255, 255)

_active: dict[str, threading.Thread] = {}
_active_lock = threading.RLock()
_task_locks: dict[str, threading.Lock] = {}
_task_locks_lock = threading.RLock()
# Each job runs dozens of FFmpeg seeks; keep the batch from starving scrapes.
_generation_slots = threading.Semaphore(max(1, min(4, os.cpu_count() or 2)))


class PreviewError(RuntimeError):
    """A user-facing reason why a preview cannot be generated."""


@dataclass
class PreviewResult:
    status: str
    frames_done: int
    frames_total: int
    path: str
    reused: bool = False
    error: str = ''
    columns: int = FRAME_COLUMNS


# ---------------------------------------------------------------------------
# Paths and records


def _cache_root() -> Path:
    return DATA_DIR / _CACHE_DIR_NAME


def _state_root() -> Path:
    return _cache_root() / _STATE_DIR_NAME


def _safe_id(task_id: str) -> str:
    name = re.sub(r'[^A-Za-z0-9_.-]+', '_', str(task_id or ''))[:80].strip('._') or 'task'
    return f'{name}-{hashlib.sha256(str(task_id).encode()).hexdigest()[:12]}'


def _state_path(task_id: str) -> Path:
    return _state_root() / f'{_safe_id(task_id)}.json'


def _load_state(task_id: str) -> dict:
    try:
        payload = json.loads(_state_path(task_id).read_text(encoding='utf-8'))
    except (OSError, ValueError):
        return {}
    if not isinstance(payload, dict) or int(payload.get('version') or 0) != STATE_VERSION:
        return {}
    return payload


def _write_state(task_id: str, payload: dict) -> None:
    folder = _state_root()
    folder.mkdir(parents=True, exist_ok=True)
    record = dict(payload)
    record.update(version=STATE_VERSION, task_id=str(task_id), updated_at=now_iso())
    target = _state_path(task_id)
    temporary = folder / (target.name + '.' + uuid.uuid4().hex + '.tmp')
    try:
        temporary.write_text(json.dumps(record, ensure_ascii=False, indent=2), encoding='utf-8')
        os.replace(temporary, target)
    finally:
        temporary.unlink(missing_ok=True)


def _source_record(video: Path) -> dict:
    stat = video.stat()
    return {'path': str(video), 'size': stat.st_size, 'mtime_ns': stat.st_mtime_ns}


def task_fingerprint(item: dict) -> str:
    """Task-side identity: a changed source/record invalidates a cached preview."""
    organizer = item.get('file_organizer') if isinstance(item.get('file_organizer'), dict) else {}
    progress = item.get('progress') if isinstance(item.get('progress'), dict) else {}
    output = progress.get('output') if isinstance(progress.get('output'), dict) else {}
    payload = {
        'id': str(item.get('id') or ''),
        'task_type': str(item.get('task_type') or ''),
        'input_directory': str(item.get('input_directory') or ''),
        'input_files': [str(path) for path in item.get('input_files') or [] if path],
        'organized_files': [str(path) for path in organizer.get('organized_files') or [] if path],
        'save_dir': str(output.get('save_dir') or item.get('save_dir') or ''),
    }
    return hashlib.sha256(json.dumps(payload, ensure_ascii=False, sort_keys=True).encode('utf-8')).hexdigest()[:32]


def _mapped_candidates(value) -> list[str]:
    text = str(value or '').strip()
    if not text:
        return []
    candidates = [text]
    try:
        from .media import _local_roots
        from .storage import list_path_mappings

        for root in _local_roots(text, list_path_mappings()):
            if root not in candidates:
                candidates.append(root)
    except (ImportError, OSError, ValueError):
        pass
    return candidates


def resolve_video(item: dict) -> Path | None:
    """Prefer the organized output video, then the original inputs, then media mappings."""
    if not isinstance(item, dict):
        return None
    organizer = item.get('file_organizer') if isinstance(item.get('file_organizer'), dict) else {}
    values: list[str] = []
    for value in (*(organizer.get('organized_files') or []),
                  *(item.get('input_files') or []),
                  item.get('input_directory'),
                  *(item.get('_video_paths') or [])):
        values.extend(_mapped_candidates(value))
    for value in dict.fromkeys(values):
        path = Path(value)
        try:
            if path.is_file() and path.suffix.lower() in VIDEO_EXTENSIONS:
                return path
        except OSError:
            continue
    return None


def _writable(folder: Path) -> bool:
    try:
        return folder.is_dir() and os.access(folder, os.W_OK)
    except OSError:
        return False


def _shared_folder(folder: Path) -> bool:
    """A folder holding several films must not share one preview.jpg (CD parts are one film)."""
    from .scrape_status import movie_file_key

    try:
        videos = [path for path in folder.iterdir()
                  if path.is_file() and path.suffix.lower() in VIDEO_EXTENSIONS]
    except OSError:
        return True
    return len({movie_file_key(path) for path in videos}) > 1


def preview_gap(video: Path | str, *, shared: bool | None = None,
                writable: bool | None = None, present: bool | None = None) -> dict:
    """Read-only completeness probe for the film's preview.jpg convention.

    A shared folder never counts one ``preview.jpg`` for several films, and a
    read-only folder falls back to the per-task cache exactly like generation.
    Callers that already enumerated the folder may pass both flags.
    """
    path = Path(video)
    folder = path.parent
    shared = _shared_folder(folder) if shared is None else shared
    writable = _writable(folder) if writable is None else writable
    target = folder / PREVIEW_NAME
    if present is None:
        present = False
        if not shared and target.is_file():
            try:
                from .incremental import valid_image

                present = valid_image(target)
            except (OSError, ValueError):
                present = False
    present = bool(present and not shared)
    if present:
        reason = ''
    elif shared:
        reason = '同目录多片，preview.jpg 不能共用，预览图按任务生成到本地缓存'
    elif not writable:
        reason = '目录只读，预览图生成到本地缓存'
    else:
        reason = '缺少 preview.jpg'
    return {'path': str(target), 'missing': not present, 'shared': shared,
            'readonly': not writable, 'reason': reason}


def output_directory(item: dict, video: Path | None = None) -> Path | None:
    """Return the film's writable output folder; media-library records always use the cache."""
    if str(item.get('id') or '').startswith('media-') or item.get('task_type') == 'media':
        return None
    progress = item.get('progress') if isinstance(item.get('progress'), dict) else {}
    output = progress.get('output') if isinstance(progress.get('output'), dict) else {}
    folders = [output.get('save_dir'), item.get('save_dir'), video.parent if video else None]
    for value in folders:
        if not value:
            continue
        folder = Path(str(value))
        if _writable(folder) and not _shared_folder(folder):
            return folder
    return None


def _cache_file(task_id: str, source: dict) -> Path:
    revision = hashlib.sha256(json.dumps(source, ensure_ascii=False, sort_keys=True).encode('utf-8')).hexdigest()[:16]
    return _cache_root() / f'{_safe_id(task_id)}-{revision}.jpg'


def _file_digest(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open('rb') as stream:
        for block in iter(lambda: stream.read(1024 * 1024), b''):
            digest.update(block)
    return digest.hexdigest()


def _owned(state: dict, target: Path) -> bool:
    """Only a file whose bytes still match our last write may be replaced."""
    if not state or state.get('owner') != 'generated' or str(state.get('target') or '') != str(target):
        return False
    expected = str(state.get('output_digest') or '')
    if not expected or not target.is_file():
        return False
    try:
        return _file_digest(target) == expected
    except OSError:
        return False


def _target_path(task_id: str, item: dict, video: Path, source: dict) -> Path:
    folder = output_directory(item, video)
    if folder is not None:
        target = folder / PREVIEW_NAME
        if not target.exists() or _owned(_load_state(task_id), target):
            return target
    return _cache_file(task_id, source)


# ---------------------------------------------------------------------------
# FFmpeg helpers


def _creation_flags() -> int:
    return getattr(subprocess, 'CREATE_NO_WINDOW', 0)


def _binary(name: str) -> str:
    path = shutil.which(name)
    if not path:
        raise PreviewError(f'未找到 {name}，请先安装 ffmpeg 后重试（Docker 镜像已内置）')
    return path


def _run(command: list[str], *, timeout: float) -> subprocess.CompletedProcess[bytes]:
    return subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                          timeout=max(1.0, timeout), creationflags=_creation_flags())


def _parse_rate(value: object) -> float:
    try:
        text = str(value or '').strip()
        if '/' in text:
            numerator, denominator = text.split('/', 1)
            return float(numerator) / float(denominator) if float(denominator) else 0.0
        return float(text)
    except (TypeError, ValueError, ZeroDivisionError):
        return 0.0


def _size_label(size: int) -> str:
    value = float(max(0, int(size)))
    for unit in ('B', 'KB', 'MB', 'GB', 'TB'):
        if value < 1024 or unit == 'TB':
            if unit == 'B':
                return f'{int(value)} B'
            return f'{value:.2f} {unit}' if unit in ('MB', 'GB') else f'{value:.1f} {unit}'
        value /= 1024


def _duration_label(seconds: float) -> str:
    total = max(0, int(round(seconds)))
    hours, remainder = divmod(total, 3600)
    minutes, secs = divmod(remainder, 60)
    return f'{hours:02d}:{minutes:02d}:{secs:02d}'


def _codec_label(value: object) -> str:
    text = str(value or '').strip()
    if not text:
        return '无'
    return {'h264': 'H.264', 'hevc': 'H.265', 'h265': 'H.265', 'mpeg4': 'MPEG-4',
            'aac': 'AAC', 'mp3': 'MP3', 'opus': 'Opus', 'flac': 'FLAC',
            'ac3': 'AC-3', 'eac3': 'E-AC-3', 'dts': 'DTS'}.get(text.lower(), text)


def video_metadata(video: Path, timeout: float = 20.0) -> tuple[dict, bool]:
    """Probe the header values rendered into the collage; returns (metadata, has_video)."""
    ffprobe = _binary('ffprobe')
    try:
        result = _run([ffprobe, '-v', 'error', '-show_entries',
                       'format=filename,size,duration:stream=codec_type,codec_name,width,height,r_frame_rate,avg_frame_rate,duration',
                       '-of', 'json', str(video)], timeout=timeout)
    except (OSError, subprocess.SubprocessError) as exc:
        raise PreviewError(f'无法读取视频信息：{exc}') from exc
    if result.returncode != 0:
        detail = result.stderr.decode('utf-8', 'replace').strip().splitlines()
        reason = detail[-1] if detail else '文件不可解码'
        raise PreviewError(f'无法读取视频信息：{reason}')
    try:
        payload = json.loads(result.stdout.decode('utf-8', 'replace') or '{}')
    except ValueError as exc:
        raise PreviewError('无法读取视频信息：FFprobe 返回内容无效') from exc
    streams = payload.get('streams') if isinstance(payload.get('streams'), list) else []
    streams = [stream for stream in streams if isinstance(stream, dict)]
    video_stream = next((stream for stream in streams if stream.get('codec_type') == 'video'), None)
    audio_stream = next((stream for stream in streams if stream.get('codec_type') == 'audio'), None)
    has_video = video_stream is not None
    try:
        duration = float((payload.get('format') or {}).get('duration') or 0)
    except (TypeError, ValueError):
        duration = 0.0
    if duration <= 0 and video_stream is not None:
        try:
            duration = float(video_stream.get('duration') or 0)
        except (TypeError, ValueError):
            duration = 0.0
    try:
        size = int((payload.get('format') or {}).get('size') or 0)
    except (TypeError, ValueError):
        size = 0
    if size <= 0:
        try:
            size = video.stat().st_size
        except OSError:
            size = 0
    width = int(video_stream.get('width') or 0) if video_stream else 0
    height = int(video_stream.get('height') or 0) if video_stream else 0
    frame_rate = _parse_rate((video_stream or {}).get('r_frame_rate') or (video_stream or {}).get('avg_frame_rate'))
    raw_name = str((payload.get('format') or {}).get('filename') or video.name)
    metadata = {
        'filename': re.split(r'[\\/]', raw_name)[-1] or video.name,
        'size': size,
        'size_label': _size_label(size),
        'width': width,
        'height': height,
        'resolution': f'{width}x{height}' if width and height else '未知',
        'frame_rate': round(frame_rate, 3),
        'fps_label': f'{frame_rate:.2f}'.rstrip('0').rstrip('.') if frame_rate > 0 else '未知',
        'video_codec': _codec_label((video_stream or {}).get('codec_name')),
        'audio_codec': _codec_label((audio_stream or {}).get('codec_name')),
        'duration': round(duration, 3),
        'duration_label': _duration_label(duration),
    }
    return metadata, has_video


def _extract_frames(video: Path, frames: list[tuple[float, Path]], *, timeout: float) -> list[bool]:
    ffmpeg = _binary('ffmpeg')
    video_filter = (f'scale={FRAME_WIDTH}:{FRAME_HEIGHT}:force_original_aspect_ratio=decrease,'
                    f'pad={FRAME_WIDTH}:{FRAME_HEIGHT}:(ow-iw)/2:(oh-ih)/2:color=black')
    return ffmpeg_hwaccel.extract_frames(ffmpeg, video, frames, video_filter, timeout=timeout)


def _extract_frame(video: Path, timestamp: float, target: Path, *, timeout: float) -> bool:
    ffmpeg = _binary('ffmpeg')
    video_filter = (f'scale={FRAME_WIDTH}:{FRAME_HEIGHT}:force_original_aspect_ratio=decrease,'
                    f'pad={FRAME_WIDTH}:{FRAME_HEIGHT}:(ow-iw)/2:(oh-ih)/2:color=black')
    return ffmpeg_hwaccel.extract_frame(ffmpeg, video, timestamp, target, video_filter,
                                        timeout=timeout)


def _accept_frame(candidate: Path, timestamp: float, seen, accepted: list) -> bool:
    """Keep a frame only when it is not black and not a near duplicate of a kept one."""
    if _black_frame(candidate):
        candidate.unlink(missing_ok=True)
        return False
    try:
        distinct = seen.add(candidate)
    except OSError:
        distinct = False
    if not distinct:
        candidate.unlink(missing_ok=True)
        return False
    accepted.append((candidate, timestamp))
    return True


def _black_frame(path: Path) -> bool:
    try:
        with Image.open(path) as image:
            gray = image.convert('L')
    except (OSError, ValueError):
        return True
    stats = ImageStat.Stat(gray)
    mean = float(stats.mean[0]) if stats.mean else 0.0
    deviation = float(stats.stddev[0]) if stats.stddev else 0.0
    return mean <= _BLACK_MEAN or (deviation <= 3.0 and mean <= _BLACK_FLAT_MEAN)


# ---------------------------------------------------------------------------
# Sampling and composition


def frame_total(duration: float) -> int:
    """Long films get 40 frames; short ones only as many as their duration allows."""
    if duration <= 0:
        return 1
    margin = max(2.0, min(60.0, duration * 0.05))
    effective = duration - margin * 2
    if effective <= 0:
        margin = duration * 0.1
        effective = duration - margin * 2
    if effective <= 0:
        return 1
    return max(1, min(MAX_FRAMES, int(effective // MIN_SPACING_SECONDS)))


def _range(duration: float) -> tuple[float, float]:
    margin = max(2.0, min(60.0, duration * 0.05))
    start, end = margin, duration - margin
    if end <= start:
        start, end = duration * 0.1, duration * 0.9
    if end <= start:
        start, end = 0.0, max(0.1, duration)
    return start, end


def _pick_points(start: float, end: float, index: int, total: int,
                 rng: random.Random) -> list[float]:
    width = (end - start) / max(1, total)
    left, right = start + index * width, start + (index + 1) * width
    inset = min(width * 0.2, 1.0)
    low, high = left + inset, right - inset
    if high <= low:
        low, high = left, right
    if high <= low:
        return [low]
    return [rng.uniform(low, high) for _ in range(FRAME_ATTEMPTS)]


_FONT_CANDIDATES = (
    '/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc',
    '/usr/share/fonts/opentype/noto/NotoSansCJK-Bold.ttc',
    '/usr/share/fonts/truetype/noto/NotoSansCJK-Regular.ttc',
    '/usr/share/fonts/truetype/noto/NotoSansCJK-Bold.ttc',
    '/usr/share/fonts/truetype/wqy/wqy-zenhei.ttc',
    '/usr/share/fonts/truetype/wqy/wqy-microhei.ttc',
    '/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf',
    'C:/Windows/Fonts/msyh.ttc',
    'C:/Windows/Fonts/msyhbd.ttc',
    'C:/Windows/Fonts/simhei.ttf',
    'C:/Windows/Fonts/arial.ttf',
)


@lru_cache(maxsize=16)
def _font(size: int) -> ImageFont.ImageFont:
    """CJK-capable font when the image has one; the built-in bitmap font otherwise."""
    for candidate in _FONT_CANDIDATES:
        try:
            return ImageFont.truetype(candidate, size)
        except (OSError, ValueError):
            continue
    return ImageFont.load_default()


def _ellipsize(draw: ImageDraw.ImageDraw, text: str, font, width: int) -> str:
    if draw.textlength(text, font=font) <= width:
        return text
    suffix = '…'
    low, high = 0, len(text)
    while low < high:
        middle = (low + high + 1) // 2
        if draw.textlength(text[:middle] + suffix, font=font) <= width:
            low = middle
        else:
            high = middle - 1
    return text[:low] + suffix


def _timestamp(seconds: float) -> str:
    return _duration_label(seconds)


def _draw_header(draw: ImageDraw.ImageDraw, metadata: dict, width: int = COLLAGE_WIDTH) -> None:
    margin = 20
    title_font = _font(26)
    meta_font = _font(20)
    title = _ellipsize(draw, '档案名称: ' + str(metadata.get('filename') or '未知文件'), title_font,
                       width - margin * 2)
    draw.text((margin, 12), title, font=title_font, fill=_HEADER_TEXT)
    line_one = (f"档案大小: {metadata.get('size_label') or '未知'}    "
                f"解析度: {metadata.get('resolution') or '未知'}    "
                f"帧率: {metadata.get('fps_label') or '未知'} fps")
    line_two = (f"视频编码: {metadata.get('video_codec') or '未知'}    "
                f"音频编码: {metadata.get('audio_codec') or '未知'}    "
                f"时间长度: {metadata.get('duration_label') or '00:00:00'}")
    draw.text((margin, 52), _ellipsize(draw, line_one, meta_font, width - margin * 2),
              font=meta_font, fill=_HEADER_META)
    draw.text((margin, 84), _ellipsize(draw, line_two, meta_font, width - margin * 2),
              font=meta_font, fill=_HEADER_META)


def _draw_timestamp(draw: ImageDraw.ImageDraw, x: int, y: int, timestamp: float) -> None:
    font = _font(19)
    label = _timestamp(timestamp)
    bbox = draw.textbbox((0, 0), label, font=font, stroke_width=2)
    width, height = bbox[2] - bbox[0], bbox[3] - bbox[1]
    draw.text((x + FRAME_WIDTH - 7 - width, y + FRAME_HEIGHT - 7 - height), label,
              font=font, fill=_FRAME_TEXT, stroke_width=2, stroke_fill=(0, 0, 0))


def collage_size(columns: int = FRAME_COLUMNS, frame_count: int = MAX_FRAMES) -> tuple[int, int, int, int]:
    """(width, height, columns, rows) for one collage; layout follows the frame count."""
    columns = max(1, min(MAX_FRAMES, int(columns)))
    frame_count = max(1, min(MAX_FRAMES, int(frame_count)))
    rows = (frame_count + columns - 1) // columns
    return columns * FRAME_WIDTH, HEADER_HEIGHT + rows * FRAME_HEIGHT, columns, rows


def _compose(frames: list[tuple[Path, float]], metadata: dict, target: Path,
             columns: int = FRAME_COLUMNS) -> None:
    width, height, columns, _ = collage_size(columns, len(frames) or 1)
    canvas = Image.new('RGB', (width, height), _CANVAS_COLOR)
    draw = ImageDraw.Draw(canvas)
    draw.rectangle((0, 0, width, HEADER_HEIGHT), fill=_HEADER_COLOR)
    _draw_header(draw, metadata, width)
    for index, (path, timestamp) in enumerate(frames[:MAX_FRAMES]):
        x, y = (index % columns) * FRAME_WIDTH, HEADER_HEIGHT + (index // columns) * FRAME_HEIGHT
        with Image.open(path) as image:
            picture = image.convert('RGB')
            if picture.size != (FRAME_WIDTH, FRAME_HEIGHT):
                picture = picture.resize((FRAME_WIDTH, FRAME_HEIGHT), Image.Resampling.LANCZOS)
            canvas.paste(picture, (x, y))
        _draw_timestamp(draw, x, y, timestamp)
    target.parent.mkdir(parents=True, exist_ok=True)
    temporary = target.parent / (target.name + '.' + uuid.uuid4().hex + '.tmp')
    try:
        canvas.save(temporary, 'JPEG', quality=JPEG_QUALITY, optimize=True)
        if temporary.stat().st_size <= 0:
            raise PreviewError('预览图写入失败：JPEG 为空')
        os.replace(temporary, target)
    finally:
        temporary.unlink(missing_ok=True)


# ---------------------------------------------------------------------------
# State / public status


def _state_current(state: dict, item: dict, video: Path | None) -> bool:
    if not state or int(state.get('version') or 0) != STATE_VERSION:
        return False
    if video is None:
        return False
    try:
        source = _source_record(video)
    except OSError:
        return False
    if source != state.get('source'):
        return False
    if task_fingerprint(item) != state.get('task_fingerprint'):
        return False
    target = Path(str(state.get('target') or ''))
    return bool(target) and target.is_file()


def _manual_preview(item: dict, video: Path | None, state: dict) -> Path | None:
    """A pre-existing preview.jpg the module does not own is served but never replaced."""
    folder = output_directory(item, video)
    if folder is None:
        return None
    target = folder / PREVIEW_NAME
    if target.is_file() and not _owned(state, target):
        return target
    return None


def public_status(task_id: str, item: dict | None = None) -> dict:
    """Contract status for one task; validates that a stored preview is still current."""
    state = _load_state(task_id)
    frames_done = int(state.get('frames_done') or 0)
    frames_total = int(state.get('frames_total') or 0)
    error = str(state.get('error') or '')
    stage = str(state.get('stage') or '')
    status = str(state.get('status') or 'pending')
    try:
        columns = max(1, min(MAX_FRAMES, int(state.get('columns') or FRAME_COLUMNS)))
    except (TypeError, ValueError):
        columns = FRAME_COLUMNS
    video = resolve_video(item) if isinstance(item, dict) else None
    # A manual preview.jpg must not mask a regeneration that is replacing it;
    # while a job is active the sidecar state is the only status source.
    active_job = bool(state) and str(state.get('status') or '') in {'pending', 'running'}
    if not active_job and isinstance(item, dict) and _manual_preview(item, video, state) is not None:
        return {'status': 'done', 'frames_done': 0, 'frames_total': 0, 'columns': columns,
                'error': '', 'stage': 'done'}
    if status == 'done' and isinstance(item, dict) and _state_current(state, item, video):
        return {'status': 'done', 'frames_done': frames_done, 'frames_total': frames_total,
                'columns': columns, 'error': error, 'stage': stage or 'done'}
    if status == 'done' or (state and status not in {'pending', 'running', 'failed'}):
        # A stale or unreadable record is not a running job; the UI must offer
        # generation instead of polling a "pending" state forever.
        return {'status': 'missing', 'frames_done': 0, 'frames_total': 0, 'columns': columns,
                'error': '', 'stage': 'missing'}
    if not state:
        return {'status': 'missing', 'frames_done': 0, 'frames_total': 0, 'columns': columns,
                'error': '', 'stage': 'missing'}
    return {'status': status, 'frames_done': frames_done, 'frames_total': frames_total,
            'columns': columns, 'error': error, 'stage': stage}


def preview_path(task_id: str, item: dict) -> Path | None:
    """Current servable preview, or None when it has never been generated."""
    state = _load_state(task_id)
    video = resolve_video(item)
    if _state_current(state, item, video):
        return Path(str(state['target']))
    return _manual_preview(item, video, state)


def decorate(item: dict) -> dict:
    """Attach the contract fields to one task-detail response."""
    try:
        status = public_status(str(item.get('id') or ''), item)
    except Exception:  # A preview sidecar must never break a task detail read.
        logging.exception('读取预览图状态失败')
        status = {'status': 'missing', 'frames_done': 0, 'frames_total': 0,
                  'columns': FRAME_COLUMNS, 'error': '', 'stage': 'missing'}
    item.update(preview_status=status['status'], frames_done=status['frames_done'],
                frames_total=status['frames_total'], preview_columns=status.get('columns') or FRAME_COLUMNS,
                preview_error=status.get('error') or '', preview_stage=status.get('stage') or '')
    return item


# ---------------------------------------------------------------------------
# Generation


def _task_lock(task_id: str) -> threading.Lock:
    with _task_locks_lock:
        return _task_locks.setdefault(task_id, threading.Lock())


def _resolve_item(task_id: str) -> dict | None:
    try:
        if task_id.startswith('media-'):
            from .media import catalog_task

            return catalog_task(task_id)
        from .tasks import get_task

        item = get_task(task_id)
        if item is None:
            from .task_store import catalog_detail

            item = catalog_detail(task_id)
        return item
    except Exception:
        logging.exception('无法解析预览图任务 %s', task_id)
        return None


def _seed(task_id: str, source: dict) -> int:
    digest = hashlib.sha256((task_id + json.dumps(source, sort_keys=True)).encode('utf-8')).hexdigest()
    return int(digest[:16], 16)


def _record_failure(task_id: str, message: str, *, source: dict | None = None,
                    fingerprint: str = '', target: Path | None = None) -> None:
    state = _load_state(task_id)
    record = {
        'status': 'failed', 'stage': 'failed', 'error': message,
        'frames_done': int(state.get('frames_done') or 0),
        'frames_total': int(state.get('frames_total') or 0),
        'source': source or state.get('source') or {},
        'task_fingerprint': fingerprint or state.get('task_fingerprint') or '',
        'target': str(target or state.get('target') or ''),
        'owner': state.get('owner') or ('generated' if target else ''),
        'output_digest': state.get('output_digest') or '',
    }
    _write_state(task_id, record)


def generate(task_id: str, item: dict | None = None, *, force: bool = False,
             log=None, budget: float = DEFAULT_BUDGET_SECONDS,
             rng: random.Random | None = None,
             columns: int | None = None) -> PreviewResult:
    """Generate one collage. ``force`` rebuilds even when a current preview exists."""
    task_id = str(task_id)
    item = item or _resolve_item(task_id)
    if not isinstance(item, dict):
        raise PreviewError('任务不存在或已失效')
    columns = max(1, min(MAX_FRAMES, int(columns or FRAME_COLUMNS)))
    log = log or (lambda _message: None)
    with _task_lock(task_id):
        video = resolve_video(item)
        if video is None:
            message = '未找到可用的本地视频文件，请确认影片未移走且当前环境可以访问该目录'
            _record_failure(task_id, message)
            raise PreviewError(message)
        try:
            source = _source_record(video)
        except OSError as exc:
            message = f'无法读取视频文件：{exc}'
            _record_failure(task_id, message)
            raise PreviewError(message) from exc
        fingerprint = task_fingerprint(item)
        state = _load_state(task_id)
        if not force and _state_current(state, item, video):
            target = Path(str(state['target']))
            return PreviewResult(status='done', frames_done=int(state.get('frames_done') or 0),
                                 frames_total=int(state.get('frames_total') or 0),
                                 path=str(target), reused=True)
        target = _target_path(task_id, item, video, source)
        _write_state(task_id, {
            'status': 'running', 'stage': 'probe', 'error': '',
            'frames_done': 0, 'frames_total': 0,
            'source': source, 'task_fingerprint': fingerprint, 'columns': columns,
            'target': str(target), 'owner': 'generated',
            'output_digest': state.get('output_digest') or '', 'started_at': now_iso(),
        })
        try:
            metadata, has_video = video_metadata(video)
            if not has_video:
                raise PreviewError('视频不含画面轨道，无法生成预览图')
            duration = float(metadata.get('duration') or 0)
            if duration <= 0:
                raise PreviewError('无法读取视频时长，文件可能尚未下载完成或不可解码')
            total = frame_total(duration)
            start, end = _range(duration)
            _write_state(task_id, {
                'status': 'running', 'stage': 'extract', 'error': '',
                'frames_done': 0, 'frames_total': total,
                'source': source, 'task_fingerprint': fingerprint, 'metadata': metadata,
                'columns': columns,
                'target': str(target), 'owner': 'generated', 'started_at': state.get('started_at') or now_iso(),
            })
            log(f'正在生成影片预览图：0/{total} 帧')
            rng = rng or random.Random(_seed(task_id, source))
            folder = _cache_root() / 'tmp'
            folder.mkdir(parents=True, exist_ok=True)
            temp = Path(tempfile.mkdtemp(prefix='.preview-', dir=folder))
            deadline = time.monotonic() + max(10.0, budget)
            seen = StillDuplicates()
            accepted: list[tuple[Path, float]] = []
            skipped = 0
            points = [_pick_points(start, end, index, total, rng) for index in range(total)]
            expired = False
            try:
                for first in range(0, total, _FRAME_BATCH):
                    if time.monotonic() >= deadline:
                        log('影片预览图：抽帧耗时超限，已保留已生成的画面')
                        break
                    chunk = list(range(first, min(first + _FRAME_BATCH, total)))
                    remaining = min(20.0, deadline - time.monotonic())
                    batch = [(points[index][0], temp / f'{index + 1:03d}-0.jpg') for index in chunk]
                    settled = _extract_frames(video, batch, timeout=remaining) if remaining > 1.0 else [False] * len(chunk)
                    for index, done in zip(chunk, settled):
                        if time.monotonic() >= deadline:
                            log('影片预览图：抽帧耗时超限，已保留已生成的画面')
                            expired = True
                            break
                        picked = False
                        candidate = temp / f'{index + 1:03d}-0.jpg'
                        if done and _accept_frame(candidate, points[index][0], seen, accepted):
                            picked = True
                        else:
                            for attempt, timestamp in enumerate(points[index][1:], start=1):
                                remaining = min(20.0, deadline - time.monotonic())
                                if remaining <= 1.0:
                                    break
                                candidate = temp / f'{index + 1:03d}-{attempt}.jpg'
                                if not _extract_frame(video, timestamp, candidate, timeout=remaining):
                                    continue
                                if _accept_frame(candidate, timestamp, seen, accepted):
                                    picked = True
                                    break
                        if not picked:
                            skipped += 1
                        _write_state(task_id, {
                            'status': 'running', 'stage': 'extract', 'error': '',
                            'frames_done': len(accepted), 'frames_total': total,
                            'source': source, 'task_fingerprint': fingerprint, 'metadata': metadata,
                            'columns': columns,
                            'target': str(target), 'owner': 'generated', 'started_at': now_iso(),
                        })
                        if len(accepted) and len(accepted) % 10 == 0:
                            log(f'正在生成影片预览图：{len(accepted)}/{total} 帧')
                    if expired:
                        break
                if not accepted:
                    raise PreviewError('未能从视频中提取有效画面（可能全黑、近似重复或无法解码）')
                _write_state(task_id, {
                    'status': 'running', 'stage': 'compose', 'error': '',
                    'frames_done': len(accepted), 'frames_total': total,
                    'source': source, 'task_fingerprint': fingerprint, 'metadata': metadata,
                    'columns': columns,
                    'target': str(target), 'owner': 'generated', 'started_at': now_iso(),
                })
                _compose(accepted, metadata, target, columns)
            finally:
                shutil.rmtree(temp, ignore_errors=True)
        except PreviewError as exc:
            _record_failure(task_id, str(exc), source=source, fingerprint=fingerprint, target=target)
            log(f'影片预览图生成失败：{exc}')
            raise
        except Exception as exc:  # noqa: BLE001
            message = f'影片预览图生成失败：{exc}'
            _record_failure(task_id, message, source=source, fingerprint=fingerprint, target=target)
            log(message)
            raise PreviewError(message) from exc
        _write_state(task_id, {
            'status': 'done', 'stage': 'done', 'error': '',
            'frames_done': len(accepted), 'frames_total': total,
            'source': source, 'task_fingerprint': fingerprint, 'metadata': metadata,
            'columns': columns,
            'target': str(target), 'owner': 'generated',
            'output_digest': _file_digest(target),
            'started_at': state.get('started_at') or now_iso(), 'finished_at': now_iso(),
        })
        log(f'影片预览图已生成：{len(accepted)}/{total} 帧' + (f'，{skipped} 段跳过' if skipped else ''))
        return PreviewResult(status='done', frames_done=len(accepted), frames_total=total,
                             path=str(target), columns=columns)


def _background(task_id: str, item: dict, force: bool, log, columns: int) -> None:
    current = threading.current_thread()
    try:
        with _generation_slots:
            generate(task_id, item, force=force, log=log, columns=columns)
    except PreviewError as exc:
        log(f'影片预览图生成失败：{exc}')
    except Exception:  # The scrape result must never depend on the preview.
        logging.exception('影片预览图生成失败')
    finally:
        with _active_lock:
            if _active.get(task_id) is current:
                _active.pop(task_id, None)


def queue(task_id: str, item: dict | None = None, *, force: bool = True, log=None,
          columns: int | None = None) -> bool:
    """Queue one generation per task; concurrent requests join the running one."""
    task_id = str(task_id)
    log = log or (lambda _message: None)
    item = item if isinstance(item, dict) else _resolve_item(task_id)
    if not isinstance(item, dict):
        return False
    with _active_lock:
        running = _active.get(task_id)
        if running is not None and running.is_alive():
            return False
        state = _load_state(task_id)
        columns = max(1, min(MAX_FRAMES, int(columns or state.get('columns') or FRAME_COLUMNS)))
        _write_state(task_id, {
            'status': 'pending', 'stage': 'queued', 'error': '',
            'frames_done': 0, 'frames_total': 0, 'columns': columns,
            'source': state.get('source') or {},
            'task_fingerprint': task_fingerprint(item),
            'target': state.get('target') or '',
            'owner': state.get('owner') or '',
            'output_digest': state.get('output_digest') or '',
        })
        thread = threading.Thread(target=_background, args=(task_id, item, force, log, columns),
                                  name=f'preview-{task_id}', daemon=True)
        _active[task_id] = thread
        thread.start()
        return True


# ---------------------------------------------------------------------------
# Restart recovery


def _recover_one(state_path: Path) -> None:
    try:
        state = json.loads(state_path.read_text(encoding='utf-8'))
    except (OSError, ValueError):
        return
    if not isinstance(state, dict) or int(state.get('version') or 0) != STATE_VERSION:
        return
    if state.get('status') not in {'pending', 'running'}:
        return
    task_id = str(state.get('task_id') or '')
    if not task_id:
        return
    item = _resolve_item(task_id)
    if not isinstance(item, dict):
        _record_failure(task_id, '服务重启后无法找到该影片，请重新生成预览图')
        return
    video = resolve_video(item)
    if video is not None and _state_current(state, item, video):
        _write_state(task_id, {**state, 'status': 'done', 'stage': 'done', 'error': ''})
        return
    queue(task_id, item, force=False, log=lambda message: logging.info(message))


def start_recovery() -> None:
    """Resume preview jobs interrupted by a service restart."""
    def run() -> None:
        root = _state_root()
        try:
            entries = sorted(root.glob('*.json'))
        except OSError:
            return
        for entry in entries:
            try:
                _recover_one(entry)
            except Exception:
                logging.exception('恢复影片预览图任务失败：%s', entry.name)

    threading.Thread(target=run, name='preview-recovery', daemon=True).start()
