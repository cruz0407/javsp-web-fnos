"""Isolated preview for the discovery challenge hand-off browser test.

The real container path uses browser_manager. This fixture keeps the API and
React flow real while replacing only the remote desktop with a local stub that
reports waiting/queued sessions and then returns the verified same-site page.
"""
import argparse
import json
import os
from pathlib import Path
import sys
import tempfile
import time

from fastapi import Request

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

CHALLENGE = ('<html><head><title>Just a moment...</title></head>'
             '<body><script>window._cf_chl_opt={}</script></body></html>')
VERIFIED = ('<html><h3 class="main-title">Rankings</h3><div class="movie-list">'
            '<div class="item"><a class="box" href="/v/verified" title="人工验证后恢复">'
            '<div class="cover"><img src="https://c0.jdbstatic.com/covers/verified.jpg"></div>'
            '<div class="video-title"><strong>ABC-001</strong></div></a></div></div></html>')
NORMAL = ('<html><h3 class="main-title">Rankings</h3><div class="movie-list">'
          '<div class="item"><a class="box" href="/v/normal" title="正常日榜">'
          '<div class="cover"><img src="https://c0.jdbstatic.com/covers/normal.jpg"></div>'
          '<div class="video-title"><strong>ABC-001</strong></div></a></div></div></html>')
class StubBrowser:
    def __init__(self):
        self.scope = ''
        self.started = 0
        self.url = ''
        self.starts = 0
        self.cancels = []
        self.sessions = []

    def register_scope(self, scope, timeout=180):
        self.scope = scope
        return {'JAVSP_MANUAL_BROWSER_TOKEN': 'preview-token'}

    def start(self, token, url, timeout, cookies, proxy):
        self.started = time.monotonic()
        self.url = url
        self.starts += 1
        self.sessions = [item for item in self.sessions if item['scope'] != self.scope]
        self.sessions.append({'id': 'preview-session', 'scope': self.scope, 'host': 'javdb.com',
                              'status': 'waiting', 'expires_at': time.time() + 300})
        return {'job_id': 'preview-job'}

    def status(self):
        return [dict(item) for item in self.sessions]

    def result(self, token, job_id):
        if state['result'] == 'pending':
            return {'state': 'pending'}
        if time.monotonic() - self.started < 1.5:
            return {'state': 'pending'}
        return {'state': 'done', 'result': {
            'status': 200, 'url': self.url, 'response': VERIFIED}}

    def cancel(self, session_id):
        self.cancels.append(session_id)
        self.sessions = [item for item in self.sessions if item['id'] != session_id]
        return True

    def close_scope(self, scope):
        self.sessions = [item for item in self.sessions if item['scope'] != scope]


state = {'mode': 'challenge', 'result': 'auto'}
stub = StubBrowser()


def seed_cached(path):
    """An old successful board makes /rankings return stale items plus the challenge."""
    now = time.time()
    entries = {}
    for period in ('daily', 'weekly', 'monthly'):
        entries[f'javdb:{period}'] = {
            'timestamp': now - 120, 'items': [{
                'code': 'CACHE-001', 'rank': 1, 'title': '上次成功榜单', 'source': 'javdb',
                'source_url': '', 'cover': '', 'released_at': '',
            }], 'url': f'https://javdb.com/rankings/movies?p={period}', 'source': 'javdb',
            'period': period, 'is_complete': True, 'error': '', 'error_code': '',
        }
    path.write_text(json.dumps(entries), encoding='utf8')


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--port', type=int, default=8099)
    parser.add_argument('--host', default='127.0.0.1')
    parser.add_argument('--mode', default='challenge',
                        choices=('challenge', 'normal', 'cached'))
    parser.add_argument('--result', default='auto', choices=('auto', 'pending'))
    args = parser.parse_args()
    state['mode'] = args.mode
    state['result'] = args.result
    with tempfile.TemporaryDirectory(prefix='javsp-discovery-verify-') as temp:
        os.environ['JAVSP_WEB_DATA_DIR'] = temp
        os.environ['JAVSP_VENDOR_DIR'] = str(ROOT / 'vendor' / 'JavSP')
        os.environ.update(JAVSP_FNOS_BRIDGE_ENABLED='0', JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE='0',
                          JAVSP_FNOS_MEDIA_DIRS=':', JAVSP_FNOS_PATH_MAP='',
                          JAVSP_FNOS_TRIM_DB=str(Path(temp) / 'trimmedia.db'),
                          JAVSP_FNOS_TRIM_IMG_DIR=str(Path(temp) / 'trim-images'),
                          JAVSP_WEB_HEALTH_AUTO_PROBE='0')
        from javsp_web import discovery, discovery_api, manual_browser_api, server, storage
        import uvicorn

        storage.save_update_settings({'check_enabled': False, 'auto_update': False})
        storage.upsert_user('preview', 'javsp-local-preview', 'operator')
        storage.upsert_user('preview-admin', 'javsp-local-preview', 'admin')

        cache_path = Path(temp) / 'rankings-cache.json'
        if args.mode == 'cached':
            seed_cached(cache_path)

        def fetch(_url):
            if state['mode'] == 'normal':
                return NORMAL
            raise discovery.SourceError(
                'javdb.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）', 403, 'challenge')

        discovery_api.rankings = discovery.RankingCache(cache_path, fetch, ttl=60)
        discovery_api.manual_manager = stub
        discovery_api._cookiecloud_cookies = lambda url: ({}, '')
        manual_browser_api.manager = stub

        def control_route(path, endpoint, methods):
            """The app has a catch-all route; keep preview controls ahead of it."""
            server.app.add_api_route(path, endpoint, methods=methods)
            server.app.router.routes.insert(0, server.app.router.routes.pop())

        def preview_state():
            return {'mode': state['mode'], 'result': state['result'], 'starts': stub.starts,
                    'cancels': stub.cancels, 'sessions': stub.status()}

        async def preview_mode(request: Request):
            body = await request.json()
            state['mode'] = str(body.get('mode', state['mode']))
            state['result'] = str(body.get('result', state['result']))
            return {'mode': state['mode'], 'result': state['result']}

        async def preview_sessions(request: Request):
            body = await request.json()
            stub.sessions = [dict(item) for item in body.get('sessions', []) if isinstance(item, dict)]
            return {'sessions': stub.status()}

        control_route('/__preview/state', preview_state, ['GET'])
        control_route('/__preview/mode', preview_mode, ['POST'])
        control_route('/__preview/sessions', preview_sessions, ['POST'])

        uvicorn.run(server.app, host=args.host, port=args.port, proxy_headers=False)


if __name__ == '__main__':
    main()