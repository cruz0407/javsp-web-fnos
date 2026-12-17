#!/usr/bin/env python3
"""Record deterministic JAVSP_PROGRESS crawler streams from the current Python runner.

Drives the real `parallel_crawler` dispatcher in vendor/JavSP/javsp/__main__.py
with in-process fake parsers (no network) and stores exact stdout event lines
as NDJSON goldens consumed by go/internal/crawler/events_golden_test.go.
"""
from __future__ import annotations

import ast
import copy
import io
import json
import logging
import os
import sys
import threading
import time
from contextlib import redirect_stdout
from datetime import timedelta
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[4]
sys.path.insert(0, str(ROOT / 'vendor' / 'JavSP'))
OUT = Path(__file__).resolve().parent / 'events'

import requests  # noqa: E402
from javsp import progress  # noqa: E402
from javsp.web import exceptions  # noqa: E402


class FakeMovieInfo:
    def __init__(self, movie):
        if isinstance(movie, str):
            self.dvdid, self.cid = movie, None
        else:
            self.dvdid = movie.dvdid
            self.cid = getattr(movie, 'cid', None)
        self.title = None
        self.url = None
        self.genre = []
        self.preview_pics = None


def extract_parallel_crawler():
    tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
    function = next(node for node in tree.body if isinstance(node, ast.FunctionDef) and node.name == 'parallel_crawler')
    namespace = {'__name__': 'record_parallel'}
    # Execute imports/constants outside function too? Function has local imports.
    exec(compile(ast.Module(body=[function], type_ignores=[]), 'parallel_crawler', 'exec'), namespace)
    return namespace['parallel_crawler']


PARALLEL = extract_parallel_crawler()


def run_case(name, parsers, *, retry=1, budget=5.0, selection=None, skip_sources=None,
             skip_reasons=None, timeout=None, source='normal', dvdid='TEST-001', cid=None):
    """Run one scenario and write exact emitted JAVSP_PROGRESS lines."""
    events_output = io.StringIO()
    parsed = {}
    selection = selection or {'normal': list(parsers)}
    network = SimpleNamespace(retry=retry, timeout=timedelta(seconds=(timeout if timeout is not None else budget / max(retry, 1))),
                              flaresolverr_enabled=False, manual_browser_enabled=False, manual_browser_timeout=180)
    config = SimpleNamespace(crawler=SimpleNamespace(selection=selection), network=network)
    modules = {f'javsp.web.{key}': SimpleNamespace(parse_data=parser) for key, parser in parsers.items()}
    parsed.update(modules)
    movie = SimpleNamespace(dvdid=dvdid, cid=cid, data_src=source)
    env = {
        'JAVSP_PROGRESS': '1',
        'JAVSP_WEB_SKIP_SOURCES': json.dumps(skip_sources or []),
        'JAVSP_WEB_SKIP_REASONS': json.dumps(skip_reasons or {}, ensure_ascii=False),
        'JAVSP_WEB_SKIP_FILE': '',
    }
    namespace = dict(
        Movie=object, MovieInfo=FakeMovieInfo, List=list, threading=threading,
        time=time, sys=sys, requests=requests, tqdm=type('UnusedTqdm', (), {}),
        logging=logging, logger=logging.getLogger('record-events'),
        Cfg=lambda cfg=config: cfg,
        progress_event=progress.emit, progress_enabled=progress.enabled,
        fallback_media_type_id=lambda: 'normal',
        is_cid_media_type=lambda value: value == 'cid',
    )
    namespace.update({item: getattr(exceptions, item) for item in exceptions.__all__})
    namespace['parallel_crawler'] = PARALLEL
    function = PARALLEL
    function.__globals__.update(namespace)
    with patch.dict(os.environ, env), patch.dict(sys.modules, modules), redirect_stdout(events_output):
        result = function(movie)
    lines = [line for line in events_output.getvalue().splitlines() if line.startswith(progress.EVENT_PREFIX)]
    OUT.mkdir(parents=True, exist_ok=True)
    (OUT / f'{name}.ndjson').write_bytes(('\n'.join(lines) + ('\n' if lines else '')).encode('utf-8'))
    meta = {
        'name': name,
        'dvdid': dvdid,
        'source': source,
        'retry': retry,
        'skip_sources': skip_sources or [],
        'skip_reasons': skip_reasons or {},
        'result_keys': sorted(result),
        'events': len(lines),
    }
    print(name, len(lines), 'result', sorted(result))
    return result, lines


