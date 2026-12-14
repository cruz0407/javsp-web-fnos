"""Isolated process-tree reaping tests for browser session cleanup.

The fake trees make the lifecycle deterministic on every platform; the POSIX
integration class runs the real ``browser_reaper`` wrapper and counts defunct
marker processes in /proc after normal exit, crash, cancellation, concurrency
and rapid switching.
"""
from __future__ import annotations

import os
import signal
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import uuid
from pathlib import Path
from types import SimpleNamespace

from javsp_web import browser_manager, browser_reaper

ROOT = Path(__file__).resolve().parent.parent
CHALLENGE = '<html><title>Just a moment...</title><body>cloudflare</body></html>'
NORMAL = '<html><title>Film</title><body>Film metadata</body></html>'
SIGTERM = getattr(signal, 'SIGTERM', 15)
SIGKILL = getattr(signal, 'SIGKILL', 9)


class FakeTree:
    """A tiny process tree with running/exited/reaped states and zombie count."""

    def __init__(self):
        self.lock = threading.RLock()
        self.next_pid = 1000
        self.tick = 0
        self.procs = {}
        self.events = []
        self.signals = []

    def add(self, *, ignore_term=False):
        with self.lock:
            pid = self.next_pid
            self.next_pid += 1
            self.procs[pid] = {'state': 'running', 'status': 0, 'ignore_term': ignore_term}
            return pid

    def schedule(self, pid, *, at, exit_code=0):
        with self.lock:
            self.events.append((at, pid, exit_code))

    def spawn(self, argv):
        return SimpleNamespace(pid=self.add())

    def tick_sleep(self, _seconds):
        with self.lock:
            self.tick += 1
            for event in list(self.events):
                at, pid, exit_code = event
                if self.tick < at:
                    continue
                self.events.remove(event)
                proc = self.procs[pid]
                if proc['state'] == 'running':
                    proc['state'] = 'exited'
                    proc['status'] = exit_code << 8

    def reap(self):
        with self.lock:
            for pid, proc in self.procs.items():
                if proc['state'] == 'exited':
                    proc['state'] = 'reaped'
                    return pid, proc['status']
            if all(proc['state'] == 'reaped' for proc in self.procs.values()):
                raise ChildProcessError
            return 0, 0

    def descendants(self):
        with self.lock:
            return [pid for pid, proc in self.procs.items() if proc['state'] == 'running']

    def signal_tree(self, child_pid, sig):
        with self.lock:
            self.signals.append((sig, child_pid))
            for proc in self.procs.values():
                if proc['state'] != 'running':
                    continue
                if sig == SIGTERM and proc['ignore_term']:
                    continue
                proc['state'] = 'exited'
                proc['status'] = int(sig)

    def defunct(self):
        with self.lock:
            return sum(1 for proc in self.procs.values() if proc['state'] == 'exited')

    def alive(self):
        with self.lock:
            return sum(1 for proc in self.procs.values() if proc['state'] == 'running')

    def reaped_pids(self):
        with self.lock:
            return {pid for pid, proc in self.procs.items() if proc['state'] == 'reaped'}

    def reaper(self):
        return browser_reaper.TreeReaper(
            self.spawn, reap=self.reap, descendants=self.descendants,
            signal_tree=self.signal_tree, sleep=self.tick_sleep,
            clock=lambda: self.tick, grace=0.1, term_timeout=2, kill_timeout=2)


