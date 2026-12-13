"""飞牛影视（fnOS trim.media）SQLite 数据库操作。

飞牛影视对无法匹配自家影片库的文件会直接降级成「视频」，不会读取 NFO，
所以这里把 NFO 的元数据直接写进它的数据库，并补齐演员、标签和头像。
"""

import logging
import os
import sqlite3
import time
import uuid
from contextlib import closing, contextmanager

from . import images
from .config import to_host_path

log = logging.getLogger("trimdb")


def _same_value(existing, desired) -> bool:
    """Compare a SQLite value with the value the bridge is about to write.

    SQLite hands back TEXT for the fixture/legacy schemas while the bridge writes
    ints, so compare string forms; that is enough for every column written here.
    """
    if existing is None:
        return False
    if isinstance(existing, (int, float)) and isinstance(desired, (int, float)):
        return existing == desired
    return str(existing) == str(desired)


class TrimDB:
    def __init__(self, path, img_root, dry_run=False, backup=True, proxy="",
                 overwrite=True, download_images=True, http_timeout=25,
                 max_img_bytes=8 * 1024 * 1024, path_map=None):
        self.path = path
        self.img_root = img_root
        self.dry_run = dry_run
        self.backup = backup
        self.proxy = proxy
        self.overwrite = overwrite
        self.download_images = download_images
        self.http_timeout = http_timeout
        self.max_img_bytes = max_img_bytes
        self.path_map = path_map or {}
        self._backed_up = False
        self._columns = {}
        self._defer = 0
        self.conn = None

    # ---------- 事务 ----------

    def _commit(self):
        """Commit now, or once when a deferred per-film block finishes."""
        if self._defer:
            return
        self.conn.commit()

    @contextmanager
    def deferred(self):
        """Group a film's item/actor-link/tag writes into one commit instead of five."""
        if self.dry_run or self.conn is None:
            yield
            return
        self._defer += 1
        try:
            yield
        except BaseException:
            self._defer -= 1
            if not self._defer:
                self.conn.rollback()
            raise
        else:
            self._defer -= 1
            if not self._defer:
                self.conn.commit()

    def to_host_path(self, path):
        return to_host_path(path, self.path_map)

    # ---------- 连接 ----------

    def open(self):
        if not os.path.exists(self.path):
            raise FileNotFoundError(
                "数据库不存在：%s（请确认容器已将 /usr/local/apps/@appdata/trim.media/database 挂载到 /trim/db）"
                % self.path
            )
        self.conn = sqlite3.connect(self.path, timeout=30)
        self.conn.execute("PRAGMA busy_timeout=15000")
        self.conn.row_factory = sqlite3.Row
        self._load_columns()
        return self

    def close(self):
        if self.conn is not None:
            self.conn.close()
            self.conn = None

    def __enter__(self):
        return self.open()

    def __exit__(self, *exc_info):
        self.close()

    def _load_columns(self):
        for table in ("item", "person", "item_person", "item_tag"):
            rows = self.conn.execute("PRAGMA table_info(%s)" % table).fetchall()
            self._columns[table] = {row["name"] for row in rows}

    def has_column(self, table, column):
        return column in self._columns.get(table, set())

    def _ensure_backup(self):
        if self._backed_up or not self.backup:
            return
        stamp = time.strftime("%Y%m%d-%H%M%S")
        target = "%s.nfo-bridge-%s-%s.bak" % (self.path, stamp, uuid.uuid4().hex[:8])
        try:
            # SQLite's backup API includes committed WAL pages in a consistent snapshot.
            with closing(sqlite3.connect(target)) as backup:
                self.conn.backup(backup)
            log.info("已备份数据库：%s", os.path.basename(target))
        except (OSError, sqlite3.Error) as exc:
            raise RuntimeError("数据库备份失败，已停止写入：%s" % exc) from exc
        self._backed_up = True

    # ---------- 查询 ----------

    def find_item_for_video(self, video_path, *, allow_directory=True):
        """按视频路径找条目，优先 Video，其次同目录的 Directory。"""
        host_path = self.to_host_path(video_path)
        row = self.conn.execute(
            "SELECT guid, type, path FROM item WHERE path = ? LIMIT 1", (host_path,)
        ).fetchone()
        if row or not allow_directory:
            return row

        directory = self.to_host_path(os.path.dirname(video_path))
        row = self.conn.execute(
            "SELECT guid, type, path FROM item WHERE path = ? AND type = 'Directory' LIMIT 1",
            (directory,),
        ).fetchone()
        return row

    def find_item_any_by_dir(self, directory):
        host_dir = self.to_host_path(directory)
        return self.conn.execute(
            "SELECT guid, type, path FROM item WHERE path = ? LIMIT 1", (host_dir,)
        ).fetchone()

    def register_subtitles(self, pairs):
        if self.dry_run:
            return 0
        pending = []
        for video, subtitle in pairs:
            rows = self.conn.execute('SELECT guid FROM item_media WHERE path=? LIMIT 2',
                                     (self.to_host_path(str(video)),)).fetchall()
            if len(rows) != 1:
                continue
            media_guid = rows[0]['guid']
            path = self.to_host_path(str(subtitle))
            codec = {'.srt': 'subrip', '.ass': 'ass'}[subtitle.suffix.lower()]
            existing = self.conn.execute('SELECT * FROM media_stream WHERE media_guid=? AND filepath=?', (media_guid, path)).fetchone()
            columns = {row['name']: row for row in self.conn.execute('PRAGMA table_info(media_stream)')}
            if existing is None or any(existing[name] is None for name in columns if name not in ('source_id',)):
                pending.append((media_guid, subtitle.stem, path, codec))
        if not pending:
            return 0
        self._ensure_backup()
        self.conn.execute('BEGIN IMMEDIATE')
        with self.conn:
            before = self.conn.total_changes
            now = int(time.time() * 1000)
            for media_guid, title, path, codec in pending:
                values = {}
                for name, column in columns.items():
                    if name in ('guid', 'media_guid'):
                        continue
                    if column['dflt_value'] is not None:
                        values[name] = self.conn.execute('SELECT ' + column['dflt_value']).fetchone()[0]
                        continue
                    values[name] = '' if 'TEXT' in column['type'].upper() else 0
                values.update(media_guid=media_guid, title=title, origin_filename=title, filepath=path,
                              codec_name=codec, codec_type='subtitle', language='zh', is_external=1,
                              status=1, ext1=1, create_time=now, update_time=now)
                if 'pix_fmt' in columns:
                    values['pix_fmt'] = 'srt' if codec == 'subrip' else 'ass'
                existing = self.conn.execute('SELECT guid FROM media_stream WHERE media_guid=? AND filepath=?', (media_guid, path)).fetchone()
                if existing:
                    fixes = {name: value for name, value in values.items() if name != 'create_time'}
                    self.conn.execute('UPDATE media_stream SET ' + ','.join('"'+name+'"=coalesce("'+name+'",?)' for name in fixes) + ' WHERE guid=?', (*fixes.values(), existing['guid']))
                else:
                    values = {'guid': uuid.uuid4().hex, **values}
                    self.conn.execute('INSERT INTO media_stream (' + ','.join('"'+name+'"' for name in values) + ') VALUES (' + ','.join('?' for _ in values) + ')', tuple(values.values()))
            return self.conn.total_changes - before

    # ---------- 写入 ----------

    def update_item(self, guid, meta):
        """更新影片元数据；只写数据库里真实存在的列。"""
        values = {
            "title": meta.get("title"),
            "original_title": meta.get("original_title"),
            "sort_title": meta.get("num") or meta.get("title"),
            "overview": meta.get("plot"),
            "runtime": meta.get("runtime") or 0,
            "release_date": meta.get("premiered") or None,
            "adult": 1 if meta.get("is_adult") else 0,
            "status": "Released",
            "fetch_status": 1,
            "type": "Movie",
            "nfo_path": meta.get("nfo_path"),
        }
        if meta.get("mpaa"):
            values["content_ratings"] = meta["mpaa"]

        payload = {}
        for column, value in values.items():
            if not self.has_column("item", column):
                continue
            if value is None or value == "":
                continue
            if not self.overwrite and self._has_value(guid, column):
                continue
            payload[column] = value

        if not payload:
            return 0
        # Diff against the live row: an unchanged film must not bump update_time
        # (fnOS treats that as new content) or rewrite identical columns.
        row = self.conn.execute("SELECT * FROM item WHERE guid = ?", (guid,)).fetchone()
        if row is not None:
            payload = {column: value for column, value in payload.items()
                       if not _same_value(row[column], value)}
        if not payload:
            return 0

        if self.dry_run:
            log.info("[dry-run] 将更新 %s：%s", guid[:8], ", ".join(sorted(payload)))
            return len(payload)

        self._ensure_backup()
        assignments = ", ".join("%s = ?" % column for column in payload)
        params = list(payload.values())
        if self.has_column("item", "update_time"):
            assignments += ", update_time = ?"
            params.append(int(time.time() * 1000))
        params.append(guid)
        cursor = self.conn.execute(
            "UPDATE item SET %s WHERE guid = ?" % assignments, params
        )
        self._commit()
        return cursor.rowcount

    def update_overview_if_empty(self, guid, overview):
        """Write only overview, and only while it is still empty.

        Used by the incremental missing-plot pass so it never touches title,
        actors, tags, artwork, or update_time, and never overwrites a synopsis
        that appeared after detection.
        """
        text = str(overview or "").strip()
        if not text or not self.has_column("item", "overview"):
            return False
        if self.dry_run:
            row = self.conn.execute(
                "SELECT 1 FROM item WHERE guid=? AND (overview IS NULL OR trim(overview)='')",
                (guid,),
            ).fetchone()
            return bool(row)
        self._ensure_backup()
        cursor = self.conn.execute(
            "UPDATE item SET overview=? WHERE guid=? "
            "AND (overview IS NULL OR trim(overview)='')",
            (text, guid),
        )
        self.conn.commit()
        return cursor.rowcount > 0

    def _has_value(self, guid, column):
        row = self.conn.execute(
            "SELECT %s FROM item WHERE guid = ?" % column, (guid,)
        ).fetchone()
        return bool(row and row[0])

    def ensure_person(self, name, thumb_url="", *, aliases=(), item_guid=None):
        """返回演员 guid；不存在则创建，并按需下载头像。"""
        names = (name, *aliases)
        slots = ", ".join("?" for _ in names)
        row = self.conn.execute(
            f"SELECT p.guid, p.profile_path FROM person p WHERE p.name IN ({slots}) "
            "ORDER BY EXISTS (SELECT 1 FROM item_person ip "
            "WHERE ip.item_guid = ? AND ip.person_guid = p.guid AND ip.job = 'Actor') DESC, "
            "(p.name = ?) DESC, p.guid LIMIT 1",
            (*names, item_guid, name),
        ).fetchone()
        if row:
            guid = row["guid"]
            if not row["profile_path"] and thumb_url and self.download_images:
                self._attach_avatar(guid, thumb_url)
            return guid

        guid = uuid.uuid4().hex
        now = int(time.time() * 1000)
        payload = {
            "guid": guid,
            "lan": "zh-CN",
            "name": name,
            "original_name": name,
            "know_for_department": "Acting",
            "gender": 1,
            "create_time": now,
            "update_time": now,
        }
        payload = {k: v for k, v in payload.items() if self.has_column("person", k)}

        if self.dry_run:
            log.info("[dry-run] 将新建演员：%s", name)
            return guid

        columns = ", ".join(payload)
        placeholders = ", ".join("?" for _ in payload)
        self._ensure_backup()
        self.conn.execute(
            "INSERT INTO person (%s) VALUES (%s)" % (columns, placeholders),
            list(payload.values()),
        )
        self.conn.commit()

        if thumb_url and self.download_images:
            self._attach_avatar(guid, thumb_url)

        return guid

    def _attach_avatar(self, guid, url):
        relative = images.fetch_and_store(
            url,
            self.img_root,
            guid,
            proxy=self.proxy,
            timeout=self.http_timeout,
            max_bytes=self.max_img_bytes,
        )
        if not relative:
            return False
        if self.dry_run:
            log.info("[dry-run] 头像将保存到 %s", relative)
            return True
        self.conn.execute(
            "UPDATE person SET profile_path = ?, update_time = ? WHERE guid = ?",
            (relative, int(time.time() * 1000), guid),
        )
        self.conn.commit()
        return True

    def update_artwork(self, guid, poster=None, fanart=None):
        """写入封面/背景（poster/fanart 为 (relative_path, width, height) 或 None）。"""
        sets = []
        args = []
        if poster:
            if self.has_column("item", "posters"):
                sets.append("posters = ?")
                args.append(poster[0])
            if self.has_column("item", "poster_width"):
                sets.append("poster_width = ?")
                args.append(poster[1])
            if self.has_column("item", "poster_height"):
                sets.append("poster_height = ?")
                args.append(poster[2])
            if self.has_column("item", "poster_type"):
                sets.append("poster_type = 0")
            if self.has_column("item", "poster_height_width_try"):
                sets.append("poster_height_width_try = 0")
        if fanart:
            if self.has_column("item", "backdrops"):
                sets.append("backdrops = ?")
                args.append(fanart[0])
            if self.has_column("item", "backdrop_width"):
                sets.append("backdrop_width = ?")
                args.append(fanart[1])
            if self.has_column("item", "backdrop_height"):
                sets.append("backdrop_height = ?")
                args.append(fanart[2])
            if self.has_column("item", "backdrop_height_width_try"):
                sets.append("backdrop_height_width_try = 0")
        if not sets:
            return 0
        if self.dry_run:
            return len(sets)
        sets.append("update_time = ?")
        args.append(int(time.time() * 1000))
        args.append(guid)
        cursor = self.conn.execute("UPDATE item SET %s WHERE guid = ?" % ", ".join(sets), args)
        self.conn.commit()
        return cursor.rowcount

    def find_directory_item(self, host_directory):
        if not self.has_column("item", "path"):
            return None
        return self.conn.execute(
            "SELECT guid, type, path FROM item WHERE path = ? LIMIT 1", (host_directory,)
        ).fetchone()

    def items_for_directory(self, host_directory):
        """The directory row plus the film rows directly inside it.

        Artwork used to be written to the single directory row, leaving a film
        row (older name, fnOS re-created entry) pointing at the previous image.
        LIKE wildcards in the folder name are escaped, and only direct children
        are returned so a parent poster never lands on nested films.
        """
        if not self.has_column("item", "path"):
            return []
        prefix = host_directory.rstrip("/\\") + "/"
        escaped = prefix.replace("\\", "\\\\").replace("%", "\\%").replace("_", "\\_")
        rows = self.conn.execute(
            "SELECT guid, type, path FROM item WHERE path = ? OR path LIKE ? ESCAPE '\\'",
            (host_directory, escaped + "%"),
        ).fetchall()
        return [row for row in rows
                if str(row["path"]) == host_directory
                or "/" not in str(row["path"])[len(prefix):].rstrip("/")]

    def link_person(self, item_guid, person_guid, order=0):
        exists = self.conn.execute(
            "SELECT 1 FROM item_person WHERE item_guid = ? AND person_guid = ? AND job = 'Actor' LIMIT 1",
            (item_guid, person_guid),
        ).fetchone()
        if exists:
            return 0
        if self.dry_run:
            return 1
        self._ensure_backup()
        self.conn.execute(
            'INSERT INTO item_person (item_guid, person_guid, role, job, "order", department) '
            "VALUES (?, ?, ?, ?, ?, ?)",
            (item_guid, person_guid, "", "Actor", order, ""),
        )
        self._commit()
        return 1

    def prune_actor_alias_links(self, item_guid, person_guid, names):
        """Remove only plain actor links resolved to this movie's retained actor."""
        if self.dry_run:
            return
        slots = ", ".join("?" for _ in names)
        candidates = f"""
            WITH cast AS (
                SELECT p.guid, p.name, ip.role, ip.department
                FROM item_person ip JOIN person p ON p.guid = ip.person_guid
                WHERE ip.item_guid = ? AND ip.job = 'Actor' AND p.name IN ({slots})
            )
            SELECT c.guid FROM cast c JOIN cast kept ON kept.guid = ?
            WHERE c.name <> kept.name
              AND coalesce(c.role, '') = '' AND coalesce(c.department, '') = ''
              AND NOT EXISTS (SELECT 1 FROM cast GROUP BY name HAVING count(DISTINCT guid) > 1)
        """
        params = (item_guid, *names, person_guid)
        if not self.conn.execute(candidates, params).fetchone():
            return
        self._ensure_backup()
        with self.conn:
            self.conn.execute(
                f"DELETE FROM item_person WHERE item_guid = ? AND job = 'Actor' "
                "AND coalesce(role, '') = '' AND coalesce(department, '') = '' "
                f"AND person_guid IN ({candidates})",
                (item_guid, *params),
            )

    def set_tags(self, item_guid, tags, tag_type="Genre"):
        added = 0
        for tag in tags:
            if not tag:
                continue
            exists = self.conn.execute(
                "SELECT 1 FROM item_tag WHERE item_guid = ? AND tag = ? AND type = ? LIMIT 1",
                (item_guid, tag, tag_type),
            ).fetchone()
            if exists:
                continue
            if self.dry_run:
                added += 1
                continue
            self.conn.execute(
                "INSERT OR REPLACE INTO item_tag (item_guid, tag, type) VALUES (?, ?, ?)",
                (item_guid, tag, tag_type),
            )
            added += 1
        if added and not self.dry_run:
            self._commit()
        return added
