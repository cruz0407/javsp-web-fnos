"""Read the configured SakuraMedia plugin market and stage verified packages.

The market index is fetched from ``JAVSP_SAKURA_MARKET_INDEX_URL`` (or the
official index below). Only the index may name download URLs; browser supplied
URLs are never accepted. Package digests are re-checked against the index and
the package manifest before a short-lived staging token is issued.

Lane 1 wiring: when ``sakura_install`` is importable, the market preflight
repackages the verified ZIP in lane 1's root-directory layout and lets
``SakuraInstaller.preflight`` issue the token consumed by the shared confirm
endpoint. Without lane 1, a fallback token staged by this module is readable
with ``SakuraMarket.staged(token)`` and removable with ``discard(token)``.
"""
from __future__ import annotations

from datetime import datetime, timezone
import hashlib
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
import time
from threading import RLock
from urllib.parse import urljoin, urlsplit
import zipfile

import requests
from packaging.requirements import Requirement
from packaging.specifiers import InvalidSpecifier, SpecifierSet
from packaging.version import InvalidVersion, Version
from pydantic import ValidationError

from .sakura_contracts import HOST_API_VERSION, KEY_PATTERN, Manifest
from .sakura_host import PluginError

logger = logging.getLogger(__name__)

DEFAULT_INDEX_URL = (
    'https://raw.githubusercontent.com/tinypinglite/sakuramedia-plugin-market/main/index.json'
)
# GitHub release assets redirect to objects.githubusercontent.com (or the newer
# release-assets host). The configured index host is added at runtime.
DEFAULT_ALLOWED_HOSTS = frozenset({
    'github.com',
    'raw.githubusercontent.com',
    'objects.githubusercontent.com',
    'release-assets.githubusercontent.com',
})

_INDEX_LIMIT = 2 * 1024 * 1024
_PACKAGE_LIMIT = 16 * 1024 * 1024
_MANIFEST_LIMIT = 64 * 1024
_MAX_FILE_SIZE = 32 * 1024 * 1024
_MAX_UNCOMPRESSED = 64 * 1024 * 1024
_MAX_ENTRIES = 2048
_MAX_REDIRECTS = 4
_CONNECT_TIMEOUT = 5
_READ_TIMEOUT = 30
_STAGE_TTL = 30 * 60
_USER_AGENT = 'JavSP-Web-sakura-market'

_ID = re.compile(KEY_PATTERN)
_VERSION = re.compile(r'^\d+\.\d+\.\d+$')
_SHA256 = re.compile(r'^[a-f0-9]{64}$')
_TOKEN = re.compile(r'^[A-Za-z0-9_-]{20,128}$')


_STATUS_CODES = {
    404: 'not_found',
    409: 'conflict',
    413: 'too_large',
    422: 'invalid_request',
    500: 'io_error',
    502: 'market_unavailable',
}
_PLUGIN_STATUS = {
    'token_invalid': 404,
    'token_expired': 410,
    'upload_too_large': 413,
    'read_only': 409,
    'install_failed': 500,
    'io_error': 500,
    'plugin_error': 500,
    'settings_invalid': 422,
    'zip_invalid': 422,
    'zip_unsafe': 422,
    'zip_structure': 422,
    'zip_too_large': 422,
    'manifest_invalid': 422,
    'api_version': 422,
    'python_version': 422,
    'dependency_missing': 422,
    'dependency_unsupported': 422,
    'system_unsupported': 422,
    'abi_incompatible': 422,
}


class MarketError(RuntimeError):
    """A market request failed; ``status`` and ``code`` shape the HTTP error."""

    def __init__(self, message, status=502, code=None):
        self.status = status
        self.code = code or _STATUS_CODES.get(status, 'market_error')
        super().__init__(message)


def _now():
    return datetime.now(timezone.utc)


def _url_parts(value):
    try:
        parts = urlsplit(value)
    except (TypeError, ValueError):
        return None
    if (parts.scheme not in ('http', 'https') or not parts.hostname
            or parts.username or parts.password):
        return None
    return parts


def _version_key(value):
    try:
        return Version(value)
    except (InvalidVersion, TypeError):
        return None


