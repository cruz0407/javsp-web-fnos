"""Hardware-accelerated FFmpeg frame decoding with a software fallback.

Only decoding is accelerated: frames are downloaded back to system memory, so
the existing scale/pad filters and JPEG encoding of the preview and local-still
modules stay unchanged.  ``auto`` enables a backend only when FFmpeg lists it,
its host device (if any) is usable, and a one-time ``-init_hw_device`` probe
succeeds; every other case stays on software.  The first failed hardware
extraction is retried once in software and disables hardware for the process,
so a broken or unsupported codec never blocks scraping or produces bad images.
"""
from __future__ import annotations

from dataclasses import dataclass
import glob
import json
import logging
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import threading
import time

from PIL import Image

ENV_NAME = 'JAVSP_FFMPEG_HWACCEL'
DEFAULT_MODE = 'auto'
MODES = ('auto', 'none', 'vaapi', 'qsv', 'cuda', 'd3d11va')
_ALIASES = {'off': 'none', 'false': 'none', '0': 'none', 'disable': 'none',
            'disabled': 'none', 'soft': 'none', 'software': 'none'}
_PROBE_TIMEOUT = 10.0
_VERIFY_TIMEOUT = 20.0
# A stuck hardware attempt must leave budget for the software retry.
_HW_TIMEOUT_RATIO = 0.5
_HW_TIMEOUT_CAP = 10.0
_HWACCELS_HEADER = 'hardware acceleration methods'
_BACKENDS = ('vaapi', 'qsv', 'cuda', 'd3d11va')


@dataclass(frozen=True)
class Decoder:
    """The decoding setup actually in use, and why."""

    requested: str
    name: str
    reason: str = ''
    device: str = ''

    @property
    def is_hardware(self) -> bool:
        return self.name != 'none'


_cached: Decoder | None = None
_mode_override: str | None = None
_cache_lock = threading.RLock()


_probe_cache: dict[str, tuple[float, object]] = {}
_probe_text: dict[tuple, str] = {}
_probe_locks: dict[tuple, threading.Lock] = {}
_probe_slots: dict[tuple, threading.Lock] = {}
_probe_guard = threading.Lock()
_STATUS_TTL = 30.0
_PROBE_TTL = 30.0
_PROBE_CACHE_LIMIT = 16

# Header fields the preview header and the FC2 stills both need; one FFprobe
# answer serves both, so the stills path never spawns a second process.
PROBE_ENTRIES = ('format=filename,size,duration:stream=codec_type,codec_name,width,height,'
                 'r_frame_rate,avg_frame_rate,duration')


class ProbeError(RuntimeError):
    """FFprobe could not read the file; the message is user-facing."""


def probe_text(video: Path, ffprobe: str, *, timeout: float = 20.0) -> str:
    """FFprobe JSON for one file revision, shared by every caller in this process.

    The preview collage and the FC2 stills both read the same header right after
    a scrape; a successful answer is reused while the file keeps its size and
    mtime, and concurrent callers wait for the in-flight process instead of
    spawning another.  Failures are never cached, so a repaired file is probed
    again.
    """
    try:
        stat = Path(video).stat()
    except OSError as exc:
        raise ProbeError(f'无法读取视频信息：{exc}') from exc
    key = (str(ffprobe), str(video), stat.st_size, stat.st_mtime_ns)
    with _probe_guard:
        cached = _probe_text.get(key)
        if cached is not None:
            return cached
        lock = _probe_locks.setdefault(key, threading.Lock())
    if not lock.acquire(timeout=max(1.0, float(timeout))):
        # Our own deadline wins over the shared answer: probe without caching.
        return _probe_once(video, ffprobe, timeout=timeout)
    try:
        with _probe_guard:
            cached = _probe_text.get(key)
        if cached is not None:
            return cached
        text = _probe_once(video, ffprobe, timeout=timeout)
        with _probe_guard:
            while len(_probe_text) >= _PROBE_CACHE_LIMIT:
                _probe_text.pop(next(iter(_probe_text)))
            _probe_text[key] = text
        return text
    finally:
        lock.release()


