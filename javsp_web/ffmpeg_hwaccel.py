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
import logging
import os
from pathlib import Path
import shutil
import subprocess
import sys
import threading
import time

from PIL import Image

ENV_NAME = 'JAVSP_FFMPEG_HWACCEL'
DEFAULT_MODE = 'auto'
MODES = ('auto', 'none', 'vaapi', 'qsv', 'cuda', 'd3d11va')
_ALIASES = {'off': 'none', 'false': 'none', '0': 'none', 'disable': 'none',
            'disabled': 'none', 'soft': 'none', 'software': 'none'}
_PROBE_TIMEOUT = 10.0
# A stuck hardware attempt must leave budget for the software retry.
_HW_TIMEOUT_RATIO = 0.5
_HW_TIMEOUT_CAP = 10.0
_HWACCELS_HEADER = 'hardware acceleration methods'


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
_cache_lock = threading.RLock()


def reset() -> None:
    """Forget the cached capability probe (configuration change / tests)."""
    global _cached
    with _cache_lock:
        _cached = None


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
    raw = str(environ.get(ENV_NAME, '') or '').strip().lower()
    requested = _ALIASES.get(raw, raw) if raw else DEFAULT_MODE
    if requested not in MODES:
        return Decoder(requested=raw or DEFAULT_MODE, name='none',
                       reason=f'{ENV_NAME}={raw} 不是有效取值（{"|".join(MODES)}），使用软件解码')
    if requested == 'none':
        return Decoder(requested=requested, name='none', reason=f'{ENV_NAME}=none')
    binary = ffmpeg or shutil.which('ffmpeg')
    if not binary:
        return Decoder(requested=requested, name='none', reason='未找到 ffmpeg')
    methods = _hwaccels(binary)
    if not methods:
        return Decoder(requested=requested, name='none',
                       reason='ffmpeg 未报告可用的硬件解码方法，使用软件解码')
    candidates = (requested,) if requested != 'auto' else _auto_order()
    reason = '未发现可用的硬件解码方式'
    for name in candidates:
        if name not in methods:
            reason = f'ffmpeg 不支持 {name}'
            continue
        device, problem = _device_prereq(name)
        if problem:
            reason = problem
            continue
        ok, detail = _probe_device(binary, name, device)
        if ok:
            return Decoder(requested=requested, name=name, reason='硬件解码可用', device=device)
        reason = detail or f'{name} 设备初始化失败'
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
    return False, f'{name} 设备不可用：{detail[-1] if detail else "初始化失败"}'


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
