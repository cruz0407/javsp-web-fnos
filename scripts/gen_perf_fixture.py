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
import re
import shutil
import sqlite3
import subprocess
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
DEFAULT_SIZES = (1000, 10000)
MEDIA_MARKER = '.perf-media-v1'
# Item 189 B10: second media layout, 100 films per directory.
GROUPED_PER_DIR = 100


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


def write_grouped_media(media_root: Path, size: int, force: bool) -> Path:
    """Second layout for the item-189 B10 availability-cache benchmark.

    One folder per film (``media-<N>/ABC-00001/ABC-00001.mp4``) is the JavSP
    default, and there a directory-level availability cache cannot save a
    syscall per film. A library that groups films in shared directories
    (``media-grouped-<N>/g000/ABC-00001.mp4``, 100 films per folder) is the
    layout the directory snapshot actually serves, so the NAS-style stat
    latency scenario measures both.
    """
    grouped_root = media_root.parent / f'media-grouped-{size}'
    marker = grouped_root / MEDIA_MARKER
    if not force and marker.is_file() and marker.read_text(encoding='utf-8').strip() == str(size):
        return grouped_root
    poster, fanart = artwork_bytes()
    for index in range(size):
        code = f'ABC-{index:05}'
        folder = grouped_root / grouped_folder(code)
        folder.mkdir(parents=True, exist_ok=True)
        video = folder / f'{code}.mp4'
        if not video.exists():
            video.write_bytes(b'x')
        (folder / f'{code}.nfo').write_text(nfo_text(index, code), encoding='utf-8')
        if index % GROUPED_PER_DIR == 0:
            (folder / 'poster.jpg').write_bytes(poster)
            (folder / 'fanart.jpg').write_bytes(fanart)
    marker.write_text(str(size) + '\n', encoding='utf-8')
    return grouped_root


def grouped_folder(code: str) -> str:
    return f'g{int(code.split("-")[1]) // GROUPED_PER_DIR:03d}'


def grouped_base_map(old_base: str, new_base: str) -> dict[str, str]:
    """Every stored spelling of the fixture base path -> its grouped spelling.

    Paths appear plain (config JSON after parsing), JSON-escaped (summary and
    payload text) and slash-normalised (``film_added.film_key`` keeps forward
    slashes even on Windows), so all three forms are rewritten.
    """
    mapping = {old_base: new_base}
    if '\\' in old_base:
        mapping[old_base.replace('\\', '\\\\')] = new_base.replace('\\', '\\\\')
        mapping[old_base.replace('\\', '/')] = new_base.replace('\\', '/')
    return mapping


def rewrite_grouped_text(text: str, bases: dict[str, str]) -> str:
    """Repoint every ``<media base><sep>ABC-<nnnnn>`` path at the grouped layout.

    Works on stored JSON text as well as plain columns, so it covers
    ``library_films.summary/payload``, ``tasks.summary/payload/group_key`` and
    ``film_added.film_key`` (the latter stores forward slashes, ``tasks.group_key``
    stores a lowercased path) in one pass.
    """
    if not text or ('ABC-' not in text and 'abc-' not in text):
        return text
    variants = sorted(bases, key=len, reverse=True)
    lookup = {key.lower(): value for key, value in bases.items()}
    pattern = re.compile('(' + '|'.join(re.escape(base) for base in variants) + r')([\\/\\\\]+)ABC-(\d{5})',
                         re.IGNORECASE)

    def repl(match: re.Match) -> str:
        matched_base = str(match.group(1))
        separator = str(match.group(2))
        base = bases.get(matched_base, lookup.get(matched_base.lower(), matched_base))
        folder = f'g{int(str(match.group(3))) // GROUPED_PER_DIR:03d}'
        if matched_base.islower():
            base = base.lower()
        return f'{base}{separator}{folder}'

    return pattern.sub(repl, text)


def rewrite_grouped_data(source_data: Path, target_data: Path, media_root: Path, grouped_root: Path) -> None:
    """Copy the per-film data dir and repoint every stored path at the grouped layout."""
    if target_data.exists():
        shutil.rmtree(target_data)
    target_data.parent.mkdir(parents=True, exist_ok=True)
    shutil.copytree(source_data, target_data)
    bases = grouped_base_map(str(media_root), str(grouped_root))
    connection = sqlite3.connect(target_data / 'tasks.db')
    try:
        jobs = (
            ('SELECT rowid, summary, payload FROM library_films',
             'UPDATE library_films SET summary = ?, payload = ? WHERE rowid = ?'),
            ('SELECT rowid, summary, payload, group_key FROM tasks',
             'UPDATE tasks SET summary = ?, payload = ?, group_key = ? WHERE rowid = ?'),
            ('SELECT rowid, film_key FROM film_added',
             'UPDATE film_added SET film_key = ? WHERE rowid = ?'),
        )
        for select_sql, update_sql in jobs:
            updates = []
            for row in connection.execute(select_sql).fetchall():
                values = [rewrite_grouped_text(value, bases) for value in row[1:]]
                if values != list(row[1:]):
                    updates.append((*values, row[0]))
            if updates:
                connection.executemany(update_sql, updates)
        connection.commit()
    finally:
        connection.close()
    bridge_path = target_data / 'fnos_bridge.json'
    if bridge_path.is_file():
        try:
            bridge = json.loads(bridge_path.read_text(encoding='utf-8'))
        except ValueError:
            bridge = None
        if isinstance(bridge, dict) and isinstance(bridge.get('media_dirs'), list):
            bridge['media_dirs'] = [rewrite_grouped_base(str(item), bases) for item in bridge['media_dirs']]
            bridge_path.write_text(json.dumps(bridge, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')


def rewrite_grouped_base(value: str, bases: dict[str, str]) -> str:
    """Repoint a plain config path (fnos_bridge media_dirs) at the grouped root."""
    for old, new in sorted(bases.items(), key=lambda item: len(item[0]), reverse=True):
        if len(value) >= len(old) and value[:len(old)].lower() == old.lower():
            return new + value[len(old):]
    return value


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

        # Item 189 B10: grouped media layout + its own data copy, so the
        # NAS-style stat latency scenario measures a shared-directory library
        # next to the one-folder-per-film default.
        grouped_root = write_grouped_media(media_root, size, force)
        grouped_target = output / f'size-grouped-{size}' / 'data'
        rewrite_grouped_data(target, grouped_target, media_root, grouped_root)

        media_files, media_bytes, media_sha = tree_digest(media_root)
        data_files, data_bytes, data_sha = tree_digest(target)
        database = target / 'tasks.db'
        grouped_files, grouped_bytes, grouped_sha = tree_digest(grouped_root)
        grouped_data_files, grouped_data_bytes, grouped_data_sha = tree_digest(grouped_target)
        grouped_db = grouped_target / 'tasks.db'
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
            'grouped': {
                'per_dir': GROUPED_PER_DIR,
                'media_dir': f'media-grouped-{size}',
                'data_dir': f'size-grouped-{size}/data',
                'media_files': grouped_files,
                'media_bytes': grouped_bytes,
                'media_tree_sha256': grouped_sha,
                'data_files': grouped_data_files,
                'data_bytes': grouped_data_bytes,
                'data_tree_sha256': grouped_data_sha,
                'tasks_db_bytes': grouped_db.stat().st_size,
                'tasks_db_sha256': file_sha256(grouped_db),
            },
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