def _probe_once(video: Path, ffprobe: str, *, timeout: float) -> str:
    try:
        result = _run([ffprobe, '-v', 'error', '-show_entries', PROBE_ENTRIES,
                       '-of', 'json', str(video)], timeout=timeout)
    except (OSError, subprocess.SubprocessError) as exc:
        raise ProbeError(f'无法读取视频信息：{exc}') from exc
    if result.returncode != 0:
        detail = result.stderr.decode('utf-8', 'replace').strip().splitlines()
        raise ProbeError(f'无法读取视频信息：{detail[-1] if detail else "文件不可解码"}')
    text = result.stdout.decode('utf-8', 'replace') or '{}'
    try:
        json.loads(text)
    except ValueError as exc:
        raise ProbeError('无法读取视频信息：FFprobe 返回内容无效') from exc
    return text


def _cached_probe(kind: str, binary: str, compute):
    """Capability/status probes spawn FFmpeg; concurrent callers share one process."""
    key = (kind, binary)
    with _probe_guard:
        hit = _probe_cache.get(key)
        if hit is not None and hit[0] > time.monotonic():
            return hit[1]
        lock = _probe_slots.setdefault(key, threading.Lock())
    with lock:
        with _probe_guard:
            hit = _probe_cache.get(key)
            if hit is not None and hit[0] > time.monotonic():
                return hit[1]
        value = compute()
        with _probe_guard:
            _probe_cache[key] = (time.monotonic() + (_STATUS_TTL if kind == 'status' else _PROBE_TTL), value)
            while len(_probe_cache) > 8:
                _probe_cache.pop(next(iter(_probe_cache)))
        return value


def reprobe() -> None:
    global _cached
    with _cache_lock:
        _cached = None
    with _probe_guard:
        _probe_cache.clear()


def reset() -> None:
    """Forget cached capability probes and the health snapshot (configuration change / tests)."""
    global _cached
    with _cache_lock:
        _cached = None
    with _probe_guard:
        _probe_cache.clear()
        _probe_text.clear()
        _probe_locks.clear()
        _probe_slots.clear()


def normalize_mode(value: object) -> str:
    """Map the accepted aliases to a strategy name, or raise for unknown values."""
    mode = str(value or '').strip().lower()
    mode = _ALIASES.get(mode, mode) or DEFAULT_MODE
    if mode not in MODES:
        raise ValueError(f'不支持的硬件解码策略：{value}（可选 {"|".join(MODES)}）')
    return mode


def set_mode(mode: str | None) -> None:
    """Pin the process strategy from the saved setting; ``None`` restores env/default."""
    global _mode_override, _cached
    value = None if mode is None or not str(mode).strip() else normalize_mode(mode)
    with _cache_lock:
        if value == _mode_override:
            return
        _mode_override = value
        _cached = None
    with _probe_guard:
        _probe_cache.clear()


def current_mode(environ=None) -> str:
    environ = os.environ if environ is None else environ
    with _cache_lock:
        if _mode_override is not None:
            return _mode_override
    raw = str(environ.get(ENV_NAME, '') or '').strip().lower()
    mode = _ALIASES.get(raw, raw)
    return mode if mode in MODES else DEFAULT_MODE


def detect(*, ffmpeg: str | None = None, environ=None, force: bool = False) -> Decoder:
    """Probe once per process; concurrent callers share the single probe."""
    global _cached
    environ = os.environ if environ is None else environ
    with _cache_lock:
        if _cached is not None and not force:
            return _cached
        decoder = _detect(ffmpeg, environ)
        _cached = decoder
        if decoder.is_hardware:
            logging.info('FFmpeg 硬件解码已启用：%s%s', decoder.name,
                         f'（{decoder.device}）' if decoder.device else '')
        else:
            logging.info('FFmpeg 使用软件解码：%s', decoder.reason)
        return decoder


def _detect(ffmpeg: str | None, environ) -> Decoder:
    return _detect_mode(ffmpeg, current_mode(environ))


