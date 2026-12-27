import hashlib
import io
import json
import runpy
import subprocess
import sys
import tarfile
from pathlib import Path
from unittest.mock import patch

import pytest

sys.path.insert(0, str(Path(__file__).parents[1] / 'scripts'))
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


def test_offline_load_and_corruption(tmp_path):
    pkg = tmp_path / 'archive.tar.gz'
    with tarfile.open(pkg, 'w:gz') as tar:
        raw = json.dumps([{'RepoTags': [u['tag'](meta)]}]).encode()
        entry = tarfile.TarInfo('manifest.json')
        entry.size = len(raw)
        tar.addfile(entry, io.BytesIO(raw))
    m = dict(meta, size=pkg.stat().st_size, sha256=digest(pkg.read_bytes())[7:], unpack=123)
    calls = []
    with patch.dict(u, docker=lambda *args, **kw: calls.append(args), inspect=lambda _: info if calls else None,
                    space=lambda _: None):
        u['load'](pkg, m)
        assert calls == [('load', '-i', str(pkg))]
        with pytest.raises(ValueError):
            u['load'](pkg, dict(m, sha256='0'*64))
        assert len(calls) == 1


def test_unsigned_release_requires_pin():
    with pytest.raises(ValueError):
        u['authenticate'](b'{}', None, None, None)
    with pytest.raises(ValueError):
        u['authenticate'](b'{}', '0'*64, None, None)
    with patch('subprocess.run', side_effect=subprocess.CalledProcessError(1, 'openssl')):
        with pytest.raises(subprocess.CalledProcessError):
            u['authenticate'](b'{}', None, 'pub', b'wrong')


@pytest.mark.parametrize('partial', [True, False])
def test_resume_or_restart(tmp_path, partial):
    target = tmp_path / 'package.gz'
    target.with_suffix('.part').write_bytes(b'ab')
    target.with_suffix('.etag').write_text('"revision"')
    class Reply(io.BytesIO):
        status = 206 if partial else 200
        headers = {'Content-Range': 'bytes 2-3/4', 'ETag': '"revision"'}
    url = 'https://github.com/cruz0407/javsp-web-fnos/releases/download/v1/pkg'
    with patch('urllib.request.urlopen', return_value=Reply(b'cd' if partial else b'abcd')) as get:
        u['resume'](url, target, 4, digest(b'abcd')[7:])
        assert get.call_args.args[0].headers['Range'] == 'bytes=2-'
        assert target.read_bytes() == b'abcd'
