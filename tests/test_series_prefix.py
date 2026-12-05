import unittest

from javsp_web.series_prefix import series_prefix


class SeriesPrefixTests(unittest.TestCase):
    def test_leading_letters_are_uppercased_and_stop_at_digits_or_separators(self):
        self.assertEqual(series_prefix('CJOD-522'), 'CJOD')
        self.assertEqual(series_prefix('cjod-522'), 'CJOD')
        self.assertEqual(series_prefix('  CJOD-522  '), 'CJOD')
        self.assertEqual(series_prefix('ABC2-009'), 'ABC')
        self.assertEqual(series_prefix('ABC_123'), 'ABC')
        self.assertEqual(series_prefix('ABC.123'), 'ABC')

    def test_similar_prefixes_are_never_merged(self):
        self.assertEqual(series_prefix('CJOD-522'), 'CJOD')
        self.assertEqual(series_prefix('CJODE-001'), 'CJODE')

    def test_identifiers_without_leading_letters_have_no_series(self):
        for value in (None, '', '   ', '123-456', '-ABC-1', '123ABC-1'):
            self.assertEqual(series_prefix(value), '', value)


if __name__ == '__main__':
    unittest.main()
