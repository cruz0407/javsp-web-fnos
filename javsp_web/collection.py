"""Collection movie judgment.

The rules mirror SakuraMedia plugin ``sakuramedia_judge_collecttion_movie``
0.2.9 (Host API 18): a movie is a collection when its duration reaches 300
minutes, its number starts with OFJE/DVAJ/CJOB/REBD, or its number ends with a
configured suffix. The upstream defaults ship empty suffix and tag lists; this
implementation keeps the same defaults and also supports tag matching so the
stored rules can be audited without changing the visible behavior.

Judgment is a sidecar record keyed by the film's stable output folder (or number
when the folder is unavailable). Scraped metadata is never rewritten. A manual
decision always wins; automatic results never overwrite it.
"""
from __future__ import annotations

import json
import logging
import re
import threading
from dataclasses import dataclass
from datetime import datetime, timezone

from . import storage, task_store

COLLECTION = 'collection'
NOT_COLLECTION = 'not_collection'
UNJUDGED = 'unjudged'
MANUAL_STATES = (COLLECTION, NOT_COLLECTION)

DEFAULT_DURATION_THRESHOLD_MINUTES = 300
DEFAULT_NUMBER_FEATURES = ('OFJE', 'DVAJ', 'CJOB', 'REBD')
DEFAULT_SUFFIX_NUMBER_FEATURES: tuple[str, ...] = ()
DEFAULT_TAG_NAMES: tuple[str, ...] = ()

_SCHEMA = '''
CREATE TABLE IF NOT EXISTS film_collection (
    film_key TEXT PRIMARY KEY,
    manual_state TEXT NOT NULL DEFAULT '',
    auto_state TEXT NOT NULL DEFAULT '',
    auto_rule TEXT NOT NULL DEFAULT '',
    auto_reason TEXT NOT NULL DEFAULT '',
    auto_confidence REAL,
    auto_at TEXT NOT NULL DEFAULT '',
    manual_at TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT ''
)
'''

@dataclass(frozen=True)
class Rules:
    duration_threshold_minutes: int = DEFAULT_DURATION_THRESHOLD_MINUTES
    number_features: tuple[str, ...] = DEFAULT_NUMBER_FEATURES
    suffix_number_features: tuple[str, ...] = DEFAULT_SUFFIX_NUMBER_FEATURES
    tag_names: tuple[str, ...] = DEFAULT_TAG_NAMES

    def public(self) -> dict:
        return {
            'duration_threshold_minutes': self.duration_threshold_minutes,
            'number_features': list(self.number_features),
            'suffix_number_features': list(self.suffix_number_features),
            'tag_names': list(self.tag_names),
        }


RULES = Rules()
_RULES_CACHE = None
_RULES_LOCK = threading.RLock()


def _clean_features(values, field: str) -> tuple[str, ...]:
    if values is None:
        return ()
    if isinstance(values, str):
        values = [values]
    if not isinstance(values, (list, tuple)):
        raise ValueError(f'{field} 必须是字符串列表')
    cleaned = []
    for value in values:
        if not isinstance(value, str):
            raise ValueError(f'{field} 必须是字符串列表')
        text = value.strip()
        if len(text) > 200:
            raise ValueError(f'{field} 单项不能超过 200 个字符')
        if text:
            cleaned.append(text)
    if len(cleaned) > 200:
        raise ValueError(f'{field} 最多 200 项')
    return tuple(cleaned)


def parse_rules(payload: dict, base: Rules | None = None) -> Rules:
    """Validate a stored or submitted rule set; missing keys inherit."""
    if not isinstance(payload, dict):
        raise ValueError('合集规则格式无效')
    base = base or RULES
    threshold = payload.get('duration_threshold_minutes', base.duration_threshold_minutes)
    if isinstance(threshold, bool) or not isinstance(threshold, (int, float)):
        raise ValueError('合集时长阈值必须是整数分钟')
    if int(threshold) != threshold or not 1 <= int(threshold) <= 10080:
        raise ValueError('合集时长阈值必须在 1 到 10080 分钟之间')
    number_features = payload.get('number_features', base.number_features)
    suffix_features = payload.get('suffix_number_features', base.suffix_number_features)
    tag_names = payload.get('tag_names', base.tag_names)
    return Rules(
        duration_threshold_minutes=int(threshold),
        number_features=_clean_features(number_features, '番号前缀'),
        suffix_number_features=_clean_features(suffix_features, '番号后缀'),
        tag_names=_clean_features(tag_names, '标签'),
    )


