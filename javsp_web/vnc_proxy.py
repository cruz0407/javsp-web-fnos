"""Authenticated and continuously revocable remote desktop forwarding."""
import asyncio
import os
import threading
from fastapi import WebSocket

LOCAL_VNC_HOSTS = ('127.0.0.1', 'localhost', '::1')


def desktop_managed():
    """Only a VNC server inside this container is ours to start."""
    return os.environ.get('JAVSP_GOOGLE_VNC_HOST', '127.0.0.1').strip().lower() in LOCAL_VNC_HOSTS


async def ensure_desktop(timeout=12):
    """Ask the desktop owner to start x11vnc; never block a viewer on its own failure."""
    if not desktop_managed(): return False
    path = os.environ.get('JAVSP_XDESKTOP_CONTROL', '/tmp/javsp-xdesktop.sock')
    try:
        reader, writer = await asyncio.wait_for(asyncio.open_unix_connection(path), 1)
    except (AttributeError, OSError, NotImplementedError, asyncio.TimeoutError):
        return False
    try:
        writer.write(b'vnc-start\n'); await writer.drain()
        return (await asyncio.wait_for(reader.read(64), timeout)).startswith(b'ok')
    except (OSError, asyncio.TimeoutError):
        return False
    finally:
        writer.close()
        try: await writer.wait_closed()
        except (OSError, RuntimeError): pass


class _Viewer:
    __slots__ = ('session_id', 'websocket', 'loop', 'done')

    def __init__(self, session_id, websocket, loop):
        self.session_id = session_id
        self.websocket = websocket
        self.loop = loop
        self.done = asyncio.Event()


class DesktopHub:
    """Keep one VNC stream alive so a switched session never shares a screen.

    A reconnect or a switch to another waiting session closes the previous
    WebSocket and waits for its VNC socket to close before the new viewer
    connects. ``revoke`` lets the browser manager take access away immediately
    on cancel, expiry, task end, logout or demotion.
    """

    def __init__(self):
        self._lock = threading.Lock()
        self.current = None

    async def claim(self, session_id, websocket):
        viewer = _Viewer(session_id, websocket, asyncio.get_running_loop())
        with self._lock:
            previous, self.current = self.current, viewer
        try:
            if previous is not None:
                await self._close(previous)
        except BaseException:
            self.release(viewer)
            raise
        return viewer

    async def _close(self, viewer):
        try:
            await viewer.websocket.close(code=1008)
        except Exception:
            pass
        try:
            await asyncio.wait_for(viewer.done.wait(), 1)
        except Exception:
            pass

    def release(self, viewer):
        with self._lock:
            if self.current is viewer:
                self.current = None
        viewer.done.set()

    def superseded(self, viewer):
        with self._lock:
            return self.current is not viewer

    def revoke(self, session_id=None):
        """Close the live desktop, from the event loop or a worker thread."""
        with self._lock:
            viewer = self.current
            if viewer is None or (session_id is not None and viewer.session_id != session_id):
                return
        try:
            viewer.loop.call_soon_threadsafe(lambda: asyncio.ensure_future(self._close(viewer)))
        except RuntimeError:
            pass


hub = DesktopHub()


async def forward_vnc(websocket: WebSocket, allowed, session_id='', desktop_hub=None):
    desktop_hub = desktop_hub or hub
    viewer = None
    writer = None
    try:
        if not allowed():
            await websocket.close(code=1008)
            return
        viewer = await desktop_hub.claim(session_id, websocket)
        if desktop_hub.superseded(viewer) or not allowed():
            await websocket.close(code=1008)
            return
        await ensure_desktop()
        # The desktop owner may have taken seconds to start x11vnc; the
        # session can end, lose ownership or lose admin permission meanwhile.
        if desktop_hub.superseded(viewer) or not allowed():
            await websocket.close(code=1008)
            return
        try:
            reader, writer = await asyncio.open_connection(os.environ.get('JAVSP_GOOGLE_VNC_HOST', '127.0.0.1'),
                                                          int(os.environ.get('JAVSP_GOOGLE_VNC_PORT', '5900')))
        except OSError:
            await websocket.close(code=1011)
            return
        if desktop_hub.superseded(viewer) or not allowed():
            await websocket.close(code=1008)
            return
        await websocket.accept()
        if desktop_hub.superseded(viewer) or not allowed():
            await websocket.close(code=1008)
            return

        def usable():
            return not desktop_hub.superseded(viewer) and allowed()

        async def inbound():
            while True:
                message = await websocket.receive()
                if message['type'] == 'websocket.disconnect':
                    return
                if not usable():
                    return
                payload = message.get('bytes')
                if payload is None and message.get('text') is not None:
                    payload = message['text'].encode()
                if payload:
                    writer.write(payload)
                    await writer.drain()

        async def outbound():
            while payload := await reader.read(65536):
                if not usable():
                    return
                await websocket.send_bytes(payload)

        async def watch():
            while True:
                await asyncio.sleep(.1)
                if not usable():
                    await websocket.close(code=1008)
                    return

        jobs = {asyncio.create_task(fn()) for fn in (inbound, outbound, watch)}
        try:
            await asyncio.wait(jobs, return_when=asyncio.FIRST_COMPLETED)
        finally:
            for job in jobs:
                job.cancel()
            await asyncio.gather(*jobs, return_exceptions=True)
    finally:
        if writer is not None:
            writer.close()
            await writer.wait_closed()
        if viewer is not None:
            desktop_hub.release(viewer)
        try:
            await websocket.close(code=1000)
        except Exception:
            pass