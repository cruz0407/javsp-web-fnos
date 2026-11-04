import ast
import logging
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
        config=NS(summarizer=NS(title=NS(remove_trailing_actor_name=False)),crawler=NS(respect_site_avid=False,normalize_actress_name=False,required_keys=['title','cover']))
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


if __name__=='__main__':unittest.main()
