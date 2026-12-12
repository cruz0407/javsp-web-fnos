"""Manual poster adjustment: rotate, crop and restore with a per-film backup.

The editor is deliberately independent from the scrape pipeline.  A tiny
sidecar marker in the poster folder lets the bundled scraper keep a manually
adjusted poster while still refreshing metadata and stills.
"""
from __future__ import annotations

import base64
import hashlib
import io
import json
import os
import shutil
import sys
import tempfile
import threading
import uuid
from pathlib import Path
from typing import Any

from PIL import Image, ImageOps

from .storage import DATA_DIR, VENDOR_DIR
from .timeutils import now_iso

_vendor_path = str(VENDOR_DIR)
if _vendor_path not in sys.path:
    sys.path.insert(0, _vendor_path)
from javsp.poster_crop import poster_canvas_size, poster_policy, poster_size, prepare_poster

MANUAL_MARKER = '.javsp-manual-cover.json'
BACKUP_STEM = 'poster.original'
PREVIEW_MAX = (720, 1080)
MAX_SOURCE_PIXELS = 60_000_000
IMAGE_SUFFIXES = {'.jpg', '.jpeg', '.png', '.webp'}

_lock = threading.RLock()


class CoverEditError(ValueError):
    def __init__(self, message: str, status_code: int = 400):
        super().__init__(message)
        self.status_code = status_code


def marker_path(folder: Path) -> Path:
    return Path(folder) / MANUAL_MARKER


def manual_cover_protected(folder: Path) -> bool:
    """True when the scraper must preserve the poster in this folder."""
    try:
        return marker_path(folder).is_file()
    except OSError:
        return False


def _safe_child(folder: Path, name: str) -> Path:
    folder = Path(folder)
    candidate = (folder / Path(str(name)).name).resolve()
    try:
        if candidate.parent != folder.resolve():
            raise CoverEditError('封面备份路径无效', 400)
    except OSError as exc:
        raise CoverEditError(f'封面目录不可访问：{exc}', 400) from exc
    return candidate


def _read_marker(folder: Path) -> dict:
    path = marker_path(folder)
    try:
        value = json.loads(path.read_text(encoding='utf-8'))
    except FileNotFoundError:
        return {}
    except (OSError, UnicodeDecodeError, json.JSONDecodeError):
        return {}
    return value if isinstance(value, dict) else {}


def _write_marker(folder: Path, value: dict) -> None:
    """Atomically replace the sidecar marker; never leave a half-written JSON file."""
    folder = Path(folder)
    payload = (json.dumps(value, ensure_ascii=False, indent=2, sort_keys=True) + '\n').encode('utf-8')
    fd, temporary = tempfile.mkstemp(prefix='.javsp-manual-cover-', dir=folder)
    try:
        with os.fdopen(fd, 'wb') as stream:
            stream.write(payload)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, marker_path(folder))
    except OSError as exc:
        raise CoverEditError(f'人工调整标记写入失败：{exc}', 400) from exc
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


def _image_bytes(path: Path) -> bytes:
    try:
        if Path(path).stat().st_size > 64 * 1024 * 1024:
            raise CoverEditError('封面文件超过 64 MB，无法处理', 400)
        return Path(path).read_bytes()
    except OSError as exc:
        raise CoverEditError(f'封面文件读取失败：{exc}', 400) from exc


def _open_image(data: bytes) -> Image.Image:
    try:
        with Image.open(io.BytesIO(data)) as source:
            if source.width * source.height > MAX_SOURCE_PIXELS:
                raise CoverEditError('封面像素过大，无法安全处理', 400)
            image = ImageOps.exif_transpose(source)
            image.load()
            return image.convert('RGB')
    except CoverEditError:
        raise
    except (OSError, ValueError, Image.DecompressionBombError) as exc:
        raise CoverEditError('封面不是可识别的图片，请先重新下载或恢复原图', 400) from exc


def _open_path(path: Path) -> Image.Image:
    return _open_image(_image_bytes(path))


def _rotate(image: Image.Image, rotation: int) -> Image.Image:
    value = int(rotation or 0) % 360
    if value % 90:
        raise CoverEditError('旋转角度必须为 90° 的整数倍', 400)
    if value == 0:
        return image
    method = {
        90: Image.Transpose.ROTATE_270,   # clockwise
        180: Image.Transpose.ROTATE_180,
        270: Image.Transpose.ROTATE_90,   # counter-clockwise
    }[value]
    return image.transpose(method)


