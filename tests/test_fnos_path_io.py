"""飞牛路径 I/O：重复入队、目录快照、签名缓存失效、反查去重与片库识别回归。"""
from __future__ import annotations

import os
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch

from javsp_web import storage
from javsp_web.fnos_bridge import state as sync_state
from javsp_web.fnos_bridge.runner import collect_nfo_files
from javsp_web.scrape_status import nfo_for_video

NFO = """<?xml version="1.0" encoding="UTF-8"?>
<movie>
  <title>{title}</title>
  <uniqueid type="num" default="true">{code}</uniqueid>
  <plot>简介 {code}</plot>
  <runtime>120</runtime>
  <genre>剧情</genre>
</movie>
"""


def write_nfo(path: Path, code: str, title: str = "标题") -> Path:
    path.write_text(NFO.format(title=title, code=code), encoding="utf-8")
    return path


def write_film(folder: Path, code: str, title: str = "标题") -> tuple[Path, Path]:
    video = folder / f"{code}.mp4"
    video.write_bytes(b"video-" + code.encode())
    nfo = write_nfo(folder / f"{code}.nfo", code, title)
    return video, nfo


class PathIOTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.data = self.root / "data"
        self.data.mkdir()
        self.enterContext(patch.object(storage, "DATA_DIR", self.data))
        self.media = self.root / "media"
        self.media.mkdir()
        self.ext = [".mp4", ".mkv"]

    def count_enumeration(self):
        real_scandir, real_listdir = os.scandir, os.listdir

        class Counter:
            def __init__(self):
                self.scandir = 0
                self.listdir = 0

            def total(self):
                return self.scandir + self.listdir

        counter = Counter()

        def scandir(*args, **kwargs):
            counter.scandir += 1
            return real_scandir(*args, **kwargs)

        def listdir(*args, **kwargs):
            counter.listdir += 1
            return real_listdir(*args, **kwargs)

        return counter, patch("os.scandir", scandir), patch("os.listdir", listdir)

    def test_repeated_enqueue_keeps_reason_and_queue_order(self):
        folder_a, folder_b = self.media / "a", self.media / "b"
        folder_a.mkdir()
        folder_b.mkdir()
        nfo_a = write_film(folder_a, "A-1")[1]
        nfo_b = write_film(folder_b, "B-1")[1]

        self.assertEqual(sync_state.enqueue([str(folder_a)], "scrape"), 1)
        time.sleep(0.02)
        self.assertEqual(sync_state.enqueue([str(folder_b)], "scrape"), 1)
        first = sync_state.pending_entries()
        self.assertEqual([row["key"] for row in first],
                         [sync_state.key(nfo_a), sync_state.key(nfo_b)])

        time.sleep(0.02)
        self.assertEqual(sync_state.enqueue([str(folder_a)], "retry"), 0)
        after = sync_state.pending_entries()
        self.assertEqual([row["key"] for row in after],
                         [sync_state.key(nfo_a), sync_state.key(nfo_b)])
        self.assertEqual(after[0]["reason"], "scrape")
        self.assertEqual(after[0]["added_at"], first[0]["added_at"])

    def test_enqueue_directory_and_video_paths_enumerates_once(self):
        folder = self.media / "segments"
        folder.mkdir()
        videos = []
        for part in ("CD1", "CD2", "CD3"):
            video = folder / f"ABC-123.{part}.mp4"
            video.write_bytes(b"part-" + part.encode())
            videos.append(video)
        nfo = write_nfo(folder / "movie.nfo", "ABC-123")

        counter, scandir, listdir = self.count_enumeration()
        with scandir, listdir:
            inserted = sync_state.enqueue(
                [str(folder), *[str(video) for video in videos]], "scrape")

        self.assertEqual(inserted, 1)
        self.assertEqual([row["key"] for row in sync_state.pending_entries()],
                         [sync_state.key(nfo)])
        self.assertLessEqual(counter.total(), 2)

    def test_signature_reuses_directory_snapshot_across_sibling_nfos(self):
        folder = self.media / "flat"
        folder.mkdir()
        (folder / "poster.jpg").write_bytes(b"poster")
        _, nfo_a = write_film(folder, "A-1")
        _, nfo_b = write_film(folder, "B-1")
        cache = {}

        counter, scandir, listdir = self.count_enumeration()
        with scandir, listdir:
            first = sync_state.signature(str(nfo_a), self.ext, cache)
            second = sync_state.signature(str(nfo_b), self.ext, cache)

        self.assertNotEqual(first, second)
        self.assertLessEqual(counter.total(), 1)
        self.assertEqual(sync_state._video_for_nfo(str(nfo_b), self.ext),
                         str((folder / "B-1.mp4").absolute()))

    def test_signature_cache_does_not_hide_nfo_change(self):
        folder = self.media / "a"
        folder.mkdir()
        _, nfo = write_film(folder, "A-1")
        cache = {}
        before = sync_state.signature(str(nfo), self.ext, cache)

        write_nfo(nfo, "A-1", "改后的标题")
        self.assertNotEqual(sync_state.signature(str(nfo), self.ext, cache), before)

    def test_signature_cache_does_not_hide_sibling_change(self):
        folder = self.media / "a"
        folder.mkdir()
        video, nfo = write_film(folder, "A-1")
        cache = {}
        before = sync_state.signature(str(nfo), self.ext, cache)

        video.write_bytes(b"video-longer-than-before")
        self.assertNotEqual(sync_state.signature(str(nfo), self.ext, cache), before)

    def test_signature_cache_does_not_survive_unmount(self):
        folder = self.media / "a"
        folder.mkdir()
        _, nfo = write_film(folder, "A-1")
        cache = {}
        before = sync_state.signature(str(nfo), self.ext, cache)

        moved = self.media / "a-moved"
        folder.rename(moved)
        try:
            self.assertEqual(sync_state.signature(str(nfo), self.ext, cache), "")
        finally:
            moved.rename(folder)
        self.assertEqual(sync_state.signature(str(nfo), self.ext, cache), before)

    def test_movie_nfo_ambiguity_still_covers_every_candidate(self):
        folder = self.media / "ambiguous"
        folder.mkdir()
        plain = folder / "ABC-123.mp4"
        plain.write_bytes(b"plain")
        dotted = folder / "ABC-123.1080p.mp4"
        dotted.write_bytes(b"dotted")
        in_between = folder / "ABC-123.sub.mp4"
        in_between.write_bytes(b"sub")
        nfo = write_nfo(folder / "movie.nfo", "ABC-123")
        cache = {}

        self.assertEqual(sync_state._video_for_nfo(str(nfo), self.ext), "")
        first = sync_state.signature(str(nfo), self.ext, cache)
        dotted.write_bytes(b"dotted-longer")
        second = sync_state.signature(str(nfo), self.ext, cache)
        self.assertNotEqual(first, second)

    def test_for_paths_dedupes_directory_and_nested_video(self):
        folder = self.media / "a"
        folder.mkdir()
        video, nfo = write_film(folder, "A-1")

        rows = sync_state.for_paths([str(folder), str(video), str(nfo)], self.ext)
        self.assertEqual(len(rows), 1)
        self.assertEqual(rows[0]["key"], sync_state.key(nfo))
        self.assertEqual(rows[0]["video_path"], str(video.absolute()))

    def test_collect_nfo_files_matches_reference_reverse_lookup(self):
        exact = self.media / "exact"
        exact.mkdir()
        write_film(exact, "ABC-123")
        segmented = self.media / "segmented"
        segmented.mkdir()
        for part in ("CD1", "CD2"):
            (segmented / f"ABC-124.{part}.mp4").write_bytes(b"part")
        write_nfo(segmented / "movie.nfo", "ABC-124")
        mixed = self.media / "mixed"
        mixed.mkdir()
        write_film(mixed, "ABC-125")
        (mixed / "XYZ-789.mp4").write_bytes(b"other")
        ambiguous = self.media / "ambiguous"
        ambiguous.mkdir()
        (ambiguous / "ABC-126.mp4").write_bytes(b"a")
        (ambiguous / "ABC-127.mp4").write_bytes(b"b")
        write_nfo(ambiguous / "movie.nfo", "ABC-126")
        fake = self.media / "fake"
        fake.mkdir()
        (fake / "ABC-128.mp4").mkdir()
        write_nfo(fake / "ABC-128.nfo", "ABC-128")
        upper = self.media / "upper"
        upper.mkdir()
        (upper / "abc-129.mp4").write_bytes(b"lower")
        write_nfo(upper / "ABC-129.NFO", "ABC-129")
        only = self.media / "only"
        only.mkdir()
        write_nfo(only / "movie.nfo", "ABC-130")

        expected = set()
        for current, dirs, files in os.walk(self.media):
            dirs[:] = [name for name in dirs if not name.startswith(".")]
            entries = [Path(current) / name for name in files]
            nfos = [entry for entry in entries if entry.suffix.lower() == ".nfo"]
            matches = set()
            for entry in entries:
                if entry.suffix.lower() not in self.ext:
                    continue
                found = nfo_for_video(entry, entries)
                if found:
                    matches.add(str(found))
            expected.update(matches or {str(nfo) for nfo in nfos})

        self.assertEqual(collect_nfo_files([str(self.media)], self.ext), sorted(expected))
        self.assertIn(str(exact / "ABC-123.nfo"), expected)
        self.assertIn(str(segmented / "movie.nfo"), expected)


if __name__ == "__main__":
    unittest.main()