def raise_exc(exc_factory):
    def parse(info):
        raise exc_factory()
    return parse


def main():
    cases = {}

    def success(info):
        info.dvdid = 'TEST-001'
        info.title = '示例标题'
        info.url = 'https://example.test/TEST-001'
    cases['success'] = run_case('success', {'demo': success}, retry=3)

    cases['not_found'] = run_case('not_found', {
        'demo': raise_exc(lambda: exceptions.MovieNotFoundError('javsp.web.demo', 'TEST-001'))}, retry=3)

    cases['duplicate'] = run_case('duplicate', {
        'demo': raise_exc(lambda: exceptions.MovieDuplicateError('javsp.web.demo', 'TEST-001', 2))}, retry=3)

    cases['manual_deferred'] = run_case('manual_deferred', {
        'demo': raise_exc(lambda: exceptions.ManualVerificationDeferred('其他来源已成功，未创建 JavLibrary 人工验证'))}, retry=2)

    cases['blocked'] = run_case('blocked', {
        'demo': raise_exc(lambda: exceptions.SiteBlocked('站点拒绝访问'))}, retry=2)

    cases['challenge'] = run_case('challenge', {
        'demo': raise_exc(lambda: exceptions.BrowserChallengeError('页面返回 CF 挑战'))}, retry=2)

    cases['credential'] = run_case('credential', {
        'demo': raise_exc(lambda: exceptions.CredentialError('缺少登录凭据'))}, retry=2)

    cases['permission'] = run_case('permission', {
        'demo': raise_exc(lambda: exceptions.SitePermissionError('仅 VIP 可见'))}, retry=2)

    cases['website'] = run_case('website', {
        'demo': raise_exc(lambda: exceptions.WebsiteError('bad markup'))}, retry=2)

    cases['invalid_response'] = run_case('invalid_response', {
        'demo': raise_exc(lambda: ValueError('missing key'))}, retry=2)

    attempts = {'count': 0}

    def retry_success(info):
        attempts['count'] += 1
        if attempts['count'] == 1:
            raise requests.exceptions.ConnectionError('temporary network failure')
        info.title = '重试成功'
    cases['retry_then_success'] = run_case('retry_then_success', {'demo': retry_success}, retry=2)

    cases['network_exhausted'] = run_case('network_exhausted', {
        'demo': raise_exc(lambda: requests.exceptions.ConnectionError('temporary network failure'))}, retry=2)

    def http_403():
        response = requests.Response()
        response.status_code = 403
        response.url = 'https://example.test/TEST-001'
        response._content = b'forbidden'
        return requests.exceptions.HTTPError(f'403 Client Error: Forbidden for url: {response.url}', response=response)
    cases['http_403'] = run_case('http_403', {'demo': raise_exc(http_403)}, retry=3)

    def http_404():
        response = requests.Response()
        response.status_code = 404
        response.url = 'https://example.test/TEST-001'
        response._content = b'not found'
        return requests.exceptions.HTTPError(f'404 Client Error: Not Found for url: {response.url}', response=response)
    cases['http_404'] = run_case('http_404', {'demo': raise_exc(http_404)}, retry=3)

    gate = threading.Event()
    worker_box = []

    def blocked_parser(info):
        worker_box.append(threading.current_thread())
        gate.wait(1.0)
        info.title = 'late result'
        progress.emit('parser_detail', status='late')
    try:
        cases['timeout'] = run_case('timeout', {'demo': blocked_parser}, retry=1, timeout=0.08)
    finally:
        gate.set()
        for worker in worker_box:
            worker.join(timeout=1)

    cases['skipped'] = run_case('skipped', {'demo': success}, retry=2,
                               skip_sources=['demo'])
    cases['skipped_reason'] = run_case('skipped_reason', {'demo': success}, retry=2,
                                       skip_sources=['demo'], skip_reasons={'demo': '渠道熔断：连续失败'})

    def fallback_ok(info):
        info.title = 'fallback success'

    cases['cid_with_dvdid'] = run_case('cid_with_dvdid', {'cid_site': success, 'fallback': fallback_ok},
                                       retry=1, selection={'cid': ['cid_site'], 'normal': ['fallback']},
                                       source='cid', dvdid='TEST-001', cid='test001')

    summary = {name: {'result_keys': sorted(result), 'lines': len(lines)} for name, (result, lines) in cases.items()}
    (OUT / 'manifest.json').write_text(json.dumps(summary, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')


if __name__ == '__main__':
    main()
