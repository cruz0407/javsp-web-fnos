"""Isolated local fixture for the discovery verification prompt regression.

No network, no browser driver and no credentials: the real FastAPI routes,
ranking cache and verification registry run, while the remote site fetch and
the manual-browser session are replaced by deterministic local stubs. It seeds
one sanitized cached board and serves sanitized fixture pages so both reported
sources (JavDB, MissAV) and the JavLibrary control can be driven per board.
"""
import argparse
import json
import os
from pathlib import Path
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

SOURCES = {
    'javdb': ('weekly', 'javdb', 'JavDB · 有码'),
    'more_hot': ('daily', 'more_hot', 'MissAV · 热门'),
    'javlibrary_top': ('monthly', 'javlibrary_top', 'JavLibrary · 高评价'),
}


def javdb_board(codes):
    items = ''.join(
        f'<div class="item"><a class="box" href="/v/fixture{index}" title="Fixture {code}">'
        f'<div class="cover"><img src="https://c0.jdbstatic.com/covers/{code}.jpg"></div>'
        f'<div class="video-title"><strong>{code}</strong></div></a></div>'
        for index, code in enumerate(codes, 1))
    return f'<html><h3 class="main-title">Rankings</h3><div class="movie-list">{items}</div></html>'


def javlibrary_board(codes):
    cards = ''.join(
        f'<div class="video" id="{code}"><a href="./{code}.html"><div class="id">{code}</div>'
        f'<div class="title">Fixture {code}</div>'
        f'<img src="https://pics.dmm.co.jp/{code}ps.jpg"></a></div>' for code in codes)
    return f'<html><div class="videothumblist"><div class="videos">{cards}</div></div></html>'


def missav_board(codes):
    cards = ''.join(
        f'<div class="thumbnail group"><a href="/cn/{code}" alt="{code}">'
        f'<img data-src="https://surrit.com/{code}.jpg"></a>'
        f'<div class="text-secondary">Fixture {code}</div></div>' for code in codes)
    return f'<html><body><div class="row">{cards}</div></body></html>'


def page_for(source, codes):
    if source == 'javdb':
        return javdb_board(codes)
    if source == 'more_hot':
        return missav_board(codes)
    return javlibrary_board(codes)


def old_codes(source):
    # MissAV has a 12-card page size: seed a complete board of 12 old rows.
    size = 12 if source == 'more_hot' else 3
    prefix = {'javdb': 'CACHE', 'more_hot': 'OLDM', 'javlibrary_top': 'OLDL'}[source]
    return [f'{prefix}-{index:03d}' for index in range(1, size + 1)]


def new_codes(source):
    prefix = {'javdb': 'NEWJ', 'more_hot': 'NEWM', 'javlibrary_top': 'NEWL'}[source]
    size = 12 if source == 'more_hot' else 3
    return [f'{prefix}-{index:03d}' for index in range(1, size + 1)]


state = {
    'source': 'more_hot',
    'mode': 'auto_open',
    'starts': 0,
    'cancels': [],
    'scopes': [],
    'sessions': [],
}


