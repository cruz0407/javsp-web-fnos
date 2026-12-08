"""Build the downloadable JavSP ranking browser extension package.

The archive contains only the audited extension source files (never the whole
repository), under a single ``javsp-ranking-extension/`` root so Chromium can
load the extracted folder directly.
"""
from __future__ import annotations

import hashlib
import io
import json
import os
import re
import subprocess
import zipfile
from functools import lru_cache
from pathlib import Path

PACKAGE_ROOT = 'javsp-ranking-extension'
EXTENSION_DIR = Path(os.environ.get(
    'JAVSP_EXTENSION_DIR', Path(__file__).resolve().parent.parent / 'extension'))
# Explicit allowlist: extension sources only. Anything else in the directory
# (local notes, credentials, .env files) can never enter the download.
EXTENSION_FILES = (
    'manifest.json',
    'background.js',
    'bridge.js',
    'content.js',
    'options.html',
    'options.js',
    'style.css',
    'README.md',
)
_VERSION = re.compile(r'\d+(?:\.\d+){0,3}')
_COMMIT = re.compile(r'[0-9a-fA-F]{7,40}')
_MANIFEST_LIMIT = 64 * 1024


class ExtensionPackageError(RuntimeError):
    """The extension source is missing or not shippable."""


def _manifest() -> dict:
    path = EXTENSION_DIR / 'manifest.json'
    try:
        if path.stat().st_size > _MANIFEST_LIMIT:
            raise ValueError('manifest too large')
        data = json.loads(path.read_text(encoding='utf-8'))
    except (OSError, ValueError) as exc:
        raise ExtensionPackageError('浏览器扩展源文件不可用，请检查部署包是否包含 extension 目录') from exc
    if not isinstance(data, dict) or data.get('manifest_version') != 3:
        raise ExtensionPackageError('浏览器扩展 manifest 不是有效的 Manifest V3')
    version = str(data.get('version') or '').strip()
    if not _VERSION.fullmatch(version):
        raise ExtensionPackageError('浏览器扩展版本号无效')
    return data


@lru_cache(maxsize=1)
def _git_revision() -> str:
    try:
        result = subprocess.run(
            ['git', 'rev-parse', '--short=7', 'HEAD'],
            cwd=EXTENSION_DIR.parent, capture_output=True, text=True, timeout=2, check=False,
        )
    except (OSError, subprocess.SubprocessError):
        return ''
    value = result.stdout.strip()
    return value.lower() if result.returncode == 0 and _COMMIT.fullmatch(value) else ''


def extension_revision() -> str:
    """Short commit for the download name: release build arg, else local git."""
    value = os.environ.get('JAVSP_WEB_RELEASE_COMMIT', '').strip()
    match = _COMMIT.match(value)
    return match.group(0)[:7].lower() if match else _git_revision()


def package_filename(version: str, revision: str) -> str:
    suffix = f'-{revision}' if revision else ''
    return f'{PACKAGE_ROOT}-{version}{suffix}.zip'


def build_extension_zip() -> tuple[bytes, str]:
    """Return (ZIP bytes, download filename) for the checked-in extension."""
    version = str(_manifest()['version'])
    files: list[tuple[str, bytes]] = []
    for name in EXTENSION_FILES:
        path = EXTENSION_DIR / name
        if path.is_symlink() or not path.is_file():
            raise ExtensionPackageError(f'浏览器扩展缺少文件：{name}')
        files.append((name, path.read_bytes()))

    buffer = io.BytesIO()
    with zipfile.ZipFile(buffer, 'w', zipfile.ZIP_DEFLATED) as archive:
        root = zipfile.ZipInfo(PACKAGE_ROOT + '/')
        root.external_attr = (0o40755 << 16) | 0x10
        archive.writestr(root, b'')
        for name, content in files:
            info = zipfile.ZipInfo(f'{PACKAGE_ROOT}/{name}', date_time=(1980, 1, 1, 0, 0, 0))
            info.compress_type = zipfile.ZIP_DEFLATED
            info.external_attr = 0o644 << 16
            archive.writestr(info, content)
    payload = buffer.getvalue()
    # Source checkouts and release images know their commit. A frozen install
    # without git still gets a stable short content digest in the filename.
    revision = extension_revision() or hashlib.sha256(payload).hexdigest()[:7]
    return payload, package_filename(version, revision)
