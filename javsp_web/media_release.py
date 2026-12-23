"""Bridge to the shared targeted page-release helper.

The authoritative implementation lives in ``vendor/JavSP/javsp/resource_release.py``
so the Python sidecar (scraping image pipeline) and the Python web fallback
share the same safety rules. If the vendor path is unavailable, return an
explicit unsupported report instead of affecting business work.
"""
from __future__ import annotations

import importlib
import sys
from pathlib import Path


def _load_impl():
    try:
        module = importlib.import_module('javsp.resource_release')
        return module.release_and_log
    except ImportError:
        pass
    root = Path(__file__).resolve().parent.parent / 'vendor' / 'JavSP'
    if root.is_dir():
        text = str(root)
        if text not in sys.path:
            sys.path.insert(0, text)
        try:
            module = importlib.import_module('javsp.resource_release')
            return module.release_and_log
        except ImportError:
            pass
    return None


def release_and_log(paths, *, operation: str, task_id: str = '', roots=(), data_dir=None):
    impl = _load_impl()
    if impl is None:
        return {
            'supported': False,
            'operation': operation,
            'reason': '媒体页缓存释放 helper 不可用（未找到 javsp.resource_release）',
            'attempted': 0,
            'released': 0,
            'skipped': 0,
            'failed': 0,
            'bytes': 0,
            'duration_ms': 0.0,
        }
    try:
        return impl(paths, operation=operation, task_id=task_id, roots=roots, data_dir=data_dir)
    except Exception as exc:  # noqa: BLE001 - diagnostics must never break media work
        return {
            'supported': False,
            'operation': operation,
            'reason': f'释放 helper 异常：{type(exc).__name__}',
            'attempted': 0,
            'released': 0,
            'skipped': 0,
            'failed': 1,
            'bytes': 0,
            'duration_ms': 0.0,
        }
