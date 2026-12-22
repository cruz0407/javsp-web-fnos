"""Timely, complete release of a manual-verification Chromium session.

This module owns the Linux-only evidence and cleanup steps used by
``BrowserManager`` after a browser session ends (completed, cancelled, timed
out, scope closed or idle expiry):

* snapshot the cgroup memory counters and the session process list before and
  after the release so the operator can see ``file`` / ``active_file`` /
  ``anon`` drop and the process list reach zero;
* terminate every process of this session (profile marker, wrapper /
  chromedriver tree and their process groups) and confirm they are gone,
  escalating SIGTERM to SIGKILL when a helper refuses to exit;
* collect only the files this session actually opened: the Chromium and
  Chromedriver executables, the files mapped by this session's own process
  tree and the temporary profile/cache directories created for this launch;
* after every process has exited, drop those files' page cache pages with
  ``posix_fadvise(POSIX_FADV_DONTNEED)`` and delete the temporary profile
  directories.

Safety rules (see docs/reports/233-browser-release.md):

* never calls global ``drop_caches`` and never walks unrelated media, Go,
  Python, database or shared-host cache trees;
* a candidate file is skipped (and listed in the report) when it is under a
  protected data root, lives in a shared font/fontconfig cache, is not a
  regular file, was deleted, is still mapped by another live process, or when
  the platform/permissions do not allow fadvise;
* it only signals processes that were matched to this session by an explicit
  marker (``--user-data-dir`` / ``--disk-cache-dir`` / ``--crash-dumps-dir``),
  the session's wrapper PID tree or a process group whose every live member
  belongs to that tree. It never signals our own process or process group.

Every function degrades honestly when ``/proc``, cgroups or ``posix_fadvise``
are unavailable (Windows development hosts, unprivileged containers): the
report carries the explicit reason and no exception escapes.
"""
from __future__ import annotations

import errno
import json
import os
import shutil
import signal
import stat as stat_module
import sys
import tempfile
import time
from pathlib import Path

SESSION_PREFIX = 'javsp-chromium-'
RELEASE_LOG_PREFIX = 'javsp-browser-release '
MAX_REPORT_BYTES = 8000
MAX_LOG_BYTES = 1 << 20
MAX_PROFILE_FILES = 4000

SIGTERM = getattr(signal, 'SIGTERM', 15)
SIGKILL = getattr(signal, 'SIGKILL', 9)


def _my_pgrp():
    getter = getattr(os, 'getpgrp', None)
    if callable(getter):
        try:
            return int(getter())
        except OSError:
            return 0
    return 0


def _kill_group(pgrp, sig):
    killer = getattr(os, 'killpg', None)
    if not callable(killer):
        raise OSError(errno.ENOSYS, 'killpg unavailable')
    killer(pgrp, sig)


def _default_fadvise():
    return getattr(os, 'posix_fadvise', None)

# Process states that mean the task has exited; a zombie is not alive but is
# still visible in /proc until its parent (the reaping wrapper) collects it.
_DEAD_STATES = frozenset(('Z', 'X', 'x'))

# Cgroup memory.stat fields kept in the compact release report (the same
# names the in-app memory monitor writes; see go/internal/memmon).
_CGROUP_FIELDS = ('file', 'active_file', 'inactive_file', 'anon', 'active_anon',
                  'inactive_anon', 'shmem', 'kernel', 'sock', 'slab', 'file_mapped')

# Paths that must never be page-dropped even if a session process happened to
# map them: kernel pseudo files, mount/socket roots, operator media trees and
# the application data/vendor directories. Anything below these is reported as
# skipped instead of released.
_PROTECTED_PREFIXES: tuple[str, ...] = (
    '/proc', '/sys', '/dev', '/run', '/media', '/mnt', '/video',
    '/vol', '/tmp/.X11-unix', '/snap')
# Shared host caches that are not owned by this Chromium launch.
_SHARED_CACHE_PREFIXES: tuple[str, ...] = (
    '/usr/share/fonts', '/var/cache/fontconfig', '/etc/fonts', '/var/lib/fontconfig')


# --------------------------------------------------------------------------
# Small helpers
# --------------------------------------------------------------------------

def _realpath(path):
    try:
        return os.path.realpath(str(path))
    except (OSError, ValueError):
        return str(path)


def _under(path, root):
    if not root:
        return False
    path = os.path.normcase(str(path))
    root = os.path.normcase(str(root)).rstrip(os.sep) or os.sep
    return path == root or path.startswith(root + os.sep)


