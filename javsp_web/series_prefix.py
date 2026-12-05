"""Derive the series displayed by the web UI from a film identifier.

The user rule is the leading run of Latin letters: ``CJOD-522`` belongs to
``CJOD`` and ``CJODE-001`` belongs to ``CJODE``.  Digits and separators stop
the run, lowercase is normalized, and identifiers without a leading letter
have no series.  NFO/Emby series names stay untouched metadata; this module is
only the display/grouping rule.
"""
from __future__ import annotations

import re

_LEADING_LETTERS = re.compile(r'[A-Za-z]+')


def series_prefix(identifier: object) -> str:
    """Return the uppercase leading letters of *identifier*, or ``''``."""
    match = _LEADING_LETTERS.match(str(identifier or '').strip())
    return match.group(0).upper() if match else ''
