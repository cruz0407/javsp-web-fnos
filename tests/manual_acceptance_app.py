"""Isolated acceptance server: real Web app + controllable challenge pages.

Run inside the application image (Chromium, Xvfb, x11vnc and noVNC present) so
the shared manual-verification wiring can be exercised with a real desktop
instead of a stubbed browser. Nothing here ships in the product: it seeds a
temporary data directory, serves its own "source" pages and redirects the
JavDB ranking URL to that local fixture.

Usage::

    python tests/manual_acceptance_app.py --port 8090

Control surface (administrator session required, isolated to this fixture):

* ``GET  /__verify/rankings?p=monthly``  challenge until the operator passes it
* ``GET  /__verify/film/<CODE>``         challenge, then the film page
* ``GET  /__verify/plain/<CODE>``        immediate second source (no challenge)
* ``POST /__accept/copy``                start a real copy task for one fixture
* ``GET  /__accept/state``               sessions, desktop owner, tasks, NFOs
"""
from __future__ import annotations

import argparse
import json
import os
import re
import sys
import tempfile
import threading
import uuid
from pathlib import Path
from fastapi import APIRouter, Body, Depends, HTTPException, Request
from fastapi.responses import HTMLResponse, JSONResponse

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

CHALLENGE = """<!doctype html><html><head><meta charset="utf-8">
<title>Just a moment...</title></head>
<body style="margin:0;background:{color};color:#fff;font:20px/1.5 system-ui">
<!-- cloudflare /cdn-cgi/challenge-platform/ fixture, never a real bypass -->
<button id="accept" style="position:fixed;inset:18%;width:64%;height:64%;font-size:28px;border-radius:18px;background:#ffffff18;border:4px solid #ffffffcc"
 onclick="document.cookie='{cookie}={value}; path=/'; location.reload()">继续访问</button>
<p style="position:fixed;bottom:8%;width:100%;text-align:center">该页面由隔离验收夹具提供，不是外站。</p>
</body></html>"""

BOARD = """<!doctype html><html><head><meta charset="utf-8"><title>恢复后的榜单</title></head><body>
<h3 class="main-title">本月热门</h3>
<div class="movie-list">
  <div class="item"><a href="/v/accept916" title="恢复后的榜单条目">
    <div class="cover"><img src="https://jdbstatic.com/accept/916.jpg"></div>
    <div class="video-title"><strong>SHKD-916</strong></div>
    <div class="meta">2026-12-01</div>
  </a></div>
</div></body></html>"""

FILM = """<!doctype html><html><head><meta charset="utf-8"><title>影片资料</title></head>
<body style="margin:0;background:{color};color:#fff;font:20px/1.5 system-ui">
<div id="accept-plot" data-code="{code}">隔离验收简介：{code} 的同步简介。</div>
</body></html>"""

TONE = {'SHKD': '#12233f', 'ABCD': '#123f22', 'WRNG': '#3f2a12'}


def tone(code: str) -> str:
    return TONE.get(code.split('-')[0], '#2a2a2a')

CRAWLER = '''"""Isolated acceptance crawler: the only external hop is the local fixture."""
import re
from types import SimpleNamespace

import requests

from javsp.flaresolverr import fallback


def parse_data(movie):
    base = __import__('os').environ.get('MANUAL_ACCEPTANCE_BASE', 'http://127.0.0.1:8090')
    url = f'{base}/__verify/film/{movie.dvdid}'
    response = requests.get(url, timeout=8, allow_redirects=False)
    network = SimpleNamespace(manual_browser_enabled=True, manual_browser_timeout=120,
                              flaresolverr_enabled=False, flaresolverr_url='',
                              flaresolverr_timeout=30, flaresolverr_proxy='')
    page = fallback(response, url, network, {})
    match = re.search(r'<div id="accept-plot" data-code="([^"]+)">([^<]+)</div>', page.text)
    if not match:
        raise ValueError('fixture page did not return a plot')
    movie.dvdid = match.group(1)
    movie.plot = match.group(2).strip()
    movie.url = page.url
'''

PLAIN_CRAWLER = '''"""Second source that answers without any challenge."""
import re

import requests


def parse_data(movie):
    base = __import__('os').environ.get('MANUAL_ACCEPTANCE_BASE', 'http://127.0.0.1:8090')
    page = requests.get(f'{base}/__verify/plain/{movie.dvdid}', timeout=8)
    match = re.search(r'<div id="accept-plot" data-code="([^"]+)">([^<]+)</div>', page.text)
    if not match:
        raise ValueError('fixture page did not return a plot')
    movie.dvdid = match.group(1)
    movie.plot = match.group(2).strip()
'''

