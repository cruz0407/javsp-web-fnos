"""Authenticated and continuously revocable remote desktop forwarding."""
import asyncio
import os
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


async def forward_vnc(websocket: WebSocket, allowed):
    if not allowed():
        await websocket.close(code=1008); return
    await ensure_desktop()
    try:
        reader, writer = await asyncio.open_connection(os.environ.get('JAVSP_GOOGLE_VNC_HOST', '127.0.0.1'),
                                                      int(os.environ.get('JAVSP_GOOGLE_VNC_PORT', '5900')))
    except OSError:
        await websocket.close(code=1011); return
    await websocket.accept()
    async def inbound():
        while True:
            message = await websocket.receive()
            if message['type'] == 'websocket.disconnect': return
            if not allowed(): return
            payload = message.get('bytes')
            if payload is None and message.get('text') is not None: payload = message['text'].encode()
            if payload: writer.write(payload); await writer.drain()
    async def outbound():
        while payload := await reader.read(65536):
            if not allowed(): return
            await websocket.send_bytes(payload)
    async def watch():
        while True:
            await asyncio.sleep(.5)
            if not allowed():
                await websocket.close(code=1008); return
    jobs = {asyncio.create_task(fn()) for fn in (inbound, outbound, watch)}
    try: await asyncio.wait(jobs, return_when=asyncio.FIRST_COMPLETED)
    finally:
        for job in jobs: job.cancel()
        await asyncio.gather(*jobs, return_exceptions=True)
        writer.close(); await writer.wait_closed()