def default_crop(width: int, height: int) -> dict[str, float]:
    """Default poster crop on the prepared canvas, right-aligned."""
    width, height = max(1, int(width)), max(1, int(height))
    canvas_width, canvas_height = poster_canvas_size(width, height)
    target_width, target_height = poster_size(width, height)
    left = canvas_width - target_width
    top = (canvas_height - target_height) // 2
    return {
        'x': left / canvas_width,
        'y': top / canvas_height,
        'width': target_width / canvas_width,
        'height': target_height / canvas_height,
    }


def _normalized_crop(crop: dict | None, width: int, height: int) -> dict[str, float]:
    if not isinstance(crop, dict):
        return default_crop(width, height)
    try:
        x, y = float(crop.get('x', 0)), float(crop.get('y', 0))
        box_width, box_height = float(crop.get('width', 0)), float(crop.get('height', 0))
    except (TypeError, ValueError) as exc:
        raise CoverEditError('裁剪框参数无效', 400) from exc
    if not all(value == value for value in (x, y, box_width, box_height)):
        raise CoverEditError('裁剪框参数无效', 400)
    if box_width <= 0 or box_height <= 0:
        raise CoverEditError('裁剪框尺寸必须大于 0', 400)
    x = min(max(x, 0.0), 0.999)
    y = min(max(y, 0.0), 0.999)
    box_width = min(max(box_width, 0.001), 1.0 - x)
    box_height = min(max(box_height, 0.001), 1.0 - y)
    return {'x': x, 'y': y, 'width': box_width, 'height': box_height}


def _crop(image: Image.Image, crop: dict | None) -> Image.Image:
    width, height = image.size
    value = _normalized_crop(crop, width, height)
    left = int(round(value['x'] * width))
    top = int(round(value['y'] * height))
    requested_width = max(1, int(round(value['width'] * width)))
    requested_height = max(1, int(round(value['height'] * height)))
    if left + requested_width > width:
        left = max(0, width - requested_width)
    if top + requested_height > height:
        top = max(0, height - requested_height)
    crop_width = min(max(1, requested_width), width)
    crop_height = min(max(1, requested_height), height)
    left = min(max(left, 0), width - crop_width)
    top = min(max(top, 0), height - crop_height)
    return image.crop((left, top, left + crop_width, top + crop_height))


def _jpeg(image: Image.Image, quality: int = 92, max_size: tuple[int, int] | None = None) -> bytes:
    value = image
    if max_size:
        value = image.copy()
        value.thumbnail(max_size)
    buffer = io.BytesIO()
    value.convert('RGB').save(buffer, 'JPEG', quality=quality, optimize=True)
    return buffer.getvalue()


def _preview(image: Image.Image) -> dict[str, Any]:
    return {
        'preview': 'data:image/jpeg;base64,' + base64.b64encode(_jpeg(image, 85, PREVIEW_MAX)).decode('ascii'),
        'width': image.width,
        'height': image.height,
    }


def _transform(image: Image.Image, rotation: int, crop: dict | None) -> Image.Image:
    return _crop(_rotate(image, rotation), crop)


def _atomic_bytes(path: Path, content: bytes) -> None:
    path = Path(path)
    if path.is_symlink():
        raise CoverEditError('封面文件是符号链接，已拒绝写入。', 400)
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
    except OSError as exc:
        raise CoverEditError(f'封面目录不可写：{exc}', 400) from exc
    fd, temporary = tempfile.mkstemp(prefix='.javsp-cover-', suffix=path.suffix, dir=path.parent)
    try:
        with os.fdopen(fd, 'wb') as stream:
            stream.write(content)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
    except OSError as exc:
        raise CoverEditError(f'封面写入失败：{exc}。请检查媒体目录挂载读写权限。', 400) from exc
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


def _snapshot(path: Path) -> bytes | None:
    """Bytes of an output before a save, so a failed marker write can roll it back."""
    try:
        return Path(path).read_bytes() if Path(path).is_file() else None
    except OSError:
        return None


def _restore_output(path: Path, content: bytes | None) -> None:
    path = Path(path)
    try:
        if content is None:
            path.unlink(missing_ok=True)
        else:
            _atomic_bytes(path, content)
    except (OSError, CoverEditError):
        pass


