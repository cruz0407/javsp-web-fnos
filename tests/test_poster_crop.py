"""Poster size: 378 wide; short landscapes get the standard 800×538 canvas."""
from __future__ import annotations

import unittest

from PIL import Image

import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor' / 'JavSP'))

from javsp.poster_crop import (POSTER_WIDTH, STANDARD_SIZE, crop_poster, poster_canvas_size,
                               poster_pad_required, poster_policy, poster_size, prepare_poster)


class PosterCropTests(unittest.TestCase):
    def test_project_width_is_378_and_height_follows_the_main_image(self):
        self.assertEqual(POSTER_WIDTH, 378)
        self.assertEqual(poster_policy()['kind'], 'fixed_width')
        self.assertEqual(poster_size(800, 438), (378, 538))
        self.assertEqual(poster_size(800, 437), (378, 538))
        self.assertEqual(poster_size(800, 500), (378, 538))
        self.assertEqual(poster_size(1200, 500), (378, 538))
        self.assertEqual(poster_size(800, 538), (378, 538))
        self.assertEqual(poster_size(799, 500), (378, 500))
        self.assertEqual(poster_size(1200, 720), (378, 720))
        self.assertEqual(poster_size(438, 800), (378, 800))
        self.assertEqual(poster_size(320, 180), (320, 180))

    def test_padding_predicate_is_size_based(self):
        for width, height in ((800, 437), (800, 500), (1200, 500), (800, 438), (1600, 537)):
            with self.subTest(size=(width, height)):
                self.assertTrue(poster_pad_required(width, height))
                self.assertEqual(poster_canvas_size(width, height), STANDARD_SIZE)
        for width, height in ((800, 538), (1200, 538), (799, 500), (320, 180), (438, 800),
                              (1280, 720), (800, 900)):
            with self.subTest(size=(width, height)):
                self.assertFalse(poster_pad_required(width, height))
                self.assertEqual(poster_canvas_size(width, height), (width, height))

    def test_prepare_poster_is_idempotent_for_its_output(self):
        source = Image.new('RGB', (1200, 500))
        prepared = prepare_poster(source)
        self.assertEqual(prepared.size, (800, 538))
        self.assertIs(prepare_poster(prepared), prepared)

    def test_crop_is_right_aligned_and_never_resized(self):
        image = Image.new('RGB', (800, 438), 'green')
        self.assertEqual(crop_poster(image).size, (378, 538))
        self.assertEqual(crop_poster(Image.new('RGB', (320, 180))).size, (320, 180))
        self.assertEqual(crop_poster(Image.new('RGB', (799, 500))).size, (378, 500))
        self.assertEqual(crop_poster(Image.new('RGB', (1280, 720))).size, (378, 720))

    def test_800x437_gets_black_bands_and_the_standard_right_crop(self):
        image = Image.new('RGB', (800, 437), 'white')
        for x in range(422, 800):
            for y in range(437):
                image.putpixel((x, y), (0, 200, 0))
        poster = crop_poster(image)
        self.assertEqual(poster.size, (378, 538))
        self.assertEqual(poster.getpixel((0, 0)), (0, 0, 0))
        self.assertEqual(poster.getpixel((0, 49)), (0, 0, 0))
        self.assertEqual(poster.getpixel((0, 50)), (0, 200, 0))
        self.assertEqual(poster.getpixel((377, 486)), (0, 200, 0))
        self.assertEqual(poster.getpixel((377, 487)), (0, 0, 0))
        self.assertEqual(poster.getpixel((377, 537)), (0, 0, 0))

    def test_800x438_gets_fifty_black_rows_above_and_below(self):
        image = Image.new('RGB', (800, 438), 'white')
        for x in range(422, 800):
            for y in range(438):
                image.putpixel((x, y), (0, 200, 0))
        prepared = prepare_poster(image)
        self.assertEqual(prepared.size, (800, 538))
        self.assertEqual(prepared.getpixel((0, 49)), (0, 0, 0))
        self.assertEqual(prepared.getpixel((0, 50)), (255, 255, 255))
        self.assertEqual(prepared.getpixel((799, 487)), (0, 200, 0))
        self.assertEqual(prepared.getpixel((799, 488)), (0, 0, 0))
        poster = crop_poster(image)
        self.assertEqual(poster.size, (378, 538))
        for y in range(50):
            self.assertEqual(poster.getpixel((377, y)), (0, 0, 0))
        for y in range(538 - 50, 538):
            self.assertEqual(poster.getpixel((377, y)), (0, 0, 0))
        for y in (50, 268, 487):
            self.assertEqual(poster.getpixel((377, y)), (0, 200, 0))

    def test_800x500_pads_19_pixels(self):
        image = Image.new('RGB', (800, 500), 'white')
        for x in range(422, 800):
            for y in range(500):
                image.putpixel((x, y), (0, 200, 0))
        poster = crop_poster(image)
        self.assertEqual(poster.size, (378, 538))
        self.assertEqual(poster.getpixel((0, 18)), (0, 0, 0))
        self.assertEqual(poster.getpixel((0, 19)), (0, 200, 0))
        self.assertEqual(poster.getpixel((377, 518)), (0, 200, 0))
        self.assertEqual(poster.getpixel((377, 519)), (0, 0, 0))

    def test_1200x500_is_downscaled_to_800_wide_before_padding(self):
        image = Image.new('RGB', (1200, 500))
        for x in range(1200):
            color = ((255, 0, 0) if x < 200 else (0, 0, 255) if x < 622
                     else (0, 200, 0) if x < 1000 else (255, 255, 0))
            for y in range(500):
                image.putpixel((x, y), color)
        prepared = prepare_poster(image)
        self.assertEqual(prepared.size, (800, 538))
        # Scaled content is 800×333, centred vertically: 102 top / 103 bottom.
        self.assertEqual(prepared.getpixel((0, 0)), (0, 0, 0))
        self.assertEqual(prepared.getpixel((0, 101)), (0, 0, 0))
        self.assertEqual(prepared.getpixel((0, 102)), (255, 0, 0))
        self.assertEqual(prepared.getpixel((799, 102)), (255, 255, 0))
        self.assertEqual(prepared.getpixel((0, 434)), (255, 0, 0))
        self.assertEqual(prepared.getpixel((799, 434)), (255, 255, 0))
        self.assertEqual(prepared.getpixel((0, 435)), (0, 0, 0))
        self.assertEqual(prepared.getpixel((0, 537)), (0, 0, 0))
        # The full left and right edges survive the downscale: no 200 px loss.
        self.assertEqual(prepared.getpixel((0, 200)), (255, 0, 0))
        self.assertEqual(prepared.getpixel((799, 200)), (255, 255, 0))

        poster = crop_poster(image)
        self.assertEqual(poster.size, (378, 538))
        self.assertEqual(poster.getpixel((0, 0)), (0, 0, 0))
        self.assertEqual(poster.getpixel((0, 102)), (0, 200, 0))
        self.assertEqual(poster.getpixel((377, 434)), (255, 255, 0))
        self.assertEqual(poster.getpixel((0, 435)), (0, 0, 0))

    def test_standard_800x538_crop_has_no_padding(self):
        image = Image.new('RGB', (800, 538))
        for x in range(800):
            for y in range(538):
                image.putpixel((x, y), (10, 20, 30) if x < 422 else (0, 200, 0))
        poster = crop_poster(image)
        self.assertEqual(poster.size, (378, 538))
        self.assertEqual(poster.getpixel((0, 0)), (0, 200, 0))
        self.assertEqual(poster.getpixel((0, 537)), (0, 200, 0))

    def test_narrow_and_tall_sources_are_not_upscaled_or_padded(self):
        narrow = crop_poster(Image.new('RGB', (320, 180), (1, 2, 3)))
        self.assertEqual(narrow.size, (320, 180))
        self.assertEqual(narrow.getpixel((0, 0)), (1, 2, 3))
        narrow_edge = crop_poster(Image.new('RGB', (799, 500), (4, 5, 6)))
        self.assertEqual(narrow_edge.size, (378, 500))
        self.assertEqual(narrow_edge.getpixel((0, 0)), (4, 5, 6))
        tall = crop_poster(Image.new('RGB', (1200, 720), (7, 8, 9)))
        self.assertEqual(tall.size, (378, 720))
        self.assertEqual(tall.getpixel((0, 0)), (7, 8, 9))
