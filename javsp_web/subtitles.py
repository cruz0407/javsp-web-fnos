from pathlib import Path
import re
import sqlite3
from urllib.parse import unquote, urljoin, urlsplit

import requests
from lxml.html import fromstring

_SEARCH_URL = 'https://api-shoulei-ssl.xunlei.com/oracle/subtitle'
_CAT_ROOT = 'https://www.subtitlecat.com/'
_SUBTITLE_EXTENSIONS = {'.srt', '.ass', '.ssa', '.vtt', '.sub', '.idx'}
_SYNC_EXTENSIONS = ('.srt', '.ass')
_PART = re.compile(r'(?:[\W_]|^)(?:cd|disc|disk|part|pt)[\W_]*\d|[（(][上下][）)]', re.I)
_SRT_TIMING = re.compile(r'^\d{2}:\d{2}:\d{2},\d{3}\s+-->\s+\d{2}:\d{2}:\d{2},\d{3}', re.M)
_ASS_DIALOGUE = re.compile(r'^Dialogue:\s*\d+,\d+:\d{2}:\d{2}\.\d{2},\d+:\d{2}:\d{2}\.\d{2},', re.M | re.I)


def _search_identifier(identifier):
    return re.sub(r'^([A-Z]{2,12})(\d{2,8})$', r'\1-\2', identifier.strip().upper())


def _search(identifier):
    response = requests.get(_SEARCH_URL, params={'gcid': '', 'cid': '', 'name': identifier}, timeout=8)
    response.raise_for_status()
    result = response.json()['data']
    return result.get('list', []) if isinstance(result, dict) else result or []


def _download(url, extension):
    limit = 2 * 1024 * 1024
    content = bytearray()
    with requests.get(url, timeout=8, stream=True, allow_redirects=False) as response:
        if response.status_code != 200:
            raise ValueError(f'字幕文件 HTTP {response.status_code}')
        for chunk in response.iter_content(65536):
            content.extend(chunk)
            if len(content) > limit:
                raise ValueError('字幕文件过大')
    encodings = ('utf-16',) if content.startswith((b'\xff\xfe', b'\xfe\xff')) else ('utf-8-sig', 'gb18030', 'big5')
    for encoding in encodings:
        try:
            text = content.decode(encoding)
        except UnicodeDecodeError:
            continue
        text = text.replace('\r\n', '\n').replace('\r', '\n')
        if re.search(r'[\uFFFD\x00-\x08\x0b\x0c\x0e-\x1f\x7f-\x9f]|[ÃÂ][\u0080-\u00bf]|\?{3,}', text):
            raise ValueError('字幕内容含疑似乱码')
        if extension == '.srt' and _SRT_TIMING.search(text):
            return text
        if extension == '.ass' and '[events]' in text.lower() and _ASS_DIALOGUE.search(text):
            return text
    raise ValueError(f'字幕文件不是有效的 {extension[1:].upper()}')


def _cat_links(url, params=None):
    response = requests.get(url, params=params, timeout=8, allow_redirects=False)
    if response.status_code != 200:
        raise ValueError(f'Subtitle Cat HTTP {response.status_code}')
    return fromstring(response.content).xpath('//a/@href') if response.content.strip() else []


