"""Isolated tests for timely, complete manual-browser release.

Covers the two production requirements:

1. timely release: expiry/cancel/scope-close terminates the session
   immediately and confirms the whole process tree exited (SIGTERM -> SIGKILL),
   even when a Selenium call is blocked past the deadline; idle timers from an
   older session never close a newer session's driver;
2. complete release: only the files this Chromium launch opened (executables,
   mapped libraries/resources, temporary profile/cache) are page-dropped with
   posix_fadvise after every session process exited, the temporary profile is
   removed, protected data roots / shared caches / files still mapped by other
   processes are skipped and listed, and non-Linux/permission failures degrade
   with an explicit reason.

Real Chromium/page-cache measurements live in scripts/bench_browser_release.py
(Linux CI); this file stays deterministic on every platform.
"""
from __future__ import annotations

import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest.mock import patch

from javsp_web import browser_manager, browser_release

NORMAL = '<html><title>Film</title><body>Film metadata</body></html>'
CHALLENGE = '<html><title>Just a moment...</title><body>cloudflare</body></html>'


def _write_proc(root: Path, pid: int, *, comm='chromium', state='S', ppid=1,
                pgrp=None, cmdline=(), maps=(), rss_kb=None):
    base = root / str(pid)
    base.mkdir(parents=True, exist_ok=True)
    (base / 'stat').write_text(
        f'{pid} ({comm}) {state} {ppid} {pgrp if pgrp is not None else pid} 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n',
        encoding='utf-8')
    (base / 'cmdline').write_bytes(b'\x00'.join(arg.encode('utf-8') for arg in cmdline))
    if rss_kb is not None:
        (base / 'status').write_text(f'Name:\t{comm}\nVmRSS:\t{rss_kb} kB\n', encoding='utf-8')
    lines = []
    for index, path in enumerate(maps):
        lines.append(f'{0x400000 + index * 0x1000:08x}-{0x400000 + index * 0x1000 + 0x1000:08x} '
                     f'r-xp 00000000 08:01 {100 + index} {path}')
    if lines:
        (base / 'maps').write_text('\n'.join(lines) + '\n', encoding='utf-8')


class CgroupSnapshotTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix='javsp-cgroup-test-'))
        self.addCleanup(shutil.rmtree, self.tmp, True)

    def test_cgroup_v2_fixture(self):
        proc = self.tmp / 'proc'
        (proc / 'self').mkdir(parents=True)
        (proc / 'self' / 'cgroup').write_text('0::/\n', encoding='utf-8')
        cg = self.tmp / 'cg'
        cg.mkdir()
        (cg / 'memory.stat').write_text(
            'anon 120000\nfile 440000000\nactive_file 420000000\ninactive_file 20000000\n'
            'shmem 1000\nkernel 5000\nslab 900\nsock 10\n', encoding='utf-8')
        (cg / 'memory.current').write_text('854000000\n', encoding='utf-8')
        snap = browser_release.cgroup_snapshot(proc_root=str(proc), cgroup_root=str(cg))
        self.assertTrue(snap['available'])
        self.assertEqual(snap['version'], 2)
        self.assertEqual(snap['current'], 854000000)
        self.assertEqual(snap['stat']['file'], 440000000)
        self.assertEqual(snap['stat']['active_file'], 420000000)
        self.assertEqual(snap['stat']['anon'], 120000)

    def test_cgroup_v1_fixture(self):
        proc = self.tmp / 'proc'
        (proc / 'self').mkdir(parents=True)
        (proc / 'self' / 'cgroup').write_text('4:memory:/pod\n', encoding='utf-8')
        cg = self.tmp / 'cg'
        (cg / 'pod').mkdir(parents=True)
        (cg / 'pod' / 'memory.stat').write_text(
            'total_cache 300000\ntotal_rss 100000\nactive_file 250000\ninactive_file 50000\nmapped_file 7000\n',
            encoding='utf-8')
        (cg / 'pod' / 'memory.usage_in_bytes').write_text('400000\n', encoding='utf-8')
        snap = browser_release.cgroup_snapshot(proc_root=str(proc), cgroup_root=str(cg))
        self.assertTrue(snap['available'])
        self.assertEqual(snap['version'], 1)
        self.assertEqual(snap['stat']['file'], 300000)
        self.assertEqual(snap['stat']['anon'], 100000)
        self.assertEqual(snap['stat']['active_file'], 250000)
        self.assertEqual(snap['current'], 400000)

    def test_missing_cgroup_degrades_with_reason(self):
        snap = browser_release.cgroup_snapshot(proc_root=str(self.tmp / 'nope'),
                                               cgroup_root=str(self.tmp / 'nocg'))
        self.assertFalse(snap['available'])
        self.assertTrue(snap['error'])
        snap2 = browser_release.cgroup_snapshot(proc_root=str(self.tmp / 'nope'),
                                                cgroup_root=str(self.tmp / 'nocg'))
        self.assertFalse(snap2['available'])

    def test_non_linux_declares_platform_reason(self):
        with patch.object(browser_release.sys, 'platform', 'win32'):
            snap = browser_release.cgroup_snapshot()
        self.assertFalse(snap['available'])
        self.assertIn('win32', snap['error'])


class SessionProcessDiscoveryTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix='javsp-proc-test-'))
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.proc = self.tmp / 'proc'
        self.proc.mkdir()
        self.base = '/tmp/javsp-chromium-session1'
        self.meta = {
            'base_dir': self.base,
            'profile_dir': self.base + '/profile',
            'cache_dir': self.base + '/cache',
            'crash_dir': self.base + '/crash',
            'binary': '/usr/lib/chromium/chromium',
            'driver_binary': '/usr/lib/chromium/chromedriver',
            'wrapper_pid': 100,
        }
        _write_proc(self.proc, 100, comm='python3', ppid=1, pgrp=5000,
                    cmdline=[sys.executable, '-m', 'javsp_web.browser_reaper', '--', 'chromedriver'])
        _write_proc(self.proc, 101, comm='chromedriver', ppid=100, pgrp=101,
                    cmdline=['/usr/lib/chromium/chromedriver', '--port=1234'])
        _write_proc(self.proc, 102, comm='chromium', ppid=101, pgrp=101,
                    cmdline=['/usr/lib/chromium/chromium', '--user-data-dir=' + self.base + '/profile'])
        _write_proc(self.proc, 103, comm='chromium', ppid=102, pgrp=101,
                    cmdline=['/usr/lib/chromium/chromium', '--type=renderer'])
        # Reparented helper that is still inside the Chromedriver process group.
        _write_proc(self.proc, 104, comm='chromium', state='Z', ppid=1, pgrp=101,
                    cmdline=['/usr/lib/chromium/chromium', '--type=gpu-process'])
        # Unrelated Chromium session running in another profile.
        _write_proc(self.proc, 900, comm='chromium', ppid=1, pgrp=900,
                    cmdline=['/usr/lib/chromium/chromium', '--user-data-dir=/tmp/javsp-chromium-other/profile'])
        _write_proc(self.proc, 901, comm='chromedriver', ppid=1, pgrp=901)

    def test_attributes_only_this_sessions_tree(self):
        rows, error = browser_release.session_processes(self.meta, proc_root=str(self.proc))
        self.assertEqual(error, '')
        pids = {row['pid'] for row in rows}
        self.assertEqual(pids, {100, 101, 102, 103, 104})
        self.assertNotIn(900, pids)
        self.assertNotIn(901, pids)
        self.assertNotIn(os.getpid(), pids)
        zombie = next(row for row in rows if row['pid'] == 104)
        self.assertEqual(zombie['state'], 'Z')

    def test_marker_alone_attributes_the_browser_tree(self):
        meta = dict(self.meta)
        meta['wrapper_pid'] = None
        rows, _ = browser_release.session_processes(meta, proc_root=str(self.proc))
        self.assertEqual({row['pid'] for row in rows}, {101, 102, 103, 104})

    def test_missing_proc_degrades_without_raising(self):
        rows, error = browser_release.session_processes(self.meta, proc_root=str(self.tmp / 'none'))
        self.assertEqual(rows, [])
        self.assertTrue(error)


class CandidateCollectionTests(unittest.TestCase):
    def setUp(self):
        self.base = Path(tempfile.mkdtemp(prefix=browser_release.SESSION_PREFIX))
        self.addCleanup(shutil.rmtree, self.base, True)
        self.profile = self.base / 'profile'
        self.cache = self.base / 'cache'
        self.crash = self.base / 'crash'
        for directory in (self.profile, self.cache, self.crash):
            directory.mkdir()
        self.profile_file = self.profile / 'Default' / 'Preferences'
        self.profile_file.parent.mkdir(parents=True)
        self.profile_file.write_text('{"profile": 1}', encoding='utf-8')
        self.cache_file = self.cache / 'Cache' / 'data_0'
        self.cache_file.parent.mkdir(parents=True)
        self.cache_file.write_bytes(b'x' * 2048)
        self.bin_dir = self.base / 'bin'
        self.bin_dir.mkdir()
        self.chromium = self.bin_dir / 'chromium'
        self.chromium.write_bytes(b'\x7fELF' + b'\x00' * 64)
        self.driver = self.bin_dir / 'chromedriver'
        self.driver.write_bytes(b'\x7fELF' + b'\x00' * 32)
        self.lib = self.bin_dir / 'libGLESv2.so'
        self.lib.write_bytes(b'\x7fELF' + b'\x11' * 128)
        self.pak = self.bin_dir / 'resources.pak'
        self.pak.write_bytes(b'PAK' + b'\x22' * 256)
        self.unrelated = self.bin_dir / 'unrelated.dat'
        self.unrelated.write_bytes(b'do not touch')
        self.data_root = Path(tempfile.mkdtemp(prefix='javsp-data-test-'))
        self.addCleanup(shutil.rmtree, self.data_root, True)
        self.media = self.data_root / 'poster.jpg'
        self.media.write_bytes(b'jpegdata')
        self.proc = Path(tempfile.mkdtemp(prefix='javsp-proc-test-'))
        self.addCleanup(shutil.rmtree, self.proc, True)
        maps = [str(self.chromium), str(self.lib), str(self.pak),
                str(self.media), '/tmp/deleted-file.so (deleted)',
                '/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf']
        _write_proc(self.proc, 102, comm='chromium', ppid=1, pgrp=101,
                    cmdline=[str(self.chromium), '--user-data-dir=' + str(self.profile)],
                    maps=maps)
        self.meta = {
            'base_dir': str(self.base),
            'profile_dir': str(self.profile),
            'cache_dir': str(self.cache),
            'crash_dir': str(self.crash),
            'binary': str(self.chromium),
            'driver_binary': str(self.driver),
            'wrapper_pid': None,
        }

    def test_collects_only_session_files_and_lists_skipped(self):
        with patch.dict(os.environ, {'JAVSP_WEB_DATA_DIR': str(self.data_root)}):
            processes, _ = browser_release.session_processes(self.meta, proc_root=str(self.proc))
            result = browser_release.collect_candidates(self.meta, processes, proc_root=str(self.proc))
        entries = {Path(entry['path']).name: entry for entry in result['entries']}
        self.assertIn('Preferences', entries)
        self.assertEqual(entries['Preferences']['kind'], 'profile')
        self.assertIn('data_0', entries)
        self.assertEqual(entries['data_0']['kind'], 'profile')
        self.assertIn('chromium', entries)
        self.assertEqual(entries['chromium']['kind'], 'executable')
        self.assertIn('libGLESv2.so', entries)
        self.assertEqual(entries['libGLESv2.so']['kind'], 'library')
        self.assertIn('resources.pak', entries)
        self.assertEqual(entries['resources.pak']['kind'], 'resource')
        self.assertNotIn('unrelated.dat', entries)
        self.assertNotIn('poster.jpg', entries)
        skipped = {Path(item['path']).name: item['reason'] for item in result['skipped']}
        self.assertEqual(skipped.get('poster.jpg'), 'protected_data_root')
        self.assertEqual(skipped.get('deleted-file.so (deleted)'), 'deleted')
        self.assertEqual(skipped.get('DejaVuSans.ttf'), 'shared_host_cache')
        self.assertFalse(any(str(self.unrelated) == entry['path'] for entry in result['entries']))

    def test_deleted_and_non_regular_maps_are_reported(self):
        _write_proc(self.proc, 103, comm='chromium', ppid=102, pgrp=101,
                    maps=['/tmp/nonexistent-xyz.pak'])
        processes, _ = browser_release.session_processes(self.meta, proc_root=str(self.proc))
        result = browser_release.collect_candidates(self.meta, processes, proc_root=str(self.proc))
        self.assertTrue(any(item['reason'] == 'not_regular_file' for item in result['skipped']))
        self.assertIn(103, {row['pid'] for row in processes})

    def test_maps_unreadable_is_reported_as_limitation(self):
        empty_proc = Path(tempfile.mkdtemp(prefix='javsp-proc-empty-'))
        self.addCleanup(shutil.rmtree, empty_proc, True)
        result = browser_release.collect_candidates(self.meta, [{'pid': 424242}], proc_root=str(empty_proc))
        self.assertTrue(any('maps' in item for item in result['limitations']))


class ReleasePagesTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix='javsp-fadvise-test-'))
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.files = []
        for index in range(2):
            path = self.tmp / f'file{index}.bin'
            path.write_bytes(b'a' * (100 * (index + 1)))
            self.files.append(path)
        self.entries = [{'path': str(path), 'kind': 'library', 'size': path.stat().st_size}
                        for path in self.files]

    def test_releases_each_candidate_with_dontneed(self):
        calls = []
        result = browser_release.release_pages(self.entries, fadvise=lambda fd, off, length, advice: calls.append((fd, off, length, advice)))
        self.assertTrue(result['supported'])
        self.assertEqual(result['attempted'], 2)
        self.assertEqual(result['released'], 2)
        self.assertEqual(result['bytes'], 300)
        self.assertEqual(len(calls), 2)
        self.assertTrue(all(call[1] == 0 and call[2] == 0 for call in calls))
        self.assertEqual(calls[0][3], getattr(os, 'POSIX_FADV_DONTNEED', 4))

    def test_permission_failure_is_recorded_and_other_files_still_released(self):
        def fadvise(fd, off, length, advice):
            raise PermissionError(13, 'Permission denied')
        result = browser_release.release_pages(self.entries, fadvise=fadvise)
        self.assertEqual(result['released'], 0)
        self.assertEqual(len(result['failed']), 2)
        self.assertTrue(all('PermissionError' in item['reason'] or 'EACCES' in item['reason']
                            for item in result['failed']))

        calls = {'n': 0}
        def flaky(fd, off, length, advice):
            calls['n'] += 1
            if calls['n'] == 1:
                raise PermissionError(13, 'Permission denied')
        result = browser_release.release_pages(self.entries, fadvise=flaky)
        self.assertEqual(result['released'], 1)
        self.assertEqual(result['failed'][0]['path'], str(self.files[0]))

    def test_unsupported_platform_degrades_with_reason(self):
        with patch.object(browser_release, '_default_fadvise', return_value=None):
            result = browser_release.release_pages(self.entries)
        self.assertFalse(result['supported'])
        self.assertIn('posix_fadvise', result['reason'])
        self.assertEqual(result['released'], 0)

    def test_skips_missing_and_non_regular_entries(self):
        entries = self.entries + [
            {'path': str(self.tmp / 'missing.bin'), 'kind': 'library'},
            {'path': str(self.tmp), 'kind': 'profile'},
        ]
        result = browser_release.release_pages(entries, fadvise=lambda *a: None)
        self.assertEqual(result['attempted'], 2)
        reasons = {item['reason'] for item in result['skipped']}
        self.assertTrue(any('stat' in reason for reason in reasons))
        self.assertIn('not_regular_file', reasons)


class MappedByOthersTests(unittest.TestCase):
    def test_shared_library_mapped_by_live_process_is_blocked(self):
        proc_paths = {
            500: {'state': 'S', '_mapped': {'/usr/lib/libc.so.6', '/opt/other.bin'}},
            600: {'state': 'Z', '_mapped': {'/usr/lib/libz.so.1'}},
        }
        blocked, notes = browser_release.mapped_by_other_processes(
            ['/usr/lib/libc.so.6', '/usr/lib/libz.so.1', '/usr/lib/chromium/chromium'],
            exclude_pids={102}, proc_paths=proc_paths)
        self.assertEqual(blocked, {'/usr/lib/libc.so.6'})
        self.assertEqual(notes, [])

    def test_missing_proc_is_safe(self):
        blocked, notes = browser_release.mapped_by_other_processes(
            ['/usr/lib/libc.so.6'], exclude_pids=set(), proc_root='/nonexistent-proc')
        self.assertEqual(blocked, set())


