"""Incremental image index, independent of task history and settings."""
import collections
from contextlib import closing
import hashlib
from io import BytesIO
import logging
from pathlib import Path
import re
import sqlite3
import stat
import threading
import time
import unicodedata
from urllib.parse import quote

from . import media_index
from .image_search_catalog import film_by_id, films, films_by_ids
from .image_search_features import Features, InvalidImage, MAX_UPLOAD, MODEL, open_image
from .timeutils import local_now

_LOG = logging.getLogger(__name__)
_INTERVAL = 300
_LIMIT = 12
_CANDIDATES = 60
_SCHEMA = '''
    CREATE TABLE IF NOT EXISTS images (
        id TEXT PRIMARY KEY, film_id TEXT NOT NULL, kind TEXT NOT NULL, path TEXT NOT NULL,
        video TEXT NOT NULL, video_hash TEXT NOT NULL, revision BLOB NOT NULL,
        stamp TEXT NOT NULL, digest BLOB NOT NULL, ratio REAL NOT NULL, gradient BLOB NOT NULL, colors BLOB NOT NULL
    );
    CREATE INDEX IF NOT EXISTS image_search_film ON images(film_id);
    CREATE TABLE IF NOT EXISTS video_bindings (film_id TEXT, digest TEXT, PRIMARY KEY(film_id,digest));
'''


class ScanStopped(Exception):
    pass


# Encoded thumbnails are pure functions of the indexed image bytes, so only a
# proven-identical source may reuse one. Sixteen MiB keeps a warm page cheap.
_THUMBNAIL_LIMIT = 64
_THUMBNAIL_BYTES = 16 * 1024 * 1024
_thumbnail_lock = threading.Lock()
_thumbnail_cache: "collections.OrderedDict[tuple, bytes]" = collections.OrderedDict()
_thumbnail_inflight: dict = {}
_thumbnail_total = 0


def _shared_thumbnail(key, produce):
    """Run one generation per thumbnail key; concurrent callers wait for its bytes."""
    while True:
        with _thumbnail_lock:
            cached = _thumbnail_cache.get(key)
            if cached is not None:
                _thumbnail_cache.move_to_end(key)
                return cached
            event = _thumbnail_inflight.get(key)
            if event is None:
                event = _thumbnail_inflight[key] = threading.Event()
                break
        event.wait()
    content = None
    try:
        content = produce()
        return content
    finally:
        with _thumbnail_lock:
            _thumbnail_inflight.pop(key, None)
            if content is not None:
                _remember_thumbnail(key, content)
            event.set()


def _remember_thumbnail(key, content):
    global _thumbnail_total
    _thumbnail_cache[key] = content
    _thumbnail_total += len(content)
    while len(_thumbnail_cache) > _THUMBNAIL_LIMIT or _thumbnail_total > _THUMBNAIL_BYTES:
        _, dropped = _thumbnail_cache.popitem(last=False)
        _thumbnail_total -= len(dropped)


def file_stamp(path):
    info = path.stat()
    if not stat.S_ISREG(info.st_mode) or path.is_symlink():
        raise OSError('不是普通文件')
    return ':'.join(map(str, (info.st_mtime_ns, info.st_ctime_ns, info.st_size, info.st_dev, info.st_ino)))


def read_picture(path, stamp):
    with path.open('rb') as stream:
        content = stream.read(MAX_UPLOAD + 1)
    if not content or len(content) > MAX_UPLOAD or file_stamp(path) != stamp:
        raise OSError('图片超出大小限制或在读取期间变化')
    return content


class _Checks:
    """Per-request proofs: one video fingerprint and one directory listing per film.

    Content stays re-read per request because a replaced file can restore its
    mtime; only work that is provably stable within the request is reused.
    """

    def __init__(self):
        self.fingerprints = {}
        self.listings = {}

    def fingerprint(self, video):
        key = media_index.key(video)
        if key not in self.fingerprints:
            self.fingerprints[key] = media_index.fingerprint(video)
        return self.fingerprints[key]

    def artwork(self, film, video):
        key = (film.id, media_index.key(video))
        if key not in self.listings:
            self.listings[key] = film.artwork(video)
        return self.listings[key]


def _normalized_code(value):
    code = unicodedata.normalize('NFKC', value).strip().upper()
    code = re.sub(r'[\s_‐‑‒–—−]+', '-', code)
    code = re.sub(r'^FC-?2-?(?:PPV-?)?(?=\d)', 'FC2-', code)
    return re.sub(r'^([A-Z]+)-(?=\d)', r'\1', code)


def _match_result(matches):
    versions = list(matches.values())
    best = versions[0]
    primary = next((version for version in versions if not version['film_id'].startswith('indexed-')), best)
    return {**primary, 'score': best['score'], 'kind': best['kind'], 'image_url': best['image_url'],
            'versions': [match for match in versions if match is not primary]}