def protected_roots(extra=()):
    roots = list(_PROTECTED_PREFIXES)
    for name in ('JAVSP_WEB_DATA_DIR', 'JAVSP_VENDOR_DIR'):
        value = (os.environ.get(name) or '').strip()
        if value:
            roots.append(_realpath(value))
    roots.extend(_realpath(item) for item in extra if item)
    # Deduplicate, keep order deterministic for reports.
    seen = []
    for root in roots:
        if root and root not in seen:
            seen.append(root)
    return tuple(seen)


def _protected(path, roots):
    return any(_under(path, root) for root in roots)


def _shared_cache(path):
    return any(_under(path, root) for root in _SHARED_CACHE_PREFIXES)


def _read_text(path):
    with open(path, encoding='utf-8', errors='replace') as handle:
        return handle.read()


def _parse_kv_uint(text):
    values = {}
    for line in text.splitlines():
        parts = line.split()
        if len(parts) >= 2:
            try:
                values[parts[0]] = int(parts[1])
            except ValueError:
                continue
    return values


# --------------------------------------------------------------------------
# cgroup snapshot (same accounting the memory monitor uses)
# --------------------------------------------------------------------------

def _cgroup_candidates(proc_root, cgroup_root):
    """Yield candidate cgroup directories (v2 first then v1 memory)."""
    self_text = ''
    mount_text = ''
    try:
        self_text = _read_text(os.path.join(proc_root, 'self', 'cgroup'))
    except OSError:
        pass
    try:
        mount_text = _read_text(os.path.join(proc_root, 'self', 'mountinfo'))
    except OSError:
        pass
    v2_rel = ''
    v1_rel = ''
    for line in self_text.splitlines():
        parts = line.split(':', 2)
        if len(parts) != 3:
            continue
        hierarchy, controllers, path = parts
        if hierarchy == '0' and controllers == '':
            v2_rel = path
        elif 'memory' in controllers.split(','):
            v1_rel = path
    v2_mount = ''
    v1_mount = ''
    for line in mount_text.splitlines():
        fields = line.split(' - ', 1)
        if len(fields) != 2:
            continue
        head = fields[0].split()
        tail = fields[1].split()
        if len(head) < 5 or not tail:
            continue
        mount_point = head[4].replace('\\040', ' ')
        fstype = tail[0]
        if fstype == 'cgroup2':
            v2_mount = mount_point
        elif fstype == 'cgroup' and 'memory' in (tail[2].split(',') if len(tail) > 2 else []):
            v1_mount = mount_point
    candidates = []
    for base, mount, rel in ((cgroup_root, v2_mount or cgroup_root, v2_rel),
                             (cgroup_root, v1_mount, v1_rel)):
        if not base:
            continue
        rel = (rel or '').lstrip('/')
        for root in (mount, base):
            if not root:
                continue
            path = os.path.join(root, rel) if rel else root
            if path not in candidates:
                candidates.append(path)
    return candidates


def cgroup_snapshot(proc_root='/proc', cgroup_root='/sys/fs/cgroup', platform=None):
    """Return a compact, read-only cgroup memory snapshot.

    Never raises: a non-Linux host or an unreadable cgroup directory becomes
    ``{"available": false, "error": "<reason>"}``. Explicit fixture roots and
    an explicit ``platform`` let unit tests exercise the parser everywhere.
    """
    platform = sys.platform if platform is None else platform
    default_roots = proc_root == '/proc' and cgroup_root == '/sys/fs/cgroup'
    if not str(platform).startswith('linux') and default_roots:
        return {'available': False, 'error': f'cgroup 内存统计仅支持 Linux（当前平台 {platform}）'}
    try:
        candidates = _cgroup_candidates(proc_root, cgroup_root)
    except Exception as exc:  # noqa: BLE001 - diagnostics must never raise
        return {'available': False, 'error': f'cgroup 路径解析失败: {type(exc).__name__}'}
    for candidate in candidates:
        stat_path = os.path.join(candidate, 'memory.stat')
        try:
            raw = _read_text(stat_path)
        except OSError:
            continue
        kv = _parse_kv_uint(raw)
        if not kv:
            continue
        version = 1 if 'total_cache' in kv or 'total_rss' in kv else 2
        stat = {}
        for name in _CGROUP_FIELDS:
            value = kv.get(name)
            if value is None and version == 1:
                value = {
                    'file': kv.get('total_cache', kv.get('cache')),
                    'anon': kv.get('total_rss', kv.get('rss')),
                    'active_file': kv.get('active_file', kv.get('total_active_file')),
                    'inactive_file': kv.get('inactive_file', kv.get('total_inactive_file')),
                    'file_mapped': kv.get('mapped_file'),
                }.get(name)
            if value is not None:
                stat[name] = value
        snapshot = {'available': True, 'version': version, 'stat': stat}
        current_path = os.path.join(candidate, 'memory.current')
        if version == 2:
            try:
                snapshot['current'] = int(_read_text(current_path).strip())
            except (OSError, ValueError):
                pass
        else:
            try:
                snapshot['current'] = int(_read_text(os.path.join(candidate, 'memory.usage_in_bytes')).strip())
            except (OSError, ValueError):
                pass
        return snapshot
    return {'available': False, 'error': f'未找到可读的 cgroup memory.stat（{cgroup_root}）'}