WRONG_CRAWLER = '''"""A source that returns a different film; the copy chain must refuse it."""
import re

import requests


def parse_data(movie):
    base = __import__('os').environ.get('MANUAL_ACCEPTANCE_BASE', 'http://127.0.0.1:8090')
    page = requests.get(f'{base}/__verify/film/{movie.dvdid}?wrong=1', timeout=8)
    match = re.search(r'<div id="accept-plot" data-code="([^"]+)">([^<]+)</div>', page.text)
    if not match:
        raise ValueError('fixture page did not return a plot')
    movie.dvdid = match.group(1)
    movie.plot = match.group(2).strip()
'''


def challenge(cookie: str, value: str, color: str = '#12233f') -> str:
    return CHALLENGE.format(cookie=cookie, value=value, color=color)


def make_app(port: int, data_dir: Path):
    os.environ.update(
        JAVSP_WEB_DATA_DIR=str(data_dir),
        JAVSP_VENDOR_DIR=str(ROOT / 'vendor' / 'JavSP'),
        JAVSP_FNOS_BRIDGE_ENABLED='0', JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE='0',
        JAVSP_FNOS_MEDIA_DIRS=':', JAVSP_FNOS_PATH_MAP='',
        JAVSP_WEB_HEALTH_AUTO_PROBE='0',
        MANUAL_ACCEPTANCE_BASE=f'http://127.0.0.1:{port}',
    )
    from javsp_web import discovery, discovery_api, server, storage, tasks
    from javsp_web.timeutils import now_iso
    from javsp_web.auth import require_admin

    base = f'http://127.0.0.1:{port}'
    storage.save_update_settings({'check_enabled': False, 'auto_update': False})
    storage.upsert_user('accept-admin', 'accept-pass', 'admin')
    storage.upsert_user('accept-operator', 'accept-pass', 'operator')
    custom = storage.CUSTOM_CRAWLERS_DIR
    custom.mkdir(parents=True, exist_ok=True)
    (custom / 'challengefix.py').write_text(CRAWLER, encoding='utf-8')
    (custom / 'plainfix.py').write_text(PLAIN_CRAWLER, encoding='utf-8')
    (custom / 'wrongfix.py').write_text(WRONG_CRAWLER, encoding='utf-8')
    storage.save_preset({
        'id': 'accept', 'name': '隔离验收', 'mode': 'form',
        'form': {
            'network': {'manual_browser_enabled': True, 'manual_browser_timeout': 60},
            'copywriting': {'copy_crawlers': ['challengefix']},
        },
    })

    page_url = f'{base}/__verify/rankings?p={{period}}'
    real_ranking_url = discovery.ranking_page_url

    def local_ranking_url(source, period, page=1):
        if source == 'javdb':
            return page_url.format(period=period)
        return real_ranking_url(source, period, page)

    discovery.ranking_page_url = local_ranking_url
    discovery_api.ranking_page_url = local_ranking_url

    app = server.app
    router = APIRouter()

    def passed(request: Request, value: str) -> bool:
        return request.cookies.get('accept_ok') == value

    hits = {'rankings': [], 'film': []}

    @router.get('/__verify/rankings')
    def fixture_rankings(request: Request, p: str = 'monthly'):
        hits['rankings'].append({'passed': passed(request, 'rankings'), 'p': p,
                                 'cookie': bool(request.cookies.get('accept_ok'))})
        if not passed(request, 'rankings'):
            return HTMLResponse(challenge('accept_ok', 'rankings'), status_code=403,
                                headers={'cf-mitigated': 'challenge'})
        return HTMLResponse(BOARD)

    @router.get('/__verify/film/{code}')
    def fixture_film(code: str, request: Request, wrong: int = 0):
        hits['film'].append({'code': code, 'passed': passed(request, 'film')})
        if not passed(request, 'film'):
            return HTMLResponse(challenge('accept_ok', 'film', tone(code)), status_code=403,
                                headers={'cf-mitigated': 'challenge'})
        returned = 'SHKD-999' if wrong else code
        return HTMLResponse(FILM.format(code=returned, color=tone(code)))

    @router.get('/__verify/plain/{code}')
    def fixture_plain(code: str):
        return HTMLResponse(FILM.format(code=code, color=tone(code)))

    def media_dir(code: str) -> Path:
        folder = data_dir / 'media' / code
        folder.mkdir(parents=True, exist_ok=True)
        nfo = folder / f'{code}.nfo'
        if not nfo.exists():
            nfo.write_text('<?xml version="1.0" encoding="UTF-8"?>\n<movie>\n'
                           f'  <title>保留标题 {code}</title>\n'
                           f'  <uniqueid type="num" default="true">{code}</uniqueid>\n</movie>\n',
                           encoding='utf-8')
        (folder / f'{code}.mp4').write_bytes(b'fixture')
        return folder

    @router.post('/__accept/copy')
    def start_copy(body: dict = Body(...), _: dict = Depends(require_admin)):
        code = str(body.get('code') or '').strip().upper()
        source = str(body.get('source') or 'challengefix')
        if not re.fullmatch(r'[A-Z]{2,6}-\d{2,5}', code):
            raise HTTPException(422, 'fixture code 无效')
        folder = media_dir(code)
        task_id = 'accept-copy-' + uuid.uuid4().hex[:10]
        timeout = min(300, max(30, int(body.get('timeout') or 35)))
        network = {'manual_browser_enabled': True, 'manual_browser_timeout': timeout}
        task = {
            'id': task_id, 'task_type': 'copy', 'name': f'补简介 {code}',
            'file_name': f'{code}.mp4', 'input_directory': str(folder),
            'input_files': [str(folder / f'{code}.mp4')], 'dvdid': code,
            'preset_id': 'accept', 'preset_name': '隔离验收', 'network': network,
            'copy_crawlers': [source], 'status': 'queued',
            'created_at': now_iso(), 'started_at': None, 'finished_at': None,
        }
        storage.upsert_task(task)

        def run():
            try:
                tasks._run_copy_task(dict(task))
            except Exception as exc:  # keep a crashed fixture thread visible
                record = storage.get_task_record(task_id, logs=True) or dict(task)
                record.update(status='failed', error=f'fixture thread crashed: {type(exc).__name__}: {exc}',
                              finished_at=now_iso())
                storage.upsert_task(record)

        threading.Thread(target=run, daemon=True).start()
        return {'task_id': task_id}

    @router.get('/__accept/state')
    def acceptance_state(_: dict = Depends(require_admin)):
        from javsp_web.browser_manager import manager
        from javsp_web.vnc_proxy import hub
        with hub._lock:
            desktop = hub.current.session_id if hub.current is not None else ''
        rows = {"sessions": manager.status(), "desktop": desktop}
        found = {}
        for path in sorted((data_dir / 'media').glob('*/*.nfo')):
            found[path.stem] = path.read_text(encoding='utf-8')
        rows['nfo'] = found
        rows['hits'] = {key: value[-12:] for key, value in hits.items()}
        from javsp_web import discovery_api
        with discovery_api._ranking_verification_lock:
            rows['verification'] = [
                {'source': record['source'], 'period': record['period'], 'state': record['state'],
                 'error': record['error'], 'error_code': record['error_code']}
                for record in discovery_api._ranking_verifications.values()]
        return JSONResponse(rows)

    @router.get('/__accept/stacks')
    def acceptance_stacks(_: dict = Depends(require_admin)):
        import sys
        import traceback
        frames = {}
        for thread_id, frame in sys._current_frames().items():
            frames[str(thread_id)] = ''.join(traceback.format_stack(frame)[-8:])
        return JSONResponse(frames)

    @router.get('/__accept/task/{task_id}')
    def acceptance_task(task_id: str, _: dict = Depends(require_admin)):
        record = storage.get_task_record(task_id, logs=True)
        if not record:
            raise HTTPException(404, 'fixture task 不存在')
        return record

    # The product's SPA catch-all was registered at import time; accept the
    # fixture routes in front of it so /__verify and /__accept are reachable.
    catch_all = next(route for route in app.router.routes
                     if getattr(route, 'path', '') == '/{path:path}')
    app.router.routes.remove(catch_all)
    app.include_router(router)
    app.router.routes.append(catch_all)
    return app


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--port', type=int, default=8090)
    parser.add_argument('--host', default='0.0.0.0')
    parser.add_argument('--data-dir', type=Path)
    args = parser.parse_args()
    if args.data_dir:
        args.data_dir.mkdir(parents=True, exist_ok=True)
        data_dir = args.data_dir
    else:
        data_dir = Path(tempfile.mkdtemp(prefix='javsp-accept-'))
    import uvicorn

    app = make_app(args.port, data_dir)
    print(f'Acceptance fixture: http://127.0.0.1:{args.port}/next', flush=True)
    print(f'Acceptance data: {data_dir.as_posix()}', flush=True)
    uvicorn.run(app, host=args.host, port=args.port, proxy_headers=False, log_level='warning')


if __name__ == '__main__':
    main()