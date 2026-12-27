"""Read-only host observations. Never render exceptions or user-controlled strings."""
import json
import os
import re
import sys
import urllib.error
import urllib.request
from pathlib import Path

from fnos_cutover import (
    Project,
    accessible,
    check,
    check_docker_space,
    check_space,
    parse_json,
)
from fnos_probe import NoRedirect


class Report:
    def __init__(self):
        self.checks = {}

    def add(self, key, status, reason, next_step=''):
        self.checks[key] = {'status': status, 'reason': reason, 'next': next_step}

    def test(self, key, reason, action, query, *, failure='fail'):
        # The boundary deliberately discards stderr, file names and malformed response bodies.
        try:
            value = query()
        except Exception:
            self.add(key, failure, reason, action)
            return None
        self.add(key, 'ok', '检查通过')
        return value

    def emit(self, machine):
        for key in ('project', 'docker_space', 'inputs', 'no_pull', 'launch', 'container', 'hash', 'devices', 'mounts', 'ports',
                    'old_image', 'candidate', 'policy', 'space'):
            if key not in self.checks:
                self.add(key, 'unknown', '缺少输入或前置检查未通过', '核对站点、状态目录和宿主检查。')
        levels = {'ok': '通过', 'unknown': '未知', 'warn': '警告', 'fail': '阻断'}
        status = max((v['status'] for v in self.checks.values()), key=list(levels).index)
        if machine:
            print(json.dumps({'schema': 1, 'status': status, 'checks': self.checks}, ensure_ascii=False))
        else:
            print('升级预检（只读）：' + levels[status])
            for key, item in self.checks.items():
                print(f"[{levels[item['status']]}] {key}: {item['reason']}", item['next'])
        return int(status == 'fail')


def version(raw, pattern):
    match = re.fullmatch(pattern + r'(?:[-+][A-Za-z0-9.-]+)?', raw.decode().strip())
    check(match, 'unsupported version')
    return match[1]


def data_root(path):
    check(path.is_dir() and path.resolve(strict=True) == path and not path.is_mount()
          and accessible(path, os.R_OK | os.W_OK | os.X_OK) and accessible(path.parent, os.W_OK | os.X_OK), 'data')
    db = path / 'tasks.db'
    check(not db.is_symlink() and db.is_file(), 'database')
    with db.open('rb') as stream:
        check(stream.read(16) == b'SQLite format 3\0', 'database header')
    return path


def policy(path, cfg, container):
    settings = path / 'ffmpeg-settings.json'
    check(not settings.is_symlink(), 'link')
    if settings.exists():
        check(settings.is_file(), 'not a file')
        record = parse_json(settings.read_bytes())
        schema = record.get('schema', 1)
        check(type(schema) is int and schema == 1, 'schema')
        mode = record['mode'].strip().lower()
    elif container:
        prefix = 'JAVSP_FFMPEG_HWACCEL='
        mode = next((e[len(prefix):].strip().lower() for e in container['Config']['Env'] if e.startswith(prefix)), '') or 'auto'
    else:
        return False
    if mode in ('off', 'false', '0', 'disable', 'disabled', 'soft', 'software'):
        mode = 'none'
    backends = ('vaapi', 'qsv', 'cuda', 'd3d11va')
    check(mode in ('none', 'auto', *backends), 'mode')
    if cfg and cfg.get('require_hardware', True):
        check(cfg['backend'] in backends and mode in ('auto', cfg['backend']) and isinstance(cfg['device'], str), 'policy')
        if cfg['backend'] in ('vaapi', 'qsv'):
            check(any(d[1] == cfg['device'] for d in cfg['devices']), 'mapping')
    return True


def ports(service, container):
    published = [p for p in service.get('ports', []) if p.get('published')]
    if not published:
        return False
    actual = container['NetworkSettings']['Ports']
    for p in published:
        bindings = actual[f"{p['target']}/{p.get('protocol', 'tcp')}"]
        check(any(b['HostPort'] == str(p['published']) and (not p.get('host_ip') or b['HostIp'] == p['host_ip'])
                  for b in bindings), 'port mismatch')
    return True


