import hashlib
import os
from pathlib import Path
import re
import secrets
import time
from urllib.parse import quote, urlsplit

import requests

_SEARCH_URL = 'https://api-shoulei-ssl.xunlei.com/oracle/subtitle'
_SUBTITLE_EXTENSIONS = {'.srt', '.ass', '.ssa', '.vtt', '.sub', '.idx'}
_PART = re.compile(r'(?:[\W_]|^)(?:cd|disc|disk|part|pt)[\W_]*\d|[（(][上下][）)]', re.I)
_SRT_TIMING = re.compile(r'^\d{2}:\d{2}:\d{2},\d{3}\s+-->\s+\d{2}:\d{2}:\d{2},\d{3}', re.M)


def _search(identifier):
    response = requests.get(_SEARCH_URL, params={'gcid': '', 'cid': '', 'name': identifier}, timeout=8)
    response.raise_for_status()
    result = response.json()['data']
    return result.get('list', []) if isinstance(result, dict) else result or []


def _download(url):
    limit = 2 * 1024 * 1024
    content = bytearray()
    with requests.get(url, timeout=8, stream=True, allow_redirects=False) as response:
        if response.status_code != 200:
            raise ValueError(f'字幕文件 HTTP {response.status_code}')
        for chunk in response.iter_content(65536):
            content.extend(chunk)
            if len(content) > limit:
                raise ValueError('字幕文件过大')
    for encoding in ('utf-8-sig', 'gb18030', 'big5'):
        try:
            text = content.decode(encoding)
        except UnicodeDecodeError:
            continue
        text = text.replace('\r\n', '\n').replace('\r', '\n')
        if _SRT_TIMING.search(text):
            return text
    raise ValueError('字幕文件不是有效的 SRT')


def _candidate_url(identifier, candidates):
    parts = re.split(r'[-_ ]+', identifier)
    pattern = re.compile(r'(?<![a-z0-9])' + r'[-_ ]*'.join(map(re.escape, parts)) + r'(?![a-z0-9])', re.I)
    matches = {}
    for item in candidates:
        name = str(item.get('name') or item.get('filename') or '')
        if not pattern.search(name) or _PART.search(name):
            continue
        if not any(language in {'简体', '繁体', '中文', '简体中文', '繁体中文'} for language in item.get('languages') or []):
            continue
        url = str(item.get('url') or item.get('link') or item.get('download_url') or '').strip()
        parsed = urlsplit(url)
        extension = str(item.get('ext') or Path(name).suffix or Path(parsed.path).suffix)
        if extension.lower().lstrip('.') == 'srt' and parsed.scheme == 'https' and parsed.netloc == 'subtitle.v.geilijiasu.com':
            matches[url] = None
    return next(iter(matches)) if len(matches) == 1 else None


def _refresh():
    base = os.getenv('JAVSP_FNOS_SUBTITLE_URL', '').rstrip('/')
    token = os.getenv('JAVSP_FNOS_SUBTITLE_TOKEN', '')
    library = os.getenv('JAVSP_FNOS_SUBTITLE_LIBRARY', '')
    if not all((base, token, library)):
        raise ValueError('请配置飞牛字幕刷新地址、管理员 Token 和媒体库 GUID')
    # Native Feiniu media API request signing, as used by nas-tools' Feiniu client.
    def request(method, route):
        path = '/api/v1' + route
        nonce = str(secrets.randbelow(900000) + 100000)
        timestamp = str(time.time_ns() // 1_000_000)
        signature = hashlib.md5('_'.join((
            'NDzZTVxnRKP8Z0jXg1VAMonaG8akvh', '/v' + path, nonce, timestamp,
            hashlib.md5(b'').hexdigest(), '16CCEB3D-AB42-077D-36A1-F355324E4237',
        )).encode()).hexdigest()
        headers = {'Authorization': token, 'authx': f'nonce={nonce}&timestamp={timestamp}&sign={signature}'}
        if method == 'POST':
            headers['Content-Type'] = 'application/json'
        response = requests.request(method, base + path, headers=headers, timeout=8, allow_redirects=False)
        if response.status_code != 200:
            raise ValueError(f'飞牛接口 HTTP {response.status_code}')
        code = response.json().get('code')
        if code != 0:
            raise ValueError(f'飞牛接口返回错误码 {code}')

    request('GET', '/task/running')
    request('POST', '/mdb/scan/' + quote(library, safe=''))


def sync_subtitles(movies):
    messages = []
    refresh = False
    for identifier, files in movies:
        if not identifier or len(files) != 1:
            messages.append(f'字幕跳过：{identifier} 缺少番号或为分 P 视频')
            continue
        video = Path(files[0])
        if video.suffix.lower() == '.strm' or _PART.search(video.stem) or not video.is_file():
            messages.append(f'字幕跳过：{video.name} 不是可匹配的本地单文件视频')
            continue
        destination = video.with_suffix('.srt')
        try:
            stem = video.stem.casefold()
            if any(p.is_file() and p.suffix.lower() in _SUBTITLE_EXTENSIONS and
                   (p.stem.casefold() == stem or p.stem.casefold().startswith(stem + '.'))
                   for p in video.parent.iterdir()):
                refresh |= destination.is_file()
                messages.append(f'字幕跳过：{video.name} 已有外挂字幕')
                continue
            url = _candidate_url(identifier, _search(identifier))
            if url is None:
                messages.append(f'字幕跳过：{identifier} 没有唯一匹配的中文 SRT')
                continue
            text = _download(url)
            with destination.open('x', encoding='utf-8', newline='\n') as output:
                output.write(text)
            refresh = True
            messages.append(f'字幕已下载：{destination.name}')
        except (OSError, ValueError, TypeError, KeyError, requests.RequestException) as exc:
            messages.append(f'字幕下载失败：{video.name}（{type(exc).__name__}）')
    if refresh:
        messages.append(refresh_fnos_subtitles())
    return messages


def refresh_fnos_subtitles():
    try:
        _refresh()
    except (ValueError, requests.RequestException) as exc:
        return '飞牛字幕刷新失败：' + (str(exc) if type(exc) is ValueError else type(exc).__name__)
    return '飞牛已接受媒体库刷新请求'
