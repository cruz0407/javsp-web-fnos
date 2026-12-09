"""Finite per-operation budgets shared by crawler requests and translators."""
from contextlib import contextmanager
import threading
import time

import requests

_state = threading.local()
DEFAULT_TIMEOUT = 30.0
MAX_RESPONSE_BYTES = 16 * 1024 * 1024


@contextmanager
def network_deadline(seconds):
    previous = getattr(_state, 'deadline', None)
    deadline = time.monotonic() + max(0.0, float(seconds))
    _state.deadline = min(previous, deadline) if previous is not None else deadline
    try:
        check_deadline()
        yield
    finally:
        _state.deadline = previous


def remaining_seconds(default=DEFAULT_TIMEOUT):
    deadline = getattr(_state, 'deadline', None)
    remaining = float(default) if deadline is None else min(float(default), deadline - time.monotonic())
    if remaining <= 0:
        raise requests.Timeout('Network operation deadline exceeded')
    return remaining


def check_deadline():
    remaining_seconds()


def request_timeout(configured=DEFAULT_TIMEOUT):
    if isinstance(configured, tuple):
        connect, read = configured
    else:
        connect = read = float(configured)
    remaining = remaining_seconds(max(float(connect), float(read)))
    return (min(float(connect), 10.0, remaining), min(float(read), remaining))


def deadline_sleep(seconds):
    remaining = remaining_seconds()
    if seconds >= remaining:
        raise requests.Timeout('Network operation deadline exceeded during retry backoff')
    time.sleep(seconds)
    check_deadline()


def response_chunks(response, max_bytes=MAX_RESPONSE_BYTES):
    """Read available data so a slowly trickling body cannot hide the deadline."""
    size = 0
    raw = response.raw
    read1 = getattr(raw, 'read1', None)
    if callable(read1):
        def chunks():
            while True:
                check_deadline()
                # urllib3 decodes content encodings; BytesIO is useful for offline callers.
                if hasattr(raw, 'decode_content'):
                    chunk = read1(64 * 1024, decode_content=True)
                else:
                    chunk = read1(64 * 1024)
                if not chunk:
                    break
                yield chunk
        iterator = chunks()
    else:
        iterator = response.iter_content(chunk_size=1024)
    for chunk in iterator:
        check_deadline()
        if chunk:
            size += len(chunk)
            if size > max_bytes:
                raise ValueError('Response exceeds maximum allowed size')
            yield chunk
    check_deadline()


def bounded_request(method, url, *, timeout=DEFAULT_TIMEOUT, max_bytes=MAX_RESPONSE_BYTES, **kwargs):
    """Return a normal buffered Response after bounded streaming and cleanup."""
    with network_deadline(remaining_seconds(timeout if not isinstance(timeout, tuple) else max(timeout))):
        response = method(url, timeout=request_timeout(timeout), stream=True, **kwargs)
        try:
            response._content = b''.join(response_chunks(response, max_bytes))
            response._content_consumed = True
            return response
        finally:
            response.close()
