"""Local smoke helper. Pass login and optional baseline in memory via stdin."""
import hashlib
import http.cookiejar
import json
import sys
import urllib.request


def fingerprint(value):
    return hashlib.sha256(json.dumps(value, sort_keys=True).encode()).hexdigest()


def probe(api, login, baseline):
    if api('/api/auth/login', login).get('role') != 'admin':
        raise ValueError('admin login required')
    # Never call verify on an old version: a failed test may change its settings.
    result = api('/api/ffmpeg/verify', {}) if baseline is not None else None
    summary = {'presets': fingerprint(sorted(p['id'] for p in api('/api/presets')))}
    for key, view in [('library', 'overview'), ('tasks', 'all')]:
        page = api('/api/tasks?view=' + view + '&limit=50')
        rows = sorted((item['id'], item.get('status')) for item in page['items'])
        summary[key] = fingerprint([page.get('total'), rows])
    if baseline is None:
        return summary
    if not result or any(baseline[k] != v for k, v in summary.items()):
        raise ValueError('summary mismatch')
    return {'login': True, 'library': True, 'presets': True, 'tasks': True,
            'cold_policy': result['mode'] == baseline['mode'], 'hardware': result['ok'] is True,
            'backend': result['backend'], 'device': result['device']}


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def main():
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect(),
                                         urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
    def call(route, body=None):
        raw = None if body is None else json.dumps(body).encode()
        req = urllib.request.Request('http://127.0.0.1:8090' + route, raw, {'Content-Type': 'application/json'})
        with opener.open(req, timeout=90) as response:
            return json.load(response)
    request = json.load(sys.stdin)
    print(json.dumps(probe(call, request['login'], request.get('baseline'))))


if __name__ == '__main__':
    try:
        main()
    except Exception:
        sys.exit('local verification failed')
