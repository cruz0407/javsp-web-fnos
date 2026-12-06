"""Target-interpreter probing and compatibility checks for SakuraMedia plugins."""
from __future__ import annotations

from dataclasses import replace
import importlib.metadata
import os
from pathlib import Path
import sys

import pytest

from javsp_web import sakura_runtime
from javsp_web.sakura_contracts import Manifest


def runtime_for(version='3.10.21', machine='x86_64', platform='linux', python=None):
    major, minor = version.split('.')[:2]
    marker = {
        'implementation_name': 'cpython',
        'implementation_version': version,
        'os_name': 'posix' if platform == 'linux' else 'nt',
        'platform_machine': machine,
        'platform_release': 'test',
        'platform_system': 'Linux' if platform == 'linux' else 'Windows',
        'platform_version': 'test',
        'python_full_version': version,
        'platform_python_implementation': 'CPython',
        'python_version': f'{major}.{minor}',
        'sys_platform': platform,
        'extra': '',
    }
    return sakura_runtime.PluginRuntime(
        python=python or sys.executable, implementation='cpython', version=version,
        cache_tag=f'cpython-{major}{minor}',
        soabi=f'cpython-{major}{minor}-{machine}-linux-gnu',
        ext_suffix=f'.cpython-{major}{minor}-{machine}-linux-gnu.so',
        machine=machine, platform=platform, marker_environment=marker)


def manifest(**overrides):
    values = {'plugin_id': 'demo', 'display_name': 'Demo', 'version': '1.0',
              'host_api_version': 18}
    values.update(overrides)
    return Manifest(**values)


def payload(version='3.10.21'):
    major, minor = version.split('.')[:2]
    return {
        'python': sys.executable,
        'implementation': 'cpython',
        'version': version,
        'cache_tag': f'cpython-{major}{minor}',
        'soabi': f'cpython-{major}{minor}-x86_64-linux-gnu',
        'ext_suffix': f'.cpython-{major}{minor}-x86_64-linux-gnu.so',
        'machine': 'x86_64',
        'platform': 'linux',
        'marker_environment': runtime_for(version).marker_environment,
        'versions': {},
    }


def test_probe_reports_the_real_interpreter():
    runtime = sakura_runtime.probe_runtime(sys.executable)
    assert runtime.python == str(Path(sys.executable))
    assert runtime.version == '.'.join(map(str, sys.version_info[:3]))
    assert runtime.implementation == sys.implementation.name
    assert runtime.marker_environment['python_full_version'] == runtime.version
    assert runtime.marker_environment['sys_platform'] == sys.platform


def test_plugin_python_requires_an_absolute_existing_file(tmp_path, monkeypatch):
    monkeypatch.setenv('JAVSP_SAKURA_PYTHON', sys.executable)
    assert sakura_runtime.plugin_python() == str(Path(sys.executable))

    monkeypatch.setenv('JAVSP_SAKURA_PYTHON', 'python3.10')
    with pytest.raises(sakura_runtime.InterpreterError) as error:
        sakura_runtime.plugin_python()
    assert error.value.code == 'interpreter_missing'
    assert '绝对路径' in error.value.detail

    missing = tmp_path / 'missing-python'
    monkeypatch.setenv('JAVSP_SAKURA_PYTHON', str(missing))
    with pytest.raises(sakura_runtime.InterpreterError) as error:
        sakura_runtime.plugin_python()
    assert error.value.code == 'interpreter_missing'
    assert str(missing) in error.value.detail

    monkeypatch.setenv('JAVSP_SAKURA_PYTHON', str(tmp_path))
    with pytest.raises(sakura_runtime.InterpreterError) as error:
        sakura_runtime.plugin_python()
    assert error.value.code == 'interpreter_missing'


def test_dependency_versions_come_from_the_target_interpreter():
    runtime = sakura_runtime.probe_runtime(sys.executable)
    versions = sakura_runtime.dependency_versions(
        runtime, ['packaging', 'definitely-not-installed-package'])
    assert versions['packaging'] == importlib.metadata.version('packaging')
    assert versions['definitely-not-installed-package'] is None


