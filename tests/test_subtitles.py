from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch


class SubtitleTests(unittest.TestCase):
    def test_saved_subtitle_result_reaches_task_progress(self):
        from javsp_web.tasks import _task_list_summary, _task_progress

        result = {'status': 'finished', 'messages': ['字幕已下载：影片.srt', '飞牛已接受媒体库刷新请求']}
        task = {'subtitle_progress': result}
        task['progress'] = _task_progress(task, [])
        self.assertEqual(_task_list_summary(task)['progress']['subtitles'], result)

    def test_writes_verified_srt_beside_final_video_before_refresh(self):
        from javsp_web import subtitles

        with tempfile.TemporaryDirectory() as root:
            video = Path(root) / 'Renamed film.mp4'
            video.touch()
            destination = video.with_suffix('.srt')
            url = 'https://subtitle.v.geilijiasu.com/sample.srt'
            text = '1\n00:00:01,000 --> 00:00:02,000\n中文字幕\n'
            candidates = [{'url': url, 'ext': 'srt', 'name': name, 'languages': ['简体']}
                          for name in ('ABC-1234.srt', 'ABC-123 CD1.srt', 'ABC-123.srt')]

            def refresh(videos):
                self.assertEqual(videos, [video])
                self.assertEqual(destination.read_text(encoding='utf-8'), text)
                return 1

            with patch.object(subtitles, '_search', return_value=candidates), \
                 patch.object(subtitles, '_download', return_value=text) as download, \
                 patch.object(subtitles, '_refresh', side_effect=refresh) as scan:
                messages = subtitles.sync_subtitles([('ABC-123', [str(video)])])
                download.assert_called_once_with(url, '.srt')
                scan.assert_called_once_with([video])
                self.assertIn('飞牛字幕已登记 1 条', messages)

    def test_selects_unique_ass_when_srt_versions_are_ambiguous(self):
        from javsp_web import subtitles

        base = 'https://subtitle.v.geilijiasu.com/'
        candidates = [{'name': 'IPX-216.' + ext, 'url': base + filename, 'languages': ['简体']}
                      for ext, filename in [('srt', 'first.srt'), ('srt', 'second.srt'), ('ass', 'track.ass')]]
        self.assertEqual(subtitles._candidate('IPX-216', candidates), (base + 'track.ass', '.ass'))
        self.assertEqual(subtitles._candidate('IPX-216', candidates[:2]), (base + 'first.srt', '.srt'))

    def test_existing_subtitle_and_split_movie_do_not_trigger_download(self):
        from javsp_web import subtitles

        with tempfile.TemporaryDirectory() as root:
            video = Path(root) / 'ABC-123.mp4'
            video.touch()
            video.with_suffix('.zh.ass').write_text('existing', encoding='utf-8')
            parts = [Path(root) / f'DEF-123-CD{i}.mp4' for i in (1, 2)]
            for part in parts:
                part.touch()
            with patch.object(subtitles, '_search') as search:
                subtitles.sync_subtitles([('ABC-123', [str(video)]), ('DEF-123', list(map(str, parts)))])
                search.assert_not_called()

    def test_database_registration_is_idempotent(self):
        import sqlite3
        from contextlib import closing
        from javsp_web.fnos_bridge.trimdb import TrimDB

        with tempfile.TemporaryDirectory() as root:
            folder = Path(root)
            database = folder / 'trimmedia.db'
            with closing(sqlite3.connect(database)) as conn:
                conn.executescript('''CREATE TABLE item_media (guid TEXT, path TEXT);
                    INSERT INTO item_media VALUES ('movie', '/nas/Film.mp4');
                    CREATE TABLE media_stream (guid TEXT PRIMARY KEY, media_guid TEXT, title TEXT,
                    origin_filename TEXT, filepath TEXT, codec_name TEXT, codec_type TEXT,
                    "index" INTEGER, language TEXT, is_external INTEGER, status INTEGER, ext1 INTEGER,
                    create_time INTEGER, update_time INTEGER);''')
            pairs = [(folder / 'Film.mp4', folder / 'Film.ass')]
            with TrimDB(str(database), folder, path_map={folder.as_posix(): '/nas'}) as db:
                self.assertEqual(db.register_subtitles(pairs), 1)
                self.assertEqual(db.register_subtitles(pairs), 0)
                self.assertEqual(tuple(db.conn.execute('SELECT media_guid, filepath, codec_name FROM media_stream').fetchone()),
                                 ('movie', '/nas/Film.ass', 'ass'))
            self.assertEqual(len(list(folder.glob('*.bak'))), 1)
