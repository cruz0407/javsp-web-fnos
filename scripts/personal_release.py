"""Personal-mode fixed release validation and official GitHub Release metadata access.

Only fixed stable versions from the configured repository are accepted. No
mutable tags (``latest``), arbitrary URLs, arbitrary image references or
unverified archive paths are accepted.
"""
import hashlib
import json
import os
import re
import shutil
import urllib.request
from pathlib import Path

from fnos_release import authenticate, resume, sha
from update_host import parse, upgrade, version

REPO = upgrade['REPO']
VERSION = r'v(?:0|[1-9][0-9]{0,8})(?:\.(?:0|[1-9][0-9]{0,8})){2}'
MAX_META = 1 << 20
API = 'https://api.github.com/repos/' + REPO + '/releases'
DOWNLOAD = 'https://github.com/' + REPO + '/releases/download/'
FILES = ('release.json', 'SHA256SUMS', 'image.tar.gz')
OPTIONAL = ('release.json.sig',)


class CandidateError(ValueError):
    """A fixed, non-sensitive reason code safe to show on the update page."""

    def __init__(self, code):
        super().__init__(code)
        self.code = code


def _check(condition, code):
    if not condition:
        raise CandidateError(code)


def _regular(path, code='missing-file'):
    _check(path.exists() and path.is_file() and not path.is_symlink(), code)
    return path


def _sums(raw):
    try:
        text = raw.decode('ascii')
    except UnicodeError as exc:
        raise CandidateError('sums-mismatch') from exc
    lines = text.splitlines()
    result = {}
    for line in lines:
        match = re.fullmatch(r'([0-9a-f]{64})  ([A-Za-z0-9][A-Za-z0-9._-]{0,120})', line)
        if match is None:
            raise CandidateError('sums-mismatch')
        name, digest = match[2], match[1]
        _check(name not in result, 'sums-mismatch')
        result[name] = digest
    return result


def archive_name(meta_version):
    return f'javsp-{meta_version}-amd64.tar.gz'


def metadata(data, requested=None, floor=None):
    try:
        meta = upgrade['validate'](parse(data))
    except Exception as exc:
        raise CandidateError('invalid-metadata') from exc
    _check(meta.get('repository') == 'ghcr.io/' + REPO, 'invalid-metadata')
    _check(meta.get('data_schema') == 'candidate-copy' and meta.get('rollback') == 'before-release-only', 'invalid-metadata')
    _check(type(meta.get('minimum_tool')) is int and meta.get('minimum_tool') == 1, 'invalid-metadata')
    _check(all(type(meta.get(k)) is int and meta[k] > 0 for k in ('size', 'unpack')), 'invalid-metadata')
    _check(re.fullmatch('[0-9a-f]{64}', meta.get('sha256', '') or '') is not None, 'invalid-metadata')
    _check(meta.get('file') == archive_name(meta['version']), 'invalid-metadata')
    _check('latest' not in meta['version'].lower() and 'latest' not in meta['file'].lower(), 'invalid-metadata')
    _check(re.fullmatch(VERSION, meta['version']) is not None, 'invalid-metadata')
    if requested is not None:
        _check(meta['version'] == requested, 'invalid-metadata')
    if floor is not None:
        _check(version(meta['version']) > version(floor), 'version-not-newer')
    return meta


def validate_candidate(directory, floor, key_path=None):
    """Validate an uploaded/downloaded fixed candidate directory.

    Returns ``(meta_with_pin, extra)``; raises ``CandidateError`` with a safe
    reason code on any mismatch. This function re-hashes the archive.
    """
    directory = Path(directory)
    _check(directory.is_dir() and not directory.is_symlink(), 'missing-file')
    release_path = _regular(directory / 'release.json')
    sums_path = _regular(directory / 'SHA256SUMS')
    archive_path = _regular(directory / 'image.tar.gz')
    _check(release_path.stat().st_size <= MAX_META and sums_path.stat().st_size <= MAX_META, 'too-large')
    try:
        data = release_path.read_bytes()
        meta = metadata(data, floor=floor)
        sums = _sums(sums_path.read_bytes())
        _check(set(sums) == {'release.json', meta['file']}, 'sums-mismatch')
        _check(sums['release.json'] == hashlib.sha256(data).hexdigest(), 'sums-mismatch')
        _check(sums[meta['file']] == meta['sha256'], 'sums-mismatch')
        _check(archive_path.stat().st_size == meta['size'] and sha(archive_path) == meta['sha256'],
               'archive-mismatch')
    except CandidateError:
        raise
    except OSError as exc:
        raise CandidateError('missing-file') from exc
    signature = 'not-configured'
    key_sha = None
    if key_path:
        key = _regular(Path(key_path), 'invalid-key')
        sig_path = _regular(directory / 'release.json.sig', 'missing-signature')
        _check(sig_path.stat().st_size <= MAX_META, 'too-large')
        try:
            authenticate(data, None, str(key), sig_path)
        except Exception as exc:
            raise CandidateError('bad-signature') from exc
        signature = 'verified'
        key_sha = sha(key)
    return meta | {'pin': hashlib.sha256(data).hexdigest()}, {'signature': signature, 'key_sha': key_sha}


