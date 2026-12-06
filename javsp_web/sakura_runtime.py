"""Resolve the interpreter that actually runs SakuraMedia plugins.

The ZIP preflight, market preflight, confirmation step and plugin host all
share one source of truth: ``JAVSP_SAKURA_PYTHON`` when it is set, otherwise the
main service interpreter.  A short isolated probe reports the implementation,
version, ABI, machine and PEP 508 marker environment without importing plugin
code.  Compatibility checks compare the package manifest and native extension
names against that target interpreter, never against the main process.
"""
from __future__ import annotations

from dataclasses import dataclass
import json
import logging
import os
from pathlib import Path, PurePosixPath
import re
import stat
import subprocess
import sys
from threading import RLock

from packaging.requirements import InvalidRequirement, Requirement
from packaging.specifiers import InvalidSpecifier, SpecifierSet

from .sakura_contracts import HOST_API_VERSION

logger = logging.getLogger(__name__)

PROBE_TIMEOUT = 10.0
_CACHE_LIMIT = 8
_MARKER = '__JAVSP_SAKURA_RUNTIME__'
_PROBE = r'''
import json
import os
import platform
import sys
import sysconfig


def _machine():
    value = platform.machine()
    if value:
        return value
    value = platform.uname().machine
    if value:
        return value
    value = sysconfig.get_platform()
    return value.rsplit('-', 1)[-1] if '-' in value else value


def _implementation_version():
    if sys.implementation.name == 'cpython':
        return platform.python_version()
    if sys.implementation.name == 'pypy':
        info = getattr(sys, 'pypy_version_info', None)
        if info is not None:
            return '%d.%d.%d' % (info[0], info[1], info[2])
    return platform.python_version()


def main():
    try:
        request = json.load(sys.stdin)
    except Exception:
        request = {}
    if not isinstance(request, dict):
        request = {}
    full = platform.python_version()
    marker = {
        'implementation_name': sys.implementation.name,
        'implementation_version': _implementation_version(),
        'os_name': os.name,
        'platform_machine': _machine(),
        'platform_release': platform.release(),
        'platform_system': platform.system(),
        'platform_version': platform.version(),
        'python_full_version': full,
        'platform_python_implementation': platform.python_implementation(),
        'python_version': '%d.%d' % (sys.version_info[0], sys.version_info[1]),
        'sys_platform': sys.platform,
        'extra': '',
    }
    versions = {}
    dependencies = request.get('dependencies') or []
    if dependencies:
        from importlib import metadata
        for name in dependencies:
            try:
                versions[str(name)] = metadata.version(str(name))
            except metadata.PackageNotFoundError:
                versions[str(name)] = None
            except Exception:
                versions[str(name)] = None
    print('__MARKER__' + json.dumps({
        'python': sys.executable,
        'implementation': sys.implementation.name,
        'version': full,
        'cache_tag': getattr(sys.implementation, 'cache_tag', '') or '',
        'soabi': sysconfig.get_config_var('SOABI') or '',
        'ext_suffix': sysconfig.get_config_var('EXT_SUFFIX') or '',
        'machine': _machine(),
        'platform': sys.platform,
        'marker_environment': marker,
        'versions': versions,
    }))


main()
'''.replace('__MARKER__', _MARKER)

_MACHINE_ALIASES = {
    'amd64': 'x86_64',
    'x64': 'x86_64',
    'x86_64': 'x86_64',
    'arm64': 'aarch64',
    'aarch64': 'aarch64',
    'i386': 'x86',
    'i686': 'x86',
    'x86': 'x86',
    'win32': 'x86',
    'win_amd64': 'x86_64',
}
_MACHINE_TOKEN = re.compile(
    r'aarch64|arm64|x86_64|amd64|win_amd64|i686|i386|armv7l|ppc64le|s390x|win32',
    re.IGNORECASE)
_SUPPORTED_MACHINES = frozenset({'x86_64', 'aarch64'})
_NATIVE_SUFFIX = re.compile(r'\.(?:so(?:\.\d+)*|pyd|dylib)$', re.IGNORECASE)
_EXTENSION_TAG = re.compile(
    r'^(?P<stem>.+)\.(?P<impl>cpython|cp)-?(?P<abi>\d{2,3})'
    r'(?:[-.](?P<platform>[A-Za-z0-9_.-]+))?$', re.IGNORECASE)
