"""Manual landscape fanart adjustment: rotate, crop and restore with a backup.

The wide fanart is a different artwork slot from the 2:3 poster.  A sidecar
marker protects it from later scrape/repair writes, and the editor can replace
it from the task's existing candidate URLs after a public-address check.
"""
from __future__ import annotations

import hashlib
import io
import json
import os
import re
import shutil
import sys
import tempfile
import threading
import uuid
from pathlib import Path
from urllib.parse import quote

import requests
from PIL import Image

from .storage import DATA_DIR, VENDOR_DIR

_vendor_path = str(VENDOR_DIR)
if _vendor_path not in sys.path:
    sys.path.insert(0, _vendor_path)
from javsp import fanart_select
from .timeutils import now_iso
from . import cover_edit

MANUAL_MARKER = '.javsp-manual-fanart.json'
BACKUP_STEM = 'fanart.original'
RATIOS = {1.5: (3, 2), 16 / 9: (16, 9)}
DEFAULT_RATIO = 1.5
MIN_RATIO, MAX_RATIO = 1.2, 2.2
MAX_CANDIDATE_BYTES = 16 * 1024 * 1024
MAX_CANDIDATES = 8

_lock = threading.RLock()


def marker_path(folder: Path) -> Path:
    return Path(folder) / MANUAL_MARKER


def manual_fanart_protected(folder: Path) -> bool:
    try:
        return marker_path(folder).is_file()
    except OSError:
        return False


def _read_marker(folder: Path) -> dict:
    try:
        value = json.loads(marker_path(folder).read_text(encoding='utf-8'))
    except (FileNotFoundError, OSError, UnicodeDecodeError, json.JSONDecodeError):
        return {}
    return value if isinstance(value, dict) else {}


def _write_marker(folder: Path, value: dict) -> None:
    folder = Path(folder)
    payload = (json.dumps(value, ensure_ascii=False, indent=2, sort_keys=True) + '\n').encode('utf-8')
    try:
        fd, temporary = tempfile.mkstemp(prefix='.javsp-manual-fanart-', dir=folder)
        try:
            with os.fdopen(fd, 'wb') as stream:
                stream.write(payload)
                stream.flush()
                os.fsync(stream.fileno())
            os.replace(temporary, marker_path(folder))
        finally:
            if os.path.exists(temporary):
                os.unlink(temporary)
    except OSError as exc:
        raise cover_edit.CoverEditError(f'人工横版主图标记写入失败：{exc}', 400) from exc


def _cache_folder(film_id: str) -> Path:
    key = hashlib.sha256(str(film_id).encode('utf-8')).hexdigest()[:32]
    folder = DATA_DIR / 'fanart-edit' / key
    try:
        folder.mkdir(parents=True, exist_ok=True)
    except OSError as exc:
        raise cover_edit.CoverEditError(f'无法创建横版主图编辑目录：{exc}', 400) from exc
    return folder


def _selected_image(film_id: str) -> Path:
    return _cache_folder(film_id) / 'selected.img'


def _selected_meta(film_id: str) -> dict:
    try:
        value = json.loads((_cache_folder(film_id) / 'selected.json').read_text(encoding='utf-8'))
    except (FileNotFoundError, OSError, UnicodeDecodeError, json.JSONDecodeError):
        return {}
    return value if isinstance(value, dict) else {}


def _clear_selected(film_id: str) -> None:
    folder = _cache_folder(film_id)
    for name in ('selected.img', 'selected.json'):
        try:
            (folder / name).unlink(missing_ok=True)
        except OSError:
            pass


def _candidate_path(film_id: str, token: str) -> Path:
    if not isinstance(token, str) or not re.fullmatch(r'[0-9a-f]{12}', token):
        raise cover_edit.CoverEditError('候选横版图编号无效', 400)
    return _cache_folder(film_id) / f'candidate-{token}.img'


def _output(task: dict) -> dict:
    value = task.get('image_output') if isinstance(task.get('image_output'), dict) else {}
    progress = task.get('progress') if isinstance(task.get('progress'), dict) else {}
    merged = dict(progress.get('output') or {})
    merged.update({key: item for key, item in value.items() if item})
    return merged


