#!/usr/bin/env python3
"""Item 189 (B8) deterministic performance fixture for the Python vs Go comparison.

One media library is generated and then handed to both servers in the same CI
run so they read identical inputs:

    <out>/media-<N>/<code>/<code>.mp4       placeholder video (1 byte, like benchmark_library)
    <out>/media-<N>/<code>/<code>.nfo       NFO metadata
    <out>/media-<N>/<code>/poster.jpg       small cover image
    <out>/media-<N>/<code>/fanart.jpg       small backdrop image
    <out>/size-<N>/data/                    tasks.db + config/users/presets (pristine copy)
    <out>/manifest.json                     counts, sizes and content digests

The tasks.db / library_films row shape reuses ``scripts/benchmark_library.py``
(``_summary``/``_payload``/``build``) from the existing 154/NAS-v2 benchmark
family.  Both servers receive their own copy of ``size-<N>/data`` (so writes and
startup migrations never cross contaminate) while ``media-<N>`` is shared
read-only: the absolute paths embedded in tasks.db point at the shared tree.

Usage:

    python scripts/gen_perf_fixture.py --output .perf-fixtures --sizes 1000 10000
    python scripts/gen_perf_fixture.py --output .perf-fixtures --sizes 1000 --force
"""
from __future__ import annotations

import argparse
import hashlib
import io
import json
import shutil
import sqlite3
import subprocess
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
DEFAULT_SIZES = (1000, 10000)
MEDIA_MARKER = '.perf-media-v1'


def file_sha256(path: Path) -> str:
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def tree_digest(root: Path) -> tuple[int, int, str]:
    """File count, total bytes and a sha256 over relative path + content."""
    digest = hashlib.sha256()
    files = 0
    total = 0
    for path in sorted(p for p in root.rglob('*') if p.is_file()):
        rel = path.relative_to(root).as_posix()
        content = path.read_bytes()
        files += 1
        total += len(content)
        digest.update(rel.encode('utf-8'))
        digest.update(b'\0')
        digest.update(str(len(content)).encode('ascii'))
        digest.update(b'\0')
        digest.update(hashlib.sha256(content).digest())
    return files, total, digest.hexdigest()