# --------------------------------------------------------------------------
# /proc process discovery
# --------------------------------------------------------------------------

def _scan_proc(proc_root='/proc'):
    """Return {pid: info} for readable /proc entries (never raises)."""
    if not proc_root or not os.path.isdir(proc_root):
        return {}, 'proc 不可读或平台不支持'
    procs = {}
    try:
        names = os.listdir(proc_root)
    except OSError as exc:
        return {}, f'proc 列表读取失败（{type(exc).__name__}）'
    for name in names:
        if not name.isdigit():
            continue
        pid = int(name)
        base = os.path.join(proc_root, name)
        info = {'pid': pid, 'ppid': 0, 'pgrp': 0, 'state': '?', 'comm': '', 'rss_kb': None}
        try:
            stat_text = _read_text(os.path.join(base, 'stat'))
            close = stat_text.rindex(')')
            info['comm'] = stat_text[stat_text.index('(') + 1:close][:32]
            fields = stat_text[close + 2:].split()
            info['state'] = fields[0]
            info['ppid'] = int(fields[1])
            info['pgrp'] = int(fields[2])
        except (OSError, ValueError, IndexError):
            continue
        try:
            with open(os.path.join(base, 'cmdline'), 'rb') as handle:
                cmdline_raw = handle.read()
            info['_cmdline'] = [part.decode('utf-8', 'replace')
                                for part in cmdline_raw.split(b'\x00') if part]
        except OSError:
            info['_cmdline'] = []
        try:
            for line in _read_text(os.path.join(base, 'status')).splitlines():
                if line.startswith('VmRSS:'):
                    info['rss_kb'] = int(line.split()[1])
                    break
        except (OSError, ValueError, IndexError):
            pass
        procs[pid] = info
    if not procs:
        return {}, 'proc 中未读到任何进程'
    return procs, ''


def _public_proc(info):
    return {key: info.get(key) for key in ('pid', 'ppid', 'pgrp', 'state', 'comm', 'rss_kb')}


def _session_roots(meta):
    meta = meta or {}
    roots = []
    for key in ('base_dir', 'profile_dir', 'cache_dir', 'crash_dir'):
        value = meta.get(key)
        if value and value not in roots:
            roots.append(str(value))
    return roots


def _session_seeds(procs, meta):
    """Processes explicitly attributed to this session.

    The markers are the temporary directories created for this one launch
    (passed as --user-data-dir / --disk-cache-dir / --crash-dumps-dir) plus
    the ReapingChromeService wrapper PID whose child is this session's
    Chromedriver. A shared executable path alone is not a marker: another
    concurrent session uses the same Chromium binary.
    """
    meta = meta or {}
    markers = [item for item in _session_roots(meta) if item]
    seeds = set()
    wrapper = meta.get('wrapper_pid')
    if isinstance(wrapper, int) and wrapper in procs:
        seeds.add(wrapper)
    for pid, info in procs.items():
        if pid == os.getpid():
            continue
        cmdline = info.get('_cmdline') or []
        if not cmdline:
            continue
        if any(marker and any(marker in arg for arg in cmdline) for marker in markers):
            seeds.add(pid)
    return seeds