def _local_fanart(context: dict) -> Path | None:
    from . import tasks

    task = context.get('task') or {}
    output = _output(task)
    value = str(output.get('fanart_file') or '').strip()
    if value:
        return Path(value)
    return tasks.get_backdrop_path(context['film_id'])


def context_for(task_id: str, task: dict | None = None) -> dict:
    base = cover_edit.context_for(task_id, task)
    context = dict(base)
    if context['kind'] == 'local':
        context['fanart'] = _local_fanart(context)
    else:
        context['fanart'] = None
    return context


def _media_bytes(film_id: str) -> bytes:
    from .media import catalog_image

    try:
        response = catalog_image(film_id, 'fanart', 0)
    except Exception as exc:  # noqa: BLE001 - requests and media protocol errors share one UI path
        raise cover_edit.CoverEditError(
            '媒体库横版主图读取失败。请在媒体服务器中确认图片可读，或改用本地刮削记录调整。', 502) from exc
    content = getattr(response, 'content', b'')
    if not content:
        raise cover_edit.CoverEditError('媒体库未返回横版主图', 404)
    return content


def _media_write(film_id: str, content: bytes) -> None:
    from .media import catalog_image

    try:
        catalog_image(film_id, 'fanart', 0, content=content)
    except Exception as exc:  # noqa: BLE001
        raise cover_edit.CoverEditError(
            '媒体库横版主图写入失败，可能不允许上传图片。请在媒体服务器中允许背景图写入，'
            '或改用本地刮削记录调整。', 400) from exc


def _current_bytes(context: dict) -> bytes:
    selected = _selected_image(context['film_id'])
    if selected.is_file():
        return selected.read_bytes()
    if context['kind'] == 'media':
        return _media_bytes(context['film_id'])
    path = context.get('fanart')
    if not path or not Path(path).is_file():
        raise cover_edit.CoverEditError('当前没有可调整的横版主图，请先完成刮削或补图。', 404)
    return cover_edit._image_bytes(Path(path))


def _current_size(context: dict) -> tuple[int, int]:
    return cover_edit._open_image(_current_bytes(context)).size


def _folder(context: dict) -> Path:
    if context['kind'] == 'media':
        return _cache_folder(context['film_id'])
    path = context.get('fanart')
    if path:
        return Path(path).parent
    return cover_edit._media_folder(context['film_id'])


def _validate_ratio(value) -> float:
    try:
        ratio = float(value if value is not None else DEFAULT_RATIO)
    except (TypeError, ValueError) as exc:
        raise cover_edit.CoverEditError('横版比例参数无效', 400) from exc
    if ratio != ratio or not MIN_RATIO <= ratio <= MAX_RATIO:
        raise cover_edit.CoverEditError('横版比例需在 1.2 到 2.2 之间', 400)
    for known in RATIOS:
        if abs(ratio - known) < 0.02:
            return known
    raise cover_edit.CoverEditError('横版比例只支持 3:2 或 16:9', 400)


def _ratio_units(ratio: float) -> tuple[int, int]:
    return RATIOS[_validate_ratio(ratio)]


def default_crop(width: int, height: int, ratio: float) -> dict[str, float]:
    width, height = max(1, int(width)), max(1, int(height))
    ratio = _validate_ratio(ratio)
    target_width = min(width, height * ratio)
    target_height = target_width / ratio
    return {
        'x': (width - target_width) / 2 / width,
        'y': (height - target_height) / 2 / height,
        'width': target_width / width,
        'height': target_height / height,
    }


def _normalized_crop(crop: dict | None, width: int, height: int, ratio: float) -> dict[str, float]:
    if not isinstance(crop, dict):
        return default_crop(width, height, ratio)
    value = cover_edit._normalized_crop(crop, width, height)
    return value


