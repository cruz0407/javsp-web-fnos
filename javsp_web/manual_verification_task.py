"""Which task kinds may wait for a manual site verification, and under which preset switch.

The browser scope belongs to the worker process (`browser_manager.register_scope`);
this module only reports the task-side facts the inspector and the acceptance
checklist need, so the Web process never invents a token, a timeout, or a success.
"""
from __future__ import annotations

from functools import lru_cache
from pathlib import Path

import yaml

DEFAULT_TIMEOUT = 180
MIN_TIMEOUT = 30
MAX_TIMEOUT = 300
SETTINGS_HINT = '设置 → 预设 → 网络：开启“允许人工接管站点验证”，并设置 30–300 秒等待时间。'

# Task kinds that never call a source page with their own browser capability.
UNSUPPORTED = {
    'preview': '补预览只读取本地视频，不访问来源网站。',
    'scan': '扫描只读取本地目录；刮削子任务各自等待验证。',
    'gap': '智能补漏批次本身不联网；请打开需要验证的刮削子任务。',
    'artwork_repair': '补图任务不读取影片详情页，不需要人工验证。',
}
# Task kinds whose own browser scope is registered by the process that calls the source.
SUPPORTED = {'scrape', 'copy', 'crawler_test'}


def clamp_timeout(value) -> int:
    """Match `BrowserManager.register_scope`: integers only, 30–300, else the default."""
    try:
        seconds = int(value)
    except (TypeError, ValueError):
        return DEFAULT_TIMEOUT
    return min(max(MIN_TIMEOUT, seconds), MAX_TIMEOUT)


@lru_cache(maxsize=128)
def _network(path: str, mtime_ns: int, size: int) -> dict:
    try:
        data = yaml.safe_load(Path(path).read_text(encoding='utf-8')) or {}
    except (OSError, yaml.YAMLError):
        return {}
    network = data.get('network') if isinstance(data, dict) else None
    return network if isinstance(network, dict) else {}


def network_options(task: dict) -> dict:
    """Read the task's own config snapshot; a changed preset must not rewrite a queued task."""
    network = task.get('network') if isinstance(task.get('network'), dict) else None
    path = str(task.get('config_path') or '')
    if path:
        try:
            stat = Path(path).stat()
        except OSError:
            stat = None
        if stat is not None:
            network = _network(path, stat.st_mtime_ns, stat.st_size)
    network = network or {}
    return {
        'enabled': network.get('manual_browser_enabled') is True,
        'timeout': clamp_timeout(network.get('manual_browser_timeout', DEFAULT_TIMEOUT)),
    }


def describe(task: dict) -> dict:
    """Pure task view: support, opt-in and timeout; no session, token, URL or cookie."""
    kind = str(task.get('task_type') or 'scrape')
    if kind in SUPPORTED:
        supported, reason = True, ''
    else:
        supported, reason = False, UNSUPPORTED.get(kind) or '此任务类型不访问来源网站，无法接管站点验证。'
    options = network_options(task)
    return {
        'supported': supported,
        'reason': reason,
        'enabled': options['enabled'],
        'timeout': options['timeout'],
        'hint': '' if options['enabled'] else SETTINGS_HINT,
    }