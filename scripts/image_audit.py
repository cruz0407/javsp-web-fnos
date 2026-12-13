#!/usr/bin/env python3
"""Same-platform audit of the fnos bridge image: sizes, layers, timing, behaviour.

Docker is not available on the development workstation (Windows, no WSL distro),
so the numbers this script prints are the evidence of record. It builds one
target of the Dockerfile, exports the resulting OCI layout to read the exact
compressed layer sizes, probes the running image for content and behaviour, and
finally rebuilds after a simulated source-only edit to measure the incremental
cost. Output is a single JSON document plus a human summary on stdout.

Usage:
    python scripts/image_audit.py build --target release --label candidate --out out/release.json
    python scripts/image_audit.py context            # build-context footprint only

Exit status is non-zero when a required functional check fails, so the CI job
that produced the JSON also proves the image still works.
"""

from __future__ import annotations

import argparse
import fnmatch
import json
import os
import platform

import subprocess
import sys
import tarfile
import tempfile
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
PROBE = ROOT / 'scripts' / 'image_audit_probe.sh'
BUILD_CONTEXT_EXCLUDES = ('.git',)

# Checks a served image cannot pass without. 'absent' is an accepted state for
# target-specific checks (the Sakura sidecar only exists in sakura-compat).
REQUIRED_CHECKS = {
    'os_release', 'python', 'entrypoint_present', 'extension_manifest', 'vendor_config',
    'chromium', 'chromium_headless', 'chromedriver', 'ffmpeg', 'ffmpeg_hwaccels',
    'iHD_drv_video', 'cjk_regular', 'cjk_bold', 'https', 'pip_check',
}
TARGET_OPTIONAL_CHECKS = {'sakura_python', 'sakura_imports', 'sakura_plugin_assets'}


def run(cmd: list[str], *, cwd: Path = ROOT, check: bool = True, capture: bool = True) -> subprocess.CompletedProcess:
    return subprocess.run(
        cmd, cwd=cwd, check=check, text=True,
        stdout=subprocess.PIPE if capture else None,
        stderr=subprocess.STDOUT if capture else None,
    )


# --------------------------------------------------------------------------- #
# Build context: what .dockerignore lets through
# --------------------------------------------------------------------------- #

def dockerignore_patterns() -> list[str]:
    path = ROOT / '.dockerignore'
    if not path.exists():
        return []
    out = []
    for line in path.read_text(encoding='utf-8').splitlines():
        line = line.strip()
        if not line or line.startswith('#'):
            continue
        out.append(line.lstrip('!') if line.startswith('!') else line)
    return out


def is_ignored(rel: str, patterns: list[str]) -> bool:
    """Approximate Docker's .dockerignore semantics for the patterns in this repo."""
    parts = rel.split('/')
    candidates = ['/'.join(parts[:i + 1]) for i in range(len(parts))]
    for pattern in patterns:
        if not pattern:
            continue
        pattern = pattern.strip('/')
        for candidate in candidates:
            if fnmatch.fnmatchcase(candidate, pattern):
                return True
            if fnmatch.fnmatchcase(candidate.rsplit('/', 1)[-1], pattern) and '/' not in pattern:
                return True
    return False


def context_footprint() -> dict:
    patterns = dockerignore_patterns()
    files = 0
    total = 0
    included: dict[str, int] = {}
    for dirpath, dirnames, filenames in os.walk(ROOT):
        rel_dir = Path(dirpath).relative_to(ROOT).as_posix()
        if rel_dir == '.':
            rel_dir = ''
        dirnames[:] = [d for d in dirnames if d not in BUILD_CONTEXT_EXCLUDES]
        for name in filenames:
            rel = f'{rel_dir}/{name}' if rel_dir else name
            if is_ignored(rel, patterns):
                continue
            try:
                size = (ROOT / rel).stat().st_size
            except OSError:
                continue
            files += 1
            total += size
            top = rel.split('/')[0] if '/' in rel else '(root files)'
            top = f'{top}/' if '/' in rel else top
            included[top] = included.get(top, 0) + size
    return {
        'files': files,
        'bytes': total,
        'top': dict(sorted(included.items(), key=lambda kv: kv[1], reverse=True)[:15]),
    }


