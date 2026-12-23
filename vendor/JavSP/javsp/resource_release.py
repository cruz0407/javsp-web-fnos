"""Targeted page-cache release for media operations (Python sidecar).

Only explicitly listed files under caller-supplied controlled roots are
considered; database/config/temp/partial files and paths outside the roots are
rejected, files mapped or opened by other processes are skipped, and non-Linux
hosts degrade to an explicit unsupported report. Reports/log events carry
counts, bytes, scrubbed reasons and cgroup summaries — never media paths,
titles or credentials.
"""
from __future__ import annotations

import json
import logging
import os
import re
import sys
import time
from pathlib import Path

logger = logging.getLogger(__name__)

_MEDIA_EXTS = {
    '.mp4': 'video', '.mkv': 'video', '.avi': 'video', '.mov': 'video',
    '.wmv': 'video', '.flv': 'video', '.ts': 'video', '.m2ts': 'video',
    '.webm': 'video', '.m4v': 'video', '.rmvb': 'video', '.rm': 'video',
    '.mpg': 'video', '.mpeg': 'video', '.vob': 'video', '.3gp': 'video',
    '.jpg': 'image', '.jpeg': 'image', '.png': 'image', '.webp': 'image',
    '.gif': 'image', '.bmp': 'image', '.tif': 'image', '.tiff': 'image',
    '.jfif': 'image', '.avif': 'image',
}
_PROTECTED_NAMES = {
    'tasks.db', 'tasks.db-wal', 'tasks.db-shm', 'tasks.sqlite', 'tasks.sqlite3',
    'config.yml', 'config.yaml', 'config.json', 'settings.json',
    'memory-monitor.jsonl', 'memory-monitor-ops.jsonl',
}
_SYSTEM_PROTECTED = ('/proc', '/sys', '/dev', '/run')
_SUPPORTED = sys.platform.startswith('linux') and hasattr(os, 'posix_fadvise')


def _clean_abs(value) -> str:
    if not value:
        return ''
    try:
        return os.path.realpath(os.path.abspath(str(value)))
    except OSError:
        return os.path.abspath(str(value))


def _within(path: str, root: str) -> bool:
    if not path or not root:
        return False
    if path == root:
        return True
    prefix = root if root.endswith(os.sep) else root + os.sep
    return path.startswith(prefix)


def _scrub_reason(message: str, path: str = '') -> str:
    text = str(message or '')
    if path:
        text = text.replace(path, '<path>')
    fields = []
    for token in text.split():
        trimmed = token.strip('"\'`()[]{}:,;')
        if trimmed.startswith('/') or '\\' in trimmed or (len(trimmed) > 2 and trimmed[1] == ':'):
            fields.append('<path>')
        else:
            fields.append(token)
    out = ' '.join(fields)
    return out[:160].strip()


def _sanitize_token(raw: str, limit: int = 64) -> str:
    cleaned = re.sub(r'[^A-Za-z0-9_.:-]+', '_', str(raw or ''))
    return cleaned[:limit]


def _busy_paths() -> set[str]:
    if not _SUPPORTED:
        return set()
    busy: set[str] = set()
    self_pid = str(os.getpid())

    def add(raw: str) -> None:
        raw = raw.strip()
        if raw.endswith(' (deleted)'):
            raw = raw[:-len(' (deleted)')]
        if not raw.startswith('/'):
            return
        cleaned = os.path.normpath(raw)
        busy.add(cleaned)
        try:
            busy.add(os.path.realpath(cleaned))
        except OSError:
            pass

    try:
        entries = os.listdir('/proc')
    except OSError:
        return busy
    scanned = 0
    for name in entries:
        if not name.isdigit() or name == self_pid:
            continue
        if scanned >= 256:
            break
        scanned += 1
        base = f'/proc/{name}'
        try:
            with open(f'{base}/maps', encoding='utf-8', errors='replace') as stream:
                for line in stream:
                    parts = line.split()
                    if len(parts) >= 6 and parts[5].startswith('/'):
                        add(' '.join(parts[5:]))
        except OSError:
            pass
        try:
            for fd in os.listdir(f'{base}/fd')[:128]:
                try:
                    add(os.readlink(f'{base}/fd/{fd}'))
                except OSError:
                    continue
        except OSError:
            pass
    return busy


def _read_uints(path: str) -> dict[str, int]:
    values: dict[str, int] = {}
    try:
        with open(path, encoding='utf-8', errors='replace') as stream:
            for line in stream:
                parts = line.split()
                if len(parts) == 2 and parts[1].isdigit():
                    values[parts[0]] = int(parts[1])
    except OSError:
        return {}
    return values


