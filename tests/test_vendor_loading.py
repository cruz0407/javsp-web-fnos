"""Audit how the Web process loads the bundled JavSP core.

Route G (kernel loading) is test and audit only.  This file records which file
supplies each ``javsp.*`` module in a fresh interpreter, how many ``sys.path``
entries point at the vendor tree, which version wins for a same-name custom
crawler across a restart, which plugins are offered, and how the plugin worker
is isolated from the project paths.

Nothing here changes production code.  Failures name the source line that would
have to change, not a user-visible behaviour.
"""
from __future__ import annotations

import ast
import contextlib
import json
import os
import subprocess
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
VENDOR = ROOT / 'vendor' / 'JavSP'
WEB = ROOT / 'javsp_web'

# Audited at 8e8f31b: insertions of the bundled core into sys.path, as
# (insert calls, membership guards) per file.  ``artwork_validation.py`` is
# absent on purpose: it loads the same files with spec_from_file_location and
# never touches sys.path.  ``sakura_host.py`` is absent because its insertion
# runs inside the plugin worker subprocess.
PATH_INSERTION_INVENTORY = {
    'javsp_web/config_validation.py': (1, 1),
    'javsp_web/copy_translate.py': (1, 1),
    'javsp_web/cover_edit.py': (1, 1),
    'javsp_web/fanart_edit.py': (1, 1),
    'javsp_web/flaresolverr_api.py': (1, 1),
    'javsp_web/health_probe.py': (1, 1),
    'javsp_web/manual_browser_api.py': (1, 1),
    'javsp_web/source_health.py': (2, 2),
    'javsp_web/tasks.py': (1, 1),
    'vendor/JavSP/javsp/crawler_sources.py': (1, 1),
    'launcher.py': (1, 0),  # frozen entry runs once, before any javsp import
}

CORE_MODULES = [
    'javsp', 'javsp.config', 'javsp.datatype', 'javsp.poster_crop',
    'javsp.fanart_select', 'javsp.stills_select', 'javsp.artwork_validation',
    'javsp.sakura_artwork', 'javsp.crawler_sources', 'javsp.flaresolverr',
    'javsp.web.base', 'javsp.web.health', 'javsp.web.translate',
    'javsp.web.javlibfix',
]
WEB_MODULES = [
    'javsp_web.config_validation', 'javsp_web.copy_translate',
    'javsp_web.cover_edit', 'javsp_web.fanart_edit', 'javsp_web.source_health',
    'javsp_web.flaresolverr_api', 'javsp_web.manual_browser_api',
    'javsp_web.artwork_validation', 'javsp_web.sakura_host',
]


def _clean_env(**updates):
    env = {key: value for key, value in os.environ.items()
           if key not in {'PYTHONPATH', 'JAVSP_VENDOR_DIR', 'JAVSP_WEB_DATA_DIR'}}
    env.update(updates)
    return env


def _run_probe(code, spec, *, env=None, timeout=180, cwd=ROOT):
    completed = subprocess.run(
        [sys.executable, '-X', 'utf8', '-c', code],
        input=json.dumps(spec), capture_output=True, text=True,
        cwd=str(cwd), env=env or _clean_env(), timeout=timeout)
    assert completed.returncode == 0, completed.stdout + completed.stderr
    return json.loads(completed.stdout.strip().splitlines()[-1])


def _inside(path, root):
    if not path:
        return False
    try:
        real = os.path.normcase(os.path.realpath(path))
        base = os.path.normcase(os.path.realpath(root))
    except (OSError, ValueError):
        return False
    return real == base or real.startswith(base + os.sep)


def _is_sys_path(node):
    return (isinstance(node, ast.Attribute) and node.attr == 'path'
            and isinstance(node.value, ast.Name) and node.value.id == 'sys')