def _folder_writable(folder: Path) -> tuple[bool, str]:
    folder = Path(folder)
    try:
        if not folder.is_dir():
            return False, f'封面目录不存在：{folder}'
        if not os.access(folder, os.W_OK):
            return False, '封面目录不可写。请检查媒体目录挂载权限，或改用有写权限的本地刮削记录。'
    except OSError as exc:
        return False, f'封面目录不可访问：{exc}'
    return True, ''


def _media_folder(film_id: str) -> Path:
    key = hashlib.sha256(str(film_id).encode('utf-8')).hexdigest()[:32]
    folder = DATA_DIR / 'cover-backups' / key
    try:
        folder.mkdir(parents=True, exist_ok=True)
    except OSError as exc:
        raise CoverEditError(f'无法创建媒体库封面备份目录：{exc}', 400) from exc
    return folder


def _media_bytes(film_id: str) -> bytes:
    from .media import catalog_image

    try:
        response = catalog_image(film_id, 'cover', 0)
    except Exception as exc:  # noqa: BLE001 - requests and media protocol errors share one UI path
        raise CoverEditError('媒体库封面读取失败。请在媒体服务器中确认图片可读，或改用本地刮削记录调整封面。',
                             502) from exc
    content = getattr(response, 'content', b'')
    if not content:
        raise CoverEditError('媒体库未返回封面图片', 404)
    return content


def _media_write(film_id: str, content: bytes) -> None:
    from .media import catalog_image

    try:
        catalog_image(film_id, 'cover', 0, content=content)
    except Exception as exc:  # noqa: BLE001
        raise CoverEditError('媒体库封面写入失败，可能不允许上传图片。请在媒体服务器中允许封面写入，'
                             '或改用本地刮削记录调整封面。', 400) from exc


def _image_size(path: Path) -> tuple[int, int]:
    image = _open_path(path)
    return image.size


def _backup_path(folder: Path, marker: dict) -> Path | None:
    name = str((marker or {}).get('backup') or '')
    if not name:
        return None
    path = _safe_child(folder, name)
    return path if path.is_file() else None


def _marker_public(marker: dict) -> dict:
    return {
        'enabled': True,
        'edited_at': str(marker.get('edited_at') or ''),
        'backup': str(marker.get('backup') or ''),
        'poster': str(marker.get('poster') or ''),
        'original_poster': str(marker.get('original_poster') or ''),
        'width': int(marker.get('width') or 0),
        'height': int(marker.get('height') or 0),
        'original_width': int(marker.get('original_width') or 0),
        'original_height': int(marker.get('original_height') or 0),
        'source_width': int(marker.get('source_width') or 0),
        'source_height': int(marker.get('source_height') or 0),
        'source': str(marker.get('source') or 'web'),
    }


def context_for(task_id: str, task: dict | None = None) -> dict:
    from . import tasks as tasks_module

    item = task if isinstance(task, dict) else tasks_module.get_task(task_id)
    if not item:
        raise CoverEditError('影片不存在', 404)
    target_id = str(item.get('id') or task_id)
    if item.get('task_type') == 'copy' and item.get('linked_film_id'):
        if item.get('linked_film_status') == 'missing':
            raise CoverEditError('关联影片记录不存在，无法调整封面。请先恢复影片记录。', 400)
        target_id = str(item['linked_film_id'])
        linked = tasks_module.get_task(target_id)
        if not linked:
            raise CoverEditError('关联影片记录不存在，无法调整封面。请先恢复影片记录。', 400)
        item = linked
    kind = 'media' if target_id.startswith('media-') or item.get('task_type') == 'media' else 'local'
    poster = tasks_module.get_cover_path(target_id, 0, include_existing=True) if kind == 'local' else None
    return {'task_id': task_id, 'film_id': target_id, 'task': item, 'kind': kind, 'poster': poster}


def _blocked_reason(context: dict) -> str:
    task = context.get('task') or {}
    status = str(task.get('status') or '')
    if status in {'queued', 'running'}:
        return '任务仍在处理中，完成后再调整封面。'
    if task.get('image_retry_running'):
        return '图片正在重试，完成后可调整封面。'
    if task.get('google_cover_search_running'):
        return '封面搜索正在进行，完成后可调整封面。'
    if task.get('task_type') == 'scan':
        return '后台扫描任务没有自己的封面。请打开扫描结果中的影片任务。'
    return ''


