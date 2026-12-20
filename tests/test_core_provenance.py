import ast
import logging
import json
import sys
import unittest
from pathlib import Path
from types import SimpleNamespace as NS

ROOT=Path(__file__).resolve().parents[1]
sys.path.insert(0,str(ROOT/'vendor/JavSP'))
from javsp.datatype import Movie,MovieInfo


class ProvenanceTests(unittest.TestCase):
    def test_final_fields_retain_the_actual_source_priority(self):
        tree=ast.parse((ROOT/'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        node=next(n for n in tree.body if isinstance(n,ast.FunctionDef) and n.name=='info_summary')
        config=NS(summarizer=NS(title=NS(remove_trailing_actor_name=False)),crawler=NS(respect_site_avid=False,normalize_actress_name=False,use_javdb_cover='fallback',required_keys=['title','cover']))
        namespace={'Movie':Movie,'MovieInfo':MovieInfo,'Dict':dict,'Cfg':lambda:config,'logger':logging.getLogger('provenance')}
        exec(compile(ast.Module(body=[node],type_ignores=[]),'info_summary','exec'),namespace)
        movie=Movie('TEST-001');movie.__dict__.update(hard_sub=False,uncensored=False)
        first=MovieInfo('TEST-001');first.title='Preferred';first.cover='https://example.test/a'
        second=MovieInfo('TEST-001');second.title='Other';second.cover='https://example.test/b';second.duration='90'
        namespace['info_summary'](movie,{'source_a':first,'source_b':second})
        self.assertEqual(movie.info.title,'Preferred')
        self.assertEqual(movie.info.field_sources['title'],['source_a'])
        self.assertEqual(movie.info.field_sources['duration'],['source_b'])
        self.assertEqual(movie.info.field_sources['cover'],['source_a','source_b'])

    def test_actor_is_filled_from_a_later_source_without_truncation(self):
        tree=ast.parse((ROOT/'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        node=next(n for n in tree.body if isinstance(n,ast.FunctionDef) and n.name=='info_summary')
        config=NS(summarizer=NS(title=NS(remove_trailing_actor_name=False)),crawler=NS(respect_site_avid=False,normalize_actress_name=False,use_javdb_cover='fallback',required_keys=['title','cover']))
        namespace={'Movie':Movie,'MovieInfo':MovieInfo,'Dict':dict,'Cfg':lambda:config,'logger':logging.getLogger('provenance')}
        exec(compile(ast.Module(body=[node],type_ignores=[]),'info_summary','exec'),namespace)
        movie=Movie('TEST-001');movie.__dict__.update(hard_sub=False,uncensored=False)
        first=MovieInfo('TEST-001');first.title='Only JavDB';first.cover='https://example.test/a';first.actress=[]
        second=MovieInfo('TEST-001');second.actress=['演员甲','演员乙']
        namespace['info_summary'](movie,{'javdbfix':first,'jabusfix':second})
        self.assertEqual(movie.info.actress,['演员甲','演员乙'])
        self.assertEqual(movie.info.field_sources['actress'],['jabusfix'])
        self.assertEqual(movie.info.field_sources['title'],['javdbfix'])

    def test_stills_keep_their_crawler_group_provenance(self):
        tree=ast.parse((ROOT/'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        node=next(n for n in tree.body if isinstance(n,ast.FunctionDef) and n.name=='info_summary')
        config=NS(summarizer=NS(title=NS(remove_trailing_actor_name=False)),crawler=NS(respect_site_avid=False,normalize_actress_name=False,use_javdb_cover='fallback',required_keys=['title','cover']))
        namespace={'Movie':Movie,'MovieInfo':MovieInfo,'Dict':dict,'Cfg':lambda:config,'logger':logging.getLogger('provenance')}
        exec(compile(ast.Module(body=[node],type_ignores=[]),'info_summary','exec'),namespace)
        movie=Movie('TEST-001');movie.__dict__.update(hard_sub=False,uncensored=False)
        first=MovieInfo('TEST-001');first.title='Preferred';first.cover='https://example.test/a'
        first.preview_pics=['http://pics.dmm.co.jp//digital/video/test001/test001jp-1.jpg',
                            'https://pics.dmm.co.jp/digital/video/test001/test001jp-2.jpg',
                            'https://pics.dmm.co.jp/digital/video/test001/test001jp-1.jpg']
        second=MovieInfo('TEST-001');second.title='Other'
        second.preview_pics=['https://c0.jdbstatic.com/covers/aa/aabb.jpg','https://c0.jdbstatic.com/samples/aa/aabb_l_0.jpg']
        empty=MovieInfo('TEST-001');empty.title='Third'
        namespace['info_summary'](movie,{'source_a':first,'source_b':second,'source_c':empty})
        self.assertEqual(movie.info.preview_pic_groups,[
            {'source':'source_a','urls':['https://pics.dmm.co.jp/digital/video/test001/test001jp-1.jpg',
                                        'https://pics.dmm.co.jp/digital/video/test001/test001jp-2.jpg']},
            {'source':'source_b','urls':['https://c0.jdbstatic.com/covers/aa/aabb.jpg',
                                        'https://c0.jdbstatic.com/samples/aa/aabb_l_0.jpg']}])
        self.assertEqual(movie.info.preview_pics,[
            'https://pics.dmm.co.jp/digital/video/test001/test001jp-1.jpg',
            'https://pics.dmm.co.jp/digital/video/test001/test001jp-2.jpg',
            'https://c0.jdbstatic.com/covers/aa/aabb.jpg','https://c0.jdbstatic.com/samples/aa/aabb_l_0.jpg'])

    def test_actor_aliases_are_normalized_without_portraits(self):
        tree = ast.parse((ROOT / 'vendor/JavSP/javsp/__main__.py').read_text(encoding='utf-8'))
        nodes = [node for node in tree.body if isinstance(node, ast.FunctionDef)
                 and node.name in ('info_summary', 'resolve_alias')]
        config = NS(summarizer=NS(title=NS(remove_trailing_actor_name=False)),
                    crawler=NS(respect_site_avid=False, normalize_actress_name=True, required_keys=['title', 'cover']))
        aliases = json.loads((ROOT / 'vendor/JavSP/data/actress_alias.json').read_text(encoding='utf-8'))
        namespace = dict(Movie=Movie, MovieInfo=MovieInfo, Dict=dict, Cfg=lambda: config,
                         logger=logging.getLogger('provenance'), actressAliasMap=aliases)
        exec(compile(ast.Module(body=nodes, type_ignores=[]), 'info_summary', 'exec'), namespace)
        movie = Movie('TEST-001')
        movie.__dict__.update(hard_sub=False, uncensored=False)
        data = MovieInfo('TEST-001')
        data.title, data.cover = 'Example', 'https://example.test/cover'
        data.actress = ['桃乃木香奈', '桃乃木かな', '测试演员']
        namespace['info_summary'](movie, {'source': data})
        self.assertEqual(movie.info.actress, ['桃乃木かな', '测试演员'])


if __name__=='__main__':unittest.main()
