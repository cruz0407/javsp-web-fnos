"""Behaviour locks for the fnos bridge image contract.

The image itself only exists on CI (the workstation has no Docker), so these
tests pin the parts of ``Dockerfile``/``.dockerignore`` that a user of the
published image can observe:

* what the container starts, exposes and mounts;
* that every path the runtime imports or serves still reaches the image;
* that the size work (font subset, docs/man pruning, vendored-prune list) cannot
  silently take away Chinese rendering or the preview renderer;
* that dependency layers stay ABOVE the application source, so an ordinary
  source update does not rebuild Chromium and the Python packages.
"""
from __future__ import annotations

import fnmatch
import importlib.util
import os
import re
import shutil
import subprocess
import tempfile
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
        self.assertIn('javsp_web.server', cmd)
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


# --------------------------------------------------------------------------- #
# Go production image (Dockerfile.go) + item 324 repair toolchain contract
# --------------------------------------------------------------------------- #

GO_DOCKERFILE = ROOT / 'Dockerfile.go'
MKV_LOCK = ROOT / 'scripts' / 'mkvtoolnix.lock'
MKV_KEY = ROOT / 'scripts' / 'mkvtoolnix-signing-key.gpg'
MKV_BUILD = ROOT / 'scripts' / 'build-mkvmerge.sh'
MKV_PROBE = ROOT / 'scripts' / 'repair_runtime_probe.sh'
PROBE_FIXTURES = [
    (ROOT / 'scripts' / 'repair_probe_high_2997.h264.b64', 100),  # High profile
    (ROOT / 'scripts' / 'repair_probe_main_30000.h264.b64', 77),   # Main profile
]
REPAIR_FIXTURE = ROOT / 'scripts' / 'next_go_repair_fixture.py'
DOCKER_WORKFLOW = ROOT / '.github' / 'workflows' / 'docker-fnos.yml'


def _go_dockerfile_logical_lines() -> list[str]:
    out: list[str] = []
    pending = ''
    for raw in GO_DOCKERFILE.read_text(encoding='utf-8').splitlines():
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


def _parse_mkv_lock() -> dict[str, str]:
    values: dict[str, str] = {}
    for raw in MKV_LOCK.read_text(encoding='utf-8').splitlines():
        line = raw.strip()
        if not line or line.startswith('#'):
            continue
        name, sep, value = line.partition('=')
        if not sep:
            continue
        value = value.strip()
        if len(value) >= 2 and value[0] == value[-1] and value[0] in "'\"":
            value = value[1:-1]
        values[name] = value
    return values


