"""Read the configured SakuraMedia plugin market and stage verified packages.

The market index is fetched from ``JAVSP_SAKURA_MARKET_INDEX_URL`` (or the
official index below). Only the index may name download URLs; browser supplied
URLs are never accepted. Package digests are re-checked against the index and
the package manifest before a short-lived staging token is issued.

Lane 1 wiring: the ZIP install handler may read a staged package with
``SakuraMarket.staged(token)`` and remove it with ``SakuraMarket.discard(token)``
after a successful or failed confirm.
"""
from __future__ import annotations

from datetime import datetime, timezone
import hashlib
import json
import logging
import os
from pathlib import Path
import platform
import re
import secrets
import shutil
import stat
import subprocess
import sys
import time
from threading import RLock
from urllib.parse import urljoin, urlsplit
import zipfile

import requests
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
_PACKAGE_LIMIT = 64 * 1024 * 1024
_MANIFEST_LIMIT = 64 * 1024
_MAX_FILE_SIZE = 24 * 1024 * 1024
_MAX_UNCOMPRESSED = 64 * 1024 * 1024
_MAX_ENTRIES = 256
_MAX_REDIRECTS = 4
_CONNECT_TIMEOUT = 5
_READ_TIMEOUT = 30
_STAGE_TTL = 30 * 60
_USER_AGENT = 'JavSP-Web-sakura-market'

_ID = re.compile(KEY_PATTERN)
_VERSION = re.compile(r'^\d+\.\d+\.\d+$')
_SHA256 = re.compile(r'^[a-f0-9]{64}$')
_TOKEN = re.compile(r'^[A-Za-z0-9_-]{20,128}$')


class MarketError(RuntimeError):
    """A market request failed; ``status`` maps directly to the HTTP response."""

    def __init__(self, message, status=502):
        self.status = status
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


def _runtime_python_version():
    path = os.environ.get('JAVSP_SAKURA_PYTHON') or sys.executable
    if not Path(path).is_absolute():
        raise MarketError('插件运行解释器路径无效', 422)
    if os.path.realpath(path) == os.path.realpath(sys.executable):
        return platform.python_version()
    try:
        result = subprocess.run(
            [path, '-I', '-c',
             'import platform; print(platform.python_version())'],
            capture_output=True, text=True, timeout=8, check=True)
    except (OSError, subprocess.SubprocessError) as exc:
        raise MarketError('无法确认插件运行解释器版本', 422) from exc
    return result.stdout.strip()


def _manifest_python_reasons(manifest):
    requirement = manifest.get('requires_python')
    if not requirement:
        return []
    try:
        specifier = SpecifierSet(requirement)
    except InvalidSpecifier as exc:
        raise MarketError('插件包 requires_python 声明无效', 422) from exc
    current = _runtime_python_version()
    if specifier.contains(current, prereleases=True):
        return []
    return [f'需要 Python {requirement}（当前 {current}）']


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
            raise MarketError('插件来源不在允许的官方/配置范围内')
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
                    raise MarketError('插件包文件数量超过上限', 422)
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
                        raise MarketError('插件包包含无效路径或加密文件', 422)
                    if name in names:
                        raise MarketError('插件包包含重复文件', 422)
                    names.add(name)
                    if info.is_dir():
                        continue
                    if stat.S_ISLNK(info.external_attr >> 16):
                        raise MarketError('插件包包含符号链接', 422)
                    if info.file_size > _MAX_FILE_SIZE:
                        raise MarketError('插件包单文件超过大小上限', 422)
                    total += info.file_size
                    if total > _MAX_UNCOMPRESSED:
                        raise MarketError('插件包解压后超过大小上限', 422)
                    files.append({'path': name, 'size': info.file_size})
                if 'manifest.json' not in names:
                    raise MarketError('插件包缺少 manifest.json', 422)
                manifest_info = archive.getinfo('manifest.json')
                if manifest_info.file_size > _MANIFEST_LIMIT:
                    raise MarketError('插件包 manifest.json 超过大小上限', 422)
                raw = archive.read('manifest.json')
                if len(raw) > _MANIFEST_LIMIT:
                    raise MarketError('插件包 manifest.json 超过大小上限', 422)
        except MarketError:
            raise
        except (OSError, RuntimeError, ValueError, zipfile.BadZipFile) as exc:
            raise MarketError('插件包不是有效的 ZIP', 422) from exc
        try:
            payload = json.loads(raw.decode('utf8'))
            manifest = Manifest.model_validate(payload)
        except (UnicodeDecodeError, ValueError, ValidationError) as exc:
            raise MarketError('插件包 manifest.json 无效', 422) from exc
        if manifest.plugin_id != plugin_id:
            raise MarketError('插件包 ID 与请求不一致', 422)
        if manifest.version != version:
            raise MarketError('插件包版本与请求不一致', 422)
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
            raise MarketError('插件市场中不存在该插件', 404)
        if entry['version'] != version:
            raise MarketError(f"插件市场仅提供最新版本 {entry['version']}", 409)
        compatibility = self._compatibility(entry)
        if not compatibility['ok']:
            raise MarketError('插件包不兼容：' + '；'.join(compatibility['reasons']), 422)
        self._checked_url(entry['download_url'])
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
                raise MarketError('插件包 SHA-256 校验失败', 502)
            manifest, files = self._inspect_package(part, plugin_id, version)
            if manifest['host_api_version'] != entry['host_api_version']:
                raise MarketError('插件包 Host API 版本与市场索引不一致', 422)
            reasons = _manifest_python_reasons(manifest)
            if reasons:
                raise MarketError('插件包不兼容：' + '；'.join(reasons), 422)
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
            'plugin_id': plugin_id,
            'version': version,
            'name': manifest['display_name'],
            'display_name': manifest['display_name'],
            'description': manifest.get('description') or entry['description'],
            'author': manifest.get('author') or entry['author'],
            'host_api_version': manifest['host_api_version'],
            'source': entry['source'],
            'compatibility': compatibility,
            'sha256': digest,
            'size': size,
            'files': files,
            'manifest': manifest,
            'warnings': [],
            'token': token,
            'expires_at': datetime.fromtimestamp(expires_at, timezone.utc).replace(
                microsecond=0).isoformat(),
        }

    def staged(self, token):
        if not isinstance(token, str) or not _TOKEN.fullmatch(token):
            raise MarketError('安装令牌无效', 404)
        stage = self.staging / token
        if stage.is_symlink() or not stage.is_dir():
            raise MarketError('安装包不存在或已过期', 404)
        try:
            metadata = json.loads((stage / 'preflight.json').read_text(encoding='utf8'))
        except (OSError, ValueError) as exc:
            raise MarketError('安装包暂存信息无效', 404) from exc
        try:
            expires_at = float(metadata.get('expires_at', 0))
        except (TypeError, ValueError):
            expires_at = 0
        if expires_at <= time.time():
            self.discard(token)
            raise MarketError('安装包已过期', 410)
        package = stage / 'package.zip'
        if package.is_symlink() or not package.is_file():
            raise MarketError('安装包不存在或已过期', 404)
        return package, metadata

    def discard(self, token):
        if isinstance(token, str) and _TOKEN.fullmatch(token):
            shutil.rmtree(self.staging / token, ignore_errors=True)


def configured_market(plugin_host):
    from . import storage

    return SakuraMarket(storage.DATA_DIR, plugin_host=plugin_host)