def _detect_mode(ffmpeg: str | None, requested: str) -> Decoder:
    if requested not in MODES:
        return Decoder(requested=requested or DEFAULT_MODE, name='none',
                       reason=f'不支持的硬件解码策略 {requested}，使用软件解码')
    if requested == 'none':
        return Decoder(requested=requested, name='none', reason='硬件解码已关闭')
    binary = ffmpeg or shutil.which('ffmpeg')
    if not binary:
        return Decoder(requested=requested, name='none', reason='未找到 ffmpeg')
    methods = _hwaccels(binary)
    if not methods:
        return Decoder(requested=requested, name='none',
                       reason='ffmpeg 未报告可用的硬件解码方法，使用软件解码')
    candidates = (requested,) if requested != 'auto' else _auto_order()
    failures: list[str] = []
    for name in candidates:
        if name not in methods:
            failures.append(f'ffmpeg 不支持 {name}')
            continue
        device, problem = _device_prereq(name)
        if problem:
            failures.append(problem)
            continue
        ok, detail = _probe_device(binary, name, device)
        if ok:
            return Decoder(requested=requested, name=name, reason='硬件解码可用', device=device)
        failures.append(detail or f'{name} 设备初始化失败')
    # Keep every distinct reason: on Linux the last candidate (cuda) must not
    # hide a missing /dev/dri/renderD* hint reported by vaapi/qsv.
    reason = '；'.join(dict.fromkeys(failures)) or '未发现可用的硬件解码方式'
    return Decoder(requested=requested, name='none',
                   reason=f'{reason}；已回退软件解码')


def _auto_order() -> tuple[str, ...]:
    if os.name == 'nt':
        return ('d3d11va', 'cuda', 'qsv')
    if sys.platform.startswith('linux'):
        return ('vaapi', 'qsv', 'cuda')
    return ()


def _device_prereq(name: str) -> tuple[str, str]:
    """(device path, empty when usable) for the backend's host device."""
    if name == 'd3d11va':
        return ('', '') if os.name == 'nt' else ('', 'd3d11va 仅 Windows 可用')
    if name in {'vaapi', 'qsv'} and sys.platform.startswith('linux'):
        nodes = sorted(glob.glob('/dev/dri/renderD*'))
        for node in nodes:
            if os.access(node, os.R_OK | os.W_OK):
                return node, ''
        if nodes:
            return '', f'{nodes[0]} 不可读写，容器缺少设备权限'
        return '', '未发现 /dev/dri/renderD* 设备（Docker 需要 --device /dev/dri）'
    if name == 'cuda' and sys.platform.startswith('linux'):
        if glob.glob('/dev/nvidia[0-9]*') or glob.glob('/dev/nvidiactl') or shutil.which('nvidia-smi'):
            return '', ''
        return '', '未发现 NVIDIA 设备（Docker 需要 --gpus all 或 --device nvidia.com/gpu=all）'
    return '', ''


def _hwaccels(binary: str) -> set[str]:
    return _cached_probe('hwaccels', binary, lambda: _hwaccels_uncached(binary))


def _hwaccels_uncached(binary: str) -> set[str]:
    try:
        result = _run([binary, '-nostdin', '-hide_banner', '-hwaccels'], timeout=_PROBE_TIMEOUT)
    except (OSError, subprocess.SubprocessError):
        return set()
    if result.returncode != 0:
        return set()
    methods = set()
    for line in result.stdout.decode('utf-8', 'replace').splitlines():
        value = line.strip().lower()
        if value and ':' not in value and value != _HWACCELS_HEADER:
            methods.add(value)
    return methods


def _probe_device(binary: str, name: str, device: str) -> tuple[bool, str]:
    target = f'{name}=javsp_probe' + (f':{device}' if device and name == 'vaapi' else '')
    command = [binary, '-nostdin', '-hide_banner', '-loglevel', 'error',
               '-init_hw_device', target,
               '-f', 'lavfi', '-i', 'nullsrc=s=64x64:d=0.04', '-frames:v', '1', '-f', 'null', '-']
    try:
        result = _run(command, timeout=_PROBE_TIMEOUT)
    except (OSError, subprocess.SubprocessError) as exc:
        return False, f'{name} 设备探测失败：{exc}'
    if result.returncode == 0:
        return True, ''
    detail = result.stderr.decode('utf-8', 'replace').strip().splitlines()
    line = detail[-1] if detail else '初始化失败'
    if line.startswith('Error parsing global options'):
        line = '驱动或设备节点不可用'
    return False, f'{name} 设备不可用：{line}'


def input_args(decoder: Decoder) -> list[str]:
    """Decoder options placed before ``-i``; software adds nothing."""
    if not decoder.is_hardware:
        return []
    if decoder.name == 'vaapi':
        args = ['-hwaccel', 'vaapi']
        if decoder.device:
            args += ['-hwaccel_device', decoder.device]
        return args
    if decoder.name == 'qsv':
        args = ['-hwaccel', 'qsv']
        if decoder.device:
            args += ['-qsv_device', decoder.device]
        return args
    return ['-hwaccel', decoder.name]


