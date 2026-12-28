#!/usr/bin/python3
"""One-time JavSP site discovery for the personal fnOS update assistant.

Reads local Docker/Compose metadata via the Docker CLI. It only inspects the
unique running JavSP container and refuses ambiguous or unsupported setups.
"""
import argparse
import json
import os
import re
import sys
from pathlib import Path

from fnos_cutover import Project, check, parse_json, save
from fnos_doctor import ports
from personal_release import VERSION

PROJECT = re.compile(r'[a-z0-9][a-z0-9_-]*')
SERVICE = re.compile(r'[a-zA-Z0-9][a-zA-Z0-9_.-]*')


class DiscoveryError(ValueError):
    def __init__(self, code):
        super().__init__(code)
        self.code = code


def _check(condition, code):
    if not condition:
        raise DiscoveryError(code)


def _run_json(docker, *args, timeout=60):
    try:
        raw = docker(*args, timeout=timeout)
        return parse_json(raw)
    except DiscoveryError:
        raise
    except Exception as exc:
        raise DiscoveryError('docker-query-failed') from exc


def _split_paths(raw):
    if not isinstance(raw, str) or not raw.strip():
        return []
    parts = raw.split(',') if ',' in raw else raw.split(os.pathsep)
    return [part.strip() for part in parts if part.strip()]


def _is_javsp(container, image):
    name = str(container.get('Name') or '').lower()
    configured = str((container.get('Config') or {}).get('Image') or '').lower()
    refs = [str(x).lower() for x in (image.get('RepoTags') or []) + (image.get('RepoDigests') or [])]
    env = (container.get('Config') or {}).get('Env') or []
    mounts = container.get('Mounts') or []
    data = any(m.get('Type') == 'bind' and m.get('Destination') == '/app/data' for m in mounts)
    return ('javsp' in name or 'javsp' in configured or any('javsp' in ref for ref in refs)
            or ('JAVSP_WEB_DATA_DIR=/app/data' in env and data))


def _normalize_version(raw):
    if not isinstance(raw, str):
        return None
    value = raw.strip()
    if re.fullmatch(r'[0-9]+\.[0-9]+\.[0-9]+', value):
        value = 'v' + value
    return value if re.fullmatch(VERSION, value) else None


def _baseline(container, image, docker, baseline_version=None):
    _check(image.get('Id') == container.get('Image'), 'image-identity')
    _check(image.get('Os') == 'linux' and image.get('Architecture') == 'amd64', 'unsupported-platform')
    labels = (image.get('Config') or {}).get('Labels') or {}
    version_value = _normalize_version(baseline_version) if baseline_version else None
    if version_value is None and not baseline_version:
        version_value = _normalize_version(labels.get('org.opencontainers.image.version'))
    if version_value is None and not baseline_version:
        try:
            value = docker('exec', container['Id'], 'cat', '/app/VERSION', timeout=15).decode('utf-8', 'replace')
            version_value = _normalize_version(value)
        except Exception:
            version_value = None
    _check(version_value is not None, 'baseline-version-unknown')
    revision = labels.get('org.opencontainers.image.revision')
    _check(isinstance(revision, str) and re.fullmatch('[a-f0-9]{40}', revision) is not None,
           'baseline-revision-unknown')
    digest = container.get('Image')
    _check(isinstance(digest, str) and re.fullmatch('sha256:[0-9a-f]{64}', digest) is not None,
           'image-identity')
    return {'version': version_value, 'id': digest, 'revision': revision}


def _access(path, mode):
    try:
        return os.access(path, mode)
    except OSError:
        return False


def _filesystem(cfg, mounts):
    data = Path(cfg['data'])
    _check(data.is_absolute() and data.is_dir() and not data.is_symlink()
           and data.resolve(strict=True) == data and not data.is_mount(), 'unsupported-data-directory')
    _check(_access(data, os.R_OK | os.W_OK | os.X_OK)
           and _access(data.parent, os.W_OK | os.X_OK), 'data-permission')
    db = data / 'tasks.db'
    _check(db.is_file() and not db.is_symlink(), 'database-missing')
    try:
        with db.open('rb') as stream:
            _check(stream.read(16) == b'SQLite format 3\0', 'database-header')
    except OSError as exc:
        raise DiscoveryError('data-permission') from exc
    _check(_access(cfg['hook'], os.X_OK), 'hook-not-executable')
    for path in [*cfg['files'], *cfg.get('env_files', [])]:
        item = Path(path)
        _check(item.is_absolute() and item.is_file() and not item.is_symlink(), 'compose-file-missing')
    for raw in [cfg['data'], *cfg['files'], *cfg.get('env_files', []), cfg['hook']]:
        path = Path(raw)
        _check(path.resolve(strict=True) == path, 'unsafe-link')
    for source, _ in mounts.values():
        root = Path(source)
        _check(root.is_absolute() and root.exists() and root.resolve(strict=True) == root, 'mount-source-missing')


