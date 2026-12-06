"""Staged, transactional ZIP installation for SakuraMedia plugins."""
from __future__ import annotations

import errno
import importlib.metadata
import io
import json
import logging
import os
from pathlib import Path
import platform
import re
import secrets
import shutil
import stat
import sys
import time
import zipfile
from threading import RLock

from packaging.requirements import Requirement
from packaging.specifiers import SpecifierSet

from .sakura_contracts import HOST_API_VERSION, KEY_PATTERN, Manifest
from .sakura_host import PluginError, REQUIRED_FILES

logger = logging.getLogger(__name__)

MAX_ARCHIVE_BYTES = 16 * 1024 * 1024
MAX_UNPACKED_BYTES = 64 * 1024 * 1024
MAX_FILE_BYTES = 32 * 1024 * 1024
MAX_ENTRIES = 2048
MAX_RATIO = 200
MAX_NAME_BYTES = 200
MANIFEST_LIMIT = 64 * 1024
TOKEN_TTL = 600
_CHUNK = 64 * 1024
_TOKEN = re.compile(r'^[A-Za-z0-9_-]{20,128}$')
_ID = re.compile(KEY_PATTERN)
_CPYTHON = re.compile(r'\.(?:cpython-|cp)(\d{2,3})(?!\d)')
_CAPABILITIES = ('metadata', 'actor_movies', 'ranking')
_READ_ONLY_ERRNOS = {errno.EACCES, errno.EPERM, errno.EROFS}
_LOCK = RLock()


def _system_reason():
    if sys.platform != 'linux':
        return '当前系统不支持插件隔离（仅支持 Linux）'
    machine = platform.machine().lower()
    if machine not in ('x86_64', 'amd64', 'aarch64', 'arm64'):
        return f'当前 CPU 架构不支持插件隔离：{platform.machine()}'
    return None


def _python_version():
    return '.'.join(map(str, sys.version_info[:3]))


def _abi_reason(package):
    current = f'{sys.version_info[0]}{sys.version_info[1]}'
    for path in package.rglob('*'):
        if path.is_symlink() or not path.is_file():
            continue
        match = _CPYTHON.search(path.name)
        if match and match.group(1) != current:
            relative = path.relative_to(package).as_posix()
            return f'插件包含 Python ABI 不兼容的扩展：{relative}（需要 {match.group(1)}，当前 {current}）'
    return None


def _compatibility(manifest, package):
    reasons = []
    codes = []

    def fail(code, reason):
        codes.append(code)
        reasons.append(reason)

    if manifest.host_api_version != HOST_API_VERSION:
        fail('api_version',
             f'Host API 版本不匹配：插件声明 {manifest.host_api_version}，宿主支持 {HOST_API_VERSION}')
    if manifest.requires_python:
        try:
            versions = SpecifierSet(manifest.requires_python)
        except ValueError as exc:
            raise PluginError('manifest_invalid') from exc
        if not versions.contains(_python_version(), prereleases=True):
            fail('python_version',
                 f'需要 Python {manifest.requires_python}，当前 {_python_version()}')
    system = _system_reason()
    if system:
        fail('system_unsupported', system)
    for dependency in manifest.dependencies:
        try:
            requirement = Requirement(dependency)
        except ValueError as exc:
            raise PluginError('manifest_invalid') from exc
        try:
            applies = requirement.marker is None or requirement.marker.evaluate()
        except Exception as exc:  # marker evaluation depends on the host environment
            raise PluginError('manifest_invalid') from exc
        if not applies:
            continue
        if requirement.url or requirement.extras:
            fail('dependency_unsupported', f'依赖声明暂不支持 URL 或 extras：{dependency}')
            continue
        try:
            installed = importlib.metadata.version(requirement.name)
        except importlib.metadata.PackageNotFoundError:
            fail('dependency_missing', f'缺少依赖：{dependency}')
            continue
        try:
            satisfied = requirement.specifier.contains(installed, prereleases=True)
        except ValueError:
            satisfied = False
        if not satisfied:
            fail('dependency_missing', f'依赖版本不满足：{dependency}（已安装 {installed}）')
    try:
        abi = _abi_reason(package)
    except OSError as exc:
        raise PluginError('io_error') from exc
    if abi:
        fail('abi_incompatible', abi)
    return not codes, reasons, list(dict.fromkeys(codes))


def _entry_parts(info):
    name = info.filename
    if not isinstance(name, str) or not name or '\x00' in name:
        raise PluginError('zip_unsafe')
    if '\\' in name or name.startswith('/') or name.startswith('//') or re.match(r'^[A-Za-z]:', name):
        raise PluginError('zip_unsafe')
    is_dir = info.is_dir() or name.endswith('/')
    parts = name.split('/')
    if is_dir and parts and parts[-1] == '':
        parts = parts[:-1]
    if not parts or any(part in ('', '.', '..') for part in parts):
        raise PluginError('zip_unsafe')
    if any(len(part) > 100 for part in parts) or len('/'.join(parts)) > MAX_NAME_BYTES:
        raise PluginError('zip_unsafe')
    return parts, is_dir