_WHEEL = re.compile(r'^(?P<stem>.+)\.whl$', re.IGNORECASE)
_VERSION = re.compile(r'^\d+\.\d+\.\d+')
_LOCK = RLock()
_CACHE = {}


class InterpreterError(RuntimeError):
    """The configured plugin interpreter is missing or cannot be probed."""

    def __init__(self, code, detail):
        self.code = code
        self.detail = detail
        super().__init__(detail)


class ManifestError(RuntimeError):
    """A compatibility declaration cannot be evaluated."""

    def __init__(self):
        self.code = 'manifest_invalid'
        self.detail = '插件 manifest 兼容性声明无效'
        super().__init__(self.detail)


@dataclass(frozen=True)
class PluginRuntime:
    python: str
    implementation: str
    version: str
    cache_tag: str
    soabi: str
    ext_suffix: str
    machine: str
    platform: str
    marker_environment: dict

    @property
    def short_version(self):
        value = self.marker_environment.get('python_version', '')
        if re.fullmatch(r'\d+\.\d+', value):
            return value
        return '.'.join(self.version.split('.')[:2])

    @property
    def abi(self):
        return 'cp' + self.short_version.replace('.', '')

    @property
    def target_machine(self):
        return normalize_machine(self.machine)


def normalize_machine(value):
    value = (value or '').strip().lower()
    return _MACHINE_ALIASES.get(value, value)


def machine_token(value):
    match = _MACHINE_TOKEN.search(value or '')
    return normalize_machine(match.group(0)) if match else None


def _checked_path(value, source):
    path = Path(value)
    if not path.is_absolute():
        raise InterpreterError('interpreter_missing', f'{source} 必须是绝对路径：{value}')
    try:
        info = path.stat()
    except FileNotFoundError as exc:
        raise InterpreterError('interpreter_missing', f'{source} 指向的解释器不存在：{value}') from exc
    except OSError as exc:
        raise InterpreterError('interpreter_unavailable', f'无法读取{source}解释器 {value}：{exc.strerror or exc}') from exc
    if not stat.S_ISREG(info.st_mode):
        raise InterpreterError('interpreter_missing', f'{source} 指向的解释器不是文件：{value}')
    if os.name != 'nt' and not os.access(path, os.X_OK):
        raise InterpreterError('interpreter_unavailable', f'{source} 解释器不可执行：{value}')
    return str(path)


def plugin_python():
    """Return the trusted interpreter path used by plugin workers."""
    configured = os.environ.get('JAVSP_SAKURA_PYTHON')
    if configured is not None:
        value = configured.strip()
        if not value:
            raise InterpreterError('interpreter_missing', 'JAVSP_SAKURA_PYTHON 不能为空')
        return _checked_path(value, 'JAVSP_SAKURA_PYTHON')
    return _checked_path(sys.executable, '主服务')


def worker_environment(python):
    """Minimal environment for the probe and the plugin worker subprocess."""
    env = {'PATH': '', 'LANG': 'C.UTF-8'}
    if sys.platform == 'linux':
        env['SSL_CERT_FILE'] = '/etc/ssl/certs/ca-certificates.crt'
        if os.path.realpath(str(python)) != os.path.realpath(sys.executable):
            env['LD_LIBRARY_PATH'] = str(Path(python).parent.parent / 'lib')
    elif os.name == 'nt':
        for key in ('SystemRoot', 'PROCESSOR_ARCHITECTURE', 'PROCESSOR_ARCHITEW6432'):
            if key in os.environ:
                env[key] = os.environ[key]
    return env


def _identity(path):
    try:
        info = os.stat(path)
    except OSError as exc:
        raise InterpreterError('interpreter_missing', f'插件解释器不存在：{path}') from exc
    return os.path.normcase(os.path.realpath(path)), info.st_mtime_ns, info.st_size


