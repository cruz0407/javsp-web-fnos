"""One vendor root for every in-process JavSP core import.

The Web process reaches the bundled core from several modules and routes.
They must agree on one normalised root: a relative ``JAVSP_VENDOR_DIR`` must
not leave a cwd-dependent ``sys.path`` entry, and repeated calls must not add
duplicate entries.  This module performs only that path setup.  It never
imports the core itself, so callers keep their lazy ``javsp.*`` imports.
"""
from __future__ import annotations

import os
import sys
from pathlib import Path

from .storage import BUNDLE_DIR


def vendor_root() -> Path:
    """Return the bundled core root, resolving a relative override once."""
    return Path(os.environ.get('JAVSP_VENDOR_DIR', BUNDLE_DIR / 'vendor' / 'JavSP')).resolve()


def _normalised(path: str) -> str:
    try:
        return os.path.normcase(os.path.realpath(path))
    except (OSError, ValueError):
        return os.path.normcase(os.path.abspath(path))


def ensure_vendor_path() -> Path:
    """Put the vendor root first on ``sys.path`` exactly once.

    Entries are compared by real path, so another spelling of the same folder
    is replaced by one canonical absolute entry at index 0 instead of adding a
    duplicate.  Returns the normalised root.
    """
    root = vendor_root()
    target = str(root)
    needle = _normalised(target)
    matches = [index for index, entry in enumerate(sys.path)
               if entry and _normalised(entry) == needle]
    if matches == [0] and sys.path[0] == target:
        return root
    if matches:
        matched = set(matches)
        sys.path[:] = [target, *(entry for index, entry in enumerate(sys.path)
                                if index not in matched)]
    else:
        sys.path.insert(0, target)
    return root


def core_file(*parts: str) -> Path:
    """Path to one file inside the vendor root, without registering a module."""
    return vendor_root().joinpath(*parts)