def _validate_entries(infos):
    if not infos:
        raise PluginError('zip_structure')
    if len(infos) > MAX_ENTRIES:
        raise PluginError('zip_too_large')
    root = None
    seen = {}
    files = set()
    total = 0
    for info in infos:
        if info.flag_bits & 0x1:
            raise PluginError('zip_unsafe')
        parts, is_dir = _entry_parts(info)
        if len(parts) == 1 and not is_dir:
            raise PluginError('zip_structure')
        if root is None:
            root = parts[0]
        elif parts[0] != root:
            raise PluginError('zip_structure')
        mode = info.external_attr >> 16
        if mode:
            kind = stat.S_IFMT(mode)
            if kind == stat.S_IFLNK:
                raise PluginError('zip_unsafe')
            if kind not in (0, stat.S_IFREG, stat.S_IFDIR):
                raise PluginError('zip_unsafe')
            if is_dir and kind not in (0, stat.S_IFDIR):
                raise PluginError('zip_unsafe')
        key = '/'.join(parts).casefold()
        if key in seen:
            raise PluginError('zip_unsafe')
        for index in range(1, len(parts)):
            parent = '/'.join(parts[:index]).casefold()
            if parent in seen and not seen[parent]:
                raise PluginError('zip_unsafe')
        if not is_dir:
            if any(name.startswith(key + '/') for name in seen):
                raise PluginError('zip_unsafe')
            total += info.file_size
            if total > MAX_UNPACKED_BYTES or info.file_size > MAX_FILE_BYTES:
                raise PluginError('zip_too_large')
            if info.file_size > 1024 * 1024 and (
                    info.compress_size == 0 or info.file_size / info.compress_size > MAX_RATIO):
                raise PluginError('zip_too_large')
            files.add('/'.join(parts))
        seen[key] = is_dir
    if root is None:
        raise PluginError('zip_structure')
    for name in REQUIRED_FILES:
        if f'{root}/{name}' not in files:
            raise PluginError('zip_structure')
    return root


def _open_archive(payload):
    if len(payload) > MAX_ARCHIVE_BYTES:
        raise PluginError('upload_too_large')
    try:
        archive = zipfile.ZipFile(io.BytesIO(payload))
    except (zipfile.BadZipFile, zipfile.LargeZipFile, NotImplementedError, OSError, ValueError) as exc:
        raise PluginError('zip_invalid') from exc
    try:
        try:
            infos = archive.infolist()
        except (OSError, ValueError) as exc:
            raise PluginError('zip_invalid') from exc
        _validate_entries(infos)
    except BaseException:
        archive.close()
        raise
    return archive, infos


def _extract(archive, infos, destination):
    try:
        destination.mkdir(mode=0o700, parents=True)
        total = 0
        for info in infos:
            parts, is_dir = _entry_parts(info)
            relative = parts[1:]
            if is_dir:
                if relative:
                    (destination.joinpath(*relative)).mkdir(mode=0o700, parents=True, exist_ok=True)
                continue
            target = destination.joinpath(*relative)
            target.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
            written = 0
            try:
                with archive.open(info) as source, target.open('xb') as sink:
                    while True:
                        chunk = source.read(_CHUNK)
                        if not chunk:
                            break
                        written += len(chunk)
                        total += len(chunk)
                        if written > MAX_FILE_BYTES or total > MAX_UNPACKED_BYTES:
                            raise PluginError('zip_too_large')
                        sink.write(chunk)
            except PluginError:
                raise
            except (zipfile.BadZipFile, zipfile.LargeZipFile, NotImplementedError, RuntimeError,
                    EOFError, ValueError) as exc:
                raise PluginError('zip_invalid') from exc
            except OSError as exc:
                raise _fs_error(exc) from exc
            if os.name != 'nt':
                os.chmod(target, 0o600)
        if os.name != 'nt':
            for path in destination.rglob('*'):
                if path.is_dir() and not path.is_symlink():
                    os.chmod(path, 0o700)
    except OSError as exc:
        raise _fs_error(exc) from exc
    for path in destination.rglob('*'):
        if path.is_symlink():
            raise PluginError('zip_unsafe')
    for name in REQUIRED_FILES:
        path = destination / name
        try:
            info = path.lstat()
        except FileNotFoundError as exc:
            raise PluginError('zip_structure') from exc
        if not stat.S_ISREG(info.st_mode):
            raise PluginError('zip_structure')