def _invoke(python, dependencies=()):
    try:
        completed = subprocess.run(
            [python, '-I', '-B', '-X', 'utf8', '-c', _PROBE],
            input=json.dumps({'dependencies': list(dependencies)}).encode('utf8'),
            stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            timeout=PROBE_TIMEOUT, env=worker_environment(python))
    except subprocess.TimeoutExpired as exc:
        raise InterpreterError('interpreter_unavailable',
                               f'插件解释器探测超时：{python}') from exc
    except FileNotFoundError as exc:
        raise InterpreterError('interpreter_missing',
                               f'插件解释器不存在：{python}') from exc
    except PermissionError as exc:
        raise InterpreterError('interpreter_unavailable',
                               f'插件解释器不可执行：{python}') from exc
    except OSError as exc:
        raise InterpreterError('interpreter_unavailable',
                               f'无法启动插件解释器 {python}：{exc.strerror or exc}') from exc
    if completed.returncode:
        logger.warning('SakuraMedia 解释器探测失败 %s（退出码 %s）：%s', python,
                       completed.returncode, completed.stderr.decode('utf8', 'replace')[-500:])
        raise InterpreterError('interpreter_unavailable',
                               f'插件解释器启动失败（退出码 {completed.returncode}）：{python}')
    text = completed.stdout.decode('utf8', 'replace')
    payload = None
    for line in reversed(text.splitlines()):
        if line.startswith(_MARKER):
            try:
                payload = json.loads(line[len(_MARKER):])
            except ValueError:
                payload = None
            break
    if not isinstance(payload, dict):
        logger.warning('SakuraMedia 解释器探测输出无效 %s', python)
        raise InterpreterError('interpreter_unavailable',
                               f'插件解释器未返回有效信息：{python}')
    return payload


def _parse_runtime(python, payload):
    def text(name):
        value = payload.get(name)
        if not isinstance(value, str) or not value:
            raise InterpreterError('interpreter_unavailable',
                                   f'插件解释器未返回有效的 {name}：{python}')
        return value

    version = text('version')
    if not _VERSION.match(version):
        raise InterpreterError('interpreter_unavailable',
                               f'插件解释器版本无效：{version}')
    marker = payload.get('marker_environment')
    if (not isinstance(marker, dict) or not marker
            or any(not isinstance(key, str) or not isinstance(value, str)
                   for key, value in marker.items())):
        raise InterpreterError('interpreter_unavailable',
                               f'插件解释器未返回有效的环境标记：{python}')
    return PluginRuntime(
        python=python,
        implementation=text('implementation'),
        version=version,
        cache_tag=payload.get('cache_tag') if isinstance(payload.get('cache_tag'), str) else '',
        soabi=payload.get('soabi') if isinstance(payload.get('soabi'), str) else '',
        ext_suffix=payload.get('ext_suffix') if isinstance(payload.get('ext_suffix'), str) else '',
        machine=text('machine'),
        platform=text('platform'),
        marker_environment=marker,
    )


def probe_runtime(python):
    """Probe an interpreter without using or filling the cache."""
    path = _checked_path(str(python), '插件')
    return _parse_runtime(path, _invoke(path))


def plugin_runtime():
    """Return the target runtime, cached by interpreter identity."""
    python = plugin_python()
    key = _identity(python)
    with _LOCK:
        cached = _CACHE.get(key)
        if cached is not None:
            return cached
    runtime = _parse_runtime(python, _invoke(python))
    with _LOCK:
        _CACHE[key] = runtime
        while len(_CACHE) > _CACHE_LIMIT:
            _CACHE.pop(next(iter(_CACHE)))
    return runtime


def dependency_versions(runtime, names):
    """Read distribution versions from the target interpreter, without installing."""
    unique = list(dict.fromkeys(str(name) for name in names))
    if not unique:
        return {}
    payload = _invoke(runtime.python, unique)
    versions = payload.get('versions')
    if not isinstance(versions, dict):
        raise InterpreterError('interpreter_unavailable',
                               f'插件解释器未返回依赖信息：{runtime.python}')
    return {name: value if isinstance(value, str) else None
            for name, value in versions.items() if name in unique}