def load_rules() -> Rules:
    """Read shared rules, cached by file identity; defaults when absent/broken."""
    global _RULES_CACHE
    path = storage.COLLECTION_RULES_FILE
    try:
        stat = path.stat()
    except OSError:
        return RULES
    key = (str(path), stat.st_mtime_ns, stat.st_size)
    with _RULES_LOCK:
        if _RULES_CACHE is not None and _RULES_CACHE[0] == key:
            return _RULES_CACHE[1]
    payload = storage._read_json(path, None)
    if payload is None:
        rules = RULES
    else:
        try:
            rules = parse_rules(payload, RULES)
        except ValueError:
            logging.warning('合集规则文件无效，使用上游默认值: %s', path)
            rules = RULES
    with _RULES_LOCK:
        _RULES_CACHE = (key, rules)
    return rules


def save_rules(payload: dict) -> Rules:
    global _RULES_CACHE
    rules = parse_rules(payload, load_rules())
    storage._write_json(storage.COLLECTION_RULES_FILE, rules.public())
    try:
        stat = storage.COLLECTION_RULES_FILE.stat()
        key = (str(storage.COLLECTION_RULES_FILE), stat.st_mtime_ns, stat.st_size)
    except OSError:
        key = None
    with _RULES_LOCK:
        _RULES_CACHE = (key, rules) if key else None
    return rules


def _rules(rules: Rules | None) -> Rules:
    return rules if rules is not None else load_rules()


def _now() -> str:
    return datetime.now(timezone.utc).isoformat(timespec='seconds')


def _text(value) -> str:
    return str(value or '').strip()


def _normalize(value) -> str:
    return _text(value).casefold()


def normalize_features(values) -> tuple[str, ...]:
    """Strip, casefold and drop empty entries; order and duplicates are kept."""
    if values is None:
        return ()
    if isinstance(values, str):
        values = [values]
    return tuple(_normalize(value) for value in values if _normalize(value))


def duration_minutes(value) -> float | None:
    """Read a JavSP duration as minutes.

    Crawlers store minutes as text ('118', '118分钟'); some use h:mm. Invalid
    values are unknown, never zero, so they cannot fake a non-collection.
    """
    if value is None or isinstance(value, bool):
        return None
    if isinstance(value, (int, float)):
        minutes = float(value)
        return minutes if minutes >= 0 else None
    text = _text(value)
    if not text:
        return None
    match = re.fullmatch(r'(\d{1,4})\s*[:：]\s*(\d{1,2})', text)
    if match:
        return int(match[1]) * 60 + int(match[2])
    match = re.search(r'\d+(?:\.\d+)?', text)
    if not match:
        return None
    minutes = float(match[0])
    return minutes if minutes >= 0 else None


def _tag_values(metadata: dict) -> list[str]:
    values = []
    for key in ('tags', 'genre'):
        raw = metadata.get(key)
        if isinstance(raw, (list, tuple, set)):
            values.extend(raw)
        elif raw:
            values.append(raw)
    return [value for value in (_text(item) for item in values) if value]


def _number(metadata: dict) -> str:
    return _text(metadata.get('dvdid') or metadata.get('number') or metadata.get('code'))


