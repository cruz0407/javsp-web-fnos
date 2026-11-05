"""Authenticated and continuously revocable remote desktop forwarding."""
import asyncio
import os
from fastapi import WebSocket


async def forward_vnc(websocket: WebSocket, allowed):
    if not allowed():
        await websocket.close(code=1008); return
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