class TreeReaperTests(unittest.TestCase):
    def test_normal_exit_reaps_early_zombies_and_live_helpers(self):
        tree = FakeTree()
        def spawn(argv):
            main = tree.add()
            zombie = tree.add()
            helper = tree.add()
            tree.schedule(zombie, at=1, exit_code=0)
            tree.schedule(main, at=5, exit_code=0)
            self.ids = (main, zombie, helper)
            return SimpleNamespace(pid=main)
        reaper = tree.reaper()
        reaper.spawn = spawn
        self.assertEqual(reaper.run(['chromedriver']), 0)
        self.assertEqual(tree.defunct(), 0)
        self.assertEqual(tree.alive(), 0)
        self.assertEqual(tree.reaped_pids(), set(self.ids))
        self.assertEqual(reaper.reaped, 3)
        self.assertTrue(any(sig == SIGTERM for sig, _ in tree.signals))

    def test_abnormal_exit_keeps_status_and_reaps_the_tree(self):
        tree = FakeTree()
        def spawn(argv):
            main = tree.add()
            helper = tree.add()
            tree.schedule(main, at=2, exit_code=7)
            self.ids = (main, helper)
            return SimpleNamespace(pid=main)
        reaper = tree.reaper()
        reaper.spawn = spawn
        self.assertEqual(reaper.run(['chromedriver']), 7)
        self.assertEqual(tree.defunct(), 0)
        self.assertEqual(tree.alive(), 0)
        self.assertEqual(tree.reaped_pids(), set(self.ids))

    def test_cancel_and_timeout_stop_the_whole_tree_and_reap_everything(self):
        tree = FakeTree()
        main = tree.add()
        helpers = [tree.add() for _ in range(4)]
        reaper = tree.reaper()
        def spawn(argv):
            return SimpleNamespace(pid=main)
        def sleep(_seconds):
            tree.tick_sleep(_seconds)
            if tree.tick >= 3:
                reaper.stopping = True
        reaper.spawn = spawn
        reaper.sleep = sleep
        self.assertEqual(reaper.run(['chromedriver']), 0)
        self.assertEqual(tree.defunct(), 0)
        self.assertEqual(tree.alive(), 0)
        self.assertEqual(tree.reaped_pids(), {main, *helpers})

    def test_terminate_escalates_to_kill_for_a_stubborn_helper(self):
        tree = FakeTree()
        main = tree.add()
        stubborn = tree.add(ignore_term=True)
        reaper = tree.reaper()
        def spawn(argv):
            return SimpleNamespace(pid=main)
        def sleep(_seconds):
            tree.tick_sleep(_seconds)
            if tree.tick >= 2:
                reaper.stopping = True
        reaper.spawn = spawn
        reaper.sleep = sleep
        self.assertEqual(reaper.run(['chromedriver']), 0)
        self.assertIn(SIGTERM, [sig for sig, _ in tree.signals])
        self.assertIn(SIGKILL, [sig for sig, _ in tree.signals])
        self.assertEqual(tree.defunct(), 0)
        self.assertEqual(tree.alive(), 0)
        self.assertEqual(tree.reaped_pids(), {main, stubborn})

    def test_pending_waitpid_race_is_not_mistaken_for_an_empty_tree(self):
        class PendingTree(FakeTree):
            def signal_tree(self, child_pid, sig):
                with self.lock:
                    self.signals.append((sig, child_pid))
                    for proc in self.procs.values():
                        if proc['state'] == 'running':
                            proc['state'] = 'exiting'
            def descendants(self):
                # Like /proc state Z before waitpid can collect the child.
                return super().descendants()

            def reap(self):
                with self.lock:
                    for pid, proc in self.procs.items():
                        if proc['state'] == 'exiting':
                            proc['state'] = 'exited'
                            proc['status'] = int(SIGTERM)
                            return 0, 0
                        if proc['state'] == 'exited':
                            proc['state'] = 'reaped'
                            return pid, proc['status']
                    if all(proc['state'] == 'reaped' for proc in self.procs.values()):
                        raise ChildProcessError
                    return 0, 0

        tree = PendingTree()
        main = tree.add()
        reaper = tree.reaper()
        reaper.spawn = lambda argv: SimpleNamespace(pid=main)
        def sleep(_seconds):
            tree.tick_sleep(_seconds)
            reaper.stopping = True
        reaper.sleep = sleep
        self.assertEqual(reaper.run(['chromedriver']), 0)
        self.assertEqual(tree.defunct(), 0)
        self.assertEqual(tree.alive(), 0)
        self.assertEqual(tree.reaped_pids(), {main})

    def test_concurrent_reapers_and_rapid_switching_leave_no_defunct(self):
        results = []
        errors = []
        def run_one(round_index, index):
            try:
                tree = FakeTree()
                main = tree.add()
                helpers = [tree.add() for _ in range(3)]
                if round_index % 3 == 0:
                    tree.schedule(main, at=2, exit_code=0)
                elif round_index % 3 == 1:
                    tree.schedule(main, at=2, exit_code=9)
                for offset, pid in enumerate(tree.procs):
                    if pid != main:
                        tree.schedule(pid, at=1, exit_code=0)
                reaper = tree.reaper()
                reaper.spawn = lambda argv, main=main: SimpleNamespace(pid=main)
                if round_index % 3 == 2:
                    def sleep(_seconds, reaper=reaper, tree=tree):
                        tree.tick_sleep(_seconds)
                        if tree.tick >= 2:
                            reaper.stopping = True
                    reaper.sleep = sleep
                code = reaper.run(['chromedriver'])
                results.append((round_index, index, code, tree.defunct(), tree.alive(), len(tree.reaped_pids())))
            except Exception as exc:
                errors.append(exc)
        workers = [threading.Thread(target=run_one, args=(round_index, index))
                   for round_index in range(12) for index in range(2)]
        for worker in workers: worker.start()
        for worker in workers: worker.join(5)
        self.assertEqual(errors, [])
        self.assertEqual(len(results), 24)
        for round_index, index, code, defunct, alive, reaped in results:
            with self.subTest(round=round_index, worker=index):
                self.assertEqual(defunct, 0)
                self.assertEqual(alive, 0)
                self.assertEqual(reaped, 4)
                if round_index % 3 == 0: self.assertEqual(code, 0)
                elif round_index % 3 == 1: self.assertEqual(code, 9)
                else: self.assertEqual(code, 0)