def _crop(image: Image.Image, crop: dict | None, ratio: float) -> Image.Image:
    width, height = image.size
    value = _normalized_crop(crop, width, height, ratio)
    left = int(round(value['x'] * width))
    top = int(round(value['y'] * height))
    requested_width = max(1, int(round(value['width'] * width)))
    requested_height = max(1, int(round(value['height'] * height)))
    if left + requested_width > width:
        left = max(0, width - requested_width)
    if top + requested_height > height:
        top = max(0, height - requested_height)
    numerator, denominator = _ratio_units(ratio)
    unit = int(min(requested_width / numerator, requested_height / denominator))
    if unit < 1:
        raise cover_edit.CoverEditError('横版主图尺寸过小，无法按要求比例裁剪', 400)
    crop_width = min(unit * numerator, width)
    crop_height = min(unit * denominator, height)
    left = min(max(left, 0), width - crop_width)
    top = min(max(top, 0), height - crop_height)
    return image.crop((left, top, left + crop_width, top + crop_height))


def _transform(image: Image.Image, rotation: int, crop: dict | None, ratio: float) -> Image.Image:
    return _crop(cover_edit._rotate(image, rotation), crop, ratio)


def _warning(width: int, height: int, ratio: float) -> str:
    shape = fanart_select.geometry(width, height)
    problems = []
    if shape['insufficient']:
        problems.append(f'源图尺寸不足（{width}×{height}）')
    if shape['ratio'] <= 1:
        problems.append(f'比例 {ratio:.2f} 不是横版')
    if not problems:
        return ''
    return '；'.join(problems) + '；已保留实际尺寸与比例，不会放大、拉伸或静默裁剪。'


def _blocked(context: dict) -> str:
    task = context.get('task') or {}
    reason = cover_edit._blocked_reason(context)
    if reason:
        return reason
    if context['kind'] == 'local' and not context.get('fanart'):
        return '当前没有可调整的横版主图，请先完成刮削或补图。'
    return ''


def _ensure_editable(context: dict) -> None:
    blocked = _blocked(context)
    if blocked:
        raise cover_edit.CoverEditError(blocked, 400)
    folder = _folder(context)
    writable, reason = cover_edit._folder_writable(folder)
    if not writable:
        raise cover_edit.CoverEditError(reason, 403)


def _urls(context: dict, updated_at: str = '') -> dict[str, str]:
    encoded = quote(str(context['film_id']), safe='')
    version = quote(str(updated_at), safe='')
    suffix = f'?v={version}' if version else ''
    selected = _selected_meta(context['film_id'])
    token = str(selected.get('token') or '')
    base = f'/api/tasks/{encoded}/cover/edit/fanart'
    cover = f'{base}/selected?v={token}' if token else f'/api/tasks/{encoded}/backdrop{suffix}'
    return {
        'cover': cover,
        'thumbnail': (cover + ('&' if '?' in cover else '?') + 'width=480'),
        'original': f'{base}/original{suffix}',
    }


def _marker_public(marker: dict) -> dict:
    return {
        'enabled': True,
        'edited_at': str(marker.get('edited_at') or ''),
        'backup': str(marker.get('backup') or ''),
        'fanart': str(marker.get('fanart') or ''),
        'original_fanart': str(marker.get('original_fanart') or ''),
        'width': int(marker.get('width') or 0),
        'height': int(marker.get('height') or 0),
        'ratio': float(marker.get('ratio') or 0),
        'original_width': int(marker.get('original_width') or 0),
        'original_height': int(marker.get('original_height') or 0),
        'source': str(marker.get('source') or 'web'),
    }


def _backup_path(folder: Path, marker: dict) -> Path | None:
    name = str((marker or {}).get('backup') or '')
    if not name:
        return None
    try:
        path = cover_edit._safe_child(folder, name)
    except cover_edit.CoverEditError:
        return None
    return path if path.is_file() else None


def _selected_public(context: dict) -> dict | None:
    meta = _selected_meta(context['film_id'])
    if not meta or not _selected_image(context['film_id']).is_file():
        return None
    return {
        'url': str(meta.get('url') or ''),
        'token': str(meta.get('token') or ''),
        'width': int(meta.get('width') or 0),
        'height': int(meta.get('height') or 0),
        'ratio': round(float(meta.get('ratio') or 0), 4),
    }


