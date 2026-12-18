"""Route G: one desktop owner, restart-safe Xvfb, on-demand x11vnc."""
import asyncio
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import tempfile
import threading
import time
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parent.parent


class FakeProc:
    def __init__(self, argv):
        self.argv = list(argv)
        self.returncode = None
        self.signals = []
    def poll(self): return self.returncode
    def terminate(self): self.signals.append('terminate'); self.returncode = -15
    def kill(self): self.signals.append('kill'); self.returncode = -9
    def wait(self, timeout=None): return self.returncode
    def exit(self, code=1): self.returncode = code


class DesktopSupervisorTests(unittest.TestCase):
    def setUp(self):
        from javsp_web.browser_manager import DesktopSupervisor
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp, True)
        (self.tmp / 'x11').mkdir()
        self.spawned = []
        self.display_ready = False
        self.port_open = False
        self.now = 1000.0
        self.owner = DesktopSupervisor(
            display=':97', vnc_port=5977, spawn=self.spawn,
            socket_dir=self.tmp / 'x11', lock_dir=self.tmp,
            control_path=self.tmp / 'control.sock',
            display_ready=lambda: self.display_ready,
            port_open=lambda: self.port_open,
            clock=lambda: self.now, vnc_idle=600, start_timeout=.2)
        self.addCleanup(self.owner.shutdown)

    def spawn(self, argv):
        proc = FakeProc(argv)
        self.spawned.append(proc)
        if argv[0] == 'Xvfb': self.display_ready = True
        if argv[0] == 'x11vnc': self.port_open = True
        return proc

    def lock(self, pid):
        (self.tmp / '.X97-lock').write_text(str(pid))
        (self.tmp / 'x11' / 'X97').write_text('')

    def test_stale_display_lock_from_a_dead_owner_is_removed_before_start(self):
        self.lock(999999999)
        self.assertTrue(self.owner.ensure_display(timeout=.5))
        self.assertFalse((self.tmp / '.X97-lock').exists())
        self.assertEqual([proc.argv[0] for proc in self.spawned], ['Xvfb'])
        self.assertEqual(self.spawned[0].argv[1:3], [':97', '-screen'])

    def test_lock_with_a_live_owner_is_never_deleted_and_no_second_xvfb_starts(self):
        self.lock(os.getpid())
        self.assertFalse(self.owner.ensure_display(timeout=.05))
        self.assertTrue((self.tmp / '.X97-lock').exists())
        self.assertEqual(self.spawned, [])

    def test_supervise_restarts_a_dead_xvfb_and_keeps_one_live_display(self):
        self.assertTrue(self.owner.ensure_display(timeout=.5))
        self.spawned[0].exit(1)
        self.assertTrue(self.owner.tick(display=True, vnc=False))
        self.assertEqual([proc.argv[0] for proc in self.spawned], ['Xvfb', 'Xvfb'])
        self.assertTrue(self.owner.tick(display=True, vnc=False))
        self.assertEqual(len(self.spawned), 2)

    def test_concurrent_desktop_requests_start_x11vnc_only_once(self):
        self.assertTrue(self.owner.ensure_display(timeout=.5))
        results = []
        def request():
            try: results.append(self.owner.ensure_vnc(timeout=1))
            except RuntimeError as exc: results.append(exc)
        workers = [threading.Thread(target=request) for _ in range(8)]
        for worker in workers: worker.start()
        for worker in workers: worker.join(5)
        self.assertEqual(len(self.spawned), 2)
        self.assertEqual(self.spawned[1].argv[0], 'x11vnc')
        self.assertEqual(results.count(True), 1)

    def test_failed_x11vnc_start_cleans_its_child_and_leaves_the_display_up(self):
        self.assertTrue(self.owner.ensure_display(timeout=.5))
        def broken(argv):
            proc = FakeProc(argv); self.spawned.append(proc); return proc
        self.owner.spawn = broken
        with self.assertRaisesRegex(RuntimeError, 'x11vnc'):
            self.owner.ensure_vnc(timeout=.05)
        self.assertEqual(self.spawned[1].argv[0], 'x11vnc')
        self.assertIn('terminate', self.spawned[1].signals)
        self.assertFalse(self.owner.display_proc.poll() is not None)

    def test_adopts_a_vnc_server_that_is_already_listening(self):
        self.assertTrue(self.owner.ensure_display(timeout=.5))
        self.port_open = True
        self.assertFalse(self.owner.ensure_vnc(timeout=.5))
        self.assertEqual(len(self.spawned), 1)

    def test_idle_x11vnc_stops_only_after_the_last_client_and_only_when_probe_works(self):
        self.assertTrue(self.owner.ensure_display(timeout=.5))
        self.owner.ensure_vnc(timeout=.5)
        vnc = self.spawned[1]
        self.owner.connections = lambda: True
        self.now += 3600
        self.owner.tick(display=False, vnc=True)
        self.assertIsNone(vnc.poll(), 'a connected desktop viewer must keep x11vnc alive')
        self.owner.connections = lambda: None  # probe unusable: stay conservative
        self.now += 3600
        self.owner.tick(display=False, vnc=True)
        self.assertIsNone(vnc.poll())
        self.owner.connections = lambda: False
        self.now += 601
        self.owner.tick(display=False, vnc=True)
        self.assertEqual(vnc.poll(), -15)

    def test_control_socket_starts_and_reports_the_desktop(self):
        if not hasattr(socket, 'AF_UNIX'): self.skipTest('AF_UNIX socket required')
        self.assertTrue(self.owner.ensure_display(timeout=.5))
        thread = threading.Thread(target=self.owner.serve_control, daemon=True)
        thread.start()
        try:
            for _ in range(50):
                if self.owner.control_path.exists(): break
                time.sleep(.02)
            self.assertEqual(self.command('vnc-start'), 'ok')
            status = json.loads(self.command('status'))
            self.assertEqual(status['display'], ':97')
            self.assertEqual(status['vnc_port'], 5977)
            self.assertTrue(status['vnc_started'])
        finally:
            self.owner.stop_control()

    def test_control_socket_reports_start_failure_without_crashing(self):
        if not hasattr(socket, 'AF_UNIX'): self.skipTest('AF_UNIX socket required')
        self.assertTrue(self.owner.ensure_display(timeout=.5))
        def broken(argv):
            proc = FakeProc(argv); self.spawned.append(proc); return proc
        self.owner.spawn = broken
        self.owner.port_open = lambda: False
        thread = threading.Thread(target=self.owner.serve_control, daemon=True)
        thread.start()
        try:
            for _ in range(50):
                if self.owner.control_path.exists(): break
                time.sleep(.02)
            self.assertTrue(self.command('vnc-start').startswith('error'))
        finally:
            self.owner.stop_control()

    def test_control_reply_starts_the_desktop_and_reports_start_failure(self):
        for outcome, expected in ((True, 'ok'), (RuntimeError('x11vnc 启动失败'), 'error x11vnc 启动失败')):
            client, server = socket.socketpair()
            def start(*args, **kwargs):
                if isinstance(outcome, Exception): raise outcome
                return outcome
            self.owner.ensure_vnc = start
            answer = threading.Thread(target=self.owner._answer, args=(server,), daemon=True)
            answer.start()
            client.sendall(b'vnc-start\n')
            reply = client.recv(4096).decode().strip()
            answer.join(3)
            client.close()
            self.assertEqual(reply, expected)

    def test_closing_and_reopening_the_desktop_starts_a_fresh_vnc_server(self):
        self.assertTrue(self.owner.ensure_display(timeout=.5))
        self.assertTrue(self.owner.ensure_vnc(timeout=.5))
        self.owner.connections = lambda: False
        self.now += 601
        self.owner.tick(display=False, vnc=True)
        self.assertEqual(self.spawned[1].poll(), -15)
        self.port_open = False
        self.assertTrue(self.owner.ensure_vnc(timeout=.5))
        self.assertEqual([proc.argv[0] for proc in self.spawned], ['Xvfb', 'x11vnc', 'x11vnc'])

    def test_three_consecutive_owner_restarts_clear_only_their_own_dead_display_lock(self):
        from javsp_web.browser_manager import DesktopSupervisor
        for attempt in range(3):
            owner = DesktopSupervisor(
                display=':97', vnc_port=5977, spawn=self.spawn,
                socket_dir=self.tmp / 'x11', lock_dir=self.tmp, control_path=self.tmp / 'control.sock',
                display_ready=lambda: self.display_ready, port_open=lambda: False,
                clock=lambda: self.now)
            self.assertTrue(owner.ensure_display(timeout=.5), attempt)
            self.assertEqual(len(self.spawned), attempt + 1)
            owner.shutdown()
            self.display_ready = False
            if attempt < 2:
                self.lock(999999999)  # the previous owner died without cleaning its X lock

    def test_shutdown_terminates_children_and_removes_the_control_socket(self):
        self.assertTrue(self.owner.ensure_display(timeout=.5))
        self.owner.ensure_vnc(timeout=.5)
        self.owner.control_path.write_text('')
        self.owner.shutdown()
        self.assertEqual(self.spawned[0].poll(), -15)
        self.assertEqual(self.spawned[1].poll(), -15)
        self.assertFalse(self.owner.control_path.exists())

    def command(self, text):
        connection = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        connection.settimeout(3)
        connection.connect(str(self.owner.control_path))
        try:
            connection.sendall(text.encode() + b'\n')
            return connection.recv(4096).decode().strip()
        finally:
            connection.close()