def write_approved(staging, meta, extra):
    from fnos_cutover import save
    save(Path(staging) / 'approved.json', {'meta': meta, 'signature': extra['signature'],
                                            'key_sha': extra['key_sha']})


def _rmtree(path):
    try:
        shutil.rmtree(path)
    except OSError:
        return


def swap_active(staging, active):
    """Atomically make a fully validated staging directory the active candidate."""
    staging, active = Path(staging), Path(active)
    _check(staging.is_dir() and not staging.is_symlink() and staging.parent == active.parent, 'missing-file')
    active.parent.mkdir(mode=0o700, exist_ok=True)
    old = active.with_name('active.old')
    if old.exists():
        _rmtree(old)
    if active.exists():
        active.rename(old)
    try:
        staging.rename(active)
    except Exception:
        if old.exists() and not active.exists():
            old.rename(active)
        raise
    if old.exists():
        _rmtree(old)


def reset_staging(staging):
    staging = Path(staging)
    if staging.is_symlink():
        staging.unlink()
    elif staging.exists():
        try:
            shutil.rmtree(staging)
        except OSError as exc:
            raise CandidateError('cleanup-failed') from exc
    staging.mkdir(mode=0o700, parents=True, exist_ok=True)


def load_active(active, floor, key_path=None):
    active = Path(active)
    try:
        approved = json.loads((active / 'approved.json').read_bytes())
    except Exception as exc:
        raise CandidateError('no-candidate') from exc
    _check(isinstance(approved, dict) and isinstance(approved.get('meta'), dict), 'candidate-invalid')
    meta = approved['meta']
    try:
        upgrade['validate'](meta)
    except Exception as exc:
        raise CandidateError('candidate-invalid') from exc
    _check(isinstance(meta.get('pin'), str) and re.fullmatch('[0-9a-f]{64}', meta['pin']) is not None,
           'candidate-invalid')
    _check(meta.get('repository') == 'ghcr.io/' + REPO and meta.get('file') == archive_name(meta.get('version', '')),
           'candidate-invalid')
    _check(meta.get('data_schema') == 'candidate-copy' and meta.get('rollback') == 'before-release-only',
           'candidate-invalid')
    _check('latest' not in json.dumps(meta).lower(), 'candidate-invalid')
    release_path = _regular(active / 'release.json', 'candidate-invalid')
    archive_path = _regular(active / 'image.tar.gz', 'candidate-invalid')
    _regular(active / 'SHA256SUMS', 'candidate-invalid')
    try:
        if hashlib.sha256(release_path.read_bytes()).hexdigest() != meta['pin']:
            raise CandidateError('candidate-invalid')
        if archive_path.stat().st_size != meta['size']:
            raise CandidateError('candidate-invalid')
    except OSError as exc:
        raise CandidateError('candidate-invalid') from exc
    _check(version(meta['version']) > version(floor), 'version-not-newer')
    if key_path and Path(key_path).is_file():
        try:
            key_sha = sha(Path(key_path))
        except OSError as exc:
            raise CandidateError('candidate-invalid') from exc
        _check(approved.get('signature') == 'verified' and approved.get('key_sha') == key_sha,
               'signature-required')
    return {k: meta[k] for k in ('schema', 'platform', 'version', 'revision', 'index', 'manifest', 'config',
                                 'repository', 'minimum_tool', 'data_schema', 'rollback', 'size', 'unpack',
                                 'sha256', 'file', 'pin')}


def active_info(active):
    try:
        approved = json.loads((Path(active) / 'approved.json').read_bytes())
        meta = approved.get('meta') or {}
        return {'version': meta.get('version'), 'signature': approved.get('signature', 'not-configured')}
    except Exception:
        return None


