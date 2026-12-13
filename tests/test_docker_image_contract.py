"""Behaviour locks for the fnos bridge image contract.

The image itself only exists on CI (the workstation has no Docker), so these
tests pin the parts of ``Dockerfile``/``.dockerignore`` that a user of the
published image can observe:

* what the container starts, exposes and mounts;
* that every path the runtime imports or serves still reaches the image;
* that the size work (font subset, docs/man pruning, vendored-prune list) cannot
  silently take away Chinese rendering, in-app updates or the preview renderer;
* that dependency layers stay ABOVE the application source, so an ordinary
  source update does not rebuild Chromium and the Python packages.
"""
from __future__ import annotations

import fnmatch
import importlib.util
import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
DOCKERFILE = ROOT / 'Dockerfile'
DOCKERIGNORE = ROOT / '.dockerignore'


def _audit_module():
    spec = importlib.util.spec_from_file_location('image_audit', ROOT / 'scripts' / 'image_audit.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def _dockerfile_lines() -> list[str]:
    """Logical Dockerfile lines: comments dropped, continuations joined."""
    out: list[str] = []
    pending = ''
    for raw in DOCKERFILE.read_text(encoding='utf-8').splitlines():
        stripped = raw.strip()
        if not pending and (not stripped or stripped.startswith('#')):
            continue
        if stripped.endswith('\\'):
            pending += stripped[:-1] + ' '
            continue
        pending += stripped
        if pending.strip():
            out.append(pending.strip())
        pending = ''
    if pending.strip():
        out.append(pending.strip())
    return out


class Instructions:
    def __init__(self) -> None:
        self.stages: list[dict] = []
        for line in _dockerfile_lines():
            keyword, _, rest = line.partition(' ')
            keyword = keyword.upper()
            if keyword == 'FROM':
                parts = rest.split()
                name = parts[2] if len(parts) >= 3 and parts[1].upper() == 'AS' else None
                self.stages.append({'name': name, 'base': parts[0], 'instructions': []})
                continue
            if not self.stages:
                continue
            self.stages[-1]['instructions'].append((keyword, rest.strip()))

    def stage(self, name: str) -> dict:
        for stage in self.stages:
            if stage['name'] == name:
                return stage
        raise AssertionError(f'Dockerfile has no stage named {name}')

    def final(self) -> dict:
        return self.stages[-1]

    def chain(self, name: str) -> list[tuple[str, str]]:
        """Instructions of a stage plus everything it inherits from its base stage."""
        stage = self.stage(name)
        inherited = [s['name'] for s in self.stages if s['name'] == stage['base']]
        merged = self.chain(inherited[0]) if inherited else []
        return merged + stage['instructions']

    def find(self, stage: str, keyword: str) -> list[tuple[str, str]]:
        return [item for item in self.chain(stage) if item[0] == keyword]


class DockerImageContract(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        cls.dockerfile = Instructions()
        cls.audit = _audit_module()
        cls.ignored = cls.audit.dockerignore_patterns()

    # ------------------------------------------------------------------ #
    # Container surface
    # ------------------------------------------------------------------ #

    def test_release_stage_keeps_entrypoint_mounts_and_ports(self) -> None:
        release = self.dockerfile.final()
        self.assertEqual(release['name'], 'release')
        cmd = self.dockerfile.find('release', 'CMD')
        self.assertEqual(cmd[-1][1], '["/app/docker-entrypoint.sh"]')
        expose = ' '.join(args for _, args in self.dockerfile.find('release', 'EXPOSE'))
        self.assertIn('8090', expose)
        self.assertIn('8091', expose)
        volumes = ' '.join(args for _, args in self.dockerfile.find('release', 'VOLUME'))
        self.assertIn('/app/data', volumes)
        self.assertIn('/video', volumes)
        env = ' '.join(args for _, args in self.dockerfile.find('release', 'ENV'))
        self.assertIn('JAVSP_WEB_DOCKER=1', env)

    def test_updater_can_still_see_dockerfile_inside_image(self) -> None:
        # javsp_web.app_update.enabled() refuses to run without <base>/Dockerfile.
        copies = ' '.join(args for _, args in self.dockerfile.find('javsp', 'COPY'))
        self.assertRegex(copies, r'(^|\s)Dockerfile(\s|$)')

    def test_every_copy_source_exists(self) -> None:
        for stage in self.dockerfile.stages:
            for keyword, args in stage['instructions']:
                if keyword != 'COPY' or args.startswith('--from'):
                    continue
                tokens = args.split()
                sources = [token for token in tokens if not token.startswith('--')][:-1]
                for source in sources:
                    with self.subTest(source=source):
                        if any(char in source for char in '*?['):
                            self.assertTrue(list(ROOT.glob(source)), f'COPY source {source} matches nothing')
                        else:
                            self.assertTrue((ROOT / source).exists(), f'COPY source {source} is missing')

    # ------------------------------------------------------------------ #
    # Layer order: dependencies above the application source
    # ------------------------------------------------------------------ #

    def test_release_identifiers_come_after_dependency_layers(self) -> None:
        instructions = [item for item in self.dockerfile.stage('javsp')['instructions']]
        index_arg = next(i for i, (kw, args) in enumerate(instructions)
                         if kw == 'ARG' and args.startswith('JAVSP_WEB_RELEASE_LABEL'))
        for marker in ('apt-get install', 'pip install'):
            position = next(i for i, (kw, args) in enumerate(instructions)
                            if kw == 'RUN' and marker in args)
            self.assertGreater(index_arg, position,
                               f'{marker} must stay below the release ARG/ENV pair')

    def test_frontend_bundle_sits_above_application_source(self) -> None:
        instructions = self.dockerfile.stage('javsp')['instructions']
        next_assets = next(i for i, (kw, args) in enumerate(instructions)
                           if kw == 'COPY' and 'assets/next' in args)
        web_assets = next(i for i, (kw, args) in enumerate(instructions)
                          if kw == 'COPY' and args.startswith('javsp_web/web '))
        python_code = next(i for i, (kw, args) in enumerate(instructions)
                           if kw == 'COPY' and args.startswith('javsp_web/*.py'))
        self.assertGreater(python_code, web_assets,
                           'volatile Python sources must come after static web assets')
        self.assertLess(next_assets, python_code,
                        'the built frontend bundle must not be invalidated by Python edits')

    def test_python_install_avoids_pyc_and_download_cache(self) -> None:
        runs = ' '.join(args for _, args in self.dockerfile.find('javsp', 'RUN'))
        self.assertIn('pip install --no-cache-dir --no-compile', runs)

    # ------------------------------------------------------------------ #
    # Optional no-browser variant
    # ------------------------------------------------------------------ #

    def test_browser_stack_is_a_separate_optional_layer(self) -> None:
        browser_runs = [
            args for keyword, args in self.dockerfile.stage('javsp')['instructions']
            if keyword == 'RUN' and 'chromium-driver' in args
        ]
        self.assertEqual(len(browser_runs), 1, 'the browser stack must be installed in one guarded RUN')
        self.assertIn('JAVSP_WEB_BROWSER', browser_runs[0])
        args = ' '.join(args for keyword, args in self.dockerfile.stage('javsp')['instructions']
                        if keyword == 'ARG')
        self.assertIn('JAVSP_WEB_BROWSER=1', args, 'the default build must keep Chromium')
        for keyword, run in self.dockerfile.stage('javsp')['instructions']:
            if keyword == 'RUN' and 'chromium-driver' not in run and 'x11vnc' in run:
                self.fail('x11vnc must be installed with the browser stack, not the base layer')

    def test_no_browser_target_does_not_start_the_x11_entrypoint(self) -> None:
        stage = self.dockerfile.stage('release-nobrowser')
        cmd = self.dockerfile.find('release-nobrowser', 'CMD')[-1][1]
        self.assertNotIn('docker-entrypoint.sh', cmd)
        self.assertIn('app_supervisor', cmd)
        guard = ' '.join(args for keyword, args in stage['instructions'] if keyword == 'RUN')
        self.assertIn('JAVSP_WEB_BROWSER', guard)

    # ------------------------------------------------------------------ #
    # Size work must not break CJK rendering / previews
    # ------------------------------------------------------------------ #

    def test_font_subset_keeps_the_sans_faces_the_preview_renderer_uses(self) -> None:
        runs = ' '.join(args for _, args in self.dockerfile.stage('javsp')['instructions'] if _ == 'RUN')
        excludes = re.findall(r'--path-exclude=(\S+)', runs)
        font_excludes = [pattern for pattern in excludes if '/fonts/' in pattern]
        self.assertTrue(font_excludes, 'expected the CJK font package to be trimmed')
        for pattern in font_excludes:
            for required in ('NotoSansCJK-Regular.ttc', 'NotoSansCJK-Bold.ttc'):
                self.assertFalse(fnmatch.fnmatch(required.rsplit('/', 1)[-1], pattern.rsplit('/', 1)[-1]),
                                 f'exclusion {pattern} drops {required}, which local_preview renders with')
        self.assertTrue(any('NotoSerifCJK' in pattern for pattern in font_excludes),
                        'Serif CJK is unused by the sans-serif UI and is the size win')

    def test_preview_font_candidates_match_the_image_paths(self) -> None:
        from javsp_web import local_preview
        dockerfile_runs = ' '.join(args for _, args in self.dockerfile.stage('javsp')['instructions'])
        self.assertIn('/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc',
                      ' '.join(local_preview._FONT_CANDIDATES))
        self.assertNotIn('--path-exclude=/usr/share/fonts/opentype/noto/NotoSansCJK', dockerfile_runs)

    def test_licence_text_survives_documentation_pruning(self) -> None:
        runs = ' '.join(args for _, args in self.dockerfile.stage('javsp')['instructions'])
        self.assertIn('--path-exclude=/usr/share/doc/*', runs)
        self.assertIn('--path-include=/usr/share/doc/*/copyright', runs)

    # ------------------------------------------------------------------ #
    # Build context / vendored payload
    # ------------------------------------------------------------------ #

    def test_dockerignore_keeps_runtime_paths(self) -> None:
        for path in (
            'Dockerfile', 'requirements.txt', 'docker-entrypoint.sh', 'launcher.py',
            'extension/manifest.json',
            'javsp_web/server.py', 'javsp_web/web/assets/avatar-catalog.json',
            'javsp_web/skills/example.md',
            'scripts/verify_sakura_plugins.py',
            'vendor/JavSP/config.yml', 'vendor/JavSP/javsp/__main__.py',
            'vendor/JavSP/data/genre_javdb.csv', 'vendor/JavSP/data/actress_alias.json',
            'vendor/JavSP/image/sub_mark.png', 'vendor/JavSP/image/unc_mark.png',
            'vendor/JavSP/image/JavSP.ico',
        ):
            with self.subTest(path=path):
                self.assertFalse(self.audit.is_ignored(path, self.ignored), f'{path} is required at runtime')

    def test_dockerignore_drops_build_only_payload(self) -> None:
        for path in (
            'docs/superpowers/plans/2026-12-13-javsp-integration.md',
            'tests/test_core_pipeline.py',
            'vendor/JavSP/unittest/test_file.py',
            'vendor/JavSP/tools/call_crawler.py',
            'vendor/JavSP/docker/Dockerfile',
            'vendor/JavSP/poetry.lock',
            'vendor/JavSP/image/JavSP.svg',
            'javsp_web/web/assets/next/static/chunks/app.js',
            'javsp_web/__pycache__/server.cpython-312.pyc',
            'frontend/node_modules/next/package.json',
        ):
            with self.subTest(path=path):
                self.assertTrue(self.audit.is_ignored(path, self.ignored), f'{path} must stay out of the context')

    def test_vendor_svg_is_readme_only(self) -> None:
        svg = 'vendor/JavSP/image/JavSP.svg'
        self.assertTrue((ROOT / svg).exists())
        self.assertTrue(self.audit.is_ignored(svg, self.ignored))
        references = []
        for path in ROOT.rglob('*'):
            if not path.is_file() or path.suffix not in {'.py', '.html', '.js', '.css', '.ts', '.tsx', '.yml', '.yaml', '.toml', '.spec'}:
                continue
            rel = path.relative_to(ROOT).as_posix()
            if 'node_modules' in path.parts or rel.startswith(('docs/', 'tests/')):
                continue
            try:
                text = path.read_text(encoding='utf-8', errors='ignore')
            except OSError:
                continue
            if 'image/JavSP.svg' in text or 'JavSP.svg' in text:
                references.append(path.relative_to(ROOT).as_posix())
        self.assertEqual(references, [], 'a runtime file started depending on the 10.8 MB SVG')

    def test_pruned_vendor_paths_are_not_imported(self) -> None:
        searches = {
            'unittest': 'vendor/JavSP/unittest',
            'tools': 'vendor/JavSP/tools',
        }
        runtime_roots = ['javsp_web', 'scripts', 'launcher.py']
        hits = []
        for path in ROOT.rglob('*'):
            if not path.is_file() or path.suffix != '.py':
                continue
            rel = path.relative_to(ROOT).as_posix()
            if not any(rel.startswith(root) for root in runtime_roots):
                continue
            text = path.read_text(encoding='utf-8', errors='ignore')
            for name, target in searches.items():
                if target in text or re.search(rf'\bimport {name}\b', text):
                    hits.append((rel, name))
        self.assertEqual(hits, [], 'runtime code began importing pruned vendor material')

    def test_selenium_never_falls_back_to_its_driver_manager(self) -> None:
        # The image drops selenium's per-platform selenium-manager binaries
        # (21.9 MB). Selenium only uses them when no executable_path is given.
        for relative in ('javsp_web/browser_manager.py', 'javsp_web/tasks.py'):
            source = (ROOT / relative).read_text(encoding='utf-8')
            launches = source.count('webdriver.Chrome(')
            pinned = source.count('Service(executable_path=')
            self.assertGreater(launches, 0, f'{relative} no longer starts a browser')
            self.assertEqual(launches, pinned,
                             f'{relative} starts Chrome without an explicit chromedriver')

    def test_javsp_web_copy_lines_cover_the_package(self) -> None:
        instructions = self.dockerfile.stage('javsp')['instructions']
        sources = [
            args.split()[0] for keyword, args in instructions
            if keyword == 'COPY' and not args.startswith('--from') and args.split()[0].startswith('javsp_web')
        ]
        self.assertTrue(sources)
        covered: set[str] = set()
        for source in sources:
            if any(char in source for char in '*?['):
                for path in ROOT.glob(source):
                    covered.add(path.relative_to(ROOT).as_posix())
            else:
                target = ROOT / source
                if target.is_dir():
                    for path in target.rglob('*'):
                        if path.is_file():
                            covered.add(path.relative_to(ROOT).as_posix())
                else:
                    covered.add(source)
        uncovered = []
        for path in (ROOT / 'javsp_web').rglob('*'):
            if not path.is_file():
                continue
            rel = path.relative_to(ROOT).as_posix()
            if rel in covered or self.audit.is_ignored(rel, self.ignored):
                continue
            uncovered.append(rel)
        self.assertEqual(uncovered, [], 'these javsp_web files would never reach the image')


if __name__ == '__main__':
    unittest.main()