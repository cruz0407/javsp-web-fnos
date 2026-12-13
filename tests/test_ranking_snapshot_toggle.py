"""Regression locks for the JavLibrary snapshot/complete board split.

These tests intentionally use the cache directly: the snapshot toggle is a
frontend concern, while these assertions prove that opening or importing a
first-page snapshot never rewrites the complete board or another board key.
"""
import json
import tempfile
import unittest
from pathlib import Path

from javsp_web import discovery

BOARDS = (
    ('javlibrary_top', 'monthly', 1),
    ('javlibrary_top', 'all', 2),
    ('javlibrary_wanted', 'monthly', 1),
    ('javlibrary_wanted', 'all', 2),
)

BOARD_PREFIXES = {
    ('javlibrary_top', 'monthly'): ('MONO', 'MONN'),
    ('javlibrary_top', 'all'): ('ALLO', 'ALLN'),
    ('javlibrary_wanted', 'monthly'): ('WANO', 'WANN'),
    ('javlibrary_wanted', 'all'): ('WTAO', 'WTAN'),
}

JAVLIBRARY_PAGE = (
    '<html><div class="videothumblist"><div class="videos">'
    '<div class="video" id="v"><a href="./a.html"><div class="id">NEW-001</div>'
    '<img src="https://pics.dmm.co.jp/x.jpg"></a></div>'
    '</div></div></html>'
)


def rows(prefix, count):
    return [{'rank': index, 'code': f'{prefix}-{index:03d}', 'title': f'{prefix} {index}',
             'source_url': f'https://www.f101w.com/cn/vl_detail.php?id={index}', 'cover': ''}
            for index in range(1, count + 1)]


def page_url(source, period, page=1):
    return discovery.ranking_page_url(source, period, page)


class SnapshotToggleCacheTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.path = Path(self.temp.name) / 'rankings-cache.json'
        self.cache = discovery.RankingCache(self.path, lambda _: self.fail('network must not be used'),
                                            clock=lambda: 20000, ttl=60)

    def stored(self):
        return json.loads(self.path.read_text(encoding='utf8'))

    def seed_complete(self, source, period, prefix, count=250):
        return self.cache.import_items(source, period, rows(prefix, count),
                                       url=page_url(source, period), scope='full')

    def seed_snapshot(self, source, period, prefix, count=25, origin='browser'):
        if origin == 'verification':
            return self.cache.import_verified(source, period, JAVLIBRARY_PAGE,
                                              url=page_url(source, period), page=1)
        return self.cache.import_items(source, period, rows(prefix, count),
                                       url=page_url(source, period), scope='first_page')

    def test_four_boards_keep_snapshots_and_complete_boards_separate(self):
        for source, period, _ in BOARDS:
            old, new = BOARD_PREFIXES[(source, period)]
            self.seed_complete(source, period, old)
            self.seed_snapshot(source, period, new)
        entries = self.stored()
        self.assertEqual(len(entries), 8)
        for source, period, _ in BOARDS:
            old, new = BOARD_PREFIXES[(source, period)]
            complete = self.cache.peek(source, period)
            snapshot = self.cache.first_page(source, period)
            self.assertEqual(complete['items'][0]['code'], f'{old}-001')
            self.assertEqual(len(complete['items']), 250)
            self.assertTrue(complete['is_complete'])
            self.assertEqual(snapshot['items'][0]['code'], f'{new}-001')
            self.assertEqual(len(snapshot['items']), 25)
            self.assertEqual((snapshot['import_scope'], snapshot['imported_page'],
                              snapshot['imported_count'], snapshot['total_items'],
                              snapshot['is_complete'], snapshot['import_origin']),
                             ('first_page', 1, 25, 25, False, 'browser'))

    def test_first_page_snapshots_never_rewrite_complete_history(self):
        self.seed_complete('javlibrary_top', 'monthly', 'OLD')
        complete_key = 'javlibrary_top:monthly'
        before = self.stored()[complete_key]
        first = self.seed_snapshot('javlibrary_top', 'monthly', 'FIRST')
        self.assertEqual(first['is_complete'], False)
        after_first = self.stored()
        self.assertEqual(after_first[complete_key], before)
        second = self.seed_snapshot('javlibrary_top', 'monthly', 'SECOND')
        self.assertEqual(second['items'][0]['code'], 'SECOND-001')
        after_second = self.stored()
        self.assertEqual(after_second[complete_key], before)
        self.assertEqual(after_second['javlibrary_top:monthly:first_page']['items'][0]['code'],
                         'SECOND-001')

    def test_verified_first_page_keeps_the_complete_board_and_marks_its_origin(self):
        for source, period, _ in BOARDS:
            self.seed_complete(source, period, 'OLD')
            before = self.stored()[':'.join((source, period))]
            chart = self.seed_snapshot(source, period, 'IGNORED', origin='verification')
            self.assertEqual(chart['import_origin'], 'verification')
            self.assertEqual(chart['items'][0]['code'], 'NEW-001')
            self.assertFalse(chart['is_complete'])
            self.assertEqual(self.stored()[':'.join((source, period))], before)
            snapshot = self.cache.first_page(source, period)
            self.assertEqual((snapshot['import_origin'], snapshot['import_scope']),
                             ('verification', 'first_page'))

    def test_other_sources_and_normal_cache_reads_are_unchanged(self):
        javdb = self.cache.import_items('javdb', 'weekly', rows('JAVDB', 25),
                                        url=page_url('javdb', 'weekly'), scope='full')
        self.assertIsNone(self.cache.first_page('javdb', 'weekly'))
        self.seed_complete('javlibrary_top', 'monthly', 'OLD')
        self.seed_snapshot('javlibrary_top', 'monthly', 'NEW')
        self.assertEqual(self.cache.get('javdb', 'weekly')['items'], javdb['items'])
        self.assertEqual(self.cache.peek('javdb', 'weekly')['items'], javdb['items'])
        with self.assertRaises(discovery.RankingSelectionError):
            self.cache.first_page('javlibrary_top', 'weekly')
        with self.assertRaises(discovery.RankingSelectionError):
            self.cache.import_items('javlibrary_top', 'weekly', rows('BAD', 25),
                                    url=page_url('javlibrary_top', 'weekly'), scope='first_page')


if __name__ == '__main__':
    unittest.main()