def session_processes(meta, proc_root='/proc'):
    """Processes belonging to this browser session (live and zombies).

    Attribution: explicit profile/cache markers from this launch, the
    ReapingChromeService wrapper PID tree, and the process groups whose every
    member is already attributed (a Chromedriver session group). Returns
    ``(list, error)``.
    """
    procs, error = _scan_proc(proc_root)
    if not procs:
        return [], error
    my_pid = os.getpid()
    my_pgrp = _my_pgrp()
    children = {}
    for pid, info in procs.items():
        children.setdefault(info.get('ppid'), []).append(pid)

    def descendants(seed_pids):
        seen = set()
        stack = list(seed_pids)
        while stack:
            pid = stack.pop()
            if pid in seen or pid not in procs:
                continue
            seen.add(pid)
            stack.extend(children.get(pid, []))
        return seen

    seeds = _session_seeds(procs, meta)
    if not seeds:
        return [], ''
    members = descendants(seeds)
    # Expand process groups led by an attributed member (Chromedriver creates
    # its own session, Chromium helpers share its group) and groups whose
    # every live member is already attributed. This catches helpers that left
    # the parent tree (reparented after their parent died) while staying in
    # the session's Chromedriver group. Our own group is never expanded.
    group_members = {}
    for pid, info in procs.items():
        group_members.setdefault(info.get('pgrp'), []).append(pid)
    driver_binary = _realpath((meta or {}).get('driver_binary') or '')
    changed = True
    while changed:
        changed = False
        for pgrp in {procs[pid].get('pgrp') for pid in members if pid in procs}:
            if not pgrp or pgrp <= 1 or pgrp == my_pgrp:
                continue
            peers = set(group_members.get(pgrp, []))
            if not peers:
                continue
            led_by_session = pgrp in members
            exclusive = peers <= members
            leader = procs.get(pgrp)
            leader_cmdline = (leader or {}).get('_cmdline') or []
            led_by_driver = bool(
                driver_binary and leader_cmdline
                and _realpath(leader_cmdline[0]) == driver_binary)
            if led_by_session or exclusive or led_by_driver:
                before = len(members)
                members |= peers
                members |= descendants(peers)
                if len(members) != before:
                    changed = True
    members.discard(my_pid)
    rows = []
    for pid in sorted(members):
        info = procs.get(pid)
        if info is not None:
            rows.append(_public_proc(info))
    return rows, ''


# --------------------------------------------------------------------------
# Candidate file collection and page-cache release
# --------------------------------------------------------------------------

def _read_maps(pid, proc_root='/proc'):
    """Return (paths, error) of file-backed mappings for one PID."""
    paths = set()
    maps_path = os.path.join(proc_root, str(pid), 'maps')
    try:
        text = _read_text(maps_path)
    except OSError as exc:
        return paths, f'maps 不可读（{type(exc).__name__}）'
    for line in text.splitlines():
        parts = line.split(None, 5)
        if len(parts) < 6:
            continue
        raw = parts[5].strip()
        if not raw or not os.path.isabs(raw):
            continue
        # Keep "(deleted)" mappings so the report can list them as not
        # releasable instead of silently dropping them.
        paths.add(raw)
    try:
        exe = os.readlink(os.path.join(proc_root, str(pid), 'exe'))
        if os.path.isabs(exe) and not exe.endswith(' (deleted)'):
            paths.add(exe)
    except OSError:
        pass
    return paths, ''


def mapped_files(pids, proc_root='/proc'):
    """Union of file paths mapped by the given pids (dict pid -> set or error list)."""
    result = set()
    errors = []
    for pid in sorted(set(int(pid) for pid in pids if pid)):
        paths, error = _read_maps(pid, proc_root)
        result |= paths
        if error:
            errors.append(error)
    return result, errors


def _walk_profile_files(roots, limit=MAX_PROFILE_FILES):
    files = []
    errors = []
    for root in roots:
        if not root or not os.path.isdir(root):
            continue
        for current, dirs, names in os.walk(root, followlinks=False):
            dirs.sort()
            for name in sorted(names):
                path = os.path.join(current, name)
                try:
                    if os.path.isfile(path) and not os.path.islink(path):
                        files.append(path)
                except OSError:
                    continue
                if len(files) >= limit:
                    errors.append(f'临时目录文件超过上限 {limit}，其余未采集')
                    return files, errors
    return files, errors


def _is_elf(path):
    try:
        with open(path, 'rb') as handle:
            return handle.read(4) == b'\x7fELF'
    except OSError:
        return False