class DesktopEntrypointTests(unittest.TestCase):
    def test_entrypoint_hands_the_desktop_to_one_owner_and_never_starts_vnc_eagerly(self):
        shell = shutil.which('sh')
        if not shell: self.skipTest('POSIX shell required')
        tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, tmp, True)
        log = tmp / 'calls.log'
        (tmp / 'x11').mkdir()
        for name in ('python', 'Xvfb', 'x11vnc', 'id', 'sleep', 'date', 'update-ca-certificates'):
            binary = tmp / name
            binary.write_text('#!/bin/sh\necho "%s $*" >> "%s"\n' % (name, log))
            binary.chmod(0o755)
        # The respawn wrapper measures supervisor uptime with `date +%s`; a
        # constant epoch keeps the backoff arithmetic well defined.
        (tmp / 'date').write_text(f'#!/bin/sh\necho "date $*" >> "{log}"\necho 1000\n')
        (tmp / 'date').chmod(0o755)
        (tmp / 'python').write_text(
            '#!/bin/sh\necho "python $*" >> "%s"\n'
            'case "$*" in *desktop-supervisor*) : > "%s/x11/X97";; esac\n' % (log, tmp))
        (tmp / 'python').chmod(0o755)
        environment = {'PATH': str(tmp), 'HOME': str(tmp), 'DISPLAY': ':97', 'JAVSP_X11_SOCKET_DIR': str(tmp / 'x11')}
        result = subprocess.run([shell, str(ROOT / 'docker-entrypoint.sh')], cwd=str(ROOT), env=environment,
                                capture_output=True, text=True, timeout=60)
        calls = log.read_text().splitlines() if log.exists() else []
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([call for call in calls if call.startswith('Xvfb')], [])
        self.assertEqual([call for call in calls if call.startswith('x11vnc')], [])
        supervisors = [call for call in calls if call.startswith('python') and 'desktop-supervisor' in call]
        servers = [call for call in calls if call.startswith('python') and 'app_supervisor' in call]
        self.assertEqual(len(supervisors), 1, calls)
        self.assertEqual(len(servers), 1, calls)