def _fallback_compatibility(manifest):
    """Approximate the ZIP preflight verdict when lane 1 is not importable."""
    reasons = []
    if manifest['host_api_version'] != HOST_API_VERSION:
        reasons.append(
            f"Host API 版本不匹配：插件声明 {manifest['host_api_version']}，"
            f"宿主支持 {HOST_API_VERSION}")
    requirement = manifest.get('requires_python')
    if requirement:
        try:
            specifier = SpecifierSet(requirement)
        except InvalidSpecifier as exc:
            raise MarketError('插件包 requires_python 声明无效', 422, 'manifest_invalid') from exc
        current = platform.python_version()
        if not specifier.contains(current, prereleases=True):
            reasons.append(f'需要 Python {requirement}，当前 {current}')
    for dependency in manifest.get('dependencies') or []:
        try:
            required = Requirement(dependency)
        except ValueError as exc:
            raise MarketError('插件包依赖声明无效', 422, 'manifest_invalid') from exc
        try:
            applies = required.marker is None or required.marker.evaluate()
        except Exception as exc:
            raise MarketError('插件包依赖声明无效', 422, 'manifest_invalid') from exc
        if not applies:
            continue
        if required.url or required.extras:
            reasons.append(f'依赖声明暂不支持 URL 或 extras：{dependency}')
            continue
        try:
            installed = importlib.metadata.version(required.name)
        except importlib.metadata.PackageNotFoundError:
            reasons.append(f'缺少依赖：{dependency}')
            continue
        try:
            satisfied = required.specifier.contains(installed, prereleases=True)
        except ValueError:
            satisfied = False
        if not satisfied:
            reasons.append(f'依赖版本不满足：{dependency}（已安装 {installed}）')
    return {'ok': not reasons, 'reasons': reasons,
            'host_api': manifest['host_api_version'],
            'requires': manifest.get('requires_python')}


def _wrap_for_lane_one(path, root):
    buffer = io.BytesIO()
    with zipfile.ZipFile(path) as source, zipfile.ZipFile(
            buffer, 'w', zipfile.ZIP_DEFLATED) as target:
        for info in source.infolist():
            if info.is_dir():
                continue
            target.writestr(f'{root}/{info.filename}', source.read(info))
    return buffer.getvalue()


def _normalize_entry(item):
    if not isinstance(item, dict):
        raise MarketError('插件市场索引项无效')
    plugin_id = item.get('plugin_id')
    if not isinstance(plugin_id, str) or not _ID.fullmatch(plugin_id):
        raise MarketError('插件市场索引包含无效插件 ID')
    name = item.get('display_name')
    if not isinstance(name, str) or not 1 <= len(name) <= 255:
        raise MarketError(f'插件市场索引项 {plugin_id} 缺少有效名称')
    description = item.get('description')
    if description is None:
        description = ''
    if not isinstance(description, str) or len(description) > 4096:
        raise MarketError(f'插件市场索引项 {plugin_id} 的描述无效')
    official = item.get('official')
    if type(official) is not bool:
        raise MarketError(f'插件市场索引项 {plugin_id} 缺少 official 标记')
    latest = item.get('latest')
    if not isinstance(latest, dict):
        raise MarketError(f'插件市场索引项 {plugin_id} 缺少版本信息')
    version = latest.get('version')
    if not isinstance(version, str) or not _VERSION.fullmatch(version):
        raise MarketError(f'插件市场索引项 {plugin_id} 的版本号无效')
    host_api_version = latest.get('host_api_version')
    if type(host_api_version) is not int or not 1 <= host_api_version <= 1000:
        raise MarketError(f'插件市场索引项 {plugin_id} 的 Host API 版本无效')
    download_url = latest.get('download_url')
    if not isinstance(download_url, str) or _url_parts(download_url) is None:
        raise MarketError(f'插件市场索引项 {plugin_id} 的下载地址无效')
    digest = latest.get('sha256')
    digest = digest.lower() if isinstance(digest, str) else None
    if digest is None or not _SHA256.fullmatch(digest):
        raise MarketError(f'插件市场索引项 {plugin_id} 缺少有效的 SHA-256')
    author = item.get('author')
    return {
        'plugin_id': plugin_id,
        'display_name': name,
        'description': description,
        'author': author if isinstance(author, str) else '',
        'source': 'official' if official else 'community',
        'version': version,
        'host_api_version': host_api_version,
        'download_url': download_url,
        'sha256': digest,
    }


