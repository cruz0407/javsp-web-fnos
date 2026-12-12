"""Run an isolated Uvicorn preview with original geometric artwork and synthetic tasks."""
import argparse
import json
import os
import sqlite3
from pathlib import Path
import sys
import tempfile
from contextlib import closing
from datetime import datetime, timedelta
from xml.etree.ElementTree import Element, SubElement, ElementTree
from urllib.parse import parse_qs, urlsplit

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

FILMS = (
    ('午夜信号', '林遥', 2026, '#191b3f', '#ad81d9'),
    ('海岸放映室', '纪舟', 2025, '#0b3a40', '#6bc2a5'),
    ('纸上月球', '林遥', 2024, '#422e4f', '#ecac83'),
    ('漫游北方', '沈霁', 2026, '#243159', '#77aadd'),
    ('风穿过车站', '纪舟', 2025, '#382449', '#d783b6'),
    ('落日观测站', '沈霁', 2023, '#413139', '#f3a65b'),
    ('第七片海', '林遥', 2024, '#143e4d', '#7bcfdf'),
    ('无人电台', '纪舟', 2023, '#3c2747', '#d8a5db'),
    ('群山来信', '沈霁', 2025, '#233849', '#a7caa2'),
    ('蓝色航线', '林遥', 2026, '#252747', '#92acff'),
    ('归途坐标', '余晖', 2025, '#163f3a', '#81cf9a'),
    ('碎片日记：我们沿着旧海岸去寻找一封没有寄出的信', '余晖', 2024, '#483150', '#eb91aa'),
    ('候鸟图谱', '沈霁', 2025, '#2c3154', '#8cbee3'),
    ('远山回声', '纪舟', 2024, '#57423a', '#cab886'),
)

PREVIEW_FILMS = 60
# The number prefix is the series. The first group spans more than a page and
# film 3 uses the similar CJODE prefix; their NFO series names stay identical
# so the UI must show the user rule, not the stored NFO name.
SERIES_FILMS = frozenset((2, 5, 8, 11, 14, 17, 20, 23, 26, 29, 32, 35, 38, 41, 44))


def preview_dvdid(number):
    if number == 2:
        return 'CJOD-522'
    if number == 3:
        return 'CJODE-003'
    if number == 21:
        return 'OFJE-021'
    if number == 23:
        return 'DEMO-023'
    return f'CJOD-{number:03}' if number in SERIES_FILMS else f'DEMO-{number:03}'


_SHORT_TITLES = ('长街', '云图', '候潮', '渡口', '深蓝', '南窗', '飞鸟')
_LONG_TITLES = ('在无人知晓的海边读完一封寄往远方的旧信', '沿着山路走到天亮之前最后一盏亮着的灯下')


def preview_films():
    yield from FILMS
    for index in range(PREVIEW_FILMS - len(FILMS)):
        _, actor, _, bg, accent = FILMS[index % len(FILMS)]
        title = _SHORT_TITLES[index % len(_SHORT_TITLES)]
        if index % 3 == 0:
            title += '：' + _LONG_TITLES[index % len(_LONG_TITLES)]
        yield f'{title} · {index + 1:02}', actor, 2024 + index % 2, bg, accent


def artwork(path, size, number, colors, *, archive=False):
    from PIL import Image, ImageDraw, ImageFont

    width, height = size
    bg, accent = colors
    image = Image.new('RGB', size, bg)
    draw = ImageDraw.Draw(image)
    if archive:
        # Keep the original mountain series distinct for the image-search fixture.
        for column in range(4):
            for row in range(5):
                if (column + row + number) % 2 == 0:
                    x = width * (.07 + .22 * column)
                    y = height * (.05 + .15 * row)
                    draw.rounded_rectangle((x, y, x + width*.18, y + height*.12), radius=width*.035, fill=accent)
    else:
        x = width * (.28 + .11 * (number % 4))
        y = height * .37
        radius = min(width, height) * .27
        draw.ellipse((x-radius, y-radius, x+radius, y+radius), fill=accent)
        for band in range(8):
            peak = height * (.24 + .06 * band)
            offset = ((number + band * 3) % 7) / 14
            draw.polygon([(0, peak + height*.22), (width*offset, peak),
                          (width*.69, peak + height*.18), (width, peak + height*.06),
                          (width, height), (0, height)], fill=bg if band % 2 == 0 else accent)
    draw.rectangle((0, height*.82, width, height), fill=bg)
    font = ImageFont.load_default(size=int(min(width, height)*.08))
    draw.text((width*.08, height*.86), f'STUDY {number:03}', font=font, fill='#ffffff')
    image.save(path, quality=88)


def event(stage, **fields):
    return 'JAVSP_PROGRESS ' + json.dumps({'stage': stage, **fields}, ensure_ascii=False)