def _cgroup_digest() -> dict:
    if not sys.platform.startswith('linux'):
        return {'available': False, 'error': f'cgroup 内存统计仅支持 Linux（当前平台 {sys.platform}）'}
    candidates: list[str] = []
    try:
        with open('/proc/self/cgroup', encoding='utf-8', errors='replace') as stream:
            for line in stream:
                parts = line.rstrip('\n').split(':', 2)
                if len(parts) != 3:
                    continue
                rel = parts[2].strip('/')
                if parts[0] == '0' and parts[1] == '':
                    if rel:
                        candidates.append(os.path.join('/sys/fs/cgroup', rel))
                    candidates.append('/sys/fs/cgroup')
                elif 'memory' in parts[1]:
                    if rel:
                        candidates.append(os.path.join('/sys/fs/cgroup/memory', rel))
                    candidates.append('/sys/fs/cgroup/memory')
    except OSError:
        pass
    candidates.extend(['/sys/fs/cgroup', '/sys/fs/cgroup/memory'])
    seen: set[str] = set()
    for candidate in candidates:
        if candidate in seen:
            continue
        seen.add(candidate)
        values = _read_uints(os.path.join(candidate, 'memory.stat'))
        if not values:
            continue
        digest = {'available': True, 'version': 1 if 'total_cache' in values else 2}
        mapping = {
            'file': ('file', 'total_cache', 'cache'),
            'active_file': ('active_file', 'total_active_file'),
            'inactive_file': ('inactive_file', 'total_inactive_file'),
            'anon': ('anon', 'total_rss', 'rss'),
        }
        for key, names in mapping.items():
            for name in names:
                if name in values:
                    digest[key] = values[name]
                    break
        for name in ('memory.current', 'memory.usage_in_bytes'):
            try:
                with open(os.path.join(candidate, name), encoding='utf-8') as stream:
                    digest['current'] = int(stream.read().strip())
                break
            except (OSError, ValueError):
                pass
        return digest
    return {'available': False, 'error': '未找到可读的 cgroup memory.stat'}


def _digest_delta(before: dict | None, after: dict | None) -> dict:
    if not before or not after:
        return {}
    out = {}
    for key in ('file', 'active_file', 'inactive_file', 'anon', 'current'):
        if isinstance(before.get(key), int) and isinstance(after.get(key), int):
            out[key] = after[key] - before[key]
    return out