def _against_container(cfg, container, image, docker, device_ok, reserved):
    _check(cfg.get('personal') is True, 'invalid-site')
    _check(PROJECT.fullmatch(cfg.get('project', '')) and SERVICE.fullmatch(cfg.get('service', '')), 'invalid-site')
    _check(all(isinstance(x, str) and Path(x).is_absolute() for x in [*cfg.get('files', []),
                                                                      *cfg.get('env_files', [])]),
           'invalid-site')
    _check(isinstance(cfg.get('data'), str) and Path(cfg['data']).is_absolute(), 'invalid-site')
    _check(isinstance(cfg.get('mounts'), dict) and cfg['mounts'].get('/app/data') == [cfg['data'], True],
           'invalid-site')
    _check(isinstance(cfg.get('devices'), list) and isinstance(cfg.get('require_hardware'), bool), 'invalid-site')
    _check(isinstance(cfg.get('hook'), str) and Path(cfg['hook']).is_absolute(), 'invalid-site')
    for target, value in cfg['mounts'].items():
        _check(isinstance(target, str) and target.startswith('/') and isinstance(value, list)
               and len(value) == 2 and isinstance(value[0], str) and Path(value[0]).is_absolute()
               and isinstance(value[1], bool), 'invalid-site')
    _filesystem(cfg, cfg['mounts'])
    actual = {m.get('Destination'): [m.get('Source'), m.get('RW')] for m in container.get('Mounts') or []
              if m.get('Type') == 'bind'}
    _check(len(actual) == len(container.get('Mounts') or []) and actual == cfg['mounts'], 'mount-mismatch')
    _check('/app/data' in actual and actual['/app/data'] == [cfg['data'], True], 'mount-mismatch')
    host = container.get('HostConfig') or {}
    _check(host.get('Privileged') is False, 'privileged-container')
    actual_devices = sorted([d.get('PathOnHost'), d.get('PathInContainer'), d.get('CgroupPermissions')]
                            for d in host.get('Devices') or [])
    _check(actual_devices == sorted(cfg['devices']), 'device-mismatch')
    _check(all(isinstance(d[0], str) and Path(d[0]).is_absolute() and device_ok(Path(d[0])) for d in actual_devices),
           'unsupported-device')
    env = (container.get('Config') or {}).get('Env') or []
    _check('JAVSP_WEB_DATA_DIR=/app/data' in env, 'unsupported-data-root')
    for source, _ in actual.values():
        root = Path(source).resolve(strict=True)
        for path in reserved:
            candidate = Path(path).resolve(strict=False)
            _check(not candidate.is_relative_to(root), 'unsafe-mount')
    try:
        project = Project(cfg, None, docker)
        base = project.check_launch()
        projects = project.compose('config', '--format', 'json').decode()
        rendered = parse_json(projects.encode())
    except Exception as exc:
        raise DiscoveryError('unsupported-compose') from exc
    service_cfg = (base.get('services') or {}).get(cfg['service'])
    if not isinstance(service_cfg, dict):
        raise DiscoveryError('unsupported-compose')
    _check(any(item.get('published') for item in service_cfg.get('ports') or []), 'port-not-published')
    try:
        project.check_hash(container)
        project.check_binds(container)
    except Exception as exc:
        raise DiscoveryError('compose-drift') from exc
    try:
        _check(ports(service_cfg, container) is True, 'port-mismatch')
    except DiscoveryError:
        raise
    except Exception as exc:
        raise DiscoveryError('port-mismatch') from exc
    _check(rendered.get('services', {}).get(cfg['service'], {}).get('image') is not None, 'unsupported-compose')
    return _baseline(container, image, docker)


def _container_and_image(docker, container):
    info = _run_json(docker, 'container', 'inspect', container)
    _check(isinstance(info, list) and len(info) == 1 and isinstance(info[0], dict), 'docker-query-failed')
    return info[0]


