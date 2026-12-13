"""One same-name version is read once per task snapshot, and any real edit invalidates it.

The cache key is a file identity (device, inode, size, mtime, change time), never
``mtime``+``size`` alone: a staged file that is renamed over the target with the
original mtime restored must still be re-hashed.  Reads happen outside the shared
lock, and one disk read feeds both the SHA-256 and the AST copy scan.
"""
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
        sys.modules.pop('bench', None)
        self.addCleanup(sys.modules.pop, 'bench', None)
        reset = getattr(crawler_resolution, 'reset_version_cache', None)
        if reset is not None:
            reset()

    def counted(self):
        """Count real content reads (hash + AST) separately from AST parses."""
        reads = []
        scans = []
        original_source = crawler_resolution._version_source
        original_copy = crawler_resolution._copy_capable

        def source_counted(path):
            result = original_source(path)
            if result is not None:
                reads.append(str(path))
            return result

        def copy_counted(path, raw=None):
            scans.append(str(path))
            return original_copy(path, raw)

        patcher = patch.multiple(crawler_resolution,
                                 _version_source=source_counted,
                                 _copy_capable=copy_counted)
        patcher.start()
        return reads, scans

    def digest(self):
        return crawler_resolution.resolve_source('bench', self.built, self.custom)['custom']['sha256']

    def snapshot(self):
        crawler_resolution.ensure_same_name_decisions(self.built, self.custom, ())
        return crawler_resolution.source_choice_map(
            list(self.built), self.built, self.custom, ())

    def test_task_snapshot_reads_each_version_file_once(self):
        reads, scans = self.counted()
        self.assertEqual(self.snapshot(), {'bench': 'built_in'})
        self.assertEqual(Counter(reads), Counter({str(self.built['bench']): 1,
                                                  str(self.custom['bench']): 1}))
        self.assertEqual(Counter(scans), Counter({str(self.built['bench']): 1,
                                                  str(self.custom['bench']): 1}))

    def test_second_task_reuses_unchanged_versions(self):
        self.snapshot()
        reads, scans = self.counted()
        self.assertEqual(self.snapshot(), {'bench': 'built_in'})
        self.assertEqual((reads, scans), ([], []))

    def test_edited_version_is_read_again_and_changes_the_digest(self):
        first = self.digest()
        self.assertTrue(first)
        target = self.custom['bench']
        write(target, 'custom-v2')
        info = target.stat()
        os.utime(target, ns=(info.st_atime_ns, info.st_mtime_ns + 1_000_000_000))
        reads, _ = self.counted()
        second = self.digest()
        self.assertNotEqual(first, second)
        self.assertEqual([path for path in reads if path == str(target)], [str(target)])

    def test_time_preserving_replace_is_rehashed(self):
        target = self.custom['bench']
        first = self.digest()
        original = target.stat()
        staged = target.with_name('bench.staged.py')
        write(staged, 'custon')
        os.utime(staged, ns=(original.st_atime_ns, original.st_mtime_ns))
        os.replace(staged, target)
        replaced = target.stat()
        # The trap: same path, same size, same mtime.  Only the file identity
        # (inode / change time) proves the content is different.
        self.assertEqual((replaced.st_size, replaced.st_mtime_ns),
                         (original.st_size, original.st_mtime_ns))
        reads, scans = self.counted()
        second = self.digest()
        self.assertNotEqual(first, second)
        self.assertEqual(second, crawler_resolution.file_sha256(target))
        self.assertEqual([path for path in reads if path == str(target)], [str(target)])
        self.assertEqual([path for path in scans if path == str(target)], [str(target)])

    def test_same_length_in_place_rewrite_is_rehashed(self):
        target = self.custom['bench']
        first = self.digest()
        write(target, 'custon')
        reads, _ = self.counted()
        second = self.digest()
        self.assertNotEqual(first, second)
        self.assertEqual(second, crawler_resolution.file_sha256(target))
        self.assertEqual([path for path in reads if path == str(target)], [str(target)])

    def test_explicit_refresh_rehashes_an_unchanged_file(self):
        target = self.custom['bench']
        self.digest()
        reads, scans = self.counted()
        crawler_resolution.invalidate_version(target)
        self.assertEqual(self.digest(), crawler_resolution.file_sha256(target))
        self.assertEqual([path for path in reads if path == str(target)], [str(target)])
        self.assertEqual([path for path in scans if path == str(target)], [str(target)])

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
        self.assertEqual(Counter(reads), Counter({str(self.built['bench']): 1,
                                                  str(self.custom['bench']): 1}))
        self.assertEqual(len(scans), 2)

    def test_slow_read_does_not_block_another_file(self):
        started = threading.Event()
        release = threading.Event()
        slow = self.built['bench']
        original = crawler_resolution._version_source

        def blocking_source(path):
            if str(path) == str(slow):
                started.set()
                release.wait(timeout=10)
            return original(path)

        with patch.object(crawler_resolution, '_version_source', blocking_source):
            worker = ThreadPoolExecutor(max_workers=1)
            future = worker.submit(crawler_resolution._file_version, slow)
            self.assertTrue(started.wait(timeout=10))
            other = ThreadPoolExecutor(max_workers=1).submit(
                crawler_resolution._file_version, self.custom['bench'])
            try:
                self.assertIsNotNone(other.result(timeout=2))
            finally:
                release.set()
            self.assertIsNotNone(future.result(timeout=10))
            worker.shutdown(wait=True)

    def test_loader_returns_the_version_the_resolution_reports(self):
        explicit_custom = {'choice': 'custom', 'explicit': True}
        target = self.custom['bench']
        first = crawler_resolution.load_effective_crawler(
            'bench', self.built, self.custom, (), decision=explicit_custom)
        first_digest = crawler_resolution.resolve_source(
            'bench', self.built, self.custom, decision=explicit_custom)['custom']['sha256']
        self.assertEqual(first.__javsp_source_sha256__, first_digest)
        original = target.stat()
        staged = target.with_name('bench.staged.py')
        write(staged, 'custon')
        os.utime(staged, ns=(original.st_atime_ns, original.st_mtime_ns))
        os.replace(staged, target)
        second_digest = crawler_resolution.resolve_source(
            'bench', self.built, self.custom, decision=explicit_custom)['custom']['sha256']
        self.assertNotEqual(first_digest, second_digest)
        second = crawler_resolution.load_effective_crawler(
            'bench', self.built, self.custom, (), decision=explicit_custom)
        self.assertEqual(second.__javsp_source_sha256__, second_digest)
        from javsp.datatype import MovieInfo

        movie = MovieInfo('TEST-001')
        second.parse_data(movie)
        self.assertEqual(movie.plot, 'custon')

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