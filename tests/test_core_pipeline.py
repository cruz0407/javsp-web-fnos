"""Real NFO/image/organization pipeline with no crawler or network I/O."""
import ast
import logging
import os
import sys
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace as NS
from unittest.mock import Mock,patch
from PIL import Image

from threading import Event
ROOT=Path(__file__).resolve().parents[1]
sys.path.insert(0,str(ROOT/'vendor/JavSP'))
from javsp.datatype import Movie,MovieInfo
from javsp.nfo import write_nfo
from javsp.web.base import download as download_image


class CorePipelineTests(unittest.TestCase):
    def run_pipeline(self,move,policy='never',publish_fail=False,nfo_fail=False,parallel=False,live=False,cover_fail=False,manual_cover=False):
        self.root=Path(self.enterContext(tempfile.TemporaryDirectory()))
        incoming=self.root/'incoming';incoming.mkdir();source=incoming/'TEST-001.mp4';source.write_bytes(b'video')
        output=self.root/'output' if move else incoming;output.mkdir(exist_ok=True)
        movie=Movie('TEST-001');movie.files=[str(source)];movie.basename='TEST-001';movie.save_dir=str(output)
        for field,name in [('nfo_file','movie.nfo'),('fanart_file','fanart.jpg'),('poster_file','poster.jpg')]:setattr(movie,field,str(output/name))
        info=MovieInfo('TEST-001');info.title='New title';info.nfo_title='New title';info.covers=['https://example.test/cover'];info.big_covers=[];info.preview_pics=[];info.get_info_dic=lambda:{};movie.info=info
        old=output/'movie.nfo';old.write_bytes(b'<movie><title>Original</title></movie>')
        for kind in ('poster','fanart'):Image.new('RGB',(10,10),'red').save(output/(kind+'.jpg'))
        if manual_cover: (output/'.javsp-manual-cover.json').write_text('{}', encoding='utf-8')
        before={p.name:p.read_bytes() for p in output.iterdir() if p.is_file()}
        config=NS(translator=NS(engine=None),crawler=NS(selection={'normal':[]},ai_enabled=False),summarizer=NS(
            existing_file_policy=policy,move_files=move,cover=NS(highres=False),extra_fanarts=NS(enabled=False),path=NS(hard_link=False),
            nfo=NS(custom_genres_fields=[],custom_tags_fields=[])))
        events=[]
        translation_finished = Event()
        subtitle_started = Event()
        config.summarizer.download_subtitles = parallel
        if live:
            config.summarizer.extra_fanarts = NS(enabled=True, scrap_interval=NS(total_seconds=lambda: 0))
            info.preview_pics = ['first', 'broken', 'last']
        if parallel:
            config.translator.engine = 'google'

        cover_source = self.root / 'source-cover.jpg'
        if cover_fail:
            cover_source.write_bytes(b'invalid image')
        else:
            Image.new('RGB', (10, 10), 'blue').save(cover_source)

        def translate(info):
            self.assertTrue(subtitle_started.wait(2))
            info.nfo_title = 'Translated title'
            translation_finished.set()
            return True

        def cover(urls,target,*,transaction,**kw):
            if parallel:
                self.assertTrue(translation_finished.is_set(), 'final naming must wait for translation')
            download_image(str(cover_source), target, transaction=transaction)
            return urls[0],target
        def poster(movie, output):
            with Image.open(movie.fanart_file) as image:image.save(output, format='JPEG')
        nfo_writes = []
        def writer(info,path):
            nfo_writes.append(info.nfo_title)
            if nfo_fail:raise OSError('NFO failure')
            return write_nfo(info,path)
        namespace=dict(os=os,Cfg=lambda:config,logger=logging.getLogger('core-pipeline'),tqdm=lambda *a,**kw:a[0] if a else Mock(),
            progress_enabled=lambda:True,progress_event=lambda stage,**values:events.append((stage,values)),fallback_media_type_id=lambda:'normal',
            parallel_crawler=lambda *a:{'stub':info},info_summary=lambda *a:True,generate_names=lambda *a:None,download_cover=cover,process_poster=poster,write_nfo=writer)
        namespace['translate_movie_info'] = translate
        if live:
            self.enterContext(patch.dict(os.environ, {'JAVSP_WEB_DATA_DIR': str(self.root)}))
            def download(url, destination, **kwargs):
                # Cover and still downloads overlap in the bounded pool now; every
                # image already reported as published must still be readable,
                # inside the output directory and covered by the organize lock.
                for stage, values in list(events):
                    if stage != 'images' or not values.get('path'):
                        continue
                    self.assertTrue(Path(values['path']).is_relative_to(output))
                    self.assertTrue((output / '.javsp-organize.lock').is_file())
                    with Image.open(values['path']) as image:
                        image.load()
                if url == 'broken':
                    raise OSError('still unavailable')
                asset = self.root / (url + '.png')
                Image.new('RGB', (20, 20), 'green' if url == 'first' else 'purple').save(asset)
                return download_image(str(asset), destination, **kwargs)
            namespace.update(download=download, get_fmt_size=str,
                             get_pic_size=lambda path: (20, 20), time=NS(sleep=lambda _: None, strftime=lambda *_: '', gmtime=lambda _: None))
        def subtitle_search(identifier):
            subtitle_started.set()
            return [{'name': identifier + '.srt', 'languages': ['简体'],
                     'url': 'https://subtitle.v.geilijiasu.com/test.srt'}]

        if parallel:
            self.enterContext(patch.dict(os.environ, {'JAVSP_WEB_DATA_DIR': str(self.root)}))
            self.enterContext(patch('javsp_web.subtitles._search', side_effect=subtitle_search))
            self.enterContext(patch('javsp_web.subtitles._download', return_value='test subtitle'))
        tree=ast.parse((ROOT/'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'));node=next(n for n in tree.body if isinstance(n,ast.FunctionDef) and n.name=='RunNormalMode')
        exec(compile(ast.Module(body=[node],type_ignores=[]),'RunNormalMode','exec'),namespace)
        real_link=os.link
        def link(src,dst):
            if publish_fail and Path(dst)==output/'TEST-001.mp4':raise OSError('publish failure')
            return real_link(src,dst)
        with patch('javsp.nfo.Cfg',return_value=config),patch('javsp.organization.os.link',side_effect=link):
            if publish_fail or nfo_fail:
                with self.assertRaises(RuntimeError):namespace['RunNormalMode']([movie])
            else:namespace['RunNormalMode']([movie])
        if parallel:
            self.assertEqual(nfo_writes, ['Translated title'])
        self.assertEqual(list(output.rglob('*.part')), [])
        return source,output,before,events

    def test_publishes_readable_images_atomically_under_the_organize_lock(self):
        for cover_fail in (False, True):
            with self.subTest(cover_fail=cover_fail):
                _, output, before, events = self.run_pipeline(False, live=True, cover_fail=cover_fail)
                published = sorted((values['kind'], Path(values['path']).name)
                                   for stage, values in events
                                   if stage == 'images' and values.get('path'))
                self.assertEqual(published,
                                 sorted(([] if cover_fail else [('cover', 'poster.jpg')]) +
                                        [('fanart', '0.png'), ('fanart', '2.png')]))
                self.assertEqual(sorted(path.name for path in (output / 'extrafanart').iterdir()), ['0.png', '2.png'])
                self.assertEqual(list(output.rglob('*.part')), [])
                if cover_fail:
                    self.assertEqual((output / 'fanart.jpg').read_bytes(), before['fanart.jpg'])
                    self.assertEqual((output / 'poster.jpg').read_bytes(), before['poster.jpg'])

    def test_final_naming_waits_for_translation_while_subtitles_run_independently(self):
        _, output, _, _ = self.run_pipeline(False, parallel=True)
        self.assertIn('Translated title', (output / 'movie.nfo').read_text())
        self.assertEqual((output / 'TEST-001.srt').read_text(), 'test subtitle')
        self.assertEqual(Image.open(output / 'poster.jpg').getpixel((0, 0)), (0, 0, 254))

    def test_no_move_refresh_keeps_existing_behavior_and_commits_atomically(self):
        source,output,before,events=self.run_pipeline(False)
        self.assertTrue(source.exists());self.assertIn('New title',(output/'movie.nfo').read_text())
        self.assertNotEqual((output/'poster.jpg').read_bytes(),before['poster.jpg'])
        self.assertFalse(list(output.glob('.javsp-txn-*')))

    def test_manual_cover_marker_preserves_the_poster_but_still_refreshes_metadata(self):
        source,output,before,events=self.run_pipeline(False,manual_cover=True)
        self.assertTrue(source.exists())
        self.assertEqual((output/'poster.jpg').read_bytes(),before['poster.jpg'])
        self.assertEqual((output/'fanart.jpg').read_bytes(),before['fanart.jpg'])
        self.assertIn('New title',(output/'movie.nfo').read_text())
        cover_events=[values for stage,values in events if stage=='images' and values.get('kind')=='cover']
        self.assertTrue(cover_events and cover_events[-1].get('manual_cover') is True)

    def test_nfo_failure_preserves_existing_assets_and_video(self):
        source,output,before,events=self.run_pipeline(True,'always',nfo_fail=True,live=True)
        self.assertTrue(source.exists())
        for name,content in before.items():self.assertEqual((output/name).read_bytes(),content)
        self.assertFalse(any(stage=='file_organizer' for stage,_ in events))
        self.assertEqual(list(output.glob('extrafanart/*.png')), [])

    def test_commit_failure_preserves_existing_assets_and_video(self):
        source,output,before,events=self.run_pipeline(True,'always',publish_fail=True,live=True)
        self.assertTrue(source.exists())
        for name,content in before.items():self.assertEqual((output/name).read_bytes(),content)
        self.assertFalse(any(stage=='file_organizer' for stage,_ in events))
        self.assertEqual(list(output.glob('extrafanart/*.png')), [])


if __name__=='__main__':unittest.main()
