"""Opt-in SakuraMedia plugins. Packages and plugin settings are administrator managed."""
from contextlib import contextmanager
import json
import logging
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
from tempfile import TemporaryDirectory, TemporaryFile
from threading import BoundedSemaphore
import time
from urllib.parse import urlsplit

from PIL import Image
from pydantic import ValidationError

from .sakura_contracts import HOST_API_VERSION, KEY_PATTERN, Manifest, PluginMovieMetadata

logger = logging.getLogger(__name__)
_ID = re.compile(KEY_PATTERN)
_LIMIT = 1024 * 1024
_IMAGE_LIMIT = 20 * _LIMIT
_IMAGE_SUFFIX = {'JPEG': '.jpg', 'PNG': '.png', 'WEBP': '.webp'}
_SLOTS = BoundedSemaphore(4)
_ERRORS = {
    'api_version': 'Host API 版本不匹配（需要 18）',
    'python_version': '插件与当前 Python 版本不兼容',
    'manifest_invalid': '插件 manifest 或安装目录无效',
    'settings_invalid': '插件配置无效',
    'registration_invalid': '插件 register 返回的声明无效',
    'dependency_missing': '插件依赖缺失、ABI 不兼容或无法导入',
    'dependency_unsupported': '此版本暂不支持带 URL 或 extras 的依赖声明',
    'unsupported': '能力不受 JavSP 支持或未启用',
    'invalid_period': '插件不支持请求的榜单周期',
    'isolation_unavailable': '插件隔离不可用（需要 Linux Landlock ABI 3 和 libseccomp）',
    'permission_denied': '插件访问被操作系统拒绝（请检查隔离权限及网络配置）',
    'empty': '插件未返回结果',
    'timeout': '插件调用超时',
    'memory_limit': '插件超过内存上限',
    'output_limit': '插件超过输出上限',
    'plugin_error': '插件执行异常',
    'invalid_result': '插件返回无效结果或番号不一致',
    'invalid_artwork': '插件交付的图片路径、类型或尺寸无效',
    'pagination_limit': '演员作品分页超限或出现重复游标',
    'io_error': '插件宿主无法读写运行目录或启动解释器',
}


class PluginError(ValueError):
    def __init__(self, code, plugin_id=None):
        self.code = code if isinstance(code, str) and code in _ERRORS else 'plugin_error'
        super().__init__(f'{plugin_id}：{_ERRORS[self.code]}' if plugin_id else _ERRORS[self.code])


def _worker_command():
    if getattr(sys, 'frozen', False):
        raise PluginError('isolation_unavailable')
    python = os.environ.get('JAVSP_SAKURA_PYTHON', sys.executable)
    if not Path(python).is_absolute():
        raise PluginError('io_error')
    return [python, '-I', '-B', '-X', 'utf8', '-c',
            'import sys; sys.path.insert(0, sys.argv.pop(1)); import sakura_worker; sakura_worker.main()',
            str(Path(__file__).resolve().parent)]


def _read_json(value, limit):
    with value.open('rb') as stream:
        raw = stream.read(limit + 1)
    if len(raw) > limit:
        raise ValueError('oversized JSON file')
    return json.loads(raw)


def _remove_stage(directory):
    if directory.is_symlink() or (directory.exists() and not directory.is_dir()):
        directory.unlink()
    elif directory.exists():
        shutil.rmtree(directory)


def _remaining(deadline):
    remaining = deadline - time.monotonic()
    if remaining <= 0:
        raise PluginError('timeout')
    return remaining


@contextmanager
def _lock_file(path, deadline):
    with path.open('a+b') as stream:
        if os.name == 'nt':
            import msvcrt

            def acquire():
                msvcrt.locking(stream.fileno(), msvcrt.LK_NBLCK, 1)
        else:
            import fcntl

            def acquire():
                fcntl.flock(stream, fcntl.LOCK_EX | fcntl.LOCK_NB)
        while True:
            try:
                acquire()
                break
            except OSError as exc:
                if exc.errno not in (11, 13) and getattr(exc, 'winerror', None) != 33:
                    raise
                time.sleep(min(.05, _remaining(deadline)))
        yield


def _safe_url(value):
    if value:
        try:
            parts = urlsplit(value)
            if parts.scheme in ('http', 'https') and parts.hostname and not parts.username and not parts.password:
                return parts._replace(query='', fragment='').geturl()
        except ValueError:
            pass
    return ''


