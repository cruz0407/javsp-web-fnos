"""Undetected-chromedriver integration for the manual browser.

Instead of letting undetected-chromedriver start Chrome itself (which bypasses
ReapingChromeService's subreaper tree), patch a private copy of chromedriver
with uc.Patcher and keep the existing Selenium + ReapingChromeService launch
path. That removes the chromedriver ``cdc_`` JS variables while preserving
subreaper reaping, proxy, window-size and noVNC behaviour.
"""
from __future__ import annotations

import hashlib
import os
from pathlib import Path
import shutil
import tempfile

_CFG_ENV = 'JAVSP_BROWSER_UC'
_PATCH_MARKER = b'undetected chromedriver'
_OBSERVED_FLAGS = ('--disable-blink-features=AutomationControlled',)


def enabled():
    """On by default; set JAVSP_BROWSER_UC to 0/false/off/no to disable."""
    return os.environ.get(_CFG_ENV, '1').strip().lower() not in ('0', 'false', 'off', 'no')


def configure_options(options):
    """Apply the launch flags used by undetected-chromedriver's debugger mode."""
    options.add_experimental_option('excludeSwitches', ['enable-automation'])
    options.add_experimental_option('useAutomationExtension', False)
    for flag in _OBSERVED_FLAGS:
        if flag not in options.arguments:
            options.add_argument(flag)
    return options


def _cache_key(driver_binary):
    path = Path(driver_binary)
    stat = path.stat()
    digest = hashlib.sha256()
    digest.update(str(path.resolve()).encode('utf-8'))
    digest.update(f':{stat.st_size}:{stat.st_mtime_ns}'.encode('utf-8'))
    return digest.hexdigest()[:16]


def is_patched(path):
    try:
        with open(path, 'rb') as handle:
            return _PATCH_MARKER in handle.read()
    except OSError:
        return False


def patched_driver(driver_binary):
    """Return a per-chromedriver patched copy path, creating it on first use."""
    source = Path(driver_binary)
    if not source.is_file():
        raise ValueError('人工验证浏览器组件不可用，请更新应用容器')
    suffix = source.suffix
    cache_root = os.environ.get('JAVSP_UC_CHROMEDRIVER_DIR') or os.path.join(
        tempfile.gettempdir(), 'javsp-uc-chromedriver')
    cache_dir = Path(cache_root)
    cache_dir.mkdir(parents=True, exist_ok=True)
    target = cache_dir / f'{source.name}-{_cache_key(source)}{suffix}'
    if target.is_file() and is_patched(target):
        return str(target)
    from undetected_chromedriver import Patcher

    fd, temp_name = tempfile.mkstemp(prefix=target.name + '.', suffix=suffix, dir=cache_dir)
    os.close(fd)
    try:
        shutil.copy2(source, temp_name)
        os.chmod(temp_name, 0o755)
        patcher = Patcher(executable_path=temp_name)
        patcher.auto()
        if not is_patched(temp_name):
            raise ValueError('人工验证浏览器组件不可用，请更新应用容器')
        os.replace(temp_name, target)
    except Exception:
        try:
            os.unlink(temp_name)
        except OSError:
            pass
        raise
    return str(target)
