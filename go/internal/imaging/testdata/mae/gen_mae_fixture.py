# Regenerates the committed Python-golden derivatives in this folder.
# Requires Pillow 12.3.0 + numpy (the CI Python image pins Pillow 12.3.0).
# Run: python -X utf8 gen_mae_fixture.py
#
# The fixture is a photographic-style pattern (smooth gradients + a sharp
# rectangle + 2px stripes + seeded noise) so the MAE gate exercises both
# smooth areas and aliasing-prone detail. Golden pipeline mirrors
# artwork._write_derivative: exif_transpose + thumbnail(box) + RGB JPEG q82
# optimize. Sources are committed as JPEG q90; both runtimes decode the same
# committed bytes, so the comparison is deterministic.
import json
import os

import numpy as np
from PIL import Image, ImageOps

HERE = os.path.dirname(os.path.abspath(__file__))
TIERS = [
    ('cover', (1000, 1500), (360, 540)),
    ('fanart480', (1920, 1080), (480, 480)),
    ('backdrop1280', (1920, 1080), (1280, 1280)),
]


def make(w, h, rng):
    y, x = np.mgrid[0:h, 0:w]
    r = (128 + 100 * np.sin(x / 37.0) + 20 * np.sin(y / 11.0)).clip(0, 255)
    g = (128 + 100 * np.cos(y / 53.0) + 15 * np.sin(x / 7.0)).clip(0, 255)
    b = ((x + y) % 256).astype(float)
    img = np.stack([r, g, b], axis=-1).astype(np.uint8)
    img[h // 4:h // 4 + 40, w // 3:w // 3 + 200] = (240, 30, 30)
    img[:, ::2] = (img[:, ::2].astype(int) // 2).astype(np.uint8)
    noise = rng.integers(0, 24, (h, w, 3), dtype=np.uint8)
    return Image.fromarray((img.astype(int) + noise).clip(0, 255).astype(np.uint8))


def main():
    rng = np.random.default_rng(42)
    manifest = {}
    for name, (w, h), box in TIERS:
        src = make(w, h, rng)
        src_name = name + '_src.jpg'
        src.save(os.path.join(HERE, src_name), 'JPEG', quality=90)
        im = ImageOps.exif_transpose(Image.open(os.path.join(HERE, src_name)))
        im.thumbnail(box)
        py_name = name + '_py.jpg'
        im.convert('RGB').save(os.path.join(HERE, py_name), 'JPEG',
                               quality=82, optimize=True)
        manifest[name] = {'source': src_name, 'py': py_name,
                          'size': list(im.size), 'box': list(box)}
        print(name, im.size)
    with open(os.path.join(HERE, 'manifest.json'), 'w', encoding='utf-8') as f:
        json.dump(manifest, f, indent=2)


if __name__ == '__main__':
    main()