def _count_insertions(path: Path) -> tuple[int, int]:
    tree = ast.parse(path.read_text(encoding='utf-8'))
    inserts = [node for node in ast.walk(tree)
               if isinstance(node, ast.Call)
               and isinstance(node.func, ast.Attribute) and node.func.attr == 'insert'
               and _is_sys_path(node.func.value)]
    for node in inserts:
        index = node.args[0]
        assert isinstance(index, ast.Constant) and index.value == 0, ast.unparse(node)
    guards = 0
    for node in ast.walk(tree):
        if not isinstance(node, ast.If):
            continue
        if any(isinstance(compare, ast.Compare)
               and any(isinstance(op, ast.NotIn) for op in compare.ops)
               and compare.comparators and _is_sys_path(compare.comparators[0])
               for compare in ast.walk(node.test)):
            guards += 1
    return len(inserts), guards


@pytest.mark.parametrize('relative,expected', sorted(PATH_INSERTION_INVENTORY.items()))
def test_path_insertions_match_the_audited_inventory(relative, expected):
    count = _count_insertions(ROOT / relative)
    assert count == expected, (
        f'{relative} inserts the vendor path {count[0]} time(s) with {count[1]} '
        f'membership guard(s); audited {expected}. Update docs/superpowers/reports/'
        f'2026-12-13-integration/G.md and this inventory together.')


def test_repeated_web_insertions_keep_one_vendor_entry(monkeypatch):
    """Each entry point inserts at index 0 with a membership guard, so the
    first one adds the vendor entry and the rest add nothing.  The session may
    already hold that entry from another importer."""
    from javsp_web import config_validation, copy_translate, source_health, storage

    vendor = str(storage.VENDOR_DIR)
    before = [entry for entry in sys.path if entry and _inside(entry, vendor)]
    with contextlib.suppress(ValueError):
        config_validation.validate_config_data({})
    copy_translate._vendor_translate()
    source_health._health_rules()
    source_health._probe_deadline({'network': {'flaresolverr_enabled': True}}, 20)
    import javsp_web.cover_edit  # noqa: F401 - import-time insertion
    import javsp_web.fanart_edit  # noqa: F401 - import-time insertion
    import javsp_web.health_probe

    javsp_web.health_probe._ensure_vendor_path()
    entries = [entry for entry in sys.path if entry and _inside(entry, vendor)]
    assert len(entries) - len(before) in (0, 1)
    if len(entries) > len(before):
        assert entries[0] == vendor
    assert {os.path.normcase(entry) for entry in entries} <= (
        {os.path.normcase(entry) for entry in before} | {os.path.normcase(vendor)})
    # The vendored directory has no __init__.py: javsp is a PEP 420 namespace
    # package, so its __file__ is None and __path__ carries the single root.
    core = sys.modules['javsp']
    assert core.__file__ is None
    roots = {os.path.normcase(os.path.realpath(path)) for path in core.__path__}
    assert roots == {os.path.normcase(os.path.realpath(str(VENDOR / 'javsp')))}
    for name in ('javsp.config', 'javsp.poster_crop', 'javsp.fanart_select',
                 'javsp.web.translate', 'javsp.web.health', 'javsp.flaresolverr'):
        assert _inside(sys.modules[name].__file__, vendor), name


@pytest.mark.parametrize('relative', ['javsp_web/tasks.py'])
def test_task_worker_script_is_not_imported_with_the_web_process(relative):
    """tasks.py inserts the vendor path inside the scan function only; its
    module-level import list must not pull the core in at import time."""
    tree = ast.parse((ROOT / relative).read_text(encoding='utf-8'))
    module_level = [node for node in tree.body
                    if isinstance(node, (ast.Import, ast.ImportFrom))]
    assert not [node for node in module_level
                if 'javsp' in ast.unparse(node) and 'javsp_web' not in ast.unparse(node)]