def test_runtime_cache_is_keyed_by_interpreter_identity(tmp_path, monkeypatch):
    python = tmp_path / 'python'
    python.write_bytes(b'')
    calls = []
    original = sakura_runtime._invoke

    def invoke(path, dependencies=()):
        calls.append((path, tuple(dependencies)))
        return payload()

    sakura_runtime._CACHE.clear()
    monkeypatch.setattr(sakura_runtime, 'plugin_python', lambda: str(python))
    monkeypatch.setattr(sakura_runtime, '_invoke', invoke)
    try:
        first = sakura_runtime.plugin_runtime()
        second = sakura_runtime.plugin_runtime()
        assert first is second
        assert len(calls) == 1
        os.utime(python, ns=(1_000_000_000, 2_000_000_000))
        third = sakura_runtime.plugin_runtime()
        assert third is not first
        assert len(calls) == 2
    finally:
        monkeypatch.setattr(sakura_runtime, '_invoke', original)
        sakura_runtime._CACHE.clear()


def test_multi_arch_native_builds_accept_any_matching_target():
    names = ['demo.cpython-310-aarch64-linux-gnu.so',
             'demo.cpython-310-x86_64-linux-gnu.so']
    for machine in ('x86_64', 'aarch64'):
        ok, reasons, codes = sakura_runtime.compatibility(
            manifest(requires_python='>=3.10,<3.11'),
            runtime_for(machine=machine), names)
        assert ok is True, (machine, reasons, codes)


def test_architecture_and_abi_failures_are_separate():
    ok, reasons, codes = sakura_runtime.compatibility(
        manifest(requires_python='>=3.10,<3.11'), runtime_for(machine='x86_64'),
        ['demo.cpython-310-aarch64-linux-gnu.so'])
    assert ok is False
    assert codes == ['arch_incompatible']
    assert 'aarch64' in reasons[0] and 'x86_64' in reasons[0]

    ok, reasons, codes = sakura_runtime.compatibility(
        manifest(), runtime_for(version='3.12.10', machine='x86_64'),
        ['demo.cpython-310-x86_64-linux-gnu.so'])
    assert ok is False
    assert codes == ['abi_incompatible']
    assert 'cp310' in reasons[0] and 'cp312' in reasons[0]


def test_dependency_markers_use_the_target_environment(monkeypatch):
    monkeypatch.setattr(sakura_runtime, 'dependency_versions',
                        lambda runtime, names: {name: None for name in names})
    dependency = 'packaging>=26; python_version < "3.11"'

    ok, reasons, codes = sakura_runtime.compatibility(
        manifest(dependencies=[dependency]), runtime_for('3.10.21'))
    assert ok is False
    assert codes == ['dependency_missing']
    assert '缺少依赖' in reasons[0]

    ok, reasons, codes = sakura_runtime.compatibility(
        manifest(dependencies=[dependency]), runtime_for('3.12.10'))
    assert ok is True, (reasons, codes)


def test_linux_wheel_tags_follow_the_target_platform():
    wheels = [
        'dep-1.0-cp310-cp310-manylinux_2_17_aarch64.manylinux2014_aarch64.whl',
        'dep-1.0-cp310-cp310-manylinux_2_17_x86_64.manylinux2014_x86_64.whl',
    ]
    ok, _reasons, _codes = sakura_runtime.compatibility(
        manifest(), runtime_for(machine='x86_64'), wheels)
    assert ok is True
    ok, reasons, codes = sakura_runtime.compatibility(
        manifest(), runtime_for(machine='x86_64'), wheels[:1])
    assert ok is False
    assert codes == ['arch_incompatible']
    assert 'aarch64' in reasons[0]


def test_real_python310_probe_when_available():
    python = os.environ.get('JAVSP_TEST_PYTHON310')
    if not python or not Path(python).is_file():
        pytest.skip('set JAVSP_TEST_PYTHON310 to an isolated CPython 3.10')
    runtime = sakura_runtime.probe_runtime(python)
    assert runtime.version.startswith('3.10.')
    assert runtime.abi == 'cp310'
    linux = replace(runtime, platform='linux', machine='x86_64',
                    marker_environment={**runtime.marker_environment,
                                        'sys_platform': 'linux',
                                        'platform_machine': 'x86_64'})
    ok, reasons, codes = sakura_runtime.compatibility(
        manifest(requires_python='>=3.10,<3.11'), linux,
        ['demo.cpython-310-aarch64-linux-gnu.so',
         'demo.cpython-310-x86_64-linux-gnu.so'])
    assert ok is True, (reasons, codes)