def _current_image(context: dict) -> Image.Image:
    if context['kind'] == 'local':
        poster = context.get('poster')
        if not poster or not Path(poster).is_file():
            raise CoverEditError('当前没有可调整的封面，请先完成刮削或补图。', 404)
        return _open_path(Path(poster))
    return _open_image(_media_bytes(context['film_id']))


def _fanart_path(context: dict) -> Path | None:
    if context['kind'] != 'local':
        return None
    task = context.get('task') or {}
    output = task.get('image_output') if isinstance(task.get('image_output'), dict) else {}
    progress = task.get('progress') if isinstance(task.get('progress'), dict) else {}
    merged = dict(progress.get('output') or {})
    merged.update({key: value for key, value in output.items() if value})
    value = str(merged.get('fanart_file') or '').strip()
    if value and Path(value).is_file():
        return Path(value)
    from . import tasks as tasks_module

    return tasks_module.get_backdrop_path(context['film_id'])


def _fanart_bytes(context: dict) -> bytes:
    if context['kind'] == 'media':
        from .media import catalog_image

        try:
            response = catalog_image(context['film_id'], 'fanart', 0)
        except Exception as exc:  # noqa: BLE001
            raise CoverEditError('媒体库横版主图读取失败。', 502) from exc
        content = getattr(response, 'content', b'')
        if not content:
            raise CoverEditError('媒体库没有可用的横版主图。', 404)
        return content
    path = _fanart_path(context)
    if not path or not path.is_file():
        raise CoverEditError('当前没有可用的横版主图，请先完成刮削或补图。', 404)
    return _image_bytes(path)


def _editing_image(context: dict, source: str = 'poster') -> Image.Image:
    if source == 'fanart':
        return prepare_poster(_open_image(_fanart_bytes(context)))
    return prepare_poster(_current_image(context))


def prepared(context: dict, source: str = 'poster') -> tuple[bytes, str]:
    """Editing canvas: short landscapes get the black 800×538 pad once."""
    return _jpeg(_editing_image(context, source), 92), 'image/jpeg'


def _fanart_available(context: dict) -> bool:
    if context['kind'] == 'local':
        path = _fanart_path(context)
        return bool(path and path.is_file())
    try:
        _fanart_bytes(context)
    except CoverEditError:
        return False
    return True


def _prepared_url(film_id: str, updated_at: str = '', source: str = 'poster') -> str:
    from urllib.parse import quote

    encoded = quote(str(film_id), safe='')
    version = quote(str(updated_at), safe='')
    return (f'/api/tasks/{encoded}/cover/edit/prepared?source={source}'
            + (f'&v={version}' if version else ''))


def _urls(film_id: str, updated_at: str = '', source: str = 'poster') -> dict[str, str]:
    from urllib.parse import quote

    encoded = quote(str(film_id), safe='')
    version = quote(str(updated_at), safe='')
    suffix = f'?v={version}' if version else ''
    if source == 'fanart':
        cover = f'/api/tasks/{encoded}/backdrop'
        original = f'/api/tasks/{encoded}/cover/edit/original?source=fanart'
    else:
        cover = f'/api/tasks/{encoded}/cover/0'
        original = f'/api/tasks/{encoded}/cover/edit/original'
    return {
        'cover': cover + suffix,
        'thumbnail': cover + ('&' if '?' in cover else '?') + 'thumbnail=true' + ('&v=' + version if version else ''),
        'original': original + (('&' if '?' in original else '?') + 'v=' + version if version else ''),
    }


