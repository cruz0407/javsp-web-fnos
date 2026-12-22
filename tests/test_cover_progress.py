"""Offline regressions for actual cover filenames emitted by the scraper."""
import ast
import hashlib
import io
import logging
import os
from pathlib import Path
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from PIL import Image
from javsp_web import tasks


def still_image_bytes(url):
    """Deterministic artwork body so both still adapters detect the same duplicates."""
    digest = hashlib.sha256(url.encode()).digest()
    buffer = io.BytesIO()
    Image.new('RGB', (32, 48), tuple(digest[:3])).save(buffer, format='PNG')
    return buffer.getvalue()


def still_urls(host, prefix, count):
    return [f'https://{host}/{prefix}/{index}.jpg' for index in range(count)]


def still_scenarios():
    """One parameter set executed by both the core and the Web still adapters.

    outcomes: url -> 'fail' or ('same', other_url); every other URL returns its
    own distinct image.  failed positions and duplicate counts are 1-based.
    """
    bus = still_urls('stills.test', 'bus', 20)
    raw_javdb = ['https://c0.jdbstatic.com/covers/zn/ZN8vWP.jpg'] + [
        f'https://c0.jdbstatic.com/samples/zn/ZN8vWP_l_{index}.jpg' for index in range(21)]
    javdb = [url for url in raw_javdb if '/covers/' not in url and '_l_0.' not in url]
    library = still_urls('stills.test', 'lib', 20)

    first_five = still_urls('first.test', 'broken', 5)
    second_three = still_urls('second.test', 'still', 3)
    third_three = still_urls('third.test', 'still', 3)

    mirrored = still_urls('mirror.test', 'broken', 5)

    partial = still_urls('partial.test', 'still', 2)
    fallback = still_urls('partial.test', 'backup', 2)

    duplicated = still_urls('duplicate.test', 'still', 3)
    duplicate_backup = still_urls('duplicate.test', 'backup', 1)

    selected = still_urls('selected.test', 'still', 2)
    other_group = still_urls('selected.test', 'backup', 2)

    flat = still_urls('flat.test', 'still', 4)

    resumed = still_urls('resume.test', 'still', 3)
    resume_backup = still_urls('resume.test', 'backup', 2)

    disabled = still_urls('disabled.test', 'still', 4)
    disabled_backup = still_urls('disabled.test', 'backup', 2)

    return [
        {'name': 'fpre-251-20-22-20',
         'groups': [{'source': 'jabusfix', 'urls': bus},
                    {'source': 'javdbfix', 'urls': javdb},
                    {'source': 'javlibfix', 'urls': library}],
         'preview': bus + javdb + library,
         'existing': 0,
         'outcomes': {},
         'expect': {'calls': bus, 'total': 20, 'done': 20, 'failed': [], 'duplicates': 0,
                    'preview': bus, 'retry_calls': 0}},
        {'name': 'five-failures-then-shorter-group',
         'groups': [{'source': 'first', 'urls': first_five},
                    {'source': 'second', 'urls': second_three},
                    {'source': 'third', 'urls': third_three}],
         'preview': first_five + second_three + third_three,
         'existing': 0,
         'outcomes': {url: 'fail' for url in first_five},
         'expect': {'calls': first_five + second_three, 'total': 3, 'done': 3, 'failed': [],
                    'duplicates': 0, 'preview': second_three, 'retry_calls': 0}},
        {'name': 'overlapping-failed-urls-skip-the-mirror-group',
         'groups': [{'source': 'first', 'urls': first_five},
                    {'source': 'mirror', 'urls': list(first_five)},
                    {'source': 'third', 'urls': third_three}],
         'preview': first_five + third_three,
         'existing': 0,
         'outcomes': {url: 'fail' for url in first_five},
         'expect': {'calls': first_five + third_three, 'total': 3, 'done': 3, 'failed': [],
                    'duplicates': 0, 'preview': third_three, 'retry_calls': 0}},
        {'name': 'partial-gap-is-filled-from-the-backup-group',
         'groups': [{'source': 'primary', 'urls': partial},
                    {'source': 'backup', 'urls': fallback}],
         'preview': partial + fallback,
         'existing': 0,
         'outcomes': {partial[1]: 'fail'},
         'expect': {'calls': [partial[0], partial[1], fallback[0]], 'total': 2, 'done': 2,
                    'failed': [], 'duplicates': 0, 'preview': [partial[0], fallback[0]],
                    'retry_calls': 0}},
        {'name': 'duplicate-content-is-not-a-second-still',
         'groups': [{'source': 'duplicate', 'urls': duplicated},
                    {'source': 'backup', 'urls': duplicate_backup}],
         'preview': duplicated + duplicate_backup,
         'existing': 0,
         'outcomes': {duplicated[1]: ('same', duplicated[0]), duplicated[2]: 'fail'},
         'expect': {'calls': duplicated + duplicate_backup, 'total': 3, 'done': 2, 'failed': [],
                    'duplicates': 1, 'preview': [duplicated[0], duplicated[1], duplicate_backup[0]],
                    'retry_calls': 1}},
        {'name': 'recorded-selection-beats-a-larger-later-group',
         'groups': [{'source': 'selected', 'urls': selected},
                    {'source': 'backup', 'urls': other_group}],
         'preview': list(selected),
         'existing': 0,
         'outcomes': {},
         'expect': {'calls': selected, 'total': 2, 'done': 2, 'failed': [], 'duplicates': 0,
                    'preview': selected, 'retry_calls': 0}},
        {'name': 'flat-task-without-groups',
         'groups': [],
         'preview': list(flat),
         'existing': 0,
         'outcomes': {},
         'expect': {'calls': flat, 'total': 4, 'done': 4, 'failed': [], 'duplicates': 0,
                    'preview': flat, 'retry_calls': 0}},
        {'name': 'interrupted-gallery-resumes-the-missing-position',
         'groups': [{'source': 'resume', 'urls': resumed},
                    {'source': 'backup', 'urls': resume_backup}],
         'preview': list(resumed),
         'existing': 2,
         'outcomes': {},
         'expect': {'calls': [resumed[2]], 'total': 3, 'done': 3, 'failed': [], 'duplicates': 0,
                    'preview': resumed, 'retry_calls': 0}},
        {'name': 'disabled-stills-request-nothing',
         'groups': [{'source': 'disabled', 'urls': disabled},
                    {'source': 'backup', 'urls': disabled_backup}],
         'preview': disabled + disabled_backup,
         'existing': 0,
         'outcomes': {},
         'stills_enabled': False,
         'expect': {'calls': [], 'total': 0, 'done': 0, 'failed': [], 'duplicates': 0,
                    'preview': disabled + disabled_backup, 'retry_calls': 0}},
        {'name': 'missing-image-keeps-the-candidate-position',
         'groups': [{'source': 'partial', 'urls': partial},
                    {'source': 'backup', 'urls': fallback}],
         'preview': partial + fallback,
         'existing': 0,
         'outcomes': {partial[0]: 'fail', partial[1]: 'fail', fallback[0]: 'fail',
                      fallback[1]: 'fail'},
         'expect': {'calls': partial + fallback, 'total': 2, 'done': 0, 'failed': [1, 2],
                    'duplicates': 0, 'preview': partial, 'retry_calls': 4}},
    ]