def _info(context: dict, *, editable: bool | None = None, reason: str = '') -> dict:
    task = context.get('task') or {}
    folder = _folder(context)
    marker = _read_marker(folder)
    selected = _selected_public(context)
    try:
        content = _current_bytes(context)
        image = cover_edit._open_image(content)
        size = image.size
    except cover_edit.CoverEditError as exc:
        blocked = reason or str(exc) or _blocked(context)
        return {
            'editable': False, 'reason': blocked, 'film_id': context['film_id'],
            'source': context['kind'], 'source_label': '媒体服务器' if context['kind'] == 'media' else '本地文件',
            'manual': bool(marker), 'backup': bool(_backup_path(folder, marker)),
            'width': 0, 'height': 0, 'original_width': 0, 'original_height': 0,
            'ratio': 0, 'suggested_ratio': DEFAULT_RATIO, 'urls': _urls(context),
            'manual_fanart': _marker_public(marker) if marker else None, 'selected': selected,
            'path': str(context.get('fanart') or ''), 'warning': '',
        }
    width, height = size
    ratio = width / max(1, height)
    backup = _backup_path(folder, marker)
    original_size = size
    if backup:
        try:
            original_size = cover_edit._image_size(backup)
        except cover_edit.CoverEditError:
            pass
    blocked = reason or _blocked(context)
    if not blocked:
        writable, writable_reason = cover_edit._folder_writable(folder)
        if not writable:
            blocked = writable_reason
    updated_at = str(task.get('updated_at') or '')
    suggested = min(RATIOS, key=lambda value: abs(value - ratio)) if MIN_RATIO <= ratio <= MAX_RATIO else DEFAULT_RATIO
    result = {
        'editable': editable if editable is not None else not bool(blocked),
        'reason': blocked,
        'film_id': context['film_id'],
        'source': context['kind'],
        'source_label': '媒体服务器' if context['kind'] == 'media' else '本地文件',
        'manual': bool(marker),
        'backup': bool(backup),
        'width': width,
        'height': height,
        'ratio': round(ratio, 4),
        'suggested_ratio': suggested,
        'original_width': original_size[0],
        'original_height': original_size[1],
        'bytes': len(content),
        'urls': _urls(context, updated_at),
        'updated_at': updated_at,
        'warning': _warning(width, height, ratio),
        'nonstandard': fanart_select.geometry(width, height)['nonstandard'],
        'manual_fanart': _marker_public(marker) if marker else None,
        'selected': selected,
    }
    if context['kind'] == 'local' and context.get('fanart'):
        result['path'] = str(context['fanart'])
    return result


def info(context: dict) -> dict:
    return _info(context)


def preview(context: dict, rotation: int = 0, crop: dict | None = None, ratio: float = DEFAULT_RATIO) -> dict:
    _ensure_editable(context)
    ratio = _validate_ratio(ratio)
    image = cover_edit._open_image(_current_bytes(context))
    transformed = _transform(image, rotation, crop, ratio)
    result = cover_edit._preview(transformed)
    return result | {
        'rotation': int(rotation or 0) % 360,
        'crop': crop,
        'ratio': ratio,
        'warning': _warning(transformed.width, transformed.height, transformed.width / max(1, transformed.height)),
    }


def candidates(context: dict) -> dict:
    from . import tasks

    task = context.get('task') or {}
    sources = task.get('image_sources') if isinstance(task.get('image_sources'), dict) else {}
    progress = task.get('progress') if isinstance(task.get('progress'), dict) else {}
    if not sources and isinstance(progress.get('image_sources'), dict):
        sources = progress['image_sources']
    urls = []
    for value in [*(sources.get('cover_urls') or []), (sources.get('fanart_source') or {}).get('url')]:
        if isinstance(value, str) and value.startswith(('http://', 'https://')) and value not in urls:
            urls.append(value)
    proxies = tasks._task_proxy(task)
    items = []
    for url in urls[:MAX_CANDIDATES]:
        try:
            response = tasks._request_public_image(url, proxies)
            content = response.content
            if not content or len(content) > MAX_CANDIDATE_BYTES:
                continue
            with Image.open(io.BytesIO(content)) as source:
                source.verify()
            token = hashlib.sha256(url.encode('utf-8')).hexdigest()[:12]
            target = _candidate_path(context['film_id'], token)
            cover_edit._atomic_bytes(target, content)
            value = fanart_select.probe(url, target)
            value.pop('path', None)
            value['token'] = token
            items.append(value)
        except (OSError, ValueError, requests.RequestException, cover_edit.CoverEditError) as exc:
            items.append({'url': url, 'token': '', 'width': 0, 'height': 0, 'ratio': 0,
                          'kind': fanart_select.source_kind(url), 'standard': False,
                          'insufficient': True, 'reason': str(exc), 'score': -1000})
    items.sort(key=lambda item: item.get('score', 0), reverse=True)
    recommended = next((item['token'] for item in items if item.get('standard')), '')
    if not recommended and items:
        recommended = items[0].get('token', '')
    for item in items:
        item['recommended'] = bool(recommended and item.get('token') == recommended)
    return {'items': items, 'selected': _selected_public(context)}