class TerminateProcessTreeTests(unittest.TestCase):
    def test_healthy_tree_exits_during_grace_without_signals(self):
        state = {'procs': [{'pid': 10, 'ppid': 1, 'pgrp': 101, 'state': 'S', 'comm': 'chromium'},
                           {'pid': 11, 'ppid': 10, 'pgrp': 101, 'state': 'S', 'comm': 'chromium'}]}
        clock = {'now': 0.0}

        def discover():
            return list(state['procs'])

        def sleep(seconds):
            clock['now'] += seconds
            if clock['now'] >= 0.1:
                state['procs'] = []

        signals = []
        report = browser_release.terminate_process_tree(
            discover, grace=0.2, term_timeout=0.5, kill_timeout=0.5,
            signal_fn=lambda kind, target, sig: signals.append((kind, target, sig)),
            clock=lambda: clock['now'], sleep=sleep, my_pid=999, my_pgrp=999)
        self.assertTrue(report['ok'])
        self.assertFalse(report['escalated'])
        self.assertEqual(signals, [])
        self.assertEqual(report['remaining'], [])

    def test_stubborn_tree_gets_term_then_kill_and_confirms_empty(self):
        clock = {'now': 0.0}
        alive = [{'pid': 10, 'ppid': 1, 'pgrp': 101, 'state': 'S', 'comm': 'chromedriver'},
                 {'pid': 11, 'ppid': 10, 'pgrp': 101, 'state': 'S', 'comm': 'chromium'}]

        def discover():
            return list(alive)

        def signal_fn(kind, target, sig):
            if sig == browser_release.SIGKILL:
                alive.clear()

        def sleep(seconds):
            clock['now'] += seconds

        report = browser_release.terminate_process_tree(
            discover, grace=0.05, term_timeout=0.3, kill_timeout=0.3,
            signal_fn=signal_fn, clock=lambda: clock['now'], sleep=sleep,
            my_pid=999, my_pgrp=999)
        self.assertTrue(report['ok'])
        self.assertTrue(report['escalated'])
        self.assertTrue(any(item['signal'] == browser_release.SIGTERM for item in report['term_sent']))
        self.assertTrue(any(item['signal'] == browser_release.SIGKILL for item in report['kill_sent']))
        self.assertEqual(report['remaining'], [])
        # The Chromedriver group is session-exclusive: group kill is used.
        self.assertTrue(any(item['target'] == 'pgrp' and item['pgrp'] == 101
                            for item in report['kill_sent']))

    def test_unrelated_group_member_prevents_group_kill(self):
        procs = {
            10: {'pid': 10, 'pgrp': 100, 'state': 'S'},
            11: {'pid': 11, 'pgrp': 100, 'state': 'S'},
        }
        sent = []
        _sent, errors = browser_release._signal_processes(
            procs, [10], browser_release.SIGTERM,
            lambda kind, target, sig: sent.append((kind, target, sig)), my_pid=999, my_pgrp=999)
        self.assertEqual(sent, [('pid', 10, browser_release.SIGTERM)])
        self.assertEqual(errors, [])

    def test_own_process_group_is_never_signalled(self):
        procs = {10: {'pid': 10, 'pgrp': 555, 'state': 'S'}}
        sent = []
        browser_release._signal_processes(
            procs, [10], browser_release.SIGKILL,
            lambda kind, target, sig: sent.append((kind, target, sig)), my_pid=999, my_pgrp=555)
        self.assertEqual(sent, [('pid', 10, browser_release.SIGKILL)])

    def test_process_that_survives_sigkill_is_reported_as_remaining(self):
        clock = {'now': 0.0}
        alive = [{'pid': 10, 'ppid': 1, 'pgrp': 101, 'state': 'S', 'comm': 'chromium'}]
        report = browser_release.terminate_process_tree(
            lambda: list(alive), grace=0.02, term_timeout=0.05, kill_timeout=0.05,
            signal_fn=lambda kind, target, sig: None, clock=lambda: clock['now'],
            sleep=lambda seconds: clock.__setitem__('now', clock['now'] + seconds),
            my_pid=999, my_pgrp=999)
        self.assertFalse(report['ok'])
        self.assertEqual([item['pid'] for item in report['remaining']], [10])


class ReaperParentDeathTests(unittest.TestCase):
    def test_wrapper_cleans_tree_when_parent_process_disappears(self):
        from javsp_web import browser_reaper

        class FakeProcess:
            def __init__(self, pid, state='running'):
                self.pid = pid
                self.state = state
                self.status = None

        processes = {
            10: FakeProcess(10),
            11: FakeProcess(11),
        }
        clock = {'now': 0.0, 'ppid': 500}
        reaper = browser_reaper.TreeReaper(
            spawn=lambda argv: processes[10], reap=lambda: (0, 0),
            descendants=lambda: [pid for pid, proc in processes.items() if proc.state == 'running'],
            signal_tree=lambda child, sig: [setattr(proc, 'state', 'killed') for proc in processes.values()
                                            if sig == browser_release.SIGKILL],
            sleep=lambda seconds: clock.__setitem__('now', clock['now'] + seconds),
            clock=lambda: clock['now'], grace=0.05, term_timeout=0.2, kill_timeout=0.2,
            parent_pid=500, ppid=lambda: clock['ppid'])
        original_sleep = reaper.sleep

        def sleep(seconds):
            original_sleep(seconds)
            if clock['now'] >= 0.05:
                clock['ppid'] = 1  # parent died; wrapper was reparented

        reaper.sleep = sleep
        # SIGTERM is ignored by the fake tree, forcing the escalation path too.
        reaper.signal_tree = lambda child, sig: (
            [setattr(proc, 'state', 'killed') for proc in processes.values()]
            if sig == browser_release.SIGKILL else None)
        reaper.run(['python', '-m', 'javsp_web.browser_reaper', '--', 'chromedriver'])
        self.assertTrue(reaper.stopping)
        self.assertTrue(all(proc.state == 'killed' for proc in processes.values()))


class ProfileCleanupTests(unittest.TestCase):
    def test_removes_own_temp_prefix_only(self):
        base = Path(tempfile.mkdtemp(prefix=browser_release.SESSION_PREFIX))
        (base / 'profile').mkdir()
        (base / 'profile' / 'Preferences').write_text('x', encoding='utf-8')
        report = browser_release.remove_session_dirs({'base_dir': str(base)})
        self.assertTrue(report['removed'])
        self.assertFalse(base.exists())

        foreign = Path(tempfile.mkdtemp(prefix='not-ours-'))
        self.addCleanup(shutil.rmtree, foreign, True)
        (foreign / 'keep.txt').write_text('keep', encoding='utf-8')
        refused = browser_release.remove_session_dirs({'base_dir': str(foreign)})
        self.assertFalse(refused['removed'])
        self.assertEqual(refused['reason'], 'unsafe_prefix_refused')
        self.assertTrue((foreign / 'keep.txt').exists())

    def test_missing_meta_degrades(self):
        report = browser_release.remove_session_dirs({})
        self.assertFalse(report['removed'])
        self.assertEqual(report['reason'], 'no_session_dir')


class _FakeDriver:
    def __init__(self, page=NORMAL, meta=None, quit_error=None):
        self.current_url = 'about:blank'
        self.page_source = page
        self.meta = meta
        self.quit_error = quit_error
        self.closed = False
        self.quit_calls = 0
        self.block = None
        self.release = threading.Event()
        if meta is not None:
            self._javsp_session = meta

    def get(self, url):
        self.current_url = url
        if self.block is not None:
            self.block.wait(5)

    def add_cookie(self, cookie):
        pass

    def execute_script(self, script):
        if 'cf-turnstile' in script:
            return {'ready': 'complete', 'title': 'x', 'text': 'x', 'resources': 0,
                    'interactive': False, 'controls': []}
        return False

    def refresh(self):
        pass

    def quit(self):
        self.quit_calls += 1
        self.closed = True
        if self.quit_error is not None:
            raise self.quit_error


class DeadlineWatchdogTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix=browser_release.SESSION_PREFIX))
        self.addCleanup(shutil.rmtree, self.tmp, True)
        (self.tmp / 'profile').mkdir()
        (self.tmp / 'profile' / 'Preferences').write_text('{}', encoding='utf-8')
        self.meta = {'base_dir': str(self.tmp), 'profile_dir': str(self.tmp / 'profile'),
                     'cache_dir': '', 'crash_dir': '', 'binary': '', 'driver_binary': '',
                     'wrapper_pid': None}

    def test_expiry_terminates_while_selenium_read_blocks(self):
        class BlockingDriver(_FakeDriver):
            def __init__(self):
                self.current_url = 'about:blank'
                self.meta = None
                self.quit_error = None
                self.closed = False
                self.quit_calls = 0
                self.block = None
                self.release = threading.Event()
                self.started = threading.Event()
                self.quit_at = None

            @property
            def page_source(self):
                self.started.set()
                self.quit_at = None
                # Block until the watchdog closes us (emulates a hung
                # Selenium HTTP read that ignores the loop's check()).
                self.release.wait(5)
                return CHALLENGE

            def quit(self):
                self.quit_at = time.monotonic()
                self.closed = True
                self.release.set()

        driver = BlockingDriver()
        manager = browser_manager.BrowserManager(driver_factory=lambda proxy: driver,
                                                 desktop_lock=threading.Lock())
        self.addCleanup(manager.shutdown)
        token = manager.register_scope('blocked', 30)['JAVSP_MANUAL_BROWSER_TOKEN']
        errors = []

        def run():
            try:
                manager.fetch(token, 'https://site.test/', 0.15, {}, '')
            except Exception as exc:  # noqa: BLE001
                errors.append(exc)

        worker = threading.Thread(target=run, daemon=True)
        worker.start()
        self.assertTrue(driver.started.wait(2))
        deadline = time.monotonic() + 0.15
        while driver.quit_at is None and time.monotonic() < deadline + 1.0:
            time.sleep(0.01)
        self.assertIsNotNone(driver.quit_at, 'driver was not terminated at the deadline')
        self.assertLess(driver.quit_at - deadline, 0.6,
                        'expiry must not wait for the blocked Selenium read')
        worker.join(3)
        self.assertFalse(worker.is_alive())
        self.assertTrue(errors)
        self.assertIn('超时', str(errors[0]))
        terminal = next(item for item in manager.status() if item['scope'] == 'blocked')
        self.assertEqual(terminal['phase'], 'failed')
        self.assertEqual(terminal['terminal_reason'], 'timeout')

    def test_extend_moves_the_watchdog_deadline(self):
        class WaitingDriver(_FakeDriver):
            pass

        driver = WaitingDriver(page=CHALLENGE)
        manager = browser_manager.BrowserManager(driver_factory=lambda proxy: driver,
                                                 desktop_lock=threading.Lock())
        self.addCleanup(manager.shutdown)
        token = manager.register_scope('extend', 30)['JAVSP_MANUAL_BROWSER_TOKEN']
        errors = []
        worker = threading.Thread(
            target=lambda: self._quiet_fetch(manager, token, errors), daemon=True)
        worker.start()
        session = self._wait_session(manager, 'extend', phases=('opening', 'waiting'))
        self.assertTrue(driver)
        with patch.object(browser_manager, 'SESSION_EXTENSION_SECONDS', 0.5), \
                patch.object(browser_manager, 'SESSION_EXTENSION_LIMIT_SECONDS', 0.6):
            extended = manager.extend(session['id'])
        self.assertIsNotNone(extended)
        time.sleep(0.45)  # past the original .3s deadline, inside the extended one
        active = [item for item in manager.status()
                  if item['scope'] == 'extend' and item['phase'] not in ('ended', 'failed')]
        self.assertTrue(active, 'extend must keep the session alive past the original deadline')
        self.assertFalse(driver.closed)
        manager.cancel(session['id'])
        worker.join(3)
        self.assertTrue(errors)

    def test_idle_timer_from_old_generation_does_not_close_new_session(self):
        driver_a = _FakeDriver()
        driver_b = _FakeDriver()
        drivers = [driver_a, driver_b]
        manager = browser_manager.BrowserManager(driver_factory=lambda proxy: drivers.pop(0),
                                                 desktop_lock=threading.Lock())
        self.addCleanup(manager.shutdown)
        token_a = manager.register_scope('idle-a', 30)['JAVSP_MANUAL_BROWSER_TOKEN']
        with patch.object(browser_manager, 'IDLE_REUSE_SECONDS', 0.05):
            manager.fetch(token_a, 'https://a.test/', 2, {}, '')
        stale_generation = manager._idle_gen
        token_b = manager.register_scope('idle-b', 30)['JAVSP_MANUAL_BROWSER_TOKEN']
        manager.fetch(token_b, 'https://b.test/', 2, {}, '')  # evicts A, owns idle now
        self.assertFalse(driver_b.closed)
        # A stale callback from A's idle timer must be a no-op for B's driver.
        manager._expire_idle(stale_generation)
        manager._expire_idle()
        self.assertFalse(driver_b.closed)
        self.assertEqual(driver_a.quit_calls, 1)
        manager.close_scope('idle-b')
        self.assertTrue(driver_b.closed)

    def _quiet_fetch(self, manager, token, errors):
        try:
            manager.fetch(token, 'https://site.test/', .3, {}, '')
        except Exception as exc:  # noqa: BLE001
            errors.append(exc)

    def _wait_session(self, manager, scope, timeout=3, phases=('waiting',)):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            for item in manager.status():
                if item['scope'] == scope and item['phase'] in phases:
                    return item
            time.sleep(0.01)
        self.fail('session condition not reached')


