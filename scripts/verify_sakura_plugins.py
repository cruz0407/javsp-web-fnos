"""Run the pinned upstream examples and market releases outside the checkout."""
import argparse
from hashlib import file_digest
import io
import json
from pathlib import Path, PurePosixPath
import platform
import subprocess
from tempfile import TemporaryDirectory
import tarfile
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen
from zipfile import ZIP_DEFLATED, ZipFile

from javsp_web import sakura_host, sakura_runtime
from javsp_web.sakura_host import PluginError, SakuraHost
from javsp_web.sakura_install import SakuraInstaller

SDK = 'f823b8586cb80ade451606bbcda057ea3600c83f4ee6628f4ed93d0e8755193d'
MARKET = '25a2789b3fdc07c54976638e579ee7dc982ccdd5972f17b06f0647f0c8a1dd68'
AVMOO = 'ea12e118ef51d1d2d7754062f016d71e965c6b47f07387fff955cf8be07f5373'
JAVDB_COMMENT = 'fe340fd8c8ed44077069431c1810d3ddc5134d65b57729632155d017a6eeae15'
EXAMPLES = ('example_hello_metadata', 'example_ranking_source', 'example_reviews_stats')
MARKET_PLUGIN = 'sakuramedia_javranking'
LIVE_CHART = 'https://javranking.cc/zh-hans/rankings/dmm-weekly.md'
AVMOO_PLUGIN = 'sakuramedia_avmoo_metadata'
JAVDB_COMMENT_PLUGIN = 'sakuramedia_javdb_comment'
JAVDB_COMMENT_SETTINGS = {
    'host': 'jdforrepam.com',
    'username': 'fixture-user',
    'password': 'fixture-password',
    'timeout_seconds': 60,
    'max_retries': 1,
}


def verify_hash(path, expected):
    with path.open('rb') as source:
        actual = file_digest(source, 'sha256').hexdigest()
    if actual != expected:
        raise ValueError(f'SHA-256 mismatch: {path.name}')
    print(f'{path.name}: {actual}', flush=True)


def extract_examples(archive, root):
    with tarfile.open(archive, 'r:gz') as content:
        for item in content:
            parts = PurePosixPath(item.name).parts
            if (not item.isfile() or len(parts) < 5 or parts[1:3] != ('plugin-sdk', 'examples')
                    or parts[3] not in EXAMPLES or '..' in parts or '\\' in item.name):
                continue
            target = root.joinpath(*parts[3:])
            target.parent.mkdir(parents=True, exist_ok=True)
            with content.extractfile(item) as source:
                target.write_bytes(source.read())


def install_archive(host, archive_path, plugin_id):
    buffer = io.BytesIO()
    with ZipFile(archive_path) as source, ZipFile(buffer, 'w', ZIP_DEFLATED) as target:
        for info in source.infolist():
            if info.is_dir():
                continue
            target.writestr(f'{plugin_id}/{info.filename}', source.read(info))
    installer = SakuraInstaller(host)
    staged = installer.preflight(buffer.getvalue())
    compatibility = staged['compatibility']
    print(f'{plugin_id} preflight: ok={compatibility["ok"]} '
          f'requires={compatibility.get("requires")} reasons={compatibility.get("reasons")}',
          flush=True)
    if not compatibility['ok']:
        raise AssertionError(f'{plugin_id} preflight rejected: {compatibility["reasons"]}')
    confirmed = installer.confirm(staged['token'])
    print(f'{plugin_id} install: {confirmed}', flush=True)
    return confirmed


def print_plugin_interpreter():
    try:
        runtime = sakura_runtime.plugin_runtime()
    except Exception as exc:
        print(f'plugin interpreter: {type(exc).__name__}: {exc}', flush=True)
        return
    print(f'plugin interpreter: {runtime.python} CPython {runtime.version} '
          f'{runtime.platform}/{runtime.target_machine}', flush=True)
    code = ('import httpx, loguru, pydantic, packaging; '
            'print(httpx.__version__, loguru.__version__, pydantic.__version__, packaging.__version__)')
    try:
        output = subprocess.check_output(
            [runtime.python, '-I', '-B', '-c', code],
            env=sakura_runtime.worker_environment(runtime.python),
            text=True, timeout=30).strip()
        print(f'plugin interpreter modules: httpx/loguru/pydantic/packaging {output}', flush=True)
    except Exception as exc:
        print(f'plugin interpreter modules: {type(exc).__name__}: {exc}', flush=True)