class ImageIndex:
    def __init__(self, path, *, scan_delay=2):
        self.path = path
        self.scan_delay = scan_delay
        self.query_slots = threading.BoundedSemaphore(2)
        self.condition = threading.Condition()
        self.stop_event = threading.Event()
        self.thread = None
        self.pending = True
        self.rebuild = False
        self.paused = False
        self.building = False
        self.finished_at = None
        self.detail = None
        self.images = self.films = self.skipped = self.scanned = 0
        self.dirty = set()

    def status(self):
        with self.condition:
            if self.paused:
                state = 'paused'
            elif self.building or self.pending:
                state = 'building'
            elif self.detail:
                state = 'error'
            else:
                state = 'ready' if self.finished_at else 'waiting'
            return {'state': state, 'ready': self.finished_at is not None and self.detail is None,
                    'images': self.images, 'films': self.films, 'skipped': self.skipped, 'scanned_films': self.scanned,
                    'last_finished_at': self.finished_at, 'detail': self.detail, 'model': MODEL}

    def set_paused(self, paused):
        with self.condition:
            self.paused = paused
            if not paused:
                self.pending = True
            self.condition.notify_all()
            return self.status()

    def schedule_rebuild(self):
        with self.condition:
            self.rebuild = self.pending = True
            self.condition.notify_all()
            return self.status()

    def start(self):
        self.thread = threading.Thread(target=self._run, name='image-search-index', daemon=True)
        self.thread.start()

    def stop(self):
        with self.condition:
            self.stop_event.set()
            self.condition.notify_all()
        self.thread.join(timeout=1)

    def _run(self):
        while not self.stop_event.is_set():
            with self.condition:
                self.condition.wait_for(lambda: self.stop_event.is_set() or (self.pending and not self.paused), _INTERVAL)
                if self.stop_event.is_set():
                    return
                if self.paused:
                    continue
            self.scan()

    def _connect(self):
        connection = sqlite3.connect(self.path, timeout=3)
        connection.row_factory = sqlite3.Row
        return connection

    def scan(self, *, rebuild=False):
        with self.condition:
            if self.building or self.paused or self.stop_event.is_set():
                return
            self.building = True
            rebuild = rebuild or self.rebuild
            self.pending = self.rebuild = False
            dirty, self.dirty = self.dirty, set()
            self.scanned = self.skipped = 0
        try:
            self.path.parent.mkdir(parents=True, exist_ok=True)
            with closing(self._connect()) as db:
                db.execute('PRAGMA journal_mode=WAL')
                db.executescript(_SCHEMA)
                self._scan(db, rebuild, dirty)
        except ScanStopped:
            with self.condition:
                self.rebuild |= rebuild
                self.pending = True
                self.dirty.update(dirty)
        except (OSError, sqlite3.Error, ValueError) as exc:
            _LOG.exception('Image search index scan failed')
            with self.condition:
                self.detail = ('SQLite 图片索引无法读取或写入，请检查数据目录权限和磁盘空间。若文件损坏，请从备份恢复。'
                               if isinstance(exc, sqlite3.Error) else '无法建立图片索引，请检查数据目录和影片资料。')
        finally:
            with self.condition:
                self.building = False

    def _checkpoint(self, started):
        delay = max(0, time.thread_time() - started) * self.scan_delay
        if self.paused or self.stop_event.wait(delay) or self.paused:
            raise ScanStopped

    def _scan(self, db, rebuild, dirty):
        # Stage writes in SQLite's temp database. The live index switches in a short transaction.
        db.executescript('''CREATE TEMP TABLE seen(id TEXT PRIMARY KEY);
            CREATE TEMP TABLE changed AS SELECT * FROM images WHERE 0;
            CREATE TEMP TABLE bindings AS SELECT * FROM video_bindings WHERE 0;''')
        bound = collections.defaultdict(set)
        for film_id, digest in db.execute('SELECT film_id,digest FROM video_bindings'):
            bound[film_id].add(digest)
        for film in films():
            started = time.thread_time()
            known = bound.get(film.id, ())
            previous = {} if rebuild else {row['id']: row for row in db.execute(
                'SELECT id,stamp,revision,video,video_hash FROM images WHERE film_id=?', (film.id,))}
            seen = set()
            for video in film.videos:
                try:
                    file_stamp(video)
                    fingerprint = media_index.fingerprint(video)
                    if known and fingerprint not in known:
                        self.skipped += 1
                        continue
                    if not known:
                        evidence = media_index.lookup(video)
                        if evidence and evidence.get('fingerprint') not in (None, fingerprint):
                            self.skipped += 1
                            continue
                        db.execute('INSERT INTO temp.bindings VALUES(?,?)', (film.id, fingerprint))
                    paths = film.artwork(video)
                except OSError:
                    continue
                for path, kind in paths.items():
                    self._checkpoint(started)
                    started = time.thread_time()
                    image_id = hashlib.sha256(f'{film.id}\0{kind}\0{path}'.encode()).hexdigest()
                    if image_id in seen:
                        continue
                    try:
                        stamp = file_stamp(path)
                        row = previous.get(image_id)
                        unchanged = (row and image_id not in dirty and row['stamp'] == stamp and row['revision'] == film.revision
                                     and row['video'] == str(video) and row['video_hash'] == fingerprint)
                        if not unchanged:
                            features = Features.extract(read_picture(path, stamp))
                            db.execute('INSERT INTO changed VALUES(?,?,?,?,?,?,?,?,?,?,?,?)',
                                       (image_id, film.id, kind, str(path), str(video), fingerprint, film.revision, stamp,
                                        features.digest, features.ratio, features.gradient, features.colors))
                        seen.add(image_id)
                    except (OSError, InvalidImage):
                        self.skipped += 1
            db.executemany('INSERT INTO seen VALUES(?)', ((image_id,) for image_id in seen))
            self.scanned += 1
            self._checkpoint(started)
        self._checkpoint(time.thread_time())
        with db:
            db.execute('INSERT OR IGNORE INTO video_bindings SELECT * FROM temp.bindings')
            db.execute('DELETE FROM images WHERE NOT EXISTS (SELECT 1 FROM seen WHERE seen.id=images.id)')
            db.execute('INSERT OR REPLACE INTO images SELECT * FROM changed')
            count, film_count = db.execute('SELECT count(*), count(DISTINCT film_id) FROM images').fetchone()
        with self.condition:
            self.finished_at = local_now().isoformat(timespec='seconds')
            self.images, self.films = count, film_count
            self.detail = None

    def _content(self, row):
        """The indexed image bytes, or None once the file changed. Content is never reused."""
        try:
            content = read_picture(Path(row['path']), row['stamp'])
            if hashlib.sha256(content).digest() == row['digest']:
                return content
        except OSError:
            return None
        self._invalidate(row)
        return None

    def _invalidate(self, row):
        with self.condition:
            self.dirty.add(row['id'])
            self.pending = True
            self.condition.notify_all()

    def _mapped(self, row, film, *, checks=None):
        """Whether the catalog still attributes these bytes to this film and kind."""
        if not film or row['revision'] != film.revision:
            return False
        video = Path(row['video'])
        if video not in film.videos:
            return False
        try:
            file_stamp(video)
            checks = checks or _Checks()
            return (checks.fingerprint(video) == row['video_hash']
                    and checks.artwork(film, video).get(Path(row['path'])) == row['kind'])
        except OSError:
            return False

    def _validated(self, row, film, *, checks=None):
        if self._content(row) is None:
            return None
        return True if self._mapped(row, film, checks=checks) else None

    def search(self, content, mime):
        features = Features.extract(content, mime)
        with closing(self._connect()) as db:
            db.create_function('similarity', 4, features.score, deterministic=True)
            rows = db.execute('''WITH scores AS MATERIALIZED (
                    SELECT id,film_id,similarity(digest,ratio,gradient,colors) AS score FROM images
                    WHERE ratio BETWEEN ? AND ? OR digest=?
                ) SELECT images.*,score FROM (
                    SELECT id,score,row_number() OVER(PARTITION BY film_id ORDER BY score DESC,id) AS rank
                    FROM scores WHERE score>=.82 ORDER BY rank,score DESC,id LIMIT ?
                ) ranked JOIN images USING(id) ORDER BY score DESC,id''',
                              (features.ratio - .14, features.ratio + .14, features.digest, _CANDIDATES)).fetchall()
        groups = {}
        matched = set()
        checks = _Checks()
        checked = films_by_ids({row['film_id'] for row in rows})
        for row in rows:
            film_id = row['film_id']
            if film_id in matched:
                continue
            film = checked.get(film_id)
            if not film:
                continue
            code = _normalized_code(film.code)
            group_key = (code, '') if code else ('', film_id)
            if len(groups) == _LIMIT and group_key not in groups:
                continue
            if self._validated(row, film, checks=checks) is None:
                continue
            matched.add(film_id)
            versions = groups.setdefault(group_key, {})
            # A shared number or matching artwork does not prove file identity.
            version_key = (media_index.key(row['video']), row['video_hash'])
            version = versions.get(version_key)
            identity = {'film_id': film_id, 'title': film.title, 'code': film.code,
                        'detail_url': '/next#/film/' + quote(film_id, safe='')}
            if version is None:
                video = Path(row['video'])
                versions[version_key] = {
                    **identity, 'file_label': '/'.join(filter(None, (video.parent.name, video.name))),
                    'score': row['score'], 'kind': row['kind'], 'image_url': '/api/image-search/images/' + row['id'],
                }
            elif version['film_id'].startswith('indexed-') and not film_id.startswith('indexed-'):
                version.update(identity)
        return [_match_result(versions) for versions in groups.values()]

    def thumbnail(self, image_id):
        with closing(self._connect()) as db:
            row = db.execute('SELECT * FROM images WHERE id=?', (image_id,)).fetchone()
        if row is None:
            return None
        content = self._content(row)
        if content is None or not self._mapped(row, film_by_id(row['film_id']), checks=_Checks()):
            return None
        return _shared_thumbnail((row['id'], row['digest'], row['stamp']), lambda: self._encode_thumbnail(content))

    @staticmethod
    def _encode_thumbnail(content):
        with open_image(content) as image:
            image.thumbnail((320, 320))
            out = BytesIO()
            image.save(out, 'JPEG', quality=82)
            return out.getvalue()