def collect_candidates(meta, processes, proc_root='/proc', extra_protected=()):
    """Collect the precise file set this session opened.

    Returns a dict:
      ``entries``: list of {path, kind, size} candidates (realpaths, sorted)
      ``skipped``: list of {path, reason} for candidates excluded by policy
      ``limitations``: list of strings (e.g. /proc maps unreadable)
    """
    meta = meta or {}
    roots = protected_roots(extra_protected)
    profile_roots = [_realpath(meta.get(key)) for key in ('profile_dir', 'cache_dir', 'crash_dir')
                     if meta.get(key)]
    explicit = {}
    for key, kind in (('binary', 'executable'), ('driver_binary', 'executable')):
        value = meta.get(key)
        if value:
            explicit[_realpath(value)] = kind
    candidates = {}

    def add(path, kind):
        real = _realpath(path)
        if not real or not os.path.isabs(real):
            return
        if _protected(real, roots) or _protected(path, roots):
            skipped.append({'path': real, 'reason': 'protected_data_root'})
            return
        if _shared_cache(real) or _shared_cache(path):
            skipped.append({'path': real, 'reason': 'shared_host_cache'})
            return
        if real not in candidates:
            candidates[real] = kind

    skipped = []
    limitations = []
    # The temporary profile/cache directories created for this launch.
    profile_files, walk_errors = _walk_profile_files(
        [meta.get(key) for key in ('profile_dir', 'cache_dir', 'crash_dir')])
    limitations.extend(walk_errors)
    for path in profile_files:
        real = _realpath(path)
        if any(_under(real, base) for base in profile_roots):
            candidates[real] = 'profile'
        else:
            skipped.append({'path': real, 'reason': 'outside_session_prefix'})
    for path, kind in explicit.items():
        add(path, kind)

    # Files the session's own processes mapped (executables, shared libraries,
    # Chromium resources such as .pak/.bin/locale files and the profile files
    # currently mmapped by Chromium).
    pids = [proc['pid'] for proc in processes if proc.get('pid')]
    mapped, map_errors = mapped_files(pids, proc_root)
    for error in map_errors[:4]:
        limitations.append(f'进程 maps 读取不完整: {error}')
    if not pids:
        limitations.append('没有会话进程可读取 maps，仅采集可执行文件与临时目录')
    for path in sorted(mapped):
        if path.endswith(' (deleted)'):
            skipped.append({'path': path, 'reason': 'deleted'})
            continue
        real = _realpath(path)
        # Policy checks come before existence: a protected data root or a
        # shared host cache is excluded by prefix regardless of the file. Check
        # the raw /proc path too so a symlinked mount cannot hide the prefix.
        if _protected(real, roots) or _protected(path, roots):
            skipped.append({'path': real, 'reason': 'protected_data_root'})
            continue
        if _shared_cache(real) or _shared_cache(path):
            skipped.append({'path': real, 'reason': 'shared_host_cache'})
            continue
        if any(_under(real, base) for base in profile_roots):
            if os.path.isfile(real) and not os.path.islink(real):
                candidates[real] = 'profile'
            else:
                skipped.append({'path': real, 'reason': 'not_regular_file'})
            continue
        if not os.path.isfile(real) or os.path.islink(real):
            skipped.append({'path': real, 'reason': 'not_regular_file'})
            continue
        # Only files that are this session's executables or mapped
        # libraries/resources.
        kind = 'executable' if real in explicit else ('library' if _is_elf(real) else 'resource')
        if real not in candidates:
            candidates[real] = kind
    entries = []
    for real in sorted(candidates):
        try:
            size = os.path.getsize(real)
        except OSError:
            skipped.append({'path': real, 'reason': 'not_regular_file'})
            continue
        entries.append({'path': real, 'kind': candidates[real], 'size': size})
    return {'entries': entries, 'skipped': skipped, 'limitations': limitations}


def mapped_by_other_processes(paths, exclude_pids, proc_root='/proc', proc_paths=None):
    """Subset of ``paths`` currently mapped by a live process outside this session."""
    wanted_map = {}
    for path in paths:
        wanted_map[_realpath(path)] = path
    wanted = set(wanted_map)
    if not wanted:
        return set(), []
    procs, error = _scan_proc(proc_root)
    if proc_paths is not None:
        # Test seam: caller supplies {pid: set(paths)} and live states.
        procs = proc_paths
        error = ''
    exclude = set(int(pid) for pid in exclude_pids if pid)
    mine = os.getpid()
    blocked = set()
    unreadable = 0
    for pid, info in (procs or {}).items():
        if pid in exclude or pid == mine:
            continue
        if isinstance(info, dict) and info.get('state') in _DEAD_STATES:
            continue
        mapped = info.get('_mapped') if isinstance(info, dict) else None
        if mapped is None:
            mapped, map_error = _read_maps(pid, proc_root)
            if map_error:
                unreadable += 1
                continue
        for path in mapped:
            real = _realpath(path)
            original = wanted_map.get(real)
            if original is not None:
                blocked.add(original)
    return blocked, ([f'其他进程 maps 不可读 {unreadable} 个'] if unreadable else [])