def frame_command(ffmpeg: str, video: Path, timestamp: float, target: Path,
                  video_filter: str, decoder: Decoder, *, quality: str = '3') -> list[str]:
    return [ffmpeg, '-nostdin', '-hide_banner', '-loglevel', 'error', '-ss', f'{timestamp:.3f}',
            *input_args(decoder), '-i', str(video), '-frames:v', '1', '-an', '-sn',
            '-vf', video_filter, '-q:v', quality, '-y', str(target)]


def frames_command(ffmpeg: str, video: Path, frames: list[tuple[float, Path]], video_filter: str,
                   decoder: Decoder, *, quality: str = '3') -> list[str]:
    """One FFmpeg process producing several frames; every output seeks on its own input."""
    command = [ffmpeg, '-nostdin', '-hide_banner', '-loglevel', 'error']
    for timestamp, _ in frames:
        command += ['-ss', f'{timestamp:.3f}', *input_args(decoder), '-i', str(video)]
    for index, (_, target) in enumerate(frames):
        command += ['-map', f'{index}:v:0', '-frames:v', '1', '-an', '-sn',
                    '-vf', video_filter, '-q:v', quality, str(target)]
    return command + ['-y']


def extract_frames(ffmpeg: str, video: Path, frames: list[tuple[float, Path]], video_filter: str,
                   *, timeout: float, quality: str = '3', decoder: Decoder | None = None) -> list[bool]:
    """Extract several frames in shared decoder sessions: same timestamps, filter and quality.

    Saves one FFmpeg start (and one hardware initialisation) per frame; the produced
    JPEGs are byte-identical to separate ``extract_frame`` calls.
    """
    if not frames:
        return []
    if len(frames) == 1:
        return [extract_frame(ffmpeg, video, frames[0][0], frames[0][1], video_filter,
                              timeout=timeout, quality=quality, decoder=decoder)]
    deadline = time.monotonic() + max(1.0, float(timeout))
    chosen = decoder if decoder is not None else detect(ffmpeg=ffmpeg)
    results = [False] * len(frames)
    if chosen.is_hardware:
        remaining = max(0.5, deadline - time.monotonic())
        budget = max(0.5, min(remaining * _HW_TIMEOUT_RATIO, _HW_TIMEOUT_CAP))
        results = _attempt_many(ffmpeg, video, frames, video_filter, chosen, timeout=budget, quality=quality)
        if not all(results):
            _degrade(f'{chosen.name} 硬件解码失败，已回退软件解码')
    pending = [index for index, ok in enumerate(results) if not ok]
    if pending:
        remaining = deadline - time.monotonic()
        if remaining <= 0.0:
            return results
        software = Decoder(requested=chosen.requested, name='none', reason='软件回退')
        retried = _attempt_many(ffmpeg, video, [frames[index] for index in pending], video_filter, software,
                                timeout=max(0.5, remaining), quality=quality)
        for index, ok in zip(pending, retried):
            results[index] = ok
    return results


def _attempt_many(ffmpeg: str, video: Path, frames: list[tuple[float, Path]], video_filter: str,
                  decoder: Decoder, *, timeout: float, quality: str) -> list[bool]:
    command = frames_command(ffmpeg, video, frames, video_filter, decoder, quality=quality)
    try:
        result = _run(command, timeout=timeout)
    except (OSError, subprocess.SubprocessError):
        for _, target in frames:
            target.unlink(missing_ok=True)
        return [False] * len(frames)
    if result.returncode == 0 and all(_usable(target) for _, target in frames):
        return [True] * len(frames)
    for _, target in frames:
        target.unlink(missing_ok=True)
    return [False] * len(frames)