def _cat_candidates(identifier, trace=None):
    pattern = re.compile(r'(?<![a-z0-9])' + re.escape(identifier) + r'(?![a-z0-9])', re.I)

    def matching_links(links, suffix):
        for href in links:
            url = urljoin(_CAT_ROOT, href)
            parsed = urlsplit(url)
            path = unquote(parsed.path)
            if ((parsed.scheme, parsed.netloc) == ('https', 'www.subtitlecat.com')
                    and re.fullmatch(r'/subs/\d+/[^/]+\.' + suffix, path, re.I)
                    and pattern.search(Path(path).name) and not _PART.search(Path(path).name)):
                yield url

    pages = {}
    for endpoint, params in (
        ('', {'search': identifier}),
        ('', {'search': identifier.lower()}),
        ('', {'search': identifier, 'show': 1000}),
        ('index.php', {'search': identifier}),
    ):
        label = f'{endpoint or "/"} {params}'
        try:
            pages = dict.fromkeys(matching_links(_cat_links(_CAT_ROOT + endpoint, params), 'html'))
        except (ValueError, requests.RequestException) as exc:
            if trace is not None:
                trace.append(f'字幕查询 {identifier} Subtitle Cat {label} 失败（{type(exc).__name__}）')
            raise
        if trace is not None:
            trace.append(f'字幕查询 {identifier} Subtitle Cat {label} 命中 {len(pages)} 个详情页')
        if pages:
            break
    seen = set()
    for page in list(pages)[:5]:
        try:
            links = _cat_links(page)
        except (ValueError, requests.RequestException) as exc:
            if trace is not None:
                detail = str(exc) if type(exc) is ValueError else type(exc).__name__
                trace.append(f'字幕查询 {identifier} Subtitle Cat {urlsplit(page).path} 失败（{detail}）')
            continue
        candidates = [url for url in matching_links(links, 'srt')
                      if re.search(r'-zh-(?:cn|tw)\.srt$', urlsplit(url).path, re.I) and url not in seen]
        if trace is not None:
            trace.append(f'字幕查询 {identifier} Subtitle Cat {urlsplit(page).path} 找到 {len(set(candidates))} 个中文链接')
        for url in dict.fromkeys(candidates):
            seen.add(url)
            yield url, '.srt', False


def _source_candidates(identifier, messages, trace=None):
    def xunlei_candidates():
        results = _search(identifier)
        candidates = _candidates(identifier, results)
        if trace is not None:
            trace.append(f'字幕查询 {identifier} 迅雷返回 {len(results)} 条，筛选后 {len(candidates)} 条')
        return candidates

    for name, search in (('迅雷', xunlei_candidates),
                         ('Subtitle Cat', lambda: _cat_candidates(identifier, trace))):
        try:
            for candidate in search():
                yield name, candidate
        except (ValueError, KeyError, requests.RequestException) as exc:
            messages.append(f'字幕源查询失败：{identifier} {name}（{type(exc).__name__}）')


def _looks_chinese(text, extension):
    if extension == '.ass':
        lines = (line.split(',', 9)[-1] for line in text.splitlines()
                 if _ASS_DIALOGUE.match(line) and line.count(',') >= 9)
        dialogue = '\n'.join(lines)
    else:
        dialogue = '\n'.join(line for line in text.splitlines() if not _SRT_TIMING.match(line))
    dialogue = re.sub(r'<[^>]*>|\{[^}]*\}', '', dialogue)
    han_count = len(re.findall(r'[\u3400-\u9fff]', dialogue))
    foreign_count = len(re.findall(r'[\u3041-\u309f\u30a1-\u30fa\uff66-\uff9f\uac00-\ud7af]', dialogue))
    # Chinese tracks can retain Japanese names or signs in otherwise Chinese dialogue.
    return han_count >= 12 and foreign_count * 20 <= han_count


