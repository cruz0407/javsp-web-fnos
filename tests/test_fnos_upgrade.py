import hashlib
import json
import runpy
from pathlib import Path
from unittest.mock import patch

import pytest

u = runpy.run_path(str(Path(__file__).parents[1] / 'scripts' / 'fnos-upgrade'))['main'].__globals__


def digest(b):
    return 'sha256:' + hashlib.sha256(b).hexdigest()


image = digest(b'config')
child = json.dumps({'config': {'digest': image}}).encode()
index = json.dumps({'manifests': [{'digest': digest(child), 'platform': {'os': 'linux', 'architecture': 'amd64'}}]}).encode()
meta = {'version': 'v1', 'schema': 1, 'platform': 'linux/amd64', 'revision': '1'*40,
        'config': image, 'index': digest(index), 'manifest': digest(child)}
info = {'Id': image, 'Os': 'linux', 'Architecture': 'amd64', 'Config': {'Labels': {'org.opencontainers.image.revision': meta['revision']}}}


def test_sources_and_local():
    calls = []
    def fake(*args, **kw):
        calls.append(args)
        if 'ghcr.io/' in args[-1]:
            raise u['Retry']('429')
        if 'pull' in args:
            return b''
        return index if args[-1].endswith(meta['index']) else child
    with patch.dict(u, docker=fake, inspect=lambda _: info if any('pull' in c for c in calls) else None, sleep=lambda _: None):
        assert u['online'](meta, None, 10, 120, 1800)
        assert len(calls) == 5 and 'ghcr.nju.edu.cn/' in calls[-1][-1]
        assert u['online'](meta, None, 10, 120, 1800) and len(calls) == 5
        assert not any('latest' in str(c) for c in calls)


def test_digest_mismatch_never_pulls():
    def fake(*args, **kw):
        assert 'pull' not in args
        return b'{}'
    with patch.dict(u, docker=fake, inspect=lambda _: None):
        assert not u['online'](meta, None, 10, 120, 1800)
    with pytest.raises(ValueError):
        u['verify_image'](dict(info, Architecture='arm64'), meta)
