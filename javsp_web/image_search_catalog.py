"""Read local film ownership from the existing durable catalog."""
from dataclasses import dataclass
import hashlib
import json
import os
from pathlib import Path

from . import storage, task_store
from .scrape_status import VIDEO_EXTENSIONS, internal_media_path, movie_file_key

IMAGE_SUFFIXES = {'.jpg', '.jpeg', '.png', '.webp'}


@dataclass(frozen=True, slots=True)
class Film:
    id: str
    title: str
    code: str
    videos: tuple[Path, ...]
    explicit: tuple[tuple[str, Path], ...]
    overrides: frozenset[str]
    revision: bytes

    @classmethod
    def from_row(cls, row):
        film_id, summary, payload = row
        summary, payload = json.loads(summary), json.loads(payload)
        organizer = payload.get('file_organizer') or {}
        paths = organizer.get('organized_files') or payload.get('input_files') or [payload.get('input_directory')]
        videos = tuple(dict.fromkeys(Path(value) for value in paths if value and Path(value).is_absolute()
                                      and Path(value).suffix.lower() in VIDEO_EXTENSIONS and not internal_media_path(value)))
        metadata = (summary.get('progress') or {}).get('metadata') or {}
        output = (summary.get('progress') or {}).get('output') or {}
        output = output | (payload.get('image_output') or {})
        override = payload.get('artwork_override') or {}
        explicit = tuple((kind, Path(value)) for kind, field in (('cover', 'poster_file'), ('fanart', 'fanart_file'))
                         for value in (override[kind] if kind in override else [output.get(field)])
                         if value and Path(value).is_absolute())
        revision = hashlib.sha256(json.dumps([list(map(str, videos)), [(kind, str(path)) for kind, path in explicit],
                                              sorted(override)], ensure_ascii=False).encode()).digest()
        return cls(film_id, metadata.get('title') or summary.get('title') or '未命名影片',
                   metadata.get('dvdid') or '', videos, explicit, frozenset(override), revision)

    def artwork(self, video):
        root = video.parent
        if root == root.parent:
            return {}
        # One directory listing with cached entry state instead of a stat per sibling.
        try:
            with os.scandir(root) as listing:
                entries = list(listing)
        except OSError:
            return {}
        videos = {movie_file_key(entry.name) for entry in entries
                  if _suffix(entry.name) in VIDEO_EXTENSIONS and entry.is_file()}
        isolated = videos == {movie_file_key(video)}
        stems = {_stem(video.name), movie_file_key(video)}
        named = {f'{stem}-{tag}': kind for stem in stems
                 for tag, kind in (('poster', 'cover'), ('cover', 'cover'), ('fanart', 'fanart'), ('thumb', 'fanart'))}
        generic = {'poster': 'cover', 'cover': 'cover', 'fanart': 'fanart', 'thumb': 'fanart'} if isolated else {}
        paths = {}
        local = set()
        for entry in entries:
            if not entry.is_file() or entry.is_symlink() or _suffix(entry.name) not in IMAGE_SUFFIXES:
                continue
            local.add(entry.name)
            stem = _stem(entry.name)
            kind = named.get(stem) or generic.get(stem)
            if kind and kind not in self.overrides:
                paths[Path(entry.path)] = kind
        for kind, path in self.explicit:
            if not (isolated or named.get(_stem(path.name)) == kind):
                continue
            if path.parent == root:
                if path.name in local:
                    paths[path] = kind
            elif local_artwork(path, root):
                paths[path] = kind
        if 'fanart' not in self.overrides and isolated:
            gallery = root / 'extrafanart'
            if not gallery.is_symlink() and gallery.is_dir():
                with os.scandir(gallery) as listing:
                    for entry in listing:
                        if (entry.is_file() and not entry.is_symlink()
                                and _suffix(entry.name) in IMAGE_SUFFIXES):
                            paths[Path(entry.path)] = 'fanart'
        if 'cover' not in self.overrides and self.id and Path(self.id).name == self.id:
            covers = storage.DATA_DIR / 'task-covers'
            fallback = covers / (self.id + '.jpg')
            if not covers.is_symlink() and local_artwork(fallback, covers):
                paths[fallback] = 'cover'
        return paths


def _suffix(name):
    """Path.suffix for one directory entry name, without building a Path."""
    index = name.rfind('.')
    return name[index:].lower() if index > 0 else ''


def _stem(name):
    index = name.rfind('.')
    return (name[:index] if index > 0 else name).casefold()


def local_artwork(path, root):
    return (path.suffix.lower() in IMAGE_SUFFIXES and not path.is_symlink()
            and (path.parent == root or (path.parent.parent == root and path.parent.name.casefold() == 'extrafanart'
                                         and not path.parent.is_symlink())) and path.is_file())


def films():
    last = ''
    while True:
        with task_store.connection() as db:
            rows = db.execute('SELECT id,summary,payload FROM library_films WHERE id>? ORDER BY id LIMIT 128', (last,)).fetchall()
        if not rows:
            return
        for row in rows:
            yield Film.from_row(row)
        last = rows[-1][0]


def film_by_id(film_id):
    with task_store.connection() as db:
        row = db.execute('SELECT id,summary,payload FROM library_films WHERE id=?', (film_id,)).fetchone()
    return Film.from_row(row) if row else None


def films_by_ids(film_ids):
    """Several catalog films over one connection; a search checks up to 60 at once."""
    ids = list(dict.fromkeys(film_ids))
    found = {}
    for start in range(0, len(ids), 500):
        chunk = ids[start:start + 500]
        with task_store.connection() as db:
            rows = db.execute('SELECT id,summary,payload FROM library_films WHERE id IN ('
                              + ','.join('?' * len(chunk)) + ')', chunk).fetchall()
        for row in rows:
            found[row[0]] = Film.from_row(row)
    return found