def discover(docker, *, hook, baseline_version=None, reserved=(), device_ok=None):
    device_ok = device_ok or (lambda p: p.is_char_device())
    ids = docker('ps', '-aq', '--no-trunc').decode().split()
    candidates = []
    for cid in ids:
        container = _container_and_image(docker, cid)
        try:
            image_info = _run_json(docker, 'image', 'inspect', container.get('Image'))
            image = image_info[0] if isinstance(image_info, list) and image_info else {}
        except DiscoveryError:
            image = {}
        if _is_javsp(container, image):
            candidates.append((container, image))
    _check(len(candidates) == 1, 'no-javsp-container' if not candidates else 'multiple-javsp-containers')
    container, image = candidates[0]
    state = container.get('State') or {}
    _check(state.get('Running') is True and (state.get('Health') or {}).get('Status') == 'healthy',
           'container-not-healthy')
    _check((container.get('HostConfig') or {}).get('Privileged') is False, 'privileged-container')
    labels = (container.get('Config') or {}).get('Labels') or {}
    project = labels.get('com.docker.compose.project')
    service = labels.get('com.docker.compose.service')
    files = _split_paths(labels.get('com.docker.compose.project.config_files'))
    env_files = _split_paths(labels.get('com.docker.compose.project.environment_file'))
    _check(isinstance(project, str) and PROJECT.fullmatch(project) is not None
           and isinstance(service, str) and SERVICE.fullmatch(service) is not None
           and files and all(Path(f).is_absolute() for f in files), 'compose-labels-missing')
    working = labels.get('com.docker.compose.project.working_dir') or str(Path(files[0]).parent)
    _check(Path(working).is_absolute() and Path(working).is_dir(), 'compose-working-dir')
    mounts = {}
    for mount in container.get('Mounts') or []:
        _check(mount.get('Type') == 'bind', 'unsupported-mount')
        target = mount.get('Destination')
        source = mount.get('Source')
        _check(isinstance(target, str) and target.startswith('/') and isinstance(source, str)
               and Path(source).is_absolute() and target not in mounts, 'unsupported-mount')
        mounts[target] = [source, bool(mount.get('RW'))]
    _check('/app/data' in mounts and mounts['/app/data'][1] is True, 'data-mount-missing')
    data = mounts['/app/data'][0]
    host = container.get('HostConfig') or {}
    devices = sorted([d.get('PathOnHost'), d.get('PathInContainer'), d.get('CgroupPermissions')]
                     for d in host.get('Devices') or [])
    _check(all(isinstance(d[0], str) and isinstance(d[1], str) and isinstance(d[2], str) for d in devices),
           'unsupported-device')
    cfg = {
        'project': project, 'service': service, 'files': files, 'env_files': env_files,
        'data': data, 'hook': str(hook), 'mounts': mounts, 'devices': devices,
        'require_hardware': False, 'personal': True,
    }
    baseline = _against_container(cfg, container, image, docker, device_ok, reserved)
    return cfg, baseline


def discover_from_site(site_file, docker, *, hook, baseline_version=None, reserved=(), device_ok=None):
    device_ok = device_ok or (lambda p: p.is_char_device())
    try:
        cfg = parse_json(Path(site_file).read_bytes())
    except Exception as exc:
        raise DiscoveryError('invalid-site') from exc
    _check(isinstance(cfg, dict), 'invalid-site')
    cfg = dict(cfg)
    cfg['personal'] = True
    cfg['hook'] = str(hook)
    cfg.setdefault('env_files', [])
    cfg.setdefault('devices', [])
    _check(isinstance(cfg.get('project'), str) and isinstance(cfg.get('service'), str)
           and isinstance(cfg.get('files'), list) and cfg['files'], 'invalid-site')
    _check(isinstance(cfg.get('mounts'), dict) and isinstance(cfg.get('data'), str), 'invalid-site')
    _check(type(cfg.get('require_hardware', False)) is bool, 'invalid-site')
    cfg.setdefault('require_hardware', False)
    project = Project(cfg, None, docker)
    ids = project.compose('ps', '-a', '-q', cfg['service']).decode().split()
    _check(len(ids) == 1, 'no-javsp-container' if not ids else 'multiple-javsp-containers')
    container = _container_and_image(docker, ids[0])
    image_info = _run_json(docker, 'image', 'inspect', container.get('Image'))
    image = image_info[0] if isinstance(image_info, list) and image_info else {}
    state = container.get('State') or {}
    _check(state.get('Running') is True and (state.get('Health') or {}).get('Status') == 'healthy',
           'container-not-healthy')
    _check((container.get('HostConfig') or {}).get('Privileged') is False, 'privileged-container')
    baseline = _against_container(cfg, container, image, docker, device_ok, reserved)
    if baseline_version:
        baseline['version'] = _normalize_version(baseline_version)
        _check(baseline['version'] is not None, 'baseline-version-unknown')
    return cfg, baseline