def seed(root):
    from javsp_web import collection
    from javsp_web.task_store import catalog_discovery
    from javsp_web.storage import save_tasks

    # Configure the upstream tag rule so one fixture is a collection only by tag.
    collection.save_rules({'tag_names': ['精选合集']})

    # Channel-health fixture: one healthy source, one tripped source, and two
    # non-fatal outcomes.  Auto probing stays disabled in the preview.
    from javsp_web import source_health

    source_health.reset_all()
    # avsox is retired from the default selection by the site-adapt merge, so
    # the tripped fixture must stay on an active source for the default view.
    for _ in range(2):
        source_health.note_crawler_event({
            'stage': 'crawler', 'name': 'javsp.web.jav321fix', 'status': 'failed',
            'health_status': 'timeout', 'reason': '探活请求超时（20 秒）',
        })
    source_health.note_crawler_event({
        'stage': 'crawler', 'name': 'javsp.web.jabusfix', 'status': 'success',
    })
    source_health.note_crawler_event({
        'stage': 'crawler', 'name': 'javsp.web.javlib', 'status': 'not_found',
        'reason': '未找到影片',
    })
    source_health.note_crawler_event({
        'stage': 'crawler', 'name': 'javsp.web.fc2', 'status': 'failed',
        'health_status': 'invalid_response', 'reason': '页面结构变化，未解析出标题',
    })
    source_health.note_crawler_event({
        'stage': 'crawler', 'name': 'javsp.web.fc2ppvdb', 'status': 'failed',
        'health_status': 'invalid_response', 'reason': '页面结构变化，未解析出标题',
    })

    newest_base = datetime.fromisoformat('2026-10-01T09:00:00+08:00')
    records = []
    for number, (title, actor, year, bg, accent) in enumerate(preview_films(), 1):
        dvdid = preview_dvdid(number)
        folder = root / 'media' / f'DEMO-{number:03}'
        gallery = folder / 'extrafanart'
        gallery.mkdir(parents=True)
        video = folder / f'DEMO-{number:03}.mp4'
        video.write_bytes(b'Local non-playable fixture\n')
        nfo = video.with_suffix('.nfo')
        movie = Element('movie')
        SubElement(movie, 'title').text = title
        SubElement(movie, 'num').text = dvdid
        SubElement(movie, 'premiered').text = f'{year}-08-17'
        actors = [actor, '苏晚'] if number == 1 else [actor, 'Abe Kanna'] if number == 13 else [actor]
        for name in actors:
            SubElement(SubElement(movie, 'actor'), 'name').text = name
        series = '海岸系列' if number in SERIES_FILMS or number == 3 else ''
        producer = '北岸制作' if number == 3 else '放映室'
        if series:
            SubElement(SubElement(movie, 'set'), 'name').text = series
        ElementTree(movie).write(nfo, encoding='utf-8')
        poster = folder / 'poster.jpg'
        fanart = folder / 'fanart.jpg'
        archive = number > len(FILMS)
        artwork(poster, (420, 600), number, (bg, accent), archive=archive)
        # Film 2 carries a full-width fanart so browser tests can observe the
        # 768/1280 derivative tiers instead of a non-upscaled small source.
        artwork(fanart, (1600, 900) if number == 2 else (640, 360), number, (bg, accent), archive=archive)
        # preview-002 carries real landscape, portrait and small stills so the
        # lightbox is exercised through the normal image route, without test routing.
        still_sizes = ((1200, 675), (675, 1200), (320, 180)) if number == 2 else ((640, 360), (640, 360), (640, 360))
        for index, (width, height) in enumerate(still_sizes):
            artwork(gallery / f'{index}.jpg', (width, height), number+index+1, (bg, accent), archive=archive)
        os.utime(video, (1_750_000_000, 1_750_000_000))
        extras = {}
        if number == 2:
            extras = dict(plot='海岸放映室在老码头完成最后一次放映，观众与工作人员一起收拾胶片。',
                          score='8.2', duration=118, genre=['剧情', '海边', '纪实'])
        elif number == 12:
            extras = dict(plot='两个人沿着旧海岸寻找一封没有寄出的信，沿路的车站和旅馆成了临时坐标。',
                          score='7.6', duration=126, genre=['剧情', '公路'])
        elif number in (4, 22):
            extras = dict(duration=360, genre=['剧情', '合集'])
        elif number == 21:
            extras = dict(duration=90, genre=['剧情'])
        elif number == 23:
            extras = dict(duration=90, genre=['剧情', '精选合集'])
        logs = [event('metadata', dvdid=dvdid, title=title, actress=actors, producer=producer,
                      publish_date=f'{year}-08-17', series=series, **extras), event('output', save_dir=str(folder),
                      poster_file=str(poster), fanart_file=str(fanart)),
                event('images', kind='cover', status='completed', done=1, total=1)]
        logs.extend(event('images', kind='fanart', status='completed', current=i, done=i, total=4)
                    for i in range(1, 4))
        logs.append(event('images', kind='fanart', status='duplicate', current=4, done=3, total=4))
        if number == 1:
            logs.append(event('copy', status='translated', source='dmm',
                              source_url='https://video.dmm.co.jp/av/content/?id=demo00001',
                              plot='深夜の紹介文です。', translated=True))
        days = number - 1 if number <= len(FILMS) else len(FILMS) - number
        entry = (newest_base + timedelta(days=days)).isoformat()
        records.append(dict(id=f'preview-{number:03}', input_directory=str(video), status='succeeded',
                            source='manual', preset_id='default', preset_name='默认配置',
                            created_at=entry, finished_at=entry, log_tail=logs,
                            file_organizer=dict(organized_files=[str(video)], generated_files=[str(nfo)])))
    pending = root / 'incoming'
    pending.mkdir()
    conflict = pending / 'DEMO-099.mp4'
    conflict.write_bytes(b'Local non-playable fixture\n')
    os.utime(conflict, (1_750_000_000, 1_750_000_000))
    conflict.with_suffix('.nfo').write_text('<movie><title>保留的人工资料</title><num>DEMO-098</num></movie>', encoding='utf-8')
    records.append(dict(id='preview-conflict', input_directory=str(conflict), status='failed',
                        source='manual', preset_id='default', preset_name='默认配置',
                        created_at='2026-10-11T09:00:00+08:00', error='目标文件已存在，保留已有文件'))
    (root / 'empty').mkdir()
    save_tasks(records)
    with closing(sqlite3.connect(root / 'trimmedia.db')) as db, db:
        db.execute('CREATE TABLE item (guid TEXT PRIMARY KEY, type TEXT, path TEXT, title TEXT)')
        db.execute('INSERT INTO item VALUES (?, ?, ?, ?)', (
            '11111111111111111111111111111111', 'Movie',
            (root / 'media' / 'DEMO-002' / 'DEMO-002.mp4').as_posix(), FILMS[1][0],
        ))
    folder = root / 'media' / 'DEMO-001'
    alternate = folder / 'DEMO-001-part2.mp4'
    alternate.write_bytes(b'Alternate non-playable fixture\n')
    for film_id, name, video in (
        ('indexed-preview-alias', '午夜信号（扫描记录）', folder / 'DEMO-001.mp4'),
        ('indexed-preview-alternate', '午夜信号（另一版本）', alternate),
    ):
        catalog_discovery({'id': film_id, 'status': 'succeeded', 'input_directory': str(video),
                           'cover_count': 1, 'artwork_override': {'cover': [str(folder / 'poster.jpg')]},
                           'progress': {'metadata': {'dvdid': 'DEMO-001', 'title': name,
                                                     'publish_date': '2026-08-17'},
                                        'output': {'save_dir': str(folder)}}})


def seed_library_copy(root):
    """Opt-in library record that has no task row; used by copy-save browser tests."""
    from javsp_web.task_store import catalog_discovery

    folder = root / 'media' / 'SHKD-916'
    folder.mkdir(parents=True)
    video = folder / 'SHKD-916.mp4'
    video.write_bytes(b'Local non-playable fixture\n')
    nfo = folder / 'SHKD-916.nfo'
    movie = Element('movie')
    SubElement(movie, 'title').text = 'SHKD-916 影片'
    SubElement(movie, 'plot').text = '手工旧简介'
    SubElement(movie, 'originaltitle').text = '濃密な接吻とSEX'
    SubElement(movie, 'originalplot').text = '濃密な接吻とSEXの紹介'
    SubElement(movie, 'uniqueid', {'type': 'num', 'default': 'true'}).text = 'SHKD-916'
    ElementTree(movie).write(nfo, encoding='utf-8')
    poster = folder / 'poster.jpg'
    fanart = folder / 'fanart.jpg'
    colors = ('#3a2430', '#d98d94')
    artwork(poster, (420, 600), 91, colors)
    artwork(fanart, (640, 360), 92, colors)
    catalog_discovery({
        'id': 'indexed-shkd916', 'status': 'succeeded', 'source': 'manual',
        'input_directory': str(video), 'input_files': [str(video)],
        'title': 'SHKD-916 影片', 'name': 'SHKD-916 影片', 'file_name': video.name,
        'created_at': '2026-12-07T09:00:00+08:00',
        'cover_count': 1, 'fanart_count': 1,
        'artwork_override': {'cover': [str(poster)]},
        'progress': {'metadata': {'dvdid': 'SHKD-916', 'title': 'SHKD-916 影片', 'plot': '手工旧简介',
                                  'actress': ['演员A'], 'producer': '片商'},
                     'output': {'save_dir': str(folder)}},
    })