def _info(context: dict, *, editable: bool | None = None, reason: str = '') -> dict:
    task = context.get('task') or {}
    folder: Path
    marker: dict
    current_size: tuple[int, int] | None = None
    current_bytes = 0
    source_label = '本地文件'
    if context['kind'] == 'local':
        poster = context.get('poster')
        if not poster:
            return {
                'editable': False, 'reason': '当前没有可调整的封面，请先完成刮削或补图。',
                'film_id': context['film_id'], 'source': 'local', 'manual': False, 'backup': False,
                'urls': _urls(context['film_id']), 'edit_source': 'poster',
                'fanart_available': _fanart_available(context),
            }
        poster = Path(poster)
        folder = poster.parent
        try:
            if poster.is_symlink():
                raise CoverEditError('封面文件是符号链接，已拒绝访问。', 400)
            source_size = _image_size(poster)
            current_size = poster_canvas_size(*source_size)
            current_bytes = poster.stat().st_size
        except CoverEditError as exc:
            return {
                'editable': False, 'reason': str(exc), 'film_id': context['film_id'],
                'source': 'local', 'manual': manual_cover_protected(folder), 'backup': False,
                'urls': _urls(context['film_id']), 'path': str(poster),
            }
        marker = _read_marker(folder)
    else:
        folder = _media_folder(context['film_id'])
        marker = _read_marker(folder)
        source_label = '媒体服务器'
        try:
            data = _media_bytes(context['film_id'])
            source_size = _open_image(data).size
            current_size = poster_canvas_size(*source_size)
            current_bytes = len(data)
        except CoverEditError as exc:
            return {
                'editable': False, 'reason': str(exc), 'film_id': context['film_id'],
                'source': 'media', 'manual': bool(marker), 'backup': bool(_backup_path(folder, marker)),
                'urls': _urls(context['film_id']),
            }
    backup = _backup_path(folder, marker)
    original_size = source_size
    if backup:
        try:
            original_size = _image_size(backup)
        except CoverEditError:
            pass
    if reason:
        blocked = reason
    else:
        blocked = _blocked_reason(context)
    writable, writable_reason = _folder_writable(folder)
    if not blocked and not writable:
        blocked = writable_reason
    updated_at = str(task.get('updated_at') or '')
    urls = _urls(context['film_id'], updated_at)
    if current_size and source_size != current_size:
        urls['edit'] = _prepared_url(context['film_id'], updated_at)
    result = {
        'editable': editable if editable is not None else not bool(blocked),
        'reason': blocked,
        'film_id': context['film_id'],
        'source': context['kind'],
        'source_label': source_label,
        'manual': bool(marker),
        'backup': bool(backup),
        'backup_missing': bool(marker and not backup),
        'width': current_size[0] if current_size else 0,
        'height': current_size[1] if current_size else 0,
        'original_width': original_size[0] if original_size else 0,
        'original_height': original_size[1] if original_size else 0,
        'bytes': current_bytes,
        'urls': urls,
        'updated_at': updated_at,
        'edit_source': 'poster',
        'fanart_available': _fanart_available(context),
        'target_mode': poster_policy()['kind'],
        'target_value': poster_policy()['value'],
        'manual_cover': _marker_public(marker) if marker else None,
    }
    if context['kind'] == 'local' and context.get('poster'):
        result['path'] = str(context['poster'])
    return result


def _fanart_info(context: dict, *, editable: bool | None = None, reason: str = '') -> dict:
    task = context.get('task') or {}
    if context['kind'] == 'local':
        poster = context.get('poster')
        folder = Path(poster).parent if poster else _media_folder(context['film_id'])
    else:
        folder = _media_folder(context['film_id'])
    marker = _read_marker(folder)
    try:
        content = _fanart_bytes(context)
        source_width, source_height = _open_image(content).size
        width, height = poster_canvas_size(source_width, source_height)
    except CoverEditError as exc:
        return {
            'editable': False, 'reason': reason or str(exc), 'film_id': context['film_id'],
            'source': context['kind'], 'source_label': '媒体服务器' if context['kind'] == 'media' else '本地文件',
            'manual': bool(marker), 'backup': bool(_backup_path(folder, marker)),
            'width': 0, 'height': 0, 'original_width': 0, 'original_height': 0,
            'urls': _urls(context['film_id'], '', 'fanart'), 'edit_source': 'fanart',
            'fanart_available': False, 'manual_cover': _marker_public(marker) if marker else None,
        }
    blocked = reason or _blocked_reason(context)
    writable, writable_reason = _folder_writable(folder)
    if not blocked and not writable:
        blocked = writable_reason
    updated_at = str(task.get('updated_at') or '')
    backup = _backup_path(folder, marker)
    urls = _urls(context['film_id'], updated_at, 'fanart')
    if (source_width, source_height) != (width, height):
        urls['edit'] = _prepared_url(context['film_id'], updated_at, 'fanart')
    ratio = source_width / max(1, source_height)
    if source_width <= source_height:
        warning = f'源图比例 {ratio:.2f} 不是横版；仍可自由裁剪，保存实际裁剪尺寸。'
    elif source_width < 640 or source_height < 360:
        warning = f'源图尺寸不足（{source_width}×{source_height}）；保存实际裁剪尺寸，不放大、不拉伸。'
    else:
        warning = ''
    return {
        'editable': editable if editable is not None else not bool(blocked),
        'reason': blocked,
        'film_id': context['film_id'],
        'source': context['kind'],
        'source_label': '媒体服务器' if context['kind'] == 'media' else '本地文件',
        'edit_source': 'fanart',
        'fanart_available': True,
        'manual': bool(marker),
        'backup': bool(backup),
        'backup_missing': bool(marker and not backup),
        'width': width,
        'height': height,
        'original_width': source_width,
        'original_height': source_height,
        'bytes': len(content),
        'urls': urls,
        'updated_at': updated_at,
        'manual_cover': _marker_public(marker) if marker else None,
        'target_mode': poster_policy()['kind'],
        'target_value': poster_policy()['value'],
        'ratio': round(ratio, 4), 'nonstandard': bool(warning),
        'warning': warning,
    }