_ORDER_PROBE = r'''
import json, os, sys
spec = json.load(sys.stdin)
sys.path.insert(0, spec['root'])
for name in spec['web_modules']:
    __import__(name)
core = {}
for name in spec['core_modules']:
    try:
        module = __import__(name, fromlist=['*'])
    except Exception as exc:
        core[name] = {'error': type(exc).__name__ + ': ' + str(exc)}
    else:
        core[name] = {
            'file': os.path.realpath(module.__file__) if module.__file__ else '',
            'path': sorted(os.path.realpath(entry) for entry in getattr(module, '__path__', ())),
        }
vendor_real = os.path.realpath(spec['vendor'])
entries = sorted({p for p in sys.path if p and os.path.realpath(p) == vendor_real})
web = {name: os.path.realpath(sys.modules[name].__file__) for name in spec['web_modules']}
print(json.dumps({'core': core, 'entries': entries, 'web': web,
                  'modules': sorted(n for n in sys.modules
                                    if n == 'javsp' or n.startswith('javsp.'))}))
'''


def test_swapping_the_import_order_does_not_change_the_core_copy():
    spec = {'root': str(ROOT), 'vendor': str(VENDOR),
            'core_modules': CORE_MODULES, 'web_modules': WEB_MODULES}
    forward = _run_probe(_ORDER_PROBE, spec)
    reversed_spec = dict(spec, web_modules=list(reversed(WEB_MODULES)))
    backward = _run_probe(_ORDER_PROBE, reversed_spec)

    for order in (forward, backward):
        for name, row in order['core'].items():
            assert 'error' not in row, (name, row)
            if name == 'javsp':
                assert row['file'] == ''
                assert row['path'] == [os.path.realpath(str(VENDOR / 'javsp'))]
                continue
            assert _inside(row['file'], VENDOR), (name, row['file'])
        assert order['entries'] == [os.path.realpath(str(VENDOR))]
        for name, path in order['web'].items():
            assert _inside(path, ROOT) and not _inside(path, VENDOR), (name, path)

    assert forward['core'] == backward['core']
    assert forward['web'] == backward['web']
    assert forward['modules'] == backward['modules']


_DECOY_PROBE = r'''
import json, os, sys
spec = json.load(sys.stdin)
sys.path.insert(0, spec['root'])
from javsp_web import config_validation
try:
    config_validation.validate_config_data({})
except ValueError:
    pass
sys.path.append(spec['decoy'])
import javsp
try:
    import javsp.decoy_only
    found = javsp.decoy_only.__file__
except ModuleNotFoundError:
    found = 'missing'
print(json.dumps({'paths': [os.path.realpath(p) for p in javsp.__path__],
                  'decoy': os.path.realpath(os.path.join(spec['decoy'], 'javsp')),
                  'found': found}))
'''


def test_another_javsp_directory_merges_into_the_namespace_core(tmp_path):
    """Recorded risk: with no __init__.py, a second ``javsp`` directory on
    sys.path joins the same namespace package, so submodules the vendor tree
    lacks resolve from that directory even though the vendor path is first.
    Pinning the core inside vendor_access.py is expected to remove this."""
    decoy = tmp_path / 'site'
    (decoy / 'javsp').mkdir(parents=True)
    (decoy / 'javsp' / 'decoy_only.py').write_text('VALUE = 1\n', encoding='utf-8')
    result = _run_probe(_DECOY_PROBE, {'root': str(ROOT), 'decoy': str(decoy)})
    assert _inside(result['paths'][0], VENDOR)
    assert result['decoy'] in result['paths']
    assert _inside(result['found'], decoy)