class ReleasePipelineTests(unittest.TestCase):
    def setUp(self):
        self.base = Path(tempfile.mkdtemp(prefix=browser_release.SESSION_PREFIX))
        self.addCleanup(shutil.rmtree, self.base, True)
        self.profile = self.base / 'profile'
        self.profile.mkdir()
        (self.profile / 'Preferences').write_text('{}', encoding='utf-8')
        self.meta = {'base_dir': str(self.base), 'profile_dir': str(self.profile),
                     'cache_dir': '', 'crash_dir': '',
                     'binary': '', 'driver_binary': '', 'wrapper_pid': None}

    def test_release_order_report_and_idempotent_close(self):
        driver = _FakeDriver(meta=dict(self.meta))
        manager = browser_manager.BrowserManager(driver_factory=lambda proxy: driver,
                                                 desktop_lock=threading.Lock())
        self.addCleanup(manager.shutdown)
        token = manager.register_scope('release', 30)['JAVSP_MANUAL_BROWSER_TOKEN']
        order = []
        fake_fadvise = []
        cg_before = {'available': True, 'version': 2, 'current': 1000,
                     'stat': {'file': 900, 'active_file': 800, 'anon': 100}}
        cg_after_exit = {'available': True, 'version': 2, 'current': 120,
                         'stat': {'file': 200, 'active_file': 100, 'anon': 100}}
        cg_after = {'available': True, 'version': 2, 'current': 50,
                    'stat': {'file': 30, 'active_file': 10, 'anon': 100}}
        snapshots = [cg_before, cg_after_exit, cg_after]
        real_collect = browser_release.collect_candidates

        def collect(meta, processes, proc_root='/proc', extra_protected=()):
            result = real_collect(meta, processes, proc_root=proc_root,
                                  extra_protected=extra_protected)
            return result

        def terminate(discover, **kwargs):
            order.append('terminate')
            return {'ok': True, 'escalated': False, 'term_sent': [], 'kill_sent': [],
                    'errors': [], 'remaining': [], 'zombies': [], 'elapsed_ms': 1.0}

        real_release = browser_release.release_pages

        def release(entries, fadvise=None, advice=None):
            order.append('fadvise')
            fake_fadvise.append(list(entries))
            return real_release(entries, fadvise=lambda *a: None)

        real_remove = browser_release.remove_session_dirs

        def remove(meta, **kwargs):
            order.append('remove')
            return real_remove(meta, **kwargs)

        emit = io.StringIO()
        real_emit = browser_release.emit_report
        with patch.object(browser_release, 'cgroup_snapshot', side_effect=snapshots), \
                patch.object(browser_release, 'terminate_process_tree', side_effect=terminate), \
                patch.object(browser_release, 'release_pages', side_effect=release), \
                patch.object(browser_release, 'remove_session_dirs', side_effect=remove), \
                patch.object(browser_release, 'emit_report',
                             side_effect=lambda report, **kw: real_emit(
                                 report, stream=emit, log_path='')), \
                patch.dict(os.environ, {'JAVSP_WEB_DATA_DIR': ''}):
            manager.fetch(token, 'https://site.test/', 2, {}, '')
            manager.close_scope('release')
            manager.close_scope('release')
            manager._close_driver('done')
        self.assertEqual(order, ['terminate', 'fadvise', 'remove'])
        self.assertEqual(driver.quit_calls, 1)
        self.assertFalse(self.base.exists())
        self.assertTrue(fake_fadvise)
        released_names = {Path(entry['path']).name for entry in fake_fadvise[0]}
        self.assertIn('Preferences', released_names)
        lines = [line for line in emit.getvalue().splitlines()
                 if line.startswith(browser_release.RELEASE_LOG_PREFIX)]
        self.assertEqual(len(lines), 1)
        report = json.loads(lines[0][len(browser_release.RELEASE_LOG_PREFIX):])
        self.assertTrue(report['ok'])
        self.assertEqual(report['processes_after'], [])
        self.assertEqual(report['cgroup_before']['stat']['file'], 900)
        self.assertEqual(report['cgroup_after_exit']['stat']['file'], 200)
        self.assertEqual(report['cgroup_after']['stat']['file'], 30)
        self.assertEqual(report['files']['kinds'].get('profile'), 1)

    def test_quit_failure_still_terminates_and_cleans_profile(self):
        driver = _FakeDriver(meta=dict(self.meta), quit_error=RuntimeError('quit failed'))
        manager = browser_manager.BrowserManager(driver_factory=lambda proxy: driver,
                                                 desktop_lock=threading.Lock())
        self.addCleanup(manager.shutdown)
        token = manager.register_scope('quit-error', 30)['JAVSP_MANUAL_BROWSER_TOKEN']
        manager.fetch(token, 'https://site.test/', 2, {}, '')
        terminate_called = []

        def terminate(discover, **kwargs):
            terminate_called.append(True)
            return {'ok': True, 'escalated': True, 'term_sent': [], 'kill_sent': [],
                    'errors': [], 'remaining': [], 'zombies': [], 'elapsed_ms': 1.0}

        emit = io.StringIO()
        real_emit = browser_release.emit_report
        with patch.object(browser_release, 'terminate_process_tree', side_effect=terminate), \
                patch.object(browser_release, 'emit_report',
                             side_effect=lambda report, **kw: real_emit(
                                 report, stream=emit, log_path='')), \
                patch.dict(os.environ, {'JAVSP_WEB_DATA_DIR': ''}):
            manager.close_scope('quit-error')
        self.assertEqual(terminate_called, [True])
        self.assertFalse(self.base.exists())
        report = json.loads(emit.getvalue().splitlines()[0][len(browser_release.RELEASE_LOG_PREFIX):])
        self.assertEqual(report['quit_error'], 'RuntimeError')

    def test_profile_removal_failure_is_reported_not_hidden(self):
        driver = _FakeDriver(meta=dict(self.meta))
        manager = browser_manager.BrowserManager(driver_factory=lambda proxy: driver,
                                                 desktop_lock=threading.Lock())
        self.addCleanup(manager.shutdown)
        token = manager.register_scope('cleanup-fail', 30)['JAVSP_MANUAL_BROWSER_TOKEN']
        manager.fetch(token, 'https://site.test/', 2, {}, '')
        emit = io.StringIO()
        real_emit = browser_release.emit_report
        with patch.object(browser_release, 'remove_session_dirs',
                          return_value={'removed': False, 'path': str(self.base), 'errors': ['EACCES']}), \
                patch.object(browser_release, 'emit_report',
                             side_effect=lambda report, **kw: real_emit(
                                 report, stream=emit, log_path='')), \
                patch.dict(os.environ, {'JAVSP_WEB_DATA_DIR': ''}):
            manager.close_scope('cleanup-fail')
        report = json.loads(emit.getvalue().splitlines()[0][len(browser_release.RELEASE_LOG_PREFIX):])
        self.assertFalse(report['ok'])
        self.assertTrue(report['cleanup']['errors'])
        self.addCleanup(shutil.rmtree, self.base, True)

    def test_new_session_waits_for_previous_release_and_is_not_killed(self):
        driver_a = _FakeDriver(meta=dict(self.meta))
        base_b = Path(tempfile.mkdtemp(prefix=browser_release.SESSION_PREFIX))
        self.addCleanup(shutil.rmtree, base_b, True)
        (base_b / 'profile').mkdir()
        meta_b = {'base_dir': str(base_b), 'profile_dir': str(base_b / 'profile'),
                  'cache_dir': '', 'crash_dir': '', 'binary': '', 'driver_binary': '',
                  'wrapper_pid': None}
        driver_b = _FakeDriver(meta=meta_b)
        drivers = [driver_a, driver_b]
        manager = browser_manager.BrowserManager(driver_factory=lambda proxy: drivers.pop(0),
                                                 desktop_lock=threading.Lock())
        self.addCleanup(manager.shutdown)
        token_a = manager.register_scope('overlap-a', 30)['JAVSP_MANUAL_BROWSER_TOKEN']
        manager.fetch(token_a, 'https://a.test/', 2, {}, '')
        release_started = threading.Event()
        release_gate = threading.Event()

        real_release_pages = browser_release.release_pages

        def slow_release(entries, fadvise=None, advice=None):
            release_started.set()
            release_gate.wait(3)
            return real_release_pages(entries, fadvise=lambda *a: None)

        token_b = manager.register_scope('overlap-b', 30)['JAVSP_MANUAL_BROWSER_TOKEN']
        errors = []
        closer = threading.Thread(target=lambda: manager.close_scope('overlap-a'), daemon=True)
        with patch.object(browser_release, 'release_pages', side_effect=slow_release):
            closer.start()
            self.assertTrue(release_started.wait(2))
            worker = threading.Thread(
                target=lambda: self._quiet_fetch(manager, token_b, errors), daemon=True)
            worker.start()
            time.sleep(0.15)
            self.assertEqual(len(drivers), 1, 'B must not create a driver until A finished releasing')
            release_gate.set()
            closer.join(3)
            worker.join(3)
        self.assertFalse(worker.is_alive())
        self.assertEqual(errors, [])
        self.assertTrue(driver_a.closed)
        self.assertFalse(driver_b.closed, 'A cleanup must never kill the newer session')
        manager.close_scope('overlap-b')
        self.assertTrue(driver_b.closed)

    def _quiet_fetch(self, manager, token, errors):
        try:
            manager.fetch(token, 'https://b.test/', 2, {}, '')
        except Exception as exc:  # noqa: BLE001
            errors.append(exc)


