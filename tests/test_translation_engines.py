"""Ordered translation engines: Google → MyMemory fallback and preset migration."""
from __future__ import annotations

import sys
import unittest
from pathlib import Path
from types import SimpleNamespace as NS
from unittest.mock import Mock, patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp.datatype import MovieInfo
from javsp.web import translate as engine_translate
from javsp_web import copy_translate, tasks


class EngineChainTests(unittest.TestCase):
    def google_ok(self, text, **kwargs):
        return {'sentences': [{'orig': text, 'trans': '中文' + text}]}

    def test_google_success_stops_before_mymemory(self):
        engines = [NS(name='google'), NS(name='mymemory')]
        with patch.object(engine_translate, 'google_trans', side_effect=self.google_ok), \
             patch.object(engine_translate, 'mymemory_translate') as mymemory:
            result, attempts = engine_translate.translate_with_engines('日本标题', engines)
        self.assertEqual(result['engine'], 'google')
        self.assertEqual(attempts, [])
        mymemory.assert_not_called()

    def test_google_timeout_or_empty_falls_back_to_mymemory(self):
        for google_result in (
            {'error_code': 429, 'error_msg': 'rate limited'},
            {'sentences': []},
            {'sentences': [{'orig': '日本标题', 'trans': '日本标题'}]},
        ):
            with self.subTest(google_result=google_result), \
                 patch.object(engine_translate, 'google_trans', return_value=google_result), \
                 patch.object(engine_translate, 'mymemory_translate', return_value={'trans': '中文标题'}) as mymemory:
                result, attempts = engine_translate.translate_with_engines(
                    '日本标题', [NS(name='google'), NS(name='mymemory')])
                self.assertEqual(result['engine'], 'mymemory')
                self.assertEqual(result['trans'], '中文标题')
                self.assertEqual(len(attempts), 1)
                self.assertEqual(attempts[0]['engine'], 'google')
                mymemory.assert_called_once()

    def test_all_engines_fail_with_real_reasons_and_no_implicit_fallback(self):
        with patch.object(engine_translate, 'google_trans', return_value={'error_code': 429, 'error_msg': 'rate limited'}), \
             patch.object(engine_translate, 'mymemory_translate') as mymemory:
            result, attempts = engine_translate.translate_with_engines('日本标题', [NS(name='google')])
            self.assertIn('google', result['error'])
            self.assertIn('rate limited', result['error'])
            self.assertEqual([item['engine'] for item in attempts], ['google'])
            mymemory.assert_not_called()
        with patch.object(engine_translate, 'google_trans', return_value={'error_code': 500, 'error_msg': 'down'}), \
             patch.object(engine_translate, 'mymemory_translate', return_value={'error': 'MyMemory 请求超时'}):
            result, attempts = engine_translate.translate_with_engines(
                '日本标题', [NS(name='google'), NS(name='mymemory')])
            self.assertIn('google', result['error'])
            self.assertIn('MyMemory', result['error'])
            self.assertEqual([item['engine'] for item in attempts], ['google', 'mymemory'])

    def test_engine_exception_is_recorded_and_next_engine_runs(self):
        with patch.object(engine_translate, 'google_trans', side_effect=RuntimeError('boom')), \
             patch.object(engine_translate, 'mymemory_translate', return_value={'trans': '中文'}) as mymemory:
            result, attempts = engine_translate.translate_with_engines(
                '日本', [NS(name='google'), NS(name='mymemory')])
        self.assertEqual(result['engine'], 'mymemory')
        self.assertIn('RuntimeError', attempts[0]['error'])
        mymemory.assert_called_once()


