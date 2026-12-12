from __future__ import annotations

import os
from datetime import datetime, timezone

try:
    from zoneinfo import ZoneInfo, ZoneInfoNotFoundError
except ImportError:  # Python 3.8 packaged builds
    from backports.zoneinfo import ZoneInfo, ZoneInfoNotFoundError


DEFAULT_TIMEZONE = "Asia/Shanghai"


def timezone_name() -> str:
    return os.environ.get("JAVSP_WEB_TIMEZONE", DEFAULT_TIMEZONE).strip() or DEFAULT_TIMEZONE


def local_now() -> datetime:
    try:
        zone = ZoneInfo(timezone_name())
    except ZoneInfoNotFoundError:
        zone = ZoneInfo(DEFAULT_TIMEZONE)
    return datetime.now(zone)


def now_iso() -> str:
    return local_now().isoformat()


def timestamp(value) -> float | None:
    """Epoch seconds for an ISO timestamp, or None when it is absent or unusable."""
    text = str(value or "").strip()
    if not text:
        return None
    try:
        parsed = datetime.fromisoformat(text.replace("Z", "+00:00"))
    except ValueError:
        return None
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=timezone.utc)
    return parsed.timestamp()
