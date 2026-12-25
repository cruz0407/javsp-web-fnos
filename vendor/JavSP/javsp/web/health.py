"""Failure classification for scrape-channel health records.

This module deliberately contains no state and no scheduler.  The Web control
plane owns persistence and circuit breaking; the scrape worker only classifies
the exception it already has at the fetch boundary and emits the result.

Only evidence the existing crawlers actually produce is classified.  A page
that merely changes markup is ``invalid_response`` (the source is reachable),
never a channel failure.
"""
from __future__ import annotations

import re
 
import requests
import urllib3

from javsp.web.exceptions import (
    BrowserChallengeError,
    CredentialError,
    MovieDuplicateError,
    MovieNotFoundError,
    SiteBlocked,
    SitePermissionError,
    WebsiteError,
    WrongCodeError,
)

# Status vocabulary shared by the worker and the Web health page.
STATUS_TEXT = {
    'ok': '正常',
    'not_found': '可达但未收录',
    'invalid_response': '可达但内容异常',
    'duplicate': '可达但结果重复',
    'timeout': '超时',
    'dns_error': 'DNS 解析失败',
    'tls_error': 'TLS/证书校验失败',
    'network_error': '网络不可达',
    'http_error': 'HTTP 错误',
    'blocked': '被反爬拦截',
    'ip_banned': 'IP 被封禁（需换代理 IP）',
    'geo_blocked': '地区版权封锁（需换地区代理）',
    'challenge_required': '需人机验证（浏览器可过）',
    'client_rendered': '前端渲染，无法静态刮削',
    'source_defunct': '站点已失效或非番号库',
    'credential_error': '缺少登录/API 凭据',
    'other': '其他错误',
    'inconclusive': '未判定（探活预算不足）',
    'skipped': '已跳过',
    'unchecked': '未检查',
}

CHANNEL_FAILURES = frozenset({
    'timeout', 'dns_error', 'tls_error', 'network_error', 'http_error', 'blocked',
    'ip_banned', 'geo_blocked', 'challenge_required', 'client_rendered',
    'source_defunct', 'credential_error', 'other',
})
HEALTHY_STATUSES = frozenset({'ok', 'not_found', 'invalid_response', 'duplicate'})
# A probe that ran out of its own diagnostic budget proves nothing about the
# channel: it must neither trip nor clear the breaker nor count as healthy.
NEUTRAL_STATUSES = frozenset({'inconclusive'})
# These conclusions describe the site itself; retrying a scrape cannot repair
# them.  A probe may still succeed later (for example after a site rollback).
PERMANENT_UNUSABLE = frozenset({'client_rendered', 'source_defunct'})
UNUSABLE_STATUSES = frozenset({
    'ip_banned', 'geo_blocked', 'challenge_required', 'client_rendered',
    'source_defunct', 'credential_error',
})

STATUS_SEVERITY = {
    'ip_banned': 1, 'challenge_required': 2, 'credential_error': 2, 'inconclusive': 2,
    'other': 2,
    'blocked': 3, 'geo_blocked': 3, 'tls_error': 4, 'http_error': 4,
    'network_error': 5, 'dns_error': 6, 'timeout': 7,
    'invalid_response': 8, 'duplicate': 9, 'not_found': 10,
    'client_rendered': 11, 'source_defunct': 12, 'skipped': 13,
    'unchecked': 14, 'ok': 99,
}

_CODE_MISMATCH_RE = re.compile(r'Invalid\s+\w+\s+number', re.I)
_GEO_BLOCK_RE = re.compile(
    r'copyright restrictions|prohibited in the country|access to this site is prohibited|'
    r'your (?:internet|network) is located|'
    r'版權限制|版權限製|版权限制|版權地區|地區版權|地区版权|禁止了你的網路|'
    r'屏蔽了来自日本地区',
    re.I,
)
_IP_BAN_RE = re.compile(
    r'error\s*1005|has banned the autonomous system|you have been blocked|'
    r'your ip (?:address )?(?:has been|is) (?:blocked|banned)|'
    r'ip\s*(?:地址)?\s*(?:已被|被|遭)?\s*(?:封禁|封锁|封鎖|禁止)',
    re.I,
)
_CHALLENGE_RE = re.compile(
    r'just a moment\.\.\.|enable javascript and cookies to continue|cf_chl_opt|'
    r'cf-mitigated|正在进行安全验证|验证您不是自动程序|安全服务防护|'
    r'cloudflare\s*检测|cloudflare.*(?:challenge|验证)|'
    r'flaresolverr.*(?:挑战|验证)|站点挑战|人工验证',
    re.I,
)
_CLIENT_RENDERED_RE = re.compile(
    r'前端渲染|纯前端|client[- ]rendered|javascript.*(?:渲染|render)|空壳页|empty shell',
    re.I,
)
_SOURCE_DEFUNCT_RE = re.compile(
    r'站点已失效|站点已(?:停止服务|关停|关闭|下线)|已关站|不是番号库|非番号库|'
    r'域名(?:已)?(?:过期|失效)|domain (?:expired|parked)|'
    r'site (?:is )?(?:defunct|down|retired)',
    re.I,
)