def probe_direct_import(host, plugin_id):
    """Print the target interpreter traceback when a worker import fails."""
    try:
        runtime = sakura_runtime.plugin_runtime()
    except Exception as exc:
        print(f'{plugin_id} direct import: {type(exc).__name__}: {exc}', flush=True)
        return
    code = (
        'import sys\n'
        f'sys.path.insert(0, {str(Path(sakura_host.__file__).resolve().parent)!r})\n'
        'import sakura_worker\n'
        'sakura_worker.expose_sdk()\n'
        f'sys.path.insert(0, {str(host.root)!r})\n'
        f'import {plugin_id}\n'
        "print('direct import ok')\n"
    )
    completed = subprocess.run(
        [runtime.python, '-I', '-B', '-c', code],
        env=sakura_runtime.worker_environment(runtime.python),
        text=True, capture_output=True, timeout=30)
    print(f'{plugin_id} direct import rc={completed.returncode}', flush=True)
    if completed.stdout.strip():
        print(f'{plugin_id} direct import stdout: {completed.stdout.strip()}', flush=True)
    if completed.stderr.strip():
        print(f'{plugin_id} direct import stderr:\n{completed.stderr.strip()}', flush=True)


def source_unavailable(url, timeout=25.0):
    """Return why a public live source is unreachable, or None when it answers 200."""
    try:
        with urlopen(Request(url, headers={'User-Agent': 'JavSP-Web-CI/1.0'}), timeout=timeout) as response:
            return None if response.status == 200 else f'HTTP {response.status}'
    except HTTPError as exc:
        return f'HTTP {exc.code}'
    except (URLError, TimeoutError, OSError) as exc:
        reason = getattr(exc, 'reason', exc)
        return f'{type(reason).__name__}: {reason}'


def verify_live_chart(host, url=LIVE_CHART):
    """Validate the live chart strictly when the source answers; skip only when it does not."""
    try:
        ranks = host.ranking(MARKET_PLUGIN, 'javranking_cc', 'dmm_weekly', 'all')
    except PluginError as exc:
        reason = source_unavailable(url)
        if reason is None:
            raise
        print(f'WARNING: {MARKET_PLUGIN} dmm_weekly/all live check skipped: '
              f'{url} unavailable ({reason}), plugin error was {exc.code}', flush=True)
        return False
    assert len(ranks['numbers']) >= 70, ranks
    print(f'{MARKET_PLUGIN} dmm_weekly/all: live fetch_numbers returned {len(ranks["numbers"])} numbers',
          flush=True)
    return True