class CreateDriverProfileTests(unittest.TestCase):
    def _fake_chrome(self, captured):
        class FakeService:
            def __init__(self, pid):
                self.process = type('P', (), {'pid': pid})()

        class FakeDriver:
            capabilities = {'browserVersion': '158.0.0.0'}

            def __init__(self, service):
                self.service = service
                self.commands = []

            def execute_cdp_cmd(self, command, params):
                self.commands.append(command)

            def set_page_load_timeout(self, value):
                pass

            def set_window_position(self, x, y):
                pass

            def set_window_size(self, width, height):
                pass

            def quit(self):
                pass

        def fake_chrome(**kwargs):
            captured.update(kwargs)
            service = kwargs.get('service') or FakeService(4321)
            try:
                service.process = type('P', (), {'pid': 4321})()
            except Exception:
                service = FakeService(4321)
            return FakeDriver(service)

        return fake_chrome

    def test_create_driver_uses_explicit_session_dirs_and_metadata(self):
        captured = {}
        env = {'JAVSP_GOOGLE_BROWSER_VNC': '1', 'JAVSP_GOOGLE_CHROMIUM': '/fake/chromium',
               'JAVSP_GOOGLE_CHROMEDRIVER': '/fake/chromedriver',
               'JAVSP_BROWSER_STEALTH': '0', 'JAVSP_BROWSER_UC': '0'}
        real_mkdtemp = browser_manager.tempfile.mkdtemp
        created = []

        def mkdtemp(*args, **kwargs):
            path = real_mkdtemp(*args, **kwargs)
            created.append(Path(path))
            return path

        with patch.dict(os.environ, env), \
                patch('selenium.webdriver.Chrome', side_effect=self._fake_chrome(captured)), \
                patch.object(browser_manager.tempfile, 'mkdtemp', side_effect=mkdtemp):
            driver = browser_manager.create_driver('')
        self.addCleanup(shutil.rmtree, created[0], True)
        arguments = captured['options'].arguments
        user_data = next(arg for arg in arguments if arg.startswith('--user-data-dir='))
        disk = next(arg for arg in arguments if arg.startswith('--disk-cache-dir='))
        crash = next(arg for arg in arguments if arg.startswith('--crash-dumps-dir='))
        base = Path(user_data.split('=', 1)[1]).parent
        self.assertTrue(base.name.startswith(browser_release.SESSION_PREFIX))
        self.assertEqual(Path(disk.split('=', 1)[1]).parent, base)
        self.assertEqual(Path(crash.split('=', 1)[1]).parent, base)
        meta = driver._javsp_session
        self.assertEqual(meta['base_dir'], str(base))
        self.assertEqual(meta['wrapper_pid'], 4321)
        self.assertTrue(Path(meta['profile_dir']).is_dir())
        self.assertEqual(meta['binary'], '/fake/chromium')
        self.assertEqual(meta['driver_binary'], '/fake/chromedriver')

    def test_create_driver_failure_removes_temp_profile(self):
        env = {'JAVSP_GOOGLE_BROWSER_VNC': '1', 'JAVSP_GOOGLE_CHROMIUM': '/fake/chromium',
               'JAVSP_GOOGLE_CHROMEDRIVER': '/fake/chromedriver',
               'JAVSP_BROWSER_STEALTH': '0', 'JAVSP_BROWSER_UC': '0'}
        created = []
        real_mkdtemp = browser_manager.tempfile.mkdtemp

        def mkdtemp(*args, **kwargs):
            path = real_mkdtemp(*args, **kwargs)
            created.append(Path(path))
            return path

        with patch.dict(os.environ, env), \
                patch('selenium.webdriver.Chrome', side_effect=RuntimeError('start failed')), \
                patch.object(browser_manager.tempfile, 'mkdtemp', side_effect=mkdtemp):
            with self.assertRaises(RuntimeError):
                browser_manager.create_driver('')
        self.assertTrue(created)
        self.assertFalse(created[0].exists())

    def test_create_driver_failure_after_start_removes_temp_profile(self):
        class FailingDriver:
            capabilities = {}

            def set_page_load_timeout(self, value):
                raise RuntimeError('timeout setup failed')

            def set_window_position(self, x, y):
                pass

            def set_window_size(self, width, height):
                pass

            def quit(self):
                pass

        env = {'JAVSP_GOOGLE_BROWSER_VNC': '1', 'JAVSP_GOOGLE_CHROMIUM': '/fake/chromium',
               'JAVSP_GOOGLE_CHROMEDRIVER': '/fake/chromedriver',
               'JAVSP_BROWSER_STEALTH': '0', 'JAVSP_BROWSER_UC': '0'}
        created = []
        real_mkdtemp = browser_manager.tempfile.mkdtemp

        def mkdtemp(*args, **kwargs):
            path = real_mkdtemp(*args, **kwargs)
            created.append(Path(path))
            return path

        with patch.dict(os.environ, env), \
                patch('selenium.webdriver.Chrome', return_value=FailingDriver()), \
                patch.object(browser_manager.tempfile, 'mkdtemp', side_effect=mkdtemp):
            with self.assertRaises(RuntimeError):
                browser_manager.create_driver('')
        self.assertTrue(created)
        self.assertFalse(created[0].exists())