class StubBrowser:
    """Deterministic browser session stub mirroring the v2 status contract."""

    def __init__(self):
        self.reset()

    def reset(self):
        self.scope = ''
        self.starts = []
        self.cancels = []
        self.closed = []
        self.sessions = []
        self.jobs = {}
        self.started_at = 0.0
        self.result_delivered = False

    def register_scope(self, scope, timeout=180):
        self.scope = scope
        state['scopes'].append(scope)
        return {'JAVSP_MANUAL_BROWSER_TOKEN': 'fixture-token'}

    def start(self, token, url, timeout, cookies, proxy):
        self.starts.append(url)
        state['starts'] += 1
        job_id = f'fixture-job-{len(self.jobs) + 1}'
        self.jobs[job_id] = url
        self.started_at = self.started_at or time.monotonic()
        # Automatic opening: the remote window can be watched, but no manual
        # interaction is required while the browser solves the challenge.
        self.sessions = [{
            'id': 'fixture-session', 'scope': self.scope,
            'host': url.split('/')[2] if '//' in url else 'fixture.invalid',
            'status': 'opening', 'phase': 'opening', 'viewable': True,
            'needs_interaction': False, 'expires_at': time.time() + 300,
        }]
        return {'job_id': job_id}

    def status(self):
        return [dict(item) for item in self.sessions]

    def set_phase(self, phase, viewable, needs):
        for item in self.sessions:
            item['status'] = phase
            item['phase'] = phase
            item['viewable'] = viewable
            item['needs_interaction'] = needs

    def result(self, token, job_id):
        url = self.jobs.get(job_id, '')
        mode = state['mode']
        if mode == 'manual_waiting':
            self.set_phase('waiting', True, True)
            return {'state': 'pending'}
        if mode == 'auto_open':
            return {'state': 'pending'}
        if not self.result_delivered and time.monotonic() - self.started_at < 0.8:
            return {'state': 'pending'}
        if mode == 'timeout':
            self.result_delivered = True
            return {'state': 'error', 'error': '人工验证等待超时', 'error_code': 'timeout'}
        if mode in ('auto_restore',):
            # The continuation page fails: a paged board restores the verified
            # first page (partial) and JavDB restores its full board.
            if 'page=2' in url:
                return {'state': 'error', 'error': '后续榜单页面读取失败'}
            board_source = 'javdb' if '/rankings/movies' in url else (
                'more_hot' if 'missav' in url else 'javlibrary_top')
            self.result_delivered = True
            return {'state': 'done', 'result': {
                'status': 200, 'url': url, 'response': page_for(board_source, new_codes(board_source))}}
        return {'state': 'pending'}

    def cancel(self, session_id):
        self.cancels.append(session_id)
        state['cancels'].append(session_id)
        self.sessions = []
        return True

    def close_scope(self, scope):
        self.closed.append(scope)
        self.sessions = [item for item in self.sessions if item['scope'] != scope]


stub = StubBrowser()


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--port', type=int, default=8099)
    parser.add_argument('--host', default='127.0.0.1')
    parser.add_argument('--source', default='more_hot', choices=tuple(SOURCES))
    parser.add_argument('--mode', default='auto_open',
                        choices=('auto_open', 'timeout', 'auto_restore', 'manual_waiting',
                                 'normal', 'offline', 'challenge_nocache'))
    args = parser.parse_args()
    state['source'] = args.source
    state['mode'] = args.mode
    with tempfile.TemporaryDirectory(prefix='javsp-discovery-prompt-') as temp:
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

        def source_of(url):
            if '/rankings/movies' in url:
                return 'javdb'
            if 'missav' in url:
                return 'more_hot'
            if 'f101w' in url or 'javlibrary' in url:
                return 'javlibrary_top'
            return state['source']

        def fetch(url):
            mode = state['mode']
            host = url.split('/')[2] if '//' in url else url.split('/')[0]
            if mode == 'normal':
                board_source = source_of(url)
                return page_for(board_source, new_codes(board_source))
            if mode == 'offline':
                raise discovery.SourceError(f'无法读取 {host}（ConnectionError）', code='offline')
            raise discovery.SourceError(f'{host} 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）',
                                        403, 'challenge')

        cache_path = Path(temp) / 'rankings-cache.json'
        discovery_api.rankings = discovery.RankingCache(cache_path, fetch, ttl=3600)
        if args.mode != 'challenge_nocache':
            for seeded_source in SOURCES:
                period = SOURCES[seeded_source][0]
                discovery_api.rankings.import_items(
                    seeded_source, period,
                    [{'rank': position, 'code': code, 'title': f'Fixture {code}'}
                     for position, code in enumerate(old_codes(seeded_source), 1)],
                    url=discovery.ranking_page_url(seeded_source, period, 1), scope='full')
            # Age the cached boards past the TTL so the next read really tries the
            # source (a challenge on the plain read, not just on refresh).
            stored = json.loads(cache_path.read_text(encoding='utf8'))
            for entry in stored.values():
                if isinstance(entry, dict) and entry.get('timestamp'):
                    entry['timestamp'] = float(entry['timestamp']) - 7200
            cache_path.write_text(json.dumps(stored), encoding='utf8')
        discovery_api.manual_manager = stub
        discovery_api._cookiecloud_cookies = lambda url: ({}, '')
        manual_browser_api.manager = stub

        def control_route(path, endpoint, methods):
            server.app.add_api_route(path, endpoint, methods=methods)
            server.app.router.routes.insert(0, server.app.router.routes.pop())

        def preview_state():
            return {'source': state['source'], 'mode': state['mode'], 'starts': state['starts'],
                    'cancels': state['cancels'], 'scopes': state['scopes'],
                    'sessions': stub.status(), 'urls': stub.starts}

        control_route('/__preview/state', preview_state, ['GET'])

        uvicorn.run(server.app, host=args.host, port=args.port, proxy_headers=False)


if __name__ == '__main__':
    main()