def _verify_package(package):
    try:
        info = package.lstat()
    except FileNotFoundError as exc:
        raise PluginError('zip_structure') from exc
    if not stat.S_ISDIR(info.st_mode):
        raise PluginError('zip_structure')
    for path in package.rglob('*'):
        if path.is_symlink():
            raise PluginError('zip_unsafe')
    for name in REQUIRED_FILES:
        path = package / name
        try:
            info = path.lstat()
        except FileNotFoundError as exc:
            raise PluginError('zip_structure') from exc
        if not stat.S_ISREG(info.st_mode):
            raise PluginError('zip_structure')


def _load_manifest(package):
    path = package / 'manifest.json'
    init = package / '__init__.py'
    try:
        manifest_info = path.lstat()
        init_info = init.lstat()
    except FileNotFoundError as exc:
        raise PluginError('zip_structure') from exc
    if not stat.S_ISREG(manifest_info.st_mode) or not stat.S_ISREG(init_info.st_mode):
        raise PluginError('zip_structure')
    if manifest_info.st_size > MANIFEST_LIMIT:
        raise PluginError('manifest_invalid')
    try:
        raw = path.read_bytes()
    except OSError as exc:
        raise PluginError('io_error') from exc
    try:
        return Manifest.model_validate(json.loads(raw))
    except (ValueError, RecursionError) as exc:
        raise PluginError('manifest_invalid') from exc


def _fs_error(exc):
    if getattr(exc, 'errno', None) in _READ_ONLY_ERRNOS:
        return PluginError('read_only')
    return PluginError('io_error')


def _remove(path):
    if path.is_symlink() or path.is_file():
        path.unlink(missing_ok=True)
    elif path.exists():
        shutil.rmtree(path)


def _rename(source, target):
    os.rename(source, target)


def _write_record(path, payload):
    try:
        with path.open('xb') as stream:
            stream.write(json.dumps(payload, ensure_ascii=False).encode('utf8'))
            stream.flush()
            os.fsync(stream.fileno())
        if os.name != 'nt':
            os.chmod(path, 0o600)
    except OSError as exc:
        raise _fs_error(exc) from exc


def _read_record(stage):
    record = stage / 'record.json'
    if stage.is_symlink() or not stage.is_dir() or record.is_symlink() or not record.is_file():
        raise PluginError('token_invalid')
    try:
        info = record.stat()
        if info.st_size > 16 * 1024:
            raise PluginError('token_invalid')
        payload = json.loads(record.read_bytes())
    except PluginError:
        raise
    except (OSError, ValueError, RecursionError) as exc:
        raise PluginError('token_invalid') from exc
    if not isinstance(payload, dict):
        raise PluginError('token_invalid')
    plugin_id = payload.get('plugin_id')
    version = payload.get('version')
    action = payload.get('action')
    created = payload.get('created')
    codes = payload.get('codes')
    if (not isinstance(plugin_id, str) or not _ID.fullmatch(plugin_id)
            or not isinstance(version, str) or not version
            or action not in ('install', 'update')
            or not isinstance(created, (int, float))
            or not isinstance(codes, list) or any(not isinstance(code, str) for code in codes)):
        raise PluginError('token_invalid')
    if time.time() - created > TOKEN_TTL:
        raise PluginError('token_expired')
    return payload


def _chmod_tree(root):
    if os.name == 'nt':
        return
    for path in root.rglob('*'):
        if path.is_symlink():
            raise PluginError('zip_unsafe')
        os.chmod(path, 0o700 if path.is_dir() else 0o600)
    os.chmod(root, 0o700)


def _install_tree(package, target, token):
    if target.is_symlink():
        raise PluginError('read_only')
    if target.exists() and not target.is_dir():
        raise PluginError('manifest_invalid')
    directory = target.parent
    candidate = directory / f'.sakura-install-{token}'
    backup = directory / f'.sakura-backup-{token}'
    try:
        directory.mkdir(mode=0o700, parents=True, exist_ok=True)
        _remove(candidate)
        _remove(backup)
    except OSError as exc:
        raise _fs_error(exc) from exc
    try:
        shutil.copytree(package, candidate, symlinks=True)
        _chmod_tree(candidate)
        if target.exists():
            try:
                _rename(target, backup)
            except OSError as exc:
                raise _fs_error(exc) from exc
            try:
                _rename(candidate, target)
            except OSError as exc:
                try:
                    _rename(backup, target)
                except OSError:
                    logger.exception('无法回滚 SakuraMedia 插件目录 %s', target)
                raise _fs_error(exc) from exc
            try:
                _remove(backup)
            except OSError:
                logger.warning('无法删除 SakuraMedia 插件旧版本备份 %s', backup)
        else:
            try:
                _rename(candidate, target)
            except OSError as exc:
                raise _fs_error(exc) from exc
    except PluginError:
        _safe_remove(candidate)
        raise
    except shutil.Error as exc:
        _safe_remove(candidate)
        raise PluginError('io_error') from exc
    except OSError as exc:
        _safe_remove(candidate)
        raise _fs_error(exc) from exc
    except BaseException:
        _safe_remove(candidate)
        raise