def select(context: dict, token: str) -> dict:
    _ensure_editable(context)
    source = _candidate_path(context['film_id'], token)
    if not source.is_file():
        raise cover_edit.CoverEditError('候选横版图已失效，请重新获取候选源。', 404)
    with Image.open(source) as image:
        width, height = image.size
    folder = _cache_folder(context['film_id'])
    cover_edit._atomic_bytes(folder / 'selected.img', source.read_bytes())
    payload = json.dumps({
        'token': token, 'width': width, 'height': height, 'ratio': width / max(1, height),
        'url': _candidate_url(context, token),
    }, ensure_ascii=False).encode('utf-8')
    cover_edit._atomic_bytes(folder / 'selected.json', payload)
    return _info(context)


def _candidate_url(context: dict, token: str) -> str:
    sources = (context.get('task') or {}).get('image_sources')
    if not isinstance(sources, dict):
        sources = ((context.get('task') or {}).get('progress') or {}).get('image_sources') or {}
    for url in [*(sources.get('cover_urls') or []), (sources.get('fanart_source') or {}).get('url')]:
        if isinstance(url, str) and hashlib.sha256(url.encode('utf-8')).hexdigest()[:12] == token:
            return url
    return ''


def deselect(context: dict) -> dict:
    _clear_selected(context['film_id'])
    return _info(context)


def selected_bytes(context: dict) -> tuple[bytes, str]:
    path = _selected_image(context['film_id'])
    if not path.is_file():
        raise cover_edit.CoverEditError('没有选择候选横版图', 404)
    return path.read_bytes(), 'image/jpeg'


def _media_type(content: bytes) -> str:
    try:
        with Image.open(io.BytesIO(content)) as image:
            return {
                'JPEG': 'image/jpeg', 'PNG': 'image/png', 'WEBP': 'image/webp',
            }.get(str(image.format or '').upper(), 'application/octet-stream')
    except (OSError, ValueError, Image.DecompressionBombError) as exc:
        raise cover_edit.CoverEditError('横版主图不是可识别的图片。', 400) from exc


def original(context: dict) -> tuple[bytes, str]:
    folder = _folder(context)
    marker = _read_marker(folder)
    backup = _backup_path(folder, marker)
    if backup:
        content = cover_edit._image_bytes(backup)
    elif context['kind'] == 'media':
        content = _media_bytes(context['film_id'])
    else:
        path = context.get('fanart')
        if not path or not Path(path).is_file():
            raise cover_edit.CoverEditError('当前没有横版主图。', 404)
        content = cover_edit._image_bytes(Path(path))
    return content, _media_type(content)


def _local_outputs(marker: dict, fanart: Path) -> tuple[Path, str, bool]:
    if marker:
        output = cover_edit._safe_child(fanart.parent, str(marker.get('fanart') or fanart.name))
        original_name = str(marker.get('original_fanart') or output.name)
        return output, original_name, bool(marker.get('created_output'))
    if fanart.suffix.lower() in {'.jpg', '.jpeg'}:
        return fanart, fanart.name, False
    return fanart.with_suffix('.jpg'), fanart.name, True


def _backup_for_save(folder: Path, fanart: Path, marker: dict) -> tuple[Path, dict]:
    if marker:
        backup = _backup_path(folder, marker)
        if not backup:
            raise cover_edit.CoverEditError('原图备份丢失，无法继续编辑。请先恢复原图或重新刮削。', 409)
        return backup, marker
    suffix = fanart.suffix.lower() if fanart.suffix.lower() in cover_edit.IMAGE_SUFFIXES else '.jpg'
    backup = folder / (BACKUP_STEM + suffix)
    if backup.exists():
        backup = folder / (BACKUP_STEM + '-' + uuid.uuid4().hex[:8] + suffix)
    try:
        shutil.copy2(fanart, backup)
    except OSError as exc:
        raise cover_edit.CoverEditError(f'原图备份失败：{exc}。请检查媒体目录挂载读写权限。', 400) from exc
    return backup, {}


