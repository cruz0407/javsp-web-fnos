"""Release transport and CI export. Only fixed GitHub Release assets are fetched."""
import gzip
import hashlib
import json
import os
import re
import runpy
import shutil
import subprocess
import tempfile
import urllib.error
import urllib.request
from pathlib import Path


def sha(path):
    h = hashlib.sha256()
    with path.open('rb') as stream:
        for block in iter(lambda: stream.read(1 << 20), b''):
            h.update(block)
    return h.hexdigest()


def authenticate(data, pin, key, signature):
    if pin and hashlib.sha256(data).hexdigest() != pin:
        raise ValueError('release hash mismatch')
    if key:
        if not signature:
            raise ValueError('missing signature')
        def verify(path):
            subprocess.run(['openssl', 'dgst', '-sha256', '-verify', str(key), '-signature', str(path)],
                           input=data, check=True, capture_output=True, timeout=30)
        if isinstance(signature, Path):
            verify(signature)
        else:
            with tempfile.TemporaryDirectory() as d:
                path = Path(d) / 'signature'
                path.write_bytes(signature)
                verify(path)
    elif not pin or signature:
        raise ValueError('require trusted metadata pin or configured verification key')


def resume(url, target, size, checksum):
    if not url.startswith('https://github.com/cruz0407/javsp-web-fnos/releases/download/'):
        raise ValueError('not an official release URL')
    part = target.with_suffix('.part')
    marker = target.with_suffix('.etag')
    if target.exists():
        if target.stat().st_size == size and sha(target) == checksum:
            return target
        raise ValueError('conflicting cached package')
    offset = part.stat().st_size if part.exists() else 0
    etag = marker.read_text() if marker.exists() else ''
    headers = {}
    if 0 < offset < size and re.fullmatch(r'"[^"\r\n]+"', etag):
        headers = {'Range': f'bytes={offset}-', 'If-Range': etag}
    try:
        response = urllib.request.urlopen(urllib.request.Request(url, headers=headers), timeout=120)
    except urllib.error.HTTPError as error:
        if not headers or error.code not in (412, 416):
            raise
        response = urllib.request.urlopen(url, timeout=120)
    with response as r:
        current = r.headers.get('ETag', '')
        if r.status == 206:
            if not headers or current != etag or r.headers.get('Content-Range') != f'bytes {offset}-{size-1}/{size}':
                marker.unlink(missing_ok=True)
                raise ValueError('invalid partial response; retry for full transfer')
        elif r.status == 200:
            offset = 0
        else:
            raise ValueError('unexpected HTTP response')
        with part.open('ab' if offset else 'wb') as out:
            marker.write_text(current)
            for block in iter(lambda: r.read(1 << 20), b''):
                if out.tell() + len(block) > size:
                    raise ValueError('oversized package')
                out.write(block)
    if part.stat().st_size != size or sha(part) != checksum:
        raise ValueError('incomplete or invalid download')
    part.replace(target)
    marker.unlink(missing_ok=True)
    return target


def export():
    api = runpy.run_path(str(Path(__file__).with_name('fnos-upgrade')))
    repo = 'ghcr.io/' + api['REPO']
    m = {'version': os.environ['GITHUB_REF_NAME'], 'schema': 1, 'revision': os.environ['GITHUB_SHA'],
         'platform': api['PLATFORM'], 'index': os.environ['ROOT_DIGEST'], 'config': os.environ['TESTED_ID'],
         'repository': repo, 'minimum_tool': 1, 'data_schema': 'candidate-copy', 'rollback': 'before-release-only'}
    root = api['manifest'](repo, m['index'], 60)
    if 'manifests' in root:
        m['manifest'], = [x['digest'] for x in root['manifests'] if x.get('platform', {}).get('os') == 'linux'
                          and x['platform'].get('architecture') == 'amd64']
        root = api['manifest'](repo, m['manifest'], 60)
    else:
        m['manifest'] = m['index']
    api['validate'](m)
    if root['config']['digest'] != m['config']:
        raise ValueError('published image differs from tested image')
    api['docker']('pull', '--platform', api['PLATFORM'], repo + '@' + m['manifest'], timeout=1800)
    api['bind'](m)
    m['unpack'] = api['inspect'](m['config'])['Size'] * 2
    pkg = Path(f"javsp-{m['version']}-amd64.tar.gz")
    with gzip.open(pkg, 'wb', compresslevel=6) as out, subprocess.Popen(
            ['docker', 'save', api['tag'](m)], stdout=subprocess.PIPE) as proc:
        assert proc.stdout is not None
        shutil.copyfileobj(proc.stdout, out)
        if proc.wait():
            raise RuntimeError('docker save failed')
    m.update(size=pkg.stat().st_size, sha256=sha(pkg), file=pkg.name)
    release = Path('release.json')
    release.write_text(json.dumps(m, indent=2) + '\n', encoding='utf-8')
    Path('SHA256SUMS').write_text(''.join(f'{sha(f)}  {f.name}\n' for f in (pkg, release)))


if __name__ == '__main__':
    export()