def release_pages(entries, fadvise=None, advice=None):
    """Drop page cache for the given regular files with posix_fadvise.

    Degrades with an explicit reason on non-POSIX hosts; permission/IO
    failures are recorded per file and never abort the remaining files.
    """
    entries = list(entries or [])
    if fadvise is None:
        fadvise = _default_fadvise()
    if fadvise is None:
        return {
            'supported': False, 'platform': sys.platform,
            'reason': f'posix_fadvise 不可用（平台 {sys.platform}）',
            'attempted': 0, 'released': 0, 'bytes': 0,
            'released_paths': [], 'failed': [], 'skipped': [],
        }
    if advice is None:
        advice = getattr(os, 'POSIX_FADV_DONTNEED', 4)
    result = {
        'supported': True, 'platform': sys.platform,
        'advice': 'POSIX_FADV_DONTNEED', 'attempted': 0,
        'released': 0, 'bytes': 0, 'released_paths': [],
        'failed': [], 'skipped': [],
    }
    for entry in entries:
        path = entry.get('path') if isinstance(entry, dict) else str(entry)
        kind = entry.get('kind', '') if isinstance(entry, dict) else ''
        if not path:
            continue
        try:
            stat_result = os.stat(path)
        except OSError as exc:
            result['skipped'].append({'path': path, 'reason': f'stat 失败: {errno.errorcode.get(exc.errno, exc.errno)}'})
            continue
        if not stat_module.S_ISREG(stat_result.st_mode):
            result['skipped'].append({'path': path, 'reason': 'not_regular_file'})
            continue
        result['attempted'] += 1
        fd = -1
        try:
            fd = os.open(path, os.O_RDONLY)
            fadvise(fd, 0, 0, advice)
        except (OSError, ValueError) as exc:
            reason = errno.errorcode.get(getattr(exc, 'errno', None), type(exc).__name__)
            result['failed'].append({'path': path, 'kind': kind, 'reason': str(reason)})
            continue
        else:
            result['released'] += 1
            result['bytes'] += int(stat_result.st_size)
            if len(result['released_paths']) < 64:
                result['released_paths'].append({'path': path, 'kind': kind, 'size': int(stat_result.st_size)})
        finally:
            if fd >= 0:
                try:
                    os.close(fd)
                except OSError:
                    pass
    return result


# --------------------------------------------------------------------------
# Process termination with confirmation (SIGTERM then SIGKILL)
# --------------------------------------------------------------------------

def _signal_processes(procs, live_pids, sig, signal_fn, my_pid, my_pgrp):
    """Signal only this session's processes and session-exclusive groups."""
    sent = []
    errors = []
    if isinstance(procs, (list, tuple)):
        procs = {proc.get('pid'): proc for proc in procs if isinstance(proc, dict)}
    procs = procs or {}
    targets = set(int(pid) for pid in live_pids if pid is not None)
    targets.discard(my_pid)
    if not targets:
        return sent, errors

    def send_pid(pid):
        try:
            if signal_fn is not None:
                signal_fn('pid', pid, sig)
            else:
                os.kill(pid, sig)
            sent.append({'target': 'pid', 'pid': pid, 'signal': int(sig)})
        except ProcessLookupError:
            pass
        except PermissionError as exc:
            errors.append({'target': 'pid', 'pid': pid, 'error': f'PermissionError: {exc}'})
        except OSError as exc:
            if exc.errno not in (errno.ESRCH,):
                errors.append({'target': 'pid', 'pid': pid, 'error': type(exc).__name__})

    # Group kill only when every known live member of the group is a target
    # and the group is not ours (never touch the bridge/server process group).
    by_group = {}
    for pid, info in (procs or {}).items():
        by_group.setdefault(info.get('pgrp', 0), []).append((pid, info))
    for pgrp, members in sorted(by_group.items(), key=lambda pair: (pair[0] or 0)):
        if not pgrp or pgrp <= 1 or pgrp == my_pgrp:
            continue
        group_pids = {pid for pid, info in members if info.get('state') not in _DEAD_STATES}
        if not group_pids or not (group_pids <= targets):
            continue
        try:
            if signal_fn is not None:
                signal_fn('pgrp', pgrp, sig)
            else:
                _kill_group(pgrp, sig)
            sent.append({'target': 'pgrp', 'pgrp': pgrp, 'signal': int(sig)})
        except ProcessLookupError:
            pass
        except PermissionError as exc:
            errors.append({'target': 'pgrp', 'pgrp': pgrp, 'error': f'PermissionError: {exc}'})
        except OSError as exc:
            if exc.errno != errno.ESRCH:
                errors.append({'target': 'pgrp', 'pgrp': pgrp, 'error': type(exc).__name__})
    # Always signal each PID individually too: a process may have escaped the
    # group or joined between the scan and killpg, and killpg requires every
    # known live member to be a target (unrelated group peers are never hit).
    for pid in sorted(targets):
        send_pid(pid)
    return sent, errors


