"""P3b-linux: cross-process desktop lease (browser-acquire/browser-release).

Protocol tests drive DesktopSupervisor._answer over socket.socketpair so they
run on every host; the end-to-end control-socket tests need AF_UNIX and run in
CI (Linux). The Go client side is covered by go/internal/browser/lease_test.go
and, against the real supervisor, by the CI A/B job.
"""
import contextlib
import json
import os
import shutil
import socket
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest.mock import patch

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT))

AF_UNIX = getattr(socket, 'AF_UNIX', None)
HAS_AF_UNIX = AF_UNIX is not None


class FakeProc:
    def __init__(self, argv):
        self.argv = list(argv)
        self.returncode = None

    def poll(self):
        return self.returncode

    def terminate(self):
        self.returncode = -15

    def kill(self):
        self.returncode = -9

    def wait(self, timeout=None):
        return self.returncode


def read_line(sock, timeout=3.0):
    sock.settimeout(timeout)
    data = b''
    while not data.endswith(b'\n'):
        chunk = sock.recv(256)
        if not chunk:
            break
        data += chunk
    return data.decode(errors='replace').strip()


class LeaseProtocolTests(unittest.TestCase):
    def setUp(self):
        from javsp_web.browser_manager import DesktopSupervisor
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp, True)
        (self.tmp / 'x11').mkdir()
        self.display_ready = False
        self.port_open = False
        self.supervisor = DesktopSupervisor(
            display=':97', vnc_port=5977, spawn=self.spawn,
            socket_dir=self.tmp / 'x11', lock_dir=self.tmp,
            control_path=self.tmp / 'control.sock',
            display_ready=lambda: self.display_ready,
            port_open=lambda: self.port_open,
            clock=time.monotonic, vnc_idle=600, start_timeout=.2)
        self.addCleanup(self.supervisor.shutdown)
        self.clients = []

    def spawn(self, argv):
        proc = FakeProc(argv)
        if argv[0] == 'Xvfb':
            self.display_ready = True
        if argv[0] == 'x11vnc':
            self.port_open = True
        return proc

    def connect(self):
        """One control conversation: returns the client end; _answer serves
        the other end in a daemon thread (mirrors serve_control)."""
        client, server = socket.socketpair()
        self.clients.append(client)
        threading.Thread(target=self.supervisor._answer, args=(server,), daemon=True).start()
        return client

    def tearDown(self):
        for client in self.clients:
            with contextlib.suppress(OSError):
                client.close()

    def command(self, sock, line):
        sock.sendall(line.encode() + b'\n')
        return read_line(sock)

    def test_acquire_release_cycle(self):
        holder = self.connect()
        self.assertEqual(self.command(holder, 'browser-acquire go-1'), 'ok')
        status = json.loads(self.command(self.connect(), 'status'))
        self.assertEqual(status['browser_lease_owner'], 'go-1')
        # Second owner is refused while the lease is held.
        self.assertEqual(self.command(self.connect(), 'browser-acquire go-2'), 'error desktop busy')
        # Explicit release frees the desktop.
        self.assertEqual(self.command(holder, 'browser-release'), 'ok')
        self.assertEqual(self.command(self.connect(), 'browser-acquire go-2'), 'ok')

    def test_holder_disconnect_releases_lease(self):
        holder = self.connect()
        self.assertEqual(self.command(holder, 'browser-acquire go-crash'), 'ok')
        holder.close()  # simulated Go process crash: EOF must release
        deadline = time.monotonic() + 3
        granted = False
        while time.monotonic() < deadline:
            reply = self.command(self.connect(), 'browser-acquire go-next')
            if reply == 'ok':
                granted = True
                break
            time.sleep(.05)
        self.assertTrue(granted, 'lease must release when the holder connection drops')

    def test_release_from_non_holder_keeps_lease(self):
        holder = self.connect()
        self.assertEqual(self.command(holder, 'browser-acquire go-1'), 'ok')
        stranger = self.connect()
        self.assertEqual(self.command(stranger, 'browser-release'), 'ok')  # idempotent no-op
        self.assertEqual(self.command(self.connect(), 'browser-acquire go-2'), 'error desktop busy')
        self.assertEqual(self.command(holder, 'browser-release'), 'ok')

    def test_missing_owner_refused(self):
        self.assertEqual(self.command(self.connect(), 'browser-acquire'), 'error missing owner')
        self.assertEqual(self.command(self.connect(), 'browser-acquire   '), 'error missing owner')

    def test_unknown_command_shape_unchanged(self):
        # The Go client maps this exact reply to ErrLeaseUnsupported.
        self.assertEqual(self.command(self.connect(), 'bogus'), 'error unknown command')

    def test_vnc_and_status_regression(self):
        self.assertEqual(self.command(self.connect(), 'vnc-start'), 'ok')
        status = json.loads(self.command(self.connect(), 'status'))
        self.assertTrue(status['display_running'])
        self.assertTrue(status['vnc_started'])
        self.assertIsNone(status['browser_lease_owner'])

    def test_shutdown_wakes_holder(self):
        holder = self.connect()
        self.assertEqual(self.command(holder, 'browser-acquire go-1'), 'ok')
        self.supervisor.shutdown()
        # The holder's blocking recv must see EOF (no hung lease thread).
        holder.settimeout(3)
        self.assertEqual(holder.recv(64), b'')