def _safe_remove(path):
    try:
        _remove(path)
    except OSError:
        logger.warning('无法清理 SakuraMedia 插件临时目录 %s', path)


class SakuraInstaller:
    def __init__(self, host):
        self.host = host
        self.root = Path(host.config).parent / 'sakura-install'

    def _ensure_root(self):
        try:
            self.root.mkdir(mode=0o700, parents=True, exist_ok=True)
        except OSError as exc:
            raise _fs_error(exc) from exc
        if self.root.is_symlink() or not self.root.is_dir():
            raise PluginError('io_error')

    def _purge(self):
        try:
            entries = list(self.root.iterdir())
        except FileNotFoundError:
            return
        except OSError as exc:
            raise _fs_error(exc) from exc
        now = time.time()
        for entry in entries:
            if not _TOKEN.fullmatch(entry.name):
                continue
            try:
                if entry.is_symlink() or not entry.is_dir():
                    continue
                if now - entry.stat().st_mtime > TOKEN_TTL:
                    _remove(entry)
            except OSError:
                logger.warning('无法清理过期的 SakuraMedia 安装暂存 %s', entry)

    def _installed(self, plugin_id):
        target = Path(self.host.root) / plugin_id
        if not (target.exists() or target.is_symlink()):
            return None
        status = self.host.package_status(plugin_id)
        manifest = status.get('manifest') or {}
        version = manifest.get('version')
        if not version:
            return None
        entry = self.host.entries().get(plugin_id) or {}
        return {'version': version,
                'enabled': any(bool(entry.get(capability)) for capability in _CAPABILITIES)}

    def preflight(self, payload):
        with _LOCK:
            self._ensure_root()
            self._purge()
            token = secrets.token_urlsafe(32)
            stage = self.root / token
            package = stage / 'package'
            try:
                stage.mkdir(mode=0o700)
                archive, infos = _open_archive(payload)
                try:
                    _extract(archive, infos, package)
                finally:
                    archive.close()
                manifest = _load_manifest(package)
                target = Path(self.host.root) / manifest.plugin_id
                action = 'update' if (target.exists() or target.is_symlink()) else 'install'
                installed = self._installed(manifest.plugin_id)
                ok, reasons, codes = _compatibility(manifest, package)
                _write_record(stage / 'record.json', {
                    'created': time.time(),
                    'plugin_id': manifest.plugin_id,
                    'version': manifest.version,
                    'action': action,
                    'codes': codes,
                })
            except BaseException:
                _safe_remove(stage)
                raise
            return {
                'token': token,
                'action': action,
                'plugin': {
                    'id': manifest.plugin_id,
                    'name': manifest.display_name,
                    'version': manifest.version,
                    'description': manifest.description or '',
                },
                'compatibility': {
                    'ok': ok,
                    'reasons': reasons,
                    'host_api': manifest.host_api_version,
                    'requires': manifest.requires_python,
                },
                'installed': installed,
            }

    def confirm(self, token):
        if not isinstance(token, str) or not _TOKEN.fullmatch(token):
            raise PluginError('token_invalid')
        with _LOCK:
            stage = self.root / token
            try:
                record = _read_record(stage)
            except PluginError as exc:
                if exc.code == 'token_expired':
                    _safe_remove(stage)
                raise
            try:
                (stage / 'record.json').unlink()
            except FileNotFoundError:
                pass
            except OSError as exc:
                raise _fs_error(exc) from exc
            package = stage / 'package'
            try:
                _verify_package(package)
                manifest = _load_manifest(package)
                if manifest.plugin_id != record['plugin_id'] or manifest.version != record['version']:
                    raise PluginError('install_failed')
                ok, _reasons, codes = _compatibility(manifest, package)
                if not ok:
                    raise PluginError(codes[0] if codes else 'install_failed')
                target = Path(self.host.root) / manifest.plugin_id
                exists = target.exists() or target.is_symlink()
                if exists != (record['action'] == 'update'):
                    raise PluginError('install_failed')
                entry = self.host.entries().get(manifest.plugin_id) or {}
                enabled = any(bool(entry.get(capability)) for capability in _CAPABILITIES)
                _install_tree(package, target, token)
                return {'ok': True, 'plugin_id': manifest.plugin_id,
                        'version': manifest.version, 'enabled': enabled,
                        'action': record['action']}
            finally:
                _safe_remove(stage)