MESSAGES = {
    'no-javsp-container': '未找到运行中的 JavSP 容器。',
    'multiple-javsp-containers': '发现多个候选 JavSP 容器，无法唯一识别；请手工编写 site.json。',
    'compose-labels-missing': '容器缺少 Compose 项目/服务/文件标签，无法自动识别；请手工编写 site.json。',
    'privileged-container': '目标容器启用了 privileged，拒绝接管。',
    'unsupported-mount': '存在非 bind 挂载或重复挂载，拒绝接管。',
    'unsupported-data-directory': '数据目录不存在、是符号链接、是挂载点或路径不唯一。',
    'data-mount-missing': '未找到 /app/data 的可写 bind 挂载。',
    'unsupported-device': '设备映射不可用或不是字符设备。',
    'unsupported-compose': 'Compose 配置无法解析或包含自定义启动策略。',
    'unsupported-data-root': '容器环境不是 JAVSP_WEB_DATA_DIR=/app/data。',
    'compose-file-missing': 'Compose 或环境文件缺失/不是普通文件。',
    'unsafe-link': '项目文件或目录存在符号链接。',
    'unsafe-mount': '挂载路径与更新助手配置/状态重叠，拒绝接管。',
    'mount-mismatch': '挂载与所提供清单不一致。',
    'device-mismatch': '设备映射与所提供清单不一致。',
    'port-not-published': '服务没有固定发布端口。',
    'port-mismatch': '实际端口映射与 Compose 配置不一致。',
    'compose-drift': 'Compose 配置哈希、挂载或端口与运行容器不一致。',
    'container-not-healthy': '当前 JavSP 容器未运行或不健康。',
    'baseline-version-unknown': '无法识别当前稳定版本，请用 --baseline-version vX.Y.Z 指定。',
    'baseline-revision-unknown': '当前镜像缺少 revision 标签，无法核对版本。',
    'unsupported-platform': '仅支持 linux/amd64 镜像。',
    'image-identity': '镜像身份不一致。',
    'hook-not-executable': '更新钩子不可执行。',
    'database-missing': '数据目录缺少 tasks.db。',
    'database-header': 'tasks.db 不是有效 SQLite 文件。',
    'data-permission': '数据目录权限不足。',
    'invalid-site': '站点配置结构无效。',
    'docker-query-failed': 'Docker 查询失败。',
    'compose-working-dir': 'Compose 工作目录无效。',
}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument('--site', required=True, type=Path)
    parser.add_argument('--state', required=True, type=Path)
    parser.add_argument('--hook', required=True, type=Path)
    parser.add_argument('--manual-site', type=Path)
    parser.add_argument('--baseline-version')
    parser.add_argument('--reserved', default='')
    args = parser.parse_args(argv)
    from update_host import initialize, upgrade
    reserved = [Path(x) for x in args.reserved.split(',') if x]
    reserved += [args.site.resolve().parent, args.state.resolve(), args.hook.resolve().parent]
    docker = upgrade['docker']
    try:
        if args.manual_site:
            cfg, baseline = discover_from_site(args.manual_site, docker, hook=args.hook,
                                               baseline_version=args.baseline_version, reserved=reserved)
        else:
            cfg, baseline = discover(docker, hook=args.hook, baseline_version=args.baseline_version,
                                     reserved=reserved)
    except DiscoveryError as exc:
        print(MESSAGES.get(exc.code, '自动识别失败，请手工核对 site.json。'), file=sys.stderr)
        return 1
    check(not args.site.exists(), 'site configuration already exists')
    check(args.state.is_dir() and not any(args.state.iterdir()), 'state directory must be empty')
    save(args.site, cfg)
    initialize(args.state, baseline['version'], baseline['id'])
    summary = {'project': cfg['project'], 'service': cfg['service'], 'files': cfg['files'],
               'data': cfg['data'], 'mounts': sorted(cfg['mounts']), 'devices': len(cfg['devices']),
               'baseline': baseline}
    print(json.dumps(summary, ensure_ascii=False))
    return 0


if __name__ == '__main__':
    try:
        sys.exit(main())
    except (DiscoveryError, ValueError, OSError) as exc:
        if isinstance(exc, DiscoveryError):
            print(MESSAGES.get(exc.code, '自动识别失败'), file=sys.stderr)
        else:
            print(str(exc) if str(exc) in ('site configuration already exists',
                                           'state directory must be empty') else '安装初始化失败', file=sys.stderr)
        sys.exit(1)