def terminate_process_tree(discover, *, grace=0.25, term_timeout=2.5,
                           kill_timeout=2.5, signal_fn=None,
                           clock=time.monotonic, sleep=time.sleep,
                           my_pid=None, my_pgrp=None, on_snapshot=None):
    """Confirm a session tree is gone, escalating SIGTERM -> SIGKILL.

    ``discover()`` returns the current session process list (rescanning /proc
    on every call so children forked after the first scan are seen).
    Returns a structured report; never raises for signal failures.
    """
    my_pid = os.getpid() if my_pid is None else my_pid
    if my_pgrp is None:
        my_pgrp = _my_pgrp()
    term_sent = []
    kill_sent = []
    errors = []

    def snapshot():
        procs = list(discover() or [])
        if on_snapshot is not None:
            try:
                on_snapshot(procs)
            except Exception:  # noqa: BLE001 - evidence hook must not abort cleanup
                pass
        live = [proc for proc in procs if proc.get('pid') != my_pid
                and proc.get('state') not in _DEAD_STATES]
        zombies = [proc for proc in procs if proc.get('state') == 'Z']
        return procs, live, zombies

    def wait_empty(limit):
        deadline = clock() + max(0.0, float(limit))
        procs, live, zombies = snapshot()
        while live and clock() < deadline:
            sleep(0.02)
            procs, live, zombies = snapshot()
        return procs, live, zombies

    started = clock()
    procs, live, zombies = wait_empty(grace)
    escalated = False
    if live:
        live_pids = [proc['pid'] for proc in live]
        sent, errs = _signal_processes(procs, live_pids, SIGTERM, signal_fn, my_pid, my_pgrp)
        term_sent.extend(sent)
        errors.extend(errs)
        procs, live, zombies = wait_empty(term_timeout)
    if live:
        escalated = True
        live_pids = [proc['pid'] for proc in live]
        sent, errs = _signal_processes(procs, live_pids, SIGKILL, signal_fn, my_pid, my_pgrp)
        kill_sent.extend(sent)
        errors.extend(errs)
        procs, live, zombies = wait_empty(kill_timeout)
    return {
        'ok': not live,
        'escalated': escalated,
        'term_sent': term_sent,
        'kill_sent': kill_sent,
        'errors': errors,
        'remaining': [_public_proc(proc) for proc in live],
        'zombies': [_public_proc(proc) for proc in zombies],
        'elapsed_ms': round((clock() - started) * 1000.0, 1),
    }


# --------------------------------------------------------------------------
# Temporary profile directories
# --------------------------------------------------------------------------

def is_own_profile_dir(path):
    """True only for a directory this module created (prefix under temp root)."""
    if not path:
        return False
    real = _realpath(path)
    temp_roots = {_realpath(tempfile.gettempdir()), _realpath('/tmp')}
    parent = _realpath(os.path.dirname(real))
    name = os.path.basename(real)
    return parent in temp_roots and name.startswith(SESSION_PREFIX)