STILL_SCENARIOS = still_scenarios()


class CoverProgressTests(unittest.TestCase):
    def test_cover_search_skips_disabled_modules_and_keeps_custom_sources(self):
        import contextlib
        import io

        disabled = {'airav', 'jav321', 'javbus', 'javdb'}
        custom = {'airavfix', 'jav321fix', 'jabusfix', 'javdbfix', 'javlibfix'}
        enabled = custom - {'airavfix', 'javlibfix'}
        imports = set()

        def fake_load(name, custom_path=None):
            imports.add(name)

            def parse_data(movie):
                movie.cover = f'https://example.com/{name}.jpg'

            return SimpleNamespace(parse_data=parse_data)

        def run_offline(command, *, env, **kwargs):
            output = io.StringIO()
            with patch.dict(os.environ, env, clear=True), patch.object(sys, 'argv', command[2:]), \
                    patch('javsp.crawler_sources.load_crawler', side_effect=fake_load), contextlib.redirect_stdout(output):
                exec(command[2], {})
            return SimpleNamespace(stdout=output.getvalue().encode())

        with tempfile.TemporaryDirectory() as temporary:
            folder = Path(temporary)
            for name in custom:
                (folder / f'{name}.py').write_text('# offline fixture', encoding='utf-8')
            task = {'id': 'disabled-cover-test', 'config_path': 'historical.yml'}
            with patch.object(tasks, 'CUSTOM_CRAWLERS_DIR', folder), \
                    patch.object(tasks, 'get_disabled_built_in_crawlers', return_value=disabled), \
                    patch.object(tasks, 'get_cookiecloud_settings', return_value={'enabled': False}), \
                    patch.object(tasks, '_task_cover_query', return_value='TEST-001'), \
                    patch.object(tasks, '_persist'), patch.dict(tasks._logs), \
                    patch.object(tasks.subprocess, 'run', side_effect=run_offline):
                tasks._search_google_cover(task)
            self.assertEqual(task['google_cover_search_status'], 'succeeded')
            self.assertTrue(enabled <= imports)
            self.assertFalse((custom - enabled) & imports)
            self.assertFalse(disabled & imports)
            self.assertFalse(disabled & {item['source'] for item in task['google_cover_candidates']})
            self.assertEqual({path.stem for path in folder.glob('*.py')}, custom)

    def test_cached_disabled_cover_is_hidden_and_cannot_be_selected(self):
        candidates = [{'id': 'old', 'source': 'airav', 'image_url': 'https://example.com/old.jpg'},
                      {'id': 'new', 'source': 'airavfix', 'image_url': 'https://example.com/new.jpg'}]
        task = {'id': 'old-cover', 'status': 'queued', 'google_cover_candidates': candidates}
        with patch.object(tasks, 'list_tasks', return_value=[dict(task)]), \
                patch.object(tasks, 'get_task_record', return_value=task), \
                patch.object(tasks, 'get_cover_path', return_value=None), \
                patch.object(tasks, 'get_disabled_built_in_crawlers', return_value={'airav'}):
            self.assertEqual(tasks.get_task('old-cover')['google_cover_candidates'], candidates[1:])
            self.assertIsNone(tasks.google_cover_thumbnail('old-cover', 'old'))
            self.assertFalse(tasks.select_google_cover('old-cover', 'old'))

    def test_queued_worker_migrates_stale_snapshot_before_loading_custom_once(self):
        from datetime import timedelta
        from javsp.datatype import Movie

        tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        functions = [node for node in tree.body if isinstance(node, ast.FunctionDef)
                     and node.name in {'import_crawlers', 'parallel_crawler'}]
        events = []
        config = SimpleNamespace(crawler=SimpleNamespace(selection={'normal': ['airav', 'airavfix', 'javdb'], 'fc2': ['airav']}),
                                 network=SimpleNamespace(retry=1, timeout=timedelta(seconds=1)))
        from javsp.web import exceptions
        import json
        import threading
        import time
        import requests
        from javsp.datatype import MovieInfo

        namespace = dict(os=os, json=json, Cfg=lambda: config, Movie=Movie, MovieInfo=MovieInfo, List=list,
                         logger=logging.getLogger('crawl-test'), progress_event=lambda *a, **k: events.append((a, k)),
                         progress_enabled=lambda: False, fallback_media_type_id=lambda: 'normal',
                         is_cid_media_type=lambda _: False, sys=sys, time=time, threading=threading,
                         requests=requests, tqdm=type('Unused', (), {}),
                         **{name: getattr(exceptions, name) for name in exceptions.__all__})
        exec(compile(ast.Module(body=functions, type_ignores=[]), 'crawler-import-test', 'exec'), namespace)
        with tempfile.TemporaryDirectory() as temporary, patch.dict(sys.modules), patch.object(sys, 'path', sys.path[:]):
            folder = Path(temporary)
            (folder / 'airavfix.py').write_text('def parse_data(movie): movie.title = "Custom result"\n', encoding='utf-8')
            with patch.dict(os.environ, {'JAVSP_WEB_CUSTOM_CRAWLERS_DIR': temporary, 'JAVSP_WEB_DISABLED_BUILT_INS': '["javdbfix"]'}):
                namespace['import_crawlers']()
                movie = Movie('TEST-001')
                movie.data_src = 'normal'
                result = namespace['parallel_crawler'](movie)
        self.assertEqual(config.crawler.selection, {'normal': ['airavfix'], 'fc2': ['airavfix']})
        self.assertEqual(list(result), ['airavfix'])
        self.assertEqual(result['airavfix'].title, 'Custom result')
        self.assertEqual([entry['name'] for _, entry in events if entry.get('status') == 'running'], ['airavfix'])
        self.assertTrue(any('javdbfix' in entry.get('message', '') for _, entry in events))

    def test_landscape_crop_is_cropped_not_rotated(self):
        tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        function = next(node for node in tree.body if isinstance(node, ast.FunctionDef) and node.name == 'process_poster')
        config = SimpleNamespace(summarizer=SimpleNamespace(cover=SimpleNamespace(
            crop=SimpleNamespace(on_id_pattern=[]), add_label=False)))
        namespace = dict(Movie=object, Image=Image, Cfg=lambda: config,
                         get_cropper=lambda _: SimpleNamespace(crop=lambda image: image.crop((0, 0, 2, 2))))
        exec(compile(ast.Module(body=[function], type_ignores=[]), 'poster-test', 'exec'), namespace)
        with tempfile.TemporaryDirectory() as temporary:
            source = Path(temporary) / 'fanart.png'
            target = Path(temporary) / 'poster.png'
            image = Image.new('RGB', (800, 438), 'black')
            image.putpixel((0, 0), (255, 0, 0))
            image.save(source)
            movie = SimpleNamespace(info=SimpleNamespace(uncensored=False, label='TEST-001', cover=''),
                                    data_src='normal', fanart_file=source, poster_file=target)
            namespace['process_poster'](movie)
            with Image.open(target) as poster:
                self.assertEqual(poster.size, (378, 538))
                self.assertLess(poster.width, poster.height)
                self.assertEqual(poster.getpixel((0, 0)), (0, 0, 0))
            Image.new('RGB', (320, 180), 'black').save(source)
            namespace['process_poster'](movie)
            with Image.open(target) as poster:
                self.assertEqual(poster.size, (320, 180))

    def test_translated_template_names_are_sanitized_and_colliding_images_cannot_overwrite(self):
        from javsp.file import get_remaining_path_len, replace_illegal_chars
        from javsp.func import split_by_punc
        from javsp.organization import OrganizationTransaction

        tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        functions = [node for node in tree.body if isinstance(node, ast.FunctionDef)
                     and node.name in {'generate_names', 'get_pic_path'}]
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            config = SimpleNamespace(summarizer=SimpleNamespace(
                move_files=True, path=SimpleNamespace(max_actress_count=4, output_folder_pattern=str(root / '{title}'),
                                                     basename_pattern='{num}'),
                default=SimpleNamespace(actress=''), nfo=SimpleNamespace(title_pattern='{title}', basename_pattern='{num}'),
                fanart=SimpleNamespace(basename_pattern='{title}'), cover=SimpleNamespace(basename_pattern='{title}')))
            translated = '译名/另一个'
            info = SimpleNamespace(actress=[], title_break=[translated], ori_title_break=['Original'],
                                   get_info_dic=lambda: dict(num='TEST-001', label='TEST', title=translated, rawtitle='Original'))
            movie = SimpleNamespace(info=info, files=[str(root / 'video.mp4')], attr_str='')
            namespace = dict(Movie=object, os=os, Cfg=lambda: config, replace_illegal_chars=replace_illegal_chars,
                             get_remaining_path_len=get_remaining_path_len, split_by_punc=split_by_punc,
                             logger=logging.getLogger('cover-test'))
            exec(compile(ast.Module(body=functions, type_ignores=[]), 'artwork-names', 'exec'), namespace)
            namespace['generate_names'](movie)
            safe = root / replace_illegal_chars(translated)
            self.assertEqual(Path(movie.fanart_file), safe / f'{safe.name}.jpg')
            self.assertEqual(movie.poster_file, movie.fanart_file)
            suffix_path = namespace['get_pic_path']
            self.assertEqual(suffix_path(movie.fanart_file, 'https://test/a.PNG?x=.gif'), str(safe / f'{safe.name}.PNG'))
            self.assertEqual(suffix_path(movie.fanart_file, 'https://test/a.evil/next?q=.png'), movie.fanart_file)
            with OrganizationTransaction(safe, 'always') as tx:
                with tx.image_partial(movie.fanart_file) as partial:
                    Image.new('RGB', (20, 20), 'blue').save(partial, format='JPEG')
                    tx.publish_image(partial, movie.fanart_file)
                with self.assertRaises(FileExistsError), tx.image_partial(movie.poster_file):
                    self.fail('second image acquired the same final filename')
                with self.assertRaises(ValueError), tx.image_partial(safe / '..' / 'escape.jpg'):
                    self.fail('image escaped the output directory')
                tx.commit()
            self.assertTrue(Path(movie.fanart_file).is_file())

    def run_scraper(self, folder, extension, poster_error=False, move_files=False, preview_pics=None, manual_fanart=False,
                    preview_pic_groups=None, stills_fetcher=None, plugin_stage=None, stills_enabled=None):
        from javsp.datatype import Movie
        (folder / 'TEST-001.mp4').write_bytes(b'video')
        if manual_fanart:
            Image.new('RGB', (800, 538), 'blue').save(folder / 'fanart.jpg')
            (folder / '.javsp-manual-fanart.json').write_text('{}', encoding='utf-8')
        self.cover_calls = []
        info = SimpleNamespace(dvdid='TEST-001', cid=None, title='Test', actress=[], director=None,
                               producer=None, publisher=None, publish_date=None, serial='示例系列',
                               plot='示例简介', score='8.1', duration=118, genre_norm=['剧情', '海边'],
                               big_covers=[], covers=['https://example.test/cover'], preview_pics=[], cover=None)
        info.preview_pics = preview_pics or []
        info.preview_pic_groups = preview_pic_groups or []
        movie = SimpleNamespace(files=[str(folder / 'TEST-001.mp4')], dvdid='TEST-001', cid=None,
                                data_src='normal', info=info, save_dir=str(folder),
                                fanart_file=str(folder / 'fanart.jpg'), poster_file=str(folder / 'poster.jpg'),
                                nfo_file=str(folder / 'movie.nfo'), new_paths=[], rename_files=Mock(),
                                prepare_organization=Mock(return_value=True), organization_preexisting=False,
                                organization_replaced=False)
        movie.basename='TEST-001';movie.part_numbers=[]
        movie.organization_paths=lambda:Movie.organization_paths(movie)
        movie.organization_conflicts=lambda dst:Movie.organization_conflicts(movie,dst)
        config = SimpleNamespace(translator=SimpleNamespace(engine=None),
                                summarizer=SimpleNamespace(cover=SimpleNamespace(highres=False),
                                    extra_fanarts=SimpleNamespace(enabled=bool(preview_pics) if stills_enabled is None else stills_enabled,
                                                                  scrap_interval=SimpleNamespace(total_seconds=lambda: 0)),
                                    move_files=move_files, existing_file_policy='never',
                                    path=SimpleNamespace(hard_link=False), download_subtitles=False),
                                 crawler=SimpleNamespace(selection={'normal': []}))
        events = []
        def download_cover(urls, target, *, transaction, **kwargs):
            self.cover_calls.append((urls, target))
            path = Path(target).with_suffix(extension)
            source = folder / ('source' + extension)
            Image.new('RGB', (24, 36), 'blue').save(source)
            download(str(source), path, transaction=transaction)
            return info.covers[0], str(path)

        def process_poster(movie, output):
            if not manual_fanart:
                # Cover completion is only reported after the poster publishes;
                # the still gallery may already be downloading in parallel.
                self.assertFalse(any(stage == 'images' and event.get('kind') == 'cover'
                                     and event.get('status') == 'completed'
                                     for stage, event in events))
            if poster_error:
                raise OSError('poster write failed')
            with Image.open(movie.fanart_file) as image:
                image.save(output, format=Image.registered_extensions()[extension])
        namespace = dict(os=os, Cfg=lambda: config, logger=logging.getLogger('cover-test'),
                         tqdm=lambda *args, **kwargs: args[0] if args else Mock(),
                         progress_enabled=lambda: True,
                         progress_event=lambda stage, **kwargs: events.append((stage, kwargs)),
                         fallback_media_type_id=lambda: 'normal', parallel_crawler=lambda *args: [info],
                         info_summary=lambda *args: True, generate_names=lambda *args: None,
                         download_cover=download_cover, process_poster=process_poster, write_nfo=Mock())
        from javsp.web.base import download
        from javsp.image import valid_pic, get_pic_size
        self.stills_calls = []

        def download_still(url, destination, **kwargs):
            self.stills_calls.append(url)
            if stills_fetcher is not None:
                return stills_fetcher(url, destination, **kwargs)
            return download(url, destination, **kwargs)

        namespace.update(download=download_still, valid_pic=valid_pic, get_pic_size=get_pic_size,
                         get_fmt_size=lambda *args: 'test', time=SimpleNamespace(sleep=lambda _: None,
                         strftime=lambda *args: '', gmtime=lambda *args: None))
        tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        function = next(node for node in tree.body if isinstance(node, ast.FunctionDef) and node.name == 'RunNormalMode')
        exec(compile(ast.Module(body=[function], type_ignores=[]), 'RunNormalMode', 'exec'), namespace)
        if plugin_stage is None:
            self.assertEqual(namespace['RunNormalMode']([movie]), [movie])
        else:
            with patch.dict(os.environ, {'JAVSP_WEB_DATA_DIR': str(Path(plugin_stage).parent)}), \
                    patch('javsp_web.sakura_scrape.collect', return_value=(None, Path(plugin_stage))):
                self.assertEqual(namespace['RunNormalMode']([movie]), [movie])
        self.last_info = info
        return events

    def run_stills_scenario(self, scenario, folder, preview):
        outcomes = scenario['outcomes']

        def fetch(url, destination, **kwargs):
            outcome = outcomes.get(url, 'ok')
            if outcome == 'fail':
                raise OSError('剧照下载失败')
            data = still_image_bytes(url if outcome == 'ok' else outcome[1])
            path = Path(destination)
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(data)
            accept = kwargs.get('accept')
            if accept is not None and not accept(path):
                path.unlink(missing_ok=True)
            return {'total': 1}

        events = self.run_scraper(folder, '.png', preview_pics=preview,
                                  preview_pic_groups=[dict(group) for group in scenario['groups']],
                                  stills_fetcher=fetch, stills_enabled=scenario.get('stills_enabled'))
        fanart = [event for stage, event in events if stage == 'images' and event.get('kind') == 'fanart']
        last = fanart[-1] if fanart else {}
        return {
            'calls': list(self.stills_calls),
            'total': last.get('total', 0),
            'done': last.get('done', 0),
            'failed': sorted(event['current'] for event in fanart if event.get('status') == 'failed'),
            'duplicates': sum(1 for event in fanart if event.get('status') == 'duplicate'),
            'preview': list(self.last_info.preview_pics),
        }

    def test_shared_stills_scenario_table(self):
        for scenario in STILL_SCENARIOS:
            with self.subTest(scenario=scenario['name']), tempfile.TemporaryDirectory() as temporary:
                folder = Path(temporary)
                gallery = folder / 'extrafanart'
                gallery.mkdir()
                existing = scenario['existing']
                for index in range(existing):
                    (gallery / f'{index}.png').write_bytes(still_image_bytes(scenario['preview'][index]))
                trace = self.run_stills_scenario(scenario, folder, scenario['preview'])
                expected = {key: value for key, value in scenario['expect'].items()
                            if key != 'retry_calls'}
                # Primary-group downloads now overlap in a bounded pool, so the
                # request call set is compared order-insensitively; the recorded
                # preview/failed/duplicates assertions below stay exact and lock
                # the deterministic candidate-order verdict.
                self.assertEqual(sorted(trace['calls']), sorted(expected.pop('calls')))
                self.assertEqual({k: v for k, v in trace.items() if k != 'calls'}, expected)
                for position in trace['failed']:
                    self.assertFalse((gallery / f'{position - 1}.png').is_file(), scenario['name'])
                self.assertEqual(len(list(gallery.glob('*.png'))), trace['done'], scenario['name'])
                retried = self.run_stills_scenario(scenario, folder, trace['preview'])
                self.assertEqual(len(retried['calls']), scenario['expect']['retry_calls'])
                self.assertEqual((retried['total'], retried['done']), (trace['total'], trace['done']))
                self.assertEqual((retried['failed'], retried['duplicates']),
                                 (trace['failed'], trace['duplicates']))

    def test_manual_fanart_marker_preserves_bytes_and_skips_download(self):
        with tempfile.TemporaryDirectory() as temporary:
            folder = Path(temporary)
            events = self.run_scraper(folder, '.jpg', manual_fanart=True)
            self.assertEqual(self.cover_calls, [])
            with Image.open(folder / 'fanart.jpg') as image:
                self.assertEqual(image.size, (800, 538))
            self.assertTrue((folder / '.javsp-manual-fanart.json').is_file())
            completed = [event for stage, event in events if stage == 'images' and event.get('kind') == 'cover'
                         and event.get('status') == 'completed']
            self.assertTrue(any(event.get('manual_fanart') for event in completed))

    def test_actual_paths_are_persisted_before_completion_with_or_without_move(self):
        import json
        for extension in ('.png', '.jpg', '.webp'):
            for move_files in (False, True):
                with self.subTest(extension=extension, move_files=move_files), tempfile.TemporaryDirectory() as temporary:
                    folder = Path(temporary)
                    events = self.run_scraper(folder, extension, move_files=move_files)
                    completed = next(i for i, (stage, event) in enumerate(events)
                                     if stage == 'images' and event.get('status') == 'completed')
                    output = [event for stage, event in events[:completed] if stage == 'output'][-1]
                    self.assertEqual(events[completed][1]['path'], output['poster_file'])
                    self.assertEqual(output['poster_file'], str(folder / ('poster' + extension)))
                    self.assertEqual(output['fanart_file'], str(folder / ('fanart' + extension)))
                    record = {}
                    for stage, event in events:
                        tasks._capture_task_artwork_event(record, 'JAVSP_PROGRESS ' + json.dumps(event | {'stage': stage}))
                    self.assertEqual(record['image_output'], output)
                    self.assertTrue(Path(output['poster_file']).is_file())

    def test_metadata_event_publishes_series_and_detail_fields(self):
        with tempfile.TemporaryDirectory() as temporary:
            events = self.run_scraper(Path(temporary), '.png')
        metadata = [event for stage, event in events if stage == 'metadata' and event.get('title')]
        self.assertEqual(metadata[-1]['series'], '示例系列')
        self.assertEqual(metadata[-1]['plot'], '示例简介')
        self.assertEqual(metadata[-1]['score'], '8.1')
        self.assertEqual(metadata[-1]['duration'], 118)
        self.assertEqual(metadata[-1]['genre'], ['剧情', '海边'])

    def test_poster_failure_never_reports_completed_cover(self):
        with tempfile.TemporaryDirectory() as temporary:
            events = self.run_scraper(Path(temporary), '.png', poster_error=True)
            self.assertEqual(list(Path(temporary).rglob('*.part')), [])
        statuses = [event['status'] for stage, event in events if stage == 'images' and event.get('kind') == 'cover']
        self.assertEqual(statuses, ['downloading', 'failed'])

    def test_placeholder_samples_emit_failures_without_success_count(self):
        fixture = ROOT / 'tests/fixtures/dmm-now-printing.jpg'
        with tempfile.TemporaryDirectory() as temporary, tempfile.TemporaryDirectory() as sources:
            first, second = Path(sources) / 'first.jpg', Path(sources) / 'second.jpg'
            first.write_bytes(fixture.read_bytes())
            second.write_bytes(fixture.read_bytes())
            events = self.run_scraper(Path(temporary), '.png', preview_pics=[str(first), str(second)])
            self.assertEqual(list(Path(temporary).glob('extrafanart/*')), [])
        images = [event for stage, event in events if stage == 'images' and event.get('kind') == 'fanart']
        self.assertEqual([event['current'] for event in images if event.get('status') == 'failed'], [1, 2])
        self.assertTrue(all(event.get('done') == 0 for event in images))


    def test_identical_stills_from_distinct_sources_publish_once(self):
        with tempfile.TemporaryDirectory() as temporary, tempfile.TemporaryDirectory() as sources:
            first, second = Path(sources) / 'first.jpg', Path(sources) / 'second.jpg'
            Image.new('RGB', (32, 48), 'blue').save(first)
            second.write_bytes(first.read_bytes())
            recompressed = Path(sources) / 'small.webp'
            distinct = Path(sources) / 'other.jpg'
            Image.new('RGB', (64, 96), 'blue').save(recompressed, quality=45)
            Image.new('RGB', (32, 48), 'red').save(distinct)
            folder = Path(temporary)
            self.run_scraper(folder, '.png', preview_pics=list(map(str, (first, second, recompressed, distinct))))
            self.assertEqual(len(list(folder.glob('extrafanart/*'))), 2)

    def make_stills(self, folder, *specs):
        paths = []
        for name, size, color in specs:
            path = Path(folder) / name
            Image.new('RGB', size, color).save(path, format='JPEG')
            paths.append(str(path))
        return paths

    def test_crawler_group_with_most_usable_stills_downloads_alone(self):
        with tempfile.TemporaryDirectory() as temporary, tempfile.TemporaryDirectory() as sources:
            first = self.make_stills(sources, ('a1.jpg', (32, 48), 'red'), ('a2.jpg', (32, 48), 'red'))
            second = self.make_stills(sources, ('b1.jpg', (32, 48), 'blue'), ('b2.jpg', (33, 48), 'green'),
                                      ('b3.jpg', (34, 48), 'yellow'))
            folder = Path(temporary)
            events = self.run_scraper(folder, '.png', preview_pics=first + second, preview_pic_groups=[
                {'source': 'first', 'urls': first}, {'source': 'second', 'urls': second}])
            self.assertEqual(sorted(self.stills_calls), sorted(second))
            self.assertEqual(len(list((folder / 'extrafanart').glob('*'))), 3)
            downloading = [event for stage, event in events
                           if stage == 'images' and event.get('kind') == 'fanart' and event.get('status') == 'downloading']
            self.assertEqual(len(downloading), 3)

    def test_equal_group_sizes_keep_crawler_priority(self):
        with tempfile.TemporaryDirectory() as temporary, tempfile.TemporaryDirectory() as sources:
            first = self.make_stills(sources, ('a1.jpg', (32, 48), 'red'), ('a2.jpg', (32, 48), 'red'))
            second = self.make_stills(sources, ('b1.jpg', (32, 48), 'blue'), ('b2.jpg', (33, 48), 'green'))
            self.run_scraper(Path(temporary), '.png', preview_pics=first + second, preview_pic_groups=[
                {'source': 'first', 'urls': first}, {'source': 'second', 'urls': second}])
            self.assertEqual(sorted(self.stills_calls), sorted(first))

    def test_group_url_deduplication_changes_the_ranking(self):
        with tempfile.TemporaryDirectory() as temporary, tempfile.TemporaryDirectory() as sources:
            first = self.make_stills(sources, ('a1.jpg', (32, 48), 'red'))
            second = self.make_stills(sources, ('b1.jpg', (32, 48), 'blue'), ('b2.jpg', (33, 48), 'green'))
            self.run_scraper(Path(temporary), '.png', preview_pics=first + second, preview_pic_groups=[
                {'source': 'first', 'urls': [first[0], first[0]]}, {'source': 'second', 'urls': second}])
            self.assertEqual(sorted(self.stills_calls), sorted(second))

    def test_partial_group_failure_fills_only_the_gap(self):
        with tempfile.TemporaryDirectory() as temporary, tempfile.TemporaryDirectory() as sources:
            broken = str(Path(sources) / 'missing.jpg')
            first = self.make_stills(sources, ('a1.jpg', (32, 48), 'red'))
            second = self.make_stills(sources, ('b1.jpg', (32, 48), 'blue'), ('b2.jpg', (33, 48), 'green'))
            folder = Path(temporary)
            self.run_scraper(folder, '.png', preview_pics=first + [broken] + second, preview_pic_groups=[
                {'source': 'first', 'urls': [first[0], broken]}, {'source': 'second', 'urls': second}])
            self.assertEqual(sorted(self.stills_calls), sorted([first[0], broken, second[0]]))
            self.assertEqual(self.stills_calls[-1], second[0])
            self.assertEqual(len(list((folder / 'extrafanart').glob('*'))), 2)

    def test_unusable_group_switches_to_the_next_source(self):
        with tempfile.TemporaryDirectory() as temporary, tempfile.TemporaryDirectory() as sources:
            broken = [str(Path(sources) / name) for name in ('missing1.jpg', 'missing2.jpg')]
            second = self.make_stills(sources, ('b1.jpg', (32, 48), 'blue'), ('b2.jpg', (33, 48), 'green'))
            folder = Path(temporary)
            self.run_scraper(folder, '.png', preview_pics=broken + second, preview_pic_groups=[
                {'source': 'first', 'urls': broken}, {'source': 'second', 'urls': second}])
            self.assertEqual(sorted(self.stills_calls), sorted(broken + second))
            self.assertEqual(len(list((folder / 'extrafanart').glob('*'))), 2)

    def test_fpre_251_record_downloads_only_the_largest_source_group(self):
        import hashlib
        bus = [f'https://awsimgsrc.dmm.co.jp/pics_dig/digital/video/fpre00251/fpre00251jp-{index}.jpg'
               for index in range(1, 21)]
        raw_javdb = ['https://c0.jdbstatic.com/covers/zn/ZN8vWP.jpg'] + [
            f'https://c0.jdbstatic.com/samples/zn/ZN8vWP_l_{index}.jpg' for index in range(21)]
        javdb = [url for url in raw_javdb if '/covers/' not in url and '_l_0.' not in url]
        library = [f'https://pics.dmm.co.jp/digital/video/fpre00251/fpre00251jp-{index}.jpg'
                   for index in range(1, 21)]
        groups = [{'source': 'jabusfix', 'urls': bus}, {'source': 'javdbfix', 'urls': javdb},
                  {'source': 'javlibfix', 'urls': library}]
        flat = bus + raw_javdb + library
        self.assertEqual((len(flat), [len(group['urls']) for group in groups]), (62, [20, 20, 20]))

        def fetch(url, destination, **kwargs):
            digest = hashlib.sha256(url.encode()).digest()
            Path(destination).parent.mkdir(parents=True, exist_ok=True)
            Image.new('RGB', (32, 48), tuple(digest[:3])).save(destination, format='PNG')
            kwargs['accept'](destination)
            return {'total': 1}

        with tempfile.TemporaryDirectory() as temporary:
            folder = Path(temporary)
            events = self.run_scraper(folder, '.png', preview_pics=flat, preview_pic_groups=groups,
                                      stills_fetcher=fetch)
            self.assertEqual(sorted(self.stills_calls), sorted(bus))
            self.assertEqual(len(list((folder / 'extrafanart').glob('*'))), 20)
        totals = {event.get('total') for stage, event in events
                  if stage == 'images' and event.get('kind') == 'fanart'}
        self.assertEqual(totals, {20})
        first_sources = next(event for stage, event in events if stage == 'image_sources')
        self.assertEqual(first_sources['preview_pics'], bus)
        self.assertEqual([len(group['urls']) for group in first_sources['preview_pic_groups']], [20, 20, 20])
        import json
        record = {}
        for stage, event in events:
            tasks._capture_task_artwork_event(record, 'JAVSP_PROGRESS ' + json.dumps(event | {'stage': stage}))
        self.assertEqual(len(record['image_sources']['preview_pics']), 20)
        self.assertEqual([len(group['urls']) for group in record['image_sources']['preview_pic_groups']],
                         [20, 20, 20])

    def test_shorter_second_group_success_stops_before_the_third(self):
        with tempfile.TemporaryDirectory() as temporary, tempfile.TemporaryDirectory() as sources:
            broken = [str(Path(sources) / f'missing{index}.jpg') for index in range(5)]
            second = self.make_stills(sources, ('b1.jpg', (32, 48), 'blue'), ('b2.jpg', (33, 48), 'green'),
                                      ('b3.jpg', (34, 48), 'yellow'))
            third = self.make_stills(sources, ('c1.jpg', (35, 48), 'cyan'), ('c2.jpg', (36, 48), 'magenta'),
                                     ('c3.jpg', (37, 48), 'orange'))
            folder = Path(temporary)
            events = self.run_scraper(folder, '.png', preview_pics=broken + second + third, preview_pic_groups=[
                {'source': 'first', 'urls': broken}, {'source': 'second', 'urls': second},
                {'source': 'third', 'urls': third}])
            self.assertEqual(sorted(self.stills_calls), sorted(broken + second))
            self.assertEqual(len(list((folder / 'extrafanart').glob('*'))), 3)
            last = [event for stage, event in events if stage == 'image_sources'][-1]
            self.assertEqual(last['preview_pics'], second)
            self.assertEqual([len(group['urls']) for group in last['preview_pic_groups']], [5, 3, 3])

    def test_first_event_uses_the_first_group_and_filters_plugin_images(self):
        with tempfile.TemporaryDirectory() as temporary, tempfile.TemporaryDirectory() as sources:
            stage = Path(sources) / 'stage'
            stage.mkdir()
            secret = stage / 'secret.jpg'
            Image.new('RGB', (32, 48), 'white').save(secret, format='JPEG')
            public = self.make_stills(sources, ('a1.jpg', (32, 48), 'red'), ('b1.jpg', (33, 48), 'blue'),
                                      ('b2.jpg', (34, 48), 'green'))
            groups = [{'source': 'plugin', 'urls': [str(secret), public[0]]},
                      {'source': 'backup', 'urls': public[1:]}]
            events = self.run_scraper(Path(temporary), '.png', preview_pics=[str(secret), *public],
                                      preview_pic_groups=groups, plugin_stage=stage)
            first = next(event for stage, event in events if stage == 'image_sources')
            self.assertEqual(first['preview_pics'], [public[0]])
            self.assertEqual(first['preview_pic_groups'], [
                {'source': 'plugin', 'urls': [public[0]]},
                {'source': 'backup', 'urls': public[1:]}])

    def test_image_source_groups_survive_progress_capture(self):
        import json
        event = {'stage': 'image_sources', 'cover_urls': [], 'preview_pics': ['https://example.test/a.jpg', 'https://example.test/b.jpg'],
                 'preview_pic_groups': [{'source': 'source_a', 'urls': ['https://example.test/a.jpg', 'https://example.test/b.jpg']},
                                        {'source': 'source_b', 'urls': []}]}
        line = 'JAVSP_PROGRESS ' + json.dumps(event)
        record = {}
        self.assertTrue(tasks._capture_task_artwork_event(record, line))
        self.assertEqual(record['image_sources']['preview_pic_groups'],
                         [{'source': 'source_a', 'urls': ['https://example.test/a.jpg', 'https://example.test/b.jpg']}])
        self.assertEqual(tasks._task_progress(record, [])['image_sources']['preview_pic_groups'],
                         record['image_sources']['preview_pic_groups'])
        self.assertEqual(tasks._progress_from_logs([line])['image_sources']['preview_pic_groups'],
                         record['image_sources']['preview_pic_groups'])

    def test_duplicate_within_the_chosen_group_never_scans_another_source(self):
        with tempfile.TemporaryDirectory() as temporary, tempfile.TemporaryDirectory() as sources:
            first = self.make_stills(sources, ('a1.jpg', (32, 48), 'red'))
            copy = Path(sources) / 'a2.jpg'
            copy.write_bytes(Path(first[0]).read_bytes())
            second = self.make_stills(sources, ('b1.jpg', (32, 48), 'blue'), ('b2.jpg', (33, 48), 'green'))
            folder = Path(temporary)
            events = self.run_scraper(folder, '.png', preview_pics=first + [str(copy)] + second, preview_pic_groups=[
                {'source': 'first', 'urls': first + [str(copy)]}, {'source': 'second', 'urls': second}])
            self.assertEqual(self.stills_calls, first + [str(copy)])
            self.assertEqual(len(list((folder / 'extrafanart').glob('*'))), 1)
            duplicates = [event['current'] for stage, event in events
                          if stage == 'images' and event.get('kind') == 'fanart' and event.get('status') == 'duplicate']
            self.assertEqual(duplicates, [2])


if __name__ == '__main__':
    unittest.main()
