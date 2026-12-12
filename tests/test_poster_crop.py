"""Poster size: 378 wide; the 800×438 DMM landscape is padded before cropping."""
from __future__ import annotations

import unittest

from PIL import Image

import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'vendor' / 'JavSP'))

from javsp.poster_crop import (POSTER_WIDTH, STANDARD_SIZE, crop_poster, poster_canvas_size,
                               poster_policy, poster_size, prepare_poster)


class PosterCropTests(unittest.TestCase):
    def test_project_width_is_378_and_height_follows_the_main_image(self):
        self.assertEqual(POSTER_WIDTH, 378)
        self.assertEqual(poster_policy()['kind'], 'fixed_width')
        self.assertEqual(poster_size(800, 438), (378, 538))
        self.assertEqual(poster_size(800, 538), (378, 538))
        self.assertEqual(poster_size(1280, 720), (378, 720))
        self.assertEqual(poster_size(438, 800), (378, 800))
        self.assertEqual(poster_size(320, 180), (320, 180))

    def test_only_the_exact_dmm_size_is_padded(self):
        self.assertEqual(poster_canvas_size(800, 438), STANDARD_SIZE)
        self.assertEqual(poster_canvas_size(800, 538), (800, 538))
        self.assertEqual(poster_canvas_size(799, 438), (799, 438))
        self.assertEqual(poster_canvas_size(800, 437), (800, 437))
        image = Image.new('RGB', (800, 538))
        self.assertIs(prepare_poster(image), image)

    def test_crop_is_right_aligned_and_never_resized(self):
        image = Image.new('RGB', (800, 438), 'green')
        poster = crop_poster(image)
        self.assertEqual(poster.size, (378, 538))
        self.assertEqual(crop_poster(Image.new('RGB', (320, 180))).size, (320, 180))
        self.assertEqual(crop_poster(Image.new('RGB', (1280, 720))).size, (378, 720))

    def test_dmm_landscape_gets_black_bands_and_the_standard_right_crop(self):
        image = Image.new('RGB', (800, 438), 'white')
        for x in range(400, 800):
            for y in range(438):
                image.putpixel((x, y), (0, 200, 0))
        poster = crop_poster(image)
        self.assertEqual(poster.size, (378, 538))
        self.assertEqual(poster.getpixel((0, 0)), (0, 0, 0))
        self.assertEqual(poster.getpixel((377, 0)), (0, 0, 0))
        self.assertEqual(poster.getpixel((0, 49)), (0, 0, 0))
        self.assertEqual(poster.getpixel((0, 50)), (0, 200, 0))
        self.assertEqual(poster.getpixel((377, 487)), (0, 200, 0))
        self.assertEqual(poster.getpixel((0, 488)), (0, 0, 0))
        self.assertEqual(poster.getpixel((377, 537)), (0, 0, 0))
        # Right-aligned standard box: source columns 422..799 are kept.
        self.assertEqual(poster.getpixel((0, 100)), (0, 200, 0))
        self.assertEqual(poster.getpixel((377, 100)), (0, 200, 0))

    def test_standard_800x538_crop_has_no_padding(self):
        image = Image.new('RGB', (800, 538), (10, 20, 30))
        poster = crop_poster(image)
        self.assertEqual(poster.size, (378, 538))
        self.assertEqual(poster.getpixel((0, 0)), (10, 20, 30))
        self.assertEqual(poster.getpixel((0, 537)), (10, 20, 30))

    def test_narrow_source_is_not_upscaled_or_padded(self):
        poster = crop_poster(Image.new('RGB', (320, 180), (1, 2, 3)))
        self.assertEqual(poster.size, (320, 180))
        self.assertEqual(poster.getpixel((0, 0)), (1, 2, 3))