# Explicitly classify only phrases that state the site condition.  "禁止访问"
# alone is intentionally absent: it also covers ordinary 403/503 pages.
_EVIDENCE_PATTERNS = (
    (_IP_BAN_RE, 'ip_banned'),
    (_GEO_BLOCK_RE, 'geo_blocked'),
    (_CHALLENGE_RE, 'challenge_required'),
    (_CLIENT_RENDERED_RE, 'client_rendered'),
    (_SOURCE_DEFUNCT_RE, 'source_defunct'),
)

_DNS_MARKERS = (
    'Name or service not known', 'nodename nor servname', 'getaddrinfo failed',
    'Temporary failure in name resolution', 'name or service not known',
)


def sanitize_reason(text, limit: int = 180) -> str:
    """Collapse an exception into one display line without URLs or credentials."""
    if not text:
        return ''
    value = str(text)
    value = re.sub(r'\b[a-zA-Z][a-zA-Z0-9+.-]*://\S+', '<url>', value)
    value = re.sub(r'''(?<!:)//[^\s'"<>]+''', '<url>', value)
    value = re.sub(r"""(?<![\w:])/(?!/)[^\s'"<>?]*\?[^\s'"<>]+""", '<url+query>', value)
    value = re.sub(
        r'(?i)\b([a-z0-9_-]*(?:token|secret|session|sess|passwd|password|auth|cookie|key|sig|signature|phpsessid)[a-z0-9_-]*)=[^&\s\'"<>]+',
        r'\1=<redacted>', value,
    )
    value = re.sub(r"(?i)\b(host|proxy|server)='[^']*'(?:\s*,\s*port=\d+)?", r'\1=<addr>', value)
    value = re.sub(r'(?<![\w.])(?:\d{1,3}\.){3}\d{1,3}(?::\d+)?(?![\w.])', '<ip>', value)
    value = re.sub(r'\s+', ' ', value).strip()
    return value[:limit]


def _response_text(response) -> str:
    if response is None:
        return ''
    try:
        return (response.text or '')[:8192]
    except Exception:  # noqa: BLE001 - a consumed stream must not break health logging
        return ''


def _response_markers(response) -> str:
    if response is None:
        return ''
    header = ''
    try:
        header = (response.headers.get('cf-mitigated') or '').strip().lower()
    except Exception:  # noqa: BLE001
        header = ''
    if not header:
        return _response_text(response)
    return f'cf-mitigated: {header}\n{_response_text(response)}'


def classify_response(response) -> str:
    """Classify a 403 response body: IP ban / challenge / geo block."""
    text = _response_markers(response)
    if not text.strip():
        return ''
    for pattern, status in _EVIDENCE_PATTERNS:
        if pattern.search(text):
            return status
    return ''