class GoRepairImageContract(unittest.TestCase):
    def test_go_dockerfile_builds_pinned_mkvmerge_before_runtime(self) -> None:
        text = GO_DOCKERFILE.read_text(encoding='utf-8')
        self.assertIn('FROM debian:trixie-slim AS mkv-build', text)
        self.assertLess(text.index('AS mkv-build'), text.index('AS runtime'),
                        'mkv-build stage must precede the runtime stage')
        self.assertIn('COPY scripts/mkvtoolnix.lock scripts/mkvtoolnix-signing-key.gpg '
                      'scripts/build-mkvmerge.sh ./', text)
        self.assertIn('sh ./build-mkvmerge.sh --dest /out --work /tmp/mkvbuild', text)
        self.assertIn('mkvmerge --version | head -n1 | grep -F "v104.0"', text)
        self.assertIn('COPY --from=mkv-build /out/mkvmerge /usr/local/bin/mkvmerge', text)
        self.assertIn('/out/mkvmerge-runtime-packages.txt', text)
        self.assertIn('ldd "$(command -v mkvmerge)"', text)
        self.assertIn('repair_runtime_probe.sh', text)
        self.assertIn('scripts/repair_probe_high_2997.h264.b64', text)
        self.assertIn('scripts/repair_probe_main_30000.h264.b64', text)
        self.assertIn('sh /tmp/repair_runtime_probe.sh --seconds 1', text)
        # The Debian archive package must not replace the pinned source build.
        self.assertIsNone(re.search(r'apt-get install[^\n]*\bmkvtoolnix(-gui)?\b', text))
        self.assertNotIn('mkvtoolnix-gui', text)
        self.assertIn('--enable-gui=no', MKV_BUILD.read_text(encoding='utf-8'))
        runtime = text[text.index('AS runtime'):]
        self.assertNotIn('curl', runtime)
        self.assertNotIn('wget', runtime)

    def test_go_dockerfile_repair_defaults_are_ui_controlled(self) -> None:
        text = GO_DOCKERFILE.read_text(encoding='utf-8')
        runtime = text[text.index('AS runtime'):]
        # 327: the image must not force the repair feature closed via env; the
        # admin UI policy controls it and the root is derived from trusted
        # media mounts (optional JAVSP_REPAIR_ENABLED=0/1 and JAVSP_REPAIR_ROOT
        # remain operator overrides only).
        env_lines = [line for line in _go_dockerfile_logical_lines()
                     if line.split(None, 1)[0].upper() == 'ENV']
        for line in env_lines:
            self.assertNotIn('JAVSP_REPAIR_ENABLED', line)
            self.assertNotIn('JAVSP_REPAIR_ROOT', line)
        self.assertIn('COPY --from=mkv-build /out/COPYING.mkvtoolnix '
                      '/usr/share/doc/mkvtoolnix/COPYING', runtime)
        self.assertIn('/usr/share/doc/mkvtoolnix/MKVTOOLNIX-SOURCE-OFFER.txt', runtime)

    def test_go_dockerfile_local_copy_sources_exist(self) -> None:
        for line in _go_dockerfile_logical_lines():
            keyword, _, rest = line.partition(' ')
            if keyword.upper() != 'COPY' or rest.startswith('--from'):
                continue
            tokens = [token for token in rest.split() if not token.startswith('--')]
            for source in tokens[:-1]:
                with self.subTest(source=source):
                    if any(char in source for char in '*?['):
                        self.assertTrue(list(ROOT.glob(source)), f'COPY source {source} matches nothing')
                    else:
                        self.assertTrue((ROOT / source).exists(), f'COPY source {source} is missing')

    def test_mkvtoolnix_lock_is_pinned_and_verified(self) -> None:
        values = _parse_mkv_lock()
        version = values.get('MKVTOOLNIX_VERSION', '')
        self.assertRegex(version, r'^\d+\.\d+(\.\d+)*$', 'version must be an exact release')
        self.assertNotIn('latest', version.lower())
        for key in ('MKVTOOLNIX_SOURCE_URL', 'MKVTOOLNIX_SIGNATURE_URL',
                    'MKVTOOLNIX_SHA256_FILE_URL', 'MKVTOOLNIX_SIGNING_KEY_URL'):
            with self.subTest(key=key):
                self.assertTrue(values[key].startswith('https://'), values[key])
        self.assertIn(version, values['MKVTOOLNIX_SOURCE_URL'])
        self.assertIn(version, values['MKVTOOLNIX_SIGNATURE_URL'])
        self.assertRegex(values['MKVTOOLNIX_SOURCE_SHA256'], r'^[0-9a-f]{64}$')
        for key in ('MKVTOOLNIX_SIGNING_KEY_FINGERPRINT', 'MKVTOOLNIX_SIGNING_SUBKEY_FINGERPRINT'):
            with self.subTest(key=key):
                self.assertRegex(values[key], r'^[0-9A-F]{40}$')
        self.assertEqual(values.get('MKVTOOLNIX_SOURCE_FILE'),
                         f'mkvtoolnix-{version}.tar.xz')
        import hashlib
        actual = hashlib.sha256(MKV_KEY.read_bytes()).hexdigest()
        self.assertEqual(actual, values['MKVTOOLNIX_SIGNING_KEY_SHA256'])

    def test_build_script_verifies_hash_and_signature_before_building(self) -> None:
        script = MKV_BUILD.read_text(encoding='utf-8')
        for required in ('gpgv', '--keyring', 'sha256sum', 'VALIDSIG', 'GOODSIG',
                         'MKVTOOLNIX_SOURCE_SHA256', 'MKVTOOLNIX_SIGNING_SUBKEY_FINGERPRINT',
                         'rake apps:mkvmerge', '--enable-gui=no', '--disable-dbus',
                         'resolve_built_mkvmerge', 'src/mkvmerge', 'src/mkvtoolnix/mkvmerge',
                         '--locate-only', 'parse_dpkg_query_packages', '--parse-packages',
                         'resolve_library_packages', 'build_runtime_package_manifest',
                         'is_basic_runtime_package', 'is_basic_runtime_loader',
                         '--resolve-runtime-packages', 'JAVSP_DPKG_QUERY_BIN',
                         'JAVSP_READLINK_BIN', 'readlink',
                         'unmapped runtime library', 'runtime package manifest is empty',
                         'invalid package name', 'dpkg-query', 'ldd'):
            with self.subTest(required=required):
                self.assertIn(required, script)
        self.assertNotIn("--proto '=all'", script)

    def test_build_script_locates_the_actual_rake_link_target(self) -> None:
        # `rake apps:mkvmerge` links src/mkvmerge (Rakefile $applications), not
        # src/mkvtoolnix/mkvmerge. The resolver accepts both layouts in order,
        # requires an executable regular file, and fails closed with a clear
        # message listing every checked path.
        script = MKV_BUILD.read_text(encoding='utf-8')
        self.assertIn('for relative in src/mkvmerge src/mkvtoolnix/mkvmerge; do', script)
        self.assertIn('mkvmerge binary was not produced', script)
        self.assertIn('checked: src/mkvmerge, src/mkvtoolnix/mkvmerge', script)
        sh = shutil.which('sh') or shutil.which('bash')
        if not sh or os.name == 'nt' and not shutil.which('sh'):
            self.skipTest('POSIX sh not available for the locate-only contract check')
        with tempfile.TemporaryDirectory() as tmp:
            def fake_tree(relative: str) -> Path:
                root = Path(tmp) / relative.replace('/', '_')
                binary = root / relative
                binary.parent.mkdir(parents=True, exist_ok=True)
                binary.write_text("#!/bin/sh\necho \"mkvmerge v104.0 ('Chimera') 64-bit\"\n", encoding='utf-8')
                binary.chmod(0o755)
                return root

            actual = fake_tree('src/mkvmerge')
            result = subprocess.run([sh, str(MKV_BUILD), '--locate-only', str(actual)],
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(Path(result.stdout.strip()), actual / 'src/mkvmerge')

            legacy = fake_tree('src/mkvtoolnix/mkvmerge')
            result = subprocess.run([sh, str(MKV_BUILD), '--locate-only', str(legacy)],
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(Path(result.stdout.strip()), legacy / 'src/mkvtoolnix/mkvmerge')

            empty = Path(tmp) / 'empty'
            empty.mkdir()
            result = subprocess.run([sh, str(MKV_BUILD), '--locate-only', str(empty)],
                                    capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('mkvmerge binary was not produced', result.stderr)
            self.assertIn('checked: src/mkvmerge, src/mkvtoolnix/mkvmerge', result.stderr)

            # A non-matching version is rejected too (no guessing/wrong binary).
            wrong = fake_tree('src/mkvmerge')
            wrong_bin = wrong / 'src/mkvmerge'
            wrong_bin.write_text("#!/bin/sh\necho \"mkvmerge v99.0 (wrong) 64-bit\"\n", encoding='utf-8')
            wrong_bin.chmod(0o755)
            result = subprocess.run([sh, str(MKV_BUILD), '--locate-only', str(wrong)],
                                    capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('does not report v104.0', result.stderr)

    def test_build_script_parses_dpkg_query_diversions_multiarch_and_blanks(self) -> None:
        # `dpkg-query -S <lib>` can emit diversion lines before/alongside the
        # owning package, comma-separated multi-package matches and :arch
        # suffixes. Only legal Debian package names may reach the apt manifest.
        script = MKV_BUILD.read_text(encoding='utf-8')
        for required in ('parse_dpkg_query_packages', '/^[ \\t]*diversion / { next }',
                         'sub(/: \\/.*$/, \"\", line)', 'split(line, parts, \",\")',
                         'sub(/:.*$/, \"\", pkg)', '/^[a-z0-9][a-z0-9+.-]+$/',
                         'invalid package name'):
            with self.subTest(required=required):
                self.assertIn(required, script)
        sh = shutil.which('sh') or shutil.which('bash')
        if not sh:
            self.skipTest('POSIX sh not available for the parse-packages contract check')
        with tempfile.TemporaryDirectory() as tmp:
            fixture = Path(tmp) / 'dpkg-query.txt'
            fixture.write_text('\n'.join([
                'diversion by libc6 from: /lib/x86_64-linux-gnu/libc.so.6',
                'diversion by libc6 to: /lib/x86_64-linux-gnu/libc.so.6',
                'libc6:amd64: /lib/x86_64-linux-gnu/libc.so.6',
                'libgcc-s1:amd64: /lib/x86_64-linux-gnu/libgcc_s.so.1',
                'libqt6core6t64:amd64, libqt6dbus6t64:amd64: /usr/lib/x86_64-linux-gnu/libQt6Core.so.6',
                'libboost-filesystem1.83.0:amd64: /usr/lib/x86_64-linux-gnu/libboost_filesystem.so.1.83.0',
                'libb2-1:amd64: /usr/lib/x86_64-linux-gnu/libb2.so.1',
                'libc6:amd64: /lib/x86_64-linux-gnu/libc.so.6',
                '',
                '   ',
                'diversion by dash from: /bin/sh',
                'libz.so.1:amd64: /lib/x86_64-linux-gnu/libz.so.1',
                'Bad+Upper:amd64: /usr/lib/x86_64-linux-gnu/libBad.so',
                'libok_under:amd64: /usr/lib/x86_64-linux-gnu/libok.so',
                'not a package line without path',
                'libc-marked: /usr/lib/x86_64-linux-gnu/libc-marked.so',
            ]) + '\n', encoding='utf-8')
            result = subprocess.run([sh, str(MKV_BUILD), '--parse-packages', str(fixture)],
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            packages = result.stdout.split()
            self.assertEqual(packages, sorted(set(packages)), 'output must be unique and sorted')
            self.assertEqual(packages, [
                'libb2-1',
                'libboost-filesystem1.83.0',
                'libc-marked',
                'libc6',
                'libgcc-s1',
                'libqt6core6t64',
                'libqt6dbus6t64',
                'libz.so.1',
            ])
            for forbidden in ('diversion', 'by', 'from', 'Bad+Upper', 'libok_under', 'line'):
                self.assertNotIn(forbidden, packages)

            # Only diversion lines / blanks / invalid tokens -> empty manifest,
            # never the words from "diversion by ...".
            bad_only = Path(tmp) / 'bad-only.txt'
            bad_only.write_text('\n\ndiversion by libc6 from: /lib/libc.so.6\n\n'
                                'not a package line\nBad Name: /x\n', encoding='utf-8')
            result = subprocess.run([sh, str(MKV_BUILD), '--parse-packages', str(bad_only)],
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(result.stdout.strip(), '')

            # Missing input file fails closed.
            result = subprocess.run([sh, str(MKV_BUILD), '--parse-packages', str(Path(tmp) / 'missing')],
                                    capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('package input file not found', result.stderr)

    def test_build_script_maps_usrmerge_runtime_libs_and_fails_closed(self) -> None:
        # On usrmerge trixie ldd reports /lib/... paths while dpkg-query -S only
        # indexes /usr/lib/...; the resolver tries the raw path, readlink -f and
        # the /usr merged fallback. A non-basic unmapped library or an empty
        # manifest must fail the build instead of silently installing nothing.
        sh = shutil.which('sh') or shutil.which('bash')
        if not sh:
            self.skipTest('POSIX sh not available for the runtime manifest contract check')
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            bindir = root / 'bin'
            bindir.mkdir()

            def write_tool(name: str, body: str) -> Path:
                path = bindir / name
                path.write_text('#!/bin/sh\n' + body, encoding='utf-8')
                path.chmod(0o755)
                return path

            fake_dpkg = write_tool('dpkg-query', """\npath=$2
case "$path" in
  /usr/lib/x86_64-linux-gnu/libboost_filesystem.so.1.83.0)
    echo "diversion by libc6 from: /lib/x86_64-linux-gnu/libc.so.6"
    echo "libboost-filesystem1.83.0:amd64: $path" ;;
  /usr/lib/x86_64-linux-gnu/libz.so.1) echo "zlib1g:amd64: $path" ;;
  /usr/lib/x86_64-linux-gnu/libc.so.6) echo "libc6:amd64: $path" ;;
  /usr/lib/x86_64-linux-gnu/libgcc_s.so.1) echo "libgcc-s1:amd64: $path" ;;
  /usr/lib/x86_64-linux-gnu/libdirect1.so.1) echo "libdirect1:amd64: $path" ;;
  /usr/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2) echo "libc6:amd64: $path" ;;
  *) exit 1 ;;
esac
""")
            fake_readlink = write_tool('readlink', """\n# emulate readlink -f: /lib/... and /lib64/... resolve into /usr/lib/...
target=$2
case "$target" in
  /lib/x86_64-linux-gnu/*) echo "/usr/lib/x86_64-linux-gnu/${target##*/}" ;;
  /lib64/ld-linux-x86-64.so.2) echo "/usr/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2" ;;
  *) exit 1 ;;
esac
""")
            ldd_full = root / 'ldd-full.txt'
            ldd_full.write_text('\n'.join([
                '\tlinux-vdso.so.1 (0x00007ffd12345000)',
                '\tlibboost_filesystem.so.1.83.0 => /lib/x86_64-linux-gnu/libboost_filesystem.so.1.83.0 (0x00007f0000000000)',
                '\tlibz.so.1 => /lib/x86_64-linux-gnu/libz.so.1 (0x00007f0000001000)',
                '\tlibc.so.6 => /lib/x86_64-linux-gnu/libc.so.6 (0x00007f0000002000)',
                '\tlibgcc_s.so.1 => /lib/x86_64-linux-gnu/libgcc_s.so.1 (0x00007f0000003000)',
                '\tlibdirect1.so.1 => /usr/lib/x86_64-linux-gnu/libdirect1.so.1 (0x00007f0000003500)',
                '\t/lib64/ld-linux-x86-64.so.2 (0x00007f0000004000)',
            ]) + '\n', encoding='utf-8')
            manifest = root / 'manifest.txt'

            def resolve(ldd_file: Path, dpkg_bin: Path, readlink_bin: Path):
                env = dict(os.environ)
                env['JAVSP_DPKG_QUERY_BIN'] = str(dpkg_bin)
                env['JAVSP_READLINK_BIN'] = str(readlink_bin)
                return subprocess.run([sh, str(MKV_BUILD), '--resolve-runtime-packages', str(ldd_file), str(manifest)],
                                      capture_output=True, text=True, env=env)

            # 1) usrmerge: /lib paths resolve via readlink -f (diversion line skipped).
            result = resolve(ldd_full, fake_dpkg, fake_readlink)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(manifest.read_text(encoding='utf-8').split(),
                             ['libboost-filesystem1.83.0', 'libdirect1', 'zlib1g'])
            self.assertNotIn('diversion', manifest.read_text(encoding='utf-8'))

            # 2) readlink unavailable: the /usr merged fallback still maps /lib
            # and /lib64 paths against the /usr/lib dpkg index.
            no_readlink = bindir / 'missing-readlink'
            result = resolve(ldd_full, fake_dpkg, no_readlink)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(manifest.read_text(encoding='utf-8').split(),
                             ['libboost-filesystem1.83.0', 'libdirect1', 'zlib1g'])

            # 3) Empty manifest (only excluded/basic libs) must fail closed.
            ldd_empty = root / 'ldd-empty.txt'
            ldd_empty.write_text('\n'.join([
                '\tlibc.so.6 => /lib/x86_64-linux-gnu/libc.so.6 (0x00007f0000002000)',
                '\tlibgcc_s.so.1 => /lib/x86_64-linux-gnu/libgcc_s.so.1 (0x00007f0000003000)',
                '\t/lib64/ld-linux-x86-64.so.2 (0x00007f0000004000)',
            ]) + '\n', encoding='utf-8')
            result = resolve(ldd_empty, fake_dpkg, fake_readlink)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('runtime package manifest is empty', result.stderr)

            # 4) Unmapped non-basic library (like libboost without a package
            # hit) must fail closed and name the library.
            ldd_unmapped = root / 'ldd-unmapped.txt'
            ldd_unmapped.write_text('\n'.join([
                '\tlibboost_filesystem.so.1.83.0 => /lib/x86_64-linux-gnu/libboost_filesystem.so.1.83.0 (0x00007f0000000000)',
                '\tlibz.so.1 => /lib/x86_64-linux-gnu/libz.so.1 (0x00007f0000001000)',
                '\tlibunknown.so.1 => /lib/x86_64-linux-gnu/libunknown.so.1 (0x00007f0000002000)',
                '\tlibc.so.6 => /lib/x86_64-linux-gnu/libc.so.6 (0x00007f0000003000)',
                '\t/lib64/ld-linux-x86-64.so.2 (0x00007f0000004000)',
            ]) + '\n', encoding='utf-8')
            result = resolve(ldd_unmapped, fake_dpkg, fake_readlink)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('unmapped runtime library', result.stderr)
            self.assertIn('libunknown', result.stderr)

            # 5) Missing ldd fixture fails closed too.
            result = resolve(root / 'missing-ldd.txt', fake_dpkg, fake_readlink)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('ldd output file not found', result.stderr)

    def test_repair_runtime_probe_covers_both_rates(self) -> None:
        script = MKV_PROBE.read_text(encoding='utf-8')
        # Debian trixie ffmpeg 7.1.6 is built without libx264: the probe must
        # not try to encode the H.264 fixture with libx264/testsrc2 video.
        code_lines = '\n'.join(line for line in script.splitlines()
                              if not line.strip().startswith('#'))
        self.assertNotIn('-c:v libx264', code_lines)
        self.assertNotIn('testsrc2', code_lines)
        self.assertIn('high-2997 2997/100 High 2997 repair_probe_high_2997.h264.b64', script)
        self.assertIn('main-30000 30000/1001 Main 30000 repair_probe_main_30000.h264.b64', script)
        self.assertIn('--default-duration', script)
        self.assertIn('data_hash', script)
        self.assertIn('base64 -d', script)
        self.assertNotIn('--ui-language', code_lines,
                         'probe must use mkvmerge default English output (no translation catalogues in image)')
        self.assertIn('h264_mp4toannexb', script)
        self.assertIn('has no ctts box', script)
        self.assertIn('has no decoded B frames', script)
        self.assertIn('frame count mismatch', script)
        self.assertIn('audio payload mismatch', script)
        # Visible step-by-step diagnostics on failure.
        for required in ('run_logged()', 'run_capture()', 'FAILED[', '--- stderr[', 'ffmpeg has no native AAC encoder'):
            self.assertIn(required, script)

    def test_repair_probe_fixtures_are_small_neutral_annexb_h264(self) -> None:
        import base64
        for path, expected_profile in PROBE_FIXTURES:
            with self.subTest(fixture=path.name):
                self.assertTrue(path.exists(), f'missing probe fixture {path.name}')
                raw = base64.b64decode(''.join(path.read_text(encoding='ascii').split()), validate=True)
                self.assertGreater(len(raw), 500)
                self.assertLess(len(raw), 64 * 1024, 'probe fixture must stay tiny/synthetic')
                self.assertTrue(raw.startswith(b'\x00\x00\x00\x01'), 'Annex B start code expected')
                pos = 4
                self.assertEqual(raw[pos] & 0x1f, 7, 'first NAL should be SPS')
                self.assertEqual(raw[pos + 1], expected_profile,
                                 f'expected SPS profile_idc {expected_profile}')
                self.assertIn('High' if expected_profile == 100 else 'Main', path.name.replace('main', 'Main').replace('high', 'High'))
        # Diagnostics: a failing ffmpeg must print command + captured stderr,
        # not exit silently.
        sh = shutil.which('sh') or shutil.which('bash')
        if not sh:
            self.skipTest('POSIX sh not available for probe diagnostics check')
        with tempfile.TemporaryDirectory() as tmp:
            fake = Path(tmp) / 'ffmpeg-fail'
            fake.write_text('#!/bin/sh\nif [ "$1" = "-version" ]; then echo "ffmpeg fake"; exit 0; fi\necho "fake-ffmpeg-stderr-boom" >&2\nexit 2\n', encoding='utf-8')
            fake.chmod(0o755)
            fake_probe = Path(tmp) / 'ffprobe-fake'
            fake_probe.write_text('#!/bin/sh\necho "ffprobe version fake"\nexit 0\n', encoding='utf-8')
            fake_probe.chmod(0o755)
            fake_mkv = Path(tmp) / 'mkvmerge-fake'
            fake_mkv.write_text('#!/bin/sh\necho "mkvmerge v104.0 (fake) 64-bit"\nexit 0\n', encoding='utf-8')
            fake_mkv.chmod(0o755)
            env = dict(os.environ)
            env['JAVSP_FFMPEG'] = str(fake)
            env['JAVSP_FFPROBE'] = str(fake_probe)
            env['JAVSP_MKVMERGE'] = str(fake_mkv)
            result = subprocess.run([sh, str(MKV_PROBE), '--seconds', '1'], capture_output=True, text=True, env=env)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('run[encoders]', result.stderr)
            self.assertIn('FAILED[encoders] exit=2', result.stderr)
            self.assertIn('fake-ffmpeg-stderr-boom', result.stderr)

    def test_runtime_tool_argv_never_pass_ui_language(self) -> None:
        # The CLI-only mkvmerge build installs no translation catalogues;
        # --ui-language fails in the container ("no translation available").
        # Runtime call sites must rely on the default English output.
        import glob
        paths = [MKV_PROBE, MKV_BUILD, ROOT / 'go/internal/videorepair/build.go']
        paths += [Path(p) for p in glob.glob(str(ROOT / 'go/internal/videorepair/*.go'))]
        paths += [Path(p) for p in glob.glob(str(ROOT / 'go/internal/wire/*videorepair*.go'))]
        paths += [Path(p) for p in glob.glob(str(ROOT / 'scripts/repair*.sh'))]
        for path in sorted(set(paths)):
            if path.name.endswith('_test.go'):
                continue  # tests assert on the forbidden flag literal
            lines = path.read_text(encoding='utf-8').splitlines()
            if path.suffix == '.go':
                code = '\n'.join(line for line in lines if not line.lstrip().startswith('//'))
            elif path.suffix == '.sh':
                code = '\n'.join(line for line in lines if not line.lstrip().startswith('#'))
            else:
                code = '\n'.join(lines)
            with self.subTest(path=path.relative_to(ROOT).as_posix()):
                self.assertNotIn('--ui-language', code)
        build_go = (ROOT / 'go/internal/videorepair/build.go').read_text(encoding='utf-8')
        self.assertIn('mkvmergeRebuildArgs', build_go)
        self.assertIn('--default-duration', build_go)
        probe = MKV_PROBE.read_text(encoding='utf-8')
        self.assertIn('--default-duration "0:${rate}p" "fixture_${tag}.h264"', probe)
        self.assertIn('--default-duration "0:${rate}p" "raw_${tag}.h264"', probe)
        # Docs updated too: the plan command block has no UI language flag and
        # the report has no stale mkvmerge --ui-language invocation.
        plan = (ROOT / 'docs/reports/323-ctts-repair-feature-plan.md').read_text(encoding='utf-8')
        self.assertNotIn('--ui-language', plan)
        report = (ROOT / 'docs/reports/324-ctts-repair-impl.md').read_text(encoding='utf-8')
        self.assertNotIn('mkvmerge --ui-language', report)

    def test_dockerignore_keeps_repair_build_inputs(self) -> None:
        audit = _audit_module()
        ignored = audit.dockerignore_patterns()
        for path in ('scripts/mkvtoolnix.lock', 'scripts/mkvtoolnix-signing-key.gpg',
                     'scripts/build-mkvmerge.sh', 'scripts/repair_runtime_probe.sh',
                     'scripts/repair_probe_high_2997.h264.b64',
                     'scripts/repair_probe_main_30000.h264.b64',
                     'scripts/next_go_repair_fixture.py', 'Dockerfile.go'):
            with self.subTest(path=path):
                self.assertFalse(audit.is_ignored(path, ignored), f'{path} must reach the build context')

    def test_workflow_runs_mkvmerge_and_repair_probe_smoke(self) -> None:
        workflow = DOCKER_WORKFLOW.read_text(encoding='utf-8')
        self.assertIn('mkvmerge --version | head -n1 | grep -F "v104.0"', workflow)
        self.assertIn('repair_runtime_probe.sh --seconds 1', workflow)
        self.assertIn('assert not env.get("JAVSP_REPAIR_ENABLED"), env', workflow)
        self.assertIn('assert not env.get("JAVSP_REPAIR_ROOT"), env', workflow)
        self.assertIn('AS mkv-build', workflow)
        if REPAIR_FIXTURE.exists():
            source = REPAIR_FIXTURE.read_text(encoding='utf-8')
            self.assertIn('ctts', source)
            self.assertIn('free', source)

if __name__ == '__main__':
    unittest.main()