def _source_value(context: dict) -> dict:
    task = context.get('task') or {}
    sources = task.get('image_sources') if isinstance(task.get('image_sources'), dict) else {}
    value = sources.get('fanart_source') if isinstance(sources.get('fanart_source'), dict) else {}
    return dict(value)


def _manual_source(width: int, height: int) -> dict:
    shape = fanart_select.geometry(width, height)
    return {
        'url': '', 'width': width, 'height': height,
        'ratio': round(width / max(1, height), 4),
        'sha12': '', 'kind': 'manual', 'manual': True,
        'standard': True, 'accepted': True,
        'preferred': shape['preferred'],
        'insufficient': shape['insufficient'],
        'nonstandard': shape['nonstandard'],
        'reason': shape['reason'],
    }


def _marker_value(context: dict, *, backup: str, output: str, original: str, created: bool,
                  image: Image.Image, transformed: Image.Image, previous: dict) -> dict:
    return {
        'version': 1,
        'film_id': context['film_id'],
        'identity': cover_edit._identity(context.get('task') or {}),
        'backup': backup,
        'fanart': output,
        'original_fanart': original,
        'created_output': bool(created),
        'edited_at': now_iso(),
        'source': 'web',
        'width': transformed.width,
        'height': transformed.height,
        'ratio': round(transformed.width / max(1, transformed.height), 4),
        'original_width': image.width,
        'original_height': image.height,
        'previous_source': previous,
    }


def _apply_records(film_id: str, fanart: Path, marker: dict, source: dict) -> str:
    from . import tasks as tasks_module
    from .task_store import catalog_artwork_record, catalog_discovery

    timestamp = now_iso()
    manual = _marker_public(marker) if marker else None

    def mutate(item: dict) -> None:
        item['updated_at'] = timestamp
        output = item.get('image_output') if isinstance(item.get('image_output'), dict) else {}
        output = dict(output)
        output['fanart_file'] = str(fanart)
        output['save_dir'] = str(Path(fanart).parent)
        item['image_output'] = output
        sources = item.get('image_sources') if isinstance(item.get('image_sources'), dict) else {}
        sources = dict(sources)
        if source:
            sources['fanart_source'] = dict(source)
        else:
            sources.pop('fanart_source', None)
        item['image_sources'] = sources
        if source:
            item['fanart_source'] = dict(source)
        else:
            item.pop('fanart_source', None)
        if manual:
            item['manual_fanart'] = manual
        else:
            item.pop('manual_fanart', None)

    raw = tasks_module.get_task_record(film_id)
    if raw is not None:
        mutate(raw)
        tasks_module._persist(raw)
        return str(raw.get('updated_at') or timestamp)
    item = catalog_artwork_record(film_id)
    if not item:
        raise cover_edit.CoverEditError('影片记录不存在，无法保存横版主图。', 404)
    mutate(item)
    catalog_discovery(item)
    return str(item.get('updated_at') or timestamp)


