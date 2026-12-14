"""Run a Chromium driver under a reaping parent process.

Selenium's chromedriver starts Chromium and can exit before every renderer,
GPU or utility helper has been collected. In this container those orphans are
reparented to PID 1, which never calls waitpid(), so each Chromium session
leaves defunct processes behind. This wrapper is used as the executable for
chromedriver on POSIX: it becomes a child subreaper, reaps adopted descendants
while the driver runs, and terminates plus reaps the whole tree before exit.
"""
from __future__ import annotations

import ctypes
import os
import signal
import subprocess
import sys
import time

PR_SET_CHILD_SUBREAPER = 36
SIGTERM = getattr(signal, 'SIGTERM', 15)
SIGKILL = getattr(signal, 'SIGKILL', 9)


def _trace(event, **values):
    path = os.environ.get('JAVSP_BROWSER_REAPER_TRACE')
    if not path:
        return
    try:
        with open(path, 'a', encoding='utf-8') as handle:
            handle.write(f'{time.time():.3f} pid={os.getpid()} {event} {values}\n')
    except OSError:
        pass


def become_subreaper():
    """Make this process collect orphaned descendants instead of PID 1."""
    if not sys.platform.startswith('linux'):
        return False
    try:
        libc = ctypes.CDLL(None, use_errno=True)
        prctl = libc.prctl
        prctl.argtypes = [ctypes.c_int, ctypes.c_ulong, ctypes.c_ulong,
                          ctypes.c_ulong, ctypes.c_ulong]
        prctl.restype = ctypes.c_int
        return prctl(PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) == 0
    except Exception:
        return False


def _reap_any():
    return os.waitpid(-1, os.WNOHANG)


def _live_descendants():
    """Live descendants of this process, using /proc (Linux only)."""
    try:
        entries = os.listdir('/proc')
    except OSError:
        return []
    states = {}
    for name in entries:
        if not name.isdigit():
            continue
        try:
            with open(f'/proc/{name}/stat', encoding='utf-8', errors='replace') as handle:
                text = handle.read()
            fields = text[text.rindex(')') + 2:].split()
            states[int(name)] = (fields[0], int(fields[1]))
        except (OSError, ValueError, IndexError):
            continue
    children = {}
    for pid, (state, ppid) in states.items():
        children.setdefault(ppid, []).append((pid, state))
    live = []
    stack = list(children.get(os.getpid(), ()))
    while stack:
        pid, state = stack.pop()
        if state != 'Z':
            live.append(pid)
        stack.extend(children.get(pid, ()))
    return live


def _signal_tree(child_pid, sig):
    """Signal the driver's session group and every descendant of the wrapper."""
    if child_pid:
        try:
            os.killpg(child_pid, sig)
        except (ProcessLookupError, PermissionError):
            try:
                os.kill(child_pid, sig)
            except (ProcessLookupError, PermissionError):
                pass
        except OSError:
            pass
    for pid in _live_descendants():
        try:
            os.kill(pid, sig)
        except (ProcessLookupError, PermissionError):
            pass


def _spawn(argv):
    kwargs = {}
    if os.name == 'posix':
        kwargs['start_new_session'] = True
    return subprocess.Popen(argv, **kwargs)