def project_checks(report, project, available):
    test = report.test
    def inputs():
        check(all(p.is_file() and accessible(p, os.R_OK) and
                  (not project.data or not p.resolve().is_relative_to(project.data)) for p in project.inputs), 'inputs')
        if project.approved:
            check(accessible(project.hook_path, os.X_OK), 'hook')
    test('inputs', '项目文件不可读、位于数据内或钩子不可执行', '核对绝对路径和权限。', inputs)
    if not available:
        report.add('container', 'unknown', '宿主检查未通过', '恢复本地 Docker 和 Compose。')
        return None
    test('no_pull', '不能确认禁拉能力', '升级 Compose 并核实 up --help。', project.check_compose)
    base = test('launch', '无法解析服务或有自定义启动策略', '核对 Compose 文件、环境及启动参数。', project.check_launch)
    c = test('container', '服务缺失、重复或不健康', '核对原项目、服务名及健康状态。', project.healthy_current)
    if c:
        test('hash', '运行配置漂移或无法计算哈希', '核对原 Compose 版本、文件顺序及环境。', lambda: project.check_hash(c))
        test('devices', '设备缺失、映射不符或特权模式', '核对字符设备、设备权限及站点批准清单。', lambda: project.check_devices(c))
        if project.data:
            test('mounts', '挂载、读写模式或数据路径不符', '核对 bind、数据环境和备份隔离。', lambda: project.check_binds(c))
        if base and test('ports', '发布端口不匹配', '核对 Compose 和实际监听映射。',
                         lambda: ports(base['services'][project.service], c)) is False:
            report.add('ports', 'unknown', '无固定发布端口', '人工核对网络模式及入口。')
        def old_image():
            info, _, _ = project.check_old(c['Image'])
            rev = (info['Config'].get('Labels') or {}).get('org.opencontainers.image.revision')
            return info['Id'][7:19], rev[:12] if isinstance(rev, str) and re.fullmatch('[a-f0-9]{40}', rev) else None
        old = test('old_image', '旧镜像缺失或回滚标签冲突', '保留旧镜像并核实回滚引用。', old_image)
        if old:
            digest, rev = old
            report.add('old_image', 'ok' if rev else 'warn', f"配置摘要 {digest}，revision {rev or '未知'}",
                       '' if rev else '人工核实旧版本。')
    return c


def journal(state):
    check(state.is_absolute() and not state.is_symlink() and state.parent.is_dir()
          and accessible(state.parent, os.W_OK | os.X_OK), 'state parent')
    if not state.exists():
        return 'new'
    record = state / 'journal.json'
    check(record.is_file() and not record.is_symlink(), 'missing journal')
    stage = parse_json(record.read_bytes())['stage']
    check(stage in ('live', 'restored'), 'pending')
    return 'closed'


def probe(repo, timeout):
    # Never follow a redirect to a signed URL; do not send registry credentials.
    url = 'https://' + repo.split('/')[0] + '/v2/'
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
    try:
        with opener.open(url, timeout=timeout) as response:
            check(response.status == 200, 'unexpected status')
    except urllib.error.HTTPError as error:
        error.close()
        if error.code != 401:
            raise
        return 'auth'
    return 'ok'


def host_checks(report, docker, local_socket):
    test = report.test
    def daemon():
        check(sys.platform == 'linux', 'Linux required')
        local_socket()
        return version(docker('version', '--format', '{{.Server.Version}}'), r'(\d{1,3}\.\d{1,3}\.\d{1,3})')
    engine = test('docker', '本地 Docker 不可用', '核对 Linux、CLI、守护进程、socket 及权限。', daemon)
    if engine:
        report.add('docker', 'ok', 'Docker ' + engine)
        test('docker_space', 'Docker 空间不足或不可读', '核对 Docker 根目录和剩余空间。', lambda: check_docker_space(docker))
    compose = test('compose', 'Compose v2 不可用', '检查 Docker Compose 插件。',
                   lambda: version(docker('compose', 'version', '--short'), r'v?(2\.\d{1,3}\.\d{1,3})'))
    if compose:
        report.add('compose', 'ok', 'Compose ' + compose)
    return engine, compose