def info(context: dict, source: str = 'poster') -> dict:
    if source == 'fanart':
        return _fanart_info(context)
    return _info(context)


def _ensure_editable(context: dict, source: str = 'poster') -> None:
    blocked = _blocked_reason(context)
    if blocked:
        raise CoverEditError(blocked, 400)
    if context['kind'] == 'local':
        poster = context.get('poster')
        if not poster:
            raise CoverEditError('当前没有可调整的封面，请先完成刮削或补图。', 404)
        folder = Path(poster).parent
        if source == 'fanart' and not Path(poster).is_file():
            path = _fanart_path(context)
            if not path:
                raise CoverEditError('当前没有可用的横版主图，请先完成刮削或补图。', 404)
            folder = path.parent
        if Path(poster).exists() and Path(poster).is_symlink():
            raise CoverEditError('封面文件是符号链接，已拒绝写入。', 403)
        writable, reason = _folder_writable(folder)
        if not writable:
            raise CoverEditError(reason, 403)
    else:
        writable, reason = _folder_writable(_media_folder(context['film_id']))
        if not writable:
            raise CoverEditError(reason, 403)


def preview(context: dict, rotation: int = 0, crop: dict | None = None, source: str = 'poster') -> dict:
    _ensure_editable(context, source)
    image = _editing_image(context, source)
    transformed = _transform(image, rotation, crop)
    return _preview(transformed) | {'rotation': int(rotation or 0) % 360, 'crop': crop,
                                    'source': 'fanart' if source == 'fanart' else 'poster'}


def _local_outputs(marker: dict, poster: Path) -> tuple[Path, str, bool]:
    """Return (poster_to_write, original_name, created_output)."""
    folder = poster.parent
    if marker:
        output = _safe_child(folder, str(marker.get('poster') or poster.name))
        original_name = str(marker.get('original_poster') or output.name)
        return output, original_name, bool(marker.get('created_output'))
    if poster.suffix.lower() in {'.jpg', '.jpeg'}:
        return poster, poster.name, False
    return poster.with_suffix('.jpg'), poster.name, True


def _backup_for_save(folder: Path, poster: Path, marker: dict) -> tuple[Path, dict]:
    if marker:
        backup = _safe_child(folder, str(marker.get('backup') or ''))
        if backup.is_file():
            return backup, marker
        if not poster.is_file():
            raise CoverEditError('原图备份和当前海报都不可用，无法编辑。请先重新刮削封面。', 409)
        # A previous repair/cleanup may have replaced the poster and lost the
        # sidecar backup.  Do not lock the editor forever: rebuild the backup
        # from the current poster so rotation/crop can be saved again.
        suffix = poster.suffix.lower() if poster.suffix.lower() in IMAGE_SUFFIXES else '.jpg'
        backup = folder / (BACKUP_STEM + suffix)
        if backup.exists():
            backup = folder / (BACKUP_STEM + '-' + uuid.uuid4().hex[:8] + suffix)
        try:
            shutil.copy2(poster, backup)
        except OSError as exc:
            raise CoverEditError(f'原图备份重建失败：{exc}。请检查媒体目录挂载读写权限。', 400) from exc
        marker = dict(marker)
        marker['backup'] = backup.name
        marker['backup_rebuilt'] = True
        return backup, marker
    suffix = poster.suffix.lower() if poster.suffix.lower() in IMAGE_SUFFIXES else '.jpg'
    backup = folder / (BACKUP_STEM + suffix)
    if backup.exists():
        backup = folder / (BACKUP_STEM + '-' + uuid.uuid4().hex[:8] + suffix)
    try:
        shutil.copy2(poster, backup)
    except OSError as exc:
        raise CoverEditError(f'原图备份失败：{exc}。请检查媒体目录挂载读写权限。', 400) from exc
    return backup, {}