def save(context: dict, rotation: int = 0, crop: dict | None = None, ratio: float = DEFAULT_RATIO) -> dict:
    _ensure_editable(context)
    ratio = _validate_ratio(ratio)
    image = cover_edit._open_image(_current_bytes(context))
    transformed = _transform(image, rotation, crop, ratio)
    output_bytes = cover_edit._jpeg(transformed, 92)
    previous = _source_value(context)
    source = _manual_source(transformed.width, transformed.height)
    if context['kind'] == 'media':
        folder = _folder(context)
        marker = _read_marker(folder)
        if marker:
            backup = _backup_path(folder, marker)
            if not backup:
                raise cover_edit.CoverEditError('原图备份丢失，无法继续编辑。请检查媒体库横版主图备份。', 409)
        else:
            backup = folder / (BACKUP_STEM + '.jpg')
            if backup.exists():
                backup = folder / (BACKUP_STEM + '-' + uuid.uuid4().hex[:8] + '.jpg')
            cover_edit._atomic_bytes(backup, _media_bytes(context['film_id']))
        _media_write(context['film_id'], output_bytes)
        value = _marker_value(context, backup=backup.name, output='media-fanart.jpg',
                              original='media-fanart.jpg', created=False, image=image,
                              transformed=transformed, previous=previous)
        with _lock:
            _write_marker(folder, value)
        current_task = context.get('task') or {}
        target = Path(_output(current_task).get('fanart_file') or folder / 'media-fanart.jpg')
        _apply_records(context['film_id'], target, value, source)
        _clear_selected(context['film_id'])
        return _info(context) | {'ok': True}

    fanart = context.get('fanart')
    if not fanart or not Path(fanart).is_file():
        raise cover_edit.CoverEditError('当前没有可调整的横版主图，请先完成刮削或补图。', 404)
    fanart = Path(fanart)
    folder = fanart.parent
    with _lock:
        marker = _read_marker(folder)
        output, original_name, created = _local_outputs(marker, fanart)
        previous_output = cover_edit._snapshot(output)
        created_backup = not marker
        backup, marker = _backup_for_save(folder, fanart, marker)
        cover_edit._atomic_bytes(output, output_bytes)
        value = _marker_value(context, backup=backup.name, output=output.name,
                              original=original_name, created=created, image=image,
                              transformed=transformed, previous=previous)
        try:
            _write_marker(folder, value)
        except cover_edit.CoverEditError:
            cover_edit._restore_output(output, previous_output)
            if created_backup:
                backup.unlink(missing_ok=True)
            raise
        updated_at = _apply_records(context['film_id'], output, value, source)
        context['fanart'] = output
        context['task'] = dict(context.get('task') or {}, updated_at=updated_at)
        cover_edit._invalidate(output)
        _clear_selected(context['film_id'])
        return _info(context) | {'ok': True}


def restore(context: dict) -> dict:
    _ensure_editable(context)
    folder = _folder(context)
    marker = _read_marker(folder)
    backup = _backup_path(folder, marker)
    if not marker or not backup:
        raise cover_edit.CoverEditError('没有找到原图备份，无法恢复横版主图。', 409)
    previous = marker.get('previous_source') if isinstance(marker.get('previous_source'), dict) else {}
    if context['kind'] == 'media':
        _media_write(context['film_id'], cover_edit._image_bytes(backup))
        with _lock:
            marker_path(folder).unlink(missing_ok=True)
            backup.unlink(missing_ok=True)
        target = str(_output(context.get('task') or {}).get('fanart_file') or '')
        if target:
            _apply_records(context['film_id'], Path(target), {}, previous)
        _clear_selected(context['film_id'])
        return _info(context) | {'ok': True, 'restored': True}

    fanart = context.get('fanart')
    if not fanart:
        raise cover_edit.CoverEditError('当前没有横版主图。', 404)
    fanart = Path(fanart)
    with _lock:
        original_name = str(marker.get('original_fanart') or marker.get('fanart') or fanart.name)
        original = cover_edit._safe_child(folder, original_name)
        output_name = str(marker.get('fanart') or fanart.name)
        output = cover_edit._safe_child(folder, output_name)
        if output != fanart:
            output = fanart
        cover_edit._atomic_bytes(original, cover_edit._image_bytes(backup))
        if bool(marker.get('created_output')) and output != original:
            try:
                output.unlink(missing_ok=True)
            except OSError:
                pass
        marker_path(folder).unlink(missing_ok=True)
        backup.unlink(missing_ok=True)
        updated_at = _apply_records(context['film_id'], original, {}, previous)
        context['fanart'] = original
        context['task'] = dict(context.get('task') or {}, updated_at=updated_at)
        cover_edit._invalidate(original)
        _clear_selected(context['film_id'])
        return _info(context) | {'ok': True, 'restored': True}


def _candidate(context: dict, token: str) -> tuple[bytes, str]:
    path = _candidate_path(context['film_id'], token)
    if not path.is_file():
        raise cover_edit.CoverEditError('候选横版图已失效。', 404)
    content = path.read_bytes()
    return content, _media_type(content)
