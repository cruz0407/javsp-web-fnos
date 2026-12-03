"""Direct HTTPS listener configuration; reverse-proxy TLS needs no app settings."""
from __future__ import annotations

import os
from pathlib import Path

CERT_ENV = "JAVSP_WEB_TLS_CERTFILE"
KEY_ENV = "JAVSP_WEB_TLS_KEYFILE"


def tls_enabled(environ=None) -> bool:
    environ = os.environ if environ is None else environ
    return bool(str(environ.get(CERT_ENV, "")).strip() and str(environ.get(KEY_ENV, "")).strip())


def tls_options(environ=None) -> dict[str, str]:
    """Return uvicorn TLS arguments, or {} for plain HTTP.

    Reverse-proxy TLS is the default deployment and leaves both variables unset.
    """
    environ = os.environ if environ is None else environ
    cert = str(environ.get(CERT_ENV, "")).strip()
    key = str(environ.get(KEY_ENV, "")).strip()
    if not cert and not key:
        return {}
    if not cert or not key:
        raise ValueError(f"{CERT_ENV} 与 {KEY_ENV} 必须同时设置")
    for label, value in ((CERT_ENV, cert), (KEY_ENV, key)):
        if not Path(value).is_file():
            raise ValueError(f"{label} 指向的文件不存在：{value}")
    return {"ssl_certfile": cert, "ssl_keyfile": key}


def internal_scheme(environ=None) -> str:
    """Scheme used for loopback self-calls made by the web process itself."""
    return "https" if tls_enabled(environ) else "http"