def save(context: dict, rotation: int = 0, crop: dict | None = None, source: str = 'poster') -> dict:
    _ensure_editable(context, source)
    image = _editing_image(context, source)
    transformed = _transform(image, rotation, crop)
    output_bytes = _jpeg(transformed, 92)
    if context['kind'] == 'media':
        folder = _media_folder(context['film_id'])
        marker = _read_marker(folder)
        if marker:
            backup = _backup_path(folder, marker)
            if not backup:
                raise CoverEditError('原图备份丢失，无法继续编辑。请先检查媒体库封面备份目录。', 409)
        else:
            suffix = '.jpg'
            backup = folder / (BACKUP_STEM + suffix)
            if backup.exists():
                backup = folder / (BACKUP_STEM + '-' + uuid.uuid4().hex[:8] + suffix)
            _atomic_bytes(backup, _media_bytes(context['film_id']))
        _media_write(context['film_id'], output_bytes)
        value = {
            'version': 1, 'film_id': context['film_id'], 'identity': _identity(context['task']),
            'backup': backup.name, 'poster': 'media-cover.jpg', 'original_poster': 'media-cover.jpg',
            'created_output': False, 'edited_at': now_iso(),
            'source': 'fanart' if source == 'fanart' else 'web',
            'source_width': image.width, 'source_height': image.height,
            'width': transformed.width, 'height': transformed.height,
            'original_width': image.width, 'original_height': image.height,
        }
        with _lock:
            _write_marker(folder, value)
        return _info(context) | {'ok': True, 'source': source}

    poster = Path(context['poster'])
    folder = poster.parent
    with _lock:
        marker = _read_marker(folder)
        had_marker = bool(marker)
        output, original_name, created = _local_outputs(marker, poster)
        previous_output = _snapshot(output)
        missing_poster = not poster.is_file()
        if missing_poster and not marker:
            backup, marker = None, {}
        else:
            backup, marker = _backup_for_save(folder, poster, marker)
        created_backup = bool(backup) and (not had_marker or bool(marker.get('backup_rebuilt')))
        # Write the image before the marker: a crash leaves the old poster and a
        # harmless backup, never a marker that hides a broken file.
        _atomic_bytes(output, output_bytes)
        value = {
            'version': 1, 'film_id': context['film_id'], 'identity': _identity(context['task']),
            'backup': backup.name if backup else '', 'poster': output.name,
            'original_poster': original_name,
            'created_output': bool(created or missing_poster), 'edited_at': now_iso(),
            'source': 'fanart' if source == 'fanart' else 'web',
            'source_width': image.width, 'source_height': image.height,
            'width': transformed.width, 'height': transformed.height,
            'original_width': image.width, 'original_height': image.height,
        }
        try:
            _write_marker(folder, value)
        except CoverEditError:
            # A reported save failure must leave the folder as it was.
            _restore_output(output, previous_output)
            if created_backup:
                backup.unlink(missing_ok=True)
            raise
        # The output path is authoritative even when it replaced a PNG name;
        # records must point at the JPEG before the next cover request.
        updated_at = _apply_records(context['film_id'], output, value)
        context['poster'] = output
        context['task'] = dict(context.get('task') or {}, updated_at=updated_at)
        _invalidate(output)
        return _info(context) | {'ok': True, 'source': source}


