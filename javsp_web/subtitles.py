from pathlib import Path
import re
import sqlite3
from urllib.parse import urlsplit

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


def local_subtitles(task):
    organizer = task.get('file_organizer') or {}
    files = organizer.get('organized_files') or task.get('input_files') or [task.get('input_directory')]
    names = set()
    for file in filter(None, files):
        video = Path(file)
        stem = video.stem.casefold()
        try:
            for entry in video.parent.iterdir():
                if entry.suffix.lower() in _SUBTITLE_EXTENSIONS and (
                    entry.stem.casefold() == stem or entry.stem.casefold().startswith(stem + '.')
                ) and entry.is_file():
                    names.add(entry.name)
        except OSError:
            continue
    return sorted(names, key=str.casefold)


def _refresh(videos=None):
    from .fnos_bridge.manager import manager
    from .fnos_bridge.trimdb import TrimDB
    from .scrape_status import VIDEO_EXTENSIONS, internal_media_path

    settings = manager.settings()
    if not settings.sync_subtitles:
        return None
    if videos is None:
        videos = (video for root in settings.media_dirs for video in Path(root).rglob('*')
                  if video.suffix.lower() in VIDEO_EXTENSIONS and not internal_media_path(video))
    pairs = [(video, video.with_suffix('.srt')) for video in videos
             if video.suffix.lower() != '.strm' and video.with_suffix('.srt').is_file() and video.is_file()]
    if not pairs:
        return 0
    with TrimDB(settings.trim_db, settings.trim_img_dir, backup=settings.backup_db, path_map=settings.path_map) as db:
        return db.register_subtitles(pairs)


def sync_subtitles(movies):
    messages = []
    videos = []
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
                messages.append(f'字幕跳过：{video.name} 已有外挂字幕')
                if destination.is_file():
                    videos.append(video)
                continue
            url = _candidate_url(identifier, _search(identifier))
            if url is None:
                messages.append(f'字幕跳过：{identifier} 没有唯一匹配的中文 SRT')
                continue
            text = _download(url)
            with destination.open('x', encoding='utf-8', newline='\n') as output:
                output.write(text)
            videos.append(video)
            messages.append(f'字幕已下载：{destination.name}')
        except (OSError, ValueError, TypeError, KeyError, requests.RequestException) as exc:
            messages.append(f'字幕下载失败：{video.name}（{type(exc).__name__}）')
    if videos:
        messages.append(refresh_fnos_subtitles(videos))
    return messages


def refresh_fnos_subtitles(videos=None):
    try:
        count = _refresh(videos) if videos is not None else _refresh()
    except (OSError, RuntimeError, sqlite3.Error) as exc:
        return f'飞牛字幕刷新失败：{exc}'
    if count is None:
        return '飞牛字幕同步已关闭'
    return f'飞牛字幕已登记 {count} 条' if count else '飞牛字幕没有新增登记（已登记、无同名 SRT 或影片未入库）'
