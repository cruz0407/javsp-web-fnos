"""Machine-readable progress events for non-interactive integrations."""

from __future__ import annotations

import json
import os
import sys
import threading
import time
from contextlib import contextmanager


EVENT_PREFIX = "JAVSP_PROGRESS "
_output_lock = threading.Lock()
_event_context = threading.local()


class EventScope:
    """Stop a crawler round's worker events at its deadline or explicit closure.

    The shared lock also protects result publication, so a timed out parser can
    keep running privately without publishing into a later processing stage.
    """
    def __init__(self, deadline):
        self.deadline = deadline
        self.lock = threading.RLock()
        self.active = True

    def accepting(self):
        return self.active and time.monotonic() < self.deadline

    def close(self):
        with self.lock:
            self.active = False

    @contextmanager
    def bind(self):
        previous = getattr(_event_context, 'scope', None)
        _event_context.scope = self
        try:
            yield
        finally:
            _event_context.scope = previous


def enabled() -> bool:
    """Return whether the caller requested Web/control-plane progress output."""
    return os.environ.get("JAVSP_PROGRESS", "").strip().lower() in {"1", "true", "yes", "on"}


def emit(stage: str, **payload: object) -> None:
    """Write one newline-delimited event without affecting normal CLI output."""
    if not enabled():
        return
    scope = getattr(_event_context, 'scope', None)
    # Keep the scope lock through output: close() waits for any already accepted
    # event and prevents later worker output, including events emitted by parsers.
    with scope.lock if scope is not None else _output_lock:
        if scope is not None and not scope.accepting():
            return
        line = EVENT_PREFIX + json.dumps({"stage": stage, **payload}, ensure_ascii=False, separators=(",", ":")) + "\n"
        if scope is None:
            sys.stdout.write(line)
            sys.stdout.flush()
        else:
            with _output_lock:
                sys.stdout.write(line)
                sys.stdout.flush()
