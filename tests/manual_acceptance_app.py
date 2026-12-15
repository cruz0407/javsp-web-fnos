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
* ``GET  /__cookie/rankings?mode=1&page=N``  same-site HttpOnly cookie board fixture
* ``POST /__cookie/accept``              the only route that issues the HttpOnly cookie
* ``POST /__cookie/scenario``            configure/observe the isolated cookie fixture
"""
from __future__ import annotations

import argparse
import json
import os
import re
import secrets
import sys
import tempfile
import threading
import time
import uuid
from pathlib import Path
from fastapi import APIRouter, Body, Depends, HTTPException, Request
from fastapi.responses import HTMLResponse, JSONResponse, RedirectResponse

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

COOKIE_CHALLENGE = """<!doctype html><html><head><meta charset="utf-8">
<title>Just a moment...</title></head>
<body style="margin:0;background:#12233f;color:#fff;font:20px/1.5 system-ui">
<!-- isolated Cloudflare-shaped challenge; the server sets HttpOnly only after the click -->
<form method="post" action="/__cookie/accept" style="margin:0">
<button id="cookie-accept" type="submit" style="position:fixed;inset:18%;width:64%;height:64%;font-size:28px;border-radius:18px;background:#ffffff18;color:#fff;border:4px solid #ffffffcc">继续访问</button>
</form>
<p style="position:fixed;bottom:8%;width:100%;text-align:center">该页面由隔离验收夹具提供，不是外站；点击后由服务端下发同站 HttpOnly Cookie。</p>
</body></html>"""

COOKIE_STALL = """<!doctype html><html><head><meta charset="utf-8">
<title>Just a moment...</title>
<script>window._cf_chl_opt = {cvId: "3"};</script></head>
<body style="margin:0;background:#12233f;color:#fff;font:20px/1.5 system-ui">
<!-- isolated Cloudflare-shaped fixture, never a real bypass; no actionable controls -->
<div style="position:fixed;inset:0;display:flex;align-items:center;justify-content:center;flex-direction:column">
<div style="width:64px;height:64px;border:8px solid #ffffff33;border-top-color:#ffffff;border-radius:50%"></div>
<h2>Performing security verification</h2>
<p>This website uses a security service to protect against malicious bots.</p>
<input type="hidden" name="cf-turnstile-response">
</div>
</body></html>"""

COOKIE_BOARD = """<!doctype html><html><head><meta charset="utf-8"><title>JavLibrary 榜单</title></head>
<body><h1>本轮 {marker} · 第 {page} 页</h1>
<div class="videothumblist"><div class="videos">{cards}</div></div>
</body></html>"""

COOKIE_ITEM = """<div class="video"><a href="/__cookie/detail/{code}">
<div class="id">{code}</div><div class="title">本轮 {marker} · 第 {rank} 名</div>
<img src="https://pics.dmm.co.jp/accept/{code}.jpg"></a></div>"""

COOKIE_EMPTY = """<!doctype html><html><head><meta charset="utf-8"><title>本轮 {marker} 空榜</title></head>
<body><h1>本轮 {marker} 空榜</h1><div class="videothumblist"><div class="videos"></div></div></body></html>"""

def cookie_board(marker: str, page: int) -> str:
    start = (page - 1) * 25 + 1
    cards = ''.join(COOKIE_ITEM.format(code=f'R{marker}-{rank:03d}', marker=marker, rank=rank)
                    for rank in range(start, start + 25))
    return COOKIE_BOARD.format(marker=marker, page=page, cards=cards)

TONE = {'SHKD': '#12233f', 'ABCD': '#123f22', 'WRNG': '#3f2a12'}


def tone(code: str) -> str:
    return TONE.get(code.split('-')[0], '#2a2a2a')

CRAWLER = '''"""Isolated acceptance crawler: the only external hop is the local fixture."""
import re

import requests

from javsp.config import Cfg
from javsp.flaresolverr import fallback


def parse_data(movie):
    base = __import__('os').environ.get('MANUAL_ACCEPTANCE_BASE', 'http://127.0.0.1:8090')
    url = f'{base}/__verify/film/{movie.dvdid}'
    response = requests.get(url, timeout=8, allow_redirects=False)
    # The task-side Cfg scope carries the preset's manual timeout.
    page = fallback(response, url, Cfg().network, {})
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

from javsp.config import Cfg
from javsp.flaresolverr import fallback


def parse_data(movie):
    base = __import__('os').environ.get('MANUAL_ACCEPTANCE_BASE', 'http://127.0.0.1:8090')
    url = f'{base}/__verify/film/{movie.dvdid}?wrong=1'
    response = requests.get(url, timeout=8, allow_redirects=False)
    page = fallback(response, url, Cfg().network, {})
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
    storage.upsert_user('accept-admin2', 'accept-pass', 'admin')
    storage.upsert_user('accept-operator', 'accept-pass', 'operator')
    custom = storage.CUSTOM_CRAWLERS_DIR
    custom.mkdir(parents=True, exist_ok=True)
    (custom / 'challengefix.py').write_text(CRAWLER, encoding='utf-8')
    (custom / 'plainfix.py').write_text(PLAIN_CRAWLER, encoding='utf-8')
    (custom / 'wrongfix.py').write_text(WRONG_CRAWLER, encoding='utf-8')
    storage.save_preset({
        'id': 'accept', 'name': '隔离验收', 'mode': 'form',
        'form': {
            'network': {'manual_browser_enabled': True, 'manual_browser_timeout': 40},
            'copywriting': {'copy_crawlers': ['challengefix']},
        },
    })

    page_url = f'{base}/__verify/rankings?p={{period}}'
    cookie_url = f'{base}/__cookie/rankings?mode=1&page={{page}}'
    real_ranking_url = discovery.ranking_page_url
    cookie_marker = secrets.token_hex(2).upper()

    def local_ranking_url(source, period, page=1):
        if source == 'javdb':
            return page_url.format(period=period)
        if source == 'javlibrary_top' and period == 'monthly':
            return cookie_url.format(page=page)
        return real_ranking_url(source, period, page)

    discovery.ranking_page_url = local_ranking_url
    discovery_api.ranking_page_url = local_ranking_url

    # Pre-seed a distinguishable old complete board (older than TTL so the first
    # discovery read really hits the fixture station and enters the challenge
    # path). This is fixture data setup, not the verification/import chain.
    old_items = [{'rank': index, 'code': f'OLD-{index:03d}', 'title': f'旧榜条目 {index:03d}',
                  'source_url': '', 'cover': ''} for index in range(1, 26)]
    discovery_api.rankings.import_items('javlibrary_top', 'monthly', old_items,
                                        url=local_ranking_url('javlibrary_top', 'monthly', 1),
                                        scope='full')
    stale = time.time() - (discovery_api.rankings.ttl + 120)
    _entries = discovery_api.storage._read_json(discovery_api.rankings.path, {})
    _entries['javlibrary_top:monthly']['timestamp'] = stale
    _entries['javlibrary_top:monthly']['imported_at'] = stale
    discovery_api.storage._write_json(discovery_api.rankings.path, _entries)
    old_complete_entry = json.loads(json.dumps(_entries['javlibrary_top:monthly']))

    app = server.app
    router = APIRouter()

    def passed(request: Request, value: str) -> bool:
        return request.cookies.get('accept_ok') == value

    hits = {'rankings': [], 'film': []}
    cookie_site = {
        'cookie': 'jv_round_session', 'marker': cookie_marker, 'scenario': 'normal',
        'clicks': 0, 'sessions_issued': 0, 'sessions': {}, 'events': [],
    }

    def cookie_valid(request: Request) -> tuple[str, bool]:
        value = request.cookies.get(cookie_site['cookie']) or ''
        if not value:
            return 'missing', False
        record = cookie_site['sessions'].get(value)
        if not record:
            return 'invalid', False
        if record['expires'] <= time.time() or record.get('expired'):
            return 'expired', False
        return 'valid', True

    def cookie_event(page: int, state: str, status: int, note: str = ''):
        cookie_site['events'].append({'page': page, 'cookie_state': state, 'status': status,
                                      'note': note, 'at_ms': int(time.time() * 1000)})
        del cookie_site['events'][:-40]

    @router.get('/__cookie/rankings')
    def fixture_cookie_rankings(request: Request, mode: int = 1, page: int = 1):
        state, ok = cookie_valid(request)
        scenario = cookie_site['scenario']
        if mode != 1 or page < 1 or page > 9:
            cookie_event(page, state, 404, 'bad_page')
            raise HTTPException(404, 'fixture page invalid')
        if scenario == 'stall_no_control':
            cookie_event(page, state, 403, 'stall_no_control')
            return HTMLResponse(COOKIE_STALL, status_code=403,
                                headers={'cf-mitigated': 'challenge'})
        if scenario in ('still_challenge', 'reject_cookie') or not ok:
            status = 403
            cookie_event(page, state, status, scenario if ok and scenario != 'normal' else '')
            return HTMLResponse(COOKIE_CHALLENGE, status_code=status,
                                headers={'cf-mitigated': 'challenge'})
        if scenario == 'empty':
            cookie_event(page, state, 200, 'empty')
            return HTMLResponse(COOKIE_EMPTY.format(marker=cookie_site['marker']))
        if scenario == 'delay' and page == 1:
            time.sleep(1.2)
        if scenario == 'expire_after_first' and page == 2:
            cookie_event(page, 'expired', 403, 'expired_after_first')
            return HTMLResponse(COOKIE_CHALLENGE, status_code=403,
                                headers={'cf-mitigated': 'challenge'})
        if page > 2:
            # Two full pages, then an empty page terminates JavLibrary paging.
            cookie_event(page, state, 200, 'end')
            return HTMLResponse(COOKIE_EMPTY.format(marker=cookie_site['marker']))
        response = HTMLResponse(cookie_board(cookie_site['marker'], page))
        if scenario == 'expire_after_first' and page == 1:
            for record in cookie_site['sessions'].values():
                record['expired'] = True
        cookie_event(page, state, 200, 'board')
        return response

    @router.post('/__cookie/accept')
    def fixture_cookie_accept():
        cookie_site['clicks'] += 1
        token = secrets.token_urlsafe(24)
        scenario = cookie_site['scenario']
        cookie_site['sessions_issued'] += 1
        if scenario != 'reject_cookie':
            cookie_site['sessions'][token] = {
                'expires': time.time() + 300, 'expired': scenario == 'expired_cookie',
            }
        target = ('http://127.0.0.1:1/__cookie/rankings?mode=1&page=1' if scenario == 'connection_drop'
                  else cookie_url.format(page=1))
        response = RedirectResponse(target, status_code=303)
        response.set_cookie(cookie_site['cookie'], token, max_age=300, path='/',
                            httponly=True, samesite='lax')
        return response

    @router.post('/__cookie/scenario')
    def fixture_cookie_scenario(body: dict = Body(...), _: dict = Depends(require_admin)):
        scenario = str(body.get('scenario') or 'normal')
        if scenario not in ('normal', 'reject_cookie', 'expired_cookie', 'still_challenge',
                            'empty', 'expire_after_first', 'connection_drop', 'delay',
                            'stall_no_control'):
            raise HTTPException(422, 'fixture scenario invalid')
        cookie_site['scenario'] = scenario
        if body.get('reset'):
            if not body.get('keep_sessions'):
                cookie_site['sessions'].clear()
            cookie_site['events'].clear()
            cookie_site['clicks'] = 0
            cookie_site['sessions_issued'] = 0
            cookie_site['marker'] = secrets.token_hex(2).upper()
            _entries = discovery_api.storage._read_json(discovery_api.rankings.path, {})
            if 'javlibrary_top:monthly:first_page' in _entries:
                _entries.pop('javlibrary_top:monthly:first_page')
            _entries['javlibrary_top:monthly'] = json.loads(json.dumps(old_complete_entry))
            discovery_api.storage._write_json(discovery_api.rankings.path, _entries)
        return {'ok': True, 'scenario': scenario, 'marker': cookie_site['marker']}

    @router.get('/__cookie/state')
    def fixture_cookie_state(_: dict = Depends(require_admin)):
        entries = discovery_api.storage._read_json(discovery_api.rankings.path, {})
        complete = entries.get('javlibrary_top:monthly', {})
        snapshot = entries.get('javlibrary_top:monthly:first_page', {})
        return {
            'marker': cookie_site['marker'], 'scenario': cookie_site['scenario'],
            'clicks': cookie_site['clicks'], 'sessions_issued': cookie_site['sessions_issued'],
            'events': list(cookie_site['events']),
            'complete_first': (complete.get('items') or [{}])[0].get('code', ''),
            'complete_count': len(complete.get('items') or []),
            'snapshot_first': (snapshot.get('items') or [{}])[0].get('code', ''),
            'snapshot_count': len(snapshot.get('items') or []),
            'snapshot_page': snapshot.get('imported_page'),
            'snapshot_scope': snapshot.get('import_scope') or '',
            'snapshot_origin': snapshot.get('import_origin') or '',
        }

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
        rows['cookie_site'] = {
            'marker': cookie_site['marker'], 'scenario': cookie_site['scenario'],
            'clicks': cookie_site['clicks'], 'sessions_issued': cookie_site['sessions_issued'],
            'events': list(cookie_site['events'][-12:]),
        }
        from javsp_web import discovery_api
        with discovery_api._ranking_verification_lock:
            rows['verification'] = [
                {'source': record['source'], 'period': record['period'], 'state': record['state'],
                 'error': record['error'], 'error_code': record['error_code']}
                for record in discovery_api._ranking_verifications.values()]
        return JSONResponse(rows)

    @router.post('/__accept/desktop/drop')
    def drop_desktop(_: dict = Depends(require_admin)):
        from javsp_web.vnc_proxy import hub
        hub.revoke()
        return {'ok': True}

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