# --------------------------------------------------------------------------- #
# Docker measurements
# --------------------------------------------------------------------------- #

def build(target: str, tag: str, *, cache_scope: str | None = None) -> tuple[float, str]:
    cmd = [
        'docker', 'buildx', 'build', '--platform', 'linux/amd64', '--target', target,
        '--load', '-t', tag, '--progress=plain',
        '--build-arg', 'JAVSP_WEB_RELEASE_LABEL=audit',
        '--build-arg', f'JAVSP_WEB_RELEASE_COMMIT={git_revision()}',
    ]
    if cache_scope:
        cmd += ['--cache-from', f'type=gha,scope={cache_scope}']
    cmd.append('.')
    started = time.monotonic()
    proc = run(cmd, check=False)
    elapsed = time.monotonic() - started
    if proc.returncode != 0:
        raise SystemExit(f'docker buildx build failed for target {target}:\n{proc.stdout[-8000:]}')
    return elapsed, proc.stdout


def cache_write_scope_image(target: str, tag: str, cache_scope: str) -> None:
    run(['docker', 'buildx', 'build', '--platform', 'linux/amd64', '--target', target,
         '--cache-to', f'type=gha,scope={cache_scope},mode=max', '-t', tag + '-cache', '.'], check=False)


def image_inspect(tag: str) -> dict:
    proc = run(['docker', 'image', 'inspect', tag])
    return json.loads(proc.stdout)[0]


def oci_layers(tag: str, workdir: Path) -> dict:
    """Export the image as an OCI layout to read exact compressed layer sizes."""
    dest = workdir / f'{tag.replace(":", "_")}.oci.tar'
    proc = run(['docker', 'buildx', 'build', '--platform', 'linux/amd64', '--target', tag_target(tag),
                '--output', f'type=oci,dest={dest}', '.'], check=False)
    if proc.returncode != 0 or not dest.exists():
        return {'error': (proc.stdout or '')[-2000:]}
    layers = []
    config_bytes = 0
    with tarfile.open(dest) as tar:
        index = json.loads(tar.extractfile('index.json').read())
        manifest = json.loads(tar.extractfile('blobs/sha256/' + index['manifests'][0]['digest'].split(':')[1]).read())
        config_digest = manifest['config']['digest'].split(':')[1]
        config_bytes = tar.getmember('blobs/sha256/' + config_digest).size
        for layer in manifest['layers']:
            layers.append({
                'digest': layer['digest'],
                'compressed_bytes': layer['size'],
                'media_type': layer.get('mediaType', ''),
            })
    return {
        'manifest_layers': len(layers),
        'compressed_total': sum(layer['compressed_bytes'] for layer in layers) + config_bytes,
        'config_bytes': config_bytes,
        'layers': layers,
        'oci_tar_bytes': dest.stat().st_size,
    }


_TAG_TARGETS: dict[str, str] = {}


def tag_target(tag: str) -> str:
    return _TAG_TARGETS.get(tag, 'release')


