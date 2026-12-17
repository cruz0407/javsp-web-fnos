#!/usr/bin/env python3
"""Record info_summary golden cases with the current vendor Python code.

Extracts the real `resolve_alias` and `info_summary` functions from
vendor/JavSP/javsp/__main__.py via AST (no GUI/config side effects), drives
them with controlled MovieInfo fixtures and writes aggregate_cases.json. Go
tests replay the exact same source inputs and compare the full result map or
required_keys error message.
"""
from __future__ import annotations

import ast
import json
import logging
import sys
from pathlib import Path
from types import SimpleNamespace

ROOT = Path(__file__).resolve().parents[4]
sys.path.insert(0, str(ROOT / 'vendor' / 'JavSP'))
from javsp.datatype import Movie, MovieInfo  # noqa: E402
from javsp.lib import re_escape  # noqa: E402

OUT = Path(__file__).resolve().parent / 'aggregate_cases.json'
TREE = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
FUNCS = [node for node in TREE.body if isinstance(node, ast.FunctionDef) and node.name in ('resolve_alias', 'info_summary')]
FUNC_TREE = ast.parse((ROOT / 'vendor/JavSP/javsp/func.py').read_text(encoding='utf-8'))
FUNCS += [node for node in FUNC_TREE.body if isinstance(node, ast.FunctionDef) and node.name == 'remove_trail_actor_in_title']
NAMESPACE = {
    'MovieInfo': MovieInfo,
    'logger': logging.getLogger('record-aggregate'),
    'Cfg': None,
    'actressAliasMap': {},
    're_escape': re_escape,
    're': __import__('re'),
}
exec(compile(ast.Module(body=FUNCS, type_ignores=[]), 'info_summary', 'exec'), NAMESPACE)
INFO_SUMMARY = NAMESPACE['info_summary']


class FakeMovie(Movie):
    def __init__(self, dvdid, cid, hard_sub=False, uncensored=False):
        self.dvdid = dvdid
        self.cid = cid
        self.files = []
        self._hard_sub = hard_sub
        self._uncensored = uncensored
        self.info = None

    @property
    def hard_sub(self):
        return self._hard_sub

    @property
    def uncensored(self):
        return self._uncensored


def info(**fields):
    obj = MovieInfo('PLACEHOLDER')
    obj.dvdid = None
    obj.cid = None
    for key, value in fields.items():
        setattr(obj, key, value)
    return obj


def serialize(obj):
    return vars(obj)


class Artwork:
    def __init__(self, cover=None, stills=None):
        self._cover = cover or []
        self._stills = stills or []

    def urls(self, kind):
        return iter(list(self._cover if kind == 'cover' else self._stills))


def run_case(name, *, movie, sources, config, aliases=None, artwork=None):
    cfg = SimpleNamespace(
        summarizer=SimpleNamespace(title=SimpleNamespace(
            remove_trailing_actor_name=config.get('remove_trailing_actor_name', False))),
        crawler=SimpleNamespace(
            respect_site_avid=config.get('respect_site_avid', False),
            use_javdb_cover=config.get('use_javdb_cover', 'fallback'),
            normalize_actress_name=config.get('normalize_actress_name', False),
            required_keys=config.get('required_keys', []),
        ),
    )
    NAMESPACE['Cfg'] = lambda: cfg
    NAMESPACE['actressAliasMap'] = aliases or {}
    source_infos = {source_name: info(**fields) for source_name, fields in sources.items()}
    artwork_obj = Artwork(**(artwork or {})) if artwork is not None else None
    result = None
    error = None
    try:
        INFO_SUMMARY(movie, source_infos, artwork_obj)
        result = vars(movie.info)
    except Exception as exc:  # noqa: BLE001
        error = str(exc)
    return {
        'name': name,
        'dvdid': movie.dvdid,
        'cid': movie.cid,
        'hard_sub': movie._hard_sub,
        'uncensored': movie._uncensored,
        'config': config,
        'aliases': aliases or {},
        'artwork': artwork,
        'sources': [{'name': name, 'info': fields} for name, fields in sources.items()],
        'result': result,
        'error': error,
    }


