"""One request per isolated interpreter. Only JSON crosses the host boundary."""
from dataclasses import dataclass
import importlib.metadata
import importlib.util
import json
import logging
import os
from pathlib import Path
import sys
from types import MappingProxyType, ModuleType

from packaging.requirements import Requirement
from packaging.specifiers import SpecifierSet
from pydantic import BaseModel, ValidationError

import sakura_contracts as api
from sakura_isolation import IsolationUnavailable, isolate

REPLY_LIMIT = 1024 * 1024


class Failure(Exception):
    pass


class Translations:
    def __init__(self, package):
        self.values = {}
        for locale in ('en', 'zh-CN'):
            path = package / 'i18n' / f'{locale}.json'
            if path.is_file() and path.stat().st_size <= 128 * 1024:
                try:
                    data = json.loads(path.read_bytes())
                    if isinstance(data, dict):
                        self.values.update(data)
                except (OSError, ValueError):
                    continue

    def t(self, key, default=None, **params):
        value = self.values.get(key, default if default is not None else key)
        if isinstance(value, dict):
            value = value.get('one' if params.get('count') == 1 else 'other')
        if not isinstance(value, str):
            value = default if default is not None else key
        return value.format(**params) if params else value


@dataclass(frozen=True)
class PluginContext:
    settings: MappingProxyType
    data_dir: Path
    i18n: Translations

    def get_task_logger(self, name):
        return logging.getLogger('sakura.plugin')

    def __getattr__(self, name):
        if name.startswith('_'):
            raise AttributeError(name)
        raise api.UnsupportedCapability


def expose_sdk():
    src = ModuleType('src')
    src.__path__ = []
    plugins = ModuleType('src.plugins')
    plugins.__path__ = []
    names = '''HOST_API_VERSION MIN_SUPPORTED_HOST_API_VERSION METADATA_SOURCE_EXTENSION_KEY
        RANKING_SOURCE_EXTENSION_KEY REVIEWS_EXTENSION_KEY STATS_SOURCE_EXTENSION_KEY
        PluginExtension PluginRegistration PluginMetadataActor PluginMovieMetadata
        PluginMetadataSource PluginActorRef PluginActorMovieQuery PluginActorMoviePage
        PluginRankingBoard PluginRankingSource PluginMovieReview PluginMovieReviewSource
        PluginMovieStatsSnapshot PluginMovieStatsSource PluginMovieStatsField'''
    for name in names.split():
        setattr(plugins, name, getattr(api, name))
    plugins.PluginContext = PluginContext
    scheduler = ModuleType('src.scheduler')
    scheduler.__path__ = []
    contracts = ModuleType('src.scheduler.contracts')
    contracts.JobDefinition = api.JobDefinition
    src.plugins = plugins
    src.scheduler = scheduler
    scheduler.contracts = contracts
    sys.modules.update({'src': src, 'src.plugins': plugins, 'src.scheduler': scheduler,
                        'src.scheduler.contracts': contracts})


def _dependencies(dependencies):
    for value in dependencies:
        try:
            requirement = Requirement(value)
        except ValueError as exc:
            raise Failure('manifest_invalid') from exc
        if requirement.marker and not requirement.marker.evaluate():
            continue
        if requirement.url or requirement.extras:
            raise Failure('dependency_unsupported')
        try:
            installed = importlib.metadata.version(requirement.name)
        except importlib.metadata.PackageNotFoundError as exc:
            raise Failure('dependency_missing') from exc
        if not requirement.specifier.contains(installed, prereleases=True):
            raise Failure('dependency_missing')


def _import_module(package, manifest):
    _dependencies(manifest['dependencies'])
    expose_sdk()
    # Only packages reached by their explicit manifest path are imported.
    module_name = manifest['plugin_id']
    spec = importlib.util.spec_from_file_location(module_name, package / '__init__.py',
                                                  submodule_search_locations=[str(package)])
    module = importlib.util.module_from_spec(spec)
    sys.modules[module_name] = module
    spec.loader.exec_module(module)
    return module


def _settings_model(module, manifest):
    if not manifest['settings_model']:
        return None
    model = getattr(module, manifest['settings_model'], None)
    if not isinstance(model, type) or not issubclass(model, BaseModel):
        raise Failure('settings_invalid')
    return model


def _settings_errors(exc):
    errors = []
    for item in exc.errors(include_url=False, include_input=False, include_context=False)[:20]:
        loc = [part if isinstance(part, (str, int)) else str(part) for part in item.get('loc', ())]
        errors.append({'loc': loc, 'type': str(item.get('type') or 'value_error'),
                       'msg': str(item.get('msg') or 'invalid value')})
    return errors