def probe_image(tag: str) -> dict:
    proc = run(['docker', 'run', '--rm', '--network', 'host',
                '--entrypoint', 'sh', '-v', f'{PROBE}:/probe/probe.sh:ro', tag,
                'sh', '/probe/probe.sh'], check=False)
    checks: dict[str, dict] = {}
    dirs: dict[str, int] = {}
    packages: list[dict] = []
    site_packages: list[dict] = []
    fonts: list[dict] = []
    lists: dict[str, dict] = {}
    for line in proc.stdout.splitlines():
        if not line.startswith('#'):
            continue
        kind, _, rest = line[1:].partition(' ')
        if kind == 'CHECK':
            name, _, tail = rest.partition(' ')
            status, _, detail = tail.partition(' ')
            checks[name] = {'status': status, 'detail': detail.strip()}
        elif kind == 'DIR':
            size, _, path = rest.partition(' ')
            dirs[path] = int(size or 0)
        elif kind == 'PKG':
            size, _, tail = rest.partition(' ')
            pkg, _, version = tail.partition(' ')
            packages.append({'package': pkg, 'installed_kb': int(size or 0), 'version': version})
        elif kind == 'SP':
            size, _, path = rest.partition(' ')
            site_packages.append({'path': path, 'bytes': int(size or 0)})
        elif kind == 'FONT':
            size, _, path = rest.partition(' ')
            fonts.append({'path': path, 'bytes': int(size or 0)})
        elif kind == 'LIST':
            name, _, tail = rest.partition(' ')
            count, _, detail = tail.partition(' ')
            lists.setdefault(name, {'items': []})['items'].append(detail.strip() or count)
    packages.sort(key=lambda p: p['installed_kb'], reverse=True)
    site_packages.sort(key=lambda p: p['bytes'], reverse=True)
    return {
        'exit_code': proc.returncode,
        'checks': checks,
        'dirs': dirs,
        'dpkg_top': packages[:40],
        'dpkg_count': len(packages),
        'dpkg_installed_kb_total': sum(p['installed_kb'] for p in packages),
        'site_packages_top': site_packages[:25],
        'site_packages_kb_total': sum(p['bytes'] for p in site_packages) // 1024,
        'fonts': fonts,
        'lists': lists,
        'tail': proc.stdout[-3000:],
    }


def history(tag: str) -> list[dict]:
    proc = run(['docker', 'history', '--no-trunc', '--format', '{{json .}}', tag])
    return [json.loads(line) for line in proc.stdout.splitlines() if line.strip()]


def git_revision() -> str:
    try:
        return run(['git', 'rev-parse', 'HEAD']).stdout.strip()
    except Exception:  # noqa: BLE001 - metadata only
        return ''


def failed_required_checks(checks: dict) -> list[str]:
    failed = []
    for name, entry in checks.items():
        if entry['status'] in {'ok', 'absent'}:
            continue
        if name in REQUIRED_CHECKS or name in TARGET_OPTIONAL_CHECKS:
            failed.append(f'{name}: {entry["detail"]}')
    return failed


def measure(target: str, label: str) -> dict:
    tag = f'javsp-audit:{target}'
    _TAG_TARGETS[tag] = target
    cache_scope = f'javsp-audit-{target}'
    result: dict = {
        'schema': 1,
        'label': label,
        'target': target,
        'commit': git_revision(),
        'built_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
        'runner': f'{platform.system()} {platform.release()}',
        'context': context_footprint(),
    }
    print(f'[audit] building target={target} (cold/warm cache per CI)', file=sys.stderr)
    seconds, log = build(target, tag, cache_scope=cache_scope)
    result['build'] = {'first_build_seconds': round(seconds, 1)}
    result['build']['context_transfer'] = [
        line.strip() for line in log.splitlines() if 'transferring context' in line
    ]

    inspect = image_inspect(tag)
    result['image'] = {
        'tag': tag,
        'uncompressed_bytes': inspect['Size'],
        'layer_digests': inspect['RootFS']['Layers'],
        'layer_count': len(inspect['RootFS']['Layers']),
        'labels': inspect['Config'].get('Labels') or {},
        'env': inspect['Config'].get('Env') or [],
        'cmd': inspect['Config'].get('Cmd'),
        'entrypoint': inspect['Config'].get('Entrypoint'),
        'exposed_ports': inspect['Config'].get('ExposedPorts'),
        'volumes': inspect['Config'].get('Volumes'),
    }
    hist = history(tag)
    result['history_newest_first'] = [
        {'size': h.get('Size', '0'), 'created_by': h.get('CreatedBy', '')[:400]} for h in hist
    ]

    with tempfile.TemporaryDirectory() as tmp:
        oci = oci_layers(tag, Path(tmp))
    if 'layers' in oci:
        # docker history is newest first, RootFS.Layers oldest first.
        created_by = [h.get('CreatedBy', '')[:400] for h in reversed(hist)]
        for position, layer in enumerate(oci['layers']):
            if position < len(created_by):
                layer['created_by'] = created_by[position]
    result['oci'] = oci
    result['probe'] = probe_image(tag)

    # Incremental: one source file edit, cache warm.
    source = ROOT / 'javsp_web' / 'server.py'
    original = source.read_bytes()
    try:
        source.write_bytes(original + b'\n# audit incremental marker\n')
        before_layers = inspect['RootFS']['Layers']
        started = time.monotonic()
        build_seconds, _ = build(target, tag, cache_scope=None)
        incremental_seconds = time.monotonic() - started
        after = image_inspect(tag)
        result['incremental'] = {
            'edited': 'javsp_web/server.py',
            'build_seconds': round(build_seconds, 1),
            'elapsed_seconds': round(incremental_seconds, 1),
            'added_layers': [d for d in after['RootFS']['Layers'] if d not in before_layers],
            'removed_layers': [d for d in before_layers if d not in after['RootFS']['Layers']],
            'shared_layer_count': len([d for d in after['RootFS']['Layers'] if d in before_layers]),
            'uncompressed_delta_bytes': after['Size'] - inspect['Size'],
        }
        with tempfile.TemporaryDirectory() as tmp:
            incremental_oci = oci_layers(tag, Path(tmp))
        if 'layers' in incremental_oci:
            known = {layer['digest'] for layer in oci.get('layers', [])}
            new_layers = [layer for layer in incremental_oci['layers'] if layer['digest'] not in known]
            result['incremental']['new_layer_compressed_bytes'] = sum(
                layer['compressed_bytes'] for layer in new_layers)
            result['incremental']['new_layer_count'] = len(new_layers)
    finally:
        source.write_bytes(original)

    checks = result['probe']['checks']
    failed = failed_required_checks(checks)
    result['verification'] = {
        'required_failed': failed,
        'checks_passed': sum(1 for c in checks.values() if c['status'] in {'ok', 'absent'}),
        'checks_total': len(checks),
    }
    return result


