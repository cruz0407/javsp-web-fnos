"""Extract still frames from a local FC2 video without touching downloaded artwork.

Generated files live beside the downloaded stills in ``extrafanart`` but under a
reserved ``fc2local-NNN.jpg`` namespace.  A manifest records the source video
and generated names, so repeating the same request is a no-op instead of
appending another duplicate batch.
"""
from __future__ import annotations

from dataclasses import dataclass
import json
import logging
import os
from pathlib import Path
import random
import re
import shutil
import tempfile
import threading
import time
from typing import Callable

from . import ffmpeg_hwaccel
from .artwork_validation import StillDuplicates
from .frame_quality import black_frame
from .media_release import release_and_log as release_media_pages
from .scrape_status import VIDEO_EXTENSIONS

DEFAULT_COUNT = 8
MAX_COUNT = 24
MIN_DURATION_SECONDS = 30.0
NAME_PREFIX = 'fc2local-'
NAME_PATTERN = re.compile(r'^fc2local-(\d{3,})\.(?:jpe?g|png|webp)$', re.IGNORECASE)
MANIFEST_NAME = '.fc2-local-stills.json'
MANIFEST_VERSION = 1
FRAME_ATTEMPTS = 4
DEFAULT_BUDGET_SECONDS = 240.0
_FC2_PATTERN = re.compile(r'FC2[-_ ]*(?:PPV[-_ ]*)?(\d{5,9})', re.IGNORECASE)
_gallery_locks: dict[str, threading.Lock] = {}
_gallery_locks_lock = threading.Lock()
# One job runs eight decoders inside a single FFmpeg process; two films at a
# time keeps that batch from starving scrapes and preview generation.
_generation_slots = threading.Semaphore(max(1, min(2, (os.cpu_count() or 2) // 2)))


class LocalStillsError(RuntimeError):
    """A user-facing reason why local stills cannot be generated."""


@dataclass
class LocalStillsResult:
    generated: int
    reused: bool
    folder: str
    total: int
    skipped: int = 0
    message: str = ''


def normalize_fc2(value: object) -> str | None:
    """Return the canonical FC2-<number> identifier for an FC2 value."""
    match = _FC2_PATTERN.search(str(value or ''))
    return 'FC2-' + match[1] if match else None


def is_fc2(value: object) -> bool:
    return normalize_fc2(value) is not None


def task_fc2_code(task: dict) -> str | None:
    """Identify FC2 from scraped metadata, never from an arbitrary log line."""
    if not isinstance(task, dict):
        return None
    progress = task.get('progress') if isinstance(task.get('progress'), dict) else {}
    metadata = progress.get('metadata') if isinstance(progress.get('metadata'), dict) else {}
    override = task.get('metadata_override') if isinstance(task.get('metadata_override'), dict) else {}
    for value in (metadata.get('dvdid'), override.get('dvdid'), task.get('title'), task.get('name'),
                  task.get('file_name'), Path(str(task.get('input_directory') or '')).name,
                  *(Path(str(path)).name for path in task.get('input_files') or ())):
        code = normalize_fc2(value)
        if code:
            return code
    return None


def settings(task: dict) -> tuple[bool, int]:
    """Read the per-task preset switch; absent or invalid values keep the old behavior."""
    config_path = Path(str(task.get('config_path') or ''))
    if not config_path.is_file():
        return False, DEFAULT_COUNT
    try:
        import yaml

        config = yaml.safe_load(config_path.read_text(encoding='utf-8')) or {}
        summarizer = config.get('summarizer') if isinstance(config, dict) else None
        section = (summarizer.get('fc2_stills') if isinstance(summarizer, dict) else None) or {}
    except (OSError, ValueError, AttributeError, TypeError):
        return False, DEFAULT_COUNT
    if not isinstance(section, dict):
        return False, DEFAULT_COUNT
    enabled = section.get('enabled') is True
    try:
        count = int(section.get('count', DEFAULT_COUNT))
    except (TypeError, ValueError):
        count = DEFAULT_COUNT
    return enabled, min(MAX_COUNT, max(1, count))


def _binary(name: str) -> str:
    path = shutil.which(name)
    if not path:
        raise LocalStillsError('未找到 FFmpeg，请先安装 ffmpeg 后重试（Docker 镜像已内置）')
    return path


def _probe(video: Path, timeout: float = 20.0) -> tuple[float, bool]:
    """Return (duration seconds, has a video stream); shared with the preview probe."""
    ffprobe = _binary('ffprobe')
    try:
        text = ffmpeg_hwaccel.probe_text(video, ffprobe, timeout=timeout)
    except ffmpeg_hwaccel.ProbeError as exc:
        raise LocalStillsError(str(exc)) from exc
    try:
        payload = json.loads(text or '{}')
    except ValueError as exc:
        raise LocalStillsError('无法读取视频信息：FFprobe 返回内容无效') from exc
    streams = payload.get('streams') if isinstance(payload.get('streams'), list) else []
    has_video = any(stream.get('codec_type') == 'video' for stream in streams if isinstance(stream, dict))
    try:
        duration = float((payload.get('format') or {}).get('duration') or 0)
    except (TypeError, ValueError):
        duration = 0.0
    return duration, has_video


def _task_output_dir(task: dict) -> Path | None:
    output = task.get('image_output') if isinstance(task.get('image_output'), dict) else {}
    progress = task.get('progress') if isinstance(task.get('progress'), dict) else {}
    progress_output = progress.get('output') if isinstance(progress.get('output'), dict) else {}
    for value in (output.get('save_dir'), progress_output.get('save_dir')):
        folder = str(value or '').strip()
        if folder and Path(folder).is_dir():
            return Path(folder)
    return None


def resolve_video(task: dict) -> Path | None:
    """Prefer the organized output video, then the original input file."""
    organizer = task.get('file_organizer') if isinstance(task.get('file_organizer'), dict) else {}
    candidates = [*(organizer.get('organized_files') or []), *(task.get('input_files') or [])]
    input_directory = str(task.get('input_directory') or '').strip()
    if input_directory:
        candidates.append(input_directory)
    for value in candidates:
        path = Path(str(value or ''))
        if path.is_file() and path.suffix.lower() in VIDEO_EXTENSIONS:
            return path
    return None


def stills_folder(task: dict) -> Path:
    folder = _task_output_dir(task)
    if folder is None:
        video = resolve_video(task)
        folder = video.parent if video else None
    if folder is None:
        raise LocalStillsError('未找到本地影片目录，无法保存剧照')
    return folder / 'extrafanart'


def _image_files(folder: Path) -> list[Path]:
    if not folder.is_dir():
        return []
    return sorted((path for path in folder.iterdir()
                   if path.is_file() and path.suffix.lower() in {'.jpg', '.jpeg', '.png', '.webp'}),
                  key=lambda path: (path.name.casefold(), path.name))


def _managed_files(folder: Path) -> list[Path]:
    if not folder.is_dir():
        return []
    return [path for path in folder.iterdir()
            if path.is_file() and (NAME_PATTERN.fullmatch(path.name) or path.name == MANIFEST_NAME + '.tmp')]


def _source_record(video: Path) -> dict:
    stat = video.stat()
    return {'path': str(video), 'size': stat.st_size, 'mtime_ns': stat.st_mtime_ns}


def _read_manifest(folder: Path) -> dict:
    try:
        payload = json.loads((folder / MANIFEST_NAME).read_text(encoding='utf-8'))
    except (OSError, ValueError):
        return {}
    return payload if isinstance(payload, dict) else {}


def _manifest_current(folder: Path, video: Path, count: int) -> bool:
    manifest = _read_manifest(folder)
    if int(manifest.get('version') or 0) != MANIFEST_VERSION or int(manifest.get('count') or 0) != count:
        return False
    if manifest.get('source') != _source_record(video):
        return False
    names = manifest.get('files')
    if not isinstance(names, list) or not 1 <= len(names) <= count:
        return False
    return all(isinstance(name, str) and NAME_PATTERN.fullmatch(name) and (folder / name).is_file()
               for name in names)


def _existing_for_duplicates(folder: Path) -> list[Path]:
    managed = {path.name for path in _managed_files(folder)}
    return [path for path in _image_files(folder) if path.name not in managed]


_STILLS_FILTER = "scale=w='min(1280,iw)':h=-2"
# First attempts of neighbouring stills share one FFmpeg process; retries stay single.
_FRAME_BATCH = 8


def _extract_frame(video: Path, timestamp: float, target: Path, *, timeout: float) -> bool:
    ffmpeg = _binary('ffmpeg')
    return ffmpeg_hwaccel.extract_frame(ffmpeg, video, timestamp, target,
                                        _STILLS_FILTER, timeout=timeout)


def _extract_frames(video: Path, frames: list[tuple[float, Path]], *, timeout: float) -> list[bool]:
    ffmpeg = _binary('ffmpeg')
    return ffmpeg_hwaccel.extract_frames(ffmpeg, video, frames, _STILLS_FILTER, timeout=timeout)


def _accept_frame(path: Path, seen, accepted: list[Path]) -> bool:
    if black_frame(path):
        path.unlink(missing_ok=True)
        return False
    try:
        distinct = seen.add(path)
    except OSError:
        distinct = False
    if not distinct:
        path.unlink(missing_ok=True)
        return False
    accepted.append(path)
    return True


def _pick_points(start: float, end: float, index: int, total: int, rng: random.Random) -> list[float]:
    width = (end - start) / max(1, total)
    left = start + index * width
    right = left + width
    inset = min(width * 0.15, 1.0)
    low, high = left + inset, right - inset
    if high <= low:
        low, high = left, right
    points = []
    for _ in range(FRAME_ATTEMPTS):
        if high <= low:
            points.append(low)
        else:
            points.append(rng.uniform(low, high))
    return points


def _write_manifest(folder: Path, video: Path, count: int, files: list[str]) -> None:
    payload = {'version': MANIFEST_VERSION, 'source': _source_record(video), 'count': count,
               'files': files, 'created_at': time.strftime('%Y-%m-%dT%H:%M:%S%z')}
    temporary = folder / (MANIFEST_NAME + '.tmp')
    temporary.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding='utf-8')
    os.replace(temporary, folder / MANIFEST_NAME)


def _install(folder: Path, accepted: list[Path], *, video: Path, count: int, backup: Path) -> list[str]:
    managed = _managed_files(folder)
    saved: list[tuple[Path, Path]] = []
    installed: list[Path] = []
    backup.mkdir(parents=True, exist_ok=True)
    try:
        for index, path in enumerate(managed):
            target = backup / f'{index:03d}-{path.name}'
            os.replace(path, target)
            saved.append((path, target))
        names = []
        for index, source in enumerate(accepted, start=1):
            name = f'{NAME_PREFIX}{index:03d}.jpg'
            target = folder / name
            os.replace(source, target)
            installed.append(target)
            names.append(name)
        _write_manifest(folder, video, count, names)
        return names
    except Exception:
        for target in installed:
            target.unlink(missing_ok=True)
        for original, saved_path in saved:
            try:
                os.replace(saved_path, original)
            except OSError:
                pass
        raise


def generate(task: dict, count: int = DEFAULT_COUNT, *, log: Callable[[str], None] | None = None,
             rng: random.Random | None = None, budget: float = DEFAULT_BUDGET_SECONDS) -> LocalStillsResult:
    """One request per gallery; different films run side by side under a fixed budget.

    Two requests for the same ``extrafanart`` folder never install over each
    other, and a gallery job never queues behind every other film in the process.
    """
    with _gallery_lock(_gallery_key(task)), _generation_slots:
        return _generate(task, count, log=log, rng=rng, budget=budget)


def _gallery_key(task: dict) -> str:
    """Lock identity of one gallery; an unresolvable folder still serializes per task."""
    try:
        return str(stills_folder(task))
    except LocalStillsError:
        return f'no-gallery:{task.get("id")}'


def _gallery_lock(key: str) -> threading.Lock:
    with _gallery_locks_lock:
        return _gallery_locks.setdefault(key, threading.Lock())


def _generate(task: dict, count: int, *, log: Callable[[str], None] | None,
              rng: random.Random | None, budget: float) -> LocalStillsResult:
    log = log or (lambda _message: None)
    code = task_fc2_code(task)
    if not code:
        raise LocalStillsError('仅 FC2 影片支持本地剧照')
    if task.get('status') in {'queued', 'running'}:
        raise LocalStillsError('任务仍在运行，请完成后再生成剧照')
    if task.get('task_type') in {'copy', 'scan'}:
        raise LocalStillsError('该任务类型不支持生成剧照')
    video = resolve_video(task)
    if video is None:
        raise LocalStillsError('未找到本地视频文件，请确认影片未移走且该任务可访问本地目录')
    if not 1 <= int(count) <= MAX_COUNT:
        raise LocalStillsError(f'剧照张数应在 1–{MAX_COUNT} 张之间')
    folder = stills_folder(task)
    request_count = int(count)
    if _manifest_current(folder, video, request_count):
        files = _image_files(folder)
        managed = [path for path in files if NAME_PATTERN.fullmatch(path.name)]
        return LocalStillsResult(generated=0, reused=True, folder=str(folder), total=len(files),
                                 message=f'本地剧照已是最新，共 {len(managed)} 张，未重复生成')

    duration, has_video = _probe(video)
    if not has_video:
        raise LocalStillsError('视频不含画面轨道，无法抽帧')
    if duration < MIN_DURATION_SECONDS:
        raise LocalStillsError(f'视频时长仅 {duration:.0f} 秒，短于 {MIN_DURATION_SECONDS:.0f} 秒，无法生成有效剧照')

    folder.mkdir(parents=True, exist_ok=True)
    temp = Path(tempfile.mkdtemp(prefix='.fc2local-', dir=folder))
    deadline = time.monotonic() + max(10.0, budget)
    seen = StillDuplicates()
    for path in _existing_for_duplicates(folder):
        try:
            seen.add(path)
        except OSError:
            continue
    rng = rng or random.Random()
    margin = max(2.0, min(60.0, duration * 0.05))
    start, end = margin, duration - margin
    accepted: list[Path] = []
    skipped = 0
    points = [_pick_points(start, end, index, request_count, rng) for index in range(request_count)]
    expired = False
    try:
        for first in range(0, request_count, _FRAME_BATCH):
            if time.monotonic() >= deadline:
                log('FC2 本地剧照：抽帧耗时超限，已保留已生成画面')
                break
            chunk = list(range(first, min(first + _FRAME_BATCH, request_count)))
            remaining = min(20.0, deadline - time.monotonic())
            batch = [(points[index][0], temp / f'{index + 1:03d}-0.jpg') for index in chunk]
            settled = _extract_frames(video, batch, timeout=remaining) if remaining > 1.0 else [False] * len(chunk)
            for index, done in zip(chunk, settled):
                if time.monotonic() >= deadline:
                    log('FC2 本地剧照：抽帧耗时超限，已保留已生成画面')
                    expired = True
                    break
                picked = False
                target = temp / f'{index + 1:03d}-0.jpg'
                if done and _accept_frame(target, seen, accepted):
                    picked = True
                else:
                    for attempt, timestamp in enumerate(points[index][1:], start=1):
                        if time.monotonic() >= deadline:
                            break
                        candidate = temp / f'{index + 1:03d}-{attempt}.jpg'
                        remaining = min(20.0, deadline - time.monotonic())
                        if not _extract_frame(video, timestamp, candidate, timeout=remaining):
                            continue
                        if _accept_frame(candidate, seen, accepted):
                            picked = True
                            break
                if not picked:
                    skipped += 1
                    log(f'FC2 本地剧照：第 {index + 1} 段未找到可用画面，已跳过')
            if expired:
                break
        if not accepted:
            raise LocalStillsError('未能从视频中提取有效画面（可能全黑、近似重复或无法解码）')
        backup = temp / 'backup'
        names = _install(folder, accepted, video=video, count=request_count, backup=backup)
        release_media_pages(
            [video, *[folder / name for name in names]],
            operation='stills_extraction', task_id=str(task.get('id') or ''),
            roots=[str(folder), str(Path(video).parent)],
        )
        total = len(_image_files(folder))
        generated = len(names)
        message = f'已生成 {generated} 张本地剧照，当前共 {total} 张剧照'
        if skipped:
            message += f'；{skipped} 个时段因黑帧或近似重复未生成'
        return LocalStillsResult(generated=generated, reused=False, folder=str(folder), total=total,
                                 skipped=skipped, message=message)
    finally:
        shutil.rmtree(temp, ignore_errors=True)
