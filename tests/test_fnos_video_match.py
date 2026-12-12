"""纯片库匹配：同名优先、大小写、movie.nfo、分 P、同番号多文件、伪视频目录与枚举顺序。"""
from __future__ import annotations

import unittest
from itertools import permutations

from javsp_web.fnos_bridge.video_match import (
    AMBIGUOUS,
    EXACT,
    MISSING,
    SINGLE,
    folder_mixed,
    match_video,
)


class VideoMatchTests(unittest.TestCase):
    def test_same_name_wins_over_part_siblings(self):
        match = match_video("ABC-123", [("ABC-123-CD1.mp4", True), ("ABC-123.mp4", True)])
        self.assertEqual((match.kind, match.videos), (EXACT, ("ABC-123.mp4",)))
        self.assertEqual(match.representative, "ABC-123.mp4")

    def test_same_name_ignores_case(self):
        match = match_video("ABC-123", [("abc-123.mp4", True), ("XYZ-789.mp4", True)])
        self.assertEqual((match.kind, match.videos), (EXACT, ("abc-123.mp4",)))

    def test_generic_movie_nfo_matches_the_only_film(self):
        match = match_video("movie", [("ABC-123.mp4", True)])
        self.assertEqual((match.kind, match.representative), (SINGLE, "ABC-123.mp4"))

    def test_parts_share_one_generic_nfo_in_stable_order(self):
        match = match_video("movie", [("ABC-123-CD2.mp4", True), ("ABC-123-CD1.mp4", True)])
        self.assertEqual((match.kind, match.videos),
                         (SINGLE, ("ABC-123-CD1.mp4", "ABC-123-CD2.mp4")))
        self.assertEqual(match.representative, "ABC-123-CD1.mp4")

    def test_same_code_different_files_sort_before_selection(self):
        match = match_video("ABC-123", [("ABC-123.mp4", True), ("ABC-123.mkv", True)])
        self.assertEqual((match.kind, match.videos), (EXACT, ("ABC-123.mkv", "ABC-123.mp4")))

    def test_mixed_folder_without_same_name_is_ambiguous(self):
        match = match_video("movie", [("ABC-123.mp4", True), ("XYZ-789.mp4", True)])
        self.assertEqual((match.kind, match.videos), (AMBIGUOUS, ()))
        self.assertIn("多部影片", match.reason)
        self.assertEqual(match.representative, "")

    def test_same_name_still_resolves_a_mixed_folder(self):
        match = match_video("XYZ-789", [("ABC-123.mp4", True), ("XYZ-789.mp4", True)])
        self.assertEqual((match.kind, match.videos), (EXACT, ("XYZ-789.mp4",)))

    def test_directory_disguised_as_video_is_not_a_candidate(self):
        match = match_video("movie", [("ABC-123.mp4", True), ("XYZ-789.mp4", False)])
        self.assertEqual((match.kind, match.videos), (SINGLE, ("ABC-123.mp4",)))

    def test_directory_named_like_the_nfo_cannot_hijack_the_match(self):
        match = match_video("movie", [("movie.mp4", False), ("ABC-123.mp4", True)])
        self.assertEqual((match.kind, match.videos), (SINGLE, ("ABC-123.mp4",)))

    def test_only_pretend_videos_is_missing(self):
        match = match_video("movie", [("ABC-123.mp4", False)])
        self.assertEqual(match.kind, MISSING)
        self.assertEqual(match.videos, ())

    def test_empty_folder_is_missing(self):
        match = match_video("movie", [])
        self.assertEqual((match.kind, match.representative), (MISSING, ""))

    def test_folder_mixed_ignores_pretend_videos(self):
        self.assertFalse(folder_mixed([("ABC-123.mp4", True), ("XYZ-789.mp4", False)]))
        self.assertTrue(folder_mixed([("ABC-123.mp4", True), ("XYZ-789.mp4", True)]))
        self.assertFalse(folder_mixed([]))

    def test_full_path_candidates_keep_paths(self):
        match = match_video("/media/ABC-123", [("/media/ABC-123.mp4", True),
                                               ("/media/ABC-123-CD1.mp4", True)])
        self.assertEqual((match.kind, match.videos), (EXACT, ("/media/ABC-123.mp4",)))

    def test_enumeration_order_never_changes_the_result(self):
        candidates = [
            ("ABC-123-CD2.mp4", True),
            ("ABC-123-CD1.mp4", True),
            ("poster.jpg", False),
            ("movie.mp4", False),
        ]
        results = {match_video("movie", order) for order in permutations(candidates)}
        self.assertEqual(results, {match_video("movie", candidates)})
        self.assertEqual(next(iter(results)).representative, "ABC-123-CD1.mp4")

    def test_mixed_order_never_flips_an_exact_match(self):
        candidates = [("XYZ-789.mp4", True), ("ABC-123.mp4", True), ("ABC-123.nfo", False)]
        results = {match_video("ABC-123", order) for order in permutations(candidates)}
        self.assertEqual(results, {match_video("ABC-123", candidates)})
        self.assertEqual(next(iter(results)).videos, ("ABC-123.mp4",))

    def test_multi_dot_stem_selects_the_full_name_version(self):
        match = match_video("ABC-123.1080p",
                            [("ABC-123.mp4", True), ("ABC-123.1080p.mp4", True)])
        self.assertEqual((match.kind, match.videos),
                         (EXACT, ("ABC-123.1080p.mp4",)))
        self.assertEqual(match.representative, "ABC-123.1080p.mp4")

    def test_multi_dot_stem_ignores_case_but_keeps_every_dot(self):
        match = match_video("abc-123.1080P",
                            [("ABC-123.1080p.mkv", True), ("ABC-123.1080p.mp4", True),
                             ("ABC-123.mp4", True)])
        self.assertEqual((match.kind, match.videos),
                         (EXACT, ("ABC-123.1080p.mkv", "ABC-123.1080p.mp4")))

    def test_multi_dot_versions_with_generic_nfo_are_ambiguous_not_guessed(self):
        match = match_video("movie",
                            [("ABC-123.mp4", True), ("ABC-123.1080p.mp4", True)])
        self.assertEqual((match.kind, match.videos), (AMBIGUOUS, ()))

    def test_multi_dot_parts_still_share_one_generic_nfo(self):
        match = match_video("movie",
                            [("ABC-123.1080p-CD2.mp4", True), ("ABC-123.1080p-CD1.mp4", True)])
        self.assertEqual((match.kind, match.videos),
                         (SINGLE, ("ABC-123.1080p-CD1.mp4", "ABC-123.1080p-CD2.mp4")))

    def test_multi_dot_enumeration_order_never_changes_the_selection(self):
        candidates = [("ABC-123.mp4", True), ("ABC-123.1080p.mp4", True),
                      ("ABC-123.1080p.nfo", False)]
        results = {match_video("ABC-123.1080p", order) for order in permutations(candidates)}
        self.assertEqual(results, {match_video("ABC-123.1080p", candidates)})
        self.assertEqual(next(iter(results)).videos, ("ABC-123.1080p.mp4",))


if __name__ == "__main__":
    unittest.main()