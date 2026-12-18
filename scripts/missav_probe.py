"""MissAV egress/client fingerprint probe (189 P17/P19).

Runs the same MissAV weekly-hot fetch chain the product uses: the exact Python
`requests` shape of javsp_web.fetch_more_html, the Go client's header shape and
— since 189 P19 — the production Go fast-path transport itself (uTLS
ClientHello fingerprint, HTTP/1.1 ALPN, requests headers) through the
`javsp-go-cfprobe` helper built from go/internal/discovery/cfprobe. That lets an
operator inside the NAS container tell whether a 403 challenge comes from the
egress, from a header (Accept-Encoding) difference, or from the TLS stack
(Python OpenSSL/requests vs Go crypto/tls vs the uTLS fingerprint).

Pure stdlib + requests (plus the optional Go helper binary). No cookies, no
repo imports, no cache writes.

Usage:
    python3 /app/scripts/missav_probe.py [--url URL] [--go-probe PATH]

The go-utls variant is skipped (with a note) when the helper binary is absent;
JAVSP_GO_CFPROBE overrides the path.
"""
from __future__ import annotations

import argparse
import gzip
import http.client
import json
import os
import shutil
import ssl
import subprocess
import sys
import time
from urllib.parse import urljoin

import requests

# Production ranking_page_url uses the cn locale (189 P17: the site redirects
# to /dm<id>/cn/... and the cn path is challenged less often).
URL = 'https://missav.live/cn/weekly-hot'
GO_PROBE_ENV = 'JAVSP_GO_CFPROBE'
GO_PROBE_NAMES = ('javsp-go-cfprobe', 'go-cfprobe')
GO_PROBE_DEFAULT_PATHS = ('/app/javsp-go-cfprobe', '/usr/local/bin/javsp-go-cfprobe')
UA = ('Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 '
      '(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36')


def title_of(body: bytes) -> str:
    text = body.decode('utf-8', errors='replace')
    lower = text.lower()
    index = lower.find('<title')
    if index < 0:
        return ''
    end = text.find('</title>', index)
    return text[index:end + 8][:160] if end >= 0 else text[index:index + 120]


def hop_report(url: str, status: int, headers, body: bytes) -> dict:
    return {
        'url': url,
        'status': status,
        'cf_ray': headers.get('cf-ray', ''),
        'cf_mitigated': headers.get('cf-mitigated', ''),
        'server': headers.get('server', ''),
        'content_type': headers.get('content-type', ''),
        'encoding': headers.get('content-encoding', ''),
        'bytes': len(body),
        'title': title_of(body),
    }


def follow_requests(url: str, headers: dict, timeout=(4, 8)) -> list[dict]:
    hops = []
    for _ in range(4):
        with requests.get(url, timeout=timeout, allow_redirects=False, stream=True,
                          headers=headers) as response:
            body = b''.join(response.iter_content(65536))
            hops.append(hop_report(url, response.status_code, response.headers, body))
            if response.status_code in (301, 302, 303, 307, 308):
                location = response.headers.get('Location')
                if not location:
                    break
                url = urljoin(url, location)
                continue
            break
    return hops


def follow_http_client(url: str) -> list[dict]:
    """Raw HTTP/1.1 request with the Go client's exact header set."""
    hops = []
    host = 'missav.live'
    for _ in range(4):
        path = url.split(host, 1)[1] or '/'
        connection = http.client.HTTPSConnection(host, timeout=10,
                                                 context=ssl.create_default_context())
        try:
            connection.request('GET', path, headers={
                'Accept': 'text/html',
                'Accept-Language': 'en,ja;q=0.8',
                'User-Agent': UA,
                'Accept-Encoding': 'gzip',
            })
            response = connection.getresponse()
            raw = response.read()
            encoding = response.getheader('Content-Encoding', '')
            body = gzip.decompress(raw) if encoding == 'gzip' else raw
            hops.append(hop_report(url, response.status, response.headers, body))
            if response.status in (301, 302, 303, 307, 308):
                location = response.getheader('Location')
                if not location:
                    break
                if location.startswith('http'):
                    url = location
                else:
                    url = f'https://{host}/{location.lstrip("/")}'
                continue
            break
        finally:
            connection.close()
    return hops