class ReapingServiceTests(unittest.TestCase):
    def test_posix_service_starts_driver_through_reaper_and_stop_waits(self):
        from unittest.mock import patch
        service = browser_manager.ReapingChromeService(executable_path='/usr/lib/chromium/chromedriver')
        created = {}
        class FakePopen:
            def __init__(self, cmd, **kwargs):
                self.cmd = list(cmd)
                self.kwargs = kwargs
                self.returncode = None
                self.wait_calls = []
                self.terminated = False
                created['process'] = self
            def poll(self): return self.returncode
            def terminate(self):
                self.terminated = True
                self.returncode = 0
            def wait(self, timeout=None):
                self.wait_calls.append(timeout)
                return self.returncode
        with patch.object(browser_manager, '_use_reaper_service', return_value=True), \
                patch.object(browser_manager.subprocess, 'Popen', FakePopen):
            service._start_process('/usr/lib/chromium/chromedriver')
            process = created['process']
            self.assertEqual(process.cmd[:5], [sys.executable, '-m', 'javsp_web.browser_reaper', '--',
                                               '/usr/lib/chromium/chromedriver'])
            self.assertEqual(process.cmd[5], '--enable-chrome-logs')
            self.assertTrue(process.cmd[6].startswith('--port='))
            self.assertIn(str(ROOT), process.kwargs['env']['PYTHONPATH'])
            service.stop()
        self.assertTrue(process.terminated)
        self.assertTrue(process.wait_calls)
        self.assertEqual(service.process, process)


class FakeDesktopProc:
    def __init__(self, argv):
        self.argv = list(argv)
        self.returncode = None
        self.reaped = False
        self.terminated = False
        self.killed = False
        self.ignore_term = False

    def poll(self):
        if self.returncode is not None:
            self.reaped = True
        return self.returncode

    def terminate(self):
        self.terminated = True
        if not self.ignore_term:
            self.returncode = -15

    def kill(self):
        self.killed = True
        self.returncode = -9

    def wait(self, timeout=None):
        if self.returncode is None:
            raise subprocess.TimeoutExpired(self.argv, timeout)
        self.reaped = True
        return self.returncode

    @property
    def defunct(self):
        return self.returncode is not None and not self.reaped


class DesktopSupervisorReapingTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix='javsp-reap-desktop-'))
        self.addCleanup(lambda: __import__('shutil').rmtree(self.tmp, True))
        (self.tmp / 'x11').mkdir()
        self.spawned = []
        self.display_ready = False
        self.port_open = False
        self.now = 1000.0
        self.make_owner()

    def make_owner(self):
        self.owner = browser_manager.DesktopSupervisor(
            display=':97', vnc_port=5977, spawn=self.spawn,
            socket_dir=self.tmp / 'x11', lock_dir=self.tmp,
            control_path=self.tmp / 'control.sock',
            display_ready=lambda: self.display_ready,
            port_open=lambda: self.port_open,
            clock=lambda: self.now, vnc_idle=600, start_timeout=.05)
        self.addCleanup(self.owner.shutdown)

    def spawn(self, argv):
        proc = FakeDesktopProc(argv)
        self.spawned.append(proc)
        if argv[0] == 'Xvfb': self.display_ready = True
        if argv[0] == 'x11vnc': self.port_open = True
        return proc

    def assert_no_defunct(self):
        self.assertEqual([(proc.argv[0], proc.returncode) for proc in self.spawned if proc.defunct], [])

    def test_normal_failure_concurrent_and_rapid_desktop_operations_reap_children(self):
        self.assertTrue(self.owner.ensure_display(timeout=.5))
        self.assertTrue(self.owner.ensure_vnc(timeout=.5))
        self.owner.connections = lambda: False
        self.now += 601
        self.owner.tick(display=False, vnc=True)
        self.port_open = False
        self.assertTrue(self.owner.ensure_vnc(timeout=.5))
        self.owner.shutdown()
        self.assert_no_defunct()
        self.assertTrue(all(proc.reaped for proc in self.spawned))

        # Failed x11vnc start must reap its child and keep the display alive.
        self.owner = browser_manager.DesktopSupervisor(
            display=':98', vnc_port=5978, spawn=self.spawn,
            socket_dir=self.tmp / 'x11', lock_dir=self.tmp,
            control_path=self.tmp / 'control2.sock',
            display_ready=lambda: self.display_ready, port_open=lambda: False,
            clock=lambda: self.now, vnc_idle=600, start_timeout=.05)
        self.addCleanup(self.owner.shutdown)
        self.assertTrue(self.owner.ensure_display(timeout=.5))
        with self.assertRaisesRegex(RuntimeError, 'x11vnc'):
            self.owner.ensure_vnc(timeout=.02)
        self.assert_no_defunct()
        failed_vnc = self.spawned[-1]
        self.assertTrue(failed_vnc.reaped)
        self.owner.shutdown()
        self.assert_no_defunct()
        self.assertTrue(all(proc.reaped for proc in self.spawned))

    def test_concurrent_requests_and_stubborn_child_terminate_are_reaped(self):
        self.assertTrue(self.owner.ensure_display(timeout=.5))
        results = []
        def request():
            try: results.append(self.owner.ensure_vnc(timeout=.5))
            except RuntimeError as exc: results.append(exc)
        workers = [threading.Thread(target=request) for _ in range(10)]
        for worker in workers: worker.start()
        for worker in workers: worker.join(5)
        self.assertEqual(results.count(True), 1)
        vnc = self.spawned[-1]
        vnc.ignore_term = True
        self.owner.shutdown()
        self.assertTrue(vnc.killed)
        self.assertTrue(vnc.reaped)
        self.assert_no_defunct()

    def test_child_that_exited_before_poll_is_reaped(self):
        self.assertTrue(self.owner.ensure_display(timeout=.5))
        self.assertTrue(self.owner.ensure_vnc(timeout=.5))
        for proc in self.spawned:
            proc.returncode = 1
        self.owner.tick(display=True, vnc=True)
        self.owner.shutdown()
        self.assertTrue(all(proc.reaped for proc in self.spawned))
        self.assert_no_defunct()

    def test_failed_display_start_reaps_xvfb(self):
        def broken_display(argv):
            proc = FakeDesktopProc(argv)
            self.spawned.append(proc)
            return proc
        self.owner.spawn = broken_display
        self.assertFalse(self.owner.ensure_display(timeout=.02))
        self.assertEqual([proc.argv[0] for proc in self.spawned], ['Xvfb'])
        self.assertTrue(self.spawned[0].reaped)
        self.assert_no_defunct()


class FakeReapingDriver:
    def __init__(self, tree, page=NORMAL, fail_get=False):
        self.tree = tree
        self.main = tree.add()
        self.helpers = [tree.add() for _ in range(3)]
        self.reaper = tree.reaper()
        self.reaper.child_pid = self.main
        self.current_url = 'about:blank'
        self.page_source = page
        self.cookies = []
        self.refreshes = 0
        self.closed = False
        self.fail_get = fail_get

    def get(self, url):
        if self.fail_get:
            raise RuntimeError('navigation failed')
        self.current_url = url

    def add_cookie(self, cookie):
        self.cookies.append(cookie)

    def refresh(self):
        self.refreshes += 1

    def quit(self):
        self.reaper.cleanup(force=True)
        self.closed = True