def test_artwork_validator_loads_independently_of_the_core_package(monkeypatch):
    """artwork_validation.py spec-loads the file under a private name: the Web
    module and the packaged core never share one module object."""
    from javsp_web import artwork_validation

    source = VENDOR / 'javsp' / 'artwork_validation.py'
    validate = artwork_validation.validate_image
    assert Path(validate.__code__.co_filename).resolve() == source.resolve()
    assert validate.__globals__['__name__'] == '_javsp_artwork_validation'
    assert artwork_validation.SakuraArtwork.__module__ == '_javsp_sakura_artwork'
    assert artwork_validation.SakuraArtwork.__init__.__code__.co_filename.endswith(
        str(Path('javsp') / 'sakura_artwork.py'))
    assert '_javsp_artwork_validation' not in sys.modules
    assert '_javsp_sakura_artwork' not in sys.modules

    monkeypatch.syspath_prepend(str(VENDOR))
    from javsp.artwork_validation import validate_image as core_validate

    assert core_validate is not validate
    assert Path(core_validate.__code__.co_filename).resolve() == source.resolve()


_WORKER_PROBE = r'''
import importlib.util, json, sys
sys.path.insert(0, sys.argv[1])
import sakura_worker
print(json.dumps({
    'isolated': bool(sys.flags.isolated),
    'worker': sakura_worker.__file__,
    'javsp': importlib.util.find_spec('javsp') is not None,
    'javsp_web': importlib.util.find_spec('javsp_web') is not None,
    'path': [entry for entry in sys.path if entry],
}))
'''


def test_plugin_worker_interpreter_is_isolated_from_project_paths():
    from javsp_web import sakura_host

    command = sakura_host._worker_command()
    assert command[1:5] == ['-I', '-B', '-X', 'utf8']
    assert command[5] == '-c' and 'import sakura_worker' in command[6]
    assert Path(command[-1]) == WEB

    completed = subprocess.run(
        [sys.executable, '-I', '-B', '-X', 'utf8', '-c', _WORKER_PROBE, str(WEB)],
        input='', capture_output=True, text=True, cwd=str(ROOT),
        env=_clean_env(JAVSP_VENDOR_DIR=str(VENDOR),
                       PYTHONPATH=os.pathsep.join((str(ROOT), str(VENDOR)))),
        timeout=120)
    assert completed.returncode == 0, completed.stderr
    result = json.loads(completed.stdout.strip().splitlines()[-1])
    assert result['isolated'] is True
    assert Path(result['worker']).resolve() == (WEB / 'sakura_worker.py').resolve()
    # -I drops cwd, PYTHONPATH and user site-packages: a plugin cannot reach
    # the core or the Web package even when the launcher has both on its path.
    assert result['javsp'] is False
    assert result['javsp_web'] is False
    # Only the worker's own package directory is added.
    assert Path(result['path'][0]).resolve() == WEB.resolve()
    project_entries = {os.path.normcase(os.path.realpath(entry)) for entry in result['path']}
    assert os.path.normcase(os.path.realpath(str(ROOT))) not in project_entries
    assert not [entry for entry in result['path'] if _inside(entry, VENDOR)]


def test_plugin_worker_refuses_to_start_when_frozen(monkeypatch):
    from javsp_web import sakura_host

    monkeypatch.setattr(sys, 'frozen', True, raising=False)
    with pytest.raises(sakura_host.PluginError) as error:
        sakura_host._worker_command()
    assert error.value.code == 'isolation_unavailable'


_RELATIVE_PROBE = r'''
import json, os, sys
spec = json.load(sys.stdin)
sys.path.insert(0, spec['root'])
from javsp_web import config_validation, storage
error = ''
try:
    config_validation.validate_config_data({})
except BaseException as exc:  # noqa: BLE001 - record the failure mode
    error = type(exc).__name__ + ': ' + str(exc)
vendor_value = str(storage.VENDOR_DIR)
entries = sorted({p for p in sys.path
                  if p and os.path.realpath(p) == os.path.realpath(vendor_value)})
try:
    import javsp.config
    file = os.path.realpath(javsp.config.__file__)
except ModuleNotFoundError:
    file = 'missing'
print(json.dumps({'vendor_value': vendor_value, 'entries': entries,
                  'file': file, 'error': error}))
'''


