"""Crawler names and filesystem discovery shared by the core and Web workers."""
import importlib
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
OPTIONAL_FIX_CRAWLERS = frozenset({'airavfix', 'javlibfix'})
_SUPPORT_MODULES = {'base', 'exceptions', 'proxyfree', 'translate'}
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


def migrate_selection(selection, built_ins, custom, disabled):
    """Replace retired names in place in the order, leaving the input untouched."""
    valid = (built_ins.keys() - disabled) | custom.keys()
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
                if replacement not in valid:
                    warnings.add(f'爬虫 {name} 已退役，替代来源 {replacement} 不可用，已跳过。')
                    continue
                name = replacement
            if name in seen or (name in disabled and name not in custom):
                continue
            site = crawler_site(name)
            if name in valid and site in sites:
                warnings.add(f'爬虫 {name} 与 {sites[site]} 使用同一站点，已保留排序靠前的 {sites[site]}。')
                continue
            if name in valid:
                sites[site] = name
            selected.append(name)
            seen.add(name)
        result[group] = selected
    return result, sorted(warnings)


def load_crawler(name, custom_path=None):
    if name in RETIRED_CRAWLERS:
        raise ValueError(f'爬虫 {name} 已退役')
    if custom_path is None:
        module = importlib.import_module('javsp.web.' + name)
    else:
        # A custom file can have the same name as a bundled or installed module.
        directory = str(custom_path.parent)
        if directory not in sys.path:
            sys.path.insert(0, directory)
        module = sys.modules.get(name)
        if getattr(module, '__file__', None) != str(custom_path):
            spec = importlib.util.spec_from_file_location(name, custom_path)
            module = importlib.util.module_from_spec(spec)
            sys.modules[name] = module
            try:
                spec.loader.exec_module(module)
            except BaseException:
                del sys.modules[name]
                raise
    if not callable(getattr(module, 'parse_data', None)):
        raise ValueError(f'爬虫 {name} 缺少 parse_data(movie) 入口')
    return module