def expect_error(code, callback):
    try:
        callback()
    except PluginError as exc:
        if exc.code == code:
            return
        raise
    raise AssertionError(f'expected plugin error: {code}')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('sdk', type=Path)
    parser.add_argument('market', type=Path)
    parser.add_argument('--live', action='store_true',
                        help='Fetch the public JavRanking DMM weekly chart; '
                             'skipped with a warning when that source is unavailable')
    parser.add_argument('--avmoo', type=Path, help='Install and load the pinned AVMOO native package')
    parser.add_argument('--javdb-comment', type=Path,
                        help='Install and load the pinned JavDB comment native package')
    args = parser.parse_args()
    verify_hash(args.sdk, SDK)
    verify_hash(args.market, MARKET)
    print(f'{platform.system()}/{platform.machine()} CPython {platform.python_version()}', flush=True)
    print_plugin_interpreter()
    with TemporaryDirectory(prefix='javsp-sakura-verify-') as temp:
        data = Path(temp)
        root = data / 'packages'
        extract_examples(args.sdk, root)
        with ZipFile(args.market) as archive:
            target = root / MARKET_PLUGIN
            target.mkdir()
            for name in ('manifest.json', '__init__.py', 'plugin.py', 'source.py'):
                (target / name).write_bytes(archive.read(name))
        config = {
            EXAMPLES[0]: {'metadata': True, 'actor_movies': True}, EXAMPLES[1]: {'ranking': True},
            EXAMPLES[2]: {'metadata': True}, MARKET_PLUGIN: {'ranking': True, 'network': args.live},
        }
        if args.avmoo is not None:
            verify_hash(args.avmoo, AVMOO)
            config[AVMOO_PLUGIN] = {'metadata': True, 'network': args.live, 'actor_movies': True}
        if args.javdb_comment is not None:
            verify_hash(args.javdb_comment, JAVDB_COMMENT)
            config[JAVDB_COMMENT_PLUGIN] = {'settings': JAVDB_COMMENT_SETTINGS}
        (data / 'sakura-plugins.json').write_text(json.dumps(config), encoding='utf-8')
        host = SakuraHost(data, root=root, timeout=35.0 if args.live else 12.0)
        if args.avmoo is not None:
            install_archive(host, args.avmoo, AVMOO_PLUGIN)
        if args.javdb_comment is not None:
            install_archive(host, args.javdb_comment, JAVDB_COMMENT_PLUGIN)
        if args.avmoo is not None:
            probe_direct_import(host, AVMOO_PLUGIN)
        if args.javdb_comment is not None:
            probe_direct_import(host, JAVDB_COMMENT_PLUGIN)

        metadata = host.describe(EXAMPLES[0])
        assert metadata['metadata'] and not metadata['actor_movies']
        with host.movie(EXAMPLES[0], 'EXAMPLE-001') as movie:
            cover = Path(movie['cover_image_path'])
            assert cover.is_file() and movie['duration_minutes'] == 120
        assert not cover.exists()

        def movie_error(plugin, number):
            with host.movie(plugin, number):
                pass

        expect_error('empty', lambda: movie_error(EXAMPLES[0], 'EXAMPLE-999'))
        expect_error('unsupported', lambda: host.actor(EXAMPLES[0], {'actor_id': 1, 'name': 'Example'}))
        assert host.describe(EXAMPLES[1])['ignored_jobs'] == 1
        ranks = host.ranking(EXAMPLES[1], 'example_ranking', 'daily', 'daily')
        assert ranks['numbers'] == ['EXAMPLE-001', 'EXAMPLE-002', 'EXAMPLE-003']
        expect_error('invalid_period', lambda: host.ranking(EXAMPLES[1], 'example_ranking', 'daily', 'weekly'))
        assert sorted(host.describe(EXAMPLES[2])['unsupported']) == ['catalog.movie_reviews', 'catalog.movie_stats']
        expect_error('unsupported', lambda: movie_error(EXAMPLES[2], 'EXAMPLE-001'))
        for example in EXAMPLES:
            details = host.describe(example)
            print(f'{example} {details["version"]}, worker CPython {details["python_version"]}: verified', flush=True)
        release = host.describe(MARKET_PLUGIN)
        assert release['version'] == '1.3.2' and len(release['boards']) == 4
        print(f'{MARKET_PLUGIN} {release["version"]}: registered four boards', flush=True)
        if args.avmoo is not None:
            try:
                avmoo = host.describe(AVMOO_PLUGIN)
            except PluginError as exc:
                print(f'{AVMOO_PLUGIN} 0.2.1: {exc.code} ({exc})', flush=True)
                raise AssertionError(f'{AVMOO_PLUGIN} installed but did not load: {exc.code}') from exc
            print(f'{AVMOO_PLUGIN} 0.2.1: loaded after install, '
                  f'actor_movies={avmoo["actor_movies"]}', flush=True)
            if args.live and avmoo['test_movie_number']:
                with host.movie(AVMOO_PLUGIN, avmoo['test_movie_number']):
                    print(f'{AVMOO_PLUGIN} 0.2.1: live fetch_movie verified', flush=True)
        if args.javdb_comment is not None:
            try:
                comment = host.describe(JAVDB_COMMENT_PLUGIN)
            except PluginError as exc:
                print(f'{JAVDB_COMMENT_PLUGIN} 0.1.1: {exc.code} ({exc})', flush=True)
                raise AssertionError(
                    f'{JAVDB_COMMENT_PLUGIN} installed but did not load: {exc.code}') from exc
            assert 'catalog.movie_reviews' in comment['unsupported'], comment
            print(f'{JAVDB_COMMENT_PLUGIN} 0.1.1: loaded after install, '
                  f'unsupported={comment["unsupported"]}', flush=True)
        if args.live:
            verify_live_chart(host)


if __name__ == '__main__':
    main()