def release_files(paths, *, operation: str, task_id: str = '', roots=(), data_dir=None,
                  protected_roots=()) -> dict:
    """Advise DONTNEED on explicit safe media files and return a path-free report."""
    started = time.monotonic()
    report = {
        'supported': bool(_SUPPORTED),
        'operation': _sanitize_token(operation),
        'ts': time.strftime('%Y-%m-%dT%H:%M:%S', time.gmtime()) + '.%03dZ' % int((time.time() % 1) * 1000),
        'attempted': 0, 'released': 0, 'skipped': 0, 'failed': 0,
        'deduped': 0, 'bytes': 0, 'kinds': {}, 'failures': [],
        'skipped_items': [], 'duration_ms': 0.0,
    }
    if task_id:
        report['task_id'] = _sanitize_token(task_id, 80)
    if not _SUPPORTED:
        report['reason'] = f'posix_fadvise 仅支持 Linux（当前平台 {sys.platform}）'
        report['cgroup_before'] = {'available': False, 'error': report['reason']}
        report['cgroup_after'] = {'available': False, 'error': report['reason']}
        report['duration_ms'] = round((time.monotonic() - started) * 1000, 3)
        # Still count how many explicit paths were not processed.
        report['attempted'] = len(list(paths or ()))
        report['skipped'] = report['attempted']
        return report

    resolved_roots: list[str] = []
    notes: list[str] = []
    for raw in roots or ():
        cleaned = _clean_abs(raw)
        if not cleaned:
            continue
        if cleaned == os.sep:
            notes.append('filesystem_root_not_allowed')
            continue
        resolved_roots.append(cleaned)
    if not resolved_roots:
        notes.append('missing_allowed_roots')
    protected = list(_SYSTEM_PROTECTED)
    protected.extend(_clean_abs(item) for item in (protected_roots or ()) if item)
    data_root = _clean_abs(data_dir) if data_dir else ''
    busy = _busy_paths()
    seen: set[str] = set()
    skip_items: list[dict] = []
    candidates: list[tuple[str, str, int]] = []
    for raw in paths or ():
        text = str(raw or '').strip()
        if not text:
            skip_items.append({'reason': 'empty_path'})
            report['skipped'] += 1
            continue
        if not os.path.isabs(text):
            skip_items.append({'reason': 'relative_path'})
            report['skipped'] += 1
            continue
        try:
            resolved = _clean_abs(text)
            stat = os.stat(resolved)
        except OSError:
            skip_items.append({'reason': 'unresolvable'})
            report['skipped'] += 1
            continue
        if not os.path.isfile(resolved):
            skip_items.append({'reason': 'not_regular_file'})
            report['skipped'] += 1
            continue
        base = os.path.basename(resolved)
        if base.lower() in _PROTECTED_NAMES:
            skip_items.append({'reason': 'protected_data_file'})
            report['skipped'] += 1
            continue
        kind = _MEDIA_EXTS.get(os.path.splitext(resolved)[1].lower())
        if not kind:
            skip_items.append({'reason': 'unsupported_extension'})
            report['skipped'] += 1
            continue
        if any(_within(resolved, root) for root in protected):
            skip_items.append({'kind': kind, 'reason': 'protected_root'})
            report['skipped'] += 1
            continue
        matched = [root for root in resolved_roots if _within(resolved, root)]
        if not matched:
            skip_items.append({'kind': kind, 'reason': 'outside_allowed_roots'})
            report['skipped'] += 1
            continue
        best_root = max(matched, key=len)
        if data_root and _within(resolved, data_root) and not (best_root != data_root and _within(best_root, data_root)):
            skip_items.append({'kind': kind, 'reason': 'protected_data_root'})
            report['skipped'] += 1
            continue
        if resolved in busy:
            skip_items.append({'kind': kind, 'reason': 'in_use_by_other_process'})
            report['skipped'] += 1
            continue
        if resolved in seen:
            report['deduped'] += 1
            continue
        seen.add(resolved)
        candidates.append((resolved, kind, stat.st_size))

    if notes:
        for note in notes:
            skip_items.append({'reason': note})
    report['skipped_items'] = skip_items[:24]
    before = _cgroup_digest()
    report['cgroup_before'] = before
    for path, kind, size in candidates:
        report['attempted'] += 1
        fd = -1
        try:
            fd = os.open(path, os.O_RDONLY)
            os.posix_fadvise(fd, 0, 0, os.POSIX_FADV_DONTNEED)
        except OSError as exc:
            report['failed'] += 1
            if len(report['failures']) < 24:
                report['failures'].append({'kind': kind, 'reason': _scrub_reason(exc.strerror or exc, path)})
            continue
        finally:
            if fd >= 0:
                try:
                    os.close(fd)
                except OSError:
                    pass
        report['released'] += 1
        report['bytes'] += size
        report['kinds'][kind] = report['kinds'].get(kind, 0) + 1
    after = _cgroup_digest()
    report['cgroup_after'] = after
    delta = _digest_delta(before, after)
    if delta:
        report['cgroup_delta'] = delta
    if not report['kinds']:
        report.pop('kinds', None)
    report['duration_ms'] = round((time.monotonic() - started) * 1000, 3)
    return report


def log_release(report: dict, *, emit_event: bool = True) -> dict:
    """Log one bounded path-free report and forward a compact progress event."""
    try:
        logger.info('javsp-media-release %s', json.dumps(report, ensure_ascii=False, separators=(',', ':')))
    except Exception:  # pragma: no cover - logging must never break business work
        pass
    if emit_event:
        try:
            from javsp.progress import emit as progress_event
            progress_event('resource_release', **{
                key: report.get(key) for key in (
                    'operation', 'supported', 'attempted', 'released', 'skipped',
                    'failed', 'deduped', 'bytes', 'duration_ms', 'reason', 'kinds',
                    'cgroup_before', 'cgroup_after', 'cgroup_delta', 'failures',
                ) if report.get(key) is not None
            })
        except Exception:  # pragma: no cover
            pass
    return report


def release_and_log(paths, *, operation: str, task_id: str = '', roots=(), data_dir=None,
                    protected_roots=(), emit_event: bool = True) -> dict:
    report = release_files(paths, operation=operation, task_id=task_id, roots=roots,
                           data_dir=data_dir, protected_roots=protected_roots)
    return log_release(report, emit_event=emit_event)