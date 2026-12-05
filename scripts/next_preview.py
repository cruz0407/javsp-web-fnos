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
    from javsp_web.task_store import catalog_discovery
    from javsp_web.storage import save_tasks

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
        artwork(fanart, (640, 360), number, (bg, accent), archive=archive)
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
        logs = [event('metadata', dvdid=dvdid, title=title, actress=actors, producer=producer,
                      publish_date=f'{year}-08-17', series=series, **extras), event('output', save_dir=str(folder),
                      poster_file=str(poster), fanart_file=str(fanart)),
                event('images', kind='cover', status='completed', done=1, total=1)]
        logs.extend(event('images', kind='fanart', status='completed', current=i, done=i, total=4)
                    for i in range(1, 4))
        logs.append(event('images', kind='fanart', status='duplicate', current=4, done=3, total=4))
        days = number - 1 if number <= len(FILMS) else len(FILMS) - number
        records.append(dict(id=f'preview-{number:03}', input_directory=str(video), status='succeeded',
                            source='manual', preset_id='default', preset_name='默认配置',
                            created_at=(newest_base + timedelta(days=days)).isoformat(), log_tail=logs,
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
                           'progress': {'metadata': {'dvdid': 'DEMO-001', 'title': name},
                                        'output': {'save_dir': str(folder)}}})


def preview_sources(root):
    """Exercise real discovery endpoints without third-party requests or real media."""
    import time
    from javsp_web import discovery, discovery_api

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
    cache = {'javdb:daily': dict(timestamp=now, items=fresh), 'javdb:weekly': dict(timestamp=now - 7200, items=expired),
             'fc2:monthly': dict(timestamp=now, items=market)}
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


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--port', type=int, default=8098)
    parser.add_argument('--host', default='127.0.0.1')
    parser.add_argument('--empty', action='store_true')
    parser.add_argument('--fixture-parent', type=Path)
    parser.add_argument('--browse-root', type=Path, help='测试用：以 Docker 模式把容器浏览根限制在该目录。')
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix='javsp-next-', dir=args.fixture_parent) as temp:
        os.environ['JAVSP_WEB_DATA_DIR'] = temp
        os.environ['JAVSP_VENDOR_DIR'] = str(ROOT / 'vendor' / 'JavSP')
        os.environ.update(JAVSP_FNOS_BRIDGE_ENABLED='0', JAVSP_FNOS_AUTO_SYNC_AFTER_SCRAPE='0',
                          JAVSP_FNOS_MEDIA_DIRS=':', JAVSP_FNOS_PATH_MAP='',
                          JAVSP_FNOS_TRIM_DB=str(Path(temp) / 'trimmedia.db'),
                          JAVSP_FNOS_TRIM_IMG_DIR=str(Path(temp) / 'trim-images'))
        from javsp_web import server, storage
        import uvicorn

        if args.browse_root:
            server.IS_DOCKER = True
            server.CONTAINER_BROWSE_ROOT = args.browse_root.resolve()

        storage.save_update_settings({'check_enabled': False, 'auto_update': False})
        storage.upsert_user('preview', 'javsp-local-preview', 'operator')
        storage.upsert_user('preview-admin', 'javsp-local-preview', 'admin')
        if not args.empty:
            seed(Path(temp))
        preview_sources(Path(temp))
        print(f'Preview: http://127.0.0.1:{args.port}/next', flush=True)
        print(f'Fixture root: {Path(temp).as_posix()}', flush=True)
        uvicorn.run(server.app, host=args.host, port=args.port, proxy_headers=False)


if __name__ == '__main__':
    main()