def evaluate(metadata: dict | None, rules: Rules | None = None) -> dict:
    """Return state, matched rule, human-readable reason and confidence."""
    rules = _rules(rules)
    metadata = metadata if isinstance(metadata, dict) else {}
    minutes = duration_minutes(metadata.get('duration'))
    number = _number(metadata)
    number_key = _normalize(number)
    tags = _tag_values(metadata)
    tag_keys = {_normalize(tag) for tag in tags}
    threshold = int(rules.duration_threshold_minutes)
    if minutes is not None and minutes >= threshold:
        return _result(COLLECTION, 'duration', f'时长 {minutes:g} 分钟 ≥ {threshold} 分钟', 0.95)
    if number_key:
        for feature in normalize_features(rules.number_features):
            if number_key.startswith(feature):
                return _result(COLLECTION, 'number_prefix', f'番号前缀命中 {feature}', 0.99)
        for feature in normalize_features(rules.suffix_number_features):
            if number_key.endswith(feature):
                return _result(COLLECTION, 'number_suffix', f'番号后缀命中 {feature}', 0.99)
    for feature in normalize_features(rules.tag_names):
        if feature in tag_keys:
            return _result(COLLECTION, 'tag', f'标签命中 {feature}', 0.99)
    if minutes is not None:
        return _result(NOT_COLLECTION, 'duration', f'时长 {minutes:g} 分钟 < {threshold} 分钟，番号与标签未命中', 0.8)
    if number:
        return _result(NOT_COLLECTION, 'number', '番号未命中合集规则', 0.7)
    if tags:
        return _result(NOT_COLLECTION, 'tag', '标签未命中合集规则', 0.7)
    return _result(UNJUDGED, '', '缺少时长、番号和标签，无法判定', 0.0)


def _result(state: str, rule: str, reason: str, confidence: float) -> dict:
    return {'state': state, 'rule': rule, 'reason': reason, 'confidence': confidence}


def film_key(item: dict) -> str:
    """Stable identity so a re-scrape or re-index keeps the manual decision."""
    progress = item.get('progress') if isinstance(item.get('progress'), dict) else {}
    output = progress.get('output') if isinstance(progress.get('output'), dict) else {}
    organizer = item.get('file_organizer') if isinstance(item.get('file_organizer'), dict) else {}
    paths = [output.get('save_dir')]
    paths.extend(organizer.get('organized_files') or [])
    paths.append(item.get('input_directory'))
    for value in paths:
        path = str(value or '').replace('\\', '/').strip().rstrip('/')
        if path:
            return 'path:' + path.casefold()
    metadata = progress.get('metadata') if isinstance(progress.get('metadata'), dict) else {}
    number = _normalize(_number(metadata))
    if number:
        return 'number:' + number
    return 'task:' + str(item.get('id') or '')


def _ensure_schema(db) -> None:
    # Also covers a connection opened before an upgrade added the table.
    db.execute(_SCHEMA)


def _row(db, key: str):
    return db.execute('SELECT * FROM film_collection WHERE film_key=?', (key,)).fetchone()


def _rows(db, keys: list[str]):
    found = {}
    for start in range(0, len(keys), 500):
        batch = keys[start:start + 500]
        for row in db.execute(
            'SELECT * FROM film_collection WHERE film_key IN (' + ','.join('?' for _ in batch) + ')', batch
        ):
            found[row['film_key']] = row
    return found


def _write_auto(db, key: str, result: dict, now: str) -> None:
    db.execute('''INSERT INTO film_collection(film_key,auto_state,auto_rule,auto_reason,auto_confidence,auto_at,updated_at)
        VALUES(?,?,?,?,?,?,?) ON CONFLICT(film_key) DO UPDATE SET
        auto_state=excluded.auto_state, auto_rule=excluded.auto_rule, auto_reason=excluded.auto_reason,
        auto_confidence=excluded.auto_confidence, auto_at=excluded.auto_at, updated_at=excluded.updated_at''',
        (key, result['state'], result['rule'], result['reason'], result['confidence'], now, now))


def _write_manual(db, key: str, state: str, now: str) -> None:
    db.execute('''INSERT INTO film_collection(film_key,manual_state,manual_at,updated_at) VALUES(?,?,?,?)
        ON CONFLICT(film_key) DO UPDATE SET manual_state=excluded.manual_state,
        manual_at=excluded.manual_at, updated_at=excluded.updated_at''',
        (key, state, now, now))


def _clear_manual(db, key: str, now: str) -> None:
    db.execute('UPDATE film_collection SET manual_state=\'\', manual_at=\'\', updated_at=? WHERE film_key=?', (now, key))


