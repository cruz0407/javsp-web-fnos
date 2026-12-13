"""Behavior locks for scripts/bench_nas_v2.py (route A observability)."""
from __future__ import annotations

import importlib.util
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SCRIPT = ROOT / 'scripts' / 'bench_nas_v2.py'


def _module():
    spec = importlib.util.spec_from_file_location('bench_nas_v2', SCRIPT)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_help_lists_reproducible_options():
    result = subprocess.run([sys.executable, str(SCRIPT), '--help'], capture_output=True, text=True)
    assert result.returncode == 0, result.stderr
    for flag in ('--sizes', '--baseline-root', '--candidate-root', '--fixtures', '--rounds', '--output-dir'):
        assert flag in result.stdout


def test_default_tiers_cover_production_library_size():
    assert _module().DEFAULT_SIZES == [303, 1000, 10000]


def test_fixture_manifest_changes_with_file_content(tmp_path):
    module = _module()
    media = tmp_path / 'media-2'
    (media / 'ABC-00001').mkdir(parents=True)
    video = media / 'ABC-00001' / 'ABC-00001.mp4'
    video.write_bytes(b'x')
    first = module.fixture_manifest(media)
    assert first == module.fixture_manifest(media)
    video.write_bytes(b'xy')
    assert module.fixture_manifest(media) != first


def test_shared_input_hash_pins_code_and_fixture(tmp_path):
    module = _module()
    media = tmp_path / 'media'
    media.mkdir()
    (media / 'a.mp4').write_bytes(b'x')
    manifest = module.fixture_manifest(media)
    one = module.shared_input_sha256('a' * 40, manifest, 'x' * 64)
    two = module.shared_input_sha256('a' * 40, manifest, 'x' * 64)
    assert one == two and len(one) == 64
    assert module.shared_input_sha256('b' * 40, manifest, 'x' * 64) != one
    assert module.shared_input_sha256('a' * 40, manifest, 'y' * 64) != one


def test_alternation_is_seeded_balanced_and_random():
    module = _module()
    first = module.alternating_orders(2, seed=7)
    assert first == module.alternating_orders(2, seed=7)
    assert first != module.alternating_orders(2, seed=8)
    assert all(sorted(order) == ['baseline', 'candidate'] for order in first)
    assert len({tuple(order) for order in first}) == 2


def test_percentiles_are_nearest_rank():
    module = _module()
    values = list(range(1, 101))
    assert module.percentile(values, 50) == 50
    assert module.percentile(values, 95) == 95
    assert module.percentile([7], 95) == 7