def system_reason(runtime):
    if runtime.platform != 'linux':
        return f'当前插件解释器系统不支持插件隔离（仅支持 Linux）：{runtime.platform}'
    if runtime.target_machine not in _SUPPORTED_MACHINES:
        return f'当前插件解释器 CPU 架构不支持插件隔离：{runtime.machine}'
    return None


def _wheel_tags(name):
    match = _WHEEL.match(name)
    if not match:
        return None
    parts = match.group('stem').split('-')
    if len(parts) < 5:
        return None
    return parts[0], parts[-3].split('.'), parts[-2].split('.'), parts[-1].split('.')


def _python_tag_ok(tags, runtime):
    major, minor = (int(part) for part in runtime.short_version.split('.'))
    for tag in tags:
        value = tag.lower()
        match = re.fullmatch(r'cp(\d)(\d+)', value)
        if match and (int(match.group(1)), int(match.group(2))) == (major, minor):
            return True
        match = re.fullmatch(r'py(\d)(\d*)', value)
        if match:
            tag_major, tag_minor = int(match.group(1)), int(match.group(2) or 0)
            if tag_major == major and (tag_minor == 0 or tag_minor <= minor):
                return True
    return False


def _abi_tag_ok(tags, runtime):
    for tag in tags:
        value = tag.lower()
        if value in ('none', 'abi3'):
            return True
        match = re.fullmatch(r'cp(\d+)', value)
        if match and match.group(1) == runtime.short_version.replace('.', ''):
            return True
    return False


def _runtime_os(platform):
    return ('linux' if platform.startswith('linux')
            else 'windows' if platform in ('win32', 'cygwin')
            else 'darwin' if platform == 'darwin' else platform)


def _platform_os(value):
    value = (value or '').lower()
    if value.startswith(('manylinux', 'musllinux', 'linux')):
        return 'linux'
    if value.startswith('win'):
        return 'windows'
    if value.startswith('macosx'):
        return 'darwin'
    return None


def _platform_tag_ok(tags, runtime):
    target_os = _runtime_os(runtime.platform)
    target_machine = runtime.target_machine
    for tag in tags:
        value = tag.lower()
        if value == 'any':
            return True
        tag_os = _platform_os(value)
        if tag_os is not None and tag_os != target_os:
            continue
        token = machine_token(value)
        if token is None or token == target_machine:
            return True
    return False


def _native_groups(paths):
    groups = {}
    for raw in paths:
        path = PurePosixPath(str(raw).replace('\\', '/'))
        name = path.name
        if name.lower().endswith('.whl'):
            tags = _wheel_tags(name)
            if tags is None:
                continue
            dist, python_tags, abi_tags, platform_tags = tags
            groups.setdefault(('wheel', str(path.parent), dist.lower()), []).append({
                'name': str(path), 'wheel': True,
                'python_ok': None, 'abi_ok': None, 'platform_ok': None,
                'python_tags': python_tags, 'abi_tags': abi_tags,
                'platform_tags': platform_tags,
            })
            continue
        if not _NATIVE_SUFFIX.search(name):
            continue
        stem = _NATIVE_SUFFIX.sub('', name)
        match = _EXTENSION_TAG.match(stem)
        if match is None:
            continue
        groups.setdefault(('extension', str(path.parent), match.group('stem').casefold()), []).append({
            'name': str(path), 'wheel': False, 'abi': int(match.group('abi')),
            'platform': match.group('platform') or '',
        })
    return groups


