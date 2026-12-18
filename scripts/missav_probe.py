"""MissAV egress/client fingerprint probe (189 P17, Bug C follow-up).

Runs the same MissAV weekly-hot fetch chain the product uses, once with the
exact Python `requests` shape of javsp_web.fetch_more_html and once with the
Go client's header shape, so an operator running it inside the NAS container
can tell whether the 403 challenge comes from the egress, from a header
(Accept-Encoding) difference, or from the TLS/HTTP stack (Go vs OpenSSL).

Pure stdlib + requests. No cookies, no repo imports, no cache writes.

Usage: python3 /app/scripts/missav_probe.py
"""
from __future__ import annotations

import gzip
import http.client
import json
import ssl
import sys
import time

import requests
from urllib.parse import urljoin

URL = 'https://missav.live/en/weekly-hot'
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


def main() -> int:
    py_headers = {'Accept': 'text/html', 'Accept-Language': 'en,ja;q=0.8', 'User-Agent': UA}
    go_headers = dict(py_headers)
    go_headers['Accept-Encoding'] = 'gzip'
    report = {
        'time': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
        'openssl': ssl.OPENSSL_VERSION,
        'requests': getattr(requests, '__version__', ''),
        'variants': {},
    }
    probes = (
        ('requests-python-shape', lambda: follow_requests(URL, py_headers)),
        ('requests-go-encoding', lambda: follow_requests(URL, go_headers)),
        ('httpclient-go-headers-h1', lambda: follow_http_client(URL)),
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
