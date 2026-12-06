"""Opt-in SakuraMedia plugins. Packages and plugin settings are administrator managed."""
from contextlib import contextmanager
import hashlib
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
from threading import BoundedSemaphore, RLock
import time
from urllib.parse import urlsplit

from PIL import Image
from pydantic import ValidationError

from . import sakura_runtime
from .sakura_contracts import HOST_API_VERSION, KEY_PATTERN, Manifest, PluginMovieMetadata

logger = logging.getLogger(__name__)
_ID = re.compile(KEY_PATTERN)
_LIMIT = 1024 * 1024
_IMAGE_LIMIT = 20 * _LIMIT
_IMAGE_SUFFIX = {'JPEG': '.jpg', 'PNG': '.png', 'WEBP': '.webp'}
_SLOTS = BoundedSemaphore(4)
REQUIRED_FILES = ('manifest.json', '__init__.py')
_FLAGS = ('metadata', 'actor_movies', 'ranking', 'network')
_CAPABILITIES = ('metadata', 'actor_movies', 'ranking')
_CONFIG_LIMIT = 128 * 1024
_CONFIG_LOCK = RLock()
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
    'upload_too_large': '插件包超过上传大小上限',
    'zip_invalid': '插件包不是有效的 ZIP',
    'zip_unsafe': '插件包包含不安全的路径、符号链接或重复条目',
    'zip_structure': '插件包必须包含单一根目录以及 manifest.json、__init__.py',
    'zip_too_large': '插件包解压后超过大小上限',
    'token_invalid': '安装预检令牌无效或已使用',
    'token_expired': '安装预检令牌已过期，请重新上传',
    'read_only': '插件目录只读，无法安装或更新',
    'install_failed': '插件安装失败，已回滚',
    'system_unsupported': '当前系统不支持插件隔离（需要 Linux x86-64/arm64）',
    'abi_incompatible': '插件包含与当前 Python ABI 不兼容的扩展',
    'arch_incompatible': '插件包含与当前 CPU 架构不兼容的原生扩展',
    'interpreter_missing': '插件解释器配置无效',
    'interpreter_unavailable': '插件解释器无法启动',
}


class PluginError(ValueError):
    def __init__(self, code, plugin_id=None, detail=None):
        self.code = code if isinstance(code, str) and code in _ERRORS else 'plugin_error'
        self.detail = detail
        message = _ERRORS[self.code]
        if detail:
            message = f'{message}：{detail}'
        super().__init__(f'{plugin_id}：{message}' if plugin_id else message)


class RevisionConflict(ValueError):
    """The on-disk plugin configuration changed after the editor loaded it."""


class SettingsValidationError(ValueError):
    def __init__(self, errors):
        self.errors = errors
        super().__init__('自定义设置无效')


def _valid_entries(items):
    if not isinstance(items, dict) or len(items) > 16:
        raise ValueError('invalid plugin configuration')
    for key, row in items.items():
        if (not _ID.fullmatch(key) or not isinstance(row, dict)
                or row.keys() - {'metadata', 'actor_movies', 'ranking', 'network', 'settings'}
                or any(type(value) is not (dict if flag == 'settings' else bool) for flag, value in row.items())):
            raise ValueError('invalid plugin configuration')
    return items


def _merge_settings(existing, submitted, sensitive, mode):
    merged = dict(submitted) if mode == 'replace' else {**existing, **submitted}
    for name in sensitive:
        value = submitted.get(name)
        if value is None or value == '':
            if name in existing:
                merged[name] = existing[name]
            else:
                merged.pop(name, None)
        else:
            merged[name] = value
    return merged


def _public_settings(settings, sensitive):
    return {key: value for key, value in settings.items() if key not in sensitive}


def _present_secrets(settings, sensitive):
    return [name for name in sensitive if name in settings and settings[name] not in (None, '')]