def test_relative_vendor_dir_makes_core_imports_cwd_dependent(tmp_path):
    """Recorded limitation: JAVSP_VENDOR_DIR is inserted verbatim, so a
    relative value leaves a cwd-relative sys.path entry.  The process started
    from the repository works; a restart from any other directory cannot load
    the core.  vendor_access.py is expected to normalise the value."""
    env = _clean_env(JAVSP_VENDOR_DIR='vendor/JavSP')
    here = _run_probe(_RELATIVE_PROBE, {'root': str(ROOT)}, env=env)
    assert here['vendor_value'] == str(Path('vendor') / 'JavSP')
    assert here['entries'] == [here['vendor_value']]
    assert _inside(here['file'], VENDOR)
    assert 'ModuleNotFoundError' not in here['error']

    elsewhere = _run_probe(_RELATIVE_PROBE, {'root': str(ROOT)}, env=env, cwd=tmp_path)
    assert elsewhere['vendor_value'] == str(Path('vendor') / 'JavSP')
    assert elsewhere['file'] == 'missing'
    # config_validation.py:170 evaluates `except ValidationError` while the
    # name is unbound when `from javsp.config import Cfg` failed, so the
    # intended ValueError is masked by UnboundLocalError.  Recorded in G.md for
    # route A; this test only pins that the core is unreachable from elsewhere.
    assert elsewhere['error'] != ''


_CRAWLER_NAME = 'auditfix'
_CRAWLER_SOURCE = 'def parse_data(movie):\n    movie.plot = "audit"\n'


def _write_crawler(directory: Path) -> Path:
    directory.mkdir(parents=True, exist_ok=True)
    path = directory / f'{_CRAWLER_NAME}.py'
    path.write_text(_CRAWLER_SOURCE, encoding='utf-8')
    return path


_DECIDE_PROBE = r'''
import json, sys
spec = json.load(sys.stdin)
sys.path.insert(0, spec['root'])
from javsp_web import storage
storage.save_same_name_choice(spec['name'],
                              {'choice': 'custom', 'explicit': True, 'origin': 'explicit'})
print(json.dumps({'file': str(storage.CRAWLER_SETTINGS_FILE),
                  'choices': storage.get_same_name_choices()}))
'''

_RESTART_PROBE = r'''
import json, sys
from pathlib import Path
spec = json.load(sys.stdin)
sys.path.insert(0, spec['root'])
from javsp_web import crawler_resolution, storage
sys.path.insert(0, spec['vendor'])
custom = Path(spec['custom'])
decision = storage.get_same_name_choices().get(spec['name'])
resolution = crawler_resolution.resolve_source(spec['name'], {}, {spec['name']: custom}, (), decision=decision)
module = crawler_resolution.load_effective_crawler(spec['name'], {}, {spec['name']: custom}, ())
loaded = {'file': module.__file__, 'name': module.__name__,
          'choice': getattr(module, '__javsp_source_choice__', '')}
custom.unlink()
missing = crawler_resolution.resolve_source(spec['name'], {}, {spec['name']: custom}, (), decision=decision)
error = ''
try:
    crawler_resolution.load_effective_crawler(spec['name'], {}, {spec['name']: custom}, ())
except crawler_resolution.CrawlerUnavailable as exc:
    error = str(exc)
print(json.dumps({
    'decision': decision,
    'resolution': {k: resolution[k] for k in ('choice', 'origin', 'explicit', 'available')},
    'loaded': loaded, 'path_head': sys.path[0],
    'missing': {k: missing[k] for k in ('choice', 'available')},
    'missing_reason': missing['reason'], 'error': error}))
'''