def find_go_probe(explicit: str = '') -> str:
    """Locate the javsp-go-cfprobe helper built from go/internal/discovery/cfprobe."""
    candidates = []
    if explicit:
        candidates.append(explicit)
    env_value = os.environ.get(GO_PROBE_ENV, '').strip()
    if env_value:
        candidates.append(env_value)
    for name in GO_PROBE_NAMES:
        found = shutil.which(name)
        if found:
            candidates.append(found)
    candidates.extend(GO_PROBE_DEFAULT_PATHS)
    for candidate in candidates:
        if candidate and os.path.isfile(candidate) and os.access(candidate, os.X_OK):
            return candidate
    return ''


def run_go_utls(url: str, helper: str) -> list[dict]:
    """Run the production Go transport (uTLS fingerprint) through cfprobe.

    The helper builds the same discovery.Client the product uses, so a 200 here
    means the Go fast path answers like Python requests from this egress.
    """
    if not helper:
        return [{'skipped': f'{GO_PROBE_NAMES[0]} helper not found (set {GO_PROBE_ENV})'}]
    try:
        completed = subprocess.run(
            [helper, '-url', url],
            capture_output=True, timeout=60, check=False,
        )
    except (OSError, subprocess.SubprocessError) as exc:
        return [{'error': f'cfprobe failed to run: {exc}'}]
    stdout = completed.stdout.decode('utf-8', errors='replace').strip()
    stderr = completed.stderr.decode('utf-8', errors='replace').strip()
    if not stdout:
        return [{'error': f'cfprobe exited {completed.returncode}: {stderr[:400]}'}]
    try:
        payload = json.loads(stdout)
    except ValueError as exc:
        return [{'error': f'cfprobe output is not JSON: {exc}', 'stdout': stdout[:400]}]
    hops = payload.get('hops') or []
    if not hops:
        hops = [{'ok': payload.get('ok'), 'error': payload.get('error', ''),
                 'error_code': payload.get('error_code', '')}]
    if payload.get('error'):
        hops[0] = dict(hops[0], ok=False, error=payload.get('error', ''),
                       error_code=payload.get('error_code', ''))
    return hops


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description='MissAV egress/client fingerprint probe')
    parser.add_argument('--url', default=URL, help='MissAV ranking URL to probe')
    parser.add_argument('--go-probe', default='', help='path to the javsp-go-cfprobe helper')
    args = parser.parse_args(argv)
    url = args.url
    helper = find_go_probe(args.go_probe)

    py_headers = {'Accept': 'text/html', 'Accept-Language': 'en,ja;q=0.8', 'User-Agent': UA}
    go_headers = dict(py_headers)
    go_headers['Accept-Encoding'] = 'gzip'
    report = {
        'time': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
        'url': url,
        'openssl': ssl.OPENSSL_VERSION,
        'requests': getattr(requests, '__version__', ''),
        'go_probe': helper,
        'variants': {},
    }
    probes = (
        ('requests-python-shape', lambda: follow_requests(url, py_headers)),
        ('requests-go-encoding', lambda: follow_requests(url, go_headers)),
        ('httpclient-go-headers-h1', lambda: follow_http_client(url)),
        ('go-utls', lambda: run_go_utls(url, helper)),
    )
    for name, probe in probes:
        try:
            report['variants'][name] = probe()
        except Exception as exc:  # noqa: BLE001 - a probe must keep going
            report['variants'][name] = [{'error': f'{type(exc).__name__}: {exc}'}]
        time.sleep(0.5)
    print(json.dumps(report, ensure_ascii=False, indent=2))
    return 0


if __name__ == '__main__':
    sys.exit(main())