def remove_session_dirs(meta, attempts=3, sleep=time.sleep):
    """Delete the temporary profile/cache directories created for one session."""
    meta = meta or {}
    base = meta.get('base_dir')
    report = {'removed': True, 'path': str(base or ''), 'errors': []}
    if not base:
        report['removed'] = False
        report['reason'] = 'no_session_dir'
        return report
    if not is_own_profile_dir(base):
        report['removed'] = False
        report['reason'] = 'unsafe_prefix_refused'
        return report
    last_error = ''
    for attempt in range(max(1, int(attempts))):
        if not os.path.exists(base):
            report['removed'] = True
            report['attempts'] = attempt
            return report
        try:
            shutil.rmtree(base)
            report['removed'] = True
            report['attempts'] = attempt + 1
            return report
        except FileNotFoundError:
            report['removed'] = True
            report['attempts'] = attempt + 1
            return report
        except OSError as exc:
            last_error = f'{type(exc).__name__}: {exc}'
            if attempt + 1 < max(1, int(attempts)):
                sleep(0.1)
    if not os.path.exists(base):
        report['removed'] = True
    else:
        report['removed'] = False
        report['errors'].append(last_error or 'remove_failed')
    report['attempts'] = max(1, int(attempts))
    return report


# --------------------------------------------------------------------------
# Compact report logging
# --------------------------------------------------------------------------

def _compact_cgroup(snapshot):
    if not isinstance(snapshot, dict):
        return snapshot
    if not snapshot.get('available'):
        return {'available': False, 'error': snapshot.get('error', '')}
    stat = snapshot.get('stat') or {}
    return {
        'available': True,
        'version': snapshot.get('version'),
        'current': snapshot.get('current'),
        'stat': {name: stat.get(name) for name in _CGROUP_FIELDS if name in stat},
    }


def _bounded(report):
    """Keep the serialized report under the line cap without hiding its core."""
    text = json.dumps(report, ensure_ascii=False, separators=(',', ':'))
    if len(text.encode('utf-8')) <= MAX_REPORT_BYTES:
        return text
    trimmed = json.loads(json.dumps(report, ensure_ascii=False))
    files = trimmed.get('files')
    if isinstance(files, dict):
        for name in ('released_paths', 'skipped', 'failed'):
            if isinstance(files.get(name), list):
                files[name] = files[name][:8]
        fadvise_section = files.get('fadvise')
        if isinstance(fadvise_section, dict):
            for name in ('released_paths', 'skipped', 'failed'):
                if isinstance(fadvise_section.get(name), list):
                    fadvise_section[name] = fadvise_section[name][:6]
        if isinstance(files.get('limitations'), list):
            files['limitations'] = files['limitations'][:6]
    for key in ('processes_before', 'processes_after', 'zombies_after'):
        if isinstance(trimmed.get(key), list):
            trimmed[key] = trimmed[key][:8]
    trimmed['truncated'] = True
    text = json.dumps(trimmed, ensure_ascii=False, separators=(',', ':'))
    if len(text.encode('utf-8')) <= MAX_REPORT_BYTES:
        return text
    minimal = {key: trimmed.get(key) for key in (
        'event', 'ts', 'reason', 'ok', 'duration_ms', 'cgroup',
        'processes', 'fadvise', 'cleanup')}
    minimal['truncated'] = True
    return json.dumps(minimal, ensure_ascii=False, separators=(',', ':'))


def _append_release_log(line, path):
    try:
        size = os.path.getsize(path)
    except OSError:
        size = 0
    try:
        if size + len(line.encode('utf-8')) + 1 > MAX_LOG_BYTES and size > 0:
            backup = path + '.1'
            try:
                os.replace(path, backup)
            except OSError:
                pass
        with open(path, 'a', encoding='utf-8') as handle:
            handle.write(line + '\n')
    except OSError:
        pass


def emit_report(report, stream=None, log_path=None):
    """Print one compact JSON evidence line and append to the optional log."""
    report = dict(report)
    report.setdefault('event', 'browser_release')
    report.setdefault('ts', time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()))
    # Normalise cgroup fields and bound the line size.
    for key in ('cgroup_before', 'cgroup_after_exit', 'cgroup_after'):
        if key in report:
            report[key] = _compact_cgroup(report[key])
    line = RELEASE_LOG_PREFIX + _bounded(report)
    target = stream if stream is not None else sys.stderr
    try:
        print(line, file=target, flush=True)
    except (OSError, ValueError):
        pass
    if log_path is None:
        log_path = os.environ.get('JAVSP_BROWSER_RELEASE_LOG', '').strip()
    if not log_path:
        data_dir = (os.environ.get('JAVSP_WEB_DATA_DIR') or '').strip()
        if data_dir and os.path.isdir(data_dir):
            log_path = os.path.join(data_dir, 'browser-release.jsonl')
    if log_path:
        _append_release_log(line, log_path)
    return line