@unittest.skipUnless(HAS_AF_UNIX, 'AF_UNIX control socket requires Linux/macOS')
class LeaseEndToEndTests(unittest.TestCase):
    def setUp(self):
        from javsp_web.browser_manager import DesktopSupervisor
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp, True)
        (self.tmp / 'x11').mkdir()
        self.control = self.tmp / 'control.sock'
        self.supervisor = DesktopSupervisor(
            display=':97', vnc_port=5977, spawn=self.spawn,
            socket_dir=self.tmp / 'x11', lock_dir=self.tmp,
            control_path=self.control,
            display_ready=lambda: True, port_open=lambda: False,
            clock=time.monotonic, vnc_idle=600, start_timeout=.2)
        self.thread = threading.Thread(target=self.supervisor.serve_control, daemon=True)
        self.thread.start()
        deadline = time.monotonic() + 3
        while not self.control.exists() and time.monotonic() < deadline:
            time.sleep(.02)
        self.assertTrue(self.control.exists(), 'control socket did not appear')
        self.addCleanup(self.supervisor.shutdown)

    def spawn(self, argv):
        return FakeProc(argv)

    def test_python_client_acquire_busy_release(self):
        from javsp_web.browser_manager import DesktopLeaseClient, acquire_desktop_lease
        first = DesktopLeaseClient(path=str(self.control), owner='py-1')
        self.assertTrue(first.acquire(timeout=1))
        self.addCleanup(first.release)
        # Busy: a second client times out with the frozen RuntimeError shape.
        second = DesktopLeaseClient(path=str(self.control), owner='py-2')
        with self.assertRaises(RuntimeError):
            second.acquire(timeout=.3)
        # The Go-style raw protocol still sees the lease.
        assert AF_UNIX is not None  # class is skipped without AF_UNIX
        raw = socket.socket(AF_UNIX, socket.SOCK_STREAM)
        raw.connect(str(self.control))
        raw.sendall(b'browser-acquire go-1\n')
        self.assertEqual(read_line(raw), 'error desktop busy')
        raw.close()
        first.release()
        with patch.dict(os.environ, {'JAVSP_XDESKTOP_CONTROL': str(self.control)}):
            helper = acquire_desktop_lease(timeout=1)
        self.assertIsNotNone(helper)
        helper.release()

    def test_client_without_supervisor_falls_back(self):
        from javsp_web.browser_manager import DesktopLeaseClient, acquire_desktop_lease
        client = DesktopLeaseClient(path=str(self.tmp / 'absent.sock'))
        self.assertFalse(client.acquire(timeout=.2))
        os.environ['JAVSP_XDESKTOP_CONTROL'] = str(self.tmp / 'absent.sock')
        try:
            self.assertIsNone(acquire_desktop_lease(timeout=.2))
        finally:
            del os.environ['JAVSP_XDESKTOP_CONTROL']

    def test_client_crash_releases(self):
        from javsp_web.browser_manager import DesktopLeaseClient
        holder = DesktopLeaseClient(path=str(self.control), owner='py-crash')
        self.assertTrue(holder.acquire(timeout=1))
        holder.conn.close()  # crash without release
        holder.conn = None
        deadline = time.monotonic() + 3
        granted = False
        while time.monotonic() < deadline:
            nxt = DesktopLeaseClient(path=str(self.control), owner='py-next')
            if nxt.acquire(timeout=.2):
                granted = True
                nxt.release()
                break
            time.sleep(.05)
        self.assertTrue(granted)


if __name__ == '__main__':
    unittest.main()