class TreeReaper:
    """Supervise one child process tree, reaping all of its descendants."""

    def __init__(self, spawn, *, reap=None, descendants=None, signal_tree=None,
                 sleep=time.sleep, clock=time.monotonic, grace=0.25,
                 term_timeout=3.0, kill_timeout=3.0):
        self.spawn = spawn
        self.reap = reap or _reap_any
        self.descendants = descendants or _live_descendants
        self.signal_tree = signal_tree or _signal_tree
        self.sleep = sleep
        self.clock = clock
        self.grace = grace
        self.term_timeout = term_timeout
        self.kill_timeout = kill_timeout
        self.child = None
        self.child_pid = None
        self.status = None
        self.reaped = 0
        self.no_children = False
        self.stopping = False

    def _drain(self):
        """Reap every exited child/descendant without blocking."""
        reaped = 0
        while True:
            try:
                pid, status = self.reap()
            except ChildProcessError:
                self.no_children = True
                _trace('reap-echild', child=self.child_pid, status=self.status,
                       reaped=self.reaped)
                break
            if not pid:
                self.no_children = False
                break
            self.no_children = False
            reaped += 1
            self.reaped += 1
            _trace('reaped', pid=pid, raw_status=status)
            if pid == self.child_pid:
                self.status = status
        return reaped

    def _alive(self):
        return [pid for pid in self.descendants() if pid != os.getpid()]

    def _wait_until_empty(self, timeout):
        deadline = self.clock() + max(0.0, float(timeout))
        while True:
            self._drain()
            # waitpid reporting ECHILD is the proof that no direct child remains.
            # /proc can briefly show a child as Z before waitpid can collect it.
            if self.no_children and not self._alive():
                return True
            if self.clock() >= deadline:
                return False
            self.sleep(0.01)

    def cleanup(self, force=False):
        """Stop the driver tree if needed and reap every descendant."""
        self._drain()
        _trace('cleanup-start', force=force, child=self.child_pid,
               alive=self._alive(), status=self.status, reaped=self.reaped)
        if not force:
            self._wait_until_empty(self.grace)
        if self._alive() or not self.no_children:
            self.signal_tree(self.child_pid, SIGTERM)
            _trace('cleanup-term', alive=self._alive(), no_children=self.no_children)
            if not self._wait_until_empty(self.term_timeout) and (self._alive() or not self.no_children):
                self.signal_tree(self.child_pid, SIGKILL)
                _trace('cleanup-kill', alive=self._alive(), no_children=self.no_children)
                self._wait_until_empty(self.kill_timeout)
        self._drain()
        if self.status is None and self.child_pid is not None:
            # The driver can exit between the alive check and the last drain;
            # always give waitpid another turn before leaving the wrapper.
            self._drain()
        _trace('cleanup-done', alive=self._alive(), status=self.status, reaped=self.reaped)

    def exit_code(self):
        if self.stopping:
            return 0
        if self.status is not None:
            try:
                return os.waitstatus_to_exitcode(self.status)
            except (AttributeError, ValueError):
                return self.status if isinstance(self.status, int) else 1
        return 1

    def run(self, argv):
        _trace('run-start', argv=argv)
        try:
            self.child = self.spawn(argv)
        except BaseException as exc:
            _trace('spawn-error', error=repr(exc))
            raise
        self.child_pid = getattr(self.child, 'pid', self.child)
        _trace('spawned', child=self.child_pid)
        try:
            while self.status is None and not self.stopping:
                self._drain()
                if self.status is not None or self.stopping:
                    break
                self.sleep(0.02)
            _trace('loop-exit', status=self.status, stopping=self.stopping)
            self.cleanup(force=self.stopping)
            code = self.exit_code()
            _trace('run-exit', code=code)
            return code
        except BaseException as exc:
            _trace('run-error', error=repr(exc))
            self.stopping = True
            try:
                self.cleanup(force=True)
            except Exception:
                pass
            raise


def main(argv=None):
    args = list(sys.argv[1:] if argv is None else argv)
    if args and args[0] == '--':
        args = args[1:]
    if not args:
        print('usage: python -m javsp_web.browser_reaper -- <command> [args...]', file=sys.stderr)
        return 2
    ok = become_subreaper()
    _trace('main', subreaper=ok, args=args)
    reaper = TreeReaper(_spawn)

    def stop(signum, frame):
        reaper.stopping = True

    for sig in (signal.SIGTERM, signal.SIGINT):
        try:
            signal.signal(sig, stop)
        except (ValueError, OSError, AttributeError):
            pass
    return reaper.run(args)


if __name__ == '__main__':
    raise SystemExit(main())
