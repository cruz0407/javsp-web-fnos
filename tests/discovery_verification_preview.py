"""Isolated preview for the discovery challenge hand-off browser test.

The real container path uses browser_manager. This fixture keeps the API and
React flow real while replacing only the remote desktop with a local stub that
reports one waiting session and then returns the verified same-site page.
"""
import argparse
import os
from pathlib import Path
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

CHALLENGE = ('<html><head><title>Just a moment...</title></head>'
             '<body><script>window._cf_chl_opt={}</script></body></html>')
VERIFIED = ('<html><h3 class="main-title">Rankings</h3><div class="movie-list">'
            '<div class="item"><a class="box" href="/v/verified" title="人工验证后恢复">'
            '<div class="cover"><img src="https://c0.jdbstatic.com/covers/verified.jpg"></div>'
            '<div class="video-title"><strong>ABC-001</strong></div></a></div></div></html>')


class StubBrowser:
    def __init__(self):
        self.scope = ''
        self.started = 0
        self.url = ''

    def register_scope(self, scope, timeout=180):
        self.scope = scope
        return {'JAVSP_MANUAL_BROWSER_TOKEN': 'preview-token'}

    def start(self, token, url, timeout, cookies, proxy):
        self.started = time.monotonic()
        self.url = url
        return {'job_id': 'preview-job'}

    def status(self):
        return [{'id': 'preview-session', 'scope': self.scope, 'host': 'javdb.com',
                 'status': 'waiting', 'expires_at': time.time() + 300}]

    def result(self, token, job_id):
        if time.monotonic() - self.started < 1.5:
            return {'state': 'pending'}
        return {'state': 'done', 'result': {
            'status': 200, 'url': self.url, 'response': VERIFIED}}

    def cancel(self, session_id):
        return True

    def close_scope(self, scope):
        return None


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--port', type=int, default=8099)
    parser.add_argument('--host', default='127.0.0.1')
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix='javsp-discovery-verify-') as temp:
        os.environ['JAVSP_WEB_DATA_DIR'] = temp
        os.environ['JAVSP_VENDOR_DIR'] = str(ROOT / 'vendor' / 'JavSP')
        os.environ.update(JAVSP_FNOS_BRIDGE_ENABLED='0', JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE='0',
                          JAVSP_FNOS_MEDIA_DIRS=':', JAVSP_FNOS_PATH_MAP='',
                          JAVSP_FNOS_TRIM_DB=str(Path(temp) / 'trimmedia.db'),
                          JAVSP_FNOS_TRIM_IMG_DIR=str(Path(temp) / 'trim-images'),
                          JAVSP_WEB_HEALTH_AUTO_PROBE='0')
        from javsp_web import discovery, discovery_api, server, storage
        import uvicorn

        storage.save_update_settings({'check_enabled': False, 'auto_update': False})
        storage.upsert_user('preview', 'javsp-local-preview', 'operator')
        storage.upsert_user('preview-admin', 'javsp-local-preview', 'admin')

        def challenge(_url):
            raise discovery.SourceError(
                'javdb.com 返回 HTTP 403（Cloudflare 人机验证，未自动绕过）', 403, 'challenge')

        discovery_api.rankings = discovery.RankingCache(Path(temp) / 'rankings-cache.json',
                                                        challenge, ttl=3600)
        discovery_api.manual_manager = StubBrowser()
        discovery_api._cookiecloud_cookies = lambda url: ({}, '')
        uvicorn.run(server.app, host=args.host, port=args.port, proxy_headers=False)


if __name__ == '__main__':
    main()