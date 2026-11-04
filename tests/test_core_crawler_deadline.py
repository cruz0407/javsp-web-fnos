"""Offline crawler dispatch regressions; parsers use gates rather than network I/O."""
import ast
from contextlib import redirect_stdout
from datetime import timedelta
import io
import json
import logging
from pathlib import Path
import sys
import threading
import time
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import requests

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))
from javsp import progress
from javsp.web import exceptions


class FakeMovieInfo:
    def __init__(self, movie):
        self.dvdid = movie if isinstance(movie, str) else movie.dvdid
        self.cid = None if isinstance(movie, str) else movie.cid
        self.title = None
        self.url = None
        self.genre = []


class CrawlerDeadlineTests(unittest.TestCase):
    def setUp(self):
        self.enterContext(patch.dict('os.environ', JAVSP_PROGRESS='1'))
        self.output = self.enterContext(redirect_stdout(io.StringIO()))
        self.releases = []
        self.workers = []
        self.addCleanup(self.release_workers)

    def release_workers(self):
        for gate in self.releases:
            gate.set()
        for worker in self.workers:
            worker.join(timeout=1)

    def load_crawler(self, parsers, budget=.08, retry=1, selection=None):
        config = SimpleNamespace(crawler=SimpleNamespace(selection=selection or {'normal': list(parsers)}),
                                 network=SimpleNamespace(retry=retry, timeout=timedelta(seconds=budget / retry)))
        modules = {f'javsp.web.{name}': SimpleNamespace(parse_data=parser) for name, parser in parsers.items()}
        self.enterContext(patch.dict(sys.modules, modules))
        namespace = dict(Movie=object, MovieInfo=FakeMovieInfo, List=list, threading=threading,
                         time=time, sys=sys, requests=requests, tqdm=type('UnusedTqdm', (), {}),
                         logger=logging.getLogger('crawler-deadline-test'), Cfg=lambda: config,
                         progress_event=progress.emit, progress_enabled=progress.enabled,
                         fallback_media_type_id=lambda: 'normal', is_cid_media_type=lambda value: value == 'cid')
        namespace.update({name: getattr(exceptions, name) for name in exceptions.__all__})
        tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        function = next(node for node in tree.body if isinstance(node, ast.FunctionDef) and node.name == 'parallel_crawler')
        exec(compile(ast.Module(body=[function], type_ignores=[]), 'parallel_crawler', 'exec'), namespace)
        return namespace['parallel_crawler']

    def movie(self, source='normal'):
        return SimpleNamespace(dvdid='TEST-001', cid='test001' if source == 'cid' else None, data_src=source)

    def events(self):
        return [json.loads(line.removeprefix(progress.EVENT_PREFIX))
                for line in self.output.getvalue().splitlines() if line.startswith(progress.EVENT_PREFIX)]

    def blocked(self, title=None):
        gate = threading.Event()
        finished = threading.Event()
        self.releases.append(gate)
        def parse(info):
            self.workers.append(threading.current_thread())
            info.title = title
            gate.wait(1)
            info.title = 'late result'
            progress.emit('parser_detail', status='late')
            finished.set()
        return parse, gate, finished

    def test_entire_round_has_one_deadline_and_stalled_workers_are_daemon(self):
        parsers = {name: self.blocked()[0] for name in ('one', 'two', 'three')}
        crawl = self.load_crawler(parsers, budget=.08)
        started = time.monotonic()
        result = crawl(self.movie())
        elapsed = time.monotonic() - started
        self.assertLess(elapsed, .19, 'each crawler must not receive a fresh join timeout')
        self.assertEqual(result, {})
        self.assertTrue(all(worker.daemon for worker in self.workers))
        self.assertEqual(len([event for event in self.events() if event.get('status') == 'timeout']), 3)

    def test_late_parser_cannot_emit_events_or_publish_result(self):
        parser, gate, finished = self.blocked()
        crawl = self.load_crawler({'stalled': parser})
        result = crawl(self.movie())
        before = list(self.events())
        gate.set()
        self.assertTrue(finished.wait(.5))
        self.workers[0].join(timeout=.5)
        self.assertEqual(result, {})
        self.assertEqual(self.events(), before, 'late parser and wrapper events must be suppressed')

    def test_returned_result_is_detached_from_parser_mutable_state(self):
        retained = []
        def parse(info):
            info.title = 'finished'
            info.genre = ['original']
            retained.append(info)
        result = self.load_crawler({'fast': parse})(self.movie())
        retained[0].title = 'changed afterwards'
        retained[0].genre.append('late')
        self.assertEqual(result['fast'].title, 'finished')
        self.assertEqual(result['fast'].genre, ['original'])

    def test_slow_snapshot_cannot_hold_round_publication_lock_past_deadline(self):
        gate = threading.Event()
        self.releases.append(gate)
        class SlowSnapshotInfo(FakeMovieInfo):
            def __deepcopy__(self, memo):
                gate.wait(.35)
                return FakeMovieInfo('TEST-001')
        def parse(info):
            self.workers.append(threading.current_thread())
            info.title = 'finished parsing'
        crawl = self.load_crawler({'slow_snapshot': parse})
        crawl.__globals__['MovieInfo'] = SlowSnapshotInfo
        started = time.monotonic()
        result = crawl(self.movie())
        self.assertLess(time.monotonic() - started, .19)
        self.assertEqual(result, {})

    def test_partial_title_from_timed_out_cid_does_not_discard_fallback(self):
        stalled, _, _ = self.blocked(title='incomplete CID title')
        def fallback(info):
            info.title = 'fallback success'
        movie = self.movie('cid')
        result = self.load_crawler({'cid_site': stalled, 'fallback': fallback},
                                  selection={'cid': ['cid_site'], 'normal': ['fallback']})(movie)
        self.assertEqual(list(result), ['fallback'])
        self.assertEqual(movie.data_src, 'normal')
        self.assertIsNone(movie.cid)

    def test_source_priority_and_transient_retries_are_preserved(self):
        calls = []
        def first(info):
            calls.append('first')
            if len(calls) == 1:
                raise requests.exceptions.ConnectionError('temporary')
            info.title = 'first priority'
        def second(info):
            info.title = 'second priority'
        result = self.load_crawler({'first': first, 'second': second}, retry=2)(self.movie())
        self.assertEqual(list(result), ['first', 'second'])
        self.assertEqual(calls, ['first', 'first'])
        self.assertTrue(any(event.get('status') == 'retrying' for event in self.events()))


if __name__ == '__main__':
    unittest.main()
