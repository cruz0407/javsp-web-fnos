"""Crawler names and filesystem discovery shared by the core and Web workers."""
import importlib
import importlib.util
import json
import os
import re
import sys
from pathlib import Path


RETIRED_CRAWLERS = {
    'javbus': 'jabusfix',
    'javdb': 'javdbfix',
    'airav': 'airavfix',
    'jav321': 'jav321fix',
}
OPTIONAL_FIX_CRAWLERS = frozenset({'airavfix', 'javlibfix', 'missavfix'})
_SUPPORT_MODULES = {'base', 'exceptions', 'health', 'mirrors', 'parsing', 'proxyfree', 'translate'}
_BUILT_IN_DIR = Path(__file__).resolve().parent / 'web'


def built_in_paths(directory=_BUILT_IN_DIR):
    return {
        path.stem: path for path in sorted(directory.glob('*.py'))
        if re.fullmatch(r'[a-z][a-z0-9_]*', path.stem) and path.is_file()
        and path.stem not in RETIRED_CRAWLERS and path.stem not in _SUPPORT_MODULES
    }


def custom_paths(directory):
    if directory is None:
        return {}
    root = directory.resolve()
    return {
        path.stem: path for path in sorted(root.glob('*.py'))
        if re.fullmatch(r'[a-z][a-z0-9_]*', path.stem) and path.is_file()
        and path.stem not in RETIRED_CRAWLERS and path.resolve().parent == root
    }


def custom_directory():
    value = os.environ.get('JAVSP_WEB_CUSTOM_CRAWLERS_DIR')
    return Path(value) if value else None


def crawler_site(name):
    return 'javlib' if name == 'javlibfix' else name


def source_choices():
    """Same-name version choices passed from the Web process, if any."""
    try:
        value = json.loads(os.environ.get('JAVSP_WEB_SOURCE_CHOICES', '{}'))
    except (TypeError, ValueError):
        return {}
    if not isinstance(value, dict):
        return {}
    return {str(name): str(choice) for name, choice in value.items()
            if choice in {'built_in', 'custom'}}


def crawler_module_name(name, custom):
    """sys.modules key for a configured crawler, matching the resolved version."""
    if source_choices().get(name) == 'built_in' or name not in custom:
        return 'javsp.web.' + name
    return name


def _available(name, built_ins, custom, disabled, choices):
    choice = choices.get(name)
    if choice == 'built_in':
        return name in built_ins and name not in disabled
    if choice == 'custom':
        return name in custom
    return name in custom or (name in built_ins and name not in disabled)


def migrate_selection(selection, built_ins, custom, disabled, choices=None):
    """Replace retired names in place in the order, leaving the input untouched."""
    choices = source_choices() if choices is None else choices
    result = {}
    warnings = set()
    for group, names in selection.items():
        if not isinstance(names, list):
            result[group] = names
            continue
        selected = []
        seen = set()
        sites = {}
        for name in names:
            if not isinstance(name, str):
                selected.append(name)  # Leave malformed entries to config validation.
                continue
            name = name.strip()
            replacement = RETIRED_CRAWLERS.get(name)
            if replacement is not None:
                if not _available(replacement, built_ins, custom, disabled, choices):
                    warnings.add(f'爬虫 {name} 已退役，替代来源 {replacement} 不可用，已跳过。')
                    continue
                name = replacement
            if name in seen or not _available(name, built_ins, custom, disabled, choices):
                continue
            site = crawler_site(name)
            if site in sites:
                warnings.add(f'爬虫 {name} 与 {sites[site]} 使用同一站点，已保留排序靠前的 {sites[site]}。')
                continue
            sites[site] = name
            selected.append(name)
            seen.add(name)
        result[group] = selected
    return result, sorted(warnings)


def _drop_bytecode(path):
    # A source cache is keyed on the source mtime and size, the same pair a
    # time-preserving rewrite keeps; reloading must not replay stale bytecode.
    try:
        import importlib.util

        Path(importlib.util.cache_from_source(str(path))).unlink()
    except (OSError, NotImplementedError, ValueError):
        pass


def _file_stamp(path):
    # mtime and size alone miss a staged file renamed over the target with the
    # old mtime restored; inode and change time identify that rewrite.
    try:
        info = path.stat()
    except OSError:
        return None
    return (info.st_dev, info.st_ino, info.st_mtime_ns, info.st_ctime_ns, info.st_size)


def load_crawler(name, custom_path=None):
    if name in RETIRED_CRAWLERS:
        raise ValueError(f'爬虫 {name} 已退役')
    choice = source_choices().get(name)
    if choice == 'built_in':
        custom_path = None
    elif choice == 'custom' and custom_path is None:
        raise ModuleNotFoundError(f'爬虫 {name} 已选择自定义版本，但文件缺失')
    if custom_path is None:
        module = importlib.import_module('javsp.web.' + name)
    else:
        # A custom file can have the same name as a bundled or installed module.
        custom_path = Path(custom_path)
        directory = str(custom_path.parent)
        if directory not in sys.path:
            sys.path.insert(0, directory)
        module = sys.modules.get(name)
        stamp = _file_stamp(custom_path)
        if getattr(module, '__file__', None) != str(custom_path) or getattr(module, '__javsp_stamp__', None) != stamp:
            if module is not None and getattr(module, '__file__', None) == str(custom_path):
                del sys.modules[name]
            _drop_bytecode(custom_path)
            spec = importlib.util.spec_from_file_location(name, custom_path)
            module = importlib.util.module_from_spec(spec)
            sys.modules[name] = module
            try:
                spec.loader.exec_module(module)
            except BaseException:
                del sys.modules[name]
                raise
            module.__javsp_stamp__ = stamp
    if not callable(getattr(module, 'parse_data', None)):
        raise ValueError(f'爬虫 {name} 缺少 parse_data(movie) 入口')
    return module