def seed_fc2_local_stills(root):
    """A real FC2 video record for the local frame-extraction browser test."""
    import shutil
    import subprocess

    from javsp_web.task_store import catalog_discovery

    folder = root / 'media' / 'FC2-PPV-1234567'
    folder.mkdir(parents=True)
    video = folder / 'FC2-PPV-1234567.mp4'
    ffmpeg = shutil.which('ffmpeg')
    if not ffmpeg:
        raise SystemExit('FC2 local-stills preview requires ffmpeg')
    subprocess.run([ffmpeg, '-nostdin', '-hide_banner', '-loglevel', 'error', '-f', 'lavfi',
                    '-i', 'testsrc2=size=640x360:rate=2:duration=90',
                    '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p', '-y', str(video)],
                   check=True, timeout=120, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    poster = folder / 'poster.jpg'
    fanart = folder / 'fanart.jpg'
    artwork(poster, (420, 600), 131, ('#1c3348', '#f0b36b'))
    artwork(fanart, (1280, 720), 132, ('#1c3348', '#f0b36b'))
    catalog_discovery({
        'id': 'indexed-fc2-stills', 'status': 'succeeded', 'task_type': 'scrape',
        'input_directory': str(video), 'input_files': [str(video)],
        'title': 'FC2 本地剧照测试', 'name': 'FC2 本地剧照测试', 'file_name': video.name,
        'created_at': '2026-12-09T09:00:00+08:00', 'cover_count': 1, 'fanart_count': 0,
        'artwork_override': {'cover': [str(poster)]},
        'progress': {'metadata': {'dvdid': 'FC2-PPV-1234567', 'title': 'FC2 本地剧照测试',
                                  'actress': ['测试演员'], 'producer': 'FC2'},
                     'output': {'save_dir': str(folder), 'poster_file': str(poster), 'fanart_file': str(fanart)}},
    })


def seed_film_preview(root):
    """A real 90s clip and an undecodable clip for real preview-endpoint tests."""
    import shutil
    import subprocess

    from javsp_web.storage import load_tasks, save_tasks

    ffmpeg = shutil.which('ffmpeg')
    if not ffmpeg:
        raise SystemExit('film preview requires ffmpeg')
    folder = root / 'media' / 'REAL-PREVIEW'
    folder.mkdir(parents=True)
    video = folder / 'REAL-PREVIEW.mp4'
    subprocess.run([ffmpeg, '-nostdin', '-hide_banner', '-loglevel', 'error', '-f', 'lavfi',
                    '-i', 'testsrc2=size=640x360:rate=10:duration=90',
                    '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p', '-y', str(video)],
                   check=True, timeout=180, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    poster = folder / 'poster.jpg'
    fanart = folder / 'fanart.jpg'
    artwork(poster, (420, 600), 141, ('#1d3448', '#f0b36b'))
    artwork(fanart, (1280, 720), 142, ('#1d3448', '#f0b36b'))
    title = '真实预览联调'
    logs = [event('metadata', dvdid='REAL-001', title=title, actress=['联调演员'], producer='联调片商',
                  publish_date='2026-12-10', duration=90),
            event('output', save_dir=str(folder), poster_file=str(poster), fanart_file=str(fanart)),
            event('images', kind='cover', status='completed', done=1, total=1)]
    broken_folder = root / 'media' / 'BROKEN-PREVIEW'
    broken_folder.mkdir(parents=True)
    broken_video = broken_folder / 'BROKEN-PREVIEW.mp4'
    broken_video.write_bytes(b'Not a video\n')
    broken_title = '真实预览失败'
    broken_logs = [event('metadata', dvdid='REAL-002', title=broken_title, actress=['联调演员'],
                         producer='联调片商', publish_date='2026-12-10')]
    records = load_tasks()
    records.extend([
        dict(id='preview-real', task_type='scrape', status='succeeded', source='manual',
             name=title, title=title, file_name=video.name, input_directory=str(video),
             input_files=[str(video)], preset_id='default', preset_name='默认配置',
             created_at='2026-12-10T09:00:00+08:00', finished_at='2026-12-10T09:05:00+08:00',
             file_organizer={'organized_files': [str(video)], 'generated_files': [str(poster), str(fanart)]},
             progress={'metadata': {'dvdid': 'REAL-001', 'title': title, 'actress': ['联调演员'],
                                    'producer': '联调片商', 'publish_date': '2026-12-10', 'duration': 90},
                       'output': {'save_dir': str(folder)}, 'images': {'cover_status': 'completed'}},
             log_tail=logs),
        dict(id='preview-real-failed', task_type='scrape', status='succeeded', source='manual',
             name=broken_title, title=broken_title, file_name=broken_video.name,
             input_directory=str(broken_video), input_files=[str(broken_video)],
             preset_id='default', preset_name='默认配置',
             created_at='2026-12-10T09:10:00+08:00', finished_at='2026-12-10T09:15:00+08:00',
             file_organizer={'organized_files': [str(broken_video)]},
             progress={'metadata': {'dvdid': 'REAL-002', 'title': broken_title,
                                    'publish_date': '2026-12-10'},
                       'output': {'save_dir': str(broken_folder)}},
             log_tail=broken_logs),
    ])
    save_tasks(records)


def seed_missing_covers(root):
    """Isolated completeness matrix: poster only, fanart only, neither."""
    from javsp_web.storage import load_tasks, save_tasks

    records = load_tasks()
    base = datetime.fromisoformat('2026-12-08T09:00:00+08:00')
    cases = (
        ('cover-poster-only', 'COVER-001', '仅海报', True, False),
        ('cover-fanart-only', 'COVER-002', '仅横图', False, True),
        ('cover-none', 'COVER-003', '无图影片', False, False),
    )
    for offset, (task_id, code, title, has_poster, has_fanart) in enumerate(cases):
        folder = root / 'media' / code
        folder.mkdir(parents=True)
        video = folder / f'{code}.mp4'
        video.write_bytes(b'Local non-playable fixture\n')
        colors = (('#33284a', '#d6a3c8'), ('#203c3a', '#8ed2b4'), ('#3d2b2b', '#c9a27d'))[offset]
        poster = folder / 'poster.jpg'
        fanart = folder / 'fanart.jpg'
        if has_poster:
            artwork(poster, (420, 600), 101 + offset, colors)
        if has_fanart:
            artwork(fanart, (1280, 720), 111 + offset, colors)
        logs = [event('metadata', dvdid=code, title=title, actress=['测试演员'], producer='测试片商',
                      publish_date='2026-12-08'),
                event('output', save_dir=str(folder), poster_file=str(poster), fanart_file=str(fanart)),
                event('images', kind='cover', status='completed' if has_poster else 'failed',
                      done=1 if has_poster else 0, total=1)]
        if has_fanart:
            logs.append(event('images', kind='fanart', status='completed', current=1, done=1, total=1))
        records.append(dict(id=task_id, input_directory=str(video), input_files=[str(video)],
                            status='succeeded', source='manual', title=title, name=title,
                            file_name=video.name, size_bytes=1,
                            created_at=(base - timedelta(minutes=offset)).isoformat(), log_tail=logs))

    # A running task whose poster/fanart are not on disk yet, bound to a media
    # server entry. The library card must show the served Primary and the detail
    # must show the served Backdrop instead of going blank.
    media_folder = root / 'media' / 'COVER-MEDIA'
    media_folder.mkdir(parents=True)
    media_video = media_folder / 'COVER-MEDIA.mp4'
    media_video.write_bytes(b'Local non-playable fixture\n')
    media_poster = media_folder / 'poster.jpg'
    media_fanart = media_folder / 'fanart.jpg'
    media_logs = [event('metadata', dvdid='COVER-004', title='媒体缺图运行中', actress=['测试演员'],
                        producer='测试片商', publish_date='2026-12-08'),
                  event('output', save_dir=str(media_folder), poster_file=str(media_poster),
                        fanart_file=str(media_fanart))]
    media_record = dict(id='cover-media-running', input_directory=str(media_video),
                        input_files=[str(media_video)], status='running', source='manual',
                        title='媒体缺图运行中', name='媒体缺图运行中', file_name=media_video.name,
                        size_bytes=1, created_at=(base + timedelta(minutes=1)).isoformat(),
                        log_tail=media_logs,
                        image_output={'save_dir': str(media_folder), 'poster_file': str(media_poster),
                                      'fanart_file': str(media_fanart)})
    records.append(media_record)
    save_tasks(records)

    # Library snapshots only keep completed tasks; expose the running record so
    # the browser can exercise the library/detail recovery path while it runs.
    from javsp_web.task_store import catalog_discovery
    catalog_discovery({
        **media_record,
        'cover_count': 0, 'fanart_count': 0, 'updated_at': media_record['created_at'],
        'progress': {'metadata': {'dvdid': 'COVER-004', 'title': '媒体缺图运行中',
                                  'actress': ['测试演员'], 'producer': '测试片商',
                                  'publish_date': '2026-12-08'},
                     'output': {'save_dir': str(media_folder)}},
    })

    served = root / 'media-fixture'
    served.mkdir()
    artwork(served / 'poster.jpg', (420, 600), 121, ('#1f4fb8', '#f0c66b'))
    artwork(served / 'fanart.jpg', (1280, 720), 122, ('#b84f1f', '#6bd6c8'))


def install_media_fixture(root):
    """Serve the optional media-server images without a real Jellyfin/Emby."""
    from types import SimpleNamespace
    from javsp_web import media, server

    served = root / 'media-fixture'
    poster = served / 'poster.jpg'
    fanart = served / 'fanart.jpg'
    folder = root / 'media' / 'COVER-MEDIA'
    movie = {
        'id': 'media-cover-gap', 'task_type': 'media', 'title': '媒体缺图运行中',
        'file_name': 'COVER-MEDIA.mp4', 'input_directory': str(folder / 'COVER-MEDIA.mp4'),
        'status': 'succeeded', 'cover_count': 1, 'fanart_count': 1,
        'media_reference': {'server_id': 'preview', 'library_id': 'movies', 'item_id': 'cover-gap'},
        'library_keys': ['preview:movies'],
        'progress': {'output': {'save_dir': str(folder)},
                     'metadata': {'dvdid': 'COVER-004', 'title': '媒体缺图运行中'}},
    }

    def catalog_movies():
        return [movie], []

    def catalog_image(task_id, kind, index=0, **kwargs):
        path = poster if kind == 'cover' else fanart
        return SimpleNamespace(content=path.read_bytes(), headers={'Content-Type': 'image/jpeg'})

    media.catalog_movies = catalog_movies
    media.catalog_image = catalog_image
    media.list_media_servers = lambda: []
    server.catalog_movies = catalog_movies
    server.catalog_image = catalog_image
    media.clear_catalog_cache()


def cover_edit_artwork(path, size, label, *, sideways=False):
    from PIL import Image, ImageDraw, ImageFont

    width, height = size
    image = Image.new('RGB', size, '#25213a')
    draw = ImageDraw.Draw(image)
    draw.rectangle((0, 0, width // 2, height // 2), fill='#d94f4f')
    draw.rectangle((width // 2, 0, width, height // 2), fill='#4fa36b')
    draw.rectangle((0, height // 2, width // 2, height), fill='#4c72cf')
    draw.rectangle((width // 2, height // 2, width, height), fill='#e0b64f')
    for x in range(0, width, max(24, width // 16)):
        draw.line((x, 0, x, height), fill='#ffffff28', width=1)
    font = ImageFont.load_default(size=max(18, int(min(width, height) * .09)))
    draw.rectangle((width * .08, height * .4, width * .92, height * .6), fill='#101018cc')
    draw.text((width * .1, height * .45), label, font=font, fill='#ffffff')
    if sideways:
        image = image.rotate(90, expand=True)
    image.save(path, quality=92)


def seed_cover_edit(root):
    """Fixtures for the manual cover editor: portrait, landscape, sideways FC2 and broken."""
    from javsp_web.storage import load_tasks, save_tasks

    base = datetime.fromisoformat('2026-12-12T09:00:00+08:00')
    records = load_tasks()
    cases = (
        ('preview-cover-edit', 'edit', 'DEMO-COVER-EDIT', 'DEMO-081', '封面调整竖版夹具', (420, 600), (1280, 720), False),
        ('preview-cover-landscape', 'landscape', 'DEMO-COVER-LANDSCAPE', 'DEMO-082', '封面调整横版夹具', (1600, 900), (1280, 720), False),
        ('preview-cover-fc2', 'fc2', 'FC2-PPV-9876543', 'FC2-PPV-9876543', 'FC2 侧置封面夹具', (400, 600), (1280, 720), True),
        ('preview-cover-dmm', 'dmm', 'DEMO-COVER-DMM', 'DEMO-084', 'DMM 800×438 补边夹具', (420, 600), (800, 438), False),
        ('preview-cover-short', 'short', 'DEMO-COVER-SHORT', 'DEMO-085', '宽短横图 1200×500 夹具', (420, 600), (1200, 500), False),
    )
    for offset, (task_id, slug, code, dvdid, title, size, fanart_size, sideways) in enumerate(cases):
        folder = root / 'media' / code
        folder.mkdir(parents=True)
        video = folder / f'{code}.mp4'
        video.write_bytes(b'Local non-playable fixture\n')
        poster = folder / 'poster.jpg'
        fanart = folder / 'fanart.jpg'
        cover_edit_artwork(poster, size, title, sideways=sideways)
        cover_edit_artwork(fanart, fanart_size, title)
        logs = [event('metadata', dvdid=dvdid, title=title, actress=['林遥'], producer='测试片商',
                      publish_date='2026-12-12'),
                event('output', save_dir=str(folder), poster_file=str(poster), fanart_file=str(fanart)),
                event('images', kind='cover', status='completed', done=1, total=1)]
        records.append(dict(id=task_id, task_type='scrape', status='succeeded', source='manual',
                            name=title, title=title, file_name=video.name,
                            input_directory=str(video), input_files=[str(video)],
                            preset_id='default', preset_name='默认配置',
                            created_at=(base + timedelta(minutes=offset)).isoformat(),
                            finished_at=(base + timedelta(minutes=offset, seconds=20)).isoformat(),
                            file_organizer={'organized_files': [str(video)],
                                            'generated_files': [str(poster), str(fanart)]},
                            progress={'metadata': {'dvdid': dvdid, 'title': title, 'actress': ['林遥'],
                                                    'producer': '测试片商', 'publish_date': '2026-12-12'},
                                      'output': {'save_dir': str(folder)},
                                      'images': {'cover_status': 'completed'}},
                            image_output={'save_dir': str(folder), 'poster_file': str(poster),
                                          'fanart_file': str(fanart)},
                            image_sources=({'cover_urls': ['https://example.test/dmm-snos00017pl.jpg',
                                                           'https://example.test/javdb-cover.jpg'],
                                            'preview_pics': [],
                                            'fanart_source': {'url': 'https://example.test/dmm-snos00017pl.jpg',
                                                              'width': 1280, 'height': 720, 'ratio': 1.7778,
                                                              'kind': 'dmm', 'standard': False, 'accepted': False,
                                                              'preferred': False, 'insufficient': False,
                                                              'nonstandard': True, 'sha12': 'preview1280720',
                                                              'reason': '比例 1.78 高于标准横版上限 1.75'}}
                                           if slug == 'landscape' else {}),
                            log_tail=logs))

    folder = root / 'media' / 'DEMO-COVER-BROKEN'
    folder.mkdir(parents=True)
    video = folder / 'DEMO-COVER-BROKEN.mp4'
    video.write_bytes(b'Local non-playable fixture\n')
    poster = folder / 'poster.jpg'
    poster.write_bytes(b'not an image')
    logs = [event('metadata', dvdid='DEMO-083', title='损坏封面夹具', actress=['沈霁'], producer='测试片商'),
            event('output', save_dir=str(folder), poster_file=str(poster)),
            event('images', kind='cover', status='completed', done=1, total=1)]
    records.append(dict(id='preview-cover-broken', task_type='scrape', status='succeeded', source='manual',
                        name='损坏封面夹具', title='损坏封面夹具', file_name=video.name,
                        input_directory=str(video), input_files=[str(video)],
                        preset_id='default', preset_name='默认配置',
                        created_at=(base + timedelta(minutes=10)).isoformat(),
                        finished_at=(base + timedelta(minutes=10, seconds=20)).isoformat(),
                        image_output={'save_dir': str(folder), 'poster_file': str(poster)},
                        log_tail=logs))
    save_tasks(records)


def seed_task_detail(root):
    """Opt-in task-detail fixtures: real artwork, source results and a scan parent."""
    from javsp_web.storage import load_tasks, save_tasks

    stamp = '2026-12-05T10:00:00+08:00'
    folder = root / 'media' / 'DEMO-DETAIL'
    gallery = folder / 'extrafanart'
    gallery.mkdir(parents=True)
    video = folder / 'DEMO-DETAIL.mp4'
    video.write_bytes(b'Local non-playable fixture\n')
    poster = folder / 'poster.jpg'
    fanart = folder / 'fanart.jpg'
    colors = ('#2a2340', '#d19a7a')
    artwork(poster, (420, 600), 71, colors)
    artwork(fanart, (640, 360), 72, colors)
    still_sizes = ((1200, 675), (675, 1200), (320, 180), (1200, 675), (675, 1200), (320, 180), (1200, 675), (675, 1200), (320, 180))
    for index, size in enumerate(still_sizes):
        artwork(gallery / f'{index}.jpg', size, 73 + index, colors)
    title = '海岸放映室：老码头最后一夜'
    logs = [
        event('metadata', dvdid='DEMO-071', title=title, actress=['林遥', '纪舟'],
              producer='北岸制作', publisher='海岸发行', publish_date='2026-08-17',
              director='沈霁', series='海岸系列', plot='老码头最后一次放映，工作人员与观众一起收拾胶片，等天亮后各自离开。',
              score='8.2', duration=118, genre=['剧情', '海边', '纪实']),
        event('crawler', name='javsp.web.javbus', status='success', dvdid='DEMO-071',
              title=title, url='https://example.com/demo-071'),
        event('crawler', name='javsp.web.javdb', status='not_found'),
        event('crawler', name='javsp.web.fc2', status='failed', reason='连接超时，已跳过该来源'),
        event('output', save_dir=str(folder), poster_file=str(poster), fanart_file=str(fanart)),
        event('images', kind='cover', status='completed', done=1, total=1),
        *[event('images', kind='fanart', status='completed', current=index, done=index, total=12)
          for index in range(1, 13)],
        *[f'后台处理步骤 {index:02}/18 完成' for index in range(1, 19)],
    ]
    failed_folder = root / 'media' / 'DEMO-IMAGES-FAILED'
    failed_folder.mkdir()
    failed_video = failed_folder / 'DEMO-IMAGES-FAILED.mp4'
    failed_video.write_bytes(b'Local non-playable fixture\n')
    failed_logs = [
        event('metadata', dvdid='DEMO-072', title='无图任务的封面与剧照', actress=['苏晚'], producer='北岸制作'),
        event('crawler', name='javsp.web.javbus', status='success', dvdid='DEMO-072', title='无图任务的封面与剧照'),
        event('images', kind='cover', status='failed', done=0, total=1, error='封面下载失败：远程服务器返回 502'),
        event('images', kind='fanart', status='failed', current=1, done=0, total=3, error='剧照下载超时'),
    ]

    # Running tasks separate the downloaded cover source (stored as fanart.jpg),
    # the generated poster, and the first still so the vertical slot can be audited.
    running_folder = root / 'media' / 'DEMO-RUNNING'
    running_folder.mkdir()
    running_video = running_folder / 'DEMO-RUNNING.mp4'
    running_video.write_bytes(b'Local non-playable fixture\n')
    running_fanart = running_folder / 'fanart.jpg'
    running_poster = running_folder / 'poster.jpg'
    running_still_dir = running_folder / 'extrafanart'
    running_still_dir.mkdir()
    running_still = running_still_dir / '0.jpg'
    running_colors = ('#2b4a3a', '#d9b36c')
    artwork(running_fanart, (640, 360), 81, running_colors)
    artwork(running_still, (1200, 675), 82, running_colors)
    running_logs = [
        event('metadata', dvdid='DEMO-081', title='处理中封面', actress=['林遥'], producer='北岸制作'),
        event('output', save_dir=str(running_folder), poster_file=str(running_poster),
              fanart_file=str(running_fanart), live_images=True),
        event('images', kind='cover', status='completed', done=1, total=1, path=str(running_fanart)),
        event('images', kind='fanart', status='completed', current=1, done=1, total=1, path=str(running_still)),
    ]
    running_poster_folder = root / 'media' / 'DEMO-RUNNING-POSTER'
    running_poster_folder.mkdir()
    running_poster_video = running_poster_folder / 'DEMO-RUNNING-POSTER.mp4'
    running_poster_video.write_bytes(b'Local non-playable fixture\n')
    running_poster_art = running_poster_folder / 'poster.jpg'
    running_poster_fanart = running_poster_folder / 'fanart.jpg'
    running_poster_still_dir = running_poster_folder / 'extrafanart'
    running_poster_still_dir.mkdir()
    running_poster_still = running_poster_still_dir / '0.jpg'
    running_poster_colors = ('#33305a', '#b6d27f')
    artwork(running_poster_art, (420, 600), 83, running_poster_colors)
    artwork(running_poster_fanart, (640, 360), 84, running_poster_colors)
    artwork(running_poster_still, (1200, 675), 85, running_poster_colors)
    running_poster_logs = [
        event('metadata', dvdid='DEMO-083', title='处理中海报', actress=['纪舟'], producer='北岸制作'),
        event('output', save_dir=str(running_poster_folder), poster_file=str(running_poster_art),
              fanart_file=str(running_poster_fanart), live_images=True),
        event('images', kind='cover', status='completed', done=1, total=1, path=str(running_poster_art)),
        event('images', kind='fanart', status='completed', current=1, done=1, total=1, path=str(running_poster_still)),
    ]

    scan_path = root / 'media' / 'DEMO-DETAIL'
    bulk_decisions = []
    for index in range(1, 81):
        name = f'DEMO-DETAIL-bulk-{index:03}.mp4'
        if index % 5 == 0:
            state, label, reason = 'review', '待检查', 'NFO 影片标识与视频文件名冲突'
        elif index % 3 == 0:
            state, label, reason = 'present', '已有资料', '已有有效 NFO 与剧照，跳过重复刮削'
        else:
            state, label, reason = 'new', '待刮削', '没有找到 NFO 或有效图片'
        bulk_decisions.append({'path': str(folder / name), 'name': name, 'state': state, 'label': label, 'reason': reason})
    scan = {
        'id': 'preview-scan', 'task_type': 'scan', 'status': 'succeeded', 'source': 'manual',
        'name': '扫描：DEMO-DETAIL', 'file_name': '扫描：DEMO-DETAIL', 'input_directory': str(scan_path),
        'preset_id': 'default', 'preset_name': '默认配置', 'created_at': '2026-12-05T09:58:00+08:00',
        'started_at': '2026-12-05T09:58:01+08:00', 'finished_at': '2026-12-05T09:58:09+08:00',
        'batch_id': 'preview-scan',
        'scan': {
            'discovered_files': 84, 'created_tasks': 2, 'skipped_active': 1,
            'message': '扫描完成，已创建 2 个处理任务（分 P 已合并），跳过 1 个已在队列中的影片；新增 44，已有资料 22，待检查 17，分 P 合并 1',
            'decisions_total': 84,
            'incremental_counts': {'new': 44, 'present': 22, 'review': 17, 'deferred': 1},
            'decisions': [
                {'path': str(video), 'name': video.name, 'state': 'new', 'label': '待刮削', 'reason': '没有找到 NFO 或有效图片'},
                {'path': str(failed_video), 'name': failed_video.name, 'state': 'review', 'label': '待检查',
                 'reason': 'NFO 影片标识与视频文件名冲突'},
                {'path': str(folder / 'DEMO-DETAIL-part2.mp4'), 'name': 'DEMO-DETAIL-part2.mp4',
                 'state': 'deferred', 'label': '分 P 合并', 'reason': '同目录分 P 已并入主任务'},
                {'path': str(folder / 'DEMO-DETAIL.nfo'), 'name': 'DEMO-DETAIL.nfo',
                 'state': 'present', 'label': '已有资料', 'reason': '已有有效 NFO 与剧照，跳过重复刮削'},
                *bulk_decisions,
            ],
        },
        'log_tail': ['正在读取输入路径；网络挂载盘可能需要较长时间', '扫描完成，已创建 2 个处理任务（分 P 已合并），跳过 1 个已在队列中的影片'],
    }
    running_scan = {
        'id': 'preview-scan-running', 'task_type': 'scan', 'status': 'running', 'source': 'manual',
        'name': '扫描：DEMO-IMAGES-FAILED', 'file_name': '扫描：DEMO-IMAGES-FAILED',
        'input_directory': str(failed_folder), 'preset_id': 'default', 'preset_name': '默认配置',
        'created_at': '2026-12-05T10:01:00+08:00', 'started_at': '2026-12-05T10:01:01+08:00',
        'batch_id': 'preview-scan-running',
        'scan': {'discovered_files': 7, 'created_tasks': 0, 'skipped_active': 0,
                 'message': '正在检查影片 2/7；网络挂载盘读取较慢'},
        'log_tail': ['正在读取输入路径；网络挂载盘可能需要较长时间', '正在检查影片 2/7'],
    }
    records = load_tasks()
    by_id = {item['id']: item for item in records}
    by_id['preview-classic'] = {
        'id': 'preview-classic', 'task_type': 'scrape', 'status': 'succeeded', 'source': 'manual',
        'name': title, 'title': title, 'file_name': video.name, 'input_directory': str(video),
        'preset_id': 'default', 'preset_name': '默认配置', 'created_at': '2026-12-05T09:59:00+08:00',
        'started_at': '2026-12-05T09:59:01+08:00', 'finished_at': '2026-12-05T09:59:20+08:00',
        'batch_id': 'preview-scan',
        'progress': {
            'output': {'save_dir': str(folder)},
            'crawlers': {
                'javsp.web.javbus': '完成', 'javsp.web.javdb': '未找到', 'javsp.web.fc2': '失败',
            },
            'crawler_details': {
                'javsp.web.javbus': {'status': '完成', 'dvdid': 'DEMO-071', 'title': title,
                                     'url': 'https://example.com/demo-071'},
                'javsp.web.javdb': {'status': '未找到', 'reason': '没有匹配记录'},
                'javsp.web.fc2': {'status': '失败', 'reason': '连接超时，已跳过该来源'},
            },
            'images': {
                'cover_status': 'completed', 'fanart_done': 12, 'fanart_total': 12,
                'fanart_results': {str(index): {'status': 'completed'} for index in range(1, 13)},
            },
        },
        'image_output': {'save_dir': str(folder), 'poster_file': str(poster), 'fanart_file': str(fanart)},
        'image_sources': {'cover_urls': ['https://example.com/cover.jpg'],
                          'preview_pics': [f'https://example.com/still-{i}.jpg' for i in range(1, 4)]},
        'file_organizer': {'organized_files': [str(video)], 'generated_files': [str(poster), str(fanart)]},
        'log_tail': logs,
    }
    by_id['preview-images-failed'] = {
        'id': 'preview-images-failed', 'task_type': 'scrape', 'status': 'failed', 'source': 'manual',
        'name': '无图任务的封面与剧照', 'title': '无图任务的封面与剧照', 'file_name': failed_video.name,
        'input_directory': str(failed_video), 'preset_id': 'default', 'preset_name': '默认配置',
        'created_at': '2026-12-05T09:59:30+08:00', 'finished_at': '2026-12-05T09:59:50+08:00',
        'batch_id': 'preview-scan', 'error': '封面与剧照下载失败：远程服务器返回 502',
        'log_tail': failed_logs,
    }
    by_id['preview-running-cover'] = {
        'id': 'preview-running-cover', 'task_type': 'scrape', 'status': 'running', 'source': 'manual',
        'name': '处理中封面', 'title': '处理中封面', 'file_name': running_video.name,
        'input_directory': str(running_video), 'preset_id': 'default', 'preset_name': '默认配置',
        'created_at': '2026-12-05T10:02:00+08:00', 'started_at': '2026-12-05T10:02:01+08:00',
        'batch_id': 'preview-running',
        'image_output': {'save_dir': str(running_folder), 'poster_file': str(running_poster),
                         'fanart_file': str(running_fanart)},
        'image_sources': {'cover_urls': ['https://example.com/running-cover.jpg'],
                          'preview_pics': ['https://example.com/running-still-1.jpg']},
        'live_artwork': {'cover': [str(running_fanart)], 'fanart': [str(running_still)]},
        'log_tail': running_logs,
    }
    by_id['preview-running-poster'] = {
        'id': 'preview-running-poster', 'task_type': 'scrape', 'status': 'running', 'source': 'manual',
        'name': '处理中海报', 'title': '处理中海报', 'file_name': running_poster_video.name,
        'input_directory': str(running_poster_video), 'preset_id': 'default', 'preset_name': '默认配置',
        'created_at': '2026-12-05T10:03:00+08:00', 'started_at': '2026-12-05T10:03:01+08:00',
        'batch_id': 'preview-running',
        'image_output': {'save_dir': str(running_poster_folder), 'poster_file': str(running_poster_art),
                         'fanart_file': str(running_poster_fanart)},
        'image_sources': {'cover_urls': ['https://example.com/running-poster-cover.jpg'],
                          'preview_pics': ['https://example.com/running-poster-still-1.jpg']},
        'live_artwork': {'cover': [str(running_poster_art)], 'fanart': [str(running_poster_still)]},
        'log_tail': running_poster_logs,
    }
    by_id[scan['id']] = scan
    by_id[running_scan['id']] = running_scan
    save_tasks(list(by_id.values()))


def preview_sources(root):
    """Exercise real discovery endpoints without third-party requests or real media."""
    import time
    from javsp_web import discovery, discovery_api, javranking

    films = tuple(preview_films())

    def preview_item(index, source='javdb', rank=None):
        code = f'DEMO-{index:03}'
        title = films[index - 1][0] if index <= len(films) else '待入库影片：下一站的放映时间'
        cover = f'/api/tasks/preview-{index:03}/cover/0?thumbnail=true' if index <= len(films) else ''
        item = dict(code=code, title=title, cover=cover, source=source, source_url='', released_at='2026-08-17')
        return {**item, 'rank': rank} if rank is not None else item

    now = time.time()
    # Discovery deduplicates across sections. The newest 12, subscriptions and daily ranking use disjoint IDs.
    fresh = [preview_item(index, rank=rank) for rank, index in enumerate((1, *range(26, 37)), 1)]
    expired = [preview_item(index, rank=index + 2) for index in (1, 2, 3)]
    market = [dict(code='FC2-1234567', title='测试市场条目', cover='', source='fc2', source_url='', released_at='', rank=4)]
    more_hot = [preview_item(index, 'more_hot', rank) for rank, index in enumerate((1, 2, 3), 1)]
    library_top = [preview_item(index, 'javlibrary_top', rank) for rank, index in enumerate((3, 4), 1)]
    library_wanted = [preview_item(index, 'javlibrary_wanted', rank) for rank, index in enumerate((4, 5), 1)]
    javranking_rows = {source: [preview_item(index, source, rank) for rank, index in enumerate(indexes, 1)]
                       for source, indexes in {
                           'javranking_dmm_weekly': (10, 11),
                           'javranking_weekly_hot': (12, 13),
                           'javranking_javlibrary': (14, 15),
                           'javranking_awarded': (16, 17),
                       }.items()}
    cache = {'javdb:daily': dict(timestamp=now, items=fresh), 'javdb:weekly': dict(timestamp=now - 7200, items=expired),
             'fc2:monthly': dict(timestamp=now, items=market),
             'more_hot:daily': dict(timestamp=now, items=more_hot),
             'javlibrary_top:monthly': dict(timestamp=now, items=library_top),
             'javlibrary_wanted:monthly': dict(timestamp=now, items=library_wanted),
             'javlibrary_wanted:all': dict(timestamp=now, items=library_wanted)}
    cache.update({f'{source}:all': dict(timestamp=now, items=items) for source, items in javranking_rows.items()})
    (root / 'rankings-cache.json').write_text(json.dumps(cache, ensure_ascii=False), encoding='utf-8')
    subscribed = (2, *range(15, 25), PREVIEW_FILMS + 1)
    records = {'preview-actor': dict(id='preview-actor', kind='actor', name='林遥', value='DemoActor1', source_url='', paused=False,
                                     created_at=discovery.utc_time(now), last_checked=now, last_result='ok', last_error='',
                                     items=[preview_item(index) for index in subscribed])}
    (root / 'subscriptions.json').write_text(json.dumps(records, ensure_ascii=False), encoding='utf-8')

    def upstream(url):
        parts = urlsplit(url)
        query = parse_qs(parts.query)
        if parts.path == '/search' and query.get('f') == ['actor']:
            return ('<html><h2 class="section-title">演员</h2><div id="actors" class="actors">' + ''.join(
                f'<div class="box actor-box"><a href="/actors/DemoActor{index}"><figure class="image"></figure><strong>林遥</strong></a></div>'
                for index in (1, 2)) + '</div></html>')
        if parts.path in ('/actors/DemoActor1', '/actors/DemoActor2') or parts.path == '/search':
            code = 'DEMO-002' if parts.path.startswith('/actors/') else 'DEMO-099'
            return ('<h2 class="section-title"><span class="actor-section-name">林遥</span></h2>'
                    f'<div class="movie-list"><div class="item"><a href="/v/Demo" title="样本影片">'
                    f'<div class="video-title"><strong>{code}</strong></div></a></div></div>')
        raise discovery.SourceError('预览数据源暂不可用')

    discovery_api.catalog.fetch = upstream
    discovery_api.rankings.fetch = upstream

    class PreviewJavRankingProvider:
        def sources(self):
            return javranking.SOURCES

        def url(self, source, period):
            board = javranking.BOARD_BY_ID.get(source)
            return javranking.board_page_url(board) if board else ''

        def fetch(self, source, period):
            return javranking_rows[source]

    discovery_api.rankings.providers = (PreviewJavRankingProvider(),)


def seed_plugins(root):
    """Opt-in mounted-plugin fixtures for the system settings browser test."""
    packages = root / 'sakura-packages'
    settings_package = packages / 'example_settings'
    settings_package.mkdir(parents=True)
    (settings_package / 'manifest.json').write_text(json.dumps({
        'plugin_id': 'example_settings', 'display_name': '示例设置插件', 'version': '1.2.0',
        'host_api_version': 18, 'settings_model': 'Settings', 'author': 'JavSP 测试夹具',
        'description': '用于验证插件管理表单、敏感值与旧配置保留。',
    }, ensure_ascii=False), encoding='utf-8')
    (settings_package / '__init__.py').write_text('''
from typing import Literal
from pydantic import BaseModel, SecretStr
from src.plugins import (PluginExtension, PluginRankingBoard, PluginRankingSource,
                         PluginRegistration)


class Settings(BaseModel):
    label: str = '示例来源'
    limit: int = 5
    mode: Literal['fast', 'full'] = 'fast'
    api_key: SecretStr | None = None


def register(context):
    label = context.settings.get('label') or '示例来源'
    return PluginRegistration(
        plugin_id='example_settings', display_name='示例设置插件', version='1.2.0',
        extensions=(PluginExtension(key='discovery.ranking_source', data=PluginRankingSource(
            source_key='preview', name=label,
            boards=[PluginRankingBoard(key='weekly', name='周榜', supported_periods=['all'],
                                       fetch_numbers=lambda period: ['DEMO-001'])])),))
''', encoding='utf-8')

    json_package = packages / 'example_json'
    json_package.mkdir(parents=True)
    (json_package / 'manifest.json').write_text(json.dumps({
        'plugin_id': 'example_json', 'display_name': '示例 JSON 插件', 'version': '0.5.0',
        'host_api_version': 18, 'author': 'JavSP 测试夹具',
        'description': '未声明设置字段，使用插件专属 JSON 对象编辑。',
    }, ensure_ascii=False), encoding='utf-8')
    (json_package / '__init__.py').write_text('''
import hashlib

from src.plugins import (PluginExtension, PluginRankingBoard, PluginRankingSource,
                         PluginRegistration)


def register(context):
    token = str(context.settings.get('token') or '')
    marker = hashlib.sha256(token.encode()).hexdigest()[:8] if token else 'none'
    return PluginRegistration(
        plugin_id='example_json', display_name='示例 JSON 插件', version='0.5.0',
        extensions=(PluginExtension(key='discovery.ranking_source', data=PluginRankingSource(
            source_key='json', name='JSON 榜单',
            boards=[PluginRankingBoard(key='monthly', name=f'月榜-{marker}', supported_periods=['all'],
                                       fetch_numbers=lambda period: ['DEMO-002'])])),))
''', encoding='utf-8')

    legacy_package = packages / 'legacy_api'
    legacy_package.mkdir(parents=True)
    (legacy_package / 'manifest.json').write_text(json.dumps({
        'plugin_id': 'legacy_api', 'display_name': '旧版接口插件', 'version': '0.1.0',
        'host_api_version': 17, 'description': '用于验证 Host API 不兼容诊断。',
    }, ensure_ascii=False), encoding='utf-8')
    (legacy_package / '__init__.py').write_text('def register(context):\n    return None\n', encoding='utf-8')

    missing_package = packages / 'missing_files'
    missing_package.mkdir(parents=True)
    (missing_package / 'manifest.json').write_text('{}', encoding='utf-8')

    (root / 'sakura-plugins.json').write_text(json.dumps({
        'example_settings': {
            'ranking': True, 'network': False,
            'settings': {'label': '旧配置来源', 'limit': 7, 'api_key': 'preview-secret-value',
                         'legacy_note': '保留我'},
        },
        'example_json': {
            'ranking': False,
            'settings': {'feed': 'https://example.invalid/chart', 'note': '旧 JSON 配置',
                         'token': 'preview-json-token'},
        },
        'other_plugin': {'metadata': True, 'settings': {'token': 'other-secret'}},
    }, ensure_ascii=False, indent=2), encoding='utf-8')


def allow_preview_plugins():
    """Local Windows preview runs plugin code without Linux kernel isolation."""
    from javsp_web import sakura_host, sakura_runtime
    if sys.platform == 'linux':
        return

    # The preview is an isolated fixture server, not a production host. Let its
    # synthetic ZIPs install on Windows so browser tests can exercise the real
    # install routes; production still refuses unsupported platforms.
    sakura_runtime.system_reason = lambda runtime: None

    def command():
        return [sys.executable, '-I', '-B', '-X', 'utf8', '-c',
                'import sys; sys.path.insert(0, sys.argv.pop(1)); import sakura_worker as w; '
                'w.isolate = lambda *args: None; w.main()',
                str(Path(sakura_host.__file__).parent)]

    sakura_host._worker_command = command


def enable_login_free(server, user):
    """Preview-only: make every local request carry an authenticated session."""
    from javsp_web.auth import HTTP_SESSION_COOKIE, create_session

    token = create_session(user)
    cookie_name = HTTP_SESSION_COOKIE.encode()

    class PreviewLogin:
        def __init__(self, app):
            self.app = app

        async def __call__(self, scope, receive, send):
            if scope.get('type') == 'http':
                headers = list(scope.get('headers') or [])
                cookie = next((value for key, value in headers if key.lower() == b'cookie'), b'')
                if cookie_name not in cookie:
                    joined = (cookie + b'; ' if cookie else b'') + cookie_name + b'=' + token.encode()
                    headers = [(key, value) for key, value in headers if key.lower() != b'cookie']
                    headers.append((b'cookie', joined))
                    scope = {**scope, 'headers': headers}
            await self.app(scope, receive, send)

    server.app.add_middleware(PreviewLogin)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--port', type=int, default=8098)
    parser.add_argument('--host', default='127.0.0.1')
    parser.add_argument('--empty', action='store_true')
    parser.add_argument('--fixture-parent', type=Path)
    parser.add_argument('--browse-root', type=Path, help='测试用：以 Docker 模式把容器浏览根限制在该目录。')
    parser.add_argument('--task-detail', action='store_true', help='额外生成封面、剧照、来源结果和扫描父任务。')
    parser.add_argument('--cover-edit', action='store_true', help='额外生成封面调整的竖版、横版、侧置 FC2 与坏图夹具。')
    parser.add_argument('--library-copy', action='store_true', help='额外生成无任务的历史库影片，供文案保存测试。')
    parser.add_argument('--missing-covers', action='store_true', help='额外生成仅海报、仅横图、无图三类缺图夹具。')
    parser.add_argument('--fc2-stills', action='store_true', help='额外生成带真实视频的 FC2 记录，供本地抽帧测试。')
    parser.add_argument('--film-preview', action='store_true', help='额外生成真实与不可解码视频，供预览端点联调。')
    parser.add_argument('--plugins', action='store_true', help='额外生成已挂载插件与插件配置夹具。')
    parser.add_argument('--login-free', action='store_true', help='本地预览免登录；仅用于 127.0.0.1。')
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix='javsp-next-', dir=args.fixture_parent) as temp:
        os.environ['JAVSP_WEB_DATA_DIR'] = temp
        os.environ['JAVSP_VENDOR_DIR'] = str(ROOT / 'vendor' / 'JavSP')
        os.environ.update(JAVSP_FNOS_BRIDGE_ENABLED='0', JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE='0',
                          JAVSP_FNOS_MEDIA_DIRS=':', JAVSP_FNOS_PATH_MAP='',
                          JAVSP_FNOS_TRIM_DB=str(Path(temp) / 'trimmedia.db'),
                          JAVSP_FNOS_TRIM_IMG_DIR=str(Path(temp) / 'trim-images'),
                          JAVSP_WEB_HEALTH_AUTO_PROBE='0')
        from javsp_web import server, storage
        import uvicorn

        if args.browse_root:
            server.IS_DOCKER = True
            server.CONTAINER_BROWSE_ROOT = args.browse_root.resolve()

        storage.save_update_settings({'check_enabled': False, 'auto_update': False})
        storage.upsert_user('preview', 'javsp-local-preview', 'operator')
        storage.upsert_user('preview-admin', 'javsp-local-preview', 'admin')
        if args.plugins:
            seed_plugins(Path(temp))
            allow_preview_plugins()
        if not args.empty:
            seed(Path(temp))
            if args.task_detail:
                seed_task_detail(Path(temp))
            if args.cover_edit:
                seed_cover_edit(Path(temp))
            if args.library_copy:
                seed_library_copy(Path(temp))
            if args.missing_covers:
                seed_missing_covers(Path(temp))
                install_media_fixture(Path(temp))
            if args.fc2_stills:
                seed_fc2_local_stills(Path(temp))
            if args.film_preview:
                seed_film_preview(Path(temp))
        preview_sources(Path(temp))
        if args.login_free:
            user = storage.find_user('preview-admin')
            if not user:
                raise SystemExit('preview-admin is missing')
            enable_login_free(server, user)
        print(f'Preview: http://127.0.0.1:{args.port}/next', flush=True)
        print(f'Fixture root: {Path(temp).as_posix()}', flush=True)
        uvicorn.run(server.app, host=args.host, port=args.port, proxy_headers=False)


if __name__ == '__main__':
    main()