def _normalize_index(payload):
    if not isinstance(payload, dict) or payload.get('schema_version') != 1:
        raise MarketError('插件市场索引格式无效（需要 schema_version 1）')
    plugins = payload.get('plugins')
    if not isinstance(plugins, list) or len(plugins) > 500:
        raise MarketError('插件市场索引格式无效（plugins 缺失或过多）')
    entries = [_normalize_entry(item) for item in plugins]
    ids = [entry['plugin_id'] for entry in entries]
    if len(set(ids)) != len(ids):
        raise MarketError('插件市场索引包含重复插件')
    updated_at = payload.get('updated_at')
    return {'updated_at': updated_at if isinstance(updated_at, str) else None,
            'plugins': entries}


class SakuraMarket:
    def __init__(self, data, *, plugin_host, index_url=None, allowed_hosts=None, timeout=None):
        self.plugin_host = plugin_host
        self.index_url = str(
            index_url
            or os.environ.get('JAVSP_SAKURA_MARKET_INDEX_URL')
            or os.environ.get('JAVSP_SAKURA_MARKET_INDEX')
            or DEFAULT_INDEX_URL
        ).strip()
        hosts = set(DEFAULT_ALLOWED_HOSTS)
        index_host = (_url_parts(self.index_url) or urlsplit('')).hostname
        if index_host:
            hosts.add(index_host.lower())
        for value in os.environ.get('JAVSP_SAKURA_MARKET_HOSTS', '').split(','):
            if value.strip():
                hosts.add(value.strip().lower())
        for value in allowed_hosts or ():
            if value:
                hosts.add(str(value).strip().lower())
        self.allowed_hosts = frozenset(hosts)
        data = Path(data)
        self.index_cache = data / 'sakura-market-index.json'
        self.staging = data / 'sakura-market-staging'
        self.connect_timeout, self.read_timeout = timeout or (_CONNECT_TIMEOUT, _READ_TIMEOUT)
        self.lock = RLock()

    # -- source restrictions ------------------------------------------------
    def _url_allowed(self, value):
        parts = _url_parts(value)
        return bool(parts and parts.hostname.lower() in self.allowed_hosts)

    def _checked_url(self, value):
        if not self._url_allowed(value):
            raise MarketError('插件下载地址不在允许的官方/配置来源范围内', 502,
                              'download_source_rejected')
        return value

    def _open(self, url, headers=None):
        current = url
        for _ in range(_MAX_REDIRECTS + 1):
            self._checked_url(current)
            try:
                response = requests.get(
                    current, stream=True, allow_redirects=False,
                    timeout=(self.connect_timeout, self.read_timeout),
                    headers={'User-Agent': _USER_AGENT, **(headers or {})})
            except requests.RequestException as exc:
                raise MarketError(f'无法连接插件来源：{type(exc).__name__}') from exc
            if response.status_code in (301, 302, 303, 307, 308):
                location = response.headers.get('Location')
                response.close()
                if not location:
                    raise MarketError('插件来源重定向缺少目标地址')
                current = urljoin(current, location)
                continue
            return response
        raise MarketError('插件来源重定向次数过多')

    def _read(self, url, *, limit, headers=None):
        response = self._open(url, headers)
        try:
            if response.status_code != 200:
                raise MarketError(f'插件来源返回 HTTP {response.status_code}')
            length = response.headers.get('Content-Length')
            if length:
                try:
                    if int(length) > limit:
                        raise MarketError('插件来源响应超过大小上限', 413)
                except ValueError:
                    pass
            chunks = []
            total = 0
            for chunk in response.iter_content(64 * 1024):
                if not chunk:
                    continue
                total += len(chunk)
                if total > limit:
                    raise MarketError('插件来源响应超过大小上限', 413)
                chunks.append(chunk)
            return b''.join(chunks)
        finally:
            response.close()

    def _download(self, url, path, *, limit):
        response = self._open(url)
        digest = hashlib.sha256()
        total = 0
        try:
            if response.status_code != 200:
                raise MarketError(f'插件包下载返回 HTTP {response.status_code}')
            length = response.headers.get('Content-Length')
            if length:
                try:
                    if int(length) > limit:
                        raise MarketError('插件包超过大小上限', 413)
                except ValueError:
                    pass
            with path.open('wb') as stream:
                for chunk in response.iter_content(64 * 1024):
                    if not chunk:
                        continue
                    total += len(chunk)
                    if total > limit:
                        raise MarketError('插件包超过大小上限', 413)
                    digest.update(chunk)
                    stream.write(chunk)
                stream.flush()
                os.fsync(stream.fileno())
        finally:
            response.close()
        return total, digest.hexdigest()

    # -- index cache --------------------------------------------------------
    def _read_cache(self):
        try:
            raw = self.index_cache.read_bytes()
        except FileNotFoundError:
            return None
        except OSError as exc:
            logger.warning('无法读取插件市场缓存：%s', exc)
            return None
        if len(raw) > _INDEX_LIMIT * 2:
            return None
        try:
            payload = json.loads(raw)
            if not isinstance(payload, dict) or payload.get('source') != self.index_url:
                return None
            return _normalize_index(payload.get('index'))
        except (MarketError, ValueError, TypeError):
            return None

    def _write_cache(self, index):
        payload = json.dumps(
            {'source': self.index_url, 'fetched_at': time.time(), 'index': index},
            ensure_ascii=False).encode('utf8')
        temp = self.index_cache.with_name(self.index_cache.name + '.tmp')
        try:
            self.index_cache.parent.mkdir(parents=True, exist_ok=True)
            with temp.open('wb') as stream:
                stream.write(payload)
                stream.flush()
                os.fsync(stream.fileno())
            if os.name != 'nt':
                os.chmod(temp, 0o600)
            os.replace(temp, self.index_cache)
        except OSError as exc:
            logger.warning('无法写入插件市场缓存：%s', exc)
            try:
                temp.unlink()
            except OSError:
                pass

    def _fetch_index(self):
        raw = self._read(self.index_url, limit=_INDEX_LIMIT,
                         headers={'Accept': 'application/json'})
        try:
            payload = json.loads(raw.decode('utf-8-sig'))
        except (UnicodeDecodeError, ValueError) as exc:
            raise MarketError('插件市场索引不是有效的 JSON') from exc
        return payload, _normalize_index(payload)

    def _index(self, refresh=False):
        with self.lock:
            if not refresh:
                cached = self._read_cache()
                if cached is not None:
                    return cached
            payload, index = self._fetch_index()
            self._write_cache(payload)
            return index

    # -- listing ------------------------------------------------------------
    def _installed_versions(self):
        try:
            package_ids = self.plugin_host.package_ids()
        except PluginError:
            return {}
        versions = {}
        for plugin_id in package_ids:
            try:
                status = self.plugin_host.package_status(plugin_id)
            except PluginError:
                continue
            version = (status.get('manifest') or {}).get('version')
            if isinstance(version, str) and version:
                versions[plugin_id] = version
        return versions

    def _installed(self, plugin_id):
        target = Path(self.plugin_host.root) / plugin_id
        if not (target.exists() or target.is_symlink()):
            return None
        try:
            status = self.plugin_host.package_status(plugin_id)
        except PluginError:
            return None
        version = (status.get('manifest') or {}).get('version')
        if not version:
            return None
        try:
            entry = self.plugin_host.entries().get(plugin_id) or {}
        except PluginError:
            entry = {}
        enabled = any(bool(entry.get(name)) for name in
                      ('metadata', 'actor_movies', 'ranking'))
        return {'version': version, 'enabled': enabled}

    def _compatibility(self, entry):
        reasons = []
        if entry['host_api_version'] != HOST_API_VERSION:
            reasons.append(
                f"需要 Host API {entry['host_api_version']}（当前 {HOST_API_VERSION}）")
        if not self._url_allowed(entry['download_url']):
            reasons.append('下载地址不在允许的官方/配置来源')
        return {'ok': not reasons, 'reasons': reasons}

    @staticmethod
    def _update_available(latest, installed):
        if not installed:
            return False
        newer, current = _version_key(latest), _version_key(installed)
        if newer is None or current is None:
            return latest != installed
        return newer > current

    def list_plugins(self, *, search='', refresh=False):
        index = self._index(refresh=refresh)
        installed = self._installed_versions()
        needle = (search or '').strip().casefold()
        entries = []
        for entry in index['plugins']:
            if needle and not any(needle in value.casefold() for value in (
                    entry['plugin_id'], entry['display_name'], entry['description'])):
                continue
            installed_version = installed.get(entry['plugin_id'])
            entries.append({
                'plugin_id': entry['plugin_id'],
                'id': entry['plugin_id'],
                'name': entry['display_name'],
                'version': entry['version'],
                'description': entry['description'],
                'source': entry['source'],
                'compatibility': self._compatibility(entry),
                'installed_version': installed_version,
                'update_available': self._update_available(entry['version'], installed_version),
            })
        return {'source': self.index_url, 'updated_at': index['updated_at'], 'entries': entries}

    # -- preflight and staging ---------------------------------------------
    @staticmethod
    def _inspect_package(path, plugin_id, version):
        try:
            with zipfile.ZipFile(path) as archive:
                infos = archive.infolist()
                if len(infos) > _MAX_ENTRIES:
                    raise MarketError('插件包文件数量超过上限', 422, 'zip_too_large')
                names = set()
                total = 0
                files = []
                for info in infos:
                    name = info.filename
                    parts = name.replace('\\', '/').split('/')
                    if info.is_dir() and name.endswith('/'):
                        parts = parts[:-1]
                    if (not name or name.startswith('/') or '\\' in name
                            or any(part in ('', '.', '..') for part in parts)
                            or info.flag_bits & 0x1):
                        raise MarketError('插件包包含无效路径或加密文件', 422, 'zip_unsafe')
                    if name in names:
                        raise MarketError('插件包包含重复文件', 422, 'zip_unsafe')
                    names.add(name)
                    if info.is_dir():
                        continue
                    if stat.S_ISLNK(info.external_attr >> 16):
                        raise MarketError('插件包包含符号链接', 422, 'zip_unsafe')
                    if info.file_size > _MAX_FILE_SIZE:
                        raise MarketError('插件包单文件超过大小上限', 422, 'zip_too_large')
                    total += info.file_size
                    if total > _MAX_UNCOMPRESSED:
                        raise MarketError('插件包解压后超过大小上限', 422, 'zip_too_large')
                    files.append({'path': name, 'size': info.file_size})
                for required in ('manifest.json', '__init__.py'):
                    if required not in names:
                        raise MarketError(f'插件包缺少 {required}', 422, 'zip_structure')
                manifest_info = archive.getinfo('manifest.json')
                if manifest_info.file_size > _MANIFEST_LIMIT:
                    raise MarketError('插件包 manifest.json 超过大小上限', 422, 'zip_too_large')
                raw = archive.read('manifest.json')
                if len(raw) > _MANIFEST_LIMIT:
                    raise MarketError('插件包 manifest.json 超过大小上限', 422, 'zip_too_large')
        except MarketError:
            raise
        except (OSError, RuntimeError, ValueError, zipfile.BadZipFile) as exc:
            raise MarketError('插件包不是有效的 ZIP', 422, 'zip_invalid') from exc
        try:
            payload = json.loads(raw.decode('utf8'))
            manifest = Manifest.model_validate(payload)
        except (UnicodeDecodeError, ValueError, ValidationError) as exc:
            raise MarketError('插件包 manifest.json 无效', 422, 'manifest_invalid') from exc
        if manifest.plugin_id != plugin_id:
            raise MarketError('插件包 ID 与请求不一致', 422, 'manifest_invalid')
        if manifest.version != version:
            raise MarketError('插件包版本与请求不一致', 422, 'manifest_invalid')
        return manifest.model_dump(mode='json'), files

    def _cleanup_staging(self):
        try:
            children = list(self.staging.iterdir())
        except OSError:
            return
        cutoff = time.time() - _STAGE_TTL * 2
        for child in children:
            try:
                if (child.is_dir() and not child.is_symlink()
                        and child.stat().st_mtime < cutoff):
                    shutil.rmtree(child, ignore_errors=True)
            except OSError:
                continue

    def preflight(self, plugin_id, version):
        entry = next((item for item in self._index()['plugins']
                      if item['plugin_id'] == plugin_id), None)
        if entry is None:
            raise MarketError('插件市场中不存在该插件', 404, 'market_plugin_not_found')
        if entry['version'] != version:
            raise MarketError(f"插件市场仅提供最新版本 {entry['version']}", 409,
                              'market_version_not_found')
        self._checked_url(entry['download_url'])
        try:
            from .sakura_install import SakuraInstaller
        except ImportError:
            SakuraInstaller = None
        try:
            self.staging.mkdir(mode=0o700, parents=True, exist_ok=True)
        except OSError as exc:
            raise MarketError('无法创建插件安装暂存目录', 500) from exc
        self._cleanup_staging()
        token = secrets.token_urlsafe(32)
        stage = self.staging / token
        try:
            stage.mkdir(mode=0o700)
        except OSError as exc:
            raise MarketError('无法创建插件安装暂存目录', 500) from exc
        part = stage / 'package.zip.part'
        try:
            size, digest = self._download(entry['download_url'], part, limit=_PACKAGE_LIMIT)
            if digest != entry['sha256']:
                raise MarketError('插件包 SHA-256 校验失败', 422, 'sha256_mismatch')
            manifest, _files = self._inspect_package(part, plugin_id, version)
            if SakuraInstaller is not None:
                try:
                    result = SakuraInstaller(self.plugin_host).preflight(
                        _wrap_for_lane_one(part, plugin_id))
                except PluginError as exc:
                    raise MarketError(str(exc), _PLUGIN_STATUS.get(exc.code, 500),
                                      code=exc.code) from exc
                shutil.rmtree(stage, ignore_errors=True)
                plugin = result.get('plugin') if isinstance(result, dict) else None
                if (not isinstance(plugin, dict) or plugin.get('id') != plugin_id
                        or plugin.get('version') != version):
                    raise MarketError('插件包与市场索引不一致', 422, 'manifest_invalid')
                return result
            compatibility = _fallback_compatibility(manifest)
            target = Path(self.plugin_host.root) / plugin_id
            action = 'update' if (target.exists() or target.is_symlink()) else 'install'
            installed = self._installed(plugin_id)
            os.replace(part, stage / 'package.zip')
            expires_at = time.time() + _STAGE_TTL
            metadata = {
                'token': token,
                'plugin_id': plugin_id,
                'version': version,
                'sha256': digest,
                'size': size,
                'source': entry['source'],
                'index_url': self.index_url,
                'staged_at': _now().isoformat(),
                'expires_at': expires_at,
            }
            (stage / 'preflight.json').write_text(
                json.dumps(metadata, ensure_ascii=False, indent=2), encoding='utf8')
            if os.name != 'nt':
                os.chmod(stage / 'preflight.json', 0o600)
                os.chmod(stage / 'package.zip', 0o600)
        except Exception:
            shutil.rmtree(stage, ignore_errors=True)
            raise
        return {
            'token': token,
            'action': action,
            'plugin': {
                'id': manifest['plugin_id'],
                'name': manifest['display_name'],
                'version': manifest['version'],
                'description': manifest.get('description') or '',
            },
            'compatibility': compatibility,
            'installed': installed,
        }

    def staged(self, token):
        if not isinstance(token, str) or not _TOKEN.fullmatch(token):
            raise MarketError('安装令牌无效', 404, 'token_invalid')
        stage = self.staging / token
        if stage.is_symlink() or not stage.is_dir():
            raise MarketError('安装包不存在或已过期', 404, 'token_invalid')
        try:
            metadata = json.loads((stage / 'preflight.json').read_text(encoding='utf8'))
        except (OSError, ValueError) as exc:
            raise MarketError('安装包暂存信息无效', 404, 'token_invalid') from exc
        try:
            expires_at = float(metadata.get('expires_at', 0))
        except (TypeError, ValueError):
            expires_at = 0
        if expires_at <= time.time():
            self.discard(token)
            raise MarketError('安装包已过期', 410, 'token_expired')
        package = stage / 'package.zip'
        if package.is_symlink() or not package.is_file():
            raise MarketError('安装包不存在或已过期', 404, 'token_invalid')
        return package, metadata

    def discard(self, token):
        if isinstance(token, str) and _TOKEN.fullmatch(token):
            shutil.rmtree(self.staging / token, ignore_errors=True)


def configured_market(plugin_host):
    from . import storage

    return SakuraMarket(storage.DATA_DIR, plugin_host=plugin_host)
