"""Build the frozen Windows executable with the project's own spec and probe it.

The old test expected ``vendor/JavSP/dist/JavSP.exe`` from an upstream layout the
repository no longer produces. The project ships ``JavSPWeb.spec`` (launcher.py,
one-file, windowed), so this test builds exactly that and checks the resulting
binary starts, answers ``--help`` and reports the vendored JavSP version.
"""
from __future__ import annotations

import os
import re
import subprocess
import sys
import time
from pathlib import Path

import pytest
import yaml

ROOT = Path(__file__).resolve().parents[3]
SPEC = ROOT / 'JavSPWeb.spec'
VENDOR = ROOT / 'vendor' / 'JavSP'
EXE = ROOT / 'dist' / 'JavSP-Web.exe'
BUILD_DIR = ROOT / 'build' / 'pyi'
# Launcher and spec, plus everything the spec packages as datas/imports.
NEWER_THAN_EXE = (SPEC, ROOT / 'launcher.py', ROOT / 'javsp_web', VENDOR)
BUILD_TIMEOUT = 900
RUN_TIMEOUT = 300


def _latest_mtime(path: Path) -> float:
    if path.is_file():
        return path.stat().st_mtime
    latest = 0.0
    for item in path.rglob('*'):
        # Importing/testing rewrites these caches; they must not force a rebuild.
        if item.suffix == '.pyc' or {'__pycache__', '.pytest_cache'} & set(item.parts):
            continue
        try:
            latest = max(latest, item.stat().st_mtime)
        except OSError:
            continue
    return latest


def _needs_build() -> bool:
    if not EXE.exists():
        return True
    built = EXE.stat().st_mtime
    return any(_latest_mtime(path) > built for path in NEWER_THAN_EXE)


def build_exe() -> Path:
    try:
        import PyInstaller  # noqa: F401
    except ImportError:
        pytest.fail(
            'PyInstaller is required to build the real executable; '
            f'install it with: {sys.executable} -m pip install "pyinstaller>=6.16,<7"'
        )
    BUILD_DIR.mkdir(parents=True, exist_ok=True)
    started = time.monotonic()
    result = subprocess.run(
        [sys.executable, '-m', 'PyInstaller', '--noconfirm', '--distpath', str(ROOT / 'dist'),
         '--workpath', str(BUILD_DIR), str(SPEC)],
        cwd=ROOT, capture_output=True, encoding='utf-8', errors='replace', timeout=BUILD_TIMEOUT,
    )
    if result.returncode != 0:
        pytest.fail('PyInstaller build failed:\n' + (result.stdout or '')[-4000:] + (result.stderr or '')[-4000:])
    assert EXE.exists(), f'build produced no executable at {EXE}'
    print(f'built {EXE.name} in {time.monotonic() - started:.0f}s ({EXE.stat().st_size} bytes)')
    return EXE


@pytest.fixture(scope='module')
def exe() -> Path:
    if _needs_build():
        return build_exe()
    print(f'reusing {EXE} ({EXE.stat().st_size} bytes)')
    return EXE


def _bundle_names(exe: Path) -> set[str]:
    from PyInstaller.archive.readers import CArchiveReader

    # CArchiveReader.toc is {name: (offset, length, ...)}; names use the host separator.
    return {name.replace('\\', '/') for name in CArchiveReader(str(exe)).toc}


def test_bundle_contains_packaged_resources(exe):
    names = _bundle_names(exe)
    # datas from JavSPWeb.spec: vendor tree, frontend build, tray icon.
    assert 'vendor/JavSP/javsp/__main__.py' in names
    assert 'vendor/JavSP/image/sub_mark.png' in names
    assert 'javsp_web/web/assets/next/app.js' in names
    assert 'javsp_web/web/assets/javsp-logo.ico' in names


def test_javsp_help(exe):
    result = subprocess.run(
        [str(exe), '--run-javsp', '--help'],
        cwd=ROOT, capture_output=True, encoding='utf-8', errors='replace', timeout=RUN_TIMEOUT,
    )
    assert result.returncode == 0, result.stderr
    assert 'usage: JavSP' in result.stdout
    assert '--config' in result.stdout


def test_javsp_version(exe, tmp_path):
    version = re.search(r'^version\s*=\s*"([^"]+)"', (VENDOR / 'pyproject.toml').read_text(encoding='utf-8'), re.M)
    assert version, 'vendor/JavSP/pyproject.toml has no version'
    config = yaml.safe_load((VENDOR / 'config.yml').read_text(encoding='utf-8'))
    empty_input = tmp_path / 'input'
    empty_input.mkdir()
    config['scanner']['input_directory'] = str(empty_input)
    config['scanner']['manual'] = False
    config['other']['check_update'] = False
    config['other']['auto_update'] = False
    config_path = tmp_path / 'config.yml'
    config_path.write_text(yaml.safe_dump(config, allow_unicode=True, sort_keys=False), encoding='utf-8')
    log_path = tmp_path / 'javsp.log'
    env = dict(os.environ, JAVSP_PROGRESS='1', JAVSP_DIAGNOSTIC_LOG=str(log_path))
    # The embedded entry resolves bundled resources relative to cwd; the worker
    # runs it with cwd=vendor/JavSP (javsp_web/tasks.py), so mirror that here.
    result = subprocess.run(
        [str(exe), '--run-javsp', '-c', str(config_path)],
        cwd=VENDOR, capture_output=True, encoding='utf-8', errors='replace', env=env, timeout=RUN_TIMEOUT,
    )
    log = log_path.read_text(encoding='utf-8') if log_path.exists() else ''
    assert result.stderr == '' or 'Traceback' not in result.stderr, result.stderr
    assert f'JavSP {version.group(1)}' in log, log[-4000:]


if __name__ == '__main__':
    print(build_exe())