def restore(context: dict) -> dict:
    _ensure_editable(context)
    if context['kind'] == 'media':
        folder = _media_folder(context['film_id'])
        marker = _read_marker(folder)
        backup = _backup_path(folder, marker)
        if not marker or not backup:
            raise CoverEditError('没有找到原图备份，无法恢复原图。', 409)
        content = _image_bytes(backup)
        _media_write(context['film_id'], content)
        with _lock:
            marker_path(folder).unlink(missing_ok=True)
            backup.unlink(missing_ok=True)
        return _info(context) | {'ok': True, 'restored': True}

    poster = Path(context['poster'])
    folder = poster.parent
    with _lock:
        marker = _read_marker(folder)
        backup = _backup_path(folder, marker)
        if not marker or not backup:
            raise CoverEditError('没有找到原图备份，无法恢复原图。可重新刮削生成默认封面。', 409)
        original_name = str(marker.get('original_poster') or marker.get('poster') or poster.name)
        original = _safe_child(folder, original_name)
        output_name = str(marker.get('poster') or poster.name)
        output = _safe_child(folder, output_name)
        if output != poster:
            # Records may have been repaired outside the editor.
            output = poster
        _atomic_bytes(original, _image_bytes(backup))
        if bool(marker.get('created_output')) and output != original:
            try:
                output.unlink(missing_ok=True)
            except OSError:
                pass
        marker_path(folder).unlink(missing_ok=True)
        backup.unlink(missing_ok=True)
        updated_at = _apply_records(context['film_id'], original, {})
        context['poster'] = original
        context['task'] = dict(context.get('task') or {}, updated_at=updated_at)
        _invalidate(original)
        return _info(context) | {'ok': True, 'restored': True}


def original(context: dict, source: str = 'poster') -> tuple[bytes, str]:
    """Return the best available original bytes without ever following a client path."""
    if source == 'fanart':
        content = _fanart_bytes(context)
        with Image.open(io.BytesIO(content)) as image:
            media_type = {
                'JPEG': 'image/jpeg', 'PNG': 'image/png', 'WEBP': 'image/webp',
            }.get(str(image.format or '').upper(), 'application/octet-stream')
        return content, media_type
    if context['kind'] == 'media':
        folder = _media_folder(context['film_id'])
        marker = _read_marker(folder)
        backup = _backup_path(folder, marker)
        content = _image_bytes(backup) if backup else _media_bytes(context['film_id'])
    else:
        poster = context.get('poster')
        if not poster:
            raise CoverEditError('当前没有封面。', 404)
        folder = Path(poster).parent
        marker = _read_marker(folder)
        backup = _backup_path(folder, marker)
        if backup:
            content = _image_bytes(backup)
        elif marker:
            raise CoverEditError('原图备份丢失，无法读取原图。', 409)
        else:
            content = _image_bytes(Path(poster))
    try:
        with Image.open(io.BytesIO(content)) as image:
            media_type = {
                'JPEG': 'image/jpeg', 'PNG': 'image/png', 'WEBP': 'image/webp',
            }.get(str(image.format or '').upper(), 'application/octet-stream')
    except (OSError, ValueError, Image.DecompressionBombError) as exc:
        raise CoverEditError('原图不是可识别的图片。', 400) from exc
    return content, media_type


def _identity(task: dict) -> str:
    metadata = ((task or {}).get('progress') or {}).get('metadata') or {}
    return str(metadata.get('dvdid') or metadata.get('cid') or '').strip()


def _apply_records(film_id: str, poster: Path, marker: dict) -> str:
    from . import tasks as tasks_module
    from .task_store import catalog_artwork_record, catalog_discovery

    timestamp = now_iso()
    manual = _marker_public(marker) if marker else None

    def mutate(item: dict) -> None:
        item['cover_count'] = 1
        item['updated_at'] = timestamp
        output = item.get('image_output') if isinstance(item.get('image_output'), dict) else {}
        output = dict(output)
        output['poster_file'] = str(poster)
        output['save_dir'] = str(Path(poster).parent)
        item['image_output'] = output
        override = item.get('artwork_override') if isinstance(item.get('artwork_override'), dict) else {}
        override = dict(override)
        override['cover'] = [str(poster)]
        item['artwork_override'] = override
        if manual:
            item['manual_cover'] = manual
        else:
            item.pop('manual_cover', None)

    raw = tasks_module.get_task_record(film_id)
    if raw is not None:
        mutate(raw)
        tasks_module._persist(raw)
        return str(raw.get('updated_at') or timestamp)
    item = catalog_artwork_record(film_id)
    if not item:
        raise CoverEditError('影片记录不存在，无法保存封面。', 404)
    mutate(item)
    catalog_discovery(item)
    return str(item.get('updated_at') or timestamp)


def _invalidate(poster: Path) -> None:
    try:
        from .artwork import invalidate_derivatives

        invalidate_derivatives(poster)
    except Exception:  # noqa: BLE001 - cache cleanup must not fail a saved poster
        pass