class BrowserSessionReapingTests(unittest.TestCase):
    def setUp(self):
        self.trees = []
        self.drivers = []
        self.lock = threading.Lock()
        self.manager = browser_manager.BrowserManager(
            driver_factory=self.factory, desktop_lock=threading.Lock())
        self.addCleanup(self.manager.shutdown)
        self.token = self.manager.register_scope('reaping')['JAVSP_MANUAL_BROWSER_TOKEN']

    def factory(self, proxy):
        tree = FakeTree()
        page = CHALLENGE if len(self.trees) % 2 else NORMAL
        driver = FakeReapingDriver(tree, page=page)
        with self.lock:
            self.trees.append(tree)
            self.drivers.append(driver)
        return driver

    def assert_all_reaped(self):
        for tree in self.trees:
            self.assertEqual(tree.defunct(), 0)
            self.assertEqual(tree.alive(), 0)
        for tree in self.trees:
            self.assertTrue(all(proc['state'] == 'reaped' for proc in tree.procs.values()))

    def _active(self):
        return [item for item in self.manager.status() if item['phase'] not in ('ended', 'failed')]

    def _wait(self, predicate, timeout=3):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            value = predicate()
            if value:
                return value
            time.sleep(.01)
        self.fail('condition not reached')

    def test_normal_exception_cancel_timeout_and_switch_reap_every_driver_tree(self):
        # Normal completion keeps the driver for reuse; closing the scope reaps it.
        self.manager.driver_factory = lambda proxy: self._driver(NORMAL)
        result = self.manager.fetch(self.token, 'https://site.test/', 2, {}, '')
        self.assertIn('Film metadata', result['response'])
        terminal = next(item for item in self.manager.status() if item['scope'] == 'reaping')
        self.assertEqual(terminal['phase'], 'ended')
        self.assertEqual(terminal['terminal_reason'], 'completed')
        self.manager.close_scope('reaping')
        self.assert_all_reaped()

        # Navigation exception must close and reap the failed session's driver.
        self.manager.driver_factory = lambda proxy: self._driver(NORMAL, fail_get=True)
        failed = self.manager.register_scope('failure')['JAVSP_MANUAL_BROWSER_TOKEN']
        with self.assertRaises(ValueError):
            self.manager.fetch(failed, 'https://site.test/', 2, {}, '')
        self.assertEqual(next(item for item in self.manager.status()
                              if item['scope'] == 'failure')['terminal_reason'], 'navigation_failed')
        self.assert_all_reaped()

        # Cancel while waiting.
        self.manager.driver_factory = lambda proxy: self._driver(CHALLENGE)
        cancel_token = self.manager.register_scope('cancel')['JAVSP_MANUAL_BROWSER_TOKEN']
        worker, errors = self._fetch_async(cancel_token, 'https://site.test/', 3)
        session = self._wait(lambda: next((item for item in self._active()
                                           if item['scope'] == 'cancel'), None))
        self.manager.cancel(session['id'])
        worker.join(3)
        self.assertFalse(worker.is_alive())
        self.assertTrue(errors)
        self.assert_all_reaped()

        # Timeout while waiting.
        timeout_token = self.manager.register_scope('timeout')['JAVSP_MANUAL_BROWSER_TOKEN']
        with self.assertRaisesRegex(ValueError, '超时'):
            self.manager.fetch(timeout_token, 'https://site.test/', .05, {}, '')
        self.assertEqual(next(item for item in self.manager.status()
                              if item['scope'] == 'timeout')['terminal_reason'], 'timeout')
        self.assert_all_reaped()

        # Switching to another host evicts and reaps the previous driver.
        self.manager.driver_factory = lambda proxy: self._driver(NORMAL)
        switch_token = self.manager.register_scope('switch')['JAVSP_MANUAL_BROWSER_TOKEN']
        self.manager.fetch(switch_token, 'https://one.test/', 2, {}, '')
        self.manager.fetch(switch_token, 'https://two.test/', 2, {}, '')
        self.assertTrue(self.drivers[-2].closed)
        self.manager.close_scope('switch')
        self.assert_all_reaped()

    def _driver(self, page, fail_get=False):
        tree = FakeTree()
        driver = FakeReapingDriver(tree, page=page, fail_get=fail_get)
        with self.lock:
            self.trees.append(tree)
            self.drivers.append(driver)
        return driver

    def _fetch_async(self, token, url, timeout):
        errors = []
        def run():
            try:
                self.manager.fetch(token, url, timeout, {}, '')
            except ValueError as exc:
                errors.append(str(exc))
        worker = threading.Thread(target=run, daemon=True)
        worker.start()
        return worker, errors

    def test_concurrent_and_rapid_session_switches_leave_zero_defunct(self):
        # Two concurrent scopes: one waits, the other stays queued, then both close.
        self.manager.driver_factory = lambda proxy: self._driver(CHALLENGE)
        first = self.manager.register_scope('concurrent-a')['JAVSP_MANUAL_BROWSER_TOKEN']
        second = self.manager.register_scope('concurrent-b')['JAVSP_MANUAL_BROWSER_TOKEN']
        first_worker = self._fetch_async(first, 'https://a.test/', 3)
        waiting = self._wait(lambda: next((item for item in self._active()
                                           if item['scope'] == 'concurrent-a'
                                           and item['phase'] == 'waiting'), None))
        second_worker = self._fetch_async(second, 'https://b.test/', 3)
        self._wait(lambda: len(self._active()) == 2)
        queued = next(item for item in self._active() if item['scope'] == 'concurrent-b')
        self.assertEqual(queued['phase'], 'queued')
        self.manager.cancel(waiting['id'])
        second_waiting = self._wait(lambda: next(
            (item for item in self._active() if item['scope'] == 'concurrent-b'
             and item['phase'] == 'waiting'), None))
        self.manager.cancel(second_waiting['id'])
        for worker, _ in (first_worker, second_worker):
            worker.join(3)
            self.assertFalse(worker.is_alive())
        self.manager.close_scope('concurrent-a')
        self.manager.close_scope('concurrent-b')
        self.assert_all_reaped()

        # Rapid session switching across hosts and scopes.
        for index in range(10):
            scope = f'rapid-{index}'
            token = self.manager.register_scope(scope)['JAVSP_MANUAL_BROWSER_TOKEN']
            self.manager.driver_factory = lambda proxy: self._driver(NORMAL)
            self.manager.fetch(token, f'https://host{index}.test/', 2, {}, '')
            self.manager.close_scope(scope)
            with self.lock:
                snapshot = list(self.trees)
            for tree in snapshot:
                self.assertEqual(tree.defunct(), 0)
                self.assertEqual(tree.alive(), 0)