def main():
    cases = []
    cases.append(run_case(
        'field_priority_javdb_genre_cover_groups',
        movie=FakeMovie('BASE-001', None),
        sources={
            'javdbfix': {
                'dvdid': 'BASE-001', 'title': 'JavDB Title', 'cover': 'https://javdb.test/cover.jpg',
                'genre': ['JavDB Genre', 'Shared'], 'genre_id': ['g1', 'g2'],
                'preview_pics': ['https://img.test/p1.jpg', 'https://img.test/now_printing.jpg'],
                'actress': ['Actor A'], 'score': '8.50',
            },
            'javlibfix': {
                'dvdid': 'BASE-001', 'title': 'JavLib Title', 'cover': 'https://javlib.test/cover.jpg',
                'big_cover': 'https://javlib.test/big.jpg', 'genre': ['JavLib Genre'],
                'preview_pics': ['https://img.test/p2.jpg', 'https://img.test/p1.jpg'],
                'url': 'https://javlib.test/BASE-001', 'uncensored': False,
            },
            'airavfix': {
                'dvdid': 'BASE-001', 'title': 'Airav Title', 'cover': 'https://airav.test/cover.jpg',
                'preview_pics': ['https://img.test/p3.jpg'], 'duration': '120', 'score': '7.00',
                'uncensored': True, 'actress': ['Actor B'],
            },
        },
        config={'use_javdb_cover': 'fallback', 'required_keys': ['cover', 'title']},
    ))
    cases.append(run_case(
        'use_javdb_cover_no_and_title_trailing_actor',
        movie=FakeMovie('BASE-002', None),
        sources={
            'javdbfix': {
                'dvdid': 'BASE-002', 'title': 'Title A - Actor One', 'cover': 'https://javdb.test/cover.jpg',
                'actress': ['Actor One'],
            },
            'other': {
                'dvdid': 'BASE-002', 'title': 'Other Title', 'cover': 'https://other.test/cover.jpg',
                'actress': ['Actor One'], 'publisher': 'Pub',
            },
        },
        config={'use_javdb_cover': 'no', 'remove_trailing_actor_name': True,
                'required_keys': ['cover', 'title']},
    ))
    cases.append(run_case(
        'use_javdb_cover_yes_keeps_order',
        movie=FakeMovie('BASE-003', None),
        sources={
            'javdbfix': {'dvdid': 'BASE-003', 'title': 'T', 'cover': 'https://javdb.test/cover.jpg'},
            'other': {'dvdid': 'BASE-003', 'title': 'T2', 'cover': 'https://other.test/cover.jpg'},
        },
        config={'use_javdb_cover': 'yes', 'required_keys': []},
    ))
    cases.append(run_case(
        'respect_site_avid_majority_and_uncensored_tristate',
        movie=FakeMovie(None, 'abc001'),
        sources={
            'a': {'cid': 'abc001', 'title': 'T1', 'uncensored': False,
                  'cover': 'https://a.test/c.jpg'},
            'b': {'cid': 'ABC-001', 'title': 'T2', 'uncensored': None,
                  'cover': 'https://b.test/c.jpg'},
            'c': {'cid': 'ABC-001', 'title': 'T3', 'uncensored': True},
        },
        config={'respect_site_avid': True, 'required_keys': ['cid', 'title']},
    ))
    cases.append(run_case(
        'normalize_actress_and_hard_sub_uncensored_genres',
        movie=FakeMovie('BASE-005', None, hard_sub=True, uncensored=True),
        sources={
            'a': {
                'dvdid': 'BASE-005', 'title': 'T',
                'cover': 'https://a.test/c.jpg',
                'genre': None, 'actress': ['Alias One', 'Alias Two', 'Fixed One', 'Alias One'],
                'actress_pics': {'Alias One': 'https://a.test/1.jpg', 'Fixed One': 'https://a.test/2.jpg',
                                 'Alias Two': 'https://a.test/3.jpg'},
            },
        },
        config={'normalize_actress_name': True, 'required_keys': []},
        aliases={'Fixed One': ['Alias One'], 'Fixed Two': ['Alias Two']},
    ))
    cases.append(run_case(
        'required_keys_missing_chinese_error',
        movie=FakeMovie('BASE-006', None),
        sources={'a': {'dvdid': 'BASE-006', 'title': 'Only Title'}},
        config={'required_keys': ['cover', 'big_cover', 'title', 'plot']},
    ))
    cases.append(run_case(
        'artwork_fallback_for_required_cover_stills',
        movie=FakeMovie('BASE-007', None),
        sources={'a': {'dvdid': 'BASE-007', 'title': 'T'}},
        config={'required_keys': ['cover', 'big_cover', 'preview_pics']},
        artwork={'cover': ['https://avmoo.test/cover.jpg'], 'stills': ['https://avmoo.test/s1.jpg']},
    ))
    cases.append(run_case(
        'preview_pics_candidate_normalization_and_groups',
        movie=FakeMovie('BASE-008', None),
        sources={
            'a': {'dvdid': 'BASE-008', 'title': 'T', 'cover': 'https://a.test/c.jpg',
                  'preview_pics': ['//img.test/p?x=1', 'https://img.test/now-printing.jpg',
                                   'http://pics.dmm.co.jp/a//b.jpg', 'https://img.test/p?x=1']},
            'b': {'dvdid': 'BASE-008', 'title': 'T2',
                  'preview_pics': ['https://img.test/p?x=1', 'https://img.test/q.jpg']},
        },
        config={'required_keys': []},
    ))
    payload = {'generated_by': 'record_python_aggregate.py', 'cases': cases}
    OUT.write_text(json.dumps(payload, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    print('wrote', len(cases), 'cases')
    for case in cases:
        print(case['name'], 'error=' + case['error'] if case['error'] else 'ok')


if __name__ == '__main__':
    main()