def _schema_contains_secret(node):
    if isinstance(node, dict):
        if node.get('format') == 'password' or node.get('writeOnly') is True:
            return True
        return any(_schema_contains_secret(value) for value in node.values())
    if isinstance(node, list):
        return any(_schema_contains_secret(value) for value in node)
    return False


def _scrub_schema(node):
    if isinstance(node, dict):
        if node.get('format') == 'password' or node.get('writeOnly') is True:
            node['x-sensitive'] = True
            node.pop('default', None)
            node.pop('examples', None)
        for value in node.values():
            _scrub_schema(value)
    elif isinstance(node, list):
        for value in node:
            _scrub_schema(value)


def _settings_contract(model):
    if model is None:
        return None, []
    schema = model.model_json_schema()
    _scrub_schema(schema)
    properties = schema.get('properties') or {}
    sensitive = []
    for name, value in properties.items():
        if _schema_contains_secret(value):
            value['x-sensitive'] = True
            value.pop('default', None)
            sensitive.append(name)
    return schema, sensitive


def _register(module, data, package, manifest, settings):
    model = _settings_model(module, manifest)
    if model is not None:
        try:
            settings = model.model_validate(settings).model_dump(by_alias=True)
        except ValidationError as exc:
            raise Failure('settings_invalid') from exc
    register = getattr(module, 'register', None)
    if not callable(register):
        raise Failure('registration_invalid')
    context = PluginContext(MappingProxyType(settings), data, Translations(package))
    try:
        registered = api.PluginRegistration.model_validate(register(context))
    except ValidationError as exc:
        raise Failure('registration_invalid') from exc
    if registered.host_api_version != api.HOST_API_VERSION:
        raise Failure('api_version')
    if registered.plugin_id != manifest['plugin_id'] or registered.version != manifest['version']:
        raise Failure('registration_invalid')
    return registered


def _load(package, data, manifest, settings):
    return _register(_import_module(package, manifest), data, package, manifest, settings)


def _boards(extensions):
    for extension in extensions:
        source = api.PluginRankingSource.model_validate(extension.data)
        for board in source.boards:
            if board.supported_periods_provider is None:
                periods = board.supported_periods
            elif board.supported_periods:
                raise Failure('registration_invalid')
            else:
                periods = board.supported_periods_provider()
            if (not isinstance(periods, (tuple, list)) or len(periods) > 100
                    or any(not isinstance(p, str) or not p or len(p) > 32 for p in periods)
                    or len(set(periods)) != len(periods)
                    or (board.default_period is not None and board.default_period not in periods)):
                raise Failure('registration_invalid')
            yield (source.source_key, board.key), (board, {
                'name': f'{source.name} · {board.name}', 'periods': list(periods) or [''],
                'default_period': board.default_period if board.default_period is not None else (periods[0] if periods else ''),
            })


def _numbers(values, limit):
    if not isinstance(values, (list, tuple)) or len(values) > limit or any(
            not isinstance(value, str) or len(value) > 255 for value in values):
        raise Failure('invalid_result')
    return values


def _actor_movies(callback, actor):
    identity = api.PluginActorRef.model_validate(actor)
    seen = set()
    numbers = []
    cursor = None
    for page_count in range(1, 9):
        used_cursor = cursor
        page = callback(api.PluginActorMovieQuery(actor=identity, cursor=cursor, mode='incremental'))
        if page is None:
            raise Failure('empty' if page_count == 1 else 'invalid_result')
        page = api.PluginActorMoviePage.model_validate(page)
        numbers.extend(_numbers(page.movie_numbers, 500))
        cursor = page.next_cursor if page.next_cursor and page.next_cursor.strip() else None
        if cursor is None:
            return {'numbers': numbers, 'pages': page_count, 'cursor': used_cursor}
        if cursor in seen:
            break
        seen.add(cursor)
    raise Failure('pagination_limit')


def _extensions(registration):
    metadata = None
    ranking_extensions = []
    unsupported = []
    for extension in registration.extensions:
        if extension.key == api.METADATA_SOURCE_EXTENSION_KEY:
            if metadata is not None:
                raise Failure('registration_invalid')
            metadata = api.PluginMetadataSource.model_validate(extension.data)
        elif extension.key == api.RANKING_SOURCE_EXTENSION_KEY:
            ranking_extensions.append(extension)
        else:
            unsupported.append(extension.key)
    return metadata, ranking_extensions, unsupported