@unittest.skipUnless(sys.platform.startswith('linux'), 'POSIX /proc zombie accounting required')
class PosixReaperIntegrationTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp(prefix='javsp-reaper-'))
        cls.helper = cls.tmp / 'fake_chromedriver.py'
        cls.helper.write_text(HELPER_SOURCE, encoding='utf-8')
        cls.env = os.environ.copy()
        cls.env['PYTHONPATH'] = str(ROOT) + ((os.pathsep + cls.env['PYTHONPATH'])
                                             if cls.env.get('PYTHONPATH') else '')

    @classmethod
    def tearDownClass(cls):
        import shutil
        shutil.rmtree(cls.tmp, True)

    def marker(self):
        return 'z' + uuid.uuid4().hex[:10]

    def wrapper(self, marker, mode):
        return subprocess.Popen(
            [sys.executable, '-m', 'javsp_web.browser_reaper', '--',
             sys.executable, str(self.helper), marker, mode],
            cwd=str(ROOT), env=self.env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

    @staticmethod
    def scan(marker):
        alive = 0
        zombies = 0
        for name in os.listdir('/proc'):
            if not name.isdigit():
                continue
            try:
                text = Path(f'/proc/{name}/stat').read_text(encoding='utf-8', errors='replace')
                comm = text[text.index('(') + 1:text.rindex(')')]
                if comm != marker:
                    continue
                fields = text[text.rindex(')') + 2:].split()
                state = fields[0]
            except (OSError, ValueError, IndexError):
                continue
            if state == 'Z':
                zombies += 1
            else:
                alive += 1
        return alive, zombies

    def wait_marker(self, marker, predicate, timeout=3):
        deadline = time.monotonic() + timeout
        last = (0, 0)
        while time.monotonic() < deadline:
            last = self.scan(marker)
            if predicate(*last):
                return last
            time.sleep(.02)
        return last

    def assert_clean(self, marker):
        alive, zombies = self.wait_marker(marker, lambda a, z: a == 0 and z == 0)
        self.assertEqual(zombies, 0, f'{marker} left defunct processes')
        self.assertEqual(alive, 0, f'{marker} left live processes')

    def test_normal_and_crashing_drivers_leave_no_marker_processes_or_zombies(self):
        for mode, expected in (('driver-normal', 0), ('driver-crash', 7)):
            with self.subTest(mode):
                marker = self.marker()
                process = self.wrapper(marker, mode)
                self.assertEqual(process.wait(timeout=10), expected)
                self.assert_clean(marker)

    def test_orphaned_descendant_is_reaped_while_driver_is_still_running(self):
        marker = self.marker()
        process = self.wrapper(marker, 'driver-orphan')
        try:
            started = self.wait_marker(marker, lambda alive, zombies: alive >= 2)
            self.assertGreaterEqual(started[0], 2, 'the driver and its grandchild started')
            state = self.wait_marker(marker, lambda alive, zombies: alive == 1 and zombies == 0)
            self.assertEqual(state, (1, 0), 'the long-lived driver stays while its orphan is reaped')
        finally:
            process.terminate()
            self.assertEqual(process.wait(timeout=10), 0)
        self.assert_clean(marker)

    def test_termination_and_stubborn_tree_escalation_reap_everything(self):
        for mode in ('driver-forever', 'driver-ignore'):
            with self.subTest(mode):
                marker = self.marker()
                process = self.wrapper(marker, mode)
                state = self.wait_marker(marker, lambda alive, zombies: alive >= 2)
                self.assertGreaterEqual(state[0], 2, 'the fake driver and helper started')
                started = time.monotonic()
                process.terminate()
                self.assertEqual(process.wait(timeout=10), 0)
                if mode == 'driver-ignore':
                    self.assertGreaterEqual(time.monotonic() - started, 2.0)
                self.assert_clean(marker)

    def test_concurrent_sessions_and_rapid_switches_leave_zero_zombies(self):
        markers = []
        sessions = []
        for index, mode in enumerate(('driver-normal', 'driver-crash', 'driver-forever', 'driver-normal')):
            marker = self.marker()
            markers.append((marker, mode))
            sessions.append((self.wrapper(marker, mode), marker, mode))
        for process, marker, mode in sessions:
            if mode == 'driver-forever':
                self.wait_marker(marker, lambda alive, zombies: alive >= 2)
                process.terminate()
        for process, marker, mode in sessions:
            expected = 7 if mode == 'driver-crash' else 0
            self.assertEqual(process.wait(timeout=10), expected)
        for marker, _ in markers:
            self.assert_clean(marker)

        for _ in range(6):
            marker = self.marker()
            process = self.wrapper(marker, 'driver-forever')
            self.wait_marker(marker, lambda alive, zombies: alive >= 2)
            process.terminate()
            self.assertEqual(process.wait(timeout=10), 0)
            self.assert_clean(marker)


HELPER_SOURCE = r'''
import ctypes
import os
import signal
import subprocess
import sys
import time

marker, mode = sys.argv[1], sys.argv[2]
try:
    ctypes.CDLL(None).prctl(15, marker.encode(), 0, 0, 0)
except Exception:
    pass


def child(child_mode):
    return subprocess.Popen([sys.executable, __file__, marker, child_mode])


if mode == 'exit':
    sys.exit(0)
if mode == 'short':
    time.sleep(0.3)
    sys.exit(0)
if mode == 'sleep':
    time.sleep(60)
    sys.exit(0)
if mode == 'ignore':
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    time.sleep(60)
    sys.exit(0)
if mode == 'grand':
    child('short')
    sys.exit(0)
if mode == 'driver-normal':
    for index in range(3):
        child('exit' if index < 2 else 'sleep')
    time.sleep(0.15)
    sys.exit(0)
if mode == 'driver-crash':
    for index in range(3):
        child('exit' if index < 2 else 'sleep')
    time.sleep(0.15)
    sys.exit(7)
if mode == 'driver-orphan':
    helper = child('grand')
    helper.wait()
    time.sleep(60)
    sys.exit(0)
if mode == 'driver-forever':
    for _ in range(2):
        child('sleep')
    time.sleep(60)
    sys.exit(0)
if mode == 'driver-ignore':
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    child('ignore')
    child('sleep')
    time.sleep(60)
    sys.exit(0)
sys.exit(2)
'''


if __name__ == '__main__':
    unittest.main()
