"""Read local film ownership from the existing durable catalog."""
import collections
from dataclasses import dataclass
import hashlib
import json
import os
from pathlib import Path
import threading

from . import media_index, storage, task_store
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
        siblings = list(root.iterdir())
        names = {movie_file_key(path) for path in siblings if path.suffix.lower() in VIDEO_EXTENSIONS and path.is_file()}
        isolated = names == {movie_file_key(video)}
        stems = {video.stem.casefold(), movie_file_key(video)}
        named = {f'{stem}-{tag}': kind for stem in stems
                 for tag, kind in (('poster', 'cover'), ('cover', 'cover'), ('fanart', 'fanart'), ('thumb', 'fanart'))}
        generic = {'poster': 'cover', 'cover': 'cover', 'fanart': 'fanart', 'thumb': 'fanart'} if isolated else {}
        paths = {}
        for path in siblings:
            kind = named.get(path.stem.casefold()) or generic.get(path.stem.casefold())
            if kind and kind not in self.overrides and local_artwork(path, root):
                paths[path] = kind
        for kind, path in self.explicit:
            if (isolated or named.get(path.stem.casefold()) == kind) and local_artwork(path, root):
                paths[path] = kind
        if 'fanart' not in self.overrides and isolated:
            gallery = root / 'extrafanart'
            if not gallery.is_symlink() and gallery.is_dir():
                for path in gallery.iterdir():
                    if local_artwork(path, root):
                        paths[path] = 'fanart'
        if 'cover' not in self.overrides and self.id and Path(self.id).name == self.id:
            covers = storage.DATA_DIR / 'task-covers'
            fallback = covers / (self.id + '.jpg')
            if not covers.is_symlink() and local_artwork(fallback, covers):
                paths[fallback] = 'cover'
        return paths


def local_artwork(path, root):
    return (path.suffix.lower() in IMAGE_SUFFIXES and not path.is_symlink()
            and (path.parent == root or (path.parent.parent == root and path.parent.name.casefold() == 'extrafanart'
                                         and not path.parent.is_symlink())) and path.is_file())


_artwork_cache: "collections.OrderedDict[tuple, tuple[int, dict]]" = collections.OrderedDict()
_artwork_lock = threading.Lock()
_ARTWORK_LIMIT = 256


def artwork_for(film, video):
    """Artwork mapping for one video; adding, removing or renaming a file changes the directory mtime."""
    video = Path(video)
    key = (film.id, film.revision, media_index.key(video))
    try:
        directory_mtime = os.stat(video.parent).st_mtime_ns
    except OSError:
        return film.artwork(video)
    with _artwork_lock:
        cached = _artwork_cache.get(key)
        if cached is not None and cached[0] == directory_mtime:
            _artwork_cache.move_to_end(key)
            return cached[1]
    mapping = film.artwork(video)
    with _artwork_lock:
        _artwork_cache[key] = (directory_mtime, mapping)
        while len(_artwork_cache) > _ARTWORK_LIMIT:
            _artwork_cache.popitem(last=False)
    return mapping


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