def _open(opener, request, timeout):
    return (opener or urllib.request.urlopen)(request, timeout=timeout)


def _official_url(url):
    if not isinstance(url, str) or not url.startswith(('https://api.github.com/', 'https://github.com/')):
        raise CandidateError('not-official-release')
    return url


def _read_json(url, opener, timeout):
    official = _official_url(url)
    request = urllib.request.Request(official, headers={  # noqa: S310
        'Accept': 'application/vnd.github+json', 'User-Agent': 'javsp-personal-updater'})
    try:
        with _open(opener, request, timeout) as response:
            data = response.read(MAX_META + 1)
    except Exception as exc:
        raise CandidateError('network-failed') from exc
    _check(len(data) <= MAX_META, 'too-large')
    try:
        return json.loads(data)
    except ValueError as exc:
        raise CandidateError('invalid-metadata') from exc


def _read_bytes(url, opener, timeout, limit=MAX_META):
    official = _official_url(url)
    request = urllib.request.Request(official, headers={'User-Agent': 'javsp-personal-updater'})  # noqa: S310
    try:
        with _open(opener, request, timeout) as response:
            data = response.read(limit + 1)
    except Exception as exc:
        raise CandidateError('download-failed') from exc
    _check(len(data) <= limit, 'too-large')
    return data


def online_releases(floor, opener=None, timeout=15):
    """Read only this repository's official stable release tags newer than floor."""
    payload = _read_json(API + '?per_page=20', opener, timeout)
    _check(isinstance(payload, list), 'invalid-metadata')
    found = set()
    for item in payload:
        if not isinstance(item, dict):
            continue
        tag = item.get('tag_name')
        if (item.get('draft') is False and item.get('prerelease') is False
                and isinstance(tag, str) and re.fullmatch(VERSION, tag) and 'latest' not in tag.lower()
                and version(tag) > version(floor)):
            found.add(tag)
    return sorted(found, key=version, reverse=True)[:10]


def fetch_official(version_value, staging, floor, key_path=None, opener=None, timeout=30, resume_fn=None):
    """Download one fixed stable official release into staging and validate it."""
    _check(isinstance(version_value, str) and re.fullmatch(VERSION, version_value)
           and 'latest' not in version_value.lower(), 'invalid-version')
    _check(version(version_value) > version(floor), 'version-not-newer')
    staging = Path(staging)
    try:
        release = _read_json(API + '/tags/' + version_value, opener, min(timeout, 15))
        _check(isinstance(release, dict) and release.get('tag_name') == version_value
               and release.get('draft') is False and release.get('prerelease') is False, 'not-official-release')
        assets = {}
        for asset in release.get('assets') or []:
            if not isinstance(asset, dict):
                continue
            name, url = asset.get('name'), asset.get('browser_download_url')
            if isinstance(name, str) and isinstance(url, str):
                _check(name not in assets, 'invalid-metadata')
                assets[name] = url
        name = archive_name(version_value)
        required = ['release.json', 'SHA256SUMS', name]
        if key_path:
            required.append('release.json.sig')
        for item in required:
            _check(item in assets, 'missing-file')
            _check(assets[item] == DOWNLOAD + version_value + '/' + item, 'not-official-release')
        data = _read_bytes(assets['release.json'], opener, min(timeout, 15))
        meta = metadata(data, requested=version_value, floor=floor)
        (staging / 'release.json').write_bytes(data)
        sums = _read_bytes(assets['SHA256SUMS'], opener, min(timeout, 15))
        (staging / 'SHA256SUMS').write_bytes(sums)
        if 'release.json.sig' in assets:
            _check(assets['release.json.sig'] == DOWNLOAD + version_value + '/release.json.sig',
                   'not-official-release')
            sig = _read_bytes(assets['release.json.sig'], opener, min(timeout, 15))
            (staging / 'release.json.sig').write_bytes(sig)
        download = resume_fn or resume
        try:
            download(assets[name], staging / 'image.tar.gz', meta['size'], meta['sha256'])
        except CandidateError:
            raise
        except Exception as exc:
            raise CandidateError('download-failed') from exc
        os.chmod(staging / 'image.tar.gz', 0o600)
        return validate_candidate(staging, floor, key_path)
    except CandidateError:
        raise
    except OSError as exc:
        raise CandidateError('download-failed') from exc