def classify_reason(reason='', status_code: int = 0, exception_type: str = '') -> str:
    """Map textual evidence (worker events, probe reasons) to a status."""
    text = str(reason or '')
    if _CODE_MISMATCH_RE.search(text):
        return 'not_found'
    for pattern, status in _EVIDENCE_PATTERNS:
        if pattern.search(text):
            return status
    if exception_type in {
        'Timeout', 'ConnectTimeout', 'ReadTimeout', 'ConnectionTimeout',
    } or isinstance(status_code, int) and status_code == 408:
        return 'timeout'
    if exception_type in {'SSLError'}:
        return 'tls_error'
    if exception_type in {'ProxyError'}:
        return 'network_error'
    if exception_type in {'ConnectionError', 'NewConnectionError', 'MaxRetryError'}:
        return 'dns_error' if any(marker.lower() in text.lower() for marker in _DNS_MARKERS) else 'network_error'
    if exception_type in {'ProtocolError', 'IncompleteRead'}:
        return 'network_error'
    if exception_type in {'HTTPError', 'WebsiteError'}:
        if status_code in (404, 410):
            return 'not_found'
        return 'http_error'
    if exception_type in {'MovieNotFoundError'}:
        return 'not_found'
    if exception_type in {'MovieDuplicateError'}:
        return 'duplicate'
    if exception_type in {'CredentialError'}:
        return 'credential_error'
    if exception_type in {'BrowserChallengeError'}:
        return 'challenge_required'
    if exception_type in {'SiteBlocked', 'SitePermissionError'}:
        return 'blocked'
    if exception_type in {'IndexError', 'KeyError', 'AttributeError', 'ValueError', 'TypeError'}:
        return 'invalid_response'
    if status_code in (404, 410):
        return 'not_found'
    if status_code in (401, 403):
        return 'blocked'
    if isinstance(status_code, int) and status_code >= 400:
        return 'http_error'
    return 'other'


def classify_exception(exc) -> str:
    """Classify an exception raised by a crawler's real ``parse_data``."""
    if exc is None:
        return 'other'
    reason = str(exc)
    response = getattr(exc, 'response', None)
    status_code = getattr(response, 'status_code', 0)
    status_code = status_code if isinstance(status_code, int) else 0

    # Explicit site-condition wording wins over generic exception classes.
    if _CODE_MISMATCH_RE.search(reason):
        return 'not_found'
    for pattern, status in _EVIDENCE_PATTERNS:
        if pattern.search(reason):
            return status

    if isinstance(exc, MovieNotFoundError):
        return 'not_found'
    if isinstance(exc, MovieDuplicateError):
        return 'duplicate'
    if isinstance(exc, CredentialError):
        return 'credential_error'
    if isinstance(exc, BrowserChallengeError):
        return 'challenge_required'
    if isinstance(exc, (SiteBlocked, SitePermissionError)):
        return 'blocked'
    if isinstance(exc, WrongCodeError):
        return 'invalid_response'
    if isinstance(exc, WebsiteError):
        return 'http_error'
    if isinstance(exc, requests.exceptions.HTTPError):
        if status_code == 403:
            by_body = classify_response(response)
            if by_body:
                return by_body
        if status_code in (404, 410):
            return 'not_found'
        if status_code in (401, 403):
            return 'blocked'
        return 'http_error' if status_code >= 400 else 'invalid_response'
    if isinstance(exc, (requests.exceptions.ReadTimeout, requests.exceptions.ConnectTimeout,
                        requests.exceptions.Timeout)):
        return 'timeout'
    if isinstance(exc, requests.exceptions.SSLError):
        return 'tls_error'
    if isinstance(exc, requests.exceptions.ProxyError):
        return 'network_error'
    if isinstance(exc, requests.exceptions.ConnectionError):
        chain = repr(exc)
        if any(marker.lower() in chain.lower() for marker in _DNS_MARKERS):
            return 'dns_error'
        return 'network_error'
    if isinstance(exc, requests.exceptions.RequestException):
        return 'network_error'
    if isinstance(exc, urllib3.exceptions.HTTPError):
        # A truncated body can escape requests' wrapper while reading content.
        return 'network_error'
    if isinstance(exc, Exception) and type(exc).__name__ == 'IncompleteRead':
        return 'network_error'
    if isinstance(exc, (IndexError, KeyError, AttributeError, ValueError, TypeError)):
        return 'invalid_response'
    return 'other'


def event_status(status='', reason='', health_status='') -> str:
    """Resolve one terminal worker event to a health status ('' = ignore)."""
    if status in {'running', 'retrying', 'start'}:
        return ''
    explicit = str(health_status or '').strip()
    if explicit:
        return explicit
    mapped = {
        'success': 'ok',
        'not_found': 'not_found',
        'duplicate': 'duplicate',
        'timeout': 'timeout',
        'skipped': 'skipped',
    }.get(str(status or ''))
    if mapped:
        return mapped
    if status in {'failed', 'error'}:
        return classify_reason(reason)
    return ''