def _public(key: str, row=None, item: dict | None = None, rules: Rules | None = None) -> dict:
    if row is None:
        progress = (item or {}).get('progress')
        metadata = (progress.get('metadata') if isinstance(progress, dict) else None) or {}
        auto = evaluate(metadata, _rules(rules))
        manual = ''
        auto_at = ''
    else:
        auto = {
            'state': row['auto_state'] or UNJUDGED,
            'rule': row['auto_rule'] or '',
            'reason': row['auto_reason'] or '',
            'confidence': row['auto_confidence'] if row['auto_confidence'] is not None else 0.0,
        }
        manual = row['manual_state'] or ''
        auto_at = row['auto_at'] or ''
    if manual:
        state = manual
        source = 'manual'
        rule = 'manual'
        reason = '人工标记为合集' if manual == COLLECTION else '人工标记为非合集'
        confidence = None
    else:
        state = auto['state']
        source = 'auto' if state != UNJUDGED else 'unjudged'
        rule = auto['rule']
        reason = auto['reason']
        confidence = auto['confidence']
    return {
        'key': key,
        'state': state,
        'source': source,
        'manual': manual or None,
        'rule': rule,
        'reason': reason,
        'confidence': confidence,
        'auto': auto | {'updated_at': auto_at},
        'updated_at': (row['updated_at'] if row is not None else ''),
    }


def judge_item(item: dict, rules: Rules | None = None) -> dict:
    """Evaluate and persist the automatic result without touching manual state."""
    rules = _rules(rules)
    key = film_key(item)
    metadata = (item.get('progress') or {}).get('metadata') or {}
    result = evaluate(metadata, rules)
    with task_store.connection() as db:
        _ensure_schema(db)
        _write_auto(db, key, result, _now())
        row = _row(db, key)
        return _public(key, row, rules=rules)


def enrich_item(item: dict, rules: Rules | None = None) -> dict:
    if not isinstance(item, dict):
        return item
    return enrich_items([item], rules)[0]


def enrich_items(items: list[dict], rules: Rules | None = None) -> list[dict]:
    """Attach judgments to a page in one connection; missing rows are lazy."""
    if not items:
        return items
    rules = _rules(rules)
    keys = [film_key(item) for item in items]
    with task_store.connection() as db:
        _ensure_schema(db)
        found = _rows(db, list(dict.fromkeys(keys)))
        now = _now()
        for item, key in zip(items, keys):
            row = found.get(key)
            if row is None:
                result = evaluate((item.get('progress') or {}).get('metadata') or {}, rules)
                _write_auto(db, key, result, now)
                row = _row(db, key)
            item['collection'] = _public(key, row, rules=rules)
    return items


def set_manual(item: dict, state: str | None, rules: Rules | None = None) -> dict:
    """Manual decision wins; None clears it and restores the automatic result."""
    rules = _rules(rules)
    if state not in (None, COLLECTION, NOT_COLLECTION):
        raise ValueError('合集状态无效')
    key = film_key(item)
    now = _now()
    with task_store.connection() as db:
        _ensure_schema(db)
        if state is None:
            _clear_manual(db, key, now)
            result = evaluate((item.get('progress') or {}).get('metadata') or {}, rules)
            _write_auto(db, key, result, now)
        else:
            row = _row(db, key)
            if row is None or not row['auto_state']:
                result = evaluate((item.get('progress') or {}).get('metadata') or {}, rules)
                _write_auto(db, key, result, now)
            _write_manual(db, key, state, now)
        return _public(key, _row(db, key), rules=rules)


def recompute_items(items: list[dict], rules: Rules | None = None) -> int:
    """Refresh automatic results for existing films; manual decisions stay."""
    rules = _rules(rules)
    updated = 0
    now = _now()
    with task_store.connection() as db:
        _ensure_schema(db)
        for item in items:
            key = film_key(item)
            result = evaluate((item.get('progress') or {}).get('metadata') or {}, rules)
            _write_auto(db, key, result, now)
            updated += 1
    return updated


def recompute_all(rules: Rules | None = None) -> int:
    with task_store.connection() as db:
        _ensure_schema(db)
        rows = db.execute('SELECT summary,payload FROM library_films').fetchall()
    items = []
    for row in rows:
        item = json.loads(row['summary']) | json.loads(row['payload'])
        items.append(item)
    return recompute_items(items, rules)


def auto_judge_task(task: dict, rules: Rules | None = None) -> dict | None:
    """Called when a scrape finishes; failures must not affect the scrape."""
    if not isinstance(task, dict) or task.get('task_type') == 'scan':
        return None
    return judge_item(task, rules)


def rules_public() -> dict:
    return load_rules().public()