def artwork_bytes() -> tuple[bytes, bytes]:
    """Small deterministic JPEG cover/backdrop shared by every fixture film."""
    from PIL import Image, ImageDraw

    def render(size, background, shape, accent):
        width, height = size
        image = Image.new('RGB', size, background)
        draw = ImageDraw.Draw(image)
        draw.ellipse((width // 6, height // 6, width // 2, height // 2), fill=shape)
        draw.rectangle((width // 2, height // 2, width - width // 8, height - height // 8), fill=accent)
        buffer = io.BytesIO()
        image.save(buffer, format='JPEG', quality=72)
        return buffer.getvalue()

    poster = render((120, 180), '#15234c', '#ea9c34', '#209d69')
    fanart = render((240, 135), '#f4c834', '#6c144c', '#ed2424')
    return poster, fanart


def nfo_text(index: int, code: str) -> str:
    return (
        '<?xml version="1.0" encoding="UTF-8"?>\n'
        f'<movie><title>Title {index}</title><num>{code}</num>'
        f'<plot>perf fixture {code}</plot></movie>\n'
    )


def write_media_files(media_root: Path, size: int, force: bool) -> None:
    marker = media_root / MEDIA_MARKER
    if not force and marker.is_file() and marker.read_text(encoding='utf-8').strip() == str(size):
        return
    poster, fanart = artwork_bytes()
    for index in range(size):
        code = f'ABC-{index:05}'
        film = media_root / code
        film.mkdir(parents=True, exist_ok=True)
        video = film / f'{code}.mp4'
        if not video.exists():
            video.write_bytes(b'x')
        (film / f'{code}.nfo').write_text(nfo_text(index, code), encoding='utf-8')
        (film / 'poster.jpg').write_bytes(poster)
        (film / 'fanart.jpg').write_bytes(fanart)
    marker.write_text(str(size) + '\n', encoding='utf-8')


def prepare_one(size: int, output: Path, meta_file: Path, force: bool) -> dict:
    """Child mode: build one fixture size in a fresh process."""
    output = Path(output).resolve()
    output.mkdir(parents=True, exist_ok=True)
    started = time.time()
    sys.path.insert(0, str(ROOT / 'scripts'))
    import benchmark_library as builder  # noqa: PLC0415 - late import, sets DATA_DIR

    builder.ROOT = ROOT
    fixture = builder.build(size, fixtures=output)
    folder = Path(fixture['folder'])
    media_root = Path(fixture['media_root'])
    try:
        write_media_files(media_root, size, force)

        from javsp_web import storage  # noqa: PLC0415 - DATA_DIR points at the temp folder

        data_dir = Path(storage.DATA_DIR)
        storage.ensure_seed_data()
        # No media server is registered: overview comes from tasks.db alone and
        # both stacks see the same libraries=[] list.
        storage.save_media_servers([])
        storage.save_path_mappings([])
        bridge = {
            'enabled': False,
            'auto_sync_after_scrape': False,
            'plot_backfill_enabled': False,
            'media_dirs': [str(media_root)],
            'path_map': {},
            'download_actor_images': False,
            'sync_artwork': False,
            'sync_subtitles': False,
            'cron': '5 2 * * *',
            'schedule_mode': 'incremental',
            'overwrite': False,
            'backup_db': False,
        }
        (data_dir / 'fnos_bridge.json').write_text(
            json.dumps(bridge, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
        # Mark the one-time startup repairs as already done so neither stack
        # spends its first connection re-importing / re-checking 10k rows.
        connection = sqlite3.connect(data_dir / 'tasks.db')
        try:
            connection.execute("INSERT OR IGNORE INTO task_store_meta VALUES('artwork_extensions_v1','1')")
            connection.commit()
            connection.execute('PRAGMA wal_checkpoint(TRUNCATE)')
        finally:
            connection.close()
        for suffix in ('-wal', '-shm'):
            (data_dir / f'tasks.db{suffix}').unlink(missing_ok=True)

        target = output / f'size-{size}' / 'data'
        if target.exists():
            shutil.rmtree(target)
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copytree(data_dir, target)

        media_files, media_bytes, media_sha = tree_digest(media_root)
        data_files, data_bytes, data_sha = tree_digest(target)
        database = target / 'tasks.db'
        summaries = fixture['summaries']
        meta = {
            'films': size,
            'records': len(summaries) + len(summaries) // 50,
            'media_files': media_files,
            'media_bytes': media_bytes,
            'media_tree_sha256': media_sha,
            'data_files': data_files,
            'data_bytes': data_bytes,
            'data_tree_sha256': data_sha,
            'tasks_db_bytes': database.stat().st_size,
            'tasks_db_sha256': file_sha256(database),
            'media_dir': f'media-{size}',
            'data_dir': f'size-{size}/data',
            'generation_seconds': round(time.time() - started, 2),
        }
        Path(meta_file).write_text(json.dumps(meta, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
        return meta
    finally:
        fixture['fake'].stop()
        shutil.rmtree(folder, ignore_errors=True)


def generate(output: Path, sizes: list[int], force: bool) -> dict:
    output = Path(output).resolve()
    output.mkdir(parents=True, exist_ok=True)
    manifest_sizes = {}
    for size in sizes:
        meta_file = output / f'.meta-{size}.json'
        meta_file.unlink(missing_ok=True)
        command = [sys.executable, str(Path(__file__).resolve()),
                   '--one-size', str(size), '--output', str(output),
                   '--meta-file', str(meta_file)]
        if force:
            command.append('--force')
        subprocess.run(command, check=True)
        try:
            manifest_sizes[str(size)] = json.loads(meta_file.read_text(encoding='utf-8'))
        except (OSError, ValueError) as exc:
            raise SystemExit(f'fixture {size} produced no readable meta file: {exc}') from exc
        meta_file.unlink(missing_ok=True)
    document = {
        'generator': 'scripts/gen_perf_fixture.py',
        'generator_sha256': file_sha256(Path(__file__)),
        'benchmark_library_sha256': file_sha256(ROOT / 'scripts' / 'benchmark_library.py'),
        'generated_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
        'sizes': manifest_sizes,
    }
    (output / 'manifest.json').write_text(
        json.dumps(document, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    return document


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--output', type=Path, required=True, help='fixture root directory')
    parser.add_argument('--sizes', type=int, nargs='+', default=list(DEFAULT_SIZES),
                        help='film counts to generate (default: 1000 10000)')
    parser.add_argument('--force', action='store_true', help='rewrite media files even if present')
    parser.add_argument('--one-size', type=int, help=argparse.SUPPRESS)
    parser.add_argument('--meta-file', type=Path, help=argparse.SUPPRESS)
    args = parser.parse_args(argv)
    if args.one_size:
        if not args.meta_file:
            raise SystemExit('--meta-file is required with --one-size')
        prepare_one(args.one_size, args.output, args.meta_file, args.force)
        return 0
    document = generate(args.output, args.sizes, args.force)
    print(json.dumps(document, ensure_ascii=False, indent=2))
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