def extract_frame(ffmpeg: str, video: Path, timestamp: float, target: Path, video_filter: str,
                  *, timeout: float, quality: str = '3', decoder: Decoder | None = None) -> bool:
    """Extract one JPEG frame, retrying once in software when hardware fails."""
    deadline = time.monotonic() + max(1.0, float(timeout))
    chosen = decoder if decoder is not None else detect(ffmpeg=ffmpeg)
    if chosen.is_hardware:
        remaining = max(0.5, deadline - time.monotonic())
        budget = max(0.5, min(remaining * _HW_TIMEOUT_RATIO, _HW_TIMEOUT_CAP))
        if _attempt(ffmpeg, video, timestamp, target, video_filter, chosen,
                    timeout=budget, quality=quality):
            return True
        _degrade(f'{chosen.name} 硬件解码失败，已回退软件解码')
    remaining = deadline - time.monotonic()
    if remaining <= 0.0:
        return False
    return _attempt(ffmpeg, video, timestamp, target, video_filter,
                    Decoder(requested=chosen.requested, name='none', reason='软件回退'),
                    timeout=max(0.5, remaining), quality=quality)


def _attempt(ffmpeg: str, video: Path, timestamp: float, target: Path, video_filter: str,
             decoder: Decoder, *, timeout: float, quality: str) -> bool:
    command = frame_command(ffmpeg, video, timestamp, target, video_filter, decoder, quality=quality)
    try:
        result = _run(command, timeout=timeout)
    except (OSError, subprocess.SubprocessError):
        target.unlink(missing_ok=True)
        return False
    if result.returncode == 0 and _usable(target):
        return True
    target.unlink(missing_ok=True)
    return False


def _usable(path: Path) -> bool:
    """A zero-byte or corrupt JPEG counts as a failed attempt, not a frame."""
    try:
        if not path.is_file() or path.stat().st_size <= 0:
            return False
        with Image.open(path) as image:
            image.verify()
        return True
    except (OSError, SyntaxError, ValueError):
        return False


def status(*, environ=None) -> dict:
    """The saved strategy plus the devices FFmpeg can currently use."""
    environ = os.environ if environ is None else environ
    requested = current_mode(environ)
    with _cache_lock:
        source = ('setting' if _mode_override is not None
                  else 'env' if str(environ.get(ENV_NAME, '') or '').strip().lower() in (*MODES, *_ALIASES) else 'default')
    binary = shutil.which('ffmpeg') or ''
    decoder = detect(ffmpeg=binary or None, environ=environ)
    return _cached_probe('status', binary + '|' + requested, lambda: _status_uncached(
        environ, requested, source, binary, decoder))


def _status_uncached(environ, requested, source, binary, decoder) -> dict:
    methods = _hwaccels(binary) if binary else set()
    backends = []
    for name in _BACKENDS:
        device, problem = _device_prereq(name)
        listed = name in methods
        reason = problem or ('' if listed else 'ffmpeg 未报告该后端')
        ready = decoder.is_hardware and decoder.name == name
        if ready:
            device = decoder.device
        elif listed and not problem:
            ready, detail = _probe_device(binary, name, device)
            reason = '' if ready else detail
        backends.append({'name': name, 'listed': listed, 'device': device,
                         'ready': ready, 'reason': reason})
    return {
        'mode': requested if requested in MODES else DEFAULT_MODE,
        'source': source,
        'env_mode': str(environ.get(ENV_NAME, '') or '').strip(),
        'modes': list(MODES),
        'effective': {'requested': decoder.requested, 'name': decoder.name,
                      'device': decoder.device, 'reason': decoder.reason,
                      'hardware': decoder.is_hardware},
        'backends': backends,
        'platform': sys.platform,
        'ffmpeg': binary,
        'ffmpeg_version': _ffmpeg_version(binary),
    }