def _handoff(result, data, staging):
    root = data / 'metadata-tmp'
    request_dir = None
    files = []
    total_bytes = total_pixels = 0
    for index, value in enumerate((result.cover_image_path, *result.plot_image_paths)):
        path = Path(value)
        if not path.is_absolute():
            path = data / path
        resolved = path.resolve(strict=True)
        if root.is_symlink() or not resolved.is_relative_to(root):
            raise ValueError('image outside handoff root')
        relative = resolved.relative_to(root)
        if len(relative.parts) < 2 or (request_dir is not None and relative.parts[0] != request_dir):
            raise ValueError('images must be in the same request directory')
        request_dir = relative.parts[0]
        info = resolved.stat()
        if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1 or not 0 < info.st_size <= _IMAGE_LIMIT:
            raise ValueError('image file not permitted')
        total_bytes += info.st_size
        if total_bytes > 96 * _LIMIT:
            raise ValueError('aggregate image size not permitted')
        with Image.open(resolved, formats=list(_IMAGE_SUFFIX)) as image:
            if min(image.size) < 16 or image.width * image.height > 24_000_000 or getattr(image, 'is_animated', False):
                raise ValueError('image dimensions not permitted')
            total_pixels += image.width * image.height
            if total_pixels > 96_000_000:
                raise ValueError('aggregate image dimensions not permitted')
            suffix = _IMAGE_SUFFIX[image.format]
            image.verify()
        with Image.open(resolved, formats=list(_IMAGE_SUFFIX)) as image:
            image.load()
        destination = staging / f'{index}{suffix}'
        shutil.copyfile(resolved, destination)
        files.append(str(destination))
    payload = result.model_dump(mode='json')
    return {**payload, 'source_url': _safe_url(result.source_url), 'cover_image_path': files[0], 'plot_image_paths': files[1:]}