def diagnose(a, docker, local_socket, metadata, tag, registries):
    report = Report()
    test = report.test
    engine, compose = host_checks(report, docker, local_socket)
    if a.state:
        stage = test('journal', '状态目录异常或事务未完成', '保持冻结，核查 journal；released 后禁止自动回滚。', lambda: journal(a.state))
        if stage == 'closed':
            report.add('journal', 'warn', '上次事务已结束，目录不可复用', '为 apply 指定新目录。')
    else:
        report.add('journal', 'unknown', '未提供状态目录', '用 --state 检查指定事务。')
    def site_config():
        cfg = parse_json(a.site.read_bytes())
        check(isinstance(cfg, dict) and isinstance(cfg.get('data'), str) and cfg['data']
              and type(cfg.get('require_hardware', True)) is bool, 'site')
        return cfg
    cfg = test('site', '站点无法读取或结构错误', '核对 --site。', site_config) if a.site else None
    if not a.site:
        report.add('site', 'unknown', '未提供批准清单', '用 --site 核对全部挂载、设备和候选。')
    partial = {'service': a.service, 'project': a.project, 'files': a.compose_file, 'env_files': a.env_file or [],
               'data': a.data}
    if a.release:
        def trusted():
            m, _ = metadata(a)
            if cfg:
                check(cfg['id'] == m['config'] and cfg['image'] == tag(m), 'site mismatch')
            partial.update(image=tag(m), id=m['config'])
        test('release', '元数据、版本、签名、pin 或站点身份不符', '核对本地清单、独立可信摘要或公钥及签名。', trusted)
    else:
        report.add('release', 'unknown', '未验证发布清单', '提供 --release 与 --pin 或 --key。')
    c = None
    if cfg or a.compose_file:
        project = test('project', '项目参数无效', '核对服务名、绝对路径和文件列表。',
                       lambda: Project(cfg or partial, a.state.resolve() if a.state else None, docker, a.site))
        if project:
            c = project_checks(report, project, engine and compose)
    else:
        report.add('container', 'unknown', '未提供项目', '指定 --site 或 --project、--service、-f。')
    if engine and (cfg or 'image' in partial):
        test('candidate', '候选缺失、未变化或身份/维护能力不符', '先核准版本并运行 prepare，核对站点标签与 ID。',
             lambda: Project.check_candidate(cfg or partial, docker, c['Image'] if c else None))
    if cfg or a.data:
        root = test('data', '数据目录权限、路径或任务库头异常', '核对普通目录、读写权限和 SQLite 文件。',
                    lambda: data_root(Path(cfg['data']) if cfg else a.data.resolve()))
        if root:
            if test('policy', '硬解策略损坏、版本未知或与站点冲突', '先备份，核对策略、后端和设备。',
                    lambda: policy(root, cfg, c)) is False:
                report.add('policy', 'unknown', '无策略文件且容器环境未知', '核对环境和冷启动策略。')
            if a.state:
                test('space', '备份或数据空间不足、目录不可读或含不支持的挂载/链接', '核对数据结构、父目录和快照预算。',
                     lambda: check_space(root, a.state.parent))
    else:
        report.add('data', 'unknown', '未指定数据目录', '提供 --data 或 --site。')
    if a.check_sources:
        sources = test('sources', '镜像源格式无效', '仅传批准的域名/仓库。', lambda: registries(a.mirror))
        for i, repo in enumerate(sources or [], 1):
            key = f'source_{i}'
            result = test(key, '镜像源超时或响应异常', '检查网络或使用离线包。',
                          lambda repo=repo: probe(repo, min(a.connect, 30)), failure='warn')
            if result == 'auth':
                report.add(key, 'warn', '镜像源可达但需要授权', '单独核实该源访问权限。')
    return report.emit(a.json)