def verify(mode: str | None = None, *, environ=None) -> dict:
    """Decode one frame of a generated H.264 clip through the candidate backend."""
    started = time.monotonic()
    environ = os.environ if environ is None else environ
    try:
        requested = normalize_mode(mode) if mode is not None else current_mode(environ)
    except ValueError as exc:
        return _verified({'ok': False, 'mode': str(mode or ''), 'backend': 'none', 'device': '',
                          'error': str(exc), 'message': str(exc), 'switched_to': ''}, started)
    result = {'ok': False, 'mode': requested, 'backend': 'none', 'device': '',
              'error': '', 'message': '', 'switched_to': ''}
    if requested == 'none':
        result['error'] = '当前策略为关闭（软件解码），硬件解码未启用'
        result['message'] = '软件解码始终可用；如需硬解请选择自动或指定后端'
        return _verified(result, started)
    binary = shutil.which('ffmpeg')
    if not binary:
        result['error'] = '未找到 ffmpeg，无法验证硬件解码'
        result['message'] = f'硬件解码不可用，将回退软件解码：{result["error"]}'
        return _verified(result, started)
    decoder = _detect_mode(binary, requested)
    result.update(backend=decoder.name, device=decoder.device)
    if not decoder.is_hardware:
        result['error'] = decoder.reason
        result['message'] = f'硬件解码不可用，预览/抽帧将回退软件解码：{decoder.reason}'
        return _verified(result, started)
    with tempfile.TemporaryDirectory(prefix='javsp-hwverify-') as folder:
        clip = Path(folder) / 'verify.mp4'
        ok, error = _encode_test_clip(binary, clip)
        if not ok:
            result['error'] = error
            result['message'] = f'无法完成硬件解码验证：{error}'
            return _verified(result, started)
        target = Path(folder) / 'frame.jpg'
        command = [binary, '-nostdin', '-hide_banner', '-loglevel', 'verbose',
                   *input_args(decoder), '-ss', '0.5', '-i', str(clip),
                   '-frames:v', '1', '-an', '-sn', '-vf', 'scale=320:180',
                   '-q:v', '3', '-y', str(target)]
        try:
            outcome = _run(command, timeout=_VERIFY_TIMEOUT)
        except (OSError, subprocess.SubprocessError) as exc:
            result['error'] = f'解码验证失败：{exc}'
            result['message'] = f'硬件解码不可用，将回退软件解码：{exc}'
            return _verified(result, started)
        log = outcome.stderr.decode('utf-8', 'replace')
        detail = log.strip().splitlines()
        marker = f'because of requested hwaccel method {decoder.name}'
        if outcome.returncode != 0:
            error = detail[-1] if detail else '解码验证失败'
        elif not _usable(target):
            error = '硬件解码未输出有效画面'
        elif marker not in log:
            error = f'FFmpeg 未实际启用 {decoder.name} 硬件解码（可能已静默回退软解）'
        else:
            error = ''
        if error:
            result['error'] = error
            result['message'] = f'硬件解码验证失败，预览/抽帧将回退软件解码：{error}'
            return _verified(result, started)
        result.update(ok=True, message=f'硬件解码验证通过：{decoder.name}')
        return _verified(result, started)


def _encode_test_clip(binary: str, clip: Path) -> tuple[bool, str]:
    command = [binary, '-nostdin', '-hide_banner', '-loglevel', 'error', '-f', 'lavfi',
               '-i', 'testsrc2=size=640x360:rate=10:duration=1',
               '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p', '-y', str(clip)]
    try:
        outcome = _run(command, timeout=_VERIFY_TIMEOUT)
    except (OSError, subprocess.SubprocessError) as exc:
        return False, f'生成验证视频失败：{exc}'
    if outcome.returncode != 0 or not clip.is_file() or clip.stat().st_size <= 0:
        detail = outcome.stderr.decode('utf-8', 'replace').strip().splitlines()
        return False, f'生成验证视频失败：{detail[-1] if detail else "未知错误"}'
    return True, ''


def _verified(result: dict, started: float) -> dict:
    result['elapsed_ms'] = round((time.monotonic() - started) * 1000, 1)
    return result


def _ffmpeg_version(binary: str) -> str:
    if not binary:
        return ''
    try:
        outcome = _run([binary, '-nostdin', '-hide_banner', '-version'], timeout=_PROBE_TIMEOUT)
    except (OSError, subprocess.SubprocessError):
        return ''
    if outcome.returncode != 0:
        return ''
    lines = outcome.stdout.decode('utf-8', 'replace').strip().splitlines()
    if not lines:
        return ''
    return lines[0].split(' Copyright')[0].replace('ffmpeg version ', '', 1).strip()[:120]


def _degrade(reason: str) -> None:
    global _cached
    with _cache_lock:
        requested = _cached.requested if _cached is not None else DEFAULT_MODE
        _cached = Decoder(requested=requested, name='none', reason=reason)
    logging.warning('FFmpeg %s', reason)


def _run(command: list[str], *, timeout: float) -> subprocess.CompletedProcess[bytes]:
    return subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                          timeout=max(0.1, timeout),
                          creationflags=getattr(subprocess, 'CREATE_NO_WINDOW', 0))