def _summary(registration):
    metadata, ranking_extensions, unsupported = _extensions(registration)
    boards = {}
    for key, value in _boards(ranking_extensions):
        if key in boards or len(boards) >= 48:
            raise Failure('registration_invalid')
        boards[key] = value
    return {'version': registration.version,
            'python_version': '.'.join(map(str, sys.version_info[:3])),
            'metadata': metadata is not None,
            'actor_movies': metadata is not None and metadata.fetch_actor_movies is not None,
            'test_movie_number': registration.test_movie_number,
            'boards': [{'source': source, 'board': board, **info} for (source, board), (_, info) in boards.items()],
            'unsupported': unsupported, 'ignored_jobs': len(registration.jobs)}


def execute(request):
    package, data = Path(request['package']), Path(request['data'])
    manifest = request['manifest']
    if manifest['requires_python']:
        try:
            versions = SpecifierSet(manifest['requires_python'])
        except ValueError as exc:
            raise Failure('manifest_invalid') from exc
        if not versions.contains('.'.join(map(str, sys.version_info[:3])), prereleases=True):
            raise Failure('python_version')
    os.environ.update(HOME=str(data), TMPDIR=str(data), TEMP=str(data), TMP=str(data))
    isolate(package, data, request['network'])
    action = request['action']
    if action == 'prepare':
        module = _import_module(package, manifest)
        model = _settings_model(module, manifest)
        schema, sensitive = _settings_contract(model)
        errors = []
        if model is not None:
            try:
                model.model_validate(request['settings'])
            except ValidationError as exc:
                errors = _settings_errors(exc)
                for error in errors:
                    if any(str(part) in sensitive for part in error['loc']):
                        error['msg'] = '无效值'
        describe = None
        describe_error = None
        if not errors:
            try:
                describe = _summary(_register(module, data, package, manifest, request['settings']))
            except Failure as exc:
                describe_error = exc.args[0]
        return {'schema': schema, 'sensitive': sensitive, 'settings_errors': errors,
                'describe': describe, 'describe_error': describe_error}
    registration = _load(package, data, manifest, request['settings'])
    metadata, ranking_extensions, unsupported = _extensions(registration)
    if action == 'describe':
        return _summary(registration)
    if action == 'ranking':
        boards = {}
        for key, value in _boards(ranking_extensions):
            if key in boards or len(boards) >= 48:
                raise Failure('registration_invalid')
            boards[key] = value
        selected = boards.get((request['source'], request['board']))
        if selected is None:
            raise Failure('unsupported')
        board, info = selected
        period = info['default_period'] if request['period'] is None else request['period']
        if period not in info['periods']:
            raise Failure('invalid_period')
        if board.should_fetch is not None and not request['force'] and not board.should_fetch(period, request['cached']):
            return {'period': period, 'numbers': None}
        numbers = _numbers(board.fetch_numbers(period), 4000)
        if not numbers:
            raise Failure('empty')
        return {'period': period, 'numbers': numbers}
    if metadata is None:
        raise Failure('unsupported')
    if action == 'movie':
        result = metadata.fetch_movie(request['number'])
        if result is None:
            raise Failure('empty')
        return api.PluginMovieMetadata.model_validate(result).model_dump(mode='json')
    if action == 'actor' and metadata.fetch_actor_movies is not None:
        return _actor_movies(metadata.fetch_actor_movies, request['actor'])
    raise Failure('unsupported')


def main():
    # Stdout is a dedicated reply channel. Redirect plugin stdout, including fd 1
    # writes from extension modules, to the bounded/undisclosed stderr capture.
    with os.fdopen(os.dup(1), 'wb') as wire:
        os.dup2(2, 1)
        try:
            reply = {'value': execute(json.load(sys.stdin))}
        except Failure as exc:
            reply = {'error': exc.args[0]}
        except IsolationUnavailable:
            reply = {'error': 'isolation_unavailable'}
        except api.UnsupportedCapability:
            reply = {'error': 'unsupported'}
        except ImportError as exc:
            name = getattr(exc, 'name', None)
            reply = {'error': 'dependency_missing'}
            if isinstance(name, str) and name:
                reply['detail'] = name
        except PermissionError:
            reply = {'error': 'permission_denied'}
        except MemoryError:
            reply = {'error': 'memory_limit'}
        except ValidationError:
            reply = {'error': 'invalid_result'}
        except (Exception, SystemExit):
            reply = {'error': 'plugin_error'}
        encoded = json.dumps(reply, ensure_ascii=False).encode('utf8')
        wire.write(encoded if len(encoded) <= REPLY_LIMIT else b'{"error":"output_limit"}')