class VncProxyDesktopTests(unittest.TestCase):
    def setUp(self):
        from javsp_web import vnc_proxy
        self.vnc_proxy = vnc_proxy
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.control = self.tmp / 'control.sock'
        self.events = []
        self.reply = b'ok\n'
        self.server = None
        self.addCleanup(self.stop_control)

    def start_control(self):
        self.server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.server.bind(str(self.control))
        self.server.listen(2)
        thread = threading.Thread(target=self._accept, daemon=True)
        thread.start()

    def _accept(self):
        try: connection, _ = self.server.accept()
        except OSError: return
        with connection:
            self.events.append(connection.recv(64).decode().strip())
            connection.sendall(self.reply)

    def stop_control(self):
        if self.server:
            self.server.close()
            self.server = None
        try: self.control.unlink()
        except OSError: pass

    def fake_websocket(self):
        events = self.events
        class Socket:
            headers = {'origin': 'http://localhost', 'host': 'localhost'}
            async def close(self, code=1000): events.append('close:%d' % code)
            async def accept(self): events.append('accept')
            async def send_bytes(self, payload): pass
            async def receive(self): return {'type': 'websocket.disconnect'}
        return Socket()

    def test_desktop_websocket_starts_the_owner_vnc_before_connecting(self):
        if not hasattr(socket, 'AF_UNIX'): self.skipTest('AF_UNIX socket required')
        self.start_control()
        with patch.dict(os.environ, {'JAVSP_XDESKTOP_CONTROL': str(self.control)}):
            self.assertTrue(asyncio.run(self.vnc_proxy.ensure_desktop(timeout=3)))
        self.assertEqual(self.events, ['vnc-start'])

    def test_forward_asks_the_owner_before_opening_the_desktop_stream(self):
        if not hasattr(socket, 'AF_UNIX'): self.skipTest('AF_UNIX socket required')
        self.start_control()
        listener = socket.socket()
        listener.bind(('127.0.0.1', 0))
        listener.listen(1)
        port = listener.getsockname()[1]
        def serve():
            connection, _ = listener.accept()
            self.events.append('rfb')
            connection.sendall(b'RFB 003.008\n')
            connection.close()
        threading.Thread(target=serve, daemon=True).start()
        environment = {'JAVSP_GOOGLE_VNC_HOST': '127.0.0.1', 'JAVSP_GOOGLE_VNC_PORT': str(port),
                       'JAVSP_XDESKTOP_CONTROL': str(self.control)}
        with patch.dict(os.environ, environment):
            asyncio.run(self.vnc_proxy.forward_vnc(self.fake_websocket(), lambda: True))
        listener.close()
        # forward_vnc's finally closes the viewer WebSocket gracefully (1000)
        # since 9aaedc04 (single-viewer desktop). 'rfb' (server thread) and
        # 'accept' (client coroutine) race across threads: assert the ordered
        # ends and the unordered middle.
        self.assertEqual(self.events[0], 'vnc-start')
        self.assertEqual(self.events[-1], 'close:1000')
        self.assertEqual(sorted(self.events[1:-1]), ['accept', 'rfb'])

    def test_missing_owner_is_not_an_error_for_an_existing_vnc_server(self):
        with patch.dict(os.environ, {'JAVSP_XDESKTOP_CONTROL': str(self.tmp / 'absent.sock')}):
            self.assertFalse(asyncio.run(self.vnc_proxy.ensure_desktop(timeout=3)))

    def test_remote_vnc_host_is_managed_elsewhere(self):
        with patch.dict(os.environ, {'JAVSP_GOOGLE_VNC_HOST': '10.0.0.9'}):
            self.assertFalse(asyncio.run(self.vnc_proxy.ensure_desktop(timeout=3)))
        with patch.dict(os.environ, {'JAVSP_GOOGLE_VNC_HOST': '127.0.0.1'}):
            with patch.dict(os.environ, {'JAVSP_XDESKTOP_CONTROL': str(self.tmp / 'absent.sock')}):
                self.assertFalse(asyncio.run(self.vnc_proxy.ensure_desktop(timeout=3)))

    def test_forward_keeps_working_when_the_owner_is_absent(self):
        listener = socket.socket()
        listener.bind(('127.0.0.1', 0))
        listener.listen(1)
        port = listener.getsockname()[1]
        def serve():
            connection, _ = listener.accept()
            connection.sendall(b'RFB 003.008\n')
            connection.close()
        threading.Thread(target=serve, daemon=True).start()
        ws = self.fake_websocket()
        environment = {'JAVSP_GOOGLE_VNC_HOST': '127.0.0.1', 'JAVSP_GOOGLE_VNC_PORT': str(port),
                       'JAVSP_XDESKTOP_CONTROL': str(self.tmp / 'absent.sock')}
        with patch.dict(os.environ, environment):
            asyncio.run(self.vnc_proxy.forward_vnc(ws, lambda: True))
        listener.close()
        self.assertIn('accept', self.events)


if __name__ == '__main__':
    unittest.main()