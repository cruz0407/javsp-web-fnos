"""展示面封面刷新：JavSP 列表/详情、缩略图缓存与飞牛目标路径版本。

只使用 ABC-123 / XYZ-456 合成影片、临时目录与临时 SQLite，不访问 NAS，
不触发真实同步，不读取任何真实影片图片。

红测（修复前应失败）锁定四条展示链：
- 同一路径、同尺寸、同 mtime 换图后，缩略图 ETag/derivative 仍是旧图；
- 记录里的 poster 路径已失效时，列表/详情不再扫描磁盘上的有效 poster；
- 记录仍指向旧 cover 时，较新的 poster 不会成为列表/详情首图；
- 飞牛目标 WebP 按 item guid 固定复用路径，换图后路径不变，旧版本也不会清理。
"""
from __future__ import annotations

import io
import json
import os
import sqlite3
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from PIL import Image

from javsp_web import artwork, storage, tasks
from javsp_web.fnos_bridge import config as bridge_config
from javsp_web.fnos_bridge import runner
from javsp_web.fnos_bridge import state as sync_state
from javsp_web.fnos_bridge.runner import run_once
from tests.test_fnos_poster_refresh import NFO, create_db


class Request:
    """Minimal request surface used by artwork.image_response."""

    def __init__(self, version: str = "", if_none_match: str | None = None):
        self.query_params = {'v': version} if version else {}
        self.headers = {'if-none-match': if_none_match} if if_none_match else {}


def pixels(response) -> tuple[int, int, int]:
    with Image.open(io.BytesIO(response.body)) as image:
        return image.convert('RGB').getpixel((0, 0))


class DisplayArtworkTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        old = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(old):
                self.enterContext(patch.object(storage, name, self.root / value.relative_to(old)))
        self.enterContext(patch.object(tasks, 'DATA_DIR', self.root))
        self.enterContext(patch.object(tasks, '_TASK_COVERS_DIR', self.root / 'task-covers'))
        self.enterContext(patch.object(artwork, 'DATA_DIR', self.root))
        self.folder = self.root / 'ABC-123'
        self.folder.mkdir(parents=True)
        self.video = self.folder / 'ABC-123.mp4'
        self.video.write_bytes(b'video')
        self.poster = self.folder / 'poster.png'

    def write_png(self, path: Path, color, size=(120, 180)) -> Path:
        Image.new('RGB', size, color).save(path, 'PNG')
        return path

    def save_task(self, **values):
        record = {
            'id': 'one', 'created_at': '2026-12-14T00:00:00+00:00', 'status': 'succeeded',
            'input_directory': str(self.video), 'file_name': 'ABC-123',
        }
        record.update(values)
        storage.save_tasks([record])
        return record

    def test_same_size_same_mtime_replacement_invalidates_etag_and_thumbnail(self):
        self.write_png(self.poster, (200, 30, 30))
        first = artwork.image_response(self.poster, Request('v1'), thumbnail=True)
        self.assertEqual(first.status_code, 200)
        self.assertEqual(pixels(first), (200, 30, 30))
        before = os.stat(self.poster)

        self.write_png(self.poster, (30, 200, 30))
        self.assertEqual(os.stat(self.poster).st_size, before.st_size,
                         '夹具必须生成同尺寸文件')
        os.utime(self.poster, ns=(before.st_atime_ns, before.st_mtime_ns))

        stale = artwork.image_response(
            self.poster, Request('v2', if_none_match=first.headers['etag']), thumbnail=True)
        self.assertEqual(stale.status_code, 200,
                         '换图后不能再用旧 ETag 返回 304，否则浏览器继续显示旧图')
        self.assertNotEqual(stale.headers['etag'], first.headers['etag'])
        green = pixels(stale)
        self.assertGreater(green[1], green[0] + 50,
                           '缩略图缓存必须按新内容重新生成')

    def test_unchanged_request_stays_304_and_rewrites_nothing(self):
        self.write_png(self.poster, (200, 30, 30))
        first = artwork.image_response(self.poster, Request('v1'), thumbnail=True)
        derivative = next((self.root / 'thumbnails').glob('*.jpg'))
        before = derivative.stat().st_mtime_ns

        same = artwork.image_response(
            self.poster, Request('v1', if_none_match=first.headers['etag']), thumbnail=True)
        self.assertEqual(same.status_code, 304)
        self.assertEqual(derivative.stat().st_mtime_ns, before,
                         '未变化的展示请求不应重写缩略图')

    def test_missing_recorded_poster_falls_back_to_disk_poster(self):
        self.write_png(self.poster, (200, 30, 30))
        self.save_task(image_output={
            'save_dir': str(self.folder), 'poster_file': str(self.folder / 'gone.jpg')})

        self.assertEqual(tasks.get_cover_path('one', 0), self.poster,
                         '记录的 poster 缺失时列表/详情必须回退到磁盘上的 poster')
        self.assertEqual(tasks._artwork_availability(tasks.get_task('one'), {
            'save_dir': str(self.folder), 'poster_file': str(self.folder / 'gone.jpg')}
        )['cover_count'], 1)

    def test_newer_poster_wins_over_stale_recorded_cover(self):
        cover = self.write_png(self.folder / 'cover.png', (30, 30, 200))
        old = os.stat(cover)
        self.write_png(self.poster, (200, 30, 30))
        os.utime(cover, ns=(old.st_atime_ns, old.st_mtime_ns))
        os.utime(self.poster, ns=(old.st_atime_ns + 10_000_000_000,
                                  old.st_mtime_ns + 10_000_000_000))
        self.save_task(image_output={
            'save_dir': str(self.folder), 'poster_file': str(cover)})

        self.assertEqual(tasks.get_cover_path('one', 0), self.poster,
                         '较新的 poster 必须成为列表/详情首图，而不是记录里的旧 cover')

    def test_manual_override_is_preserved_when_a_newer_poster_exists(self):
        manual = self.write_png(self.folder / 'manual-cover.png', (90, 90, 90))
        newer = self.write_png(self.poster, (200, 30, 30))
        stamp = os.stat(manual)
        os.utime(newer, ns=(stamp.st_atime_ns + 20_000_000_000,
                            stamp.st_mtime_ns + 20_000_000_000))
        self.save_task(artwork_override={'cover': [str(manual)]},
                       image_output={'save_dir': str(self.folder), 'poster_file': str(self.poster)})

        self.assertEqual(tasks.get_cover_path('one', 0), manual,
                         '手工选图优先于磁盘上更新的刮削 poster')


class FnosVersionedTargetTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.data = self.root / 'data'
        self.data.mkdir()
        old_data = storage.DATA_DIR
        for name, value in list(vars(storage).items()):
            if isinstance(value, Path) and value.is_relative_to(old_data):
                self.enterContext(patch.object(storage, name, self.data / value.relative_to(old_data)))
        self.media = self.root / 'media'
        self.folder = self.media / 'ABC-123'
        self.folder.mkdir(parents=True)
        self.video = self.folder / 'ABC-123.mp4'
        self.video.write_bytes(b'video-synthetic')
        self.nfo = self.folder / 'movie.nfo'
        self.nfo.write_text(NFO, encoding='utf-8')
        self.img = self.root / 'img'
        self.img.mkdir()
        self.db = self.root / 'trimmedia.db'
        create_db(self.db)
        self.reset_items()
        self.settings = bridge_config.BridgeSettings(
            enabled=True,
            media_dirs=[str(self.media)],
            path_map={str(self.media): '/host'},
            trim_db=str(self.db),
            trim_img_dir=str(self.img),
            cron='5 2 * * *',
            download_actor_images=False,
            backup_db=False,
            plot_backfill_enabled=False,
            sync_subtitles=False,
        )

    def reset_items(self, rows=None) -> None:
        con = sqlite3.connect(self.db)
        con.execute('DELETE FROM item')
        for guid, kind, path in rows or [
            ('guid-film', 'Video', '/host/ABC-123/ABC-123.mp4'),
            ('guid-dir', 'Directory', '/host/ABC-123'),
        ]:
            con.execute('INSERT INTO item (guid,type,path,title) VALUES (?,?,?,?)',
                        (guid, kind, path, '旧标题'))
        con.commit()
        con.close()

    def fetch(self, query, params=()):
        con = sqlite3.connect(self.db)
        con.row_factory = sqlite3.Row
        try:
            return con.execute(query, params).fetchall()
        finally:
            con.close()

    def poster_ref(self, guid: str) -> str:
        row = self.fetch('SELECT posters FROM item WHERE guid=?', (guid,))
        return str(row[0]['posters'] or '') if row else ''

    def target(self, relative: str) -> Path:
        return self.img / relative.lstrip('/')

    def write_image(self, name: str, color, size=(60, 90), fmt='PNG') -> Path:
        path = self.folder / name
        Image.new('RGB', size, color).save(path, fmt)
        return path

    def target_pixels(self, relative: str) -> tuple[int, int, int]:
        with Image.open(self.target(relative)) as image:
            return image.convert('RGB').getpixel((0, 0))

    def assert_green(self, relative: str) -> None:
        red, green, _ = self.target_pixels(relative)
        self.assertGreater(green, red + 50, '目标图内容不是新的绿色海报')

    def assert_blue(self, relative: str) -> None:
        _, green, blue = self.target_pixels(relative)
        self.assertGreater(blue, green + 50, '目标图内容不是新的蓝色封面')

    def run_sync(self, **kwargs):
        return run_once(self.settings, lambda _: None, **kwargs)

    def baseline(self):
        return self.run_sync(mode='full')

    def versioned_files(self):
        return sorted(path.name for path in self.img.rglob('*.webp'))

    def test_changed_content_gets_new_version_path_and_prunes_old_file(self):
        poster = self.write_image('poster.png', (200, 30, 30))
        self.baseline()
        first = self.poster_ref('guid-film')
        self.assertTrue(first.endswith('.webp'))
        self.assertEqual(self.poster_ref('guid-dir'), first)
        before = os.stat(poster)

        self.write_image('poster.png', (30, 200, 30))
        self.assertEqual(os.stat(poster).st_size, before.st_size,
                         '夹具必须生成同尺寸文件')
        os.utime(poster, ns=(before.st_atime_ns, before.st_mtime_ns))

        sync_state.enqueue([str(self.video)], 'scrape')
        summary = self.run_sync(mode='scrape-batch', paths=[str(self.video)])

        self.assertEqual(summary['updated'], 1)
        second = self.poster_ref('guid-film')
        self.assertNotEqual(second, first, '换图后飞牛目标路径必须带新内容版本')
        self.assertEqual(self.poster_ref('guid-dir'), second,
                         '目录行与影片行必须同时换到新版本路径')
        self.assert_green(second)
        self.assertFalse(self.target(first).exists(), '旧版本目标图必须清理')
        self.assertEqual(len(self.versioned_files()), 1, '旧版本不能无限累积')
        entries = {str(row['nfo_path']): row for row in sync_state.entries()}
        stamp = json.loads(entries[str(self.nfo.absolute())]['artwork'])['poster']
        self.assertEqual(stamp['rel'], second)
        self.assertEqual(second, runner._artwork_relative('guid-film', 'poster', int(stamp['ver'])),
                         '写入戳必须记录版本，供后续同步判断路径是否已是最新')

    def test_unchanged_sync_reuses_the_same_version_path(self):
        self.write_image('poster.png', (200, 30, 30))
        self.baseline()
        first = self.poster_ref('guid-film')
        before = self.target(first).stat().st_mtime_ns
        files = self.versioned_files()
        update_time = self.fetch('SELECT update_time FROM item WHERE guid=?',
                                 ('guid-film',))[0]['update_time']

        self.run_sync(mode='full')

        self.assertEqual(self.poster_ref('guid-film'), first)
        self.assertEqual(self.target(first).stat().st_mtime_ns, before,
                         '未变化的封面不应重复编码/写入')
        self.assertEqual(self.versioned_files(), files, '未变化的封面不应新增版本文件')
        self.assertEqual(self.fetch('SELECT update_time FROM item WHERE guid=?',
                                    ('guid-film',))[0]['update_time'], update_time,
                         '未变化的同步不能刷新飞牛的 update_time')

    def test_missing_target_is_repaired_in_place(self):
        self.write_image('poster.png', (200, 30, 30))
        self.baseline()
        reference = self.poster_ref('guid-film')
        self.target(reference).unlink()

        summary = self.run_sync(mode='manual')

        self.assertEqual(summary['found'], 1)
        self.assertEqual(self.poster_ref('guid-film'), reference,
                         '目标缺失时按现有版本路径补回，不额外制造版本')
        self.assertTrue(self.target(reference).is_file())
        self.assertEqual(self.versioned_files(), [Path(reference).name])

    def test_switching_to_another_poster_source_versions_and_prunes(self):
        self.write_image('poster.png', (200, 30, 30))
        self.baseline()
        first = self.poster_ref('guid-film')

        (self.folder / 'poster.png').unlink()
        self.write_image('cover.png', (30, 30, 200))
        self.run_sync(mode='full')

        second = self.poster_ref('guid-film')
        self.assertNotEqual(second, first, '换用另一份 poster 时目标版本必须变化')
        self.assert_blue(second)
        self.assertFalse(self.target(first).exists())
        self.assertEqual(len(self.versioned_files()), 1)

    def test_legacy_stamp_migrates_after_restart_and_removes_stale_target(self):
        """升级/重启后旧写入戳仍指向固定路径，同步必须迁走旧路径并清掉旧文件。"""
        poster = self.write_image('poster.png', (200, 30, 30))
        self.baseline()
        legacy = runner._artwork_relative('guid-film', 'poster')
        self.assertNotEqual(legacy, self.poster_ref('guid-film'),
                            '夹具必须复现无版本后缀的旧路径')
        runner._write_webp(str(poster), str(self.img), legacy)
        stamp = {
            'rel': legacy, 'w': 60, 'h': 90,
            'src': runner._file_marker(str(poster)),
            'hash': runner._file_digest(str(poster)),
            'tgt': runner._artwork_target_marker(str(self.img), legacy),
            'refs': ['guid-film', 'guid-dir'],
        }
        con = sqlite3.connect(sync_state.state_path())
        con.execute('UPDATE entries SET artwork=?', (json.dumps({'poster': stamp}),))
        con.commit()
        con.close()
        con = sqlite3.connect(self.db)
        con.execute('UPDATE item SET posters=?', (legacy,))
        con.commit()
        con.close()

        summary = self.run_sync(mode='manual')

        self.assertEqual(summary['updated'], 1, '旧路径版本必须在增量运行里迁移')
        current = self.poster_ref('guid-film')
        self.assertNotEqual(current, legacy, '旧固定路径不能继续被引用')
        self.assertTrue(Path(current).stem.startswith('poster-guid-film-'))
        self.assertEqual(self.poster_ref('guid-dir'), current)
        self.assertFalse(self.target(legacy).exists(), '旧缓存路径对应的文件必须清理')
        self.assertEqual(self.versioned_files(), [Path(current).name])

        before = self.target(current).stat().st_mtime_ns
        self.run_sync(mode='manual')
        self.assertEqual(self.poster_ref('guid-film'), current)
        self.assertEqual(self.target(current).stat().st_mtime_ns, before,
                         '迁移完成后重启同步不应再次编码')

    def test_another_film_keeps_its_target_when_one_poster_changes(self):
        other = self.media / 'XYZ-456'
        other.mkdir()
        (other / 'XYZ-456.mp4').write_bytes(b'video-synthetic-second')
        (other / 'movie.nfo').write_text(NFO, encoding='utf-8')
        Image.new('RGB', (60, 90), (30, 30, 200)).save(other / 'poster.png', 'PNG')
        con = sqlite3.connect(self.db)
        con.execute("INSERT INTO item (guid,type,path,title) VALUES "
                    "('guid-second','Video','/host/XYZ-456/XYZ-456.mp4','合成二')")
        con.commit()
        con.close()
        self.write_image('poster.png', (200, 30, 30))
        self.baseline()
        first = self.poster_ref('guid-film')
        second = self.poster_ref('guid-second')
        self.assertNotEqual(first, second, '不同影片不能共享同一个目标路径')
        self.assert_blue(second)
        second_file = self.target(second)
        second_bytes, second_mtime = second_file.read_bytes(), second_file.stat().st_mtime_ns

        before = os.stat(self.folder / 'poster.png')
        self.write_image('poster.png', (30, 200, 30))
        self.assertEqual(os.stat(self.folder / 'poster.png').st_size, before.st_size,
                         '夹具必须生成同尺寸文件')
        os.utime(self.folder / 'poster.png',
                 ns=(before.st_atime_ns, before.st_mtime_ns))
        sync_state.enqueue([str(self.video)], 'scrape')
        summary = self.run_sync(mode='scrape-batch', paths=[str(self.video)])

        self.assertEqual(summary['updated'], 1)
        current = self.poster_ref('guid-film')
        self.assertNotEqual(current, first)
        self.assert_green(current)
        self.assertFalse(self.target(first).exists(), '换图后旧版本目标图必须清理')
        self.assertEqual(self.poster_ref('guid-second'), second,
                         '另一部影片的封面路径不能被改动')
        self.assertEqual(second_file.read_bytes(), second_bytes,
                         '另一部影片的目标图不能被重写')
        self.assertEqual(second_file.stat().st_mtime_ns, second_mtime)
        self.assertEqual(len(self.versioned_files()), 2, '每部影片只保留当前版本')

    def test_manual_poster_source_is_never_modified_by_sync(self):
        poster = self.write_image('poster.png', (200, 30, 30))
        self.baseline()
        first = self.poster_ref('guid-film')

        Image.new('RGB', (60, 90), (30, 200, 30)).save(poster, 'PNG')
        manual_bytes = poster.read_bytes()
        self.run_sync(mode='full')

        self.assertEqual(poster.read_bytes(), manual_bytes,
                         '同步只能写飞牛目标副本，不能改动手工图源文件')
        second = self.poster_ref('guid-film')
        self.assertNotEqual(second, first)
        self.assert_green(second)
        self.assertFalse(self.target(first).exists())
        self.assertEqual(len(self.versioned_files()), 1)


if __name__ == '__main__':
    unittest.main()