def _candidates(identifier, candidates):
    parts = re.split(r'[-_ ]+', identifier)
    pattern = re.compile(r'(?<![a-z0-9])' + r'[-_ ]*'.join(map(re.escape, parts)) + r'(?![a-z0-9])', re.I)
    matches = {}
    for item in candidates:
        name = str(item.get('name') or item.get('filename') or '')
        if not pattern.search(name) or _PART.search(name):
            continue
        languages = {str(language).strip().casefold() for language in item.get('languages') or []} - {''}
        chinese = {'简体', '繁体', '中文', '简体中文', '繁体中文', 'zh', 'zh-cn', 'zh-tw', 'zh-hans', 'zh-hant'}
        tagged = bool(re.search(
            r'(?:^|[._ -])(?:zh(?:[-_](?:cn|tw|hk|hans|hant))?|chs|cht)$', Path(name).stem, re.I
        ))
        known_chinese = bool(languages.intersection(chinese)) or (not languages and tagged)
        if not known_chinese and (languages or re.search(
            r'(?:^|[._ -])(?:ja|jpn|jp|en|eng|ko|kor|demo)(?:[._ -]|$)', Path(name).stem, re.I
        )):
            continue
        url = str(item.get('url') or item.get('link') or item.get('download_url') or '').strip()
        parsed = urlsplit(url)
        extension = str(item.get('ext') or Path(name).suffix or Path(parsed.path).suffix)
        extension = '.' + extension.lower().lstrip('.')
        if extension in _SYNC_EXTENSIONS and parsed.scheme == 'https' and parsed.netloc == 'subtitle.v.geilijiasu.com':
            key = (url, extension)
            matches[key] = matches.get(key, False) or known_chinese
    ordered = sorted(matches, key=lambda item: (item[1] != '.ass', not matches[item]))
    return [(url, extension, not matches[url, extension]) for url, extension in ordered]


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
    pairs = [(video, subtitle) for video in videos if video.suffix.lower() != '.strm' and video.is_file()
             for extension in _SYNC_EXTENSIONS if (subtitle := video.with_suffix(extension)).is_file()]
    if not pairs:
        return 0
    with TrimDB(settings.trim_db, settings.trim_img_dir, backup=settings.backup_db, path_map=settings.path_map) as db:
        return db.register_subtitles(pairs)


def sync_subtitles(movies, *, staging=None, diagnostics=False):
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
        try:
            stem = video.stem.casefold()
            if any(p.is_file() and p.suffix.lower() in _SUBTITLE_EXTENSIONS and
                   (p.stem.casefold() == stem or p.stem.casefold().startswith(stem + '.'))
                   for p in video.parent.iterdir()):
                messages.append(f'字幕跳过：{video.name} 已有外挂字幕')
                if any(video.with_suffix(ext).is_file() for ext in _SYNC_EXTENSIONS):
                    videos.append(video)
                continue
            identifier = _search_identifier(identifier)
            found = False
            for provider, (url, extension, inspect_language) in _source_candidates(identifier, messages, messages if diagnostics else None):
                found = True
                try:
                    text = _download(url, extension)
                except (ValueError, requests.RequestException) as exc:
                    messages.append(f'字幕候选已跳过：{identifier} {extension}（{exc}）')
                    continue
                if inspect_language and not _looks_chinese(text, extension):
                    messages.append(f'字幕候选已跳过：{identifier} {extension}（对白无法确认为中文）')
                    continue
                break
            else:
                messages.append(f'字幕下载失败：{identifier} 所有候选均无法下载或校验' if found else
                                f'字幕跳过：{identifier} 没有匹配的中文 SRT 或 ASS')
                continue
            destination = video.with_suffix(extension)
            if staging is not None:
                destination = Path(staging) / destination.name
            with destination.open('x', encoding='utf-8', newline='\n') as output:
                output.write(text)
            videos.append(video)
            messages.append(f'字幕已下载：{destination.name}（{provider}）')
        except (OSError, ValueError, TypeError, KeyError, requests.RequestException) as exc:
            messages.append(f'字幕下载失败：{video.name}（{type(exc).__name__}）')
    if videos and staging is None:
        messages.append(refresh_fnos_subtitles(videos))
    return messages


def publish_subtitles(staging, files):
    if len(files) != 1:
        return
    video = Path(files[0])
    for source in Path(staging).iterdir():
        if source.suffix not in _SYNC_EXTENSIONS:
            continue
        content = source.read_bytes()
        try:
            with video.with_suffix(source.suffix).open('xb') as output:
                output.write(content)
        except FileExistsError:
            continue


def refresh_fnos_subtitles(videos=None):
    try:
        count = _refresh(videos) if videos is not None else _refresh()
    except (OSError, RuntimeError, sqlite3.Error) as exc:
        return f'飞牛字幕刷新失败：{exc}'
    if count is None:
        return '飞牛字幕同步已关闭'
    return f'飞牛字幕已登记 {count} 条' if count else '飞牛字幕没有新增登记（已登记、无同名 SRT/ASS 或影片未入库）'
