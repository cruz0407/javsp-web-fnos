"""One recursive merge for defaults, user config, presets and task overrides."""
from __future__ import annotations

import copy
import unittest

from javsp_web import config_validation, movie_copy, server, tasks
from javsp_web.config_merge import merge_config

# Every production entry that used its own copy of the merge: config validation,
# scoped copy-crawler config, server preset handling and task preset loading.
ENTRIES = {
    'config_validation': config_validation._merge,
    'movie_copy': movie_copy._merge,
    'server': server._deep_merge,
    'tasks': tasks._deep_merge,
}

CASES = {
    'nested_dict': (
        {'translator': {'engine': {'name': 'openai', 'timeout': 30}, 'fields': {'plot': True}},
         'scanner': {'minimum_size': 10}},
        {'translator': {'engine': {'name': 'baidu'}}},
        {'translator': {'engine': {'name': 'baidu', 'timeout': 30}, 'fields': {'plot': True}},
         'scanner': {'minimum_size': 10}},
    ),
    'empty_override': (
        {'network': {'retry': 3}},
        {},
        {'network': {'retry': 3}},
    ),
    'empty_nested_dict': (
        {'network': {'retry': 3}},
        {'network': {}},
        {'network': {'retry': 3}},
    ),
    'explicit_false': (
        {'crawler': {'hardworking': True}, 'copywriting': {'translate': True}},
        {'crawler': {'hardworking': False}},
        {'crawler': {'hardworking': False}, 'copywriting': {'translate': True}},
    ),
    'zero': (
        {'network': {'retry': 5, 'timeout': 20}},
        {'network': {'retry': 0}},
        {'network': {'retry': 0, 'timeout': 20}},
    ),
    'null': (
        {'translator': {'engine': {'name': 'openai'}}, 'summarizer': {'title': 'x'}},
        {'translator': {'engine': None}},
        {'translator': {'engine': None}, 'summarizer': {'title': 'x'}},
    ),
    'list': (
        {'crawler': {'selection': ['javdb', 'javbus']}},
        {'crawler': {'selection': []}},
        {'crawler': {'selection': []}},
    ),
    'unknown_plugin_fields': (
        {'plugins': {'sakura': {'enabled': True, 'settings': {'mode': 'fast'}}}},
        {'plugins': {'sakura': {'settings': {'extra': 1}, 'custom_flag': None}},
         'x_plugin_registry': {'unknown': [1, 2]}},
        {'plugins': {'sakura': {'enabled': True, 'settings': {'mode': 'fast', 'extra': 1},
                                'custom_flag': None}},
         'x_plugin_registry': {'unknown': [1, 2]}},
    ),
}


class MergeConfigTests(unittest.TestCase):
    def test_cases_are_merged_identically_by_every_entry(self):
        for case, (base, override, expected) in CASES.items():
            with self.subTest(case=case):
                self.assertEqual(merge_config(base, override), expected)
                for name, entry in ENTRIES.items():
                    with self.subTest(case=case, entry=name):
                        self.assertEqual(entry(base, override), expected)

    def test_inputs_are_never_modified(self):
        for case, (base, override, expected) in CASES.items():
            with self.subTest(case=case):
                for name, entry in ENTRIES.items():
                    base_before, override_before = copy.deepcopy(base), copy.deepcopy(override)
                    with self.subTest(case=case, entry=name):
                        self.assertEqual(entry(base, override), expected)
                        self.assertEqual(base, base_before)
                        self.assertEqual(override, override_before)

    def test_untouched_values_keep_the_existing_shallow_copy(self):
        base = {'crawler': {'selection': ['javdb']}, 'other': {'flag': True}}
        merged = merge_config(base, {'crawler': {'selection': ['javbus']}})
        self.assertIsNot(merged, base)
        self.assertIs(merged['other'], base['other'])
        self.assertIsNot(merged['crawler'], base['crawler'])

    def test_override_list_is_not_shared_or_copied(self):
        values = ['javdb']
        merged = merge_config({'crawler': {'selection': ['javbus']}}, {'crawler': {'selection': values}})
        self.assertIs(merged['crawler']['selection'], values)


if __name__ == '__main__':
    unittest.main()