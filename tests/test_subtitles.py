from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch


class SubtitleTests(unittest.TestCase):
    def test_subtitle_cat_fallback_saves_matching_chinese_track(self):
        from javsp_web import subtitles
        from unittest.mock import Mock

        with tempfile.TemporaryDirectory() as root:
            video = Path(root) / 'ABC-123.mp4'
            video.touch()
            pages = [Mock(status_code=200, content=body) for body in (
                b'<a href="subs/1/OTHER-123.html">Recommendations</a>',
                b'<a href="subs/1/ABC-123.html">Film</a>',
                b'<a href="/subs/1/ABC-123-en.srt">English</a><a href="/subs/1/ABC-123-zh-CN.srt">Chinese</a>',
            )]
            text = '1\n00:00:01,000 --> 00:00:02,000\n中文字幕\n'
            with patch.object(subtitles, '_search', return_value=[]), \
                 patch.object(subtitles.requests, 'get', side_effect=pages) as get, \
                 patch.object(subtitles, '_download', return_value=text) as download, \
                 patch.object(subtitles, '_refresh', return_value=1):
                messages = subtitles.sync_subtitles([('ABC-123', [str(video)])], diagnostics=True)
            self.assertEqual([call.kwargs['params'] for call in get.call_args_list[:2]],
                             [{'search': 'ABC-123'}, {'search': 'abc-123'}])
            download.assert_called_once_with('https://www.subtitlecat.com/subs/1/ABC-123-zh-CN.srt', '.srt')
            self.assertIn('字幕查询 ABC-123 迅雷返回 0 条，筛选后 0 条', messages)
            self.assertTrue(any('命中 0 个详情页' in message for message in messages))
            self.assertTrue(any('找到 1 个中文链接' in message for message in messages))
            self.assertEqual(video.with_suffix('.srt').read_text(encoding='utf-8'), text)
            self.assertIn('字幕已下载：ABC-123.srt（Subtitle Cat）', messages)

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

    def test_ass_candidates_rank_before_srt(self):
        from javsp_web import subtitles

        base = 'https://subtitle.v.geilijiasu.com/'
        candidates = [{'name': 'IPX-216.' + ext, 'url': base + filename, 'languages': ['简体']}
                      for ext, filename in [('srt', 'first.srt'), ('srt', 'second.srt'), ('ass', 'track.ass')]]
        self.assertEqual(subtitles._candidates('IPX-216', candidates),
                         [(base + 'track.ass', '.ass', False), (base + 'first.srt', '.srt', False), (base + 'second.srt', '.srt', False)])

    def test_chinese_filename_used_when_language_metadata_is_empty(self):
        from javsp_web import subtitles

        base = 'https://subtitle.v.geilijiasu.com/'
        names = ['MKMP-770-subtitlenexus-sakura-2606-ja-demo.srt', 'MKMP-770-zh-CN.srt']
        candidates = [{'name': name, 'url': base + name, 'languages': ['']} for name in names]
        self.assertEqual(subtitles._candidates('MKMP-770', candidates), [(base + names[1], '.srt', False)])

    def test_untagged_srt_requires_chinese_dialogue(self):
        from javsp_web import subtitles

        base = 'https://subtitle.v.geilijiasu.com/'
        candidates = [{'name': 'MKMP-770.srt', 'url': base + name} for name in ('first.srt', 'second.srt')]
        timing = '1\n00:00:01,000 --> 00:00:02,000\n'
        chinese = '今天我們一起去看電影然後回家。' * 8 + '\n山田さん'
        with tempfile.TemporaryDirectory() as root:
            video = Path(root) / 'MKMP-770.mp4'
            video.touch()
            with patch.object(subtitles, '_search', return_value=candidates), \
                 patch.object(subtitles, '_download', side_effect=[timing + '今日は映画を見に行きます。', timing + chinese]), \
                 patch.object(subtitles, '_refresh', return_value=1):
                subtitles.sync_subtitles([('MKMP-770', [str(video)])])
            self.assertEqual(video.with_suffix('.srt').read_text(encoding='utf-8'), timing + chinese)

    def test_incremental_id_tries_next_ass_after_garbled_candidate(self):
        from javsp_web import subtitles

        base = 'https://subtitle.v.geilijiasu.com/'
        candidates = [{'name': 'IPX-216.' + ext, 'url': base + name, 'languages': ['简体']}
                      for ext, name in [('srt', 'ok.srt'), ('ass', 'bad.ass'), ('ass', 'ok.ass')]]
        with tempfile.TemporaryDirectory() as root:
            video = Path(root) / 'IPX-216.mp4'
            video.touch()

            def get(url, **kwargs):
                from unittest.mock import MagicMock
                response = MagicMock(status_code=200)
                response.__enter__.return_value = response
                dialogue = '坏\ufffd' if url.endswith('bad.ass') else '中文字幕'
                response.iter_content.return_value = [f'[Events]\nDialogue: 0,0:00:01.00,0:00:02.00,Default,,0,0,0,,{dialogue}'.encode()]
                return response

            with patch.object(subtitles, '_search', return_value=candidates) as search, \
                 patch.object(subtitles.requests, 'get', side_effect=get) as download, \
                 patch.object(subtitles, '_refresh', return_value=1):
                subtitles.sync_subtitles([('ipx216', [str(video)])])
            search.assert_called_once_with('IPX-216')
            self.assertEqual([call.args[0] for call in download.call_args_list], [base + 'bad.ass', base + 'ok.ass'])
            self.assertIn('中文字幕', video.with_suffix('.ass').read_text(encoding='utf-8'))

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
