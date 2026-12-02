"""Run the pinned upstream examples and market release outside the checkout."""
import argparse
from hashlib import file_digest
import json
from pathlib import Path, PurePosixPath
import platform
from tempfile import TemporaryDirectory
import tarfile
from zipfile import ZipFile

from javsp_web.sakura_host import PluginError, SakuraHost

SDK = 'f823b8586cb80ade451606bbcda057ea3600c83f4ee6628f4ed93d0e8755193d'
MARKET = '25a2789b3fdc07c54976638e579ee7dc982ccdd5972f17b06f0647f0c8a1dd68'
AVMOO = 'ea12e118ef51d1d2d7754062f016d71e965c6b47f07387fff955cf8be07f5373'
EXAMPLES = ('example_hello_metadata', 'example_ranking_source', 'example_reviews_stats')
MARKET_PLUGIN = 'sakuramedia_javranking'
AVMOO_PLUGIN = 'sakuramedia_avmoo_metadata'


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
    parser.add_argument('--live', action='store_true', help='Fetch the public JavRanking DMM weekly chart')
    parser.add_argument('--avmoo', type=Path, help='Report compatibility of the pinned AVMOO native package')
    args = parser.parse_args()
    verify_hash(args.sdk, SDK)
    verify_hash(args.market, MARKET)
    print(f'{platform.system()}/{platform.machine()} CPython {platform.python_version()}', flush=True)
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
            target = root / AVMOO_PLUGIN
            target.mkdir()
            with ZipFile(args.avmoo) as archive:
                archive.extractall(target)
            config[AVMOO_PLUGIN] = {'metadata': True, 'network': args.live, 'actor_movies': True}
        (data / 'sakura-plugins.json').write_text(json.dumps(config), encoding='utf-8')
        host = SakuraHost(data, root=root, timeout=35.0 if args.live else 12.0)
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
                print(f'{AVMOO_PLUGIN} 0.2.1: registered, actor_movies={avmoo["actor_movies"]}', flush=True)
                if args.live and avmoo['test_movie_number']:
                    with host.movie(AVMOO_PLUGIN, avmoo['test_movie_number']):
                        print(f'{AVMOO_PLUGIN} 0.2.1: live fetch_movie verified', flush=True)
            except PluginError as exc:
                print(f'{AVMOO_PLUGIN} 0.2.1: {exc.code} ({exc})', flush=True)
        if args.live:
            ranks = host.ranking(MARKET_PLUGIN, 'javranking_cc', 'dmm_weekly', 'all')
            assert len(ranks['numbers']) >= 70
            print(f'{MARKET_PLUGIN} dmm_weekly/all: live fetch_numbers returned {len(ranks["numbers"])} numbers', flush=True)


if __name__ == '__main__':
    main()