def native_reasons(paths, runtime):
    """Return ABI and architecture failures for grouped native builds.

    Packages may ship one build per target (the market packages ship both
    ``cpython-310-aarch64`` and ``cpython-310-x86_64``).  A group is compatible
    when at least one build matches the target ABI and machine; a group with no
    matching build fails.
    """
    abi_reasons = []
    arch_reasons = []
    groups = _native_groups(paths)
    for key in sorted(groups):
        variants = groups[key]
        if variants[0]['wheel']:
            for variant in variants:
                variant['python_ok'] = _python_tag_ok(variant['python_tags'], runtime)
                variant['abi_ok'] = _abi_tag_ok(variant['abi_tags'], runtime)
                variant['platform_ok'] = _platform_tag_ok(variant['platform_tags'], runtime)
            matching = [item for item in variants
                        if item['python_ok'] and item['abi_ok'] and item['platform_ok']]
            abi_ok = any(item['python_ok'] and item['abi_ok'] for item in variants)
            python_tags = sorted({tag for item in variants for tag in item['python_tags']})
            platforms = sorted({tag for item in variants for tag in item['platform_tags']})
            if matching:
                continue
            sample = variants[0]['name']
            if not abi_ok:
                abi_reasons.append(
                    f'插件 wheel 缺少 CPython {runtime.short_version} ABI 兼容的构建：'
                    f'{sample}（需要 {runtime.abi}，包内 {"、".join(python_tags)}）')
            else:
                arch_reasons.append(
                    f'插件 wheel 缺少与当前平台/架构匹配的构建：{sample}'
                    f'（需要 {runtime.platform}/{runtime.target_machine}，'
                    f'包内 {"、".join(platforms)}）')
            continue
        target_os = _runtime_os(runtime.platform)
        for variant in variants:
            variant['abi_ok'] = variant['abi'] == int(runtime.short_version.replace('.', ''))
            token = machine_token(variant['platform'])
            variant['arch_ok'] = token is None or token == runtime.target_machine
            variant['os_ok'] = _platform_os(variant['platform']) in (None, target_os)
        if any(item['abi_ok'] and item['arch_ok'] and item['os_ok'] for item in variants):
            continue
        sample = variants[0]['name']
        stem = key[2]
        abis = sorted({f'cp{item["abi"]}' for item in variants})
        platforms = sorted({item['platform'] or 'unknown' for item in variants})
        if not any(item['abi_ok'] for item in variants):
            abi_reasons.append(
                f'插件原生扩展 {stem} 缺少 CPython {runtime.short_version} ABI 兼容的构建：'
                f'{sample}（需要 {runtime.abi}，包内 {"、".join(abis)}）')
        else:
            arch_reasons.append(
                f'插件原生扩展 {stem} 缺少与当前平台/架构匹配的构建：{sample}'
                f'（需要 {runtime.platform}/{runtime.target_machine}，'
                f'包内 {"、".join(platforms)}）')
    return abi_reasons, arch_reasons


def compatibility(manifest, runtime, paths=()):
    """Compare a manifest and package file names with the target runtime."""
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
        except (InvalidSpecifier, ValueError) as exc:
            raise ManifestError() from exc
        if not versions.contains(runtime.version, prereleases=True):
            fail('python_version',
                 f'需要 Python {manifest.requires_python}，插件解释器为 {runtime.version}')
    system = system_reason(runtime)
    if system:
        fail('system_unsupported', system)

    checks = []
    for dependency in manifest.dependencies:
        try:
            requirement = Requirement(dependency)
        except (InvalidRequirement, ValueError) as exc:
            raise ManifestError() from exc
        try:
            applies = (requirement.marker is None
                       or requirement.marker.evaluate(environment=runtime.marker_environment))
        except Exception as exc:  # marker lookup depends on the target environment
            raise ManifestError() from exc
        if not applies:
            continue
        if requirement.url or requirement.extras:
            fail('dependency_unsupported', f'依赖声明暂不支持 URL 或 extras：{dependency}')
            continue
        checks.append(requirement)
    if checks:
        versions = dependency_versions(runtime, [item.name for item in checks])
        for requirement in checks:
            installed = versions.get(requirement.name)
            if installed is None:
                fail('dependency_missing', f'缺少依赖：{requirement}')
                continue
            try:
                satisfied = requirement.specifier.contains(installed, prereleases=True)
            except ValueError:
                satisfied = False
            if not satisfied:
                fail('dependency_missing',
                     f'依赖版本不满足：{requirement}（已安装 {installed}）')

    abi_reasons, arch_reasons = native_reasons(paths, runtime)
    for reason in abi_reasons:
        fail('abi_incompatible', reason)
    for reason in arch_reasons:
        fail('arch_incompatible', reason)
    return not codes, reasons, list(dict.fromkeys(codes))