def _worker_command():
    if getattr(sys, 'frozen', False):
        raise PluginError('isolation_unavailable')
    try:
        python = sakura_runtime.plugin_runtime().python
    except sakura_runtime.InterpreterError as exc:
        raise PluginError(exc.code, detail=exc.detail) from None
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
            return _valid_entries(_read_json(self.config, _CONFIG_LIMIT))
        except (OSError, ValueError, RecursionError) as exc:
            raise PluginError('settings_invalid') from exc

    def revision(self):
        try:
            return hashlib.sha256(self.config.read_bytes()).hexdigest()
        except FileNotFoundError:
            return ''
        except OSError as exc:
            raise PluginError('io_error') from exc

    def package_ids(self):
        try:
            if not self.root.exists():
                return ()
            names = {item.name for item in self.root.iterdir()
                     if _ID.fullmatch(item.name) and (item.is_dir() or item.is_symlink())}
        except OSError as exc:
            raise PluginError('io_error') from exc
        return tuple(sorted(names)[:16])

    def package_status(self, plugin_id):
        if not isinstance(plugin_id, str) or not _ID.fullmatch(plugin_id):
            raise PluginError('manifest_invalid')
        package = self.root / plugin_id
        if not (package.exists() or package.is_symlink()):
            return {'mounted': False, 'manifest': None, 'missing_files': [],
                    'error_code': 'manifest_invalid', 'error': f'{plugin_id}：插件目录不存在'}
        missing = [name for name in REQUIRED_FILES if not (package / name).is_file()]
        if package.is_symlink() or any((package / name).is_symlink() for name in REQUIRED_FILES):
            error = PluginError('manifest_invalid', plugin_id)
            return {'mounted': True, 'manifest': None, 'missing_files': missing,
                    'error_code': error.code, 'error': str(error)}
        if missing:
            error = PluginError('manifest_invalid', plugin_id)
            return {'mounted': True, 'manifest': None, 'missing_files': missing,
                    'error_code': error.code, 'error': str(error)}
        try:
            manifest = Manifest.model_validate(_read_json(package / 'manifest.json', 64 * 1024))
        except (OSError, ValueError) as exc:
            error = PluginError('manifest_invalid', plugin_id)
            return {'mounted': True, 'manifest': None, 'missing_files': [],
                    'error_code': error.code, 'error': str(error)}
        info = manifest.model_dump(mode='json')
        error = None
        if manifest.plugin_id != plugin_id:
            error = PluginError('manifest_invalid', plugin_id)
        elif manifest.host_api_version != HOST_API_VERSION:
            error = PluginError('api_version', plugin_id)
        return {'mounted': True, 'manifest': info, 'missing_files': [],
                'error_code': error.code if error else None, 'error': str(error) if error else None}

    def prepare(self, plugin_id, *, settings=None, network=None):
        with self._transaction(plugin_id, 'prepare', allow_unregistered=True,
                               settings_override=settings, network_override=network) as (reply, _):
            return reply

    def _write_entries(self, entries):
        try:
            payload = json.dumps(_valid_entries(entries), ensure_ascii=False, indent=2).encode('utf8')
        except (TypeError, ValueError, RecursionError) as exc:
            raise ValueError('插件配置无法序列化') from exc
        if len(payload) > _CONFIG_LIMIT:
            raise ValueError('插件配置超过大小上限')
        if self.config.is_symlink():
            raise PluginError('io_error')
        try:
            self.config.parent.mkdir(parents=True, exist_ok=True)
            temp = self.config.with_name(self.config.name + '.tmp')
            with temp.open('wb') as stream:
                stream.write(payload)
                stream.flush()
                os.fsync(stream.fileno())
            if os.name != 'nt':
                os.chmod(temp, 0o600)
            os.replace(temp, self.config)
        except OSError as exc:
            raise PluginError('io_error') from exc

    def save_plugin(self, plugin_id, *, flags, settings, settings_mode='merge', revision=''):
        if not isinstance(plugin_id, str) or not _ID.fullmatch(plugin_id):
            raise ValueError('插件 ID 无效')
        if settings_mode not in ('merge', 'replace'):
            raise ValueError('设置保存方式无效')
        if not isinstance(settings, dict):
            raise ValueError('自定义设置必须是 JSON 对象')
        try:
            json.dumps(settings, ensure_ascii=False)
        except (TypeError, ValueError, RecursionError) as exc:
            raise ValueError('自定义设置必须是 JSON 对象') from exc
        flags = {name: bool(flags.get(name, False)) for name in _FLAGS}
        with _CONFIG_LOCK:
            if revision != self.revision():
                raise RevisionConflict('插件配置已被其他操作修改，请刷新后重试')
            entries = self.entries()
            existing = entries.get(plugin_id, {})
            existing_settings = existing.get('settings', {})
            status = self.package_status(plugin_id)
            if plugin_id not in entries and not status.get('mounted'):
                raise ValueError('插件未安装，不能创建配置')
            if plugin_id not in entries and status.get('error'):
                raise ValueError('插件不兼容，不能创建配置')
            prepared = None
            prepare_error = status.get('error')
            sensitive = []
            if status.get('error') is None:
                try:
                    prepared = self.prepare(plugin_id, settings=existing_settings,
                                            network=existing.get('network', False))
                    sensitive = prepared.get('sensitive') or []
                except PluginError as exc:
                    prepare_error = str(exc)
            if settings_mode == 'replace' and prepared is not None and prepared.get('schema') is None:
                raise ValueError('插件未声明可校验的设置字段，保存只能合并')
            candidate = _merge_settings(existing_settings, settings, sensitive, settings_mode)
            if prepared is None:
                if candidate != existing_settings or any(flags.values()):
                    raise ValueError(f'插件当前不可配置：{prepare_error or "插件不可用"}')
            else:
                validation = self.prepare(plugin_id, settings=candidate, network=flags['network'])
                errors = validation.get('settings_errors') or []
                if errors:
                    raise SettingsValidationError(errors)
                describe = validation.get('describe')
                if flags['metadata'] and not (describe or {}).get('metadata'):
                    raise ValueError('插件未声明元数据能力')
                if flags['actor_movies'] and not (describe or {}).get('actor_movies'):
                    raise ValueError('插件未声明演员作品能力')
                if flags['ranking'] and not (describe or {}).get('boards'):
                    raise ValueError('插件未声明榜单能力')
                if describe is None and validation.get('describe_error') and any(flags[name] for name in _CAPABILITIES):
                    raise ValueError('插件加载失败，无法启用能力')
            entry = {**existing, **flags}
            if candidate or 'settings' in existing or settings:
                entry['settings'] = candidate
            entries[plugin_id] = entry
            try:
                _valid_entries(entries)
            except ValueError as exc:
                raise ValueError('插件配置无效') from exc
            self._write_entries(entries)
            return self.revision(), entry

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
    def _transaction(self, plugin_id, action, *, allow_unregistered=False,
                     settings_override=None, network_override=None, **params):
        try:
            config = self.entries().get(plugin_id)
            if config is None:
                if not allow_unregistered:
                    raise PluginError('unsupported')
                config = {}
            capability = {'movie': 'metadata', 'actor': 'actor_movies', 'ranking': 'ranking'}.get(action)
            if capability and not config.get(capability, False):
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
                               'action': action,
                               'network': config.get('network', False) if network_override is None else network_override,
                               'settings': config.get('settings', {}) if settings_override is None else settings_override,
                               **params}
                    reply = self._run(data, payload, deadline)
                    yield reply, data
                finally:
                    if action == 'movie':
                        _remove_stage(stage)
        except PluginError as exc:
            raise PluginError(exc.code,
                              plugin_id if isinstance(plugin_id, str) and _ID.fullmatch(plugin_id) else None,
                              detail=exc.detail) from None
        except OSError:
            raise PluginError('io_error', plugin_id) from None

    def _run(self, data, payload, deadline):
        if not _SLOTS.acquire(timeout=_remaining(deadline)):
            raise PluginError('timeout')
        try:
            command = _worker_command()
            env = sakura_runtime.worker_environment(command[0])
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
                    error = reply.get('error') if isinstance(reply, dict) else None
                    detail = reply.get('detail') if isinstance(reply, dict) else None
                    if error == 'dependency_missing' and isinstance(detail, str) and detail:
                        plugin_id = (payload.get('manifest') or {}).get('plugin_id')
                        logger.warning('SakuraMedia 插件 %s 缺少运行时模块：%s', plugin_id, detail)
                        raise PluginError(error, detail=f'缺少模块 {detail}')
                    raise PluginError(error)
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