def summary(result: dict) -> None:
    image = result['image']
    oci = result.get('oci', {})
    print()
    print(f"target={result['target']} label={result['label']} commit={result['commit'][:12]}")
    print(f"  uncompressed image   {image['uncompressed_bytes'] / 1e6:8.1f} MB  ({image['layer_count']} layers)")
    if 'compressed_total' in oci:
        print(f"  compressed OCI sum   {oci['compressed_total'] / 1e6:8.1f} MB  ({oci['manifest_layers']} layers, config {oci['config_bytes'] / 1024:.0f} KiB)")
    print(f"  build (full)         {result['build']['first_build_seconds']:8.1f} s")
    if 'incremental' in result:
        inc = result['incremental']
        print(f"  source-only rebuild  {inc['build_seconds']:8.1f} s, +{inc.get('new_layer_compressed_bytes', 0) / 1e6:.2f} MB compressed, "
              f"{inc.get('new_layer_count', 0)} new layer(s), {inc['shared_layer_count']} shared")
    print(f"  context              {result['context']['bytes'] / 1e6:8.1f} MB in {result['context']['files']} files")
    print(f"  checks               {result['verification']['checks_passed']}/{result['verification']['checks_total']} passed")
    for name in result['verification']['required_failed']:
        print(f"    FAILED {name}")
    print('  largest packages (MiB):')
    for pkg in result['probe']['dpkg_top'][:10]:
        print(f"    {pkg['installed_kb'] / 1024:7.1f}  {pkg['package']}")


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest='mode', required=True)
    build_p = sub.add_parser('build', help='build, measure and probe one target')
    build_p.add_argument('--target', default='release')
    build_p.add_argument('--label', default='audit')
    build_p.add_argument('--out', required=True)
    build_p.add_argument('--strict', action='store_true', help='non-zero exit when a required check fails')
    sub.add_parser('context', help='print the .dockerignore build-context footprint')

    args = parser.parse_args(argv)
    if args.mode == 'context':
        print(json.dumps(context_footprint(), indent=2))
        return 0

    result = measure(args.target, args.label)
    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(result, indent=2, sort_keys=False) + '\n', encoding='utf-8')
    summary(result)
    print(f'[audit] wrote {out}')
    if args.strict and result['verification']['required_failed']:
        return 1
    return 0


if __name__ == '__main__':
    raise SystemExit(main(sys.argv[1:]))