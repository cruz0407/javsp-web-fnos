"""Resolve a film to its exact or uniquely identifiable fnOS playback page."""
from __future__ import annotations

import os
import posixpath
import re
from pathlib import Path
from urllib.parse import urlsplit

from ..scrape_status import VIDEO_EXTENSIONS
from .config import load_settings, to_host_path
from .database import DatabaseError, connect


class PlaybackUnavailable(Exception):
    """A user-readable lookup failure that exposes no configuration values."""


def _playable_paths(task, path_map):
    output = (task.get('progress') or {}).get('output') or {}
    organized = (task.get('file_organizer') or {}).get('organized_files') or []
    inputs = task.get('input_files') or []
    source = str(task.get('input_directory') or '').replace('\\', '/').rstrip('/')

    def host_path(value):
        path = str(value or '').replace('\\', '/')
        if not path or not (path.startswith('/') or re.match(r'^[A-Za-z]:/', path)):
            return ''
        return posixpath.normpath(to_host_path(posixpath.normpath(path), path_map))

    def map_files(files):
        return {path for file in files if (path := host_path(file))}

    if organized:
        paths = map_files(organized)
        return paths, {posixpath.dirname(path) for path in paths}
    is_video = posixpath.splitext(source)[1].lower() in VIDEO_EXTENSIONS
    paths = map_files(inputs or ([source] if is_video else []))
    if folder := host_path(output.get('save_dir')):
        # An older record can have an output directory but only pre-move file paths.
        return {path for path in paths if posixpath.dirname(path) == folder}, {folder}
    if paths:
        return paths, {posixpath.dirname(path) for path in paths}
    return paths, {folder} if not is_video and (folder := host_path(source)) else set()


def _unique_match(candidates):
    items = iter(candidates)
    first = next(items, None)
    if first is None:
        return None
    if next(items, None) is not None:
        raise PlaybackUnavailable('飞牛影视找到多个匹配条目，无法确定播放入口。')
    guid = first['guid']
    if not isinstance(guid, str) or not re.fullmatch(r'[0-9a-fA-F]{32}|[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}', guid):
        raise PlaybackUnavailable('飞牛影视匹配条目缺少有效的播放标识。')
    return first


def _find_guid(db, paths, folders, metadata):
    playable = "SELECT guid, path, title FROM item WHERE type IN ('Movie', 'Episode')"
    if paths:
        placeholders = ','.join('?' for _ in paths)
        rows = db.execute(f'{playable} AND path IN ({placeholders}) LIMIT 2', tuple(paths))
        if match := _unique_match(rows):
            return match

    identifier = str(metadata.get('dvdid') or '').strip()
    parts = re.split(r'[-_ ]+', identifier) if identifier else []
    code = re.compile(r'(?<![a-z0-9])' + r'[-_ ]?'.join(map(re.escape, parts)) + r'(?![a-z0-9])', re.I) if parts else None
    title = ' '.join(str(metadata.get('title') or '').split()).casefold()
    if not (code or title):
        return None

    def matches():
        for folder in folders:
            prefix = folder.rstrip('/') + '/'
            # The adjacent ASCII character after '/' is '0', bounding the prefix range.
            upper = prefix[:-1] + '0'
            for row in db.execute(f'{playable} AND path >= ? AND path < ?', (prefix, upper)):
                parent, filename = posixpath.split(row['path'])
                if parent != folder or not filename:
                    continue
                item_title = str(row['title'] or '')
                if (title and ' '.join(item_title.split()).casefold() == title) or (
                    code and (code.search(posixpath.splitext(filename)[0]) or code.search(item_title))
                ):
                    yield row

    return _unique_match(matches())


def _web_origin(request_host):
    configured = os.environ.get('JAVSP_FNOS_WEB_URL', '').strip()
    value = configured or f'http://{request_host}'
    try:
        url = urlsplit(value)
        if (url.scheme in ('http', 'https') and url.path in ('', '/')
                and not re.search(r'[\s?#]', value)
                and re.fullmatch(r'(?:[A-Za-z0-9.-]+|\[[0-9A-Fa-f:.]+\])(?::[0-9]+)?', url.netloc)
                and url.port != 0):
            if configured:
                return f'{url.scheme}://{url.netloc}'
            host = url.netloc.split(']', 1)[0] + ']' if url.netloc.startswith('[') else url.hostname
            return f'http://{host}:5666'
    except ValueError:
        pass
    raise PlaybackUnavailable('请检查 JAVSP_FNOS_WEB_URL 或请求的 Host，飞牛影视需要有效的 HTTP(S) 地址。')


def playback_link(task: dict, request_host: str) -> dict[str, str]:
    settings = load_settings()
    paths, folders = _playable_paths(task, settings.path_map)
    if not (paths or folders):
        raise PlaybackUnavailable('缺少可用于查找飞牛影视的影片路径。')
    if not Path(settings.trim_db).is_file():
        raise PlaybackUnavailable(
            f'飞牛影视数据库不存在：{settings.trim_db}。'
            '请确认容器已将 /usr/local/apps/@appdata/trim.media/database 挂载到 /trim/db。'
        )
    metadata = (task.get('progress') or {}).get('metadata') or {}
    try:
        with connect(settings.trim_db) as db:
            db.execute('BEGIN')
            match = _find_guid(db, paths, folders, metadata)
    except DatabaseError:
        raise PlaybackUnavailable('无法读取飞牛影视数据库，请检查飞牛同步设置和数据库挂载。') from None
    if not match:
        raise PlaybackUnavailable('未在飞牛影视中找到对应影片，请检查路径映射及扫描状态。')
    link = {'name': '飞牛影视', 'url': f'{_web_origin(request_host)}/v/video/{match["guid"]}'}
    if item := ' '.join(str(match['title'] or '').split()):
        link['item'] = item
    return link