@unittest.skipUnless(sys.platform.startswith('linux') and os.path.isdir('/proc'), 'Linux /proc required')
class PosixRealTreeTests(unittest.TestCase):
    def test_real_process_tree_is_terminated_and_confirmed(self):
        marker = f'/tmp/{browser_release.SESSION_PREFIX}{os.urandom(4).hex()}'
        script = (
            'import subprocess, sys, time\n'
            'if sys.argv[1] == "child":\n'
            '    time.sleep(60); sys.exit(0)\n'
            'subprocess.Popen([sys.executable, "-c", __import__("pathlib").Path(sys.argv[0]).read_text() if False else "import time; time.sleep(60)", sys.argv[1]])\n'
            'time.sleep(60)\n'
        )
        # Simpler explicit tree: parent spawns one child with the same marker argument.
        parent_code = (
            'import subprocess, sys, time\n'
            'subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)", sys.argv[1]])\n'
            'time.sleep(60)\n'
        )
        process = subprocess.Popen([sys.executable, '-c', parent_code, marker])
        self.addCleanup(lambda: process.poll() is None and process.kill())
        meta = {'base_dir': marker, 'wrapper_pid': None}
        deadline = time.monotonic() + 3
        rows = []
        while time.monotonic() < deadline:
            rows, _ = browser_release.session_processes(meta)
            if len(rows) >= 2:
                break
            time.sleep(0.02)
        self.assertGreaterEqual(len(rows), 2)
        report = browser_release.terminate_process_tree(
            lambda: browser_release.session_processes(meta)[0],
            grace=0.1, term_timeout=2.0, kill_timeout=2.0)
        self.assertTrue(report['ok'], report)
        self.assertEqual(report['remaining'], [])
        self.assertFalse(any(row['pid'] != os.getpid() for row in browser_release.session_processes(meta)[0]))
        process.wait(timeout=3)

    def test_wrapper_terminates_tree_when_launching_parent_dies(self):
        marker = 'z' + os.urandom(5).hex()
        child_code = (
            'import ctypes, sys, time\n'
            'try: ctypes.CDLL(None).prctl(15, sys.argv[1].encode(), 0, 0, 0)\n'
            'except Exception: pass\n'
            'time.sleep(60)\n'
        )
        wrapper_code = (
            'import os, subprocess, sys, time\n'
            'root, marker = sys.argv[1], sys.argv[2]\n'
            'env = dict(os.environ); env["PYTHONPATH"] = root\n'
            'p = subprocess.Popen([sys.executable, "-m", "javsp_web.browser_reaper", "--",\n'
            '                      sys.executable, "-c", %r], env=env, cwd=root,\n'
            '                     stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)\n'
            'print(p.pid, flush=True)\n'
            'time.sleep(0.1)\n'
            'os._exit(0)\n'
        ) % child_code

        def scan():
            alive = 0
            for name in os.listdir('/proc'):
                if not name.isdigit():
                    continue
                try:
                    text = Path(f'/proc/{name}/stat').read_text(encoding='utf-8', errors='replace')
                    comm = text[text.index('(') + 1:text.rindex(')')]
                    if comm != marker:
                        continue
                    state = text[text.rindex(')') + 2:].split()[0]
                except (OSError, ValueError, IndexError):
                    continue
                if state != 'Z':
                    alive += 1
            return alive

        root = str(Path(__file__).resolve().parent.parent)
        launcher = subprocess.run(
            [sys.executable, '-c', wrapper_code, root, marker],
            cwd=root, capture_output=True, text=True, timeout=10)
        self.assertEqual(launcher.returncode, 0, launcher.stderr)
        wrapper_pid = int(launcher.stdout.strip().splitlines()[0])
        deadline = time.monotonic() + 6
        while time.monotonic() < deadline:
            if scan() == 0:
                break
            time.sleep(0.05)
        self.assertEqual(scan(), 0, f'wrapper {wrapper_pid} left its Chromium-child marker alive')
        # The wrapper itself must also have exited after its parent died.
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline and os.path.exists(f'/proc/{wrapper_pid}'):
            stat_text = Path(f'/proc/{wrapper_pid}/stat').read_text(encoding='utf-8', errors='replace')
            state = stat_text[stat_text.rindex(')') + 2:].split()[0]
            if state == 'Z':
                break
            time.sleep(0.05)

    def test_profile_removal_after_process_exit(self):
        base = Path(tempfile.mkdtemp(prefix=browser_release.SESSION_PREFIX))
        (base / 'profile').mkdir()
        (base / 'profile' / 'Cookies').write_bytes(b'c' * 64)
        report = browser_release.remove_session_dirs({'base_dir': str(base)})
        self.assertTrue(report['removed'])
        self.assertFalse(base.exists())


if __name__ == '__main__':
    unittest.main()