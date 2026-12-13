"""One same-name version is read once per task snapshot, and edits invalidate it."""
from __future__ import annotations

import os
import sys
import tempfile
import threading
import unittest
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
sys.path.insert(0, str(ROOT / 'vendor/JavSP'))

from javsp_web import crawler_resolution, storage


def write(path: Path, marker: str) -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(
        f'def parse_data(movie):\n    movie.title = "{marker}"\n    movie.plot = "{marker}"\n',
        encoding='utf-8')
    return path


class ResolutionCacheTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.built = {'bench': write(self.root / 'built' / 'bench.py', 'built')}
        self.custom = {'bench': write(self.root / 'custom' / 'bench.py', 'custom')}
        self.addCleanup(patch.stopall)
        patch.object(storage, 'CRAWLER_SETTINGS_FILE',
                     self.root / 'crawler-settings.json').start()
        patch.object(storage, 'DATA_DIR', self.root).start()
        patch.object(crawler_resolution, '_reset_breaker').start()
        reset = getattr(crawler_resolution, 'reset_version_cache', None)
        if reset is not None:
            reset()

    def counted(self):
        reads = []
        scans = []
        original_hash = crawler_resolution.file_sha256
        original_copy = crawler_resolution._copy_capable

        def hash_counted(path):
            reads.append(str(path))
            return original_hash(path)

        def copy_counted(path):
            scans.append(str(path))
            return original_copy(path)

        patcher = patch.multiple(crawler_resolution,
                                 file_sha256=hash_counted, _copy_capable=copy_counted)
        patcher.start()
        return reads, scans

    def snapshot(self):
        crawler_resolution.ensure_same_name_decisions(self.built, self.custom, ())
        return crawler_resolution.source_choice_map(
            list(self.built), self.built, self.custom, ())

    def test_task_snapshot_reads_each_version_file_once(self):
        reads, scans = self.counted()
        self.assertEqual(self.snapshot(), {'bench': 'built_in'})
        self.assertEqual(Counter(reads), Counter({str(self.built['bench']): 1, str(self.custom['bench']): 1}))
        self.assertEqual(Counter(scans), Counter({str(self.built['bench']): 1, str(self.custom['bench']): 1}))

    def test_second_task_reuses_unchanged_versions(self):
        self.snapshot()
        reads, scans = self.counted()
        self.assertEqual(self.snapshot(), {'bench': 'built_in'})
        self.assertEqual((reads, scans), ([], []))

    def test_edited_version_is_read_again_and_changes_the_digest(self):
        first = crawler_resolution.resolve_source('bench', self.built, self.custom)['custom']['sha256']
        self.assertTrue(first)
        target = self.custom['bench']
        write(target, 'custom-v2')
        info = target.stat()
        os.utime(target, ns=(info.st_atime_ns, info.st_mtime_ns + 1_000_000_000))
        reads, _ = self.counted()
        second = crawler_resolution.resolve_source('bench', self.built, self.custom)['custom']['sha256']
        self.assertNotEqual(first, second)
        self.assertEqual([path for path in reads if path == str(target)], [str(target)])

    def test_cached_version_dict_cannot_be_mutated_through_a_result(self):
        first = crawler_resolution.resolve_source('bench', self.built, self.custom)
        first['built_in']['sha256'] = 'tampered'
        first['built_in']['copy_capable'] = False
        second = crawler_resolution.resolve_source('bench', self.built, self.custom)
        self.assertNotEqual(second['built_in']['sha256'], 'tampered')
        self.assertNotEqual(second['built_in']['sha256'], '')
        self.assertTrue(second['built_in']['copy_capable'])

    def test_concurrent_task_snapshots_hash_each_file_once(self):
        reads, scans = self.counted()
        barrier = threading.Barrier(8)

        def run():
            barrier.wait()
            return self.snapshot()

        with ThreadPoolExecutor(max_workers=8) as pool:
            results = [future.result(timeout=10) for future in
                       [pool.submit(run) for _ in range(8)]]
        self.assertTrue(all(result == {'bench': 'built_in'} for result in results))
        self.assertEqual(Counter(reads), Counter({str(self.built['bench']): 1, str(self.custom['bench']): 1}))
        self.assertEqual(len(scans), 2)

    def test_missing_version_is_not_cached_as_missing(self):
        self.assertFalse(crawler_resolution.resolve_source(
            'bench', self.built, {})['custom']['available'])
        late = write(self.root / 'custom' / 'bench.py', 'late')
        result = crawler_resolution.resolve_source(
            'bench', self.built, {'bench': late})
        self.assertTrue(result['available'])
        self.assertEqual(result['choice'], 'built_in')
        self.assertTrue(result['custom']['available'])


if __name__ == '__main__':
    unittest.main()