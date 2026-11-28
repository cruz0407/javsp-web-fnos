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


class CorePipelineTests(unittest.TestCase):
    def run_pipeline(self,move,policy='never',publish_fail=False,nfo_fail=False,parallel=False):
        self.root=Path(self.enterContext(tempfile.TemporaryDirectory()))
        incoming=self.root/'incoming';incoming.mkdir();source=incoming/'TEST-001.mp4';source.write_bytes(b'video')
        output=self.root/'output' if move else incoming;output.mkdir(exist_ok=True)
        movie=Movie('TEST-001');movie.files=[str(source)];movie.basename='TEST-001';movie.save_dir=str(output)
        for field,name in [('nfo_file','movie.nfo'),('fanart_file','fanart.jpg'),('poster_file','poster.jpg')]:setattr(movie,field,str(output/name))
        info=MovieInfo('TEST-001');info.title='New title';info.nfo_title='New title';info.covers=['https://example.test/cover'];info.big_covers=[];info.preview_pics=[];info.get_info_dic=lambda:{};movie.info=info
        old=output/'movie.nfo';old.write_bytes(b'<movie><title>Original</title></movie>')
        for kind in ('poster','fanart'):Image.new('RGB',(10,10),'red').save(output/(kind+'.jpg'))
        before={p.name:p.read_bytes() for p in output.iterdir() if p.is_file()}
        config=NS(translator=NS(engine=None),crawler=NS(selection={'normal':[]},ai_enabled=False),summarizer=NS(
            existing_file_policy=policy,move_files=move,cover=NS(highres=False),extra_fanarts=NS(enabled=False),path=NS(hard_link=False),
            nfo=NS(custom_genres_fields=[],custom_tags_fields=[])))
        events=[]
        cover_started = Event()
        subtitle_started = Event()
        config.summarizer.download_subtitles = parallel
        if parallel:
            config.translator.engine = 'google'

        def translate(info):
            self.assertTrue(cover_started.wait(1), 'cover must start before translation returns')
            self.assertTrue(subtitle_started.wait(1))
            info.nfo_title = 'Translated title'
            return True
        def cover(urls,target,**kw):
            cover_started.set()
            Image.new('RGB',(10,10),'blue').save(target)
            return urls[0],target
        def poster(movie):
            with Image.open(movie.fanart_file) as image:image.save(movie.poster_file)
        def writer(info,path):
            if nfo_fail:raise OSError('NFO failure')
            return write_nfo(info,path)
        namespace=dict(os=os,Cfg=lambda:config,logger=logging.getLogger('core-pipeline'),tqdm=lambda *a,**kw:a[0] if a else Mock(),
            progress_enabled=lambda:True,progress_event=lambda stage,**values:events.append((stage,values)),fallback_media_type_id=lambda:'normal',
            parallel_crawler=lambda *a:{'stub':info},info_summary=lambda *a:True,generate_names=lambda *a:None,download_cover=cover,process_poster=poster,write_nfo=writer)
        namespace['translate_movie_info'] = translate
        def subtitle_search(identifier):
            self.assertTrue(original_nfo_written.is_set())
            subtitle_started.set()
            return [{'name': identifier + '.srt', 'languages': ['简体'],
                     'url': 'https://subtitle.v.geilijiasu.com/test.srt'}]

        original_nfo_written = Event()
        def staged_writer(info, path):
            result = writer(info, path)
            if Path(path).name == 'original.nfo':
                original_nfo_written.set()
            return result
        namespace['write_nfo'] = staged_writer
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
        return source,output,before,events

    def test_download_overlaps_translation_before_publishing(self):
        _, output, _, _ = self.run_pipeline(False, parallel=True)
        self.assertIn('Translated title', (output / 'movie.nfo').read_text())
        self.assertEqual((output / 'TEST-001.srt').read_text(), 'test subtitle')
        self.assertEqual(Image.open(output / 'poster.jpg').getpixel((0, 0)), (0, 0, 254))

    def test_no_move_refresh_keeps_existing_behavior_and_commits_atomically(self):
        source,output,before,events=self.run_pipeline(False)
        self.assertTrue(source.exists());self.assertIn('New title',(output/'movie.nfo').read_text())
        self.assertNotEqual((output/'poster.jpg').read_bytes(),before['poster.jpg'])
        self.assertFalse(list(output.glob('.javsp-txn-*')))

    def test_nfo_failure_preserves_existing_assets_and_video(self):
        source,output,before,events=self.run_pipeline(True,'always',nfo_fail=True)
        self.assertTrue(source.exists())
        for name,content in before.items():self.assertEqual((output/name).read_bytes(),content)
        self.assertFalse(any(stage=='file_organizer' for stage,_ in events))

    def test_commit_failure_preserves_existing_assets_and_video(self):
        source,output,before,events=self.run_pipeline(True,'always',publish_fail=True)
        self.assertTrue(source.exists())
        for name,content in before.items():self.assertEqual((output/name).read_bytes(),content)
        self.assertFalse(any(stage=='file_organizer' for stage,_ in events))


if __name__=='__main__':unittest.main()