class SakuraHost:
    def __init__(self, data, *, root=None, timeout=12.0):
        self.config = Path(data) / 'sakura-plugins.json'
        self.root = Path(root or os.environ.get('JAVSP_SAKURA_PLUGIN_DIR') or Path(data) / 'sakura-packages').resolve()
        self.data = Path(data).resolve() / 'sakura-plugin-data'
        self.state = Path(data).resolve() / 'sakura-plugin-state'
        self.timeout = timeout

    def entries(self):
        if not self.config.exists():
            return {}
        try:
            items = _read_json(self.config, 128 * 1024)
            if not isinstance(items, dict) or len(items) > 16:
                raise ValueError('invalid plugin configuration')
            for key, row in items.items():
                if (not _ID.fullmatch(key) or not isinstance(row, dict)
                        or row.keys() - {'metadata', 'actor_movies', 'ranking', 'network', 'settings'}
                        or any(type(value) is not (dict if flag == 'settings' else bool) for flag, value in row.items())):
                    raise ValueError('invalid plugin configuration')
            return items
        except (OSError, ValueError, RecursionError) as exc:
            raise PluginError('settings_invalid') from exc

    def enabled(self, capability):
        try:
            entries = self.entries()
        except PluginError as exc:
            logger.warning('%s', exc)
            return ()
        return tuple(key for key, row in entries.items() if row.get(capability, False))

    def _package(self, plugin_id):
        package = self.root / plugin_id
        try:
            if (package.is_symlink() or not (package / '__init__.py').is_file()
                    or any((package / name).is_symlink() for name in ('manifest.json', '__init__.py'))):
                raise ValueError('invalid package')
            manifest = Manifest.model_validate(_read_json(package / 'manifest.json', 64 * 1024))
            if manifest.plugin_id != plugin_id:
                raise ValueError('plugin id must match directory')
            if manifest.host_api_version != HOST_API_VERSION:
                raise PluginError('api_version')
        except PluginError:
            raise
        except (OSError, ValueError) as exc:
            raise PluginError('manifest_invalid') from exc
        return package, manifest.model_dump(mode='json')

    @contextmanager
    def _transaction(self, plugin_id, action, **params):
        try:
            config = self.entries().get(plugin_id)
            capability = {'movie': 'metadata', 'actor': 'actor_movies', 'ranking': 'ranking'}.get(action)
            if config is None or (capability and not config.get(capability, False)):
                raise PluginError('unsupported')
            package, manifest = self._package(plugin_id)
            data = self.data / plugin_id
            if (self.data.is_symlink() or self.state.is_symlink() or data.is_symlink()
                    or package.is_relative_to(data) or data.is_relative_to(package)):
                raise PluginError('manifest_invalid')
            data.mkdir(mode=0o700, parents=True, exist_ok=True)
            self.state.mkdir(mode=0o700, parents=True, exist_ok=True)
            deadline = time.monotonic() + self.timeout
            stage = data / 'metadata-tmp'
            with _lock_file(self.state / (plugin_id + '.lock'), deadline):
                if action == 'movie':
                    _remove_stage(stage)
                try:
                    payload = {'package': str(package), 'data': str(data), 'manifest': manifest,
                               'action': action, 'network': config.get('network', False),
                               'settings': config.get('settings', {}), **params}
                    reply = self._run(data, payload, deadline)
                    yield reply, data
                finally:
                    if action == 'movie':
                        _remove_stage(stage)
        except PluginError as exc:
            raise PluginError(exc.code, plugin_id if isinstance(plugin_id, str) and _ID.fullmatch(plugin_id) else None) from None
        except OSError:
            raise PluginError('io_error', plugin_id) from None

    def _run(self, data, payload, deadline):
        if not _SLOTS.acquire(timeout=_remaining(deadline)):
            raise PluginError('timeout')
        try:
            env = {'PATH': '', 'LANG': 'C.UTF-8'}
            command = _worker_command()
            if sys.platform == 'linux':
                env['SSL_CERT_FILE'] = '/etc/ssl/certs/ca-certificates.crt'
                if command[0] != sys.executable:
                    env['LD_LIBRARY_PATH'] = str(Path(command[0]).parent.parent / 'lib')
            elif os.name == 'nt' and 'SystemRoot' in os.environ:
                env['SystemRoot'] = os.environ['SystemRoot']
            with TemporaryFile() as result, TemporaryFile() as noise:
                process = subprocess.Popen(command, cwd=data, env=env, stdin=subprocess.PIPE,
                                           stdout=result, stderr=noise, close_fds=True)
                try:
                    process.communicate(json.dumps(payload, ensure_ascii=False).encode('utf8'), timeout=_remaining(deadline))
                except (subprocess.TimeoutExpired, PluginError) as exc:
                    process.kill()
                    process.wait()
                    raise PluginError('timeout') from exc
                if max(result.seek(0, os.SEEK_END), noise.seek(0, os.SEEK_END)) > _LIMIT:
                    raise PluginError('output_limit')
                result.seek(0)
                try:
                    reply = json.load(result)
                except (ValueError, RecursionError) as exc:
                    raise PluginError('plugin_error') from exc
                if process.returncode or not isinstance(reply, dict) or 'value' not in reply:
                    raise PluginError(reply.get('error') if isinstance(reply, dict) else None)
                return reply['value']
        finally:
            _SLOTS.release()

    def describe(self, plugin_id):
        with self._transaction(plugin_id, 'describe') as (reply, _):
            return reply

    def ranking(self, plugin_id, source, board, period, *, cached=False, force=False):
        with self._transaction(plugin_id, 'ranking', source=source, board=board, period=period,
                               cached=cached, force=force) as (reply, _):
            return reply

    def actor(self, plugin_id, actor):
        with self._transaction(plugin_id, 'actor', actor=actor) as (reply, _):
            return reply

    @contextmanager
    def movie(self, plugin_id, number):
        from .discovery import normalize_code

        with TemporaryDirectory(prefix='javsp-plugin-image-') as stage:
            with self._transaction(plugin_id, 'movie', number=number) as (reply, data):
                try:
                    result = PluginMovieMetadata.model_validate(reply)
                    wanted = normalize_code(number)
                    if not wanted or normalize_code(result.movie_number) != wanted:
                        raise ValueError('number mismatch')
                except (ValidationError, ValueError):
                    raise PluginError('invalid_result') from None
                try:
                    movie = _handoff(result, data, Path(stage))
                except (OSError, ValueError, RuntimeError, SyntaxError, Image.DecompressionBombError):
                    raise PluginError('invalid_artwork') from None
            yield movie


def configured_host():
    from . import storage
    return SakuraHost(storage.DATA_DIR)