def test_explicit_custom_choice_survives_a_restart_and_never_falls_back(tmp_path):
    data = tmp_path / 'data'
    custom = _write_crawler(tmp_path / 'crawlers')
    env = _clean_env(JAVSP_WEB_DATA_DIR=str(data))
    decided = _run_probe(_DECIDE_PROBE, {'root': str(ROOT), 'name': _CRAWLER_NAME}, env=env)
    assert decided['choices'][_CRAWLER_NAME]['explicit'] is True
    assert Path(decided['file']).parent == data

    restarted = _run_probe(_RESTART_PROBE, {'root': str(ROOT), 'name': _CRAWLER_NAME,
                                            'custom': str(custom),
                                            'vendor': str(VENDOR)}, env=env)
    assert restarted['decision']['choice'] == 'custom'
    assert restarted['decision']['explicit'] is True
    assert restarted['resolution'] == {'choice': 'custom', 'origin': 'explicit',
                                       'explicit': True, 'available': True}
    assert restarted['loaded']['name'] == _CRAWLER_NAME
    assert Path(restarted['loaded']['file']).resolve() == custom.resolve()
    assert restarted['loaded']['choice'] == 'custom'
    # load_crawler registers a custom file under its bare name and prepends its
    # directory, not the vendor tree.
    assert Path(restarted['path_head']).resolve() == custom.parent.resolve()
    assert restarted['missing'] == {'choice': 'custom', 'available': False}
    assert '不存在' in restarted['missing_reason']
    assert '不存在' in restarted['error']


def test_public_images_filters_only_the_plugin_stage(tmp_path):
    from javsp_web.sakura_scrape import public_images

    stage = tmp_path / 'stage'
    (stage / 'nested').mkdir(parents=True)
    staged = stage / 'nested' / '0.jpg'
    staged.write_bytes(b'x')
    sibling = tmp_path / 'stage-copy' / '0.jpg'
    sibling.parent.mkdir()
    sibling.write_bytes(b'x')
    traversal = stage / '..' / 'private.jpg'

    values = ['https://cdn.example/0.jpg', str(staged), str(sibling), str(traversal)]
    assert public_images(values, stage) == ['https://cdn.example/0.jpg', str(sibling)]
    assert public_images(values, None) is values


def test_plugin_capabilities_come_from_saved_flags_and_fail_closed(tmp_path):
    from javsp_web.sakura_host import PluginError, SakuraHost

    config = tmp_path / 'sakura-plugins.json'
    config.write_text(json.dumps({
        'alpha': {'metadata': True, 'settings': {}},
        'beta': {'metadata': False, 'network': True},
    }), encoding='utf-8')
    assert SakuraHost(tmp_path).enabled('metadata') == ('alpha',)
    assert SakuraHost(tmp_path).enabled('ranking') == ()

    for payload in ('{', json.dumps({'alpha': {'metadata': 'yes'}}),
                    json.dumps({'alpha': {'metadata': True, 'unknown': True}})):
        config.write_text(payload, encoding='utf-8')
        assert SakuraHost(tmp_path).enabled('metadata') == ()
        with pytest.raises(PluginError) as error:
            SakuraHost(tmp_path).entries()
        assert error.value.code == 'settings_invalid'


def test_packaging_ships_the_vendor_core_and_every_crawler_module():
    from javsp_web import crawler_sources

    dockerfile = (ROOT / 'Dockerfile').read_text(encoding='utf-8')
    assert 'COPY vendor/JavSP ./vendor/JavSP' in dockerfile

    spec_text = (ROOT / 'JavSPWeb.spec').read_text(encoding='utf-8')
    assert spec_text.count('"vendor" / "JavSP"') >= 2  # datas destination + pathex
    tree = ast.parse(spec_text)
    analysis = next(node for node in ast.walk(tree)
                    if isinstance(node, ast.Call) and getattr(node.func, 'id', '') == 'Analysis')
    hidden = next([element.value for element in keyword.value.elts]
                  for keyword in analysis.keywords if keyword.arg == 'hiddenimports')
    crawlers = crawler_sources.built_in_paths(VENDOR / 'javsp' / 'web')
    missing = sorted(f'javsp.web.{name}' for name in crawlers
                     if f'javsp.web.{name}' not in hidden)
    # Crawlers are imported by name at runtime, so PyInstaller must be told.
    assert missing == []