class MovieTranslationTests(unittest.TestCase):
    def test_ordered_engine_list_is_used_and_partial_success_is_kept(self):
        fields = NS(title=True, plot=True)
        translator = NS(ai_enabled=False, engine=None, fields=fields,
                        translation_engines=[NS(name='mymemory'), NS(name='google')])
        info = MovieInfo('TEST-001')
        info.title, info.plot = '日本标题', '日本简介'
        calls = []

        def mymemory(text, **kwargs):
            calls.append('mymemory')
            return {'error': 'MyMemory 失败'} if text == '日本标题' else {'trans': '中文简介'}

        def google(text, **kwargs):
            calls.append('google')
            return {'error': 'Google 失败'} if text == '日本简介' else {'sentences': [{'orig': text, 'trans': '中文标题'}]}

        with patch.object(engine_translate, 'Cfg', return_value=NS(translator=translator)), \
             patch.object(engine_translate, 'mymemory_translate', side_effect=mymemory), \
             patch.object(engine_translate, 'google_trans', side_effect=google):
            self.assertTrue(engine_translate.translate_movie_info(info))
        self.assertEqual(calls, ['mymemory', 'google', 'mymemory'])
        self.assertEqual((info.title, info.plot), ('中文标题', '中文简介'))
        self.assertEqual((info.ori_title, info.ori_plot), ('日本标题', '日本简介'))

    def test_all_fields_fail_keeps_original_and_reports_false(self):
        fields = NS(title=True, plot=True)
        translator = NS(ai_enabled=False, engine=None, fields=fields,
                        translation_engines=[NS(name='google'), NS(name='mymemory')])
        info = MovieInfo('TEST-001')
        info.title, info.plot = '日本标题', '日本简介'
        before = (info.title, info.plot)
        with patch.object(engine_translate, 'Cfg', return_value=NS(translator=translator)), \
             patch.object(engine_translate, 'google_trans', return_value={'error_code': 500, 'error_msg': 'down'}), \
             patch.object(engine_translate, 'mymemory_translate', return_value={'error': 'MyMemory 失败'}):
            self.assertFalse(engine_translate.translate_movie_info(info))
        self.assertEqual((info.title, info.plot), before)
        self.assertIsNone(info.ori_title)
        self.assertFalse(hasattr(info, 'ori_plot'))


class CopyTranslateTests(unittest.TestCase):
    def test_default_and_preset_engine_resolution(self):
        self.assertEqual(copy_translate.engines_for_preset(None), copy_translate.DEFAULT_ENGINES)
        with patch.object(tasks, '_preset_config_data', return_value=({
            'translator': {'translation_engines': [{'name': 'mymemory'}, {'name': 'google'}]}
        }, {})):
            self.assertEqual([item['name'] for item in copy_translate.engines_for_preset('p')],
                             ['mymemory', 'google'])
        with patch.object(tasks, '_preset_config_data', return_value=({
            'translator': {'translation_engines': []}
        }, {})):
            self.assertEqual(copy_translate.engines_for_preset('p'), copy_translate.DEFAULT_ENGINES)
        with patch.object(tasks, '_preset_config_data', return_value=({
            'translator': {'engine': {'name': 'google'}}
        }, {})):
            self.assertEqual([item['name'] for item in copy_translate.engines_for_preset('p')], ['google'])

    def test_detail_translation_uses_per_field_fallback_and_reports_partial_failure(self):
        calls = []

        def fake_chain(source, engines, actress):
            names = [engine.name for engine in engines]
            calls.append((source, names))
            if source == '日本标题':
                return {'error': 'google: 429；mymemory: 超时'}, []
            return {'trans': '中文简介', 'engine': 'mymemory'}, []

        with patch.object(copy_translate, '_vendor_translate', return_value=fake_chain):
            translated, error, used = copy_translate.translate_values_with_engines(
                'TEST-001', ['演员A'], {'title': '日本标题', 'plot': '日本简介'},
                [{'name': 'google'}, {'name': 'mymemory'}])
        self.assertEqual(translated, {'plot': '中文简介'})
        self.assertIn('标题', error)
        self.assertEqual(used, 'mymemory')
        self.assertEqual([item[1] for item in calls], [['google', 'mymemory'], ['google', 'mymemory']])

    def test_empty_engine_list_reports_actionable_error(self):
        translated, error, used = copy_translate.translate_values_with_engines(
            'TEST-001', [], {'title': '日本标题'}, [])
        self.assertIsNone(translated)
        self.assertIn('未配置翻译引擎', error)
        self.assertEqual(used, '')


class MigrationTests(unittest.TestCase):
    def test_legacy_single_engine_maps_to_one_item_chain(self):
        from javsp_web.config_validation import migrate_translation_engines

        migrated = migrate_translation_engines({'translator': {'engine': {'name': 'google'}}})
        self.assertEqual(migrated['translator']['translation_engines'], [{'name': 'google'}])
        disabled = migrate_translation_engines({'translator': {'engine': None}})
        self.assertEqual(disabled['translator']['translation_engines'], [])
        missing = migrate_translation_engines({'network': {'retry': 3}})
        self.assertEqual(missing['translator']['translation_engines'], [])
        existing = {'translator': {'engine': {'name': 'google'},
                                   'translation_engines': [{'name': 'mymemory'}, {'name': 'google'}]}}
        self.assertIs(migrate_translation_engines(existing), existing)


if __name__ == '__main__':
    unittest.main()
